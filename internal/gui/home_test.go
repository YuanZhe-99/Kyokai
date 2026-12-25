package gui

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// Home lays out one to three cards a row, each at least homeCardMinW.
func TestHomeColumns(t *testing.T) {
	for _, c := range []struct {
		w    float32
		want int
	}{{0, 1}, {299, 1}, {300, 1}, {611, 1}, {612, 2}, {923, 2}, {924, 3}, {1120, 3}, {4000, 3}} {
		if got := homeColumnsFor(c.w); got != c.want {
			t.Errorf("homeColumnsFor(%v) = %d, want %d", c.w, got, c.want)
		}
	}
}

// A sample shows as current for 6 s, dimmed until 60 s, then not at all.
func TestStatusFreshness(t *testing.T) {
	now := time.UnixMilli(time.Now().UnixMilli()) // samples carry milliseconds
	at := func(age time.Duration) int64 { return now.Add(-age).UnixMilli() }
	for _, c := range []struct {
		received int64
		want     freshness
	}{
		{0, statusNone}, {at(0), statusShown}, {at(6 * time.Second), statusShown}, {at(6*time.Second + time.Millisecond), statusDim},
		{at(60 * time.Second), statusDim}, {at(61 * time.Second), statusNone}, {at(time.Hour), statusNone},
	} {
		if got := statusFreshness(c.received, now); got != c.want {
			t.Errorf("age %v: %v, want %v", now.Sub(time.UnixMilli(c.received)), got, c.want)
		}
	}
}

// The lease goes out as Home shows, as its hosts or their pace change and
// every 10 s. Home's hosts stay in it while the main window is open, at the
// slow pace while Home is hidden; with the window closed, an empty lease
// goes once. A host's open status pane keeps it in the lease, first, at the
// usual pace, the window open or not.
func TestWatchLease(t *testing.T) {
	now := time.Now()
	recent := []localapi.RecentDevice{{DeviceID: "1"}, {DeviceID: "2"}}
	many := make([]localapi.RecentDevice, 12)
	for i := range many {
		many[i].DeviceID = string(rune('a' + i))
	}
	both, none := []string{"1", "2"}, []string{}
	for _, c := range []struct {
		name          string
		open, visible bool
		recent        []localapi.RecentDevice
		panes         []string
		sent          lease
		age           time.Duration
		send          bool
		want          lease
	}{
		{"shown first", true, true, recent, nil, lease{}, time.Hour, true, lease{both, none}},
		{"renewed after 10 s", true, true, recent, nil, lease{both, none}, 10 * time.Second, true, lease{both, none}},
		{"not yet", true, true, recent, nil, lease{both, none}, 9 * time.Second, false, lease{both, none}},
		{"hosts changed", true, true, recent, nil, lease{[]string{"1"}, none}, time.Second, true, lease{both, none}},
		{"at most eight", true, true, many, nil, lease{}, 0, true, lease{[]string{"a", "b", "c", "d", "e", "f", "g", "h"}, none}},
		{"Home hidden: slower", true, false, recent, nil, lease{both, none}, time.Second, true, lease{both, both}},
		{"Home hidden, renewed", true, false, recent, nil, lease{both, both}, 10 * time.Second, true, lease{both, both}},
		{"Home shown again", true, true, recent, nil, lease{both, both}, time.Second, true, lease{both, none}},
		{"the window closed", false, false, recent, nil, lease{both, both}, time.Second, true, lease{none, none}},
		{"closed, already stopped", false, false, recent, nil, lease{none, none}, time.Hour, false, lease{none, none}},
		{"a pane, the window closed", false, false, recent, []string{"9"}, lease{both, none}, time.Second, true, lease{[]string{"9"}, none}},
		{"a pane, Home hidden", true, false, recent, []string{"2"}, lease{}, 0, true, lease{[]string{"2", "1"}, []string{"1"}}},
		{"a pane first, once", true, true, recent, []string{"2"}, lease{}, 0, true, lease{[]string{"2", "1"}, none}},
	} {
		send, got := watchLease(c.open, c.visible, c.recent, c.panes, c.sent, now.Add(-c.age), now)
		if send != c.send || !slices.Equal(got.hosts, c.want.hosts) || !slices.Equal(got.slow, c.want.slow) || got.hosts == nil || got.slow == nil {
			t.Errorf("%s: send %v lease %v, want %v and %v", c.name, send, got, c.send, c.want)
		}
	}
}

