package remotedesk

import (
	"context"
	"errors"
	"image"
	"math"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/rfb"
	"github.com/YuanZhe-99/Kyokai/internal/rfb/media"
)

type vncSession struct {
	c        *rfb.Client
	handler  Handler
	auth     AuthMethod
	hwCodec  bool
	audioCfg bool
	maxFPS   int
	overUDP  bool

	mu             sync.Mutex
	displays       []DisplayInfo
	mediaDecoder   *media.BandDecoder
	audioDec       *core.AudioDecoder
	audioOn        atomic.Bool
	mediaActive    atomic.Bool
	mediaCodec     string
	quality        Quality
	pendingDisplay *DisplayConfig
	lastSentW      int
	lastSentH      int
	rawCursor      *bgra.Cursor
	cursorScale    int

	statMu       sync.Mutex
	lastSample   time.Time
	lastFrames   uint64
	lastFPS      float64
	frames       atomic.Uint64
	drops        atomic.Uint64
	decodeNanos  atomic.Int64
	width        atomic.Int32
	height       atomic.Int32
	appliedScale atomic.Int32
}

// dialVNC connects to an Apple Screen Sharing or standard VNC server over
// cfg.Conn / cfg.DialConn, enabling Apple High Performance SRTP media with
// automatic fallback to Apple MVS / standard RFB encodings.
func dialVNC(ctx context.Context, cfg Config, handler Handler) (Session, error) {
	s := &vncSession{
		handler:     handler,
		auth:        cfg.AuthMethod,
		hwCodec:     cfg.HardwareCodec,
		audioCfg:    cfg.Audio,
		maxFPS:      cfg.MaxFPS,
		quality:     cfg.Quality,
		cursorScale: 1,
		lastSample:  time.Now(),
	}
	s.appliedScale.Store(100)

	_, hasOpenUDP := cfg.Conn.(interface {
		OpenUDP(leg uint8, remotePort uint16) (net.PacketConn, error)
	})
	s.overUDP = hasOpenUDP

	opts := rfb.Options{
		Address:             cfg.Address,
		Conn:                cfg.Conn,
		DialConn:            cfg.DialConn,
		ClientName:          cfg.ClientName,
		Mode:                rfb.ModeControl,
		Quality:             rfbQualityFor(cfg.Quality),
		UpdateInterval:      rfbUpdateIntervalFor(cfg.MaxFPS),
		DecoderMaxPixelRate: 1_224_720_000,
		MaximumFrameRate:    clampAppleMaxFPS(cfg.MaxFPS),
		Clipboard:           cfg.Clipboard,
		AutomaticUpdates:    true,
		Logger:              cfg.Logger,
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

	// Apply initial dynamic virtual display BEFORE starting Apple High
	// Performance MediaStream so ScreensharingAgent does not immediately tear
	// down avconferenced on kCGSDisplayWillReconfigure (1.5-3 s startup stall).
	if cfg.DynamicDisplay && cfg.Width > 0 && cfg.Height > 0 {
		_ = s.SetDisplayConfig(DisplayConfig{
			Width:     cfg.Width,
			Height:    cfg.Height,
			Scale:     cfg.Scale,
			AutoScale: cfg.AutoScale,
		})
	}
	// Attempt Apple High Performance Screen Sharing (HEVC/H.264 SRTP over
	// Kyokai's encrypted VNC UDP tunnel relay) when supported and not in
	// Lossless mode; any failure silently falls back to Apple MVS / RFB frames.
	if cfg.Quality != QualityLossless {
		s.tryStartAppleMedia(cfg.Conn, cfg.Quality)
	}
	return s, nil
}

// rfbQualityFor maps a unified remotedesk.Quality preset to rfb.Quality.
func rfbQualityFor(q Quality) rfb.Quality {
	switch q {
	case QualityLossless:
		return rfb.QualityFull
	case QualityHigh, QualityUltra:
		return rfb.QualityHigh
	case QualityBalanced:
		return rfb.QualityMedium
	case QualityLow:
		return rfb.QualityLow
	default:
		return rfb.QualityAdaptive
	}
}

// rfbUpdateIntervalFor returns the Apple RFBAutoFrameUpdate pacing interval.
func rfbUpdateIntervalFor(maxFPS int) time.Duration {
	if maxFPS == 30 {
		return time.Second / 30
	}
	return time.Second / 60
}

// clampAppleMaxFPS normalizes the requested FPS cap to Apple's supported 30/60 Hz.
func clampAppleMaxFPS(maxFPS int) int {
	if maxFPS == 30 {
		return 30
	}
	return 60
}

// appleMediaOfferOptions constructs media.OfferOptions matching the controller's
// available decoders, transport type, and selected Quality preset.
func (s *vncSession) appleMediaOfferOptions(q Quality, hasHEVC, hasH264, wantAudio bool) media.OfferOptions {
	codecs := make([]media.Codec, 0, 2)
	if hasHEVC {
		codecs = append(codecs, media.CodecHEVC)
	}
	if hasH264 {
		codecs = append(codecs, media.CodecH264)
	}
	opts := media.OfferOptions{
		Codecs:              codecs,
		DecoderMaxPixelRate: 1_224_720_000,
		MaximumFrameRate:    clampAppleMaxFPS(s.maxFPS),
		MaximumBitrate:      20_000_000,
		PixelFormats:        media.PixelFormat420VideoRange,
		TilesPerFrame:       1,
		VideoMode:           media.VideoModeAutomatic,
		Audio:               wantAudio,
		ImmediatePlayout:    true,
	}
	switch q {
	case QualityLow:
		opts.VideoMode = media.VideoModeCoreDevice
		opts.MaximumBitrate = 5_000_000
		opts.MaximumFrameRate = 30
		opts.ImmediatePlayout = false
	case QualityBalanced:
		opts.MaximumBitrate = 15_000_000
	case QualityHigh:
		opts.MaximumBitrate = 35_000_000
	case QualityUltra:
		opts.MaximumBitrate = 60_000_000
		opts.TilesPerFrame = 4
	default:
		if !s.overUDP {
			opts.MaximumBitrate = 40_000_000
		}
	}
	return opts
}

func (s *vncSession) tryStartAppleMedia(conn net.Conn, q Quality) {
	info := s.c.Info()
	if info.Dialect != rfb.DialectApple || !info.Accepts(media.ClientMessageMediaStream) {
		return
	}
	if !s.hwCodec || q == QualityLossless {
		return
	}
	hasHEVC := media.VideoDecoderAvailable(media.CodecHEVC)
	hasH264 := media.VideoDecoderAvailable(media.CodecH264)
	if !hasHEVC && !hasH264 {
		return
	}
	// Check whether transport supports UDP (either direct *net.TCPAddr or Kyokai tunnel OpenUDP).
	if conn != nil && !s.overUDP {
		if _, ok := conn.RemoteAddr().(*net.TCPAddr); !ok {
			return
		}
	}
	dec := media.NewBandDecoder()
	s.mu.Lock()
	if old := s.mediaDecoder; old != nil {
		old.Close()
	}
	s.mediaDecoder = dec
	s.mu.Unlock()
	wantAudio := s.audioCfg && core.Shared() != nil && core.Shared().DecoderAvailable("aac-eld")
	opts := s.appleMediaOfferOptions(q, hasHEVC, hasH264, wantAudio)
	if err := s.c.StartMediaStream(opts, &appleMediaSink{s: s, dec: dec, pcm: make([]float32, 4800*2)}); err != nil {
		dec.Close()
		s.mu.Lock()
		if s.mediaDecoder == dec {
			s.mediaDecoder = nil
		}
		s.mu.Unlock()
		return
	}
	s.mediaActive.Store(true)
}

// SetQuality updates the VNC or Apple Screen Sharing quality preset live.
func (s *vncSession) SetQuality(q Quality) error {
	s.mu.Lock()
	prev := s.quality
	s.quality = q
	s.mu.Unlock()
	if prev == q {
		return nil
	}
	if s.c == nil {
		return nil
	}
	info := s.c.Info()
	if info.Dialect == rfb.DialectApple && info.Accepts(media.ClientMessageMediaStream) && s.hwCodec {
		if s.mediaActive.Load() {
			_ = s.c.StopMediaStream()
			s.mediaActive.Store(false)
		}
		if q != QualityLossless {
			s.tryStartAppleMedia(nil, q)
			return nil
		}
	}
	if err := s.c.SetQuality(rfbQualityFor(q)); err != nil {
		return err
	}
	return s.c.RequestRefresh()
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
	adec := s.audioDec
	s.audioDec = nil
	s.mu.Unlock()
	s.mediaActive.Store(false)
	s.audioOn.Store(false)
	if dec != nil {
		dec.Close()
	}
	if adec != nil {
		adec.Close()
	}
}

func (s *vncSession) SendPointer(x, y int, buttons uint8) error {
	return s.c.SendPointer(x, y, buttons, 0)
}

func (s *vncSession) SendScroll(x, y int, dx, dy float64) error {
	return s.SendScrollPrecise(x, y, dx, dy, false)
}

func (s *vncSession) SendScrollPrecise(x, y int, dx, dy float64, precise bool) error {
	// Convert Kyokai's viewport-delta convention (dx > 0 right, dy > 0 down)
	// to RFB / AppKit sign (deltaX > 0 left, deltaY > 0 up).
	wx, wy := -dx, -dy
	info := s.c.Info()
	if info.Dialect == rfb.DialectApple && !precise && !info.Accepts(0x17) {
		// Legacy Apple button-4/5 fallback uses applePointsPerPulse = 2; scale
		// a 20-point wheel notch to 6 points (3 pulses) instead of 10 pulses.
		wx *= 0.3
		wy *= 0.3
	}
	return s.c.SendScrollWithPrecision(x, y, wx, wy, precise)
}

// scanToQEMUXT converts a Windows/PC set-1 scan code (0xE0xx for extended
// keys, 0xE11D for Pause) into the RFB QEMU Extended Key Event XT keycode.
func scanToQEMUXT(scan uint16) uint32 {
	if scan == 0xE11D {
		return 0xC6
	}
	if (scan & 0xFF00) == 0xE000 {
		return uint32(0x80 | (scan & 0x7F))
	}
	return uint32(scan & 0x7F)
}

// pcScanToMacKeyCode maps standard PC set-1 scan codes to macOS virtual key
// codes for Apple Screen Sharing's encrypted key-code message (0x10).
var pcScanToMacKeyCode = map[uint16]uint16{
	0x01: 53, 0x02: 18, 0x03: 19, 0x04: 20, 0x05: 21, 0x06: 23, 0x07: 22, 0x08: 26, 0x09: 28, 0x0A: 25, 0x0B: 29,
	0x0C: 27, 0x0D: 24, 0x0E: 51, 0x0F: 48,
	0x10: 12, 0x11: 13, 0x12: 14, 0x13: 15, 0x14: 17, 0x15: 16, 0x16: 32, 0x17: 34, 0x18: 31, 0x19: 35, 0x1A: 33, 0x1B: 30, 0x1C: 36,
	0x1D: 59, 0x1E: 0, 0x1F: 1, 0x20: 2, 0x21: 3, 0x22: 5, 0x23: 4, 0x24: 38, 0x25: 40, 0x26: 37, 0x27: 41, 0x28: 39, 0x29: 50,
	0x2A: 56, 0x2B: 42, 0x2C: 6, 0x2D: 7, 0x2E: 8, 0x2F: 9, 0x30: 11, 0x31: 45, 0x32: 46, 0x33: 43, 0x34: 47, 0x35: 44,
	0x36: 60, 0x37: 67, 0x38: 58, 0x39: 49, 0x3A: 57,
	0x3B: 122, 0x3C: 120, 0x3D: 99, 0x3E: 118, 0x3F: 96, 0x40: 97, 0x41: 98, 0x42: 100, 0x43: 101, 0x44: 109,
	0x57: 103, 0x58: 111, 0x56: 10,
	0xE01C: 76, 0xE01D: 62, 0xE035: 75, 0xE038: 61,
	0xE047: 115, 0xE048: 126, 0xE049: 116, 0xE04B: 123, 0xE04D: 124, 0xE04F: 119, 0xE050: 125, 0xE051: 121,
	0xE052: 114, 0xE053: 117, 0xE05B: 55, 0xE05C: 54,
}

func (s *vncSession) SendKey(ev KeyEvent) error {
	if ev.ScanCode != 0 {
		if s.c.SupportsKeyCodes() {
			if macCode, ok := pcScanToMacKeyCode[ev.ScanCode]; ok {
				return s.c.SendKeyCode(macCode, rfb.KeyboardANSI, ev.Keysym, ev.Down)
			}
		} else if s.c.SupportsQEMUKeyEvent() {
			return s.c.SendQEMUKey(ev.Keysym, scanToQEMUXT(ev.ScanCode), ev.Down)
		}
	}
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
	return s.SetDisplayConfig(DisplayConfig{Width: width, Height: height, Scale: scale})
}

func (s *vncSession) SetDisplayConfig(cfg DisplayConfig) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil
	}
	if s.c == nil {
		cp := cfg
		s.mu.Lock()
		s.pendingDisplay = &cp
		s.mu.Unlock()
		return nil
	}
	info := s.c.Info()
	if info.Dialect == rfb.DialectApple && info.Accepts(0x1d) {
		lw, lh, density, maxW, maxH := planAppleVirtualDisplay(cfg)
		s.mu.Lock()
		s.pendingDisplay = nil
		s.mu.Unlock()
		s.appliedScale.Store(int32(SnapScale(cfg.Scale)))
		return s.c.SetVirtualDisplay(lw, lh, density, maxW, maxH)
	}
	if s.c.SupportsExtendedDesktopSize() {
		w, h := planStandardVNCDisplay(cfg)
		s.mu.Lock()
		s.pendingDisplay = nil
		s.mu.Unlock()
		if cfg.AutoScale || cfg.Scale <= 100 {
			s.appliedScale.Store(100)
		} else {
			s.appliedScale.Store(int32(SnapScale(cfg.Scale)))
		}
		if int(s.width.Load()) == w && int(s.height.Load()) == h {
			return nil
		}
		s.mu.Lock()
		if s.lastSentW == w && s.lastSentH == h {
			s.mu.Unlock()
			return nil
		}
		s.lastSentW, s.lastSentH = w, h
		s.mu.Unlock()
		return s.c.SetDesktopSize(w, h)
	}
	// Standard RFB servers advertise ExtendedDesktopSize in the first
	// FramebufferUpdate after Run() starts; hold the request and flush once ready.
	cp := cfg
	s.mu.Lock()
	s.pendingDisplay = &cp
	s.mu.Unlock()
	return nil
}

