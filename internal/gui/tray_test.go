package gui

import (
	"github.com/YuanZhe-99/MyGo-UI/tray"

	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestTrayFooterReachable ensures long device lists cannot push window controls
// outside the flyout across languages and representative tray widths.
func TestTrayFooterReachable(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	a := demoApp(t)
	for i := range 18 {
		a.status.Sessions = append(a.status.Sessions, localapi.SessionInfo{ID: uint64(i + 1), Role: "host", State: "connected", DeviceID: "111222333", Peer: localapi.About{Name: "Desktop in the design studio"}})
	}
	for _, lang := range preferenceLanguages() {
		i18n.SetLocaleFunc(func() string { return lang })
		tt := ui.NewTester(a.trayPanelView, trayPanelW, trayPanelMaxH)
		for _, width := range []float32{320, 340, 348, 376, 380} {
			tt.Resize(width, trayPanelMaxH)
			tt.Frame()
			tt.Frame()
			for _, label := range []string{L.TrayPanelOpen(), L.NavSettings(), L.TrayPanelQuit()} {
				r, ok := tt.Find(label)
				if !ok || r.W <= 0 || r.H <= 0 || r.X < 0 || r.X+r.W > width+.5 || r.Y+r.H > trayPanelMaxH+.5 {
					tt.Close()
					t.Fatalf("%s %v, footer action %q outside flyout at %+v", lang, width, label, r)
				}
			}
		}
		tt.Close()
	}
}

func TestTrayClickRouter(t *testing.T) {
	type step struct {
		name      string
		run       func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), setOpen func(bool))
		wantOpen  int
		wantClose int
		wantFocus int
	}

	cases := []step{
		{
			name: "two slow clicks while the main thread is busy are separate actions",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), _ func(bool)) {
				r.Click()
				advance(time.Second)
				r.Click()
				fireAll()
			},
			wantOpen:  1,
			wantClose: 1,
		},
		{
			name: "closed single click opens after 250ms delay",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), _ func(bool)) {
				r.Click()
				advance(tray.DoubleClickWindow)
				fireAll()
			},
			wantOpen: 1,
		},
		{
			name: "open single click closes immediately",
			run: func(r *tray.ClickRouter, _ func(time.Duration), fireAll func(), setOpen func(bool)) {
				setOpen(true)
				r.Click()
				fireAll()
			},
			wantClose: 1,
		},
		{
			name: "closed double click focuses window with zero panel flash",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), _ func(bool)) {
				r.Click()
				advance(80 * time.Millisecond)
				r.Click()
				// Even if the stale timer callback already sat in the main-thread queue,
				// timerGen must reject it so the panel never opens.
				fireAll()
			},
			wantOpen:  0,
			wantFocus: 1,
		},
		{
			name: "open double click closes panel then focuses window",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), setOpen func(bool)) {
				setOpen(true)
				r.Click()
				setOpen(false)
				advance(100 * time.Millisecond)
				r.Click()
				fireAll()
			},
			wantClose: 1,
			wantFocus: 1,
		},
		{
			name: "macOS NSPopover PanelClosed before OnClick focuses window on quick second click",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), _ func(bool)) {
				// System closed popover before delivering OnClick.
				r.PanelClosed()
				advance(20 * time.Millisecond)
				r.Click()
				fireAll()
			},
			wantOpen:  0,
			wantFocus: 1,
		},
		{
			name: "right click cancels pending single click and closes open panel",
			run: func(r *tray.ClickRouter, advance func(time.Duration), fireAll func(), setOpen func(bool)) {
				r.Click()
				advance(50 * time.Millisecond)
				r.RightClick()
				fireAll()
				setOpen(true)
				r.RightClick()
			},
			wantOpen:  0,
			wantClose: 1,
			wantFocus: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
			open := false
			var opens, closes, focuses int
			var timers []func()
			r := tray.NewScheduledRouter(func() { opens++; open = true }, func() { closes++; open = false }, func() { focuses++ }, func() bool { return open }, func() time.Time { return now }, func(_ time.Duration, fn func()) func() { timers = append(timers, fn); return nil })
			advance := func(d time.Duration) { now = now.Add(d) }
			fireAll := func() {
				q := timers
				timers = nil
				for _, fn := range q {
					fn()
				}
			}
			setOpen := func(v bool) { open = v }
			tc.run(r, advance, fireAll, setOpen)
			if opens != tc.wantOpen || closes != tc.wantClose || focuses != tc.wantFocus {
				t.Fatalf("got open=%d close=%d focus=%d, want open=%d close=%d focus=%d",
					opens, closes, focuses, tc.wantOpen, tc.wantClose, tc.wantFocus)
			}
		})
	}
}

