// Kyokai: multi-band HEVC / H.264 video decoder for Apple High Performance
// Screen Sharing backed by kyokai_core (zero-cgo Media Foundation / VideoToolbox / FFmpeg).

package media

import (
	"encoding/binary"
	"fmt"
	"image"
	"runtime"
	"sync"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	E "github.com/YuanZhe-99/Kyokai/internal/exceptions"
)

// VideoDecoderAvailable reports whether kyokai_core can decode the given Apple
// High Performance video codec ("hevc" or "h264") on this machine.
func VideoDecoderAvailable(codec Codec) bool {
	lib := core.Shared()
	if lib == nil {
		return false
	}
	switch codec {
	case CodecHEVC:
		return lib.DecoderAvailable("hevc")
	case CodecH264:
		return lib.DecoderAvailable("h264")
	default:
		return false
	}
}

type bandDecodeReq struct {
	codec   string
	band    int
	annexB  []byte
	width   int
	height  int
	replyCh chan bandDecodeResp
}

type bandDecodeResp struct {
	bgra []byte
	w, h int
	ok   bool
	hw   bool
	err  error
}

// BandDecoder decodes multi-band HEVC/H.264 access units from an Apple High
// Performance media stream into a shared *bgra.Image using kyokai_core on a
// dedicated OS-locked goroutine.
type BandDecoder struct {
	mu       sync.Mutex
	format   VideoFormat
	reqCh    chan bandDecodeReq
	stopCh   chan struct{}
	doneCh   chan struct{}
	annexB   []byte
	hardware bool
}

// NewBandDecoder creates a new multi-band decoder for Apple High Performance
// video streams.
func NewBandDecoder() *BandDecoder {
	return &BandDecoder{}
}

// Hardware reports whether the active decoder is running on the GPU.
func (d *BandDecoder) Hardware() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hardware
}

// SetFormat updates the active codec, parameter sets, and band count.
func (d *BandDecoder) SetFormat(f VideoFormat) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.format = f
}

// appendAVCCAsAnnexB appends length-prefixed AVCC/HVCC NAL units (4-byte
// big-endian length followed by NAL payload) from src into dst as Annex B
// start-code-prefixed NAL units (`00 00 00 01`). If src already starts with
// an Annex B start code (`00 00 00 01` or `00 00 01`), it is appended as-is.
// Returns: updated dst slice and an error if a length prefix is truncated.
func appendAVCCAsAnnexB(dst, src []byte) ([]byte, error) {
	if len(src) == 0 {
		return dst, nil
	}
	if (len(src) >= 4 && src[0] == 0 && src[1] == 0 && src[2] == 0 && src[3] == 1) ||
		(len(src) >= 3 && src[0] == 0 && src[1] == 0 && src[2] == 1) {
		return append(dst, src...), nil
	}
	pos := 0
	for pos < len(src) {
		if len(src)-pos < 4 {
			return dst, E.New("media: truncated NAL length prefix")
		}
		nalLen := int(binary.BigEndian.Uint32(src[pos : pos+4]))
		pos += 4
		if nalLen <= 0 || nalLen > len(src)-pos {
			return dst, E.New("media: invalid NAL length ", nalLen, " with ", len(src)-pos, " bytes left")
		}
		dst = append(dst, 0, 0, 0, 1)
		dst = append(dst, src[pos:pos+nalLen]...)
		pos += nalLen
	}
	return dst, nil
}

// DecodedBand holds one decoded BGRA band image ready to be blitted into the
// RFB framebuffer without holding the framebuffer lock during FFI decoding.
type DecodedBand struct {
	BGRA   []byte
	Width  int
	Height int
	Band   int
	Bands  int
}

// DecodeBand decodes one VideoAccessUnit band into a BGRA pixel buffer without
// touching the destination framebuffer.
// Inputs: unit — assembled RTP access unit; dstW, dstH — target framebuffer dimensions.
// Returns: decoded band data, whether a picture was produced, and any decode error.
func (d *BandDecoder) DecodeBand(unit VideoAccessUnit, dstW, dstH int) (DecodedBand, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(unit.Data) == 0 || dstW <= 0 || dstH <= 0 {
		return DecodedBand{}, false, nil
	}
	if err := d.ensureStartedLocked(); err != nil {
		return DecodedBand{}, false, err
	}
	codecName := "h264"
	if d.format.Codec == CodecHEVC {
		codecName = "hevc"
	}
	d.annexB = d.annexB[:0]
	if unit.Sync {
		for _, ps := range d.format.ParameterSets {
			if len(ps) > 0 {
				d.annexB = append(d.annexB, 0, 0, 0, 1)
				d.annexB = append(d.annexB, ps...)
			}
		}
	}
	var err error
	d.annexB, err = appendAVCCAsAnnexB(d.annexB, unit.Data)
	if err != nil {
		return DecodedBand{}, false, err
	}

	replyCh := make(chan bandDecodeResp, 1)
	d.reqCh <- bandDecodeReq{
		codec:   codecName,
		band:    unit.Band,
		annexB:  d.annexB,
		width:   dstW,
		height:  dstH,
		replyCh: replyCh,
	}
	resp := <-replyCh
	if resp.err != nil {
		return DecodedBand{}, false, resp.err
	}
	d.hardware = resp.hw
	if !resp.ok || resp.w <= 0 || resp.h <= 0 {
		return DecodedBand{}, false, nil
	}
	return DecodedBand{
		BGRA:   resp.bgra,
		Width:  resp.w,
		Height: resp.h,
		Band:   unit.Band,
		Bands:  max(unit.Bands, 1),
	}, true, nil
}