// flushPendingDisplay sends a queued standard-VNC SetDesktopSize request once
// the server has advertised ExtendedDesktopSize.
func (s *vncSession) flushPendingDisplay() {
	if s.c == nil || !s.c.SupportsExtendedDesktopSize() {
		return
	}
	s.mu.Lock()
	pending := s.pendingDisplay
	if pending != nil {
		s.pendingDisplay = nil
	}
	s.mu.Unlock()
	if pending != nil {
		_ = s.SetDisplayConfig(*pending)
	}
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
	s.mu.Lock()
	curScale := max(s.cursorScale, 1)
	s.mu.Unlock()
	return Stats{
		Protocol:            proto,
		Security:            info.SecurityType.String(),
		Codec:               codec,
		HardwareAccelerated: hw,
		Width:               int(s.width.Load()),
		Height:              int(s.height.Load()),
		Scale:               int(s.appliedScale.Load()),
		CursorScale:         curScale,
		FPS:                 fps,
		DecodeMS:            float64(s.decodeNanos.Load()) / 1e6,
		FramesDecoded:       frames,
		FramesDropped:       s.drops.Load(),
		AudioActive:         s.audioOn.Load(),
	}
}

type vncAdapter struct{ s *vncSession }

func (*vncAdapter) StateChanged(rfb.State) {}

