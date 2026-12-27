// Package gui is Kyokai's window, tray and settings (doc/en-us/gui.md). It
// holds no identity of its own: the engine (`kyokai-svc`, started as a
// child) owns it, and the GUI shows what the engine's session pushes.
package gui

import (
	"github.com/YuanZhe-99/MyGo-UI/forms"

	"github.com/YuanZhe-99/MyGo-UI/tray"

	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/engine"
	_ "github.com/YuanZhe-99/Kyokai/internal/gui/winpartial"
	"github.com/YuanZhe-99/Kyokai/internal/helper"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

type page int

// The pages: Home, which its pane shows, then the Settings sheet's
// (doc/en-us/gui.md, "Settings").
const (
	pageHome page = iota
	pageNetwork
	pageAccess
	pageSecurity
	pageGeneral
	pageSessions
	pageDisplayProfiles
	pageAbout
	pageRunMode
)

// App is the GUI's state. Fields after mu are guarded by it; views read
// them under the lock and never keep elements.
type App struct {
	profile  string
	stateDir string
	// socket is the engine the GUI uses now: userSocket (its child) or the
	// helper's; reattach makes the connection loop switch to it.
	socket     string
	userSocket string
	reattach   func()
	ctx        context.Context
	cancel     context.CancelFunc
	engine     engineChild
	// captureMu keeps the capture setting's sends in order (sendCapture).
	captureMu sync.Mutex
	// prefsMu keeps gui.json's writes in order (writePrefs) and guards
	// prefsSaved, the change of prefs the file last took (prefsGen).
	prefsMu    sync.Mutex
	prefsSaved uint64

	mu     sync.Mutex
	window *mygo.Window
	tray   *Tray
	// trayPanelOpen is true while the tray quick panel flyout is showing,
	// waking status watching even when the main window is hidden in the tray.
	trayPanelOpen bool
	// traySigs holds isolated signal bundles for mounted tray quick panels so
	// closing a panel never touches main window signals.
	traySigs tray.FlyoutHost[trayPanelSignals]
	// profEdit is the open Profile editor window, if any (profiles.go).
	profEdit *profileEditor
	// profileAdd and profileRename hold inline form state on Settings › Multi-display profiles.
	profileAdd    profileAddForm
	profileRename profileRenameForm
	// activeProfiles maps Device ID → currently applied DisplayProfile ID ("" for none).
	activeProfiles map[string]string
	// profileWinGroups tracks active small-window sets for "Where they were last time"
	// snapshots, keyed by Device ID.
	profileWinGroups map[string]*profileWindowGroup
	// syncLater runs App.later callbacks synchronously in headless tests.
	syncLater bool
	// clock returns the current time (defaults to time.Now; tests inject a clock).
	clock func() time.Time
	prefs Prefs
	// prefsWriting holds the single writer slot until no newer edit is pending.
	prefsGen          uint64
	prefsWriting      bool
	visible           bool
	locked, suspended bool
	powerOff          []func()
	watchWake         chan struct{}
	statusUpdates     chan bool
	statusShown       bool
	statusSuspended   bool // retain a queued withdrawal until the next visible surface
	probeCancel       context.CancelFunc
	quitting          bool

	// Engine connection: the last pushed status, or why there is none.
	status    *localapi.Status
	connected bool
	engineErr string
	// engineGen distinguishes replies even when two engines share a socket name.
	engineGen uint64

	// Home: the temporary password, fetched only when shown or copied.
	password     string
	passwordFor  uint64 // the serial the fetched password belongs to
	showPassword bool
	// permissionsAsked: this run already looked at the privacy
	// permissions (permissions.go); asked: the privacy permissions this run
	// asked for, which macOS counts only in an engine started afterwards.
	permissionsAsked bool
	asked            map[string]bool
	// helperUpdated: this run already updated an older helper (modes.go).
	helperUpdated bool
	// cleaning: the one-time cleanup of the other run mode's store runs
	// (cleanup.go).
	cleaning bool
	// soundDevices are the engine's input devices for Sound to share,
	// asked once Permissions shows.
	soundDevices       []localapi.SoundDevice
	soundDevicesLoaded bool

	// Network page: the networks kept and the form open (network.go).
	net netState
	// Sessions (sessions.go): the connect form, the permissions chosen per
	// open host confirmation, the access card.
	connect connectForm
	// homeOnline shows only the devices online on Home.
	homeOnline bool
	// routesEdit is the Addresses editor open on Home, and probedAt when
	// Home last asked to look at the shown devices' addresses.
	routesEdit routesForm
	probedAt   time.Time
	// rename is the name being given to a recent device on Home.
	rename renameForm
	// unlock is the permanent password typed to leave protected mode.
	unlock string
	// name is the friendly-name field in Security while it is edited.
	name   nameForm
	grants map[uint64][]string
	access accessForm
	// kvm is Access's NanoKVM USB while it is edited.
	kvm kvmForm
	// Identity backup passphrase (identity.go), write-only.
	passphrase string
	// Open viewer windows by session id (viewer.go).
	viewers map[string]*viewer
	// closed are the controller sessions this GUI closed, until they end:
	// no tab opens for them (dropSession).
	closed map[uint64]bool
	// The services' tabs by serviceKey (servicetab.go), and how they reach
	// the services and their sign-ins (remote.go).
	services map[string]*serviceTab
	link     serviceLink
	// The hosts' status panes by Device ID (hoststatus.go), and Home's
	// status watch (home.go).
	statuses map[string]*statusTab
	watch    watchState
	// The Security page's keys and saved sign-ins (keys.go).
	keys keysState
	// The viewer windows, oldest first; a new viewer opens as a tab of the
	// newest (viewerwin.go).
	viewerWins []*viewerWindow
	// main is the main window as a holder of panes; home is Home's pane in
	// it.
	main *viewerWindow
	home *homeTab
	// sbClick is when the sidebar's button was last clicked, and sbRail
	// whether the sidebar was the rail then: a second click soon after hides
	// it altogether, as it was (sidebarButton).
	sbClick time.Time
	sbRail  bool
	// lastWin is the Kyokai window used last, whose shown tab is the one
	// in front, which alone exchanges the clipboard (viewerclip.go).
	lastWin *viewerWindow
	// keyReader starts the reader of the keys the viewers' keyboard grab
	// takes (viewerinput.go), once.
	keyReader sync.Once
	// grabbing is the tab (a viewer or a service tab) holding each
	// window's keyboard grab, by native handle (grabKeyboard).
	grabbing map[uintptr]any
	// The first-run tour, or the tour shown again from Settings, while it
	// shows (tour.go).
	tour *tour

	// View state: the Settings sheet open, at page; what its search holds,
	// the setting a search hit leads to, and the explanation open (its
	// row's key).
	settingsOpen  bool
	page          page
	settingsQuery string
	settingsFocus settingsFocus
	more          string
	openAtLogin   bool
	showLicenses  bool
	busy          map[string]bool
	toast         string
	toastErr      bool
	toastAt       time.Time

	// The + picker and the search palette while open (picker.go,
	// palette.go); the picker's search, given the keys back after a kind
	// is chosen.
	picker     pickerState
	palette    paletteState
	pickSearch ui.Element
	// paneMenu: a pane's menu or split list is open (menuOpened).
	paneMenu bool

	// Reactive revision signals for MyGo 1.0 retained views (lazily created in
	// ensureSigs so tests that construct &App{} directly work without New).
	sigsOnce  sync.Once
	uiRev     *ui.Signal[uint64]
	statusRev *ui.Signal[uint64]
	watchRev  *ui.Signal[uint64]
	prefsRev  *ui.Signal[uint64]
	toastRev  *ui.Signal[uint64]

	// App updates (update.go).
	appUpdate      *mygo.Update
	updating       bool
	installWait    chan struct{}
	updateProgress float64
	// autoFailed is the version an automatic install failed for in this
	// run; it is not tried again until the next start.
	autoFailed string

	// mobile holds the Android controller shell and session state (nil on desktops).
	mobile *mobileState
}

// New creates the GUI for a profile ("" outside development).
func New(profile, stateDir, socket string) *App {
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{
		profile: profile, stateDir: stateDir, socket: socket, userSocket: socket, ctx: ctx, cancel: cancel,
		prefs: loadPrefs(stateDir), busy: map[string]bool{}, grants: map[uint64][]string{}, viewers: map[string]*viewer{},
		services: map[string]*serviceTab{}, statuses: map[string]*statusTab{}, watchWake: make(chan struct{}, 1),
	}
	// A fresh profile gets the first-run tour, which asks for the macOS
	// permissions in its own step, not at the first status.
	if a.prefs.Tour == "" && freshProfile(stateDir) {
		a.prefs.Tour = tourPending
		_ = savePrefs(stateDir, a.prefs)
	}
	if a.prefs.Tour == tourPending {
		a.tour, a.permissionsAsked = &tour{direct: true}, true
	}
	a.link = newServiceLink(a)
	a.home = &homeTab{app: a}
	a.main = &viewerWindow{app: a, main: true}
	a.main.homeGroupLocked()
	a.lastWin = a.main
	a.socket = startSocket(a.prefs.Helper || movedToHelper(stateDir), helper.Installed(), socket)
	if runtime.GOOS == "android" {
		a.tour = nil
		a.initMobile()
	}
	return a
}

// startSocket chooses the engine the GUI attaches to as it starts: the
// helper when this profile switched to Follow GUI or Background service
// and the helper is installed, else its own engine on `own`. A user
// engine whose store moved to the helper counts as that choice too, so a
// lost gui.json never starts an identity beside the helper's.
// Notes: a development profile follows its own choice too; ignoring it
// started an empty engine beside the helper, which then held the identity.
func startSocket(helperMode, installed bool, own string) string {
	if helperMode && installed {
		return helper.SocketPath
	}
	return own
}

// mainWindow returns the main window, made first when there is none: it
// exists only while shown (doc/en-us/gui.md, "Tray"). A hidden window
// kept for later came up at Windows sign-in as a white frame that Kyokai
// took for hidden: Windows' rearranging of windows when the displays
// changed made it visible, unpainted, behind MyGo's back.
// Side effects: a new hidden window at the place it had, kept out of
// capture unless the person chose otherwise; the caller shows it.
// Notes: call on the main thread.
func (a *App) mainWindow() *mygo.Window {
	a.mu.Lock()
	w := a.window
	show := a.prefs.ShowInCapture
	a.mu.Unlock()
	if w != nil {
		return w
	}
	if runtime.GOOS == "android" {
		w = mygo.NewWindow(mygo.WindowOptions{
			Title:   "Kyokai",
			Hidden:  true,
			Content: ui.View(a.MobileView),
		})
		a.mu.Lock()
		a.window = w
		a.main.win = w
		a.mu.Unlock()
		a.watchMobileWindow(w)
		return w
	}
	// The window's controls sit over the sidebar and the panes
	// (TitleBarOptions).
	w = mygo.NewWindow(TitleBarOptions(mygo.WindowOptions{
		Title: "Kyokai", Width: 1200, Height: 760, MinWidth: int(mainMinW), MinHeight: int(mainMinH),
		StateKey: "main",
		// Shown once its display affinity is set: never captured for a
		// moment.
		Hidden:  true,
		Content: ui.View(a.MainView),
	}))
	w.SetContentProtection(!show)
	a.mu.Lock()
	a.window = w
	a.main.win = w
	a.mu.Unlock()
	a.watchFocus(a.main)
	a.main.watchFullScreen()
	a.main.watchRoom()
	w.OnClose(a.HandleClose)
	a.watchSurface(a.main)
	return w
}

// ensureSigs lazily creates App's reactive revision signals.
func (a *App) ensureSigs() {
	a.sigsOnce.Do(func() {
		a.uiRev = ui.NewSignal(uint64(0))
		a.statusRev = ui.NewSignal(uint64(0))
		a.watchRev = ui.NewSignal(uint64(0))
		a.prefsRev = ui.NewSignal(uint64(0))
		a.toastRev = ui.NewSignal(uint64(0))
	})
}

// nowTime returns the current time from App.clock or time.Now.
func (a *App) nowTime() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// bumpUI notifies views reading uiRev and mounted tray panels on the main thread.
func (a *App) bumpUI() {
	a.ensureSigs()
	bumpSignal(a.uiRev)
	a.bumpTrayPanels()
}

// bumpStatus notifies views reading statusRev, watchRev and mounted tray panels on the main thread.
func (a *App) bumpStatus() {
	a.ensureSigs()
	bumpSignal(a.statusRev)
	bumpSignal(a.watchRev)
	a.bumpTrayPanels()
}

// bumpWatch notifies telemetry views (device card figures, host status panes,
// Android device status) without churning statusRev or tray refreshes.
func (a *App) bumpWatch() {
	a.ensureSigs()
	a.mu.Lock()
	draw := a.statusVisibleLocked()
	a.mu.Unlock()
	if !draw {
		return
	}
	a.later(func() {
		bumpSignal(a.watchRev)
	})
}

// bumpPrefs notifies views reading prefsRev, uiRev and mounted tray panels on the main thread.
func (a *App) bumpPrefs() {
	a.ensureSigs()
	bumpSignal(a.prefsRev)
	bumpSignal(a.uiRev)
	a.bumpTrayPanels()
}

// bumpToast notifies toastView on the main thread.
func (a *App) bumpToast() {
	a.ensureSigs()
	bumpSignal(a.toastRev)
}

// isBusy reports whether the named background operation is running.
func (a *App) isBusy(name string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy[name]
}

// later runs fn on the main thread after the caller returns, and redraws
// the main window and any open tray quick panel.
func (a *App) later(fn func()) {
	a.mu.Lock()
	w := a.window
	var panel *mygo.Window
	if a.tray != nil {
		panel = a.tray.panel
	}
	syncNow := a.syncLater
	a.mu.Unlock()
	if w != nil {
		w.Update(fn)
		if panel != nil {
			panel.Update(func() {})
		}
		return
	}
	if panel != nil {
		panel.Update(fn)
		return
	}
	if syncNow {
		fn()
		return
	}
	go mygo.RunOnMain(fn)
}

// setShowInCapture saves whether capture may see Kyokai's windows and
// applies it to the main window, every open viewer, and an open tray panel.
// Side effects: writes the preferences; changes the windows' display
// affinity; tells the engine (sendCapture). Call it on the main thread.
func (a *App) setShowInCapture(p Prefs, show bool) {
	p.ShowInCapture = show
	a.setPrefs(p)
	a.mu.Lock()
	wins := []*mygo.Window{a.window}
	if a.tray != nil && a.tray.panel != nil {
		wins = append(wins, a.tray.panel)
	}
	if a.profEdit != nil && a.profEdit.win != nil {
		wins = append(wins, a.profEdit.win)
	}
	for _, vw := range a.viewerWins {
		wins = append(wins, vw.win)
	}
	a.mu.Unlock()
	for _, w := range wins {
		if w != nil {
			w.SetContentProtection(!show)
		}
	}
	go a.sendCapture()
}

// sendCapture tells the engine whether its captures show Kyokai's windows and
// whether a person's remote input may reach them: both follow Hide Kyokai
// from capture. macOS's capture filter follows the first (on Windows the
// windows' display affinity does the job). An engine of an older version
// refuses what it does not know, which changes nothing: it keeps Kyokai's
// windows guarded.
// Returns: whether both requests reached the engine (see reached).
func (a *App) sendCapture() bool {
	a.captureMu.Lock()
	defer a.captureMu.Unlock()
	a.mu.Lock()
	show := a.prefs.ShowInCapture
	a.mu.Unlock()
	_, err := a.requestWith(localapi.Request{Type: localapi.RequestCaptureShow, Show: &show})
	_, err2 := a.requestWith(localapi.Request{Type: localapi.RequestInputKyokai, KyokaiInput: &show})
	return reached(err) && reached(err2)
}

// sendLogs tells the engine whether to keep logs and connection history,
// as the preferences say. An engine of an older version refuses the
// request, which changes nothing.
// Returns: whether the request reached the engine (see reached).
func (a *App) sendLogs() bool {
	a.mu.Lock()
	off := a.prefs.NoLogs
	a.mu.Unlock()
	_, err := a.requestWith(localapi.Request{Type: localapi.RequestLogs, LogsOff: &off})
	return reached(err)
}

// sendSettings tells the engine what this GUI's preferences choose for it:
// what its captures show, whether a person's remote input may reach
// Kyokai's windows, the sound to share and whether to keep logs.
// Returns: whether every request reached the engine.
func (a *App) sendSettings() bool {
	capture, sound, logs := a.sendCapture(), a.sendSoundSource(), a.sendLogs()
	return capture && sound && logs
}

// reached reports whether a request's answer came from the engine: it
// was served, or refused (an older engine keeps its own safe default), not
// lost on the way (no engine yet, or one too busy starting to answer).
func reached(err error) bool {
	var refused *localapi.RequestError
	return err == nil || errors.As(err, &refused)
}

// setNoLogs keeps no logs, crash traces or connection history from now
// on (deleting the logs written), or keeps them again: in this GUI's
// state folder and in its engine's.
// Side effects: writes gui.json and the marker; may delete the logs.
func (a *App) setNoLogs(p Prefs, off bool) {
	p.NoLogs = off
	a.setPrefs(p)
	_ = engine.SetLogsOff(a.stateDir, off)
	go a.sendLogs()
}

// sendSoundSource tells the engine which sound this device shares, as the
// preferences say. An engine of an older version refuses the request,
// which changes nothing.
// Returns: whether the request reached the engine (see reached).
func (a *App) sendSoundSource() bool {
	a.mu.Lock()
	source := a.prefs.SoundSource
	a.mu.Unlock()
	_, err := a.requestWith(localapi.Request{Type: localapi.RequestSoundSource, SoundSource: &source})
	return reached(err)
}

// setSoundSource keeps the sound to share and tells the engine; an input
// device on macOS asks for the Microphone permission (the engine's, or the
// helper's in its modes).
func (a *App) setSoundSource(p Prefs, source string) {
	p.SoundSource = source
	a.setPrefs(p)
	go a.sendSoundSource()
	if source != "" && runtime.GOOS == "darwin" {
		a.askPermission("microphone", false)
	}
}

// loadSoundDevices asks the engine for its input devices, once.
func (a *App) loadSoundDevices() {
	a.mu.Lock()
	if a.soundDevicesLoaded {
		a.mu.Unlock()
		return
	}
	a.soundDevicesLoaded = true
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestSoundDevices})
		if err != nil || resp == nil {
			return
		}
		a.updateEngine(gen, func() { a.soundDevices = resp.SoundDevices })
	}()
}

