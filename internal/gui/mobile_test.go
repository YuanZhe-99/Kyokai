package gui

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestSessionNoticeMetadata keeps remote titles out of the channel label and
// stops the foreground service when a user opts out or all sessions end.
func TestSessionNoticeMetadata(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	titles := []string{"Desk\nLab", "Terminal"}
	if text, channel := sessionNotice(false, titles); text != "" || channel != "" {
		t.Fatal("disabled service has a notice")
	}
	if text, channel := sessionNotice(true, nil); text != "" || channel != "" {
		t.Fatal("inactive demand would keep the service running")
	}
	for _, lang := range preferenceLanguages() {
		i18n.SetLocaleFunc(func() string { return lang })
		body, channel := sessionNotice(true, titles)
		if channel == "" || channel != L.MobileOpenSessions() || body != strings.Join(titles, ", ") {
			t.Errorf("%s notice mixed channel and session names", lang)
		}
	}
}

// TestMobileInputLifetime exercises real key, native pointer and navigation events on a mounted stage.
func TestMobileInputLifetime(t *testing.T) {
	stubMobileKeepAwake(t)
	for _, mode := range []string{"sheet", "rotate", "background", "back", "mouse", "close", "swap", "readonly", "heldMouse", "localMouse", "localDirect"} {
		t.Run(mode, func(t *testing.T) {
			a := demoApp(t)
			a.syncLater = true
			a.initMobile()
			ms := a.mobile
			local := mode == "localMouse" || mode == "localDirect"
			if local || mode == "readonly" {
				ms.host = nil
			} else {
				ms.host = &mockTouchHost{}
			}
			if mode == "localDirect" {
				a.prefs.PointerMode = "touch"
			}
			a.prefs.KeepBackgroundSessions = true
			v := a.newViewer("657365333", localapi.About{Name: "Desk", OS: "windows"}, desktopWant, false, 0)
			v.phase = localapi.SessionInfo{ID: 1, State: "connected", Peer: localapi.About{Name: "Desk", OS: "windows"}}
			v.control = mode != "readonly"
			v.start = videoStart{Width: 1920, Height: 1080}
			v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 9)))
			ms.activeSession = v.tabKey()
			tt := ui.NewTester(a.MobileView, 844, 390)
			defer tt.Close()
			tt.Frame()
			tt.Frame()
			v.out = make(chan []byte, 16)
			if mode == "close" {
				v.close()
				if ms.views[v.tabKey()] != nil {
					t.Error("closed session still owns its input sinks")
				}
				return
			}
			if mode == "swap" {
				swap := true
				v.swap = &swap
				tt.Resize(390, 844)
				tt.Frame()
				tt.Frame()
				if err := tt.Click("Ctrl"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				if err := tt.Click("c"); err != nil {
					t.Fatal(err)
				}
				if len(v.out) == 0 {
					t.Fatal("no Ctrl+C input")
				}
				if e := decodeQueuedInput(t, <-v.out); e.Code != 0xE05B || !e.Down {
					t.Errorf("Ctrl swap: %+v", e)
				}
				return
			}
			if mode == "readonly" {
				tt.PressButton(ui.Point{X: 300, Y: 180}, 0, 1)
				tt.ReleaseButton(ui.Point{X: 300, Y: 180}, 0)
				if len(v.out) != 0 || v.move != nil {
					t.Errorf("local pointer sent to read-only viewer: %d packets", len(v.out))
				}
				return
			}
			if local {
				buttons := func() []inputEvent {
					var events []inputEvent
					for len(v.out) > 0 {
						if e := decodeQueuedInput(t, <-v.out); e.Action != "move" {
							events = append(events, e)
						}
					}
					return events
				}
				point := ui.Point{X: 300, Y: 180}
				if mode == "localDirect" {
					tt.PressButton(point, 0, 1)
					tt.ReleaseButton(ui.Point{X: 500, Y: 180}, 0)
					got := buttons()
					if len(got) != 2 || got[0].Action != "down" || got[1].Action != "up" || got[1].X <= got[0].X {
						t.Fatalf("direct release must use the final position: %+v", got)
					}
				}
				tt.PressButton(point, 1, 1)
				ms.menuSheetOpen = true
				ms.bump()
				tt.Frame()
				got := buttons()
				if len(got) != 2 || got[0].Action != "down" || got[1].Action != "up" || got[0].Button != 1 || got[1].Button != 1 {
					t.Fatalf("local mouse button events when covered: %+v", got)
				}
				ms.menuSheetOpen = false
				ms.bump()
				tt.Frame()
				tt.ReleaseButton(point, 1)
				if len(v.out) != 0 {
					t.Fatal("late local release reached the uncovered picture")
				}
				return
			}
			if mode == "mouse" || mode == "heldMouse" {
				h := ms.touchHandler
				if h == nil {
					t.Fatal("capture unavailable")
				}
				h(androidhost.RawTouch{Kind: "mouse", Phase: "down", X: 300, Y: 180, Buttons: 2})
				if mode == "mouse" {
					h(androidhost.RawTouch{Kind: "mouse", Phase: "up", X: 300, Y: 180, Buttons: 0})
				} else {
					ms.menuSheetOpen = true
					ms.bump()
					tt.Frame()
				}
				if len(v.out) != 2 {
					t.Fatalf("got %d mouse packets", len(v.out))
				}
				down, up := decodeQueuedInput(t, <-v.out), decodeQueuedInput(t, <-v.out)
				if down.Button != 1 || up.Button != 1 || up.Action != "up" {
					t.Errorf("wrong button released: %+v %+v", down, up)
				}
				return
			}
			tt.KeyPress(0, ui.KeyK)
			if len(v.out) != 1 || !decodeQueuedInput(t, <-v.out).Down {
				t.Fatal("active key did not reach the host")
			}
			switch mode {
			case "sheet":
				ms.menuSheetOpen = true
				ms.bump()
			case "rotate":
				tt.Resize(390, 844)
			case "background":
				a.mobileEnterBackground()
			case "back":
				ms.activeSession = ""
				ms.bump()
			}
			tt.Frame()
			tt.Frame()
			if len(v.out) != 1 {
				t.Errorf("key release count %d", len(v.out))
			} else if e := decodeQueuedInput(t, <-v.out); e.Down || e.Code != usKeyMap["k"].code {
				t.Errorf("release %+v", e)
			}
			if mode == "rotate" {
				tt.KeyPress(0, ui.KeyA)
				ms.menuSheetOpen = true
				ms.bump()
				tt.Frame()
				if len(v.out) != 2 {
					t.Fatalf("covering the rotated picture produced %d packets, want press and release", len(v.out))
				}
				down, up := decodeQueuedInput(t, <-v.out), decodeQueuedInput(t, <-v.out)
				if !down.Down || up.Down || down.Code != usKeyMap["a"].code || down.Code != up.Code {
					t.Errorf("key after rotation: %+v %+v", down, up)
				}
			}
			if mode == "sheet" || mode == "background" {
				tt.KeyPress(0, ui.KeyA)
				tt.KeyRelease(0, ui.KeyA)
				if len(v.out) != 0 || ms.touchHandler != nil {
					t.Errorf("covered viewer still accepts input: %d packets, capture=%t", len(v.out), ms.touchHandler != nil)
				}
				if mode == "sheet" {
					ms.menuSheetOpen = false
					ms.bump()
				} else {
					fakeClipIO(t, func() string { t.Error("read clipboard without a grant"); return "" }, func(string) { t.Error("unexpected clipboard write") })
					a.mobileEnterForeground()
					if len(v.out) != 1 || !strings.Contains(string(<-v.out), `"type":"clipboard-use"`) {
						t.Fatal("foreground did not restore clipboard ownership cleanly")
					}
				}
				tt.Frame()
				tt.Frame()
				tt.KeyRelease(0, ui.KeyK)
				tt.KeyPress(0, ui.KeyA)
				tt.KeyRelease(0, ui.KeyA)
				if len(v.out) != 2 || ms.touchHandler == nil {
					t.Errorf("wrong input after resume: %d packets, capture=%t", len(v.out), ms.touchHandler != nil)
				}
			}
		})
	}
}

// mobileInputDesk records what each connection in a reused service tab receives.
type mobileInputDesk struct {
	fakeRemoteDesk
	buttons []uint8
	keys    []bool
}

// pointer records the button mask sent with each movement or click.
func (d *mobileInputDesk) pointer(_, _ int, buttons uint8) error {
	d.buttons = append(d.buttons, buttons)
	return nil
}

// key records each key press and release on this connection.
func (d *mobileInputDesk) key(_ remoteKey, down bool) error {
	d.keys = append(d.keys, down)
	return nil
}

// TestMobileServiceTheme follows appearance changes while the connection is pending.
func TestMobileServiceTheme(t *testing.T) {
	a := demoApp(t)
	a.ensureSigs()
	a.initMobile()
	s := &serviceTab{app: a, service: serviceRDP, phase: svcConnecting}
	tt := ui.NewTester(func() { a.mobileDesktopServiceViewer(s) }, 390, 640)
	defer tt.Close()
	tt.SetReduceMotion(true)
	for _, dark := range []bool{false, true, false} {
		tt.SetDark(dark)
		tt.Frame()
		// Sample the top bar's empty margin, away from text and icons.
		got := tt.Image().RGBAAt(2, 2)
		if want := a.mobilePaletteForDark(dark).Surface; !near(got, want) {
			t.Fatalf("dark=%t: connection bar color %v, want %v", dark, got, want)
		}
	}
}

// TestMobileServiceReconnect replaces the client in a mounted tab while the user holds a key and a mouse button.
func TestMobileServiceReconnect(t *testing.T) {
	for _, tc := range []struct {
		service string
		local   bool
	}{{serviceRDP, false}, {serviceVNC, false}, {serviceRDP, true}, {serviceVNC, true}} {
		name := tc.service
		if tc.local {
			name += "/local"
		}
		t.Run(name, func(t *testing.T) {
			a := demoApp(t)
			a.syncLater = true
			a.initMobile()
			if tc.local {
				a.mobile.host = nil
				a.prefs.PointerMode = "touch"
			} else {
				a.mobile.host = &mockTouchHost{}
			}
			a.prefs.SplitKeyboard = true
			const device = "111222333"
			s := &serviceTab{app: a, device: device, service: tc.service, key: serviceKey(device, tc.service)}
			a.services[s.key] = s
			a.mobile.activeSession = s.key
			connect := func() *mobileInputDesk {
				desk := &mobileInputDesk{}
				sc := newScreen(s)
				sc.desk = desk
				sc.resize(320, 180)
				sc.bm = ui.NewBitmap(sc.pics[0])
				s.settle(sc, nil, nil)
				s.bump()
				return desk
			}
			old := connect()
			tt := ui.NewTester(a.MobileView, 904, 1000)
			defer tt.Close()
			tt.Frame()
			tt.Frame()
			if tc.local {
				point := ui.Point{X: 300, Y: 180}
				tt.PressButton(point, 1, 1)
				next := connect()
				tt.Frame()
				tt.Frame()
				tt.ReleaseButton(point, 1)
				if !slices.Equal(old.buttons, []uint8{4, 0}) || len(next.buttons) != 0 {
					t.Errorf("local mouse masks on old and new clients: %v, %v", old.buttons, next.buttons)
				}
				return
			}
			first := a.mobile.touchHandler
			if first == nil {
				t.Fatal("initial picture did not accept input")
			}
			down := androidhost.RawTouch{Kind: "mouse", Phase: "down", Buttons: 2, X: 300, Y: 180}
			up := androidhost.RawTouch{Kind: "mouse", Phase: "up", X: 300, Y: 180}
			first(down)
			tt.KeyPress(0, ui.KeyK)
			next := connect()
			tt.Frame()
			tt.Frame()
			current := a.mobile.touchHandler
			if current == nil {
				t.Fatal("replacement picture did not accept input")
			}
			// A callback held by the retired picture must no longer accept a gesture.
			first(down)
			first(up)
			current(up)
			tt.KeyRelease(0, ui.KeyK)
			current(down)
			current(up)
			tt.KeyPress(0, ui.KeyA)
			tt.KeyRelease(0, ui.KeyA)
			for _, zone := range []int{1, 2} {
				current(androidhost.RawTouch{Kind: "touch", Zone: zone, Phase: "down", X: 100, Y: 100})
				current(androidhost.RawTouch{Kind: "touch", Zone: zone, Phase: "move", X: 125, Y: 100})
				current(androidhost.RawTouch{Kind: "touch", Zone: zone, Phase: "up", X: 125, Y: 100})
			}
			if !slices.Equal(old.buttons, []uint8{4, 0}) || !slices.Equal(next.buttons, []uint8{4, 0, 0, 0}) {
				t.Errorf("pointer masks on old and new clients: %v, %v", old.buttons, next.buttons)
			}
			if !slices.Equal(old.keys, []bool{true, false}) || !slices.Equal(next.keys, []bool{true, false}) {
				t.Errorf("keys on old and new clients: %v, %v", old.keys, next.keys)
			}
			if writes := tt.OwnedWrites(); len(writes) != 0 {
				t.Errorf("signal writes while rebuilding the service viewer: %v", writes)
			}
		})
	}
}

