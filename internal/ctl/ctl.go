// Package ctl is Kyokai's command line (doc/en-us/cli.md): one request to the
// user's own engine over the local API per command, its answer printed. It
// runs as the console `kyokai` in the app's bin folder and as
// `kyokai-svc ctl`; it may do nothing the GUI may not.
package ctl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/helper"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// networkSecretEnv carries the network secret to `ctl network-set` and
// `ctl network-profile`.
const networkSecretEnv = "KYOKAI_NETWORK_SECRET"

// Environment variables that carry secrets to `ctl`.
const (
	permanentEnv  = "KYOKAI_PERMANENT_PASSWORD"
	passwordEnv   = "KYOKAI_PASSWORD"
	passphraseEnv = "KYOKAI_BACKUP_PASSPHRASE"
)

// Exit codes the command line ends with.
const (
	ExitOK         = 0 // done (also: help shown)
	ExitFailed     = 1 // anything else went wrong
	ExitUsage      = 2 // an unknown command or a wrong flag
	ExitNotRunning = 3 // no engine listens on the socket
	ExitRefused    = 4 // the engine refused the request (the message says why)
)

// errUsage reports a command line already explained on standard error.
var errUsage = errors.New("usage")

// prog is what the program is called in messages; jsonOut is --json;
// secretStdin is --secret-stdin, stdin where it reads and stdinLine what
// it read (once).
var (
	prog        = "kyokai"
	jsonOut     bool
	secretStdin bool
	stdin       io.Reader = os.Stdin
	stdinLine   *string
)

// secret is the command's secret: the first line of standard input with
// --secret-stdin (read once), else the environment variable env.
// Returns: it, and whether one was given.
func secret(env string) (string, bool) {
	if !secretStdin {
		return os.LookupEnv(env)
	}
	if stdinLine == nil {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", false
		}
		line = strings.TrimRight(line, "\r\n")
		stdinLine = &line
	}
	return *stdinLine, true
}

// Main runs one command line and returns its exit code.
// Inputs: name, the program as messages name it ("kyokai", "kyokai-svc
// ctl"); args, the command and its flags.
// Side effects: talks to the user's engine; prints to stdout and stderr.
func Main(name string, args []string) int {
	prog, jsonOut, secretStdin, stdinLine = name, false, false, nil
	err := run(args)
	var refused *localapi.RequestError
	code := ExitFailed
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return ExitOK
	case errors.Is(err, errUsage):
		return ExitUsage
	case errors.As(err, &refused):
		code = ExitRefused
	case errors.Is(err, localapi.ErrNotRunning):
		code = ExitNotRunning
	}
	fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
	return code
}

// newFlags makes a command's flag set with the flags every command takes:
// --socket, and --json unless the command streams.
// Returns: the flag set and the socket flag.
// Notes: a wrong flag prints the command's help and makes parse fail.
func newFlags(cmd string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(prog+" "+cmd, flag.ContinueOnError)
	fs.Usage = func() { commandHelp(fs, cmd) }
	socket := fs.String("socket", localapi.UserSocketPath(os.Getenv("KYOKAI_PROFILE")), "the engine's local API socket")
	if !streams[cmd] {
		fs.BoolVar(&jsonOut, "json", false, "print the engine's answer as JSON")
		fs.BoolVar(&secretStdin, "secret-stdin", false, "read the command's secret (a password, passphrase, network secret or key) from the first line of standard input instead of its environment variable")
	}
	return fs, socket
}

// parse parses a command's flags, which come after it.
// Returns: nil, flag.ErrHelp for --help, or errUsage (already explained).
func parse(fs *flag.FlagSet, args []string) error {
	if slices.ContainsFunc(args, func(a string) bool { return a == "-h" || strings.TrimLeft(a, "-") == "help" }) {
		fs.SetOutput(os.Stdout)
	}
	err := fs.Parse(args)
	switch {
	case err == nil && fs.NArg() > 0:
		fmt.Fprintf(os.Stderr, "%s: unexpected %q\n", fs.Name(), fs.Arg(0))
		return errUsage
	case err == nil, errors.Is(err, flag.ErrHelp):
		return err
	}
	return errUsage
}

