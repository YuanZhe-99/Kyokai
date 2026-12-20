//! Tunnels to a host's own SSH, Remote Desktop and VNC inside a Kyokai
//! session (doc/en-us/remote-services.md): one session per tunnel, its
//! bytes as plaintexts tagged 0x05 next to the usual ping, pong and bye.
//! Every buffer between the service, the session and the GUI is bounded, so
//! a fast side waits for a slow one instead of growing memory.

use crate::access::Permission;
use crate::session::{
    Failure, MAX_FRAME, MAX_PLAINTEXT, PING_EVERY, Transport, read_frame, write_frame,
};
use serde::{Deserialize, Serialize};
use std::collections::VecDeque;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{Notify, mpsc};

/// First plaintext byte of a tunnel's bytes (the rest of it).
pub const TAG: u8 = 0x05;
/// First plaintext byte of a VNC tunnel's loopback UDP datagram:
/// `[TAG_UDP][leg: u8][port_be: u16][payload...]` (`use-vnc` only).
pub const TAG_UDP: u8 = 0x07;
/// Most UDP legs a single VNC tunnel may open (video and audio).
pub const MAX_UDP_LEGS: usize = 2;
/// Lowest loopback UDP port a VNC tunnel may address (unprivileged ports only).
pub const MIN_UDP_PORT: u16 = 1024;
/// Largest UDP datagram payload carried inside a VNC tunnel.
pub const MAX_UDP_PAYLOAD: usize = 2048;
/// Bounded queue depth for unreliable UDP datagrams each way, large enough
/// to absorb full 4K Retina IDR keyframe bursts without tail drops.
const UDP_QUEUE: usize = 1024;
/// Kernel receive buffer size for loopback VNC media UDP sockets (4 MiB).
#[cfg(any(target_os = "macos", test))]
const UDP_RECV_BUF: usize = 4 << 20;
/// Pieces waiting each way between the service (or the GUI) and the
/// session.
const PIECES: usize = 32;
/// Largest piece: a frame's plaintext less the tag (just under 64 KiB).
pub const PIECE: usize = MAX_PLAINTEXT - 1;
/// A tunnel with no frame from its peer for this long is gone (a slow
/// reader on this side does not count: its frames wait in the transport).
const IDLE: Duration = Duration::from_secs(60);
/// Grace period for closing writes and for a peer's goodbye already on its way.
const BYE_WAIT: Duration = Duration::from_millis(500);
/// How long the host tries to reach its own service before it refuses the
/// tunnel as `service-down`.
pub const SERVICE_WAIT: Duration = Duration::from_secs(3);
/// Most tunnels a host serves at once, besides its desktop sessions.
pub const MAX_TUNNELS: usize = 8;

/// A service a tunnel reaches on the host's own loopback.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Service {
    Ssh,
    Rdp,
    Vnc,
}

impl Service {
    /// The service's standard port (the host's user may set another:
    /// `access::ServicePorts`).
    pub fn port(self) -> u16 {
        #[cfg(test)]
        if let Some(p) = tests::port(self) {
            return p;
        }
        match self {
            Service::Ssh => 22,
            Service::Rdp => 3389,
            Service::Vnc => 5900,
        }
    }

    /// The permission a tunnel to it needs.
    pub fn permission(self) -> Permission {
        match self {
            Service::Ssh => Permission::UseSsh,
            Service::Rdp => Permission::UseRdp,
            Service::Vnc => Permission::UseVnc,
        }
    }
}

/// One loopback UDP datagram carried inside a `use-vnc` tunnel (Apple High
/// Performance Screen Sharing SRTP/SRTCP media).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct UdpDatagram {
    /// Logical media leg (`0` = video, `1` = audio; `< MAX_UDP_LEGS`).
    pub leg: u8,
    /// Loopback destination/source port on the host (`>= MIN_UDP_PORT`).
    pub port: u16,
    /// Raw datagram payload (`<= MAX_UDP_PAYLOAD`).
    pub payload: Vec<u8>,
}

impl UdpDatagram {
    /// Decodes a datagram from `[leg: u8][port_be: u16][payload...]`.
    /// Returns: None when the leg, port or payload size violates tunnel policy.
    pub fn decode(bytes: &[u8]) -> Option<Self> {
        if bytes.len() < 3 || bytes.len() - 3 > MAX_UDP_PAYLOAD {
            return None;
        }
        let leg = bytes[0];
        let port = u16::from_be_bytes([bytes[1], bytes[2]]);
        if usize::from(leg) >= MAX_UDP_LEGS || port < MIN_UDP_PORT {
            return None;
        }
        Some(UdpDatagram {
            leg,
            port,
            payload: bytes[3..].to_vec(),
        })
    }

    /// Encodes the datagram into `out` as `[prefix][leg][port_be][payload...]`.
    pub fn encode_into(&self, prefix: u8, out: &mut Vec<u8>) {
        out.clear();
        out.push(prefix);
        out.push(self.leg);
        out.extend_from_slice(&self.port.to_be_bytes());
        out.extend_from_slice(&self.payload);
    }
}

/// The GUI's ends of a controller's tunnel: bytes for the host, and the
/// host's bytes (`kyokai_media_write` and `kyokai_media_read`, packet 14 and
/// packet 18 for VNC loopback UDP).
#[derive(Clone)]
pub struct Ends {
    pub up: mpsc::Sender<Vec<u8>>,
    pub down: Arc<tokio::sync::Mutex<mpsc::Receiver<Vec<u8>>>>,
    pub udp_up: mpsc::Sender<UdpDatagram>,
    pub udp_down: Arc<tokio::sync::Mutex<mpsc::Receiver<UdpDatagram>>>,
}

/// A tunnel's ends on one side, across its connections: the GUI's or the
/// service's bytes to send (`up`) and where the peer's go (`down`); with
/// resumption, the bytes sent and received in all and those sent and not
/// yet confirmed (`relay`). Optional `udp_up`/`udp_down` carry unreliable
/// loopback UDP datagrams on `use-vnc` tunnels.
pub struct Wire {
    pub up: mpsc::Receiver<Vec<u8>>,
    pub down: mpsc::Sender<Vec<u8>>,
    pub udp_up: Option<mpsc::Receiver<UdpDatagram>>,
    pub udp_down: Option<mpsc::Sender<UdpDatagram>>,
    sent: u64,
    got: Arc<AtomicU64>,
    kept: VecDeque<Vec<u8>>,
    kept_bytes: usize,
    /// The last connection got as far as the peer's count (`take_synced`).
    synced: bool,
}

/// A controller tunnel's two bounded pipes (TCP bytes, plus VNC loopback UDP
/// channels only when `with_udp` is true, i.e., `Service::Vnc`).
pub fn pipe_for(with_udp: bool) -> (Ends, Wire) {
    let (up_tx, up_rx) = mpsc::channel(PIECES);
    let (down_tx, down_rx) = mpsc::channel(PIECES);
    let (udp_up_tx, udp_up_rx) = mpsc::channel(UDP_QUEUE);
    let (udp_down_tx, udp_down_rx) = mpsc::channel(UDP_QUEUE);
    let mut wire = Wire::new(up_rx, down_tx);
    if with_udp {
        wire.attach_udp(udp_up_rx, udp_down_tx);
    }
    (
        Ends {
            up: up_tx,
            down: Arc::new(tokio::sync::Mutex::new(down_rx)),
            udp_up: udp_up_tx,
            udp_down: Arc::new(tokio::sync::Mutex::new(udp_down_rx)),
        },
        wire,
    )
}

/// A controller tunnel's pipes with VNC UDP enabled (tests).
#[cfg(test)]
pub fn pipe() -> (Ends, Wire) {
    pipe_for(true)
}

/// A connection a resumed tunnel carries on over.
pub trait Conn: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> Conn for T {}

