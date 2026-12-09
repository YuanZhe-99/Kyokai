// Vendored from open-screen-sharing (https://github.com/nekohasekai/open-screen-sharing),
// internal/rfb/media/socket_other.go, commit 5137abbc8f84eca12850de2a86dc0f6d5635c6eb.
// Copyright (C) 2026 nekohasekai. License: GPL-3.0-or-later, with the additional term that no
// derivative work may use the name of that application or imply association with it without
// prior consent. Modified by Kyokai: import paths, PacketConn tunnel UDP support.
//go:build !windows

package media

import (
	"net"
	"syscall"
)

var errPortUnreachable = syscall.ECONNREFUSED

func reportPortUnreachable(*net.UDPConn) error {
	return nil
}
