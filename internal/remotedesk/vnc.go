package remotedesk

import (
	"context"
	"errors"
	"image"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/rfb"
	"github.com/YuanZhe-99/Kyokai/internal/rfb/media"
)

type vncSession struct {
	c       *rfb.Client
	handler Handler
	auth    AuthMethod
	hwCodec bool

	mu           sync.Mutex
	displays     []DisplayInfo
	mediaDecoder *media.BandDecoder
	mediaActive  atomic.Bool
	mediaCodec   string

	statMu      sync.Mutex
	lastSample  time.Time
	lastFrames  uint64
	lastFPS     float64
	frames      atomic.Uint64
	drops       atomic.Uint64
	decodeNanos atomic.Int64
	width       atomic.Int32
	height      atomic.Int32
}

// dialVNC connects to an Apple Screen Sharing or standard VNC server over
// cfg.Conn / cfg.DialConn, enabling Apple High Performance SRTP media with
// automatic fallback to Apple MVS / standard RFB encodings.
func dialVNC(ctx context.Context, cfg Config, handler Handler) (Session, error) {
	s := &vncSession{
		handler:    handler,
		auth:       cfg.AuthMethod,
		hwCodec:    cfg.HardwareCodec,
		lastSample: time.Now(),
	}

	opts := rfb.Options{
		Address:          cfg.Address,
		Conn:             cfg.Conn,
		DialConn:         cfg.DialConn,
		ClientName:       cfg.ClientName,
		Mode:             rfb.ModeControl,
		Clipboard:        cfg.Clipboard,
		AutomaticUpdates: true,
		Logger:           cfg.Logger,
	}
	if cfg.VerifyHostKey != nil {
		opts.VerifyServerKey = func(fp string, authenticated bool) error {
			return cfg.VerifyHostKey("sha256:"+fp, authenticated)
		}
	}
	switch cfg.AuthMethod {
	case AuthNone:
		opts.Methods = []rfb.Method{{Type: rfb.SecurityX509None}, {Type: rfb.SecurityNone}}
	case AuthPassword:
		opts.Password = cfg.Password
		opts.Methods = rfb.PasswordMethods
	default:
		opts.Username = cfg.Username
		opts.Password = cfg.Password
		opts.Methods = rfb.AccountMethods(cfg.Address)
	}

	dialCtx, cancel := context.WithTimeout(ctx, cfg.DialTimeout)
	defer cancel()
	c, err := rfb.Dial(dialCtx, opts, &vncAdapter{s: s})
	if err != nil {
		return nil, classifyVNCError(err, cfg.AuthMethod)
	}
	s.c = c
	w, h := c.FramebufferSize()
	s.width.Store(int32(w))
	s.height.Store(int32(h))

	// Attempt Apple High Performance Screen Sharing (HEVC/H.264 SRTP over
	// Kyokai's encrypted VNC UDP tunnel relay) when supported; any failure
	// silently falls back to Apple MVS / RFB frames without dropping the session.
	s.tryStartAppleMedia(cfg)
	return s, nil
}

func (s *vncSession) tryStartAppleMedia(cfg Config) {
	info := s.c.Info()
	if info.Dialect != rfb.DialectApple || !info.Accepts(media.ClientMessageMediaStream) {
		return
	}
	if !s.hwCodec {
		return
	}
	hasHEVC := media.VideoDecoderAvailable(media.CodecHEVC)
	hasH264 := media.VideoDecoderAvailable(media.CodecH264)
	if !hasHEVC && !hasH264 {
		return
	}
	// Check whether transport supports UDP (either direct *net.TCPAddr or Kyokai tunnel OpenUDP).
	_, hasOpenUDP := cfg.Conn.(interface {
		OpenUDP(leg uint8, remotePort uint16) (net.PacketConn, error)
	})
	if cfg.Conn != nil && !hasOpenUDP {
		if _, ok := cfg.Conn.RemoteAddr().(*net.TCPAddr); !ok {
			return
		}
	}
	dec := media.NewBandDecoder()
	s.mu.Lock()
	s.mediaDecoder = dec
	s.mu.Unlock()
	if err := s.c.StartMediaStream(media.OfferOptions{
		Audio: cfg.Audio,
	}, &appleMediaSink{s: s, dec: dec}); err != nil {
		dec.Close()
		s.mu.Lock()
		s.mediaDecoder = nil
		s.mu.Unlock()
		return
	}
	s.mediaActive.Store(true)
}