/// A resumed tunnel's new connection and its transport cipher state.
pub type Taken = (Box<dyn Conn>, Transport);

/// How long a host's tunnel waits for its controller to resume it, as a
/// desktop session's resume token lasts.
pub const RESUME_WAIT: Duration = Duration::from_secs(60);

/// The host's tunnels a resumed connection may carry on, by session.
static TAKERS: Mutex<Vec<(u64, mpsc::Sender<Taken>)>> = Mutex::new(Vec::new());

/// Registers host session `id` as a tunnel a resumed connection may carry
/// on (`hand_over`).
/// Returns: where those connections come.
pub fn wait_for(id: u64) -> mpsc::Receiver<Taken> {
    let (tx, rx) = mpsc::channel(1);
    if let Ok(mut t) = TAKERS.lock() {
        t.retain(|(i, _)| *i != id);
        t.push((id, tx));
    }
    rx
}

/// Hands a resumed connection to the tunnel session `id` carries on.
/// Returns: false when that session no longer waits.
pub fn hand_over(id: u64, taken: Taken) -> bool {
    let tx = TAKERS
        .lock()
        .ok()
        .and_then(|t| t.iter().find(|(i, _)| *i == id).map(|(_, tx)| tx.clone()));
    tx.is_some_and(|tx| tx.try_send(taken).is_ok())
}

/// Whether the tunnel session `id` waits for a resumed connection.
pub fn waiting(id: u64) -> bool {
    TAKERS.lock().is_ok_and(|t| t.iter().any(|(i, _)| *i == id))
}

/// The tunnel session `id` ended: nothing carries it on any more.
pub fn done(id: u64) {
    if let Ok(mut t) = TAKERS.lock() {
        t.retain(|(i, _)| *i != id);
    }
}

/// Reaches a service on this computer's loopback: 127.0.0.1, then ::1, on
/// `port` (the one its user set, `ServicePorts`).
/// Returns: the connection, or None when neither answered within
/// SERVICE_WAIT.
pub async fn reach(port: u16) -> Option<tokio::net::TcpStream> {
    let attempt = async {
        for ip in [
            std::net::IpAddr::from([127, 0, 0, 1]),
            std::net::IpAddr::from(std::net::Ipv6Addr::LOCALHOST),
        ] {
            if let Ok(s) = tokio::net::TcpStream::connect((ip, port)).await {
                let _ = s.set_nodelay(true);
                return Some(s);
            }
        }
        None
    };
    tokio::time::timeout(SERVICE_WAIT, attempt)
        .await
        .ok()
        .flatten()
}

/// Apple Screen Sharing's plaintext RFB greeting (first 12 bytes sent by
/// `screensharingd` before encryption begins).
const APPLE_RFB_GREETING: &[u8; 12] = b"RFB 003.889\n";

/// Watches the first 12 plaintext bytes sent by a local VNC service and sets
/// `apple_rfb` to true only when they match Apple Screen Sharing's greeting.
struct GreetingSniffer {
    buf: [u8; 12],
    seen: usize,
    done: bool,
    apple_rfb: Arc<AtomicBool>,
}

impl GreetingSniffer {
    fn new(apple_rfb: Arc<AtomicBool>) -> Self {
        GreetingSniffer {
            buf: [0u8; 12],
            seen: 0,
            done: false,
            apple_rfb,
        }
    }

    fn feed(&mut self, chunk: &[u8]) {
        if self.done {
            return;
        }
        let take = (12 - self.seen).min(chunk.len());
        self.buf[self.seen..self.seen + take].copy_from_slice(&chunk[..take]);
        self.seen += take;
        if self.seen == 12 {
            self.done = true;
            if &self.buf == APPLE_RFB_GREETING {
                self.apple_rfb.store(true, Ordering::Release);
            }
        }
    }
}

/// The host's side of a tunnel's service connection: its bytes in pieces,
/// and pieces written to it, through bounded channels.
/// Inputs: `apple_rfb`, when Some (a macOS `use-vnc` tunnel), is flipped to
/// true only after the service greets with `"RFB 003.889\n"`.
/// Returns: the pieces read, the sender of pieces to write, and the reading
/// task, which the caller aborts when the tunnel ends. The writer then
/// has up to BYE_WAIT to drain queued bytes before releasing its socket.
pub fn bridge(
    stream: tokio::net::TcpStream,
    apple_rfb: Option<Arc<AtomicBool>>,
) -> (
    mpsc::Receiver<Vec<u8>>,
    mpsc::Sender<Vec<u8>>,
    tokio::task::JoinHandle<()>,
) {
    let (mut rd, mut wr) = stream.into_split();
    let (in_tx, in_rx) = mpsc::channel(PIECES);
    let (out_tx, mut out_rx) = mpsc::channel::<Vec<u8>>(PIECES);
    let (reader_alive, reader_done) = tokio::sync::oneshot::channel::<()>();
    let reading = tokio::spawn(async move {
        // Dropping this sender also wakes the writer when the reader is aborted.
        let _alive = reader_alive;
        let mut buf = vec![0u8; PIECE];
        let mut sniffer = apple_rfb.map(GreetingSniffer::new);
        loop {
            let n = tokio::select! {
                _ = in_tx.closed() => break,
                read = rd.read(&mut buf) => match read {
                    Ok(n @ 1..) => n,
                    _ => break,
                },
            };
            if let Some(s) = sniffer.as_mut() {
                s.feed(&buf[..n]);
            }
            if in_tx.send(buf[..n].to_vec()).await.is_err() {
                break;
            }
        }
    });
    tokio::spawn(async move {
        let writing = async {
            while let Some(piece) = out_rx.recv().await {
                wr.write_all(&piece).await?;
            }
            wr.shutdown().await
        };
        tokio::pin!(writing);
        tokio::select! {
            _ = &mut writing => {}
            _ = reader_done => {
                // Continue the same write so a partial piece is never sent twice.
                let _ = tokio::time::timeout(BYE_WAIT, writing).await;
            }
        }
    });
    (in_rx, out_tx, reading)
}

/// Reaches `service` on this computer's loopback (or kernel-local address
/// pair on macOS for VNC so Apple `ScreensharingAgent`'s same-port UDP
/// `bind((src, P))` + `connect((remote, P))` does not collide on `127.0.0.1`).
/// Returns: the connected TCP stream, or None when unreachable within SERVICE_WAIT.
pub async fn reach_service(service: Service, port: u16) -> Option<tokio::net::TcpStream> {
    #[cfg(target_os = "macos")]
    if service == Service::Vnc
        && let Some(s) = reach_macos_vnc(port).await
    {
        return Some(s);
    }
    let _ = service;
    reach(port).await
}

/// Connects to local macOS `screensharingd` using a distinct kernel-local
/// `(client_ip, server_ip)` pair (`LAN_IP -> 127.0.0.1`, or `fe80::1%lo0 -> ::1`
/// when offline) so `ScreensharingAgent` does not bind and connect its media
/// UDP socket to the same `(127.0.0.1, P)` endpoint.
#[cfg(target_os = "macos")]
async fn reach_macos_vnc(port: u16) -> Option<tokio::net::TcpStream> {
    use network_interface::{Addr, NetworkInterface, NetworkInterfaceConfig};
    let mut pairs: Vec<(std::net::SocketAddr, std::net::SocketAddr)> = Vec::new();
    if let Ok(ifaces) = NetworkInterface::show() {
        for iface in ifaces {
            for addr in iface.addr {
                if let Addr::V4(v4) = addr
                    && !v4.ip.is_loopback()
                    && !v4.ip.is_unspecified()
                    && !v4.ip.is_link_local()
                {
                    pairs.push((
                        std::net::SocketAddr::from((v4.ip, 0)),
                        std::net::SocketAddr::from((std::net::Ipv4Addr::LOCALHOST, port)),
                    ));
                    break;
                }
            }
        }
    }
    let attempt = async {
        for (local, remote) in pairs {
            let Ok(sock) = (match local {
                std::net::SocketAddr::V4(_) => tokio::net::TcpSocket::new_v4(),
                std::net::SocketAddr::V6(_) => tokio::net::TcpSocket::new_v6(),
            }) else {
                continue;
            };
            if sock.bind(local).is_err() {
                continue;
            }
            if let Ok(stream) = sock.connect(remote).await {
                let _ = stream.set_nodelay(true);
                return Some(stream);
            }
        }
        None
    };
    tokio::time::timeout(SERVICE_WAIT, attempt)
        .await
        .ok()
        .flatten()
}

