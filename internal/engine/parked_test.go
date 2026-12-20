package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestFailedFreshStartPreservesMarker checks that an unavailable core cannot silently undo parking.
func TestFailedFreshStartPreservesMarker(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, movedMarker), []byte(`{"to":"helper"}`), 0600); err != nil {
		t.Fatal(err)
	}
	p := &parked{stateDir: dir, start: func() (*handler, error) { return nil, errors.New("startup failed") }}
	if p.Handle(localapi.WithOwner(t.Context(), true), localapi.Request{Type: localapi.RequestStoreForgetMove}).OK {
		t.Fatal("started without core")
	}
	if to, err := movedTo(dir); err != nil || to != "helper" {
		t.Fatal("failed start removed marker")
	}
}

// TestDamagedMarkerNeverStartsIdentity requires positive evidence that no move marker exists.
func TestDamagedMarkerNeverStartsIdentity(t *testing.T) {
	for _, body := range []string{"", "{", `{"to":"invalid"}`, `null`, "directory"} {
		dir := t.TempDir()
		path := filepath.Join(dir, movedMarker)
		var err error
		if body == "directory" {
			err = os.Mkdir(path, 0700)
		} else {
			err = os.WriteFile(path, []byte(body), 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err := movedTo(dir); err == nil {
			t.Errorf("damaged marker %q allowed ordinary startup", body)
		}
	}
}

// TestFailedImportStaysParked refuses to expose the temporary engine after import failure.
func TestFailedImportStaysParked(t *testing.T) {
	var stopped bool
	p := &parked{moved: "helper", stop: func() { stopped = true }, start: func() (*handler, error) { return &handler{}, nil }}
	ctx := localapi.WithOwner(t.Context(), true)
	if resp := p.Handle(ctx, localapi.Request{Type: localapi.RequestStoreImport}); resp.OK {
		t.Fatal("import accepted without a document")
	}
	if p.current() != nil || !stopped {
		t.Fatal("failed import published an unparked engine")
	}
}

// A parked engine (its store moved to the other run mode) starts no core —
// so no identity appears — and only says where its store went, until a
// store comes back or the person starts over.
func TestParkedEngineMakesNoIdentity(t *testing.T) {
	dir := t.TempDir()
	if to, err := movedTo(dir); err != nil || to != "" {
		t.Fatal("no marker, not parked")
	}
	if err := os.WriteFile(filepath.Join(dir, movedMarker), []byte(`{"to":"helper"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if to, err := movedTo(dir); err != nil || to != "helper" {
		t.Fatal("the marker names the helper")
	}
	started := 0
	p := &parked{moved: "helper", runMode: "user", stateDir: dir, stop: func() {}, start: func() (*handler, error) {
		started++
		return nil, errors.New("no core in this test")
	}}
	ctx := context.Background()
	r := p.Handle(ctx, localapi.Request{Type: localapi.RequestStatus})
	if !r.OK || r.Status.Moved != "helper" || r.Status.DeviceID != "" {
		t.Fatalf("status: %+v", r.Status)
	}
	for _, typ := range []localapi.RequestType{localapi.RequestConnect, localapi.RequestPasswordReveal, localapi.RequestStoreExport} {
		if p.Handle(ctx, localapi.Request{Type: typ}).OK {
			t.Errorf("%s served while parked", typ)
		}
	}
	if !p.Handle(ctx, localapi.Request{Type: localapi.RequestCaptureShow}).OK {
		t.Error("what a GUI sends as it attaches is taken")
	}
	if started != 0 {
		t.Fatal("a parked engine started its core")
	}
	// Only the owner may start over; the group is refused.
	if p.Handle(localapi.WithOwner(ctx, false), localapi.Request{Type: localapi.RequestStoreForgetMove}).OK {
		t.Error("the group started a parked engine over")
	}
	// Only a successful fresh start can retire the marker.
	p.start = func() (*handler, error) { started++; return &handler{}, nil }
	p.activate = func(*handler) {}
	_ = p.Handle(localapi.WithOwner(ctx, true), localapi.Request{Type: localapi.RequestStoreForgetMove})
	if to, err := movedTo(dir); err != nil || started != 1 || to != "" {
		t.Fatalf("start over: started %d, marker %q", started, to)
	}
}
