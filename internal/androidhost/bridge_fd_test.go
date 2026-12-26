package androidhost

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestBridgeFDRevocation keeps native dispatch blocked until both real callers leave.
func TestBridgeFDRevocation(t *testing.T) {
	for _, suspend := range []bool{false, true} {
		name := "cancel"
		if suspend {
			name = "suspend"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			retired := make(chan struct{})
			started := make(chan struct{}, 2)
			finish := make(chan struct{})
			release := sync.OnceFunc(func() { close(finish) })
			defer release()
			a, b := net.Pipe()
			defer b.Close()
			open := func(int64) (net.Conn, error) {
				started <- struct{}{}
				<-finish
				return a, nil
			}
			results := make(chan error, 2)
			dial := func() {
				_, err := dialBridgeFD(ctx, retired, open, func() {})
				results <- err
			}
			go dial()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("native open did not start")
			}
			go dial()
			want := context.Canceled
			if suspend {
				close(retired)
				want = bridge.ErrUnavailable
			} else {
				cancel()
			}
			for range 2 {
				select {
				case err := <-results:
					if !errors.Is(err, want) {
						t.Fatalf("unexpected outcome %v", err)
					}
				case <-time.After(time.Second):
					t.Fatal("waiter still blocked on native reply")
				}
			}
			release()
			_ = b.SetReadDeadline(time.Now().Add(time.Second))
			if _, err := b.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
				t.Fatalf("late connection retained: %v", err)
			}
			if len(started) != 0 {
				t.Fatal("queued request reached native open")
			}
		})
	}
}

// TestBridgeFDDeadline requires the cancellation hook to release a blocked native wait.
func TestBridgeFDDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	interrupted := make(chan struct{})
	returned := make(chan struct{})
	interrupt := sync.OnceFunc(func() { close(interrupted) })
	defer interrupt()
	_, err := dialBridgeFD(ctx, make(chan struct{}), func(int64) (net.Conn, error) {
		defer close(returned)
		<-interrupted
		return nil, bridge.ErrUnavailable
	}, interrupt)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline not propagated: %v", err)
	}
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("native wait survived deadline")
	}
}

// TestBridgeFDBudget checks rejection before dispatch and ownership after delivery.
func TestBridgeFDBudget(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	budget := make(chan int64, 2)
	open := func(ms int64) (net.Conn, error) { budget <- ms; return a, nil }
	ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
	defer cancel()
	if _, err := dialBridgeFD(ctx, nil, open, func() {}); !errors.Is(err, bridge.ErrUnavailable) {
		t.Fatal(err)
	}
	awake := make(chan struct{})
	conn, err := dialBridgeFD(ctx, awake, open, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	close(awake)
	if ms := <-budget; ms < 1 || ms > 750 || len(budget) != 0 {
		t.Fatal("invalid native budget")
	}
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}
