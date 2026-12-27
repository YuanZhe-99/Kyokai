package gui

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-UI/forms"
)

// Multi-display profile constants and named layout tokens.
const (
	minProfileDisplays = 2
	maxProfileDisplays = 8

	mismatchScale = "scale"
	mismatchFit   = "fit"

	windowPlacesBeside = "beside"
	windowPlacesLast   = "last"

	// Restorable window states for RelativeWindowRect.State.
	windowStateNormal     = ""
	windowStateMaximized  = "maximized"
	windowStateFullScreen = "fullscreen"

	profileArrangeHost   = "host"
	profileArrangeRow    = "row"
	profileArrangeColumn = "column"
	profileArrangeGrid   = "grid"
	profileArrangeCustom = "custom"

	profileSplitRow = "row"
	profileSplitCol = "col"

	profileRefMinW     = 320
	profileRefMaxW     = 16384
	profileRefMinH     = 240
	profileRefMaxH     = 16384
	profileRefMinScale = 0.25
	profileRefMaxScale = 4.0
	profileSplitMinRat = 0.10
	profileSplitMaxRat = 0.90

	// Editor and thumbnail layout tokens (DIPs).
	profileThumbW        float32 = 58
	profileThumbH        float32 = 34
	profileEditorW               = 960
	profileEditorH               = 740
	profileEditorMinW            = 760
	profileEditorMinH            = 580
	profileEditorPad     float32 = 16
	profileRefStripH     float32 = 108
	profileWorkspaceMinH float32 = 240
	profileSmallWinW     float32 = 220
	profileTileMinW      float32 = 44
	profileTileMinH      float32 = 32
	profileResizeHit     float32 = 14
	profileDimInputW     float32 = 76
)

// DisplayRef stores one display's reference pixel dimensions and editor tile
// scale factor (1.0 when unset).
type DisplayRef struct {
	W     int     `json:"w"`
	H     int     `json:"h"`
	Scale float32 `json:"scale,omitempty"`
}

// ProfilePane describes one session pane's assigned 0-based host display
// indices and multi-display canvas arrangement inside that pane.
type ProfilePane struct {
	Displays []int              `json:"displays"`
	Arrange  string             `json:"arrange,omitempty"`
	Size     string             `json:"size,omitempty"`
	Offsets  map[int][2]float32 `json:"offsets,omitempty"`
}

// ProfileNode is a node in a profile's main-window split tree: either a split
// ("row" side-by-side or "col" stacked, Ratio in [0.1, 0.9], children A and B)
// or a leaf holding Pane.
type ProfileNode struct {
	Split string       `json:"split,omitempty"`
	Ratio float32      `json:"ratio,omitempty"`
	A     *ProfileNode `json:"a,omitempty"`
	B     *ProfileNode `json:"b,omitempty"`
	Pane  *ProfilePane `json:"pane,omitempty"`
}

// ProfileWindowSlot holds one independent ("window of its own") session pane.
type ProfileWindowSlot struct {
	Pane ProfilePane `json:"pane"`
}

// RelativeWindowRect records an independent window's normal (unmaximized)
// content-area bounds as fractions of its controller display's logical work
// area, plus its window state ("", "maximized", or "fullscreen").
type RelativeWindowRect struct {
	Screen int     `json:"screen"`
	X      float32 `json:"x"`
	Y      float32 `json:"y"`
	W      float32 `json:"w"`
	H      float32 `json:"h"`
	State  string  `json:"state,omitempty"`
}

// ProfileWindowPlaces snapshots where a profile's independent windows last sat
// while all of them were open on a given controller display set.
type ProfileWindowPlaces struct {
	Screens string               `json:"screens"`
	Windows []RelativeWindowRect `json:"windows"`
}

// DisplayProfile is a named multi-display pane and window arrangement for
// N (2–8) host displays, persisted in gui.json.
type DisplayProfile struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Displays     []DisplayRef         `json:"displays"`
	Mismatch     string               `json:"mismatch,omitempty"`
	AllowGap     bool                 `json:"allow_gap,omitempty"`
	Main         *ProfileNode         `json:"main,omitempty"`
	Windows      []ProfileWindowSlot  `json:"windows,omitempty"`
	WindowPlaces string               `json:"window_places,omitempty"`
	LastPlaces   *ProfileWindowPlaces `json:"last_places,omitempty"`
}

// profileAddForm tracks inline Add profile card fields on Settings › Multi-display profiles.
type profileAddForm struct {
	open      bool
	name      string
	count     int
	refSource string
}

// profileRenameForm tracks inline Rename card fields on Settings › Multi-display profiles.
type profileRenameForm struct {
	id   string
	name string
}

// profilePaneLoc identifies a pane inside a DisplayProfile: either a leaf path
// in Main (inMain=true, path of 'a'/'b' steps from root) or Windows[winIdx].
type profilePaneLoc struct {
	inMain bool
	path   string
	winIdx int
}

// profilePaneEntry pairs a pane locator with its display label and pointer.
type profilePaneEntry struct {
	loc   profilePaneLoc
	label string
	pane  *ProfilePane
}

// profileDraftStatus summarizes whether an edited profile draft is valid to save.
type profileDraftStatus struct {
	valid   bool
	message string
}

// profileWindowGroup tracks the open independent windows belonging to an
// active DisplayProfile on one device so "Where they were last time" snapshots
// are updated only while all of the profile's windows are open.
type profileWindowGroup struct {
	device      string
	profileID   string
	windows     []*viewerWindow
	offs        []func()
	mu          sync.Mutex
	last        []RelativeWindowRect
	timer       *time.Timer
	settleUntil time.Time
	detached    bool
}

// referenceSizeSource describes one option for initial or reset reference sizes.
type referenceSizeSource struct {
	key      string
	label    string
	displays []DisplayRef
}

// newProfileID generates a short random identifier for a new DisplayProfile.
func newProfileID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "prof-" + hex.EncodeToString(b[:])
}

// defaultDisplayRefs returns count 1920×1080 reference displays at scale 1.
func defaultDisplayRefs(count int) []DisplayRef {
	count = min(max(count, minProfileDisplays), maxProfileDisplays)
	out := make([]DisplayRef, count)
	for i := range count {
		out[i] = DisplayRef{W: 1920, H: 1080, Scale: 1}
	}
	return out
}

// normalizeRefScale returns scale clamped to [profileRefMinScale, profileRefMaxScale],
// defaulting 0 to 1.0.
func normalizeRefScale(scale float32) float32 {
	if scale == 0 {
		return 1
	}
	if math.IsNaN(float64(scale)) || math.IsInf(float64(scale), 0) {
		return 1
	}
	return min(max(scale, profileRefMinScale), profileRefMaxScale)
}

// normalizeProfileArrange maps persisted or legacy layout mode strings to the
// canonical profile arrange values ("host", "row", "column", "grid", "custom").
func normalizeProfileArrange(a string) (string, bool) {
	switch a {
	case "", profileArrangeHost:
		return profileArrangeHost, true
	case profileArrangeRow, layoutHorizontal:
		return profileArrangeRow, true
	case profileArrangeColumn, layoutVertical:
		return profileArrangeColumn, true
	case profileArrangeGrid:
		return profileArrangeGrid, true
	case profileArrangeCustom:
		return profileArrangeCustom, true
	default:
		return "", false
	}
}

// profileArrangeToLayout converts a profile arrange name to a multidisplay layout constant.
func profileArrangeToLayout(a string) string {
	switch a {
	case profileArrangeRow, layoutHorizontal:
		return layoutHorizontal
	case profileArrangeColumn, layoutVertical:
		return layoutVertical
	case profileArrangeGrid:
		return layoutGrid
	case profileArrangeCustom:
		return layoutCustom
	default:
		return layoutHost
	}
}

// layoutToProfileArrange converts a multidisplay layout constant to a profile arrange name.
func layoutToProfileArrange(mode string) string {
	switch mode {
	case layoutHorizontal:
		return profileArrangeRow
	case layoutVertical:
		return profileArrangeColumn
	case layoutGrid:
		return profileArrangeGrid
	case layoutCustom:
		return profileArrangeCustom
	default:
		return profileArrangeHost
	}
}

// normalizeMismatch validates and normalizes a mismatch policy ("scale" or "fit").
func normalizeMismatch(m string) (string, bool) {
	switch m {
	case "", mismatchScale:
		return mismatchScale, true
	case mismatchFit:
		return mismatchFit, true
	default:
		return "", false
	}
}

// normalizeWindowPlaces validates and normalizes a small-window placement policy.
func normalizeWindowPlaces(w string) (string, bool) {
	switch w {
	case "", windowPlacesBeside:
		return windowPlacesBeside, true
	case windowPlacesLast:
		return windowPlacesLast, true
	default:
		return "", false
	}
}

// normalizeProfileSize validates and normalizes a pane size mode.
func normalizeProfileSize(sz string) (string, bool) {
	switch sz {
	case "", sizeOriginal:
		return sizeOriginal, true
	case sizeSameHeight:
		return sizeSameHeight, true
	case sizeSameWidth:
		return sizeSameWidth, true
	default:
		return "", false
	}
}

// finite32 reports whether v is neither NaN nor Inf.
func finite32(v float32) bool {
	return !math.IsNaN(float64(v)) && !math.IsInf(float64(v), 0)
}

// cloneProfile returns a deep copy of p safe to mutate in the editor or prefs.
func cloneProfile(p DisplayProfile) DisplayProfile {
	out := p
	out.Displays = slices.Clone(p.Displays)
	out.Main = cloneProfileNode(p.Main)
	if len(p.Windows) > 0 {
		out.Windows = make([]ProfileWindowSlot, len(p.Windows))
		for i, w := range p.Windows {
			out.Windows[i] = ProfileWindowSlot{Pane: cloneProfilePane(w.Pane)}
		}
	}
	if p.LastPlaces != nil {
		lp := *p.LastPlaces
		lp.Windows = slices.Clone(p.LastPlaces.Windows)
		out.LastPlaces = &lp
	}
	return out
}

// cloneProfilePane deep-copies one ProfilePane.
func cloneProfilePane(p ProfilePane) ProfilePane {
	out := p
	out.Displays = slices.Clone(p.Displays)
	if len(p.Offsets) > 0 {
		out.Offsets = make(map[int][2]float32, len(p.Offsets))
		for k, v := range p.Offsets {
			out.Offsets[k] = v
		}
	}
	return out
}

// cloneProfileNode deep-copies a main-window split tree node.
func cloneProfileNode(n *ProfileNode) *ProfileNode {
	if n == nil {
		return nil
	}
	cp := &ProfileNode{Split: n.Split, Ratio: n.Ratio}
	if n.Pane != nil {
		p := cloneProfilePane(*n.Pane)
		cp.Pane = &p
	}
	cp.A = cloneProfileNode(n.A)
	cp.B = cloneProfileNode(n.B)
	return cp
}

