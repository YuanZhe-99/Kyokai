//! Pure-Rust KCP-Turbo ARQ transport with independent Control/Video/Bulk streams
//! and zero-HOL unreliable datagrams over any UDP socket.
//!
//! Wire packets start with `MAGIC` (`[0x1B, 0x4B]`), whose first byte has bit 6
//! cleared (`0x40 == 0`), making them 100 % disjoint from RFC 9000 QUIC packets
//! so both protocols share UDP port 47310 cleanly inside [`crate::transport`].
//!
//! Security note: KCP is an untrusted transport pipe. Every session still runs
//! Kyokai's end-to-end Noise XX + ML-KEM-1024 + Ed25519 + ML-DSA-65 + OPAQUE
//! authentication and encrypts all streams and datagrams end-to-end.

use std::collections::{BTreeMap, HashMap, VecDeque};
use std::io;
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::Arc;
use std::sync::atomic::{AtomicU32, AtomicUsize, Ordering};
use std::task::{Context, Poll};
use std::time::{Duration, Instant};

use bytes::{BufMut, Bytes, BytesMut};
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::sync::{Notify, mpsc};

/// 2-byte wire prefix (`\x1BK`); bit 6 of byte 0 is 0, disjoint from QUIC.
pub const MAGIC: [u8; 2] = [0x1B, 0x4B];
/// Fixed wire header length in bytes.
const HEADER_LEN: usize = 24;
/// Maximum payload bytes per KCP segment (keeps total UDP datagram <= 1164 B,
/// fitting EasyTier's 1284-byte IPv4 overlay MTU with zero IP fragmentation).
pub const MAX_SEG_PAYLOAD: usize = 1140;
/// Maximum unreliable datagram payload size.
pub const MAX_DGRAM_PAYLOAD: usize = 1140;

/// Fast KCP turbo flush tick interval.
const TICK: Duration = Duration::from_millis(10);
/// Initial RTO before first RTT measurement.
const RTO_INIT_MS: u32 = 60;
/// Aggressive turbo minimum RTO (vs TCP's 200-1000 ms).
const RTO_MIN_MS: u32 = 30;
/// Bounded maximum RTO (1.5x backoff instead of TCP's 2x explosion).
const RTO_MAX_MS: u32 = 400;
/// Fast-retransmit threshold on out-of-order SACK skip count.
const FAST_RESEND: u8 = 2;
/// Minimum and maximum congestion window in segments.
const CWND_MIN: u32 = 12;
const CWND_INIT: u32 = 32;
const CWND_MAX: u32 = 512;
/// Maximum out-of-order segments buffered per channel.
const MAX_RECV_OOO: usize = 512;
/// Maximum queued send segments per channel before applying backpressure.
const MAX_SEND_QUEUE: usize = 32;
/// Idle connection expiry if no packet arrives from the peer.
const IDLE_TIMEOUT: Duration = Duration::from_secs(18);
/// Keepalive ping interval when idle.
const KEEPALIVE_EVERY: Duration = Duration::from_secs(4);
/// Maximum concurrent KCP connections per endpoint.
const MAX_CONNS: usize = 64;

/// KCP wire command tags.
const CMD_SYN: u8 = 1;
const CMD_SYN_ACK: u8 = 2;
const CMD_PUSH: u8 = 3;
const CMD_ACK: u8 = 4;
const CMD_DGRAM: u8 = 5;
const CMD_FIN: u8 = 6;
const CMD_PING: u8 = 7;

/// Reliable stream channel indices (strict priority order: Control > Video > Bulk).
pub const CHAN_CONTROL: usize = 0;
pub const CHAN_VIDEO: usize = 1;
pub const CHAN_BULK: usize = 2;
const NUM_CHANS: usize = 3;

/// Checks whether a raw UDP payload carries Kyokai's KCP-Turbo prefix.
#[inline]
pub fn is_kcp_packet(pkt: &[u8]) -> bool {
    pkt.len() >= HEADER_LEN && pkt[0] == MAGIC[0] && pkt[1] == MAGIC[1]
}

/// Decoded KCP wire header.
#[derive(Clone, Copy, Debug)]
struct Header {
    cmd: u8,
    chan: u8,
    conv: u32,
    sn: u32,
    una: u32,
    sack_mask: u32,
    ts: u32,
}

impl Header {
    /// Parses a 24-byte header and returns `(header, payload)`.
    fn decode(pkt: &[u8]) -> Option<(Self, &[u8])> {
        if !is_kcp_packet(pkt) {
            return None;
        }
        let cmd = pkt[2];
        let chan = pkt[3];
        let conv = u32::from_be_bytes([pkt[4], pkt[5], pkt[6], pkt[7]]);
        let sn = u32::from_be_bytes([pkt[8], pkt[9], pkt[10], pkt[11]]);
        let una = u32::from_be_bytes([pkt[12], pkt[13], pkt[14], pkt[15]]);
        let sack_mask = u32::from_be_bytes([pkt[16], pkt[17], pkt[18], pkt[19]]);
        let ts = u32::from_be_bytes([pkt[20], pkt[21], pkt[22], pkt[23]]);
        Some((
            Self {
                cmd,
                chan,
                conv,
                sn,
                una,
                sack_mask,
                ts,
            },
            &pkt[HEADER_LEN..],
        ))
    }

