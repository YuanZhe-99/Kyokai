//go:build !android

package gui

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// localSSH serves only the test's loopback connection. No external process is started.
func localSSH(t *testing.T, server net.Conn, handle func(ssh.Channel, *ssh.Request)) {
	t.Helper()
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(newSSHServer(t).host)
	go func() {
		_, channels, requests, err := ssh.NewServerConn(server, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		for next := range channels {
			ch, reqs, err := next.Accept()
			if err != nil {
				return
			}
			go func() {
				defer ch.Close()
				for req := range reqs {
					handle(ch, req)
				}
			}()
		}
	}()
}

// testShell opens one terminal on a private test connection.
func testShell(t *testing.T, client net.Conn) *sshTerm {
	t.Helper()
	term, _, err := sshDial(t.Context(), &fakeLink{conn: client}, "local", "", credForm{method: methodPassword, user: "test"}, true, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = term.Close() })
	return term
}

// TestSSHShellStartup checks silence after authentication and explicit cancellation.
func TestSSHShellStartup(t *testing.T) {
	old := sshTimeout
	defer func() { sshTimeout = old }()
	sshTimeout = 400 * time.Millisecond
	for _, cancelDial := range []bool{false, true} {
		client, server := connPair(t)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
			if req.Type == "shell" {
				if cancelDial {
					cancel()
				}
				return
			}
			_ = req.Reply(true, nil)
		})
		_, _, err := sshDial(ctx, &fakeLink{conn: client}, "local", "", credForm{method: methodPassword, user: "test"}, true, "", "")
		want := errNoAnswer
		if cancelDial {
			want = context.Canceled
		}
		if !errors.Is(err, want) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Errorf("cancel=%v: shell startup returned %v, want %v before outer deadline", cancelDial, err, want)
		}
		cancel()
	}
}

// pausedTunnel lets the shell start normally, then blocks writes until the tunnel closes.
type pausedTunnel struct {
	net.Conn
	paused atomic.Bool
	closed chan struct{}
	once   sync.Once
}

