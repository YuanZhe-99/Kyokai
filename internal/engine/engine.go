// Package engine is the host of the Rust core in its own process
// (`kyokai-svc run`): it starts the core, serves the local API and stops
// with its lifeline (doc/en-us/architecture.md). In No privileges mode it is
// a user-level child of the GUI and lives exactly as long as the GUI.
package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/cores"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// Options configure Run.
type Options struct {
	// Version is the product version passed to the core.
	Version string
	// Socket is the local API socket path.
	Socket string
	// StateDir holds the core's secrets and identity (DefaultStateDir).
	StateDir string
	// Profile separates a development instance (KYOKAI_PROFILE).
	Profile string
	// CoreLib is the absolute path of the core library.
	CoreLib string
	// ParentPID, when non-zero, stops the engine once that process is gone
	// (Windows, where a pipe cannot be handed to a child).
	ParentPID int
	// Lifeline, when set, stops the engine at its EOF (macOS): the GUI holds
	// the write end and it closes when the GUI exits, even by a crash.
	Lifeline *os.File
	// Logf receives diagnostics; nil discards them. Never a secret.
	Logf func(format string, args ...any)
	// Helper, when set, runs the engine as the privileged helper: its
	// socket is open to every local user and this authorizer decides who
	// is served (the operator and the kyokai group).
	Helper *localapi.Authorizer
	// Update installs the signed bundle of the app folder recorded at install
	// into the helper and restarts it (helper.update; a folder the request
	// names must be that one); nil outside the helper.
	Update func(from string) error
	// Remove removes the helper itself, its identity included, once the
	// store has moved out (helper.remove); nil outside the helper.
	Remove func() error
	// AgentSocket is where the helper's session agent connects (macOS,
	// where launchd starts the agent); empty elsewhere.
	AgentSocket string
	// MasterKey, set on Android, is the base64 32-byte key wrapped by the
	// Android Keystore; empty keeps secrets in memory only.
	MasterKey string
	// CacheDir, set on Android, is the app's cache folder where received
	// clipboard files are written.
	CacheDir string
	// Decoders, set on Android, are the MediaCodec video codecs ("hevc",
	// "h264") this device decodes.
	Decoders []string
	// DefaultName, when non-empty, sets the device's friendly name on first
	// start while none is chosen yet.
	DefaultName string
	// ControllerOnly keeps host.serve at "none" (Android, which is only a
	// controller).
	ControllerOnly bool
}

// DefaultStateDir is %APPDATA%\Kyokai on Windows,
// ~/Library/Application Support/Kyokai on macOS, ~/.config/Kyokai on Linux,
// and ${filesDir}/kyokai on Android (preserving Kyokai-Mobile's path); a
// profile gets its own "Kyokai-<profile>" ("kyokai-<profile>" on Android)
// folder.
func DefaultStateDir(profile string) (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	name := "Kyokai"
	if filepath.Base(base) == "files" && strings.Contains(base, "com.yuanzhe.kyokai") {
		// Android sets XDG_CONFIG_HOME to context.filesDir: keep
		// Kyokai-Mobile's lowercase "kyokai" directory across upgrades.
		if _, err := os.Stat(filepath.Join(base, "Kyokai")); err != nil {
			name = "kyokai"
		}
	}
	if profile != "" {
		name += "-" + profile
	}
	return filepath.Join(base, name), nil
}

// Run starts the core and serves the local API until ctx ends, the
// lifeline or parent goes away, or a client asks for shutdown.
// Side effects: loads the core library, creates the state directory and
// the socket; stops the core (dropping its in-memory secrets) on return.
func Run(ctx context.Context, opts Options) error {
	return run(ctx, opts, startCore)
}

