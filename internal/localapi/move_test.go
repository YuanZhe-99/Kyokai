package localapi

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
)

// TestCheckMovePersistence checks that MoveStore refuses locked or unreadable
// source stores and destinations that cannot persist to an OS store.
func TestCheckMovePersistence(t *testing.T) {
	cases := []struct {
		src, dst string
		wantErr  bool
	}{
		{"os-store", "os-store", false},
		{"os-store", "", false},
		{"memory-only", "os-store", false},
		{"denied", "os-store", true},
		{"unreadable", "os-store", true},
		{"os-store", "memory-only", true},
		{"os-store", "denied", true},
		{"os-store", "unreadable", true},
	}
	for _, tc := range cases {
		err := checkMovePersistence(tc.src, tc.dst)
		if (err != nil) != tc.wantErr {
			t.Errorf("checkMovePersistence(%q, %q) = %v, wantErr=%v", tc.src, tc.dst, err, tc.wantErr)
		}
	}
}

type moveStubHandler struct {
	st      Status
	cleared *atomic.Bool
}

func (h moveStubHandler) Handle(_ context.Context, req Request) Response {
	switch req.Type {
	case RequestStatus:
		st := h.st
		return Response{OK: true, Status: &st}
	case RequestStoreClear:
		h.cleared.Store(true)
		return Response{OK: true}
	default:
		return Fail(CodeInvalid, "unexpected request")
	}
}

func (moveStubHandler) Stream(context.Context, Request, func(Response) error) {}

func (moveStubHandler) Media(context.Context, Request, func() io.ReadWriter) Response {
	return Response{}
}

// TestMoveStoreRefusesLockedSource verifies MoveStore never calls store.clear
// when the source engine's secrets store is denied (locked).
func TestMoveStoreRefusesLockedSource(t *testing.T) {
	var cleared atomic.Bool
	srcSock := serve(t, moveStubHandler{st: Status{Version: "1.4.4", Build: "abc", Persistence: "denied", DeviceID: "111"}, cleared: &cleared})
	dstSock := serve(t, moveStubHandler{st: Status{Version: "1.4.4", Build: "abc", Persistence: "os-store", DeviceID: "222"}, cleared: &cleared})

	if _, err := MoveStore(context.Background(), NewClient(srcSock), NewClient(dstSock), MoveOptions{To: "helper"}); err == nil {
		t.Fatal("expected MoveStore to refuse denied source")
	}
	if cleared.Load() {
		t.Fatal("MoveStore cleared a denied source store")
	}
}
