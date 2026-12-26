package localapi

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// blockedVisibilitySession defers visibility consumption until both messages have been read.
type blockedVisibilitySession struct {
	ownerTier
	resume chan struct{}
	got    chan bool
}

// Stream forwards each queued transition to the test reader.
func (s blockedVisibilitySession) Stream(ctx context.Context, req Request, _ func(Response) error) {
	<-s.resume
	for {
		select {
		case <-ctx.Done():
			return
		case v := <-req.VisibilityChanges:
			s.got <- v
		}
	}
}

// TestVisibilityBurst preserves a suspend followed by a resume while the handler is busy.
func TestVisibilityBurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()
		s := blockedVisibilitySession{resume: make(chan struct{}), got: make(chan bool, 4)}
		visible := true
		go stream(t.Context(), server, bufio.NewReader(server), s, Request{StatusVisible: &visible})
		if _, err := io.WriteString(client, "true\nfalse\nfalse\ntrue\n"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		close(s.resume)
		synctest.Wait()
		if len(s.got) != 2 || <-s.got || !<-s.got {
			t.Fatal("attachment dropped suspension before restore")
		}
	})
}

// visibilitySession echoes visibility changes on one continuously attached session.
type visibilitySession struct{ ownerTier }

// TestVisibilitySetupTimeout bounds an attachment that never receives its first status.
func TestVisibilitySetupTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := NewClient(serve(t, attachedSession{ready: make(chan struct{})}))
	client.Timeout = 250 * time.Millisecond
	visible := false
	err := client.AttachVisible(ctx, &visible, nil, func(*Status) error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("setup did not time out independently: %v", err)
	}
}

// legacySession sends status without negotiating visibility updates.
type legacySession struct{ ownerTier }

// Stream sends a legacy status frame and waits for disconnection.
func (legacySession) Stream(ctx context.Context, _ Request, send func(Response) error) {
	_ = send(Response{OK: true, Status: &Status{}})
	<-ctx.Done()
}

// TestLegacyStatusStream keeps updates local until the server advertises support.
func TestLegacyStatusStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	client := NewClient(serve(t, legacySession{}))
	visible := false
	updates := make(chan bool, 1)
	updates <- true
	err := client.AttachVisible(ctx, &visible, updates, func(*Status) error { cancel(); return context.Canceled })
	if !errors.Is(err, context.Canceled) || len(updates) != 1 {
		t.Fatal("legacy peer consumed visibility changes")
	}
}

// Stream reports the initial state and each subsequent transition.
func (visibilitySession) Stream(ctx context.Context, req Request, send func(Response) error) {
	visible := *req.StatusVisible
	for {
		if send(Response{OK: true, Status: &Status{SupportsVisibility: true, Background: !visible}}) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case visible = <-req.VisibilityChanges:
		}
	}
}

// TestVisibilityStream verifies that hiding and restoring do not detach the client.
func TestVisibilityStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	client := NewClient(serve(t, visibilitySession{}))
	visible := true
	updates := make(chan bool, 1)
	done := errors.New("restored")
	frames := 0
	err := client.AttachVisible(ctx, &visible, updates, func(st *Status) error {
		frames++
		if st.Background != (frames == 2) {
			t.Fatal("wrong visibility")
		}
		if frames == 3 {
			return done
		}
		updates <- st.Background
		return nil
	})
	if err != done {
		t.Fatalf("attachment ended before restore: %v", err)
	}
}
