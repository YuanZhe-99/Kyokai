package ctl

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestIDAndAssistantCommands checks `kyokai id`, `kyokai assistant`, formatted
// 4x4 status output, and `connect` target parsing (4x4 NodeID, 9-digit legacy
// ID, and direct address identification).
func TestIDAndAssistantCommands(t *testing.T) {
	status := localapi.Status{
		Version:        "1.5.4",
		ABI:            11,
		RunMode:        "user",
		DeviceID:       "e4a91c087b3d2f10",
		NodeID:         "e4a91c087b3d2f10",
		LegacyDeviceID: "482916735",
		Assistant: &localapi.AssistantStatus{
			Enabled:                 true,
			KeepLegacyHostBroadcast: true,
			Connected:               true,
			HubNodeID:               "e4a91c087b3d2f10",
			Dataplane:               "tun",
			ServiceRegistered:       true,
			SharedNetworks: []localapi.AssistantNetwork{{
				ID:        "hub-1",
				Kind:      "easytier",
				Name:      "office",
				Connected: true,
				SelfIPv4:  "10.126.126.10",
			}},
		},
		Network: localapi.NetworkStatus{
			Networks: []localapi.NetworkState{{
				ID:                   "p1",
				Label:                "Office",
				Joined:               true,
				DelegatedToAssistant: true,
				NetworkNode:          localapi.NetworkNode{State: "paused"},
			}},
		},
	}

	f := &fakeEngine{answers: map[localapi.RequestType]localapi.Response{
		localapi.RequestStatus:           {OK: true, Status: &status},
		localapi.RequestAssistantStatus:  {OK: true, Assistant: status.Assistant},
		localapi.RequestNetworkAssistant: {OK: true, Assistant: status.Assistant},
		localapi.RequestIdentify:         {OK: true, DeviceID: "e4a91c087b3d2f10"},
		localapi.RequestConnect:          {OK: true, ID: 7},
	}}
	sock := serveFake(t, f)

	// 1. `kyokai id` formats 4x4 NodeID; `--legacy` prints 3x3 legacy ID; `--json` returns both.
	var code int
	out := stdout(t, func() { code = Main("kyokai", []string{"id", "--socket", sock}) })
	if code != ExitOK || strings.TrimSpace(out) != "e4a9 1c08 7b3d 2f10" {
		t.Fatalf("id output = %q (code %d)", out, code)
	}
	out = stdout(t, func() { code = Main("kyokai", []string{"id", "--legacy", "--socket", sock}) })
	if code != ExitOK || strings.TrimSpace(out) != "482 916 735" {
		t.Fatalf("id --legacy output = %q (code %d)", out, code)
	}
	out = stdout(t, func() { code = Main("kyokai", []string{"id", "--json", "--socket", sock}) })
	if code != ExitOK {
		t.Fatalf("id --json exit %d", code)
	}
	var idJSON map[string]string
	if err := json.Unmarshal([]byte(out), &idJSON); err != nil || idJSON["node_id"] != "e4a91c087b3d2f10" || idJSON["legacy_device_id"] != "482916735" {
		t.Fatalf("unexpected id --json: %s", out)
	}

	// 2. `kyokai status` prints 4x4 NodeID, legacy ID, assistant status, and delegated badge.
	out = stdout(t, func() { code = Main("kyokai", []string{"status", "--socket", sock}) })
	if code != ExitOK {
		t.Fatalf("status exit %d", code)
	}
	for _, want := range []string{"e4a9 1c08 7b3d 2f10", "legacy ID 482 916 735", "assistant connected", "delegated to EasyTier MyGo"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}

	// 3. `kyokai assistant` reads status and toggles settings via RequestNetworkAssistant.
	out = stdout(t, func() { code = Main("kyokai", []string{"assistant", "--socket", sock}) })
	if code != ExitOK || !strings.Contains(out, "status: connected") || !strings.Contains(out, "e4a9 1c08 7b3d 2f10") {
		t.Fatalf("assistant status output = %q (code %d)", out, code)
	}
	out = stdout(t, func() {
		code = Main("kyokai", []string{"assistant", "--enabled", "false", "--keep-legacy-broadcast", "false", "--socket", sock})
	})
	if code != ExitOK {
		t.Fatalf("assistant toggle exit %d", code)
	}
	last := f.last()
	if last.Type != localapi.RequestNetworkAssistant || last.Assistant == nil ||
		last.Assistant.UseAppAssistant == nil || *last.Assistant.UseAppAssistant ||
		last.Assistant.KeepLegacyHostBroadcast == nil || *last.Assistant.KeepLegacyHostBroadcast {
		t.Fatalf("unexpected assistant request: %+v", last)
	}
	if code := Main("kyokai", []string{"assistant", "--enabled", "maybe", "--socket", sock}); code != ExitUsage {
		t.Fatalf("invalid bool exit %d, want %d", code, ExitUsage)
	}

	// 4. `kyokai connect` accepts 4x4 NodeID, 9-digit legacy ID, and direct address via ParseTarget.
	t.Setenv(passwordEnv, "")
	_ = stdout(t, func() {
		code = Main("kyokai", []string{"connect", "--device", "E4A9 1C08 7B3D 2F10", "--socket", sock})
	})
	if code != ExitOK || f.last().Connect == nil || f.last().Connect.DeviceID != "e4a91c087b3d2f10" {
		t.Fatalf("connect 4x4: code=%d req=%+v", code, f.last())
	}
	_ = stdout(t, func() {
		code = Main("kyokai", []string{"connect", "--device", "482-916-735", "--socket", sock})
	})
	if code != ExitOK || f.last().Connect == nil || f.last().Connect.DeviceID != "482916735" {
		t.Fatalf("connect 9-digit: code=%d req=%+v", code, f.last())
	}
	_ = stdout(t, func() {
		code = Main("kyokai", []string{"connect", "--device", "192.168.1.50", "--socket", sock})
	})
	if code != ExitOK || f.last().Connect == nil || f.last().Connect.DeviceID != "e4a91c087b3d2f10" || f.last().Connect.Address != "192.168.1.50" {
		t.Fatalf("connect direct addr: code=%d req=%+v", code, f.last())
	}
}
