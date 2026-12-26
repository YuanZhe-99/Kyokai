package engine

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

const (
	assistantSettingsFile = "assistant.json"
	kyokaiAppID           = "com.yuanzhe.kyokai"
	kyokaiAppName         = "Kyokai"
	kyokaiServiceName     = "kyokai"
	kyokaiDataPort        = uint16(47310)
	legacyHostnamePrefix  = "kyokai-"
)

// persistedAssistantSettings is stored in <stateDir>/assistant.json (zero secrets).
type persistedAssistantSettings struct {
	UseAppAssistant         bool `json:"use_app_assistant"`
	KeepLegacyHostBroadcast bool `json:"keep_legacy_host_broadcast"`
}

// assistantPeerSync matches kyokai-core's assistant.sync / assistant.routes peer schema.
type assistantPeerSync struct {
	NetworkID   string   `json:"network_id,omitempty"`
	PublicNetID string   `json:"public_net_id,omitempty"`
	Direct      bool     `json:"direct"`
	Verified    bool     `json:"verified"`
	NodeID      string   `json:"node_id"`
	LegacyID    string   `json:"legacy_id,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Endpoints   []string `json:"endpoints"`
	NetworkKind string   `json:"network_kind,omitempty"`
	RTTMS       int      `json:"rtt_ms,omitempty"`
	ViaSOCKS5   bool     `json:"via_socks5,omitempty"`
}

// assistantSyncPayload matches kyokai-core's assistant.sync RPC schema.
type assistantSyncPayload struct {
	Enabled         bool                `json:"enabled"`
	Connected       bool                `json:"connected"`
	Dataplane       string              `json:"dataplane,omitempty"`
	CallerRouted    bool                `json:"caller_routed,omitempty"`
	SOCKS5ByNetwork map[string]string   `json:"socks5_by_network"`
	DNSAddr         string              `json:"dns_addr,omitempty"`
	InboundLoopback bool                `json:"inbound_loopback,omitempty"`
	InboundOverlay  bool                `json:"inbound_overlay,omitempty"`
	OverlayLocalIPs []string            `json:"overlay_local_ips,omitempty"`
	OverlayCIDRs    []string            `json:"overlay_cidrs,omitempty"`
	PausedProfiles  []string            `json:"paused_profiles"`
	Suspended       bool                `json:"suspended,omitempty"`
	MeshHostname    string              `json:"mesh_hostname,omitempty"`
	Peers           []assistantPeerSync `json:"peers,omitempty"`
	DirectEndpoints []string            `json:"direct_endpoints"`
}

// assistantSyncReply captures the actual bound inbound host port returned by
// kyokai-core's assistant.sync handler.
type assistantSyncReply struct {
	portPresent      bool
	InboundPort      uint16          `json:"inbound_port"`
	CoreGeneration   uint64          `json:"core_generation"`
	InboundProtocols []string        `json:"inbound_protocols"`
	InboundError     string          `json:"inbound_error"`
	StoppedProfiles  map[string]bool `json:"stopped_profiles"`
}

// UnmarshalJSON distinguishes a native listener withdrawal from a legacy omitted port.
func (r *assistantSyncReply) UnmarshalJSON(data []byte) error {
	type reply assistantSyncReply
	var wire struct {
		reply
		Port json.RawMessage `json:"inbound_port"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = assistantSyncReply(wire.reply)
	if wire.Port == nil {
		return nil
	}
	r.portPresent = true
	return json.Unmarshal(wire.Port, &r.InboundPort)
}

// assistantConfig configures an assistantManager instance.
type assistantConfig struct {
	StateDir          string
	RunMode           string
	ControllerOnly    bool
	NodeID            string
	LegacyID          string
	DisplayName       string
	Client            *bridge.Client
	CallCore          func(method string, params, out any) error
	OnConnect         func()
	OnChange          func()
	Logf              func(format string, args ...any)
	ArbitratorOpts    arbitrator.Options
	IdleGrace         time.Duration
	InitialForeground *bool
	CloseBridge       func()
	DisableLAN        bool
	LANService        *landisc.Service
	LANConfig         *landisc.Config
	ProbeEndpoint     func(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr string) (peerdisc.ProbedIdentity, error)
}