// validateDisplayProfile checks every structural invariant of p (loaded from
// gui.json or edited in memory) and returns a normalized copy or an error.
func validateDisplayProfile(p DisplayProfile) (DisplayProfile, error) {
	cp := cloneProfile(p)
	cp.ID = strings.TrimSpace(cp.ID)
	cp.Name = strings.TrimSpace(cp.Name)
	if cp.ID == "" {
		return DisplayProfile{}, fmt.Errorf("missing id")
	}
	if cp.Name == "" {
		return DisplayProfile{}, fmt.Errorf("missing name")
	}
	n := len(cp.Displays)
	if n < minProfileDisplays || n > maxProfileDisplays {
		return DisplayProfile{}, fmt.Errorf("display count %d outside [%d,%d]", n, minProfileDisplays, maxProfileDisplays)
	}
	for i := range cp.Displays {
		d := &cp.Displays[i]
		if d.W < profileRefMinW || d.W > profileRefMaxW || d.H < profileRefMinH || d.H > profileRefMaxH {
			return DisplayProfile{}, fmt.Errorf("display %d size %dx%d out of bounds", i, d.W, d.H)
		}
		if d.Scale == 0 {
			d.Scale = 1
		}
		if !finite32(d.Scale) || d.Scale < profileRefMinScale || d.Scale > profileRefMaxScale {
			return DisplayProfile{}, fmt.Errorf("display %d scale %v invalid", i, d.Scale)
		}
	}
	var ok bool
	if cp.Mismatch, ok = normalizeMismatch(cp.Mismatch); !ok {
		return DisplayProfile{}, fmt.Errorf("invalid mismatch policy %q", p.Mismatch)
	}
	if cp.WindowPlaces, ok = normalizeWindowPlaces(cp.WindowPlaces); !ok {
		return DisplayProfile{}, fmt.Errorf("invalid window_places %q", p.WindowPlaces)
	}

	seen := make([]bool, n)
	checkPane := func(pane *ProfilePane, who string) error {
		if pane == nil || len(pane.Displays) == 0 {
			return fmt.Errorf("%s has no displays", who)
		}
		if pane.Arrange, ok = normalizeProfileArrange(pane.Arrange); !ok {
			return fmt.Errorf("%s invalid arrange %q", who, pane.Arrange)
		}
		if pane.Size, ok = normalizeProfileSize(pane.Size); !ok {
			return fmt.Errorf("%s invalid size %q", who, pane.Size)
		}
		for _, idx := range pane.Displays {
			if idx < 0 || idx >= n {
				return fmt.Errorf("%s display index %d out of range", who, idx)
			}
			if seen[idx] {
				return fmt.Errorf("display %d assigned more than once", idx)
			}
			seen[idx] = true
		}
		for k, pos := range pane.Offsets {
			if !slices.Contains(pane.Displays, k) || !finite32(pos[0]) || !finite32(pos[1]) {
				return fmt.Errorf("%s invalid offset for display %d", who, k)
			}
		}
		return nil
	}

	mainLeaves := 0
	var walk func(node *ProfileNode, depth int) error
	walk = func(node *ProfileNode, depth int) error {
		if depth > maxPanes+2 {
			return fmt.Errorf("main split tree too deep")
		}
		if node.Pane != nil {
			if node.Split != "" || node.A != nil || node.B != nil {
				return fmt.Errorf("leaf node cannot also be a split")
			}
			mainLeaves++
			if mainLeaves > maxPanes {
				return fmt.Errorf("main window has more than %d panes", maxPanes)
			}
			return checkPane(node.Pane, fmt.Sprintf("main pane %d", mainLeaves))
		}
		if node.Split != profileSplitRow && node.Split != profileSplitCol {
			return fmt.Errorf("invalid split direction %q", node.Split)
		}
		if node.A == nil || node.B == nil {
			return fmt.Errorf("split missing child")
		}
		if node.Ratio == 0 {
			node.Ratio = 0.5
		}
		if !finite32(node.Ratio) || node.Ratio < profileSplitMinRat || node.Ratio > profileSplitMaxRat {
			return fmt.Errorf("split ratio %v out of bounds", node.Ratio)
		}
		if err := walk(node.A, depth+1); err != nil {
			return err
		}
		return walk(node.B, depth+1)
	}
	if cp.Main != nil {
		if err := walk(cp.Main, 0); err != nil {
			return DisplayProfile{}, err
		}
	}
	for i := range cp.Windows {
		if err := checkPane(&cp.Windows[i].Pane, fmt.Sprintf("window %d", i+1)); err != nil {
			return DisplayProfile{}, err
		}
	}
	total := mainLeaves + len(cp.Windows)
	if total < 1 || total > n {
		return DisplayProfile{}, fmt.Errorf("total panes %d outside [1,%d]", total, n)
	}
	for idx, placed := range seen {
		if !placed {
			return DisplayProfile{}, fmt.Errorf("display %d not assigned to any pane", idx)
		}
	}
	if cp.LastPlaces != nil {
		if !validWindowPlaces(cp.LastPlaces, len(cp.Windows)) {
			log.Printf("gui: dropping malformed last_places on profile %q", cp.Name)
			cp.LastPlaces = nil
		}
	}
	return cp, nil
}

// validWindowPlaces reports whether lp is structurally valid for winCount
// independent windows.
func validWindowPlaces(lp *ProfileWindowPlaces, winCount int) bool {
	if lp == nil || strings.TrimSpace(lp.Screens) == "" || len(lp.Windows) != winCount || winCount == 0 {
		return false
	}
	for _, r := range lp.Windows {
		if r.Screen < 0 || !finite32(r.X) || !finite32(r.Y) || !finite32(r.W) || !finite32(r.H) || r.W <= 0 || r.H <= 0 {
			return false
		}
		switch r.State {
		case windowStateNormal, windowStateMaximized, windowStateFullScreen:
		default:
			return false
		}
	}
	return true
}

// sanitizeDisplayProfiles validates profiles loaded from gui.json, dropping
// invalid or duplicate-ID entries with a log line.
func sanitizeDisplayProfiles(list []DisplayProfile) []DisplayProfile {
	if len(list) == 0 {
		return nil
	}
	out := make([]DisplayProfile, 0, len(list))
	seenIDs := map[string]bool{}
	for i, p := range list {
		valid, err := validateDisplayProfile(p)
		if err != nil {
			log.Printf("gui: dropping invalid display profile #%d (%q): %v", i, p.Name, err)
			continue
		}
		if seenIDs[valid.ID] {
			log.Printf("gui: dropping duplicate display profile id %q", valid.ID)
			continue
		}
		seenIDs[valid.ID] = true
		out = append(out, valid)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ---- Pure profile pane/tree operations --------------------------------------

// profileMainLeaves returns every main-window leaf pane in reading order.
func profileMainLeaves(root *ProfileNode) []profilePaneEntry {
	var out []profilePaneEntry
	var walk func(n *ProfileNode, path string)
	walk = func(n *ProfileNode, path string) {
		if n == nil {
			return
		}
		if n.Pane != nil {
			letter := string(rune('A' + len(out)))
			out = append(out, profilePaneEntry{
				loc:   profilePaneLoc{inMain: true, path: path},
				label: L.ProfileEditorPaneLabel(letter),
				pane:  n.Pane,
			})
			return
		}
		walk(n.A, path+"a")
		walk(n.B, path+"b")
	}
	walk(root, "")
	return out
}

// profileAllPanes returns all panes across Main (in reading order) followed by
// Windows[0..].
func profileAllPanes(p *DisplayProfile) []profilePaneEntry {
	out := profileMainLeaves(p.Main)
	for i := range p.Windows {
		out = append(out, profilePaneEntry{
			loc:   profilePaneLoc{inMain: false, winIdx: i},
			label: L.ProfileEditorWindowLabel(strconv.Itoa(i + 1)),
			pane:  &p.Windows[i].Pane,
		})
	}
	return out
}

// profileTotalPanes returns the total count of main-window panes plus
// independent windows in p.
func profileTotalPanes(p *DisplayProfile) int {
	return len(profileMainLeaves(p.Main)) + len(p.Windows)
}

// profileIsSinglePane reports whether p puts every display into a single pane
// (compatible with Android, which has no multi-pane desktop shell).
func profileIsSinglePane(p DisplayProfile) bool {
	return profileTotalPanes(&p) == 1
}

// profileNodeAt returns the node at path ('a'/'b' steps) in root, plus its
// parent and whether it is parent.A.
func profileNodeAt(root *ProfileNode, path string) (node, parent *ProfileNode, isA bool) {
	cur := root
	for i := 0; i < len(path) && cur != nil; i++ {
		parent = cur
		if path[i] == 'a' {
			cur = cur.A
			isA = true
		} else {
			cur = cur.B
			isA = false
		}
	}
	return cur, parent, isA
}

// profilePanePtr returns the *ProfilePane addressed by loc, or nil if invalid.
func profilePanePtr(p *DisplayProfile, loc profilePaneLoc) *ProfilePane {
	if loc.inMain {
		n, _, _ := profileNodeAt(p.Main, loc.path)
		if n != nil {
			return n.Pane
		}
		return nil
	}
	if loc.winIdx >= 0 && loc.winIdx < len(p.Windows) {
		return &p.Windows[loc.winIdx].Pane
	}
	return nil
}

// profileDisplayPlacement returns the pane holding displayIdx and its label,
// or ok=false if displayIdx is currently unplaced.
func profileDisplayPlacement(p *DisplayProfile, displayIdx int) (profilePaneEntry, bool) {
	for _, e := range profileAllPanes(p) {
		if slices.Contains(e.pane.Displays, displayIdx) {
			return e, true
		}
	}
	return profilePaneEntry{}, false
}

// profileDraftCheck inspects an in-progress editor draft and returns whether
// Done should be enabled, plus the first actionable reason if not.
func profileDraftCheck(p *DisplayProfile) profileDraftStatus {
	if strings.TrimSpace(p.Name) == "" {
		return profileDraftStatus{message: L.ProfileEditorErrName()}
	}
	all := profileAllPanes(p)
	if len(all) == 0 {
		return profileDraftStatus{message: L.ProfileEditorErrUnplaced("1")}
	}
	placed := make([]bool, len(p.Displays))
	for _, e := range all {
		if len(e.pane.Displays) == 0 {
			return profileDraftStatus{message: L.ProfileEditorErrEmptyPane(e.label)}
		}
		for _, idx := range e.pane.Displays {
			if idx >= 0 && idx < len(placed) {
				placed[idx] = true
			}
		}
	}
	for i, ok := range placed {
		if !ok {
			return profileDraftStatus{message: L.ProfileEditorErrUnplaced(strconv.Itoa(i + 1))}
		}
	}
	return profileDraftStatus{valid: true}
}

// canSplitProfilePane reports whether loc (a main-window pane) can be split
// without exceeding maxPanes in the main window or len(p.Displays) total panes.
func canSplitProfilePane(p *DisplayProfile, loc profilePaneLoc) bool {
	if !loc.inMain || p.Main == nil {
		return false
	}
	if len(profileMainLeaves(p.Main)) >= maxPanes || profileTotalPanes(p) >= len(p.Displays) {
		return false
	}
	n, _, _ := profileNodeAt(p.Main, loc.path)
	return n != nil && n.Pane != nil
}

// splitProfilePane splits main-window leaf loc along dir ("row" or "col"),
// returning the new sibling pane's locator and ok=true on success.
func splitProfilePane(p *DisplayProfile, loc profilePaneLoc, dir string) (profilePaneLoc, bool) {
	if (dir != profileSplitRow && dir != profileSplitCol) || !canSplitProfilePane(p, loc) {
		return profilePaneLoc{}, false
	}
	n, _, _ := profileNodeAt(p.Main, loc.path)
	old := n.Pane
	fresh := &ProfilePane{Arrange: profileArrangeRow, Size: sizeOriginal}
	n.Split = dir
	n.Ratio = 0.5
	n.A = &ProfileNode{Pane: old}
	n.B = &ProfileNode{Pane: fresh}
	n.Pane = nil
	return profilePaneLoc{inMain: true, path: loc.path + "b"}, true
}

// addProfileWindow appends an empty independent window slot when total panes < N.
func addProfileWindow(p *DisplayProfile) (profilePaneLoc, bool) {
	if profileTotalPanes(p) >= len(p.Displays) {
		return profilePaneLoc{}, false
	}
	p.Windows = append(p.Windows, ProfileWindowSlot{
		Pane: ProfilePane{Arrange: profileArrangeRow, Size: sizeOriginal},
	})
	return profilePaneLoc{inMain: false, winIdx: len(p.Windows) - 1}, true
}

// removeProfilePane deletes the pane at loc (leaving its displays unassigned),
// returning a sensible next selected pane locator and ok=true on success.
// Notes: refuses to remove the only remaining pane in the profile.
func removeProfilePane(p *DisplayProfile, loc profilePaneLoc) (profilePaneLoc, bool) {
	if profileTotalPanes(p) <= 1 {
		return loc, false
	}
	if !loc.inMain {
		if loc.winIdx < 0 || loc.winIdx >= len(p.Windows) {
			return loc, false
		}
		p.Windows = slices.Delete(p.Windows, loc.winIdx, loc.winIdx+1)
		p.LastPlaces = nil
		all := profileAllPanes(p)
		return all[min(loc.winIdx, len(all)-1)].loc, true
	}
	n, parent, isA := profileNodeAt(p.Main, loc.path)
	if n == nil || n.Pane == nil {
		return loc, false
	}
	if parent == nil {
		// Removing the sole main pane switches the profile to all-in-windows.
		p.Main = nil
		return profilePaneLoc{inMain: false, winIdx: 0}, true
	}
	if isA {
		*parent = *parent.B
	} else {
		*parent = *parent.A
	}
	leaves := profileMainLeaves(p.Main)
	if len(leaves) > 0 {
		return leaves[0].loc, true
	}
	return profilePaneLoc{inMain: false, winIdx: 0}, true
}

// convertProfileAllInWindows moves all main-window panes into independent
// windows and sets p.Main = nil.
func convertProfileAllInWindows(p *DisplayProfile) (profilePaneLoc, bool) {
	if p.Main == nil {
		return profilePaneLoc{}, false
	}
	leaves := profileMainLeaves(p.Main)
	moved := make([]ProfileWindowSlot, 0, len(leaves)+len(p.Windows))
	for _, e := range leaves {
		moved = append(moved, ProfileWindowSlot{Pane: cloneProfilePane(*e.pane)})
	}
	moved = append(moved, p.Windows...)
	p.Main = nil
	p.Windows = moved
	p.LastPlaces = nil
	return profilePaneLoc{inMain: false, winIdx: 0}, true
}

// addProfileMainPane restores a main-window pane when p.Main == nil: creates a
// new empty pane if total panes < N, or moves the last independent window into
// Main if total panes == N.
func addProfileMainPane(p *DisplayProfile) (profilePaneLoc, bool) {
	if p.Main != nil {
		return profilePaneLoc{}, false
	}
	if profileTotalPanes(p) < len(p.Displays) {
		p.Main = &ProfileNode{Pane: &ProfilePane{Arrange: profileArrangeRow, Size: sizeOriginal}}
		return profilePaneLoc{inMain: true, path: ""}, true
	}
	if len(p.Windows) == 0 {
		return profilePaneLoc{}, false
	}
	last := p.Windows[len(p.Windows)-1].Pane
	p.Windows = p.Windows[:len(p.Windows)-1]
	p.Main = &ProfileNode{Pane: &last}
	p.LastPlaces = nil
	return profilePaneLoc{inMain: true, path: ""}, true
}

// unassignProfileDisplay removes displayIdx from whichever pane holds it.
func unassignProfileDisplay(p *DisplayProfile, displayIdx int) bool {
	removed := false
	for _, e := range profileAllPanes(p) {
		if i := slices.Index(e.pane.Displays, displayIdx); i >= 0 {
			e.pane.Displays = slices.Delete(e.pane.Displays, i, i+1)
			delete(e.pane.Offsets, displayIdx)
			removed = true
		}
	}
	return removed
}

// assignProfileDisplay moves displayIdx into target pane loc (removing it from
// any previous pane so every display belongs to at most one pane).
func assignProfileDisplay(p *DisplayProfile, displayIdx int, loc profilePaneLoc) bool {
	if displayIdx < 0 || displayIdx >= len(p.Displays) {
		return false
	}
	dst := profilePanePtr(p, loc)
	if dst == nil {
		return false
	}
	if slices.Contains(dst.Displays, displayIdx) {
		return true
	}
	unassignProfileDisplay(p, displayIdx)
	dst.Displays = append(dst.Displays, displayIdx)
	slices.Sort(dst.Displays)
	if dst.Arrange == profileArrangeCustom {
		// Clear stale custom offsets so the added tile enters cleanly.
		dst.Offsets = nil
		dst.Arrange = profileArrangeRow
	}
	return true
}

// computeProfilePaneLayout computes virtual tile rectangles for a profile pane
// given reference displays (refs), optional real host displays (real — nil in
// the editor), mismatch policy ("scale" or "fit"), pane arrange/size/offsets,
// and allowGap.
// Notes: under "scale", real host dimensions (scaled by each DisplayRef.Scale)
// determine tile sizes; under "fit" (or in the editor when real is nil), tile
// sizes stay fixed to DisplayRef dimensions × Scale and the viewer letterboxes
// each real picture inside its tile.
func computeProfilePaneLayout(refs []DisplayRef, real []DisplayInfo, mismatch string, pane ProfilePane, allowGap bool) []DisplayRect {
	if len(pane.Displays) == 0 {
		return nil
	}
	n := max(len(refs), len(real))
	infos := make([]DisplayInfo, n)
	var hostX int
	for i := range n {
		w, h := 1920, 1080
		var scale float32 = 1
		if i < len(refs) && refs[i].W > 0 && refs[i].H > 0 {
			w, h = refs[i].W, refs[i].H
			scale = normalizeRefScale(refs[i].Scale)
		}
		if mismatch != mismatchFit && i < len(real) && real[i].Width > 0 && real[i].Height > 0 {
			w = max(int(math.Round(float64(real[i].Width)*float64(scale))), 1)
			h = max(int(math.Round(float64(real[i].Height)*float64(scale))), 1)
			infos[i] = DisplayInfo{
				Index:   i,
				X:       real[i].X,
				Y:       real[i].Y,
				Width:   w,
				Height:  h,
				Primary: real[i].Primary,
			}
		} else {
			sw := max(int(math.Round(float64(w)*float64(scale))), 1)
			sh := max(int(math.Round(float64(h)*float64(scale))), 1)
			x, y := hostX, 0
			primary := false
			if i < len(real) {
				x, y, primary = real[i].X, real[i].Y, real[i].Primary
			}
			infos[i] = DisplayInfo{
				Index:   i,
				X:       x,
				Y:       y,
				Width:   sw,
				Height:  sh,
				Primary: primary,
			}
			hostX += sw
		}
	}
	mode := profileArrangeToLayout(pane.Arrange)
	return computeVirtualLayoutWith(infos, pane.Displays, mode, pane.Size, pane.Offsets, allowGap)
}

// ---- App profile persistence & reference-size helpers -----------------------

// displayProfiles returns a cloned slice of saved DisplayProfiles.
func (a *App) displayProfiles() []DisplayProfile {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]DisplayProfile, len(a.prefs.DisplayProfiles))
	for i, p := range a.prefs.DisplayProfiles {
		out[i] = cloneProfile(p)
	}
	return out
}

