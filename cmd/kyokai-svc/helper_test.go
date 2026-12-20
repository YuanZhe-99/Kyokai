package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/helper"
)

// TestWatchSameInstall requires two unambiguous observations of one installation.
func TestWatchSameInstall(t *testing.T) {
	// macOS can put temporary folders under the /var alias. Model two
	// canonical install paths under one verified, existing parent.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b := helper.Settings{AppDir: filepath.Join(root, "a")}, helper.Settings{AppDir: filepath.Join(root, "b")}
	for _, dir := range []string{a.AppDir, b.AppDir} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var w appWatch
	if w.confirm(a, nil) || w.confirm(b, nil) {
		t.Fatal("mixed two different installation paths")
	}
	if w.confirm(b, os.ErrPermission) || w.confirm(b, nil) || w.confirm(helper.Settings{}, nil) || w.confirm(b, nil) {
		t.Fatal("incomplete evidence counted")
	}
	if !w.confirm(b, nil) {
		t.Fatal("two reliable checks did not confirm removal")
	}
	name := "kyokai-svc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	file := filepath.Join(b.AppDir, name)
	if err := os.WriteFile(file, []byte("reinstalled"), 0600); err != nil {
		t.Fatal(err)
	}
	if w.confirm(b, nil) {
		t.Fatal("ignored recovery")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if w.confirm(b, nil) {
		t.Fatal("reused the old observation")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stopped := make(chan struct{})
	go func() { watchApp(ctx, nil); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("cancelled watcher still running")
	}
}

// TestAgentInputBounds exercises stdin rejection before any clipboard or display operation.
func TestAgentInputBounds(t *testing.T) {
	for _, c := range []struct {
		run  func() error
		size int
	}{{clipImageCmd, (4 << 20) + 65}, {displayModeCmd, maxDisplayRequest + 1}} {
		in, err := os.CreateTemp(t.TempDir(), "input")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.Write(bytes.Repeat([]byte{'x'}, c.size)); err != nil {
			t.Fatal(err)
		}
		if _, err := in.Seek(0, 0); err != nil {
			t.Fatal(err)
		}
		prev := os.Stdin
		os.Stdin = in
		err = c.run()
		os.Stdin = prev
		in.Close()
		if err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("input of %d bytes: %v", c.size, err)
		}
	}
}

// TestAgentTransport refuses a mismatched pipe pair, out-of-range PID, or unregistered socket.
func TestAgentTransport(t *testing.T) {
	const base = `\\.\pipe\Kyokai.agent.`
	for _, args := range [][]string{nil, {"--socket", "relative"}, {"--socket", helper.AgentSocket, "--helper-pid", "1"}, {"--down", base + "aa.down", "--up", base + "ab.up", "--helper-pid", "1"}, {"--down", base + "aa.down", "--up", base + "aa.up", "--helper-pid", "4294967296"}} {
		if _, err := agentArgs(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	args := []string{"--socket", helper.AgentSocket}
	if runtime.GOOS == "windows" {
		args = []string{"--down", base + "abc0.down", "--up", base + "abc0.up", "--helper-pid", "17"}
	}
	if _, err := agentArgs(args); err != nil {
		t.Fatal(err)
	}
}
