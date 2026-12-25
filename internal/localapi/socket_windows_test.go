package localapi

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"
)

// missedEOFConn models the Windows afunix.sys kernel bug (golang/go#83125):
// the first Read misses the peer's close and blocks until the read deadline
// expires, after which the next Read returns io.EOF immediately.
type missedEOFConn struct {
	mu       sync.Mutex
	deadline time.Time
	reads    int
	closed   chan struct{}
}

func newMissedEOFConn() *missedEOFConn {
	return &missedEOFConn{closed: make(chan struct{})}
}

func (c *missedEOFConn) Read([]byte) (int, error) {
	c.mu.Lock()
	c.reads++
	n := c.reads
	dead := c.deadline
	c.mu.Unlock()
	if n > 1 {
		return 0, io.EOF
	}
	if dead.IsZero() {
		<-c.closed
		return 0, net.ErrClosed
	}
	wait := time.Until(dead)
	if wait <= 0 {
		return 0, os.ErrDeadlineExceeded
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return 0, os.ErrDeadlineExceeded
	case <-c.closed:
		return 0, net.ErrClosed
	}
}

func (c *missedEOFConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *missedEOFConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}
	return nil
}
func (c *missedEOFConn) LocalAddr() net.Addr              { return dummyAddr("local") }
func (c *missedEOFConn) RemoteAddr() net.Addr             { return dummyAddr("remote") }
func (c *missedEOFConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }
func (c *missedEOFConn) SetWriteDeadline(time.Time) error { return nil }
func (c *missedEOFConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return nil
}

type dummyAddr string

func (a dummyAddr) Network() string { return "unix" }
func (a dummyAddr) String() string  { return string(a) }

// TestWinUnixReaderRecoversMissedPeerClose verifies that readConn on Windows
// interrupts a stalled AF_UNIX Read via a bounded probe deadline and observes
// io.EOF on the retry instead of waiting for the full RPC timeout.
func TestWinUnixReaderRecoversMissedPeerClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := newMissedEOFConn()
	r := readConn(ctx, conn, 25*time.Millisecond)
	start := time.Now()
	n, err := r.Read(make([]byte, 16))
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read = (%d, %v), want (0, io.EOF)", n, err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Read took %v, expected bounded probe recovery", elapsed)
	}
	conn.mu.Lock()
	reads := conn.reads
	conn.mu.Unlock()
	if reads != 2 {
		t.Fatalf("reads = %d, want 2 (initial stalled read + immediate EOF retry)", reads)
	}
}

// TestWinUnixReaderHonorsContextTimeout verifies that readConn clamps its probe
// deadline to ctx's deadline and returns context.DeadlineExceeded when no data
// or EOF arrives in time.
func TestWinUnixReaderHonorsContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	conn := &alwaysTimeoutConn{}
	r := readConn(ctx, conn, 200*time.Millisecond)
	_, err := r.Read(make([]byte, 16))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Read err = %v, want context.DeadlineExceeded", err)
	}
}

type alwaysTimeoutConn struct {
	missedEOFConn
}

func (c *alwaysTimeoutConn) Read([]byte) (int, error) {
	c.mu.Lock()
	dead := c.deadline
	c.mu.Unlock()
	if wait := time.Until(dead); wait > 0 {
		time.Sleep(wait)
	}
	return 0, os.ErrDeadlineExceeded
}
