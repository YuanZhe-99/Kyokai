package remotedesk

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/rdp"
)

type rdpSession struct {
	c       *rdp.Client
	handler Handler
	auth    AuthMethod

	mu        sync.Mutex
	resampler AudioResampler
	audioFmt  rdp.AudioFormat
	opusDec   *core.AudioDecoder
	opusPCM   []float32
	adpcmPCM  []byte
	audioOn   atomic.Bool

	// Rate calculation state for FPS and bitrate in Stats().
	statMu      sync.Mutex
	lastSample  time.Time
	lastFrames  uint64
	lastBytes   uint64
	lastFPS     float64
	lastBitrate float64
	width       atomic.Int32
	height      atomic.Int32
	scale       atomic.Int32
}

// dialRDP establishes an RDP session over cfg.Conn (or dials cfg.Address) and
// wraps it in the unified Session interface.
func dialRDP(ctx context.Context, cfg Config, handler Handler) (Session, error) {
	w, h := cfg.Width, cfg.Height
	if w <= 0 || h <= 0 {
		w, h = 1600, 900
	}
	w, h, scale := planRDPDisplay(DisplayConfig{
		Width:     w,
		Height:    h,
		Scale:     cfg.Scale,
		AutoScale: cfg.AutoScale,
	})
	s := &rdpSession{
		handler:    handler,
		auth:       cfg.AuthMethod,
		lastSample: time.Now(),
	}
	s.width.Store(int32(w))
	s.height.Store(int32(h))
	s.scale.Store(int32(scale))

	opts := rdp.Options{
		Address:            cfg.Address,
		Conn:               cfg.Conn,
		ClientName:         cfg.ClientName,
		Width:              w,
		Height:             h,
		DesktopScaleFactor: scale,
		Clipboard:          cfg.Clipboard,
		Audio:              cfg.Audio,
		DisableAVC:         !cfg.HardwareCodec,
		KeepAlive:          true,
		DialTimeout:        cfg.DialTimeout,
		Logger:             cfg.Logger,
		VerifyCertificate: func(fp string, authenticated bool) error {
			if cfg.VerifyHostKey == nil {
				return nil
			}
			return cfg.VerifyHostKey("sha256:"+fp, authenticated)
		},
	}
	if cfg.AuthMethod == AuthAccount {
		opts.Username = cfg.Username
		opts.Domain = cfg.Domain
		opts.Password = cfg.Password
	}

	c, err := rdp.Dial(ctx, opts, &rdpAdapter{s: s})
	if err != nil {
		return nil, classifyRDPError(err, cfg.AuthMethod)
	}
	s.c = c
	return s, nil
}

func classifyRDPError(err error, auth AuthMethod) error {
	var re *Error
	if errors.As(err, &re) {
		return err
	}
	switch {
	case errors.Is(err, rdp.ErrCertificateChanged):
		return &Error{Kind: ErrHostKeyChanged, Cause: err}
	case errors.Is(err, rdp.ErrNLAUnavailable):
		return &Error{Kind: ErrNoSecureAuth, Cause: err}
	case errors.Is(err, rdp.ErrUnsupportedSecurity) && auth == AuthNone:
		return &Error{Kind: ErrAuthRequired, Cause: err}
	case errors.Is(err, rdp.ErrUnsupportedSecurity):
		return &Error{Kind: ErrUnsupportedServer, Cause: err}
	case errors.Is(err, rdp.ErrAuthenticationFailed), errors.Is(err, rdp.ErrRemoteLogonDenied):
		return &Error{Kind: ErrAuthFailed, Cause: err}
	case errors.Is(err, rdp.ErrSessionReplaced):
		return &Error{Kind: ErrPeerReplaced, Cause: err}
	default:
		return &Error{Kind: ErrProtocol, Cause: err}
	}
}

func (s *rdpSession) Run() error {
	err := s.c.Run()
	s.closeAudioDec()
	if err == nil {
		return nil
	}
	return classifyRDPError(err, s.auth)
}

func (s *rdpSession) Close() error {
	err := s.c.Close()
	s.closeAudioDec()
	return err
}

// closeAudioDec releases the decoder and retires the session's live audio status.
func (s *rdpSession) closeAudioDec() {
	s.mu.Lock()
	s.audioOn.Store(false)
	dec := s.opusDec
	s.opusDec = nil
	s.mu.Unlock()
	if dec != nil {
		dec.Close()
	}
}

func (s *rdpSession) SendPointer(x, y int, buttons uint8) error {
	return s.c.SendPointer(x, y, buttons)
}

func (s *rdpSession) SendScroll(x, y int, dx, dy float64) error {
	return s.SendScrollPrecise(x, y, dx, dy, false)
}

func (s *rdpSession) SendScrollPrecise(x, y int, dx, dy float64, _ bool) error {
	return s.c.SendScroll(x, y, dx, dy)
}