// run serves one engine with the platform's credential provider.
// Notes: isolated tests supply throwaway keys without calling the machine's credential store.
func run(ctx context.Context, opts Options, startCore func(context.Context, *core.Lib, core.Config) (core.Status, error)) error {
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	// The socket first: a second engine stops here without touching the
	// identity.
	authz := localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()}
	listen := localapi.ListenOptions{Path: opts.Socket, Mode: 0o600}
	runMode := "user"
	if opts.Helper != nil {
		authz, listen.Mode, runMode = *opts.Helper, 0o666, "helper"
	}
	ln, err := localapi.ListenWith(listen)
	if err != nil {
		return err
	}
	// Closing the listener removes its own socket file, never a newer one.
	defer ln.Close()
	lib, err := core.Load(opts.CoreLib)
	if err != nil {
		ln.Close()
		return err
	}
	androidhost.RegisterNetworkBridge()
	var localNodeIDHex string
	if nid, nerr := nodeid.LocalNodeID(); nerr == nil {
		localNodeIDHex = nid.Hex()
	} else {
		logf("local MyGo NodeID unavailable (falling back to legacy ID): %v", nerr)
	}
	cfg := core.Config{
		Version: opts.Version, StateDir: opts.StateDir, Profile: opts.Profile, NodeID: localNodeIDHex,
		MasterKey: opts.MasterKey, CacheDir: opts.CacheDir, Hardware: hardware(),
	}
	if opts.Helper != nil {
		// The helper starts its own copy of kyokai-svc as the session agent
		// (Windows), or a launchd or systemd agent connects to its socket.
		exe, err := os.Executable()
		if err != nil {
			ln.Close()
			return err
		}
		cfg.Agent = exe
		if opts.AgentSocket != "" {
			cfg.Agent = opts.AgentSocket
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var started atomic.Bool
	var activeAssistant *assistantManager
	defer func() {
		if activeAssistant != nil {
			activeAssistant.Close()
		}
		if started.Load() {
			lib.Stop()
		}
	}()
	// start starts the core and makes the engine's handler.
	start := func() (*handler, error) {
		st, err := startCore(ctx, lib, cfg)
		if err != nil {
			return nil, fmt.Errorf("start core: %w", err)
		}
		started.Store(true)
		logf("engine %s started: device %s, secrets %s", opts.Version, st.DeviceID, st.Persistence)
		if len(opts.Decoders) > 0 {
			_ = lib.Call("android.decoders", map[string]any{"decode": opts.Decoders}, nil)
		}
		if opts.DefaultName != "" && st.Name == "" {
			_ = lib.Call("device.set_name", map[string]any{"name": opts.DefaultName}, nil)
		}
		h := &handler{
			lib: lib, stop: cancel, started: time.Now(), sessions: map[chan localapi.Response]bool{}, poke: make(chan struct{}, 1),
			runMode: runMode, stateDir: opts.StateDir, update: opts.Update, remove: opts.Remove, controllerOnly: opts.ControllerOnly,
			nodeID: localNodeIDHex, logf: logf,
			resolveNodeID: func() (string, error) {
				nid, nerr := androidhost.RefreshLocalNodeID()
				if nerr != nil {
					return "", nerr
				}
				return nid.Hex(), nil
			},
			setCoreNodeID: func(nodeID string) error {
				return lib.Call("device.set_node_id", map[string]string{"node_id": nodeID}, nil)
			},
		}
		legacyID := st.LegacyDeviceID
		if legacyID == "" && len(st.DeviceID) == 9 {
			legacyID = st.DeviceID
		}
		h.legacyID = legacyID
		h.assistant = newAssistantManager(assistantConfig{
			StateDir:       opts.StateDir,
			RunMode:        runMode,
			ControllerOnly: opts.ControllerOnly,
			NodeID:         localNodeIDHex,
			LegacyID:       legacyID,
			DisplayName:    st.Name,
			CallCore:       lib.Call,
			OnConnect:      h.reconcileNodeID,
			OnChange:       h.changed,
			Logf:           logf,
		})
		if runMode == "helper" {
			var m struct {
				Background bool `json:"background"`
			}
			_, _ = fsutil.ReadJSON(filepath.Join(opts.StateDir, "mode.json"), &m)
			h.background = m.Background
		}
		h.protected.Store(st.Protected)
		return h, nil
	}
	activate := func(h *handler) {
		activeAssistant = h.assistant
		_, _ = h.status() // refresh protected mode after importing a store
		h.updateServe()
		h.assistant.Start(ctx)
		h.watchAndroidNodeID(ctx)
		h.watchAndroidForeground(ctx)
		h.scheduleNodeIDReconcile(ctx, nodeIDReconcileDelay)
		go h.publish(ctx)
	}
	switch {
	case opts.Lifeline != nil:
		go func() {
			_, _ = io.Copy(io.Discard, opts.Lifeline)
			logf("lifeline closed: stopping")
			cancel()
		}()
	case opts.ParentPID != 0:
		go func() {
			watchParent(ctx, opts.ParentPID)
			if ctx.Err() == nil {
				logf("parent %d is gone: stopping", opts.ParentPID)
				cancel()
			}
		}()
	}

	// An engine whose store moved to the other run mode makes no identity
	// of its own: it waits, parked, until a store comes back or the person
	// starts over (doc/en-us/run-modes.md, "Switching").
	to, err := movedTo(opts.StateDir)
	if err != nil {
		return err
	}
	if to != "" {
		logf("engine %s parked: its store moved to the %s engine", opts.Version, to)
		p := &parked{moved: to, runMode: runMode, stateDir: opts.StateDir, version: opts.Version, started: time.Now(), stop: cancel, start: start, activate: activate, remove: opts.Remove, update: opts.Update}
		return localapi.ServeWith(ctx, ln, p, authz)
	}
	h, err := start()
	if err != nil {
		ln.Close()
		return err
	}
	activate(h)
	return localapi.ServeWith(ctx, ln, h, authz)
}

// protectedAllows are the requests served in protected mode: the status,
// what keeps the host user in charge of sessions (confirm, disconnect),
// what the GUI sends on its own as it attaches, quitting, and turning the
// mode off. Everything else is refused, ctl included.
var protectedAllows = map[localapi.RequestType]bool{
	localapi.RequestStatus: true, localapi.RequestProtect: true, localapi.RequestShutdown: true, localapi.RequestCloseControllers: true,
	localapi.RequestDecide: true, localapi.RequestClose: true,
	localapi.RequestCaptureShow: true, localapi.RequestInputKyokai: true, localapi.RequestKyokaiShown: true, localapi.RequestSoundSource: true, localapi.RequestLogs: true,
	localapi.RequestPermission: true, localapi.RequestAgentRestart: true, localapi.RequestHelperUpdate: true,
	localapi.RequestClipboardMine: true,
}

// refuseTier applies the protocol's scope table to direct calls as well.
// Returns: the refusal, and whether req was refused.
func refuseTier(ctx context.Context, req localapi.Request) (localapi.Response, bool) {
	if !localapi.AllowsRequest(ctx, req.Type) {
		return localapi.Fail(localapi.CodeInvalid, "only this computer's owner may do this"), true
	}
	return localapi.Response{}, false
}

// handler answers the local API from the core.
type handler struct {
	lib     *core.Lib
	stop    context.CancelFunc
	started time.Time
	// runMode is "user" or "helper", for the status.
	runMode string
	// stateDir keeps the helper's mode (mode.json).
	stateDir string
	// background: the helper serves from boot, not only with a GUI.
	background bool
	// controllerOnly keeps host.serve at "none" (Android).
	controllerOnly bool
	// nodeID is this device's deterministic 16-hex MyGo NodeID (guarded by mu).
	nodeID string
	// legacyID is this device's 9-digit Ed25519 legacy Kyokai 1.5 ID.
	legacyID string
	// logf receives non-secret engine diagnostics.
	logf func(format string, args ...any)
	// resolveNodeID resolves the canonical 16-hex local MyGo NodeID (injectable
	// for tests; defaults to nodeid.LocalNodeID).
	resolveNodeID func() (string, error)
	// setCoreNodeID hot-updates the live NodeID inside kyokai-core via RPC
	// ("device.set_node_id"; injectable for tests).
	setCoreNodeID func(nodeID string) error
	// nodeIDMu serializes live NodeID hot-reconciliation without holding mu
	// across Android consensus IPC or core RPC calls.
	nodeIDMu sync.Mutex
	// assistant manages EasyTier MyGo App Network Assistant IPC, arbitration, and proxying.
	assistant *assistantManager
	// served is what the core was last told to serve.
	served string
	// update is Options.Update.
	update func(from string) error
	// remove retires an installed helper. It is nil in user mode.
	remove func() error

	// protected: protected mode is on (protectedAllows), as the core's
	// status said last.
	protected atomic.Bool
	// streams and videos count the open streams (Media).
	streams, videos atomic.Int32

	// poke asks the status producer (publish) for a new status soon.
	poke chan struct{}

	mu sync.Mutex
	// sessions are the attached sessions' mailboxes, each holding the
	// newest status frame it has not sent yet; true while the session still
	// waits for its first frame.
	sessions        map[chan localapi.Response]bool
	hiddenSessions  int
	pendingRequests bool
	liveHosts       bool
	serveMu         sync.Mutex
	// liveControllers tracks whether any controller session is currently active.
	liveControllers bool
	// last is the status frame sent last, encoded.
	last []byte
}

// Handle answers one request: the caller's tier (refuseTier) and protected
// mode (protectedAllows) are checked first, then the core is asked.
func (h *handler) Handle(ctx context.Context, req localapi.Request) localapi.Response {
	if resp, refused := refuseTier(ctx, req); refused {
		return resp
	}
	if h.protected.Load() && !protectedAllows[req.Type] {
		return localapi.Fail(localapi.CodeInvalid, "protected mode is on: turn it off with the permanent password first")
	}
	if resp, ok := h.services(req); ok {
		return resp
	}
	switch req.Type {
	case localapi.RequestProtect:
		if req.Protect == nil {
			return localapi.Fail(localapi.CodeInvalid, "protected-mode choice missing")
		}
		resp := h.command("protect.set", map[string]any{"on": req.Protect.On, "password": req.Protect.Password})
		if resp.OK {
			h.protected.Store(req.Protect.On)
		}
		return resp
	case localapi.RequestStatus:
		st, err := h.status()
		if err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		return localapi.Response{OK: true, Status: st}
	case localapi.RequestPasswordReveal:
		var pw struct{ Temporary string }
		if err := h.lib.Call("password.reveal", nil, &pw); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		return localapi.Response{OK: true, Password: pw.Temporary}
	case localapi.RequestPasswordRegenerate:
		if err := h.lib.Call("password.regenerate", nil, nil); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		h.changed()
		return localapi.Response{OK: true}
	case localapi.RequestNetworkSet:
		if req.Network == nil {
			return localapi.Fail(localapi.CodeInvalid, "network settings missing")
		}
		var ns localapi.NetworkSettings
		if err := h.lib.Call("network.set", req.Network, &ns); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		h.assistant.NotifyProfilesChanged()
		h.changed()
		return localapi.Response{OK: true, Network: &ns}
	case localapi.RequestNetworkGet, localapi.RequestNetworkProfiles:
		var nets localapi.NetworkProfiles
		if err := h.lib.Call("network.profiles", nil, &nets); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		h.assistant.AnnotateProfiles(&nets)
		if req.Type == localapi.RequestNetworkGet {
			return localapi.Response{OK: true, Network: firstNetwork(nets)}
		}
		return localapi.Response{OK: true, Networks: &nets}
	case localapi.RequestNetworkAssistant:
		if req.Assistant == nil {
			return localapi.Fail(localapi.CodeInvalid, "assistant settings missing")
		}
		if h.assistant == nil {
			return localapi.Fail(localapi.CodeInternal, "assistant manager unavailable")
		}
		st, err := h.assistant.Configure(*req.Assistant)
		if err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, Assistant: st}
	case localapi.RequestAssistantStatus:
		if h.assistant == nil {
			return localapi.Response{OK: true, Assistant: &localapi.AssistantStatus{}}
		}
		return localapi.Response{OK: true, Assistant: h.assistant.Snapshot()}
	case localapi.RequestAssistantRefresh:
		if h.assistant == nil {
			return localapi.Response{OK: true, Assistant: &localapi.AssistantStatus{}}
		}
		return localapi.Response{OK: true, Assistant: h.assistant.RefreshDiscovery(ctx)}
	case localapi.RequestNetworkProfileSet:
		if req.Profile == nil {
			return localapi.Fail(localapi.CodeInvalid, "network missing")
		}
		return h.networks("network.profile.set", req.Profile)
	case localapi.RequestNetworkProfileRemove:
		if req.Profile == nil || req.Profile.ID == "" {
			return localapi.Fail(localapi.CodeInvalid, "network missing")
		}
		return h.networks("network.profile.remove", map[string]string{"id": req.Profile.ID})
	case localapi.RequestNetworkRestart:
		if req.Profile == nil || req.Profile.ID == "" {
			return localapi.Fail(localapi.CodeInvalid, "network missing")
		}
		return h.networks("network.restart", map[string]string{"id": req.Profile.ID})
	case localapi.RequestNetworkDirect:
		if req.Direct == nil {
			return localapi.Fail(localapi.CodeInvalid, "direct choice missing")
		}
		return h.networks("network.direct", map[string]bool{"direct": *req.Direct})
	case localapi.RequestNetworkLatencyFirst:
		if req.LatencyFirst == nil {
			return localapi.Fail(localapi.CodeInvalid, "latency choice missing")
		}
		return h.networks("network.latency_first", map[string]bool{"latency_first": *req.LatencyFirst})
	case localapi.RequestNetworkTransport:
		if req.Transport == nil {
			return localapi.Fail(localapi.CodeInvalid, "transport choice missing")
		}
		return h.networks("network.transport", map[string]string{"transport": *req.Transport})
	case localapi.RequestNetworkUDPFEC:
		if req.UDPFEC == nil {
			return localapi.Fail(localapi.CodeInvalid, "udp_fec choice missing")
		}
		return h.networks("network.udp_fec", map[string]string{"udp_fec": *req.UDPFEC})
	case localapi.RequestNetworkBackend:
		if req.EasyTier == nil {
			return localapi.Fail(localapi.CodeInvalid, "backend missing")
		}
		var tag any // null: Kyokai Network
		if *req.EasyTier != "" {
			tag = *req.EasyTier
		}
		return h.networks("network.backend", map[string]any{"easytier": tag})
	case localapi.RequestCores:
		out := localapi.Cores{Installed: cores.Installed(h.stateDir)}
		releases, err := cores.Releases(ctx)
		if err != nil {
			out.Error = err.Error()
		}
		for _, r := range releases {
			out.Releases = append(out.Releases, localapi.CoreRelease{Tag: r.Tag, Prerelease: r.Pre})
		}
		return localapi.Response{OK: true, Cores: &out}
	case localapi.RequestCoreInstall:
		releases, err := cores.Releases(ctx)
		if err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		i := slices.IndexFunc(releases, func(r cores.Release) bool { return r.Tag == req.Tag })
		if i < 0 {
			return localapi.Fail(localapi.CodeInvalid, "EasyTier %s cannot be downloaded for this computer", req.Tag)
		}
		if err := cores.Install(ctx, h.stateDir, releases[i]); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		return localapi.Response{OK: true, Cores: &localapi.Cores{Installed: cores.Installed(h.stateDir)}}
	case localapi.RequestNameSet:
		if req.Name == nil && req.PublishName == nil {
			return localapi.Fail(localapi.CodeInvalid, "name missing")
		}
		params := map[string]any{}
		if req.Name != nil {
			params["name"] = *req.Name
		}
		if req.PublishName != nil {
			params["publish"] = *req.PublishName
		}
		return h.command("device.set_name", params)
	case localapi.RequestAgentRestart:
		return h.command("agent.restart", nil)
	case localapi.RequestStartOver:
		return h.command("store.start_over", nil)
	case localapi.RequestAccessSettings:
		if req.PasswordMode == "" && req.WithoutAsking == nil && req.RequirePQ == nil && req.ByAddress == nil && req.ServicePorts == nil && req.Nanokvm == nil {
			return localapi.Fail(localapi.CodeInvalid, "nothing to change")
		}
		params := map[string]any{}
		if req.PasswordMode != "" {
			params["password_mode"] = req.PasswordMode
		}
		if req.WithoutAsking != nil {
			params["without_asking"] = *req.WithoutAsking
		}
		if req.RequirePQ != nil {
			params["require_pq"] = *req.RequirePQ
		}
		if req.ByAddress != nil {
			ranges := req.ByAddress.Ranges
			if ranges == nil {
				ranges = []string{}
			}
			announced := strings.TrimSpace(req.ByAddress.Announced)
			if announced != "" {
				clean, err := sanitizeAnnouncedAddress(announced)
				if err != nil {
					return localapi.Fail(localapi.CodeInvalid, "%v", err)
				}
				announced = clean
			}
			params["by_address"] = map[string]any{
				"on":        req.ByAddress.On,
				"ranges":    ranges,
				"announced": announced,
			}
		}
		if p := req.ServicePorts; p != nil {
			ports := map[string]int{}
			for name, port := range map[string]int{"ssh": p.SSH, "rdp": p.RDP, "vnc": p.VNC} {
				if port < 0 || port > 65535 {
					return localapi.Fail(localapi.CodeInvalid, "a port is between 1 and 65535")
				}
				if port != 0 {
					ports[name] = port
				}
			}
			params["service_ports"] = ports
		}
		if req.Nanokvm != nil {
			params["nanokvm"] = req.Nanokvm
		}
		resp := h.command("access.settings", params)
		if resp.OK && req.ByAddress != nil {
			h.assistant.NotifyDirectEndpointsChanged()
		}
		return resp
	case localapi.RequestPermission:
		if req.Permission == "" {
			return localapi.Fail(localapi.CodeInvalid, "permission missing")
		}
		return h.command("permission.request", map[string]string{"name": req.Permission})
	case localapi.RequestLogs:
		if req.LogsOff == nil {
			return localapi.Fail(localapi.CodeInvalid, "logs choice missing")
		}
		// The helper's session agent keeps its own log (Windows): when the
		// choice changes it starts again (its supervisor restarts it), and
		// the new one follows the choice. Every GUI that attaches sends its
		// settings again; restarting the agent then ended every stream it
		// carried.
		changed := LogsOff(h.stateDir) != *req.LogsOff
		if err := SetLogsOff(h.stateDir, *req.LogsOff); err != nil {
			return localapi.Fail(localapi.CodeInternal, "logs: %v", err)
		}
		if changed {
			_ = h.lib.Call("agent.restart", nil, nil)
		}
		return h.command("access.history", map[string]bool{"keep": !*req.LogsOff})
	case localapi.RequestLogsRead:
		// The helper's logs need administrator rights to open: its
		// operator reads them here; the kyokai group does not.
		return localapi.Response{OK: true, Document: ReadLogs(h.stateDir)}
	case localapi.RequestCaptureShow:
		if req.Show == nil {
			return localapi.Fail(localapi.CodeInvalid, "show missing")
		}
		return h.command("capture.show", map[string]bool{"show": *req.Show})
	case localapi.RequestInputKyokai:
		if req.KyokaiInput == nil {
			return localapi.Fail(localapi.CodeInvalid, "allow missing")
		}
		return h.command("input.kyokai", map[string]bool{"allow": *req.KyokaiInput})
	case localapi.RequestKyokaiShown:
		if req.Shown == nil {
			return localapi.Fail(localapi.CodeInvalid, "shown missing")
		}
		return h.command("kyokai.shown", map[string]bool{"shown": *req.Shown})
	case localapi.RequestSoundSource:
		if req.SoundSource == nil {
			return localapi.Fail(localapi.CodeInvalid, "source missing")
		}
		return h.command("sound.source", map[string]string{"source": *req.SoundSource})
	case localapi.RequestNanokvmDevices:
		var devices localapi.NanokvmDevices
		if err := h.lib.Call("nanokvm.devices", nil, &devices); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, NanokvmDevices: &devices}
	case localapi.RequestSoundDevices:
		var devices []localapi.SoundDevice
		if err := h.lib.Call("sound.devices", nil, &devices); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, SoundDevices: devices}
	case localapi.RequestPasswordGrants:
		if req.Grants == nil {
			return localapi.Fail(localapi.CodeInvalid, "permissions missing")
		}
		return h.command("access.password_grants", map[string][]string{"grants": append([]string{}, *req.Grants...)})
	case localapi.RequestBackground:
		if h.runMode != "helper" || req.Background == nil {
			return localapi.Fail(localapi.CodeInvalid, "only the helper has a background mode")
		}
		if err := fsutil.WriteJSON(filepath.Join(h.stateDir, "mode.json"), map[string]bool{"background": *req.Background}); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		h.mu.Lock()
		h.background = *req.Background
		h.mu.Unlock()
		h.updateServe()
		h.changed()
		return localapi.Response{OK: true}
	case localapi.RequestPermanentSet:
		if req.Permanent == nil {
			return localapi.Fail(localapi.CodeInvalid, "permanent password missing")
		}
		return h.command("password.set_permanent", req.Permanent)
	case localapi.RequestConnect:
		if req.Connect == nil {
			return localapi.Fail(localapi.CodeInvalid, "connect request missing")
		}
		connReq := *req.Connect
		connReq.DeviceID = localapi.NormalizeDeviceID(connReq.DeviceID)
		if connReq.Address != "" {
			cleanAddr, err := sanitizeDirectAddress(ctx, connReq.Address, h.assistant.HubDNSAddr(), true)
			if err != nil {
				return localapi.Fail(localapi.CodeInvalid, "%v", err)
			}
			connReq.Address = cleanAddr
		}
		if connReq.DeviceID != "" {
			h.assistant.ResolveAndSync(ctx, connReq.DeviceID)
		}
		var out struct{ ID uint64 }
		if err := h.lib.Call("session.connect", &connReq, &out); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		h.changed()
		return localapi.Response{OK: true, ID: out.ID}
	case localapi.RequestIdentify:
		if req.Address == "" {
			return localapi.Fail(localapi.CodeInvalid, "address missing")
		}
		cleanAddr, err := sanitizeDirectAddress(ctx, req.Address, h.assistant.HubDNSAddr(), true)
		if err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		var out struct {
			DeviceID string `json:"device_id"`
			Failure  string `json:"failure"`
		}
		if err := h.lib.Call("session.identify", map[string]string{"address": cleanAddr}, &out); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, DeviceID: out.DeviceID, Failure: out.Failure}
	case localapi.RequestDeviceRemove:
		if req.DeviceID == "" {
			return localapi.Fail(localapi.CodeInvalid, "device ID missing")
		}
		resp := h.command("device.remove", map[string]string{"device_id": localapi.NormalizeDeviceID(req.DeviceID)})
		h.changed()
		return resp
	case localapi.RequestClose:
		return h.command("session.close", map[string]uint64{"id": req.ID})
	case localapi.RequestForgetPassword:
		if req.DeviceID == "" {
			return localapi.Fail(localapi.CodeInvalid, "device ID missing")
		}
		return h.command("password.forget_saved", map[string]string{"device_id": localapi.NormalizeDeviceID(req.DeviceID)})
	case localapi.RequestDecide:
		if req.Decide == nil {
			return localapi.Fail(localapi.CodeInvalid, "decision missing")
		}
		return h.command("request.decide", req.Decide)
	case localapi.RequestTrustedList:
		var list []localapi.TrustedDevice
		if err := h.lib.Call("trusted.list", nil, &list); err != nil {
			return localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		return localapi.Response{OK: true, Trusted: list}
	case localapi.RequestTrustedRemove:
		return h.command("trusted.remove", map[string]string{"key": req.Key})
	case localapi.RequestIdentityExport:
		if req.Backup == nil {
			return localapi.Fail(localapi.CodeInvalid, "passphrase missing")
		}
		var out struct{ Document string }
		if err := h.lib.Call("identity.export", map[string]string{"passphrase": req.Backup.Passphrase}, &out); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, Document: out.Document}
	case localapi.RequestIdentityImport:
		if req.Backup == nil {
			return localapi.Fail(localapi.CodeInvalid, "backup missing")
		}
		return h.command("identity.import", req.Backup)
	case localapi.RequestIdentityReset:
		return h.command("identity.reset", nil)
	case localapi.RequestHelperUpdate:
		// The helper reads the app folder it was installed from; From, when
		// given, must name that folder (helper.SelfUpdate).
		if h.update == nil {
			return localapi.Fail(localapi.CodeInvalid, "only the helper updates itself")
		}
		if err := h.update(req.From); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true}
	case localapi.RequestHelperRemove:
		if h.remove == nil {
			return localapi.Fail(localapi.CodeInvalid, "this helper cannot remove itself")
		}
		if err := h.remove(); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true}
	case localapi.RequestCloseControllers:
		return h.command("sessions.close_controllers", nil)
	case localapi.RequestStoreExport:
		if req.Backup == nil {
			return localapi.Fail(localapi.CodeInvalid, "passphrase missing")
		}
		var out struct{ Document string }
		if err := h.lib.Call("store.export", map[string]string{"passphrase": req.Backup.Passphrase}, &out); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true, Document: out.Document}
	case localapi.RequestStoreImport:
		if req.Backup == nil {
			return localapi.Fail(localapi.CodeInvalid, "store missing")
		}
		return h.command("store.import", map[string]any{"document": req.Backup.Document, "passphrase": req.Backup.Passphrase, "replace": req.Replace})
	case localapi.RequestStoreClear:
		if req.MovedTo == h.runMode {
			return localapi.Fail(localapi.CodeInvalid, "the destination must be the other run mode")
		}
		params := map[string]string{"to": req.MovedTo}
		if req.DeviceID != "" {
			params["device_id"] = req.DeviceID
		}
		if req.Fingerprint != "" {
			params["fingerprint"] = req.Fingerprint
		}
		if err := h.lib.Call("store.clear", params, nil); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		// This engine no longer holds the identity: it stops.
		h.stop()
		return localapi.Response{OK: true}
	case localapi.RequestHostForget:
		return h.command("host.forget", map[string]string{"device_id": localapi.NormalizeDeviceID(req.DeviceID)})
	case localapi.RequestLegacyAIClear:
		return h.command("ai.legacy.clear", nil)
	case localapi.RequestClipboardMine:
		if !isDigest(req.Digest) {
			return localapi.Fail(localapi.CodeInvalid, "digest is not a lowercase hex SHA-256")
		}
		// Changes nothing the status shows: no push.
		if err := h.lib.Call("clipboard.mine", map[string]string{"digest": req.Digest}, nil); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true}
	case localapi.RequestAndroidClipboard:
		params := map[string]any{}
		if req.ClipboardPNG != "" {
			params["png"] = req.ClipboardPNG
		} else if req.ClipboardText != nil {
			params["text"] = *req.ClipboardText
		} else {
			return localapi.Fail(localapi.CodeInvalid, "clipboard content missing")
		}
		if err := h.lib.Call("android.clipboard", params, nil); err != nil {
			return localapi.Fail(localapi.CodeInvalid, "%v", err)
		}
		return localapi.Response{OK: true}
	case localapi.RequestShutdown:
		h.stop()
		return localapi.Response{OK: true}
	}
	return localapi.Fail(localapi.CodeUnknown, "unknown request %q", req.Type)
}

