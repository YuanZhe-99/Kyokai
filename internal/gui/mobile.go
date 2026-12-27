package gui

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/engine"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-UI/reactive"
)

// mobileSettingsPage enumerates the sub-pages inside the mobile Settings tab.
type mobileSettingsPage int

const (
	mobSetDevice mobileSettingsPage = iota
	mobSetProfiles
	mobSetNetworks
	mobSetKeys
	mobSetInput
	mobSetAppearance
	mobSetDiagnostics
	mobSetAbout
)

// mobileState holds all Android controller UI and runtime state.
type mobileState struct {
	host       androidhost.Host
	info       androidhost.DeviceInfo
	palette    androidhost.MaterialPalette
	decoders   []androidhost.DecoderCap
	postureSub io.Closer
	touchSub   io.Closer
	taskSub    io.Closer
	posture    androidhost.Posture

	engineMu       sync.Mutex
	engineStarted  bool
	engineStartErr error
	engineDone     chan struct{}

	// The UI owns navigation. Publish writes to navTab, selectedDev and
	// activeSession under App.mu for the background status and clipboard readers.
	navTab        int    // 0 Devices, 1 Sessions, 2 Settings
	selectedDev   string // Device ID open in Device detail
	settingsPage  mobileSettingsPage
	settingsOpen  bool   // true when a Settings sub-page is pushed on compact phones
	activeSession string // tabKey of full-screen session ("" when in shell)
	filterMode    int    // 0 All, 1 Online, 2 Offline

	// Active viewer interaction state (per session key) & native touch routing.
	views        map[string]*mobileViewerUI
	inputPaused  bool // owned by the UI thread, including window blur while a session stays open
	terms        map[string]*mobileTermSession
	touchMu      sync.Mutex
	touchHandler func(androidhost.RawTouch)
	lastTouchCfg [17]float64

	// Sheets and dialogs.
	clipSheetOpen    bool
	typeTextOpen     bool
	typeTextValue    string
	menuSheetOpen    bool
	arrangeSheetOpen bool
	profEditOpen     bool
	profEdit         *mobileProfileEditor
	profAdd          profileAddForm
	profRename       profileRenameForm
	routeAddAddr     string
	devNameEdit      string
	devNameDirty     bool
	aliasDev         string
	aliasEdit        string
	aliasDirty       bool

	// clipboard sync deduplication & display wake lock.
	clipMu            sync.Mutex
	lastClipText      string
	lastClipMark      string
	inFront           bool
	clipEpoch         uint64
	clipWriting       uint64 // outstanding native write, zero while idle
	clipReading       bool
	clipNext          *mobileClipRead
	serviceDemand     string
	serviceChannel    string
	serviceGeneration int64
	serviceSnapshot   uint64
	serviceRefresh    bool
	serviceConfirmed  bool
	serviceFailures   int
	serviceRenew      *time.Timer
	awakeRelease      func()

	sigOnce         sync.Once
	rev             *ui.Signal[uint64]
	clipSheetSig    *ui.Signal[bool]
	typeTextSig     *ui.Signal[bool]
	menuSheetSig    *ui.Signal[bool]
	arrangeSheetSig *ui.Signal[bool]
	profEditSig     *ui.Signal[bool]
	scroll          reactive.ScrollRegistry
	router          *ui.Router
	statusGate      reactive.VisibilityGate // serialized by App.mu, including engine pushes
}

// ensureSigs initializes the reactive signals backing the mobile shell and
// bottom sheets.
func (ms *mobileState) ensureSigs() {
	ms.sigOnce.Do(func() {
		ms.rev = ui.NewSignal[uint64](0)
		ms.clipSheetSig = ui.NewSignal(ms.clipSheetOpen)
		ms.typeTextSig = ui.NewSignal(ms.typeTextOpen)
		ms.menuSheetSig = ui.NewSignal(ms.menuSheetOpen)
		ms.arrangeSheetSig = ui.NewSignal(ms.arrangeSheetOpen)
		ms.profEditSig = ui.NewSignal(ms.profEditOpen)
		ms.scroll = make(reactive.ScrollRegistry)
	})
}