// Write models an unresponsive transport after sign-in.
func (c *pausedTunnel) Write(b []byte) (int, error) {
	if c.paused.Load() {
		<-c.closed
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

// Close releases pending writes alongside the actual connection.
func (c *pausedTunnel) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// TestSSHCloseWithPausedWrites checks prompt and idempotent shutdown of a live shell.
func TestSSHCloseWithPausedWrites(t *testing.T) {
	client, server := connPair(t)
	localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) { _ = req.Reply(true, nil) })
	c := &pausedTunnel{Conn: client, closed: make(chan struct{})}
	term := testShell(t, c)
	defer c.Close()
	c.paused.Store(true)
	done := make(chan error, 1)
	go func() { done <- term.Close() }()
	select {
	case err := <-done:
		if err != nil || term.Close() != nil {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("shell close waited for a blocked channel write")
	}
}

// waitQuestion stops a transfer at its overwrite decision before changing either file.
func waitQuestion(t *testing.T, r *remoteFiles) {
	t.Helper()
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		if r.question() != nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing file conflict")
}

// putTestFile writes an in-memory SFTP fixture.
func putTestFile(t *testing.T, r *remoteFiles, name, data string) {
	t.Helper()
	f, err := r.sftp.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(f, data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// testListHook lets the loopback service delay a single metadata request.
type testListHook struct {
	sftp.FileLister
	before func(*sftp.Request) error
}

// Filelist delegates ordinary requests to the in-memory file store.
func (h testListHook) Filelist(req *sftp.Request) (sftp.ListerAt, error) {
	if err := h.before(req); err != nil {
		return nil, err
	}
	return h.FileLister.Filelist(req)
}

// serveFiles accepts shell and SFTP channels on one private SSH connection.
func serveFiles(t *testing.T, h sftp.Handlers) (*sshTerm, net.Conn) {
	t.Helper()
	client, server := connPair(t)
	localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		switch req.Type {
		case "subsystem":
			_ = sftp.NewRequestServer(ch, h).Serve()
			_ = ch.Close()
		case "shell":
			go func() { _, _ = io.Copy(ch, ch) }()
		}
	})
	return testShell(t, client), server
}

// TestSFTPOnTerminal moves the running tab while the peer is waiting for an overwrite answer.
func TestSFTPOnTerminal(t *testing.T) {
	term, server := serveFiles(t, sftp.InMemHandler())
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	if r.sftp == nil {
		t.Fatal("no SFTP")
	}
	a := demoApp(t)
	a.syncLater = true
	a.main = &viewerWindow{app: a, main: true}
	a.main.homeGroupLocked()
	s := &serviceTab{app: a, key: "local/ssh", service: serviceSSH, device: "local", phase: svcRunning}
	c := &sshClient{s: s, conn: term}
	c.opening.Do(func() {})
	c.files.Store(r)
	s.client = c
	a.services[s.key] = s
	a.main.add(s)
	data := bytes.Repeat([]byte{0, '\r', '\n', 0xff, 'z'}, 75001)
	dir := t.TempDir()
	file := filepath.Join(dir, "roundtrip.dat")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	putTestFile(t, r, "/roundtrip.dat", "older")
	r.upload([]string{file}, "/")
	waitQuestion(t, r)
	for _, window := range []*viewerWindow{{app: a}, a.main} {
		a.moveTab(s.key, window)
		if s.tabWindow() != window || s.running() != c || c.remote() != r || r.question() == nil {
			t.Fatal("moving the tab lost the shell or pending transfer")
		}
		if _, err := term.Write([]byte("echo")); err != nil {
			t.Fatal(err)
		}
		var echo [4]byte
		if _, err := io.ReadFull(term, echo[:]); err != nil || string(echo[:]) != "echo" {
			t.Fatalf("echo: %q %v", echo, err)
		}
	}
	settle(t, r, &fileAnswer{policy: policyReplace})
	down := t.TempDir()
	r.download([]string{"/roundtrip.dat"}, down)
	for _, x := range settle(t, r, nil) {
		if x.state != xferDone || x.done.Load() != int64(len(data)) {
			t.Fatalf("%s %s %d", x.state, x.err, x.done.Load())
		}
	}
	got, err := os.ReadFile(filepath.Join(down, "roundtrip.dat"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("round trip: %d bytes, %v", len(got), err)
	}
	_ = server.Close()
	if _, err := term.Read(make([]byte, 1)); err == nil {
		t.Fatal("no terminal EOF")
	}
}

// TestSFTPMetadataFailure checks that failed lookups do not masquerade as a taken name.
func TestSFTPMetadataFailure(t *testing.T) {
	h := sftp.InMemHandler()
	h.FileList = testListHook{h.FileList, func(req *sftp.Request) error {
		if req.Filepath == "/folder" {
			return os.ErrPermission
		}
		return nil
	}}
	term, _ := serveFiles(t, h)
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	if p, err := r.mkdir("/", "folder"); err == nil {
		t.Fatalf("created %s after failed lookup", p)
	}
}

// TestSFTPBlockedCancel cancels a stalled metadata request while the shell remains live.
func TestSFTPBlockedCancel(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	h := sftp.InMemHandler()
	h.FileList = testListHook{h.FileList, func(req *sftp.Request) error {
		if req.Filepath == "/slow" {
			close(entered)
			<-release
		}
		return nil
	}}
	term, _ := serveFiles(t, h)
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	putTestFile(t, r, "/next", "resumed")
	dir := t.TempDir()
	r.download([]string{"/slow", "/next"}, dir)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("missing metadata request")
	}
	r.list()[0].cancel()
	for until := time.Now().Add(time.Second); r.busy() > 0; {
		if time.Now().After(until) {
			t.Fatal("cancellation waits on remote stat")
		}
		time.Sleep(time.Millisecond)
	}
	if _, err := term.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var p [2]byte
	if _, err := io.ReadFull(term, p[:]); err != nil || string(p[:]) != "ok" {
		t.Fatal("lost shell on cancel")
	}
	wantFile(t, filepath.Join(dir, "next"), "resumed")
}

// TestSFTPChangedSize keeps a previous copy if the source shrinks while confirmation is open.
func TestSFTPChangedSize(t *testing.T) {
	for _, up := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload=%t", up), func(t *testing.T) {
			r := memFiles(t)
			dir := t.TempDir()
			file := filepath.Join(dir, "note")
			if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			putTestFile(t, r, "/note", "original")
			if up {
				r.upload([]string{file}, "/")
				waitQuestion(t, r)
				if err := os.Truncate(file, 2); err != nil {
					t.Fatal(err)
				}
			} else {
				r.download([]string{"/note"}, dir)
				waitQuestion(t, r)
				putTestFile(t, r, "/note", "or")
			}
			x := settle(t, r, &fileAnswer{policy: policyReplace})[0]
			if x.state != xferFailed {
				t.Errorf("shrinking source reported %s at %d/%d", x.state, x.done.Load(), x.size.Load())
			}
			if up {
				f, err := r.sftp.Open("/note")
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				b, err := io.ReadAll(f)
				if err != nil || string(b) != "original" {
					t.Fatalf("lost previous upload: %q, %v", b, err)
				}
			} else {
				wantFile(t, file, "original")
			}
		})
	}
}

