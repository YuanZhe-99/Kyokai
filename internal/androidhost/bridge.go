package androidhost

import (
	"context"
	"encoding/json"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/androidbridge"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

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
		return androidbridge.ConnFromFD(fd, "kyokai-android-bridge")
	})

	netaddr.RegisterInterfaceProvider(func() ([]netaddr.InterfaceSnapshot, error) {
		raw := h.LinkSnapshotsJSON()
		if raw == "" {
			return nil, nil
		}
		var links []androidbridge.LinkSnapshot
		if err := json.Unmarshal([]byte(raw), &links); err != nil {
			return nil, err
		}
		return androidbridge.ToInterfaceSnapshots(links), nil
	})
}