// profileByID returns a copy of the saved DisplayProfile matching id.
func (a *App) profileByID(id string) (DisplayProfile, bool) {
	if id == "" {
		return DisplayProfile{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, p := range a.prefs.DisplayProfiles {
		if p.ID == id {
			return cloneProfile(p), true
		}
	}
	return DisplayProfile{}, false
}

// profileDefaultDeviceCount returns how many devices have id set as their
// default multi-display profile.
func (a *App) profileDefaultDeviceCount(id string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	count := 0
	for _, vp := range a.prefs.Viewers {
		if vp.Profile == id {
			count++
		}
	}
	return count
}

// referenceSizeSources returns remembered devices whose last observed display
// count equals count, followed by the 1080p preset.
func (a *App) referenceSizeSources(count int) []referenceSizeSource {
	a.mu.Lock()
	viewers := make(map[string]ViewerPrefs, len(a.prefs.Viewers))
	for k, v := range a.prefs.Viewers {
		viewers[k] = v
	}
	prefs := a.prefs
	var recent map[string]string
	if a.status != nil {
		recent = make(map[string]string, len(a.status.Recent))
		for _, r := range a.status.Recent {
			recent[r.DeviceID] = deviceTitle(prefs.named(r.DeviceID, r.About), r.DeviceID)
		}
	}
	a.mu.Unlock()

	var devKeys []string
	for dev, vp := range viewers {
		if len(vp.Displays) == count {
			devKeys = append(devKeys, dev)
		}
	}
	slices.Sort(devKeys)

	sources := make([]referenceSizeSource, 0, len(devKeys)+1)
	for _, dev := range devKeys {
		name := recent[dev]
		if name == "" {
			if alias := prefs.Aliases[dev]; alias != "" {
				name = alias
			} else {
				name = dev
			}
		}
		refs := make([]DisplayRef, count)
		for i, d := range viewers[dev].Displays {
			refs[i] = DisplayRef{W: max(d.W, profileRefMinW), H: max(d.H, profileRefMinH), Scale: 1}
		}
		sources = append(sources, referenceSizeSource{
			key:      "dev:" + dev,
			label:    L.ProfilesRefDevice(strconv.Itoa(count), name),
			displays: refs,
		})
	}
	sources = append(sources, referenceSizeSource{
		key:      "1080p",
		label:    L.ProfilesRef1080p(),
		displays: defaultDisplayRefs(count),
	})
	return sources
}

// saveDisplayProfile validates and inserts or updates prof in gui.json.
func (a *App) saveDisplayProfile(prof DisplayProfile) error {
	valid, err := validateDisplayProfile(prof)
	if err != nil {
		return err
	}
	a.mu.Lock()
	p := a.prefs
	list := make([]DisplayProfile, 0, len(p.DisplayProfiles)+1)
	replaced := false
	for _, existing := range p.DisplayProfiles {
		if existing.ID == valid.ID {
			list = append(list, valid)
			replaced = true
		} else {
			list = append(list, existing)
		}
	}
	if !replaced {
		list = append(list, valid)
	}
	p.DisplayProfiles = list
	a.mu.Unlock()
	_ = a.setPrefs(p)
	a.bumpPrefs()
	return nil
}

// deleteDisplayProfile deletes profile id and clears ViewerPrefs.Profile on
// every device that pointed to it.
func (a *App) deleteDisplayProfile(id string) {
	a.mu.Lock()
	p := a.prefs
	list := make([]DisplayProfile, 0, len(p.DisplayProfiles))
	for _, existing := range p.DisplayProfiles {
		if existing.ID != id {
			list = append(list, existing)
		}
	}
	p.DisplayProfiles = list
	if len(p.Viewers) > 0 {
		viewers := make(map[string]ViewerPrefs, len(p.Viewers))
		for k, vp := range p.Viewers {
			if vp.Profile == id {
				vp.Profile = ""
			}
			viewers[k] = vp
		}
		p.Viewers = viewers
	}
	for dev, act := range a.activeProfiles {
		if act == id {
			delete(a.activeProfiles, dev)
		}
	}
	a.mu.Unlock()
	_ = a.setPrefs(p)
	a.bumpPrefs()
	a.bumpUI()
}

// duplicateDisplayProfile clones profile id with a new ID and "(copy)" suffix.
func (a *App) duplicateDisplayProfile(id string) (DisplayProfile, bool) {
	orig, ok := a.profileByID(id)
	if !ok {
		return DisplayProfile{}, false
	}
	cp := cloneProfile(orig)
	cp.ID = newProfileID()
	cp.Name = L.ProfilesCopySuffix(orig.Name)
	cp.LastPlaces = nil
	if err := a.saveDisplayProfile(cp); err != nil {
		return DisplayProfile{}, false
	}
	return cp, true
}

// renameDisplayProfile updates profile id's name.
func (a *App) renameDisplayProfile(id, name string) error {
	orig, ok := a.profileByID(id)
	if !ok {
		return fmt.Errorf("profile not found")
	}
	orig.Name = strings.TrimSpace(name)
	return a.saveDisplayProfile(orig)
}

// setDeviceProfile sets or clears device's default multi-display profile ID in
// gui.json.
func (a *App) setDeviceProfile(device, profileID string) {
	a.mu.Lock()
	p := a.prefs
	viewers := make(map[string]ViewerPrefs, len(p.Viewers)+1)
	for k, v := range p.Viewers {
		viewers[k] = v
	}
	vp := viewers[device]
	vp.Profile = profileID
	viewers[device] = vp
	p.Viewers = viewers
	a.mu.Unlock()
	_ = a.setPrefs(p)
	a.bumpPrefs()
}

// rememberDeviceDisplays stores a host's observed display dimensions in
// ViewerPrefs.Displays when they differ from what is already saved (non-secret).
func (a *App) rememberDeviceDisplays(device string, d hostDisplays) {
	if device == "" || len(d.List) == 0 {
		return
	}
	refs := make([]DisplayRef, len(d.List))
	for i, item := range d.List {
		w, h := item.Width, item.Height
		if w <= 0 || h <= 0 {
			w, h = 1920, 1080
		}
		refs[i] = DisplayRef{W: w, H: h, Scale: 1}
	}
	a.mu.Lock()
	prev := a.prefs.Viewers[device].Displays
	same := len(prev) == len(refs)
	if same {
		for i := range refs {
			if prev[i].W != refs[i].W || prev[i].H != refs[i].H {
				same = false
				break
			}
		}
	}
	if same {
		a.mu.Unlock()
		return
	}
	p := a.prefs
	viewers := make(map[string]ViewerPrefs, len(p.Viewers)+1)
	for k, v := range p.Viewers {
		viewers[k] = v
	}
	vp := viewers[device]
	vp.Displays = refs
	viewers[device] = vp
	p.Viewers = viewers
	a.mu.Unlock()
	_ = a.setPrefs(p)
	a.bumpPrefs()
}

// profileLayoutSummary formats the human-readable layout phrase for a profile
// row (e.g. "2 split panes", "2 split + 1 windows", "2 windows of their own").
func profileLayoutSummary(p DisplayProfile) string {
	mainPanes := len(profileMainLeaves(p.Main))
	wins := len(p.Windows)
	switch {
	case mainPanes == 0:
		return L.ProfilesLayoutOnlyWindows(wins)
	case mainPanes == 1 && wins == 0:
		return L.ProfilesLayoutSingle()
	case mainPanes > 1 && wins == 0:
		return L.ProfilesLayoutSplit(strconv.Itoa(mainPanes))
	case mainPanes == 1 && wins > 0:
		return L.ProfilesLayoutMainWindow(wins)
	default:
		return L.ProfilesLayoutSplitWindows(strconv.Itoa(mainPanes), wins)
	}
}

// ---- Settings › Multi-display profiles view ---------------------------------

// displayProfilesView renders the Settings › Multi-display profiles page:
// profile list with thumbnails, inline Add profile and Rename cards, and
// ⋯ actions (Edit, Rename, Duplicate, Delete).
func (a *App) displayProfilesView() {
	a.ensureSigs()
	heading := ui.Column().Style(s.Width(s.Fill))
	a.formRows().Focus(heading, L.SettingsDisplayProfiles(), true)
	heading.Children(func() { forms.PageHeading(L.SettingsDisplayProfiles(), L.ProfilesAbout()) })
	ui.Column().Key("profiles-list").Style(s.Width(s.Fill), s.MarginTop(gap)).Children(func() {
		adding := func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.profileAdd.open || a.profileRename.id != ""
		}
		addButton := func() {
			ui.PrimaryButton(L.ProfilesAdd()).Key("profiles-add-btn").OnClick(func() {
				sources := a.referenceSizeSources(2)
				defSrc := "1080p"
				if len(sources) > 0 {
					defSrc = sources[0].key
				}
				a.mu.Lock()
				a.profileAdd = profileAddForm{open: true, count: 2, refSource: defSrc}
				a.profileRename = profileRenameForm{}
				a.mu.Unlock()
				a.bumpUI()
			})
		}
		ui.Show(func() bool {
			a.prefsRev.Get()
			return !adding() && len(a.displayProfiles()) > 0
		}, func() {
			ui.Row().Key("profiles-toolbar").Style(s.Width(s.Fill), s.Justify(s.End), s.Margin(0, 0, 8, 0)).Children(addButton)
		})
		ui.Column().Key("profiles-body").Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			// Key Add card only on open+count so typing the profile name never loses focus.
			ui.DynamicOn(func() [2]int {
				a.uiRev.Get()
				a.mu.Lock()
				add := a.profileAdd
				a.mu.Unlock()
				if !add.open {
					return [2]int{0, 0}
				}
				return [2]int{1, add.count}
			}, func(st [2]int) {
				if st[0] == 0 {
					return
				}
				a.mu.Lock()
				add := a.profileAdd
				a.mu.Unlock()
				a.profileAddCard(add)
			})

			// Key Rename card only on target profile ID so typing never loses focus.
			ui.DynamicOn(func() string {
				a.uiRev.Get()
				a.mu.Lock()
				id := a.profileRename.id
				a.mu.Unlock()
				return id
			}, func(id string) {
				if id == "" {
					return
				}
				a.mu.Lock()
				ren := a.profileRename
				a.mu.Unlock()
				a.profileRenameCard(ren)
			})

			ui.Dynamic(func() {
				a.prefsRev.Get()
				profiles := a.displayProfiles()
				if len(profiles) == 0 {
					if adding() {
						return
					}
					ui.Column().Key("profiles-empty").Style(
						s.Width(s.Fill), s.Padding(28, 20), s.Radius(cardRadius),
						s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
						s.Align(s.Center), s.Gap(8),
					).Children(func() {
						ui.Icon(barDisplay).Style(s.Width(28), s.Height(28), s.TextColor(s.Palette.TextMuted))
						ui.Text(L.ProfilesEmpty()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.Center), s.MaxWidth(420))
						addButton()
					})
					return
				}

				ui.Column().Key("profiles-list").Style(
					s.Width(s.Fill), s.Radius(cardRadius), s.Background(s.Palette.Surface),
					s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Overflow(s.Clip),
				).Children(func() {
					for i, prof := range profiles {
						prof := prof
						if i > 0 {
							ui.Divider()
						}
						defCount := a.profileDefaultDeviceCount(prof.ID)
						ui.Row().Key("profile-row-"+prof.ID).Style(
							s.Width(s.Fill), s.Padding(12, 16), s.Gap(14), s.Align(s.Center),
						).Children(func() {
							clickArea := ui.ButtonBase().Key("profile-open-"+prof.ID).Style(
								s.Grow(1), s.MinWidth(0), s.Radius(8), s.Padding(4, 6),
								s.Hover(s.Background(s.Palette.SurfaceHover)),
							).Label(prof.Name)
							clickArea.Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
									profileThumbnail(prof)
									ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
										ui.Text(prof.Name).Style(s.FontWeight(s.Semibold), s.SingleLine(true))
										summary := L.ProfilesSummary(strconv.Itoa(len(prof.Displays)), profileLayoutSummary(prof))
										ui.Text(summary).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
									})
									if defCount > 0 {
										ui.Box().Style(
											s.Padding(3, 8), s.Radius(999),
											s.Background(s.Palette.Accent.Alpha(0.14)),
										).Children(func() {
											ui.Text(L.ProfilesDefaultFor(defCount)).Style(
												s.FontSize(sizeSmall), toneTextColor(s.Palette.Accent), s.NoWrap(true),
											)
										})
									}
								})
							})
							clickArea.OnClick(func() {
								a.openProfileEditor(prof, false)
							})

							more := iconButtonBase("profile-more-"+prof.ID, rowMore, L.ActionMore())
							more.Menu(func(m *ui.Menu) {
								m.Item(L.ProfilesActionEdit()).OnClick(func() {
									a.openProfileEditor(prof, false)
								})
								m.Item(L.ActionRename()).OnClick(func() {
									a.mu.Lock()
									a.profileAdd = profileAddForm{}
									a.profileRename = profileRenameForm{id: prof.ID, name: prof.Name}
									a.mu.Unlock()
									a.bumpUI()
								})
								m.Item(L.ProfilesActionDuplicate()).OnClick(func() {
									a.duplicateDisplayProfile(prof.ID)
								})
								m.Separator()
								m.Item(L.ActionRemove()).Danger().OnClick(func() {
									a.deleteDisplayProfile(prof.ID)
								})
							})
						})
					}
				})
			})
		})
	})
}

