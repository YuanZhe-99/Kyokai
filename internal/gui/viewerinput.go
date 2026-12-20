package gui

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// inputEvent is one event for the host's input service (the core's
// input::Event): pointer positions are fractions of the picture.
type inputEvent struct {
	Kind   string     `json:"kind"`
	Action string     `json:"action,omitempty"`
	Button int        `json:"button"`
	X      float32    `json:"x"`
	Y      float32    `json:"y"`
	DX     float32    `json:"dx"`
	DY     float32    `json:"dy"`
	Key    string     `json:"key,omitempty"`
	Down   bool       `json:"down"`
	Mods   *inputMods `json:"mods,omitempty"`
	Text   string     `json:"text,omitempty"`
	// A key by position (kind "scan"): its scan code as Windows numbers it
	// and the controller's CapsLock and NumLock.
	Code uint32 `json:"code,omitempty"`
	Caps bool   `json:"caps,omitempty"`
	Num  bool   `json:"num,omitempty"`
	// Target host display index for cross-screen drag or multi-display canvas
	// (`multi-display`); omitted in single-display mode.
	Display *int `json:"display,omitempty"`
}

type inputMods struct {
	Shift bool `json:"shift"`
	Ctrl  bool `json:"ctrl"`
	Alt   bool `json:"alt"`
	Meta  bool `json:"meta"`
}

// keyNames are the keys sent by name; letters and digits are added below.
var keyNames = map[ui.Key]string{
	ui.KeyEnter: "enter", ui.KeyEscape: "escape", ui.KeyBackspace: "backspace", ui.KeyTab: "tab",
	ui.KeySpace: "space", ui.KeyDelete: "delete", ui.KeyInsert: "insert", ui.KeyHome: "home",
	ui.KeyEnd: "end", ui.KeyPageUp: "page-up", ui.KeyPageDown: "page-down", ui.KeyLeft: "left",
	ui.KeyRight: "right", ui.KeyUp: "up", ui.KeyDown: "down", ui.KeyMinus: "minus", ui.KeyEqual: "equal",
	ui.KeyComma: "comma", ui.KeyPeriod: "period", ui.KeySlash: "slash", ui.KeySemicolon: "semicolon",
	ui.KeyQuote: "quote", ui.KeyBracketLeft: "bracket-left", ui.KeyBracketRight: "bracket-right",
	ui.KeyBackslash: "backslash", ui.KeyBackquote: "backquote", ui.KeyContextMenu: "context-menu",
	ui.KeyF1: "f1", ui.KeyF2: "f2", ui.KeyF3: "f3", ui.KeyF4: "f4", ui.KeyF5: "f5", ui.KeyF6: "f6",
	ui.KeyF7: "f7", ui.KeyF8: "f8", ui.KeyF9: "f9", ui.KeyF10: "f10", ui.KeyF11: "f11", ui.KeyF12: "f12",
}

// typing are the keys that also produce text: without Ctrl, Alt or Super
// they travel as text (layout and dead keys stay the controller's), with
// them as keys (shortcuts).
var typing = map[ui.Key]bool{}

func init() {
	for i, k := range []ui.Key{ui.KeyA, ui.KeyB, ui.KeyC, ui.KeyD, ui.KeyE, ui.KeyF, ui.KeyG, ui.KeyH, ui.KeyI,
		ui.KeyJ, ui.KeyK, ui.KeyL, ui.KeyM, ui.KeyN, ui.KeyO, ui.KeyP, ui.KeyQ, ui.KeyR, ui.KeyS, ui.KeyT,
		ui.KeyU, ui.KeyV, ui.KeyW, ui.KeyX, ui.KeyY, ui.KeyZ} {
		keyNames[k] = string(rune('a' + i))
		typing[k] = true
	}
	for i, k := range []ui.Key{ui.Key0, ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9} {
		keyNames[k] = string(rune('0' + i))
		typing[k] = true
	}
	for _, k := range []ui.Key{ui.KeySpace, ui.KeyMinus, ui.KeyEqual, ui.KeyComma, ui.KeyPeriod, ui.KeySlash,
		ui.KeySemicolon, ui.KeyQuote, ui.KeyBracketLeft, ui.KeyBracketRight, ui.KeyBackslash, ui.KeyBackquote} {
		typing[k] = true
	}
	for k, n := range keyNames {
		nameToUIKey[n] = k
	}
}

// pictureBox is where the picture shows inside an element of box size,
// fitted (Contain) and centred: offset and size.
func pictureBox(box ui.Rect, pw, ph int) (ox, oy, w, h float32) {
	if pw <= 0 || ph <= 0 || box.W <= 0 || box.H <= 0 {
		return 0, 0, 0, 0
	}
	scale := min(box.W/float32(pw), box.H/float32(ph))
	w, h = float32(pw)*scale, float32(ph)*scale
	return (box.W - w) / 2, (box.H - h) / 2, w, h
}

// remoteEvKind classifies a local UI input event routed to a remote host
// (desktop viewer, Remote Desktop, or VNC).
type remoteEvKind uint8

const (
	evPointerMove remoteEvKind = iota + 1
	evPointerDown
	evPointerUp
	evScroll
	evKeyDown
	evKeyUp
	evText
	evCommand
)

// remoteEv is a normalized local input event translated from MyGo 1.0's
// separate pointer, scroll, key, and text-client callbacks.
type remoteEv struct {
	kind    remoteEvKind
	x, y    float32
	dx, dy  float32
	button  int
	key     ui.Key
	mods    ui.Modifiers
	text    string
	precise bool
}

// remoteTextClient adapts a remote screen element to MyGo 1.0's
// TextInputClient: it disables the local OS input method (so keys compose on
// the remote host instead) and forwards typed characters and macOS Edit menu
// commands to handle.
type remoteTextClient struct {
	handle func(remoteEv) bool
}

func (*remoteTextClient) TextForRange(ui.TextInputRange) (string, ui.TextInputRange) {
	return "", ui.TextInputRange{}
}
func (*remoteTextClient) Selection() ui.TextInputSelection       { return ui.TextInputSelection{} }
func (*remoteTextClient) MarkedRange() (ui.TextInputRange, bool) { return ui.TextInputRange{}, false }
func (c *remoteTextClient) ReplaceText(_ *ui.TextInputRange, text string) {
	if text != "" {
		c.handle(remoteEv{kind: evText, text: text})
	}
}
func (*remoteTextClient) SetMarkedText(_ *ui.TextInputRange, _ string, _ ui.TextInputRange) {}
func (*remoteTextClient) UnmarkText()                                                       {}
func (*remoteTextClient) BoundsForRange(r ui.TextInputRange) (ui.Rect, ui.TextInputRange, bool) {
	return ui.Rect{W: 1, H: 16}, r, true
}
func (*remoteTextClient) IndexForPoint(ui.Point) (int, bool) { return 0, false }
func (*remoteTextClient) NoInputMethod() bool                { return true }
func (*remoteTextClient) ReadOnly() bool                     { return false }
func (c *remoteTextClient) Command(name string, run bool) bool {
	if _, ok := commandKeys[name]; !ok {
		return false
	}
	if !run {
		return true
	}
	return c.handle(remoteEv{kind: evCommand, text: name})
}

// bindRemoteInput attaches focus, IME-disabled text input, pointer, scroll,
// and key handlers to a remote screen element, routing every event to handle.
func bindRemoteInput(el ui.Element, handle func(remoteEv) bool) {
	el.Focusable().
		TextInputClient(&remoteTextClient{handle: handle}).
		OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				el.Focus()
				handle(remoteEv{kind: evPointerDown, x: ev.X, y: ev.Y, button: ev.Button, mods: ev.Mods})
			case ui.PointerMove:
				handle(remoteEv{kind: evPointerMove, x: ev.X, y: ev.Y, button: ev.Button, mods: ev.Mods})
			case ui.PointerRelease, ui.PointerCancel:
				handle(remoteEv{kind: evPointerUp, x: ev.X, y: ev.Y, button: ev.Button, mods: ev.Mods})
			}
		}).
		OnPointerMove(func(x, y float32) {
			handle(remoteEv{kind: evPointerMove, x: x, y: y, button: -1})
		}).
		OnScroll(func(ev ui.ScrollEvent) bool {
			return handle(remoteEv{kind: evScroll, x: ev.X, y: ev.Y, dx: ev.DX, dy: ev.DY, precise: ev.Precise, mods: ev.Mods})
		}).
		OnKey(func(ev ui.KeyEvent) bool {
			return handle(remoteEv{kind: evKeyDown, key: ev.Key, mods: ev.Mods})
		}).
		OnKeyUp(func(ev ui.KeyEvent) bool {
			return handle(remoteEv{kind: evKeyUp, key: ev.Key, mods: ev.Mods})
		})
}

// wheelNotches is a scroll in wheel notches, the unit the host and the
// Remote Desktop and VNC clients take, from the DIPs MyGo reports: one
// notch is 3 lines of 33 DIPs on Windows (at the system's default lines
// per notch, so the controller's own setting carries over), a line of 40
// on macOS and a step of 50 in GTK; a touchpad's pixels count the same.
// Regression: the wheel's DIPs went out as notches, about 99 for one.
func wheelNotches(ev remoteEv) (dx, dy float32) {
	per := notchDIPs()
	return ev.dx / per, ev.dy / per
}

// notchDIPs is how many DIPs MyGo reports for one wheel notch here.
func notchDIPs() float32 {
	switch runtime.GOOS {
	case "windows":
		return 99
	case "darwin":
		return 40
	}
	return 50
}

