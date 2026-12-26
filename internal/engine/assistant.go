package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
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
	SOCKS5Addr      string              `json:"socks5_addr,omitempty"`
	DNSAddr         string              `json:"dns_addr,omitempty"`
	InboundLoopback bool                `json:"inbound_loopback,omitempty"`
	InboundOverlay  bool                `json:"inbound_overlay,omitempty"`
	OverlayLocalIPs []string            `json:"overlay_local_ips,omitempty"`
	OverlayCIDRs    []string            `json:"overlay_cidrs,omitempty"`
	PausedProfiles  []string            `json:"paused_profiles,omitempty"`
	Suspended       bool                `json:"suspended,omitempty"`
	MeshHostname    string              `json:"mesh_hostname,omitempty"`
	Peers           []assistantPeerSync `json:"peers,omitempty"`
	DirectEndpoints []string            `json:"direct_endpoints"`
}

// assistantSyncReply captures the actual bound inbound host port returned by
// kyokai-core's assistant.sync handler.
type assistantSyncReply struct {
	InboundPort uint16 `json:"inbound_port"`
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
	discSnap          peerdisc.Snapshot
	discSnapBuilt     bool
	evals             map[string]arbitrator.Evaluation
	pausedProfiles    []string
	serviceRegistered bool
	leaseHeldOnHub    bool
	directEndpoints   []string
	lastDirectAt      time.Time
	directRefreshing  bool
	lastSyncJSON      []byte
	lastErr           string
	lastSvcSig        string
	lastLANAdSig      string
	sessionLeaseDrop  func()
	unattendedDrop    func()
	proxy             *assistantProxy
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

	arbDebounce := cfg.ArbitratorOpts.Debounce
	if arbDebounce <= 0 {
		arbDebounce = arbitrator.DefaultDisconnectDebounce
	}
	m.mgr = bridge.NewManager(bridge.ManagerConfig{
		Client:            client,
		AppID:             kyokaiAppID,
		AppName:           kyokaiAppName,
		InitialForeground: initFG,
		BackgroundPolicy:  bgPolicy,
		Disabled:          true, // enabled in Start(ctx) so construction opens zero sockets
		IdleGrace:         cfg.IdleGrace,
		ArbitrateDebounce: arbDebounce,
		ListenFilter: func(st bridge.Status) bool {
			return dataplaneNeedsSOCKS5(&st)
		},
		OnInbound:     m.handleInboundConn,
		Arbitrate:     m.arb.ManagerHook(m.arbitratorConfigs, m.applyArbitration),
		OnUpdate:      m.handleManagerUpdate,
		OnIdleSuspend: m.handleIdleSuspend,
		OnWake:        m.handleWake,
	})

	return m
}

// Start activates zero-polling bridge.Manager watching and event-driven core
// sync until ctx is cancelled. Zero periodic polling tickers are spawned.
func (m *assistantManager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.started || m.closed {
		m.mu.Unlock()
		return
	}
	m.started = true
	syncCtx, syncCancel := context.WithCancel(ctx)
	m.parentCtx = syncCtx
	m.syncCancel = syncCancel
	enabled := m.useAppAssistant
	m.mu.Unlock()

	m.mgr.Start(syncCtx)
	m.syncServiceRegistration()
	m.syncActivityLeases()
	m.syncLANAdvertisement()
	m.mgr.SetEnabled(enabled)
	if !enabled {
		m.mgr.TriggerArbitrate()
	}
	go m.syncLoop(syncCtx)
	m.triggerSync()
}

// Close permanently releases bridge sessions, Channel 3 LAN mDNS sockets
// (sending a TTL=0 goodbye packet), activity leases, and the loopback SOCKS5 proxy.
func (m *assistantManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	syncCancel := m.syncCancel
	m.syncCancel = nil
	sessDrop := m.sessionLeaseDrop
	m.sessionLeaseDrop = nil
	unattDrop := m.unattendedDrop
	m.unattendedDrop = nil
	proxy := m.proxy
	m.proxy = nil
	m.mu.Unlock()

	if sessDrop != nil {
		sessDrop()
	}
	if unattDrop != nil {
		unattDrop()
	}
	if syncCancel != nil {
		syncCancel()
	}
	if m.mgr != nil {
		_ = m.mgr.Close()
	}
	if m.disc != nil {
		_ = m.disc.Close()
	}
	if proxy != nil {
		_ = proxy.Close()
	}
}

// Configure updates UseAppAssistant and/or KeepLegacyHostBroadcast, persists
// assistant.json, reconciles immediately, and returns the live AssistantStatus.
func (m *assistantManager) Configure(req localapi.AssistantSettings) (*localapi.AssistantStatus, error) {
	if req.UseAppAssistant == nil && req.KeepLegacyHostBroadcast == nil {
		return nil, errors.New("assistant settings missing")
	}
	m.mu.Lock()
	if req.UseAppAssistant != nil {
		m.useAppAssistant = *req.UseAppAssistant
	}
	if req.KeepLegacyHostBroadcast != nil {
		if m.controllerOnly {
			m.keepLegacyBroadcast = false
		} else {
			m.keepLegacyBroadcast = *req.KeepLegacyHostBroadcast
		}
	}
	saved := persistedAssistantSettings{
		UseAppAssistant:         m.useAppAssistant,
		KeepLegacyHostBroadcast: m.keepLegacyBroadcast,
	}
	enabled := m.useAppAssistant
	started := m.started
	closed := m.closed
	if !enabled {
		m.connected = false
		m.hubStatus = nil
		m.hubPeers = nil
		clear(m.resolvedPeers)
		m.lastErr = ""
		m.lastDirectAt = time.Time{}
	}
	m.lastSyncJSON = nil
	m.mu.Unlock()

	if m.stateDir != "" {
		if err := fsutil.WriteJSON(filepath.Join(m.stateDir, assistantSettingsFile), saved); err != nil {
			return nil, err
		}
	}

	if started && !closed {
		if !enabled {
			m.arb.Reset()
			m.mgr.SetEnabled(false)
			m.mgr.TriggerArbitrate()
		} else {
			m.mgr.SetEnabled(true)
			waitCtx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
			_, _ = m.mgr.EnsureAwake(waitCtx)
			cancel()
			m.mgr.TriggerArbitrate()
		}
		m.reconcileOnce(context.Background())
		m.onChange()
	}
	return m.Snapshot(), nil
}

// Settings returns the current UseAppAssistant and KeepLegacyHostBroadcast flags.
func (m *assistantManager) Settings() (useAppAssistant, keepLegacyBroadcast bool) {
	if m == nil {
		return false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.useAppAssistant, m.keepLegacyBroadcast
}

// SetForeground updates foreground UI visibility on bridge.Manager (driving
// Android BackgroundSuspend after 15s idle grace with zero active sessions, or
// Desktop BackgroundPassiveInbound when no GUI is attached).
func (m *assistantManager) SetForeground(fg bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.foreground == fg {
		m.mu.Unlock()
		return
	}
	m.foreground = fg
	m.mu.Unlock()
	if m.mgr != nil {
		m.mgr.SetForeground(fg)
	}
}

// HubDNSAddr returns the active hub DNS server address when connected and enabled.
func (m *assistantManager) HubDNSAddr() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.useAppAssistant || !m.connected || m.hubStatus == nil {
		return ""
	}
	return m.hubStatus.DNSAddr
}

// SetNodeID hot-updates this device's canonical 16-hex NodeID after runtime
// identity consensus convergence, refreshing Channel 1 service registration,
// Channel 2 mesh hostname, Channel 3 LAN mDNS advertisement, and self-filtering.
func (m *assistantManager) SetNodeID(nodeID string) {
	if m == nil {
		return
	}
	parsed, err := nodeid.Parse(nodeID)
	if err != nil {
		return
	}
	hexID := parsed.Hex()
	m.mu.Lock()
	if m.nodeID == hexID {
		m.mu.Unlock()
		return
	}
	m.nodeID = hexID
	m.selfIDAtomic.Store(&parsed)
	m.discSnapBuilt = false
	m.lastSyncJSON = nil
	m.mu.Unlock()

	m.syncServiceRegistration()
	m.syncLANAdvertisement()
	m.triggerSync()
	m.onChange()
}

// SetLegacyID updates the host's 9-digit legacy ID (for example after an
// identity import or reset) and refreshes ServiceRegistration & LAN metadata.
func (m *assistantManager) SetLegacyID(legacyID string) {
	if m == nil || legacyID == "" {
		return
	}
	m.mu.Lock()
	if m.legacyID == legacyID {
		m.mu.Unlock()
		return
	}
	m.legacyID = legacyID
	m.lastSyncJSON = nil
	m.mu.Unlock()

	m.syncServiceRegistration()
	m.syncLANAdvertisement()
	m.triggerSync()
}

// SetDisplayName updates the host's friendly display name advertised in
// Channel 1 ServiceRegistration metadata and Channel 3 LAN mDNS TXT records.
func (m *assistantManager) SetDisplayName(name string) {
	if m == nil {
		return
	}
	name = strings.TrimSpace(name)
	m.mu.Lock()
	if m.displayName == name {
		m.mu.Unlock()
		return
	}
	m.displayName = name
	m.mu.Unlock()

	m.syncServiceRegistration()
	m.syncLANAdvertisement()
}