// Histories take each new sample once and are cleared when the status
// goes too old.
func TestRecordSamples(t *testing.T) {
	a := &App{}
	now := time.Now()
	sample := func(cpu float64, at time.Time) *localapi.Status {
		return &localapi.Status{Watching: []localapi.Watched{{DeviceID: "1", State: "watching",
			Sample: &localapi.SystemSample{CPU: localapi.CPUUse{Usage: cpu, User: cpu}}, ReceivedAt: at.UnixMilli()}}}
	}
	a.recordSamples(sample(10, now), now)
	a.recordSamples(sample(10, now), now) // the same sample again
	a.recordSamples(sample(20, now.Add(2*time.Second)), now.Add(2*time.Second))
	if got := a.watch.rings["1"].cpuUser.values(); !slices.Equal(got, []float32{10, 20}) {
		t.Fatalf("cpu ring %v", got)
	}
	for i := range ringLen + 5 {
		at := now.Add(time.Duration(3+i) * time.Second)
		a.recordSamples(sample(float64(i), at), at)
	}
	if got := a.watch.rings["1"].cpuUser.values(); len(got) != ringLen || got[ringLen-1] != ringLen+4 {
		t.Fatalf("a full ring keeps the newest %d: %v", ringLen, got)
	}
	a.recordSamples(sample(1, now), now.Add(10*time.Minute))
	if a.watch.rings["1"].cpuUser.n != 0 {
		t.Fatal("a ring outlived its status")
	}
}

// A card offers a service only when it answers and the saved sign-in
// TestCardActions: a device card shows a service only when the saved sign-in
// grants it without asking; the most used come first.
func TestCardActions(t *testing.T) {
	all := []string{"use-ssh", "use-rdp", "use-vnc"}
	for _, c := range []struct {
		name    string
		sample  *localapi.SystemSample
		tunnels bool
		uses    map[string]int
		want    []string
	}{
		{"no status", nil, true, nil, nil},
		{"all granted, default order", &localapi.SystemSample{Services: []string{"ssh", "rdp", "vnc"}, Offers: all}, true, nil, []string{"rdp", "ssh", "vnc"}},
		{"service not answering", &localapi.SystemSample{Services: []string{"ssh"}, Offers: all}, true, nil, []string{"ssh"}},
		{"service needs the host's user", &localapi.SystemSample{Services: []string{"ssh", "vnc"}, Offers: []string{"use-vnc"}}, true, nil, []string{"vnc"}},
		{"host without tunnels", &localapi.SystemSample{Services: []string{"ssh"}, Offers: all}, false, nil, nil},
		{"most used first", &localapi.SystemSample{Services: []string{"ssh", "rdp", "vnc"}, Offers: all}, true,
			map[string]int{"vnc": 2, "ssh": 5}, []string{"ssh", "vnc", "rdp"}},
		// A NanoKVM is no tunnel: it comes with its own flag.
		{"NanoKVM offered and granted", &localapi.SystemSample{Nanokvm: true, Offers: []string{"use-nanokvm"}}, false, nil, []string{"nanokvm"}},
		{"NanoKVM needs the host's user", &localapi.SystemSample{Nanokvm: true, Offers: all}, true, nil, nil},
		{"NanoKVM granted but not offered", &localapi.SystemSample{Offers: []string{"use-nanokvm"}}, true, nil, nil},
	} {
		if got := cardActions(c.sample, c.tunnels, c.uses); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Tile figures keep three digits.
func TestSizeParts(t *testing.T) {
	for _, c := range []struct {
		n          uint64
		value, uni string
	}{{512, "512", "B"}, {1_020, "1.02", "KB"}, {6_100_000_000, "6.10", "GB"}, {79_900_000_000, "79.9", "GB"}, {470_000_000_000, "470", "GB"}} {
		if v, u := sizeParts(c.n); v != c.value || u != c.uni {
			t.Errorf("sizeParts(%d) = %s %s, want %s %s", c.n, v, u, c.value, c.uni)
		}
	}
}

// demoOthers turns on Others in my networks, with two networks that reach
// devices Home has not connected to.
func demoOthers(a *App) {
	a.prefs.OthersInNetworks = true
	home := localapi.NetworkState{ID: "a", Label: "Home", Joined: true, NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{
		{DeviceID: "305118442", Path: "direct", LatencyMS: 5}, {DeviceID: "718664020", Path: "relay", LatencyMS: 88}, {DeviceID: "657365333", Path: "direct", LatencyMS: 2}}}}
	lab := localapi.NetworkState{ID: "b", Label: "lab", Joined: true, NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{
		{DeviceID: "552090317", Path: "direct", LatencyMS: 2}, {DeviceID: "718664020", Path: "direct", LatencyMS: 30}}}}
	a.status.Network.Networks = []localapi.NetworkState{home, lab}
}

