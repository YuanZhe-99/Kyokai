package gui

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestDisplayProfileValidation exercises gui.json boundary validation for
// display profiles: valid profiles survive normalization, invalid profiles are
// dropped cleanly, and malformed LastPlaces are cleared without losing the
// profile.
func TestDisplayProfileValidation(t *testing.T) {
	valid2 := DisplayProfile{
		ID:       "p-dual",
		Name:     "Office dual",
		Displays: []DisplayRef{{W: 2560, H: 1440, Scale: 1}, {W: 1920, H: 1080, Scale: 1}},
		Mismatch: mismatchScale,
		Main: &ProfileNode{
			Split: profileSplitRow,
			Ratio: 0.5,
			A:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0}, Arrange: profileArrangeRow, Size: sizeOriginal}},
			B:     &ProfileNode{Pane: &ProfilePane{Displays: []int{1}, Arrange: profileArrangeRow, Size: sizeOriginal}},
		},
		WindowPlaces: windowPlacesBeside,
	}

	allInWindows := DisplayProfile{
		ID:       "p-wins",
		Name:     "All windows",
		Displays: defaultDisplayRefs(3),
		Mismatch: mismatchFit,
		Windows: []ProfileWindowSlot{
			{Pane: ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow, Size: sizeSameHeight}},
			{Pane: ProfilePane{Displays: []int{2}, Arrange: profileArrangeHost, Size: sizeOriginal}},
		},
		WindowPlaces: windowPlacesLast,
		LastPlaces: &ProfileWindowPlaces{
			Screens: "n=1|1:true",
			Windows: []RelativeWindowRect{
				{Screen: 0, X: 0.05, Y: 0.05, W: 0.4, H: 0.8},
				{Screen: 0, X: 0.5, Y: 0.05, W: 0.4, H: 0.8},
			},
		},
	}

	cases := []struct {
		name    string
		profile DisplayProfile
		wantOK  bool
	}{
		{"valid-split", valid2, true},
		{"valid-all-in-windows", allInWindows, true},
		{"missing-id", func() DisplayProfile { p := cloneProfile(valid2); p.ID = ""; return p }(), false},
		{"missing-name", func() DisplayProfile { p := cloneProfile(valid2); p.Name = "   "; return p }(), false},
		{"too-few-displays", func() DisplayProfile {
			p := cloneProfile(valid2)
			p.Displays = p.Displays[:1]
			p.Main = &ProfileNode{Pane: &ProfilePane{Displays: []int{0}}}
			return p
		}(), false},
		{"too-many-displays", func() DisplayProfile {
			p := cloneProfile(valid2)
			p.Displays = make([]DisplayRef, 9)
			for i := range p.Displays {
				p.Displays[i] = DisplayRef{W: 1920, H: 1080, Scale: 1}
			}
			p.Main = &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2, 3, 4, 5, 6, 7, 8}}}
			return p
		}(), false},
		{"duplicate-display", func() DisplayProfile {
			p := cloneProfile(valid2)
			p.Main.B.Pane.Displays = []int{0}
			return p
		}(), false},
		{"unassigned-display", func() DisplayProfile {
			p := cloneProfile(valid2)
			p.Main = &ProfileNode{Pane: &ProfilePane{Displays: []int{0}}}
			return p
		}(), false},
		{"empty-pane", func() DisplayProfile {
			p := cloneProfile(valid2)
			p.Main.A.Pane.Displays = []int{0, 1}
			p.Main.B.Pane.Displays = nil
			return p
		}(), false},
		{"too-many-main-panes", DisplayProfile{
			ID:       "p-5main",
			Name:     "Five main",
			Displays: defaultDisplayRefs(5),
			Main: &ProfileNode{
				Split: profileSplitRow, Ratio: 0.5,
				A: &ProfileNode{
					Split: profileSplitRow, Ratio: 0.5,
					A: &ProfileNode{Pane: &ProfilePane{Displays: []int{0}}},
					B: &ProfileNode{Pane: &ProfilePane{Displays: []int{1}}},
				},
				B: &ProfileNode{
					Split: profileSplitRow, Ratio: 0.5,
					A: &ProfileNode{Pane: &ProfilePane{Displays: []int{2}}},
					B: &ProfileNode{
						Split: profileSplitRow, Ratio: 0.5,
						A: &ProfileNode{Pane: &ProfilePane{Displays: []int{3}}},
						B: &ProfileNode{Pane: &ProfilePane{Displays: []int{4}}},
					},
				},
			},
		}, false},
		{"invalid-mismatch", func() DisplayProfile { p := cloneProfile(valid2); p.Mismatch = "stretch"; return p }(), false},
		{"invalid-window-places", func() DisplayProfile { p := cloneProfile(valid2); p.WindowPlaces = "center"; return p }(), false},
		{"invalid-ratio", func() DisplayProfile { p := cloneProfile(valid2); p.Main.Ratio = 1.5; return p }(), false},
		{"nan-scale", func() DisplayProfile { p := cloneProfile(valid2); p.Displays[0].Scale = float32(math.NaN()); return p }(), false},
		{"bad-display-size", func() DisplayProfile { p := cloneProfile(valid2); p.Displays[0].W = 100; return p }(), false},
		{"both-main-nil-and-no-windows", DisplayProfile{
			ID: "p-none", Name: "Empty", Displays: defaultDisplayRefs(2),
		}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateDisplayProfile(tc.profile)
			if (err == nil) != tc.wantOK {
				t.Fatalf("validateDisplayProfile(%s): err=%v, wantOK=%v", tc.name, err, tc.wantOK)
			}
		})
	}

	// Malformed LastPlaces is cleared without dropping the profile itself.
	badPlaces := cloneProfile(allInWindows)
	badPlaces.LastPlaces.Windows = badPlaces.LastPlaces.Windows[:1] // wrong window count
	got, err := validateDisplayProfile(badPlaces)
	if err != nil {
		t.Fatalf("expected malformed LastPlaces to be cleared, got err: %v", err)
	}
	if got.LastPlaces != nil {
		t.Fatalf("expected LastPlaces cleared, got %+v", got.LastPlaces)
	}

	// Disk round-trip via loadPrefsWithStatus drops bad entries and preserves valid ones.
	dir := t.TempDir()
	raw := Prefs{
		SchemaVersion: currentPrefsSchema,
		DisplayProfiles: []DisplayProfile{
			valid2,
			{ID: "bad", Name: "Broken", Displays: defaultDisplayRefs(2)}, // no panes
			valid2, // duplicate id
			allInWindows,
		},
	}
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gui.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, corrupt := loadPrefsWithStatus(dir)
	if corrupt {
		t.Fatal("valid json should not be flagged corrupt")
	}
	if len(loaded.DisplayProfiles) != 2 {
		t.Fatalf("loaded profiles = %d, want 2: %+v", len(loaded.DisplayProfiles), loaded.DisplayProfiles)
	}
	if loaded.DisplayProfiles[0].ID != "p-dual" || loaded.DisplayProfiles[1].ID != "p-wins" {
		t.Fatalf("loaded IDs = %q, %q", loaded.DisplayProfiles[0].ID, loaded.DisplayProfiles[1].ID)
	}
}

