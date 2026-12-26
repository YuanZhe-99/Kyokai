package ctl

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/helper"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// fakeEngine answers each request type with a canned response and records
// what it was asked.
type fakeEngine struct {
	mu      sync.Mutex
	got     []localapi.Request
	answers map[localapi.RequestType]localapi.Response
}

func (f *fakeEngine) Handle(_ context.Context, req localapi.Request) localapi.Response {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, req)
	if a, ok := f.answers[req.Type]; ok {
		return a
	}
	return localapi.Response{OK: true}
}

func (f *fakeEngine) Stream(context.Context, localapi.Request, func(localapi.Response) error) {}

func (f *fakeEngine) Media(context.Context, localapi.Request, func() io.ReadWriter) localapi.Response {
	return localapi.Response{}
}

// last is the newest request the engine got.
func (f *fakeEngine) last() localapi.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.got) == 0 {
		return localapi.Request{}
	}
	return f.got[len(f.got)-1]
}

// serveFake runs the fake engine on a fresh socket for the test.
func serveFake(t *testing.T, f *fakeEngine) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "kyctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = localapi.ServeWith(ctx, ln, f, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return path
}

// stdout runs fn with the process's standard output captured.
func stdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	out := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		out <- b.String()
	}()
	fn()
	os.Stdout = old
	w.Close()
	return <-out
}

// TestMoveHelperPath checks that aliases accepted by the socket policy select the helper mode.
func TestMoveHelperPath(t *testing.T) {
	user := localapi.Status{RunMode: "user", Persistence: "os-store", Version: "1.4.5", Build: "a", DeviceID: "123456789", Fingerprint: "original"}
	other := user
	other.RunMode = "helper"
	src := &fakeEngine{answers: map[localapi.RequestType]localapi.Response{
		localapi.RequestStatus:      {OK: true, Status: &user},
		localapi.RequestStoreExport: {OK: true, Document: "sealed"},
	}}
	dst := &fakeEngine{answers: map[localapi.RequestType]localapi.Response{
		localapi.RequestStatus: {OK: true, Status: &other},
	}}
	from, to := serveFake(t, src), serveFake(t, dst)
	saved := helper.SocketPath
	t.Cleanup(func() { helper.SocketPath = saved })
	helper.SocketPath = filepath.Dir(to) + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(to)
	if runtime.GOOS == "windows" {
		helper.SocketPath = strings.ToUpper(to)
	}
	if _, err := move(from, to); err != nil || src.last().MovedTo != "helper" {
		t.Fatalf("helper destination: %v", err)
	}
}

// TestLegacyAIClearCommand: legacy-ai-clear sends RequestLegacyAIClear and
// status reports leftover legacy AI files with the cleanup command hint.
func TestLegacyAIClearCommand(t *testing.T) {
	f := &fakeEngine{answers: map[localapi.RequestType]localapi.Response{
		localapi.RequestStatus: {OK: true, Status: &localapi.Status{
			Version: "1.1.6", ABI: 11, DeviceID: "100000001", LegacyAI: true,
		}},
		localapi.RequestLegacyAIClear: {OK: true},
	}}
	sock := serveFake(t, f)

	var code int
	out := stdout(t, func() { code = Main("kyokai", []string{"status", "--socket", sock}) })
	if code != ExitOK {
		t.Fatalf("status exit %d", code)
	}
	if !strings.Contains(out, "legacy-ai-clear") {
		t.Errorf("status output missing legacy-ai-clear hint:\n%s", out)
	}

	out = stdout(t, func() { code = Main("kyokai", []string{"legacy-ai-clear", "--socket", sock}) })
	if code != ExitOK {
		t.Fatalf("legacy-ai-clear exit %d", code)
	}
	if f.last().Type != localapi.RequestLegacyAIClear {
		t.Errorf("request type = %q, want %q", f.last().Type, localapi.RequestLegacyAIClear)
	}
	if strings.TrimSpace(out) != "ok" {
		t.Errorf("legacy-ai-clear output = %q, want ok", out)
	}
}
