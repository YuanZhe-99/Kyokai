package gui

import (
	"encoding/json"
	"fmt"
	"image"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// Multi-display canvas layout modes (MultiDisplayPrefs.Mode).
const (
	layoutHost       = "host"
	layoutHorizontal = "horizontal"
	layoutVertical   = "vertical"
	layoutGrid       = "grid"
	layoutCustom     = "custom"
)

// maxWatchDisplays matches core/kyokai-core's MAX_WATCH_DISPLAYS limit.
const maxWatchDisplays = 6

// DisplayInfo describes one host display's index, virtual desktop coordinates,
// resolution, and primary flag.
type DisplayInfo struct {
	Index   int
	X       int
	Y       int
	Width   int
	Height  int
	Primary bool
}

// DisplayRect is one display tile's position and size in virtual or canvas space.
type DisplayRect struct {
	Index int
	X     float32
	Y     float32
	W     float32
	H     float32
}

// dragDest records the target display and normalized coordinates when a
// Desktop pointer drag crosses into another pane or window of the same host.
type dragDest struct {
	display int
	x, y    float32
	target  *viewer
}

// displayStream holds per-display decode buffers and bitmap state inside a
// multi-display viewer session (one goroutine and three-slot buffer per
// watched display, avoiding per-frame allocations).
type displayStream struct {
	index int
	gate  videoGate
	ch    chan []byte
	fit   atomic.Int32
	// Video goroutine's own scratch buffers for half/quarter box-filtering.
	whole *image.RGBA
	sums  []uint32

	mu        sync.Mutex
	start     videoStart
	bm        *ui.Bitmap
	imgs      [3]*image.RGBA
	nv12s     [3][]byte
	nv12Sizes [3][2]int
	slotNV12  [3]bool
	nv12Mode  bool
	shown     int
	ready     int
	readyAt   time.Time
	decoder   codecImpl
}

// displayInfos converts a host's display list into DisplayInfo slices with
// safe non-zero fallback dimensions.
func displayInfos(d hostDisplays) []DisplayInfo {
	out := make([]DisplayInfo, len(d.List))
	for i, item := range d.List {
		w, h := item.Width, item.Height
		if w <= 0 || h <= 0 {
			w, h = 1920, 1080
		}
		out[i] = DisplayInfo{
			Index:   i,
			X:       item.X,
			Y:       item.Y,
			Width:   w,
			Height:  h,
			Primary: item.Primary,
		}
	}
	return out
}

// displayTopologySig builds a deterministic signature of a host's monitor
// geometry so saved custom arrangements reset cleanly when displays change.
func displayTopologySig(list []DisplayInfo) string {
	var b strings.Builder
	for i, d := range list {
		if i > 0 {
			b.WriteByte(';')
		}
		fmt.Fprintf(&b, "%d,%d,%d,%d", d.X, d.Y, d.Width, d.Height)
	}
	return b.String()
}

// hasUsableHostCoords reports whether the selected displays carry distinct,
// non-overlapping virtual desktop coordinates (false on Wayland sessions that
// report all monitors at (0, 0)).
func hasUsableHostCoords(displays []DisplayInfo, selected []int) bool {
	if len(selected) < 2 {
		return true
	}
	for i := 0; i < len(selected); i++ {
		a := displays[selected[i]]
		for j := i + 1; j < len(selected); j++ {
			b := displays[selected[j]]
			ix := min(a.X+a.Width, b.X+b.Width) - max(a.X, b.X)
			iy := min(a.Y+a.Height, b.Y+b.Height) - max(a.Y, b.Y)
			if ix > 0 && iy > 0 {
				overlap := float64(ix) * float64(iy)
				minArea := float64(min(a.Width*a.Height, b.Width*b.Height))
				if minArea > 0 && overlap/minArea > 0.25 {
					return false
				}
			}
		}
	}
	return true
}

// sanitizeSelection filters requested display indices to valid unique entries
// within [0, len(displays)), capped at maxWatchDisplays.
func sanitizeSelection(displays []DisplayInfo, selected []int) []int {
	out := make([]int, 0, min(len(selected), maxWatchDisplays))
	for _, idx := range selected {
		if idx >= 0 && idx < len(displays) && !slices.Contains(out, idx) {
			out = append(out, idx)
			if len(out) >= maxWatchDisplays {
				break
			}
		}
	}
	return out
}

// computeVirtualLayout places the selected host displays in virtual pixel
// coordinates according to mode ("host", "horizontal", "vertical", "grid", or
// "custom") and normalizes the union origin to (0, 0).
func computeVirtualLayout(displays []DisplayInfo, selected []int, mode string, custom map[int][2]float32) []DisplayRect {
	sel := sanitizeSelection(displays, selected)
	if len(sel) == 0 {
		return nil
	}
	if mode == "" {
		mode = layoutHost
	}
	effMode := mode
	if effMode == layoutHost && !hasUsableHostCoords(displays, sel) {
		effMode = layoutHorizontal
	}

	rects := make([]DisplayRect, len(sel))
	switch effMode {
	case layoutHost:
		for i, idx := range sel {
			d := displays[idx]
			rects[i] = DisplayRect{Index: idx, X: float32(d.X), Y: float32(d.Y), W: float32(d.Width), H: float32(d.Height)}
		}
	case layoutHorizontal:
		var maxH float32
		for _, idx := range sel {
			if h := float32(displays[idx].Height); h > maxH {
				maxH = h
			}
		}
		var x float32
		for i, idx := range sel {
			d := displays[idx]
			w, h := float32(d.Width), float32(d.Height)
			rects[i] = DisplayRect{Index: idx, X: x, Y: (maxH - h) / 2, W: w, H: h}
			x += w
		}
	case layoutVertical:
		var maxW float32
		for _, idx := range sel {
			if w := float32(displays[idx].Width); w > maxW {
				maxW = w
			}
		}
		var y float32
		for i, idx := range sel {
			d := displays[idx]
			w, h := float32(d.Width), float32(d.Height)
			rects[i] = DisplayRect{Index: idx, X: (maxW - w) / 2, Y: y, W: w, H: h}
			y += h
		}
	case layoutGrid:
		cols := 2
		if len(sel) >= 5 {
			cols = int(math.Ceil(math.Sqrt(float64(len(sel)))))
		}
		rows := (len(sel) + cols - 1) / cols
		colW := make([]float32, cols)
		rowH := make([]float32, rows)
		for i, idx := range sel {
			r, c := i/cols, i%cols
			if w := float32(displays[idx].Width); w > colW[c] {
				colW[c] = w
			}
			if h := float32(displays[idx].Height); h > rowH[r] {
				rowH[r] = h
			}
		}
		colX := make([]float32, cols)
		for c := 1; c < cols; c++ {
			colX[c] = colX[c-1] + colW[c-1]
		}
		rowY := make([]float32, rows)
		for r := 1; r < rows; r++ {
			rowY[r] = rowY[r-1] + rowH[r-1]
		}
		for i, idx := range sel {
			r, c := i/cols, i%cols
			d := displays[idx]
			w, h := float32(d.Width), float32(d.Height)
			rects[i] = DisplayRect{
				Index: idx,
				X:     colX[c] + (colW[c]-w)/2,
				Y:     rowY[r] + (rowH[r]-h)/2,
				W:     w,
				H:     h,
			}
		}
	case layoutCustom:
		// Start from host (or horizontal fallback) for any index without a saved custom offset.
		base := computeVirtualLayout(displays, sel, layoutHost, nil)
		for i, b := range base {
			if pos, ok := custom[b.Index]; ok {
				rects[i] = DisplayRect{Index: b.Index, X: pos[0], Y: pos[1], W: b.W, H: b.H}
			} else {
				rects[i] = b
			}
		}
	default:
		return computeVirtualLayout(displays, sel, layoutHost, nil)
	}

	return normalizeDisplayRects(rects)
}

// normalizeDisplayRects shifts rects so their union top-left sits at (0, 0).
func normalizeDisplayRects(rects []DisplayRect) []DisplayRect {
	if len(rects) == 0 {
		return rects
	}
	minX, minY := rects[0].X, rects[0].Y
	for _, r := range rects[1:] {
		if r.X < minX {
			minX = r.X
		}
		if r.Y < minY {
			minY = r.Y
		}
	}
	for i := range rects {
		rects[i].X -= minX
		rects[i].Y -= minY
	}
	return rects
}

// unionDisplayRects returns the bounding width and height of normalized rects.
func unionDisplayRects(rects []DisplayRect) (w, h float32) {
	if len(rects) == 0 {
		return 0, 0
	}
	minX, minY := rects[0].X, rects[0].Y
	maxX, maxY := rects[0].X+rects[0].W, rects[0].Y+rects[0].H
	for _, r := range rects[1:] {
		if r.X < minX {
			minX = r.X
		}
		if r.Y < minY {
			minY = r.Y
		}
		if r.X+r.W > maxX {
			maxX = r.X + r.W
		}
		if r.Y+r.H > maxY {
			maxY = r.Y + r.H
		}
	}
	return max(maxX-minX, 0), max(maxY-minY, 0)
}

// fitDisplayLayout scales virtual monitor rectangles uniformly to fit inside
// stage while preserving relative monitor sizes and aspect ratios.
// Inputs: virtual rects (normalized at 0,0), stage box, optional inner padding
// margin in DIPs, and alignTop (Android PictureTop).
// Returns: scaled tiles in stage-local coordinates and their union bounds.
func fitDisplayLayout(virtual []DisplayRect, stage ui.Rect, pad float32, alignTop bool) (tiles []DisplayRect, bounds ui.Rect) {
	vw, vh := unionDisplayRects(virtual)
	availW := stage.W - 2*pad
	availH := stage.H - 2*pad
	if vw <= 0 || vh <= 0 || availW <= 0 || availH <= 0 {
		return nil, ui.Rect{}
	}
	scale := min(availW/vw, availH/vh)
	bw, bh := vw*scale, vh*scale
	ox := (stage.W - bw) / 2
	oy := (stage.H - bh) / 2
	if alignTop {
		oy = pad
	}
	tiles = make([]DisplayRect, len(virtual))
	for i, r := range virtual {
		tiles[i] = DisplayRect{
			Index: r.Index,
			X:     ox + r.X*scale,
			Y:     oy + r.Y*scale,
			W:     r.W * scale,
			H:     r.H * scale,
		}
	}
	return tiles, ui.Rect{X: ox, Y: oy, W: bw, H: bh}
}

// hitTestDisplayLayout maps a canvas-local point (x, y) to the display tile
// containing it and its normalized coordinates within that display (0..1).
func hitTestDisplayLayout(tiles []DisplayRect, x, y float32) (displayIdx int, fx, fy float32, ok bool) {
	for _, t := range tiles {
		if t.W <= 0 || t.H <= 0 {
			continue
		}
		if x >= t.X && x <= t.X+t.W && y >= t.Y && y <= t.Y+t.H {
			return t.Index, min(max((x-t.X)/t.W, 0), 1), min(max((y-t.Y)/t.H, 0), 1), true
		}
	}
	return 0, 0, 0, false
}

// nearestDisplayInLayout projects a point (x, y) outside all tiles (e.g. an
// empty corner of an L-shaped monitor layout) onto the closest tile edge.
func nearestDisplayInLayout(tiles []DisplayRect, x, y float32) (displayIdx int, fx, fy float32, ok bool) {
	bestDist := float32(math.MaxFloat32)
	for _, t := range tiles {
		if t.W <= 0 || t.H <= 0 {
			continue
		}
		cx := min(max(x, t.X), t.X+t.W)
		cy := min(max(y, t.Y), t.Y+t.H)
		dx, dy := x-cx, y-cy
		d2 := dx*dx + dy*dy
		if d2 < bestDist {
			bestDist = d2
			displayIdx = t.Index
			fx = min(max((cx-t.X)/t.W, 0), 1)
			fy = min(max((cy-t.Y)/t.H, 0), 1)
			ok = true
		}
	}
	return displayIdx, fx, fy, ok
}

// pointerInDisplayLayout maps a host cursor on displayIdx (0..1, 0..1) into
// canvas-local coordinates.
func pointerInDisplayLayout(tiles []DisplayRect, displayIdx int, fx, fy float32) (x, y float32, ok bool) {
	for _, t := range tiles {
		if t.Index == displayIdx && t.W > 0 && t.H > 0 {
			return t.X + min(max(fx, 0), 1)*t.W, t.Y + min(max(fy, 0), 1)*t.H, true
		}
	}
	return 0, 0, false
}

// snapCustomTile snaps a dragged display tile's edges and alignments to nearby
// neighbor tiles within snapDist (in virtual pixel units) and pushes it clear
// of overlaps.
func snapCustomTile(tiles []DisplayRect, movedIdx int, nx, ny float32, snapDist float32) (float32, float32) {
	var moved DisplayRect
	found := false
	for _, t := range tiles {
		if t.Index == movedIdx {
			moved = t
			found = true
			break
		}
	}
	if !found {
		return nx, ny
	}
	bestDX, bestDY := snapDist+1, snapDist+1
	sx, sy := nx, ny
	for _, o := range tiles {
		if o.Index == movedIdx {
			continue
		}
		// Horizontal edge snapping: left↔right, right↔left, left↔left, right↔right.
		for _, candX := range []float32{o.X + o.W, o.X - moved.W, o.X, o.X + o.W - moved.W} {
			if d := abs32(nx - candX); d < bestDX {
				bestDX = d
				sx = candX
			}
		}
		// Vertical edge snapping: top↔bottom, bottom↔top, top↔top, bottom↔bottom.
		for _, candY := range []float32{o.Y + o.H, o.Y - moved.H, o.Y, o.Y + o.H - moved.H} {
			if d := abs32(ny - candY); d < bestDY {
				bestDY = d
				sy = candY
			}
		}
	}
	// Resolve any remaining overlap with a minimal axis push-out.
	for _, o := range tiles {
		if o.Index == movedIdx {
			continue
		}
		overlapX := min(sx+moved.W, o.X+o.W) - max(sx, o.X)
		overlapY := min(sy+moved.H, o.Y+o.H) - max(sy, o.Y)
		if overlapX > 0 && overlapY > 0 {
			if overlapX < overlapY {
				if sx+moved.W/2 < o.X+o.W/2 {
					sx = o.X - moved.W
				} else {
					sx = o.X + o.W
				}
			} else {
				if sy+moved.H/2 < o.Y+o.H/2 {
					sy = o.Y - moved.H
				} else {
					sy = o.Y + o.H
				}
			}
		}
	}
	return sx, sy
}

// ---- M2: Desktop cross-pane & cross-window drag -----------------------------

// hitTestWindowPoint checks whether window-local point (wx, wy) lands inside
// v's rendered remote picture (single-display or multi-display canvas).
// Returns: host display index, normalized (fx, fy) in 0..1, and whether it hit.
func (v *viewer) hitTestWindowPoint(wx, wy float32) (dispIdx int, fx, fy float32, ok bool) {
	v.mu.Lock()
	box := v.box
	start := v.start
	displays := v.displays
	watched := v.watched
	tiles := v.multiTiles
	screen := v.screen
	v.mu.Unlock()
	lx, ly := wx-box.X, wy-box.Y
	if len(watched) >= 2 && len(tiles) > 0 {
		return hitTestDisplayLayout(tiles, lx, ly)
	}
	ox, oy, pw, ph := pictureBox(box, start.Width, start.Height)
	if pw <= 0 || ph <= 0 {
		return 0, 0, 0, false
	}
	fx = (lx - ox) / pw
	fy = (ly - oy) / ph
	if fx < 0 || fx > 1 || fy < 0 || fy > 1 {
		return 0, 0, 0, false
	}
	dispIdx = displays.Current
	if screen > 0 && (len(displays.List) == 0 || screen <= len(displays.List)) {
		dispIdx = screen - 1
	}
	return dispIdx, fx, fy, true
}

// findCrossScreenTarget locates a sibling desktop pane of the same host under
// pointer event ev during an active drag (Desktop only; Android has no
// multi-window pane shell). Checks split panes in the same window first, then
// separate viewer windows via ContentBounds when the OS exposes window coords.
func (v *viewer) findCrossScreenTarget(ev remoteEv, box ui.Rect) (*dragDest, bool) {
	if runtime.GOOS == "android" || v.kvm || v.app == nil || !v.hostHas(featureMultiDisplay) {
		return nil, false
	}
	wx, wy := box.X+ev.x, box.Y+ev.y
	w := v.home.Load()
	checkWindow := func(cand *viewerWindow, px, py float32) (*dragDest, bool) {
		if cand == nil {
			return nil, false
		}
		cand.mu.Lock()
		var shown []tab
		if cand.cur != nil {
			shown = slices.Clone(cand.cur.shownTabs())
		}
		cand.mu.Unlock()
		for _, t := range shown {
			o, ok := t.(*viewer)
			if !ok || o == v || o.kvm || o.device != v.device || !o.picturing() {
				continue
			}
			if dispIdx, fx, fy, hit := o.hitTestWindowPoint(px, py); hit {
				return &dragDest{display: dispIdx, x: fx, y: fy, target: o}, true
			}
		}
		return nil, false
	}
	// 1. Same window (e.g. side-by-side or stacked split panes).
	if dest, ok := checkWindow(w, wx, wy); ok {
		return dest, true
	}
	// 2. Separate viewer windows belonging to the same App.
	if w == nil || w.win == nil {
		return nil, false
	}
	cb := w.win.ContentBounds()
	if cb.Width <= 0 || cb.Height <= 0 {
		return nil, false
	}
	gx, gy := float32(cb.X)+wx, float32(cb.Y)+wy
	a := v.app
	a.mu.Lock()
	wins := make([]*viewerWindow, 0, 1+len(a.viewerWins))
	if a.main != nil && a.main != w {
		wins = append(wins, a.main)
	}
	for _, ow := range a.viewerWins {
		if ow != nil && ow != w {
			wins = append(wins, ow)
		}
	}
	a.mu.Unlock()
	for _, ow := range wins {
		if ow.win == nil {
			continue
		}
		ocb := ow.win.ContentBounds()
		if ocb.Width <= 0 || ocb.Height <= 0 {
			continue
		}
		if gx < float32(ocb.X) || gx > float32(ocb.X+ocb.Width) || gy < float32(ocb.Y) || gy > float32(ocb.Y+ocb.Height) {
			continue
		}
		if dest, ok := checkWindow(ow, gx-float32(ocb.X), gy-float32(ocb.Y)); ok {
			return dest, true
		}
	}
	return nil, false
}

// ---- M3: Multi-display session state, decoding, and UI ----------------------

// isMultiDisplay reports whether v is currently watching 2 or more host
// displays in a single session.
func (v *viewer) isMultiDisplay() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.watched) >= 2
}