// TestDisplayProfilePaneOps verifies splitting, adding independent windows,
// converting to all-in-windows and back, pane/display limits, assignment, and
// draft validity checks.
func TestDisplayProfilePaneOps(t *testing.T) {
	p := DisplayProfile{
		ID:       "p-3",
		Name:     "Three 2+1",
		Displays: defaultDisplayRefs(3),
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2}, Arrange: profileArrangeRow, Size: sizeOriginal}},
	}
	if !profileDraftCheck(&p).valid {
		t.Fatal("initial 3-display single-pane profile should be valid")
	}
	if !profileIsSinglePane(p) {
		t.Fatal("expected profileIsSinglePane=true")
	}

	// Split main right: now 2 panes (Pane B empty -> draft invalid).
	locB, ok := splitProfilePane(&p, profilePaneLoc{inMain: true, path: ""}, profileSplitRow)
	if !ok || !locB.inMain || locB.path != "b" {
		t.Fatalf("splitProfilePane = (%+v, %v)", locB, ok)
	}
	if profileDraftCheck(&p).valid {
		t.Fatal("expected draft invalid while Pane B is empty")
	}

	// Add 1 independent window: now 3/3 panes -> further split or add window must refuse.
	win0, ok := addProfileWindow(&p)
	if !ok || win0.inMain || win0.winIdx != 0 {
		t.Fatalf("addProfileWindow = (%+v, %v)", win0, ok)
	}
	if _, ok := addProfileWindow(&p); ok {
		t.Fatal("must not exceed N total panes")
	}
	if _, ok := splitProfilePane(&p, locB, profileSplitCol); ok {
		t.Fatal("must not split when total panes == N")
	}

	// Assign display 1 to Pane B and display 2 to Window 1 -> valid again.
	if !assignProfileDisplay(&p, 1, locB) || !assignProfileDisplay(&p, 2, win0) {
		t.Fatal("assignProfileDisplay failed")
	}
	if !profileDraftCheck(&p).valid {
		t.Fatalf("expected valid draft, got: %s", profileDraftCheck(&p).message)
	}

	// All in windows moves both main panes into Windows (total stays 3, Main == nil).
	if _, ok := convertProfileAllInWindows(&p); !ok {
		t.Fatal("convertProfileAllInWindows failed")
	}
	if p.Main != nil || len(p.Windows) != 3 {
		t.Fatalf("after all-in-windows: Main=%v len(Windows)=%d", p.Main, len(p.Windows))
	}
	if !profileDraftCheck(&p).valid {
		t.Fatalf("expected valid all-in-windows draft, got: %s", profileDraftCheck(&p).message)
	}

	// Put a pane in the main window when at 3/3 moves last window into Main.
	if _, ok := addProfileMainPane(&p); !ok {
		t.Fatal("addProfileMainPane failed")
	}
	if p.Main == nil || len(p.Windows) != 2 || !profileDraftCheck(&p).valid {
		t.Fatalf("after addProfileMainPane: Main=%v len(Windows)=%d valid=%v", p.Main, len(p.Windows), profileDraftCheck(&p).valid)
	}

	// Removing Window 2 leaves display 2 unplaced (draft invalid) and shrinks Windows to 1.
	if _, ok := removeProfilePane(&p, profilePaneLoc{inMain: false, winIdx: 1}); !ok {
		t.Fatal("removeProfilePane failed")
	}
	if len(p.Windows) != 1 || profileDraftCheck(&p).valid {
		t.Fatalf("expected 1 window and unplaced display after removal")
	}

	// Main-window cap at maxPanes (4) even with 6 displays.
	p6 := DisplayProfile{
		ID:       "p-6",
		Name:     "Six",
		Displays: defaultDisplayRefs(6),
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2, 3, 4, 5}}},
	}
	l1, ok := splitProfilePane(&p6, profilePaneLoc{inMain: true, path: ""}, profileSplitRow)
	if !ok {
		t.Fatal("split 1 failed")
	}
	l2, ok := splitProfilePane(&p6, l1, profileSplitCol)
	if !ok {
		t.Fatal("split 2 failed")
	}
	l3, ok := splitProfilePane(&p6, l2, profileSplitRow)
	if !ok {
		t.Fatal("split 3 failed")
	}
	if len(profileMainLeaves(p6.Main)) != maxPanes {
		t.Fatalf("main leaves = %d, want %d", len(profileMainLeaves(p6.Main)), maxPanes)
	}
	if _, ok := splitProfilePane(&p6, l3, profileSplitCol); ok {
		t.Fatal("main window must not exceed 4 panes")
	}
	// Can still add 2 independent windows up to 6 total.
	if _, ok := addProfileWindow(&p6); !ok {
		t.Fatal("expected independent window 1 allowed at 4/6")
	}
	if _, ok := addProfileWindow(&p6); !ok {
		t.Fatal("expected independent window 2 allowed at 5/6")
	}
	if _, ok := addProfileWindow(&p6); ok {
		t.Fatal("must not add independent window at 6/6")
	}
}

