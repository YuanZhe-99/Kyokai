// Package androidhost bridges the Android OS services that Kyokai's controller
// uses: the Keystore-wrapped master key, the session foreground service and
// wake lock, MediaCodec decoder capabilities and Opus audio playback,
// clipboard image timestamps, and foldable hinge posture.
package androidhost

import "io"

// RawTouch describes a multi-touch or pointer action captured on Android's
// SurfaceView in DIPs (matching MyGo's window coordinates).
type RawTouch struct {
	// Phase is "down", "move", "up" or "cancel".
	Phase string
	// Kind is "touch", "mouse" or "pen".
	Kind string
	// Zone is 1 for the main remote-screen stage or 2 for the split-keyboard
	// center touchpad.
	Zone int
	// ID is the pointer's stable ID from ACTION_DOWN to ACTION_UP.
	ID int
	// X and Y are window coordinates in DIPs.
	X, Y float64
	// Buttons is MotionEvent.buttonState for mice/styluses.
	Buttons int
}

// Host provides Android platform services to the controller GUI and engine.
//
//mygo:native
type Host interface {
	// Info returns the Android build, paths and model description.
	Info() (DeviceInfo, error)
	// MasterKey returns or creates the 32-byte master key (base64) wrapped
	// under Android Keystore alias "kyokai-master", or "" when unavailable.
	MasterKey() string
	// Decoders enumerates the H.264 and HEVC MediaCodec decoders available
	// on this device, hardware first.
	Decoders() []DecoderCap
	// SetSessions confirms foreground service and wake lock ownership, or their
	// release for empty text. A pending start or stale generation returns false.
	// The localized channel label is independent of remote device names.
	SetSessions(text string, channel string, generation int64) bool
	// ClipboardImage reads an image from the Android clipboard when its
	// URI+timestamp mark differs from unless, returning the mark and PNG
	// bytes (empty PNG when unchanged or not an image).
	ClipboardImage(unless string) ClipImage
	// SetClipboardImage writes PNG bytes to the Android clipboard and
	// returns its URI+timestamp mark so it is not echoed back.
	SetClipboardImage(png []byte) string
	// DynamicPalette returns Android 12+ (API 31+) Material You tonal palette
	// tokens derived from the system wallpaper, or Available=false earlier.
	DynamicPalette() MaterialPalette
	// WatchPosture observes foldable hinge angle and Jetpack Window
	// half-opened folding features until the returned closer is closed.
	WatchPosture(onChange func(Posture)) io.Closer
	// WatchTouch registers the persistent multi-touch/pointer callback used by
	// Android's SurfaceView TouchBridge until the returned closer is closed.
	WatchTouch(onTouch func(RawTouch)) io.Closer
	// WatchTaskRemoved registers a callback invoked when the user swipes
	// Kyokai away from Android's Recents screen (onTaskRemoved) so sessions
	// and the EasyTier network can be closed cleanly before the process exits.
	WatchTaskRemoved(onRemoved func()) io.Closer
	// SetTouchBounds configures capture state and window-DIP regions (r1 for
	// the remote screen stage, r2 for an optional keyboard touchpad, ex1/ex2 for
	// overlay toolbar and zoom pill exclusions) without reallocating callbacks.
	SetTouchBounds(capture bool, r1L, r1T, r1R, r1B, r2L, r2T, r2R, r2B, ex1L, ex1T, ex1R, ex1B, ex2L, ex2T, ex2R, ex2B float64)
	// OpenSound opens a low-latency Opus 48 kHz stereo MediaCodec +
	// AudioTrack player for a host's sound stream.
	OpenSound() (SoundPlayer, error)
	// ResolveNodeID computes and persists this Android device's unified 16-hex
	// MyGo NodeID via Earliest-Timestamp-Wins consensus across verified
	// official sibling MyGoIdentityProvider authorities bound to ANDROID_ID.
	ResolveNodeID() (string, error)
	// WatchNodeID registers a callback invoked whenever Android sibling
	// identity consensus converges this device's canonical 16-hex NodeID in
	// place (including incoming push updates via MyGoIdentityProvider.call or
	// foreground resume checks), until the returned closer is closed.
	WatchNodeID(onChange func(nodeID string)) io.Closer
	// OpenBridgeFD binds EasyTier MyGo's exported BridgeService and returns a
	// detached AF_UNIX socketpair file descriptor owned by the caller.
	OpenBridgeFD() (int, error)
	// CloseBridge unbinds any active ServiceConnection to EasyTier MyGo so
	// idle backgrounded Kyokai holds zero Binder references (0% CPU / 0 mAh).
	CloseBridge()
	// WatchForeground attaches Android Activity lifecycle callbacks and invokes
	// onChange whenever Kyokai transitions between foreground and background.
	WatchForeground(onChange func(foreground bool)) io.Closer
	// LinkSnapshotsJSON returns active ConnectivityManager link properties as a
	// JSON array matching []androidbridge.LinkSnapshot for Android 11+ netaddr.
	LinkSnapshotsJSON() string
}

