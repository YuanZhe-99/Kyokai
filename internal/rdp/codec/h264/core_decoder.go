// Kyokai: zero-cgo H.264 videoSession backed by kyokai_core (Windows Media Foundation,
// macOS VideoToolbox, Linux FFmpeg/VAAPI) via internal/core.

//go:build !android || !cgo

package h264

import (
	"runtime"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	E "github.com/YuanZhe-99/Kyokai/internal/exceptions"
)

type decodeReq struct {
	annexB []byte
	width  int
	height int
	reply  chan decodeResp
}

type decodeResp struct {
	pic picture
	ok  bool
	hw  bool
	err error
}

// videoSession decodes H.264 Annex-B NAL units into NV12 frames using the
// loaded kyokai_core library on a dedicated OS-locked goroutine (required for
// Windows Media Foundation COM thread affinity).
type videoSession struct {
	reqCh    chan decodeReq
	stopCh   chan struct{}
	doneCh   chan struct{}
	annexB   []byte
	sps      []byte
	pps      []byte
	hardware bool
}

// Available reports whether kyokai_core is loaded and provides an H.264 decoder
// on this machine.
func Available() bool {
	lib := core.Shared()
	return lib != nil && lib.DecoderAvailable("h264")
}

// Hardware reports whether the active H.264 decoder uses hardware acceleration.
func (d *Decoder) Hardware() bool {
	return d.session.hardware
}

// start spawns the OS-locked decoder worker if not already running.
func (s *videoSession) start() error {
	if s.reqCh != nil {
		return nil
	}
	lib := core.Shared()
	if lib == nil || !lib.DecoderAvailable("h264") {
		return E.New("h264: no platform decoder available")
	}
	s.reqCh = make(chan decodeReq)
	s.stopCh = make(chan struct{})
	s.doneCh = make(chan struct{})
	go s.run(lib)
	return nil
}

// run owns the core.Decoder on a single locked OS thread until stopCh closes.
func (s *videoSession) run(lib *core.Lib) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.doneCh)

	var (
		dec     *core.Decoder
		nv12Buf []byte
		hwKnown bool
		hw      bool
	)
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()

	ensureBuf := func(w, h int) {
		pw := max(w, 1920) + 64
		ph := max(h, 1080) + 64
		need := pw*ph + ((pw+1)&^1)*((ph+1)/2)
		if len(nv12Buf) < need {
			nv12Buf = make([]byte, need)
		}
	}

	for {
		select {
		case <-s.stopCh:
			return
		case req := <-s.reqCh:
			if dec == nil {
				var err error
				dec, err = lib.OpenDecoder([]byte(`{"codec":"h264","width":0,"height":0}`))
				if err != nil {
					req.reply <- decodeResp{err: E.Cause(err, "h264: open core decoder")}
					continue
				}
			}
			ensureBuf(req.width, req.height)
			w, h, ok, err := dec.Decode(req.annexB, nv12Buf, core.WantNV12)
			if err != nil {
				req.reply <- decodeResp{err: E.Cause(err, "h264: decode frame")}
				continue
			}
			if !ok {
				req.reply <- decodeResp{ok: false, hw: hw}
				continue
			}
			if !hwKnown {
				if _, isHW, infoErr := dec.Info(); infoErr == nil {
					hw = isHW
					hwKnown = true
				}
			}
			yLen := w * h
			uvStride := (w + 1) &^ 1
			uvLen := uvStride * ((h + 1) / 2)
			if yLen+uvLen > len(nv12Buf) {
				req.reply <- decodeResp{err: E.New("h264: decoded NV12 exceeds buffer")}
				continue
			}
			req.reply <- decodeResp{
				pic: picture{
					luma:         nv12Buf[:yLen],
					chroma:       nv12Buf[yLen : yLen+uvLen],
					lumaStride:   w,
					chromaStride: uvStride,
					width:        w,
					height:       h,
				},
				ok: true,
				hw: hw,
			}
		}
	}
}

// decode packs NAL units into Annex-B, ensuring SPS/PPS precede keyframes, and
// decodes them into an NV12 picture.
func (s *videoSession) decode(units [][]byte, width, height int) (picture, bool, error) {
	if len(units) == 0 {
		return picture{}, false, nil
	}
	if err := s.start(); err != nil {
		return picture{}, false, err
	}
	var hasSPS, hasPPS, hasIDR bool
	for _, u := range units {
		if len(u) == 0 {
			continue
		}
		switch u[0] & 0x1F {
		case 7:
			hasSPS = true
			s.sps = append(s.sps[:0], u...)
		case 8:
			hasPPS = true
			s.pps = append(s.pps[:0], u...)
		case 5:
			hasIDR = true
		}
	}
	s.annexB = s.annexB[:0]
	if hasIDR && !hasSPS && len(s.sps) > 0 {
		s.annexB = append(s.annexB, 0, 0, 0, 1)
		s.annexB = append(s.annexB, s.sps...)
	}
	if hasIDR && !hasPPS && len(s.pps) > 0 {
		s.annexB = append(s.annexB, 0, 0, 0, 1)
		s.annexB = append(s.annexB, s.pps...)
	}
	for _, u := range units {
		if len(u) == 0 {
			continue
		}
		s.annexB = append(s.annexB, 0, 0, 0, 1)
		s.annexB = append(s.annexB, u...)
	}
	if len(s.annexB) == 0 {
		return picture{}, false, nil
	}
	reply := make(chan decodeResp, 1)
	s.reqCh <- decodeReq{
		annexB: s.annexB,
		width:  width,
		height: height,
		reply:  reply,
	}
	resp := <-reply
	s.hardware = resp.hw
	return resp.pic, resp.ok, resp.err
}

// release is a no-op because the NV12 slice is owned by the session worker
// and consumed synchronously before the next decode call.
func (s *videoSession) release() {}

// close stops the decoder worker and releases the underlying core.Decoder.
func (s *videoSession) close() {
	if s.stopCh != nil {
		close(s.stopCh)
		<-s.doneCh
		s.reqCh = nil
		s.stopCh = nil
		s.doneCh = nil
	}
	s.sps = nil
	s.pps = nil
	s.annexB = nil
}
