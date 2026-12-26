package gui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestColdHomeButtons exercises both Home views before the first discovery refresh.
func TestColdHomeButtons(t *testing.T) {
	for _, mobile := range []bool{false, true} {
		a := demoApp(t)
		t.Cleanup(a.cancel)
		a.status.Assistant = nil
		a.connect.target = "123456789"
		label := L.ActionConnect()
		var tt *ui.Tester
		if mobile {
			a.initMobile()
			label = L.MobileConnect()
			tt = ui.NewTester(a.MobileView, 390, 900)
		} else {
			tt = ui.NewTester(a.MainView, 1200, 800)
		}
		settleFrames(tt)
		button, ok := tt.AccessByRole(ui.RoleButton, label)
		tt.Close()
		if !ok || button.Disabled {
			t.Errorf("mobile=%v: no enabled cold-start connection action", mobile)
		}
	}
}

// TestColdDial accepts IDs before discovery but never sends them to a parked engine.
func TestColdDial(t *testing.T) {
	a := &App{connected: true, status: &localapi.Status{}}
	for _, raw := range []string{"0123456789abcdef", "123456789", "host.example.org"} {
		id, addr := parseTarget(raw)
		if !a.canSubmitLocked(id, addr) {
			t.Errorf("cold target rejected: %s", raw)
		}
	}
	a.status.Assistant = &localapi.AssistantStatus{LANDevices: []localapi.NetworkDevice{{DeviceID: "987654321"}}}
	if !a.canDialByIDLocked() || a.canSubmitLocked("", "") {
		t.Fatal("discovery changed target validation")
	}
	a.status.Moved = "helper"
	if a.canDialByIDLocked() {
		t.Fatal("parked engine accepted ID")
	}
	a.status.Moved = ""
	a.connected = false
	if a.canDialByIDLocked() {
		t.Fatal("stale snapshot accepted ID")
	}
}

// TestDiscoveryRouteChoices keeps LAN automatic and directory evidence neutral.
func TestDiscoveryRouteChoices(t *testing.T) {
	r := deviceRow{id: "123456789"}
	st := &localapi.Status{}
	st.Network.State = "online"
	st.Network.Devices = []localapi.NetworkDevice{{DeviceID: r.id, Source: "lan", Path: "direct"}}
	if got := routeViews(r, deviceRouteContext(st, r)); len(got) != 0 {
		t.Fatal("LAN became a forced route")
	}
	st.Assistant = &localapi.AssistantStatus{Enabled: true, Connected: true, Peers: []localapi.AssistantPeer{{NodeID: r.id, HasKyokai: true, RTTMS: 4}}}
	views := routeViews(r, deviceRouteContext(st, r))
	if len(views) != 1 || views[0].prefer != preferAssistant || views[0].answers || views[0].direct || views[0].rttMS >= 0 {
		t.Fatal("directory advertised a verified path")
	}
	st.Network.Networks = []localapi.NetworkState{{Joined: true, DelegatedToAssistant: true}}
	views = routeViews(r, deviceRouteContext(st, r))
	if len(views) != 2 || views[1].selectable() {
		t.Fatal("unmatched delegation enabled a forced route")
	}
	r.prefer = preferNetwork
	views = routeViews(r, deviceRouteContext(st, r))
	if views[1].prefer != preferNetwork || !views[1].selectable() {
		t.Fatal("reselection narrowed legacy fallback")
	}
}

// TestAddressProbeAge requires recent identification before showing success.
func TestAddressProbeAge(t *testing.T) {
	now := time.Now()
	for _, p := range []*localapi.RouteProbe{nil, {State: "ok"}, {State: "ok", At: now.Add(-2 * probeEvery).UnixMilli()}, {State: "ok", At: now.Add(time.Hour).UnixMilli()}, {State: "other-device", At: now.UnixMilli()}} {
		r := deviceRow{routes: []localapi.Route{{Address: "host.example.org", Probe: p}}}
		if routeViews(r, routeContext{})[0].answers {
			t.Fatal("address without current identification marked online")
		}
	}
}