// MaterialPalette carries Android 12+ Material You light and dark tonal color
// roles as packed ARGB uint32 values (0xAARRGGBB).
type MaterialPalette struct {
	Available                    bool
	PrimaryLight                 uint32
	OnPrimaryLight               uint32
	PrimaryContainerLight        uint32
	OnPrimaryContainerLight      uint32
	SecondaryContainerLight      uint32
	OnSecondaryContainerLight    uint32
	SurfaceLight                 uint32
	SurfaceContainerLowestLight  uint32
	SurfaceContainerLowLight     uint32
	SurfaceContainerLight        uint32
	SurfaceContainerHighLight    uint32
	SurfaceContainerHighestLight uint32
	OnSurfaceLight               uint32
	OnSurfaceVariantLight        uint32
	OutlineLight                 uint32
	OutlineVariantLight          uint32
	PrimaryDark                  uint32
	OnPrimaryDark                uint32
	PrimaryContainerDark         uint32
	OnPrimaryContainerDark       uint32
	SecondaryContainerDark       uint32
	OnSecondaryContainerDark     uint32
	SurfaceDark                  uint32
	SurfaceContainerLowestDark   uint32
	SurfaceContainerLowDark      uint32
	SurfaceContainerDark         uint32
	SurfaceContainerHighDark     uint32
	SurfaceContainerHighestDark  uint32
	OnSurfaceDark                uint32
	OnSurfaceVariantDark         uint32
	OutlineDark                  uint32
	OutlineVariantDark           uint32
}

// SoundPlayer decodes and plays 10 ms 48 kHz stereo Opus packets.
type SoundPlayer interface {
	io.Closer
	// Feed queues one Opus packet; packets older than 200 ms are dropped.
	Feed(packet []byte)
}

// DeviceInfo describes the Android device and app directories.
type DeviceInfo struct {
	AndroidVersion string
	SDK            int
	Manufacturer   string
	Model          string
	ABIs           string
	FilesDir       string
	NoBackupDir    string
	CacheDir       string
	NativeLibDir   string
	HasHingeSensor bool
}

// DecoderCap describes the preferred decoder for a video codec ("hevc" or "h264").
type DecoderCap struct {
	Codec     string
	Name      string
	Hardware  bool
	MaxWidth  int
	MaxHeight int
}

// ClipImage holds the Android clipboard's current image mark and PNG bytes.
type ClipImage struct {
	Mark string
	PNG  []byte
}

// Posture reports a foldable device's hinge state for navigation and laptop mode.
type Posture struct {
	// HalfOpened is true when Jetpack Window reports a HALF_OPENED
	// fold, or a non-vertical hinge sensor is between 30° and 150°.
	HalfOpened bool
	// HingeTop and HingeBottom are the fold's start and end in window pixels.
	// A vertical fold reports left and right. A sensor alone reports zeroes.
	HingeTop    int
	HingeBottom int
	// Angle is the raw hinge angle in degrees (-1 when unavailable).
	Angle float64
	// Orientation is "horizontal", "vertical", or "" when unfolded/flat.
	Orientation string
}
