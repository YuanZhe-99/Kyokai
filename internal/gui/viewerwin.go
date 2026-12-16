package gui

import (
	"image"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// tab is one pane's content (doc/en-us/gui.md, "Windows"): Home
// (*homeTab), a device's desktop (*viewer) or one of its services
// (*serviceTab). Methods run on the main thread unless they say otherwise.
type tab interface {
	// tabKey identifies the tab among every window's: homeKey, the Device
	// ID for a desktop, the Device ID and the service for a service
	// (serviceKey).
	tabKey() string
	// tabTitle names the tab and its window.
	tabTitle() string
	// head is what the pane's header and its sidebar row show.
	head() paneHead
	// tabWindow is the window the tab is in now (nil once it closed);
	// setTabWindow moves it. Safe from any goroutine.
	tabWindow() *viewerWindow
	setTabWindow(w *viewerWindow)
	// view draws the tab's content under its pane's header.
	view()
	// live reports whether the connection is under way or connected, as
	// closing a window counts them (decideClose). Safe from any goroutine.
	live() bool
	// disconnect ends the connection as its pane closes.
	disconnect()
	// syncGrab follows whether the tab's picture has the keyboard; endGrab
	// ends its keyboard grab: a tab not shown takes no keys.
	syncGrab(focused bool)
	endGrab()
	// setFront makes the tab the one in front, which alone exchanges the
	// clipboard, or not.
	setFront(on bool)
}

// paneHead is what a pane's header and its sidebar row show: the kind's
// icon, the device's name (else its Device ID), a second line (the Device
// ID beside a name, or the service) and the kind in words; device is the
// pane's Device ID ("" for Home), for its logo in a top tab (tabMark).
type paneHead struct {
	icon                     *ui.SVG
	title, sub, kind, device string
}

// group is an entry of the main window's sidebar (doc/en-us/gui.md,
// "Windows"): one pane, or several beside and above each other (split),
// and the pane maximized in it, which then shows alone.
type group struct {
	split split
	zoom  tab
}

// shownTabs are the group's panes on screen: the one maximized, else all.
func (g *group) shownTabs() []tab {
	if g.zoom != nil {
		return []tab{g.zoom}
	}
	return g.split.shownTabs()
}

// viewerWindow is one of Kyokai's windows (doc/en-us/gui.md, "Windows").
// The main window holds groups of panes, Home among them, which its sidebar
// lists, and shows one group at a time; a window of its own holds one pane,
// never split, and closes with it. A pane is its connection: closing it
// disconnects. Fields after mu are guarded by it and change on the main
// thread.
type viewerWindow struct {
	app *App
	win *mygo.Window
	// main is the app's main window.
	main bool

	mu   sync.Mutex
	tabs []tab
	// groups are the sidebar's entries, in its order; cur is the one shown.
	groups []*group
	cur    *group
	// dragged is the tabKey of the pane dragged over the panes in the last
	// frame ("" for none), which then show where it may be dropped.
	dragged string
	// full: the window is in full screen, which shows the pane in focus
	// alone, without its header.
	full bool
	// agreed: its user agreed to disconnect its connections, so closing it
	// once more does not ask again (closing.go).
	agreed bool
	// menu is the split menu open in a pane's header: its zone and the
	// pane's key, or "".
	menu string
	// area is the panes' room as the last frame laid it out; need is the
	// main window's minimum for what it shows, as last applied (fitWindow).
	area, need size
	// dipScale is the display's backing pixel scale factor (e.g. 2.0 on Retina
	// macOS, 1.5 on 150% Windows) as observed on the last paint.
	dipScale float32
	// pointerIn is the pane under the pointer as the frame being built
	// found it (nil for none): a desktop's or a screen's keyboard grab
	// holds while the pointer is anywhere in its pane.
	pointerIn tab
	// focusGen counts the times the window became active: a grab taken
	// before the last one is renewed (viewer.syncGrab).
	focusGen uint64
	// inTab is the key of the pane whose controls are in its top tab
	// instead of its header ("" for none; doc/en-us/gui.md, "Top tabs");
	// ctlW are the widths each pane's controls took where they last were,
	// by key; chipMax is the widest the networks' state has been in the top
	// tab bar, which it may grow back to.
	inTab   string
	ctlW    map[string]ctlWidths
	chipMax float32

	// sigOnce lazily creates the signals below so unit tests that construct
	// &viewerWindow{} directly work without a separate constructor.
	sigOnce sync.Once
	// rev bumps on structural changes: tabs, groups, cur, full, zoom, split tree.
	rev *ui.Signal[uint64]
	// focusRev bumps on focus, active-pane, menu or focusGen changes without
	// remounting the panes.
	focusRev *ui.Signal[uint64]
	// draggedSig is the tabKey dragged over the panes ("" for none).
	draggedSig *ui.Signal[string]
	// areaSig is the panes' room as last laid out.
	areaSig *ui.Signal[size]
	// inTabSig is inTab for the views; ctlRev bumps as ctlW changes;
	// pillSig is the shown tab's total width in the top tab bar (for fitTabs);
	// pillOwnSig is its own width without controls (for controlsInTab, so a
	// widening toolbar never inflates own before measureHeadBar updates ctlW);
	// stripSig is the form of the other top tabs (fitTabs).
	inTabSig   *ui.Signal[string]
	ctlRev     *ui.Signal[uint64]
	pillSig    *ui.Signal[pillWidth]
	pillOwnSig *ui.Signal[pillWidth]
	stripSig   *ui.Signal[stripFit]
}

// ctlWidths are the widest a pane's controls have been, in its header or its
// top tab (each the same in either place): a notice that comes and goes, as
// "Input paused" does, moves them at most once, never back and forth.
type ctlWidths struct {
	extras  float32 // an AI session's Rename and state, after its title
	bar     float32 // a desktop's, Remote Desktop's or VNC's toolbar
	buttons float32 // the pane's own buttons (paneButtons)
}

// pillWidth is the shown tab's width in the top tab bar, for the pane whose
// controls it may hold (key).
type pillWidth struct {
	key string
	w   float32
}

// ensureSigs initializes the window's signals on first use.
func (vw *viewerWindow) ensureSigs() {
	vw.sigOnce.Do(func() {
		vw.rev = ui.NewSignal[uint64](0)
		vw.focusRev = ui.NewSignal[uint64](0)
		vw.draggedSig = ui.NewSignal("")
		vw.areaSig = ui.NewSignal(size{})
		vw.inTabSig = ui.NewSignal("")
		vw.ctlRev = ui.NewSignal[uint64](0)
		vw.pillSig = ui.NewSignal(pillWidth{})
		vw.pillOwnSig = ui.NewSignal(pillWidth{})
		vw.stripSig = ui.NewSignal(stripFit{})
	})
}

// ctlCandidate is the pane whose controls may go into its top tab: the one
// pane the group shown shows (alone, or maximized), in the main window's top
// tab bar and not in full screen; nil otherwise, as while an AI session's
// title is typed in its header.
func (vw *viewerWindow) ctlCandidate() tab {
	a := vw.app
	if !vw.main || a == nil || a.effectiveNavLayout() != "top" {
		return nil
	}
	vw.mu.Lock()
	defer vw.mu.Unlock()
	if vw.full || vw.cur == nil {
		return nil
	}
	shown := vw.cur.shownTabs()
	if len(shown) != 1 {
		return nil
	}
	return shown[0]
}

// setInTab moves the controls of pane key ("" for none) into its top tab,
// and every other pane's back to its header.
func (vw *viewerWindow) setInTab(key string) {
	vw.ensureSigs()
	vw.mu.Lock()
	changed := vw.inTab != key
	vw.inTab = key
	vw.mu.Unlock()
	if changed {
		vw.inTabSig.Set(key)
	}
}

// inTab reports whether pane v's controls are in its top tab, not its header.
// Notes: tracks the main window's choice where v is in it.
func inTab(v tab) bool {
	w := v.tabWindow()
	if w == nil || !w.main {
		return false
	}
	w.ensureSigs()
	return w.inTabSig.Get() == v.tabKey()
}

// measureCtl keeps the widest of one of pane key's controls (part) as el is
// laid out, wherever it is.
func (vw *viewerWindow) measureCtl(el ui.Element, key string, part func(*ctlWidths) *float32) {
	vw.ensureSigs()
	sz := el.Size()
	ui.Watch(sz.Get, func(s, _ ui.Size) {
		if s.Width <= 0 {
			return
		}
		vw.mu.Lock()
		if vw.ctlW == nil {
			vw.ctlW = map[string]ctlWidths{}
		}
		cw := vw.ctlW[key]
		w := part(&cw)
		wider := s.Width > *w
		if wider {
			*w = s.Width
			vw.ctlW[key] = cw
		}
		vw.mu.Unlock()
		if wider {
			bumpSignal(vw.ctlRev)
		}
	})
}

// measureHeadBar keeps the widest laid-out width of pane key's docked toolbar
// across both the tab's headW and the window's ctlW[key].bar, updating both
// before signaling ctlRev and headWSig so neither paneHeader nor
// watchTabControls can unmount the toolbar before both widths are recorded.
func (vw *viewerWindow) measureHeadBar(el ui.Element, key string, hb headToolbarTab) {
	vw.ensureSigs()
	sz := el.Size()
	ui.Watch(sz.Get, func(s, _ ui.Size) {
		if s.Width <= 0 {
			return
		}
		hbWider := hb.recordHeadW(s.Width)
		vw.mu.Lock()
		if vw.ctlW == nil {
			vw.ctlW = map[string]ctlWidths{}
		}
		cw := vw.ctlW[key]
		ctlWider := s.Width > cw.bar
		if ctlWider {
			cw.bar = s.Width
			vw.ctlW[key] = cw
		}
		vw.mu.Unlock()
		if ctlWider {
			bumpSignal(vw.ctlRev)
		}
		if hbWider {
			_, headWSig, _ := hb.barSignals()
			headWSig.Set(s.Width)
		}
	})
}

// hasToolbar reports whether pane v has a toolbar that docks (a desktop, a
// Remote Desktop or VNC screen).
func hasToolbar(v tab) bool {
	switch t := v.(type) {
	case *viewer:
		return true
	case *serviceTab:
		return t.service == serviceRDP || t.service == serviceVNC
	}
	return false
}

// controlsWidth is what pane v's controls take in its top tab: its parts as
// last laid out, each after a rule, and the × of a pane maximized in a
// group; 0 while one is not known (a toolbar before it was ever in the
// header).
func (vw *viewerWindow) controlsWidth(v tab) float32 {
	vw.mu.Lock()
	cw := vw.ctlW[v.tabKey()]
	several := vw.cur != nil && vw.cur.split.root != nil && vw.cur.split.root.first != nil
	vw.mu.Unlock()
	if cw.buttons <= 0 {
		return 0
	}
	w, parts := cw.buttons, float32(1)
	if several {
		w += tabCtlGap + paneButton
	}
	if hasToolbar(v) {
		if cw.bar <= 0 {
			return 0
		}
		w, parts = w+cw.bar, parts+1
	}
	return w + parts*(tabCtlRule+2*tabCtlGap)
}

// tabRule is the rule before each part of the controls in a top tab.
func tabRule() {
	ui.Box().Style(style.Width(1), style.Height(16), style.NoShrink(true), style.Margin(0, (tabCtlRule-1)/2), style.Background(style.Palette.Border))
}

// tabControls are pane v's controls in its top tab: the toolbar, then the
// pane's own buttons, each after a rule.
// The tab's × closes the pane; a pane maximized in a group, whose tab has
// none, has its own last.
// Side effects: keeps the toolbar meant for the header (holdInHead), so that
// it goes back there rather than floating.
func (vw *viewerWindow) tabControls(v tab) {
	key := v.tabKey()
	vw.mu.Lock()
	var g group
	if vw.cur != nil {
		g = *vw.cur
	}
	vw.mu.Unlock()
	several := g.split.root != nil && g.split.root.first != nil
	ui.Row().Key("tab-ctl-"+key).Style(style.Height(style.Fill), style.Gap(tabCtlGap), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if hb, ok := v.(headToolbarTab); ok && hasToolbar(v) {
			hb.ensureBarSigs()
			hb.holdInHead()
			tabRule()
			bar := ui.Row().Key("tab-bar-"+key).Style(style.Align(style.Center), style.NoShrink(true))
			bar.Children(hb.headBar)
			vw.measureHeadBar(bar, key, hb)
		}
		tabRule()
		vw.paneButtons(paneDraw{g: g}, v, several, func() bool { return false })
		// A group's tab has no × of its own: the pane maximized in it closes
		// here.
		if several {
			iconButton("tab-close-"+key, paneClose, L.PaneClose(), func() {
				vw.closeTab(v)
			})
		}
	})
}