    /// Serializes this header followed by `payload` into a fresh `Bytes`.
    fn encode(&self, payload: &[u8]) -> Bytes {
        let mut buf = BytesMut::with_capacity(HEADER_LEN + payload.len());
        buf.put_slice(&MAGIC);
        buf.put_u8(self.cmd);
        buf.put_u8(self.chan);
        buf.put_u32(self.conv);
        buf.put_u32(self.sn);
        buf.put_u32(self.una);
        buf.put_u32(self.sack_mask);
        buf.put_u32(self.ts);
        buf.put_slice(payload);
        buf.freeze()
    }
}

/// One in-flight reliable KCP segment awaiting acknowledgement.
struct TxSeg {
    sn: u32,
    data: Bytes,
    first_sent_ms: u32,
    resend_at_ms: u32,
    rto_ms: u32,
    fastack: u8,
    xmit: u8,
    sacked: bool,
}

/// Per-channel reliable ordered send & receive ARQ state.
struct ChannelState {
    snd_nxt: u32,
    snd_una: u32,
    snd_queue: VecDeque<Bytes>,
    queued: Arc<AtomicUsize>,
    snd_buf: VecDeque<TxSeg>,
    rcv_nxt: u32,
    rcv_ooo: BTreeMap<u32, Bytes>,
    need_ack: bool,
    ack_ts: u32,
    ack_sn: u32,
    app_rx_tx: mpsc::Sender<Bytes>,
}

impl ChannelState {
    fn new(app_rx_tx: mpsc::Sender<Bytes>, queued: Arc<AtomicUsize>) -> Self {
        Self {
            snd_nxt: 0,
            snd_una: 0,
            snd_queue: VecDeque::new(),
            queued,
            snd_buf: VecDeque::new(),
            rcv_nxt: 0,
            rcv_ooo: BTreeMap::new(),
            need_ack: false,
            ack_ts: 0,
            ack_sn: 0,
            app_rx_tx,
        }
    }

    /// Computes a 32-bit SACK bitmask covering `rcv_nxt + 1 ..= rcv_nxt + 32`.
    fn sack_mask(&self) -> u32 {
        let mut mask = 0u32;
        for i in 0..32u32 {
            let seq = self.rcv_nxt.wrapping_add(1).wrapping_add(i);
            if self.rcv_ooo.contains_key(&seq) {
                mask |= 1u32 << i;
            }
        }
        mask
    }

    /// Ingests an incoming `CMD_PUSH` segment, advancing contiguous delivery.
    fn on_data(&mut self, sn: u32, ts: u32, payload: Bytes) {
        self.need_ack = true;
        self.ack_ts = ts;
        self.ack_sn = sn;

        let diff = sn.wrapping_sub(self.rcv_nxt) as i32;
        if diff < 0 {
            // Duplicate of already-delivered sequence; still ACK it.
            return;
        }
        if diff as usize >= MAX_RECV_OOO {
            return;
        }
        if diff == 0 {
            let _ = self.app_rx_tx.try_send(payload);
            self.rcv_nxt = self.rcv_nxt.wrapping_add(1);
            while let Some(next) = self.rcv_ooo.remove(&self.rcv_nxt) {
                let _ = self.app_rx_tx.try_send(next);
                self.rcv_nxt = self.rcv_nxt.wrapping_add(1);
            }
        } else {
            self.rcv_ooo.entry(sn).or_insert(payload);
        }
    }

    /// Applies cumulative `una` and 32-bit `sack_mask` to `snd_buf`.
    /// Returns `(acked_count, newly_sacked_highest_sn)`.
    fn on_ack(&mut self, una: u32, sack_mask: u32, ack_sn: u32) -> (u32, bool) {
        let mut acked = 0u32;
        while let Some(front) = self.snd_buf.front() {
            if (una.wrapping_sub(front.sn) as i32) > 0 {
                self.snd_buf.pop_front();
                acked += 1;
            } else {
                break;
            }
        }
        self.snd_una = una;

        let mut loss_hint = false;
        let mut highest_seen = una;
        for seg in &mut self.snd_buf {
            let off = seg.sn.wrapping_sub(una) as i32;
            let in_sack = off > 0 && off <= 32 && (sack_mask & (1u32 << (off - 1))) != 0;
            if in_sack || seg.sn == ack_sn {
                seg.sacked = true;
                if (seg.sn.wrapping_sub(highest_seen) as i32) > 0 {
                    highest_seen = seg.sn;
                }
            }
        }
        for seg in &mut self.snd_buf {
            if !seg.sacked && (highest_seen.wrapping_sub(seg.sn) as i32) > 0 {
                seg.fastack = seg.fastack.saturating_add(1);
                if seg.fastack >= FAST_RESEND {
                    loss_hint = true;
                }
            }
        }
        (acked, loss_hint)
    }

    fn inflight(&self) -> u32 {
        self.snd_buf.iter().filter(|s| !s.sacked).count() as u32
    }
}

/// Messages sent from application streams into a KCP connection's driver task.
enum AppTx {
    Data(usize, Bytes),
    Dgram(Bytes),
    Close,
}

