package localapi

import (
	"os"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// CurrentSID returns the Windows account running this engine.
func CurrentSID() string { return localipc.CurrentSID() }

// secureSocket grants local users transport access only on the helper socket.
func secureSocket(path string, mode os.FileMode, _ int) error {
	if mode&0006 == 0 {
		return nil
	}
	return fsutil.LockDownSocketFile(path, nil, true)
}
