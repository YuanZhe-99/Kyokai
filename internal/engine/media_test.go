package engine

import (
	"context"
	"io"
	"testing"
	"time"
)

// cancelledStream reports any attempt to read a client after its session ended.
type cancelledStream struct {
	io.Writer
	read chan struct{}
}

// Read signals the first read and ends the stream.
func (s cancelledStream) Read([]byte) (int, error) {
	close(s.read)
	return 0, io.EOF
}

// TestCancelledPumpLeavesClientAlone checks cancellation before the first packet.
func TestCancelledPumpLeavesClientAlone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stream := cancelledStream{Writer: io.Discard, read: make(chan struct{})}
	new(handler).pump(ctx, 1, stream, tunnelMax, tunnelMax)
	select {
	case <-stream.read:
		t.Fatal("started a reader for a cancelled stream")
	case <-time.After(100 * time.Millisecond):
	}
}