// TestSFTPCanceledQueue checks canceled empty transfers and the next successful copy.
func TestSFTPCanceledQueue(t *testing.T) {
	r := memFiles(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gate"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gate", "empty", "next"} {
		putTestFile(t, r, "/"+name, "")
	}
	r.download([]string{"/gate", "/empty", "/next"}, dir)
	waitQuestion(t, r)
	xs := r.list()
	xs[1].cancel()
	settle(t, r, &fileAnswer{policy: policySkip})
	if _, err := os.Stat(filepath.Join(dir, "empty")); !os.IsNotExist(err) || xs[1].state != xferCanceled {
		t.Errorf("canceled empty download reached disk: %s, %v", xs[1].state, err)
	}
	wantFile(t, filepath.Join(dir, "next"), "")
}

// TestSFTPPartName leaves an unrelated file beside a successful download intact.
func TestSFTPPartName(t *testing.T) {
	r := memFiles(t)
	dir := t.TempDir()
	putTestFile(t, r, "/note", "new")
	at := filepath.Join(dir, "note")
	if err := os.WriteFile(at+partSuffix, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	r.download([]string{"/note"}, dir)
	settle(t, r, nil)
	wantFile(t, at, "new")
	wantFile(t, at+partSuffix, "mine")
}

// TestSFTPDisconnectConflict ends a pending decision and queued work even before the UI redraws.
func TestSFTPDisconnectConflict(t *testing.T) {
	term, peer := serveFiles(t, sftp.InMemHandler())
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	dir := t.TempDir()
	at := filepath.Join(dir, "note")
	if err := os.WriteFile(at, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	putTestFile(t, r, "/note", "new")
	r.download([]string{"/note", "/next"}, dir)
	waitQuestion(t, r)
	_ = peer.Close()
	for until := time.Now().Add(time.Second); r.busy() > 0; {
		if time.Now().After(until) {
			t.Fatal("overwrite question survived disconnect")
		}
		time.Sleep(time.Millisecond)
	}
	if r.question() != nil {
		t.Fatal("stale question")
	}
	for _, x := range r.list() {
		if x.state != xferCanceled {
			t.Fatalf("%s after disconnect: %s", x.name, x.state)
		}
	}
	wantFile(t, at, "previous")
}

// TestSCPBlockedCancel cancels during the initial response, before any file is opened.
func TestSCPBlockedCancel(t *testing.T) {
	client, server := connPair(t)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(req.Type != "subsystem", nil)
		if req.Type == "exec" {
			var ack [1]byte
			_, _ = io.ReadFull(ch, ack[:])
			close(entered)
			<-release
		}
	})
	term := testShell(t, client)
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	r.download([]string{"/slow"}, t.TempDir())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no SCP request")
	}
	r.list()[0].cancel()
	for until := time.Now().Add(time.Second); r.busy() > 0; {
		if time.Now().After(until) {
			t.Fatal("SCP cancellation waited on remote response")
		}
		time.Sleep(time.Millisecond)
	}
	if r.list()[0].state != xferCanceled {
		t.Fatal("SCP cancellation lost")
	}
}

// TestSCPRefusalEndsTransfer checks a refusal from a server still waiting for channel close.
func TestSCPRefusalEndsTransfer(t *testing.T) {
	client, server := connPair(t)
	localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(req.Type != "subsystem", nil)
		if req.Type == "exec" {
			_, _ = io.WriteString(ch, "\x01unavailable\n")
		}
	})
	term := testShell(t, client)
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	r.download([]string{"/missing"}, t.TempDir())
	for until := time.Now().Add(time.Second); r.busy() > 0; {
		if time.Now().After(until) {
			t.Fatal("SCP waited for exit after refusal")
		}
		time.Sleep(time.Millisecond)
	}
	if r.list()[0].state != xferFailed {
		t.Fatal("SCP refusal reported success")
	}
}

// TestSSHTerminalRemount uses an explicitly supplied offline library for two UI mounts.
func TestSSHTerminalRemount(t *testing.T) {
	if os.Getenv("MYGO_GHOSTTY_VT") == "" {
		t.Skip("requires a local libghostty-vt")
	}
	conn, peer := serveFiles(t, sftp.InMemHandler())
	term, err := terminal.New(terminal.Options{Conn: conn})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	s := &serviceTab{key: "remount", service: serviceSSH}
	c := &sshClient{s: s, term: term, conn: conn}
	for i, text := range []string{"first", "second"} {
		view := ui.NewTester(func() { c.view(s) }, float32(640+160*i), 400)
		view.Frame()
		view.Type(text)
		for until := time.Now().Add(2 * time.Second); !strings.Contains(term.Text(), text); {
			if time.Now().After(until) {
				view.Close()
				t.Fatalf("missing %s in %q", text, term.Text())
			}
			view.Frame()
			time.Sleep(time.Millisecond)
		}
		view.Close()
	}
	if !strings.Contains(term.Text(), "firstsecond") {
		t.Fatalf("lost previous output: %q", term.Text())
	}
	_ = peer.Close()
	select {
	case <-term.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("terminal still running after disconnect")
	}
}