// watchedLayout returns the current multi-display selection, virtual layout,
// and mode snapshot under v.mu.
func (v *viewer) watchedLayout() (displays []DisplayInfo, watched []int, mode string, virt []DisplayRect) {
	v.mu.Lock()
	d := v.displays
	watched = slices.Clone(v.watched)
	mode = v.layoutMode
	offsets := make(map[int][2]float32, len(v.layoutOffsets))
	for k, val := range v.layoutOffsets {
		offsets[k] = val
	}
	v.mu.Unlock()
	displays = displayInfos(d)
	if mode == "" {
		mode = layoutHost
	}
	virt = computeVirtualLayout(displays, watched, mode, offsets)
	return displays, watched, mode, virt
}

// setSingleDisplay switches the viewer back to a single host display index,
// closing any multi-display composite view and saving preferences.
func (v *viewer) setSingleDisplay(index int) {
	v.mu.Lock()
	v.watched = nil
	v.multiTiles = nil
	v.multiBounds = ui.Rect{}
	v.arrangeOpen = false
	v.arrangeDragIdx = -1
	v.streams = nil
	v.mu.Unlock()
	v.screen = index + 1
	v.bump()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "display", "index": index})
}

// setWatchedDisplays switches the viewer to watch the given host display
// indices simultaneously (2+ enters multi-display mode; 1 switches to single).
func (v *viewer) setWatchedDisplays(indices []int, mode string, offsets map[int][2]float32) {
	v.mu.Lock()
	infos := displayInfos(v.displays)
	sel := sanitizeSelection(infos, indices)
	if len(sel) <= 1 {
		v.mu.Unlock()
		idx := 0
		if len(sel) == 1 {
			idx = sel[0]
		}
		v.setSingleDisplay(idx)
		return
	}
	if mode == "" {
		mode = layoutHost
	}
	v.watched = sel
	v.layoutMode = mode
	v.layoutSig = displayTopologySig(infos)
	if offsets != nil {
		cp := make(map[int][2]float32, len(offsets))
		for k, val := range offsets {
			cp[k] = val
		}
		v.layoutOffsets = cp
	} else if mode != layoutCustom {
		v.layoutOffsets = nil
	}
	v.mu.Unlock()
	v.screen = 0
	v.bump()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "displays-watch", "indices": sel})
}

