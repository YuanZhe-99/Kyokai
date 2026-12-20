package engine

import (
	"crypto/rand"
	"os"
	"reflect"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
)

// TestCoreUpgrade reads and rewrites a disposable DPAPI profile across ABI 11 builds.
// KYOKAI_PREVIOUS_CORE optionally supplies a trusted older library. With only the CI
// core, the same test checks restart, backup recovery and both status request shapes.
func TestCoreUpgrade(t *testing.T) {
	path := os.Getenv("KYOKAI_CORE_LIB")
	if path == "" {
		t.Skip("set KYOKAI_CORE_LIB to a test build")
	}
	previous := os.Getenv("KYOKAI_PREVIOUS_CORE")
	if previous == "" {
		previous = path
	}
	dir := t.TempDir()
	pass := rand.Text()
	var backup string
	var original localapi.Status
	var profiles localapi.NetworkProfiles
	for _, stage := range []string{"create", "upgrade", "reopen", "restore"} {
		t.Run(stage, func(t *testing.T) {
			file := path
			cfg := core.Config{Version: version.Version, StateDir: dir}
			if stage == "create" || stage == "reopen" {
				file = previous
			} else {
				cfg.Hardware = hardware()
			}
			if stage == "restore" {
				cfg.StateDir = t.TempDir()
			}
			lib, err := core.Load(file)
			if err != nil {
				t.Fatal(err)
			}
			initial, err := lib.Start(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer lib.Stop()
			if initial.Persistence != "os-store" {
				t.Fatal("test profile is not persistent")
			}
			call := func(method string, in, out any) {
				t.Helper()
				if err := lib.Call(method, in, out); err != nil {
					t.Fatalf("%s failed", method)
				}
			}
			type fields = map[string]any
			if stage == "create" {
				call("password.set_permanent", fields{"password": pass}, nil)
				call("access.settings", fields{"require_pq": true, "without_asking": false}, nil)
				call("access.password_grants", fields{"grants": []string{"view-screen"}}, nil)
				call("network.profile.set", fields{"name": "offline", "servers": []string{"tcp://127.0.0.1:9"}, "joined": false, "secret": rand.Text()}, &profiles)
				var doc struct{ Document string }
				call("identity.export", fields{"passphrase": pass}, &doc)
				backup = doc.Document
				call("protect.set", fields{"on": true}, nil)
			}
			if stage == "restore" {
				call("identity.import", fields{"passphrase": pass, "document": backup}, nil)
			}
			var raw localapi.Status
			call("status", nil, &raw)
			if stage == "upgrade" || stage == "restore" {
				var separate coreStatus
				call("status", fields{"separate_networks": true}, &separate)
				if raw.Network.State != "off" || separate.Network.State != "" || separate.Network.Networks == nil || !reflect.DeepEqual(separate.Network.Networks, raw.Network.Networks) {
					t.Fatal("expected the same offline snapshots without a native summary")
				}
			}
			h := handler{lib: lib, stateDir: cfg.StateDir, runMode: "user"}
			got, err := h.status()
			if err != nil {
				t.Fatal(err)
			}
			if stage == "create" {
				original = raw
			}
			if len(got.DeviceID) != 9 || got.DeviceID != original.DeviceID || len(got.Fingerprint) != 64 || got.Fingerprint != original.Fingerprint || len(got.PQFingerprint) != 64 || got.PQFingerprint != original.PQFingerprint || !got.PermanentPassword {
				t.Fatal("stored identity or password changed")
			}
			if stage == "restore" {
				if got.RequirePQ || len(got.Network.Networks) != 0 {
					t.Fatal("identity backup restored unrelated settings")
				}
				call("protect.set", fields{"on": true}, nil)
			} else {
				if !got.Protected || !got.RequirePQ || got.WithoutAsking || !reflect.DeepEqual(got.PasswordGrants, []string{"view-screen"}) {
					t.Fatal("stored policy changed")
				}
				if got.About != original.About {
					t.Fatal("hardware metadata changed")
				}
				var current localapi.NetworkProfiles
				var first localapi.NetworkSettings
				call("network.profiles", nil, &current)
				call("network.get", nil, &first)
				if !reflect.DeepEqual(current, profiles) || !first.HasSecret || !reflect.DeepEqual(firstNetwork(current), &first) {
					t.Fatal("network profile changed")
				}
			}
			if raw.Network.State != got.Network.State || len(raw.Network.Devices) != 0 || len(got.Network.Devices) != 0 || !reflect.DeepEqual(raw.Network.Networks, got.Network.Networks) {
				t.Fatal("network views disagree")
			}
			ctx := localapi.WithOwner(t.Context(), true)
			if !h.Handle(ctx, localapi.Request{Type: localapi.RequestProtect, Protect: &localapi.ProtectRequest{Password: pass}}).OK {
				t.Fatal("could not unlock profile")
			}
			if stage == "upgrade" {
				profiles.Direct, profiles.LatencyFirst = false, true
				profiles.Transport, profiles.UDPFEC = "tcp", "off"
				for _, req := range []localapi.Request{
					{Type: localapi.RequestNetworkDirect, Direct: &profiles.Direct},
					{Type: localapi.RequestNetworkLatencyFirst, LatencyFirst: &profiles.LatencyFirst},
					{Type: localapi.RequestNetworkTransport, Transport: &profiles.Transport},
					{Type: localapi.RequestNetworkUDPFEC, UDPFEC: &profiles.UDPFEC},
				} {
					if reply := h.Handle(ctx, req); !reply.OK || reply.Networks == nil || !reflect.DeepEqual(reply.Networks.Profiles, profiles.Profiles) {
						t.Fatalf("%s failed or changed the saved network", req.Type)
					}
				}
				invalid := "invalid"
				if h.Handle(ctx, localapi.Request{Type: localapi.RequestNetworkTransport, Transport: &invalid}).OK || h.Handle(ctx, localapi.Request{Type: localapi.RequestNetworkUDPFEC, UDPFEC: &invalid}).OK {
					t.Fatal("accepted invalid network mode")
				}
				reply := h.Handle(ctx, localapi.Request{Type: localapi.RequestNetworkProfiles})
				if !reply.OK || !reflect.DeepEqual(reply.Networks, &profiles) {
					t.Fatal("network preferences did not survive rejected edits")
				}
			}
			var legacy localapi.NetworkSettings
			call("network.get", nil, &legacy)
			if reply := h.Handle(ctx, localapi.Request{Type: localapi.RequestNetworkGet}); !reply.OK || !reflect.DeepEqual(reply.Network, &legacy) {
				t.Fatal("legacy network read disagrees with the core")
			}
			call("protect.set", fields{"on": true}, nil)
		})
		if t.Failed() {
			break
		}
	}
}
