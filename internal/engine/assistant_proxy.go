package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/endpoints"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// assistantProxy exposes a strictly loopback-only RFC 1928 SOCKS5 TCP+UDP server
// (127.0.0.1:<ephemeral>) for kyokai-core, translating both TCP CONNECT and
// UDP ASSOCIATE onto MyGo-Network's bridge.Client.OpenSOCKS5 stream (including
// portless in-band stream-framed UDP over Unix sockets and Android Os.socketpair).
type assistantProxy struct {
	addr   string
	ln     net.Listener
	open   dialer.ProxyConnOpener
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// startAssistantProxy binds an ephemeral loopback TCP listener and starts
// serving SOCKS5 TCP CONNECT and UDP ASSOCIATE requests bridged through open.
// Inputs: parent lifecycle context and bridge SOCKS5 stream opener.
// Returns: the running assistantProxy, or an error if loopback binding fails.
// Side effects: binds a local 127.0.0.1 TCP port until Close is called.
func startAssistantProxy(parent context.Context, open dialer.ProxyConnOpener) (*assistantProxy, error) {
	if open == nil {
		return nil, dialer.ErrNoProxy
	}
	ln, _, err := endpoints.ListenDynamicTCP("127.0.0.1", 0)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	p := &assistantProxy{
		addr:   ln.Addr().String(),
		ln:     ln,
		open:   open,
		ctx:    ctx,
		cancel: cancel,
	}
	p.wg.Add(1)
	go p.acceptLoop()
	return p, nil
}

// Addr returns the loopback host:port (127.0.0.1:<port>) served by this proxy.
func (p *assistantProxy) Addr() string {
	if p == nil {
		return ""
	}
	return p.addr
}

// Close shuts down the loopback SOCKS5 listener and waits for active sessions to exit.
func (p *assistantProxy) Close() error {
	if p == nil {
		return nil
	}
	p.cancel()
	err := p.ln.Close()
	p.wg.Wait()
	return err
}

// acceptLoop accepts loopback SOCKS5 client connections until closed.
func (p *assistantProxy) acceptLoop() {
	defer p.wg.Done()
	for {
		conn, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.wg.Add(1)
		go func(c net.Conn) {
			defer p.wg.Done()
			p.serveConn(c)
		}(conn)
	}
}

// serveConn executes one RFC 1928 NO-AUTH handshake and dispatches CONNECT or UDP ASSOCIATE.
func (p *assistantProxy) serveConn(conn net.Conn) {
	defer conn.Close()
	stop := context.AfterFunc(p.ctx, func() { _ = conn.Close() })
	defer stop()

	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	var hdr [2]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil || hdr[0] != 0x05 {
		return
	}
	nMethods := int(hdr[1])
	if nMethods == 0 {
		return
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(conn, methods); err != nil {
		return
	}
	noAuth := false
	for _, m := range methods {
		if m == 0x00 {
			noAuth = true
			break
		}
	}
	if !noAuth {
		_, _ = conn.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	var reqHdr [4]byte
	if _, err := io.ReadFull(conn, reqHdr[:]); err != nil || reqHdr[0] != 0x05 || reqHdr[2] != 0x00 {
		return
	}
	cmd, atyp := reqHdr[1], reqHdr[3]
	host, port, err := readSOCKS5Target(conn, atyp)
	if err != nil {
		writeSOCKS5Reply(conn, 0x08, net.IPv4zero, 0)
		return
	}
	_ = conn.SetDeadline(time.Time{})

	switch cmd {
	case 0x01:
		p.handleConnect(conn, host, port)
	case 0x03:
		p.handleUDPAssociate(conn)
	default:
		writeSOCKS5Reply(conn, 0x07, net.IPv4zero, 0)
	}
}

// handleConnect tunnels one RFC 1928 TCP CONNECT request through bridge.proxy.socks5.
func (p *assistantProxy) handleConnect(client net.Conn, host string, port uint16) {
	if isBlockedProxyTarget(host) {
		writeSOCKS5Reply(client, 0x02, net.IPv4zero, 0)
		return
	}
	dialCtx, cancel := context.WithTimeout(p.ctx, 15*time.Second)
	defer cancel()
	upstream, err := dialer.DialSOCKS5TCP(dialCtx, p.open, host, port)
	if err != nil {
		writeSOCKS5Reply(client, 0x05, net.IPv4zero, 0)
		return
	}
	defer upstream.Close()
	if err := writeSOCKS5Reply(client, 0x00, net.IPv4(127, 0, 0, 1), 0); err != nil {
		return
	}
	spliceConns(p.ctx, client, upstream)
}

// associationSource owns one return path per control stream. Only valid frames may claim it.
type associationSource struct{ atomic.Pointer[netip.AddrPort] }

// accept binds or checks the canonical peer without allowing a later datagram to redirect replies.
func (s *associationSource) accept(ap netip.AddrPort) bool {
	if !ap.IsValid() || ap.Port() == 0 || ap.Addr().IsUnspecified() || ap.Addr().IsMulticast() {
		return false
	}
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	if s.Load() == nil {
		s.CompareAndSwap(nil, &ap)
	}
	return *s.Load() == ap
}

// handleUDPAssociate exposes a local 127.0.0.1 UDP relay socket to kyokai-core
// and shuttles RFC 1928 UDP datagrams bidirectionally over dialer.DialSOCKS5UDP
// (supporting both standard UDP relays and portless stream-framed UDP).
func (p *assistantProxy) handleUDPAssociate(ctrl net.Conn) {
	dialCtx, cancel := context.WithTimeout(p.ctx, 15*time.Second)
	upstream, err := dialer.DialSOCKS5UDP(dialCtx, p.open, netip.AddrPort{})
	cancel()
	if err != nil {
		writeSOCKS5Reply(ctrl, 0x01, net.IPv4zero, 0)
		return
	}
	defer upstream.Close()

	localUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		writeSOCKS5Reply(ctrl, 0x01, net.IPv4zero, 0)
		return
	}
	defer localUDP.Close()

	udpAddr := localUDP.LocalAddr().(*net.UDPAddr)
	if err := writeSOCKS5Reply(ctrl, 0x00, net.IPv4(127, 0, 0, 1), uint16(udpAddr.Port)); err != nil {
		return
	}

	var peerAddr associationSource
	controller, ok := ctrl.RemoteAddr().(*net.TCPAddr)
	if !ok || !controller.IP.IsLoopback() {
		return
	}
	assocCtx, assocCancel := context.WithCancel(p.ctx)
	defer assocCancel()

	var wg sync.WaitGroup
	// Local kyokai-core UDP socket -> hub SOCKS5 UDP association.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer assocCancel()
		buf := make([]byte, 65535)
		for {
			n, from, rerr := localUDP.ReadFromUDP(buf)
			if rerr != nil {
				return
			}
			if from == nil || !from.IP.Equal(controller.IP) {
				continue
			}
			ip, host, port, payload, perr := dialer.ParseSOCKS5UDPFrame(buf[:n])
			if perr != nil || port == 0 {
				continue
			}
			if ip.IsValid() {
				if isBlockedProxyIP(ip) || !peerAddr.accept(from.AddrPort()) {
					continue
				}
				if _, werr := upstream.WriteToAddr(payload, netip.AddrPortFrom(ip.Unmap(), port)); werr != nil {
					return
				}
			} else if host != "" {
				if isBlockedProxyTarget(host) || !peerAddr.accept(from.AddrPort()) {
					continue
				}
				if _, werr := upstream.WriteToHost(payload, host, port); werr != nil {
					return
				}
			}
		}
	}()

	// Hub SOCKS5 UDP association -> local kyokai-core UDP socket.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer assocCancel()
		buf := make([]byte, 65535)
		for {
			n, src, rerr := upstream.ReadFromAddr(buf)
			if rerr != nil {
				return
			}
			dst := peerAddr.Load()
			if dst == nil {
				continue
			}
			frame, ferr := dialer.EncodeSOCKS5UDPFrame(src.Addr(), "", src.Port(), buf[:n])
			if ferr != nil {
				continue
			}
			if _, werr := localUDP.WriteToUDPAddrPort(frame, *dst); werr != nil {
				return
			}
		}
	}()

	// RFC 1928: closing the TCP control channel terminates the UDP association.
	go func() {
		var b [1]byte
		_, _ = ctrl.Read(b[:])
		assocCancel()
	}()

	<-assocCtx.Done()
	_ = localUDP.Close()
	_ = upstream.Close()
	_ = ctrl.Close()
	wg.Wait()
}