// paneButtons are pane v's own buttons, in its header or its top tab: an SSH
// session's Files; in the main window Open in a window of its own (not for
// Home), split right and split down, and in a group of several maximize or
// restore — folded into ⋯ while narrow; in a window of its own Back to the
// main window while that is open.
func (vw *viewerWindow) paneButtons(d paneDraw, v tab, several bool, narrow func() bool) {
	a := vw.app
	key := v.tabKey()
	row := ui.Row().Key("pane-btns-"+key).Style(style.Height(style.Fill), style.Gap(4), style.Align(style.Center), style.NoShrink(true))
	vw.measureCtl(row, key, func(cw *ctlWidths) *float32 { return &cw.buttons })
	row.Children(func() {
		if svc, ok := v.(*serviceTab); ok {
			svc.headButtons()
		}
		if !vw.main {
			ui.Show(func() bool {
				a.uiRev.Get()
				a.mu.Lock()
				open := a.window != nil
				a.mu.Unlock()
				return open
			}, func() {
				iconButton("head-back-"+key, panePopIn, L.PaneBackToMain(), func() {
					a.backToMain(key)
				})
			})
			return
		}
		ui.DynamicOn(narrow, func(isNarrow bool) {
			if isNarrow {
				vw.foldedButtons(d, v, several)
				return
			}
			if v != tab(a.home) {
				iconButton("head-out-"+key, panePopOut, L.PanePopOut(), func() {
					a.moveTab(key, nil)
				})
			}
			vw.splitButton(v, zoneRight)
			vw.splitButton(v, zoneBottom)
			if several {
				icon, label := paneMaximize, L.PaneMaximize()
				if d.g.zoom == v {
					icon, label = paneRestore, L.PaneRestore()
				}
				iconButton("head-zoom-"+key, icon, label, func() {
					vw.toggleZoom(v)
				})
			}
		})
	})
}

// bump marks a structural change of the window's panes or groups.
func (vw *viewerWindow) bump() {
	vw.ensureSigs()
	bumpSignal(vw.rev)
}

// bumpFocus marks a focus or overlay change without remounting panes.
func (vw *viewerWindow) bumpFocus() {
	vw.ensureSigs()
	bumpSignal(vw.focusRev)
}

// setDragged records the tabKey dragged over panes (main window's drop zones).
func (vw *viewerWindow) setDragged(key string) {
	vw.ensureSigs()
	vw.mu.Lock()
	vw.dragged = key
	vw.mu.Unlock()
	vw.draggedSig.Set(key)
}

// clearDragged clears the dragged tabKey when it matches key (or key == "").
func (vw *viewerWindow) clearDragged(key string) {
	vw.ensureSigs()
	vw.mu.Lock()
	if key == "" || vw.dragged == key {
		vw.dragged = ""
	}
	cur := vw.dragged
	vw.mu.Unlock()
	vw.draggedSig.Set(cur)
}

// pointerOver reports whether the pointer is in t's pane in the frame
// being built (pointerIn).
func (vw *viewerWindow) pointerOver(t tab) bool {
	vw.mu.Lock()
	defer vw.mu.Unlock()
	return vw.pointerIn == t
}

// activeGen is how many times the window became active (focusGen).
func (vw *viewerWindow) activeGen() uint64 {
	vw.mu.Lock()
	defer vw.mu.Unlock()
	return vw.focusGen
}

// tabDrag is what a dragged tab or split-group pill carries: key identifies
// a single pane (for reordering, splitting, or tearing off), while group
// identifies a multi-pane split group reordered along the tab bar or sidebar.
type tabDrag struct {
	key   string
	group *group
}

// TitleBarOptions hides a window's title bar: on macOS TitleBarHiddenInset
// attaches an empty unified toolbar so AppKit places the traffic lights at
// macOS 27's standard inset position and rounds the window accordingly; on
// Windows and Linux HideWindowButtons removes the system buttons so the view
// draws minimize, maximize and close itself (windowButtons). The window keeps
// its resizing edges, shadow and corners; its material shows around the panes.
func TitleBarOptions(o mygo.WindowOptions) mygo.WindowOptions {
	o.TitleBarStyle = mygo.TitleBarHiddenInset
	o.HideWindowButtons = ownWindowButtons
	o.Vibrancy = windowMaterial()
	return o
}

// ownWindowButtons tells whether the view draws its windows' buttons
// (windowButtons): on Windows and Linux, where the system's would sit on
// the window's corner, over a pane's own controls, rather than on a pane;
// macOS keeps its traffic lights.
var ownWindowButtons = runtime.GOOS == "windows" || runtime.GOOS == "linux"

// windowButtons are the window's minimize, maximize or restore, and close
// on Windows and Linux (ownWindowButtons), after a separator at the end of the
// top-right pane's header. While the Settings sheet covers the panes they
// stay in that place, above the dimmed window and apart from the sheet's ×
// (onScrim: no separator, light glyphs). The maximize button brings
// Windows 11's snap layouts, as the system's does; close is the system's
// close (OnClose decides). win is nil in the view tests.
func windowButtons(key string, win *mygo.Window, onScrim bool) {
	if !ownWindowButtons {
		return
	}
	c := ui.Current()
	maxSig := ui.NewSignal(win != nil && win.IsMaximized())
	if win != nil {
		ui.Watch(c.Size().Get, func(ui.Size, ui.Size) {
			maxSig.Set(win.IsMaximized())
		})
	}
	fgColor := func(hovered bool, isClose bool) style.Color {
		if hovered {
			if isClose {
				return closeHoverText
			}
			if !onScrim {
				return style.Palette.Text
			}
		}
		if onScrim {
			return scrimGlyph
		}
		return style.Palette.TextMuted
	}
	bgColor := func(hovered bool, isClose bool) style.Color {
		if !hovered {
			return style.Transparent
		}
		if isClose {
			return closeHover
		}
		if onScrim {
			return scrimHover
		}
		return style.Palette.SurfaceHover
	}
	button := func(name string, glyph *ui.SVG, label string, onClick func()) ui.Element {
		isClose := name == "close"
		hovered := ui.NewSignal(false)
		b := ui.ButtonBase().Key(key+"-"+name).Style(
			style.Width(winButtonW), style.Height(winButtonH), style.Radius(6),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			style.Background(func() style.Color { return bgColor(hovered.Get(), isClose) }),
		).Label(label).Tooltip(label).OnHover(hovered.Set).OnClick(onClick)
		b.Children(func() {
			ui.Icon(glyph).Style(style.FontSize(winGlyph), style.TextColor(func() style.Color { return fgColor(hovered.Get(), isClose) }))
		})
		return b
	}
	if !onScrim {
		ui.Box().Style(style.Width(1), style.Height(18), style.NoShrink(true), style.Margin(0, 6), style.Background(style.Palette.Border))
	}
	button("min", winMinimize, L.WindowMinimize(), func() {
		if win != nil {
			win.Minimize()
		}
	})
	maxHover := ui.NewSignal(false)
	maxBtn := ui.ButtonBase().Key(key+"-max").Style(
		style.Width(winButtonW), style.Height(winButtonH), style.Radius(6),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Background(func() style.Color { return bgColor(maxHover.Get(), false) }),
	).Label(func() string {
		if maxSig.Get() {
			return L.WindowRestore()
		}
		return L.WindowMaximize()
	}).MaximizeButton().OnHover(maxHover.Set).OnClick(func() {
		if win == nil {
			return
		}
		if win.IsMaximized() {
			win.Unmaximize()
		} else {
			win.Maximize()
		}
		maxSig.Set(win.IsMaximized())
	})
	maxBtn.Children(func() {
		ui.DynamicOn(maxSig.Get, func(maximized bool) {
			glyph := winMaximize
			if maximized {
				glyph = winRestore
			}
			ui.Icon(glyph).Style(style.FontSize(winGlyph), style.TextColor(func() style.Color { return fgColor(maxHover.Get(), false) }))
		})
	})
	button("close", winClose, L.WindowClose(), func() {
		if win != nil {
			win.Close()
		}
	})
}