// SetTray hands the GUI its status icon (nil when the desktop has none).
func (a *App) SetTray(t *Tray) {
	a.mu.Lock()
	a.tray = t
	a.mu.Unlock()
}

// watchSurface tracks independent native hide and minimize events for a desktop window.
func (a *App) watchSurface(vw *viewerWindow) {
	w := vw.win
	set := func(visible bool) {
		a.mu.Lock()
		if vw == a.main {
			current := w == a.window
			a.mu.Unlock()
			if current {
				a.SetVisible(visible)
			}
			return
		}
		changed := vw.surfaceVisible != visible
		vw.surfaceVisible = visible
		a.mu.Unlock()
		if changed {
			if visible {
				a.bumpStatus()
			}
			a.homeVisibilityChanged()
		}
	}
	refresh := func() { set(w.IsVisible() && !w.IsMinimized()) }
	hide := func() { set(false) }
	w.OnShow(refresh)
	w.OnRestore(refresh)
	w.OnHide(hide)
	w.OnMinimize(hide)
	w.OnClosed(hide)
}

// SetVisible records whether the main surface is shown and not minimized.
func (a *App) SetVisible(v bool) {
	a.mu.Lock()
	resume := v && !a.visible && a.mobile == nil
	a.visible = v
	if a.mobile != nil {
		a.mobile.statusGate.SetVisible(v, func() { resume = true })
	}
	expired := v && a.toast != "" && a.nowTime().Sub(a.toastAt) > 4*time.Second
	if expired {
		a.toast = ""
	}
	a.mu.Unlock()
	if resume {
		a.later(a.bumpStatus)
	}
	if expired {
		a.ensureSigs()
		a.later(func() { bumpSignal(a.toastRev) })
	}
	a.syncDock()
	a.homeVisibilityChanged()
}

