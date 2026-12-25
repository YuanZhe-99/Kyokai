//go:build !windows

package androidhost

import (
	"errors"
	"fmt"
	"net"
	"os"
)

// errInvalidFD reports a negative or invalid Binder socketpair descriptor.
var errInvalidFD = errors.New("androidhost: invalid file descriptor")

// connFromFD wraps a detached Unix socketpair file descriptor from Android
// Binder ParcelFileDescriptor.detachFd() into a net.Conn and closes the original fd.
func connFromFD(fd int, name string) (net.Conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("%w: %d", errInvalidFD, fd)
	}
	if name == "" {
		name = "kyokai-android-bridge"
	}
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		return nil, fmt.Errorf("%w: %d", errInvalidFD, fd)
	}
	defer f.Close()
	return net.FileConn(f)
}
