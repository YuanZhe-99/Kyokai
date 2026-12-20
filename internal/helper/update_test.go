//go:build windows || linux

package helper

import (
	"bytes"
	"crypto/ed25519"
	"debug/buildinfo"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Helper/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/service"
)

// TestInstallAndUpdate runs the production verification and replacement paths without OS registration.
// Inputs: the optional pair of native test binaries replaces the test executable used for format checks.
func TestInstallAndUpdate(t *testing.T) {
	app, bin := t.TempDir(), t.TempDir()
	m := newManager()
	s := &m.Spec
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(priv)
	s.Verifier.Key, s.Verifier.PQ, s.BinDir, s.StateDir = pub, nil, bin, t.TempDir()
	s.RequireSigned = true
	files := map[string]string{s.Executable: os.Getenv("KYOKAI_TEST_ENGINE"), core.LibraryName(): os.Getenv("KYOKAI_TEST_CORE")}
	for name, path := range files {
		if path == "" {
			path = os.Args[0]
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(app, name), data, 0755); err != nil {
			t.Fatal(err)
		}
	}
	registered := 0
	register := func(dir string, b bundlesig.Bundle) error {
		if err := validateInstall(InstallOptions{From: dir, AppDir: dir}, b); err != nil {
			return err
		}
		registered++
		return s.Replace(b, nil)
	}
	if err := m.Install(app, true, register); err == nil || registered != 0 {
		t.Fatal("signed build accepted stripped signatures")
	}
	if err := bundlesig.Sign(app, version.Version, s.Required, priv, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(app, true, register); err != nil || registered != 1 {
		t.Fatalf("install: %v", err)
	}
	if err := signedUpdate(*s, app, "invalid"); err == nil {
		t.Fatal("unknown installed version accepted")
	}
	if err := signedUpdate(*s, app, version.Version); err == nil {
		t.Fatal("same build replayed")
	}
	if err := signedUpdate(*s, app, "99.0.0"); err == nil {
		t.Fatal("downgrade accepted")
	}
	if err := signedUpdate(*s, app, "1.0.0"); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if data, err := os.ReadFile(filepath.Join(bin, "service.version")); err != nil || string(data) != version.Version+"\n" {
			t.Fatal("missing version record")
		}
	}
	for _, name := range s.Required {
		want, err := os.ReadFile(filepath.Join(app, name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(bin, name))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("changed %s", name)
		}
	}
	if path := os.Getenv("KYOKAI_TEST_OTHER_ARCH"); path != "" {
		t.Run("wrong architecture", func(t *testing.T) {
			foreign, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := bundlesig.VerifyExecutablePlatform(foreign, runtime.GOOS, "amd64"); err != nil {
				t.Fatal(err)
			}
			for _, name := range s.Required {
				file := filepath.Join(app, name)
				original, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, foreign, 0755); err != nil {
					t.Fatal(err)
				}
				if err := bundlesig.Sign(app, version.Version, s.Required, priv, nil); err != nil {
					t.Fatal(err)
				}
				if err := m.Install(app, true, register); err == nil || registered != 1 {
					t.Fatalf("installed wrong architecture for %s", name)
				}
				if err := signedUpdate(*s, app, "1.0.0"); err == nil {
					t.Fatalf("updated wrong architecture for %s", name)
				}
				if err := os.WriteFile(file, original, 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := bundlesig.Sign(app, version.Version, s.Required, priv, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := os.WriteFile(filepath.Join(app, core.LibraryName()), []byte("not a native library"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := signedUpdate(*s, app, "1.0.0"); err == nil {
		t.Fatal("tampering accepted")
	}
	if err := bundlesig.Sign(app, version.Version, s.Required, priv, nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Install(app, true, register); err == nil || registered != 1 {
		t.Fatal("installed an invalid core")
	}
	if err := signedUpdate(*s, app, "1.0.0"); err == nil {
		t.Fatal("updated from a signed invalid core")
	}
	if err := os.Remove(filepath.Join(app, core.LibraryName())); err != nil {
		t.Fatal(err)
	}
	if err := bundlesig.Sign(app, version.Version, s.Required, priv, nil); err != nil {
		t.Fatal(err)
	}
	if err := signedUpdate(*s, app, "1.0.0"); err == nil {
		t.Fatal("updated with a missing core")
	}
}

// TestVerifiedRebuild uses build metadata in a signed engine to distinguish a rebuild from a replay.
func TestVerifiedRebuild(t *testing.T) {
	path := os.Getenv("KYOKAI_TEST_ENGINE")
	if path == "" {
		t.Skip("set KYOKAI_TEST_ENGINE to a VCS-stamped engine")
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var rev string
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			rev = s.Value
		}
	}
	if rev == "" {
		t.Fatal("missing VCS revision")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"", rev, strings.Repeat("f", len(rev))} {
		err := checkUpdate(version.Version, version.Version, data, other)
		if (err == nil) != (other != "" && other != rev) {
			t.Fatalf("same-version policy rejected a rebuild or allowed a replay: %v", err)
		}
	}
	if err := checkUpdate(version.Version, version.Version, nil, rev); err == nil {
		t.Fatal("missing candidate build accepted")
	}
}

// TestUpdateRequiresProtectedDestination refuses mutation before the native callback on a user-owned path.
func TestUpdateRequiresProtectedDestination(t *testing.T) {
	if Elevated() {
		t.Skip("needs an ordinary account")
	}
	m := newManager()
	m.Spec.BinDir, m.Spec.StateDir = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(m.Spec.StateDir, "helper.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.SelfUpdate(t.TempDir(), "1.0.0", true, func(string, string) error { t.Fatal("started an unsafe update"); return nil }, nil); err == nil {
		t.Fatal("unsafe directory accepted")
	}
	if err := checkRemoval(m.Spec.BinDir); err == nil {
		t.Fatal("would delete an untrusted directory")
	}
}

// TestCommitRollback removes only the last staged output, forcing a real failure after the first rename.
func TestCommitRollback(t *testing.T) {
	dir := t.TempDir()
	b := bundlesig.Bundle{Data: map[string][]byte{}}
	for _, name := range binaries() {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old "+name), 0600); err != nil {
			t.Fatal(err)
		}
		b.Data[name] = []byte("new " + name)
	}
	names := b.Names()
	err := service.InstallBundle(dir, b, names, func(path string) error {
		if filepath.Base(path) == names[1]+".new" {
			return os.Remove(path)
		}
		return nil
	})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected commit error: %v", err)
	}
	for _, name := range names {
		if data, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(data) != "old "+name {
			t.Fatalf("failed to restore %s", name)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != len(names) {
		t.Fatal("commit left partial files")
	}
}

// TestSourceBinding limits a changing mount to the Linux bundle policy.
func TestSourceBinding(t *testing.T) {
	s := newManager().Spec
	s.StateDir = t.TempDir()
	app := t.TempDir()
	settings := filepath.Join(s.StateDir, "helper.json")
	for _, body := range []string{`{`, `{"app_dir":""}`} {
		if err := os.WriteFile(settings, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReadSource(app, false); err == nil {
			t.Fatal("missing application binding accepted")
		}
		if _, err := s.ReadSource(app, true); (err == nil) != (body != "{") {
			t.Fatal("transient mount policy")
		}
	}
}