// syncSheetSigs mirrors the plain boolean sheet fields into their signals so
// programmatic state changes open or close mobile.Sheet overlays immediately.
func (ms *mobileState) syncSheetSigs() {
	ms.ensureSigs()
	if ms.clipSheetSig.Peek() != ms.clipSheetOpen {
		ms.clipSheetSig.Set(ms.clipSheetOpen)
	}
	if ms.typeTextSig.Peek() != ms.typeTextOpen {
		ms.typeTextSig.Set(ms.typeTextOpen)
	}
	if ms.menuSheetSig.Peek() != ms.menuSheetOpen {
		ms.menuSheetSig.Set(ms.menuSheetOpen)
	}
	if ms.arrangeSheetSig.Peek() != ms.arrangeSheetOpen {
		ms.arrangeSheetSig.Set(ms.arrangeSheetOpen)
	}
	if ms.profEditSig.Peek() != ms.profEditOpen {
		ms.profEditSig.Set(ms.profEditOpen)
	}
}

// bump notifies mobile views subscribed to ms.rev and keeps sheet signals in sync.
func (ms *mobileState) bump() {
	if ms == nil {
		return
	}
	ms.syncSheetSigs()
	bumpSignal(ms.rev)
}

type mobileViewerUI struct {
	pad           *Touchpad
	kb            *MobileKeyboard
	stageID       uint64      // distinguishes overlapping mounts of the same tab
	buttons       map[int]int // native pointer ID or MyGo button to button at press time
	release       func()
	kbOpen        bool
	kbAutoOpened  bool
	autoKBGeom    string
	zoom          mobile.Zoom
	curX, curY    float32 // normalized 0..1 local cursor position
	curInit       bool
	barFolded     bool
	dragHandle    ui.Point
	barOffset     ui.Point
	barOffsetInit bool
	barAreaW      float32
	barAreaH      float32
	lastBarRect   ui.Rect
	dipScale      float32

	sigOnce     sync.Once
	rev         *ui.Signal[uint64]
	zoomSig     *ui.Signal[mobile.Zoom]
	curSig      *ui.Signal[[2]float32]
	barOffSig   *ui.Signal[ui.Point]
	barDragging *ui.Signal[bool]
}

// ensureSigs initializes per-viewer reactive signals for zoom, cursor,
// floating toolbar drag, and layout toggles.
func (u *mobileViewerUI) ensureSigs() {
	u.sigOnce.Do(func() {
		if u.zoom.Scale == 0 {
			u.zoom.Scale = 1
		}
		u.rev = ui.NewSignal[uint64](0)
		u.zoomSig = ui.NewSignal(u.zoom)
		u.curSig = ui.NewSignal([2]float32{u.curX, u.curY})
		u.barOffSig = ui.NewSignal(u.barOffset)
		u.barDragging = ui.NewSignal(false)
	})
}

// bump notifies reactive viewer overlays and layout toggles.
func (u *mobileViewerUI) bump() {
	if u == nil {
		return
	}
	u.ensureSigs()
	bumpSignal(u.rev)
}

// setZoom stores z and updates the reactive zoom transform signal.
func (u *mobileViewerUI) setZoom(z mobile.Zoom) {
	if z.Scale == 0 {
		z.Scale = 1
	}
	u.zoom = z
	u.ensureSigs()
	u.zoomSig.Set(z)
}

// resetZoom restores the viewer stage to 1x zoom at the origin.
func (u *mobileViewerUI) resetZoom() {
	u.setZoom(mobile.Zoom{Scale: 1})
}

// setCur updates the local cursor coordinates and triggers a cursor repaint.
func (u *mobileViewerUI) setCur(x, y float32) {
	u.curX, u.curY, u.curInit = x, y, true
	u.ensureSigs()
	u.curSig.Set([2]float32{x, y})
}

// mobileCacheDir confines received files and engine scratch data to an application directory.
// Notes: the native cache already belongs to this app. The OS fallback belongs to the user.
func mobileCacheDir(native string) string {
	if filepath.IsAbs(native) && filepath.Dir(filepath.Clean(native)) != filepath.Clean(native) {
		return filepath.Clean(native)
	}
	if root, err := os.UserCacheDir(); err == nil && filepath.IsAbs(root) {
		return filepath.Join(root, "Kyokai")
	}
	return ""
}

