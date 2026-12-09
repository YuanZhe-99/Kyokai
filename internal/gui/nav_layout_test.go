package gui

import (
	"testing"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"
)

// TestNavLayoutSwitch verifies switching between "sidebar" and "top" navigation
// layouts switches the rendered chrome (sidebar vs top tab bar) without
// dropping open panes.
func TestNavLayoutSwitch(t *testing.T) {
	i18n.SetLocaleFunc(func() string { return "en" })
	defer i18n.SetLocaleFunc(nil)

	a := aiDemoApp(t)
	a.setSidebar(false, false)
	if got := a.effectiveNavLayout(); got != "sidebar" {
		t.Fatalf("default nav layout = %q, want sidebar", got)
	}

	tt := ui.NewTester(a.main.view, 1280, 800)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Hide the sidebar"); !ok {
		t.Fatalf("expected sidebar toggle in default sidebar layout")
	}
	settingsSidebar, ok := tt.Find("Settings")
	if !ok {
		t.Fatalf("expected Settings button in sidebar layout")
	}
	if settingsSidebar.Y < 400 {
		t.Fatalf("expected Settings at bottom of sidebar, got Y=%.1f", settingsSidebar.Y)
	}

	a.setNavLayout("top")
	bumpSignal(a.prefsRev)
	tt.Frame()
	tt.Frame()
	if got := a.effectiveNavLayout(); got != "top" {
		t.Fatalf("nav layout = %q, want top", got)
	}
	if _, ok := tt.Find("Hide the sidebar"); ok {
		t.Fatalf("unexpected sidebar toggle in top layout")
	}
	settingsTop, ok := tt.Find("Settings")
	if !ok {
		t.Fatalf("expected Settings button in top tab bar")
	}
	if settingsTop.Y > 48 {
		t.Fatalf("expected Settings in top tab bar (Y<=48), got Y=%.1f", settingsTop.Y)
	}
	if len(a.main.groups) == 0 || a.main.cur == nil {
		t.Fatalf("open groups lost across layout switch")
	}

	a.setNavLayout("sidebar")
	bumpSignal(a.prefsRev)
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Hide the sidebar"); !ok {
		t.Fatalf("expected sidebar toggle after switching back")
	}
}