// TestNetworkOthers: the devices of joined, online networks that Home has
// not connected to and that are not this one, each once by its best way —
// direct before relayed, then the lowest latency — by Device ID.
func TestNetworkOthers(t *testing.T) {
	known := []deviceRow{{id: "657365333"}}
	nets := []localapi.NetworkState{
		{Label: "Home", Joined: true, NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{
			{DeviceID: "3", Path: "relay", LatencyMS: 9}, {DeviceID: "2", Path: "relay", LatencyMS: 88}, {DeviceID: "657365333", Path: "direct"}, {DeviceID: "self", Path: "direct"}}}},
		{Label: "lab", Joined: true, NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{
			{DeviceID: "2", Path: "direct", LatencyMS: 30}, {DeviceID: "3", Path: "relay", LatencyMS: 4}}}},
		{Label: "off", Joined: false, NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{{DeviceID: "4"}}}},
		{Label: "down", Joined: true, NetworkNode: localapi.NetworkNode{State: "error", Devices: []localapi.NetworkDevice{{DeviceID: "5"}}}},
	}
	var got []string
	for _, o := range networkOthers(nets, known, "self") {
		got = append(got, o.id+"@"+o.network+":"+o.path.Path)
	}
	if want := []string{"2@lab:direct", "3@lab:relay"}; !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
}

// TestCompactFigures: a card shows the processor, the memory and the
// download rate, then the battery, else the graphics, else the free disk;
// every bar between empty and full.
func TestCompactFigures(t *testing.T) {
	base := localapi.SystemSample{CPU: localapi.CPUUse{Usage: 140}, Memory: localapi.Usage{Used: 8_000_000_000, Total: 16_000_000_000},
		Disk: localapi.Usage{Used: 400_000_000_000, Total: 500_000_000_000}, Net: localapi.NetRates{RxBps: 2_000_000}}
	var rings hostRings
	rings.rx.push(4_000_000)
	withGPU, withBattery := base, base
	withGPU.GPU = &localapi.GPUUse{Usage: 20}
	withBattery.GPU, withBattery.Battery = &localapi.GPUUse{Usage: 20}, &localapi.Battery{Percent: 15}
	for _, c := range []struct {
		name   string
		s      localapi.SystemSample
		fourth string
	}{
		{"disk", base, L.StatusDisk()}, {"graphics", withGPU, L.StatusGPU()}, {"battery", withBattery, L.StatusBattery()},
	} {
		fs := compactFigures(&c.s, &rings)
		if len(fs) != 4 || fs[0].name != L.StatusCPU() || fs[1].name != L.StatusMemory() || fs[2].name != L.StatusNetwork() || fs[3].name != c.fourth {
			t.Fatalf("%s: %+v", c.name, fs)
		}
		for _, f := range fs {
			if f.fill < 0 || f.fill > 1 {
				t.Errorf("%s: %s bar %v", c.name, f.name, f.fill)
			}
		}
		if fs[2].fill != 0.5 {
			t.Errorf("%s: the download bar %v, want half the last two minutes' highest", c.name, fs[2].fill)
		}
	}
}