// toEvent turns a viewer input event into the host's, or reports false
// for one to leave alone. held tracks keys sent down, so a key's release is
// sent exactly when its press was. grabbed is the keyboard mode the core
// grabs keys in for this viewer ("" for none): then keys come from the
// grab, and text is whatever still reaches the window — the characters
// Translate mode leaves to the controller's layout, or characters another
// program injects as text (the
// grab leaves those alone; regression: Kyokai inside a RustDesk session
// dropped them in Map mode).
func toEvent(ev remoteEv, box ui.Rect, pw, ph int, held map[ui.Key]bool, grabbed string) (inputEvent, bool) {
	ox, oy, w, h := pictureBox(box, pw, ph)
	pos := func() (float32, float32, bool) {
		if w <= 0 || h <= 0 {
			return 0, 0, false
		}
		x, y := (ev.x-ox)/w, (ev.y-oy)/h
		return min(max(x, 0), 1), min(max(y, 0), 1), x >= 0 && x <= 1 && y >= 0 && y <= 1
	}
	mods := &inputMods{Shift: ev.mods&ui.Shift != 0, Ctrl: ev.mods&ui.Ctrl != 0, Alt: ev.mods&ui.Alt != 0, Meta: ev.mods&ui.Super != 0}
	switch ev.kind {
	case evPointerMove, evPointerDown, evPointerUp:
		x, y, inside := pos()
		action := map[remoteEvKind]string{evPointerMove: "move", evPointerDown: "down", evPointerUp: "up"}[ev.kind]
		// Presses outside the picture (the black bars) do nothing; a release
		// always goes, so nothing stays held.
		if !inside && ev.kind != evPointerUp {
			return inputEvent{}, false
		}
		button := ev.button
		// A move with no button held (-1) moves the pointer; the host
		// knows which buttons it holds.
		if ev.kind == evPointerMove && button < 0 {
			button = 0
		}
		if button < 0 || button > 2 {
			return inputEvent{}, false
		}
		return inputEvent{Kind: "pointer", Action: action, Button: button, X: x, Y: y}, true
	case evScroll:
		dx, dy := wheelNotches(ev)
		if dx == 0 && dy == 0 {
			return inputEvent{}, false
		}
		return inputEvent{Kind: "scroll", DX: min(max(dx, -100), 100), DY: min(max(dy, -100), 100)}, true
	case evKeyDown:
		name, ok := keyNames[ev.key]
		if !ok || grabbed != "" || (typing[ev.key] && !mods.Ctrl && !mods.Alt && !mods.Meta) {
			return inputEvent{}, false
		}
		held[ev.key] = true
		return inputEvent{Kind: "key", Key: name, Down: true, Mods: mods}, true
	case evKeyUp:
		name, ok := keyNames[ev.key]
		if !ok || !held[ev.key] {
			return inputEvent{}, false
		}
		delete(held, ev.key)
		return inputEvent{Kind: "key", Key: name, Down: false, Mods: mods}, true
	case evText:
		if ev.text == "" {
			return inputEvent{}, false
		}
		return inputEvent{Kind: "text", Text: ev.text}, true
	}
	return inputEvent{}, false
}

// qualityPresets are RustDesk's image qualities, in the viewer's order,
// and its custom quality (presetCustom) last.
var qualityPresets = []string{"speed", "balanced", "best", "custom"}

// presetCustom is the custom quality's index in qualityPresets.
const presetCustom = 3

// customLevels are the custom quality's steps, in RustDesk's percent (50:
// the bitrate a ratio of 1 gives; Balanced is about 33, Best 75), within
// its slider's range.
var customLevels = []int{10, 25, 50, 75, 100, 200, 500, 1000, 2000}

// fpsCaps are the frame-rate caps the viewer offers, as it shows them
// (setQuality reads the number), up to the host's most (video::MAX_FPS).
var fpsCaps = []string{"5 fps", "10 fps", "15 fps", "20 fps", "24 fps", "30 fps", "45 fps", "60 fps", "90 fps", "120 fps", "144 fps", "240 fps"}

// The host features the viewer's controls need (session::feature).
const (
	featureCustomQuality = "custom-quality"
	featureLockAfter     = "lock-after"
	featureMultiDisplay  = "multi-display"
)

// hostHas reports whether this viewer's host announced a feature in its
// current or last session.
func (v *viewer) hostHas(feature string) bool {
	v.mu.Lock()
	live := slices.Contains(v.phase.Features, feature)
	v.mu.Unlock()
	if live {
		return true
	}
	return v.app != nil && v.app.hostHas(v.device, feature)
}

// resolutions are the ceilings the viewer offers for the host's picture,
// as its quality message names them: Auto (the host's choice), Native, and
// the host's display scaled down to fit 4K, 1440p, 1080p or 720p, its
// shape kept.
var resolutions = []string{"auto", "native", "2160", "1440", "1080", "720"}

// resolutionLabel is how the viewer names a resolution choice.
func resolutionLabel(size string) string {
	switch size {
	case "auto", "":
		return L.ViewerCodecAuto()
	case "native":
		return L.ViewerResolutionNative()
	case "2160":
		return "4K"
	}
	return size + "p"
}

// capOf is the frame rate a cap names ("30 fps": 30).
func capOf(fpsCap string) int {
	fps := 30
	_, _ = fmt.Sscan(fpsCap, &fps)
	return fps
}

// qualityPacket is the viewer's quality message for the host's QoS: its
// preset, the frame rate (the cap, or less while this computer cannot
// decode that many: decodeRate), full colour (4:4:4) and the resolution.
// Notes: the caller holds v.mu.
func (v *viewer) qualityPacket() []byte {
	fps := capOf(v.fpsCap)
	if v.fpsLimit > 0 {
		fps = min(fps, v.fpsLimit)
	}
	if v.hidden {
		fps = min(fps, backgroundFPS)
	}
	size := v.size
	if size == "" {
		size = "auto"
	}
	if size == "auto" && runtime.GOOS == "android" && v.app != nil && v.app.mobile != nil {
		if capSize := v.app.mobile.autoSizeCap(); capSize != "" {
			size = capSize
		}
	}
	msg := map[string]any{"type": "quality", "preset": qualityPresets[min(max(v.preset, 0), presetCustom)], "fps": fps, "i444": v.full, "size": size}
	if v.preset == presetCustom {
		msg["custom"] = v.custom
	}
	body, _ := json.Marshal(msg)
	return append([]byte{packetControl}, body...)
}

// sendQuality queues the current settings in the same order they are read.
func (v *viewer) sendQuality() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.queueQualityLocked()
}

// queueQualityLocked retries the latest settings on the next watchdog tick
// if input fills the queue. The caller holds v.mu.
func (v *viewer) queueQualityLocked() {
	select {
	case v.out <- v.qualityPacket():
		v.qualityPending = false
	default:
		v.qualityPending = true
	}
}

// setQuality sends the viewer's quality preset and frame-rate cap to the
// host's QoS, and whether it wants full colour (4:4:4) where both sides
// do it, which may restart the video in another codec.
func (v *viewer) setQuality(preset int, fpsCap string, full bool) {
	v.mu.Lock()
	v.preset, v.fpsCap, v.full = preset, fpsCap, full
	v.mu.Unlock()
	v.keepSettings()
	v.sendQuality()
}

// setCustom sends RustDesk's custom quality at a percentage
// (customLevels) to the host's QoS.
func (v *viewer) setCustom(pct int) {
	v.mu.Lock()
	v.preset, v.custom = presetCustom, pct
	v.mu.Unlock()
	v.keepSettings()
	v.sendQuality()
}

// setHardware turns the viewer's hardware codec on or off: off, this side
// names only the software codecs and the host goes on in one of them.
func (v *viewer) setHardware(on bool) {
	v.mu.Lock()
	v.software = !on
	v.mu.Unlock()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "hardware", "on": on})
}

// setLockAfter asks the host to lock its screen when this session ends, or
// not.
func (v *viewer) setLockAfter(on bool) {
	v.mu.Lock()
	v.lockAfter = on
	v.mu.Unlock()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "lock-after", "on": on})
}

// setSize sends the viewer's resolution choice (resolutions); the host
// restarts its video at the size it gives.
func (v *viewer) setSize(size string) {
	v.mu.Lock()
	v.size = size
	v.mu.Unlock()
	v.keepSettings()
	v.sendQuality()
}

// setCodec sends the viewer's codec choice ("auto" or one the host
// offered); the host restarts the video in it.
func (v *viewer) setCodec(codec string) {
	v.mu.Lock()
	v.codec = codec
	v.mu.Unlock()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "codec", "codec": codec})
}

// keepSettings keeps this viewer's settings for its device.
// Side effects: writes gui.json.
func (v *viewer) keepSettings() {
	if v.app == nil {
		return
	}
	key := v.prefsKey()
	prev, _ := v.app.viewerPrefs(key)
	v.mu.Lock()
	vp := ViewerPrefs{Preset: v.preset, FPS: v.fpsCap, Full: v.full, Codec: v.codec, Size: v.size, Swap: v.swap, Mute: v.mute, Volume: v.volume, Folded: v.folded,
		Original: v.original, NoClipboard: v.clip.off, Custom: v.custom, Software: v.software, LockAfter: v.lockAfter,
		DynamicResize: v.dynamicResize, DisableHiDPI: v.disableHiDPI, NoVirtualDisplay: v.noVirtualDisplay, HostResolution: v.hostResolution, Scale: v.scalePref, MultiDisplay: v.multiPrefsLocked(),
		Profile: prev.Profile, Displays: prev.Displays}
	v.mu.Unlock()
	v.app.setViewerPrefs(key, vp)
}

