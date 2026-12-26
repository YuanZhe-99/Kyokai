//! Unified session transport layer: QUIC (BBR + multi-stream + RFC 9221
//! datagrams), pure-Rust KCP-Turbo ARQ, and TCP fallback.
//!
//! One [`UdpHub`] binds a single UDP socket (EasyTier's `DataPlaneUdpSocket`
//! on port 47310 or an OS `tokio::net::UdpSocket`) and demultiplexes incoming
//! packets cleanly by header byte 0:
//! - bit 6 set (`0x40`): RFC 9000 QUIC (`quinn` with BBR congestion control)
//! - prefix `[0x1B, 0x4B]`: Kyokai KCP-Turbo ARQ ([`crate::kcp`])
//!
//! Security note: QUIC uses an ephemeral in-memory self-signed Ed25519 TLS
//! certificate solely for transport framing/header authentication; peer
//! identity is never trusted from TLS and is strictly authenticated by
//! Kyokai's Noise XX + ML-KEM-1024 + Ed25519 + ML-DSA-65 + OPAQUE handshake on
//! the Control stream. Auxiliary Video, Bulk, and Datagram channels derive
//! independent end-to-end ChaCha20-Poly1305 keys via HKDF-SHA256 from the
//! authenticated session secret, handshake hash, and ML-KEM-1024 shared secret.

use std::fmt;
use std::future::Future;
use std::io::{self, IoSliceMut};
use std::net::SocketAddr;
use std::pin::Pin;
use std::sync::{Arc, Mutex};
use std::task::{Context, Poll};
use std::time::Duration;

use bytes::Bytes;
use chacha20poly1305::aead::{Aead, AeadInOut, KeyInit};
use chacha20poly1305::{ChaCha20Poly1305, Key, Nonce};
use easytier_core::gateway::DataPlaneUdpSocket;
use hkdf::Hkdf;
use quinn::udp::{RecvMeta, Transmit};
use quinn::{AsyncUdpSocket, UdpPoller};
use rustls::client::danger::{HandshakeSignatureValid, ServerCertVerified, ServerCertVerifier};
use rustls::pki_types::{CertificateDer, PrivateKeyDer, ServerName, UnixTime};
use rustls::{DigitallySignedStruct, SignatureScheme};
use serde::{Deserialize, Serialize};
use sha2::Sha256;
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::sync::{Notify, mpsc};
use zeroize::Zeroizing;

use crate::kcp::{self, KcpConn, KcpDatagramSender, KcpEndpoint, KcpStream};

/// ALPN protocol token negotiated by Kyokai's native QUIC transport.
const QUIC_ALPN: &[u8] = b"kyokai/10";
/// 1-byte role header written on auxiliary QUIC bidirectional streams.
const STREAM_ROLE_VIDEO: u8 = 1;
const STREAM_ROLE_BULK: u8 = 2;
/// Maximum UDP payload processed by [`UdpHub`].
const MAX_UDP_PKT: usize = 2048;
/// AEAD authentication tag size (ChaCha20-Poly1305).
pub const AEAD_TAG_LEN: usize = 16;
/// Prefix length on encrypted unreliable datagrams (`seq: u64 BE`).
pub const DGRAM_SEQ_LEN: usize = 8;

/// Trait alias for any boxed async byte stream carried as a session channel.
pub trait Io: AsyncRead + AsyncWrite + Unpin + Send {}
impl<T: AsyncRead + AsyncWrite + Unpin + Send> Io for T {}

/// Active session transport kind reported in diagnostics, stats, and UI.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum TransportKind {
    Quic,
    Kcp,
    #[default]
    Tcp,
}

impl TransportKind {
    /// Stable wire and local-API name (`"quic"`, `"kcp"`, `"tcp"`).
    pub fn as_str(self) -> &'static str {
        match self {
            TransportKind::Quic => "quic",
            TransportKind::Kcp => "kcp",
            TransportKind::Tcp => "tcp",
        }
    }
}

/// User-configured session transport preference.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum TransportMode {
    /// Prefer QUIC (BBR + multi-stream + datagrams) with fast TCP fallback.
    #[default]
    Auto,
    /// Prefer QUIC, falling back to TCP only if the peer does not speak QUIC.
    Quic,
    /// Prefer pure-Rust KCP-Turbo ARQ over UDP, falling back to TCP if needed.
    Kcp,
    /// Use TCP only (enhanced vendored smoltcp on EasyTier, OS TCP by address).
    Tcp,
}

impl TransportMode {
    /// Parses a local-API / CLI mode string.
    pub fn parse(s: &str) -> Result<Self, String> {
        match s {
            "auto" => Ok(Self::Auto),
            "quic" => Ok(Self::Quic),
            "kcp" => Ok(Self::Kcp),
            "tcp" => Ok(Self::Tcp),
            _ => Err(format!(
                "unknown transport {s:?}: expected auto, quic, kcp or tcp"
            )),
        }
    }

    /// Stable wire / settings name.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Auto => "auto",
            Self::Quic => "quic",
            Self::Kcp => "kcp",
            Self::Tcp => "tcp",
        }
    }
}

/// User-configured EasyTier UDP forward error correction preference.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum UdpFecMode {
    /// Enable EasyTier UDP FEC when running TCP sessions over UDP, and disable
    /// redundant 20 % link FEC when QUIC/KCP manages fast loss recovery itself
    /// (unless explicitly turned on).
    #[default]
    Auto,
    /// Always request EasyTier UDP FEC (`enable_udp_fec = true`).
    On,
    /// Never request EasyTier UDP FEC (`enable_udp_fec = false`).
    Off,
}

impl UdpFecMode {
    /// Parses a local-API / CLI mode string.
    pub fn parse(s: &str) -> Result<Self, String> {
        match s {
            "auto" => Ok(Self::Auto),
            "on" => Ok(Self::On),
            "off" => Ok(Self::Off),
            _ => Err(format!("unknown udp_fec {s:?}: expected auto, on or off")),
        }
    }

    /// Stable wire / settings name.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Auto => "auto",
            Self::On => "on",
            Self::Off => "off",
        }
    }

    /// Resolves whether EasyTier's `enable_udp_fec` flag should be requested
    /// given the active session transport mode.
    pub fn enable_easytier_fec(self, transport: TransportMode) -> bool {
        match self {
            Self::On => true,
            Self::Off => false,
            // Under TCP-only sessions, EasyTier UDP FEC repairs lone losses
            // before TCP stalls. Under QUIC/KCP (which recover losses in ~1 RTT
            // via PTO/fast-resend without HOL blocking), skipping fixed 20 %
            // FEC avoids saturating narrow 5 Mbps links while users can still
            // force FEC On for high-loss links.
            Self::Auto => matches!(transport, TransportMode::Tcp),
        }
    }
}

/// Independent directional ChaCha20-Poly1305 stream cipher for ordered auxiliary
/// channels (Video and Bulk streams), using a strict 64-bit monotonic counter.
pub struct StreamCipher {
    send: ChaCha20Poly1305,
    recv: ChaCha20Poly1305,
    send_nonce: u64,
    recv_nonce: u64,
}

impl StreamCipher {
    fn new(send_key: &[u8; 32], recv_key: &[u8; 32]) -> Self {
        Self {
            send: ChaCha20Poly1305::new(&Key::from(*send_key)),
            recv: ChaCha20Poly1305::new(&Key::from(*recv_key)),
            send_nonce: 0,
            recv_nonce: 0,
        }
    }