func classifyVNCError(err error, auth AuthMethod) error {
	var re *Error
	if errors.As(err, &re) {
		return err
	}
	var refused *rfb.RefusedError
	if errors.As(err, &refused) {
		return &Error{Kind: ErrServerRefused, Reason: refused.Reason, Cause: err}
	}
	switch {
	case errors.Is(err, rfb.ErrServerKeyChanged):
		return &Error{Kind: ErrHostKeyChanged, Cause: err}
	case errors.Is(err, rfb.ErrClosedBeforeGreeting):
		return &Error{Kind: ErrClosedBeforeGreeting, Cause: err}
	case auth == AuthAccount && (errors.Is(err, rfb.ErrUnverifiedServer) || errors.Is(err, rfb.ErrUnsupportedServer)):
		return &Error{Kind: ErrNoSecureAuth, Cause: err}
	case auth == AuthNone && (errors.Is(err, rfb.ErrUnsupportedServer) || errors.Is(err, rfb.ErrAuthenticationFailed)):
		return &Error{Kind: ErrAuthRequired, Cause: err}
	case errors.Is(err, rfb.ErrAuthenticationFailed), errors.Is(err, rfb.ErrPermissionDenied), errors.Is(err, rfb.ErrSignInDropped):
		return &Error{Kind: ErrAuthFailed, Cause: err}
	case errors.Is(err, rfb.ErrUnsupportedServer):
		return &Error{Kind: ErrUnsupportedServer, Cause: err}
	default:
		return &Error{Kind: ErrProtocol, Cause: err}
	}
}

func (s *vncSession) Run() error {
	err := s.c.Run()
	s.closeMediaDecoder()
	if err == nil {
		return nil
	}
	return classifyVNCError(err, s.auth)
}

func (s *vncSession) Close() error {
	err := s.c.Close()
	s.closeMediaDecoder()
	return err
}

func (s *vncSession) closeMediaDecoder() {
	s.mu.Lock()
	dec := s.mediaDecoder
	s.mediaDecoder = nil
	s.mu.Unlock()
	s.mediaActive.Store(false)
	if dec != nil {
		dec.Close()
	}
}

func (s *vncSession) SendPointer(x, y int, buttons uint8) error {
	return s.c.SendPointer(x, y, buttons, 0)
}

func (s *vncSession) SendScroll(x, y int, dx, dy float64) error {
	return s.c.SendScroll(x, y, dx, dy)
}

func (s *vncSession) SendKey(ev KeyEvent) error {
	if ev.Keysym == 0 {
		return nil
	}
	return s.c.SendKey(ev.Keysym, ev.Down)
}

func (s *vncSession) SendText(text string) error { return s.c.SendText(text) }

func (s *vncSession) SendTouch(touches []TouchEvent) error {
	// Apple Screen Sharing touch/gesture handled via pointer/scroll fallback when not native.
	return nil
}

func (s *vncSession) SetClipboard(text string) error {
	return s.c.SetClipboard(rfb.NewTextClipboard(text))
}

func (s *vncSession) SetDisplay(width, height, scale int) error {
	if width <= 0 || height <= 0 {
		return nil
	}
	info := s.c.Info()
	if info.Dialect == rfb.DialectApple && info.Accepts(0x1d) {
		density := 1.0
		if scale >= 150 {
			density = 2.0
		}
		return s.c.SetVirtualDisplay(width, height, density, width, height)
	}
	if s.c.SupportsExtendedDesktopSize() {
		return s.c.SetDesktopSize(width, height)
	}
	return nil
}

func (s *vncSession) SelectDisplay(index int) error {
	s.mu.Lock()
	var id uint32
	if index >= 0 && index < len(s.displays) {
		id = uint32(s.displays[index].ID)
	}
	s.mu.Unlock()
	if id == 0 {
		return nil
	}
	return s.c.SelectDisplay(id)
}

func (s *vncSession) Displays() []DisplayInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DisplayInfo, len(s.displays))
	copy(out, s.displays)
	return out
}

func (s *vncSession) Stats() Stats {
	info := s.c.Info()
	frames := s.frames.Load()
	now := time.Now()
	s.statMu.Lock()
	dt := now.Sub(s.lastSample).Seconds()
	if dt >= 0.4 {
		s.lastFPS = float64(frames-s.lastFrames) / dt
		s.lastFrames = frames
		s.lastSample = now
	}
	fps := s.lastFPS
	s.statMu.Unlock()

	proto := "VNC (RFB " + info.Version.String() + ")"
	codec := "Tight / ZRLE"
	hw := false
	if info.Dialect == rfb.DialectApple {
		if s.mediaActive.Load() {
			proto = "Apple Screen Sharing (High Performance)"
			s.mu.Lock()
			if s.mediaCodec != "" {
				codec = s.mediaCodec
			} else {
				codec = "HEVC / H.264"
			}
			if s.mediaDecoder != nil {
				hw = s.mediaDecoder.Hardware()
			}
			s.mu.Unlock()
		} else {
			proto = "Apple Screen Sharing (MVS)"
			codec = "Apple MVS"
		}
	}
	return Stats{
		Protocol:            proto,
		Security:            info.SecurityType.String(),
		Codec:               codec,
		HardwareAccelerated: hw,
		Width:               int(s.width.Load()),
		Height:              int(s.height.Load()),
		FPS:                 fps,
		DecodeMS:            float64(s.decodeNanos.Load()) / 1e6,
		FramesDecoded:       frames,
		FramesDropped:       s.drops.Load(),
	}
}