// TestDisplayProfileMismatchLayout verifies both mismatch policies ("scale" vs
// "fit") when real host resolutions differ from the profile's reference sizes.
func TestDisplayProfileMismatchLayout(t *testing.T) {
	refs := []DisplayRef{
		{W: 2560, H: 1440, Scale: 1},
		{W: 1080, H: 1920, Scale: 1}, // portrait reference
	}
	// Real host has two landscape 1920x1080 monitors instead!
	real := []DisplayInfo{
		{Index: 0, X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		{Index: 1, X: 1920, Y: 0, Width: 1920, Height: 1080},
	}
	pane := ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow, Size: sizeOriginal}

	// "scale": tile 1 adapts to real landscape 1920x1080 (aspect 16:9).
	scaled := computeProfilePaneLayout(refs, real, mismatchScale, pane, false)
	if len(scaled) != 2 || scaled[1].W != 1920 || scaled[1].H != 1080 {
		t.Fatalf("scale policy = %+v, want tile 1 1920x1080", scaled)
	}

	// "fit": tile 1 keeps its portrait reference box 1080x1920.
	fitted := computeProfilePaneLayout(refs, real, mismatchFit, pane, false)
	if len(fitted) != 2 || fitted[1].W != 1080 || fitted[1].H != 1920 {
		t.Fatalf("fit policy = %+v, want tile 1 1080x1920", fitted)
	}

	// Reference-size sources offer remembered devices with matching N plus 1080p.
	a := demoApp(t)
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "dev-2", About: localapi.About{Name: "Studio Dual"}},
		{DeviceID: "dev-3", About: localapi.About{Name: "Studio Triple"}},
	}
	a.rememberDeviceDisplays("dev-2", hostDisplays{List: []hostDisplay{
		{Width: 2560, Height: 1440, Primary: true},
		{Width: 1920, Height: 1080},
	}})
	a.rememberDeviceDisplays("dev-3", hostDisplays{List: []hostDisplay{
		{Width: 3840, Height: 2160, Primary: true},
		{Width: 2560, Height: 1440},
		{Width: 1080, Height: 1920},
	}})
	src2 := a.referenceSizeSources(2)
	if len(src2) != 2 || src2[0].key != "dev:dev-2" || src2[1].key != "1080p" {
		t.Fatalf("sources(2) = %+v", src2)
	}
	if src2[0].displays[0].W != 2560 || src2[0].displays[1].W != 1920 {
		t.Fatalf("sources(2) device dims = %+v", src2[0].displays)
	}
	src4 := a.referenceSizeSources(4)
	if len(src4) != 1 || src4[0].key != "1080p" {
		t.Fatalf("sources(4) = %+v, want only 1080p", src4)
	}
}

// TestDisplayProfileViewsRender renders Settings › Multi-display profiles and
// the Profile editor window via ui.NewTester, asserting clean reactive signals
// (empty Untracked, OwnedWrites, StaticEffects) and verifying editor actions.
func TestDisplayProfileViewsRender(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	a := demoApp(t)
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "dev-studio", About: localapi.About{Name: "Studio Mac"}},
	}
	a.rememberDeviceDisplays("dev-studio", hostDisplays{List: []hostDisplay{
		{Width: 2560, Height: 1440, Primary: true},
		{Width: 2560, Height: 1440},
		{Width: 1080, Height: 1920},
	}})

	prof := DisplayProfile{
		ID:   "prof-three",
		Name: "Three 2+1",
		Displays: []DisplayRef{
			{W: 2560, H: 1440, Scale: 1},
			{W: 2560, H: 1440, Scale: 1},
			{W: 1080, H: 1920, Scale: 1},
		},
		Mismatch:     mismatchScale,
		WindowPlaces: windowPlacesLast,
		Main: &ProfileNode{
			Split: profileSplitRow, Ratio: 0.6,
			A: &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow, Size: sizeSameHeight}},
			B: &ProfileNode{Pane: &ProfilePane{Displays: []int{2}, Arrange: profileArrangeHost, Size: sizeOriginal}},
		},
	}
	profWin := DisplayProfile{
		ID:   "prof-2plus1win",
		Name: "Split + Window",
		Displays: []DisplayRef{
			{W: 2560, H: 1440, Scale: 1},
			{W: 1920, H: 1080, Scale: 1},
			{W: 1080, H: 1920, Scale: 1},
		},
		Mismatch:     mismatchFit,
		WindowPlaces: windowPlacesLast,
		Main: &ProfileNode{
			Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow, Size: sizeSameHeight},
		},
		Windows: []ProfileWindowSlot{
			{Pane: ProfilePane{Displays: []int{2}, Arrange: profileArrangeHost, Size: sizeOriginal}},
		},
	}
	if err := a.saveDisplayProfile(prof); err != nil {
		t.Fatal(err)
	}
	if err := a.saveDisplayProfile(profWin); err != nil {
		t.Fatal(err)
	}
	a.setDeviceProfile("dev-studio", prof.ID)

	checkClean := func(label string, tt *ui.Tester) {
		t.Helper()
		if u := tt.Untracked(); len(u) > 0 {
			t.Fatalf("%s: untracked reads: %v", label, u)
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			t.Fatalf("%s: owned writes: %v", label, w)
		}
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Fatalf("%s: static effects: %v", label, se)
		}
	}

	// 1. Settings › Multi-display profiles page (with Add card open too).
	a.page = pageDisplayProfiles
	a.profileAdd = profileAddForm{open: true, count: 3, refSource: "dev:dev-studio"}
	ttSettings := ui.NewTester(a.View, 980, 760)
	defer ttSettings.Close()
	ttSettings.Frame()
	ttSettings.Frame()
	checkClean("settings-profiles", ttSettings)
	if !ttSettings.HasText("Three 2+1") || !ttSettings.HasText("Split + Window") {
		t.Fatal("expected saved profiles listed on Settings page")
	}
	if !ttSettings.HasText(L.ProfilesDefaultFor("1")) {
		t.Fatal("expected default device count badge")
	}
	saveTestShot(t, "profiles-settings", ttSettings.Image())

	// 2. Profile editor window (Main pane + independent window).
	ed := newProfileEditor(a, profWin, false)
	ttEd := ui.NewTester(ed.view, 960, 780)
	defer ttEd.Close()
	ttEd.Frame()
	ttEd.Frame()
	checkClean("editor-light", ttEd)
	if !ttEd.HasText(L.ProfileEditorRefHeading()) || !ttEd.HasText(L.ProfileEditorSessions()) {
		t.Fatal("expected Reference displays and Session windows sections")
	}
	if !ttEd.HasText(L.ProfileEditorWinLast()) {
		t.Fatal("expected small-window placement option")
	}
	saveTestShot(t, "profiles-editor-light", ttEd.Image())

	// Rotate display 0 and check dimensions swapped.
	if err := ttEd.Click(L.ProfileEditorRotate()); err != nil {
		t.Fatalf("click Rotate: %v", err)
	}
	ttEd.Frame()
	if ed.draft.Displays[0].W != 1440 || ed.draft.Displays[0].H != 2560 {
		t.Fatalf("after Rotate: display 0 = %dx%d, want 1440x2560", ed.draft.Displays[0].W, ed.draft.Displays[0].H)
	}

	// Dark theme + All in windows mode.
	if err := ttEd.Click(L.ProfileEditorAllWindows()); err != nil {
		t.Fatalf("click All in windows: %v", err)
	}
	ttEd.SetDark(true)
	ttEd.Frame()
	ttEd.Frame()
	checkClean("editor-dark-all-windows", ttEd)
	if ed.draft.Main != nil || len(ed.draft.Windows) != 2 {
		t.Fatalf("expected all-in-windows state, got Main=%v Windows=%d", ed.draft.Main, len(ed.draft.Windows))
	}
	saveTestShot(t, "profiles-editor-dark-windows", ttEd.Image())

	// Deleting a profile clears devices' defaults.
	a.deleteDisplayProfile(prof.ID)
	vp, _ := a.viewerPrefs("dev-studio")
	if vp.Profile != "" {
		t.Fatalf("deleting profile did not clear device default: %q", vp.Profile)
	}
	if len(a.displayProfiles()) != 1 || slices.ContainsFunc(a.displayProfiles(), func(p DisplayProfile) bool { return p.ID == prof.ID }) {
		t.Fatalf("deleted profile still present")
	}
}