// printJSON writes v as indented JSON, for --json.
func printJSON(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// requests are the commands that make one request of their own type.
var requests = map[string]localapi.RequestType{
	"status": localapi.RequestStatus, "password": localapi.RequestPasswordReveal,
	"regenerate": localapi.RequestPasswordRegenerate, "shutdown": localapi.RequestShutdown,
	"network": localapi.RequestNetworkGet, "network-set": localapi.RequestNetworkSet,
	"networks": localapi.RequestNetworkProfiles, "network-profile": localapi.RequestNetworkProfileSet, "network-remove": localapi.RequestNetworkProfileRemove, "network-direct": localapi.RequestNetworkDirect, "network-transport": localapi.RequestNetworkTransport, "network-fec": localapi.RequestNetworkUDPFEC, "network-restart": localapi.RequestNetworkRestart, "name-set": localapi.RequestNameSet, "access": localapi.RequestAccessSettings, "password-grants": localapi.RequestPasswordGrants, "background": localapi.RequestBackground, "capture-show": localapi.RequestCaptureShow, "no-logs": localapi.RequestLogs, "protect": localapi.RequestProtect, "helper-update": localapi.RequestHelperUpdate, "clipboard-mine": localapi.RequestClipboardMine, "network-backend": localapi.RequestNetworkBackend, "cores": localapi.RequestCores, "core-install": localapi.RequestCoreInstall,
	"permanent": localapi.RequestPermanentSet, "connect": localapi.RequestConnect,
	"close": localapi.RequestClose, "allow": localapi.RequestDecide, "deny": localapi.RequestDecide,
	"trusted": localapi.RequestTrustedList, "untrust": localapi.RequestTrustedRemove,
	"forget": localapi.RequestHostForget, "remove": localapi.RequestDeviceRemove, "identify": localapi.RequestIdentify, "backup": localapi.RequestIdentityExport,
	"restore": localapi.RequestIdentityImport, "reset-identity": localapi.RequestIdentityReset,
	"legacy-ai-clear": localapi.RequestLegacyAIClear,
	"route-add":       localapi.RequestRoutesSet, "route-remove": localapi.RequestRoutesSet, "route-prefer": localapi.RequestRoutesSet,
}

// move transfers the identity to the run mode named by the destination socket.
func move(from, to string) (string, error) {
	dest := "user"
	if localapi.SameSocketPath(to, helper.SocketPath) {
		dest = "helper"
	}
	return localapi.MoveStore(context.Background(), localapi.NewClient(from), localapi.NewClient(to), localapi.MoveOptions{To: dest})
}

// run sends one request to the user's engine and prints the answer.
func run(args []string) error {
	// Nothing goes to the helper's socket unless the helper listens there.
	localapi.RequireServer(helper.SocketPath, helper.IsHelper)
	if len(args) == 0 {
		overview(os.Stderr)
		return errUsage
	}
	cmd := args[0]
	switch cmd {
	case "help", "-h", "-help", "--help":
		return help(args[1:])
	case "version":
		fmt.Println(version.Version)
		return nil
	}
	if summary(cmd) == "" {
		fmt.Fprintf(os.Stderr, "%s: unknown command %q (%s help lists them)\n", prog, cmd, prog)
		return errUsage
	}
	if f, ok := ctlServices[cmd]; ok {
		return f(args)
	}
	fs, socket := newFlags(cmd)
	var servers []string
	fs.Func("server", "network-set, network-profile: an EasyTier server URL (repeatable)", func(s string) error {
		servers = append(servers, s)
		return nil
	})
	address := fs.String("address", "", "identify, connect: the host's IP address or domain name (connect: instead of the network); route-add, route-remove: the address")
	byAddress := fs.String("by-address", "", "access: accept connections by address (true, false)")
	ranges := fs.String("ranges", "", "access: the address ranges connections by address are accepted from (comma-separated; with --by-address)")
	announced := fs.String("announced", "", "access: optional external DDNS hostname, IP, or URL shared with authenticated devices (with --by-address)")
	direct := fs.Bool("direct", false, "network-set: try direct (hole-punched) paths; omitted keeps the current choice")
	name := fs.String("name", "", "network-set, network-profile: the network name; name-set: this device's friendly name")
	network := fs.String("network", "", "network-profile, network-remove, network-restart: the network's id (network-profile: none adds one)")
	label := fs.String("label", "", "network-profile: the name the network is shown by (empty: its network name)")
	joined := fs.String("joined", "", "network-profile: join the network or leave it (true, false)")
	tomlFile := fs.String("toml-file", "", "network-profile: a file with the official core's own options for the network (EasyTier chosen)")
	easytier := fs.String("easytier", "", "network-backend: the official EasyTier core's tag (empty: Kyokai Network)")
	tag := fs.String("tag", "", "core-install: the EasyTier release to download")
	device := fs.String("device", "", "connect, forget, remove, route-add, route-remove, route-prefer: the 4x4 NodeID, 9-digit legacy ID, or (connect) direct address")
	want := fs.String("want", localapi.PermViewScreen+","+localapi.PermControlInput, "connect: the permissions to ask for")
	grant := fs.String("grant", "", "allow: the permissions to grant (default: all asked for); password-grants: what a correct password grants without asking (empty: none)")
	id := fs.Uint64("id", 0, "close, allow, deny, screenshot, watch: the session or request id")
	key := fs.String("key", "", "untrust: the device key")
	remove := fs.Bool("remove", false, "permanent: remove the permanent password")
	file := fs.String("file", "", "backup, restore: the backup file")
	yes := fs.Bool("yes", false, "reset-identity: confirm a new Device ID")
	from := fs.String("from", "", "helper-update: the app folder holding the signed bundle (must be the one the helper was installed from)")
	digest := fs.String("digest", "", "clipboard-mine: the SHA-256 of the clipboard's content, lowercase hex")
	to := fs.String("to", "", "move: the socket of the engine that takes over this device's store")
	mode := fs.String("mode", "", "access: which passwords open this host (temporary, permanent, both); network-transport: session transport (auto, quic, kcp, tcp); network-fec: UDP FEC policy (auto, on, off)")
	withoutAsking := fs.String("without-asking", "", "access: whether an accepted password admits without asking (true, false)")
	requirePQ := fs.String("require-pq", "", "access: require hybrid post-quantum encryption for sessions (true, false)")
	publish := fs.String("publish", "", "name-set: show the friendly name in the networks before any login (true, false)")
	on := fs.Bool("on", false, "background: serve from boot (else only while a GUI is attached); capture-show: captures show Kyokai's windows; no-logs: keep no logs or connection history; protect: protected mode; network-direct: try direct paths in every network")
	seconds := fs.Int("seconds", 5, "watch: how long to count frames")
	snapshot := fs.String("snapshot", "", "watch: decode the stream and save the last picture as PNG")
	quality := fs.String("quality", "", "watch: ask for a preset first (speed, balanced, best)")
	fpsCap := fs.Int("fps", 0, "watch: ask for a frame-rate cap first")
	codec := fs.String("codec", "", "watch: ask for a codec first (auto, or one the host offers: h264, hevc, vp9, vp9-sw, av1, vp8)")
	click := fs.String("click", "", "watch: click at X,Y (fractions of the picture) after 2 s")
	typed := fs.String("type", "", "watch: type this text after 3 s, as the viewer's text input")
	keys := fs.String("keys", "", "watch: press these keys by name after 3 s, after --type (e.g. meta+a,backspace,enter)")
	keysEvery := fs.Duration("keys-every", 0, "watch: press the --keys again at this interval until the watch ends (0: once)")
	display := fs.Int("display", -1, "watch: show the host's display N (0 first) from the start")
	actions := fs.String("action", "", "watch: session actions to send, 4 s apart from 2 s on (lock, ctrl-alt-del, block, unblock, privacy-on, privacy-off)")
	route := fs.String("route", "auto", "route-prefer: auto, assistant, kyokai, network, or one of the device's addresses")
	out := fs.String("out", "", "screenshot: the PNG file to write")
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	switch cmd {
	case "screenshot":
		return screenshot(*socket, *id, *out, *display)
	case "devices":
		return devices(*socket)
	case "move":
		id, err := move(*socket, *to)
		switch {
		case err != nil:
			return err
		case jsonOut:
			return printJSON(map[string]string{"device_id": id, "socket": *to})
		}
		fmt.Println("moved: device", id, "is now served by", *to)
		return nil
	case "watch":
		return watch(*socket, *id, time.Duration(*seconds)*time.Second, *snapshot, *quality, *fpsCap, *codec, *click, *typed, *keys, *keysEvery, *actions, *display)
	}
	req := localapi.Request{Type: requests[cmd], ID: *id, Key: *key, DeviceID: localapi.NormalizeDeviceID(*device), Address: *address}
	client := localapi.NewClient(*socket)
	// The secrets come from the environment, never from the command line,
	// where other processes could read them.
	switch cmd {
	case "name-set":
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "name" {
				req.Name = name
			}
		})
		if *publish != "" {
			p := *publish == "true"
			req.PublishName = &p
		}
	case "access":
		req.PasswordMode = *mode
		if *withoutAsking != "" {
			on := *withoutAsking == "true"
			req.WithoutAsking = &on
		}
		if *requirePQ != "" {
			on := *requirePQ == "true"
			req.RequirePQ = &on
		}
		if *byAddress != "" {
			req.ByAddress = &localapi.ByAddress{
				On:        *byAddress == "true",
				Ranges:    append([]string{}, list(*ranges)...),
				Announced: strings.TrimSpace(*announced),
			}
		} else if *announced != "" {
			st, err := client.Do(context.Background(), localapi.Request{Type: localapi.RequestStatus})
			if err != nil {
				return err
			}
			cur := st.Status.ByAddress
			cur.Announced = strings.TrimSpace(*announced)
			req.ByAddress = &localapi.ByAddress{
				On:        cur.On,
				Ranges:    cur.Ranges,
				Announced: cur.Announced,
			}
		}
	case "password-grants":
		g := append([]string{}, list(*grant)...) // never null: empty grants nothing
		req.Grants = &g
	case "background":
		req.Background = on
	case "capture-show":
		req.Show = on
	case "network-direct":
		req.Direct = on
	case "network-transport":
		req.Transport = mode
	case "network-fec":
		req.UDPFEC = mode
	case "network-remove", "network-restart":
		req.Profile = &localapi.NetworkChange{ID: *network}
	case "network-profile":
		req.Profile = &localapi.NetworkChange{ID: *network, Servers: servers}
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "label":
				req.Profile.Label = label
			case "name":
				req.Profile.Name = name
			}
		})
		if *joined != "" {
			j := *joined == "true"
			req.Profile.Joined = &j
		}
		if s, ok := secret(networkSecretEnv); ok {
			req.Profile.Secret = &s
		}
		if *tomlFile != "" {
			b, err := os.ReadFile(*tomlFile)
			if err != nil {
				return err
			}
			t := string(b)
			req.Profile.TOML = &t
		}
	case "network-backend":
		req.EasyTier = easytier
	case "core-install":
		req.Tag = *tag
	case "no-logs":
		req.LogsOff = on
	case "protect":
		// Off needs the permanent password, from the environment.
		p, _ := secret(permanentEnv)
		req.Protect = &localapi.ProtectRequest{On: *on, Password: p}
	case "helper-update":
		req.From = *from
	case "clipboard-mine":
		req.Digest = *digest
	case "network-set":
		req.Network = &localapi.NetworkSettings{Servers: servers, Name: *name}
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "direct" {
				req.Network.Direct = direct
			}
		})
		if s, ok := secret(networkSecretEnv); ok {
			req.Network.Secret = &s
		}
	case "permanent":
		req.Permanent = &localapi.PermanentPassword{}
		if !*remove {
			p, ok := secret(permanentEnv)
			if !ok {
				return fmt.Errorf("set %s (or pass --remove)", permanentEnv)
			}
			req.Permanent.Password = &p
		}
	case "connect":
		p, ok := secret(passwordEnv)
		if !ok {
			return fmt.Errorf("set %s to the host's password (empty asks without one)", passwordEnv)
		}
		targetID, targetAddr, err := resolveConnectTarget(context.Background(), client, *device, *address)
		if err != nil {
			return err
		}
		req.Connect = &localapi.ConnectRequest{DeviceID: targetID, Password: p, Want: list(*want), Address: targetAddr}
	case "backup", "restore":
		p, ok := secret(passphraseEnv)
		if !ok || *file == "" {
			return fmt.Errorf("set %s and pass --file", passphraseEnv)
		}
		req.Backup = &localapi.IdentityBackup{Passphrase: p}
		if cmd == "restore" {
			doc, err := os.ReadFile(*file)
			if err != nil {
				return err
			}
			req.Backup.Document = string(doc)
		}
	case "route-add", "route-remove", "route-prefer":
		req.Routes = &localapi.RoutesChange{DeviceID: localapi.NormalizeDeviceID(*device)}
		switch cmd {
		case "route-add":
			req.Routes.Add = *address
		case "route-remove":
			req.Routes.Remove = *address
		default:
			r := *route
			if r == "auto" {
				r = ""
			}
			req.Routes.Prefer = &r
		}
	case "reset-identity":
		if !*yes {
			return errors.New("this gives the device a new Device ID; pass --yes")
		}
	case "allow", "deny":
		req.Decide = &localapi.Decision{ID: *id, Allow: cmd == "allow", Permissions: list(*grant)}
		if cmd == "allow" && *grant == "" {
			// Grant everything that was asked for.
			st, err := client.Do(context.Background(), localapi.Request{Type: localapi.RequestStatus})
			if err != nil {
				return err
			}
			for _, r := range st.Status.Requests {
				if r.ID == *id {
					req.Decide.Permissions = r.Want
				}
			}
		}
	}
	resp, err := client.Do(context.Background(), req)
	if err != nil {
		return err
	}
	if jsonOut {
		if cmd == "backup" {
			// The backup goes to its file, never to the terminal.
			if err := os.WriteFile(*file, []byte(resp.Document), 0o600); err != nil {
				return err
			}
			resp.Document = ""
		}
		return printJSON(resp)
	}
	switch {
	case resp.Status != nil:
		printStatus(resp.Status)
	case resp.Network != nil:
		n := resp.Network
		fmt.Printf("servers %s\nname %q\nsecret set: %v (weak: %v)\ndirect paths: %v\n",
			strings.Join(n.Servers, ", "), n.Name, n.HasSecret, n.WeakSecret, n.Direct != nil && *n.Direct)
	case resp.Networks != nil:
		backend := "Kyokai Network"
		if resp.Networks.EasyTier != "" {
			backend = "EasyTier " + resp.Networks.EasyTier
		}
		fmt.Printf("direct paths: %v\nrunning on: %s\napp network assistant: %v (keep legacy host broadcast: %v)\n",
			resp.Networks.Direct, backend, resp.Networks.UseAppAssistant, resp.Networks.KeepLegacyHostBroadcast)
		for _, p := range resp.Networks.Profiles {
			extra := ""
			if p.DelegatedToAssistant {
				extra = " [delegated to EasyTier MyGo]"
			} else if p.LegacyBroadcastActive {
				extra = " [legacy broadcast active]"
			}
			fmt.Printf("network %s %q: name %q, servers %s, secret set: %v (weak: %v), joined: %v%s\n",
				p.ID, p.Label, p.Name, strings.Join(p.Servers, ", "), p.HasSecret, p.WeakSecret, p.Joined, extra)
			if len(p.Options) > 0 {
				fmt.Printf("  EasyTier options: %s\n", strings.Join(p.Options, ", "))
			}
		}
	case resp.Cores != nil:
		fmt.Printf("downloaded: %s\n", strings.Join(resp.Cores.Installed, ", "))
		for _, r := range resp.Cores.Releases {
			fmt.Printf("available: %s (prerelease: %v)\n", r.Tag, r.Prerelease)
		}
		if resp.Cores.Error != "" {
			fmt.Println("releases not listed:", resp.Cores.Error)
		}
	case resp.DeviceID != "":
		fmt.Println("device", localapi.FormatNodeID(resp.DeviceID))
	case resp.Failure != "":
		return fmt.Errorf("no device there: %s", resp.Failure)
	case resp.Password != "":
		fmt.Println(resp.Password)
	case resp.Document != "":
		// Owner-only: the file is encrypted, but it is still the identity.
		if err := os.WriteFile(*file, []byte(resp.Document), 0o600); err != nil {
			return err
		}
		fmt.Println("backup written to", *file)
	case resp.ID != 0:
		fmt.Println("session", resp.ID)
	case req.Type == localapi.RequestTrustedList:
		for _, t := range resp.Trusted {
			fmt.Printf("%s %q  %s  %s\n", localapi.FormatNodeID(t.DeviceID), t.About.Name, strings.Join(t.Granted, ","), t.Key)
		}
	default:
		fmt.Println("ok")
	}
	return nil
}

