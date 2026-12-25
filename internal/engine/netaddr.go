package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

const kyokaiDefaultPort = "47310"

// lookupSystemIP is overridden in unit tests to simulate Fake-IP DNS poisoning.
var lookupSystemIP = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			out = append(out, a.IP)
		}
	}
	return out, nil
}

// lookupDirectDNSAt is overridden in unit tests to verify direct MagicDNS/Hub DNS fallback.
var lookupDirectDNSAt = netaddr.LookupHostAt

// sanitizeDirectAddress validates a direct host/IP address against proxy Fake-IP
// (198.18.0.0/15) and EasyTier MyGo Fusion sentinel pools. When resolveDNS is
// true, overlay hostnames (.ts.net, .et.net, .mygo.internal) and Fake-IP-poisoned
// lookups fall back to direct Hub DNS or MagicDNS (100.100.100.100 / 100.100.100.101).
// Inputs: ctx, raw user address, optional hubDNS server ("ip:port"), resolveDNS flag.
// Returns: clean address suitable for kyokai-core dialing or storage, or an error.
func sanitizeDirectAddress(ctx context.Context, raw, hubDNS string, resolveDNS bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("address missing")
	}
	norm := netaddr.NormalizeAddress(trimmed, kyokaiDefaultPort)
	if norm == "" {
		return "", fmt.Errorf("invalid address %q", trimmed)
	}
	host, port, err := net.SplitHostPort(norm)
	if err != nil {
		return "", fmt.Errorf("invalid address %q", trimmed)
	}
	if ip := net.ParseIP(host); ip != nil {
		if netaddr.IsFakeIP(ip) {
			return "", fmt.Errorf("%w: %s", dialer.ErrFakeIPBlocked, host)
		}
		if netaddr.IsEasyTierSentinelIP(ip) {
			return "", fmt.Errorf("address %s is an internal overlay sentinel and cannot be dialed directly", host)
		}
		return trimmed, nil
	}
	if !resolveDNS {
		return trimmed, nil
	}

	lh := strings.ToLower(strings.TrimSuffix(host, "."))
	isOverlaySuffix := strings.HasSuffix(lh, ".mygo.internal") ||
		strings.HasSuffix(lh, ".ts.net") ||
		strings.HasSuffix(lh, ".et.net")
	isMDNS := strings.HasSuffix(lh, ".local")

	lctx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()

	sysIPs, _ := lookupSystemIP(lctx, lh)
	sawFake := false
	for _, ip := range sysIPs {
		if netaddr.IsFakeIP(ip) {
			sawFake = true
			continue
		}
		if !netaddr.IsInvalidProxyOrReservedIP(ip) {
			// System resolver returned a clean real IP. For .local / general
			// hostnames keep the original string; for overlay names keep real IP
			// only if system lookup was poisoned.
			if !sawFake && !isOverlaySuffix {
				return trimmed, nil
			}
			return net.JoinHostPort(ip.String(), port), nil
		}
	}

	if isOverlaySuffix {
		if resolved := resolveOverlayHost(ctx, lh, hubDNS); resolved != nil {
			return net.JoinHostPort(resolved.String(), port), nil
		}
	}
	if sawFake {
		return "", fmt.Errorf("%w: %s", dialer.ErrFakeIPBlocked, host)
	}
	if isMDNS {
		return trimmed, nil
	}
	return trimmed, nil
}

// resolveOverlayHost queries direct Hub DNS, Tailscale Quad100, or EasyTier
// MagicDNS for an overlay FQDN and returns the first clean IP address.
func resolveOverlayHost(ctx context.Context, lh, hubDNS string) net.IP {
	servers := make([]string, 0, 2)
	if hubDNS = strings.TrimSpace(hubDNS); hubDNS != "" {
		servers = append(servers, hubDNS)
	}
	switch {
	case strings.HasSuffix(lh, ".ts.net"):
		servers = append(servers, netaddr.TailscaleQuad100Addr)
	case strings.HasSuffix(lh, ".et.net"):
		servers = append(servers, netaddr.EasyTierMagicDNSAddr)
	}
	for _, srv := range servers {
		dctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		ips, err := lookupDirectDNSAt(dctx, srv, lh)
		cancel()
		if err != nil {
			continue
		}
		for _, ip := range ips {
			if ip != nil && !netaddr.IsFakeIP(ip) && !netaddr.IsInvalidProxyOrReservedIP(ip) {
				return ip
			}
		}
	}
	return nil
}

// detectCleanDirectEndpoints enumerates proxy-clean local LAN, verified .local,
// and overlay endpoints via MyGo-Network/netaddr (filtering Clash/Mihomo/Sing-box
// TUNs, 198.18.0.0/15 Fake-IPs, cellular CGNAT, and 100.100.100.2 sentinels).
func detectCleanDirectEndpoints(ctx context.Context, hubStatus *bridge.Status) []string {
	eps := netaddr.DetectLocalEndpoints(ctx, kyokaiDefaultPort, hubStatus)
	if len(eps) == 0 {
		return nil
	}
	out := make([]string, 0, len(eps))
	for _, ep := range eps {
		out = append(out, ep.Addr)
	}
	return out
}
