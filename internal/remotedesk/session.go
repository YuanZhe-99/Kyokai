// Package remotedesk unifies Kyokai's Remote Desktop (RDP), Apple Screen
// Sharing (RFB 003.889 High Performance & MVS), and standard VNC (RFB 3.3–3.8)
// clients behind one session lifecycle, display, cursor, audio, input, TOFU
// verification, error taxonomy, and live statistics interface.
package remotedesk

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"net"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
)

// Protocol identifies which remote desktop protocol a session runs.
type Protocol string

const (
	ProtocolRDP Protocol = "rdp"
	ProtocolVNC Protocol = "vnc"
)

// AuthMethod selects how the client authenticates to the remote desktop server.
type AuthMethod string

const (
	AuthNone     AuthMethod = "none"
	AuthPassword AuthMethod = "password"
	AuthAccount  AuthMethod = "account"
)

// ErrKind classifies user-facing remote desktop failures without leaking
// internal wire codes or credentials.
type ErrKind int

const (
	ErrUnknown ErrKind = iota
	ErrAuthFailed
	ErrAuthRequired
	ErrNoSecureAuth
	ErrHostKeyChanged
	ErrPeerReplaced
	ErrPeerDisconnected
	ErrPermissionDenied
	ErrClosedBeforeGreeting
	ErrServerRefused
	ErrUnsupportedServer
	ErrProtocol
)

// Error is a classified remote desktop failure with redacted diagnostic detail.
type Error struct {
	Kind        ErrKind
	Reason      string
	Fingerprint string
	Cause       error
}