// demoHome is Home with devices in every state a card shows.
func demoHome(a *App) {
	now := time.Now()
	a.status.Network = localapi.NetworkStatus{NetworkNode: localapi.NetworkNode{State: "online", Devices: []localapi.NetworkDevice{
		{DeviceID: "657365333", Path: "direct", LatencyMS: 12}, {DeviceID: "213559601", Path: "relay", LatencyMS: 231}, {DeviceID: "100000004", Path: "direct", LatencyMS: 3}}}}
	tunnel := []string{"key-login", "tunnel", "status", "input-sync"}
	a.status.Recent = []localapi.RecentDevice{
		{DeviceID: "657365333", Last: 1797400000, Features: tunnel, Saved: localapi.Saved{Password: true, SSH: true},
			Routes: []localapi.Route{{Address: "192.168.1.20", RouteStats: localapi.RouteStats{LastOK: 1797400000, KBPS: 24000}, Probe: &localapi.RouteProbe{State: "ok", RTTMS: ptr(2)}},
				{Address: "studio.example.org:47310", Probe: &localapi.RouteProbe{State: "unreachable"}}},
			About: localapi.About{Name: "Studio Mac", Maker: "Apple", Model: "Mac14,13", OS: "macos"}},
		{DeviceID: "213559601", Last: 1797300000, Features: tunnel, Saved: localapi.Saved{Key: true, RDP: true}, Prefer: "network",
			About: localapi.About{Name: "Office laptop", Maker: "LENOVO", OS: "windows"}},
		{DeviceID: "647222040", Last: 1797200000, Features: tunnel, About: localapi.About{Name: "NUC", OS: "windows"}},
		{DeviceID: "100000004", Last: 1797100000, About: localapi.About{Name: "Old PC", OS: "windows"}},
		{DeviceID: "100000005", Last: 1797000000, Features: tunnel, Saved: localapi.Saved{Password: true}},
		{DeviceID: "100000006", Last: 1796900000, Features: tunnel, Saved: localapi.Saved{Password: true}, About: localapi.About{Name: "Media box"}},
	}
	sample := &localapi.SystemSample{UptimeS: 3*86400 + 4*3600, CPU: localapi.CPUUse{Usage: 37, Cores: 8, User: 26, System: 11},
		Memory: localapi.Usage{Used: 8_100_000_000, Total: 16_000_000_000}, GPU: &localapi.GPUUse{Usage: 12},
		Disk: localapi.Usage{Used: 470_000_000_000, Total: 512_000_000_000}, Net: localapi.NetRates{RxBps: 1_200_000, TxBps: 80_000, RxTotal: 1_520_000_000, TxTotal: 2_510_000_000},
		DiskIO:  &localapi.DiskIO{ReadBps: 4_420_000, WriteBps: 1_250_000},
		Battery: &localapi.Battery{Percent: 82, Charging: true}, Services: []string{"ssh", "vnc"},
		Offers: []string{"view-screen", "control-input", "see-status", "use-ssh", "use-vnc"}}
	desktop := *sample
	desktop.GPU, desktop.Battery, desktop.Services, desktop.Offers = nil, nil, []string{"rdp", "ssh"}, []string{"see-status", "use-rdp"}
	a.status.Watching = []localapi.Watched{
		{DeviceID: "657365333", State: "watching", Sample: sample, ReceivedAt: now.Add(-time.Second).UnixMilli()},
		{DeviceID: "213559601", State: "watching", Sample: &desktop, ReceivedAt: now.Add(-25 * time.Second).UnixMilli()},
		{DeviceID: "647222040", State: "no-credential"},
		{DeviceID: "100000004", State: "unsupported"},
		{DeviceID: "100000005", State: "connecting"},
		{DeviceID: "100000006", State: "offline", ReceivedAt: now.Add(-10 * time.Minute).UnixMilli()},
	}
	a.status.Sessions = []localapi.SessionInfo{{ID: 9, Role: "controller", DeviceID: "657365333", State: "connected"}}
	for i := range 40 {
		at := now.Add(time.Duration(i-40) * 2 * time.Second)
		w := a.status.Watching[0]
		s := *w.Sample
		s.CPU.User = 14 + float64((i*7)%30)
		s.CPU.System = 4 + float64((i*3)%10)
		s.Memory.Used = uint64(7_000_000_000 + (i*90_000_000)%2_000_000_000)
		s.DiskIO = &localapi.DiskIO{ReadBps: uint64((i * 1_700_000) % 9_000_000), WriteBps: uint64((i * 600_000) % 3_000_000)}
		s.Net.TxBps = uint64(40_000 + (i*50_000)%400_000)
		s.Net.RxBps = uint64(200_000 + (i*130_000)%1_500_000)
		w.Sample, w.ReceivedAt = &s, at.UnixMilli()
		a.recordSamples(&localapi.Status{Watching: []localapi.Watched{w}}, at)
	}
}