// readSOCKS5Target reads an RFC 1928 address and big-endian uint16 port.
func readSOCKS5Target(r io.Reader, atyp byte) (string, uint16, error) {
	var host string
	switch atyp {
	case 0x01:
		var ip [4]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(ip[:]).String()
	case 0x04:
		var ip [16]byte
		if _, err := io.ReadFull(r, ip[:]); err != nil {
			return "", 0, err
		}
		host = net.IP(ip[:]).String()
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(r, l[:]); err != nil {
			return "", 0, err
		}
		if l[0] == 0 {
			return "", 0, errors.New("empty domain")
		}
		d := make([]byte, l[0])
		if _, err := io.ReadFull(r, d); err != nil {
			return "", 0, err
		}
		host = string(d)
	default:
		return "", 0, fmt.Errorf("unsupported atyp 0x%02x", atyp)
	}
	var p [2]byte
	if _, err := io.ReadFull(r, p[:]); err != nil {
		return "", 0, err
	}
	return host, binary.BigEndian.Uint16(p[:]), nil
}

// writeSOCKS5Reply writes one RFC 1928 IPv4 reply header.
func writeSOCKS5Reply(w io.Writer, rep byte, ip net.IP, port uint16) error {
	v4 := ip.To4()
	if v4 == nil {
		v4 = net.IPv4zero.To4()
	}
	var out [10]byte
	out[0] = 0x05
	out[1] = rep
	out[2] = 0x00
	out[3] = 0x01
	copy(out[4:8], v4)
	binary.BigEndian.PutUint16(out[8:10], port)
	_, err := w.Write(out[:])
	return err
}

