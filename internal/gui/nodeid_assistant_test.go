package gui

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// saveAuditShot writes tt's rendered image to KYOKAI_SCREENSHOT_OUT when set.
func saveAuditShot(t *testing.T, tt *ui.Tester, filename string) {
	t.Helper()
	dir := os.Getenv("KYOKAI_SCREENSHOT_OUT")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir screenshot dir: %v", err)
	}
	out := filepath.Join(dir, filename)
	f, err := os.Create(out)
	if err != nil {
		t.Fatalf("create %s: %v", out, err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatalf("encode %s: %v", out, err)
	}
}

// assistantRecordEngine records localapi requests and echoes updated
// AssistantStatus snapshots for interactive network.assistant switch tests.
type assistantRecordEngine struct {
	*recordEngine
	useApp    bool
	keepLeg   bool
	connected bool
}

// Handle answers network.assistant requests with the mutated AssistantStatus.
func (e *assistantRecordEngine) Handle(ctx context.Context, req localapi.Request) localapi.Response {
	resp := e.recordEngine.Handle(ctx, req)
	if req.Type == localapi.RequestNetworkAssistant && req.Assistant != nil {
		if req.Assistant.UseAppAssistant != nil {
			e.useApp = *req.Assistant.UseAppAssistant
		}
		if req.Assistant.KeepLegacyHostBroadcast != nil {
			e.keepLeg = *req.Assistant.KeepLegacyHostBroadcast
		}
		resp.Assistant = &localapi.AssistantStatus{
			Enabled:                 e.useApp,
			KeepLegacyHostBroadcast: e.keepLeg,
			Connected:               e.useApp && e.connected,
		}
	}
	return resp
}

// demoUnifiedApp configures a realistic desktop App with a unified 4x4 NodeID,
// Settings-only 9-digit legacy ID, an active EasyTier MyGo App Network
// Assistant sharing EasyTier + Tailscale networks, and Kyokai's own networks.
func demoUnifiedApp(t *testing.T) *App {
	t.Helper()
	a := demoApp(t)
	a.syncLater = true
	a.keys.loaded = true
	a.access.loaded = true
	a.prefs.NavLayout = "top"
	a.status.DeviceID = "e4a91c087b3d2f10"
	a.status.NodeID = "e4a91c087b3d2f10"
	a.status.LegacyDeviceID = "482916735"
	a.status.About = localapi.About{Name: "Studio Workstation", Maker: "Apple", Model: "Mac14,13", OS: "macos"}
	a.status.Assistant = &localapi.AssistantStatus{
		Enabled:                 true,
		KeepLegacyHostBroadcast: true,
		Connected:               true,
		HubNodeID:               "e4a91c087b3d2f10",
		Dataplane:               "tun",
		NetworkMode:             "fusion",
		CallerRouted:            true,
		ServiceRegistered:       true,
		SharedNetworks: []localapi.AssistantNetwork{
			{ID: "et-home", Kind: "easytier", Name: "Home Mesh", Connected: true, SelfIPv4: "10.126.126.8", PeerCount: 4},
			{ID: "ts-work", Kind: "tailscale", Name: "Office Tailnet", Connected: true, SelfIPv4: "100.88.12.5", PeerCount: 6},
		},
		Peers: []localapi.AssistantPeer{
			{NodeID: "99aabbccddeeff11", DisplayName: "Build Server", NetworkKinds: []string{"tailscale"}, RTTMS: 7, HasKyokai: true},
		},
	}
	a.status.Network = localapi.NetworkStatus{
		NetworkNode: localapi.NetworkNode{
			State: "online",
			Devices: []localapi.NetworkDevice{
				{DeviceID: "a1b2c3d4e5f60718", Path: "direct", LatencyMS: 6, Source: "assistant", NetworkKind: "tailscale"},
				{DeviceID: "657365333", Path: "relay", LatencyMS: 42, Source: "kyokai"},
			},
		},
		Networks: []localapi.NetworkState{
			{
				ID: "p-home", Label: "Home Mesh", Joined: true,
				DelegatedToAssistant:      true,
				MatchedAssistantNetworkID: "et-home",
				NetworkNode:               localapi.NetworkNode{State: "paused"},
			},
			{
				ID: "p-studio", Label: "Studio Compat", Joined: true,
				LegacyBroadcastActive:     true,
				MatchedAssistantNetworkID: "et-home",
				NetworkNode:               localapi.NetworkNode{State: "online", Address: "10.126.126.8", NAT: "open", ListenPort: 47311},
			},
			{
				ID: "p-lab", Label: "Lab Standalone", Joined: true,
				NetworkNode: localapi.NetworkNode{State: "online", Address: "10.144.0.9", NAT: "full-cone", ListenPort: 47312},
			},
		},
	}
	a.net = netState{
		loaded:              true,
		refreshAsked:        true,
		assistantLoaded:     true,
		useAppAssistant:     true,
		keepLegacyBroadcast: true,
		direct:              true,
		transport:           "auto",
		udpFEC:              "auto",
		coresAsked:          true,
		profiles: []localapi.NetworkProfile{
			{
				ID: "p-home", Label: "Home Mesh", Name: "home-mesh",
				Servers: []string{"tcp://public.easytier.cn:11010"}, HasSecret: true, Joined: true,
				DelegatedToAssistant: true, MatchedAssistantNetworkID: "et-home",
			},
			{
				ID: "p-studio", Label: "Studio Compat", Name: "studio-compat",
				Servers: []string{"tcp://studio.example.org:11010"}, HasSecret: true, Joined: true,
				LegacyBroadcastActive: true, MatchedAssistantNetworkID: "et-home",
			},
			{
				ID: "p-lab", Label: "Lab Standalone", Name: "lab-net",
				Servers: []string{"wss://lab.example.org/et"}, HasSecret: true, Joined: true,
			},
		},
	}
	a.status.Recent = []localapi.RecentDevice{
		{
			DeviceID: "a1b2c3d4e5f60718", LegacyID: "213559601", Last: 1797400000,
			Features: []string{"key-login", "tunnel", "status", "input-sync"},
			Saved:    localapi.Saved{Key: true, SSH: true},
			About:    localapi.About{Name: "Studio Mac", Maker: "Apple", Model: "Mac14,13", OS: "macos"},
		},
		{
			// Un-upgraded Kyokai <= v1.5.4 peer still using its 9-digit legacy ID.
			DeviceID: "657365333", Last: 1797300000,
			Features: []string{"tunnel"},
			Saved:    localapi.Saved{Password: true},
			About:    localapi.About{Name: "Legacy 1.5 PC", Maker: "Dell", OS: "windows"},
		},
	}
	a.status.Requests = []localapi.HostRequest{
		{
			ID: 11, DeviceID: "778899aabbccdde0", Known: true, Password: true,
			Want:  []string{localapi.PermViewScreen, localapi.PermControlInput},
			About: localapi.About{Name: "ThinkPad X1", Maker: "LENOVO", OS: "windows"},
		},
	}
	return a
}