func TestTrayPanelViewRender(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	checkClean := func(t *testing.T, label string, tt *ui.Tester) {
		t.Helper()
		if u := tt.Untracked(); len(u) > 0 {
			t.Fatalf("%s: unexpected untracked reads: %v", label, u)
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			t.Fatalf("%s: unexpected owned writes: %v", label, w)
		}
		if s := tt.StaticEffects(); len(s) > 0 {
			t.Fatalf("%s: unexpected static effects: %v", label, s)
		}
	}

	// 1. Normal state: Device ID, waiting request (Handle in main window ONLY),
	// active connections, recent devices, Copy timer feedback, zero password leak.
	a := demoApp(t)
	a.syncLater = true
	a.password = "SECRET-PASS-999"
	a.status.Requests = []localapi.HostRequest{{
		ID: 42, DeviceID: "318204775",
		About: localapi.About{Name: "Studio Mac", OS: "macos"},
	}}
	a.status.Sessions = []localapi.SessionInfo{
		{ID: 7, Role: "host", State: "connected", DeviceID: "902114360", Peer: localapi.About{Name: "NUC"}},
		{ID: 8, Role: "controller", State: "connected", DeviceID: "577820041", Peer: localapi.About{Name: "Office PC"}},
	}
	tt := ui.NewTester(a.trayPanelView, trayPanelW, 520)
	defer tt.Close()
	tt.SetDark(false)
	tt.Frame()
	checkClean(t, "normal-light", tt)
	saveTestShot(t, "tray-panel-light", tt.Image())
	tt.SetDark(true)
	tt.Frame()
	checkClean(t, "normal-dark", tt)
	saveTestShot(t, "tray-panel-dark", tt.Image())
	tt.SetDark(false)
	tt.Frame()

	if _, ok := tt.Find(L.TrayPanelHandleInWindow()); !ok {
		t.Fatal("expected Handle in the main window button for waiting request")
	}
	if _, ok := tt.Find("Accept"); ok {
		t.Fatal("tray panel must never offer direct Accept for connection requests")
	}
	if _, ok := tt.Find("SECRET-PASS-999"); ok {
		t.Fatal("tray panel must never display a password")
	}
	if _, ok := tt.Find(L.TrayPanelControllingHere()); !ok {
		t.Fatal("expected active host session row")
	}
	if _, ok := tt.Find(L.TrayPanelMyConnection()); !ok {
		t.Fatal("expected active outgoing session row")
	}
	// Copy button flips to Copied and reverts via c.After.
	if err := tt.Click(L.ActionCopy()); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("✓ " + L.Copied()); !ok {
		t.Fatal("expected Copied confirmation after clicking Copy")
	}
	tt.Advance(trayCopyFeedback + 50*time.Millisecond)
	tt.Frame()
	if _, ok := tt.Find(L.ActionCopy()); !ok {
		t.Fatal("expected Copy label restored after feedback timer")
	}
	checkClean(t, "after-copy", tt)

	// 2. Empty recent devices state.
	aEmpty := demoApp(t)
	aEmpty.syncLater = true
	aEmpty.status.Recent = nil
	aEmpty.status.Sessions = nil
	aEmpty.status.Requests = nil
	ttEmpty := ui.NewTester(aEmpty.trayPanelView, trayPanelW, 420)
	defer ttEmpty.Close()
	ttEmpty.Frame()
	if _, ok := ttEmpty.Find(L.TrayPanelNoDevices()); !ok {
		t.Fatal("expected empty recent devices message")
	}
	checkClean(t, "empty", ttEmpty)

	// 3. Engine stopped / offline state.
	aOff := demoApp(t)
	aOff.syncLater = true
	aOff.connected = false
	aOff.engineErr = "stopped"
	aOff.status = nil
	ttOff := ui.NewTester(aOff.trayPanelView, trayPanelW, 320)
	defer ttOff.Close()
	ttOff.Frame()
	if _, ok := ttOff.Find(L.TrayPanelEngineStopped()); !ok {
		t.Fatal("expected Engine stopped label when offline")
	}
	checkClean(t, "offline", ttOff)
}

