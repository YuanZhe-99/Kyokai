package engine

import (
	"net"
	"slices"
	"strings"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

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
