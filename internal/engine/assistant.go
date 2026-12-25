package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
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
	Peers           []assistantPeerSync `json:"peers,omitempty"`
	DirectEndpoints []string            `json:"direct_endpoints"`
}

// assistantConfig configures an assistantManager instance.
type assistantConfig struct {
	StateDir       string
	RunMode        string
	ControllerOnly bool
	NodeID         string
	LegacyID       string
	Client         *bridge.Client
	CallCore       func(method string, params, out any) error
	OnConnect      func()
	OnChange       func()
	Logf           func(format string, args ...any)
	ArbitratorOpts arbitrator.Options
}

// assistantManager coordinates EasyTier MyGo App Network Assistant IPC,
// service registration, standby wake leases, userspace SOCKS5 + inbound stream
// bridging, duplicate-network arbitration, peer resolution, and core sync.
type assistantManager struct {
	stateDir       string
	runMode        string
	controllerOnly bool
	nodeID         string
	legacyID       string
	client         *bridge.Client
	callCore       func(method string, params, out any) error
	onConnect      func()
	onChange       func()
	logf           func(format string, args ...any)
	arb            *arbitrator.Arbitrator

	mu                    sync.Mutex
	parentCtx             context.Context
	started               bool
	closed                bool
	useAppAssistant       bool
	keepLegacyBroadcast   bool
	servingHost           bool
	hasControllerSessions bool
	unattendedHost        bool

	connected        bool
	hubStatus        *bridge.Status
	hubPeers         []bridge.PeerRecord
	resolvedPeers    map[string]bridge.PeerRecord
	evals            map[string]arbitrator.Evaluation
	directEndpoints  []string
	lastDirectAt     time.Time
	directRefreshing bool
	lastSyncJSON     []byte
	lastErr          string

	watchCancel   context.CancelFunc
	watchReadyCh  chan struct{}
	svcSession    *bridge.Session
	leaseSession  *bridge.Session
	leaseReason   string
	inboundCancel context.CancelFunc
	inboundActive bool
	proxy         *assistantProxy

	reconcileCh chan struct{}
}

// newAssistantManager loads persisted assistant settings (applying desktop vs
// Android defaults) and constructs an assistantManager ready for Start.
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
	return &assistantManager{
		stateDir:            cfg.StateDir,
		runMode:             cfg.RunMode,
		controllerOnly:      cfg.ControllerOnly,
		nodeID:              cfg.NodeID,
		legacyID:            cfg.LegacyID,
		client:              client,
		callCore:            cfg.CallCore,
		onConnect:           cfg.OnConnect,
		onChange:            onChange,
		logf:                logf,
		arb:                 arbitrator.New(cfg.ArbitratorOpts),
		useAppAssistant:     settings.UseAppAssistant,
		keepLegacyBroadcast: settings.KeepLegacyHostBroadcast,
		resolvedPeers:       map[string]bridge.PeerRecord{},
		evals:               map[string]arbitrator.Evaluation{},
		reconcileCh:         make(chan struct{}, 1),
	}
}

// Start begins background EasyTier MyGo bridge watching and periodic arbitration
// reconciliation until ctx is cancelled.
// Side effects: spawns background watch and reconcile goroutines.
func (m *assistantManager) Start(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.started || m.closed {
		m.mu.Unlock()
		return
	}
	m.started = true
	m.parentCtx = ctx
	enabled := m.useAppAssistant
	if enabled {
		m.startWatchLocked()
	}
	m.mu.Unlock()

	go m.reconcileLoop(ctx)
	m.triggerReconcile()
}

