package localapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// maxRequestSize bounds one request line; snapshots are responses, so
// requests stay small.
const maxRequestSize = 1 << 20

// Handler answers requests. Handle runs on the connection's goroutine and
// may block; implementations must be safe for concurrent calls.
type Handler interface {
	Handle(ctx context.Context, req Request) Response
	// Stream serves a session (RequestSessionAttach): it sends frames until
	// ctx ends (the client closed the connection or the server stops) and
	// then returns. send fails once the client is gone.
	Stream(ctx context.Context, req Request, send func(Response) error)
	// Media serves a media stream (RequestMedia). It checks the request and
	// returns a refusal, or calls open, which answers OK and hands over the
	// connection for packets, and returns when the stream ends.
	Media(ctx context.Context, req Request, open func() io.ReadWriter) Response
}

// maxSocketPath is the longest socket path the kernel accepts: sun_path
// less its terminating NUL, 104 bytes on macOS and 108 elsewhere.
var maxSocketPath = func() int {
	if runtime.GOOS == "darwin" {
		return 103
	}
	return 107
}()

// ListenOptions configures Listen.
type ListenOptions struct {
	// Path is the socket path.
	Path string
	// Mode is the socket's file mode. A per-user socket is 0600; a system
	// socket is 0660 so its group can connect, or 0666 when other local
	// users may read.
	Mode os.FileMode
	// DirMode is the socket directory's mode when Group is set: 0750 for a
	// group-only socket, 0755 when other users may reach it.
	DirMode os.FileMode
	// Group, when non-zero, chowns the socket directory and socket to
	// that gid (a system socket's authorized group). Requires privilege.
	Group int
	// Authorizer decides each connection's tier.
	Authorizer Authorizer
}

// ListenWith creates the daemon socket with explicit ownership and mode,
// replacing a stale one but refusing to take over from a live daemon.
// A zero Mode means 0600 (the per-user default).
// Notes: a path longer than the kernel's limit is refused with a readable
// error instead of bind's EINVAL.
func ListenWith(o ListenOptions) (net.Listener, error) {
	path := o.Path
	if len(path) > maxSocketPath {
		return nil, fmt.Errorf("socket path is %d bytes, longer than the %d this system allows: %s", len(path), maxSocketPath, path)
	}
	socket := localipc.Socket{Path: path, RuntimeDir: userRuntimeDir(), Mode: o.Mode, DirMode: o.DirMode, Group: o.Group, Secure: secureSocket}
	ln, err := socket.Listen()
	if err != nil {
		return nil, err
	}
	// Closing removes the socket file only while it is still this one: an
	// engine that stops late must not remove the socket of the engine
	// started after it.
	ul := ln.(*net.UnixListener)
	ul.SetUnlinkOnClose(false)
	own, err := os.Lstat(path)
	if err != nil {
		ln.Close()
		return nil, err
	}
	return &ownedListener{UnixListener: ul, path: path, own: own}, nil
}

// ownedListener is a socket listener that, closing, removes its socket
// file only when the path still names that socket.
type ownedListener struct {
	*net.UnixListener
	path string
	// own is the socket file as created. Without it ListenWith refuses startup.
	own os.FileInfo
}

// Close stops listening and removes the socket file if it is still this
// listener's.
func (l *ownedListener) Close() error {
	err := l.UnixListener.Close()
	if now, statErr := os.Lstat(l.path); statErr == nil && os.SameFile(l.own, now) {
		_ = os.Remove(l.path)
	}
	return err
}

// ServeWith accepts connections until ctx is cancelled or the listener fails, answering each
// request on its own line. Access is decided once per connection from the
// kernel-reported peer identity (see Authorizer); connections whose
// identity cannot be read, or that belong to another user, are closed
// without a reply.
//
// authz decides who is served: the per-user engine's own user, or the
// helper's operator and group.
func ServeWith(ctx context.Context, ln net.Listener, h Handler, authz Authorizer) error {
	ctx, cancel := context.WithCancel(ctx)
	var connections sync.WaitGroup
	defer connections.Wait()
	// End attached sessions before waiting, including on a permanent Accept error.
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	open := make(chan struct{}, maxConnections)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		accepted := time.Now()
		select {
		case open <- struct{}{}:
		default:
			// Too many at once: this one is closed unanswered.
			conn.Close()
			continue
		}
		connections.Add(1)
		go func() {
			defer connections.Done()
			defer func() { <-open }()
			serveConn(ctx, conn, h, authz, accepted)
		}()
	}
}

// maxConnections bounds the connections served at once, so that an
// authorized client opening many cannot exhaust the engine.
const maxConnections = 256

// requestWait is how long a connection may stay silent before each request
// line arrives; a session or a stream then sets its own deadlines.
var requestWait = 10 * time.Second

