package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/engine"
	helperpkg "github.com/YuanZhe-99/Kyokai/internal/helper"
	"github.com/YuanZhe-99/MyGo-Helper/sessionagent"
)

// agentCmd is the session agent's life (doc/en-us/run-modes.md): on
// Windows started by the helper as SYSTEM in the console session, opening
// the helper's two pipes; on Linux started by the user service, on macOS by launchd in the user's session
// (or at the login window), connecting to the helper's socket. It does the
// desktop's work until the helper goes.
//
//	kyokai-svc agent --down PIPE --up PIPE --helper-pid N   (Windows)
//	kyokai-svc agent --socket PATH                          (macOS and Linux)
//
// Side effects: on Windows its stderr, with the core's log lines and any
// crash trace, goes to the helper's logs\agent.log unless No logs is on
// (on Unix the agent sends its log lines to the connected helper).
func agentCmd(args []string) error {
	params, err := agentArgs(args)
	if err != nil {
		return err
	}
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
	return lib.Call("agent.serve", params, nil)
}

// agentArgs parses the session agent's native transport arguments before the core starts.
func agentArgs(args []string) (map[string]any, error) {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	down := fs.String("down", "", "the pipe the helper writes requests to (Windows)")
	up := fs.String("up", "", "the pipe the agent writes replies and video to (Windows)")
	helper := fs.Uint64("helper-pid", 0, "the helper that started this agent (Windows)")
	socket := fs.String("socket", "", "the helper's socket for its agent (macOS and Linux)")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 {
		return nil, fmt.Errorf("unexpected agent arguments")
	}
	b := sessionagent.Bridge{Down: *down, Up: *up, Socket: *socket, HelperPID: *helper}
	return b.Arguments(runtime.GOOS, "Kyokai", helperpkg.AgentSocket)
}

// clipImageCmd reads a bounded base64 PNG from stdin and writes it to the
// current user's desktop clipboard through the core library. Started on
// Windows by the SYSTEM session agent under the console user's non-elevated
// token so no privileged process ever decodes remote media.
func clipImageCmd() error {
	const maxClipInput = (4 << 20) + 64
	raw, err := sessionagent.ReadBounded(os.Stdin, maxClipInput)
	if err != nil {
		return err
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
	raw, err := sessionagent.ReadBounded(os.Stdin, maxDisplayRequest)
	if err != nil {
		return err
	}
	if !json.Valid(raw) {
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