type vncAdapter struct{ s *vncSession }

func (*vncAdapter) StateChanged(rfb.State) {}

func (a *vncAdapter) ResizeFramebuffer(w, h int) (*bgra.Image, error) {
	a.s.width.Store(int32(w))
	a.s.height.Store(int32(h))
	return a.s.handler.ResizeFramebuffer(w, h)
}

func (a *vncAdapter) FramebufferUpdated(u rfb.Update) {
	a.s.frames.Add(1)
	d := u.Dirty
	a.s.handler.FramebufferUpdated(image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height))
}

func (a *vncAdapter) CursorChanged(c *rfb.Cursor) {
	if c == nil {
		a.s.handler.CursorChanged(nil)
		return
	}
	cur := c.Cursor
	a.s.handler.CursorChanged(&cur)
}

func (a *vncAdapter) CursorMoved(x, y int) { a.s.handler.CursorMoved(x, y) }

func (a *vncAdapter) DisplaysChanged(layout *rfb.DisplayLayout) {
	if layout == nil {
		return
	}
	displays := make([]DisplayInfo, 0, len(layout.Displays))
	for i, d := range layout.Displays {
		displays = append(displays, DisplayInfo{
			ID:     int(d.ID),
			Name:   "Display " + string(rune('1'+i)),
			Width:  d.Logical.Width,
			Height: d.Logical.Height,
			Active: d.ID == layout.Current,
		})
	}
	a.s.mu.Lock()
	a.s.displays = displays
	a.s.mu.Unlock()
	a.s.handler.DisplaysChanged(displays)
}

func (a *vncAdapter) ClipboardReceived(cb *rfb.Clipboard) {
	if text, ok := cb.Text(); ok {
		a.s.handler.ClipboardReceived(text)
	}
}

func (*vncAdapter) ClipboardFailed(rfb.ClipboardProblem, error)  {}
func (*vncAdapter) Bell()                                        {}
func (*vncAdapter) KeyboardSourceChanged(rfb.KeyboardSource)     {}
func (*vncAdapter) StatusReceived(rfb.Status)                    {}
func (*vncAdapter) DeviceInfoReceived(rfb.DeviceInfo)            {}
func (*vncAdapter) RemoteDragChanged(*rfb.RemoteDrag)            {}
func (*vncAdapter) DropDestinationReceived(uint32, string)       {}
func (*vncAdapter) SystemCommandsChanged([]rfb.SystemCommand)    {}
func (*vncAdapter) Accessibility(uint32, uint32, uint32, []byte) {}
func (*vncAdapter) ChooseSession(rfb.SessionRequest) (rfb.SessionChoice, error) {
	return rfb.SessionShareConsole, nil
}

// appleMediaSink receives HEVC/H.264 access units from an Apple High
// Performance media stream and decodes them into the RFB framebuffer.
type appleMediaSink struct {
	s   *vncSession
	dec *media.BandDecoder
}

func (m *appleMediaSink) VideoFormat(f media.VideoFormat) {
	m.dec.SetFormat(f)
	m.s.mu.Lock()
	if f.Codec == media.CodecHEVC {
		m.s.mediaCodec = "HEVC"
	} else {
		m.s.mediaCodec = "H.264"
	}
	m.s.mu.Unlock()
}

func (m *appleMediaSink) VideoAccessUnit(unit media.VideoAccessUnit) {
	start := time.Now()
	var dirty image.Rectangle
	var ok bool
	var err error
	m.s.c.Framebuffer(func(fb *bgra.Image) {
		dirty, ok, err = m.dec.Decode(unit, fb)
	})
	if err != nil {
		m.s.drops.Add(1)
		return
	}
	m.s.decodeNanos.Store(time.Since(start).Nanoseconds())
	if ok && !dirty.Empty() {
		m.s.frames.Add(1)
		m.s.handler.FramebufferUpdated(dirty)
	}
}

func (*appleMediaSink) AudioFormat(media.AudioFormat) {}
func (*appleMediaSink) AudioPacket(media.AudioPacket) {}

func (m *appleMediaSink) StreamStopped(err error) {
	// Seamless fallback: RFB client already called SetMediaStream(false) and
	// resumed Apple MVS / RFB pictures; just mark media inactive.
	m.s.mediaActive.Store(false)
}