// mediaPoll is how long one wait for a media packet lasts, so the pump
// notices a closed GUI connection soon.
const mediaPoll = 500 * time.Millisecond

// Limits of the streams one engine carries at once (an authorized client
// could otherwise open them until memory runs out), and of their packets.
const (
	// maxStreams bounds the media streams and tunnels open together;
	// maxVideoStreams the media streams among them, each with a buffer of
	// localapi.MaxPacket for the core's video.
	maxStreams      = 64
	maxVideoStreams = 16
	// videoInMax is the longest packet a client sends on a media stream: a
	// control message, which the session carries up to 4 MiB.
	videoInMax = 8 << 20
	// tunnelMax is the longest tunnel packet either way: the core gives a
	// session frame's bytes (under 64 KiB), the client pieces of 64 KiB.
	tunnelMax = 1 + 128<<10
)

// Media pumps a controller session's media between the core and the GUI:
// packets from the core (video) go to the GUI, packets from the GUI
// (control messages) go to the core, until either side ends. A tunnel's
// bytes go the same way (tunnel.open).
// Notes: refused in protected mode like any request protectedAllows does
// not name, and beyond maxStreams (maxVideoStreams for media).
func (h *handler) Media(ctx context.Context, req localapi.Request, open func() io.ReadWriter) localapi.Response {
	if h.protected.Load() && !protectedAllows[req.Type] {
		return localapi.Fail(localapi.CodeInvalid, "protected mode is on: turn it off with the permanent password first")
	}
	if h.streams.Add(1) > maxStreams {
		h.streams.Add(-1)
		return localapi.Fail(localapi.CodeInvalid, "too many streams are open")
	}
	defer h.streams.Add(-1)
	if req.Type == localapi.RequestTunnelOpen {
		return h.tunnel(ctx, req, open)
	}
	if h.videos.Add(1) > maxVideoStreams {
		h.videos.Add(-1)
		return localapi.Fail(localapi.CodeInvalid, "too many media streams are open")
	}
	defer h.videos.Add(-1)
	st, err := h.status()
	if err != nil {
		return localapi.Fail(localapi.CodeInternal, "%v", err)
	}
	live := slices.ContainsFunc(st.Sessions, func(s localapi.SessionInfo) bool {
		return s.ID == req.ID && s.Role == "controller" && (s.State == "connected" || s.State == "reconnecting")
	})
	if !live {
		return localapi.Fail(localapi.CodeInvalid, "no live session %d", req.ID)
	}
	h.pump(ctx, req.ID, open(), localapi.MaxPacket, videoInMax)
	return localapi.Response{OK: true}
}