// profileAddCard renders the inline Add profile card (name, display count 2–8,
// reference-size source, Cancel / Create & edit).
func (a *App) profileAddCard(add profileAddForm) {
	count := min(max(add.count, minProfileDisplays), maxProfileDisplays)
	sources := a.referenceSizeSources(count)
	selectedSrc := add.refSource
	srcKeys := make([]string, len(sources))
	srcLabels := make(map[string]string, len(sources))
	srcRefs := make(map[string][]DisplayRef, len(sources))
	foundSrc := false
	for i, src := range sources {
		srcKeys[i] = src.key
		srcLabels[src.key] = src.label
		srcRefs[src.key] = src.displays
		if src.key == selectedSrc {
			foundSrc = true
		}
	}
	if !foundSrc && len(sources) > 0 {
		selectedSrc = sources[0].key
	}

	nameSig := ui.NewSignal(add.name)
	srcSig := ui.NewSignal(selectedSrc)

	ui.Column().Key("profile-add-card").Style(
		s.Width(s.Fill), s.Padding(16), s.Gap(12), s.Radius(cardRadius),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Accent.Alpha(0.5)),
	).Children(func() {
		ui.Text(L.ProfilesAddTitle()).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(L.ProfilesName()).Style(s.Width(110), s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			ui.TextInput(nameSig).Placeholder(L.ProfilesNamePlaceholder()).OnChange(func() {
				a.mu.Lock()
				a.profileAdd.name = nameSig.Peek()
				a.mu.Unlock()
			}).Key("profile-add-name").Style(s.Grow(1))

		})
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(L.ProfilesDisplayCount()).Style(s.Width(110), s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Button("−").Key("profile-add-dec").Disabled(count <= minProfileDisplays).OnClick(func() {
					a.setProfileAddCount(count - 1)
				})
				ui.Text(strconv.Itoa(count)).Key("profile-add-count").Style(s.Width(28), s.TextAlign(s.Center), s.FontWeight(s.Semibold))
				ui.Button("+").Key("profile-add-inc").Disabled(count >= maxProfileDisplays).OnClick(func() {
					a.setProfileAddCount(count + 1)
				})
				ui.Textf("(%d–%d)", minProfileDisplays, maxProfileDisplays).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Text(L.ProfilesRefSizes()).Style(s.Width(110), s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			ui.SelectNamed(srcSig, srcKeys, func(k string) string { return srcLabels[k] }).Key("profile-add-ref").Style(s.Grow(1)).OnChange(func() {
				a.mu.Lock()
				a.profileAdd.refSource = srcSig.Peek()
				a.mu.Unlock()
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Justify(s.End)).Children(func() {
			ui.Button(L.ActionCancel()).Key("profile-add-cancel").OnClick(func() {
				a.mu.Lock()
				a.profileAdd = profileAddForm{}
				a.mu.Unlock()
				a.bumpUI()
			})
			ui.PrimaryButton(L.ProfilesCreateEdit()).Key("profile-add-create").Disabled(func() bool {
				return strings.TrimSpace(nameSig.Get()) == ""
			}).OnClick(func() {
				name := strings.TrimSpace(nameSig.Peek())
				if name == "" {
					return
				}
				refs := srcRefs[srcSig.Peek()]
				if len(refs) != count {
					refs = defaultDisplayRefs(count)
				}
				allIdx := make([]int, count)
				for i := range count {
					allIdx[i] = i
				}
				draft := DisplayProfile{
					ID:           newProfileID(),
					Name:         name,
					Displays:     slices.Clone(refs),
					Mismatch:     mismatchScale,
					WindowPlaces: windowPlacesBeside,
					Main: &ProfileNode{
						Pane: &ProfilePane{
							Displays: allIdx,
							Arrange:  profileArrangeRow,
							Size:     sizeOriginal,
						},
					},
				}
				a.mu.Lock()
				a.profileAdd = profileAddForm{}
				a.mu.Unlock()
				a.bumpUI()
				a.openProfileEditor(draft, true)
			})
		})
	})
}

// setProfileAddCount updates the Add profile display count stepper and picks a
// matching reference-size source for the new count.
func (a *App) setProfileAddCount(next int) {
	next = min(max(next, minProfileDisplays), maxProfileDisplays)
	sources := a.referenceSizeSources(next)
	defSrc := "1080p"
	if len(sources) > 0 {
		defSrc = sources[0].key
	}
	a.mu.Lock()
	a.profileAdd.count = next
	a.profileAdd.refSource = defSrc
	a.mu.Unlock()
	a.bumpUI()
}

// profileRenameCard renders the inline rename card for an existing profile.
func (a *App) profileRenameCard(ren profileRenameForm) {
	nameSig := ui.NewSignal(ren.name)
	ui.Column().Key("profile-rename-card").Style(
		s.Width(s.Fill), s.Padding(14), s.Gap(10), s.Radius(cardRadius),
		s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Accent.Alpha(0.5)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center)).Children(func() {
			ui.Text(L.ProfilesName()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			ui.TextInput(nameSig).Key("profile-rename-in").Style(s.Grow(1))
			ui.Button(L.ActionCancel()).Key("profile-rename-cancel").OnClick(func() {
				a.mu.Lock()
				a.profileRename = profileRenameForm{}
				a.mu.Unlock()
				a.bumpUI()
			})
			ui.PrimaryButton(L.RoutesDone()).Key("profile-rename-save").Disabled(func() bool {
				return strings.TrimSpace(nameSig.Get()) == ""
			}).OnClick(func() {
				if err := a.renameDisplayProfile(ren.id, nameSig.Peek()); err == nil {
					a.mu.Lock()
					a.profileRename = profileRenameForm{}
					a.mu.Unlock()
					a.bumpUI()
				}
			})
		})
	})
}

// profileThumbnail renders a compact schematic of a profile's main-window
// split tree and independent small windows.
func profileThumbnail(p DisplayProfile) {
	ui.Row().Key("prof-thumb-"+p.ID).Style(
		s.Width(profileThumbW), s.Height(profileThumbH), s.NoShrink(true),
		s.Gap(3), s.Align(s.Stretch),
	).Children(func() {
		if p.Main != nil {
			ui.Box().Style(
				s.Grow(2), s.Height(s.Fill), s.Padding(2), s.Radius(4),
				s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
			).Children(func() {
				profileThumbNode(p.Main)
			})
		}
		for i := 0; i < min(len(p.Windows), 3); i++ {
			ui.Box().Style(
				s.Grow(1), s.Height(s.Fill), s.Padding(2), s.Radius(4),
				s.Background(s.Palette.Accent.Alpha(0.14)), s.BorderWidth(1), s.BorderColor(s.Palette.Accent.Alpha(0.5)),
			)
		}
	})
}

