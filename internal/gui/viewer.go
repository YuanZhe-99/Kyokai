package gui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// Media packet kinds between the engine and the GUI (the core's
// media::packet).
const (
	packetVideoStart  byte = 1
	packetFrame       byte = 2
	packetControl     byte = 3
	packetStats       byte = 4
	packetCursor      byte = 7
	packetDisplays    byte = 8
	packetActions     byte = 9
	packetCodecs      byte = 11
	packetAudio       byte = 12
	packetInput       byte = 15
	packetStreamFrame byte = 17
)

// keyFrame flags a frame that decodes on its own (media::KEY_FRAME).
const keyFrame byte = 1

// hostActions are the session actions the host offers (media ACTIONS),
// sent only to a session that may control input.
type hostActions struct {
	CtrlAltDel bool `json:"ctrl_alt_del"`
	Blocked    bool `json:"blocked"`
	Privacy    bool `json:"privacy"`
}

// hostStats is what the host's QoS measured and chose (media STATS).
type hostStats struct {
	DelayMS int `json:"delay_ms"`
	FPS     int `json:"fps"`
	Bitrate int `json:"bitrate"`
	// EncodeMS is how long the host takes from a picture to its frame.
	EncodeMS int `json:"encode_ms"`
	// Frames is how many frames the host sent the last second (0 from a
	// 0.4.0 host, which does not say).
	Frames int `json:"frames"`
	// Video is what the host's video is doing: "live", "dark" (its display
	// is off), "recovering" (it opened the video again), "placeholder"
	// (it tries the screen again meanwhile); empty from 0.5.2 and older.
	Video string `json:"video"`
}

// hostPointer is where the host's pointer is (media CURSOR), as fractions
// of the picture.
type hostPointer struct {
	X       float32 `json:"x"`
	Y       float32 `json:"y"`
	Visible bool    `json:"visible"`
	Display *int    `json:"display,omitempty"`
}

// hostDisplay is one entry of hostDisplays.List (the core's video::Display).
type hostDisplay struct {
	X       int  `json:"x"`
	Y       int  `json:"y"`
	Width   int  `json:"width"`
	Height  int  `json:"height"`
	Primary bool `json:"primary"`
}

// hostDisplays are the host's displays and the one shown (media DISPLAYS).
type hostDisplays struct {
	List    []hostDisplay `json:"list"`
	Current int           `json:"current"`
}

