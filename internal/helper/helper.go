// Package helper installs, removes and inspects the privileged helper: the
// engine registered once with the operating system so that Kyokai can run
// in the Follow GUI and Background service modes without asking for
// administrator rights again (doc/en-us/run-modes.md).
//
// Install and Uninstall need administrator rights (the GUI starts them with
// one prompt); Inspect works for anyone.
//
// Adapted from EasyTier MyGo's internal/helper (same author, GPL-3.0,
// relicensed under AGPL-3.0 here).
package helper

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	ky "github.com/YuanZhe-99/Kyokai/internal/bundlesig"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Helper/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/service"
)

// Group may use the helper in addition to the operator, when an
// administrator created it.
const Group = "kyokai"

// ErrUnsupported reports a platform without a helper backend yet.
var ErrUnsupported = errors.New("the privileged helper is not available on this platform yet")

// Status describes the helper as installed on this machine.
type Status struct {
	Installed bool `json:"installed"`
	// Active means the service is running.
	Active bool `json:"active"`
	// Version is the installed helper's version, when readable.
	Version string `json:"version,omitempty"`
}

// InstallOptions describes an installation.
type InstallOptions struct {
	// From is the directory holding the app's kyokai-svc and core library.
	From string
	// AppDir is the app's folder the helper watches for self-disable
	// (usually From); empty for an app that has no lasting folder (an
	// AppImage's is a mount that goes when it quits), which the helper then
	// never takes for removed.
	AppDir string
	// OperatorSID (Windows) and OperatorUID (macOS and Linux) are the user who
	// installs it, who may then use the helper.
	OperatorSID string
	OperatorUID uint32
}

// Settings is what the installer records for the helper (helper.json in
// the state directory, administrator-only).
type Settings struct {
	OperatorSID string `json:"operator_sid,omitempty"`
	// OperatorUID is the operator on macOS and Linux.
	OperatorUID *uint32 `json:"operator_uid,omitempty"`
	// AppDir is the app's bin folder the helper was installed from; when
	// the app is removed from it, the helper removes itself.
	AppDir string `json:"app_dir,omitempty"`
}

// AppGone reports whether the app the helper was installed from is no
// longer there (its engine is missing).
func (s Settings) AppGone() bool {
	dir := s.AppDir
	if dir == "" || dir != filepath.Clean(dir) || !fsutil.SafePathComponent(filepath.Base(dir)) {
		return false
	}
	// Validate the local volume and ancestors before looking up even the parent.
	parent, err := service.UpdateSource("", filepath.Dir(dir))
	if err != nil {
		return false
	}
	st, err := os.Lstat(parent)
	return err == nil && st.IsDir() && service.Missing(dir, manager.Spec.Executable)
}

// binaries are the files the helper runs, copied from the app: the engine
// and the core library.
func binaries() []string {
	return []string{exeName("kyokai-svc"), core.LibraryName()}
}

// svcPath is the installed engine.
func svcPath() string { return manager.Spec.Path() }

// manager serializes service operations and binds all privileged writes to host constants.
var manager = newManager()

// newManager binds only this platform's two binaries to Kyokai's trust anchors.
func newManager() *service.Manager {
	v, err := ky.Verifier()
	v.AllowedFiles = binaries()
	s := service.Spec{Executable: exeName("kyokai-svc"), BinDir: BinDir, StateDir: StateDir, AgentSocket: AgentSocket,
		Required: v.AllowedFiles, Verifier: v, KeyError: err, RequireSigned: ky.RequireSigned != "", SelfDisable: true}
	configure(&s)
	return &service.Manager{Spec: s}
}