// profileThumbNode recursively draws the main-window split schematic inside a thumbnail.
func profileThumbNode(n *ProfileNode) {
	if n == nil {
		return
	}
	if n.Pane != nil {
		ui.Box().Style(
			s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Radius(2),
			s.Background(s.Palette.Accent.Alpha(0.24)),
		)
		return
	}
	if n.Split == profileSplitRow {
		ui.Row().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Gap(2)).Children(func() {
			profileThumbNode(n.A)
			profileThumbNode(n.B)
		})
		return
	}
	ui.Column().Style(s.Grow(1), s.Width(s.Fill), s.Height(s.Fill), s.Gap(2)).Children(func() {
		profileThumbNode(n.A)
		profileThumbNode(n.B)
	})
}

// ---- Profile editor window --------------------------------------------------

// profileEditor holds the isolated UI state of the Profile editor window so
// opening or closing it never touches App's main-window signal tree.
type profileEditor struct {
	app   *App
	win   *mygo.Window
	isNew bool

	mu            sync.Mutex
	draft         DisplayProfile
	selDisp       int
	refResetGen   uint64
	selPane       profilePaneLoc
	advOpen       bool
	dragDisp      int // >= 0 while dragging display index from strip or pane
	dragFromPane  *profilePaneLoc
	dragPt        ui.Point
	hoverPane     *profilePaneLoc
	hoverStrip    bool
	resizeDisp    int // >= 0 while dragging corner resize handle on reference tile
	resizeStartX  float32
	resizeStartSc float32
	paneDragDisp  int // >= 0 while rearranging inside a custom pane canvas
	paneDragLoc   profilePaneLoc
	paneDragStart ui.Point
	paneTileStart [2]float32
	paneDragOrig  map[int][2]float32
	paneDragScale float32
	stripBounds   ui.Rect
	refTileRects  []ui.Rect
	paneBounds    map[profilePaneLoc]ui.Rect
	paneCanvasBox map[profilePaneLoc]ui.Rect

	sigOnce sync.Once
	rev     *ui.Signal[uint64]
	dragRev *ui.Signal[uint64]
}

// ensureSigs initializes the editor's own isolated signals once.
func (ed *profileEditor) ensureSigs() {
	ed.sigOnce.Do(func() {
		ed.rev = ui.NewSignal[uint64](0)
		ed.dragRev = ui.NewSignal[uint64](0)
	})
}

// bump triggers a redraw of the editor structure.
func (ed *profileEditor) bump() {
	ed.ensureSigs()
	bumpSignal(ed.rev)
}

// bumpDrag triggers a lightweight redraw of active drag/resize overlays.
func (ed *profileEditor) bumpDrag() {
	ed.ensureSigs()
	bumpSignal(ed.dragRev)
}

// newProfileEditor constructs a profileEditor for draft without creating an OS
// window (used by both openProfileEditor and headless ui.NewTester tests).
func newProfileEditor(a *App, draft DisplayProfile, isNew bool) *profileEditor {
	cp := cloneProfile(draft)
	if cp.Mismatch == "" {
		cp.Mismatch = mismatchScale
	}
	if cp.WindowPlaces == "" {
		cp.WindowPlaces = windowPlacesBeside
	}
	var firstLoc profilePaneLoc
	if all := profileAllPanes(&cp); len(all) > 0 {
		firstLoc = all[0].loc
	}
	return &profileEditor{
		app:           a,
		isNew:         isNew,
		draft:         cp,
		selDisp:       0,
		selPane:       firstLoc,
		dragDisp:      -1,
		resizeDisp:    -1,
		paneDragDisp:  -1,
		paneBounds:    map[profilePaneLoc]ui.Rect{},
		paneCanvasBox: map[profilePaneLoc]ui.Rect{},
	}
}

// openProfileEditor opens (or replaces) the standalone Profile editor window.
// Side effects: creates a native window excluded from capture unless Security
// allows it; call on the main thread.
func (a *App) openProfileEditor(draft DisplayProfile, isNew bool) {
	a.mu.Lock()
	prev := a.profEdit
	showCapture := a.prefs.ShowInCapture
	a.mu.Unlock()
	if prev != nil && prev.win != nil {
		prev.win.Close()
	}

	ed := newProfileEditor(a, draft, isNew)
	win := mygo.NewWindow(TitleBarOptions(mygo.WindowOptions{
		Title:           L.ProfileEditorTitle(draft.Name),
		Width:           profileEditorW,
		Height:          profileEditorH,
		MinWidth:        profileEditorMinW,
		MinHeight:       profileEditorMinH,
		AutoHideMenuBar: true,
		Hidden:          true,
		Content:         ui.View(ed.view),
	}))
	ed.win = win
	win.SetContentProtection(!showCapture)
	win.OnClosed(func() {
		a.mu.Lock()
		if a.profEdit == ed {
			a.profEdit = nil
		}
		a.mu.Unlock()
	})
	a.mu.Lock()
	a.profEdit = ed
	a.mu.Unlock()
	win.Show()
	win.Focus()
}

// close dismisses the Profile editor window if open.
func (ed *profileEditor) close() {
	if ed.win != nil {
		ed.win.Close()
	}
}

// save validates and saves the editor's draft into App preferences and closes
// the editor window.
func (ed *profileEditor) save() bool {
	ed.mu.Lock()
	draft := cloneProfile(ed.draft)
	ed.mu.Unlock()
	if ed.app != nil {
		if err := ed.app.saveDisplayProfile(draft); err != nil {
			return false
		}
		ed.app.update(func() {
			ed.app.setToast(L.ProfilesSaved(), false)
		})
	}
	ed.close()
	return true
}

// view draws the complete Profile editor window: Kyokai's unified drag header
// (with Cancel/Done and platform window controls), the profile name field,
// upper Reference displays strip + inspector + mismatch radio, and lower
// Session windows workspace + small-window placement + Advanced allow gaps.
func (ed *profileEditor) view() {
	ed.ensureSigs()
	c := ui.Current()
	c.SetThemes(readableTheme(ui.LightTheme()), readableTheme(ui.DarkTheme()))
	c.Root().Style(s.Background(func() s.Color {
		if c.Vibrancy().Get() {
			return s.Transparent
		}
		return s.Palette.Surface
	}))
	root := ui.Box().Key("pe-root").Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background),
	)

	root.OnPointer(func(ev ui.PointerEvent) {
		ed.handleRootPointer(ev)
	})

	root.Children(func() {
		ui.Column().Key("pe-frame").Style(
			s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0),
		).Children(func() {
			ed.windowHeaderView()
			ui.Divider()
			ui.ScrollView().Key("pe-scroll").Style(
				s.Grow(1), s.Basis(0), s.Width(s.Fill), s.MinHeight(0), s.Padding(profileEditorPad), s.Gap(16),
			).Children(func() {
				// 1. Profile name row.
				ed.topBarView()
				ui.Divider()
				// 2. Upper section: Reference displays strip + selected inspector + mismatch policy.
				ed.referenceSectionView()
				ui.Divider()
				// 3. Lower section: Session windows + split/window actions + small-window placement + Advanced.
				ed.sessionWindowsSectionView()
			})
		})

		// Floating drag ghost pill while dragging a display across strip/panes.
		ui.Dynamic(func() {
			ed.dragRev.Get()
			ed.mu.Lock()
			di, pt := ed.dragDisp, ed.dragPt
			ed.mu.Unlock()
			if di < 0 {
				return
			}
			ui.Box().Key("pe-drag-ghost").Style(
				s.Position(s.Absolute), s.Left(pt.X-28), s.Top(pt.Y-18),
				s.Padding(6, 12), s.Radius(8),
				s.Background(s.Palette.Accent), s.Shadow(s.BoxShadow{X: 0, Y: 4, Blur: 14, Color: s.RGBA(0, 0, 0, 0.3)}),
			).PassThrough(true).Children(func() {
				ui.Text(L.ProfileEditorSelected(strconv.Itoa(di+1))).Style(
					s.FontSize(sizeSmall), s.FontWeight(s.Bold), s.TextColor(s.Hex("#ffffff")), s.NoWrap(true),
				)
			})
		})
	})
}

// windowHeaderView renders Kyokai's unified custom title bar for the standalone
// Profile editor window: macOS traffic-light clearance, draggable title area,
// Cancel/Done actions, and Windows/Linux window buttons.
func (ed *profileEditor) windowHeaderView() {
	c := ui.Current()
	head := ui.Row().Key("pe-header").Style(
		s.Width(s.Fill),
		s.Height(func() float32 {
			h, _, _ := titleBarMetrics(c.TitleBar().Get(), paneHeaderH, paneButton)
			return h
		}),
		s.NoShrink(true),
		s.Padding(func() s.Edges {
			bar := c.TitleBar().Get()
			left := float32(14)
			var topP, botP float32
			if bar.Left > 0 {
				left = bar.Left + 10
				_, topP, botP = titleBarMetrics(bar, paneHeaderH, paneButton)
			}
			return s.Edges{Top: topP, Right: 8, Bottom: botP, Left: left}
		}),
		s.Gap(8), s.Align(s.Center),
		s.Background(s.Palette.Background),
	).DragWindow()
	head.Children(func() {
		ui.Icon(barDisplay).Style(s.FontSize(navIconSize), s.TextColor(s.Palette.TextMuted))
		ui.Box().Style(s.MinWidth(0), s.MaxWidth(360), s.Overflow(s.Clip)).Children(func() {
			ui.Text(func() string {
				ed.rev.Get()
				ed.mu.Lock()
				name := ed.draft.Name
				ed.mu.Unlock()
				return L.ProfileEditorTitle(name)
			}).Key("pe-win-title").Style(s.FontSize(sizeBody), s.FontWeight(s.Bold), s.SingleLine(true))
		})
		ui.Box().Key("pe-header-drag").Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(s.Fill)).DragWindow()
		ui.Button(L.ActionCancel()).Key("pe-cancel").OnClick(func() {
			ed.close()
		})
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			st := profileDraftCheck(&ed.draft)
			ed.mu.Unlock()
			ui.PrimaryButton(L.RoutesDone()).Key("pe-done").Disabled(!st.valid).OnClick(func() {
				ed.save()
			})
		})
		windowButtons("pe-win", ed.win, false)
	})
}

// topBarView renders the profile name field at the top of the editor body.
func (ed *profileEditor) topBarView() {
	ed.mu.Lock()
	initName := ed.draft.Name
	ed.mu.Unlock()
	nameSig := ui.NewSignal(initName)

	ui.Row().Key("pe-top").Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
		ui.Text(L.ProfilesName()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
		ui.TextInput(nameSig).Placeholder(L.ProfilesNamePlaceholder()).OnChange(func() {
			next := nameSig.Peek()
			ed.mu.Lock()
			ed.draft.Name = next
			win := ed.win
			ed.mu.Unlock()
			if win != nil {
				win.SetTitle(L.ProfileEditorTitle(next))
			}
			ed.bump()
		}).Key("pe-name").Style(s.Width(320))

	})
}

// computeRefStripTiles lays out reference display tiles inside the strip's
// inner width/height so both rendering and hit-testing on the permanently
// mounted strip element agree on exact tile positions.
func computeRefStripTiles(displays []DisplayRef, stripW, stripH float32) []ui.Rect {
	if len(displays) == 0 {
		return nil
	}
	const pad float32 = 10
	const tileGap float32 = 12
	var maxH float32 = 1080
	for _, d := range displays {
		if sh := float32(d.H) * normalizeRefScale(d.Scale); sh > maxH {
			maxH = sh
		}
	}
	availH := max(stripH-28, profileTileMinH)
	if stripH <= 0 {
		availH = profileRefStripH - 28
	}
	ws := make([]float32, len(displays))
	hs := make([]float32, len(displays))
	var totalW float32
	for i, d := range displays {
		sc := normalizeRefScale(d.Scale)
		tw := min(max(float32(d.W)*sc/maxH*availH, profileTileMinW), 170)
		th := min(max(float32(d.H)*sc/maxH*availH, profileTileMinH), availH)
		ws[i], hs[i] = tw, th
		totalW += tw
		if i > 0 {
			totalW += tileGap
		}
	}
	innerW := max(stripW-2*pad, totalW)
	innerH := max(stripH-2*pad, availH)
	x := pad + (innerW-totalW)/2
	rects := make([]ui.Rect, len(displays))
	for i := range displays {
		y := pad + (innerH-hs[i])/2
		rects[i] = ui.Rect{X: x, Y: y, W: ws[i], H: hs[i]}
		x += ws[i] + tileGap
	}
	return rects
}