/// Opens a loopback/local UDP socket for one VNC media leg.
/// When `client_ip != server_ip`, binds `(client_ip, port)` with `SO_REUSEADDR`
/// so Apple `ScreensharingAgent`'s connected `(server_ip, port) -> (client_ip, port)`
/// socket matches cleanly; sets a 4 MiB receive buffer to absorb IDR bursts.
#[cfg(any(target_os = "macos", test))]
fn open_udp_leg(
    client_ip: std::net::IpAddr,
    server_ip: std::net::IpAddr,
    port: u16,
) -> std::io::Result<tokio::net::UdpSocket> {
    let domain = match server_ip {
        std::net::IpAddr::V4(_) => socket2::Domain::IPV4,
        std::net::IpAddr::V6(_) => socket2::Domain::IPV6,
    };
    let sock = socket2::Socket::new(domain, socket2::Type::DGRAM, Some(socket2::Protocol::UDP))?;
    let _ = sock.set_reuse_address(true);
    let _ = sock.set_recv_buffer_size(UDP_RECV_BUF);
    sock.set_nonblocking(true)?;
    let bind_port = if client_ip != server_ip { port } else { 0 };
    if sock
        .bind(&std::net::SocketAddr::new(client_ip, bind_port).into())
        .is_err()
    {
        sock.bind(&std::net::SocketAddr::new(client_ip, 0).into())?;
    }
    sock.connect(&std::net::SocketAddr::new(server_ip, port).into())?;
    let std_sock: std::net::UdpSocket = sock.into();
    tokio::net::UdpSocket::from_std(std_sock)
}

/// macOS process names authorized to own Apple High Performance Screen Sharing
/// local UDP media sockets (`avconferenced`, `ScreensharingAgent`, `screensharingd`).
#[cfg(any(target_os = "macos", test))]
const APPLE_VNC_UDP_OWNERS: &[&str] = &["avconferenced", "ScreensharingAgent", "screensharingd"];

/// Parses `lsof -n -P -a -i UDP:<port> -F cn` output and reports whether an
/// Apple Screen Sharing media daemon owns a UDP socket bound to `(server_ip | *, port)`
/// (and if connected, paired with `client_ip`).
/// Notes: fails closed (false) on unexpected output or any other process.
#[cfg(any(target_os = "macos", test))]
fn parse_lsof_udp_owner(
    output: &str,
    server_ip: std::net::IpAddr,
    client_ip: std::net::IpAddr,
    port: u16,
) -> bool {
    let want_port = format!(":{port}");
    let server_str = match server_ip {
        std::net::IpAddr::V4(v4) => v4.to_string(),
        std::net::IpAddr::V6(v6) => format!("[{v6}]"),
    };
    let client_str = match client_ip {
        std::net::IpAddr::V4(v4) => v4.to_string(),
        std::net::IpAddr::V6(v6) => format!("[{v6}]"),
    };
    let mut cmd_ok = false;
    for line in output.lines() {
        if let Some(cmd) = line.strip_prefix('c') {
            cmd_ok = APPLE_VNC_UDP_OWNERS.contains(&cmd);
        } else if cmd_ok && let Some(name) = line.strip_prefix('n') {
            let (local, remote) = match name.split_once("->") {
                Some((l, r)) => (l, Some(r)),
                None => (name, None),
            };
            let local_matches = local.ends_with(&want_port) && {
                let host = &local[..local.len() - want_port.len()];
                host == "*" || host == server_str
            };
            let remote_matches = match remote {
                None => true,
                Some(r) => r.ends_with(&want_port) && r[..r.len() - want_port.len()] == client_str,
            };
            if local_matches && remote_matches {
                return true;
            }
        }
    }
    false
}

/// Checks on macOS whether `port` belongs to an Apple Screen Sharing UDP media
/// socket for `(server_ip, client_ip)`. Fails closed if `lsof` cannot confirm.
#[cfg(target_os = "macos")]
fn verify_macos_vnc_udp(
    apple_rfb: &AtomicBool,
    client_ip: std::net::IpAddr,
    server_ip: std::net::IpAddr,
    port: u16,
) -> bool {
    if !apple_rfb.load(Ordering::Acquire) {
        return false;
    }
    let Ok(out) = std::process::Command::new("/usr/sbin/lsof")
        .args(["-n", "-P", "-a", "-i", &format!("UDP:{port}"), "-F", "cn"])
        .output()
    else {
        return false;
    };
    if !out.status.success() {
        return false;
    }
    let text = String::from_utf8_lossy(&out.stdout);
    parse_lsof_udp_owner(&text, server_ip, client_ip, port)
}

/// Bridges verified local UDP legs (`0..MAX_UDP_LEGS`, ports `>= MIN_UDP_PORT`)
/// for a macOS host's `use-vnc` tunnel after Apple Screen Sharing's greeting
/// (`RFB 003.889\n`) and endpoint ownership check pass.
#[cfg(target_os = "macos")]
pub fn bridge_vnc_udp_verified(
    client_ip: std::net::IpAddr,
    server_ip: std::net::IpAddr,
    apple_rfb: Arc<AtomicBool>,
) -> (
    mpsc::Receiver<UdpDatagram>,
    mpsc::Sender<UdpDatagram>,
    tokio::task::JoinHandle<()>,
) {
    bridge_udp_with_gate(client_ip, server_ip, move |_leg, port| {
        verify_macos_vnc_udp(&apple_rfb, client_ip, server_ip, port)
    })
}

/// Bridges loopback UDP legs (`0..MAX_UDP_LEGS`, ports `>= MIN_UDP_PORT`) for
/// unit tests with a custom port verification predicate.
#[cfg(test)]
pub fn bridge_udp_verified<F>(
    allow: F,
) -> (
    mpsc::Receiver<UdpDatagram>,
    mpsc::Sender<UdpDatagram>,
    tokio::task::JoinHandle<()>,
)
where
    F: Fn(u8, u16) -> bool + Send + Sync + 'static,
{
    let lo = std::net::IpAddr::from(std::net::Ipv4Addr::LOCALHOST);
    bridge_udp_with_gate(lo, lo, allow)
}

