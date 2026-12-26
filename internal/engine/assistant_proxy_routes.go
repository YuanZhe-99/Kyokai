package engine

import (
	"context"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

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
	blocked := m.closed || m.suspended || !m.useAppAssistant || !m.connected || m.hubStatus == nil
	var networkID string
	if !blocked {
		peers := m.mergedPeersLocked()
		var err error
		networkID, err = bridge.ProxyScope(*m.hubStatus, "", addr, peers)
		blocked = err != nil
		if networkID == "" && !blocked {
			networkID = probeNetworkID(addr, peers)
		}
		viaSOCKS5 = viaSOCKS5 || networkUsesScopedProxy(m.hubStatus, networkID)
	}
	if viaSOCKS5 && !blocked {
		key, ok := proxyKeyForNetwork(m.hubStatus, networkID)
		p := m.proxies[key]
		blocked = !ok || p == nil || m.syncedProxies[networkID] != p.Addr()
	}
	m.mu.Unlock()
	if blocked {
		return peerdisc.ProbedIdentity{}, bridge.ErrUnavailable
	}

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
		"network_id": networkID,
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

// assistantProxyKey retires an entry when its network or forwarding contract changes.
type assistantProxyKey struct {
	id, kind, public string
	scoped           bool
}

// networkUsesScopedProxy includes networks served by userspace on a routed host.
func networkUsesScopedProxy(st *bridge.Status, id string) bool {
	return st != nil && slices.ContainsFunc(st.Networks, func(n bridge.NetworkStatus) bool { return n.Connected && n.ScopedSOCKS5 && (id == "" || n.ID == id) })
}

// proxyKeyForNetwork permits legacy userspace forwarding only for a sole active network.
func proxyKeyForNetwork(st *bridge.Status, id string) (assistantProxyKey, bool) {
	if st == nil || id == "" || strings.TrimSpace(id) != id {
		return assistantProxyKey{}, false
	}
	var match bridge.NetworkStatus
	active := 0
	for _, n := range st.Networks {
		if !n.Connected {
			continue
		}
		active++
		if n.ID == id {
			if match.Connected {
				return assistantProxyKey{}, false
			}
			match = n
		}
	}
	if !match.Connected {
		return assistantProxyKey{}, false
	}
	scope, err := bridge.ProxyScope(*st, id, "", nil)
	if err != nil {
		return assistantProxyKey{}, false
	}
	key := assistantProxyKey{id, match.Kind, match.PublicNetID, scope != ""}
	if key.scoped {
		return key, scope == id && match.ScopedSOCKS5
	}
	return key, dataplaneNeedsSOCKS5(st) && active == 1 && !match.CapabilitiesKnown && !slices.Contains(st.Capabilities, bridge.CapabilityScopedSOCKS5)
}

// probeNetworkID resolves an address-only discovery callback only with unambiguous path evidence.
func probeNetworkID(addr string, peers []bridge.PeerRecord) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return ""
	}
	var id string
	for _, p := range bridge.SplitPeerPaths(peers) {
		if !slices.Contains(p.IPv4s, host) && !slices.Contains(p.IPv6s, host) && !strings.EqualFold(p.ScopedDomain, host) {
			continue
		}
		if len(p.NetworkIDs) != 1 || p.NetworkIDs[0] == "" || id != "" && id != p.NetworkIDs[0] {
			return ""
		}
		id = p.NetworkIDs[0]
	}
	return id
}

// proxyAllowedLocked rechecks the binding after I/O and before every bridge upgrade.
func (m *assistantManager) proxyAllowedLocked(key assistantProxyKey) bool {
	current, ok := proxyKeyForNetwork(m.hubStatus, key.id)
	return ok && current == key && !m.closed && !m.suspended && m.useAppAssistant && m.connected
}

// syncLoopbackProxies maintains one TCP and UDP adapter per eligible local network.
func (m *assistantManager) syncLoopbackProxies() {
	m.proxyMu.Lock()
	defer m.proxyMu.Unlock()
	m.mu.Lock()
	wanted := make(map[assistantProxyKey]bool)
	if !m.closed && !m.suspended && m.useAppAssistant && m.connected && m.hubStatus != nil {
		for _, n := range m.hubStatus.Networks {
			if key, ok := proxyKeyForNetwork(m.hubStatus, n.ID); ok {
				wanted[key] = true
			}
		}
	}
	if m.proxies == nil {
		m.proxies = make(map[assistantProxyKey]*assistantProxy)
	}
	var stale []*assistantProxy
	for key, p := range m.proxies {
		if wanted[key] {
			delete(wanted, key)
			continue
		}
		delete(m.proxies, key)
		delete(m.syncedProxies, key.id)
		m.lastSyncJSON = nil
		stale = append(stale, p)
	}
	parent := m.parentCtx
	if parent == nil {
		parent = context.Background()
	}
	m.mu.Unlock()
	// Keep retired ports reserved until every replacement has its own address.
	for key := range wanted {
		open := func(ctx context.Context) (net.Conn, error) {
			m.mu.Lock()
			allowed := m.proxyAllowedLocked(key)
			m.mu.Unlock()
			if !allowed {
				return nil, bridge.ErrUnavailable
			}
			if key.scoped {
				return m.client.OpenSOCKS5ForNetwork(ctx, key.id)
			}
			return m.client.OpenSOCKS5(ctx)
		}
		p, err := startAssistantProxy(parent, open)
		if err != nil {
			continue
		}
		m.mu.Lock()
		keep := m.proxyAllowedLocked(key)
		if keep {
			m.proxies[key] = p
		}
		m.mu.Unlock()
		if !keep {
			_ = p.Close()
		}
	}
	for _, p := range stale {
		_ = p.Close()
	}
}