// windowMaterial is the material behind the panes: Mica on Windows 11, the
// sidebar's on macOS, none elsewhere (the view then draws the base itself).
func windowMaterial() mygo.Vibrancy {
	switch runtime.GOOS {
	case "windows":
		return mygo.VibrancyMica
	case "darwin":
		return mygo.VibrancySidebar
	}
	return mygo.VibrancyNone
}

// newViewerWindow makes an empty window of its own for one pane, shown as
// the pane comes (add).
// Side effects: a native window, kept out of capture unless Security says
// otherwise; closing it disconnects its pane.
func (a *App) newViewerWindow() *viewerWindow {
	vw := &viewerWindow{app: a}
	vw.win = mygo.NewWindow(TitleBarOptions(mygo.WindowOptions{
		Title: "Kyokai", Width: 1280, Height: 800, MinWidth: 480, MinHeight: 320,
		// Shown (add) once its display affinity is set: never captured for a
		// moment.
		Hidden:  true,
		Content: ui.View(vw.view),
	}))
	a.mu.Lock()
	show := a.prefs.ShowInCapture
	a.viewerWins = append(a.viewerWins, vw)
	a.mu.Unlock()
	a.syncDock()
	vw.win.SetContentProtection(!show)
	vw.watchFullScreen()
	a.watchFocus(vw)
	vw.win.OnClose(func(e *mygo.CloseEvent) { a.closeViewerWindow(vw, e) })
	vw.win.OnClosed(func() {
		a.mu.Lock()
		a.viewerWins = slices.DeleteFunc(a.viewerWins, func(w *viewerWindow) bool { return w == vw })
		if a.lastWin == vw {
			a.lastWin = a.main
		}
		a.mu.Unlock()
		a.syncDock()
		vw.mu.Lock()
		tabs := vw.tabs
		vw.tabs, vw.groups, vw.cur = nil, nil, nil
		vw.mu.Unlock()
		for _, t := range tabs {
			t.disconnect()
		}
		if a.main != nil {
			a.main.bump()
		}
	})
	return vw
}

// watchFullScreen keeps the window's full-screen state, which shows the
// pane in focus alone, in step with the system's.
func (vw *viewerWindow) watchFullScreen() {
	set := func(on bool) func() {
		return func() {
			vw.mu.Lock()
			vw.full = on
			vw.mu.Unlock()
			vw.win.Update(vw.bump)
		}
	}
	vw.win.OnEnterFullScreen(set(true))
	vw.win.OnLeaveFullScreen(set(false))
}

// fullScreen reports whether the window is in full screen.
func (vw *viewerWindow) fullScreen() bool {
	vw.mu.Lock()
	defer vw.mu.Unlock()
	return vw.full
}

// groupOf is the group showing t, or nil. Notes: the caller holds vw.mu.
func (vw *viewerWindow) groupOf(t tab) *group {
	if t == nil {
		return nil
	}
	for _, g := range vw.groups {
		if p, _ := g.split.leaf(t); p != nil {
			return g
		}
	}
	return nil
}

// shown is the pane in focus in the group shown, or nil. Notes: the caller
// holds vw.mu.
func (vw *viewerWindow) shown() tab {
	if vw.cur == nil {
		return nil
	}
	return vw.cur.split.focused()
}

// homeShownLocked reports whether the main window shows Home, alone or
// beside other panes. Notes: the caller holds vw.mu.
func (vw *viewerWindow) homeShownLocked() bool {
	if !vw.main || vw.cur == nil {
		return false
	}
	for _, t := range vw.cur.shownTabs() {
		if _, ok := t.(*homeTab); ok {
			return true
		}
	}
	return false
}

// add puts a tab in this window: in the main window as an entry of its
// own, shown. Notes: call on the main thread.
func (vw *viewerWindow) add(v tab) { vw.addAt(v, nil, zoneMiddle) }

// addAt puts a tab in this window, shown where it was dropped on target's
// pane (placeLocked). Notes: call on the main thread.
func (vw *viewerWindow) addAt(v, target tab, z dropZone) {
	if vw.main && !vw.app.syncLater {
		vw.app.mainWindow()
	}
	vw.mu.Lock()
	prev := vw.shown()
	if !slices.Contains(vw.tabs, v) {
		vw.tabs = append(vw.tabs, v)
	}
	vw.placeLocked(v, target, z)
	vw.mu.Unlock()
	if prev != nil && prev != v {
		prev.endGrab()
	}
	v.setTabWindow(vw)
	vw.bump()
	if !vw.main && vw.app.main != nil {
		vw.app.main.bump()
	}
	vw.retitle()
	if vw.win != nil {
		vw.win.Show()
		vw.win.Focus()
	}
	// Record vw as the window used last immediately so clipboard sharing marks
	// this tab in front even before the OS focus event lands (critical for
	// detached viewer windows).
	vw.app.mu.Lock()
	vw.app.lastWin = vw
	vw.app.mu.Unlock()
	vw.app.syncFront()
}

// placeLocked puts t where it was dropped: on target's pane in the main
// window it joins target's group beside it, or in its place
// (split.place), the pane it replaces then getting an entry of its own;
// otherwise t shows in its own group, made when it has none. A tab leaving
// another group takes its pane along, and a group left empty goes. The
// group t lands in is shown. Beside a pane without room for it on that
// side t goes on the other (sideLocked), or gets an entry of its own.
// Notes: the caller holds vw.mu.
func (vw *viewerWindow) placeLocked(t, target tab, z dropZone) {
	to := vw.groupOf(target)
	if to != nil && z != zoneMiddle {
		var ok bool
		if z, ok = vw.sideLocked(to, target, z); !ok {
			to = nil
		}
	}
	if !vw.main || to == nil || target == t {
		if g := vw.groupOf(t); g != nil {
			g.split.show(t)
			vw.cur = g
			return
		}
		g := &group{}
		g.split.single(t)
		vw.groups = append(vw.groups, g)
		vw.cur = g
		return
	}
	if from := vw.groupOf(t); from != nil && from != to {
		vw.leaveGroupLocked(from, t)
	}
	to.split.place(t, target, z)
	to.zoom = nil
	vw.cur = to
	// Dropped in its place: target keeps an entry of its own.
	if p, _ := to.split.leaf(target); p == nil {
		g := &group{}
		g.split.single(target)
		vw.groups = append(vw.groups, g)
	}
}

// sideLocked is the side of target's pane in g where another goes: z when
// the pane has room to split there (fits), else the other way when it has
// room for that; false when it has neither. While the panes' room is not
// known yet, z. Notes: the caller holds vw.mu.
func (vw *viewerWindow) sideLocked(g *group, target tab, z dropZone) (dropZone, bool) {
	room, ok := g.split.roomOf(target, vw.area)
	if vw.area.w <= 0 || !ok || fits(room, z) {
		return z, true
	}
	other := zoneBottom
	if z == zoneTop || z == zoneBottom {
		other = zoneRight
	}
	return other, fits(room, other)
}

// comeApartLocked gives each pane of g an entry of its own in g's place,
// the pane in focus shown when g was. Notes: the caller holds vw.mu.
func (vw *viewerWindow) comeApartLocked(g *group) {
	i := slices.Index(vw.groups, g)
	if i < 0 {
		return
	}
	var apart []*group
	for _, t := range g.split.shownTabs() {
		n := &group{}
		n.split.single(t)
		apart = append(apart, n)
		if vw.cur == g && t == g.split.focus {
			vw.cur = n
		}
	}
	vw.groups = slices.Replace(vw.groups, i, i+1, apart...)
}

// windowNeed is the main window's content minimum while it shows g beside
// a sidebar side wide: the panes' least room (one pane's while one is
// maximized) and the margins round them, never less than mainMinW ×
// mainMinH.
func windowNeed(g group, side float32) size {
	m := g.split.root.minRoom()
	if g.zoom != nil {
		m = paneRoom
	}
	return size{max(mainMinW, side+paneMargin/2+m.w), max(mainMinH, paneMargin+m.h)}
}

// needNow is the main window's content minimum for what it shows now
// (windowNeed): mainMinW × mainMinH in protected mode, in full screen and
// with nothing shown.
func (vw *viewerWindow) needNow() size {
	a := vw.app
	a.mu.Lock()
	side, protected := shellSidebarW, a.protected()
	switch {
	case a.prefs.NavLayout == "top" || a.prefs.SidebarHidden:
		side = paneMargin / 2
	case a.prefs.SidebarRail:
		side = railWidth()
	}
	a.mu.Unlock()
	vw.mu.Lock()
	defer vw.mu.Unlock()
	if protected || vw.full || vw.cur == nil {
		return size{mainMinW, mainMinH}
	}
	return windowNeed(*vw.cur, side)
}

// fitLater has fitWindow run after this frame when what the main window
// shows needs another minimum.
func (vw *viewerWindow) fitLater() {
	need := vw.needNow()
	vw.mu.Lock()
	changed := need != vw.need
	vw.mu.Unlock()
	if changed && vw.win != nil {
		vw.win.Update(vw.fitWindow)
	}
}

// fitWindow makes the main window hold the group it shows (fitFor): its
// minimum follows the group, it grows on its display while smaller, and a
// group of several panes its display cannot hold comes apart, which a toast
// says.
// Side effects: the window's minimum size and bounds; the sidebar's
// entries; the toast.
// Notes: call on the main thread, after a move, a resize, a change of the
// displays and of what the window shows (fitLater).
func (vw *viewerWindow) fitWindow() {
	b, cb := vw.win.Bounds(), vw.win.ContentBounds()
	work := mygo.Screen.DisplayMatching(b).WorkArea
	// MyGo's minimum is the frame's: the content's and the frame round it.
	frame := size{float32(b.Width - cb.Width), float32(b.Height - cb.Height)}
	room := size{float32(work.Width) - frame.w, float32(work.Height) - frame.h}
	win := size{float32(cb.Width), float32(cb.Height)}
	need := vw.needNow()
	f := fitFor(need, win, room)
	if f == fitApart {
		vw.mu.Lock()
		g := vw.cur
		var shown []tab
		if g != nil {
			shown = g.split.shownTabs()
		}
		if len(shown) > 1 {
			vw.comeApartLocked(g)
		}
		vw.mu.Unlock()
		if len(shown) > 1 {
			vw.bump()
			vw.app.update(func() { vw.app.setToast(L.SplitCameApart(groupName(shown), len(shown)), false) })
			need = vw.needNow()
			f = fitFor(need, win, room)
		}
	}
	vw.mu.Lock()
	vw.need = need
	vw.mu.Unlock()
	// A display smaller than even one pane needs keeps the window on it.
	w := int(min(need.w, room.w) + frame.w + 0.999)
	h := int(min(need.h, room.h) + frame.h + 0.999)
	vw.win.SetMinimumSize(w, h)
	if f != fitGrow || vw.win.IsMaximized() || vw.win.IsFullScreen() {
		return
	}
	nb := b
	nb.Width, nb.Height = max(b.Width, w), max(b.Height, h)
	nb.X = max(work.X, min(b.X, work.X+work.Width-nb.Width))
	nb.Y = max(work.Y, min(b.Y, work.Y+work.Height-nb.Height))
	vw.win.SetBounds(nb)
}

