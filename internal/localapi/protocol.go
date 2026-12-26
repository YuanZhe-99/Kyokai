// Package localapi is the protocol between the GUI (and `kyokai-svc ctl`)
// and the engine, adapted from Easytier-MyGo. The engine owns the device
// identity and the host role; clients read state and send commands.
//
// Transport: a Unix domain socket (AF_UNIX also on Windows),
// newline-delimited JSON. A request names the protocol version; a mismatch
// fails instead of guessing. Most requests are one request and one
// response; a session (RequestSessionAttach) keeps its connection open and
// receives pushed status until either side closes it.
package localapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// ProtocolVersion is bumped when a request or response changes meaning.
const ProtocolVersion = 2

// SocketEnv overrides the socket path (tests, development).
const SocketEnv = "KYOKAI_SOCKET"

// UserSocketPath is the No privileges engine's per-user socket:
// $KYOKAI_SOCKET, else the user's temporary directory (%TEMP% on Windows,
// a per-user folder under $TMPDIR on macOS, $XDG_RUNTIME_DIR on Linux) +
// kyokai/engine[-profile].sock.
func UserSocketPath(profile string) string {
	if p := os.Getenv(SocketEnv); p != "" {
		return p
	}
	name := "engine.sock"
	if profile != "" {
		name = "engine-" + profile + ".sock"
	}
	return filepath.Join(userRuntimeDir(), "kyokai", name)
}

// RequestType enumerates the engine's commands.
type RequestType string

const (
	RequestStatus               RequestType = "status"                     // identity summary, never a secret
	RequestPasswordReveal       RequestType = "password.reveal"            // the temporary password, for the host's own GUI
	RequestPasswordRegenerate   RequestType = "password.regenerate"        // a new temporary password
	RequestNetworkGet           RequestType = "network.get"                // the first network's settings without the secret (an older GUI, ctl)
	RequestNetworkSet           RequestType = "network.set"                // the first network's new settings (Request.Network)
	RequestNetworkProfiles      RequestType = "network.profiles"           // every network kept, without the secrets
	RequestNetworkProfileSet    RequestType = "network.profile.set"        // add or change a network (Request.Profile)
	RequestNetworkProfileRemove RequestType = "network.profile.remove"     // forget a network (Request.Profile's ID)
	RequestNetworkDirect        RequestType = "network.direct"             // try direct paths in every network (Request.Direct)
	RequestNetworkRestart       RequestType = "network.restart"            // restart a joined network's node (Request.Profile's ID): it announces this device afresh
	RequestPermanentSet         RequestType = "password.set_permanent"     // set or remove the permanent password (Request.Permanent)
	RequestConnect              RequestType = "session.connect"            // start a session with a device (Request.Connect)
	RequestIdentify             RequestType = "session.identify"           // which device answers at an address (Request.Address → Response.DeviceID or Response.Failure)
	RequestDeviceRemove         RequestType = "device.remove"              // take a host off Home: end its sessions from here, forget its key and saved password (Request.DeviceID)
	RequestClose                RequestType = "session.close"              // end a session (Request.ID)
	RequestDecide               RequestType = "request.decide"             // answer a host confirmation (Request.Decide)
	RequestTrustedList          RequestType = "trusted.list"               // the trusted devices
	RequestTrustedRemove        RequestType = "trusted.remove"             // forget a trusted device (Request.Key)
	RequestHostForget           RequestType = "host.forget"                // forget a pinned host key (Request.DeviceID)
	RequestForgetPassword       RequestType = "password.forget_saved"      // forget the password saved for a host (Request.DeviceID)
	RequestIdentityExport       RequestType = "identity.export"            // an encrypted identity backup (Request.Backup.Passphrase)
	RequestIdentityImport       RequestType = "identity.import"            // restore an identity backup (Request.Backup)
	RequestIdentityReset        RequestType = "identity.reset"             // a new identity and Device ID
	RequestNameSet              RequestType = "device.set_name"            // this device's friendly name (Request.Name; "" follows the computer's name) and whether it shows in the networks (Request.PublishName)
	RequestAccessSettings       RequestType = "access.settings"            // which passwords open this host (Request.PasswordMode), whether a password admits without asking (Request.WithoutAsking) and connections by address (Request.ByAddress)
	RequestAgentRestart         RequestType = "helper.agent_restart"       // the helper's session agent starts anew (macOS counts new privacy grants only then)
	RequestStartOver            RequestType = "secrets.start_over"         // the saved identity cannot be unlocked: move it aside and keep a new one
	RequestPermission           RequestType = "system.permission"          // ask the system for a privacy permission (Request.Permission: "screen", "accessibility" or "keychain"; macOS)
	RequestPasswordGrants       RequestType = "access.password_grants"     // what a correct password grants without asking (Request.Grants)
	RequestProtect              RequestType = "protect.set"                // protected mode on (needs a permanent password) or off (with it) (Request.Protect); while on, the engine serves only the status, confirmations, disconnecting, quitting and what the GUI sends as it attaches
	RequestLogs                 RequestType = "logs.set"                   // keep no logs, crash traces or connection history (Request.LogsOff), or keep them again; the GUI sends it as it attaches and when the setting changes
	RequestLogsRead             RequestType = "logs.read"                  // the engine's logs (its own, the helper's and its agent's) as text (Response.Document); owner or operator only
	RequestCaptureShow          RequestType = "capture.show"               // whether captures show Kyokai's windows (Request.Show); hidden until a GUI says otherwise
	RequestInputKyokai          RequestType = "input.kyokai"               // whether a person's remote input may reach Kyokai's windows (Request.KyokaiInput); refused until a GUI says otherwise
	RequestKyokaiShown          RequestType = "kyokai.shown"               // whether one of Kyokai's windows shows on a Wayland desktop (Request.Shown): the picture holds and input waits while it does
	RequestSoundSource          RequestType = "sound.source"               // the sound to share (Request.SoundSource): "" what the computer plays, else an input device's id
	RequestSoundDevices         RequestType = "sound.devices"              // the input devices that may be shared (Response.SoundDevices)
	RequestNanokvmDevices       RequestType = "nanokvm.devices"            // this computer's capture cards and serial ports, for its NanoKVM USB (Response.NanokvmDevices)
	RequestBackground           RequestType = "helper.background"          // the helper serves from boot (Request.Background) or only while a GUI is attached
	RequestStoreExport          RequestType = "store.export"               // the whole store sealed for this device's other engine (Request.Backup.Passphrase → Response.Document)
	RequestStoreImport          RequestType = "store.import"               // take over a store this device's other engine sealed (Request.Backup)
	RequestStoreClear           RequestType = "store.clear"                // forget the moved store and stop: the other engine holds it now
	RequestHelperRemove         RequestType = "helper.remove"              // the helper removes itself, its state included (macOS), after the store moved out
	RequestHelperUpdate         RequestType = "helper.update"              // the helper installs the signed bundle in Request.From and restarts
	RequestLegacyAIClear        RequestType = "ai.legacy.clear"            // remove legacy AI files, conversation history and API keys left by Kyokai 1.1.x
	RequestMedia                RequestType = "session.media"              // a controller session's media (Request.ID); the connection then carries packets
	RequestSessionAttach        RequestType = "session.attach"             // streaming; see package doc
	RequestKeysList             RequestType = "keys.list"                  // this device's sign-in keys, public parts only (Response.Keys)
	RequestKeysAdd              RequestType = "keys.add"                   // keep a sign-in key (Request.LoginKey, its private part towards the engine only)
	RequestKeysRemove           RequestType = "keys.remove"                // forget a sign-in key (Request.LoginKey.ID)
	RequestKeysSign             RequestType = "keys.sign"                  // sign an SSH user-auth request with a kept key (Request.Sign → Response.Signature); owner or operator only
	RequestAuthorizedList       RequestType = "authorized.list"            // the keys that can connect to this device (Response.Authorized)
	RequestAuthorizedAdd        RequestType = "authorized.add"             // let a public key connect (Request.Authorized)
	RequestAuthorizedRemove     RequestType = "authorized.remove"          // stop a public key connecting (Request.Authorized.ID)
	RequestAuthorizedSet        RequestType = "authorized.set"             // turn a key that can connect on or off, keeping it (Request.Authorized.ID, .Off)
	RequestCredentialsGet       RequestType = "credentials.get"            // a device's saved sign-in for one service (Request.DeviceID, Request.Service → Response.Credentials), at a client's sign-in only; owner or operator only
	RequestCredentialsSet       RequestType = "credentials.set"            // save a device's sign-in for one service (Request.DeviceID, Request.Credentials)
	RequestCredentialsForget    RequestType = "credentials.forget"         // forget one service's saved sign-in (Request.DeviceID, Request.Service), or all of them (no Service)
	RequestWatchSet             RequestType = "watch.set"                  // watch these hosts' status for a while (Request.Watch, some slowly: Request.WatchSlow): a lease the GUI renews
	RequestRoutesSet            RequestType = "routes.set"                 // change a known host's routes: add or remove an address, choose the route (Request.Routes)
	RequestRoutesProbe          RequestType = "routes.probe"               // look at these known hosts' addresses in the background (Request.Probe); the status shows what was found
	RequestTunnelOpen           RequestType = "tunnel.open"                // a tunnel to a device's own service (Request.Tunnel); the connection then carries its bytes
	RequestNetworkLatencyFirst  RequestType = "network.latency_first"      // prefer the lowest-latency route in every network (Request.LatencyFirst)
	RequestNetworkTransport     RequestType = "network.transport"          // preferred session transport: auto, quic, kcp, tcp (Request.Transport)
	RequestNetworkUDPFEC        RequestType = "network.udp_fec"            // EasyTier UDP FEC policy: auto, on, off (Request.UDPFEC)
	RequestNetworkBackend       RequestType = "network.backend"            // run every network on an official EasyTier core, or Kyokai Network (Request.EasyTier)
	RequestNetworkAssistant     RequestType = "network.assistant"          // configure EasyTier MyGo App Network Assistant integration (Request.Assistant)
	RequestAssistantStatus      RequestType = "assistant.status"           // inspect live EasyTier MyGo App Network Assistant status and shared networks
	RequestAssistantRefresh     RequestType = "assistant.refresh"          // on-demand refresh of Channel 1 overlay probes + Channel 3 LAN mDNS discovery
	RequestCores                RequestType = "cores.list"                 // the official EasyTier cores downloaded and downloadable
	RequestCoreInstall          RequestType = "cores.install"              // download an official EasyTier core (Request.Tag)
	RequestStoreForgetMove      RequestType = "store.forget_move"          // a parked engine (its store moved out) starts over with a new identity
	RequestCloseControllers     RequestType = "sessions.close_controllers" // end this engine's controller sessions (a GUI that quits)
	RequestClipboardMine        RequestType = "clipboard.mine"             // the clipboard holds what this device itself put there (Request.Digest)
	RequestAndroidClipboard     RequestType = "android.clipboard"          // Android: push text or PNG bytes copied on this device to the core
	RequestShutdown             RequestType = "shutdown"
)