// TestHomePaneWidths tracks the same controls through wide, narrow and split-pane sizes.
func TestHomePaneWidths(t *testing.T) {
	for _, name := range []string{"home", "status"} {
		t.Run(name, func(t *testing.T) {
			a := demoApp(t)
			demoHome(a)
			view := func() { a.pageView(pageHome) }
			anchor := L.HomeThisDevice()
			if name == "status" {
				view = (&statusTab{app: a, device: "657365333"}).view
				anchor = "Studio Mac"
			}
			const fit = homeMaxW + 48
			tt := ui.NewTester(view, fit, 900)
			defer tt.Close()
			settleFrames(tt)
			base, ok := tt.Find(anchor)
			if !ok {
				t.Fatalf("missing %q", anchor)
			}
			for _, w := range []float32{1920, 2560, 820, 688, 687, 520, 1440} {
				tt.Resize(w, 900)
				settleFrames(tt)
				r, ok := tt.Find(anchor)
				want := base.X + max(0, (w-fit)/2)
				if !ok || abs32(r.X-want) > 1 {
					t.Errorf("pane %v, heading x=%v, want %v", w, r.X, want)
				}
				if name == "home" {
					other, found := tt.Find(L.SidebarNew())
					if !found || (other.X > r.X+1) != (w-48 >= homeTwoColumnsW) {
						t.Errorf("pane %v, headings %+v and %+v", w, r, other)
					}
				}
				shot(t, tt, fmt.Sprintf("%s-pane-%.0f", name, w))
			}
			if name == "home" {
				if err := tt.Click(L.ConnectPlaceholder()); err != nil {
					t.Fatal(err)
				}
				tt.Type("studio")
				tt.Resize(520, 900)
				settleFrames(tt)
				tt.Type(".example")
				a.mu.Lock()
				draft := a.connect.target
				a.mu.Unlock()
				if !tt.Focused(L.ConnectPlaceholder()) || draft != "studio.example" {
					t.Errorf("connection field lost focus or draft on resize, got %q", draft)
				}
			}
			if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
				t.Fatalf("untracked %v, static effects %v", tt.Untracked(), tt.StaticEffects())
			}
		})
	}
}