// watchAllDisplays selects all currently advertised host displays (up to
// maxWatchDisplays) using the current or default host OS layout.
func (v *viewer) watchAllDisplays() {
	v.mu.Lock()
	n := min(len(v.displays.List), maxWatchDisplays)
	mode := v.layoutMode
	offsets := v.layoutOffsets
	v.mu.Unlock()
	if n < 2 {
		return
	}
	all := make([]int, n)
	for i := range n {
		all[i] = i
	}
	if mode == "" {
		mode = layoutHost
	}
	v.setWatchedDisplays(all, mode, offsets)
}

// applyDisplaysTopology reconciles a fresh host display list against saved or
// active multi-display preferences.
// Returns: true if it sent a `displays-watch` command (so keepScreen skips).
func (v *viewer) applyDisplaysTopology(d hostDisplays) bool {
	if v.kvm || !v.hostHas(featureMultiDisplay) || len(d.List) < 2 {
		return false
	}
	infos := displayInfos(d)
	sig := displayTopologySig(infos)
	v.mu.Lock()
	watched := slices.Clone(v.watched)
	saved := v.savedMulti
	v.savedMulti = nil
	mode := v.layoutMode
	layoutSig := v.layoutSig
	v.mu.Unlock()

	if len(watched) >= 2 {
		valid := sanitizeSelection(infos, watched)
		if len(valid) < 2 {
			v.setSingleDisplay(0)
			return false
		}
		if layoutSig != "" && layoutSig != sig {
			// Host monitor arrangement changed: reset custom offsets to host OS layout.
			v.setWatchedDisplays(valid, layoutHost, nil)
			return true
		}
		return true
	}
	if v.n == 0 && saved != nil && len(saved.Selected) >= 2 {
		valid := sanitizeSelection(infos, saved.Selected)
		if len(valid) >= 2 {
			if saved.Sig == sig {
				v.setWatchedDisplays(valid, saved.Mode, saved.Offsets)
			} else {
				v.setWatchedDisplays(valid, layoutHost, nil)
			}
			return true
		}
	}
	_ = mode
	return false
}