// pump carries a controller session's packets between the core and a
// client until either ends: the core's (video, a tunnel's bytes) to the
// client, the client's (control messages, a tunnel's bytes) to the core.
// Inputs: out, the longest packet taken from the core (a longer one is
// dropped); in, the longest the client may send (a longer one ends it).
func (h *handler) pump(ctx context.Context, session uint64, rw io.ReadWriter, out, in int) {
	if ctx.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		var buf []byte
		for ctx.Err() == nil {
			p, err := localapi.ReadPacketLimit(rw, buf, in)
			if err != nil || ctx.Err() != nil {
				return
			}
			buf = p
			if errors.Is(h.lib.MediaWrite(session, p), core.ErrMediaEnded) {
				return
			}
		}
	}()
	buf := make([]byte, out)
	for ctx.Err() == nil {
		n, err := h.lib.MediaRead(session, buf, mediaPoll)
		switch {
		case errors.Is(err, core.ErrMediaTimeout), errors.Is(err, core.ErrMediaTooBig):
			continue
		case err != nil:
			return
		}
		if ctx.Err() != nil || localapi.WritePacket(rw, buf[:n]) != nil {
			return
		}
	}
}

// networks runs a core method that changes the networks kept and answers
// them; a refusal says why.
// Side effects: the attached sessions get the new status.
func (h *handler) networks(method string, params any) localapi.Response {
	var nets localapi.NetworkProfiles
	if err := h.lib.Call(method, params, &nets); err != nil {
		return localapi.Fail(localapi.CodeInvalid, "%v", err)
	}
	h.assistant.NotifyProfilesChanged()
	h.assistant.AnnotateProfiles(&nets)
	h.changed()
	return localapi.Response{OK: true, Networks: &nets}
}