// TestMobileCacheScope simulates a missing native host without touching the real cache.
func TestMobileCacheScope(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"LOCALAPPDATA", "XDG_CACHE_HOME", "HOME"} {
		t.Setenv(name, dir)
	}
	cache, err := os.UserCacheDir()
	if err != nil || !strings.HasPrefix(cache, dir) {
		t.Skip("no isolated cache")
	}
	other := filepath.Join(cache, "received", "another-app.txt")
	if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	a := new(App)
	a.initMobile()
	if b, err := os.ReadFile(other); err != nil || string(b) != "keep" {
		t.Error("startup removed another application's file")
	}
	src := filepath.Join(dir, "clipboard.txt")
	if err := os.WriteFile(src, []byte("copy"), 0600); err != nil {
		t.Fatal(err)
	}
	got := a.mobileHandleHostClipboard(clipPacket{Paths: []string{src}})
	if len(got) != 1 || filepath.Dir(filepath.Dir(got[0])) != filepath.Join(cache, "Kyokai", "received") {
		t.Error("received file escaped application cache")
	}
}

// TestMobileSplitHinge covers both rail placements, high-density screens and
// a stale fold outside the current window during a rotation.
func TestMobileSplitHinge(t *testing.T) {
	for _, tc := range []struct {
		x, scale    float32
		start, end  int
		master, gap float32
	}{
		{0, 1, 448, 456, 448, 8}, {89, 2, 896, 912, 359, 8}, {89, 2, 896, 896, 359, 1}, {0, 1, 940, 960, 296, 1}, {0, 2, 0, 0, 296, 1},
	} {
		w, gap := mobileSplitWidths(ui.Rect{X: tc.x, W: 800}, tc.scale, tc.start, tc.end, 296, .43)
		if w != tc.master || gap != tc.gap {
			t.Errorf("split %+v produced %v + %v", tc, w, gap)
		}
	}
}

// TestMobileAdaptiveInsets follows the same screen across IME and hinge transitions.
func TestMobileAdaptiveInsets(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.prefs.NavPlacement = "side_on_wide"
	var inset float32
	tt := ui.NewTester(func() {
		a.MobileView()

		padding := a.mobileScrollPadding(0, 0)
		ui.Effect(func() { inset = padding().Bottom })
	}, 390, 840)
	defer tt.Close()
	tt.SetReduceMotion(true)
	tt.Frame()
	for _, tc := range []struct{ bottom, want float32 }{{119, 92}, {120, 16}, {121, 16}} {
		tt.SetInsets(0, 0, tc.bottom, 0)
		tt.Frame()
		if inset != tc.want {
			t.Errorf("inset %v reserves %v, want %v", tc.bottom, inset, tc.want)
		}
	}
	tt.SetInsets(0, 0, 24, 0)
	tt.Resize(620, 990)
	tt.Frame()
	if inset != 92 {
		t.Errorf("tall portrait reserves %v, want 92", inset)
	}
	tt.Resize(560, 800)
	a.mobile.posture = androidhost.Posture{HalfOpened: true, Orientation: "vertical"}
	a.mobile.bump()
	tt.Frame()
	if inset != 20 {
		t.Errorf("vertical hinge reserves %v, want 20", inset)
	}
	a.mobile.posture = androidhost.Posture{HalfOpened: true, Orientation: "horizontal"}
	a.mobile.bump()
	tt.Frame()
	if inset != 92 {
		t.Errorf("horizontal fold reserves %v, want 92", inset)
	}
	tt.Resize(960, 420)
	tt.Frame()
	if inset != 92 {
		t.Errorf("short landscape window reserves %v, want 92", inset)
	}
}

// TestMobilePredictiveBack exercises real route gestures and session input ownership.
func TestMobilePredictiveBack(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	ms := a.mobile
	th := &mockTouchHost{}
	ms.host = th
	ms.selectedDev = "657365333"
	v := makeMobileConnectedViewer(t, a, ms.selectedDev, 1920, 1080)
	tt := ui.NewTester(a.MobileView, 390, 844)
	defer tt.Close()
	settle := func(path string) {
		t.Helper()
		tt.Frame()
		tt.Advance(time.Second)
		tt.Frame()
		if got := ms.router.Path(); got != path {
			t.Fatalf("got route %s, want %s", got, path)
		}
	}
	settle("/session")
	u := ms.views[v.tabKey()]
	if u == nil || !u.kbOpen {
		t.Fatal("no keyboard in portrait session")
	}
	tt.Key(0, ui.KeyBack)
	settle("/session")
	if u.kbOpen {
		t.Fatal("Back did not dismiss the keyboard")
	}
	ms.clipSheetOpen = true
	ms.bump()
	settle("/session")
	// Android offers Escape to the top modal before forwarding Back to a page.
	tt.Key(0, ui.KeyEscape)
	settle("/session")
	if ms.clipSheetOpen {
		t.Fatal("Back did not dismiss the clipboard")
	}
	gesture := ms.router.BeginBack()
	if gesture == nil {
		t.Fatal("session preview unavailable")
	}
	gesture.Update(.4)
	tt.Frame()
	gesture.Cancel()
	settle("/session")
	if ms.activeSession != v.tabKey() || !th.captured {
		t.Fatal("cancel lost the active viewer or its input")
	}
	ms.router.BeginBack().Finish()
	settle("/device")
	if ms.activeSession != "" || ms.selectedDev == "" || th.captured {
		t.Fatal("Back leaked input or skipped device details")
	}
	ms.router.BeginBack().Finish()
	settle("/")
	if ms.selectedDev != "" || ms.router.BeginBack() != nil {
		t.Fatal("root intercepted Back")
	}
	ms.router.Forward()
	settle("/")
	ms.navTab, ms.settingsOpen, ms.settingsPage = 2, true, mobSetDevice
	ms.bump()
	settle("/settings")
	ms.router.BeginBack().Finish()
	settle("/")
	if ms.settingsOpen {
		t.Fatal("settings page survived committed pop")
	}
}

// TestMobileModalAndWideBack keeps Back inside full-screen editors and split selections.
func TestMobileModalAndWideBack(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	ms := a.mobile
	ms.selectedDev = "657365333"
	tt := ui.NewTester(a.MobileView, 904, 900)
	defer tt.Close()
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	if ms.selectedDev != "" {
		t.Error("wide selection did not accept Back")
	}
	ms.arrangeSheetOpen = true
	ms.bump()
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if ms.arrangeSheetOpen {
		t.Error("display overlay blocked Back")
		ms.arrangeSheetOpen = false
		ms.bump()
	}
	a.openMobileProfileEditor(DisplayProfile{Name: "Draft"}, true)
	tt.Frame()
	tt.Key(0, ui.KeyEscape)
	if ms.profEditOpen {
		t.Error("profile overlay blocked Back")
	}
}

// TestMobileHiddenStatus keeps the latest engine snapshot without hidden redraws.
func TestMobileHiddenStatus(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.ensureSigs()
	a.syncLater = true
	a.SetVisible(true)
	var text string
	frames := 0
	tt := ui.NewTester(func() {
		ui.Effect(func() { a.statusRev.Get(); a.mu.Lock(); text = a.status.DeviceID; a.mu.Unlock(); frames++ })
	}, 390, 844)
	defer tt.Close()
	tt.Frame()
	initial := frames
	a.SetVisible(false)
	for _, id := range []string{"643212345", "643212346"} {
		a.updateStatus(func() { a.status.DeviceID = id })
		tt.Frame()
	}
	if frames != initial {
		t.Error("hidden status pushes caused redraws")
	}
	a.SetVisible(true)
	tt.Frame()
	if frames != initial+1 || text != "643212346" {
		t.Fatalf("resume displayed %q in %d refreshes", text, frames-initial)
	}
}

// TestMobileVerticalFold keeps a book-style hinge from opening a tabletop keyboard.
func TestMobileVerticalFold(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.prefs.LaptopMode = true
	a.prefs.AutoKeyboard = new(false)
	a.mobile.posture = androidhost.Posture{HalfOpened: true, Orientation: "vertical"}
	makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	tt := ui.NewTester(a.MobileView, 904, 900)
	defer tt.Close()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleButton, "Space"); ok {
		t.Fatal("vertical fold consumed half of the remote desktop for the keyboard")
	}
}

// TestMobilePartialPalette guards against transparent controls when system colors are incomplete.
func TestMobilePartialPalette(t *testing.T) {
	for _, dark := range []bool{false, true} {
		mc := resolveMobileColors(dark, androidhost.MaterialPalette{Available: true, PrimaryLight: 0xffffffff, PrimaryDark: 0xff000000})
		if mc.Surface.A != 255 || mc.OnPrimary.A != 255 || mc.KbTray.A != 255 || contrast(mc.OnPrimary, mc.Primary) < 4.5 {
			t.Errorf("dark=%v: missing or unreadable colors", dark)
		}
	}
}

func TestMobileViewsResponsiveAndLocales(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{
		{"phone", 390, 844},
		{"foldable", 904, 1000},
		{"tablet", 1280, 800},
	}
	locales := []string{"en", "zh-Hans", "zh-Hant", "ja"}
	defer i18n.SetLocaleFunc(nil)

	for _, loc := range locales {
		loc := loc
		i18n.SetLocaleFunc(func() string { return loc })
		for _, sz := range sizes {
			a := demoApp(t)
			a.initMobile()
			a.net = netState{loaded: true}
			a.keys = keysState{loaded: true}
			a.status.Network.State = "online"
			a.status.Recent = []localapi.RecentDevice{
				{
					DeviceID: "657365333",
					Last:     1797400000,
					Features: []string{"wake", "tunnel", "nanokvm"},
					Saved:    localapi.Saved{Password: true, SSH: true},
					About:    localapi.About{Name: "Studio Mac", Maker: "Apple", Model: "Mac14,13", OS: "macos"},
				},
			}
			a.status.Network.Devices = []localapi.NetworkDevice{
				{DeviceID: "657365333", Path: "direct", LatencyMS: 8},
			}
			a.prefs.MobileRecentTargets = []string{"657 365 333", "192.168.1.20:47310"}

			tt := ui.NewTester(a.MobileView, float32(sz.w), float32(sz.h))

			// 1. Devices list & Device detail.
			tt.Frame()
			a.mobile.selectedDev = "657365333"
			a.mobile.bump()
			tt.Frame()

			// 2. Sessions tab + Clipboard history sheet.
			a.mobile.navTab = 1
			a.mobile.clipSheetOpen = true
			a.mobile.bump()
			tt.Frame()
			a.mobile.clipSheetOpen = false
			a.mobile.bump()

			// 3. Settings menu & sub-pages.
			a.mobile.navTab = 2
			a.mobile.settingsOpen = false
			a.mobile.bump()
			tt.Frame()
			a.mobile.settingsOpen = true
			for _, pg := range []mobileSettingsPage{
				mobSetDevice, mobSetNetworks, mobSetKeys,
				mobSetInput, mobSetAppearance, mobSetDiagnostics, mobSetAbout,
			} {
				a.mobile.settingsPage = pg
				a.mobile.bump()
				tt.Frame()
			}

			// 4. Connected full-screen desktop viewer + keyboard + menu sheet.
			v := a.newViewer("657365333", localapi.About{Name: "Studio Mac", OS: "macos"}, desktopWant, false, 0)
			v.mu.Lock()
			v.phase = localapi.SessionInfo{State: "connected", DeviceID: "657365333", Peer: localapi.About{Name: "Studio Mac", OS: "macos"}}
			v.start = videoStart{Codec: "hevc", Width: 1920, Height: 1080}
			v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 36)))
			v.control = true
			v.mu.Unlock()
			a.mobile.activeSession = v.tabKey()
			a.mobile.bump()
			tt.Frame()

			if u := a.mobile.views[v.tabKey()]; u != nil {
				u.kbOpen = true
				u.bump()
				tt.Frame()
				a.prefs.SplitKeyboard = true
				a.bumpPrefs()
				tt.Frame()
				a.mobile.menuSheetOpen = true
				a.mobile.bump()
				tt.Frame()
				a.mobile.menuSheetOpen = false
				a.mobile.bump()
			}
		}
	}
}

func TestMiniTermANSI(t *testing.T) {
	var title string
	m := newMiniTerm(40, 6, func(s string) { title = s }, nil)
	m.Feed([]byte("\x1b]0;user@host:~/repo\x07hello\r\n\x1b[32mworld\x1b[0m"))
	if title != "user@host:~/repo" {
		t.Fatalf("title = %q, want user@host:~/repo", title)
	}
	lines, _, _ := m.Lines()
	if len(lines) < 2 || lines[0] != "hello" {
		t.Fatalf("unexpected lines: %v", lines)
	}
}

