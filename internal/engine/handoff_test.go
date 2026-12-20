package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
)

// TestParkedHelperRemoval runs a parked engine against a temporary socket and a no-op removal callback.
func TestParkedHelperRemoval(t *testing.T) {
	lib := os.Getenv("KYOKAI_TEST_CORE")
	if lib == "" {
		t.Skip("set KYOKAI_TEST_CORE to a test core library")
	}
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, movedMarker), []byte(`{"to":"user"}`), 0600); err != nil {
		t.Fatal(err)
	}
	removed := make(chan struct{}, 1)
	opts := Options{Version: version.Version, StateDir: dir, Socket: filepath.Join(dir, "p.sock"), CoreLib: lib,
		Helper: &localapi.Authorizer{OwnerSID: localapi.CurrentSID(), OwnerUID: uint32(os.Getuid())}, Remove: func() error { removed <- struct{}{}; return nil }}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	finished := make(chan error, 1)
	go func() { finished <- Run(ctx, opts); close(finished) }()
	defer func() { cancel(); <-finished }()
	c := localapi.NewClient(opts.Socket)
	for {
		r, err := c.Do(ctx, localapi.Request{Type: localapi.RequestStatus})
		if err == nil {
			if r.Status == nil || r.Status.Moved != "user" || r.Status.DeviceID != "" {
				t.Fatal("helper did not stay parked")
			}
			break
		}
		if !errors.Is(err, localapi.ErrNotRunning) {
			t.Fatal(err)
		}
		select {
		case err := <-finished:
			t.Fatalf("engine exited: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := c.Do(ctx, localapi.Request{Type: localapi.RequestHelperRemove}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-removed:
	case <-ctx.Done():
		t.Fatal("removal was not requested")
	}
}
