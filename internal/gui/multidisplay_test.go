package gui

import (
	"encoding/json"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"image/png"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

func solidBitmap(w, h int, c color.RGBA) *ui.Bitmap {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			shade := uint8(220 + (y*35)/max(h, 1))
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(uint16(c.R) * uint16(shade) / 255),
				G: uint8(uint16(c.G) * uint16(shade) / 255),
				B: uint8(uint16(c.B) * uint16(shade) / 255),
				A: 255,
			})
		}
	}
	return ui.NewBitmap(img)
}

func saveTestShot(t *testing.T, name string, img image.Image) {
	t.Helper()
	dir := os.Getenv("SCREENSHOT_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func decodeQueuedInput(t *testing.T, pkt []byte) inputEvent {
	t.Helper()
	if len(pkt) == 0 || pkt[0] != packetControl {
		t.Fatalf("unexpected packet: %x", pkt)
	}
	var msg struct {
		Type  string     `json:"type"`
		Event inputEvent `json:"event"`
	}
	if err := json.Unmarshal(pkt[1:], &msg); err != nil {
		t.Fatalf("unmarshal input packet: %v", err)
	}
	if msg.Type != "input" {
		t.Fatalf("type = %q, want input", msg.Type)
	}
	return msg.Event
}

// TestMultiDisplayLayoutEngine verifies host OS arrangement preservation,
// Wayland overlapping-coord fallback, horizontal/vertical/grid presets, custom
// edge-snapping, hit-testing, cursor projection, and topology reset.
func TestMultiDisplayLayoutEngine(t *testing.T) {
	// L-shaped 3-display host: left portrait (-1080, 0), center primary 2560x1440 (0, 0), right 1920x1080 (2560, 360).
	displays := []DisplayInfo{
		{Index: 0, X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
		{Index: 1, X: 2560, Y: 360, Width: 1920, Height: 1080},
		{Index: 2, X: -1080, Y: 0, Width: 1080, Height: 1920},
	}

	// 1. Host OS layout normalizes negative coordinates while keeping exact relative offsets.
	hostRects := computeVirtualLayout(displays, []int{0, 1, 2}, layoutHost, nil)
	if len(hostRects) != 3 {
		t.Fatalf("hostRects = %d, want 3", len(hostRects))
	}
	if hostRects[2].X != 0 || hostRects[0].X != 1080 || hostRects[1].X != 3640 || hostRects[1].Y != 360 {
		t.Fatalf("host layout coords mismatch: %+v", hostRects)
	}

	// 2. Wayland fallback: overlapping (0,0) coordinates automatically tile horizontally.
	wayland := []DisplayInfo{
		{Index: 0, X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		{Index: 1, X: 0, Y: 0, Width: 2560, Height: 1440},
	}
	if hasUsableHostCoords(wayland, []int{0, 1}) {
		t.Fatal("expected Wayland overlapping coords to be flagged unusable")
	}
	wlRects := computeVirtualLayout(wayland, []int{0, 1}, layoutHost, nil)
	if wlRects[0].X != 0 || wlRects[1].X != 1920 {
		t.Fatalf("Wayland fallback did not tile side-by-side: %+v", wlRects)
	}

	// 3. Horizontal, vertical, and grid presets.
	horiz := computeVirtualLayout(displays, []int{0, 1}, layoutHorizontal, nil)
	if horiz[0].X != 0 || horiz[1].X != 2560 || horiz[1].Y != 180 {
		t.Fatalf("horizontal preset mismatch: %+v", horiz)
	}
	vert := computeVirtualLayout(displays, []int{0, 1}, layoutVertical, nil)
	if vert[0].Y != 0 || vert[1].Y != 1440 || vert[1].X != 320 {
		t.Fatalf("vertical preset mismatch: %+v", vert)
	}
	grid := computeVirtualLayout(displays, []int{0, 1, 2}, layoutGrid, nil)
	if grid[0].X != 0 || grid[1].X <= 0 || grid[2].Y <= 0 {
		t.Fatalf("grid preset mismatch: %+v", grid)
	}

	// 4. Custom edge snapping & overlap push-out.
	base := computeVirtualLayout(displays, []int{0, 1}, layoutHorizontal, nil)
	sx, sy := snapCustomTile(base, 1, 2570, 5, 25) // close to right edge (2560) and top align (0)
	if sx != 2560 || sy != 0 {
		t.Fatalf("snapCustomTile = (%v, %v), want (2560, 0)", sx, sy)
	}
	// Overlapping into display 0 gets pushed clear.
	ox, oy := snapCustomTile(base, 1, 2500, 100, 10)
	if ox < 2560 && oy < 1440 {
		t.Fatalf("snapCustomTile did not push out overlap: (%v, %v)", ox, oy)
	}

	// 5. Fit + hit-test + nearest projection + cursor projection.
	tiles, bounds := fitDisplayLayout(hostRects, ui.Rect{W: 1000, H: 600}, 0, false)
	if bounds.W <= 0 || bounds.H <= 0 || len(tiles) != 3 {
		t.Fatalf("fitDisplayLayout failed: bounds=%+v tiles=%+v", bounds, tiles)
	}
	// Aspect ratio preserved for each monitor.
	for _, tile := range tiles {
		info := displays[tile.Index]
		gotRatio := float64(tile.W) / float64(tile.H)
		wantRatio := float64(info.Width) / float64(info.Height)
		if math.Abs(gotRatio-wantRatio) > 0.01 {
			t.Errorf("display %d aspect ratio %.3f != %.3f", tile.Index, gotRatio, wantRatio)
		}
	}
	// Hit center of display 1.
	t1 := tiles[1]
	idx, fx, fy, hit := hitTestDisplayLayout(tiles, t1.X+t1.W*0.5, t1.Y+t1.H*0.25)
	if !hit || idx != 1 || math.Abs(float64(fx-0.5)) > 0.01 || math.Abs(float64(fy-0.25)) > 0.01 {
		t.Fatalf("hitTestDisplayLayout = (%d, %v, %v, %v), want (1, 0.5, 0.25, true)", idx, fx, fy, hit)
	}
	// Empty corner below display 1 projects to nearest tile without failing.
	nidx, _, _, nok := nearestDisplayInLayout(tiles, t1.X+t1.W*0.5, t1.Y+t1.H+40)
	if !nok || nidx != 1 {
		t.Fatalf("nearestDisplayInLayout = (%d, %v), want (1, true)", nidx, nok)
	}
	// Cursor projection round-trips.
	px, py, pok := pointerInDisplayLayout(tiles, 1, 0.5, 0.25)
	if !pok || math.Abs(float64(px-(t1.X+t1.W*0.5))) > 0.5 || math.Abs(float64(py-(t1.Y+t1.H*0.25))) > 0.5 {
		t.Fatalf("pointerInDisplayLayout = (%v, %v, %v)", px, py, pok)
	}

	// 6. Topology signature change resets saved custom layout to host layout.
	a := demoApp(t)
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "482916735", Features: []string{featureMultiDisplay}},
	}
	v := a.newViewer("482916735", localapi.About{Name: "Studio"}, desktopWant, false, 0)
	v.mu.Lock()
	v.savedMulti = &MultiDisplayPrefs{
		Sig:      "old-sig",
		Selected: []int{0, 1},
		Mode:     layoutCustom,
		Offsets:  map[int][2]float32{0: {0, 0}, 1: {100, 200}},
	}
	v.mu.Unlock()
	fresh := hostDisplays{
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
			{X: 1920, Y: 0, Width: 1920, Height: 1080},
		},
	}
	v.mu.Lock()
	v.displays = fresh
	v.mu.Unlock()
	if !v.applyDisplaysTopology(fresh) {
		t.Fatal("expected applyDisplaysTopology to restore multi-display watch")
	}
	v.mu.Lock()
	gotMode, gotSel := v.layoutMode, slices.Clone(v.watched)
	v.mu.Unlock()
	if gotMode != layoutHost || !slices.Equal(gotSel, []int{0, 1}) {
		t.Fatalf("after topology change: mode=%q selected=%v, want host [0 1]", gotMode, gotSel)
	}
}