// watchRoom has the main window fit the group it shows (fitWindow) as it
// moves, resizes and the displays change.
// Side effects: listeners on the window and the displays, the latter
// removed as the window closes.
func (vw *viewerWindow) watchRoom() {
	vw.win.OnMove(vw.fitWindow)
	vw.win.OnResize(vw.fitWindow)
	off := mygo.Screen.OnDisplaysChanged(vw.fitWindow)
	vw.win.OnClosed(off)
}

// leaveGroupLocked takes t's pane out of g; g goes when it empties, and
// another entry shows when it was the one shown. Notes: the caller holds
// vw.mu.
func (vw *viewerWindow) leaveGroupLocked(g *group, t tab) {
	g.split.remove(t)
	if g.zoom == t {
		g.zoom = nil
	}
	if g.split.root != nil {
		return
	}
	i := slices.Index(vw.groups, g)
	vw.groups = slices.Delete(vw.groups, i, i+1)
	if vw.cur != g {
		return
	}
	vw.cur = nil
	if len(vw.groups) > 0 {
		vw.cur = vw.groups[max(i-1, 0)]
	}
}

// homeGroupLocked gives Home an entry of its own, first, and shows it.
// Notes: the caller holds vw.mu.
func (vw *viewerWindow) homeGroupLocked() {
	h := vw.app.home
	if !slices.Contains(vw.tabs, tab(h)) {
		vw.tabs = append(vw.tabs, h)
	}
	if g := vw.groupOf(h); g != nil {
		g.split.show(h)
		vw.cur = g
		return
	}
	g := &group{}
	g.split.single(h)
	vw.groups = slices.Insert(vw.groups, 0, g)
	vw.cur = g
}

// show brings a tab forward: its group shows with the focus on it.
// Notes: call on the main thread.
func (vw *viewerWindow) show(v tab) {
	vw.mu.Lock()
	prev := vw.shown()
	if g := vw.groupOf(v); g != nil {
		g.split.show(v)
		if g.zoom != nil && g.zoom != v {
			g.zoom = nil
		}
		vw.cur = g
	}
	vw.mu.Unlock()
	vw.app.mu.Lock()
	vw.app.lastWin = vw
	vw.app.mu.Unlock()
	vw.bump()
	vw.shownChanged(prev)
	if vw.win != nil {
		vw.win.Show()
		vw.win.Focus()
	}
}

// showHome shows Home, in its group or in a group of its own.
// Notes: call on the main thread.
func (vw *viewerWindow) showHome() {
	vw.mu.Lock()
	prev := vw.shown()
	vw.homeGroupLocked()
	vw.mu.Unlock()
	vw.bump()
	vw.shownChanged(prev)
}

// showGroup shows one of the sidebar's entries. Notes: call on the main
// thread.
func (vw *viewerWindow) showGroup(g *group, focus tab) {
	vw.mu.Lock()
	prev := vw.shown()
	if slices.Contains(vw.groups, g) {
		vw.cur = g
		if focus != nil {
			g.split.show(focus)
		}
	}
	vw.mu.Unlock()
	vw.bump()
	vw.shownChanged(prev)
}

// shownChanged follows a change of the pane in focus: the one before gives
// up its keyboard grab, the window's title and the clipboard's front
// follow, and Home's status watch learns whether Home shows.
func (vw *viewerWindow) shownChanged(prev tab) {
	vw.mu.Lock()
	now := vw.shown()
	vw.mu.Unlock()
	if prev != nil && prev != now {
		prev.endGrab()
	}
	vw.retitle()
	vw.app.syncFront()
	if vw.main {
		vw.app.homeVisibilityChanged()
	}
}

// remove takes a tab out of this window. A window of its own closes when it
// has no tab left; the main window shows Home when nothing is left.
// Returns: whether the tab was here.
// Notes: call on the main thread.
func (vw *viewerWindow) remove(v tab) bool {
	vw.mu.Lock()
	i := slices.Index(vw.tabs, v)
	if i < 0 {
		vw.mu.Unlock()
		return false
	}
	vw.tabs = slices.Delete(vw.tabs, i, i+1)
	if g := vw.groupOf(v); g != nil {
		vw.leaveGroupLocked(g, v)
	}
	empty := len(vw.tabs) == 0
	if empty && !vw.main {
		// A window of its own that closes with its last pane never asks.
		vw.agreed = true
	}
	if vw.main && vw.cur == nil {
		vw.homeGroupLocked()
	}
	full := vw.full
	vw.mu.Unlock()
	v.endGrab()
	vw.bump()
	if !vw.main && vw.app.main != nil {
		vw.app.main.bump()
	}
	switch {
	case empty && !vw.main:
		if vw.win != nil {
			vw.win.Close()
		}
	case vw.main && full && v != tab(vw.app.home):
		if vw.win != nil {
			vw.win.SetFullScreen(false)
		}
	}
	vw.retitle()
	vw.app.syncFront()
	if vw.main {
		vw.app.homeVisibilityChanged()
	}
	return true
}

// retitle names the window after the pane in focus.
func (vw *viewerWindow) retitle() {
	if vw.win == nil {
		return
	}
	vw.mu.Lock()
	v := vw.shown()
	vw.mu.Unlock()
	if v != nil && v != tab(vw.app.home) {
		vw.win.SetTitle(L.ViewerTitle(v.tabTitle()))
	} else {
		vw.win.SetTitle("Kyokai")
	}
}

// moveTab moves a tab, by its tabKey, into another window (a new window of
// its own for nil), where it gets an entry of its own; moved to the window
// it is in, it leaves its group for an entry of its own. Home stays in the
// main window; a tab alone in a window of its own stays when it would only
// get a window of its own again.
// Notes: call on the main thread.
func (a *App) moveTab(key string, to *viewerWindow) {
	v := a.tabFor(key)
	if v == nil || v == tab(a.home) && to != a.main {
		return
	}
	from := v.tabWindow()
	if to == nil {
		if from != nil && !from.main {
			return
		}
		to = a.newViewerWindow()
	}
	if from == to {
		// Within the main window: out of its group into an entry of its own.
		to.mu.Lock()
		prev := to.shown()
		if g := to.groupOf(v); g != nil && g.split.root.first != nil {
			to.leaveGroupLocked(g, v)
			ng := &group{}
			ng.split.single(v)
			to.groups = append(to.groups, ng)
			to.cur = ng
		}
		to.mu.Unlock()
		to.bump()
		to.shownChanged(prev)
		return
	}
	if from != nil {
		from.remove(v)
	}
	to.add(v)
}

// tearOffTab moves a tab out of the main window into a new independent window
// positioned near screenPt (when non-zero), clamped to that display's work
// area.
// Inputs: key is the pane's tabKey; screenPt is the drop location in screen
// coordinates (zero uses the default centered placement).
// Side effects: opens a new viewerWindow when key is a non-Home main-window
// pane and moves it to screenPt.
// Notes: call on the main thread.
func (a *App) tearOffTab(key string, screenPt image.Point) {
	v := a.tabFor(key)
	if v == nil || v == tab(a.home) {
		return
	}
	if from := v.tabWindow(); from != nil && !from.main {
		return
	}
	a.moveTab(key, nil)
	to := v.tabWindow()
	if to == nil || to.win == nil || (screenPt == image.Point{}) {
		return
	}
	work := mygo.Screen.DisplayMatching(mygo.Rectangle{X: screenPt.X, Y: screenPt.Y, Width: 1, Height: 1}).WorkArea
	if work.Width <= 0 || work.Height <= 0 {
		return
	}
	b := to.win.Bounds()
	b.X = max(work.X, min(screenPt.X-b.Width/2, work.X+work.Width-b.Width))
	b.Y = max(work.Y, min(screenPt.Y-22, work.Y+work.Height-b.Height))
	to.win.SetBounds(b)
}

// insertGroupLocked moves or inserts g in vw.groups relative to target: before
// target when after is false, after target when after is true, or at the end
// when target is nil or absent.
// Notes: the caller holds vw.mu.
func (vw *viewerWindow) insertGroupLocked(g, target *group, after bool) {
	if i := slices.Index(vw.groups, g); i >= 0 {
		vw.groups = slices.Delete(vw.groups, i, i+1)
	}
	if target == nil {
		vw.groups = append(vw.groups, g)
		return
	}
	idx := slices.Index(vw.groups, target)
	if idx < 0 {
		vw.groups = append(vw.groups, g)
		return
	}
	if after {
		idx++
	}
	vw.groups = slices.Insert(vw.groups, idx, g)
}

