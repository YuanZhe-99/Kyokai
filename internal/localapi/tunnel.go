package localapi

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"
)

// PacketTunnel is the packet kind of a tunnel's bytes, both ways
// (doc/en-us/remote-services.md).
const PacketTunnel byte = 14

// PacketTunnelUDP is the packet kind of a VNC tunnel's loopback UDP datagrams
// (`[18][leg: u8][port_be: u16][payload...]`).
const PacketTunnelUDP byte = 18

// maxTunnelUDPLegs is the maximum number of loopback UDP legs per VNC tunnel.
const maxTunnelUDPLegs = 2

// TunnelWait is how long the engine waits for the host to admit a tunnel
// (its user may be asked) before it answers tunnel.open.
const TunnelWait = 90 * time.Second

// tunnelPiece is the most bytes one tunnel packet carries.
const tunnelPiece = 64 << 10

// Tunnel opens a tunnel to a device's own service (RequestTunnelOpen) and
// returns its bytes as a connection.
// Returns: a *RequestError whose Message names why there is none
// ("unsupported", "service-down", "denied", "unreachable", …) when the
// host did not admit it.
// Notes: the engine answers once the host admitted the tunnel or refused
// it, after up to TunnelWait; closing the connection ends the tunnel.
func (c *Client) Tunnel(ctx context.Context, t TunnelRequest) (net.Conn, error) {
	conn, err := c.openStream(ctx, Request{Type: RequestTunnelOpen, Tunnel: &t}, TunnelWait+c.Timeout)
	if err != nil {
		return nil, err
	}
	return &tunnelConn{Conn: conn}, nil
}

// openStream sends a streaming request and reads its answer, waiting up to
// wait; the connection then carries packets.
func (c *Client) openStream(ctx context.Context, req Request, wait time.Duration) (net.Conn, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	if err := writeRequest(conn, req); err != nil {
		conn.Close()
		return nil, err
	}
	// Read the answer byte by byte: what follows it is packets, which a
	// buffered reader would swallow.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	var line []byte
	one := make([]byte, 1)
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	for len(line) < maxResponseSize {
		if _, err := conn.Read(one); err != nil {
			conn.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
		if one[0] == '\n' {
			break
		}
		line = append(line, one[0])
	}
	_ = conn.SetReadDeadline(time.Time{})
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		conn.Close()
		return nil, err
	}
	if !resp.OK {
		conn.Close()
		return nil, &RequestError{Code: resp.Code, Message: resp.Error}
	}
	return conn, nil
}

// tunnelConn is a tunnel's bytes over a packet stream: reads take the
// bytes of tunnel packets, writes send them in packets, and optional VNC
// loopback UDP legs multiplex PacketTunnelUDP packets over the same stream.
type tunnelConn struct {
	net.Conn
	rmu     sync.Mutex
	buf     []byte
	pending []byte
	wmu     sync.Mutex
	udpMu   sync.Mutex
	udpLegs [maxTunnelUDPLegs]*tunnelUDPLeg
	closed  bool
}