// TestProfileApplyPlanAndDiff verifies M6 plan computation, count matching,
// Android single-pane filtering, and session switch diffs (kept / reused /
// opened / closed).
func TestProfileApplyPlanAndDiff(t *testing.T) {
	d3 := hostDisplays{
		List: []hostDisplay{
			{X: 0, Y: 0, Width: 2560, Height: 1440, Primary: true},
			{X: 2560, Y: 0, Width: 1920, Height: 1080},
			{X: -1080, Y: 0, Width: 1080, Height: 1920},
		},
	}
	d2 := hostDisplays{List: d3.List[:2]}

	splitPlusWin := DisplayProfile{
		ID:       "p-sw",
		Name:     "2+1",
		Displays: defaultDisplayRefs(3),
		Mismatch: mismatchScale,
		Main: &ProfileNode{
			Split: profileSplitRow, Ratio: 0.5,
			A: &ProfileNode{Pane: &ProfilePane{Displays: []int{0}, Arrange: profileArrangeHost, Size: sizeOriginal}},
			B: &ProfileNode{Pane: &ProfilePane{Displays: []int{1}, Arrange: profileArrangeHost, Size: sizeOriginal}},
		},
		Windows: []ProfileWindowSlot{
			{Pane: ProfilePane{Displays: []int{2}, Arrange: profileArrangeHost, Size: sizeOriginal}},
		},
	}
	singlePane3 := DisplayProfile{
		ID:       "p-one",
		Name:     "All in one",
		Displays: defaultDisplayRefs(3),
		Mismatch: mismatchFit,
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2}, Arrange: profileArrangeRow, Size: sizeSameHeight}},
	}

	// Count mismatch fails cleanly.
	if _, ok := planProfileApply(splitPlusWin, d2, false); ok {
		t.Fatal("expected count mismatch to refuse plan")
	}

	// Desktop accepts split + window plan.
	plan, ok := planProfileApply(splitPlusWin, d3, false)
	if !ok || len(plan.MainSpecs) != 2 || len(plan.WinSpecs) != 1 {
		t.Fatalf("planProfileApply(desktop) = (%+v, %v)", plan, ok)
	}

	// Android rejects multi-pane profile and accepts single-pane profile.
	if _, ok := planProfileApply(splitPlusWin, d3, true); ok {
		t.Fatal("Android must reject multi-pane profile")
	}
	if aPlan, ok := planProfileApply(singlePane3, d3, true); !ok || len(aPlan.MainSpecs) != 1 || len(aPlan.MainSpecs[0].Displays) != 3 {
		t.Fatalf("Android should accept single-pane profile: (%+v, %v)", aPlan, ok)
	}

	// Switch diffs:
	t.Run("split-from-single-keeps-primary", func(t *testing.T) {
		targets := []profilePaneSpec{
			{InMain: true, Displays: []int{0}},
			{InMain: true, Displays: []int{1}},
		}
		diff := diffProfileSwitch([][]int{{0}}, []bool{true}, targets)
		if diff.KeptCount != 1 || diff.OpenCount != 1 || len(diff.CloseIdxs) != 0 {
			t.Fatalf("unexpected diff: %+v", diff)
		}
		if diff.Slots[0].ExistingIdx != 0 || !diff.Slots[0].Kept || diff.Slots[1].ExistingIdx != -1 {
			t.Fatalf("unexpected slots: %+v", diff.Slots)
		}
	})

	t.Run("move-split-to-window-keeps-both", func(t *testing.T) {
		targets := []profilePaneSpec{
			{InMain: true, Displays: []int{0}},
			{InMain: false, WinIdx: 0, Displays: []int{1}},
		}
		diff := diffProfileSwitch([][]int{{0}, {1}}, []bool{true, true}, targets)
		if diff.KeptCount != 2 || diff.OpenCount != 0 || len(diff.CloseIdxs) != 0 {
			t.Fatalf("moving display 1 to independent window must keep both sessions: %+v", diff)
		}
	})

	t.Run("switch-to-primary-only-closes-extras", func(t *testing.T) {
		targets := []profilePaneSpec{{InMain: true, Displays: []int{0}}}
		diff := diffProfileSwitch([][]int{{0}, {1}, {2}}, []bool{true, true, false}, targets)
		if diff.KeptCount != 1 || diff.OpenCount != 0 || !slices.Equal(diff.CloseIdxs, []int{1, 2}) {
			t.Fatalf("unexpected close diff: %+v", diff)
		}
	})

	t.Run("single-to-multi-canvas-reuses-session", func(t *testing.T) {
		targets := []profilePaneSpec{{InMain: true, Displays: []int{0, 1}}}
		diff := diffProfileSwitch([][]int{{0}}, []bool{true}, targets)
		if diff.ReuseCount != 1 || diff.OpenCount != 0 || len(diff.CloseIdxs) != 0 {
			t.Fatalf("expected in-place reuse: %+v", diff)
		}
	})
}