// scheduleDisplayConfig debounces and sends a `display-config` message to a
// `dynamic-display`-capable host when Dynamic resolution, Virtual Retina
// display, or a fixed Host resolution preset is enabled.
// Notes: a configuration already sent to this session is not sent again; a
// new session gets it, as its host made none (regression: after a reconnect
// the same request was skipped, and a headless Mac streamed its 1920×1080
// stand-in display instead of the pane's size).
func (v *viewer) scheduleDisplayConfig(immediate bool) {
	v.mu.Lock()
	if (!v.dynamicResize && v.hostResolution == "") || v.original || !v.control || v.kvm {
		v.mu.Unlock()
		return
	}
	box := v.box
	dip, peerOS := v.dipScale, v.phase.Peer.OS
	dyn, hostRes, scalePref, disableHiDPI, useVirt := v.dynamicResize, v.hostResolution, v.scalePref, v.disableHiDPI, !v.noVirtualDisplay
	v.mu.Unlock()
	if peerOS == "" && v.app != nil {
		peerOS = v.app.recentAbout(v.device).OS
	}
	dip = hostDIP(dip, peerOS)
	if hostRes == "" && (box.W <= 0 || box.H <= 0) {
		return
	}
	cfg, ok := computeDisplayConfig(box.W, box.H, dip, dyn, hostRes, scalePref, disableHiDPI)
	if !ok {
		return
	}
	virtInt := 0
	if useVirt {
		virtInt = 1
	}
	req, sid := [4]int{cfg.Width, cfg.Height, cfg.Scale, virtInt}, v.session()
	v.mu.Lock()
	if req == v.lastDispReq && sid == v.lastDispSID {
		v.mu.Unlock()
		return
	}
	v.lastDispReq, v.lastDispSID = req, sid
	if v.resizeTimer != nil {
		v.resizeTimer.Stop()
		v.resizeTimer = nil
	}
	send := func() {
		v.sendControl(map[string]any{
			"type":            "display-config",
			"width":           cfg.Width,
			"height":          cfg.Height,
			"scale":           cfg.Scale,
			"virtual_display": useVirt,
		})
	}
	if immediate {
		v.mu.Unlock()
		send()
		return
	}
	v.resizeTimer = time.AfterFunc(250*time.Millisecond, send)
	v.mu.Unlock()
}

// hostDIP gives the controller's pixels per DIP that a host's display
// configuration follows: a Mac draws its display at that density (Retina),
// while any other host only changes its resolution, so for it the
// configuration stays in DIPs.
// Notes: regression: from 1.0.3 a Windows host was asked for the pane's size
// times the controller's scale at its own DPI, and its interface came out at
// a fraction of its size.
func hostDIP(dip float32, peerOS string) float32 {
	if peerOS != "macos" {
		return 1
	}
	return max(dip, 1)
}

// observeScale records the controller's pixels per DIP where the picture is
// painted (2 on a Retina display) and, when it changed, resizes the host's
// display for it and lays Original size out again.
// Side effects: may send `display-config` (debounced) and rebuild the view.
// Notes: called from paint callbacks every frame; only a change does work
// (regression: the scale stayed 1, so a Retina controller asked a Mac for a
// 1× display and drew its picture enlarged and blurred).
func (v *viewer) observeScale(scale float32) {
	if scale <= 0 {
		return
	}
	v.mu.Lock()
	changed := math.Abs(float64(v.dipScale-scale)) > 0.01
	if changed {
		v.dipScale = scale
	}
	orig := v.original
	v.mu.Unlock()
	if !changed {
		return
	}
	if orig {
		v.bump()
	}
	v.scheduleDisplayConfig(false)
}

// retinaChecks gives the Display menu's check marks for Virtual Retina
// display and High-DPI (Retina): each shows only while it applies — Virtual
// Retina while a host display configuration (Dynamic resize or a Host
// resolution) is in force, High-DPI then and with Original size (whose
// picture it sizes in pixels rather than points).
func retinaChecks(original, dynamic bool, hostRes string, noVirtual, noHiDPI bool) (virtual, hiDPI bool) {
	active := !original && (dynamic || hostRes != "")
	return active && !noVirtual, (active || original) && !noHiDPI
}

// toggleVirtualRetina turns the macOS Virtual Retina display on or off:
// with no host display configuration in force it turns on Dynamic resize
// with the virtual display; otherwise it switches between the virtual
// display and the Mac's own display mode.
// Side effects: writes gui.json and sends `display-config`.
func (v *viewer) toggleVirtualRetina() {
	v.mu.Lock()
	if v.original || (!v.dynamicResize && v.hostResolution == "") {
		v.original, v.dynamicResize, v.noVirtualDisplay = false, true, false
	} else {
		v.noVirtualDisplay = !v.noVirtualDisplay
	}
	v.mu.Unlock()
	v.keepSettings()
	v.scheduleDisplayConfig(true)
	v.bump()
}

// toggleHiDPI turns High-DPI (Retina) on or off. With nothing it applies to
// (Fit without a host display configuration) it turns on Dynamic resize at
// the controller's full pixel density, so the click always takes effect
// (regression: it flipped a setting nothing read).
// Side effects: writes gui.json, may send `display-config`, rebuilds the view.
func (v *viewer) toggleHiDPI() {
	v.mu.Lock()
	if !v.original && !v.dynamicResize && v.hostResolution == "" {
		v.dynamicResize, v.disableHiDPI = true, false
	} else {
		v.disableHiDPI = !v.disableHiDPI
	}
	v.mu.Unlock()
	v.keepSettings()
	v.scheduleDisplayConfig(true)
	v.bump()
}

// setSound plays the host's sound or not; the host captures it only while
// asked.
func (v *viewer) setSound(on bool) {
	v.mu.Lock()
	v.mute = !on
	v.mu.Unlock()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "audio", "on": on})
}

// setVolume sets this viewer's independent playback volume (1..100) and
// unmutes if currently muted.
func (v *viewer) setVolume(pct int) {
	if pct < 1 {
		pct = 1
	} else if pct > 100 {
		pct = 100
	}
	v.mu.Lock()
	wasMuted := v.mute
	v.mute = false
	v.volume = pct
	v.mu.Unlock()
	v.keepSettings()
	if wasMuted {
		v.sendControl(map[string]any{"type": "audio", "on": true})
	}
}

// setSwap swaps Ctrl and Cmd (the Windows key) in what this viewer sends,
// or not.
func (v *viewer) setSwap(on bool) {
	v.mu.Lock()
	v.swap = &on
	v.mu.Unlock()
	v.keepSettings()
}

// swapping is whether this viewer swaps Ctrl and Cmd now: as chosen, else
// by the two systems — off for a NanoKVM, whose wired computer's system is
// not the host's (its own choice is kept per pane).
// Notes: the caller holds v.mu.
func (v *viewer) swapping() bool {
	if v.swap != nil {
		return *v.swap
	}
	if v.kvm {
		return false
	}
	return swapDefault(runtime.GOOS, v.phase.Peer.OS)
}

// swapDefault is whether Ctrl and Cmd are swapped unless chosen: between a
// Mac and Windows or Linux, so each person's shortcuts do on the other
// computer what they do on their own (Cmd+C copies on Windows and Linux,
// Ctrl+C on a Mac).
// Inputs: the controller's and the host's systems (GOOS names and the
// About OS names: "darwin" or "macos", "windows", "linux").
func swapDefault(mine, peer string) bool {
	mac := func(os string) bool { return os == "darwin" || os == "macos" }
	pc := func(os string) bool { return os == "windows" || os == "linux" }
	return mac(mine) && pc(peer) || pc(mine) && mac(peer)
}

// swapCtrlMeta exchanges Ctrl and Cmd (the Windows key) in a key event:
// in its modifiers, and the left and right keys sent by position.
func swapCtrlMeta(e inputEvent) inputEvent {
	if e.Mods != nil {
		m := *e.Mods
		m.Ctrl, m.Meta = m.Meta, m.Ctrl
		e.Mods = &m
	}
	if e.Kind == "scan" {
		switch e.Code {
		case 0x1D:
			e.Code = 0xE05B
		case 0xE05B:
			e.Code = 0x1D
		case 0xE01D:
			e.Code = 0xE05C
		case 0xE05C:
			e.Code = 0xE01D
		}
	}
	return e
}

// commandKeys are the Cmd shortcuts behind the edit commands a Mac's menu
// takes before the window sees the keys (Legacy mode): the key, and Shift.
var commandKeys = map[string]struct {
	key   string
	shift bool
}{
	"copy": {"c", false}, "cut": {"x", false}, "paste": {"v", false}, "pasteAndMatchStyle": {"v", false},
	"selectAll": {"a", false}, "undo": {"z", false}, "redo": {"z", true},
}

// commandEvents turns an edit command of the menu back into its Cmd
// shortcut, pressed and released.
// Returns: nothing for another command.
func commandEvents(command string) []inputEvent {
	k, ok := commandKeys[command]
	if !ok {
		return nil
	}
	mods := &inputMods{Meta: true, Shift: k.shift}
	return []inputEvent{{Kind: "key", Key: k.key, Down: true, Mods: mods}, {Kind: "key", Key: k.key, Down: false, Mods: mods}}
}

// choicePackets are the viewer's quality and codec choices as control
// packets, for a stream that (re)starts: the host starts each session
// with its defaults. The last, its clipboard choice, stays with this
// side's engine.
func (v *viewer) choicePackets() [][]byte {
	v.mu.Lock()
	quality, codec, mute, software, lockAfter := v.qualityPacket(), v.codec, v.mute, v.software, v.lockAfter
	watched := slices.Clone(v.watched)
	clip := v.clipUsePacket()
	v.mu.Unlock()
	out := [][]byte{quality}
	if codec != "" && codec != "auto" {
		body, _ := json.Marshal(map[string]any{"type": "codec", "codec": codec})
		out = append(out, append([]byte{packetControl}, body...))
	}
	if software {
		out = append(out, append([]byte{packetControl}, `{"on":false,"type":"hardware"}`...))
	}
	if lockAfter && v.hostHas(featureLockAfter) {
		out = append(out, append([]byte{packetControl}, `{"on":true,"type":"lock-after"}`...))
	}
	if len(watched) >= 2 && v.hostHas(featureMultiDisplay) {
		body, _ := json.Marshal(map[string]any{"type": "displays-watch", "indices": watched})
		out = append(out, append([]byte{packetControl}, body...))
	}
	sound, _ := json.Marshal(map[string]any{"type": "audio", "on": !mute})
	return append(out, append([]byte{packetControl}, sound...), clip)
}