// initMobile creates the controller state and subscribes to the native host once.
func (a *App) initMobile() {
	ms := &mobileState{
		settingsPage: mobSetAppearance,
		views:        map[string]*mobileViewerUI{},
		terms:        map[string]*mobileTermSession{},
	}
	ms.ensureSigs()
	ms.statusGate.SetVisible(true, nil)
	if h, err := androidhost.NewHost(); err == nil {
		ms.host = h
		if info, err := h.Info(); err == nil {
			ms.info = info
		}
		ms.palette = h.DynamicPalette()
		ms.decoders = h.Decoders()
		ms.postureSub = h.WatchPosture(func(p androidhost.Posture) {
			a.later(func() {
				ms.posture = p
				ms.bump()
			})
		})
		ms.touchSub = h.WatchTouch(func(rt androidhost.RawTouch) {
			ms.touchMu.Lock()
			fn := ms.touchHandler
			ms.touchMu.Unlock()
			if fn != nil {
				fn(rt)
			}
		})
		ms.taskSub = h.WatchTaskRemoved(func() {
			a.mobileOnTaskRemoved()
		})
	}
	// Wipe stale received clipboard files from previous cold starts.
	ms.info.CacheDir = mobileCacheDir(ms.info.CacheDir)
	if ms.host != nil && ms.info.CacheDir != "" {
		_ = os.RemoveAll(filepath.Join(ms.info.CacheDir, "received"))
	}
	a.mobile = ms
}

func (a *App) ensureInProcessEngine(ctx context.Context, socket string) error {
	client := localapi.NewClient(socket)
	client.Timeout = 2 * time.Second
	if _, err := client.Do(ctx, localapi.Request{Type: localapi.RequestStatus}); err == nil {
		return nil
	}
	ms := a.mobile
	if ms == nil {
		return errors.New("mobile state not initialized")
	}
	ms.engineMu.Lock()
	if ctx.Err() != nil {
		ms.engineMu.Unlock()
		return ctx.Err()
	}
	if !ms.engineStarted {
		ms.engineStarted = true
		ms.engineStartErr = nil
		done := make(chan struct{})
		ms.engineDone = done
		var masterKey, defaultName string
		var decNames []string
		if ms.host != nil {
			masterKey = ms.host.MasterKey()
			defaultName = strings.TrimSpace(ms.info.Manufacturer + " " + ms.info.Model)
			for _, d := range ms.decoders {
				decNames = append(decNames, d.Codec)
			}
		}
		if len(decNames) == 0 {
			decNames = []string{"h264"}
		}
		if len([]rune(defaultName)) > 64 {
			defaultName = string([]rune(defaultName)[:64])
		}
		opts := engine.Options{
			Version:        version.Version,
			Socket:         socket,
			StateDir:       a.stateDir,
			Profile:        a.profile,
			CoreLib:        core.LibraryName(),
			Logf:           engine.Logger(filepath.Join(a.stateDir, "logs", "engine.log")),
			MasterKey:      masterKey,
			CacheDir:       ms.info.CacheDir,
			Decoders:       decNames,
			DefaultName:    defaultName,
			ControllerOnly: true,
		}
		go func() {
			defer close(done)
			err := engine.Run(a.ctx, opts)
			ms.engineMu.Lock()
			ms.engineStarted = false
			ms.engineStartErr = err
			ms.engineMu.Unlock()
			if err != nil && a.ctx.Err() == nil {
				a.update(func() { a.engineErr = err.Error() })
			}
		}()
	}
	ms.engineMu.Unlock()

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := client.Do(ctx, localapi.Request{Type: localapi.RequestStatus}); err == nil {
			return nil
		}
		ms.engineMu.Lock()
		startErr := ms.engineStartErr
		ms.engineMu.Unlock()
		if startErr != nil {
			return startErr
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
	return errors.New("the in-process engine did not start")
}

func (a *App) watchMobileWindow(w *mygo.Window) {
	w.OnFocus(func() {
		a.SetVisible(true)
		a.mobileForeground(true)
	})
	w.OnBlur(func() {
		a.mobileForeground(false)
	})
	w.OnShow(func() {
		a.SetVisible(true)
		a.mobileForeground(true)
	})
	w.OnHide(func() {
		a.SetVisible(false)
		a.mobileForeground(false)
	})
	a.powerOff = append(a.powerOff, mygo.Power.OnSuspend(a.mobileEnterBackground), mygo.Power.OnResume(a.mobileEnterForeground))
}

// mobileEnterBackground runs when the Android activity moves to the
// background: drops visibility and host status watches, releases any screen
// wake lock, and disconnects open sessions unless KeepBackgroundSessions is
// enabled.
func (a *App) mobileEnterBackground() {
	if a.mobile == nil {
		return
	}
	a.SetVisible(false)
	a.mobileForeground(false)
	a.mu.Lock()
	rel := a.mobile.awakeRelease
	a.mobile.awakeRelease = nil
	keep := a.prefs.KeepBackgroundSessions
	a.mu.Unlock()
	if rel != nil {
		rel()
	}
	if !keep {
		a.mobileDisconnectAllSessions()
		return
	}
	a.mobileSyncSessions()
}

// mobileEnterForeground runs when the Android activity returns to the
// foreground: restores visibility and refreshes session service state.
func (a *App) mobileEnterForeground() {
	if a.mobile == nil {
		return
	}
	a.SetVisible(true)
	a.mobileForeground(true)
	a.syncMobileDemand(true)
}

// mobileDisconnectAllSessions closes every open desktop, service, and SSH
// controller session on mobile and clears session-bound sheets.
func (a *App) mobileDisconnectAllSessions() {
	ms := a.mobile
	a.mu.Lock()
	viewers := make([]*viewer, 0, len(a.viewers))
	for _, v := range a.viewers {
		viewers = append(viewers, v)
	}
	services := make([]*serviceTab, 0, len(a.services))
	for _, s := range a.services {
		services = append(services, s)
	}
	var termKeys []string
	if ms != nil {
		for k := range ms.terms {
			termKeys = append(termKeys, k)
		}
		ms.activeSession = ""
		ms.clipSheetOpen = false
		ms.typeTextOpen = false
		ms.menuSheetOpen = false
	}
	connected := a.connected
	quitting := a.quitting
	a.mu.Unlock()

	for _, v := range viewers {
		v.disconnect()
	}
	for _, s := range services {
		s.disconnect()
	}
	for _, k := range termKeys {
		a.mobileCloseSSH(k)
	}
	if connected && !quitting {
		go func() {
			ctx, cancel := context.WithTimeout(a.ctx, 500*time.Millisecond)
			defer cancel()
			_, _ = localapi.NewClient(a.sock()).Do(ctx, localapi.Request{Type: localapi.RequestCloseControllers})
		}()
	}
	a.mobileSyncSessions()
	a.homeVisibilityChanged()
	if ms != nil {
		a.later(func() { ms.bump() })
	}
}

// mobileOnTaskRemoved runs when the user dismisses Kyokai from Android's
// Recents screen: disconnects every session, stops the in-process engine
// (and its EasyTier network), and waits briefly for cleanup before exit.
func (a *App) mobileOnTaskRemoved() {
	a.MarkQuitting()
	ms := a.mobile
	if ms != nil {
		a.mu.Lock()
		ms.stopServiceRenewal()
		rel := ms.awakeRelease
		ms.awakeRelease = nil
		a.mu.Unlock()
		if rel != nil {
			// Release off the calling path so Android's main-thread onTaskRemoved wait cannot deadlock.
			go rel()
		}
	}
	a.mobileDisconnectAllSessions()
	_ = a.writePrefs()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	client := localapi.NewClient(a.sock())
	_, _ = client.Do(ctx, localapi.Request{Type: localapi.RequestCloseControllers})
	_, _ = client.Do(ctx, localapi.Request{Type: localapi.RequestShutdown})
	cancel()
	a.cancel()

	if ms != nil {
		ms.engineMu.Lock()
		done := ms.engineDone
		ms.engineMu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
		}
	}
}