// list splits a comma-separated flag value, dropping empty parts.
func list(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// resolveConnectTarget classifies a CLI --device / --address pair via
// MyGo-Network/nodeid.ParseTarget. When the target is a direct address without
// a known Device ID, it runs session.identify first to obtain the answering ID.
func resolveConnectTarget(ctx context.Context, client *localapi.Client, rawDevice, rawAddress string) (deviceID, address string, err error) {
	address = strings.TrimSpace(rawAddress)
	rawDevice = strings.TrimSpace(rawDevice)
	if rawDevice != "" {
		target, perr := nodeid.ParseTarget(rawDevice)
		if perr != nil {
			return "", "", perr
		}
		switch target.Kind {
		case nodeid.KindNodeID:
			deviceID = target.NodeID.Hex()
		case nodeid.KindLegacyKyokaiID:
			deviceID = target.LegacyID
		case nodeid.KindAddress:
			if address == "" {
				address = target.Address
			}
		}
	}
	if deviceID == "" && address != "" {
		resp, ierr := client.Do(ctx, localapi.Request{Type: localapi.RequestIdentify, Address: address})
		if ierr != nil {
			return "", "", ierr
		}
		if resp.DeviceID == "" {
			if resp.Failure != "" {
				return "", "", fmt.Errorf("no device at %s: %s", address, resp.Failure)
			}
			return "", "", fmt.Errorf("no device at %s", address)
		}
		deviceID = resp.DeviceID
	}
	return deviceID, address, nil
}

// printStatus writes the engine's status for people and scripts.
func printStatus(s *localapi.Status) {
	fmt.Printf("version %s (ABI %d), run mode %s\ndevice ID %s\n",
		s.Version, s.ABI, s.RunMode, localapi.FormatNodeID(s.DeviceID))
	if s.LegacyDeviceID != "" && s.LegacyDeviceID != s.DeviceID {
		fmt.Printf("legacy ID %s\n", localapi.FormatNodeID(s.LegacyDeviceID))
	}
	fmt.Printf("fingerprint %s\nstate %s (secrets: %s)\npermanent password %v\npassword grants %s\n",
		s.Fingerprint, s.StateDir, s.Persistence, s.PermanentPassword, strings.Join(s.PasswordGrants, ","))
	if s.PQFingerprint != "" {
		fmt.Printf("post-quantum fingerprint %s\n", s.PQFingerprint)
	}
	if s.RequirePQ {
		fmt.Println("post-quantum encryption required")
	}
	fmt.Printf("name %q (chosen %q), %s %s, %s\n", s.About.Name, s.Name, s.About.Maker, s.About.Model, s.About.OS)
	if p := s.Permissions; p != nil {
		fmt.Printf("permissions screen %v, accessibility %v, keychain %v\n", p.Screen, p.Accessibility, p.Keychain)
	}
	if a := s.Assistant; a != nil {
		switch {
		case !a.Enabled:
			fmt.Println("assistant disabled")
		case a.Connected:
			extra := ""
			if a.AndroidNoVPNCoexistence {
				extra = ", android no-vpn coexistence"
			}
			fmt.Printf("assistant connected (hub %s, dataplane %s, %d shared networks%s)\n",
				localapi.FormatNodeID(a.HubNodeID), a.Dataplane, len(a.SharedNetworks), extra)
			for _, sn := range a.SharedNetworks {
				fmt.Printf("  shared %s %q (%s): connected %v", sn.Kind, sn.Name, sn.ID, sn.Connected)
				if sn.SelfIPv4 != "" {
					fmt.Printf(", ip %s", sn.SelfIPv4)
				}
				fmt.Println()
			}
		default:
			fmt.Println("assistant enabled (not detected)")
		}
	}
	n := s.Network
	fmt.Printf("network %s", n.State)
	if n.Error != "" {
		fmt.Printf(": %s", n.Error)
	}
	if n.Address != "" {
		fmt.Printf(", address %s, NAT %s", n.Address, n.NAT)
	}
	if n.ListenPort != 0 {
		fmt.Printf(", listening on %d", n.ListenPort)
	}
	fmt.Println()
	for _, d := range n.Devices {
		src := ""
		if d.Source == "assistant" {
			if d.NetworkKind != "" {
				src = "  [assistant/" + d.NetworkKind + "]"
			} else {
				src = "  [assistant]"
			}
		}
		fmt.Printf("  device %s  %s  %d ms%s\n", localapi.FormatNodeID(d.DeviceID), d.Path, d.LatencyMS, src)
	}
	for _, each := range n.Networks {
		fmt.Printf("  network %s %q: %s", each.ID, each.Label, each.State)
		if each.Error != "" {
			fmt.Printf(": %s", each.Error)
		}
		if each.DelegatedToAssistant {
			fmt.Printf(" (delegated to EasyTier MyGo)")
		} else if each.LegacyBroadcastActive {
			fmt.Printf(" (legacy broadcast active)")
		}
		if each.Address != "" {
			fmt.Printf(", address %s", each.Address)
		}
		if each.ListenPort != 0 {
			fmt.Printf(", listening on %d", each.ListenPort)
		}
		fmt.Printf(", %d devices\n", len(each.Devices))
		if each.Unreachable != "" {
			fmt.Printf("    other devices cannot reach this one: %s\n", each.Unreachable)
		}
	}
	if s.LogsOff {
		fmt.Println("no logs")
	}
	if s.Protected {
		fmt.Println("protected mode")
	}
	if s.LegacyAI {
		fmt.Println("legacy AI data remains on disk (AI Computer Use is discontinued); run 'kyokai legacy-ai-clear' to remove it")
	}
	if b := s.ByAddress; b.On {
		fmt.Printf("by address: from %s", strings.Join(b.Ranges, ", "))
		if b.Port != 0 {
			fmt.Printf(", listening on %d", b.Port)
		}
		if b.Announced != "" {
			fmt.Printf(", announced %s", b.Announced)
		}
		if b.Error != "" {
			fmt.Printf(", not listening: %s", b.Error)
		}
		fmt.Println()
		if len(b.Endpoints) > 0 {
			fmt.Printf("  direct endpoints: %s\n", strings.Join(b.Endpoints, ", "))
		}
	}
	for _, r := range s.Requests {
		fmt.Printf("request %d  from %s %q  wants %s  known %v  new key %v  password %v  key %q  service %q\n",
			r.ID, localapi.FormatNodeID(r.DeviceID), r.About.Name, strings.Join(r.Want, ","), r.Known, r.NewKey, r.Password, r.Key, r.Service)
	}
	for _, r := range s.Recent {
		fmt.Printf("recent %s %q  %s %s  saved %+v  features %s\n", localapi.FormatNodeID(r.DeviceID), r.About.Name, r.About.Maker, r.About.Model, r.Saved, strings.Join(r.Features, ","))
		if r.Prefer != "" {
			fmt.Printf("  route chosen: %s\n", r.Prefer)
		}
		for _, rt := range r.Routes {
			probe := "not looked at"
			if p := rt.Probe; p != nil {
				probe = p.State
				if p.RTTMS != nil {
					probe += fmt.Sprintf(" %d ms", *p.RTTMS)
				}
			}
			src := ""
			if rt.Source == "auto" {
				src = " [auto]"
			}
			fmt.Printf("  route %s%s  %s  last ok %d  rtt %d ms  %d kbit/s  fails %d\n", rt.Address, src, probe, rt.LastOK, rt.RTTMS, rt.KBPS, rt.Fails)
		}
	}
	for _, w := range s.Watchers {
		fmt.Printf("watcher %s %q  since %d\n", localapi.FormatNodeID(w.DeviceID), w.About.Name, w.Since)
	}
	for _, x := range s.Sessions {
		fmt.Printf("session %d  %s  %s %q  %s", x.ID, x.Role, localapi.FormatNodeID(x.DeviceID), x.Peer.Name, x.State)
		if len(x.Failure) > 0 && string(x.Failure) != "null" {
			fmt.Printf("  %s", x.Failure)
		}
		if len(x.Granted) > 0 {
			fmt.Printf("  granted %s", strings.Join(x.Granted, ","))
		}
		if x.RouteKind != "" {
			fmt.Printf("  via %s", x.RouteKind)
		}
		if x.State == "connected" {
			if x.PQ {
				fmt.Printf("  pq")
			} else {
				fmt.Printf("  classical")
			}
		}
		fmt.Println()
	}
}

// watch reads a controller session's media like the GUI's viewer does and
// prints what arrives: the stream, frames per second and bitrate. With a
// snapshot path it also decodes the frames (the viewer's decoder) and saves
// the last picture; with actions it sends them as the viewer's action bar
// does and prints the host's reports.
func watch(socket string, id uint64, d time.Duration, snapshot, quality string, fpsCap int, codec, click, typed, keys string, keysEvery time.Duration, actions string, display int) error {
	ctx, cancel := context.WithTimeout(context.Background(), d+10*time.Second)
	defer cancel()
	conn, err := localapi.NewClient(socket).Media(ctx, id)
	if err != nil {
		return err
	}
	defer conn.Close()
	var lib *core.Lib
	if snapshot != "" {
		// The decoder is tied to this thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if lib, err = core.Load(core.LibraryPath(filepath.Dir(exe))); err != nil {
			return err
		}
	}
	// Like the viewer: ask for a key frame (and the stream description) first.
	if err := localapi.WritePacket(conn, append([]byte{3}, `{"type":"key-frame"}`...)); err != nil {
		return err
	}
	// The host's sound too, counted below.
	if err := localapi.WritePacket(conn, append([]byte{3}, `{"type":"audio","on":true}`...)); err != nil {
		return err
	}
	if quality != "" || fpsCap > 0 {
		body, _ := json.Marshal(map[string]any{"type": "quality", "preset": quality, "fps": fpsCap})
		if err := localapi.WritePacket(conn, append([]byte{3}, body...)); err != nil {
			return err
		}
	}
	if codec != "" {
		body, _ := json.Marshal(map[string]any{"type": "codec", "codec": codec})
		if err := localapi.WritePacket(conn, append([]byte{3}, body...)); err != nil {
			return err
		}
	}
	if click != "" {
		// A press and release at a point of the picture, as the viewer sends
		// them (the session needs control-input).
		var x, y float64
		if _, err := fmt.Sscanf(click, "%f,%f", &x, &y); err != nil {
			return fmt.Errorf("--click wants X,Y as fractions: %w", err)
		}
		go func() {
			time.Sleep(2 * time.Second)
			for _, action := range []string{"move", "down", "up"} {
				body, _ := json.Marshal(map[string]any{"type": "input", "event": map[string]any{"kind": "pointer", "action": action, "button": 0, "x": x, "y": y}})
				_ = localapi.WritePacket(conn, append([]byte{3}, body...))
				time.Sleep(80 * time.Millisecond)
			}
		}()
	}
	if typed != "" || keys != "" {
		// Text, then named keys with their modifiers (ctrl, alt, shift,
		// meta), each pressed and released, as the viewer's Legacy keyboard
		// sends them.
		send := func(ev map[string]any) {
			body, _ := json.Marshal(map[string]any{"type": "input", "event": ev})
			_ = localapi.WritePacket(conn, append([]byte{3}, body...))
			time.Sleep(60 * time.Millisecond)
		}
		go func() {
			time.Sleep(3 * time.Second)
			if typed != "" {
				send(map[string]any{"kind": "text", "text": typed})
			}
			for {
				for k := range strings.SplitSeq(keys, ",") {
					if k == "" {
						continue
					}
					parts := strings.Split(k, "+")
					mods := map[string]bool{}
					for _, m := range parts[:len(parts)-1] {
						mods[m] = true
					}
					for _, down := range []bool{true, false} {
						send(map[string]any{"kind": "key", "key": parts[len(parts)-1], "down": down, "mods": mods})
					}
				}
				if keysEvery <= 0 || ctx.Err() != nil {
					return
				}
				time.Sleep(keysEvery)
			}
		}()
	}
	if display >= 0 {
		body, _ := json.Marshal(map[string]any{"type": "display", "index": display})
		if err := localapi.WritePacket(conn, append([]byte{3}, body...)); err != nil {
			return err
		}
	}
	if actions != "" {
		go func() {
			time.Sleep(2 * time.Second)
			for a := range strings.SplitSeq(actions, ",") {
				fmt.Printf("%s action %s\n", time.Now().Format("15:04:05"), a)
				body, _ := json.Marshal(map[string]any{"type": "action", "action": a})
				_ = localapi.WritePacket(conn, append([]byte{3}, body...))
				time.Sleep(4 * time.Second)
			}
		}()
	}
	_ = conn.SetReadDeadline(time.Now().Add(d))
	var buf []byte
	var dec *core.Decoder
	var pic *image.RGBA
	// fresh: the decoder has not had a key frame yet.
	fresh := false
	frames, bytes, pictures, sounds, soundBytes := 0, 0, 0, 0, 0
	// When sound last came, its longest gap and the gaps over 30 ms: the
	// jitter the viewer's buffer has to cover.
	var soundAt time.Time
	var soundGap time.Duration
	soundLate := 0
	var decodeErr error
	printedDisplays := map[byte]bool{}
	start := time.Now()
	// Each second: the frames that came, the longest gap between two (or
	// since the last), and "stall" when that passed a second while the
	// host says it sent frames ("still" when it sent none: a still screen).
	var pace struct {
		sync.Mutex
		frames, hostFrames, delay, queue int
		transport                        string
		last                             time.Time
		gap, worst                       time.Duration
	}
	pace.last = start
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				pace.Lock()
				gap := max(pace.gap, now.Sub(pace.last))
				n, host, delay, qms, tr := pace.frames, pace.hostFrames, pace.delay, pace.queue, pace.transport
				pace.frames, pace.gap, pace.worst = 0, 0, max(pace.worst, gap)
				pace.Unlock()
				note := ""
				switch {
				case gap > time.Second && host > 0:
					note = " stall"
				case n == 0 && host == 0:
					note = " still"
				}
				extra := ""
				if qms > 0 {
					extra += fmt.Sprintf(", queue %d ms", qms)
				}
				if tr != "" {
					extra += " [" + tr + "]"
				}
				fmt.Printf("%s %d frames, longest gap %d ms, delay %d ms%s%s\n", now.Format("15:04:05"), n, gap.Milliseconds(), delay, extra, note)
			}
		}
	}()
	for {
		p, err := localapi.ReadPacket(conn, buf)
		if err != nil {
			break
		}
		buf = p
		switch {
		case len(p) >= 10 && p[0] == 2:
			now := time.Now()
			pace.Lock()
			pace.frames++
			pace.gap = max(pace.gap, now.Sub(pace.last))
			pace.last = now
			pace.Unlock()
		case len(p) > 0 && p[0] == 4:
			var s struct {
				Frames    int    `json:"frames"`
				Delay     int    `json:"delay_ms"`
				Queue     int    `json:"queue_ms"`
				Transport string `json:"transport"`
			}
			if json.Unmarshal(p[1:], &s) == nil {
				pace.Lock()
				pace.hostFrames, pace.delay, pace.queue, pace.transport = s.Frames, s.Delay, s.Queue, s.Transport
				pace.Unlock()
			}
		}
		switch {
		case len(p) > 0 && p[0] == 1:
			fmt.Printf("stream %s\n", p[1:])
			if lib != nil {
				var s struct{ Width, Height int }
				if json.Unmarshal(p[1:], &s) == nil && s.Width > 0 && s.Height > 0 {
					if dec != nil {
						dec.Close()
					}
					if dec, err = lib.OpenDecoder(p[1:]); err != nil {
						return err
					}
					pic = image.NewRGBA(image.Rect(0, 0, s.Width, s.Height))
					fresh = true
				}
			}
		case len(p) > 0 && p[0] == 4:
			fmt.Println("host", string(p[1:]))
		case len(p) > 0 && (p[0] == 7 || p[0] == 8) && !printedDisplays[p[0]]:
			printedDisplays[p[0]] = true
			fmt.Printf("%s %s\n", map[byte]string{7: "pointer", 8: "displays"}[p[0]], p[1:])
		case len(p) > 0 && p[0] == 9:
			fmt.Printf("%s actions %s\n", time.Now().Format("15:04:05"), p[1:])
		case len(p) > 1 && p[0] == 12:
			sounds++
			soundBytes += len(p) - 1
			if now := time.Now(); !soundAt.IsZero() {
				gap := now.Sub(soundAt)
				soundGap = max(soundGap, gap)
				if gap > 30*time.Millisecond {
					soundLate++
				}
				soundAt = now
			} else {
				soundAt = now
			}
		case len(p) > 0 && p[0] == 11:
			fmt.Printf("codecs %s\n", p[1:])
		case len(p) >= 10 && p[0] == 2:
			frames++
			bytes += len(p) - 10
			// Like the viewer: a new decoder starts at a key frame.
			if fresh && p[1]&1 == 0 {
				continue
			}
			fresh = false
			if dec != nil {
				switch _, _, ok, err := dec.Decode(p[10:], pic.Pix, core.Full); {
				case err != nil && decodeErr == nil:
					decodeErr = err
				case err == nil && ok:
					pictures++
				}
			}
		}
	}
	el := time.Since(start).Seconds()
	fmt.Printf("%d frames in %.1f s: %.1f fps, %.0f kbit/s\n", frames, el, float64(frames)/el, float64(bytes)*8/1000/el)
	pace.Lock()
	fmt.Printf("longest gap between frames %d ms\n", pace.worst.Milliseconds())
	pace.Unlock()
	fmt.Printf("%d sound packets (%d ms, %.0f bytes each), longest gap %d ms, %d gaps over 30 ms\n", sounds, sounds*10, float64(soundBytes)/float64(max(sounds, 1)), soundGap.Milliseconds(), soundLate)
	if dec != nil {
		dec.Close()
		fmt.Printf("%d pictures decoded\n", pictures)
		if decodeErr != nil {
			fmt.Printf("first decoding error: %v\n", decodeErr)
		}
		if pictures > 0 {
			f, err := os.Create(snapshot)
			if err != nil {
				return err
			}
			defer f.Close()
			return png.Encode(f, pic)
		}
	}
	return nil
}

