//! RFC 1928 SOCKS5 client supporting TCP `CONNECT` and UDP `UDP ASSOCIATE`
//! (both standard UDP relay sockets and portless `u16` length-prefixed
//! stream-framed UDP over loopback bridges, matching `MyGo-Network/dialer`).
//!
//! Used to route Kyokai sessions (TCP, QUIC-BBR, and KCP-Turbo) through
//! EasyTier MyGo App Network Assistant in unprivileged `userspace_socks5` and
//! Android non-VPN `android_userspace` modes.

use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::time::Duration;

use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::tcp::{OwnedReadHalf, OwnedWriteHalf};
use tokio::net::{TcpStream, UdpSocket};
use tokio::sync::Mutex;

/// Maximum RFC 1928 UDP datagram frame accepted over a relay or hijacked stream.
const MAX_UDP_FRAME: usize = 65_535;
/// Extra headroom for the largest RFC 1928 UDP header (3 + 1 + 1 + 255 + 2 = 262 B).
const MAX_UDP_HEADER: usize = 264;

/// A SOCKS5 target or source address: either an IP socket address or a domain name.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Socks5Peer {
    Addr(SocketAddr),
    Domain(String, u16),
}

impl Socks5Peer {
    /// Parses `host` and `port` into an IP `Addr` (unmapping IPv4-mapped IPv6)
    /// or a `Domain` peer.
    pub fn from_host_port(host: &str, port: u16) -> io::Result<Self> {
        if let Ok(ip) = host.parse::<IpAddr>() {
            return Ok(Self::Addr(SocketAddr::new(ip.to_canonical(), port)));
        }
        if host.is_empty() || host.len() > 255 {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "invalid SOCKS5 domain host",
            ));
        }
        Ok(Self::Domain(host.to_owned(), port))
    }
}

/// Performs RFC 1928 NO-AUTH (`0x00`) greeting on `stream`.
async fn handshake(stream: &mut TcpStream) -> io::Result<()> {
    stream.write_all(&[0x05, 0x01, 0x00]).await?;
    let mut reply = [0u8; 2];
    stream.read_exact(&mut reply).await?;
    if reply != [0x05, 0x00] {
        return Err(io::Error::new(
            io::ErrorKind::ConnectionRefused,
            "SOCKS5 proxy refused NO-AUTH handshake",
        ));
    }
    Ok(())
}

/// Sends one RFC 1928 command (`0x01` CONNECT or `0x03` UDP ASSOCIATE) and
/// reads the proxy's bound reply address (`BND.ADDR`, `BND.PORT`).
async fn request(stream: &mut TcpStream, cmd: u8, target: &Socks5Peer) -> io::Result<SocketAddr> {
    let mut req = Vec::with_capacity(32);
    req.extend_from_slice(&[0x05, cmd, 0x00]);
    encode_addr_into(target, &mut req)?;
    stream.write_all(&req).await?;

    let mut head = [0u8; 4];
    stream.read_exact(&mut head).await?;
    if head[0] != 0x05 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "unexpected SOCKS5 reply version",
        ));
    }
    if head[1] != 0x00 {
        let kind = if cmd == 0x03 && head[1] == 0x07 {
            io::ErrorKind::Unsupported
        } else {
            io::ErrorKind::ConnectionRefused
        };
        return Err(io::Error::new(
            kind,
            format!(
                "SOCKS5 command 0x{cmd:02x} refused with code 0x{:02x}",
                head[1]
            ),
        ));
    }
    let ip = match head[3] {
        0x01 => {
            let mut a = [0u8; 4];
            stream.read_exact(&mut a).await?;
            IpAddr::V4(Ipv4Addr::from(a))
        }
        0x04 => {
            let mut a = [0u8; 16];
            stream.read_exact(&mut a).await?;
            IpAddr::V6(Ipv6Addr::from(a)).to_canonical()
        }
        0x03 => {
            let len = stream.read_u8().await? as usize;
            let mut dom = vec![0u8; len];
            stream.read_exact(&mut dom).await?;
            std::str::from_utf8(&dom)
                .ok()
                .and_then(|s| s.parse::<IpAddr>().ok())
                .map(|ip| ip.to_canonical())
                .unwrap_or(IpAddr::V4(Ipv4Addr::UNSPECIFIED))
        }
        _ => {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "unsupported SOCKS5 reply address type",
            ));
        }
    };
    let port = stream.read_u16().await?;
    Ok(SocketAddr::new(ip, port))
}

