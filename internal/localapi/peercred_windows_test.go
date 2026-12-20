package localapi

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
	"golang.org/x/sys/windows"
)

// TestServerPathCase keeps the helper check when a Windows client spells its socket differently.
func TestServerPathCase(t *testing.T) {
	var sent atomic.Int32
	path := serve(t, served{&sent})
	RequireServer(strings.ToUpper(path), func(Peer) bool { return false })
	_, err := NewClient(path).Do(t.Context(), Request{Type: RequestStatus})
	if !errors.Is(err, ErrUntrustedServer) || sent.Load() != 0 {
		t.Fatalf("request sent before checking server: %d, %v", sent.Load(), err)
	}
}

// TestSandboxedPeerDenied checks this account's real token in a separate, less privileged process.
func TestSandboxedPeerDenied(t *testing.T) {
	const key = "KYOKAI_TEST_SANDBOX"
	if mode := os.Getenv(key); mode != "" {
		if mode == "low" {
			var tok windows.Token
			if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_DEFAULT|windows.TOKEN_QUERY, &tok); err != nil {
				t.Fatal(err)
			}
			defer tok.Close()
			sid, err := windows.StringToSid("S-1-16-4096")
			if err != nil {
				t.Fatal(err)
			}
			label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: sid, Attributes: windows.SE_GROUP_INTEGRITY}}
			if err := windows.SetTokenInformation(tok, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size()); err != nil {
				t.Fatal(err)
			}
		} else if restricted, err := windows.GetCurrentProcessToken().IsRestricted(); err != nil || !restricted {
			t.Fatalf("missing test restriction: %v", err)
		}
		p, err := localipc.ProcessIdentity(windows.GetCurrentProcessId())
		if err != nil || p.SID == "" {
			t.Fatalf("read test token: %v", err)
		}
		a := Authorizer{OwnerSID: p.SID}
		if a.Allows(p) || a.Owner(p) {
			t.Errorf("%s token granted owner access", mode)
		}
		return
	}
	for _, mode := range []string{"low", "restricted"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSandboxedPeerDenied$")
			cmd.Env = append(os.Environ(), key+"="+mode)
			if mode == "restricted" {
				var tok, limited windows.Token
				if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &tok); err != nil {
					t.Fatal(err)
				}
				defer tok.Close()
				user, err := tok.GetTokenUser()
				if err != nil {
					t.Fatal(err)
				}
				groups, err := tok.GetTokenGroups()
				if err != nil {
					t.Fatal(err)
				}
				ids := []windows.SIDAndAttributes{{Sid: user.User.Sid}}
				for _, g := range groups.AllGroups() {
					if g.Attributes&windows.SE_GROUP_ENABLED != 0 {
						ids = append(ids, windows.SIDAndAttributes{Sid: g.Sid})
					}
				}
				create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
				if ok, _, err := create.Call(uintptr(tok), 0, 0, 0, 0, 0, uintptr(len(ids)), uintptr(unsafe.Pointer(&ids[0])), uintptr(unsafe.Pointer(&limited))); ok == 0 {
					t.Fatal(err)
				}
				defer limited.Close()
				cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(limited)}
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("child: %v: %s", err, out)
			}
		})
	}
}

// A connection whose peer process started after the connection was
// accepted is refused: its PID was reused after the client exited, and the
// new process is not the client (regression: it got the client's tier).
func TestPeerCredentialsRefuseReusedPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		if c, err := net.Dial("unix", path); err == nil {
			defer c.Close()
			_, _ = c.Read(make([]byte, 1))
		}
	}()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if p, err := localipc.PeerCredentials(conn, time.Now()); err != nil || p.SID != CurrentSID() {
		t.Fatalf("this process: %+v, %v", p, err)
	}
	// As if accepted before this process started.
	if _, err := localipc.PeerCredentials(conn, time.Unix(1, 0)); err == nil {
		t.Fatal("a process started after the connection was taken for its client")
	}
}
