package gui

import (
	"context"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestInstallPause stops a pending user dial and leaves helper ownership alone.
func TestInstallPause(t *testing.T) {
	a := demoApp(t)
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.reattach = cancel
	a.pauseUserEngineLocked()
	if ctx.Err() == nil || a.connected {
		t.Fatal("user attachment survived install pause")
	}
	wait := a.installWait
	select {
	case <-wait:
		t.Fatal("premature restart")
	default:
	}
	a.resumeUserEngineLocked()
	select {
	case <-wait:
	default:
		t.Fatal("failed install did not wake reconnect")
	}
	a.socket = "helper"
	a.connected = true
	a.reattach = func() { t.Fatal("helper detached during install") }
	a.pauseUserEngineLocked()
	if !a.connected {
		t.Fatal("helper became unavailable")
	}
	a.resumeUserEngineLocked()
}

// TestStaleMobileViewer excludes a retained tab after its controller disappeared.
func TestStaleMobileViewer(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	v := makeMobileConnectedViewer(t, a, "device", 64, 64)
	v.sid.Store(42)
	v.phase.ID = 42
	a.status.Sessions = []localapi.SessionInfo{{ID: 42, Role: "controller", State: "connected", DeviceID: v.device}}
	if _, live := a.mobileSessionTitles(true); !live {
		t.Fatal("live viewer dropped")
	}
	a.status.Sessions = nil
	if titles, live := a.mobileSessionTitles(true); live || len(titles) > 0 {
		t.Fatal("stale viewer still demands service")
	}
}

// TestMobileDialDemand follows a redial across its reply and the first session snapshot.
func TestMobileDialDemand(t *testing.T) {
	a := demoApp(t)
	a.initMobile()
	v := a.newViewer("device", localapi.About{}, desktopWant, false, 0)
	a.mobile.activeSession = v.tabKey()
	check := func(stage string, want bool) {
		t.Helper()
		titles, active := a.mobileSessionTitles(true)
		if active != want || (len(titles) != 0) != want {
			t.Fatalf("%s: active=%t, titles=%d, want live=%t", stage, active, len(titles), want)
		}
	}
	v.phase.State = "connected"
	check("missing session ID", false)
	v.phase.State = "connecting"
	check("no dial", false)
	v.sid.Store(7)
	v.dial = &viewerDial{engine: a.engineGen}
	check("redial with previous ID", true)
	a.connected = false
	check("disconnected before reply", false)
	a.connected = true
	a.resetEngineLocked()
	check("previous engine dial", false)
	old := v.dial
	v.dial = &viewerDial{engine: a.engineGen}
	v.finishMobileDial(old, 7)
	check("late reply during new attempt", true)
	v.finishMobileDial(v.dial, 0)
	check("reply without an ID", false)
	v.dial = &viewerDial{engine: a.engineGen}
	v.finishMobileDial(v.dial, 8)
	check("reply without matching snapshot", false)
	a.status.Sessions = []localapi.SessionInfo{{ID: 8, DeviceID: v.device, Role: "controller", State: "connecting"}}
	check("matching snapshot before viewer update", true)
	a.status.Sessions[0].State = "failed"
	check("failed snapshot", false)
	a.status.Sessions[0].State = "connected"
	a.resetEngineLocked()
	check("reused ID after engine change", false)
	a.syncViewers()
	check("late dial cannot bind to reused ID", false)
}

// TestMobileDisconnectDemand releases screen ownership even when no further status arrives.
func TestMobileDisconnectDemand(t *testing.T) {
	acquire, release := stubMobileKeepAwake(t)
	a := demoApp(t)
	a.initMobile()
	a.syncLater, a.visible = true, true
	v := makeMobileConnectedViewer(t, a, "device", 64, 64)
	a.mobileSyncSessions()
	if *acquire != 1 {
		t.Fatal("live viewer did not keep the screen awake")
	}
	a.updateStatus(func() {
		a.resetEngineLocked()
		a.connected = false
	})
	if *release != 1 {
		t.Fatal("disconnect did not release the screen immediately")
	}
	a.connected = true
	if titles, active := a.mobileSessionTitles(true); active || len(titles) != 0 {
		t.Fatal("old viewer accepted a reused session ID before a fresh binding")
	}
	if a.viewers[v.tabKey()] != v {
		t.Fatal("disconnect removed the retained tab")
	}
	a.status.Sessions[0].State = "reconnecting"
	a.syncViewers()
	if _, active := a.mobileSessionTitles(true); !active {
		t.Fatal("fresh controller snapshot did not restore viewer demand")
	}
}

// TestCloseMobileDial cancels the pending transport before the tab can be reused.
func TestCloseMobileDial(t *testing.T) {
	a := demoApp(t)
	a.syncLater = true
	a.initMobile()
	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	a.mobile.terms["term"] = &mobileTermSession{state: "connecting", dialCancel: cancel}
	a.mobileCloseSSH("term")
	if ctx.Err() == nil {
		t.Fatal("SSH dial outlived its tab")
	}
}

// TestSurfaceUpdates verifies coalescing while the status reader is occupied.
func TestSurfaceUpdates(t *testing.T) {
	a := demoApp(t)
	a.visible = false
	a.statusUpdates = make(chan bool, 1)
	a.trayPanelOpen = true
	a.homeVisibilityChanged()
	a.locked = true
	a.homeVisibilityChanged()
	select {
	case shown := <-a.statusUpdates:
		if shown {
			t.Fatal("lock left foreground demand")
		}
	default:
		t.Fatal("missing visibility update")
	}
	a.locked = false
	a.homeVisibilityChanged()
	select {
	case shown := <-a.statusUpdates:
		if !shown {
			t.Fatal("tray not restored")
		}
	default:
		t.Fatal("missing resume update")
	}
}

// TestMobileSessionRenewal reasserts unchanged demand after a lost start and drops ended tabs.
func TestMobileSessionRenewal(t *testing.T) {
	acq, rel := stubMobileKeepAwake(t)
	a := demoApp(t)
	a.initMobile()
	h := &fakeAndroidHost{}
	a.mobile.host = h
	a.visible, a.prefs.KeepBackgroundSessions = true, true
	ts := &mobileTermSession{name: "Terminal", state: "connected"}
	a.mobile.terms["term"] = ts
	a.mobile.activeSession = "term"
	a.mobileSyncSessions()
	a.mobileSyncSessions()
	a.syncMobileDemand(true)
	if calls := h.calls(); len(calls) != 2 || calls[0] == "" || calls[1] != calls[0] || *acq != 1 {
		t.Fatal("unchanged demand was not renewed once")
	}
	ts.state = "ended"
	a.mobileSyncSessions()
	a.syncMobileDemand(true)
	if calls := h.calls(); len(calls) != 3 || calls[2] != "" || *rel != 1 {
		t.Fatal("ended terminal kept resources alive")
	}
}

// TestHiddenRetry backs off failed background attempts and restores interactive latency.
func TestHiddenRetry(t *testing.T) {
	delay := 2 * time.Second
	for range 10 {
		delay = nextAttachDelay(delay, false)
	}
	if delay <= 2*time.Second || delay > 30*time.Second || nextAttachDelay(delay, true) != 2*time.Second {
		t.Fatal("unbounded or sticky retry delay")
	}
}