// SetHostEndpointState records the host's actual bound TCP/UDP port (47310 or
// dynamic OS fallback) and whether Accept connections by address is enabled,
// propagating changes to Channel 1, Channel 2, Channel 3 LAN mDNS, and detected
// clean local direct endpoints.
func (m *assistantManager) SetHostEndpointState(port uint16, byAddressOn bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	portChanged := port > 0 && m.hostPort != port
	byAddrChanged := !m.controllerOnly && m.byAddressOn != byAddressOn
	if !portChanged && !byAddrChanged {
		m.mu.Unlock()
		return
	}
	if port > 0 {
		m.hostPort = port
	}
	if !m.controllerOnly {
		m.byAddressOn = byAddressOn
	}
	if portChanged {
		m.lastDirectAt = time.Time{}
		m.lastSyncJSON = nil
	}
	m.mu.Unlock()

	m.syncServiceRegistration()
	m.syncLANAdvertisement()
	m.triggerSync()
}

// SetRuntimeState updates host-serving, controller-session, and unattended-host
// activity flags, updating bridge.Manager BackgroundPolicy, ServiceRegistration,
// reference-counted Activity leases, and Channel 3 LAN advertisement immediately.
func (m *assistantManager) SetRuntimeState(servingHost, hasControllerSessions, unattendedHost bool) {
	if m == nil {
		return
	}
	m.mu.Lock()
	changed := m.servingHost != servingHost ||
		m.hasControllerSessions != hasControllerSessions ||
		m.unattendedHost != unattendedHost
	m.servingHost = servingHost
	m.hasControllerSessions = hasControllerSessions
	m.unattendedHost = unattendedHost
	if changed {
		m.lastSyncJSON = nil
	}
	started := m.started
	m.mu.Unlock()

	if !changed {
		return
	}
	if !m.controllerOnly && m.mgr != nil {
		if servingHost {
			m.mgr.SetBackgroundPolicy(bridge.BackgroundPassiveInbound)
		} else {
			m.mgr.SetBackgroundPolicy(bridge.BackgroundSuspend)
		}
	}
	if started {
		m.syncServiceRegistration()
		m.syncActivityLeases()
		m.syncLANAdvertisement()
		m.mgr.TriggerArbitrate()
		m.triggerSync()
	}
}

// NotifyProfilesChanged triggers immediate duplicate-network re-arbitration
// after Kyokai's EasyTier profiles are created, edited, joined, or removed.
func (m *assistantManager) NotifyProfilesChanged() {
	if m == nil {
		return
	}
	if m.mgr != nil {
		m.mgr.TriggerArbitrate()
	}
	m.triggerSync()
}

// NotifyDirectEndpointsChanged invalidates cached direct endpoint detection
// and schedules an immediate refresh and assistant.sync push to kyokai-core.
func (m *assistantManager) NotifyDirectEndpointsChanged() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	m.mu.Unlock()
	m.triggerSync()
}

