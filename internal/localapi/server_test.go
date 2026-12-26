package localapi

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// An engine that stops late must not remove the socket of the engine
// started after it (which left that one unreachable and restarted in a
// loop), while its own socket file goes when it closes.
func TestClosingRemovesOnlyItsOwnSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "e.sock")
	old, err := ListenWith(ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	// The old engine is still stopping when its file is taken over: the
	// stale file goes and a new engine listens on the path.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	next, err := ListenWith(ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	// Now the old one closes.
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatalf("the newer engine's socket is gone: %v", err)
	}
	conn.Close()
	// Its own socket file goes when it closes.
	if err := next.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("closing left its own socket file: %v", err)
	}
}

// ownerTier is a handler that answers whether a request came from the
// owner tier.
type ownerTier struct{}

func (ownerTier) Handle(ctx context.Context, _ Request) Response { return Response{OK: IsOwner(ctx)} }

func (ownerTier) Stream(context.Context, Request, func(Response) error) {}

func (ownerTier) Media(context.Context, Request, func() io.ReadWriter) Response { return Response{} }

// Stopping the server ends its idle connections at once, each served as
// its owner until then (regression: the watcher that ends them read ctx
// while serveConn wrapped it with the tier, and the torn context crashed a
// test run; `go test -race` reports the old code here).
func TestStopEndsIdleConnections(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s.sock")
	ln, err := ListenWith(ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() {
		served <- ServeWith(ctx, ln, ownerTier{}, Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: CurrentSID()})
	}()
	req, _ := json.Marshal(Request{Version: ProtocolVersion, Type: RequestStatus})
	for range 8 {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write(append(req, '\n')); err != nil {
			t.Fatal(err)
		}
		var resp Response
		if err := json.NewDecoder(conn).Decode(&resp); err != nil {
			t.Fatal(err)
		}
		if !resp.OK {
			t.Fatal("a connection was not served as its owner")
		}
	}
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("idle connections kept the server from stopping")
	}
}

// attachedSession holds a status subscription open until the server or client cancels it.
type attachedSession struct {
	ownerTier
	ready chan struct{}
}

// Stream signals that the listener may close with an attached client.
func (s attachedSession) Stream(ctx context.Context, _ Request, _ func(Response) error) {
	close(s.ready)
	<-ctx.Done()
}

// TestListenerFailureEndsSessions verifies that an unexpected listener error releases the engine.
func TestListenerFailureEndsSessions(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "a.sock")
	ln, err := ListenWith(ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	h := attachedSession{ready: make(chan struct{})}
	go func() {
		ended <- ServeWith(ctx, ln, h, Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: CurrentSID()})
	}()
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := writeRequest(conn, Request{Type: RequestSessionAttach}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("session did not attach")
	}
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("listener error lost: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("failed listener still waiting for the attached session")
	}
}

// served counts the requests that reached it.
type served struct{ n *atomic.Int32 }

// TestUnknownRequestNeverReachesHandler checks the protocol boundary even with a permissive handler.
func TestUnknownRequestNeverReachesHandler(t *testing.T) {
	var calls atomic.Int32
	c := NewClient(serve(t, served{&calls}))
	if _, err := c.Do(t.Context(), Request{Type: "unregistered"}); err == nil || calls.Load() != 0 {
		t.Fatal("unregistered request reached the handler")
	}
}

// TestListenPreservesNonSocket checks the contents of a pre-existing regular file.
func TestListenPreservesNonSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "e.sock")
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if ln, err := ListenWith(ListenOptions{Path: path}); err == nil {
		ln.Close()
		t.Error("replaced a non-socket")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
		t.Error("original file lost")
	}
}

func (s served) Handle(context.Context, Request) Response { s.n.Add(1); return Response{OK: true} }

func (served) Stream(context.Context, Request, func(Response) error) {}

func (served) Media(context.Context, Request, func() io.ReadWriter) Response { return Response{} }