// mobileForeground changes clipboard and input ownership before dispatching a read.
func (a *App) mobileForeground(front bool) {
	if a.mobile == nil {
		return
	}
	a.mobile.clipMu.Lock()
	a.mobile.inFront = front
	if !front {
		a.mobile.clipEpoch++
		a.mobile.clipNext = nil
	}
	a.mobile.clipMu.Unlock()
	ms := a.mobile
	if ms.inputPaused == front {
		ms.inputPaused = !front
		if !front {
			if u := ms.views[ms.activeSession]; u != nil {
				u.releaseInput()
			}
			a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
		}
		ms.bump()
	}

	// Update front status on the active viewer.
	a.syncFront()
	if front {
		a.mobileSyncClipboardToCore()
	}
}

// mobileClipRead identifies the viewer, engine and foreground interval that
// requested a phone copy. The native read can finish after any of them changes.
type mobileClipRead struct {
	viewer        *viewer
	source        clipWork
	engine, epoch uint64
	read          func() string
	send          func(localapi.Request) error
}

// mobileSyncClipboardToCore captures the current desktop before starting OS work.
func (a *App) mobileSyncClipboardToCore() {
	a.mu.Lock()
	client, engine := a.engineClientLocked()
	a.mu.Unlock()
	a.queueMobileClipboard(engine, func(req localapi.Request) error {
		_, err := client.Do(a.ctx, req)
		return err
	})
}

