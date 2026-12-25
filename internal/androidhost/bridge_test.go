package androidhost

import (
	"context"
	"encoding/xml"
	"os"
	"slices"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// mockNetworkHost embeds Host to test RegisterHostBridge without Android JNI.
type mockNetworkHost struct {
	Host
	nodeID string
	links  string
}

func (m *mockNetworkHost) ResolveNodeID() (string, error) { return m.nodeID, nil }
func (m *mockNetworkHost) OpenBridgeFD() (int, error)     { return -1, os.ErrNotExist }
func (m *mockNetworkHost) LinkSnapshotsJSON() string      { return m.links }

// TestAndroidManifestIdentityAndBridge verifies that AndroidManifest.xml declares
// the exported MyGoIdentityProvider authority and <queries> entries for sibling
// identity consensus and EasyTier MyGo BridgeService binding.
func TestAndroidManifestIdentityAndBridge(t *testing.T) {
	type nameAttr struct {
		Name string `xml:"name,attr"`
	}
	var manifest struct {
		Queries struct {
			Intents []struct {
				Action nameAttr `xml:"action"`
			} `xml:"intent"`
			Packages []nameAttr `xml:"package"`
		} `xml:"queries"`
		Providers []struct {
			Name        string     `xml:"name,attr"`
			Authorities string     `xml:"authorities,attr"`
			Exported    string     `xml:"exported,attr"`
			Actions     []nameAttr `xml:"intent-filter>action"`
		} `xml:"application>provider"`
	}
	data, err := os.ReadFile("kotlin/src/main/AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if err := xml.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}

	var hasIDQuery, hasBridgeQuery bool
	for _, qi := range manifest.Queries.Intents {
		switch qi.Action.Name {
		case "com.yuanzhe.mygo.action.IDENTITY_PROVIDER":
			hasIDQuery = true
		case "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE":
			hasBridgeQuery = true
		}
	}
	if !hasIDQuery || !hasBridgeQuery {
		t.Fatalf("missing required <queries><intent>: identity=%v bridge=%v", hasIDQuery, hasBridgeQuery)
	}
	if !slices.Contains(manifest.Queries.Packages, nameAttr{Name: "com.yuanzhe.easytiermygo"}) {
		t.Fatal("missing <queries><package> for com.yuanzhe.easytiermygo")
	}

	foundProvider := false
	for _, p := range manifest.Providers {
		if p.Name != "com.yuanzhe.kyokai.MyGoIdentityProvider" {
			continue
		}
		foundProvider = true
		if p.Exported != "true" || p.Authorities != "${applicationId}.mygo.netid" ||
			!slices.Contains(p.Actions, nameAttr{Name: "com.yuanzhe.mygo.action.IDENTITY_PROVIDER"}) {
			t.Fatalf("misconfigured MyGoIdentityProvider: %+v", p)
		}
	}
	if !foundProvider {
		t.Fatal("missing exported com.yuanzhe.kyokai.MyGoIdentityProvider")
	}
}

// TestRegisterHostBridgeNetaddr verifies that ConnectivityManager link JSON
// registered through RegisterHostBridge filters cellular and proxy TUN links
// while retaining clean Wi-Fi LAN endpoints.
func TestRegisterHostBridgeNetaddr(t *testing.T) {
	mock := &mockNetworkHost{
		nodeID: "e4a91c087b3d2f10",
		links: `[
			{"name":"wlan0","up":true,"has_hw_addr":true,"cidrs":["192.168.1.42/24"]},
			{"name":"rmnet_data0","up":true,"cellular":true,"cidrs":["100.64.5.9/32"]},
			{"name":"tun0","up":true,"point_to_point":true,"cidrs":["198.18.0.1/16"]}
		]`,
	}
	RegisterHostBridge(mock)
	t.Cleanup(func() { RegisterHostBridge(nil) })

	eps := netaddr.DetectLocalEndpoints(context.Background(), "47310", nil)
	if len(eps) != 1 || eps[0].Addr != "192.168.1.42:47310" || eps[0].Kind != netaddr.KindLAN {
		t.Fatalf("unexpected local endpoints from mock ConnectivityManager: %+v", eps)
	}
}