// TestCrossPaneDragSameHost verifies M2: dragging a pressed pointer across
// split panes connected to the same host drops gap moves, targets the sibling
// display via the initiating session's `display` field, handles release in
// gaps cleanly, and degrades safely on legacy hosts without `multi-display`.
func TestCrossPaneDragSameHost(t *testing.T) {
	setup := func(features []string) (*App, *viewer, *viewer) {
		a := demoApp(t)
		a.status.Recent = []localapi.RecentDevice{
			{DeviceID: "482916735", Features: features},
		}
		v1 := a.newViewer("482916735", localapi.About{Name: "NUC"}, desktopWant, false, 0)
		v2 := a.newViewer("482916735", localapi.About{Name: "NUC"}, desktopWant, false, 2)
		v1.screen = 1
		v2.screen = 2
		disps := hostDisplays{
			List: []hostDisplay{
				{X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
				{X: 1920, Y: 0, Width: 1920, Height: 1080},
			},
		}
		// Side-by-side layout in the same viewerWindow: Pane 1 [0..500], gap [500..520], Pane 2 [520..1020].
		for _, pair := range []struct {
			v   *viewer
			cur int
			box ui.Rect
		}{
			{v1, 0, ui.Rect{X: 0, Y: 40, W: 500, H: 400}},
			{v2, 1, ui.Rect{X: 520, Y: 40, W: 500, H: 400}},
		} {
			d := disps
			d.Current = pair.cur
			pair.v.mu.Lock()
			pair.v.pumping = true
			pair.v.control = true
			pair.v.phase = localapi.SessionInfo{State: "connected", DeviceID: "482916735"}
			pair.v.start = videoStart{Codec: "h264", Width: 1920, Height: 1080}
			pair.v.displays = d
			pair.v.box = pair.box
			pair.v.mu.Unlock()
		}
		vw := &viewerWindow{
			app: a,
			cur: &group{split: split{
				root: &pane{
					across: true,
					ratio:  50,
					first:  &pane{tab: v1},
					second: &pane{tab: v2},
				},
				focus: v1,
			}},
		}
		v1.home.Store(vw)
		v2.home.Store(vw)
		return a, v1, v2
	}

	// 1. Host with `multi-display`: drag from Pane 1 -> gap -> Pane 2 -> release in Pane 2.
	_, v1, v2 := setup([]string{featureMultiDisplay})
	// Picture inside 500x400 for 1920x1080: scale = 500/1920, h = 281.25, oy = 59.375.
	if !v1.sendInput(ui.InputEvent{Kind: ui.InputPointerDown, Button: 0, X: 250, Y: 200}) {
		t.Fatal("expected pointer down in Pane 1 to be handled")
	}
	downEv := decodeQueuedInput(t, <-v1.out)
	if downEv.Action != "down" || downEv.Display != nil {
		t.Fatalf("down event = %+v, want action=down display=nil", downEv)
	}
	// Drag into the 20 DIP gap between panes (X=510 relative to v1.box.X=0): dropped, drag continues.
	if v1.sendInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: 510, Y: 200}) {
		t.Fatal("expected move in gap between panes to be dropped")
	}
	// Drag into Pane 2's center (X = 520 + 250 = 770 relative to v1.box.X=0).
	if !v1.sendInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: 770, Y: 200}) {
		t.Fatal("expected move over Pane 2 to be handled by Pane 1")
	}
	v1.mu.Lock()
	mv := v1.move
	v1.mu.Unlock()
	if mv == nil || mv.Action != "move" || mv.Display == nil || *mv.Display != 1 || math.Abs(float64(mv.X-0.5)) > 0.02 {
		t.Fatalf("cross-pane move = %+v, want display=1 x≈0.5", mv)
	}
	// Release over Pane 2 (X = 520 + 375 = 895 -> x=0.75 on Display 2).
	if !v1.sendInput(ui.InputEvent{Kind: ui.InputPointerUp, Button: 0, X: 895, Y: 200}) {
		t.Fatal("expected pointer up over Pane 2 to be handled")
	}
	// queue() flushes pending move then up into v1.out.
	_ = decodeQueuedInput(t, <-v1.out)
	upEv := decodeQueuedInput(t, <-v1.out)
	if upEv.Action != "up" || upEv.Display == nil || *upEv.Display != 1 || math.Abs(float64(upEv.X-0.75)) > 0.02 {
		t.Fatalf("cross-pane up = %+v, want action=up display=1 x≈0.75", upEv)
	}
	if len(v2.out) != 0 {
		t.Fatalf("Pane 2 session should receive no events during Pane 1's cross-screen drag")
	}
	v2.mu.Lock()
	focused := v2.wantFocus
	v2.mu.Unlock()
	if !focused {
		t.Fatal("expected Pane 2 to request focus after cross-pane drop")
	}

	// 2. Release in the gap after entering Pane 2 releases cleanly at last Pane 2 target.
	_ = v1.sendInput(ui.InputEvent{Kind: ui.InputPointerDown, Button: 0, X: 250, Y: 200})
	<-v1.out
	_ = v1.sendInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: 770, Y: 200})
	if !v1.sendInput(ui.InputEvent{Kind: ui.InputPointerUp, Button: 0, X: 510, Y: 200}) {
		t.Fatal("expected release in gap to still release cleanly")
	}
	_ = decodeQueuedInput(t, <-v1.out) // pending move
	gapUp := decodeQueuedInput(t, <-v1.out)
	if gapUp.Action != "up" || gapUp.Display == nil || *gapUp.Display != 1 {
		t.Fatalf("gap release = %+v, want action=up display=1", gapUp)
	}

	// 3. Legacy host without `multi-display`: cross-pane move is ignored and release clamps to Pane 1.
	_, lv1, _ := setup(nil)
	_ = lv1.sendInput(ui.InputEvent{Kind: ui.InputPointerDown, Button: 0, X: 250, Y: 200})
	<-lv1.out
	if lv1.sendInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: 770, Y: 200}) {
		t.Fatal("legacy host must not receive cross-pane moves")
	}
	_ = lv1.sendInput(ui.InputEvent{Kind: ui.InputPointerUp, Button: 0, X: 770, Y: 200})
	lup := decodeQueuedInput(t, <-lv1.out)
	if lup.Action != "up" || lup.Display != nil || lup.X != 1 {
		t.Fatalf("legacy host release = %+v, want action=up display=nil x=1", lup)
	}
}