/// RTT + delay-aware gentle congestion controller shared across a KCP connection.
struct TurboCc {
    srtt_ms: u32,
    rttvar_ms: u32,
    rto_ms: u32,
    min_rtt_ms: u32,
    have_rtt: bool,
    cwnd: u32,
    ssthresh: u32,
    ca_acked: u32,
    last_reduce_ms: u32,
}

impl Default for TurboCc {
    fn default() -> Self {
        Self {
            srtt_ms: 40,
            rttvar_ms: 20,
            rto_ms: RTO_INIT_MS,
            min_rtt_ms: 0,
            have_rtt: false,
            cwnd: CWND_INIT,
            ssthresh: 64,
            ca_acked: 0,
            last_reduce_ms: 0,
        }
    }
}

impl TurboCc {
    fn update_rtt(&mut self, rtt_ms: u32, now_ms: u32) {
        let rtt = rtt_ms.clamp(1, 5_000);
        if !self.have_rtt {
            self.have_rtt = true;
            self.srtt_ms = rtt;
            self.rttvar_ms = rtt / 2;
            self.min_rtt_ms = rtt;
        } else {
            self.min_rtt_ms = self.min_rtt_ms.min(rtt);
            let diff = self.srtt_ms.abs_diff(rtt);
            self.rttvar_ms = (self.rttvar_ms * 3 + diff) / 4;
            self.srtt_ms = (self.srtt_ms * 7 + rtt) / 8;
        }
        self.rto_ms = (self.srtt_ms + (self.rttvar_ms * 2).max(10)).clamp(RTO_MIN_MS, RTO_MAX_MS);

        // Delay-aware bufferbloat guard: when excess queuing delay exceeds
        // 25 ms, trim cwnd smoothly (at most once per RTT) so KCP stays under
        // shallow 60 ms drop-tail bottleneck queues instead of oscillating.
        let excess = self.srtt_ms.saturating_sub(self.min_rtt_ms);
        if excess > 25 && now_ms.wrapping_sub(self.last_reduce_ms) >= self.srtt_ms.max(40) {
            self.cwnd = ((self.cwnd * 80) / 100).max(CWND_MIN);
            self.ssthresh = self.cwnd;
            self.ca_acked = 0;
            self.last_reduce_ms = now_ms;
        }
    }

    fn on_acked(&mut self, count: u32) {
        if count == 0 {
            return;
        }
        let excess = if self.have_rtt {
            self.srtt_ms.saturating_sub(self.min_rtt_ms)
        } else {
            0
        };
        if excess >= 20 {
            return;
        }
        if self.cwnd < self.ssthresh {
            self.cwnd = self.cwnd.saturating_add(count).min(self.ssthresh);
        } else {
            self.ca_acked = self.ca_acked.saturating_add(count);
            while self.ca_acked >= self.cwnd.max(1) {
                self.ca_acked -= self.cwnd.max(1);
                self.cwnd = self.cwnd.saturating_add(1).min(CWND_MAX);
            }
        }
    }

    fn on_loss(&mut self, now_ms: u32, timeout: bool) {
        if now_ms.wrapping_sub(self.last_reduce_ms) < self.srtt_ms.max(40) {
            return;
        }
        self.last_reduce_ms = now_ms;
        let excess = if self.have_rtt {
            self.srtt_ms.saturating_sub(self.min_rtt_ms)
        } else {
            0
        };
        if timeout || excess > 20 {
            // Congested loss: trim cwnd by 30 % and enter congestion avoidance.
            self.cwnd = ((self.cwnd * 7) / 10).max(CWND_MIN);
            self.ssthresh = self.cwnd;
            self.ca_acked = 0;
        } else {
            // Random wireless/WAN loss without queue: gentle 10 % trim.
            self.cwnd = ((self.cwnd * 9) / 10).max(CWND_MIN);
            self.ssthresh = self.cwnd;
        }
    }
}

/// Abstract UDP datagram sink used by [`KcpEndpoint`] so KCP runs identically
/// over EasyTier's `DataPlaneUdpSocket`, OS `tokio::net::UdpSocket`, or
/// in-memory simulated lossy links in unit tests.
pub type UdpTx = mpsc::Sender<(SocketAddr, Bytes)>;

/// One bidirectional KCP-Turbo reliable channel implementing `AsyncRead` + `AsyncWrite`.
pub struct KcpStream {
    read: KcpRecvStream,
    write: KcpSendStream,
}

impl KcpStream {
    /// Splits this stream into independent read and write halves.
    pub fn split(self) -> (KcpRecvStream, KcpSendStream) {
        (self.read, self.write)
    }
}

impl AsyncRead for KcpStream {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.read).poll_read(cx, buf)
    }
}

impl AsyncWrite for KcpStream {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.write).poll_write(cx, buf)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.write).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.write).poll_shutdown(cx)
    }
}

/// Receive half of one reliable ordered KCP channel.
pub struct KcpRecvStream {
    rx: mpsc::Receiver<Bytes>,
    pending: Bytes,
}

impl AsyncRead for KcpRecvStream {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        if self.pending.is_empty() {
            match self.rx.poll_recv(cx) {
                Poll::Ready(Some(chunk)) => self.pending = chunk,
                Poll::Ready(None) => return Poll::Ready(Ok(())),
                Poll::Pending => return Poll::Pending,
            }
        }
        let n = self.pending.len().min(buf.remaining());
        buf.put_slice(&self.pending.split_to(n));
        Poll::Ready(Ok(()))
    }
}

