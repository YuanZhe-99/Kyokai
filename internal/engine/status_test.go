package engine

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// One status frame goes to every attached session without waiting for any:
// a session that has not taken the previous frame gets the newest instead,
// an unchanged frame goes only to a session still waiting for its first,
// and nobody blocks the producer.
func TestDeliverNeverWaits(t *testing.T) {
	h := &handler{sessions: map[chan localapi.Response]bool{}}
	slow, fast := make(chan localapi.Response, 1), make(chan localapi.Response, 1)
	h.sessions[slow], h.sessions[fast] = true, true
	frame := func(id string) localapi.Response {
		f, err := localapi.Encode(localapi.Response{OK: true, Status: &localapi.Status{DeviceID: id}})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	h.deliver(frame("a"))
	if got := (<-fast).Status.DeviceID; got != "a" {
		t.Fatalf("fast got %q", got)
	}
	// The slow session has not taken "a" when "b" comes.
	h.deliver(frame("b"))
	if got := (<-slow).Status.DeviceID; got != "b" {
		t.Fatalf("slow got %q, want the newest frame", got)
	}
	if got := (<-fast).Status.DeviceID; got != "b" {
		t.Fatalf("fast got %q", got)
	}
	// An unchanged frame is not sent again, except to a new session.
	late := make(chan localapi.Response, 1)
	h.sessions[late] = true
	h.deliver(frame("b"))
	if len(fast) != 0 || len(slow) != 0 {
		t.Fatal("an unchanged status was sent again")
	}
	if got := (<-late).Status.DeviceID; got != "b" {
		t.Fatalf("a new session got %q", got)
	}
}

// TestStatusCompatibility exercises the complete JSON projection used for status and attach.
func TestStatusCompatibility(t *testing.T) {
	h := handler{stateDir: t.TempDir(), runMode: "user"}
	for _, tc := range []struct {
		name, input, pq, state string
		required               bool
	}{
		{"required", `{"require_pq":true,"pq_fingerprint":"pq","network":{"networks":[]}}`, "pq", "off", true},
		{"optional", `{"require_pq":false,"pq_fingerprint":"pq","network":{"networks":[{"state":"connecting"}]}}`, "pq", "connecting", false},
		{"legacy", `{"network":{"state":"online","address":"10.2.3.4"}}`, "", "online", false},
		{"combined", `{"network":{"state":"error","error":"failed","networks":[]}}`, "", "error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st coreStatus
			if err := json.Unmarshal([]byte(tc.input), &st); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(h.localStatus(st))
			if err != nil {
				t.Fatal(err)
			}
			var got localapi.Status
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if got.RequirePQ != tc.required || got.PQFingerprint != tc.pq || got.Network.State != tc.state {
				t.Fatalf("unexpected public fields in %s", encoded)
			}
		})
	}
}

// TestNetworkSummary preserves the first online node and stable device order across paths.
func TestNetworkSummary(t *testing.T) {
	devices := []localapi.NetworkDevice{
		{DeviceID: "a", Path: "relay", LatencyMS: 1},
		{DeviceID: "b", Path: "relay", LatencyMS: 20},
		{DeviceID: "a", Path: "direct", LatencyMS: 70, Tunnel: "udp", FECRecovered: 12},
		{DeviceID: "b", Path: "relay", LatencyMS: 10, LAN: true},
		{DeviceID: "a", Path: "direct", LatencyMS: 70, Name: "later"},
		{DeviceID: "a", Path: "relay", LatencyMS: 0},
	}
	nets := []localapi.NetworkState{
		{NetworkNode: localapi.NetworkNode{State: "off"}},
		{NetworkNode: localapi.NetworkNode{State: "error", Error: "first"}},
		{NetworkNode: localapi.NetworkNode{State: "error", Error: "second"}},
		{NetworkNode: localapi.NetworkNode{State: "connecting"}},
		{NetworkNode: localapi.NetworkNode{State: "online", Address: "10.0.0.2", NAT: "open", ListenPort: 47312, Devices: devices[:2], Unreachable: "local"}},
		{NetworkNode: localapi.NetworkNode{State: "online", Address: "10.0.0.3", Devices: devices[2:]}},
		{NetworkNode: localapi.NetworkNode{State: "connecting"}},
	}
	for i, want := range []localapi.NetworkNode{{State: "off"}, {State: "off"}, {State: "error", Error: "first"}, {State: "error", Error: "first"}, {State: "connecting"}} {
		if got := networkSummary(nets[:i]); !reflect.DeepEqual(got, want) {
			t.Fatalf("%d networks: %+v", i, got)
		}
	}
	want := localapi.NetworkNode{State: "online", Address: "10.0.0.2", NAT: "open", ListenPort: 47312, Devices: devices[2:4]}
	if got := networkSummary(nets); !reflect.DeepEqual(got, want) {
		t.Fatalf("summary: %+v", got)
	}
}

// TestFirstNetwork preserves the older network.get shape, including a false direct flag.
func TestFirstNetwork(t *testing.T) {
	empty := firstNetwork(localapi.NetworkProfiles{})
	if empty.Servers == nil || len(empty.Servers) != 0 || empty.Direct == nil || *empty.Direct || empty.Name != "" {
		t.Fatalf("empty: %+v", empty)
	}
	profiles := localapi.NetworkProfiles{Direct: true, Profiles: []localapi.NetworkProfile{
		{Name: "first", Servers: []string{"tcp://example.invalid:1234"}, HasSecret: true, WeakSecret: true},
		{Name: "second", Joined: true},
	}}
	n := firstNetwork(profiles)
	if n.Name != "first" || !reflect.DeepEqual(n.Servers, profiles.Profiles[0].Servers) || n.Secret != nil || !n.HasSecret || !n.WeakSecret || n.Direct == nil || !*n.Direct {
		t.Fatal("wrong first profile")
	}
}