// TestDesktopStatusDemand checks hidden panes, independent windows and the tray.
func TestDesktopStatusDemand(t *testing.T) {
	a := &App{main: &viewerWindow{}, visible: true}
	tab := &statusTab{}
	tab.win.Store(a.main)
	a.statuses = map[string]*statusTab{"host": tab}
	if len(a.statusHosts()) != 1 || !a.statusVisibleLocked() {
		t.Fatal("visible pane lost status")
	}
	a.visible = false
	if len(a.statusHosts()) != 0 || a.statusVisibleLocked() {
		t.Fatal("hidden pane kept status")
	}
	a.trayPanelOpen = true
	if !a.statusVisibleLocked() || len(a.statusHosts()) != 0 {
		t.Fatal("tray revived a hidden pane")
	}
	a.trayPanelOpen = false
	other := &viewerWindow{surfaceVisible: true}
	a.viewerWins = []*viewerWindow{other}
	tab.win.Store(other)
	if !a.statusVisibleLocked() || len(a.statusHosts()) != 1 {
		t.Fatal("detached pane lost status")
	}
	other.surfaceVisible = false
	if a.statusVisibleLocked() || len(a.statusHosts()) != 0 {
		t.Fatal("minimized pane kept status")
	}
	other.surfaceVisible = true
	a.locked = true
	if a.statusVisibleLocked() || len(a.statusHosts()) != 0 {
		t.Fatal("lock kept UI demand")
	}
	a.suspended = true
	a.locked = false
	if a.statusVisibleLocked() {
		t.Fatal("unlock overrode suspend")
	}
}

// TestLiveRouteEvidence prefers a connected session over competing directory hints.
func TestLiveRouteEvidence(t *testing.T) {
	s := &localapi.SessionInfo{State: "connecting", RouteKind: "assistant-tailscale"}
	if sessionRouteLabel(s) != "" {
		t.Fatal("pending session claimed a transport")
	}
	s.State = "connected"
	if sessionRouteLabel(s) == "" {
		t.Fatal("connected session lost its transport")
	}
	s.State = "reconnecting"
	if sessionRouteLabel(s) != "" {
		t.Fatal("reconnect kept stale transport")
	}
}

// TestAssistantVerification separates service identification from transport and login.
func TestAssistantVerification(t *testing.T) {
	r := deviceRow{id: "123456789"}
	st := &localapi.Status{Assistant: &localapi.AssistantStatus{Enabled: true, Connected: true, Peers: []localapi.AssistantPeer{{NodeID: r.id, HasKyokai: true, Verified: true}}}}
	st.Network.Devices = []localapi.NetworkDevice{{DeviceID: r.id, Source: "assistant", AssistantPath: &localapi.ChannelPath{Path: "direct"}}}
	for _, verified := range []bool{true, false, true} {
		st.Network.Devices[0].AssistantPath.Verified = verified && !st.Assistant.Peers[0].Verified
		v := routeViews(r, deviceRouteContext(st, r))[0]
		if v.answers != verified || v.direct {
			t.Fatal("service verification confused with transport")
		}
		st.Assistant.Peers[0].Verified = false
	}
}

// TestViewerSessionRoute keeps another session on the same device out of the toolbar.
func TestViewerSessionRoute(t *testing.T) {
	a := &App{status: &localapi.Status{Sessions: []localapi.SessionInfo{{Role: "controller", DeviceID: "123456789", State: "connected", RouteKind: "kyokai"}}}}
	v := &viewer{app: a, device: "123456789", phase: localapi.SessionInfo{State: "connected", RouteKind: "assistant-easytier"}}
	b, _, _ := v.barState()
	if b.routeKind != v.phase.RouteKind || viewPath(b, false).word == L.ViewerPathDirect() {
		t.Fatal("toolbar inferred a direct link from another route")
	}
}
