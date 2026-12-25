//go:build windows

package androidhost

import (
	"errors"
	"net"
)

// connFromFD is unsupported on Windows desktop targets; Android Binder
// Os.socketpair FDs only exist on Unix/Android kernels.
func connFromFD(_ int, _ string) (net.Conn, error) {
	return nil, errors.ErrUnsupported
}
