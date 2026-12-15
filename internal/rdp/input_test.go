package rdp

import (
	"log/slog"
	"strings"
	"testing"
)

func TestSendTextBatchesScancodesAndInteractiveJumpsAhead(t *testing.T) {
	done := make(chan struct{})
	defer close(done)
	var sent [][]inputEvent
	q := newInputQueue(func(events []inputEvent, _ bool) error {
		sent = append(sent, append([]inputEvent(nil), events...))
		return nil
	}, done, slog.Default(), false)

	c := &Client{input: q, session: &session{}, graphics: &graphics{}}
	c.graphics.width.Store(1920)
	c.graphics.height.Store(1080)
	c.session.active.Store(true)

	// Without Unicode capability, 100 ASCII chars batch into unpaced scancode
	// packets instead of 100 paced single-character groups.
	text := strings.Repeat("ab\t\n", 25)
	if err := c.SendText(text); err != nil {
		t.Fatalf("SendText scancode: %v", err)
	}
	if len(q.pending) != 0 {
		t.Fatalf("expected unpaced scancode batches to flush immediately, pending=%d", len(q.pending))
	}
	if len(sent) < 1 || len(sent) > 4 {
		t.Fatalf("expected 1..4 batched packets for 100 chars, got %d", len(sent))
	}

	// With Unicode capability, queued typed groups must yield to interactive
	// pointer clicks and keys enqueued afterward.
	sent = nil
	q.unicode = true
	if err := c.SendText("hello"); err != nil {
		t.Fatalf("SendText unicode: %v", err)
	}
	if len(q.pending) != 4 {
		t.Fatalf("expected 4 remaining paced unicode groups in pending, got %d", len(q.pending))
	}
	if err := c.SendPointer(10, 20, ButtonLeft); err != nil {
		t.Fatalf("SendPointer: %v", err)
	}
	if q.pending[0].typed || q.pending[0].events[0].kind != inputMouse {
		t.Fatalf("expected interactive pointer click ahead of queued typed text, got %+v", q.pending[0])
	}
}
