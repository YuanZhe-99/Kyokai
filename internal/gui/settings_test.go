package gui

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestSettingsCaptionPositions exercises the actual three accessibility bounds
// across both main layouts, a collapsed sidebar and a docked session toolbar.
func TestSettingsCaptionPositions(t *testing.T) {
	if !ownWindowButtons {
		t.Skip("system owns the window controls")
	}
	for _, name := range []string{"top", "docked", "sidebar", "rail", "hidden"} {
		t.Run(name, func(t *testing.T) {
			var a *App
			if name == "docked" {
				a, _ = topTabsDesktop(t)
			} else {
				a = demoApp(t)
				if name == "top" {
					a.prefs.NavLayout = "top"
				}
				a.prefs.SidebarRail = name == "rail"
				a.prefs.SidebarHidden = name == "hidden"
			}
			tt := ui.NewTester(a.main.view, 1600, 900)
			defer tt.Close()
			measure := func() [3]ui.Rect {
				t.Helper()
				settleFrames(tt)
				var rects [3]ui.Rect
				for i, label := range []string{L.WindowMinimize(), L.WindowMaximize(), L.WindowClose()} {
					count := 0
					for _, n := range tt.AccessAll() {
						if n.Role == ui.RoleButton && n.Name == label {
							rects[i] = n.Bounds
							count++
						}
					}
					if count != 1 || rects[i].W <= 0 || rects[i].H <= 0 {
						t.Fatalf("%q has %d accessible buttons, last bounds %+v", label, count, rects[i])
					}
				}
				return rects
			}
			before := measure()
			if name == "docked" && a.main.inTab == "" {
				t.Fatal("session controls did not dock")
			}
			a.openSettings(pageGeneral)
			after := measure()
			for i, r := range before {
				if r.W != after[i].W || r.H != after[i].H || abs32(r.X-after[i].X) > .5 || abs32(r.Y-after[i].Y) > .5 {
					t.Fatalf("caption %d moved from %+v to %+v", i, r, after[i])
				}
			}
			if !tt.DragRegionAt(ui.Point{X: 400, Y: 22}) {
				t.Fatal("settings lost window drag strip")
			}
			if err := tt.Click(L.CloseSettings()); err != nil {
				t.Fatal(err)
			}
			if closed := measure(); closed != before || a.settingsOpen {
				t.Fatalf("caption after closing %+v, want %+v", closed, before)
			}
			if got := tt.MaximizeButton(); got != before[1] {
				t.Fatalf("native maximize target after closing %v, want %v", got, before[1])
			}
		})
	}
}

// TestCompactSettingsDirectory preserves search while navigating and shields
// drafts from the backdrop and the global command palette.
func TestCompactSettingsDirectory(t *testing.T) {
	a := demoApp(t)
	tt := ui.NewTester(a.main.view, 700, 680)
	defer tt.Close()
	settleFrames(tt)
	tt.Key(ui.Cmd, ui.KeyComma)
	settleFrames(tt)
	if !a.settingsOpen {
		t.Fatal("settings shortcut did not open")
	}
	if err := tt.Click(L.NavSettings()); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click(L.SettingsSearch()); err != nil {
		t.Fatal(err)
	}
	tt.Type("Pro")
	tt.Frame()
	tt.Type("file")
	tt.Frame()
	if a.settingsQuery != "Profile" {
		t.Fatalf("search lost input, got %q", a.settingsQuery)
	}
	if err := tt.Click(L.SettingsDisplayProfiles()); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	if a.page != pageDisplayProfiles || !tt.HasText(L.ProfilesEmpty()) {
		t.Fatal("old profile search did not open layouts")
	}
	if err := tt.Click(L.ProfilesAdd()); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	tt.ClickAt(ui.Point{X: 3, Y: 300})
	tt.Key(ui.Cmd, ui.KeyK)
	settleFrames(tt)
	if !a.settingsOpen || a.palette.open || !a.profileAdd.open || a.settingsQuery != "Profile" {
		t.Fatal("outside click or global shortcut displaced the editor")
	}
}

