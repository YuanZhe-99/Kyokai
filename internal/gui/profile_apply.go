package gui

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// Independent window placement constants (logical DIPs).
const (
	profileWinMinW      = 480
	profileWinMinH      = 320
	profileWinTitleBarH = 36
	profileWinGap       = 12
	profileWinCascade   = 36
	// profileRestoreSlack absorbs ±1–2 DIP fractional-DPI rounding when
	// restoring snapped full-height or edge-aligned content rects.
	profileRestoreSlack  = 2
	profileCaptureDelay  = 250 * time.Millisecond
	profileRestoreSettle = 600 * time.Millisecond
)

// resolvedWindowPlace is the resolved logical content rect and window state
// for one independent profile window.
type resolvedWindowPlace struct {
	Rect  mygo.Rectangle
	State string
}

// profileWindowSnap is the instantaneous live geometry and state of one
// independent profile window, used by captureWindowPlaces.
type profileWindowSnap struct {
	Bounds     mygo.Rectangle
	Maximized  bool
	FullScreen bool
	Minimized  bool
	Open       bool
}

// profilePaneSpec is the resolved runtime plan for one session pane inside an
// applied DisplayProfile (either a main-window split leaf or an independent
// window).
type profilePaneSpec struct {
	InMain   bool
	WinIdx   int
	Displays []int
	Mode     string
	SizeMode string
	Offsets  map[int][2]float32
	Refs     []DisplayRef
	Mismatch string
	AllowGap bool
	Aspect   float32
}

// profileApplyPlan holds the full main-window + independent-window plan built
// from a DisplayProfile and a host's live display list.
type profileApplyPlan struct {
	ProfileID string
	MainRoot  *ProfileNode
	MainSpecs []profilePaneSpec
	WinSpecs  []profilePaneSpec
}

// profileSwitchSlot describes how one target pane spec maps onto an existing
// session (Index >= 0, Kept == true when its display set already matches) or
// requires opening a new session (ExistingIdx == -1).
type profileSwitchSlot struct {
	Spec        profilePaneSpec
	ExistingIdx int
	Kept        bool
}

// profileSwitchDiff is the pure diff between currently open sessions for a
// device and the target panes of a profile switch.
type profileSwitchDiff struct {
	Slots      []profileSwitchSlot
	CloseIdxs  []int
	KeptCount  int
	ReuseCount int
	OpenCount  int
}

// primaryDisplayIndex returns the 0-based index of the host's primary display
// (falling back to 0 when none is flagged).
func primaryDisplayIndex(d hostDisplays) int {
	for i, item := range d.List {
		if item.Primary {
			return i
		}
	}
	return 0
}

// viewerDisplaySet returns the sorted 0-based host display indices currently
// shown by v (length >= 2 in multi-display mode, length 1 in single-display).
func viewerDisplaySet(v *viewer) []int {
	v.mu.Lock()
	watched := slices.Clone(v.watched)
	cur := v.displays.Current
	listLen := len(v.displays.List)
	screen := v.screen
	v.mu.Unlock()
	if len(watched) >= 2 {
		slices.Sort(watched)
		return watched
	}
	idx := cur
	if screen > 0 && (listLen == 0 || screen <= listLen) {
		idx = screen - 1
	}
	if idx < 0 {
		idx = 0
	}
	return []int{idx}
}

// paneAspectRatio computes the bounding width/height aspect ratio of pane's
// displays under refs/real/mismatch/allowGap (defaulting to 16/9).
func paneAspectRatio(refs []DisplayRef, real []DisplayInfo, mismatch string, pane ProfilePane, allowGap bool) float32 {
	virt := computeProfilePaneLayout(refs, real, mismatch, pane, allowGap)
	w, h := unionDisplayRects(virt)
	if w <= 0 || h <= 0 {
		return 16.0 / 9.0
	}
	return min(max(w/h, 0.4), 4.0)
}

// planProfileApply builds a runtime pane/window plan for applying prof to host
// display list d. Returns ok=false when the host display count differs from
// prof's count or (when androidOnly is true) prof uses more than one pane.
func planProfileApply(prof DisplayProfile, d hostDisplays, androidOnly bool) (profileApplyPlan, bool) {
	if len(d.List) != len(prof.Displays) || len(d.List) < minProfileDisplays {
		return profileApplyPlan{}, false
	}
	if androidOnly && !profileIsSinglePane(prof) {
		return profileApplyPlan{}, false
	}
	infos := displayInfos(d)
	mismatch, _ := normalizeMismatch(prof.Mismatch)

	makeSpec := func(pane ProfilePane, inMain bool, winIdx int) profilePaneSpec {
		sel := sanitizeSelection(infos, pane.Displays)
		slices.Sort(sel)
		var offsets map[int][2]float32
		if len(pane.Offsets) > 0 {
			offsets = make(map[int][2]float32, len(pane.Offsets))
			for k, v := range pane.Offsets {
				offsets[k] = v
			}
		}
		return profilePaneSpec{
			InMain:   inMain,
			WinIdx:   winIdx,
			Displays: sel,
			Mode:     profileArrangeToLayout(pane.Arrange),
			SizeMode: normalizeSizeMode(pane.Size),
			Offsets:  offsets,
			Refs:     slices.Clone(prof.Displays),
			Mismatch: mismatch,
			AllowGap: prof.AllowGap,
			Aspect:   paneAspectRatio(prof.Displays, infos, mismatch, pane, prof.AllowGap),
		}
	}

	plan := profileApplyPlan{
		ProfileID: prof.ID,
		MainRoot:  cloneProfileNode(prof.Main),
	}
	for _, leaf := range profileMainLeaves(prof.Main) {
		plan.MainSpecs = append(plan.MainSpecs, makeSpec(*leaf.pane, true, -1))
	}
	for i, w := range prof.Windows {
		plan.WinSpecs = append(plan.WinSpecs, makeSpec(w.Pane, false, i))
	}
	return plan, len(plan.MainSpecs)+len(plan.WinSpecs) > 0
}

// planPrimaryOnly builds a single main-window pane plan showing only the host's
// primary display ("None (primary display only)").
func planPrimaryOnly(d hostDisplays) profileApplyPlan {
	prim := primaryDisplayIndex(d)
	spec := profilePaneSpec{
		InMain:   true,
		WinIdx:   -1,
		Displays: []int{prim},
		Mode:     layoutHost,
		SizeMode: sizeOriginal,
		Aspect:   16.0 / 9.0,
	}
	return profileApplyPlan{
		MainRoot:  &ProfileNode{Pane: &ProfilePane{Displays: []int{prim}}},
		MainSpecs: []profilePaneSpec{spec},
	}
}

