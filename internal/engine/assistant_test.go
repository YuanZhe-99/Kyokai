package engine

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Helper/localipc"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/netkey"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// fakeBridgeHandler backs a real bridge.Server over an ephemeral AF_UNIX socket for tests.
type fakeBridgeHandler struct {
	mu           sync.Mutex
	status       bridge.Status
	peers        []bridge.PeerRecord
	registered   []bridge.ServiceRegistration
	unregistered int
	leases       []bridge.LeaseRequest
	released     int
	watchers     []chan bridge.WatchEvent
}

func (f *fakeBridgeHandler) Status(_ context.Context, _ bridge.Caller) (bridge.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, nil
}

func (f *fakeBridgeHandler) Peers(_ context.Context, _ bridge.Caller) ([]bridge.PeerRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bridge.PeerRecord(nil), f.peers...), nil
}

func (f *fakeBridgeHandler) Resolve(_ context.Context, _ bridge.Caller, q bridge.ResolveQuery) ([]bridge.PeerRecord, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []bridge.PeerRecord
	for _, p := range f.peers {
		if !q.NodeID.IsZero() && p.NodeID == q.NodeID {
			out = append(out, p)
			continue
		}
		if q.MetaKey != "" {
			for _, s := range p.Services {
				if s.Meta != nil && s.Meta[q.MetaKey] == q.MetaValue {
					out = append(out, p)
					break
				}
			}
		}
	}
	return out, nil
}

func (f *fakeBridgeHandler) Watch(ctx context.Context, _ bridge.Caller, emit func(bridge.WatchEvent) error) error {
	ch := make(chan bridge.WatchEvent, 8)
	f.mu.Lock()
	st := f.status
	peers := append([]bridge.PeerRecord(nil), f.peers...)
	f.watchers = append(f.watchers, ch)
	f.mu.Unlock()
	if err := emit(bridge.WatchEvent{Kind: "snapshot", Status: &st, Peers: peers}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev := <-ch:
			if err := emit(ev); err != nil {
				return err
			}
		}
	}
}

func (f *fakeBridgeHandler) RegisterService(_ context.Context, _ bridge.Caller, _ string, reg bridge.ServiceRegistration) error {
	f.mu.Lock()
	f.registered = append(f.registered, reg)
	f.mu.Unlock()
	return nil
}

func (f *fakeBridgeHandler) UnregisterService(_ context.Context, _ bridge.Caller, _ string, _ bridge.ServiceRegistration) error {
	f.mu.Lock()
	f.unregistered++
	f.mu.Unlock()
	return nil
}

func (f *fakeBridgeHandler) AcquireLease(_ context.Context, _ bridge.Caller, _ string, req bridge.LeaseRequest) error {
	f.mu.Lock()
	f.leases = append(f.leases, req)
	f.mu.Unlock()
	return nil
}

func (f *fakeBridgeHandler) ReleaseLease(_ context.Context, _ bridge.Caller, _ string, _ string) error {
	f.mu.Lock()
	f.released++
	f.mu.Unlock()
	return nil
}

func (f *fakeBridgeHandler) HandleSOCKS5(_ context.Context, _ bridge.Caller, _ net.Conn) error {
	return &bridge.APIError{Code: bridge.CodeUnsupported, Message: "not used"}
}

func (f *fakeBridgeHandler) HandleListenAccept(_ context.Context, _ bridge.Caller, _ string, _ bridge.ListenRequest, _ net.Conn) error {
	return &bridge.APIError{Code: bridge.CodeUnsupported, Message: "not used"}
}

func (f *fakeBridgeHandler) HandleForward(_ context.Context, _ bridge.Caller, _ bridge.ForwardHeader, _ net.Conn) error {
	return &bridge.APIError{Code: bridge.CodeUnsupported, Message: "not used"}
}

func (f *fakeBridgeHandler) OnDisconnect(_ string) {}

// startFakeBridge runs a real mygo-netbridge/v1 server on a short-path AF_UNIX socket.
func startFakeBridge(t *testing.T, h bridge.Handler) (*bridge.Client, func()) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kybr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "b.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := bridge.NewServer(h, localipc.Permissions{
		OwnerUID: uint32(os.Getuid()),
		OwnerSID: localapi.CurrentSID(),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	stop := func() {
		cancel()
		_ = ln.Close()
		<-done
	}
	t.Cleanup(stop)
	return bridge.NewSocketClient(sock), stop
}

// waitUntil polls cond until true or timeout expires.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal(msg)
}

