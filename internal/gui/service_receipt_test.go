package gui

import (
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
)

// receiptHost accepts only the second attempt at each transition.
type receiptHost struct {
	androidhost.Host
	mu       sync.Mutex
	requests []string
	last     int64
	t        *testing.T
}

// SetSessions records the command and checks that retries carry a fresh generation.
func (h *receiptHost) SetSessions(text, _ string, generation int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if generation <= h.last {
		h.t.Error("reused request generation")
	}
	h.last = generation
	h.requests = append(h.requests, text)
	return len(h.requests)%2 == 0
}

// snapshot copies the receipt history while the retry timer may be running.
func (h *receiptHost) snapshot() (int64, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last, slices.Clone(h.requests)
}

// TestServiceReceiptRetry exercises rejected starts and stops without further engine events.
func TestServiceReceiptRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := demoApp(t)
		a.initMobile()
		a.syncLater = true
		h := &receiptHost{t: t}
		a.mobile.host = h
		a.prefs.KeepBackgroundSessions = true
		ts := &mobileTermSession{name: "Terminal", state: "connected"}
		a.mobile.terms["term"] = ts
		for i, state := range []string{"connected", "ended"} {
			previous, _ := h.snapshot()
			ts.mu.Lock()
			ts.state = state
			ts.mu.Unlock()
			for range 100 {
				a.mobileSyncSessions()
			}
			if _, requests := h.snapshot(); len(requests) != 2*i+1 {
				t.Fatal("duplicate request bypassed retry timer")
			}
			if previous != 0 {
				a.sessionReceipt(a.mobile, previous, true)
				a.refreshSessionDemand(true, previous)
				if _, requests := h.snapshot(); len(requests) != 2*i+1 {
					t.Fatal("queued renewal revived a stopped session")
				}
			}
			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
			_, requests := h.snapshot()
			if len(requests) != 2*i+2 || requests[2*i] != requests[2*i+1] || (requests[2*i] == "") != (i == 1) {
				t.Fatal("unconfirmed request was not retried")
			}
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if _, requests := h.snapshot(); len(requests) != 4 {
			t.Fatal("confirmed stop left a renewal")
		}
	})
}
