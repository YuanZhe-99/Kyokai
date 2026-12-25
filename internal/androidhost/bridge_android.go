//go:build android

package androidhost

import "sync"

var registerOnce sync.Once

// RegisterNetworkBridge lazily constructs the Android Host native bridge once
// and registers MyGo-Network's Android NodeID consensus, Binder Os.socketpair
// bridge dialer, and ConnectivityManager interface provider hooks.
// Side effects: registers process-wide Android providers in MyGo-Network.
func RegisterNetworkBridge() {
	registerOnce.Do(func() {
		if h, err := NewHost(); err == nil && h != nil {
			RegisterHostBridge(h)
		}
	})
}