// syncDock shows the Dock icon while a Kyokai window is open and hides it
// while only the tray is left (macOS; elsewhere it does nothing).
func (a *App) syncDock() {
	a.mu.Lock()
	open := a.window != nil || a.visible || len(a.viewerWins) > 0
	a.mu.Unlock()
	tray.SetDockVisible(open)
}

// Start connects to the engine (starting it when needed), begins the daily
// update check, watches the main thread (watchMain) and, on Wayland, keeps
// Kyokai's windows out of a controlled desktop (guardWayland).
func (a *App) Start() {
	// Asked without the lock: MyGo answers it on the main thread.
	openAtLogin := mygo.App.OpenAtLogin()
	a.mu.Lock()
	a.openAtLogin = openAtLogin
	a.mu.Unlock()
	if runtime.GOOS != "android" {
		set := func(flag *bool, v bool) func() {
			return func() {
				a.mu.Lock()
				*flag = v
				resume := !v && a.statusVisibleLocked()
				if resume {
					a.watch.at = time.Time{}
					a.probedAt = time.Time{}
				}
				a.mu.Unlock()
				a.homeVisibilityChanged()
				if resume {
					a.later(a.bumpStatus)
				}
			}
		}
		a.powerOff = []func(){
			mygo.Power.OnSuspend(set(&a.suspended, true)),
			mygo.Power.OnResume(set(&a.suspended, false)),
			mygo.Power.OnLockScreen(set(&a.locked, true)),
			mygo.Power.OnUnlockScreen(set(&a.locked, false)),
		}
	}
	go a.connectLoop()
	go a.appUpdateLoop()
	go a.watchMain()
	go a.watchLoop()
	go a.guardWayland()
	// The core library loads now, off the main thread, rather than at the
	// first viewer or keyboard grab that needs it.
	go coreLib()
}