// profileStructureKey encodes the structural topology of p (main split tree
// shape and number of independent windows) so pe-workspace only rebuilds on
// topology changes and keeps pane canvases mounted across drags and edits.
func profileStructureKey(p *DisplayProfile) string {
	var b strings.Builder
	var walk func(n *ProfileNode)
	walk = func(n *ProfileNode) {
		if n == nil {
			b.WriteByte('_')
			return
		}
		if n.Pane != nil {
			b.WriteByte('L')
			return
		}
		if n.Split == profileSplitRow {
			b.WriteByte('R')
		} else {
			b.WriteByte('C')
		}
		b.WriteByte('(')
		walk(n.A)
		b.WriteByte(',')
		walk(n.B)
		b.WriteByte(')')
	}
	walk(p.Main)
	fmt.Fprintf(&b, "|w=%d", len(p.Windows))
	return b.String()
}

// referenceSectionView renders the upper Reference displays area, selected
// display W×H / Rotate / Scale inspector, and Mismatch policy radio group.
func (ed *profileEditor) referenceSectionView() {
	c := ui.Current()
	ui.Column().Key("pe-ref-sec").Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			n := len(ed.draft.Displays)
			ed.mu.Unlock()
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
					ui.Text(L.ProfileEditorRefHeading()).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
					ui.Text(L.ProfileEditorRefNote()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				})
				ui.MenuButton(L.ProfileEditorResetSizes(), func(m *ui.Menu) {
					var sources []referenceSizeSource
					if ed.app != nil {
						sources = ed.app.referenceSizeSources(n)
					} else {
						sources = []referenceSizeSource{{key: "1080p", label: L.ProfilesRef1080p(), displays: defaultDisplayRefs(n)}}
					}
					for _, src := range sources {
						src := src
						m.Item(src.label).OnClick(func() {
							ed.mu.Lock()
							if len(src.displays) == len(ed.draft.Displays) {
								ed.draft.Displays = slices.Clone(src.displays)
								ed.refResetGen++
							}
							ed.mu.Unlock()
							ed.bump()
						})
					}
				}).Key("pe-reset-sizes")
			})
		})

		// Reference displays horizontal strip. Pointer handling lives on the
		// permanently mounted strip element so drags and corner resizes never
		// lose pointer capture when tile visuals update.
		strip := ui.Box().Key("pe-ref-strip").Style(
			s.Width(s.Fill), s.Height(profileRefStripH),
			s.Radius(func() float32 { return c.Theme().Radius }),
			s.Background(s.Palette.Surface),
			s.BorderWidth(1),
			s.BorderColor(func() s.Color {
				ed.dragRev.Get()
				ed.mu.Lock()
				hv := ed.hoverStrip
				ed.mu.Unlock()
				if hv {
					return s.Palette.Accent
				}
				return s.Palette.Border
			}),
			s.Overflow(s.Clip),
		)
		stripSz := strip.Size()
		ui.Watch(stripSz.Get, func(ui.Size, ui.Size) {
			b := strip.LayoutBounds()
			ed.mu.Lock()
			ed.stripBounds = b
			ed.mu.Unlock()
		})
		strip.OnPointer(func(ev ui.PointerEvent) {
			sb := strip.LayoutBounds()
			gx, gy := sb.X+ev.X, sb.Y+ev.Y
			switch ev.Kind {
			case ui.PointerPress:
				ed.mu.Lock()
				ed.stripBounds = sb
				rects := ed.refTileRects
				if len(rects) != len(ed.draft.Displays) {
					rects = computeRefStripTiles(ed.draft.Displays, sb.W, sb.H)
					ed.refTileRects = rects
				}
				hitIdx := -1
				var hitRect ui.Rect
				for i, r := range rects {
					if ev.X >= r.X && ev.X <= r.X+r.W && ev.Y >= r.Y && ev.Y <= r.Y+r.H {
						hitIdx = i
						hitRect = r
						break
					}
				}
				if hitIdx >= 0 {
					ed.selDisp = hitIdx
					// Bottom-right corner resizes the reference tile scale.
					if ev.X >= hitRect.X+hitRect.W-profileResizeHit && ev.Y >= hitRect.Y+hitRect.H-profileResizeHit {
						ed.resizeDisp = hitIdx
						ed.resizeStartX = gx
						ed.resizeStartSc = normalizeRefScale(ed.draft.Displays[hitIdx].Scale)
					} else {
						ed.dragDisp = hitIdx
						ed.dragFromPane = nil
						ed.dragPt = ui.Point{X: gx, Y: gy}
					}
				}
				ed.mu.Unlock()
				if hitIdx >= 0 {
					ed.bump()
					ed.bumpDrag()
				}
			case ui.PointerMove:
				ed.handleRootPointer(ui.PointerEvent{Kind: ui.PointerMove, X: gx, Y: gy})
			case ui.PointerRelease, ui.PointerCancel:
				ed.handleRootPointer(ui.PointerEvent{Kind: ev.Kind, X: gx, Y: gy})
			}
		})
		strip.Children(func() {
			ui.Dynamic(func() {
				ed.rev.Get()
				sz := stripSz.Get()
				b := strip.LayoutBounds()
				ed.mu.Lock()
				ed.stripBounds = b
				draft := cloneProfile(ed.draft)
				selDisp := ed.selDisp
				rects := computeRefStripTiles(draft.Displays, sz.Width, sz.Height)
				ed.refTileRects = rects
				ed.mu.Unlock()

				for i, d := range draft.Displays {
					r := rects[i]
					placed, isPlaced := profileDisplayPlacement(&draft, i)
					isSel := i == selDisp

					bg := s.Palette.Background
					border := s.Palette.Border
					var bw float32 = 1.5
					if isSel {
						border = s.Palette.Accent
						bg = s.Palette.Accent.Alpha(0.10)
						bw = 2
					}
					if isPlaced {
						bg = s.Palette.SurfaceHover.Alpha(0.6)
					}

					ui.Box().Key("pe-ref-tile-"+strconv.Itoa(i)).Style(
						s.Position(s.Absolute),
						s.Left(r.X), s.Top(r.Y), s.Width(r.W), s.Height(r.H),
						s.Radius(6), s.Background(bg),
						s.BorderWidth(bw), s.BorderColor(border),
					).PassThrough(true).Children(func() {
						ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(1)).PassThrough(true).Children(func() {
							ui.Text(strconv.Itoa(i+1)).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
							if r.W >= 68 && r.H >= 42 {
								ui.Textf("%d×%d", d.W, d.H).Style(s.FontSize(sizeSmall-1), s.TextColor(s.Palette.TextMuted))
							}
							if isPlaced && r.H >= 56 {
								badge := L.ProfileEditorPlacedIn(placed.label)
								if r.W < 68 {
									if placed.loc.inMain {
										badge = string(rune('A' + max(slices.IndexFunc(profileMainLeaves(draft.Main), func(e profilePaneEntry) bool { return e.loc == placed.loc }), 0)))
									} else {
										badge = "W" + strconv.Itoa(placed.loc.winIdx+1)
									}
								}
								ui.Text(badge).Style(s.FontSize(sizeSmall-2), toneTextColor(s.Palette.Accent), s.SingleLine(true))
							}
						})
						// Corner resize handle indicator on selected tile.
						if isSel {
							ui.Box().Style(
								s.Position(s.Absolute), s.Right(2), s.Bottom(2),
								s.Width(8), s.Height(8), s.Radius(2),
								s.Background(s.Palette.Accent),
							).PassThrough(true)
						}
					})
				}
			})
		})

		// Selected display inspector row (W × H, Rotate, Scale reset).
		// Keyed only on (selDisp, refResetGen) so typing W/H never rebuilds the TextInput.
		ui.DynamicOn(func() [2]uint64 {
			ed.rev.Get()
			ed.mu.Lock()
			idx := ed.selDisp
			if idx < 0 || idx >= len(ed.draft.Displays) {
				idx = 0
			}
			gen := ed.refResetGen
			ed.mu.Unlock()
			return [2]uint64{uint64(idx), gen}
		}, func(key [2]uint64) {
			idx := int(key[0])
			ed.mu.Lock()
			if idx < 0 || idx >= len(ed.draft.Displays) {
				idx = 0
			}
			d := ed.draft.Displays[idx]
			ed.mu.Unlock()

			wSig := ui.NewSignal(strconv.Itoa(d.W))
			hSig := ui.NewSignal(strconv.Itoa(d.H))

			ui.Row().Key("pe-ref-inspect-"+strconv.Itoa(idx)).Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(L.ProfileEditorSelected(strconv.Itoa(idx+1))+":").Style(s.FontSize(sizeSmall), s.FontWeight(s.Semibold))
				ui.Text(L.ProfileEditorWidth()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				ui.TextInput(wSig).OnChange(func() {
					if v, err := strconv.Atoi(strings.TrimSpace(wSig.Peek())); err == nil && v >= profileRefMinW && v <= profileRefMaxW {
						ed.mu.Lock()
						if idx < len(ed.draft.Displays) {
							ed.draft.Displays[idx].W = v
						}
						ed.mu.Unlock()
						ed.bump()
					}
				}).Key("pe-disp-w").Style(s.Width(profileDimInputW))

				ui.Text("×").Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				ui.Text(L.ProfileEditorHeight()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				ui.TextInput(hSig).OnChange(func() {
					if v, err := strconv.Atoi(strings.TrimSpace(hSig.Peek())); err == nil && v >= profileRefMinH && v <= profileRefMaxH {
						ed.mu.Lock()
						if idx < len(ed.draft.Displays) {
							ed.draft.Displays[idx].H = v
						}
						ed.mu.Unlock()
						ed.bump()
					}
				}).Key("pe-disp-h").Style(s.Width(profileDimInputW))

				ui.Button(L.ProfileEditorRotate()).Key("pe-disp-rotate").OnClick(func() {
					ed.mu.Lock()
					if idx < len(ed.draft.Displays) {
						cur := ed.draft.Displays[idx]
						ed.draft.Displays[idx].W, ed.draft.Displays[idx].H = cur.H, cur.W
						ed.refResetGen++
					}
					ed.mu.Unlock()
					ed.bump()
				})
				ui.Dynamic(func() {
					ed.rev.Get()
					ed.mu.Lock()
					var sc float32 = 1
					if idx < len(ed.draft.Displays) {
						sc = normalizeRefScale(ed.draft.Displays[idx].Scale)
					}
					ed.mu.Unlock()
					scPct := int(math.Round(float64(sc * 100)))
					if scPct != 100 {
						ui.Button(fmt.Sprintf("%d%% → %s", scPct, L.ProfileEditorScaleReset())).Key("pe-disp-scale-reset").OnClick(func() {
							ed.mu.Lock()
							if idx < len(ed.draft.Displays) {
								ed.draft.Displays[idx].Scale = 1
								ed.refResetGen++
							}
							ed.mu.Unlock()
							ed.bump()
						})
					}
				})
			})
		})

		// Mismatch policy radio row.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			mis := ed.draft.Mismatch
			ed.mu.Unlock()
			if mis == "" {
				mis = mismatchScale
			}
			misSig := ui.NewSignal(mis)
			ui.Row().Key("pe-mismatch-row").Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(L.ProfileEditorMismatch()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				ui.Radio(misSig, mismatchScale, L.ProfileEditorMismatchScale()).Key("pe-mismatch-scale").OnChange(func() {
					ed.mu.Lock()
					ed.draft.Mismatch = misSig.Peek()
					ed.mu.Unlock()
					ed.bump()
				})
				ui.Radio(misSig, mismatchFit, L.ProfileEditorMismatchFit()).Key("pe-mismatch-fit").OnChange(func() {
					ed.mu.Lock()
					ed.draft.Mismatch = misSig.Peek()
					ed.mu.Unlock()
					ed.bump()
				})
			})
		})
	})
}