func TestMobileToolbarTouchAndIMEInsets(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.net = netState{loaded: true}
	a.keys = keysState{loaded: true}

	tt := ui.NewTester(a.MobileView, 390, 844)
	tt.SetInsets(24, 0, 20, 0)
	tt.Frame()

	// TopBar should sit right below the 24dp status-bar inset (not double-padded to 48dp).
	devsRect, ok := tt.Find("Devices")
	if !ok {
		t.Fatal("Devices header not found")
	}
	if devsRect.Y > 48 {
		t.Fatalf("TopBar double-padded: Devices Y = %.1f, want <= 48", devsRect.Y)
	}
	if _, ok := tt.Find("Settings"); !ok {
		t.Fatal("bottom navigation bar missing when IME is closed")
	}

	// Opening the soft keyboard (bottom inset > 120dp) hides the bottom bar and avoids double padding.
	tt.SetInsets(24, 0, 320, 0)
	tt.Frame()
	if _, ok := tt.Find("Settings"); ok {
		t.Fatal("bottom navigation bar stayed visible over open IME keyboard")
	}

	// Connected viewer: touching the floating Keyboard button must click it rather than stage swallowing it.
	off := false
	a.prefs.AutoKeyboard = &off
	tt.SetInsets(24, 0, 20, 0)
	v := a.newViewer("657365333", localapi.About{Name: "Studio Mac", OS: "macos"}, desktopWant, false, 0)
	v.mu.Lock()
	v.phase = localapi.SessionInfo{State: "connected", DeviceID: "657365333", Peer: localapi.About{Name: "Studio Mac", OS: "macos"}}
	v.start = videoStart{Codec: "hevc", Width: 1920, Height: 1080}
	v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 36)))
	v.control = true
	v.mu.Unlock()
	a.mobile.activeSession = v.tabKey()
	a.mobile.bump()
	tt.Frame()
	tt.Frame() // second frame after LayoutBounds settles toolbar coordinates

	kbRect, ok := tt.Find("Keyboard")
	if !ok {
		t.Fatal("floating toolbar Keyboard button not found")
	}
	cx, cy := kbRect.X+kbRect.W/2, kbRect.Y+kbRect.H/2
	tt.FingerDown(ui.Point{X: cx, Y: cy})
	tt.FingerUp(ui.Point{X: cx, Y: cy})
	tt.Frame()

	u := a.mobile.views[v.tabKey()]
	if u == nil || !u.kbOpen {
		t.Fatal("tapping floating toolbar Keyboard button was swallowed and did not open keyboard")
	}
}

func TestMobileCompactSettingsDrilldownAndSessionOrder(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	a.net = netState{loaded: true}
	a.keys = keysState{loaded: true}
	a.status.Recent = []localapi.RecentDevice{
		{
			DeviceID: "111222333",
			Features: []string{"tunnel"},
			About:    localapi.About{Name: "Linux Box", OS: "linux"},
		},
	}
	a.status.Watching = []localapi.Watched{
		{
			DeviceID:   "111222333",
			ReceivedAt: 9999999999999,
			Sample: &localapi.SystemSample{
				Services: []string{"ssh"},
				Nanokvm:  false,
				Memory:   localapi.Usage{Used: 8, Total: 16},
			},
		},
	}

	tt := ui.NewTester(a.MobileView, 390, 844)

	// Device detail hides unsupported services (e.g. NanoKVM, RDP, VNC) and renders Memory 50% (not 5000%).
	a.mobile.selectedDev = "111222333"
	a.mobile.bump()
	tt.Frame()
	if _, ok := tt.Find("NanoKVM"); ok {
		t.Fatal("NanoKVM button shown for host without NanoKVM")
	}
	if _, ok := tt.Find("Terminal (SSH)"); !ok {
		t.Fatal("Terminal (SSH) button missing for host advertising ssh")
	}
	if _, ok := tt.Find("Remote Desktop"); ok {
		t.Fatal("Remote Desktop button shown when host sample only advertises ssh")
	}
	if _, ok := tt.Find("50 %"); !ok {
		t.Fatal("expected 50 % memory telemetry without 100x double-multiplication")
	}
	if _, ok := tt.Find("5000%"); ok {
		t.Fatal("unexpected 5000% memory value")
	}
	if _, ok := tt.Find("5000 %"); ok {
		t.Fatal("unexpected 5000 % memory value")
	}

	// Compact Settings shows category menu first, pushes sub-page on tap, and pops on Back.
	a.mobile.navTab = 2
	a.mobile.bump()
	tt.Frame()
	if _, ok := tt.Find("Device ID"); ok {
		t.Fatal("compact Settings opened sub-page content before tapping menu item")
	}
	devRow, ok := tt.Find("This device")
	if !ok {
		t.Fatal("Settings menu item 'This device' not found")
	}
	cx, cy := devRow.X+devRow.W/2, devRow.Y+devRow.H/2
	tt.FingerDown(ui.Point{X: cx, Y: cy})
	tt.FingerUp(ui.Point{X: cx, Y: cy})
	tt.Frame()
	if !a.mobile.settingsOpen {
		t.Fatal("tapping Settings menu item did not push sub-page")
	}
	if _, ok := tt.Find("Device ID"); !ok {
		t.Fatal("This device sub-page content not shown after drill-down")
	}
	a.mobileBack()
	if a.mobile.settingsOpen {
		t.Fatal("mobileBack did not pop compact Settings sub-page back to menu")
	}

	// Multiple open sessions preserve deterministic ordering across calls and frames.
	_ = a.newViewer("999000111", localapi.About{Name: "Zeta"}, desktopWant, false, 0)
	_ = a.newViewer("111000999", localapi.About{Name: "Alpha"}, desktopWant, false, 0)
	a.mobile.terms["555000555:ssh:1"] = &mobileTermSession{app: a, device: "555000555", name: "Mid", state: "connected"}

	want := a.mobileOpenSessionTitles()
	for range 20 {
		got := a.mobileOpenSessionTitles()
		if len(got) != 3 || got[0] != "Alpha · 111 000 999" || got[1] != "Mid · SSH" || got[2] != "Zeta · 999 000 111" {
			t.Fatalf("session titles = %v, want [Alpha · 111 000 999, Mid · SSH, Zeta · 999 000 111] (first=%v)", got, want)
		}
	}

	// Drive the mounted pads after a zero-size frame. Cancel the first sample's
	// gain so a 100-point gesture moves exactly a quarter of the new picture.
	v := a.viewerFor("111000999")
	v.mu.Lock()
	v.phase = localapi.SessionInfo{State: "connected", DeviceID: "111000999", Peer: localapi.About{Name: "Alpha"}}
	v.start = videoStart{Codec: "h264", Width: 1920, Height: 1080}
	v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 36)))
	v.control = true
	v.mu.Unlock()
	a.prefs.PointerSpeed = 1 / float32(TouchpadGain(0))
	sink0 := &kyokaiTouchpadSink{v: v, picW: 0, picH: 0}
	u := a.mobileEnsureViewerUI(v.tabKey(), sink0)
	sink0.ui = u
	sink1 := &kyokaiTouchpadSink{v: v, ui: u, picW: 400, picH: 225, viewW: 400, viewH: 225}
	a.mobileEnsureViewerUI(v.tabKey(), sink1)
	now := time.Now()
	u.pad.Down(0, 0, 0, now)
	u.pad.Move(0, 100, 0, now.Add(20*time.Millisecond))
	u.pad.Up(0, now.Add(40*time.Millisecond))
	if u.curX <= 0.7 || u.curX >= 0.8 {
		t.Fatalf("Touchpad SetSink did not update picture width: curX = %.3f, want ~0.75", u.curX)
	}
	u.kb.pad.Down(0, 100, 0, now)
	u.kb.pad.Move(0, 0, 0, now.Add(20*time.Millisecond))
	u.kb.pad.Up(0, now.Add(40*time.Millisecond))
	if u.curX <= 0.49 || u.curX >= 0.51 {
		t.Fatalf("split keyboard used stale picture width: curX = %.3f, want ~0.50", u.curX)
	}

	// Split-keyboard center touchpad does not snap curX/curY back to stale host
	// pointer coordinates while a finger is active on u.kb.pad.
	v.mu.Lock()
	v.pointer = hostPointer{Visible: true, X: 0.1, Y: 0.1}
	v.mu.Unlock()
	a.prefs.SplitKeyboard = true
	a.mobile.activeSession = v.tabKey()
	u.kbOpen = true
	wtt := ui.NewTester(a.MobileView, 904, 1000)
	wtt.Frame()
	wtt.Frame() // second frame so stage.LayoutBounds() has non-zero picture dimensions
	now = time.Now()
	u.kb.pad.Down(0, 20, 20, now)
	u.kb.pad.Move(0, 120, 20, now.Add(20*time.Millisecond))
	movedX := u.curX
	if movedX <= 0.12 {
		t.Fatalf("split keyboard center touchpad did not advance cursor: curX = %.3f", movedX)
	}
	wtt.Frame()
	if u.curX != movedX {
		t.Fatalf("host pointer overwrote active split-keyboard touchpad cursor: got %.3f, want %.3f", u.curX, movedX)
	}
	u.kb.pad.Up(0, now.Add(40*time.Millisecond))
}

func makeMobileConnectedViewer(t *testing.T, a *App, dev string, vidW, vidH int) *viewer {
	t.Helper()
	v := a.newViewer(dev, localapi.About{Name: "Studio Mac", OS: "macos"}, desktopWant, false, 0)
	v.mu.Lock()
	v.phase = localapi.SessionInfo{ID: uint64(len(a.status.Sessions) + 1), Role: "controller", State: "connected", DeviceID: dev, Peer: localapi.About{Name: "Studio Mac", OS: "macos"}}
	v.sid.Store(v.phase.ID)
	a.status.Sessions = append(a.status.Sessions, v.phase)
	v.start = videoStart{Codec: "hevc", Width: vidW, Height: vidH}
	v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 64, 36)))
	v.control = true
	v.mu.Unlock()
	a.mobile.activeSession = v.tabKey()
	return v
}

func TestMobileCollapsedToolbarHitAndDrag(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	off := false
	a.prefs.AutoKeyboard = &off
	v := makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)

	tt := ui.NewTester(a.MobileView, 390, 844)
	tt.SetInsets(24, 0, 20, 0)
	tt.Frame()
	tt.Frame()

	foldBtn, ok := tt.Find(L.MobileA11yHideToolbar())
	if !ok {
		t.Fatal("fold toolbar button not found")
	}
	tt.FingerDown(ui.Point{X: foldBtn.X + foldBtn.W/2, Y: foldBtn.Y + foldBtn.H/2})
	tt.FingerUp(ui.Point{X: foldBtn.X + foldBtn.W/2, Y: foldBtn.Y + foldBtn.H/2})
	tt.Frame()
	tt.Frame()

	u := a.mobile.views[v.tabKey()]
	if u == nil || !u.barFolded {
		t.Fatal("tapping fold button did not collapse toolbar")
	}
	hbRect, ok := tt.Find(L.MobileA11yShowToolbar())
	if !ok {
		t.Fatal("collapsed toolbar handle not found")
	}
	hx, hy := hbRect.X+hbRect.W/2, hbRect.Y+hbRect.H/2
	if hx < u.lastBarRect.X || hx > u.lastBarRect.X+u.lastBarRect.W || hy < u.lastBarRect.Y || hy > u.lastBarRect.Y+u.lastBarRect.H {
		t.Fatalf("collapsed handle center (%.1f, %.1f) outside TouchBridge exclusion rect %+v", hx, hy, u.lastBarRect)
	}

	// Tapping collapsed handle must expand the toolbar cleanly.
	tt.FingerDown(ui.Point{X: hx, Y: hy})
	tt.FingerUp(ui.Point{X: hx, Y: hy})
	tt.Frame()
	if u.barFolded {
		t.Fatal("tapping collapsed handle did not expand toolbar")
	}

	// Fold again and drag toward the left edge: handle must move, snap left, and keep exclusion synced.
	foldBtn, ok = tt.Find(L.MobileA11yHideToolbar())
	if !ok {
		t.Fatal("fold toolbar button not found after expand")
	}
	tt.FingerDown(ui.Point{X: foldBtn.X + foldBtn.W/2, Y: foldBtn.Y + foldBtn.H/2})
	tt.FingerUp(ui.Point{X: foldBtn.X + foldBtn.W/2, Y: foldBtn.Y + foldBtn.H/2})
	tt.Frame()
	tt.Frame()
	hbRect, ok = tt.Find(L.MobileA11yShowToolbar())
	if !ok {
		t.Fatal("collapsed handle missing on second fold")
	}
	hx, hy = hbRect.X+hbRect.W/2, hbRect.Y+hbRect.H/2
	tt.FingerDown(ui.Point{X: hx, Y: hy})
	tt.FingerMove(ui.Point{X: 100, Y: 320})
	tt.FingerMove(ui.Point{X: 18, Y: 380})
	tt.FingerUp(ui.Point{X: 18, Y: 380})
	for range 12 {
		tt.Advance(50 * time.Millisecond)
		tt.Frame()
	}
	if !u.barFolded {
		t.Fatal("dragging collapsed handle unexpectedly unfolded toolbar")
	}
	if u.dragHandle.X != 0 {
		t.Fatalf("dragged handle X = %.3f, want snapped 0 (left edge)", u.dragHandle.X)
	}
	hbRect2, ok := tt.Find(L.MobileA11yShowToolbar())
	if !ok {
		t.Fatal("collapsed handle missing after drag")
	}
	hx2, hy2 := hbRect2.X+hbRect2.W/2, hbRect2.Y+hbRect2.H/2
	if hx2 < u.lastBarRect.X || hx2 > u.lastBarRect.X+u.lastBarRect.W || hy2 < u.lastBarRect.Y || hy2 > u.lastBarRect.Y+u.lastBarRect.H {
		t.Fatalf("post-drag handle center (%.1f, %.1f) outside TouchBridge exclusion rect %+v", hx2, hy2, u.lastBarRect)
	}
}