// TestAssistantDefaultsAndPersistence verifies Desktop vs Android defaults and
// atomic assistant.json persistence.
func TestAssistantDefaultsAndPersistence(t *testing.T) {
	deskDir := t.TempDir()
	desk := newAssistantManager(assistantConfig{StateDir: deskDir, ControllerOnly: false})
	use, keep := desk.Settings()
	if !use || !keep {
		t.Fatalf("desktop defaults = (%v, %v), want (true, true)", use, keep)
	}

	andDir := t.TempDir()
	and := newAssistantManager(assistantConfig{StateDir: andDir, ControllerOnly: true})
	use, keep = and.Settings()
	if !use || keep {
		t.Fatalf("android defaults = (%v, %v), want (true, false)", use, keep)
	}

	off := false
	if _, err := desk.Configure(localapi.AssistantSettings{
		UseAppAssistant:         &off,
		KeepLegacyHostBroadcast: &off,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded := newAssistantManager(assistantConfig{StateDir: deskDir, ControllerOnly: false})
	use, keep = reloaded.Settings()
	if use || keep {
		t.Fatalf("reloaded desktop settings = (%v, %v), want (false, false)", use, keep)
	}

	// Protected mode must refuse RequestNetworkAssistant.
	h := &handler{assistant: desk}
	h.protected.Store(true)
	if resp := h.Handle(context.Background(), localapi.Request{
		Type:      localapi.RequestNetworkAssistant,
		Assistant: &localapi.AssistantSettings{UseAppAssistant: &off},
	}); resp.OK {
		t.Fatal("RequestNetworkAssistant succeeded in protected mode")
	}
}

// TestAssistantFullLifecycle exercises bridge watch, service registration, wake
// lease, arbitration with PublicNetID, peer resolution (NodeID + legacy meta +
// standalone "Kyokai-<9d>"), Fake-IP filtering, and disconnect debounce.
func TestAssistantFullLifecycle(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")
	peerID, _ := nodeid.Parse("e4a91c087b3d2f10")
	sharedPubID := netkey.EasyTierKey("office-mesh", "super-secret-passphrase").PublicID()

	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:      bridge.Protocol,
			NodeID:        selfID,
			HelperEnabled: true,
			NetworkMode:   "fusion",
			Dataplane:     bridge.DataplaneTUN,
			DNSAddr:       "127.0.0.153:53",
			CallerRouted:  true,
			Networks: []bridge.NetworkStatus{
				{
					ID:          "hub-et-1",
					Kind:        "easytier",
					Name:        "office-mesh",
					PublicNetID: sharedPubID,
					Connected:   true,
					SelfIPv4:    "10.126.126.10",
				},
				{
					ID:          "hub-ts-1",
					Kind:        "tailscale",
					Name:        "my-tailnet",
					PublicNetID: netkey.TailscaleKey("my-tailnet").PublicID(),
					Connected:   true,
					SelfIPv4:    "100.64.0.10",
				},
			},
		},
		peers: []bridge.PeerRecord{
			{
				NodeID:       peerID,
				DisplayName:  "Workstation",
				IPv4s:        []string{"10.126.126.20", "198.18.0.99", "100.100.100.2"},
				ScopedDomain: "workstation.office.mygo.internal",
				NetworkIDs:   []string{"hub-et-1"},
				RTTMs:        14,
				Services: []bridge.ServiceRegistration{{
					AppID:   "com.yuanzhe.kyokai",
					Service: "kyokai",
					Port:    47310,
					Protos:  []string{"tcp", "udp"},
					Meta:    map[string]string{"legacy_id": "482916735"},
				}},
			},
			{
				DisplayName: "Kyokai-987654321",
				IPv4s:       []string{"10.126.126.21"},
				NetworkIDs:  []string{"hub-et-1"},
				RTTMs:       25,
			},
		},
	}

	client, stopHub := startFakeBridge(t, fb)

	var coreMu sync.Mutex
	var lastSync assistantSyncPayload
	var syncCount int
	var lastRoutes []assistantPeerSync

	callCore := func(method string, params, out any) error {
		switch method {
		case "network.profiles":
			nets := localapi.NetworkProfiles{
				Profiles: []localapi.NetworkProfile{{
					ID:          "prof-1",
					Name:        "office-mesh",
					Joined:      true,
					PublicNetID: sharedPubID,
				}},
			}
			b, _ := json.Marshal(nets)
			return json.Unmarshal(b, out)
		case "assistant.sync":
			b, _ := json.Marshal(params)
			var p assistantSyncPayload
			_ = json.Unmarshal(b, &p)
			coreMu.Lock()
			lastSync = p
			syncCount++
			coreMu.Unlock()
			return nil
		case "assistant.routes":
			b, _ := json.Marshal(params)
			var r struct {
				Peers []assistantPeerSync `json:"peers"`
			}
			_ = json.Unmarshal(b, &r)
			coreMu.Lock()
			lastRoutes = r.Peers
			coreMu.Unlock()
			return nil
		}
		return nil
	}

	nowMu := sync.Mutex{}
	now := time.Unix(1000, 0)
	mgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: false,
		NodeID:         selfID.Hex(),
		LegacyID:       "123456789",
		Client:         client,
		CallCore:       callCore,
		ArbitratorOpts: arbitrator.Options{
			Debounce: 3 * time.Second,
			Now: func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			},
		},
	})
	mgr.SetRuntimeState(true, true, false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// Wait for hub connection, service registration, wake lease, and initial sync.
	waitUntil(t, 3*time.Second, func() bool {
		st := mgr.Snapshot()
		return st.Connected && st.ServiceRegistered && st.LeaseActive
	}, "assistant did not register service and lease")

	// Verify ServiceRegistration metadata contains legacy_id and kyokai_legacy_id.
	fb.mu.Lock()
	if len(fb.registered) == 0 || fb.registered[0].Port != 47310 || fb.registered[0].Meta["legacy_id"] != "123456789" {
		t.Fatalf("unexpected service registration: %+v", fb.registered)
	}
	if len(fb.leases) == 0 || fb.leases[0].Reason != "active-controller-session" {
		t.Fatalf("unexpected wake lease: %+v", fb.leases)
	}
	fb.mu.Unlock()

	// With KeepLegacyHostBroadcast=true on Desktop, profile is NOT paused, LegacyBroadcastActive=true.
	waitUntil(t, 2*time.Second, func() bool {
		coreMu.Lock()
		defer coreMu.Unlock()
		return syncCount > 0 && lastSync.Connected && lastSync.InboundOverlay
	}, "assistant.sync did not arrive")

	coreMu.Lock()
	if !lastSync.InboundLoopback {
		t.Fatalf("expected InboundLoopback=true on connected Desktop TUN/Fusion hub: %+v", lastSync)
	}
	if len(lastSync.PausedProfiles) != 0 {
		t.Fatalf("desktop legacy broadcast should not pause profile, got paused=%v", lastSync.PausedProfiles)
	}
	if !slices.Equal(lastSync.OverlayLocalIPs, []string{"10.126.126.10", "100.64.0.10"}) {
		t.Fatalf("unexpected overlay_local_ips: %v", lastSync.OverlayLocalIPs)
	}
	if len(lastSync.Peers) != 2 {
		t.Fatalf("expected 2 kyokai peers (registered + standalone Kyokai-987654321), got %+v", lastSync.Peers)
	}
	// Verify Fake-IP 198.18.0.99 and sentinel 100.100.100.2 were filtered out!
	for _, p := range lastSync.Peers {
		for _, ep := range p.Endpoints {
			if ep == "198.18.0.99:47310" || ep == "100.100.100.2:47310" {
				t.Fatalf("blocked IP leaked into peer endpoints: %s", ep)
			}
		}
	}
	coreMu.Unlock()

	// Verify Status annotation shows LegacyBroadcastActive and merges Assistant peers.
	st := &localapi.Status{
		DeviceID: selfID.Hex(),
		Network: localapi.NetworkStatus{
			Networks: []localapi.NetworkState{{ID: "prof-1", Joined: true}},
		},
	}
	mgr.AnnotateStatus(st)
	if !st.Network.Networks[0].LegacyBroadcastActive || st.Network.Networks[0].DelegatedToAssistant {
		t.Fatalf("unexpected desktop legacy arbitration flags: %+v", st.Network.Networks[0])
	}
	if len(st.Network.Devices) != 2 {
		t.Fatalf("expected 2 merged assistant devices, got %+v", st.Network.Devices)
	}

	// Turn off KeepLegacyHostBroadcast -> profile becomes DelegatedToAssistant and paused in core!
	off := false
	if _, err := mgr.Configure(localapi.AssistantSettings{KeepLegacyHostBroadcast: &off}); err != nil {
		t.Fatal(err)
	}
	coreMu.Lock()
	pausedNow := append([]string(nil), lastSync.PausedProfiles...)
	coreMu.Unlock()
	if !slices.Equal(pausedNow, []string{"prof-1"}) {
		t.Fatalf("expected prof-1 paused after disabling legacy broadcast, got %v", pausedNow)
	}

	// On-demand ResolveAndSync resolves both 4x4 NodeID and standalone "Kyokai-987654321".
	mgr.ResolveAndSync(ctx, "987 654 321")
	coreMu.Lock()
	if len(lastRoutes) != 1 || lastRoutes[0].LegacyID != "987654321" {
		t.Fatalf("expected standalone legacy peer route, got %+v", lastRoutes)
	}
	coreMu.Unlock()

	// Release controller sessions -> lease closes cleanly.
	mgr.SetRuntimeState(true, false, false)
	waitUntil(t, 2*time.Second, func() bool {
		return !mgr.Snapshot().LeaseActive
	}, "wake lease did not release when controller sessions closed")

	// Stop the hub -> arbitrator keeps prof-1 paused during 3s debounce, then resumes!
	stopHub()
	waitUntil(t, 2*time.Second, func() bool {
		coreMu.Lock()
		defer coreMu.Unlock()
		return !mgr.Snapshot().Connected && !lastSync.Connected
	}, "assistant did not detect and sync hub disconnect")

	// Immediately after disconnect (within 3s debounce), prof-1 remains paused.
	coreMu.Lock()
	pausedDuringDebounce := append([]string(nil), lastSync.PausedProfiles...)
	coreMu.Unlock()
	if !slices.Equal(pausedDuringDebounce, []string{"prof-1"}) {
		t.Fatalf("expected prof-1 paused during 3s debounce, got %v", pausedDuringDebounce)
	}

	// Advance clock past 3s debounce and reconcile -> prof-1 resumes!
	nowMu.Lock()
	now = now.Add(4 * time.Second)
	nowMu.Unlock()
	mgr.reconcileOnce(ctx)

	coreMu.Lock()
	pausedAfterDebounce := append([]string(nil), lastSync.PausedProfiles...)
	coreMu.Unlock()
	if len(pausedAfterDebounce) != 0 {
		t.Fatalf("expected prof-1 resumed after 3s debounce, got %v", pausedAfterDebounce)
	}
}