// diffProfileSwitch computes the minimal session transition from currentSets
// (one sorted display set per existing session) to targetSpecs.
// Pass 1 keeps every existing session whose display set matches a target pane
// verbatim (never reconnecting it). Pass 2 reuses remaining open sessions by
// switching their displays in place. Excess sessions are returned in CloseIdxs,
// and remaining target panes have ExistingIdx == -1 (open new session).
func diffProfileSwitch(currentSets [][]int, currentInMain []bool, targetSpecs []profilePaneSpec) profileSwitchDiff {
	used := make([]bool, len(currentSets))
	slots := make([]profileSwitchSlot, len(targetSpecs))
	for i, spec := range targetSpecs {
		slots[i] = profileSwitchSlot{Spec: spec, ExistingIdx: -1}
	}
	diff := profileSwitchDiff{Slots: slots}

	// Pass 1: exact display-set match -> kept untouched (preferring same window kind).
	for i, spec := range targetSpecs {
		best := -1
		for j, cur := range currentSets {
			if used[j] || !slices.Equal(cur, spec.Displays) {
				continue
			}
			best = j
			if j < len(currentInMain) && currentInMain[j] == spec.InMain {
				break
			}
		}
		if best >= 0 {
			used[best] = true
			diff.Slots[i].ExistingIdx = best
			diff.Slots[i].Kept = true
			diff.KeptCount++
		}
	}

	// Pass 2: reuse remaining open sessions in place (preferring same window kind).
	for i, spec := range targetSpecs {
		if diff.Slots[i].ExistingIdx >= 0 {
			continue
		}
		best := -1
		for j := range currentSets {
			if used[j] {
				continue
			}
			best = j
			if j < len(currentInMain) && currentInMain[j] == spec.InMain {
				break
			}
		}
		if best >= 0 {
			used[best] = true
			diff.Slots[i].ExistingIdx = best
			diff.ReuseCount++
		} else {
			diff.OpenCount++
		}
	}

	for j, ok := range used {
		if !ok {
			diff.CloseIdxs = append(diff.CloseIdxs, j)
		}
	}
	return diff
}

// ---- Small-window placement geometry ("Beside" vs "Where they were last time")

// controllerScreensSig builds a deterministic signature of the controller's
// connected display set (count, stable display labels/IDs, primary flags)
// while intentionally excluding resolution and DPI scale factor so resolution
// or DPI changes keep relative window places valid while adding or removing a
// display invalidates the snapshot.
func controllerScreensSig(displays []mygo.Display) string {
	return controllerScreensSigFor(runtime.GOOS, displays)
}

// controllerScreensSigFor builds controllerScreensSig for a specific GOOS.
// Notes: Windows sets Display.ID to a transient HMONITOR handle that changes
// across reboots and sleep/wake, so Windows keys by stable device label
// (\\.\DISPLAY1, ...). Linux sets Display.ID to the slice index, so Linux also
// keys by label. macOS uses stable CGDirectDisplayID.
func controllerScreensSigFor(goos string, displays []mygo.Display) string {
	var b strings.Builder
	fmt.Fprintf(&b, "n=%d", len(displays))
	for i, d := range displays {
		b.WriteByte('|')
		switch goos {
		case "windows":
			if d.Label != "" {
				fmt.Fprintf(&b, "i=%d:%s", i, d.Label)
			} else if d.ID != 0 {
				fmt.Fprintf(&b, "id=%d", d.ID)
			} else {
				fmt.Fprintf(&b, "i=%d:", i)
			}
		case "linux":
			fmt.Fprintf(&b, "i=%d:%s", i, d.Label)
		default:
			if d.ID != 0 {
				fmt.Fprintf(&b, "id=%d", d.ID)
			} else {
				fmt.Fprintf(&b, "i=%d:%s", i, d.Label)
			}
		}
		if d.Primary {
			b.WriteString(":P")
		}
	}
	return b.String()
}

// displayWorkArea returns d's logical WorkArea, falling back to Bounds when
// WorkArea is empty.
func displayWorkArea(d mygo.Display) mygo.Rectangle {
	if d.WorkArea.Width > 0 && d.WorkArea.Height > 0 {
		return d.WorkArea
	}
	return d.Bounds
}

// rectOverlapArea returns the intersection area in DIP^2 of two rectangles.
func rectOverlapArea(a, b mygo.Rectangle) int64 {
	ix := min(a.X+a.Width, b.X+b.Width) - max(a.X, b.X)
	iy := min(a.Y+a.Height, b.Y+b.Height) - max(a.Y, b.Y)
	if ix <= 0 || iy <= 0 {
		return 0
	}
	return int64(ix) * int64(iy)
}

