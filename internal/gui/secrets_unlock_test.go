package gui

import (
	"context"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestWaitEngineReadyStopsOnExit verifies waitEngineReady returns promptly
// when the child process's done channel closes instead of waiting for timeout.
func TestWaitEngineReadyStopsOnExit(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "engine.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket unavailable: %v", err)
	}
	defer ln.Close()

	done := make(chan struct{})
	time.AfterFunc(80*time.Millisecond, func() { close(done) })

	start := time.Now()
	err = waitEngineReady(context.Background(), localapi.NewClient(sock), done, 5*time.Second)
	if err == nil {
		t.Fatal("expected error when child exits")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("waitEngineReady waited %v after child exit", elapsed)
	}
}

// TestEnsureWaitsOnRunningChild verifies engineChild.ensure does not record a
// new start or respawn a child that is already alive while its socket is not
// yet serving (for example, waiting on a Secret Service unlock prompt).
func TestEnsureWaitsOnRunningChild(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "engine.sock")

	done := make(chan struct{})
	time.AfterFunc(250*time.Millisecond, func() { close(done) })
	e := &engineChild{
		cmd:    &exec.Cmd{},
		done:   done,
		starts: []time.Time{time.Now()},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := e.ensure(ctx, sock); err == nil {
		t.Fatal("expected error when running child exits before serving")
	}
	if len(e.starts) != 1 {
		t.Fatalf("ensure spawned a duplicate start: starts=%d, want 1", len(e.starts))
	}
}

// TestStatusPushedClearsCachesOnIdentityChange verifies that an in-place core
// rebuild (same Started timestamp, changed DeviceID or Persistence) clears
// cached networks and keys so the GUI reloads them.
func TestStatusPushedClearsCachesOnIdentityChange(t *testing.T) {
	a := demoApp(t)
	started := time.Now().Add(-time.Minute).Truncate(time.Second)
	a.connected = true
	a.status = &localapi.Status{DeviceID: "111111111", Persistence: "denied", Started: started}
	a.net.loaded = true
	a.keys.loaded = true
	a.keys.mine = []localapi.LoginKey{{ID: "old"}}
	a.keys.authorized = []localapi.AuthorizedKey{{ID: "old"}}

	a.statusPushed(&localapi.Status{DeviceID: "347187130", Persistence: "os-store", Started: started})

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.net.loaded {
		t.Error("expected a.net.loaded to be cleared")
	}
	if a.keys.loaded || len(a.keys.mine) != 0 || len(a.keys.authorized) != 0 {
		t.Errorf("expected keys cache to be cleared, got loaded=%v mine=%d auth=%d", a.keys.loaded, len(a.keys.mine), len(a.keys.authorized))
	}
}

// TestCleanupSkipsDeniedAndUnreadable ensures a locked or unreadable user
// store is never treated as an empty leftover store.
func TestCleanupSkipsDeniedAndUnreadable(t *testing.T) {
	for _, p := range []string{"denied", "unreadable"} {
		st := &localapi.Status{RunMode: "user", Persistence: p, DeviceID: "123"}
		if got := cleanupAction(st, true, true); got != cleanupNone {
			t.Errorf("cleanupAction(persistence=%q) = %v, want cleanupNone", p, got)
		}
	}
}

// TestSecretsDeniedRendersUnlockButton verifies Home displays an Unlock button
// when Persistence is "denied" and removes it once unlocked to "os-store".
func TestSecretsDeniedRendersUnlockButton(t *testing.T) {
	a := demoApp(t)
	a.status.Permissions = nil
	a.status.Persistence = "denied"

	tt := ui.NewTester(a.main.view, 1280, 860)
	tt.Frame()
	tt.Frame()

	if _, ok := tt.Find(L.ActionUnlock()); !ok {
		t.Fatalf("expected Unlock button on Home when persistence is denied: %q", tt.Texts())
	}
	if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
		if f, err := os.Create(filepath.Join(dir, "secrets-denied.png")); err == nil {
			_ = png.Encode(f, tt.Image())
			_ = f.Close()
		}
	}

	a.status.Persistence = "os-store"
	a.bumpStatus()
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find(L.ActionUnlock()); ok {
		t.Fatal("Unlock button remained visible after persistence became os-store")
	}
}
