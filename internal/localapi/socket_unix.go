//go:build !windows

package localapi

import (
	"context"
	"io"
	"net"
	"os"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// secureSocket applies the requested Unix mode and group.
func secureSocket(path string, mode os.FileMode, group int) error {
	return localipc.SecureSocket(path, mode, group)
}

// readConn returns conn directly on Unix, where AF_UNIX delivers peer close
// wakeups reliably without periodic deadline probes.
func readConn(_ context.Context, conn net.Conn, _ time.Duration) io.Reader {
	return conn
}