// codecLabel is how the viewer names a codec: Auto, the codec's usual
// name, and "(software)" for libvpx's VP9 beside the system's.
func codecLabel(name string) string {
	switch name {
	case "auto", "":
		return L.ViewerCodecAuto()
	case "h264":
		return "H.264"
	case "hevc":
		return "HEVC"
	case "vp9", "vp9-sw":
		return "VP9"
	case "av1":
		return "AV1"
	case "vp8":
		return "VP8"
	case "mjpeg":
		return L.ViewerCodecRaw()
	}
	return name
}

// codecChoices are the Codec choice's entries: Auto, then one per codec of
// the host's offer, by name only (doc/en-us/gui.md); a host offering VP9
// twice (Media Foundation and libvpx) is asked for the first, its better one.
// Returns: the wire names and the labels shown, in the same order.
func codecChoices(offer []string) (names, labels []string) {
	names, labels = []string{"auto"}, []string{codecLabel("auto")}
	for _, n := range offer {
		if l := codecLabel(n); !slices.Contains(labels, l) {
			names, labels = append(names, n), append(labels, l)
		}
	}
	return names, labels
}

// implLabel words which encoder or decoder handles a stream and whether in
// hardware or software, as it reported.
func implLabel(i codecImpl) string {
	name := map[string]string{"videotoolbox": "VideoToolbox", "media-foundation": "Media Foundation",
		"va-api": "VA-API", "ffmpeg": "FFmpeg", "libvpx": "libvpx", "libaom": "libaom"}[i.name]
	switch {
	case name == "":
		return L.ViewerImplUnknown()
	case i.hardware:
		return L.ViewerImplHardware(name)
	}
	return L.ViewerImplSoftware(name)
}

// controlPacket wraps an input event as a media control packet.
func controlPacket(e inputEvent) []byte {
	body, _ := json.Marshal(map[string]any{"type": "input", "event": e})
	return append([]byte{packetControl}, body...)
}

// sendInput passes one viewer event to the host, on the media connection.
// In multi-display mode it maps pointer positions to the target monitor tile;
// on Desktop, dragging a pressed mouse button outside this pane targets sibling
// panes or windows connected to the same host (`multi-display`).
func (v *viewer) sendInput(ev remoteEv) bool {
	if ev.kind == evPointerMove || ev.kind == evPointerDown {
		if v.app != nil {
			v.app.menuClosed() // a native menu takes the pointer while it is open
		}
	}
	if ev.kind == evPointerDown || ev.kind == evPointerMove || ev.kind == evPointerUp {
		return v.sendPointerInput(ev)
	}
	if ev.kind == evKeyDown && v.isPointerLocked() && v.matchesPointerReleaseKey(ev) {
		v.setPointerLock(false)
		return true
	}
	now := time.Now()
	v.mu.Lock()
	box, start, may := v.box, v.start, v.control
	if v.held == nil {
		v.held = map[ui.Key]bool{}
	}
	// A key the grab should have taken that reached the window got past it
	// (the system did not hand it to the grab): it goes as in Legacy mode,
	// and the grab is renewed. So do a Mac menu's commands.
	grabbed := v.grabbed
	held := grabbed != "" && now.Sub(v.grabbedAt) > grabMissGrace
	passed := held && grabLetPass(grabbed, ev, runtime.GOOS)
	command := ev.kind == evCommand && runtime.GOOS == "darwin" && (grabbed == "" || held)
	if passed || command && grabbed != "" {
		name := ev.text
		if n, ok := keyNames[ev.key]; ok && passed {
			name = n
		}
		v.missedKeyLocked(name, now)
		grabbed = ""
	}
	e, ok := toEvent(ev, box, start.Width, start.Height, v.held, grabbed)
	v.mu.Unlock()
	if passed || command && grabbed != "" {
		v.bumpStats()
	}
	// A Mac's menu takes Cmd+C and the like before the picture sees the
	// keys: they come back as the menu's commands (Legacy mode, or a grab
	// they got past).
	if command {
		es := commandEvents(ev.text)
		for _, c := range es {
			if may {
				v.queue(c)
			}
		}
		return len(es) > 0
	}
	if !may || !ok {
		return false
	}
	v.queue(e)
	return true
}

// sendPointerInput handles pointer down/move/up for single-display,
// multi-display composite canvases, and Desktop cross-pane/cross-window drags.
func (v *viewer) sendPointerInput(ev remoteEv) bool {
	button := ev.button
	if ev.kind == evPointerMove && button < 0 {
		button = 0
	}
	if button < 0 || button > 2 {
		return false
	}

	v.mu.Lock()
	box, start, may := v.box, v.start, v.control
	dragButtons := v.dragButtons
	dragTarget := v.dragTarget
	multi := len(v.watched) >= 2 && len(v.multiTiles) > 0
	tiles := v.multiTiles
	v.mu.Unlock()

	var fx, fy float32
	var dispPtr *int
	var inside bool
	var hasPic bool
	if multi {
		hasPic = true
		if idx, x, y, ok := hitTestDisplayLayout(tiles, ev.x, ev.y); ok {
			d := idx
			fx, fy, dispPtr, inside = x, y, &d, true
		}
	} else {
		ox, oy, pw, ph := pictureBox(box, start.Width, start.Height)
		if pw > 0 && ph > 0 {
			hasPic = true
			rx, ry := (ev.x-ox)/pw, (ev.y-oy)/ph
			inside = rx >= 0 && rx <= 1 && ry >= 0 && ry <= 1
			fx, fy = min(max(rx, 0), 1), min(max(ry, 0), 1)
		}
	}

	switch ev.kind {
	case evPointerDown:
		if !inside {
			return false
		}
		v.mu.Lock()
		v.dragButtons |= 1 << uint(button)
		v.dragTarget = nil
		v.mu.Unlock()
		if !may {
			return false
		}
		v.queue(inputEvent{Kind: "pointer", Action: "down", Button: button, X: fx, Y: fy, Display: dispPtr})
		return true

	case evPointerMove:
		if inside {
			if dragTarget != nil {
				v.mu.Lock()
				v.dragTarget = nil
				v.mu.Unlock()
			}
			if !may {
				return false
			}
			v.queue(inputEvent{Kind: "pointer", Action: "move", Button: button, X: fx, Y: fy, Display: dispPtr})
			return true
		}
		if dragButtons != 0 {
			if dest, ok := v.findCrossScreenTarget(ev, box); ok {
				v.mu.Lock()
				v.dragTarget = dest
				v.mu.Unlock()
				if !may {
					return false
				}
				d := dest.display
				v.queue(inputEvent{Kind: "pointer", Action: "move", Button: button, X: dest.x, Y: dest.y, Display: &d})
				return true
			}
		}
		return false

	case evPointerUp:
		v.mu.Lock()
		v.dragButtons &^= 1 << uint(button)
		remaining := v.dragButtons
		prevTarget := v.dragTarget
		v.dragTarget = nil
		v.mu.Unlock()
		if inside {
			if !may {
				return false
			}
			v.queue(inputEvent{Kind: "pointer", Action: "up", Button: button, X: fx, Y: fy, Display: dispPtr})
			return true
		}
		if dragButtons != 0 || prevTarget != nil {
			if dest, ok := v.findCrossScreenTarget(ev, box); ok {
				if remaining == 0 && dest.target != nil {
					dest.target.mu.Lock()
					dest.target.wantFocus = true
					dest.target.mu.Unlock()
					dest.target.update(func() {})
				}
				if !may {
					return false
				}
				d := dest.display
				v.queue(inputEvent{Kind: "pointer", Action: "up", Button: button, X: dest.x, Y: dest.y, Display: &d})
				return true
			}
		}
		if prevTarget != nil {
			if !may {
				return false
			}
			d := prevTarget.display
			v.queue(inputEvent{Kind: "pointer", Action: "up", Button: button, X: prevTarget.x, Y: prevTarget.y, Display: &d})
			return true
		}
		if multi {
			if d, nx, ny, ok := nearestDisplayInLayout(tiles, ev.x, ev.y); ok {
				if !may {
					return false
				}
				v.queue(inputEvent{Kind: "pointer", Action: "up", Button: button, X: nx, Y: ny, Display: &d})
				return true
			}
		}
		if !may || !hasPic {
			return false
		}
		v.queue(inputEvent{Kind: "pointer", Action: "up", Button: button, X: fx, Y: fy})
		return true
	}
	return false
}

// moveEvery is how often the writer sends the pointer's newest move at
// most; the moves between are left out.
const moveEvery = 8 * time.Millisecond

// release reports whether an event lets go of a key or a button: those are
// never dropped, so nothing stays held on the host.
func release(e inputEvent) bool {
	switch e.Kind {
	case "pointer":
		return e.Action == "up"
	case "key", "scan":
		return !e.Down
	}
	return false
}

// queue passes one input event to the media connection's writer. A move
// becomes the pending one (a newer move replaces it before it is sent);
// any other event sends the pending move first, so the order holds.
// Notes: a full queue drops a press rather than stall the window; a
// release it keeps aside, and the writer sends it once the queue drains.
func (v *viewer) queue(e inputEvent) {
	v.mu.Lock()
	if e.Kind == "pointer" && e.Action == "move" {
		v.move = &e
		v.mu.Unlock()
		select {
		case v.moved <- struct{}{}:
		default:
		}
		return
	}
	pending := v.move
	v.move = nil
	if v.swapping() {
		e = swapCtrlMeta(e)
	}
	v.mu.Unlock()
	for _, p := range []*inputEvent{pending, &e} {
		if p == nil {
			continue
		}
		select {
		case v.out <- controlPacket(*p):
		default:
			if release(*p) {
				v.mu.Lock()
				v.releases = append(v.releases, *p)
				v.mu.Unlock()
				select {
				case v.moved <- struct{}{}:
				default:
				}
			}
		}
	}
}