// ErrorCode classifies a failed request for clients that react to it.
type ErrorCode string

const (
	CodeUnknown  ErrorCode = "unknown-request"
	CodeInternal ErrorCode = "internal"
	CodeInvalid  ErrorCode = "invalid" // the request's parameters were refused; Error says why
)

// Request is one line from a client.
type Request struct {
	// StatusVisible opts session.attach into visibility updates. Omission means visible.
	StatusVisible     *bool       `json:"status_visible,omitempty"`
	VisibilityChanges <-chan bool `json:"-"`
	Version           int         `json:"version"`
	Type              RequestType `json:"type"`
	// Network carries the settings of RequestNetworkSet.
	Network *NetworkSettings `json:"network,omitempty"`
	// Profile is the network RequestNetworkProfileSet adds or changes, or
	// (its ID) the one RequestNetworkProfileRemove forgets.
	Profile *NetworkChange `json:"profile,omitempty"`
	// Direct is RequestNetworkDirect's: try direct paths in every network.
	Direct *bool `json:"direct,omitempty"`
	// Permanent sets (a password) or removes (nil Password) the permanent
	// password.
	Permanent *PermanentPassword `json:"permanent,omitempty"`
	Connect   *ConnectRequest    `json:"connect,omitempty"`
	Decide    *Decision          `json:"decide,omitempty"`
	// ID names a session (RequestClose).
	ID uint64 `json:"id,omitempty"`
	// Key names a trusted device by its device key (RequestTrustedRemove).
	Key string `json:"key,omitempty"`
	// DeviceID names a host or the expected source identity on RequestStoreClear.
	DeviceID string `json:"device_id,omitempty"`
	// Fingerprint pins the full device key on RequestStoreClear when available.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Name is the friendly name of RequestNameSet, and PublishName whether
	// it shows in the networks before any login; nil keeps either.
	Name        *string `json:"name,omitempty"`
	PublishName *bool   `json:"publish_name,omitempty"`
	// From is the app folder whose signed bundle RequestHelperUpdate
	// installs.
	From string `json:"from,omitempty"`
	// PasswordMode ("temporary", "permanent", "both", "none"), WithoutAsking
	// and RequirePQ are RequestAccessSettings' (empty or nil: unchanged).
	PasswordMode  string `json:"password_mode,omitempty"`
	WithoutAsking *bool  `json:"without_asking,omitempty"`
	RequirePQ     *bool  `json:"require_pq,omitempty"`
	// ByAddress replaces whether and from where this host accepts
	// connections by address (RequestAccessSettings).
	ByAddress *ByAddress `json:"by_address,omitempty"`
	// ServicePorts sets the ports of this host's SSH, Remote Desktop and
	// VNC (RequestAccessSettings; 0: the standard port).
	ServicePorts *ServicePorts `json:"service_ports,omitempty"`
	// Nanokvm sets the NanoKVM USB this host offers
	// (RequestAccessSettings).
	Nanokvm *Nanokvm `json:"nanokvm,omitempty"`
	// Address is the IP address or domain name RequestIdentify dials.
	Address string `json:"address,omitempty"`
	// Permission names what RequestPermission asks the system for.
	Permission string `json:"permission,omitempty"`
	// Grants are the permissions of RequestPasswordGrants (empty: none).
	Grants *[]string `json:"grants,omitempty"`
	// Protect is RequestProtect's.
	Protect *ProtectRequest `json:"protect,omitempty"`
	// LogsOff is RequestLogs': true keeps no logs, crash traces or
	// connection history (and deletes the logs written).
	LogsOff *bool `json:"logs_off,omitempty"`
	// Show is RequestCaptureShow's: true lets captures see Kyokai's
	// windows ("Hide Kyokai from capture" off).
	Show *bool `json:"show,omitempty"`
	// KyokaiInput is RequestInputKyokai's: true lets a person's remote input
	// reach Kyokai's windows ("Hide Kyokai from capture" off; never while a
	// confirmation waits).
	KyokaiInput *bool `json:"kyokai_input,omitempty"`
	// Shown is RequestKyokaiShown's: true while one of Kyokai's windows
	// shows on a Wayland desktop, where it cannot be left out of the
	// picture or kept from input.
	Shown *bool `json:"shown,omitempty"`
	// SoundSource is RequestSoundSource's: "" for what the computer
	// plays, else an input device's id.
	SoundSource *string `json:"sound_source,omitempty"`
	// Background chooses Background service (true) or Follow GUI
	// (RequestBackground).
	Background *bool `json:"background,omitempty"`
	// Backup carries the passphrase (and for an import the document).
	Backup *IdentityBackup `json:"backup,omitempty"`
	// LoginKey is RequestKeysAdd's key, or (its ID) RequestKeysRemove's.
	LoginKey *LoginKey `json:"login_key,omitempty"`
	// Sign is RequestKeysSign's.
	Sign *SignRequest `json:"sign,omitempty"`
	// Authorized is RequestAuthorizedAdd's key, or (its ID)
	// RequestAuthorizedRemove's, or (its ID and Off) RequestAuthorizedSet's.
	Authorized *AuthorizedKey `json:"authorized,omitempty"`
	// Service names a service ("ssh", "rdp", "vnc") of the credential
	// requests.
	Service string `json:"service,omitempty"`
	// Credentials are RequestCredentialsSet's.
	Credentials *Credentials `json:"credentials,omitempty"`
	// Watch are the Device IDs RequestWatchSet watches (empty: none), and
	// WatchSlow those of them at the slow pace (Home hidden; an older
	// engine watches them all at the usual pace).
	Watch     *[]string `json:"watch,omitempty"`
	WatchSlow *[]string `json:"watch_slow,omitempty"`
	// Routes is RequestRoutesSet's change.
	Routes *RoutesChange `json:"routes,omitempty"`
	// Probe are the Device IDs RequestRoutesProbe looks at (16 at most).
	Probe *[]string `json:"probe,omitempty"`
	// Tunnel is RequestTunnelOpen's.
	Tunnel *TunnelRequest `json:"tunnel,omitempty"`
	// LatencyFirst is RequestNetworkLatencyFirst's.
	LatencyFirst *bool `json:"latency_first,omitempty"`
	// Transport is RequestNetworkTransport's ("auto", "quic", "kcp", "tcp").
	Transport *string `json:"transport,omitempty"`
	// UDPFEC is RequestNetworkUDPFEC's ("auto", "on", "off").
	UDPFEC *string `json:"udp_fec,omitempty"`
	// EasyTier is RequestNetworkBackend's: the official core's tag, or
	// empty for Kyokai Network; Tag is RequestCoreInstall's.
	EasyTier *string `json:"easytier,omitempty"`
	// Assistant configures EasyTier MyGo App Network Assistant integration
	// (RequestNetworkAssistant).
	Assistant *AssistantSettings `json:"assistant,omitempty"`
	Tag       string             `json:"tag,omitempty"`
	// Replace lets RequestStoreImport replace an identity that has history.
	Replace bool `json:"replace,omitempty"`
	// MovedTo is where RequestStoreClear's store went ("helper" or "user").
	MovedTo string `json:"moved_to,omitempty"`
	// Digest is RequestClipboardMine's: the SHA-256 of the clipboard's
	// content, lowercase hex.
	Digest string `json:"digest,omitempty"`
	// ClipboardText and ClipboardPNG are RequestAndroidClipboard's text or
	// base64 PNG image copied on the Android device.
	ClipboardText *string `json:"clipboard_text,omitempty"`
	ClipboardPNG  string  `json:"clipboard_png,omitempty"`
}