// RefreshDiscovery runs strictly on-demand Channel 3 LAN mDNS queries in
// parallel with bounded Channel 1 ProbeEndpoint checks across unverified
// overlay peers (zero background timers), updates local direct endpoints,
// pushes newly discovered peers into kyokai-core, and returns the updated
// AssistantStatus snapshot.
func (m *assistantManager) RefreshDiscovery(ctx context.Context) *localapi.AssistantStatus {
	if m == nil {
		return &localapi.AssistantStatus{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rctx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	m.mu.Lock()
	enabled := m.useAppAssistant
	started := m.started
	m.mu.Unlock()

	if enabled && started && m.mgr != nil {
		wakeCtx, wakeCancel := context.WithTimeout(rctx, 800*time.Millisecond)
		_, _ = m.mgr.EnsureAwake(wakeCtx)
		wakeCancel()
	}

	input := m.peerDiscInput()
	snap := m.disc.Refresh(rctx, input)

	m.mu.Lock()
	m.discSnap = snap
	m.discSnapBuilt = true
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	port := m.effectiveHostPortLocked()
	m.mu.Unlock()

	eps := detectCleanDirectEndpoints(rctx, hubCopy, port)
	m.mu.Lock()
	m.directEndpoints = eps
	m.lastDirectAt = time.Now()
	m.mu.Unlock()

	m.pushCoreSync(rctx)
	m.onChange()
	return m.Snapshot()
}

// ResolveAndSync resolves targetID (16-hex unified NodeID or 9-digit legacy ID)
// across Channel 1 (EasyTier MyGo), Channel 3 (LAN mDNS), mesh hostnames, and
// bounded on-demand ProbeEndpoint checks, pushing any resolved routes directly
// into kyokai-core via assistant.routes.
func (m *assistantManager) ResolveAndSync(ctx context.Context, targetID string) {
	if m == nil {
		return
	}
	norm := localapi.NormalizeDeviceID(targetID)
	if norm == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	m.mu.Lock()
	enabled := m.useAppAssistant
	started := m.started
	m.mu.Unlock()

	if enabled && started && m.mgr != nil {
		wakeCtx, wakeCancel := context.WithTimeout(rctx, 600*time.Millisecond)
		_, _ = m.mgr.EnsureAwake(wakeCtx)
		wakeCancel()
	}

	target, err := nodeid.ParseTarget(norm)
	if err != nil {
		return
	}

	m.mu.Lock()
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	connected := m.useAppAssistant && m.connected && hubCopy != nil
	needsProxy := connected && dataplaneNeedsSOCKS5(hubCopy)
	selfNodeID := m.nodeID
	m.mu.Unlock()

	var syncPeers []assistantPeerSync

	switch target.Kind {
	case nodeid.KindNodeID:
		var bridgeClient *bridge.Client
		if connected {
			bridgeClient = m.client
		}
		resolved, rerr := m.disc.ResolveNodeID(rctx, target.NodeID, bridgeClient, m.peerDiscInput())
		if rerr == nil && len(resolved) > 0 {
			syncPeers = resolvedEndpointsToSyncPeers(target.NodeID.Hex(), resolved, hubCopy, needsProxy)
			// Refresh cached discovery snapshot in memory so UI sees newly probed peers immediately.
			snap := m.disc.BuildSnapshot(m.peerDiscInput())
			m.mu.Lock()
			m.discSnap = snap
			m.discSnapBuilt = true
			m.mu.Unlock()
		}
	case nodeid.KindLegacyKyokaiID:
		var matched []bridge.PeerRecord
		if connected {
			for _, key := range []string{"legacy_id", "kyokai_legacy_id"} {
				if peers, rerr := m.client.Resolve(rctx, bridge.ResolveQuery{MetaKey: key, MetaValue: target.LegacyID, Refresh: true}); rerr == nil {
					matched = append(matched, peers...)
				}
			}
			if all, perr := m.client.Peers(rctx); perr == nil {
				for _, p := range all {
					if extractLegacyID(p) == target.LegacyID {
						matched = append(matched, p)
					}
				}
			}
		}
		if len(matched) > 0 {
			m.mu.Lock()
			for _, p := range matched {
				if key := peerCacheKey(p); key != "" {
					m.resolvedPeers[key] = p
				}
			}
			m.discSnapBuilt = false
			m.mu.Unlock()
			syncPeers = m.buildBridgeSyncPeers(matched, hubCopy, needsProxy, selfNodeID)
		}
		// Also check Channel 3 LAN peers carrying matching legacy_id metadata.
		snap := m.disc.BuildSnapshot(m.peerDiscInput())
		for _, p := range snap.ByNetwork[peerdisc.LANNetworkID] {
			if p.LegacyID == target.LegacyID {
				syncPeers = append(syncPeers, discoveredPeerToSyncPeers(p, hubCopy, false, selfNodeID)...)
			}
		}
	}

	if len(syncPeers) == 0 || m.callCore == nil {
		return
	}
	_ = m.callCore("assistant.routes", map[string]any{
		"replace": false,
		"peers":   syncPeers,
	}, nil)
}

// Snapshot builds a read-only localapi.AssistantStatus suitable for Status and
// assistant.status responses, including per-shared-network discovered Kyokai
// devices (SharedNetworks[i].Devices) and Channel 3 LAN mDNS devices (LANDevices).
// Never carries any secrets.
func (m *assistantManager) Snapshot() *localapi.AssistantStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	snap := m.ensureDiscSnapshotLocked()
	selfNodeID := m.nodeID
	selfLegacyID := m.legacyID

	out := &localapi.AssistantStatus{
		Enabled:                 m.useAppAssistant,
		KeepLegacyHostBroadcast: m.keepLegacyBroadcast,
		Connected:               m.useAppAssistant && m.connected && m.hubStatus != nil,
		ServiceRegistered:       m.serviceRegistered,
		LeaseActive:             m.leaseHeldOnHub,
		DirectEndpoints:         append([]string(nil), m.directEndpoints...),
		LANDevices:              lanPeersToDevices(snap.ByNetwork[peerdisc.LANNetworkID], selfNodeID, selfLegacyID),
		Error:                   m.lastErr,
	}
	if !m.controllerOnly && m.servingHost {
		out.HostPort = int(m.effectiveHostPortLocked())
	}
	if !out.Connected {
		return out
	}

	st := m.hubStatus
	out.HubNodeID = st.NodeID.Hex()
	out.Dataplane = string(st.Dataplane)
	out.NetworkMode = st.NetworkMode
	out.CallerRouted = st.CallerRouted
	out.AndroidNoVPNCoexistence = st.Dataplane == bridge.DataplaneAndroidUserspace ||
		(st.Dataplane == bridge.DataplaneAndroidVPN && !st.CallerRouted)

	if len(st.Networks) > 0 {
		out.SharedNetworks = make([]localapi.AssistantNetwork, 0, len(st.Networks))
		for _, n := range st.Networks {
			devices := sharedNetworkDevices(snap.ByNetwork[n.ID], n, selfNodeID, selfLegacyID)
			out.SharedNetworks = append(out.SharedNetworks, localapi.AssistantNetwork{
				ID:             n.ID,
				Kind:           n.Kind,
				Name:           n.Name,
				PublicNetID:    n.PublicNetID,
				Connected:      n.Connected,
				SelfIPv4:       n.SelfIPv4,
				SelfIPv6:       n.SelfIPv6,
				MagicDNSDomain: n.MagicDNSDomain,
				ScopedDomain:   n.ScopedDomain,
				PeerCount:      n.PeerCount,
				Devices:        devices,
			})
		}
	}

	// Build AssistantStatus.Peers combining all raw hub peers enriched with
	// peerdisc discovery (including probed Kyokai hosts and dynamic hostnames).
	netKinds := networkKindMap(st)
	discByNode := map[string]peerdisc.DiscoveredPeer{}
	discByLegacy := map[string]peerdisc.DiscoveredPeer{}
	discByHost := map[string]peerdisc.DiscoveredPeer{}
	for _, dp := range snap.Peers {
		if !isKyokaiDiscoveredPeer(dp) {
			continue
		}
		if h := dp.NodeID.Hex(); h != "" {
			discByNode[h] = dp
		}
		if dp.LegacyID != "" {
			discByLegacy[dp.LegacyID] = dp
		}
		for _, ep := range dp.Endpoints {
			if ep.Channel == peerdisc.ChannelBridge && ep.Host != "" {
				discByHost[ep.Host] = dp
			}
		}
	}

	peers := m.mergedPeersLocked()
	seenOut := map[string]bool{}
	if len(peers) > 0 {
		out.Peers = make([]localapi.AssistantPeer, 0, len(peers))
		for _, p := range peers {
			nid := p.NodeID.Hex()
			if nid != "" && nid == selfNodeID {
				continue
			}
			legacy, hasKyokai, _ := inspectKyokaiPeer(p)
			displayName := p.DisplayName
			cleanV4 := filterPeerIPs(p.IPv4s, p.SameHostVerified)
			cleanV6 := filterPeerIPs(p.IPv6s, p.SameHostVerified)

			// Enrich from peerdisc (covers canonical hostnames and ProbeEndpoint hits).
			var matchedDP *peerdisc.DiscoveredPeer
			if nid != "" {
				if dp, ok := discByNode[nid]; ok {
					matchedDP = &dp
				}
			}
			if matchedDP == nil && legacy != "" {
				if dp, ok := discByLegacy[legacy]; ok {
					matchedDP = &dp
				}
			}
			if matchedDP == nil {
				for _, ip := range append(append([]string(nil), cleanV4...), cleanV6...) {
					if dp, ok := discByHost[ip]; ok {
						matchedDP = &dp
						break
					}
				}
			}
			if matchedDP != nil {
				hasKyokai = true
				if nid == "" && !matchedDP.NodeID.IsZero() {
					nid = matchedDP.NodeID.Hex()
				}
				if legacy == "" {
					legacy = matchedDP.LegacyID
				}
				if displayName == "" || isSyntheticMeshName(displayName) {
					if dn := bestPeerDisplayName(*matchedDP); dn != "" {
						displayName = dn
					}
				}
			}
			if nid != "" && nid == selfNodeID {
				continue
			}
			key := firstNonEmpty(nid, "legacy:"+legacy, strings.ToLower(strings.TrimSpace(p.ScopedDomain)))
			if key != "" && seenOut[key] {
				continue
			}
			if key != "" {
				seenOut[key] = true
			}
			out.Peers = append(out.Peers, localapi.AssistantPeer{
				NodeID:       nid,
				LegacyID:     legacy,
				DisplayName:  displayName,
				IPv4s:        cleanV4,
				IPv6s:        cleanV6,
				ScopedDomain: p.ScopedDomain,
				NetworkKinds: peerNetworkKinds(p, netKinds),
				RTTMS:        p.RTTMs,
				HasKyokai:    hasKyokai,
			})
		}
	}
	return out
}

// AnnotateProfiles populates UseAppAssistant, KeepLegacyHostBroadcast, and
// per-profile arbitration badges on a NetworkProfiles snapshot.
func (m *assistantManager) AnnotateProfiles(nets *localapi.NetworkProfiles) {
	if m == nil || nets == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	nets.UseAppAssistant = m.useAppAssistant
	nets.KeepLegacyHostBroadcast = m.keepLegacyBroadcast
	for i := range nets.Profiles {
		p := &nets.Profiles[i]
		if ev, ok := m.evals[p.ID]; ok {
			p.DelegatedToAssistant = ev.Decision == arbitrator.DelegatedToHub
			p.LegacyBroadcastActive = ev.LegacyBroadcastActive
			p.MatchedAssistantNetworkID = ev.MatchedHubNetworkID
		} else if p.PausedByAssistant {
			p.DelegatedToAssistant = true
		}
	}
}

// AnnotateStatus attaches AssistantStatus, per-profile arbitration fields, and
// Assistant-discovered (Channel 1) + LAN-discovered (Channel 3) Kyokai peers
// onto a localapi.Status snapshot.
func (m *assistantManager) AnnotateStatus(st *localapi.Status) {
	if m == nil || st == nil {
		return
	}
	st.Assistant = m.Snapshot()

	m.mu.Lock()
	evals := make(map[string]arbitrator.Evaluation, len(m.evals))
	maps.Copy(evals, m.evals)
	m.mu.Unlock()

	for i := range st.Network.Networks {
		ns := &st.Network.Networks[i]
		if ev, ok := evals[ns.ID]; ok {
			ns.DelegatedToAssistant = ev.Decision == arbitrator.DelegatedToHub
			ns.LegacyBroadcastActive = ev.LegacyBroadcastActive
			ns.MatchedAssistantNetworkID = ev.MatchedHubNetworkID
		} else if ns.PausedByAssistant {
			ns.DelegatedToAssistant = true
		}
	}

	if st.Assistant == nil {
		return
	}

	// Preserve built-in Kyokai Network path metadata before merging Channel 1 &
	// Channel 3 peers so route selectors show each channel independently while
	// Network.Devices stays deduplicated per DeviceID for Home cards and CLI.
	idxByID := make(map[string]int, len(st.Network.Devices))
	for i := range st.Network.Devices {
		d := &st.Network.Devices[i]
		if d.Source != "assistant" && d.Source != "lan" && d.KyokaiPath == nil {
			d.KyokaiPath = &localapi.ChannelPath{
				Path:      d.Path,
				LatencyMS: d.LatencyMS,
				LAN:       d.LAN,
			}
		}
		idxByID[d.DeviceID] = i
	}

	mergeDevice := func(dev localapi.NetworkDevice, assistPath *localapi.ChannelPath) {
		id := dev.DeviceID
		if id == "" || id == st.DeviceID || (st.LegacyDeviceID != "" && id == st.LegacyDeviceID) {
			return
		}
		if idx, exists := idxByID[id]; exists {
			prev := st.Network.Devices[idx]
			kyPath := prev.KyokaiPath
			if kyPath == nil && prev.Source != "assistant" && prev.Source != "lan" {
				kyPath = &localapi.ChannelPath{
					Path:      prev.Path,
					LatencyMS: prev.LatencyMS,
					LAN:       prev.LAN,
				}
			}
			mergedAssist := pickBetterChannelPath(prev.AssistantPath, assistPath)
			var merged localapi.NetworkDevice
			preferCand := prev.Path != "direct" ||
				(dev.LatencyMS > 0 && (prev.LatencyMS == 0 || dev.LatencyMS < prev.LatencyMS))
			if preferCand {
				merged = dev
				if merged.LegacyID == "" {
					merged.LegacyID = prev.LegacyID
				}
				if merged.Name == "" {
					merged.Name = prev.Name
				}
				merged.LAN = prev.LAN || dev.LAN
			} else {
				merged = prev
				if merged.LegacyID == "" {
					merged.LegacyID = dev.LegacyID
				}
				if merged.Name == "" {
					merged.Name = dev.Name
				}
				merged.LAN = prev.LAN || dev.LAN
			}
			merged.KyokaiPath = kyPath
			merged.AssistantPath = mergedAssist
			st.Network.Devices[idx] = merged
			return
		}
		if dev.LegacyID != "" && dev.DeviceID != dev.LegacyID {
			if lidx, lexists := idxByID[dev.LegacyID]; lexists {
				prev := st.Network.Devices[lidx]
				if prev.KyokaiPath != nil {
					cp := *prev.KyokaiPath
					dev.KyokaiPath = &cp
				} else if prev.Source != "assistant" && prev.Source != "lan" {
					dev.KyokaiPath = &localapi.ChannelPath{
						Path:      prev.Path,
						LatencyMS: prev.LatencyMS,
						LAN:       prev.LAN,
					}
				}
			}
		}
		idxByID[id] = len(st.Network.Devices)
		st.Network.Devices = append(st.Network.Devices, dev)
	}

	if st.Assistant.Connected {
		for _, p := range st.Assistant.Peers {
			if !p.HasKyokai {
				continue
			}
			id := p.NodeID
			if id == "" {
				id = p.LegacyID
			}
			kind := ""
			if len(p.NetworkKinds) > 0 {
				kind = p.NetworkKinds[0]
			}
			assistPath := &localapi.ChannelPath{
				Path:        "direct",
				LatencyMS:   p.RTTMS,
				NetworkKind: kind,
			}
			mergeDevice(localapi.NetworkDevice{
				DeviceID:      id,
				LegacyID:      p.LegacyID,
				Path:          "direct",
				LatencyMS:     p.RTTMS,
				Source:        "assistant",
				NetworkKind:   kind,
				AssistantPath: assistPath,
				Name:          p.DisplayName,
			}, assistPath)
		}
	}

	// Merge Channel 3 LAN mDNS Kyokai hosts even when EasyTier MyGo is offline!
	for _, lanDev := range st.Assistant.LANDevices {
		mergeDevice(lanDev, nil)
	}
}

// pickBetterChannelPath returns the better of two Assistant ChannelPaths,
// preferring direct over relay and lower positive latency.
func pickBetterChannelPath(cur, cand *localapi.ChannelPath) *localapi.ChannelPath {
	if cur == nil {
		if cand == nil {
			return nil
		}
		cp := *cand
		return &cp
	}
	if cand == nil {
		cp := *cur
		return &cp
	}
	curDirect := cur.Path == "direct"
	candDirect := cand.Path == "direct"
	if (candDirect && !curDirect) ||
		(candDirect == curDirect && cand.LatencyMS > 0 && (cur.LatencyMS <= 0 || cand.LatencyMS < cur.LatencyMS)) {
		cp := *cand
		return &cp
	}
	cp := *cur
	return &cp
}

// selfNodeID returns this device's parsed 64-bit NodeID lock-free for peerdisc
// self-filtering (safe to invoke while m.mu is held).
func (m *assistantManager) selfNodeID() nodeid.NodeID {
	if p := m.selfIDAtomic.Load(); p != nil {
		return *p
	}
	return nodeid.NodeID{}
}

// effectiveHostPortLocked returns the actual bound host TCP/UDP port (47310 or
// dynamic OS fallback; caller holds m.mu).
func (m *assistantManager) effectiveHostPortLocked() uint16 {
	if m.hostPort > 0 {
		return m.hostPort
	}
	return kyokaiDataPort
}

// effectiveMeshHostnameLocked computes the Channel 2 built-in EasyTier hostname:
// preserves "Kyokai-<legacy9>" when Desktop KeepLegacyHostBroadcast is enabled,
// otherwise uses canonical peerdisc.FormatMeshHostname("kyokai", nodeID, port).
func (m *assistantManager) effectiveMeshHostnameLocked() string {
	if !m.controllerOnly && m.keepLegacyBroadcast && m.legacyID != "" {
		return "Kyokai-" + m.legacyID
	}
	if m.nodeID != "" {
		return peerdisc.FormatMeshHostname(kyokaiServiceName, m.nodeID, m.effectiveHostPortLocked())
	}
	if m.legacyID != "" {
		return "Kyokai-" + m.legacyID
	}
	return ""
}

// handleManagerUpdate receives zero-polling state/status/peers updates from bridge.Manager.
func (m *assistantManager) handleManagerUpdate(snap bridge.ManagerSnapshot) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	wasConnected := m.connected
	prevHubNodeID := ""
	if m.hubStatus != nil {
		prevHubNodeID = m.hubStatus.NodeID.Hex()
	}

	connected := m.useAppAssistant && snap.Connected && snap.Status != nil
	m.connected = connected
	m.serviceRegistered = snap.ServiceRegistered
	m.leaseHeldOnHub = snap.LeaseHeldOnHub
	if connected {
		cp := *snap.Status
		if m.hubStatus == nil || m.hubStatus.DNSAddr != cp.DNSAddr || len(m.hubStatus.Networks) != len(cp.Networks) {
			m.lastDirectAt = time.Time{}
		}
		m.hubStatus = &cp
		m.hubPeers = append([]bridge.PeerRecord(nil), snap.Peers...)
		m.lastErr = ""
	} else {
		m.hubStatus = nil
		m.hubPeers = nil
		clear(m.resolvedPeers)
		if wasConnected {
			m.lastDirectAt = time.Time{}
		}
		if snap.LastError != nil && !errors.Is(snap.LastError, bridge.ErrUnavailable) && !errors.Is(snap.LastError, context.Canceled) {
			m.lastErr = snap.LastError.Error()
		} else {
			m.lastErr = ""
		}
	}

	nextHubNodeID := ""
	if m.hubStatus != nil {
		nextHubNodeID = m.hubStatus.NodeID.Hex()
	}
	m.discSnapBuilt = false
	m.discSnap = m.ensureDiscSnapshotLocked()
	onConnect := m.onConnect
	shouldReconcileNodeID := onConnect != nil && connected && (!wasConnected || (nextHubNodeID != "" && nextHubNodeID != prevHubNodeID))
	m.mu.Unlock()

	if wasConnected && !connected {
		m.logf("EasyTier MyGo App Network Assistant disconnected")
	}
	if shouldReconcileNodeID {
		go onConnect()
	}
	m.triggerSync()
	m.onChange()
}