// TestTrayPanelDualWindowLifecycle is the core multi-window signal-isolation
// regression test: opening and closing the tray quick panel must never wipe
// or break the main window's signals, buttons, or toast expiration.
func TestTrayPanelDualWindowLifecycle(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	a := demoApp(t)
	a.syncLater = true
	a.clock = func() time.Time { return now }
	a.visible = true

	// Mount main window view and tray panel simultaneously.
	mainTT := ui.NewTester(a.MainView, 1280, 800)
	defer mainTT.Close()
	trayTT := ui.NewTester(a.trayPanelView, trayPanelW, 500)
	mainTT.Frame()
	trayTT.Frame()

	// App.update refreshes both views simultaneously.
	a.update(func() {
		a.status.DeviceID = "999888777"
	})
	mainTT.Frame()
	trayTT.Frame()
	if _, ok := trayTT.Find("999 888 777"); !ok {
		t.Fatal("tray panel did not refresh on App.update")
	}
	if _, ok := mainTT.Find("999 888 777"); !ok {
		t.Fatal("main window did not refresh on App.update")
	}

	// Closing the tray panel removes only its own signal bundle and leaves
	// the main window completely interactive.
	trayTT.Close()
	remaining := len(a.traySigs.Snapshot())
	if remaining != 0 {
		t.Fatalf("expected traySigs cleaned up on panel close, got %d", remaining)
	}
	a.openSettings(pageGeneral)
	mainTT.Frame()
	if _, ok := mainTT.Find(L.SettingsGeneral()); !ok {
		t.Fatal("main window stopped updating after tray panel closed")
	}
	a.mu.Lock()
	a.settingsOpen = false
	a.mu.Unlock()
	a.bumpUI()
	mainTT.Frame()

	// Core toast scenario: main window pops Toast -> hide main window -> toast
	// timer expires -> open & close quick panel -> re-show main window ->
	// expired toast must be gone and main window buttons still respond.
	a.update(func() {
		a.setToast("Temporary notice", false)
	})
	mainTT.Frame()
	if _, ok := mainTT.Find("Temporary notice"); !ok {
		t.Fatal("expected toast visible on main window before hide")
	}

	a.SetVisible(false)
	now = now.Add(5 * time.Second) // toast expired while hidden

	trayTT2 := ui.NewTester(a.trayPanelView, trayPanelW, 500)
	trayTT2.Frame()
	trayTT2.Close()

	a.SetVisible(true)
	mainTT.Frame()
	if _, ok := mainTT.Find("Temporary notice"); ok {
		t.Fatal("expired toast lingered after hide -> tray panel toggle -> show")
	}
	// Verify main window still reacts to updates after the full cycle.
	a.update(func() {
		a.setToast("Fresh notice", false)
	})
	mainTT.Frame()
	if _, ok := mainTT.Find("Fresh notice"); !ok {
		t.Fatal("main window failed to render new toast after tray panel cycle")
	}
}
