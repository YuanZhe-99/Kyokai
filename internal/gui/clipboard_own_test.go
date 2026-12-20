package gui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// ownClipboardApp isolates all clipboard operations and uses a short private
// socket for the real local API. A nil handler leaves the engine offline.
func ownClipboardApp(t *testing.T, h localapi.Handler) *App {
	t.Helper()
	read, write, secret := clipboardRead, clipboardWrite, clipboardWriteSecret
	t.Cleanup(func() { clipboardRead, clipboardWrite, clipboardWriteSecret = read, write, secret })
	clipboardRead = func() string { return "" }
	clipboardWrite = func(string) { t.Error("unexpected ordinary write") }
	clipboardWriteSecret = func(string) error { t.Error("unexpected credential write"); return nil }
	dir, err := os.MkdirTemp("", "ky")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	a := &App{socket: filepath.Join(dir, "o.sock"), ctx: t.Context(), syncLater: true}
	// No app window is mounted. Leave its signals nil so synchronous test
	// callbacks cannot update MyGo's UI graph from a worker thread.
	a.sigsOnce.Do(func() {})
	if h == nil {
		return a
	}
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: a.socket})
	if err != nil {
		t.Fatal(err)
	}
	a.connected = true
	a.status = &localapi.Status{PasswordSerial: 1, Sessions: []localapi.SessionInfo{
		{ID: 1, Role: "host", State: "connected", Granted: []string{localapi.PermClipboard}},
	}}
	_ = a.ctx.Done() // Allocate the shared channel outside any synctest clock.
	done := make(chan error, 1)
	go func() {
		done <- localapi.ServeWith(a.ctx, ln, h, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})
	}()
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return a
}

// copyEngine controls password and marker replies on a temporary socket.
type copyEngine struct {
	okEngine
	reply func(context.Context, localapi.Request) localapi.Response
}

// Handle passes a request to this test's reply function.
func (e copyEngine) Handle(ctx context.Context, req localapi.Request) localapi.Response {
	return e.reply(ctx, req)
}

// TestClipboardCredentialSelection checks that Edit > Copy cannot bypass the
// engine acknowledgement. The public key remains selectable as a control.
func TestClipboardCredentialSelection(t *testing.T) {
	for _, which := range []string{"password", "private", "public"} {
		t.Run(which, func(t *testing.T) {
			a := demoApp(t)
			const secret, public = "synthetic-credential", "sample-public-text"
			a.password, a.showPassword, a.passwordFor = secret, true, a.status.PasswordSerial
			w := ui.NewTester(func() {
				if which == "password" {
					a.passwordRow("test-")
				} else {
					a.shownKey(shownKey{title: "sample", pem: secret, public: public})
				}
			}, 780, 450)
			defer w.Close()
			w.Frame()
			w.SetClipboard("unchanged")
			label, want := secret, "unchanged"
			if which == "public" {
				label, want = public, public
			}
			if err := w.Click(label); err != nil {
				t.Fatal(err)
			}
			w.Command("selectAll")
			w.Command("copy")
			if w.Clipboard() != want {
				t.Error("native selection bypassed the credential copy path or blocked public text")
			}
		})
	}
}

