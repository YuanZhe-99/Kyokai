//go:build darwin || linux

package helper

import (
	"fmt"
	"os"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// prepareDir makes dir a folder of root's that only root may change, with
// mode: one that someone else made, or that others may change, or a link,
// is moved aside to dir.untrusted-<time> first and never adopted.
// Side effects: may rename dir; creates it; sets its owner and mode.
func prepareDir(dir string, mode os.FileMode) error {
	if _, err := os.Lstat(dir); err == nil && checkTrusted(dir) != nil {
		aside := fmt.Sprintf("%s.untrusted-%d", dir, time.Now().UnixNano())
		if err := os.Rename(dir, aside); err != nil {
			return fmt.Errorf("move aside %s, which someone else made: %w", dir, err)
		}
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	if err := os.Lchown(dir, 0, 0); err != nil {
		return err
	}
	if err := os.Chmod(dir, mode); err != nil {
		return err
	}
	return checkTrusted(dir)
}

// checkTrusted reports why dir is not a folder only root controls: it is a
// symbolic link or not a folder, it belongs to another user, or its group
// or others may write to it.
func checkTrusted(dir string) error {
	if link, err := fsutil.IsReparseOrSymlink(dir); err != nil {
		return err
	} else if link {
		return fsutil.ErrSymlink
	}
	return fsutil.VerifyAdminOnlyPath(dir, true)
}

// Inspect uses the registered unit or label and runs the trusted service's version command.
func Inspect() Status {
	if !Installed() {
		return Status{}
	}
	if fsutil.VerifyAdminOnlyPath(svcPath(), false) != nil {
		return Status{Installed: true}
	}
	q := manager.Spec.Inspect()
	return Status{Installed: q.Installed, Active: q.Active, Version: q.Version}
}

// Uninstall serializes explicit removal with signed updates.
func Uninstall(purge bool) error { return manager.Uninstall(purge, uninstall) }

// Retire removes the registered helper from its own service process after the host checks.
func Retire() error {
	return manager.Uninstall(true, func(bool) error {
		if err := CheckState(); err != nil {
			return err
		}
		if err := checkRemoval(BinDir); err != nil {
			return err
		}
		return retire()
	})
}

// IsHelper reports whether p, the process listening on SocketPath as a
// client sees it, is the helper itself: root. The GUI checks it before
// sending anything to the helper (localapi.RequireServer).
func IsHelper(p localapi.Peer) bool { return p.Known && p.UID == 0 }
