package engine

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// peerDiscInput captures the current Channel 1 bridge snapshot for peerdisc.Engine.
func (m *assistantManager) peerDiscInput() peerdisc.Input {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.peerDiscInputLocked()
}

func (m *assistantManager) peerDiscInputLocked() peerdisc.Input {
	if m.closed || m.suspended || !m.useAppAssistant || !m.connected || m.hubStatus == nil {
		return peerdisc.Input{DisableBridge: true, PassiveOnly: m.closed || m.suspended}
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
	m.expireResolvedLocked()
	if !m.discSnapBuilt || !m.discSnap.ValidUntil.IsZero() && !time.Now().Before(m.discSnap.ValidUntil) {
		m.discSnap = m.disc.BuildSnapshot(m.peerDiscInputLocked())
		m.discSnapBuilt = true
	}
	return m.discSnap
}

// expireResolvedLocked also protects callers that read raw peers without a discovery snapshot.
func (m *assistantManager) expireResolvedLocked() {
	if !m.resolvedUntil.IsZero() && !time.Now().Before(m.resolvedUntil) {
		clear(m.resolvedPeers)
		m.resolvedUntil = time.Time{}
		m.discSnapBuilt = false
		m.lastSyncJSON = nil
	}
}

// mergedPeersLocked combines watch peers with any on-demand resolved peers (caller holds m.mu).
func (m *assistantManager) mergedPeersLocked() []bridge.PeerRecord {
	m.expireResolvedLocked()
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
		key := cand.NetworkKind + "|" + cand.NetworkID + "|" + cand.PublicNetID + "|" + cand.NodeID + "|" + cand.LegacyID + "|" + strconv.FormatBool(cand.Verified)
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
		if c := strings.Compare(a.NetworkID, b.NetworkID); c != 0 {
			return c
		}
		if c := strings.Compare(a.PublicNetID, b.PublicNetID); c != 0 {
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
	addEP := func(ep peerdisc.DiscoveredEndpoint, kind, addr string, rtt int, socks bool) {
		if addr == "" {
			return
		}
		key := kind + "|" + ep.NetworkID + "|" + ep.PublicNetID + "|" + strconv.FormatBool(ep.Verified)
		entry, ok := byKind[key]
		if !ok {
			entry = &assistantPeerSync{
				NetworkID: ep.NetworkID, PublicNetID: ep.PublicNetID, Direct: ep.Direct, Verified: ep.Verified,
				NodeID:      nid,
				LegacyID:    dp.LegacyID,
				DisplayName: bestPeerDisplayName(dp),
				NetworkKind: kind,
				RTTMS:       rtt,
				ViaSOCKS5:   socks,
			}
			byKind[key] = entry
			order = append(order, key)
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
				addEP(ep, "lan", net.JoinHostPort(ep.Host, portStr), ep.RTTMs, false)
			}
		case peerdisc.ChannelBridge:
			kind := strings.ToLower(strings.TrimSpace(ep.NetworkKind))
			if kind == "" && ep.NetworkID != "" {
				kind = kindsByNet[ep.NetworkID]
			}
			if ep.Host != "" {
				addEP(ep, kind, net.JoinHostPort(ep.Host, portStr), ep.RTTMs, viaSOCKS5 || networkUsesScopedProxy(hubSt, ep.NetworkID))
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
			socks = viaSOCKS5 || networkUsesScopedProxy(hubSt, ep.NetworkID)
		}
		key := kind + "|" + ep.NetworkID + "|" + ep.PublicNetID + "|" + strconv.FormatBool(ep.Verified)
		entry, ok := byKind[key]
		if !ok {
			entry = &assistantPeerSync{
				NetworkID: ep.NetworkID, PublicNetID: ep.PublicNetID, Direct: ep.Channel == peerdisc.ChannelLAN, Verified: ep.Verified,
				NodeID:      nodeIDHex,
				LegacyID:    firstNonEmpty(ep.Meta["kyokai_legacy_id"], ep.Meta["legacy_id"]),
				DisplayName: firstNonEmpty(ep.DisplayName, ep.Meta["name"]),
				NetworkKind: kind,
				RTTMS:       ep.RTTMs,
				ViaSOCKS5:   socks,
			}
			byKind[key] = entry
			order = append(order, key)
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
	for _, p := range bridge.SplitPeerPaths(peers) {
		nid := p.NodeID.Hex()
		if nid != "" && nid == selfNodeID {
			continue
		}
		legacy, hasKyokai, port := inspectKyokaiPeer(p)
		if !hasKyokai {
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
		var local, public string
		if len(p.NetworkIDs) == 1 {
			local = p.NetworkIDs[0]
		}
		if len(p.PublicNetIDs) == 1 {
			public = p.PublicNetIDs[0]
		}
		if public == "" && hubSt != nil && local != "" {
			for _, n := range hubSt.Networks {
				if n.ID == local {
					public = n.PublicNetID
					break
				}
			}
		}
		out = append(out, assistantPeerSync{
			NetworkID: local, PublicNetID: public,
			NodeID:      nid,
			LegacyID:    legacy,
			DisplayName: p.DisplayName,
			Endpoints:   eps,
			NetworkKind: kind,
			RTTMS:       p.RTTMs,
			ViaSOCKS5:   viaSOCKS5 || networkUsesScopedProxy(hubSt, local),
		})
	}
	return out
}