// TestProfileDefaultOnConnectAndFitPicture verifies default-profile matching
// on connect, mismatch toast fallback to primary display only, fit-mode
// letterboxing inside reference tiles, and saving current layout as a profile.
func TestProfileDefaultOnConnectAndFitPicture(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	a := demoApp(t)
	a.syncLater = true
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "dev-prof", About: localapi.About{Name: "Studio"}, Features: []string{featureMultiDisplay}},
	}
	prof3 := DisplayProfile{
		ID:       "p-3",
		Name:     "Three canvas",
		Displays: []DisplayRef{{W: 2560, H: 1440, Scale: 1}, {W: 1920, H: 1080, Scale: 1}, {W: 1080, H: 1920, Scale: 1}},
		Mismatch: mismatchFit,
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1, 2}, Arrange: profileArrangeRow, Size: sizeSameHeight}},
	}
	if err := a.saveDisplayProfile(prof3); err != nil {
		t.Fatal(err)
	}
	a.setDeviceProfile("dev-prof", prof3.ID)

	// 1. Mismatched display count (host has 2, profile needs 3): stays on primary + toast!
	v := a.newViewer("dev-prof", localapi.About{Name: "Studio"}, desktopWant, false, 0)
	v.mu.Lock()
	v.pumping = true
	v.mu.Unlock()
	d2 := hostDisplays{List: []hostDisplay{
		{X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		{X: 1920, Y: 0, Width: 1920, Height: 1080},
	}}
	if v.maybeApplyDefaultProfile(d2) {
		t.Fatal("mismatched profile must not apply")
	}
	a.mu.Lock()
	toast := a.toast
	a.mu.Unlock()
	wantToast := L.ProfilesCountMismatch("2", "3", "Three canvas")
	if toast != wantToast {
		t.Fatalf("toast = %q, want %q", toast, wantToast)
	}
	if len(v.watched) != 0 {
		t.Fatalf("expected primary-display-only on mismatch, got watched=%v", v.watched)
	}

	// 2. Matching display count (host has 3): applies single-pane multi-display profile!
	v.mu.Lock()
	v.profileChecked = false
	v.displays = hostDisplays{List: []hostDisplay{
		{X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
		{X: 1920, Y: 0, Width: 1920, Height: 1080},
		{X: 3840, Y: 0, Width: 1920, Height: 1080},
	}}
	v.mu.Unlock()
	d3 := v.displays
	if !v.maybeApplyDefaultProfile(d3) {
		t.Fatal("matching 3-display profile should apply")
	}
	if a.activeProfileID("dev-prof") != prof3.ID {
		t.Fatalf("activeProfileID = %q, want %q", a.activeProfileID("dev-prof"), prof3.ID)
	}
	v.mu.Lock()
	gotWatched, gotMis, gotSize := slices.Clone(v.watched), v.tileMismatch, v.layoutSize
	v.mu.Unlock()
	if !slices.Equal(gotWatched, []int{0, 1, 2}) || gotMis != mismatchFit || gotSize != sizeSameHeight {
		t.Fatalf("applied state: watched=%v mismatch=%q size=%q", gotWatched, gotMis, gotSize)
	}

	// 3. fitTilePicture letterboxes 16:9 picture inside a portrait tile under "fit".
	portraitTile := DisplayRect{Index: 2, X: 100, Y: 50, W: 180, H: 320}
	fitPic := fitTilePicture(portraitTile, 1920, 1080, mismatchFit)
	if abs32(fitPic.W-180) > 0.5 || abs32(fitPic.H-101.25) > 0.5 || fitPic.Y <= portraitTile.Y {
		t.Fatalf("fitTilePicture(fit) = %+v, want centered 180x101.25", fitPic)
	}
	scalePic := fitTilePicture(portraitTile, 1920, 1080, mismatchScale)
	if scalePic != portraitTile {
		t.Fatalf("fitTilePicture(scale) = %+v, want tile unchanged", scalePic)
	}

	// 4. buildProfileFromDevice builds a valid draft matching current open pane.
	draft := a.buildProfileFromDevice("dev-prof", d3)
	if _, err := validateDisplayProfile(draft); err != nil {
		t.Fatalf("buildProfileFromDevice produced invalid draft: %v (%+v)", err, draft)
	}
}

// TestProfileWindowPlacementAndSnapshots verifies M6 small-window placement:
// snapshot captured ONLY while all windows are open (surviving one-by-one
// close), relative <-> absolute restoration across resolution & DPI scale
// changes, partial overhang allowed while title bar stays on a display, and
// fallback to Beside on display-set change, missing display, oversized window,
// or off-screen title bar.
func TestProfileWindowPlacementAndSnapshots(t *testing.T) {
	dispSet1 := []mygo.Display{
		{ID: 101, Label: "Built-in", Primary: true, ScaleFactor: 1.0, WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}},
		{ID: 202, Label: "External", Primary: false, ScaleFactor: 1.0, WorkArea: mygo.Rectangle{X: 1920, Y: 0, Width: 2560, Height: 1400}},
	}
	// Same physical monitors, but External changed resolution / DPI scale (2560x1400@1x -> 1920x1040@1.5x).
	dispSetScaled := []mygo.Display{
		{ID: 101, Label: "Built-in", Primary: true, ScaleFactor: 1.0, WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}},
		{ID: 202, Label: "External", Primary: false, ScaleFactor: 1.5, WorkArea: mygo.Rectangle{X: 1920, Y: 0, Width: 1920, Height: 1040}},
	}
	// External monitor unplugged!
	dispSetUnplugged := dispSet1[:1]

	// 1. Screens signature stays identical across resolution/DPI change, differs when monitor count changes.
	if controllerScreensSig(dispSet1) != controllerScreensSig(dispSetScaled) {
		t.Fatalf("DPI/resolution change must keep screens sig: %q vs %q", controllerScreensSig(dispSet1), controllerScreensSig(dispSetScaled))
	}
	if controllerScreensSig(dispSet1) == controllerScreensSig(dispSetUnplugged) {
		t.Fatal("unplugging a display must change screens sig")
	}

	// 2. Snapshot taken ONLY when all windows are open; closing one by one never overwrites.
	winBounds := []mygo.Rectangle{
		{X: 2048, Y: 70, Width: 1280, Height: 1120}, // on External: rel (0.05, 0.05, 0.50, 0.80)
		{X: 3328, Y: 70, Width: 1024, Height: 980},  // on External: rel (0.55, 0.05, 0.40, 0.70)
	}
	snap, ok := captureWindowPlacesFromBounds(winBounds, []bool{true, true}, 2, dispSet1)
	if !ok || snap == nil || len(snap.Windows) != 2 {
		t.Fatalf("expected snapshot while both windows open: (%+v, %v)", snap, ok)
	}
	// Close window 2 -> capture must refuse so snapshot keeps both windows!
	if _, ok := captureWindowPlacesFromBounds(winBounds, []bool{true, false}, 2, dispSet1); ok {
		t.Fatal("must not update snapshot once one window is closed")
	}
	if _, ok := captureWindowPlacesFromBounds(winBounds, []bool{false, false}, 2, dispSet1); ok {
		t.Fatal("must not update snapshot when all windows closed")
	}

	// 3. Restore across resolution & DPI scale change succeeds proportionally.
	prof := DisplayProfile{
		ID:           "p-last",
		Name:         "Two windows",
		Displays:     defaultDisplayRefs(2),
		WindowPlaces: windowPlacesLast,
		Windows: []ProfileWindowSlot{
			{Pane: ProfilePane{Displays: []int{0}}},
			{Pane: ProfilePane{Displays: []int{1}}},
		},
		LastPlaces: snap,
	}
	mainRect := mygo.Rectangle{X: 100, Y: 100, Width: 900, Height: 700}
	restored, fellBack := resolveProfileWindowBounds(prof, []float32{16.0 / 9.0, 16.0 / 9.0}, mainRect, dispSetScaled)
	if fellBack || len(restored) != 2 {
		t.Fatalf("restore across DPI change failed: rects=%+v fellBack=%v", restored, fellBack)
	}
	// 1920 + 0.05*1920 = 2016, 0.50*1920 = 960, 0.80*1040 = 832.
	if restored[0].X != 2016 || restored[0].Width != 960 || restored[0].Height != 832 {
		t.Fatalf("scaled window 0 = %+v, want X=2016 W=960 H=832", restored[0])
	}

	// 4. Unplugged monitor -> falls back to Beside.
	if _, fb := resolveProfileWindowBounds(prof, []float32{16.0 / 9.0, 16.0 / 9.0}, mainRect, dispSetUnplugged); !fb {
		t.Fatal("expected fallback when controller display set changed")
	}

	// 5. Partial overhang off bottom allowed when window fits display and whole title bar stays on display.
	overhang := RelativeWindowRect{Screen: 0, X: 0.10, Y: 0.80, W: 0.40, H: 0.50} // bottom hangs past 1.0, title bar at y=832..868 <= 1040
	if r, ok := resolveRestoredWindowBounds(overhang, dispSet1, profileWinMinW, profileWinMinH, profileWinTitleBarH); !ok || r.Y != 832 {
		t.Fatalf("expected bottom overhang with visible title bar to be allowed, got (%+v, %v)", r, ok)
	}

	// 6. Title bar hanging off right edge -> fallback.
	offRight := RelativeWindowRect{Screen: 1, X: 0.80, Y: 0.10, W: 0.40, H: 0.50}
	if _, ok := resolveRestoredWindowBounds(offRight, dispSet1, profileWinMinW, profileWinMinH, profileWinTitleBarH); ok {
		t.Fatal("expected fallback when title bar hangs off display edge")
	}

	// 7. Title bar off top edge -> fallback.
	offTop := RelativeWindowRect{Screen: 0, X: 0.10, Y: -0.05, W: 0.40, H: 0.50}
	if _, ok := resolveRestoredWindowBounds(offTop, dispSet1, profileWinMinW, profileWinMinH, profileWinTitleBarH); ok {
		t.Fatal("expected fallback when title bar is above display")
	}

	// 8. Window larger than display -> fallback.
	tooBig := RelativeWindowRect{Screen: 0, X: 0.0, Y: 0.0, W: 1.20, H: 0.50}
	if _, ok := resolveRestoredWindowBounds(tooBig, dispSet1, profileWinMinW, profileWinMinH, profileWinTitleBarH); ok {
		t.Fatal("expected fallback when window is wider than display")
	}

	// 9. Stored screen index out of range -> fallback.
	goneScreen := RelativeWindowRect{Screen: 3, X: 0.1, Y: 0.1, W: 0.4, H: 0.5}
	if _, ok := resolveRestoredWindowBounds(goneScreen, dispSet1, profileWinMinW, profileWinMinH, profileWinTitleBarH); ok {
		t.Fatal("expected fallback when stored display index is gone")
	}

	// 10. Beside main window places window to the right of main when room exists.
	beside := computeBesideMainBounds(mygo.Rectangle{X: 40, Y: 60, Width: 700, Height: 600}, dispSet1, 0, 16.0/9.0, profileWinMinW, profileWinMinH)
	if beside.X < 740 || beside.X+beside.Width > 1920 {
		t.Fatalf("beside placement = %+v, want cleanly to right of main within work area", beside)
	}
}