func (a *vncAdapter) ResizeFramebuffer(w, h int) (*bgra.Image, error) {
	a.s.width.Store(int32(w))
	a.s.height.Store(int32(h))
	fb, err := a.s.handler.ResizeFramebuffer(w, h)
	if err == nil {
		a.s.flushPendingDisplay()
	}
	return fb, err
}

func (a *vncAdapter) FramebufferUpdated(u rfb.Update) {
	a.s.frames.Add(1)
	a.s.flushPendingDisplay()
	d := u.Dirty
	a.s.handler.FramebufferUpdated(image.Rect(d.X, d.Y, d.X+d.Width, d.Y+d.Height))
}

func (a *vncAdapter) CursorChanged(c *rfb.Cursor) {
	if c == nil {
		a.s.mu.Lock()
		a.s.rawCursor = nil
		a.s.mu.Unlock()
		a.s.handler.CursorChanged(nil)
		return
	}
	cur := c.Cursor
	a.s.mu.Lock()
	a.s.rawCursor = &cur
	factor := max(a.s.cursorScale, 1)
	a.s.mu.Unlock()
	a.s.handler.CursorChanged(scaleCursor(&cur, factor))
}

func (a *vncAdapter) CursorMoved(x, y int) { a.s.handler.CursorMoved(x, y) }

