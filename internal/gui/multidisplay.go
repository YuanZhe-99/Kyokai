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

// Multi-display canvas tile sizing modes (MultiDisplayPrefs.SizeMode).
const (
	sizeOriginal   = "original"
	sizeSameHeight = "height"
	sizeSameWidth  = "width"
)

// touchEps is the virtual-pixel tolerance used for edge touching and overlap tests.
const touchEps float32 = 0.5

// minDragTouchRatio requires custom-dragged tiles to share at least 15% of the
// smaller edge when snapping to touch, preventing fragile corner-only touches.
const minDragTouchRatio float32 = 0.15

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

// normalizeSizeMode coerces empty or unknown size modes to sizeOriginal.
func normalizeSizeMode(sizeMode string) string {
	switch sizeMode {
	case sizeSameHeight, sizeSameWidth:
		return sizeMode
	default:
		return sizeOriginal
	}
}

// scaledTileSizes returns the virtual (width, height) of each selected display
// under sizeMode ("original", "height", or "width"), preserving every display's
// aspect ratio.
func scaledTileSizes(displays []DisplayInfo, sel []int, sizeMode string) [][2]float32 {
	out := make([][2]float32, len(sel))
	mode := normalizeSizeMode(sizeMode)
	var refH, refW float32
	for _, idx := range sel {
		d := displays[idx]
		if h := float32(d.Height); h > refH {
			refH = h
		}
		if w := float32(d.Width); w > refW {
			refW = w
		}
	}
	for i, idx := range sel {
		d := displays[idx]
		w, h := float32(d.Width), float32(d.Height)
		switch mode {
		case sizeSameHeight:
			if h > 0 && refH > 0 {
				w = w * (refH / h)
				h = refH
			}
		case sizeSameWidth:
			if w > 0 && refW > 0 {
				h = h * (refW / w)
				w = refW
			}
		}
		out[i] = [2]float32{w, h}
	}
	return out
}

// computeVirtualLayout places the selected host displays in virtual pixel
// coordinates with original sizes and touching edges (no gaps).
func computeVirtualLayout(displays []DisplayInfo, selected []int, mode string, custom map[int][2]float32) []DisplayRect {
	return computeVirtualLayoutWith(displays, selected, mode, sizeOriginal, custom, false)
}