// multiPrefsLocked builds a snapshot of MultiDisplayPrefs for gui.json;
// returns nil when in single-display mode. Caller holds v.mu.
func (v *viewer) multiPrefsLocked() *MultiDisplayPrefs {
	if len(v.watched) < 2 {
		return nil
	}
	mode := v.layoutMode
	if mode == "" {
		mode = layoutHost
	}
	var offsets map[int][2]float32
	if mode == layoutCustom && len(v.layoutOffsets) > 0 {
		offsets = make(map[int][2]float32, len(v.layoutOffsets))
		for k, val := range v.layoutOffsets {
			offsets[k] = val
		}
	}
	return &MultiDisplayPrefs{
		Sig:      v.layoutSig,
		Selected: slices.Clone(v.watched),
		Mode:     mode,
		Offsets:  offsets,
	}
}

// hasAnyStreamBitmapLocked reports whether at least one multi-display stream
// has rendered a bitmap. Caller holds v.mu.
func (v *viewer) hasAnyStreamBitmapLocked() bool {
	for _, ds := range v.streams {
		ds.mu.Lock()
		has := ds.bm != nil
		ds.mu.Unlock()
		if has {
			return true
		}
	}
	return false
}

// askKeyStream requests a key frame for one multiplexed display stream.
func (v *viewer) askKeyStream(streamIdx int) {
	v.sendControl(map[string]any{"type": "key-frame", "stream": streamIdx})
}

