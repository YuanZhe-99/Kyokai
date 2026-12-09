// Vendored from open-screen-sharing (https://github.com/nekohasekai/open-screen-sharing),
// internal/rfb/media/socket.go, commit 5137abbc8f84eca12850de2a86dc0f6d5635c6eb.
// Copyright (C) 2026 nekohasekai. License: GPL-3.0-or-later, with the additional term that no
// derivative work may use the name of that application or imply association with it without
// prior consent. Modified by Kyokai: stdlib PacketConn wrapper supporting tunnel UDP legs.

package media

import (
	"context"
	"net"
	"net/netip"
)

// udpPacketConn adapts a connected *net.UDPConn to net.PacketConn so direct
// LAN tests and Kyokai tunnel UDP legs share one uniform packet transport.
type udpPacketConn struct {
	*net.UDPConn
	remote *net.UDPAddr
}

func (u *udpPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, err := u.UDPConn.Read(p)
	return n, u.remote, err
}

func (u *udpPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	return u.UDPConn.Write(p)
}

func dialLeg(local netip.Addr, remote netip.AddrPort, receiveBuffer int) (net.PacketConn, error) {
	dialer := net.Dialer{
		LocalAddr: net.UDPAddrFromAddrPort(netip.AddrPortFrom(local, remote.Port())),
	}
	conn, err := dialer.DialContext(context.Background(), "udp", remote.String())
	if err != nil {
		return nil, err
	}
	udpConn := conn.(*net.UDPConn)
	if err := reportPortUnreachable(udpConn); err != nil {
		_ = udpConn.Close()
		return nil, err
	}
	_ = udpConn.SetReadBuffer(receiveBuffer)
	return &udpPacketConn{
		UDPConn: udpConn,
		remote:  net.UDPAddrFromAddrPort(remote),
	}, nil
}
