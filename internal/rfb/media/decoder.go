// Kyokai: multi-band HEVC / H.264 video decoder for Apple High Performance
// Screen Sharing backed by kyokai_core (zero-cgo Media Foundation / VideoToolbox / FFmpeg).

package media

import (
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

// Decode decodes one VideoAccessUnit band and copies its BGRA pixels into dst
// at the band's vertical offset.
// Returns: the updated rectangle in dst, whether a picture was produced, and any error.
func (d *BandDecoder) Decode(unit VideoAccessUnit, dst *bgra.Image) (image.Rectangle, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(unit.Data) == 0 || dst == nil {
		return image.Rectangle{}, false, nil
	}
	if err := d.ensureStartedLocked(); err != nil {
		return image.Rectangle{}, false, err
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
	d.annexB = append(d.annexB, unit.Data...)

	replyCh := make(chan bandDecodeResp, 1)
	d.reqCh <- bandDecodeReq{
		codec:   codecName,
		band:    unit.Band,
		annexB:  d.annexB,
		width:   dst.Width,
		height:  dst.Height,
		replyCh: replyCh,
	}
	resp := <-replyCh
	if resp.err != nil {
		return image.Rectangle{}, false, resp.err
	}
	d.hardware = resp.hw
	if !resp.ok || resp.w <= 0 || resp.h <= 0 {
		return image.Rectangle{}, false, nil
	}
	bands := max(unit.Bands, 1)
	bandHeight := dst.Height / bands
	y0 := unit.Band * bandHeight
	copyH := min(resp.h, dst.Height-y0)
	copyW := min(resp.w, dst.Width)
	if copyW <= 0 || copyH <= 0 {
		return image.Rectangle{}, false, nil
	}
	srcImg := &bgra.Image{
		Pix:    resp.bgra,
		Stride: resp.w * 4,
		Width:  resp.w,
		Height: resp.h,
	}
	dst.Copy(image.Pt(0, y0), srcImg, image.Rect(0, 0, copyW, copyH))
	return image.Rect(0, y0, copyW, y0+copyH), true, nil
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