// takeReleases hands over the releases a full queue kept aside.
func (v *viewer) takeReleases() []inputEvent {
	v.mu.Lock()
	defer v.mu.Unlock()
	r := v.releases
	v.releases = nil
	return r
}

// writer is the media connection's one writer, which keeps packets whole
// and in order: the queued packets, the releases a full queue kept aside
// once it drained, and the pending move at most every moveEvery, until
// done closes or a write fails.
func (v *viewer) writer(w io.Writer, done <-chan struct{}) {
	var last time.Time
	var later <-chan time.Time
	sendMove := func() error {
		v.mu.Lock()
		m := v.move
		v.move = nil
		v.mu.Unlock()
		if m == nil {
			return nil
		}
		last = time.Now()
		return localapi.WritePacket(w, controlPacket(*m))
	}
	sendReleases := func() error {
		if len(v.out) > 0 {
			return nil // after the queue, which came first
		}
		for _, r := range v.takeReleases() {
			if err := localapi.WritePacket(w, controlPacket(r)); err != nil {
				return err
			}
		}
		return nil
	}
	for {
		var err error
		select {
		case p := <-v.out:
			if err = localapi.WritePacket(w, p); err == nil {
				err = sendReleases()
				if err == nil && len(v.out) == 0 {
					v.typer.resume()
				}
			}
		case <-v.moved:
			if err = sendReleases(); err != nil {
				return
			}
			if wait := moveEvery - time.Since(last); wait > 0 {
				if later == nil {
					later = time.After(wait)
				}
				continue
			}
			err = sendMove()
		case <-later:
			later = nil
			err = sendMove()
		case <-done:
			return
		}
		if err != nil {
			return
		}
	}
}

// keyboardModes are RustDesk's keyboard modes, in the viewer's order.
var keyboardModes = []string{"map", "translate", "legacy"}

// grabsKeyboard is whether the core can grab the keyboard here (Map and
// Translate: a hook on Windows, an event tap on macOS, a GTK seat grab on
// Linux); elsewhere every viewer works in Legacy mode.
const grabsKeyboard = runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "linux"

// setKeyboardMode remembers the viewers' keyboard mode; each viewer grabs
// in it the next time the pointer is over its picture.
func (a *App) setKeyboardMode(mode string) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	p.KeyboardMode = mode
	a.setPrefs(p)
}

// setShowPointer remembers whether the viewers mark the host's pointer.
func (a *App) setShowPointer(show bool) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	p.HidePointer = !show
	a.setPrefs(p)
}

// setToolbarAt remembers where the viewers' toolbar sits (Prefs.ToolbarAt).
// Side effects: writes gui.json.
func (a *App) setToolbarAt(at float32) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	p.ToolbarAt = at
	a.setPrefs(p)
}

// toolbarAt is where the viewers' toolbar sits (Prefs.ToolbarAt), held
// within its range.
func (a *App) toolbarAt() float32 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return min(max(a.prefs.ToolbarAt, -0.5), 0.5)
}

// showPointer reports whether the viewers mark the host's pointer (on
// unless switched off).
func (a *App) showPointer() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.prefs.HidePointer
}

// keyboardMode is the remembered keyboard mode (Map unless chosen).
func (a *App) keyboardMode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch m := a.prefs.KeyboardMode; {
	case !grabsKeyboard:
		return "legacy"
	case m == "translate" || m == "legacy":
		return m
	}
	return "map"
}

// grabKeyboard asks the core to grab `window`'s keyboard in `mode` for tab
// t, or to end the grab ("off"), when grabTurn says the call is t's.
// Returns: the core's answer; nil for an end that was not t's to make.
func (a *App) grabKeyboard(lib *core.Lib, window uintptr, t any, mode string) error {
	a.mu.Lock()
	call := grabTurn(&a.grabbing, window, t, mode)
	a.mu.Unlock()
	if !call {
		return nil
	}
	err := lib.KeyboardGrab(window, mode)
	if err != nil && mode != "off" {
		a.mu.Lock()
		if a.grabbing[window] == t {
			delete(a.grabbing, window)
		}
		a.mu.Unlock()
	}
	return err
}

// grabTurn keeps which tab holds each window's keyboard grab and decides
// whether t's call reaches the core. The core holds one grab per window,
// while each tab follows its own: the tab that asked last holds it, and
// only that tab ends it (regression: as the shown tab changed, the tab
// just hidden ended the grab the newly shown one had taken a moment
// before; the shown tab still took itself for grabbing, dropped the
// window's own keys, and only text reached the host — no Tab, Enter,
// Delete or Shift).
// Notes: the caller holds a.mu.
func grabTurn(holders *map[uintptr]any, window uintptr, t any, mode string) bool {
	if *holders == nil {
		*holders = map[uintptr]any{}
	}
	if mode != "off" {
		(*holders)[window] = t
		return true
	}
	if holder, held := (*holders)[window]; !held || holder != t {
		return false
	}
	delete(*holders, window)
	return true
}

// inputStalled reports whether the session cannot take input now: it is
// reconnecting, the engine has refused input for more than
// inputPauseGrace, or no frame nor stats came for stalledFeed while the
// host sends video. The keyboard grab steps aside meanwhile, so the
// controller's own keyboard keeps working (Alt+Tab, the Windows key, its
// input method, other programs) instead of feeding a session that drops
// what it is given.
// Notes: the caller holds v.mu.
func (v *viewer) inputStalled(now time.Time) bool {
	return v.phase.State == "reconnecting" ||
		v.paused && now.Sub(v.pausedAt) > inputPauseGrace ||
		v.start.Width > 0 && now.Sub(v.heardAt) > stalledFeed
}

// inputPauseGrace is how long the engine may refuse input before the
// keyboard grab steps aside.
const inputPauseGrace = 500 * time.Millisecond

// syncGrab has the core grab the keyboard for this viewer's window while
// the pointer is anywhere in its pane (inPane: not covered, see covered) in
// Map or Translate mode and the session takes input, and ends the grab
// otherwise; a grab it holds is renewed after a key got past it and once
// its window became active again (grabCall). A grab the core refuses
// leaves the viewer in Legacy mode.
// Side effects: starts the app's key reader with the first grab; asks how
// the grab stands while it holds (askGrabState). Call it on the main
// thread.
func (v *viewer) syncGrab(inPane bool) {
	want := ""
	now := time.Now()
	v.mu.Lock()
	stalled := v.inputStalled(now)
	v.mu.Unlock()
	if inPane && v.control && !stalled {
		if mode := v.app.keyboardMode(); mode != "legacy" {
			want = mode
		}
	}
	w := v.home.Load()
	var active uint64
	if w != nil {
		active = w.activeGen()
	}
	v.mu.Lock()
	have, refused := v.grabbed, v.noGrab
	renewing := want != "" && want == have && (v.renew || v.grabGen != active)
	v.mu.Unlock()
	if !grabCall(want, have, refused, renewing) {
		if want != "" {
			v.askGrabState(now)
		}
		return
	}
	lib, err := coreLib()
	if err != nil || w == nil {
		return
	}
	window := w.win.NativeHandle()
	mode := want
	if mode == "" {
		mode = "off"
	}
	err = v.app.grabKeyboard(lib, window, v, mode)
	v.mu.Lock()
	v.window = window
	if v.noGrab = err != nil; v.noGrab {
		want = ""
	}
	if have != "" && want == "" {
		v.ungrabbed = now
	}
	if want != "" {
		v.grabbedAt, v.renew, v.grabGen = now, false, active
		v.kb.at = time.Time{} // ask how the renewed grab stands at once
	}
	v.grabbed = want
	v.mu.Unlock()
	if want != "" {
		v.app.keyReader.Do(func() { go v.app.readKeys(lib) })
		v.askGrabState(now)
	}
}

// grabCall decides whether a viewer asks the core about its grab: when what
// it wants changes, and to renew the grab it holds (renewing); never to
// take a grab the core refused.
func grabCall(want, have string, refused, renewing bool) bool {
	if refused && want != "" {
		return false
	}
	return want != have || renewing
}

// grabStatus is how the core last said a viewer's keyboard grab stands
// (core.KeyboardState), for the toolbar's dots and the log.
type grabStatus struct {
	core.KeyboardState
	// at: when the core was asked; missed: when a key the grab should have
	// taken last reached the window.
	at, missed time.Time
	// logged is the state the log last noted as letting keys pass ("" while
	// the grab takes them).
	logged string
	// asking: a redraw that asks again is on its way.
	asking bool
}

// Timings of the grab's status: how often a viewer that grabs asks the core
// how its grab stands; how soon after the grab was taken a key reaching the
// window was typed before it (not missed); how long a missed key keeps the
// second dot amber.
const (
	grabAskEvery  = 500 * time.Millisecond
	grabMissGrace = 150 * time.Millisecond
	grabMissShown = 3 * time.Second
)

// askGrabState asks the core, at most every grabAskEvery, how the grab
// stands; notes in the log when it starts letting keys pass and when it
// takes them again; asks for a renewal where one helps (the tap or hook
// off, the grab gone or another window's); and has the window drawn again
// to ask once more while the grab lasts. The core is asked on a timer's
// goroutine, never on the main thread (it may take a while).
// Notes: call on the main thread while the viewer grabs.
func (v *viewer) askGrabState(now time.Time) {
	v.mu.Lock()
	due, again := now.Sub(v.kb.at) >= grabAskEvery, !v.kb.asking
	v.kb.asking = true
	v.mu.Unlock()
	if !again {
		return
	}
	wait := grabAskEvery
	if due {
		wait = 0
	}
	time.AfterFunc(wait, func() {
		v.mu.Lock()
		window, grabbed := v.window, v.grabbed
		v.mu.Unlock()
		if lib, err := coreLib(); err == nil && grabbed != "" {
			if s, err := lib.KeyboardState(window); err == nil {
				v.noteGrabState(s, time.Now())
			}
		}
		v.updateStats(func() {
			v.mu.Lock()
			v.kb.asking = false
			v.mu.Unlock()
		})
	})
}

