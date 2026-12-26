package engine

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// TestDirectResolutionOwnership prevents cross-view DNS and order-dependent Fake-IP filtering.
func TestDirectResolutionOwnership(t *testing.T) {
	oldSys, oldDirect := lookupSystemIP, lookupDirectDNSAt
	defer func() { lookupSystemIP, lookupDirectDNSAt = oldSys, oldDirect }()
	good, bad := net.IPv4(10, 3, 1, 2), net.IPv4(198, 18, 0, 9)
	system := 0
	lookupSystemIP = func(context.Context, string) ([]net.IP, error) { system++; return []net.IP{good, bad}, nil }
	lookupDirectDNSAt = func(context.Context, string, string) ([]net.IP, error) { return nil, errors.New("unavailable") }
	for _, name := range []string{"box.site.mygo.internal", "host.mesh.ts.net", "box.et.net"} {
		if _, err := sanitizeDirectAddress(t.Context(), name, "", true); err == nil {
			t.Errorf("accepted uncontrolled answer for %s", name)
		}
	}
	if system != 0 {
		t.Errorf("%d overlay lookups reached system", system)
	}
	if got, err := sanitizeDirectAddress(t.Context(), "host.example:444", "", true); err != nil || got != net.JoinHostPort(good.String(), "444") {
		t.Error("mixed response left a second unchecked lookup")
	}
}