// Read returns the tunnel's next bytes, dispatching any PacketTunnelUDP
// datagrams to registered UDP legs without stalling TCP.
func (t *tunnelConn) Read(p []byte) (int, error) {
	t.rmu.Lock()
	defer t.rmu.Unlock()
	for len(t.pending) == 0 {
		pkt, err := ReadPacket(t.Conn, t.buf)
		if err != nil {
			t.closeUDPLegs()
			return 0, err
		}
		t.buf = pkt
		if len(pkt) == 0 {
			continue
		}
		switch pkt[0] {
		case PacketTunnel:
			t.pending = pkt[1:]
		case PacketTunnelUDP:
			if len(pkt) >= 4 {
				leg := pkt[1]
				if int(leg) < maxTunnelUDPLegs {
					payload := append([]byte(nil), pkt[4:]...)
					t.udpMu.Lock()
					u := t.udpLegs[leg]
					t.udpMu.Unlock()
					if u != nil {
						u.deliver(payload)
					}
				}
			}
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

// Close closes the underlying tunnel connection and any open UDP legs.
func (t *tunnelConn) Close() error {
	t.closeUDPLegs()
	return t.Conn.Close()
}

// closeUDPLegs closes all registered loopback UDP legs on this tunnel.
func (t *tunnelConn) closeUDPLegs() {
	t.udpMu.Lock()
	t.closed = true
	legs := t.udpLegs
	t.udpLegs = [maxTunnelUDPLegs]*tunnelUDPLeg{}
	t.udpMu.Unlock()
	for _, u := range legs {
		if u != nil {
			_ = u.Close()
		}
	}
}

// OpenUDP opens a loopback UDP media leg (0 = video, 1 = audio) targeting
// remotePort (>= 1024) on the remote host's loopback through this VNC tunnel.
// Returns: a net.PacketConn multiplexed over the encrypted Kyokai tunnel.
func (t *tunnelConn) OpenUDP(leg uint8, remotePort uint16) (net.PacketConn, error) {
	if int(leg) >= maxTunnelUDPLegs {
		return nil, errors.New("tunnel UDP leg out of range")
	}
	if remotePort < 1024 {
		return nil, errors.New("tunnel UDP port must be >= 1024")
	}
	t.udpMu.Lock()
	defer t.udpMu.Unlock()
	if t.closed {
		return nil, net.ErrClosed
	}
	if old := t.udpLegs[leg]; old != nil {
		_ = old.Close()
	}
	u := &tunnelUDPLeg{
		parent: t,
		leg:    leg,
		port:   remotePort,
		addr:   &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(remotePort)},
		ch:     make(chan []byte, 64),
		done:   make(chan struct{}),
	}
	t.udpLegs[leg] = u
	return u, nil
}

// writeUDP sends one PacketTunnelUDP frame through the parent tunnel.
func (t *tunnelConn) writeUDP(leg uint8, port uint16, payload []byte) (int, error) {
	if len(payload) > 1500 {
		return 0, errors.New("tunnel UDP payload exceeds 1500 bytes")
	}
	pkt := make([]byte, 4+len(payload))
	pkt[0] = PacketTunnelUDP
	pkt[1] = leg
	binary.BigEndian.PutUint16(pkt[2:4], port)
	copy(pkt[4:], payload)
	t.wmu.Lock()
	err := WritePacket(t.Conn, pkt)
	t.wmu.Unlock()
	if err != nil {
		return 0, err
	}
	return len(payload), nil
}

// tunnelUDPLeg implements net.PacketConn for one loopback UDP media leg
// multiplexed over a Kyokai VNC tunnel.
type tunnelUDPLeg struct {
	parent *tunnelConn
	leg    uint8
	port   uint16
	addr   *net.UDPAddr
	ch     chan []byte
	done   chan struct{}
	once   sync.Once
	mu     sync.Mutex
	rdead  time.Time
}

// deliver enqueues an inbound datagram, dropping it if the bounded queue is full.
func (u *tunnelUDPLeg) deliver(payload []byte) {
	select {
	case <-u.done:
	case u.ch <- payload:
	default:
	}
}

// ReadFrom receives the next datagram for this UDP leg.
func (u *tunnelUDPLeg) ReadFrom(p []byte) (int, net.Addr, error) {
	u.mu.Lock()
	dead := u.rdead
	u.mu.Unlock()
	var timer *time.Timer
	var timeout <-chan time.Time
	if !dead.IsZero() {
		d := time.Until(dead)
		if d <= 0 {
			return 0, nil, osTimeoutErr{}
		}
		timer = time.NewTimer(d)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-u.done:
		return 0, nil, net.ErrClosed
	case <-timeout:
		return 0, nil, osTimeoutErr{}
	case b := <-u.ch:
		n := copy(p, b)
		return n, u.addr, nil
	}
}

// WriteTo sends a datagram to the host's loopback port over the parent tunnel.
func (u *tunnelUDPLeg) WriteTo(p []byte, _ net.Addr) (int, error) {
	select {
	case <-u.done:
		return 0, net.ErrClosed
	default:
	}
	return u.parent.writeUDP(u.leg, u.port, p)
}

// Close closes this UDP leg.
func (u *tunnelUDPLeg) Close() error {
	u.once.Do(func() {
		close(u.done)
		u.parent.udpMu.Lock()
		if u.parent.udpLegs[u.leg] == u {
			u.parent.udpLegs[u.leg] = nil
		}
		u.parent.udpMu.Unlock()
	})
	return nil
}

// LocalAddr returns a synthetic loopback address for this UDP leg.
func (u *tunnelUDPLeg) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

// SetDeadline sets the read deadline for this UDP leg.
func (u *tunnelUDPLeg) SetDeadline(t time.Time) error { return u.SetReadDeadline(t) }

// SetReadDeadline sets the read deadline for ReadFrom.
func (u *tunnelUDPLeg) SetReadDeadline(t time.Time) error {
	u.mu.Lock()
	u.rdead = t
	u.mu.Unlock()
	return nil
}

// SetWriteDeadline is a no-op for tunnel-backed UDP writes.
func (u *tunnelUDPLeg) SetWriteDeadline(time.Time) error { return nil }

// osTimeoutErr implements net.Error for read deadline expirations.
type osTimeoutErr struct{}

func (osTimeoutErr) Error() string   { return "i/o timeout" }
func (osTimeoutErr) Timeout() bool   { return true }
func (osTimeoutErr) Temporary() bool { return true }

// Write sends p through the tunnel; it waits while the tunnel is behind.
func (t *tunnelConn) Write(p []byte) (int, error) {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	sent := 0
	for sent < len(p) {
		n := min(len(p)-sent, tunnelPiece)
		pkt := make([]byte, 1+n)
		pkt[0] = PacketTunnel
		copy(pkt[1:], p[sent:sent+n])
		if err := WritePacket(t.Conn, pkt); err != nil {
			return sent, err
		}
		sent += n
	}
	return sent, nil
}

// ServePane serves a pane of this GUI to the AI (RequestAIPaneServe): the
// connection then carries AIPaneMessage values, the engine's requests in
// and the GUI's answers out, until either side closes it.
func (c *Client) ServePane(ctx context.Context, p AIPane) (net.Conn, error) {
	return c.openStream(ctx, Request{Type: RequestAIPaneServe, Pane: &p}, c.Timeout)
}
