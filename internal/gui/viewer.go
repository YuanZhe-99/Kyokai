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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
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
	// SentBitrate is the actual encoded video bit/s sent in the last second
	// (0 from 1.2.2 and older hosts).
	SentBitrate int `json:"sent_bitrate,omitempty"`
	// WireBitrate is the actual encrypted wire bit/s written in the last
	// second across video, audio, control and bulk (0 from 1.2.2 and older).
	WireBitrate int `json:"wire_bitrate,omitempty"`
	// QueueMS is the host's measured delivery/writer queue delay in ms above
	// baseline RTT (0 from 1.2.2 and older hosts).
	QueueMS int `json:"queue_ms,omitempty"`
	// Transport is the active session transport ("quic", "kcp", "tcp").
	Transport string `json:"transport,omitempty"`
	// Underlay is the active underlay tunnel protocol ("udp", "tcp", "quic", "direct-ip").
	Underlay string `json:"underlay,omitempty"`
	// LossPct is the EasyTier underlay ping loss rate in percent.
	LossPct float32 `json:"loss_pct,omitempty"`
	// FECActive reports whether EasyTier UDP FEC is active on the peer link.
	FECActive bool `json:"fec_active,omitempty"`
	// PacingKbps is the host's active video chunk pacing ceiling (0: bypassed).
	PacingKbps int `json:"pacing_kbps,omitempty"`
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
	var (
		lib *core.Lib
		err error
	)
	switch {
	case os.Getenv("KYOKAI_CORE_LIB") != "":
		lib, err = core.Load(os.Getenv("KYOKAI_CORE_LIB"))
	case runtime.GOOS == "android":
		lib, err = core.Load(core.LibraryName())
	default:
		svc, findErr := engineBinary()
		if findErr != nil {
			return nil, findErr
		}
		abs, absErr := filepath.Abs(core.LibraryPath(filepath.Dir(svc)))
		if absErr != nil {
			return nil, absErr
		}
		lib, err = core.Load(abs)
	}
	if err == nil && lib != nil {
		core.SetShared(lib)
	}
	return lib, err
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
	// inUse: this computer's own NanoKVM is in a controller's use, and
	// takeOver asks the next connection to end that session; guarded by mu.
	inUse, takeOver bool
	// sid is the session the connection is now; a reconnect makes another.
	sid atomic.Uint64
	// dial and phaseEngine bind pending and observed sessions to their engine under mu.
	dial        *viewerDial
	phaseEngine uint64
	// title names the device: its friendly name and Device ID.
	title string
	// want is what the connection asks the device for.
	want []string
	// folded: the toolbar is folded to its handle; guarded by mu.
	folded bool
	// The toolbar on the main thread: its width in the last layout, and pic
	// is the picture element, which takes the keyboard again after a choice
	// in the toolbar.
	barW float32
	pic  ui.Element
	// The toolbar in the pane's header, on the main thread: whether it is
	// there (barInHead) and its width there in the last layout.
	inHead bool
	headW  float32

	// sigOnce lazily creates the viewer's reactive signals so tests that
	// construct &viewer{} directly work without a constructor.
	sigOnce sync.Once
	// rev bumps on structural/mode changes (never per video frame).
	rev *ui.Signal[uint64]
	// statsRev bumps at most ~1 Hz for fps/bitrate/latency/grab dots.
	statsRev *ui.Signal[uint64]
	// clipRev bumps on clipboard panel history/switch/front changes.
	clipRev *ui.Signal[uint64]
	// arrangeRev bumps while dragging display tiles in the arrangement overlay.
	arrangeRev *ui.Signal[uint64]
	// ptrSig tracks the remote pointer position so pointer moves update only
	// the pointer ring overlay without rebuilding the viewer.
	ptrSig *ui.Signal[hostPointer]
	// barOffSig holds the floating toolbar's drag offset.
	barOffSig *ui.Signal[ui.Point]
	// inHeadSig reports whether the toolbar is mounted in the pane header;
	// headWSig tracks its measured width in the header or stage.
	inHeadSig *ui.Signal[bool]
	headWSig  *ui.Signal[float32]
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
	// typer tracks an active Type the clipboard job's progress and Stop channel.
	typer clipTyper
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
	// Buffers are allocated lazily for the format actually decoded (NV12 or RGBA).
	imgs      [3]*image.RGBA
	nv12s     [3][]byte
	nv12Sizes [3][2]int
	slotNV12  [3]bool
	nv12Mode  bool
	shown     int
	ready     int
	readyAt   time.Time
	// One pending main-thread update presents all streams and any new stats.
	framePosted, frameStats bool
	// streamBegan and firstFrameMS track time-to-first-frame for diagnostics.
	streamBegan  time.Time
	firstFrameMS int64
	state        string // "", or why nothing shows (ended, unsupported)
	// The last second's decoded/presented frame rates, bitrate, and stage
	// timings (decode+convert, main-thread wait, bitmap commit, total draw);
	// the counts and sums of the second going on.
	fps, presentedFPS, kbps           float64
	decodeMS, waitDrawMS, commitMS    float64
	drawMS                            float64
	frames, drawn, bytes              int
	decoding, waitingDraw, committing time.Duration
	drawing                           time.Duration
	counted                           time.Time
	lastPresentAt                     time.Time
	maxGapMS                          int64
	stalls200                         int
	// hidden tracks whether a desktop tab has been off-screen long enough
	// to throttle host encoding to backgroundFPS; restored immediately when seen.
	hidden      bool
	hiddenSince time.Time
	host        hostStats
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
	// Retry the current settings if a full control queue blocked a rate change.
	qualityPending bool
	// decoder is this computer's decoder of the stream, as it reports
	// after its first picture.
	decoder codecImpl
	// swap exchanges Ctrl and Cmd (the Windows key) in what is sent; nil
	// follows swapDefault.
	swap *bool
	// mute: the host's sound is not played (and not asked for).
	mute bool
	// volume: controller playback level in percent (1..100, default 100).
	volume int
	// ptrLocked: OS relative pointer lock is active for 3D gaming mouse input.
	ptrLocked   bool
	ptrStop     chan struct{}
	grabMods    map[uint32]bool
	swallowScan uint32
	// dynamicResize, disableHiDPI, noVirtualDisplay, hostResolution, scalePref:
	// adaptive dynamic resolution & macOS Virtual Retina Display settings when
	// the host announces `dynamic-display`.
	dynamicResize    bool
	disableHiDPI     bool
	noVirtualDisplay bool
	hostResolution   string
	scalePref        int
	// dipScale: the controller's pixels per DIP where the picture is
	// painted (observeScale), seeded from the window as the stream starts.
	dipScale float32
	// lastDispReq is the display configuration last sent, and lastDispSID
	// the session it went to: a new session (a reconnect) gets it again.
	lastDispReq [4]int
	lastDispSID uint64
	resizeTimer *time.Timer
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
	// The clipboard's panel and directional sync bubble (viewerclip.go).
	clip     viewerClip
	clipNote clipBubble
	// The connection's progress as the engine reports it, and whether the
	// stream is running (pump).
	phase   localapi.SessionInfo
	pumping bool
	// The stream's health (watchdog): when the last picture was ready to display
	// (the stream's start until the first), when a frame or the host's
	// stats last came, whether the picture is being recovered (none for a
	// while although the host sends frames), and whether to offer waking
	// the host's screen (nothing new for wakeAfter).
	pictureAt  time.Time
	heardAt    time.Time
	recovering bool
	asleep     bool
	// screenLost: no newly decoded screen picture arrived for reconnectAfter,
	// so the picture area offers Reconnect.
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
	layoutSize       string
	allowGap         bool
	layoutOffsets    map[int][2]float32
	layoutSig        string
	savedMulti       *MultiDisplayPrefs
	profileChecked   bool
	tileRefs         []DisplayRef
	tileMismatch     string
	streams          map[int]*displayStream
	multiTiles       []DisplayRect
	multiPicTiles    []DisplayRect
	multiBounds      ui.Rect
	arrangeOpen      bool
	arrangeDragIdx   int
	arrangeDragStart ui.Point
	arrangeTileStart [2]float32
	arrangeDragOrig  map[int][2]float32
	arrangeDragScale float32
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
// On mobile (a.mobile != nil), it also activates the full-screen session view.
// Notes: call on the main thread; this is the device's first desktop pane,
// further ones keep to other displays (openDisplay).
func (a *App) connectDevice(device, address string, about localapi.About) {
	var key string
	if v := a.viewerFor(device); v != nil {
		key = v.tabKey()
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
	} else {
		v := a.newViewer(device, about, desktopWant, false, 0)
		key = v.tabKey()
		v.address = address
		a.main.add(v)
		v.redial("", false)
	}
	if a.mobile != nil {
		a.selectMobileSession(key)
	}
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
		counted: time.Now(), out: make(chan []byte, 256), moved: make(chan struct{}, 1), preset: 1, fpsCap: "30 fps", codec: "auto", size: "auto", custom: 50, volume: 100, dipScale: 1,
		arrangeDragIdx: -1}
	// The settings chosen for this connection last time; a custom quality
	// the host does not take is Balanced.
	if vp, ok := a.viewerPrefs(v.prefsKey()); ok {
		v.preset, v.full, v.swap, v.mute, v.folded = min(max(vp.Preset, 0), presetCustom), vp.Full, vp.Swap, vp.Mute, vp.Folded
		v.dynamicResize, v.disableHiDPI, v.noVirtualDisplay, v.hostResolution, v.scalePref = vp.DynamicResize, vp.DisableHiDPI, vp.NoVirtualDisplay, vp.HostResolution, vp.Scale
		if vp.Volume > 0 && vp.Volume <= 100 {
			v.volume = vp.Volume
		}
		v.original, v.clip.off, v.software, v.lockAfter = vp.Original, vp.NoClipboard, vp.Software, vp.LockAfter
		if vp.MultiDisplay != nil {
			v.layoutSize = normalizeSizeMode(vp.MultiDisplay.SizeMode)
			v.allowGap = vp.MultiDisplay.AllowGap
			if len(vp.MultiDisplay.Selected) >= 2 {
				cp := *vp.MultiDisplay
				cp.Selected = slices.Clone(vp.MultiDisplay.Selected)
				if len(vp.MultiDisplay.Offsets) > 0 {
					cp.Offsets = maps.Clone(vp.MultiDisplay.Offsets)
				}
				v.savedMulti = &cp
			}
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
	v.phaseEngine = a.engineGen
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

// viewerDial identifies one connect attempt until the viewer observes its first status.
// The reply ID can be known before the first matching status arrives.
type viewerDial struct {
	engine, id uint64
	replied    bool
}

// finishMobileDial retires the pending demand before the UI receives the reply.
// Only the current attempt can publish its session ID to the viewer.
func (v *viewer) finishMobileDial(dial *viewerDial, id uint64) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.dial != dial || dial.replied {
		return false
	}
	dial.replied, dial.id = true, id
	if id != 0 {
		v.sid.Store(id)
	}
	return true
}

// redial connects to the device anew: with a password typed in the tab,
// else the saved one (if any), else asking the device's user. A session
// still waiting is given up first, so the device has one at a time.
// Side effects: the tab follows the new session.
func (v *viewer) redial(password string, remember bool) {
	old := v.session()
	v.stopTyping()
	request := v.app.requestWith
	var dial *viewerDial
	if v.app.mobile != nil {
		v.app.mu.Lock()
		client, gen := v.app.engineClientLocked()
		v.app.mu.Unlock()
		dial = &viewerDial{engine: gen}
		request = func(req localapi.Request) (*localapi.Response, error) { return client.Do(v.app.ctx, req) }
	}
	v.mu.Lock()
	v.dial = dial
	v.clip.retire()
	v.phase = localapi.SessionInfo{State: "connecting", DeviceID: v.device}
	v.state, v.bm, v.start, v.password = "", nil, videoStart{}, ""
	v.streams, v.dragButtons, v.dragTarget = nil, 0, nil
	want, address, takeOver := v.want, v.address, v.takeOver
	v.inUse, v.takeOver = false, false
	v.mu.Unlock()
	v.bump()
	v.app.mobileSyncSessions()
	go func() {
		if old != 0 {
			v.app.closeSession(old)
		}
		resp, err := request(localapi.Request{Type: localapi.RequestConnect, Connect: &localapi.ConnectRequest{
			DeviceID: v.device, Password: password, Want: want, Remember: remember, Address: address, Nanokvm: v.kvm, TakeOver: takeOver,
		}})
		// The session is known before the tab looks: a tab that closed
		// while it was asked for closes it here, else its own close does
		// (regression: a tab closed before the engine answered could not
		// close its session, which connected later and got a tab of its
		// own).
		if dial != nil {
			v.app.mu.Lock()
			current := v.app.connected && v.app.engineGen == dial.engine
			v.app.mu.Unlock()
			if !current {
				return
			}
			var id uint64
			if err == nil {
				id = resp.ID
			}
			if !v.finishMobileDial(dial, id) {
				if id != 0 {
					v.app.closeSession(id)
				}
				return
			}
		}
		if err == nil {
			if dial == nil {
				v.sid.Store(resp.ID)
			}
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
				if v.dial != dial {
					v.mu.Unlock()
					return
				}
				v.dial = nil
				v.phase = localapi.SessionInfo{State: "failed", DeviceID: v.device}
				v.state, v.inUse = msg, inUse
				v.mu.Unlock()
			} else if dial == nil {
				v.sid.Store(resp.ID)
			}
			v.app.mobileSyncSessions()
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
// one this GUI closed gets none (dropSession).
// Notes: call on the main thread.
// hostHas reports whether a host announced feature in its last session.
func (a *App) hostHas(device, feature string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return false
	}
	for _, r := range a.status.Recent {
		if r.DeviceID == device {
			return slices.Contains(r.Features, feature)
		}
	}
	return false
}

func (a *App) syncViewers() {
	a.mu.Lock()
	gen := a.engineGen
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
	for _, s := range sessions {
		kvm := s.Role == "controller" && s.Service == serviceNanokvm
		if !desktopController(s) && !kvm || closed[s.ID] {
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
		if v.dial != nil && (v.dial.engine != gen || v.dial.id != s.ID) {
			v.mu.Unlock()
			continue
		}
		v.dial = nil
		v.phaseEngine = gen
		// The transport may reconnect without replacing the viewer's local
		// socket or session ID. A restored grant also starts a new lifetime.
		left := v.phase.State == "connected" && (s.State != "connected" || v.phase.ID != s.ID)
		text, files := slices.Contains(s.Granted, localapi.PermClipboard), slices.Contains(s.Granted, localapi.PermFiles)
		if left || text != slices.Contains(v.phase.Granted, localapi.PermClipboard) || files != slices.Contains(v.phase.Granted, localapi.PermFiles) {
			v.clip.retire()
		}
		v.phase = s
		if peer.Name != "" && !v.own {
			v.title = deviceTitle(peer, s.DeviceID)
		}
		start := s.State == "connected" && !v.pumping
		if s.State == "connected" {
			// The computer wired to a NanoKVM: its picture and input come
			// with use-nanokvm, and nothing of the clipboard.
			v.control = slices.Contains(s.Granted, localapi.PermControlInput) || v.kvm
			v.clip.may = !v.kvm && (text || files)
		}
		stopTyping := left || !v.control
		if start {
			v.pumping = true
			v.state = ""
			if !slices.Contains(s.Granted, localapi.PermViewScreen) && !v.kvm {
				v.state = L.ViewerNoPicture()
			}
		}
		v.mu.Unlock()
		if stopTyping {
			v.stopTyping()
		}
		v.bump()
		if start {
			if w := v.home.Load(); w != nil {
				w.retitle()
			}
			go v.pump()
			if !v.kvm && v.hostHas("dynamic-display") {
				// The window's scale, before the picture first paints: the
				// first display-config is then already at Retina density
				// (a painted picture's scale, observeScale, takes over).
				if w := v.home.Load(); w != nil {
					_, _, scale := w.paneStageSize(v)
					v.mu.Lock()
					if v.dipScale == 1 {
						v.dipScale = max(scale, 1)
					}
					v.mu.Unlock()
				}
				v.scheduleDisplayConfig(true)
			}
		}
	}
}

// close ends the viewer's stream as its tab closes: the keyboard grab, the
// media connection and its place among the open viewers. The session goes on.
func (v *viewer) close() {
	v.stopTyping()
	v.endGrab()
	v.home.Store(nil)
	v.app.mu.Lock()
	removed := v.app.viewers[v.tabKey()] == v
	if removed {
		delete(v.app.viewers, v.tabKey())
	}
	v.app.mu.Unlock()
	if removed {
		v.app.forgetMobileViewer(v.tabKey())
	}
	v.mu.Lock()
	v.clip.retire()
	conn := v.conn
	v.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// ensureSigs initializes the viewer's reactive signals on first use.
func (v *viewer) ensureSigs() {
	v.sigOnce.Do(func() {
		v.rev = ui.NewSignal[uint64](0)
		v.statsRev = ui.NewSignal[uint64](0)
		v.clipRev = ui.NewSignal[uint64](0)
		v.arrangeRev = ui.NewSignal[uint64](0)
		v.ptrSig = ui.NewSignal(hostPointer{})
		v.barOffSig = ui.NewSignal(ui.Point{})
		v.inHeadSig = ui.NewSignal(false)
		v.headWSig = ui.NewSignal[float32](0)
	})
}

// bump marks a structural or mode change on the viewer.
func (v *viewer) bump() {
	v.ensureSigs()
	bumpSignal(v.rev)
}

// bumpStats marks a stats/grab-dots change without rebuilding the viewer.
func (v *viewer) bumpStats() {
	v.ensureSigs()
	bumpSignal(v.statsRev)
}

// bumpClip marks a clipboard panel change without rebuilding the viewer.
func (v *viewer) bumpClip() {
	v.ensureSigs()
	bumpSignal(v.clipRev)
}

// bumpArrange marks a drag-to-arrange preview change without rebuilding the
// video stage behind the scrim.
func (v *viewer) bumpArrange() {
	v.ensureSigs()
	bumpSignal(v.arrangeRev)
}

// post runs fn on the main thread for the window holding this viewer (or via
// App.later when no native window is attached, as in headless tests).
func (v *viewer) post(fn func()) {
	if w := v.home.Load(); w != nil && w.win != nil {
		w.win.Update(fn)
		return
	}
	if v.app != nil {
		v.app.later(fn)
	}
}

// update runs fn on the main thread for the window the tab is in now and bumps
// the viewer's structural revision; nothing once the viewer closed.
func (v *viewer) update(fn func()) {
	v.post(func() {
		fn()
		v.bump()
	})
}

// updateStats runs fn on the main thread and bumps only statsRev.
func (v *viewer) updateStats(fn func()) {
	v.post(func() {
		fn()
		v.bumpStats()
	})
}

// updateFrame presents newly decoded video frames on the main thread: Bitmap.Update
// directly repaints its ui.Image node without rebuilding the UI tree; rev is
// bumped only when a first bitmap mounts, and statsRev only when 1 s stats roll.
func (v *viewer) updateFrame(statsRolled bool) {
	v.postFrame(v.post, statsRolled)
}

// postFrame schedules presentation through the owning window's dispatcher.
func (v *viewer) postFrame(post func(func()), statsRolled bool) {
	v.mu.Lock()
	v.frameStats = v.frameStats || statsRolled
	if v.framePosted {
		v.mu.Unlock()
		return
	}
	v.framePosted = true
	v.mu.Unlock()
	post(func() {
		// Re-arm before taking the ready slots so a concurrent decode can
		// always schedule another update, including the final still frame.
		v.mu.Lock()
		stats := v.frameStats
		v.framePosted, v.frameStats = false, false
		v.mu.Unlock()
		mounted := v.present()
		if mounted {
			v.bump()
		}
		if stats {
			v.bumpStats()
		}
	})
}

// Packets waiting for the video and the sound goroutines: a few frames,
// and about half a second of sound.
const (
	videoWaiting = 4
	soundWaiting = 50
)

// packetPool shares spare buffers between one reader and its decoders.
// Reuse the most recent one first: after an audio burst, cycling through
// every spare would eventually grow all of them to the largest video size.
type packetPool struct {
	mu    sync.Mutex
	spare [][]byte
	bytes int
}

// get returns a spare buffer, or nil (ReadPacket makes one).
func (p *packetPool) get() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := len(p.spare) - 1
	if i < 0 {
		return nil
	}
	b := p.spare[i]
	p.spare[i] = nil
	p.spare = p.spare[:i]
	p.bytes -= cap(b)
	return b
}

// put limits idle storage to one maximum-size packet in total, in addition
// to the slot limit. Packets still being read or decoded are never evicted.
func (p *packetPool) put(b []byte) {
	const slots = videoWaiting*(maxWatchDisplays+1) + soundWaiting + 8
	p.mu.Lock()
	defer p.mu.Unlock()
	if cap(b) == 0 || len(p.spare) >= slots || cap(b) > localapi.MaxPacket-p.bytes {
		return
	}
	p.spare = append(p.spare, b)
	p.bytes += cap(b)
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
		v.clip.retire()
		v.conn = nil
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
	v.pumpMedia(lib, conn)
}

// pumpMedia runs one media connection and joins its workers before the
// viewer can start the next connection. It owns and closes conn.
func (v *viewer) pumpMedia(lib *core.Lib, conn net.Conn) {
	v.mu.Lock()
	v.conn = conn
	v.pictureAt, v.heardAt, v.screenLost = time.Now(), time.Now(), false
	// The decode rate is measured again for the new connection.
	v.fpsLimit = 0
	v.hidden, v.hiddenSince = false, time.Time{}
	v.mu.Unlock()
	v.gate.restart()
	// Retire the previous connection's input before sending the initial
	// configuration. Input arriving during those writes is for this connection.
	v.drainOut()
	var wg sync.WaitGroup
	done := make(chan struct{})
	defer func() {
		close(done)
		conn.Close() // unblock a writer before waiting for it to leave v.out
		v.stopTyping()
		wg.Wait()
	}()
	keyRequest := keyFramePacket()
	_ = localapi.WritePacket(conn, keyRequest)
	// The host follows what the bar shows, also for a new session.
	for _, p := range v.choicePackets() {
		_ = localapi.WritePacket(conn, p)
	}
	// No old writer or watchdog may consume input or send controls after
	// the next connection takes over the viewer's queues.
	wg.Go(func() { v.writer(conn, done) })
	wg.Go(func() { v.watchdog(done, keyRequest) })
	pool := &packetPool{}
	video := make(chan []byte, videoWaiting)
	sound := make(chan []byte, soundWaiting)
	multiStreams := map[int]*displayStream{}
	wg.Go(func() { v.decodeVideo(lib, video, pool, keyRequest) })
	wg.Go(func() { v.playSound(lib, sound, pool) })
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
		wg.Go(func() { v.decodeStream(lib, ds, pool) })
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
					v.askKeyStream(ds)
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
				v.askKeyStream(ds)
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
					v.app.rememberDeviceDisplays(v.device, d)
					if v.maybeApplyDefaultProfile(d) {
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
				v.post(func() {
					v.ensureSigs()
					v.mu.Lock()
					v.pointer = ptr
					v.mu.Unlock()
					v.ptrSig.Set(ptr)
				})
			}
		case packetClipboard:
			v.clipPacketIn(p[1:])
		case packetStats:
			var s hostStats
			if json.Unmarshal(p[1:], &s) == nil {
				v.updateStats(func() {
					v.mu.Lock()
					v.host = s
					v.mu.Unlock()
				})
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
	// A missed refresh request does not invalidate the decoder's references.
	refresh bool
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

// viewerScreenLost reports whether the stream has gone without a new decoded
// picture for reconnectAfter. The timer starts with the connection and an
// existing bitmap does not refresh it because it may be stale.
func viewerScreenLost(now, pictureAt time.Time) bool {
	return now.Sub(pictureAt) >= reconnectAfter
}

// pass queues frame p unless it must be left out; a key frame on a full
// queue takes the place of the frames waiting there (whose buffers go back
// to pool).
// Returns: whether it was queued (the caller keeps it otherwise), and
// whether to ask the host for a key frame now.
func (g *videoGate) pass(p []byte, video chan []byte, pool *packetPool, now time.Time) (sent, ask bool) {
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
		if key {
			g.refresh = false
		}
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
	g.lost, g.refresh = false, false
	g.mu.Unlock()
	return true, false
}

// start queues stream description p unless it is the one passed last. On
// a full queue the frames waiting there give way to it (the new stream
// starts at a key frame); if any did, the gate waits for a key frame.
// Returns: whether it was queued (the caller keeps it otherwise), and
// whether to ask the host for a key frame now.
func (g *videoGate) start(p []byte, video chan []byte, pool *packetPool, now time.Time) (sent, ask bool) {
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

// restart starts a new media connection without inheriting a previous
// decoder's missing references or its key-frame request interval.
func (g *videoGate) restart() {
	g.mu.Lock()
	g.last = g.last[:0]
	g.lost, g.refresh, g.asked = false, false, time.Time{}
	g.mu.Unlock()
}

// retryStart allows the same description to reopen a failed decoder on
// this connection, retaining its rate limit and key-frame requirements.
func (g *videoGate) retryStart() {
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
func flush(p []byte, video chan []byte, pool *packetPool) (dropped int) {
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
	return (g.lost || g.refresh || need) && g.ask(now)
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

// request queues a key-frame request or remembers it for the watchdog.
// A key received before that retry also satisfies the request.
func (g *videoGate) request(out chan<- []byte, packet []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case out <- packet:
		g.refresh = false
	default:
		g.refresh = true
	}
}

// keyFramePacket builds the single-display refresh request.
func keyFramePacket() []byte {
	return append([]byte{packetControl}, `{"type":"key-frame"}`...)
}

// askKey requests a key frame for the single-display stream.
func (v *viewer) askKey(keyRequest []byte) {
	v.gate.request(v.out, keyRequest)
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
			if v.qualityPending {
				v.queueQualityLocked()
			}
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
			screenLost := viewerScreenLost(now, v.pictureAt)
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
			v.syncHidden(now, keyRequest, multi, streams)
			if multi {
				for _, ds := range streams {
					if ds.gate.again(false, now) {
						v.askKeyStream(ds)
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
func (v *viewer) decodeVideo(lib *core.Lib, video <-chan []byte, pool *packetPool, keyRequest []byte) {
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
				v.gate.retryStart()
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
			// Keep decoding dependencies while catching up. show decides
			// when the stream needs a visible picture despite a backlog.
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
				v.updateStats(func() {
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
func (v *viewer) playSound(lib *core.Lib, sound <-chan []byte, pool *packetPool) {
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
	lastVol := -1
	for p := range sound {
		v.mu.Lock()
		mute, vol := v.mute, v.volume
		v.mu.Unlock()
		if vol <= 0 || vol > 100 {
			vol = 100
		}
		switch {
		case mute && snd != nil:
			snd.close()
			snd = nil
			lastVol = -1
		case !mute && snd == nil:
			snd, _ = openSound(lib)
			if snd != nil {
				snd.setVolume(float64(vol) / 100.0)
				lastVol = vol
			}
		case !mute && snd != nil && vol != lastVol:
			snd.setVolume(float64(vol) / 100.0)
			lastVol = vol
		}
		if snd != nil && len(p) > 1 {
			snd.packet(p[1:])
		}
		pool.put(p)
	}
}

// skipScratch is passed to Decoder.Decode for Want::Skip frames so decoding
// behind never allocates a picture buffer.
var skipScratch [1]byte

// codecOutputsYUV reports whether a decoder for codec produces planar/NV12 YUV
// output that can satisfy core.WantNV12 directly. Raw RGBA placeholders and
// NanoKVM raw MJPEG decode straight to RGBA and must never request NV12.
func codecOutputsYUV(codec string) bool {
	switch codec {
	case "h264", "hevc", "vp9", "vp9-sw", "av1", "vp8":
		return true
	default:
		return false
	}
}

// wantsNV12 reports whether a frame of stream s shown at shrink factor fit
// should decode straight into tightly packed NV12 for GPU Bitmap.UpdateYUV.
func wantsNV12(s videoStart, fit int, behind bool) bool {
	return !behind && fit == 1 && !s.I444 && codecOutputsYUV(s.Codec) &&
		s.Width > 0 && s.Height > 0 && s.Width%2 == 0 && s.Height%2 == 0
}

// skipConversion saves pixel conversion while catching up, but only for
// 100 ms after this display last produced usable pixels. A steady one-frame
// backlog can otherwise keep the decoder busy without ever updating the UI.
func skipConversion(behind bool, readyAt time.Time) bool {
	return behind && !readyAt.IsZero() && time.Since(readyAt) < 100*time.Millisecond
}

// begin prepares the viewer state for a new stream, at once on the video
// goroutine; RGBA or NV12 slot buffers are allocated lazily on first decode so
// YUV streams never allocate unused full-size RGBA images.
func (v *viewer) begin(s videoStart) {
	v.mu.Lock()
	v.start = s
	v.imgs = [3]*image.RGBA{}
	if !codecOutputsYUV(s.Codec) || s.I444 {
		v.nv12s = [3][]byte{}
	} else if v.shown >= 0 {
		// UpdateYUV borrows these planes until the next bitmap update.
		v.nv12s[v.shown] = nil
	}
	v.readyAt = time.Time{}
	v.slotNV12 = [3]bool{}
	v.nv12Mode, v.shown, v.ready, v.decoder = false, -1, -1, codecImpl{}
	v.streamBegan, v.firstFrameMS = time.Now(), 0
	v.lastPresentAt = time.Time{}
	v.mu.Unlock()
	v.whole = nil
	v.setState("")
}

// show decodes one frame into the picture neither shown nor waiting, which
// becomes the waiting one, and has the main thread show the newest one
// waiting: decoding never waits for drawing, and a picture not drawn yet
// gives way to a newer one. Frames the decoder holds show nothing, and a
// frame with more waiting behind it (behind) can skip conversion briefly.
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
	start := v.start
	sw, sh := start.Width, start.Height
	behind = skipConversion(behind, v.readyAt)
	useNV12 := wantsNV12(start, f, behind)
	var nv12Buf []byte
	var pic *image.RGBA
	switch {
	case behind:
		// Skip conversion completely without touching slot buffers.
	case useNV12:
		need := sw * sh * 3 / 2
		if cap(v.nv12s[free]) < need {
			v.nv12s[free] = make([]byte, need)
		} else {
			v.nv12s[free] = v.nv12s[free][:need]
		}
		v.imgs[free] = nil
		nv12Buf = v.nv12s[free]
	case sw > 0 && sh > 0:
		pw, ph := shrunk(sw, f), shrunk(sh, f)
		pic = v.imgs[free]
		if pic == nil || pic.Rect.Dx() != pw || pic.Rect.Dy() != ph {
			pic = image.NewRGBA(image.Rect(0, 0, pw, ph))
			v.imgs[free] = pic
		}
		v.nv12s[free] = nil
	}
	v.bytes += len(data)
	fpsCap := v.fpsCap
	hidden := v.hidden
	v.mu.Unlock()
	if !behind && !useNV12 && pic == nil {
		return nil
	}
	var (
		outBuf []byte
		into   *image.RGBA
		want   core.Want
	)
	switch {
	case behind:
		outBuf, want = skipScratch[:], core.Skip
	case useNV12:
		outBuf, want = nv12Buf, core.WantNV12
	default:
		into, want = pic, core.Full
		switch {
		case f > 2:
			hw, hh := shrunk(sw, 2), shrunk(sh, 2)
			if v.whole == nil || v.whole.Rect.Dx() != hw || v.whole.Rect.Dy() != hh {
				v.whole = image.NewRGBA(image.Rect(0, 0, hw, hh))
			}
			into, want = v.whole, core.Half
		case f == 2:
			want = core.Half
		}
		outBuf = into.Pix
	}
	began := time.Now()
	w, h, ok, err := dec.Decode(data, outBuf, want)
	switch {
	case err != nil:
		return err
	case !ok:
		return nil
	case w != sw || h != sh:
		return fmt.Errorf("a %d×%d picture in a %d×%d stream", w, h, sw, sh)
	}
	if !behind && !useNV12 && want == core.Half && f > 2 {
		v.sums = shrinkInto(pic, into, f/2, v.sums)
	}
	decoded := time.Now()
	var (
		limit   int
		changed bool
	)
	if !hidden {
		limit, changed = v.rate.add(decoded.Sub(began), decoded, capOf(fpsCap))
	}
	v.mu.Lock()
	v.frames++
	v.decoding += decoded.Sub(began)
	if !behind {
		v.pictureAt = decoded
		v.decodeFailed = false
		v.slotNV12[free] = useNV12
		if useNV12 {
			v.nv12Mode = true
			v.nv12Sizes[free] = [2]int{w, h}
		} else {
			v.nv12Mode = false
		}
		v.ready, v.readyAt = free, decoded
	}
	statsRolled := false
	if el := decoded.Sub(v.counted); el >= time.Second {
		v.fps = float64(v.frames) / el.Seconds()
		v.presentedFPS = float64(v.drawn) / el.Seconds()
		v.kbps = float64(v.bytes) * 8 / 1000 / el.Seconds()
		v.decodeMS = v.decoding.Seconds() * 1000 / float64(max(v.frames, 1))
		v.waitDrawMS = v.waitingDraw.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.commitMS = v.committing.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.drawMS = v.drawing.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.frames, v.drawn, v.bytes, v.counted = 0, 0, 0, decoded
		v.decoding, v.waitingDraw, v.committing, v.drawing = 0, 0, 0, 0
		statsRolled = true
	}
	if changed {
		v.fpsLimit = limit
	}
	v.mu.Unlock()
	if changed {
		v.sendQuality()
	}
	if !behind && v.seen(decoded) {
		v.updateFrame(statsRolled)
	} else if statsRolled {
		v.updateStats(func() {})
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

// Background tab throttling: a desktop tab hidden for backgroundAfter drops
// its requested frame rate to backgroundFPS to save host encoding and network
// bandwidth, restoring its full cap and requesting a fresh key frame as soon
// as it is shown again.
const (
	backgroundAfter = 2 * time.Second
	backgroundFPS   = 2
)

// syncHidden throttles a desktop tab that has been off-screen for at least
// backgroundAfter, and restores it as soon as it becomes visible again.
func (v *viewer) syncHidden(now time.Time, keyRequest []byte, multi bool, streams []*displayStream) {
	if runtime.GOOS == "android" || v.own || v.home.Load() == nil {
		return
	}
	visible := v.seen(now)
	var sendQual, askKey bool
	v.mu.Lock()
	if visible {
		v.hiddenSince = time.Time{}
		if v.hidden {
			v.hidden = false
			sendQual, askKey = true, true
		}
	} else {
		if v.hiddenSince.IsZero() {
			v.hiddenSince = now
		} else if !v.hidden && now.Sub(v.hiddenSince) >= backgroundAfter {
			v.hidden = true
			sendQual = true
		}
	}
	v.mu.Unlock()
	if sendQual {
		v.sendQuality()
	}
	if askKey {
		if multi {
			for _, ds := range streams {
				v.askKeyStream(ds)
			}
		} else {
			v.askKey(keyRequest)
		}
	}
}

// restoreIfHidden wakes a throttled background tab on its first visible build
// so full frame rate and a fresh key frame resume without waiting for watchdog.
func (v *viewer) restoreIfHidden() {
	v.mu.Lock()
	if !v.hidden {
		v.hiddenSince = time.Time{}
		v.mu.Unlock()
		return
	}
	v.hidden = false
	v.hiddenSince = time.Time{}
	multi := len(v.watched) >= 2
	var streams []*displayStream
	if multi {
		for _, ds := range v.streams {
			streams = append(streams, ds)
		}
	}
	v.mu.Unlock()
	v.sendQuality()
	if multi {
		for _, ds := range streams {
			v.askKeyStream(ds)
		}
	} else {
		v.askKey(keyFramePacket())
	}
}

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
// Returns: true if a single-display or multi-display bitmap was created for
// the first time (requiring the retained view to mount its ui.Image).
// Notes: on the main thread.
func (v *viewer) present() bool {
	mounted := false
	v.mu.Lock()
	var multi []*displayStream
	for _, ds := range v.streams {
		multi = append(multi, ds)
	}
	if v.ready >= 0 {
		useNV12 := v.slotNV12[v.ready] || (v.nv12Mode && v.imgs[v.ready] == nil)
		startPresent := time.Now()
		waitDur := time.Duration(0)
		if !v.readyAt.IsZero() {
			waitDur = startPresent.Sub(v.readyAt)
		}
		updated := false
		if useNV12 {
			buf := v.nv12s[v.ready]
			sz := v.nv12Sizes[v.ready]
			w, h := sz[0], sz[1]
			if w > 0 && h > 0 && len(buf) >= w*h*3/2 {
				if v.bm == nil {
					v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
					mounted = true
				}
				v.bm.UpdateYUV(&ui.YUVImage{
					Format:  ui.NV12,
					Width:   w,
					Height:  h,
					Planes:  [3][]byte{buf[:w*h], buf[w*h : w*h*3/2]},
					Strides: [3]int{w, w},
					Matrix:  ui.BT601,
				})
				updated = true
			}
		} else if v.imgs[v.ready] != nil {
			img := v.imgs[v.ready]
			if v.bm == nil {
				v.bm = ui.NewBitmap(img)
				mounted = true
			} else {
				v.bm.Update(img)
			}
			updated = true
		}
		if updated {
			donePresent := time.Now()
			commitDur := donePresent.Sub(startPresent)
			v.waitingDraw += waitDur
			v.committing += commitDur
			v.drawing += waitDur + commitDur
			v.drawn++
			if v.firstFrameMS == 0 && !v.streamBegan.IsZero() {
				v.firstFrameMS = donePresent.Sub(v.streamBegan).Milliseconds()
			}
			// Track inter-present gaps while the host is actively streaming
			// (ignore still screens where host.Frames == 0).
			if !v.lastPresentAt.IsZero() && v.host.Frames > 2 {
				if gap := donePresent.Sub(v.lastPresentAt).Milliseconds(); gap > 0 {
					if gap > v.maxGapMS {
						v.maxGapMS = gap
					}
					if gap > 200 {
						v.stalls200++
					}
				}
			}
			v.lastPresentAt = donePresent
			v.shown, v.ready = v.ready, -1
		}
	}
	v.mu.Unlock()
	for _, ds := range multi {
		if ds.present() {
			mounted = true
		}
	}
	return mounted
}

// setFit sets how many times smaller the picture shows (fit). A picture
// that shows larger than the last one was made asks the host for a key
// frame, which brings its pixels back at once, on a still screen too.
func (v *viewer) setFit(f int) {
	if old := v.fit.Swap(int32(f)); int32(f) < old && old > 1 {
		v.askKey(keyFramePacket())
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
func (v *viewer) view() {
	v.ensureSigs()
	v.builtAt.Store(time.Now().UnixNano())
	v.restoreIfHidden()
	v.present() // a picture that came while the tab was not redrawn (show)

	isPicturing := func() bool {
		v.rev.Get()
		return v.picturing()
	}
	ui.DynamicOn(isPicturing, func(pic bool) {
		if !pic {
			// No picture, no keys: the grab ends with the connection.
			v.syncGrab(false)
			v.connectPanel()
			return
		}
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#000000")), style.Align(style.Stretch)).Children(func() {
			// The toolbar floats over the picture, the panels beside it.
			stage := ui.Row().Key("stage").Style(style.Grow(1), style.MinWidth(0), style.Align(style.Stretch))
			stageSize := stage.Size()
			stage.Children(func() {
				picKey := func() string {
					v.rev.Get()
					v.mu.Lock()
					defer v.mu.Unlock()
					if len(v.watched) >= 2 {
						if v.original {
							return "multi:orig:" + v.state
						}
						return "multi:fit:" + v.state
					}
					if v.state != "" {
						return "state:" + v.state
					}
					if v.bm == nil || v.start.Placeholder != "" {
						return "wait:" + v.start.Placeholder
					}
					if v.original {
						return fmt.Sprintf("orig:%dx%d", v.start.Width, v.start.Height)
					}
					return fmt.Sprintf("fit:%dx%d", v.start.Width, v.start.Height)
				}
				ui.DynamicOn(picKey, func(string) {
					v.mu.Lock()
					bm, state, start, original := v.bm, v.state, v.start, v.original
					multiActive := len(v.watched) >= 2
					v.mu.Unlock()
					switch {
					case multiActive:
						v.multiPicture(state, original)
					case original && state == "" && bm != nil:
						v.originalPicture(bm, start)
					default:
						v.picture(bm, state, start)
					}
				})
				// Docked in the header or in the pane's top tab, it does not float.
				ui.Show(func() bool { return !v.inHeadSig.Get() && !inTab(v) }, func() {
					v.toolbar(stageSize)
				})
				ui.Show(func() bool {
					v.rev.Get()
					return v.isPointerLocked()
				}, func() {
					ui.Row().Key("pointer-lock-hint").Style(
						style.Position(style.Absolute),
						style.Top(func() float32 {
							if !v.inHeadSig.Get() && !inTab(v) {
								return 52
							}
							return 12
						}),
						style.Left(0), style.Right(0), style.Justify(style.Center),
					).PassThrough(true).Children(func() {
						notice(func() {
							ui.Icon(barPointer).Style(style.Width(14), style.Height(14), style.TextColor(style.Hex("#ffffff")), style.NoShrink(true))
							ui.Text(func() string {
								if v.app != nil {
									v.app.ensureSigs()
									v.app.prefsRev.Get()
								}
								return L.ViewerPointerLockExitHint(v.releaseKeysLabel(runtime.GOOS))
							}).Style(style.FontSize(sizeSmall), style.TextColor(style.Hex("#ffffff")), style.SingleLine(true))
						})
					})
				})
				v.clipNote.view()
				v.typer.view("viewer-typing", v.statsRev, v.stopTyping)
				ui.Show(func() bool {
					v.rev.Get()
					v.mu.Lock()
					open := v.arrangeOpen
					v.mu.Unlock()
					return open
				}, func() {
					v.arrangeOverlay()
				})
			})
			ui.Show(func() bool {
				v.rev.Get()
				v.clipRev.Get()
				v.mu.Lock()
				withClip := v.clip.may && v.clip.shown
				v.mu.Unlock()
				return withClip
			}, func() {
				v.clipPanel()
			})
		})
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
	if b.connected {
		b.routeKind = v.phase.RouteKind
		if v.phase.Route != nil {
			b.route = *v.phase.Route
		}
	}
	v.mu.Unlock()
	b.showPtr = v.app == nil || v.app.showPointer()
	if v.app != nil {
		b.path = v.app.pathTo(v.device)
	}
	return b, actions, control
}

// ensureBarSigs satisfies headToolbarTab.
func (v *viewer) ensureBarSigs() { v.ensureSigs() }

// barSignals satisfies headToolbarTab.
func (v *viewer) barSignals() (*ui.Signal[bool], *ui.Signal[float32], *ui.Signal[uint64]) {
	v.ensureSigs()
	return v.inHeadSig, v.headWSig, v.rev
}

// barInHead decides whether the toolbar goes into the pane's header, in
// the middle of its empty part (doc/en-us/gui.md, "Connections"): it stays
// there while the empty middle container leaves at least barDragRoom on each
// side of it to move the window by, and enters once that container also has
// barHeadSlack to spare. Only while the picture shows.
// Inputs: empty is the full width of the header's middle container (invariant
// whether the toolbar is docked or floating).
// Notes: call on the main thread, as the header lays out (inHead, headW).
func (v *viewer) barInHead(empty float32) bool {
	v.inHead = barStays(v.picturing(), v.inHead, empty, v.headW, v.barW)
	return v.inHead
}

// recordHeadW remembers the widest the toolbar has been in the header or top
// tab without firing signals, returning true if headW grew.
func (v *viewer) recordHeadW(w float32) bool {
	if w <= v.headW {
		return false
	}
	v.headW = w
	return true
}

// holdInHead keeps the toolbar meant for the header while its controls are
// in the pane's top tab, so that it comes back to the header, not floating.
func (v *viewer) holdInHead() { v.inHead = true }

// barStays is barInHead's rule for the desktop, Remote Desktop and VNC
// toolbars alike.
// Inputs: picturing, whether the picture shows; inHead, the last answer;
// empty, the whole width of the header's middle container; headW, the widest
// the toolbar has been in the header or top tab (0 before it was measured
// there); barW, the floating toolbar's width.
func barStays(picturing, inHead bool, empty, headW, barW float32) bool {
	if !picturing {
		return false
	}
	want := headW
	if want == 0 {
		want = barW
	}
	slack := barHeadSlack
	if inHead {
		slack = 0
	}
	return want > 0 && empty >= want+2*barDragRoom+slack
}

// headBar is the toolbar in the pane's header: its menus, toggles and the
// path, without the grip and the fold, which only the floating toolbar has
// (it moves along the picture, and folds over it).
// Notes: call on the main thread, as the header builds; its width is tracked
// by viewerWindow.measureHeadBar.
func (v *viewer) headBar() {
	v.ensureSigs()
	ui.Row().Key("head-bar").Style(style.NoShrink(true), style.Align(style.Center), style.Gap(barToolGap)).Children(func() {
		ui.Toolbar(func() { v.barControls() }).Label(L.ViewerToolbar()).Style(style.NoShrink(true), style.Padding(0))
		v.pathChip()
		sessionMenu(v.app, v, false)
	})
}

// connectPanel is the tab before and after the picture: connecting,
// waiting for the device's user (or its password), why it ended, and
// Reconnect.
func (v *viewer) connectPanel() {
	v.ensureSigs()
	if v.own {
		ui.Dynamic(func() {
			v.rev.Get()
			v.mu.Lock()
			phase := v.phase
			v.mu.Unlock()
			v.ownPanel(phase)
		})
		return
	}
	pwSig := syncedSignal(func() string {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.password
	}, v.rev)
	remSig := syncedSignal(func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.remember
	}, v.rev)
	phaseKind := func() string {
		v.rev.Get()
		v.mu.Lock()
		st, note := v.phase.State, v.state
		v.mu.Unlock()
		if st == "" && note != "" {
			return "ended"
		}
		switch st {
		case "", "connecting", "reconnecting":
			return "connecting"
		case "confirming":
			return "confirming"
		default:
			return "ended"
		}
	}
	doSubmit := func() {
		pw, rem := pwSig.Peek(), remSig.Peek()
		if phaseKind() == "confirming" && pw == "" {
			return
		}
		v.redial(pw, rem)
	}
	body := func() {
		homeCard("connect-panel-"+v.tabKey()).Style(style.Width(style.Fill), style.MaxWidth(connectPanelW)).Children(func() {
			ui.Dynamic(func() {
				v.rev.Get()
				v.mu.Lock()
				phase, note := v.phase, v.state
				v.mu.Unlock()
				var behind helperGap
				if v.app != nil {
					behind = v.app.outdatedHelper()
				}
				ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
					deviceAvatar(phase.Peer)
					ui.Text(v.title).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
				})
				if phase.State == "" && note == "" {
					phase.State = "connecting"
				}
				switch phase.State {
				case "connecting", "reconnecting":
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						busyMark(sessionState(phase, behind), busySize)
						ui.Text(sessionState(phase, behind)).Style(style.TextColor(style.Palette.TextMuted))
					})
				case "confirming":
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						busyMark(L.SessionConfirmingThere(), busySize)
						ui.Text(L.SessionConfirmingThere()).Style(style.TextColor(style.Palette.TextMuted))
					})
				default:
					text := note
					if text == "" {
						text = sessionState(phase, behind)
					}
					ui.Text(text).Style(toneTextColor(style.Palette.Danger))
					// A network that lists the host yet carried none of its
					// connections (doc/en-us/networking.md, "One-way routes"):
					// its user may restart it, and the viewer dials again.
					if id := phase.RestartNetwork; phase.State == "failed" && id != "" && v.app != nil {
						ui.Text(L.ViewerRestartNetworkHint(v.app.networkLabel(id))).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
						ui.Button(L.ViewerRestartNetwork()).Key("restart-network").OnClick(func() {
							v.app.changeNetworks(localapi.Request{Type: localapi.RequestNetworkRestart, Profile: &localapi.NetworkChange{ID: id}}, doSubmit)
						})
					}
				}
			})
			ui.Show(func() bool {
				k := phaseKind()
				return k == "confirming" || k == "ended"
			}, func() {
				ui.Text(func() string {
					if phaseKind() == "ended" {
						return L.ViewerPasswordAgain()
					}
					return L.ViewerPasswordHint()
				}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(pwSig).Password(true).OnSubmit(func() {
						if pwSig.Peek() != "" {
							doSubmit()
						}
					}).Key("tab-pw").Style(style.Grow(1)).OnChange(func() {
						pw := pwSig.Peek()
						v.mu.Lock()
						v.password = pw
						v.mu.Unlock()
					})
					ui.PrimaryButton(func() string {
						if phaseKind() == "ended" && pwSig.Get() == "" {
							return L.ViewerReconnect()
						}
						return L.ActionConnect()
					}).Key("tab-go").Disabled(func() bool {
						return phaseKind() == "confirming" && pwSig.Get() == ""
					}).OnClick(doSubmit)
				})
				labelled(func() {
					ui.Switch(remSig, "").Key("tab-remember").Label(L.ConnectRemember()).OnChange(func() {
						rem := remSig.Peek()
						v.mu.Lock()
						v.remember = rem
						v.mu.Unlock()
					})
				}, L.ConnectRemember())
			})
		})
	}
	if v.app != nil && v.app.mobile != nil {
		ui.ScrollView().Key("mob-conn-scroll-"+v.tabKey()).Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Palette.Background), style.Padding(20, paneMargin*2)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Align(style.Center)).Children(body)
		})
		return
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Palette.Background), style.Align(style.Center), style.Justify(style.Center), style.Padding(0, paneMargin*2)).Children(body)
}

// watchPictureGrab keeps the viewer's keyboard grab and picture focus in step
// with pointer hover, overlays (covered), arrangement editor, and window focus.
func (v *viewer) watchPictureGrab(img ui.Element, imgHovered *ui.Signal[bool]) {
	ui.WatchFunc(func() uint64 {
		r := v.rev.Get() + v.statsRev.Get()
		if v.app != nil {
			v.app.ensureSigs()
			r += v.app.uiRev.Get() + v.app.prefsRev.Get()
		}
		if w := v.home.Load(); w != nil {
			w.ensureSigs()
			r += w.focusRev.Get() + w.rev.Get()
		}
		if imgHovered.Get() {
			r++
		}
		return r
	}, func(_, _ uint64) {
		w := v.home.Load()
		inPane := v.inPane()
		covered := v.app != nil && v.app.covered()
		v.mu.Lock()
		arrangeOpen := v.arrangeOpen
		wantFocus := v.wantFocus
		v.wantFocus = false
		v.mu.Unlock()
		v.syncGrab(inPane && !covered && !arrangeOpen)
		pointerKeys(img, inPane || wantFocus, imgHovered.Peek() && w == nil, covered || arrangeOpen)
	}, nil)
	ui.OnCleanup(func() { v.syncGrab(false) })
}

// picture is the host's screen scaled to fit, with the host's pointer
// marked on it, or why it does not show.
func (v *viewer) picture(bm *ui.Bitmap, state string, start videoStart) {
	c := ui.Current()
	area := ui.Column().Key("picture-area").Style(style.Grow(1), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center))
	areaSize := area.Size()
	area.Children(func() {
		switch {
		case state != "":
			v.syncGrab(false)
			ui.Text(state).Style(style.TextColor(style.Hex("#ffffff")))
		// No picture yet, or the host's placeholder: what is happening
		// there, not the placeholder's colour bars.
		case bm == nil || start.Placeholder != "":
			v.syncGrab(false)
			ui.Dynamic(func() {
				v.rev.Get()
				v.statsRev.Get()
				v.mu.Lock()
				asleep, hostVideo, screenLost := v.asleep, v.host.Video, v.screenLost
				v.mu.Unlock()
				waiting, retrying := viewerWaitText(hostVideo, start.Placeholder)
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if retrying {
						busyMarkIn(waiting, busySize, style.Hex("#ffffff"))
					}
					ui.Text(waiting).Style(style.TextColor(style.Hex("#ffffff")))
				})
				if asleep {
					v.wakeOffer(hostVideo == "")
				}
				// A host that will not try again, or no picture of its screen
				// for a while: connecting again opens a fresh session there, as
				// Reconnect after an end does (closing and opening the pane did).
				if !retrying || screenLost {
					ui.Button(L.ViewerReconnect()).Key("reconnect").Style(style.Margin(gap, 0, 0, 0)).OnClick(func() {
						v.mu.Lock()
						remember := v.remember
						v.mu.Unlock()
						v.redial("", remember)
					})
				}
			})
		default:
			// The picture takes text: macOS turns keys into text only for an
			// element that does, and Legacy mode sends letters as that text
			// (regression: no key reached a Mac's host from a Mac). The
			// controller's input method stays off in it, in every mode: keys
			// type the layout's characters and nothing composes here (the
			// host's own input method composes, if it has one); it comes
			// back as the picture loses the focus.
			imgHovered := ui.NewSignal(false)
			img := ui.Image(bm).Fit(ui.Contain).Key("picture").Style(style.Grow(1), style.Width(style.Fill)).
				OnHover(imgHovered.Set).Ref(&v.pic).
				DrawOver(func(p *ui.Painter, r ui.Rect) {
					// How much smaller it shows, for the decoder to make it
					// that small (show); DrawOver runs after ui.Image paints
					// its bitmap instead of replacing its draw callback.
					v.setFit(shrinkFor(r, p.Scale(), start.Width, start.Height))
					v.observeScale(p.Scale())
				})
			bindRemoteInput(img, v.sendInput)
			imgSize := img.Size()
			ui.Watch(func() [2]ui.Size {
				return [2]ui.Size{imgSize.Get(), c.Size().Get()}
			}, func([2]ui.Size, [2]ui.Size) {
				box := img.LayoutBounds()
				v.mu.Lock()
				v.box = box
				v.mu.Unlock()
				v.scheduleDisplayConfig(false)
			})
			v.watchPictureGrab(img, imgHovered)

			// Reactive remote pointer ring: moves without rebuilding the picture.
			ptrPos := func() (float32, float32, bool) {
				ptr := v.ptrSig.Get()
				if v.app != nil {
					v.app.ensureSigs()
					v.app.prefsRev.Get()
					if !v.app.showPointer() {
						return 0, 0, false
					}
				}
				if !ptr.Visible {
					return 0, 0, false
				}
				_ = imgSize.Get()
				_ = areaSize.Get()
				box := img.LayoutBounds()
				at := area.LayoutBounds()
				ox, oy, w, h := pictureBox(box, start.Width, start.Height)
				if w <= 0 {
					return 0, 0, false
				}
				return box.X - at.X + ox + ptr.X*w, box.Y - at.Y + oy + ptr.Y*h, true
			}
			pointerRingDynamic(ptrPos)

			// The picture shown is old while the host sends frames that
			// do not reach it: said over it until a new one comes.
			ui.Dynamic(func() {
				v.rev.Get()
				v.statsRev.Get()
				if v.app != nil {
					v.app.ensureSigs()
					v.app.uiRev.Get()
					v.app.statusRev.Get()
				}
				v.mu.Lock()
				recovering, asleep, hostVideo := v.recovering, v.asleep, v.host.Video
				v.mu.Unlock()
				if recovering {
					ui.Column().Key("recovering").Style(style.Position(style.Absolute), style.Bottom(noticeBottom), style.Left(0), style.Right(0), style.Align(style.Center)).PassThrough(true).Children(func() {
						notice(func() {
							busyMarkIn(L.ViewerRecovering(), busySize, style.Hex("#ffffff"))
							ui.Text(L.ViewerRecovering()).Style(style.TextColor(style.Hex("#ffffff")))
							if asleep {
								v.wakeOffer(hostVideo == "")
							}
						})
					})
				} else if v.offersDirect() {
					v.directOffer()
				}
			})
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
	v.mu.Lock()
	mesh := v.phase.State == "connected" && (v.phase.RouteKind == "kyokai" || v.phase.RouteKind == "" && (v.phase.Route == nil || *v.phase.Route == ""))
	v.mu.Unlock()
	if !mesh || path.Path != "relay" || !path.LAN {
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
func (v *viewer) directOffer() {
	ui.Column().Key("direct-offer").Style(style.Position(style.Absolute), style.Bottom(noticeBottom), style.Left(0), style.Right(0), style.Align(style.Center)).PassThrough(true).Children(func() {
		notice(func() {
			ui.Column().Style(style.Gap(2), style.Shrink(1)).Children(func() {
				ui.Text(L.ViewerDirectOffer()).Style(style.TextColor(style.Hex("#ffffff")))
				if runtime.GOOS == "windows" {
					ui.Text(L.ViewerDirectFirewall()).Style(style.FontSize(sizeSmall), style.TextColor(style.RGBA(255, 255, 255, 0.7)))
				}
			})
			ui.Button(L.ViewerDirectConnect()).Key("direct-on").OnClick(func() {
				v.app.setDirect(true)
			})
			ui.Button(L.ViewerDirectLater()).Key("direct-later").OnClick(func() {
				v.directLater = true
				v.bump()
			})
		})
	})
}

// notice is a dark rounded strip of text over the viewer's picture.
func notice(children func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(6, 12), style.Radius(barRadius), style.Background(style.RGBA(0, 0, 0, 0.7))).Children(children)
}

// wakeOffer offers to wake the host's screen, for a session that may
// control input: the host's wake action, which its engine turns into a
// Shift press and release for a host without it. `guess`: the host does
// not say whether its display is off (0.5.2 and older), so the offer says
// it may be asleep.
func (v *viewer) wakeOffer(guess bool) {
	ui.Row().Key("wake").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		if guess {
			ui.Text(L.ViewerAsleep()).Style(style.TextColor(style.Hex("#ffffff")))
		}
		ui.Button(L.ViewerWake()).Key("wake-it").OnClick(func() {
			v.sendControl(map[string]any{"type": "action", "action": "wake"})
		})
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

// originalPicture is the host's screen at one controller pixel per host
// pixel with High-DPI (Retina) on, one point per pixel with it off
// (originalDisplayPoints): scrolled in both directions when it is larger
// than the area (the scroll bars' thumbs move it; the wheel goes to the host
// while this session controls it), centred on black when it is smaller. The
// pointer ring scrolls with it.
func (v *viewer) originalPicture(bm *ui.Bitmap, start videoStart) {
	c := ui.Current()
	v.setFit(1) // every pixel shows
	w, h := v.originalSize(start)
	scroll := ui.ScrollView().Style(style.Overflow(style.ScrollBoth), style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Key("picture-scroll")
	scrollSize := scroll.Size()
	scroll.Children(func() {
		ui.Column().Style(
			style.MinWidth(func() float32 { return scrollSize.Get().Width }),
			style.MinHeight(func() float32 { return scrollSize.Get().Height }),
			style.Align(style.Center), style.Justify(style.Center),
		).Children(func() {
			ui.Column().Key("picture-box").Style(style.Width(w), style.Height(h), style.NoShrink(true)).Children(func() {
				// It takes text and keys as the fitted picture does, its
				// input method off too.
				imgHovered := ui.NewSignal(false)
				img := ui.Image(bm).Key("picture").Style(style.Width(w), style.Height(h)).
					OnHover(imgHovered.Set).Ref(&v.pic).
					DrawOver(func(p *ui.Painter, _ ui.Rect) { v.observeScale(p.Scale()) })
				bindRemoteInput(img, v.sendInput)
				imgSize := img.Size()
				ui.Watch(func() [3]ui.Size {
					return [3]ui.Size{imgSize.Get(), scrollSize.Get(), c.Size().Get()}
				}, func([3]ui.Size, [3]ui.Size) {
					box := img.LayoutBounds()
					v.mu.Lock()
					v.box = box
					v.mu.Unlock()
					v.scheduleDisplayConfig(false)
				})
				v.watchPictureGrab(img, imgHovered)
				pointerRingDynamic(func() (float32, float32, bool) {
					ptr := v.ptrSig.Get()
					if v.app != nil {
						v.app.ensureSigs()
						v.app.prefsRev.Get()
						if !v.app.showPointer() {
							return 0, 0, false
						}
					}
					if !ptr.Visible {
						return 0, 0, false
					}
					return ptr.X * w, ptr.Y * h, true
				})
			})
		})
	})
}

// originalSize is the size in DIPs Original size gives the stream's picture
// (originalDisplayPoints at the observed scale).
// Notes: regression: it took the stream's pixels as DIPs, so a Retina
// controller drew each host pixel as 2×2 of its own.
func (v *viewer) originalSize(start videoStart) (float32, float32) {
	v.mu.Lock()
	dip, noHiDPI := v.dipScale, v.disableHiDPI
	v.mu.Unlock()
	return originalDisplayPoints(start.Width, start.Height, dip, noHiDPI)
}

// pointerRingDynamic marks the host's pointer reactively at the coordinates
// pos returns (hidden when !ok). It lets the pointer through so it never
// takes a click.
func pointerRingDynamic(pos func() (x, y float32, ok bool)) {
	ui.Column().Key("pointer").Style(
		style.Position(style.Absolute),
		style.Left(func() float32 { x, _, _ := pos(); return x - pointerR }),
		style.Top(func() float32 { _, y, _ := pos(); return y - pointerR }),
		style.Width(2*pointerR), style.Height(2*pointerR), style.Radius(pointerR),
		style.Background(style.Hex("#ffffff").Alpha(0.85)),
		style.BorderWidth(2), style.BorderColor(style.Hex("#000000")),
	).Hidden(func() bool { _, _, ok := pos(); return !ok }).PassThrough(true)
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
	// routeKind classifies the session's active transport provenance
	// ("kyokai", "assistant-easytier", "assistant-tailscale", "direct").
	routeKind string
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
			if p := d.KyokaiPath; p != nil {
				return localapi.NetworkDevice{DeviceID: device, Source: "kyokai", Path: p.Path, LatencyMS: p.LatencyMS, LAN: p.LAN}
			}
			if d.Source == "assistant" || d.Source == "lan" {
				continue
			}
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
func (v *viewer) toolbar(stageSize ui.Reader[ui.Size]) {
	v.ensureSigs()
	barWSig := ui.NewSignal(v.barW)
	dragging := ui.NewSignal(false)
	type barGeom struct {
		sw, bw float32
		folded bool
	}
	barKey := func() barGeom {
		v.rev.Get()
		v.mu.Lock()
		folded := v.folded
		v.mu.Unlock()
		return barGeom{sw: stageSize.Get().Width, bw: barWSig.Get(), folded: folded}
	}
	ui.Watch(barKey, func(g, _ barGeom) {
		if dragging.Peek() {
			return
		}
		at := float32(0)
		if v.app != nil {
			at = v.app.toolbarAt()
		}
		free := max(g.sw-g.bw-2*barMargin, 0)
		v.barOffSig.Set(ui.Point{X: at * free})
	})
	ui.Row().Key("bar-lane").Style(style.Position(style.Absolute), style.Top(barTop), style.Left(0), style.Right(0), style.Justify(style.Center)).PassThrough(true).Children(func() {
		ui.DynamicOn(barKey, func(g barGeom) {
			stageW, barW, folded := g.sw, g.bw, g.folded
			free := max(stageW-barW-2*barMargin, 0)
			barEl := ui.Row().Key("bar").Style(
				style.Align(style.Center), style.Gap(2), style.Padding(2, 6), style.Radius(barRadius),
				style.Background(style.Palette.Surface),
				style.BorderWidth(1), style.BorderColor(style.Palette.Border),
				style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 10, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
				style.MaxWidth(max(stageW-2*barMargin, 0)),
			).Draggable(v.barOffSig, ui.DraggableOptions{
				Axis:     style.Horizontal,
				Bounds:   &ui.Rect{X: -free / 2, W: free},
				Rigid:    true,
				Dragging: dragging,
				OnSettle: func(pt ui.Point) {
					if free > 0 && v.app != nil {
						v.app.setToolbarAt(min(max(pt.X/free, -0.5), 0.5))
					}
				},
			})
			sz := barEl.Size()
			ui.Watch(sz.Get, func(s ui.Size, _ ui.Size) {
				if s.Width > 0 && s.Width != v.barW {
					v.barW = s.Width
					barWSig.Set(s.Width)
					if v.headW == 0 {
						v.headWSig.Set(s.Width)
					}
				}
			})
			barEl.Children(func() {
				ui.Icon(barGrip).Style(style.Width(barIconSize), style.Height(barIconSize), style.TextColor(style.Palette.TextMuted), style.Cursor(style.CursorGrab)).Tooltip(L.ViewerMoveBar())
				if !folded {
					ui.Toolbar(func() { v.barControls() }).Label(L.ViewerToolbar()).Style(style.Shrink(1), style.MinWidth(0), style.Padding(0))
					v.pathChip()
					sessionMenu(v.app, v, false)
					flatButton("bar-fold", barFold, L.ViewerHideBar()).OnClick(func() {
						v.fold(true)
					})
					return
				}
				sessionMenu(v.app, v, true)
				flatButton("bar-fold", barUnfold, L.ViewerShowBar()).OnClick(func() {
					v.fold(false)
				})
			})
		})
	})
}

// sessionMenu stays outside toolbar overflow and remains available while folded.
// Opening the menu releases grabs. Keeping input local leaves the grab suspended
// until the pointer moves back over the picture, just like dismissing a native menu.
func sessionMenu(a *App, t tab, folded bool) {
	if a == nil || t.tabWindow() == nil {
		return
	}
	tabRule()
	button := flatButton("session-tools", rowMore, L.SessionControls()).Style(style.NoShrink(true)).Focusable()
	button.Menu(paneMenu(a, func(m *ui.Menu) {
		m.Item(L.ReleaseRemoteInput()).Subtitle(L.ReleaseRemoteInputHint()).OnClick(func() {
			t.endGrab()
			if button.Valid() {
				button.Focus()
			}
		})
		if w := t.tabWindow(); w != nil && folded && w.fullScreen() {
			m.Item(L.ViewerExitFullScreen()).OnClick(func() {
				if t.tabWindow() == w && w.win != nil {
					w.win.SetFullScreen(false)
				}
				a.menuClosed()
			})
		}
		m.Separator()
		m.Item(L.ActionDisconnect()).OnClick(func() {
			if w := t.tabWindow(); w != nil {
				w.closeTab(t)
			}
			a.menuClosed()
		})
	}))
}

// barButton is an icon button of the toolbar, named by label.
func barButton(key string, icon *ui.SVG, label string) ui.Element {
	return ui.Button("").Key(key).Label(label).Tooltip(label).Children(func() {
		ui.Icon(icon).Style(style.Width(barIconSize), style.Height(barIconSize))
	})
}

// flatButton is an icon button with the toolbar's look outside a toolbar
// (which keeps room for its overflow button).
func flatButton(key string, icon *ui.SVG, label string) ui.Element {
	c := ui.Current()
	b := ui.ButtonBase().Key(key).Style(
		style.Padding(6, barToolPadX), style.Radius(func() float32 { return c.Theme().Radius }), style.Align(style.Center),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Pressed(style.Background(style.Palette.SurfacePressed)),
	).Label(label).Tooltip(label)
	return b.Children(func() { ui.Icon(icon).Style(style.Width(barIconSize), style.Height(barIconSize)) })
}

// barMenu is a menu button of the toolbar: its icon, named by label, and
// the menu that build fills, which takes the keyboard while it is open
// (App.menuOpened; a choice calls menuClosed).
func barMenu(a *App, key string, icon *ui.SVG, label string, build func(m *ui.Menu)) ui.Element {
	return barButton(key, icon, label).Menu(paneMenu(a, build))
}

// keyboardDots are the two dots under the toolbar's keyboard icon
// (grabDots): green, amber or the border's grey.
func keyboardDots(dots func() (dot, dot)) {
	tone := func(d dot) style.Color {
		switch d {
		case dotOn:
			return style.Palette.Success
		case dotWarn:
			return style.Palette.Warning
		}
		return style.Palette.Border
	}
	ui.Row().Key("bar-keyboard-dots").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(grabDotBottom), style.Justify(style.Center), style.Gap(grabDotGap)).PassThrough(true).Children(func() {
		ui.Box().Style(style.Width(grabDot), style.Height(grabDot), style.Radius(grabDot/2), style.Background(func() style.Color {
			first, _ := dots()
			return tone(first)
		}))
		ui.Box().Style(style.Width(grabDot), style.Height(grabDot), style.Radius(grabDot/2), style.Background(func() style.Color {
			_, second := dots()
			return tone(second)
		}))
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

// barToggle is an icon toggle of the toolbar, pressed while on holds true.
func barToggle(key string, on *ui.Signal[bool], icon *ui.SVG, label, hint string, onChange func(bool)) ui.Element {
	if hint == "" {
		hint = label
	}
	return ui.Toggle(on, "").Key(key).Label(label).Tooltip(hint).OnChange(func() {
		if onChange != nil {
			onChange(on.Peek())
		}
	}).Children(func() {
		ui.Icon(icon).Style(style.Width(barIconSize), style.Height(barIconSize))
	})
}

// fold folds the toolbar to its handle, or opens it, and keeps that for
// the device.
func (v *viewer) fold(on bool) {
	v.mu.Lock()
	v.folded = on
	v.mu.Unlock()
	v.bump()
	v.keepSettings()
}

// barControls are the toolbar's menus and toggles. After a choice the
// picture takes the keyboard again.
func (v *viewer) barControls() {
	v.ensureSigs()
	back := func() {
		v.app.menuClosed()
		if v.pic.Valid() {
			v.pic.Focus()
		}
	}

	barMenu(v.app, "bar-display", barDisplay, L.ViewerDisplay(), func(m *ui.Menu) {
		b, _, _ := v.barState()
		v.mu.Lock()
		original := v.original
		watched := slices.Clone(v.watched)
		v.mu.Unlock()
		if n := len(b.displays.List); n > 1 {
			multiOn := len(watched) >= 2
			canMulti := !v.kvm && v.hostHas(featureMultiDisplay)
			// A display another pane of the device shows is not offered
			// again: each pane has a display of its own.
			taken := map[int]bool{}
			if v.app != nil && !v.kvm {
				taken = v.app.takenScreens(v)
			}
			for i := range n {
				m.Item(L.ViewerDisplayN(strconv.Itoa(i + 1))).Checked(!multiOn && i == b.displays.Current).Disabled(taken[i+1]).OnClick(func() {
					v.setSingleDisplay(i)
					back()
				})
			}
			if canMulti {
				m.Separator()
				m.Item(L.ViewerAllDisplays()).Checked(multiOn && len(watched) == min(n, maxWatchDisplays)).OnClick(func() {
					v.watchAllDisplays()
					back()
				})
				m.Item(L.ViewerArrangeDisplays()).OnClick(func() {
					v.mu.Lock()
					v.arrangeOpen = true
					v.mu.Unlock()
					v.bump()
					v.app.menuClosed()
				})
				m.Submenu(L.ProfilesSwitch(), func(sm *ui.Menu) {
					v.fillProfileSwitchMenu(sm, b.displays, back)
				})
			}
			m.Separator()
			if v.app != nil && !v.kvm {
				free := false
				for i := range n {
					if !multiOn && i == b.displays.Current || taken[i+1] {
						continue
					}
					free = true
					m.Item(L.ViewerOpenDisplay(L.ViewerDisplayN(strconv.Itoa(i + 1)))).OnClick(func() {
						v.app.openDisplay(v, i+1)
						v.app.menuClosed()
					})
				}
				if free {
					m.Separator()
				}
			}
		}
		for i, label := range []string{L.ViewerFit(), L.ViewerOriginal()} {
			origChoice := i == 1
			m.Item(label).Checked(original == origChoice && !v.dynamicResize && v.hostResolution == "").OnClick(func() {
				v.mu.Lock()
				wasCustom := v.dynamicResize || v.hostResolution != ""
				v.original = origChoice
				v.dynamicResize = false
				v.hostResolution = ""
				v.lastDispReq = [4]int{}
				v.mu.Unlock()
				if wasCustom {
					v.sendControl(map[string]any{"type": "display-config", "restore": true})
				}
				v.bump()
				v.keepSettings()
				back()
			})
		}
		if !v.kvm && v.hostHas("dynamic-display") {
			v.mu.Lock()
			dyn, noHiDPI, noVirt, hostRes, scPref, canCtrl, peerOS := v.dynamicResize, v.disableHiDPI, v.noVirtualDisplay, v.hostResolution, v.scalePref, v.control, v.phase.Peer.OS
			v.mu.Unlock()
			if peerOS == "" && v.app != nil {
				peerOS = v.app.recentAbout(v.device).OS
			}
			if canCtrl {
				m.Item(L.ViewerDynamicResize()).Checked(!original && dyn && hostRes == "").OnClick(func() {
					v.mu.Lock()
					v.original, v.dynamicResize, v.hostResolution = false, true, ""
					v.mu.Unlock()
					v.keepSettings()
					v.scheduleDisplayConfig(true)
					v.bump()
					back()
				})
				m.Separator()
				virtOn, hiDPIOn := retinaChecks(original, dyn, hostRes, noVirt, noHiDPI)
				if peerOS == "macos" {
					m.Item(L.ViewerVirtualRetina()).Checked(virtOn).OnClick(func() {
						v.toggleVirtualRetina()
						back()
					})
				}
				m.Item(L.ViewerHiDPI()).Checked(hiDPIOn).OnClick(func() {
					v.toggleHiDPI()
					back()
				})
				m.Submenu(L.ViewerScale(), func(sm *ui.Menu) {
					for _, pct := range remoteScales {
						p := pct
						label := L.ViewerScaleAuto()
						if p > 0 {
							label = strconv.Itoa(p) + "%"
						}
						sm.Item(label).Checked(scPref == p).OnClick(func() {
							v.mu.Lock()
							v.scalePref = p
							v.mu.Unlock()
							v.keepSettings()
							v.scheduleDisplayConfig(true)
							back()
						})
					}
				})
				m.Submenu(L.ViewerHostResolution(), func(rm *ui.Menu) {
					rm.Item(L.ViewerDynamicResize()).Checked(!original && dyn && hostRes == "").OnClick(func() {
						v.mu.Lock()
						v.original, v.dynamicResize, v.hostResolution = false, true, ""
						v.mu.Unlock()
						v.keepSettings()
						v.scheduleDisplayConfig(true)
						v.bump()
						back()
					})
					rm.Item(L.ViewerResolutionDefault()).Checked(!dyn && hostRes == "").OnClick(func() {
						v.mu.Lock()
						wasCustom := v.dynamicResize || v.hostResolution != ""
						v.dynamicResize, v.hostResolution = false, ""
						v.lastDispReq = [4]int{}
						v.mu.Unlock()
						if wasCustom {
							v.sendControl(map[string]any{"type": "display-config", "restore": true})
						}
						v.keepSettings()
						v.bump()
						back()
					})
					rm.Separator()
					for _, spec := range remoteResolutions {
						res := spec
						rm.Item(formatResolution(res)).Checked(!original && !dyn && hostRes == res).OnClick(func() {
							v.mu.Lock()
							v.original, v.dynamicResize, v.hostResolution = false, false, res
							v.mu.Unlock()
							v.keepSettings()
							v.scheduleDisplayConfig(true)
							v.bump()
							back()
						})
					}
				})
			}
		}
	})

	ui.Show(func() bool {
		v.rev.Get()
		if v.kvm || !v.hostHas(featureMultiDisplay) {
			return false
		}
		v.mu.Lock()
		n := len(v.displays.List)
		v.mu.Unlock()
		return n > 1
	}, func() {
		barMenu(v.app, "bar-profile", paneSplitRight, L.ProfilesButton(), func(m *ui.Menu) {
			b, _, _ := v.barState()
			v.fillProfileSwitchMenu(m, b.displays, back)
		})
	})

	barMenu(v.app, "bar-quality", barQuality, L.ViewerQuality(), func(m *ui.Menu) {
		b, _, _ := v.barState()
		preset, fpsCap, full := b.preset, b.fpsCap, b.full
		v.mu.Lock()
		custom, software := v.custom, v.software
		v.mu.Unlock()
		customOK := v.hostHas(featureCustomQuality)
		for i, label := range []string{L.QualitySpeed(), L.QualityBalanced(), L.QualityBest()} {
			m.Item(label).Checked(i == preset).OnClick(func() {
				v.setQuality(i, fpsCap, full)
				back()
			})
		}
		// RustDesk's custom quality, from a host that takes it.
		if customOK {
			label := L.QualityCustom()
			if preset == presetCustom {
				label = L.QualityCustomAt(strconv.Itoa(custom) + "%")
			}
			m.Submenu(label, func(m *ui.Menu) {
				for _, pct := range customLevels {
					m.Item(strconv.Itoa(pct) + "%").Checked(preset == presetCustom && pct == custom).OnClick(func() {
						v.setCustom(pct)
						back()
					})
				}
			})
		}
		m.Separator()
		m.Submenu(L.ViewerFrameRate(), func(m *ui.Menu) {
			for _, rate := range fpsCaps {
				m.Item(rate).Checked(rate == fpsCap).OnClick(func() {
					v.setQuality(preset, rate, full)
					back()
				})
			}
		})
		// The resolution, from a host that takes the viewer's choice (its
		// stream says which applies).
		if b.start.Size != "" {
			m.Submenu(L.ViewerResolution(), func(m *ui.Menu) {
				if !v.kvm && v.hostHas("dynamic-display") {
					v.mu.Lock()
					dyn, orig, canCtrl := v.dynamicResize, v.original, v.control
					v.mu.Unlock()
					if canCtrl {
						m.Item(L.ViewerDynamicResize()).Checked(!orig && dyn).OnClick(func() {
							v.mu.Lock()
							v.original, v.dynamicResize, v.hostResolution = false, true, ""
							v.mu.Unlock()
							v.keepSettings()
							v.scheduleDisplayConfig(true)
							v.bump()
							back()
						})
						m.Separator()
					}
				}
				for _, size := range resolutions {
					m.Item(resolutionLabel(size)).Checked(size == b.size).OnClick(func() {
						v.setSize(size)
						back()
					})
				}
			})
		}
		if names, labels := codecChoices(b.offer); len(names) > 2 {
			m.Submenu(L.ViewerCodec(), func(m *ui.Menu) {
				for i, label := range labels {
					m.Item(label).Checked(names[i] == b.codec).OnClick(func() {
						v.setCodec(names[i])
						back()
					})
				}
			})
		}
		m.Item(L.QualityFullColour()).Checked(full).OnClick(func() {
			v.setQuality(preset, fpsCap, !full)
			back()
		})
		// Off: the stream comes in a software codec, decoded in software.
		m.Item(L.ViewerHardwareCodec()).Checked(!software).OnClick(func() {
			v.setHardware(software)
			back()
		})
	})

	// Ctrl and Cmd matter where a Mac is on either side; behind a NanoKVM
	// the wired computer's system is not known, so its pane always offers
	// the swap.
	showKB := func() bool {
		v.rev.Get()
		v.mu.Lock()
		control, peerOS := v.control, v.phase.Peer.OS
		v.mu.Unlock()
		swappable := runtime.GOOS == "darwin" || peerOS == "macos" || v.kvm
		return control && (grabsKeyboard || swappable)
	}
	ui.Show(showKB, func() {
		readKB := func() (noGrab, dots bool, first, second dot, tip string) {
			v.statsRev.Get()
			v.rev.Get()
			if v.app != nil {
				v.app.ensureSigs()
				v.app.prefsRev.Get()
			}
			v.mu.Lock()
			refused, grabbing, status := v.noGrab, v.grabbed != "", v.kb
			v.mu.Unlock()
			noGrab = refused && runtime.GOOS == "darwin"
			dots = grabsKeyboard && !refused && v.app != nil && v.app.keyboardMode() != "legacy"
			now := time.Now()
			first, second = grabDots(grabbing, status, now)
			tip = L.ViewerKeyboard()
			if noGrab {
				tip = L.ViewerKeyboardNoGrab()
			} else if dots {
				tip = grabHint(grabbing, status, now)
			}
			return
		}
		kb := ui.Button("").Key("bar-keyboard").Style(style.MarginLeft(tabCtlGap), style.TextColor(func() style.Color {
			noGrab, _, _, _, _ := readKB()
			if noGrab {
				return style.Palette.Warning
			}
			return style.Palette.Text
		})).Label(L.ViewerKeyboard()).Tooltip(func() string {
			_, _, _, _, tip := readKB()
			return tip
		}).Children(func() {
			ui.Icon(barKeyboard).Style(style.Width(barIconSize), style.Height(barIconSize))
			ui.Show(func() bool {
				_, dots, _, _, _ := readKB()
				return dots
			}, func() {
				keyboardDots(func() (dot, dot) {
					_, _, first, second, _ := readKB()
					return first, second
				})
			})
		})
		kb.Menu(paneMenu(v.app, func(m *ui.Menu) {
			v.mu.Lock()
			swap, peerOS := v.swapping(), v.phase.Peer.OS
			v.mu.Unlock()
			swappable := runtime.GOOS == "darwin" || peerOS == "macos" || v.kvm
			if grabsKeyboard {
				mode := v.app.keyboardMode()
				for i, label := range []string{L.ViewerKeyboardMap(), L.ViewerKeyboardTranslate(), L.ViewerKeyboardLegacy()} {
					m.Item(label).Checked(keyboardModes[i] == mode).OnClick(func() {
						v.app.setKeyboardMode(keyboardModes[i])
						back()
					})
				}
			}
			if swappable {
				if grabsKeyboard {
					m.Separator()
				}
				m.Item(L.ViewerSwapKeys()).Checked(swap).OnClick(func() {
					v.setSwap(!swap)
					back()
				})
			}
		}))
	})

	// The checks show what the host reports, not what was asked. Typing
	// the clipboard needs only control; the host's own actions come with
	// its offer.
	ui.Show(func() bool {
		v.rev.Get()
		v.mu.Lock()
		c := v.control
		v.mu.Unlock()
		return c
	}, func() {
		action := func(name string) {
			v.sendControl(map[string]any{"type": "action", "action": name})
			back()
		}
		barMenu(v.app, "bar-actions", barActions, L.ViewerActions(), func(m *ui.Menu) {
			v.mu.Lock()
			a, lockAfter, ptrLocked := v.actions, v.lockAfter, v.ptrLocked
			v.mu.Unlock()
			m.Item(L.ViewerPointerLock()).
				Subtitle(L.ViewerPointerLockMenuHint(v.releaseKeysLabel(runtime.GOOS))).
				Checked(ptrLocked).
				OnClick(func() {
					v.setPointerLock(!ptrLocked)
					back()
				})
			if v.app != nil {
				m.Item(L.ViewerPointerLockCustomize()).OnClick(func() {
					v.app.openSettings(pageSessions)
					v.app.showSetting(settingsHit{page: pageSessions, title: L.SettingsPointerLockRelease()})
					v.app.menuClosed()
					v.app.Focus()
				})
			}
			m.Item(L.ViewerTypeClipboard()).OnClick(func() {
				v.typeClipboard()
				back()
			})
			// The computer wired to a NanoKVM takes keys alone: its
			// Ctrl+Alt+Del and Wake (a Shift press), nothing of the host's.
			if v.kvm {
				m.Item(L.ViewerCtrlAltDel()).OnClick(func() {
					action("ctrl-alt-del")
				})
				m.Item(L.ViewerWake()).OnClick(func() {
					action("wake")
				})
				return
			}
			if a == nil {
				return
			}
			m.Separator()
			m.Item(L.ViewerLock()).OnClick(func() {
				action("lock")
			})
			if v.hostHas(featureLockAfter) {
				m.Item(L.ViewerLockAfter()).Checked(lockAfter).OnClick(func() {
					v.setLockAfter(!lockAfter)
					back()
				})
			}
			if a.CtrlAltDel {
				m.Item(L.ViewerCtrlAltDel()).OnClick(func() {
					action("ctrl-alt-del")
				})
			}
			m.Separator()
			m.Item(L.ViewerBlockInput()).Checked(a.Blocked).Disabled(a.Privacy).OnClick(func() {
				if a.Blocked {
					action("unblock")
				} else {
					action("block")
				}
			})
			m.Item(L.ViewerPrivacy()).Checked(a.Privacy).OnClick(func() {
				if a.Privacy {
					action("privacy-off")
				} else {
					action("privacy-on")
				}
			})
		})
	})

	if !v.kvm {
		soundSig := syncedSignal(func() bool {
			v.mu.Lock()
			defer v.mu.Unlock()
			return !v.mute
		}, v.rev)
		ui.DynamicOn(soundSig.Get, func(on bool) {
			icon := barSound
			if !on {
				icon = barSoundOff
			}
			barMenu(v.app, "bar-sound", icon, L.ViewerSound(), func(m *ui.Menu) {
				v.mu.Lock()
				muted, curVol := v.mute, v.volume
				v.mu.Unlock()
				if curVol <= 0 {
					curVol = 100
				}
				m.Item(L.ViewerVolumeMute()).Checked(muted).OnClick(func() {
					v.setSound(muted)
					v.bump()
					back()
				})
				m.Separator()
				for _, pct := range []int{100, 75, 50, 25} {
					p := pct
					m.Item(strconv.Itoa(p) + "%").Checked(!muted && curVol == p).OnClick(func() {
						v.setVolume(p)
						v.bump()
						back()
					})
				}
			})
		})
	}
	if v.app != nil {
		v.app.ensureSigs()
		ptrToggleSig := syncedSignal(func() bool {
			return v.app.showPointer()
		}, v.app.prefsRev)
		barToggle("bar-pointer", ptrToggleSig, barPointer, L.ViewerPointer(), L.ViewerPointerHint(), func(next bool) {
			v.app.setShowPointer(next)
			back()
		})
	}
	ui.Show(func() bool {
		v.rev.Get()
		v.mu.Lock()
		canClip := v.clip.may
		v.mu.Unlock()
		return canClip
	}, func() {
		clipSig := syncedSignal(func() bool {
			v.mu.Lock()
			defer v.mu.Unlock()
			return v.clip.shown
		}, v.rev)
		barToggle("bar-clipboard", clipSig, barClipboard, L.ViewerClipboard(), "", func(next bool) {
			v.mu.Lock()
			v.clip.shown = next
			v.mu.Unlock()
			v.bump()
		})
	})
	if w := v.home.Load(); w != nil {
		w.ensureSigs()
		ui.DynamicOn(func() bool {
			w.rev.Get()
			return w.fullScreen()
		}, func(full bool) {
			icon, label := barFullScreen, L.ViewerFullScreen()
			if full {
				icon, label = barExitFullScreen, L.ViewerExitFullScreen()
			}
			barButton("bar-full-screen", icon, label).OnClick(func() {
				if w.win != nil {
					w.win.SetFullScreen(!full)
				}
				back()
			})
		})
	}
}

// pathView is what the path chip says: its dot's colour (green direct or by
// address, orange relayed, red while input is paused or nothing comes), its
// word, the delay and the tooltip.
type pathView struct {
	dot   style.Color
	word  string
	delay string
	tip   string
}

// delayLabel is a delay as the path chip's slot of five characters holds
// it: 8ms, 118ms, 1.2s, 12s, then 99s+.
func delayLabel(ms int) string {
	switch {
	case ms < 1000:
		return fmt.Sprintf("%dms", max(ms, 0))
	case ms < 9950:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	case ms < 99500:
		return fmt.Sprintf("%ds", (ms+500)/1000)
	}
	return "99s+"
}

// viewPath works out the path chip from the toolbar's state b; out: nothing
// has come from the host for a while (recovering).
func viewPath(b bar, out bool) pathView {
	start := b.start
	codec := codecLabel(start.Codec)
	if start.I444 {
		codec += " 4:4:4"
	}
	header := fmt.Sprintf("%d×%d · %s · %.0f fps · %.0f kbit/s", start.Width, start.Height, codec, b.fps, b.kbps)
	if b.host.Transport != "" {
		header += " · " + strings.ToUpper(b.host.Transport)
	}
	tip := header + "\n" +
		L.ViewerEncoding(codec, implLabel(codecImpl{start.Encoder, start.Hardware})) + "\n" +
		L.ViewerDecoding(codec, implLabel(b.decoder)) + "\n" +
		L.ViewerTimes(b.host.EncodeMS, b.host.DelayMS, int(b.decodeMS+0.5), int(b.drawMS+0.5), int(b.fps+0.5), b.host.FPS)
	p := pathView{dot: style.Palette.Success, delay: delayLabel(b.host.DelayMS)}
	// The session's own route: an address (shown only here), else the
	// network's path.
	switch {
	case strings.HasPrefix(b.routeKind, "assistant"):
		p.word = L.ViewerPathIP()
		tip = L.ViewerViaAssistant(routeSourceLabel(b.routeKind, "")) + "\n" + tip
	case b.route != "":
		p.word = L.ViewerPathIP()
		tip = b.route + "\n" + L.ViewerByAddressHint() + "\n\n" + tip
	case b.routeKind == "direct":
		p.word = L.ViewerPathIP()
	case b.path.Path == "relay":
		p.dot, p.word = style.Palette.Warning, L.ViewerPathRelay()
		tip = L.ViewerRelayedHint() + "\n\n" + tip
	default:
		p.word = L.ViewerPathDirect()
	}
	if out {
		p.dot, p.delay = style.Palette.Danger, L.ViewerPathTimeout()
	}
	// Presses are dropped while the connection is behind; releases still go.
	if b.paused {
		p.dot, p.word = style.Palette.Danger, L.ViewerPathPaused()
		tip = L.ViewerInputPausedHint() + "\n\n" + tip
	}
	if b.connected && !b.local {
		if b.pq {
			tip += "\n\n" + L.ViewerPQActive()
		} else {
			tip = L.ViewerPQLegacyWarning() + "\n\n" + tip
		}
	}
	p.tip = tip
	return p
}

// pathChip is how the stream reaches this computer: a capsule with a dot,
// a short word (Direct, Relay, IP, or Paused while the engine refuses
// input) and the delay below it, both in slots of a fixed width, so that
// nothing beside it moves as they change; a warning that the host sends its
// test pattern instead; and before it, on a connection without
// post-quantum encryption, a warning. The tooltip has the address, what to
// do about a relayed path, the stream's numbers and where the time goes.
// Notes: what it is made of changes rarely and what it says every second:
// it is built again only for the first, so that its tooltip stays open
// while the numbers change (regression: it blinked).
func (v *viewer) pathChip() {
	v.ensureSigs()
	read := func() (bar, bool) {
		v.statsRev.Get()
		v.rev.Get()
		if v.app != nil {
			v.app.ensureSigs()
			v.app.statusRev.Get()
		}
		b, _, _ := v.barState()
		v.mu.Lock()
		out := v.recovering
		v.mu.Unlock()
		return b, out
	}
	type shape struct {
		placeholder, stream, legacy bool
	}
	ui.DynamicOn(func() shape {
		b, _ := read()
		return shape{
			placeholder: b.start.Codec == "raw-rgba",
			stream:      b.start.Codec != "raw-rgba" && b.start.Width > 0,
			legacy:      b.connected && !b.local && !b.pq,
		}
	}, func(sh shape) {
		if sh.legacy && sh.stream {
			ui.Row().Key("bar-pq-warn").Style(style.Gap(4), style.Padding(0, 6), style.Align(style.Center), style.NoShrink(true)).Label(L.ViewerPQLegacyWarning()).Tooltip(L.ViewerPQLegacyWarning()).Children(func() {
				ui.Column().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(style.Palette.Warning))
				ui.Text(L.ViewerPQLegacyChip()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning), style.SingleLine(true))
			})
		}
		switch {
		case sh.placeholder:
			// The host sends its placeholder: why, where it says (0.5.3 and
			// later), else that it may not record its screen.
			tip := func() string {
				b, _ := read()
				if b.start.Placeholder != "" {
					t, _ := viewerWaitText("", b.start.Placeholder)
					return t
				}
				return L.ViewerPlaceholder()
			}
			ui.Text("⚠").Key("bar-path").Style(toneTextColor(style.Palette.Warning)).Label(tip).Tooltip(tip)
		case sh.stream:
			view := func() pathView { return viewPath(read()) }
			ui.Row().Key("bar-path").Style(style.Height(pathChipH), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true),
				style.Radius(pathChipH/2), style.BorderWidth(1), style.BorderColor(style.Palette.Border)).
				Label(func() string { p := view(); return p.word + " " + p.delay }).
				Tooltip(func() string { return view().tip }).Children(func() {
				ui.Column().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(func() style.Color { return view().dot }))
				ui.Column().Children(func() {
					pathSlot([]string{L.ViewerPathDirect(), L.ViewerPathRelay(), L.ViewerPathIP(), L.ViewerPathPaused()}, func() string { return view().word }, style.Palette.TextMuted)
					pathSlot([]string{"000ms", "9.9s", L.ViewerPathTimeout()}, func() string { return view().delay }, style.Palette.Text)
				})
			})
		}
	})
}

// pathSlot is one line of the path chip: text, in a slot as wide as the
// widest of room, so that its changes never move what is beside it, and as
// tall as the line less the spare room above and below its letters
// (pathLeading), so that two lines fit the capsule.
func pathSlot(room []string, text func() string, col style.Color) {
	ui.Box().Children(func() {
		// The text, over the slot; the slot follows its height as laid out.
		shown := ui.Text(text).Style(style.FontSize(sizeSmall), style.FontFeatures("tnum"), style.TextColor(col), style.SingleLine(true), style.Position(style.Absolute), style.Left(0), style.Top(-pathLeading/2)).Size()
		ui.Column().Style(style.Height(func() float32 {
			h := shown.Get().Height
			if h <= 0 {
				// Not laid out yet: a line's usual height, so that the two
				// lines never draw over each other in the first frame.
				h = sizeSmall * pathLineH
			}
			return h - pathLeading
		}), style.Overflow(style.Clip)).Children(func() {
			for _, r := range room {
				ui.Text(r).Style(style.FontSize(sizeSmall), style.FontFeatures("tnum"), style.TextColor(style.Transparent), style.SingleLine(true))
			}
		})
	})
}