// How often the GUI makes sure its main thread still answers, and how long
// it waits before it writes down where every goroutine is (watchMain).
const (
	watchEvery = 5 * time.Second
	hangAfter  = 10 * time.Second
)

// watchMain notes a main thread that stopped answering: every watchEvery it
// asks the main thread to run nothing, and when that has not happened
// within hangAfter it writes every goroutine's stack to the GUI's crash log
// (through the standard logger: nowhere while No logs is on), once per
// hang.
// Notes: a frozen app is what a person calls a crash, and it leaves no
// report; the stacks say what waits for what.
func (a *App) watchMain() {
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-time.After(watchEvery):
		}
		ran := make(chan struct{})
		go mygo.RunOnMain(func() { close(ran) })
		select {
		case <-ran:
			continue
		case <-a.ctx.Done():
			return
		case <-time.After(hangAfter):
		}
		buf := make([]byte, 1<<20)
		log.Printf("the main thread has not answered for %v:\n%s", hangAfter, buf[:runtime.Stack(buf, true)])
		// Once per hang: the next look waits until it answers again.
		select {
		case <-ran:
		case <-a.ctx.Done():
			return
		}
	}
}

// Stop saves the preferences not written yet and ends the session and the
// engine.
func (a *App) Stop() {
	for _, off := range a.powerOff {
		off()
	}
	_ = a.writePrefs() // what the writer has not saved yet
	a.cancel()
	if a.mobile != nil {
		a.mu.Lock()
		rel := a.mobile.awakeRelease
		a.mobile.awakeRelease = nil
		a.mobile.stopServiceRenewal()
		a.mu.Unlock()
		if rel != nil {
			rel()
		}
		if a.mobile.host != nil {
			// Reserve both generations before dispatch so an exit retry cannot
			// supersede a new host started during the first native call.
			last := sessionSequence.Add(2)
			if !a.mobile.host.SetSessions("", "", last-1) {
				a.mobile.host.SetSessions("", "", last)
			}
		}
		for _, sub := range []io.Closer{a.mobile.postureSub, a.mobile.touchSub, a.mobile.taskSub} {
			if sub != nil {
				_ = sub.Close()
			}
		}
	}
	// Only the GUI's own engine stops; the helper keeps running.
	a.engine.stop(a.userSocket)
}