    /// Encrypts `plain` with the next monotonic counter nonce into `out`.
    pub fn seal(&mut self, plain: &[u8], out: &mut Vec<u8>) -> Result<(), ()> {
        if self.send_nonce == u64::MAX {
            return Err(());
        }
        let mut n = [0u8; 12];
        n[4..].copy_from_slice(&self.send_nonce.to_le_bytes());
        self.send_nonce += 1;
        out.clear();
        out.extend_from_slice(plain);
        self.send
            .encrypt_in_place(&Nonce::from(n), b"", out)
            .map_err(|_| ())
    }

    /// Decrypts `ciphertext` in place with the next expected counter nonce.
    pub fn open_in_place(&mut self, buf: &mut Vec<u8>) -> Result<(), ()> {
        if self.recv_nonce == u64::MAX || buf.len() < AEAD_TAG_LEN {
            return Err(());
        }
        let mut n = [0u8; 12];
        n[4..].copy_from_slice(&self.recv_nonce.to_le_bytes());
        self.recv_nonce += 1;
        self.recv
            .decrypt_in_place(&Nonce::from(n), b"", buf)
            .map_err(|_| ())
    }
}

/// 64-packet sliding anti-replay window for unordered unreliable datagrams.
#[derive(Default)]
struct ReplayWindow {
    highest: u64,
    bitmap: u64,
    initialized: bool,
}

impl ReplayWindow {
    /// Returns `true` if `seq` has not been seen before and is within the window.
    fn accept(&mut self, seq: u64) -> bool {
        if !self.initialized {
            self.initialized = true;
            self.highest = seq;
            self.bitmap = 1;
            return true;
        }
        if seq > self.highest {
            let shift = seq - self.highest;
            if shift >= 64 {
                self.bitmap = 1;
            } else {
                self.bitmap = (self.bitmap << shift) | 1;
            }
            self.highest = seq;
            true
        } else {
            let diff = self.highest - seq;
            if diff >= 64 {
                return false;
            }
            let bit = 1u64 << diff;
            if self.bitmap & bit != 0 {
                return false;
            }
            self.bitmap |= bit;
            true
        }
    }
}

/// End-to-end AEAD cipher for unreliable datagrams (`[seq: u64 BE][ct + tag]`)
/// with replay protection and tolerance for out-of-order arrival.
pub struct DatagramCipher {
    send: ChaCha20Poly1305,
    recv: ChaCha20Poly1305,
    send_seq: u64,
    replay: ReplayWindow,
}

impl DatagramCipher {
    fn new(send_key: &[u8; 32], recv_key: &[u8; 32]) -> Self {
        Self {
            send: ChaCha20Poly1305::new(&Key::from(*send_key)),
            recv: ChaCha20Poly1305::new(&Key::from(*recv_key)),
            send_seq: 0,
            replay: ReplayWindow::default(),
        }
    }

    /// Encrypts one datagram plaintext into `[seq: u64 BE][ciphertext + 16 B tag]`.
    pub fn seal(&mut self, plain: &[u8]) -> Result<Bytes, ()> {
        if self.send_seq == u64::MAX {
            return Err(());
        }
        let seq = self.send_seq;
        self.send_seq += 1;
        let mut nonce_bytes = [0u8; 12];
        nonce_bytes[4..].copy_from_slice(&seq.to_le_bytes());
        let seq_be = seq.to_be_bytes();
        let ct = self
            .send
            .encrypt(
                &Nonce::from(nonce_bytes),
                chacha20poly1305::aead::Payload {
                    msg: plain,
                    aad: &seq_be,
                },
            )
            .map_err(|_| ())?;
        let mut out = Vec::with_capacity(DGRAM_SEQ_LEN + ct.len());
        out.extend_from_slice(&seq_be);
        out.extend_from_slice(&ct);
        Ok(Bytes::from(out))
    }

    /// Authenticates, anti-replay checks, and decrypts one received datagram.
    pub fn open(&mut self, packet: &[u8]) -> Result<Vec<u8>, ()> {
        if packet.len() < DGRAM_SEQ_LEN + AEAD_TAG_LEN {
            return Err(());
        }
        let seq_be: [u8; 8] = packet[..8].try_into().map_err(|_| ())?;
        let seq = u64::from_be_bytes(seq_be);
        let mut nonce_bytes = [0u8; 12];
        nonce_bytes[4..].copy_from_slice(&seq.to_le_bytes());
        let plain = self
            .recv
            .decrypt(
                &Nonce::from(nonce_bytes),
                chacha20poly1305::aead::Payload {
                    msg: &packet[8..],
                    aad: &seq_be,
                },
            )
            .map_err(|_| ())?;
        // Update replay window only AFTER AEAD verification succeeds so forged
        // packets can never advance `highest` and DoS legitimate traffic.
        if !self.replay.accept(seq) {
            return Err(());
        }
        Ok(plain)
    }
}

/// Derives independent end-to-end keys for Video, Bulk, and Datagram channels
/// from the session's authenticated `media_key` (sent inside the encrypted
/// verdict), optional ML-KEM-1024 shared secret, and Noise handshake hash `h3`.
pub struct ChannelKeys {
    pub video: StreamCipher,
    pub bulk: StreamCipher,
    pub dgram: DatagramCipher,
}

impl ChannelKeys {
    /// Derives independent directional AEAD ciphers for `is_host` (`true` on
    /// host, `false` on controller).
    pub fn derive(
        is_host: bool,
        media_key: &[u8; 32],
        h3: &[u8],
        kem_ss: Option<&[u8; 32]>,
    ) -> Self {
        let mut ikm = Zeroizing::new(Vec::with_capacity(64));
        ikm.extend_from_slice(media_key);
        if let Some(ss) = kem_ss {
            ikm.extend_from_slice(ss);
        }
        let hk = Hkdf::<Sha256>::new(Some(h3), &ikm);
        let expand = |info: &[u8]| -> Zeroizing<[u8; 32]> {
            let mut k = Zeroizing::new([0u8; 32]);
            hk.expand(info, k.as_mut()).expect("32-byte HKDF expansion");
            k
        };
        let v_h2c = expand(b"kyokai/chan/video/h2c/v1");
        let v_c2h = expand(b"kyokai/chan/video/c2h/v1");
        let b_h2c = expand(b"kyokai/chan/bulk/h2c/v1");
        let b_c2h = expand(b"kyokai/chan/bulk/c2h/v1");
        let d_h2c = expand(b"kyokai/chan/dgram/h2c/v1");
        let d_c2h = expand(b"kyokai/chan/dgram/c2h/v1");
        let (video, bulk, dgram) = if is_host {
            (
                StreamCipher::new(&v_h2c, &v_c2h),
                StreamCipher::new(&b_h2c, &b_c2h),
                DatagramCipher::new(&d_h2c, &d_c2h),
            )
        } else {
            (
                StreamCipher::new(&v_c2h, &v_h2c),
                StreamCipher::new(&b_c2h, &b_h2c),
                DatagramCipher::new(&d_c2h, &d_h2c),
            )
        };
        Self { video, bulk, dgram }
    }
}

/// Auxiliary channel handle carried beside a session's primary Control stream
/// until the authenticated verdict admits the session.
pub enum MediaHandle {
    Quic {
        conn: quinn::Connection,
        _hub: Option<Arc<UdpHub>>,
    },
    Kcp {
        video: KcpStream,
        bulk: KcpStream,
        dgram_tx: KcpDatagramSender,
        dgram_rx: mpsc::Receiver<Bytes>,
        _hub: Option<Arc<UdpHub>>,
    },
}

