package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/storemove"
)

// moveEngine models an independent engine responding over a real local socket.
type moveEngine struct {
	moveStubHandler
	after              Status
	reads              atomic.Int32
	exported, imported atomic.Bool
	refusal            string
	lostAck, empty     bool
	cancel             context.CancelFunc
}

// Handle changes the reported status after the first read to model a restart or failed persistence.
func (h *moveEngine) Handle(ctx context.Context, req Request) Response {
	switch req.Type {
	case RequestStatus:
		if h.reads.Add(1) > 1 {
			if h.lostAck {
				return Fail(CodeInternal, "status unavailable")
			}
			if h.cancel != nil {
				h.cancel()
			}
			return Response{OK: true, Status: &h.after}
		}
	case RequestStoreExport:
		h.exported.Store(true)
		if h.empty {
			return Response{OK: true}
		}
		return Response{OK: true, Document: "sealed"}
	case RequestStoreImport:
		h.imported.Store(true)
		if h.refusal != "" && !req.Replace {
			return Fail(CodeInvalid, "%s", h.refusal)
		}
		return Response{OK: true}
	case RequestStoreClear:
		if req.DeviceID != h.st.DeviceID || req.Fingerprint != h.st.Fingerprint {
			return Fail(CodeInvalid, "missing identity precondition")
		}
	}
	return h.moveStubHandler.Handle(ctx, req)
}

// TestMoveRequiresDurableConfirmation makes every failed handoff preserve the source.
func TestMoveRequiresDurableConfirmation(t *testing.T) {
	for _, name := range []string{
		"success", "destination version", "destination build", "destination identity", "destination volatile",
		"source changed", "source locked", "empty identity", "different builds", "unknown persistence",
		"other identity", "confirmed replace", "import IO", "same endpoint", "lost ack", "cancel", "empty export",
		"unknown source", "source build", "wrong mode", "already parked", "source mode", "return to parked", "return to user",
		"destination key changed", "source key changed", "missing confirmation key", "missing source key",
		"two user engines", "two helper engines",
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			initial := Status{Version: "1.4.5", Build: "a", Persistence: "os-store", DeviceID: "111", Fingerprint: "original", RunMode: "user"}
			var cleared atomic.Bool
			src := &moveEngine{moveStubHandler: moveStubHandler{st: initial, cleared: &cleared}, after: initial}
			dst := &moveEngine{moveStubHandler: moveStubHandler{st: initial, cleared: &cleared}, after: initial}
			dst.st.DeviceID = "222"
			dst.st.Fingerprint = "previous"
			dst.st.RunMode, dst.after.RunMode = "helper", "helper"
			target := "helper"
			switch name {
			case "destination version":
				dst.after.Version = "1.4.6"
			case "destination build":
				dst.after.Build = "b"
			case "destination identity":
				dst.after.DeviceID = "222"
			case "destination volatile":
				dst.after.Persistence = "memory-only"
			case "source changed":
				src.after.DeviceID = "333"
			case "destination key changed":
				dst.after.Fingerprint = "other"
			case "source key changed":
				src.after.Fingerprint = "other"
			case "missing confirmation key":
				dst.after.Fingerprint = ""
			case "missing source key":
				src.st.Fingerprint, src.after.Fingerprint, dst.after.Fingerprint = "", "", ""
			case "source locked":
				src.after.Persistence = "denied"
			case "empty identity":
				src.st.DeviceID, dst.after.DeviceID = "", ""
			case "different builds":
				dst.st.Build = "b"
			case "unknown persistence":
				dst.st.Persistence = ""
			case "other identity", "confirmed replace":
				dst.refusal = "another identity with its own settings is here"
			case "import IO":
				dst.refusal = "disk full"
			case "lost ack":
				dst.lostAck = true
			case "cancel":
				dst.cancel = cancel
			case "empty export":
				src.empty = true
			case "unknown source":
				src.st.Persistence, src.after.Persistence = "unknown", "unknown"
			case "source build":
				src.after.Build = "b"
			case "wrong mode":
				dst.st.RunMode = "user"
			case "two user engines":
				target = "user"
				dst.st.RunMode, dst.after.RunMode = "user", "user"
			case "two helper engines":
				src.st.RunMode, src.after.RunMode = "helper", "helper"
			case "already parked":
				dst.after.Moved = "user"
			case "source mode":
				src.after.RunMode = "helper"
			case "return to parked":
				dst.st.DeviceID, dst.st.Moved = "", "user"
			case "return to user":
				target = "user"
				src.st.RunMode, src.after.RunMode = "helper", "helper"
				dst.st.RunMode, dst.after.RunMode = "user", "user"
				dst.st.DeviceID, dst.st.Moved = "", "helper"
			}
			from, to := NewClient(serve(t, src)), NewClient(serve(t, dst))
			if name == "same endpoint" {
				to = NewClient(from.SocketPath)
			}
			id, err := MoveStore(ctx, from, to, MoveOptions{To: target, Replace: name == "confirmed replace"})
			want := name == "success" || name == "confirmed replace" || name == "return to parked" || name == "return to user"
			if (err == nil) != want || cleared.Load() != want || want && id != "111" {
				t.Fatalf("success=%t, cleared=%t, err=%v", err == nil, cleared.Load(), err)
			}
			if name == "other identity" && !errors.Is(err, ErrOtherIdentity) {
				t.Fatal(err)
			}
			if (name == "lost ack" || name == "cancel") && !dst.imported.Load() {
				t.Fatal("did not reach the acknowledgement step")
			}
			switch name {
			case "different builds", "empty identity", "same endpoint", "unknown persistence", "missing source key", "two user engines", "two helper engines":
				if src.exported.Load() {
					t.Fatal("exported before checking endpoints")
				}
			}
		})
	}
}