// serve runs ServeWith on a fresh socket for the test's duration.
func serve(t *testing.T, h Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	ln, err := ListenWith(ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = ServeWith(ctx, ln, h, Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: CurrentSID()})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return path
}

// TestAndroidClipboardRequestLimit checks the Android image encoder's byte
// budget against the v2 request writer and a real bounded local socket.
func TestAndroidClipboardRequestLimit(t *testing.T) {
	const maxLocalPngBytes = 786387 // ClipImageReader.kt
	var accepted atomic.Int32
	client := NewClient(serve(t, served{&accepted}))
	client.Timeout = 10 * time.Second
	for _, size := range []int{maxLocalPngBytes, maxLocalPngBytes + 1} {
		data := base64.StdEncoding.EncodeToString(make([]byte, size))
		_, err := client.Do(t.Context(), Request{Type: RequestAndroidClipboard, ClipboardPNG: data})
		if (err == nil) != (size == maxLocalPngBytes) || accepted.Load() != 1 {
			t.Fatalf("%d byte clipboard request, dispatches %d, error %v", size, accepted.Load(), err)
		}
	}
}

// A client of a socket RequireServer names sends nothing to a program that
// is not the expected engine (regression: the run-mode switch sent the
// whole store to whatever listened on the helper's socket).
func TestRequireServer(t *testing.T) {
	var n atomic.Int32
	path := serve(t, served{&n})
	RequireServer(path, func(Peer) bool { return false })
	if _, err := NewClient(path).Do(context.Background(), Request{Type: RequestStatus}); !errors.Is(err, ErrUntrustedServer) {
		t.Fatalf("an untrusted engine: %v", err)
	}
	if n.Load() != 0 {
		t.Fatal("a request reached the untrusted engine")
	}
	// This process is the engine here: it passes a check for itself.
	RequireServer(path, func(p Peer) bool { return p.SID == CurrentSID() && (p.SID != "" || p.UID == uint32(os.Getuid())) })
	if _, err := NewClient(path).Do(context.Background(), Request{Type: RequestStatus}); err != nil || n.Load() != 1 {
		t.Fatalf("the expected engine: %v, %d requests", err, n.Load())
	}
}

// A connection that sends no request is closed after requestWait, so idle
// connections cannot pile up.
func TestSilentConnectionCloses(t *testing.T) {
	old := requestWait
	requestWait = 200 * time.Millisecond
	// Restored after the server's own cleanup has stopped it (cleanups run
	// last first), so no connection reads it as it changes.
	t.Cleanup(func() { requestWait = old })
	path := serve(t, ownerTier{})
	conn, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a silent connection stayed open: %v", err)
	}
}

// A packet longer than its stream's limit is refused before it is read.
func TestReadPacketLimit(t *testing.T) {
	var b bytes.Buffer
	if err := WritePacket(&b, make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	if _, err := ReadPacketLimit(bytes.NewReader(raw), nil, 9); err == nil {
		t.Fatal("a packet over the limit was read")
	}
	if p, err := ReadPacketLimit(bytes.NewReader(raw), nil, 10); err != nil || len(p) != 10 {
		t.Fatalf("a packet at the limit: %d, %v", len(p), err)
	}
}

// Encode's bytes are what the server writes, and they decode to the
// response.
func TestEncode(t *testing.T) {
	r, err := Encode(Response{OK: true, Status: &Status{DeviceID: "100000002"}})
	if err != nil {
		t.Fatal(err)
	}
	line, err := r.marshal()
	if err != nil || !bytes.Equal(line, r.Encoded()) {
		t.Fatalf("marshal %q, encoded %q", line, r.Encoded())
	}
	var back Response
	if err := json.Unmarshal(line, &back); err != nil || back.Version != ProtocolVersion || back.Status.DeviceID != "100000002" {
		t.Fatalf("%s: %v", line, err)
	}
}
