package helper

// The macOS helper (doc/en-us/run-modes.md): a LaunchDaemon running the
// engine as root, and a LaunchAgent running the session agent in the
// signed-in user's session and at the login window. Both run the helper's
// own copy of Kyokai Helper.app, the bundle beside the app's engine that
// holds the core library and an engine of its own, so that macOS lists the
// agent's permissions as "Kyokai Helper".
// Adapted from EasyTier MyGo's internal/helper (same author, GPL-3.0,
// relicensed under AGPL-3.0 here).

import (
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/service"
)

// Labels of the launchd jobs: the engine (a daemon) and the session agent.
const (
	DaemonLabel = "com.yuanzhe.kyokai.helper"
	AgentLabel  = "com.yuanzhe.kyokai.agent"
)

// root holds the helper's bundle, state and sockets; administrator-owned.
const root = "/Library/Application Support/Kyokai"

// BundleName is the helper's bundle, in the app's resources/bin and here.
const BundleName = core.HelperBundle

var (
	// BundleDir is the helper's copy of the engine's bundle.
	BundleDir = filepath.Join(root, BundleName)
	// BinDir holds the bundle's kyokai-svc and core library.
	BinDir = filepath.Join(BundleDir, "Contents", "MacOS")
	// StateDir is the helper's state: identity, secrets (the System
	// Keychain), logs; root only.
	StateDir = filepath.Join(root, "state")
	// SocketPath is the helper's local API socket. Every local user can
	// connect; the helper serves only its operator and the kyokai group.
	SocketPath = filepath.Join(root, "ctl.sock")
	// AgentSocket is where the session agent reaches the helper; the
	// helper checks that a connection is its own agent.
	AgentSocket = filepath.Join(root, "agent.sock")
)

// configure keeps both launchd labels and the independently signed helper bundle.
func configure(s *service.Spec) {
	s.Label, s.AgentLabel, s.BundleName = DaemonLabel, AgentLabel, BundleName
}

// daemonPlist returns the system launchd job location.
func daemonPlist() string { return "/Library/LaunchDaemons/" + DaemonLabel + ".plist" }

// agentPlist returns the graphical session job location.
func agentPlist() string { return "/Library/LaunchAgents/" + AgentLabel + ".plist" }

// Elevated reports whether this process runs as root.
func Elevated() bool { return os.Geteuid() == 0 }

// GroupSID is empty outside Windows.
func GroupSID() string { return "" }

// GroupGID is this computer's own `kyokai` group's id, when an
// administrator created it (localGroupGID).
func GroupGID() (uint32, bool) { return localGroupGID(Group) }

// plist writes a launchd job description.
func plist(label string, args []string, extra string) string {
	const association = "<key>AssociatedBundleIdentifiers</key><array><string>com.yuanzhe.kyokai</string></array>\n"
	return service.Plist(label, args, association+extra)
}

// daemonJob runs the engine as root from boot; the run mode (Follow GUI or
// Background) decides when it serves sessions.
func daemonJob() string {
	return plist(DaemonLabel, []string{svcPath(), "run", "--host", "helper"},
		fmt.Sprintf("\t<key>StandardErrorPath</key><string>%s</string>\n", html.EscapeString(filepath.Join(StateDir, "helper.log"))))
}

// agentJob runs the session agent in every graphical session (as its
// user) and at the login window (as root), where it captures and injects.
func agentJob() string {
	return plist(AgentLabel, []string{svcPath(), "agent", "--socket", AgentSocket},
		"\t<key>LimitLoadToSessionType</key>\n\t<array><string>Aqua</string><string>LoginWindow</string></array>\n"+
			"\t<key>ProcessType</key><string>Interactive</string>\n")
}

// consoleUID is the user signed in at the screen, or false at the login
// window.
func consoleUID() (uint32, bool) {
	var st syscall.Stat_t
	if err := syscall.Stat("/dev/console", &st); err != nil || st.Uid == 0 {
		return 0, false
	}
	return st.Uid, true
}

