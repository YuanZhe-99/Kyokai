//go:build !windows

package localapi

import (
	"github.com/YuanZhe-99/MyGo-Helper/localipc"
	"os"
)

// secureSocket applies the requested Unix mode and group.
func secureSocket(path string, mode os.FileMode, group int) error {
	return localipc.SecureSocket(path, mode, group)
}