// TestSCPDownloadCommit exercises actual SSH exec channels and the complete SCP handshake.
func TestSCPDownloadCommit(t *testing.T) {
	for _, kind := range []string{"ok", "short", "refused", "exit"} {
		t.Run(kind, func(t *testing.T) {
			client, server := connPair(t)
			localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
				_ = req.Reply(req.Type != "subsystem", nil)
				if req.Type != "exec" {
					return
				}
				defer ch.Close()
				var ack [1]byte
				_, _ = io.ReadFull(ch, ack[:])
				_, _ = io.WriteString(ch, "C0644 5 note\n")
				_, _ = io.ReadFull(ch, ack[:])
				if kind == "short" {
					_, _ = ch.Write([]byte("ab"))
					return
				}
				_, _ = ch.Write([]byte("a\x00b\nc"))
				if kind == "refused" {
					_, _ = io.WriteString(ch, "\x01read failed\n")
					return
				}
				_, _ = ch.Write([]byte{0})
				_, _ = io.ReadFull(ch, ack[:])
				var status uint32
				if kind == "exit" {
					status = 1
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
			})
			term := testShell(t, client)
			r := openRemoteFiles(term.client, false, func() {})
			defer r.close()
			dir := t.TempDir()
			at := filepath.Join(dir, "note")
			if err := os.WriteFile(at, []byte("previous"), 0600); err != nil {
				t.Fatal(err)
			}
			r.download([]string{"/note"}, dir)
			x := settle(t, r, &fileAnswer{policy: policyReplace})[0]
			if kind == "ok" {
				if x.state != xferDone || x.done.Load() != 5 {
					t.Fatalf("%s, %s", x.state, x.err)
				}
				wantFile(t, at, "a\x00b\nc")
			} else {
				if x.state != xferFailed {
					t.Fatalf("%s: %s", kind, x.state)
				}
				wantFile(t, at, "previous")
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
				t.Fatalf("partial files: %v %v", files, err)
			}
		})
	}
}

// TestSCPUploadBody checks a complete binary payload and a short input.
func TestSCPUploadBody(t *testing.T) {
	data := bytes.Repeat([]byte{'x', 0, '\n', 255}, 40001)
	client, server := connPair(t)
	got := make(chan []byte, 1)
	localSSH(t, server, func(ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(req.Type != "subsystem", nil)
		if req.Type != "exec" {
			return
		}
		defer ch.Close()
		reader := bufio.NewReader(ch)
		_, _ = ch.Write([]byte{0})
		head, err := reader.ReadString('\n')
		if err != nil || head != fmt.Sprintf("C0644 %d note\n", len(data)) {
			return
		}
		_, _ = ch.Write([]byte{0})
		body := make([]byte, len(data)+1)
		if _, err := io.ReadFull(reader, body); err != nil || body[len(data)] != 0 {
			return
		}
		got <- body[:len(data)]
		_, _ = ch.Write([]byte{0})
		_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	})
	term := testShell(t, client)
	r := openRemoteFiles(term.client, false, func() {})
	defer r.close()
	path := filepath.Join(t.TempDir(), "note")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	r.upload([]string{path}, "/")
	x := settle(t, r, nil)[0]
	if x.state != xferDone || x.done.Load() != int64(len(data)) || !bytes.Equal(<-got, data) {
		t.Fatalf("SCP upload: %s, %s, %d", x.state, x.err, x.done.Load())
	}
	for _, missing := range []int{0, 1} {
		var sent bytes.Buffer
		acks := bufio.NewReader(bytes.NewReader([]byte{0, 0, 0}))
		err := scpSend(&sent, acks, "note", int64(len(data)), bytes.NewReader(data[:len(data)-missing]))
		if missing == 1 && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("short input: %v", err)
		}
		if missing == 0 && (err != nil || !bytes.Equal(sent.Bytes(), append(append([]byte(fmt.Sprintf("C0644 %d note\n", len(data))), data...), 0))) {
			t.Fatalf("binary upload: %v", err)
		}
	}
}