// command runs a core method that changes state and answers ok or the
// core's reason; attached sessions see the change at once.
func (h *handler) command(method string, params any) localapi.Response {
	if err := h.lib.Call(method, params, nil); err != nil {
		return localapi.Fail(localapi.CodeInvalid, "%v", err)
	}
	h.changed()
	return localapi.Response{OK: true}
}

// Stream sends the session the status as the producer (publish) makes it:
// at once, after every command that changes it, and whenever it moves,
// until the client leaves.
// Notes: a slow client falls behind on its own: its mailbox keeps only the
// newest frame, and nobody waits for it.
func (h *handler) Stream(ctx context.Context, req localapi.Request, send func(localapi.Response) error) {
	box := make(chan localapi.Response, 1)
	visible := req.StatusVisible == nil || *req.StatusVisible
	h.mu.Lock()
	h.sessions[box] = true
	if !visible {
		h.hiddenSessions++
	}
	h.mu.Unlock()
	h.updateServe()
	h.changed()
	defer func() {
		h.mu.Lock()
		delete(h.sessions, box)
		if !visible {
			h.hiddenSessions--
		}
		h.mu.Unlock()
		h.updateServe()
		// The helper's controller sessions belong to a GUI: one that went
		// away (it quit, crashed, or Windows logged off) and did not come
		// back within a moment leaves nobody to look at them.
		if h.runMode == "helper" {
			time.AfterFunc(controllersGrace, h.closeOrphans)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case shown := <-req.VisibilityChanges:
			if shown == visible {
				continue
			}
			h.mu.Lock()
			visible = shown
			if visible {
				h.hiddenSessions--
			} else {
				h.hiddenSessions++
			}
			h.mu.Unlock()
			h.updateServe()
			h.changed()
		case frame := <-box:
			// A status that could not be read ends the session, so the GUI
			// attaches anew and says why instead of showing the last one.
			if send(frame) != nil || !frame.OK {
				return
			}
		}
	}
}