// sessionWindowsSectionView renders the lower Session windows controls, main
// split tree + independent small windows, status counter, small-window
// placement radio, and Advanced allow-gaps switch.
func (ed *profileEditor) sessionWindowsSectionView() {
	ui.Column().Key("pe-sess-sec").Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		// Header + action buttons.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			draft := cloneProfile(ed.draft)
			selPane := ed.selPane
			ed.mu.Unlock()

			total := profileTotalPanes(&draft)
			maxTotal := len(draft.Displays)
			canSplit := canSplitProfilePane(&draft, selPane)
			canAddWin := total < maxTotal

			ui.Row().Key("pe-sess-head").Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(L.ProfileEditorSessions()).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
				ui.Row().Style(s.Grow(1))
				ui.Button(L.ProfileEditorSplitRight()).Key("pe-split-right").Disabled(!canSplit).OnClick(func() {
					ed.mu.Lock()
					if next, ok := splitProfilePane(&ed.draft, ed.selPane, profileSplitRow); ok {
						ed.selPane = next
					}
					ed.mu.Unlock()
					ed.bump()
				})
				ui.Button(L.ProfileEditorSplitDown()).Key("pe-split-down").Disabled(!canSplit).OnClick(func() {
					ed.mu.Lock()
					if next, ok := splitProfilePane(&ed.draft, ed.selPane, profileSplitCol); ok {
						ed.selPane = next
					}
					ed.mu.Unlock()
					ed.bump()
				})
				ui.Button(L.ProfileEditorAddWindow()).Key("pe-add-window").Disabled(!canAddWin).OnClick(func() {
					ed.mu.Lock()
					if next, ok := addProfileWindow(&ed.draft); ok {
						ed.selPane = next
					}
					ed.mu.Unlock()
					ed.bump()
				})
				if draft.Main != nil {
					ui.Button(L.ProfileEditorAllWindows()).Key("pe-all-windows").OnClick(func() {
						ed.mu.Lock()
						if next, ok := convertProfileAllInWindows(&ed.draft); ok {
							ed.selPane = next
						}
						ed.mu.Unlock()
						ed.bump()
					})
				} else {
					ui.Button(L.ProfileEditorAddMain()).Key("pe-add-main").OnClick(func() {
						ed.mu.Lock()
						if next, ok := addProfileMainPane(&ed.draft); ok {
							ed.selPane = next
						}
						ed.mu.Unlock()
						ed.bump()
					})
				}
			})
		})

		// Session windows area: keyed ONLY on structural topology so pane
		// canvases stay permanently mounted across drags, resizes, and clicks.
		ui.DynamicOn(func() string {
			ed.rev.Get()
			ed.mu.Lock()
			defer ed.mu.Unlock()
			return profileStructureKey(&ed.draft)
		}, func(string) {
			ed.mu.Lock()
			draft := cloneProfile(ed.draft)
			ed.paneBounds = map[profilePaneLoc]ui.Rect{}
			ed.paneCanvasBox = map[profilePaneLoc]ui.Rect{}
			ed.mu.Unlock()

			ui.Row().Key("pe-workspace").Style(
				s.Width(s.Fill), s.MinHeight(profileWorkspaceMinH), s.Gap(12), s.Align(s.Stretch),
			).Children(func() {
				if draft.Main != nil {
					ui.Column().Key("pe-main-frame").Style(
						s.Grow(2), s.MinWidth(320), s.Padding(10), s.Gap(8),
						s.Radius(cardRadius), s.Background(s.Palette.Surface),
						s.BorderWidth(1), s.BorderColor(s.Palette.Border),
					).Children(func() {
						ui.Text(L.ProfileEditorMainWindow()).Style(s.FontSize(sizeSmall), s.FontWeight(s.Semibold), s.TextColor(s.Palette.TextMuted))
						ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(210)).Children(func() {
							ed.splitNodeView(draft.Main, "")
						})
					})
				}
				if len(draft.Windows) > 0 {
					ui.Row().Key("pe-small-wins").Style(
						s.Grow(func() float32 {
							if draft.Main == nil {
								return 1
							}
							return 0
						}),
						s.Gap(10), s.Align(s.Stretch), s.Wrap(true),
					).Children(func() {
						for wi := range draft.Windows {
							loc := profilePaneLoc{inMain: false, winIdx: wi}
							label := L.ProfileEditorWindowLabel(strconv.Itoa(wi + 1))
							ui.Box().Key("pe-win-wrap-"+strconv.Itoa(wi)).Style(
								s.Width(profileSmallWinW), s.MinHeight(profileWorkspaceMinH),
								s.Grow(func() float32 {
									if draft.Main == nil {
										return 1
									}
									return 0
								}),
							).Children(func() {
								ed.paneCardView(&draft, loc, label, draft.Windows[wi].Pane)
							})
						}
					})
				}
			})
		})

		// Status bar, small-window placement, and Advanced disclosure.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			draft := cloneProfile(ed.draft)
			advOpen := ed.advOpen
			ed.mu.Unlock()

			total := profileTotalPanes(&draft)
			maxTotal := len(draft.Displays)
			st := profileDraftCheck(&draft)

			ui.Row().Key("pe-status").Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.Text(L.ProfileEditorWindowLimit(strconv.Itoa(maxTotal), strconv.Itoa(total))).Style(
					s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted),
				)
				if !st.valid && st.message != "" {
					ui.Text("· "+st.message).Key("pe-validation-msg").Style(
						s.FontSize(sizeSmall), toneTextColor(s.Palette.Warning),
					)
				}
			})

			hasSmallWins := len(draft.Windows) > 0
			wp := draft.WindowPlaces
			if wp == "" {
				wp = windowPlacesBeside
			}
			wpSig := ui.NewSignal(wp)
			ui.Column().Key("pe-win-places").Style(
				s.Width(s.Fill), s.Padding(12, 14), s.Gap(6), s.Radius(cardRadius),
				s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center), s.Wrap(true)).Children(func() {
					ui.Text(L.ProfileEditorWinPlaces()).Style(s.FontSize(sizeSmall), s.FontWeight(s.Semibold))
					ui.Radio(wpSig, windowPlacesBeside, L.ProfileEditorWinBeside()).Key("pe-wp-beside").Disabled(!hasSmallWins).OnChange(func() {
						ed.mu.Lock()
						ed.draft.WindowPlaces = wpSig.Peek()
						ed.mu.Unlock()
						ed.bump()
					})
					ui.Radio(wpSig, windowPlacesLast, L.ProfileEditorWinLast()).Key("pe-wp-last").Disabled(!hasSmallWins).OnChange(func() {
						ed.mu.Lock()
						ed.draft.WindowPlaces = wpSig.Peek()
						ed.mu.Unlock()
						ed.bump()
					})
				})
				note := L.ProfileEditorWinLastNote()
				if !hasSmallWins {
					note = L.ProfileEditorWinPlacesHint()
				}
				ui.Text(note).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
			})

			ui.Column().Key("pe-advanced").Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Start)).Children(func() {
				arrow := "▸ "
				if advOpen {
					arrow = "▾ "
				}
				ui.Button(arrow + L.ProfileEditorAdvanced()).Key("pe-adv-toggle").OnClick(func() {
					ed.mu.Lock()
					ed.advOpen = !ed.advOpen
					ed.mu.Unlock()
					ed.bump()
				})
				if advOpen {
					gapSig := ui.NewSignal(draft.AllowGap)
					ui.Row().Key("pe-adv-body").Style(s.Padding(4, 8), s.Align(s.Center)).Children(func() {
						ui.Switch(gapSig, L.ProfileEditorAllowGaps()).Key("pe-allow-gaps").OnChange(func() {
							ed.mu.Lock()
							ed.draft.AllowGap = gapSig.Peek()
							ed.mu.Unlock()
							ed.bump()
						})
					})
				}
			})
		})
	})
}

// splitNodeView recursively renders the main-window split tree with draggable
// split dividers updating the draft's split ratios.
func (ed *profileEditor) splitNodeView(node *ProfileNode, path string) {
	if node == nil {
		return
	}
	if node.Pane != nil {
		ed.mu.Lock()
		draft := cloneProfile(ed.draft)
		ed.mu.Unlock()
		loc := profilePaneLoc{inMain: true, path: path}
		label := L.ProfileEditorPaneLabel("A")
		for _, e := range profileMainLeaves(draft.Main) {
			if e.loc == loc {
				label = e.label
				break
			}
		}
		ed.paneCardView(&draft, loc, label, *node.Pane)
		return
	}
	pct := node.Ratio * 100
	if pct < 10 || pct > 90 {
		pct = 50
	}
	ratioSig := ui.NewSignal(pct)
	ui.Watch(ratioSig.Get, func(v, prev float32) {
		if v == prev {
			return
		}
		r := min(max(v/100, profileSplitMinRat), profileSplitMaxRat)
		ed.mu.Lock()
		if cur, _, _ := profileNodeAt(ed.draft.Main, path); cur != nil && cur.Pane == nil {
			cur.Ratio = r
		}
		ed.mu.Unlock()
	})
	first := func() { ed.splitNodeView(node.A, path+"a") }
	second := func() { ed.splitNodeView(node.B, path+"b") }
	if node.Split == profileSplitRow {
		ui.SplitPercent(ratioSig, first, second).Key("pe-split-r-"+path).Style(s.Width(s.Fill), s.Height(s.Fill))
	} else {
		ui.SplitVerticalPercent(ratioSig, first, second).Key("pe-split-c-"+path).Style(s.Width(s.Fill), s.Height(s.Fill))
	}
}

