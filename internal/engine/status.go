package engine

import "github.com/YuanZhe-99/Kyokai/internal/localapi"

// firstNetwork returns the public single-network view used by older clients and ctl.
// The first profile counts even when unjoined. An empty list must encode as [].
func firstNetwork(nets localapi.NetworkProfiles) *localapi.NetworkSettings {
	direct := nets.Direct
	view := &localapi.NetworkSettings{Servers: []string{}, Direct: &direct}
	if len(nets.Profiles) > 0 {
		first := nets.Profiles[0]
		view.Servers, view.Name = first.Servers, first.Name
		view.HasSecret, view.WeakSecret = first.HasSecret, first.WeakSecret
	}
	return view
}

// networkSummary combines public node snapshots in profile order for local API v2.
// The first online node supplies the address. Device positions and exact ties are stable.
func networkSummary(networks []localapi.NetworkState) localapi.NetworkNode {
	view := localapi.NetworkNode{State: "off"}
	positions := make(map[string]int)
	for _, n := range networks {
		switch n.State {
		case "online":
			if view.State != "online" {
				view.State, view.Error = "online", ""
				view.Address, view.NAT, view.ListenPort = n.Address, n.NAT, n.ListenPort
			}
		case "connecting":
			if view.State != "online" {
				view.State, view.Error = "connecting", ""
			}
		case "error":
			if view.State == "off" {
				view.State, view.Error = "error", n.Error
			}
		case "paused":
			// Paused by EasyTier MyGo duplicate-network arbitration: treated as
			// non-error idle for standalone EasyTier node summary.
		}
		for _, d := range n.Devices {
			i, seen := positions[d.DeviceID]
			if !seen {
				positions[d.DeviceID] = len(view.Devices)
				view.Devices = append(view.Devices, d)
				continue
			}
			old := view.Devices[i]
			direct, wasDirect := d.Path == "direct", old.Path == "direct"
			if direct && !wasDirect || direct == wasDirect && d.LatencyMS < old.LatencyMS {
				view.Devices[i] = d
			}
		}
	}
	return view
}