// isBlockedProxyTarget reports whether host is a proxy Fake-IP or EasyTier Fusion sentinel.
func isBlockedProxyTarget(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return netaddr.IsFakeIP(ip) || netaddr.IsEasyTierSentinelIP(ip)
	}
	return false
}

// isBlockedProxyIP reports whether ip is a proxy Fake-IP or EasyTier Fusion sentinel.
func isBlockedProxyIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	std := net.IP(ip.Unmap().AsSlice())
	return netaddr.IsFakeIP(std) || netaddr.IsEasyTierSentinelIP(std)
}

// spliceConns copies bytes bidirectionally between a and b until either fails or ctx ends.
func spliceConns(ctx context.Context, a, b net.Conn) {
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = a.Close()
			_ = b.Close()
		case <-done:
		}
	}()
	var wg sync.WaitGroup
	wg.Add(2)
	cp := func(dst, src net.Conn) {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
		}
	}
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	close(done)
}

// forwardStreamToLoopback forwards one inbound virtual TCP stream from
// bridge.ListenInbound to kyokai-core's loopback listener on 127.0.0.1:<port>.
func forwardStreamToLoopback(ctx context.Context, remote net.Conn, port uint16) {
	defer remote.Close()
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	local, err := (&net.Dialer{}).DialContext(dialCtx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	cancel()
	if err != nil {
		return
	}
	defer local.Close()
	spliceConns(ctx, remote, local)
}

// forwardUDPStreamToLoopback bridges one inbound virtual UDP stream (carrying
// length-prefixed RFC 1928 UDP frames from bridge.ListenInbound) to kyokai-core's
// local UDP listener on 127.0.0.1:<port>.
func forwardUDPStreamToLoopback(ctx context.Context, stream net.Conn, port uint16) {
	defer stream.Close()
	dstAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}
	localUDP, err := net.DialUDP("udp4", nil, dstAddr)
	if err != nil {
		return
	}
	defer localUDP.Close()

	var peerAddr associationSource
	fctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	// Virtual stream -> kyokai-core loopback UDP.
	go func() {
		defer wg.Done()
		defer cancel()
		for {
			raw, rerr := dialer.ReadStreamUDPFrame(stream)
			if rerr != nil {
				return
			}
			ip, _, srcPort, payload, perr := dialer.ParseSOCKS5UDPFrame(raw)
			if perr != nil {
				continue
			}
			if !peerAddr.accept(netip.AddrPortFrom(ip, srcPort)) {
				continue
			}
			if _, werr := localUDP.Write(payload); werr != nil {
				return
			}
		}
	}()
	// kyokai-core loopback UDP -> virtual stream.
	go func() {
		defer wg.Done()
		defer cancel()
		buf := make([]byte, 65535)
		for {
			n, rerr := localUDP.Read(buf)
			if rerr != nil {
				return
			}
			var srcIP netip.Addr
			var srcPort uint16
			if ap := peerAddr.Load(); ap != nil {
				srcIP, srcPort = ap.Addr(), ap.Port()
			} else {
				continue
			}
			frame, ferr := dialer.EncodeSOCKS5UDPFrame(srcIP, "", srcPort, buf[:n])
			if ferr != nil {
				continue
			}
			if werr := dialer.WriteStreamUDPFrame(stream, frame); werr != nil {
				return
			}
		}
	}()

	<-fctx.Done()
	_ = stream.Close()
	_ = localUDP.Close()
	wg.Wait()
}
