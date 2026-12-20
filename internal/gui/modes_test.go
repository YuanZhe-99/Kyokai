package gui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo"

	"github.com/YuanZhe-99/Kyokai/internal/helper"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// A GUI that switched to the helper attaches to it again when it starts,
// development profiles included; without the helper it keeps its own engine.
func TestStartSocketFollowsTheRunModeChoice(t *testing.T) {
	const own = "own.sock"
	for _, c := range []struct {
		helperMode, installed bool
		want                  string
	}{
		{false, false, own},
		{false, true, own},
		{true, false, own},
		{true, true, helper.SocketPath},
	} {
		if got := startSocket(c.helperMode, c.installed, own); got != c.want {
			t.Errorf("startSocket(%v, %v) = %q, want %q", c.helperMode, c.installed, got, c.want)
		}
	}
}

// Quitting the app (its menu, the Dock, a logout) is not vetoed by the
// window's close-to-tray: macOS would otherwise see the quit cancelled.
func TestQuitIsNotHiddenIntoTheTray(t *testing.T) {
	a := &App{tray: &Tray{}}
	a.main = &viewerWindow{app: a, main: true}
	a.MarkQuitting()
	e := &mygo.CloseEvent{}
	a.HandleClose(e)
	if e.DefaultPrevented() {
		t.Fatal("closing during a quit was prevented")
	}
}

