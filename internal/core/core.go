// Package core loads the Rust core library (kyokai_core) with purego and
// calls its C ABI (doc/en-us/architecture.md, "FFI"): JSON requests in,
// JSON responses out, integers and pointers only.
package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

// ABIVersion is the C ABI this package speaks; the library must report the
// same one.
const ABIVersion = 11

// LibraryName is the file name of the core library on this platform.
func LibraryName() string {
	switch runtime.GOOS {
	case "windows":
		return "kyokai_core.dll"
	case "darwin":
		return "libkyokai_core.dylib"
	}
	return "libkyokai_core.so"
}

// HelperBundle is the macOS bundle beside kyokai-svc that holds the core
// library and the helper's own engine (doc/en-us/run-modes.md).
const HelperBundle = "Kyokai Helper.app"

// LibraryPath is the core library for an engine in dir: next to it, or on
// macOS in the Kyokai Helper bundle beside it.
func LibraryPath(dir string) string {
	p := filepath.Join(dir, LibraryName())
	if runtime.GOOS == "darwin" {
		if _, err := os.Stat(p); err != nil {
			return filepath.Join(dir, HelperBundle, "Contents", "MacOS", LibraryName())
		}
	}
	return p
}

// Lib is a loaded core library.
type Lib struct {
	abiVersion, start, call, stop, free             uintptr
	mediaRead, mediaWrite                           uintptr
	decOpen, decDecode, decClose, decInfo, decAvail uintptr
	audOpen, audOpenCodec, audDecode, audClose      uintptr
	kbGrab, kbRead, kbState, privacy                uintptr
	ptrGrab, ptrRead                                uintptr
	// mu lets calls run together (each takes it for reading: the core
	// guards its own state, and a slow call such as tunnel.wait or
	// session.identify holds none of the core's locks meanwhile) and lets
	// Stop wait for them (it takes it for writing).
	mu sync.RWMutex
	// kbBuf receives a keyboard state. It lives in the Lib (on the heap,
	// which never moves) rather than on a goroutine stack, which may move
	// between converting its address to a uintptr and the C call. Guarded
	// by kbMu.
	kbMu   sync.Mutex
	kbBuf  [256]byte
	ptrMu  sync.Mutex
	ptrBuf [2]int32
}

// outSlot receives one call's response buffer. Each call takes its own
// from outSlots: pooled objects live on the heap, which never moves, unlike
// a goroutine stack, which may move between converting an address to a
// uintptr and the C call.
type outSlot struct {
	ptr *byte
	len uintptr
}

// outSlots are the response slots of calls, reused.
var outSlots = sync.Pool{New: func() any { return new(outSlot) }}

// Config is what the core starts with.
type Config struct {
	// Version is the product version (internal/version).
	Version string `json:"version"`
	// StateDir holds this installation's secrets and identity.
	StateDir string `json:"state_dir"`
	// Profile keys the OS credential store entry of a development instance.
	Profile string `json:"profile,omitempty"`
	// NodeID supplies this device's deterministic 16-lowercase-hex MyGo NodeID.
	NodeID string `json:"node_id,omitempty"`
	// Hardware supplies the local maker and model. Omission keeps the ABI 11 probe.
	Hardware *[2]string `json:"hardware,omitempty"`
	// Agent, set when the engine is the privileged helper, is the kyokai-svc
	// the core starts as the session agent in the console session.
	Agent string `json:"agent,omitempty"`
	// MasterKey, set on Android, is the base64 32-byte key wrapped by the
	// Android Keystore; empty keeps secrets in memory only.
	MasterKey string `json:"master_key,omitempty"`
	// HelperKey is the unsealed Linux service key, encoded only for the in-process call.
	HelperKey []byte `json:"helper_key,omitempty"`
	// CacheDir, set on Android, is the app's cache folder where received
	// clipboard files are written.
	CacheDir string `json:"cache_dir,omitempty"`
}