// TestSanitizeDirectAddress checks URL normalization, overlay DNS and reserved ranges.
func TestSanitizeDirectAddress(t *testing.T) {
	origSys := lookupSystemIP
	origDirect := lookupDirectDNSAt
	t.Cleanup(func() {
		lookupSystemIP = origSys
		lookupDirectDNSAt = origDirect
	})

	lookupSystemIP = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "workstation.tail12345.ts.net", "box.office.mygo.internal", "poisoned.example.com":
			return []net.IP{net.ParseIP("198.18.0.42")}, nil
		case "clean.local":
			return []net.IP{net.ParseIP("192.168.1.50")}, nil
		default:
			return nil, errors.New("nxdomain")
		}
	}
	lookupDirectDNSAt = func(_ context.Context, server, host string) ([]net.IP, error) {
		if server == "127.0.0.153:53" && host == "box.office.mygo.internal" {
			return []net.IP{net.ParseIP("10.126.126.5")}, nil
		}
		if server == "100.100.100.100:53" && host == "workstation.tail12345.ts.net" {
			return []net.IP{net.ParseIP("100.64.0.9")}, nil
		}
		return nil, errors.New("not found")
	}

	ctx := context.Background()
	cases := []struct {
		name       string
		raw        string
		hubDNS     string
		resolveDNS bool
		want       string
		wantErr    error
		wantSubstr string
	}{
		{"clean ipv4", "192.168.1.10", "", true, "192.168.1.10", nil, ""},
		{"clean ipv4 default port normalized", "192.168.1.10:47310", "", true, "192.168.1.10", nil, ""},
		{"clean ipv6 default port normalized", "[fd00::5]:47310", "", true, "fd00::5", nil, ""},
		{"clean ipv6 custom port", "[fd00::5]:54321", "", true, "[fd00::5]:54321", nil, ""},
		{"https url with path normalized", "https://Home.Example.Com:54321/kyokai/connect?x=1", "", false, "home.example.com:54321", nil, ""},
		{"http url default port normalized", "http://192.168.1.20:47310/status", "", false, "192.168.1.20", nil, ""},
		{"tcp url normalized", "tcp://workstation.local:47310/abc", "", false, "workstation.local", nil, ""},
		{"kyokai url ipv6 normalized", "kyokai://[fd7a:115c:a1e0::1]:47312/path", "", false, "[fd7a:115c:a1e0::1]:47312", nil, ""},
		{"unsupported ftp url rejected", "ftp://example.com:47310", "", false, "", nil, "unsupported"},
		{"url userinfo rejected", "https://user:pass@example.com:47310", "", false, "", nil, "invalid"},
		{"bare cidr rejected", "192.168.1.0/24", "", false, "", nil, "invalid"},
		{"fake ip literal", "198.18.0.1", "", true, "", dialer.ErrFakeIPBlocked, ""},
		{"fake ip literal with port", "198.19.12.34:47310", "", false, "", dialer.ErrFakeIPBlocked, ""},
		{"easytier sentinel gw", "100.100.100.1", "", true, "", nil, "sentinel"},
		{"easytier sentinel v4", "100.100.100.2", "", true, "", nil, "sentinel"},
		{"easytier sentinel mygo dns", "100.100.100.53", "", true, "", nil, "sentinel"},
		{"easytier sentinel dns", "127.0.0.153:47310", "", true, "", nil, "sentinel"},
		{"easytier sentinel v6", "[fd4d:7947:6f00::1]:47310", "", true, "", nil, "sentinel"},
		{"bare et.net zone rejected", "et.net", "", false, "", nil, "bare DNS zone"},
		{"bare tailnet ts.net zone rejected", "tail12345.ts.net", "", false, "", nil, "bare DNS zone"},
		{"bare mygo.internal zone rejected", "mygo.internal", "", false, "", nil, "bare DNS zone"},
		{"overlay ts.net bypasses fake-ip via quad100", "workstation.tail12345.ts.net", "", true, "100.64.0.9", nil, ""},
		{"overlay mygo.internal bypasses fake-ip via hub dns", "box.office.mygo.internal:47310", "127.0.0.153:53", true, "10.126.126.5", nil, ""},
		{"general poisoned host fails closed", "poisoned.example.com", "", true, "", dialer.ErrFakeIPBlocked, ""},
		{"clean local mDNS preserved", "clean.local", "", true, "clean.local", nil, ""},
		{"route add keeps hostname without DNS dial", "workstation.tail12345.ts.net", "", false, "workstation.tail12345.ts.net", nil, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sanitizeDirectAddress(ctx, tc.raw, tc.hubDNS, tc.resolveDNS)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("err = %v, want substring %q", err, tc.wantSubstr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDetectCleanDirectEndpointsPreservesOverlayWhenAssistantActive enforces
// that Channel 3 direct endpoint detection always preserves Tailscale and
// EasyTier IPs and *.ts.net / *.et.net domains even when EasyTier MyGo
// Assistant is active locally, while stripping sentinels, Fake-IPs, and bare zones.
func TestDetectCleanDirectEndpointsPreservesOverlayWhenAssistantActive(t *testing.T) {
	origDetect := detectLocalEndpoints
	t.Cleanup(func() { detectLocalEndpoints = origDetect })

	detectLocalEndpoints = func(_ context.Context, _ string, _ *bridge.Status) ([]netaddr.AdvertisedEndpoint, error) {
		return []netaddr.AdvertisedEndpoint{
			{Addr: "workstation.home.mygo.internal:47310", Kind: "easytier"},
			{Addr: "192.168.1.20:47310", Kind: "lan"},
			{Addr: "workstation.local:47310", Kind: "mdns"},
			{Addr: "100.64.22.10:47310", Kind: "tailscale"},
			{Addr: "workstation.tail12345.ts.net:47310", Kind: "tailscale"},
			{Addr: "10.126.126.10:47310", Kind: "easytier"},
			{Addr: "workstation.et.net:47310", Kind: "easytier"},
			// Invalid entries that must be stripped defensively:
			{Addr: "127.0.0.1:47310", Kind: "lan"},
			{Addr: "198.18.0.5:47310", Kind: "lan"},
			{Addr: "100.100.100.1:47310", Kind: "easytier"},
			{Addr: "100.100.100.2:47310", Kind: "easytier"},
			{Addr: "100.100.100.53:47310", Kind: "easytier"},
			{Addr: "et.net:47310", Kind: "easytier"},
			{Addr: "tail12345.ts.net:47310", Kind: "tailscale"},
			{Addr: "mygo.internal:47310", Kind: "easytier"},
		}, nil
	}

	hubSt := &bridge.Status{
		Dataplane: bridge.DataplaneTUN,
		Networks: []bridge.NetworkStatus{
			{ID: "ts-1", Kind: "tailscale", Connected: true, SelfIPv4: "100.64.22.10"},
			{ID: "et-1", Kind: "easytier", Connected: true, SelfIPv4: "10.126.126.10"},
		},
	}
	got, err := detectCleanDirectEndpoints(context.Background(), hubSt, 47310)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"192.168.1.20",
		"workstation.local",
		"100.64.22.10",
		"workstation.tail12345.ts.net",
		"10.126.126.10",
		"workstation.et.net",
		"workstation.home.mygo.internal",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("detectCleanDirectEndpoints(47310) = %v, want %v", got, want)
	}

	// Non-default OS fallback port must be preserved on every endpoint.
	detectLocalEndpoints = func(_ context.Context, port string, _ *bridge.Status) ([]netaddr.AdvertisedEndpoint, error) {
		return []netaddr.AdvertisedEndpoint{
			{Addr: "192.168.1.20:" + port, Kind: "lan"},
			{Addr: "100.64.22.10:" + port, Kind: "tailscale"},
		}, nil
	}
	gotDyn, err := detectCleanDirectEndpoints(context.Background(), hubSt, 51234)
	if err != nil {
		t.Fatal(err)
	}
	wantDyn := []string{"192.168.1.20:51234", "100.64.22.10:51234"}
	if !slices.Equal(gotDyn, wantDyn) {
		t.Fatalf("detectCleanDirectEndpoints(51234) = %v, want %v", gotDyn, wantDyn)
	}
}