// TestAssistantInboundOverlayFailsClosedWhenUnassigned ensures InboundOverlay
// stays false whenever a TUN hub has zero connected networks or only invalid/
// sentinel local IPs, and populates sanitized OverlayLocalIPs once assigned.
func TestAssistantInboundOverlayFailsClosedWhenUnassigned(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")

	// 1. TUN hub connected but 0 connected networks -> InboundOverlay MUST be false.
	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:  bridge.Protocol,
			NodeID:    selfID,
			Dataplane: bridge.DataplaneTUN,
			Networks: []bridge.NetworkStatus{
				{ID: "starting", Kind: "easytier", Name: "office", Connected: false, SelfIPv4: "10.126.126.10"},
				{ID: "sentinel", Kind: "easytier", Name: "bad", Connected: true, SelfIPv4: "100.100.100.2"},
				{ID: "fakeip", Kind: "easytier", Name: "fake", Connected: true, SelfIPv4: "198.18.0.5"},
			},
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	var got assistantSyncPayload
	var synced bool
	mgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: false,
		NodeID:         selfID.Hex(),
		Client:         client,
		CallCore: func(method string, params, out any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				mu.Lock()
				got = assistantSyncPayload{}
				_ = json.Unmarshal(b, &got)
				synced = true
				mu.Unlock()
			}
			return nil
		},
	})
	mgr.SetRuntimeState(true, false, false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return synced && got.Connected
	}, "expected assistant.sync on empty TUN hub")

	mu.Lock()
	if !got.InboundLoopback || got.InboundOverlay || len(got.OverlayLocalIPs) != 0 || len(got.OverlayCIDRs) != 0 {
		t.Fatalf("expected InboundLoopback=true and fail-closed InboundOverlay=false when no valid overlay local IP, got %+v", got)
	}
	mu.Unlock()

	// 2. Verify buildOverlayLocalIPs filters sentinels/Fake-IPs/loopback and keeps clean overlay IPs.
	cleanSt := &bridge.Status{
		Dataplane: bridge.DataplaneTUN,
		Networks: []bridge.NetworkStatus{
			{ID: "et", Kind: "easytier", Connected: true, SelfIPv4: "10.126.126.10", SelfIPv6: "fd4d:7947:6f00::1"},
			{ID: "ts", Kind: "tailscale", Connected: true, SelfIPv4: "100.64.0.10", SelfIPv6: "fd7a:115c:a1e0::10"},
			{ID: "loop", Kind: "easytier", Connected: true, SelfIPv4: "127.0.0.1"},
		},
	}
	wantIPs := []string{"10.126.126.10", "100.64.0.10", "fd7a:115c:a1e0::10"}
	if ips := buildOverlayLocalIPs(cleanSt); !slices.Equal(ips, wantIPs) {
		t.Fatalf("buildOverlayLocalIPs = %v, want %v", ips, wantIPs)
	}
}

