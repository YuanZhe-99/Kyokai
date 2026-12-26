package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
)

// proxyBridgeHandler implements a real SOCKS5 TCP CONNECT + portless stream-framed
// UDP ASSOCIATE (BND.PORT=0, matching Android android_userspace / Unix bridge.sock)
// plus ListenInbound forwarding over bridge.Server.
type proxyBridgeHandler struct {
	fakeBridgeHandler
	inboundCh chan net.Conn
}

func (p *proxyBridgeHandler) HandleSOCKS5(ctx context.Context, _ bridge.Caller, conn net.Conn) error {
	defer conn.Close()
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 0x05 {
		return err
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(conn, methods); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return err
	}
	var req [4]byte
	if _, err := io.ReadFull(conn, req[:]); err != nil || req[0] != 0x05 {
		return err
	}
	host, port, err := readSOCKS5Target(conn, req[3])
	if err != nil {
		return err
	}
	switch req[1] {
	case 0x01: // TCP CONNECT
		target, derr := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, itoa(port)))
		if derr != nil {
			_ = writeSOCKS5Reply(conn, 0x05, net.IPv4zero, 0)
			return derr
		}
		defer target.Close()
		if err := writeSOCKS5Reply(conn, 0x00, net.IPv4(127, 0, 0, 1), 0); err != nil {
			return err
		}
		spliceConns(ctx, conn, target)
		return nil

	case 0x03: // Portless stream-framed UDP ASSOCIATE (BND.ADDR=0.0.0.0, BND.PORT=0)
		if err := writeSOCKS5Reply(conn, 0x00, net.IPv4zero, 0); err != nil {
			return err
		}
		udpSock, uerr := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
		if uerr != nil {
			return uerr
		}
		defer udpSock.Close()
		uctx, ucancel := context.WithCancel(ctx)
		defer ucancel()

		// Stream -> real UDP echo server.
		go func() {
			defer ucancel()
			for {
				raw, rerr := dialer.ReadStreamUDPFrame(conn)
				if rerr != nil {
					return
				}
				ip, _, dport, payload, perr := dialer.ParseSOCKS5UDPFrame(raw)
				if perr != nil || !ip.IsValid() {
					continue
				}
				_, _ = udpSock.WriteToUDP(payload, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip.Unmap(), dport)))
			}
		}()

		// Real UDP echo server -> stream.
		buf := make([]byte, 4096)
		for uctx.Err() == nil {
			_ = udpSock.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
			n, from, rerr := udpSock.ReadFromUDP(buf)
			if rerr != nil {
				if ne, ok := rerr.(net.Error); ok && ne.Timeout() {
					continue
				}
				return nil
			}
			ap := from.AddrPort()
			frame, ferr := dialer.EncodeSOCKS5UDPFrame(ap.Addr(), "", ap.Port(), buf[:n])
			if ferr != nil {
				continue
			}
			if werr := dialer.WriteStreamUDPFrame(conn, frame); werr != nil {
				return werr
			}
		}
		return nil
	}
	return nil
}

func (p *proxyBridgeHandler) HandleListenAccept(ctx context.Context, _ bridge.Caller, _ string, req bridge.ListenRequest, bridgeConn net.Conn) error {
	if req.Proto == "udp" {
		return &bridge.APIError{Code: bridge.CodeUnsupported, Message: "tcp only"}
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case peer := <-p.inboundCh:
		defer peer.Close()
		hdr := bridge.ForwardHeader{
			Service:    req.Service,
			Proto:      "tcp",
			LocalPort:  req.Port,
			RemoteAddr: "10.126.126.99:55555",
		}
		if err := bridge.WriteForwardAck(bridgeConn, hdr); err != nil {
			return err
		}
		spliceConns(ctx, bridgeConn, peer)
		return nil
	}
}