// dropTabOnBar handles a tab or split-group pill dropped onto the main
// window's top tab bar or sidebar list: it reorders single-tab and multi-pane
// groups, extracts a tab from a split group into its own slot, or docks a
// detached window's tab back at the chosen position.
// Inputs: d is the dragged payload; to must be the main window; targetGroup is
// the hovered group (or nil for the end of the bar); after places the item
// after targetGroup rather than before it.
// Notes: call on the main thread.
func (a *App) dropTabOnBar(d tabDrag, to *viewerWindow, targetGroup *group, after bool) {
	if to == nil || !to.main {
		return
	}
	if d.key == "" && d.group != nil {
		to.mu.Lock()
		prev := to.shown()
		if !slices.Contains(to.groups, d.group) || d.group == targetGroup {
			to.mu.Unlock()
			return
		}
		to.insertGroupLocked(d.group, targetGroup, after)
		to.cur = d.group
		to.mu.Unlock()
		to.bump()
		to.shownChanged(prev)
		return
	}
	v := a.tabFor(d.key)
	if v == nil {
		return
	}
	if v == tab(a.home) {
		a.moveTab(homeKey, to)
		return
	}
	from := v.tabWindow()
	if from != to {
		if from != nil {
			from.remove(v)
		}
		to.add(v)
		if targetGroup != nil {
			to.mu.Lock()
			if g := to.groupOf(v); g != nil && g != targetGroup {
				to.insertGroupLocked(g, targetGroup, after)
			}
			to.mu.Unlock()
			to.bump()
		}
		return
	}
	to.mu.Lock()
	prev := to.shown()
	g := to.groupOf(v)
	if g == nil {
		to.mu.Unlock()
		return
	}
	if g.split.root != nil && g.split.root.first != nil {
		to.leaveGroupLocked(g, v)
		ng := &group{}
		ng.split.single(v)
		if targetGroup == g && !slices.Contains(to.groups, g) {
			targetGroup = nil
		}
		to.insertGroupLocked(ng, targetGroup, after)
		to.cur = ng
	} else {
		if g == targetGroup {
			to.mu.Unlock()
			return
		}
		to.insertGroupLocked(g, targetGroup, after)
		to.cur = g
	}
	to.mu.Unlock()
	to.bump()
	to.shownChanged(prev)
}

// attachTabDrag wires el as a drag source for tab key tk: dragging within
// Kyokai reorders tabs or splits/swaps panes, and when tearOff is true and tk
// is not Home, releasing outside Kyokai's drop targets opens a window of its
// own (tearOffTab).
func attachTabDrag(el ui.Element, a *App, tk, title string, tearOff bool) ui.Element {
	onDrag := func(on bool) {
		if a.main == nil {
			return
		}
		if on {
			a.main.setDragged(tk)
		} else {
			a.main.clearDragged(tk)
		}
	}
	el.Drag(tabDrag{key: tk}).OnDragging(onDrag)
	if tearOff && tk != homeKey {
		el.DragData(transfer.TextData(title), transfer.DragOptions{
			// Dropped where no Kyokai window took it: a window of its own;
			// a drag given up with Escape leaves the pane where it is.
			Done: func(r transfer.Result) {
				onDrag(false)
				if r.Err == nil && r.Operation == transfer.None && !r.Escaped {
					a.tearOffTab(tk, r.Point)
				}
			},
		})
	}
	return el
}

// closeTab closes a tab, which disconnects it.
func (vw *viewerWindow) closeTab(v tab) {
	if vw.remove(v) {
		v.disconnect()
	}
}

// dropTab puts a tab, by its tabKey, where it was dropped on the pane of
// target in the main window (placeLocked), bringing it from a window of
// its own first.
// Notes: call on the main thread.
func (a *App) dropTab(key string, to *viewerWindow, target tab, z dropZone) {
	v := a.tabFor(key)
	if v == nil || !to.main {
		return
	}
	if from := v.tabWindow(); from != to {
		if from != nil {
			from.remove(v)
		}
		to.addAt(v, target, z)
		return
	}
	to.mu.Lock()
	prev := to.shown()
	to.placeLocked(v, target, z)
	to.mu.Unlock()
	to.bump()
	to.shownChanged(prev)
}

// tabFor is the open pane with a tabKey (Home, a desktop, a service, a
// host's status or an AI session), or nil.
func (a *App) tabFor(key string) tab {
	if key == homeKey {
		return a.home
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if v := a.viewers[key]; v != nil {
		return v
	}
	if s := a.services[key]; s != nil {
		return s
	}
	for _, s := range a.statuses {
		if s.tabKey() == key {
			return s
		}
	}
	return nil
}

// allTabs are every open pane but Home: desktops, services, and hosts'
// status, in no order.
func (a *App) allTabs() []tab {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]tab, 0, len(a.viewers)+len(a.services)+len(a.statuses))
	for _, v := range a.viewers {
		out = append(out, v)
	}
	for _, s := range a.services {
		out = append(out, s)
	}
	for _, s := range a.statuses {
		out = append(out, s)
	}
	return out
}

// keysAway reports whether the keyboard focus is on what sends the keys to
// another computer — a desktop's picture, a service's screen or terminal —
// which then gets the window's shortcuts too (Ctrl+K in a shell).
func (vw *viewerWindow) keysAway() bool {
	vw.mu.Lock()
	tabs := slices.Clone(vw.tabs)
	vw.mu.Unlock()
	for _, v := range tabs {
		var el ui.Element
		switch v := v.(type) {
		case *viewer:
			el = v.pic
		case *serviceTab:
			v.mu.Lock()
			if v.client != nil {
				el = v.client.keys()
			}
			v.mu.Unlock()
		}
		if el.Valid() && el.Focused() {
			return true
		}
	}
	return false
}

// paneTreeKey returns a structural fingerprint of p so DynamicOn remounts the
// pane layout only when the split tree, tabs, or orientation change.
func paneTreeKey(p *pane) string {
	if p == nil {
		return ""
	}
	if p.first == nil {
		if p.tab == nil {
			return ""
		}
		return "L:" + p.tab.tabKey()
	}
	dir := "V"
	if p.across {
		dir = "H"
	}
	return dir + "(" + paneTreeKey(p.first) + "," + paneTreeKey(p.second) + ")"
}

// view is the window: the main window's sidebar and the group shown
// (shellView), a window of its own's one pane, or in full screen the pane
// in focus alone, without its header — in the theme with readable muted
// text (readableTheme).
func (vw *viewerWindow) view() {
	c := ui.Current()
	vw.ensureSigs()
	vw.app.ensureSigs()
	c.SetThemes(readableTheme(ui.LightTheme()), readableTheme(ui.DarkTheme()))
	c.Root().Style(style.Background(func() style.Color {
		if c.Vibrancy().Get() {
			return style.Transparent
		}
		return style.Palette.Surface
	}))

	// A tab not shown takes no keys (regression: a grab stayed on behind
	// Home, and keys typed there went to the other computer).
	ui.Watch(vw.rev.Get, func(uint64, uint64) {
		vw.mu.Lock()
		tabs := slices.Clone(vw.tabs)
		var g group
		if vw.cur != nil {
			g = *vw.cur
		}
		full := vw.full
		vw.mu.Unlock()
		shown := g.shownTabs()
		if full && g.split.focus != nil {
			shown = []tab{g.split.focus}
		}
		for _, v := range tabs {
			if !slices.Contains(shown, v) {
				v.syncGrab(false)
			}
		}
	})
	if vw.main {
		ui.Watch(func() [2]uint64 {
			vw.app.ensureSigs()
			return [2]uint64{vw.rev.Get(), vw.app.prefsRev.Get()}
		}, func([2]uint64, [2]uint64) {
			vw.fitLater()
		})
	}

	mode := func() string {
		vw.rev.Get()
		vw.mu.Lock()
		defer vw.mu.Unlock()
		if vw.full && vw.cur != nil && vw.cur.split.focus != nil {
			return "full:" + vw.cur.split.focus.tabKey()
		}
		if vw.main {
			return "main"
		}
		if vw.cur != nil && vw.cur.split.focus != nil {
			return "own:" + vw.cur.split.focus.tabKey()
		}
		return "empty"
	}

	ui.DynamicOn(mode, func(m string) {
		switch {
		case strings.HasPrefix(m, "full:"):
			vw.mu.Lock()
			var focus tab
			if vw.cur != nil {
				focus = vw.cur.split.focus
			}
			vw.mu.Unlock()
			if focus == nil {
				return
			}
			alone := ui.Column().Key("full").Style(style.Width(style.Fill), style.Height(style.Fill)).OnHover(func(in bool) {
				vw.mu.Lock()
				prev := vw.pointerIn
				if in {
					vw.pointerIn = focus
				} else if vw.pointerIn == focus {
					vw.pointerIn = nil
				}
				changed := vw.pointerIn != prev
				vw.mu.Unlock()
				if changed {
					vw.bumpFocus()
				}
			})
			alone.Children(func() { focus.view() })
		case m == "main":
			vw.app.shellView(vw)
		case strings.HasPrefix(m, "own:"):
			vw.mu.Lock()
			var g group
			if vw.cur != nil {
				g = *vw.cur
			}
			vw.mu.Unlock()
			if g.split.focus != nil {
				vw.tabPane(paneDraw{g: g, topLeft: g.split.focus, topRight: g.split.focus}, g.split.focus)
			}
		}
	})
}

// paneDraw is how the panes of the group shown draw: the group, the pane
// whose header starts with the sidebar's button while the sidebar is hidden,
// and the one whose header ends with the window's buttons.
type paneDraw struct {
	g        group
	topLeft  tab
	topRight tab
}

// splitsFor reports whether v's pane has room to split side by side and above
// and below (fits), as its group lays it out with none maximized; both while
// the panes' room is not known yet.
func (vw *viewerWindow) splitsFor(v tab) (across, down bool) {
	vw.mu.Lock()
	var g group
	if vw.cur != nil {
		g = *vw.cur
	}
	area := vw.area
	vw.mu.Unlock()
	room, ok := g.split.roomOf(v, area)
	if area.w <= 0 || !ok {
		return true, true
	}
	return fits(room, zoneRight), fits(room, zoneBottom)
}

// setDipScale records the window's current physical DPI scale factor.
func (vw *viewerWindow) setDipScale(scale float32) {
	if scale <= 0 {
		return
	}
	vw.mu.Lock()
	vw.dipScale = scale
	vw.mu.Unlock()
}

// paneStageSize returns the logical width, logical height (excluding the pane
// header when not full screen), and physical DPI scale factor for target's pane.
func (vw *viewerWindow) paneStageSize(target tab) (w, h, scale float32) {
	if vw == nil {
		return 0, 0, 1
	}
	vw.mu.Lock()
	area := vw.area
	scale = vw.dipScale
	full := vw.full
	var g group
	hasGroup := vw.cur != nil
	if hasGroup {
		g = *vw.cur
	}
	vw.mu.Unlock()
	if scale <= 0 {
		scale = 1
	}
	if area.w <= 0 || area.h <= 0 {
		return 0, 0, scale
	}
	room := area
	if hasGroup && target != nil {
		if r, ok := g.split.roomOf(target, area); ok && r.w > 0 && r.h > 0 {
			room = r
		}
	}
	h = room.h
	vw.mu.Lock()
	headless := target != nil && vw.inTab == target.tabKey()
	vw.mu.Unlock()
	if !full && !headless && h > paneHeaderH {
		h -= paneHeaderH
	}
	return room.w, h, scale
}