// TestAnnotateStatusPreservesBothVirtualChannels verifies that AnnotateStatus
// keeps Network.Devices deduplicated per DeviceID while retaining independent
// KyokaiPath and AssistantPath channel metadata whether Assistant or built-in
// Kyokai Network wins the primary summary.
func TestAnnotateStatusPreservesBothVirtualChannels(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")
	peerA, _ := nodeid.Parse("a1b2c3d4e5f60718")
	peerB, _ := nodeid.Parse("b2c3d4e5f6071829")

	mgr := newAssistantManager(assistantConfig{
		StateDir: t.TempDir(),
		NodeID:   selfID.Hex(),
	})
	mgr.mu.Lock()
	mgr.connected = true
	mgr.hubStatus = &bridge.Status{
		Protocol:  bridge.Protocol,
		NodeID:    selfID,
		Dataplane: bridge.DataplaneTUN,
		Networks: []bridge.NetworkStatus{
			{ID: "ts-1", Kind: "tailscale", Name: "office", Connected: true},
			{ID: "et-1", Kind: "easytier", Name: "lab", Connected: true},
		},
	}
	mgr.hubPeers = []bridge.PeerRecord{
		{
			NodeID:      peerA,
			DisplayName: "Studio Mac",
			NetworkIDs:  []string{"ts-1"},
			RTTMs:       6,
			Services:    []bridge.ServiceRegistration{{AppID: kyokaiAppID, Service: kyokaiServiceName, Port: 47310}},
		},
		{
			NodeID:      peerB,
			DisplayName: "Lab Box",
			NetworkIDs:  []string{"et-1"},
			RTTMs:       24,
			Services:    []bridge.ServiceRegistration{{AppID: kyokaiAppID, Service: kyokaiServiceName, Port: 47310}},
		},
	}
	mgr.mu.Unlock()

	st := &localapi.Status{
		DeviceID: selfID.Hex(),
		Network: localapi.NetworkStatus{
			NetworkNode: localapi.NetworkNode{
				State: "online",
				Devices: []localapi.NetworkDevice{
					// Peer A: slower built-in relay (42ms) vs faster Assistant Tailscale (6ms).
					{DeviceID: peerA.Hex(), Path: "relay", LatencyMS: 42, LAN: true},
					// Peer B: faster built-in direct (3ms) vs slower Assistant EasyTier (24ms).
					{DeviceID: peerB.Hex(), Path: "direct", LatencyMS: 3},
				},
			},
		},
	}
	mgr.AnnotateStatus(st)

	if len(st.Network.Devices) != 2 {
		t.Fatalf("expected 2 deduplicated Network.Devices, got %d: %+v", len(st.Network.Devices), st.Network.Devices)
	}
	devA := st.Network.Devices[0]
	if devA.Source != "assistant" || devA.NetworkKind != "tailscale" || devA.LatencyMS != 6 {
		t.Fatalf("Peer A primary summary should prefer faster Assistant Tailscale: %+v", devA)
	}
	if devA.KyokaiPath == nil || devA.KyokaiPath.Path != "relay" || devA.KyokaiPath.LatencyMS != 42 || !devA.KyokaiPath.LAN {
		t.Fatalf("Peer A lost built-in KyokaiPath: %+v", devA.KyokaiPath)
	}
	if devA.AssistantPath == nil || devA.AssistantPath.Path != "direct" || devA.AssistantPath.LatencyMS != 6 || devA.AssistantPath.NetworkKind != "tailscale" {
		t.Fatalf("Peer A AssistantPath mismatch: %+v", devA.AssistantPath)
	}

	devB := st.Network.Devices[1]
	if devB.Source == "assistant" || devB.Path != "direct" || devB.LatencyMS != 3 {
		t.Fatalf("Peer B primary summary should keep faster built-in direct 3ms: %+v", devB)
	}
	if devB.KyokaiPath == nil || devB.KyokaiPath.Path != "direct" || devB.KyokaiPath.LatencyMS != 3 {
		t.Fatalf("Peer B KyokaiPath mismatch: %+v", devB.KyokaiPath)
	}
	if devB.AssistantPath == nil || devB.AssistantPath.LatencyMS != 24 || devB.AssistantPath.NetworkKind != "easytier" {
		t.Fatalf("Peer B lost AssistantPath when built-in won: %+v", devB.AssistantPath)
	}
}

