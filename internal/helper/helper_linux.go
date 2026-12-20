package helper

// The Linux helper (doc/en-us/run-modes.md): a systemd system service
// running the engine as root, and a systemd user service running the
// session agent in every graphical session, which captures and injects
// there. Both run the helper's own root-owned copy of kyokai-svc and the
// core library.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/service"
)

// Names of the units: the engine (a system service) and the session agent
// (a user service in every graphical session).
const (
	ServiceUnit = "kyokai-helper.service"
	AgentUnit   = "kyokai-agent.service"
)

var (
	// BinDir holds the helper's kyokai-svc and core library; root only may
	// change them.
	BinDir = "/usr/local/lib/kyokai/helper"
	// StateDir is the helper's state: identity, secrets (their key sealed
	// by systemd-creds), logs; root only.
	StateDir = "/var/lib/kyokai"
	// SocketPath is the helper's local API socket. Every local user can
	// connect; the helper serves only its operator and the kyokai group.
	SocketPath = "/run/kyokai/ctl.sock"
	// AgentSocket is where the session agent reaches the helper; the
	// helper checks that a connection is its own agent.
	AgentSocket = "/run/kyokai/agent.sock"
)

// configure keeps the registered unit name distinct from the runtime directory.
func configure(s *service.Spec) {
	s.Name, s.DisplayName, s.Description = strings.TrimSuffix(ServiceUnit, ".service"), "Kyokai", "Kyokai helper"
}

// serviceFile is the root service's system unit.
func serviceFile() string { return "/etc/systemd/system/" + ServiceUnit }

// agentFile is the desktop session's user unit.
func agentFile() string { return "/etc/systemd/user/" + AgentUnit }

// Elevated reports whether this process runs as root.
func Elevated() bool { return os.Geteuid() == 0 }

// GroupSID is empty outside Windows.
func GroupSID() string { return "" }

// GroupGID is this computer's own `kyokai` group's id, when an
// administrator created it (localGroupGID).
func GroupGID() (uint32, bool) { return localGroupGID(Group) }

// serviceUnit runs the engine as root from boot, started again when it
// ends; systemd makes its socket folder (/run/kyokai, which everyone may
// enter) and its state folder (root only).
func serviceUnit() string {
	s := manager.Spec
	s.Name = "kyokai"
	return s.ServiceUnit()
}

// agentUnit runs the session agent in every graphical session, as its
// user, with the session's display.
func agentUnit() string {
	return manager.Spec.AgentUnit()
}

// sessionUsers are the users with a running user manager, whose sessions
// get the agent at once rather than at their next sign-in.
func sessionUsers() []string {
	tool, err := fsutil.SystemBin("loginctl")
	if err != nil {
		return nil
	}
	cmd := exec.Command(tool, "list-users", "--no-legend")
	cmd.Env = []string{"PATH=" + fsutil.TrustedPATH(), "LANG=C"}
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var names []string
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 2 && f[0] != "0" {
			names = append(names, f[1])
		}
	}
	return names
}

// userCtl runs systemctl in a user's manager.
func userCtl(name string, args ...string) error {
	return systemctl(append([]string{"--user", "--machine=" + name + "@.host"}, args...)...)
}

// Install copies the app's kyokai-svc and core library, records the
// operator, and starts the engine's service and the session agent.
// Inputs: o.From, the app's bin folder; o.OperatorUID, the installing user.
// Side effects: writes under /usr/local/lib, /var/lib and /etc/systemd;
// starts both services, the agent in every running session.
func Install(o InstallOptions) error {
	if !Elevated() {
		return errors.New("installing the helper needs administrator rights")
	}
	if err := checkOperator(os.Getenv("PKEXEC_UID"), o.OperatorUID); err != nil {
		return err
	}
	return manager.Install(o.From, true, func(_ string, b bundlesig.Bundle) error {
		if err := validateInstall(o, b); err != nil {
			return err
		}
		return registerLinux(o, b)
	})
}

// checkOperator binds the service operator to the invoking account when pkexec elevated the command.
func checkOperator(caller string, operator uint32) error {
	if caller == "" {
		return nil
	}
	uid, err := strconv.ParseUint(caller, 10, 32)
	if err != nil || uint32(uid) != operator {
		return fmt.Errorf("the operator does not match the invoking user")
	}
	return nil
}