// Install copies the app's Kyokai Helper bundle, records the operator and
// loads the daemon and the session agent.
// Inputs: o.From, the app's bin folder holding kyokai-svc and the bundle;
// o.OperatorUID, the installing user.
// Side effects: writes under /Library; starts both launchd jobs.
func Install(o InstallOptions) error {
	if !Elevated() {
		return errors.New("installing the helper needs administrator rights")
	}
	if _, err := service.UpdateSource("", o.AppDir); err != nil {
		return err
	}
	src, err := service.UpdateSource("", filepath.Join(o.From, BundleName))
	if err != nil {
		return err
	}
	if !fileExists(filepath.Join(src, "Contents", "MacOS", "kyokai-svc")) {
		return fmt.Errorf("install: no engine bundle at %s", src)
	}
	bootout()
	if err := prepareDir(root, 0o755); err != nil {
		return err
	}
	if err := placeBundle(src); err != nil {
		return err
	}
	if err := prepareDir(StateDir, 0o700); err != nil {
		return err
	}
	uid := o.OperatorUID
	if err := fsutil.WriteJSON(filepath.Join(StateDir, "helper.json"), Settings{OperatorUID: &uid, AppDir: o.AppDir}); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(daemonPlist(), []byte(daemonJob()), 0o644); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(agentPlist(), []byte(agentJob()), 0o644); err != nil {
		return err
	}
	if err := launchctl("bootstrap", "system", daemonPlist()); err != nil {
		return err
	}
	if uid, ok := consoleUID(); ok {
		return launchctl("bootstrap", fmt.Sprintf("gui/%d", uid), agentPlist())
	}
	return nil
}

// placeBundle copies a bundle into BundleDir, owned by root and writable
// by root only, replacing the one there.
func placeBundle(src string) error {
	tmp := BundleDir + ".new"
	if err := copyBundle(src, tmp); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := checkBundle(tmp, ""); err != nil {
		return err
	}
	return swapBundle(tmp)
}

// checkBundle verifies both native architectures and reads the build only from the staged copy.
func checkBundle(tmp, running string) error {
	dir, err := service.UpdateSource("", filepath.Join(tmp, "Contents", "MacOS"))
	if err != nil {
		return err
	}
	b, err := manager.Spec.ReadFiles(dir)
	if err != nil {
		return err
	}
	if err := manager.Spec.Validate(b); err != nil {
		return err
	}
	if err := checkLibrary(b); err != nil {
		return err
	}
	if running == "" {
		return nil
	}
	v, err := bundleVersion(tmp)
	if err != nil {
		return err
	}
	return checkUpdate(v, running, b.Data[manager.Spec.Executable], version.Build())
}

// copyBundle copies the bundle at src to tmp as root's: owned by
// root:wheel, without the source's ACLs or extended attributes, writable by
// root only.
// Side effects: replaces tmp; removes it when a step fails.
// Notes: the code signature lives in the bundle's files (_CodeSignature,
// the executables), not in extended attributes. Without --noacl and chmod
// the copy kept the source's permissions and ACLs, so whoever owned the
// app's folder could still change what root runs.
func copyBundle(src, tmp string) error {
	_ = os.RemoveAll(tmp)
	for _, args := range [][]string{
		{"ditto", "--noacl", "--noextattr", src, tmp},
		{"chown", "-R", "root:wheel", tmp},
		{"chmod", "-R", "-N", tmp},
		{"chmod", "-R", "u=rwX,go=rX", tmp},
	} {
		if err := service.System(args[0], args[1:]...); err != nil {
			_ = os.RemoveAll(tmp)
			return err
		}
	}
	return nil
}

// swapBundle puts the bundle at tmp in place of BundleDir.
func swapBundle(tmp string) error {
	old := BundleDir + ".old"
	_ = os.RemoveAll(old)
	_ = os.Rename(BundleDir, old)
	if err := os.Rename(tmp, BundleDir); err != nil {
		_ = os.Rename(old, BundleDir)
		return err
	}
	return os.RemoveAll(old)
}

// bootout stops both jobs wherever they run.
func bootout() {
	_ = launchctl("bootout", "system/"+DaemonLabel)
	if uid, ok := consoleUID(); ok {
		_ = launchctl("bootout", fmt.Sprintf("gui/%d/%s", uid, AgentLabel))
	}
	_ = launchctl("bootout", "loginwindow/"+AgentLabel)
}

// uninstall stops and removes both jobs and the helper's bundle and
// sockets, and with purge its state (identity and trusted devices).
// Side effects: removes /Library/Application Support/Kyokai once empty.
func uninstall(purge bool) error {
	if !Elevated() {
		return errors.New("removing the helper needs administrator rights")
	}
	if err := checkRemoval(root, BundleDir, StateDir); err != nil {
		return err
	}
	bootout()
	for _, p := range []string{daemonPlist(), agentPlist(), SocketPath, AgentSocket} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.RemoveAll(BundleDir); err != nil {
		return err
	}
	if purge {
		if err := os.RemoveAll(StateDir); err != nil {
			return err
		}
		forgetKey()
	}
	if err := os.Remove(root); err != nil && !errors.Is(err, os.ErrNotExist) && !isNotEmpty(err) {
		return err
	}
	return nil
}

// isNotEmpty recognizes both errors returned for a directory that still has children.
func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}