// TestLiveNodeIDHotReconciliation verifies that connecting to EasyTier MyGo
// (and the post-startup consensus check) re-runs local NodeID resolution, calls
// core RPC "device.set_node_id", hot-updates handler.nodeID and assistantManager,
// filters self out of synced peers, and notifies attached GUIs via poke.
func TestLiveNodeIDHotReconciliation(t *testing.T) {
	initialID, _ := nodeid.Parse("1111222233334444")
	convergedID, _ := nodeid.Parse("e4a91c087b3d2f10")

	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:  bridge.Protocol,
			NodeID:    convergedID,
			Dataplane: bridge.DataplaneAndroidUserspace,
			Networks: []bridge.NetworkStatus{
				{ID: "hub-et", Kind: "easytier", Name: "home", Connected: true},
			},
		},
		peers: []bridge.PeerRecord{
			{
				// Peer carrying the converged self NodeID should be filtered out once hot-synced.
				NodeID:      convergedID,
				DisplayName: "This Phone",
				IPv4s:       []string{"10.126.126.9"},
				NetworkIDs:  []string{"hub-et"},
				Services:    []bridge.ServiceRegistration{{AppID: kyokaiAppID, Service: kyokaiServiceName, Port: 47310}},
			},
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	resolvedHex := convergedID.Hex()
	var setNodeIDCalls []string
	var lastSync assistantSyncPayload
	var syncCount int

	h := &handler{
		nodeID: initialID.Hex(),
		poke:   make(chan struct{}, 1),
		resolveNodeID: func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			return resolvedHex, nil
		},
		setCoreNodeID: func(nodeID string) error {
			mu.Lock()
			setNodeIDCalls = append(setNodeIDCalls, nodeID)
			mu.Unlock()
			return nil
		},
	}
	h.assistant = newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: true,
		NodeID:         initialID.Hex(),
		Client:         client,
		OnConnect:      h.reconcileNodeID,
		OnChange:       h.changed,
		CallCore: func(method string, params, out any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				syncCount++
				mu.Unlock()
			}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.assistant.Start(ctx)
	defer h.assistant.Close()

	// WatchEvent connect should immediately trigger reconcileNodeID -> device.set_node_id.
	waitUntil(t, 3*time.Second, func() bool {
		h.mu.Lock()
		cur := h.nodeID
		h.mu.Unlock()
		return cur == convergedID.Hex()
	}, "handler.nodeID did not hot-update after EasyTier MyGo connected")

	mu.Lock()
	if !slices.Equal(setNodeIDCalls, []string{convergedID.Hex()}) {
		t.Fatalf("device.set_node_id calls = %v, want [%s]", setNodeIDCalls, convergedID.Hex())
	}
	mu.Unlock()

	// Once assistantManager has the new self NodeID, self peer is excluded from assistant.sync.
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return syncCount > 0 && lastSync.Connected && len(lastSync.Peers) == 0
	}, "assistant.sync did not refresh self-filtering after SetNodeID")

	// Verify h.changed() signaled poke.
	select {
	case <-h.poke:
	default:
		// Re-run a second change via scheduleNodeIDReconcile to verify timer path and poke.
	}
	nextID, _ := nodeid.Parse("0011223344556677")
	mu.Lock()
	resolvedHex = nextID.Hex()
	mu.Unlock()
	h.scheduleNodeIDReconcile(ctx, 20*time.Millisecond)
	waitUntil(t, 2*time.Second, func() bool {
		h.mu.Lock()
		cur := h.nodeID
		h.mu.Unlock()
		return cur == nextID.Hex()
	}, "scheduleNodeIDReconcile did not hot-update NodeID")
	select {
	case <-h.poke:
	default:
		t.Fatal("expected h.changed() poke after live NodeID update")
	}

	// Verify push convergence (MyGoIdentityConsensus.onConverged -> applyConvergedNodeID)
	// also hot-updates core RPC, handler.nodeID, assistantManager, and signals poke
	// even without EasyTier MyGo watch events.
	pushedID := "aabbccddeeff0011"
	h.applyConvergedNodeID(pushedID)
	h.mu.Lock()
	curAfterPush := h.nodeID
	h.mu.Unlock()
	if curAfterPush != pushedID {
		t.Fatalf("handler.nodeID after push = %q, want %q", curAfterPush, pushedID)
	}
	mu.Lock()
	lastCall := setNodeIDCalls[len(setNodeIDCalls)-1]
	mu.Unlock()
	if lastCall != pushedID {
		t.Fatalf("last device.set_node_id call after push = %q, want %q", lastCall, pushedID)
	}
	select {
	case <-h.poke:
	default:
		t.Fatal("expected h.changed() poke after pushed NodeID update")
	}
}

// TestAssistantSyncPushesDirectEndpoints verifies that assistantManager pushes
// proxy-clean local direct endpoints (including Tailscale & EasyTier IPs and
// *.ts.net / *.et.net domains even while Assistant is connected) into
// kyokai-core via assistant.sync and refreshes immediately on
// NotifyDirectEndpointsChanged.
func TestAssistantSyncPushesDirectEndpoints(t *testing.T) {
	origDetect := detectLocalEndpoints
	t.Cleanup(func() { detectLocalEndpoints = origDetect })

	var detectMu sync.Mutex
	detected := []netaddr.AdvertisedEndpoint{
		{Addr: "192.168.1.20:47310", Kind: "lan"},
		{Addr: "workstation.local:47310", Kind: "mdns"},
		{Addr: "100.64.0.10:47310", Kind: "tailscale"},
		{Addr: "workstation.tail12345.ts.net:47310", Kind: "tailscale"},
		{Addr: "10.126.126.10:47310", Kind: "easytier"},
		{Addr: "workstation.et.net:47310", Kind: "easytier"},
	}
	detectLocalEndpoints = func(_ context.Context, _ string, _ *bridge.Status) ([]netaddr.AdvertisedEndpoint, error) {
		detectMu.Lock()
		defer detectMu.Unlock()
		return append([]netaddr.AdvertisedEndpoint(nil), detected...), nil
	}

	selfID, _ := nodeid.Parse("1111222233334444")
	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:      bridge.Protocol,
			NodeID:        selfID,
			HelperEnabled: true,
			Dataplane:     bridge.DataplaneTUN,
			CallerRouted:  true,
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	var lastSync assistantSyncPayload
	mgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: false,
		NodeID:         selfID.Hex(),
		LegacyID:       "123456789",
		Client:         client,
		CallCore: func(method string, params, _ any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				mu.Unlock()
			}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	wantInitial := []string{
		"192.168.1.20",
		"workstation.local",
		"100.64.0.10",
		"workstation.tail12345.ts.net",
		"10.126.126.10",
		"workstation.et.net",
	}
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastSync.Connected && slices.Equal(lastSync.DirectEndpoints, wantInitial)
	}, "assistant.sync did not push initial clean direct endpoints")

	// Simulate LAN IP change + by_address update notification.
	detectMu.Lock()
	detected = []netaddr.AdvertisedEndpoint{
		{Addr: "192.168.2.50:47310", Kind: "lan"},
		{Addr: "workstation.et.net:47310", Kind: "easytier"},
	}
	detectMu.Unlock()
	mgr.NotifyDirectEndpointsChanged()

	wantUpdated := []string{"192.168.2.50", "workstation.et.net"}
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Equal(lastSync.DirectEndpoints, wantUpdated)
	}, "assistant.sync did not push updated direct endpoints after NotifyDirectEndpointsChanged")
}