func TestMobileNavPlacementBottomAndWide(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	tt := ui.NewTester(a.MobileView, 904, 1000)

	// Open Appearance settings on a wide foldable screen and select "Bottom".
	a.mobile.navTab = 2
	a.mobile.settingsOpen = true
	a.mobile.settingsPage = mobSetAppearance
	a.mobile.bump()
	tt.Frame()

	botBtn, ok := tt.Find(L.MobileSettingsNavPlacementBottom())
	if !ok {
		t.Fatal("Bottom option in Navigation position not found")
	}
	tt.FingerDown(ui.Point{X: botBtn.X + botBtn.W/2, Y: botBtn.Y + botBtn.H/2})
	tt.FingerUp(ui.Point{X: botBtn.X + botBtn.W/2, Y: botBtn.Y + botBtn.H/2})
	tt.Frame()
	if a.prefs.NavPlacement != "bottom" {
		t.Fatalf("NavPlacement = %q after selecting Bottom, want %q", a.prefs.NavPlacement, "bottom")
	}

	// Switch back to Devices tab: wide screen with "bottom" must render the centered floating capsule bar.
	a.mobile.navTab = 0
	a.mobile.bump()
	tt.Frame()
	devsInfo, ok := tt.AccessByRole(ui.RoleTab, L.MobileNavDevices())
	if !ok {
		t.Fatal("Devices tab missing from wide floating bottom bar")
	}
	setsInfo, ok := tt.AccessByRole(ui.RoleTab, L.MobileNavSettings())
	if !ok {
		t.Fatal("Settings tab missing from wide floating bottom bar")
	}
	devs, sets := devsInfo.Bounds, setsInfo.Bounds
	if devs.Y < 850 || sets.Y < 850 {
		t.Fatalf("expected wide floating bottom bar near bottom of 904x1000, got Devices.Y=%.1f Settings.Y=%.1f", devs.Y, sets.Y)
	}
	if devs.X < 180 || sets.X+sets.W > 740 {
		t.Fatalf("expected centered capsule dock on wide screen, got Devices.X=%.1f Settings.Right=%.1f", devs.X, sets.X+sets.W)
	}
}

func TestMobileAutoOpenKeyboard(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	// 1. Portrait 16:9 remote screen has generous blank space -> auto-opens keyboard.
	a := demoApp(t)
	a.initMobile()
	v := makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	tt := ui.NewTester(a.MobileView, 390, 844)
	tt.SetInsets(24, 0, 20, 0)
	tt.Frame()
	tt.Frame()

	u := a.mobile.views[v.tabKey()]
	if u == nil || !u.kbOpen || !u.kbAutoOpened {
		t.Fatalf("expected auto-open keyboard in portrait 16:9 viewer (u=%+v)", u)
	}

	// 2. Manual hide within the same geometry bucket keeps keyboard hidden.
	hideBtn, ok := tt.Find("Hide keyboard")
	if !ok {
		t.Fatal("Hide keyboard button not found")
	}
	tt.FingerDown(ui.Point{X: hideBtn.X + hideBtn.W/2, Y: hideBtn.Y + hideBtn.H/2})
	tt.FingerUp(ui.Point{X: hideBtn.X + hideBtn.W/2, Y: hideBtn.Y + hideBtn.H/2})
	tt.Frame()
	tt.Frame()
	if u.kbOpen || u.kbAutoOpened {
		t.Fatalf("expected manually hidden keyboard to stay closed in same geometry (kbOpen=%v)", u.kbOpen)
	}

	// 3. Auto-opened portrait keyboard closes automatically on landscape rotation.
	a2 := demoApp(t)
	a2.initMobile()
	v2 := makeMobileConnectedViewer(t, a2, "657365333", 1920, 1080)
	tt2 := ui.NewTester(a2.MobileView, 390, 844)
	tt2.SetInsets(24, 0, 20, 0)
	tt2.Frame()
	u2 := a2.mobile.views[v2.tabKey()]
	if u2 == nil || !u2.kbOpen || !u2.kbAutoOpened {
		t.Fatal("expected auto-open before rotation")
	}
	tt2.Resize(844, 390)
	tt2.Frame()
	if u2.kbOpen {
		t.Fatal("expected auto-opened keyboard to close automatically on landscape rotation")
	}

	// 4. Setting AutoKeyboard = false disables auto-opening.
	a3 := demoApp(t)
	a3.initMobile()
	off := false
	a3.prefs.AutoKeyboard = &off
	v3 := makeMobileConnectedViewer(t, a3, "657365333", 1920, 1080)
	tt3 := ui.NewTester(a3.MobileView, 390, 844)
	tt3.Frame()
	if u3 := a3.mobile.views[v3.tabKey()]; u3 != nil && u3.kbOpen {
		t.Fatal("expected keyboard to stay closed when AutoKeyboard is disabled")
	}

	// 5. Regression: when the viewer mounts before the first video frame arrives
	// (v.start is 0x0), arriving video dimensions must trigger auto-open without
	// requiring a viewport resize or rotation.
	a4 := demoApp(t)
	a4.initMobile()
	v4 := makeMobileConnectedViewer(t, a4, "657365333", 0, 0)
	tt4 := ui.NewTester(a4.MobileView, 390, 844)
	tt4.SetInsets(24, 0, 20, 0)
	tt4.Frame()
	u4 := a4.mobile.views[v4.tabKey()]
	if u4 == nil || u4.kbOpen {
		t.Fatalf("expected keyboard closed before first frame arrives (u4=%+v)", u4)
	}
	v4.mu.Lock()
	v4.start = videoStart{Codec: "h264", Width: 1920, Height: 1080}
	v4.mu.Unlock()
	v4.bump()
	tt4.Frame()
	tt4.Frame()
	if !u4.kbOpen || !u4.kbAutoOpened {
		t.Fatalf("expected auto-open keyboard once first 16:9 frame arrives (u4=%+v)", u4)
	}
	// Switching to a portrait remote screen (no large letterbox) auto-closes it.
	v4.mu.Lock()
	v4.start = videoStart{Codec: "h264", Width: 1080, Height: 1920}
	v4.mu.Unlock()
	v4.bump()
	tt4.Frame()
	tt4.Frame()
	if u4.kbOpen {
		t.Fatalf("expected auto-opened keyboard to close when remote aspect turns portrait (u4=%+v)", u4)
	}
}

func TestMobileHostStatusRichDashboard(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	a.net = netState{loaded: true}
	a.keys = keysState{loaded: true}
	a.status.Recent = []localapi.RecentDevice{
		{
			DeviceID: "111222333",
			Features: []string{"desktop", "tunnel"},
			About:    localapi.About{Name: "Workstation", OS: "linux"},
		},
	}
	a.status.Network.Devices = []localapi.NetworkDevice{
		{DeviceID: "111222333", Path: "direct", LatencyMS: 6},
	}
	sample := &localapi.SystemSample{
		CPU:      localapi.CPUUse{Usage: 42, Cores: 8, User: 32, System: 10},
		Memory:   localapi.Usage{Used: 8, Total: 16},
		Disk:     localapi.Usage{Used: 256, Total: 512},
		GPU:      &localapi.GPUUse{Usage: 25},
		UptimeS:  7200,
		Services: []string{"ssh"},
	}
	a.status.Watching = []localapi.Watched{
		{DeviceID: "111222333", ReceivedAt: time.Now().UnixMilli(), Sample: sample},
	}

	tt := ui.NewTester(a.MobileView, 390, 844)

	// Device card strip shows compact 4-metric figures on the Devices list.
	tt.Frame()
	if !tt.HasText("42") {
		t.Fatalf("expected CPU 42 figure on device card, texts=%v", tt.Texts())
	}

	// Device detail shows Pulse telemetry tiles.
	a.mobile.selectedDev = "111222333"
	a.mobile.bump()
	tt.Frame()
	for _, want := range []string{"CPU", "Memory", "50 %"} {
		if _, ok := tt.Find(want); !ok {
			t.Fatalf("device detail telemetry tile missing %q (texts=%v)", want, tt.Texts())
		}
	}

	// Stale sample beyond freshness window hides live figures.
	a.status.Watching[0].ReceivedAt = time.Now().Add(-5 * time.Minute).UnixMilli()
	a.bumpStatus()
	tt.Frame()
	if _, ok := tt.Find("50 %"); ok {
		t.Fatal("stale host telemetry should not render live percentage tiles")
	}
}

func TestMobileLaptopModeDeckAndGestureChin(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	posture := androidhost.Posture{HalfOpened: true, Orientation: "horizontal", HingeTop: 450, HingeBottom: 470}
	sh, ch, dh := mobileLaptopGeometry(900, 24, 20, posture, 1, true)
	if sh != 426 || ch != 20 || dh != 430 {
		t.Fatalf("mobileLaptopGeometry(useSafe=true) = (%.1f, %.1f, %.1f), want (426, 20, 430)", sh, ch, dh)
	}
	sh2, ch2, dh2 := mobileLaptopGeometry(900, 24, 20, posture, 1, false)
	if sh2 != 450 || ch2 != 20 || dh2 != 430 {
		t.Fatalf("mobileLaptopGeometry(useSafe=false) = (%.1f, %.1f, %.1f), want (450, 20, 430)", sh2, ch2, dh2)
	}

	// 1. Half-open foldable Laptop Mode: stage above hinge, full keyboard + centered touchpad below hinge.
	a := demoApp(t)
	a.initMobile()
	a.prefs.LaptopMode = true
	a.mobile.posture = posture
	v := makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	tt := ui.NewTester(a.MobileView, 904, 900)
	tt.SetScale(1)
	tt.SetInsets(24, 0, 20, 0)
	tt.Frame()
	tt.Frame()

	u := a.mobile.views[v.tabKey()]
	if u == nil || u.kb.padRect.W <= 0 || u.kb.padRect.Y <= 470 {
		t.Fatalf("expected laptop deck touchpad below hinge (Y>470), got padRect=%+v", func() ui.Rect {
			if u == nil {
				return ui.Rect{}
			}
			return u.kb.padRect
		}())
	}
	if scr, ok := tt.AccessByRole(ui.RoleImage, L.MobileA11yRemoteScreen(v.title)); !ok || scr.Bounds.Y+scr.Bounds.H > 451 {
		t.Fatalf("laptop stage should sit above hingeTop=450, got ok=%v rect=%+v", ok, scr.Bounds)
	}
	for _, want := range []string{"Tab", "Caps", L.MobileTouchpad()} {
		r, ok := tt.Find(want)
		if !ok || r.Y <= 470 {
			t.Fatalf("laptop deck key/pad %q should render below hingeBottom=470, ok=%v rect=%+v", want, ok, r)
		}
	}

	// 2. Portrait phone docked keyboard must preserve >=50dp bottom gesture chin clearance even when safeBottom == 0.
	a2 := demoApp(t)
	a2.initMobile()
	makeMobileConnectedViewer(t, a2, "657365333", 1920, 1080)
	tt2 := ui.NewTester(a2.MobileView, 390, 844)
	tt2.SetInsets(24, 0, 0, 0)
	tt2.Frame()
	tt2.Frame()

	spInfo, ok := tt2.AccessByRole(ui.RoleButton, "Space")
	if !ok {
		t.Fatal("Spacebar not found on docked phone keyboard")
	}
	sp := spInfo.Bounds
	if sp.Y+sp.H > 844-50 {
		t.Fatalf("Spacebar bottom %.1f too close to screen bottom (844) without Android gesture chin clearance", sp.Y+sp.H)
	}
}

