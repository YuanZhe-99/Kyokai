package gui

import (
	"context"
	"errors"
	"image"
	"net"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/remotedesk"
	"github.com/YuanZhe-99/Kyokai/internal/rfb"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// vncSignInError maps RFB sign-in errors to serviceTab sentinel errors.
func vncSignInError(err error, none bool) error {
	switch {
	case none && (errors.Is(err, rfb.ErrUnsupportedServer) || errors.Is(err, rfb.ErrAuthenticationFailed)):
		return errSignInRequired
	case errors.Is(err, rfb.ErrAuthenticationFailed), errors.Is(err, rfb.ErrPermissionDenied),
		errors.Is(err, rfb.ErrSignInDropped):
		return errSignInFailed
	}
	return err
}

func init() {
	serviceDials[serviceRDP] = dialRDP
	serviceDials[serviceVNC] = dialVNC
}

// The size Remote Desktop opens the other desktop at, and how long a
// sign-in may take.
const (
	rdpWidth, rdpHeight = 1600, 900
	remoteTimeout       = 30 * time.Second
)

// dialRDP is the Remote Desktop tab's serviceDial using the unified
// internal/remotedesk engine: NLA (CredSSP) with account credentials or TLS
// alone for the remote sign-in screen, zero-cgo hardware H.264/AVC420/AVC444
// via kyokai_core, dynamic resolution, remote cursor, audio, and TOFU cert
// verification.
func dialRDP(ctx context.Context, s *serviceTab, typed *credForm) (serviceClient, error) {
	return dialRemoteDesktop(ctx, s, typed, remotedesk.ProtocolRDP)
}

// dialVNC is the VNC / Apple Screen Sharing tab's serviceDial using the
// unified internal/remotedesk engine: Apple High Performance Screen Sharing
// (SRTP HEVC/H.264 over Kyokai's encrypted VNC UDP tunnel with automatic
// fallback to Apple MVS), RSA-AES, VeNCrypt X.509, Tight/Tight-JPEG,
// ExtendedDesktopSize dynamic resize, and TOFU host-key verification.
func dialVNC(ctx context.Context, s *serviceTab, typed *credForm) (serviceClient, error) {
	return dialRemoteDesktop(ctx, s, typed, remotedesk.ProtocolVNC)
}

// dialRemoteDesktop connects either RDP or VNC/Apple Screen Sharing through
// Kyokai's encrypted session tunnel using internal/remotedesk.
func dialRemoteDesktop(ctx context.Context, s *serviceTab, typed *credForm, proto remotedesk.Protocol) (serviceClient, error) {
	// Load kyokai_core eagerly so h264/hevc hardware decoders are available during negotiation.
	_, _ = coreLib()

	saved := s.savedCredential(ctx)
	plan, ok := s.ask(typed, saved)
	if !ok {
		return nil, errNeedSignIn
	}
	svcPrefs := s.app.serviceViewerPrefs(s.device, s.service)

	var auth remotedesk.AuthMethod
	switch plan.method {
	case methodNone:
		auth = remotedesk.AuthNone
	case methodPassword:
		auth = remotedesk.AuthPassword
	default:
		auth = remotedesk.AuthAccount
	}

	openTunnel := func(dctx context.Context) (net.Conn, error) {
		return s.app.link.Open(dctx, s.device, s.address, s.service)
	}
	conn, err := openTunnel(ctx)
	if err != nil {
		return nil, err
	}

	var pinnedKey string
	if saved != nil {
		pinnedKey = saved.HostKey
	}
	s.mu.Lock()
	trust := s.hostKey
	s.mu.Unlock()

	var seenKey string
	verifyHostKey := func(fp string, authenticated bool) error {
		if fp == "" {
			return nil
		}
		if fp != trust && pinnedKey != "" && fp != pinnedKey && !(proto == remotedesk.ProtocolRDP && authenticated) {
			s.mu.Lock()
			s.changed = fp
			s.mu.Unlock()
			return errHostKeyChanged
		}
		seenKey = fp
		return nil
	}

	sc := newScreen(s)
	sc.applyServicePrefs(svcPrefs)
	paneW, paneH, dipScale := s.home.Load().paneStageSize(s)
	sc.mu.Lock()
	sc.dipScale = max(dipScale, 1)
	if paneW > 0 && paneH > 0 {
		sc.stageBox = ui.Rect{W: paneW, H: paneH}
	}
	sc.mu.Unlock()
	initDisp, hasInitDisp := sc.initialDisplayConfig()
	cfg := remotedesk.Config{
		Protocol:       proto,
		Address:        s.address,
		Conn:           conn,
		DialConn:       openTunnel,
		AuthMethod:     auth,
		Username:       plan.user,
		Domain:         plan.domain,
		Password:       plan.password,
		ClientName:     "Kyokai",
		Width:          initDisp.Width,
		Height:         initDisp.Height,
		Scale:          initDisp.Scale,
		AutoScale:      initDisp.AutoScale,
		DynamicDisplay: hasInitDisp,
		Clipboard:      true,
		Audio:          true,
		Quality:        remotedesk.Quality(svcPrefs.Quality),
		MaxFPS:         svcPrefs.MaxFPS,
		HardwareCodec:  !svcPrefs.DisableHardwareCodec,
		VerifyHostKey:  verifyHostKey,
		DialTimeout:    remoteTimeout,
	}

	dialCtx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	sess, err := remotedesk.Dial(dialCtx, cfg, unifiedEvents{sc: sc})
	if err != nil {
		return nil, mapRemoteDeskError(err)
	}
	sc.desk = unifiedDesk{sess: sess}
	if hasInitDisp {
		sc.mu.Lock()
		sc.lastReq = initDisp
		sc.mu.Unlock()
	}
	sc.scheduleDisplaySync(true)
	cr := kept(plan, typed != nil)
	if cr == nil && seenKey != "" && seenKey != pinnedKey {
		cr = &localapi.Credentials{User: plan.user, Domain: plan.domain, Method: plan.method}
	}
	if cr != nil {
		if seenKey != "" {
			cr.HostKey = seenKey
		}
		_ = s.app.link.SaveCredential(ctx, s.device, s.service, *cr)
	}
	go func() {
		err := guard(sess.Run)
		note := L.ServiceEnded()
		switch {
		case errors.Is(err, errUnreadable):
			note = L.ServiceUnreadable()
		case remotedesk.IsKind(err, remotedesk.ErrPeerReplaced):
			note = L.ServiceReplaced()
		}
		s.ended(sc, note)
	}()
	return sc, nil
}

// mapRemoteDeskError translates unified remotedesk errors into serviceTab's
// sentinel errors so the sign-in form and error banner show exact guidance.
func mapRemoteDeskError(err error) error {
	switch {
	case errors.Is(err, errHostKeyChanged), remotedesk.IsKind(err, remotedesk.ErrHostKeyChanged):
		return errHostKeyChanged
	case remotedesk.IsKind(err, remotedesk.ErrNoSecureAuth):
		return errNoSecureSignIn
	case remotedesk.IsKind(err, remotedesk.ErrAuthRequired):
		return errSignInRequired
	case remotedesk.IsKind(err, remotedesk.ErrAuthFailed), remotedesk.IsKind(err, remotedesk.ErrPermissionDenied):
		return errSignInFailed
	default:
		return err
	}
}

// unifiedDesk adapts remotedesk.Session to screenClient's remoteDesk interface.
type unifiedDesk struct{ sess remotedesk.Session }

func (d unifiedDesk) pointer(x, y int, buttons uint8) error { return d.sess.SendPointer(x, y, buttons) }
func (d unifiedDesk) scroll(x, y int, dx, dy float64, precise bool) error {
	return d.sess.SendScrollPrecise(x, y, dx, dy, precise)
}
func (d unifiedDesk) key(k remoteKey, down bool) error {
	return d.sess.SendKey(remotedesk.KeyEvent{ScanCode: uint16(k.scan), Keysym: k.sym, Down: down})
}
func (d unifiedDesk) text(s string) error         { return d.sess.SendText(s) }
func (d unifiedDesk) clipboard(text string) error { return d.sess.SetClipboard(text) }
func (d unifiedDesk) setDisplay(cfg remotedesk.DisplayConfig) error {
	return d.sess.SetDisplayConfig(cfg)
}
func (d unifiedDesk) setQuality(q remotedesk.Quality) error { return d.sess.SetQuality(q) }
func (d unifiedDesk) selectDisplay(index int) error         { return d.sess.SelectDisplay(index) }
func (d unifiedDesk) displays() []remotedesk.DisplayInfo {
	return d.sess.Displays()
}
func (d unifiedDesk) stats() remotedesk.Stats { return d.sess.Stats() }
func (d unifiedDesk) close()                  { _ = d.sess.Close() }

// unifiedEvents forwards remotedesk.Handler callbacks into screenClient.
type unifiedEvents struct{ sc *screenClient }

func (e unifiedEvents) ResizeFramebuffer(w, h int) (*bgra.Image, error) {
	return e.sc.resize(w, h), nil
}
func (e unifiedEvents) FramebufferUpdated(r image.Rectangle)       { e.sc.updated(r) }
func (e unifiedEvents) CursorChanged(c *bgra.Cursor)               { e.sc.cursorChanged(c) }
func (e unifiedEvents) CursorMoved(x, y int)                       { e.sc.cursorMoved(x, y) }
func (e unifiedEvents) DisplaysChanged(d []remotedesk.DisplayInfo) { e.sc.displaysChanged(d) }
func (e unifiedEvents) ClipboardReceived(text string)              { e.sc.remoteClipboard(text) }
func (e unifiedEvents) AudioReceived(pcm []float32)                { e.sc.audioReceived(pcm) }