// handleIdleSuspend runs after bridge.Manager tears down hub sessions on full
// idle suspend (e.g. Android backgrounded with 0 active sessions for 15s):
// stops Channel 3 LAN mDNS, closes loopback SOCKS5, tells kyokai-core to pause
// standalone EasyTier nodes, and invokes CloseBridge (unbindService -> 0 mAh).
func (m *assistantManager) handleIdleSuspend() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suspended = true
	m.lastLANAdSig = ""
	m.lastSyncJSON = nil
	m.mu.Unlock()

	if m.disc != nil {
		m.disc.SetSuspended(true)
	}
	m.syncLoopbackProxy(false)
	m.pushCoreSync(context.Background())
	if m.closeBridge != nil {
		m.closeBridge()
	}
	m.onChange()
}

// handleWake runs when bridge.Manager resumes from full idle suspend (foreground
// return or AcquireActivity), resuming Channel 3 LAN discovery and standalone
// EasyTier profiles in kyokai-core.
func (m *assistantManager) handleWake() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.suspended = false
	m.lastLANAdSig = ""
	m.lastSyncJSON = nil
	m.mu.Unlock()

	if m.disc != nil {
		m.disc.SetSuspended(false)
	}
	m.syncLANAdvertisement()
	m.triggerSync()
	m.onChange()
}

// handleInboundConn forwards an accepted bridge.ListenInbound stream to
// kyokai-core's actual bound loopback port (47310 or dynamic OS fallback),
// dispatching TCP vs UDP from conn.LocalAddr().Network().
func (m *assistantManager) handleInboundConn(conn net.Conn) {
	m.mu.Lock()
	ctx := m.parentCtx
	if ctx == nil {
		ctx = context.Background()
	}
	port := m.effectiveHostPortLocked()
	m.mu.Unlock()

	netName := ""
	if addr := conn.LocalAddr(); addr != nil {
		netName = strings.ToLower(addr.Network())
	}
	if strings.HasPrefix(netName, "udp") {
		go forwardUDPStreamToLoopback(ctx, conn, port)
	} else {
		go forwardStreamToLoopback(ctx, conn, port)
	}
}

// arbitratorConfigs fetches Kyokai's saved EasyTier profile public IDs from
// kyokai-core for bridge.Manager's Arbitrate hook.
func (m *assistantManager) arbitratorConfigs() []arbitrator.NetworkConfig {
	if m.callCore == nil {
		return nil
	}
	var nets localapi.NetworkProfiles
	if err := m.callCore("network.profiles", nil, &nets); err != nil {
		return nil
	}
	m.mu.Lock()
	keepLegacy := !m.controllerOnly && m.servingHost && m.keepLegacyBroadcast
	m.mu.Unlock()

	configs := make([]arbitrator.NetworkConfig, 0, len(nets.Profiles))
	for _, p := range nets.Profiles {
		if !p.Joined || strings.TrimSpace(p.PublicNetID) == "" {
			continue
		}
		configs = append(configs, arbitrator.NetworkConfig{
			ID:                      p.ID,
			PublicNetID:             p.PublicNetID,
			KeepLegacyHostBroadcast: keepLegacy,
		})
	}
	return configs
}

// applyArbitration stores duplicate-network arbitration outcomes from
// bridge.Manager's Arbitrate hook and schedules an immediate assistant.sync push.
func (m *assistantManager) applyArbitration(evals []arbitrator.Evaluation) {
	m.storeArbitration(evals)
	m.triggerSync()
}