// ReadSettings reads what the installer recorded.
func ReadSettings() (Settings, error) {
	var s Settings
	if !filepath.IsAbs(StateDir) {
		return s, os.ErrInvalid
	}
	data, err := fsutil.ReadRegularFileLimited(filepath.Join(StateDir, "helper.json"), 1<<20)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

// CheckBinaries verifies that the helper runs its installed, protected program and native library.
func CheckBinaries() error {
	if !Elevated() || !filepath.IsAbs(BinDir) {
		return errors.New("the helper needs its privileged installation")
	}
	for _, name := range binaries() {
		if err := fsutil.VerifyAdminOnlyPath(filepath.Join(BinDir, name), false); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := service.UpdateSource(BinDir, filepath.Dir(exe)); err != nil {
		return err
	}
	running, err := os.Stat(exe)
	if err != nil {
		return err
	}
	installed, err := os.Stat(svcPath())
	if err != nil || !os.SameFile(running, installed) {
		return errors.New("run the installed helper executable")
	}
	return nil
}

// fileExists reports whether p exists.
func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// exeName adds .exe on Windows.
func exeName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// removeWithParent deletes dir and everything below it, then its parent
// when that is left empty.
// Inputs: dir, a directory that may be absent.
// Side effects: removes files; the parent stays when anything else is in it.
// Notes: a missing dir or parent is not an error, so a repeated uninstall
// succeeds.
func removeWithParent(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	parent := filepath.Dir(dir)
	entries, err := os.ReadDir(parent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || len(entries) > 0 {
		return err
	}
	if err := os.Remove(parent); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// checkRemoval refuses links and untrusted installation folders before any recursive cleanup.
// Notes: an absent installation is safe to uninstall repeatedly.
func checkRemoval(dirs ...string) error {
	for _, dir := range dirs {
		if dir == "" || !filepath.IsAbs(dir) || dir == filepath.Dir(dir) {
			return os.ErrInvalid
		}
		if err := fsutil.VerifyAdminOnlyPath(dir, true); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if link, err := fsutil.IsReparseOrSymlink(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		} else if link {
			return fsutil.ErrSymlink
		}
	}
	return nil
}

// validateInstall checks the native library and recorded folder before stopping an existing service.
// Notes: Manager.Install already checked the engine. Only a Linux AppImage may omit the folder.
func validateInstall(o InstallOptions, b bundlesig.Bundle) error {
	if o.AppDir != "" || runtime.GOOS != "linux" {
		if _, err := service.UpdateSource("", o.AppDir); err != nil {
			return errors.New("invalid installed application directory")
		}
	}
	if b.Version != "" && b.Version != version.Version {
		return errors.New("signed bundle version differs from the installer")
	}
	return checkLibrary(b)
}

// checkLibrary rejects a mismatched native core even when the engine matches this platform.
func checkLibrary(b bundlesig.Bundle) error {
	if err := bundlesig.VerifyExecutablePlatform(b.Data[core.LibraryName()], runtime.GOOS, runtime.GOARCH); err != nil {
		return fmt.Errorf("core library: %w", err)
	}
	return nil
}

// checkUpdate uses only verified engine bytes for the same-version rebuild exception.
func checkUpdate(next, running string, engine []byte, runningBuild string) error {
	var revision string
	if info, err := buildinfo.Read(bytes.NewReader(engine)); err == nil {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				revision = s.Value
				break
			}
		}
	}
	return service.CheckVersion(next, running, true, revision, runningBuild)
}

// signedUpdate verifies Kyokai's two files before staging their exact bytes in one transaction.
func signedUpdate(s service.Spec, dir, running string) error {
	if s.KeyError != nil {
		return s.KeyError
	}
	b, err := s.Verifier.Read(dir)
	if err != nil {
		return err
	}
	if err := s.Validate(b); err != nil {
		return err
	}
	if err := checkLibrary(b); err != nil {
		return err
	}
	if err := checkUpdate(b.Version, running, b.Data[s.Executable], version.Build()); err != nil {
		return err
	}
	return s.Replace(b, nil)
}

// updateFiles serializes a signed replacement and binds its source to the installed application.
func updateFiles(from, running string) error {
	return manager.SelfUpdate(from, running, runtime.GOOS == "linux", func(dir, current string) error { return signedUpdate(manager.Spec, dir, current) }, nil)
}

// deepestFirst lists dir and everything below it, each entry before the
// folder that holds it, so deleting in this order empties folders first;
// nothing for a missing dir.
func deepestFirst(dir string) []string {
	var all []string
	_ = filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			all = append(all, p)
		}
		return nil
	})
	for i, j := 0, len(all)-1; i < j; i, j = i+1, j-1 {
		all[i], all[j] = all[j], all[i]
	}
	return all
}