// Status is the core's state as hosts show it; it never holds a secret.
type Status struct {
	Version        string            `json:"version"`
	ABI            int               `json:"abi"`
	DeviceID       string            `json:"device_id"`
	NodeID         string            `json:"node_id,omitempty"`
	LegacyDeviceID string            `json:"legacy_device_id,omitempty"`
	PromotedIDs    map[string]string `json:"promoted_ids,omitempty"`
	Fingerprint    string            `json:"fingerprint"`
	PQFingerprint  string            `json:"pq_fingerprint,omitempty"`
	RequirePQ      bool              `json:"require_pq,omitempty"`
	StateDir       string            `json:"state_dir"`
	// Persistence is "os-store", "memory-only", "unreadable" or "denied"
	// (macOS: the Keychain refused the key).
	Persistence    string `json:"persistence"`
	PasswordSerial uint64 `json:"password_serial"`
	// Network is the EasyTier node's status, decoded by the host.
	Network json.RawMessage `json:"network"`
	// PermanentPassword says whether a permanent password is set.
	PermanentPassword bool `json:"permanent_password"`
	// PasswordGrants are the permissions a correct password grants without
	// asking.
	PasswordGrants []string `json:"password_grants"`
	// PasswordMode and WithoutAsking are the access settings
	// (access.settings).
	PasswordMode  string `json:"password_mode"`
	WithoutAsking bool   `json:"without_asking"`
	// ByAddress is decoded by the host (localapi.ByAddress).
	ByAddress json.RawMessage `json:"by_address"`
	// ServicePorts are the ports of the host's services in effect
	// (localapi.ServicePorts).
	ServicePorts struct {
		SSH int `json:"ssh"`
		RDP int `json:"rdp"`
		VNC int `json:"vnc"`
	} `json:"service_ports"`
	// Nanokvm is the NanoKVM USB the host offers (localapi.Nanokvm), null
	// where there is none.
	Nanokvm *struct {
		On     bool   `json:"on"`
		Video  string `json:"video"`
		Serial string `json:"serial"`
		Layout string `json:"layout,omitempty"`
	} `json:"nanokvm"`
	// KeepsHistory: the connection history is written to the store (off
	// with No logs).
	KeepsHistory bool `json:"keeps_history"`
	// Protected: protected mode is on.
	Protected bool `json:"protected"`
	// Permissions are the system's privacy permissions (macOS), or null;
	// decoded by the host.
	Permissions json.RawMessage `json:"permissions"`
	// Requests and Sessions are decoded by the host (localapi types).
	Requests json.RawMessage `json:"requests"`
	Sessions json.RawMessage `json:"sessions"`
	Recent   json.RawMessage `json:"recent"`
	// Watching and Watchers are the status watches, decoded by the host.
	Watching json.RawMessage `json:"watching"`
	Watchers json.RawMessage `json:"watchers"`
	// LegacyAI reports whether legacy AI files or API keys remain on disk.
	LegacyAI bool `json:"legacy_ai"`
	// Name is the chosen friendly name; PublishName: it shows in the
	// networks before any login; About is decoded by the host.
	Name        string          `json:"name"`
	PublishName bool            `json:"publish_name"`
	About       json.RawMessage `json:"about"`
}

// Load opens the library at path (absolute, or SONAME on Android where the
// library stays inside the APK) and checks its ABI version.
// Side effects: maps the library into the process for its lifetime.
func Load(path string) (*Lib, error) {
	if runtime.GOOS == "android" && !filepath.IsAbs(path) {
		if path == "" {
			path = LibraryName()
		}
	} else {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("core library path must be absolute: %s", path)
		}
		if _, err := os.Stat(path); err != nil {
			return nil, fmt.Errorf("core library: %w", err)
		}
	}
	h, err := open(path)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", filepath.Base(path), err)
	}
	l := &Lib{}
	for name, dst := range map[string]*uintptr{
		"kyokai_abi_version": &l.abiVersion, "kyokai_start": &l.start, "kyokai_call": &l.call,
		"kyokai_stop": &l.stop, "kyokai_free": &l.free,
		"kyokai_media_read": &l.mediaRead, "kyokai_media_write": &l.mediaWrite,
		"kyokai_decoder_open": &l.decOpen, "kyokai_decoder_decode": &l.decDecode, "kyokai_decoder_close": &l.decClose,
		"kyokai_decoder_info": &l.decInfo, "kyokai_decoder_available": &l.decAvail,
		"kyokai_audio_open": &l.audOpen, "kyokai_audio_open_codec": &l.audOpenCodec,
		"kyokai_audio_decode": &l.audDecode, "kyokai_audio_close": &l.audClose,
		"kyokai_keyboard_grab": &l.kbGrab, "kyokai_keyboard_read": &l.kbRead, "kyokai_keyboard_state": &l.kbState,
		"kyokai_pointer_grab": &l.ptrGrab, "kyokai_pointer_read": &l.ptrRead,
		"kyokai_privacy_request": &l.privacy,
	} {
		if *dst, err = symbol(h, name); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	if v := uint32(syscallN(l.abiVersion)); v != ABIVersion {
		return nil, fmt.Errorf("core library ABI %d, expected %d", v, ABIVersion)
	}
	return l, nil
}