/// Bridges local UDP legs (`0..MAX_UDP_LEGS`, ports `>= MIN_UDP_PORT`) for a
/// host's `use-vnc` tunnel using `(client_ip, server_ip)`, opening a socket for
/// `(leg, port)` only when `allow(leg, port)` confirms the endpoint belongs to
/// the admitted VNC session. Unverified endpoints are dropped so plain VNC TCP
/// continues unaffected.
/// Returns: datagrams received from local services (`in_rx`), sender for
/// datagrams from the controller (`out_tx`), and the manager task handle
/// (aborting it closes every bound UDP socket).
#[cfg(any(target_os = "macos", test))]
fn bridge_udp_with_gate<F>(
    client_ip: std::net::IpAddr,
    server_ip: std::net::IpAddr,
    allow: F,
) -> (
    mpsc::Receiver<UdpDatagram>,
    mpsc::Sender<UdpDatagram>,
    tokio::task::JoinHandle<()>,
)
where
    F: Fn(u8, u16) -> bool + Send + Sync + 'static,
{
    let (in_tx, in_rx) = mpsc::channel::<UdpDatagram>(UDP_QUEUE);
    let (out_tx, mut out_rx) = mpsc::channel::<UdpDatagram>(UDP_QUEUE);
    let allow = Arc::new(allow);
    let task = tokio::spawn(async move {
        /// Each media leg owns its socket reader, including on manager cancellation.
        struct Leg {
            port: u16,
            sock: Arc<tokio::net::UdpSocket>,
            reader: tokio::task::JoinHandle<()>,
        }
        impl Drop for Leg {
            fn drop(&mut self) {
                self.reader.abort();
            }
        }
        let mut legs: [Option<Leg>; MAX_UDP_LEGS] = [None, None];
        let mut refused_logged = false;
        while let Some(dgram) = out_rx.recv().await {
            let idx = usize::from(dgram.leg);
            if idx >= MAX_UDP_LEGS
                || dgram.port < MIN_UDP_PORT
                || dgram.payload.len() > MAX_UDP_PAYLOAD
            {
                continue;
            }
            let need_open = legs[idx].as_ref().is_none_or(|l| l.port != dgram.port);
            if need_open {
                let leg_id = dgram.leg;
                let port = dgram.port;
                let check = allow.clone();
                let permitted = tokio::task::spawn_blocking(move || check(leg_id, port))
                    .await
                    .unwrap_or(false);
                if !permitted {
                    if !refused_logged {
                        refused_logged = true;
                        log::info!(
                            "tunnel: refused unverified VNC UDP media endpoint; plain VNC TCP continues"
                        );
                    }
                    continue;
                }
                legs[idx] = None;
                let Ok(sock) = open_udp_leg(client_ip, server_ip, port) else {
                    continue;
                };
                let sock = Arc::new(sock);
                let rsock = sock.clone();
                let tx = in_tx.clone();
                let reader = tokio::spawn(async move {
                    let mut buf = vec![0u8; MAX_UDP_PAYLOAD];
                    while let Ok(n) = rsock.recv(&mut buf).await {
                        if n == 0 || n > MAX_UDP_PAYLOAD {
                            continue;
                        }
                        let _ = tx.try_send(UdpDatagram {
                            leg: leg_id,
                            port,
                            payload: buf[..n].to_vec(),
                        });
                    }
                });
                legs[idx] = Some(Leg { port, sock, reader });
            }
            if let Some(leg) = &legs[idx] {
                let _ = leg.sock.send(&dgram.payload).await;
            }
        }
    });
    (in_rx, out_tx, task)
}

/// A tunnel's control messages: the session messages it uses, and with
/// resumption the count of bytes received (`got`).
#[derive(Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "kebab-case")]
enum Control {
    Ping,
    Pong,
    Bye,
    /// How many of the tunnel's bytes this side has received in all.
    Got {
        n: u64,
    },
    /// Anything else a peer sends: ignored.
    #[serde(other)]
    Unknown,
}

/// How a tunnel's reading half ended.
enum Read {
    /// The peer said goodbye.
    Bye,
    /// This side's consumer is gone (the service closed, or the GUI let go).
    Local,
}

/// Bytes sent and not yet confirmed that a side keeps for a resumed tunnel;
/// beyond them it stops reading its service or the GUI until the peer
/// confirms (16 MiB supports >1 Gbps at 100 ms RTT).
const KEEP: usize = 16 << 20;
/// A resumable tunnel tells its peer what it received immediately after this
/// many new bytes (`ack_due`), or GOT_EVERY after the last word, and at least
/// every QUIET (a word that keeps the peer hearing it while nothing else flows).
const GOT_BYTES: u64 = 512 << 10;
const GOT_EVERY: Duration = Duration::from_millis(250);
const QUIET: Duration = Duration::from_secs(1);
/// How often a resumable tunnel looks at its counts and for silence.
const LOOK_EVERY: Duration = Duration::from_millis(250);
/// How long a controller's resumable tunnel may hear nothing from a peer
/// that speaks every QUIET before its path counts as silent: the
/// connection is let go and redialed (doc/en-us/networking.md). Time this
/// side spends handing the peer's bytes to a slow GUI does not count.
const SILENT: Duration = Duration::from_secs(3);

impl Wire {
    /// A tunnel's ends: pieces to send from `up`, pieces received go to
    /// `down`.
    pub fn new(up: mpsc::Receiver<Vec<u8>>, down: mpsc::Sender<Vec<u8>>) -> Wire {
        Wire {
            up,
            down,
            udp_up: None,
            udp_down: None,
            sent: 0,
            got: Arc::new(AtomicU64::new(0)),
            kept: VecDeque::new(),
            kept_bytes: 0,
            synced: false,
        }
    }

    /// Attaches unreliable loopback UDP channels to this tunnel (`use-vnc`).
    pub fn attach_udp(
        &mut self,
        udp_up: mpsc::Receiver<UdpDatagram>,
        udp_down: mpsc::Sender<UdpDatagram>,
    ) {
        self.udp_up = Some(udp_up);
        self.udp_down = Some(udp_down);
    }

    /// Whether the last connection got as far as the peer's count: a
    /// connection that never did carried nothing (`synced`, cleared).
    pub fn take_synced(&mut self) -> bool {
        std::mem::take(&mut self.synced)
    }

    /// Keeps a part about to be sent until the peer confirms it.
    fn keep(&mut self, part: &[u8]) {
        self.sent += part.len() as u64;
        self.kept_bytes += part.len();
        self.kept.push_back(part.to_vec());
    }

    /// The peer confirmed `n` bytes in all: those are kept no longer.
    fn confirm(&mut self, n: u64) {
        let base = self.sent - self.kept_bytes as u64;
        let mut drop = n.saturating_sub(base).min(self.kept_bytes as u64) as usize;
        while drop > 0 {
            let Some(front) = self.kept.front_mut() else {
                break;
            };
            if front.len() <= drop {
                drop -= front.len();
                self.kept_bytes -= front.len();
                self.kept.pop_front();
            } else {
                front.drain(..drop);
                self.kept_bytes -= drop;
                drop = 0;
            }
        }
    }
}

/// How a relay is to treat its connection.
pub struct Relay<'a> {
    /// Ends the tunnel with a goodbye (this side closed it).
    pub stop: &'a Notify,
    /// Ends the connection at once, the tunnel kept (a resumed connection
    /// took its place); None where nothing can.
    pub cut: Option<&'a Notify>,
    /// Both sides announced `move`: bytes are counted and confirmed, kept
    /// until confirmed, and sent again from the peer's count on a new
    /// connection.
    pub resumable: bool,
    /// The controller's side, which lets a silent connection go.
    pub watches: bool,
}