// storeArbitration updates m.evals and m.pausedProfiles atomically.
func (m *assistantManager) storeArbitration(evals []arbitrator.Evaluation) {
	evalMap := make(map[string]arbitrator.Evaluation, len(evals))
	var paused []string
	for _, ev := range evals {
		evalMap[ev.NetworkID] = ev
		if ev.Decision == arbitrator.DelegatedToHub {
			paused = append(paused, ev.NetworkID)
		}
	}
	slices.Sort(paused)

	m.mu.Lock()
	m.evals = evalMap
	m.pausedProfiles = paused
	m.mu.Unlock()
}

// syncServiceRegistration updates bridge.Manager's passive ServiceRegistration
// with the actual bound host TCP/UDP port and identity metadata.
func (m *assistantManager) syncServiceRegistration() {
	if m == nil || m.mgr == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	want := !m.controllerOnly && m.servingHost
	if !want {
		if m.lastSvcSig == "" {
			m.mu.Unlock()
			return
		}
		m.lastSvcSig = ""
		m.mu.Unlock()
		m.mgr.SetService(nil)
		return
	}
	port := m.effectiveHostPortLocked()
	meta := map[string]string{}
	if m.nodeID != "" {
		meta["node_id"] = m.nodeID
	}
	if m.displayName != "" {
		meta["name"] = m.displayName
	}
	if m.legacyID != "" {
		meta["legacy_id"] = m.legacyID
		meta["kyokai_legacy_id"] = m.legacyID
	}
	sig := strconv.Itoa(int(port)) + "|" + m.nodeID + "|" + m.displayName + "|" + m.legacyID
	if sig == m.lastSvcSig {
		m.mu.Unlock()
		return
	}
	m.lastSvcSig = sig
	m.mu.Unlock()

	m.mgr.SetService(&bridge.ServiceRegistration{
		AppID:   kyokaiAppID,
		AppName: kyokaiAppName,
		Service: kyokaiServiceName,
		Port:    port,
		Protos:  []string{"tcp", "udp"},
		Meta:    meta,
	})
}

// syncActivityLeases acquires or releases reference-counted bridge.Manager
// activity leases strictly while active controller sessions or unattended
// desktop host access require keeping the hub awake.
func (m *assistantManager) syncActivityLeases() {
	if m == nil || m.mgr == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	wantSession := m.hasControllerSessions
	wantUnattended := !m.controllerOnly && m.unattendedHost && m.servingHost

	var toRelease []func()
	var needSession, needUnattended bool
	if wantSession && m.sessionLeaseDrop == nil {
		needSession = true
	} else if !wantSession && m.sessionLeaseDrop != nil {
		toRelease = append(toRelease, m.sessionLeaseDrop)
		m.sessionLeaseDrop = nil
	}
	if wantUnattended && m.unattendedDrop == nil {
		needUnattended = true
	} else if !wantUnattended && m.unattendedDrop != nil {
		toRelease = append(toRelease, m.unattendedDrop)
		m.unattendedDrop = nil
	}
	m.mu.Unlock()

	for _, rel := range toRelease {
		rel()
	}
	if needSession {
		rel := m.mgr.AcquireActivity("active-controller-session")
		m.mu.Lock()
		if m.closed || !m.hasControllerSessions || m.sessionLeaseDrop != nil {
			m.mu.Unlock()
			rel()
		} else {
			m.sessionLeaseDrop = rel
			m.mu.Unlock()
		}
	}
	if needUnattended {
		rel := m.mgr.AcquireActivity("unattended-host-access")
		m.mu.Lock()
		if m.closed || m.controllerOnly || !m.unattendedHost || !m.servingHost || m.unattendedDrop != nil {
			m.mu.Unlock()
			rel()
		} else {
			m.unattendedDrop = rel
			m.mu.Unlock()
		}
	}
}

// syncLANAdvertisement advertises _mygo._tcp.local. strictly while this device
// is actively serving as a Desktop host (never on Android controllerOnly or
// while suspended).
func (m *assistantManager) syncLANAdvertisement() {
	if m == nil || m.disc == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	want := !m.controllerOnly && m.servingHost && m.byAddressOn && !m.suspended && m.nodeID != ""
	if !want {
		if m.lastLANAdSig == "" {
			m.mu.Unlock()
			return
		}
		m.lastLANAdSig = ""
		m.mu.Unlock()
		_ = m.disc.StopLocalAdvertisement()
		return
	}
	port := m.effectiveHostPortLocked()
	name := m.displayName
	legacy := m.legacyID
	nid := m.nodeID
	sig := strconv.Itoa(int(port)) + "|" + nid + "|" + name + "|" + legacy
	if sig == m.lastLANAdSig {
		m.mu.Unlock()
		return
	}
	m.lastLANAdSig = sig
	m.mu.Unlock()

	var meta map[string]string
	if legacy != "" {
		meta = map[string]string{
			"legacy_id":        legacy,
			"kyokai_legacy_id": legacy,
		}
	}
	_ = m.disc.SetLocalAdvertisement(port, name, runtime.GOOS, meta)
}

// triggerSync wakes the zero-ticker syncLoop without blocking callers.
func (m *assistantManager) triggerSync() {
	select {
	case m.syncCh <- struct{}{}:
	default:
	}
}

// syncLoop executes strictly event-driven core synchronization until ctx ends.
// Zero periodic polling timers are used.
func (m *assistantManager) syncLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.syncCh:
		}
		m.reconcileOnce(ctx)
	}
}

// reconcileOnce performs one synchronous pass updating loopback SOCKS5 proxy,
// local direct endpoints (if stale/invalidated), LAN mDNS advertisement, and
// kyokai-core's assistant.sync payload. Also triggers arbitration re-evaluation
// (used by Configure and deterministic debounce tests).
func (m *assistantManager) reconcileOnce(ctx context.Context) {
	if m == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	connected := m.useAppAssistant && m.connected && hubCopy != nil
	suspended := m.suspended
	port := m.effectiveHostPortLocked()
	needDirectRefresh := !suspended && !m.directRefreshing && m.lastDirectAt.IsZero()
	if needDirectRefresh {
		m.directRefreshing = true
	}
	m.mu.Unlock()

	if m.callCore != nil {
		var arbHub *bridge.Status
		if connected && !suspended {
			arbHub = hubCopy
		}
		m.storeArbitration(m.arb.Evaluate(m.arbitratorConfigs(), arbHub))
	}

	if needDirectRefresh {
		go func(hc *bridge.Status, p uint16) {
			dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			eps := detectCleanDirectEndpoints(dctx, hc, p)
			cancel()
			m.mu.Lock()
			changed := !slices.Equal(m.directEndpoints, eps)
			m.directEndpoints = eps
			m.lastDirectAt = time.Now()
			m.directRefreshing = false
			m.mu.Unlock()
			if changed {
				m.triggerSync()
			}
			m.onChange()
		}(hubCopy, port)
	}

	m.syncServiceRegistration()
	m.syncActivityLeases()
	m.syncLANAdvertisement()
	m.syncLoopbackProxy(connected && !suspended && dataplaneNeedsSOCKS5(hubCopy))
	m.pushCoreSync(ctx)
}

// pushCoreSync marshals and pushes the deduplicated assistant.sync payload to
// kyokai-core, capturing any dynamically allocated inbound_port fallback.
func (m *assistantManager) pushCoreSync(ctx context.Context) {
	if m == nil || m.callCore == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	enabled := m.useAppAssistant
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	connected := enabled && m.connected && hubCopy != nil && !m.suspended
	servingHost := m.servingHost
	suspended := m.suspended
	needsProxy := connected && dataplaneNeedsSOCKS5(hubCopy)
	socks5Addr := ""
	if m.proxy != nil {
		socks5Addr = m.proxy.Addr()
	}
	pausedProfiles := append([]string(nil), m.pausedProfiles...)
	directEndpoints := append([]string(nil), m.directEndpoints...)
	selfNodeID := m.nodeID
	meshHostname := m.effectiveMeshHostnameLocked()
	rawPeers := m.mergedPeersLocked()
	discSnap := m.ensureDiscSnapshotLocked()
	m.mu.Unlock()

	payload := assistantSyncPayload{
		Enabled:         enabled,
		Connected:       connected,
		SOCKS5Addr:      socks5Addr,
		PausedProfiles:  pausedProfiles,
		Suspended:       suspended,
		MeshHostname:    meshHostname,
		DirectEndpoints: directEndpoints,
	}
	if connected && hubCopy != nil {
		payload.Dataplane = string(hubCopy.Dataplane)
		payload.CallerRouted = hubCopy.CallerRouted
		payload.DNSAddr = hubCopy.DNSAddr
		cidrs := buildOverlayCIDRs(hubCopy, rawPeers)
		payload.OverlayCIDRs = cidrs
		if !m.controllerOnly && servingHost {
			payload.InboundLoopback = true
			if hubCopy.Dataplane == bridge.DataplaneTUN || hubCopy.Dataplane == bridge.DataplaneAndroidVPN {
				localIPs := buildOverlayLocalIPs(hubCopy)
				if len(localIPs) > 0 && len(cidrs) > 0 {
					payload.InboundOverlay = true
					payload.OverlayLocalIPs = localIPs
				}
			}
		}
	}
	// Always include Channel 3 LAN peers (and Channel 1 peers when connected).
	payload.Peers = m.buildCombinedSyncPeers(discSnap, rawPeers, hubCopy, connected, needsProxy, selfNodeID)

	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	m.mu.Lock()
	unchanged := bytes.Equal(m.lastSyncJSON, raw)
	m.mu.Unlock()
	if unchanged {
		return
	}

	var reply assistantSyncReply
	if err := m.callCore("assistant.sync", payload, &reply); err == nil {
		portUpdated := false
		m.mu.Lock()
		m.lastSyncJSON = raw
		if reply.InboundPort > 0 && reply.InboundPort != m.hostPort {
			m.hostPort = reply.InboundPort
			m.lastDirectAt = time.Time{}
			m.lastSyncJSON = nil
			portUpdated = true
		}
		m.mu.Unlock()
		if portUpdated {
			m.syncServiceRegistration()
			m.syncLANAdvertisement()
			m.triggerSync()
		}
		m.onChange()
	}
}