// panesView is the group shown: its panes with their dividers, or the one
// maximized alone; while a pane is dragged over them, where it may go.
func (vw *viewerWindow) panesView() {
	vw.ensureSigs()
	area := ui.Column().Key("panes").Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0))
	area.Draw(func(p *ui.Painter, _ ui.Rect) {
		vw.setDipScale(p.Scale())
	})
	areaSize := area.Size()
	ui.Watch(areaSize.Get, func(sz ui.Size, _ ui.Size) {
		ar := size{sz.Width, sz.Height}
		vw.mu.Lock()
		vw.area = ar
		vw.mu.Unlock()
		vw.areaSig.Set(ar)
	})
	// area absorbs no-op drops inside the panes container (e.g. dropping a pane
	// back onto itself or on the gap between panes) so DragData does not treat
	// the release as a tear-off outside Kyokai. Leaving area for a child drop
	// zone must not clear dragged: MyGo fires area.OnDragOver(false)
	// synchronously before zone.OnDragOver(true) (and before dataTarget on
	// native drops), which would unmount the zone and make it flicker on every
	// move; attachTabDrag and OnDrop clear dragged when the drag ends.
	area.OnDragOver(func(dr tabDrag, over bool) {
		if dr.key == "" {
			return
		}
		if over {
			vw.setDragged(dr.key)
		}
	}).OnDrop(func(dr tabDrag, _ ui.Point) {
		if dr.key == "" {
			return
		}
		vw.clearDragged(dr.key)
	})

	layoutKey := func() string {
		vw.rev.Get()
		vw.mu.Lock()
		defer vw.mu.Unlock()
		if vw.cur == nil {
			return ""
		}
		if vw.cur.zoom != nil {
			return "zoom:" + vw.cur.zoom.tabKey()
		}
		return paneTreeKey(vw.cur.split.root)
	}

	area.Children(func() {
		ui.DynamicOn(layoutKey, func(string) {
			vw.mu.Lock()
			var g group
			if vw.cur != nil {
				g = *vw.cur
			}
			ar := vw.area
			vw.mu.Unlock()
			d := paneDraw{g: g, topLeft: g.split.topLeft(), topRight: g.split.topRight()}
			if g.zoom != nil {
				d.topLeft, d.topRight = g.zoom, g.zoom
				vw.tabPane(d, g.zoom)
				return
			}
			vw.paneView(d, g.split.root, "p", ar)
		})
	})
}

// paneView draws one pane of the split in its room: a tab, or its two
// halves with the divider between them (keyed by their path in the tree),
// which stops where either half would go below its least room (Limits).
// The divider runs in the gap between floating panes, so it shows only in the
// accent while hovered or dragged: the split takes a theme whose border is
// transparent, and its halves the window's again.
func (vw *viewerWindow) paneView(d paneDraw, p *pane, path string, room size) {
	c := ui.Current()
	if p == nil {
		return
	}
	if p.first == nil {
		vw.tabPane(d, p.tab)
		return
	}
	am, bm := p.first.minRoom(), p.second.minRoom()
	if p.across {
		p.ratio = keepRoom(p.ratio, room.w, am.w, bm.w)
	} else {
		p.ratio = keepRoom(p.ratio, room.h, am.h, bm.h)
	}
	ratio := ui.NewSignal(p.ratio)
	ui.Watch(ratio.Get, func(r, _ float32) {
		vw.mu.Lock()
		p.ratio = r
		vw.mu.Unlock()
	})
	ra, rb := p.halves(room)
	quietTheme := func() *ui.Theme {
		q := *c.Theme()
		q.Border = style.Transparent
		return &q
	}
	paneTheme := func() *ui.Theme {
		if c.Theme().Dark {
			return readableTheme(ui.DarkTheme())
		}
		return readableTheme(ui.LightTheme())
	}
	first := func() {
		ui.Themed(paneTheme).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
			vw.paneView(d, p.first, path+"a", ra)
		})
	}
	second := func() {
		ui.Themed(paneTheme).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
			vw.paneView(d, p.second, path+"b", rb)
		})
	}
	ui.Themed(quietTheme).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		if p.across {
			sp := ui.SplitPercent(ratio, first, second).Limits(ui.SplitLimits{FirstMin: am.w, SecondMin: bm.w})
			sp.Key(path).Style(style.Width(style.Fill), style.Height(style.Fill))
		} else {
			sp := ui.SplitVerticalPercent(ratio, first, second).Limits(ui.SplitLimits{FirstMin: am.h, SecondMin: bm.h})
			sp.Key(path).Style(style.Width(style.Fill), style.Height(style.Fill))
		}
	})
}

// tabPane is a floating pane: rounded, on the window's material, its header
// and its tab's content; in a group of several, an accent edge on the pane
// in focus; while a pane is dragged over the main window's panes, where a
// drop would put it. The focus follows the keyboard and pointer into a pane.
// Notes: half the margin between panes goes round each pane, the other
// half round the panes (shellView): a split's divider is a line where its
// two sides meet, which then runs in the middle of the gap (paneView). A
// window of its own is its pane alone: no margin, corners or border round
// it, which would only show the window's material.
func (vw *viewerWindow) tabPane(d paneDraw, v tab) {
	key := v.tabKey()
	if !vw.main {
		vw.paneBox(d, v, ui.Column().Key("pane-"+key).Style(style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0), style.MinHeight(0), style.Overflow(style.Clip), style.Background(style.Palette.Background)), false)
		return
	}
	several := d.g.split.root != nil && d.g.split.root.first != nil && d.g.zoom == nil
	isFocused := func() bool {
		vw.focusRev.Get()
		vw.rev.Get()
		vw.mu.Lock()
		defer vw.mu.Unlock()
		return several && vw.cur != nil && vw.cur.split.focus == v
	}
	holder := ui.Column().Key("pane-at-"+key).Style(style.Width(style.Fill), style.Height(style.Fill), style.MinWidth(0), style.MinHeight(0), style.Padding(paneMargin/2))
	holder.Children(func() {
		box := ui.Column().Key("pane-"+key).Style(
			style.Grow(1), style.Width(style.Fill), style.MinWidth(0), style.MinHeight(0),
			style.Radius(paneCorner(runtime.GOOS)), style.Overflow(style.Clip),
			style.Background(style.Palette.Background),
			style.BorderWidth(func() float32 {
				if isFocused() {
					return 2
				}
				return 1
			}),
			style.BorderColor(func() style.Color {
				if isFocused() {
					return style.Palette.Accent
				}
				return style.Palette.Border
			}),
			style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: 0, Color: paneShadow}),
		)
		vw.paneBox(d, v, box, several)
	})
}

// paneBox fills a pane's box: its header and content, pointer/focus activation
// for split groups, and while another pane is dragged over the main window
// where a drop would put it (zones).
func (vw *viewerWindow) paneBox(d paneDraw, v tab, box ui.Element, several bool) {
	key := v.tabKey()
	box.OnHover(func(in bool) {
		if vw.draggedSig.Peek() != "" {
			return
		}
		vw.mu.Lock()
		prev := vw.pointerIn
		if in {
			vw.pointerIn = v
		} else if vw.pointerIn == v {
			vw.pointerIn = nil
		}
		changed := vw.pointerIn != prev
		vw.mu.Unlock()
		if changed {
			vw.bumpFocus()
		}
	})
	activate := func() {
		if vw.draggedSig.Peek() != "" {
			return
		}
		vw.mu.Lock()
		changed := vw.cur != nil && vw.cur.split.focus != v
		if changed {
			vw.cur.split.focus = v
		}
		vw.mu.Unlock()
		if changed {
			vw.bumpFocus()
			vw.retitle()
			vw.app.syncFront()
		}
	}
	// Clicking anywhere in an inactive split pane immediately focuses it so
	// clipboard sharing follows pointer interaction without needing keyboard focus.
	box.OnPressInside(activate)
	ui.Watch(func() bool { return box.FocusWithin() }, func(in, _ bool) {
		if in {
			activate()
		}
	})
	box.Children(func() {
		// In the top tab bar the pane's controls may be in its tab instead
		// (doc/en-us/gui.md, "Top tabs").
		ui.Show(func() bool { return !inTab(v) }, func() {
			vw.paneHeader(d, v)
		})
		ui.Column().Key("tab-"+key).Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0)).Children(func() { v.view() })
		if !vw.main {
			return
		}
		dropKey := func() string {
			dragged := vw.draggedSig.Get()
			if dragged == "" || dragged == key {
				return ""
			}
			ar := vw.areaSig.Get()
			return dragged + "@" + strconv.Itoa(int(ar.w)) + "x" + strconv.Itoa(int(ar.h))
		}
		ui.DynamicOn(dropKey, func(k string) {
			if k == "" {
				return
			}
			fromKey := vw.draggedSig.Peek()
			from := vw.app.tabFor(fromKey)
			if from == nil || from == v {
				return
			}
			zones, here, note := vw.zonesFor(v, from)
			for _, z := range zones {
				over := ui.NewSignal(false)
				zone := ui.Box().Key("drop-"+key+"-"+strconv.Itoa(int(z.zone))).Style(
					style.Position(style.Absolute),
					style.Left(style.Percent(z.x)), style.Top(style.Percent(z.y)),
					style.Width(style.Percent(z.w)), style.Height(style.Percent(z.h)),
					style.Radius(8), style.Align(style.Center), style.Justify(style.Center),
					style.Background(func() style.Color {
						if over.Get() {
							return style.Palette.Accent.Alpha(0.28)
						}
						return style.Transparent
					}),
					style.BorderWidth(func() float32 {
						if over.Get() {
							return 2
						}
						return 0
					}),
					style.BorderColor(style.Palette.Accent),
				)
				zone.OnDragOver(func(dr tabDrag, on bool) {
					if dr.key == "" {
						return
					}
					over.Set(on)
					if on {
						vw.setDragged(dr.key)
					}
				}).OnDrop(func(dr tabDrag, _ ui.Point) {
					over.Set(false)
					if dr.key == "" {
						return
					}
					vw.clearDragged(dr.key)
					vw.app.dropTab(dr.key, vw, v, z.zone)
				})
				// Each name in a pill of its own, readable over any picture; the
				// middle's says which way there is no room.
				name := here
				if z.zone != zoneMiddle {
					name = zoneName(z.zone)
				}
				zone.Children(func() {
					ui.Column().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(name).Style(
							style.FontSize(sizeSmall), style.FontWeight(style.Bold),
							style.TextColor(func() style.Color {
								if over.Get() {
									return style.Palette.Accent
								}
								return style.Palette.TextMuted
							}),
							style.SingleLine(true), style.Padding(4, 10), style.Radius(12),
							style.Background(style.Palette.Background),
							style.BorderWidth(1), style.BorderColor(style.Palette.Border),
						)
						if z.zone == zoneMiddle && note != "" {
							ui.Text(note).Style(
								style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted),
								style.SingleLine(true), style.Padding(4, 10), style.Radius(12),
								style.Background(style.Palette.Background),
								style.BorderWidth(1), style.BorderColor(style.Palette.Border),
							)
						}
					})
				})
			}
		})
	})
}