// present uploads the newest decoded frame of ds into ds.bm on the main thread.
// Returns: true if ds.bm was created for the first time.
func (ds *displayStream) present() bool {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.ready < 0 {
		return false
	}
	mounted := false
	useNV12 := ds.slotNV12[ds.ready] || (ds.nv12Mode && ds.imgs[ds.ready] == nil)
	if useNV12 {
		buf := ds.nv12s[ds.ready]
		sz := ds.nv12Sizes[ds.ready]
		w, h := sz[0], sz[1]
		if w <= 0 || h <= 0 || len(buf) < w*h*3/2 {
			return false
		}
		if ds.bm == nil {
			ds.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))
			mounted = true
		}
		ds.bm.UpdateYUV(&ui.YUVImage{
			Format:  ui.NV12,
			Width:   w,
			Height:  h,
			Planes:  [3][]byte{buf[:w*h], buf[w*h : w*h*3/2]},
			Strides: [3]int{w, w},
			Matrix:  ui.BT601,
		})
		ds.shown, ds.ready = ds.ready, -1
		return mounted
	}
	if ds.imgs[ds.ready] == nil {
		return false
	}
	img := ds.imgs[ds.ready]
	if ds.bm == nil {
		ds.bm = ui.NewBitmap(img)
		mounted = true
	} else {
		ds.bm.Update(img)
	}
	ds.shown, ds.ready = ds.ready, -1
	return mounted
}

// setFit updates the power-of-two shrink factor for ds, asking for a key frame
// when its tile grows significantly larger.
func (ds *displayStream) setFit(v *viewer, f int) {
	if old := ds.fit.Swap(int32(f)); int32(f) < old && old > 1 {
		v.askKeyStream(ds.index)
	}
}

// begin resets per-display stream state when VideoStart arrives; slot buffers
// (NV12 or RGBA) are allocated lazily on decode.
func (ds *displayStream) begin(s videoStart) {
	ds.mu.Lock()
	ds.start = s
	ds.imgs = [3]*image.RGBA{}
	if !codecOutputsYUV(s.Codec) || s.I444 {
		ds.nv12s = [3][]byte{}
	}
	ds.slotNV12 = [3]bool{}
	ds.nv12Mode, ds.shown, ds.ready, ds.decoder = false, -1, -1, codecImpl{}
	ds.mu.Unlock()
	ds.whole = nil
}