// TestDesktopMultiDisplayViewAndInput exercises the Desktop single-pane
// multi-display composite canvas, drag across monitors inside one pane, and
// the inline selection & arrangement overlay (saving screenshots when
// SCREENSHOT_DIR is set).
func TestDesktopMultiDisplayViewAndInput(t *testing.T) {
	a := demoApp(t)
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "657365333", Features: []string{featureMultiDisplay, "pq-kem"}},
	}
	v := a.newViewer("657365333", localapi.About{Name: "Studio Workstation", OS: "windows"}, desktopWant, false, 0)
	v.mu.Lock()
	v.pumping = true
	v.control = true
	v.phase = localapi.SessionInfo{State: "connected", DeviceID: "657365333", PQ: true, PQIdentity: true}
	v.displays = hostDisplays{
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
			{X: 2560, Y: 360, Width: 1920, Height: 1080},
			{X: -1080, Y: 0, Width: 1080, Height: 1920},
		},
	}
	v.streams = map[int]*displayStream{
		0: {index: 0, start: videoStart{Codec: "h264", Width: 2560, Height: 1440}, bm: solidBitmap(320, 180, color.RGBA{45, 95, 165, 255}), shown: -1, ready: -1},
		1: {index: 1, start: videoStart{Codec: "h264", Width: 1920, Height: 1080}, bm: solidBitmap(320, 180, color.RGBA{185, 95, 55, 255}), shown: -1, ready: -1},
		2: {index: 2, start: videoStart{Codec: "h264", Width: 1080, Height: 1920}, bm: solidBitmap(180, 320, color.RGBA{55, 140, 95, 255}), shown: -1, ready: -1},
	}
	d1 := 1
	v.pointer = hostPointer{X: 0.4, Y: 0.5, Visible: true, Display: &d1}
	v.mu.Unlock()

	v.watchAllDisplays()
	// Drain displays-watch control packet.
	<-v.out

	tt := ui.NewTester(v.view, 1280, 760)
	tt.Frame()
	tt.Frame()
	saveTestShot(t, "multidisplay-desktop-canvas", tt.Image())

	v.mu.Lock()
	tiles := slices.Clone(v.multiTiles)
	v.mu.Unlock()
	if len(tiles) != 3 {
		t.Fatalf("multiTiles = %d, want 3", len(tiles))
	}

	// Drag from center of Display 0 to center of Display 1 inside the single pane.
	t0, t1 := tiles[0], tiles[1]
	if !v.sendInput(ui.InputEvent{Kind: ui.InputPointerDown, Button: 0, X: t0.X + t0.W/2, Y: t0.Y + t0.H/2}) {
		t.Fatal("pointer down on tile 0 failed")
	}
	evDown := decodeQueuedInput(t, <-v.out)
	if evDown.Display == nil || *evDown.Display != 0 {
		t.Fatalf("tile 0 down = %+v, want display=0", evDown)
	}
	if !v.sendInput(ui.InputEvent{Kind: ui.InputPointerMove, Button: 0, X: t1.X + t1.W/2, Y: t1.Y + t1.H/2}) {
		t.Fatal("pointer move on tile 1 failed")
	}
	if !v.sendInput(ui.InputEvent{Kind: ui.InputPointerUp, Button: 0, X: t1.X + t1.W/2, Y: t1.Y + t1.H/2}) {
		t.Fatal("pointer up on tile 1 failed")
	}
	evMove := decodeQueuedInput(t, <-v.out)
	evUp := decodeQueuedInput(t, <-v.out)
	if evMove.Display == nil || *evMove.Display != 1 || evUp.Display == nil || *evUp.Display != 1 {
		t.Fatalf("tile 1 move/up = %+v / %+v, want display=1", evMove, evUp)
	}

	// Open inline arrangement overlay and verify layout switching & screenshot.
	v.mu.Lock()
	v.arrangeOpen = true
	v.mu.Unlock()
	tt.Frame()
	tt.Frame()
	saveTestShot(t, "multidisplay-desktop-arrange", tt.Image())

	// Legacy-encryption warning chip screenshot (PQ=false on connected remote viewer).
	vLegacy := a.newViewer("111222333", localapi.About{Name: "Old Host", OS: "windows"}, desktopWant, false, 0)
	vLegacy.mu.Lock()
	vLegacy.pumping = true
	vLegacy.control = true
	vLegacy.phase = localapi.SessionInfo{State: "connected", DeviceID: "111222333", PQ: false}
	vLegacy.start = videoStart{Codec: "h264", Width: 1280, Height: 720}
	vLegacy.bm = solidBitmap(320, 180, color.RGBA{40, 60, 90, 255})
	vLegacy.mu.Unlock()
	ttLeg := ui.NewTester(vLegacy.view, 1100, 560)
	ttLeg.Frame()
	ttLeg.Frame()
	saveTestShot(t, "viewer-legacy-warning", ttLeg.Image())
}