func (a *vncAdapter) DisplaysChanged(layout *rfb.DisplayLayout) {
	if layout == nil {
		return
	}
	displays := make([]DisplayInfo, 0, len(layout.Displays))
	pointsWide := layout.DesktopWidth
	for i, d := range layout.Displays {
		if d.ID == layout.Current && d.Logical.Width > 0 {
			pointsWide = d.Logical.Width
		}
		displays = append(displays, DisplayInfo{
			ID:     int(d.ID),
			Name:   "Display " + string(rune('1'+i)),
			Width:  d.Logical.Width,
			Height: d.Logical.Height,
			Active: d.ID == layout.Current,
		})
	}
	newCursorScale := 1
	if layout.FramebufferWidth > 0 && pointsWide > 0 {
		newCursorScale = max(1, int(math.Round(float64(layout.FramebufferWidth)/float64(pointsWide))))
	}
	a.s.mu.Lock()
	a.s.displays = displays
	scaleChanged := a.s.cursorScale != newCursorScale
	a.s.cursorScale = newCursorScale
	raw := a.s.rawCursor
	a.s.mu.Unlock()
	a.s.handler.DisplaysChanged(displays)
	if scaleChanged && raw != nil {
		a.s.handler.CursorChanged(scaleCursor(raw, newCursorScale))
	}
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

// appleMediaSink receives HEVC/H.264 access units and AAC-ELD system audio
// from an Apple High Performance media stream and decodes them into the RFB
// framebuffer and audio callback.
type appleMediaSink struct {
	s            *vncSession
	dec          *media.BandDecoder
	pcm          []float32
	pendingDirty image.Rectangle
}

func (m *appleMediaSink) VideoFormat(f media.VideoFormat) {
	m.dec.SetFormat(f)
	m.pendingDirty = image.Rectangle{}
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
	dstW := int(m.s.width.Load())
	dstH := int(m.s.height.Load())
	band, ok, err := m.dec.DecodeBand(unit, dstW, dstH)
	if err != nil {
		m.s.drops.Add(1)
		m.s.c.RequestMediaKeyframe()
		return
	}
	m.s.decodeNanos.Store(time.Since(start).Nanoseconds())
	if ok {
		var dirty image.Rectangle
		m.s.c.Framebuffer(func(fb *bgra.Image) {
			dirty = media.BlitBand(band, fb)
		})
		if !dirty.Empty() {
			m.pendingDirty = m.pendingDirty.Union(dirty)
		}
	}
	if unit.FrameEnd && !m.pendingDirty.Empty() {
		dirty := m.pendingDirty
		m.pendingDirty = image.Rectangle{}
		m.s.frames.Add(1)
		m.s.handler.FramebufferUpdated(dirty)
	}
}

func (m *appleMediaSink) AudioFormat(media.AudioFormat) {
	lib := core.Shared()
	if lib == nil {
		return
	}
	m.s.mu.Lock()
	already := m.s.audioDec != nil
	m.s.mu.Unlock()
	if already {
		return
	}
	dec, err := lib.OpenAudioCodec("aac-eld")
	if err != nil {
		return
	}
	m.s.mu.Lock()
	if m.s.audioDec == nil {
		m.s.audioDec = dec
		m.s.audioOn.Store(true)
		dec = nil
	}
	m.s.mu.Unlock()
	if dec != nil {
		dec.Close()
	}
}

func (m *appleMediaSink) AudioPacket(packet media.AudioPacket) {
	if len(packet.Data) == 0 {
		return
	}
	m.s.mu.Lock()
	dec := m.s.audioDec
	m.s.mu.Unlock()
	if dec == nil {
		return
	}
	if len(m.pcm) == 0 {
		m.pcm = make([]float32, 4800*2)
	}
	n, err := dec.Decode(packet.Data, m.pcm)
	if err == nil && n > 0 {
		m.s.handler.AudioReceived(slices.Clone(m.pcm[:n*2]))
	}
}

func (m *appleMediaSink) StreamStopped(err error) {
	// Seamless fallback: RFB client already called SetMediaStream(false) and
	// resumed Apple MVS / RFB pictures; just mark media inactive.
	m.s.mediaActive.Store(false)
}
