package androidhost

import (
	"context"
	"net"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// bridgeFDSlot limits native calls across replacements of the process-wide client.
var bridgeFDSlot = make(chan struct{}, 1)

// bridgeClosing keeps a concurrent wake from racing the previous native unbind.
var bridgeClosing atomic.Int32

// dialBridgeFD lets the caller leave immediately while a single owner drains late replies.
// Closing retired revokes both queued and running callers, even after a subsequent wake.
func dialBridgeFD(parent context.Context, retired <-chan struct{}, open func(int64) (net.Conn, error), unbind func()) (net.Conn, error) {
	if retired == nil || bridgeClosing.Load() != 0 {
		return nil, bridge.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		select {
		case <-retired:
			return bridge.ErrUnavailable
		default:
			return nil
		}
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-retired:
		return nil, bridge.ErrUnavailable
	case bridgeFDSlot <- struct{}{}:
	}
	type result struct {
		conn net.Conn
		err  error
	}
	reply := make(chan result)
	accepted := make(chan bool, 1)
	go func() {
		defer func() { <-bridgeFDSlot }()
		var r result
		r.err = check()
		if r.err == nil {
			ms := time.Until(deadline).Milliseconds()
			if ms < 1 {
				r.err = context.DeadlineExceeded
			} else {
				// Cancel the native wait as well, including hosts without a timeout argument.
				// Keep the slot until this callback returns so it cannot close the next open.
				stopped := make(chan struct{})
				stop := context.AfterFunc(ctx, func() {
					select {
					case <-retired: // The lifecycle owner already requested unbind.
					default:
						unbind()
					}
					close(stopped)
				})
				if r.err = check(); r.err == nil {
					r.conn, r.err = open(ms)
				}
				if !stop() {
					<-stopped
				}
			}
		}
		select {
		case reply <- r:
			if <-accepted {
				return
			}
		case <-ctx.Done():
		case <-retired:
		}
		if r.conn != nil {
			_ = r.conn.Close()
			// A delayed native dispatch may have bound after the original close.
			unbind()
		}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-retired:
		return nil, bridge.ErrUnavailable
	case r := <-reply:
		err := check()
		accepted <- err == nil
		if err != nil {
			return nil, err
		}
		return r.conn, r.err
	}
}
