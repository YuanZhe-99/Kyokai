//go:build !android

package androidhost

// RegisterNetworkBridge is a no-op outside Android, where desktop OS anchors,
// AF_UNIX sockets, and standard interface enumeration are used directly.
func RegisterNetworkBridge() {}