func itoa(v uint16) string {
	var b [6]byte
	i := len(b)
	if v == 0 {
		return "0"
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

// TestAssistantProxyTCPAndPortlessUDP verifies that assistantProxy bridges both
// RFC 1928 TCP CONNECT and UDP ASSOCIATE onto bridge.Client.OpenSOCKS5 (including
// portless stream-framed UDP matching Android Clash-coexistence mode) while
// blocking Fake-IP and Fusion sentinel targets.
func TestAssistantProxyTCPAndPortlessUDP(t *testing.T) {
	// 1. Start a local TCP echo server.
	tcpEcho, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpEcho.Close()
	go func() {
		for {
			c, aerr := tcpEcho.Accept()
			if aerr != nil {
				return
			}
			go func(cn net.Conn) {
				defer cn.Close()
				_, _ = io.Copy(cn, cn)
			}(c)
		}
	}()

	// 2. Start a local UDP echo server.
	udpEcho, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer udpEcho.Close()
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, rerr := udpEcho.ReadFromUDP(buf)
			if rerr != nil {
				return
			}
			_, _ = udpEcho.WriteToUDP(buf[:n], from)
		}
	}()

	// 3. Start bridge server + assistantProxy.
	ph := &proxyBridgeHandler{inboundCh: make(chan net.Conn, 2)}
	client, _ := startFakeBridge(t, ph)
	proxy, err := startAssistantProxy(context.Background(), client.OpenSOCKS5)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// 4. Test TCP CONNECT through assistantProxy -> bridge.OpenSOCKS5 -> tcpEcho.
	tcpAddr := tcpEcho.Addr().(*net.TCPAddr)
	conn, err := dialer.DialSOCKS5TCP(context.Background(), dialer.TCPProxyOpener(proxy.Addr(), nil), "127.0.0.1", uint16(tcpAddr.Port))
	if err != nil {
		t.Fatalf("TCP CONNECT via assistantProxy failed: %v", err)
	}
	if _, err := conn.Write([]byte("kyokai-tcp-ok")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 13)
	if _, err := io.ReadFull(conn, got); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if string(got) != "kyokai-tcp-ok" {
		t.Fatalf("TCP echo = %q, want kyokai-tcp-ok", got)
	}

	// 5. Test UDP ASSOCIATE (standard local UDP relay -> portless stream-framed bridge UDP -> udpEcho).
	udpAddr := udpEcho.LocalAddr().(*net.UDPAddr)
	udpTarget := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(udpAddr.Port))
	s5u, err := dialer.DialSOCKS5UDP(context.Background(), dialer.TCPProxyOpener(proxy.Addr(), nil), udpTarget)
	if err != nil {
		t.Fatalf("UDP ASSOCIATE via assistantProxy failed: %v", err)
	}
	defer s5u.Close()
	if s5u.StreamMode() {
		t.Fatal("expected assistantProxy to expose standard local UDP relay to kyokai-core")
	}
	if _, err := s5u.Write([]byte("kyokai-quic-udp")); err != nil {
		t.Fatal(err)
	}
	_ = s5u.SetReadDeadline(time.Now().Add(2 * time.Second))
	respBuf := make([]byte, 64)
	n, src, err := s5u.ReadFromAddr(respBuf)
	if err != nil {
		t.Fatalf("UDP read via assistantProxy failed: %v", err)
	}
	if string(respBuf[:n]) != "kyokai-quic-udp" || src.Port() != uint16(udpAddr.Port) {
		t.Fatalf("UDP echo = (%q, %v), want (kyokai-quic-udp, port %d)", respBuf[:n], src, udpAddr.Port)
	}

	// 6. Verify Fake-IP and Fusion sentinel TCP targets are blocked with reply code 0x02.
	for _, blocked := range []string{"198.18.0.10", "100.100.100.2"} {
		rawConn, err := net.DialTimeout("tcp", proxy.Addr(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = rawConn.Write([]byte{0x05, 0x01, 0x00})
		var m [2]byte
		_, _ = io.ReadFull(rawConn, m[:])
		ip4 := net.ParseIP(blocked).To4()
		req := []byte{0x05, 0x01, 0x00, 0x01, ip4[0], ip4[1], ip4[2], ip4[3], 0, 0}
		binary.BigEndian.PutUint16(req[8:10], 47310)
		_, _ = rawConn.Write(req)
		var rep [10]byte
		_, _ = io.ReadFull(rawConn, rep[:])
		_ = rawConn.Close()
		if rep[1] != 0x02 {
			t.Fatalf("expected SOCKS5 reply 0x02 for blocked target %s, got 0x%02x", blocked, rep[1])
		}
	}

	// 7. Verify inbound virtual stream forwarding to loopback TCP listener.
	c1, c2 := net.Pipe()
	ph.inboundCh <- c2
	ln := client.ListenInbound(context.Background(), bridge.ListenRequest{
		AppID: kyokaiAppID, Service: kyokaiServiceName, Port: uint16(tcpAddr.Port), Proto: "tcp",
	})
	defer ln.Close()
	accepted, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	go forwardStreamToLoopback(context.Background(), accepted, uint16(tcpAddr.Port))

	if _, err := c1.Write([]byte("inbound-virtual")); err != nil {
		t.Fatal(err)
	}
	inReply := make([]byte, 15)
	if _, err := io.ReadFull(c1, inReply); err != nil {
		t.Fatal(err)
	}
	_ = c1.Close()
	if !bytes.Equal(inReply, []byte("inbound-virtual")) {
		t.Fatalf("inbound forward reply = %q, want inbound-virtual", inReply)
	}
}

// TestAssociationSource rejects invalid senders and keeps each direction bound to its first valid peer.
func TestAssociationSource(t *testing.T) {
	var one, two associationSource
	a := netip.MustParseAddrPort("127.0.0.1:30501")
	b := netip.MustParseAddrPort("127.0.0.1:30502")
	if one.accept(netip.AddrPort{}) || one.accept(netip.AddrPortFrom(a.Addr(), 0)) {
		t.Fatal("invalid endpoint claimed association")
	}
	if !one.accept(a) || !two.accept(b) || one.accept(b) || two.accept(a) || !one.accept(a) {
		t.Fatal("association changed owner")
	}
	if *one.Load() != a || *two.Load() != b {
		t.Fatal("wrong reply path")
	}
}