// TestSessionSettingsSearch keeps old names, protocols and help destinations
// reachable from the same search index in every supported language.
func TestSessionSettingsSearch(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)
	for _, lang := range preferenceLanguages() {
		i18n.SetLocaleFunc(func() string { return lang })
		for _, tc := range []struct {
			query, title string
			want         page
		}{
			{L.LegacyProfilesName(), L.SettingsDisplayProfiles(), pageDisplayProfiles},
			{"Profile", L.SettingsDisplayProfiles(), pageDisplayProfiles},
			{L.SettingsSessions() + " " + L.TermFont(), L.TermFont(), pageSessions},
			{L.SettingsPointerLockRelease(), L.SettingsPointerLockRelease(), pageSessions},
			{L.TourAgain(), L.TourAgain(), pageAbout},
			{"日本語", L.SettingsLanguage(), pageGeneral},
		} {
			if !slices.ContainsFunc(searchSettings(settingsHits(), tc.query), func(h settingsHit) bool { return h.title == tc.title && h.page == tc.want }) {
				t.Errorf("%s search %q missed page %v", lang, tc.query, tc.want)
			}
		}
	}
}

// TestSettingsHitsShow: every setting search finds shows on its page, so
// that a hit always leads somewhere (doc/en-us/gui.md, "Settings").
func TestSettingsHitsShow(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)
	pages := map[page]*ui.Tester{}
	for _, h := range settingsHits() {
		tt, ok := pages[h.page]
		if !ok {
			a := demoApp(t)
			a.page = h.page
			// What only shows once loaded, or switched on — and macOS's
			// privacy permissions, which its core always reports (search
			// finds them there only; regression: never set, Access hid them
			// on a Mac).
			a.status.WithoutAsking = true
			a.status.Permissions = &localapi.Permissions{}
			a.net.loaded = true
			tt = ui.NewTester(a.View, 1000, 4000)
			tt.Frame()
			pages[h.page] = tt
		}
		if !tt.HasText(h.title) {
			t.Errorf("%s: %q is not on its page", pageName(h.page), h.title)
		}
	}
}

// TestSettingsSearchLeadsThere: words in the sheet's search list the
// settings they find in place of its sections; choosing one opens its page,
// scrolled to it once and tinted.
func TestSettingsSearchLeadsThere(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)
	a := demoApp(t)
	a.net.loaded = true
	a.settingsOpen, a.page, a.settingsQuery = true, pageGeneral, "latency"
	tt := ui.NewTester(a.main.view, 1280, 800)
	tt.Frame()
	if tt.HasText(L.NavAccess()) {
		t.Fatal("the sections show beside the settings found")
	}
	if err := tt.Click(L.NetworkLatencyFirst()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.page != pageNetwork || a.settingsFocus.title != L.NetworkLatencyFirst() || !a.settingsFocus.shown {
		t.Fatalf("page %v, focus %+v", a.page, a.settingsFocus)
	}
	if hit, scroll := a.focused(L.NetworkLatencyFirst()); !hit || scroll {
		t.Fatalf("tinted %v, scrolled again %v", hit, scroll)
	}
}

// TestSearchSettings: every word typed must be in a setting's title or its
// words, case aside; titles that match come first.
func TestSearchSettings(t *testing.T) {
	all := []settingsHit{
		{pageGeneral, "Language", "Follows the system"},
		{pageAccess, "Temporary password", "Shown on Home"},
		{pageAccess, "Permanent password", ""},
		{pageNetwork, "Networks", "Add a network"},
		{pageGeneral, "Home screen", ""},
	}
	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"password", []string{"Temporary password", "Permanent password"}},
		{"PERM  pass", []string{"Permanent password"}},
		{"add", []string{"Networks"}},
		{"system", []string{"Language"}},
		{"home", []string{"Home screen", "Temporary password"}},
		{"password home", []string{"Temporary password"}},
		{"nothing", nil},
	} {
		var got []string
		for _, h := range searchSettings(all, tc.q) {
			got = append(got, h.title)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.q, got, tc.want)
		}
	}
}