/// Active auxiliary media channels opened once a QUIC or KCP desktop session is
/// accepted: independent Video stream, independent Bulk stream, and unreliable
/// zero-HOL Datagrams (audio, cursor, unbiased RTT probes).
pub struct OpenedMedia {
    pub video_rx: Box<dyn AsyncRead + Unpin + Send>,
    pub video_tx: Box<dyn AsyncWrite + Unpin + Send>,
    pub bulk_rx: Box<dyn AsyncRead + Unpin + Send>,
    pub bulk_tx: Box<dyn AsyncWrite + Unpin + Send>,
    pub dgram_tx: DatagramSender,
    pub dgram_rx: mpsc::Receiver<Bytes>,
    pub _hub: Option<Arc<UdpHub>>,
}

/// Cloneable handle to send unreliable zero-HOL datagrams on QUIC or KCP.
#[derive(Clone)]
pub enum DatagramSender {
    Quic(quinn::Connection),
    Kcp(KcpDatagramSender),
}

impl DatagramSender {
    /// Sends one encrypted unreliable datagram immediately without waiting on
    /// any stream queue. Returns `true` if queued.
    pub fn send(&self, data: Bytes) -> bool {
        match self {
            DatagramSender::Quic(conn) => conn.send_datagram(data).is_ok(),
            DatagramSender::Kcp(tx) => tx.send(data),
        }
    }

    /// Current transport-level smoothed RTT estimate in milliseconds.
    pub fn rtt_ms(&self) -> u32 {
        match self {
            DatagramSender::Quic(conn) => conn.rtt().as_millis() as u32,
            DatagramSender::Kcp(tx) => tx.rtt_ms(),
        }
    }
}

impl MediaHandle {
    /// Opens (controller) or accepts (host) the auxiliary Video stream, Bulk
    /// stream, and unreliable Datagram channel after the session verdict.
    pub async fn activate(self, is_host: bool) -> io::Result<OpenedMedia> {
        match self {
            MediaHandle::Quic { conn, _hub } => {
                let (video_tx, video_rx, bulk_tx, bulk_rx) = if is_host {
                    let mut video = None;
                    let mut bulk = None;
                    for _ in 0..2 {
                        let (send, mut recv) =
                            tokio::time::timeout(Duration::from_secs(5), conn.accept_bi())
                                .await
                                .map_err(|_| {
                                    io::Error::new(io::ErrorKind::TimedOut, "quic media accept")
                                })?
                                .map_err(io::Error::other)?;
                        let mut role = [0u8; 1];
                        tokio::time::timeout(Duration::from_secs(3), recv.read_exact(&mut role))
                            .await
                            .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "quic role"))?
                            .map_err(io::Error::other)?;
                        match role[0] {
                            STREAM_ROLE_VIDEO => {
                                let _ = send.set_priority(0);
                                video = Some((send, recv));
                            }
                            STREAM_ROLE_BULK => {
                                let _ = send.set_priority(-1);
                                bulk = Some((send, recv));
                            }
                            _ => {
                                return Err(io::Error::new(
                                    io::ErrorKind::InvalidData,
                                    "unknown quic stream role",
                                ));
                            }
                        }
                    }
                    let (vtx, vrx) = video
                        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "no video"))?;
                    let (btx, brx) =
                        bulk.ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "no bulk"))?;
                    (vtx, vrx, btx, brx)
                } else {
                    let (mut vtx, vrx) = conn.open_bi().await.map_err(io::Error::other)?;
                    let _ = vtx.set_priority(0);
                    vtx.write_all(&[STREAM_ROLE_VIDEO])
                        .await
                        .map_err(io::Error::other)?;
                    let (mut btx, brx) = conn.open_bi().await.map_err(io::Error::other)?;
                    let _ = btx.set_priority(-1);
                    btx.write_all(&[STREAM_ROLE_BULK])
                        .await
                        .map_err(io::Error::other)?;
                    (vtx, vrx, btx, brx)
                };

                // Pump incoming QUIC RFC 9221 datagrams into a bounded channel.
                let (dgram_out, dgram_rx) = mpsc::channel::<Bytes>(128);
                let conn_rx = conn.clone();
                tokio::spawn(async move {
                    while let Ok(pkt) = conn_rx.read_datagram().await {
                        if dgram_out.try_send(pkt).is_err() && dgram_out.is_closed() {
                            break;
                        }
                    }
                });

                Ok(OpenedMedia {
                    video_rx: Box::new(video_rx),
                    video_tx: Box::new(video_tx),
                    bulk_rx: Box::new(bulk_rx),
                    bulk_tx: Box::new(bulk_tx),
                    dgram_tx: DatagramSender::Quic(conn),
                    dgram_rx,
                    _hub,
                })
            }
            MediaHandle::Kcp {
                video,
                bulk,
                dgram_tx,
                dgram_rx,
                _hub,
            } => {
                let (vrx, vtx) = video.split();
                let (brx, btx) = bulk.split();
                Ok(OpenedMedia {
                    video_rx: Box::new(vrx),
                    video_tx: Box::new(vtx),
                    bulk_rx: Box::new(brx),
                    bulk_tx: Box::new(btx),
                    dgram_tx: DatagramSender::Kcp(dgram_tx),
                    dgram_rx,
                    _hub,
                })
            }
        }
    }
}

/// One established session link (QUIC, KCP, or TCP) handed to `session::serve`
/// or `session::connect`.
pub struct SessionLink {
    pub kind: TransportKind,
    pub control: Box<dyn Io>,
    pub media: Option<MediaHandle>,
}

impl SessionLink {
    /// Wraps a classic TCP (or duplex test) stream as a `SessionLink`.
    pub fn tcp<S: Io + 'static>(stream: S) -> Self {
        Self {
            kind: TransportKind::Tcp,
            control: Box::new(stream),
            media: None,
        }
    }
}

/// AsyncRead + AsyncWrite wrapper over one QUIC bidirectional stream that keeps
/// the owning [`quinn::Connection`] (and optional ephemeral client [`UdpHub`])
/// alive for its lifetime.
pub struct QuicBiStream {
    recv: quinn::RecvStream,
    send: quinn::SendStream,
    _conn: quinn::Connection,
    _hub: Option<Arc<UdpHub>>,
}

/// Wrapper keeping an ephemeral client [`UdpHub`] alive for a KCP Control stream.
struct KeptIo<S> {
    inner: S,
    _hub: Option<Arc<UdpHub>>,
}

impl<S: AsyncRead + Unpin> AsyncRead for KeptIo<S> {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_read(cx, buf)
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for KeptIo<S> {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write(cx, buf)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_shutdown(cx)
    }
}

impl AsyncRead for QuicBiStream {
    fn poll_read(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &mut ReadBuf<'_>,
    ) -> Poll<io::Result<()>> {
        Pin::new(&mut self.recv).poll_read(cx, buf)
    }
}

impl AsyncWrite for QuicBiStream {
    fn poll_write(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        buf: &[u8],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.send)
            .poll_write(cx, buf)
            .map_err(io::Error::from)
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.send)
            .poll_flush(cx)
            .map_err(io::Error::from)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.send)
            .poll_shutdown(cx)
            .map_err(io::Error::from)
    }
}

/// TLS server-certificate verifier that validates TLS 1.3 handshake signatures
/// while accepting ephemeral self-signed peer certificates, because Kyokai
/// authenticates peer identity exclusively via Noise XX + Ed25519 + ML-DSA-65
/// inside the Control stream.
#[derive(Debug)]
struct KyokaiEphemeralVerifier(Arc<rustls::crypto::CryptoProvider>);

