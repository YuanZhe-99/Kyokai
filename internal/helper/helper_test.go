package helper

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"slices"
	"testing"

	ky "github.com/YuanZhe-99/Kyokai/internal/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/service"
)

// testAppDir resolves the system temporary directory alias before any fixture
// creates a link or records an installation path.
func testAppDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestAppGoneRequiresReliablePath distinguishes absence from failures looking up the app.
func TestAppGoneRequiresReliablePath(t *testing.T) {
	dir := testAppDir(t)
	file := filepath.Join(dir, "regular")
	if err := os.WriteFile(file, []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"relative", file, dir + "\x00", filepath.Join(dir, "missing", "bin")} {
		if (Settings{AppDir: path}).AppGone() {
			t.Errorf("ambiguous path %q counted as missing", path)
		}
	}
}

// TestPendingPreservesMalformedPairs checks that an incomplete registry value stays intact.
func TestPendingPreservesMalformedPairs(t *testing.T) {
	ops := []string{`C:\Kyokai\a`, "", "orphan"}
	if got, changed := service.DropPending(ops, []string{`C:\Kyokai`}); changed || !slices.Equal(got, ops) {
		t.Error("discarded an unmatched pending operation")
	}
}

// TestInstallBundleFailurePreservesBoth checks a blocked second output without modifying any installed bytes.
func TestInstallBundleFailurePreservesBoth(t *testing.T) {
	bin := t.TempDir()
	first, second := "kyokai-svc.exe", "kyokai_core.dll"
	if err := os.WriteFile(filepath.Join(bin, first), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{second, second + ".old"} {
		if err := os.Mkdir(filepath.Join(bin, d), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bin, d, "keep"), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	b := bundlesig.Bundle{Data: map[string][]byte{first: []byte("new"), second: []byte("library")}}
	if err := service.InstallBundle(bin, b, ky.Files, nil); err == nil {
		t.Fatal("blocked destination accepted")
	}
	if data, err := os.ReadFile(filepath.Join(bin, first)); err != nil || string(data) != "old" {
		t.Fatal("partial update replaced the running engine")
	}
}

// TestRemoveWithParent checks that uninstalling removes the product folder
// only once nothing else is left in it, and that a repeated uninstall
// succeeds.
func TestRemoveWithParent(t *testing.T) {
	cases := []struct {
		name          string
		dir, sibling  bool // what exists under the parent beforehand
		parentRemains bool
	}{
		{"only dir", true, false, false},
		{"dir and sibling", true, true, true},
		{"dir already gone", false, false, false},
		{"dir gone, sibling stays", false, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent := filepath.Join(t.TempDir(), "Kyokai")
			dir := filepath.Join(parent, "helper")
			if err := os.MkdirAll(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			if c.dir {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "kyokai-svc.exe"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.sibling {
				if err := os.WriteFile(filepath.Join(parent, "other"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := removeWithParent(dir); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("dir still there: %v", err)
			}
			_, err := os.Stat(parent)
			if remains := err == nil; remains != c.parentRemains {
				t.Errorf("parent remains = %v, want %v", remains, c.parentRemains)
			}
		})
	}
}

// TestInstallBundleWritesTheVerifiedBytes guards the update against a
// swap in the user-writable app folder after verification: the helper
// installs what it checked, never what is there later.
func TestInstallBundleWritesTheVerifiedBytes(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	app, bin := t.TempDir(), t.TempDir()
	for name, text := range map[string]string{"kyokai-svc.exe": "new engine", "kyokai_core.dll": "new core"} {
		if err := os.WriteFile(filepath.Join(app, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "kyokai-svc.exe"), []byte("old engine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := bundlesig.Sign(app, "0.2.0", ky.Files, priv, nil); err != nil {
		t.Fatal(err)
	}
	b, err := (bundlesig.Verifier{AllowedFiles: ky.Files, Key: pub, MaxFile: ky.MaxFile}).Read(app)
	if err != nil {
		t.Fatal(err)
	}
	// Swapped after the check.
	if err := os.WriteFile(filepath.Join(app, "kyokai_core.dll"), []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := service.InstallBundle(bin, b, ky.Files, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(bin, "kyokai_core.dll"))
	if string(got) != "new core" {
		t.Fatalf("installed %q, not the verified bytes", got)
	}
	if got, err := os.ReadFile(filepath.Join(bin, "kyokai-svc.exe")); err != nil || string(got) != "new engine" {
		t.Error("engine was not replaced")
	}
	// A running Windows image may keep its backup until restart. Other backups are removed on success.
	if old, err := os.ReadFile(filepath.Join(bin, "kyokai-svc.exe.old")); !os.IsNotExist(err) && string(old) != "old engine" {
		t.Errorf("the running engine was not set aside: %q", old)
	}
}

// TestAppGone: the helper removes itself only when the app it was
// installed from lost its engine; a helper without a recorded app stays.
func TestAppGone(t *testing.T) {
	dir := testAppDir(t)
	if (Settings{}).AppGone() {
		t.Error("no recorded app reads as gone")
	}
	s := Settings{AppDir: dir}
	if !s.AppGone() {
		t.Error("an empty folder reads as the app")
	}
	if err := os.WriteFile(filepath.Join(dir, exeName("kyokai-svc")), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s.AppGone() {
		t.Error("the app's engine is there")
	}
}

// TestDeepestFirst: a removal scheduled for the next restart deletes
// files before their folders (regression: the helper could not delete its
// state while its own log was open, and stayed running).
func TestDeepestFirst(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Kyokai")
	if got := deepestFirst(dir); len(got) != 0 {
		t.Fatalf("missing dir: %v", got)
	}
	if err := os.MkdirAll(filepath.Join(dir, "state", "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state", "logs", "engine.log"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := deepestFirst(dir)
	pos := map[string]int{}
	for i, p := range got {
		pos[p] = i
	}
	log, logs, state := filepath.Join(dir, "state", "logs", "engine.log"), filepath.Join(dir, "state", "logs"), filepath.Join(dir, "state")
	if !(pos[log] < pos[logs] && pos[logs] < pos[state] && pos[state] < pos[dir]) || len(got) != 4 {
		t.Fatalf("order %v", got)
	}
}

// A helper installed again before Windows restarts keeps its files: the
// deletions a retired helper scheduled under its folders are dropped, and
// every other pending operation stays.
func TestDropPending(t *testing.T) {
	dirs := []string{`C:\ProgramData\Kyokai`, `C:\Program Files\Kyokai`}
	for _, c := range []struct {
		name    string
		ops     []string
		keep    []string
		dropped bool
	}{
		{"nothing pending", nil, nil, false},
		{"another program's", []string{`\??\C:\Other\a.dll`, ""}, []string{`\??\C:\Other\a.dll`, ""}, false},
		{"the helper's deletions", []string{`\??\C:\Program Files\Kyokai\helper\kyokai-svc.exe`, "", `\??\c:\programdata\kyokai`, ""}, nil, true},
		{"a rename stays", []string{`\??\C:\ProgramData\Kyokai\x`, `\??\C:\y`}, []string{`\??\C:\ProgramData\Kyokai\x`, `\??\C:\y`}, false},
		{"a sibling folder stays", []string{`\??\C:\ProgramData\KyokaiOther\x`, ""}, []string{`\??\C:\ProgramData\KyokaiOther\x`, ""}, false},
	} {
		keep, dropped := service.DropPending(c.ops, dirs)
		if !slices.Equal(keep, c.keep) || dropped != c.dropped {
			t.Errorf("%s: got %q %v, want %q %v", c.name, keep, dropped, c.keep, c.dropped)
		}
	}
}

// TestUpdateSource: the helper updates only from the app folder recorded
// at install, whatever the request names (regression: it read any folder a
// caller gave, as SYSTEM or root); only a helper with none recorded (an
// AppImage) takes the request's, and then only an absolute one.
func TestUpdateSource(t *testing.T) {
	app, other := testAppDir(t), testAppDir(t)
	for _, c := range []struct {
		name, recorded, requested, want string
	}{
		{"recorded", app, "", app},
		{"the recorded one named", app, app, app},
		{"another named", app, other, ""},
		{"none recorded", "", other, other},
		{"none recorded, relative", "", "bin", ""},
		{"none at all", "", "", ""},
	} {
		got, err := service.UpdateSource(c.recorded, c.requested)
		if (err == nil) != (c.want != "") || err == nil && got != filepath.Clean(c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}