// TestAssistantSyncIncludesOverlayCIDRsInUserspaceAndControllerOnly verifies
// that userspace_socks5 and Android controller-only sessions still sync
// overlay_cidrs (e.g. non-CGNAT EasyTier 10.126.126.0/24 and Tailscale
// fd7a:115c:a1e0::/48) so kyokai-core routes peer-synced "auto" direct
// endpoints through SOCKS5 while keeping InboundOverlay disabled.
func TestAssistantSyncIncludesOverlayCIDRsInUserspaceAndControllerOnly(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")
	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:      bridge.Protocol,
			NodeID:        selfID,
			HelperEnabled: false,
			Dataplane:     bridge.DataplaneUserspaceSOCKS5,
			CallerRouted:  false,
			Networks: []bridge.NetworkStatus{
				{ID: "et-1", Kind: "easytier", Connected: true, SelfIPv4: "10.126.126.2"},
				{ID: "ts-1", Kind: "tailscale", Connected: true, SelfIPv4: "100.64.22.2"},
			},
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	var lastSync assistantSyncPayload
	mgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: true,
		NodeID:         selfID.Hex(),
		LegacyID:       "123456789",
		Client:         client,
		CallCore: func(method string, params, _ any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				mu.Unlock()
			}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastSync.Connected &&
			!lastSync.InboundOverlay &&
			slices.Contains(lastSync.OverlayCIDRs, "10.126.126.0/24") &&
			slices.Contains(lastSync.OverlayCIDRs, "100.64.0.0/10") &&
			slices.Contains(lastSync.OverlayCIDRs, "fd7a:115c:a1e0::/48")
	}, "assistant.sync did not populate overlay_cidrs in userspace/controller-only mode")
}

// TestAndroidBackgroundSuspendPowerSaving verifies that on Android
// (ControllerOnly=true), bridge.Manager runs with BackgroundSuspend, holds an
// activity lease strictly while controller sessions are active, and after
// IdleGrace in the background with 0 sessions closes OpWatch, suspends peerdisc,
// pushes suspended=true to kyokai-core, and calls CloseBridge (unbindService),
// then resumes cleanly on SetForeground(true).
func TestAndroidBackgroundSuspendPowerSaving(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")
	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:  bridge.Protocol,
			NodeID:    selfID,
			Dataplane: bridge.DataplaneAndroidUserspace,
			Networks: []bridge.NetworkStatus{
				{ID: "et-1", Kind: "easytier", Name: "home", Connected: true, SelfIPv4: "10.126.126.5"},
			},
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	var lastSync assistantSyncPayload
	var closeCalls int
	initFG := true

	mgr := newAssistantManager(assistantConfig{
		StateDir:          t.TempDir(),
		RunMode:           "user",
		ControllerOnly:    true,
		NodeID:            selfID.Hex(),
		Client:            client,
		IdleGrace:         60 * time.Millisecond,
		InitialForeground: &initFG,
		DisableLAN:        true,
		CloseBridge: func() {
			mu.Lock()
			closeCalls++
			mu.Unlock()
		},
		CallCore: func(method string, params, _ any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				mu.Unlock()
			}
			return nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// Connected in foreground with 0 sessions -> NO wake lease held!
	waitUntil(t, 2*time.Second, func() bool {
		return mgr.Snapshot().Connected
	}, "android controller did not connect in foreground")
	if mgr.Snapshot().LeaseActive {
		t.Fatal("android controller held hub wake lease with 0 active sessions")
	}

	// Open an active controller session -> acquires wake lease, backgrounding MUST NOT suspend!
	mgr.SetRuntimeState(false, true, false)
	waitUntil(t, 2*time.Second, func() bool {
		return mgr.Snapshot().LeaseActive
	}, "android controller did not acquire wake lease while session open")
	mgr.SetForeground(false)
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	closedWhileBusy := closeCalls
	mu.Unlock()
	if closedWhileBusy != 0 || !mgr.Snapshot().Connected {
		t.Fatalf("android controller suspended while active session was open (closeCalls=%d, connected=%v)", closedWhileBusy, mgr.Snapshot().Connected)
	}

	// End controller session while backgrounded -> releases lease immediately,
	// enters BackgroundSuspend after IdleGrace, calls CloseBridge(), pushes suspended=true.
	mgr.SetRuntimeState(false, false, false)
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return closeCalls > 0 && lastSync.Suspended && mgr.disc.IsSuspended()
	}, "android controller did not enter BackgroundSuspend after IdleGrace")

	// Return to foreground -> wakes OpWatch, clears suspended=false.
	mgr.SetForeground(true)
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return mgr.Snapshot().Connected && !lastSync.Suspended && !mgr.disc.IsSuspended()
	}, "android controller did not wake cleanly on SetForeground(true)")
}