/// Send half of one reliable ordered KCP channel.
pub struct KcpSendStream {
    chan: usize,
    tx: mpsc::Sender<AppTx>,
    queued: Arc<AtomicUsize>,
    wake: Arc<Notify>,
}

impl AsyncWrite for KcpSendStream {
    fn poll_write(
        self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        if buf.is_empty() {
            return Poll::Ready(Ok(0));
        }
        // Apply per-channel backpressure on Video/Bulk so Control/Datagrams
        // never wait behind a saturated video stream and reliable bytes are
        // never dropped.
        let cap = if self.chan == CHAN_CONTROL {
            256
        } else {
            MAX_SEND_QUEUE
        };
        if self.queued.load(Ordering::Relaxed) >= cap {
            if self.tx.is_closed() {
                return Poll::Ready(Err(io::Error::new(io::ErrorKind::BrokenPipe, "kcp closed")));
            }
            let waker = cx.waker().clone();
            let wake = self.wake.clone();
            tokio::spawn(async move {
                tokio::time::sleep(Duration::from_millis(2)).await;
                wake.notify_one();
                waker.wake();
            });
            return Poll::Pending;
        }
        // Slice into segment-sized chunks so backpressure stays smooth.
        let n = buf.len().min(MAX_SEG_PAYLOAD);
        self.queued.fetch_add(1, Ordering::Relaxed);
        match self
            .tx
            .try_send(AppTx::Data(self.chan, Bytes::copy_from_slice(&buf[..n])))
        {
            Ok(()) => {
                self.wake.notify_one();
                Poll::Ready(Ok(n))
            }
            Err(mpsc::error::TrySendError::Full(_)) => {
                self.queued.fetch_sub(1, Ordering::Relaxed);
                let waker = cx.waker().clone();
                let wake = self.wake.clone();
                tokio::spawn(async move {
                    tokio::time::sleep(Duration::from_millis(2)).await;
                    wake.notify_one();
                    waker.wake();
                });
                Poll::Pending
            }
            Err(mpsc::error::TrySendError::Closed(_)) => {
                self.queued.fetch_sub(1, Ordering::Relaxed);
                Poll::Ready(Err(io::Error::new(io::ErrorKind::BrokenPipe, "kcp closed")))
            }
        }
    }

    fn poll_flush(self: Pin<&mut Self>, _cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        self.wake.notify_one();
        Poll::Ready(Ok(()))
    }

    fn poll_shutdown(self: Pin<&mut Self>, _cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        let _ = self.tx.try_send(AppTx::Close);
        self.wake.notify_one();
        Poll::Ready(Ok(()))
    }
}

/// One live multi-channel KCP-Turbo connection.
pub struct KcpConn {
    peer: SocketAddr,
    tx: mpsc::Sender<AppTx>,
    wake: Arc<Notify>,
    rtt_ms: Arc<AtomicU32>,
    control: Option<KcpStream>,
    video: Option<KcpStream>,
    bulk: Option<KcpStream>,
    dgram_rx: Option<mpsc::Receiver<Bytes>>,
}

impl KcpConn {
    /// Remote peer socket address.
    pub fn peer_addr(&self) -> SocketAddr {
        self.peer
    }

    /// Takes the Control reliable stream (channel 0, highest priority).
    pub fn take_control(&mut self) -> Option<KcpStream> {
        self.control.take()
    }

    /// Takes the Video reliable stream (channel 1).
    pub fn take_video(&mut self) -> Option<KcpStream> {
        self.video.take()
    }

    /// Takes the Bulk reliable stream (channel 2, lowest priority).
    pub fn take_bulk(&mut self) -> Option<KcpStream> {
        self.bulk.take()
    }

    /// Takes the unreliable datagram receiver (zero-HOL audio, probes, cursor).
    pub fn take_datagram_rx(&mut self) -> Option<mpsc::Receiver<Bytes>> {
        self.dgram_rx.take()
    }

    /// Returns a cheap cloneable handle for sending unreliable datagrams and
    /// reading live smoothed RTT.
    pub fn datagram_sender(&self) -> KcpDatagramSender {
        KcpDatagramSender {
            tx: self.tx.clone(),
            wake: self.wake.clone(),
            rtt_ms: self.rtt_ms.clone(),
        }
    }

    /// Sends one unreliable zero-HOL datagram immediately.
    #[cfg(test)]
    pub fn send_datagram(&self, payload: Bytes) -> bool {
        if payload.len() > MAX_DGRAM_PAYLOAD {
            return false;
        }
        let ok = self.tx.try_send(AppTx::Dgram(payload)).is_ok();
        if ok {
            self.wake.notify_one();
        }
        ok
    }

    /// Latest smoothed RTT in milliseconds (0 before first sample).
    #[cfg(test)]
    pub fn rtt_ms(&self) -> u32 {
        self.rtt_ms.load(Ordering::Relaxed)
    }

    /// Closes this KCP connection gracefully.
    pub fn close(&self) {
        let _ = self.tx.try_send(AppTx::Close);
        self.wake.notify_one();
    }
}