// A user engine whose store moved to the helper makes the GUI start on the
// helper even when gui.json lost the choice (regression: a fresh identity
// started beside the helper's and a later switch moved it over the real one).
func TestMovedToHelper(t *testing.T) {
	dir := t.TempDir()
	if movedToHelper(dir) {
		t.Fatal("no marker, no move")
	}
	for _, c := range []struct {
		marker string
		want   bool
	}{
		{`{"to":"helper","device_id":"123456789"}`, true},
		{`{"to":"user"}`, false},
		{`not json`, false},
	} {
		if err := os.WriteFile(filepath.Join(dir, "moved.json"), []byte(c.marker), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := movedToHelper(dir); got != c.want {
			t.Errorf("%s: got %v", c.marker, got)
		}
	}
}

// The first start of a version removes the store of the run mode not in
// use: the user set while attached to the helper, the helper while
// attached to this profile's own engine.
func TestCleanupAction(t *testing.T) {
	helperSt := &localapi.Status{RunMode: "helper", DeviceID: "123456789", Persistence: "os-store"}
	userSt := &localapi.Status{RunMode: "user", DeviceID: "123456789", Persistence: "os-store"}
	parked := &localapi.Status{RunMode: "user", Moved: "helper"}
	for _, c := range []struct {
		name             string
		st               *localapi.Status
		installed, users bool
		want             cleanup
	}{
		{"no status", nil, true, true, cleanupNone},
		{"helper with a user set left", helperSt, true, true, cleanupUserSet},
		{"helper, nothing left", helperSt, true, false, cleanupNone},
		{"user engine, helper installed", userSt, true, true, cleanupHelper},
		{"user engine, no helper", userSt, false, true, cleanupNone},
		{"parked engine", parked, true, false, cleanupNone},
	} {
		if got := cleanupAction(c.st, c.installed, c.users); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// TestCleanupNeedsDurableIdentity protects the only saved copy during a temporary outage.
func TestCleanupNeedsDurableIdentity(t *testing.T) {
	for _, mode := range []string{"helper", "user"} {
		for _, st := range []localapi.Status{
			{DeviceID: "123456789", Persistence: "memory-only"},
			{DeviceID: "123456789"},
			{Persistence: "os-store"},
		} {
			st.RunMode = mode
			if got := cleanupAction(&st, true, true); got != cleanupNone {
				t.Errorf("%s / %q with ID present=%v would delete store %d", mode, st.Persistence, st.DeviceID != "", got)
			}
		}
	}
}

// TestModeSaveRetry simulates a full disk just after a confirmed identity move.
func TestModeSaveRetry(t *testing.T) {
	a := demoApp(t)
	a.syncLater = true
	old := prefsSaver
	defer func() { prefsSaver = old }()
	disk := errors.New("storage full")
	prefsSaver = func(string, Prefs) error { return disk }
	if err := a.useSocket("next.sock", true); !errors.Is(err, disk) {
		t.Fatalf("switch error: %v", err)
	}
	if a.sock() != "next.sock" {
		t.Error("GUI left the moved identity")
	}
	if err := a.writePrefs(); !errors.Is(err, disk) {
		t.Errorf("lost pending preference write: %v", err)
	}
	prefsSaver = old
	if err := a.writePrefs(); err != nil || !loadPrefs(a.stateDir).Helper {
		t.Fatalf("mode was not saved on retry: %v", err)
	}
}

// TestModeFinish checks the result the tour and settings will present after a move.
func TestModeFinish(t *testing.T) {
	for _, toHelper := range []bool{true, false} {
		a := demoApp(t)
		a.syncLater = true
		disk, final := errors.New("save failed"), errors.New("service failed")
		saver := prefsSaver
		defer func() { prefsSaver = saver }()
		prefsSaver = func(string, Prefs) error { return disk }
		called := false
		err := a.finishMove("new.sock", toHelper, func() error {
			called = true
			if a.sock() != "new.sock" {
				t.Error("did not follow the moved identity")
			}
			return final
		})
		prefsSaver = saver
		if !called || !errors.Is(err, disk) || !errors.Is(err, final) {
			t.Errorf("to helper=%t, save or service error lost: %v", toHelper, err)
		}
		if err := a.finishMove("new.sock", toHelper, func() error { return nil }); err != nil || loadPrefs(a.stateDir).Helper != toHelper {
			t.Errorf("retry: %v", err)
		}
	}
}

// TestModeUpdateExclusion holds an existing transition while an outdated status arrives.
func TestModeUpdateExclusion(t *testing.T) {
	for _, cleaning := range []bool{false, true} {
		a := demoApp(t)
		a.cancel() // never reach an installed service
		a.mu.Lock()
		a.cleaning, a.busy["mode"] = cleaning, !cleaning
		a.helperChanged(&localapi.Status{RunMode: "helper", Version: "0.1.0"})
		if a.helperUpdated {
			t.Errorf("automatic update started during cleanup=%v", cleaning)
		}
		a.mu.Unlock()
	}
}

// TestServiceViewerWriteOrder pauses an older save until after the display choice.
func TestServiceViewerWriteOrder(t *testing.T) {
	a := demoApp(t)
	a.syncLater = true
	saver := prefsSaver
	defer func() { prefsSaver = saver }()
	synctest.Test(t, func(t *testing.T) {
		blocked := make(chan struct{})
		prefsSaver = func(dir string, p Prefs) error {
			if len(p.ServiceViewers) == 0 {
				<-blocked
			}
			return saver(dir, p)
		}
		p := a.prefs
		p.Theme = "light"
		_ = a.setPrefs(p)
		synctest.Wait()
		a.setServiceViewerPrefs("100000001", "rdp", ServiceViewerPrefs{Scale: 150})
		close(blocked)
		synctest.Wait()
		if err := a.writePrefs(); err != nil {
			t.Fatal(err)
		}
		if p := loadPrefs(a.stateDir); p.Theme != "light" || p.ServiceViewers["100000001:rdp"].Scale != 150 {
			t.Error("older preferences overwrote the display choice")
		}
	})
}

// TestModeCredentialScope checks a new engine whose password counter starts at the same value.
func TestModeCredentialScope(t *testing.T) {
	for _, kind := range []string{"restart", "identity", "disconnect", "unchanged"} {
		a := demoApp(t)
		a.password, a.passwordFor, a.showPassword = "temporary", a.status.PasswordSerial, true
		a.keys.shown = &shownKey{}
		a.access.permanent = "unsent"
		a.grants[1] = []string{localapi.PermViewScreen}
		s := *a.status
		switch kind {
		case "restart":
			s.Started = s.Started.Add(time.Second)
		case "identity":
			s.DeviceID = "100000002"
		case "disconnect":
			a.connected = false
		}
		a.statusPushed(&s)
		want := kind == "unchanged"
		if (a.password != "") != want || a.showPassword != want || (a.keys.shown != nil) != want || (a.access.permanent != "") != want || (len(a.grants) > 0) != want {
			t.Errorf("%s left the wrong credentials visible", kind)
		}
	}
}

// TestCancelledModeStart prevents a pending probe from launching an old engine after handoff.
func TestCancelledModeStart(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(EngineEnv, filepath.Join(dir, "absent"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var e engineChild
	if err := e.ensure(ctx, filepath.Join(dir, "e.sock")); !errors.Is(err, context.Canceled) {
		t.Errorf("tried to start the old engine: %v", err)
	}
}

// delayedReveal holds a real response until after a later status or a handoff.
type delayedReveal struct {
	revealEngine
	ready, release chan struct{}
}

// Handle tells the test when the old engine has received the reveal request.
func (e delayedReveal) Handle(ctx context.Context, req localapi.Request) localapi.Response {
	close(e.ready)
	select {
	case <-e.release:
	case <-ctx.Done():
	}
	return e.revealEngine.Handle(ctx, req)
}

// TestModeDelayedReveal rejects stale credentials even when the user returns to the same socket.
func TestModeDelayedReveal(t *testing.T) {
	for _, change := range []string{"handoff", "regenerated", "unchanged"} {
		t.Run(change, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "ky")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			a := demoApp(t)
			a.syncLater = true
			a.socket = filepath.Join(dir, "e.sock")
			ln, err := localapi.ListenWith(localapi.ListenOptions{Path: a.socket})
			if err != nil {
				t.Fatal(err)
			}
			e := delayedReveal{ready: make(chan struct{}), release: make(chan struct{})}
			_ = a.ctx.Done() // allocate the server's shared channel outside the test clock
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = localapi.ServeWith(a.ctx, ln, e, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})
			}()
			defer func() { a.cancel(); <-done }()
			deadline := time.After(5 * time.Second)
			synctest.Test(t, func(t *testing.T) {
				copied := false
				a.revealPassword(func(string) { copied = true })
				select {
				case <-e.ready:
				case <-deadline:
					close(e.release)
					t.Fatal("engine did not receive request")
				}
				s := *a.status
				switch change {
				case "handoff":
					old := a.sock()
					if err := a.useSocket("other.sock", true); err != nil {
						t.Error(err)
					}
					if err := a.useSocket(old, false); err != nil {
						t.Error(err)
					}
				case "regenerated":
					s.PasswordSerial++
				}
				a.statusPushed(&s)
				close(e.release)
				synctest.Wait()
				if copied != (change == "unchanged") || (a.password != "") != copied {
					t.Error("password result crossed a change or was lost")
				}
			})
		})
	}
}

// TestModeHandoff rejects late pushes from the previous engine and old editor snapshots.
func TestModeHandoff(t *testing.T) {
	a := demoApp(t)
	a.syncLater = true
	before := a.prefs
	a.password, a.showPassword = "temporary", true
	a.keys.loaded = true
	ctx, stop := context.WithCancel(a.ctx)
	defer stop()
	a.reattach = stop
	push := a.attachedStatus(ctx)
	if err := a.useSocket("next.sock", true); err != nil {
		t.Fatal(err)
	}
	if a.connected || a.status != nil || a.password != "" || a.showPassword || a.keys.loaded {
		t.Error("old identity or cached credentials remain on screen")
	}
	if err := push(&localapi.Status{Moved: "helper"}); err == nil || a.connected || a.status != nil {
		t.Errorf("late status accepted after handoff: %v", err)
	}
	before.Theme = "dark"
	if err := a.setPrefsNow(before); err != nil {
		t.Fatal(err)
	}
	if got := loadPrefs(a.stateDir); !got.Helper || got.Theme != "dark" {
		t.Errorf("editing the theme undid the handoff: helper=%t theme=%q", got.Helper, got.Theme)
	}
}

// droppingEngine closes the first real stream and holds the next one for inspection.
type droppingEngine struct {
	okEngine
	started chan struct{}
	release chan struct{}
}

// Stream sends one parked status before disconnecting the first client.
func (e droppingEngine) Stream(ctx context.Context, _ localapi.Request, send func(localapi.Response) error) {
	select {
	case e.started <- struct{}{}:
	case <-ctx.Done():
		return
	}
	select {
	case <-e.release:
	case <-ctx.Done():
		return
	}
	_ = send(localapi.Response{Version: localapi.ProtocolVersion, OK: true, Status: &localapi.Status{Moved: "user"}})
}

// TestModeStreamDrop checks the UI while reconnecting to a stopped engine.
func TestModeStreamDrop(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "e.sock")
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	a := demoApp(t)
	a.socket = path
	started := make(chan struct{})
	release := make(chan struct{}, 1)
	release <- struct{}{}
	ctx, stop := context.WithTimeout(a.ctx, 8*time.Second)
	defer stop()
	server := make(chan struct{})
	go func() {
		defer close(server)
		_ = localapi.ServeWith(ctx, ln, droppingEngine{started: started, release: release}, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})
	}()
	done := make(chan struct{})
	go func() { defer close(done); a.connectLoop() }()
	defer func() { a.cancel(); <-done; <-server }()
	for range 2 {
		select {
		case <-ctx.Done():
			t.Fatal("no reconnect")
		case <-started:
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.connected || a.engineErr == "" {
		t.Error("lost engine stayed connected until the next push")
	}
}