// statusPoll is how often the producer re-reads the status for what the
// core does not announce (the network's state, a new connection request);
// statusSettle is how long it lets a burst of commands settle first.
const (
	statusPoll     = 500 * time.Millisecond
	statusIdlePoll = 2 * time.Second
	statusSettle   = 100 * time.Millisecond
)

// pollInterval preserves prompt admission and live sessions with all surfaces hidden.
// Zero parks the producer until the next attachment or command.
func (h *handler) pollInterval() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.sessions) == 0 {
		return 0
	}
	if len(h.sessions) > h.hiddenSessions || h.liveControllers || h.liveHosts || h.pendingRequests || h.streams.Load() > 0 {
		return statusPoll
	}
	return statusIdlePoll
}

// publish is the engine's one status producer: on a poke (changed), after
// statusSettle, and at the current poll interval it reads the status once and hands the
// same encoded frame to every attached session (deliver), until ctx ends.
// Notes: reads nothing while no session is attached.
func (h *handler) publish(ctx context.Context) {
	for {
		var tick <-chan time.Time
		if interval := h.pollInterval(); interval > 0 {
			tick = time.After(interval)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick:
		case <-h.poke:
			select {
			case <-ctx.Done():
				return
			case <-time.After(statusSettle):
			}
			// A poke that came meanwhile is answered by this read.
			select {
			case <-h.poke:
			default:
			}
		}
		h.mu.Lock()
		attached := len(h.sessions) > 0
		h.mu.Unlock()
		if !attached {
			continue
		}
		st, err := h.status()
		resp := localapi.Response{OK: true, Status: st}
		if err != nil {
			// Never stale data as current: the sessions end with the error.
			resp = localapi.Fail(localapi.CodeInternal, "%v", err)
		}
		frame, err := localapi.Encode(resp)
		if err != nil {
			continue
		}
		h.deliver(frame)
	}
}

// deliver hands frame to every session that has not had it: all of them
// when it differs from the last one, else those waiting for their first.
// Side effects: replaces a frame a session has not taken yet; never waits.
func (h *handler) deliver(frame localapi.Response) {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed := !bytes.Equal(frame.Encoded(), h.last)
	h.last = frame.Encoded()
	for box, first := range h.sessions {
		if !changed && !first {
			continue
		}
		h.sessions[box] = false
		// deliver is the only sender, under h.mu: after the stale frame is
		// taken out there is room.
		select {
		case <-box:
		default:
		}
		box <- frame
	}
}

// controllersGrace is how long the helper keeps its controller sessions
// after its last GUI detached: a GUI restarting (an update, Reopen) comes
// back in time.
const controllersGrace = 15 * time.Second

// closeOrphans ends the helper's controller sessions when no GUI is
// attached.
func (h *handler) closeOrphans() {
	h.mu.Lock()
	attached := len(h.sessions) > 0
	h.mu.Unlock()
	if !attached {
		_ = h.lib.Call("sessions.close_controllers", nil, nil)
	}
}

// serveModeLocked bases admission on attachment, independently of UI visibility.
func (h *handler) serveModeLocked() string {
	switch {
	case h.controllerOnly:
		return "none"
	case h.runMode != "helper" || len(h.sessions) > 0:
		return "all"
	case h.background:
		return "unattended"
	default:
		return "none"
	}
}

// updateServe tells the core whom it serves: everyone in No privileges
// mode and while a GUI is attached to the helper; without one, the helper
// serves only unattended grants (Background service) or no one (Follow
// GUI), which ends its host sessions (doc/en-us/run-modes.md).
func (h *handler) updateServe() {
	h.serveMu.Lock()
	defer h.serveMu.Unlock()
	h.mu.Lock()
	serve := h.serveModeLocked()
	same := serve == h.served
	h.served = serve
	unattended := h.runMode == "helper" && h.background && serve != "none"
	visible := len(h.sessions) > h.hiddenSessions
	h.mu.Unlock()
	if !same {
		_ = h.lib.Call("host.serve", map[string]string{"serve": serve}, nil)
	}
	if h.assistant != nil {
		h.assistant.SetRuntimeState(serve != "none", h.hasLiveControllers(), unattended)
		if !h.controllerOnly {
			h.assistant.SetForeground(visible)
		}
	}
}

// hasLiveControllers reports whether any controller session or tunnel stream is active.
func (h *handler) hasLiveControllers() bool {
	h.mu.Lock()
	live := h.liveControllers
	h.mu.Unlock()
	return live || h.streams.Load() > 0
}

// changed asks the producer (publish) for a new status: the attached
// sessions receive it after every command that changes it.
// Notes: never waits; pokes that come together make one status.
func (h *handler) changed() {
	select {
	case h.poke <- struct{}{}:
	default:
	}
}

// coreStatus is the core's status decoded once: core.Status with the parts
// it leaves raw decoded straight into the local API's types (these
// shallower fields take the same JSON names).
type coreStatus struct {
	core.Status
	CoreGeneration uint64                  `json:"core_generation"`
	Network        localapi.NetworkStatus  `json:"network"`
	Requests       []localapi.HostRequest  `json:"requests"`
	Sessions       []localapi.SessionInfo  `json:"sessions"`
	Recent         []localapi.RecentDevice `json:"recent"`
	About          localapi.About          `json:"about"`
	Permissions    *localapi.Permissions   `json:"permissions"`
	ByAddress      localapi.ByAddress      `json:"by_address"`
	Watching       []localapi.Watched      `json:"watching"`
	Watchers       []localapi.Watcher      `json:"watchers"`
}

// status reads the core's status as the local API's.
// Side effects: notes whether protected mode is on.
func (h *handler) status() (*localapi.Status, error) {
	var st coreStatus
	if err := h.lib.Call("status", struct {
		Separate bool `json:"separate_networks"`
	}{true}, &st); err != nil {
		return nil, fmt.Errorf("status: %w", err)
	}
	h.protected.Store(st.Protected)
	return h.localStatus(st), nil
}

