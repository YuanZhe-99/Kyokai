package engine

import (
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestHiddenAdmission distinguishes a hidden GUI from a detached helper.
func TestHiddenAdmission(t *testing.T) {
	box := make(chan localapi.Response)
	h := &handler{runMode: "helper", sessions: map[chan localapi.Response]bool{box: true}, hiddenSessions: 1}
	for _, background := range []bool{false, true} {
		h.background = background
		if h.serveModeLocked() != "all" {
			t.Fatal("hiding changed host admission")
		}
	}
	delete(h.sessions, box)
	h.hiddenSessions = 0
	if h.serveModeLocked() != "unattended" {
		t.Fatal("lost unattended access")
	}
	h.background = false
	if h.serveModeLocked() != "none" {
		t.Fatal("detached helper still serving")
	}
}

// TestStatusDemand keeps admission responsive and allows any visible subscriber to restore fast polls.
func TestStatusDemand(t *testing.T) {
	h := &handler{sessions: make(map[chan localapi.Response]bool)}
	if h.pollInterval() != 0 {
		t.Fatal("polling without clients")
	}
	h.sessions[make(chan localapi.Response)] = true
	h.hiddenSessions = 1
	if d := h.pollInterval(); d <= statusPoll || d > 3*time.Second {
		t.Fatal("hidden poll outside admission budget")
	}
	h.sessions[make(chan localapi.Response)] = true
	if h.pollInterval() != statusPoll {
		t.Fatal("visible subscriber throttled")
	}
	h.hiddenSessions++
	h.liveControllers = true
	if h.pollInterval() != statusPoll {
		t.Fatal("live controller throttled")
	}
	h.liveControllers = false
	h.liveHosts = true
	if h.pollInterval() != statusPoll {
		t.Fatal("host session throttled")
	}
	h.liveHosts = false
	h.pendingRequests = true
	if h.pollInterval() != statusPoll {
		t.Fatal("host confirmation throttled")
	}
}