// LoginKey is one of this device's sign-in keys. Private is set only in a
// request towards the engine and is never returned.
type LoginKey struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// Type is "ml-dsa-65", "rsa", "ecdsa-p256", "ecdsa-p384" (or legacy stored
	// "ed25519"); ML-DSA-65 signs in to Kyokai (new Ed25519 keys are refused),
	// classical SSH types to SSH.
	Type string `json:"type,omitempty"`
	// Public is the Kyokai ML-DSA-65 or OpenSSH public key line.
	Public string `json:"public,omitempty"`
	// Private is the 32-byte ML-DSA-65 seed or PKCS#8 DER, base64.
	Private *string `json:"private,omitempty"`
	Added   int64   `json:"added,omitempty"` // Unix seconds
}

// SignRequest asks the engine to sign an SSH user-auth request with a kept
// key: the session id and the request's fields, never arbitrary data.
type SignRequest struct {
	KeyID string `json:"key_id"`
	// Algorithm is the SSH signature algorithm ("rsa-sha2-256", "rsa-sha2-512",
	// "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", or legacy "ssh-ed25519").
	Algorithm string `json:"algorithm"`
	// Data is the exact SSH user-auth request to sign, base64.
	Data string `json:"data"`
}

// AuthorizedKey is a public key that can connect to this device.
type AuthorizedKey struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	// Public is the Kyokai ML-DSA-65 public key line (or a legacy stored Ed25519 line).
	Public string `json:"public,omitempty"`
	Added  int64  `json:"added,omitempty"` // Unix seconds
	Last   int64  `json:"last,omitempty"`  // Unix seconds, its last sign-in
	// Off: the host's user turned it off; it signs in no one.
	Off bool `json:"off,omitempty"`
}

// Credentials are a device's saved sign-in for one of its services.
// Password travels only in a request, and in Response.Credentials to the
// engine's owner at a client's sign-in.
type Credentials struct {
	// Method is how the GUI signs in, remembered with Remember ("key",
	// "password", "account", "none"); empty asks first.
	Method   string  `json:"method,omitempty"`
	User     string  `json:"user,omitempty"`
	Domain   string  `json:"domain,omitempty"`
	Password *string `json:"password,omitempty"`
	// KeyID names a kept sign-in key to use instead of a password (SSH).
	KeyID string `json:"key_id,omitempty"`
	// HostKey is the SSH server's key pinned on first use (authorized_keys
	// form).
	HostKey string `json:"host_key,omitempty"`
}

// TunnelRequest opens a tunnel to a device's own service.
type TunnelRequest struct {
	DeviceID string `json:"device_id"`
	// Address dials that IP address or domain name alone.
	Address string `json:"address,omitempty"`
	// Route is "auto", "assistant", "kyokai", "network" (legacy) or one of the
	// host's addresses; empty: the route chosen for the host.
	Route string `json:"route,omitempty"`
	// Service is "ssh", "rdp" or "vnc".
	Service string `json:"service"`
}

// IdentityBackup is an identity backup document and its passphrase.
type IdentityBackup struct {
	Document   string `json:"document,omitempty"`
	Passphrase string `json:"passphrase"`
}

// PermanentPassword is the request body of RequestPermanentSet.
type PermanentPassword struct {
	Password *string `json:"password"`
}

// ConnectRequest asks the engine to start a session with a device.
type ConnectRequest struct {
	DeviceID string `json:"device_id"`
	// Password is the host's password; empty uses the one saved for the
	// host, or else asks the host's user without one.
	Password string   `json:"password"`
	Want     []string `json:"want,omitempty"`
	// Remember keeps the password for this host once it accepts the login.
	Remember bool `json:"remember,omitempty"`
	// Address dials this IP address or domain name (with or without a
	// port) alone, typed for this connection; the device there must prove
	// to be DeviceID, and the known host keeps the address.
	Address string `json:"address,omitempty"`
	// Route is "auto", "assistant", "kyokai", "network" (legacy) or one of the
	// host's addresses; empty: the route chosen for the host (doc/en-us/networking.md, "Routes").
	Route string `json:"route,omitempty"`
	// Nanokvm asks for the computer wired to the host's NanoKVM USB
	// instead of its desktop (Want is then PermUseNanokvm alone); to this
	// device's own Device ID, its own NanoKVM, opened without a network
	// session.
	Nanokvm bool `json:"nanokvm,omitempty"`
	// TakeOver, opening this device's own NanoKVM, ends a controller's
	// session of it; without it the engine answers KvmInUse while one is
	// connected.
	TakeOver bool `json:"take_over,omitempty"`
}

// KvmInUse is the error RequestConnect answers when this device's own
// NanoKVM is in a controller's use (ConnectRequest.TakeOver).
const KvmInUse = "nanokvm-in-use"

// Nanokvm is the NanoKVM USB a host's user offers
// (doc/en-us/remote-services.md, "NanoKVM USB"): whether, and its capture
// card's and serial port's ids as NanokvmDevices lists them.
type Nanokvm struct {
	On     bool   `json:"on"`
	Video  string `json:"video"`
	Serial string `json:"serial"`
	// Layout is the wired computer's keyboard layout, which typed text
	// follows: "us" (empty), "uk", "de" or "fr".
	Layout string `json:"layout,omitempty"`
}

// NanokvmPort is a capture card or a serial port of this computer: what
// opens it, its name, and whether it looks like a NanoKVM USB's.
type NanokvmPort struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Nanokvm bool   `json:"nanokvm"`
}

// NanokvmDevices are this computer's capture cards and serial ports, with
// the pair that looks like one NanoKVM USB (nil when none does).
type NanokvmDevices struct {
	Video     []NanokvmPort `json:"video"`
	Serial    []NanokvmPort `json:"serial"`
	Suggested *Nanokvm      `json:"suggested"`
}

// ProtectRequest turns protected mode on, or off with the permanent
// password.
type ProtectRequest struct {
	On       bool   `json:"on"`
	Password string `json:"password,omitempty"`
}

// ServicePorts are the loopback ports of a host's SSH, Remote Desktop and
// VNC, which its user sets (doc/en-us/remote-services.md); 0 is the
// standard port.
type ServicePorts struct {
	SSH int `json:"ssh,omitempty"`
	RDP int `json:"rdp,omitempty"`
	VNC int `json:"vnc,omitempty"`
}

// ByAddress is whether a host accepts connections by address (TCP/UDP on
// this computer's own addresses, port 47310), the source address ranges it
// accepts them from, an optional user-configured external announced DDNS/URL,
// and the clean direct endpoints currently advertised to authenticated peers.
type ByAddress struct {
	On     bool     `json:"on"`
	Ranges []string `json:"ranges"`
	// Announced is an optional external hostname, IP, or URL (normalized to
	// host or host:port) shared with authenticated peers when On is true.
	Announced string `json:"announced,omitempty"`
	// Endpoints are the proxy-clean direct addresses currently advertised to
	// authenticated peers (status only; empty when On is false).
	Endpoints []string `json:"endpoints,omitempty"`
	// Port is where it listens, 0 when it does not (status only).
	Port int `json:"port,omitempty"`
	// Error says why it could not listen (status only).
	Error string `json:"error,omitempty"`
}

// Decision answers a host confirmation; Permissions are the granted ones.
type Decision struct {
	ID          uint64   `json:"id"`
	Allow       bool     `json:"allow"`
	Permissions []string `json:"permissions,omitempty"`
}