// assistantManager coordinates zero-polling EasyTier MyGo App Network Assistant
// lifecycle (bridge.Manager), unified Channel 1 + Channel 3 LAN mDNS discovery
// (peerdisc.Engine), duplicate-network arbitration (arbitrator.Arbitrator),
// dynamic-port propagation, and Android BackgroundSuspend idle power saving.
type assistantManager struct {
	commitMu       sync.Mutex // serializes native full snapshots and incremental route updates
	lanMu          sync.Mutex // orders publication, withdrawal and discovery shutdown
	publishLAN     func(uint16, string, string, map[string]string) error
	withdrawLAN    func() error
	proxyMu        sync.Mutex
	stateVersion   uint64
	syncedProxies  map[string]string
	stateDir       string
	runMode        string
	controllerOnly bool
	client         *bridge.Client
	callCore       func(method string, params, out any) error
	onConnect      func()
	onChange       func()
	logf           func(format string, args ...any)
	closeBridge    func()
	arb            *arbitrator.Arbitrator
	mgr            *bridge.Manager
	disc           *peerdisc.Engine

	mu                    sync.Mutex
	parentCtx             context.Context
	syncCancel            context.CancelFunc
	started               bool
	closed                bool
	useAppAssistant       bool
	keepLegacyBroadcast   bool
	servingHost           bool
	byAddressOn           bool
	hasControllerSessions bool
	unattendedHost        bool
	suspended             bool
	foreground            bool

	nodeID       string
	selfIDAtomic atomic.Pointer[nodeid.NodeID]
	legacyID     string
	displayName  string
	hostPort     uint16

	connected         bool
	hubStatus         *bridge.Status
	hubPeers          []bridge.PeerRecord
	resolvedPeers     map[string]bridge.PeerRecord
	resolvedUntil     time.Time
	routeTimer        *time.Timer
	routeDeadline     time.Time
	coreRetry         assistantRetry
	lanRetry          assistantRetry
	discSnap          peerdisc.Snapshot
	discSnapBuilt     bool
	arbitrationSeq    uint64
	arbDebounce       time.Duration
	arbTimer          *time.Timer
	evals             map[string]arbitrator.Evaluation
	pausedProfiles    []string
	serviceRegistered bool
	leaseHeldOnHub    bool
	directEndpoints   []string
	lastDirectAt      time.Time
	directRefreshing  bool
	lastSyncJSON      []byte
	coreGeneration    uint64
	loopbackTCPPort   uint16 // Explicit TCP receipt for an Assistant IPv4 loopback request.
	registeredTCPPort uint16 // Port acknowledged by the current bridge registration.
	inboundProtocols  []string
	inboundError      string
	lastErr           string
	lastSvcSig        string
	lastLANAdSig      string
	lanUnconfirmed    bool
	sessionLeaseDrop  func()
	unattendedDrop    func()
	proxies           map[assistantProxyKey]*assistantProxy
	syncCh            chan struct{}
}