// TestUnifiedNodeIDMainViewsAndSettingsOnlyLegacyID verifies that Home, Tray,
// device cards, and incoming prompts display only the unified 4x4 NodeID (never
// this device's 9-digit legacy ID), while un-upgraded 1.5 peers still format
// as 3x3 and Settings › Security & privacy shows the Compatibility legacy ID.
func TestUnifiedNodeIDMainViewsAndSettingsOnlyLegacyID(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })

		// 1. Desktop Home view.
		a := demoUnifiedApp(t)
		ttHome := ui.NewTester(a.MainView, 1280, 860)
		settleFrames(ttHome)

		for _, want := range []string{
			"e4a9 1c08 7b3d 2f10",
			"a1b2 c3d4 e5f6 0718",
			"7788 99aa bbcc dde0",
			"657 365 333",
			L.RouteAssistantTailscale(),
		} {
			if !ttHome.HasText(want) {
				t.Errorf("Desktop Home (%s) missing %q (texts: %q)", lang, want, ttHome.Texts())
			}
		}
		if ttHome.HasText("482 916 735") || ttHome.HasText("482916735") {
			t.Errorf("Desktop Home (%s) leaked this device's 9-digit legacy ID!", lang)
		}
		if lang == "zh-Hans" {
			saveAuditShot(t, ttHome, "desktop-home-nodeid.png")
		}
		ttHome.Close()

		// 2. Desktop Tray Quick Panel: 4x4 NodeID only, never legacy ID.
		ttTray := ui.NewTester(a.trayPanelView, trayPanelW, 500)
		ttTray.Frame()
		if !ttTray.HasText("e4a9 1c08 7b3d 2f10") {
			t.Errorf("Tray Quick Panel (%s) missing 4x4 NodeID", lang)
		}
		if ttTray.HasText("482 916 735") || ttTray.HasText("482916735") {
			t.Errorf("Tray Quick Panel (%s) leaked this device's 9-digit legacy ID!", lang)
		}
		ttTray.Close()

		// 3. Desktop Settings › Security & privacy: shows BOTH 4x4 NodeID and
		// Settings-only Legacy 1.5 Device ID with Copy + concise hint.
		aSet := demoUnifiedApp(t)
		aSet.status.Requests = nil
		aSet.openSettings(pageSecurity)
		ttSet := ui.NewTester(aSet.MainView, 1280, 860)
		settleFrames(ttSet)
		for _, want := range []string{
			"e4a9 1c08 7b3d 2f10",
			L.IdentityLegacyID(),
			L.IdentityLegacyIDAbout(),
			"482 916 735",
		} {
			if !ttSet.HasText(want) {
				t.Errorf("Desktop Settings Security (%s) missing %q", lang, want)
			}
		}
		if lang == "zh-Hans" {
			saveAuditShot(t, ttSet, "desktop-settings-legacy-id.png")
		}
		ttSet.Close()
	}
}

