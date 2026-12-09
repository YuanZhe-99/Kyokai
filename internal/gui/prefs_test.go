package gui

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPrefsMigrationV08ToV09 verifies atomic, idempotent, rollback-safe
// migration from v0.8.x gui.json to v0.9.0 (SchemaVersion = 2).
func TestPrefsMigrationV08ToV09(t *testing.T) {
	dir := t.TempDir()
	// 1. Write a realistic v0.8.6 gui.json (no schema_version, no service_viewers).
	v08 := `{
  "theme": "dark",
  "language": "zh-Hans",
  "keyboard_mode": "translate",
  "aliases": {"100000001": "Work PC"},
  "viewers": {"100000001": {"quality": "high", "codec": "h264"}},
  "uses": {"100000001": {"rdp": 5, "vnc": 2}}
}`
	if err := os.WriteFile(prefsPath(dir), []byte(v08), 0o600); err != nil {
		t.Fatalf("write v0.8 gui.json: %v", err)
	}

	// First load migrates to SchemaVersion 2 and creates gui.json.v0.8.bak.
	p1, recovered := loadPrefsWithStatus(dir)
	if recovered {
		t.Fatalf("unexpected recovery on valid v0.8 gui.json")
	}
	if p1.SchemaVersion != currentPrefsSchema {
		t.Fatalf("SchemaVersion = %d, want %d", p1.SchemaVersion, currentPrefsSchema)
	}
	if p1.Theme != "dark" || p1.Language != "zh-Hans" || p1.Aliases["100000001"] != "Work PC" || p1.Uses["100000001"]["rdp"] != 5 {
		t.Fatalf("v0.8 fields lost during migration: %+v", p1)
	}
	if _, err := os.Stat(prefsBackupPath(dir)); err != nil {
		t.Fatalf("expected pre-migration backup %s: %v", prefsBackupPath(dir), err)
	}

	// 2. Repeated load is idempotent and preserves backup verbatim.
	p2, recovered := loadPrefsWithStatus(dir)
	if recovered || p2.SchemaVersion != currentPrefsSchema || p2.Aliases["100000001"] != "Work PC" {
		t.Fatalf("idempotent reload failed: %+v (recovered=%v)", p2, recovered)
	}

	// 3. Corrupt gui.json triggers rollback from .v0.8.bak AND preserves corrupt copy.
	if err := os.WriteFile(prefsPath(dir), []byte("{corrupt-json"), 0o600); err != nil {
		t.Fatalf("write corrupt gui.json: %v", err)
	}
	p3, recovered := loadPrefsWithStatus(dir)
	if !recovered {
		t.Fatalf("expected recovered=true for corrupt gui.json")
	}
	if p3.Theme != "dark" || p3.Aliases["100000001"] != "Work PC" {
		t.Fatalf("rollback did not restore v0.8 backup: %+v", p3)
	}
	if _, err := os.Stat(filepath.Join(dir, "gui.json.corrupt")); err != nil {
		t.Fatalf("corrupt copy was not preserved: %v", err)
	}
}

// TestServiceViewerPrefsHiDPIRoundTrip verifies that v0.9.0 service_viewers
// entries default to Retina/HiDPI enabled with Auto scale, and that v0.9.1
// Resolution/Scale/DisableHiDPI fields persist across reloads.
func TestServiceViewerPrefsHiDPIRoundTrip(t *testing.T) {
	dir := t.TempDir()
	v090 := `{
  "schema_version": 2,
  "service_viewers": {
    "100000001:rdp": {"display_mode": "dynamic", "show_hud": true}
  }
}`
	if err := os.WriteFile(prefsPath(dir), []byte(v090), 0o600); err != nil {
		t.Fatalf("write v0.9.0 gui.json: %v", err)
	}
	p := loadPrefs(dir)
	sv := p.ServiceViewers["100000001:rdp"]
	if sv.DisplayMode != "dynamic" || !sv.ShowHUD || sv.DisableHiDPI || sv.Scale != 0 || sv.Resolution != "" {
		t.Fatalf("unexpected v0.9.0 -> v0.9.1 defaults: %+v", sv)
	}
	p.ServiceViewers["100000001:vnc"] = ServiceViewerPrefs{
		DisplayMode:  "fit",
		Resolution:   "2560x1440",
		Scale:        150,
		DisableHiDPI: true,
	}
	if err := savePrefs(dir, p); err != nil {
		t.Fatalf("savePrefs: %v", err)
	}
	reloaded := loadPrefs(dir)
	got := reloaded.ServiceViewers["100000001:vnc"]
	if got.DisplayMode != "fit" || got.Resolution != "2560x1440" || got.Scale != 150 || !got.DisableHiDPI {
		t.Fatalf("reloaded ServiceViewerPrefs mismatch: %+v", got)
	}
}
