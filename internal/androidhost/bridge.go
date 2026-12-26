package androidhost

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

type nodeIDListener struct {
	id uint64
	fn func(string)
}

type fgListener struct {
	id uint64
	fn func(bool)
}

var (
	bridgeMu         sync.Mutex
	bridgeOwner      *bridgeRegistration
	registeredHost   Host
	nodeIDWatchClose io.Closer
	fgWatchClose     io.Closer
	nextListenerID   uint64
	nodeIDListeners  []nodeIDListener
	fgListeners      []fgListener
	lastConvergedID  string
	lastForeground   = true
	hasForeground    bool
)

// bridgeRegistration scopes dial admission to one host and one awake period.
type bridgeRegistration struct {
	awake chan struct{}
}

func registerAndroidNodeIDProvider(h Host) {
	if h == nil {
		nodeid.RegisterAndroidProvider(nil)
		return
	}
	nodeid.RegisterAndroidProvider(func() (nodeid.NodeID, error) {
		hexID, err := h.ResolveNodeID()
		if err != nil {
			return nodeid.NodeID{}, err
		}
		return nodeid.Parse(hexID)
	})
}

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
	bridgeMu.Lock()
	prev := registeredHost
	if bridgeOwner != nil && bridgeOwner.awake != nil {
		bridgeClosing.Add(1)
		close(bridgeOwner.awake)
	} else {
		prev = nil
	}
	var owner *bridgeRegistration
	if h != nil {
		owner = &bridgeRegistration{awake: make(chan struct{})}
	}
	bridgeOwner = owner
	prevClose := nodeIDWatchClose
	prevFgClose := fgWatchClose
	nodeIDWatchClose = nil
	fgWatchClose = nil
	registeredHost = h
	if h == nil {
		bridge.RegisterPlatformDialer(nil)
		lastConvergedID = ""
		lastForeground = true
		hasForeground = false
	}
	bridgeMu.Unlock()
	if prev != nil {
		prev.CloseBridge()
		bridgeClosing.Add(-1)
	}
	if prevClose != nil {
		_ = prevClose.Close()
	}
	if prevFgClose != nil {
		_ = prevFgClose.Close()
	}

	if h == nil {
		nodeid.RegisterAndroidProvider(nil)
		netaddr.RegisterInterfaceProvider(nil)
		return
	}

	registerAndroidNodeIDProvider(h)
	closer := h.WatchNodeID(dispatchConvergedNodeID)
	fgCloser := h.WatchForeground(func(fg bool) { dispatchForegroundChanged(owner, fg) })
	bridgeMu.Lock()
	if bridgeOwner == owner {
		nodeIDWatchClose = closer
		fgWatchClose = fgCloser
		bridge.RegisterPlatformDialer(owner.dial)
	} else {
		bridgeMu.Unlock()
		if closer != nil {
			_ = closer.Close()
		}
		if fgCloser != nil {
			_ = fgCloser.Close()
		}
		return
	}
	bridgeMu.Unlock()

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

// dial retains the original no-argument Host ABI while bounding its caller's wait.
func (owner *bridgeRegistration) dial(ctx context.Context) (net.Conn, error) {
	bridgeMu.Lock()
	if bridgeOwner != owner || registeredHost == nil {
		bridgeMu.Unlock()
		return nil, bridge.ErrUnavailable
	}
	h, awake := registeredHost, owner.awake
	bridgeMu.Unlock()
	return dialBridgeFD(ctx, awake, func(_ int64) (net.Conn, error) {
		fd, err := h.OpenBridgeFD()
		if err != nil {
			return nil, err
		}
		return connFromFD(fd, "kyokai-android-bridge")
	}, h.CloseBridge)
}

// dispatchConvergedNodeID invalidates MyGo-Network/nodeid's cached LocalNodeID
// and fans out a converged 16-hex NodeID from Android's MyGoIdentityConsensus
// push listener to all registered Go subscribers.
func dispatchConvergedNodeID(raw string) {
	parsed, err := nodeid.Parse(raw)
	if err != nil {
		return
	}
	hexID := parsed.Hex()
	bridgeMu.Lock()
	h := registeredHost
	lastConvergedID = hexID
	listeners := make([]func(string), 0, len(nodeIDListeners))
	for _, l := range nodeIDListeners {
		listeners = append(listeners, l.fn)
	}
	bridgeMu.Unlock()
	if h != nil {
		registerAndroidNodeIDProvider(h)
	}
	for _, fn := range listeners {
		fn(hexID)
	}
}