// probeKyokaiEndpoint implements peerdisc.Config.ProbeEndpoint on top of
// kyokai-core's verified Noise_XX + Ed25519 + ML-DSA-65 "session.identify" RPC.
// Strictly on-demand — zero background timers.
func (m *assistantManager) probeKyokaiEndpoint(
	ctx context.Context,
	_ func(context.Context, string, string) (net.Conn, error),
	addr string,
) (peerdisc.ProbedIdentity, error) {
	if m.callCore == nil {
		return peerdisc.ProbedIdentity{}, errors.New("core unavailable")
	}
	timeoutMS := int64(1200)
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl).Milliseconds()
		if rem <= 0 {
			return peerdisc.ProbedIdentity{}, context.DeadlineExceeded
		}
		if rem < timeoutMS {
			timeoutMS = rem
		}
	}
	m.mu.Lock()
	viaSOCKS5 := m.connected && dataplaneNeedsSOCKS5(m.hubStatus)
	m.mu.Unlock()

	var resp struct {
		DeviceID       string `json:"device_id"`
		NodeID         string `json:"node_id"`
		LegacyDeviceID string `json:"legacy_device_id"`
		Name           string `json:"name"`
		Failure        string `json:"failure"`
	}
	err := m.callCore("session.identify", map[string]any{
		"address":    addr,
		"timeout_ms": timeoutMS,
		"via_socks5": viaSOCKS5,
	}, &resp)
	if err != nil {
		return peerdisc.ProbedIdentity{}, err
	}
	if resp.Failure != "" {
		return peerdisc.ProbedIdentity{}, errors.New(resp.Failure)
	}
	var nid nodeid.NodeID
	for _, cand := range []string{resp.NodeID, resp.DeviceID} {
		if parsed, perr := nodeid.Parse(cand); perr == nil {
			nid = parsed
			break
		}
	}
	var port uint16
	if _, pStr, serr := net.SplitHostPort(addr); serr == nil {
		if pv, perr := strconv.ParseUint(pStr, 10, 16); perr == nil {
			port = uint16(pv)
		}
	}
	meta := map[string]string{}
	if resp.Name != "" {
		meta["name"] = resp.Name
	}
	if resp.LegacyDeviceID != "" {
		meta["legacy_id"] = resp.LegacyDeviceID
		meta["kyokai_legacy_id"] = resp.LegacyDeviceID
	}
	return peerdisc.ProbedIdentity{
		NodeID:      nid,
		LegacyID:    resp.LegacyDeviceID,
		DisplayName: resp.Name,
		Service:     kyokaiServiceName,
		Port:        port,
		Meta:        meta,
	}, nil
}

// syncLoopbackProxy starts or stops the loopback SOCKS5 TCP+UDP adapter.
func (m *assistantManager) syncLoopbackProxy(want bool) string {
	m.mu.Lock()
	cur := m.proxy
	parent := m.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	if !want {
		m.proxy = nil
		m.mu.Unlock()
		if cur != nil {
			_ = cur.Close()
		}
		return ""
	}
	if cur != nil {
		addr := cur.Addr()
		m.mu.Unlock()
		return addr
	}
	m.mu.Unlock()

	p, err := startAssistantProxy(parent, m.client.OpenSOCKS5)
	if err != nil {
		return ""
	}
	m.mu.Lock()
	if m.closed || !m.useAppAssistant || m.suspended {
		m.mu.Unlock()
		_ = p.Close()
		return ""
	}
	m.proxy = p
	addr := p.Addr()
	m.mu.Unlock()
	return addr
}

// peerDiscInput captures the current Channel 1 bridge snapshot for peerdisc.Engine.
func (m *assistantManager) peerDiscInput() peerdisc.Input {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peerDiscInputLocked()
}

func (m *assistantManager) peerDiscInputLocked() peerdisc.Input {
	if !m.useAppAssistant || !m.connected || m.hubStatus == nil {
		return peerdisc.Input{}
	}
	return peerdisc.Input{
		HubStatus:   cloneHubStatusPtr(m.hubStatus),
		BridgePeers: m.mergedPeersLocked(),
	}
}

// ensureDiscSnapshotLocked returns a fresh in-memory peerdisc.Snapshot (caller holds m.mu).
func (m *assistantManager) ensureDiscSnapshotLocked() peerdisc.Snapshot {
	if m.disc == nil {
		return peerdisc.Snapshot{ByNetwork: map[string][]peerdisc.DiscoveredPeer{}}
	}
	if !m.discSnapBuilt {
		m.discSnap = m.disc.BuildSnapshot(m.peerDiscInputLocked())
		m.discSnapBuilt = true
	}
	return m.discSnap
}

