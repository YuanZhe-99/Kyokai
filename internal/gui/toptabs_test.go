package gui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/egoist/mygo/ui"
)

// topTabsDesktop is a demo app in the top tab bar with a desktop's picture
// alone in the main window.
func topTabsDesktop(t *testing.T) (*App, *viewer) {
	a := aiDemoApp(t)
	a.prefs.NavLayout = "top"
	v := &viewer{app: a, device: "657365333", title: "Studio Mac · 657 365 333", preset: 1, fpsCap: "30 fps",
		start: videoStart{Codec: "h264", Width: 320, Height: 180}, bm: ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 320, 180))),
		phase: localapi.SessionInfo{ID: 1, DeviceID: "657365333", State: "connected"}, pumping: true}
	a.viewers[v.device] = v
	a.main.tabs = append(a.main.tabs, v)
	a.main.placeLocked(v, nil, zoneMiddle)
	v.home.Store(a.main)
	return a, v
}

// settleFrames runs frames until the layout's choices have followed each other.
func settleFrames(tt *ui.Tester) {
	for range 8 {
		tt.Frame()
	}
}

// shot writes the tester's picture to SCREENSHOT_DIR, when set, for review.
func shot(t *testing.T, tt *ui.Tester, name string) {
	dir := os.Getenv("SCREENSHOT_DIR")
	if dir == "" {
		return
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

// TestTopTabControls checks the pane's controls in its top tab on a real
// layout (doc/en-us/gui.md, "Top tabs"): there in a wide window, in the
// header in a narrow one, moving once each way as the window is dragged
// across and back, never changing while the width does not, and never with
// two panes shown.
func TestTopTabControls(t *testing.T) {
	a, v := topTabsDesktop(t)
	key := v.tabKey()
	tt := ui.NewTester(a.main.view, 1600, 900)
	settleFrames(tt)
	shot(t, tt, "toptabs-wide")
	if a.main.inTab != key {
		t.Fatalf("wide window: controls in the tab of %q, want %q", a.main.inTab, key)
	}
	if r, ok := tt.Find(L.PanePopOut()); !ok || r.Y > 46 {
		t.Errorf("wide window: Open in a window of its own at %+v (found %v), want in the tab bar", r, ok)
	}

	tt.Resize(900, 900)
	settleFrames(tt)
	shot(t, tt, "toptabs-narrow")
	if a.main.inTab != "" {
		t.Fatalf("narrow window: controls in the tab of %q, want the header", a.main.inTab)
	}
	if r, ok := tt.Find(L.PanePopOut()); !ok || r.Y <= 46 {
		t.Errorf("narrow window: Open in a window of its own at %+v (found %v), want in the header", r, ok)
	}

	// A sweep across and back: once in, once out, and at every width the
	// same answer frame after frame.
	moves, in := 0, false
	sweep := func(w float32) {
		tt.Resize(w, 900)
		tt.Frame()
		tt.Frame()
		got := a.main.inTab == key
		for range 4 {
			tt.Frame()
			if (a.main.inTab == key) != got {
				t.Fatalf("width %v: the controls moved with the width unchanged", w)
			}
		}
		if got != in {
			in, moves = got, moves+1
		}
	}
	for w := float32(900); w <= 1700; w += 8 {
		sweep(w)
	}
	for w := float32(1700); w >= 900; w -= 8 {
		sweep(w)
	}
	if moves != 2 {
		t.Errorf("sweep 900→1700→900: the controls moved %d times, want 2", moves)
	}

	// Two panes shown keep their headers, however wide.
	tb := addAITab(a, "657365333", AIRecord{ID: "h", Device: "657365333", Title: "Rename the report", Updated: 1})
	a.main.mu.Lock()
	a.main.placeLocked(tb, v, zoneRight)
	a.main.mu.Unlock()
	a.main.bump()
	tt.Resize(1700, 900)
	settleFrames(tt)
	shot(t, tt, "toptabs-split")
	if a.main.inTab != "" {
		t.Errorf("two panes shown: controls in the tab of %q, want their headers", a.main.inTab)
	}
	// One of them maximized is the one shown: its controls, Restore and its
	// own × go into the group's tab.
	a.main.toggleZoom(tb)
	settleFrames(tt)
	shot(t, tt, "toptabs-zoom")
	if a.main.inTab != tb.tabKey() {
		t.Errorf("maximized: controls in the tab of %q, want %q", a.main.inTab, tb.tabKey())
	}
	if r, ok := tt.Find(L.PaneRestore()); !ok || r.Y > 46 {
		t.Errorf("maximized: Restore at %+v (found %v), want in the tab bar", r, ok)
	}
	a.main.toggleZoom(tb)
	settleFrames(tt)

	// Back to the sidebar, every pane has its header.
	a.setNavLayout("sidebar")
	settleFrames(tt)
	if a.main.inTab != "" {
		t.Errorf("sidebar: controls in the tab of %q", a.main.inTab)
	}
}

// TestTopTabControlsAI checks an AI session's Rename and Watch its screen
// going into its top tab with its splits, and its header back while its
// title is typed.
func TestTopTabControlsAI(t *testing.T) {
	a := aiDemoApp(t)
	a.prefs.NavLayout = "top"
	tb := addAITab(a, "657365333", AIRecord{ID: "h", Device: "657365333", Title: "Rename the report", Updated: 1})
	tt := ui.NewTester(a.main.view, 1500, 860)
	settleFrames(tt)
	shot(t, tt, "toptabs-ai")
	if a.main.inTab != tb.tabKey() {
		t.Fatalf("controls in the tab of %q, want the AI session's", a.main.inTab)
	}
	if r, ok := tt.Find(L.AIRename()); !ok || r.Y > 46 {
		t.Errorf("Rename at %+v (found %v), want in the tab bar", r, ok)
	}
	name := "Q3"
	tb.renaming = &name
	a.bumpUI()
	settleFrames(tt)
	if a.main.inTab != "" {
		t.Errorf("renaming: controls in the tab of %q, want the header", a.main.inTab)
	}
}

// TestTopTabControlsHome checks that Home alone, as a fresh start shows it,
// gives its splits to its tab.
func TestTopTabControlsHome(t *testing.T) {
	a := demoApp(t)
	a.prefs.NavLayout = "top"
	tt := ui.NewTester(a.main.view, 1200, 760)
	settleFrames(tt)
	shot(t, tt, "toptabs-home")
	if a.main.inTab != a.home.tabKey() {
		t.Fatalf("Home alone: controls in the tab of %q, want %q", a.main.inTab, a.home.tabKey())
	}
	if r, ok := tt.Find(L.PaneSplitRight()); !ok || r.Y > 46 {
		t.Errorf("Home alone: Split right at %+v (found %v), want in the tab bar", r, ok)
	}
}

// TestTopTabSplitListCloses checks that choosing a pane from the split list
// of a pane whose controls are in its top tab leaves no menu counted open:
// the choice remounts the tab, and a list counted open froze the top tabs
// (and kept the keyboard from the panes) for good.
func TestTopTabSplitListCloses(t *testing.T) {
	a := aiDemoApp(t)
	a.prefs.NavLayout = "top"
	tb := addAITab(a, "657365333", AIRecord{ID: "s", Device: "657365333", Title: "Tidy up", Updated: 1})
	tt := ui.NewTester(a.main.view, 1600, 900)
	settleFrames(tt)
	if a.main.inTab != tb.tabKey() {
		t.Fatalf("controls in the tab of %q, want %q", a.main.inTab, tb.tabKey())
	}
	if err := tt.Click(L.PaneSplitRight()); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	if !a.covered() {
		t.Fatal("split list open: not counted open")
	}
	if err := tt.Click(L.NavHome()); err != nil { // the list's row for Home
		t.Fatal(err)
	}
	settleFrames(tt)
	if n := len(a.main.cur.shownTabs()); n != 2 {
		t.Fatalf("Home chosen from the split list: %d panes shown, want 2", n)
	}
	if a.covered() {
		t.Error("a pane chosen from the split list: a menu still counted open")
	}
	a.main.toggleZoom(tb)
	settleFrames(tt)
	if a.main.inTab != tb.tabKey() {
		t.Errorf("maximized after a split from the list: controls in the tab of %q, want %q", a.main.inTab, tb.tabKey())
	}
}

// TestRestartNetworkOffered checks that a desktop whose session failed on a
// one-way route offers to restart that network by its name, and one that
// failed otherwise does not (doc/en-us/networking.md, "One-way routes").
func TestRestartNetworkOffered(t *testing.T) {
	a, v := topTabsDesktop(t)
	a.status.Network.Networks = []localapi.NetworkState{{ID: "ba21dc6c28cb55b1", Label: "Home Lab"}}
	v.phase = localapi.SessionInfo{ID: 1, DeviceID: "657365333", State: "failed", Failure: []byte(`"broken"`)}
	v.bm, v.start, v.pumping = nil, videoStart{}, false
	tt := ui.NewTester(a.main.view, 1200, 800)
	settleFrames(tt)
	if _, ok := tt.Find(L.ViewerRestartNetwork()); ok {
		t.Fatal("offered without a one-way route")
	}
	v.mu.Lock()
	v.phase.RestartNetwork = "ba21dc6c28cb55b1"
	v.mu.Unlock()
	v.rev.Set(v.rev.Peek() + 1)
	settleFrames(tt)
	shot(t, tt, "restart-network")
	if _, ok := tt.Find(L.ViewerRestartNetwork()); !ok {
		t.Fatal("no Restart network on a one-way route")
	}
	if _, ok := tt.Find(L.ViewerRestartNetworkHint("Home Lab")); !ok {
		t.Error("the hint does not name the network")
	}
}

// TestPathChipKeepsItsWidth: the path chip says Direct, Relay or Paused over
// a delay from 8ms to T/O in slots of a fixed width, so that nothing beside
// it moves as they change: the controls stay in their top tab. Regression:
// "Input paused" widened the toolbar each time it came, and the controls
// jumped between the tab and the header with it.
func TestPathChipKeepsItsWidth(t *testing.T) {
	a, v := topTabsDesktop(t)
	v.mu.Lock()
	v.control = true
	v.mu.Unlock()
	tt := ui.NewTester(a.main.view, 1600, 900)
	settleFrames(tt)
	in := a.main.inTab
	if in == "" {
		t.Fatal("the controls are not in the tab to begin with")
	}
	states := []struct {
		name               string
		paused, recovering bool
		path               string
		delay              int
	}{
		{"direct", false, false, "direct", 8},
		{"paused", true, false, "direct", 35},
		{"relayed", false, false, "relay", 118},
		{"slow", false, false, "direct", 1240},
		{"timed out", false, true, "direct", 35},
		{"direct again", false, false, "direct", 8},
	}
	width := float32(0)
	for _, st := range states {
		v.mu.Lock()
		v.paused, v.recovering, v.host.DelayMS = st.paused, st.recovering, st.delay
		v.mu.Unlock()
		a.mu.Lock()
		if a.status == nil {
			a.status = &localapi.Status{}
		}
		a.status.Network.Devices = []localapi.NetworkDevice{{DeviceID: v.device, Path: st.path}}
		a.mu.Unlock()
		bumpSignal(v.rev)
		bumpSignal(v.statsRev)
		bumpSignal(a.statusRev)
		settleFrames(tt)
		b, _, _ := v.barState()
		p := viewPath(b, st.recovering)
		label := p.word + " " + p.delay
		r, ok := tt.Find(label)
		if !ok || r.W <= 0 {
			t.Fatalf("%s: no chip %q (%+v)", st.name, label, r)
		}
		if width == 0 {
			width = r.W
		} else if r.W != width {
			t.Errorf("%s: the chip %q is %v wide, want %v as in every state", st.name, label, r.W, width)
		}
		if a.main.inTab != in {
			t.Errorf("%s: the controls left their tab", st.name)
		}
	}
}

// TestDelayLabel: a delay fits the path chip's five characters.
func TestDelayLabel(t *testing.T) {
	for ms, want := range map[int]string{0: "0ms", 8: "8ms", 118: "118ms", 999: "999ms", 1000: "1.0s", 1240: "1.2s", 9949: "9.9s", 9950: "10s", 12400: "12s", 99499: "99s", 99500: "99s+"} {
		if got := delayLabel(ms); got != want || len(got) > 5 {
			t.Errorf("delayLabel(%d) = %q, want %q", ms, got, want)
		}
	}
}

// TestTabSwitchDrawsControlsInTabAtOnce: switching between tabs whose
// controls have been laid out before draws them in the new tab from the
// first frame. Regression: that frame showed the pane with its header and
// its toolbar over the picture, and the next one moved them into the tab.
func TestTabSwitchDrawsControlsInTabAtOnce(t *testing.T) {
	a, v := topTabsDesktop(t)
	tt := ui.NewTester(a.main.view, 1600, 900)
	settleFrames(tt)
	// Home once, so that its controls are known too.
	a.main.showHome()
	settleFrames(tt)
	for i, to := range []struct {
		tab
		name string
	}{{v, "Studio Mac"}, {a.home, "Home"}, {v, "Studio Mac"}} {
		if to.tab == tab(a.home) {
			a.main.showHome()
		} else {
			a.main.show(to.tab)
		}
		tt.Frame()
		if a.main.inTab != to.tabKey() {
			t.Fatalf("switch %d: first frame with the controls in the tab of %q, want %q", i, a.main.inTab, to.tabKey())
		}
		if r, ok := tt.Find(to.name); !ok || r.H != tabCtlH+2*tabCtlInset {
			t.Errorf("switch %d: first frame's tab %q at %+v (shown %v), want laid out with the controls", i, to.name, r, ok)
		}
	}
}

// TestTopTabEvenRoom: a tab holding its pane's controls has as much room
// above it, to the window's edge, as below it, to its pane. Regression: 3
// points above and 7 below, the panes' own half margin on top of the bar's.
func TestTopTabEvenRoom(t *testing.T) {
	a, _ := topTabsDesktop(t)
	tt := ui.NewTester(a.main.view, 1600, 900)
	settleFrames(tt)
	r, ok := tt.Find("Studio Mac")
	if !ok || r.H != tabCtlH+2*tabCtlInset {
		t.Fatalf("the tab with the controls: %+v (shown %v)", r, ok)
	}
	img := tt.Image()
	border := readableTheme(ui.LightTheme()).Border
	x := int(r.X + 40)
	pane := -1
	for y := int(r.Y + r.H); y < int(r.Y+r.H)+30; y++ {
		if near(img.RGBAAt(x, y), border) {
			pane = y
			break
		}
	}
	if pane < 0 {
		t.Fatal("no pane's edge under the tab")
	}
	above, below := int(r.Y), pane-int(r.Y+r.H)
	if above != below {
		t.Errorf("room above the tab %d, below it %d, want them even", above, below)
	}
}
