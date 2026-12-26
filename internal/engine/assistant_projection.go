package engine

import (
	"maps"
	"slices"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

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
		ServiceRegistered:       m.serviceRegistered && !m.suspended && m.inboundReadyLocked(),
		LeaseActive:             m.leaseHeldOnHub,
		DirectEndpoints:         append([]string(nil), m.directEndpoints...),
		LANDevices:              lanPeersToDevices(snap.ByNetwork[peerdisc.LANNetworkID], selfNodeID, selfLegacyID),
		Error:                   firstNonEmpty(m.lastErr, m.inboundError),
	}
	if !m.controllerOnly && m.servingHost && !m.suspended && m.inboundReadyLocked() {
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
	discByHost := map[[2]string]peerdisc.DiscoveredPeer{}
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
				discByHost[[2]string{ep.NetworkID, ep.Host}] = dp
			}
		}
	}

	peers := m.mergedPeersLocked()
	seenOut := map[string]bool{}
	if len(peers) > 0 {
		out.Peers = make([]localapi.AssistantPeer, 0, len(peers))
		for _, p := range bridge.SplitPeerPaths(peers) {
			nid := p.NodeID.Hex()
			localNetwork := ""
			if len(p.NetworkIDs) == 1 {
				localNetwork = p.NetworkIDs[0]
			}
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
					if dp, ok := discByHost[[2]string{localNetwork, ip}]; ok {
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
			key := localNetwork + "|" + peerCacheKey(p)
			if key != "" && seenOut[key] {
				continue
			}
			if key != "" {
				seenOut[key] = true
			}
			out.Peers = append(out.Peers, localapi.AssistantPeer{
				Verified: matchedDP != nil && slices.ContainsFunc(matchedDP.Endpoints, func(ep peerdisc.DiscoveredEndpoint) bool {
					return ep.NetworkID == localNetwork && ep.Channel == peerdisc.ChannelBridge && ep.Verified
				}),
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
				Verified:    p.Verified,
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
	if cur.Verified != cand.Verified {
		if cand.Verified {
			cp := *cand
			return &cp
		}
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