/// Carries a tunnel between an established session and its local side
/// until either ends: `wire.up` (the service's or the GUI's bytes) goes to
/// the peer, the peer's bytes go to `wire.down`.
/// Returns: Ok when the tunnel ended (a goodbye, or the local side ended);
/// Err when the connection failed, fell silent or was cut — a resumable
/// wire then carries on over the next connection with nothing lost or
/// repeated.
/// Notes: the reading and the writing halves run apart and share the Noise
/// state under a short lock, so neither waits for the other; a full
/// `wire.down` holds the reading half (and so the peer, through the
/// transport) instead of growing. A part is kept before it is written, so
/// one a failed write took goes again. The watch for silence runs beside
/// the loop, so a write waiting on a dead path cannot hold it up.
pub async fn relay<S: AsyncRead + AsyncWrite + Unpin + Send + 'static>(
    stream: S,
    noise: Transport,
    how: Relay<'_>,
    wire: &mut Wire,
) -> Result<(), Failure> {
    let noise = Arc::new(Mutex::new(noise));
    let (mut rd, mut wr) = tokio::io::split(stream);
    let (control_tx, mut control) = mpsc::channel::<Control>(4);
    let reader_noise = noise.clone();
    let local_out = wire.down.clone();
    let local_udp_out = wire.udp_down.clone();
    let got = wire.got.clone();
    let started = std::time::Instant::now();
    // When the peer was last heard (milliseconds after `started`), whether
    // the reader is handing its bytes to this side's consumer (which a slow
    // one holds up), and the most the peer said it received (`Got`): an
    // ever-growing count, so the newest is all that matters and the reader
    // never waits to pass it on.
    let heard = Arc::new(AtomicU64::new(0));
    let delivering = Arc::new(std::sync::atomic::AtomicBool::new(false));
    let peer_got = Arc::new(AtomicU64::new(0));
    let peer_said = Arc::new(Notify::new());
    let ack_told = Arc::new(AtomicU64::new(wire.got.load(Ordering::Relaxed)));
    let ack_due = Arc::new(Notify::new());
    let resumable = how.resumable;
    let (heard_r, delivering_r, peer_got_r, peer_said_r, ack_told_r, ack_due_r) = (
        heard.clone(),
        delivering.clone(),
        peer_got.clone(),
        peer_said.clone(),
        ack_told.clone(),
        ack_due.clone(),
    );
    // The owner can itself be cancelled during a write. Dropping a JoinSet
    // aborts the read half even when normal relay cleanup is never reached.
    let mut reader = tokio::task::JoinSet::new();
    reader.spawn(async move {
        let mut plain = vec![0u8; MAX_FRAME];
        loop {
            let frame = tokio::time::timeout(IDLE, read_frame(&mut rd))
                .await
                .map_err(|_| Failure::Broken)??;
            heard_r.store(started.elapsed().as_millis() as u64, Ordering::Relaxed);
            let n = reader_noise
                .lock()
                .map_err(|_| Failure::Broken)?
                .read_message(&frame, &mut plain)?;
            match plain[..n].split_first() {
                Some((&TAG, bytes)) => {
                    let len = bytes.len() as u64;
                    delivering_r.store(true, Ordering::Relaxed);
                    let sent = local_out.send(bytes.to_vec()).await;
                    delivering_r.store(false, Ordering::Relaxed);
                    heard_r.store(started.elapsed().as_millis() as u64, Ordering::Relaxed);
                    if sent.is_err() {
                        return Ok(Read::Local);
                    }
                    let total = got.fetch_add(len, Ordering::Relaxed) + len;
                    if resumable
                        && total.saturating_sub(ack_told_r.load(Ordering::Relaxed)) >= GOT_BYTES
                    {
                        ack_due_r.notify_one();
                    }
                }
                Some((&TAG_UDP, bytes)) => {
                    if let Some(ref tx) = local_udp_out
                        && let Some(dgram) = UdpDatagram::decode(bytes)
                    {
                        let _ = tx.try_send(dgram);
                    }
                }
                _ => match serde_json::from_slice::<Control>(&plain[..n]) {
                    // The peer's ping, to answer.
                    Ok(Control::Ping) => {
                        let _ = control_tx.try_send(Control::Ping);
                    }
                    Ok(Control::Bye) => return Ok(Read::Bye),
                    Ok(Control::Got { n }) => {
                        peer_got_r.fetch_max(n, Ordering::Relaxed);
                        peer_said_r.notify_one();
                    }
                    Ok(Control::Pong | Control::Unknown) => {}
                    Err(_) => return Err(Failure::Broken),
                },
            }
        }
    });
    let mut buf = vec![0u8; MAX_FRAME];
    let mut plain = Vec::with_capacity(MAX_PLAINTEXT);
    let mut ping = tokio::time::interval(PING_EVERY);
    let mut look = tokio::time::interval(LOOK_EVERY);
    // Encrypts one plaintext and writes it; a peer that reads nothing for
    // IDLE is gone.
    macro_rules! send {
        ($plain:expr) => {{
            let n = noise
                .lock()
                .map_err(|_| Failure::Broken)?
                .write_message($plain, &mut buf)?;
            tokio::select! {
                biased;
                result = tokio::time::timeout(IDLE, write_frame(&mut wr, &buf[..n])) => {
                    result.map_err(|_| Failure::Broken)??;
                }
                // A partial frame cannot be followed by a goodbye on this connection.
                _ = how.stop.notified() => return Ok(()),
            }
        }};
    }
    // Sends one piece of the tunnel's bytes.
    macro_rules! data {
        ($part:expr) => {{
            let part: &[u8] = $part;
            plain.clear();
            plain.push(TAG);
            plain.extend_from_slice(part);
            send!(&plain);
        }};
    }
    let bye = serde_json::to_vec(&Control::Bye).map_err(|_| Failure::Broken)?;
    let pong = serde_json::to_vec(&Control::Pong).map_err(|_| Failure::Broken)?;
    let ping_msg = serde_json::to_vec(&Control::Ping).map_err(|_| Failure::Broken)?;
    let mut read_done = false;
    // A resumable wire says first what it received; it sends new bytes only
    // once the peer said the same and what it missed went again.
    let mut synced = !how.resumable;
    wire.synced = false;
    let mut told = wire.got.load(Ordering::Relaxed);
    let mut told_at = std::time::Instant::now();
    let cut = async {
        match how.cut {
            Some(c) => c.notified().await,
            None => std::future::pending().await,
        }
    };
    tokio::pin!(cut);
    // The controller's watch: a peer that speaks every QUIET and was not
    // heard for SILENT (time spent handing its bytes to a slow GUI aside).
    let silent = async {
        if !(how.watches && how.resumable) {
            return std::future::pending().await;
        }
        let mut look = tokio::time::interval(LOOK_EVERY);
        loop {
            look.tick().await;
            let quiet = started
                .elapsed()
                .saturating_sub(Duration::from_millis(heard.load(Ordering::Relaxed)));
            if quiet >= SILENT && !delivering.load(Ordering::Relaxed) {
                return quiet;
            }
        }
    };
    let outcome = async {
        if how.resumable {
            let g = serde_json::to_vec(&Control::Got { n: told }).map_err(|_| Failure::Broken)?;
            send!(&g);
        }
        loop {
            tokio::select! {
                _ = how.stop.notified() => {
                    // A voluntary close is final even if the peer never accepts the goodbye.
                    let _ = tokio::time::timeout(BYE_WAIT, async {
                        send!(&bye);
                        Ok::<(), Failure>(())
                    }).await;
                    return Ok(());
                }
                () = &mut cut => return Err(Failure::Broken),
                Some(ended) = reader.join_next() => {
                    read_done = true;
                    return match ended.map_err(|_| Failure::Broken)? {
                        Ok(Read::Bye) => Ok(()),
                        Ok(Read::Local) => {
                            send!(&bye);
                            Ok(())
                        }
                        Err(f) => Err(f),
                    };
                }
                () = peer_said.notified() => {
                    wire.confirm(peer_got.load(Ordering::Relaxed));
                    if !synced {
                        synced = true;
                        wire.synced = true;
                        // Drop stale pre-disconnect UDP datagrams so only fresh
                        // media packets cross the resumed connection.
                        if let Some(rx) = wire.udp_up.as_mut() {
                            while rx.try_recv().is_ok() {}
                        }
                        // What the peer missed goes again, in order,
                        // before anything new.
                        let again: Vec<Vec<u8>> = wire.kept.iter().cloned().collect();
                        for piece in &again {
                            data!(piece);
                        }
                    }
                }
                () = ack_due.notified(), if how.resumable => {
                    let n = wire.got.load(Ordering::Relaxed);
                    if n > told {
                        let g = serde_json::to_vec(&Control::Got { n }).map_err(|_| Failure::Broken)?;
                        send!(&g);
                        ack_told.store(n, Ordering::Relaxed);
                        (told, told_at) = (n, std::time::Instant::now());
                    }
                }
                Some(Control::Ping) = control.recv() => send!(&pong),
                Some(dgram) = async {
                    match wire.udp_up.as_mut() {
                        Some(rx) => rx.recv().await,
                        None => std::future::pending().await,
                    }
                }, if synced => {
                    dgram.encode_into(TAG_UDP, &mut plain);
                    send!(&plain);
                }
                piece = wire.up.recv(), if synced && wire.kept_bytes < KEEP => match piece {
                    Some(piece) => {
                        for part in piece.chunks(PIECE) {
                            if how.resumable {
                                wire.keep(part);
                            }
                            data!(part);
                        }
                    }
                    // The local side ended: what it sent is out, the peer
                    // ends too.
                    None => {
                        send!(&bye);
                        return Ok(());
                    }
                },
                _ = ping.tick() => send!(&ping_msg),
                _ = look.tick(), if how.resumable => {
                    let n = wire.got.load(Ordering::Relaxed);
                    let due = n > told && (n - told >= GOT_BYTES || told_at.elapsed() >= GOT_EVERY);
                    if due || told_at.elapsed() >= QUIET {
                        let g = serde_json::to_vec(&Control::Got { n }).map_err(|_| Failure::Broken)?;
                        send!(&g);
                        ack_told.store(n, Ordering::Relaxed);
                        (told, told_at) = (n, std::time::Instant::now());
                    }
                }
            }
        }
    };
    let outcome = tokio::select! {
        o = outcome => o,
        quiet = silent => {
            log::info!("tunnel: nothing heard for {} ms: the connection is let go", quiet.as_millis());
            Err(Failure::Broken)
        }
    };
    // A write failed: the peer may have said bye and left just before (a
    // pong answering its last ping, say), which is an end, not a failure
    // (regression: a tunnel that ended cleanly was sometimes reported broken).
    let outcome = match outcome {
        Err(_) if !read_done => match tokio::time::timeout(BYE_WAIT, reader.join_next()).await {
            Ok(Some(Ok(Ok(Read::Bye)))) => Ok(()),
            _ => outcome,
        },
        done => done,
    };
    reader.shutdown().await;
    let _ = tokio::time::timeout(BYE_WAIT, wr.flush()).await;
    outcome
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use std::collections::HashMap;
    use std::sync::atomic::{AtomicUsize, Ordering};

    /// Ports tests give the services instead of the real ones.
    static PORTS: Mutex<Option<HashMap<Service, u16>>> = Mutex::new(None);

    /// The port a test gave a service, if any.
    pub(super) fn port(s: Service) -> Option<u16> {
        PORTS.lock().ok()?.as_ref()?.get(&s).copied()
    }

    /// Makes `reach` dial `port` for a service (each test its own service).
    pub(crate) fn serve_on(s: Service, port: u16) {
        PORTS
            .lock()
            .unwrap()
            .get_or_insert_with(HashMap::new)
            .insert(s, port);
    }

    /// Two ends of an established Noise session over an in-memory pipe.
    fn noise_pair() -> (
        (tokio::io::DuplexStream, Transport),
        (tokio::io::DuplexStream, Transport),
    ) {
        let params: snow::params::NoiseParams =
            "Noise_XX_25519_ChaChaPoly_BLAKE2s".parse().unwrap();
        let make = |initiator: bool| {
            let b = snow::Builder::new(params.clone());
            let k = b.generate_keypair().unwrap();
            let b = b.local_private_key(&k.private).unwrap();
            if initiator {
                b.build_initiator().unwrap()
            } else {
                b.build_responder().unwrap()
            }
        };
        let (mut i, mut r) = (make(true), make(false));
        let (mut msg, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
        for from_i in [true, false, true] {
            let (w, rd) = if from_i {
                (&mut i, &mut r)
            } else {
                (&mut r, &mut i)
            };
            let n = w.write_message(&[], &mut msg).unwrap();
            rd.read_message(&msg[..n], &mut out).unwrap();
        }
        let (a, b) = tokio::io::duplex(1 << 16);
        (
            (a, Transport::Classical(i.into_transport_mode().unwrap())),
            (b, Transport::Classical(r.into_transport_mode().unwrap())),
        )
    }

    /// One side of a relayed tunnel, as its local side sees it.
    struct Side {
        send: mpsc::Sender<Vec<u8>>,
        recv: mpsc::Receiver<Vec<u8>>,
        stop: Arc<Notify>,
        done: tokio::task::JoinHandle<Result<(), Failure>>,
    }

    /// Relays a tunnel between two sides.
    fn tunnel() -> (Side, Side) {
        let ((a, na), (b, nb)) = noise_pair();
        let side = |stream: tokio::io::DuplexStream, noise| {
            let (send, local_in) = mpsc::channel(PIECES);
            let (local_out, recv) = mpsc::channel(PIECES);
            let stop = Arc::new(Notify::new());
            let s = stop.clone();
            let done = tokio::spawn(async move {
                let mut wire = Wire::new(local_in, local_out);
                let how = Relay {
                    stop: &s,
                    cut: None,
                    resumable: false,
                    watches: false,
                };
                relay(stream, noise, how, &mut wire).await
            });
            Side {
                send,
                recv,
                stop,
                done,
            }
        };
        (side(a, na), side(b, nb))
    }

    /// Dropping the local consumer must release an idle service reader even on task cancellation.
    #[tokio::test]
    async fn dropping_service_channels_closes_an_idle_bridge() {
        let listener = tokio::net::TcpListener::bind((std::net::Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let client = tokio::net::TcpStream::connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (mut service, _) = listener.accept().await.unwrap();
        let (rx, tx, reading) = bridge(client, None);
        tx.send(b"last bytes".to_vec()).await.unwrap();
        drop((rx, tx));
        let mut data = Vec::new();
        tokio::time::timeout(Duration::from_secs(2), service.read_to_end(&mut data))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(data, b"last bytes");
        tokio::time::timeout(Duration::from_secs(1), reading)
            .await
            .expect("service reader still alive")
            .unwrap();
    }

    /// Ending the bridge must release a writer blocked by a non-reading local service.
    #[tokio::test]
    async fn closing_a_bridge_releases_a_stalled_service_writer() {
        let listener = tokio::net::TcpListener::bind((std::net::Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let socket = tokio::net::TcpSocket::new_v4().unwrap();
        socket.set_send_buffer_size(4096).unwrap();
        let client = socket
            .connect(listener.local_addr().unwrap())
            .await
            .unwrap();
        let (_service, _) = listener.accept().await.unwrap();
        let (rx, tx, reading) = bridge(client, None);
        for _ in 0..256 {
            match tokio::time::timeout(Duration::from_millis(100), tx.send(vec![1; PIECE])).await {
                Ok(sent) => sent.unwrap(),
                Err(_) => break,
            }
        }
        assert_eq!(tx.capacity(), 0, "service write queue did not fill");
        drop(rx);
        reading.await.unwrap();
        tokio::time::timeout(Duration::from_secs(2), tx.closed())
            .await
            .expect("stalled service writer still owns the channel");
    }

    /// Cancelling a relay must also close its reader while the remote end is idle.
    #[tokio::test]
    async fn cancelling_relay_releases_the_idle_reader() {
        let (mut a, b) = tunnel();
        b.send.send(b"ready".to_vec()).await.unwrap();
        assert_eq!(a.recv.recv().await.unwrap(), b"ready");
        a.done.abort();
        assert!(a.done.await.unwrap_err().is_cancelled());
        let ended = tokio::time::timeout(Duration::from_secs(1), a.recv.recv()).await;
        assert_eq!(ended.expect("relay reader still owns the channel"), None);
        let _ = tokio::time::timeout(Duration::from_secs(2), b.done)
            .await
            .unwrap();
    }

    /// A local close must interrupt an in-flight write to a peer that stopped reading.
    #[tokio::test]
    async fn closing_a_stalled_tunnel_interrupts_the_write() {
        let ((_, noise), _) = noise_pair();
        let (stream, mut peer) = tokio::io::duplex(1);
        let (_ends, mut wire) = pipe_for(false);
        let stop = Arc::new(Notify::new());
        let signal = stop.clone();
        let done = tokio::spawn(async move {
            let how = Relay {
                stop: &signal,
                cut: None,
                resumable: false,
                watches: false,
            };
            relay(stream, noise, how, &mut wire).await
        });
        peer.read_u8().await.unwrap();
        stop.notify_one();
        let result = tokio::time::timeout(Duration::from_secs(2), done).await;
        result
            .expect("local close waited for the peer")
            .unwrap()
            .unwrap();
    }

    /// A byte of a test stream at an offset, so order and content are
    /// checked.
    fn byte(at: usize) -> u8 {
        (at % 251) as u8
    }

    /// Writes `total` bytes into a side in pieces, counting what went in.
    fn produce(
        send: mpsc::Sender<Vec<u8>>,
        total: usize,
        sent: Arc<AtomicUsize>,
    ) -> tokio::task::JoinHandle<()> {
        tokio::spawn(async move {
            let mut at = 0;
            while at < total {
                let n = PIECE.min(total - at);
                let piece: Vec<u8> = (at..at + n).map(byte).collect();
                if send.send(piece).await.is_err() {
                    return;
                }
                at += n;
                sent.store(at, Ordering::Relaxed);
            }
        })
    }

    /// Reads `total` bytes from a side, checking each, pausing `pause`
    /// after each piece.
    async fn consume(recv: &mut mpsc::Receiver<Vec<u8>>, total: usize, pause: Duration) {
        let mut at = 0;
        while at < total {
            let piece = recv.recv().await.expect("the tunnel ended early");
            for (i, b) in piece.iter().enumerate() {
                assert_eq!(*b, byte(at + i), "byte {}", at + i);
            }
            at += piece.len();
            tokio::time::sleep(pause).await;
        }
    }

    /// A fast side waits for a slow one: what is in flight stays bounded
    /// (the pieces queued each way and the transport's buffer), however much
    /// the fast side has to send.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_fast_side_cannot_grow_memory() {
        let (a, mut b) = tunnel();
        let total = 50 << 20;
        let sent = Arc::new(AtomicUsize::new(0));
        let producer = produce(a.send.clone(), total, sent.clone());
        // Nobody reads for a while: the producer is held back.
        tokio::time::sleep(Duration::from_millis(500)).await;
        let held = sent.load(Ordering::Relaxed);
        let bound = 2 * PIECES * PIECE + (1 << 16) + 4 * PIECE;
        assert!(held <= bound, "{held} bytes went in with nobody reading");
        // A slow reader takes it all, in order, and the gap stays bounded.
        let mut read = 0;
        while read < total {
            let piece = b.recv.recv().await.unwrap();
            assert_eq!(piece[0], byte(read));
            read += piece.len();
            let ahead = sent.load(Ordering::Relaxed) - read;
            assert!(ahead <= bound, "{ahead} bytes ahead of the reader");
        }
        producer.await.unwrap();
        a.stop.notify_one();
        assert!(a.done.await.unwrap().is_ok());
        assert!(
            b.done.await.unwrap().is_ok(),
            "the goodbye ends the other side"
        );
    }

    /// Both directions full at once never wait on each other.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn both_directions_full_do_not_deadlock() {
        let (mut a, mut b) = tunnel();
        let total = 8 << 20;
        let (sa, sb) = (Arc::new(AtomicUsize::new(0)), Arc::new(AtomicUsize::new(0)));
        let pa = produce(a.send.clone(), total, sa);
        let pb = produce(b.send.clone(), total, sb);
        // Neither side reads until both queues are full.
        tokio::time::sleep(Duration::from_millis(300)).await;
        let both = async {
            tokio::join!(
                consume(&mut a.recv, total, Duration::ZERO),
                consume(&mut b.recv, total, Duration::ZERO)
            )
        };
        tokio::time::timeout(Duration::from_secs(60), both)
            .await
            .expect("both directions finish");
        pa.await.unwrap();
        pb.await.unwrap();
    }

    /// When a local side ends, what it sent still arrives, then the other
    /// side's local end closes.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_end_of_one_side_closes_the_other_after_its_bytes() {
        let (a, mut b) = tunnel();
        a.send.send(b"last words".to_vec()).await.unwrap();
        drop(a.send);
        assert_eq!(b.recv.recv().await.unwrap(), b"last words");
        assert!(b.recv.recv().await.is_none(), "closed after the bytes");
        assert!(a.done.await.unwrap().is_ok());
        assert!(b.done.await.unwrap().is_ok());
    }

    /// One side of a resumable tunnel over a run of connections, until its
    /// local side ends: each connection comes through `conns`, and `cut`
    /// ends the current one as a resume would.
    async fn carry(
        mut wire: Wire,
        mut conns: mpsc::Receiver<(tokio::io::DuplexStream, Transport)>,
        cut: Arc<Notify>,
        watches: bool,
    ) {
        let stop = Notify::new();
        while let Some((stream, noise)) = conns.recv().await {
            let how = Relay {
                stop: &stop,
                cut: Some(&cut),
                resumable: true,
                watches,
            };
            if relay(stream, noise, how, &mut wire).await.is_ok() {
                return;
            }
        }
    }

    /// A resumable tunnel whose connection is cut in the middle of a copy
    /// carries on over a new one: the other side gets every byte once, in
    /// order, the bytes in flight at the cut sent again from its count.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_resumed_tunnel_loses_and_repeats_nothing() {
        let (a_up_tx, a_up) = mpsc::channel(PIECES);
        let (a_down, _a_down_rx) = mpsc::channel(PIECES);
        let (b_up_tx, b_up) = mpsc::channel::<Vec<u8>>(PIECES);
        let (b_down, mut b_down_rx) = mpsc::channel(PIECES);
        let (a_conns_tx, a_conns) = mpsc::channel(1);
        let (b_conns_tx, b_conns) = mpsc::channel(1);
        let (a_cut, b_cut) = (Arc::new(Notify::new()), Arc::new(Notify::new()));
        tokio::spawn(carry(Wire::new(a_up, a_down), a_conns, a_cut.clone(), true));
        tokio::spawn(carry(
            Wire::new(b_up, b_down),
            b_conns,
            b_cut.clone(),
            false,
        ));
        let connect = |a: &mpsc::Sender<_>, b: &mpsc::Sender<_>| {
            let ((sa, na), (sb, nb)) = noise_pair();
            (a.try_send((sa, na)).is_ok(), b.try_send((sb, nb)).is_ok())
        };
        assert_eq!(connect(&a_conns_tx, &b_conns_tx), (true, true));
        // Two MiB in pieces of a few KiB, numbered by their bytes.
        const TOTAL: usize = 2 << 20;
        let data: Vec<u8> = (0..TOTAL).map(|i| (i % 251) as u8).collect();
        let sent = data.clone();
        tokio::spawn(async move {
            for piece in sent.chunks(3001) {
                if a_up_tx.send(piece.to_vec()).await.is_err() {
                    return;
                }
            }
        });
        let mut got = Vec::with_capacity(TOTAL);
        let mut cut_done = false;
        while got.len() < TOTAL {
            let piece = tokio::time::timeout(Duration::from_secs(10), b_down_rx.recv())
                .await
                .expect("bytes keep coming")
                .expect("the tunnel is open");
            got.extend_from_slice(&piece);
            if !cut_done && got.len() > TOTAL / 3 {
                cut_done = true;
                a_cut.notify_one();
                b_cut.notify_one();
                tokio::time::sleep(Duration::from_millis(50)).await;
                assert_eq!(connect(&a_conns_tx, &b_conns_tx), (true, true));
            }
        }
        assert_eq!(got.len(), TOTAL, "nothing repeated");
        assert!(got == data, "every byte once, in order");
        drop(b_up_tx);
    }

    #[test]
    fn udp_datagram_policy_enforces_leg_port_and_size() {
        assert!(UdpDatagram::decode(&[0, 0x04, 0x00, 1, 2]).is_some()); // leg 0, port 1024
        assert!(UdpDatagram::decode(&[1, 0xff, 0xff]).is_some()); // leg 1, port 65535
        assert!(UdpDatagram::decode(&[2, 0x10, 0x00, 1]).is_none()); // leg >= 2 rejected
        assert!(UdpDatagram::decode(&[0, 0x03, 0xff, 1]).is_none()); // port 1023 rejected
        assert!(UdpDatagram::decode(&[0, 0x00, 0x35, 1]).is_none()); // port 53 rejected
        let mut oversized = vec![0u8; 3 + MAX_UDP_PAYLOAD + 1];
        oversized[1] = 0x10;
        assert!(UdpDatagram::decode(&oversized).is_none());
    }

    /// An aborted UDP manager must release both idle leg readers and their senders.
    #[tokio::test]
    async fn cancelling_udp_bridge_releases_both_legs() {
        let peer = tokio::net::UdpSocket::bind((std::net::Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let port = peer.local_addr().unwrap().port();
        let (mut input, output, manager) = bridge_udp_verified(move |_, p| p == port);
        for leg in [0, 1] {
            output
                .send(UdpDatagram {
                    leg,
                    port,
                    payload: vec![leg],
                })
                .await
                .unwrap();
            let mut data = [0; 1];
            tokio::time::timeout(Duration::from_secs(2), peer.recv_from(&mut data))
                .await
                .unwrap()
                .unwrap();
            assert_eq!(data, [leg]);
        }
        manager.abort();
        assert!(manager.await.unwrap_err().is_cancelled());
        assert_eq!(
            tokio::time::timeout(Duration::from_secs(1), input.recv())
                .await
                .expect("UDP leg reader still alive"),
            None
        );
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn vnc_tunnel_relays_loopback_udp_and_cleans_up() {
        // Local loopback UDP echo server simulating Apple Screen Sharing media port.
        let echo = tokio::net::UdpSocket::bind((std::net::Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let port = echo.local_addr().unwrap().port();
        let echo_task = tokio::spawn(async move {
            let mut buf = [0u8; 1500];
            if let Ok((n, from)) = echo.recv_from(&mut buf).await {
                let _ = echo.send_to(&buf[..n], from).await;
            }
        });

        let ((a, na), (b, nb)) = noise_pair();
        let (ends, mut client_wire) = pipe();
        let (h_up_tx, h_up_rx) = mpsc::channel(PIECES);
        let (h_down_tx, _h_down_rx) = mpsc::channel(PIECES);
        let mut host_wire = Wire::new(h_up_rx, h_down_tx);
        let (udp_in, udp_out, udp_task) = bridge_udp_verified(move |leg, p| leg == 0 && p == port);
        host_wire.attach_udp(udp_in, udp_out);

        let stop_c = Arc::new(Notify::new());
        let stop_h = Arc::new(Notify::new());
        let sc = stop_c.clone();
        let sh = stop_h.clone();
        let c_task = tokio::spawn(async move {
            let how = Relay {
                stop: &sc,
                cut: None,
                resumable: false,
                watches: false,
            };
            relay(a, na, how, &mut client_wire).await
        });
        let h_task = tokio::spawn(async move {
            let how = Relay {
                stop: &sh,
                cut: None,
                resumable: false,
                watches: false,
            };
            relay(b, nb, how, &mut host_wire).await
        });

        ends.udp_up
            .send(UdpDatagram {
                leg: 0,
                port,
                payload: b"srtp-hello".to_vec(),
            })
            .await
            .unwrap();
        let reply = tokio::time::timeout(Duration::from_secs(5), async {
            ends.udp_down.lock().await.recv().await
        })
        .await
        .expect("udp echo arrives")
        .expect("udp channel open");
        assert_eq!(reply.leg, 0);
        assert_eq!(reply.port, port);
        assert_eq!(reply.payload, b"srtp-hello");

        stop_c.notify_one();
        let _ = tokio::time::timeout(Duration::from_secs(5), c_task).await;
        let _ = tokio::time::timeout(Duration::from_secs(5), h_task).await;
        udp_task.abort();
        echo_task.abort();
        drop(h_up_tx);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn vnc_udp_refuses_unverified_ports_while_keeping_tcp_alive() {
        let decoy = tokio::net::UdpSocket::bind((std::net::Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let decoy_port = decoy.local_addr().unwrap().port();
        let apple_rfb = Arc::new(AtomicBool::new(false));
        let flag = apple_rfb.clone();
        let (_udp_in, udp_out, udp_task) = bridge_udp_verified(move |_leg, port| {
            flag.load(Ordering::Acquire) && port != decoy_port
        });

        // Before Apple RFB 003.889 greeting (and for any unverified port), nothing reaches decoy.
        udp_out
            .send(UdpDatagram {
                leg: 0,
                port: decoy_port,
                payload: b"probe".to_vec(),
            })
            .await
            .unwrap();
        apple_rfb.store(true, Ordering::Release);
        udp_out
            .send(UdpDatagram {
                leg: 0,
                port: decoy_port,
                payload: b"probe-2".to_vec(),
            })
            .await
            .unwrap();
        let mut buf = [0u8; 64];
        let got = tokio::time::timeout(Duration::from_millis(120), decoy.recv_from(&mut buf)).await;
        assert!(
            got.is_err(),
            "unverified local UDP port must receive nothing"
        );
        udp_task.abort();
    }

    #[test]
    fn apple_rfb_greeting_and_lsof_owner_checks_fail_closed() {
        let flag = Arc::new(AtomicBool::new(false));
        let mut s = GreetingSniffer::new(flag.clone());
        s.feed(b"RFB 003.");
        assert!(!flag.load(Ordering::Acquire));
        s.feed(b"008\nrest");
        assert!(!flag.load(Ordering::Acquire), "standard VNC 3.8 stays off");

        let flag2 = Arc::new(AtomicBool::new(false));
        let mut s2 = GreetingSniffer::new(flag2.clone());
        s2.feed(b"RFB 003");
        s2.feed(b".889\nextra");
        assert!(
            flag2.load(Ordering::Acquire),
            "Apple Screen Sharing detected"
        );

        let lo: std::net::IpAddr = "127.0.0.1".parse().unwrap();
        let lan: std::net::IpAddr = "192.168.1.10".parse().unwrap();
        let good = "p123\ncavconferenced\nf4\nn127.0.0.1:16402->192.168.1.10:16402\n";
        assert!(parse_lsof_udp_owner(good, lo, lan, 16402));
        assert!(!parse_lsof_udp_owner(good, lo, lan, 16403));
        assert!(!parse_lsof_udp_owner(
            good,
            lo,
            "192.168.1.99".parse().unwrap(),
            16402
        ));
        let wildcard = "p124\ncScreensharingAgent\nf5\nn*:16404\n";
        assert!(parse_lsof_udp_owner(wildcard, lo, lan, 16404));
        let unrelated = "p555\ncdnsmasq\nf6\nn127.0.0.1:16402\n";
        assert!(!parse_lsof_udp_owner(unrelated, lo, lan, 16402));
        assert!(!parse_lsof_udp_owner("", lo, lan, 16402));
    }
}