// Focus closes any open tray quick panel, cancels pending click timers, and
// shows and raises the main window (made first when there is none).
// Safe from any goroutine.
func (a *App) Focus() {
	mygo.RunOnMain(func() {
		a.mu.Lock()
		t := a.tray
		a.mu.Unlock()
		if t != nil {
			t.ClosePanel()
		}
		w := a.mainWindow()
		// The Dock icon first: an accessory app's window does not come
		// forward.
		if a.mobile != nil {
			a.SetVisible(true)
		} else {
			a.syncDock()
		}
		w.Show()
		if a.mobile == nil {
			if w.IsMinimized() {
				w.Restore()
			}
			a.SetVisible(w.IsVisible() && !w.IsMinimized())
		}
		w.Focus()
	})
}

// Quit closes any open tray quick panel and ends the app; the engine stops
// with it.
func (a *App) Quit() {
	a.mu.Lock()
	a.quitting = true
	t := a.tray
	ed := a.profEdit
	a.profEdit = nil
	a.mu.Unlock()
	if t != nil {
		mygo.RunOnMain(t.ClosePanel)
	}
	if ed != nil && ed.win != nil {
		mygo.RunOnMain(ed.win.Close)
	}
	mygo.App.Quit()
}

// relaunch quits the app and starts it again.
// Side effects: ends the engine connection first, so that nothing starts
// the engine again, then stops the engine, so that the new app's engine
// takes its socket; only then does MyGo quit and start the app anew.
func (a *App) relaunch() {
	a.MarkQuitting()
	a.mu.Lock()
	t := a.tray
	a.mu.Unlock()
	if t != nil {
		mygo.RunOnMain(t.ClosePanel)
	}
	_ = a.writePrefs()
	a.cancel()
	a.engine.stop(a.userSocket)
	mygo.App.Relaunch()
}