// Close releases active bridge sessions, inbound forwarders, and loopback SOCKS5 proxy.
func (m *assistantManager) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	m.stopWatchLocked()
	m.teardownSessionsLocked()
	proxy := m.proxy
	m.proxy = nil
	m.mu.Unlock()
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
	m.mu.Unlock()

	if m.stateDir != "" {
		if err := fsutil.WriteJSON(filepath.Join(m.stateDir, assistantSettingsFile), saved); err != nil {
			return nil, err
		}
	}

	m.mu.Lock()
	var waitCh chan struct{}
	if started && !m.closed {
		if enabled {
			waitCh = m.startWatchLocked()
		} else {
			m.stopWatchLocked()
			m.connected = false
			m.hubStatus = nil
			m.hubPeers = nil
			clear(m.resolvedPeers)
			m.lastErr = ""
			m.arb.Reset()
			m.lastDirectAt = time.Time{}
			m.teardownSessionsLocked()
		}
	}
	m.mu.Unlock()

	if waitCh != nil {
		select {
		case <-waitCh:
		case <-time.After(350 * time.Millisecond):
		}
	}
	m.reconcileOnce(context.Background())
	m.onChange()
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
// identity consensus convergence, invalidating the cached assistant.sync payload
// so self-filtering and status snapshots refresh immediately.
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
	m.lastSyncJSON = nil
	m.mu.Unlock()
	m.triggerReconcile()
	m.onChange()
}

// SetLegacyID updates the host's 9-digit legacy ID (for example after an
// identity import or reset) and refreshes ServiceRegistration metadata if changed.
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
	oldSvc := m.svcSession
	m.svcSession = nil
	m.mu.Unlock()
	if oldSvc != nil {
		_ = oldSvc.Close()
		m.triggerReconcile()
	}
}

// SetRuntimeState updates host-serving, controller-session, and unattended-host
// activity flags, scheduling an asynchronous reconciliation on change.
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
	m.mu.Unlock()
	if changed {
		m.triggerReconcile()
	}
}

// NotifyProfilesChanged schedules immediate duplicate-network re-arbitration
// after Kyokai's EasyTier profiles are created, edited, joined, or removed.
func (m *assistantManager) NotifyProfilesChanged() {
	if m == nil {
		return
	}
	m.triggerReconcile()
}

// NotifyDirectEndpointsChanged invalidates cached direct endpoint detection
// and schedules an immediate refresh and assistant.sync push to kyokai-core
// (called when by_address settings change).
func (m *assistantManager) NotifyDirectEndpointsChanged() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	m.mu.Unlock()
	m.triggerReconcile()
}

// ResolveAndSync queries EasyTier MyGo on demand for targetID (either a 16-hex
// unified NodeID or a 9-digit legacy ID, plus standalone "Kyokai-<9d>" peers)
// and pushes any newly resolved routes into kyokai-core via assistant.routes.
func (m *assistantManager) ResolveAndSync(ctx context.Context, targetID string) {
	if m == nil {
		return
	}
	norm := localapi.NormalizeDeviceID(targetID)
	if norm == "" {
		return
	}
	m.mu.Lock()
	if !m.useAppAssistant || !m.connected || m.hubStatus == nil {
		m.mu.Unlock()
		return
	}
	hubSt := *m.hubStatus
	m.mu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	var matched []bridge.PeerRecord
	target, err := nodeid.ParseTarget(norm)
	if err == nil {
		switch target.Kind {
		case nodeid.KindNodeID:
			if peers, rerr := m.client.Resolve(rctx, bridge.ResolveQuery{NodeID: target.NodeID}); rerr == nil {
				matched = append(matched, peers...)
			}
		case nodeid.KindLegacyKyokaiID:
			for _, key := range []string{"legacy_id", "kyokai_legacy_id"} {
				if peers, rerr := m.client.Resolve(rctx, bridge.ResolveQuery{MetaKey: key, MetaValue: target.LegacyID}); rerr == nil {
					matched = append(matched, peers...)
				}
			}
			// Also scan live peers for standalone "Kyokai-<9d>" hostnames on shared networks.
			if all, perr := m.client.Peers(rctx); perr == nil {
				for _, p := range all {
					if extractLegacyID(p) == target.LegacyID {
						matched = append(matched, p)
					}
				}
			}
		}
	}
	if len(matched) == 0 {
		return
	}

	m.mu.Lock()
	for _, p := range matched {
		if key := peerCacheKey(p); key != "" {
			m.resolvedPeers[key] = p
		}
	}
	needsProxy := dataplaneNeedsSOCKS5(&hubSt)
	selfNodeID := m.nodeID
	m.mu.Unlock()

	syncPeers := m.buildSyncPeers(matched, &hubSt, needsProxy, selfNodeID)
	if len(syncPeers) == 0 || m.callCore == nil {
		return
	}
	_ = m.callCore("assistant.routes", map[string]any{
		"replace": false,
		"peers":   syncPeers,
	}, nil)
}