// decodeStream runs the per-display decoder goroutine for one multiplexed
// display stream inside a multi-display viewer session.
func (v *viewer) decodeStream(lib *core.Lib, ds *displayStream, pool packetPool) {
	if runtime.GOOS == "android" {
		v.decodeStreamAndroid(lib, ds, pool)
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var dec *core.Decoder
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	fresh := false
	for p := range ds.ch {
		switch p[0] {
		case packetVideoStart:
			var s videoStart
			if json.Unmarshal(p[1:], &s) != nil || s.Width <= 0 || s.Height <= 0 || s.Width > 16384 || s.Height > 16384 {
				break
			}
			ds.mu.Lock()
			same := dec != nil && ds.start == s
			ds.mu.Unlock()
			if same {
				break
			}
			if dec != nil {
				dec.Close()
				dec = nil
			}
			d, err := lib.OpenDecoder(p[1:])
			if err != nil {
				ds.gate.restart()
				break
			}
			dec, fresh = d, true
			ds.begin(s)
		case packetStreamFrame:
			if len(p) < 11 || dec == nil || fresh && p[2]&keyFrame == 0 {
				break
			}
			first := fresh
			fresh = false
			if v.showStream(ds, dec, p[11:], len(ds.ch) > 0) != nil {
				fresh = true
				if ds.gate.broke(time.Now()) {
					v.askKeyStream(ds.index)
				}
			}
			if first {
				name, hw, _ := dec.Info()
				ds.mu.Lock()
				ds.decoder = codecImpl{name, hw}
				ds.mu.Unlock()
			}
		}
		pool.put(p)
	}
}

// showStream decodes one multiplexed frame into ds's free buffer slot (using
// NV12 when the stream outputs YUV at full even size) and schedules a
// main-thread present.
func (v *viewer) showStream(ds *displayStream, dec *core.Decoder, data []byte, behind bool) error {
	f := max(int(ds.fit.Load()), 1)
	ds.mu.Lock()
	free := 0
	for free == ds.shown || free == ds.ready {
		free++
	}
	start := ds.start
	sw, sh := start.Width, start.Height
	useNV12 := wantsNV12(start, f, behind)
	var nv12Buf []byte
	var pic *image.RGBA
	switch {
	case behind:
		// Skip conversion without allocating slot buffers.
	case useNV12:
		need := sw * sh * 3 / 2
		if cap(ds.nv12s[free]) < need {
			ds.nv12s[free] = make([]byte, need)
		} else {
			ds.nv12s[free] = ds.nv12s[free][:need]
		}
		ds.imgs[free] = nil
		nv12Buf = ds.nv12s[free]
	case sw > 0 && sh > 0:
		dw, dh := shrunk(sw, f), shrunk(sh, f)
		pic = ds.imgs[free]
		if pic == nil || pic.Rect.Dx() != dw || pic.Rect.Dy() != dh {
			pic = image.NewRGBA(image.Rect(0, 0, dw, dh))
			ds.imgs[free] = pic
		}
		ds.nv12s[free] = nil
	}
	ds.mu.Unlock()
	if !behind && !useNV12 && pic == nil {
		return nil
	}
	var (
		outBuf []byte
		into   *image.RGBA
		want   core.Want
	)
	switch {
	case behind:
		outBuf, want = skipScratch[:], core.Skip
	case useNV12:
		outBuf, want = nv12Buf, core.WantNV12
	default:
		into, want = pic, core.Full
		switch {
		case f > 2:
			hw, hh := shrunk(sw, 2), shrunk(sh, 2)
			if ds.whole == nil || ds.whole.Rect.Dx() != hw || ds.whole.Rect.Dy() != hh {
				ds.whole = image.NewRGBA(image.Rect(0, 0, hw, hh))
			}
			into, want = ds.whole, core.Half
		case f == 2:
			want = core.Half
		}
		outBuf = into.Pix
	}
	began := time.Now()
	w, h, ok, err := dec.Decode(data, outBuf, want)
	switch {
	case err != nil:
		return err
	case !ok:
		return nil
	case w != sw || h != sh:
		return fmt.Errorf("a %d×%d picture in a %d×%d stream", w, h, sw, sh)
	}
	if !behind && !useNV12 && want == core.Half && f > 2 {
		ds.sums = shrinkInto(pic, into, f/2, ds.sums)
	}
	decoded := time.Now()
	ds.mu.Lock()
	if !behind {
		ds.slotNV12[free] = useNV12
		if useNV12 {
			ds.nv12Mode = true
			ds.nv12Sizes[free] = [2]int{w, h}
		} else {
			ds.nv12Mode = false
		}
		ds.ready, ds.readyAt = free, decoded
	}
	ds.mu.Unlock()
	v.mu.Lock()
	v.frames++
	v.bytes += len(data)
	v.pictureAt = decoded
	v.decodeFailed = false
	v.decoding += decoded.Sub(began)
	statsRolled := false
	if el := decoded.Sub(v.counted); el >= time.Second {
		v.fps = float64(v.frames) / el.Seconds()
		v.presentedFPS = float64(v.drawn) / el.Seconds()
		v.kbps = float64(v.bytes) * 8 / 1000 / el.Seconds()
		v.decodeMS = v.decoding.Seconds() * 1000 / float64(max(v.frames, 1))
		v.waitDrawMS = v.waitingDraw.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.commitMS = v.committing.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.drawMS = v.drawing.Seconds() * 1000 / float64(max(v.drawn, 1))
		v.frames, v.drawn, v.bytes, v.counted = 0, 0, 0, decoded
		v.decoding, v.waitingDraw, v.committing, v.drawing = 0, 0, 0, 0
		statsRolled = true
	}
	v.mu.Unlock()
	if !behind && v.seen(decoded) {
		v.updateFrame(statsRolled)
	} else if statsRolled {
		v.updateStats(func() {})
	}
	return nil
}

// multiPicture renders multiple simultaneous host displays inside one viewer
// pane (Desktop), supporting both Fit and Original size modes, unified pointer
// and drag input across all tiles, and remote cursor projection.
func (v *viewer) multiPicture(state string, original bool) {
	c := ui.Current()
	v.ensureSigs()
	if state != "" {
		v.syncGrab(false)
		ui.Column().Key("picture-area").Style(style.Grow(1), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Text(state).Style(style.TextColor(style.Hex("#ffffff")))
		})
		return
	}

	renderCanvas := func(canvas ui.Element, canvasSize ui.Reader[ui.Size], computeTiles func(sz ui.Size) ([]DisplayInfo, []int, []DisplayRect, ui.Rect), forceFit int) {
		imgHovered := ui.NewSignal(false)
		canvas.OnHover(imgHovered.Set).Ref(&v.pic)
		bindRemoteInput(canvas, v.sendInput)
		v.watchPictureGrab(canvas, imgHovered)

		ui.Watch(func() [2]ui.Size {
			return [2]ui.Size{canvasSize.Get(), c.Size().Get()}
		}, func([2]ui.Size, [2]ui.Size) {
			box := canvas.LayoutBounds()
			_, _, tiles, bounds := computeTiles(ui.Size{Width: box.W, Height: box.H})
			v.mu.Lock()
			v.box = box
			v.multiTiles = tiles
			v.multiBounds = bounds
			v.mu.Unlock()
		})

		canvas.Children(func() {
			ui.Dynamic(func() {
				v.rev.Get()
				sz := canvasSize.Get()
				infos, _, tiles, bounds := computeTiles(sz)
				box := canvas.LayoutBounds()
				v.mu.Lock()
				v.box = box
				v.multiTiles = tiles
				v.multiBounds = bounds
				streams := make(map[int]*displayStream, len(v.streams))
				for k, s := range v.streams {
					streams[k] = s
				}
				v.mu.Unlock()

				for _, tile := range tiles {
					ds := streams[tile.Index]
					var bm *ui.Bitmap
					var st videoStart
					if ds != nil {
						ds.mu.Lock()
						bm, st = ds.bm, ds.start
						ds.mu.Unlock()
					}
					key := "multi-tile-" + strconv.Itoa(tile.Index)
					if bm != nil && st.Placeholder == "" {
						dsRef := ds
						sw, sh := st.Width, st.Height
						ui.Image(bm).Key(key).Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H)).
							PassThrough(true).
							DrawOver(func(p *ui.Painter, r ui.Rect) {
								if forceFit > 0 {
									dsRef.setFit(v, forceFit)
								} else {
									dsRef.setFit(v, shrinkFor(r, p.Scale(), sw, sh))
								}
							})
					} else {
						lbl := L.ViewerDisplayN(strconv.Itoa(tile.Index + 1))
						if tile.Index < len(infos) {
							lbl = fmt.Sprintf("%s · %d×%d", lbl, infos[tile.Index].Width, infos[tile.Index].Height)
						}
						ui.Column().Key(key+"-wait").Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H), style.Background(style.Hex("#141416")), style.Align(style.Center), style.Justify(style.Center), style.Gap(6)).PassThrough(true).Children(func() {
							busyMarkIn(lbl, busySize, style.Hex("#ffffff"))
							ui.Text(lbl).Style(style.FontSize(sizeSmall), style.TextColor(style.RGBA(255, 255, 255, 0.8)))
						})
					}
					// Subtle seam outline separating monitors without altering proportions.
					ui.Box().Key(key+"-seam").Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.16))).PassThrough(true)
				}
			})
			pointerRingDynamic(func() (float32, float32, bool) {
				ptr := v.ptrSig.Get()
				if v.app != nil {
					v.app.ensureSigs()
					v.app.prefsRev.Get()
					if !v.app.showPointer() {
						return 0, 0, false
					}
				}
				if !ptr.Visible {
					return 0, 0, false
				}
				sz := canvasSize.Get()
				_, watched, tiles, _ := computeTiles(sz)
				if len(tiles) == 0 || len(watched) == 0 {
					return 0, 0, false
				}
				disp := watched[0]
				if ptr.Display != nil {
					disp = *ptr.Display
				}
				return pointerInDisplayLayout(tiles, disp, ptr.X, ptr.Y)
			})
		})
	}

	if original {
		scroll := ui.ScrollView().Style(style.Overflow(style.ScrollBoth), style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Key("picture-scroll")
		scrollSize := scroll.Size()
		scroll.Children(func() {
			ui.Column().Style(
				style.MinWidth(func() float32 { return scrollSize.Get().Width }),
				style.MinHeight(func() float32 { return scrollSize.Get().Height }),
				style.Align(style.Center), style.Justify(style.Center),
			).Children(func() {
				_, _, _, virt := v.watchedLayout()
				vw, vh := unionDisplayRects(virt)
				canvas := ui.Box().Key("picture").Style(style.Width(vw), style.Height(vh), style.NoShrink(true))
				renderCanvas(canvas, canvas.Size(), func(ui.Size) ([]DisplayInfo, []int, []DisplayRect, ui.Rect) {
					infos, watched, _, curVirt := v.watchedLayout()
					cw, ch := unionDisplayRects(curVirt)
					return infos, watched, curVirt, ui.Rect{W: cw, H: ch}
				}, 1)
			})
		})
		return
	}

	area := ui.Column().Key("picture-area").Style(style.Grow(1), style.Height(style.Fill))
	area.Children(func() {
		canvas := ui.Box().Key("picture").Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))
		renderCanvas(canvas, canvas.Size(), func(sz ui.Size) ([]DisplayInfo, []int, []DisplayRect, ui.Rect) {
			infos, watched, _, virt := v.watchedLayout()
			tiles, bounds := fitDisplayLayout(virt, ui.Rect{W: sz.Width, H: sz.Height}, 0, false)
			return infos, watched, tiles, bounds
		}, 0)
	})
}