// Permission names, as the wire and the core spell them.
const (
	PermViewScreen   = "view-screen"
	PermControlInput = "control-input"
	PermClipboard    = "clipboard"
	PermFiles        = "files"
	PermHearSound    = "hear-sound"
	PermSeeStatus    = "see-status"  // a quiet status watcher (needs the host's "status" feature)
	PermUseSSH       = "use-ssh"     // a tunnel to the host's own SSH (needs "tunnel")
	PermUseRDP       = "use-rdp"     // a tunnel to the host's own Remote Desktop
	PermUseVNC       = "use-vnc"     // a tunnel to the host's own VNC or Screen Sharing
	PermUseNanokvm   = "use-nanokvm" // the computer wired to the host's NanoKVM USB (needs "nanokvm")
)

// AllPermissions in the order the interface lists them.
var AllPermissions = []string{PermViewScreen, PermControlInput, PermClipboard, PermFiles, PermHearSound, PermSeeStatus, PermUseSSH, PermUseRDP, PermUseVNC, PermUseNanokvm}

// Response is one line from the engine: an answer, or a pushed frame of a
// session.
type Response struct {
	Version  int       `json:"version"`
	OK       bool      `json:"ok"`
	Code     ErrorCode `json:"code,omitempty"`
	Error    string    `json:"error,omitempty"`
	Status   *Status   `json:"status,omitempty"`
	Password string    `json:"password,omitempty"`
	// Network answers RequestNetworkGet and RequestNetworkSet.
	Network *NetworkSettings `json:"network,omitempty"`
	// Networks answers the requests about the networks kept.
	Networks *NetworkProfiles `json:"networks,omitempty"`
	// Assistant answers RequestNetworkAssistant and RequestAssistantStatus.
	Assistant *AssistantStatus `json:"assistant,omitempty"`
	// Cores answers RequestCores and RequestCoreInstall.
	Cores *Cores `json:"cores,omitempty"`
	// ID answers RequestConnect: the new session's id.
	ID uint64 `json:"id,omitempty"`
	// DeviceID answers RequestIdentify: the device at the address, else
	// Failure says why there is none: "unreachable", "incompatible",
	// "broken" (not a Kyokai device) or "self" (this device).
	DeviceID string `json:"device_id,omitempty"`
	Failure  string `json:"failure,omitempty"`
	// Trusted answers RequestTrustedList.
	Trusted []TrustedDevice `json:"trusted,omitempty"`
	// Document answers RequestIdentityExport: the encrypted backup, and
	// RequestLogsRead: the logs.
	Document string `json:"document,omitempty"`
	// SoundDevices answers RequestSoundDevices.
	SoundDevices []SoundDevice `json:"sound_devices,omitempty"`
	// NanokvmDevices answers RequestNanokvmDevices.
	NanokvmDevices *NanokvmDevices `json:"nanokvm_devices,omitempty"`
	// Keys answers RequestKeysList (public parts only).
	Keys []LoginKey `json:"keys,omitempty"`
	// Signature answers RequestKeysSign: the SSH signature blob, base64.
	Signature string `json:"signature,omitempty"`
	// Authorized answers RequestAuthorizedList.
	Authorized []AuthorizedKey `json:"authorized,omitempty"`
	// Credentials answers RequestCredentialsGet.
	Credentials *Credentials `json:"credentials,omitempty"`

	// encoded is the whole line as Encode made it, written unchanged.
	encoded []byte
}

// Encode marshals resp once, for a handler that pushes the same frame to
// several sessions: the server writes the returned Response's bytes as
// they are instead of marshalling it again for each session.
// Returns: the Response carrying its encoding, which Encoded returns.
func Encode(resp Response) (Response, error) {
	resp.Version = ProtocolVersion
	resp.encoded = nil
	b, err := json.Marshal(resp)
	if err != nil {
		return Response{}, err
	}
	resp.encoded = b
	return resp, nil
}

// Encoded is the line Encode made, or nil for a Response it did not make.
func (r Response) Encoded() []byte { return r.encoded }

// marshal is the line to write for r: its encoding when Encode made one.
func (r Response) marshal() ([]byte, error) {
	if r.encoded != nil {
		return r.encoded, nil
	}
	r.Version = ProtocolVersion
	return json.Marshal(r)
}

// TrustedDevice is a controller this host accepted before.
type TrustedDevice struct {
	Key      string   `json:"key"`
	DeviceID string   `json:"device_id"`
	First    int64    `json:"first"` // Unix seconds
	Last     int64    `json:"last"`
	Granted  []string `json:"granted"`
	// About is what the controller last said about itself.
	About About `json:"about"`
}

// About is what a device says about itself after a login: a friendly
// name, its maker and model, and its system ("windows", "macos"). It is a
// claim of the other device, shown beside its Device ID, never proof.
type About struct {
	Name  string `json:"name"`
	Maker string `json:"maker"`
	Model string `json:"model"`
	OS    string `json:"os"`
}

// HostRequest is a controller waiting for this host's user to confirm.
type HostRequest struct {
	ID       uint64 `json:"id"`
	DeviceID string `json:"device_id"`
	// Known: the controller's key was accepted before. NewKey: its Device ID
	// is known with another key.
	Known  bool `json:"known"`
	NewKey bool `json:"new_key"`
	// Password: the controller proved a password and asks for more than
	// a password grants; false: it asks without one.
	Password bool     `json:"password"`
	Want     []string `json:"want"`
	// About is what the controller says about itself.
	About About `json:"about"`
	// Key names the sign-in key the controller proved, if any.
	Key string `json:"key,omitempty"`
	// Service is a tunnel request's service, empty otherwise.
	Service string `json:"service,omitempty"`
}

// RecentDevice is a host this device connected to.
type RecentDevice struct {
	DeviceID string `json:"device_id"`
	// LegacyID is the retained 9-digit Kyokai 1.5 ID when this known host
	// has been promoted in-place to a unified 16-hex NodeID.
	LegacyID string `json:"legacy_id,omitempty"`
	Last     int64  `json:"last"` // Unix seconds
	// About is what the host said about itself in the last session.
	About About `json:"about"`
	// SavedPassword says whether a password is saved for the host (never
	// the password).
	SavedPassword bool `json:"saved_password,omitempty"`
	// Routes are the addresses it is reached at besides the virtual networks,
	// NetworkRoute how Kyokai Network went, AssistantRoute how EasyTier MyGo
	// went, and Prefer the route chosen by hand (empty: Auto; "assistant";
	// "kyokai" or legacy "network"; or one of Routes' addresses).
	Routes         []Route    `json:"routes,omitempty"`
	NetworkRoute   RouteStats `json:"network_route"`
	AssistantRoute RouteStats `json:"assistant_route"`
	Prefer         string     `json:"prefer,omitempty"`
	// Saved says what is kept for the host (flags only, never a secret).
	Saved Saved `json:"saved"`
	// Features are what the host announced in its last session
	// ("key-login", "tunnel", "status", "input-sync"); none from 0.4.0.
	Features []string `json:"features,omitempty"`
}

// Saved says which sign-ins this device keeps for a host.
type Saved struct {
	Password bool `json:"password,omitempty"`
	Key      bool `json:"key,omitempty"`
	SSH      bool `json:"ssh,omitempty"`
	RDP      bool `json:"rdp,omitempty"`
	VNC      bool `json:"vnc,omitempty"`
}

// SessionInfo is one session of this device, live or recently finished.
type SessionInfo struct {
	ID   uint64 `json:"id"`
	Role string `json:"role"` // "host" or "controller"
	// DeviceID is the other device.
	DeviceID string `json:"device_id"`
	// State is "connecting", "confirming", "connected", "reconnecting",
	// "closed" or "failed".
	State string `json:"state"`
	// Failure says why a session failed: a name, or {"refused": reason}.
	Failure     json.RawMessage `json:"failure,omitempty"`
	Granted     []string        `json:"granted"`
	PeerVersion string          `json:"peer_version"`
	PeerSource  string          `json:"peer_source"`
	// Peer is what the other device said about itself after the login.
	Peer About `json:"peer"`
	// Features is what the peer announced in its session hello.
	Features []string `json:"features,omitempty"`
	// PQ reports whether this session negotiated hybrid post-quantum key
	// exchange (ML-KEM-1024); PQIdentity whether the peer also authenticated
	// an ML-DSA-65 device identity key.
	PQ         bool `json:"pq,omitempty"`
	PQIdentity bool `json:"pq_identity,omitempty"`
	// Service is a tunnel's service ("ssh", "rdp", "vnc"), empty for a
	// desktop session.
	Service string `json:"service,omitempty"`
	// Route is a controller session's current route: an address, or empty
	// over the Kyokai network (nil for a host's sessions).
	Route *string `json:"route,omitempty"`
	// RouteKind classifies the active controller session transport source
	// ("kyokai", "assistant-easytier", "assistant-tailscale", or "direct").
	RouteKind string `json:"route_kind,omitempty"`
	// RestartNetwork is, on a failed controller session, the id of the network
	// that announces the host yet carried none of its connections (a one-way
	// route), which its user may restart (RequestNetworkRestart).
	RestartNetwork string `json:"restart_network,omitempty"`
}