// TestPrefsInPlacePromotedIDMigration verifies that receiving Status.PromotedIDs
// atomically migrates Viewers (including display profile defaults),
// ServiceViewers, Aliases, Uses, Terminals, KeyboardOS, and MobileRecentTargets
// from old 9-digit IDs to new 16-hex NodeIDs, merges conflicts cleanly,
// persists gui.json, and is idempotent.
func TestPrefsInPlacePromotedIDMigration(t *testing.T) {
	const oldID = "657365333"
	const newID = "a1b2c3d4e5f60718"

	dir := t.TempDir()
	a := New("", dir, filepath.Join(dir, "e.sock"))
	a.syncLater = true
	a.connected = true
	a.prefs = Prefs{
		SchemaVersion: currentPrefsSchema,
		Aliases: map[string]string{
			oldID: "Studio Mac",
		},
		Viewers: map[string]ViewerPrefs{
			oldID: {
				Codec: "hevc", Size: "1440", Volume: 80, DynamicResize: true,
				Profile: "prof-dual", Displays: []DisplayRef{{W: 2560, H: 1440}},
			},
			// Partial pre-existing entry under newID tests clean conflict merge.
			newID: {Codec: "av1"},
		},
		ServiceViewers: map[string]ServiceViewerPrefs{
			oldID + ":rdp": {DisplayMode: "dynamic", Scale: 150, ShowHUD: true},
			oldID + ":vnc": {Quality: "high", MaxFPS: 60},
			newID + ":rdp": {Resolution: "2560x1440"},
		},
		Uses: map[string]map[string]int{
			oldID: {"ssh": 4, "rdp": 2},
			newID: {"ssh": 1, "vnc": 3},
		},
		Terminals: map[string]TermLook{
			oldID: {Dark: "Dracula", Font: "JetBrains Mono", Size: 15},
			newID: {Light: "GitHub Light"},
		},
		KeyboardOS: map[string]string{
			oldID + ":desktop": "macos",
		},
		MobileRecentTargets: []string{"657 365 333", "192.168.1.20", "a1b2 c3d4 e5f6 0718"},
	}
	if err := savePrefs(dir, a.prefs); err != nil {
		t.Fatalf("seed gui.json: %v", err)
	}

	st := &localapi.Status{
		Version:     "1.6.0",
		ABI:         11,
		DeviceID:    "e4a91c087b3d2f10",
		PromotedIDs: map[string]string{oldID: newID},
	}
	a.acceptStatus(context.Background(), st)
	if err := a.writePrefs(); err != nil {
		t.Fatalf("writePrefs: %v", err)
	}

	reloaded := loadPrefs(dir)
	if _, exists := reloaded.Aliases[oldID]; exists {
		t.Fatalf("old alias key %q still present after promotion", oldID)
	}
	if reloaded.Aliases[newID] != "Studio Mac" {
		t.Fatalf("promoted alias = %q, want %q", reloaded.Aliases[newID], "Studio Mac")
	}
	if _, exists := reloaded.Viewers[oldID]; exists {
		t.Fatalf("old viewer key %q still present after promotion", oldID)
	}
	vp := reloaded.Viewers[newID]
	if vp.Codec != "av1" || vp.Size != "1440" || vp.Profile != "prof-dual" || !vp.DynamicResize || len(vp.Displays) != 1 {
		t.Fatalf("merged ViewerPrefs mismatch: %+v", vp)
	}
	if _, exists := reloaded.ServiceViewers[oldID+":rdp"]; exists {
		t.Fatalf("old service viewer key still present")
	}
	rdp := reloaded.ServiceViewers[newID+":rdp"]
	if rdp.Resolution != "2560x1440" || rdp.DisplayMode != "dynamic" || rdp.Scale != 150 || !rdp.ShowHUD {
		t.Fatalf("merged RDP ServiceViewerPrefs mismatch: %+v", rdp)
	}
	if vnc := reloaded.ServiceViewers[newID+":vnc"]; vnc.Quality != "high" || vnc.MaxFPS != 60 {
		t.Fatalf("promoted VNC ServiceViewerPrefs mismatch: %+v", vnc)
	}
	if _, exists := reloaded.Uses[oldID]; exists {
		t.Fatalf("old Uses key still present")
	}
	if u := reloaded.Uses[newID]; u["ssh"] != 5 || u["rdp"] != 2 || u["vnc"] != 3 {
		t.Fatalf("merged Uses mismatch: %+v", u)
	}
	if _, exists := reloaded.Terminals[oldID]; exists {
		t.Fatalf("old Terminals key still present")
	}
	if tm := reloaded.Terminals[newID]; tm.Light != "GitHub Light" || tm.Dark != "Dracula" || tm.Font != "JetBrains Mono" || tm.Size != 15 {
		t.Fatalf("merged Terminals mismatch: %+v", tm)
	}
	if _, exists := reloaded.KeyboardOS[oldID+":desktop"]; exists {
		t.Fatalf("old KeyboardOS key still present")
	}
	if reloaded.KeyboardOS[newID+":desktop"] != "macos" {
		t.Fatalf("promoted KeyboardOS = %q, want macos", reloaded.KeyboardOS[newID+":desktop"])
	}
	if len(reloaded.MobileRecentTargets) != 2 || reloaded.MobileRecentTargets[0] != "a1b2 c3d4 e5f6 0718" || reloaded.MobileRecentTargets[1] != "192.168.1.20" {
		t.Fatalf("promoted MobileRecentTargets = %v", reloaded.MobileRecentTargets)
	}

	// Idempotency: a second pass reports changed=false.
	if migratePromotedIDs(&reloaded, st.PromotedIDs) {
		t.Fatal("second migratePromotedIDs pass unexpectedly reported changed=true")
	}
}