func TestMobileMaterialContrast(t *testing.T) {
	dyn := androidhost.MaterialPalette{
		Available:                    true,
		PrimaryLight:                 0xFF006A60,
		OnPrimaryLight:               0xFFFFFFFF,
		PrimaryContainerLight:        0xFF74F8E5,
		OnPrimaryContainerLight:      0xFF00201C,
		SecondaryContainerLight:      0xFFCCE8E2,
		OnSecondaryContainerLight:    0xFF05201C,
		SurfaceLight:                 0xFFF4FBF8,
		SurfaceContainerLowestLight:  0xFFFFFFFF,
		SurfaceContainerLowLight:     0xFFEEF5F2,
		SurfaceContainerLight:        0xFFE9EFEC,
		SurfaceContainerHighLight:    0xFFE3EAE7,
		SurfaceContainerHighestLight: 0xFFDDE4E1,
		OnSurfaceLight:               0xFF161D1C,
		OnSurfaceVariantLight:        0xFF3F4947,
		OutlineLight:                 0xFF6F7977,
		OutlineVariantLight:          0xFFBEC9C6,
		PrimaryDark:                  0xFF53DBC9,
		OnPrimaryDark:                0xFF003731,
		PrimaryContainerDark:         0xFF005048,
		OnPrimaryContainerDark:       0xFF74F8E5,
		SecondaryContainerDark:       0xFF334B47,
		OnSecondaryContainerDark:     0xFFCCE8E2,
		SurfaceDark:                  0xFF0E1513,
		SurfaceContainerLowestDark:   0xFF090F0E,
		SurfaceContainerLowDark:      0xFF161D1C,
		SurfaceContainerDark:         0xFF1A2120,
		SurfaceContainerHighDark:     0xFF252B2A,
		SurfaceContainerHighestDark:  0xFF2F3635,
		OnSurfaceDark:                0xFFDDE4E1,
		OnSurfaceVariantDark:         0xFFBEC9C6,
		OutlineDark:                  0xFF899390,
		OutlineVariantDark:           0xFF3F4947,
	}

	for _, tc := range []struct {
		name string
		mc   mobileColors
	}{
		{"fallback-light", resolveMobileColors(false, androidhost.MaterialPalette{})},
		{"fallback-dark", resolveMobileColors(true, androidhost.MaterialPalette{})},
		{"dynamic-light", resolveMobileColors(false, dyn)},
		{"dynamic-dark", resolveMobileColors(true, dyn)},
	} {
		check := func(pair string, fg, bg style.Color) {
			t.Helper()
			if r := contrast(fg, bg); r < 4.5 {
				t.Errorf("%s %s contrast %.2f:1 < 4.5:1", tc.name, pair, r)
			}
		}
		check("OnPrimary/Primary", tc.mc.OnPrimary, tc.mc.Primary)
		check("OnPrimaryContainer/PrimaryContainer", tc.mc.OnPrimaryContainer, tc.mc.PrimaryContainer)
		check("OnSecondaryContainer/SecondaryContainer", tc.mc.OnSecondaryContainer, tc.mc.SecondaryContainer)
		check("OnSurface/Surface", tc.mc.OnSurface, tc.mc.Surface)
		check("OnSurface/KbKey", tc.mc.OnSurface, tc.mc.KbKey)
		if tc.mc.Dark {
			lTray, lFunc, lKey := luminance(tc.mc.KbTray), luminance(tc.mc.KbFuncKey), luminance(tc.mc.KbKey)
			if !(lKey > lFunc && lFunc > lTray) {
				t.Errorf("%s expected dark keycap luminance KbKey(%.4f) > KbFuncKey(%.4f) > KbTray(%.4f)", tc.name, lKey, lFunc, lTray)
			}
		}
	}
}

type fakeAndroidHost struct {
	androidhost.Host
	mu       sync.Mutex
	sessions []string
}

func (f *fakeAndroidHost) SetSessions(text, _ string, _ int64) bool {
	f.mu.Lock()
	f.sessions = append(f.sessions, text)
	f.mu.Unlock()
	return true
}

func (f *fakeAndroidHost) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.sessions))
	copy(out, f.sessions)
	return out
}

func stubMobileKeepAwake(t *testing.T) (acquired, released *int) {
	t.Helper()
	var acq, rel int
	prev := mobileKeepAwake
	t.Cleanup(func() { mobileKeepAwake = prev })
	mobileKeepAwake = func() func() {
		acq++
		return func() { rel++ }
	}
	return &acq, &rel
}

func TestMobileBackgroundPowerSavingDefault(t *testing.T) {
	acq, rel := stubMobileKeepAwake(t)
	a := demoApp(t)
	a.initMobile()
	h := &fakeAndroidHost{}
	a.mobile.host = h
	a.visible = true

	if a.prefs.KeepBackgroundSessions {
		t.Fatal("KeepBackgroundSessions should default to false (power-saving mode)")
	}

	v := makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	svc := &serviceTab{app: a, device: "222333444", service: serviceRDP, name: "Win", kind: "Remote Desktop", phase: svcRunning}
	a.services[svc.tabKey()] = svc
	a.mobile.terms["555000555:ssh:1"] = &mobileTermSession{app: a, device: "555000555", name: "Linux", state: "connected"}

	a.mobileSyncSessions()
	if calls := h.calls(); len(calls) != 0 {
		t.Fatalf("power-saving mode should not start foreground SessionService, got %v", calls)
	}
	if *acq != 1 || *rel != 0 {
		t.Fatalf("expected wake lock acquired once while viewing, got acq=%d rel=%d", *acq, *rel)
	}

	a.mobileEnterBackground()

	if a.visible {
		t.Fatal("mobileEnterBackground should mark app not visible")
	}
	if *rel != 1 {
		t.Fatalf("expected wake lock released on background, got rel=%d", *rel)
	}
	if a.mobile.activeSession != "" {
		t.Fatalf("activeSession = %q, want empty after background disconnect", a.mobile.activeSession)
	}
	if n := a.mobileOpenSessionCount(); n != 0 {
		t.Fatalf("open session count = %d after backgrounding in power-saving mode, want 0", n)
	}
	if _, ok := a.viewers[v.tabKey()]; ok {
		t.Fatal("viewer remained open after backgrounding in power-saving mode")
	}
	if len(a.services) != 0 || len(a.mobile.terms) != 0 {
		t.Fatalf("expected all sessions closed, got services=%d terms=%d", len(a.services), len(a.mobile.terms))
	}
}

func TestMobileKeepBackgroundSessions(t *testing.T) {
	_, rel := stubMobileKeepAwake(t)
	a := demoApp(t)
	a.initMobile()
	h := &fakeAndroidHost{}
	a.mobile.host = h
	a.visible = true
	a.prefs.KeepBackgroundSessions = true

	v := makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	a.mobileSyncSessions()
	calls := h.calls()
	if len(calls) != 1 || calls[0] == "" {
		t.Fatalf("expected SessionService started when KeepBackgroundSessions is true, got %v", calls)
	}

	a.mobileEnterBackground()
	if a.visible {
		t.Fatal("mobileEnterBackground should mark app not visible")
	}
	if *rel != 1 {
		t.Fatalf("expected screen wake lock released in background even when keeping sessions, got rel=%d", *rel)
	}
	if _, ok := a.viewers[v.tabKey()]; !ok {
		t.Fatal("viewer disconnected despite KeepBackgroundSessions = true")
	}
	if calls := h.calls(); len(calls) != 1 || calls[0] == "" {
		t.Fatalf("SessionService should remain active while keeping background sessions, got %v", calls)
	}

	a.mu.Lock()
	a.prefs.KeepBackgroundSessions = false
	a.mu.Unlock()
	a.mobileSyncSessions()
	calls = h.calls()
	if len(calls) != 2 || calls[1] != "" {
		t.Fatalf("expected SessionService stopped when KeepBackgroundSessions turned off, got %v", calls)
	}
}

func TestMobileTaskRemovedStopsEngineAndSessions(t *testing.T) {
	stubMobileKeepAwake(t)
	a := demoApp(t)
	a.initMobile()
	h := &fakeAndroidHost{}
	a.mobile.host = h
	a.visible = true
	a.prefs.KeepBackgroundSessions = true

	done := make(chan struct{})
	a.mobile.engineDone = done
	go func() {
		<-a.ctx.Done()
		close(done)
	}()

	_ = makeMobileConnectedViewer(t, a, "657365333", 1920, 1080)
	svc := &serviceTab{app: a, device: "222333444", service: serviceVNC, name: "Mac", kind: "VNC", phase: svcRunning}
	a.services[svc.tabKey()] = svc
	a.mobile.terms["555000555:ssh:1"] = &mobileTermSession{app: a, device: "555000555", name: "Linux", state: "connected"}

	a.mobileOnTaskRemoved()

	if !a.quitting {
		t.Fatal("mobileOnTaskRemoved should mark app quitting")
	}
	if a.ctx.Err() == nil {
		t.Fatal("mobileOnTaskRemoved should cancel app context to stop in-process engine")
	}
	if n := a.mobileOpenSessionCount(); n != 0 {
		t.Fatalf("open session count = %d after task removed, want 0", n)
	}
	select {
	case <-done:
	default:
		t.Fatal("mobileOnTaskRemoved returned before engineDone closed")
	}
}