/// Appends `[ATYP, ADDR, PORT_BE]` for `peer` into `out`.
fn encode_addr_into(peer: &Socks5Peer, out: &mut Vec<u8>) -> io::Result<()> {
    match peer {
        Socks5Peer::Addr(sa) => match sa.ip().to_canonical() {
            IpAddr::V4(v4) => {
                out.push(0x01);
                out.extend_from_slice(&v4.octets());
                out.extend_from_slice(&sa.port().to_be_bytes());
            }
            IpAddr::V6(v6) => {
                out.push(0x04);
                out.extend_from_slice(&v6.octets());
                out.extend_from_slice(&sa.port().to_be_bytes());
            }
        },
        Socks5Peer::Domain(host, port) => {
            if host.is_empty() || host.len() > 255 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidInput,
                    "invalid SOCKS5 domain length",
                ));
            }
            out.push(0x03);
            out.push(host.len() as u8);
            out.extend_from_slice(host.as_bytes());
            out.extend_from_slice(&port.to_be_bytes());
        }
    }
    Ok(())
}

/// Encodes one RFC 1928 UDP datagram frame (`RSV=0, FRAG=0, ATYP, ADDR, PORT, DATA`).
pub fn encode_udp_frame(dst: &Socks5Peer, payload: &[u8]) -> io::Result<Vec<u8>> {
    let mut out = Vec::with_capacity(10 + payload.len());
    out.extend_from_slice(&[0x00, 0x00, 0x00]);
    encode_addr_into(dst, &mut out)?;
    out.extend_from_slice(payload);
    if out.len() > MAX_UDP_FRAME {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "SOCKS5 UDP datagram exceeds maximum frame size",
        ));
    }
    Ok(out)
}

/// Parses one RFC 1928 UDP datagram frame into its sender peer and payload slice.
pub fn parse_udp_frame(frame: &[u8]) -> io::Result<(Socks5Peer, &[u8])> {
    if frame.len() < 7 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "short SOCKS5 UDP frame",
        ));
    }
    if frame[0] != 0 || frame[1] != 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "non-zero SOCKS5 UDP RSV",
        ));
    }
    if frame[2] != 0 {
        return Err(io::Error::new(
            io::ErrorKind::Unsupported,
            "fragmented SOCKS5 UDP datagrams are unsupported",
        ));
    }
    let (peer, off) = match frame[3] {
        0x01 => {
            if frame.len() < 10 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "truncated IPv4 SOCKS5 UDP frame",
                ));
            }
            let ip = Ipv4Addr::new(frame[4], frame[5], frame[6], frame[7]);
            let port = u16::from_be_bytes([frame[8], frame[9]]);
            (Socks5Peer::Addr(SocketAddr::new(IpAddr::V4(ip), port)), 10)
        }
        0x04 => {
            if frame.len() < 22 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "truncated IPv6 SOCKS5 UDP frame",
                ));
            }
            let mut octets = [0u8; 16];
            octets.copy_from_slice(&frame[4..20]);
            let ip = IpAddr::V6(Ipv6Addr::from(octets)).to_canonical();
            let port = u16::from_be_bytes([frame[20], frame[21]]);
            (Socks5Peer::Addr(SocketAddr::new(ip, port)), 22)
        }
        0x03 => {
            let dlen = frame[4] as usize;
            let end = 5 + dlen + 2;
            if dlen == 0 || frame.len() < end {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "truncated domain SOCKS5 UDP frame",
                ));
            }
            let host = std::str::from_utf8(&frame[5..5 + dlen]).map_err(|_| {
                io::Error::new(io::ErrorKind::InvalidData, "non-UTF-8 SOCKS5 domain")
            })?;
            let port = u16::from_be_bytes([frame[5 + dlen], frame[6 + dlen]]);
            let peer = Socks5Peer::from_host_port(host, port)?;
            (peer, end)
        }
        _ => {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "unsupported SOCKS5 UDP address type",
            ));
        }
    };
    Ok((peer, &frame[off..]))
}

/// Opens a TCP connection to `host:port` through the SOCKS5 proxy at `proxy`
/// using RFC 1928 NO-AUTH + `CONNECT` (`0x01`).
/// Inputs: `proxy` must be the local SOCKS5 endpoint; `host` may be an IPv4,
/// IPv6, or domain name (e.g. `*.mygo.internal`, `*.et.net`, `*.ts.net`).
pub async fn connect_tcp(
    proxy: SocketAddr,
    host: &str,
    port: u16,
    timeout: Duration,
) -> io::Result<TcpStream> {
    let target = Socks5Peer::from_host_port(host, port)?;
    tokio::time::timeout(timeout, async move {
        let mut stream = TcpStream::connect(proxy).await?;
        stream.set_nodelay(true)?;
        handshake(&mut stream).await?;
        request(&mut stream, 0x01, &target).await?;
        Ok(stream)
    })
    .await
    .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "SOCKS5 TCP connect timed out"))?
}

