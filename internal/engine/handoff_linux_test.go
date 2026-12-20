//go:build linux && !android

package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
)

// TestNativeClearFailure checks how the source behaves after the destination confirmed a copy.
// Side effects: blocks the encrypted write in a temporary store, then retries as a legacy client.
func TestNativeClearFailure(t *testing.T) {
	path := os.Getenv("KYOKAI_TEST_CORE")
	if path == "" || os.Geteuid() == 0 {
		t.Skip("set KYOKAI_TEST_CORE and run as an ordinary user")
	}
	l, err := core.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key := make([]byte, 32)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	initial, err := l.Start(core.Config{Version: version.Version, StateDir: dir, HelperKey: key})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop()
	if initial.Persistence != "os-store" || initial.Fingerprint == "" {
		t.Fatal("no persistent test identity")
	}
	check := func(want string) {
		t.Helper()
		var st struct{ Fingerprint, Serve string }
		if err := l.Call("status", nil, &st); err != nil || st.Fingerprint != initial.Fingerprint || st.Serve != want {
			t.Fatalf("source changed identity or policy, serve=%q, want %q, err=%v", st.Serve, want, err)
		}
		if to, err := movedTo(dir); err != nil || to != "" {
			t.Fatal("failed clear parked the source")
		}
	}
	check("all")
	blocked := filepath.Join(dir, "secrets.tmp")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	params := map[string]string{"to": "helper", "device_id": initial.DeviceID, "fingerprint": initial.Fingerprint}
	if err := l.Call("store.clear", params, nil); err == nil {
		t.Fatal("failed write acknowledged")
	}
	check("none")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := l.Call("store.clear", map[string]string{"to": "helper"}, nil); err != nil {
		t.Fatal(err)
	}
	if to, err := movedTo(dir); err != nil || to != "helper" {
		t.Fatal("retry did not park the source")
	}
}

