package gui

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/egoist/mygo/ui"
)

// topTabsDesktop is a demo app in the top tab bar with a desktop's picture
// alone in the main window.
func topTabsDesktop(t *testing.T) (*App, *viewer) {
	a := demoApp(t)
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
	tb := &viewer{app: a, device: "402118905", title: "NUC · 402 118 905",
		phase: localapi.SessionInfo{ID: 2, DeviceID: "402118905", State: "connected"}}
	a.viewers[tb.tabKey()] = tb
	a.main.tabs = append(a.main.tabs, tb)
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
	a, tb := topTabsDesktop(t)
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
	var diagnostics bytes.Buffer
	output := log.Writer()
	log.SetOutput(&diagnostics)
	defer log.SetOutput(output)
	a, v := topTabsDesktop(t)
	tt := ui.NewTester(a.main.view, 1600, 900)
	defer tt.Close()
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
	log.SetOutput(output)
	if bytes.Contains(diagnostics.Bytes(), []byte("ui: key top-")) {
		t.Error("tab controls shared a key during a switch")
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
	// The shared theme uses a translucent divider over the pane surface.
	theme := readableTheme(ui.LightTheme())
	border := theme.Border.Over(theme.Background)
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

// TestFitTabs: the top tabs besides the shown one lose their names first,
// then their ×, then as few as need go into the More menu
// (doc/en-us/gui.md, "Top tabs").
func TestFitTabs(t *testing.T) {
	const active = 200
	full := float32(3*140 + 2*tabGap)
	noName := 2*(tabIconXW+tabGap) + tabIconW // two panes of their own and a group
	icons := iconsWidth(3)
	with := func(room float32) tabStrip {
		return tabStrip{room: active + tabGap + room, active: active, full: full, closable: 2, fixed: 1}
	}
	cases := []struct {
		name string
		f    tabStrip
		want stripFit
	}{
		{"no other tabs", tabStrip{room: 10, active: active}, stripFit{}},
		{"all with names", with(full), stripFit{form: tabsFull}},
		{"a point short of the names", with(full - 1), stripFit{form: tabsNoName}},
		{"icons and ×", with(noName), stripFit{form: tabsNoName}},
		{"a point short of the ×", with(noName - 1), stripFit{form: tabsIconOnly}},
		{"icons alone", with(icons), stripFit{form: tabsIconOnly}},
		{"a point short of the icons", with(icons - 1), stripFit{form: tabsMenu, keep: 1}},
		{"one icon and More", with(tabIconW + tabGap + tabMoreW), stripFit{form: tabsMenu, keep: 1}},
		{"More alone", with(tabMoreW), stripFit{form: tabsMenu}},
		{"not even More", with(0), stripFit{form: tabsMenu}},
		{"Home shown: no shown tab among them", tabStrip{room: full, full: full, closable: 3}, stripFit{form: tabsFull}},
	}
	for _, c := range cases {
		if got := fitTabs(c.f); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// TestKeptTabs: in the More menu's form the tabs nearest the shown one keep
// their place, the one before it first.
func TestKeptTabs(t *testing.T) {
	cases := []struct {
		name  string
		n, at int
		fit   stripFit
		want  string
	}{
		{"names", 4, 2, stripFit{form: tabsFull}, "xxxx"},
		{"icons", 4, 2, stripFit{form: tabsIconOnly}, "xxxx"},
		{"two round the shown one", 5, 2, stripFit{form: tabsMenu, keep: 2}, ".xx.."},
		{"three round it", 5, 2, stripFit{form: tabsMenu, keep: 3}, "xxx.."},
		{"Home shown: the first", 5, 0, stripFit{form: tabsMenu, keep: 3}, "xxx.."},
		{"shown last: the last", 5, 5, stripFit{form: tabsMenu, keep: 3}, "..xxx"},
		{"none", 3, 1, stripFit{form: tabsMenu}, "..."},
	}
	for _, c := range cases {
		got := ""
		for _, k := range keptTabs(c.n, c.at, c.fit) {
			if k {
				got += "x"
			} else {
				got += "."
			}
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestTopTabsFit sweeps a window with twelve top tabs from wide to narrow on a
// real layout: the shown tab keeps its name throughout, the others narrow
// step by step and never widen as the window does, nothing is cut off at
// the bar's end, and the tabs that do not fit are in the More menu.
// Regression: the tabs scrolled sideways.
func TestTopTabsFit(t *testing.T) {
	a, v := topTabsDesktop(t)
	names := []string{"Intel NUC8i5BEH", "Build Server", "Living Room PC", "MacBook Air", "ThinkPad X1",
		"Studio Linux", "Office PC", "Lab Server", "Media Box", "Spare Laptop", "Garage PC"}
	for i, n := range names {
		id := fmt.Sprintf("4021189%02d", i)
		a.status.Recent = append(a.status.Recent, localapi.RecentDevice{DeviceID: id, About: localapi.About{Name: n}})
		w := &viewer{app: a, device: id, title: n + " · " + groupDigits(id),
			phase: localapi.SessionInfo{ID: uint64(i + 2), DeviceID: id, State: "connected"}}
		a.viewers[id] = w
		a.main.tabs = append(a.main.tabs, w)
		a.main.placeLocked(w, nil, zoneMiddle)
		w.home.Store(a.main)
	}
	a.main.show(v)
	const wide = 3400
	tt := ui.NewTester(a.main.view, wide, 900)
	settleFrames(tt)
	shot(t, tt, "toptabs-fit-wide")
	if f := a.main.stripSig.Peek(); f.form != tabsFull {
		t.Fatalf("wide window: other tabs %+v, want with their names", f)
	}

	search := L.SidebarSearch(shortcutName("K"))
	prev, wasIn := tabsFull, a.main.inTab != ""
	seen := map[tabForm]bool{}
	for w := float32(wide); w >= mainMinW; w -= 8 {
		tt.Resize(w, 900)
		settleFrames(tt)
		f := a.main.stripSig.Peek()
		in := a.main.inTab != ""
		seen[f.form] = true
		// The others widen only as the controls leave the shown tab for
		// its pane's header, after they lost their names and their ×.
		if f.form < prev && !(wasIn && !in) {
			t.Fatalf("width %v: other tabs widened to %v from %v as the window narrowed", w, f.form, prev)
		}
		if wasIn && !in && prev < tabsIconOnly {
			t.Fatalf("width %v: the controls left the shown tab with the others in form %v, want by their icons first", w, prev)
		}
		if in && f.form == tabsMenu {
			t.Fatalf("width %v: tabs in the More menu with the controls in the shown tab", w)
		}
		prev, wasIn = f.form, in
		r, ok := tt.Find("Studio Mac")
		if !ok || r.W < 60 {
			t.Fatalf("width %v: the shown tab's name at %+v (shown %v)", w, r, ok)
		}
		// The shown tab keeps its ×; the others have theirs until they are
		// drawn by their icons alone.
		wantX := 1
		if f.form <= tabsNoName {
			wantX += len(names)
		}
		if got := barCloses(tt, r); got != wantX {
			t.Fatalf("width %v (%+v): %d × in the bar, want %d", w, f, got, wantX)
		}
		end, ok := tt.Find(search)
		if !ok {
			t.Fatalf("width %v: no search button", w)
		}
		_, at := a.main.otherTabs()
		kept := keptTabs(len(names), at, f)
		for i, n := range names {
			if !kept[i] {
				continue // in the More menu
			}
			r, ok := tt.Find(n)
			if !ok {
				t.Fatalf("width %v (%+v): no tab for %q", w, f, n)
			}
			if r.X+r.W > end.X {
				t.Fatalf("width %v (%+v): %q's tab at %+v runs under search at %+v", w, f, n, r, end)
			}
			want := map[tabForm]float32{tabsNoName: tabIconXW, tabsIconOnly: tabIconW, tabsMenu: tabIconW}[f.form]
			if want > 0 && r.W != want {
				t.Errorf("width %v (%+v): %q's tab %v wide, want %v", w, f, n, r.W, want)
			}
		}
	}
	for _, form := range []tabForm{tabsFull, tabsNoName, tabsIconOnly, tabsMenu} {
		if !seen[form] {
			t.Errorf("sweep: other tabs never took form %v", form)
		}
	}
	shot(t, tt, "toptabs-fit-narrow")

	// The More menu shows a tab it holds.
	f := a.main.stripSig.Peek()
	_, at := a.main.otherTabs()
	kept := keptTabs(len(names), at, f)
	last := names[len(names)-1]
	if kept[len(names)-1] {
		t.Fatalf("narrowest (%+v): %q still in the bar", f, last)
	}
	if err := tt.Click(L.ActionMore()); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	if err := tt.ChooseMenuItem(last); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	if got := a.main.shown(); got == nil || got.head().title != last {
		t.Errorf("chosen from More: %v shown, want %q", got, last)
	}

	// Widened again, every tab has its name and its × back.
	tt.Resize(wide, 900)
	settleFrames(tt)
	if f := a.main.stripSig.Peek(); f.form != tabsFull {
		t.Fatalf("widened again: other tabs %+v, want with their names", f)
	}
	r, ok := tt.Find(last)
	if !ok {
		t.Fatalf("widened again: no tab for %q", last)
	}
	if got, want := barCloses(tt, r), len(names)+1; got != want {
		t.Errorf("widened again: %d × in the bar, want %d", got, want)
	}
}

// barCloses counts the close buttons level with tab, a top tab's bounds.
func barCloses(tt *ui.Tester, tab ui.Rect) int {
	n := 0
	mid := float64(tab.Y + tab.H/2)
	for _, nd := range tt.Access().Nodes {
		if nd.Label == L.PaneClose() && nd.Bounds.Y <= mid && mid <= nd.Bounds.Y+nd.Bounds.H {
			n++
		}
	}
	return n
}

// TestSidebarRowsClose checks that in the sidebar each pane's row has a ×, as
// its top tab and its header do, Home's none, and that a row's × closes its
// pane alone.
func TestSidebarRowsClose(t *testing.T) {
	a, v := topTabsDesktop(t)
	a.prefs.NavLayout = "sidebar"
	a.prefs.SidebarRail = false
	id := "402118999"
	a.status.Recent = append(a.status.Recent, localapi.RecentDevice{DeviceID: id, About: localapi.About{Name: "Build Server"}})
	w := &viewer{app: a, device: id, title: "Build Server · " + groupDigits(id),
		phase: localapi.SessionInfo{ID: 2, DeviceID: id, State: "connected"}}
	a.viewers[id] = w
	a.main.tabs = append(a.main.tabs, w)
	a.main.placeLocked(w, nil, zoneMiddle)
	w.home.Store(a.main)
	a.main.show(v)
	tt := ui.NewTester(a.main.view, 1200, 760)
	settleFrames(tt)
	shot(t, tt, "sidebar-rows-close")

	rowClose := func(name string) (ui.Rect, int) {
		r, ok := tt.Find(name)
		if !ok || r.X > shellSidebarW {
			t.Fatalf("no sidebar row for %q (%+v)", name, r)
		}
		var x ui.Rect
		n := 0
		mid := float64(r.Y + r.H/2)
		for _, nd := range tt.Access().Nodes {
			b := nd.Bounds
			if nd.Label == L.PaneClose() && b.X < float64(shellSidebarW) && b.Y <= mid && mid <= b.Y+b.H {
				x = ui.Rect{X: float32(b.X), Y: float32(b.Y), W: float32(b.W), H: float32(b.H)}
				n++
			}
		}
		return x, n
	}
	if _, n := rowClose(L.NavHome()); n != 0 {
		t.Errorf("Home's row: %d ×, want none", n)
	}
	if _, n := rowClose("Studio Mac"); n != 1 {
		t.Errorf("the shown pane's row: %d ×, want 1", n)
	}
	x, n := rowClose("Build Server")
	if n != 1 {
		t.Fatalf("the other pane's row: %d ×, want 1", n)
	}
	tt.ClickAt(x.Center())
	settleFrames(tt)
	a.main.mu.Lock()
	left := slices.Contains(a.main.tabs, tab(w))
	kept := slices.Contains(a.main.tabs, tab(v))
	a.main.mu.Unlock()
	if left || !kept {
		t.Errorf("after the row's ×: Build Server open %v, Studio Mac open %v; want closed, open", left, kept)
	}
}