// screenshot saves the first whole picture of a controller session's
// screen as a PNG file, decoded as the viewer decodes it.
// Inputs: id, the session (`connect` printed it); out, the file; display,
// the host's display to show first (-1: the one shown).
// Side effects: opens the session's media for a few seconds; writes out.
// Notes: the host sends a key frame on request, so a still screen still
// gives a picture; ten seconds without one is a failure.
func screenshot(socket string, id uint64, out string, display int) error {
	if id == 0 || out == "" {
		return errors.New("pass --id and --out")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := localapi.NewClient(socket).Media(ctx, id)
	if err != nil {
		return err
	}
	defer conn.Close()
	// The decoder is tied to this thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	lib, err := core.Load(core.LibraryPath(filepath.Dir(exe)))
	if err != nil {
		return err
	}
	if display >= 0 {
		body, _ := json.Marshal(map[string]any{"type": "display", "index": display})
		if err := localapi.WritePacket(conn, append([]byte{3}, body...)); err != nil {
			return err
		}
	}
	if err := localapi.WritePacket(conn, append([]byte{3}, `{"type":"key-frame"}`...)); err != nil {
		return err
	}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var (
		buf []byte
		dec *core.Decoder
		pic *image.RGBA
		// started: the decoder has had its key frame.
		started bool
	)
	defer func() {
		if dec != nil {
			dec.Close()
		}
	}()
	for {
		p, err := localapi.ReadPacket(conn, buf)
		if err != nil {
			return fmt.Errorf("no picture came: %w", err)
		}
		buf = p
		switch {
		case len(p) > 0 && p[0] == 1:
			// A stream description: a new decoder, which waits for a key frame.
			var s struct{ Width, Height int }
			if json.Unmarshal(p[1:], &s) != nil || s.Width <= 0 || s.Height <= 0 {
				continue
			}
			if dec != nil {
				dec.Close()
			}
			if dec, err = lib.OpenDecoder(p[1:]); err != nil {
				return err
			}
			pic, started = image.NewRGBA(image.Rect(0, 0, s.Width, s.Height)), false
		case len(p) >= 10 && p[0] == 2 && dec != nil && (started || p[1]&1 != 0):
			started = true
			_, _, ok, err := dec.Decode(p[10:], pic.Pix, core.Full)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			f, err := os.Create(out)
			if err != nil {
				return err
			}
			if err := png.Encode(f, pic); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if jsonOut {
				return printJSON(map[string]any{"file": out, "width": pic.Rect.Dx(), "height": pic.Rect.Dy()})
			}
			fmt.Printf("%s (%d×%d)\n", out, pic.Rect.Dx(), pic.Rect.Dy())
			return nil
		}
	}
}

// devices lists the devices this one connected to, newest first: each
// one's Device ID, name, system, when it was last connected, its kept
// addresses and the route chosen.
func devices(socket string) error {
	resp, err := localapi.NewClient(socket).Do(context.Background(), localapi.Request{Type: localapi.RequestStatus})
	if err != nil {
		return err
	}
	recent := resp.Status.Recent
	if jsonOut {
		return printJSON(recent)
	}
	for _, r := range recent {
		fmt.Printf("%s %q  %s  last %s\n", localapi.FormatNodeID(r.DeviceID), r.About.Name, r.About.OS, time.Unix(r.Last, 0).Format(time.DateTime))
		prefer := r.Prefer
		if prefer == "" {
			prefer = "auto"
		}
		fmt.Printf("  route %s", prefer)
		for _, rt := range r.Routes {
			fmt.Printf(", %s", rt.Address)
		}
		fmt.Println()
	}
	return nil
}
