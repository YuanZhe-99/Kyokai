package engine

import (
	"slices"
	"strings"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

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
			Verified:    slices.ContainsFunc(p.Endpoints, func(ep peerdisc.DiscoveredEndpoint) bool { return ep.NetworkID == netInfo.ID && ep.Verified }),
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