// noteGrabState keeps what the core said of the grab (askGrabState).
// Side effects: a log line as the grab starts letting keys pass, with why,
// and as it takes them again — not for another program in front, which is
// what switching programs does (a key missed meanwhile says it); asks for a
// renewal where one helps.
func (v *viewer) noteGrabState(s core.KeyboardState, now time.Time) {
	v.mu.Lock()
	v.kb.KeyboardState, v.kb.at = s, now
	logged := v.kb.logged
	passing := s.State != "taking" && s.State != "behind"
	if passing {
		v.kb.logged = s.State
	} else {
		v.kb.logged = ""
	}
	switch s.State {
	case "off", "none", "other-window":
		v.renew = true
	}
	device := v.device
	v.mu.Unlock()
	switch {
	case passing && logged != s.State:
		log.Printf("keyboard: the grab for %s lets keys pass: %s%s; renewing it where that helps", device, s.State, holderNote(s.Holder))
	case !passing && logged != "":
		log.Printf("keyboard: the grab for %s takes the keys again", device)
	}
}

// holderNote names the program a grab state names, for the log.
func holderNote(holder string) string {
	if holder == "" {
		return ""
	}
	return " (" + holder + ")"
}

// grabLetPass reports whether a key that reached the window had to get past
// a grab in mode: in Map every key goes by position, so any key the window
// sees did; in Translate the keys that type stay the controller's by design,
// so only those that never type (Enter, Esc, Backspace, Tab, Delete,
// Insert, the arrows, Home, End, Page Up and Down, the F keys) and shortcuts
// did — Cmd or Ctrl on a Mac; Win, Ctrl or Alt on Linux (AltGr is a key of
// its own there); Win, or Ctrl or Alt alone, on Windows (Ctrl and Alt
// together are AltGr, which types).
func grabLetPass(mode string, ev remoteEv, goos string) bool {
	if ev.kind != evKeyDown {
		return false
	}
	if _, ok := keyNames[ev.key]; !ok {
		return false
	}
	if mode == "map" {
		return true
	}
	ctrl, alt, meta := ev.mods&ui.Ctrl != 0, ev.mods&ui.Alt != 0, ev.mods&ui.Super != 0
	switch {
	case meta, goos == "darwin" && ctrl, goos == "linux" && (ctrl || alt), goos == "windows" && ctrl != alt:
		return true
	}
	return !typing[ev.key] && !punctuation[ev.key]
}

// punctuation are the named keys besides the letters and digits (typing)
// that type a character, which Translate leaves to the controller's layout:
// Space and the punctuation keys.
var punctuation = map[ui.Key]bool{
	ui.KeySpace: true, ui.KeyMinus: true, ui.KeyEqual: true, ui.KeyComma: true, ui.KeyPeriod: true,
	ui.KeySlash: true, ui.KeySemicolon: true, ui.KeyQuote: true, ui.KeyBracketLeft: true,
	ui.KeyBracketRight: true, ui.KeyBackslash: true, ui.KeyBackquote: true,
}

// dot is one of the toolbar's keyboard dots: off, on, or amber.
type dot int

const (
	dotOff dot = iota
	dotOn
	dotWarn
)

// grabDots are the toolbar's keyboard dots: the first on while the viewer
// holds the grab; the second on while the core says the grab takes the keys
// and none got past it within grabMissShown, amber otherwise; both off
// without a grab.
func grabDots(grabbing bool, s grabStatus, now time.Time) (first, second dot) {
	if !grabbing {
		return dotOff, dotOff
	}
	if s.State != "taking" && s.State != "" || !s.missed.IsZero() && now.Sub(s.missed) < grabMissShown {
		return dotOn, dotWarn
	}
	if s.State == "" {
		return dotOn, dotOff // not asked yet
	}
	return dotOn, dotOn
}

// grabHint says in the keyboard button's tooltip how the grab stands.
func grabHint(grabbing bool, s grabStatus, now time.Time) string {
	if !grabbing {
		return L.ViewerKeyboardGrabOff()
	}
	if !s.missed.IsZero() && now.Sub(s.missed) < grabMissShown && s.State == "taking" {
		return L.ViewerKeyboardGrabMissed()
	}
	switch s.State {
	case "taking", "":
		return L.ViewerKeyboardGrabTaking()
	case "secure-input":
		if s.Holder != "" {
			return L.ViewerKeyboardGrabSecureBy(s.Holder)
		}
		return L.ViewerKeyboardGrabSecure()
	case "behind":
		return L.ViewerKeyboardGrabBehind()
	case "no-reader":
		return L.ViewerKeyboardGrabNoReader()
	}
	return L.ViewerKeyboardGrabRenewing()
}

// missedKeyLocked notes a key that got past the grab: the second dot turns
// amber, the grab is renewed, and the log says so once in a while.
// Notes: the caller holds v.mu.
func (v *viewer) missedKeyLocked(name string, now time.Time) {
	first := v.kb.missed.IsZero() || now.Sub(v.kb.missed) >= grabMissShown
	v.kb.missed, v.renew = now, true
	if first {
		state := v.kb.State
		if state == "" {
			state = "not asked yet"
		}
		log.Printf("keyboard: %s for %s got past the %s grab (the core last said: %s%s); sent it as typed, renewing the grab",
			name, v.device, v.grabbed, state, holderNote(v.kb.Holder))
	}
}

// defaultPointerLockRelease is the canonical default shortcut that unlocks
// OS relative mouse capture in 3D games.
const defaultPointerLockRelease = "ctrl+alt+shift+m"

// pointerReleaseSpec is a parsed Relative Mouse release shortcut with both its
// MyGo key (Legacy/ungrabbed path) and PC set-1 scan code (Map/Translate grab path).
type pointerReleaseSpec struct {
	ctrl, alt, shift, meta bool
	key                    string
	uiKey                  ui.Key
	scanCode               uint32
}

// keyScanCodes maps canonical keyNames values to PC set-1 scan codes matching
// core/kyokai-core/src/keyboard.rs, mac.rs, and linux.rs.
var keyScanCodes = map[string]uint32{
	"escape": 0x01,
	"1":      0x02, "2": 0x03, "3": 0x04, "4": 0x05, "5": 0x06,
	"6": 0x07, "7": 0x08, "8": 0x09, "9": 0x0A, "0": 0x0B,
	"minus": 0x0C, "equal": 0x0D, "backspace": 0x0E, "tab": 0x0F,
	"q": 0x10, "w": 0x11, "e": 0x12, "r": 0x13, "t": 0x14,
	"y": 0x15, "u": 0x16, "i": 0x17, "o": 0x18, "p": 0x19,
	"bracket-left": 0x1A, "bracket-right": 0x1B, "enter": 0x1C,
	"a": 0x1E, "s": 0x1F, "d": 0x20, "f": 0x21, "g": 0x22,
	"h": 0x23, "j": 0x24, "k": 0x25, "l": 0x26,
	"semicolon": 0x27, "quote": 0x28, "backquote": 0x29, "backslash": 0x2B,
	"z": 0x2C, "x": 0x2D, "c": 0x2E, "v": 0x2F, "b": 0x30,
	"n": 0x31, "m": 0x32,
	"comma": 0x33, "period": 0x34, "slash": 0x35, "space": 0x39,
	"f1": 0x3B, "f2": 0x3C, "f3": 0x3D, "f4": 0x3E, "f5": 0x3F,
	"f6": 0x40, "f7": 0x41, "f8": 0x42, "f9": 0x43, "f10": 0x44,
	"f11": 0x57, "f12": 0x58,
	"home": 0xE047, "up": 0xE048, "page-up": 0xE049,
	"left": 0xE04B, "right": 0xE04D,
	"end": 0xE04F, "down": 0xE050, "page-down": 0xE051,
	"insert": 0xE052, "delete": 0xE053,
}

// nameToUIKey is populated in init() once letters and digits have been added to keyNames.
var nameToUIKey = map[string]ui.Key{}

// parsePointerReleaseSpec parses a canonical shortcut string (e.g.
// "ctrl+alt+shift+m"), falling back to defaultPointerLockRelease when empty or
// invalid.
func parsePointerReleaseSpec(raw string) pointerReleaseSpec {
	def := pointerReleaseSpec{ctrl: true, alt: true, shift: true, key: "m", uiKey: ui.KeyM, scanCode: 0x32}
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return def
	}
	var spec pointerReleaseSpec
	for _, part := range strings.Split(raw, "+") {
		part = strings.TrimSpace(part)
		switch part {
		case "":
			return def
		case "ctrl", "control":
			spec.ctrl = true
		case "alt", "option":
			spec.alt = true
		case "shift":
			spec.shift = true
		case "meta", "cmd", "command", "win", "super":
			spec.meta = true
		default:
			if spec.key != "" {
				return def
			}
			uk, okKey := nameToUIKey[part]
			sc, okScan := keyScanCodes[part]
			if !okKey || !okScan {
				return def
			}
			spec.key = part
			spec.uiKey = uk
			spec.scanCode = sc
		}
	}
	if spec.key == "" || (!spec.ctrl && !spec.alt && !spec.shift && !spec.meta) {
		return def
	}
	return spec
}