// zonesFor are where on v's pane the pane dragged over it (from) may go, the
// middle's name, and the note saying which way v has no room (or ""): a
// pane of v's own group only swaps places with v, a pane from elsewhere
// (another entry of the sidebar, a window of its own) goes beside v on
// each side that fits (dropZonesFor), or in v's place alone while the group
// already shows maxPanes.
func (vw *viewerWindow) zonesFor(v, from tab) ([]zoneRect, string, string) {
	vw.mu.Lock()
	var shown []tab
	if vw.cur != nil {
		shown = vw.cur.split.shownTabs() // a maximized one's too
	}
	vw.mu.Unlock()
	switch {
	case slices.Contains(shown, from):
		return dropZonesFor(false, false), L.DropSwap(), ""
	case len(shown) >= maxPanes:
		return dropZonesFor(false, false), L.DropHere(), ""
	}
	across, down := vw.splitsFor(v)
	return dropZonesFor(across, down), L.DropHere(), noRoomNote(across, down)
}

// zoneName names a drop zone where it shows on a pane.
func zoneName(z dropZone) string {
	switch z {
	case zoneLeft:
		return L.DropLeft()
	case zoneRight:
		return L.DropRight()
	case zoneTop:
		return L.DropAbove()
	case zoneBottom:
		return L.DropBelow()
	}
	return L.DropHere()
}

// noRoomNote says which way a pane has no room to split, or "".
func noRoomNote(across, down bool) string {
	switch {
	case !across:
		return L.PaneNoRoomAcross()
	case !down:
		return L.PaneNoRoomDown()
	}
	return ""
}

// noRoomHint says why a split button is greyed out: no room that way, and
// what makes it.
func noRoomHint(z dropZone) string {
	if z == zoneBottom {
		return L.PaneNoRoomDownHint()
	}
	return L.PaneNoRoomAcrossHint()
}

// paneHeader is a pane's header: while the sidebar is hidden, on the
// top-left pane first the sidebar's button, which shows it again; the
// kind's icon, the device's name and the second line, which drag the pane
// (into another place, the sidebar, or out into a window of its own) — on
// an AI session the icon in the accent, its title as the second line (typed
// in place while renamed), Rename and a pill while its task waits or is
// paused; an empty part that moves the window, with a desktop's toolbar in
// its middle when it has room (barInHead); a host's AI session's Watch its
// screen; then, in the main window, Open in a window of its own (not for
// Home), split right and split down (beside the pane: another open pane or
// the + picker), greyed out with the reason while the pane has no room for
// it, and, in a group of several, maximize or restore, and close, except
// on Home alone; in a window of its own, Back to the main window while that
// is open. The top-right pane's header ends with the window's buttons on
// Windows and Linux (unseen while Settings covers it, which shows them in
// their place); a header under the traffic lights on macOS keeps their
// room.
// headToolbarTab is a pane tab whose floating toolbar docks into the middle of
// the pane header when width allows, and into its top tab with the pane's
// other controls (desktop viewer, Remote Desktop, VNC).
type headToolbarTab interface {
	ensureBarSigs()
	barSignals() (inHead *ui.Signal[bool], headW *ui.Signal[float32], rev *ui.Signal[uint64])
	barInHead(empty float32) bool
	recordHeadW(w float32) bool
	holdInHead()
	headBar()
}

func (vw *viewerWindow) paneHeader(d paneDraw, v tab) {
	c := ui.Current()
	a := vw.app
	a.ensureSigs()
	key := v.tabKey()
	h := v.head()
	sidebarOn := func() bool {
		a.prefsRev.Get()
		a.mu.Lock()
		hidden := a.prefs.SidebarHidden && a.prefs.NavLayout != "top"
		a.mu.Unlock()
		return vw.main && hidden && v == d.topLeft
	}
	several := d.g.split.root != nil && d.g.split.root.first != nil
	head := ui.Row().Key("head-"+key).Style(
		style.Height(func() float32 {
			if !vw.main {
				h, _, _ := titleBarMetrics(c.TitleBar().Get(), paneHeaderH, paneButton)
				return h
			}
			return paneHeaderH
		}), style.NoShrink(true),
		style.Padding(func() style.Edges {
			bar := c.TitleBar().Get()
			left := float32(14)
			var topP, botP float32
			switch {
			case !vw.main && bar.Left > 0:
				left = bar.Left + 10
				_, topP, botP = titleBarMetrics(bar, paneHeaderH, paneButton)
			case sidebarOn():
				left = max(bar.Left-paneMargin+10, 8)
			}
			return style.Edges{Top: topP, Right: 8, Bottom: botP, Left: left}
		}),
		style.Gap(4), style.Align(style.Center),
	).DragWindow()
	// A narrow pane folds split right, split down and maximize into ⋯.
	headSize := head.Size()
	narrow := ui.NewMemo(func() bool {
		w := headSize.Get().Width
		return w > 0 && w < paneNarrowW
	})
	hb, _ := v.(headToolbarTab)
	head.Children(func() {
		ui.Show(sidebarOn, func() {
			b := iconButtonBase("head-sidebar", shellSidebar, L.SidebarShow())
			b.OnClick(func() {
				a.mu.Lock()
				rail := a.prefs.SidebarRail
				a.mu.Unlock()
				a.setSidebar(rail, false)
			})
			a.pickerView("head-sidebar", b)
		})
		// Too narrow even for the name and the pill, it is cut at its end
		// rather than drawn under the buttons.
		title := ui.Row().Key("head-title-"+key).Style(style.Height(style.Fill), style.Gap(8), style.Align(style.Center), style.MinWidth(0), style.Shrink(1), style.Overflow(style.Clip)).Label(func() string {
			a.uiRev.Get()
			return v.head().title
		}).OnClick(func() {})
		attachTabDrag(title, a, key, v.tabTitle(), v != tab(a.home))
		title.Children(func() {
			ui.Icon(h.icon).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
			// Room running short, the second line gives way first — it only
			// grows into what is left, so the name loses nothing to it —
			// then the name; the pill never does. Each is cut in a box of its
			// own: a text left no room would still draw its ellipsis.
			ui.Box().Style(style.MinWidth(0), style.MaxWidth(paneNameMaxW), style.Overflow(style.Clip)).Children(func() {
				ui.Text(func() string {
					a.uiRev.Get()
					return v.head().title
				}).Style(style.FontSize(sizeBody), style.FontWeight(style.Bold), style.SingleLine(true))
			})
			ui.Show(func() bool {
				a.uiRev.Get()
				return v.head().sub != ""
			}, func() {
				ui.Box().Style(style.MinWidth(0), style.Basis(0), style.Grow(1), style.Overflow(style.Clip)).Children(func() {
					ui.Text(func() string {
						a.uiRev.Get()
						return v.head().sub
					}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
			})
		})
		// The empty part moves the window; a desktop/RDP/VNC toolbar sits in its
		// middle while both sides keep barDragRoom (barInHead). Wrapping it in
		// one Basis(0)/Grow(1) container keeps mid's measured width invariant
		// whether the toolbar is docked or floating, so a widening toolbar can
		// never trigger a stale-headW unmount/remount loop.
		mid := ui.Row().Key("head-drag-"+key).Style(
			style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill),
			style.Align(style.Center), style.Overflow(style.Clip),
		).DragWindow()
		if hb != nil {
			hb.ensureBarSigs()
			inHeadSig, headWSig, barRev := hb.barSignals()
			midSize := mid.Size()
			ui.Watch(func() [3]float32 {
				return [3]float32{midSize.Get().Width, headWSig.Get(), float32(barRev.Get())}
			}, func(vals, _ [3]float32) {
				// Before the header's first layout there is nothing to go by.
				if headSize.Peek().Width <= 0 {
					return
				}
				inHeadSig.Set(hb.barInHead(vals[0]))
			})
			ui.OnCleanup(func() {
				inHeadSig.Set(false)
			})
			mid.Children(func() {
				ui.Show(inHeadSig.Get, func() {
					ui.Box().Key("head-drag-start-"+key).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).DragWindow()
					bar := ui.Row().Key("head-bar-box-"+key).Style(style.Align(style.Center), style.NoShrink(true))
					bar.Children(hb.headBar)
					vw.measureHeadBar(bar, key, hb)
					ui.Box().Key("head-drag-end-"+key).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).DragWindow()
				})
			})
		}
		vw.paneButtons(d, v, several, narrow.Get)
		// Home alone has nothing to close to: its sidebar row stays. A
		// window of its own closes with its window's ×.
		if vw.main && (v != tab(a.home) || several) {
			iconButton("head-close-"+key, paneClose, L.PaneClose(), func() {
				vw.closeTab(v)
			})
		}
		if v == d.topRight {
			// Under the Settings sheet they keep their room, unseen: the
			// sheet shows them in this very place, above the dimming.
			// In top-tab-bar mode the main window's buttons live in topTabsView.
			if !(vw.main && a.effectiveNavLayout() == "top") {
				ui.Row().Key("head-win").Style(style.Gap(4), style.Align(style.Center), style.Opacity(func() float32 {
					a.uiRev.Get()
					a.mu.Lock()
					open := vw.main && a.settingsOpen
					a.mu.Unlock()
					if open {
						return 0
					}
					return 1
				})).Children(func() {
					windowButtons("head-win", vw.win, false)
				})
			}
		}
	})
}