// paneCardView renders one session pane card (main split leaf or independent
// window) with its display canvas, drag-to-arrange / drag-between-panes, and
// per-pane Arrange & Size controls.
func (ed *profileEditor) paneCardView(draft *DisplayProfile, loc profilePaneLoc, label string, _ ProfilePane) {
	total := profileTotalPanes(draft)
	keySuffix := "m-" + loc.path
	if !loc.inMain {
		keySuffix = "w-" + strconv.Itoa(loc.winIdx)
	}

	card := ui.Column().Key("pe-pane-"+keySuffix).Style(
		s.Width(s.Fill), s.Height(s.Fill), s.Padding(8), s.Gap(6),
		s.Radius(8), s.Background(s.Palette.Background),
		s.BorderWidth(func() float32 {
			ed.rev.Get()
			ed.dragRev.Get()
			ed.mu.Lock()
			selected := ed.selPane == loc
			hv := ed.hoverPane != nil && *ed.hoverPane == loc
			ed.mu.Unlock()
			if selected || hv {
				return 2
			}
			return 1
		}),
		s.BorderColor(func() s.Color {
			ed.rev.Get()
			ed.dragRev.Get()
			ed.mu.Lock()
			selected := ed.selPane == loc
			hv := ed.hoverPane != nil && *ed.hoverPane == loc
			ed.mu.Unlock()
			if hv || selected {
				return s.Palette.Accent
			}
			return s.Palette.Border
		}),
	)
	cardSz := card.Size()
	ui.Watch(cardSz.Get, func(ui.Size, ui.Size) {
		b := card.LayoutBounds()
		ed.mu.Lock()
		ed.paneBounds[loc] = b
		ed.mu.Unlock()
	})
	card.OnClick(func() {
		ed.mu.Lock()
		ed.selPane = loc
		ed.mu.Unlock()
		ed.bump()
	})

	card.Children(func() {
		// Pane header: label + remove button.
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(4)).Children(func() {
			ui.Text(label).Style(s.FontSize(sizeSmall), s.FontWeight(s.Semibold), s.Grow(1), s.SingleLine(true))
			if total > 1 {
				iconButton("pe-pane-rm-"+keySuffix, paneClose, L.ActionRemove(), func() {
					ed.mu.Lock()
					if next, ok := removeProfilePane(&ed.draft, loc); ok {
						ed.selPane = next
					}
					ed.mu.Unlock()
					ed.bump()
				})
			}
		})

		// Interactive mini-canvas showing assigned displays or drop prompt.
		canvas := ui.Box().Key("pe-pane-canvas-"+keySuffix).Style(
			s.Grow(1), s.Width(s.Fill), s.MinHeight(120), s.Radius(6),
			s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
			s.Overflow(s.Clip),
		)
		canvasSz := canvas.Size()
		ui.Watch(canvasSz.Get, func(ui.Size, ui.Size) {
			b := canvas.LayoutBounds()
			ed.mu.Lock()
			ed.paneCanvasBox[loc] = b
			ed.paneBounds[loc] = card.LayoutBounds()
			ed.mu.Unlock()
		})

		canvas.OnPointer(func(ev ui.PointerEvent) {
			ed.handlePaneCanvasPointer(loc, canvas.LayoutBounds(), ev)
		})

		canvas.Children(func() {
			ui.Dynamic(func() {
				ed.rev.Get()
				ed.dragRev.Get()
				sz := canvasSz.Get()
				cb := canvas.LayoutBounds()
				ed.mu.Lock()
				ed.paneCanvasBox[loc] = cb
				ed.paneBounds[loc] = card.LayoutBounds()
				curDraft := cloneProfile(ed.draft)
				curPanePtr := profilePanePtr(&curDraft, loc)
				ed.mu.Unlock()
				if curPanePtr == nil {
					return
				}
				if len(curPanePtr.Displays) == 0 {
					// Empty drop target + quick place button for first unplaced display.
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
						ui.Text(L.ProfileEditorDragHere()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
						for i := range curDraft.Displays {
							if _, placed := profileDisplayPlacement(&curDraft, i); !placed {
								dispIdx := i
								ui.Button(L.ProfileEditorPlaceHere(strconv.Itoa(dispIdx + 1))).Key("pe-place-" + keySuffix + "-" + strconv.Itoa(dispIdx)).OnClick(func() {
									ed.mu.Lock()
									assignProfileDisplay(&ed.draft, dispIdx, loc)
									ed.selPane = loc
									ed.mu.Unlock()
									ed.bump()
								})
								break
							}
						}
					})
					return
				}
				virt := computeProfilePaneLayout(curDraft.Displays, nil, curDraft.Mismatch, *curPanePtr, curDraft.AllowGap)
				tiles, _ := fitDisplayLayout(virt, ui.Rect{W: sz.Width, H: sz.Height}, 10, false)
				for _, tile := range tiles {
					tile := tile
					d := curDraft.Displays[tile.Index]
					ui.Column().Key("pe-tile-"+keySuffix+"-"+strconv.Itoa(tile.Index)).Style(
						s.Position(s.Absolute),
						s.Left(tile.X), s.Top(tile.Y),
						s.Width(max(tile.W-2, 24)), s.Height(max(tile.H-2, 24)),
						s.Radius(5), s.Background(s.Palette.Accent.Alpha(0.16)),
						s.BorderWidth(1.5), s.BorderColor(s.Palette.Accent),
						s.Align(s.Center), s.Justify(s.Center), s.Gap(1),
					).PassThrough(true).Children(func() {
						ui.Text(strconv.Itoa(tile.Index+1)).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold))
						if tile.W >= 62 && tile.H >= 42 {
							ui.Textf("%d×%d", d.W, d.H).Style(s.FontSize(sizeSmall-2), s.TextColor(s.Palette.TextMuted))
						}
					})
				}
			})
		})

		// Per-pane Arrange & Size controls reactively shown whenever pane holds >= 2 displays.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			pPtr := profilePanePtr(&ed.draft, loc)
			var curPane ProfilePane
			if pPtr != nil {
				curPane = cloneProfilePane(*pPtr)
			}
			ed.mu.Unlock()
			if len(curPane.Displays) < 2 {
				return
			}
			arrOpts := []string{profileArrangeRow, profileArrangeColumn, profileArrangeGrid, profileArrangeHost, profileArrangeCustom}
			arrLabels := map[string]string{
				profileArrangeRow:    L.ViewerLayoutHorizontal(),
				profileArrangeColumn: L.ViewerLayoutVertical(),
				profileArrangeGrid:   L.ViewerLayoutGrid(),
				profileArrangeHost:   L.ViewerLayoutHost(),
				profileArrangeCustom: L.ViewerLayoutCustom(),
			}
			curArr, _ := normalizeProfileArrange(curPane.Arrange)
			arrSig := ui.NewSignal(curArr)

			szOpts := []string{sizeOriginal, sizeSameHeight, sizeSameWidth}
			szLabels := map[string]string{
				sizeOriginal:   L.ViewerSizeOriginal(),
				sizeSameHeight: L.ViewerSizeHeight(),
				sizeSameWidth:  L.ViewerSizeWidth(),
			}
			curSz := normalizeSizeMode(curPane.Size)
			szSig := ui.NewSignal(curSz)

			ui.Row().Key("pe-pane-foot-"+keySuffix).Style(s.Width(s.Fill), s.Gap(6), s.Align(s.Center), s.Wrap(true)).Children(func() {
				ui.SelectNamed(arrSig, arrOpts, func(k string) string { return arrLabels[k] }).Key("pe-arr-" + keySuffix).OnChange(func() {
					ed.mu.Lock()
					if p := profilePanePtr(&ed.draft, loc); p != nil {
						p.Arrange = arrSig.Peek()
						if p.Arrange != profileArrangeCustom {
							p.Offsets = nil
						}
					}
					ed.mu.Unlock()
					ed.bump()
				})
				ui.SelectNamed(szSig, szOpts, func(k string) string { return szLabels[k] }).Key("pe-sz-" + keySuffix).OnChange(func() {
					ed.mu.Lock()
					if p := profilePanePtr(&ed.draft, loc); p != nil {
						p.Size = szSig.Peek()
					}
					ed.mu.Unlock()
					ed.bump()
				})
			})
		})
	})
}

// handleRootPointer processes active reference-tile resize and cross-pane
// display drag movements and drops in editor root coordinates.
func (ed *profileEditor) handleRootPointer(ev ui.PointerEvent) {
	ed.mu.Lock()
	resizeIdx := ed.resizeDisp
	dragIdx := ed.dragDisp
	ed.mu.Unlock()

	if resizeIdx >= 0 {
		switch ev.Kind {
		case ui.PointerMove:
			ed.mu.Lock()
			dx := ev.X - ed.resizeStartX
			nextSc := normalizeRefScale(ed.resizeStartSc + dx/120)
			if resizeIdx < len(ed.draft.Displays) {
				ed.draft.Displays[resizeIdx].Scale = nextSc
			}
			ed.mu.Unlock()
			ed.bump()
		case ui.PointerRelease, ui.PointerCancel:
			ed.mu.Lock()
			ed.resizeDisp = -1
			ed.mu.Unlock()
			ed.bump()
		}
		return
	}
	if dragIdx < 0 {
		return
	}

	findTarget := func(x, y float32) (*profilePaneLoc, bool) {
		ed.mu.Lock()
		defer ed.mu.Unlock()
		sb := ed.stripBounds
		inStrip := sb.W > 0 && x >= sb.X && x <= sb.X+sb.W && y >= sb.Y && y <= sb.Y+sb.H
		if inStrip {
			return nil, true
		}
		for loc, r := range ed.paneBounds {
			if r.W > 0 && x >= r.X && x <= r.X+r.W && y >= r.Y && y <= r.Y+r.H {
				l := loc
				return &l, false
			}
		}
		return nil, false
	}

	switch ev.Kind {
	case ui.PointerMove:
		hvPane, hvStrip := findTarget(ev.X, ev.Y)
		ed.mu.Lock()
		ed.dragPt = ui.Point{X: ev.X, Y: ev.Y}
		ed.hoverPane = hvPane
		ed.hoverStrip = hvStrip
		ed.mu.Unlock()
		ed.bumpDrag()
	case ui.PointerRelease, ui.PointerCancel:
		hvPane, hvStrip := findTarget(ev.X, ev.Y)
		changed := false
		ed.mu.Lock()
		if ev.Kind == ui.PointerRelease {
			switch {
			case hvPane != nil:
				changed = assignProfileDisplay(&ed.draft, dragIdx, *hvPane)
				ed.selPane = *hvPane
			case hvStrip:
				changed = unassignProfileDisplay(&ed.draft, dragIdx)
			}
		}
		ed.dragDisp = -1
		ed.dragFromPane = nil
		ed.hoverPane = nil
		ed.hoverStrip = false
		ed.mu.Unlock()
		ed.bumpDrag()
		if changed {
			ed.bump()
		}
	}
}

// handlePaneCanvasPointer handles dragging display tiles inside a pane canvas:
// dragging within the same multi-display pane switches to custom arrangement
// (snapping to touch unless AllowGap), while dragging outside the canvas moves
// the display to another pane or back to the reference strip.
func (ed *profileEditor) handlePaneCanvasPointer(loc profilePaneLoc, cb ui.Rect, ev ui.PointerEvent) {
	gx, gy := cb.X+ev.X, cb.Y+ev.Y
	ed.mu.Lock()
	curDraft := cloneProfile(ed.draft)
	p := profilePanePtr(&curDraft, loc)
	activeGlobalDrag := ed.dragDisp >= 0
	ed.mu.Unlock()

	if activeGlobalDrag {
		ed.handleRootPointer(ui.PointerEvent{Kind: ev.Kind, X: gx, Y: gy})
		return
	}
	if p == nil || len(p.Displays) == 0 {
		return
	}

	virt := computeProfilePaneLayout(curDraft.Displays, nil, curDraft.Mismatch, *p, curDraft.AllowGap)
	tiles, _ := fitDisplayLayout(virt, ui.Rect{W: cb.W, H: cb.H}, 10, false)
	vw, vh := unionDisplayRects(virt)
	scale := float32(1)
	if vw > 0 && vh > 0 && cb.W > 20 && cb.H > 20 {
		scale = min((cb.W-20)/vw, (cb.H-20)/vh)
	}

	switch ev.Kind {
	case ui.PointerPress:
		idx, _, _, hit := hitTestDisplayLayout(tiles, ev.X, ev.Y)
		if !hit {
			return
		}
		orig := make(map[int][2]float32, len(virt))
		var tStart [2]float32
		for _, r := range virt {
			orig[r.Index] = [2]float32{r.X, r.Y}
			if r.Index == idx {
				tStart = [2]float32{r.X, r.Y}
			}
		}
		ed.mu.Lock()
		ed.selPane = loc
		ed.selDisp = idx
		if len(p.Displays) == 1 {
			// Single-display pane immediately drags the display to another pane/strip.
			l := loc
			ed.dragDisp = idx
			ed.dragFromPane = &l
			ed.dragPt = ui.Point{X: gx, Y: gy}
		} else {
			ed.paneDragDisp = idx
			ed.paneDragLoc = loc
			ed.paneDragStart = ui.Point{X: ev.X, Y: ev.Y}
			ed.paneTileStart = tStart
			ed.paneDragOrig = orig
			ed.paneDragScale = scale
		}
		ed.mu.Unlock()
		ed.bump()
		ed.bumpDrag()

	case ui.PointerMove:
		ed.mu.Lock()
		di := ed.paneDragDisp
		dLoc := ed.paneDragLoc
		ds := ed.paneDragStart
		ts := ed.paneTileStart
		dScale := ed.paneDragScale
		orig := make(map[int][2]float32, len(ed.paneDragOrig))
		for k, v := range ed.paneDragOrig {
			orig[k] = v
		}
		ed.mu.Unlock()
		if di < 0 || dLoc != loc {
			return
		}
		// Leaving the pane canvas promotes the drag into a cross-pane / unassign drag.
		if ev.X < -8 || ev.X > cb.W+8 || ev.Y < -8 || ev.Y > cb.H+8 {
			l := loc
			ed.mu.Lock()
			ed.paneDragDisp = -1
			ed.paneDragOrig = nil
			ed.dragDisp = di
			ed.dragFromPane = &l
			ed.dragPt = ui.Point{X: gx, Y: gy}
			ed.mu.Unlock()
			ed.handleRootPointer(ui.PointerEvent{Kind: ui.PointerMove, X: gx, Y: gy})
			return
		}
		if dScale <= 0 {
			dScale = scale
		}
		nx := ts[0] + (ev.X-ds.X)/dScale
		ny := ts[1] + (ev.Y-ds.Y)/dScale
		probePane := cloneProfilePane(*p)
		probePane.Arrange = profileArrangeCustom
		probePane.Offsets = orig
		curVirt := computeProfilePaneLayout(curDraft.Displays, nil, curDraft.Mismatch, probePane, true)
		snap := float32(14) / dScale
		sx, sy := snapCustomTileWith(curVirt, di, nx, ny, snap, curDraft.AllowGap)
		orig[di] = [2]float32{sx, sy}
		probePane.Offsets = orig
		norm := computeProfilePaneLayout(curDraft.Displays, nil, curDraft.Mismatch, probePane, curDraft.AllowGap)
		normMap := make(map[int][2]float32, len(norm))
		for _, r := range norm {
			normMap[r.Index] = [2]float32{r.X, r.Y}
		}
		ed.mu.Lock()
		if target := profilePanePtr(&ed.draft, loc); target != nil {
			target.Arrange = profileArrangeCustom
			target.Offsets = normMap
		}
		ed.mu.Unlock()
		ed.bump()

	case ui.PointerRelease, ui.PointerCancel:
		ed.mu.Lock()
		was := ed.paneDragDisp >= 0
		ed.paneDragDisp = -1
		ed.paneDragOrig = nil
		ed.mu.Unlock()
		if was {
			ed.bump()
		}
	}
}
