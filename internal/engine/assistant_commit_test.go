package engine

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// TestAssistantSuspendWinsDelayedSync blocks the first RPC while a newer suspend is submitted.
func TestAssistantSuspendWinsDelayedSync(t *testing.T) {
	var mu sync.Mutex
	var commits []bool
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
		if method != "assistant.sync" {
			return nil
		}
		p := params.(assistantSyncPayload)
		if !p.Suspended {
			close(entered)
			<-release
			out.(*assistantSyncReply).InboundPort = 53123
		}
		mu.Lock()
		commits = append(commits, p.Suspended)
		mu.Unlock()
		return nil
	}})
	defer m.Close()
	go func() { defer close(finished); m.pushCoreSync(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("sync did not start")
	}
	idle := make(chan struct{})
	go func() { m.handleIdleSuspend(); close(idle) }()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		suspended := m.suspended
		m.mu.Unlock()
		if suspended {
			break
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	<-finished
	<-idle
	if len(commits) != 2 || !commits[1] || m.hostPort == 53123 {
		t.Fatal("stale receipt", commits, m.hostPort)
	}
}

// TestAssistantOverlappingScope keeps each route's network, evidence and service port together.
func TestAssistantOverlappingScope(t *testing.T) {
	id := nodeid.NodeID{1}
	m := newAssistantManager(assistantConfig{DisableLAN: true})
	defer m.Close()
	st := &bridge.Status{}
	record := bridge.PeerRecord{NodeID: id}
	for _, name := range []string{"left", "right"} {
		st.Networks = append(st.Networks, bridge.NetworkStatus{ID: name, Kind: "easytier", PublicNetID: name + "-shared", Connected: true})
		record.Paths = append(record.Paths, bridge.PeerPath{NetworkID: name, IPv4: "10.2.1.5", Services: []bridge.ServiceRegistration{{Service: kyokaiServiceName, Port: 45789}}})
	}
	records := []bridge.PeerRecord{record}
	in := peerdisc.Input{HubStatus: st, BridgePeers: records, PassiveOnly: true}
	out := m.buildCombinedSyncPeers(m.disc.BuildSnapshot(in), records, st, true, true, "")
	if len(out) != 2 {
		t.Fatalf("collapsed overlapping networks: %d", len(out))
	}
	for i, net := range st.Networks {
		r := out[i]
		if r.NetworkID != net.ID || r.PublicNetID != net.PublicNetID || r.Verified || r.Direct || !r.ViaSOCKS5 || len(r.Endpoints) != 1 {
			t.Fatal("incorrectly scoped path", i)
		}
	}
	if extra := m.buildBridgeSyncPeers([]bridge.PeerRecord{{NodeID: id, IPv4s: []string{"10.2.1.5"}}}, st, true, ""); len(extra) > 0 {
		t.Fatal("invented service for bare device ID")
	}
}

// TestAssistantLocalExpiry verifies that passive reads discard old LAN and legacy observations.
func TestAssistantLocalExpiry(t *testing.T) {
	m := newAssistantManager(assistantConfig{DisableLAN: true})
	defer m.Close()
	m.resolvedPeers["legacy:123456789"] = bridge.PeerRecord{DisplayName: "Kyokai-123456789"}
	m.resolvedUntil = time.Now().Add(-time.Second)
	m.discSnapBuilt = true
	m.discSnap.ValidUntil = m.resolvedUntil
	m.discSnap.Peers = []peerdisc.DiscoveredPeer{{NodeID: nodeid.NodeID{1}}}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.ensureDiscSnapshotLocked().Peers) != 0 || len(m.mergedPeersLocked()) != 0 {
		t.Fatal("stale detached view")
	}
}

// TestCoreGenerationReplay requires a first full sync on every replacement, even for identical payloads.
func TestCoreGenerationReplay(t *testing.T) {
	calls := 0
	m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
		if method == "assistant.sync" {
			calls++
			reply := out.(*assistantSyncReply)
			reply.CoreGeneration = uint64(calls)
			reply.InboundProtocols = []string{"tcp"}
			reply.InboundPort = 45111
		}
		return nil
	}})
	defer m.Close()
	m.hostPort = 45111
	m.observeCore(1)
	m.pushCoreSync(t.Context())
	m.pushCoreSync(t.Context())
	m.observeCore(2)
	m.pushCoreSync(t.Context())
	m.observeCore(1)
	m.pushCoreSync(t.Context())
	if calls != 2 || m.coreGeneration != 2 || !m.inboundReadyLocked() {
		t.Fatal("unexpected generation", calls, m.coreGeneration)
	}
}

// TestAssistantWithdrawDirect requires an explicit empty list at the native boundary.
func TestAssistantWithdrawDirect(t *testing.T) {
	m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
		if method == "assistant.sync" {
			b, _ := json.Marshal(params)
			if !strings.Contains(string(b), `"direct_endpoints":[]`) {
				t.Error("missing withdrawal")
			}
		}
		return nil
	}})
	defer m.Close()
	m.pushCoreSync(t.Context())
}

// TestAssistantNoIdentifyWithoutProxy rejects indirect identification until the proxy is ready.
func TestAssistantNoIdentifyWithoutProxy(t *testing.T) {
	m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
		if method == "session.identify" {
			t.Error("unrouted identify")
		}
		return nil
	}})
	defer m.Close()
	m.connected = true
	m.hubStatus = &bridge.Status{Dataplane: bridge.DataplaneAndroidUserspace}
	if _, err := m.probeKyokaiEndpoint(t.Context(), nil, "10.1.2.3:32100"); err == nil {
		t.Fatal("missing proxy accepted")
	}
}