// Snapshot builds a read-only localapi.AssistantStatus suitable for Status and
// assistant.status responses. Never carries any secrets.
func (m *assistantManager) Snapshot() *localapi.AssistantStatus {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	out := &localapi.AssistantStatus{
		Enabled:                 m.useAppAssistant,
		KeepLegacyHostBroadcast: m.keepLegacyBroadcast,
		Connected:               m.useAppAssistant && m.connected && m.hubStatus != nil,
		ServiceRegistered:       m.svcSession != nil,
		LeaseActive:             m.leaseSession != nil,
		DirectEndpoints:         append([]string(nil), m.directEndpoints...),
		Error:                   m.lastErr,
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
			})
		}
	}

	netKinds := networkKindMap(st)
	peers := m.mergedPeersLocked()
	if len(peers) > 0 {
		out.Peers = make([]localapi.AssistantPeer, 0, len(peers))
		for _, p := range peers {
			nid := p.NodeID.Hex()
			if nid != "" && nid == m.nodeID {
				continue
			}
			legacy, hasKyokai, _ := inspectKyokaiPeer(p)
			kinds := peerNetworkKinds(p, netKinds)
			out.Peers = append(out.Peers, localapi.AssistantPeer{
				NodeID:       nid,
				LegacyID:     legacy,
				DisplayName:  p.DisplayName,
				IPv4s:        filterPeerIPs(p.IPv4s, p.SameHostVerified),
				IPv6s:        filterPeerIPs(p.IPv6s, p.SameHostVerified),
				ScopedDomain: p.ScopedDomain,
				NetworkKinds: kinds,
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
// Assistant-discovered Kyokai peers onto a localapi.Status snapshot.
func (m *assistantManager) AnnotateStatus(st *localapi.Status) {
	if m == nil || st == nil {
		return
	}
	st.Assistant = m.Snapshot()

	m.mu.Lock()
	evals := make(map[string]arbitrator.Evaluation, len(m.evals))
	for k, v := range m.evals {
		evals[k] = v
	}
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

	if st.Assistant == nil || !st.Assistant.Connected {
		return
	}
	// Preserve built-in Kyokai Network path metadata before merging Assistant peers
	// so route selectors can display Kyokai Network and EasyTier MyGo independently
	// while Network.Devices remains deduplicated per DeviceID for Home cards/CLI.
	idxByID := make(map[string]int, len(st.Network.Devices))
	for i := range st.Network.Devices {
		d := &st.Network.Devices[i]
		if d.Source != "assistant" && d.KyokaiPath == nil {
			d.KyokaiPath = &localapi.ChannelPath{
				Path:      d.Path,
				LatencyMS: d.LatencyMS,
				LAN:       d.LAN,
			}
		}
		idxByID[d.DeviceID] = i
	}
	for _, p := range st.Assistant.Peers {
		if !p.HasKyokai {
			continue
		}
		id := p.NodeID
		if id == "" {
			id = p.LegacyID
		}
		if id == "" || id == st.DeviceID || (st.LegacyDeviceID != "" && id == st.LegacyDeviceID) {
			continue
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
		dev := localapi.NetworkDevice{
			DeviceID:      id,
			LegacyID:      p.LegacyID,
			Path:          "direct",
			LatencyMS:     p.RTTMS,
			Source:        "assistant",
			NetworkKind:   kind,
			AssistantPath: assistPath,
			Name:          p.DisplayName,
		}
		if idx, exists := idxByID[id]; exists {
			prev := st.Network.Devices[idx]
			kyPath := prev.KyokaiPath
			if kyPath == nil && prev.Source != "assistant" {
				kyPath = &localapi.ChannelPath{
					Path:      prev.Path,
					LatencyMS: prev.LatencyMS,
					LAN:       prev.LAN,
				}
			}
			mergedAssist := pickBetterChannelPath(prev.AssistantPath, assistPath)
			var merged localapi.NetworkDevice
			if prev.Path != "direct" || (dev.LatencyMS > 0 && (prev.LatencyMS == 0 || dev.LatencyMS < prev.LatencyMS)) {
				merged = dev
				if merged.LegacyID == "" {
					merged.LegacyID = prev.LegacyID
				}
				if merged.Name == "" {
					merged.Name = prev.Name
				}
				merged.LAN = prev.LAN
			} else {
				merged = prev
				if merged.LegacyID == "" {
					merged.LegacyID = dev.LegacyID
				}
				if merged.Name == "" {
					merged.Name = dev.Name
				}
			}
			merged.KyokaiPath = kyPath
			merged.AssistantPath = mergedAssist
			st.Network.Devices[idx] = merged
			continue
		}
		if p.NodeID != "" && p.LegacyID != "" {
			if lidx, lexists := idxByID[p.LegacyID]; lexists {
				prev := st.Network.Devices[lidx]
				if prev.KyokaiPath != nil {
					cp := *prev.KyokaiPath
					dev.KyokaiPath = &cp
				} else if prev.Source != "assistant" {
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

// startWatchLocked starts the bridge.Watch reconnect loop (caller holds m.mu)
// and returns a channel closed once the first watch attempt either connects or fails.
func (m *assistantManager) startWatchLocked() chan struct{} {
	if m.watchCancel != nil || m.parentCtx == nil {
		return nil
	}
	wctx, cancel := context.WithCancel(m.parentCtx)
	m.watchCancel = cancel
	ready := make(chan struct{})
	m.watchReadyCh = ready
	go m.watchLoop(wctx, ready)
	return ready
}

// stopWatchLocked stops any active bridge.Watch loop (caller holds m.mu).
func (m *assistantManager) stopWatchLocked() {
	if m.watchCancel != nil {
		m.watchCancel()
		m.watchCancel = nil
	}
	if m.watchReadyCh != nil {
		close(m.watchReadyCh)
		m.watchReadyCh = nil
	}
}

// signalWatchReadyLocked closes watchReadyCh once if still open (caller holds m.mu).
func (m *assistantManager) signalWatchReadyLocked(ready chan struct{}) {
	if ready != nil && m.watchReadyCh == ready {
		close(m.watchReadyCh)
		m.watchReadyCh = nil
	}
}

// watchLoop maintains a coalesced bridge.Watch subscription against EasyTier MyGo
// with bounded backoff when the assistant is not installed or restarts.
func (m *assistantManager) watchLoop(ctx context.Context, ready chan struct{}) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := m.client.Watch(ctx, func(ev bridge.WatchEvent) {
			backoff = time.Second
			m.handleWatchEvent(ev, ready)
		})
		if ctx.Err() != nil {
			m.mu.Lock()
			m.signalWatchReadyLocked(ready)
			m.mu.Unlock()
			return
		}
		m.handleDisconnect(err, ready)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

// handleWatchEvent records a fresh hub status/peers snapshot and reconciles immediately.
func (m *assistantManager) handleWatchEvent(ev bridge.WatchEvent, ready chan struct{}) {
	m.mu.Lock()
	if !m.useAppAssistant || m.closed {
		m.signalWatchReadyLocked(ready)
		m.mu.Unlock()
		return
	}
	wasConnected := m.connected
	prevHubNodeID := ""
	if m.hubStatus != nil {
		prevHubNodeID = m.hubStatus.NodeID.Hex()
	}
	m.connected = true
	m.lastErr = ""
	nextHubNodeID := prevHubNodeID
	if ev.Status != nil {
		cp := *ev.Status
		if m.hubStatus == nil || m.hubStatus.DNSAddr != cp.DNSAddr || len(m.hubStatus.Networks) != len(cp.Networks) {
			m.lastDirectAt = time.Time{}
		}
		m.hubStatus = &cp
		nextHubNodeID = cp.NodeID.Hex()
	}
	if ev.Peers != nil {
		m.hubPeers = append([]bridge.PeerRecord(nil), ev.Peers...)
	}
	onConnect := m.onConnect
	shouldReconcileNodeID := onConnect != nil && (!wasConnected || (nextHubNodeID != "" && nextHubNodeID != prevHubNodeID))
	m.signalWatchReadyLocked(ready)
	m.mu.Unlock()

	if shouldReconcileNodeID {
		go onConnect()
	}
	m.triggerReconcile()
	m.onChange()
}

// handleDisconnect clears live hub state and schedules debounced reconciliation.
func (m *assistantManager) handleDisconnect(err error, ready chan struct{}) {
	m.mu.Lock()
	wasConnected := m.connected
	m.connected = false
	m.hubStatus = nil
	m.hubPeers = nil
	clear(m.resolvedPeers)
	if err != nil && !errors.Is(err, bridge.ErrUnavailable) && !errors.Is(err, context.Canceled) {
		m.lastErr = err.Error()
	} else {
		m.lastErr = ""
	}
	if wasConnected {
		m.lastDirectAt = time.Time{}
	}
	m.teardownSessionsLocked()
	m.signalWatchReadyLocked(ready)
	m.mu.Unlock()

	if wasConnected {
		m.logf("EasyTier MyGo App Network Assistant disconnected")
		m.onChange()
	}
	m.triggerReconcile()
}

// triggerReconcile wakes reconcileLoop without blocking callers.
func (m *assistantManager) triggerReconcile() {
	select {
	case m.reconcileCh <- struct{}{}:
	default:
	}
}

// reconcileLoop runs reconciliation on triggers and every 2s (covering the 3s
// arbitrator disconnect debounce and periodic netaddr endpoint refresh).
func (m *assistantManager) reconcileLoop(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			m.Close()
			return
		case <-m.reconcileCh:
		case <-tick.C:
		}
		m.reconcileOnce(ctx)
	}
}

// reconcileOnce aligns service registration, wake lease, loopback SOCKS5 bridge,
// inbound stream forwarders, duplicate-network arbitration, netaddr endpoints,
// and kyokai-core's assistant.sync state.
func (m *assistantManager) reconcileOnce(ctx context.Context) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	enabled := m.useAppAssistant
	connected := enabled && m.connected && m.hubStatus != nil
	var hubCopy *bridge.Status
	if connected {
		cp := *m.hubStatus
		hubCopy = &cp
	}
	servingHost := m.servingHost
	hasControllers := m.hasControllerSessions
	unattendedHost := m.unattendedHost
	keepLegacySetting := m.keepLegacyBroadcast
	needDirectRefresh := !m.directRefreshing && (m.lastDirectAt.IsZero() || time.Since(m.lastDirectAt) >= 30*time.Second)
	if needDirectRefresh {
		m.directRefreshing = true
	}
	m.mu.Unlock()

	// 1. Refresh proxy-clean local direct endpoints asynchronously so slow mDNS/CLI
	// probes never delay service registration, arbitration, or core assistant.sync.
	if needDirectRefresh {
		go func(hc *bridge.Status) {
			eps := detectCleanDirectEndpoints(ctx, hc)
			m.mu.Lock()
			changed := !slices.Equal(m.directEndpoints, eps)
			m.directEndpoints = eps
			m.lastDirectAt = time.Now()
			m.directRefreshing = false
			m.mu.Unlock()
			if changed {
				m.triggerReconcile()
			}
			m.onChange()
		}(hubCopy)
	}

	// 2. Maintain ServiceRegistration on Desktop whenever host access is active.
	wantService := connected && !m.controllerOnly && servingHost
	m.syncServiceSession(ctx, wantService)

	// 3. Maintain Standby Wake Lease when controller sessions or unattended desktop host access are active.
	wantLeaseReason := ""
	if connected {
		switch {
		case hasControllers:
			wantLeaseReason = "active-controller-session"
		case !m.controllerOnly && unattendedHost && servingHost:
			wantLeaseReason = "unattended-host-access"
		}
	}
	m.syncLeaseSession(ctx, wantLeaseReason)

	// 4. Maintain loopback SOCKS5 TCP+UDP adapter when hub runs in userspace / unrouted mode.
	needsProxy := connected && dataplaneNeedsSOCKS5(hubCopy)
	socks5Addr := m.syncLoopbackProxy(needsProxy)

	// 5. Maintain inbound virtual stream forwarding (bridge.ListenInbound -> 127.0.0.1:47310).
	wantInboundBridge := connected && !m.controllerOnly && servingHost && dataplaneNeedsInboundForward(hubCopy)
	m.syncInboundForwarder(wantInboundBridge)

	// 6. Run duplicate-network arbitration across Kyokai's EasyTier profiles.
	var pausedProfiles []string
	var evalMap map[string]arbitrator.Evaluation
	if m.callCore != nil {
		var nets localapi.NetworkProfiles
		if err := m.callCore("network.profiles", nil, &nets); err == nil {
			configs := make([]arbitrator.NetworkConfig, 0, len(nets.Profiles))
			keepLegacy := !m.controllerOnly && servingHost && keepLegacySetting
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
			evals := m.arb.Evaluate(configs, hubCopy)
			evalMap = make(map[string]arbitrator.Evaluation, len(evals))
			for _, ev := range evals {
				evalMap[ev.NetworkID] = ev
				if ev.Decision == arbitrator.DelegatedToHub {
					pausedProfiles = append(pausedProfiles, ev.NetworkID)
				}
			}
			slices.Sort(pausedProfiles)
		}
	}

	m.mu.Lock()
	if evalMap != nil {
		m.evals = evalMap
	}
	peers := m.mergedPeersLocked()
	selfNodeID := m.nodeID
	directEndpoints := make([]string, len(m.directEndpoints))
	copy(directEndpoints, m.directEndpoints)
	m.mu.Unlock()

	// 7. Build and push deduplicated assistant.sync payload into kyokai-core.
	payload := assistantSyncPayload{
		Enabled:         enabled,
		Connected:       connected,
		SOCKS5Addr:      socks5Addr,
		PausedProfiles:  pausedProfiles,
		DirectEndpoints: directEndpoints,
	}
	if connected && hubCopy != nil {
		payload.Dataplane = string(hubCopy.Dataplane)
		payload.CallerRouted = hubCopy.CallerRouted
		payload.DNSAddr = hubCopy.DNSAddr
		// Always push active overlay CIDRs so kyokai-core's socks5_for_address
		// routes peer-synced non-CGNAT EasyTier / Tailscale IPv6 direct routes
		// through the Assistant SOCKS5 proxy even in userspace_socks5,
		// android_userspace, or controller-only modes. InboundOverlay stays
		// strictly gated on desktop TUN/VPN host serving below.
		cidrs := buildOverlayCIDRs(hubCopy, peers)
		payload.OverlayCIDRs = cidrs
		if !m.controllerOnly && servingHost {
			// Always enable loopback 127.0.0.1:47310 while Assistant is connected
			// and host access is active: zero physical LAN exposure, and serves
			// Desktop Fusion Mode (which forwards overlay ports to 127.0.0.1),
			// No-Privileges Userspace Mode, and bridge.ListenInbound forwards.
			payload.InboundLoopback = true
			if hubCopy.Dataplane == bridge.DataplaneTUN || hubCopy.Dataplane == bridge.DataplaneAndroidVPN {
				localIPs := buildOverlayLocalIPs(hubCopy)
				if len(localIPs) > 0 && len(cidrs) > 0 {
					payload.InboundOverlay = true
					payload.OverlayLocalIPs = localIPs
				}
			}
		}
		payload.Peers = m.buildSyncPeers(peers, hubCopy, needsProxy, selfNodeID)
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	m.mu.Lock()
	unchanged := bytes.Equal(m.lastSyncJSON, raw)
	m.mu.Unlock()
	if unchanged || m.callCore == nil {
		return
	}
	if err := m.callCore("assistant.sync", payload, nil); err == nil {
		m.mu.Lock()
		m.lastSyncJSON = raw
		m.mu.Unlock()
		m.onChange()
	}
}

// syncServiceSession registers or unregisters Kyokai's port 47310 service with EasyTier MyGo.
func (m *assistantManager) syncServiceSession(ctx context.Context, want bool) {
	m.mu.Lock()
	legacy := m.legacyID
	cur := m.svcSession
	if cur != nil {
		select {
		case <-cur.Done():
			m.svcSession = nil
			cur = nil
		default:
		}
	}
	if !want {
		m.svcSession = nil
		m.mu.Unlock()
		if cur != nil {
			_ = cur.Close()
		}
		return
	}
	if cur != nil {
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	meta := map[string]string{}
	if legacy != "" {
		meta["legacy_id"] = legacy
		meta["kyokai_legacy_id"] = legacy
	}
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	sess, err := m.client.RegisterServiceSession(sctx, bridge.ServiceRegistration{
		AppID:   kyokaiAppID,
		AppName: kyokaiAppName,
		Service: kyokaiServiceName,
		Port:    kyokaiDataPort,
		Protos:  []string{"tcp", "udp"},
		Meta:    meta,
	})
	cancel()
	if err != nil {
		return
	}

	m.mu.Lock()
	if m.closed || !m.useAppAssistant || !m.connected || !m.servingHost {
		m.mu.Unlock()
		_ = sess.Close()
		return
	}
	m.svcSession = sess
	m.mu.Unlock()
	m.onChange()
}

// syncLeaseSession acquires, updates, or releases Kyokai's standby keep-awake lease.
func (m *assistantManager) syncLeaseSession(ctx context.Context, reason string) {
	m.mu.Lock()
	cur := m.leaseSession
	curReason := m.leaseReason
	if cur != nil {
		select {
		case <-cur.Done():
			m.leaseSession = nil
			m.leaseReason = ""
			cur = nil
			curReason = ""
		default:
		}
	}
	if reason == "" {
		m.leaseSession = nil
		m.leaseReason = ""
		m.mu.Unlock()
		if cur != nil {
			_ = cur.Close()
			m.onChange()
		}
		return
	}
	if cur != nil && curReason == reason {
		m.mu.Unlock()
		return
	}
	m.leaseSession = nil
	m.leaseReason = ""
	m.mu.Unlock()
	if cur != nil {
		_ = cur.Close()
	}

	lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	sess, err := m.client.AcquireLease(lctx, bridge.LeaseRequest{
		AppID:   kyokaiAppID,
		AppName: kyokaiAppName,
		Reason:  reason,
	})
	cancel()
	if err != nil {
		return
	}

	m.mu.Lock()
	if m.closed || !m.useAppAssistant || !m.connected {
		m.mu.Unlock()
		_ = sess.Close()
		return
	}
	m.leaseSession = sess
	m.leaseReason = reason
	m.mu.Unlock()
	m.onChange()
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
	if m.closed || !m.useAppAssistant {
		m.mu.Unlock()
		_ = p.Close()
		return ""
	}
	m.proxy = p
	addr := p.Addr()
	m.mu.Unlock()
	return addr
}

// syncInboundForwarder starts or stops bridge.ListenInbound virtual stream forwarding.
func (m *assistantManager) syncInboundForwarder(want bool) {
	m.mu.Lock()
	if !want {
		if m.inboundCancel != nil {
			m.inboundCancel()
			m.inboundCancel = nil
			m.inboundActive = false
		}
		m.mu.Unlock()
		return
	}
	if m.inboundActive || m.parentCtx == nil {
		m.mu.Unlock()
		return
	}
	inCtx, cancel := context.WithCancel(m.parentCtx)
	m.inboundCancel = cancel
	m.inboundActive = true
	m.mu.Unlock()

	go m.runInboundAcceptLoop(inCtx, "tcp")
	go m.runInboundAcceptLoop(inCtx, "udp")
}

// runInboundAcceptLoop accepts inbound virtual streams for proto ("tcp" or "udp")
// from EasyTier MyGo and forwards them to kyokai-core's 127.0.0.1:47310 listener.
func (m *assistantManager) runInboundAcceptLoop(ctx context.Context, proto string) {
	ln := m.client.ListenInbound(ctx, bridge.ListenRequest{
		AppID:   kyokaiAppID,
		Service: kyokaiServiceName,
		Port:    kyokaiDataPort,
		Proto:   proto,
	})
	defer ln.Close()
	backoff := 200 * time.Millisecond
	for ctx.Err() == nil {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var apiErr *bridge.APIError
			if errors.As(err, &apiErr) && (apiErr.Code == bridge.CodeUnsupported || apiErr.Code == bridge.CodeDisabled) {
				// Hub does not support inbound forwarding for this protocol.
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, 3*time.Second)
			continue
		}
		backoff = 200 * time.Millisecond
		if proto == "udp" {
			go forwardUDPStreamToLoopback(ctx, conn, kyokaiDataPort)
		} else {
			go forwardStreamToLoopback(ctx, conn, kyokaiDataPort)
		}
	}
}

// teardownSessionsLocked closes service, lease, and inbound forwarders (caller holds m.mu).
func (m *assistantManager) teardownSessionsLocked() {
	if m.svcSession != nil {
		_ = m.svcSession.Close()
		m.svcSession = nil
	}
	if m.leaseSession != nil {
		_ = m.leaseSession.Close()
		m.leaseSession = nil
		m.leaseReason = ""
	}
	if m.inboundCancel != nil {
		m.inboundCancel()
		m.inboundCancel = nil
		m.inboundActive = false
	}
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

// buildSyncPeers translates bridge peer records into sanitized candidate routes for kyokai-core.
func (m *assistantManager) buildSyncPeers(peers []bridge.PeerRecord, hubSt *bridge.Status, viaSOCKS5 bool, selfNodeID string) []assistantPeerSync {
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
	slices.SortFunc(out, func(a, b assistantPeerSync) int {
		if c := strings.Compare(a.NodeID, b.NodeID); c != 0 {
			return c
		}
		return strings.Compare(a.LegacyID, b.LegacyID)
	})
	return out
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

// dataplaneNeedsInboundForward reports whether inbound virtual streams arrive via bridge.ListenInbound.
func dataplaneNeedsInboundForward(st *bridge.Status) bool {
	return dataplaneNeedsSOCKS5(st)
}

// inspectKyokaiPeer checks whether p advertises Kyokai via bridge ServiceRegistration
// or via a standalone "Kyokai-<9d>" hostname on a shared EasyTier network.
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
	for _, candidate := range []string{p.DisplayName, strings.Split(p.ScopedDomain, ".")[0]} {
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