// backToMain moves a pane from its window of its own back into the main
// window, as an entry of its own there, and brings the main window forward.
// Notes: call on the main thread.
func (a *App) backToMain(key string) {
	a.moveTab(key, a.main)
	a.mu.Lock()
	w := a.window
	a.mu.Unlock()
	if w != nil {
		w.Show()
		w.Focus()
	}
}

// toggleZoom maximizes a pane over its group, or restores the group.
// Notes: call on the main thread.
func (vw *viewerWindow) toggleZoom(v tab) {
	vw.mu.Lock()
	if vw.cur == nil {
		vw.mu.Unlock()
		return
	}
	if vw.cur.zoom == v {
		vw.cur.zoom = nil
	} else {
		vw.cur.zoom = v
		vw.cur.split.focus = v
	}
	vw.mu.Unlock()
	vw.bump()
}

// othersFor are the open panes that may go beside a pane: Home and every
// other not shown in its group, by name.
func (vw *viewerWindow) othersFor(v tab) []tab {
	vw.mu.Lock()
	var here []tab
	if g := vw.groupOf(v); g != nil {
		here = g.split.shownTabs()
	}
	vw.mu.Unlock()
	var others []tab
	for _, o := range append([]tab{vw.app.home}, vw.app.allTabs()...) {
		if !slices.Contains(here, o) {
			others = append(others, o)
		}
	}
	slices.SortFunc(others, func(x, y tab) int { return strings.Compare(x.tabTitle(), y.tabTitle()) })
	return others
}

// foldedButtons are a narrow pane's Open in a window of its own (not for
// Home), split right, split down and maximize or restore, folded into ⋯:
// each split lists the other open panes, then
// Open a device… (the + picker beside this pane on that side); a split the
// pane has no room for is a greyed-out item saying why.
func (vw *viewerWindow) foldedButtons(d paneDraw, v tab, several bool) {
	key := v.tabKey()
	b := iconButtonBase("head-more-"+key, rowMore, L.ActionMore())
	// The menu takes the keyboard while it is open (App.menuOpened).
	chosen := vw.app.menuClosed
	b.Menu(paneMenu(vw.app, func(m *ui.Menu) {
		others := vw.othersFor(v)
		across, down := vw.splitsFor(v)
		if v != tab(vw.app.home) {
			m.Item(L.PanePopOut()).OnClick(func() {
				chosen()
				vw.app.moveTab(key, nil)
			})
		}
		for _, z := range []dropZone{zoneRight, zoneBottom} {
			label, room := L.PaneSplitRight(), across
			if z == zoneBottom {
				label, room = L.PaneSplitDown(), down
			}
			if !room {
				m.Item(label + " — " + noRoomHint(z)).Disabled(true)
				continue
			}
			m.Submenu(label, func(m *ui.Menu) {
				for _, o := range others {
					oh := o.head()
					name := oh.title
					if oh.kind != "" {
						name += " · " + oh.kind
					}
					m.Item(name).OnClick(func() {
						chosen()
						vw.app.dropTab(o.tabKey(), vw, v, z)
					})
				}
				if len(others) > 0 {
					m.Separator()
				}
				m.Item(L.PaneSplitNew()).OnClick(func() {
					chosen()
					vw.app.openPicker("fold-"+key, true, key, z)
				})
			})
		}
		if several {
			label := L.PaneMaximize()
			if d.g.zoom == v {
				label = L.PaneRestore()
			}
			m.Item(label).OnClick(func() {
				chosen()
				vw.toggleZoom(v)
			})
		}
	}))
	vw.app.pickerView("fold-"+key, b)
}

// splitButton is a header's split right or split down: the + picker,
// beside this pane on that side; with other panes open, first a menu of
// them, any of which then goes beside this one (dropTab), ending with Open
// a device… for the picker. Without room (fits) it is greyed out, its
// tooltip saying why.
func (vw *viewerWindow) splitButton(v tab, z dropZone) {
	icon, label := paneSplitRight, L.PaneSplitRight()
	if z == zoneBottom {
		icon, label = paneSplitDown, L.PaneSplitDown()
	}
	id := strconv.Itoa(int(z)) + "-" + v.tabKey()
	hasRoom := ui.NewMemo(func() bool {
		vw.areaSig.Get()
		vw.rev.Get()
		across, down := vw.splitsFor(v)
		if z == zoneBottom {
			return down
		}
		return across
	})
	open := ui.NewSignal(false)
	b := iconButtonBase("head-split-"+id, icon, label).Disabled(func() bool {
		return !hasRoom.Get()
	}).Tooltip(func() string {
		if !hasRoom.Get() {
			return noRoomHint(z)
		}
		return label
	})
	pick := func() { vw.app.openPicker("split-"+id, true, v.tabKey(), z) }
	b.OnClick(func() {
		if !hasRoom.Peek() {
			return
		}
		if len(vw.othersFor(v)) == 0 {
			pick()
		} else {
			open.Set(!open.Peek())
		}
	})
	// Close if the pane shrinks too small to split; tell App when the menu
	// takes or frees the keyboard.
	ui.Watch(hasRoom.Get, func(room, _ bool) {
		if !room && open.Peek() {
			open.Set(false)
		}
	})
	ui.Watch(open.Get, func(isOpen, was bool) {
		if isOpen == was {
			return
		}
		vw.mu.Lock()
		if isOpen {
			vw.menu = id
		} else if vw.menu == id {
			vw.menu = ""
		}
		vw.mu.Unlock()
		if isOpen {
			vw.app.menuOpened()
		} else {
			vw.app.menuClosed()
		}
	})
	// A choice can remount the button (a pane going beside this one changes
	// the top tab holding it) before the watch above sees the list close:
	// the list is closed then all the same.
	ui.OnCleanup(func() {
		vw.mu.Lock()
		was := vw.menu == id
		if was {
			vw.menu = ""
		}
		vw.mu.Unlock()
		if was {
			vw.app.menuClosed()
		}
	})
	row := func(key string, icon *ui.SVG, title, kind string, onClick func()) {
		r := ui.ButtonBase().Key(key).Style(
			style.Padding(6, 8), style.Radius(8), style.Width(style.Fill),
			style.Hover(style.Background(style.Palette.SurfaceHover)),
		).Label(title).OnClick(onClick)
		r.Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Icon(icon).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
				ui.Text(title).Style(style.SingleLine(true))
				if kind != "" {
					ui.Text(kind).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				}
			})
		})
	}
	ui.Popover(b, open, func(_ ui.Element) {
		ui.Column().Style(style.Width(splitMenuW), style.Padding(6), style.Gap(2)).Children(func() {
			for _, o := range vw.othersFor(v) {
				oh := o.head()
				row("split-to-"+id+"-"+o.tabKey(), oh.icon, oh.title, oh.kind, func() {
					open.Set(false)
					vw.app.dropTab(o.tabKey(), vw, v, z)
				})
			}
			ui.Divider()
			row("split-new-"+id, shellPlus, L.PaneSplitNew(), "", func() {
				open.Set(false)
				pick()
			})
		})
	})
	vw.app.pickerView("split-"+id, b)
}

// iconButton is a borderless icon button of a pane's header or the
// sidebar, named for assistive technology by its tooltip.
func iconButton(key string, icon *ui.SVG, label string, onClick func()) ui.Element {
	return iconButtonBase(key, icon, label).OnClick(onClick)
}

// iconButtonBase is iconButton's element, for a menu anchored to it.
func iconButtonBase(key string, icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase().Key(key).Style(
		style.Width(paneButton), style.Height(paneButton), style.Radius(7),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
	).Label(label).Tooltip(label)
	b.Children(func() { ui.Icon(icon).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted)) })
	return b
}

// disconnect ends the viewer's connection, as closing its pane does.
func (v *viewer) disconnect() {
	// Closed first, then the session read: a connect answered meanwhile
	// sees the tab closed and closes its session itself (redial).
	v.close()
	id := v.session()
	// Noted here, on the main thread, before any status that still lists
	// it as connected reaches syncViewers.
	v.app.dropSession(id)
	go v.app.closeSession(id)
}

// tabKey is the viewer's tab's identity: the Device ID, a further desktop
// pane's desktopKey, or the device's NanoKVM key (serviceKey).
func (v *viewer) tabKey() string {
	if v.kvm {
		return serviceKey(v.device, serviceNanokvm)
	}
	return desktopKey(v.device, v.n)
}

// desktopKey is a device's desktop pane's tabKey: the Device ID for its
// first, "<device>/desktop/<n>" for a further one from 2.
func desktopKey(device string, n int) string {
	if n > 1 {
		return device + "/desktop/" + strconv.Itoa(n)
	}
	return device
}

// prefsKey is where the viewer's settings are kept: its tabKey, the
// device's further desktop panes sharing their first's.
func (v *viewer) prefsKey() string {
	if v.kvm {
		return v.tabKey()
	}
	return v.device
}

// tabTitle names the viewer's tab: the device's name and Device ID.
func (v *viewer) tabTitle() string { return v.title }

// head is the viewer's pane header: the desktop's icon, the device's name
// with its Device ID beside it.
func (v *viewer) head() paneHead {
	title, sub := splitTitle(v.title)
	if v.kvm {
		return paneHead{icon: kindNanokvm, title: title, sub: sub, kind: L.ServiceNanokvm(), device: v.device}
	}
	kind := L.PaneDesktop()
	if v.screen > 0 {
		// A pane kept to one of the host's displays names it, so that the
		// device's panes tell apart.
		kind = L.ViewerDisplayN(strconv.Itoa(v.screen))
	}
	return paneHead{icon: kindDesktop, title: title, sub: sub, kind: kind, device: v.device}
}

// splitTitle parts a device's title (deviceTitle) into its name and its
// Device ID; a device without a name has its Device ID alone.
func splitTitle(s string) (name, id string) {
	if name, id, ok := strings.Cut(s, " · "); ok {
		return name, id
	}
	return s, ""
}

// tabWindow is the window the viewer's tab is in, nil once it closed.
func (v *viewer) tabWindow() *viewerWindow { return v.home.Load() }

// setTabWindow records the window the viewer's tab moved to.
func (v *viewer) setTabWindow(w *viewerWindow) { v.home.Store(w) }