// TestDesktopNetworkAssistantAndDelegation verifies the Desktop Network view
// showing "Connect via EasyTier MyGo App Network Assistant" alongside Kyokai's
// own EasyTier profiles (with Managed by EasyTier MyGo & Legacy 1.5 broadcast
// badges), non-error Not-detected copy, route labels, and interactive switches.
func TestDesktopNetworkAssistantAndDelegation(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })

		// 1. Connected Assistant + delegated & legacy-broadcast Kyokai profiles.
		a := demoUnifiedApp(t)
		a.status.Requests = nil
		a.openSettings(pageNetwork)
		tt := ui.NewTester(a.MainView, 1280, 1080)
		settleFrames(tt)

		for _, want := range []string{
			L.AssistantTitle(),
			L.AssistantStatusConnected(2),
			"Home Mesh",
			"Office Tailnet",
			L.NetworkLegacyBroadcast(),
			L.NetworkOwnTitle(),
			L.NetworkDelegatedBadge(),
			L.NetworkLegacyBroadcastBadge(),
		} {
			if !tt.HasText(want) {
				t.Errorf("Desktop Network (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}
		if lang == "zh-Hans" {
			saveAuditShot(t, tt, "desktop-network-assistant.png")
		}
		tt.Close()

		// 2. Assistant not detected: clean non-error state.
		aOff := demoUnifiedApp(t)
		aOff.status.Assistant = &localapi.AssistantStatus{
			Enabled:                 true,
			KeepLegacyHostBroadcast: true,
			Connected:               false,
		}
		aOff.openSettings(pageNetwork)
		ttOff := ui.NewTester(aOff.MainView, 1280, 900)
		settleFrames(ttOff)
		if !ttOff.HasText(L.AssistantStatusNotDetected()) || !ttOff.HasText(L.AssistantNotDetectedHint()) {
			t.Errorf("Desktop Network not-detected (%s) missing clean status copy", lang)
		}
		ttOff.Close()
	}

	// 3. Interactive switches send RequestNetworkAssistant to the localapi engine.
	i18n.SetLocaleFunc(func() string { return "en" })
	sockDir, err := os.MkdirTemp("", "ky-as")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "e.sock")
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: sock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := &assistantRecordEngine{recordEngine: &recordEngine{}, useApp: true, keepLeg: true, connected: true}
	go localapi.ServeWith(ctx, ln, eng, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})

	a := demoUnifiedApp(t)
	// No window is mounted for this engine-command round-trip: leave signals nil
	// so worker-thread replies never touch MyGo's reactive graph under -race.
	a.sigsOnce.Do(func() {})
	a.socket = sock
	a.setUseAppAssistant(false)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if req, ok := eng.last(localapi.RequestNetworkAssistant); ok && req.Assistant != nil && req.Assistant.UseAppAssistant != nil && !*req.Assistant.UseAppAssistant && !a.isBusy("assistant") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if req, ok := eng.last(localapi.RequestNetworkAssistant); !ok || req.Assistant == nil || req.Assistant.UseAppAssistant == nil || *req.Assistant.UseAppAssistant {
		t.Fatalf("network.assistant UseAppAssistant=false not sent: ok=%v req=%+v", ok, req.Assistant)
	}

	a.setKeepLegacyBroadcast(false)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if req, ok := eng.last(localapi.RequestNetworkAssistant); ok && req.Assistant != nil && req.Assistant.KeepLegacyHostBroadcast != nil && !*req.Assistant.KeepLegacyHostBroadcast && !a.isBusy("assistant") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if req, ok := eng.last(localapi.RequestNetworkAssistant); !ok || req.Assistant == nil || req.Assistant.KeepLegacyHostBroadcast == nil || *req.Assistant.KeepLegacyHostBroadcast {
		t.Fatalf("network.assistant KeepLegacyHostBroadcast=false not sent: ok=%v req=%+v", ok, req.Assistant)
	}

	// 4. Route & session path badges distinguish EasyTier MyGo (EasyTier / Tailscale).
	tsRoute := routeText(routeView{source: "assistant", networkKind: "tailscale", answers: true, direct: true, rttMS: 8})
	if !strings.Contains(tsRoute, L.RouteAssistantTailscale()) || !strings.Contains(tsRoute, "8 ms") {
		t.Fatalf("Tailscale assistant routeText = %q", tsRoute)
	}
	etRoute := routeText(routeView{source: "assistant", networkKind: "easytier", answers: true, direct: true, rttMS: 12})
	if !strings.Contains(etRoute, L.RouteAssistantEasyTier()) || !strings.Contains(etRoute, "12 ms") {
		t.Fatalf("EasyTier assistant routeText = %q", etRoute)
	}
	pv := viewPath(bar{
		start:     videoStart{Codec: "hevc", Width: 1920, Height: 1080},
		host:      hostStats{DelayMS: 9, FPS: 60},
		routeKind: "assistant-tailscale",
		connected: true,
		pq:        true,
	}, false)
	if !strings.Contains(pv.tip, L.RouteAssistantTailscale()) {
		t.Fatalf("viewer path tooltip missing EasyTier MyGo (Tailscale): %q", pv.tip)
	}
}

