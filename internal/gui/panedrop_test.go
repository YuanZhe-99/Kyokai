package gui

import (
	"image"
	"slices"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// TestPaneDropZones: a pane of the group only swaps places; a pane from
// elsewhere goes beside on each side that fits, or only in a pane's place
// while the group shows maxPanes; a maximized group's other panes still
// count as its own.
func TestPaneDropZones(t *testing.T) {
	a, b, c, d, out := fakeTab("a"), fakeTab("b"), fakeTab("c"), fakeTab("d"), fakeTab("out")
	group2 := func() group {
		var g group
		g.split.single(a)
		g.split.place(b, a, zoneRight)
		return g
	}
	full := group2()
	full.split.place(c, a, zoneBottom)
	full.split.place(d, b, zoneBottom)
	zoomed := group2()
	zoomed.zoom = a
	for _, tc := range []struct {
		name  string
		g     group
		from  tab
		zones []dropZone
		here  string
	}{
		{"own group", group2(), b, []dropZone{zoneMiddle}, L.DropSwap()},
		{"maximized own group", zoomed, b, []dropZone{zoneMiddle}, L.DropSwap()},
		{"from elsewhere", group2(), out, []dropZone{zoneLeft, zoneRight, zoneTop, zoneBottom, zoneMiddle}, L.DropHere()},
		{"full group", full, out, []dropZone{zoneMiddle}, L.DropHere()},
	} {
		g := tc.g
		zones, here, _ := (&viewerWindow{cur: &g}).zonesFor(a, tc.from)
		var got []dropZone
		for _, z := range zones {
			got = append(got, z.zone)
		}
		if !slices.Equal(got, tc.zones) || here != tc.here {
			t.Errorf("%s: zones %v named %q, want %v named %q", tc.name, got, here, tc.zones, tc.here)
		}
	}
}

// TestPaneDropInTheWindow: in a real frame, a pane of the group dropped on
// the pane beside it swaps the two (regression: the drop changed the panes
// halfway through the frame, which drew a desktop twice and crashed), and a
// pane from another entry goes beside a pane on the side it was dropped.
func TestPaneDropInTheWindow(t *testing.T) {
	pic := image.NewRGBA(image.Rect(0, 0, 320, 180))
	a := &App{viewers: map[string]*viewer{}, services: map[string]*serviceTab{}, busy: map[string]bool{}}
	a.connected = true
	a.status = &localapi.Status{DeviceID: "482916735"}
	a.home = &homeTab{app: a}
	vw := &viewerWindow{app: a, main: true}
	a.main = vw
	vw.homeGroupLocked()
	var tabs []tab
	for i, d := range []struct{ id, title string }{{"213559601", "Alpha"}, {"657365333", "Beta"}, {"402118905", "Gamma"}} {
		v := &viewer{app: a, device: d.id, title: d.title, preset: 1, fpsCap: "30 fps",
			start: videoStart{Codec: "vp9-sw", Width: 320, Height: 180}, bm: ui.NewBitmap(pic), pumping: true,
			phase: localapi.SessionInfo{ID: uint64(i + 1), DeviceID: d.id, State: "connected"}}
		a.viewers[d.id] = v
		tabs = append(tabs, v)
		vw.tabs = append(vw.tabs, v)
		vw.placeLocked(v, nil, zoneMiddle)
		v.setTabWindow(vw)
	}
	alpha, beta, gamma := tabs[0], tabs[1], tabs[2]
	vw.placeLocked(beta, alpha, zoneRight)
	tt := ui.NewTester(vw.view, 2600, 900)
	tt.Frame()
	tt.Frame()
	// drag drags a pane's sidebar row over the panes and drops it on the
	// first zone named zone.
	drag := func(title, zone string) {
		t.Helper()
		r, ok := tt.Find(title)
		if !ok {
			t.Fatalf("no row %q", title)
		}
		tt.MoveTo(ui.Point{X: r.X + 10, Y: r.Y + r.H/2})
		tt.Press(ui.Point{X: r.X + 10, Y: r.Y + r.H/2}, 0)
		for _, x := range []float32{r.X + 40, 500, 700} {
			tt.MoveTo(ui.Point{X: x, Y: 450})
			tt.Frame()
		}
		z, ok := tt.Find(zone)
		if !ok {
			tt.Release(ui.Point{X: 700, Y: 450})
			t.Fatalf("dragging %s: no zone %q in %v", title, zone, tt.Texts())
		}
		tt.MoveTo(ui.Point{X: z.X + z.W/2, Y: z.Y + z.H/2})
		tt.Frame()
		tt.Release(ui.Point{X: z.X + z.W/2, Y: z.Y + z.H/2})
		tt.Frame()
		tt.Frame()
	}
	drag("Beta", L.DropSwap())
	if got := vw.cur.split.shownTabs(); !slices.Equal(got, []tab{beta, alpha}) || len(vw.groups) != 3 {
		t.Fatalf("Beta dropped on Alpha: shows %v in %d entries, want Beta, Alpha in 3", got, len(vw.groups))
	}
	if tt.HasText(L.DropLeft()) {
		t.Errorf("a pane of the group offers to go beside another")
	}
	drag("Gamma", L.DropLeft())
	if got := vw.cur.split.shownTabs(); !slices.Equal(got, []tab{gamma, beta, alpha}) {
		t.Fatalf("Gamma dropped left of Beta: shows %v", got)
	}
}

// TestPaneSwapAcrossAreaDoesNotFlicker reproduces a regression where moving a
// dragged pane from the panes container (over itself or the divider gap) onto a
// sibling pane's drop zone fired area.OnDragOver(false), which cleared
// draggedSig and unmounted the drop zone before zone.OnDragOver(true) could
// run — making the Swap prompt flash on every move and preventing drops.
func TestPaneSwapAcrossAreaDoesNotFlicker(t *testing.T) {
	pic := image.NewRGBA(image.Rect(0, 0, 320, 180))
	a := &App{viewers: map[string]*viewer{}, services: map[string]*serviceTab{}, busy: map[string]bool{}}
	a.connected = true
	a.prefs.SidebarHidden = true
	a.status = &localapi.Status{DeviceID: "482916735"}
	a.home = &homeTab{app: a}
	vw := &viewerWindow{app: a, main: true}
	a.main = vw
	vw.homeGroupLocked()

	alpha := &viewer{app: a, device: "213559601", title: "Alpha", preset: 1, fpsCap: "30 fps",
		start: videoStart{Codec: "vp9-sw", Width: 320, Height: 180}, bm: ui.NewBitmap(pic), pumping: true,
		phase: localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"}}
	beta := &viewer{app: a, device: "657365333", title: "Beta", preset: 1, fpsCap: "30 fps",
		start: videoStart{Codec: "vp9-sw", Width: 320, Height: 180}, bm: ui.NewBitmap(pic), pumping: true,
		phase: localapi.SessionInfo{ID: 2, DeviceID: "657365333", State: "connected"}}
	for _, v := range []*viewer{alpha, beta} {
		a.viewers[v.device] = v
		vw.tabs = append(vw.tabs, v)
		v.setTabWindow(vw)
	}
	// Put Home on the left and Alpha on the right so dragging Home's header
	// exercises an in-window pane-header drag starting directly inside area.
	vw.placeLocked(alpha, a.home, zoneRight)
	vw.placeLocked(beta, nil, zoneMiddle)
	vw.showGroup(vw.groupOf(a.home), a.home)

	tt := ui.NewTester(vw.view, 1600, 900)
	tt.Frame()
	tt.Frame()

	homeHead, ok := tt.Find(L.NavHome())
	if !ok {
		t.Fatalf("no Home pane header found in %v", tt.Texts())
	}
	alphaHead, ok := tt.Find("Alpha")
	if !ok {
		t.Fatalf("no Alpha pane header found in %v", tt.Texts())
	}

	// Start dragging Home's header: pointer starts inside Home (which hits area),
	// then crosses into Alpha's Swap zone and moves several pixels inside it.
	start := ui.Point{X: homeHead.X + 10, Y: homeHead.Y + homeHead.H/2}
	tt.MoveTo(start)
	tt.Press(start, 0)
	tt.MoveTo(ui.Point{X: start.X + 20, Y: start.Y + 40})
	tt.Frame()
	if !tt.HasText(L.DropSwap()) {
		tt.Release(ui.Point{X: start.X + 20, Y: start.Y + 40})
		t.Fatalf("Swap zone did not appear when dragging Home header; texts=%v", tt.Texts())
	}

	// Move across Alpha's Swap zone in multiple steps, back into Home (area),
	// and back into Alpha's Swap zone: Swap must stay visible on every move
	// (no flicker).
	for i := 0; i < 6; i++ {
		pt := ui.Point{X: alphaHead.X + 40 + float32(i*8), Y: 400 + float32(i*4)}
		tt.MoveTo(pt)
		tt.Frame()
		if !tt.HasText(L.DropSwap()) {
			tt.Release(pt)
			t.Fatalf("step %d at %v: Swap zone disappeared (flicker)", i, pt)
		}
	}
	// Back over Home (area) and back onto Alpha (zone).
	tt.MoveTo(ui.Point{X: homeHead.X + 60, Y: 400})
	tt.Frame()
	if !tt.HasText(L.DropSwap()) {
		tt.Release(ui.Point{X: homeHead.X + 60, Y: 400})
		t.Fatalf("Swap zone disappeared over self pane")
	}
	dropAt := ui.Point{X: alphaHead.X + 80, Y: 420}
	tt.MoveTo(dropAt)
	tt.Frame()
	if !tt.HasText(L.DropSwap()) {
		tt.Release(dropAt)
		t.Fatalf("Swap zone disappeared re-entering Alpha")
	}
	tt.Release(dropAt)
	tt.Frame()
	tt.Frame()
	if got := vw.cur.split.shownTabs(); !slices.Equal(got, []tab{alpha, a.home}) {
		t.Fatalf("Home header dropped on Alpha: shows %v, want [Alpha, Home]", got)
	}
	if vw.draggedSig.Peek() != "" {
		t.Fatalf("draggedSig = %q after drop, want empty", vw.draggedSig.Peek())
	}

	// Dropping Home back onto itself (area.OnDrop) must not swap and must clear dragged.
	homeNow, ok := tt.Find(L.NavHome())
	if !ok {
		t.Fatalf("no Home header after swap")
	}
	selfStart := ui.Point{X: homeNow.X + 10, Y: homeNow.Y + homeNow.H/2}
	tt.MoveTo(selfStart)
	tt.Press(selfStart, 0)
	tt.MoveTo(ui.Point{X: selfStart.X + 30, Y: 400})
	tt.Frame()
	if !tt.HasText(L.DropSwap()) {
		tt.Release(ui.Point{X: selfStart.X + 30, Y: 400})
		t.Fatalf("Swap zone did not appear on second drag")
	}
	tt.Release(ui.Point{X: selfStart.X + 30, Y: 400})
	tt.Frame()
	if got := vw.cur.split.shownTabs(); !slices.Equal(got, []tab{alpha, a.home}) {
		t.Fatalf("dropping on self changed order: shows %v", got)
	}
	if vw.draggedSig.Peek() != "" || tt.HasText(L.DropSwap()) {
		t.Fatalf("dragged state lingered after self-drop: dragged=%q", vw.draggedSig.Peek())
	}

	// Now start a native DragData drag on Alpha's header (non-Home): verify the
	// Swap zone mounts immediately and clears when the native drag finishes.
	alphaNow, ok := tt.Find("Alpha")
	if !ok {
		t.Fatalf("no Alpha header after swap")
	}
	p0 := ui.Point{X: alphaNow.X + 10, Y: alphaNow.Y + alphaNow.H/2}
	tt.MoveTo(p0)
	tt.Press(p0, 0)
	tt.MoveTo(ui.Point{X: p0.X + 20, Y: p0.Y + 20})
	tt.Frame()
	if tt.DataDrag() == nil {
		t.Fatalf("expected native DataDrag on Alpha header")
	}
	if !tt.HasText(L.DropSwap()) {
		t.Fatalf("Swap zone missing during native DataDrag of Alpha header")
	}
	tt.FinishDataDrag(transfer.Result{Canceled: true, Escaped: true})
	tt.Frame()
	if vw.draggedSig.Peek() != "" || tt.HasText(L.DropSwap()) {
		t.Fatalf("Swap zone stayed up after Escape: dragged=%q", vw.draggedSig.Peek())
	}
}
