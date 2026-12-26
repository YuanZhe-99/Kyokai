package engine

import (
	"context"
	"errors"
	"net"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// selfNodeID returns this device's parsed 64-bit NodeID lock-free for peerdisc
// self-filtering (safe to invoke while m.mu is held).
func (m *assistantManager) selfNodeID() nodeid.NodeID {
	if p := m.selfIDAtomic.Load(); p != nil {
		return *p
	}
	return nodeid.NodeID{}
}

// effectiveHostPortLocked uses the default only for legacy cores without listener receipts.
func (m *assistantManager) effectiveHostPortLocked() uint16 {
	if m.suspended || !m.inboundReadyLocked() {
		return 0
	}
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
		port := m.effectiveHostPortLocked()
		if port == 0 {
			return kyokaiServiceName + "-" + m.nodeID
		}
		return peerdisc.FormatMeshHostname(kyokaiServiceName, m.nodeID, port)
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
	if connected != wasConnected || connected && (!reflect.DeepEqual(m.hubStatus, snap.Status) || !reflect.DeepEqual(m.hubPeers, snap.Peers)) {
		m.stateVersion++
		clear(m.resolvedPeers)
	}
	m.connected = connected
	m.serviceRegistered = snap.ServiceRegistered
	m.registeredTCPPort = snap.RegisteredServicePort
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
			if m.loopbackTCPPort != 0 {
				m.loopbackTCPPort = 0
				m.lastSyncJSON = nil
			}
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
	m.loopbackTCPPort = 0
	m.cancelDeadlinesLocked()
	if m.coreGeneration != 0 || m.inboundProtocols != nil {
		m.inboundProtocols = []string{}
		m.hostPort = 0
	}
	m.stateVersion++
	m.syncedProxies = nil
	m.directEndpoints = nil
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	m.mu.Unlock()

	m.syncServiceRegistration()
	m.syncLANAdvertisement()
	m.syncDiscoverySuspension()
	m.syncLoopbackProxies()
	m.pushCoreSync(context.Background())
	m.mu.Lock()
	stillSuspended := m.suspended && !m.closed
	m.mu.Unlock()
	if stillSuspended && m.closeBridge != nil {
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
	if runtime.GOOS == "android" {
		androidhost.WakeBridge()
	}
	m.suspended = false
	m.cancelDeadlinesLocked()
	m.stateVersion++
	m.lastSyncJSON = nil
	m.mu.Unlock()

	m.syncDiscoverySuspension()
	m.syncLANAdvertisement()
	m.triggerSync()
	m.onChange()
}

// syncDiscoverySuspension reads the latest lifecycle state after any pending advertisement finishes.
func (m *assistantManager) syncDiscoverySuspension() {
	m.lanMu.Lock()
	defer m.lanMu.Unlock()
	m.mu.Lock()
	closed, suspended := m.closed, m.suspended
	m.mu.Unlock()
	if !closed && m.disc != nil {
		m.disc.SetSuspended(suspended)
	}
}

// handleInboundConn forwards an accepted bridge.ListenInbound stream to
// kyokai-core's actual bound loopback port (47310 or dynamic OS fallback),
// dispatching TCP vs UDP from conn.LocalAddr().Network().
func (m *assistantManager) handleInboundConn(conn net.Conn) {
	m.mu.Lock()
	if m.closed || m.suspended || !m.inboundReadyLocked() {
		m.mu.Unlock()
		_ = conn.Close()
		return
	}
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

// arbitratorConfigs reads joined profiles from the core without holding m.mu.
func (m *assistantManager) arbitratorConfigs() []arbitrator.NetworkConfig {
	var nets localapi.NetworkProfiles
	if err := m.callCore("network.profiles", nil, &nets); err != nil {
		return nil
	}

	configs := make([]arbitrator.NetworkConfig, 0, len(nets.Profiles))
	for _, p := range nets.Profiles {
		if !p.Joined || strings.TrimSpace(p.PublicNetID) == "" {
			continue
		}
		configs = append(configs, arbitrator.NetworkConfig{
			ID:          p.ID,
			PublicNetID: p.PublicNetID,
		})
	}
	return configs
}

// arbitrateLocked evaluates only admitted reads against the current hub. Evaluate
// mutates disconnect history, so it must share the same lock as publication.
func (m *assistantManager) arbitrateLocked(configs []arbitrator.NetworkConfig) {
	for i := range configs {
		configs[i].RequireInboundTCP = !m.controllerOnly && m.servingHost
		configs[i].KeepLegacyHostBroadcast = configs[i].RequireInboundTCP && m.keepLegacyBroadcast
	}
	var hub *bridge.Status
	if m.useAppAssistant && m.connected {
		hub = m.hubStatus
		// Native forwarding applies only to this host port. Preserve the raw
		// snapshot for bridge listeners, proxy selection and caller routing.
		if !m.controllerOnly && m.servingHost && !m.suspended && m.serviceRegistered && m.loopbackTCPPort != 0 && m.loopbackTCPPort == m.registeredTCPPort {
			hub = bridge.WithLoopbackTCP(hub, m.loopbackTCPPort)
		}
	}
	evals := m.arb.Evaluate(configs, hub)
	evalMap := make(map[string]arbitrator.Evaluation, len(evals))
	var paused []string
	for _, ev := range evals {
		evalMap[ev.NetworkID] = ev
		if ev.Decision == arbitrator.DelegatedToHub {
			paused = append(paused, ev.NetworkID)
		}
	}
	slices.Sort(paused)

	if !slices.Equal(m.pausedProfiles, paused) {
		m.stateVersion++
	}
	m.evals = evalMap
	m.pausedProfiles = paused

	// The bridge hook runs before OnUpdate. Keep a single writer here and
	// wake it once without extending the deadline on unrelated syncs.
	if !arbitrator.HasDebouncePending(evals) {
		if m.arbTimer != nil {
			m.arbTimer.Stop()
			m.arbTimer = nil
		}
	} else if m.arbTimer == nil {
		var timer *time.Timer
		timer = time.AfterFunc(m.arbDebounce, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.arbTimer == timer {
				m.arbTimer = nil
				m.triggerSync()
			}
		})
		m.arbTimer = timer
	}
}

// observeCore retires native acknowledgments when a new core replaces the old instance.
func (m *assistantManager) observeCore(gen uint64) {
	if gen == 0 {
		return
	}
	m.mu.Lock()
	if m.closed || gen <= m.coreGeneration {
		m.mu.Unlock()
		return
	}
	m.retireCoreLocked(gen)
	m.mu.Unlock()
	m.syncServiceRegistration()
	m.syncLANAdvertisement()
	m.triggerSync()
}

// retireCoreLocked discards receipts, temporary routes and port-derived data from the previous core.
func (m *assistantManager) retireCoreLocked(gen uint64) {
	m.cancelDeadlinesLocked()
	m.stateVersion++
	m.coreGeneration = gen
	m.lastSyncJSON = nil
	m.syncedProxies = nil
	m.inboundProtocols = []string{}
	m.loopbackTCPPort = 0
	m.inboundError = ""
	m.hostPort = 0
	m.directEndpoints = nil
	m.lastDirectAt = time.Time{}
}

// inboundReadyLocked retains legacy behavior only for older cores without protocol receipts.
func (m *assistantManager) inboundReadyLocked() bool {
	return m.inboundProtocols == nil && m.coreGeneration == 0 || m.hostPort != 0 && slices.Contains(m.inboundProtocols, "tcp")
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
	want := !m.controllerOnly && !m.suspended && m.servingHost && m.inboundReadyLocked()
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
	protocols := slices.Clone(m.inboundProtocols)
	if protocols == nil {
		protocols = []string{"tcp", "udp"}
	}
	sig := strconv.Itoa(int(port)) + "|" + m.nodeID + "|" + m.displayName + "|" + m.legacyID + "|" + strings.Join(protocols, ",")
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
		Protos:  protocols,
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
	m.lanMu.Lock()
	defer m.lanMu.Unlock()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	want := !m.controllerOnly && m.servingHost && m.byAddressOn && !m.suspended && m.nodeID != "" && m.inboundReadyLocked()
	port := m.effectiveHostPortLocked()
	name := m.displayName
	legacy := m.legacyID
	nid := m.nodeID
	sig := ""
	if want {
		sig = strconv.Itoa(int(port)) + "|" + nid + "|" + name + "|" + legacy
	}
	if !m.lanUnconfirmed && sig == m.lastLANAdSig {
		m.lanRetry.reset()
		m.mu.Unlock()
		return
	}
	m.mu.Unlock()

	var meta map[string]string
	if legacy != "" {
		meta = map[string]string{
			"legacy_id":        legacy,
			"kyokai_legacy_id": legacy,
		}
	}
	var err error
	if want {
		err = m.publishLAN(port, name, runtime.GOOS, meta)
	} else {
		err = m.withdrawLAN()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.lanUnconfirmed = err != nil
	if err != nil {
		m.retryLocked(&m.lanRetry)
		return
	}
	m.lanRetry.reset()
	m.lastLANAdSig = sig
}