// SoundDevice is an input device the host may share instead of what it
// plays: its system id and name.
type SoundDevice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// NetworkSettings are the first EasyTier network the engine keeps, as an
// older GUI and ctl set it (RequestNetworkGet, RequestNetworkSet).
type NetworkSettings struct {
	// Servers are standard EasyTier server URLs, tried in order.
	Servers []string `json:"servers"`
	Name    string   `json:"name"`
	// Secret is set only in a request; nil keeps the stored secret.
	Secret *string `json:"secret,omitempty"`
	// HasSecret and WeakSecret describe the stored secret in a response.
	HasSecret  bool `json:"has_secret,omitempty"`
	WeakSecret bool `json:"weak_secret,omitempty"`
	// Direct tries hole-punched paths and UPnP (Windows Firewall may ask);
	// nil in a request keeps the current choice. The helper always does.
	Direct *bool `json:"direct,omitempty"`
}

// NetworkProfiles are the EasyTier networks the engine keeps, joined or
// not, and whether every one tries direct paths (always in the helper).
type NetworkProfiles struct {
	Direct bool `json:"direct"`
	// LatencyFirst prefers the lowest-latency route over the fewest hops.
	LatencyFirst bool `json:"latency_first,omitempty"`
	// Transport is the preferred session transport ("auto", "quic", "kcp", "tcp").
	Transport string `json:"transport,omitempty"`
	// UDPFEC is the EasyTier UDP FEC policy ("auto", "on", "off").
	UDPFEC   string           `json:"udp_fec,omitempty"`
	Profiles []NetworkProfile `json:"profiles"`
	// EasyTier is the official EasyTier core every network runs on, by its
	// tag; empty runs Kyokai Network, the embedded node.
	EasyTier string `json:"easytier,omitempty"`
	// UseAppAssistant enables integrating with EasyTier MyGo's App Network
	// Assistant when available (default true).
	UseAppAssistant bool `json:"use_app_assistant"`
	// KeepLegacyHostBroadcast keeps Kyokai's standalone EasyTier node active
	// for <= 1.5 legacy controller discovery on desktop hosts even when
	// EasyTier MyGo already shares the same network (default true on desktop,
	// false on Android controller-only).
	KeepLegacyHostBroadcast bool `json:"keep_legacy_host_broadcast"`
}

// AssistantSettings updates the engine's EasyTier MyGo App Network Assistant
// preferences (RequestNetworkAssistant); nil fields preserve current values.
type AssistantSettings struct {
	UseAppAssistant         *bool `json:"use_app_assistant,omitempty"`
	KeepLegacyHostBroadcast *bool `json:"keep_legacy_host_broadcast,omitempty"`
}

// AssistantStatus reports live EasyTier MyGo App Network Assistant state,
// shared EasyTier/Tailscale overlay networks, visible Kyokai peers, and
// proxy-clean local direct endpoints. It never carries secrets.
type AssistantStatus struct {
	// Enabled mirrors the UseAppAssistant preference (default true).
	Enabled bool `json:"enabled"`
	// KeepLegacyHostBroadcast mirrors the desktop legacy 1.5 broadcast switch.
	KeepLegacyHostBroadcast bool `json:"keep_legacy_host_broadcast"`
	// Connected reports whether EasyTier MyGo's bridge is currently reachable.
	Connected bool `json:"connected"`
	// HubNodeID is the connected assistant hub's canonical 16-hex NodeID.
	HubNodeID string `json:"hub_node_id,omitempty"`
	// Dataplane is "tun", "userspace_socks5", "android_vpn", "android_userspace",
	// "standby", or "" when disconnected.
	Dataplane string `json:"dataplane,omitempty"`
	// NetworkMode is the hub's reported network mode (e.g. "fusion", "easytier", "tailscale").
	NetworkMode string `json:"network_mode,omitempty"`
	// CallerRouted reports whether the hub's OS TUN/VPN routes Kyokai directly.
	CallerRouted bool `json:"caller_routed,omitempty"`
	// AndroidNoVPNCoexistence is true when Android is bridging over userspace
	// Binder socketpair (coexisting with third-party VPNs) instead of VpnService.
	AndroidNoVPNCoexistence bool `json:"android_no_vpn_coexistence,omitempty"`
	// ServiceRegistered reports whether Kyokai's host service (dynamic port,
	// preferring 47310) is currently registered with EasyTier MyGo.
	ServiceRegistered bool `json:"service_registered,omitempty"`
	// LeaseActive reports whether Kyokai currently holds a standby keep-awake lease.
	LeaseActive bool `json:"lease_active,omitempty"`
	// HostPort is the actual bound host TCP/UDP port (47310 when free, or OS
	// fallback port when 47310 is occupied by another process).
	HostPort int `json:"host_port,omitempty"`
	// SharedNetworks lists EasyTier and Tailscale networks reported by the hub.
	SharedNetworks []AssistantNetwork `json:"shared_networks,omitempty"`
	// LANDevices lists remote Kyokai hosts discovered on the local network via
	// Channel 3 (_mygo._tcp.local. LAN mDNS).
	LANDevices []NetworkDevice `json:"lan_devices,omitempty"`
	// Peers lists remote peers discovered across the hub's shared networks.
	Peers []AssistantPeer `json:"peers,omitempty"`
	// DirectEndpoints lists proxy-clean local direct addresses (LAN, .local,
	// overlay) filtered via MyGo-Network/netaddr.
	DirectEndpoints []string `json:"direct_endpoints,omitempty"`
	// Error reports a non-fatal assistant warning (empty when not installed).
	Error string `json:"error,omitempty"`
}

// AssistantNetwork describes one EasyTier or Tailscale network provided by the
// EasyTier MyGo App Network Assistant using only its non-reversible PublicNetID.
type AssistantNetwork struct {
	ID             string          `json:"id"`
	Kind           string          `json:"kind"` // "easytier" or "tailscale"
	Name           string          `json:"name"`
	PublicNetID    string          `json:"public_net_id,omitempty"`
	Connected      bool            `json:"connected"`
	SelfIPv4       string          `json:"self_ipv4,omitempty"`
	SelfIPv6       string          `json:"self_ipv6,omitempty"`
	MagicDNSDomain string          `json:"magic_dns_domain,omitempty"`
	ScopedDomain   string          `json:"scoped_domain,omitempty"`
	PeerCount      int             `json:"peer_count,omitempty"`
	Devices        []NetworkDevice `json:"devices,omitempty"`
}

// AssistantPeer describes one remote device visible through EasyTier MyGo.
type AssistantPeer struct {
	Verified     bool     `json:"verified,omitempty"` // Unexpired service probe, independent of application authentication.
	NodeID       string   `json:"node_id"`
	LegacyID     string   `json:"legacy_id,omitempty"`
	DisplayName  string   `json:"display_name,omitempty"`
	IPv4s        []string `json:"ipv4s,omitempty"`
	IPv6s        []string `json:"ipv6s,omitempty"`
	ScopedDomain string   `json:"scoped_domain,omitempty"`
	NetworkKinds []string `json:"network_kinds,omitempty"`
	RTTMS        int      `json:"rtt_ms,omitempty"`
	HasKyokai    bool     `json:"has_kyokai,omitempty"`
}

