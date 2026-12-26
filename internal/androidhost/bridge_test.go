package androidhost

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/androidbridge"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// TestLegacyBridgeAdmission exercises the existing zero-argument host through replacement.
func TestLegacyBridgeAdmission(t *testing.T) {
	first := &mockNetworkHost{}
	RegisterHostBridge(first)
	t.Cleanup(func() { RegisterHostBridge(nil) })
	old := bridgeOwner
	CloseBridge()
	CloseBridge()
	if _, err := old.dial(t.Context()); !errors.Is(err, bridge.ErrUnavailable) {
		t.Fatal(err)
	}
	WakeBridge()
	if _, err := old.dial(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	second := &mockNetworkHost{}
	RegisterHostBridge(second)
	CloseBridge()
	first.pushForeground(true)
	if _, err := bridgeOwner.dial(t.Context()); !errors.Is(err, bridge.ErrUnavailable) {
		t.Fatal(err)
	}
	second.pushForeground(true)
	if _, err := old.dial(t.Context()); !errors.Is(err, bridge.ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := bridgeOwner.dial(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// mockNetworkHost embeds Host to test RegisterHostBridge without Android JNI.
type mockNetworkHost struct {
	Host
	mu           sync.Mutex
	nodeID       string
	links        string
	onWatch      func(string)
	onForeground func(bool)
	closeCalls   int
}

func (m *mockNetworkHost) ResolveNodeID() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nodeID, nil
}
func (m *mockNetworkHost) OpenBridgeFD() (int, error) { return -1, os.ErrNotExist }
func (m *mockNetworkHost) CloseBridge() {
	m.mu.Lock()
	m.closeCalls++
	m.mu.Unlock()
}
func (m *mockNetworkHost) LinkSnapshotsJSON() string { return m.links }
func (m *mockNetworkHost) WatchNodeID(onChange func(string)) io.Closer {
	m.mu.Lock()
	m.onWatch = onChange
	m.mu.Unlock()
	return io.NopCloser(strings.NewReader(""))
}
func (m *mockNetworkHost) WatchForeground(onChange func(bool)) io.Closer {
	m.mu.Lock()
	m.onForeground = onChange
	m.mu.Unlock()
	return io.NopCloser(strings.NewReader(""))
}
func (m *mockNetworkHost) pushForeground(fg bool) {
	m.mu.Lock()
	cb := m.onForeground
	m.mu.Unlock()
	if cb != nil {
		cb(fg)
	}
}
func (m *mockNetworkHost) pushConverged(id string) {
	m.mu.Lock()
	m.nodeID = id
	cb := m.onWatch
	m.mu.Unlock()
	if cb != nil {
		cb(id)
	}
}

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
				Action   nameAttr `xml:"action"`
				Category nameAttr `xml:"category"`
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

	var hasIDQuery, hasBridgeQuery, hasLauncherQuery bool
	for _, qi := range manifest.Queries.Intents {
		switch qi.Action.Name {
		case "com.yuanzhe.mygo.action.IDENTITY_PROVIDER":
			hasIDQuery = true
		case "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE":
			hasBridgeQuery = true
		case "android.intent.action.MAIN":
			if qi.Category.Name == "android.intent.category.LAUNCHER" {
				hasLauncherQuery = true
			}
		}
	}
	if !hasIDQuery || !hasBridgeQuery || !hasLauncherQuery {
		t.Fatalf("missing required <queries><intent>: identity=%v bridge=%v launcher=%v", hasIDQuery, hasBridgeQuery, hasLauncherQuery)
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

	// Verify RefreshLocalNodeID bypasses stale caches and observes converged IDs.
	first, err := RefreshLocalNodeID()
	if err != nil || first.Hex() != "e4a91c087b3d2f10" {
		t.Fatalf("RefreshLocalNodeID initial = (%s, %v), want e4a91c087b3d2f10", first.Hex(), err)
	}
	mock.mu.Lock()
	mock.nodeID = "1122334455667788"
	mock.mu.Unlock()
	second, err := RefreshLocalNodeID()
	if err != nil || second.Hex() != "1122334455667788" {
		t.Fatalf("RefreshLocalNodeID converged = (%s, %v), want 1122334455667788", second.Hex(), err)
	}

	// Verify WatchNodeID push callback fans out via OnNodeIDConverged (both live
	// and buffered replay for late subscribers).
	gotCh := make(chan string, 1)
	unsub := OnNodeIDConverged(func(id string) {
		select {
		case gotCh <- id:
		default:
		}
	})
	defer unsub()
	mock.pushConverged("fedcba9876543210")
	select {
	case got := <-gotCh:
		if got != "fedcba9876543210" {
			t.Fatalf("OnNodeIDConverged live = %q, want fedcba9876543210", got)
		}
	case <-time.After(time.Second):
		t.Fatal("OnNodeIDConverged did not receive pushed NodeID")
	}

	lateCh := make(chan string, 1)
	unsubLate := OnNodeIDConverged(func(id string) {
		select {
		case lateCh <- id:
		default:
		}
	})
	defer unsubLate()
	select {
	case got := <-lateCh:
		if got != "fedcba9876543210" {
			t.Fatalf("OnNodeIDConverged replay = %q, want fedcba9876543210", got)
		}
	case <-time.After(time.Second):
		t.Fatal("OnNodeIDConverged did not replay buffered NodeID")
	}

	// Verify CloseBridge forwards to Host.CloseBridge and WatchForeground fans
	// out foreground/background transitions cleanly.
	CloseBridge()
	mock.mu.Lock()
	closes := mock.closeCalls
	mock.mu.Unlock()
	if closes != 1 {
		t.Fatalf("CloseBridge calls = %d, want 1", closes)
	}

	fgCh := make(chan bool, 2)
	unsubFg := OnForegroundChanged(func(fg bool) {
		fgCh <- fg
	})
	defer unsubFg()
	mock.pushForeground(false)
	select {
	case fg := <-fgCh:
		if fg {
			t.Fatal("expected foreground=false")
		}
	case <-time.After(time.Second):
		t.Fatal("OnForegroundChanged did not receive false")
	}
	if IsForeground() {
		t.Fatal("IsForeground() = true after background transition, want false")
	}
	mock.pushForeground(true)
	select {
	case fg := <-fgCh:
		if !fg {
			t.Fatal("expected foreground=true")
		}
	case <-time.After(time.Second):
		t.Fatal("OnForegroundChanged did not receive true")
	}
}

// TestAndroidAllowlistAndBidirectionalConsensus verifies that Kyokai's Kotlin
// MyGoCertAllowlist embeds all verified official release APK SHA-256 certificate
// fingerprints in its init block, and MyGoIdentityProvider implements dual
// sibling discovery plus bidirectional Earliest-Timestamp-Wins convergence bound
// strictly to this app's own Settings.Secure.ANDROID_ID.
func TestAndroidAllowlistAndBidirectionalConsensus(t *testing.T) {
	allowRaw, err := os.ReadFile("kotlin/src/main/kotlin/com/yuanzhe/kyokai/MyGoCertAllowlist.kt")
	if err != nil {
		t.Fatal(err)
	}
	allow := string(allowRaw)
	wantFingerprints := androidbridge.DefaultOfficialCertFingerprints()
	if len(wantFingerprints) != 4 {
		t.Fatalf("expected 4 official fingerprints from MyGo-Network, got %d", len(wantFingerprints))
	}
	for _, fp := range wantFingerprints {
		if !strings.Contains(allow, fp) {
			t.Errorf("MyGoCertAllowlist.kt missing official fingerprint %s", fp)
		}
	}
	if !strings.Contains(allow, "init {") || !strings.Contains(allow, "registerOfficialFingerprints(*DEFAULT_OFFICIAL_SHA256)") {
		t.Fatal("MyGoCertAllowlist.kt missing init pre-registration of DEFAULT_OFFICIAL_SHA256")
	}

	provRaw, err := os.ReadFile("kotlin/src/main/kotlin/com/yuanzhe/kyokai/MyGoIdentityProvider.kt")
	if err != nil {
		t.Fatal(err)
	}
	prov := string(provRaw)
	for _, needle := range []string{
		"queryIntentContentProviders",
		"getInstalledPackages",
		"GET_PROVIDERS",
		"AUTHORITY_SUFFIX",
		"caller_node_id",
		"caller_created_at_ms",
		"MAX_FUTURE_SKEW_MS",
		"Binder.clearCallingIdentity()",
		"handleGetNodeIdCall",
		"selfAndroidId = aid",
		"onConverged",
		"MIN_RECONCILE_INTERVAL_MS",
		"cachedRecord",
		"invalidateCache",
	} {
		if !strings.Contains(prov, needle) {
			t.Errorf("MyGoIdentityProvider.kt missing required consensus symbol %q", needle)
		}
	}

	clientRaw, err := os.ReadFile("kotlin/src/main/kotlin/com/yuanzhe/kyokai/MyGoBridgeClient.kt")
	if err != nil {
		t.Fatal(err)
	}
	clientKt := string(clientRaw)
	for _, needle := range []string{
		"fun attachLifecycle(",
		"fun wake()",
		"fun close()",
		"isHubInstalled(",
		"DEFAULT_IDLE_UNBIND_DELAY_MS",
	} {
		if !strings.Contains(clientKt, needle) {
			t.Errorf("MyGoBridgeClient.kt missing required v0.2.1 lifecycle symbol %q", needle)
		}
	}

	hostRaw, err := os.ReadFile("kotlin/src/main/kotlin/com/github/yuanzhe_99/kyokai/internal/androidhost/Androidhost.kt")
	if err != nil {
		t.Fatal(err)
	}
	hostKt := string(hostRaw)
	for _, needle := range []string{
		"MyGoIdentityConsensus.onConverged",
		"override fun watchNodeID(",
		"override fun closeBridge()",
		"override fun watchForeground(",
		"BridgeHolder.close()",
		"autoIdleUnbind = false",
		"onActivityResumed",
	} {
		if !strings.Contains(hostKt, needle) {
			t.Errorf("Androidhost.kt missing live NodeID/Bridge lifecycle wiring %q", needle)
		}
	}
}