// relativeFromWindowBounds converts a logical-DIP window rectangle into a
// RelativeWindowRect expressed as fractions of the work area of the controller
// display it occupies most (or nearest to its center).
func relativeFromWindowBounds(r mygo.Rectangle, displays []mygo.Display) (RelativeWindowRect, bool) {
	if r.Width <= 0 || r.Height <= 0 || len(displays) == 0 {
		return RelativeWindowRect{}, false
	}
	bestIdx := -1
	var bestArea int64
	for i, d := range displays {
		wa := displayWorkArea(d)
		if wa.Width <= 0 || wa.Height <= 0 {
			continue
		}
		if area := rectOverlapArea(r, wa); area > bestArea {
			bestArea = area
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		cx, cy := r.X+r.Width/2, r.Y+r.Height/2
		bestDist := int64(math.MaxInt64)
		for i, d := range displays {
			wa := displayWorkArea(d)
			if wa.Width <= 0 || wa.Height <= 0 {
				continue
			}
			dx := int64(cx - (wa.X + wa.Width/2))
			dy := int64(cy - (wa.Y + wa.Height/2))
			if d2 := dx*dx + dy*dy; d2 < bestDist {
				bestDist = d2
				bestIdx = i
			}
		}
	}
	if bestIdx < 0 {
		return RelativeWindowRect{}, false
	}
	wa := displayWorkArea(displays[bestIdx])
	return RelativeWindowRect{
		Screen: bestIdx,
		X:      float32(r.X-wa.X) / float32(wa.Width),
		Y:      float32(r.Y-wa.Y) / float32(wa.Height),
		W:      float32(r.Width) / float32(wa.Width),
		H:      float32(r.Height) / float32(wa.Height),
	}, true
}

// resolveRestoredWindowPlace converts a saved RelativeWindowRect back into
// logical content-area bounds and target window state on the current
// controller displays.
// Notes: partial overhang off a display is allowed for normal windows as long
// as the window fits its target display's work area (within fractional-DPI
// rounding slack) and its entire title bar stays inside at least one display's
// work area. Maximized and fullscreen states restore onto rel.Screen with their
// normal restore rect clamped inside that display's work area.
func resolveRestoredWindowPlace(rel RelativeWindowRect, displays []mygo.Display, minW, minH, titleBarH int) (resolvedWindowPlace, bool) {
	if rel.Screen < 0 || rel.Screen >= len(displays) {
		return resolvedWindowPlace{}, false
	}
	wa := displayWorkArea(displays[rel.Screen])
	if wa.Width <= 0 || wa.Height <= 0 {
		return resolvedWindowPlace{}, false
	}
	if rel.State == windowStateMaximized || rel.State == windowStateFullScreen {
		w := min(max(int(math.Round(float64(rel.W)*float64(wa.Width))), minW), max(wa.Width, minW))
		h := min(max(int(math.Round(float64(rel.H)*float64(wa.Height))), minH), max(wa.Height, minH))
		x := min(max(wa.X+int(math.Round(float64(rel.X)*float64(wa.Width))), wa.X), max(wa.X, wa.X+wa.Width-w))
		y := min(max(wa.Y+int(math.Round(float64(rel.Y)*float64(wa.Height))), wa.Y), max(wa.Y, wa.Y+wa.Height-h))
		return resolvedWindowPlace{
			Rect:  mygo.Rectangle{X: x, Y: y, Width: w, Height: h},
			State: rel.State,
		}, true
	}
	w := max(int(math.Round(float64(rel.W)*float64(wa.Width))), minW)
	h := max(int(math.Round(float64(rel.H)*float64(wa.Height))), minH)
	if w > wa.Width && w <= wa.Width+profileRestoreSlack {
		w = wa.Width
	}
	if h > wa.Height && h <= wa.Height+profileRestoreSlack {
		h = wa.Height
	}
	if w > wa.Width || h > wa.Height {
		return resolvedWindowPlace{}, false
	}
	x := wa.X + int(math.Round(float64(rel.X)*float64(wa.Width)))
	y := wa.Y + int(math.Round(float64(rel.Y)*float64(wa.Height)))
	titleOK := false
	for _, d := range displays {
		dw := displayWorkArea(d)
		if dw.Width <= 0 || dw.Height <= 0 {
			continue
		}
		if x >= dw.X-profileRestoreSlack && x+w <= dw.X+dw.Width+profileRestoreSlack &&
			y >= dw.Y-profileRestoreSlack && y+titleBarH <= dw.Y+dw.Height+profileRestoreSlack {
			x = min(max(x, dw.X), max(dw.X, dw.X+dw.Width-w))
			y = min(max(y, dw.Y), max(dw.Y, dw.Y+dw.Height-titleBarH))
			titleOK = true
			break
		}
	}
	if !titleOK {
		return resolvedWindowPlace{}, false
	}
	return resolvedWindowPlace{
		Rect:  mygo.Rectangle{X: x, Y: y, Width: w, Height: h},
		State: windowStateNormal,
	}, true
}

// resolveRestoredWindowBounds converts a saved RelativeWindowRect back into
// logical screen bounds on the current controller displays.
func resolveRestoredWindowBounds(rel RelativeWindowRect, displays []mygo.Display, minW, minH, titleBarH int) (mygo.Rectangle, bool) {
	p, ok := resolveRestoredWindowPlace(rel, displays, minW, minH, titleBarH)
	return p.Rect, ok
}

// computeBesideMainBounds chooses a default position and aspect-matched size
// beside the main window (to its right if room exists, else left, else
// cascaded inside the main display's work area).
func computeBesideMainBounds(mainRect mygo.Rectangle, displays []mygo.Display, winIdx int, aspect float32, minW, minH int) mygo.Rectangle {
	if aspect <= 0 {
		aspect = 16.0 / 9.0
	}
	wa := mygo.Rectangle{X: 0, Y: 0, Width: 1440, Height: 900}
	if len(displays) > 0 {
		best := displays[0]
		if mainRect.Width > 0 && mainRect.Height > 0 {
			var bestArea int64
			for _, d := range displays {
				if a := rectOverlapArea(mainRect, displayWorkArea(d)); a > bestArea {
					bestArea = a
					best = d
				}
			}
		} else {
			for _, d := range displays {
				if d.Primary {
					best = d
					break
				}
			}
		}
		wa = displayWorkArea(best)
	}
	// Size window to its pane's aspect ratio within comfortable bounds.
	targetH := int(float32(wa.Height) * 0.62)
	if mainRect.Height >= minH {
		targetH = min(mainRect.Height, int(float32(wa.Height)*0.82))
	}
	targetW := int(math.Round(float64(float32(targetH) * aspect)))
	maxW := max(int(float32(wa.Width)*0.80), minW)
	maxH := max(int(float32(wa.Height)*0.82), minH)
	if targetW > maxW {
		targetW = maxW
		targetH = int(math.Round(float64(float32(targetW) / aspect)))
	}
	if targetH > maxH {
		targetH = maxH
		targetW = int(math.Round(float64(float32(targetH) * aspect)))
	}
	w := min(max(targetW, minW), max(wa.Width, minW))
	h := min(max(targetH, minH), max(wa.Height, minH))

	// Place right of main window if it fits, else left, else cascaded inside work area.
	x := wa.X + (wa.Width-w)/2 + winIdx*profileWinCascade
	y := wa.Y + (wa.Height-h)/2 + winIdx*profileWinCascade
	if mainRect.Width > 0 && mainRect.Height > 0 {
		rightX := mainRect.X + mainRect.Width + profileWinGap + winIdx*profileWinCascade
		leftX := mainRect.X - profileWinGap - w - winIdx*profileWinCascade
		candY := min(max(mainRect.Y+winIdx*profileWinCascade, wa.Y), max(wa.Y, wa.Y+wa.Height-h))
		switch {
		case rightX+w <= wa.X+wa.Width:
			x, y = rightX, candY
		case leftX >= wa.X:
			x, y = leftX, candY
		default:
			x = min(max(mainRect.X+profileWinCascade*(winIdx+1), wa.X), max(wa.X, wa.X+wa.Width-w))
			y = candY
		}
	}
	x = min(max(x, wa.X), max(wa.X, wa.X+wa.Width-w))
	y = min(max(y, wa.Y), max(wa.Y, wa.Y+wa.Height-h))
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

// resolveProfileWindowPlaces computes target content bounds and window states
// for every independent window in prof. When WindowPlaces is "last" and
// LastPlaces is present, it restores relative bounds and maximized/fullscreen
// states if the controller screens signature matches and every window is valid;
// otherwise it falls back to Beside the main window and reports fellBack=true.
func resolveProfileWindowPlaces(prof DisplayProfile, aspects []float32, mainRect mygo.Rectangle, displays []mygo.Display) (places []resolvedWindowPlace, fellBack bool) {
	n := len(aspects)
	if n == 0 {
		return nil, false
	}
	besideAll := func() []resolvedWindowPlace {
		out := make([]resolvedWindowPlace, n)
		for i, asp := range aspects {
			out[i] = resolvedWindowPlace{
				Rect:  computeBesideMainBounds(mainRect, displays, i, asp, profileWinMinW, profileWinMinH),
				State: windowStateNormal,
			}
		}
		return out
	}
	if prof.WindowPlaces != windowPlacesLast || prof.LastPlaces == nil {
		return besideAll(), false
	}
	if len(displays) == 0 || prof.LastPlaces.Screens != controllerScreensSig(displays) || len(prof.LastPlaces.Windows) != n {
		return besideAll(), true
	}
	out := make([]resolvedWindowPlace, n)
	for i, rel := range prof.LastPlaces.Windows {
		p, ok := resolveRestoredWindowPlace(rel, displays, profileWinMinW, profileWinMinH, profileWinTitleBarH)
		if !ok {
			return besideAll(), true
		}
		out[i] = p
	}
	return out, false
}

// resolveProfileWindowBounds computes target bounds for every independent
// window in prof.
func resolveProfileWindowBounds(prof DisplayProfile, aspects []float32, mainRect mygo.Rectangle, displays []mygo.Display) (rects []mygo.Rectangle, fellBack bool) {
	places, fb := resolveProfileWindowPlaces(prof, aspects, mainRect, displays)
	if len(places) == 0 {
		return nil, fb
	}
	out := make([]mygo.Rectangle, len(places))
	for i, p := range places {
		out[i] = p.Rect
	}
	return out, fb
}

// captureWindowPlaces snapshots relative window places and states ONLY when
// every expected window is open.
// Notes: FullScreen is checked before Maximized because Windows leaves
// WS_MAXIMIZE set when fullscreening a maximized window. Minimized windows
// preserve their prior entry rather than recording Windows' (-32000,-32000)
// parked bounds. Maximized and fullscreen windows preserve their prior normal
// bounds (or synthesize a centered default normal rect) on their current
// display.
func captureWindowPlaces(snaps []profileWindowSnap, prev []RelativeWindowRect, expected int, displays []mygo.Display) (*ProfileWindowPlaces, bool) {
	if expected <= 0 || len(snaps) != expected || len(displays) == 0 {
		return nil, false
	}
	rels := make([]RelativeWindowRect, expected)
	for i := range expected {
		sn := snaps[i]
		if !sn.Open {
			return nil, false
		}
		var prevRel RelativeWindowRect
		hasPrev := i < len(prev) && finite32(prev[i].X) && finite32(prev[i].Y) && finite32(prev[i].W) && finite32(prev[i].H) && prev[i].W > 0 && prev[i].H > 0
		if hasPrev {
			prevRel = prev[i]
		}
		if sn.Minimized {
			if !hasPrev {
				return nil, false
			}
			rels[i] = prevRel
			continue
		}
		if sn.FullScreen || sn.Maximized {
			curRel, ok := relativeFromWindowBounds(sn.Bounds, displays)
			if !ok {
				if !hasPrev {
					return nil, false
				}
				curRel = prevRel
			}
			normal := RelativeWindowRect{X: 0.15, Y: 0.125, W: 0.70, H: 0.75}
			if hasPrev && prevRel.W <= 1.0 && prevRel.H <= 1.0 {
				normal = prevRel
			}
			normal.Screen = curRel.Screen
			if sn.FullScreen {
				normal.State = windowStateFullScreen
			} else {
				normal.State = windowStateMaximized
			}
			rels[i] = normal
			continue
		}
		rel, ok := relativeFromWindowBounds(sn.Bounds, displays)
		if !ok {
			return nil, false
		}
		rel.State = windowStateNormal
		rels[i] = rel
	}
	return &ProfileWindowPlaces{
		Screens: controllerScreensSig(displays),
		Windows: rels,
	}, true
}

// captureWindowPlacesFromBounds snapshots relative window places ONLY when
// every expected window is open (len(bounds) == expected and all valid).
func captureWindowPlacesFromBounds(bounds []mygo.Rectangle, openFlags []bool, expected int, displays []mygo.Display) (*ProfileWindowPlaces, bool) {
	if len(bounds) != expected || len(openFlags) != expected {
		return nil, false
	}
	snaps := make([]profileWindowSnap, expected)
	for i := range expected {
		snaps[i] = profileWindowSnap{Bounds: bounds[i], Open: openFlags[i]}
	}
	return captureWindowPlaces(snaps, nil, expected, displays)
}

// ---- Runtime application, switching, and menu builders ----------------------

// activeProfileID returns the profile ID currently applied to device, or "".
func (a *App) activeProfileID(device string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.activeProfiles[device]
}

// setActiveProfileID records the profile ID currently active on device.
func (a *App) setActiveProfileID(device, id string) {
	a.mu.Lock()
	if a.activeProfiles == nil {
		a.activeProfiles = map[string]string{}
	}
	if id == "" {
		delete(a.activeProfiles, device)
	} else {
		a.activeProfiles[device] = id
	}
	a.mu.Unlock()
	a.bumpUI()
}

// maybeApplyDefaultProfile runs once when a newly opened primary desktop
// session receives its first hostDisplays list: if the device has a default
// profile whose display count matches, it applies that profile; if the count
// differs, it keeps the primary display only and shows a toast explaining why.
// Returns: true if a profile was applied (taking over display setup).
func (v *viewer) maybeApplyDefaultProfile(d hostDisplays) bool {
	if v.app == nil || v.kvm || !v.hostHas(featureMultiDisplay) || v.n != 0 {
		return false
	}
	v.mu.Lock()
	if v.profileChecked {
		v.mu.Unlock()
		return false
	}
	v.profileChecked = true
	v.mu.Unlock()

	// Only apply automatically on the device's first open desktop session.
	if len(v.app.desktops(v.device)) != 1 {
		return false
	}
	vp, ok := v.app.viewerPrefs(v.prefsKey())
	if !ok || vp.Profile == "" {
		return false
	}
	prof, found := v.app.profileByID(vp.Profile)
	if !found {
		return false
	}
	if len(d.List) != len(prof.Displays) {
		v.app.update(func() {
			v.app.setToast(L.ProfilesCountMismatch(
				strconv.Itoa(len(d.List)),
				strconv.Itoa(len(prof.Displays)),
				prof.Name,
			), false)
		})
		return false
	}
	android := runtime.GOOS == "android" || v.app.mobile != nil
	if android && !profileIsSinglePane(prof) {
		return false
	}
	return v.app.applyProfileToDevice(v.device, &prof, d)
}

// configureForPaneSpec updates v's display selection, multi-display layout,
// and reference mismatch policy to match spec without reconnecting v.
func (v *viewer) configureForPaneSpec(spec profilePaneSpec, kept bool, d hostDisplays) {
	v.mu.Lock()
	v.profileChecked = true
	v.tileRefs = slices.Clone(spec.Refs)
	v.tileMismatch = spec.Mismatch
	v.layoutSize = spec.SizeMode
	v.allowGap = spec.AllowGap
	if len(v.displays.List) == 0 && len(d.List) > 0 {
		v.displays = d
	}
	pumping := v.pumping
	v.mu.Unlock()

	if len(spec.Displays) <= 1 {
		idx := 0
		if len(spec.Displays) == 1 {
			idx = spec.Displays[0]
		}
		if !kept {
			if pumping {
				v.setSingleDisplay(idx)
			} else {
				v.mu.Lock()
				v.watched = nil
				v.multiTiles = nil
				v.multiBounds = ui.Rect{}
				v.streams = nil
				v.mu.Unlock()
				v.screen = idx + 1
				v.bump()
			}
		} else {
			v.bump()
		}
		return
	}

	// Multi-display pane (2+ displays).
	if pumping {
		if kept {
			// Already watching exact same displays: update layout/size/gap/offsets without resending watch.
			v.mu.Lock()
			v.layoutMode = spec.Mode
			if len(spec.Offsets) > 0 {
				cp := make(map[int][2]float32, len(spec.Offsets))
				for k, val := range spec.Offsets {
					cp[k] = val
				}
				v.layoutOffsets = cp
			} else if spec.Mode != layoutCustom {
				v.layoutOffsets = nil
			}
			v.mu.Unlock()
			v.bump()
			v.bumpArrange()
		} else {
			v.setWatchedDisplays(spec.Displays, spec.Mode, spec.Offsets)
		}
		return
	}
	// Newly opened session not yet pumping: pre-populate watched so
	// applyDisplaysTopology sends displays-watch on first packetDisplays.
	v.mu.Lock()
	v.watched = slices.Clone(spec.Displays)
	v.layoutMode = spec.Mode
	v.layoutSig = "" // signals applyDisplaysTopology to send displays-watch
	if len(spec.Offsets) > 0 {
		cp := make(map[int][2]float32, len(spec.Offsets))
		for k, val := range spec.Offsets {
			cp[k] = val
		}
		v.layoutOffsets = cp
	}
	v.mu.Unlock()
	v.screen = 0
}

// applyProfileToDevice reconciles device's open desktop panes and windows to
// match prof (or primary-display-only when prof == nil), keeping matching
// sessions connected without reconnecting them.
// Notes: call on the main thread.
func (a *App) applyProfileToDevice(device string, prof *DisplayProfile, d hostDisplays) bool {
	return a.applyProfileToDeviceMode(device, prof, d, runtime.GOOS == "android" || a.mobile != nil)
}

// applyProfileToDeviceMode implements applyProfileToDevice with an explicit
// android flag so single-pane Android behavior is testable on desktop hosts.
func (a *App) applyProfileToDeviceMode(device string, prof *DisplayProfile, d hostDisplays, android bool) bool {
	var plan profileApplyPlan
	if prof == nil {
		plan = planPrimaryOnly(d)
	} else {
		var ok bool
		plan, ok = planProfileApply(*prof, d, android)
		if !ok {
			return false
		}
	}

	existing := a.desktops(device)
	slices.SortFunc(existing, func(x, y *viewer) int { return x.n - y.n })
	currentSets := make([][]int, len(existing))
	currentInMain := make([]bool, len(existing))
	var address string
	for i, v := range existing {
		currentSets[i] = viewerDisplaySet(v)
		w := v.home.Load()
		currentInMain[i] = w == nil || w.main
		if address == "" {
			v.mu.Lock()
			address = v.address
			v.mu.Unlock()
		}
	}

	targetSpecs := make([]profilePaneSpec, 0, len(plan.MainSpecs)+len(plan.WinSpecs))
	targetSpecs = append(targetSpecs, plan.MainSpecs...)
	targetSpecs = append(targetSpecs, plan.WinSpecs...)

	diff := diffProfileSwitch(currentSets, currentInMain, targetSpecs)

	// On Android there is only a single viewer tab (no split tree or separate windows).
	if android {
		if len(diff.Slots) == 0 || len(existing) == 0 {
			return false
		}
		slot := diff.Slots[0]
		v := existing[0]
		v.configureForPaneSpec(slot.Spec, slot.Kept, d)
		a.setActiveProfileID(device, plan.ProfileID)
		return true
	}

	// Flush and detach any previous small-window group tracking before modifying
	// or closing windows so the outgoing profile keeps its final geometry.
	a.mu.Lock()
	oldGrp := a.profileWinGroups[device]
	a.mu.Unlock()
	if oldGrp != nil {
		a.captureProfileWindowPlaces(oldGrp, true)
		a.detachProfileWindowGroup(device, oldGrp)
	}

	// 1. Close excess sessions no longer needed.
	for _, ci := range diff.CloseIdxs {
		v := existing[ci]
		if w := v.home.Load(); w != nil {
			w.remove(v)
		}
		v.disconnect()
	}

	// 2. Resolve/allocate a *viewer for every target slot.
	nextDesktopN := func() int {
		n := 2
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.viewers[desktopKey(device, 0)] == nil {
			return 0
		}
		for a.viewers[desktopKey(device, n)] != nil {
			n++
		}
		return n
	}

	slotViewers := make([]*viewer, len(diff.Slots))
	needRedial := make([]*viewer, 0, diff.OpenCount)
	for i, slot := range diff.Slots {
		var v *viewer
		if slot.ExistingIdx >= 0 {
			v = existing[slot.ExistingIdx]
		} else {
			n := nextDesktopN()
			v = a.newViewer(device, a.recentAbout(device), desktopWant, false, n)
			v.address = address
			needRedial = append(needRedial, v)
		}
		v.configureForPaneSpec(slot.Spec, slot.Kept, d)
		slotViewers[i] = v
	}

	mainViewers := slotViewers[:len(plan.MainSpecs)]
	winViewers := slotViewers[len(plan.MainSpecs):]

	// 3. Assemble main-window group (or remove device viewers from main when Main == nil).
	if a.main != nil {
		// First remove any winViewers that currently live in a.main (without disconnecting!).
		for _, v := range winViewers {
			if w := v.home.Load(); w == a.main {
				a.main.remove(v)
			}
		}
		if len(mainViewers) > 0 && plan.MainRoot != nil {
			// Detach any mainViewers currently in separate windows.
			for _, v := range mainViewers {
				if w := v.home.Load(); w != nil && w != a.main {
					w.remove(v)
				}
			}
			a.main.applyProfileMainGroup(plan.MainRoot, mainViewers)
		}
	}

	// 4. Assemble and position independent windows ("windows of their own").
	if len(winViewers) > 0 {
		var mainBounds mygo.Rectangle
		if a.main != nil && a.main.win != nil {
			mainBounds = a.main.win.ContentBounds()
		}
		var controllerDisplays []mygo.Display
		if !a.syncLater {
			controllerDisplays = mygo.Screen.Displays()
		}
		aspects := make([]float32, len(plan.WinSpecs))
		for i, sp := range plan.WinSpecs {
			aspects[i] = sp.Aspect
		}
		var places []resolvedWindowPlace
		var fellBack bool
		if prof != nil {
			places, fellBack = resolveProfileWindowPlaces(*prof, aspects, mainBounds, controllerDisplays)
		}

		winList := make([]*viewerWindow, len(winViewers))
		restoringState := false
		for i, v := range winViewers {
			vw := v.home.Load()
			isNew := vw == nil || vw.main
			if isNew {
				vw = a.newViewerWindow()
			}
			winList[i] = vw
			if i < len(places) && vw.win != nil {
				if places[i].State != windowStateNormal {
					restoringState = true
				}
				if isNew {
					applyNewWindowPlace(vw, v, places[i])
				} else {
					applyReusedWindowPlace(vw.win, places[i])
				}
			} else if isNew {
				vw.add(v)
			}
		}
		if fellBack {
			a.update(func() {
				a.setToast(L.ProfilesFallbackPlaces(), false)
			})
		}
		if prof != nil {
			var seed []RelativeWindowRect
			if !fellBack && prof.LastPlaces != nil && len(prof.LastPlaces.Windows) == len(winList) {
				seed = slices.Clone(prof.LastPlaces.Windows)
			}
			a.bindProfileWindowGroup(device, prof.ID, winList, seed, restoringState)
		}
	}

	// 5. Start any newly opened sessions.
	for _, nv := range needRedial {
		nv.redial("", false)
	}
	a.setActiveProfileID(device, plan.ProfileID)
	return true
}

// buildSplitFromProfileNode converts a validated ProfileNode split tree and
// leaf viewers slice into a live viewerWindow *pane tree.
func buildSplitFromProfileNode(node *ProfileNode, viewers []*viewer, cursor *int) *pane {
	if node == nil {
		return nil
	}
	if node.Pane != nil {
		if *cursor >= len(viewers) {
			return nil
		}
		v := viewers[*cursor]
		*cursor++
		return &pane{tab: v}
	}
	r := node.Ratio * 100
	if r < 10 || r > 90 {
		r = 50
	}
	return &pane{
		across: node.Split == profileSplitRow,
		ratio:  r,
		first:  buildSplitFromProfileNode(node.A, viewers, cursor),
		second: buildSplitFromProfileNode(node.B, viewers, cursor),
	}
}

// applyProfileMainGroup puts viewers into vw as a single split group matching
// root, showing and focusing the first viewer.
func (vw *viewerWindow) applyProfileMainGroup(root *ProfileNode, viewers []*viewer) {
	if len(viewers) == 0 || root == nil {
		return
	}
	if vw.main && vw.win == nil && !vw.app.syncLater {
		vw.app.mainWindow()
	}
	vw.mu.Lock()
	prev := vw.shown()
	for _, v := range viewers {
		if !slices.Contains(vw.tabs, tab(v)) {
			vw.tabs = append(vw.tabs, v)
		}
		if g := vw.groupOf(v); g != nil {
			vw.leaveGroupLocked(g, v)
		}
	}
	cursor := 0
	tree := buildSplitFromProfileNode(root, viewers, &cursor)
	g := &group{split: split{root: tree, focus: viewers[0]}}
	vw.groups = append(vw.groups, g)
	vw.cur = g
	vw.mu.Unlock()

	if prev != nil && prev != tab(viewers[0]) {
		prev.endGrab()
	}
	for _, v := range viewers {
		v.setTabWindow(vw)
	}
	vw.bump()
	vw.retitle()
	vw.fitLater()
	vw.app.syncFront()
}

// applyNewWindowPlace configures a newly created hidden independent window's
// content bounds and state around vw.add(v) (Show + Focus) with platform-safe
// ordering: normal and maximized windows set content bounds (and Maximize)
// before Show to avoid flashing; fullscreen sets normal bounds, Shows first,
// then enters fullscreen (avoiding Windows saving SW_HIDE and macOS requiring
// an ordered-on-screen window for toggleFullScreen:).
func applyNewWindowPlace(vw *viewerWindow, v *viewer, p resolvedWindowPlace) {
	win := vw.win
	win.SetContentBounds(p.Rect)
	if p.State == windowStateMaximized {
		win.Maximize()
	}
	vw.add(v)
	if p.State == windowStateFullScreen {
		if runtime.GOOS == "darwin" {
			win.Update(func() { win.SetFullScreen(true) })
		} else {
			win.SetFullScreen(true)
		}
	}
}

// applyReusedWindowPlace transitions an already-visible independent window to
// target content bounds and state, cleanly leaving fullscreen or maximized
// states before applying SetContentBounds.
func applyReusedWindowPlace(win *mygo.Window, p resolvedWindowPlace) {
	finish := func() {
		if win.IsMaximized() {
			win.Unmaximize()
		}
		win.SetContentBounds(p.Rect)
		switch p.State {
		case windowStateMaximized:
			win.Maximize()
		case windowStateFullScreen:
			if runtime.GOOS == "darwin" {
				win.Update(func() { win.SetFullScreen(true) })
			} else {
				win.SetFullScreen(true)
			}
		}
	}
	if win.IsFullScreen() {
		if runtime.GOOS == "darwin" {
			var off func()
			off = win.OnLeaveFullScreen(func() {
				if off != nil {
					off()
				}
				win.Update(finish)
			})
			win.SetFullScreen(false)
			return
		}
		win.SetFullScreen(false)
	}
	finish()
}

// detachProfileWindowGroup unsubscribes grp's listeners and stops any pending
// debounce timer.
func (a *App) detachProfileWindowGroup(device string, grp *profileWindowGroup) {
	if grp == nil {
		return
	}
	a.mu.Lock()
	if a.profileWinGroups[device] == grp {
		delete(a.profileWinGroups, device)
	}
	a.mu.Unlock()
	grp.mu.Lock()
	grp.detached = true
	if grp.timer != nil {
		grp.timer.Stop()
		grp.timer = nil
	}
	offs := grp.offs
	grp.offs = nil
	grp.mu.Unlock()
	for _, off := range offs {
		off()
	}
}

// bindProfileWindowGroup registers independent windows belonging to profileID
// on device and listens for moves, resizes, maximize/fullscreen transitions,
// and close flushes so LastPlaces is saved ONLY while every window of the
// profile remains open.
func (a *App) bindProfileWindowGroup(device, profileID string, windows []*viewerWindow, seed []RelativeWindowRect, restoringState bool) {
	if len(windows) == 0 || profileID == "" {
		return
	}
	grp := &profileWindowGroup{
		device:    device,
		profileID: profileID,
		windows:   slices.Clone(windows),
		last:      slices.Clone(seed),
	}
	if restoringState {
		grp.settleUntil = time.Now().Add(profileRestoreSettle)
	}
	a.mu.Lock()
	if a.profileWinGroups == nil {
		a.profileWinGroups = map[string]*profileWindowGroup{}
	}
	prev := a.profileWinGroups[device]
	a.profileWinGroups[device] = grp
	a.mu.Unlock()
	if prev != nil {
		a.detachProfileWindowGroup(device, prev)
	}

	scheduleCapture := func() {
		grp.mu.Lock()
		if grp.detached {
			grp.mu.Unlock()
			return
		}
		if grp.timer != nil {
			grp.timer.Stop()
		}
		grp.timer = time.AfterFunc(profileCaptureDelay, func() {
			a.later(func() {
				a.captureProfileWindowPlaces(grp, false)
			})
		})
		grp.mu.Unlock()
	}
	recordNow := func() {
		a.captureProfileWindowPlaces(grp, false)
	}
	flushOnClose := func(*mygo.CloseEvent) {
		a.captureProfileWindowPlaces(grp, true)
	}
	var offs []func()
	for _, vw := range windows {
		if vw != nil && vw.win != nil {
			offs = append(offs,
				vw.win.OnMove(scheduleCapture),
				vw.win.OnResize(scheduleCapture),
				vw.win.OnMaximize(recordNow),
				vw.win.OnUnmaximize(recordNow),
				vw.win.OnEnterFullScreen(recordNow),
				vw.win.OnLeaveFullScreen(recordNow),
				vw.win.OnClose(flushOnClose),
			)
		}
	}
	a.mu.Lock()
	active := a.profileWinGroups[device] == grp
	a.mu.Unlock()
	grp.mu.Lock()
	if active && !grp.detached {
		grp.offs = offs
		offs = nil
	}
	grp.mu.Unlock()
	for _, off := range offs {
		off()
	}
}

// captureProfileWindowPlaces updates grp's profile's LastPlaces snapshot when
// WindowPlaces is "last" AND all windows in grp are still open.
func (a *App) captureProfileWindowPlaces(grp *profileWindowGroup, force bool) {
	if grp == nil || len(grp.windows) == 0 {
		return
	}
	grp.mu.Lock()
	if grp.detached {
		grp.mu.Unlock()
		return
	}
	if !force && !grp.settleUntil.IsZero() && time.Now().Before(grp.settleUntil) {
		grp.mu.Unlock()
		return
	}
	if force && grp.timer != nil {
		grp.timer.Stop()
		grp.timer = nil
	}
	prev := slices.Clone(grp.last)
	grp.mu.Unlock()

	a.mu.Lock()
	if a.profileWinGroups[grp.device] != grp {
		a.mu.Unlock()
		return
	}
	openSet := map[*viewerWindow]bool{}
	for _, w := range a.viewerWins {
		openSet[w] = true
	}
	profIdx := -1
	for i, p := range a.prefs.DisplayProfiles {
		if p.ID == grp.profileID {
			profIdx = i
			break
		}
	}
	if profIdx < 0 || a.prefs.DisplayProfiles[profIdx].WindowPlaces != windowPlacesLast {
		a.mu.Unlock()
		return
	}
	expected := len(a.prefs.DisplayProfiles[profIdx].Windows)
	if len(prev) != expected && a.prefs.DisplayProfiles[profIdx].LastPlaces != nil && len(a.prefs.DisplayProfiles[profIdx].LastPlaces.Windows) == expected {
		prev = slices.Clone(a.prefs.DisplayProfiles[profIdx].LastPlaces.Windows)
	}
	a.mu.Unlock()

	snaps := make([]profileWindowSnap, len(grp.windows))
	for i, vw := range grp.windows {
		if vw != nil && vw.win != nil && openSet[vw] {
			snaps[i] = profileWindowSnap{
				Bounds:     vw.win.ContentBounds(),
				Maximized:  vw.win.IsMaximized(),
				FullScreen: vw.win.IsFullScreen(),
				Minimized:  vw.win.IsMinimized(),
				Open:       true,
			}
		}
	}
	displays := mygo.Screen.Displays()
	snap, ok := captureWindowPlaces(snaps, prev, expected, displays)
	if !ok {
		return
	}
	grp.mu.Lock()
	grp.last = slices.Clone(snap.Windows)
	grp.mu.Unlock()

	a.mu.Lock()
	p := a.prefs
	list := make([]DisplayProfile, len(p.DisplayProfiles))
	copy(list, p.DisplayProfiles)
	updated := false
	for i := range list {
		if list[i].ID == grp.profileID {
			list[i] = cloneProfile(list[i])
			list[i].LastPlaces = snap
			updated = true
			break
		}
	}
	p.DisplayProfiles = list
	a.mu.Unlock()
	if updated {
		_ = a.setPrefs(p)
	}
}

// buildProfileFromDevice constructs a draft DisplayProfile reflecting the
// currently open panes, main-window splits, independent windows, and host
// resolutions for device (for "Save current layout as profile…").
func (a *App) buildProfileFromDevice(device string, d hostDisplays) DisplayProfile {
	n := len(d.List)
	if n < minProfileDisplays {
		n = minProfileDisplays
	}
	if n > maxProfileDisplays {
		n = maxProfileDisplays
	}
	refs := make([]DisplayRef, n)
	for i := range n {
		w, h := 1920, 1080
		if i < len(d.List) && d.List[i].Width > 0 && d.List[i].Height > 0 {
			w, h = d.List[i].Width, d.List[i].Height
		}
		refs[i] = DisplayRef{W: w, H: h, Scale: 1}
	}

	paneFromViewer := func(v *viewer, used map[int]bool) ProfilePane {
		sel := viewerDisplaySet(v)
		filtered := make([]int, 0, len(sel))
		for _, idx := range sel {
			if idx >= 0 && idx < n && !used[idx] {
				used[idx] = true
				filtered = append(filtered, idx)
			}
		}
		v.mu.Lock()
		mode := layoutToProfileArrange(v.layoutMode)
		sz := normalizeSizeMode(v.layoutSize)
		var offsets map[int][2]float32
		if mode == profileArrangeCustom && len(v.layoutOffsets) > 0 {
			offsets = make(map[int][2]float32, len(v.layoutOffsets))
			for k, val := range v.layoutOffsets {
				if slices.Contains(filtered, k) {
					offsets[k] = val
				}
			}
		}
		v.mu.Unlock()
		return ProfilePane{Displays: filtered, Arrange: mode, Size: sz, Offsets: offsets}
	}

	used := map[int]bool{}
	var mainRoot *ProfileNode
	var winSlots []ProfileWindowSlot
	var allowGap bool

	// Snapshot main-window split tree pointers under a.main.mu before reading
	// individual viewer locks so vw.mu and v.mu are never nested.
	type paneSnap struct {
		v      *viewer
		across bool
		ratio  float32
		first  *paneSnap
		second *paneSnap
	}
	var snapTree func(p *pane) *paneSnap
	snapTree = func(p *pane) *paneSnap {
		if p == nil {
			return nil
		}
		if p.first == nil {
			v, ok := p.tab.(*viewer)
			if !ok || v.kvm || v.device != device {
				return nil
			}
			return &paneSnap{v: v}
		}
		return &paneSnap{
			across: p.across,
			ratio:  p.ratio,
			first:  snapTree(p.first),
			second: snapTree(p.second),
		}
	}
	var convertSnap func(p *paneSnap) *ProfileNode
	convertSnap = func(p *paneSnap) *ProfileNode {
		if p == nil {
			return nil
		}
		if p.v != nil {
			p.v.mu.Lock()
			allowGap = allowGap || p.v.allowGap
			p.v.mu.Unlock()
			pp := paneFromViewer(p.v, used)
			return &ProfileNode{Pane: &pp}
		}
		left := convertSnap(p.first)
		right := convertSnap(p.second)
		switch {
		case left == nil:
			return right
		case right == nil:
			return left
		default:
			dir := profileSplitCol
			if p.across {
				dir = profileSplitRow
			}
			rat := min(max(p.ratio/100, profileSplitMinRat), profileSplitMaxRat)
			return &ProfileNode{Split: dir, Ratio: rat, A: left, B: right}
		}
	}

	desktops := a.desktops(device)
	if a.main != nil {
		var snaps []*paneSnap
		a.main.mu.Lock()
		for _, g := range a.main.groups {
			if s := snapTree(g.split.root); s != nil {
				snaps = append(snaps, s)
			}
		}
		a.main.mu.Unlock()
		for _, s := range snaps {
			if node := convertSnap(s); node != nil {
				mainRoot = node
				break
			}
		}
	}
	for _, v := range desktops {
		w := v.home.Load()
		if w != nil && !w.main {
			v.mu.Lock()
			allowGap = allowGap || v.allowGap
			v.mu.Unlock()
			winSlots = append(winSlots, ProfileWindowSlot{Pane: paneFromViewer(v, used)})
		}
	}
	// If no desktop window tree captured anything (e.g. Android or headless test),
	// preserve the primary viewer's layout/size/offsets/allowGap in one main pane.
	if mainRoot == nil && len(winSlots) == 0 {
		all := make([]int, n)
		for i := range n {
			all[i] = i
		}
		pane := ProfilePane{Displays: all, Arrange: profileArrangeRow, Size: sizeOriginal}
		if len(desktops) > 0 {
			v := desktops[0]
			v.mu.Lock()
			allowGap = v.allowGap
			pane.Arrange = layoutToProfileArrange(v.layoutMode)
			pane.Size = normalizeSizeMode(v.layoutSize)
			if pane.Arrange == profileArrangeCustom && len(v.layoutOffsets) > 0 {
				pane.Offsets = make(map[int][2]float32, len(v.layoutOffsets))
				for k, val := range v.layoutOffsets {
					if k >= 0 && k < n {
						pane.Offsets[k] = val
					}
				}
			}
			v.mu.Unlock()
		}
		mainRoot = &ProfileNode{Pane: &pane}
	}

	name := deviceTitle(a.recentAbout(device), device)
	return DisplayProfile{
		ID:           newProfileID(),
		Name:         name,
		Displays:     refs,
		Mismatch:     mismatchScale,
		AllowGap:     allowGap,
		Main:         mainRoot,
		Windows:      winSlots,
		WindowPlaces: windowPlacesBeside,
	}
}

// fillProfileSwitchMenu populates a desktop viewer's Profile quick-switch menu
// (used by both the toolbar Profile button and Display › Switch profile).
func (v *viewer) fillProfileSwitchMenu(m *ui.Menu, d hostDisplays, back func()) {
	if v.app == nil {
		return
	}
	a := v.app
	n := len(d.List)
	activeID := a.activeProfileID(v.device)
	profiles := a.displayProfiles()
	matching := make([]DisplayProfile, 0, len(profiles))
	for _, p := range profiles {
		if len(p.Displays) == n {
			matching = append(matching, p)
		}
	}

	m.Item(L.ProfilesNone()).Checked(activeID == "").OnClick(func() {
		a.applyProfileToDevice(v.device, nil, d)
		back()
	})
	if len(matching) > 0 {
		m.Separator()
		for _, p := range matching {
			p := p
			m.Item(p.Name).Checked(activeID == p.ID).OnClick(func() {
				a.applyProfileToDevice(v.device, &p, d)
				back()
			})
		}
	}
	m.Separator()
	if activeID != "" {
		if prof, ok := a.profileByID(activeID); ok {
			vp, _ := a.viewerPrefs(v.prefsKey())
			m.Item(L.ProfilesSetDefault()).Checked(vp.Profile == activeID).OnClick(func() {
				if vp.Profile == activeID {
					a.setDeviceProfile(v.prefsKey(), "")
					a.update(func() { a.setToast(L.ProfilesDefaultCleared(), false) })
				} else {
					a.setDeviceProfile(v.prefsKey(), activeID)
					a.update(func() { a.setToast(L.ProfilesDefaultSet(prof.Name), false) })
				}
				back()
			})
		}
	}
	m.Item(L.ProfilesSaveCurrent()).OnClick(func() {
		draft := a.buildProfileFromDevice(v.device, d)
		a.menuClosed()
		a.openProfileEditor(draft, true)
	})
	m.Item(L.ProfilesManage()).OnClick(func() {
		a.menuClosed()
		a.openSettings(pageDisplayProfiles)
	})
}

// fillDeviceProfileSubmenu populates a Home device card's ⋯ › Multi-display
// profile submenu.
func (a *App) fillDeviceProfileSubmenu(m *ui.Menu, device string) {
	vp, _ := a.viewerPrefs(device)
	knownCount := len(vp.Displays)
	profiles := a.displayProfiles()

	m.Item(L.ProfilesNone()).Checked(vp.Profile == "").OnClick(func() {
		a.setDeviceProfile(device, "")
		a.update(func() { a.setToast(L.ProfilesDefaultCleared(), false) })
	})
	if len(profiles) > 0 {
		m.Separator()
		for _, p := range profiles {
			p := p
			lbl := fmt.Sprintf("%s · %d", p.Name, len(p.Displays))
			if knownCount > 0 && knownCount != len(p.Displays) {
				lbl = fmt.Sprintf("%s (%s)", p.Name, L.ProfilesNotApplied(strconv.Itoa(knownCount)))
			}
			m.Item(lbl).Checked(vp.Profile == p.ID).OnClick(func() {
				a.setDeviceProfile(device, p.ID)
				a.update(func() { a.setToast(L.ProfilesDefaultSet(p.Name), false) })
			})
		}
	}
	m.Separator()
	m.Item(L.ProfilesManage()).OnClick(func() {
		a.openSettings(pageDisplayProfiles)
		a.homeVisibilityChanged()
	})
}

// fitTilePicture letterboxes a real video stream (picW×picH) inside tile when
// mismatch == "fit"; under "scale" or unknown picture dimensions, returns tile
// unchanged.
func fitTilePicture(tile DisplayRect, picW, picH int, mismatch string) DisplayRect {
	if mismatch != mismatchFit || picW <= 0 || picH <= 0 || tile.W <= 0 || tile.H <= 0 {
		return tile
	}
	ox, oy, pw, ph := pictureBox(ui.Rect{X: tile.X, Y: tile.Y, W: tile.W, H: tile.H}, picW, picH)
	if pw <= 0 || ph <= 0 {
		return tile
	}
	return DisplayRect{Index: tile.Index, X: tile.X + ox, Y: tile.Y + oy, W: pw, H: ph}
}