// MarkQuitting records that the app is quitting, so that closing its window
// no longer hides it into the tray.
func (a *App) MarkQuitting() {
	a.mu.Lock()
	a.quitting = true
	a.mu.Unlock()
}

// update changes state under the lock, notifies UI signals and refreshes the
// tray.
func (a *App) update(fn func()) {
	a.ensureSigs()
	a.mu.Lock()
	toastBefore := a.toastAt
	fn()
	toastChanged := a.toastAt != toastBefore
	t := a.tray
	a.mu.Unlock()
	a.later(func() {
		bumpSignal(a.uiRev)
		if toastChanged {
			bumpSignal(a.toastRev)
		}
		a.bumpTrayPanels()
		if t != nil {
			t.Refresh()
		}
	})
}

// statusVisibleLocked keeps redraws scoped to visible surfaces. Callers hold a.mu.
func (a *App) statusVisibleLocked() bool {
	if a.mobile != nil {
		draw := false
		a.mobile.statusGate.Invalidate(func() { draw = true })
		return draw
	}
	return a.surfaceVisibleLocked()
}

// surfaceVisibleLocked reads UI demand without invalidating the mobile redraw gate.
func (a *App) surfaceVisibleLocked() bool {
	if a.locked || a.suspended {
		return false
	}
	if a.visible || a.trayPanelOpen {
		return true
	}
	for _, vw := range a.viewerWins {
		if vw.surfaceVisible {
			return true
		}
	}
	return false
}

