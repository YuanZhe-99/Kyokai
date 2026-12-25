package androidhost

import (
	"context"
	"encoding/json"
	"net"
	"strings"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// androidLinkSnapshot mirrors the JSON schema produced by MyGoNetworkSnapshot.kt
// on Android 11+ (targetSdk 36) without importing MyGo-Network/androidbridge
// (whose mygo-plugin.json conflicts with Kyokai's //mygo:native Kotlin module).
type androidLinkSnapshot struct {
	Name         string   `json:"name"`
	Up           bool     `json:"up"`
	Loopback     bool     `json:"loopback"`
	PointToPoint bool     `json:"point_to_point"`
	HasHWAddr    bool     `json:"has_hw_addr"`
	Cellular     bool     `json:"cellular,omitempty"`
	CIDRs        []string `json:"cidrs"`
}

// toInterfaceSnapshots converts ConnectivityManager JSON link snapshots into
// netaddr.InterfaceSnapshot entries for proxy TUN / cellular / sentinel filtering.
func toInterfaceSnapshots(links []androidLinkSnapshot) []netaddr.InterfaceSnapshot {
	out := make([]netaddr.InterfaceSnapshot, 0, len(links))
	for _, l := range links {
		var flags net.Flags
		if l.Up {
			flags |= net.FlagUp
		}
		if l.Loopback {
			flags |= net.FlagLoopback
		}
		if l.PointToPoint && !l.Cellular {
			flags |= net.FlagPointToPoint
		} else if !l.Loopback {
			flags |= net.FlagBroadcast
		}
		var addrs []net.IPNet
		for _, cidr := range l.CIDRs {
			cidr = strings.TrimSpace(cidr)
			if cidr == "" {
				continue
			}
			ip, ipNet, err := net.ParseCIDR(cidr)
			if err != nil || ip == nil || ipNet == nil {
				continue
			}
			addrs = append(addrs, net.IPNet{IP: ip, Mask: ipNet.Mask})
		}
		out = append(out, netaddr.InterfaceSnapshot{
			Name:      strings.TrimSpace(l.Name),
			Flags:     flags,
			HasHWAddr: l.HasHWAddr,
			Cellular:  l.Cellular,
			Addrs:     addrs,
		})
	}
	return out
}

// RegisterHostBridge wires h into MyGo-Network's global Android hooks for
// unified NodeID consensus (nodeid), Binder Os.socketpair App Network Assistant
// transport (bridge), and Android 11+ ConnectivityManager interface snapshots
// (netaddr). Passing nil clears all three hooks.
// Inputs: h is the Android native Host bridge, or nil to unregister.
// Side effects: updates global providers in nodeid, bridge, and netaddr.
func RegisterHostBridge(h Host) {
	if h == nil {
		nodeid.RegisterAndroidProvider(nil)
		bridge.RegisterPlatformDialer(nil)
		netaddr.RegisterInterfaceProvider(nil)
		return
	}

	nodeid.RegisterAndroidProvider(func() (nodeid.NodeID, error) {
		hexID, err := h.ResolveNodeID()
		if err != nil {
			return nodeid.NodeID{}, err
		}
		return nodeid.Parse(hexID)
	})

	bridge.RegisterPlatformDialer(func(_ context.Context) (net.Conn, error) {
		fd, err := h.OpenBridgeFD()
		if err != nil {
			return nil, err
		}
		return connFromFD(fd, "kyokai-android-bridge")
	})

	netaddr.RegisterInterfaceProvider(func() ([]netaddr.InterfaceSnapshot, error) {
		raw := h.LinkSnapshotsJSON()
		if raw == "" {
			return nil, nil
		}
		var links []androidLinkSnapshot
		if err := json.Unmarshal([]byte(raw), &links); err != nil {
			return nil, err
		}
		return toInterfaceSnapshots(links), nil
	})
}
