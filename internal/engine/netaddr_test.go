package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/dialer"
)

// TestSanitizeDirectAddress checks blocking of proxy Fake-IPs (198.18.0.0/15)
// and EasyTier Fusion sentinels, plus direct MagicDNS/Hub DNS fallback when
// system DNS is poisoned by a proxy TUN.
func TestSanitizeDirectAddress(t *testing.T) {
	origSys := lookupSystemIP
	origDirect := lookupDirectDNSAt
	t.Cleanup(func() {
		lookupSystemIP = origSys
		lookupDirectDNSAt = origDirect
	})

	lookupSystemIP = func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "workstation.tail.ts.net", "box.office.mygo.internal", "poisoned.example.com":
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
		if server == "100.100.100.100:53" && host == "workstation.tail.ts.net" {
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
		{"clean ipv6 port", "[fd00::5]:47310", "", true, "[fd00::5]:47310", nil, ""},
		{"fake ip literal", "198.18.0.1", "", true, "", dialer.ErrFakeIPBlocked, ""},
		{"fake ip literal with port", "198.19.12.34:47310", "", false, "", dialer.ErrFakeIPBlocked, ""},
		{"easytier sentinel v4", "100.100.100.2", "", true, "", nil, "sentinel"},
		{"easytier sentinel dns", "127.0.0.153:47310", "", true, "", nil, "sentinel"},
		{"easytier sentinel v6", "[fd4d:7947:6f00::1]:47310", "", true, "", nil, "sentinel"},
		{"overlay ts.net bypasses fake-ip via quad100", "workstation.tail.ts.net", "", true, "100.64.0.9:47310", nil, ""},
		{"overlay mygo.internal bypasses fake-ip via hub dns", "box.office.mygo.internal:47310", "127.0.0.153:53", true, "10.126.126.5:47310", nil, ""},
		{"general poisoned host fails closed", "poisoned.example.com", "", true, "", dialer.ErrFakeIPBlocked, ""},
		{"clean local mDNS preserved", "clean.local", "", true, "clean.local", nil, ""},
		{"route add keeps hostname without DNS dial", "workstation.tail.ts.net", "", false, "workstation.tail.ts.net", nil, ""},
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