// TestNativeStoreRoundTrip moves one throwaway identity through two unprivileged engine processes.
// Inputs: KYOKAI_TEST_CORE names a Linux core compiled with helper_key support.
// Side effects: uses private temporary sockets and two in-memory keys supplied over stdin.
func TestNativeStoreRoundTrip(t *testing.T) {
	lib := os.Getenv("KYOKAI_TEST_CORE")
	if lib == "" {
		t.Skip("set KYOKAI_TEST_CORE to a test core library")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	const child = "KYOKAI_TEST_MOVE_MODE"
	if mode := os.Getenv(child); mode != "" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		key := make([]byte, 32)
		defer clear(key)
		if _, err := io.ReadFull(os.Stdin, key); err != nil {
			t.Fatal(err)
		}
		opts := Options{Version: version.Version, StateDir: dir, Socket: filepath.Join(dir, "ctl.sock"), CoreLib: lib}
		if mode == "helper" {
			opts.Helper = &localapi.Authorizer{OwnerUID: uint32(os.Getuid())}
			opts.AgentSocket = filepath.Join(dir, "agent.sock")
		}
		if err := run(ctx, opts, func(_ context.Context, l *core.Lib, cfg core.Config) (core.Status, error) {
			cfg.HelperKey = key
			return l.Start(cfg)
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("run as an ordinary user")
	}
	var err error
	lib, err = filepath.Abs(lib)
	if err != nil {
		t.Fatal(err)
	}
	base, err := os.MkdirTemp("", "ky-move-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	keys := map[string][]byte{}
	for _, mode := range []string{"user", "helper"} {
		if err := os.Mkdir(filepath.Join(base, mode), 0700); err != nil {
			t.Fatal(err)
		}
		keys[mode] = make([]byte, 32)
		defer clear(keys[mode])
		if _, err := rand.Read(keys[mode]); err != nil {
			t.Fatal(err)
		}
	}
	start := func(mode string) (*localapi.Client, *localapi.Status, func()) {
		t.Helper()
		dir := filepath.Join(base, mode)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNativeStoreRoundTrip$")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), child+"="+mode, "KYOKAI_TEST_CORE="+lib, "HOME="+dir, "XDG_RUNTIME_DIR="+dir, "DBUS_SESSION_BUS_ADDRESS=unix:path="+filepath.Join(dir, "no-bus"))
		cmd.Stdin = bytes.NewReader(keys[mode])
		var output bytes.Buffer
		cmd.Stderr, cmd.Stdout = &output, &output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var exit error
		go func() { exit = cmd.Wait(); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		wait := func() {
			t.Helper()
			<-done
			if exit != nil {
				t.Fatalf("%s engine: %v: %s", mode, exit, &output)
			}
		}
		c := localapi.NewClient(filepath.Join(dir, "ctl.sock"))
		for {
			r, err := c.Do(ctx, localapi.Request{Type: localapi.RequestStatus})
			if err == nil && r.Status != nil {
				return c, r.Status, wait
			}
			if !errors.Is(err, localapi.ErrNotRunning) {
				t.Fatalf("%s status: %v", mode, err)
			}
			select {
			case <-done:
				wait()
				t.Fatal("engine exited before startup")
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	user, initial, waitUser := start("user")
	helper, other, waitHelper := start("helper")
	if initial.Persistence != "os-store" || other.Persistence != "os-store" || initial.DeviceID == "" || initial.DeviceID == other.DeviceID {
		t.Fatal("expected independent stores")
	}
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestStoreClear, DeviceID: other.DeviceID, MovedTo: "helper"}); err == nil {
		t.Fatal("stale identity allowed to clear the source")
	}
	if initial.Fingerprint == "" || other.Fingerprint == "" || initial.Fingerprint == other.Fingerprint {
		t.Fatal("expected distinct public keys")
	}
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestStoreClear, DeviceID: initial.DeviceID, Fingerprint: other.Fingerprint, MovedTo: "helper"}); err == nil {
		t.Fatal("stale key allowed to clear the source")
	}
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestStoreClear, MovedTo: "user"}); err == nil {
		t.Fatal("the source parked with a marker pointing to its own run mode")
	}
	name := "round trip"
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestNameSet, Name: &name}); err != nil {
		t.Fatal(err)
	}
	// Deny the ordinary source process access to one of its real state files.
	device := filepath.Join(base, "user", "device.json")
	if err := os.Chmod(device, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(device); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("test filesystem did not deny reads: %v", err)
	}
	if _, err := localapi.MoveStore(ctx, user, helper, localapi.MoveOptions{To: "helper"}); err == nil {
		t.Fatal("export omitted an inaccessible source file")
	}
	if err := os.Chmod(device, 0600); err != nil {
		t.Fatal(err)
	}
	// Fail the destination's encrypted commit after the device name has been written.
	blocked := filepath.Join(base, "helper", "secrets.tmp")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := localapi.MoveStore(ctx, user, helper, localapi.MoveOptions{To: "helper"}); err == nil {
		t.Fatal("destination acknowledged a failed store write")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	for client, want := range map[*localapi.Client]*localapi.Status{user: initial, helper: other} {
		r, err := client.Do(ctx, localapi.Request{Type: localapi.RequestStatus})
		if err != nil || r.Status == nil || r.Status.Fingerprint != want.Fingerprint || r.Status.Moved != "" {
			t.Fatalf("failed import lost a store: %v", err)
		}
	}
	move := func(from, to *localapi.Client, mode string, wait func()) {
		t.Helper()
		id, err := localapi.MoveStore(ctx, from, to, localapi.MoveOptions{To: mode})
		if err != nil || id != initial.DeviceID {
			t.Fatalf("move to %s: %v", mode, err)
		}
		wait()
		if got, err := movedTo(filepath.Dir(from.SocketPath)); err != nil || got != mode {
			t.Fatalf("source marker for %s: %v", mode, err)
		}
		r, err := to.Do(ctx, localapi.Request{Type: localapi.RequestStatus})
		if err != nil || r.Status == nil || r.Status.Fingerprint != initial.Fingerprint || r.Status.Name != name || r.Status.Moved != "" {
			t.Fatalf("destination lost identity or state: %v", err)
		}
	}
	move(user, helper, "helper", waitUser)
	for _, background := range []bool{true, false} {
		if _, err := helper.Do(ctx, localapi.Request{Type: localapi.RequestBackground, Background: &background}); err != nil {
			t.Fatal(err)
		}
		r, err := helper.Do(ctx, localapi.Request{Type: localapi.RequestStatus})
		if err != nil || r.Status == nil || r.Status.Background != background || r.Status.Fingerprint != initial.Fingerprint {
			t.Fatalf("helper mode switch lost policy or identity: %v", err)
		}
	}
	user, parked, waitUser := start("user")
	if parked.DeviceID != "" || parked.Moved != "helper" {
		t.Fatal("restarted source did not park")
	}
	move(helper, user, "user", waitHelper)
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestShutdown}); err != nil {
		t.Fatal(err)
	}
	waitUser()
	user, reopened, waitUser := start("user")
	if reopened.Fingerprint != initial.Fingerprint || reopened.Persistence != "os-store" || reopened.Name != name {
		t.Fatal("second restart lost identity or state")
	}
	if _, err := user.Do(ctx, localapi.Request{Type: localapi.RequestShutdown}); err != nil {
		t.Fatal(err)
	}
	waitUser()
}