// recordPointerReleaseSpec validates a pressed key combination for customizing
// the Relative Mouse release shortcut. Requires at least one modifier plus a
// supported non-modifier key so bare game keys cannot be recorded accidentally.
func recordPointerReleaseSpec(key ui.Key, mods ui.Modifiers) (string, bool) {
	name, ok := keyNames[key]
	if !ok {
		return "", false
	}
	if _, ok := keyScanCodes[name]; !ok {
		return "", false
	}
	if mods&(ui.Ctrl|ui.Alt|ui.Shift|ui.Super) == 0 {
		return "", false
	}
	var parts []string
	if mods&ui.Ctrl != 0 {
		parts = append(parts, "ctrl")
	}
	if mods&ui.Alt != 0 {
		parts = append(parts, "alt")
	}
	if mods&ui.Shift != 0 {
		parts = append(parts, "shift")
	}
	if mods&ui.Super != 0 {
		parts = append(parts, "meta")
	}
	parts = append(parts, name)
	return strings.Join(parts, "+"), true
}

// formatPointerReleaseKeys formats a Relative Mouse release shortcut using
// OS-appropriate modifier names: Control/Option/Shift/Command on macOS,
// Ctrl/Alt/Shift/Win on Windows, and Ctrl/Alt/Shift/Super on Linux.
func formatPointerReleaseKeys(raw, goos string) string {
	spec := parsePointerReleaseSpec(raw)
	var parts []string
	if spec.ctrl {
		if goos == "darwin" {
			parts = append(parts, "Control")
		} else {
			parts = append(parts, "Ctrl")
		}
	}
	if spec.alt {
		if goos == "darwin" {
			parts = append(parts, "Option")
		} else {
			parts = append(parts, "Alt")
		}
	}
	if spec.meta {
		switch goos {
		case "darwin":
			parts = append(parts, "Command")
		case "windows":
			parts = append(parts, "Win")
		default:
			parts = append(parts, "Super")
		}
	}
	if spec.shift {
		parts = append(parts, "Shift")
	}
	parts = append(parts, displayKeyName(spec.key))
	return strings.Join(parts, "+")
}

// displayKeyName turns a canonical keyNames token into a human-readable keycap label.
func displayKeyName(name string) string {
	if len(name) == 1 {
		return strings.ToUpper(name)
	}
	switch name {
	case "escape":
		return "Esc"
	case "backspace":
		return "Backspace"
	case "tab":
		return "Tab"
	case "space":
		return "Space"
	case "enter":
		return "Enter"
	case "delete":
		return "Delete"
	case "insert":
		return "Insert"
	case "home":
		return "Home"
	case "end":
		return "End"
	case "page-up":
		return "PageUp"
	case "page-down":
		return "PageDown"
	case "minus":
		return "-"
	case "equal":
		return "="
	case "comma":
		return ","
	case "period":
		return "."
	case "slash":
		return "/"
	case "semicolon":
		return ";"
	case "quote":
		return "'"
	case "bracket-left":
		return "["
	case "bracket-right":
		return "]"
	case "backslash":
		return `\`
	case "backquote":
		return "`"
	}
	if strings.HasPrefix(name, "f") && len(name) <= 3 {
		return strings.ToUpper(name)
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// pointerLockReleaseKeysFor returns the OS-formatted Relative Mouse release
// shortcut currently configured on a (or the default when nil/unset).
func (a *App) pointerLockReleaseKeysFor(goos string) string {
	var raw string
	if a != nil {
		a.mu.Lock()
		raw = a.prefs.PointerLockRelease
		a.mu.Unlock()
	}
	return formatPointerReleaseKeys(raw, goos)
}

// pointerLockReleaseSpec returns the parsed Relative Mouse release shortcut
// currently configured on a (or the default when nil/unset).
func (a *App) pointerLockReleaseSpec() pointerReleaseSpec {
	var raw string
	if a != nil {
		a.mu.Lock()
		raw = a.prefs.PointerLockRelease
		a.mu.Unlock()
	}
	return parsePointerReleaseSpec(raw)
}

// releaseKeysLabel returns this viewer's OS-formatted Relative Mouse release
// shortcut string.
func (v *viewer) releaseKeysLabel(goos string) string {
	return v.app.pointerLockReleaseKeysFor(goos)
}

// isPointerLocked reports whether OS relative mouse lock is currently active.
func (v *viewer) isPointerLocked() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.ptrLocked
}

// matchesPointerReleaseKey reports whether a local UI key-down event matches
// the configured Relative Mouse release shortcut.
func (v *viewer) matchesPointerReleaseKey(ev remoteEv) bool {
	spec := v.app.pointerLockReleaseSpec()
	return ev.key == spec.uiKey &&
		(ev.mods&ui.Ctrl != 0) == spec.ctrl &&
		(ev.mods&ui.Alt != 0) == spec.alt &&
		(ev.mods&ui.Shift != 0) == spec.shift &&
		(ev.mods&ui.Super != 0) == spec.meta
}

// isGrabModifierScan reports whether a PC set-1 scan code is one of the
// physical modifier keys tracked for local pointer-lock release detection.
func isGrabModifierScan(code uint32) bool {
	switch code {
	case 0x1D, 0xE01D, 0x38, 0xE038, 0x2A, 0x36, 0xE05B, 0xE05C:
		return true
	}
	return false
}

// takeGrabScan inspects a grabbed scan-code event for the Relative Mouse
// release shortcut before forwarding to the remote host. Tracks physical
// modifier scan codes so Map and Translate modes release pointer lock reliably
// on Windows, macOS, and Linux regardless of Swap Ctrl/Cmd.
// Returns: true if the event was consumed locally to release pointer lock.
func (v *viewer) takeGrabScan(ev core.KeyEvent) bool {
	spec := v.app.pointerLockReleaseSpec()
	v.mu.Lock()
	if isGrabModifierScan(ev.Code) {
		if v.grabMods == nil {
			v.grabMods = map[uint32]bool{}
		}
		if ev.Down != 0 {
			v.grabMods[ev.Code] = true
		} else {
			delete(v.grabMods, ev.Code)
		}
	}
	if ev.Down == 0 && v.swallowScan != 0 && v.swallowScan == ev.Code {
		v.swallowScan = 0
		v.mu.Unlock()
		return true
	}
	locked := v.ptrLocked
	ctrl := v.grabMods[0x1D] || v.grabMods[0xE01D]
	alt := v.grabMods[0x38] || v.grabMods[0xE038]
	shift := v.grabMods[0x2A] || v.grabMods[0x36]
	meta := v.grabMods[0xE05B] || v.grabMods[0xE05C]
	matched := locked && ev.Down != 0 && ev.Code == spec.scanCode &&
		ctrl == spec.ctrl && alt == spec.alt && shift == spec.shift && meta == spec.meta
	if matched {
		v.swallowScan = ev.Code
	}
	v.mu.Unlock()
	if matched {
		v.setPointerLock(false)
		return true
	}
	return false
}

// setPointerLock toggles OS-level relative mouse lock (ABI 11) for 3D gaming
// mouse input. When enabled, a 1000 Hz polling goroutine reads raw pointer
// deltas via kyokai_pointer_read and sends Event::PointerRel to the host.
// Side effects: confines/releases the OS cursor and starts/stops the delta loop.
func (v *viewer) setPointerLock(on bool) {
	v.mu.Lock()
	if on == v.ptrLocked {
		v.mu.Unlock()
		return
	}
	if !on {
		stop := v.ptrStop
		v.ptrLocked = false
		v.ptrStop = nil
		v.mu.Unlock()
		if stop != nil {
			close(stop)
		}
		if lib, err := coreLib(); err == nil {
			lib.PointerGrab(0, false)
		}
		v.bump()
		return
	}
	w := v.home.Load()
	v.mu.Unlock()
	if w == nil || w.win == nil {
		return
	}
	hwnd := w.win.NativeHandle()
	if hwnd == 0 {
		return
	}
	lib, err := coreLib()
	if err != nil || !lib.PointerGrab(hwnd, true) {
		return
	}
	stop := make(chan struct{})
	v.mu.Lock()
	v.ptrLocked = true
	v.ptrStop = stop
	v.mu.Unlock()
	v.bump()
	go func() {
		tk := time.NewTicker(time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tk.C:
				dx, dy, ok := lib.PointerRead()
				if !ok {
					v.setPointerLock(false)
					return
				}
				if dx != 0 || dy != 0 {
					pkt := controlPacket(inputEvent{Kind: "pointer-rel", DX: float32(dx), DY: float32(dy)})
					select {
					case v.out <- pkt:
					default:
					}
				}
			}
		}
	}()
}

// endGrab lets go of the keyboard hook when the pane loses focus, a menu
// opens or the connection ends.
func (v *viewer) endGrab() {
	v.setPointerLock(false)
	v.mu.Lock()
	window, grabbed := v.window, v.grabbed
	v.grabbed = ""
	v.grabMods = nil
	v.swallowScan = 0
	if grabbed != "" {
		v.ungrabbed = time.Now()
	}
	v.mu.Unlock()
	if grabbed == "" {
		return // nothing to let go: the core library need not load here
	}
	if lib, err := coreLib(); err == nil {
		_ = v.app.grabKeyboard(lib, window, v, "off")
	}
}

// readKeys passes the keys the core's keyboard grab takes to the viewer
// whose window they were taken for, as scan-code input events.
// Notes: runs for the app's lifetime once a viewer grabbed the keyboard;
// keys for a window that closed are dropped (its session ends). It asks
// again well within the core's READER_GONE (a second), which takes keys
// only while the GUI reads them.
func (a *App) readKeys(lib *core.Lib) {
	kb := lib.Keyboard()
	for {
		ev, ok, err := kb.Read(250 * time.Millisecond)
		if err != nil {
			return
		}
		if !ok {
			continue
		}
		a.mu.Lock()
		viewers := make([]*viewer, 0, len(a.viewers))
		for _, v := range a.viewers {
			viewers = append(viewers, v)
		}
		a.mu.Unlock()
		if v := grabFor(viewers, ev); v != nil {
			if !v.takeGrabScan(ev) {
				v.queue(scanEvent(ev))
			}
		} else {
			a.takeKey(ev) // a Remote Desktop or VNC tab's (servicetab.go)
		}
	}
}