// queueMobileClipboard coalesces focus, show and resume notifications. No
// application or viewer lock is held during a clipboard call or engine request.
func (a *App) queueMobileClipboard(engine uint64, send func(localapi.Request) error) {
	ms := a.mobile
	if ms == nil {
		return
	}
	a.mu.Lock()
	v := a.viewers[ms.activeSession]
	a.mu.Unlock()
	if v == nil {
		return
	}
	v.mu.Lock()
	source := clipWork{sid: v.session(), generation: v.clip.generation, conn: v.conn}
	v.mu.Unlock()
	if !source.permitted(v, localapi.PermClipboard) {
		return
	}
	ms.clipMu.Lock()
	defer ms.clipMu.Unlock()
	if !ms.inFront || ms.clipWriting != 0 {
		return
	}
	job := &mobileClipRead{viewer: v, source: source, engine: engine, epoch: ms.clipEpoch, read: clipboardRead, send: send}
	if ms.clipReading {
		ms.clipNext = job
		return
	}
	ms.clipReading = true
	go func() {
		for {
			job.sync(a)
			ms.clipMu.Lock()
			job, ms.clipNext = ms.clipNext, nil
			ms.clipReading = job != nil
			ms.clipMu.Unlock()
			if job == nil {
				return
			}
		}
	}()
}

// current rejects a late read after a new copy, tab switch or reconnect.
func (job *mobileClipRead) current(a *App) bool {
	ms := a.mobile
	a.mu.Lock()
	active := a.connected && !a.quitting && a.engineGen == job.engine
	a.mu.Unlock()
	if !active || !job.source.permitted(job.viewer, localapi.PermClipboard) {
		return false
	}
	ms.clipMu.Lock()
	defer ms.clipMu.Unlock()
	return ms.inFront && ms.clipWriting == 0 && ms.clipEpoch == job.epoch
}

// sync offers one image or text. Only an acknowledged request replaces the
// marker. An unchanged native image has a mark but no bytes or text fallback.
func (job *mobileClipRead) sync(a *App) {
	if !job.current(a) {
		return
	}
	ms := a.mobile
	ms.clipMu.Lock()
	unless, previous := ms.lastClipMark, ms.lastClipText
	ms.clipMu.Unlock()
	var image androidhost.ClipImage
	if ms.host != nil {
		image = ms.host.ClipboardImage(unless)
		if !job.current(a) {
			return
		}
	}
	req := localapi.Request{Type: localapi.RequestAndroidClipboard}
	var text string
	if image.Mark != "" {
		if image.Mark == unless || len(image.PNG) == 0 || len(image.PNG) > clipPNGBytes {
			return
		}
		req.ClipboardPNG = base64.StdEncoding.EncodeToString(image.PNG)
	} else {
		text = job.read()
		if text == "" || text == previous || len(text) > 1<<20 || isMineClip(text) {
			return
		}
		req.ClipboardText = &text
	}
	if !job.current(a) || job.send(req) != nil || !job.current(a) {
		return
	}
	ms.clipMu.Lock()
	if ms.clipEpoch == job.epoch {
		ms.lastClipText, ms.lastClipMark = text, image.Mark
	}
	ms.clipMu.Unlock()
}

// beginClipWrite invalidates earlier foreground reads and keeps a focus event
// during a slow native write from reading the value being replaced.
func (ms *mobileState) beginClipWrite() uint64 {
	ms.clipMu.Lock()
	defer ms.clipMu.Unlock()
	ms.clipEpoch++
	ms.clipWriting = ms.clipEpoch
	ms.clipNext = nil
	return ms.clipWriting
}

// finishClipWrite remembers the format that actually reached the phone. Only
// the newest writer can publish a marker or reopen foreground polling.
func (ms *mobileState) finishClipWrite(epoch uint64, text, mark string) {
	ms.clipMu.Lock()
	defer ms.clipMu.Unlock()
	if ms.clipWriting == epoch {
		ms.clipWriting = 0
		if text != "" || mark != "" {
			ms.lastClipText, ms.lastClipMark = text, mark
		}
	}
}