// OnNodeIDConverged registers fn to be invoked whenever Android sibling
// identity consensus pushes an updated canonical 16-hex NodeID (including
// replaying any convergence event that fired before subscription).
// Returns an unsubscribe function.
func OnNodeIDConverged(fn func(nodeID string)) func() {
	if fn == nil {
		return func() {}
	}
	bridgeMu.Lock()
	nextListenerID++
	id := nextListenerID
	nodeIDListeners = append(nodeIDListeners, nodeIDListener{id: id, fn: fn})
	buffered := lastConvergedID
	bridgeMu.Unlock()
	if buffered != "" {
		go fn(buffered)
	}
	return func() {
		bridgeMu.Lock()
		for i, l := range nodeIDListeners {
			if l.id == id {
				nodeIDListeners = append(nodeIDListeners[:i], nodeIDListeners[i+1:]...)
				break
			}
		}
		bridgeMu.Unlock()
	}
}

// CloseBridge immediately unbinds any active Android ServiceConnection to
// EasyTier MyGo's BridgeService (invoked from bridge.Manager OnIdleSuspend).
// No-op on non-Android platforms or when no Android Host bridge is registered.
func CloseBridge() {
	bridgeMu.Lock()
	if bridgeOwner == nil || bridgeOwner.awake == nil {
		bridgeMu.Unlock()
		return
	}
	bridgeClosing.Add(1)
	defer bridgeClosing.Add(-1)
	close(bridgeOwner.awake)
	bridgeOwner.awake = nil
	h := registeredHost
	bridgeMu.Unlock()
	if h != nil {
		h.CloseBridge()
	}
}

// WakeBridge admits new opens after an explicit manager wake, including background activity.
func WakeBridge() {
	bridgeMu.Lock()
	if bridgeOwner != nil && bridgeOwner.awake == nil {
		bridgeOwner.awake = make(chan struct{})
	}
	bridgeMu.Unlock()
}

// dispatchForegroundChanged rejects callbacks from previously registered hosts.
func dispatchForegroundChanged(owner *bridgeRegistration, foreground bool) {
	bridgeMu.Lock()
	if owner != bridgeOwner {
		bridgeMu.Unlock()
		return
	}
	if foreground && owner.awake == nil {
		owner.awake = make(chan struct{})
	}
	lastForeground = foreground
	hasForeground = true
	listeners := make([]func(bool), 0, len(fgListeners))
	for _, l := range fgListeners {
		listeners = append(listeners, l.fn)
	}
	bridgeMu.Unlock()
	for _, fn := range listeners {
		fn(foreground)
	}
}

// OnForegroundChanged registers fn to be invoked whenever Android Activity
// foreground visibility changes (replaying the current state immediately if
// already observed). Returns an unsubscribe function.
func OnForegroundChanged(fn func(foreground bool)) func() {
	if fn == nil {
		return func() {}
	}
	bridgeMu.Lock()
	nextListenerID++
	id := nextListenerID
	fgListeners = append(fgListeners, fgListener{id: id, fn: fn})
	replay := hasForeground
	fg := lastForeground
	bridgeMu.Unlock()
	if replay {
		go fn(fg)
	}
	return func() {
		bridgeMu.Lock()
		for i, l := range fgListeners {
			if l.id == id {
				fgListeners = append(fgListeners[:i], fgListeners[i+1:]...)
				break
			}
		}
		bridgeMu.Unlock()
	}
}

// IsForeground reports the latest known Android Activity foreground state
// (defaults to true before lifecycle callbacks attach or outside Android).
func IsForeground() bool {
	bridgeMu.Lock()
	defer bridgeMu.Unlock()
	return lastForeground
}

// RefreshLocalNodeID re-runs Android sibling NodeID consensus when an Android
// Host bridge is registered — first re-registering the Android provider so
// MyGo-Network/nodeid's process-wide LocalNodeID cache is invalidated — and
// falls back to nodeid.LocalNodeID() on desktop platforms.
func RefreshLocalNodeID() (nodeid.NodeID, error) {
	bridgeMu.Lock()
	h := registeredHost
	bridgeMu.Unlock()
	if h != nil {
		registerAndroidNodeIDProvider(h)
		hexID, err := h.ResolveNodeID()
		if err != nil {
			return nodeid.NodeID{}, err
		}
		return nodeid.Parse(hexID)
	}
	return nodeid.LocalNodeID()
}