// TestAndroidPhoneNetworkAssistantAndCoexistence verifies the Android Material 3
// Network view ("Connect via EasyTier MyGo App Network Assistant" with Android
// non-VPN coexistence mode + shared EasyTier & Tailscale networks + delegated
// Kyokai profile badge) and the Android Devices view (4x4 NodeID only).
func TestAndroidPhoneNetworkAssistantAndCoexistence(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })

		a := demoUnifiedApp(t)
		a.initMobile()
		a.status.Assistant.Dataplane = "android_userspace"
		a.status.Assistant.AndroidNoVPNCoexistence = true
		a.status.Assistant.CallerRouted = false
		a.status.Assistant.KeepLegacyHostBroadcast = false
		// Android is controller-only: show one delegated profile + one standalone profile.
		a.status.Network.Networks = []localapi.NetworkState{
			a.status.Network.Networks[0],
			a.status.Network.Networks[2],
		}
		a.net.profiles = []localapi.NetworkProfile{
			a.net.profiles[0],
			a.net.profiles[2],
		}

		// 1. Android Phone Settings › Networks (connected + No-system-VPN coexistence).
		a.mobile.navTab = 2
		a.mobile.settingsPage = mobSetNetworks
		a.mobile.settingsOpen = true
		a.mobile.bump()

		tt := ui.NewTester(a.MobileView, 390, 844)
		settleFrames(tt)
		for _, want := range []string{
			L.AssistantTitle(),
			L.AssistantStatusConnected(2),
			L.AssistantAndroidNoVPN(),
			"Home Mesh",
			"Office Tailnet",
			L.NetworkOwnTitle(),
			L.NetworkDelegatedBadge(),
		} {
			if !tt.HasText(want) {
				t.Errorf("Android Network (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}
		if lang == "zh-Hans" {
			saveAuditShot(t, tt, "android-phone-network-assistant.png")
		}
		tt.Close()

		// 2. Android Phone Settings › Networks (not detected, non-error copy).
		aOff := demoUnifiedApp(t)
		aOff.initMobile()
		aOff.status.Assistant = &localapi.AssistantStatus{Enabled: true, Connected: false}
		aOff.mobile.navTab = 2
		aOff.mobile.settingsPage = mobSetNetworks
		aOff.mobile.settingsOpen = true
		aOff.mobile.bump()

		ttOff := ui.NewTester(aOff.MobileView, 390, 844)
		settleFrames(ttOff)
		if !ttOff.HasText(L.AssistantStatusNotDetected()) || !ttOff.HasText(L.AssistantNotDetectedHint()) {
			t.Errorf("Android Network not-detected (%s) missing clean copy", lang)
		}
		ttOff.Close()

		// 3. Android Devices view: unified 4x4 NodeID only, never legacy 9-digit ID.
		aDev := demoUnifiedApp(t)
		aDev.initMobile()
		aDev.mobile.navTab = 0
		aDev.mobile.bump()

		ttDev := ui.NewTester(aDev.MobileView, 390, 844)
		settleFrames(ttDev)
		if !ttDev.HasText(L.MobileThisDevice("e4a9 1c08 7b3d 2f10")) {
			t.Errorf("Android Devices (%s) missing 4x4 NodeID", lang)
		}
		if ttDev.HasText("482 916 735") || ttDev.HasText("482916735") {
			t.Errorf("Android Devices (%s) leaked 9-digit legacy ID!", lang)
		}
		ttDev.Close()
	}
}

// TestSplitRouteSelectorDesktopAndAndroid verifies that EasyTier MyGo and
// Kyokai Network appear as independent parallel route choices alongside Auto
// and manual addresses across Desktop routesCard/routeMenu and Android Device
// Detail Paths, including delegated built-in profiles, legacy "network"
// preference compatibility, and routesCard header labeling.
func TestSplitRouteSelectorDesktopAndAndroid(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	const devID = "a1b2c3d4e5f60718"
	ms := func(v int) *int { return &v }

	// 1. Unit-level verification of deviceRouteContext, routeViews, routeChosenLabel, and routePreferMatches.
	i18n.SetLocaleFunc(func() string { return "en" })
	st := &localapi.Status{
		DeviceID: "e4a91c087b3d2f10",
		Assistant: &localapi.AssistantStatus{
			Enabled:   true,
			Connected: true,
			Peers: []localapi.AssistantPeer{
				{NodeID: devID, DisplayName: "Studio Mac", NetworkKinds: []string{"tailscale"}, RTTMS: 6, HasKyokai: true},
			},
		},
		Network: localapi.NetworkStatus{
			NetworkNode: localapi.NetworkNode{
				State: "online",
				Devices: []localapi.NetworkDevice{
					{
						DeviceID:      devID,
						Path:          "direct",
						LatencyMS:     6,
						Source:        "assistant",
						NetworkKind:   "tailscale",
						KyokaiPath:    &localapi.ChannelPath{Path: "relay", LatencyMS: 42},
						AssistantPath: &localapi.ChannelPath{Path: "direct", LatencyMS: 6, NetworkKind: "tailscale"},
					},
				},
			},
			Networks: []localapi.NetworkState{
				{
					ID: "p-lab", Label: "Lab", Joined: true,
					NetworkNode: localapi.NetworkNode{
						State:   "online",
						Devices: []localapi.NetworkDevice{{DeviceID: devID, Path: "relay", LatencyMS: 42}},
					},
				},
			},
		},
	}
	row := deviceRow{
		id:             devID,
		prefer:         preferNetwork, // legacy preference must match Kyokai Network
		netRoute:       localapi.RouteStats{LastOK: 1700000100, KBPS: 12000, Fails: 2},
		assistantRoute: localapi.RouteStats{LastOK: 1700000200, KBPS: 25000, Fails: 0},
		routes: []localapi.Route{
			{Address: "192.168.1.20", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(2)}},
		},
	}
	row.routes[0].Probe.At = time.Now().UnixMilli()
	rc := deviceRouteContext(st, row)
	views := routeViews(row, rc)
	if len(views) != 3 {
		t.Fatalf("expected 3 parallel routes (assistant, kyokai, manual), got %d: %+v", len(views), views)
	}
	if views[0].prefer != preferAssistant || views[0].answers || views[0].rttMS >= 0 || views[0].networkKind != "tailscale" || views[0].stats.KBPS != 25000 || views[0].stats.Fails != 0 {
		t.Fatalf("unexpected Assistant routeView: %+v", views[0])
	}
	if views[1].prefer != preferNetwork || !views[1].answers || views[1].rttMS != 42 || views[1].direct || views[1].stats.KBPS != 12000 || views[1].stats.Fails != 2 {
		t.Fatalf("unexpected Kyokai Network routeView: %+v", views[1])
	}
	if views[2].prefer != "192.168.1.20" || !views[2].answers || views[2].rttMS != 2 {
		t.Fatalf("unexpected manual routeView: %+v", views[2])
	}
	if routePreferMatches(preferNetwork, views[0]) || !routePreferMatches(preferNetwork, views[1]) {
		t.Fatalf("legacy prefer=%q must check Kyokai Network only", preferNetwork)
	}
	if routeChosenLabel("") != L.RouteAuto() ||
		routeChosenLabel(preferAssistant) != L.RouteAssistant() ||
		routeChosenLabel(preferKyokai) != L.RouteNetwork() ||
		routeChosenLabel(preferNetwork) != L.RouteNetwork() ||
		routeChosenLabel("192.168.1.20") != "192.168.1.20" {
		t.Fatalf("routeChosenLabel mismatch: assistant=%q kyokai=%q legacy=%q",
			routeChosenLabel(preferAssistant), routeChosenLabel(preferKyokai), routeChosenLabel(preferNetwork))
	}

	// Delegated built-in Kyokai profiles: Kyokai Network row shows managed-by-EasyTier-MyGo note.
	delegatedSt := &localapi.Status{
		DeviceID: "e4a91c087b3d2f10",
		Assistant: &localapi.AssistantStatus{
			Enabled:   true,
			Connected: true,
			Peers: []localapi.AssistantPeer{
				{NodeID: devID, NetworkKinds: []string{"easytier"}, RTTMS: 11, HasKyokai: true},
			},
		},
		Network: localapi.NetworkStatus{
			Networks: []localapi.NetworkState{
				{ID: "p-home", Label: "Home", Joined: true, DelegatedToAssistant: true, NetworkNode: localapi.NetworkNode{State: "paused"}},
			},
		},
	}
	delViews := routeViews(deviceRow{id: devID}, deviceRouteContext(delegatedSt, deviceRow{id: devID}))
	if len(delViews) != 2 || !delViews[1].delegated || !strings.Contains(routeOptionLabel(delViews[1]), L.RouteDelegated()) {
		t.Fatalf("expected delegated Kyokai Network option, got %+v (%q)", delViews, routeOptionLabel(delViews[1]))
	}

	// 2. Desktop routesCard rendering across zh-Hans and en: header button shows
	// EasyTier MyGo when prefer == "assistant" and both channels appear in parallel.
	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })
		a := demoUnifiedApp(t)
		a.status.Requests = nil
		a.status.Recent[0].Prefer = preferAssistant
		a.status.Recent[0].Routes = []localapi.Route{
			{Address: "192.168.1.20", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(3)}},
		}
		a.status.Recent[0].Routes[0].Probe.At = time.Now().UnixMilli()
		a.status.Network.Devices[0].KyokaiPath = &localapi.ChannelPath{Path: "direct", LatencyMS: 18}
		a.status.Network.Devices[0].AssistantPath = &localapi.ChannelPath{Path: "direct", LatencyMS: 6, NetworkKind: "tailscale"}
		a.routesEdit = routesForm{device: devID}

		tt := ui.NewTester(a.MainView, 1280, 960)
		settleFrames(tt)
		for _, want := range []string{
			L.RouteChosen(L.RouteAssistant()),
			L.RouteAssistantTailscale(),
			L.RouteNetwork() + " · " + L.PathDirect() + " · 18 ms",
			"192.168.1.20 · 3 ms",
		} {
			if !tt.HasText(want) {
				t.Errorf("Desktop routesCard (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}
		if tt.HasText(L.RouteChosen(L.RouteNetwork())) {
			t.Errorf("Desktop routesCard (%s) wrongly displayed Kyokai Network in header when prefer=assistant", lang)
		}
		tt.Close()
	}

	// 3. Android Device Detail Routes card: renders Auto, EasyTier MyGo,
	// Kyokai Network (live and delegated), and manual address in parallel, and
	// tapping EasyTier MyGo vs Kyokai Network sends distinct routes.set preferences.
	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })
		sockDir, err := os.MkdirTemp("", "ky-rt")
		if err != nil {
			t.Fatal(err)
		}
		sock := filepath.Join(sockDir, "e.sock")
		ln, err := localapi.ListenWith(localapi.ListenOptions{Path: sock})
		if err != nil {
			_ = os.RemoveAll(sockDir)
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		eng := &recordEngine{}
		go localapi.ServeWith(ctx, ln, eng, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})

		a := demoUnifiedApp(t)
		a.socket = sock
		a.initMobile()
		a.status.Recent[0].Prefer = ""
		a.status.Recent[0].Routes = []localapi.Route{
			{Address: "192.168.1.20", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(4)}},
		}
		// Only a matching delegated endpoint can serve a forced network choice.
		a.status.Assistant.SharedNetworks[0].Devices = []localapi.NetworkDevice{{DeviceID: devID, Source: "assistant"}}
		a.status.Network.Networks = []localapi.NetworkState{
			{ID: "p-home", Label: "Home Mesh", Joined: true, DelegatedToAssistant: true, MatchedAssistantNetworkID: "et-home", NetworkNode: localapi.NetworkNode{State: "paused"}},
		}
		a.mobile.navTab = 0
		a.mobile.selectedDev = devID
		a.mobile.bump()

		tt := ui.NewTester(a.MobileView, 390, 960)
		settleFrames(tt)
		for _, want := range []string{
			L.MobileRouteAuto(),
			L.RouteAssistantTailscale(),
			L.RouteNetwork(),
			L.RouteDelegated(),
			"192.168.1.20",
		} {
			if !tt.HasText(want) {
				t.Errorf("Android Device Detail Routes (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}

		// Tap EasyTier MyGo -> sends prefer="assistant".
		if err := tt.Click(L.RouteAssistantTailscale()); err != nil {
			t.Errorf("Android (%s) click assistant route: %v", lang, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if req, ok := eng.last(localapi.RequestRoutesSet); ok && req.Routes != nil && req.Routes.Prefer != nil && *req.Routes.Prefer == preferAssistant {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if req, ok := eng.last(localapi.RequestRoutesSet); !ok || req.Routes == nil || req.Routes.Prefer == nil || *req.Routes.Prefer != preferAssistant {
			t.Errorf("Android (%s) tapping EasyTier MyGo did not send prefer=%q: ok=%v req=%+v", lang, preferAssistant, ok, req.Routes)
		}

		// Tap Kyokai Network -> sends prefer="kyokai".
		if err := tt.Click(L.RouteNetwork()); err != nil {
			t.Errorf("Android (%s) click kyokai route: %v", lang, err)
		}
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if req, ok := eng.last(localapi.RequestRoutesSet); ok && req.Routes != nil && req.Routes.Prefer != nil && *req.Routes.Prefer == preferKyokai {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if req, ok := eng.last(localapi.RequestRoutesSet); !ok || req.Routes == nil || req.Routes.Prefer == nil || *req.Routes.Prefer != preferKyokai {
			t.Errorf("Android (%s) tapping Kyokai Network did not send prefer=%q: ok=%v req=%+v", lang, preferKyokai, ok, req.Routes)
		}

		tt.Close()
		cancel()
		_ = ln.Close()
		_ = os.RemoveAll(sockDir)
	}
}

// TestDirectAddressesAndAutoRoutesUI verifies Desktop Settings › Network
// detected copyable direct address chips + Announced external address field,
// and Desktop routesCard + Android Device Detail Routes differentiation between
// "manual" (removable) and "auto" (Shared by device, non-removable) routes.
func TestDirectAddressesAndAutoRoutesUI(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	for raw, want := range map[string]string{
		"192.168.1.20":                 "192.168.1.20:47310",
		"192.168.1.20:54321":           "192.168.1.20:54321",
		"fd7a:115c:a1e0::1":            "[fd7a:115c:a1e0::1]:47310",
		"workstation.local":            "workstation.local",
		"workstation.local:47310":      "workstation.local",
		"workstation.tail12345.ts.net": "workstation.tail12345.ts.net",
		"workstation.et.net:47310":     "workstation.et.net",
		"home.example.com:54321":       "home.example.com:54321",
	} {
		if got := formatDirectEndpointDisplay(raw); got != want {
			t.Errorf("formatDirectEndpointDisplay(%q) = %q, want %q", raw, got, want)
		}
	}

	ms := func(n int) *int { return &n }
	devID := "a1b2c3d4e5f60718"

	for _, lang := range []string{"zh-Hans", "en"} {
		i18n.SetLocaleFunc(func() string { return lang })

		// 1. Desktop Settings › Network › ByAddress: detected endpoints + announced field.
		a := demoUnifiedApp(t)
		a.status.ByAddress = localapi.ByAddress{
			On:        true,
			Ranges:    []string{"192.168.0.0/16", "100.64.0.0/10"},
			Announced: "home.example.com:54321",
			Endpoints: []string{"192.168.1.20", "workstation.local", "workstation.tail12345.ts.net", "workstation.et.net"},
			Port:      47310,
		}
		a.settingsOpen = true
		a.page = pageNetwork
		tt := ui.NewTester(a.MainView, 1280, 1080)
		settleFrames(tt)
		for _, want := range []string{
			L.ByAddressDetected(),
			"192.168.1.20:47310",
			"workstation.local",
			"workstation.tail12345.ts.net",
			"workstation.et.net",
			L.ByAddressAnnounced(),
		} {
			if !tt.HasText(want) {
				t.Errorf("Desktop Network ByAddress (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}
		tt.Close()

		// 2. Desktop routesCard: auto route shows Shared by device badge; manual route keeps Remove.
		a2 := demoUnifiedApp(t)
		a2.status.Requests = nil
		a2.status.Recent[0].Routes = []localapi.Route{
			{Address: "manual.example.org:54321", Source: "manual", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(9)}},
			{Address: "192.168.1.20", Source: "auto", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(1)}},
		}
		for _, rt := range a2.status.Recent[0].Routes {
			rt.Probe.At = time.Now().UnixMilli()
		}
		a2.routesEdit = routesForm{device: devID}
		tt2 := ui.NewTester(a2.MainView, 1280, 960)
		settleFrames(tt2)
		for _, want := range []string{
			"manual.example.org:54321 · 9 ms",
			"192.168.1.20 · 1 ms",
			L.RouteSharedByDevice(),
			L.ActionRemove(),
		} {
			if !tt2.HasText(want) {
				t.Errorf("Desktop routesCard (%s) missing %q (texts: %q)", lang, want, tt2.Texts())
			}
		}
		tt2.Close()

		// 3. Android Device Detail Routes: auto route shows Shared by device label alongside manual route.
		a3 := demoUnifiedApp(t)
		a3.initMobile()
		a3.status.Recent[0].Routes = []localapi.Route{
			{Address: "manual.example.org:54321", Source: "manual", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(9)}},
			{Address: "192.168.1.20", Source: "auto", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(1)}},
		}
		a3.mobile.navTab = 0
		a3.mobile.selectedDev = devID
		a3.mobile.bump()
		tt3 := ui.NewTester(a3.MobileView, 390, 960)
		settleFrames(tt3)
		for _, want := range []string{
			"manual.example.org:54321",
			"192.168.1.20",
			L.RouteSharedByDevice(),
		} {
			if !tt3.HasText(want) {
				t.Errorf("Android Device Detail Routes (%s) missing %q (texts: %q)", lang, want, tt3.Texts())
			}
		}
		tt3.Close()
	}
}

// TestSettingsNetworkRowNoVerticalWrap is a regression test verifying that with
// MyGo-UI v0.1.3, "Connect via EasyTier MyGo App Network Assistant" inside the
// split SettingsSheet NEVER collapses into a 1-character-per-line vertical stack
// at narrow/medium desktop window widths (640px–820px) in English or Chinese.
func TestSettingsNetworkRowNoVerticalWrap(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	for _, lang := range []string{"en", "zh-Hans"} {
		i18n.SetLocaleFunc(func() string { return lang })
		a := demoUnifiedApp(t)
		a.status.Requests = nil
		a.openSettings(pageNetwork)

		tt := ui.NewTester(a.MainView, 820, 900)
		for _, winW := range []float32{640, 720, 780, 820} {
			tt.Resize(winW, 900)
			settleFrames(tt)

			titleRect, ok := tt.Find(L.AssistantTitle())
			if !ok {
				t.Fatalf("lang=%s width=%.0f: missing %q in Settings › Network", lang, winW, L.AssistantTitle())
			}
			if titleRect.W < 150 {
				t.Errorf("lang=%s width=%.0f: AssistantTitle crushed horizontally to W=%.1f (H=%.1f), want W>=150",
					lang, winW, titleRect.W, titleRect.H)
			}
			if titleRect.H > 72 {
				t.Errorf("lang=%s width=%.0f: AssistantTitle wrapped vertically to H=%.1f (W=%.1f), want H<=72",
					lang, winW, titleRect.H, titleRect.W)
			}
		}
		tt.Close()
	}
}

// TestChannel1AndChannel3NetworkDevicesUIParity verifies Desktop Settings › Network
// and Android Settings › Networks render discovered Kyokai devices (with Copy
// and Connect) directly underneath each connected shared EasyTier/Tailscale
// network, render Channel 3 LAN mDNS devices under Other ways in / Android LAN
// card, enable standalone LAN NodeID dialing on Home, and trigger non-blocking
// RequestAssistantRefresh when opening Network settings.
func TestChannel1AndChannel3NetworkDevicesUIParity(t *testing.T) {
	defer i18n.SetLocaleFunc(nil)

	etDev := localapi.NetworkDevice{
		DeviceID:    "2222333344445555",
		Name:        "Studio PC",
		Path:        "direct",
		LatencyMS:   11,
		Source:      "assistant",
		NetworkKind: "easytier",
	}
	tsDev := localapi.NetworkDevice{
		DeviceID:    "99aabbccddeeff11",
		Name:        "Build Server",
		Path:        "direct",
		LatencyMS:   7,
		Source:      "assistant",
		NetworkKind: "tailscale",
	}
	lanDev := localapi.NetworkDevice{
		DeviceID:    "5566778899aabbcc",
		Name:        "Living Room Box",
		Path:        "direct",
		LAN:         true,
		Source:      "lan",
		NetworkKind: "lan",
	}

	for _, lang := range []string{"en", "zh-Hans"} {
		i18n.SetLocaleFunc(func() string { return lang })

		// 1. Desktop Settings › Network parity.
		a := demoUnifiedApp(t)
		a.status.Requests = nil
		a.status.Assistant.SharedNetworks[0].Devices = []localapi.NetworkDevice{etDev}
		a.status.Assistant.SharedNetworks[1].Devices = []localapi.NetworkDevice{tsDev}
		a.status.Assistant.LANDevices = []localapi.NetworkDevice{lanDev}
		a.openSettings(pageNetwork)

		tt := ui.NewTester(a.MainView, 1280, 1400)
		settleFrames(tt)
		for _, want := range []string{
			"Studio PC · 2222 3333 4444 5555",
			"Build Server · 99aa bbcc ddee ff11",
			L.NetworkLANDevices(),
			"Living Room Box · 5566 7788 99aa bbcc",
			L.ActionCopy(),
			L.ActionConnect(),
			L.FilesRefresh(),
		} {
			if !tt.HasText(want) {
				t.Errorf("Desktop Network parity (%s) missing %q (texts: %q)", lang, want, tt.Texts())
			}
		}
		tt.Close()

		// 2. Android Settings › Networks parity (shared devices + LAN devices card).
		am := demoUnifiedApp(t)
		am.initMobile()
		am.status.Assistant.SharedNetworks[0].Devices = []localapi.NetworkDevice{etDev}
		am.status.Assistant.SharedNetworks[1].Devices = []localapi.NetworkDevice{tsDev}
		am.status.Assistant.LANDevices = []localapi.NetworkDevice{lanDev}
		am.mobile.navTab = 2
		am.mobile.settingsPage = mobSetNetworks
		am.mobile.settingsOpen = true
		am.mobile.bump()

		ttm := ui.NewTester(am.MobileView, 390, 1400)
		settleFrames(ttm)
		for _, want := range []string{
			"Studio PC · 2222 3333 4444 5555",
			"Build Server · 99aa bbcc ddee ff11",
			L.NetworkLANDevices(),
			"Living Room Box · 5566 7788 99aa bbcc",
			L.ActionCopy(),
			L.ActionConnect(),
		} {
			if !ttm.HasText(want) {
				t.Errorf("Android Network parity (%s) missing %q (texts: %q)", lang, want, ttm.Texts())
			}
		}
		ttm.Close()
	}

	// 3. Standalone Channel 3 LAN device enables Home NodeID dialing and
	// appears in networkOthersWithAssistant even when Assistant & own networks are OFF.
	i18n.SetLocaleFunc(func() string { return "en" })
	aLanOnly := demoUnifiedApp(t)
	aLanOnly.status.Network = localapi.NetworkStatus{}
	aLanOnly.status.Assistant = &localapi.AssistantStatus{
		Enabled:    false,
		Connected:  false,
		LANDevices: []localapi.NetworkDevice{lanDev},
	}
	aLanOnly.mu.Lock()
	canDial := aLanOnly.canDialByIDLocked()
	aLanOnly.mu.Unlock()
	if !canDial {
		t.Fatal("expected canDialByIDLocked()=true when Channel 3 LAN devices are discovered standalone")
	}
	others := networkOthersWithAssistant(nil, aLanOnly.status.Assistant, nil, aLanOnly.status.DeviceID)
	if len(others) != 1 || others[0].id != lanDev.DeviceID || others[0].network != L.RouteLAN() {
		t.Fatalf("unexpected standalone LAN others: %+v", others)
	}

	// 4. Opening Network settings sends non-blocking RequestAssistantRefresh to engine.
	sockDir, err := os.MkdirTemp("", "ky-rf")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sock := filepath.Join(sockDir, "e.sock")
	ln, err := localapi.ListenWith(localapi.ListenOptions{Path: sock})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng := &recordEngine{}
	go localapi.ServeWith(ctx, ln, eng, localapi.Authorizer{OwnerUID: uint32(os.Getuid()), OwnerSID: localapi.CurrentSID()})

	aRef := demoUnifiedApp(t)
	aRef.sigsOnce.Do(func() {})
	aRef.socket = sock
	aRef.refreshAssistantDiscovery()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := eng.last(localapi.RequestAssistantRefresh); ok && !aRef.isBusy("assistant-refresh") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, ok := eng.last(localapi.RequestAssistantRefresh); !ok {
		t.Fatal("refreshAssistantDiscovery did not send RequestAssistantRefresh")
	}
}