// updateStatus saves every engine update, even when the activity is hidden.
// Side effects: refreshes visible status views without remounting interactive inputs.
func (a *App) updateStatus(fn func()) {
	a.ensureSigs()
	a.mu.Lock()
	previous, connected := a.status, a.connected
	fn()
	t := a.tray
	trayChanged := connected != a.connected || previous != nil && a.status != nil && previous.DeviceID != a.status.DeviceID
	disconnected := a.mobile != nil && connected && !a.connected
	draw := a.statusVisibleLocked()
	a.mu.Unlock()
	if !draw && !disconnected && !(t != nil && trayChanged) {
		return
	}
	a.later(func() {
		if disconnected {
			a.mobileSyncSessions()
		}
		if draw {
			a.bumpStatus()
		}
		if t != nil {
			t.Refresh()
		}
	})
}

// updatePrefs updates preferences under the lock and bumps prefsRev and uiRev.
func (a *App) updatePrefs(fn func()) {
	a.ensureSigs()
	a.mu.Lock()
	fn()
	t := a.tray
	a.mu.Unlock()
	a.later(func() {
		bumpSignal(a.prefsRev)
		bumpSignal(a.uiRev)
		a.bumpTrayPanels()
		if t != nil {
			t.Refresh()
		}
	})
}

// notify shows a desktop notification where the system has them.
// Notes: it waits for the main thread (on macOS the first notification of a
// run waits for the user's answer whether Kyokai may show them): never call
// it holding a.mu, which the main thread takes to draw.
func (a *App) notify(id, title, body string) {
	notifier(id, title, body)
}

// notifier shows a desktop notification; tests replace it.
var notifier = func(id, title, body string) {
	if notificationsSupported() {
		_ = mygo.NewNotification(mygo.NotificationOptions{ID: id, Title: title, Body: body}).Show()
	}
}

// notificationsSupported asks the system once whether it shows
// notifications (a call on the main thread).
var notificationsSupported = sync.OnceValue(mygo.NotificationsSupported)

// clipboardWrite puts text on the clipboard; tests replace it.
// Notes: it waits for the main thread, as notify does.
var clipboardWrite = func(text string) { mygo.Clipboard.WriteText(text) }

// clipboardWriteSecret reports a failed native write so Copy can give accurate feedback.
var clipboardWriteSecret = func(text string) error { return mygo.Clipboard.Write(transfer.TextData(text)) }

// clipboardMineWait bounds how long a copy waits for the engine to take
// note that the text is Kyokai's own (markMine).
const clipboardMineWait = 300 * time.Millisecond

// copyText copies ordinary text such as a Device ID even when the engine is offline.
// Notes: safe on the main thread and under a.mu. Use beginSecretCopy for credentials.
func (a *App) copyText(text string) {
	n := copies.Add(1)
	write := clipboardWrite
	go func() {
		sum, _ := markMine(localapi.NewClient(a.sock()), text)
		copyMu.Lock()
		defer copyMu.Unlock()
		if copies.Load() == n {
			recordMineClip(sum)
			write(text)
		}
	}()
}

// beginSecretCopy reserves a copy at click time, before a password lookup.
// A status push can lag a new clipboard grant, so passwords and private keys
// always need confirmation from the engine attached at the time of the click.
// Notes: call without a.mu. A worker waits for IPC and for MyGo's main-thread write.
func (a *App) beginSecretCopy() func(string) {
	n := copies.Add(1)
	a.mu.Lock()
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	write := clipboardWriteSecret
	return func(text string) {
		go func() {
			if copies.Load() != n {
				return
			}
			sum, err := markMine(client, text)
			copyMu.Lock()
			a.mu.Lock()
			current := a.engineGen == gen && a.connected && !a.quitting && a.ctx.Err() == nil
			a.mu.Unlock()
			current = current && copies.Load() == n
			if current && err == nil {
				recordMineClip(sum)
				err = write(text)
			}
			copyMu.Unlock()
			if !current {
				return
			}
			a.updateEngine(gen, func() {
				if copies.Load() != n {
					return
				}
				if err != nil {
					a.setToast(L.FilesErrFailed(), true)
				} else {
					a.setToast(L.Copied(), false)
				}
			})
		}()
	}
}