// mobileHandleHostClipboard applies host text or keeps received files for Android.
func (a *App) mobileHandleHostClipboard(p clipPacket) []string {
	if ms := a.mobile; ms != nil && p.Text != "" {
		epoch := ms.beginClipWrite()
		clipboardWrite(p.Text)
		ms.finishClipWrite(epoch, p.Text, "")
	}
	if len(p.Paths) == 0 {
		return nil
	}
	cacheDir := ""
	if a.mobile != nil {
		cacheDir = a.mobile.info.CacheDir
	}
	cacheDir = mobileCacheDir(cacheDir)
	if cacheDir == "" {
		return p.Paths
	}
	dstDir := filepath.Join(cacheDir, "received", strconv.FormatInt(time.Now().UnixNano(), 36))
	if os.MkdirAll(dstDir, 0o700) != nil {
		return p.Paths
	}
	var kept []string
	for _, src := range p.Paths {
		dst := filepath.Join(dstDir, filepath.Base(src))
		if os.Rename(src, dst) == nil {
			kept = append(kept, dst)
		} else {
			kept = append(kept, src)
		}
	}
	return kept
}

// mobileSetHostPNG suppresses a reflected host image only if Android accepted it.
func (a *App) mobileSetHostPNG(png []byte) {
	if a.mobile == nil || a.mobile.host == nil || len(png) == 0 {
		return
	}
	epoch := a.mobile.beginClipWrite()
	mark := a.mobile.host.SetClipboardImage(png)
	a.mobile.finishClipWrite(epoch, "", mark)
}

// collectShareFiles recursively collects regular files from paths so folders
// received over clipboard can be shared via mygo.Share.
func collectShareFiles(paths []string) []string {
	var out []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			out = append(out, p)
			continue
		}
		_ = filepath.WalkDir(p, func(sub string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				out = append(out, sub)
			}
			return nil
		})
	}
	return out
}

// mobileKeepAwake keeps the screen on while viewing a remote session; tests replace it.
var mobileKeepAwake = func() func() { return mygo.Power.KeepAwake(L.MobileOpenSessions(), true) }

// sessionSequence orders requests across all GUI instances sharing the Android service.
var sessionSequence atomic.Int64

// mobileSyncSessions updates the Android foreground service notification and
// display wake lock for active controller sessions.
func (a *App) mobileSyncSessions() {
	a.syncMobileDemand(false)
}

// stopServiceRenewal retires the outstanding heartbeat under App.mu.
func (ms *mobileState) stopServiceRenewal() {
	if ms.serviceRenew != nil {
		ms.serviceRenew.Stop()
		ms.serviceRenew = nil
	}
	ms.serviceDemand = ""
	ms.serviceChannel = ""
	ms.serviceGeneration = 0
	ms.serviceSnapshot++
	ms.serviceRefresh = false
	ms.serviceConfirmed = false
	ms.serviceFailures = 0
}

// sessionReceipt schedules a bounded retry burst or the next active lease renewal.
func (a *App) sessionReceipt(ms *mobileState, generation int64, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx.Err() != nil || a.quitting || a.mobile != ms || ms.serviceGeneration != generation {
		return
	}
	ms.serviceConfirmed = ok
	delay := 20 * time.Second
	if !ok && ms.serviceFailures < 4 {
		delay = 500 * time.Millisecond << ms.serviceFailures
		ms.serviceFailures++
	} else {
		ms.serviceFailures = 0
		if ms.serviceDemand == "" {
			return
		}
	}
	ms.serviceRenew = time.AfterFunc(delay, func() {
		if a.ctx.Err() == nil {
			a.later(func() { a.refreshSessionDemand(true, generation) })
		}
	})
}

// sessionNotice keeps the channel label independent of all remote names.
// The Android service interprets an empty string as a request to stop.
func sessionNotice(keep bool, titles []string) (text, channel string) {
	if !keep || len(titles) == 0 {
		return "", ""
	}
	channel = L.MobileOpenSessions()
	return cmp.Or(strings.Join(titles, ", "), channel), channel
}

// syncMobileDemand renews only live sessions even when no new engine status arrives.
func (a *App) syncMobileDemand(renew bool) {
	a.refreshSessionDemand(renew, 0)
}