/// Cloneable sender for unreliable KCP datagrams and RTT queries.
#[derive(Clone)]
pub struct KcpDatagramSender {
    tx: mpsc::Sender<AppTx>,
    wake: Arc<Notify>,
    rtt_ms: Arc<AtomicU32>,
}

impl KcpDatagramSender {
    /// Sends one unreliable zero-HOL datagram (never waits on stream queues).
    pub fn send(&self, payload: Bytes) -> bool {
        if payload.len() > MAX_DGRAM_PAYLOAD {
            return false;
        }
        let ok = self.tx.try_send(AppTx::Dgram(payload)).is_ok();
        if ok {
            self.wake.notify_one();
        }
        ok
    }

    /// Latest smoothed RTT in milliseconds.
    pub fn rtt_ms(&self) -> u32 {
        self.rtt_ms.load(Ordering::Relaxed)
    }
}

/// Spawns one KCP-Turbo connection task and returns `(KcpConn, packet_ingress_tx)`.
fn spawn_conn(
    conv: u32,
    peer: SocketAddr,
    udp_tx: UdpTx,
    is_client: bool,
    ready_tx: Option<tokio::sync::oneshot::Sender<()>>,
) -> (KcpConn, mpsc::Sender<(Header, Bytes)>) {
    let (app_tx, mut app_rx) = mpsc::channel::<AppTx>(256);
    let (pkt_tx, mut pkt_rx) = mpsc::channel::<(Header, Bytes)>(1024);
    let (dgram_tx, dgram_rx) = mpsc::channel::<Bytes>(128);
    let wake = Arc::new(Notify::new());
    let rtt_ms = Arc::new(AtomicU32::new(0));

    let mut chans = Vec::with_capacity(NUM_CHANS);
    let mut streams = Vec::with_capacity(NUM_CHANS);
    for c in 0..NUM_CHANS {
        let (rx_tx, rx_rx) = mpsc::channel::<Bytes>(512);
        let queued = Arc::new(AtomicUsize::new(0));
        chans.push(ChannelState::new(rx_tx, queued.clone()));
        streams.push(KcpStream {
            read: KcpRecvStream {
                rx: rx_rx,
                pending: Bytes::new(),
            },
            write: KcpSendStream {
                chan: c,
                tx: app_tx.clone(),
                queued,
                wake: wake.clone(),
            },
        });
    }
    let mut streams_iter = streams.into_iter();
    let control = streams_iter.next();
    let video = streams_iter.next();
    let bulk = streams_iter.next();

    let wake_task = wake.clone();
    let rtt_task = rtt_ms.clone();
    tokio::spawn(async move {
        let started = Instant::now();
        let now_ms = || started.elapsed().as_millis() as u32;
        let mut cc = TurboCc::default();
        let mut last_heard = Instant::now();
        let mut last_keepalive = Instant::now();
        let mut syn_wait = is_client;
        let mut last_syn = Instant::now() - Duration::from_secs(1);
        let mut ready_tx = ready_tx;
        let mut tick = tokio::time::interval(TICK);
        tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);

        let send_udp = |hdr: Header, payload: &[u8]| {
            let _ = udp_tx.try_send((peer, hdr.encode(payload)));
        };

        // Server immediately replies SYN_ACK to the client's SYN.
        if !is_client {
            send_udp(
                Header {
                    cmd: CMD_SYN_ACK,
                    chan: 0,
                    conv,
                    sn: 0,
                    una: 0,
                    sack_mask: 0,
                    ts: now_ms(),
                },
                &[],
            );
        }

        loop {
            tokio::select! {
                biased;
                pkt = pkt_rx.recv() => {
                    let Some((hdr, payload)) = pkt else { break; };
                    last_heard = Instant::now();
                    let cur = now_ms();
                    match hdr.cmd {
                        CMD_SYN if !is_client => {
                            send_udp(
                                Header {
                                    cmd: CMD_SYN_ACK,
                                    chan: 0,
                                    conv,
                                    sn: 0,
                                    una: 0,
                                    sack_mask: 0,
                                    ts: hdr.ts,
                                },
                                &[],
                            );
                        }
                        CMD_SYN_ACK if is_client => {
                            let sample = cur.wrapping_sub(hdr.ts);
                            if sample < 5_000 {
                                cc.update_rtt(sample, cur);
                                rtt_task.store(cc.srtt_ms, Ordering::Relaxed);
                            }
                            if syn_wait {
                                syn_wait = false;
                                if let Some(tx) = ready_tx.take() {
                                    let _ = tx.send(());
                                }
                            }
                        }
                        CMD_PUSH => {
                            let idx = hdr.chan as usize;
                            if idx < NUM_CHANS {
                                chans[idx].on_data(hdr.sn, hdr.ts, payload);
                                // Immediate ACK for low-latency feedback.
                                let una = chans[idx].rcv_nxt;
                                let mask = chans[idx].sack_mask();
                                chans[idx].need_ack = false;
                                send_udp(
                                    Header {
                                        cmd: CMD_ACK,
                                        chan: hdr.chan,
                                        conv,
                                        sn: hdr.sn,
                                        una,
                                        sack_mask: mask,
                                        ts: hdr.ts,
                                    },
                                    &[],
                                );
                            }
                        }
                        CMD_ACK => {
                            let idx = hdr.chan as usize;
                            if idx < NUM_CHANS {
                                let sample = cur.wrapping_sub(hdr.ts);
                                if sample < 5_000 {
                                    cc.update_rtt(sample, cur);
                                    rtt_task.store(cc.srtt_ms, Ordering::Relaxed);
                                }
                                let (acked, fast_loss) =
                                    chans[idx].on_ack(hdr.una, hdr.sack_mask, hdr.sn);
                                cc.on_acked(acked);
                                if fast_loss {
                                    cc.on_loss(cur, false);
                                }
                            }
                        }
                        CMD_DGRAM => {
                            let _ = dgram_tx.try_send(payload);
                        }
                        CMD_PING => {
                            send_udp(
                                Header {
                                    cmd: CMD_ACK,
                                    chan: 0xFF,
                                    conv,
                                    sn: hdr.sn,
                                    una: 0,
                                    sack_mask: 0,
                                    ts: hdr.ts,
                                },
                                &[],
                            );
                        }
                        CMD_FIN => break,
                        _ => {}
                    }
                    // Extra RTT update from ping replies (`chan == 0xFF`).
                    if hdr.cmd == CMD_ACK && hdr.chan == 0xFF {
                        let sample = cur.wrapping_sub(hdr.ts);
                        if sample < 5_000 {
                            cc.update_rtt(sample, cur);
                            rtt_task.store(cc.srtt_ms, Ordering::Relaxed);
                        }
                    }
                }
                msg = app_rx.recv() => {
                    match msg {
                        Some(AppTx::Data(c, data)) if c < NUM_CHANS => {
                            chans[c].snd_queue.push_back(data);
                        }
                        Some(AppTx::Dgram(data)) => {
                            // Unreliable datagrams bypass ALL stream queues immediately.
                            if !syn_wait {
                                send_udp(
                                    Header {
                                        cmd: CMD_DGRAM,
                                        chan: 0,
                                        conv,
                                        sn: 0,
                                        una: 0,
                                        sack_mask: 0,
                                        ts: now_ms(),
                                    },
                                    &data,
                                );
                            }
                        }
                        Some(AppTx::Close) | None => {
                            send_udp(
                                Header {
                                    cmd: CMD_FIN,
                                    chan: 0,
                                    conv,
                                    sn: 0,
                                    una: 0,
                                    sack_mask: 0,
                                    ts: now_ms(),
                                },
                                &[],
                            );
                            break;
                        }
                        _ => {}
                    }
                }
                _ = wake_task.notified() => {}
                _ = tick.tick() => {
                    if last_heard.elapsed() >= IDLE_TIMEOUT {
                        break;
                    }
                }
            }

            let cur = now_ms();
            if syn_wait {
                if last_syn.elapsed() >= Duration::from_millis(80) {
                    last_syn = Instant::now();
                    send_udp(
                        Header {
                            cmd: CMD_SYN,
                            chan: 0,
                            conv,
                            sn: 0,
                            una: 0,
                            sack_mask: 0,
                            ts: cur,
                        },
                        &[],
                    );
                }
                continue;
            }

            // Periodic keepalive when idle.
            if last_keepalive.elapsed() >= KEEPALIVE_EVERY {
                last_keepalive = Instant::now();
                send_udp(
                    Header {
                        cmd: CMD_PING,
                        chan: 0,
                        conv,
                        sn: 0,
                        una: 0,
                        sack_mask: 0,
                        ts: cur,
                    },
                    &[],
                );
            }

            // Flush channels in strict priority order: Control (0) -> Video (1) -> Bulk (2).
            let mut total_inflight: u32 = chans.iter().map(ChannelState::inflight).sum();
            let video_queued = !chans[CHAN_VIDEO].snd_queue.is_empty();
            let mut timeout_seen = false;
            for (c_idx, ch) in chans.iter_mut().enumerate() {
                let sack_mask = ch.sack_mask();
                let rcv_nxt = ch.rcv_nxt;
                if ch.need_ack {
                    ch.need_ack = false;
                    send_udp(
                        Header {
                            cmd: CMD_ACK,
                            chan: c_idx as u8,
                            conv,
                            sn: ch.ack_sn,
                            una: rcv_nxt,
                            sack_mask,
                            ts: ch.ack_ts,
                        },
                        &[],
                    );
                }

                // 1. Retransmit fast-resend or timed-out segments first.
                for seg in &mut ch.snd_buf {
                    if seg.sacked {
                        continue;
                    }
                    let fast = seg.fastack >= FAST_RESEND;
                    let expired = (cur.wrapping_sub(seg.resend_at_ms) as i32) >= 0;
                    if fast || expired {
                        if expired {
                            timeout_seen = true;
                            // KCP turbo 1.5x backoff instead of TCP's 2x.
                            seg.rto_ms =
                                (seg.rto_ms.saturating_mul(3) / 2).clamp(RTO_MIN_MS, RTO_MAX_MS);
                        } else {
                            seg.fastack = 0;
                            seg.rto_ms = cc.rto_ms;
                        }
                        seg.resend_at_ms = cur.wrapping_add(seg.rto_ms);
                        seg.xmit = seg.xmit.saturating_add(1);
                        send_udp(
                            Header {
                                cmd: CMD_PUSH,
                                chan: c_idx as u8,
                                conv,
                                sn: seg.sn,
                                una: rcv_nxt,
                                sack_mask,
                                ts: cur,
                            },
                            &seg.data,
                        );
                    }
                }

                // 2. Transmit fresh queued segments up to congestion window,
                // pacing non-control bursts smoothly across the RTT so shallow
                // drop-tail queues do not overflow in a single flush.
                let limit = if c_idx == CHAN_CONTROL {
                    cc.cwnd.saturating_add(16)
                } else if c_idx == CHAN_BULK {
                    // Bulk yields whenever video has backlog.
                    if video_queued { 0 } else { cc.cwnd }
                } else {
                    cc.cwnd
                };
                let max_burst = if c_idx == CHAN_CONTROL {
                    16
                } else {
                    (cc.cwnd / (cc.srtt_ms / 10).max(2)).clamp(3, 16)
                };
                let mut sent_now = 0u32;
                while total_inflight < limit && sent_now < max_burst {
                    let Some(data) = ch.snd_queue.pop_front() else {
                        break;
                    };
                    ch.queued.fetch_sub(1, Ordering::Relaxed);
                    let sn = ch.snd_nxt;
                    ch.snd_nxt = ch.snd_nxt.wrapping_add(1);
                    let rto = cc.rto_ms;
                    send_udp(
                        Header {
                            cmd: CMD_PUSH,
                            chan: c_idx as u8,
                            conv,
                            sn,
                            una: ch.rcv_nxt,
                            sack_mask: ch.sack_mask(),
                            ts: cur,
                        },
                        &data,
                    );
                    ch.snd_buf.push_back(TxSeg {
                        sn,
                        data,
                        first_sent_ms: cur,
                        resend_at_ms: cur.wrapping_add(rto),
                        rto_ms: rto,
                        fastack: 0,
                        xmit: 1,
                        sacked: false,
                    });
                    total_inflight += 1;
                    sent_now += 1;
                }
            }
            if timeout_seen {
                cc.on_loss(cur, true);
            }
            // Suppress unused-field warning on `first_sent_ms` (retained for diagnostics).
            let _ = chans[0].snd_buf.front().map(|s| s.first_sent_ms);
        }
    });

    (
        KcpConn {
            peer,
            tx: app_tx,
            wake,
            rtt_ms,
            control,
            video,
            bulk,
            dgram_rx: Some(dgram_rx),
        },
        pkt_tx,
    )
}