// registerLinux installs the verified pair and registers the two existing unit names.
func registerLinux(o InstallOptions, b bundlesig.Bundle) error {
	if err := os.MkdirAll(filepath.Dir(BinDir), 0755); err != nil {
		return err
	}
	if err := checkTrusted(filepath.Dir(BinDir)); err != nil {
		return err
	}
	if err := prepareDir(BinDir, 0755); err != nil {
		return err
	}
	if Installed() {
		if err := systemctl("stop", ServiceUnit); err != nil {
			return err
		}
	}
	if err := manager.Spec.Replace(b, nil); err != nil {
		return err
	}
	if err := prepareDir(StateDir, 0o700); err != nil {
		return err
	}
	uid := o.OperatorUID
	if err := fsutil.WriteJSON(filepath.Join(StateDir, "helper.json"), Settings{OperatorUID: &uid, AppDir: o.AppDir}); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(serviceFile(), []byte(serviceUnit()), 0o644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(agentFile()), 0o755); err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(agentFile(), []byte(agentUnit()), 0o644); err != nil {
		return err
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	if err := systemctl("enable", "--now", ServiceUnit); err != nil {
		return err
	}
	if err := systemctl("--global", "enable", AgentUnit); err != nil {
		return err
	}
	for _, name := range sessionUsers() {
		_ = userCtl(name, "daemon-reload")
		_ = userCtl(name, "restart", AgentUnit)
	}
	return nil
}

// uninstall stops and removes both services and the helper's files and
// sockets, and with purge its state (identity and trusted devices).
func uninstall(purge bool) error {
	if !Elevated() {
		return errors.New("removing the helper needs administrator rights")
	}
	if err := checkRemoval(BinDir, StateDir, filepath.Dir(SocketPath)); err != nil {
		return err
	}
	unload()
	for _, p := range []string{serviceFile(), agentFile(), SocketPath, AgentSocket} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_ = systemctl("daemon-reload")
	if err := removeWithParent(BinDir); err != nil {
		return err
	}
	if purge {
		return os.RemoveAll(StateDir)
	}
	return nil
}

// unload stops the agent in every session and the engine's service, and
// disables both.
func unload() {
	for _, name := range sessionUsers() {
		_ = userCtl(name, "stop", AgentUnit)
	}
	_ = systemctl("--global", "disable", AgentUnit)
	_ = systemctl("disable", "--now", ServiceUnit)
}

// Installed reports whether the helper is installed, from its service file
// alone: unlike Inspect it starts no process, so the GUI asks it as it
// starts.
func Installed() bool { return fileExists(serviceFile()) }

// SelfUpdate installs the app's signed bundle (bundle.json and bundle.sig
// beside its kyokai-svc, as on Windows) over the helper's files, then exits
// for systemd to start the new one and restarts the agents.
// Inputs: from, the app folder a request named (empty: the recorded one;
// another is refused, updateSource); running, this helper's version.
// Side effects: replaces the files in BinDir; this process exits a second
// later.
// Notes: the bundle is read once and exactly its verified bytes are
// written, so a file swapped in the app's folder after the check is not
// installed. An unsigned build needs the administrator prompt instead.
func SelfUpdate(from, running string) error {
	if err := updateFiles(from, running); err != nil {
		return err
	}
	go func() {
		time.Sleep(time.Second)
		for _, name := range sessionUsers() {
			_ = userCtl(name, "restart", AgentUnit)
		}
		os.Exit(0) // systemd starts the service again (Restart=always)
	}()
	return nil
}

// retire removes the helper from inside its own service once the app is
// gone or its operator asks: the agents, the units, the files, the state
// and the sockets. Stopping the service ends this process, so it comes
// last.
func retire() error {
	for _, name := range sessionUsers() {
		_ = userCtl(name, "stop", AgentUnit)
	}
	_ = systemctl("--global", "disable", AgentUnit)
	_ = systemctl("disable", ServiceUnit)
	for _, p := range []string{serviceFile(), agentFile(), SocketPath, AgentSocket} {
		_ = os.Remove(p)
	}
	_ = systemctl("daemon-reload")
	if err := removeWithParent(BinDir); err != nil {
		return err
	}
	if err := os.RemoveAll(StateDir); err != nil {
		return err
	}
	return systemctl("stop", "--no-block", ServiceUnit)
}

// systemctl manages Kyokai's fixed system and user units.
func systemctl(args ...string) error { return service.System("systemctl", args...) }

// CheckState refuses to run the helper on folders it cannot trust: its
// state folder and its socket's folder must belong to root, and no one
// else may change them.
func CheckState() error {
	for _, dir := range []string{StateDir, filepath.Dir(SocketPath)} {
		if err := checkTrusted(dir); err != nil {
			return err
		}
	}
	return nil
}

// localGroupGID finds name in /etc/group, this computer's own groups.
// Notes: user.LookupGroup also asks the name service (LDAP, a directory
// service), whose group of the same name is not this computer's to grant.
func localGroupGID(name string) (uint32, bool) {
	data, err := os.ReadFile("/etc/group")
	if err != nil {
		return 0, false
	}
	return groupGID(string(data), name)
}

// groupGID finds a group's id in the text of an /etc/group file
// (name:password:gid:members).
func groupGID(group, name string) (uint32, bool) {
	for _, line := range strings.Split(group, "\n") {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) >= 3 && f[0] == name {
			id, err := strconv.ParseUint(f[2], 10, 32)
			return uint32(id), err == nil
		}
	}
	return 0, false
}
