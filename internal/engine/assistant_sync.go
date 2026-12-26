package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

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
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		return
	}
	if m.suspended {
		m.mu.Unlock()
		m.syncLANAdvertisement()
		m.pushCoreSync(ctx)
		return
	}
	if m.callCore != nil {
		// Configure and the sync loop can read different profiles at the same version.
		m.arbitrationSeq++
		seq, version := m.arbitrationSeq, m.stateVersion
		m.mu.Unlock()
		configs := m.arbitratorConfigs()
		m.mu.Lock()
		if m.closed || m.suspended || ctx.Err() != nil || version != m.stateVersion || seq != m.arbitrationSeq {
			m.mu.Unlock()
			return
		}
		m.arbitrateLocked(configs)
	}
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	port := m.effectiveHostPortLocked()
	needDirectRefresh := port != 0 && !m.directRefreshing && m.lastDirectAt.IsZero()
	version := m.stateVersion
	if needDirectRefresh {
		m.directRefreshing = true
	}
	m.mu.Unlock()

	if needDirectRefresh {
		go func(hc *bridge.Status, p uint16) {
			dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			eps, readErr := detectCleanDirectEndpoints(dctx, hc, p)
			cancel()
			m.mu.Lock()
			if m.closed || m.suspended || version != m.stateVersion || ctx.Err() != nil {
				m.directRefreshing = false
				retry := !m.closed && !m.suspended && m.lastDirectAt.IsZero()
				m.mu.Unlock()
				if retry {
					m.triggerSync()
				}
				return
			}
			if readErr != nil {
				m.directRefreshing = false
				m.mu.Unlock()
				return
			}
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
	m.syncLoopbackProxies()
	m.pushCoreSync(ctx)
}

// pushCoreSync marshals and pushes the deduplicated assistant.sync payload to
// kyokai-core, capturing any dynamically allocated inbound_port fallback.
func (m *assistantManager) pushCoreSync(ctx context.Context) {
	if m == nil || m.callCore == nil {
		return
	}
	m.commitMu.Lock()
	updated, portUpdated := m.commitSnapshot(ctx)
	m.commitMu.Unlock()
	if portUpdated {
		m.syncServiceRegistration()
		m.syncLANAdvertisement()
		m.triggerSync()
	}
	if updated {
		m.onChange()
	}
}

// commitSnapshot reads state after admission and discards receipts superseded during native I/O.
func (m *assistantManager) commitSnapshot(ctx context.Context) (bool, bool) {
	m.mu.Lock()
	if m.closed || ctx.Err() != nil {
		m.mu.Unlock()
		return false, false
	}
	version := m.stateVersion
	enabled := m.useAppAssistant
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	connected := enabled && m.connected && hubCopy != nil && !m.suspended
	servingHost := m.servingHost
	suspended := m.suspended
	needsProxy := connected && dataplaneNeedsSOCKS5(hubCopy)
	var socks5ByNetwork map[string]string
	if connected {
		socks5ByNetwork = make(map[string]string)
		for _, n := range hubCopy.Networks {
			if n.Connected && (needsProxy || n.ScopedSOCKS5) && n.ID != "" && strings.TrimSpace(n.ID) == n.ID {
				// Retain unavailable scopes so address-only requests cannot mistake
				// one working listener for a unique network.
				socks5ByNetwork[n.ID] = ""
				if key, ok := proxyKeyForNetwork(hubCopy, n.ID); ok && m.proxies[key] != nil {
					socks5ByNetwork[n.ID] = m.proxies[key].Addr()
				}
			}
		}
	}
	pausedProfiles := append([]string{}, m.pausedProfiles...)
	directEndpoints := append([]string{}, m.directEndpoints...)
	selfNodeID := m.nodeID
	meshHostname := m.effectiveMeshHostnameLocked()
	discSnap := m.ensureDiscSnapshotLocked()
	rawPeers := m.mergedPeersLocked()
	if len(m.resolvedPeers) > 0 {
		m.expireRoutesAtLocked(m.resolvedUntil)
	}
	if len(discSnap.Peers) > 0 && discSnap.ValidUntil.After(time.Now()) {
		m.expireRoutesAtLocked(discSnap.ValidUntil)
	}
	m.mu.Unlock()

	payload := assistantSyncPayload{
		Enabled:         enabled,
		Connected:       connected,
		SOCKS5ByNetwork: socks5ByNetwork,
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
	if suspended {
		payload.Peers = nil
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return false, false
	}
	m.mu.Lock()
	unchanged := m.closed || version != m.stateVersion || bytes.Equal(m.lastSyncJSON, raw)
	m.mu.Unlock()
	if unchanged || ctx.Err() != nil {
		return false, false
	}

	var reply assistantSyncReply
	err = m.callCore("assistant.sync", payload, &reply)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || version != m.stateVersion {
		m.lastSyncJSON = nil
		m.loopbackTCPPort = 0
		return false, false
	}
	if err != nil || reply.CoreGeneration != 0 && reply.CoreGeneration < m.coreGeneration {
		m.lastSyncJSON = nil
		m.loopbackTCPPort = 0
		m.retryLocked(&m.coreRetry)
		return false, false
	}
	if reply.CoreGeneration > m.coreGeneration && m.coreGeneration != 0 {
		// This payload was assembled from the previous generation's evidence.
		m.retireCoreLocked(reply.CoreGeneration)
		return true, true
	}
	if reply.CoreGeneration > 0 {
		m.coreGeneration = reply.CoreGeneration
	}
	m.lastSyncJSON = raw
	m.syncedProxies = maps.Clone(socks5ByNetwork)
	portUpdated := m.applyListenerLocked(&payload, reply)
	m.inboundError = reply.InboundError
	for _, stopped := range reply.StoppedProfiles {
		if !stopped {
			m.lastSyncJSON = nil
			m.inboundError = "network stop pending"
			m.retryLocked(&m.coreRetry)
			return true, portUpdated
		}
	}
	m.coreRetry.reset()
	return true, portUpdated
}

// applyListenerLocked retains omitted legacy registration fields but requires
// fresh evidence for native IPv4 loopback delegation.
func (m *assistantManager) applyListenerLocked(payload *assistantSyncPayload, reply assistantSyncReply) bool {
	// With no overlay request the only possible listeners are the IPv4
	// wildcard and dedicated loopback sockets. A combined receipt could
	// describe just an overlay socket. Legacy defaults prove neither bind.
	var loopbackPort uint16
	if payload.InboundLoopback && !payload.InboundOverlay && slices.Contains(reply.InboundProtocols, "tcp") {
		loopbackPort = reply.InboundPort
	}
	proofChanged := m.loopbackTCPPort != loopbackPort
	m.loopbackTCPPort = loopbackPort

	port, protocols := m.hostPort, m.inboundProtocols
	if reply.InboundProtocols != nil {
		protocols = reply.InboundProtocols
	}
	if reply.portPresent && reply.InboundPort == 0 || reply.InboundProtocols != nil && !slices.Contains(reply.InboundProtocols, "tcp") {
		port, protocols = 0, []string{}
	} else if reply.InboundPort != 0 {
		port = reply.InboundPort
		if reply.InboundProtocols == nil && m.coreGeneration == 0 {
			protocols = nil
		}
	}
	changed := (protocols == nil) != (m.inboundProtocols == nil) || !slices.Equal(protocols, m.inboundProtocols)
	m.inboundProtocols = slices.Clone(protocols)
	if port != m.hostPort || changed && !m.inboundReadyLocked() {
		m.hostPort = port
		m.stateVersion++
		m.directEndpoints = nil
		m.lastDirectAt = time.Time{}
		changed = true
	}
	return changed || proofChanged
}