// grabFor is the viewer a key the grab took belongs to: of the tabs that
// share its window, the one holding the grab; a release, which the core
// also queues as a grab ends, goes to the tab whose grab there ended last
// (regression: those releases were dropped, and a key stayed held on the
// host when the grab stepped aside). Nil for none that may control input.
func grabFor(viewers []*viewer, ev core.KeyEvent) *viewer {
	var ended *viewer
	var at time.Time
	for _, v := range viewers {
		v.mu.Lock()
		here, grabbing, ungrabbed, may := v.window == ev.Window, v.grabbed != "", v.ungrabbed, v.control
		v.mu.Unlock()
		switch {
		case !here || !may:
		case grabbing:
			return v
		case ev.Down == 0 && ungrabbed.After(at):
			ended, at = v, ungrabbed
		}
	}
	return ended
}

// scanEvent is the host's input event for a key the grab took.
func scanEvent(ev core.KeyEvent) inputEvent {
	return inputEvent{Kind: "scan", Code: ev.Code, Down: ev.Down != 0, Caps: ev.Caps != 0, Num: ev.Num != 0}
}

// pointerKeys gives a picture the text focus while the pointer is over it,
// or anywhere in its pane where the grab holds (inPane), unless something
// over the panes takes the keyboard (covered): typed text then goes to the
// session the grab sends the keys to, with panes side by side the one under
// the pointer (doc/en-us/remote-desktop.md, "Keyboard modes").
func pointerKeys(img ui.Element, inPane, hovered, covered bool) {
	if (inPane || hovered) && !covered && !img.Focused() {
		img.Focus()
	}
}

// inPane reports whether the pointer is in the viewer's pane in the frame
// being built (viewerWindow.pointerIn).
func (v *viewer) inPane() bool {
	w := v.home.Load()
	return w != nil && w.pointerOver(v)
}

// maxTextEvent is the most a host takes in one text event, in bytes.
const maxTextEvent = 4096

// typeClipPiece is the piece size (in bytes, split on UTF-8 rune boundaries)
// sent per step by Type the clipboard: small enough that progress updates
// smoothly, other input interleaves cleanly, and Stop takes effect at once.
const typeClipPiece = 256

// screenClipPiece is the piece size for RDP/VNC Type the clipboard so long
// pastes stay cancellable and never overflow RDP's pending input queue.
const screenClipPiece = 64

// clipTyper coordinates one cancellable Type the clipboard job for a viewer
// or Remote Desktop/VNC screen: progress reporting, Stop cancellation, and
// automatic cancellation on disconnect/close so nothing replays on reconnect.
type clipTyper struct {
	mu     sync.Mutex
	done   int
	total  int
	stopCh chan struct{}
	room   chan struct{} // one waiter, only while a full input queue drains
}

// start reserves the job before dispatching a potentially slow clipboard read.
// Its cancellation channel also identifies this particular paste.
func (ct *clipTyper) start() <-chan struct{} {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.stopCh != nil {
		close(ct.stopCh)
	}
	ct.stopCh = make(chan struct{})
	ct.room = nil
	ct.done, ct.total = 0, 0
	return ct.stopCh
}

// owns reports whether a worker may start another operation on this pane.
func (ct *clipTyper) owns(job <-chan struct{}) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.stopCh == job
}

// progress records completed pieces only for the job that still owns the pane.
func (ct *clipTyper) progress(job <-chan struct{}, done, total int) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.stopCh != job {
		return false
	}
	ct.done, ct.total = done, total
	return true
}

// finish cancels the current job for Stop (nil) or retires its own completion.
func (ct *clipTyper) finish(job <-chan struct{}) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.stopCh == nil || job != nil && ct.stopCh != job {
		return false
	}
	close(ct.stopCh)
	ct.stopCh = nil
	ct.room = nil
	return true
}

// resume wakes a paste once the writer has delivered earlier input and any
// deferred releases. A blocked paste never needs a polling timer.
func (ct *clipTyper) resume() {
	ct.mu.Lock()
	if ct.room != nil {
		close(ct.room)
		ct.room = nil
	}
	ct.mu.Unlock()
}

// enqueue checks cancellation and queues a piece under the same lock. Waiting
// for space happens outside the lock. Stop wins even if both wakeups are ready.
func (ct *clipTyper) enqueue(job <-chan struct{}, out chan<- []byte, packet []byte) bool {
	for {
		ct.mu.Lock()
		if ct.stopCh != job {
			ct.mu.Unlock()
			return false
		}
		select {
		case out <- packet:
			ct.done++
			ct.mu.Unlock()
			return true
		default:
			room := make(chan struct{})
			ct.room = room
			ct.mu.Unlock()
			select {
			case <-job:
				return false
			case <-room:
			}
		}
	}
}

// state reports whether typing is active and its completion percentage (0..100).
func (ct *clipTyper) state() (active bool, pct int) {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.stopCh == nil || ct.total == 0 {
		return ct.stopCh != nil, 0
	}
	pct = min(max(ct.done*100/ct.total, 0), 100)
	return true, pct
}

// view renders the floating "Typing… XX%" progress pill with a Stop button
// while clipboard typing is active.
func (ct *clipTyper) view(key string, rev *ui.Signal[uint64], onStop func()) {
	ui.Dynamic(func() {
		if rev != nil {
			rev.Get()
		}
		active, pct := ct.state()
		if !active {
			return
		}
		ui.Row().Key(key).Style(
			style.Position(style.Absolute),
			style.Left(0), style.Right(0), style.Bottom(20),
			style.Justify(style.Center),
		).PassThrough(true).Children(func() {
			ui.Row().Style(
				style.Gap(10), style.Padding(6, 12), style.Radius(999),
				style.Background(style.RGBA(20, 20, 24, 0.88)),
				style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.16)),
				style.Align(style.Center),
			).Children(func() {
				ui.Text(L.ViewerTypingProgress(strconv.Itoa(pct))).Style(
					style.FontSize(sizeSmall), style.TextColor(style.Hex("#ffffff")),
					style.FontFeatures("tnum"), style.SingleLine(true),
				)
				ui.Button(L.ViewerTypingStop()).Key(key + "-stop").OnClick(func() {
					if onStop != nil {
						onStop()
					}
				})
			})
		})
	})
}

// textPieces splits text into pieces of at most max bytes, at character
// boundaries, for text events.
func textPieces(text string, max int) []string {
	var out []string
	for len(text) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		out = append(out, text[:cut])
		text = text[cut:]
	}
	if text != "" {
		out = append(out, text)
	}
	return out
}

// drainOut retires queued input and the previous writer's out-of-band
// move and releases. The new connection sends its own current quality.
func (v *viewer) drainOut() {
	v.stopTyping()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.move, v.releases, v.qualityPending = nil, nil, false
	for {
		select {
		case <-v.out:
		default:
			return
		}
	}
}

// stopTyping cancels any active Type the clipboard job and refreshes the pill.
func (v *viewer) stopTyping() {
	if v.typer.finish(nil) {
		v.updateStats(func() {})
	}
}

// typeClipboard types this computer's clipboard text on the host, as keys
// would type it (Actions, Type the clipboard): for a field that refuses
// pasting, or a computer behind a NanoKVM, which has no clipboard; a host
// types it into what has the focus, a NanoKVM as a US keyboard does.
// Sends each piece with back-pressure on v.out (never dropping pieces),
// updates progress with a Stop control, and stops immediately on Stop,
// disconnect, or reconnect (never replaying after a reconnect).
// Notes: reserve synchronously on the UI thread. Read the clipboard on a worker.
func (v *viewer) typeClipboard() {
	v.mu.Lock()
	if !v.canTypeClipboard() {
		v.mu.Unlock()
		return
	}
	job, sid, conn := v.typer.start(), v.session(), v.conn
	v.mu.Unlock()
	read := clipboardRead
	v.updateStats(func() {})
	go func() {
		if !v.typer.owns(job) {
			return
		}
		text := read()
		v.mu.Lock()
		current := v.session() == sid && v.conn == conn && v.canTypeClipboard()
		v.mu.Unlock()
		if !current || text == "" {
			if v.typer.finish(job) {
				v.updateStats(func() {
					if current && text == "" {
						v.app.setToast(L.ViewerClipboardNoText(), true)
					}
				})
			}
			return
		}
		v.typeText(job, text, typeClipPiece)
	}()
}

// canTypeClipboard checks an explicit input action independently of sharing.
// The caller holds v.mu. A wired NanoKVM also supports typing.
func (v *viewer) canTypeClipboard() bool {
	return v.control && v.pumping && v.clip.front && v.phase.State == "connected" &&
		v.phase.ID == v.session() && v.home.Load() != nil
}

// typeText queues UTF-8 pieces in order. The final cancellation check and
// nonblocking enqueue share a lock with Stop, including when a writer stalls.
func (v *viewer) typeText(job <-chan struct{}, text string, pieceMax int) {
	defer func() {
		if v.typer.finish(job) {
			v.updateStats(func() {})
		}
	}()
	if !v.typer.owns(job) {
		return
	}
	pieces := textPieces(text, min(pieceMax, maxTextEvent))
	if v.out == nil || !v.typer.progress(job, 0, len(pieces)) {
		return
	}
	for i, piece := range pieces {
		pkt := controlPacket(inputEvent{Kind: "text", Text: piece})
		if !v.typer.enqueue(job, v.out, pkt) {
			return
		}
		if (i+1)*100/len(pieces) != i*100/len(pieces) {
			v.updateStats(func() {})
		}
	}
}