// computeVirtualLayoutWith places the selected host displays in virtual pixel
// coordinates according to mode ("host", "horizontal", "vertical", "grid", or
// "custom"), sizeMode ("original", "height", or "width"), and allowGap.
// Notes: when allowGap is false, disconnected tiles are pulled together so all
// tiles form one touching group; overlaps are always resolved.
func computeVirtualLayoutWith(displays []DisplayInfo, selected []int, mode, sizeMode string, custom map[int][2]float32, allowGap bool) []DisplayRect {
	sel := sanitizeSelection(displays, selected)
	if len(sel) == 0 {
		return nil
	}
	if mode == "" {
		mode = layoutHost
	}
	sizeMode = normalizeSizeMode(sizeMode)
	effMode := mode
	if effMode == layoutHost && !hasUsableHostCoords(displays, sel) {
		effMode = layoutHorizontal
	}
	sizes := scaledTileSizes(displays, sel, sizeMode)

	rects := make([]DisplayRect, len(sel))
	switch effMode {
	case layoutHost:
		for i, idx := range sel {
			d := displays[idx]
			w, h := sizes[i][0], sizes[i][1]
			x, y := float32(d.X), float32(d.Y)
			if sizeMode != sizeOriginal {
				// Keep each scaled tile centered on its host position before overlap/gap pass.
				x += (float32(d.Width) - w) / 2
				y += (float32(d.Height) - h) / 2
			}
			rects[i] = DisplayRect{Index: idx, X: x, Y: y, W: w, H: h}
		}
	case layoutHorizontal:
		var maxH float32
		for _, sz := range sizes {
			if sz[1] > maxH {
				maxH = sz[1]
			}
		}
		var x float32
		for i, idx := range sel {
			w, h := sizes[i][0], sizes[i][1]
			rects[i] = DisplayRect{Index: idx, X: x, Y: (maxH - h) / 2, W: w, H: h}
			x += w
		}
	case layoutVertical:
		var maxW float32
		for _, sz := range sizes {
			if sz[0] > maxW {
				maxW = sz[0]
			}
		}
		var y float32
		for i, idx := range sel {
			w, h := sizes[i][0], sizes[i][1]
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
		for i := range sel {
			r, c := i/cols, i%cols
			if sizes[i][0] > colW[c] {
				colW[c] = sizes[i][0]
			}
			if sizes[i][1] > rowH[r] {
				rowH[r] = sizes[i][1]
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
			w, h := sizes[i][0], sizes[i][1]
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
		base := computeVirtualLayoutWith(displays, sel, layoutHost, sizeMode, nil, allowGap)
		for i, b := range base {
			if pos, ok := custom[b.Index]; ok {
				rects[i] = DisplayRect{Index: b.Index, X: pos[0], Y: pos[1], W: b.W, H: b.H}
			} else {
				rects[i] = b
			}
		}
	default:
		return computeVirtualLayoutWith(displays, sel, layoutHost, sizeMode, nil, allowGap)
	}

	if len(rects) >= 2 {
		rects = resolveDisplayOverlaps(rects)
		if !allowGap {
			rects = closeDisplayGaps(rects)
		}
	}
	return normalizeDisplayRects(rects)
}

// rectsOverlap reports whether two tiles intersect with non-trivial area.
func rectsOverlap(a, b DisplayRect) bool {
	return min(a.X+a.W, b.X+b.W)-max(a.X, b.X) > touchEps &&
		min(a.Y+a.H, b.Y+b.H)-max(a.Y, b.Y) > touchEps
}

// rectsTouchEdge reports whether two non-overlapping tiles share a flush edge
// segment of at least minSpan virtual pixels.
func rectsTouchEdge(a, b DisplayRect, minSpan float32) bool {
	if rectsOverlap(a, b) {
		return false
	}
	if abs32((a.X+a.W)-b.X) <= touchEps || abs32((b.X+b.W)-a.X) <= touchEps {
		if min(a.Y+a.H, b.Y+b.H)-max(a.Y, b.Y) >= minSpan {
			return true
		}
	}
	if abs32((a.Y+a.H)-b.Y) <= touchEps || abs32((b.Y+b.H)-a.Y) <= touchEps {
		if min(a.X+a.W, b.X+b.W)-max(a.X, b.X) >= minSpan {
			return true
		}
	}
	return false
}

// rectGapDist2 returns the squared Euclidean distance between the closest
// points of two rectangles (0 when overlapping or touching).
func rectGapDist2(a, b DisplayRect) float32 {
	var dx, dy float32
	if a.X+a.W < b.X {
		dx = b.X - (a.X + a.W)
	} else if b.X+b.W < a.X {
		dx = a.X - (b.X + b.W)
	}
	if a.Y+a.H < b.Y {
		dy = b.Y - (a.Y + a.H)
	} else if b.Y+b.H < a.Y {
		dy = a.Y - (b.Y + b.H)
	}
	return dx*dx + dy*dy
}

// nearestTouchingPos finds the closest position to (nx, ny) for a tile of size
// (mw, mh) that touches at least one tile in others along a shared edge
// (sharing at least minDragTouchRatio of the smaller edge) and overlaps none.
// Flush alignments within snapDist along the free axis are snapped cleanly.
func nearestTouchingPos(others []DisplayRect, mw, mh, nx, ny, snapDist float32) (float32, float32) {
	if len(others) == 0 {
		return nx, ny
	}
	overlapsAny := func(x, y float32) bool {
		cand := DisplayRect{X: x, Y: y, W: mw, H: mh}
		for _, o := range others {
			if rectsOverlap(cand, o) {
				return true
			}
		}
		return false
	}

	bestX, bestY := nx, ny
	bestCost := float32(math.MaxFloat32)
	found := false

	consider := func(cx, cy, metricX, metricY float32) {
		if overlapsAny(cx, cy) {
			return
		}
		dx, dy := metricX-nx, metricY-ny
		cost := dx*dx + dy*dy
		if !found || cost < bestCost {
			found = true
			bestCost = cost
			bestX, bestY = cx, cy
		}
	}

	for _, o := range others {
		// Vertical shared edges (left or right of o); Y is free within touch span.
		minSpanY := min(mh, o.H) * minDragTouchRatio
		loY, hiY := o.Y-mh+minSpanY, o.Y+o.H-minSpanY
		if loY > hiY {
			loY, hiY = o.Y, o.Y
		}
		baseY := min(max(ny, loY), hiY)
		yCands := []float32{baseY, o.Y, o.Y + o.H - mh, o.Y + (o.H-mh)/2}
		for _, o2 := range others {
			yCands = append(yCands, o2.Y-mh, o2.Y+o2.H, o2.Y, o2.Y+o2.H-mh)
		}
		for _, cx := range []float32{o.X + o.W, o.X - mw} {
			// Prefer a flush alignment within snapDist of baseY if valid.
			snappedY := baseY
			if snapDist > 0 {
				bestSnap := snapDist + 1
				for _, alignY := range yCands[1:] {
					if alignY < loY-touchEps || alignY > hiY+touchEps {
						continue
					}
					if d := abs32(baseY - alignY); d < bestSnap && !overlapsAny(cx, alignY) {
						bestSnap = d
						snappedY = alignY
					}
				}
			}
			consider(cx, snappedY, cx, baseY)
			for _, cy := range yCands {
				if cy < loY-touchEps || cy > hiY+touchEps {
					continue
				}
				consider(cx, cy, cx, cy)
			}
		}

		// Horizontal shared edges (above or below o); X is free within touch span.
		minSpanX := min(mw, o.W) * minDragTouchRatio
		loX, hiX := o.X-mw+minSpanX, o.X+o.W-minSpanX
		if loX > hiX {
			loX, hiX = o.X, o.X
		}
		baseX := min(max(nx, loX), hiX)
		xCands := []float32{baseX, o.X, o.X + o.W - mw, o.X + (o.W-mw)/2}
		for _, o2 := range others {
			xCands = append(xCands, o2.X-mw, o2.X+o2.W, o2.X, o2.X+o2.W-mw)
		}
		for _, cy := range []float32{o.Y + o.H, o.Y - mh} {
			snappedX := baseX
			if snapDist > 0 {
				bestSnap := snapDist + 1
				for _, alignX := range xCands[1:] {
					if alignX < loX-touchEps || alignX > hiX+touchEps {
						continue
					}
					if d := abs32(baseX - alignX); d < bestSnap && !overlapsAny(alignX, cy) {
						bestSnap = d
						snappedX = alignX
					}
				}
			}
			consider(snappedX, cy, baseX, cy)
			for _, cx := range xCands {
				if cx < loX-touchEps || cx > hiX+touchEps {
					continue
				}
				consider(cx, cy, cx, cy)
			}
		}
	}
	if !found {
		// Fallback (all tightly boxed in): place flush to the right of the rightmost tile.
		maxR := others[0].X + others[0].W
		refY := others[0].Y
		for _, o := range others[1:] {
			if o.X+o.W > maxR {
				maxR = o.X + o.W
				refY = o.Y
			}
		}
		return maxR, refY
	}
	return bestX, bestY
}

// resolveDisplayOverlaps separates any overlapping tiles while preserving
// non-overlapping layouts unchanged.
func resolveDisplayOverlaps(rects []DisplayRect) []DisplayRect {
	hasOverlap := false
	for i := 0; i < len(rects) && !hasOverlap; i++ {
		for j := i + 1; j < len(rects); j++ {
			if rectsOverlap(rects[i], rects[j]) {
				hasOverlap = true
				break
			}
		}
	}
	if !hasOverlap {
		return rects
	}
	out := make([]DisplayRect, len(rects))
	copy(out, rects)
	placed := []DisplayRect{out[0]}
	for i := 1; i < len(out); i++ {
		cur := out[i]
		hit := false
		for _, p := range placed {
			if rectsOverlap(cur, p) {
				hit = true
				break
			}
		}
		if hit {
			cur.X, cur.Y = nearestTouchingPos(placed, cur.W, cur.H, cur.X, cur.Y, 0)
			out[i] = cur
		}
		placed = append(placed, out[i])
	}
	return out
}

// closeDisplayGaps pulls disconnected groups of display tiles together until
// all tiles form a single edge-touching connected component with no overlaps.
// Layouts that already form one touching component are returned unchanged.
func closeDisplayGaps(rects []DisplayRect) []DisplayRect {
	n := len(rects)
	if n < 2 {
		return rects
	}
	out := make([]DisplayRect, n)
	copy(out, rects)

	connectedComp := func() []bool {
		vis := make([]bool, n)
		vis[0] = true
		queue := []int{0}
		for len(queue) > 0 {
			u := queue[0]
			queue = queue[1:]
			for v := range n {
				if vis[v] {
					continue
				}
				if rectsTouchEdge(out[u], out[v], 1) {
					vis[v] = true
					queue = append(queue, v)
				}
			}
		}
		return vis
	}

	for iter := 0; iter < n; iter++ {
		inMain := connectedComp()
		allIn := true
		for _, ok := range inMain {
			if !ok {
				allIn = false
				break
			}
		}
		if allIn {
			break
		}
		// Find the closest disconnected tile to the main connected component.
		bestMain, bestOther := -1, -1
		bestD2 := float32(math.MaxFloat32)
		for i := range n {
			if !inMain[i] {
				continue
			}
			for j := range n {
				if inMain[j] {
					continue
				}
				if d2 := rectGapDist2(out[i], out[j]); d2 < bestD2 {
					bestD2 = d2
					bestMain = i
					bestOther = j
				}
			}
		}
		if bestMain < 0 || bestOther < 0 {
			break
		}
		// Collect bestOther's own connected component so rigid subgroups move together.
		sub := make([]bool, n)
		sub[bestOther] = true
		q := []int{bestOther}
		for len(q) > 0 {
			u := q[0]
			q = q[1:]
			for v := range n {
				if !inMain[v] && !sub[v] && rectsTouchEdge(out[u], out[v], 1) {
					sub[v] = true
					q = append(q, v)
				}
			}
		}
		mainRects := make([]DisplayRect, 0, n)
		for i := range n {
			if inMain[i] {
				mainRects = append(mainRects, out[i])
			}
		}
		target := out[bestOther]
		tx, ty := nearestTouchingPos(mainRects, target.W, target.H, target.X, target.Y, 0)
		dx, dy := tx-target.X, ty-target.Y
		// Check if translating the entire subgroup by (dx, dy) stays overlap-free.
		rigidOK := true
		for i := range n {
			if !sub[i] {
				continue
			}
			moved := out[i]
			moved.X += dx
			moved.Y += dy
			for _, m := range mainRects {
				if rectsOverlap(moved, m) {
					rigidOK = false
					break
				}
			}
			if !rigidOK {
				break
			}
		}
		if rigidOK {
			for i := range n {
				if sub[i] {
					out[i].X += dx
					out[i].Y += dy
				}
			}
		} else {
			out[bestOther].X, out[bestOther].Y = tx, ty
		}
	}
	return out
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

// snapCustomTile snaps a dragged display tile to the nearest touching,
// non-overlapping position against neighbor tiles (allowGap = false).
func snapCustomTile(tiles []DisplayRect, movedIdx int, nx, ny float32, snapDist float32) (float32, float32) {
	return snapCustomTileWith(tiles, movedIdx, nx, ny, snapDist, false)
}

// snapCustomTileWith snaps a dragged display tile to neighbor tiles in virtual
// pixel units and resolves overlaps.
// Inputs: current tiles, moved display index, candidate (nx, ny), snapDist, and
// allowGap (false requires edge contact; true permits free space with edge snap).
// Returns: resolved virtual (x, y) position for the moved tile.
func snapCustomTileWith(tiles []DisplayRect, movedIdx int, nx, ny float32, snapDist float32, allowGap bool) (float32, float32) {
	var moved DisplayRect
	found := false
	others := make([]DisplayRect, 0, len(tiles))
	for _, t := range tiles {
		if t.Index == movedIdx {
			moved = t
			found = true
		} else {
			others = append(others, t)
		}
	}
	if !found || len(others) == 0 {
		return nx, ny
	}
	if !allowGap {
		return nearestTouchingPos(others, moved.W, moved.H, nx, ny, snapDist)
	}
	bestDX, bestDY := snapDist+1, snapDist+1
	sx, sy := nx, ny
	for _, o := range others {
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
	// Resolve any remaining overlap with a minimal axis push-out; if pushing
	// hits another tile, fall back to the nearest non-overlapping spot.
	for _, o := range others {
		overlapX := min(sx+moved.W, o.X+o.W) - max(sx, o.X)
		overlapY := min(sy+moved.H, o.Y+o.H) - max(sy, o.Y)
		if overlapX > touchEps && overlapY > touchEps {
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
	cand := DisplayRect{X: sx, Y: sy, W: moved.W, H: moved.H}
	for _, o := range others {
		if rectsOverlap(cand, o) {
			return nearestTouchingPos(others, moved.W, moved.H, nx, ny, snapDist)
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
	picTiles := v.multiPicTiles
	screen := v.screen
	v.mu.Unlock()
	lx, ly := wx-box.X, wy-box.Y
	if len(watched) >= 2 && len(tiles) > 0 {
		if len(picTiles) > 0 {
			return hitTestDisplayLayout(picTiles, lx, ly)
		}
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
	sizeMode := v.layoutSize
	allowGap := v.allowGap
	tileRefs := slices.Clone(v.tileRefs)
	tileMismatch := v.tileMismatch
	offsets := make(map[int][2]float32, len(v.layoutOffsets))
	for k, val := range v.layoutOffsets {
		offsets[k] = val
	}
	v.mu.Unlock()
	displays = displayInfos(d)
	if mode == "" {
		mode = layoutHost
	}
	if len(tileRefs) > 0 && tileMismatch != "" {
		virt = computeProfilePaneLayout(tileRefs, displays, tileMismatch, ProfilePane{
			Displays: watched,
			Arrange:  layoutToProfileArrange(mode),
			Size:     sizeMode,
			Offsets:  offsets,
		}, allowGap)
		return displays, watched, mode, virt
	}
	virt = computeVirtualLayoutWith(displays, watched, mode, sizeMode, offsets, allowGap)
	return displays, watched, mode, virt
}

// setSingleDisplay switches the viewer back to a single host display index,
// closing any multi-display composite view and saving preferences.
func (v *viewer) setSingleDisplay(index int) {
	v.mu.Lock()
	v.watched = nil
	v.multiTiles = nil
	v.multiPicTiles = nil
	v.multiBounds = ui.Rect{}
	v.tileRefs = nil
	v.tileMismatch = ""
	v.arrangeOpen = false
	v.arrangeDragIdx = -1
	v.arrangeDragOrig = nil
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
	v.savedMulti = v.multiPrefsLocked()
	v.mu.Unlock()
	v.screen = 0
	v.bump()
	v.keepSettings()
	v.sendControl(map[string]any{"type": "displays-watch", "indices": sel})
}

// setLayoutSize updates the multi-display tile sizing mode ("original",
// "height", or "width") and persists it.
func (v *viewer) setLayoutSize(sizeMode string) {
	v.mu.Lock()
	v.layoutSize = normalizeSizeMode(sizeMode)
	v.savedMulti = v.multiPrefsLocked()
	v.mu.Unlock()
	v.bumpArrange()
	v.bump()
	v.keepSettings()
}

// setAllowGap toggles whether empty gaps are allowed between display tiles in
// this viewer and persists the preference.
func (v *viewer) setAllowGap(allow bool) {
	v.mu.Lock()
	v.allowGap = allow
	if !allow && v.layoutMode == layoutCustom && len(v.watched) >= 2 {
		infos := displayInfos(v.displays)
		closed := computeVirtualLayoutWith(infos, v.watched, layoutCustom, v.layoutSize, v.layoutOffsets, false)
		norm := make(map[int][2]float32, len(closed))
		for _, r := range closed {
			norm[r.Index] = [2]float32{r.X, r.Y}
		}
		v.layoutOffsets = norm
	}
	v.savedMulti = v.multiPrefsLocked()
	v.mu.Unlock()
	v.bumpArrange()
	v.bump()
	v.keepSettings()
}

// watchAllDisplays selects all currently advertised host displays (up to
// maxWatchDisplays) using the current or saved host OS layout.
func (v *viewer) watchAllDisplays() {
	v.mu.Lock()
	infos := displayInfos(v.displays)
	n := min(len(infos), maxWatchDisplays)
	mode := v.layoutMode
	offsets := v.layoutOffsets
	if mode == "" && v.savedMulti != nil && v.savedMulti.Sig == displayTopologySig(infos) {
		mode = v.savedMulti.Mode
		offsets = v.savedMulti.Offsets
	}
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

// applyDisplaysTopology reconciles a fresh host display list against an
// already active multi-display session.
// Returns: true if this pane stays in multi-display mode (so keepScreen skips).
// Notes: opening a device without a matching profile stays on the host's
// primary display; savedMulti is preserved as the starting arrangement for the
// Select & arrange displays card rather than auto-restored on connect.
func (v *viewer) applyDisplaysTopology(d hostDisplays) bool {
	if v.kvm || !v.hostHas(featureMultiDisplay) || len(d.List) < 2 {
		return false
	}
	infos := displayInfos(d)
	sig := displayTopologySig(infos)
	v.mu.Lock()
	watched := slices.Clone(v.watched)
	layoutSig := v.layoutSig
	v.mu.Unlock()

	if len(watched) >= 2 {
		valid := sanitizeSelection(infos, watched)
		if len(valid) < 2 {
			v.setSingleDisplay(0)
			return false
		}
		if layoutSig == "" {
			// Freshly opened profile pane pre-assigned multiple displays: send displays-watch now.
			v.mu.Lock()
			mode := v.layoutMode
			offsets := v.layoutOffsets
			v.mu.Unlock()
			v.setWatchedDisplays(valid, mode, offsets)
			return true
		}
		if layoutSig != sig {
			// Host monitor arrangement changed: reset custom offsets to host OS layout.
			v.setWatchedDisplays(valid, layoutHost, nil)
			return true
		}
		return true
	}
	return false
}

// multiPrefsLocked builds a snapshot of MultiDisplayPrefs for gui.json.
// Caller holds v.mu. Preserves savedMulti (with updated size/gap settings)
// while in single-display mode so the card's starting arrangement is kept.
func (v *viewer) multiPrefsLocked() *MultiDisplayPrefs {
	sizeMode := normalizeSizeMode(v.layoutSize)
	if len(v.watched) < 2 {
		if v.savedMulti == nil && sizeMode == sizeOriginal && !v.allowGap {
			return nil
		}
		var out MultiDisplayPrefs
		if v.savedMulti != nil {
			out = *v.savedMulti
			out.Selected = slices.Clone(v.savedMulti.Selected)
			if len(v.savedMulti.Offsets) > 0 {
				out.Offsets = make(map[int][2]float32, len(v.savedMulti.Offsets))
				for k, val := range v.savedMulti.Offsets {
					out.Offsets[k] = val
				}
			}
		}
		out.SizeMode = sizeMode
		out.AllowGap = v.allowGap
		return &out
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
		SizeMode: sizeMode,
		AllowGap: v.allowGap,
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
func (v *viewer) askKeyStream(ds *displayStream) {
	body, _ := json.Marshal(map[string]any{"type": "key-frame", "stream": ds.index})
	ds.gate.request(v.out, append([]byte{packetControl}, body...))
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
		v.askKeyStream(ds)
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
	} else if ds.shown >= 0 {
		// The old tile still borrows these planes until the next present.
		ds.nv12s[ds.shown] = nil
	}
	ds.readyAt = time.Time{}
	ds.slotNV12 = [3]bool{}
	ds.nv12Mode, ds.shown, ds.ready, ds.decoder = false, -1, -1, codecImpl{}
	ds.mu.Unlock()
	ds.whole = nil
}

// decodeStream runs the per-display decoder goroutine for one multiplexed
// display stream inside a multi-display viewer session.
func (v *viewer) decodeStream(lib *core.Lib, ds *displayStream, pool *packetPool) {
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
				ds.gate.retryStart()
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
					v.askKeyStream(ds)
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
	behind = skipConversion(behind, ds.readyAt)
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
	if !behind {
		v.pictureAt = decoded
		v.decodeFailed = false
	}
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
				mismatch := v.tileMismatch
				streams := make(map[int]*displayStream, len(v.streams))
				for k, s := range v.streams {
					streams[k] = s
				}
				picTiles := make([]DisplayRect, len(tiles))
				for i, tile := range tiles {
					picTiles[i] = tile
					if ds := streams[tile.Index]; ds != nil {
						ds.mu.Lock()
						sw, sh := ds.start.Width, ds.start.Height
						ds.mu.Unlock()
						picTiles[i] = fitTilePicture(tile, sw, sh, mismatch)
					}
				}
				v.multiPicTiles = picTiles
				v.mu.Unlock()

				for i, tile := range tiles {
					picTile := picTiles[i]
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
						if mismatch == mismatchFit && picTile != tile {
							ui.Box().Key(key+"-fitbg").Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H), style.Background(style.Hex("#141416"))).PassThrough(true)
						}
						ui.Image(bm).Key(key).Style(style.Position(style.Absolute), style.Left(picTile.X), style.Top(picTile.Y), style.Width(picTile.W), style.Height(picTile.H)).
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
				v.mu.Lock()
				picTiles := v.multiPicTiles
				v.mu.Unlock()
				if len(picTiles) == len(tiles) {
					tiles = picTiles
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

// resetToHostLayout resets the active arrangement and sizing to the host OS monitor layout.
func (v *viewer) resetToHostLayout() {
	v.mu.Lock()
	watched := slices.Clone(v.watched)
	n := len(v.displays.List)
	v.layoutSize = sizeOriginal
	v.mu.Unlock()
	if len(watched) < 2 && n >= 2 {
		watched = make([]int, min(n, maxWatchDisplays))
		for i := range watched {
			watched[i] = i
		}
	}
	v.setWatchedDisplays(watched, layoutHost, nil)
}

// arrangeControls renders the shared monitor checklist, layout preset and size
// pickers, allow-gaps switch, and interactive draggable tile preview canvas
// used by both Desktop's arrangeOverlay and Android's display arrangement sheet.
func (v *viewer) arrangeControls(compact bool) {
	c := ui.Current()
	v.ensureSigs()

	snapshot := func() (infos []DisplayInfo, activeSel []int, mode, sizeMode string, allowGap bool, offsets map[int][2]float32, dragIdx int) {
		v.mu.Lock()
		d := v.displays
		watched := slices.Clone(v.watched)
		mode = v.layoutMode
		sizeMode = normalizeSizeMode(v.layoutSize)
		allowGap = v.allowGap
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

	// 1. Monitor selection toggles + 2. Layout presets, Size mode, and Allow gaps.
	ui.Dynamic(func() {
		v.rev.Get()
		v.arrangeRev.Get()
		infos, activeSel, mode, sizeMode, allowGap, offsets, _ := snapshot()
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
					lbl += " ★ " + L.ViewerDisplayPrimary()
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

			sizeModes := []string{sizeOriginal, sizeSameHeight, sizeSameWidth}
			sizeIdx := slices.Index(sizeModes, sizeMode)
			sizeSig := ui.NewSignal(max(sizeIdx, 0))
			ui.Row().Key("arrange-size-row").Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				ui.Text(L.ViewerLayoutSize()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				ui.Segmented(sizeSig,
					L.ViewerSizeOriginal(), L.ViewerSizeHeight(), L.ViewerSizeWidth()).Key("arrange-size").
					OnChange(func() {
						v.setLayoutSize(sizeModes[sizeSig.Peek()])
					})
			})

			gapSig := ui.NewSignal(allowGap)
			ui.Row().Key("arrange-gaps-row").Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				ui.Switch(gapSig, L.ViewerAllowGaps()).Key("arrange-allow-gaps").OnChange(func() {
					v.setAllowGap(gapSig.Peek())
				})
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
	previewLayout := func(pbox ui.Size) (infos []DisplayInfo, activeSel []int, sizeMode string, allowGap bool, virt, tiles []DisplayRect, scale float32, dragIdx int) {
		var mode string
		var offsets map[int][2]float32
		infos, activeSel, mode, sizeMode, allowGap, offsets, dragIdx = snapshot()
		if len(infos) == 0 {
			return
		}
		virt = computeVirtualLayoutWith(infos, activeSel, mode, sizeMode, offsets, allowGap)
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
		infos, activeSel, sizeMode, allowGap, virt, tiles, scale, _ := previewLayout(pbox)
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
				origCopy := make(map[int][2]float32, len(curOffsets))
				for k, val := range curOffsets {
					origCopy[k] = val
				}
				v.mu.Lock()
				v.arrangeDragIdx = idx
				v.arrangeDragStart = ui.Point{X: ev.X, Y: ev.Y}
				v.arrangeTileStart = tileStart
				v.arrangeDragOrig = origCopy
				v.arrangeDragScale = scale
				v.layoutOffsets = curOffsets
				v.mu.Unlock()
				v.bumpArrange()
			}
		case ui.PointerMove:
			v.mu.Lock()
			di := v.arrangeDragIdx
			ds := v.arrangeDragStart
			ts := v.arrangeTileStart
			dScale := v.arrangeDragScale
			baseOffsets := make(map[int][2]float32, len(v.arrangeDragOrig))
			for k, val := range v.arrangeDragOrig {
				baseOffsets[k] = val
			}
			v.mu.Unlock()
			if di < 0 {
				return
			}
			if dScale <= 0 {
				dScale = scale
			}
			nx := ts[0] + (ev.X-ds.X)/dScale
			ny := ts[1] + (ev.Y-ds.Y)/dScale
			curVirt := computeVirtualLayoutWith(infos, activeSel, layoutCustom, sizeMode, baseOffsets, true)
			snap := float32(18) / dScale
			sx, sy := snapCustomTileWith(curVirt, di, nx, ny, snap, allowGap)
			baseOffsets[di] = [2]float32{sx, sy}
			norm := computeVirtualLayoutWith(infos, activeSel, layoutCustom, sizeMode, baseOffsets, allowGap)
			normMap := make(map[int][2]float32, len(norm))
			for _, r := range norm {
				normMap[r.Index] = [2]float32{r.X, r.Y}
			}
			v.mu.Lock()
			v.layoutMode = layoutCustom
			v.layoutOffsets = normMap
			v.savedMulti = v.multiPrefsLocked()
			v.mu.Unlock()
			v.bumpArrange()
		case ui.PointerRelease, ui.PointerCancel:
			v.mu.Lock()
			was := v.arrangeDragIdx >= 0
			v.arrangeDragIdx = -1
			v.arrangeDragOrig = nil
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
			infos, _, _, _, _, tiles, _, dragIdx := previewLayout(previewSize.Get())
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
					ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Text(strconv.Itoa(tile.Index+1)).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
						if info.Primary {
							ui.Text("★").Key("arrange-tile-primary-"+strconv.Itoa(tile.Index)).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Accent))
						}
					})
					if tile.W >= 72 && tile.H >= 46 {
						sub := fmt.Sprintf("%d×%d", info.Width, info.Height)
						if info.Primary && tile.W >= 115 {
							sub = L.ViewerDisplayPrimary() + " · " + sub
						}
						ui.Text(sub).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					}
				})
			}
		})
	})
}