// TestChannel1SharedNetworkDevicesAndOnDemandProbe verifies that Channel 1
// SharedNetworks[i].Devices exposes verified bridge service peers (with dynamic
// ports), canonical kyokai-<16hex>-<4hexport> hostname peers, and unverified
// standalone Tailscale peers discovered strictly on-demand via RefreshDiscovery,
// and feeds all discovered endpoints into kyokai-core.
func TestChannel1SharedNetworkDevicesAndOnDemandProbe(t *testing.T) {
	selfID, _ := nodeid.Parse("1111222233334444")
	svcPeerID, _ := nodeid.Parse("2222333344445555")
	hostPeerID, _ := nodeid.Parse("3333444455556666")
	probedPeerID, _ := nodeid.Parse("4444555566667777")

	fb := &fakeBridgeHandler{
		status: bridge.Status{
			Protocol:     bridge.Protocol,
			NodeID:       selfID,
			Dataplane:    bridge.DataplaneTUN,
			CallerRouted: true,
			Networks: []bridge.NetworkStatus{
				{ID: "et-1", Kind: "easytier", Name: "Home Mesh", Connected: true, SelfIPv4: "10.126.126.10", PeerCount: 3},
				{ID: "ts-1", Kind: "tailscale", Name: "Office Tailnet", Connected: true, SelfIPv4: "100.64.0.10", PeerCount: 2},
			},
		},
		peers: []bridge.PeerRecord{
			{
				NodeID:      svcPeerID,
				DisplayName: "Studio PC",
				IPv4s:       []string{"10.126.126.20"},
				NetworkIDs:  []string{"et-1"},
				RTTMs:       11,
				Services: []bridge.ServiceRegistration{{
					AppID:   kyokaiAppID,
					Service: kyokaiServiceName,
					Port:    51234,
					Protos:  []string{"tcp", "udp"},
					Meta:    map[string]string{"legacy_id": "111222333"},
				}},
			},
			{
				// Canonical v0.2.0 mesh hostname encoding dynamic port 0xcb49 (52041)
				Hostname:   peerdisc.FormatMeshHostname("kyokai", hostPeerID.Hex(), 52041),
				IPv4s:      []string{"10.126.126.21"},
				NetworkIDs: []string{"et-1"},
				RTTMs:      19,
			},
			{
				// Official standalone Tailscale peer with NO bridge service and NO kyokai hostname!
				DisplayName: "Remote Mac",
				Hostname:    "remote-mac",
				IPv4s:       []string{"100.64.0.42"},
				NetworkIDs:  []string{"ts-1"},
				RTTMs:       8,
			},
		},
	}
	client, _ := startFakeBridge(t, fb)

	var mu sync.Mutex
	var probeAddrs []string
	var lastSync assistantSyncPayload
	mgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: false,
		NodeID:         selfID.Hex(),
		LegacyID:       "123456789",
		Client:         client,
		DisableLAN:     true,
		ProbeEndpoint: func(_ context.Context, _ func(context.Context, string, string) (net.Conn, error), addr string) (peerdisc.ProbedIdentity, error) {
			mu.Lock()
			probeAddrs = append(probeAddrs, addr)
			mu.Unlock()
			if addr == "100.64.0.42:47310" {
				return peerdisc.ProbedIdentity{
					NodeID:      probedPeerID,
					DisplayName: "Remote Mac (Probed)",
					Service:     kyokaiServiceName,
					Port:        47310,
				}, nil
			}
			return peerdisc.ProbedIdentity{}, context.DeadlineExceeded
		},
		CallCore: func(method string, params, out any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				mu.Unlock()
				if out != nil {
					_ = json.Unmarshal([]byte(`{"inbound_port":51999}`), out)
				}
			}
			return nil
		},
	})
	mgr.SetRuntimeState(true, false, false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr.Start(ctx)
	defer mgr.Close()

	// Before RefreshDiscovery: zero probes executed (no background timers!),
	// verified service peer and canonical mesh-hostname peer already appear in et-1.
	waitUntil(t, 3*time.Second, func() bool {
		st := mgr.Snapshot()
		return st.Connected && len(st.SharedNetworks) == 2 && len(st.SharedNetworks[0].Devices) == 2
	}, "SharedNetworks[0].Devices did not populate verified + canonical hostname peers")

	mu.Lock()
	if len(probeAddrs) != 0 {
		t.Fatalf("unexpected background probes before RefreshDiscovery: %v", probeAddrs)
	}
	mu.Unlock()

	// Trigger on-demand RefreshDiscovery -> probes 100.64.0.42:47310 and adds
	// Remote Mac into ts-1 SharedNetworks[1].Devices AND kyokai-core peers!
	refreshed := mgr.RefreshDiscovery(ctx)
	if len(refreshed.SharedNetworks) != 2 || len(refreshed.SharedNetworks[1].Devices) != 1 {
		t.Fatalf("expected probed Tailscale Kyokai peer in SharedNetworks[1].Devices, got %+v", refreshed.SharedNetworks)
	}
	tsDev := refreshed.SharedNetworks[1].Devices[0]
	if tsDev.DeviceID != probedPeerID.Hex() || tsDev.Name != "Remote Mac (Probed)" {
		t.Fatalf("unexpected probed Tailscale device: %+v", tsDev)
	}

	// Verify dynamic port fallback (51999 returned from kyokai-core) propagated to
	// Channel 1 ServiceRegistration AND Channel 2 MeshHostname!
	waitUntil(t, 2*time.Second, func() bool {
		fb.mu.Lock()
		defer fb.mu.Unlock()
		return len(fb.registered) > 0 && fb.registered[len(fb.registered)-1].Port == 51999
	}, "dynamic fallback port 51999 did not propagate to Channel 1 ServiceRegistration")

	// Disable desktop legacy broadcast -> Channel 2 MeshHostname switches to canonical dynamic-port format!
	off := false
	if _, err := mgr.Configure(localapi.AssistantSettings{KeepLegacyHostBroadcast: &off}); err != nil {
		t.Fatal(err)
	}
	wantMeshHost := peerdisc.FormatMeshHostname("kyokai", selfID.Hex(), 51999)
	waitUntil(t, 2*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastSync.MeshHostname == wantMeshHost
	}, "Channel 2 MeshHostname did not switch to canonical dynamic-port hostname")

	// Verify dynamic peer ports (51234 and 52041) reached kyokai-core assistant.sync.
	mu.Lock()
	var gotEPs []string
	for _, p := range lastSync.Peers {
		gotEPs = append(gotEPs, p.Endpoints...)
	}
	mu.Unlock()
	for _, wantEP := range []string{"10.126.126.20:51234", "10.126.126.21:52041", "100.64.0.42:47310"} {
		if !slices.Contains(gotEPs, wantEP) {
			t.Fatalf("kyokai-core assistant.sync missing expected dynamic endpoint %q (got %v)", wantEP, gotEPs)
		}
	}
}