// refreshSessionDemand discards obsolete renewals before submitting a service request.
func (a *App) refreshSessionDemand(renew bool, expected int64) {
	if a.mobile == nil {
		return
	}
	a.mu.Lock()
	ms := a.mobile
	before := ms.serviceGeneration
	if expected != 0 && before != expected {
		a.mu.Unlock()
		return
	}
	ms.serviceSnapshot++
	ms.serviceRefresh = ms.serviceRefresh || renew
	snapshot := ms.serviceSnapshot
	a.mu.Unlock()
	titles, active := a.mobileSessionTitles(true)
	a.mu.Lock()
	if a.ctx.Err() != nil || a.mobile != ms || snapshot != ms.serviceSnapshot {
		a.mu.Unlock()
		return
	}
	renew = ms.serviceRefresh
	ms.serviceRefresh = false
	keep := a.prefs.KeepBackgroundSessions
	visible := a.visible
	viewing := active && visible
	quitting := a.quitting
	text, channel := sessionNotice(keep, titles)
	var svcHost androidhost.Host
	var generation int64
	changed := text != ms.serviceDemand || channel != ms.serviceChannel
	if !quitting && ms.host != nil && (changed || renew && (text != "" || before != 0 && !ms.serviceConfirmed)) {
		if ms.serviceRenew != nil {
			ms.serviceRenew.Stop()
			ms.serviceRenew = nil
		}
		if changed {
			ms.serviceFailures = 0
		}
		generation = sessionSequence.Add(1)
		ms.serviceGeneration = generation
		ms.serviceDemand = text
		ms.serviceChannel = channel
		ms.serviceConfirmed = false
		svcHost = ms.host
	}
	var rel func()
	needAwake := false
	if !quitting {
		if viewing && a.mobile.awakeRelease == nil {
			needAwake = true
		} else if !viewing && a.mobile.awakeRelease != nil {
			rel = a.mobile.awakeRelease
			a.mobile.awakeRelease = nil
		}
	}
	a.mu.Unlock()

	if svcHost != nil {
		ok := svcHost.SetSessions(text, channel, generation)
		a.sessionReceipt(ms, generation, ok)
	}
	a.syncFront()
	if rel != nil {
		rel()
	}
	if needAwake {
		if acquired := mobileKeepAwake(); acquired != nil {
			a.mu.Lock()
			if a.mobile == ms && snapshot == ms.serviceSnapshot && ms.awakeRelease == nil && !a.quitting && a.visible && ms.activeSession != "" {
				a.mobile.awakeRelease = acquired
				acquired = nil
			}
			a.mu.Unlock()
			if acquired != nil {
				acquired()
			}
		}
	}
}

func (a *App) addMobileRecentTarget(target string) {
	target = strings.TrimSpace(target)
	if target == "" {
		return
	}
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	list := slices.DeleteFunc(slices.Clone(p.MobileRecentTargets), func(s string) bool { return s == target })
	list = append([]string{target}, list...)
	if len(list) > 8 {
		list = list[:8]
	}
	p.MobileRecentTargets = list
	a.setPrefs(p)
}

func (a *App) mobileOpenSessionCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.viewers) + len(a.services)
	if a.mobile != nil {
		n += len(a.mobile.terms)
	}
	return n
}

func (a *App) mobileOpenSessionTitles() []string {
	titles, _ := a.mobileSessionTitles(false)
	return titles
}

// mobileLive accepts a pending dial or a matching controller on the current engine.
func (v *viewer) mobileLive(gen uint64, sessions []localapi.SessionInfo) bool {
	v.mu.Lock()
	id, state, engine := v.phase.ID, v.phase.State, v.phaseEngine
	if id == 0 && state == "connecting" && v.dial != nil {
		id, engine = v.dial.id, v.dial.engine
		if !v.dial.replied {
			v.mu.Unlock()
			return engine == gen
		}
	}
	sid := v.session()
	v.mu.Unlock()
	if engine != gen || id == 0 || id != sid || !liveViewerState(state) {
		return false
	}
	return slices.ContainsFunc(sessions, func(s localapi.SessionInfo) bool {
		return s.ID == id && s.Role == "controller" && s.DeviceID == v.device &&
			((!v.kvm && s.Service == "") || (v.kvm && s.Service == serviceNanokvm)) &&
			liveViewerState(s.State)
	})
}

// liveViewerState reports phases that still need a controller transport.
func liveViewerState(state string) bool {
	switch state {
	case "connecting", "confirming", "connected", "reconnecting":
		return true
	}
	return false
}