// Error returns a concise, redacted description of the failure.
func (e *Error) Error() string {
	if e.Reason != "" {
		return e.Reason
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return fmt.Sprintf("remotedesk error (%d)", e.Kind)
}

// Unwrap returns the underlying cause for errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Cause }

// IsKind reports whether err is a *remotedesk.Error with the given Kind.
func IsKind(err error, kind ErrKind) bool {
	var re *Error
	return errors.As(err, &re) && re.Kind == kind
}

// DisplayConfig describes a requested remote desktop pixel resolution and UI
// scale factor.
type DisplayConfig struct {
	// Width and Height are the target framebuffer pixel dimensions.
	Width  int
	Height int
	// Scale is the requested UI scale percentage (100..500). When AutoScale is
	// true, Scale holds the controller display's physical DPI percentage (e.g.
	// 200 on a 2x Retina display): DPI-aware protocols (RDP and Apple Virtual
	// Display) apply Scale for native HiDPI rendering, while DPI-unaware
	// standard VNC (ExtendedDesktopSize) keeps full 1:1 physical Width x Height
	// pixels instead of downscaling. When AutoScale is false and Scale > 100,
	// standard VNC scales Width x Height by 100/Scale so users can enlarge an
	// unscaled X11/VNC desktop.
	Scale     int
	AutoScale bool
}

// Quality selects the target visual quality and bandwidth profile for VNC and
// Apple Screen Sharing sessions.
type Quality string

const (
	QualityAuto     Quality = ""
	QualityLow      Quality = "low"
	QualityBalanced Quality = "balanced"
	QualityHigh     Quality = "high"
	QualityUltra    Quality = "ultra"
	QualityLossless Quality = "lossless"
)

// Config describes how to open a unified remote desktop session over an
// existing Kyokai tunnel (Conn) or dialer (DialConn).
type Config struct {
	Protocol       Protocol
	Address        string
	Conn           net.Conn
	DialConn       func(ctx context.Context) (net.Conn, error)
	AuthMethod     AuthMethod
	Username       string
	Domain         string
	Password       string
	ClientName     string
	Width          int
	Height         int
	Scale          int
	AutoScale      bool
	DynamicDisplay bool
	Clipboard      bool
	Audio          bool
	// Quality selects the bandwidth/encoding quality preset for VNC and Apple
	// Screen Sharing (Auto, Low, Balanced, High, Ultra, Lossless).
	Quality Quality
	// MaxFPS caps the target refresh rate for Apple Screen Sharing (30 or 60; 0 = Auto/60).
	MaxFPS int
	// HardwareCodec enables hardware video decoding (RDP AVC420/AVC444 and
	// Apple High Performance HEVC/H.264) when kyokai_core provides a decoder.
	HardwareCodec bool
	// VerifyHostKey checks the server's certificate or RSA key fingerprint
	// ("sha256:<HEX>"). authenticated is true when NLA/CredSSP already proved
	// the server's identity (allowing safe TOFU rotation on RDP).
	VerifyHostKey func(fingerprint string, authenticated bool) error
	DialTimeout   time.Duration
	Logger        *slog.Logger
}

// DisplayInfo describes one display exposed by the remote host (e.g. macOS
// multi-display Screen Sharing).
type DisplayInfo struct {
	ID     int
	Name   string
	Width  int
	Height int
	Active bool
}

// KeyEvent carries both a Windows-style scan code (for RDP) and an X11 keysym
// (for VNC / Apple Screen Sharing).
type KeyEvent struct {
	ScanCode uint16
	Keysym   uint32
	Down     bool
}

// TouchEvent describes one multi-touch contact update.
type TouchEvent struct {
	ID    int64
	Phase uint8 // 1=began, 2=moved, 3=ended, 4=cancelled
	X     int
	Y     int
}

// Stats is a snapshot of live protocol, codec, latency, and frame statistics
// for the Debug HUD and diagnostic logs.
type Stats struct {
	Protocol            string
	Security            string
	Codec               string
	HardwareAccelerated bool
	Width               int
	Height              int
	Scale               int
	CursorScale         int
	FPS                 float64
	BitrateKbps         float64
	RTT                 time.Duration
	RTTKnown            bool
	DecodeMS            float64
	FramesDecoded       uint64
	FramesDropped       uint64
	AudioActive         bool
}

// Handler receives decoded frames, remote cursor updates, display layouts,
// clipboard text, and 48 kHz stereo float32 audio chunks from a Session.
type Handler interface {
	ResizeFramebuffer(width, height int) (*bgra.Image, error)
	FramebufferUpdated(rect image.Rectangle)
	CursorChanged(cursor *bgra.Cursor)
	CursorMoved(x, y int)
	DisplaysChanged(displays []DisplayInfo)
	ClipboardReceived(text string)
	AudioReceived(pcm48kStereo []float32)
}

// Session is a live unified RDP, Apple Screen Sharing, or VNC session.
type Session interface {
	// Run drives the session receive loop until Close or a fatal error.
	Run() error
	// Close ends the session and releases all transport and decoder resources.
	Close() error
	// SendPointer sends pointer coordinates and button mask (1=left, 2=middle, 4=right).
	SendPointer(x, y int, buttons uint8) error
	// SendScroll sends discrete scroll deltas at (x, y), where dx > 0 scrolls
	// right (viewport moves right) and dy > 0 scrolls down (viewport moves down).
	SendScroll(x, y int, dx, dy float64) error
	// SendScrollPrecise sends scroll deltas at (x, y) using the same viewport
	// sign convention (dx > 0 right, dy > 0 down); precise is true for smooth
	// trackpad deltas and false for discrete mouse-wheel notches.
	SendScrollPrecise(x, y int, dx, dy float64, precise bool) error
	// SendKey sends a key press or release.
	SendKey(ev KeyEvent) error
	// SendText sends Unicode text input.
	SendText(text string) error
	// SendTouch sends touch contact updates when supported.
	SendTouch(touches []TouchEvent) error
	// SetClipboard pushes UTF-8 text to the remote desktop's clipboard.
	SetClipboard(text string) error
	// SetDisplay requests a dynamic desktop resolution/scale change when supported.
	SetDisplay(width, height, scale int) error
	// SetDisplayConfig requests a dynamic desktop resolution/scale change with
	// explicit vs controller-DPI AutoScale semantics.
	SetDisplayConfig(cfg DisplayConfig) error
	// SetQuality updates the active visual quality / bandwidth profile live.
	SetQuality(q Quality) error
	// SelectDisplay switches the active display on multi-display hosts.
	SelectDisplay(index int) error
	// Displays returns the currently known remote displays.
	Displays() []DisplayInfo
	// Stats returns the latest live protocol, codec, FPS, and latency metrics.
	Stats() Stats
}

// Dial connects a unified remote desktop session using cfg and streams events
// to handler.
func Dial(ctx context.Context, cfg Config, handler Handler) (Session, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.ClientName == "" {
		cfg.ClientName = "Kyokai"
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 30 * time.Second
	}
	switch cfg.Protocol {
	case ProtocolRDP:
		return dialRDP(ctx, cfg, handler)
	case ProtocolVNC:
		return dialVNC(ctx, cfg, handler)
	default:
		return nil, &Error{Kind: ErrUnsupportedServer, Reason: "unsupported remote desktop protocol"}
	}
}
