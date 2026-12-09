// Vendored from open-screen-sharing (https://github.com/nekohasekai/open-screen-sharing),
// internal/rfb/media/socket_windows.go, commit 5137abbc8f84eca12850de2a86dc0f6d5635c6eb.
// Copyright (C) 2026 nekohasekai. License: GPL-3.0-or-later, with the additional term that no
// derivative work may use the name of that application or imply association with it without
// prior consent. Modified by Kyokai: import paths, PacketConn tunnel UDP support.
package media

import (
	"net"
	"syscall"
	"unsafe"
)

var errPortUnreachable = syscall.WSAECONNRESET

// net.netFD.init disables SIO_UDP_CONNRESET on every UDP socket after the dialer's Control
// runs, so a connected leg never learns that the remote media port closed
// (https://go.dev/issue/5834).
func reportPortUnreachable(conn *net.UDPConn) error {
	rawConn, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var ctlErr error
	if err := rawConn.Control(func(fd uintptr) {
		enabled := uint32(1)
		var returned uint32
		ctlErr = syscall.WSAIoctl(syscall.Handle(fd), syscall.SIO_UDP_CONNRESET, (*byte)(unsafe.Pointer(&enabled)), uint32(unsafe.Sizeof(enabled)), nil, 0, &returned, nil, 0)
	}); err != nil {
		return err
	}
	return ctlErr
}