impl ServerCertVerifier for KyokaiEphemeralVerifier {
    fn verify_server_cert(
        &self,
        _end_entity: &CertificateDer<'_>,
        _intermediates: &[CertificateDer<'_>],
        _server_name: &ServerName<'_>,
        _ocsp_response: &[u8],
        _now: UnixTime,
    ) -> Result<ServerCertVerified, rustls::Error> {
        Ok(ServerCertVerified::assertion())
    }

    fn verify_tls12_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls12_signature(
            message,
            cert,
            dss,
            &self.0.signature_verification_algorithms,
        )
    }

    fn verify_tls13_signature(
        &self,
        message: &[u8],
        cert: &CertificateDer<'_>,
        dss: &DigitallySignedStruct,
    ) -> Result<HandshakeSignatureValid, rustls::Error> {
        rustls::crypto::verify_tls13_signature(
            message,
            cert,
            dss,
            &self.0.signature_verification_algorithms,
        )
    }

    fn supported_verify_schemes(&self) -> Vec<SignatureScheme> {
        self.0.signature_verification_algorithms.supported_schemes()
    }
}

/// Shared QUIC transport configuration tuned for low-latency interactive
/// remote desktop streaming over EasyTier (1284-byte IPv4 MTU) and WAN paths:
/// BBR congestion control, 1200-byte fixed MTU (zero IP fragmentation),
/// RFC 9221 datagrams enabled, 40 ms initial RTT, bounded windows.
fn quic_transport_config() -> Arc<quinn::TransportConfig> {
    let mut cfg = quinn::TransportConfig::default();
    cfg.congestion_controller_factory(Arc::new(quinn::congestion::BbrConfig::default()))
        .initial_mtu(1200)
        .min_mtu(1200)
        .mtu_discovery_config(None)
        .initial_rtt(Duration::from_millis(40))
        .keep_alive_interval(Some(Duration::from_secs(4)))
        .max_idle_timeout(Some(
            Duration::from_secs(15)
                .try_into()
                .expect("valid idle timeout"),
        ))
        .max_concurrent_bidi_streams(16u32.into())
        .max_concurrent_uni_streams(0u32.into())
        .datagram_receive_buffer_size(Some(256 * 1024))
        .datagram_send_buffer_size(256 * 1024)
        .stream_receive_window((2u32 << 20).into())
        .receive_window((4u32 << 20).into())
        .send_window(4 << 20);
    Arc::new(cfg)
}

/// Returns `ring`'s rustls crypto provider (post-quantum confidentiality is
/// provided end-to-end by Kyokai's ML-KEM-1024 + Noise XX layer above QUIC).
#[allow(deprecated)]
fn quic_crypto_provider() -> Arc<rustls::crypto::CryptoProvider> {
    Arc::new(rustls::crypto::ring::default_provider())
}

/// Builds a `quinn::ServerConfig` backed by a fresh ephemeral self-signed cert.
fn quic_server_config() -> io::Result<quinn::ServerConfig> {
    let cert = rcgen::generate_simple_self_signed(vec!["kyokai.local".to_string()])
        .map_err(|e| io::Error::other(format!("rcgen: {e}")))?;
    let cert_der = cert.cert.der().clone();
    let key_der = PrivateKeyDer::try_from(cert.signing_key.serialize_der())
        .map_err(|e| io::Error::other(format!("private key: {e}")))?;

    let provider = quic_crypto_provider();
    let mut tls = rustls::ServerConfig::builder_with_provider(provider)
        .with_protocol_versions(&[&rustls::version::TLS13])
        .map_err(|e| io::Error::other(format!("rustls server: {e}")))?
        .with_no_client_auth()
        .with_single_cert(vec![cert_der], key_der)
        .map_err(|e| io::Error::other(format!("rustls cert: {e}")))?;
    tls.alpn_protocols = vec![QUIC_ALPN.to_vec()];

    let quic_crypto = quinn::crypto::rustls::QuicServerConfig::try_from(tls)
        .map_err(|e| io::Error::other(format!("quinn server crypto: {e}")))?;
    let mut cfg = quinn::ServerConfig::with_crypto(Arc::new(quic_crypto));
    cfg.transport_config(quic_transport_config());
    Ok(cfg)
}

/// Builds a `quinn::ClientConfig` using the `ring` crypto provider and
/// [`KyokaiEphemeralVerifier`].
fn quic_client_config() -> io::Result<quinn::ClientConfig> {
    let provider = quic_crypto_provider();
    let mut tls = rustls::ClientConfig::builder_with_provider(provider.clone())
        .with_protocol_versions(&[&rustls::version::TLS13])
        .map_err(|e| io::Error::other(format!("rustls client: {e}")))?
        .dangerous()
        .with_custom_certificate_verifier(Arc::new(KyokaiEphemeralVerifier(provider)))
        .with_no_client_auth();
    tls.alpn_protocols = vec![QUIC_ALPN.to_vec()];

    let quic_crypto = quinn::crypto::rustls::QuicClientConfig::try_from(tls)
        .map_err(|e| io::Error::other(format!("quinn client crypto: {e}")))?;
    let mut cfg = quinn::ClientConfig::new(Arc::new(quic_crypto));
    cfg.transport_config(quic_transport_config());
    Ok(cfg)
}

/// `quinn::UdpPoller` implementation waking when the shared UDP TX channel has space.
struct HubUdpPoller {
    tx: mpsc::Sender<(SocketAddr, Bytes)>,
    space: Arc<Notify>,
    wait: Option<Pin<Box<dyn Future<Output = ()> + Send + Sync>>>,
}

impl fmt::Debug for HubUdpPoller {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HubUdpPoller").finish()
    }
}

impl UdpPoller for HubUdpPoller {
    fn poll_writable(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        if self.tx.is_closed() {
            return Poll::Ready(Err(io::Error::new(
                io::ErrorKind::BrokenPipe,
                "udp hub closed",
            )));
        }
        if self.tx.capacity() > 0 {
            self.wait = None;
            return Poll::Ready(Ok(()));
        }
        if self.wait.is_none() {
            let notify = self.space.clone();
            self.wait = Some(Box::pin(async move {
                notify.notified().await;
            }));
        }
        if let Some(fut) = self.wait.as_mut()
            && fut.as_mut().poll(cx).is_ready()
        {
            self.wait = None;
            if self.tx.capacity() > 0 {
                return Poll::Ready(Ok(()));
            }
            cx.waker().wake_by_ref();
        }
        Poll::Pending
    }
}

/// `quinn::AsyncUdpSocket` adapter backed by [`UdpHub`]'s demultiplexed UDP channels.
struct HubQuicSocket {
    local: SocketAddr,
    tx: mpsc::Sender<(SocketAddr, Bytes)>,
    tx_space: Arc<Notify>,
    rx: Mutex<mpsc::Receiver<(SocketAddr, Bytes)>>,
}

impl fmt::Debug for HubQuicSocket {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("HubQuicSocket")
            .field("local", &self.local)
            .finish()
    }
}

impl AsyncUdpSocket for HubQuicSocket {
    fn create_io_poller(self: Arc<Self>) -> Pin<Box<dyn UdpPoller>> {
        Box::pin(HubUdpPoller {
            tx: self.tx.clone(),
            space: self.tx_space.clone(),
            wait: None,
        })
    }

    fn try_send(&self, transmit: &Transmit) -> io::Result<()> {
        let len = transmit.contents.len();
        let seg = transmit.segment_size.unwrap_or(len).max(1);
        for chunk in transmit.contents.chunks(seg) {
            self.tx
                .try_send((transmit.destination, Bytes::copy_from_slice(chunk)))
                .map_err(|e| match e {
                    mpsc::error::TrySendError::Full(_) => {
                        io::Error::from(io::ErrorKind::WouldBlock)
                    }
                    mpsc::error::TrySendError::Closed(_) => {
                        io::Error::new(io::ErrorKind::BrokenPipe, "udp hub closed")
                    }
                })?;
        }
        Ok(())
    }