// TestChannel3LANStandaloneDiscovery verifies real RFC 6762 _mygo._tcp.local.
// LAN mDNS advertising (Desktop host with dynamic port) and on-demand discovery
// (Android controller with EasyTier MyGo OFF), surfacing AssistantStatus.LANDevices
// and syncing network_kind="lan", via_socks5=false peers into kyokai-core.
func TestChannel3LANStandaloneDiscovery(t *testing.T) {
	hostID, _ := nodeid.Parse("9988776655443322")
	ctrlID, _ := nodeid.Parse("1111222233334444")

	// Reserve a free ephemeral loopback UDP port for the real mDNS exchange.
	probeSock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	mdnsAddr := probeSock.LocalAddr().String()
	_ = probeSock.Close()

	loIfaces := func() ([]netaddr.InterfaceSnapshot, error) {
		return []netaddr.InterfaceSnapshot{{
			Name:      "lo0",
			Flags:     net.FlagUp | net.FlagLoopback,
			HasHWAddr: true,
			Addrs:     []net.IPNet{{IP: net.IPv4(127, 0, 0, 1), Mask: net.CIDRMask(8, 32)}},
		}}, nil
	}

	// 1. Desktop host advertising _mygo._tcp.local. on dynamic fallback port 51234.
	hostMgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: false,
		NodeID:         hostID.Hex(),
		LegacyID:       "555666777",
		DisplayName:    "Living Room PC",
		LANConfig: &landisc.Config{
			MulticastAddr:      mdnsAddr,
			BindAddr:           mdnsAddr,
			AllowLoopback:      true,
			InterfaceSnapshots: loIfaces,
			QueryWindow:        180 * time.Millisecond,
		},
	})
	off := false
	if _, err := hostMgr.Configure(localapi.AssistantSettings{UseAppAssistant: &off}); err != nil {
		t.Fatal(err)
	}
	hostMgr.SetHostEndpointState(51234, true)
	hostMgr.SetRuntimeState(true, false, false)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostMgr.Start(ctx)
	defer hostMgr.Close()

	// 2. Android controller with EasyTier MyGo Assistant OFF: never advertises,
	// discovers Living Room PC over Channel 3 LAN mDNS on-demand!
	var mu sync.Mutex
	var lastSync assistantSyncPayload
	ctrlMgr := newAssistantManager(assistantConfig{
		StateDir:       t.TempDir(),
		RunMode:        "user",
		ControllerOnly: true,
		NodeID:         ctrlID.Hex(),
		LANConfig: &landisc.Config{
			MulticastAddr:      mdnsAddr,
			AllowLoopback:      true,
			InterfaceSnapshots: loIfaces,
			QueryWindow:        250 * time.Millisecond,
		},
		CallCore: func(method string, params, _ any) error {
			if method == "assistant.sync" {
				b, _ := json.Marshal(params)
				var p assistantSyncPayload
				_ = json.Unmarshal(b, &p)
				mu.Lock()
				lastSync = p
				mu.Unlock()
			}
			return nil
		},
	})
	if _, err := ctrlMgr.Configure(localapi.AssistantSettings{UseAppAssistant: &off}); err != nil {
		t.Fatal(err)
	}
	ctrlMgr.Start(ctx)
	defer ctrlMgr.Close()

	// Allow responder socket to bind, then trigger on-demand RefreshDiscovery.
	time.Sleep(50 * time.Millisecond)
	refreshed := ctrlMgr.RefreshDiscovery(ctx)
	if refreshed.Connected {
		t.Fatal("expected Assistant disconnected when disabled")
	}
	if len(refreshed.LANDevices) != 1 || refreshed.LANDevices[0].DeviceID != hostID.Hex() || refreshed.LANDevices[0].Name != "Living Room PC" {
		t.Fatalf("unexpected LANDevices: %+v", refreshed.LANDevices)
	}

	mu.Lock()
	peers := append([]assistantPeerSync(nil), lastSync.Peers...)
	mu.Unlock()
	if len(peers) != 1 || peers[0].NetworkKind != "lan" || peers[0].ViaSOCKS5 || !slices.Contains(peers[0].Endpoints, "127.0.0.1:51234") {
		t.Fatalf("expected standalone Channel 3 LAN peer synced to kyokai-core, got %+v", peers)
	}

	// Verify AnnotateStatus merges Channel 3 LAN device into Network.Devices even when Assistant is offline.
	st := &localapi.Status{DeviceID: ctrlID.Hex()}
	ctrlMgr.AnnotateStatus(st)
	if len(st.Network.Devices) != 1 || st.Network.Devices[0].DeviceID != hostID.Hex() || !st.Network.Devices[0].LAN {
		t.Fatalf("AnnotateStatus did not merge standalone LAN device: %+v", st.Network.Devices)
	}
}