// TestDisplayProfileAddButtonClickAndEditorDrag is a regression test for the
// re-entrant mutex deadlock on clicking "Add profile" and verifies that
// dragging/resizing reference tiles and pane tiles in profileEditor keeps
// pointer capture across frame updates.
func TestDisplayProfileAddButtonClickAndEditorDrag(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	a := demoApp(t)
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "dev-2", About: localapi.About{Name: "Studio Dual"}},
	}
	a.rememberDeviceDisplays("dev-2", hostDisplays{List: []hostDisplay{
		{Width: 2560, Height: 1440, Primary: true},
		{Width: 1920, Height: 1080},
	}})

	// 1. Actually click "Add profile" on Settings › Multi-display profiles (must never deadlock).
	a.page = pageDisplayProfiles
	a.settingsOpen = true
	tt := ui.NewTester(a.View, 1040, 760)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	if err := tt.Click(L.ProfilesAdd()); err != nil {
		t.Fatalf("click Add profile: %v", err)
	}
	tt.Frame()
	tt.Frame()

	a.mu.Lock()
	add := a.profileAdd
	a.mu.Unlock()
	if !add.open || add.count != 2 || add.refSource != "dev:dev-2" {
		t.Fatalf("after Add profile click: profileAdd = %+v, want open=true count=2 refSource=dev:dev-2", add)
	}

	// Step count to 3 via "+" button.
	if err := tt.Click("+"); err != nil {
		t.Fatalf("click + stepper: %v", err)
	}
	tt.Frame()
	a.mu.Lock()
	gotCount := a.profileAdd.count
	a.mu.Unlock()
	if gotCount != 3 {
		t.Fatalf("after + click: count = %d, want 3", gotCount)
	}

	// Cancel closes the add card cleanly.
	if err := tt.Click(L.ActionCancel()); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	a.mu.Lock()
	stillOpen := a.profileAdd.open
	a.mu.Unlock()
	if stillOpen {
		t.Fatal("Cancel did not close Add profile card")
	}

	// 2. Profile editor: corner-resize reference tile & drag display from strip into a split pane.
	draft := DisplayProfile{
		ID:       "prof-drag",
		Name:     "Drag test",
		Displays: defaultDisplayRefs(2),
		Mismatch: mismatchScale,
		Main: &ProfileNode{
			Split: profileSplitRow, Ratio: 0.5,
			A: &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeRow, Size: sizeOriginal}},
			B: &ProfileNode{Pane: &ProfilePane{Displays: nil, Arrange: profileArrangeRow, Size: sizeOriginal}},
		},
	}
	ed := newProfileEditor(a, draft, true)
	ttEd := ui.NewTester(ed.view, 960, 740)
	defer ttEd.Close()
	ttEd.Frame()
	ttEd.Frame()

	ed.mu.Lock()
	sb := ed.stripBounds
	rects := slices.Clone(ed.refTileRects)
	paneB := ed.paneBounds[profilePaneLoc{inMain: true, path: "b"}]
	ed.mu.Unlock()
	if len(rects) != 2 || sb.W <= 0 || paneB.W <= 0 {
		t.Fatalf("editor bounds not populated: strip=%+v tiles=%d paneB=%+v", sb, len(rects), paneB)
	}

	// Corner resize tile 0: press bottom-right corner and drag right 60 DIPs.
	corner := ui.Point{X: sb.X + rects[0].X + rects[0].W - 4, Y: sb.Y + rects[0].Y + rects[0].H - 4}
	ttEd.Press(corner, 0)
	ttEd.Frame()
	ttEd.MoveTo(ui.Point{X: corner.X + 60, Y: corner.Y})
	ttEd.Frame()
	ttEd.Release(ui.Point{X: corner.X + 60, Y: corner.Y})
	ttEd.Frame()

	ed.mu.Lock()
	sc0 := ed.draft.Displays[0].Scale
	rects = slices.Clone(ed.refTileRects)
	paneB = ed.paneBounds[profilePaneLoc{inMain: true, path: "b"}]
	ed.mu.Unlock()
	if sc0 <= 1.2 {
		t.Fatalf("corner resize did not persist scale change across moves: scale=%v", sc0)
	}

	// Drag display 2 (index 1) from strip center into Pane B center.
	from := ui.Point{X: sb.X + rects[1].X + rects[1].W/2, Y: sb.Y + rects[1].Y + rects[1].H/2}
	to := ui.Point{X: paneB.X + paneB.W/2, Y: paneB.Y + paneB.H/2}
	ttEd.Press(from, 0)
	ttEd.Frame()
	ttEd.MoveTo(ui.Point{X: (from.X + to.X) / 2, Y: (from.Y + to.Y) / 2})
	ttEd.Frame()
	ttEd.MoveTo(to)
	ttEd.Frame()
	ttEd.Release(to)
	ttEd.Frame()

	ed.mu.Lock()
	paneBDisplays := slices.Clone(ed.draft.Main.B.Pane.Displays)
	ed.mu.Unlock()
	if !slices.Equal(paneBDisplays, []int{1}) {
		t.Fatalf("dragging display 2 into Pane B failed: Pane B displays = %v, want [1]", paneBDisplays)
	}

	if u := ttEd.Untracked(); len(u) > 0 {
		t.Fatalf("editor untracked reads: %v", u)
	}
	if w := ttEd.OwnedWrites(); len(w) > 0 {
		t.Fatalf("editor owned writes: %v", w)
	}
	if se := ttEd.StaticEffects(); len(se) > 0 {
		t.Fatalf("editor static effects: %v", se)
	}
}