/// Map of active KCP connections keyed by `(peer_addr, conv)`.
type ConnMap = HashMap<(SocketAddr, u32), mpsc::Sender<(Header, Bytes)>>;

/// Demultiplexing endpoint managing multiple KCP-Turbo connections over one
/// shared UDP transport.
pub struct KcpEndpoint {
    udp_tx: UdpTx,
    conns: Arc<std::sync::Mutex<ConnMap>>,
    accept_tx: mpsc::Sender<KcpConn>,
    accept_rx: tokio::sync::Mutex<mpsc::Receiver<KcpConn>>,
}

impl KcpEndpoint {
    /// Creates a KCP endpoint sending UDP packets through `udp_tx`.
    pub fn new(udp_tx: UdpTx) -> Self {
        let (accept_tx, accept_rx) = mpsc::channel(32);
        Self {
            udp_tx,
            conns: Arc::new(std::sync::Mutex::new(HashMap::new())),
            accept_tx,
            accept_rx: tokio::sync::Mutex::new(accept_rx),
        }
    }

    /// Feeds one raw UDP packet (starting with [`MAGIC`]) from `from` into this
    /// endpoint. Unknown `CMD_SYN` packets spawn a new inbound [`KcpConn`]
    /// surfaced via [`KcpEndpoint::accept`].
    pub fn on_udp_packet(&self, from: SocketAddr, pkt: &[u8]) {
        let Some((hdr, payload)) = Header::decode(pkt) else {
            return;
        };
        let payload = Bytes::copy_from_slice(payload);
        let key = (from, hdr.conv);

        let existing = {
            let mut map = self.conns.lock().unwrap_or_else(|e| e.into_inner());
            map.retain(|_, tx| !tx.is_closed());
            map.get(&key).cloned()
        };
        if let Some(tx) = existing {
            let _ = tx.try_send((hdr, payload));
            return;
        }
        if hdr.cmd != CMD_SYN {
            return;
        }
        let mut map = self.conns.lock().unwrap_or_else(|e| e.into_inner());
        if map.len() >= MAX_CONNS {
            return;
        }
        let (conn, pkt_tx) = spawn_conn(hdr.conv, from, self.udp_tx.clone(), false, None);
        let _ = pkt_tx.try_send((hdr, payload));
        map.insert(key, pkt_tx);
        drop(map);
        let _ = self.accept_tx.try_send(conn);
    }