// nodeIDReconcileDelay is how long after engine activation Kyokai re-checks
// local NodeID consensus so sibling Android apps that launch right after Kyokai
// converge cleanly without requiring a restart.
const nodeIDReconcileDelay = 3 * time.Second

// scheduleNodeIDReconcile triggers one asynchronous NodeID consensus check after
// delay unless ctx is cancelled first.
func (h *handler) scheduleNodeIDReconcile(ctx context.Context, delay time.Duration) {
	if h == nil || h.resolveNodeID == nil {
		return
	}
	go func() {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.reconcileNodeID()
		}
	}()
}

// watchAndroidNodeID subscribes to push NodeID convergence callbacks from
// Android's MyGoIdentityConsensus.onConverged (for example when another sibling
// APK opens later and pushes an earlier timestamp into Kyokai's provider) until
// ctx is cancelled.
func (h *handler) watchAndroidNodeID(ctx context.Context) {
	if h == nil {
		return
	}
	unsub := androidhost.OnNodeIDConverged(func(newID string) {
		go h.applyConvergedNodeID(newID)
	})
	go func() {
		<-ctx.Done()
		unsub()
	}()
}

// watchAndroidForeground wires Android Activity foreground/background lifecycle
// transitions into bridge.Manager.SetForeground so Android Kyokai enters
// BackgroundSuspend (unbindService -> 0% CPU / 0 mAh) 15s after backgrounding
// when zero controller sessions are open.
func (h *handler) watchAndroidForeground(ctx context.Context) {
	if h == nil || !h.controllerOnly || h.assistant == nil {
		return
	}
	unsub := androidhost.OnForegroundChanged(func(fg bool) {
		h.assistant.SetForeground(fg)
	})
	go func() {
		<-ctx.Done()
		unsub()
	}()
}

// reconcileNodeID re-runs androidhost.RefreshLocalNodeID() (triggering Android
// MyGoIdentityConsensus.resolve() against awake sibling providers) and, when a
// different valid 16-hex NodeID wins, hot-updates kyokai-core ("device.set_node_id"),
// handler.nodeID, and assistantManager, then notifies attached GUIs immediately.
func (h *handler) reconcileNodeID() {
	if h == nil || h.resolveNodeID == nil {
		return
	}
	h.nodeIDMu.Lock()
	defer h.nodeIDMu.Unlock()

	raw, err := h.resolveNodeID()
	if err != nil {
		return
	}
	h.applyConvergedNodeIDLocked(raw)
}

// applyConvergedNodeID hot-updates this engine to a newly converged 16-hex
// NodeID pushed by Android's MyGoIdentityConsensus.onConverged listener.
func (h *handler) applyConvergedNodeID(raw string) {
	if h == nil {
		return
	}
	h.nodeIDMu.Lock()
	defer h.nodeIDMu.Unlock()
	h.applyConvergedNodeIDLocked(raw)
}

// applyConvergedNodeIDLocked performs the serialized RPC and state hot-update
// (caller holds h.nodeIDMu).
func (h *handler) applyConvergedNodeIDLocked(raw string) {
	parsed, err := nodeid.Parse(raw)
	if err != nil {
		return
	}
	nextID := parsed.Hex()

	h.mu.Lock()
	prevID := h.nodeID
	h.mu.Unlock()
	if nextID == "" || nextID == prevID {
		return
	}

	if h.setCoreNodeID != nil {
		if err := h.setCoreNodeID(nextID); err != nil {
			if h.logf != nil {
				h.logf("failed to hot-update core NodeID (%s -> %s): %v", prevID, nextID, err)
			}
			return
		}
	}

	h.mu.Lock()
	h.nodeID = nextID
	h.mu.Unlock()
	if h.assistant != nil {
		h.assistant.SetNodeID(nextID)
	}
	if h.logf != nil {
		h.logf("reconciled local MyGo NodeID: %s -> %s", prevID, nextID)
	}
	h.changed()
}

// localStatus projects one public core snapshot for both direct and attached clients.
// Older ABI 11 cores already supply a complete network summary.
func (h *handler) localStatus(st coreStatus) *localapi.Status {
	if st.Network.State == "" && st.Network.Networks != nil {
		st.Network.NetworkNode = networkSummary(st.Network.Networks)
	}
	h.mu.Lock()
	fallbackNodeID := h.nodeID
	h.mu.Unlock()
	nid := st.NodeID
	if nid == "" {
		nid = fallbackNodeID
	}
	legacyID := st.LegacyDeviceID
	if legacyID == "" {
		if len(st.DeviceID) == 9 {
			legacyID = st.DeviceID
		} else if h.legacyID != "" {
			legacyID = h.legacyID
		}
	}
	deviceID := nid
	if deviceID == "" {
		deviceID = st.DeviceID
	}
	var hasControllers, hasHosts bool
	for _, s := range st.Sessions {
		switch s.State {
		case "connecting", "confirming", "connected", "reconnecting":
			hasControllers = hasControllers || s.Role == "controller"
			hasHosts = hasHosts || s.Role == "host"
		}
	}
	h.mu.Lock()
	h.liveControllers = hasControllers
	h.liveHosts = hasHosts
	h.pendingRequests = len(st.Requests) > 0
	serving := h.served != "none" && !h.controllerOnly
	unattended := h.runMode == "helper" && h.background && serving
	h.mu.Unlock()
	if h.assistant != nil {
		h.assistant.observeCore(st.CoreGeneration)
		h.assistant.SetLegacyID(legacyID)
		if name := strings.TrimSpace(st.Name); name != "" {
			h.assistant.SetDisplayName(name)
		} else if name := strings.TrimSpace(st.About.Name); name != "" {
			h.assistant.SetDisplayName(name)
		}
		if st.ByAddress.Port > 0 && st.ByAddress.Port <= 65535 {
			h.assistant.SetHostEndpointState(uint16(st.ByAddress.Port), st.ByAddress.On)
		} else {
			h.assistant.SetHostEndpointState(0, st.ByAddress.On)
		}
		h.assistant.SetRuntimeState(serving, hasControllers || h.streams.Load() > 0, unattended)
	}
	out := &localapi.Status{
		SupportsVisibility: true,
		Version:            st.Version, Build: version.Build(), ABI: st.ABI,
		DeviceID: deviceID, NodeID: nid, LegacyDeviceID: legacyID, PromotedIDs: st.PromotedIDs,
		Fingerprint: st.Fingerprint, PQFingerprint: st.PQFingerprint, RequirePQ: st.RequirePQ,
		StateDir: st.StateDir, RunMode: h.runMode, Background: h.isBackground(), Persistence: st.Persistence,
		PasswordSerial: st.PasswordSerial, Network: st.Network, PermanentPassword: st.PermanentPassword,
		PasswordGrants: st.PasswordGrants, PasswordMode: st.PasswordMode, WithoutAsking: st.WithoutAsking, ByAddress: st.ByAddress, ServicePorts: localapi.ServicePorts(st.ServicePorts), Nanokvm: (*localapi.Nanokvm)(st.Nanokvm), LogsOff: LogsOff(h.stateDir) || !st.KeepsHistory, Protected: st.Protected, LegacyAI: st.LegacyAI, Permissions: st.Permissions,
		Requests: st.Requests, Sessions: st.Sessions, Recent: st.Recent, Started: h.started,
		Name: st.Name, PublishName: st.PublishName, About: st.About, Watching: st.Watching, Watchers: st.Watchers,
	}
	h.assistant.AnnotateStatus(out)
	return out
}