// BlitBand copies a decoded band into dst at its vertical band offset.
// Returns: the updated dirty rectangle in dst.
func BlitBand(band DecodedBand, dst *bgra.Image) image.Rectangle {
	if dst == nil || band.Width <= 0 || band.Height <= 0 || len(band.BGRA) < band.Width*band.Height*4 {
		return image.Rectangle{}
	}
	bands := max(band.Bands, 1)
	bandHeight := dst.Height / bands
	y0 := band.Band * bandHeight
	copyH := min(band.Height, dst.Height-y0)
	copyW := min(band.Width, dst.Width)
	if copyW <= 0 || copyH <= 0 {
		return image.Rectangle{}
	}
	srcImg := &bgra.Image{
		Pix:    band.BGRA,
		Stride: band.Width * 4,
		Width:  band.Width,
		Height: band.Height,
	}
	dst.Copy(image.Pt(0, y0), srcImg, image.Rect(0, 0, copyW, copyH))
	return image.Rect(0, y0, copyW, y0+copyH)
}

// Decode decodes one VideoAccessUnit band and copies its BGRA pixels into dst
// at the band's vertical offset.
// Returns: the updated rectangle in dst, whether a picture was produced, and any error.
func (d *BandDecoder) Decode(unit VideoAccessUnit, dst *bgra.Image) (image.Rectangle, bool, error) {
	if dst == nil {
		return image.Rectangle{}, false, nil
	}
	band, ok, err := d.DecodeBand(unit, dst.Width, dst.Height)
	if err != nil || !ok {
		return image.Rectangle{}, ok, err
	}
	return BlitBand(band, dst), true, nil
}

// Close stops the OS-locked decoder worker and releases all core decoders.
func (d *BandDecoder) Close() {
	d.mu.Lock()
	stopCh := d.stopCh
	doneCh := d.doneCh
	d.reqCh = nil
	d.stopCh = nil
	d.doneCh = nil
	d.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
		<-doneCh
	}
}

func (d *BandDecoder) ensureStartedLocked() error {
	if d.reqCh != nil {
		return nil
	}
	lib := core.Shared()
	if lib == nil {
		return E.New("media: kyokai_core is not loaded")
	}
	d.reqCh = make(chan bandDecodeReq)
	d.stopCh = make(chan struct{})
	d.doneCh = make(chan struct{})
	go d.run(lib, d.reqCh, d.stopCh, d.doneCh)
	return nil
}

func (d *BandDecoder) run(lib *core.Lib, reqCh <-chan bandDecodeReq, stopCh <-chan struct{}, doneCh chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(doneCh)

	type bandDec struct {
		codec string
		dec   *core.Decoder
		hw    bool
		known bool
	}
	decoders := make(map[int]*bandDec)
	var bgraBuf []byte
	defer func() {
		for _, bd := range decoders {
			if bd.dec != nil {
				bd.dec.Close()
			}
		}
	}()

	for {
		select {
		case <-stopCh:
			return
		case req := <-reqCh:
			bd := decoders[req.band]
			if bd == nil || bd.codec != req.codec {
				if bd != nil && bd.dec != nil {
					bd.dec.Close()
				}
				start := []byte(fmt.Sprintf(`{"codec":%q,"width":0,"height":0}`, req.codec))
				dec, err := lib.OpenDecoder(start)
				if err != nil {
					req.replyCh <- bandDecodeResp{err: E.Cause(err, "media: open ", req.codec, " decoder")}
					continue
				}
				bd = &bandDec{codec: req.codec, dec: dec}
				decoders[req.band] = bd
			}
			need := (max(req.width, 1920) + 64) * (max(req.height, 1080) + 64) * 4
			if len(bgraBuf) < need {
				bgraBuf = make([]byte, need)
			}
			w, h, ok, err := bd.dec.Decode(req.annexB, bgraBuf, core.WantBGRA)
			if err != nil {
				req.replyCh <- bandDecodeResp{err: E.Cause(err, "media: decode ", req.codec)}
				continue
			}
			if !ok {
				req.replyCh <- bandDecodeResp{ok: false, hw: bd.hw}
				continue
			}
			if !bd.known {
				if _, isHW, infoErr := bd.dec.Info(); infoErr == nil {
					bd.hw = isHW
					bd.known = true
				}
			}
			req.replyCh <- bandDecodeResp{
				bgra: bgraBuf[:w*h*4],
				w:    w,
				h:    h,
				ok:   true,
				hw:   bd.hw,
			}
		}
	}
}
