package engine

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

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
	m.cancelDeadlinesLocked()
	m.stateVersion++
	syncCancel := m.syncCancel
	m.syncCancel = nil
	sessDrop := m.sessionLeaseDrop
	m.sessionLeaseDrop = nil
	unattDrop := m.unattendedDrop
	m.unattendedDrop = nil
	proxies := m.proxies
	m.proxies = nil
	m.syncedProxies = nil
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
		m.lanMu.Lock()
		_ = m.disc.Close()
		m.lanMu.Unlock()
	}
	for _, proxy := range proxies {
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
	m.stateVersion++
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
		m.arb.Reset()
		m.loopbackTCPPort = 0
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
			m.mgr.SetEnabled(false)
		} else {
			m.mgr.SetEnabled(true)
			waitCtx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
			_, _ = m.mgr.EnsureAwake(waitCtx)
			cancel()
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
	m.stateVersion++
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
	m.stateVersion++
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
	m.lanRetry.reset()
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
	// A disabled wildcard listener says nothing about loopback or overlay listeners.
	withdraw := byAddressOn && port == 0 && !m.controllerOnly
	portChanged := (port > 0 || withdraw) && m.hostPort != port
	if withdraw && m.inboundReadyLocked() {
		m.inboundProtocols = []string{}
		portChanged = true
	}
	byAddrChanged := !m.controllerOnly && m.byAddressOn != byAddressOn
	if !portChanged && !byAddrChanged {
		m.mu.Unlock()
		return
	}
	m.loopbackTCPPort = 0
	if port > 0 || withdraw {
		m.hostPort = port
		if port > 0 && m.coreGeneration == 0 && !m.inboundReadyLocked() {
			m.inboundProtocols = nil
		}
	}
	if !m.controllerOnly {
		m.byAddressOn = byAddressOn
	}
	m.stateVersion++
	m.directEndpoints = nil
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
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
	if m.servingHost != servingHost {
		m.loopbackTCPPort = 0
	}
	m.servingHost = servingHost
	m.hasControllerSessions = hasControllerSessions
	m.unattendedHost = unattendedHost
	if changed {
		m.stateVersion++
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
		m.triggerSync()
	}
}

// NotifyProfilesChanged triggers immediate duplicate-network re-arbitration
// after Kyokai's EasyTier profiles are created, edited, joined, or removed.
func (m *assistantManager) NotifyProfilesChanged() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stateVersion++
	m.mu.Unlock()
	m.triggerSync()
}

// NotifyDirectEndpointsChanged invalidates cached direct endpoint detection
// and schedules an immediate refresh and assistant.sync push to kyokai-core.
func (m *assistantManager) NotifyDirectEndpointsChanged() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stateVersion++
	m.lastDirectAt = time.Time{}
	m.lastSyncJSON = nil
	m.mu.Unlock()
	m.triggerSync()
}
