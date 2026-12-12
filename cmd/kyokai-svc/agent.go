package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/engine"
	helperpkg "github.com/YuanZhe-99/Kyokai/internal/helper"
)

// agentCmd is the session agent's life (doc/en-us/run-modes.md): on
// Windows started by the helper as SYSTEM in the console session, opening
// the helper's two pipes; on macOS started by launchd in the user's session
// (or at the login window), connecting to the helper's socket. It does the
// desktop's work until the helper goes.
//
//	kyokai-svc agent --down PIPE --up PIPE --helper-pid N   (Windows)
//	kyokai-svc agent --socket PATH                          (macOS)
//
// Side effects: on Windows its stderr, with the core's log lines and any
// crash trace, goes to the helper's logs\agent.log unless No logs is on
// (macOS: the agent sends its log lines to the helper, whose helper.log
// keeps them).
func agentCmd(args []string) error {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	down := fs.String("down", "", "the pipe the helper writes requests to (Windows)")
	up := fs.String("up", "", "the pipe the agent writes replies and video to (Windows)")
	helper := fs.Uint("helper-pid", 0, "the helper that started this agent (Windows)")
	socket := fs.String("socket", "", "the helper's socket for its agent (macOS)")
	fs.Parse(args)
	if runtime.GOOS == "windows" {
		engine.CrashLog(filepath.Join(helperpkg.StateDir, "logs", "agent.log"))
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	lib, err := core.Load(core.LibraryPath(filepath.Dir(exe)))
	if err != nil {
		return err
	}
	if *socket != "" {
		return lib.Call("agent.serve", map[string]any{"socket": *socket}, nil)
	}
	return lib.Call("agent.serve", map[string]any{"down": *down, "up": *up, "helper_pid": *helper}, nil)
}

// clipImageCmd reads a bounded base64 PNG from stdin and writes it to the
// current user's desktop clipboard through the core library. Started on
// Windows by the SYSTEM session agent under the console user's non-elevated
// token so no privileged process ever decodes remote media.
func clipImageCmd() error {
	const maxClipInput = (4 << 20) + 64
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxClipInput+1))
	if err != nil {
		return err
	}
	if len(raw) > maxClipInput {
		return fmt.Errorf("clipboard image exceeds limit")
	}
	png := strings.TrimSpace(string(raw))
	if png == "" {
		return fmt.Errorf("empty clipboard image")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	lib, err := core.Load(core.LibraryPath(filepath.Dir(exe)))
	if err != nil {
		return err
	}
	return lib.Call("clipboard.set_image", map[string]any{"png": png}, nil)
}

// maxDisplayRequest bounds the display-mode request read from stdin.
const maxDisplayRequest = 4096

// displayModeCmd makes one macOS display configuration (a virtual display's
// mode, a mirroring) for the session agent or engine that started it, and
// exits: Core Graphics lists a virtual display's modes only to processes
// other than its maker, and a display its maker configured cannot be removed
// until the maker exits (doc/en-us/remote-desktop.md, "Displays").
//
//	kyokai-svc display-mode < request.json
//
// Inputs: the request as JSON on stdin (checked by the core).
// Side effects: changes the session's display configuration; writes the
// result as JSON to stdout.
func displayModeCmd() error {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxDisplayRequest+1))
	if err != nil {
		return err
	}
	if len(raw) > maxDisplayRequest || !json.Valid(raw) {
		return fmt.Errorf("bad display request")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	lib, err := core.Load(core.LibraryPath(filepath.Dir(exe)))
	if err != nil {
		return err
	}
	var out json.RawMessage
	if err := lib.Call("display.select", json.RawMessage(raw), &out); err != nil {
		return err
	}
	_, err = os.Stdout.Write(append(out, '\n'))
	return err
}