// mobileSessionTitles separates open tabs from live transport demand and checks the selected tab.
func (a *App) mobileSessionTitles(liveOnly bool) ([]string, bool) {
	a.mu.Lock()
	type item struct {
		key, title string
		live       func() bool
	}
	var items []item
	selected := ""
	connected, gen := a.connected, a.engineGen
	var sessions []localapi.SessionInfo
	if a.connected && a.status != nil {
		sessions = a.status.Sessions
	}
	for k, v := range a.viewers {
		items = append(items, item{k, v.title, func() bool { return connected && v.mobileLive(gen, sessions) }})
	}
	for k, s := range a.services {
		items = append(items, item{k, s.title, s.live})
	}
	if a.mobile != nil {
		selected = a.mobile.activeSession
		for k, ts := range a.mobile.terms {
			items = append(items, item{k, ts.name + " · SSH", ts.live})
		}
	}
	a.mu.Unlock()
	if liveOnly {
		items = slices.DeleteFunc(items, func(it item) bool { return !it.live() })
	}
	slices.SortFunc(items, func(x, y item) int { return cmp.Compare(x.key, y.key) })
	out := make([]string, len(items))
	active := false
	for i, it := range items {
		out[i] = it.title
		active = active || selected != "" && it.key == selected
	}
	return out, active
}

func (a *App) mobileUpdateTouchCapture(
	capture bool,
	stage, pad, ex1, ex2 ui.Rect,
	handler func(androidhost.RawTouch),
) {
	ms := a.mobile
	if ms == nil || ms.host == nil {
		return
	}
	ms.touchMu.Lock()
	if capture {
		ms.touchHandler = handler
	} else {
		ms.touchHandler = nil
	}
	var cfg [17]float64
	if capture {
		cfg = [17]float64{
			1,
			float64(stage.X), float64(stage.Y), float64(stage.X + stage.W), float64(stage.Y + stage.H),
			float64(pad.X), float64(pad.Y), float64(pad.X + pad.W), float64(pad.Y + pad.H),
			float64(ex1.X), float64(ex1.Y), float64(ex1.X + ex1.W), float64(ex1.Y + ex1.H),
			float64(ex2.X), float64(ex2.Y), float64(ex2.X + ex2.W), float64(ex2.Y + ex2.H),
		}
	}
	same := cfg == ms.lastTouchCfg
	ms.lastTouchCfg = cfg
	ms.touchMu.Unlock()
	if same {
		return
	}
	ms.host.SetTouchBounds(
		capture,
		cfg[1], cfg[2], cfg[3], cfg[4],
		cfg[5], cfg[6], cfg[7], cfg[8],
		cfg[9], cfg[10], cfg[11], cfg[12],
		cfg[13], cfg[14], cfg[15], cfg[16],
	)
}

// wakeHost wakes a host's display: via an already-open desktop session with
// control-input if available, else via a short-lived control-input session.
func (a *App) wakeHost(device string) {
	if v := a.viewerFor(device); v != nil {
		v.mu.Lock()
		ctrl := v.control && v.phase.State == "connected"
		v.mu.Unlock()
		if ctrl {
			v.sendControl(map[string]any{"type": "action", "action": "wake"})
			a.update(func() { a.setToast(L.MobileWakeSent(), false) })
			return
		}
	}
	a.update(func() { a.setToast(L.MobileWaking(), false) })
	go func() {
		resp, err := a.requestWith(localapi.Request{
			Type: localapi.RequestConnect,
			Connect: &localapi.ConnectRequest{
				DeviceID: device,
				Want:     []string{localapi.PermControlInput},
			},
		})
		if err != nil {
			a.update(func() { a.setToast(L.MobileWakeFailed(), true) })
			return
		}
		sid := resp.ID
		a.dropSession(sid)
		defer a.closeSession(sid)

		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
			stResp, err := a.request(localapi.RequestStatus)
			if err == nil && stResp != nil && stResp.Status != nil {
				for _, s := range stResp.Status.Sessions {
					if s.ID == sid {
						if s.State == "connected" {
							conn, err := localapi.NewClient(a.sock()).Media(a.ctx, sid)
							if err == nil {
								pkt := append([]byte{packetControl}, `{"type":"action","action":"wake"}`...)
								_ = localapi.WritePacket(conn, pkt)
								time.Sleep(150 * time.Millisecond)
								_ = conn.Close()
								a.update(func() { a.setToast(L.MobileWakeSent(), false) })
								return
							}
						}
						if s.State == "closed" || s.State == "failed" {
							a.update(func() { a.setToast(L.MobileWakeFailed(), true) })
							return
						}
					}
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		a.update(func() { a.setToast(L.MobileWakeFailed(), true) })
	}()
}