// arrangeOverlay draws the Desktop inline multi-display selection and
// drag-to-arrange editor over the viewer stage when v.arrangeOpen is true.
func (v *viewer) arrangeOverlay() {
	ui.Column().Key("arrange-scrim").Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Background(style.RGBA(0, 0, 0, 0.55)), style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).Children(func() {
		ui.Column().Key("arrange-card").Style(style.Width(style.Fill), style.MaxWidth(560), style.Padding(20), style.Gap(14), style.Radius(cardRadius), style.Background(style.Palette.
			Surface), style.BorderWidth(1), style.BorderColor(style.Palette.
			Border), style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 28, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)})).Children(func() {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(L.ViewerArrangeTitle()).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
				ui.Text(L.ViewerArrangeHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
			v.arrangeControls(false)
			ui.Row().Style(style.Width(style.Fill), style.Gap(gap), style.Align(style.Center)).Children(func() {
				ui.Button(L.ViewerLayoutReset()).Key("arrange-reset").OnClick(func() {
					v.resetToHostLayout()
				})
				ui.Row().Style(style.Grow(1))
				ui.PrimaryButton(L.RoutesDone()).Key("arrange-done").OnClick(func() {
					v.mu.Lock()
					v.arrangeOpen = false
					v.arrangeDragIdx = -1
					v.mu.Unlock()
					v.bump()
					if v.pic.Valid() {
						v.pic.Focus()
					}
				})
			})
		})
	})
}

// resetToHostLayout resets the active arrangement to the host OS monitor layout.
func (v *viewer) resetToHostLayout() {
	v.mu.Lock()
	watched := slices.Clone(v.watched)
	n := len(v.displays.List)
	v.mu.Unlock()
	if len(watched) < 2 && n >= 2 {
		watched = make([]int, min(n, maxWatchDisplays))
		for i := range watched {
			watched[i] = i
		}
	}
	v.setWatchedDisplays(watched, layoutHost, nil)
}