// TestMoveDisconnectAfterImport closes the real socket before the confirmation reaches the client.
func TestMoveDisconnectAfterImport(t *testing.T) {
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "d.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	deadline := time.Now().Add(5 * time.Second)
	if err := ln.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	st := Status{Version: "1.4.5", Build: "a", Persistence: "os-store", DeviceID: "111", Fingerprint: "original", RunMode: "user"}
	var cleared atomic.Bool
	src := &moveEngine{moveStubHandler: moveStubHandler{st: st, cleared: &cleared}, after: st}
	from, to := NewClient(serve(t, src)), NewClient(path)
	step := func(want RequestType, reply *Response) error {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		defer conn.Close()
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
		var req Request
		if err := json.NewDecoder(conn).Decode(&req); err != nil {
			return err
		}
		if req.Type != want {
			return fmt.Errorf("received %s, want %s", req.Type, want)
		}
		if reply == nil {
			return nil // The peer disappears after reading the final status request.
		}
		reply.Version = ProtocolVersion
		return json.NewEncoder(conn).Encode(reply)
	}
	result := make(chan error, 1)
	go func() {
		_, err := MoveStore(t.Context(), from, to, MoveOptions{To: "helper"})
		result <- err
	}()
	st.DeviceID, st.Fingerprint, st.RunMode = "222", "other", "helper"
	if err := step(RequestStatus, &Response{OK: true, Status: &st}); err != nil {
		t.Fatal(err)
	}
	if err := step(RequestStoreImport, &Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	if err := step(RequestStatus, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, io.EOF) || cleared.Load() {
		t.Fatalf("confirmation disconnect: %v, cleared=%t", err, cleared.Load())
	}
}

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
		err := storemove.CheckPersistence(tc.src, tc.dst)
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
	srcSock := serve(t, moveStubHandler{st: Status{Version: "1.4.4", Build: "abc", Persistence: "denied", DeviceID: "111", Fingerprint: "original", RunMode: "user"}, cleared: &cleared})
	dstSock := serve(t, moveStubHandler{st: Status{Version: "1.4.4", Build: "abc", Persistence: "os-store", DeviceID: "222", RunMode: "helper"}, cleared: &cleared})

	if _, err := MoveStore(context.Background(), NewClient(srcSock), NewClient(dstSock), MoveOptions{To: "helper"}); err == nil {
		t.Fatal("expected MoveStore to refuse denied source")
	}
	if cleared.Load() {
		t.Fatal("MoveStore cleared a denied source store")
	}
}