// TestHomeCardsRender renders Home's device grid — a fresh status with
// sparklines, a stale one, no saved sign-in, an older Kyokai, getting
// status, offline, connected — at several widths, in each language and
// both themes; with SCREENSHOT_DIR set it writes PNGs. Also the Security
// page's keys and the Permissions page's watchers.
func TestHomeCardsRender(t *testing.T) {
	dir := os.Getenv("SCREENSHOT_DIR")
	shots := []struct {
		name   string
		w, h   int
		setup  func(a *App)
		status bool // the first device's status pane instead of the page
	}{
		{"home-grid", 1280, 1500, demoHome, false},
		{"home-grid-narrow", 820, 2600, demoHome, false},
		{"host-status", 1100, 1100, demoHome, true},
		{"home-others", 1280, 1700, func(a *App) { demoHome(a); demoOthers(a) }, false},
		{"home-routes", 1280, 1700, func(a *App) { demoHome(a); a.routesEdit = routesForm{device: "657365333", add: "203.0.113.7"} }, false},
		{"security-keys", 1000, 1900, func(a *App) {
			a.page = pageSecurity
			demoHome(a)
			a.keys = keysState{loaded: true,
				mine:       []localapi.LoginKey{{ID: "1", Name: "This laptop", Type: "ed25519", Public: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl laptop"}},
				authorized: []localapi.AuthorizedKey{{ID: "2", Name: "Phone", Public: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFk1y9lH1qL2rC0gGJ7bH0cE4YqJ6m3z5Wq4A1Xb8yZp phone"}},
				shown:      &shownKey{title: "Private key of “Desk”", pem: "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----"}, // gitleaks:allow: a made-up key for the screenshot
				form:       keyForm{kind: "import", locked: true, text: "-----BEGIN OPENSSH PRIVATE KEY-----"}}                                                                 // gitleaks:allow: a made-up key for the screenshot
		}, false},
		{"permissions-keys", 1000, 1700, func(a *App) {
			// Only one key signs in: the passwords are unchecked, the other key is off.
			a.page, a.status.PasswordMode, a.status.WithoutAsking = pageAccess, "none", true
			a.access = accessForm{loaded: true}
			a.keys = keysState{loaded: true, authorized: []localapi.AuthorizedKey{
				{ID: "2", Name: "Phone", Public: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFk1y9lH1qL2rC0gGJ7bH0cE4YqJ6m3z5Wq4A1Xb8yZp phone"},
				{ID: "3", Name: "Old laptop", Public: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl laptop", Off: true},
			}}
		}, false},
		{"permissions-watchers", 1000, 1300, func(a *App) {
			a.page = pageAccess
			a.access = accessForm{loaded: true}
			a.status.Watchers = []localapi.Watcher{{DeviceID: "213559601", Since: 1797400000, About: localapi.About{Name: "Office laptop", Maker: "LENOVO"}}}
		}, false},
	}
	for _, lang := range []string{"en", "zh-Hans", "zh-Hant", "ja"} {
		i18n.SetLocaleFunc(func() string { return lang })
		for _, s := range shots {
			for _, dark := range []bool{false, true} {
				a := demoApp(t)
				s.setup(a)
				view := a.View
				if s.status {
					view = (&statusTab{app: a, device: "657365333", name: "Studio Mac · 657 365 333"}).view
				}
				tt := ui.NewTester(view, float32(s.w), float32(s.h))
				tt.SetDark(dark)
				tt.Frame()
				tt.Frame() // the grid takes its columns from its width
				if dir == "" {
					continue
				}
				suffix := ""
				if dark {
					suffix = "-dark"
				}
				f, err := os.Create(filepath.Join(dir, lang+"-"+s.name+suffix+".png"))
				if err != nil {
					t.Fatal(err)
				}
				if err := png.Encode(f, tt.Image()); err != nil {
					t.Fatal(err)
				}
				f.Close()
			}
		}
	}
	i18n.SetLocaleFunc(nil)
}

// A service tab renders while connecting, asking for a sign-in (with the
// domain for Remote Desktop), and after a changed SSH key; nothing it shows
// is a password.
func TestServiceTabsRender(t *testing.T) {
	dir := os.Getenv("SCREENSHOT_DIR")
	a := demoApp(t)
	for _, c := range []struct {
		name string
		s    *serviceTab
	}{
		{"service-connecting", &serviceTab{service: serviceSSH, phase: svcConnecting}},
		{"service-form-rdp", &serviceTab{service: serviceRDP, phase: svcForm, form: credForm{method: methodAccount, user: "yuan"}, note: "The user name or password was not accepted."}},
		{"service-form-vnc", &serviceTab{service: serviceVNC, phase: svcForm, form: credForm{method: methodAccount}}},
		{"service-form-vnc-password", &serviceTab{service: serviceVNC, phase: svcForm, form: credForm{method: methodPassword}}},
		{"service-form-ssh-key", &serviceTab{service: serviceSSH, phase: svcForm, form: credForm{method: methodKey, user: "yuan", remember: true}}},
		{"service-host-key", &serviceTab{service: serviceSSH, phase: svcEnded, note: "This device's SSH key is not the one it had before.", changed: "ssh-ed25519 AAAA"}},
	} {
		c.s.app, c.s.device, c.s.title = a, "657365333", serviceName(c.s.service)+" · Studio Mac · 657 365 333"
		tt := ui.NewTester(c.s.view, 1000, 600)
		tt.Frame()
		if dir == "" {
			continue
		}
		f, err := os.Create(filepath.Join(dir, "en-"+c.name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
}

// The card shows the route Auto would take: one that answers, not failing,
// not remembered slow, by latency, direct before relayed.
func TestBestRoute(t *testing.T) {
	ms := func(v int) *int { return &v }
	row := deviceRow{
		netRoute: localapi.RouteStats{KBPS: 20000},
		routes: []localapi.Route{
			{Address: "192.168.1.20", Probe: &localapi.RouteProbe{State: "ok", RTTMS: ms(2)}},
			{Address: "office.example.org", Probe: &localapi.RouteProbe{State: "other-device", RTTMS: ms(1)}},
			{Address: "10.9.9.9", Probe: &localapi.RouteProbe{State: "unreachable"}},
		},
	}
	relay := localapi.ChannelPath{Path: "relay", LatencyMS: 231}
	for _, c := range []struct {
		name  string
		edit  func(r *deviceRow)
		rc    routeContext
		want  string
		label string
	}{
		{"the LAN beats the relay", func(*deviceRow) {}, routeContext{kyokaiAvailable: true, kyokaiOnline: true, kyokaiPath: relay}, "192.168.1.20", "192.168.1.20 · 2 ms"},
		{"failing twice goes behind", func(r *deviceRow) { r.routes[0].Fails = 2 }, routeContext{kyokaiAvailable: true, kyokaiOnline: true, kyokaiPath: relay}, "", "Relayed · 231 ms"},
		{"remembered slow goes behind", func(r *deviceRow) { r.routes[0].KBPS = 900 }, routeContext{kyokaiAvailable: true, kyokaiOnline: true, kyokaiPath: relay}, "", "Relayed · 231 ms"},
		{"offline network: the address", func(*deviceRow) {}, routeContext{kyokaiAvailable: true}, "192.168.1.20", "192.168.1.20 · 2 ms"},
		{"online assistant beats offline kyokai and relay", func(r *deviceRow) { r.routes[0].Fails = 2 }, routeContext{
			assistantAvailable: true, assistantOnline: true, assistantPath: localapi.ChannelPath{Path: "direct", LatencyMS: 8, NetworkKind: "tailscale"},
			kyokaiAvailable: true, kyokaiOnline: true, kyokaiPath: relay,
		}, "", "EasyTier MyGo (Tailscale) · Direct · 8 ms"},
	} {
		r := row
		r.routes = slices.Clone(row.routes)
		c.edit(&r)
		best, ok := bestRoute(routeViews(r, c.rc))
		if !ok || best.address != c.want || routeText(best) != c.label {
			t.Errorf("%s: %q %q, want %q %q", c.name, best.address, routeText(best), c.want, c.label)
		}
	}
	if v := routeViews(row, routeContext{kyokaiAvailable: true, kyokaiOnline: true, kyokaiPath: relay}); routeText(v[2]) != "office.example.org · another device answers" {
		t.Errorf("another device: %q", routeText(v[2]))
	}
}

// The ⋯ menu opens what the host's status says it offers — the services
// that answer and its NanoKVM, granted or not — and, without a status,
// what the host's version does.
func TestMenuServices(t *testing.T) {
	for _, c := range []struct {
		name     string
		sample   *localapi.SystemSample
		features []string
		want     []string
	}{
		{"nothing answers", &localapi.SystemSample{}, []string{"tunnel", "nanokvm"}, nil},
		{"SSH and the NanoKVM", &localapi.SystemSample{Services: []string{"ssh"}, Nanokvm: true}, []string{"tunnel"}, []string{"ssh", "nanokvm"}},
		{"no status, 0.6.8", nil, []string{"tunnel", "nanokvm"}, []string{"rdp", "ssh", "vnc", "nanokvm"}},
		{"no status, no tunnels", nil, nil, nil},
	} {
		if got := menuServices(c.sample, c.features); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