// videoStart describes the stream that follows (media::VideoStart).
type videoStart struct {
	Codec  string `json:"codec"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	I444   bool   `json:"i444"`
	// Encoder is the host's encoder and Hardware whether it runs in
	// hardware, as the encoder reports.
	Encoder  string `json:"encoder"`
	Hardware bool   `json:"hardware"`
	// Placeholder says why the host sends its placeholder (the test
	// pattern) instead of its screen: "asleep", "no-display", "agent",
	// "no-encoder", "retrying", "no-codec", "cannot-capture"; empty for the
	// screen, and from 0.5.2 and older.
	Placeholder string `json:"placeholder"`
	// Size is the resolution choice in force on the host (resolutions);
	// only a host that takes the viewer's choice says it (0.6.15 and
	// later).
	Size string `json:"size"`
	// Stream is the host display index in multi-display mode (`multi-display`);
	// nil in single-display mode.
	Stream *int `json:"stream,omitempty"`
}

// codecImpl is which encoder or decoder handles a stream ("" unknown) and
// whether it runs in hardware.
type codecImpl struct {
	name     string
	hardware bool
}

// coreLib loads the core library into the GUI once, for the viewers'
// decoders: next to kyokai-svc, SONAME on Android, or KYOKAI_CORE_LIB in
// development.
var coreLib = sync.OnceValues(func() (*core.Lib, error) {
	if p := os.Getenv("KYOKAI_CORE_LIB"); p != "" {
		return core.Load(p)
	}
	if runtime.GOOS == "android" {
		return core.Load(core.LibraryName())
	}
	svc, err := engineBinary()
	if err != nil {
		return nil, err
	}
	abs, err := filepath.Abs(core.LibraryPath(filepath.Dir(svc)))
	if err != nil {
		return nil, err
	}
	return core.Load(abs)
})

// viewer is the connection to one device, shown as a tab of a viewer
// window (viewerwin.go), which it can move between: from Connecting…,
// through waiting for the device's user (with a password field), to its
// screen, and when it ends why, with Reconnect. Fields after mu are guarded
// by it; the bitmap changes only on the main thread.
type viewer struct {
	app    *App
	device string
	// kvm: the computer wired to the device's NanoKVM USB, not its
	// desktop; own: this computer's own NanoKVM, opened here without a
	// network session (both fixed at creation).
	kvm, own bool
	// n numbers the device's further desktop panes from 2, one per host
	// display (openDisplay); 0 is its first (fixed at creation).
	n int
	// screen is the host display this pane keeps to, numbered from 1 as
	// the Display menu numbers them; 0 until one is chosen or the pane had
	// to move off a display another of the device's panes shows. On the
	// main thread.
	screen int
	// ai serves this computer's own NanoKVM pane to its AI (aipane.go),
	// nil while it is not; aiX and aiY are where the AI's pointer is.
	ai       *paneServe
	aiX, aiY float32
	// inUse: this computer's own NanoKVM is in a controller's use, and
	// takeOver asks the next connection to end that session; guarded by mu.
	inUse, takeOver bool
	// sid is the session the connection is now; a reconnect makes another.
	sid atomic.Uint64
	// title names the device: its friendly name and Device ID.
	title string
	// want is what the connection asks the device for.
	want []string
	// folded: the toolbar is folded to its handle; guarded by mu.
	folded bool
	// The toolbar on the main thread: its offset from the middle of the
	// picture's top edge, its width in the last frame, and whether the
	// pointer was dragging it then. pic is the picture, which takes the
	// keyboard again after a choice in the toolbar.
	barOff      ui.Point
	barW        float32
	barDragging bool
	pic         ui.Handle
	// The toolbar in the pane's header, on the main thread: whether it is
	// there (barInHead), its width there in the last frame, and whether the
	// header drew it in the frame being built, so that it does not float
	// too.
	inHead, barShown bool
	headW            float32
	// directLater: Not now was chosen in the offer to connect directly
	// (directOffer), which stays away for this pane; on the main thread.
	directLater bool
	// address is where the connection dials the device (an IP address
	// or domain name), empty over the network; guarded by mu.
	address string
	// home is the window the tab is in now; nil once the viewer closed.
	home atomic.Pointer[viewerWindow]
	// fit is how many times smaller than the stream the fitted picture
	// shows on screen, a power of two (0 or 1: full size), as the view last
	// drew it: the core converts each picture at half size from 2 on, and
	// the decoder box-filters that further from 4 on (show, shrinkInto), so
	// that the main thread never has to. builtAt is when the view was last
	// built (UnixNano): a tab neither built lately nor shown keeps its
	// newest picture for its next build (show).
	fit     atomic.Int32
	builtAt atomic.Int64
	// The video goroutine's own: the half-size picture it decodes into
	// while the picture shows smaller still, its row sums (shrinkInto),
	// and its decode rate (decodeRate).
	whole *image.RGBA
	sums  []uint32
	rate  decodeRate
	conn  net.Conn
	// out queues control packets (input) for the media connection's writer.
	out chan []byte
	// moved wakes the writer for a pending pointer move (viewerinput.go).
	moved chan struct{}

	mu    sync.Mutex
	start videoStart
	bm    *ui.Bitmap
	// The stream's pictures: the one the bitmap shows (-1: none of them,
	// as a new stream starts), the newest decoded one waiting for the main
	// thread (-1: none), and the third, which the next frame decodes into.
	imgs      [3]*image.RGBA
	nv12s     [3][]byte
	nv12Sizes [3][2]int
	nv12Mode  bool
	shown     int
	ready     int
	readyAt   time.Time
	// streamBegan and firstFrameMS track time-to-first-frame for diagnostics.
	streamBegan  time.Time
	firstFrameMS int64
	state        string // "", or why nothing shows (ended, unsupported)
	// The last second's frame rate, bitrate, and decode and draw times;
	// the counts and sums of the second going on.
	fps, kbps, decodeMS, drawMS float64
	frames, drawn, bytes        int
	decoding, drawing           time.Duration
	counted                     time.Time
	host                        hostStats
	// The viewer's quality choice: preset index (speed, balanced, best),
	// frame-rate cap and full colour (4:4:4).
	preset int
	fpsCap string
	full   bool
	// custom is the custom quality's percentage (customLevels), used with
	// presetCustom.
	custom int
	// software: the viewer's hardware codec is off; this side names only
	// the software codecs, so the host sends one of them.
	software bool
	// lockAfter: the host locks its screen when the session ends.
	lockAfter bool
	// The codecs the host offers ({codecs}, media CODECS) and the viewer's
	// choice among them ("auto" or a codec's name).
	offer []string
	codec string
	// size is the viewer's ceiling for the host's picture (resolutions), sent
	// in its quality message; the menu offers it once the host's stream
	// says which one applies (videoStart.Size).
	size string
	// fpsLimit is the frame rate this computer decodes in time (decodeRate),
	// asked of the host below the cap; 0 while decoding keeps up.
	fpsLimit int
	// decoder is this computer's decoder of the stream, as it reports
	// after its first picture.
	decoder codecImpl
	// swap exchanges Ctrl and Cmd (the Windows key) in what is sent; nil
	// follows swapDefault.
	swap *bool
	// mute: the host's sound is not played (and not asked for).
	mute bool
	// original shows the picture at one point per pixel, scrolled, instead
	// of fitted to the window.
	original bool
	// Input: the picture element's box, whether this session may control
	// input, and the keys sent down.
	box     ui.Rect
	control bool
	held    map[ui.Key]bool
	// The newest pointer move the writer has not sent yet, and the
	// releases a full queue kept aside for it.
	move     *inputEvent
	releases []inputEvent
	// The keyboard grab (viewerinput.go): the mode the core grabs keys in for
	// this window ("" for none), whether the core refused to, and the
	// window's native handle the grab is for.
	grabbed string
	noGrab  bool
	window  uintptr
	// ungrabbed: when this tab's grab last ended (grabFor); grabbedAt: when
	// it was last taken or renewed.
	ungrabbed, grabbedAt time.Time
	// The grab is renewed after a key it should have taken reached the
	// window (renew), and once its window became active again (grabGen:
	// the window's focusGen at the last renewal).
	renew   bool
	grabGen uint64
	// kb is how the core says the grab stands, for the toolbar's dots.
	kb grabStatus
	// The engine refuses input as behind (media INPUT), since when.
	paused   bool
	pausedAt time.Time
	// The host's pointer, which the picture leaves out.
	pointer hostPointer
	// The host's displays, to choose which one shows.
	displays hostDisplays
	// The host's session actions; nil until it offers them.
	actions *hostActions
	// The clipboard's panel (viewerclip.go).
	clip viewerClip
	// The connection's progress as the engine reports it, and whether the
	// stream is running (pump).
	phase   localapi.SessionInfo
	pumping bool
	// The stream's health (watchdog): when the last picture was decoded
	// (the stream's start until the first), when a frame or the host's
	// stats last came, whether the picture is being recovered (none for a
	// while although the host sends frames), and whether to offer waking
	// the host's screen (nothing new for wakeAfter).
	pictureAt  time.Time
	heardAt    time.Time
	recovering bool
	asleep     bool
	// screenAt: when a picture of the host's screen last showed (the
	// stream's start until the first; the host's placeholder is none);
	// screenLost: none for reconnectAfter, so the picture area offers
	// Reconnect.
	screenAt   time.Time
	screenLost bool
	// decodeFailed: the last frame the decoder took failed, and no
	// picture came since (the viewer tells the host why it shows none).
	decodeFailed bool
	// noPictureLogged: the log has a line for the present stretch without a
	// picture (one per stretch, never per frame).
	noPictureLogged bool
	// stalled: the session took no input at the watchdog's last look
	// (inputStalled); a change rebuilds the view, which grabs again.
	stalled bool
	// gate leaves out the frames the decoder cannot use (its own lock).
	gate videoGate
	// The tab's password field while the device waits or refused, and
	// whether to remember what is typed there.
	password string
	remember bool
	// Cross-screen drag state (Desktop only, multidisplay.go): bitmask of
	// held pointer buttons (1<<button), last sibling target entered during
	// drag, and whether this pane should take focus on the next build.
	dragButtons uint8
	dragTarget  *dragDest
	wantFocus   bool
	// Multi-display session state (multidisplay.go): watched host display
	// indices (2+ for composite canvas), layout mode/offsets/topology sig,
	// active per-display decode streams, last rendered tile layout, saved
	// prefs pending host display list, and arrangement editor UI state.
	watched          []int
	layoutMode       string
	layoutOffsets    map[int][2]float32
	layoutSig        string
	savedMulti       *MultiDisplayPrefs
	streams          map[int]*displayStream
	multiTiles       []DisplayRect
	multiBounds      ui.Rect
	arrangeOpen      bool
	arrangeDragIdx   int
	arrangeDragStart ui.Point
	arrangeTileStart [2]float32
}

// sendControl queues a control message (a display choice, a key frame
// request, a session action) for the host.
func (v *viewer) sendControl(msg map[string]any) {
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	select {
	case v.out <- append([]byte{packetControl}, body...):
	default:
	}
}

// session is the connection's current session id (0 before the first).
func (v *viewer) session() uint64 { return v.sid.Load() }

// viewerFor is the connection to a device's desktop, or nil.
func (a *App) viewerFor(device string) *viewer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.viewers[device]
}

// viewerOf is the pane that follows a session, or nil.
func (a *App) viewerOf(id uint64) *viewer {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, v := range a.viewers {
		if v.session() == id {
			return v
		}
	}
	return nil
}

// kvmViewerFor is the connection to the computer wired to a device's
// NanoKVM USB, or nil.
func (a *App) kvmViewerFor(device string) *viewer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.viewers[serviceKey(device, serviceNanokvm)]
}

// connectNanokvm opens the connection to the computer wired to a device's
// NanoKVM USB as a tab of the main window, or shows its tab when it is
// open; one that ended connects again.
// Returns: the tab's tabKey.
// Notes: call on the main thread; one such connection per device.
func (a *App) connectNanokvm(device, address string) string {
	if v := a.kvmViewerFor(device); v != nil {
		if w := v.home.Load(); w != nil {
			w.show(v)
		}
		if !v.live() {
			v.redial("", false)
		}
		return v.tabKey()
	}
	v := a.newViewer(device, a.recentAbout(device), []string{localapi.PermUseNanokvm}, true, 0)
	v.address = address
	a.main.add(v)
	v.redial("", false)
	return v.tabKey()
}

// connectDevice opens the connection to a device's desktop (desktopWant)
// as a tab of the main window, or shows its tab when it is open; a
// connection that ended connects again. address, when set, is where to
// dial the device instead of the network (an IP address or domain name).
// Its AI has a link of its own (ailink.go).
// Notes: call on the main thread; this is the device's first desktop pane,
// further ones keep to other displays (openDisplay).
func (a *App) connectDevice(device, address string, about localapi.About) {
	if v := a.viewerFor(device); v != nil {
		if address != "" {
			v.mu.Lock()
			v.address = address
			v.mu.Unlock()
		}
		if w := v.home.Load(); w != nil {
			w.show(v)
		}
		if !v.live() {
			v.redial("", false)
		}
		return
	}
	v := a.newViewer(device, about, desktopWant, false, 0)
	v.address = address
	a.main.add(v)
	v.redial("", false)
}

// openDisplay opens another desktop pane of v's device that keeps to the
// host's display screen (numbered from 1), in v's window as an entry of its
// own: a session of its own, the panes numbered from the device's second.
// Notes: call on the main thread; the Display menu offers only displays no
// pane of the device shows (freeScreens).
func (a *App) openDisplay(v *viewer, screen int) {
	n := 2
	a.mu.Lock()
	for a.viewers[desktopKey(v.device, n)] != nil {
		n++
	}
	a.mu.Unlock()
	v.mu.Lock()
	address := v.address
	v.mu.Unlock()
	nv := a.newViewer(v.device, a.recentAbout(v.device), desktopWant, false, n)
	nv.address, nv.screen = address, screen
	w := v.home.Load()
	if w == nil {
		w = a.main
	}
	w.add(nv)
	nv.redial("", false)
}

// desktops are the open desktop panes of a device, its first among them.
func (a *App) desktops(device string) []*viewer {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []*viewer
	for _, v := range a.viewers {
		if !v.kvm && v.device == device {
			out = append(out, v)
		}
	}
	return out
}

// takenScreens are the host displays (numbered from 1) the device's other
// desktop panes keep to or show, so that no two panes show one display.
// Notes: call on the main thread.
func (a *App) takenScreens(v *viewer) map[int]bool {
	taken := map[int]bool{}
	for _, o := range a.desktops(v.device) {
		if o == v {
			continue
		}
		o.mu.Lock()
		shows := len(o.displays.List) > 1
		current := o.displays.Current + 1
		o.mu.Unlock()
		switch {
		case o.screen > 0:
			taken[o.screen] = true
		case shows:
			taken[current] = true
		}
	}
	return taken
}

// keepScreen follows the host's display list in v: a pane keeps to its
// display, and one on a display another pane of the device shows moves to
// the first free one.
// Returns: the display (numbered from 1) to ask the host for, 0 for none.
// Notes: call on the main thread, after v.displays took the list.
func (v *viewer) keepScreen(d hostDisplays, taken map[int]bool) int {
	n := len(d.List)
	if n < 2 {
		return 0
	}
	if v.screen == 0 && taken[d.Current+1] {
		for i := 1; i <= n; i++ {
			if !taken[i] {
				v.screen = i
				break
			}
		}
	}
	if v.screen == 0 || v.screen > n || v.screen == d.Current+1 {
		return 0
	}
	return v.screen
}

// newViewer makes a device's connection, not yet dialed, and registers it:
// to its desktop, or with kvm to the computer wired to its NanoKVM USB; n
// from 2 makes a further desktop pane (openDisplay).
func (a *App) newViewer(device string, about localapi.About, want []string, kvm bool, n int) *viewer {
	a.mu.Lock()
	about = a.prefs.named(device, about)
	a.mu.Unlock()
	a.mu.Lock()
	own := kvm && a.status != nil && device == a.status.DeviceID
	a.mu.Unlock()
	title := deviceTitle(about, device)
	if own {
		title = L.PickThisComputer()
	}
	v := &viewer{app: a, device: device, kvm: kvm, own: own, title: title, want: want, n: n,
		counted: time.Now(), out: make(chan []byte, 256), moved: make(chan struct{}, 1), preset: 1, fpsCap: "30 fps", codec: "auto", size: "auto", custom: 50,
		arrangeDragIdx: -1}
	// The settings chosen for this connection last time; a custom quality
	// the host does not take is Balanced.
	if vp, ok := a.viewerPrefs(v.prefsKey()); ok {
		v.preset, v.full, v.swap, v.mute, v.folded = min(max(vp.Preset, 0), presetCustom), vp.Full, vp.Swap, vp.Mute, vp.Folded
		v.original, v.clip.off, v.software, v.lockAfter = vp.Original, vp.NoClipboard, vp.Software, vp.LockAfter
		if vp.MultiDisplay != nil && len(vp.MultiDisplay.Selected) >= 2 {
			cp := *vp.MultiDisplay
			cp.Selected = slices.Clone(vp.MultiDisplay.Selected)
			if len(vp.MultiDisplay.Offsets) > 0 {
				cp.Offsets = maps.Clone(vp.MultiDisplay.Offsets)
			}
			v.savedMulti = &cp
		}
		if slices.Contains(customLevels, vp.Custom) {
			v.custom = vp.Custom
		}
		if v.preset == presetCustom && !a.hostHas(device, featureCustomQuality) {
			v.preset = 1
		}
		if slices.Contains(fpsCaps, vp.FPS) {
			v.fpsCap = vp.FPS
		}
		if vp.Codec != "" {
			v.codec = vp.Codec
		}
		if slices.Contains(resolutions, vp.Size) {
			v.size = vp.Size
		}
	}
	a.mu.Lock()
	a.viewers[v.tabKey()] = v
	a.mu.Unlock()
	return v
}

// live reports whether the connection is under way or connected (not
// ended or failed).
func (v *viewer) live() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch v.phase.State {
	case "", "closed", "failed":
		return v.pumping
	}
	return true
}

// redial connects to the device anew: with a password typed in the tab,
// else the saved one (if any), else asking the device's user. A session
// still waiting is given up first, so the device has one at a time.
// Side effects: the tab follows the new session.
func (v *viewer) redial(password string, remember bool) {
	old := v.session()
	v.mu.Lock()
	v.phase = localapi.SessionInfo{State: "connecting", DeviceID: v.device}
	v.state, v.bm, v.start, v.password = "", nil, videoStart{}, ""
	v.streams, v.dragButtons, v.dragTarget = nil, 0, nil
	want, address, takeOver := v.want, v.address, v.takeOver
	v.inUse, v.takeOver = false, false
	v.mu.Unlock()
	go func() {
		if old != 0 {
			v.app.closeSession(old)
		}
		resp, err := v.app.requestWith(localapi.Request{Type: localapi.RequestConnect, Connect: &localapi.ConnectRequest{
			DeviceID: v.device, Password: password, Want: want, Remember: remember, Address: address, Nanokvm: v.kvm, TakeOver: takeOver,
		}})
		// The session is known before the tab looks: a tab that closed
		// while it was asked for closes it here, else its own close does
		// (regression: a tab closed before the engine answered could not
		// close its session, which connected later and got a tab of its
		// own).
		if err == nil {
			v.sid.Store(resp.ID)
			if v.home.Load() == nil {
				v.app.closeSession(resp.ID)
				return
			}
		}
		v.update(func() {
			if err != nil {
				var refused *localapi.RequestError
				msg := L.EngineDown()
				if errors.As(err, &refused) {
					msg = refused.Message
				}
				inUse := msg == localapi.KvmInUse
				if inUse {
					msg = L.NanokvmInUse(v.app.kvmUser())
				}
				v.mu.Lock()
				v.phase = localapi.SessionInfo{State: "failed", DeviceID: v.device}
				v.state, v.inUse = msg, inUse
				v.mu.Unlock()
				return
			}
			v.sid.Store(resp.ID)
		})
	}()
}

// dropSession notes a controller session this GUI closed: no tab opens for
// it until it has ended (syncViewers).
// Notes: the engine keeps a closing session connected while it says
// goodbye, and the status it pushes with the close lists it so
// (regression: closing a tab or a window opened a new tab for the same
// device at once, which said the session ended).
func (a *App) dropSession(id uint64) {
	if id == 0 {
		return
	}
	a.mu.Lock()
	if a.closed == nil {
		a.closed = map[uint64]bool{}
	}
	a.closed[id] = true
	a.mu.Unlock()
}

// closeSession ends a controller session no tab follows any more, noted
// first (dropSession).
// Notes: waits for the engine's answer; call it off the main thread.
func (a *App) closeSession(id uint64) {
	a.dropSession(id)
	_, _ = a.requestWith(localapi.Request{Type: localapi.RequestClose, ID: id})
}

// syncViewers follows the engine's sessions in the tabs: each connection
// takes its session's progress, starts its stream once connected, and a
// connection made elsewhere (another window, ctl) gets a tab of its own;
// one this GUI closed gets none (dropSession), nor an AI link's
// (syncAILinks).
// Notes: call on the main thread.
func (a *App) syncViewers() {
	a.mu.Lock()
	var sessions []localapi.SessionInfo
	if a.status != nil {
		sessions = a.status.Sessions
	}
	// A closed session is forgotten once it ended or left the list.
	for id := range a.closed {
		if !slices.ContainsFunc(sessions, func(s localapi.SessionInfo) bool {
			return s.ID == id && s.State != "closed" && s.State != "failed"
		}) {
			delete(a.closed, id)
		}
	}
	closed := maps.Clone(a.closed)
	a.mu.Unlock()
	// The AI links' sessions are theirs, a dialing link's too: no desktop
	// opens for them.
	owned, dialing := a.syncAILinks(sessions)
	for _, s := range sessions {
		kvm := s.Role == "controller" && s.Service == serviceNanokvm
		if !desktopController(s) && !kvm || closed[s.ID] || owned[s.ID] || dialing[s.DeviceID] && a.viewerFor(s.DeviceID) == nil {
			continue
		}
		// A session a pane follows stays with it: a device's further
		// desktop panes have sessions of their own (openDisplay).
		v := a.viewerOf(s.ID)
		if v == nil && kvm {
			v = a.kvmViewerFor(s.DeviceID)
		} else if v == nil {
			v = a.viewerFor(s.DeviceID)
		}
		if v == nil {
			if s.State != "connected" {
				continue
			}
			v = a.newViewer(s.DeviceID, s.Peer, s.Granted, kvm, 0)
			v.sid.Store(s.ID)
			a.main.add(v)
		}
		if v.session() != s.ID {
			// An older session of the device, or another made elsewhere
			// while this connection is not live: follow the live one.
			if v.live() || s.State != "connected" {
				continue
			}
			v.sid.Store(s.ID)
		}
		a.mu.Lock()
		peer := a.prefs.named(s.DeviceID, s.Peer)
		a.mu.Unlock()
		v.mu.Lock()
		v.phase = s
		if peer.Name != "" && !v.own {
			v.title = deviceTitle(peer, s.DeviceID)
		}
		start := s.State == "connected" && !v.pumping
		if start {
			v.pumping = true
			// The computer wired to a NanoKVM: its picture and input come
			// with use-nanokvm, and nothing of the clipboard.
			v.control = slices.Contains(s.Granted, localapi.PermControlInput) || v.kvm
			v.clip.may = !v.kvm && (slices.Contains(s.Granted, localapi.PermClipboard) || slices.Contains(s.Granted, localapi.PermFiles))
			v.state = ""
			if !slices.Contains(s.Granted, localapi.PermViewScreen) && !v.kvm {
				v.state = L.ViewerNoPicture()
			}
		}
		v.mu.Unlock()
		if start {
			if w := v.home.Load(); w != nil {
				w.retitle()
			}
			go v.pump()
		}
	}
}

// close ends the viewer's stream as its tab closes: the keyboard grab, the
// media connection and its place among the open viewers. The session goes on.
func (v *viewer) close() {
	v.serveAI(false)
	v.endGrab()
	v.home.Store(nil)
	v.app.mu.Lock()
	if v.app.viewers[v.tabKey()] == v {
		delete(v.app.viewers, v.tabKey())
	}
	v.app.mu.Unlock()
	v.mu.Lock()
	conn := v.conn
	v.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// update runs fn on the main thread for the window the tab is in now, and
// redraws it; nothing once the viewer closed.
func (v *viewer) update(fn func()) {
	if w := v.home.Load(); w != nil {
		w.win.Update(fn)
	}
}

// Packets waiting for the video and the sound goroutines: a few frames,
// and about half a second of sound.
const (
	videoWaiting = 4
	soundWaiting = 50
)

// packetPool reuses packet buffers between the reader and the goroutines
// it hands packets to, so nothing allocates per frame.
type packetPool chan []byte

// get returns a spare buffer, or nil (ReadPacket makes one).
func (p packetPool) get() []byte {
	select {
	case b := <-p:
		return b
	default:
		return nil
	}
}

// put gives a buffer back; spares beyond the pool's room are left to the
// collector.
func (p packetPool) put(b []byte) {
	select {
	case p <- b:
	default:
	}
}

// pump reads the session's media until the stream or the window ends. As
// RustDesk's client does, reading never waits on decoding: frames go to the
// video goroutine and sound to the sound goroutine, each with its own
// queue, so a slow picture never holds up sound, input or the host's
// reports.
// Side effects: asks the host for a key frame first, so a (re)opened viewer
// starts with a complete picture, and again when the video queue was full
// and frames were left out.
func (v *viewer) pump() {
	defer func() {
		v.mu.Lock()
		v.pumping = false
		v.mu.Unlock()
	}()
	lib, err := coreLib()
	if err != nil {
		v.setState(L.ViewerNoDecoder())
		return
	}
	conn, err := localapi.NewClient(v.app.socket).Media(v.app.ctx, v.session())
	if err != nil {
		v.setState(L.ViewerEnded())
		return
	}
	v.mu.Lock()
	v.conn = conn
	v.pictureAt, v.heardAt, v.screenAt, v.screenLost = time.Now(), time.Now(), time.Now(), false
	// The decode rate is measured again for the new connection.
	v.fpsLimit = 0
	v.mu.Unlock()
	v.gate.restart()
	defer conn.Close()
	keyRequest := append([]byte{packetControl}, `{"type":"key-frame"}`...)
	_ = localapi.WritePacket(conn, keyRequest)
	// The host follows what the bar shows, also for a new session.
	for _, p := range v.choicePackets() {
		_ = localapi.WritePacket(conn, p)
	}
	// The writer stops with the pump; v.out stays open, so a late input
	// event never sends on a closed channel.
	done := make(chan struct{})
	defer close(done)
	go v.writer(conn, done)
	go v.watchdog(done, keyRequest)
	pool := make(packetPool, videoWaiting*(maxWatchDisplays+1)+soundWaiting+8)
	video := make(chan []byte, videoWaiting)
	sound := make(chan []byte, soundWaiting)
	multiStreams := map[int]*displayStream{}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); v.decodeVideo(lib, video, pool, keyRequest) }()
	go func() { defer wg.Done(); v.playSound(lib, sound, pool) }()
	defer wg.Wait()
	defer func() {
		for _, ds := range multiStreams {
			close(ds.ch)
		}
	}()
	defer close(sound)
	defer close(video)
	ensureStream := func(idx int) *displayStream {
		if ds, ok := multiStreams[idx]; ok {
			return ds
		}
		ds := &displayStream{index: idx, ch: make(chan []byte, videoWaiting), shown: -1, ready: -1}
		multiStreams[idx] = ds
		v.mu.Lock()
		if v.streams == nil {
			v.streams = map[int]*displayStream{}
		}
		v.streams[idx] = ds
		v.mu.Unlock()
		wg.Add(1)
		go func() { defer wg.Done(); v.decodeStream(lib, ds, pool) }()
		return ds
	}
	for {
		p, err := localapi.ReadPacket(conn, pool.get())
		if err != nil {
			v.setState(L.ViewerEnded())
			return
		}
		if len(p) == 0 {
			pool.put(p)
			continue
		}
		if p[0] == packetFrame || p[0] == packetStreamFrame || p[0] == packetStats {
			v.mu.Lock()
			v.heardAt = time.Now()
			v.mu.Unlock()
		}
		switch p[0] {
		case packetVideoStart:
			var hdr struct {
				Stream *int `json:"stream"`
			}
			if json.Unmarshal(p[1:], &hdr) == nil && hdr.Stream != nil {
				ds := ensureStream(*hdr.Stream)
				sent, ask := ds.gate.start(p, ds.ch, pool, time.Now())
				if !sent {
					pool.put(p)
				}
				if ask {
					v.askKeyStream(*hdr.Stream)
				}
				continue
			}
			// A new stream always reaches the decoder, in order (which
			// starts it at its key frame; only a key frame clears the
			// gate); the same one again is left out.
			sent, ask := v.gate.start(p, video, pool, time.Now())
			if !sent {
				pool.put(p)
			}
			if ask {
				v.askKey(keyRequest)
			}
			continue
		case packetFrame:
			sent, ask := v.gate.pass(p, video, pool, time.Now())
			if !sent {
				pool.put(p)
			}
			if ask {
				v.askKey(keyRequest)
			}
			continue
		case packetStreamFrame:
			if len(p) < 11 {
				pool.put(p)
				continue
			}
			idx := int(p[1])
			ds := ensureStream(idx)
			sent, ask := ds.gate.pass(p, ds.ch, pool, time.Now())
			if !sent {
				pool.put(p)
			}
			if ask {
				v.askKeyStream(idx)
			}
			continue
		case packetAudio:
			select {
			case sound <- p:
			default:
				pool.put(p) // the sound goroutine is behind: left out
			}
			continue
		case packetDisplays:
			var d hostDisplays
			if json.Unmarshal(p[1:], &d) == nil {
				v.update(func() {
					v.mu.Lock()
					v.displays = d
					v.mu.Unlock()
					if v.app == nil || v.kvm {
						return
					}
					if v.applyDisplaysTopology(d) {
						return
					}
					// The host opens a new session (and a resumed one) on
					// its primary display.
					if s := v.keepScreen(d, v.app.takenScreens(v)); s > 0 {
						v.sendControl(map[string]any{"type": "display", "index": s - 1})
					}
				})
			}
		case packetCodecs:
			var o struct {
				Codecs []string `json:"codecs"`
			}
			if json.Unmarshal(p[1:], &o) == nil {
				v.update(func() {
					v.mu.Lock()
					v.offer = o.Codecs
					v.mu.Unlock()
				})
			}
		case packetActions:
			var a hostActions
			if json.Unmarshal(p[1:], &a) == nil {
				v.update(func() {
					v.mu.Lock()
					v.actions = &a
					v.mu.Unlock()
				})
			}
		case packetCursor:
			var ptr hostPointer
			if json.Unmarshal(p[1:], &ptr) == nil {
				v.update(func() {
					v.mu.Lock()
					v.pointer = ptr
					v.mu.Unlock()
				})
			}
		case packetClipboard:
			v.clipPacketIn(p[1:])
		case packetStats:
			var s hostStats
			if json.Unmarshal(p[1:], &s) == nil {
				v.mu.Lock()
				v.host = s
				v.mu.Unlock()
			}
		case packetInput:
			// The engine refuses presses while the session is behind; the
			// toolbar says so, and the keyboard grab steps aside after a
			// moment (inputStalled), checked again by the watchdog.
			var in struct {
				Paused bool `json:"paused"`
			}
			if json.Unmarshal(p[1:], &in) == nil {
				v.update(func() {
					v.mu.Lock()
					if in.Paused && !v.paused {
						v.pausedAt = time.Now()
					}
					v.paused = in.Paused
					v.mu.Unlock()
				})
			}
		}
		pool.put(p)
	}
}

// videoGate passes frames to the video goroutine's queue. Once a frame was
// left out (the queue was full) or the decoder failed on one, the frames
// after it refer to a picture the decoder does not have: they are left out
// too, until a key frame, which alone opens the gate again; the host is
// asked for one at once and again every keyAgain until it comes
// (regression: it was asked once, and a key frame lost too stopped the
// picture for good). A key frame is never left out: the frames waiting
// before it give way (regression: a decoder 4 frames behind dropped key
// frames too, and the host, asked again and again, reopened its video). A
// stream description the same as the last one passed (a key frame was
// asked for) is not queued again; another always is, in order, without
// waiting on a full queue (regression: the reader waited on the decoder).
// Notes: the pump, the decoder and the watchdog share it, under mu; only
// the pump queues.
type videoGate struct {
	mu    sync.Mutex
	lost  bool
	asked time.Time
	// last is the stream description passed last (its packet's bytes).
	last []byte
}

// Picture health (viewer.watchdog): how often the viewer asks the host for
// a key frame at most, how long without a picture while the host sends
// frames counts as a lost picture, after how long without a picture the
// viewer offers to wake the host's screen, and after how long without a
// picture of the host's screen it offers Reconnect.
const (
	keyAgain       = time.Second
	noPicture      = 2 * time.Second
	wakeAfter      = 3 * time.Second
	stalledFeed    = 3 * time.Second
	reconnectAfter = 10 * time.Second
)

// pass queues frame p unless it must be left out; a key frame on a full
// queue takes the place of the frames waiting there (whose buffers go back
// to pool).
// Returns: whether it was queued (the caller keeps it otherwise), and
// whether to ask the host for a key frame now.
func (g *videoGate) pass(p []byte, video chan []byte, pool packetPool, now time.Time) (sent, ask bool) {
	flagAt := 1
	if len(p) > 0 && p[0] == packetStreamFrame {
		flagAt = 2
	}
	key := len(p) > flagAt && p[flagAt]&keyFrame != 0
	g.mu.Lock()
	if g.lost && !key {
		g.mu.Unlock()
		return false, false
	}
	select {
	case video <- p:
		g.lost = false
		g.mu.Unlock()
		return true, false
	default:
	}
	if !key {
		g.lost = true
		ask = g.ask(now)
		g.mu.Unlock()
		return false, ask
	}
	g.mu.Unlock()
	flush(p, video, pool)
	g.mu.Lock()
	g.lost = false
	g.mu.Unlock()
	return true, false
}

// start queues stream description p unless it is the one passed last. On
// a full queue the frames waiting there give way to it (the new stream
// starts at a key frame); if any did, the gate waits for a key frame.
// Returns: whether it was queued (the caller keeps it otherwise), and
// whether to ask the host for a key frame now.
func (g *videoGate) start(p []byte, video chan []byte, pool packetPool, now time.Time) (sent, ask bool) {
	g.mu.Lock()
	same := bytes.Equal(p, g.last)
	if !same {
		g.last = append(g.last[:0], p...)
	}
	g.mu.Unlock()
	if same {
		return false, false
	}
	select {
	case video <- p:
		return true, false
	default:
	}
	if flush(p, video, pool) == 0 {
		return true, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lost = true
	return true, g.ask(now)
}

// restart forgets the stream description passed last, for a new media
// connection, whose decoder starts afresh.
func (g *videoGate) restart() {
	g.mu.Lock()
	g.last = g.last[:0]
	g.mu.Unlock()
}

// flush queues p after the packets waiting in video: the frames give way
// (their buffers go back to pool), stream descriptions stay, in order.
// Returns: how many frames gave way.
// Notes: the pump alone sends on video, so the room the frames left is
// there; waits only while descriptions fill the queue, which the decoder
// takes at once.
func flush(p []byte, video chan []byte, pool packetPool) (dropped int) {
	var starts [][]byte
	for drained := false; !drained; {
		select {
		case q := <-video:
			if q[0] == packetVideoStart {
				starts = append(starts, q)
			} else {
				pool.put(q)
				dropped++
			}
		default:
			drained = true
		}
	}
	for _, q := range starts {
		video <- q
	}
	video <- p
	return dropped
}

// broke closes the gate after the decoder failed on a frame.
// Returns: whether to ask the host for a key frame now.
func (g *videoGate) broke(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lost = true
	return g.ask(now)
}

// again is the watchdog's check: whether to ask for a key frame now, while
// the gate waits for one or the picture needs one (viewerNeedsKey).
func (g *videoGate) again(need bool, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return (g.lost || need) && g.ask(now)
}

// ask reports whether the host may be asked again now, and if so counts
// the request (the caller holds g.mu).
func (g *videoGate) ask(now time.Time) bool {
	if now.Sub(g.asked) < keyAgain {
		return false
	}
	g.asked = now
	return true
}

// viewerNeedsKey reports whether the picture needs a key frame although
// the gate is open: no picture came for noPicture while the host says it
// sent frames (a key frame lost on the way, a decoder that gave up), or
// the viewer has had no picture at all yet, whatever the host says (a host
// that sends nothing must be asked too: regression, a viewer waited for
// good on a host whose encoder gave no output). After a picture, a still
// screen sends none, and a 0.4.0 host does not say.
func viewerNeedsKey(sincePicture time.Duration, hostFrames int, pictured bool) bool {
	return sincePicture >= noPicture && (hostFrames > 0 || !pictured)
}

// viewerAsleep reports whether to offer waking the host's screen: when the
// host says its display is off or asleep, or — a host that does not say
// (0.5.2 and older) — once there has been no picture for wakeAfter
// (regression: the offer showed while the host's display was on and only
// its video was stuck).
func viewerAsleep(sincePicture time.Duration, hostVideo, placeholder string) bool {
	if hostVideo != "" {
		return hostVideo == "dark" || placeholder == "asleep"
	}
	return sincePicture >= wakeAfter
}

// askKey asks the host for a key frame; a full queue leaves the request
// to the watchdog's next look.
func (v *viewer) askKey(keyRequest []byte) {
	select {
	case v.out <- keyRequest:
	default:
	}
}

// watchdog looks at the stream each second until done closes: it asks for
// a key frame again while the gate waits for one or the picture needs one,
// and has the window show "Recovering the picture…" and offer to wake the
// host's screen when that changes.
func (v *viewer) watchdog(done <-chan struct{}, keyRequest []byte) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case now := <-t.C:
			v.mu.Lock()
			since := now.Sub(v.pictureAt)
			multi := len(v.watched) >= 2
			pictured := v.bm != nil || v.hasAnyStreamBitmapLocked()
			streams := make([]*displayStream, 0, len(v.streams))
			for _, ds := range v.streams {
				streams = append(streams, ds)
			}
			need := viewerNeedsKey(since, v.host.Frames, pictured)
			recovering := need && pictured
			asleep := v.control && viewerAsleep(since, v.host.Video, v.start.Placeholder)
			if pictured && v.start.Placeholder == "" {
				v.screenAt = now
			}
			screenLost := now.Sub(v.screenAt) >= reconnectAfter
			// The keyboard grab follows the stall rule (inputStalled).
			stalled := v.inputStalled(now)
			changed := recovering != v.recovering || asleep != v.asleep || stalled != v.stalled || screenLost != v.screenLost
			v.recovering, v.asleep, v.stalled, v.screenLost = recovering, asleep, stalled, screenLost
			why := ""
			switch {
			case v.decodeFailed:
				why = "decode-error"
			case !pictured:
				why = "waiting"
			case recovering:
				why = "stale"
			}
			logIt := why != "" && since >= noPicture && !v.noPictureLogged
			v.noPictureLogged = why != "" && (v.noPictureLogged || logIt)
			host := v.host
			v.mu.Unlock()
			if multi {
				for _, ds := range streams {
					if ds.gate.again(false, now) {
						v.askKeyStream(ds.index)
					}
				}
			}
			if v.gate.again(need, now) {
				v.askKey(keyRequest)
			}
			// The host recovers a picture its viewer says it does not show
			// (the controller passes this on to hosts that announced
			// `recovery`).
			if logIt {
				log.Printf("viewer: no picture for %v (%s); the host sent %d frames, its video: %q", since.Round(time.Second), why, host.Frames, host.Video)
			}
			if why != "" && since >= noPicture {
				v.sendControl(map[string]any{"type": "no-picture", "for_ms": since.Milliseconds(), "why": why})
			}
			if changed {
				v.update(func() {})
			}
		}
	}
}

// decodeVideo opens a decoder for each stream the host describes and shows
// its frames, until video closes. A frame the decoder fails on closes the
// gate and asks for a key frame (at most each keyAgain); the decoder takes
// nothing but a key frame next.
// Notes: runs on one locked OS thread, which the decoder is tied to.
func (v *viewer) decodeVideo(lib *core.Lib, video <-chan []byte, pool packetPool, keyRequest []byte) {
	if runtime.GOOS == "android" {
		v.decodeVideoAndroid(lib, video, pool, keyRequest)
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var dec *core.Decoder
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	// fresh: the decoder has not had a key frame yet.
	fresh := false
	v.rate = decodeRate{}
	for p := range video {
		switch p[0] {
		case packetVideoStart:
			var s videoStart
			if json.Unmarshal(p[1:], &s) != nil || s.Width <= 0 || s.Height <= 0 || s.Width > 16384 || s.Height > 16384 {
				break
			}
			// The same stream described again (a key frame was asked
			// for): a new group of pictures, which the decoder takes as
			// it is, without a blank picture between.
			v.mu.Lock()
			same := dec != nil && v.start == s
			v.mu.Unlock()
			if same {
				break
			}
			if dec != nil {
				dec.Close()
				dec = nil
			}
			d, err := lib.OpenDecoder(p[1:])
			if err != nil {
				v.setState(L.ViewerUnsupported(codecLabel(s.Codec)))
				// The host's next description, the same, tries again.
				v.gate.restart()
				break
			}
			dec, fresh = d, true
			v.begin(s)
		case packetFrame:
			// A new decoder starts at a key frame: the frames encoded before
			// the host's (they may still come after its stream description)
			// refer to pictures it never had.
			if len(p) < 10 || dec == nil || fresh && p[1]&keyFrame == 0 {
				break
			}
			first := fresh
			fresh = false
			// With more waiting, the picture is decoded but not converted:
			// only the newest is shown.
			if v.show(dec, p[10:], len(video) > 0) != nil {
				fresh = true
				v.mu.Lock()
				v.decodeFailed = true
				v.mu.Unlock()
				if v.gate.broke(time.Now()) {
					v.askKey(keyRequest)
				}
			}
			// The decoder knows how it decodes once it has a key frame.
			if first {
				name, hw, _ := dec.Info()
				v.update(func() {
					v.mu.Lock()
					v.decoder = codecImpl{name, hw}
					v.mu.Unlock()
				})
			}
		}
		pool.put(p)
	}
}

// playSound plays the host's sound packets while the viewer has sound on,
// until sound closes.
func (v *viewer) playSound(lib *core.Lib, sound <-chan []byte, pool packetPool) {
	if runtime.GOOS == "android" {
		v.playSoundAndroid(sound, pool)
		return
	}
	var snd *viewerSound
	defer func() {
		if snd != nil {
			snd.close()
		}
	}()
	for p := range sound {
		v.mu.Lock()
		mute := v.mute
		v.mu.Unlock()
		switch {
		case mute && snd != nil:
			snd.close()
			snd = nil
		case !mute && snd == nil:
			snd, _ = openSound(lib)
		}
		if snd != nil && len(p) > 1 {
			snd.packet(p[1:])
		}
		pool.put(p)
	}
}

// begin prepares the pictures for a new stream, at once on the video
// goroutine, so the stream's first frame (its key frame) finds them; the
// bitmap keeps the old picture until the first new one is shown.
func (v *viewer) begin(s videoStart) {
	r := image.Rect(0, 0, s.Width, s.Height)
	imgs := [3]*image.RGBA{image.NewRGBA(r), image.NewRGBA(r), image.NewRGBA(r)}
	v.mu.Lock()
	v.start, v.imgs, v.nv12Mode, v.shown, v.ready, v.decoder = s, imgs, false, -1, -1, codecImpl{}
	v.streamBegan, v.firstFrameMS = time.Now(), 0
	v.mu.Unlock()
	v.whole = nil
	v.setState("")
}

// show decodes one frame into the picture neither shown nor waiting, which
// becomes the waiting one, and has the main thread show the newest one
// waiting: decoding never waits for drawing, and a picture not drawn yet
// gives way to a newer one. Frames the decoder holds show nothing, and a
// frame with more waiting behind it (behind) is decoded but not converted.
// The core converts straight into the picture: while the fitted picture
// shows at half its size or less (fit), at half size, and further
// box-filtered into the waiting one from the goroutine's half-size picture
// while it shows at a quarter or less, here rather than on the main thread
// (MyGo filters a bitmap drawn that small after every update). A tab not
// built lately and not shown is not redrawn; its next build shows the
// newest picture (present).
// Returns: the decoder's error (a picture of another size is one too).
// Side effects: counts the frame for the toolbar's numbers and the decode
// rate, and asks the host for another frame rate when decoding falls
// behind or keeps up again (decodeRate).
// Notes: the bitmap takes a picture without a copy, so the one shown is
// never decoded into. Runs on the video goroutine.
func (v *viewer) show(dec *core.Decoder, data []byte, behind bool) error {
	f := max(int(v.fit.Load()), 1)
	v.mu.Lock()
	free := 0
	for free == v.shown || free == v.ready {
		free++
	}
	pic := v.imgs[free]
	sw, sh := v.start.Width, v.start.Height
	if pic != nil {
		// The waiting picture is the size it shows at; another size is
		// made once, as the size changes.
		if pw, ph := shrunk(sw, f), shrunk(sh, f); pic.Rect.Dx() != pw || pic.Rect.Dy() != ph {
			pic = image.NewRGBA(image.Rect(0, 0, pw, ph))
			v.imgs[free] = pic
		}
	}
	v.bytes += len(data)
	fpsCap := v.fpsCap
	v.mu.Unlock()
	if pic == nil {
		return nil
	}
	into, want := pic, core.Full
	switch {
	case behind:
		want = core.Skip
	case f > 2:
		hw, hh := shrunk(sw, 2), shrunk(sh, 2)
		if v.whole == nil || v.whole.Rect.Dx() != hw || v.whole.Rect.Dy() != hh {
			v.whole = image.NewRGBA(image.Rect(0, 0, hw, hh))
		}
		into, want = v.whole, core.Half
	case f == 2:
		want = core.Half
	}
	began := time.Now()
	w, h, ok, err := dec.Decode(data, into.Pix, want)
	switch {
	case err != nil:
		return err
	case !ok:
		return nil
	case w != sw || h != sh:
		return fmt.Errorf("a %d×%d picture in a %d×%d stream", w, h, sw, sh)
	}
	if want == core.Half && f > 2 {
		v.sums = shrinkInto(pic, into, f/2, v.sums)
	}
	decoded := time.Now()
	limit, changed := v.rate.add(decoded.Sub(began), decoded, capOf(fpsCap))
	v.mu.Lock()
	v.frames++
	v.pictureAt = decoded
	v.decodeFailed = false
	v.decoding += decoded.Sub(began)
	if !behind {
		v.ready, v.readyAt = free, decoded
	}
	if el := decoded.Sub(v.counted); el >= time.Second {
		v.fps = float64(v.frames) / el.Seconds()
		v.kbps = float64(v.bytes) * 8 / 1000 / el.Seconds()
		v.decodeMS = v.decoding.Seconds() * 1000 / float64(max(v.frames, 1))
		v.drawMS = v.drawing.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.frames, v.drawn, v.bytes, v.counted = 0, 0, 0, decoded
		v.decoding, v.drawing = 0, 0
	}
	if changed {
		v.fpsLimit = limit
	}
	v.mu.Unlock()
	if changed {
		v.sendQuality()
	}
	if !behind && v.seen(decoded) {
		v.update(v.present)
	}
	return nil
}

// decodeRate measures how many frames a second this computer decodes, as
// RustDesk's fps_control does: when decoding cannot keep the viewer's
// frame-rate cap, the host is asked for about 90 % of the rate it keeps
// (never below fpsFloor), and for the cap again once it keeps up.
// Notes: the video goroutine's own.
type decodeRate struct {
	frames int
	busy   time.Duration
	since  time.Time
	// limit is the frame rate asked for now, 0 for the cap.
	limit int
}

// The decode rate's rules: the lowest frame rate asked for, how many
// frames a measure needs (a still screen sends few, which say nothing),
// and how long a measure waits for them.
const (
	fpsFloor     = 5
	rateFrames   = 10
	rateLongest  = 5 * time.Second
	rateHeadroom = 0.9
)

// add counts a frame decoded in took (with its conversion), now; once a
// second (rateFrames at least) it compares the rate decoding keeps with
// the cap.
// Returns: the frame rate to ask the host for (0: the cap), and whether it
// changed. Small changes (under a tenth, or 2 fps) wait, so that the host
// is not asked every second.
func (r *decodeRate) add(took time.Duration, now time.Time, capFPS int) (int, bool) {
	r.frames++
	r.busy += took
	el := now.Sub(r.since)
	if el < time.Second || r.frames < rateFrames && el < rateLongest {
		return r.limit, false
	}
	frames, busy := r.frames, r.busy
	r.frames, r.busy, r.since = 0, 0, now
	if frames < rateFrames || busy <= 0 {
		return r.limit, false
	}
	keeps := float64(frames) / busy.Seconds() * rateHeadroom
	want := 0
	if keeps < float64(capFPS) {
		want = max(fpsFloor, int(keeps))
	}
	step := want - r.limit
	if want == r.limit || want != 0 && r.limit != 0 && max(step, -step) < max(2, r.limit/10) {
		return r.limit, false
	}
	r.limit = want
	return want, true
}

// builtLately is how long after its last build a tab still counts as on
// screen: a tab not built for longer and not shown is not redrawn for its
// pictures (show).
const builtLately = 250 * time.Millisecond

// seen reports whether the tab's window should redraw for a new picture:
// its view was built within builtLately of now, or its pane is shown (a
// still picture rebuilds nothing for a while).
func (v *viewer) seen(now time.Time) bool {
	if runtime.GOOS == "android" {
		return true
	}
	if now.UnixNano()-v.builtAt.Load() <= int64(builtLately) {
		return true
	}
	w := v.home.Load()
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cur != nil && slices.Contains(w.cur.shownTabs(), tab(v))
}

// present has the bitmap show the newest picture waiting, if any.
// Notes: on the main thread, as each build does too.
func (v *viewer) present() {
	v.mu.Lock()
	var multi []*displayStream
	for _, ds := range v.streams {
		multi = append(multi, ds)
	}
	if v.ready >= 0 {
		if v.nv12Mode {
			buf := v.nv12s[v.ready]
			sz := v.nv12Sizes[v.ready]
			w, h := sz[0], sz[1]
			if w > 0 && h > 0 && len(buf) >= w*h*3/2 {
				if v.bm == nil {
					v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
				}
				v.bm.UpdateYUV(&ui.YUVImage{
					Format:  ui.NV12,
					Width:   w,
					Height:  h,
					Planes:  [3][]byte{buf[:w*h], buf[w*h : w*h*3/2]},
					Strides: [3]int{w, w},
					Matrix:  ui.BT601,
				})
				v.drawing += time.Since(v.readyAt)
				v.drawn++
				v.shown, v.ready = v.ready, -1
			}
		} else if v.imgs[v.ready] != nil {
			img := v.imgs[v.ready]
			if v.bm == nil {
				v.bm = ui.NewBitmap(img)
			} else {
				v.bm.Update(img)
			}
			v.drawing += time.Since(v.readyAt)
			v.drawn++
			v.shown, v.ready = v.ready, -1
		}
	}
	v.mu.Unlock()
	for _, ds := range multi {
		ds.present()
	}
}

// setFit sets how many times smaller the picture shows (fit). A picture
// that shows larger than the last one was made asks the host for a key
// frame, which brings its pixels back at once, on a still screen too.
func (v *viewer) setFit(f int) {
	if old := v.fit.Swap(int32(f)); int32(f) < old && old > 1 {
		v.sendControl(map[string]any{"type": "key-frame"})
	}
}

// shrunk is a side of n pixels box-filtered f times smaller (shrinkInto).
func shrunk(n, f int) int { return (n + f - 1) / f }

// shrinkFor is how many times smaller than its pixels to make a picture of
// pw×ph shown fitted in box (DIPs) at scale pixels per DIP: the largest
// power of two, up to 16, it shows that many times smaller or more; 1 when
// it shows larger than half its size.
func shrinkFor(box ui.Rect, scale float32, pw, ph int) int {
	_, _, w, h := pictureBox(box, pw, ph)
	if w <= 0 || h <= 0 || scale <= 0 {
		return 1
	}
	shrink := min(float32(pw)/(w*scale), float32(ph)/(h*scale))
	f := 1
	for f < 16 && shrink >= float32(2*f) {
		f *= 2
	}
	return f
}

// shrinkInto box-filters src f times smaller into dst (shrunk's size):
// each pixel the rounded average of the f×f it covers, fewer at the right
// and bottom edges. sums is a row buffer, returned for the next call.
func shrinkInto(dst, src *image.RGBA, f int, sums []uint32) []uint32 {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := dst.Rect.Dx(), dst.Rect.Dy()
	if cap(sums) < 4*dw {
		sums = make([]uint32, 4*dw)
	}
	sums = sums[:4*dw]
	for y := range dh {
		clear(sums)
		y0, y1 := y*f, min(y*f+f, sh)
		for sy := y0; sy < y1; sy++ {
			row := src.Pix[sy*src.Stride : sy*src.Stride+4*sw]
			for x := range dw {
				var r, g, b, a uint32
				px := row[4*x*f : 4*min(x*f+f, sw)]
				for i := 0; i+3 < len(px); i += 4 {
					r += uint32(px[i])
					g += uint32(px[i+1])
					b += uint32(px[i+2])
					a += uint32(px[i+3])
				}
				s := sums[4*x : 4*x+4 : 4*x+4]
				s[0] += r
				s[1] += g
				s[2] += b
				s[3] += a
			}
		}
		out := dst.Pix[y*dst.Stride : y*dst.Stride+4*dw]
		for x := range dw {
			n := uint32((y1 - y0) * (min(x*f+f, sw) - x*f))
			for c := range 4 {
				out[4*x+c] = uint8((sums[4*x+c] + n/2) / n)
			}
		}
	}
	return sums
}

func (v *viewer) setState(s string) {
	v.update(func() {
		v.mu.Lock()
		v.state = s
		v.mu.Unlock()
	})
}

// view is the viewer window: the picture (fitted, or at its original size)
// with the toolbar over its top edge unless the pane's header holds it
// (headBar), and beside it the clipboard panel when the session may use it.
func (v *viewer) view(c *ui.Context) {
	v.builtAt.Store(time.Now().UnixNano())
	v.present() // a picture that came while the tab was not redrawn (show)
	inHead := v.barShown
	v.barShown = false // the header says so again in the next frame
	if !v.picturing() {
		// No picture, no keys: the grab ends with the connection.
		v.mu.Lock()
		phase := v.phase
		v.mu.Unlock()
		v.syncGrab(false)
		v.connectPanel(c, phase)
		return
	}
	b, actions, control := v.barState()
	v.mu.Lock()
	bm, state, start, original := v.bm, v.state, v.start, v.original
	withClip, ptr := v.clip.may && v.clip.shown, v.pointer
	multiActive, arrangeOpen := len(v.watched) >= 2, v.arrangeOpen
	v.mu.Unlock()
	if !b.showPtr {
		ptr.Visible = false
	}
	ui.Row(c).Fill().Background(ui.Hex("#000000")).AlignItems(ui.Stretch).Children(func() {
		// The toolbar floats over the picture, the panels beside it.
		stage := ui.Row(c.Key("stage")).Grow(1).MinWidth(0).AlignItems(ui.Stretch)
		stageW := stage.LayoutBounds().W
		stage.Children(func() {
			switch {
			case multiActive:
				v.multiPicture(c, state, ptr, original)
			case original && state == "" && bm != nil:
				v.originalPicture(c, bm, start, ptr)
			default:
				v.picture(c, bm, state, start, ptr)
			}
			if !inHead {
				v.toolbar(c, b, actions, control, stageW)
			}
			if arrangeOpen {
				v.arrangeOverlay(c)
			}
		})
		if withClip {
			v.clipPanel(c)
		}
	})
}

// picturing reports whether the session is under way or connected, as the
// picture and its toolbar show rather than the connect panel.
func (v *viewer) picturing() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.pumping || v.phase.State == "connected"
}

// barState is what the toolbar shows now, the host's session actions and
// whether this session controls the host's input.
func (v *viewer) barState() (bar, *hostActions, bool) {
	v.mu.Lock()
	control := v.control
	b := bar{start: v.start, fps: v.fps, kbps: v.kbps, decodeMS: v.decodeMS, drawMS: v.drawMS, host: v.host,
		preset: v.preset, fpsCap: v.fpsCap, full: v.full, displays: v.displays, offer: v.offer, codec: v.codec, size: v.size, decoder: v.decoder,
		paused: v.paused && control, pq: v.phase.PQ, connected: v.phase.State == "connected", local: v.own}
	actions := v.actions
	v.mu.Unlock()
	b.showPtr = v.app == nil || v.app.showPointer()
	if v.app != nil {
		b.path = v.app.pathTo(v.device)
		b.route = v.app.routeOf(v.device)
	}
	return b, actions, control
}

// barInHead decides whether the toolbar goes into the pane's header, in
// the middle of its empty part (doc/en-us/gui.md, "The viewer"): it stays
// there while the empty room left on each side of it keeps barDragRoom, to
// move the window by; it goes there once the empty part has room for it as
// it last was there (else as it floats) and barDragRoom on each side. Only
// while the picture shows.
// Inputs: the width of the empty part in the last frame — the whole of it,
// or while the toolbar was there the room on its left.
// Notes: call on the main thread, as the header builds (inHead, headW).
func (v *viewer) barInHead(empty float32) bool {
	switch {
	case !v.picturing():
		v.inHead = false
	case v.inHead:
		v.inHead = empty >= barDragRoom
	default:
		want := v.headW
		if want == 0 {
			want = v.barW
		}
		v.inHead = want > 0 && empty >= want+2*barDragRoom+barHeadSlack
	}
	return v.inHead
}

// headBar is the toolbar in the pane's header: its menus, toggles and the
// path, without the grip and the fold, which only the floating toolbar has
// (it moves along the picture, and folds over it).
// Notes: call on the main thread, as the header builds.
func (v *viewer) headBar(c *ui.Context) {
	b, actions, control := v.barState()
	bar := ui.Row(c.Key("head-bar")).Shrink(0).AlignItems(ui.Center).Gap(2)
	bar.Children(func() {
		ui.Toolbar(c, func() { v.barControls(c, b, actions, control) }).Label(L.ViewerToolbar()).Shrink(0).Padding(0)
		pathChip(c, b)
	})
	v.headW = bar.LayoutBounds().W
	v.barShown = true
}

// connectPanel is the tab before and after the picture: connecting,
// waiting for the device's user (or its password), why it ended, and
// Reconnect.
func (v *viewer) connectPanel(c *ui.Context, phase localapi.SessionInfo) {
	t := c.Theme()
	v.mu.Lock()
	pw, remember, note := v.password, v.remember, v.state
	v.mu.Unlock()
	var behind helperGap
	if v.app != nil {
		behind = v.app.outdatedHelper()
	}
	edit := func(e ui.Element) {
		if e.Changed() {
			v.mu.Lock()
			v.password, v.remember = pw, remember
			v.mu.Unlock()
		}
	}
	if v.own {
		v.ownPanel(c, phase)
		return
	}
	ui.Column(c).Fill().Background(t.Background).AlignItems(ui.Center).Justify(ui.Center).Padding(0, paneMargin*2).Children(func() {
		homeCard(c, "connect-panel-"+v.tabKey()).FillWidth().MaxWidth(connectPanelW).Children(func() {
			ui.Row(c).Gap(gap).AlignItems(ui.Center).Children(func() {
				deviceAvatar(c, phase.Peer)
				ui.Text(c, v.title).FontSize(sizeHeading).Bold()
			})
			waiting, ended := false, false
			switch phase.State {
			case "", "connecting", "reconnecting":
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					busyMark(c, sessionState(phase, behind), busySize)
					ui.Text(c, sessionState(phase, behind)).TextColor(t.TextMuted)
				})
			case "confirming":
				waiting = true
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					busyMark(c, L.SessionConfirmingThere(), busySize)
					ui.Text(c, L.SessionConfirmingThere()).TextColor(t.TextMuted)
				})
			default:
				ended = true
				text := note
				if text == "" {
					text = sessionState(phase, behind)
				}
				ui.Text(c, text).TextColor(textTone(t, t.Danger))
			}
			if !waiting && !ended {
				return
			}
			label := L.ViewerPasswordHint()
			if ended {
				label = L.ViewerPasswordAgain()
			}
			ui.Text(c, label).FontSize(sizeSmall).TextColor(t.TextMuted)
			submit := false
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				in := ui.TextInput(c.Key("tab-pw"), &pw).Password().Grow(1)
				edit(in)
				if in.Submitted() && pw != "" {
					submit = true
				}
				label := L.ActionConnect()
				if ended && pw == "" {
					label = L.ViewerReconnect()
				}
				if ui.PrimaryButton(c.Key("tab-go"), label).Disabled(waiting && pw == "").Clicked() {
					submit = true
				}
			})
			labelled(c, func() {
				edit(ui.Switch(c.Key("tab-remember"), &remember).Label(L.ConnectRemember()))
			}, L.ConnectRemember())
			if submit {
				v.redial(pw, remember)
			}
		})
	})
}

// picture is the host's screen scaled to fit, with the host's pointer
// marked on it, or why it does not show.
func (v *viewer) picture(c *ui.Context, bm *ui.Bitmap, state string, start videoStart, ptr hostPointer) {
	area := ui.Column(c.Key("picture-area")).Grow(1).FillHeight().AlignItems(ui.Center).Justify(ui.Center)
	at := area.LayoutBounds()
	// The keyboard is grabbed while the picture shows and the pointer is
	// anywhere in the pane (doc/en-us/computer-use.md, "Keyboard modes").
	inPane, covered, shows := v.inPane(), v.app.covered(), false
	v.mu.Lock()
	recovering, asleep, hostVideo, screenLost := v.recovering, v.asleep, v.host.Video, v.screenLost
	arrangeOpen, wantFocus := v.arrangeOpen, v.wantFocus
	v.wantFocus = false
	v.mu.Unlock()
	defer func() { v.syncGrab(inPane && shows && !covered && !arrangeOpen) }()
	waiting, retrying := viewerWaitText(hostVideo, start.Placeholder)
	area.Children(func() {
		switch {
		case state != "":
			ui.Text(c, state).TextColor(ui.Hex("#ffffff"))
		// No picture yet, or the host's placeholder: what is happening
		// there, not the placeholder's colour bars.
		case bm == nil || start.Placeholder != "":
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				if retrying {
					busyMarkIn(c, waiting, busySize, ui.Hex("#ffffff"))
				}
				ui.Text(c, waiting).TextColor(ui.Hex("#ffffff"))
			})
			if asleep {
				v.wakeOffer(c, hostVideo == "")
			}
			// A host that will not try again, or no picture of its screen
			// for a while: connecting again opens a fresh session there, as
			// Reconnect after an end does (closing and opening the pane did).
			if !retrying || screenLost {
				if ui.Button(c.Key("reconnect"), L.ViewerReconnect()).Margin(gap, 0, 0, 0).Clicked() {
					v.mu.Lock()
					remember := v.remember
					v.mu.Unlock()
					v.redial("", remember)
				}
			}
		default:
			// The picture takes text: macOS turns keys into text only for an
			// element that does, and Legacy mode sends letters as that text
			// (regression: no key reached a Mac's host from a Mac). The
			// controller's input method stays off in it, in every mode: keys
			// type the layout's characters and nothing composes here (the
			// host's own input method composes, if it has one); it comes
			// back as the picture loses the focus.
			img := ui.Image(c.Key("picture"), bm).Fit(ui.Contain).Grow(1).FillWidth().Focusable().
				TextCaret(ui.Rect{W: 1, H: 16}).InputMethod(false).HandleInput(v.sendInput).Bind(&v.pic).
				Draw(func(p *ui.Painter, r ui.Rect) {
					// How much smaller it shows, for the decoder to make it
					// that small (show); it paints nothing.
					v.setFit(shrinkFor(r, p.Scale(), start.Width, start.Height))
				})
			pointerKeys(img, inPane, covered || arrangeOpen)
			if wantFocus {
				v.pic.Focus(c)
			}
			shows = true
			box := img.LayoutBounds()
			v.mu.Lock()
			v.box = box
			v.mu.Unlock()
			if ox, oy, w, h := pictureBox(box, start.Width, start.Height); ptr.Visible && w > 0 {
				pointerRing(c, box.X-at.X+ox+ptr.X*w, box.Y-at.Y+oy+ptr.Y*h)
			}
			// The picture shown is old while the host sends frames that
			// do not reach it: said over it until a new one comes.
			if recovering {
				ui.Column(c.Key("recovering")).Absolute().Bottom(noticeBottom).Left(0).Right(0).AlignItems(ui.Center).PassThrough().Children(func() {
					notice(c, func() {
						busyMarkIn(c, L.ViewerRecovering(), busySize, ui.Hex("#ffffff"))
						ui.Text(c, L.ViewerRecovering()).TextColor(ui.Hex("#ffffff"))
						if asleep {
							v.wakeOffer(c, hostVideo == "")
						}
					})
				})
			} else if v.offersDirect() {
				v.directOffer(c)
			}
		}
	})
}

// offersDirect reports whether the pane offers to connect directly: its
// device is on this device's LAN while the network's path to it is relayed,
// this device does not try direct connections, and the session runs over
// the network (not by address, not to a NanoKVM), until Not now.
// Notes: reads the networks' settings once if they were not read yet; no
// offer until they are.
func (v *viewer) offersDirect() bool {
	if v.app == nil || v.kvm || v.directLater {
		return false
	}
	path := v.app.pathTo(v.device)
	if path.Path != "relay" || !path.LAN || v.app.routeOf(v.device) != "" {
		return false
	}
	a := v.app
	a.mu.Lock()
	loaded, busy, direct := a.net.loaded, a.busy["network"], a.net.direct
	a.mu.Unlock()
	if !loaded {
		if !busy {
			a.loadNetworks()
		}
		return false
	}
	return !direct
}

// directOffer is the offer over the picture to connect directly
// (offersDirect): Connect directly turns on Try direct connections, as the
// Network page's switch does, after which the path moves to Direct; on
// Windows it says that the firewall may ask once.
func (v *viewer) directOffer(c *ui.Context) {
	ui.Column(c.Key("direct-offer")).Absolute().Bottom(noticeBottom).Left(0).Right(0).AlignItems(ui.Center).PassThrough().Children(func() {
		notice(c, func() {
			ui.Column(c).Gap(2).Shrink(1).Children(func() {
				ui.Text(c, L.ViewerDirectOffer()).TextColor(ui.Hex("#ffffff"))
				if runtime.GOOS == "windows" {
					ui.Text(c, L.ViewerDirectFirewall()).FontSize(sizeSmall).TextColor(ui.RGBA(255, 255, 255, 0.7))
				}
			})
			if ui.Button(c.Key("direct-on"), L.ViewerDirectConnect()).Clicked() {
				v.app.setDirect(true)
			}
			if ui.Button(c.Key("direct-later"), L.ViewerDirectLater()).Clicked() {
				v.directLater = true
			}
		})
	})
}

// notice is a dark rounded strip of text over the viewer's picture.
func notice(c *ui.Context, children func()) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Padding(6, 12).Radius(barRadius).Background(ui.RGBA(0, 0, 0, 0.7)).Children(children)
}

// wakeOffer offers to wake the host's screen, for a session that may
// control input: the host's wake action, which its engine turns into a
// Shift press and release for a host without it. `guess`: the host does
// not say whether its display is off (0.5.2 and older), so the offer says
// it may be asleep.
func (v *viewer) wakeOffer(c *ui.Context, guess bool) {
	ui.Row(c.Key("wake")).Gap(8).AlignItems(ui.Center).Children(func() {
		if guess {
			ui.Text(c, L.ViewerAsleep()).TextColor(ui.Hex("#ffffff"))
		}
		if ui.Button(c.Key("wake-it"), L.ViewerWake()).Clicked() {
			v.sendControl(map[string]any{"type": "action", "action": "wake"})
		}
	})
}

// viewerWaitText is what the viewer says while it shows no picture of the
// host's screen, from what the host says where it does (its placeholder's
// reason, its video's state), and whether the host is trying again.
func viewerWaitText(hostVideo, placeholder string) (string, bool) {
	switch placeholder {
	case "":
	case "asleep":
		return L.ViewerHostAsleep(), true
	case "no-display":
		return L.ViewerHostNoDisplay(), true
	case "agent":
		return L.ViewerHostAgent(), true
	case "no-codec":
		return L.ViewerHostNoCodec(), false
	case "cannot-capture":
		return L.ViewerHostCannotCapture(), false
	case "nanokvm":
		return L.ViewerHostNanokvm(), true
	default:
		return L.ViewerHostRetrying(), true
	}
	switch hostVideo {
	case "dark":
		return L.ViewerHostDark(), true
	case "recovering":
		return L.ViewerHostRestarting(), true
	}
	return L.ViewerWaiting(), true
}

// originalPicture is the host's screen at one point per pixel: scrolled in
// both directions when it is larger than the area (the scroll bars' thumbs
// move it; the wheel goes to the host while this session controls it),
// centred on black when it is smaller. The pointer ring scrolls with it.
func (v *viewer) originalPicture(c *ui.Context, bm *ui.Bitmap, start videoStart, ptr hostPointer) {
	inPane, covered := v.inPane(), v.app.covered()
	v.mu.Lock()
	arrangeOpen, wantFocus := v.arrangeOpen, v.wantFocus
	v.wantFocus = false
	v.mu.Unlock()
	defer func() { v.syncGrab(inPane && !covered && !arrangeOpen) }()
	v.setFit(1) // every pixel shows
	w, h := float32(start.Width), float32(start.Height)
	scroll := ui.ScrollBoth(c.Key("picture-scroll")).Grow(1).MinWidth(0).FillHeight()
	area := scroll.LayoutBounds()
	scroll.Children(func() {
		ui.Column(c).MinWidth(area.W).MinHeight(area.H).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			ui.Column(c.Key("picture-box")).Width(w).Height(h).Shrink(0).Children(func() {
				// It takes text and keys as the fitted picture does, its
				// input method off too.
				img := ui.Image(c.Key("picture"), bm).Width(w).Height(h).Focusable().
					TextCaret(ui.Rect{W: 1, H: 16}).InputMethod(false).HandleInput(v.sendInput).Bind(&v.pic)
				pointerKeys(img, inPane, covered || arrangeOpen)
				if wantFocus {
					v.pic.Focus(c)
				}
				box := img.LayoutBounds()
				v.mu.Lock()
				v.box = box
				v.mu.Unlock()
				if ptr.Visible {
					pointerRing(c, ptr.X*w, ptr.Y*h)
				}
			})
		})
	})
}

// pointerRing marks the host's pointer at x, y in its parent. It lets the
// pointer through, so it never takes a click.
func pointerRing(c *ui.Context, x, y float32) {
	ui.Column(c.Key("pointer")).Absolute().Left(x-pointerR).Top(y-pointerR).
		Width(2*pointerR).Height(2*pointerR).Radius(pointerR).
		Background(ui.Hex("#ffffff").Alpha(0.85)).Border(2, ui.Hex("#000000")).PassThrough()
}

// bar is what the toolbar shows: the stream and its numbers, the
// viewer's choices, and the network's path to the device.
type bar struct {
	start                       videoStart
	fps, kbps, decodeMS, drawMS float64
	host                        hostStats
	preset                      int
	fpsCap                      string
	full, showPtr               bool
	displays                    hostDisplays
	offer                       []string
	codec, size                 string
	decoder                     codecImpl
	// path is the device's entry in the network status ("" Path when the
	// network lists no route to it).
	path localapi.NetworkDevice
	// route is the address the session takes, "" over the network.
	route string
	// paused: the engine refuses input as behind (media INPUT).
	paused bool
	// pq reports whether this session negotiated post-quantum key exchange
	// (ML-KEM-1024); connected and local identify when to warn about legacy
	// classical-only sessions.
	pq, connected, local bool
}

// pathTo is how the network reaches a device now: direct or through the
// relay, with its latency.
func (a *App) pathTo(device string) localapi.NetworkDevice {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return localapi.NetworkDevice{}
	}
	for _, d := range a.status.Network.Devices {
		if d.DeviceID == device {
			return d
		}
	}
	return localapi.NetworkDevice{}
}

// toolbar is the viewer's controls, floating over the picture's top edge
// as RustDesk's: menus for the display, the quality, the keyboard and the
// host's session actions, toggles for the sound, the pointer ring and the
// clipboard panel, the device's AI (a session's pane beside this one), full
// screen, and the path to the device. Its grip, or any gap between its
// controls, drags it along the top edge, to a place kept for every viewer
// (Prefs.ToolbarAt); ⌃ folds it to a small handle at that place, kept for
// the device. It never covers more than the picture's width less barMargin
// a side: what does not fit goes into the toolbar's overflow menu.
// Notes: call on the main thread (barOff, barW and barDragging are its own).
func (v *viewer) toolbar(c *ui.Context, b bar, a *hostActions, control bool, stageW float32) {
	t := c.Theme()
	v.mu.Lock()
	folded := v.folded
	v.mu.Unlock()
	at := float32(0)
	if v.app != nil {
		at = v.app.toolbarAt()
	}
	free := max(stageW-v.barW-2*barMargin, 0)
	if !v.barDragging {
		v.barOff = ui.Point{X: at * free}
	}
	ui.Row(c.Key("bar-lane")).Absolute().Top(barTop).Left(0).Right(0).Justify(ui.Center).PassThrough().Children(func() {
		bar := ui.Row(c.Key("bar")).AlignItems(ui.Center).Gap(2).Padding(2, 6).Radius(barRadius).
			Background(t.Surface).Border(1, t.Border).Shadow(0, 2, 10, 0, ui.RGBA(0, 0, 0, 0.3)).
			MaxWidth(max(stageW-2*barMargin, 0)).
			Draggable(&v.barOff, ui.DraggableOptions{Axis: ui.Horizontal, Bounds: &ui.Rect{X: -free / 2, W: free}, Rigid: true})
		bar.Children(func() {
			ui.Icon(c, barGrip).Size(barIconSize, barIconSize).TextColor(t.TextMuted).Cursor(ui.CursorGrab).Tooltip(L.ViewerMoveBar())
			if !folded {
				ui.Toolbar(c, func() { v.barControls(c, b, a, control) }).Label(L.ViewerToolbar()).Shrink(1).MinWidth(0).Padding(0)
			}
			// The path and the fold button never go into the overflow menu.
			if folded {
				if flatButton(c, "bar-fold", barUnfold, L.ViewerShowBar()).Clicked() {
					v.fold(false)
				}
				return
			}
			pathChip(c, b)
			if flatButton(c, "bar-fold", barFold, L.ViewerHideBar()).Clicked() {
				v.fold(true)
			}
		})
		if w := bar.LayoutBounds().W; w != v.barW {
			// Its place depends on its width: once more with the new one.
			v.barW = w
			c.Invalidate()
		}
		dragging := bar.Dragging()
		if v.barDragging && !dragging && free > 0 && v.app != nil {
			v.app.setToolbarAt(min(max(v.barOff.X/free, -0.5), 0.5))
		}
		v.barDragging = dragging
	})
}

// barButton is an icon button of the toolbar, named by label.
func barButton(c *ui.Context, key string, icon *ui.SVG, label string) ui.Element {
	return ui.Button(c.Key(key), "").Label(label).Tooltip(label).Children(func() {
		ui.Icon(c, icon).Size(barIconSize, barIconSize)
	})
}

// flatButton is an icon button with the toolbar's look outside a toolbar
// (which keeps room for its overflow button).
func flatButton(c *ui.Context, key string, icon *ui.SVG, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c.Key(key)).Padding(6, 10).Radius(t.Radius).AlignItems(ui.Center).Label(label).Tooltip(label)
	switch {
	case b.Pressed():
		b.Background(t.SurfacePressed)
	case b.Hovered():
		b.Background(t.SurfaceHover)
	}
	return b.Children(func() { ui.Icon(c, icon).Size(barIconSize, barIconSize) })
}

// barMenu is a menu button of the toolbar: its icon, named by label, and
// the menu that build fills, which takes the keyboard while it is open
// (App.menuOpened; a choice calls menuClosed).
func barMenu(c *ui.Context, a *App, key string, icon *ui.SVG, label string, build func(m *ui.Menu)) ui.Element {
	return barButton(c, key, icon, label).Menu(paneMenu(a, build))
}

// keyboardDots are the two dots under the toolbar's keyboard icon
// (grabDots): green, amber or the border's grey.
func keyboardDots(c *ui.Context, first, second dot) {
	t := c.Theme()
	tone := func(d dot) ui.Color {
		switch d {
		case dotOn:
			return t.Success
		case dotWarn:
			return t.Warning
		}
		return t.Border
	}
	ui.Row(c.Key("bar-keyboard-dots")).Absolute().Left(0).Right(0).Bottom(grabDotBottom).Justify(ui.Center).Gap(grabDotGap).PassThrough().Children(func() {
		for _, d := range []dot{first, second} {
			ui.Box(c).Size(grabDot, grabDot).Radius(grabDot / 2).Background(tone(d))
		}
	})
}

// paneMenu is build for a menu in a pane, which ends the keyboard grabs as
// it opens (App.menuOpened).
func paneMenu(a *App, build func(m *ui.Menu)) func(m *ui.Menu) {
	return func(m *ui.Menu) {
		a.menuOpened()
		build(m)
	}
}

// barToggle is an icon toggle of the toolbar, pressed while *on.
func barToggle(c *ui.Context, key string, on *bool, icon *ui.SVG, label, hint string) ui.Element {
	if hint == "" {
		hint = label
	}
	return ui.Toggle(c.Key(key), on, "").Label(label).Tooltip(hint).Children(func() {
		ui.Icon(c, icon).Size(barIconSize, barIconSize)
	})
}

// fold folds the toolbar to its handle, or opens it, and keeps that for
// the device.
func (v *viewer) fold(on bool) {
	v.mu.Lock()
	v.folded = on
	v.mu.Unlock()
	v.keepSettings()
}

// barControls are the toolbar's menus and toggles. After a choice the
// picture takes the keyboard again.
func (v *viewer) barControls(c *ui.Context, b bar, a *hostActions, control bool) {
	t := c.Theme()
	back := func() { v.app.menuClosed(); v.pic.Focus(c) }
	preset, fpsCap, full := b.preset, b.fpsCap, b.full
	v.mu.Lock()
	original, soundOn, swap, peerOS, refused := v.original, !v.mute, v.swapping(), v.phase.Peer.OS, v.noGrab
	canClip, clipShown := v.clip.may, v.clip.shown
	custom, software, lockAfter := v.custom, v.software, v.lockAfter
	v.mu.Unlock()
	customOK := v.hostHas(featureCustomQuality)

	barMenu(c, v.app, "bar-display", barDisplay, L.ViewerDisplay(), func(m *ui.Menu) {
		if n := len(b.displays.List); n > 1 {
			v.mu.Lock()
			watched := slices.Clone(v.watched)
			v.mu.Unlock()
			multiOn := len(watched) >= 2
			canMulti := !v.kvm && v.hostHas(featureMultiDisplay)
			// A display another pane of the device shows is not offered
			// again: each pane has a display of its own.
			taken := map[int]bool{}
			if v.app != nil && !v.kvm {
				taken = v.app.takenScreens(v)
			}
			for i := range n {
				if m.Item(L.ViewerDisplayN(strconv.Itoa(i + 1))).Checked(!multiOn && i == b.displays.Current).Disabled(taken[i+1]).Chosen() {
					v.setSingleDisplay(i)
					back()
				}
			}
			if canMulti {
				m.Separator()
				if m.Item(L.ViewerAllDisplays()).Checked(multiOn && len(watched) == min(n, maxWatchDisplays)).Chosen() {
					v.watchAllDisplays()
					back()
				}
				if m.Item(L.ViewerArrangeDisplays()).Chosen() {
					v.mu.Lock()
					v.arrangeOpen = true
					v.mu.Unlock()
					v.app.menuClosed()
				}
			}
			m.Separator()
			if v.app != nil && !v.kvm {
				free := false
				for i := range n {
					if !multiOn && i == b.displays.Current || taken[i+1] {
						continue
					}
					free = true
					if m.Item(L.ViewerOpenDisplay(L.ViewerDisplayN(strconv.Itoa(i + 1)))).Chosen() {
						v.app.openDisplay(v, i+1)
						v.app.menuClosed()
					}
				}
				if free {
					m.Separator()
				}
			}
		}
		for i, label := range []string{L.ViewerFit(), L.ViewerOriginal()} {
			if m.Item(label).Checked(original == (i == 1)).Chosen() {
				v.mu.Lock()
				v.original = i == 1
				v.mu.Unlock()
				v.keepSettings()
				back()
			}
		}
	})

	barMenu(c, v.app, "bar-quality", barQuality, L.ViewerQuality(), func(m *ui.Menu) {
		for i, label := range []string{L.QualitySpeed(), L.QualityBalanced(), L.QualityBest()} {
			if m.Item(label).Checked(i == preset).Chosen() {
				v.setQuality(i, fpsCap, full)
				back()
			}
		}
		// RustDesk's custom quality, from a host that takes it.
		if customOK {
			label := L.QualityCustom()
			if preset == presetCustom {
				label = L.QualityCustomAt(strconv.Itoa(custom) + "%")
			}
			m.Submenu(label, func(m *ui.Menu) {
				for _, pct := range customLevels {
					if m.Item(strconv.Itoa(pct) + "%").Checked(preset == presetCustom && pct == custom).Chosen() {
						v.setCustom(pct)
						back()
					}
				}
			})
		}
		m.Separator()
		m.Submenu(L.ViewerFrameRate(), func(m *ui.Menu) {
			for _, rate := range fpsCaps {
				if m.Item(rate).Checked(rate == fpsCap).Chosen() {
					v.setQuality(preset, rate, full)
					back()
				}
			}
		})
		// The resolution, from a host that takes the viewer's choice (its
		// stream says which applies).
		if b.start.Size != "" {
			m.Submenu(L.ViewerResolution(), func(m *ui.Menu) {
				for _, size := range resolutions {
					if m.Item(resolutionLabel(size)).Checked(size == b.size).Chosen() {
						v.setSize(size)
						back()
					}
				}
			})
		}
		if names, labels := codecChoices(b.offer); len(names) > 2 {
			m.Submenu(L.ViewerCodec(), func(m *ui.Menu) {
				for i, label := range labels {
					if m.Item(label).Checked(names[i] == b.codec).Chosen() {
						v.setCodec(names[i])
						back()
					}
				}
			})
		}
		if m.Item(L.QualityFullColour()).Checked(full).Chosen() {
			v.setQuality(preset, fpsCap, !full)
			back()
		}
		// Off: the stream comes in a software codec, decoded in software.
		if m.Item(L.ViewerHardwareCodec()).Checked(!software).Chosen() {
			v.setHardware(software)
			back()
		}
	})

	// Ctrl and Cmd matter where a Mac is on either side; behind a NanoKVM
	// the wired computer's system is not known, so its pane always offers
	// the swap.
	swappable := runtime.GOOS == "darwin" || peerOS == "macos" || v.kvm
	if control && (grabsKeyboard || swappable) {
		// macOS refuses the keyboard grab without Kyokai's Accessibility
		// permission: the viewer works in Legacy mode meanwhile, and the
		// button says why.
		noGrab := refused && runtime.GOOS == "darwin"
		// In Map and Translate two dots under the icon say whether Kyokai
		// holds the grab and whether the keys reach it (grabDots).
		dots := grabsKeyboard && !refused && v.app != nil && v.app.keyboardMode() != "legacy"
		v.mu.Lock()
		grabbing, status := v.grabbed != "", v.kb
		v.mu.Unlock()
		now := time.Now()
		first, second := grabDots(grabbing, status, now)
		tip := L.ViewerKeyboard()
		if dots {
			tip = grabHint(grabbing, status, now)
		}
		kb := ui.Button(c.Key("bar-keyboard"), "").Label(L.ViewerKeyboard()).Tooltip(tip).Children(func() {
			ui.Icon(c, barKeyboard).Size(barIconSize, barIconSize)
			if dots {
				keyboardDots(c, first, second)
			}
		})
		kb.Menu(paneMenu(v.app, func(m *ui.Menu) {
			if grabsKeyboard {
				mode := v.app.keyboardMode()
				for i, label := range []string{L.ViewerKeyboardMap(), L.ViewerKeyboardTranslate(), L.ViewerKeyboardLegacy()} {
					if m.Item(label).Checked(keyboardModes[i] == mode).Chosen() {
						v.app.setKeyboardMode(keyboardModes[i])
						back()
					}
				}
			}
			if swappable {
				if grabsKeyboard {
					m.Separator()
				}
				if m.Item(L.ViewerSwapKeys()).Checked(swap).Chosen() {
					v.setSwap(!swap)
					back()
				}
			}
		}))
		if noGrab {
			kb.TextColor(t.Warning).Tooltip(L.ViewerKeyboardNoGrab())
		}
	}

	// The checks show what the host reports, not what was asked. Typing
	// the clipboard needs only control; the host's own actions come with
	// its offer.
	if control {
		action := func(name string) {
			v.sendControl(map[string]any{"type": "action", "action": name})
			back()
		}
		barMenu(c, v.app, "bar-actions", barActions, L.ViewerActions(), func(m *ui.Menu) {
			if m.Item(L.ViewerTypeClipboard()).Chosen() {
				go v.typeClipboard()
				back()
			}
			// The computer wired to a NanoKVM takes keys alone: its
			// Ctrl+Alt+Del and Wake (a Shift press), nothing of the host's.
			if v.kvm {
				if m.Item(L.ViewerCtrlAltDel()).Chosen() {
					action("ctrl-alt-del")
				}
				if m.Item(L.ViewerWake()).Chosen() {
					action("wake")
				}
				// This computer's own NanoKVM may be lent to its AI.
				if v.own {
					m.Separator()
					if m.Item(L.AIPaneServe()).Checked(v.ai != nil).Chosen() {
						v.serveAI(v.ai == nil)
						back()
					}
				}
				return
			}
			if a == nil {
				return
			}
			m.Separator()
			if m.Item(L.ViewerLock()).Chosen() {
				action("lock")
			}
			if v.hostHas(featureLockAfter) && m.Item(L.ViewerLockAfter()).Checked(lockAfter).Chosen() {
				v.setLockAfter(!lockAfter)
				back()
			}
			if a.CtrlAltDel && m.Item(L.ViewerCtrlAltDel()).Chosen() {
				action("ctrl-alt-del")
			}
			m.Separator()
			if m.Item(L.ViewerBlockInput()).Checked(a.Blocked).Disabled(a.Privacy).Chosen() {
				if a.Blocked {
					action("unblock")
				} else {
					action("block")
				}
			}
			if m.Item(L.ViewerPrivacy()).Checked(a.Privacy).Chosen() {
				if a.Privacy {
					action("privacy-off")
				} else {
					action("privacy-on")
				}
			}
		})
	}

	icon := barSound
	if !soundOn {
		icon = barSoundOff
	}
	if !v.kvm && barToggle(c, "bar-sound", &soundOn, icon, L.ViewerSound(), L.ViewerSoundHint()).Changed() {
		v.setSound(soundOn)
		back()
	}
	if v.app != nil {
		showPtr := b.showPtr
		if barToggle(c, "bar-pointer", &showPtr, barPointer, L.ViewerPointer(), L.ViewerPointerHint()).Changed() {
			v.app.setShowPointer(showPtr)
			back()
		}
	}
	if canClip && barToggle(c, "bar-clipboard", &clipShown, barClipboard, L.ViewerClipboard(), "").Changed() {
		v.mu.Lock()
		v.clip.shown = clipShown
		v.mu.Unlock()
	}
	// The device's AI: a session's pane beside this one (not the wired
	// computer's: AI through a NanoKVM is not there yet).
	if v.app != nil && !v.kvm && barButton(c, "bar-ai", navAI, L.ViewerAITitle()).Clicked() {
		v.app.openAIBeside(v)
	}
	if w := v.home.Load(); w != nil {
		full, icon, label := w.fullScreen(), barFullScreen, L.ViewerFullScreen()
		if full {
			icon, label = barExitFullScreen, L.ViewerExitFullScreen()
		}
		if barButton(c, "bar-full-screen", icon, label).Clicked() {
			w.win.SetFullScreen(!full)
			back()
		}
	}
}

// pathChip is how the stream reaches this computer, after "Input paused"
// while the engine refuses input: a dot and Direct or
// Relayed (in the warning colour, with what to do about it) with the
// latency, or a warning that the host sends its test pattern. Its tooltip
// has the stream's numbers and where the time goes.
func pathChip(c *ui.Context, b bar) {
	t := c.Theme()
	// Presses are dropped while the connection is behind; releases still go.
	if b.paused {
		ui.Row(c.Key("bar-paused")).Gap(6).Padding(0, 6).AlignItems(ui.Center).Shrink(0).Children(func() {
			ui.Column(c).Size(onlineDot, onlineDot).Radius(onlineDot / 2).Background(t.Warning)
			ui.Text(c, L.ViewerInputPaused()).FontSize(sizeSmall).TextColor(textTone(t, t.Warning)).SingleLine()
		})
	}
	start := b.start
	if start.Codec == "raw-rgba" {
		// The host sends its placeholder: why, where it says (0.5.3 and
		// later), else that it may not record its screen.
		tip := L.ViewerPlaceholder()
		if start.Placeholder != "" {
			tip, _ = viewerWaitText("", start.Placeholder)
		}
		ui.Text(c.Key("bar-path"), "⚠").TextColor(textTone(t, t.Warning)).Label(tip).Tooltip(tip)
		return
	}
	if start.Width == 0 {
		return
	}
	codec := codecLabel(start.Codec)
	if start.I444 {
		codec += " 4:4:4"
	}
	tip := fmt.Sprintf("%d×%d · %s · %.0f fps · %.0f kbit/s", start.Width, start.Height, codec, b.fps, b.kbps) + "\n" +
		L.ViewerEncoding(codec, implLabel(codecImpl{start.Encoder, start.Hardware})) + "\n" +
		L.ViewerDecoding(codec, implLabel(b.decoder)) + "\n" +
		L.ViewerTimes(b.host.EncodeMS, b.host.DelayMS, int(b.decodeMS+0.5), int(b.drawMS+0.5), int(b.fps+0.5), b.host.FPS)
	dot, way, delay := t.Success, "", fmt.Sprintf("%d ms", b.host.DelayMS)
	// The session's own route: an address, else the network's path.
	switch {
	case b.route != "":
		way = b.route + " · "
		tip = L.ViewerByAddressHint() + "\n\n" + tip
	case b.path.Path == "direct":
		way = L.PathDirect() + " · "
	case b.path.Path == "relay":
		dot, way = t.Warning, L.PathRelay()+" · "
		tip = L.ViewerRelayedHint() + "\n\n" + tip
	}
	// The delay keeps the room of three digits, so that its changes never
	// move what is beside it (regression: the toolbar shook as it changed);
	// the way ends in a no-break space, which a line keeps.
	if b.connected && !b.local {
		if b.pq {
			tip += "\n\n" + L.ViewerPQActive()
		} else {
			tip = L.ViewerPQLegacyWarning() + "\n\n" + tip
			ui.Row(c.Key("bar-pq-warn")).Gap(4).Padding(0, 6).AlignItems(ui.Center).Shrink(0).Label(L.ViewerPQLegacyWarning()).Tooltip(L.ViewerPQLegacyWarning()).Children(func() {
				ui.Column(c).Size(onlineDot, onlineDot).Radius(onlineDot / 2).Background(t.Warning)
				ui.Text(c, L.ViewerPQLegacyChip()).FontSize(sizeSmall).TextColor(textTone(t, t.Warning)).SingleLine()
			})
		}
	}
	room := "000 ms"
	if len(delay) > len(room) {
		room = delay
	}
	ui.Row(c.Key("bar-path")).Gap(6).Padding(0, 6).AlignItems(ui.Center).Shrink(0).Label(way + delay).Tooltip(tip).Children(func() {
		ui.Column(c).Size(onlineDot, onlineDot).Radius(onlineDot / 2).Background(dot)
		ui.Row(c).AlignItems(ui.Center).Children(func() {
			if way != "" {
				ui.Text(c, way).FontSize(sizeSmall).TextColor(t.TextMuted).SingleLine()
			}
			ui.Box(c).Children(func() {
				ui.Text(c, room).FontSize(sizeSmall).FontFeatures("tnum").TextColor(ui.Transparent).SingleLine()
				ui.Text(c, delay).FontSize(sizeSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Absolute().Left(0).Top(0)
			})
		})
	})
}