    fn poll_recv(
        &self,
        cx: &mut Context<'_>,
        bufs: &mut [IoSliceMut<'_>],
        meta: &mut [RecvMeta],
    ) -> Poll<io::Result<usize>> {
        if bufs.is_empty() || meta.is_empty() {
            return Poll::Ready(Ok(0));
        }
        let mut rx = self.rx.lock().unwrap_or_else(|e| e.into_inner());
        let mut count = 0usize;
        for (buf, m) in bufs.iter_mut().zip(meta.iter_mut()) {
            match rx.poll_recv(cx) {
                Poll::Ready(Some((addr, pkt))) => {
                    let len = pkt.len();
                    if len > buf.len() {
                        continue;
                    }
                    buf[..len].copy_from_slice(&pkt);
                    *m = RecvMeta {
                        addr,
                        len,
                        stride: len,
                        ecn: None,
                        dst_ip: None,
                    };
                    count += 1;
                }
                Poll::Ready(None) if count > 0 => break,
                Poll::Ready(None) => {
                    return Poll::Ready(Err(io::Error::new(
                        io::ErrorKind::ConnectionAborted,
                        "udp hub closed",
                    )));
                }
                Poll::Pending => break,
            }
        }
        if count > 0 {
            Poll::Ready(Ok(count))
        } else {
            Poll::Pending
        }
    }

    fn local_addr(&self) -> io::Result<SocketAddr> {
        Ok(self.local)
    }

    fn max_transmit_segments(&self) -> usize {
        1
    }

    fn max_receive_segments(&self) -> usize {
        1
    }

    fn may_fragment(&self) -> bool {
        false
    }
}

/// An accepted link and its peer address on the underlying socket.
type IncomingLink = (SessionLink, SocketAddr);

/// Shared UDP multiplexer running both QUIC (BBR) and KCP-Turbo over one UDP
/// socket (EasyTier `DataPlaneUdpSocket` or OS `tokio::net::UdpSocket`).
pub struct UdpHub {
    quic: quinn::Endpoint,
    kcp: Arc<KcpEndpoint>,
    /// A transport race can leave a QUIC handshake without a control stream.
    /// Keep bounded pending attempts across cancellation of `accept` by TCP
    /// accepts and address checks. Dropping the hub aborts all of them.
    pending: tokio::sync::Mutex<tokio::task::JoinSet<Option<IncomingLink>>>,
    tasks: Mutex<Vec<tokio::task::JoinHandle<()>>>,
}

impl UdpHub {
    /// Starts a [`UdpHub`] over an EasyTier overlay [`DataPlaneUdpSocket`].
    /// `server` enables inbound QUIC + KCP listeners; client-only hubs pass `false`.
    pub fn from_dataplane(sock: DataPlaneUdpSocket, server: bool) -> io::Result<Arc<Self>> {
        let local = sock.local_addr();
        let sock = Arc::new(sock);
        let (udp_tx, mut udp_tx_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let tx_space = Arc::new(Notify::new());
        let (quic_rx_tx, quic_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let kcp = Arc::new(KcpEndpoint::new(udp_tx.clone()));

        let s_tx = sock.clone();
        let space = tx_space.clone();
        let tx_task = tokio::spawn(async move {
            while let Some((dst, pkt)) = udp_tx_rx.recv().await {
                space.notify_waiters();
                if let Err(e) = s_tx.send_to(&pkt, dst).await
                    && e.kind() == io::ErrorKind::BrokenPipe
                {
                    break;
                }
            }
        });

        let kcp_rx = kcp.clone();
        let rx_task = tokio::spawn(async move {
            let mut buf = vec![0u8; MAX_UDP_PKT];
            loop {
                let (n, from) = match sock.recv_from(&mut buf).await {
                    Ok(v) => v,
                    // On Windows, an ICMP Port Unreachable from one closed peer
                    // returns WSAECONNRESET (ConnectionReset) on the shared UDP
                    // socket; ignore transient per-peer errors and keep serving.
                    Err(e)
                        if matches!(
                            e.kind(),
                            io::ErrorKind::ConnectionReset
                                | io::ErrorKind::WouldBlock
                                | io::ErrorKind::Interrupted
                                | io::ErrorKind::ConnectionRefused
                        ) =>
                    {
                        continue;
                    }
                    Err(_) => break,
                };
                if n == 0 {
                    continue;
                }
                let pkt = &buf[..n];
                if kcp::is_kcp_packet(pkt) {
                    kcp_rx.on_udp_packet(from, pkt);
                } else {
                    let _ = quic_rx_tx.try_send((from, Bytes::copy_from_slice(pkt)));
                }
            }
        });

        Self::finish(
            local,
            server,
            udp_tx,
            tx_space,
            quic_rx,
            kcp,
            vec![tx_task, rx_task],
        )
    }

    /// Starts a [`UdpHub`] over a standard OS [`tokio::net::UdpSocket`].
    pub fn from_os(sock: tokio::net::UdpSocket, server: bool) -> io::Result<Arc<Self>> {
        let local = sock.local_addr()?;
        let sock = Arc::new(sock);
        let (udp_tx, mut udp_tx_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let tx_space = Arc::new(Notify::new());
        let (quic_rx_tx, quic_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let kcp = Arc::new(KcpEndpoint::new(udp_tx.clone()));

        let s_tx = sock.clone();
        let space = tx_space.clone();
        let tx_task = tokio::spawn(async move {
            while let Some((dst, pkt)) = udp_tx_rx.recv().await {
                space.notify_waiters();
                if let Err(e) = s_tx.send_to(&pkt, dst).await
                    && e.kind() == io::ErrorKind::BrokenPipe
                {
                    break;
                }
            }
        });

        let kcp_rx = kcp.clone();
        let rx_task = tokio::spawn(async move {
            let mut buf = vec![0u8; MAX_UDP_PKT];
            loop {
                let (n, from) = match sock.recv_from(&mut buf).await {
                    Ok(v) => v,
                    // On Windows, an ICMP Port Unreachable from one closed peer
                    // returns WSAECONNRESET (ConnectionReset) on the shared UDP
                    // socket; ignore transient per-peer errors and keep serving.
                    Err(e)
                        if matches!(
                            e.kind(),
                            io::ErrorKind::ConnectionReset
                                | io::ErrorKind::WouldBlock
                                | io::ErrorKind::Interrupted
                                | io::ErrorKind::ConnectionRefused
                        ) =>
                    {
                        continue;
                    }
                    Err(_) => break,
                };
                if n == 0 {
                    continue;
                }
                let pkt = &buf[..n];
                if kcp::is_kcp_packet(pkt) {
                    kcp_rx.on_udp_packet(from, pkt);
                } else {
                    let _ = quic_rx_tx.try_send((from, Bytes::copy_from_slice(pkt)));
                }
            }
        });

        Self::finish(
            local,
            server,
            udp_tx,
            tx_space,
            quic_rx,
            kcp,
            vec![tx_task, rx_task],
        )
    }

    /// Starts a client [`UdpHub`] over a [`crate::socks5::Socks5UdpSocket`],
    /// enabling native QUIC-BBR and KCP-Turbo sessions across EasyTier MyGo's
    /// userspace SOCKS5 proxy (supporting both standard RFC 1928 UDP relays and
    /// portless stream-framed UDP).
    /// Inputs: `sock` is an active SOCKS5 UDP association; `target` is the
    /// remote IP or domain peer to dial.
    /// Returns: `(hub, dial_addr)` where `dial_addr` is passed to
    /// [`UdpHub::connect_quic`] or [`UdpHub::connect_kcp`].
    pub fn from_socks5(
        sock: crate::socks5::Socks5UdpSocket,
        target: crate::socks5::Socks5Peer,
    ) -> io::Result<(Arc<Self>, SocketAddr)> {
        use crate::socks5::Socks5Peer;
        use std::net::{IpAddr, Ipv4Addr};

        let local = sock.local_addr();
        let (dial_addr, domain_target) = match target {
            Socks5Peer::Addr(sa) => (sa, None),
            Socks5Peer::Domain(host, port) => {
                // Synthetic peer address for quinn/kcp when dialing a domain
                // without local DNS resolution; mapped to/from ATYP=0x03 below.
                let synthetic = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(127, 0, 0, 2)), port);
                (synthetic, Some((host, port)))
            }
        };
        let sock = Arc::new(sock);
        let (udp_tx, mut udp_tx_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let tx_space = Arc::new(Notify::new());
        let (quic_rx_tx, quic_rx) = mpsc::channel::<(SocketAddr, Bytes)>(1024);
        let kcp = Arc::new(KcpEndpoint::new(udp_tx.clone()));

        let s_tx = sock.clone();
        let space = tx_space.clone();
        let tx_domain = domain_target.clone();
        let tx_task = tokio::spawn(async move {
            while let Some((dst, pkt)) = udp_tx_rx.recv().await {
                space.notify_waiters();
                let peer = match &tx_domain {
                    Some((host, port)) if dst == dial_addr => {
                        Socks5Peer::Domain(host.clone(), *port)
                    }
                    _ => Socks5Peer::Addr(dst),
                };
                if let Err(e) = s_tx.send_to(&pkt, &peer).await
                    && matches!(
                        e.kind(),
                        io::ErrorKind::BrokenPipe
                            | io::ErrorKind::ConnectionReset
                            | io::ErrorKind::UnexpectedEof
                    )
                {
                    break;
                }
            }
        });

        let kcp_rx = kcp.clone();
        let rx_task = tokio::spawn(async move {
            let mut buf = vec![0u8; MAX_UDP_PKT];
            let mut resolved = None;
            loop {
                let (n, peer) = match sock.recv_from(&mut buf).await {
                    Ok(v) => v,
                    Err(e)
                        if matches!(
                            e.kind(),
                            io::ErrorKind::WouldBlock
                                | io::ErrorKind::Interrupted
                                | io::ErrorKind::InvalidData
                        ) =>
                    {
                        continue;
                    }
                    Err(_) => break,
                };
                if n == 0 {
                    continue;
                }
                // Some relays echo the domain, others return its resolved address.
                // Pin one resolution for the lifetime of this association.
                match (&domain_target, peer) {
                    (None, Socks5Peer::Addr(sa)) if sa == dial_addr => {}
                    (Some((host, port)), Socks5Peer::Domain(name, p))
                        if *port == p && name.eq_ignore_ascii_case(host) => {}
                    (Some((_, port)), Socks5Peer::Addr(sa)) if sa.port() == *port => {
                        if *resolved.get_or_insert(sa) != sa {
                            continue;
                        }
                    }
                    _ => continue,
                }
                let from = dial_addr;
                let pkt = &buf[..n];
                if kcp::is_kcp_packet(pkt) {
                    kcp_rx.on_udp_packet(from, pkt);
                } else {
                    let _ = quic_rx_tx.try_send((from, Bytes::copy_from_slice(pkt)));
                }
            }
        });

        let hub = Self::finish(
            local,
            false,
            udp_tx,
            tx_space,
            quic_rx,
            kcp,
            vec![tx_task, rx_task],
        )?;
        Ok((hub, dial_addr))
    }

    fn finish(
        local: SocketAddr,
        server: bool,
        udp_tx: mpsc::Sender<(SocketAddr, Bytes)>,
        tx_space: Arc<Notify>,
        quic_rx: mpsc::Receiver<(SocketAddr, Bytes)>,
        kcp: Arc<KcpEndpoint>,
        tasks: Vec<tokio::task::JoinHandle<()>>,
    ) -> io::Result<Arc<Self>> {
        let quic_socket = Arc::new(HubQuicSocket {
            local,
            tx: udp_tx,
            tx_space,
            rx: Mutex::new(quic_rx),
        });
        let mut ep_cfg = quinn::EndpointConfig::default();
        ep_cfg
            .max_udp_payload_size(1200)
            .map_err(|e| io::Error::other(format!("quic mtu: {e}")))?;
        let srv_cfg = if server {
            Some(quic_server_config()?)
        } else {
            None
        };
        let runtime = quinn::default_runtime()
            .ok_or_else(|| io::Error::other("no tokio runtime for quinn"))?;
        let mut quic =
            quinn::Endpoint::new_with_abstract_socket(ep_cfg, srv_cfg, quic_socket, runtime)?;
        quic.set_default_client_config(quic_client_config()?);
        Ok(Arc::new(Self {
            quic,
            kcp,
            pending: Default::default(),
            tasks: Mutex::new(tasks),
        }))
    }

    /// Accepts the next inbound QUIC or KCP [`SessionLink`] together with the
    /// remote peer socket address.
    pub async fn accept(&self) -> Option<IncomingLink> {
        const MAX_HANDSHAKES: usize = 16;
        let mut pending = self.pending.lock().await;
        loop {
            tokio::select! {
                done = pending.join_next(), if !pending.is_empty() => {
                    if let Some(Ok(Some(link))) = done {
                        return Some(link);
                    }
                }
                incoming = self.quic.accept(), if pending.len() < MAX_HANDSHAKES => {
                    let incoming = incoming?;
                    pending.spawn(async move {
                        let from = incoming.remote_address();
                        let conn = tokio::time::timeout(Duration::from_secs(5), incoming).await.ok()?.ok()?;
                        let Ok(Ok((send, recv))) = tokio::time::timeout(Duration::from_secs(5), conn.accept_bi()).await else {
                            conn.close(0u32.into(), b"no control");
                            return None;
                        };
                        let _ = send.set_priority(10);
                        let control = QuicBiStream { recv, send, _conn: conn.clone(), _hub: None };
                        let link = SessionLink {
                            kind: TransportKind::Quic,
                            control: Box::new(control),
                            media: Some(MediaHandle::Quic { conn, _hub: None }),
                        };
                        Some((link, from))
                    });
                }
                kcp_conn = self.kcp.accept() => {
                    let mut conn = kcp_conn?;
                    let from = conn.peer_addr();
                    if let Some(link) = kcp_into_link(&mut conn, None) {
                        return Some((link, from));
                    }
                }
            }
        }
    }

    /// Dials `peer` over QUIC (BBR + multi-stream + RFC 9221 datagrams).
    /// Retains a reference to `self` on the returned link so ephemeral client
    /// hubs live for the full session and stop cleanly when it ends.
    pub async fn connect_quic(
        self: &Arc<Self>,
        peer: SocketAddr,
        timeout: Duration,
    ) -> io::Result<SessionLink> {
        let connecting = self
            .quic
            .connect(peer, "kyokai.local")
            .map_err(io::Error::other)?;
        let conn = tokio::time::timeout(timeout, connecting)
            .await
            .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "quic connect timeout"))?
            .map_err(io::Error::other)?;
        let (send, recv) = tokio::time::timeout(timeout, conn.open_bi())
            .await
            .map_err(|_| io::Error::new(io::ErrorKind::TimedOut, "quic open_bi timeout"))?
            .map_err(io::Error::other)?;
        let _ = send.set_priority(10);
        let keep = Some(self.clone());
        let control = QuicBiStream {
            recv,
            send,
            _conn: conn.clone(),
            _hub: keep.clone(),
        };
        Ok(SessionLink {
            kind: TransportKind::Quic,
            control: Box::new(control),
            media: Some(MediaHandle::Quic { conn, _hub: keep }),
        })
    }

    /// Dials `peer` over pure-Rust KCP-Turbo ARQ, retaining `self` for the
    /// lifetime of the session.
    pub async fn connect_kcp(
        self: &Arc<Self>,
        peer: SocketAddr,
        timeout: Duration,
    ) -> io::Result<SessionLink> {
        let mut conn = self.kcp.connect(peer, timeout).await?;
        kcp_into_link(&mut conn, Some(self.clone()))
            .ok_or_else(|| io::Error::other("kcp stream setup failed"))
    }
}

impl Drop for UdpHub {
    fn drop(&mut self) {
        self.quic.close(0u32.into(), b"hub closed");
        if let Ok(mut tasks) = self.tasks.lock() {
            for t in tasks.drain(..) {
                t.abort();
            }
        }
    }
}

/// Converts a freshly established [`KcpConn`] into a [`SessionLink`].
fn kcp_into_link(conn: &mut KcpConn, hub: Option<Arc<UdpHub>>) -> Option<SessionLink> {
    let control = conn.take_control()?;
    let video = conn.take_video()?;
    let bulk = conn.take_bulk()?;
    let dgram_rx = conn.take_datagram_rx()?;
    let dgram_tx = conn.datagram_sender();
    Some(SessionLink {
        kind: TransportKind::Kcp,
        control: Box::new(KeptIo {
            inner: control,
            _hub: hub.clone(),
        }),
        media: Some(MediaHandle::Kcp {
            video,
            bulk,
            dgram_tx,
            dgram_rx,
            _hub: hub,
        }),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    #[test]
    fn channel_keys_and_datagram_replay_window() {
        let mk = [7u8; 32];
        let h3 = [9u8; 32];
        let kem = [3u8; 32];
        let mut host = ChannelKeys::derive(true, &mk, &h3, Some(&kem));
        let mut ctrl = ChannelKeys::derive(false, &mk, &h3, Some(&kem));

        // Ordered video stream roundtrip.
        let mut ct = Vec::new();
        host.video.seal(b"keyframe-nalu", &mut ct).unwrap();
        ctrl.video.open_in_place(&mut ct).unwrap();
        assert_eq!(ct, b"keyframe-nalu");

        // Unreliable datagram out-of-order + replay rejection.
        let p0 = host.dgram.seal(b"audio-0").unwrap();
        let p1 = host.dgram.seal(b"audio-1").unwrap();
        let p2 = host.dgram.seal(b"audio-2").unwrap();
        assert_eq!(ctrl.dgram.open(&p2).unwrap(), b"audio-2");
        assert_eq!(ctrl.dgram.open(&p0).unwrap(), b"audio-0");
        assert_eq!(ctrl.dgram.open(&p1).unwrap(), b"audio-1");
        // Replay must be rejected.
        assert!(ctrl.dgram.open(&p1).is_err());
        // Tampered ciphertext must be rejected without advancing replay window.
        let mut bad = p2.to_vec();
        bad[10] ^= 0xFF;
        assert!(ctrl.dgram.open(&bad).is_err());
        let p3 = host.dgram.seal(b"audio-3").unwrap();
        assert_eq!(ctrl.dgram.open(&p3).unwrap(), b"audio-3");
    }

    /// A losing transport attempt that never opens Control must not make
    /// the next reconnect wait for its five-second timeout.
    #[tokio::test]
    async fn udp_hub_accepts_reconnect_while_another_control_stream_is_pending() {
        let socket = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let addr = socket.local_addr().unwrap();
        let server = UdpHub::from_os(socket, true).unwrap();
        let client = UdpHub::from_os(
            tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap(),
            false,
        )
        .unwrap();
        let wait = Duration::from_secs(3);
        let test = async {
            let listener = async {
                let (mut link, _) = server.accept().await.unwrap();
                let mut got = [0; 4];
                link.control.read_exact(&mut got).await.unwrap();
                assert_eq!(&got, b"live");
            };
            let connect = async {
                let idle = client.connect_quic(addr, wait).await.unwrap();
                let mut live = client.connect_quic(addr, wait).await.unwrap();
                live.control.write_all(b"live").await.unwrap();
                (idle, live)
            };
            tokio::join!(listener, connect);
        };
        tokio::time::timeout(wait, test)
            .await
            .expect("second QUIC connection was blocked");
    }

    #[tokio::test]
    async fn udp_hub_serves_both_quic_and_kcp_on_one_port() {
        let srv_sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let srv_addr = srv_sock.local_addr().unwrap();
        let srv_hub = UdpHub::from_os(srv_sock, true).unwrap();

        let cli_sock_q = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let cli_hub_q = UdpHub::from_os(cli_sock_q, false).unwrap();

        let cli_sock_k = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let cli_hub_k = UdpHub::from_os(cli_sock_k, false).unwrap();

        let srv_accept = srv_hub.clone();
        let server_task = tokio::spawn(async move {
            let mut kinds = Vec::new();
            for _ in 0..2 {
                let (mut link, _from) = srv_accept.accept().await.unwrap();
                kinds.push(link.kind);
                tokio::spawn(async move {
                    let mut buf = [0u8; 5];
                    link.control.read_exact(&mut buf).await.unwrap();
                    link.control.write_all(&buf).await.unwrap();
                    let mut media = link.media.unwrap().activate(true).await.unwrap();
                    // Echo one video frame and one unreliable datagram.
                    let mut vbuf = [0u8; 4];
                    media.video_rx.read_exact(&mut vbuf).await.unwrap();
                    media.video_tx.write_all(&vbuf).await.unwrap();
                    if let Some(d) = media.dgram_rx.recv().await {
                        let _ = media.dgram_tx.send(d);
                    }
                });
            }
            kinds
        });

        // 1. Connect over QUIC (BBR + multi-stream + RFC 9221 datagrams).
        let mut q = cli_hub_q
            .connect_quic(srv_addr, Duration::from_secs(4))
            .await
            .unwrap();
        assert_eq!(q.kind, TransportKind::Quic);
        q.control.write_all(b"hello").await.unwrap();
        let mut got = [0u8; 5];
        q.control.read_exact(&mut got).await.unwrap();
        assert_eq!(&got, b"hello");
        let mut qm = q.media.take().unwrap().activate(false).await.unwrap();
        qm.video_tx.write_all(b"vid1").await.unwrap();
        let mut vgot = [0u8; 4];
        qm.video_rx.read_exact(&mut vgot).await.unwrap();
        assert_eq!(&vgot, b"vid1");
        assert!(qm.dgram_tx.send(Bytes::from_static(b"opus")));
        let dgot = tokio::time::timeout(Duration::from_secs(2), qm.dgram_rx.recv())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&dgot[..], b"opus");

        // 2. Connect over KCP-Turbo on the EXACT SAME UDP port!
        let mut k = cli_hub_k
            .connect_kcp(srv_addr, Duration::from_secs(4))
            .await
            .unwrap();
        assert_eq!(k.kind, TransportKind::Kcp);
        k.control.write_all(b"world").await.unwrap();
        k.control.read_exact(&mut got).await.unwrap();
        assert_eq!(&got, b"world");
        let mut km = k.media.take().unwrap().activate(false).await.unwrap();
        km.video_tx.write_all(b"vid2").await.unwrap();
        km.video_rx.read_exact(&mut vgot).await.unwrap();
        assert_eq!(&vgot, b"vid2");
        assert!(km.dgram_tx.send(Bytes::from_static(b"ping")));
        let dgot = tokio::time::timeout(Duration::from_secs(2), km.dgram_rx.recv())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&dgot[..], b"ping");

        let kinds = server_task.await.unwrap();
        assert!(kinds.contains(&TransportKind::Quic));
        assert!(kinds.contains(&TransportKind::Kcp));
    }

    #[tokio::test]
    async fn udp_hub_runs_quic_and_kcp_over_socks5_udp_associate_relay_and_stream() {
        use crate::socks5::{Socks5Peer, Socks5UdpSocket, encode_udp_frame, parse_udp_frame};
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        use tokio::net::{TcpListener, UdpSocket};

        let srv_sock = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let srv_addr = srv_sock.local_addr().unwrap();
        let srv_hub = UdpHub::from_os(srv_sock, true).unwrap();

        let srv_accept = srv_hub.clone();
        let server_task = tokio::spawn(async move {
            let mut kinds = Vec::new();
            for _ in 0..2 {
                let (mut link, _) = srv_accept.accept().await.unwrap();
                kinds.push(link.kind);
                tokio::spawn(async move {
                    let mut buf = [0u8; 4];
                    link.control.read_exact(&mut buf).await.unwrap();
                    link.control.write_all(&buf).await.unwrap();
                    let mut media = link.media.unwrap().activate(true).await.unwrap();
                    if let Some(d) = media.dgram_rx.recv().await {
                        let _ = media.dgram_tx.send(d);
                    }
                });
            }
            kinds
        });

        // 1. Standard RFC 1928 UDP relay forwarding QUIC to srv_addr.
        let ln_relay = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_relay = ln_relay.local_addr().unwrap();
        let relay_task = tokio::spawn(async move {
            let (mut ctrl, _) = ln_relay.accept().await.unwrap();
            let mut buf = [0u8; 16];
            ctrl.read_exact(&mut buf[..3]).await.unwrap();
            ctrl.write_all(&[5, 0]).await.unwrap();
            ctrl.read_exact(&mut buf[..10]).await.unwrap();
            let relay_sock = UdpSocket::bind("127.0.0.1:0").await.unwrap();
            let rport = relay_sock.local_addr().unwrap().port();
            let mut rep = vec![5, 0, 0, 1, 127, 0, 0, 1];
            rep.extend_from_slice(&rport.to_be_bytes());
            ctrl.write_all(&rep).await.unwrap();
            let up = UdpSocket::bind("127.0.0.1:0").await.unwrap();
            let mut client_addr = None;
            let mut rbuf = [0u8; 2048];
            let mut ubuf = [0u8; 2048];
            loop {
                tokio::select! {
                    r = ctrl.read(&mut buf) => {
                        if matches!(r, Ok(0) | Err(_)) { break; }
                    }
                    Ok((n, from)) = relay_sock.recv_from(&mut rbuf) => {
                        client_addr = Some(from);
                        if let Ok((Socks5Peer::Addr(dst), payload)) = parse_udp_frame(&rbuf[..n]) {
                            let _ = up.send_to(payload, dst).await;
                        }
                    }
                    Ok((n, from)) = up.recv_from(&mut ubuf) => {
                        if let Some(c) = client_addr
                            && let Ok(frame) = encode_udp_frame(&Socks5Peer::Addr(from), &ubuf[..n])
                        {
                            let _ = relay_sock.send_to(&frame, c).await;
                        }
                    }
                }
            }
        });

        let assoc_q = Socks5UdpSocket::associate(proxy_relay, Duration::from_secs(2))
            .await
            .unwrap();
        let (hub_q, dial_q) = UdpHub::from_socks5(assoc_q, Socks5Peer::Addr(srv_addr)).unwrap();
        let mut q = hub_q
            .connect_quic(dial_q, Duration::from_secs(4))
            .await
            .unwrap();
        q.control.write_all(b"quic").await.unwrap();
        let mut got = [0u8; 4];
        q.control.read_exact(&mut got).await.unwrap();
        assert_eq!(&got, b"quic");
        let mut qm = q.media.take().unwrap().activate(false).await.unwrap();
        assert!(qm.dgram_tx.send(Bytes::from_static(b"qdg")));
        let d = tokio::time::timeout(Duration::from_secs(2), qm.dgram_rx.recv())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&d[..], b"qdg");
        drop((qm, q, hub_q));
        let _ = tokio::time::timeout(Duration::from_secs(2), relay_task).await;

        // 2. Portless stream-framed SOCKS5 UDP forwarding KCP via domain peer.
        let ln_stream = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_stream = ln_stream.local_addr().unwrap();
        let stream_task = tokio::spawn(async move {
            let (mut ctrl, _) = ln_stream.accept().await.unwrap();
            let mut buf = [0u8; 16];
            ctrl.read_exact(&mut buf[..3]).await.unwrap();
            ctrl.write_all(&[5, 0]).await.unwrap();
            ctrl.read_exact(&mut buf[..10]).await.unwrap();
            ctrl.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
                .await
                .unwrap();
            let (mut rd, mut wr) = ctrl.into_split();
            let up = Arc::new(UdpSocket::bind("127.0.0.1:0").await.unwrap());
            let up_rx = up.clone();
            let t1 = tokio::spawn(async move {
                while let Ok(flen) = rd.read_u16().await {
                    let mut fbuf = vec![0u8; flen as usize];
                    if rd.read_exact(&mut fbuf).await.is_err() {
                        break;
                    }
                    if let Ok((Socks5Peer::Domain(dom, port), payload)) = parse_udp_frame(&fbuf)
                        && dom == "box.office.mygo.internal"
                        && port == srv_addr.port()
                    {
                        let _ = up.send_to(payload, srv_addr).await;
                    }
                }
            });
            let mut ubuf = [0u8; 2048];
            while let Ok((n, from)) = up_rx.recv_from(&mut ubuf).await {
                if let Ok(frame) = encode_udp_frame(&Socks5Peer::Addr(from), &ubuf[..n])
                    && (wr.write_u16(frame.len() as u16).await.is_err()
                        || wr.write_all(&frame).await.is_err())
                {
                    break;
                }
            }
            t1.abort();
        });

        let assoc_k = Socks5UdpSocket::associate(proxy_stream, Duration::from_secs(2))
            .await
            .unwrap();
        assert!(assoc_k.is_stream_mode());
        let (hub_k, dial_k) = UdpHub::from_socks5(
            assoc_k,
            Socks5Peer::Domain("box.office.mygo.internal".into(), srv_addr.port()),
        )
        .unwrap();
        let mut k = hub_k
            .connect_kcp(dial_k, Duration::from_secs(4))
            .await
            .unwrap();
        k.control.write_all(b"kcp!").await.unwrap();
        k.control.read_exact(&mut got).await.unwrap();
        assert_eq!(&got, b"kcp!");
        let mut km = k.media.take().unwrap().activate(false).await.unwrap();
        assert!(km.dgram_tx.send(Bytes::from_static(b"kdg")));
        let d = tokio::time::timeout(Duration::from_secs(2), km.dgram_rx.recv())
            .await
            .unwrap()
            .unwrap();
        assert_eq!(&d[..], b"kdg");
        drop((km, k, hub_k));
        stream_task.abort();

        let kinds = server_task.await.unwrap();
        assert!(kinds.contains(&TransportKind::Quic));
        assert!(kinds.contains(&TransportKind::Kcp));
    }
}
