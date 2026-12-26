package engine

import (
	"context"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// RefreshDiscovery runs strictly on-demand Channel 3 LAN mDNS queries in
// parallel with bounded Channel 1 ProbeEndpoint checks across unverified
// overlay peers, updates local direct endpoints,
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

	m.mu.Lock()
	version := m.stateVersion
	inactive := m.closed || m.suspended
	m.mu.Unlock()
	if inactive {
		return m.Snapshot()
	}
	input := m.peerDiscInput()
	snap := m.disc.Refresh(rctx, input)

	m.mu.Lock()
	if m.closed || m.suspended || version != m.stateVersion || rctx.Err() != nil {
		m.mu.Unlock()
		return m.Snapshot()
	}
	m.discSnap = snap
	m.discSnapBuilt = true
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	hubCopy := cloneHubStatusPtr(m.hubStatus)
	port := m.effectiveHostPortLocked()
	m.mu.Unlock()

	var eps []string
	var readErr error
	if port != 0 {
		eps, readErr = detectCleanDirectEndpoints(rctx, hubCopy, port)
	}
	m.mu.Lock()
	if m.closed || m.suspended || version != m.stateVersion || rctx.Err() != nil {
		m.mu.Unlock()
		return m.Snapshot()
	}
	if readErr == nil && port != 0 {
		m.directEndpoints = eps
		m.lastDirectAt = time.Now()
	}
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
	if m.closed || m.suspended {
		m.mu.Unlock()
		return
	}
	version := m.stateVersion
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
			if version != m.stateVersion || m.closed || m.suspended {
				m.mu.Unlock()
				return
			}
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
			if version != m.stateVersion || m.closed || m.suspended {
				m.mu.Unlock()
				return
			}
			clear(m.resolvedPeers)
			m.resolvedUntil = time.Now().Add(30 * time.Second)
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
	m.commitRoutes(rctx, version, syncPeers)
}

// commitRoutes serializes incremental writes with full snapshots and bounds their lifetime.
func (m *assistantManager) commitRoutes(rctx context.Context, version uint64, syncPeers []assistantPeerSync) {
	m.commitMu.Lock()
	defer m.commitMu.Unlock()
	m.mu.Lock()
	valid := !m.closed && !m.suspended && version == m.stateVersion
	m.mu.Unlock()
	if !valid || rctx.Err() != nil {
		return
	}
	err := m.callCore("assistant.routes", map[string]any{
		"replace": false,
		"peers":   syncPeers,
	}, nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastSyncJSON = nil
	if m.closed || m.suspended {
		return
	}
	if version != m.stateVersion || err != nil {
		m.triggerSync()
		return
	}
	m.expireRoutesAtLocked(time.Now().Add(30 * time.Second))
	m.expireRoutesAtLocked(m.resolvedUntil)
	m.expireRoutesAtLocked(m.discSnap.ValidUntil)
}