// serveConn answers one connection's requests, once its peer is allowed,
// until it closes or ctx ends.
// Inputs: accepted, when the connection was accepted (Windows checks that
// the peer's process is older).
func serveConn(ctx context.Context, conn net.Conn, h Handler, authz Authorizer, accepted time.Time) {
	defer conn.Close()
	done := make(chan struct{})
	defer close(done)
	// The goroutine takes ctx's channel now, not the variable: ctx is
	// wrapped below, and an interface read while it is written can tear
	// (regression: a test's context came out corrupt and its run crashed).
	stop := ctx.Done()
	go func() {
		select {
		case <-stop:
			// Interrupt idle reads without racing the final response from an
			// active shutdown handler. The handler receives ctx cancellation;
			// its response is written before serveConn closes the connection.
			_ = conn.SetReadDeadline(time.Now())
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		case <-done:
		}
	}()
	peer, err := localipc.PeerCredentials(conn, accepted)
	grant := authz.grant(peer)
	if err != nil || grant < localipc.Write {
		// No identity, or not authorized: answer nothing at all.
		return
	}
	ctx = WithOwner(ctx, grant == localipc.Owner)
	reader := bufio.NewReaderSize(conn, maxRequestSize)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(requestWait))
		// After the deadline: a stop that set its own is not undone.
		if ctx.Err() != nil {
			return
		}
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// ReadSlice never allocates beyond the request limit. Do not echo
			// attacker-controlled input (it can also contain config secrets).
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			_, _ = conn.Write([]byte(fmt.Sprintf("{\"version\":%d,\"ok\":false,\"error\":\"request exceeds one MiB limit\"}\n", ProtocolVersion)))
			return
		}
		if err != nil {
			if err != io.EOF {
				// The peer went away mid-line; nothing to answer.
				_ = err
			}
			return
		}
		var req Request
		var resp Response
		if err := json.Unmarshal(line, &req); err != nil {
			resp = Response{Version: ProtocolVersion, OK: false, Error: "bad request: " + err.Error()}
		} else if req.Version != ProtocolVersion {
			resp = Response{Version: ProtocolVersion, OK: false,
				Error: fmt.Sprintf("protocol version mismatch: request %d, daemon %d", req.Version, ProtocolVersion)}
		} else if !requestScopes.Allows(req.Type, grant) {
			resp = Fail(CodeInvalid, "unknown or unauthorized request")
		} else if req.Type == RequestSessionAttach {
			stream(ctx, conn, reader, h, req)
			return
		} else if req.Type == RequestMedia || req.Type == RequestTunnelOpen {
			media(ctx, conn, reader, h, req)
			return
		} else {
			resp = h.Handle(ctx, req)
		}
		if resp.Version == 0 {
			resp.Version = ProtocolVersion
		}
		payload, err := json.Marshal(resp)
		if err != nil {
			return
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write(append(payload, '\n')); err != nil {
			return
		}
	}
}

// stream runs a session on conn: the handler's frames are written as
// lines, and the session ends when the client closes its side (detected by
// a read returning) or the server stops.
func stream(ctx context.Context, conn net.Conn, reader *bufio.Reader, h Handler, req Request) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var changes chan bool
	if req.StatusVisible != nil {
		changes = make(chan bool, 2)
		req.VisibilityChanges = changes
	}
	go func() {
		defer cancel()
		_ = conn.SetReadDeadline(time.Time{})
		if changes == nil {
			_, _ = reader.ReadByte()
			return
		}
		visible := *req.StatusVisible
		for {
			line, err := reader.ReadSlice('\n')
			if err != nil || (string(line) != "true\n" && string(line) != "false\n") {
				return
			}
			// Queue a suspend and restore in order even during a slow status write.
			next := line[0] == 't'
			if next == visible {
				continue
			}
			select {
			case changes <- next:
				visible = next
			case <-ctx.Done():
				return
			}
		}
	}()
	var mu sync.Mutex
	send := func(resp Response) error {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		payload, err := resp.marshal()
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		// A full slice: the payload may be one frame shared by every
		// session, whose spare capacity append must not write into.
		if _, err := conn.Write(append(payload[:len(payload):len(payload)], '\n')); err != nil {
			cancel()
			return err
		}
		return nil
	}
	h.Stream(ctx, req, send)
}

// media runs a media stream on conn: the handler either refuses (the
// answer is written as usual) or opens it, after which the connection
// carries packets in both directions until either side closes it.
func media(ctx context.Context, conn net.Conn, reader *bufio.Reader, h Handler, req Request) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	write := func(resp Response) bool {
		resp.Version = ProtocolVersion
		payload, err := json.Marshal(resp)
		if err != nil {
			return false
		}
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, err = conn.Write(append(payload, '\n'))
		return err == nil
	}
	opened := false
	resp := h.Media(ctx, req, func() io.ReadWriter {
		opened = true
		write(Response{OK: true})
		_ = conn.SetDeadline(time.Time{})
		// Packets the client sent are read through the request reader,
		// which may already hold some of them.
		return struct {
			io.Reader
			io.Writer
		}{reader, conn}
	})
	if !opened {
		write(resp)
	}
}