// NetworkProfile is one network kept: its ID, the name shown for it (empty:
// its network name), its servers and EasyTier network name, its secret as
// HasSecret and WeakSecret only, and whether this device joins it.
type NetworkProfile struct {
	ID         string   `json:"id"`
	Label      string   `json:"label"`
	Servers    []string `json:"servers"`
	Name       string   `json:"name"`
	HasSecret  bool     `json:"has_secret"`
	WeakSecret bool     `json:"weak_secret"`
	Joined     bool     `json:"joined"`
	// TOML is the official core's own options for this network (never
	// its servers, name or secret); Options are the keys it sets, which
	// switching back to Kyokai Network removes.
	TOML    string   `json:"toml,omitempty"`
	Options []string `json:"options,omitempty"`
	// PublicNetID is the non-reversible 32-hex netkey.PublicID digest computed
	// inside the core for duplicate-network arbitration against EasyTier MyGo.
	PublicNetID string `json:"public_net_id,omitempty"`
	// PausedByAssistant mirrors kyokai-core's paused_by_assistant state.
	PausedByAssistant bool `json:"paused_by_assistant,omitempty"`
	// DelegatedToAssistant is true when EasyTier MyGo already connects this
	// network and Kyokai's standalone node is paused to avoid duplicate meshes.
	DelegatedToAssistant bool `json:"delegated_to_assistant,omitempty"`
	// LegacyBroadcastActive is true on desktop hosts when EasyTier MyGo shares
	// this network while Kyokai keeps passive legacy 1.5 hostname broadcast on.
	LegacyBroadcastActive bool `json:"legacy_broadcast_active,omitempty"`
	// MatchedAssistantNetworkID is the matching EasyTier MyGo network ID.
	MatchedAssistantNetworkID string `json:"matched_assistant_network_id,omitempty"`
}

// NetworkChange adds a network (no ID: Servers and Name needed, joined
// unless Joined says otherwise) or changes one, where nil or empty fields
// keep their values (the secret too).
type NetworkChange struct {
	ID      string   `json:"id,omitempty"`
	Label   *string  `json:"label,omitempty"`
	Servers []string `json:"servers,omitempty"`
	Name    *string  `json:"name,omitempty"`
	// Secret travels only towards the engine.
	Secret *string `json:"secret,omitempty"`
	Joined *bool   `json:"joined,omitempty"`
	// TOML replaces the official core's options (EasyTier chosen only).
	TOML *string `json:"toml,omitempty"`
}