func TestMobileSettingsKeepBackgroundToggle(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	a.mobile.navTab = 2
	a.mobile.settingsOpen = true
	a.mobile.settingsPage = mobSetDevice

	tt := ui.NewTester(a.MobileView, 390, 844)
	tt.Frame()

	swInfo, ok := tt.AccessByRole(ui.RoleSwitch, L.MobileKeepBackground())
	if !ok {
		t.Fatalf("switch %q not found on Device settings page", L.MobileKeepBackground())
	}
	r := swInfo.Bounds
	tt.FingerDown(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.FingerUp(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if !a.prefs.KeepBackgroundSessions {
		t.Fatal("tapping KeepBackgroundSessions switch did not enable it")
	}

	tt.FingerDown(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.FingerUp(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Frame()
	if a.prefs.KeepBackgroundSessions {
		t.Fatal("tapping KeepBackgroundSessions switch again did not disable it")
	}
}

// TestMobileDeviceDetailScrollPreservedAcrossStatusUpdates guards against the
// scroll-jump-to-top regression where periodic status refreshes tore down and
// recreated mob-det-scroll-<device> at scrollY = 0.
func TestMobileDeviceDetailScrollPreservedAcrossStatusUpdates(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	a.status.Network.State = "online"
	now := time.Now().UnixMilli()
	a.status.Recent = []localapi.RecentDevice{{
		DeviceID: "657365333",
		Last:     1797400000,
		Features: []string{"wake", "tunnel", "nanokvm"},
		Saved:    localapi.Saved{Password: true, SSH: true, VNC: true},
		Routes:   []localapi.Route{{Address: "192.168.1.20"}, {Address: "mac-mini.local"}},
		About:    localapi.About{Name: "Mac mini (2024)", Maker: "Apple", Model: "Mac16,10", OS: "macos"},
	}}
	a.status.Network.Devices = []localapi.NetworkDevice{{DeviceID: "657365333", Path: "direct", LatencyMS: 5}}
	makeSample := func(cpu float64, memUsed uint64) *localapi.SystemSample {
		return &localapi.SystemSample{
			UptimeS:  27 * 86400,
			CPU:      localapi.CPUUse{Usage: cpu, Cores: 10, User: cpu * 0.7, System: cpu * 0.3},
			Memory:   localapi.Usage{Used: memUsed, Total: 17_000_000_000},
			GPU:      &localapi.GPUUse{Usage: 14},
			Disk:     localapi.Usage{Used: 420_000_000_000, Total: 512_000_000_000},
			Net:      localapi.NetRates{RxBps: 500_000, TxBps: 120_000},
			Services: []string{serviceSSH, serviceVNC},
			Offers:   []string{localapi.PermViewScreen, localapi.PermSeeStatus, localapi.PermUseSSH, localapi.PermUseVNC},
		}
	}
	a.status.Watching = []localapi.Watched{{DeviceID: "657365333", State: "watching", ReceivedAt: now, Sample: makeSample(13, 13_700_000_000)}}
	a.mobile.selectedDev = "657365333"

	tt := ui.NewTester(a.MobileView, 390, 640)
	tt.Frame()
	tt.Frame()

	before, ok := tt.Find(L.MobileRemoveDevice())
	if !ok {
		t.Fatalf("Remove device button not found in device detail: %q", tt.Texts())
	}

	// Scroll downward on the device detail ScrollView.
	tt.Scroll(ui.Point{X: 195, Y: 320}, 0, 240)
	tt.Frame()
	tt.Frame()

	scrolled, ok := tt.Find(L.MobileRemoveDevice())
	if !ok {
		t.Fatal("Remove device button disappeared after scrolling")
	}
	if scrolled.Y >= before.Y-50 {
		t.Fatalf("ScrollView did not scroll down: before.Y=%v, scrolled.Y=%v", before.Y, scrolled.Y)
	}

	// Simulate several periodic telemetry refreshes and a toast update.
	for i := range 3 {
		st := *a.status
		st.Network.Devices = []localapi.NetworkDevice{{DeviceID: "657365333", Path: "direct", LatencyMS: 6 + i}}
		st.Watching = []localapi.Watched{{
			DeviceID:   "657365333",
			State:      "watching",
			ReceivedAt: time.Now().UnixMilli(),
			Sample:     makeSample(18+float64(i*5), 14_000_000_000+uint64(i)*100_000_000),
		}}
		a.statusPushed(&st)
		a.update(func() { a.setToast("updated", false) })
		tt.Frame()
		tt.Frame()
	}

	after, ok := tt.Find(L.MobileRemoveDevice())
	if !ok {
		t.Fatal("Remove device button disappeared after status refreshes")
	}
	if after.Y > scrolled.Y+10 {
		t.Fatalf("ScrollView jumped back toward top after status updates: before.Y=%v, scrolled.Y=%v, after.Y=%v", before.Y, scrolled.Y, after.Y)
	}
}

// TestMobileFloatingIslandAndDeviceDetailActions verifies the Material 3
// Expressive floating navigation island on compact screens and the icon-backed
// Device Detail actions with zero discontinued AI buttons.
func TestMobileFloatingIslandAndDeviceDetailActions(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.initMobile()
	a.status.Network.State = "online"
	a.status.Recent = []localapi.RecentDevice{{
		DeviceID: "657365333",
		Last:     1797400000,
		Features: []string{"wake", "tunnel"},
		About:    localapi.About{Name: "Mac mini (2024)", Maker: "Apple", Model: "Mac16,10", OS: "macos"},
	}}
	a.status.Watching = []localapi.Watched{{
		DeviceID:   "657365333",
		State:      "watching",
		ReceivedAt: time.Now().UnixMilli(),
		Sample: &localapi.SystemSample{
			Services: []string{serviceSSH, serviceVNC},
			Offers:   []string{localapi.PermUseSSH, localapi.PermUseVNC},
		},
	}}

	tt := ui.NewTester(a.MobileView, 390, 844)
	tt.Frame()
	tt.Frame()

	// Floating island tab switching via accessible RoleTab labels.
	sessTab, ok := tt.AccessByRole(ui.RoleTab, L.MobileNavSessions())
	if !ok {
		t.Fatalf("floating island Sessions tab not found")
	}
	tt.ClickAt(sessTab.Bounds.Center())
	tt.Frame()
	if a.mobile.navTab != 1 {
		t.Fatalf("navTab = %d after tapping Sessions tab, want 1", a.mobile.navTab)
	}
	devTab, ok := tt.AccessByRole(ui.RoleTab, L.MobileNavDevices())
	if !ok {
		t.Fatalf("floating island Devices tab not found")
	}
	tt.ClickAt(devTab.Bounds.Center())
	tt.Frame()

	// Open Device Detail and verify action buttons (no AI buttons).
	a.mobile.selectedDev = "657365333"
	a.mobile.bump()
	tt.Frame()
	tt.Frame()
	for _, want := range []string{L.MobileOpenDesktop(), L.MobileActionWake(), L.MobileServiceSsh(), L.MobileServiceVnc()} {
		if !tt.HasText(want) {
			t.Errorf("Device Detail missing expected action %q; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("AI task") {
		t.Error("Device Detail still renders discontinued AI task button")
	}
}

// TestMobileMenuAndArrangeScrollPreservedAndDrag verifies that scrolling down
// inside Android's session menu sheet (⋮) and dedicated Arrange Displays
// overlay never snaps back to the top when live viewer updates (v.rev /
// v.arrangeRev / a.statusRev) fire, and that touch-dragging a display tile on
// the arrange preview updates custom offsets smoothly.
func TestMobileMenuAndArrangeScrollPreservedAndDrag(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	a.status.Recent = []localapi.RecentDevice{{
		DeviceID: "657365333",
		Features: []string{featureMultiDisplay, "dynamic-display", featureLockAfter},
		About:    localapi.About{Name: "Studio Host", OS: "macos"},
	}}

	v := a.newViewer("657365333", localapi.About{Name: "Studio Host", OS: "macos"}, desktopWant, false, 0)
	v.mu.Lock()
	v.pumping = true
	v.control = true
	v.phase.State = "connected"
	v.phase.Peer = localapi.About{Name: "Studio Host", OS: "macos"}
	v.displays = hostDisplays{
		Current: 0,
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
			{X: 2560, Y: 0, Width: 1920, Height: 1080},
			{X: -1080, Y: 0, Width: 1080, Height: 1920},
		},
	}
	v.watched = []int{0, 1}
	v.layoutMode = layoutHorizontal
	v.mu.Unlock()

	a.mobile.activeSession = v.tabKey()
	a.mobile.menuSheetOpen = true
	a.mobile.bump()

	tt := ui.NewTester(a.MobileView, 390, 640)
	defer tt.Close()
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	tt.Frame()
	tt.Frame()

	// Session menu must show the Multi-display profile section even with 0 saved profiles.
	if !tt.HasText(L.ProfilesSaveCurrent()) || !tt.HasText(L.ProfilesManage()) {
		t.Fatalf("session menu missing profile actions; texts=%q", tt.Texts())
	}

	discBefore, ok := tt.Find(L.MobileDisconnect())
	if !ok {
		t.Fatalf("Disconnect button not found in session menu: %q", tt.Texts())
	}
	// Scroll down inside mob-menu-scroll.
	tt.Scroll(ui.Point{X: 195, Y: 420}, 0, 260)
	tt.Frame()
	tt.Frame()
	discScrolled, ok := tt.Find(L.MobileDisconnect())
	if !ok {
		t.Fatal("Disconnect disappeared after scrolling menu sheet")
	}
	if discScrolled.Y >= discBefore.Y-50 {
		t.Fatalf("session menu ScrollView did not scroll down: before.Y=%v scrolled.Y=%v", discBefore.Y, discScrolled.Y)
	}

	// Simulate live viewer frame/display/status bumps: scroll position must NOT snap back to top.
	for range 4 {
		v.bump()
		v.bumpArrange()
		a.bumpStatus()
		tt.Frame()
		tt.Frame()
	}
	discAfter, ok := tt.Find(L.MobileDisconnect())
	if !ok {
		t.Fatal("Disconnect disappeared after live updates")
	}
	if discAfter.Y > discScrolled.Y+10 {
		t.Fatalf("session menu ScrollView snapped back toward top: before.Y=%v scrolled.Y=%v after.Y=%v", discBefore.Y, discScrolled.Y, discAfter.Y)
	}

	// Scroll back up to tap "Arrange displays" and open the dedicated full-screen Arrange overlay.
	tt.Scroll(ui.Point{X: 195, Y: 420}, 0, -300)
	tt.Frame()
	tt.Frame()
	if err := tt.Click(L.ViewerArrangeDisplays()); err != nil {
		t.Fatalf("click Arrange displays: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !a.mobile.arrangeSheetOpen {
		t.Fatal("expected dedicated Arrange Displays overlay to open")
	}
	saveTestShot(t, "mobile-arrange-overlay", tt.Image())

	// Scroll down inside the Arrange overlay and verify live updates do NOT snap scroll back to top.
	resetBefore, ok := tt.Find(L.ViewerLayoutReset())
	if !ok {
		t.Fatalf("Reset layout button not found in Arrange overlay: %q", tt.Texts())
	}
	tt.Scroll(ui.Point{X: 195, Y: 460}, 0, 220)
	tt.Frame()
	tt.Frame()
	resetScrolled, ok := tt.Find(L.ViewerLayoutReset())
	if !ok {
		t.Fatal("Reset layout disappeared after scrolling Arrange overlay")
	}
	if resetScrolled.Y >= resetBefore.Y-40 {
		t.Fatalf("Arrange overlay ScrollView did not scroll down: before.Y=%v scrolled.Y=%v", resetBefore.Y, resetScrolled.Y)
	}
	for range 4 {
		v.bump()
		v.bumpArrange()
		a.bumpStatus()
		tt.Frame()
		tt.Frame()
	}
	resetAfter, ok := tt.Find(L.ViewerLayoutReset())
	if !ok {
		t.Fatal("Reset layout disappeared after live bumps")
	}
	if resetAfter.Y > resetScrolled.Y+10 {
		t.Fatalf("Arrange overlay ScrollView snapped back toward top: before.Y=%v scrolled.Y=%v after.Y=%v", resetBefore.Y, resetScrolled.Y, resetAfter.Y)
	}

	// Scroll back to top and finger-drag tile 1 vertically on the preview canvas to verify touch drag.
	tt.Scroll(ui.Point{X: 195, Y: 460}, 0, -260)
	tt.Frame()
	tt.Frame()
	tile1, ok := tt.Find("2560×1440")
	if !ok {
		t.Fatalf("display 1 tile not found in Arrange preview: %q", tt.Texts())
	}
	start := tile1.Center()
	tt.FingerDown(start)
	tt.Frame()
	tt.FingerMove(ui.Point{X: start.X + 40, Y: start.Y + 60})
	tt.Frame()
	tt.FingerUp(ui.Point{X: start.X + 40, Y: start.Y + 60})
	tt.Frame()

	v.mu.Lock()
	gotMode := v.layoutMode
	v.mu.Unlock()
	if gotMode != layoutCustom {
		t.Fatalf("dragging tile in Android Arrange overlay left layoutMode=%q, want %q", gotMode, layoutCustom)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("arrange overlay untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("arrange overlay owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("arrange overlay static effects: %v", se)
	}
}

// TestMobileProfilesManagementDeviceDefaultAndQuickSwitch exercises the full
// Android multi-display profile workflow: Settings › Multi-display profiles,
// Add profile -> in-app Mobile Profile Editor -> Save, Device Detail default
// selection, and live session quick-switch + Save current layout as profile.
func TestMobileProfilesManagementDeviceDefaultAndQuickSwitch(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	a.status.Recent = []localapi.RecentDevice{{
		DeviceID: "777888999",
		Features: []string{featureMultiDisplay},
		About:    localapi.About{Name: "Desk Rig", OS: "windows"},
	}}
	d3 := hostDisplays{
		Current: 0,
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
			{X: 2560, Y: 0, Width: 1920, Height: 1080},
			{X: -1080, Y: 0, Width: 1080, Height: 1920},
		},
	}
	a.rememberDeviceDisplays("777888999", d3)

	// 1. Navigate to Settings › Multi-display profiles and click Add profile.
	a.mobile.navTab = 2
	a.mobile.settingsPage = mobSetProfiles
	a.mobile.settingsOpen = true
	a.mobile.bump()

	tt := ui.NewTester(a.MobileView, 390, 844)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	if err := tt.Click(L.ProfilesAdd()); err != nil {
		t.Fatalf("click Add profile on Android: %v", err)
	}
	tt.Frame()
	tt.Frame()

	// Step count to 3 so remembered 3-display device reference sizes are selected.
	if err := tt.Click("+"); err != nil {
		t.Fatalf("click + count stepper on Android: %v", err)
	}
	tt.Frame()
	tt.Frame()

	a.mu.Lock()
	addCount := a.mobile.profAdd.count
	a.mu.Unlock()
	if addCount != 3 {
		t.Fatalf("Android add profile count = %d, want 3", addCount)
	}

	// Open the in-app Mobile Profile Editor with a new 3-display draft.
	draft := DisplayProfile{
		ID:       newProfileID(),
		Name:     "Desk 3",
		Displays: a.referenceSizeSources(3)[0].displays,
		Mismatch: mismatchScale,
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2}, Arrange: profileArrangeRow, Size: sizeOriginal}},
	}
	a.mu.Lock()
	a.mobile.profAdd = profileAddForm{}
	a.mu.Unlock()
	a.openMobileProfileEditor(draft, true)
	tt.Frame()
	tt.Frame()
	if !a.mobile.profEditOpen || a.mobile.profEdit == nil {
		t.Fatal("mobile profile editor did not open")
	}

	// Rotate display 0, scroll down inside mob-pe-scroll to pick Keep & Fit,
	// finger-drag tile 1 on the pinned editor canvas, and Save.
	if err := tt.Click(L.ProfileEditorRotate()); err != nil {
		t.Fatalf("click Rotate in mobile editor: %v", err)
	}
	tt.Frame()
	tt.Scroll(ui.Point{X: 195, Y: 560}, 0, 260)
	tt.Frame()
	tt.Frame()
	if err := tt.Click(L.ProfileEditorMismatchFit()); err != nil {
		t.Fatalf("click Fit mismatch in mobile editor: %v", err)
	}
	tt.Frame()
	if peTile, ok := tt.Find("1440×2560"); ok {
		st := peTile.Center()
		tt.FingerDown(st)
		tt.Frame()
		tt.FingerMove(ui.Point{X: st.X + 30, Y: st.Y + 45})
		tt.Frame()
		tt.FingerUp(ui.Point{X: st.X + 30, Y: st.Y + 45})
		tt.Frame()
	}
	saveTestShot(t, "mobile-profile-editor", tt.Image())

	if err := tt.Click(L.RoutesDone()); err != nil {
		t.Fatalf("click Done in mobile editor: %v", err)
	}
	tt.Frame()
	tt.Frame()

	if a.mobile.profEditOpen {
		t.Fatal("mobile profile editor did not close after Done")
	}
	profs := a.displayProfiles()
	if len(profs) != 1 || profs[0].Name != "Desk 3" || profs[0].Mismatch != mismatchFit || profs[0].Displays[0].W != 1440 {
		t.Fatalf("saved Android profile mismatch: %+v", profs)
	}
	saveTestShot(t, "mobile-profiles-settings", tt.Image())

	// 2. Open Device Detail and pick "Desk 3" as default profile.
	a.mobile.navTab = 0
	a.mobile.selectedDev = "777888999"
	a.mobile.bump()
	tt.Frame()
	tt.Frame()
	if !tt.HasText(L.ProfilesMenu()) || !tt.HasText("Desk 3") {
		t.Fatalf("Device Detail missing Multi-display profile card or Desk 3: %q", tt.Texts())
	}
	if err := tt.Click("Desk 3"); err != nil {
		t.Fatalf("select Desk 3 on Device Detail: %v", err)
	}
	tt.Frame()
	vp, _ := a.viewerPrefs("777888999")
	if vp.Profile != profs[0].ID {
		t.Fatalf("Device Detail default profile = %q, want %q", vp.Profile, profs[0].ID)
	}

	// 3. Live 3-display viewer session: quick-switch to "Desk 3" from session menu.
	v := a.newViewer("777888999", localapi.About{Name: "Desk Rig", OS: "windows"}, desktopWant, false, 0)
	v.mu.Lock()
	v.pumping = true
	v.displays = d3
	v.mu.Unlock()
	a.mobile.activeSession = v.tabKey()
	a.mobile.menuSheetOpen = true
	a.mobile.bump()
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	tt.Frame()

	if err := tt.Click("Desk 3"); err != nil {
		t.Fatalf("quick-switch to Desk 3 in session menu: %v", err)
	}
	tt.Frame()
	if a.activeProfileID("777888999") != profs[0].ID {
		t.Fatalf("activeProfileID = %q, want %q", a.activeProfileID("777888999"), profs[0].ID)
	}
	v.mu.Lock()
	gotWatched, gotMis := slices.Clone(v.watched), v.tileMismatch
	v.mu.Unlock()
	if !slices.Equal(gotWatched, []int{0, 1, 2}) || gotMis != mismatchFit {
		t.Fatalf("applied Android profile state: watched=%v mismatch=%q", gotWatched, gotMis)
	}

	// 4. Tap "Save current layout as profile…" from session menu -> opens mobile editor with valid draft.
	if err := tt.Click(L.ProfilesSaveCurrent()); err != nil {
		t.Fatalf("click Save current layout as profile: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !a.mobile.profEditOpen || a.mobile.profEdit == nil {
		t.Fatal("Save current layout did not open mobile profile editor")
	}
	if _, err := validateDisplayProfile(a.mobile.profEdit.draft); err != nil {
		t.Fatalf("saved-from-session Android draft invalid: %v", err)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("mobile profiles untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("mobile profiles owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("mobile profiles static effects: %v", se)
	}
}

// TestMobileStatusSingleColumnNoFlickerAndBottomScroll verifies that on narrow
// phones (< 396 dp), Device Detail Status renders strictly 1-column on the
// very first frame and on every single frame after watch/status ticks (never
// flashing 2-col -> 1-col), and never clamps bottom-scrolled Device Detail up.
func TestMobileStatusSingleColumnNoFlickerAndBottomScroll(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	a.status.Network.State = "online"
	now := time.Now().UnixMilli()
	a.status.Recent = []localapi.RecentDevice{{
		DeviceID: "657365333",
		Last:     1797400000,
		Features: []string{"wake", "tunnel"},
		Saved:    localapi.Saved{Password: true, SSH: true},
		About:    localapi.About{Name: "Studio Mini", Maker: "Apple", Model: "Mac16,10", OS: "macos"},
	}}
	a.status.Network.Devices = []localapi.NetworkDevice{{DeviceID: "657365333", Path: "direct", LatencyMS: 5}}
	makeSample := func(cpu float64) *localapi.SystemSample {
		return &localapi.SystemSample{
			CPU:      localapi.CPUUse{Usage: cpu, User: cpu * 0.7, System: cpu * 0.3, Cores: 8},
			Memory:   localapi.Usage{Used: 8_000_000_000, Total: 16_000_000_000},
			Disk:     localapi.Usage{Used: 200_000_000_000, Total: 512_000_000_000},
			Net:      localapi.NetRates{RxBps: 100_000, TxBps: 50_000},
			GPU:      &localapi.GPUUse{Usage: 22},
			Battery:  &localapi.Battery{Percent: 85, Charging: true},
			UptimeS:  7200,
			Services: []string{serviceSSH, serviceRDP},
			Offers:   []string{localapi.PermViewScreen, localapi.PermSeeStatus, localapi.PermUseSSH},
		}
	}
	a.status.Watching = []localapi.Watched{{DeviceID: "657365333", State: "watching", ReceivedAt: now, Sample: makeSample(15)}}
	a.mobile.selectedDev = "657365333"

	tt := ui.NewTester(a.MobileView, 360, 740)
	defer tt.Close()

	assertSingleColumn := func(step string) {
		cpuR, ok1 := tt.Find(L.StatusCPU())
		memR, ok2 := tt.Find(L.StatusMemory())
		if !ok1 || !ok2 {
			t.Fatalf("%s: CPU/Memory tiles not found", step)
		}
		if abs32(cpuR.X-memR.X) > 2 || memR.Y <= cpuR.Y+20 {
			t.Fatalf("%s: expected 1-column stack on 360dp phone, got CPU=%+v Memory=%+v", step, cpuR, memR)
		}
	}

	// Very first frame must already be 1-column (no 2-col flash).
	tt.Frame()
	assertSingleColumn("frame 1")
	tt.Frame()
	assertSingleColumn("frame 2")

	// Fire watch ticks and full status pushes, asserting SINGLE-FRAME stability!
	for i := range 3 {
		a.bumpWatch()
		tt.Frame()
		assertSingleColumn(fmt.Sprintf("single frame after bumpWatch #%d", i))

		st := *a.status
		st.Watching = []localapi.Watched{{
			DeviceID: "657365333", State: "watching", ReceivedAt: time.Now().UnixMilli(),
			Sample: makeSample(20 + float64(i*7)),
		}}
		a.statusPushed(&st)
		tt.Frame()
		assertSingleColumn(fmt.Sprintf("single frame after statusPushed #%d", i))
	}

	// Scroll all the way to the bottom, then trigger ticks & verify zero upward clamp!
	for range 8 {
		tt.Scroll(ui.Point{X: 180, Y: 360}, 0, 400)
		tt.Frame()
	}
	rmBefore, ok := tt.Find(L.MobileRemoveDevice())
	if !ok {
		t.Fatal("Remove device button not found at bottom")
	}
	for range 3 {
		st := *a.status
		st.Watching = []localapi.Watched{{
			DeviceID: "657365333", State: "watching", ReceivedAt: time.Now().UnixMilli(),
			Sample: makeSample(45),
		}}
		a.statusPushed(&st)
		tt.Frame()
		a.bumpWatch()
		tt.Frame()
	}
	rmAfter, ok := tt.Find(L.MobileRemoveDevice())
	if !ok {
		t.Fatal("Remove device button disappeared")
	}
	if rmAfter.Y > rmBefore.Y+4 {
		t.Fatalf("bottom-scrolled Device Detail snapped upward after status ticks: before.Y=%v after.Y=%v", rmBefore.Y, rmAfter.Y)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}

// mockTouchHost records SetTouchBounds calls so tests can verify Android
// TouchBridge capture turns on for active sessions and turns off whenever an
// overlay (Arrange Displays, Profile Editor, sheets) opens.
type mockTouchHost struct {
	androidhost.Host
	mu       sync.Mutex
	captured bool
	ex1      ui.Rect
	calls    int
}

func (m *mockTouchHost) SetTouchBounds(capture bool, _, _, _, _, _, _, _, _, ex1L, ex1T, ex1R, ex1B, _, _, _, _ float64) {
	m.mu.Lock()
	m.captured = capture
	m.ex1 = ui.Rect{X: float32(ex1L), Y: float32(ex1T), W: float32(ex1R - ex1L), H: float32(ex1B - ex1T)}
	m.calls++
	m.mu.Unlock()
}

func (m *mockTouchHost) SetSessions(string, string, int64) bool { return true }

// ClipboardImage keeps foreground tests away from the system clipboard.
func (m *mockTouchHost) ClipboardImage(string) androidhost.ClipImage { return androidhost.ClipImage{} }

// TestMobileKeyboardMutualExclusionAndOverlayTouchBlock verifies that:
//  1. A connected mobile viewer stage does not trigger Android's system IME
//     while Kyokai's custom keyboard is open (no TextInputClient on mobile stage).
//  2. Opening "Type Text" (system IME) closes Kyokai's custom keyboard so both
//     keyboards never appear simultaneously.
//  3. Opening Arrange Displays or Mobile Profile Editor suppresses native
//     TouchBridge capture (SetTouchBounds(false)) and restores it when closed.
func TestMobileKeyboardMutualExclusionAndOverlayTouchBlock(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	th := &mockTouchHost{}
	a.mobile.host = th
	v := a.newViewer("657365333", localapi.About{Name: "Desk Rig", OS: "windows"}, desktopWant, false, 0)
	v.mu.Lock()
	v.phase = localapi.SessionInfo{ID: 1, State: "connected", Peer: localapi.About{Name: "Desk Rig", OS: "windows"}}
	v.start = videoStart{Width: 1920, Height: 1080}
	v.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 9)))
	v.mu.Unlock()
	a.mobile.activeSession = v.tabKey()

	var viewCtx *ui.Context
	tt := ui.NewTester(func() {
		viewCtx = ui.Current()
		a.MobileView()
	}, 390, 844)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	u := a.mobile.views[v.tabKey()]
	if u == nil || !u.kbOpen {
		t.Fatalf("expected auto-open Kyokai keyboard on portrait 16:9 letterbox, got u=%v", u)
	}
	if viewCtx.FocusTakesText() {
		t.Fatal("connected mobile viewer stage must not request system IME (FocusTakesText() == true)")
	}
	th.mu.Lock()
	activeCap := th.captured
	th.mu.Unlock()
	if !activeCap {
		t.Fatal("expected TouchBridge capture ON while connected session has no overlay open")
	}

	// Opening Type Text ("Aa") must close Kyokai's custom keyboard and pause TouchBridge.
	if err := tt.Click("Aa"); err != nil {
		t.Fatalf("click Aa (Type Text) button on custom keyboard: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !a.mobile.typeTextOpen {
		t.Fatal("expected Type Text sheet to open")
	}
	if u.kbOpen {
		t.Fatal("Kyokai custom keyboard must close when Type Text (system IME) opens")
	}
	th.mu.Lock()
	ttCap := th.captured
	th.mu.Unlock()
	if ttCap {
		t.Fatal("TouchBridge must not capture while Type Text sheet is open")
	}

	// Close Type Text -> TouchBridge resumes; open Arrange Displays -> TouchBridge turns OFF!
	a.mobile.typeTextOpen = false
	a.mobile.bump()
	tt.Frame()
	th.mu.Lock()
	resumedCap := th.captured
	th.mu.Unlock()
	if !resumedCap {
		t.Fatal("expected TouchBridge capture to resume after closing Type Text")
	}

	a.mobile.arrangeSheetOpen = true
	a.mobile.bump()
	tt.Frame()
	th.mu.Lock()
	arrCap := th.captured
	th.mu.Unlock()
	if arrCap {
		t.Fatal("TouchBridge must turn OFF while Select & arrange displays overlay is open")
	}

	a.mobile.arrangeSheetOpen = false
	a.openMobileProfileEditor(DisplayProfile{
		ID:       "p-touch",
		Name:     "Touch Guard",
		Displays: defaultDisplayRefs(2),
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeHost}},
	}, false)
	tt.Frame()
	th.mu.Lock()
	peCap := th.captured
	th.mu.Unlock()
	if peCap {
		t.Fatal("TouchBridge must turn OFF while Mobile Profile Editor overlay is open")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}

// TestMobileFloatingDockClearanceAndSettingsNoSnapBack verifies that:
//  1. Settings sub-pages (Input, This Device, etc.) leave bottom clearance above
//     the floating navigation island so bottom controls scroll above the dock.
//  2. Periodic status ticks, watch ticks, and toggling prefs never snap Settings
//     ScrollViews back to the top.
//  3. Wide-mode Settings left category ScrollView stays mounted across page
//     switches without snapping back to the top.
//  4. Clipboard History sheet ScrollView stays mounted across toast / clipRev
//     updates without snapping back to the top.
func TestMobileFloatingDockClearanceAndSettingsNoSnapBack(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	a.prefs.NavPlacement = "bottom"
	a.mobile.navTab = 2
	a.mobile.settingsPage = mobSetInput
	a.mobile.settingsOpen = true

	tt := ui.NewTester(a.MobileView, 390, 700)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	// Floating island top edge sits at H - mobileIslandBottom - mobileIslandH = 700 - 12 - 64 = 624.
	dockTop := float32(700) - mobileIslandBottom - mobileIslandH

	// Scroll Settings › Input all the way to the bottom.
	for range 8 {
		tt.Scroll(ui.Point{X: 195, Y: 320}, 0, 300)
		tt.Frame()
	}
	bottomItem, ok := tt.Find(L.MobileLaptopSafeArea())
	if !ok {
		t.Fatalf("bottom Input toggle not found: %q", tt.Texts())
	}
	if bottomItem.Y+bottomItem.H > dockTop+2 {
		t.Fatalf("bottom Settings › Input control overlaps floating dock: itemBottom=%v dockTop=%v", bottomItem.Y+bottomItem.H, dockTop)
	}
	shot(t, tt, "mobile-settings-input-bottom-clearance")

	// Trigger status push, watch tick, and prefs toggle: scroll must NOT snap back to top!
	beforeY := bottomItem.Y
	st := *a.status
	a.statusPushed(&st)
	a.bumpWatch()
	a.mu.Lock()
	cur := a.prefs
	cur.PictureTop = !cur.PictureTop
	a.mu.Unlock()
	a.setPrefs(cur)
	tt.Frame()
	tt.Frame()

	afterItem, ok := tt.Find(L.MobileLaptopSafeArea())
	if !ok {
		t.Fatal("bottom Input toggle disappeared after status/prefs updates")
	}
	if afterItem.Y > beforeY+10 {
		t.Fatalf("Settings › Input snapped back to top after updates: beforeY=%v afterY=%v", beforeY, afterItem.Y)
	}

	// Verify Clipboard History sheet ScrollView does not snap back on toast / ms.bump / clipRev.
	v := a.newViewer("657365333", localapi.About{Name: "Desk Rig"}, desktopWant, false, 0)
	v.mu.Lock()
	for i := range 12 {
		v.clip.history = append(v.clip.history, clipEntry{
			at:   time.Now().Add(-time.Duration(i) * time.Second),
			text: fmt.Sprintf("Clipboard entry #%02d with enough text to scroll cleanly", i),
			host: i%2 == 0,
		})
	}
	v.mu.Unlock()
	a.mobile.clipSheetOpen = true
	a.mobile.bump()
	tt.Frame()
	tt.Frame()

	for range 6 {
		tt.Scroll(ui.Point{X: 195, Y: 480}, 0, 250)
		tt.Frame()
	}
	entry11Before, ok := tt.Find("Clipboard entry #11 with enough text to scroll cleanly")
	if !ok {
		t.Fatal("last clipboard entry not found after scrolling")
	}
	a.update(func() { a.setToast(L.MobileCopied(), false) })
	a.mobile.bump()
	v.bumpClip()
	tt.Frame()
	tt.Frame()
	entry11After, ok := tt.Find("Clipboard entry #11 with enough text to scroll cleanly")
	if !ok {
		t.Fatal("last clipboard entry disappeared after toast/clipRev")
	}
	if entry11After.Y > entry11Before.Y+10 {
		t.Fatalf("Clipboard sheet snapped back to top on toast/clipRev: beforeY=%v afterY=%v", entry11Before.Y, entry11After.Y)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}

	// Verify wide-mode Settings left category ScrollView stays scrolled across page switches.
	a.mobile.clipSheetOpen = false
	a.mobile.navTab = 2
	a.mobile.settingsPage = mobSetDevice
	a.mobile.bump()
	ttWide := ui.NewTester(a.MobileView, 960, 480)
	defer ttWide.Close()
	ttWide.Frame()
	ttWide.Frame()
	for range 5 {
		ttWide.Scroll(ui.Point{X: 160, Y: 220}, 0, 180)
		ttWide.Frame()
	}
	aboutBefore, ok := ttWide.Find(L.MobileSectionAbout())
	if !ok {
		t.Fatal("About category not found in wide Settings rail")
	}
	if err := ttWide.Click(L.MobileSectionAbout()); err != nil {
		t.Fatalf("click About category: %v", err)
	}
	ttWide.Frame()
	ttWide.Frame()
	aboutAfter, ok := ttWide.Find(L.MobileSectionAbout())
	if !ok {
		t.Fatal("About category disappeared after switching Settings page")
	}
	if aboutAfter.Y > aboutBefore.Y+10 {
		t.Fatalf("wide Settings left category ScrollView snapped back to top on page switch: beforeY=%v afterY=%v", aboutBefore.Y, aboutAfter.Y)
	}
	if u := ttWide.Untracked(); len(u) > 0 {
		t.Fatalf("wide settings untracked reads: %v", u)
	}
	if w := ttWide.OwnedWrites(); len(w) > 0 {
		t.Fatalf("wide settings owned writes: %v", w)
	}
	if se := ttWide.StaticEffects(); len(se) > 0 {
		t.Fatalf("wide settings static effects: %v", se)
	}
}

// TestMobileWatchNavigation keeps a selected device in the status lease only
// while its detail is visible, even as a worker refreshes the lease during Back.
func TestMobileWatchNavigation(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.visible = true
	defer a.cancel()
	const device = "657365333"
	a.mobile.selectedDev = device
	hosts := func() []string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.statusHosts()
	}
	check := func(want ...string) {
		t.Helper()
		if got := hosts(); !slices.Equal(got, want) {
			t.Fatalf("watched hosts %v, want %v", got, want)
		}
	}
	check(device)
	a.visible = false
	check()
	a.visible = true
	for _, step := range []struct {
		change func()
		want   []string
	}{
		{func() { a.selectMobileNavTab(1) }, nil},
		{func() { a.selectMobileNavTab(0) }, []string{device}},
		{a.mobileBack, nil},
	} {
		done := make(chan struct{})
		go func() {
			_ = hosts()
			close(done)
		}()
		step.change()
		<-done
		check(step.want...)
	}
}

// TestMobileOpenDesktopAndToolbarTouchExclusion is the regression test for:
//  1. Clicking "Open Desktop" on Android (Device Detail, Devices list quick
//     button, and Settings › Networks › Connect calling connectDevice directly)
//     must not enter mutual recursion between connectDevice and mobileOpenDesktop.
//  2. The connected mobile viewer must populate TouchBridge's floating-toolbar
//     exclusion rect (ex1) immediately on first connect and update it immediately
//     whenever the toolbar folds into the 44dp handle or unfolds back to the pill.
//  3. Auto-applying a saved single-pane DisplayProfile on mobile stays single-pane.
func TestMobileOpenDesktopAndToolbarTouchExclusion(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	i18n.SetLocaleFunc(func() string { return "en" })

	a := demoApp(t)
	a.window = &mygo.Window{}
	a.initMobile()
	th := &mockTouchHost{}
	a.mobile.host = th

	const dev1 = "657365333"
	const dev2 = "777888999"
	a.status.Network.State = "online"
	a.status.Network.Networks = []localapi.NetworkState{{
		ID:     "net-1",
		Label:  "Home Mesh",
		Joined: true,
		NetworkNode: localapi.NetworkNode{
			State: "online",
			Devices: []localapi.NetworkDevice{
				{DeviceID: dev1, Name: "Studio Rig", Path: "direct", LatencyMS: 4},
				{DeviceID: dev2, Name: "Lab Box", Path: "relay", LatencyMS: 22},
			},
		},
	}}
	a.status.Network.Devices = []localapi.NetworkDevice{
		{DeviceID: dev1, Name: "Studio Rig", Path: "direct", LatencyMS: 4},
		{DeviceID: dev2, Name: "Lab Box", Path: "relay", LatencyMS: 22},
	}
	a.status.Recent = []localapi.RecentDevice{
		{
			DeviceID: dev1,
			Last:     1797400000,
			Features: []string{featureMultiDisplay},
			About:    localapi.About{Name: "Studio Rig", OS: "windows"},
		},
		{
			DeviceID: dev2,
			Last:     1797399900,
			About:    localapi.About{Name: "Lab Box", OS: "linux"},
		},
	}
	a.mobile.selectedDev = dev1

	tt := ui.NewTester(a.MobileView, 390, 844)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	// 1. Click "Open Desktop" from Device Detail (must not stack-overflow!).
	if err := tt.Click(L.MobileOpenDesktop()); err != nil {
		t.Fatalf("click Open Desktop in Device Detail: %v", err)
	}
	v1 := a.viewerFor(dev1)
	if v1 == nil {
		t.Fatal("Open Desktop did not create viewer for dev1")
	}
	if a.mobile.activeSession != dev1 {
		t.Fatalf("activeSession = %q, want %q", a.mobile.activeSession, dev1)
	}
	if v1.home.Load() != a.main {
		t.Fatal("viewer home window not bound to a.main (redial would immediately close session)")
	}
	tt.Frame()
	tt.Frame()

	// 2. Transition dev1 to connected + live bitmap and verify TouchBridge ex1 (floating toolbar).
	v1.mu.Lock()
	v1.phase = localapi.SessionInfo{ID: 101, State: "connected", Peer: localapi.About{Name: "Studio Rig", OS: "windows"}}
	v1.pumping = true
	v1.control = true
	v1.state = ""
	v1.start = videoStart{Width: 1920, Height: 1080}
	v1.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 16, 9)))
	v1.mu.Unlock()
	v1.bump()
	a.mobile.bump()
	tt.Frame()
	tt.Frame()

	th.mu.Lock()
	cap1, ex1 := th.captured, th.ex1
	th.mu.Unlock()
	if !cap1 {
		t.Fatal("expected TouchBridge capture ON once desktop video is live")
	}
	if ex1.W < 180 || ex1.H < 48 {
		t.Fatalf("expanded floating toolbar exclusion rect ex1 not populated on connect: got %+v", ex1)
	}

	// 3. Fold floating toolbar -> ex1 must immediately shrink to the 56x56 handle rect.
	if err := tt.Click(L.MobileA11yHideToolbar()); err != nil {
		t.Fatalf("click Fold toolbar: %v", err)
	}
	tt.Frame()
	tt.Frame()
	th.mu.Lock()
	exFold := th.ex1
	th.mu.Unlock()
	if exFold.W < 50 || exFold.W > 62 || exFold.H < 50 || exFold.H > 62 {
		t.Fatalf("folded handle exclusion rect ex1 unexpected: got %+v, want ~56x56", exFold)
	}

	// 4. Unfold floating toolbar -> ex1 must immediately expand back to the full pill rect.
	if err := tt.Click(L.MobileA11yShowToolbar()); err != nil {
		t.Fatalf("click Unfold toolbar: %v", err)
	}
	tt.Frame()
	tt.Frame()
	th.mu.Lock()
	exUnfold := th.ex1
	th.mu.Unlock()
	if exUnfold.W < 180 || exUnfold.H < 48 {
		t.Fatalf("unfolded toolbar exclusion rect ex1 not updated: got %+v", exUnfold)
	}

	// 5. Go Back to Device Detail and tap Open Desktop again (existing connected viewer).
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("click Back from viewer: %v", err)
	}
	tt.Frame()
	if a.mobile.activeSession != "" {
		t.Fatalf("activeSession after Back = %q, want empty", a.mobile.activeSession)
	}
	if err := tt.Click(L.MobileOpenDesktop()); err != nil {
		t.Fatalf("second click Open Desktop: %v", err)
	}
	tt.Frame()
	if a.mobile.activeSession != dev1 {
		t.Fatalf("activeSession after re-opening = %q, want %q", a.mobile.activeSession, dev1)
	}

	// 6. Calling connectDevice directly (as Settings › Networks › Connect does) opens dev2 on mobile.
	a.connectDevice(dev2, "", localapi.About{Name: "Lab Box", OS: "linux"})
	v2 := a.viewerFor(dev2)
	if v2 == nil {
		t.Fatal("connectDevice on mobile did not create viewer for dev2")
	}
	if a.mobile.activeSession != dev2 {
		t.Fatalf("activeSession after connectDevice(dev2) = %q, want %q", a.mobile.activeSession, dev2)
	}
	tt.Frame()
	tt.Frame()

	// 7. Single-pane DisplayProfile auto-apply on mobile stays single-pane (never creates extra viewers).
	prof := DisplayProfile{
		ID:       "p-mob-auto",
		Name:     "Mob Dual",
		Displays: defaultDisplayRefs(2),
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow}},
	}
	if err := a.saveDisplayProfile(prof); err != nil {
		t.Fatalf("saveDisplayProfile: %v", err)
	}
	a.setDeviceProfile(v1.prefsKey(), prof.ID)
	d2 := hostDisplays{List: []hostDisplay{
		{Width: 1920, Height: 1080, Primary: true},
		{X: 1920, Width: 1920, Height: 1080},
	}}
	if !v1.maybeApplyDefaultProfile(d2) {
		t.Fatal("expected single-pane DisplayProfile to auto-apply on mobile")
	}
	if n := len(a.desktops(dev1)); n != 1 {
		t.Fatalf("mobile profile auto-apply opened %d viewers, want 1", n)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects: %v", se)
	}
}