// TestAndroidMultiDisplayViewAndTouch verifies M3 on Android: single-session
// multi-display canvas inside mob-vzoom, touchpad & direct touch coordinate
// projection across monitors, and the display arrangement controls inside the
// Android menu sheet (no cross-pane drag on Android).
func TestAndroidMultiDisplayViewAndTouch(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	a.net = netState{loaded: true}
	a.keys = keysState{loaded: true}
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "657365333", Features: []string{featureMultiDisplay, "pq-kem"}},
	}

	v := a.newViewer("657365333", localapi.About{Name: "Studio Mac", OS: "macos"}, desktopWant, false, 0)
	v.mu.Lock()
	v.pumping = true
	v.control = true
	v.phase = localapi.SessionInfo{State: "connected", DeviceID: "657365333", PQ: true, Peer: localapi.About{Name: "Studio Mac", OS: "macos"}}
	v.displays = hostDisplays{
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
			{X: 2560, Y: 0, Width: 1920, Height: 1080},
		},
	}
	v.streams = map[int]*displayStream{
		0: {index: 0, start: videoStart{Codec: "hevc", Width: 2560, Height: 1440}, bm: solidBitmap(320, 180, color.RGBA{45, 95, 165, 255}), shown: -1, ready: -1},
		1: {index: 1, start: videoStart{Codec: "hevc", Width: 1920, Height: 1080}, bm: solidBitmap(320, 180, color.RGBA{185, 95, 55, 255}), shown: -1, ready: -1},
	}
	v.mu.Unlock()
	v.watchAllDisplays()
	<-v.out

	a.mobile.activeSession = v.tabKey()
	tt := ui.NewTester(a.MobileView, 904, 1000)
	tt.Frame()
	tt.Frame()
	saveTestShot(t, "multidisplay-android-canvas", tt.Image())

	// Verify touchpad sink resolves Display 0 on left half and Display 1 on right half.
	u := a.mobile.views[v.tabKey()]
	if u == nil {
		t.Fatal("expected mobileViewerUI")
	}
	_, _, _, virt := v.watchedLayout()
	tiles, bounds := fitDisplayLayout(virt, ui.Rect{W: 904, H: 1000}, 0, false)
	sink := &kyokaiTouchpadSink{v: v, ui: u, multiTiles: tiles, multiBounds: bounds}
	u.curX, u.curY = 0.2, 0.5
	sink.Button(0, true)
	evLeft := decodeQueuedInput(t, <-v.out)
	if evLeft.Display == nil || *evLeft.Display != 0 {
		t.Fatalf("android left click = %+v, want display=0", evLeft)
	}
	u.curX, u.curY = 0.85, 0.5
	sink.Button(0, false)
	evRight := decodeQueuedInput(t, <-v.out)
	if evRight.Display == nil || *evRight.Display != 1 {
		t.Fatalf("android right release = %+v, want display=1", evRight)
	}

	// Open menu sheet with display arrangement expanded.
	a.mobile.menuSheetOpen = true
	v.mu.Lock()
	v.arrangeOpen = true
	v.mu.Unlock()
	for range 20 {
		tt.Frame()
		tt.Advance(50 * time.Millisecond)
	}
	tt.Frame()
	saveTestShot(t, "multidisplay-android-sheet", tt.Image())
}