// newAssistantManager loads persisted assistant settings (applying desktop vs
// Android defaults) and constructs a zero-polling assistantManager ready for Start.
func newAssistantManager(cfg assistantConfig) *assistantManager {
	client := cfg.Client
	if client == nil {
		client = bridge.NewDefaultClient()
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	onChange := cfg.OnChange
	if onChange == nil {
		onChange = func() {}
	}
	closeBridge := cfg.CloseBridge
	if closeBridge == nil {
		closeBridge = androidhost.CloseBridge
	}
	// Defaults: UseAppAssistant=true everywhere; KeepLegacyHostBroadcast=true on
	// Desktop hosts, false on Android controller-only builds.
	settings := persistedAssistantSettings{
		UseAppAssistant:         true,
		KeepLegacyHostBroadcast: !cfg.ControllerOnly,
	}
	if cfg.StateDir != "" {
		var saved persistedAssistantSettings
		if ok, err := fsutil.ReadJSON(filepath.Join(cfg.StateDir, assistantSettingsFile), &saved); ok && err == nil {
			settings = saved
			if cfg.ControllerOnly {
				settings.KeepLegacyHostBroadcast = false
			}
		}
	}

	initFG := true
	if cfg.InitialForeground != nil {
		initFG = *cfg.InitialForeground
	} else if cfg.ControllerOnly {
		initFG = androidhost.IsForeground()
	}

	bgPolicy := bridge.BackgroundSuspend
	if !cfg.ControllerOnly {
		bgPolicy = bridge.BackgroundPassiveInbound
	}

	m := &assistantManager{
		stateDir:            cfg.StateDir,
		runMode:             cfg.RunMode,
		controllerOnly:      cfg.ControllerOnly,
		nodeID:              cfg.NodeID,
		legacyID:            cfg.LegacyID,
		displayName:         strings.TrimSpace(cfg.DisplayName),
		client:              client,
		callCore:            cfg.CallCore,
		onConnect:           cfg.OnConnect,
		onChange:            onChange,
		logf:                logf,
		closeBridge:         closeBridge,
		arb:                 arbitrator.New(cfg.ArbitratorOpts),
		useAppAssistant:     settings.UseAppAssistant,
		keepLegacyBroadcast: settings.KeepLegacyHostBroadcast,
		byAddressOn:         !cfg.ControllerOnly,
		foreground:          initFG,
		resolvedPeers:       map[string]bridge.PeerRecord{},
		evals:               map[string]arbitrator.Evaluation{},
		discSnap:            peerdisc.Snapshot{ByNetwork: map[string][]peerdisc.DiscoveredPeer{}},
		syncCh:              make(chan struct{}, 1),
	}
	if parsed, err := nodeid.Parse(cfg.NodeID); err == nil {
		m.selfIDAtomic.Store(&parsed)
	}

	probeFn := cfg.ProbeEndpoint
	if probeFn == nil && cfg.CallCore != nil {
		probeFn = m.probeKyokaiEndpoint
	}
	m.disc = peerdisc.New(peerdisc.Config{
		Service:      kyokaiServiceName,
		AppID:        kyokaiAppID,
		SelfNodeID:   m.selfNodeID,
		BridgeClient: client,
		EnableLAN:    !cfg.DisableLAN,
		LANService:   cfg.LANService,
		LANConfig:    cfg.LANConfig,
		DefaultPorts: []uint16{kyokaiDataPort},
		ParseCustomHostname: func(raw string) (peerdisc.HostIdentity, bool) {
			if hi, ok := peerdisc.ParseMeshHostname(raw); ok {
				return hi, true
			}
			return peerdisc.HostIdentity{}, false
		},
		ProbeEndpoint: probeFn,
	})
	m.publishLAN = m.disc.SetLocalAdvertisement
	m.withdrawLAN = m.disc.StopLocalAdvertisement

	m.arbDebounce = cfg.ArbitratorOpts.Debounce
	if m.arbDebounce <= 0 {
		m.arbDebounce = arbitrator.DefaultDisconnectDebounce
	}
	m.mgr = bridge.NewManager(bridge.ManagerConfig{
		Client:            client,
		AppID:             kyokaiAppID,
		AppName:           kyokaiAppName,
		InitialForeground: initFG,
		BackgroundPolicy:  bgPolicy,
		Disabled:          true, // enabled in Start(ctx) so construction opens zero sockets
		IdleGrace:         cfg.IdleGrace,
		ListenFilter: func(st bridge.Status) bool {
			return dataplaneNeedsSOCKS5(&st)
		},
		OnInbound:     m.handleInboundConn,
		OnUpdate:      m.handleManagerUpdate,
		OnIdleSuspend: m.handleIdleSuspend,
		OnClose:       m.closeBridge,
		OnWake:        m.handleWake,
	})

	return m
}
