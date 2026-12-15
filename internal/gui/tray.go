package gui

import (
	_ "embed"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

//go:embed assets/tray.png
var trayGlyph []byte

// trayGlyphBlack is the glyph for light taskbars on Windows, which shows
// tray icons as they are (macOS tints the template itself).
//
//go:embed assets/tray-black.png
var trayGlyphBlack []byte

const (
	// trayDoubleClickWindow is the disambiguation window separating a single
	// left click (toggle quick panel) from a double click (focus main window).
	trayDoubleClickWindow = 250 * time.Millisecond
	// trayPanelW and trayPanelMaxH bound the native tray quick panel flyout.
	trayPanelW    float32 = 340
	trayPanelMaxH float32 = 540
	// trayPanelMaxRecent limits the quick panel's recent devices list.
	trayPanelMaxRecent = 4
	// trayCopyFeedback is how long the Copied confirmation shows on Copy.
	trayCopyFeedback = 1500 * time.Millisecond
)

// trayIcon is the glyph that shows on the current taskbar.
func trayIcon(light bool) []byte {
	if light {
		return trayGlyphBlack
	}
	return trayGlyph
}

// trayClickRouter is a main-thread-only state machine that disambiguates
// single left-clicks (toggle quick panel), double left-clicks (focus main
// window with zero panel flash), and right-clicks (cancel timer, close panel,
// open native menu).
type trayClickRouter struct {
	now         func() time.Time
	after       func(time.Duration, func())
	openPanel   func()
	closePanel  func()
	focusWindow func()
	panelOpen   func() bool

	timerGen uint64
	pending  bool
	closedAt time.Time
}

// newTrayClickRouter wires a trayClickRouter onto the main thread using
// mygo.RunOnMain for delayed single-click callbacks.
func newTrayClickRouter(openPanel, closePanel, focusWindow func(), panelOpen func() bool) *trayClickRouter {
	return &trayClickRouter{
		now: time.Now,
		after: func(d time.Duration, fn func()) {
			time.AfterFunc(d, func() { mygo.RunOnMain(fn) })
		},
		openPanel:   openPanel,
		closePanel:  closePanel,
		focusWindow: focusWindow,
		panelOpen:   panelOpen,
	}
}

// Click handles one left click on the tray icon (main thread only).
func (r *trayClickRouter) Click() {
	if r == nil {
		return
	}
	now := r.now()
	if r.panelOpen() {
		r.Cancel()
		r.closedAt = now
		r.closePanel()
		return
	}
	if r.pending {
		r.Cancel()
		r.closedAt = time.Time{}
		r.focusWindow()
		return
	}
	if !r.closedAt.IsZero() && now.Sub(r.closedAt) <= trayDoubleClickWindow {
		r.closedAt = time.Time{}
		r.focusWindow()
		return
	}
	r.pending = true
	r.timerGen++
	gen := r.timerGen
	r.after(trayDoubleClickWindow, func() { r.fire(gen) })
}

// fire runs when the single-click timer expires on the main thread. A stale
// timer generation (already cancelled or superseded) is ignored.
func (r *trayClickRouter) fire(gen uint64) {
	if !r.pending || gen != r.timerGen {
		return
	}
	r.pending = false
	if !r.panelOpen() {
		r.openPanel()
	}
}

// PanelClosed records that the quick panel closed (including macOS NSPopover
// dismissing before OnClick fires when clicking the menu bar icon).
func (r *trayClickRouter) PanelClosed() {
	if r == nil {
		return
	}
	r.closedAt = r.now()
}

// RightClick cancels any pending single-click timer and closes an open quick
// panel before the native context menu pops up.
func (r *trayClickRouter) RightClick() {
	if r == nil {
		return
	}
	r.Cancel()
	r.closedAt = time.Time{}
	if r.panelOpen() {
		r.closePanel()
	}
}

// Cancel invalidates any pending single-click timer without changing closedAt.
func (r *trayClickRouter) Cancel() {
	if r == nil || !r.pending {
		return
	}
	r.pending = false
	r.timerGen++
}

// trayPanelSignals isolates a mounted quick panel's reactive subscriptions
// from the main window's signal tree so closing the panel never disturbs main
// window updates or cleanup.
type trayPanelSignals struct {
	rev *ui.Signal[uint64]
}

// initTraySignals registers an isolated signal bundle for a mounted quick
// panel and removes only itself in ui.OnCleanup (never touching App.uiRev,
// App.statusRev, App.prefsRev, App.toastRev, or App.window).
func (a *App) initTraySignals() *trayPanelSignals {
	ts := &trayPanelSignals{rev: ui.NewSignal(uint64(0))}
	a.mu.Lock()
	a.traySigs = append(a.traySigs, ts)
	a.mu.Unlock()
	ui.OnCleanup(func() {
		a.mu.Lock()
		a.traySigs = slices.DeleteFunc(a.traySigs, func(x *trayPanelSignals) bool { return x == ts })
		a.mu.Unlock()
	})
	return ts
}

// bumpTrayPanels notifies every mounted quick panel instance.
func (a *App) bumpTrayPanels() {
	a.mu.Lock()
	sigs := slices.Clone(a.traySigs)
	a.mu.Unlock()
	for _, ts := range sigs {
		bumpSignal(ts.rev)
	}
}

// Tray owns the status icon, its click/double-click router, its native
// right-click menu, and the anchored quick panel flyout. It never shows a
// password.
type Tray struct {
	app    *App
	tray   *mygo.Tray
	router *trayClickRouter
	panel  *mygo.Window
	last   string
	// light is whether the black glyph is shown (a light taskbar).
	light bool
}

// trayUsesPersistentMenu reports whether the current platform's tray protocol
// requires the native menu to stay attached (Linux StatusNotifierItem). On
// Windows and macOS a permanent menu swallows left clicks, so the menu is
// attached only transiently inside OnRightClick.
func trayUsesPersistentMenu(goos string) bool {
	return goos == "linux"
}

// NewTray creates the status icon and binds left-click / double-click /
// right-click handling (main thread). Returns nil when the desktop has no
// tray; closing the window then quits.
func (a *App) NewTray() *Tray {
	light := lightTaskbar()
	t, err := mygo.NewTray(mygo.TrayOptions{Icon: trayIcon(light), IconIsTemplate: true, ToolTip: "Kyokai"})
	if err != nil {
		return nil
	}
	tr := &Tray{app: a, tray: t, last: "-", light: light}
	tr.router = newTrayClickRouter(tr.openPanel, tr.ClosePanel, a.Focus, tr.isPanelOpen)
	t.OnClick(func() { tr.router.Click() })
	if !trayUsesPersistentMenu(runtime.GOOS) {
		t.OnRightClick(tr.onRightClick)
	}
	tr.Refresh()
	return tr
}

// isPanelOpen reports whether the quick panel flyout is currently open.
func (t *Tray) isPanelOpen() bool {
	if t == nil {
		return false
	}
	t.app.mu.Lock()
	open := t.panel != nil
	t.app.mu.Unlock()
	return open
}

// panelWindow returns the currently open quick panel window, or nil.
func (t *Tray) panelWindow() *mygo.Window {
	if t == nil {
		return nil
	}
	t.app.mu.Lock()
	defer t.app.mu.Unlock()
	return t.panel
}

// trayStatusText returns the non-secret status line shown in the tray tooltip
// and native menu (Device ID when connected, otherwise Starting…).
func (a *App) trayStatusText() string {
	a.mu.Lock()
	id := ""
	if a.status != nil && a.connected {
		id = a.status.DeviceID
	}
	a.mu.Unlock()
	if id != "" {
		return L.TrayDeviceID(groupDigits(id))
	}
	return L.EngineStarting()
}

// buildMenu constructs the native tray context menu (no password). On Linux
// it includes a "Quick panel" toggle item for panels without left-click
// activation.
func (t *Tray) buildMenu() *mygo.Menu {
	a := t.app
	status := a.trayStatusText()
	items := []*mygo.MenuItem{
		{Label: status, Disabled: true},
		mygo.Separator(),
	}
	if trayUsesPersistentMenu(runtime.GOOS) {
		items = append(items, &mygo.MenuItem{
			Label: L.TrayQuickPanel(),
			Click: func(*mygo.MenuItem, *mygo.Window) { t.TogglePanel() },
		})
	}
	items = append(items,
		&mygo.MenuItem{Label: L.TrayShow(), Click: func(*mygo.MenuItem, *mygo.Window) { a.Focus() }},
		&mygo.MenuItem{Label: L.TrayQuit(), Click: func(*mygo.MenuItem, *mygo.Window) { a.Quit() }},
	)
	return mygo.NewMenu(items)
}

// onRightClick cancels any pending click timer, closes the quick panel, and
// pops up the native menu transiently so Windows/macOS left clicks remain
// unintercepted.
func (t *Tray) onRightClick() {
	if t == nil {
		return
	}
	t.router.RightClick()
	t.tray.SetMenu(t.buildMenu())
	defer t.tray.SetMenu(nil)
	t.tray.PopUpMenu()
}

// TogglePanel opens the quick panel when closed or closes it when open (main
// thread).
func (t *Tray) TogglePanel() {
	if t == nil {
		return
	}
	if t.isPanelOpen() {
		t.ClosePanel()
		return
	}
	t.openPanel()
}

// openPanel creates and displays the native flyout quick panel anchored to the
// tray icon, excluded from capture according to Hide Kyokai from capture, and
// wakes status watching while the main window is hidden (main thread).
func (t *Tray) openPanel() {
	if t == nil || t.isPanelOpen() {
		return
	}
	a := t.app
	a.ensureSigs()
	p := mygo.NewFlyout(mygo.FlyoutOptions{
		Tray:       t.tray,
		Placement:  mygo.PlacementBottom,
		Gap:        6,
		Width:      int(trayPanelW),
		Height:     320,
		FitContent: true,
		MinWidth:   int(trayPanelW),
		MaxWidth:   int(trayPanelW),
		MaxHeight:  int(trayPanelMaxH),
		Focusable:  true,
		Shadow:     true,
		Popover:    true,
		Content:    ui.View(a.trayPanelView),
	})
	a.mu.Lock()
	showInCapture := a.prefs.ShowInCapture
	t.panel = p
	a.trayPanelOpen = true
	a.mu.Unlock()
	p.SetContentProtection(!showInCapture)
	p.OnClosed(func() {
		a.mu.Lock()
		changed := t.panel == p
		if changed {
			t.panel = nil
			a.trayPanelOpen = false
		}
		a.mu.Unlock()
		t.router.PanelClosed()
		if changed {
			a.homeVisibilityChanged()
		}
	})
	a.homeVisibilityChanged()
	p.Show()
}

// ClosePanel cancels any pending click timer and destroys an open quick panel
// (main thread).
func (t *Tray) ClosePanel() {
	if t == nil {
		return
	}
	t.router.Cancel()
	t.app.mu.Lock()
	p := t.panel
	t.panel = nil
	wasOpen := t.app.trayPanelOpen
	t.app.trayPanelOpen = false
	t.app.mu.Unlock()
	if p != nil {
		p.Destroy()
	}
	if wasOpen {
		t.app.homeVisibilityChanged()
	}
}

// Destroy closes any open quick panel, cancels timers, and tears down the
// status icon (main thread).
func (t *Tray) Destroy() {
	if t == nil {
		return
	}
	t.ClosePanel()
	t.tray.Destroy()
}

// Refresh swaps the glyph when the taskbar turned light or dark, updates the
// tooltip, and on Linux rebuilds the persistent StatusNotifierItem menu when
// the Device ID or language changed (main thread).
func (t *Tray) Refresh() {
	if t == nil {
		return
	}
	if light := lightTaskbar(); light != t.light {
		t.light = light
		_ = t.tray.SetIcon(trayIcon(light), true)
	}
	status := t.app.trayStatusText()
	key := status + L.TrayShow() + L.TrayQuickPanel()
	if key == t.last {
		return
	}
	t.last = key
	t.tray.SetToolTip("Kyokai — " + status)
	if trayUsesPersistentMenu(runtime.GOOS) {
		t.tray.SetMenu(t.buildMenu())
	}
}

// trayPanelSurface wraps the quick panel content in platform-appropriate
// chrome: transparent on macOS NSPopover (vibrancy), solid without duplicate
// corners/border on Windows 11 DWM, and solid with rounded border on Linux
// and headless tests.
func trayPanelSurface(c *ui.Context, body func()) {
	ui.Column().Key("tray-panel-root").Style(
		style.Width(style.Fill),
		style.Background(style.Transparent),
	).Children(func() {
		ui.Column().Key("tray-panel-surface").Style(
			style.Width(style.Fill),
			style.Overflow(style.Clip),
			style.Background(func() style.Color {
				if c.Vibrancy().Get() {
					return style.Transparent
				}
				return c.Theme().Surface
			}),
			style.Radius(func() float32 {
				if c.Vibrancy().Get() || runtime.GOOS == "windows" {
					return 0
				}
				return cardRadius
			}),
			style.BorderWidth(func() float32 {
				if c.Vibrancy().Get() || runtime.GOOS == "windows" {
					return 0
				}
				return 1
			}),
			style.BorderColor(style.Palette.Border),
		).Children(body)
	})
}

// trayPanelSnapshot is a single-lock read of everything trayPanelView needs,
// ensuring consistent first-frame measurement and zero implicit reads of main
// window signals.
type trayPanelSnapshot struct {
	connected   bool
	deviceID    string
	onlineNets  int
	requests    []localapi.HostRequest
	hostConns   []localapi.SessionInfo
	myConns     []localapi.SessionInfo
	recent      []trayRecentItem
	prefs       Prefs
	engineErr   string
	starting    bool
	openDevices map[string]bool
}

type trayRecentItem struct {
	deviceID string
	name     string
	os       string
	online   bool
	about    localapi.About
}

func (a *App) snapshotTrayPanel() trayPanelSnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	snap := trayPanelSnapshot{
		connected:   a.connected && a.status != nil,
		prefs:       a.prefs,
		engineErr:   a.engineErr,
		starting:    !a.connected && a.engineErr == "",
		openDevices: make(map[string]bool, len(a.viewers)),
	}
	for _, v := range a.viewers {
		snap.openDevices[v.device] = true
	}
	if !snap.connected {
		return snap
	}
	st := a.status
	snap.deviceID = st.DeviceID
	for _, ns := range st.Network.Networks {
		if ns.State == "connected" {
			snap.onlineNets++
		}
	}
	if snap.onlineNets == 0 && st.Network.State == "connected" {
		snap.onlineNets = 1
	}
	snap.requests = slices.Clone(st.Requests)
	for _, s := range st.Sessions {
		if s.State != "connected" && s.State != "reconnecting" && s.State != "connecting" && s.State != "waiting" {
			continue
		}
		if s.Role == "host" {
			snap.hostConns = append(snap.hostConns, s)
		} else if s.Role == "controller" {
			snap.myConns = append(snap.myConns, s)
		}
	}
	onlineSet := map[string]bool{}
	for _, nd := range st.Network.Devices {
		onlineSet[nd.DeviceID] = true
	}
	for _, r := range st.Recent {
		if len(snap.recent) >= trayPanelMaxRecent {
			break
		}
		about := a.prefs.named(r.DeviceID, r.About)
		name, _ := whoIs(about, r.DeviceID)
		online := onlineSet[r.DeviceID] || len(r.Routes) > 0
		snap.recent = append(snap.recent, trayRecentItem{
			deviceID: r.DeviceID,
			name:     name,
			os:       about.OS,
			online:   online,
			about:    about,
		})
	}
	return snap
}

