package localapi

import (
	"encoding/json"
	"testing"
)

// TestFormatNodeID checks 4x4 grouping for unified 16-hex NodeIDs, 3x3 grouping
// for legacy 9-digit Kyokai 1.5 IDs, and passthrough for unrecognized strings.
func TestFormatNodeID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"e4a91c087b3d2f10", "e4a9 1c08 7b3d 2f10"},
		{"E4A9-1C08-7B3D-2F10", "e4a9 1c08 7b3d 2f10"},
		{"mg:e4a9 1c08 7b3d 2f10", "e4a9 1c08 7b3d 2f10"},
		{"482916735", "482 916 735"},
		{"482 916 735", "482 916 735"},
		{"482-916-735", "482 916 735"},
		{"", ""},
		{"192.168.1.5", "192.168.1.5"},
	}
	for _, tc := range cases {
		if got := FormatNodeID(tc.in); got != tc.want {
			t.Errorf("FormatNodeID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestNormalizeDeviceID checks canonicalization of 4x4 NodeIDs and 9-digit legacy IDs.
func TestNormalizeDeviceID(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"e4a9 1c08 7b3d 2f10", "e4a91c087b3d2f10"},
		{"MG:E4A9-1C08-7B3D-2F10", "e4a91c087b3d2f10"},
		{"482 916 735", "482916735"},
		{"482-916-735", "482916735"},
		{"host.local:47310", "host.local:47310"},
		{"  ", ""},
	}
	for _, tc := range cases {
		if got := NormalizeDeviceID(tc.in); got != tc.want {
			t.Errorf("NormalizeDeviceID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestAssistantScopeAndJSON verifies request scope authorization and JSON serialization
// for AssistantStatus, PromotedIDs, and per-profile arbitration fields.
func TestAssistantScopeAndJSON(t *testing.T) {
	group, owner := WithOwner(t.Context(), false), WithOwner(t.Context(), true)
	for _, act := range []RequestType{RequestNetworkAssistant, RequestAssistantStatus} {
		if !AllowsRequest(group, act) || !AllowsRequest(owner, act) {
			t.Errorf("scope rejected %s", act)
		}
	}
	st := Status{
		Version:        "1.5.4",
		ABI:            11,
		DeviceID:       "e4a91c087b3d2f10",
		NodeID:         "e4a91c087b3d2f10",
		LegacyDeviceID: "482916735",
		PromotedIDs:    map[string]string{"482916735": "e4a91c087b3d2f10"},
		Network: NetworkStatus{
			Networks: []NetworkState{{
				ID:                        "net1",
				Label:                     "Office",
				Joined:                    true,
				PublicNetID:               "0123456789abcdef0123456789abcdef",
				DelegatedToAssistant:      true,
				MatchedAssistantNetworkID: "hub-et-1",
			}},
		},
		Assistant: &AssistantStatus{
			Enabled:                 true,
			KeepLegacyHostBroadcast: true,
			Connected:               true,
			HubNodeID:               "e4a91c087b3d2f10",
			Dataplane:               "android_userspace",
			AndroidNoVPNCoexistence: true,
			SharedNetworks: []AssistantNetwork{{
				ID:        "hub-et-1",
				Kind:      "easytier",
				Name:      "office",
				Connected: true,
			}},
		},
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var got Status
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.NodeID != st.NodeID || got.LegacyDeviceID != st.LegacyDeviceID ||
		got.PromotedIDs["482916735"] != "e4a91c087b3d2f10" ||
		got.Assistant == nil || !got.Assistant.AndroidNoVPNCoexistence ||
		len(got.Network.Networks) != 1 || !got.Network.Networks[0].DelegatedToAssistant {
		t.Fatalf("unexpected status round-trip: %+v", got)
	}
}
