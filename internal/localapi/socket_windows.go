package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"time"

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

// readConn wraps conn on Windows to work around the afunix.sys kernel bug
// (golang/go#83125) where a blocked Read on an AF_UNIX socket can miss the
// peer's close notification until interrupted by a read deadline, after which
// the very next Read on the same socket observes io.EOF immediately.
func readConn(ctx context.Context, conn net.Conn, probe time.Duration) io.Reader {
	if probe <= 0 {
		return conn
	}
	return winUnixReader{ctx: ctx, conn: conn, probe: probe}
}

type winUnixReader struct {
	ctx   context.Context
	conn  net.Conn
	probe time.Duration
}

func (r winUnixReader) Read(p []byte) (int, error) {
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		deadline := time.Now().Add(r.probe)
		if d, ok := r.ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		if err := r.conn.SetReadDeadline(deadline); err != nil {
			return 0, err
		}
		n, err := r.conn.Read(p)
		if n > 0 {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return n, nil
			}
			return n, err
		}
		if err == nil {
			return 0, nil
		}
		if errors.Is(err, os.ErrDeadlineExceeded) {
			if r.ctx.Err() != nil {
				return 0, r.ctx.Err()
			}
			continue
		}
		return 0, err
	}
}
