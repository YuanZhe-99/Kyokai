package engine

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestAssistantNativeLoopback requires a current TCP receipt before pausing a
// desktop profile and keeps requesting the listener while the profile is paused.
func TestAssistantNativeLoopback(t *testing.T) {
	for _, tc := range []struct {
		name, receipt    string
		legacy, delegate bool
	}{
		{"dynamic TCP", `{"inbound_port":51234,"inbound_protocols":["tcp"],"inbound_error":"UDP unavailable"}`, false, true},
		{"legacy broadcast", `{"inbound_port":51234,"inbound_protocols":["tcp"]}`, true, false},
		{"legacy defaults", `{}`, false, false},
		{"port only", `{"inbound_port":51234}`, false, false},
		{"protocol only", `{"inbound_protocols":["tcp"]}`, false, false},
		{"other port", `{"inbound_port":51235,"inbound_protocols":["tcp"]}`, false, false},
		{"withdrawn", `{"inbound_port":null,"inbound_protocols":[]}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []assistantSyncPayload
			receipt := tc.receipt
			// Supply the hub snapshot directly so service registration cannot
			// replace it with a disconnected manager notification.
			m := &assistantManager{
				arb:                 arbitrator.New(arbitrator.Options{}),
				useAppAssistant:     true,
				servingHost:         true,
				connected:           true,
				keepLegacyBroadcast: tc.legacy,
				hostPort:            51234, // An existing host port alone does not prove Assistant admission.
				syncCh:              make(chan struct{}, 1),
				onChange:            func() {},
				callCore: func(method string, params, out any) error {
					if method != "assistant.sync" {
						t.Fatalf("unexpected call %s", method)
					}
					sent = append(sent, params.(assistantSyncPayload))
					return json.Unmarshal([]byte(receipt), out)
				},
			}
			defer m.Close()
			m.hubStatus = &bridge.Status{Dataplane: bridge.DataplaneUserspaceSOCKS5, Networks: []bridge.NetworkStatus{{
				ID: "hub", PublicNetID: "shared", Connected: true, CapabilitiesKnown: true,
				ScopedSOCKS5: true, LoopbackTCPPorts: "47310,51234",
			}}}
			check := func(want bool) {
				t.Helper()
				m.mu.Lock()
				m.arbitrateLocked([]arbitrator.NetworkConfig{{ID: "profile", PublicNetID: "shared"}})
				m.mu.Unlock()
				nets := localapi.NetworkProfiles{Profiles: []localapi.NetworkProfile{{ID: "profile"}}}
				m.AnnotateProfiles(&nets)
				if p := nets.Profiles[0]; p.DelegatedToAssistant != want || p.LegacyBroadcastActive != tc.legacy {
					t.Fatalf("delegated=%t legacy=%t", p.DelegatedToAssistant, p.LegacyBroadcastActive)
				}
			}
			check(false)
			m.pushCoreSync(t.Context())
			if len(sent) != 1 || !sent[0].InboundLoopback || len(sent[0].PausedProfiles) != 0 {
				t.Fatal("expected listener request before delegation")
			}
			check(false) // A port listed for another application is not our registration.
			m.serviceRegistered = true
			m.registeredTCPPort = 47310
			check(false)
			m.registeredTCPPort = 51234
			check(tc.delegate)
			if !tc.delegate {
				return
			}
			select {
			case <-m.syncCh:
			default:
				t.Fatal("receipt did not schedule arbitration")
			}
			m.pushCoreSync(t.Context())
			if len(sent) != 2 || !sent[1].InboundLoopback || sent[1].CallerRouted || !slices.Equal(sent[1].PausedProfiles, []string{"profile"}) {
				t.Fatal("delegation did not retain native loopback admission")
			}
			check(true)
			m.hubStatus.Networks[0].LoopbackTCPPorts = ""
			check(false)
			m.hubStatus.Networks[0].LoopbackTCPPorts = "51234"
			check(true)
			receipt = `{}`
			m.NotifyDirectEndpointsChanged()
			m.pushCoreSync(t.Context())
			check(false)
			m.pushCoreSync(t.Context())
			if len(sent) != 4 || len(sent[3].PausedProfiles) != 0 {
				t.Fatal("missing TCP proof did not restore standalone service")
			}
			receipt = tc.receipt
			m.NotifyDirectEndpointsChanged()
			m.pushCoreSync(t.Context())
			check(true)
			m.mu.Lock()
			m.applyListenerLocked(
				&assistantSyncPayload{InboundLoopback: true, InboundOverlay: true},
				assistantSyncReply{InboundPort: 51234, InboundProtocols: []string{"tcp"}},
			)
			m.mu.Unlock()
			check(false) // Only the overlay socket might have bound successfully.
			m.NotifyDirectEndpointsChanged()
			m.pushCoreSync(t.Context())
			check(true)
			m.observeCore(2)
			check(false)
		})
	}
}