// Installed reports whether the helper is installed, from its daemon's
// property list alone: unlike Inspect it starts no process, so the GUI asks
// it as it starts.
func Installed() bool { return fileExists(daemonPlist()) }

// SelfUpdate replaces the helper's bundle with the app's, when its code
// signature satisfies the installed bundle's designated requirement (the
// same signing identity), and restarts both jobs.
// Inputs: from, the app folder a request named, which must be the one
// recorded at install (the only source); running, this helper's version.
// Side effects: replaces BundleDir; this process exits a second later.
// Notes: the bundle is copied into a root-owned folder first and that copy
// is checked and installed, so a file swapped in the app's folder after
// the check is not installed. An ad hoc signed build never satisfies the
// requirement, so it needs the administrator prompt instead.
func SelfUpdate(from, running string) error {
	return manager.SelfUpdate(from, running, false, updateMac, nil)
}

// updateMac checks the installed signing requirement on the protected copy before replacement.
func updateMac(dir, running string) error {
	req, err := designatedRequirement(BundleDir)
	if err != nil {
		return err
	}
	if _, err := service.UpdateSource("", filepath.Join(dir, BundleName)); err != nil {
		return err
	}
	tmp := BundleDir + ".new"
	if err := copyBundle(filepath.Join(dir, BundleName), tmp); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := service.System("codesign", "--verify", "--deep", "--strict", "-R="+req, tmp); err != nil {
		return fmt.Errorf("the app's engine is not signed like the helper: %w", err)
	}
	if err := checkBundle(tmp, running); err != nil {
		return err
	}
	if err := swapBundle(tmp); err != nil {
		return err
	}
	go func() {
		time.Sleep(time.Second)
		if uid, ok := consoleUID(); ok {
			_ = launchctl("kickstart", "-k", fmt.Sprintf("gui/%d/%s", uid, AgentLabel))
		}
		os.Exit(0) // launchd starts the daemon again (KeepAlive)
	}()
	return nil
}

// designatedRequirement is the code requirement a bundle's signature
// designates (for a real identity: its identifier and certificate).
func designatedRequirement(bundle string) (string, error) {
	out, err := exec.Command("/usr/bin/codesign", "-d", "-r-", bundle).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("codesign: %v: %s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if r, ok := strings.CutPrefix(line, "designated => "); ok {
			return r, nil
		}
	}
	return "", errors.New("the helper's bundle designates no requirement")
}

// bundleVersion reads a bundle's CFBundleShortVersionString.
func bundleVersion(bundle string) (string, error) {
	out, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleShortVersionString",
		filepath.Join(bundle, "Contents", "Info.plist")).Output()
	if err != nil {
		return "", fmt.Errorf("bundle version: %v", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// retire removes the helper from inside its own daemon once the app is
// gone: both jobs, the bundle, the state and the sockets. Unloading the
// daemon ends this process, so it comes last.
func retire() error {
	if uid, ok := consoleUID(); ok {
		_ = launchctl("bootout", fmt.Sprintf("gui/%d/%s", uid, AgentLabel))
	}
	_ = launchctl("bootout", "loginwindow/"+AgentLabel)
	for _, p := range []string{daemonPlist(), agentPlist(), SocketPath, AgentSocket} {
		_ = os.Remove(p)
	}
	if err := os.RemoveAll(root); err != nil {
		return err
	}
	forgetKey()
	return launchctl("bootout", "system/"+DaemonLabel)
}

// forgetKey deletes the helper's secrets key from the System keychain,
// where the store keeps it when it runs as root; without its state the key
// unlocks nothing.
func forgetKey() {
	_ = service.System("security", "delete-generic-password", "-s", "com.yuanzhe.kyokai",
		"-a", "master-key", "/Library/Keychains/System.keychain")
}

// launchctl manages the registered daemon and session agent.
func launchctl(args ...string) error { return service.System("launchctl", args...) }

// CheckState refuses to run the helper on folders it cannot trust: its
// data folder (bundle and sockets) and its state folder must belong to
// root, and no one else may change them.
func CheckState() error {
	for _, dir := range []string{root, StateDir} {
		if err := checkTrusted(dir); err != nil {
			return err
		}
	}
	return nil
}

// localGroupGID reads a group's id from the local directory node (dscl's
// "."), this Mac's own groups.
// Notes: user.LookupGroup also finds a network directory's group of the
// same name, which is not this Mac's to grant.
func localGroupGID(name string) (uint32, bool) {
	out, err := exec.Command("/usr/bin/dscl", ".", "-read", "/Groups/"+name, "PrimaryGroupID").Output()
	if err != nil {
		return 0, false
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "PrimaryGroupID:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseUint(strings.TrimSpace(v), 10, 32)
	return uint32(id), err == nil
}
