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

// detectLocalEndpoints is overridden in unit tests to verify local endpoint propagation.
var detectLocalEndpoints = netaddr.DetectLocalEndpoints

// directURLSchemes lists the URL schemes accepted anywhere a direct address or
// route is entered.
var directURLSchemes = []string{"https://", "http://", "tcp://", "kyokai://"}

// stripDirectURLScheme strips an optional supported URL scheme (http://,
// https://, tcp://, kyokai://) and any trailing /path, ?query, or #fragment.
// Unsupported schemes (containing "://"), userinfo ("@"), and non-URL slashes
// (such as CIDR prefixes) are rejected.
func stripDirectURLScheme(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("address missing")
	}
	ls := strings.ToLower(s)
	hadScheme := false
	for _, scheme := range directURLSchemes {
		if strings.HasPrefix(ls, scheme) {
			s = s[len(scheme):]
			hadScheme = true
			break
		}
	}
	if !hadScheme && strings.Contains(s, "://") {
		return "", fmt.Errorf("unsupported URL scheme in %q", raw)
	}
	if hadScheme {
		if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
			s = s[:idx]
		}
		if s == "" || strings.Contains(s, "@") {
			return "", fmt.Errorf("invalid address %q", raw)
		}
		return s, nil
	}
	if strings.ContainsAny(s, "/?#@") {
		return "", fmt.Errorf("invalid address %q", raw)
	}
	return s, nil
}

// isBareOverlayZone reports whether host is a bare DNS zone suffix or local
// loopback alias rather than a connectable host FQDN, delegating overlay zone
// checks to MyGo-Network v0.1.4's netaddr.IsBareOverlayZone.
func isBareOverlayZone(host string) bool {
	if netaddr.IsBareOverlayZone(host) {
		return true
	}
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	for _, l := range strings.Split(h, ".") {
		if l == "" {
			return true
		}
	}
	return false
}

// formatDirectAddress formats a validated host and port as "host" when port is
// Kyokai's default 47310, or "host:port" / "[ipv6]:port" otherwise.
func formatDirectAddress(host, port string) string {
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			host = v4.String()
		} else {
			host = ip.String()
		}
	} else {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
	}
	if port == "" || port == kyokaiDefaultPort {
		return host
	}
	return net.JoinHostPort(host, port)
}

// sanitizeDirectAddress validates and normalizes a direct host, IP, or URL
// (http://, https://, tcp://, kyokai://, stripping scheme and trailing /path)
// against proxy Fake-IP (198.18.0.0/15), EasyTier MyGo Fusion sentinels, and
// bare overlay zone suffixes. When resolveDNS is true, overlay hostnames
// (.ts.net, .et.net, .mygo.internal) and Fake-IP-poisoned lookups fall back to
// direct Hub DNS or MagicDNS (100.100.100.53 / 100.100.100.100 / 100.100.100.101).
// Inputs: ctx, raw user address or URL, optional hubDNS server ("ip:port"), resolveDNS flag.
// Returns: canonical host or host:port suitable for kyokai-core dialing or storage, or an error.
func sanitizeDirectAddress(ctx context.Context, raw, hubDNS string, resolveDNS bool) (string, error) {
	authority, err := stripDirectURLScheme(raw)
	if err != nil {
		return "", err
	}
	norm := netaddr.NormalizeAddress(authority, kyokaiDefaultPort)
	if norm == "" {
		return "", fmt.Errorf("invalid address %q", strings.TrimSpace(raw))
	}
	host, port, err := net.SplitHostPort(norm)
	if err != nil {
		return "", fmt.Errorf("invalid address %q", strings.TrimSpace(raw))
	}
	canonical := formatDirectAddress(host, port)
	if ip := net.ParseIP(host); ip != nil {
		if netaddr.IsFakeIP(ip) {
			return "", fmt.Errorf("%w: %s", dialer.ErrFakeIPBlocked, host)
		}
		if netaddr.IsEasyTierSentinelIP(ip) {
			return "", fmt.Errorf("address %s is an internal overlay sentinel and cannot be dialed directly", host)
		}
		return canonical, nil
	}

	lh := strings.ToLower(strings.TrimSuffix(host, "."))
	if isBareOverlayZone(lh) {
		return "", fmt.Errorf("address %q is a bare DNS zone suffix, not a host address", strings.TrimSpace(raw))
	}
	if !resolveDNS {
		return canonical, nil
	}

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
		if !netaddr.IsInvalidProxyOrReservedIP(ip) && !netaddr.IsEasyTierSentinelIP(ip) {
			// System resolver returned a clean real IP. For .local / general
			// hostnames keep the canonical host string; for overlay names use
			// the resolved IP when system lookup was poisoned or to bypass proxy TUNs.
			if !sawFake && !isOverlaySuffix {
				return canonical, nil
			}
			return formatDirectAddress(ip.String(), port), nil
		}
	}

	if isOverlaySuffix {
		if resolved := resolveOverlayHost(ctx, lh, hubDNS); resolved != nil {
			return formatDirectAddress(resolved.String(), port), nil
		}
	}
	if sawFake {
		return "", fmt.Errorf("%w: %s", dialer.ErrFakeIPBlocked, host)
	}
	if isMDNS {
		return canonical, nil
	}
	return canonical, nil
}