// arrangeControls renders the shared monitor checklist, layout preset picker,
// and interactive draggable tile preview canvas used by both Desktop's
// arrangeOverlay and Android's display arrangement sheet.
func (v *viewer) arrangeControls(compact bool) {
	c := ui.Current()
	v.ensureSigs()

	snapshot := func() (infos []DisplayInfo, activeSel []int, mode string, offsets map[int][2]float32, dragIdx int) {
		v.mu.Lock()
		d := v.displays
		watched := slices.Clone(v.watched)
		mode = v.layoutMode
		offsets = make(map[int][2]float32, len(v.layoutOffsets))
		for k, val := range v.layoutOffsets {
			offsets[k] = val
		}
		dragIdx = v.arrangeDragIdx
		v.mu.Unlock()
		infos = displayInfos(d)
		activeSel = watched
		if len(activeSel) == 0 && len(infos) > 0 {
			cur := d.Current
			if cur < 0 || cur >= len(infos) {
				cur = 0
			}
			activeSel = []int{cur}
		}
		if mode == "" {
			mode = layoutHost
		}
		return
	}

	// 1. Monitor selection toggles + 2. Layout presets (update on v.rev / v.arrangeRev).
	ui.Dynamic(func() {
		v.rev.Get()
		v.arrangeRev.Get()
		infos, activeSel, mode, offsets, _ := snapshot()
		if len(infos) == 0 {
			return
		}
		ui.Row().Key("arrange-list").Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
			for _, info := range infos {
				info := info
				selected := slices.Contains(activeSel, info.Index)
				selSig := ui.NewSignal(selected)
				lbl := L.ViewerDisplayN(strconv.Itoa(info.Index + 1))
				if info.Primary {
					lbl += " (" + L.ViewerDisplayPrimary() + ")"
				}
				lbl += fmt.Sprintf(" · %d×%d", info.Width, info.Height)
				ui.Toggle(selSig, lbl).Key("arrange-disp-" + strconv.Itoa(info.Index)).
					Disabled(selected && len(activeSel) <= 1).OnChange(func() {
					next := make([]int, 0, len(activeSel)+1)
					if selSig.Peek() {
						for _, idx := range infos {
							if slices.Contains(activeSel, idx.Index) || idx.Index == info.Index {
								next = append(next, idx.Index)
							}
						}
					} else {
						for _, idx := range activeSel {
							if idx != info.Index {
								next = append(next, idx)
							}
						}
					}
					v.setWatchedDisplays(next, mode, offsets)
				})
			}
		})

		if len(activeSel) >= 2 {
			presets := []string{layoutHost, layoutHorizontal, layoutVertical, layoutGrid}
			presetIdx := slices.Index(presets, mode)
			segSig := ui.NewSignal(max(presetIdx, 0))
			ui.Row().Key("arrange-presets").Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Segmented(segSig,
					L.ViewerLayoutHost(), L.ViewerLayoutHorizontal(), L.ViewerLayoutVertical(), L.ViewerLayoutGrid()).Key("arrange-mode").
					OnChange(func() {
						v.setWatchedDisplays(activeSel, presets[segSig.Peek()], nil)
					})
				if mode == layoutCustom {
					ui.Text(L.ViewerLayoutCustom()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Accent))
				}
			})
		}
	})

	// 3. Interactive drag-to-arrange preview canvas (stays mounted while dragging).
	previewH := float32(210)
	if compact {
		previewH = 180
	}
	preview := ui.Box().Key("arrange-preview").Style(
		style.Width(style.Fill), style.Height(previewH), style.Radius(func() float32 { return c.Theme().Radius }),
		style.Background(style.Palette.Background),
		style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Overflow(style.Clip),
	)
	previewSize := preview.Size()
	previewLayout := func(pbox ui.Size) (infos []DisplayInfo, activeSel []int, virt, tiles []DisplayRect, scale float32, dragIdx int) {
		var mode string
		var offsets map[int][2]float32
		infos, activeSel, mode, offsets, dragIdx = snapshot()
		if len(infos) == 0 {
			return
		}
		virt = computeVirtualLayout(infos, activeSel, mode, offsets)
		vw, vh := unionDisplayRects(virt)
		tiles, _ = fitDisplayLayout(virt, ui.Rect{W: pbox.Width, H: pbox.Height}, 14, false)
		scale = 1
		if vw > 0 && vh > 0 && pbox.Width > 28 && pbox.Height > 28 {
			scale = min((pbox.Width-28)/vw, (pbox.Height-28)/vh)
		}
		return
	}

	preview.OnPointer(func(ev ui.PointerEvent) {
		pbox := previewSize.Peek()
		infos, activeSel, virt, tiles, scale, _ := previewLayout(pbox)
		if len(activeSel) < 2 || scale <= 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			if idx, _, _, hit := hitTestDisplayLayout(tiles, ev.X, ev.Y); hit {
				// Snapshot current virtual rects into custom offsets so dragging starts seamlessly.
				curOffsets := make(map[int][2]float32, len(virt))
				var tileStart [2]float32
				for _, r := range virt {
					curOffsets[r.Index] = [2]float32{r.X, r.Y}
					if r.Index == idx {
						tileStart = [2]float32{r.X, r.Y}
					}
				}
				v.mu.Lock()
				v.arrangeDragIdx = idx
				v.arrangeDragStart = ui.Point{X: ev.X, Y: ev.Y}
				v.arrangeTileStart = tileStart
				v.layoutOffsets = curOffsets
				v.mu.Unlock()
				v.bumpArrange()
			}
		case ui.PointerMove:
			v.mu.Lock()
			di := v.arrangeDragIdx
			ds := v.arrangeDragStart
			ts := v.arrangeTileStart
			curOffsets := make(map[int][2]float32, len(v.layoutOffsets))
			for k, val := range v.layoutOffsets {
				curOffsets[k] = val
			}
			v.mu.Unlock()
			if di < 0 {
				return
			}
			nx := ts[0] + (ev.X-ds.X)/scale
			ny := ts[1] + (ev.Y-ds.Y)/scale
			curVirt := computeVirtualLayout(infos, activeSel, layoutCustom, curOffsets)
			snap := float32(18) / scale
			sx, sy := snapCustomTile(curVirt, di, nx, ny, snap)
			curOffsets[di] = [2]float32{sx, sy}
			norm := computeVirtualLayout(infos, activeSel, layoutCustom, curOffsets)
			normMap := make(map[int][2]float32, len(norm))
			for _, r := range norm {
				normMap[r.Index] = [2]float32{r.X, r.Y}
			}
			v.mu.Lock()
			v.layoutMode = layoutCustom
			v.layoutOffsets = normMap
			v.mu.Unlock()
			v.bumpArrange()
		case ui.PointerRelease, ui.PointerCancel:
			v.mu.Lock()
			was := v.arrangeDragIdx >= 0
			v.arrangeDragIdx = -1
			v.mu.Unlock()
			if was {
				v.bumpArrange()
				v.bump()
				v.keepSettings()
			}
		}
	})

	preview.Children(func() {
		ui.Dynamic(func() {
			v.rev.Get()
			v.arrangeRev.Get()
			infos, _, _, tiles, _, dragIdx := previewLayout(previewSize.Get())
			for _, tile := range tiles {
				bg := style.Palette.Surface
				border := style.Palette.Border
				if tile.Index == dragIdx {
					bg = style.Palette.Accent.Alpha(0.22)
					border = style.Palette.Accent
				}
				info := infos[tile.Index]
				ui.Column().Key("arrange-tile-"+strconv.Itoa(tile.Index)).Style(
					style.Position(style.Absolute),
					style.Left(tile.X), style.Top(tile.Y),
					style.Width(max(tile.W-2, 24)), style.Height(max(tile.H-2, 24)),
					style.Radius(6), style.Background(bg),
					style.BorderWidth(1.5), style.BorderColor(border),
					style.Align(style.Center), style.Justify(style.Center), style.Gap(2),
				).PassThrough(true).Children(func() {
					ui.Text(strconv.Itoa(tile.Index+1)).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
					if tile.W >= 72 && tile.H >= 46 {
						ui.Textf("%d×%d", info.Width, info.Height).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					}
				})
			}
		})
	})
}