// trayPanelView renders the native tray quick panel using isolated
// trayPanelSignals (never touching App.uiRev/statusRev/prefsRev/toastRev).
// Never displays passwords and never offers Accept/Decline for connection
// requests (opening the main window's full confirmation card instead).
func (a *App) trayPanelView() {
	c := ui.Current()
	sig := a.initTraySignals()
	copied := ui.NewSignal(false)
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
			cancelCopy = nil
		}
	})

	trayPanelSurface(c, func() {
		ui.Dynamic(func() {
			sig.rev.Get()
			snap := a.snapshotTrayPanel()

			// 1. Header: Kyokai + status + Device ID (with Copy; never password).
			ui.Column().Key("tray-hdr").Style(
				style.Width(style.Fill),
				style.Padding(14, 14, 12, 14),
				style.Gap(8),
				style.BorderWidth(0, 0, 1, 0),
				style.BorderColor(style.Palette.Border),
			).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text("Kyokai").Style(style.FontWeight(style.Semibold), style.FontSize(14), style.Grow(1))
					statusDot, statusText := style.Palette.Warning, L.TrayPanelEngineStopped()
					switch {
					case snap.starting:
						statusDot, statusText = style.Palette.TextMuted, L.EngineStarting()
					case snap.connected && snap.onlineNets == 1:
						statusDot, statusText = style.Palette.Success, L.TrayPanelOnlineOne()
					case snap.connected && snap.onlineNets > 1:
						statusDot, statusText = style.Palette.Success, L.TrayPanelOnline(strconv.Itoa(snap.onlineNets))
					case snap.connected:
						statusDot, statusText = style.Palette.Success, L.CardOnline()
					}
					ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(statusDot))
						ui.Text(statusText).Style(style.FontSize(sizeSmall), style.TextColor(statusDot))
					})
				})

				if !snap.connected {
					msg := L.TrayPanelEngineStoppedHint()
					if snap.starting {
						msg = L.EngineStarting()
					}
					ui.Text(msg).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				} else if snap.deviceID != "" {
					idText := groupDigits(snap.deviceID)
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.TrayPanelDeviceID()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
							ui.Text(idText).Style(style.FontSize(18), style.FontWeight(style.Semibold), style.FontFeatures("tnum"))
						})
						lbl := func() string {
							if copied.Get() {
								return "✓ " + L.Copied()
							}
							return L.ActionCopy()
						}
						ui.Button(lbl).Key("tray-copy-id").OnClick(func() {
							raw := snap.deviceID
							c.WriteClipboard(raw)
							copied.Set(true)
							if cancelCopy != nil {
								cancelCopy()
							}
							cancelCopy = c.After(trayCopyFeedback, func() {
								copied.Set(false)
							})
						})
					})
				}
			})

			// 2. Scrollable middle body: requests, active connections, recent devices.
			ui.Column().Key("tray-body").Style(style.Width(style.Fill), style.Gap(2), style.Padding(4, 0)).Children(func() {
				// Waiting connection requests: ONLY "Handle in the main window…".
				for _, req := range snap.requests {
					name, _ := whoIs(snap.prefs.named(req.DeviceID, req.About), req.DeviceID)
					key := "tray-req-" + itoa(req.ID)
					ui.Column().Key(key).Style(
						style.Margin(6, 10, 4, 10),
						style.Padding(10, 12),
						style.Gap(8),
						style.Radius(paneRadius),
						style.Background(style.Palette.Warning.Alpha(0.14)),
						style.BorderWidth(1),
						style.BorderColor(style.Palette.Warning.Alpha(0.38)),
					).Children(func() {
						ui.Text(L.TrayPanelRequestTitle(name)).Style(style.FontWeight(style.Medium), style.FontSize(13))
						ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
							ui.PrimaryButton(L.TrayPanelHandleInWindow()).Key(key + "-open").OnClick(func() {
								a.mu.Lock()
								a.settingsOpen = false
								a.mu.Unlock()
								a.bumpUI()
								a.Focus()
							})
						})
					})
				}

				// Active connections (host sessions here + my outgoing sessions).
				if len(snap.hostConns) > 0 || len(snap.myConns) > 0 {
					ui.Text(L.TrayPanelConnections()).Style(
						style.FontSize(sizeSmall),
						style.TextColor(style.Palette.TextMuted),
						style.Padding(8, 14, 4, 14),
					)
					for _, s := range snap.hostConns {
						sid := s.ID
						name, _ := whoIs(snap.prefs.named(s.DeviceID, s.Peer), s.DeviceID)
						key := "tray-host-" + itoa(sid)
						ui.Row().Key(key).Style(style.Width(style.Fill), style.Padding(6, 14), style.Gap(8), style.Align(style.Center)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(name).Style(style.FontSize(13), style.SingleLine(true))
								ui.Text(L.TrayPanelControllingHere()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.Warning))
							})
							ui.Button(L.ActionDisconnect()).Key(key + "-disc").OnClick(func() {
								go func() { _, _ = a.requestWith(localapi.Request{Type: localapi.RequestClose, ID: sid}) }()
							})
						})
					}
					for _, s := range snap.myConns {
						sid, dev := s.ID, s.DeviceID
						name, _ := whoIs(snap.prefs.named(s.DeviceID, s.Peer), s.DeviceID)
						key := "tray-mine-" + itoa(sid)
						ui.Row().Key(key).Style(style.Width(style.Fill), style.Padding(6, 14), style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(name).Style(style.FontSize(13), style.SingleLine(true))
								ui.Text(L.TrayPanelMyConnection()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
							})
							ui.Button(L.ActionOpen()).Key(key + "-open").OnClick(func() {
								a.Focus()
								if v := a.viewerFor(dev); v != nil {
									if w := v.home.Load(); w != nil {
										w.show(v)
									}
								}
							})
							ui.Button(L.ActionDisconnect()).Key(key + "-disc").OnClick(func() {
								go a.closeSession(sid)
							})
						})
					}
				}

				// Recent devices (up to 4) when engine is connected.
				if snap.connected {
					ui.Text(L.TrayPanelRecent()).Style(
						style.FontSize(sizeSmall),
						style.TextColor(style.Palette.TextMuted),
						style.Padding(8, 14, 4, 14),
					)
					if len(snap.recent) == 0 {
						ui.Text(L.TrayPanelNoDevices()).Style(
							style.FontSize(sizeSmall),
							style.TextColor(style.Palette.TextMuted),
							style.Padding(4, 14, 8, 14),
						)
					}
					for _, dev := range snap.recent {
						item := dev
						key := "tray-dev-" + item.deviceID
						sub := L.CardOffline()
						dotCol := style.Palette.TextMuted
						if item.online {
							dotCol = style.Palette.Success
							sub = L.CardOnline()
							if item.os != "" {
								sub += " · " + item.os
							}
						}
						ui.Row().Key(key).Style(style.Width(style.Fill), style.Padding(6, 14), style.Gap(8), style.Align(style.Center)).Children(func() {
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(item.name).Style(style.FontSize(13), style.SingleLine(true))
								ui.Row().Style(style.Align(style.Center), style.Gap(5)).Children(func() {
									ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(dotCol))
									ui.Text(sub).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								})
							})
							ui.Button(L.ActionConnect()).Key(key + "-go").Disabled(!item.online).OnClick(func() {
								a.Focus()
								a.connectDevice(item.deviceID, "", item.about)
							})
						})
					}
				}
			})

			// 3. Footer: Open Kyokai / Settings / Quit.
			ui.Row().Key("tray-footer").Style(
				style.Width(style.Fill),
				style.Padding(8, 10),
				style.Gap(6),
				style.Align(style.Center),
				style.BorderWidth(1, 0, 0, 0),
				style.BorderColor(style.Palette.Border),
			).Children(func() {
				ui.Button(L.TrayPanelOpen()).Key("tray-open-main").OnClick(func() {
					a.Focus()
				})
				ui.Button(L.NavSettings()).Key("tray-open-settings").OnClick(func() {
					a.openSettings(pageGeneral)
					a.Focus()
				})
				ui.Row().Style(style.Grow(1))
				ui.Button(L.TrayPanelQuit()).Key("tray-quit").OnClick(func() {
					a.Quit()
				})
			})
		})
	})
}