// sanitizeAnnouncedAddress validates and normalizes an optional external DDNS
// hostname, IP, or URL configured under ByAddress.Announced, rejecting loopback,
// link-local, Fake-IP, overlay sentinels, and bare zone suffixes.
func sanitizeAnnouncedAddress(raw string) (string, error) {
	clean, err := sanitizeDirectAddress(context.Background(), raw, "", false)
	if err != nil {
		return "", err
	}
	host := clean
	if h, _, splitErr := net.SplitHostPort(clean); splitErr == nil {
		host = h
	}
	if ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")); ip != nil {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() ||
			netaddr.IsInvalidProxyOrReservedIP(ip) || netaddr.IsEasyTierSentinelIP(ip) {
			return "", fmt.Errorf("address %s cannot be announced as a direct endpoint", host)
		}
	}
	return clean, nil
}

// resolveOverlayHost queries direct Hub DNS, EasyTier MyGo unified DNS,
// Tailscale Quad100, or EasyTier MagicDNS for an overlay FQDN and returns the
// first clean IP address.
func resolveOverlayHost(ctx context.Context, lh, hubDNS string) net.IP {
	servers := make([]string, 0, 3)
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
			if ip != nil && !netaddr.IsFakeIP(ip) && !netaddr.IsInvalidProxyOrReservedIP(ip) && !netaddr.IsEasyTierSentinelIP(ip) {
				return ip
			}
		}
	}
	return nil
}

// detectCleanDirectEndpoints enumerates proxy-clean local LAN, verified .local,
// and EasyTier/Tailscale overlay IPs and domains via MyGo-Network/netaddr
// (filtering proxy TUNs, 198.18.0.0/15 Fake-IPs, cellular CGNAT, Hyper-V host
// switches, EasyTier Fusion sentinels, and bare zone suffixes, while ALWAYS
// preserving EasyTier/Tailscale IPs and *.ts.net/*.et.net FQDNs even when
// EasyTier MyGo Assistant is active).
func detectCleanDirectEndpoints(ctx context.Context, hubStatus *bridge.Status) []string {
	eps := detectLocalEndpoints(ctx, kyokaiDefaultPort, hubStatus)
	if len(eps) == 0 {
		return nil
	}
	universal := make([]string, 0, len(eps))
	mygoScoped := make([]string, 0, len(eps))
	seen := make(map[string]bool, len(eps))
	for _, ep := range eps {
		clean, err := sanitizeAnnouncedAddress(ep.Addr)
		if err != nil {
			continue
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		host := clean
		if h, _, splitErr := net.SplitHostPort(clean); splitErr == nil {
			host = h
		}
		// Keep universal LAN/mDNS/Tailscale/EasyTier IPs and *.ts.net/*.et.net
		// FQDNs ahead of *.mygo.internal so standalone remote peers without
		// EasyTier MyGo are never truncated by the 12-entry cap.
		if strings.HasSuffix(strings.ToLower(host), ".mygo.internal") {
			mygoScoped = append(mygoScoped, clean)
		} else {
			universal = append(universal, clean)
		}
	}
	return append(universal, mygoScoped...)
}