// copies numbers the copies Kyokai made; copyMu orders their writes.
var (
	copies atomic.Uint64
	copyMu sync.Mutex
)

// mineClips holds the last 8 local markers for RDP, VNC and Android.
var (
	mineClipMu   sync.Mutex
	mineClips    [8][32]byte
	mineClipNext int
)

// recordMineClip marks the text just before its write becomes visible to local readers.
func recordMineClip(sum [32]byte) {
	mineClipMu.Lock()
	mineClips[mineClipNext%len(mineClips)] = sum
	mineClipNext++
	mineClipMu.Unlock()
}

// isMineClip reports whether Kyokai marked the text returned by MyGo.
func isMineClip(text string) bool {
	if text == "" {
		return false
	}
	sum := sha256.Sum256([]byte(text))
	mineClipMu.Lock()
	defer mineClipMu.Unlock()
	for _, d := range mineClips {
		if d == sum {
			return true
		}
	}
	return false
}

// markMine sends the digest the engine will read and returns MyGo's local
// digest even on failure. Windows CF_UNICODETEXT uses CRLF for all line
// endings, while MyGo's ReadText returns LF. Other platforms keep the text.
// Notes: call off the main thread, without a.mu, before writing.
func markMine(client *localapi.Client, text string) ([32]byte, error) {
	if runtime.GOOS == "windows" {
		text = strings.ReplaceAll(normalizeClipText(text), "\r", "\n")
	}
	sum := sha256.Sum256([]byte(text))
	native := sum
	if runtime.GOOS == "windows" && strings.Contains(text, "\n") {
		native = sha256.Sum256([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	}
	ctx, cancel := context.WithTimeout(context.Background(), clipboardMineWait)
	defer cancel()
	_, err := client.Do(ctx, localapi.Request{Type: localapi.RequestClipboardMine, Digest: hex.EncodeToString(native[:])})
	return sum, err
}

// clipboardRead is this computer's clipboard text (for Type the
// clipboard). Tests replace it.
var clipboardRead = func() string { return mygo.Clipboard.ReadText() }

// setToast shows a short message at the bottom for four seconds (caller holds
// a.mu or runs on the main thread).
func (a *App) setToast(msg string, isErr bool) {
	a.toast, a.toastErr, a.toastAt = msg, isErr, a.nowTime()
	a.ensureSigs()
	if a.syncLater {
		// Caller holds a.mu (e.g. inside App.update); App.update bumps toastRev
		// after unlocking a.mu so reactive effects never deadlock on a.mu.
		return
	}
	// Avoid deadlock when caller already holds a.mu by scheduling the toast bump.
	go a.later(func() { bumpSignal(a.toastRev) })

}

// MainView is the main window: the sidebar and the panes (shellView).
func (a *App) MainView() {
	a.ensureSigs()
	a.main.view()
}

// View is the page chosen with the cards that need the user above it, as
// the main window shows them in protected mode (and the view tests render
// each page).
func (a *App) View() {
	a.ensureSigs()
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(24, 24, 0, 24), s.Gap(gap)).Children(func() {
			a.requestsView()
			a.hostBanner()
			a.legacyAIBanner()
		})
		ui.DynamicOn(func() page {
			a.uiRev.Get()
			a.prefsRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.page
		}, func(pg page) {
			a.pageView(pg)
		})
		a.toastView()
	})
}

// pageView is a page: Home in its pane, the others in the Settings sheet.
func (a *App) pageView(pg page) {
	a.ensureSigs()
	if pg == pageHome {
		ui.ScrollView().Key("page").Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Padding(24), s.Gap(gap), s.Background(s.Palette.Background)).Children(func() { a.homeView() })
		return
	}
	// A page of Settings: its own scroll, its column centred.
	forms.PageColumn("page-"+strconv.Itoa(int(pg)), settingsPageW, func() {
		switch pg {
		case pageNetwork:
			a.networkView()
		case pageAccess:
			a.accessView()
		case pageSecurity:
			a.securityView()
		case pageGeneral:
			a.generalView()
		case pageSessions:
			a.sessionsView()
		case pageDisplayProfiles:
			a.displayProfilesView()
		case pageRunMode:
			a.runModeView()
		case pageAbout:
			a.aboutView()
		}
	})
}