// TestClipboardOwnCredentials exercises the palette password and private key
// buttons, including MyGo's Windows write and read conversions in memory.
func TestClipboardOwnCredentials(t *testing.T) {
	for _, tc := range []struct{ name, key, failure string }{
		{"password", "", ""},
		{"refused", "", "reject"},
		{"no reply", "", "timeout"},
		{"private key refused", "synthetic\nkey\n", "reject"},
		{"write failed", "synthetic\nfailed\n", "write"},
		{"LF", "synthetic LF\nline\n", ""},
		{"CRLF", "synthetic CRLF\r\nline\r\n", ""},
		{"mixed", "synthetic 混合\rline\r\nend\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := tc.key
			if text == "" {
				text = "synthetic-single-line"
			}
			native, local := text, text
			if runtime.GOOS == "windows" {
				native = strings.NewReplacer("\r\n", "\r\n", "\r", "\r\n", "\n", "\r\n").Replace(text)
				local = strings.ReplaceAll(native, "\r\n", "\n")
			}
			sum := sha256.Sum256([]byte(native))
			var marked atomic.Int32
			a := ownClipboardApp(t, copyEngine{reply: func(ctx context.Context, req localapi.Request) localapi.Response {
				if req.Type == localapi.RequestPasswordReveal {
					return localapi.Response{OK: true, Password: text}
				}
				want := localapi.Request{Version: localapi.ProtocolVersion, Type: localapi.RequestClipboardMine, Digest: hex.EncodeToString(sum[:])}
				if !reflect.DeepEqual(req, want) {
					t.Error("expected only the native text digest in the marker request")
				}
				marked.Add(1)
				switch tc.failure {
				case "reject":
					return localapi.Fail(localapi.CodeInvalid, "synthetic rejection")
				case "timeout":
					<-ctx.Done()
				}
				return localapi.Response{OK: true}
			}})
			feedback := make(chan struct{}, 1)
			a.clock = func() time.Time { feedback <- struct{}{}; return time.Now() }
			board := "before"
			clipboardRead = func() string { return board }
			clipboardWriteSecret = func(s string) error {
				a.mu.Lock()
				early := a.toast != ""
				a.mu.Unlock()
				if early || marked.Load() == 0 || s != text || !isMineClip(local) {
					t.Error("feedback, markers or text out of order at native write")
				}
				if tc.failure == "write" {
					return errors.New("synthetic write failure")
				}
				board = local
				return nil
			}
			if tc.key == "" {
				a.paletteItems()[0].do()
			} else {
				tt := ui.NewTester(func() { a.shownKey(shownKey{pem: tc.key}) }, 720, 420)
				tt.Frame()
				if err := tt.Click(L.ActionCopy()); err != nil {
					t.Fatal("private key copy action missing")
				}
			}
			select {
			case <-feedback:
			case <-time.After(5 * time.Second):
				t.Fatal("missing copy result")
			}
			a.mu.Lock()
			failed := a.toastErr
			a.mu.Unlock()
			if marked.Load() != 1 || failed != (tc.failure != "") || (failed && board != "before") || (!failed && board != local) {
				t.Fatal("clipboard or feedback disagrees with the copy result")
			}
			desk := &fakeRemoteDesk{}
			sc := &screenClient{front: true, desk: desk, clip: "before"}
			sc.syncLocalClipboard()
			board = "unrelated external text"
			sc.syncLocalClipboard()
			if len(desk.sent) != 1 || desk.sent[0] != board {
				t.Fatal("only the next external copy should reach RDP or VNC")
			}
		})
	}
}

// TestClipboardOwnOvertaken holds a password or marker across another user
// copy or a restart on the same socket. Neither a write nor a toast may follow.
func TestClipboardOwnOvertaken(t *testing.T) {
	for _, change := range []string{"during reveal", "during marker", "restart"} {
		t.Run(change, func(t *testing.T) {
			ready, release := make(chan struct{}), make(chan struct{})
			delay := localapi.RequestClipboardMine
			if change == "during reveal" {
				delay = localapi.RequestPasswordReveal
			}
			var held atomic.Bool
			a := ownClipboardApp(t, copyEngine{reply: func(ctx context.Context, req localapi.Request) localapi.Response {
				if req.Type == delay && !held.Swap(true) {
					close(ready)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				return localapi.Response{OK: true, Password: "synthetic"}
			}})
			deadline := time.After(5 * time.Second)
			synctest.Test(t, func(t *testing.T) {
				written := make(chan struct{}, 1)
				clipboardWrite = func(string) { written <- struct{}{} }
				a.revealPassword(a.beginSecretCopy())
				select {
				case <-ready:
				case <-deadline:
					close(release)
					t.Fatal("no delayed request")
				}
				a.mu.Lock()
				if change == "restart" {
					a.resetEngineLocked()
				} else {
					a.copyText("later ordinary copy")
				}
				a.mu.Unlock()
				close(release)
				synctest.Wait()
				if a.toast != "" || (change != "restart" && len(written) != 1) {
					t.Error("a stale copy overtook a newer action")
				}
			})
		})
	}
}

// TestClipboardOwnOffline keeps ordinary text usable without an engine.
func TestClipboardOwnOffline(t *testing.T) {
	a := ownClipboardApp(t, nil)
	synctest.Test(t, func(t *testing.T) {
		var board string
		clipboardWrite = func(s string) { board = s }
		a.mu.Lock()
		a.copyText("offline")
		a.mu.Unlock()
		synctest.Wait()
		if board != "offline" || !isMineClip(board) {
			t.Error("ordinary offline copy missing or unmarked locally")
		}
	})
}
