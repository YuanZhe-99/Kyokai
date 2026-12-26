package engine

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
)

// TestAssistantTerminalUnbind covers parent cancellation without an intervening idle transition.
func TestAssistantTerminalUnbind(t *testing.T) {
	closed := make(chan struct{}, 2)
	m := newAssistantManager(assistantConfig{DisableLAN: true, CloseBridge: func() { closed <- struct{}{} }})
	ctx, cancel := context.WithCancel(t.Context())
	m.Start(ctx)
	cancel()
	m.mgr.WaitClosed()
	m.Close()
	if len(closed) != 1 {
		t.Fatalf("terminal unbind count=%d", len(closed))
	}
}

// scopedProxyHub records the network selected before each SOCKS handshake.
type scopedProxyHub struct {
	proxyBridgeHandler
	selected chan string
}

// PrepareSOCKS5 accepts a scoped stream and serves the regular test proxy on it.
func (h *scopedProxyHub) PrepareSOCKS5(ctx context.Context, caller bridge.Caller, id string) (func(net.Conn) error, error) {
	return func(conn net.Conn) error {
		h.selected <- id
		return h.HandleSOCKS5(ctx, caller, conn)
	}, nil
}

// TestScopedProxyLifecycle checks the actual SDK upgrade for two identical destinations.
func TestScopedProxyLifecycle(t *testing.T) {
	hub := &scopedProxyHub{selected: make(chan string, 4)}
	client, _ := startFakeBridge(t, hub)
	var payload assistantSyncPayload
	m := newAssistantManager(assistantConfig{Client: client, DisableLAN: true, CallCore: func(method string, params, out any) error {
		if method == "assistant.sync" {
			payload = params.(assistantSyncPayload)
		}
		if method == "session.identify" {
			t.Error("ambiguous probe reached the core")
		}
		return nil
	}})
	defer m.Close()
	m.connected = true
	m.hubStatus = &bridge.Status{Dataplane: bridge.DataplaneUserspaceSOCKS5, Capabilities: []string{bridge.CapabilityScopedSOCKS5}, Networks: []bridge.NetworkStatus{
		{ID: "a", Kind: "easytier", Connected: true, CapabilitiesKnown: true, ScopedSOCKS5: true},
		{ID: "b", Kind: "easytier", Connected: true, CapabilitiesKnown: true, ScopedSOCKS5: true},
	}}
	m.hubPeers = []bridge.PeerRecord{{Paths: []bridge.PeerPath{{NetworkID: "a", IPv4: "192.0.2.1"}, {NetworkID: "b", IPv4: "192.0.2.1"}}}}
	m.syncLoopbackProxies()
	m.pushCoreSync(t.Context())
	a, b := payload.SOCKS5ByNetwork["a"], payload.SOCKS5ByNetwork["b"]
	if a == "" || b == "" || a == b {
		t.Fatal("missing distinct network listeners")
	}
	if _, err := m.probeKyokaiEndpoint(t.Context(), nil, "192.0.2.1:47310"); err == nil {
		t.Fatal("ambiguous probe accepted")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	checkNetwork := func(id string) {
		t.Helper()
		select {
		case got := <-hub.selected:
			if got != id {
				t.Fatal("wrong network upgrade")
			}
		case <-ctx.Done():
			t.Fatal("no network upgrade")
		}
	}
	for _, id := range []string{"a", "b"} {
		open := dialer.TCPProxyOpener(payload.SOCKS5ByNetwork[id], nil)
		conn, err := dialer.DialSOCKS5TCP(ctx, open, "127.0.0.1", uint16(listener.Addr().(*net.TCPAddr).Port))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close()
		checkNetwork(id)
		assoc, err := dialer.DialSOCKS5UDP(ctx, open, netip.MustParseAddrPort("192.0.2.1:47310"))
		if err != nil {
			t.Fatal(err)
		}
		_ = assoc.Close()
		checkNetwork(id)
	}
	m.hubStatus.Networks[0].ScopedSOCKS5 = false
	m.syncLoopbackProxies()
	m.pushCoreSync(t.Context())
	if payload.SOCKS5ByNetwork["a"] != "" || payload.SOCKS5ByNetwork["b"] != b {
		t.Fatal("withdrawal affected the wrong network")
	}
	if conn, err := net.DialTimeout("tcp", a, time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("retired proxy still listening")
	}
}

// TestLegacyProxyRequiresUniqueNetwork checks capability denial and ambiguous old hubs.
func TestLegacyProxyRequiresUniqueNetwork(t *testing.T) {
	st := &bridge.Status{Dataplane: bridge.DataplaneAndroidUserspace, Networks: []bridge.NetworkStatus{{ID: "a", Connected: true}, {ID: "b"}}}
	if key, ok := proxyKeyForNetwork(st, "a"); !ok || key.scoped {
		t.Fatal("unique legacy network unavailable")
	}
	for _, id := range []string{"", "b", "unknown"} {
		if _, ok := proxyKeyForNetwork(st, id); ok {
			t.Fatal("unconfirmed scope accepted")
		}
	}
	st.Networks[1].Connected = true
	if _, ok := proxyKeyForNetwork(st, "a"); ok {
		t.Fatal("ambiguous fallback")
	}
	st.Networks[1].Connected = false
	st.Networks[0].CapabilitiesKnown = true
	if _, ok := proxyKeyForNetwork(st, "a"); ok {
		t.Fatal("explicit denial ignored")
	}
}