// Cores are the official EasyTier cores: those downloaded, and those
// that can be for this system (empty, with Error, when GitHub did not
// answer).
type Cores struct {
	Installed []string      `json:"installed"`
	Releases  []CoreRelease `json:"releases,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// CoreRelease is an official core that can be downloaded.
type CoreRelease struct {
	Tag        string `json:"tag"`
	Prerelease bool   `json:"prerelease,omitempty"`
}

// NetworkNode is how EasyTier nodes are doing: all of them together, or one
// network's.
type NetworkNode struct {
	// State is "off", "connecting", "online" or "error".
	State string `json:"state"`
	// Error says why the node stopped (State "error").
	Error string `json:"error,omitempty"`
	// Address is the node's virtual IPv4 address once assigned.
	Address string `json:"address,omitempty"`
	// NAT is the detected NAT type ("unknown" until STUN answers).
	NAT string `json:"nat,omitempty"`
	// ListenPort is where other devices' nodes connect to this one
	// directly (direct connections on), 0 when it does not listen.
	ListenPort int             `json:"listen_port,omitempty"`
	Devices    []NetworkDevice `json:"devices,omitempty"`
	// Unreachable says why other devices cannot reach this one through an
	// official EasyTier core (its loopback port taken), while it still
	// reaches them.
	Unreachable string `json:"unreachable,omitempty"`
}

// NetworkStatus is the engine's EasyTier nodes as they are now: all of
// them together — online when one is, each device once by its best path,
// the address of the first network online — and each network's.
type NetworkStatus struct {
	NetworkNode
	Networks []NetworkState `json:"networks,omitempty"`
}

// NetworkState is one kept network's node: State "off" while it is not
// joined.
type NetworkState struct {
	ID string `json:"id"`
	// Label is the name it is shown by (its network name when it has none).
	Label  string `json:"label"`
	Joined bool   `json:"joined"`
	// PublicNetID is the non-reversible 32-hex arbitration digest for this profile.
	PublicNetID string `json:"public_net_id,omitempty"`
	// PausedByAssistant mirrors kyokai-core's paused_by_assistant state.
	PausedByAssistant bool `json:"paused_by_assistant,omitempty"`
	// DelegatedToAssistant reports that EasyTier MyGo owns this network and
	// Kyokai's standalone node is paused.
	DelegatedToAssistant bool `json:"delegated_to_assistant,omitempty"`
	// LegacyBroadcastActive reports that EasyTier MyGo shares this network while
	// desktop legacy 1.5 host broadcast remains active.
	LegacyBroadcastActive bool `json:"legacy_broadcast_active,omitempty"`
	// MatchedAssistantNetworkID is the hub network ID matched via PublicNetID.
	MatchedAssistantNetworkID string `json:"matched_assistant_network_id,omitempty"`
	NetworkNode
}

// ChannelPath records a peer's reachability over one specific virtual network
// channel (either Kyokai's built-in EasyTier network or EasyTier MyGo Assistant)
// so route selectors can present both channels independently while
// NetworkStatus.Devices keeps a single deduplicated summary per peer.
type ChannelPath struct {
	Verified    bool   `json:"verified,omitempty"` // Discovery alone does not establish service reachability.
	Path        string `json:"path"`               // "direct" or "relay"
	LatencyMS   int    `json:"latency_ms"`
	NetworkKind string `json:"network_kind,omitempty"` // "easytier" or "tailscale" for Assistant
	LAN         bool   `json:"lan,omitempty"`
}

// NetworkDevice is another Kyokai device the network routes to. Its
// DeviceID is what the device announces: a hint, never proof of identity.
type NetworkDevice struct {
	DeviceID string `json:"device_id"`
	// LegacyID is the peer's 9-digit legacy Kyokai ID when known alongside a
	// unified 16-hex NodeID.
	LegacyID  string `json:"legacy_id,omitempty"`
	Path      string `json:"path"` // "direct" or "relay"
	LatencyMS int    `json:"latency_ms"`
	// Source identifies discovery provenance: "" / "kyokai" (standalone mesh)
	// or "assistant" (EasyTier MyGo App Network Assistant).
	Source string `json:"source,omitempty"`
	// NetworkKind is "easytier" or "tailscale" when Source == "assistant".
	NetworkKind string `json:"network_kind,omitempty"`
	// KyokaiPath retains the peer's built-in Kyokai Network reachability even
	// when EasyTier MyGo Assistant wins the primary summary fields above.
	KyokaiPath *ChannelPath `json:"kyokai_path,omitempty"`
	// AssistantPath retains the peer's EasyTier MyGo Assistant reachability
	// even when built-in Kyokai Network wins the primary summary fields above.
	AssistantPath *ChannelPath `json:"assistant_path,omitempty"`
	// Tunnel is the active underlay tunnel protocol ("udp", "tcp", "quic", etc.).
	Tunnel string `json:"tunnel,omitempty"`
	// LossRate is the EasyTier peer-link ping loss rate in percent.
	LossRate float32 `json:"loss_rate,omitempty"`
	// FECActive reports whether EasyTier UDP FEC is active on the link.
	FECActive bool `json:"fec_active,omitempty"`
	// FECRecovered is the cumulative packet recovery count for EasyTier UDP FEC.
	FECRecovered uint64 `json:"fec_recovered,omitempty"`
	// Name is the friendly name the device shows in its networks before any
	// login, if it does: its claim, shown beside its Device ID.
	Name string `json:"name,omitempty"`
	// LAN: the path is relayed, yet the device is on this device's LAN
	// (one of its interface addresses in one of this device's subnets).
	LAN bool `json:"lan,omitempty"`
}

// Status is the engine's state: product and ABI version, the device
// identity and how secrets are kept. It never holds a secret.
type Status struct {
	SupportsVisibility bool   `json:"supports_visibility,omitempty"`
	Version            string `json:"version"`
	// Build is the engine's build within its version (version.Build).
	Build string `json:"build,omitempty"`
	ABI   int    `json:"abi"`
	// DeviceID is this device's canonical primary ID: the 16-lowercase-hex
	// unified NodeID when available, falling back to LegacyDeviceID otherwise.
	DeviceID string `json:"device_id"`
	// NodeID is this device's deterministic 16-lowercase-hex MyGo NodeID.
	NodeID string `json:"node_id,omitempty"`
	// LegacyDeviceID is the 9-digit Ed25519-derived Kyokai 1.5 Device ID,
	// retained strictly for Settings compatibility display and legacy discovery.
	LegacyDeviceID string `json:"legacy_device_id,omitempty"`
	// PromotedIDs maps legacy 9-digit host IDs to their verified 16-hex NodeIDs
	// so GUIs can migrate saved per-device preferences in-place idempotently.
	PromotedIDs   map[string]string `json:"promoted_ids,omitempty"`
	Fingerprint   string            `json:"fingerprint"`
	PQFingerprint string            `json:"pq_fingerprint,omitempty"`
	StateDir      string            `json:"state_dir"`
	// RunMode is "user" (No privileges) or "helper" (the privileged helper);
	// Background says whether the helper serves from boot (Background
	// service) or only while a GUI is attached (Follow GUI).
	RunMode    string `json:"run_mode"`
	Background bool   `json:"background,omitempty"`
	// Persistence is "os-store", "memory-only", "unreadable" or "denied"
	// (macOS: the Keychain refused the key).
	Persistence string `json:"persistence"`
	// PasswordSerial changes whenever the temporary password does.
	PasswordSerial uint64        `json:"password_serial"`
	Network        NetworkStatus `json:"network"`
	// Assistant reports live EasyTier MyGo App Network Assistant state.
	Assistant *AssistantStatus `json:"assistant,omitempty"`
	// PermanentPassword says whether a permanent password is set.
	PermanentPassword bool `json:"permanent_password"`
	// PasswordGrants are the permissions a correct password grants without
	// asking.
	// Permissions are the system's privacy permissions where it has them
	// (macOS), nil elsewhere.
	Permissions    *Permissions `json:"permissions,omitempty"`
	PasswordGrants []string     `json:"password_grants"`
	// PasswordMode is which passwords open this host ("temporary",
	// "permanent", "both", "none"); WithoutAsking whether an accepted password
	// admits without confirmation.
	PasswordMode  string `json:"password_mode"`
	WithoutAsking bool   `json:"without_asking"`
	// RequirePQ refuses sessions whose peer does not negotiate hybrid
	// post-quantum key exchange (ML-KEM-1024).
	RequirePQ bool `json:"require_pq,omitempty"`
	// ByAddress is whether and from where this host accepts connections
	// by address, and whether it listens.
	ByAddress ByAddress `json:"by_address"`
	// ServicePorts are the ports a tunnel reaches this host's services on
	// (zero from an engine before 0.5.1: the standard ones).
	ServicePorts ServicePorts `json:"service_ports"`
	// Nanokvm is the NanoKVM USB this host offers (nil from an engine
	// before 0.6.8).
	Nanokvm *Nanokvm `json:"nanokvm,omitempty"`
	// LogsOff: this engine keeps no logs, crash traces or connection
	// history (Settings, No logs).
	LogsOff bool `json:"logs_off,omitempty"`
	// Protected: protected mode is on; the GUI hides settings and outgoing
	// connections until the permanent password turns it off.
	Protected bool `json:"protected,omitempty"`
	// LegacyAI reports whether legacy AI files, conversation history or API
	// keys from Kyokai 1.1.x remain on this device until cleaned up.
	LegacyAI bool          `json:"legacy_ai,omitempty"`
	Requests []HostRequest `json:"requests"`
	Sessions []SessionInfo `json:"sessions"`
	// Recent are the hosts this device connected to, newest first.
	Recent []RecentDevice `json:"recent"`
	// Name is the friendly name chosen here ("" follows the computer's
	// name); About is what this device tells its peers; PublishName: the
	// name shows in the networks before any login.
	Name        string `json:"name"`
	About       About  `json:"about"`
	PublishName bool   `json:"publish_name,omitempty"`
	// Watching are the hosts this device watches the status of, with the
	// latest sample; Watchers the devices watching this one.
	Watching []Watched `json:"watching,omitempty"`
	Watchers []Watcher `json:"watchers,omitempty"`
	// Moved: this engine gave its store to the other run mode and is parked
	// ("helper" or "user"); it holds no identity.
	Moved   string    `json:"moved,omitempty"`
	Started time.Time `json:"started"`
}

// Permissions are the macOS privacy permissions the engine needs, as
// granted now.
type Permissions struct {
	// Screen is Screen Recording (capture); a grant counts after Kyokai
	// restarts.
	Screen bool `json:"screen"`
	// Accessibility lets the engine inject input.
	Accessibility bool `json:"accessibility"`
	// Keychain: the Keychain did not refuse the secrets' key; asking for
	// "keychain" opens the store again.
	Keychain bool `json:"keychain"`
}

// ErrNotRunning reports that no engine listens on the socket.
var ErrNotRunning = errors.New("the engine is not running")

// RequestError is a request the engine refused.
type RequestError struct {
	Code    ErrorCode
	Message string
}

func (e *RequestError) Error() string { return e.Message }

// Client talks to one engine socket. Safe for concurrent use.
type Client struct {
	SocketPath string
	Timeout    time.Duration
}

// NewClient returns a client for path.
func NewClient(path string) *Client {
	return &Client{SocketPath: path, Timeout: 15 * time.Second}
}

// Windows AF_UNIX read-deadline probe intervals used to recover missed peer
// close wakeups (golang/go#83125); ignored on Unix.
const (
	rpcEOFProbe    = 200 * time.Millisecond
	attachEOFProbe = time.Second
)

// Do sends one request and returns the response.
// Returns: ErrNotRunning (wrapped) when nothing listens; a *RequestError
// when the engine refused the request.
func (c *Client) Do(ctx context.Context, req Request) (*Response, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeRequest(conn, req); err != nil {
		return nil, err
	}
	resp, err := readResponse(bufio.NewReaderSize(readConn(ctx, conn, rpcEOFProbe), maxResponseSize))
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return resp, err
}

// Attach opens a session. fn receives every pushed status until ctx ends,
// the engine goes away, or fn returns an error.
// Returns: the reason the session ended.
func (c *Client) Attach(ctx context.Context, fn func(*Status) error) error {
	return c.AttachVisible(ctx, nil, nil, fn)
}

// AttachVisible keeps admission and session ownership attached across visibility changes.
// Only peers advertising support receive further NDJSON boolean lines.
// For opted-in clients Timeout covers dialing through the first status only.
func (c *Client) AttachVisible(ctx context.Context, visible *bool, changes <-chan bool, fn func(*Status) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var setup *time.Timer
	if visible != nil && c.Timeout > 0 {
		setup = time.AfterFunc(c.Timeout, func() { cancel(context.DeadlineExceeded) })
		defer setup.Stop()
	}
	conn, err := c.dial(ctx)
	if err != nil {
		if visible != nil && ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeRequest(conn, Request{Type: RequestSessionAttach, StatusVisible: visible}); err != nil {
		if visible != nil && ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	r := bufio.NewReaderSize(readConn(ctx, conn, attachEOFProbe), maxResponseSize)
	for {
		resp, err := readResponse(r)
		if err != nil {
			if ctx.Err() != nil {
				if visible != nil {
					return context.Cause(ctx)
				}
				return ctx.Err()
			}
			return err
		}
		if resp.Status != nil {
			if setup != nil {
				if !setup.Stop() {
					return context.DeadlineExceeded
				}
				setup = nil
			}
			if visible != nil && changes != nil && resp.Status.SupportsVisibility {
				go func(updates <-chan bool) {
					for {
						select {
						case <-ctx.Done():
							return
						case v, ok := <-updates:
							if !ok {
								return
							}
							if writeVisibility(conn, v) != nil {
								_ = conn.Close()
								return
							}
						}
					}
				}(changes)
				changes = nil
			}
			if err := fn(resp.Status); err != nil {
				return err
			}
		}
	}
}

// writeVisibility bounds writes even if the attached server stops reading.
func writeVisibility(conn net.Conn, visible bool) error {
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return json.NewEncoder(conn).Encode(visible)
}

// dial connects to the engine and, for a socket RequireServer names,
// checks the engine's identity before anything is sent.
// Returns: ErrNotRunning (wrapped) when nothing listens;
// ErrUntrustedServer when the wrong program does.
func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.SocketPath)
	if err != nil {
		var opErr *net.OpError
		if errors.Is(err, os.ErrNotExist) || (errors.As(err, &opErr) && opErr.Op == "dial") {
			return nil, fmt.Errorf("%w: %v", ErrNotRunning, err)
		}
		return nil, err
	}
	if check := requiredServer(c.SocketPath); check != nil {
		if p, err := localipc.ServerPeer(conn); err != nil || !check(p) {
			conn.Close()
			return nil, ErrUntrustedServer
		}
	}
	return conn, nil
}

// ErrUntrustedServer reports that the program listening on a socket is not
// the engine RequireServer expects there: nothing was sent to it.
var ErrUntrustedServer = errors.New("the program on Kyokai Helper's socket is not Kyokai Helper")

// servers maps a socket path to the check its engine must pass
// (RequireServer).
var servers sync.Map

// RequireServer makes every Client of the socket at path check, on each
// connection and before sending anything, that ok accepts the identity of
// the process listening there (the privileged helper: SYSTEM or root).
// Side effects: process-wide; the GUI and ctl name the helper's socket.
func RequireServer(path string, ok func(Peer) bool) {
	servers.Store(socketKey(path), ok)
}

// socketKey normalizes a socket's spelling for authentication and endpoint comparison.
func socketKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(path)
	}
	return path
}

// SameSocketPath compares socket names using the same rules as RequireServer.
func SameSocketPath(a, b string) bool { return socketKey(a) == socketKey(b) }

// requiredServer is the check RequireServer set for path, or nil.
func requiredServer(path string) func(Peer) bool {
	if f, ok := servers.Load(socketKey(path)); ok {
		return f.(func(Peer) bool)
	}
	return nil
}

// maxResponseSize bounds one response line.
const maxResponseSize = 1 << 20

func writeRequest(conn net.Conn, req Request) error {
	req.Version = ProtocolVersion
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_, err = conn.Write(append(payload, '\n'))
	return err
}

func readResponse(r *bufio.Reader) (*Response, error) {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return nil, err
	}
	var resp Response
	if err := json.Unmarshal(bytes.TrimSpace(line), &resp); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if resp.Version != ProtocolVersion {
		return nil, fmt.Errorf("protocol version mismatch: engine %d, client %d", resp.Version, ProtocolVersion)
	}
	if !resp.OK {
		return &resp, &RequestError{Code: resp.Code, Message: resp.Error}
	}
	return &resp, nil
}

// Fail builds an error response.
func Fail(code ErrorCode, format string, args ...any) Response {
	return Response{OK: false, Code: code, Error: fmt.Sprintf(format, args...)}
}

// MaxPacket is the largest media packet either side accepts.
const MaxPacket = 32 << 20

// WritePacket writes one media packet: a 4-byte big-endian length, then
// the bytes.
func WritePacket(w io.Writer, p []byte) error {
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(p)))
	bufs := net.Buffers{head[:], p}
	_, err := bufs.WriteTo(w)
	return err
}

// ReadPacket reads one media packet into buf (grown when it is too small).
// Returns: the packet, a slice of the (possibly new) buffer.
func ReadPacket(r io.Reader, buf []byte) ([]byte, error) {
	return ReadPacketLimit(r, buf, MaxPacket)
}

// ReadPacketLimit is ReadPacket refusing packets longer than limit: the
// engine reads a client's packets with the limit of their stream's kind.
func ReadPacketLimit(r io.Reader, buf []byte, limit int) ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint32(head[:]))
	if n > limit {
		return nil, fmt.Errorf("media packet of %d bytes exceeds the limit", n)
	}
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	_, err := io.ReadFull(r, buf)
	return buf, err
}

// Media opens a controller session's media stream: after the engine's
// answer the connection carries packets (ReadPacket / WritePacket) until
// either side closes it.
func (c *Client) Media(ctx context.Context, session uint64) (net.Conn, error) {
	return c.openStream(ctx, Request{Type: RequestMedia, ID: session}, c.Timeout)
}

// Watched is a host whose status this device watches: how the watch goes
// ("connecting", "watching", "no-credential", "unsupported", "refused",
// "offline") and its latest sample, if any.
type Watched struct {
	DeviceID string        `json:"device_id"`
	State    string        `json:"state"`
	Sample   *SystemSample `json:"sample,omitempty"`
	// ReceivedAt is when the sample arrived here (Unix milliseconds): the
	// GUI never shows an old sample as current.
	ReceivedAt int64 `json:"received_at,omitempty"`
}

// Watcher is a device watching this one's status.
type Watcher struct {
	DeviceID string `json:"device_id"`
	About    About  `json:"about"`
	Since    int64  `json:"since"` // Unix seconds
}

// SystemSample is a host's status at one moment (the `system` message).
type SystemSample struct {
	At      int64    `json:"at"` // Unix milliseconds, the host's clock
	UptimeS uint64   `json:"uptime_s"`
	CPU     CPUUse   `json:"cpu"`
	Memory  Usage    `json:"memory"`
	GPU     *GPUUse  `json:"gpu,omitempty"`
	Disk    Usage    `json:"disk"`
	DiskIO  *DiskIO  `json:"disk_io,omitempty"`
	Net     NetRates `json:"net"`
	Battery *Battery `json:"battery,omitempty"`
	// Services are the services listening on the host's loopback ("ssh",
	// "rdp", "vnc").
	Services []string `json:"services,omitempty"`
	// Offers are the permissions the watcher's password or key grants
	// without asking (empty while the host asks for everything).
	Offers []string `json:"offers,omitempty"`
	// Nanokvm says whether the host offers its NanoKVM USB.
	Nanokvm bool `json:"nanokvm,omitempty"`
	// DirectEndpoints are the host's currently advertised clean direct
	// endpoints pushed over authenticated watch sessions.
	DirectEndpoints []string `json:"direct_endpoints,omitempty"`
}

// CPUUse is the processor's load, 0–100, its logical cores, and the
// parts spent in programs (User) and in the system.
type CPUUse struct {
	Usage  float64 `json:"usage"`
	Cores  int     `json:"cores"`
	User   float64 `json:"user"`
	System float64 `json:"system"`
}

// GPUUse is the graphics processor's load, 0–100.
type GPUUse struct {
	Usage float64 `json:"usage"`
}

// Usage is bytes used of a total.
type Usage struct {
	Used  uint64 `json:"used"`
	Total uint64 `json:"total"`
}

// DiskIO is bytes per second read from and written to the disks.
type DiskIO struct {
	ReadBps  uint64 `json:"read_bps"`
	WriteBps uint64 `json:"write_bps"`
}

// NetRates are bytes per second received and sent, and the bytes the
// interfaces' counters hold.
type NetRates struct {
	RxBps   uint64 `json:"rx_bps"`
	TxBps   uint64 `json:"tx_bps"`
	RxTotal uint64 `json:"rx_total"`
	TxTotal uint64 `json:"tx_total"`
}

// Battery is the host's charge and whether it charges.
type Battery struct {
	Percent  int  `json:"percent"`
	Charging bool `json:"charging"`
}

// RoutesChange is RequestRoutesSet's: an address to add or remove, or the
// route to choose ("" Auto, "assistant", "kyokai", legacy "network", or a kept address).
type RoutesChange struct {
	DeviceID string  `json:"device_id"`
	Add      string  `json:"add,omitempty"`
	Remove   string  `json:"remove,omitempty"`
	Prefer   *string `json:"prefer,omitempty"`
}

// Route is an address a known host is reached at: when it was added, how
// earlier sessions went over it, and the latest look at it.
type Route struct {
	Address string `json:"address"`
	// Source identifies route provenance: "manual" (default/empty for
	// user-added routes — never auto-deleted) or "auto" (automatically synced
	// from the authenticated peer).
	Source string `json:"source,omitempty"`
	Added  int64  `json:"added"` // Unix seconds
	RouteStats
	Probe *RouteProbe `json:"probe,omitempty"`
}

// FormatNodeID formats a canonical 16-hex MyGo NodeID as four 4-hex groups
// ("e4a9 1c08 7b3d 2f10"), or a legacy 9-digit Kyokai ID as three 3-digit
// groups ("482 916 735"). Unrecognized inputs are returned trimmed unchanged.
func FormatNodeID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if id, err := nodeid.Parse(s); err == nil {
		return id.Format()
	}
	if target, err := nodeid.ParseTarget(s); err == nil && target.Kind == nodeid.KindLegacyKyokaiID {
		d := target.LegacyID
		return d[0:3] + " " + d[3:6] + " " + d[6:9]
	}
	return s
}

// NormalizeDeviceID canonicalizes a user-supplied device identifier into compact
// 16-lowercase-hex for unified NodeIDs (accepting spaces, hyphens, or "mg:") or
// 9 ASCII digits for legacy Kyokai 1.5 IDs. Other inputs return trimmed unchanged.
func NormalizeDeviceID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if target, err := nodeid.ParseTarget(s); err == nil {
		switch target.Kind {
		case nodeid.KindNodeID:
			return target.NodeID.Hex()
		case nodeid.KindLegacyKyokaiID:
			return target.LegacyID
		}
	}
	return s
}

// RouteStats is what earlier sessions remember of a route.
type RouteStats struct {
	LastOK int64 `json:"last_ok"` // Unix seconds, 0: never
	RTTMS  int   `json:"rtt_ms"`  // moving average, 0: unknown
	KBPS   int   `json:"kbps"`    // the host's settled bitrate, 0: unknown
	Fails  int   `json:"fails"`   // failed dials in a row
}

// RouteProbe is the latest look at an address: its TCP round trip when it
// answered, and State "ok", "unreachable", "other-device", "incompatible"
// or "broken"; At is Unix milliseconds.
type RouteProbe struct {
	RTTMS *int   `json:"rtt_ms,omitempty"`
	State string `json:"state"`
	At    int64  `json:"at"`
}
