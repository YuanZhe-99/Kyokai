package remotedesk

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/rdp"
)

type rdpSession struct {
	c       *rdp.Client
	handler Handler
	auth    AuthMethod

	mu        sync.Mutex
	resampler AudioResampler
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
	if err == nil {
		return nil
	}
	return classifyRDPError(err, s.auth)
}

func (s *rdpSession) Close() error { return s.c.Close() }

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
	return s.c.SendScancode(uint8(ev.ScanCode), ev.ScanCode&0xE000 != 0, ev.Down)
}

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
	a.s.resampler.Configure(f.SampleRate, f.Channels, f.BitsPerSample)
	a.s.mu.Unlock()
	a.s.audioOn.Store(true)
}

func (a *rdpAdapter) AudioPacketReceived(data []byte, _ uint64) {
	a.s.mu.Lock()
	pcm := a.s.resampler.Convert(data)
	a.s.mu.Unlock()
	if len(pcm) > 0 {
		a.s.handler.AudioReceived(pcm)
	}
}

func (*rdpAdapter) MicrophoneOpened(rdp.AudioFormat) {}
func (*rdpAdapter) MicrophoneClosed()                {}