    /// Accepts the next inbound KCP-Turbo connection.
    pub async fn accept(&self) -> Option<KcpConn> {
        self.accept_rx.lock().await.recv().await
    }

    /// Dials `peer` with a fresh random conversation ID, waiting up to `timeout`
    /// for `CMD_SYN_ACK`.
    pub async fn connect(&self, peer: SocketAddr, timeout: Duration) -> io::Result<KcpConn> {
        let mut id_bytes = [0u8; 4];
        getrandom::fill(&mut id_bytes).map_err(|e| io::Error::other(format!("kcp rng: {e}")))?;
        let conv = u32::from_be_bytes(id_bytes).max(1);
        let (ready_tx, ready_rx) = tokio::sync::oneshot::channel();
        let (conn, pkt_tx) = spawn_conn(conv, peer, self.udp_tx.clone(), true, Some(ready_tx));
        {
            let mut map = self.conns.lock().unwrap_or_else(|e| e.into_inner());
            map.retain(|_, tx| !tx.is_closed());
            map.insert((peer, conv), pkt_tx);
        }
        match tokio::time::timeout(timeout, ready_rx).await {
            Ok(Ok(())) => Ok(conn),
            _ => {
                conn.close();
                if let Ok(mut map) = self.conns.lock() {
                    map.remove(&(peer, conv));
                }
                Err(io::Error::new(
                    io::ErrorKind::TimedOut,
                    "kcp connect timeout",
                ))
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    /// Spawns two KCP endpoints wired through a simulated lossy/delayed UDP pair.
    fn pair(
        loss_every: usize,
        one_way_ms: u64,
    ) -> (Arc<KcpEndpoint>, Arc<KcpEndpoint>, SocketAddr) {
        let addr_a: SocketAddr = "127.0.0.1:47310".parse().unwrap();
        let addr_b: SocketAddr = "127.0.0.1:47311".parse().unwrap();
        let (tx_a, mut rx_a) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let (tx_b, mut rx_b) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let ep_a = Arc::new(KcpEndpoint::new(tx_a));
        let ep_b = Arc::new(KcpEndpoint::new(tx_b));

        let a_in = ep_a.clone();
        let b_in = ep_b.clone();
        tokio::spawn(async move {
            let mut n = 0usize;
            while let Some((_dst, pkt)) = rx_a.recv().await {
                n += 1;
                if loss_every > 0 && n.is_multiple_of(loss_every) {
                    continue;
                }
                let target = b_in.clone();
                tokio::spawn(async move {
                    if one_way_ms > 0 {
                        tokio::time::sleep(Duration::from_millis(one_way_ms)).await;
                    }
                    target.on_udp_packet(addr_a, &pkt);
                });
            }
        });
        tokio::spawn(async move {
            let mut n = 0usize;
            while let Some((_dst, pkt)) = rx_b.recv().await {
                n += 1;
                if loss_every > 0 && n.is_multiple_of(loss_every) {
                    continue;
                }
                let target = a_in.clone();
                tokio::spawn(async move {
                    if one_way_ms > 0 {
                        tokio::time::sleep(Duration::from_millis(one_way_ms)).await;
                    }
                    target.on_udp_packet(addr_b, &pkt);
                });
            }
        });
        (ep_a, ep_b, addr_b)
    }

    #[tokio::test]
    async fn kcp_turbo_delivers_multistream_and_datagrams_over_lossy_link() {
        // 5 % packet loss + 20 ms RTT.
        let (client_ep, server_ep, server_addr) = pair(20, 10);
        let accept_task = tokio::spawn(async move { server_ep.accept().await.unwrap() });
        let mut client = client_ep
            .connect(server_addr, Duration::from_secs(3))
            .await
            .unwrap();
        let mut server = accept_task.await.unwrap();

        // 1. Control & Video streams run independently without blocking each other.
        let mut c_ctrl = client.take_control().unwrap();
        let mut s_ctrl = server.take_control().unwrap();
        let mut c_vid = client.take_video().unwrap();
        let mut s_vid = server.take_video().unwrap();
        let mut s_dgram = server.take_datagram_rx().unwrap();

        let video_payload: Vec<u8> = (0..64_000usize).map(|i| (i % 251) as u8).collect();
        let vp_send = video_payload.clone();
        let vid_writer = tokio::spawn(async move {
            c_vid.write_all(&vp_send).await.unwrap();
        });
        let ctrl_writer = tokio::spawn(async move {
            c_ctrl.write_all(b"urgent-input-event").await.unwrap();
        });
        // Send several unreliable audio datagrams right beside the video burst.
        for i in 0..5u8 {
            assert!(client.send_datagram(Bytes::from(vec![0x04, i, 42])));
        }

        let mut got_ctrl = [0u8; 18];
        tokio::time::timeout(Duration::from_secs(3), s_ctrl.read_exact(&mut got_ctrl))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&got_ctrl, b"urgent-input-event");

        let dgram = tokio::time::timeout(Duration::from_secs(2), s_dgram.recv())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(dgram[0], 0x04);

        let mut got_vid = vec![0u8; video_payload.len()];
        tokio::time::timeout(Duration::from_secs(5), s_vid.read_exact(&mut got_vid))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(got_vid, video_payload);

        vid_writer.await.unwrap();
        ctrl_writer.await.unwrap();
        assert!(client.rtt_ms() > 0);
        client.close();
        server.close();
    }

    #[test]
    fn kcp_magic_is_disjoint_from_quic_fixed_bit() {
        assert_eq!(MAGIC[0] & 0x40, 0, "KCP magic must clear QUIC fixed bit 6");
        assert!(!is_kcp_packet(&[0xC0; 32]));
        assert!(!is_kcp_packet(&[0x40; 32]));
    }
}