func (s *rdpSession) SendKey(ev KeyEvent) error {
	if ev.ScanCode == 0 {
		return nil
	}
	if ev.ScanCode == 0xE11D {
		return s.c.SendPause(ev.Down)
	}
	return s.c.SendScancode(uint8(ev.ScanCode), (ev.ScanCode&0xFF00) == 0xE000, ev.Down)
}

func (s *rdpSession) SetQuality(Quality) error { return nil }

func (s *rdpSession) SendText(text string) error     { return s.c.SendText(text) }
func (s *rdpSession) SetClipboard(text string) error { return s.c.SetClipboard(text) }
func (s *rdpSession) SelectDisplay(int) error        { return nil }
func (s *rdpSession) Displays() []DisplayInfo        { return nil }

func (s *rdpSession) SendTouch(touches []TouchEvent) error {
	if len(touches) == 0 {
		return nil
	}
	out := make([]rdp.Touch, len(touches))
	for i, t := range touches {
		out[i] = rdp.Touch{
			ID:    t.ID,
			Phase: rdp.TouchPhase(t.Phase),
			X:     t.X,
			Y:     t.Y,
		}
	}
	return s.c.SendTouches(out)
}

func (s *rdpSession) SetDisplay(width, height, scale int) error {
	return s.SetDisplayConfig(DisplayConfig{Width: width, Height: height, Scale: scale})
}

func (s *rdpSession) SetDisplayConfig(cfg DisplayConfig) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil
	}
	w, h, scale := planRDPDisplay(cfg)
	err := s.c.SetDisplay(w, h, scale)
	if err == nil {
		s.scale.Store(int32(scale))
	}
	return err
}

func (s *rdpSession) Stats() Stats {
	st := s.c.Statistics()
	now := time.Now()
	s.statMu.Lock()
	dt := now.Sub(s.lastSample).Seconds()
	if dt >= 0.4 {
		df := st.Frames - s.lastFrames
		db := st.BytesRead - s.lastBytes
		s.lastFPS = float64(df) / dt
		s.lastBitrate = float64(db) * 8 / (dt * 1000)
		s.lastFrames = st.Frames
		s.lastBytes = st.BytesRead
		s.lastSample = now
	}
	fps := s.lastFPS
	kbps := s.lastBitrate
	s.statMu.Unlock()

	sec := "TLS"
	if s.auth == AuthAccount {
		sec = "TLS + NLA (CredSSP)"
	}
	codec := st.Encoding
	if codec == "" {
		codec = "Bitmap"
	}
	return Stats{
		Protocol:            "RDP",
		Security:            sec,
		Codec:               codec,
		HardwareAccelerated: st.HardwareAccelerated,
		Width:               int(s.width.Load()),
		Height:              int(s.height.Load()),
		Scale:               int(s.scale.Load()),
		CursorScale:         1,
		FPS:                 fps,
		BitrateKbps:         kbps,
		RTT:                 st.RoundTrip,
		RTTKnown:            st.RoundTripKnown,
		DecodeMS:            float64(st.DecodeDuration.Microseconds()) / 1000.0,
		FramesDecoded:       st.Frames,
		FramesDropped:       st.FramesDropped,
		AudioActive:         s.audioOn.Load(),
	}
}

type rdpAdapter struct{ s *rdpSession }

func (*rdpAdapter) StateChanged(rdp.State) {}
func (a *rdpAdapter) InfoChanged(info rdp.Info) {
	if info.Scale >= 100 {
		a.s.scale.Store(int32(info.Scale))
	}
}

func (a *rdpAdapter) ResizeFramebuffer(w, h int) (*bgra.Image, error) {
	a.s.width.Store(int32(w))
	a.s.height.Store(int32(h))
	return a.s.handler.ResizeFramebuffer(w, h)
}

func (a *rdpAdapter) FramebufferUpdated(u rdp.Update) {
	a.s.handler.FramebufferUpdated(u.Rectangle)
}

func (a *rdpAdapter) CursorChanged(c *bgra.Cursor) { a.s.handler.CursorChanged(c) }
func (a *rdpAdapter) CursorMoved(x, y int)         { a.s.handler.CursorMoved(x, y) }
func (a *rdpAdapter) ClipboardReceived(t string)   { a.s.handler.ClipboardReceived(t) }
func (*rdpAdapter) Bell()                          {}

func (a *rdpAdapter) AudioFormatChanged(f rdp.AudioFormat) {
	a.s.mu.Lock()
	a.s.audioFmt = f
	if f.Tag == rdp.WaveFormatOpus {
		if a.s.opusDec == nil && core.Shared() != nil {
			if dec, err := core.Shared().OpenAudioCodec("opus"); err == nil {
				a.s.opusDec = dec
			}
		}
	} else {
		a.s.resampler.Configure(f.SampleRate, f.Channels, 16)
	}
	a.s.audioOn.Store(true)
	a.s.mu.Unlock()
}

