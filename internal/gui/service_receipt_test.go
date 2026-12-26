package gui

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
)

// receiptHost accepts only the second attempt at each transition.
type receiptHost struct {
	androidhost.Host
	requests []string
	last     int64
	t        *testing.T
}

// SetSessions records the command and checks that retries carry a fresh generation.
func (h *receiptHost) SetSessions(text string, generation int64) bool {
	if generation <= h.last {
		h.t.Error("reused request generation")
	}
	h.last = generation
	h.requests = append(h.requests, text)
	return len(h.requests)%2 == 0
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
			previous := h.last
			ts.state = state
			for range 100 {
				a.mobileSyncSessions()
			}
			if len(h.requests) != 2*i+1 {
				t.Fatal("duplicate request bypassed retry timer")
			}
			if previous != 0 {
				a.sessionReceipt(a.mobile, previous, true)
				a.refreshSessionDemand(true, previous)
				if len(h.requests) != 2*i+1 {
					t.Fatal("queued renewal revived a stopped session")
				}
			}
			time.Sleep(500 * time.Millisecond)
			synctest.Wait()
			if len(h.requests) != 2*i+2 || h.requests[2*i] != h.requests[2*i+1] || (h.requests[2*i] == "") != (i == 1) {
				t.Fatal("unconfirmed request was not retried")
			}
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(h.requests) != 4 {
			t.Fatal("confirmed stop left a renewal")
		}
	})
}