/// An active RFC 1928 SOCKS5 `UDP ASSOCIATE` session supporting both standard
/// UDP relay sockets (`BND.PORT != 0`) and portless stream-framed UDP
/// (`BND.ADDR == 0.0.0.0 && BND.PORT == 0`).
pub struct Socks5UdpSocket {
    mode: UdpMode,
    local: SocketAddr,
}

enum UdpMode {
    /// Standard RFC 1928 UDP relay: `_ctrl` stays open for the association's
    /// lifetime and drops cleanly when the socket drops.
    Relay {
        udp: UdpSocket,
        relay: SocketAddr,
        _ctrl: TcpStream,
    },
    /// Portless in-band stream-framed UDP (`[u16 BE len][RFC 1928 UDP frame]`),
    /// matching `MyGo-Network/dialer` over hijacked local/Android bridges.
    Stream {
        rd: Mutex<OwnedReadHalf>,
        wr: Mutex<OwnedWriteHalf>,
    },
}

impl Socks5UdpSocket {
    /// Opens a SOCKS5 `UDP ASSOCIATE` (`0x03`) association through `proxy`.
    pub async fn associate(proxy: SocketAddr, timeout: Duration) -> io::Result<Self> {
        tokio::time::timeout(timeout, async move {
            let mut ctrl = TcpStream::connect(proxy).await?;
            ctrl.set_nodelay(true)?;
            handshake(&mut ctrl).await?;
            let zero = Socks5Peer::Addr(SocketAddr::new(IpAddr::V4(Ipv4Addr::UNSPECIFIED), 0));
            let bnd = request(&mut ctrl, 0x03, &zero).await?;

            // Portless stream-framed UDP mode: BND.ADDR == 0.0.0.0/:: and BND.PORT == 0.
            if bnd.port() == 0 && bnd.ip().is_unspecified() {
                let local = ctrl
                    .local_addr()
                    .unwrap_or_else(|_| SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), 0));
                let (rd, wr) = ctrl.into_split();
                return Ok(Self {
                    mode: UdpMode::Stream {
                        rd: Mutex::new(rd),
                        wr: Mutex::new(wr),
                    },
                    local,
                });
            }

            let relay_ip = if bnd.ip().is_unspecified() {
                proxy.ip().to_canonical()
            } else {
                bnd.ip().to_canonical()
            };
            let relay = SocketAddr::new(relay_ip, bnd.port());
            if !relay_ip.is_loopback() || relay.port() == 0 {
                return Err(io::Error::new(
                    io::ErrorKind::InvalidData,
                    "invalid local UDP relay",
                ));
            }
            let bind_addr: SocketAddr = if relay.is_ipv4() {
                (Ipv4Addr::LOCALHOST, 0).into()
            } else {
                (Ipv6Addr::LOCALHOST, 0).into()
            };
            let udp = UdpSocket::bind(bind_addr).await?;
            let local = udp.local_addr()?;
            Ok(Self {
                mode: UdpMode::Relay {
                    udp,
                    relay,
                    _ctrl: ctrl,
                },
                local,
            })
        })
        .await
        .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "SOCKS5 UDP ASSOCIATE timed out"))?
    }

    /// Local socket address used by this association (for `quinn::AsyncUdpSocket`).
    pub fn local_addr(&self) -> SocketAddr {
        self.local
    }

    /// Reports whether this association uses portless stream-framed UDP.
    #[cfg(test)]
    pub fn is_stream_mode(&self) -> bool {
        matches!(self.mode, UdpMode::Stream { .. })
    }

    /// Sends one UDP payload to `dst` through the SOCKS5 UDP association.
    pub async fn send_to(&self, payload: &[u8], dst: &Socks5Peer) -> io::Result<usize> {
        let frame = encode_udp_frame(dst, payload)?;
        match &self.mode {
            UdpMode::Relay { udp, relay, .. } => {
                udp.send_to(&frame, relay).await?;
                Ok(payload.len())
            }
            UdpMode::Stream { wr, .. } => {
                let len = u16::try_from(frame.len()).map_err(|_| {
                    io::Error::new(io::ErrorKind::InvalidInput, "SOCKS5 UDP frame too large")
                })?;
                let mut packet = Vec::with_capacity(2 + frame.len());
                packet.extend_from_slice(&len.to_be_bytes());
                packet.extend_from_slice(&frame);
                let mut guard = wr.lock().await;
                guard.write_all(&packet).await?;
                Ok(payload.len())
            }
        }
    }

    /// Receives one UDP payload into `out`, returning `(bytes_written, sender_peer)`.
    pub async fn recv_from(&self, out: &mut [u8]) -> io::Result<(usize, Socks5Peer)> {
        match &self.mode {
            UdpMode::Relay { udp, relay, .. } => {
                let mut raw =
                    vec![0u8; out.len().saturating_add(MAX_UDP_HEADER).min(MAX_UDP_FRAME)];
                let n = loop {
                    let (n, from) = udp.recv_from(&mut raw).await?;
                    if from == *relay {
                        break n;
                    }
                };
                let (peer, payload) = parse_udp_frame(&raw[..n])?;
                let copy_len = payload.len().min(out.len());
                out[..copy_len].copy_from_slice(&payload[..copy_len]);
                Ok((copy_len, peer))
            }
            UdpMode::Stream { rd, .. } => {
                let mut guard = rd.lock().await;
                let frame_len = guard.read_u16().await? as usize;
                if frame_len == 0 {
                    return Err(io::Error::new(
                        io::ErrorKind::InvalidData,
                        "zero-length SOCKS5 stream UDP frame",
                    ));
                }
                let mut raw = vec![0u8; frame_len];
                guard.read_exact(&mut raw).await?;
                drop(guard);
                let (peer, payload) = parse_udp_frame(&raw)?;
                let copy_len = payload.len().min(out.len());
                out[..copy_len].copy_from_slice(&payload[..copy_len]);
                Ok((copy_len, peer))
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::net::TcpListener;

    #[test]
    fn rfc1928_udp_frame_round_trip_and_rejection() {
        let cases = [
            Socks5Peer::Addr("10.126.126.5:47310".parse().unwrap()),
            Socks5Peer::Addr("[fd7a:115c:a1e0::5]:47310".parse().unwrap()),
            Socks5Peer::Domain("host.office.mygo.internal".into(), 47310),
        ];
        for peer in cases {
            let frame = encode_udp_frame(&peer, b"kyokai-quic-pkt").unwrap();
            let (got_peer, payload) = parse_udp_frame(&frame).unwrap();
            assert_eq!(got_peer, peer);
            assert_eq!(payload, b"kyokai-quic-pkt");
        }
        // Reject malformed headers: short, non-zero RSV, non-zero FRAG, bad ATYP.
        assert!(parse_udp_frame(&[0, 0, 0, 1, 1, 2]).is_err());
        assert!(parse_udp_frame(&[1, 0, 0, 1, 10, 0, 0, 1, 0, 80]).is_err());
        assert!(parse_udp_frame(&[0, 0, 1, 1, 10, 0, 0, 1, 0, 80]).is_err());
        assert!(parse_udp_frame(&[0, 0, 0, 9, 10, 0, 0, 1, 0, 80]).is_err());
    }

    #[tokio::test]
    async fn socks5_tcp_connect_handles_ipv4_ipv6_and_domain() {
        let ln = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy = ln.local_addr().unwrap();
        let srv = tokio::spawn(async move {
            for expect_atyp in [0x01u8, 0x04, 0x03] {
                let (mut s, _) = ln.accept().await.unwrap();
                let mut hello = [0u8; 3];
                s.read_exact(&mut hello).await.unwrap();
                assert_eq!(hello, [5, 1, 0]);
                s.write_all(&[5, 0]).await.unwrap();
                let mut hdr = [0u8; 4];
                s.read_exact(&mut hdr).await.unwrap();
                assert_eq!(hdr[0], 5);
                assert_eq!(hdr[1], 1);
                assert_eq!(hdr[3], expect_atyp);
                let skip = match hdr[3] {
                    1 => 4,
                    4 => 16,
                    3 => s.read_u8().await.unwrap() as usize,
                    _ => unreachable!(),
                } + 2;
                let mut rest = vec![0u8; skip];
                s.read_exact(&mut rest).await.unwrap();
                s.write_all(&[5, 0, 0, 1, 127, 0, 0, 1, 0, 0])
                    .await
                    .unwrap();
                let mut ping = [0u8; 4];
                s.read_exact(&mut ping).await.unwrap();
                s.write_all(&ping).await.unwrap();
            }
        });
        for host in [
            "10.126.126.5",
            "fd7a:115c:a1e0::5",
            "box.office.mygo.internal",
        ] {
            let mut c = connect_tcp(proxy, host, 47310, Duration::from_secs(2))
                .await
                .unwrap();
            c.write_all(b"ping").await.unwrap();
            let mut pong = [0u8; 4];
            c.read_exact(&mut pong).await.unwrap();
            assert_eq!(&pong, b"ping");
        }
        srv.await.unwrap();
    }

    #[tokio::test]
    async fn socks5_udp_associate_works_in_relay_and_stream_modes() {
        // 1. Standard RFC 1928 UDP relay mode (BND.PORT != 0).
        let relay_udp = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let relay_port = relay_udp.local_addr().unwrap().port();
        let ln = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy = ln.local_addr().unwrap();
        let srv_relay = tokio::spawn(async move {
            let (mut ctrl, _) = ln.accept().await.unwrap();
            let mut buf = [0u8; 16];
            ctrl.read_exact(&mut buf[..3]).await.unwrap();
            ctrl.write_all(&[5, 0]).await.unwrap();
            ctrl.read_exact(&mut buf[..10]).await.unwrap();
            assert_eq!(buf[1], 3);
            let mut reply = vec![5, 0, 0, 1, 127, 0, 0, 1];
            reply.extend_from_slice(&relay_port.to_be_bytes());
            ctrl.write_all(&reply).await.unwrap();

            let mut pkt = [0u8; 2048];
            let (n, from) = relay_udp.recv_from(&mut pkt).await.unwrap();
            let (dst, payload) = parse_udp_frame(&pkt[..n]).unwrap();
            let echo = encode_udp_frame(&dst, payload).unwrap();
            let unrelated = UdpSocket::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
            unrelated
                .send_to(&encode_udp_frame(&dst, b"other").unwrap(), from)
                .await
                .unwrap();
            relay_udp.send_to(&echo, from).await.unwrap();
            // Keep ctrl open until client closes.
            let _ = ctrl.read(&mut buf).await;
        });

        let sock = Socks5UdpSocket::associate(proxy, Duration::from_secs(2))
            .await
            .unwrap();
        assert!(!sock.is_stream_mode());
        let dst = Socks5Peer::Addr("10.126.126.9:47310".parse().unwrap());
        sock.send_to(b"udp-relay", &dst).await.unwrap();
        let mut got = [0u8; 64];
        let (n, from) = sock.recv_from(&mut got).await.unwrap();
        assert_eq!(&got[..n], b"udp-relay");
        assert_eq!(from, dst);
        drop(sock);
        srv_relay.await.unwrap();

        // 2. Portless stream-framed UDP mode (BND.ADDR == 0.0.0.0, BND.PORT == 0).
        let ln2 = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy2 = ln2.local_addr().unwrap();
        let srv_stream = tokio::spawn(async move {
            let (mut ctrl, _) = ln2.accept().await.unwrap();
            let mut buf = [0u8; 16];
            ctrl.read_exact(&mut buf[..3]).await.unwrap();
            ctrl.write_all(&[5, 0]).await.unwrap();
            ctrl.read_exact(&mut buf[..10]).await.unwrap();
            assert_eq!(buf[1], 3);
            ctrl.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
                .await
                .unwrap();

            let flen = ctrl.read_u16().await.unwrap() as usize;
            let mut fbuf = vec![0u8; flen];
            ctrl.read_exact(&mut fbuf).await.unwrap();
            let (dst, payload) = parse_udp_frame(&fbuf).unwrap();
            let echo = encode_udp_frame(&dst, payload).unwrap();
            ctrl.write_u16(echo.len() as u16).await.unwrap();
            ctrl.write_all(&echo).await.unwrap();
        });

        let sock2 = Socks5UdpSocket::associate(proxy2, Duration::from_secs(2))
            .await
            .unwrap();
        assert!(sock2.is_stream_mode());
        let dom = Socks5Peer::Domain("peer.office.mygo.internal".into(), 47310);
        sock2.send_to(b"udp-stream", &dom).await.unwrap();
        let (n, from) = sock2.recv_from(&mut got).await.unwrap();
        assert_eq!(&got[..n], b"udp-stream");
        assert_eq!(from, dom);
        drop(sock2);
        srv_stream.await.unwrap();
    }
}