func (a *rdpAdapter) AudioPacketReceived(data []byte, _ uint64) {
	a.s.mu.Lock()
	f := a.s.audioFmt
	var pcm []float32
	switch f.Tag {
	case rdp.WaveFormatOpus:
		if a.s.opusDec != nil && len(data) > 0 {
			if len(a.s.opusPCM) == 0 {
				a.s.opusPCM = make([]float32, 5760*2)
			}
			if n, err := a.s.opusDec.Decode(data, a.s.opusPCM); err == nil && n > 0 {
				pcm = slices.Clone(a.s.opusPCM[:n*2])
			}
		}
	case rdp.WaveFormatDVIADPCM:
		a.s.adpcmPCM = decodeDVIADPCM(data, f.Channels, f.BlockAlign, a.s.adpcmPCM[:0])
		if len(a.s.adpcmPCM) > 0 {
			pcm = a.s.resampler.Convert(a.s.adpcmPCM)
		}
	default:
		pcm = a.s.resampler.Convert(data)
	}
	a.s.mu.Unlock()
	if len(pcm) > 0 {
		a.s.handler.AudioReceived(pcm)
	}
}

var (
	imaIndexTable = [16]int{-1, -1, -1, -1, 2, 4, 6, 8, -1, -1, -1, -1, 2, 4, 6, 8}
	imaStepTable  = [89]int{
		7, 8, 9, 10, 11, 12, 13, 14, 16, 17, 19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
		50, 55, 60, 66, 73, 80, 88, 97, 107, 118, 130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
		337, 371, 408, 449, 494, 544, 598, 658, 724, 796, 876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
		2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358, 5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
		15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767,
	}
)

// decodeDVIADPCM decodes Microsoft WAVE_FORMAT_DVI_ADPCM (0x0011) 4-bit IMA
// ADPCM blocks (mono or stereo) into interleaved little-endian signed 16-bit PCM.
func decodeDVIADPCM(src []byte, channels, blockAlign int, dst []byte) []byte {
	if (channels != 1 && channels != 2) || blockAlign < channels*4 {
		return dst
	}
	stepNibble := func(nibble byte, pred, idx *int) int16 {
		step := imaStepTable[*idx]
		diff := step >> 3
		if nibble&1 != 0 {
			diff += step >> 2
		}
		if nibble&2 != 0 {
			diff += step >> 1
		}
		if nibble&4 != 0 {
			diff += step
		}
		if nibble&8 != 0 {
			*pred -= diff
		} else {
			*pred += diff
		}
		*pred = max(-32768, min(32767, *pred))
		*idx = max(0, min(88, *idx+imaIndexTable[nibble&0x0F]))
		return int16(*pred)
	}
	for len(src) >= channels*4 {
		blockLen := min(blockAlign, len(src))
		blk := src[:blockLen]
		src = src[blockLen:]
		var pred [2]int
		var idx [2]int
		for ch := range channels {
			off := ch * 4
			pred[ch] = int(int16(binary.LittleEndian.Uint16(blk[off : off+2])))
			idx[ch] = max(0, min(88, int(blk[off+2])))
		}
		for ch := range channels {
			dst = binary.LittleEndian.AppendUint16(dst, uint16(int16(pred[ch])))
		}
		pos := channels * 4
		if channels == 1 {
			for ; pos < len(blk); pos++ {
				b := blk[pos]
				dst = binary.LittleEndian.AppendUint16(dst, uint16(stepNibble(b&0x0F, &pred[0], &idx[0])))
				dst = binary.LittleEndian.AppendUint16(dst, uint16(stepNibble(b>>4, &pred[0], &idx[0])))
			}
		} else {
			for ; pos+8 <= len(blk); pos += 8 {
				var left, right [8]int16
				for i := range 4 {
					bl := blk[pos+i]
					left[i*2] = stepNibble(bl&0x0F, &pred[0], &idx[0])
					left[i*2+1] = stepNibble(bl>>4, &pred[0], &idx[0])
					br := blk[pos+4+i]
					right[i*2] = stepNibble(br&0x0F, &pred[1], &idx[1])
					right[i*2+1] = stepNibble(br>>4, &pred[1], &idx[1])
				}
				for i := range 8 {
					dst = binary.LittleEndian.AppendUint16(dst, uint16(left[i]))
					dst = binary.LittleEndian.AppendUint16(dst, uint16(right[i]))
				}
			}
		}
	}
	return dst
}

func (*rdpAdapter) MicrophoneOpened(rdp.AudioFormat) {}
func (*rdpAdapter) MicrophoneClosed()                {}