// Start starts the core and returns its first status.
// Side effects: creates the state directory and the device identity.
func (l *Lib) Start(cfg Config) (Status, error) {
	var st Status
	return st, l.exchange(l.start, cfg, &st)
}

// Call runs a core method and decodes its result into out (nil discards it).
func (l *Lib) Call(method string, params, out any) error {
	return l.exchange(l.call, struct {
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}{method, params}, out)
}

// Stop stops the core, dropping its in-memory secrets.
// Notes: waits for the calls in progress to return, and holds new ones
// until the core has stopped.
func (l *Lib) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	syscallN(l.stop)
}

// exchange marshals req, calls fn (kyokai_start or kyokai_call), frees the
// response buffer and decodes its result into out.
// Notes: calls from several goroutines run in the core together:
// kyokai_start and kyokai_call may be entered concurrently (the core keeps
// its state behind its own lock and allocates each response).
func (l *Lib) exchange(fn uintptr, req, out any) error {
	in, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if fn == l.start {
		defer clear(in)
	}
	slot := outSlots.Get().(*outSlot)
	slot.ptr, slot.len = nil, 0
	l.mu.RLock()
	rc := int32(syscallN(fn, uintptr(unsafe.Pointer(unsafe.SliceData(in))), uintptr(len(in)),
		uintptr(unsafe.Pointer(&slot.ptr)), uintptr(unsafe.Pointer(&slot.len))))
	l.mu.RUnlock()
	runtime.KeepAlive(in)
	outPtr, outLen := slot.ptr, slot.len
	slot.ptr, slot.len = nil, 0
	outSlots.Put(slot)
	if rc != 0 || outPtr == nil {
		return fmt.Errorf("core call failed (code %d, response %t)", rc, outPtr != nil)
	}
	data := string(unsafe.Slice(outPtr, outLen)) // copy before freeing
	syscallN(l.free, uintptr(unsafe.Pointer(outPtr)), outLen)
	var resp struct {
		OK     bool            `json:"ok"`
		Error  string          `json:"error"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(data), &resp); err != nil {
		return fmt.Errorf("core response: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Result, out)
}

// Media errors from MediaRead and MediaWrite.
var (
	ErrMediaTimeout = errors.New("no media within the timeout")
	ErrMediaEnded   = errors.New("the session's media ended")
	ErrMediaTooBig  = errors.New("media packet larger than the buffer")
	// ErrMediaBehind: the session is behind and left a pointer move out (a
	// newer one follows); the session goes on.
	ErrMediaBehind = errors.New("the session is behind; the pointer move was left out")
)

// MediaRead waits up to timeout for the next media packet of a controller
// session and copies it into buf.
// Returns: the packet's length, or ErrMediaTimeout, ErrMediaEnded or
// ErrMediaTooBig (that packet is dropped).
// Notes: blocks its goroutine's OS thread; it takes neither the Lib's lock
// nor the core's, so calls go on meanwhile. buf must be heap memory (any slice from
// make is), which never moves during the call.
func (l *Lib) MediaRead(session uint64, buf []byte, timeout time.Duration) (int, error) {
	if len(buf) == 0 {
		return 0, ErrMediaTooBig
	}
	n := int64(syscallN(l.mediaRead, uintptr(session), uintptr(unsafe.Pointer(unsafe.SliceData(buf))),
		uintptr(len(buf)), uintptr(timeout.Milliseconds())))
	runtime.KeepAlive(buf)
	switch {
	case n >= 0:
		return int(n), nil
	case n == -1:
		return 0, ErrMediaTimeout
	case n == -3:
		return 0, ErrMediaTooBig
	}
	return 0, ErrMediaEnded
}

// MediaWrite passes one packet from the GUI (a control message) to a
// controller session.
// Returns: nil, ErrMediaEnded, or ErrMediaBehind for a pointer move left out.
// Notes: any packet but a pointer move waits until the session takes it.
func (l *Lib) MediaWrite(session uint64, packet []byte) error {
	if len(packet) == 0 {
		return errors.New("empty media packet")
	}
	rc := int32(syscallN(l.mediaWrite, uintptr(session), uintptr(unsafe.Pointer(unsafe.SliceData(packet))), uintptr(len(packet))))
	runtime.KeepAlive(packet)
	switch rc {
	case 0:
		return nil
	case -1:
		return errors.New("malformed media packet")
	case -3:
		return ErrMediaBehind
	}
	return ErrMediaEnded
}

// Decoder is a viewer decoder in the core. It is tied to the thread that
// opened it: use it from one goroutine with runtime.LockOSThread.
type Decoder struct {
	l  *Lib
	id uint64
	// size receives the picture's width and height, and info the decoder's
	// description. They live in the Decoder (a heap object, which never
	// moves) rather than on a goroutine stack.
	size [2]uint32
	info [128]byte
}

// OpenDecoder opens a viewer decoder for a stream (the media VideoStart
// JSON). It needs no started core: the GUI loads the library only for this.
func (l *Lib) OpenDecoder(start []byte) (*Decoder, error) {
	if len(start) == 0 {
		return nil, errors.New("empty stream description")
	}
	id := uint64(syscallN(l.decOpen, uintptr(unsafe.Pointer(unsafe.SliceData(start))), uintptr(len(start))))
	runtime.KeepAlive(start)
	if id == 0 {
		return nil, errors.New("no decoder for this stream")
	}
	return &Decoder{l: l, id: id}, nil
}

// Want is what a decoder makes of a picture (kyokai_decoder_decode).
type Want uint32

const (
	// Full: RGBA at the picture's size.
	Full Want = iota
	// Half: RGBA at half its size, each side rounded up (each pixel one
	// chroma sample with the average luma of the 2×2 it covers).
	Half
	// Skip: decoded but not converted, as when a newer frame waits.
	Skip
	// WantNV12: tightly packed NV12 planes (luma w×h, then interleaved UV).
	WantNV12
	// WantBGRA: BGRA at the picture's size (w×h×4).
	WantBGRA
)

// DecoderAvailable reports whether this platform has a working decoder for
// codec ("h264", "hevc", "vp9", "av1", "raw-rgba").
func (l *Lib) DecoderAvailable(codec string) bool {
	if l == nil || codec == "" {
		return false
	}
	b := []byte(codec)
	rc := int32(syscallN(l.decAvail, uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(len(b))))
	runtime.KeepAlive(b)
	return rc == 1
}

var (
	sharedMu      sync.Mutex
	sharedLib     *Lib
	sharedAttempt bool
)

// SetShared registers the process-wide core library used by decoders that
// do not hold a direct *Lib reference (RDP AVC and Apple Screen Sharing).
func SetShared(l *Lib) {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	sharedLib = l
	if l != nil {
		sharedAttempt = true
	}
}

// Shared returns the process-wide core library if registered, or lazily loads
// it from KYOKAI_CORE_LIB or beside the executable on first call.
// Returns: nil when the library is not present on this machine.
func Shared() *Lib {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if sharedLib != nil || sharedAttempt {
		return sharedLib
	}
	sharedAttempt = true
	candidates := []string{}
	if env := os.Getenv("KYOKAI_CORE_LIB"); env != "" {
		candidates = append(candidates, env)
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, LibraryPath(filepath.Dir(exe)))
	}
	for _, p := range candidates {
		if l, err := Load(p); err == nil {
			sharedLib = l
			return l
		}
	}
	return nil
}

// Decode decodes one frame and converts the picture straight into out as
// want says (RGBA, at least the picture's size as wanted; nothing is
// written for Skip).
// Returns: the picture's full size and true when one is ready; false while
// the decoder needs more input.
func (d *Decoder) Decode(frame, out []byte, want Want) (int, int, bool, error) {
	if len(frame) == 0 || len(out) == 0 {
		return 0, 0, false, errors.New("empty frame or picture buffer")
	}
	rc := int32(syscallN(d.l.decDecode, uintptr(d.id),
		uintptr(unsafe.Pointer(unsafe.SliceData(frame))), uintptr(len(frame)), uintptr(want),
		uintptr(unsafe.Pointer(unsafe.SliceData(out))), uintptr(len(out)),
		uintptr(unsafe.Pointer(&d.size[0])), uintptr(unsafe.Pointer(&d.size[1]))))
	runtime.KeepAlive(frame)
	runtime.KeepAlive(out)
	runtime.KeepAlive(d)
	switch rc {
	case 1:
		return int(d.size[0]), int(d.size[1]), true, nil
	case 0:
		return 0, 0, false, nil
	case -3:
		return 0, 0, false, errors.New("picture larger than the buffer")
	}
	return 0, 0, false, errors.New("the frame could not be decoded")
}

// Info says which decoder this is ("videotoolbox", "media-foundation",
// "ffmpeg", "libvpx", "libaom", "jpeg"; "" for the test pattern) and whether it decodes in
// hardware, as the decoder reports. A VideoToolbox decoder knows once its
// first key frame opened it.
func (d *Decoder) Info() (name string, hardware bool, err error) {
	n := int32(syscallN(d.l.decInfo, uintptr(d.id), uintptr(unsafe.Pointer(&d.info[0])), uintptr(len(d.info))))
	runtime.KeepAlive(d)
	if n < 0 {
		return "", false, errors.New("no such decoder")
	}
	var v struct {
		Decoder  string `json:"decoder"`
		Hardware bool   `json:"hardware"`
	}
	if err := json.Unmarshal(d.info[:n], &v); err != nil {
		return "", false, err
	}
	return v.Decoder, v.Hardware, nil
}

// Close releases the decoder.
func (d *Decoder) Close() {
	syscallN(d.l.decClose, uintptr(d.id))
}

// AudioDecoder decodes the host's sound (Opus) in the core.
type AudioDecoder struct {
	l  *Lib
	id uint64
}

// OpenAudio opens a decoder of the host's sound (Opus). It needs no started core.
func (l *Lib) OpenAudio() (*AudioDecoder, error) {
	id := uint64(syscallN(l.audOpen))
	if id == 0 {
		return nil, errors.New("no sound decoder")
	}
	return &AudioDecoder{l: l, id: id}, nil
}

// OpenAudioCodec opens a 48 kHz stereo sound decoder for codec ("opus" or
// "aac-eld"). It needs no started core.
func (l *Lib) OpenAudioCodec(codec string) (*AudioDecoder, error) {
	if codec == "" {
		return nil, errors.New("empty audio codec")
	}
	b := []byte(codec)
	id := uint64(syscallN(l.audOpenCodec, uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(len(b))))
	runtime.KeepAlive(b)
	if id == 0 {
		return nil, fmt.Errorf("no %s sound decoder", codec)
	}
	return &AudioDecoder{l: l, id: id}, nil
}

// Decode decodes one packet into out as interleaved stereo float samples
// at 48 kHz.
// Returns: the frames written (two samples each).
func (d *AudioDecoder) Decode(packet []byte, out []float32) (int, error) {
	if len(packet) == 0 || len(out) == 0 {
		return 0, errors.New("empty packet or buffer")
	}
	n := int32(syscallN(d.l.audDecode, uintptr(d.id),
		uintptr(unsafe.Pointer(unsafe.SliceData(packet))), uintptr(len(packet)),
		uintptr(unsafe.Pointer(unsafe.SliceData(out))), uintptr(len(out))))
	runtime.KeepAlive(packet)
	runtime.KeepAlive(out)
	switch {
	case n >= 0:
		return int(n), nil
	case n == -3:
		return 0, errors.New("sound larger than the buffer")
	}
	return 0, errors.New("the packet could not be decoded")
}

// Close releases the decoder.
func (d *AudioDecoder) Close() {
	syscallN(d.l.audClose, uintptr(d.id))
}

// ErrNoKeyboard reports that the core cannot grab the keyboard here (no
// hook, or not Windows yet).
var ErrNoKeyboard = errors.New("the keyboard cannot be grabbed here")

// KeyEvent is a key the core's keyboard grab took for a viewer
// (keyboard::KeyEvent): its scan code as Windows numbers it, and the
// controller's CapsLock and NumLock after it.
type KeyEvent struct {
	Window          uintptr
	Code            uint32
	Down, Caps, Num uint8
	_               uint8
}

// KeyboardGrab grabs the keyboard for a viewer window (its native handle)
// in mode "map" or "translate", or ends its grab with "off". Keys are taken
// only while that window is in front; they arrive through Keyboard.Read.
// Returns: ErrNoKeyboard where the hook is unavailable.
// Side effects: the core installs its keyboard hook with the first grab and
// removes it with the last; an ending grab releases the keys it held.
func (l *Lib) KeyboardGrab(window uintptr, mode string) error {
	b := []byte(mode)
	rc := int32(syscallN(l.kbGrab, window, uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(len(b))))
	runtime.KeepAlive(b)
	switch rc {
	case 0:
		return nil
	case -1:
		return fmt.Errorf("unknown keyboard mode %q", mode)
	}
	return ErrNoKeyboard
}

// KeyboardState is how a viewer window's keyboard grab stands
// (keyboard::Standing): whether the keys typed into the window reach the
// grab, or what lets them pass.
type KeyboardState struct {
	// State is "taking", "none", "off", "secure-input", "other-window",
	// "no-reader" or "behind".
	State string `json:"state"`
	// Holder names the program holding Secure Event Input or in front,
	// when known.
	Holder string `json:"holder,omitempty"`
}

// KeyboardState reports how the grab of a viewer window (its native handle)
// stands.
// Returns: ErrNoKeyboard where the hook is unavailable.
// Side effects: on macOS the core reads the on-screen window list.
func (l *Lib) KeyboardState(window uintptr) (KeyboardState, error) {
	l.kbMu.Lock()
	defer l.kbMu.Unlock()
	n := int32(syscallN(l.kbState, window, uintptr(unsafe.Pointer(&l.kbBuf[0])), uintptr(len(l.kbBuf))))
	var s KeyboardState
	if n < 0 {
		return s, ErrNoKeyboard
	}
	return s, json.Unmarshal(l.kbBuf[:n], &s)
}

// PrivacyRequest asks macOS, from this process, for a privacy permission
// ("screen", "accessibility" or "input-monitoring").
// Returns: whether it is granted now; an error for an unknown name or a
// system without these permissions.
// Side effects: macOS may show its prompt, naming this app.
func (l *Lib) PrivacyRequest(name string) (bool, error) {
	b := []byte(name)
	rc := int32(syscallN(l.privacy, uintptr(unsafe.Pointer(unsafe.SliceData(b))), uintptr(len(b))))
	runtime.KeepAlive(b)
	if rc < 0 {
		return false, fmt.Errorf("no privacy permission %q here", name)
	}
	return rc == 1, nil
}

// Keyboard reads the keys the core's keyboard grab takes. Use one from one
// goroutine.
type Keyboard struct {
	l *Lib
	// ev receives a key. It lives in the Keyboard (a heap object, which
	// never moves) rather than on a goroutine stack.
	ev KeyEvent
}

// Keyboard returns a reader of grabbed keys.
func (l *Lib) Keyboard() *Keyboard { return &Keyboard{l: l} }

// Read waits up to timeout for the next grabbed key.
// Returns: the key and true; false when none came in time; ErrNoKeyboard
// where the hook is unavailable.
// Notes: blocks its goroutine's OS thread without the Lib's lock.
func (k *Keyboard) Read(timeout time.Duration) (KeyEvent, bool, error) {
	rc := int32(syscallN(k.l.kbRead, uintptr(unsafe.Pointer(&k.ev)), uintptr(timeout.Milliseconds())))
	runtime.KeepAlive(k)
	switch rc {
	case 1:
		return k.ev, true, nil
	case 0:
		return KeyEvent{}, false, nil
	}
	return KeyEvent{}, false, ErrNoKeyboard
}

// PointerGrab enables or disables OS-level relative pointer lock for 3D gaming
// mouse input on the given native window handle (`HWND` / `NSWindow*`).
// Returns: true if the grab or release succeeded.
func (l *Lib) PointerGrab(hwnd uintptr, grab bool) bool {
	if l == nil || l.ptrGrab == 0 {
		return false
	}
	var flag uintptr
	if grab {
		flag = 1
	}
	return int32(syscallN(l.ptrGrab, hwnd, flag)) == 0
}

// PointerRead reads and resets the accumulated relative mouse delta (dx, dy) in
// pixels while pointer grab is active.
// Returns: (dx, dy, true) while grabbed, or (0, 0, false) otherwise.
func (l *Lib) PointerRead() (int32, int32, bool) {
	if l == nil || l.ptrRead == 0 {
		return 0, 0, false
	}
	l.ptrMu.Lock()
	defer l.ptrMu.Unlock()
	rc := int32(syscallN(l.ptrRead, uintptr(unsafe.Pointer(&l.ptrBuf[0])), uintptr(unsafe.Pointer(&l.ptrBuf[1]))))
	runtime.KeepAlive(l)
	if rc != 0 {
		return 0, 0, false
	}
	return l.ptrBuf[0], l.ptrBuf[1], true
}