// isDigest reports whether s is a SHA-256 in lowercase hex.
func isDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// noLogs is the marker in a state directory that keeps every process
// using it from writing logs or crash traces (Settings, No logs).
const noLogs = "no-logs"

// logFile is this process's log (Logger, CrashLog): the path it uses, and
// the open file, nil while logs are off.
var logFile struct {
	sync.Mutex
	path string
	f    *os.File
	off  bool
}

// logTail is how much of each log ReadLogs returns: its newest part.
const logTail = 1 << 20

// logMaxBytes caps each log file (engine.log, agent.log, gui-crash.log,
// helper.log) in place so logs stay bounded without rotation backups.
const logMaxBytes = 10 << 20

// ReadLogs returns the logs a state directory keeps (logs/*.log and the
// macOS helper's helper.log), each under its name and cut to its newest
// logTail bytes.
// Returns: "" while the state directory says no logs, or none exist.
func ReadLogs(stateDir string) string {
	if LogsOff(stateDir) {
		return ""
	}
	paths, _ := filepath.Glob(filepath.Join(stateDir, "logs", "*.log"))
	paths = append(paths, filepath.Join(stateDir, "helper.log"))
	var b strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if len(data) > logTail {
			data = data[len(data)-logTail:]
		}
		fmt.Fprintf(&b, "==== %s ====\n%s\n", filepath.Base(p), data)
	}
	return b.String()
}

// LogsOff reports whether a state directory says to keep no logs.
func LogsOff(stateDir string) bool {
	_, err := os.Stat(filepath.Join(stateDir, noLogs))
	return err == nil
}

// Logger returns a Logf writing to path (appending), or to stderr when the
// file cannot be opened; nowhere while the state directory (path's
// grandparent) says no logs.
// Side effects: a fatal Go error's trace goes to the same file (CrashLog).
func Logger(path string) func(string, ...any) {
	CrashLog(path)
	return func(format string, args ...any) {
		logFile.Lock()
		defer logFile.Unlock()
		var w io.Writer = os.Stderr
		switch {
		case logFile.f != nil:
			trimOpenLogLocked(logMaxBytes)
			w = logFile.f
		case logFile.off:
			return
		}
		log.New(w, "", log.LstdFlags).Printf(format, args...)
	}
}

// CrashLog opens path for appending and keeps there what this process
// writes to stderr — a crash trace (an unrecovered panic or a fatal runtime
// error) and what the core writes (its panics and log lines) — unless the
// state directory (path's grandparent) says no logs; stderr then goes
// nowhere.
// Returns: the file, or nil when logs are off or it cannot be opened.
func CrashLog(path string) *os.File {
	logFile.Lock()
	defer logFile.Unlock()
	logFile.path = path
	stateDir := filepath.Dir(filepath.Dir(path))
	logFile.off = LogsOff(stateDir)
	if logFile.off {
		// launchd opens the macOS helper's helper.log anew at each start.
		quietStderr()
		_ = os.Remove(filepath.Join(stateDir, "helper.log"))
		return nil
	}
	trimPathTo(filepath.Join(stateDir, "helper.log"), logMaxBytes)
	return openLog()
}

var logCapOnce sync.Once

// openLog opens logFile.path and points this process's stderr, and the
// standard logger, at it; where stderr cannot be pointed there, the crash
// trace alone goes there (caller holds logFile).
// Notes: with stderr in the file, the crash trace is not sent there a
// second time (SetCrashOutput writes in addition to stderr).
func openLog() *os.File {
	if err := os.MkdirAll(filepath.Dir(logFile.path), 0o700); err != nil {
		return nil
	}
	_ = os.Remove(logFile.path + ".1")
	f, err := os.OpenFile(logFile.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	logFile.f = f
	trimOpenLogLocked(logMaxBytes)
	if logStderr(f) {
		// The standard logger kept the stderr it started with (Windows).
		log.SetOutput(f)
	} else {
		_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	}
	logCapOnce.Do(func() {
		go func() {
			t := time.NewTicker(30 * time.Second)
			defer t.Stop()
			for range t.C {
				logFile.Lock()
				if logFile.f != nil {
					trimOpenLogLocked(logMaxBytes)
					stateDir := filepath.Dir(filepath.Dir(logFile.path))
					trimPathTo(filepath.Join(stateDir, "helper.log"), logMaxBytes)
				}
				logFile.Unlock()
			}
		}()
	})
	return f
}

// trimOpenLogLocked shrinks logFile.f when its size exceeds maxBytes, keeping
// the newest half on a newline boundary and rebinding stderr/log/crash output.
func trimOpenLogLocked(maxBytes int64) {
	if logFile.f == nil || maxBytes <= 0 {
		return
	}
	info, err := logFile.f.Stat()
	if err != nil || info.Size() <= maxBytes {
		return
	}
	_ = logFile.f.Close()
	logFile.f = nil
	trimPathTo(logFile.path, maxBytes)
	f, err := os.OpenFile(logFile.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	logFile.f = f
	if logStderr(f) {
		log.SetOutput(f)
	} else {
		_ = debug.SetCrashOutput(f, debug.CrashOptions{})
	}
}

func trimPathTo(path string, maxBytes int64) {
	if maxBytes <= 0 {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() <= maxBytes {
		return
	}
	tail := readLogTail(path, info.Size(), maxBytes/2)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(tail)
	_ = f.Close()
}

func readLogTail(path string, size, keep int64) []byte {
	keep = max(keep, 1)
	r, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer r.Close()
	start := max(size-keep, 0)
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil
	}
	tail, err := io.ReadAll(r)
	if err != nil {
		return nil
	}
	if start > 0 {
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		} else {
			tail = nil
		}
	}
	return tail
}

// SetLogsOff turns logs off for a state directory and this process, and
// deletes the ones written (the logs folder, and the macOS helper's
// helper.log), or turns them on again.
// Side effects: writes or removes the marker; closes or reopens this
// process's log; while off, a crash trace goes to stderr only, and stderr
// itself nowhere (quietStderr).
func SetLogsOff(stateDir string, off bool) error {
	logFile.Lock()
	defer logFile.Unlock()
	marker := filepath.Join(stateDir, noLogs)
	logFile.off = off
	if !off {
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if logFile.f == nil && logFile.path != "" {
			openLog()
		}
		return nil
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		return err
	}
	_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
	// Stderr leaves the log before the log closes.
	quietStderr()
	log.SetOutput(io.Discard)
	if logFile.f != nil {
		_ = logFile.f.Close()
		logFile.f = nil
	}
	// The session agent's log is open until the agent that wrote it exits
	// (Windows refuses to delete it meanwhile): a few seconds at most.
	logs := filepath.Join(stateDir, "logs")
	err := os.RemoveAll(logs)
	for wait := 0; err != nil && wait < 30; wait++ {
		time.Sleep(100 * time.Millisecond)
		err = os.RemoveAll(logs)
	}
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(stateDir, "helper.log")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// isBackground reports the helper's mode for the status.
func (h *handler) isBackground() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.background
}