// TestProfileEditorUnifiedTitleBar verifies the standalone Edit Profile window
// renders Kyokai's unified drag header with live title, sticky Cancel/Done, and
// platform window buttons (on Windows/Linux) cleanly.
func TestProfileEditorUnifiedTitleBar(t *testing.T) {
	a := &App{prefs: defaultPrefs(), syncLater: true}
	prof := DisplayProfile{
		ID:       "p-hdr",
		Name:     "Studio Dual",
		Displays: defaultDisplayRefs(2),
		Main:     &ProfileNode{Pane: &ProfilePane{Displays: []int{0, 1}, Arrange: profileArrangeHost}},
	}
	ed := newProfileEditor(a, prof, false)
	tt := ui.NewTester(ed.view, 960, 740)
	defer tt.Close()
	tt.Frame()
	tt.Frame()
	shot(t, tt, "profile-editor-titlebar-light")

	if !tt.HasText(L.ProfileEditorTitle("Studio Dual")) {
		t.Fatalf("expected unified header title %q", L.ProfileEditorTitle("Studio Dual"))
	}
	if !tt.HasText(L.ActionCancel()) || !tt.HasText(L.RoutesDone()) {
		t.Fatal("expected sticky Cancel and Done buttons in unified header")
	}
	if ownWindowButtons {
		_, okMin := tt.Find(L.WindowMinimize())
		_, okMax := tt.Find(L.WindowMaximize())
		_, okClose := tt.Find(L.WindowClose())
		if !okMin || !okMax || !okClose {
			t.Fatalf("expected custom minimize/maximize/close window buttons in Edit Profile header: min=%v max=%v close=%v", okMin, okMax, okClose)
		}
	}
	tt.SetDark(true)
	tt.Frame()
	shot(t, tt, "profile-editor-titlebar-dark")
	tt.SetTitleBar(ui.TitleBar{Height: macTitleBarH, Left: macTitleBarLeft, Bottom: macTitleBarBottom})
	tt.Frame()
	shot(t, tt, "profile-editor-titlebar-macos-dark")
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

// TestProfileWindowSnapMaximizedAndFullScreen verifies Windows Aero Snap
// (left/right/quarter/top-half content bounds + fractional-DPI rounding),
// Maximized & FullScreen state capture/restore (including Windows'
// Maximized+FullScreen quirk), Minimized preservation, Windows HMONITOR
// signature stability, and state validation.
func TestProfileWindowSnapMaximizedAndFullScreen(t *testing.T) {
	winDisplays := []mygo.Display{
		{ID: 65537, Label: `\\.\DISPLAY1`, Primary: true, ScaleFactor: 1.0, WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}},
		{ID: 65539, Label: `\\.\DISPLAY2`, Primary: false, ScaleFactor: 1.75, WorkArea: mygo.Rectangle{X: 2194, Y: 0, Width: 1463, Height: 874}},
	}
	// After reboot / sleep-wake on Windows, HMONITOR IDs change while labels stay stable.
	winDisplaysRebooted := []mygo.Display{
		{ID: 131075, Label: `\\.\DISPLAY1`, Primary: true, ScaleFactor: 1.25, WorkArea: mygo.Rectangle{X: 0, Y: 0, Width: 1536, Height: 824}},
		{ID: 131077, Label: `\\.\DISPLAY2`, Primary: false, ScaleFactor: 1.5, WorkArea: mygo.Rectangle{X: 1536, Y: 0, Width: 1707, Height: 1020}},
	}

	if controllerScreensSigFor("windows", winDisplays) != controllerScreensSigFor("windows", winDisplaysRebooted) {
		t.Fatalf("Windows screens sig must ignore transient HMONITOR IDs: %q vs %q",
			controllerScreensSigFor("windows", winDisplays), controllerScreensSigFor("windows", winDisplaysRebooted))
	}

	// 1. Windows 11 Aero Snap Left Half + Right Half (ContentBounds: inset 1px from edges on Win11).
	snaps := []profileWindowSnap{
		{Bounds: mygo.Rectangle{X: 1, Y: 1, Width: 958, Height: 1038}, Open: true},   // Left half on DISPLAY1
		{Bounds: mygo.Rectangle{X: 961, Y: 1, Width: 958, Height: 1038}, Open: true}, // Right half on DISPLAY1
	}
	snap, ok := captureWindowPlaces(snaps, nil, 2, winDisplays)
	if !ok || snap == nil || len(snap.Windows) != 2 {
		t.Fatalf("capture Aero Snap halves failed: (%+v, %v)", snap, ok)
	}
	for i, w := range snap.Windows {
		if w.State != windowStateNormal {
			t.Fatalf("window %d state = %q, want normal", i, w.State)
		}
	}
	prof := DisplayProfile{
		ID:           "p-snap",
		Name:         "Snap halves",
		Displays:     defaultDisplayRefs(2),
		WindowPlaces: windowPlacesLast,
		Windows: []ProfileWindowSlot{
			{Pane: ProfilePane{Displays: []int{0}}},
			{Pane: ProfilePane{Displays: []int{1}}},
		},
		LastPlaces: snap,
	}
	if _, err := validateDisplayProfile(prof); err != nil {
		t.Fatalf("validateDisplayProfile(snap) failed: %v", err)
	}
	// Restore onto same display set (and onto scaled display set).
	places, fb := resolveProfileWindowPlaces(prof, []float32{16.0 / 9.0, 16.0 / 9.0}, mygo.Rectangle{}, winDisplays)
	if fb || len(places) != 2 {
		t.Fatalf("resolve Aero Snap halves fell back: places=%+v fb=%v", places, fb)
	}
	if places[0].Rect.X != 1 || places[0].Rect.Width != 958 || places[0].Rect.Height != 1038 {
		t.Fatalf("left half restored = %+v, want {1 1 958 1038}", places[0].Rect)
	}
	if places[1].Rect.X != 961 || places[1].Rect.Width != 958 || places[1].Rect.Height != 1038 {
		t.Fatalf("right half restored = %+v, want {961 1 958 1038}", places[1].Rect)
	}
	// Fractional-DPI rounding slack: full-height snap rounding to WorkArea+1 DIP still restores cleanly.
	slackRel := RelativeWindowRect{Screen: 1, X: -0.001, Y: 0, W: 0.5008, H: 1.001}
	if rp, ok := resolveRestoredWindowPlace(slackRel, winDisplays, profileWinMinW, profileWinMinH, profileWinTitleBarH); !ok || rp.Rect.X < 2194 || rp.Rect.Height > 874 {
		t.Fatalf("expected 1–2 DIP fractional-DPI slack to clamp cleanly, got (%+v, %v)", rp, ok)
	}

	// 2. Maximized on DISPLAY1 + FullScreen (with Windows Maximized=true quirk!) on DISPLAY2.
	// Must preserve prior normal bounds from snap.Windows and record FullScreen over Maximized.
	maxFsSnaps := []profileWindowSnap{
		{Bounds: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1040}, Maximized: true, Open: true},
		{Bounds: mygo.Rectangle{X: 2194, Y: 0, Width: 1463, Height: 914}, Maximized: true, FullScreen: true, Open: true},
	}
	maxFs, ok := captureWindowPlaces(maxFsSnaps, snap.Windows, 2, winDisplays)
	if !ok || maxFs == nil {
		t.Fatal("capture maximized + fullscreen failed")
	}
	if maxFs.Windows[0].State != windowStateMaximized || maxFs.Windows[0].Screen != 0 {
		t.Fatalf("win 0 = %+v, want maximized on screen 0", maxFs.Windows[0])
	}
	if abs32(maxFs.Windows[0].W-snap.Windows[0].W) > 0.001 {
		t.Fatalf("win 0 normal width lost on maximize: got %v want %v", maxFs.Windows[0].W, snap.Windows[0].W)
	}
	if maxFs.Windows[1].State != windowStateFullScreen || maxFs.Windows[1].Screen != 1 {
		t.Fatalf("win 1 = %+v, want fullscreen on screen 1 (must beat Maximized)", maxFs.Windows[1])
	}
	prof.LastPlaces = maxFs
	restoredMaxFs, fb := resolveProfileWindowPlaces(prof, []float32{16.0 / 9.0, 16.0 / 9.0}, mygo.Rectangle{}, winDisplays)
	if fb || restoredMaxFs[0].State != windowStateMaximized || restoredMaxFs[1].State != windowStateFullScreen {
		t.Fatalf("restore max/fs failed: places=%+v fb=%v", restoredMaxFs, fb)
	}
	if restoredMaxFs[1].Rect.X < 2194 || restoredMaxFs[1].Rect.X+restoredMaxFs[1].Rect.Width > 2194+1463 {
		t.Fatalf("fullscreen win 1 normal rect must sit on screen 1 work area, got %+v", restoredMaxFs[1].Rect)
	}

	// 3. Minimized window (Windows parks at -32000,-32000) preserves previous saved rect verbatim.
	minSnaps := []profileWindowSnap{
		{Bounds: mygo.Rectangle{X: -32000, Y: -32000, Width: 160, Height: 28}, Minimized: true, Open: true},
		maxFsSnaps[1],
	}
	afterMin, ok := captureWindowPlaces(minSnaps, maxFs.Windows, 2, winDisplays)
	if !ok || afterMin.Windows[0] != maxFs.Windows[0] {
		t.Fatalf("minimized window should preserve prior rect verbatim: got (%+v, %v), want %+v", afterMin, ok, maxFs.Windows[0])
	}

	// 4. Invalid state string in gui.json is rejected by validWindowPlaces.
	badPlaces := &ProfileWindowPlaces{
		Screens: snap.Screens,
		Windows: []RelativeWindowRect{
			{Screen: 0, X: 0, Y: 0, W: 0.5, H: 0.5, State: "bogus"},
		},
	}
	if validWindowPlaces(badPlaces, 1) {
		t.Fatal("validWindowPlaces must reject unknown window state")
	}
}