// mergedPeersLocked combines watch peers with any on-demand resolved peers (caller holds m.mu).
func (m *assistantManager) mergedPeersLocked() []bridge.PeerRecord {
	if len(m.hubPeers) == 0 && len(m.resolvedPeers) == 0 {
		return nil
	}
	out := make([]bridge.PeerRecord, 0, len(m.hubPeers)+len(m.resolvedPeers))
	seen := make(map[string]int, len(m.hubPeers)+len(m.resolvedPeers))
	for _, p := range m.hubPeers {
		k := peerCacheKey(p)
		if k != "" {
			seen[k] = len(out)
		}
		out = append(out, p)
	}
	for k, p := range m.resolvedPeers {
		if _, ok := seen[k]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// buildCombinedSyncPeers produces deduplicated Channel 1 + Channel 3 LAN peer
// routes for kyokai-core's assistant.sync table.
func (m *assistantManager) buildCombinedSyncPeers(
	snap peerdisc.Snapshot,
	rawBridgePeers []bridge.PeerRecord,
	hubSt *bridge.Status,
	connected bool,
	viaSOCKS5 bool,
	selfNodeID string,
) []assistantPeerSync {
	var out []assistantPeerSync
	seen := map[string]int{}
	upsert := func(cand assistantPeerSync) {
		if cand.NodeID != "" && cand.NodeID == selfNodeID {
			return
		}
		if (cand.NodeID == "" && cand.LegacyID == "") || len(cand.Endpoints) == 0 {
			return
		}
		key := cand.NetworkKind + "|" + cand.NodeID + "|" + cand.LegacyID
		if idx, exists := seen[key]; exists {
			existing := &out[idx]
			for _, ep := range cand.Endpoints {
				if !slices.Contains(existing.Endpoints, ep) {
					existing.Endpoints = append(existing.Endpoints, ep)
				}
			}
			if existing.DisplayName == "" {
				existing.DisplayName = cand.DisplayName
			}
			if cand.RTTMS > 0 && (existing.RTTMS == 0 || cand.RTTMS < existing.RTTMS) {
				existing.RTTMS = cand.RTTMS
			}
			return
		}
		seen[key] = len(out)
		out = append(out, cand)
	}

	// 1. Discovered peers from peerdisc (Channel 1 verified/hostname/probed + Channel 3 LAN).
	for _, dp := range snap.Peers {
		if !isKyokaiDiscoveredPeer(dp) {
			continue
		}
		for _, sp := range discoveredPeerToSyncPeers(dp, hubSt, viaSOCKS5, selfNodeID) {
			if sp.NetworkKind != "lan" && !connected {
				continue
			}
			upsert(sp)
		}
	}

	// 2. Also include any raw bridge peers (for example when a peer advertises a
	// ScopedDomain without IP literals) while connected.
	if connected {
		for _, sp := range m.buildBridgeSyncPeers(rawBridgePeers, hubSt, viaSOCKS5, selfNodeID) {
			upsert(sp)
		}
	}

	slices.SortFunc(out, func(a, b assistantPeerSync) int {
		if c := strings.Compare(a.NetworkKind, b.NetworkKind); c != 0 {
			return c
		}
		if c := strings.Compare(a.NodeID, b.NodeID); c != 0 {
			return c
		}
		return strings.Compare(a.LegacyID, b.LegacyID)
	})
	return out
}

// discoveredPeerToSyncPeers converts one peerdisc.DiscoveredPeer into per-channel
// kyokai-core assistantPeerSync entries (separating Channel 1 overlay from Channel 3 LAN).
func discoveredPeerToSyncPeers(dp peerdisc.DiscoveredPeer, hubSt *bridge.Status, viaSOCKS5 bool, selfNodeID string) []assistantPeerSync {
	nid := dp.NodeID.Hex()
	if nid != "" && nid == selfNodeID {
		return nil
	}
	kindsByNet := networkKindMap(hubSt)
	byKind := map[string]*assistantPeerSync{}
	order := make([]string, 0, 2)
	addEP := func(kind, addr string, rtt int, socks bool) {
		if addr == "" {
			return
		}
		entry, ok := byKind[kind]
		if !ok {
			entry = &assistantPeerSync{
				NodeID:      nid,
				LegacyID:    dp.LegacyID,
				DisplayName: bestPeerDisplayName(dp),
				NetworkKind: kind,
				RTTMS:       rtt,
				ViaSOCKS5:   socks,
			}
			byKind[kind] = entry
			order = append(order, kind)
		}
		if !slices.Contains(entry.Endpoints, addr) {
			entry.Endpoints = append(entry.Endpoints, addr)
		}
		if rtt > 0 && (entry.RTTMS == 0 || rtt < entry.RTTMS) {
			entry.RTTMS = rtt
		}
	}

	for _, ep := range dp.Endpoints {
		port := ep.Port
		if port == 0 {
			port = kyokaiDataPort
		}
		portStr := strconv.Itoa(int(port))
		switch ep.Channel {
		case peerdisc.ChannelLAN:
			if ep.Host != "" {
				addEP("lan", net.JoinHostPort(ep.Host, portStr), ep.RTTMs, false)
			}
		case peerdisc.ChannelBridge:
			kind := strings.ToLower(strings.TrimSpace(ep.NetworkKind))
			if kind == "" && ep.NetworkID != "" {
				kind = kindsByNet[ep.NetworkID]
			}
			if ep.Host != "" {
				addEP(kind, net.JoinHostPort(ep.Host, portStr), firstPositiveInt(ep.RTTMs, dp.RTTMs), viaSOCKS5)
			}
			if d := strings.TrimSpace(ep.ScopedDomain); d != "" && !isBareOverlayZone(d) {
				addEP(kind, net.JoinHostPort(d, portStr), firstPositiveInt(ep.RTTMs, dp.RTTMs), viaSOCKS5)
			}
		}
	}

	out := make([]assistantPeerSync, 0, len(order))
	for _, k := range order {
		if len(byKind[k].Endpoints) > 0 {
			out = append(out, *byKind[k])
		}
	}
	return out
}

// resolvedEndpointsToSyncPeers converts peerdisc.ResolveNodeID outputs into
// assistant.routes peer records.
func resolvedEndpointsToSyncPeers(nodeIDHex string, eps []peerdisc.ResolvedEndpoint, hubSt *bridge.Status, viaSOCKS5 bool) []assistantPeerSync {
	kindsByNet := networkKindMap(hubSt)
	byKind := map[string]*assistantPeerSync{}
	var order []string
	for _, ep := range eps {
		port := ep.Port
		if port == 0 {
			port = kyokaiDataPort
		}
		addr := ep.Addr
		if addr == "" && ep.Host != "" {
			addr = net.JoinHostPort(ep.Host, strconv.Itoa(int(port)))
		}
		if addr == "" {
			continue
		}
		var kind string
		var socks bool
		if ep.Channel == peerdisc.ChannelLAN {
			kind = "lan"
			socks = false
		} else {
			kind = kindsByNet[ep.NetworkID]
			socks = viaSOCKS5
		}
		entry, ok := byKind[kind]
		if !ok {
			entry = &assistantPeerSync{
				NodeID:      nodeIDHex,
				LegacyID:    firstNonEmpty(ep.Meta["kyokai_legacy_id"], ep.Meta["legacy_id"]),
				DisplayName: firstNonEmpty(ep.DisplayName, ep.Meta["name"]),
				NetworkKind: kind,
				RTTMS:       ep.RTTMs,
				ViaSOCKS5:   socks,
			}
			byKind[kind] = entry
			order = append(order, kind)
		}
		if !slices.Contains(entry.Endpoints, addr) {
			entry.Endpoints = append(entry.Endpoints, addr)
		}
	}
	out := make([]assistantPeerSync, 0, len(order))
	for _, k := range order {
		out = append(out, *byKind[k])
	}
	return out
}

// buildBridgeSyncPeers translates raw bridge peer records into sanitized routes for kyokai-core.
func (m *assistantManager) buildBridgeSyncPeers(peers []bridge.PeerRecord, hubSt *bridge.Status, viaSOCKS5 bool, selfNodeID string) []assistantPeerSync {
	if len(peers) == 0 {
		return nil
	}
	kindsByNet := networkKindMap(hubSt)
	out := make([]assistantPeerSync, 0, len(peers))
	for _, p := range peers {
		nid := p.NodeID.Hex()
		if nid != "" && nid == selfNodeID {
			continue
		}
		legacy, hasKyokai, port := inspectKyokaiPeer(p)
		if !hasKyokai && nid == "" {
			continue
		}
		if port == 0 {
			port = kyokaiDataPort
		}
		portStr := strconv.Itoa(int(port))
		var eps []string
		seenEP := map[string]bool{}
		addEP := func(host string) {
			if host == "" {
				return
			}
			addr := net.JoinHostPort(host, portStr)
			if !seenEP[addr] {
				seenEP[addr] = true
				eps = append(eps, addr)
			}
		}
		for _, ip := range filterPeerIPs(p.IPv4s, p.SameHostVerified) {
			addEP(ip)
		}
		for _, ip := range filterPeerIPs(p.IPv6s, p.SameHostVerified) {
			addEP(ip)
		}
		if d := strings.TrimSpace(p.ScopedDomain); d != "" && !isBareOverlayZone(d) {
			addEP(d)
		}
		if len(eps) == 0 {
			continue
		}
		kind := ""
		if ks := peerNetworkKinds(p, kindsByNet); len(ks) > 0 {
			kind = ks[0]
		}
		out = append(out, assistantPeerSync{
			NodeID:      nid,
			LegacyID:    legacy,
			DisplayName: p.DisplayName,
			Endpoints:   eps,
			NetworkKind: kind,
			RTTMS:       p.RTTMs,
			ViaSOCKS5:   viaSOCKS5,
		})
	}
	return out
}

// sharedNetworkDevices converts peerdisc peers for one Channel 1 shared network
// into localapi.NetworkDevice rows matching Kyokai's own networks UI.
func sharedNetworkDevices(peers []peerdisc.DiscoveredPeer, netInfo bridge.NetworkStatus, selfNodeID, selfLegacyID string) []localapi.NetworkDevice {
	if len(peers) == 0 {
		return nil
	}
	kind := strings.ToLower(strings.TrimSpace(netInfo.Kind))
	out := make([]localapi.NetworkDevice, 0, len(peers))
	seen := map[string]bool{}
	for _, p := range peers {
		if !isKyokaiDiscoveredPeer(p) {
			continue
		}
		id := p.NodeID.Hex()
		if id == "" {
			id = p.LegacyID
		}
		if id == "" || id == selfNodeID || (selfLegacyID != "" && id == selfLegacyID) || seen[id] {
			continue
		}
		seen[id] = true
		rtt := p.RTTMs
		for _, ep := range p.Endpoints {
			if ep.NetworkID == netInfo.ID && ep.RTTMs > 0 {
				if rtt == 0 || ep.RTTMs < rtt {
					rtt = ep.RTTMs
				}
			}
		}
		assistPath := &localapi.ChannelPath{
			Path:        "direct",
			LatencyMS:   rtt,
			NetworkKind: kind,
		}
		out = append(out, localapi.NetworkDevice{
			DeviceID:      id,
			LegacyID:      p.LegacyID,
			Path:          "direct",
			LatencyMS:     rtt,
			Source:        "assistant",
			NetworkKind:   kind,
			AssistantPath: assistPath,
			Name:          bestPeerDisplayName(p),
		})
	}
	slices.SortFunc(out, func(a, b localapi.NetworkDevice) int {
		if a.LatencyMS != b.LatencyMS {
			if a.LatencyMS == 0 {
				return 1
			}
			if b.LatencyMS == 0 {
				return -1
			}
			return a.LatencyMS - b.LatencyMS
		}
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return out
}

// lanPeersToDevices converts Channel 3 LAN mDNS peerdisc peers into
// localapi.NetworkDevice rows.
func lanPeersToDevices(peers []peerdisc.DiscoveredPeer, selfNodeID, selfLegacyID string) []localapi.NetworkDevice {
	if len(peers) == 0 {
		return nil
	}
	out := make([]localapi.NetworkDevice, 0, len(peers))
	seen := map[string]bool{}
	for _, p := range peers {
		id := p.NodeID.Hex()
		if id == "" {
			id = p.LegacyID
		}
		if id == "" || id == selfNodeID || (selfLegacyID != "" && id == selfLegacyID) || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, localapi.NetworkDevice{
			DeviceID:    id,
			LegacyID:    p.LegacyID,
			Path:        "direct",
			LatencyMS:   p.RTTMs,
			LAN:         true,
			Source:      "lan",
			NetworkKind: "lan",
			Name:        bestPeerDisplayName(p),
		})
	}
	slices.SortFunc(out, func(a, b localapi.NetworkDevice) int {
		return strings.Compare(a.DeviceID, b.DeviceID)
	})
	return out
}

// isKyokaiDiscoveredPeer reports whether a peerdisc.DiscoveredPeer represents a
// Kyokai host (via Channel 1 service registration, Channel 3 LAN service match,
// canonical/legacy kyokai-* mesh hostname, or verified ProbeEndpoint handshake).
func isKyokaiDiscoveredPeer(p peerdisc.DiscoveredPeer) bool {
	if p.ServiceMatched || p.ProbedVerified || p.LegacyID != "" {
		return true
	}
	for _, ch := range p.Channels {
		if ch == peerdisc.ChannelLAN {
			return true
		}
	}
	for _, svc := range p.Services {
		if strings.EqualFold(svc.Service, kyokaiServiceName) || strings.EqualFold(svc.AppID, kyokaiAppID) {
			return true
		}
	}
	for _, raw := range []string{p.Hostname, p.DisplayName} {
		if hi, ok := peerdisc.ParseMeshHostname(raw); ok && strings.EqualFold(hi.Service, kyokaiServiceName) {
			return true
		}
	}
	return false
}

// bestPeerDisplayName chooses a human-friendly name for a DiscoveredPeer,
// preferring explicit metadata/display names over synthetic mesh hostnames.
func bestPeerDisplayName(p peerdisc.DiscoveredPeer) string {
	if p.Meta != nil {
		if n := strings.TrimSpace(p.Meta["name"]); n != "" {
			return n
		}
	}
	if n := strings.TrimSpace(p.DisplayName); n != "" && !isSyntheticMeshName(n) {
		return n
	}
	if n := strings.TrimSpace(p.DisplayName); n != "" {
		return n
	}
	return strings.TrimSpace(p.Hostname)
}

// isSyntheticMeshName reports whether name is a raw "kyokai-<id>" mesh hostname.
func isSyntheticMeshName(name string) bool {
	hi, ok := peerdisc.ParseMeshHostname(name)
	return ok && strings.EqualFold(hi.Service, kyokaiServiceName) && hi.DisplayName == ""
}

// cloneHubStatusPtr returns a shallow copy of st with cloned Networks slice.
func cloneHubStatusPtr(st *bridge.Status) *bridge.Status {
	if st == nil {
		return nil
	}
	cp := *st
	if len(st.Networks) > 0 {
		cp.Networks = append([]bridge.NetworkStatus(nil), st.Networks...)
	}
	return &cp
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstPositiveInt(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

// dataplaneNeedsSOCKS5 reports whether outbound overlay traffic must traverse SOCKS5.
func dataplaneNeedsSOCKS5(st *bridge.Status) bool {
	if st == nil {
		return false
	}
	switch st.Dataplane {
	case bridge.DataplaneUserspaceSOCKS5, bridge.DataplaneAndroidUserspace:
		return true
	case bridge.DataplaneAndroidVPN:
		return !st.CallerRouted
	default:
		return false
	}
}

// inspectKyokaiPeer checks whether p advertises Kyokai via bridge ServiceRegistration
// or via a canonical/legacy "kyokai-*" hostname on a shared EasyTier network.
func inspectKyokaiPeer(p bridge.PeerRecord) (legacyID string, hasKyokai bool, port uint16) {
	for _, svc := range p.Services {
		if strings.EqualFold(svc.Service, kyokaiServiceName) || strings.EqualFold(svc.AppID, kyokaiAppID) {
			hasKyokai = true
			if svc.Port > 0 {
				port = svc.Port
			}
			if svc.Meta != nil {
				for _, k := range []string{"legacy_id", "kyokai_legacy_id"} {
					if v := normalizeLegacy9(svc.Meta[k]); v != "" {
						legacyID = v
						break
					}
				}
			}
			break
		}
	}
	if !hasKyokai {
		for _, raw := range []string{p.Hostname, p.DisplayName} {
			if hi, ok := peerdisc.ParseMeshHostname(raw); ok && strings.EqualFold(hi.Service, kyokaiServiceName) {
				hasKyokai = true
				if port == 0 && hi.Port > 0 {
					port = hi.Port
				}
				if legacyID == "" && hi.LegacyID != "" {
					legacyID = hi.LegacyID
				}
				break
			}
		}
	}
	if legacyID == "" {
		if leg := extractLegacyID(p); leg != "" {
			legacyID = leg
			hasKyokai = true
		}
	}
	return legacyID, hasKyokai, port
}

// extractLegacyID extracts a 9-digit legacy Kyokai ID from service metadata or
// a standalone "Kyokai-<9d>" hostname label.
func extractLegacyID(p bridge.PeerRecord) string {
	for _, svc := range p.Services {
		if svc.Meta != nil {
			for _, k := range []string{"legacy_id", "kyokai_legacy_id"} {
				if v := normalizeLegacy9(svc.Meta[k]); v != "" {
					return v
				}
			}
		}
	}
	for _, candidate := range []string{p.Hostname, p.DisplayName, strings.Split(p.ScopedDomain, ".")[0]} {
		s := strings.TrimSpace(candidate)
		if len(s) >= len(legacyHostnamePrefix)+9 && strings.EqualFold(s[:len(legacyHostnamePrefix)], legacyHostnamePrefix) {
			if leg := normalizeLegacy9(s[len(legacyHostnamePrefix):]); leg != "" {
				return leg
			}
		}
	}
	return ""
}

// normalizeLegacy9 returns s if it is a 9-digit legacy Kyokai ID, else "".
func normalizeLegacy9(s string) string {
	t, err := nodeid.ParseTarget(s)
	if err == nil && t.Kind == nodeid.KindLegacyKyokaiID {
		return t.LegacyID
	}
	return ""
}

// filterPeerIPs removes Fake-IPs, EasyTier Fusion sentinels, reserved ranges,
// and unverified loopback addresses from peer-advertised IPs.
func filterPeerIPs(raw []string, allowLoopback bool) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, s := range raw {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil {
			continue
		}
		if ip.IsLoopback() && !allowLoopback {
			continue
		}
		if netaddr.IsInvalidProxyOrReservedIP(ip) || netaddr.IsEasyTierSentinelIP(ip) {
			continue
		}
		str := ip.String()
		if !seen[str] {
			seen[str] = true
			out = append(out, str)
		}
	}
	return out
}

// networkKindMap maps hub network IDs to normalized network kinds ("easytier" | "tailscale").
func networkKindMap(st *bridge.Status) map[string]string {
	out := map[string]string{}
	if st == nil {
		return out
	}
	for _, n := range st.Networks {
		if n.ID != "" {
			out[n.ID] = strings.ToLower(strings.TrimSpace(n.Kind))
		}
	}
	return out
}

// peerNetworkKinds returns deduplicated network kinds ("easytier", "tailscale") for p.
func peerNetworkKinds(p bridge.PeerRecord, byNet map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, id := range p.NetworkIDs {
		k := byNet[id]
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// peerCacheKey builds a stable deduplication key for a bridge.PeerRecord.
func peerCacheKey(p bridge.PeerRecord) string {
	if h := p.NodeID.Hex(); h != "" {
		return h
	}
	if leg := extractLegacyID(p); leg != "" {
		return "legacy:" + leg
	}
	if h := strings.ToLower(strings.TrimSpace(p.Hostname)); h != "" {
		return "host:" + h
	}
	return strings.ToLower(strings.TrimSpace(p.ScopedDomain))
}

// buildOverlayLocalIPs extracts sanitized, non-loopback, non-sentinel local
// overlay IP addresses assigned to connected Assistant networks so kyokai-core
// binds inbound overlay listeners strictly on the TUN/VPN adapter IPs rather
// than on physical LAN/WAN wildcard addresses when Accept by address is OFF.
func buildOverlayLocalIPs(st *bridge.Status) []string {
	if st == nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(raw string) {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || netaddr.IsInvalidProxyOrReservedIP(ip) {
			return
		}
		if v4 := ip.To4(); v4 != nil {
			ip = v4
		}
		seen[ip.String()] = true
	}
	for _, n := range st.Networks {
		if !n.Connected {
			continue
		}
		add(n.SelfIPv4)
		add(n.SelfIPv6)
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for ip := range seen {
		out = append(out, ip)
	}
	slices.Sort(out)
	return out
}

// buildOverlayCIDRs derives the source IP/CIDR allowlist for Assistant overlay
// inbound connections in TUN/VPN mode (never exposing unrelated public LAN/WAN).
func buildOverlayCIDRs(st *bridge.Status, peers []bridge.PeerRecord) []string {
	if st == nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(cidr string) {
		if cidr != "" && !seen[cidr] {
			seen[cidr] = true
		}
	}
	for _, n := range st.Networks {
		if !n.Connected {
			continue
		}
		if strings.EqualFold(n.Kind, "tailscale") {
			add("100.64.0.0/10")
			add("fd7a:115c:a1e0::/48")
		}
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv4)).To4(); ip != nil && !netaddr.IsInvalidProxyOrReservedIP(ip) {
			add(net.IPv4(ip[0], ip[1], ip[2], 0).String() + "/24")
		}
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv6)); ip != nil && ip.To4() == nil && !netaddr.IsInvalidProxyOrReservedIP(ip) {
			mask := net.CIDRMask(64, 128)
			add((&net.IPNet{IP: ip.Mask(mask), Mask: mask}).String())
		}
	}
	for _, p := range peers {
		for _, ipStr := range filterPeerIPs(p.IPv4s, false) {
			add(ipStr + "/32")
		}
		for _, ipStr := range filterPeerIPs(p.IPv6s, false) {
			add(ipStr + "/128")
		}
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}
