//! Sessions between a controller and a host (doc/en-us/protocol.md): a Noise
//! XX handshake that proves both device keys, OPAQUE password login bound to
//! the handshake, the host user's confirmation, then a heartbeat until
//! either side leaves. Generic over the stream, so tests run it in memory.

use crate::about::About;
use crate::access::{Access, CONFIRM_TIMEOUT, Permission, Refusal, Serve, Source};
use crate::auth::{self, Slot};
use crate::identity::{self, Identity};
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicU64, AtomicUsize, Ordering};
use std::sync::{Arc, Condvar, Mutex};
use std::time::{Duration, Instant};
#[cfg(any(windows, target_os = "macos", target_os = "linux", test))]
use tokio::io::DuplexStream;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt};
use tokio::sync::{Notify, mpsc};

use crate::{audio, media, video};

/// Version of the wire protocol. It stays 10 while newer abilities are
/// announced as features (doc/en-us/protocol.md, "Compatibility").
pub const PROTOCOL: u32 = 10;
/// The oldest protocol this build speaks; a peer outside
/// MIN_PROTOCOL..=PROTOCOL is refused.
pub const MIN_PROTOCOL: u32 = 10;

/// Feature tokens a hello may announce. Announcing the list at all (even
/// empty) says the sender ignores message types and permission names it
/// does not know; 0.4.0 and older send none and end a session on them.
// Each token is used once the feature it names lands in this build.
#[allow(dead_code)]
pub mod feature {
    /// Sign-in with an SSH-style key (doc/en-us/identity-and-access.md).
    pub const KEY_LOGIN: &str = "key-login";
    /// Tunnels to the host's own SSH, Remote Desktop and VNC.
    pub const TUNNEL: &str = "tunnel";
    /// Quiet status watchers and the `system` message.
    pub const STATUS: &str = "status";
    /// The controller's `sync` input event (the keys it holds).
    pub const INPUT_SYNC: &str = "input-sync";
    /// The `wake` session action.
    pub const WAKE: &str = "wake";
    /// The `no-picture` message: the host recovers a picture its viewer
    /// says it does not show.
    pub const RECOVERY: &str = "recovery";
    /// Sessions of the computer wired to the host's NanoKVM USB
    /// (doc/en-us/remote-services.md, "NanoKVM USB").
    pub const NANOKVM: &str = "nanokvm";
    /// The viewer chooses the stream's size (`quality`'s `size`); the
    /// host says the size in force in `video-start`.
    pub const RESOLUTION: &str = "resolution";
    /// A resume that moves a session to another connection (`client_hello`'s `move`).
    pub const MOVE: &str = "move";
    /// `quality`'s `custom` preset and percentage.
    pub const CUSTOM_QUALITY: &str = "custom-quality";
    /// The `lock-after` message: the host locks its screen when the session
    /// ends (Windows hosts).
    pub const LOCK_AFTER: &str = "lock-after";
    /// Hybrid post-quantum key exchange (Noise XX + ML-KEM-1024 inner AEAD).
    pub const PQ_KEM: &str = "pq-kem";
    /// Hybrid post-quantum device identity and sign-in keys (Ed25519 + ML-DSA-65).
    pub const PQ_IDENTITY: &str = "pq-identity";
    /// Multi-display input targeting (`pointer.display`), multiplexed multi-display
    /// streams (`displays-watch`, `0x06` chunks), and multi-display cursor metadata.
    pub const MULTI_DISPLAY: &str = "multi-display";
    /// Loopback UDP datagram multiplexing inside `use-vnc` tunnels (`TAG_UDP = 0x07`,
    /// Apple High Performance Screen Sharing SRTP/SRTCP media).
    pub const TUNNEL_UDP: &str = "tunnel-udp";
    /// Dynamic host display resolution & Retina/HiDPI scaling (`display-config`).
    pub const DYNAMIC_DISPLAY: &str = "dynamic-display";
    /// Multi-stream QUIC transport (BBR + Control/Video/Bulk streams + RFC 9221 datagrams).
    pub const QUIC_V1: &str = "quic-v1";
    /// Pure-Rust KCP-Turbo ARQ transport with independent streams + unreliable datagrams.
    pub const KCP_V1: &str = "kcp-v1";
    /// Compact binary control frames (0x08 RTT probe, 0x09 cursor, 0x0A frame ack).
    pub const COMPACT_CTRL: &str = "compact-ctrl";
    /// Unified 64-bit (16-hex) MyGo `NodeID` bound under Ed25519 + ML-DSA-65 signatures.
    pub const NODE_ID: &str = "node-id";
}

/// The features this build announces.
pub const FEATURES: &[&str] = &[
    feature::KEY_LOGIN,
    feature::TUNNEL,
    feature::STATUS,
    feature::INPUT_SYNC,
    feature::WAKE,
    feature::RECOVERY,
    feature::NANOKVM,
    feature::RESOLUTION,
    feature::MOVE,
    feature::CUSTOM_QUALITY,
    feature::PQ_KEM,
    feature::PQ_IDENTITY,
    feature::MULTI_DISPLAY,
    feature::TUNNEL_UDP,
    feature::QUIC_V1,
    feature::KCP_V1,
    feature::COMPACT_CTRL,
    feature::NODE_ID,
    #[cfg(any(windows, target_os = "macos"))]
    feature::DYNAMIC_DISPLAY,
    #[cfg(windows)]
    feature::LOCK_AFTER,
];

/// What the other side of a session announced: its features, none for
/// 0.4.0 and older.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Peer {
    pub features: Vec<String>,
}

impl Peer {
    /// Whether the peer announced a feature.
    pub fn has(&self, feature: &str) -> bool {
        self.features.iter().any(|f| f == feature)
    }
}

/// Whether a peer's protocol is one this build speaks.
fn speaks(protocol: u32) -> bool {
    (MIN_PROTOCOL..=PROTOCOL).contains(&protocol)
}

/// The features this build announces, as a hello carries them.
fn our_features() -> Vec<String> {
    FEATURES.iter().map(|f| f.to_string()).collect()
}

use video::IN_FLIGHT;
const PATTERN: &str = "Noise_XX_25519_ChaChaPoly_BLAKE2s";
const PROLOGUE: &[u8] = b"kyokai/session/v1";
const STATIC_TAG: &[u8] = b"kyokai/noise-static/v1";
const PQ_STATIC_TAG: &[u8] = b"kyokai/pq-static/v1";
const NODE_ID_ED_TAG: &[u8] = b"kyokai/node-id/ed25519/v1";
const NODE_ID_PQ_TAG: &[u8] = b"kyokai/node-id/mldsa65/v1";
/// Shown to controllers (AGPL-3.0 section 13).
pub const SOURCE_URL: &str = "https://github.com/YuanZhe-99/Kyokai";
pub(crate) const MAX_FRAME: usize = 65_535;
/// Noise adds a 16-byte tag and the hybrid post-quantum inner layer adds a
/// second 16-byte tag; keeping plaintexts within this bound fits both
/// classical and hybrid post-quantum transports.
pub(crate) const MAX_PLAINTEXT: usize = MAX_FRAME - 16 - crate::pq::TAG_LEN;
/// How long one handshake step may take.
const STEP_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const PING_EVERY: Duration = Duration::from_secs(5);
pub(crate) const IDLE_LIMIT: Duration = Duration::from_secs(15);
/// How long a session that says goodbye waits for the peer to close.
const BYE_WAIT: Duration = Duration::from_millis(500);
/// How long a host that refused a controller waits for its refusal to
/// leave (and the controller to close) before it drops the connection.
const REFUSAL_WAIT: Duration = Duration::from_secs(3);
/// The QoS viewer id and display name of a session (one viewer, the primary
/// display).
const QOS_VIEWER: i32 = 1;
const QOS_DISPLAY: &str = "primary";
/// Finished sessions kept for the interface.
const KEEP_CLOSED: usize = 8;

/// Ephemeral ML-KEM-1024 offer carried in `HostHello` (`pq-kem`).
#[derive(Serialize, Deserialize)]
struct PqKemHello {
    alg: String,
    ek: String,
}

/// ML-KEM-1024 encapsulation carried in frame 3's envelope (`pq-kem`).
#[derive(Serialize, Deserialize)]
struct PqKemReply {
    alg: String,
    ct: String,
}

/// Outer frame 3 wrapper when `pq-kem` is negotiated: `pq_sealed` holds the
/// AEAD-encrypted `ClientHello` JSON keyed from `h2` and the ML-KEM-1024
/// shared secret. Older peers omit both fields and send `ClientHello` directly.
#[derive(Serialize, Deserialize)]
struct ClientEnvelope {
    protocol: u32,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_kem: Option<PqKemReply>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_sealed: Option<String>,
}

#[derive(Serialize, Deserialize)]
struct HostHello {
    protocol: u32,
    version: String,
    source: String,
    device_key: String,
    signature: String,
    /// What this build can do beyond protocol 10 (`feature`); absent from
    /// 0.4.0 and older.
    #[serde(default)]
    features: Vec<String>,
    /// The host's friendly name while its user shows it in their networks
    /// (`about::Local::published`); absent otherwise and before 0.6.11. A
    /// claim, like the description in `verdict`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    name: Option<String>,
    /// Ephemeral ML-KEM-1024 public key (`pq-kem`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_kem: Option<PqKemHello>,
    /// Long-term ML-DSA-65 device verifying key, base64 (`pq-identity`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_device_key: Option<String>,
    /// ML-DSA-65 signature binding Noise static, Ed25519 key and KEM `ek`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_signature: Option<String>,
    /// Unified 64-bit MyGo `NodeID` (16 lowercase hex, non-zero; `node-id`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id: Option<String>,
    /// Ed25519 signature binding `mygo_node_id` to Noise static, Ed25519 key, and KEM `ek`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id_sig: Option<String>,
    /// ML-DSA-65 signature binding `mygo_node_id` to Noise static, Ed25519 key, and KEM `ek`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id_pq_sig: Option<String>,
}

/// Permissions requested in `ClientHello`: keeps known permissions while
/// recording whether the peer sent any entries at all, so a legacy controller
/// asking only for discontinued permissions (for example `run-ai-task`) is
/// refused cleanly while a login-only `want: []` session still works.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
struct ClientWant {
    known: Vec<Permission>,
    had_entries: bool,
}

impl From<Vec<Permission>> for ClientWant {
    fn from(known: Vec<Permission>) -> Self {
        let had_entries = !known.is_empty();
        Self { known, had_entries }
    }
}

impl Serialize for ClientWant {
    fn serialize<S: serde::Serializer>(&self, serializer: S) -> Result<S::Ok, S::Error> {
        self.known.serialize(serializer)
    }
}

impl<'de> Deserialize<'de> for ClientWant {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        let raw = Vec::<serde_json::Value>::deserialize(deserializer)?;
        let had_entries = !raw.is_empty();
        let known = raw
            .into_iter()
            .filter_map(|v| serde_json::from_value::<Permission>(v).ok())
            .collect();
        Ok(Self { known, had_entries })
    }
}

#[derive(Serialize, Deserialize)]
struct ClientHello {
    protocol: u32,
    version: String,
    device_key: String,
    signature: String,
    want: ClientWant,
    /// One OPAQUE credential request per password slot; None asks the
    /// host's user without a password.
    requests: Option<[String; 2]>,
    /// Without a password: the controller's description, for the host's
    /// user to judge the request by.
    #[serde(default)]
    about: Option<About>,
    /// A resume token from an earlier session with this host.
    #[serde(default)]
    resume: Option<String>,
    /// What this build can do beyond protocol 10 (`feature`).
    #[serde(default)]
    features: Vec<String>,
    /// Proofs with sign-in keys, only to a host announcing `key-login`.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    keys: Vec<crate::keys::Proof>,
    /// A tunnel to this service instead of the desktop, only to a host
    /// announcing `tunnel`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    tunnel: Option<crate::tunnel::Service>,
    /// A quiet status watch instead of the desktop, only to a host
    /// announcing `status`.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    watch: bool,
    /// The computer wired to the host's NanoKVM USB instead of the
    /// desktop, only to a host announcing `nanokvm`.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    nanokvm: bool,
    /// With a resume token, to a host announcing `move`: the session moves
    /// to this connection, and the controller's AI task goes on.
    #[serde(default, rename = "move", skip_serializing_if = "std::ops::Not::not")]
    moves: bool,
    /// Long-term ML-DSA-65 device verifying key, base64 (`pq-identity`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_device_key: Option<String>,
    /// ML-DSA-65 signature binding Noise static, Ed25519 key and KEM `ct`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pq_signature: Option<String>,
    /// Unified 64-bit MyGo `NodeID` (16 lowercase hex, non-zero; `node-id`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id: Option<String>,
    /// Ed25519 signature binding `mygo_node_id` to Noise static, Ed25519 key, and KEM `ct`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id_sig: Option<String>,
    /// ML-DSA-65 signature binding `mygo_node_id` to Noise static, Ed25519 key, and KEM `ct`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    mygo_node_id_pq_sig: Option<String>,
}

#[derive(Serialize, Deserialize)]
struct Challenge {
    responses: [String; 2],
}

#[derive(Serialize, Deserialize)]
struct Login {
    slot: Option<Slot>,
    finalization: Option<String>,
    /// The controller's description, used only once the login holds.
    #[serde(default)]
    about: Option<About>,
}

#[derive(Serialize, Deserialize)]
struct Verdict {
    accepted: bool,
    #[serde(default, deserialize_with = "crate::access::known_permissions")]
    granted: Vec<Permission>,
    #[serde(default)]
    reason: Option<Refusal>,
    /// With an acceptance: a single-use token for resuming after a dropped
    /// connection.
    #[serde(default)]
    resume: Option<String>,
    /// With an acceptance: the host's description.
    #[serde(default)]
    about: Option<About>,
    /// With an acceptance: how the controller got in; absent from 0.4.0.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    via: Option<Via>,
    /// With an acceptance by key: the key that admitted (base64 Ed25519).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    key: Option<String>,
    /// With an acceptance over a multi-channel QUIC/KCP transport: 32 random
    /// bytes (base64, encrypted inside this Noise+PQ verdict) used with the
    /// handshake hash and ML-KEM-1024 secret to derive independent Video, Bulk,
    /// and Datagram channel keys (`transport::ChannelKeys`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    media_key: Option<String>,
    /// With an acceptance: the host's currently advertised clean direct
    /// endpoints (`LAN IP`, `.local`, `*.ts.net`, `*.et.net`, `*.mygo.internal`,
    /// optional announced external address) when `by_address.on` is enabled, or
    /// `Some(vec![])` when disabled so controllers clear stale auto-shared
    /// routes. Never sent on refusal (zero pre-auth IP leak).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    direct_endpoints: Option<Vec<String>>,
}

/// How a host admitted a controller (`Verdict.via`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
enum Via {
    /// A sign-in key, with or without the host user's confirmation.
    Key,
    /// A password, with or without the host user's confirmation.
    Password,
    /// The host's user allowed a controller that gave no password.
    Confirmation,
    /// A resume token.
    Resume,
    /// A newer host's way: treated as none given.
    #[serde(other)]
    Unknown,
}

/// Messages of an established session.
#[derive(Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "kebab-case")]
enum Message {
    Ping,
    Pong,
    Bye,
    /// host → controller: the video stream that follows.
    VideoStart(media::VideoStart),
    /// controller → host: send a key frame next (`stream` targets one display
    /// in multi-display mode; omitted for single display or all displays).
    KeyFrame {
        #[serde(default, skip_serializing_if = "Option::is_none")]
        stream: Option<usize>,
    },
    /// controller → host (`recovery`): the viewer has shown no picture for
    /// `for_ms`, and why it thinks so (`waiting`: none came yet;
    /// `decode-error`: what came did not decode; `stale`: frames come but
    /// none shows); the host takes the next recovery step.
    NoPicture {
        for_ms: u32,
        #[serde(default)]
        why: String,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        stream: Option<usize>,
    },
    /// controller → host: the last chunk arrived. This cumulative receipt
    /// frees space in the host's window before the viewer decodes the frame.
    Received {
        frame: u32,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        stream: Option<usize>,
    },
    /// controller → host: one input event (Phase 3 step 3.5).
    Input {
        event: Value,
    },
    /// host → controller: a delay probe in the video stream; the controller
    /// echoes it with `reply` set (RustDesk's TestDelay).
    TestDelay {
        #[serde(default)]
        reply: bool,
    },
    /// controller → host: the viewer's image quality (`best`, `balanced`,
    /// `speed`; to a host that announced `custom-quality`, `custom` with its
    /// percentage), frame-rate cap (RustDesk's presets) and whether it wants
    /// full colour (4:4:4) where both sides do it; to a host that announced
    /// `resolution`, the stream's size (`video::Size`'s names).
    Quality {
        preset: String,
        fps: u32,
        #[serde(default)]
        i444: bool,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        size: Option<String>,
        /// The custom quality in RustDesk's percent (50: a bitrate ratio of
        /// 1), within CUSTOM_RANGE; 0 with the other presets.
        #[serde(default)]
        custom: u32,
    },
    /// host → controller: what QoS measured and chose, for the viewer, how
    /// long the host took from a picture to its frame (the average of the
    /// last second's frames), and how many frames it sent that second (a
    /// viewer that gets none of them asks for a key frame; 0 from 0.4.0).
    Stats {
        delay_ms: u32,
        fps: u32,
        bitrate: u32,
        #[serde(default)]
        encode_ms: u32,
        #[serde(default)]
        frames: u32,
        /// The host's video, for the viewer to say what is happening:
        /// `live`, `dark` (the system reports the display off),
        /// `recovering` (the stream was opened again), `placeholder` (the
        /// screen is tried again meanwhile); empty from 0.5.2 and older.
        #[serde(default, skip_serializing_if = "String::is_empty")]
        video: String,
        /// Actual encoded video bit/s sent in the last second (0 omitted for
        /// backward compatibility with older peers).
        #[serde(default, skip_serializing_if = "is_zero_u32")]
        sent_bitrate: u32,
        /// Actual encrypted session wire bit/s written in the last second.
        #[serde(default, skip_serializing_if = "is_zero_u32")]
        wire_bitrate: u32,
        /// Excess delivery/writer queuing delay in ms above baseline RTT.
        #[serde(default, skip_serializing_if = "is_zero_u32")]
        queue_ms: u32,
        /// Active session transport (`quic`, `kcp`, `tcp`; omitted on older peers).
        #[serde(default, skip_serializing_if = "String::is_empty")]
        transport: String,
        /// Underlay tunnel protocol (`udp`, `tcp`, `quic`, `direct-ip`, etc.).
        #[serde(default, skip_serializing_if = "String::is_empty")]
        underlay: String,
        /// EasyTier underlay ping loss rate in percent (`0.0..=100.0`).
        #[serde(default, skip_serializing_if = "is_zero_f32")]
        loss_pct: f32,
        /// Whether EasyTier UDP FEC is active on the peer link.
        #[serde(default, skip_serializing_if = "std::ops::Not::not")]
        fec_active: bool,
        /// Active video chunk pacing ceiling in kbit/s (`0` when bypassed on LAN).
        #[serde(default, skip_serializing_if = "is_zero_u32")]
        pacing_kbps: u32,
    },
    /// either way (`clipboard`): text copied on the sender's side.
    Clipboard {
        text: String,
    },
    /// either way (`clipboard`): an image copied on the sender's side, as
    /// base64 PNG (8-bit RGBA).
    ClipboardImage {
        png: String,
    },
    /// either way (`files`): files copied on the sender's side, offered by
    /// path and size; the contents follow a `files-get`.
    ClipboardFiles {
        id: u64,
        files: Vec<crate::files::Entry>,
    },
    /// either way (`files`): accepts an offer; send its contents.
    FilesGet {
        id: u64,
    },
    /// either way (`files`): the receiver wants no more of an offer.
    FilesStop {
        id: u64,
    },
    /// either way (`files`): the sender cannot finish an accepted offer.
    FilesCancel {
        id: u64,
    },
    /// host → controller, with video: the host's displays and the one
    /// shown.
    Displays {
        list: Vec<video::Display>,
        current: usize,
    },
    /// controller → host (`view-screen`): show this display instead.
    Display {
        index: usize,
    },
    /// controller → host (`view-screen`, `multi-display`): watch these display
    /// indices simultaneously in one session (empty or 1 index returns to
    /// single-display mode).
    DisplaysWatch {
        indices: Vec<usize>,
    },
    /// controller → host (`control-input`, `dynamic-display`): dynamically
    /// adjust the host's display resolution and Retina/HiDPI scale (and on
    /// macOS whether to use a Virtual Retina Display), or restore the original
    /// display mode when `restore` is true.
    DisplayConfig {
        #[serde(default)]
        width: u32,
        #[serde(default)]
        height: u32,
        #[serde(default)]
        scale: u32,
        #[serde(default)]
        restore: bool,
        #[serde(default)]
        virtual_display: Option<bool>,
    },
    /// controller → host, as the session starts: the codecs it decodes,
    /// and those it decodes in full colour (4:4:4).
    Codecs {
        decode: Vec<String>,
        #[serde(default)]
        i444: Vec<String>,
    },
    /// host → controller, after `codecs`: what the host can send that the
    /// controller decodes, in the host's order, for the viewer to choose.
    CodecOffer {
        codecs: Vec<String>,
    },
    /// controller → host: the viewer's codec, `auto` or one of the offer.
    Codec {
        codec: String,
    },
    /// controller → host: whether the viewer plays the host's sound; the
    /// host captures it only while asked and the screen may be viewed.
    Audio {
        on: bool,
    },
    /// controller → host (`lock-after`): whether the host locks its screen
    /// when this session ends.
    LockAfter {
        on: bool,
    },
    /// host → controller, with video: where the host's pointer is, as
    /// fractions of the picture, and whether it shows there.
    Cursor {
        x: f32,
        y: f32,
        visible: bool,
        /// Display index when in multi-display mode (`multi-display`).
        #[serde(default, skip_serializing_if = "Option::is_none")]
        display: Option<usize>,
    },
    /// controller → host (`control-input`): lock the screen, send
    /// Ctrl+Alt+Del, or block or unblock the host's own input.
    Action {
        action: SessionAction,
    },
    /// host → controller (`control-input`), as the session starts and when
    /// the block or privacy mode changes: whether Ctrl+Alt+Del can be sent,
    /// whether the host's input is blocked and whether privacy mode is on
    /// for this session.
    Actions {
        ctrl_alt_del: bool,
        blocked: bool,
        privacy: bool,
    },
    /// A message type a newer peer sends that this build does not know:
    /// ignored (0.4.0 and older ended the session on it).
    #[serde(other)]
    Unknown,
}

/// What a controller may do to the host's session (RustDesk's session
/// actions).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
enum SessionAction {
    Lock,
    CtrlAltDel,
    Block,
    Unblock,
    PrivacyOn,
    PrivacyOff,
    /// Wake the host's displays (sent to hosts announcing `wake`; older
    /// ones get a Shift press and release instead).
    Wake,
    /// An action of a newer controller: ignored.
    #[serde(other)]
    Unknown,
}

/// The session actions as the host offers them now.
#[cfg(windows)]
fn offered(inj: &crate::input::Injector) -> Message {
    Message::Actions {
        ctrl_alt_del: inj.can_ctrl_alt_del(),
        blocked: inj.input_blocked(),
        privacy: inj.privacy_on(),
    }
}

/// How long a host waits for the controller's codecs before it starts the
/// video as for a controller that names none (H.264 on Windows).
const CODECS_WAIT: Duration = Duration::from_secs(1);

/// Describes a newly opened video to the controller: the stream, and the
/// displays when there is a choice.
fn announce(out: &Out, s: &video::Source, displays: &[video::Display]) -> Result<(), Failure> {
    out.in_video(&Message::VideoStart(s.start.clone()))?;
    if let Some(m) = shown(displays, s) {
        out.in_video(&m)?;
    }
    Ok(())
}

/// A display as the input service's area.
fn area(d: video::Display) -> crate::input::Area {
    crate::input::Area {
        x: d.x,
        y: d.y,
        width: d.width,
        height: d.height,
    }
}

/// Whether a person's input from a session may reach Kyokai's own windows:
/// only while the host user lets it (`allowed`: Hide Kyokai from capture is
/// off), and not while a controller waits for the host user's answer, so
/// that nobody answers confirmations in the host user's place through
/// Kyokai's window.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
fn kyokai_reachable(allowed: bool, access: &Access) -> bool {
    allowed && !access.asking()
}

/// The `kyokai_reachable` decision as a check asked later: the X11
/// injector's thread asks it just before each event, so input queued
/// before a connection request appeared stays out.
/// Returns: a check that reads the current state each time it is asked.
#[cfg(any(target_os = "linux", test))]
fn kyokai_gate(access: Arc<Access>) -> impl Fn() -> bool + Send + Sync + 'static {
    move || kyokai_reachable(crate::input::kyokai_input(), &access)
}

/// The displays message for a source, when there is a choice and it shows
/// one of them.
fn shown(displays: &[video::Display], s: &video::Source) -> Option<Message> {
    if displays.len() < 2 {
        return None;
    }
    let current = displays.iter().position(|d| Some(*d) == s.display)?;
    Some(Message::Displays {
        list: displays.to_vec(),
        current,
    })
}

/// How often the host looks where its pointer is (with video); it reports
/// only a change, so the viewer's ring follows a moving pointer smoothly.
const POINTER_EVERY: Duration = Duration::from_millis(16);

/// Which display(s) `PointerWatch` measures the host pointer against.
#[derive(Clone)]
enum PointerTarget {
    Single(Option<crate::input::Area>),
    Multi(Vec<(usize, crate::input::Area)>),
}

/// Watches the host's pointer for a session on a thread of its own, every
/// POINTER_EVERY: a tokio interval waits in whole ticks of Windows' timer,
/// and in the helper modes each look is a call to the agent, which must not
/// hold up the network's two threads. Dropping it ends the thread.
struct PointerWatch {
    /// The display(s) the pointer is measured against.
    target: Arc<Mutex<PointerTarget>>,
    /// Where the pointer is: `(display_index, x, y)` as fractions of that display.
    at: tokio::sync::watch::Receiver<Option<(Option<usize>, f32, f32)>>,
    stop: Arc<AtomicBool>,
}

impl PointerWatch {
    /// Starts watching, against the primary display until told otherwise.
    fn start() -> PointerWatch {
        let target = Arc::new(Mutex::new(PointerTarget::Single(None)));
        let stop = Arc::new(AtomicBool::new(false));
        let (tx, at) = tokio::sync::watch::channel(None);
        let (shown, done) = (target.clone(), stop.clone());
        std::thread::spawn(move || {
            while !done.load(Ordering::Relaxed) {
                let on = shown.lock().unwrap_or_else(|e| e.into_inner()).clone();
                let now = match on {
                    PointerTarget::Single(area) => area
                        .map_or_else(crate::input::pointer, crate::input::pointer_in)
                        .map(|(x, y)| (None, x, y)),
                    PointerTarget::Multi(areas) => {
                        let mut found = None;
                        for (idx, a) in areas {
                            if let Some((x, y)) = crate::input::pointer_in(a)
                                && (0.0..=1.0).contains(&x)
                                && (0.0..=1.0).contains(&y)
                            {
                                found = Some((Some(idx), x, y));
                                break;
                            }
                        }
                        Some(found.unwrap_or((None, -1.0, -1.0)))
                    }
                };
                tx.send_if_modified(|was| {
                    let changed = *was != now;
                    *was = now;
                    changed
                });
                std::thread::sleep(POINTER_EVERY);
            }
        });
        PointerWatch { target, at, stop }
    }

    /// Measures the pointer against a single display from now on, and
    /// reports where it is even if it did not move (a new stream).
    fn show(&mut self, area: Option<crate::input::Area>) {
        *self.target.lock().unwrap_or_else(|e| e.into_inner()) = PointerTarget::Single(area);
        self.at.mark_changed();
    }

    /// Measures the pointer across multiple watched displays (`multi-display`).
    fn show_many(&mut self, areas: Vec<(usize, crate::input::Area)>) {
        *self.target.lock().unwrap_or_else(|e| e.into_inner()) = PointerTarget::Multi(areas);
        self.at.mark_changed();
    }
}

impl Drop for PointerWatch {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
    }
}

/// Process-wide epoch for host-wide remote input boost: when one session
/// drags across screens into another session's display, sibling streams also
/// lift to their frame-rate cap.
static REMOTE_INPUT_EPOCH: std::sync::OnceLock<Instant> = std::sync::OnceLock::new();
static LAST_REMOTE_INPUT_MS: AtomicU64 = AtomicU64::new(0);

/// Records that remote input was just injected on this host.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
fn note_remote_input() {
    let epoch = REMOTE_INPUT_EPOCH.get_or_init(Instant::now);
    let ms = epoch.elapsed().as_millis().max(1) as u64;
    LAST_REMOTE_INPUT_MS.store(ms, Ordering::Relaxed);
}

/// Reports whether any session injected remote input on this host within
/// `INPUT_BOOST`.
fn recent_remote_input() -> bool {
    let last = LAST_REMOTE_INPUT_MS.load(Ordering::Relaxed);
    if last == 0 {
        return false;
    }
    let Some(epoch) = REMOTE_INPUT_EPOCH.get() else {
        return false;
    };
    let now = epoch.elapsed().as_millis() as u64;
    now.saturating_sub(last) < INPUT_BOOST.as_millis() as u64
}

/// Maximum simultaneous displays streamed in one `multi-display` session.
const MAX_WATCH_DISPLAYS: usize = 6;

/// One active display stream inside a multi-display session (`multi-display`).
struct MultiStream {
    index: usize,
    display: video::Display,
    source: video::Source,
    frame_no: u32,
    acked: u32,
    key_sent: Option<(u32, Instant)>,
}

/// Helper for `serde(skip_serializing_if)` on optional diagnostic metrics.
fn is_zero_u32(v: &u32) -> bool {
    *v == 0
}

/// Helper for `serde(skip_serializing_if)` on optional float percentages.
fn is_zero_f32(v: &f32) -> bool {
    *v == 0.0
}

/// Polls all active multi-display sources with priority for `active_display`
/// (the display receiving recent input), then round-robin across the rest,
/// yielding the next encoded frame from a stream with window room.
async fn recv_multi(
    streams: &mut [MultiStream],
    window: u32,
    cursor: &mut usize,
    active_display: Option<usize>,
) -> (usize, Option<video::Encoded>) {
    std::future::poll_fn(|cx| {
        let n = streams.len();
        if n == 0 {
            return std::task::Poll::Pending;
        }
        if let Some(active) = active_display
            && let Some(i) = streams.iter().position(|m| m.index == active)
        {
            let ms = &mut streams[i];
            if ms.frame_no.wrapping_sub(ms.acked) < window
                && let std::task::Poll::Ready(item) = ms.source.frames.poll_recv(cx)
            {
                return std::task::Poll::Ready((i, item));
            }
        }
        for offset in 0..n {
            let i = (*cursor + offset) % n;
            let ms = &mut streams[i];
            if ms.frame_no.wrapping_sub(ms.acked) >= window {
                continue;
            }
            if let std::task::Poll::Ready(item) = ms.source.frames.poll_recv(cx) {
                *cursor = (i + 1) % n;
                return std::task::Poll::Ready((i, item));
            }
        }
        std::task::Poll::Pending
    })
    .await
}

/// Injects one event into `inj`, temporarily targeting the display named by
/// `Event::Pointer.display` when set (`multi-display`) and restoring
/// `default_area` afterward.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
fn inject_event(
    inj: &mut crate::input::Injector,
    e: &crate::input::Event,
    default_area: Option<crate::input::Area>,
    displays: &mut Vec<video::Display>,
    kyokai_ok: bool,
) {
    if let crate::input::Event::Pointer {
        display: Some(idx),
        action,
        ..
    } = e
    {
        if *idx >= displays.len() {
            let fresh = video::displays();
            if !fresh.is_empty() {
                *displays = fresh;
            }
        }
        match displays.get(*idx).copied().map(area) {
            Some(a) => {
                inj.set_area(Some(a));
                inj.inject(e, kyokai_ok);
                inj.set_area(default_area);
            }
            None if *action == crate::input::PointerAction::Up => {
                inj.inject(e, kyokai_ok);
            }
            None => {}
        }
    } else {
        inj.inject(e, kyokai_ok);
    }
}

/// Computes per-stream target bitrates (kbit/s) for a multi-display session
/// within a bounded total session budget, giving the display currently
/// receiving input (`active_display`) 1.5× weight and keeping a 250 kbit/s
/// floor per display.
fn multi_stream_bitrates(
    streams: &[MultiStream],
    ratio: f32,
    fps: u32,
    budget_cap_kbps: Option<u32>,
    active_display: Option<usize>,
) -> Vec<u32> {
    if streams.is_empty() {
        return Vec::new();
    }
    let bases: Vec<u32> = streams
        .iter()
        .map(|ms| {
            video::bitrate_kbps_for_fps(
                ms.source.start.width,
                ms.source.start.height,
                ratio,
                &ms.source.start.codec,
                ms.source.start.hardware,
                fps,
            )
        })
        .collect();
    let max_single = bases.iter().copied().max().unwrap_or(250);
    // Bound aggregate multi-display target to at most 1.8× the largest single
    // display target (and further within `budget_cap_kbps` when link-limited).
    let raw_sum: u32 = bases.iter().copied().fold(0u32, u32::saturating_add);
    let mut total_budget = if streams.len() >= 2 {
        raw_sum.min(((max_single as f32) * 1.8).round() as u32)
    } else {
        raw_sum
    };
    if let Some(cap) = budget_cap_kbps {
        total_budget = total_budget.min(cap);
    }
    let floor_total = (streams.len() as u32).saturating_mul(250);
    total_budget = total_budget.max(floor_total);
    let weights: Vec<f32> = streams
        .iter()
        .zip(bases.iter())
        .map(|(ms, &b)| {
            let boost = if active_display == Some(ms.index) {
                1.5
            } else {
                1.0
            };
            (b.max(250) as f32) * boost
        })
        .collect();
    let w_sum: f32 = weights.iter().sum::<f32>().max(1.0);
    weights
        .iter()
        .map(|&w| ((total_budget as f32) * (w / w_sum)).round() as u32)
        .map(|kbps| kbps.max(250))
        .collect()
}

/// How long after a person's input the host sends at the viewer's frame-rate
/// cap: dragging and typing need every frame, not the QoS's slow climb from
/// its start (RustDesk's QoS knows nothing of input).
const INPUT_BOOST: Duration = Duration::from_secs(2);
/// Above this delay the network cannot carry more frames: the QoS decides.
const BOOST_DELAY_MS: u32 = 100;

/// Orders mutually supported codecs for the preset. The viewer's explicit
/// choice wins, including Raw on a NanoKVM that can send it.
fn pick(
    decodes: &(Vec<String>, Vec<String>),
    preset: video::Preset,
    full_colour: bool,
    hevc_first: bool,
    preferred: Option<&str>,
    raw: bool,
) -> Vec<video::Choice> {
    let mut c = video::choose(&decodes.0, &decodes.1, full_colour, hevc_first);
    if preset == video::Preset::Sharper {
        // Keep full colour first where requested. The two software encoders
        // preserve fine text, with system codecs available as fallbacks.
        c.sort_by_key(|choice| {
            (
                !choice.i444,
                match choice.codec {
                    "av1" => 0,
                    "vp9-sw" => 1,
                    _ => 2,
                },
            )
        });
    }
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    if raw
        && preferred == Some(crate::kvm::RAW)
        && decodes.0.iter().any(|d| d == crate::kvm::RAW)
        && let Some(r) = video::Choice::parse(crate::kvm::RAW, false)
    {
        c.insert(0, r);
    }
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let _ = raw;
    video::prefer(c, preferred)
}

/// The custom quality's range, in RustDesk's percent: its slider's.
pub const CUSTOM_RANGE: std::ops::RangeInclusive<u32> = 10..=2000;

/// Resolves the viewer's quality policy and RustDesk QoS value together.
/// Unknown presets leave both choices intact.
fn image_quality(preset: &str, custom: u32) -> Option<(video::Preset, i32)> {
    use rustdesk_qos::ImageQuality;
    use video::Preset;
    match preset {
        "best" => Some((Preset::Sharper, ImageQuality::Best.value())),
        "balanced" => Some((Preset::Balanced, ImageQuality::Balanced.value())),
        "speed" => Some((Preset::Faster, ImageQuality::Low.value())),
        "custom" => {
            let pct = custom.clamp(*CUSTOM_RANGE.start(), *CUSTOM_RANGE.end());
            Some((Preset::Custom, (pct as i32) << 8))
        }
        _ => None,
    }
}

/// Locks the host's screen when the session that holds it ends, once its
/// viewer asked (`lock-after`): however the session ends, a dropped
/// connection included, the computer is not left unlocked behind it.
#[cfg(windows)]
#[derive(Default)]
struct LockAfter(bool);

#[cfg(windows)]
impl Drop for LockAfter {
    fn drop(&mut self) {
        if self.0 {
            log::info!("host session: locking the screen, as the viewer asked");
            std::thread::spawn(|| crate::input::Injector::default().lock_screen());
        }
    }
}

/// Effective target frame rate: follows `qos_fps` (clamped to `cap`), lifting
/// toward `cap` during recent person input only when the path is uncongested
/// (low total delay, low excess queue delay, QoS not in congestion, and writer
/// queue uncongested).
fn boosted(
    qos_fps: u32,
    cap: u32,
    input_at: Option<Instant>,
    delay_ms: u32,
    queue_ms: u32,
    qos_congested: bool,
    writer_bytes: usize,
) -> u32 {
    let base = qos_fps.min(cap).max(1);
    match input_at {
        Some(t)
            if t.elapsed() < INPUT_BOOST
                && delay_ms < BOOST_DELAY_MS
                && !qos_congested
                && queue_ms < 35
                && writer_bytes < (256 << 10) =>
        {
            base.max(cap)
        }
        _ => base,
    }
}

/// How often a controller whose GUI lost frames asks the host for a key
/// frame at most.
const KEY_AGAIN: Duration = Duration::from_secs(1);

/// Whether a controller asks the host for a key frame now: a gap or backlog
/// persists and it last asked KEY_AGAIN ago or never. Checked as frames come
/// and once a second, so a still screen, which sends nothing, is asked too
/// (regression: the request went out only as a frame arrived).
fn key_due(waiting: bool, asked: Option<Instant>, now: Instant) -> bool {
    waiting && asked.is_none_or(|t| now.saturating_duration_since(t) >= KEY_AGAIN)
}

/// How long frames may wait for the controller's acknowledgement before the
/// host logs the path as slow. Every controller acknowledges every frame
/// (protocol 10) over an ordered, reliable stream, so a late acknowledgement
/// is a slow path, never a lost frame: the host waits for it (a dead
/// connection ends by IDLE_LIMIT). Regression: taking the frames for lost
/// after 3 s sent three more and a fresh key frame onto a path that had not
/// delivered the last ones, every 3 s; on a path of a few hundred kbit/s the
/// backlog grew without end, the picture froze, input paused and the
/// session broke.
const ACK_SLOW: Duration = Duration::from_secs(5);

/// Whether the key frame sent last is still on its way to the controller:
/// a request for another, or the viewer saying it has no picture, waits
/// for it (a fresh key frame would queue behind it, and on a slow path
/// both arrive later).
fn key_in_flight(key_sent: Option<(u32, Instant)>, acked: u32) -> bool {
    key_sent.is_some_and(|(no, _)| (acked.wrapping_sub(no) as i32) < 0)
}

/// How long a host's stream may send nothing while a picture is due (it
/// just opened, or the controller asked for a key frame) before it counts
/// as a stream that gives no picture.
const NO_PICTURE: Duration = Duration::from_secs(5);
/// How long a viewer may say it shows no picture before the host takes the
/// next recovery step, and how long the host then gives the step to work.
const VIEWER_WAIT: Duration = Duration::from_secs(3);
const STEP_GRACE: Duration = Duration::from_secs(4);
/// How long after a key frame was sent a request for another counts as one
/// the viewer could not use.
const KEY_UNUSED: Duration = Duration::from_secs(2);
/// How long a stream must go without trouble for the recovery to start over
/// from its first step.
const RECOVERED: Duration = Duration::from_secs(10);
/// How long a stream that stepped to the next codec runs without trouble
/// before the first codec is tried again.
const CODEC_BACK: Duration = Duration::from_secs(60);
/// How often a session looks for silence.
const WATCH_EVERY: Duration = Duration::from_millis(250);
/// How long a single stream may be quiet before it is pinged. A dedicated
/// control stream can be probed sooner without queuing behind video.
const QUIET: Duration = Duration::from_secs(1);
/// Upper bound for a control ping to return. A host without `move` gets
/// SILENT_OLD as it can open its video synchronously for several seconds.
const SILENT: Duration = Duration::from_secs(2);
const SILENT_OLD: Duration = Duration::from_secs(6);

/// A complete blackout on a measured multi-stream link gets ten round trips
/// (1–2 seconds) for retransmission. Keep the longer grace period when any
/// traffic arrived since the ping or the transport has no RTT sample.
fn ping_timeout(grace: Duration, rtt_ms: u32, still_receiving: bool) -> Duration {
    if grace == SILENT && rtt_ms > 0 && !still_receiving {
        Duration::from_millis(u64::from(rtt_ms) * 10).clamp(Duration::from_secs(1), SILENT)
    } else {
        grace
    }
}
/// The pause before the second reopening, and how often the screen is tried
/// again while the placeholder shows: sooner at first, then every
/// PROBE_MAX.
const REOPEN_PAUSE: Duration = Duration::from_secs(2);
const PROBE_FIRST: Duration = Duration::from_secs(2);
const PROBE_MAX: Duration = Duration::from_secs(10);

/// What a host does next for a stream whose picture does not reach the
/// viewer: it ended, did not open, sends nothing although a picture is due,
/// or the viewer says it shows none (doc/en-us/remote-desktop.md, "Video").
#[derive(Debug, PartialEq, Eq)]
enum Recovery {
    /// Open the capture and its encoder again, after this long.
    Reopen(Duration),
    /// Open them again with the next codec the controller decodes first.
    NextCodec,
    /// Show the placeholder and try the screen again after this long.
    Placeholder(Duration),
}

/// The recovery step for the `trouble`-th trouble in a row (0 first): open
/// again at once, again after REOPEN_PAUSE, in the next codec, then the
/// placeholder while the screen is tried again after PROBE_FIRST, doubling
/// up to PROBE_MAX. It never gives up: the screen is tried as long as the
/// session lasts, and a stream that goes RECOVERED without trouble starts
/// over (regression: after three ends within 30 s the host sent the test
/// pattern for good, and a Mac whose display had slept never showed its
/// screen again).
fn recovery(trouble: u32) -> Recovery {
    match trouble {
        0 => Recovery::Reopen(Duration::ZERO),
        1 => Recovery::Reopen(REOPEN_PAUSE),
        2 => Recovery::NextCodec,
        n => Recovery::Placeholder(
            PROBE_FIRST
                .saturating_mul(2u32.saturating_pow((n - 3).min(8)))
                .min(PROBE_MAX),
        ),
    }
}

/// Why a session ended or never started, as shown to people.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Failure {
    /// Refused by the host for this reason.
    Refused(Refusal),
    /// No route to the device, or it did not answer.
    Unreachable,
    /// The host's device key does not derive the dialed Device ID.
    WrongDevice,
    /// The host's key differs from the one pinned for its Device ID.
    KeyChanged,
    /// The other side speaks another protocol version.
    Incompatible,
    /// The connection broke or a message was malformed.
    Broken,
    /// The host announced no support for what was asked (a tunnel, a
    /// status watch): nothing was asked of it.
    Unsupported,
    /// Post-quantum encryption is required on this device, and the peer does
    /// not support `pq-kem` (ML-KEM-1024).
    PqRequired,
}

impl From<std::io::Error> for Failure {
    fn from(_: std::io::Error) -> Self {
        Failure::Broken
    }
}

impl From<snow::Error> for Failure {
    fn from(_: snow::Error) -> Self {
        Failure::Broken
    }
}

/// What a session is doing, for the interface.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum State {
    Connecting,
    Confirming,
    Connected,
    /// The connection dropped; the controller is resuming it.
    Reconnecting,
    Closed,
    Failed,
}

/// Which end of a session this device is.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Role {
    Host,
    Controller,
}

/// What a session carries.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Kind {
    /// The desktop: video, input, sound, and the clipboard.
    #[default]
    Desktop,
    /// A tunnel to the host's own service (doc/en-us/remote-services.md).
    Tunnel(crate::tunnel::Service),
    /// A quiet watch of the host's status (doc/en-us/remote-desktop.md,
    /// "Host status"): left out of the sessions listed.
    Watch,
    /// The computer wired to the host's NanoKVM USB, as a desktop of its
    /// own (doc/en-us/remote-services.md, "NanoKVM USB").
    Nanokvm,
}

impl Kind {
    /// A tunnel's service.
    fn service(self) -> Option<crate::tunnel::Service> {
        match self {
            Kind::Tunnel(s) => Some(s),
            Kind::Desktop | Kind::Watch | Kind::Nanokvm => None,
        }
    }

    /// Whether sessions of this kind stay out of the interface's list.
    fn hidden(self) -> bool {
        self == Kind::Watch
    }
}

/// One session as the interface sees it.
#[derive(Clone)]
struct Entry {
    id: u64,
    role: Role,
    /// What it carries.
    kind: Kind,
    /// This computer's own NanoKVM, opened by its own GUI (`local_kvm`).
    local: bool,
    device_id: String,
    /// Host side: base64 Ed25519 key of the connecting controller, kept
    /// internally so `untrust(key)` always terminates its sessions regardless
    /// of display ID promotion.
    peer_key: String,
    state: State,
    failure: Option<Failure>,
    granted: Vec<Permission>,
    peer_version: String,
    peer_source: String,
    /// What the other device said about itself after the login.
    peer: About,
    /// What the other device announced in its hello (`feature`).
    features: Peer,
    /// Whether this session negotiated hybrid post-quantum transport (`pq-kem`).
    pq: bool,
    /// Whether the peer authenticated a post-quantum ML-DSA-65 identity key.
    pq_identity: bool,
    stop: Arc<Notify>,
    /// Host side: notified when a resumed connection replaces this session,
    /// which then ends at once (`Sessions::supersede`).
    cut: Arc<Notify>,
    /// Host side: the connection that replaced it moved the session
    /// (`move`): its controller's AI task is not paused as it ends.
    moved: Arc<AtomicBool>,
    /// Controller side: media for the GUI, and the GUI's control messages.
    media: Arc<media::Queue>,
    control_tx: mpsc::Sender<Value>,
    control_rx: Arc<tokio::sync::Mutex<mpsc::Receiver<Value>>>,
    /// Controller side: the viewer's latest choices, for a resumed session.
    choices: Arc<Mutex<Choices>>,
    /// Controller side: the gate its input passes (`InputGate`).
    input: Arc<InputGate>,
    /// Controller side: what it saw of its route (`RouteMeter`).
    meter: Arc<RouteMeter>,
    /// Controller side: what to do with the password once the host answers.
    remember: Remember,
    /// Controller side: the address dialed, or empty over the network.
    address: String,
    /// Controller side: human/API classification of the active route
    /// (`"kyokai"`, `"assistant-easytier"`, `"assistant-tailscale"`,
    /// `"assistant"`, or `"direct"`).
    route_kind: String,
    /// The network its current connection runs over (`net::network_number`;
    /// 0 by address), which restarting that network's node would cut.
    network: u64,
    /// Controller side: the network (its id) that announces the host yet
    /// carried none of its connections, which its user may restart
    /// (doc/en-us/networking.md, "One-way routes").
    restart_network: Option<String>,
    /// Removed from the interface's list (Home's Remove): left out of the
    /// status, and dropped once it ends.
    removed: bool,
    /// Asked to end from this side (`close` and its kin): a host session's
    /// resume token no longer resumes it, even before it has ended.
    closing: bool,
    /// Controller side of a tunnel: the GUI's ends, and the session's,
    /// which it takes once connected.
    tunnel: Option<crate::tunnel::Ends>,
    wire: Arc<Mutex<Option<crate::tunnel::Wire>>>,
    /// Unix seconds when it connected (a host's watchers).
    since: u64,
}

/// A viewer's latest quality and codec messages: sent again when its
/// session resumes, since the host starts each connection with defaults.
/// They are settings, not input: nothing is replayed that acts.
#[derive(Default)]
pub struct Choices {
    quality: Option<Value>,
    codec: Option<Value>,
    audio: Option<Value>,
    lock_after: Option<Value>,
    displays_watch: Option<Value>,
    /// The viewer's hardware codec switched off: this side names only the
    /// software codecs (`video::decodable`).
    software: bool,
    /// The viewer's clipboard choice, which stays on this side.
    clipboard: ClipUse,
}

/// A controller session's input on its way to the host
/// (doc/en-us/remote-desktop.md, "Input"): input is a stream, so the GUI's
/// writes never wait. While the session cannot take input (reconnecting,
/// or no word from a host that sends video for STALL) presses, clicks and
/// text are refused as behind and dropped, never delivered late; releases
/// are never refused: the gate keeps what the session holds on the host,
/// and what it could not deliver is reconciled once the path moves.
#[derive(Default)]
pub struct InputGate {
    inner: Mutex<Gate>,
}

impl Gate {
    /// Whether the session takes input now: a connection runs, and a host
    /// that sends video said something within STALL.
    fn takes(&self) -> bool {
        self.open && self.heard.is_none_or(|t| t.elapsed() <= STALL)
    }
}

/// The gate's state (`InputGate`).
#[derive(Default)]
struct Gate {
    /// What this session made the host hold, as sent.
    held: crate::input::Held,
    /// A connection runs (`run`).
    open: bool,
    /// When the host last confirmed a control round trip, once it sends video
    /// (its stats): silent for STALL, the path is stalled. Inbound media does
    /// not refresh this mark because it cannot prove the reverse path.
    heard: Option<Instant>,
    /// Releases that could not be queued: the host is told what is held
    /// (or sent them again) once the path moves.
    owed: bool,
    lost: Vec<crate::input::Event>,
    /// When a press was last refused because the session's queue was full.
    refused: Option<Instant>,
    /// Connections that ran: a later one is a resume.
    runs: u32,
}

/// What the GUI is told: input is paused while the session cannot take it,
/// and for PAUSE_LINGER after a press found its queue full.
const PAUSE_LINGER: Duration = Duration::from_millis(500);

/// How long a controller whose host sends video waits for any word from it
/// before it takes the path for stalled and refuses input.
const STALL: Duration = Duration::from_millis(1500);

/// How often a controller session looks at its input gate.
const INPUT_TICK: Duration = Duration::from_millis(100);

impl InputGate {
    /// Passes one input event from the GUI on, or refuses it.
    /// Inputs: `send` puts it into the session's queue without waiting
    /// (false: the queue is full).
    /// Returns: 0 when it was queued (a release always counts as handled);
    /// -3 when it was refused as behind.
    pub fn write(&self, e: &crate::input::Event, send: impl FnOnce() -> bool) -> i32 {
        use crate::input::Hold;
        let Ok(mut g) = self.inner.lock() else {
            return -2;
        };
        let takes = g.takes();
        match e.hold() {
            Hold::Release => {
                g.held.follow(e);
                if !(g.open && send()) {
                    g.owed = true;
                    g.lost.push(e.clone());
                }
                0
            }
            _ if !takes => -3,
            hold => {
                if !send() {
                    g.refused = Some(Instant::now());
                    return -3;
                }
                if hold == Hold::Press {
                    g.held.follow(e);
                }
                0
            }
        }
    }

    /// A connection starts: input flows again; after a resume the host
    /// released what the last connection held, and is told so again.
    fn start(&self) {
        if let Ok(mut g) = self.inner.lock() {
            g.open = true;
            g.heard = None;
            g.runs += 1;
            if g.runs > 1 {
                g.held = Default::default();
                g.owed = true;
            }
        }
    }

    /// The connection ended: input is refused until the next.
    fn stop(&self) {
        if let Ok(mut g) = self.inner.lock() {
            g.open = false;
        }
    }

    /// Records a confirmed control round trip at `at`.
    fn heard(&self, at: Instant) {
        if let Ok(mut g) = self.inner.lock() {
            g.heard = Some(at);
        }
    }

    /// Starts the input liveness grace period when the host first reports
    /// video. The timestamp is only a starting mark until a control round trip
    /// refreshes it.
    fn video_started(&self, at: Instant) {
        if let Ok(mut g) = self.inner.lock() {
            g.heard.get_or_insert(at);
        }
    }

    /// Whether the GUI should say input is paused now.
    fn paused(&self) -> bool {
        self.inner
            .lock()
            .is_ok_and(|g| !g.takes() || g.refused.is_some_and(|t| t.elapsed() < PAUSE_LINGER))
    }

    /// What reconciles the host with this session once its queue is empty
    /// and the path moves: to a host that announced `input-sync` one `sync`
    /// with what is held, to an older host the releases that were lost
    /// (those pressed again since left out).
    /// Returns: the input events to send, none when nothing is owed.
    fn reconcile(&self, sync: bool) -> Vec<Value> {
        let Ok(mut g) = self.inner.lock() else {
            return Vec::new();
        };
        if !g.owed || !g.takes() {
            return Vec::new();
        }
        g.owed = false;
        let lost = std::mem::take(&mut g.lost);
        if sync {
            return vec![json!(crate::input::Sync {
                held: g.held.clone()
            })];
        }
        let mut released = crate::input::Held::default();
        let mut at = (0.0, 0.0);
        let mut display = None;
        for e in &lost {
            if let crate::input::Event::Pointer {
                x, y, display: d, ..
            } = e
            {
                at = (*x, *y);
                display = *d;
            }
            released.add(e);
        }
        released
            .releases_beyond_on(&g.held, at, display)
            .iter()
            .filter_map(|e| serde_json::to_value(e).ok())
            .collect()
    }
}

/// A viewer's clipboard choice for its session (the GUI's local
/// `clipboard-use` message, never sent to the host): whether the session
/// shares the clipboard at all, and whether its tab is the one in front,
/// which alone exchanges it (doc/en-us/remote-desktop.md, "Clipboard").
/// Both are on until the viewer says otherwise, as an older GUI never does.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct ClipUse {
    pub share: bool,
    pub front: bool,
}

impl Default for ClipUse {
    fn default() -> Self {
        ClipUse {
            share: true,
            front: true,
        }
    }
}

/// One image conversion in progress and at most one newer image waiting.
/// A blocking job can outlive cancellation, so keep its handle until it
/// exits and never start a second conversion on the same side in parallel.
struct ClipboardJob<I, O> {
    convert: fn(I) -> Option<O>,
    active: Option<tokio::task::JoinHandle<Option<O>>>,
    next: Option<I>,
    retired: bool,
}

impl<I: Send + 'static, O: Send + 'static> ClipboardJob<I, O> {
    /// Creates an idle encoder or decoder without starting a worker.
    fn new(convert: fn(I) -> Option<O>) -> Self {
        Self {
            convert,
            active: None,
            next: None,
            retired: false,
        }
    }

    /// Replaces any unstarted copy. Results from earlier copies are obsolete.
    fn submit(&mut self, item: I) {
        if self.active.is_some() {
            self.retire();
            self.next = Some(item);
            return;
        }
        let convert = self.convert;
        self.retired = false;
        self.active = Some(tokio::task::spawn_blocking(move || convert(item)));
    }

    /// Discards pending work and prevents completion from updating a newer clipboard.
    fn retire(&mut self) {
        self.next = None;
        self.retired = true;
        if let Some(job) = &self.active {
            job.abort();
        }
    }

    /// Waits without consuming the handle if another session event wins the select.
    async fn finish(&mut self) -> Option<O> {
        let job = self.active.as_mut()?;
        let result = job.await.ok().flatten();
        self.active = None;
        if let Some(item) = self.next.take() {
            self.submit(item);
            return None;
        }
        if self.retired { None } else { result }
    }
}

impl<I, O> Drop for ClipboardJob<I, O> {
    fn drop(&mut self) {
        if let Some(job) = &self.active {
            job.abort();
        }
    }
}

/// What crossed a session's clipboard, for the viewer's history.
enum Crossed<'a> {
    Text(&'a str),
    Png(&'a str),
    Files(&'a [crate::files::Entry]),
    /// Files received whole, with where they were written on this computer
    /// (the inbox, removed with the session): the viewer may keep them.
    Received(&'a [crate::files::Entry], &'a [std::path::PathBuf]),
}

/// Adds what crossed a controller's session to its viewer's clipboard
/// history (media CLIPBOARD): `from` is "controller" for what this side
/// sent, "host" for what the host's side put on this computer's clipboard.
/// Notes: a host has no queue, and adds nothing.
fn clip_history(queue: &Option<Arc<media::Queue>>, from: &str, what: Crossed) {
    let Some(q) = queue else {
        return;
    };
    let at = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_millis() as u64);
    let body = match what {
        Crossed::Text(text) => json!({"from": from, "at": at, "text": text}),
        Crossed::Png(png) => json!({"from": from, "at": at, "png": png}),
        Crossed::Files(files) => json!({"from": from, "at": at, "files": files}),
        Crossed::Received(files, paths) => {
            json!({"from": from, "at": at, "files": files, "paths": paths})
        }
    };
    let mut packet = vec![media::packet::CLIPBOARD];
    if let Ok(b) = serde_json::to_vec(&body) {
        packet.extend(b);
        q.push(packet);
    }
}

/// What a controller does with a session's password once the host answers
/// its login (doc/en-us/identity-and-access.md, "Saved passwords").
#[derive(Clone, Copy, Default)]
pub struct Remember {
    /// Keep the password for this host after a login it accepts.
    pub save: bool,
    /// The password came from the saved ones: forget it when the host
    /// refuses it.
    pub saved: bool,
}

/// Every session of this device, live and recently finished.
#[derive(Default)]
pub struct Sessions {
    inner: Mutex<(u64, Vec<Entry>)>,
    /// Told whenever an entry changes, comes or goes (`update`, `open`,
    /// `forget`, `remove_host`), for `wait`.
    changed: Condvar,
    /// Incoming connections not yet finished with their handshake and login.
    incoming: AtomicUsize,
}

/// Most incoming connections handled at once; more are dropped.
const MAX_INCOMING: usize = 16;
/// Most connected host sessions at once (each may hold a capture and an
/// encoder); more are refused as busy.
const MAX_HOST_SESSIONS: usize = 4;

/// An incoming connection being handled; counted until dropped.
struct Incoming(Arc<Ctx>);

impl Drop for Incoming {
    fn drop(&mut self) {
        self.0.sessions.incoming.fetch_sub(1, Ordering::Relaxed);
    }
}

/// Counts an incoming connection, unless too many are being handled.
fn enter(ctx: &Arc<Ctx>) -> Option<Incoming> {
    let n = ctx.sessions.incoming.fetch_add(1, Ordering::Relaxed);
    let guard = Incoming(ctx.clone());
    (n < MAX_INCOMING).then_some(guard)
}

impl Sessions {
    fn open(&self, role: Role, device_id: &str) -> (u64, Arc<Notify>) {
        let mut s = self.inner.lock().expect("sessions lock");
        s.0 += 1;
        let id = s.0;
        let stop = Arc::new(Notify::new());
        let (control_tx, control_rx) = mpsc::channel(64);
        s.1.push(Entry {
            id,
            role,
            kind: Kind::Desktop,
            local: false,
            device_id: device_id.to_owned(),
            peer_key: String::new(),
            state: State::Connecting,
            failure: None,
            granted: Vec::new(),
            peer_version: String::new(),
            peer_source: String::new(),
            peer: About::default(),
            features: Peer::default(),
            pq: false,
            pq_identity: false,
            stop: stop.clone(),
            cut: Arc::default(),
            moved: Arc::default(),
            media: Arc::default(),
            control_tx,
            control_rx: Arc::new(tokio::sync::Mutex::new(control_rx)),
            choices: Arc::default(),
            input: Arc::default(),
            meter: Arc::default(),
            remember: Remember::default(),
            address: String::new(),
            route_kind: String::new(),
            network: 0,
            restart_network: None,
            removed: false,
            closing: false,
            tunnel: None,
            wire: Arc::default(),
            since: 0,
        });
        drop(s);
        self.changed.notify_all();
        (id, stop)
    }

    /// Takes a finished session off the books (a status watch, which the
    /// interface never lists).
    /// Returns: how it ended, or None while it is live or when unknown.
    pub fn forget(&self, id: u64) -> Option<Option<Failure>> {
        let mut s = self.inner.lock().ok()?;
        let i =
            s.1.iter()
                .position(|e| e.id == id && matches!(e.state, State::Closed | State::Failed))?;
        let failure = s.1.remove(i).failure;
        drop(s);
        self.changed.notify_all();
        Some(failure)
    }

    /// The devices watching this host's status, for the status.
    pub fn watchers(&self) -> Value {
        let s = self.inner.lock().expect("sessions lock");
        s.1.iter()
            .filter(|e| {
                e.role == Role::Host && e.kind == Kind::Watch && e.state == State::Connected
            })
            .map(|e| json!({"device_id": e.device_id, "about": e.peer, "since": e.since}))
            .collect()
    }

    /// A controller tunnel's ends for the GUI.
    pub fn tunnel(&self, id: u64) -> Option<crate::tunnel::Ends> {
        let s = self.inner.lock().ok()?;
        s.1.iter()
            .find(|e| e.id == id && e.role == Role::Controller)?
            .tunnel
            .clone()
    }

    /// Takes a controller tunnel's session ends, once.
    fn take_wire(&self, id: u64) -> Option<crate::tunnel::Wire> {
        let s = self.inner.lock().ok()?;
        let e = s.1.iter().find(|e| e.id == id)?;
        e.wire.lock().ok()?.take()
    }

    /// Gives a tunnel's ends back to its session, to carry on over its next
    /// connection.
    fn put_wire(&self, id: u64, wire: crate::tunnel::Wire) {
        if let Ok(s) = self.inner.lock()
            && let Some(e) = s.1.iter().find(|e| e.id == id)
            && let Ok(mut w) = e.wire.lock()
        {
            *w = Some(wire);
        }
    }

    /// Whether the other device of session `id` announced `feature`.
    fn peer_has(&self, id: u64, feature: &str) -> bool {
        self.inner
            .lock()
            .ok()
            .and_then(|s| {
                s.1.iter()
                    .find(|e| e.id == id)
                    .map(|e| e.features.has(feature))
            })
            .unwrap_or(false)
    }

    /// How many host sessions of the kinds `of` picks are connected.
    fn connected(&self, of: fn(Kind) -> bool) -> usize {
        self.inner.lock().map_or(usize::MAX, |s| {
            s.1.iter()
                .filter(|e| e.role == Role::Host && e.state == State::Connected && of(e.kind))
                .count()
        })
    }

    fn update(&self, id: u64, f: impl FnOnce(&mut Entry)) {
        let mut s = self.inner.lock().expect("sessions lock");
        if let Some(e) = s.1.iter_mut().find(|e| e.id == id) {
            f(e);
        }
        s.1.retain(|e| !(e.removed && matches!(e.state, State::Closed | State::Failed)));
        let finished =
            s.1.iter()
                .filter(|e| !e.kind.hidden() && matches!(e.state, State::Closed | State::Failed))
                .count();
        if finished > KEEP_CLOSED {
            let drop_first = s
                .1
                .iter()
                .position(|e| !e.kind.hidden() && matches!(e.state, State::Closed | State::Failed));
            if let Some(i) = drop_first {
                s.1.remove(i);
            }
        }
        drop(s);
        self.changed.notify_all();
    }

    /// Waits until a session is connected or has ended, at most `wait`
    /// (`tunnel.wait`; called outside any runtime).
    /// Returns: `{state, failure}` as it then is, `connecting` or
    /// `confirming` when the wait ran out.
    /// Notes: sleeps until an entry changes, comes or goes, never polls; a
    /// waiter whose entry went away returns at once.
    pub fn wait(&self, id: u64, wait: Duration) -> Value {
        let until = Instant::now() + wait;
        let Ok(mut s) = self.inner.lock() else {
            return json!({"state": State::Closed});
        };
        loop {
            let Some((state, failure)) =
                s.1.iter()
                    .find(|e| e.id == id)
                    .map(|e| (e.state, e.failure))
            else {
                return json!({"state": State::Closed});
            };
            let left = until.saturating_duration_since(Instant::now());
            if !matches!(state, State::Connecting | State::Confirming) || left.is_zero() {
                return json!({"state": state, "failure": failure});
            }
            s = match self.changed.wait_timeout(s, left) {
                Ok((s, _)) => s,
                Err(_) => return json!({"state": State::Closed}),
            };
        }
    }

    fn end(&self, id: u64, failure: Option<Failure>) {
        self.update(id, |e| {
            e.media.close();
            // A tunnel that never connected lets go of its GUI's reads.
            if let Ok(mut w) = e.wire.lock() {
                w.take();
            }
            e.state = if failure.is_some() {
                State::Failed
            } else {
                State::Closed
            };
            e.failure = failure;
        });
    }

    /// A controller session's media queue and control sender, for the GUI.
    pub fn media(&self, id: u64) -> Option<(Arc<media::Queue>, mpsc::Sender<Value>)> {
        let s = self.inner.lock().ok()?;
        let e =
            s.1.iter()
                .find(|e| e.id == id && e.role == Role::Controller)?;
        Some((e.media.clone(), e.control_tx.clone()))
    }

    /// A controller session's control sender and the gate its input passes,
    /// for the GUI's input.
    pub fn input(&self, id: u64) -> Option<(mpsc::Sender<Value>, Arc<InputGate>)> {
        let s = self.inner.lock().ok()?;
        let e =
            s.1.iter()
                .find(|e| e.id == id && e.role == Role::Controller)?;
        Some((e.control_tx.clone(), e.input.clone()))
    }

    /// Marks a controller session connected and prepares its `Side`: what
    /// was queued on `control` before the connection is drained (`Side::controller`)
    /// before `state` becomes `Connected`.
    fn side(&self, id: u64, granted: Vec<Permission>) -> Option<Side> {
        let mut s = self.inner.lock().ok()?;
        let e = s.1.iter_mut().find(|e| e.id == id)?;
        let side = Side::controller(
            e.media.clone(),
            e.control_rx.clone(),
            e.choices.clone(),
            e.input.clone(),
            e.features.clone(),
            e.meter.clone(),
        );
        e.state = State::Connected;
        e.granted = granted;
        Some(side)
    }

    /// The connected host sessions of this computer's NanoKVM.
    fn host_kvm(&self) -> Vec<u64> {
        self.inner.lock().map_or(Vec::new(), |s| {
            s.1.iter()
                .filter(|e| {
                    e.role == Role::Host && e.kind == Kind::Nanokvm && e.state == State::Connected
                })
                .map(|e| e.id)
                .collect()
        })
    }

    /// Whether this computer's own GUI has its NanoKVM open, or is opening
    /// it (`local_kvm`).
    fn local_kvm(&self) -> bool {
        self.inner.lock().is_ok_and(|s| {
            s.1.iter()
                .any(|e| e.local && matches!(e.state, State::Connecting | State::Connected))
        })
    }

    /// How many host desktop sessions are connected (tunnels have a limit
    /// of their own).
    fn connected_hosts(&self) -> usize {
        self.connected(|k| k == Kind::Desktop)
    }

    /// Ends a live host session that a resumed connection replaces, at once
    /// and without a goodbye: its connection is gone, though this host has
    /// not noticed yet.
    fn supersede(&self, id: u64, moved: bool) {
        if let Ok(s) = self.inner.lock()
            && let Some(e) = s.1.iter().find(|e| {
                e.id == id
                    && e.role == Role::Host
                    && !matches!(e.state, State::Closed | State::Failed)
            })
        {
            e.moved.store(moved, Ordering::Relaxed);
            e.cut.notify_one();
        }
    }

    /// What tells a host session that a resumed connection replaced it
    /// (`supersede`).
    fn cut(&self, id: u64) -> Arc<Notify> {
        self.inner
            .lock()
            .ok()
            .and_then(|s| s.1.iter().find(|e| e.id == id).map(|e| e.cut.clone()))
            .unwrap_or_default()
    }

    /// Asks every live host session matching `peer_key` or `device_id` to end.
    fn close_host_sessions(&self, peer_key: &str, device_id: &str) {
        if let Ok(mut s) = self.inner.lock() {
            for e in s.1.iter_mut().filter(|e| {
                e.role == Role::Host
                    && ((!peer_key.is_empty() && e.peer_key == peer_key)
                        || e.device_id == device_id)
                    && !matches!(e.state, State::Closed | State::Failed)
            }) {
                e.closing = true;
                e.stop.notify_one();
            }
        }
    }

    /// Ends every session in which this device is the host.
    pub fn close_hosts(&self) {
        let mut s = self.inner.lock().expect("sessions lock");
        for e in s.1.iter_mut().filter(|e| e.role == Role::Host) {
            e.closing = true;
            e.stop.notify_one();
        }
    }

    /// Whether this side asked a session to end (`Entry::closing`).
    /// Notes: a session that ended so also lost its resume tokens
    /// (`end_host`); this covers the time until it has ended.
    fn closing(&self, id: u64) -> bool {
        self.inner
            .lock()
            .is_ok_and(|s| s.1.iter().any(|e| e.id == id && e.closing))
    }

    /// Ends this device's controller sessions (a GUI that quit or went
    /// away from the helper: nobody looks at them any more).
    pub fn close_controllers(&self) {
        let s = self.inner.lock().expect("sessions lock");
        for e in s.1.iter().filter(|e| e.role == Role::Controller) {
            e.stop.notify_one();
        }
    }

    /// Ends every session, each with a goodbye to its peer, so the other
    /// device ends it at once instead of waiting for the connection to die.
    pub fn close_all(&self) {
        let mut s = self.inner.lock().expect("sessions lock");
        for e in
            s.1.iter_mut()
                .filter(|e| !matches!(e.state, State::Closed | State::Failed))
        {
            e.closing = true;
            e.stop.notify_one();
        }
    }

    /// Whether any session is connected (and so has a goodbye to send).
    pub fn any_connected(&self) -> bool {
        let s = self.inner.lock().expect("sessions lock");
        s.1.iter().any(|e| e.state == State::Connected)
    }

    /// Asks a live session to end (the person's Disconnect); a host
    /// session so ended is never resumed.
    pub fn close(&self, id: u64) -> Result<(), String> {
        let mut s = self.inner.lock().map_err(|_| "sessions lock poisoned")?;
        let e =
            s.1.iter_mut()
                .find(|e| e.id == id)
                .ok_or("no such session")?;
        e.closing = true;
        e.stop.notify_one();
        Ok(())
    }

    /// Takes a host off the interface's list: its sessions from here end
    /// and are no longer listed (Home's Remove), matching any of `ids`
    /// (both canonical 16-hex `NodeID` and legacy 9-digit alias).
    pub fn remove_host_ids(&self, ids: &[&str]) {
        let mut s = self.inner.lock().expect("sessions lock");
        s.1.retain(|e| {
            !(e.role == Role::Controller
                && ids.iter().any(|&id| e.device_id == id)
                && matches!(e.state, State::Closed | State::Failed))
        });
        for e in
            s.1.iter_mut()
                .filter(|e| e.role == Role::Controller && ids.iter().any(|&id| e.device_id == id))
        {
            e.removed = true;
            e.stop.notify_one();
        }
        drop(s);
        self.changed.notify_all();
    }

    /// Takes a host off the interface's list: its sessions from here end
    /// and are no longer listed (Home's Remove).
    #[cfg(test)]
    pub fn remove_host(&self, device_id: &str) {
        self.remove_host_ids(&[device_id]);
    }

    /// The sessions, for the status (never a secret).
    pub fn list(&self) -> Value {
        let s = self.inner.lock().expect("sessions lock");
        s.1.iter()
            .filter(|e| !e.removed && !e.kind.hidden())
            .map(|e| {
                json!({
                    "id": e.id,
                    "role": e.role,
                    "device_id": e.device_id,
                    "state": e.state,
                    "failure": e.failure,
                    "granted": e.granted,
                    "peer_version": e.peer_version,
                    "peer_source": e.peer_source,
                    "peer": e.peer,
                    "features": e.features.features,
                    "pq": e.pq,
                    "pq_identity": e.pq_identity,
                    "service": match e.kind {
                        Kind::Nanokvm => json!("nanokvm"),
                        k => json!(k.service()),
                    },
                    // A controller's route: an address, or empty for the network.
                    "route": (e.role == Role::Controller).then_some(&e.address),
                    "route_kind": (e.role == Role::Controller && !e.route_kind.is_empty())
                        .then_some(&e.route_kind),
                    "restart_network": e.restart_network,
                })
            })
            .collect()
    }
}

/// What both ends need: who this device is and the shared state.
pub struct Ctx {
    /// Opens this side's clipboard for a session that may share it.
    pub clipboard: crate::clipboard::Open,
    pub identity: Arc<Identity>,
    pub access: Arc<Access>,
    pub sessions: Arc<Sessions>,
    /// The hosts this device watches the status of (controller side).
    pub watching: Arc<crate::watch::Watching>,
    pub version: String,
    /// This device's friendly name, maker and system.
    pub about: Mutex<crate::about::Local>,
}

impl Ctx {
    /// What this device tells a peer after the login.
    pub fn about(&self) -> About {
        self.about.lock().map(|l| l.about()).unwrap_or_default()
    }
}

/// Transport encryption after a session handshake: classical Noise
/// (`Noise_XX_25519_ChaChaPoly_BLAKE2s`) or hybrid post-quantum Noise
/// composed with an inner ML-KEM-1024 ChaCha20-Poly1305 AEAD layer.
pub(crate) enum Transport {
    Classical(snow::TransportState),
    HybridPq {
        noise: snow::TransportState,
        pq: crate::pq::Layer,
    },
}

impl Transport {
    /// Whether this transport negotiated post-quantum key exchange (`pq-kem`).
    pub(crate) fn is_pq(&self) -> bool {
        matches!(self, Transport::HybridPq { .. })
    }

    /// Encrypts `plain` into `out` and returns the sealed frame length.
    /// Notes: `HybridPq` encrypts into `pq`'s reusable scratch buffer before
    /// Noise seals it into `out`, avoiding per-frame allocations.
    pub(crate) fn write_message(&mut self, plain: &[u8], out: &mut [u8]) -> Result<usize, Failure> {
        match self {
            Transport::Classical(noise) => Ok(noise.write_message(plain, out)?),
            Transport::HybridPq { noise, pq } => {
                let inner = pq.encrypt(plain).map_err(|_| Failure::Broken)?;
                Ok(noise.write_message(inner, out)?)
            }
        }
    }

    /// Decrypts a received frame into `out` and returns the plaintext length.
    pub(crate) fn read_message(&mut self, frame: &[u8], out: &mut [u8]) -> Result<usize, Failure> {
        match self {
            Transport::Classical(noise) => Ok(noise.read_message(frame, out)?),
            Transport::HybridPq { noise, pq } => {
                let n = noise.read_message(frame, out)?;
                pq.decrypt_in_place(out, n).map_err(|_| Failure::Broken)
            }
        }
    }
}

/// An encrypted channel over a stream, after the handshake.
struct Channel<S> {
    stream: S,
    noise: Transport,
    buf: Vec<u8>,
}

impl<S: AsyncRead + AsyncWrite + Unpin> Channel<S> {
    async fn send<T: Serialize>(&mut self, msg: &T) -> Result<(), Failure> {
        let plain = serde_json::to_vec(msg).map_err(|_| Failure::Broken)?;
        if plain.len() > MAX_PLAINTEXT {
            return Err(Failure::Broken);
        }
        let n = self.noise.write_message(&plain, &mut self.buf)?;
        // A peer that left may never let the flush finish.
        step(write_frame(&mut self.stream, &self.buf[..n])).await
    }

    /// Lets what was written reach the peer before the connection closes:
    /// EasyTier's data plane drops what it has not sent when its socket is
    /// dropped, and frames are never flushed as they are written. Waits
    /// until the peer closed its end (it does once it read a refusal), or
    /// REFUSAL_WAIT passed.
    async fn linger(&mut self) {
        let _ = tokio::time::timeout(REFUSAL_WAIT, async {
            let _ = self.stream.flush().await;
            let mut sink = [0u8; 512];
            while matches!(self.stream.read(&mut sink).await, Ok(1..)) {}
        })
        .await;
    }

    async fn recv<T: DeserializeOwned>(&mut self) -> Result<T, Failure> {
        let frame = read_frame(&mut self.stream).await?;
        let n = self.noise.read_message(&frame, &mut self.buf)?;
        serde_json::from_slice(&self.buf[..n]).map_err(|_| Failure::Broken)
    }
}

pub(crate) async fn read_frame<R: AsyncRead + Unpin>(r: &mut R) -> Result<Vec<u8>, Failure> {
    let len = r.read_u16().await? as usize;
    let mut frame = vec![0; len];
    r.read_exact(&mut frame).await?;
    Ok(frame)
}

/// Writes one frame: its length and its bytes in a single write, so they
/// leave together.
/// Notes: copies the frame once; a running session's writer seals in place
/// instead (`write_sealed`).
pub(crate) async fn write_frame<W: AsyncWrite + Unpin>(
    w: &mut W,
    frame: &[u8],
) -> Result<(), Failure> {
    let len = u16::try_from(frame.len()).map_err(|_| Failure::Broken)?;
    let mut whole = Vec::with_capacity(2 + frame.len());
    whole.extend_from_slice(&len.to_be_bytes());
    whole.extend_from_slice(frame);
    w.write_all(&whole).await?;
    // No flush: EasyTier's TCP flush waits until the peer acknowledged
    // everything sent, which would allow one message per round trip. The
    // bytes leave as soon as they are written.
    Ok(())
}

/// Writes one frame whose `n` bytes were sealed at `buf[2..]`, its length
/// put in front, in a single write and with no copy.
async fn write_sealed<W: AsyncWrite + Unpin>(
    w: &mut W,
    buf: &mut [u8],
    n: usize,
) -> Result<(), Failure> {
    let len = u16::try_from(n).map_err(|_| Failure::Broken)?;
    buf[..2].copy_from_slice(&len.to_be_bytes());
    w.write_all(&buf[..2 + n]).await?;
    Ok(())
}

async fn step<T>(f: impl Future<Output = Result<T, Failure>>) -> Result<T, Failure> {
    tokio::time::timeout(STEP_TIMEOUT, f)
        .await
        .unwrap_or(Err(Failure::Broken))
}

fn noise(initiator: bool) -> Result<(snow::HandshakeState, Vec<u8>), Failure> {
    let params: snow::params::NoiseParams = PATTERN.parse()?;
    let builder = snow::Builder::new(params);
    let keys = builder.generate_keypair()?;
    let builder = builder
        .local_private_key(&keys.private)?
        .prologue(PROLOGUE)?;
    let hs = if initiator {
        builder.build_initiator()?
    } else {
        builder.build_responder()?
    };
    Ok((hs, keys.public))
}

/// Signs this device's Noise static key with its device key.
fn sign_static(identity: &Identity, noise_static: &[u8]) -> String {
    STANDARD.encode(identity.sign(&[STATIC_TAG, noise_static].concat()))
}

/// Checks that `device_key` signed the peer's Noise static key.
/// Returns: the device key's bytes.
fn verify_static(
    device_key: &str,
    signature: &str,
    noise_static: Option<&[u8]>,
) -> Result<[u8; 32], Failure> {
    let key: [u8; 32] = STANDARD
        .decode(device_key)
        .ok()
        .and_then(|k| k.try_into().ok())
        .ok_or(Failure::Broken)?;
    let sig: [u8; 64] = STANDARD
        .decode(signature)
        .ok()
        .and_then(|s| s.try_into().ok())
        .ok_or(Failure::Broken)?;
    let noise_static = noise_static.ok_or(Failure::Broken)?;
    if !identity::verify(&key, &[STATIC_TAG, noise_static].concat(), &sig) {
        return Err(Failure::Broken);
    }
    Ok(key)
}

/// Builds the transcript signed by a device's ML-DSA-65 identity key: domain
/// tag, Noise static key, Ed25519 public key and the peer's ML-KEM-1024
/// material (`ek` on the host, `ct` on the controller, or empty).
fn pq_static_message(noise_static: &[u8], ed_pub: &[u8; 32], kem: &[u8]) -> Vec<u8> {
    let mut msg = Vec::with_capacity(PQ_STATIC_TAG.len() + noise_static.len() + 32 + kem.len());
    msg.extend_from_slice(PQ_STATIC_TAG);
    msg.extend_from_slice(noise_static);
    msg.extend_from_slice(ed_pub);
    msg.extend_from_slice(kem);
    msg
}

/// Signs this device's Noise static key, Ed25519 public key and ML-KEM-1024
/// material with its ML-DSA-65 device key.
fn sign_pq_static(identity: &Identity, noise_static: &[u8], kem: &[u8]) -> String {
    let ed_pub = identity.public_key();
    let msg = pq_static_message(noise_static, &ed_pub, kem);
    STANDARD.encode(identity.pq_sign(&msg))
}

/// Verifies optional ML-DSA-65 device identity fields in a hello.
/// Returns: `Ok(Some((pq_key_b64, pq_pk_bytes)))` when both fields are present
/// and valid, `Ok(None)` when both are absent, or `Err(Failure::Broken)` on
/// partial or invalid data.
fn verify_pq_static(
    pq_device_key: Option<&str>,
    pq_signature: Option<&str>,
    noise_static: Option<&[u8]>,
    ed_pub: &[u8; 32],
    kem: &[u8],
) -> Result<Option<(String, Vec<u8>)>, Failure> {
    match (pq_device_key, pq_signature) {
        (None, None) => Ok(None),
        (Some(key_b64), Some(sig_b64)) => {
            let pk = STANDARD.decode(key_b64).map_err(|_| Failure::Broken)?;
            if !crate::pq::valid_dsa65_public(&pk) {
                return Err(Failure::Broken);
            }
            let sig = STANDARD.decode(sig_b64).map_err(|_| Failure::Broken)?;
            let noise_static = noise_static.ok_or(Failure::Broken)?;
            let msg = pq_static_message(noise_static, ed_pub, kem);
            if !crate::pq::verify_dsa65(&pk, &msg, &sig) {
                return Err(Failure::Broken);
            }
            Ok(Some((key_b64.to_owned(), pk)))
        }
        _ => Err(Failure::Broken),
    }
}

/// Builds the domain-separated transcript binding a peer's 8-byte `mygo_node_id`
/// to its ephemeral Noise static key, Ed25519 device key, and ML-KEM material.
fn node_id_message(
    tag: &[u8],
    noise_static: &[u8],
    ed_pub: &[u8; 32],
    kem: &[u8],
    node_id_bytes: &[u8; identity::NODE_ID_BYTES],
) -> Vec<u8> {
    let mut msg = Vec::with_capacity(
        tag.len() + noise_static.len() + 32 + kem.len() + identity::NODE_ID_BYTES,
    );
    msg.extend_from_slice(tag);
    msg.extend_from_slice(noise_static);
    msg.extend_from_slice(ed_pub);
    msg.extend_from_slice(kem);
    msg.extend_from_slice(node_id_bytes);
    msg
}

/// Signs this device's optional unified `mygo_node_id` under Ed25519 and
/// (when `include_pq` is true) ML-DSA-65, bound to the current handshake.
/// Returns: `(mygo_node_id, mygo_node_id_sig, mygo_node_id_pq_sig)`.
fn sign_node_id(
    identity: &Identity,
    noise_static: &[u8],
    kem: &[u8],
    include_pq: bool,
) -> (Option<String>, Option<String>, Option<String>) {
    let Some(nid) = identity.node_id() else {
        return (None, None, None);
    };
    let Some(bytes) = identity::node_id_bytes(&nid) else {
        return (None, None, None);
    };
    let ed_pub = identity.public_key();
    let ed_msg = node_id_message(NODE_ID_ED_TAG, noise_static, &ed_pub, kem, &bytes);
    let ed_sig = STANDARD.encode(identity.sign(&ed_msg));
    let pq_sig = include_pq.then(|| {
        let pq_msg = node_id_message(NODE_ID_PQ_TAG, noise_static, &ed_pub, kem, &bytes);
        STANDARD.encode(identity.pq_sign(&pq_msg))
    });
    (Some(nid), Some(ed_sig), pq_sig)
}

/// Verifies optional `mygo_node_id` fields in a hello under both Ed25519 and
/// (whenever `pq_pk` is present) ML-DSA-65 static signatures.
/// Returns: `Ok(Some(canonical_16hex))` when valid, `Ok(None)` when absent, or
/// `Err(Failure::Broken)` on any partial, malformed, or tampered fields.
fn verify_node_id(
    mygo_node_id: Option<&str>,
    mygo_node_id_sig: Option<&str>,
    mygo_node_id_pq_sig: Option<&str>,
    noise_static: Option<&[u8]>,
    ed_pub: &[u8; 32],
    pq_pk: Option<&[u8]>,
    kem: &[u8],
) -> Result<Option<String>, Failure> {
    match (mygo_node_id, mygo_node_id_sig, mygo_node_id_pq_sig) {
        (None, None, None) => Ok(None),
        (Some(nid), Some(ed_sig_b64), pq_sig_opt) => {
            let bytes = identity::node_id_bytes(nid).ok_or(Failure::Broken)?;
            let noise_static = noise_static.ok_or(Failure::Broken)?;
            let ed_sig: [u8; 64] = STANDARD
                .decode(ed_sig_b64)
                .ok()
                .and_then(|s| s.try_into().ok())
                .ok_or(Failure::Broken)?;
            let ed_msg = node_id_message(NODE_ID_ED_TAG, noise_static, ed_pub, kem, &bytes);
            if !identity::verify(ed_pub, &ed_msg, &ed_sig) {
                return Err(Failure::Broken);
            }
            match (pq_pk, pq_sig_opt) {
                (Some(pk), Some(pq_sig_b64)) => {
                    let pq_sig = STANDARD.decode(pq_sig_b64).map_err(|_| Failure::Broken)?;
                    let pq_msg = node_id_message(NODE_ID_PQ_TAG, noise_static, ed_pub, kem, &bytes);
                    if !crate::pq::verify_dsa65(pk, &pq_msg, &pq_sig) {
                        return Err(Failure::Broken);
                    }
                }
                (None, None) => {}
                // Either PQ key was present without a PQ NodeID signature
                // (stripping/tamper) or a stray PQ signature arrived without a PQ key.
                _ => return Err(Failure::Broken),
            }
            Ok(Some(nid.to_owned()))
        }
        _ => Err(Failure::Broken),
    }
}

/// Decodes a `HostHello`'s optional ML-KEM-1024 encapsulation key.
/// Returns: `Ok(Some(ek))` when `alg == "ml-kem-1024"` and `ek` has the exact
/// length, `Ok(None)` when absent or an unknown algorithm, or `Err(Broken)`
/// when `ml-kem-1024` carries malformed bytes.
fn decode_kem_offer(offer: Option<&PqKemHello>) -> Result<Option<Vec<u8>>, Failure> {
    let Some(offer) = offer else {
        return Ok(None);
    };
    if offer.alg != crate::pq::KEM_ALG {
        return Ok(None);
    }
    let ek = STANDARD.decode(&offer.ek).map_err(|_| Failure::Broken)?;
    if ek.len() != crate::pq::KEM1024_EK_LEN {
        return Err(Failure::Broken);
    }
    Ok(Some(ek))
}

/// Serves one incoming TCP (or duplex test) connection as the host.
/// Side effects: registers the session, may ask the host's user, records the
/// controller as trusted when accepted, counts failed logins.
pub async fn serve<S: AsyncRead + AsyncWrite + Unpin + Send + 'static>(
    ctx: Arc<Ctx>,
    stream: S,
    from: Source,
) {
    serve_link(ctx, crate::transport::SessionLink::tcp(stream), from).await;
}

/// Serves one incoming connection (QUIC, KCP-Turbo, or TCP) as the host.
/// Side effects: registers the session, may ask the host's user, records the
/// controller as trusted when accepted, counts failed logins.
pub async fn serve_link(ctx: Arc<Ctx>, link: crate::transport::SessionLink, from: Source) {
    let crate::transport::SessionLink {
        kind: transport_kind,
        control: mut stream,
        media: media_handle,
    } = link;
    // Counted until the login ends; a flood of connections is dropped.
    let Some(incoming) = enter(&ctx) else {
        return;
    };
    let (hs, my_static) = match noise(false) {
        Ok(v) => v,
        Err(_) => return,
    };
    let mut buf = vec![0u8; MAX_FRAME];
    let result = async {
        let mut hs = hs;
        // 1: -> e
        let frame = step(read_frame(&mut stream)).await?;
        hs.read_message(&frame, &mut buf)?;
        // 2: <- e, ee, s, es + host_hello (with ephemeral ML-KEM-1024 + ML-DSA-65 binding)
        let kem = crate::pq::EphemeralKem::generate();
        let kem_ek = kem.ek_bytes().to_vec();
        let (mygo_node_id, mygo_node_id_sig, mygo_node_id_pq_sig) =
            sign_node_id(&ctx.identity, &my_static, &kem_ek, true);
        let hello = HostHello {
            protocol: PROTOCOL,
            version: ctx.version.clone(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(ctx.identity.public_key()),
            signature: sign_static(&ctx.identity, &my_static),
            features: our_features(),
            name: ctx.about.lock().ok().and_then(|l| l.published()),
            pq_kem: Some(PqKemHello {
                alg: crate::pq::KEM_ALG.into(),
                ek: STANDARD.encode(&kem_ek),
            }),
            pq_device_key: Some(STANDARD.encode(ctx.identity.pq_public_key())),
            pq_signature: Some(sign_pq_static(&ctx.identity, &my_static, &kem_ek)),
            mygo_node_id,
            mygo_node_id_sig,
            mygo_node_id_pq_sig,
        };
        let payload = serde_json::to_vec(&hello).map_err(|_| Failure::Broken)?;
        let n = hs.write_message(&payload, &mut buf)?;
        step(write_frame(&mut stream, &buf[..n])).await?;
        // What a key login signs: the handshake as it stands after frame 2,
        // which the controller reads right after reading it.
        let h2 = hs.get_handshake_hash().to_vec();
        // 3: -> s, se + client_hello (sealed under ML-KEM-1024 when controller supports pq-kem)
        let frame = step(read_frame(&mut stream)).await?;
        let n = hs.read_message(&frame, &mut buf)?;
        let env: ClientEnvelope = serde_json::from_slice(&buf[..n]).map_err(|_| Failure::Broken)?;
        if !speaks(env.protocol) {
            return Err(Failure::Incompatible);
        }
        let h3 = hs.get_handshake_hash().to_vec();
        let remote_static = hs.get_remote_static().map(<[u8]>::to_vec);
        let (client, transport, context, kem_ct, kem_ss) = match (env.pq_kem, env.pq_sealed) {
            (Some(reply), Some(sealed_b64)) => {
                if reply.alg != crate::pq::KEM_ALG {
                    return Err(Failure::Broken);
                }
                let ct = STANDARD.decode(&reply.ct).map_err(|_| Failure::Broken)?;
                let sealed = STANDARD.decode(&sealed_b64).map_err(|_| Failure::Broken)?;
                let ss = kem.decapsulate(&ct).map_err(|_| Failure::Broken)?;
                let inner = crate::pq::open_client_hello(&h2, &ss, &ct, &sealed)
                    .map_err(|_| Failure::Broken)?;
                let client: ClientHello =
                    serde_json::from_slice(&inner).map_err(|_| Failure::Broken)?;
                if !speaks(client.protocol) {
                    return Err(Failure::Incompatible);
                }
                let context = crate::pq::opaque_context(&h3, &ss);
                let transport = Transport::HybridPq {
                    noise: hs.into_transport_mode()?,
                    pq: crate::pq::Layer::new(false, &h3, &ss),
                };
                (client, transport, context, ct, Some(ss))
            }
            (None, None) => {
                drop(kem);
                let client: ClientHello =
                    serde_json::from_slice(&buf[..n]).map_err(|_| Failure::Broken)?;
                let transport = Transport::Classical(hs.into_transport_mode()?);
                (client, transport, h3.clone(), Vec::new(), None)
            }
            _ => return Err(Failure::Broken),
        };
        let client_key = verify_static(
            &client.device_key,
            &client.signature,
            remote_static.as_deref(),
        )?;
        let client_pq = verify_pq_static(
            client.pq_device_key.as_deref(),
            client.pq_signature.as_deref(),
            remote_static.as_deref(),
            &client_key,
            &kem_ct,
        )?;
        let client_pq_key = client_pq.as_ref().map(|(b64, _)| b64.clone());
        let client_pq_pk = client_pq.as_ref().map(|(_, pk)| pk.as_slice());
        let client_node_id = verify_node_id(
            client.mygo_node_id.as_deref(),
            client.mygo_node_id_sig.as_deref(),
            client.mygo_node_id_pq_sig.as_deref(),
            remote_static.as_deref(),
            &client_key,
            client_pq_pk,
            &kem_ct,
        )?;
        let channel = Channel {
            stream,
            noise: transport,
            buf,
        };
        Ok::<_, Failure>((
            channel,
            client,
            client_key,
            client_pq_key,
            client_node_id,
            context,
            h2,
            h3,
            kem_ss,
        ))
    }
    .await;
    let Ok((mut ch, client, client_key, client_pq_key, client_node_id, context, h2, h3, kem_ss)) =
        result
    else {
        return;
    };
    let client_legacy_id = identity::device_id(&client_key);
    let display_id = client_node_id
        .clone()
        .unwrap_or_else(|| client_legacy_id.clone());
    let client_key_b64 = STANDARD.encode(client_key);
    let (id, stop) = ctx.sessions.open(Role::Host, &display_id);
    let cut = ctx.sessions.cut(id);
    let kind = match (client.tunnel, client.watch, client.nanokvm) {
        (Some(s), _, _) => Kind::Tunnel(s),
        (None, true, _) => Kind::Watch,
        (None, false, true) => Kind::Nanokvm,
        (None, false, false) => Kind::Desktop,
    };
    ctx.sessions.update(id, |e| {
        e.kind = kind;
        e.peer_key = client_key_b64;
        e.network = from.network;
        e.peer_version = client.version.clone();
        e.features = Peer {
            features: client.features.clone(),
        };
        e.pq = ch.noise.is_pq();
        e.pq_identity = client_pq_key.is_some();
    });
    let peer_supports_media = match transport_kind {
        crate::transport::TransportKind::Quic => {
            client.features.iter().any(|f| f == feature::QUIC_V1)
        }
        crate::transport::TransportKind::Kcp => {
            client.features.iter().any(|f| f == feature::KCP_V1)
        }
        crate::transport::TransportKind::Tcp => false,
    };
    let want_media_key = media_handle.is_some()
        && peer_supports_media
        && matches!(kind, Kind::Desktop | Kind::Nanokvm);
    let login = host_login(
        &ctx,
        &mut ch,
        &client,
        &client_key,
        client_pq_key.as_deref(),
        &display_id,
        client_node_id
            .is_some()
            .then_some(client_legacy_id.as_str()),
        Handshake {
            context: &context,
            h2: &h2,
        },
        from,
        id,
        kind,
        want_media_key,
    )
    .await;
    drop(incoming);
    match login {
        // A tunnel carries the service's bytes until either side ends; the
        // host stays awake meanwhile.
        // A resumed tunnel's connection goes to the session that carries it
        // on; this one ends unseen.
        Ok(Admitted {
            resumes: Some(old), ..
        }) => {
            let Channel { stream, noise, .. } = ch;
            if !crate::tunnel::hand_over(old, (Box::new(stream), noise)) {
                log::info!("host session: a resumed tunnel found its session gone");
            }
            ctx.sessions.forget(id);
        }
        Ok(Admitted {
            granted,
            peer,
            service: Some(service),
            ..
        }) => {
            #[cfg(target_os = "macos")]
            let is_vnc = granted.contains(&Permission::UseVnc);
            ctx.sessions.update(id, |e| {
                e.peer = peer;
                e.state = State::Connected;
                e.granted = granted;
            });
            let _awake = crate::power::keep_awake();
            #[cfg(target_os = "macos")]
            let (apple_rfb, udp_addrs) = if is_vnc {
                let lo = std::net::IpAddr::from(std::net::Ipv4Addr::LOCALHOST);
                let client_ip = service.local_addr().map(|a| a.ip()).unwrap_or(lo);
                let server_ip = service.peer_addr().map(|a| a.ip()).unwrap_or(lo);
                (
                    Some(Arc::new(AtomicBool::new(false))),
                    Some((client_ip, server_ip)),
                )
            } else {
                (None, None)
            };
            #[cfg(not(target_os = "macos"))]
            let apple_rfb: Option<Arc<AtomicBool>> = None;
            let (from_service, to_service, reading) =
                crate::tunnel::bridge(service, apple_rfb.clone());
            let mut wire = crate::tunnel::Wire::new(from_service, to_service);
            // Local UDP relay is strictly limited to macOS `use-vnc` tunnels
            // after Apple Screen Sharing's `RFB 003.889` greeting and process
            // ownership verification; non-macOS hosts never open UDP relays.
            #[cfg(target_os = "macos")]
            let udp_task =
                if let (Some((client_ip, server_ip)), Some(rfb_flag)) = (udp_addrs, apple_rfb) {
                    let (udp_in, udp_out, task) =
                        crate::tunnel::bridge_vnc_udp_verified(client_ip, server_ip, rfb_flag);
                    wire.attach_udp(udp_in, udp_out);
                    Some(task)
                } else {
                    None
                };
            #[cfg(not(target_os = "macos"))]
            let udp_task: Option<tokio::task::JoinHandle<()>> = None;
            // With `move` the tunnel outlives its connection: it waits for
            // the controller to resume it, the service connection open.
            let resumable = client.features.iter().any(|f| f == feature::MOVE);
            let mut taken = resumable.then(|| crate::tunnel::wait_for(id));
            let cut = ctx.sessions.cut(id);
            let Channel { stream, noise, .. } = ch;
            let mut conn: crate::tunnel::Taken = (Box::new(stream), noise);
            let failure = loop {
                let how = crate::tunnel::Relay {
                    stop: &stop,
                    cut: Some(&cut),
                    resumable,
                    watches: false,
                };
                let Err(f) = crate::tunnel::relay(conn.0, conn.1, how, &mut wire).await else {
                    break None;
                };
                let Some(rx) = taken.as_mut() else {
                    break Some(f);
                };
                let next = tokio::select! {
                    _ = stop.notified() => None,
                    n = tokio::time::timeout(crate::tunnel::RESUME_WAIT, rx.recv()) => n.ok().flatten(),
                };
                let Some(next) = next else {
                    break Some(f);
                };
                // The cut that brought this connection is spent.
                let _ = tokio::time::timeout(Duration::ZERO, cut.notified()).await;
                conn = next;
            };
            if resumable {
                crate::tunnel::done(id);
                // Nothing resumes it any more.
                ctx.access.drop_resumes(id);
            }
            reading.abort();
            if let Some(task) = udp_task {
                task.abort();
            }
            ctx.sessions.end(id, failure);
        }
        // A watcher gets the host's status until either side ends; it
        // holds no capture and no awake request, and is never listed.
        Ok(Admitted { granted, peer, .. }) if kind == Kind::Watch => {
            let since = std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map_or(0, |d| d.as_secs());
            ctx.sessions.update(id, |e| {
                e.peer = peer;
                e.state = State::Connected;
                e.granted = granted;
                e.since = since;
            });
            let Channel { stream, noise, .. } = ch;
            let failure = crate::watch::host(stream, noise, &stop, &ctx.access)
                .await
                .err();
            ctx.sessions.end(id, failure);
            ctx.sessions.forget(id);
        }
        Ok(admitted) => {
            let Admitted {
                granted,
                peer,
                media_key,
                ..
            } = admitted;
            ctx.sessions.update(id, |e| e.peer = peer);
            // A NanoKVM session sees and operates the computer wired to the
            // host, and nothing of the host's own.
            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
            let kvm = admitted.kvm;
            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
            let wired = kvm.is_some();
            #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
            let wired = false;
            let video = granted.contains(&Permission::ViewScreen) || wired;
            let input = granted.contains(&Permission::ControlInput) || wired;
            let sound = granted.contains(&Permission::HearSound) && !wired;
            let clipboard = if wired { None } else { shared(&ctx, &granted) };
            ctx.sessions.update(id, |e| {
                e.state = State::Connected;
                e.granted = granted;
            });
            let active_media = match (media_handle, media_key) {
                (Some(handle), Some(mk)) => match handle.activate(true).await {
                    Ok(opened) => Some(ActiveMedia {
                        opened,
                        keys: crate::transport::ChannelKeys::derive(
                            true,
                            &mk,
                            &h3,
                            kem_ss.as_deref(),
                        ),
                    }),
                    Err(e) => {
                        log::info!(
                            "host session: auxiliary media channel skipped ({e}); continuing on control stream"
                        );
                        None
                    }
                },
                _ => None,
            };
            let failure = tokio::select! {
                r = run_with_media(
                    ch,
                    &stop,
                    Side::Host {
                        video,
                        sound,
                        input,
                        access: ctx.access.clone(),
                        says_no_picture: client.features.iter().any(|f| f == feature::RECOVERY),
                        compact_ctrl: client.features.iter().any(|f| f == feature::COMPACT_CTRL),
                        path: Some(from),
                        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                        kvm,
                    },
                    clipboard,
                    transport_kind,
                    active_media,
                ) => r.err(),
                // A resumed connection took this session's place: its
                // connection is gone, so it ends at once, with no goodbye,
                // letting go of its capture and encoder.
                () = cut.notified() => None,
            };
            end_host(&ctx, id, failure);
        }
        Err(f) => {
            // A refusal reaches the controller before the connection closes.
            if matches!(
                f,
                Failure::Refused(_) | Failure::PqRequired | Failure::KeyChanged
            ) {
                ch.linger().await;
            }
            end_host(&ctx, id, Some(f));
            if kind.hidden() {
                ctx.sessions.forget(id);
            }
        }
    }
}

/// Ends a host session and settles its resume tokens: a dropped connection
/// may be resumed for RESUME_WINDOW from now; any other end (a goodbye,
/// the host's user or a revocation closing it, a resume superseding it)
/// leaves nothing to resume.
fn end_host(ctx: &Ctx, id: u64, failure: Option<Failure>) {
    if failure == Some(Failure::Broken) && !ctx.sessions.closing(id) {
        ctx.access.resume_dropped(id);
    } else {
        ctx.access.drop_resumes(id);
    }
    ctx.sessions.end(id, failure);
}

/// What a login binds to: the handshake hash after the last handshake
/// frame (OPAQUE's context) and after frame 2 (what a key login signs).
struct Handshake<'a> {
    context: &'a [u8],
    h2: &'a [u8],
}

/// What a controller proved before the host decides.
enum Proven {
    /// A password of this slot.
    Password(Slot),
    /// An authorized sign-in key.
    Key(crate::keys::Authorized),
}

/// A controller the host let in.
struct Admitted {
    granted: Vec<Permission>,
    /// What it said about itself.
    peer: About,
    /// A tunnel's connection to the host's own service.
    service: Option<tokio::net::TcpStream>,
    /// A tunnel resumed: the host session that carries it on, which takes
    /// this connection (`tunnel::hand_over`).
    resumes: Option<u64>,
    /// A NanoKVM session's devices, its serial port open.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    kvm: Option<Wired>,
    /// Fresh 32-byte session media key delivered inside the encrypted verdict
    /// when a multi-channel QUIC/KCP link is in use.
    media_key: Option<zeroize::Zeroizing<[u8; 32]>>,
}

/// Generates a fresh 32-byte CSPRNG media key when `want` is true.
fn generate_media_key(want: bool) -> Option<(zeroize::Zeroizing<[u8; 32]>, String)> {
    if !want {
        return None;
    }
    let mut raw = zeroize::Zeroizing::new([0u8; 32]);
    getrandom::fill(raw.as_mut()).ok()?;
    let b64 = STANDARD.encode(*raw);
    Some((raw, b64))
}

/// The host's side of login and confirmation.
/// Returns: the controller as admitted, after telling it.
/// Notes: a correct password or an authorized key admits at once within
/// the host's password grants (or an unattended grant); anything more, and
/// a controller that asks without a password, waits for the host's user. A
/// tunnel asks for its service's permission alone, is admitted like any
/// permission, and only once its service answers; it is never resumed.
#[allow(clippy::too_many_arguments)]
async fn host_login<S: AsyncRead + AsyncWrite + Unpin>(
    ctx: &Ctx,
    ch: &mut Channel<S>,
    client: &ClientHello,
    client_key: &[u8; 32],
    client_pq_key: Option<&str>,
    display_id: &str,
    legacy_id: Option<&str>,
    hs: Handshake<'_>,
    from: Source,
    id: u64,
    kind: Kind,
    want_media_key: bool,
) -> Result<Admitted, Failure> {
    let key_b64 = STANDARD.encode(client_key);
    let trusted = ctx.access.trusted();
    let pinned = trusted.contains_key(&key_b64);
    let refuse = |reason| Verdict {
        accepted: false,
        granted: Vec::new(),
        reason: Some(reason),
        resume: None,
        about: None,
        via: None,
        key: None,
        media_key: None,
        direct_endpoints: None,
    };
    if ctx.access.require_pq() && (!ch.noise.is_pq() || client_pq_key.is_none()) {
        let _ = ch.send(&refuse(Refusal::Denied)).await;
        return Err(Failure::PqRequired);
    }
    if let Some(pinned_pq) = trusted.get(&key_b64).and_then(|t| t.pq_key.as_deref())
        && client_pq_key != Some(pinned_pq)
    {
        let _ = ch.send(&refuse(Refusal::Denied)).await;
        return Err(Failure::KeyChanged);
    }
    if let Err(reason) = ctx.access.admit(from, &key_b64, pinned) {
        let _ = ch.send(&refuse(reason)).await;
        return Err(Failure::Refused(reason));
    }
    if ctx.access.serve() == Serve::None {
        let _ = ch.send(&refuse(Refusal::Absent)).await;
        return Err(Failure::Refused(Refusal::Absent));
    }
    // Resuming a dropped session: same key, PQ key, session kind/service and
    // still-valid grant origin, no new login. The session it resumes ends now
    // if this host has not noticed the drop yet: it would hold its capture and
    // the hardware encoder until its idle limit. A resume takes that session's
    // place, so it is never busy. A session this host is closing is not
    // resumed. A tunnel resumes into the session that carries it, which waits
    // for the connection (`tunnel::hand_over`); its next token is that
    // session's too.
    let resume_kind = match kind {
        Kind::Desktop => Some(crate::access::ResumeKind::Desktop),
        Kind::Tunnel(s) => Some(crate::access::ResumeKind::Tunnel(s)),
        Kind::Watch | Kind::Nanokvm => None,
    };
    let tunnel = matches!(kind, Kind::Tunnel(_));
    if let (Some(token), Some(rkind)) = (&client.resume, resume_kind)
        && let Some((granted, old, origin)) =
            ctx.access
                .take_resume(token, &key_b64, client_pq_key, rkind)
        && !ctx.sessions.closing(old)
        // A tunnel resumes only into its session while that still waits.
        && (!tunnel || crate::tunnel::waiting(old))
    {
        ctx.sessions.supersede(old, client.moves);
        let resume = ctx.access.issue_resume(
            &key_b64,
            client_pq_key,
            rkind,
            &granted,
            origin,
            if tunnel { old } else { id },
        );
        let (media_key, media_key_b64) = match generate_media_key(want_media_key) {
            Some((k, s)) => (Some(k), Some(s)),
            None => (None, None),
        };
        step(ch.send(&Verdict {
            accepted: true,
            granted: granted.clone(),
            reason: None,
            resume,
            about: Some(ctx.about()),
            via: Some(Via::Resume),
            key: None,
            media_key: media_key_b64,
            direct_endpoints: Some(ctx.access.advertised_direct_endpoints()),
        }))
        .await?;
        // A resumed controller sent no description: the last one stands.
        let peer = ctx
            .access
            .trusted()
            .remove(&key_b64)
            .map(|t| t.about)
            .unwrap_or_default();
        return Ok(Admitted {
            granted,
            peer,
            service: None,
            resumes: tunnel.then_some(old),
            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
            kvm: None,
            media_key,
        });
    }
    let busy = match kind {
        Kind::Desktop => ctx.sessions.connected_hosts() >= MAX_HOST_SESSIONS,
        Kind::Tunnel(_) => {
            ctx.sessions.connected(|k| matches!(k, Kind::Tunnel(_))) >= crate::tunnel::MAX_TUNNELS
        }
        Kind::Watch => ctx.sessions.connected(|k| k == Kind::Watch) >= crate::watch::MAX_WATCHERS,
        // One NanoKVM session at a time: its serial port is exclusive.
        Kind::Nanokvm => !ctx.sessions.host_kvm().is_empty() || ctx.sessions.local_kvm(),
    };
    if busy {
        let _ = ch.send(&refuse(Refusal::Busy)).await;
        return Err(Failure::Refused(Refusal::Busy));
    }
    // A NanoKVM the host's user does not offer is down, before anyone is
    // asked.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let offered_kvm = ctx.access.nanokvm().offered();
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let offered_kvm = false;
    if kind == Kind::Nanokvm && !offered_kvm {
        let _ = ch.send(&refuse(Refusal::ServiceDown)).await;
        return Err(Failure::Refused(Refusal::ServiceDown));
    }
    let host_key = ctx.identity.public_key();
    // A sign-in key admits before any password; an authorized key whose
    // proof fails is a failed login, keys this host does not know are
    // ignored.
    let by_key = match crate::keys::verify(
        ctx.access.secrets(),
        &client.keys,
        hs.h2,
        &host_key,
        client_key,
    ) {
        crate::keys::Verified::Key(k) => Some(k),
        crate::keys::Verified::None => None,
        crate::keys::Verified::Bad => {
            ctx.access.failed(from, &key_b64);
            let _ = ch.send(&refuse(Refusal::Password)).await;
            return Err(Failure::Refused(Refusal::Password));
        }
    };
    // Snapshot password generations before checking credentials so any
    // concurrent rotation immediately invalidates issued resume tokens.
    let temp_gen = ctx.access.temp_password_gen();
    let perm_gen = ctx.access.perm_password_gen();
    // What the controller proved (None when it only asks), and its
    // description: with a key or without a password it came in the hello.
    let (proven, about) = match (by_key, &client.requests) {
        (Some(k), _) => (Some(Proven::Key(k)), client.about.clone()),
        (None, Some(requests)) => {
            let (responses, half) = ctx
                .access
                .slots
                .lock()
                .map_err(|_| Failure::Broken)?
                .respond(requests, &host_key, hs.context)
                .map_err(|_| Failure::Broken)?;
            // The challenge already tells the controller whether its
            // password opens a slot: once it was sent, anything but a slot
            // opened is a failed login, a connection that breaks or a step
            // that runs out too (regression: those returned uncounted, so
            // guesses went around every limit). A challenge that could not
            // be sent told nothing, so it counts for nothing (regression:
            // it counted, and a flaky link got an address blocked).
            step(ch.send(&Challenge { responses })).await?;
            let login = match step(ch.recv::<Login>()).await {
                Ok(login) => login,
                Err(f) => {
                    ctx.access.failed(from, &key_b64);
                    return Err(f);
                }
            };
            let opened = match (login.slot, login.finalization) {
                (Some(slot), Some(fin)) if half.finish(slot, &fin, &host_key, hs.context) => {
                    Some(slot)
                }
                _ => None,
            };
            // A password of a kind the host does not accept counts as wrong.
            let opened = opened.filter(|s| ctx.access.password_mode().accepts(*s));
            let Some(slot) = opened else {
                ctx.access.failed(from, &key_b64);
                let _ = ch.send(&refuse(Refusal::Password)).await;
                return Err(Failure::Refused(Refusal::Password));
            };
            (Some(Proven::Password(slot)), login.about)
        }
        (None, None) => (None, client.about.clone()),
    };
    let peer = about.unwrap_or_default().clean();
    // A tunnel asks for its service's permission and a watcher for
    // `see-status`, whatever they named.
    let mut want = match kind {
        Kind::Tunnel(s) => vec![s.permission()],
        Kind::Watch => vec![Permission::SeeStatus],
        Kind::Nanokvm => vec![Permission::UseNanokvm],
        Kind::Desktop => client.want.known.clone(),
    };
    want.sort();
    want.dedup();
    // An older controller that asked only for discontinued permissions (for
    // example `run-ai-task`) sent a non-empty `want` list that has nothing
    // known left: refuse it cleanly rather than admitting an empty session
    // or asking the user.
    if kind == Kind::Desktop && client.want.had_entries && want.is_empty() {
        let _ = ch.send(&refuse(Refusal::Denied)).await;
        return Err(Failure::Refused(Refusal::Denied));
    }
    // Nobody at the computer (Background service): the permanent password
    // or a key admits while Connect without asking is on.
    let lasting = matches!(
        proven,
        Some(Proven::Password(Slot::Permanent) | Proven::Key(_))
    );
    let unattended = (lasting && ctx.access.serve() != Serve::All)
        .then(|| {
            ctx.access
                .unattended(&key_b64, display_id, legacy_id, &want)
        })
        .flatten();
    if unattended.is_none() && ctx.access.serve() != Serve::All {
        let _ = ch.send(&refuse(Refusal::Absent)).await;
        return Err(Failure::Refused(Refusal::Absent));
    }
    let (via, admitting_key) = match &proven {
        Some(Proven::Key(k)) => (Via::Key, crate::keys::key_b64(&k.public)),
        Some(Proven::Password(_)) => (Via::Password, None),
        None => (Via::Confirmation, None),
    };
    // A correct password or key within what the host lets it grant.
    let by_proof = (proven.is_some()
        && ctx
            .access
            .admits_by_password(&key_b64, display_id, legacy_id, &want))
    .then(|| want.clone());
    let (granted, origin) = match unattended.or(by_proof) {
        Some(granted) => {
            let origin = match &proven {
                Some(Proven::Key(k)) => crate::access::GrantOrigin::AuthorizedKey(k.id.clone()),
                Some(Proven::Password(Slot::Temporary)) => {
                    crate::access::GrantOrigin::TempPassword(temp_gen)
                }
                Some(Proven::Password(Slot::Permanent)) => {
                    crate::access::GrantOrigin::PermPassword(perm_gen)
                }
                None => crate::access::GrantOrigin::Confirmation,
            };
            (granted, origin)
        }
        // A watcher never asks the host's user.
        None if kind == Kind::Watch => {
            let _ = ch.send(&refuse(Refusal::Denied)).await;
            return Err(Failure::Refused(Refusal::Denied));
        }
        None => {
            ctx.sessions.update(id, |e| e.state = State::Confirming);
            let key_name = match &proven {
                Some(Proven::Key(k)) => Some(k.name.as_str()),
                _ => None,
            };
            let (ask_id, decision) = match ctx.access.ask(
                &key_b64,
                display_id,
                legacy_id,
                want,
                &peer,
                proven.is_some(),
                key_name,
                kind.service(),
            ) {
                Ok(v) => v,
                Err(reason) => {
                    let _ = ch.send(&refuse(reason)).await;
                    return Err(Failure::Refused(reason));
                }
            };
            let answer = match tokio::time::timeout(CONFIRM_TIMEOUT, decision).await {
                Ok(Ok(Some(granted))) => Ok(granted),
                Ok(Ok(None)) | Ok(Err(_)) => Err(Refusal::Denied),
                Err(_) => Err(Refusal::Timeout),
            };
            match answer {
                Ok(granted) => (granted, crate::access::GrantOrigin::Confirmation),
                Err(reason) => {
                    ctx.access.withdraw(ask_id);
                    // Asking without a password counts like a failed login, so
                    // requests cannot be repeated without end.
                    if proven.is_none() {
                        ctx.access.failed(from, &key_b64);
                    }
                    let _ = ch.send(&refuse(reason)).await;
                    return Err(Failure::Refused(reason));
                }
            }
        }
    };
    // A tunnel goes ahead only with its permission and once its service
    // answers.
    let service = match kind {
        Kind::Tunnel(s) => {
            if !granted.contains(&s.permission()) {
                let _ = ch.send(&refuse(Refusal::Denied)).await;
                return Err(Failure::Refused(Refusal::Denied));
            }
            match crate::tunnel::reach_service(s, ctx.access.service_ports().port(s)).await {
                Some(stream) => Some(stream),
                None => {
                    let _ = ch.send(&refuse(Refusal::ServiceDown)).await;
                    return Err(Failure::Refused(Refusal::ServiceDown));
                }
            }
        }
        Kind::Desktop | Kind::Watch | Kind::Nanokvm => None,
    };
    // A NanoKVM session goes ahead only with its permission and once its
    // serial port opens (another program may hold it).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let kvm = if kind == Kind::Nanokvm {
        if !granted.contains(&Permission::UseNanokvm) {
            let _ = ch.send(&refuse(Refusal::Denied)).await;
            return Err(Failure::Refused(Refusal::Denied));
        }
        let chosen = ctx.access.nanokvm();
        let (serial, layout) = (chosen.serial.clone(), chosen.layout);
        let opened = tokio::task::spawn_blocking(move || crate::kvm::Hid::open(&serial, layout))
            .await
            .unwrap_or_else(|e| Err(e.to_string()));
        match opened {
            Ok(hid) => Some(Wired {
                chosen,
                hid,
                local: false,
            }),
            Err(e) => {
                log::info!("host session: the NanoKVM's serial port: {e}");
                let _ = ch.send(&refuse(Refusal::ServiceDown)).await;
                return Err(Failure::Refused(Refusal::ServiceDown));
            }
        }
    } else {
        None
    };
    // A watcher leaves no trace among the trusted devices.
    if kind != Kind::Watch {
        let _ = ctx.access.trust(
            &key_b64,
            display_id,
            legacy_id,
            &granted,
            &peer,
            client_pq_key,
        );
    }
    // A desktop always gets a resume token; a tunnel when the controller
    // can carry it on (`move`).
    let resumable = kind == Kind::Desktop
        || (matches!(kind, Kind::Tunnel(_)) && client.features.iter().any(|f| f == feature::MOVE));
    let resume = resumable
        .then(|| {
            resume_kind.and_then(|rkind| {
                ctx.access
                    .issue_resume(&key_b64, client_pq_key, rkind, &granted, origin, id)
            })
        })
        .flatten();
    let (media_key, media_key_b64) = match generate_media_key(want_media_key) {
        Some((k, s)) => (Some(k), Some(s)),
        None => (None, None),
    };
    step(ch.send(&Verdict {
        accepted: true,
        granted: granted.clone(),
        reason: None,
        resume,
        about: Some(ctx.about()),
        via: Some(via),
        key: admitting_key,
        media_key: media_key_b64,
        direct_endpoints: Some(ctx.access.advertised_direct_endpoints()),
    }))
    .await?;
    Ok(Admitted {
        granted,
        peer,
        service,
        resumes: None,
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        kvm,
        media_key,
    })
}

/// A NanoKVM session's devices on the host: the ones chosen, the serial
/// port open, and whether it is this computer's own GUI's (Raw by
/// default, `local_kvm`).
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub struct Wired {
    chosen: crate::kvm::Settings,
    hid: crate::kvm::Hid,
    local: bool,
}

/// What `session.connect` answers while a controller uses this host's
/// NanoKVM and the host's user did not choose to take it over.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub const KVM_IN_USE: &str = "nanokvm-in-use";
/// How long this computer's own GUI waits for a controller it took the
/// NanoKVM from to let go of its serial port.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
const TAKE_OVER_WAIT: Duration = Duration::from_secs(3);

/// Two ends of an in-process session: a Noise handshake run in memory, the
/// initiator's channel first.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
fn local_channels() -> Result<(Channel<DuplexStream>, Channel<DuplexStream>), Failure> {
    let (mut i, _) = noise(true)?;
    let (mut r, _) = noise(false)?;
    let (mut buf, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
    let n = i.write_message(&[], &mut buf)?;
    r.read_message(&buf[..n], &mut out)?;
    let n = r.write_message(&[], &mut buf)?;
    i.read_message(&buf[..n], &mut out)?;
    let n = i.write_message(&[], &mut buf)?;
    r.read_message(&buf[..n], &mut out)?;
    let (a, b) = tokio::io::duplex(1 << 22);
    Ok((
        Channel {
            stream: a,
            noise: Transport::Classical(i.into_transport_mode()?),
            buf,
        },
        Channel {
            stream: b,
            noise: Transport::Classical(r.into_transport_mode()?),
            buf: out,
        },
    ))
}

/// Opens this computer's own NanoKVM USB for its own GUI: a controller
/// session to its own Device ID, whose host side runs in this process —
/// no network, password or permission (the local API serves only this
/// computer's user), and its devices whether or not they are offered.
/// Inputs: `take_over` ends a controller's NanoKVM session first.
/// Returns: the session's id, with the work that connects and runs it
/// (spawned by the caller), or `KVM_IN_USE` while a controller uses it and
/// `take_over` is off.
/// Side effects: the session is listed at once; it fails as
/// `service-down` when the serial port does not open within
/// TAKE_OVER_WAIT.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub fn local_kvm(
    ctx: &Arc<Ctx>,
    take_over: bool,
) -> Result<(u64, impl Future<Output = ()> + Send + 'static), String> {
    let chosen = ctx.access.nanokvm();
    if chosen.video.is_empty() || chosen.serial.is_empty() {
        return Err("choose the NanoKVM USB's capture card and serial port first".into());
    }
    let own = ctx.identity.canonical_id();
    let remote = ctx.sessions.host_kvm();
    if !remote.is_empty() && !take_over {
        return Err(KVM_IN_USE.into());
    }
    let (id, stop) = begin_as(ctx, &own, Remember::default(), Kind::Nanokvm);
    let about = ctx.about();
    ctx.sessions.update(id, |e| {
        e.features = Peer {
            features: our_features(),
        };
        e.peer = about;
        e.local = true;
        e.pq = true;
        e.pq_identity = true;
    });
    let ctx = ctx.clone();
    Ok((id, async move {
        for r in remote {
            log::info!("nanokvm: this computer's user takes it over");
            let _ = ctx.sessions.close(r);
        }
        // The serial port is free once a session taken over let go of it.
        let until = Instant::now() + TAKE_OVER_WAIT;
        let hid = loop {
            let (serial, layout) = (chosen.serial.clone(), chosen.layout);
            let opened =
                tokio::task::spawn_blocking(move || crate::kvm::Hid::open(&serial, layout))
                    .await
                    .unwrap_or_else(|e| Err(e.to_string()));
            match opened {
                Ok(hid) => break hid,
                Err(e) if Instant::now() >= until => {
                    log::info!("nanokvm: the serial port: {e}");
                    ctx.sessions
                        .end(id, Some(Failure::Refused(Refusal::ServiceDown)));
                    return;
                }
                Err(_) => tokio::time::sleep(Duration::from_millis(100)).await,
            }
        };
        let Ok((host_ch, viewer_ch)) = local_channels() else {
            ctx.sessions.end(id, Some(Failure::Broken));
            return;
        };
        let Some(viewer) = ctx.sessions.side(id, vec![Permission::UseNanokvm]) else {
            return;
        };
        let host = Side::Host {
            video: true,
            sound: false,
            input: true,
            access: ctx.access.clone(),
            says_no_picture: true,
            compact_ctrl: false,
            path: None,
            kvm: Some(Wired {
                chosen,
                hid,
                local: true,
            }),
        };
        let host_stop = Notify::new();
        let (_, viewed) = tokio::join!(run(host_ch, &host_stop, host, None), async {
            let r = run(viewer_ch, &stop, viewer, None).await;
            host_stop.notify_one();
            r
        });
        ctx.sessions.end(id, viewed.err());
    }))
}

/// How a controller's attempt over one connection ended.
pub enum Outcome {
    /// The device on this route has another key than the dialed Device ID
    /// derives (a squatter): try the next route.
    WrongDevice,
    /// The device on this route proved the dialed Device ID with another
    /// key than the one pinned for it: try the next route (the pinned host
    /// may answer there); when none does, the session fails `KeyChanged`.
    KeyChanged,
    /// Finished; the session's entry records how.
    Done,
    /// The connection dropped (or a resume attempt could not get through):
    /// dial again and resume with this token. `connected`: the session was
    /// connected over this connection before it dropped (a resume that went
    /// through starts a new resume window).
    Lost {
        token: zeroize::Zeroizing<String>,
        connected: bool,
    },
}

/// Whether a controller takes a host's accepting verdict.
/// Inputs: whether it asked without a password, whether the host's OPAQUE
/// response opened with its password, and whether the host's key was
/// pinned before (it matched, or the login stopped at KeyChanged).
/// Notes: with a password typed, the password is what authenticates a host
/// not pinned yet, so only a verdict after a response that opened counts.
/// A key login proves nothing about the host: otherwise a network member
/// whose key derives the same Device ID (about 30 bits, within reach of
/// grinding) could accept the login, be pinned and impersonate the host.
fn takes_verdict(asks: bool, host_proved: bool, pinned: bool) -> bool {
    asks || host_proved || pinned
}

/// Reports whether a peer's unauthenticated version string looks like a
/// version ("0.1.3", "1.0.0-beta.1"), so nothing else reaches the interface.
fn is_version(v: &str) -> bool {
    (1..=24).contains(&v.len())
        && v.starts_with(|c: char| c.is_ascii_digit())
        && v.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b == b'.' || b == b'-')
}

/// Connects to a host as the controller, over a TCP (or duplex test) stream.
#[cfg(test)]
#[allow(clippy::too_many_arguments)]
pub async fn connect<S: AsyncRead + AsyncWrite + Unpin + Send + 'static>(
    ctx: Arc<Ctx>,
    id: u64,
    stop: Arc<Notify>,
    stream: S,
    device_id: String,
    password: zeroize::Zeroizing<String>,
    want: Vec<Permission>,
    resume: Option<zeroize::Zeroizing<String>>,
) -> Outcome {
    connect_link(
        ctx,
        id,
        stop,
        crate::transport::SessionLink::tcp(stream),
        device_id,
        password,
        want,
        resume,
    )
    .await
}

/// Connects to a host as the controller, over a QUIC, KCP-Turbo, or TCP link.
/// Inputs: the Device ID that was dialed, the password the person typed (empty
/// asks the host's user without one), the permissions to ask for, and a resume
/// token when resuming.
/// Side effects: pins the host key on success, activates auxiliary media
/// channels when negotiated over QUIC/KCP, then keeps the session alive until
/// either side ends it; records how it ended unless it returns `Lost`.
#[allow(clippy::too_many_arguments)]
pub async fn connect_link(
    ctx: Arc<Ctx>,
    id: u64,
    stop: Arc<Notify>,
    link: crate::transport::SessionLink,
    device_id: String,
    password: zeroize::Zeroizing<String>,
    want: Vec<Permission>,
    resume: Option<zeroize::Zeroizing<String>>,
) -> Outcome {
    let crate::transport::SessionLink {
        kind: transport_kind,
        control: mut stream,
        media: media_handle,
    } = link;
    let result = async {
        let (mut hs, my_static) = noise(true)?;
        let mut buf = vec![0u8; MAX_FRAME];
        // 1: -> e
        let n = hs.write_message(&[], &mut buf)?;
        step(write_frame(&mut stream, &buf[..n])).await?;
        // 2: <- e, ee, s, es + host_hello
        let frame = step(read_frame(&mut stream)).await?;
        let n = hs.read_message(&frame, &mut buf)?;
        // What a key login signs: the handshake as it stands after frame 2.
        let h2 = hs.get_handshake_hash().to_vec();
        let host: HostHello = serde_json::from_slice(&buf[..n]).map_err(|_| Failure::Broken)?;
        if !speaks(host.protocol) {
            // Not yet authenticated: kept only when it reads as a version,
            // so the controller can say which version the host runs.
            if is_version(&host.version) {
                ctx.sessions
                    .update(id, |e| e.peer_version = host.version.clone());
            }
            return Err(Failure::Incompatible);
        }
        let host_key = verify_static(&host.device_key, &host.signature, hs.get_remote_static())?;
        let kem_ek = decode_kem_offer(host.pq_kem.as_ref())?;
        let host_pq = verify_pq_static(
            host.pq_device_key.as_deref(),
            host.pq_signature.as_deref(),
            hs.get_remote_static(),
            &host_key,
            kem_ek.as_deref().unwrap_or(&[]),
        )?;
        let host_pq_key = host_pq.as_ref().map(|(b64, _)| b64.clone());
        let host_pq_pk = host_pq.as_ref().map(|(_, pk)| pk.as_slice());
        let host_node_id = verify_node_id(
            host.mygo_node_id.as_deref(),
            host.mygo_node_id_sig.as_deref(),
            host.mygo_node_id_pq_sig.as_deref(),
            hs.get_remote_static(),
            &host_key,
            host_pq_pk,
            kem_ek.as_deref().unwrap_or(&[]),
        )?;
        let peer = Peer {
            features: host.features.clone(),
        };
        let host_legacy_id = identity::device_id(&host_key);
        if identity::is_node_id(&device_id) {
            if host_node_id.as_deref() != Some(device_id.as_str()) {
                return Err(Failure::WrongDevice);
            }
        } else if identity::is_legacy_id(&device_id) {
            if host_legacy_id != device_id {
                return Err(Failure::WrongDevice);
            }
        } else {
            return Err(Failure::WrongDevice);
        }
        let canonical_host_id = host_node_id
            .clone()
            .unwrap_or_else(|| host_legacy_id.clone());
        let host_legacy_opt = host_node_id.is_some().then_some(host_legacy_id.as_str());
        // Look up any existing pinned host record:
        // - First by canonical_host_id (or dialed device_id, which resolves
        //   promoted legacy aliases transparently).
        // - When dialing a newly upgraded 16-hex NodeID before promotion has
        //   run, match an existing 9-digit legacy record ONLY when its pinned
        //   Ed25519 key equals host.device_key (preventing unrelated 30-bit
        //   collisions from blocking new hosts while enforcing PQ pin checks).
        let known = ctx
            .access
            .known(&canonical_host_id)
            .or_else(|| ctx.access.known(&device_id))
            .or_else(|| {
                host_node_id.as_ref().and_then(|_| {
                    ctx.access
                        .known(&host_legacy_id)
                        .filter(|k| k.key == host.device_key)
                })
            });
        if let Some(ref k) = known {
            if k.key != host.device_key {
                return Err(Failure::KeyChanged);
            }
            if let Some(pinned_pq) = k.pq_key.as_deref()
                && host_pq_key.as_deref() != Some(pinned_pq)
            {
                return Err(Failure::KeyChanged);
            }
            // The pinned host cryptographically proved possession of its
            // pinned Ed25519 (+ ML-DSA-65) key and dual-signed mygo_node_id:
            // promote its legacy 9-digit record and credentials in-place now.
            if host_node_id.is_some() {
                let _ = ctx.access.promote_host(
                    &host.device_key,
                    host_pq_key.as_deref(),
                    &host_legacy_id,
                    &canonical_host_id,
                );
                ctx.sessions
                    .update(id, |e| e.device_id = canonical_host_id.clone());
            }
        }
        let use_pq_kem = peer.has(feature::PQ_KEM) && kem_ek.is_some();
        if ctx.access.require_pq() && (!use_pq_kem || host_pq_key.is_none()) {
            return Err(Failure::PqRequired);
        }
        let mut kind = Kind::Desktop;
        ctx.sessions.update(id, |e| {
            e.peer_version = host.version.clone();
            e.peer_source = host.source.clone();
            e.features = peer.clone();
            e.pq = use_pq_kem;
            e.pq_identity = host_pq_key.is_some();
            kind = e.kind;
        });
        // A host that announced no tunnels never gets asked for one, nor
        // for a status watch without `status`.
        let offered = match kind {
            Kind::Tunnel(_) => peer.has(feature::TUNNEL),
            Kind::Watch => peer.has(feature::STATUS),
            Kind::Nanokvm => peer.has(feature::NANOKVM),
            Kind::Desktop => true,
        };
        if !offered {
            return Err(Failure::Unsupported);
        }
        // If dialing a newly-upgraded 16-hex NodeID promoted an existing
        // 9-digit record above and the caller supplied no explicit password,
        // pick up the promoted record's saved password now.
        let mut effective_password = password.clone();
        if effective_password.is_empty()
            && known.is_some()
            && let Some(saved_pw) = ctx.access.saved_password(&canonical_host_id)
        {
            effective_password = saved_pw;
            ctx.sessions.update(id, |e| e.remember.saved = true);
        }
        // 3: -> s, se + client_hello with both credential requests, or
        // none (and this device's description) to ask without a password
        let half = if effective_password.is_empty() {
            None
        } else {
            Some(auth::client_start(&effective_password).map_err(|_| Failure::Broken)?)
        };
        let (half, requests) = match half {
            Some((half, requests)) => (Some(half), Some(requests)),
            None => (None, None),
        };
        // Sign-in keys, only to a host that takes them: the one this host
        // admitted last, else every eligible key. A resume carries them too:
        // the host tries its token first, and one that restarted (its helper
        // updated) no longer knows it, where the key signs in again without
        // asking anyone.
        // With a password typed, only to a host already pinned: a key login
        // proves nothing about the host, so to a host not pinned yet the
        // password must (`takes_verdict`).
        let pinned = known.is_some();
        let keys = if peer.has(feature::KEY_LOGIN) && (effective_password.is_empty() || pinned) {
            crate::keys::proofs(
                ctx.access.secrets(),
                ctx.access.saved(&canonical_host_id).key.as_deref(),
                &h2,
                &host_key,
                &ctx.identity.public_key(),
                peer.has(feature::PQ_IDENTITY),
            )
        } else {
            Vec::new()
        };
        let kem_encap = if use_pq_kem {
            let ek = kem_ek.as_deref().expect("checked");
            Some(crate::pq::encapsulate_1024(ek).map_err(|_| Failure::Broken)?)
        } else {
            None
        };
        let kem_ct_slice = kem_encap.as_ref().map_or(&[][..], |(ct, _)| ct.as_slice());
        let (pq_device_key, pq_signature) = if peer.has(feature::PQ_IDENTITY) {
            (
                Some(STANDARD.encode(ctx.identity.pq_public_key())),
                Some(sign_pq_static(&ctx.identity, &my_static, kem_ct_slice)),
            )
        } else {
            (None, None)
        };
        let (mygo_node_id, mygo_node_id_sig, mygo_node_id_pq_sig) = sign_node_id(
            &ctx.identity,
            &my_static,
            kem_ct_slice,
            peer.has(feature::PQ_IDENTITY),
        );
        let hello = ClientHello {
            protocol: PROTOCOL,
            version: ctx.version.clone(),
            device_key: STANDARD.encode(ctx.identity.public_key()),
            signature: sign_static(&ctx.identity, &my_static),
            want: match kind {
                Kind::Tunnel(s) => vec![s.permission()],
                Kind::Watch => vec![Permission::SeeStatus],
                Kind::Nanokvm => vec![Permission::UseNanokvm],
                Kind::Desktop => crate::access::wire_want(&want, &peer),
            }
            .into(),
            // Its description goes with a key or without a password, as
            // the host may admit or ask before any login. To an unpinned host,
            // send only the friendly name (no hardware maker/model/OS) until
            // the peer is authenticated and pinned.
            about: (half.is_none() || !keys.is_empty()).then(|| {
                if pinned {
                    ctx.about()
                } else {
                    ctx.about().name_only()
                }
            }),
            requests,
            resume: resume.as_ref().map(|t| t.to_string()),
            features: our_features(),
            keys,
            tunnel: kind.service(),
            watch: kind == Kind::Watch,
            nanokvm: kind == Kind::Nanokvm,
            // A resume to a host that moves sessions keeps it going there.
            moves: resume.is_some() && peer.has(feature::MOVE),
            pq_device_key,
            pq_signature,
            mygo_node_id,
            mygo_node_id_sig,
            mygo_node_id_pq_sig,
        };
        let offered_keys = !hello.keys.is_empty();
        let asked = hello.want.clone();
        let inner = serde_json::to_vec(&hello).map_err(|_| Failure::Broken)?;
        let (payload, kem_ss) = match kem_encap {
            Some((ct, ss)) => {
                let sealed = crate::pq::seal_client_hello(&h2, &ss, &ct, &inner)
                    .map_err(|_| Failure::Broken)?;
                let env = ClientEnvelope {
                    protocol: PROTOCOL,
                    pq_kem: Some(PqKemReply {
                        alg: crate::pq::KEM_ALG.into(),
                        ct: STANDARD.encode(&ct),
                    }),
                    pq_sealed: Some(STANDARD.encode(&sealed)),
                };
                (
                    serde_json::to_vec(&env).map_err(|_| Failure::Broken)?,
                    Some(ss),
                )
            }
            None => (inner, None),
        };
        let n = hs.write_message(&payload, &mut buf)?;
        step(write_frame(&mut stream, &buf[..n])).await?;
        let h3 = hs.get_handshake_hash().to_vec();
        let (context, transport) = match &kem_ss {
            Some(ss) => (
                crate::pq::opaque_context(&h3, ss),
                Transport::HybridPq {
                    noise: hs.into_transport_mode()?,
                    pq: crate::pq::Layer::new(true, &h3, ss),
                },
            ),
            None => (h3.clone(), Transport::Classical(hs.into_transport_mode()?)),
        };
        let mut ch = Channel {
            stream,
            noise: transport,
            buf,
        };
        // 4: challenge, or at once a verdict (a refusal, or a resumption);
        // without a password, or with a key the host may ask its user
        // about, the verdict after the host's user decided.
        let first: Value = match &half {
            Some(_) if !offered_keys => step(ch.recv()).await?,
            Some(_) => tokio::time::timeout(CONFIRM_TIMEOUT + STEP_TIMEOUT, ch.recv())
                .await
                .unwrap_or(Err(Failure::Broken))?,
            None => {
                ctx.sessions.update(id, |e| e.state = State::Confirming);
                tokio::time::timeout(CONFIRM_TIMEOUT + STEP_TIMEOUT, ch.recv())
                    .await
                    .unwrap_or(Err(Failure::Broken))?
            }
        };
        // Whether the host proved it holds this password's slot (OPAQUE
        // authenticates both ends).
        let mut host_proved = false;
        let verdict: Verdict = if first.get("accepted").is_some() {
            serde_json::from_value(first).map_err(|_| Failure::Broken)?
        } else if let Some(half) = half {
            let challenge: Challenge =
                serde_json::from_value(first).map_err(|_| Failure::Broken)?;
            // 5: login. Opening the responses runs Argon2id for each slot:
            // off the network's threads.
            let (pw, ctx_bytes) = (effective_password.clone(), context.clone());
            let opened = tokio::task::spawn_blocking(move || {
                half.finish(&pw, &challenge.responses, &host_key, &ctx_bytes)
            })
            .await
            .map_err(|_| Failure::Broken)?;
            host_proved = opened.is_some();
            let login = match opened {
                Some((slot, fin)) => Login {
                    slot: Some(slot),
                    finalization: Some(fin),
                    about: Some(ctx.about()),
                },
                None => Login {
                    slot: None,
                    finalization: None,
                    about: None,
                },
            };
            step(ch.send(&login)).await?;
            ctx.sessions.update(id, |e| e.state = State::Confirming);
            // 6: verdict, after the host's user decided.
            tokio::time::timeout(CONFIRM_TIMEOUT + STEP_TIMEOUT, ch.recv())
                .await
                .unwrap_or(Err(Failure::Broken))?
        } else {
            return Err(Failure::Broken);
        };
        if !verdict.accepted {
            return Err(Failure::Refused(verdict.reason.unwrap_or(Refusal::Denied)));
        }
        if !takes_verdict(effective_password.is_empty(), host_proved, pinned) {
            return Err(Failure::WrongDevice);
        }
        // Never more than was asked for, whatever the host says.
        let granted: Vec<Permission> = verdict
            .granted
            .into_iter()
            .filter(|p| asked.known.contains(p))
            .collect();
        let peer = verdict.about.unwrap_or_default().clean();
        let mut address = String::new();
        ctx.sessions.update(id, |e| {
            address.clone_from(&e.address);
            e.device_id = canonical_host_id.clone();
        });
        // A status watch is no connection of the person's: it leaves when
        // the host was last connected to as it was, and notes only what the
        // host announced.
        let _ = match kind {
            Kind::Watch => ctx.access.note_features(&canonical_host_id, &host.features),
            _ => ctx.access.pin_host(
                &canonical_host_id,
                &host.device_key,
                &peer,
                &address,
                &host.features,
                host_pq_key.as_deref(),
                host_legacy_opt,
            ),
        };
        // Sync peer-advertised direct endpoints strictly after cryptographic
        // authentication and host acceptance.
        if let Some(eps) = verdict.direct_endpoints.as_deref() {
            let _ = ctx.access.sync_auto_routes(&canonical_host_id, eps);
        }
        // The key the host admitted is the one offered next time; a host
        // that admitted another way no longer takes the one remembered.
        match verdict.via {
            Some(Via::Key) => {
                let id = verdict
                    .key
                    .as_deref()
                    .and_then(|k| crate::keys::login_id(ctx.access.secrets(), k));
                let _ = ctx.access.remember_key(&canonical_host_id, id.as_deref());
            }
            Some(Via::Password | Via::Confirmation) => {
                let _ = ctx.access.remember_key(&canonical_host_id, None);
            }
            Some(Via::Resume | Via::Unknown) | None => {}
        }
        // A tunnel resumed carries on its old bytes: one the host admitted
        // afresh (its token gone, the host restarted) would splice them into
        // a new service connection, so it ends instead.
        if matches!(kind, Kind::Tunnel(_))
            && resume.is_some()
            && !matches!(verdict.via, Some(Via::Resume))
        {
            return Err(Failure::Broken);
        }
        // A password is kept only once it admitted (an older host does not
        // say how; a password it accepted did).
        let mut remember = Remember::default();
        ctx.sessions.update(id, |e| remember = e.remember);
        if remember.save
            && !effective_password.is_empty()
            && matches!(verdict.via, None | Some(Via::Password))
        {
            let _ = ctx
                .access
                .save_password(&canonical_host_id, &effective_password);
        }
        ctx.sessions.update(id, |e| e.peer = peer);
        let media_key = verdict.media_key.as_deref().and_then(|b64| {
            let bytes = STANDARD.decode(b64).ok()?;
            let arr: [u8; 32] = bytes.try_into().ok()?;
            Some(zeroize::Zeroizing::new(arr))
        });
        Ok((
            ch,
            granted,
            verdict.resume,
            kind,
            h3,
            kem_ss,
            media_key,
            canonical_host_id,
        ))
    };
    // A session closed here while it signs in or waits for the host's
    // answer ends at once (regression: a close took effect only once the
    // session was connected, so a connection whose tab had closed came
    // through, showed connected for a moment and got a new tab of its own,
    // which said the session ended).
    let result = tokio::select! {
        biased;
        _ = stop.notified() => {
            ctx.sessions.end(id, None);
            return Outcome::Done;
        }
        r = result => r,
    };
    match result {
        // A tunnel carries the GUI's bytes until either side ends; with a
        // token from a host that moves sessions, a connection that fails or
        // falls silent is resumed with nothing lost or repeated.
        Ok((ch, granted, token, Kind::Tunnel(_), _, _, _, _)) => {
            ctx.sessions.update(id, |e| {
                e.state = State::Connected;
                e.granted = granted;
            });
            let resumable = token.is_some() && ctx.sessions.peer_has(id, feature::MOVE);
            let Some(mut wire) = ctx.sessions.take_wire(id) else {
                ctx.sessions.end(id, Some(Failure::Broken));
                return Outcome::Done;
            };
            let Channel { stream, noise, .. } = ch;
            let how = crate::tunnel::Relay {
                stop: &stop,
                cut: None,
                resumable,
                watches: true,
            };
            let result = crate::tunnel::relay(stream, noise, how, &mut wire).await;
            // Counted as connected only when it got as far as the host's
            // count: one that carried nothing does not restart the resume
            // window.
            let connected = wire.take_synced();
            if let (Err(_), true, Some(token)) = (&result, resumable, token) {
                ctx.sessions.put_wire(id, wire);
                return Outcome::Lost {
                    token: token.into(),
                    connected,
                };
            }
            ctx.sessions.end(id, result.err());
            Outcome::Done
        }
        // A status watch hands the host's samples to the watch manager, and
        // the lease's pace to the host.
        Ok((ch, granted, _, Kind::Watch, _, _, _, canonical_host_id)) => {
            ctx.sessions.update(id, |e| {
                e.state = State::Connected;
                e.granted = granted;
            });
            let Channel { stream, noise, .. } = ch;
            let pace = ctx.watching.pace(&device_id);
            let result = crate::watch::follow(stream, noise, &stop, pace, |sample| {
                if let Some(eps) = sample.direct_endpoints.as_deref() {
                    let _ = ctx.access.sync_auto_routes(&canonical_host_id, eps);
                }
                ctx.watching.sampled(&device_id, sample)
            })
            .await;
            ctx.sessions.end(id, result.err());
            Outcome::Done
        }
        Ok((ch, granted, token, Kind::Desktop | Kind::Nanokvm, h3, kem_ss, media_key, _)) => {
            let clipboard = shared(&ctx, &granted);
            let side = ctx.sessions.side(id, granted).ok_or(Failure::Broken);
            let active_media = match (media_handle, media_key) {
                (Some(handle), Some(mk)) => match handle.activate(false).await {
                    Ok(opened) => Some(ActiveMedia {
                        opened,
                        keys: crate::transport::ChannelKeys::derive(
                            false,
                            &mk,
                            &h3,
                            kem_ss.as_deref(),
                        ),
                    }),
                    Err(e) => {
                        log::info!(
                            "controller session: auxiliary media channel skipped ({e}); continuing on control stream"
                        );
                        None
                    }
                },
                _ => None,
            };
            let result = match side {
                Ok(side) => {
                    run_with_media(ch, &stop, side, clipboard, transport_kind, active_media).await
                }
                Err(f) => Err(f),
            };
            match (result, token) {
                (Err(Failure::Broken), Some(token)) => {
                    ctx.sessions.update(id, |e| e.state = State::Reconnecting);
                    Outcome::Lost {
                        token: zeroize::Zeroizing::new(token),
                        connected: true,
                    }
                }
                (result, _) => {
                    ctx.sessions.end(id, result.err());
                    Outcome::Done
                }
            }
        }
        Err(Failure::WrongDevice) => Outcome::WrongDevice,
        Err(Failure::KeyChanged) => Outcome::KeyChanged,
        // A resume that could not get through keeps its (unused) token.
        Err(Failure::Broken) if resume.is_some() => Outcome::Lost {
            token: resume.expect("checked"),
            connected: false,
        },
        Err(f) => {
            if matches!(f, Failure::Refused(Refusal::Password)) {
                let mut remember = Remember::default();
                ctx.sessions.update(id, |e| remember = e.remember);
                if remember.saved {
                    let _ = ctx.access.forget_password(&device_id);
                }
            }
            ctx.sessions.end(id, Some(f));
            Outcome::Done
        }
    }
}

/// Revokes a trusted device: forgets it, drops its resume tokens and ends
/// its live sessions with this host.
pub fn untrust(ctx: &Ctx, key: &str) -> Result<(), String> {
    let device_id = ctx
        .access
        .trusted()
        .get(key)
        .map(|t| t.device_id.clone())
        .ok_or("not a trusted device")?;
    ctx.access.untrust(key)?;
    ctx.sessions.close_host_sessions(key, &device_id);
    Ok(())
}

/// Marks an outgoing session as resuming, between dial attempts.
pub fn reconnecting(ctx: &Ctx, id: u64) {
    ctx.sessions.update(id, |e| e.state = State::Reconnecting);
}

/// `begin_as` for a desktop session, as the tests start one.
#[cfg(test)]
pub fn begin(ctx: &Ctx, device_id: &str, remember: Remember) -> (u64, Arc<Notify>) {
    begin_as(ctx, device_id, remember, Kind::Desktop)
}

/// Registers an outgoing session before its connection is opened, so the
/// interface sees it at once; a tunnel's gets its pipes.
pub fn begin_as(ctx: &Ctx, device_id: &str, remember: Remember, kind: Kind) -> (u64, Arc<Notify>) {
    let (id, stop) = ctx.sessions.open(Role::Controller, device_id);
    let pipes = match kind {
        Kind::Tunnel(s) => Some(crate::tunnel::pipe_for(s == crate::tunnel::Service::Vnc)),
        _ => None,
    };
    ctx.sessions.update(id, |e| {
        e.remember = remember;
        e.kind = kind;
        if let Some((ends, wire)) = pipes {
            e.tunnel = Some(ends);
            e.wire = Arc::new(Mutex::new(Some(wire)));
        }
    });
    (id, stop)
}

/// Records the route an outgoing session's current connection took: an
/// address (which the known host keeps for the next one), or empty for the
/// Kyokai network / Assistant overlay, the network it runs over (0 by address),
/// and its `route_kind` label (`"kyokai"`, `"assistant-easytier"`,
/// `"assistant-tailscale"`, `"assistant"`, or `"direct"`).
pub fn dials(ctx: &Ctx, id: u64, address: &str, network: u64, route_kind: &str) {
    ctx.sessions.update(id, |e| {
        e.address = address.to_owned();
        e.network = network;
        e.route_kind = route_kind.to_owned();
    });
}

/// Whether an outgoing session that ended failed without ever reaching its
/// host: unreachable, or broken before it was connected.
pub fn unanswered(ctx: &Ctx, id: u64) -> bool {
    ctx.sessions.inner.lock().is_ok_and(|s| {
        s.1.iter().any(|e| {
            e.id == id
                && e.granted.is_empty()
                && matches!(e.failure, Some(Failure::Unreachable | Failure::Broken))
        })
    })
}

/// Whether a session other than `except` works over `network` now
/// (connected, or waiting for the host's user to answer), status watches
/// aside: restarting that network's node would cut it.
pub fn network_busy(ctx: &Ctx, except: u64, network: u64) -> bool {
    ctx.sessions.inner.lock().is_ok_and(|s| {
        s.1.iter().any(|e| {
            e.id != except
                && e.network == network
                && e.kind != Kind::Watch
                && matches!(e.state, State::Connected | State::Confirming)
        })
    })
}

/// Offers an outgoing session's user to restart `network`, which announces
/// the host yet carried none of its connections; a session that already
/// failed fails as `Broken`.
pub fn offer_restart(ctx: &Ctx, id: u64, network: &str) {
    ctx.sessions.update(id, |e| {
        e.restart_network = Some(network.to_owned());
        if e.state == State::Failed {
            e.failure = Some(Failure::Broken);
        }
    });
}

/// What a controller session saw of its route (doc/en-us/networking.md,
/// "Routes"): the latest round trip of its delay probes and the bitrates
/// the host's quality control settled on, which Auto remembers per route.
#[derive(Default)]
pub struct RouteMeter {
    delay_ms: AtomicU32,
    kbps_sum: AtomicU64,
    samples: AtomicU32,
    /// The connection was let go because it fell silent (`SILENT`): the
    /// dialer drops the direct link it ran over and redials at once.
    silent: AtomicBool,
    /// Told by the dialer when a clearly better route answers: the
    /// connection is let go and the session moves there (`reroute`).
    reroute: Notify,
}

impl RouteMeter {
    fn delay(&self, ms: u32) {
        self.delay_ms.store(ms.max(1), Ordering::Relaxed);
    }

    fn bitrate(&self, kbps: u32) {
        self.kbps_sum.fetch_add(u64::from(kbps), Ordering::Relaxed);
        self.samples.fetch_add(1, Ordering::Relaxed);
    }

    /// The round trip and the average bitrate since the last take, and
    /// starts over; None when the session saw neither.
    fn take(&self) -> Option<(u32, u32)> {
        let delay = self.delay_ms.swap(0, Ordering::Relaxed);
        let sum = self.kbps_sum.swap(0, Ordering::Relaxed);
        let n = self.samples.swap(0, Ordering::Relaxed);
        let kbps = if n == 0 {
            0
        } else {
            (sum / u64::from(n)) as u32
        };
        (delay > 0 || kbps > 0).then_some((delay, kbps))
    }
}

/// Moves a healthy controller session to a better route: its connection
/// is let go and the dialer redials, the better route first.
pub fn reroute(ctx: &Ctx, id: u64) {
    if let Ok(s) = ctx.sessions.inner.lock()
        && let Some(e) = s.1.iter().find(|e| e.id == id)
    {
        // Only a connection running now: a stored permit would end the
        // next one at once.
        e.meter.reroute.notify_waiters();
    }
}

/// The route address (empty for Kyokai Network / Assistant), `route_kind`
/// (`"kyokai"`, `"assistant*"`, or `"direct"`), and latest measured round trip
/// (0: none yet) for a controller session.
pub fn route_now(ctx: &Ctx, id: u64) -> Option<(String, String, u32)> {
    let s = ctx.sessions.inner.lock().ok()?;
    let e = s.1.iter().find(|e| e.id == id)?;
    Some((
        e.address.clone(),
        e.route_kind.clone(),
        e.meter.delay_ms.load(Ordering::Relaxed),
    ))
}

/// Whether a controller session's last connection was let go because it
/// fell silent (`SILENT`), and forgets it.
pub fn went_silent(ctx: &Ctx, id: u64) -> bool {
    ctx.sessions
        .inner
        .lock()
        .ok()
        .and_then(|s| {
            s.1.iter()
                .find(|e| e.id == id)
                .map(|e| e.meter.silent.swap(false, Ordering::Relaxed))
        })
        .unwrap_or(false)
}

/// What a controller session saw of the route its last connection took
/// (`RouteMeter::take`), or None.
pub fn route_seen(ctx: &Ctx, id: u64) -> Option<(u32, u32)> {
    let s = ctx.sessions.inner.lock().ok()?;
    s.1.iter().find(|e| e.id == id)?.meter.take()
}

/// Cryptographically verified host identity returned by a 1-RTT `HostHello`
/// probe (`identify`).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct IdentifyInfo {
    /// Legacy 9-digit Device ID derived from the host's Ed25519 key.
    pub legacy_id: String,
    /// Verified unified 16-lowercase-hex MyGo `NodeID`, if announced and signed.
    pub node_id: Option<String>,
    /// Base64-encoded Ed25519 public key.
    pub host_key: String,
    /// Base64-encoded ML-DSA-65 public key, if announced and verified.
    pub pq_key: Option<String>,
    /// Optional sanitized published friendly name.
    pub name: Option<String>,
}

impl IdentifyInfo {
    /// Returns the host's canonical ID: its verified 16-hex `NodeID` when
    /// present, otherwise its 9-digit legacy Device ID.
    pub fn canonical_id(&self) -> &str {
        self.node_id.as_deref().unwrap_or(&self.legacy_id)
    }

    /// Reports whether this host matches `target_id` (either a 16-hex `NodeID`
    /// or a 9-digit legacy Device ID).
    pub fn matches_id(&self, target_id: &str) -> bool {
        if identity::is_node_id(target_id) {
            self.node_id.as_deref() == Some(target_id)
        } else if identity::is_legacy_id(target_id) {
            self.legacy_id == target_id
        } else {
            false
        }
    }
}

/// Learns which device answers at an address: the first two handshake
/// messages, then the connection is dropped (the host sees a connection
/// that never logs in).
/// Returns: verified [`IdentifyInfo`] carrying the Ed25519-derived legacy ID,
/// optional dual-signed unified `NodeID`, pinned public keys, and published name.
pub async fn identify<S: AsyncRead + AsyncWrite + Unpin>(
    mut stream: S,
) -> Result<IdentifyInfo, Failure> {
    let (mut hs, _) = noise(true)?;
    let mut buf = vec![0u8; MAX_FRAME];
    let n = hs.write_message(&[], &mut buf)?;
    step(write_frame(&mut stream, &buf[..n])).await?;
    let frame = step(read_frame(&mut stream)).await?;
    let n = hs.read_message(&frame, &mut buf)?;
    let host: HostHello = serde_json::from_slice(&buf[..n]).map_err(|_| Failure::Broken)?;
    if !speaks(host.protocol) {
        return Err(Failure::Incompatible);
    }
    let key = verify_static(&host.device_key, &host.signature, hs.get_remote_static())?;
    let kem_ek = decode_kem_offer(host.pq_kem.as_ref())?;
    let pq = verify_pq_static(
        host.pq_device_key.as_deref(),
        host.pq_signature.as_deref(),
        hs.get_remote_static(),
        &key,
        kem_ek.as_deref().unwrap_or(&[]),
    )?;
    let pq_key = pq.as_ref().map(|(b64, _)| b64.clone());
    let pq_pk = pq.as_ref().map(|(_, pk)| pk.as_slice());
    let node_id = verify_node_id(
        host.mygo_node_id.as_deref(),
        host.mygo_node_id_sig.as_deref(),
        host.mygo_node_id_pq_sig.as_deref(),
        hs.get_remote_static(),
        &key,
        pq_pk,
        kem_ek.as_deref().unwrap_or(&[]),
    )?;
    let name = host
        .name
        .map(|name| {
            About {
                name,
                ..About::default()
            }
            .clean()
            .name
        })
        .filter(|n| !n.is_empty());
    Ok(IdentifyInfo {
        legacy_id: identity::device_id(&key),
        node_id,
        host_key: host.device_key,
        pq_key,
        name,
    })
}

/// Ends an outgoing session that found no device to talk to.
pub fn give_up(ctx: &Ctx, id: u64, failure: Failure) {
    ctx.sessions.end(id, Some(failure));
}

/// This side's clipboard in a session, and what the session may share on
/// it.
struct Shared {
    board: Box<dyn crate::clipboard::Clipboard>,
    /// `clipboard`: text and images.
    text: bool,
    /// `files`: copied files.
    files: bool,
}

/// Opens this side's clipboard when the session may share text or files.
fn shared(ctx: &Ctx, granted: &[Permission]) -> Option<Shared> {
    let text = granted.contains(&Permission::Clipboard);
    // Files only where this process may act on them (never as root on
    // macOS or Linux): the session then has none, as without the grant.
    let files = granted.contains(&Permission::Files) && crate::files::available();
    let board = (text || files).then(|| (ctx.clipboard)()).flatten()?;
    Some(Shared { board, text, files })
}

/// What one end of an established session does besides the heartbeat.
pub enum Side {
    /// The host: sends video while the controller may view the screen, its
    /// sound while it may hear it, and injects its input while it may
    /// control input.
    Host {
        video: bool,
        sound: bool,
        // Read by the input service of Windows and macOS.
        #[cfg_attr(
            not(any(windows, target_os = "macos", target_os = "linux")),
            allow(dead_code)
        )]
        input: bool,
        /// The host's access state: while a controller waits for the host
        /// user, nobody's input reaches Kyokai's windows (`kyokai_reachable`).
        #[cfg_attr(
            not(any(windows, target_os = "macos", target_os = "linux")),
            allow(dead_code)
        )]
        access: Arc<Access>,
        /// Whether the controller says itself when its viewer shows no
        /// picture (`recovery`): its key-frame requests then are only
        /// requests, never taken for key frames it could not use.
        says_no_picture: bool,
        /// Whether the controller accepts compact binary control frames
        /// (`compact-ctrl`: 0x08 probe, 0x09 cursor, 0x0A frame ack).
        compact_ctrl: bool,
        /// Where the controller's connection comes from, to drop the
        /// direct link to it when it falls silent (None in tests).
        path: Option<Source>,
        /// A NanoKVM session's devices and its serial port: the picture is
        /// the capture card's and the input goes to the wired computer.
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        kvm: Option<Wired>,
    },
    /// The controller: puts media into the queue its GUI drains, and sends
    /// the GUI's control messages (input, key-frame requests) to the host;
    /// `choices` are the viewer's latest quality and codec, `input` the
    /// gate its input passes (`InputGate`), `host` what the host announced.
    Controller {
        queue: Arc<media::Queue>,
        control: Arc<tokio::sync::Mutex<mpsc::Receiver<Value>>>,
        choices: Arc<Mutex<Choices>>,
        input: Arc<InputGate>,
        host: Peer,
        meter: Arc<RouteMeter>,
    },
}

impl Side {
    /// Prepares a controller session to run: input and AI commands queued
    /// while it connected or reconnected are dropped, never delivered late
    /// (the host sends its current AI task instead), the viewer's settings
    /// among them are kept in `choices`, and `input` opens for the new
    /// connection.
    fn controller(
        queue: Arc<media::Queue>,
        control: Arc<tokio::sync::Mutex<mpsc::Receiver<Value>>>,
        choices: Arc<Mutex<Choices>>,
        input: Arc<InputGate>,
        host: Peer,
        meter: Arc<RouteMeter>,
    ) -> Self {
        if let Ok(mut rx) = control.try_lock() {
            while let Ok(m) = rx.try_recv() {
                keep_choice(&choices, &m);
            }
        }
        input.start();
        Side::Controller {
            queue,
            control,
            choices,
            input,
            host,
            meter,
        }
    }
}

/// Keeps a viewer's setting (quality, codec, sound, the clipboard choice)
/// from a control message that found the session reconnecting, for the
/// connection that resumes it.
fn keep_choice(choices: &Mutex<Choices>, m: &Value) {
    let Ok(mut c) = choices.lock() else {
        return;
    };
    match m["type"].as_str() {
        Some("quality") => c.quality = Some(m.clone()),
        Some("codec") => c.codec = Some(m.clone()),
        Some("audio") => c.audio = Some(m.clone()),
        Some("lock-after") => c.lock_after = Some(m.clone()),
        Some("displays-watch") => c.displays_watch = Some(m.clone()),
        Some("display") => c.displays_watch = None,
        Some("hardware") => c.software = !m["on"].as_bool().unwrap_or(true),
        Some("clipboard-use") => {
            c.clipboard = ClipUse {
                share: m["share"].as_bool().unwrap_or(true),
                front: m["front"].as_bool().unwrap_or(true),
            }
        }
        _ => {}
    }
}

/// Names why a viewer shows no picture, as the host logs it and shows it
/// on its placeholder: one of the values the protocol knows, or `other`
/// (the peer's own text, up to MAX_MESSAGE, never reaches the log).
fn picture_why(why: &str) -> &'static str {
    match why {
        "waiting" => "waiting",
        "decode-error" => "decode-error",
        "stale" => "stale",
        _ => "other",
    }
}

/// Encrypts one plaintext and writes it as a frame (the tests' peers; a
/// session sends through its writer, `Out`).
#[cfg(test)]
async fn seal<W: AsyncWrite + Unpin>(
    noise: &mut Transport,
    buf: &mut [u8],
    w: &mut W,
    plain: &[u8],
) -> Result<(), Failure> {
    let n = noise.write_message(plain, buf)?;
    step(write_frame(w, &buf[..n])).await
}

/// What a session's writer sends next: a plaintext, or word once the
/// plaintexts before it were written.
enum Outgoing {
    Plain(Vec<u8>),
    /// A plaintext queued at most once at a time: its flag is cleared as
    /// it is written (`Out::once`).
    Once(Arc<AtomicBool>, Vec<u8>),
    /// Whatever its slot holds when the writer gets to it, the newest of
    /// its kind (`Out::latest`).
    Latest(Arc<Newest>),
    Flushed(tokio::sync::oneshot::Sender<()>),
}

/// The newest plaintext of a kind only the newest of which matters (a frame
/// acknowledgement, the cursor's place), while it waits for the writer.
type Newest = Mutex<Option<Vec<u8>>>;

/// What an urgent plaintext counts against URGENT_BYTES besides its bytes,
/// so a flood of tiny ones is bounded too.
const URGENT_ENTRY: usize = 64;

/// Activated auxiliary media channels for a multi-channel QUIC or KCP session.
struct ActiveMedia {
    opened: crate::transport::OpenedMedia,
    keys: crate::transport::ChannelKeys,
}

/// Token bucket for a congested TCP writer. QUIC and KCP pace their own packets.
struct VideoPacer {
    tokens: f64,
    last: Instant,
}

impl VideoPacer {
    /// Starts with credit for a short burst.
    fn new() -> Self {
        Self {
            tokens: 16_384.0,
            last: Instant::now(),
        }
    }

    /// Returns how long to wait before sending the next video chunk at `kbps`
    /// (`Duration::ZERO` when tokens are available or pacing is bypassed).
    fn wait_for(&mut self, kbps: u32) -> Duration {
        if kbps == 0 {
            self.last = Instant::now();
            self.tokens = 16_384.0;
            return Duration::ZERO;
        }
        let now = Instant::now();
        let rate_bps = f64::from(kbps) * 1000.0 / 8.0;
        let dt = now.saturating_duration_since(self.last).as_secs_f64();
        self.last = now;
        let max_burst = (rate_bps * 0.015).clamp(8_192.0, 65_536.0);
        self.tokens = (self.tokens + rate_bps * dt).min(max_burst);
        if self.tokens >= 0.0 {
            Duration::ZERO
        } else {
            let need_s = (-self.tokens) / rate_bps;
            Duration::from_secs_f64(need_s.clamp(0.001, 0.080))
        }
    }

    /// Debits `bytes` just written onto the wire.
    fn consume(&mut self, bytes: usize, kbps: u32) {
        if kbps > 0 {
            self.tokens -= bytes as f64;
        }
    }
}

/// A running session's way out (doc/en-us/protocol.md, "Session"): the
/// session hands its plaintexts to dedicated writers and never waits
/// on the network, so input, acknowledgements and the host's word go out
/// and come in whatever the video does. Over QUIC/KCP, Video and Bulk flow on
/// independent encrypted streams and Audio/Cursor/Probes travel as zero-HOL
/// unreliable datagrams; over TCP, the single writer prioritizes urgent > video
/// > bulk with token-bucket video chunk pacing.
struct Out {
    urgent: mpsc::UnboundedSender<Outgoing>,
    /// What the urgent plaintexts waiting for the writer count against
    /// URGENT_BYTES (their bytes and URGENT_ENTRY each).
    urgent_bytes: Arc<AtomicUsize>,
    video: mpsc::UnboundedSender<Vec<u8>>,
    /// Queued video plaintext bytes waiting for the writer, used for backpressure
    /// and bulk yielding.
    video_bytes: Arc<AtomicUsize>,
    /// Video plaintext bytes currently inside an in-progress `write_all` call.
    inflight_bytes: Arc<AtomicUsize>,
    /// TCP video pacing rate in kbit/s. Zero bypasses the writer's pacer.
    pacing_kbps: Arc<AtomicU32>,
    /// Ordered bulk lane (file transfer chunks and clipboard documents),
    /// always drained strictly after `urgent` and `video`.
    bulk: mpsc::UnboundedSender<Vec<u8>>,
    /// The video and bulk plaintexts waiting for the writer, and word as
    /// they go (`bulk_room`).
    queued: Arc<AtomicUsize>,
    /// Total encrypted wire bytes written since the last telemetry sample.
    wire_bytes: Arc<AtomicU64>,
    room: Arc<Notify>,
    /// Optional zero-HOL unreliable datagram channel (QUIC RFC 9221 / KCP).
    dgram: Option<(
        crate::transport::DatagramSender,
        Arc<Mutex<crate::transport::DatagramCipher>>,
    )>,
    /// Auxiliary writer tasks (video + bulk streams on QUIC/KCP), aborted on drop.
    _aux: Vec<AbortOnDrop>,
    /// Keeps an ephemeral client `UdpHub` alive for the full session lifetime.
    _hub: Option<Arc<crate::transport::UdpHub>>,
    /// Whether a pong, or an echo of the host's delay probe, waits for the
    /// writer: the peer's pings and probes are answered once per write,
    /// however many come.
    pong: Arc<AtomicBool>,
    echo: Arc<AtomicBool>,
    /// The newest frame acknowledgement (controller) and cursor place
    /// (host) waiting for the writer: one place in the queue each, however
    /// many frames or pointer moves come while the path stalls.
    received: Arc<Newest>,
    cursor: Arc<Newest>,
}

/// How many video or file plaintexts may wait for the writer before a file
/// copy waits for room: a copy never fills memory, nor holds up the video.
const BULK_ROOM: usize = 8;
/// Video bytes waiting in `Out` above which bulk transfers wait so file copies
/// never bloat real-time video or audio latency.
const BULK_VIDEO_BYTES: usize = 128 << 10;
/// How much urgent data may wait for the writer: room for a few messages of
/// MAX_MESSAGE in parts and far more input and sound than STEP_TIMEOUT
/// brings (frame acknowledgements, the cursor, pongs and echoes take one
/// place each), so only a peer that floods on purpose fills it before a
/// stalled write breaks the session anyway (regression: a bound of 1024
/// plaintexts, one per frame acknowledgement and input event, broke a
/// healthy session after a stall of about 5 s; before that the queue had
/// no bound, and a peer that sent pings and never read let it fill memory).
const URGENT_BYTES: usize = 32 << 20;

/// Auxiliary write channels handed to [`Out::start_with_media`] on QUIC/KCP.
struct OutAux {
    video_tx: Box<dyn AsyncWrite + Unpin + Send>,
    bulk_tx: Box<dyn AsyncWrite + Unpin + Send>,
    video_cipher: Arc<Mutex<crate::transport::StreamCipher>>,
    bulk_cipher: Arc<Mutex<crate::transport::StreamCipher>>,
    dgram_tx: crate::transport::DatagramSender,
    dgram_cipher: Arc<Mutex<crate::transport::DatagramCipher>>,
    hub: Option<Arc<crate::transport::UdpHub>>,
}

impl Out {
    /// Starts a single-stream prioritized writer on `w` (TCP / tests).
    #[cfg(test)]
    fn start<W: AsyncWrite + Unpin + Send + 'static>(
        w: W,
        noise: Arc<Mutex<Transport>>,
        buf: Vec<u8>,
    ) -> (Out, tokio::task::JoinHandle<()>) {
        Self::start_with_media(w, noise, buf, None)
    }

    /// Starts the writer on `w` (Control stream) plus optional dedicated QUIC/KCP
    /// Video, Bulk, and unreliable Datagram channels.
    /// Returns: the way out, and the primary writer task.
    fn start_with_media<W: AsyncWrite + Unpin + Send + 'static>(
        mut w: W,
        noise: Arc<Mutex<Transport>>,
        mut buf: Vec<u8>,
        aux: Option<OutAux>,
    ) -> (Out, tokio::task::JoinHandle<()>) {
        let (urgent, mut urgent_rx) = mpsc::unbounded_channel();
        let urgent_bytes = Arc::new(AtomicUsize::new(0));
        let waiting = urgent_bytes.clone();
        let (video, mut video_rx) = mpsc::unbounded_channel::<Vec<u8>>();
        let video_bytes = Arc::new(AtomicUsize::new(0));
        let vbytes_r = video_bytes.clone();
        let inflight_bytes = Arc::new(AtomicUsize::new(0));
        let inflight_w = inflight_bytes.clone();
        let pacing_kbps = Arc::new(AtomicU32::new(0));
        let pacing_r = pacing_kbps.clone();
        let (bulk, mut bulk_rx) = mpsc::unbounded_channel::<Vec<u8>>();
        let queued = Arc::new(AtomicUsize::new(0));
        let wire_bytes = Arc::new(AtomicU64::new(0));
        let wire_w = wire_bytes.clone();
        let room = Arc::new(Notify::new());
        let (left, freed) = (queued.clone(), room.clone());
        // The length's two bytes, then a whole sealed frame.
        buf.resize(2 + MAX_FRAME, 0);

        let (dgram, aux_tasks, hub, task) = if let Some(aux) = aux {
            let mut aux_tasks = Vec::new();
            // QUIC and KCP pace their own packets. Pacing a second time at
            // the encoder's average rate turns keyframes into local stalls.
            let mut vtx = aux.video_tx;
            let vcipher = aux.video_cipher;
            let wire_v = wire_bytes.clone();
            let left_v = queued.clone();
            let freed_v = room.clone();
            aux_tasks.push(AbortOnDrop(tokio::spawn(async move {
                let mut scratch = Vec::with_capacity(MAX_FRAME);
                let mut frame = Vec::with_capacity(2 + MAX_FRAME);
                while let Some(v) = video_rx.recv().await {
                    let len = v.len();
                    vbytes_r.fetch_sub(len, Ordering::Relaxed);
                    left_v.fetch_sub(1, Ordering::Relaxed);
                    inflight_w.store(len, Ordering::Relaxed);
                    freed_v.notify_waiters();
                    let sealed = vcipher
                        .lock()
                        .ok()
                        .and_then(|mut c| c.seal(&v, &mut scratch).ok())
                        .and_then(|()| u16::try_from(scratch.len()).ok());
                    let Some(n) = sealed else {
                        inflight_w.store(0, Ordering::Relaxed);
                        return;
                    };
                    frame.clear();
                    frame.extend_from_slice(&n.to_be_bytes());
                    frame.extend_from_slice(&scratch);
                    let res =
                        step(async { vtx.write_all(&frame).await.map_err(Failure::from) }).await;
                    inflight_w.store(0, Ordering::Relaxed);
                    if res.is_err() {
                        return;
                    }
                    wire_v.fetch_add(frame.len() as u64, Ordering::Relaxed);
                }
            })));

            // Dedicated Bulk stream writer (files & large clipboard blobs).
            let mut btx = aux.bulk_tx;
            let bcipher = aux.bulk_cipher;
            let wire_b = wire_bytes.clone();
            let left_b = queued.clone();
            let freed_b = room.clone();
            aux_tasks.push(AbortOnDrop(tokio::spawn(async move {
                let mut scratch = Vec::with_capacity(MAX_FRAME);
                while let Some(b) = bulk_rx.recv().await {
                    left_b.fetch_sub(1, Ordering::Relaxed);
                    freed_b.notify_waiters();
                    let sealed = bcipher
                        .lock()
                        .ok()
                        .and_then(|mut c| c.seal(&b, &mut scratch).ok())
                        .and_then(|()| u16::try_from(scratch.len()).ok());
                    let Some(n) = sealed else {
                        return;
                    };
                    let mut frame = Vec::with_capacity(2 + scratch.len());
                    frame.extend_from_slice(&n.to_be_bytes());
                    frame.extend_from_slice(&scratch);
                    if step(async { btx.write_all(&frame).await.map_err(Failure::from) })
                        .await
                        .is_err()
                    {
                        return;
                    }
                    wire_b.fetch_add(frame.len() as u64, Ordering::Relaxed);
                }
            })));

            // Primary Control stream writer: urgent control messages ONLY.
            let ctrl_task = tokio::spawn(async move {
                while let Some(next) = urgent_rx.recv().await {
                    if let Outgoing::Plain(p) = &next {
                        waiting.fetch_sub(p.len() + URGENT_ENTRY, Ordering::Relaxed);
                    }
                    let plain = match next {
                        Outgoing::Plain(plain) => plain,
                        Outgoing::Once(flag, plain) => {
                            flag.store(false, Ordering::Relaxed);
                            plain
                        }
                        Outgoing::Latest(slot) => {
                            let Some(plain) = slot.lock().ok().and_then(|mut s| s.take()) else {
                                continue;
                            };
                            plain
                        }
                        Outgoing::Flushed(done) => {
                            let _ = w.flush().await;
                            let _ = done.send(());
                            continue;
                        }
                    };
                    let sealed = noise
                        .lock()
                        .map_err(|_| ())
                        .and_then(|mut n| n.write_message(&plain, &mut buf[2..]).map_err(|_| ()));
                    let Ok(n) = sealed else {
                        return;
                    };
                    if step(write_sealed(&mut w, &mut buf, n)).await.is_err() {
                        return;
                    }
                    wire_w.fetch_add((2 + n) as u64, Ordering::Relaxed);
                }
            });
            (
                Some((aux.dgram_tx, aux.dgram_cipher)),
                aux_tasks,
                aux.hub,
                ctrl_task,
            )
        } else {
            // Classic single-stream writer (TCP) with urgent preemption & video pacer.
            let task = tokio::spawn(async move {
                let mut pacer = VideoPacer::new();
                loop {
                    let rate = pacing_r.load(Ordering::Relaxed);
                    let pace_wait = pacer.wait_for(rate);
                    let (next, is_video) = tokio::select! {
                        biased;
                        Some(o) = urgent_rx.recv() => {
                            if let Outgoing::Plain(p) = &o {
                                waiting.fetch_sub(p.len() + URGENT_ENTRY, Ordering::Relaxed);
                            }
                            (o, false)
                        }
                        () = async {
                            if pace_wait.is_zero() {
                                std::future::pending::<()>().await;
                            } else {
                                tokio::time::sleep(pace_wait).await;
                            }
                        } => continue,
                        Some(v) = video_rx.recv(), if pace_wait.is_zero() => {
                            vbytes_r.fetch_sub(v.len(), Ordering::Relaxed);
                            left.fetch_sub(1, Ordering::Relaxed);
                            freed.notify_waiters();
                            (Outgoing::Plain(v), true)
                        }
                        Some(b) = bulk_rx.recv(), if pace_wait.is_zero() => {
                            left.fetch_sub(1, Ordering::Relaxed);
                            freed.notify_waiters();
                            (Outgoing::Plain(b), false)
                        }
                        else => return,
                    };
                    let plain = match next {
                        Outgoing::Plain(plain) => plain,
                        Outgoing::Once(flag, plain) => {
                            flag.store(false, Ordering::Relaxed);
                            plain
                        }
                        Outgoing::Latest(slot) => {
                            let Some(plain) = slot.lock().ok().and_then(|mut s| s.take()) else {
                                continue;
                            };
                            plain
                        }
                        Outgoing::Flushed(done) => {
                            let _ = w.flush().await;
                            let _ = done.send(());
                            continue;
                        }
                    };
                    if is_video {
                        inflight_w.store(plain.len(), Ordering::Relaxed);
                    }
                    // Sealed after room for the length (`write_sealed`).
                    let sealed = noise
                        .lock()
                        .map_err(|_| ())
                        .and_then(|mut n| n.write_message(&plain, &mut buf[2..]).map_err(|_| ()));
                    let Ok(n) = sealed else {
                        inflight_w.store(0, Ordering::Relaxed);
                        return;
                    };
                    let res = step(write_sealed(&mut w, &mut buf, n)).await;
                    if is_video {
                        inflight_w.store(0, Ordering::Relaxed);
                        pacer.consume(2 + n, rate);
                    }
                    if res.is_err() {
                        return;
                    }
                    wire_w.fetch_add((2 + n) as u64, Ordering::Relaxed);
                }
            });
            (None, Vec::new(), None, task)
        };

        (
            Out {
                urgent,
                urgent_bytes,
                video,
                video_bytes,
                inflight_bytes,
                pacing_kbps,
                bulk,
                queued,
                wire_bytes,
                room,
                dgram,
                _aux: aux_tasks,
                _hub: hub,
                pong: Arc::default(),
                echo: Arc::default(),
                received: Arc::default(),
                cursor: Arc::default(),
            },
            task,
        )
    }

    /// Video plaintext bytes currently queued waiting for the writer.
    fn video_bytes(&self) -> usize {
        self.video_bytes.load(Ordering::Relaxed)
    }

    /// Video plaintext bytes currently being encrypted/written onto the wire.
    fn inflight_bytes(&self) -> usize {
        self.inflight_bytes.load(Ordering::Relaxed)
    }

    /// Sets the TCP writer's ceiling and reports the rate actually applied.
    fn pace_video(&self, delivery: &video::DeliveryControl, kbps: u32, raw: bool) -> u32 {
        let rate = if self.has_dgram() || raw {
            0
        } else {
            delivery.pacing_kbps(kbps)
        };
        self.pacing_kbps.store(rate, Ordering::Relaxed);
        rate
    }

    /// Sends an unreliable zero-HOL encrypted datagram if QUIC/KCP datagrams are
    /// active; returns `true` when queued on the datagram path, `false` when the
    /// caller should fall back to the Control stream.
    fn dgram(&self, plain: &[u8]) -> bool {
        let Some((tx, cipher)) = &self.dgram else {
            return false;
        };
        let sealed = cipher.lock().ok().and_then(|mut c| c.seal(plain).ok());
        let Some(pkt) = sealed else {
            return false;
        };
        let len = pkt.len() as u64;
        if tx.send(pkt) {
            self.wire_bytes.fetch_add(len, Ordering::Relaxed);
            true
        } else {
            false
        }
    }

    /// Transport-level RTT estimate in ms from QUIC/KCP if available (`0` on TCP).
    fn transport_rtt_ms(&self) -> u32 {
        self.dgram.as_ref().map_or(0, |(tx, _)| tx.rtt_ms())
    }

    /// Whether zero-HOL unreliable datagrams are active on this session.
    fn has_dgram(&self) -> bool {
        self.dgram.is_some()
    }

    /// Queues an urgent binary latest-wins payload (`slot`: `received` or `cursor`).
    fn latest_plain(&self, slot: &Arc<Newest>, plain: Vec<u8>) -> Result<(), Failure> {
        let waited = slot
            .lock()
            .map_err(|_| Failure::Broken)?
            .replace(plain)
            .is_some();
        if waited {
            return Ok(());
        }
        self.urgent
            .send(Outgoing::Latest(slot.clone()))
            .map_err(|_| Failure::Broken)
    }

    /// Reads and resets the count of encrypted wire bytes written so far.
    fn take_wire_bytes(&self) -> u64 {
        self.wire_bytes.swap(0, Ordering::Relaxed)
    }

    /// Queues an urgent plaintext.
    /// Returns: Broken once the writer ended, or when URGENT_BYTES already
    /// wait (the peer reads nothing).
    fn plain(&self, plain: Vec<u8>) -> Result<(), Failure> {
        let cost = plain.len() + URGENT_ENTRY;
        if self.urgent_bytes.fetch_add(cost, Ordering::Relaxed) + cost > URGENT_BYTES {
            self.urgent_bytes.fetch_sub(cost, Ordering::Relaxed);
            return Err(Failure::Broken);
        }
        self.urgent
            .send(Outgoing::Plain(plain))
            .map_err(|_| Failure::Broken)
    }

    /// Queues an urgent message of which only the newest matters (`slot`:
    /// `received` or `cursor`): it replaces the one still waiting, which
    /// keeps its place in the queue.
    /// Returns: Broken once the writer ended.
    fn latest(&self, slot: &Arc<Newest>, msg: &Message) -> Result<(), Failure> {
        let plain = serde_json::to_vec(msg).map_err(|_| Failure::Broken)?;
        let waited = slot
            .lock()
            .map_err(|_| Failure::Broken)?
            .replace(plain)
            .is_some();
        if waited {
            return Ok(());
        }
        self.urgent
            .send(Outgoing::Latest(slot.clone()))
            .map_err(|_| Failure::Broken)
    }

    /// Queues an urgent message unless the one queued under `flag` has not
    /// been written yet (a pong, a probe's echo): answers to a flood of
    /// pings take one place in the queue.
    fn once(&self, flag: &Arc<AtomicBool>, msg: &Message) -> Result<(), Failure> {
        if flag.swap(true, Ordering::Relaxed) {
            return Ok(());
        }
        let plain = serde_json::to_vec(msg).map_err(|_| Failure::Broken)?;
        self.urgent
            .send(Outgoing::Once(flag.clone(), plain))
            .map_err(|_| Failure::Broken)
    }

    /// Queues an urgent message (in parts when long).
    fn json<T: Serialize>(&self, msg: &T) -> Result<(), Failure> {
        for part in plaintexts(msg)? {
            self.plain(part)?;
        }
        Ok(())
    }

    /// Queues one chunk of a video frame.
    fn chunk(&self, chunk: Vec<u8>) -> Result<(), Failure> {
        let len = chunk.len();
        self.video_bytes.fetch_add(len, Ordering::Relaxed);
        self.queued.fetch_add(1, Ordering::Relaxed);
        self.video.send(chunk).map_err(|_| {
            self.video_bytes.fetch_sub(len, Ordering::Relaxed);
            self.queued.fetch_sub(1, Ordering::Relaxed);
            Failure::Broken
        })
    }

    /// Queues one bulk plaintext (file transfer piece or large clipboard blob)
    /// strictly below `urgent` and `video` priority.
    fn bulk(&self, chunk: Vec<u8>) -> Result<(), Failure> {
        self.queued.fetch_add(1, Ordering::Relaxed);
        self.bulk.send(chunk).map_err(|_| Failure::Broken)
    }

    /// Queues a bulk JSON message (in parts when long) below video priority.
    fn bulk_json<T: Serialize>(&self, msg: &T) -> Result<(), Failure> {
        for part in plaintexts(msg)? {
            self.bulk(part)?;
        }
        Ok(())
    }

    /// Sends texts and images on the same ordered stream as file offers. The
    /// receiver has one multipart assembler, so a copy must not interrupt an
    /// earlier image. Input, acknowledgements and video may pass either one.
    fn clipboard(&self, queue: &Option<Arc<media::Queue>>, msg: &Message) -> Result<(), Failure> {
        let entry = match msg {
            Message::Clipboard { text } => Crossed::Text(text),
            Message::ClipboardImage { png } => Crossed::Png(png),
            _ => unreachable!("clipboard offer"),
        };
        // JSON escapes can exceed MAX_MESSAGE even within MAX_TEXT. Reject
        // the entire copy before queuing any part, preserving transport errors.
        if let Ok(parts) = plaintexts(msg) {
            for part in parts {
                self.bulk(part)?;
            }
            clip_history(queue, "controller", entry);
        }
        Ok(())
    }

    /// Waits until the writer drains another video or bulk chunk.
    async fn wait_video_drain(&self) {
        self.room.notified().await;
    }

    /// Waits for room to start one whole clipboard document or file piece.
    async fn bulk_room(&self) {
        loop {
            // Register before testing the counts so the last drain cannot be missed.
            let drained = self.room.notified();
            if self.queued.load(Ordering::Relaxed) < BULK_ROOM
                && self.video_bytes.load(Ordering::Relaxed) < BULK_VIDEO_BYTES
            {
                return;
            }
            drained.await;
        }
    }

    /// Queues a message that keeps its place among the video's chunks: a
    /// stream's description goes after the old stream's frames and before
    /// the new one's.
    fn in_video<T: Serialize>(&self, msg: &T) -> Result<(), Failure> {
        for part in plaintexts(msg)? {
            self.chunk(part)?;
        }
        Ok(())
    }

    /// Waits until what is urgent so far was written and flushed.
    async fn flush(&self) {
        let (done, wait) = tokio::sync::oneshot::channel();
        if self.urgent.send(Outgoing::Flushed(done)).is_ok() {
            let _ = wait.await;
        }
    }
}

/// A message's plaintexts: itself, or its parts when it is longer than a
/// frame takes.
fn plaintexts<T: Serialize>(msg: &T) -> Result<Vec<Vec<u8>>, Failure> {
    let plain = serde_json::to_vec(msg).map_err(|_| Failure::Broken)?;
    if plain.len() <= MAX_PLAINTEXT {
        return Ok(vec![plain]);
    }
    split(&plain).ok_or(Failure::Broken)
}

/// Tags one Opus packet of the host's sound for the wire.
fn sound_packet(opus: &[u8]) -> Vec<u8> {
    let mut packet = Vec::with_capacity(1 + opus.len());
    packet.push(media::AUDIO_TAG);
    packet.extend_from_slice(opus);
    packet
}

/// Starts a plaintext that is one part of a message longer than a frame.
const PART_TAG: u8 = 0x02;
/// Bytes before a part's piece: the tag, its index and the count (u16 each).
const PART_HEADER: usize = 5;
/// Longest message sent in parts.
const MAX_MESSAGE: usize = 4 << 20;

/// Splits a long message into parts that each fit a frame.
/// Returns: None when it is longer than MAX_MESSAGE.
fn split(plain: &[u8]) -> Option<Vec<Vec<u8>>> {
    if plain.len() > MAX_MESSAGE {
        return None;
    }
    let room = MAX_PLAINTEXT - PART_HEADER;
    let count = u16::try_from(plain.len().div_ceil(room)).ok()?;
    Some(
        plain
            .chunks(room)
            .enumerate()
            .map(|(i, piece)| {
                let mut part = Vec::with_capacity(PART_HEADER + piece.len());
                part.push(PART_TAG);
                part.extend_from_slice(&(i as u16).to_be_bytes());
                part.extend_from_slice(&count.to_be_bytes());
                part.extend_from_slice(piece);
                part
            })
            .collect(),
    )
}

/// Puts a message sent in parts back together; the parts of one message
/// arrive in order, one message at a time.
#[derive(Default)]
struct Parts {
    buf: Vec<u8>,
    next: u16,
}

impl Parts {
    /// Takes one part.
    /// Returns: the whole message after its last part; an error for a part
    /// out of order, a malformed one, or a message past MAX_MESSAGE.
    fn push(&mut self, part: &[u8]) -> Result<Option<Vec<u8>>, Failure> {
        let (idx, count) = match part {
            [PART_TAG, i0, i1, c0, c1, ..] => (
                u16::from_be_bytes([*i0, *i1]),
                u16::from_be_bytes([*c0, *c1]),
            ),
            _ => return Err(Failure::Broken),
        };
        let piece = &part[PART_HEADER..];
        if idx != self.next || idx >= count || self.buf.len() + piece.len() > MAX_MESSAGE {
            return Err(Failure::Broken);
        }
        self.buf.extend_from_slice(piece);
        if idx + 1 == count {
            self.next = 0;
            return Ok(Some(std::mem::take(&mut self.buf)));
        }
        self.next += 1;
        Ok(None)
    }
}

/// Aborts a task when dropped (the reader of an ending session).
struct AbortOnDrop(tokio::task::JoinHandle<()>);

impl Drop for AbortOnDrop {
    fn drop(&mut self) {
        self.0.abort();
    }
}

/// Keeps an established single-stream (TCP / local / test) session alive.
#[cfg(any(windows, target_os = "macos", target_os = "linux", test))]
async fn run<S: AsyncRead + AsyncWrite + Unpin + Send + 'static>(
    ch: Channel<S>,
    stop: &Notify,
    side: Side,
    clipboard: Option<Shared>,
) -> Result<(), Failure> {
    run_with_media(
        ch,
        stop,
        side,
        clipboard,
        crate::transport::TransportKind::Tcp,
        None,
    )
    .await
}

/// Keeps an established session alive across TCP, QUIC (BBR + multi-stream +
/// RFC 9221 datagrams), or KCP-Turbo (multi-stream + datagrams): runs pings,
/// sub-second `DeliveryControl`, token-bucket pacing, per-stage `SessionDiag`
/// spike capture, `AutoResolution`, and ends on `bye`, silence, a broken
/// channel or a local stop.
async fn run_with_media<S: AsyncRead + AsyncWrite + Unpin + Send + 'static>(
    ch: Channel<S>,
    stop: &Notify,
    #[cfg_attr(
        not(any(windows, target_os = "macos", target_os = "linux")),
        allow(unused_mut)
    )]
    mut side: Side,
    clipboard: Option<Shared>,
    transport_kind: crate::transport::TransportKind,
    active_media: Option<ActiveMedia>,
) -> Result<(), Failure> {
    let Channel { stream, noise, buf } = ch;
    let (mut rd, wr) = tokio::io::split(stream);
    // Sent by a writer of its own (Out), received here: the Noise state is
    // shared, each side holding it briefly.
    let noise = Arc::new(Mutex::new(noise));

    // The video reader reports its end in order after its last packet. Bulk
    // and datagram senders can keep this channel open indefinitely on their own.
    let (aux_tx, mut aux_rx) = mpsc::channel::<Option<Vec<u8>>>(128);
    let receives_video = matches!(side, Side::Controller { .. });
    let mut aux_readers: Vec<AbortOnDrop> = Vec::new();
    let has_aux = active_media.is_some();
    let out_aux = active_media.map(|am| {
        let crate::transport::OpenedMedia {
            mut video_rx,
            video_tx,
            mut bulk_rx,
            bulk_tx,
            dgram_tx,
            mut dgram_rx,
            _hub,
        } = am.opened;
        let crate::transport::ChannelKeys { video, bulk, dgram } = am.keys;
        let dgram = Arc::new(Mutex::new(dgram));

        // Split directional StreamCiphers cleanly? Wait: StreamCipher holds
        // send+recv in one struct, so wrap Video and Bulk ciphers only for rx/tx:
        // Video stream is host->controller, Bulk stream is bidirectional; wrap
        // each StreamCipher in an Arc<Mutex> so independent reader/writer tasks
        // never contend on the Control Noise lock.
        let video_cipher_w = Arc::new(Mutex::new(video));
        let video_cipher_r = video_cipher_w.clone();
        let bulk_cipher_w = Arc::new(Mutex::new(bulk));
        let bulk_cipher_r = bulk_cipher_w.clone();
        let dgram_r = dgram.clone();

        // Video auxiliary stream reader task.
        let v_tx = aux_tx.clone();
        aux_readers.push(AbortOnDrop(tokio::spawn(async move {
            let mut fbuf = Vec::with_capacity(MAX_FRAME);
            loop {
                let mut head = [0u8; 2];
                if video_rx.read_exact(&mut head).await.is_err() {
                    break;
                }
                let n = u16::from_be_bytes(head) as usize;
                if n < crate::transport::AEAD_TAG_LEN {
                    break;
                }
                fbuf.resize(n, 0);
                if video_rx.read_exact(&mut fbuf).await.is_err() {
                    break;
                }
                let ok = video_cipher_r
                    .lock()
                    .ok()
                    .is_some_and(|mut c| c.open_in_place(&mut fbuf).is_ok());
                if !ok {
                    break;
                }
                if v_tx.send(Some(std::mem::take(&mut fbuf))).await.is_err() {
                    return;
                }
            }
            if receives_video {
                let _ = v_tx.send(None).await;
            }
        })));

        // Bulk auxiliary stream reader task.
        let b_tx = aux_tx.clone();
        aux_readers.push(AbortOnDrop(tokio::spawn(async move {
            let mut fbuf = Vec::with_capacity(MAX_FRAME);
            loop {
                let mut head = [0u8; 2];
                if bulk_rx.read_exact(&mut head).await.is_err() {
                    break;
                }
                let n = u16::from_be_bytes(head) as usize;
                if n < crate::transport::AEAD_TAG_LEN {
                    break;
                }
                fbuf.resize(n, 0);
                if bulk_rx.read_exact(&mut fbuf).await.is_err() {
                    break;
                }
                let ok = bulk_cipher_r
                    .lock()
                    .ok()
                    .is_some_and(|mut c| c.open_in_place(&mut fbuf).is_ok());
                if !ok {
                    break;
                }
                if b_tx.send(Some(std::mem::take(&mut fbuf))).await.is_err() {
                    break;
                }
            }
        })));

        // Unreliable zero-HOL datagram reader task (audio, cursor, RTT probes).
        let d_tx = aux_tx;
        aux_readers.push(AbortOnDrop(tokio::spawn(async move {
            while let Some(pkt) = dgram_rx.recv().await {
                let plain = dgram_r.lock().ok().and_then(|mut c| c.open(&pkt).ok());
                if let Some(p) = plain {
                    // Unreliable: drop silently if main loop is momentarily full.
                    let _ = d_tx.try_send(Some(p));
                }
            }
        })));

        OutAux {
            video_tx,
            bulk_tx,
            video_cipher: video_cipher_w,
            bulk_cipher: bulk_cipher_w,
            dgram_tx,
            dgram_cipher: dgram,
            hub: _hub,
        }
    });
    let _aux_readers = aux_readers;

    let (out, writer) = Out::start_with_media(wr, noise.clone(), buf, out_aux);
    let _writer = AbortOnDrop(writer);
    let (frames_tx, mut frames) = mpsc::channel::<Vec<u8>>(64);
    // A host stays awake while someone is connected.
    let _awake = matches!(side, Side::Host { .. }).then(crate::power::keep_awake);
    // Sending or showing video: the system does not slow the process.
    let _busy = matches!(
        side,
        Side::Host { video: true, .. } | Side::Controller { .. }
    )
    .then(crate::power::busy);
    let _reader = AbortOnDrop(tokio::spawn(async move {
        while let Ok(f) = read_frame(&mut rd).await {
            if frames_tx.send(f).await.is_err() {
                break;
            }
        }
    }));
    // The host's video starts once the controller said which codecs it
    // decodes (or after CODECS_WAIT, in H.264): the codec decides which
    // encoder it takes.
    let wants_video = matches!(side, Side::Host { video: true, .. });
    // A viewer that says when it shows no picture (`recovery`): its key-frame
    // requests are never counted as key frames it could not use.
    let viewer_says = matches!(
        side,
        Side::Host {
            says_no_picture: true,
            ..
        }
    );
    let compact_ctrl = match &side {
        Side::Host { compact_ctrl, .. } => *compact_ctrl,
        Side::Controller { host, .. } => host.has(feature::COMPACT_CTRL),
    };
    let may_hear = matches!(side, Side::Host { sound: true, .. });
    let mut source: Option<video::Source> = None;
    // The host's sound, while the controller asks for it.
    let mut sound: Option<audio::Source> = None;
    // Until when the host waits for the codecs: once, and no longer once
    // they came (regression: the elapsed wait ran again whenever a recovery
    // step dropped the video, which then opened on the primary display as
    // for a controller that names no codecs — none on a Mac).
    let mut codecs_due = wants_video.then(|| tokio::time::Instant::now() + CODECS_WAIT);
    // A NanoKVM session's capture card and its input to the wired
    // computer, which replace the host's screen and input service.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let (card, mut hid, local) = match &mut side {
        Side::Host { kvm, .. } => match kvm.take() {
            Some(w) => (Some(w.chosen.video), Some(w.hid), w.local),
            None => (None, None, false),
        },
        Side::Controller { .. } => (None, None, false),
    };
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let wired = card.is_some();
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let wired = false;
    // The capture card's own pictures may go as they come (Raw).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let raw = wired && crate::kvm::raw_here();
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let raw = false;
    // This computer's own NanoKVM pane takes Raw for Auto: nothing to
    // encode, nothing on the network.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let auto: Option<String> = (local && raw).then(|| crate::kvm::RAW.into());
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let auto: Option<String> = None;
    // The host's input service (dropping it releases what it holds), and
    // the displays the controller may choose from, with the one shown.
    // Both may wait on the system (Wayland's portal): off the network's
    // threads.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let injects = matches!(side, Side::Host { input: true, .. }) && !wired;
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let injects = false;
    let lists = wants_video && !wired;
    #[cfg_attr(
        not(any(windows, target_os = "macos", target_os = "linux")),
        allow(unused_variables)
    )]
    let (injector, mut displays) = if injects || lists {
        tokio::task::spawn_blocking(move || {
            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
            let injector = injects.then(crate::input::Injector::default);
            #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
            let injector = ();
            let displays = if lists { video::displays() } else { Vec::new() };
            (injector, displays)
        })
        .await
        .map_err(|_| Failure::Broken)?
    } else {
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        let injector = None;
        #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
        let injector = ();
        (injector, Vec::new())
    };
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let mut injector = injector;
    // On X11 the injector's thread asks again, just before each event,
    // whether a person's input may reach Kyokai's windows.
    #[cfg(target_os = "linux")]
    if let (Some(inj), Side::Host { access, .. }) = (injector.as_mut(), &side) {
        inj.set_gate(Arc::new(kyokai_gate(access.clone())));
    }
    // What this Mac lets the session do, for the log (the helper's agent
    // has grants of its own).
    #[cfg(target_os = "macos")]
    if matches!(side, Side::Host { .. }) && crate::agent::link().is_none() {
        let p = crate::mac::permissions(false);
        log::info!(
            "host session: screen recording {}, accessibility {}",
            p.screen,
            p.accessibility
        );
    }
    // A controller says which codecs it decodes before anything else;
    // a resumed one first gives the viewer's quality and codec again, so
    // the host opens the video as the viewer chose.
    if let Side::Controller { choices, host, .. } = &side {
        let multi = host.has(feature::MULTI_DISPLAY);
        let (again, software): (Vec<Value>, bool) = choices
            .lock()
            .map(|c| {
                let again = [
                    c.quality.clone(),
                    c.codec.clone(),
                    c.audio.clone(),
                    c.lock_after.clone(),
                    multi.then(|| c.displays_watch.clone()).flatten(),
                ];
                (again.into_iter().flatten().collect(), c.software)
            })
            .unwrap_or_default();
        for m in again {
            if let Ok(m) = serde_json::from_value::<Message>(m) {
                out.json(&m)?;
            }
        }
        let (decode, i444) = tokio::task::spawn_blocking(move || video::decodable(!software))
            .await
            .unwrap_or_default();
        out.json(&Message::Codecs { decode, i444 })?;
    }
    let (queue, control, choices, gate) = match &side {
        Side::Controller {
            queue,
            control,
            choices,
            input,
            host,
            ..
        } => (
            Some(queue.clone()),
            Some(control.clone()),
            Some(choices.clone()),
            Some((input.clone(), host.has(feature::INPUT_SYNC))),
        ),
        Side::Host { .. } => (None, None, None, None),
    };
    // A host without the `wake` action is woken by a Shift press instead.
    let host_wakes = matches!(&side, Side::Controller { host, .. } if host.has(feature::WAKE));
    let host_recovers =
        matches!(&side, Side::Controller { host, .. } if host.has(feature::RECOVERY));
    let host_multi_display =
        matches!(&side, Side::Controller { host, .. } if host.has(feature::MULTI_DISPLAY));
    // How long this side waits on a silent path before moving to the relay.
    let silent_after = match &side {
        Side::Controller { host, .. } if !host.has(feature::MOVE) => SILENT_OLD,
        _ => SILENT,
    };
    let ping_after = if has_aux { QUIET / 2 } else { QUIET };
    // Where a host's controller comes from (`net::drop_direct`).
    let path = match &side {
        Side::Host { path, .. } => *path,
        Side::Controller { .. } => None,
    };
    let meter = match &side {
        Side::Controller { meter, .. } => Some(meter.clone()),
        Side::Host { .. } => None,
    };
    // Clipboard sharing, when the session may: local copies go out, the
    // other side's items are put on the local clipboard; files go through
    // their transfers.
    let (text_ok, files_ok) = clipboard
        .as_ref()
        .map_or((false, false), |s| (s.text, s.files));
    let mut clip = clipboard.map(|s| crate::clipboard::share(s.board, files_ok));
    let mut transfers =
        files_ok.then(|| crate::files::Transfers::new(MAX_PLAINTEXT - crate::files::HEADER));
    // A resumed controller starts with the viewer's existing choice. Hosts
    // and viewers without a local preference keep the original defaults.
    let mut clip_use = choices
        .as_ref()
        .and_then(|c| c.lock().ok().map(|c| c.clipboard))
        .unwrap_or_default();
    if let Some(c) = &mut clip {
        c.set_use(clip_use.share, clip_use.front);
    }
    let mut receiving_files: Option<Vec<crate::files::Entry>> = None;
    let mut encode_png = ClipboardJob::new(|image| crate::clipboard::to_png(&image));
    let mut decode_png =
        ClipboardJob::new(|png: String| crate::clipboard::from_png(&png).map(|image| (png, image)));
    #[cfg(any(windows, target_os = "macos"))]
    let display_state: Arc<std::sync::Mutex<crate::display_mode::DisplayModeState>> = Arc::new(
        std::sync::Mutex::new(crate::display_mode::DisplayModeState::default()),
    );
    #[cfg(any(windows, target_os = "macos"))]
    let mut dynamic_size_active = false;
    #[cfg(target_os = "macos")]
    let mut headless_tried = false;
    // The host's pointer, which the captured picture leaves out (a
    // NanoKVM's picture has the wired computer's own).
    let mut pointer = (wants_video && !wired).then(PointerWatch::start);
    let mut pointer_sent: Option<(Option<usize>, (i32, i32), bool)> = None;
    let mut control = match &control {
        Some(c) => Some(c.lock().await),
        None => None,
    };
    let mut reassembler = media::Reassembler::default();
    let mut stream_reassemblers = media::StreamReassemblers::default();
    let mut receiving_multi = false;
    let mut stream_acks: std::collections::HashMap<u8, Arc<Newest>> =
        std::collections::HashMap::new();
    let mut stream_key_asked: std::collections::HashMap<u8, Instant> =
        std::collections::HashMap::new();
    let mut parts = Parts::default();
    // Finish assembling the old document to keep the wire in sync, but
    // never apply a copy that crossed a change of clipboard ownership.
    let mut retired_copy = false;
    let mut frame_no: u32 = 0;
    // The newest frame the controller acknowledged: frames wait at the
    // capture (which keeps only the newest picture) instead of piling up in
    // the transport's buffers on a slow path. Since when the frames in
    // flight have waited for an acknowledgement, and whether that wait was
    // logged as a slow path (ACK_SLOW).
    let mut acked: u32 = 0;
    let mut acked_at = Instant::now();
    let mut slow_logged = false;
    // The recovery of the host's picture (`recovery`): troubles in a row, since
    // when the stream has gone without trouble, since when a picture has
    // been due (the stream opened, a key frame was asked for) with no frame
    // sent, and when the last step was taken; when the video opens again
    // (or the placeholder tries the screen), the next time in the next
    // codec.
    let mut trouble: u32 = 0;
    let mut good_since = Instant::now();
    let mut due_since: Option<Instant> = None;
    let mut stepped_at: Option<Instant> = None;
    let mut reopen_at: Option<tokio::time::Instant> = None;
    let mut next_codec = false;
    // When the stream last stepped to the next codec, and how often it went
    // back to the first: a codec that failed once is tried again after
    // CODEC_BACK without trouble (twice at most), so one bad moment does
    // not keep a stream on a worse codec for good.
    let mut stepped_codec: Option<Instant> = None;
    let mut codec_returns = 0u8;
    // The display the viewer chose (None: the primary), kept while the
    // stream is closed or the placeholder shows.
    let mut want_display: Option<video::Display> = None;
    // The last key frame sent (its number and when), and the key frames the
    // controller asked for again a while after it had one: ones it could not
    // use.
    let mut key_sent: Option<(u32, Instant)> = None;
    let mut unused_keys: u32 = 0;
    // Whether the system reported the display off at the last look.
    let mut dark = false;
    let mut ping = tokio::time::interval(PING_EVERY);
    // RustDesk's QoS on the host: one probe a second, frames counted per
    // second, frame rate and bitrate applied to the source.
    let mut qos = rustdesk_qos::VideoQoS::default();
    // The stream's size the viewer chose (`quality`'s `size`).
    let mut size = video::Size::Auto;
    // The host's codec choice: what the controller decodes (and in full
    // colour), whether its viewer wants full colour, whether this host had a
    // free hardware HEVC encoder when the codecs came (kept, so the stream's
    // own encoder does not change the choice), and the candidates the
    // current source was opened from.
    let mut decodes: (Vec<String>, Vec<String>) = Default::default();
    let mut hevc_first = false;
    let mut full_colour = false;
    // The viewer's codec (None: Auto), and what this host offers.
    let mut preferred: Option<String> = auto.clone();
    let mut offer: Vec<String> = Vec::new();
    let mut chosen: Vec<video::Choice> = Vec::new();
    if wants_video {
        qos.on_connection_open(QOS_VIEWER);
        qos.new_display(QOS_DISPLAY.into());
        // RustDesk's adaptive bitrate: the ratio follows how busy the
        // screen is and what the path takes, instead of staying the
        // preset's (which held 1080p at about 1.4 Mbit/s).
        qos.set_support_changing_quality(QOS_DISPLAY, true);
    }
    let mut probe = tokio::time::interval(Duration::from_secs(1));
    let mut fast_tick = tokio::time::interval(Duration::from_millis(80));
    fast_tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
    let mut probe_sent: Option<Instant> = None;
    // TestDelay has no sequence number. Drain an outstanding old-path echo
    // before issuing the next probe so its elapsed time cannot train the new path.
    let mut stale_probe = false;
    let mut dgram_probe_seq: u32 = 0;
    let mut dgram_probe_sent: Option<(u32, Instant)> = None;
    let mut last_delay = 0u32;
    let mut last_desired_kbps = 0u32;
    // The frames that may go ahead of the acknowledgements (`video::window`),
    // plus delivery-aware pacing/byte/age budgeting (`DeliveryControl`),
    // automatic resolution hysteresis (`AutoResolution`), and ring-buffer
    // spike diagnostics (`SessionDiag`).
    let mut window = IN_FLIGHT;
    let mut delivery = video::DeliveryControl::default();
    let mut auto_res = video::AutoResolution::default();
    let mut applied_quality = None;
    let mut diag = crate::diag::SessionDiag::new(transport_kind.as_str(), Instant::now());
    let mut last_path_switches = 0u32;
    // The viewer's frame-rate cap, when a person's input last came, and the
    // bitrate last set (kbit/s), for the input boost.
    let mut fps_cap = rustdesk_qos::FPS;
    let mut active_fps = rustdesk_qos::INIT_FPS;
    #[cfg_attr(
        not(any(windows, target_os = "macos", target_os = "linux")),
        allow(unused_mut)
    )]
    let mut input_at: Option<Instant> = None;
    let mut last_kbps = 0u32;
    let mut sent_this_second = 0usize;
    let mut sent_bytes_this_second = 0u64;
    // The microseconds this second's frames took from picture to frame.
    let mut took_this_second = 0u64;
    // The controller retries recovery for a gap or a lagging reader once
    // per second (`key_due`), independently of new frame arrivals.
    let mut key_asked: Option<Instant> = None;
    let mut key_check = tokio::time::interval(KEY_AGAIN);
    // A controller's input gate, looked at every INPUT_TICK: it tells the
    // GUI whether input is paused and reconciles what the host holds once
    // the queue is empty. Once the host's stats show that it sends video,
    // only confirmed control round trips refresh its liveness mark.
    let mut input_tick = tokio::time::interval(INPUT_TICK);
    let mut told_paused: Option<bool> = None;
    let mut host_sends_video = false;
    // The host's record of what this session's input holds on it, and
    // where the pointer was last, for a controller's `sync`.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let mut held = crate::input::Held::default();
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let mut pointer_at = (0.5f32, 0.5f32);
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let mut pointer_display: Option<usize> = None;
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    let mut default_area: Option<crate::input::Area> = None;
    // Multi-display watch state (`multi-display`): non-empty when streaming
    // two or more displays simultaneously over `STREAM_CHUNK_TAG`.
    let mut watched: Vec<usize> = Vec::new();
    let mut multi_streams: Vec<MultiStream> = Vec::new();
    let mut multi_cursor: usize = 0;
    let mut heard = Instant::now();
    let mut plain = vec![0u8; MAX_FRAME];
    // Auxiliary media or one-way input can still arrive while control
    // replies are stuck. Watch the return path separately from idle expiry.
    let mut last_return = heard;
    let mut ping_out: Option<Instant> = None;
    // One delayed control reply is allowed while other traffic still arrives.
    // A second missed reply ends the path.
    let mut missed_returns = 0u8;
    let mut dropped_link = false;
    let mut watch = tokio::time::interval(WATCH_EVERY);
    // Whether this session holds the block or privacy mode; checked every
    // second, since the host user can lift them.
    #[cfg_attr(not(windows), allow(unused_mut))]
    let mut holding = false;
    #[cfg(windows)]
    let mut lock_after = LockAfter::default();
    let mut block_check = tokio::time::interval(Duration::from_secs(1));
    #[cfg(windows)]
    if let Some(inj) = &injector {
        out.json(&offered(inj))?;
    }
    // The wired computer takes Ctrl+Alt+Del like any keys.
    if wired {
        out.json(&Message::Actions {
            ctrl_alt_del: true,
            blocked: false,
            privacy: false,
        })?;
    }
    // Takes the next recovery step for a stream whose picture does not reach
    // the viewer (`recovery`), and says why in the log: the stream is dropped
    // and opened again (soon, or in the next codec), or the placeholder
    // shows while the screen is tried again.
    macro_rules! trouble {
        ($why:expr) => {{
            let why: String = $why;
            let mut next = recovery(trouble);
            trouble = trouble.saturating_add(1);
            if next == Recovery::NextCodec && chosen.len() <= 1 {
                next = recovery(trouble);
                trouble = trouble.saturating_add(1);
            }
            log::info!(
                "host session: the video so far: {frame_no} frames sent, {acked} acknowledged, a key frame sent since the last ask: {}, {unused_keys} key frames asked again, the display off: {dark}",
                key_sent.is_some()
            );
            let now = Instant::now();
            (good_since, due_since, stepped_at, unused_keys) = (now, None, Some(now), 0);
            match next {
                Recovery::Reopen(after) => {
                    log::info!("host session: {why}: opening the video again in {} s", after.as_secs());
                    source = None;
                    reopen_at = Some(tokio::time::Instant::now() + after);
                }
                Recovery::NextCodec => {
                    log::info!("host session: {why}: opening the video again in the next codec");
                    stepped_codec = Some(now);
                    source = None;
                    next_codec = true;
                    reopen_at = Some(tokio::time::Instant::now());
                }
                Recovery::Placeholder(after) => {
                    log::info!("host session: {why}: the placeholder shows, the screen is tried again in {} s", after.as_secs());
                    if source.as_ref().is_none_or(|s| s.why.is_none()) {
                        let p = video::Source::pattern("retrying", &why);
                        announce(&out, &p, &displays)?;
                        acked = frame_no;
                        p.set_room(window);
                        source = Some(p);
                    }
                    reopen_at = Some(tokio::time::Instant::now() + after);
                }
            }
        }};
    }
    // Opening the video: the newest open asked for (`opening`, by number),
    // its result coming back through `opened` while the session goes on.
    let (opened_tx, mut opened_rx) =
        tokio::sync::mpsc::unbounded_channel::<(u64, video::Source, Vec<video::Display>)>();
    let mut opening: Option<u64> = None;
    let mut reopen_again = false;
    let mut opens: u64 = 0;
    // Opens the video on a display (None: the primary) from the chosen
    // candidates (without the first after NextCodec), once the old capture
    // let go of its encoder (dropping it parks its thread, which
    // Source::open waits for). Opening blocks for as long as a second: it
    // runs off the network's threads and beside this loop, so input,
    // acknowledgements and probes go on meanwhile; `opened!` takes the
    // result. A newer open makes an older one's result void.
    macro_rules! reopen {
        ($display:expr) => {{
            let display = $display;
            want_display = display;
            source = None;
            // One open at a time: the capture and the encoder of one may
            // not be let go yet; another asked for meanwhile follows it.
            if opening.is_some() {
                reopen_again = true;
            } else {
                let mut wanted = chosen.clone();
                if std::mem::take(&mut next_codec) && wanted.len() > 1 {
                    wanted.remove(0);
                }
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                let card = card.clone();
                // The encoder opens at the frame rate and bitrate the session
                // keeps, at the size the viewer chose (promoting Auto to Native
                // while dynamic-display is active so Retina pixels are kept 1:1).
                #[cfg(any(windows, target_os = "macos"))]
                let effective_size = if dynamic_size_active && matches!(size, video::Size::Auto) {
                    video::Size::Native
                } else {
                    auto_res.effective(size)
                };
                #[cfg(not(any(windows, target_os = "macos")))]
                let effective_size = auto_res.effective(size);
                let want = video::Want {
                    fps: qos.fps(),
                    ratio: qos.ratio(),
                    size: effective_size,
                };
                opens += 1;
                opening = Some(opens);
                reopen_at = None;
                let (tx, number) = (opened_tx.clone(), opens);
                tokio::spawn(async move {
                    let (s, list) = tokio::task::spawn_blocking(move || {
                        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                        if let Some(card) = card {
                            return (video::Source::kvm(&card, &wanted), Vec::new());
                        }
                        (
                            video::Source::open(display, &wanted, want),
                            video::displays(),
                        )
                    })
                    .await
                    .unwrap_or_else(|_| {
                        (
                            video::Source::pattern("retrying", "the capture failed"),
                            Vec::new(),
                        )
                    });
                    let _ = tx.send((number, s, list));
                });
            }
        }};
    }
    // Opening multi-display streams (`multi-display`): one generation at a time,
    // opened sequentially off the async runtime so hardware encoder ownership
    // goes to the primary watched display first.
    let (multi_opened_tx, mut multi_opened_rx) =
        tokio::sync::mpsc::unbounded_channel::<(u64, Vec<MultiStream>, Vec<video::Display>)>();
    let mut multi_opening: Option<u64> = None;
    let mut multi_reopen_again = false;
    let mut multi_opens: u64 = 0;
    macro_rules! reopen_multi {
        () => {{
            source = None;
            opening = None;
            reopen_at = None;
            multi_streams.clear();
            if multi_opening.is_some() {
                multi_reopen_again = true;
            } else {
                let wanted = chosen.clone();
                let indices = watched.clone();
                let list_now = displays.clone();
                let want = video::Want {
                    fps: qos.fps(),
                    ratio: qos.ratio(),
                    size: auto_res.effective(size),
                };
                multi_opens += 1;
                multi_opening = Some(multi_opens);
                let (tx, number) = (multi_opened_tx.clone(), multi_opens);
                tokio::spawn(async move {
                    let (opened_list, fresh) = tokio::task::spawn_blocking(move || {
                        let fresh = video::displays();
                        let cur = if fresh.is_empty() {
                            list_now
                        } else {
                            fresh.clone()
                        };
                        let mut out = Vec::new();
                        for idx in indices {
                            let Some(&disp) = cur.get(idx) else {
                                continue;
                            };
                            let mut s = video::Source::open(Some(disp), &wanted, want);
                            s.start.stream = Some(idx);
                            s.start.size = Some(size.name());
                            out.push(MultiStream {
                                index: idx,
                                display: disp,
                                source: s,
                                frame_no: 0,
                                acked: 0,
                                key_sent: None,
                            });
                        }
                        (out, cur)
                    })
                    .await
                    .unwrap_or_default();
                    let _ = tx.send((number, opened_list, fresh));
                });
            }
        }};
    }
    // Takes an opened stream: describes it to the controller with the
    // displays as they are now. A source that is the placeholder (it did
    // not open, or panicked) is trouble for the recovery.
    macro_rules! opened {
        ($s:expr, $list:expr) => {{
            let (mut s, list): (video::Source, Vec<video::Display>) = ($s, $list);
            if !list.is_empty() {
                displays = list;
            }
            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
            {
                default_area = s.display.map(area);
                if let Some(inj) = injector.as_mut() {
                    inj.set_area(default_area);
                }
            }
            s.start.size = Some(size.name());
            announce(&out, &s, &displays)?;
            if let Some(p) = pointer.as_mut() {
                p.show(s.display.map(area));
            }
            // The new stream starts with the window open: frames of the
            // old one still unacknowledged are not waited for.
            acked = frame_no;
            delivery.clear_in_flight();
            s.set_room(window);
            // A host without screen capture (no capture code for this
            // system) never gets a picture by trying again.
            let why = s
                .why
                .clone()
                .filter(|_| s.start.placeholder.as_deref() != Some("cannot-capture"));
            source = Some(s);
            pointer_sent = None;
            reopen_at = None;
            due_since = Some(Instant::now());
            key_sent = None;
            // No codec in common: nothing to try until the controller's
            // codecs or choice change (which open the video again).
            if let Some(why) = why
                && !chosen.is_empty()
            {
                trouble!(why);
            }
        }};
    }
    let outcome: Result<(), Failure> = async { loop {
        tokio::select! {
            _ = stop.notified() => {
                let _ = out.json(&Message::Bye);
                // The stream stays open until the peer read the goodbye and
                // closed its end (or BYE_WAIT passed): closed first, the
                // peer's next write would fail and it would take the
                // connection for lost and resume it.
                let _ = tokio::time::timeout(BYE_WAIT, async {
                    out.flush().await;
                    while frames.recv().await.is_some() {}
                })
                .await;
                return Ok(());
            }
            Some((number, s, list)) = opened_rx.recv() => {
                // An open a newer one replaced: its source is dropped here,
                // which stops its capture.
                if opening != Some(number) {
                    continue;
                }
                opening = None;
                // Asked for again while it opened: that one goes now, this
                // one is let go (dropping it stops its capture).
                if std::mem::take(&mut reopen_again) {
                    drop((s, list));
                    reopen!(want_display);
                    continue;
                }
                #[cfg(target_os = "macos")]
                if !wired
                    && wants_video
                    && !headless_tried
                    && s.why.as_deref() == Some("no-display")
                {
                    headless_tried = true;
                    let state = display_state.clone();
                    let applied = tokio::task::spawn_blocking(move || {
                        state
                            .lock()
                            .ok()
                            .and_then(|mut st| st.ensure_headless_display())
                    })
                    .await
                    .ok()
                    .flatten();
                    if let Some(applied) = applied {
                        dynamic_size_active = true;
                        drop((s, list));
                        reopen!(applied.display);
                        continue;
                    }
                }
                opened!(s, list);
            }
            Some((number, opened_list, fresh)) = multi_opened_rx.recv() => {
                if multi_opening != Some(number) {
                    continue;
                }
                multi_opening = None;
                if std::mem::take(&mut multi_reopen_again) {
                    drop(opened_list);
                    if watched.len() >= 2 {
                        reopen_multi!();
                    }
                    continue;
                }
                if !fresh.is_empty() {
                    displays = fresh;
                }
                if opened_list.len() < 2 {
                    // Fewer than two displays available now: fall back to single-display mode.
                    watched.clear();
                    multi_streams.clear();
                    want_display = opened_list.first().map(|m| m.display);
                    drop(opened_list);
                    reopen!(want_display);
                    continue;
                }
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                {
                    default_area = Some(area(opened_list[0].display));
                    if let Some(inj) = injector.as_mut() {
                        inj.set_area(default_area);
                    }
                }
                if displays.len() >= 2 {
                    out.in_video(&Message::Displays {
                        list: displays.clone(),
                        current: opened_list[0].index,
                    })?;
                }
                if let Some(p) = pointer.as_mut() {
                    p.show_many(
                        opened_list
                            .iter()
                            .map(|m| (m.index, area(m.display)))
                            .collect(),
                    );
                }
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                let active_disp = pointer_display;
                #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                let active_disp: Option<usize> = None;
                let fps = boosted(
                    qos.fps(),
                    fps_cap,
                    input_at,
                    last_delay,
                    delivery.queue_ms(),
                    qos.user_in_congestion(QOS_VIEWER),
                    out.video_bytes(),
                );
                active_fps = fps;
                let bitrates = multi_stream_bitrates(
                    &opened_list,
                    qos.ratio(),
                    fps,
                    delivery.cap_kbps(),
                    active_disp,
                );
                for (ms, kbps) in opened_list.iter().zip(bitrates.iter()) {
                    out.in_video(&Message::VideoStart(ms.source.start.clone()))?;
                    ms.source.set_room(window);
                    ms.source.set_targets(fps, kbps.saturating_mul(1000));
                }
                last_kbps = bitrates.iter().copied().sum();
                delivery.clear_in_flight();
                multi_streams = opened_list;
                multi_cursor = 0;
                pointer_sent = None;
            }
            Some(item) = async {
                match clip.as_mut() {
                    Some(c) => {
                        // The watcher keeps only the latest local copy until the
                        // pane is in front and there is room for a whole document.
                        out.bulk_room().await;
                        c.offers.recv().await
                    }
                    None => std::future::pending().await,
                }
            } => {
                use crate::clipboard::Item;
                encode_png.retire();
                decode_png.retire();
                match item {
                    Item::Files(paths) => {
                        if let Some(t) = transfers.as_mut() {
                            t.copied(paths);
                        }
                    }
                    _ if !text_ok => {}
                    Item::Text(text) => out.clipboard(&queue, &Message::Clipboard { text })?,
                    Item::Image(img) => encode_png.submit(img),
                    Item::Png(png) => out.clipboard(&queue, &Message::ClipboardImage { png })?,
                }
            }
            encoded = async {
                out.bulk_room().await;
                encode_png.finish().await
            },
                if encode_png.active.is_some() && clip_use.share && clip_use.front => {
                if let Some(png) = encoded {
                    out.clipboard(&queue, &Message::ClipboardImage { png })?;
                }
            }
            decoded = decode_png.finish(), if decode_png.active.is_some() => {
                if let Some((png, image)) = decoded
                    && text_ok && clip_use.share && clip_use.front
                    && let Some(c) = &clip
                {
                    clip_history(&queue, "host", Crossed::Png(&png));
                    let _ = c.writes.send(crate::clipboard::Item::Image(image));
                }
            }
            step = async {
                match transfers.as_mut() {
                    // A file's pieces wait for the video's turn (BULK_ROOM).
                    Some(t) => {
                        out.bulk_room().await;
                        t.next().await
                    }
                    None => std::future::pending().await,
                }
            } => {
                use crate::files::Step;
                match step {
                    Step::Offer(id, files) => {
                        clip_history(&queue, "controller", Crossed::Files(&files));
                        out.bulk_json(&Message::ClipboardFiles { id, files })?;
                    }
                    Step::Piece(p) => out.bulk(p)?,
                    Step::Cancel(id) => out.bulk_json(&Message::FilesCancel { id })?,
                    Step::Stop(id) => {
                        receiving_files = None;
                        out.json(&Message::FilesStop { id })?;
                    }
                    Step::Received(paths) => {
                        if !clip_use.share || !clip_use.front || !files_ok {
                            receiving_files = None;
                            continue;
                        }
                        decode_png.retire();
                        if let Some(f) = receiving_files.take() {
                            clip_history(&queue, "host", Crossed::Received(&f, &paths));
                        }
                        if let Some(c) = &clip {
                            let _ = c.writes.send(crate::clipboard::Item::Files(paths));
                        }
                    }
                }
            }
            Some(p) = async {
                match sound.as_mut() {
                    Some(s) => s.packets.recv().await,
                    None => std::future::pending().await,
                }
            } => {
                let pkt = sound_packet(&p);
                if out.dgram(&pkt) {
                    diag.note_audio_dgram(Instant::now());
                } else {
                    out.plain(pkt)?;
                }
            }
            () = async {
                match codecs_due {
                    Some(t) => tokio::time::sleep_until(t).await,
                    None => std::future::pending().await,
                }
            } => {
                // A controller that names no codecs gets H.264 (Windows).
                codecs_due = None;
                chosen = video::choose(&[], &[], false, false);
                reopen!(None);
            }
            Ok(()) = async {
                match pointer.as_mut() {
                    Some(p) => p.at.changed().await,
                    None => std::future::pending().await,
                }
            }, if source.is_some() || !multi_streams.is_empty() => {
                let at = pointer.as_mut().and_then(|p| *p.at.borrow_and_update());
                if let Some((display, x, y)) = at {
                    // Shown while it is on the display shown, on every
                    // platform (whether the system draws its cursor is left
                    // out: Windows hides it with no mouse attached).
                    let visible = (0.0..=1.0).contains(&x) && (0.0..=1.0).contains(&y);
                    let now = (display, ((x * 4096.0) as i32, (y * 4096.0) as i32), visible);
                    if pointer_sent != Some(now) {
                        pointer_sent = Some(now);
                        if out.has_dgram() {
                            let c = media::encode_cursor(x, y, visible, display);
                            if !out.dgram(&c) {
                                out.latest(&out.cursor, &Message::Cursor { x, y, visible, display })?;
                            }
                        } else if compact_ctrl {
                            out.latest_plain(
                                &out.cursor,
                                media::encode_cursor(x, y, visible, display).to_vec(),
                            )?;
                        } else {
                            out.latest(&out.cursor, &Message::Cursor { x, y, visible, display })?;
                        }
                    }
                }
            }
            _ = block_check.tick(), if holding => {
                #[cfg(windows)]
                if let Some(inj) = &injector
                    && !inj.input_blocked()
                {
                    holding = false;
                    out.json(&offered(inj))?;
                }
            }
            // The dialer found a clearly better route: the connection is let
            // go and the session moves there.
            () = async {
                match &meter {
                    Some(m) => m.reroute.notified().await,
                    None => std::future::pending().await,
                }
            } => {
                log::info!("session: a clearly better route answers: the session moves there");
                return Err(Failure::Broken);
            }
            _ = watch.tick() => {
                let quiet = last_return.elapsed();
                if quiet >= ping_after && ping_out.is_none() {
                    out.json(&Message::Ping)?;
                    ping_out = Some(Instant::now());
                }
                if let Some(sent) = ping_out
                    && sent.elapsed() >= ping_timeout(silent_after, out.transport_rtt_ms(), heard > sent)
                {
                    // A live media stream can put one control reply behind
                    // queued TCP data. Give that reply one more probe window,
                    // while still ending a path that misses two confirmed
                    // control round trips in a row. InputGate remains closed
                    // until one of those round trips is actually confirmed.
                    if !has_aux && heard > sent && missed_returns == 0 {
                        missed_returns = 1;
                        ping_out = None;
                        continue;
                    }
                    if let Some(m) = &meter {
                        // The controller's dialer drops the link and redials.
                        m.silent.store(true, Ordering::Relaxed);
                        log::info!("session: no control round trip for {} ms, reconnecting", quiet.as_millis());
                        return Err(Failure::Broken);
                    }
                    // The host drops a direct link once per silent spell.
                    if !dropped_link && let Some(p) = path {
                        dropped_link = true;
                        crate::net::drop_direct(p.network, p.ip);
                    }
                }
            }
            _ = ping.tick() => {
                if heard.elapsed() > IDLE_LIMIT {
                    return Err(Failure::Broken);
                }
                out.json(&Message::Ping)?;
            }
            _ = input_tick.tick(), if gate.is_some() => {
                let (g, sync) = gate.as_ref().expect("checked");
                let paused = g.paused();
                if told_paused != Some(paused)
                    && let Some(q) = &queue
                {
                    told_paused = Some(paused);
                    let mut packet = vec![media::packet::INPUT];
                    packet.extend(serde_json::to_vec(&json!({"paused": paused})).map_err(|_| Failure::Broken)?);
                    q.push(packet);
                }
                // Only behind what the GUI queued before: a release that
                // could not be delivered must not overtake its press.
                if control.as_ref().is_some_and(|rx| rx.is_empty()) {
                    for event in g.reconcile(*sync) {
                        out.json(&Message::Input { event })?;
                    }
                }
            }
            // Retry while a display needs a key, even on a still screen.
            tick = key_check.tick(), if queue.is_some() => {
                // By the tick's time, so the next tick is a whole KEY_AGAIN later.
                let now = tick.into_std();
                if let Some(q) = &queue {
                    if key_due(q.waiting_for_key(None), key_asked, now) {
                        key_asked = Some(now);
                        out.json(&Message::KeyFrame { stream: None })?;
                    }
                    for s in q.waiting_for_key_streams() {
                        if key_due(true, stream_key_asked.get(&s).copied(), now) {
                            stream_key_asked.insert(s, now);
                            out.json(&Message::KeyFrame { stream: Some(s as usize) })?;
                        }
                    }
                }
            }
            _ = fast_tick.tick(), if source.is_some() || !multi_streams.is_empty() => {
                let now = Instant::now();
                // Seed the first flight only. Re-inserting a smoothed RTT
                // every 80 ms would evict all actual probe samples in 1.6 s.
                if delivery.min_rtt_ms() == 0 && last_path_switches == 0 {
                    let trtt = out.transport_rtt_ms();
                    if trtt > 0 {
                        delivery.on_unbiased_rtt(trtt);
                    }
                }
                let writer_q = out.video_bytes();
                let writer_in = out.inflight_bytes();
                if last_desired_kbps > 0
                    && delivery.on_fast_tick(now, last_desired_kbps, writer_q, writer_in)
                {
                    let congested = delivery.is_congested();
                    let eff = boosted(
                        qos.fps(),
                        delivery.fps_cap(fps_cap, source.as_ref().map(|s| &s.start), auto_res.preset),
                        input_at,
                        last_delay,
                        delivery.queue_ms(),
                        qos.user_in_congestion(QOS_VIEWER) || congested,
                        writer_q + writer_in,
                    );
                    active_fps = eff;
                    window = video::window(active_fps, delivery.min_rtt_ms());
                    if !multi_streams.is_empty() {
                        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                        let active_disp = pointer_display;
                        #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                        let active_disp: Option<usize> = None;
                        let rates = multi_stream_bitrates(
                            &multi_streams,
                            qos.ratio(),
                            eff,
                            delivery.cap_kbps(),
                            active_disp,
                        );
                        let total: u32 = rates.iter().copied().sum();
                        let room_all = delivery.room(active_fps, total, writer_q + writer_in, now);
                        for (ms, rate) in multi_streams.iter().zip(rates.iter()) {
                            ms.source.set_targets(eff, rate.saturating_mul(1000));
                            ms.source.set_congested(congested);
                            ms.source.set_room(
                                room_all.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                            );
                        }
                        last_kbps = total;
                    } else if let Some(s) = &source {
                        let rate = delivery.apply_cap(last_desired_kbps);
                        s.set_targets(eff, rate.saturating_mul(1000));
                        s.set_congested(congested);
                        s.set_room(delivery.room(active_fps, rate, writer_q + writer_in, now));
                        last_kbps = rate;
                    }
                    let is_raw_placeholder =
                        source.as_ref().is_some_and(|s| s.start.codec == "raw-rgba");
                    out.pace_video(&delivery, last_kbps, is_raw_placeholder);
                }
                let probe_pending_ms = probe_sent
                    .map(|t| now.saturating_duration_since(t).as_millis() as u32)
                    .unwrap_or(0);
                let active_streaming = sent_this_second > 0
                    || delivery.oldest_inflight_ms(now) > 0
                    || writer_q > 0;
                let _ = diag.on_tick(
                    now,
                    active_streaming,
                    delivery.queue_ms(),
                    delivery.oldest_inflight_ms(now),
                    probe_pending_ms,
                    writer_q,
                    writer_in,
                    out.pacing_kbps.load(Ordering::Relaxed),
                );
            }
            _ = probe.tick(), if source.is_some() || !multi_streams.is_empty() => {
                let now = Instant::now();
                let underlay = crate::net::underlay_sample(path);
                if underlay.path_switches > last_path_switches {
                    last_path_switches = underlay.path_switches;
                    delivery.on_path_change();
                    stale_probe = probe_sent.is_some();
                    dgram_probe_sent = None;
                    last_delay = 0;
                }
                diag.set_underlay(underlay.clone());
                if out.has_dgram() {
                    dgram_probe_seq = dgram_probe_seq.wrapping_add(1);
                    if out.dgram(&media::encode_probe(false, dgram_probe_seq)) {
                        dgram_probe_sent = Some((dgram_probe_seq, now));
                    }
                }
                match probe_sent {
                    None => {
                        probe_sent = Some(now);
                        out.json(&Message::TestDelay { reply: false })?;
                    }
                    Some(_) if stale_probe => {}
                    Some(t) => qos.user_delay_response_elapsed(QOS_VIEWER, t.elapsed().as_millis()),
                }
                let display_count = multi_streams.len().max(1);
                qos.update_display_data(QOS_DISPLAY, sent_this_second / display_count);
                let encode_ms = (took_this_second / sent_this_second.max(1) as u64 / 1000) as u32;
                let frames = sent_this_second as u32;
                let sent_bitrate = sent_bytes_this_second.saturating_mul(8).min(u64::from(u32::MAX)) as u32;
                let wire_bitrate = out.take_wire_bytes().saturating_mul(8).min(u64::from(u32::MAX)) as u32;
                let recent_at = input_at.or_else(|| recent_remote_input().then_some(now));
                let ratio = qos.ratio();
                let preview_fps = boosted(
                    qos.fps(),
                    fps_cap,
                    recent_at,
                    last_delay,
                    delivery.queue_ms(),
                    qos.user_in_congestion(QOS_VIEWER) || delivery.is_congested(),
                    out.video_bytes() + out.inflight_bytes(),
                );
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                let active_disp = pointer_display;
                #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                let active_disp: Option<usize> = None;
                let desired_kbps = if !multi_streams.is_empty() {
                    multi_stream_bitrates(&multi_streams, ratio, preview_fps, None, active_disp)
                        .iter()
                        .copied()
                        .sum()
                } else {
                    source.as_ref().map_or(0, |s| {
                        video::bitrate_kbps_for_fps(
                            s.start.width,
                            s.start.height,
                            ratio,
                            &s.start.codec,
                            s.start.hardware,
                            preview_fps,
                        )
                    })
                };
                last_desired_kbps = desired_kbps;
                delivery.on_tick(
                    now,
                    desired_kbps,
                    sent_this_second,
                    out.video_bytes() + out.inflight_bytes(),
                );
                sent_this_second = 0;
                sent_bytes_this_second = 0;
                took_this_second = 0;
                let congested = delivery.is_congested();
                let fps = boosted(
                    qos.fps(),
                    delivery.fps_cap(fps_cap, source.as_ref().map(|s| &s.start), auto_res.preset),
                    recent_at,
                    last_delay,
                    delivery.queue_ms(),
                    qos.user_in_congestion(QOS_VIEWER) || congested,
                    out.video_bytes() + out.inflight_bytes(),
                );
                active_fps = fps;
                window = video::window(active_fps, delivery.min_rtt_ms());
                let kbps = if !multi_streams.is_empty() {
                    let rates = multi_stream_bitrates(
                        &multi_streams,
                        ratio,
                        fps,
                        delivery.cap_kbps(),
                        active_disp,
                    );
                    let total: u32 = rates.iter().copied().sum();
                    let room_all = delivery.room(
                        active_fps,
                        total,
                        out.video_bytes() + out.inflight_bytes(),
                        now,
                    );
                    for (ms, rate) in multi_streams.iter().zip(rates.iter()) {
                        ms.source.set_targets(fps, rate.saturating_mul(1000));
                        ms.source.set_congested(congested);
                        ms.source.set_room(
                            room_all.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                        );
                    }
                    total
                } else {
                    let rate = delivery.apply_cap(desired_kbps);
                    if let Some(s) = &source {
                        s.set_targets(fps, rate.saturating_mul(1000));
                        s.set_congested(congested);
                        s.set_room(delivery.room(
                            active_fps,
                            rate,
                            out.video_bytes() + out.inflight_bytes(),
                            now,
                        ));
                    }
                    rate
                };
                last_kbps = kbps;
                // Do not pace raw uncompressed placeholder frames or before
                // the first RTT baseline is observed.
                let is_raw_placeholder =
                    source.as_ref().is_some_and(|s| s.start.codec == "raw-rgba");
                let pacing_kbps = out.pace_video(&delivery, kbps, is_raw_placeholder);
                qos.store_bitrate(kbps);
                // Automatic resolution step-down / recovery when the viewer
                // left Resolution on Auto (never overrides explicit choices or
                // active dynamic-display Retina sizing).
                #[cfg(any(windows, target_os = "macos"))]
                let allow_auto_res = !dynamic_size_active;
                #[cfg(not(any(windows, target_os = "macos")))]
                let allow_auto_res = true;
                if allow_auto_res
                    && multi_streams.is_empty()
                    && !wired
                    && let Some(s) = &source
                    && s.why.is_none()
                    && opening.is_none()
                {
                    let cur_short = s.start.width.min(s.start.height);
                    // The viewer requests 2 fps for a hidden tab. Exclude it
                    // from both downscale and recovery, but count a foreground
                    // stream that can only deliver one or two large frames.
                    let active_frames = if fps_cap <= 2 { 0 } else { frames as usize };
                    if auto_res.on_second(size, cur_short, kbps, congested, active_frames) {
                        log::info!(
                            "host session: auto resolution adjusted to {} at {} kbit/s",
                            auto_res.effective(size).name(),
                            kbps,
                        );
                        reopen!(want_display);
                    }
                }
                // Late acknowledgements are a slow path: the frames wait,
                // and the delay the probes measure lowers the bitrate.
                if source.is_some() && frame_no != acked && acked_at.elapsed() >= ACK_SLOW && !slow_logged {
                    slow_logged = true;
                    log::info!("host session: the path is slow: {} frames wait for the controller for {} s or more ({} ms delay)", frame_no.wrapping_sub(acked), ACK_SLOW.as_secs(), last_delay);
                }
                // The picture's recovery, once a second: a display that came
                // back is tried at once from the placeholder; a stream that
                // sends nothing while a picture is due takes the next step;
                // one that went RECOVERED without trouble starts over.
                let off = crate::power::display_off();
                let came_on = dark && !off;
                dark = off;
                let placeholder = source.as_ref().is_some_and(|s| s.why.is_some());
                if source.is_some() {
                    if placeholder && came_on && reopen_at.is_some() {
                        reopen_at = Some(tokio::time::Instant::now());
                    } else if !placeholder
                        && reopen_at.is_none()
                        && due_since.is_some_and(|t| t.elapsed() >= NO_PICTURE)
                        // Frames that wait for room are held by the path, not
                        // missing from the capture.
                        && frame_no.wrapping_sub(acked) < window
                    {
                        trouble!(format!("no frame for {} s although a picture was due", NO_PICTURE.as_secs()));
                    } else if trouble > 0
                        && !placeholder
                        && due_since.is_none()
                        && good_since.elapsed() >= RECOVERED
                    {
                        trouble = 0;
                        log::info!("host session: the picture is back");
                    } else if trouble == 0
                        && !placeholder
                        && codec_returns < 2
                        && stepped_codec.is_some_and(|t| t.elapsed() >= CODEC_BACK)
                    {
                        stepped_codec = None;
                        codec_returns += 1;
                        log::info!("host session: trying the first codec again");
                        reopen!(want_display);
                    }
                }
                let video = match () {
                    _ if !multi_streams.is_empty() => if off { "dark" } else { "live" },
                    _ if source.as_ref().is_some_and(|s| s.why.is_some()) => "placeholder",
                    _ if off => "dark",
                    _ if trouble > 0 => "recovering",
                    _ => "live",
                };
                let stats = Message::Stats {
                    delay_ms: last_delay,
                    fps,
                    bitrate: kbps.saturating_mul(1000),
                    encode_ms,
                    frames,
                    video: video.into(),
                    sent_bitrate,
                    wire_bitrate,
                    queue_ms: delivery.queue_ms(),
                    transport: transport_kind.as_str().into(),
                    underlay: underlay.tunnel,
                    loss_pct: underlay.loss_pct,
                    fec_active: underlay.fec_active,
                    pacing_kbps,
                };
                out.json(&stats)?;
            }
            () = async {
                match reopen_at {
                    Some(t) => tokio::time::sleep_until(t).await,
                    None => std::future::pending().await,
                }
            } => {
                reopen!(want_display);
            }
            f = async {
                match source.as_mut() {
                    Some(s) => s.frames.recv().await,
                    None => std::future::pending().await,
                }
            }, if frame_no.wrapping_sub(acked) < window
                && delivery.room(active_fps, last_kbps, out.video_bytes(), Instant::now()) > 0 => {
                let Some(f) = f else {
                    // The capture ended by itself (its encoder failed twice,
                    // its thread could not follow the input desktop, the
                    // helper's agent went): the next recovery step.
                    trouble!("the video ended".to_string());
                    continue;
                };
                let now = Instant::now();
                if frame_no == acked {
                    acked_at = now;
                }
                frame_no = frame_no.wrapping_add(1);
                delivery.on_send(frame_no, f.data.len(), now);
                diag.note_frame(
                    now,
                    f.data.len(),
                    f.flags & media::KEY_FRAME != 0,
                    f.took_us,
                    active_fps,
                    out.video_bytes(),
                    out.inflight_bytes(),
                );
                due_since = None;
                if f.flags & media::KEY_FRAME != 0 {
                    key_sent = Some((frame_no, now));
                }
                sent_this_second += 1;
                sent_bytes_this_second = sent_bytes_this_second.saturating_add(f.data.len() as u64);
                took_this_second += u64::from(f.took_us);
                // If another session just injected remote input (cross-screen drag),
                // lift this display stream toward fps_cap when uncongested.
                if last_kbps > 0
                    && input_at.is_none_or(|t| t.elapsed() >= INPUT_BOOST)
                    && recent_remote_input()
                    && let Some(s) = &source
                {
                    input_at = Some(now);
                    let fps = boosted(
                        qos.fps(),
                        delivery.fps_cap(fps_cap, Some(&s.start), auto_res.preset),
                        Some(now),
                        last_delay,
                        delivery.queue_ms(),
                        qos.user_in_congestion(QOS_VIEWER) || delivery.is_congested(),
                        out.video_bytes() + out.inflight_bytes(),
                    );
                    active_fps = fps;
                    s.set_targets(fps, last_kbps.saturating_mul(1000));
                }
                let chunk_max = video::chunk_plaintext_size(last_kbps, MAX_PLAINTEXT);
                media::for_each_chunk(frame_no, f.flags, f.pts, &f.data, chunk_max, |chunk| {
                    out.chunk(chunk)?;
                    // Sound that came meanwhile goes between the chunks: a
                    // large picture does not hold it up.
                    // Only what waits now: more comes every 10 ms.
                    for _ in 0..sound.as_ref().map_or(0, |s| s.packets.len()) {
                        let Some(p) = sound.as_mut().and_then(|s| s.packets.try_recv().ok()) else {
                            break;
                        };
                        let pkt = sound_packet(&p);
                        if out.dgram(&pkt) {
                            diag.note_audio_dgram(now);
                        } else {
                            out.plain(pkt)?;
                        }
                    }
                    Ok::<(), Failure>(())
                })?;
                if let Some(s) = &source {
                    s.set_room(delivery.room(
                        active_fps,
                        last_kbps,
                        out.video_bytes() + out.inflight_bytes(),
                        now,
                    ));
                }
            }
            () = out.wait_video_drain(), if (source.is_some() || !multi_streams.is_empty())
                && out.video_bytes() > 0
                && delivery.room(
                    active_fps,
                    last_kbps,
                    out.video_bytes() + out.inflight_bytes(),
                    Instant::now(),
                ) == 0 => {
                let now = Instant::now();
                let room_now = delivery.room(
                    active_fps,
                    last_kbps,
                    out.video_bytes() + out.inflight_bytes(),
                    now,
                );
                if let Some(s) = &source {
                    s.set_room(room_now);
                } else {
                    for ms in &multi_streams {
                        ms.source.set_room(
                            room_now.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                        );
                    }
                }
            }
            (idx, f) = recv_multi(
                &mut multi_streams,
                window,
                &mut multi_cursor,
                {
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    { pointer_display }
                    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                    { None }
                },
            ), if !multi_streams.is_empty()
                && delivery.room(
                    active_fps,
                    last_kbps,
                    out.video_bytes() + out.inflight_bytes(),
                    Instant::now(),
                ) > 0 => {
                let Some(f) = f else {
                    log::info!("host session: a multi-display capture ended; reopening watched displays");
                    if watched.len() >= 2 {
                        reopen_multi!();
                    }
                    continue;
                };
                let now = Instant::now();
                let ms = &mut multi_streams[idx];
                ms.frame_no = ms.frame_no.wrapping_add(1);
                let frame_n = ms.frame_no;
                let stream_id = ms.index as u8;
                delivery.on_send_stream(stream_id, frame_n, f.data.len(), now);
                diag.note_frame(
                    now,
                    f.data.len(),
                    f.flags & media::KEY_FRAME != 0,
                    f.took_us,
                    active_fps,
                    out.video_bytes(),
                    out.inflight_bytes(),
                );
                let room_all = delivery.room(
                    active_fps,
                    last_kbps,
                    out.video_bytes() + out.inflight_bytes(),
                    now,
                );
                ms.source.set_room(
                    room_all.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                );
                if f.flags & media::KEY_FRAME != 0 {
                    ms.key_sent = Some((frame_n, now));
                }
                sent_this_second += 1;
                sent_bytes_this_second = sent_bytes_this_second.saturating_add(f.data.len() as u64);
                took_this_second += u64::from(f.took_us);
                let chunk_max = video::chunk_plaintext_size(last_kbps, MAX_PLAINTEXT);
                media::for_each_stream_chunk(stream_id, frame_n, f.flags, f.pts, &f.data, chunk_max, |chunk| {
                    out.chunk(chunk)?;
                    for _ in 0..sound.as_ref().map_or(0, |s| s.packets.len()) {
                        let Some(p) = sound.as_mut().and_then(|s| s.packets.try_recv().ok()) else {
                            break;
                        };
                        let pkt = sound_packet(&p);
                        if out.dgram(&pkt) {
                            diag.note_audio_dgram(now);
                        } else {
                            out.plain(pkt)?;
                        }
                    }
                    Ok::<(), Failure>(())
                })?;
            }
            Some(msg) = async {
                match control.as_mut() {
                    Some(rx) => rx.recv().await,
                    None => std::future::pending().await,
                }
            } => {
                // The viewer's hardware codec: this side names its codecs
                // again, the system's left out while it is off, and the
                // host goes on in the best of them.
                if msg["type"] == "hardware" {
                    let system = msg["on"].as_bool().unwrap_or(true);
                    if let Some(c) = &choices
                        && let Ok(mut c) = c.lock()
                    {
                        c.software = !system;
                    }
                    let (decode, i444) = tokio::task::spawn_blocking(move || video::decodable(system))
                        .await
                        .unwrap_or_default();
                    out.json(&Message::Codecs { decode, i444 })?;
                    continue;
                }
                // The viewer's clipboard choice stays on this side.
                if msg["type"] == "clipboard-use" {
                    let now = ClipUse {
                        share: msg["share"].as_bool().unwrap_or(true),
                        front: msg["front"].as_bool().unwrap_or(true),
                    };
                    if let Some(c) = &mut clip {
                        c.set_use(now.share, now.front);
                    }
                    if let Some(c) = &choices
                        && let Ok(mut c) = c.lock()
                    {
                        c.clipboard = now;
                    }
                    if !now.share || !now.front {
                        // Retire in-flight work even if focus returns before it finishes.
                        retired_copy = true;
                        encode_png.retire();
                        decode_png.retire();
                        receiving_files = None;
                        if clip_use.share && clip_use.front && let Some(t) = transfers.as_mut() {
                            let (sent, received) = t.halt();
                            if let Some(id) = sent {
                                out.bulk_json(&Message::FilesCancel { id })?;
                            }
                            if let Some(id) = received {
                                out.json(&Message::FilesStop { id })?;
                            }
                        }
                    }
                    clip_use = now;
                    continue;
                }
                // Only messages a GUI may send pass on to the host.
                if let Ok(m @ (Message::KeyFrame { .. } | Message::Display { .. } | Message::DisplaysWatch { .. } | Message::DisplayConfig { .. } | Message::Codecs { .. } | Message::Input { .. } | Message::Action { .. } | Message::Quality { .. } | Message::Codec { .. } | Message::Audio { .. } | Message::LockAfter { .. } | Message::NoPicture { .. })) = serde_json::from_value::<Message>(msg) {
                    // The viewer's latest choices, for a resumed session.
                    if let (Some(c), Ok(v)) = (&choices, serde_json::to_value(&m))
                        && let Ok(mut c) = c.lock()
                    {
                        match m {
                            Message::Quality { .. } => c.quality = Some(v),
                            Message::Codec { .. } => c.codec = Some(v),
                            Message::Audio { .. } => c.audio = Some(v),
                            Message::LockAfter { .. } => c.lock_after = Some(v),
                            Message::DisplaysWatch { .. } => c.displays_watch = Some(v),
                            Message::Display { .. } => c.displays_watch = None,
                            _ => {}
                        }
                    }
                    // Only a host announcing `multi-display` understands `displays-watch`.
                    if let Message::DisplaysWatch { ref indices } = m {
                        if !host_multi_display {
                            continue;
                        }
                        stream_reassemblers.retain_streams(indices);
                    }
                    // Only a host that recovers its picture hears that the
                    // viewer shows none (a 0.4.0 host would not parse it).
                    if matches!(m, Message::NoPicture { .. }) && !host_recovers {
                        continue;
                    }
                    if matches!(m, Message::Action { action: SessionAction::Wake }) && !host_wakes {
                        for down in [true, false] {
                            let shift = Message::Input { event: json!({"kind": "scan", "code": 0x2A, "down": down}) };
                            out.json(&shift)?;
                        }
                        continue;
                    }
                    out.json(&m)?;
                }
            }
            // A failed final write can leave the window full forever. No
            // further send would observe that the auxiliary writer exited.
            () = out.video.closed(), if has_aux && wants_video => return Err(Failure::Broken),
            () = out.bulk.closed(), if has_aux && clip.is_some() => return Err(Failure::Broken),
            inbound = async {
                tokio::select! {
                    biased;
                    f = frames.recv() => f.map(|b| (true, b)),
                    a = aux_rx.recv(), if has_aux => a.flatten().map(|b| (false, b)),
                }
            } => {
                let (is_cipher, raw_in) = inbound.ok_or(Failure::Broken)?;
                heard = Instant::now();
                let mut returned = || {
                    if is_cipher {
                        last_return = heard;
                        (ping_out, dropped_link) = (None, false);
                        missed_returns = 0;
                        if host_sends_video && let Some((g, _)) = &gate {
                            g.heard(heard);
                        }
                    }
                };
                let plain: &[u8] = if is_cipher {
                    let n = noise
                        .lock()
                        .map_err(|_| Failure::Broken)?
                        .read_message(&raw_in, &mut plain)?;
                    &plain[..n]
                } else {
                    &raw_in
                };
                if plain.first() == Some(&media::CHUNK_TAG) {
                    let last = media::last_chunk(plain);
                    if let Some(frame) = last {
                        if compact_ctrl {
                            out.latest_plain(&out.received, media::encode_ack(frame, None).to_vec())?;
                        } else {
                            out.latest(&out.received, &Message::Received { frame, stream: None })?;
                        }
                    }
                    let assembled = reassembler.push(plain);
                    if let (Some(q), Some(_)) = (&queue, last) {
                        q.push_frame(None, assembled);
                        // A gap or a reader falling behind calls for a new
                        // group of pictures. `key_check` also runs while still.
                        if key_due(q.waiting_for_key(None), key_asked, Instant::now()) {
                            key_asked = Some(Instant::now());
                            out.json(&Message::KeyFrame { stream: None })?;
                        }
                    }
                    continue;
                }
                if plain.first() == Some(&media::STREAM_CHUNK_TAG) {
                    let last = media::last_stream_chunk(plain);
                    if let Some((stream_id, frame)) = last {
                        let slot = stream_acks.entry(stream_id).or_default().clone();
                        if compact_ctrl {
                            out.latest_plain(
                                &slot,
                                media::encode_ack(frame, Some(stream_id as usize)).to_vec(),
                            )?;
                        } else {
                            out.latest(
                                &slot,
                                &Message::Received {
                                    frame,
                                    stream: Some(stream_id as usize),
                                },
                            )?;
                        }
                    }
                    let assembled = stream_reassemblers.push(plain);
                    if let (Some(q), Some((stream_id, _))) = (&queue, last) {
                        q.push_frame(Some(stream_id), assembled.map(|(_, frame)| frame));
                        let now = Instant::now();
                        // Check only the arriving display here. The one-second
                        // timer also retries displays that have gone still.
                        if key_due(
                            q.waiting_for_key(Some(stream_id)),
                            stream_key_asked.get(&stream_id).copied(),
                            now,
                        ) {
                            stream_key_asked.insert(stream_id, now);
                            out.json(&Message::KeyFrame { stream: Some(stream_id as usize) })?;
                        }
                    }
                    continue;
                }
                if plain.first() == Some(&media::AUDIO_TAG) {
                    if let Some(q) = &queue {
                        let mut packet = Vec::with_capacity(plain.len());
                        packet.push(media::packet::AUDIO);
                        packet.extend_from_slice(&plain[1..]);
                        q.push(packet);
                    }
                    continue;
                }
                if plain.first() == Some(&media::PROBE_TAG) {
                    if let Some((reply, seq)) = media::decode_probe(plain) {
                        if !reply {
                            let echo = media::encode_probe(true, seq);
                            if !out.dgram(&echo) {
                                out.plain(echo.to_vec())?;
                            }
                        } else if let Some((sent_seq, at)) = dgram_probe_sent
                            && sent_seq == seq
                        {
                            dgram_probe_sent = None;
                            let now = Instant::now();
                            let rtt = now.saturating_duration_since(at).as_millis() as u32;
                            delivery.on_unbiased_rtt(rtt);
                            diag.note_unbiased_rtt(now, rtt);
                        }
                    }
                    continue;
                }
                if plain.first() == Some(&media::CURSOR_TAG) {
                    if let Some((x, y, visible, display)) = media::decode_cursor(plain)
                        && let Some(q) = &queue
                    {
                        let mut packet = vec![media::packet::CURSOR];
                        let mut body = json!({"x": x, "y": y, "visible": visible});
                        if let Some(d) = display {
                            body["display"] = json!(d);
                        }
                        packet.extend(serde_json::to_vec(&body).map_err(|_| Failure::Broken)?);
                        q.push(packet);
                    }
                    continue;
                }
                if plain.first() == Some(&media::ACK_TAG) {
                    if let Some((frame, stream)) = media::decode_ack(plain) {
                        let now = Instant::now();
                        match stream {
                            Some(s_idx) => {
                                if let Some(ms) = multi_streams.iter_mut().find(|m| m.index == s_idx)
                                    && ms.frame_no.wrapping_sub(frame) < ms.frame_no.wrapping_sub(ms.acked)
                                {
                                    let delta = frame.wrapping_sub(ms.acked);
                                    returned();
                                    ms.acked = frame;
                                    delivery.on_ack_stream(s_idx as u8, frame, now);
                                    diag.note_ack(now, delta, delivery.goodput_kbps());
                                    window = video::window(active_fps, delivery.min_rtt_ms());
                                    let room_all = delivery.room(
                                        active_fps,
                                        last_kbps,
                                        out.video_bytes() + out.inflight_bytes(),
                                        now,
                                    );
                                    ms.source.set_room(
                                        room_all.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                                    );
                                }
                            }
                            None => {
                                if frame_no.wrapping_sub(frame) < frame_no.wrapping_sub(acked) {
                                    let delta = frame.wrapping_sub(acked);
                                    returned();
                                    acked = frame;
                                    acked_at = now;
                                    slow_logged = false;
                                    delivery.on_ack(frame, now);
                                    diag.note_ack(now, delta, delivery.goodput_kbps());
                                    window = video::window(active_fps, delivery.min_rtt_ms());
                                    if due_since.is_some() {
                                        due_since = Some(now);
                                    }
                                    if let Some(s) = &source {
                                        s.set_room(delivery.room(
                                            active_fps,
                                            last_kbps,
                                            out.video_bytes() + out.inflight_bytes(),
                                            now,
                                        ));
                                    }
                                }
                            }
                        }
                    }
                    continue;
                }
                if plain.first() == Some(&crate::files::TAG) {
                    if let Some(t) = transfers.as_mut() {
                        t.piece(plain).await;
                    }
                    continue;
                }
                // A message longer than a frame comes in parts.
                let multipart = plain.first() == Some(&PART_TAG);
                let whole = if multipart {
                    if parts.next == 0 {
                        retired_copy = !clip_use.share || !clip_use.front;
                    }
                    match parts.push(plain)? {
                        Some(bytes) => std::borrow::Cow::Owned(bytes),
                        None => continue,
                    }
                } else {
                    std::borrow::Cow::Borrowed(plain)
                };
                match serde_json::from_slice::<Message>(&whole).map_err(|_| Failure::Broken)? {
                    Message::Clipboard { .. } | Message::ClipboardImage { .. } | Message::ClipboardFiles { .. }
                        if multipart && retired_copy => continue,
                    Message::Ping => out.once(&out.pong, &Message::Pong)?,
                    // A newer peer's message: ignored, never the end of the session.
                    Message::Unknown => {}
                    Message::Pong => returned(),
                    Message::Quality { preset, fps, i444, size: wanted_size, custom } => {
                        // Resolve all changes before opening a stream. An FPS-only
                        // update must not reset the adaptive ratio or restart capture.
                        let old_size = auto_res.effective(size);
                        let old_preset = auto_res.preset;
                        let requested = wanted_size.as_deref().and_then(video::Size::parse).unwrap_or(size);
                        let mut next = old_preset;
                        if let Some((policy, q)) = image_quality(&preset, custom) {
                            next = policy;
                            if applied_quality != Some(q) {
                                qos.user_image_quality(QOS_VIEWER, q);
                                applied_quality = Some(q);
                            }
                        }
                        let size_changed = requested != size;
                        if size_changed || next != old_preset {
                            size = requested;
                            auto_res.reset(next);
                        }
                        let mut reopen = size_changed || auto_res.effective(size) != old_size;
                        if i444 != full_colour || next != old_preset {
                            full_colour = i444;
                            let c = pick(&decodes, next, full_colour, hevc_first, preferred.as_deref(), raw);
                            reopen |= c.first() != chosen.first();
                            chosen = c;
                        }
                        if (1..=video::MAX_FPS).contains(&fps) {
                            qos.user_custom_fps(QOS_VIEWER, fps);
                            fps_cap = fps;
                        }
                        if wants_video && reopen {
                            if !watched.is_empty() && (!multi_streams.is_empty() || multi_opening.is_some()) {
                                reopen_multi!();
                            } else if source.is_some() || opening.is_some() {
                                reopen!(want_display);
                            }
                        }
                        if (1..=video::MAX_FPS).contains(&fps) {
                            let now = Instant::now();
                            let eff = boosted(
                                qos.fps(),
                                delivery.fps_cap(fps_cap, source.as_ref().map(|s| &s.start), next),
                                input_at,
                                last_delay,
                                delivery.queue_ms(),
                                qos.user_in_congestion(QOS_VIEWER) || delivery.is_congested(),
                                out.video_bytes(),
                            );
                            active_fps = eff;
                            window = video::window(active_fps, delivery.min_rtt_ms());
                            if !multi_streams.is_empty() {
                                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                                let active_disp = pointer_display;
                                #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                                let active_disp: Option<usize> = None;
                                let rates = multi_stream_bitrates(
                                    &multi_streams,
                                    qos.ratio(),
                                    eff,
                                    delivery.cap_kbps(),
                                    active_disp,
                                );
                                for (ms, rate) in multi_streams.iter().zip(rates.iter()) {
                                    ms.source.set_targets(eff, rate.saturating_mul(1000));
                                    ms.source.set_room(
                                        window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked)),
                                    );
                                }
                                last_kbps = rates.iter().copied().sum();
                            } else if let Some(s) = &source {
                                if last_kbps > 0 {
                                    s.set_targets(eff, last_kbps.saturating_mul(1000));
                                }
                                s.set_room(delivery.room(active_fps, last_kbps, out.video_bytes(), now));
                            }
                        }
                    }
                    // Only a frame sent and not yet acknowledged moves the mark.
                    Message::Received { frame, stream: Some(s_idx) } => {
                        if let Some(ms) = multi_streams.iter_mut().find(|m| m.index == s_idx)
                            && ms.frame_no.wrapping_sub(frame) < ms.frame_no.wrapping_sub(ms.acked)
                        {
                            let now = Instant::now();
                            let delta = frame.wrapping_sub(ms.acked);
                            returned();
                            ms.acked = frame;
                            delivery.on_ack_stream(s_idx as u8, frame, now);
                            diag.note_ack(now, delta, delivery.goodput_kbps());
                            window = video::window(active_fps, delivery.min_rtt_ms());
                            let room_all = delivery.room(
                                active_fps,
                                last_kbps,
                                out.video_bytes() + out.inflight_bytes(),
                                now,
                            );
                            ms.source.set_room(
                                room_all.min(window.saturating_sub(ms.frame_no.wrapping_sub(ms.acked))),
                            );
                        }
                    }
                    Message::Received { frame, stream: None } => {
                        if frame_no.wrapping_sub(frame) < frame_no.wrapping_sub(acked) {
                            let now = Instant::now();
                            let delta = frame.wrapping_sub(acked);
                            returned();
                            acked = frame;
                            acked_at = now;
                            slow_logged = false;
                            delivery.on_ack(frame, now);
                            diag.note_ack(now, delta, delivery.goodput_kbps());
                            window = video::window(active_fps, delivery.min_rtt_ms());
                            // A picture due counts from when there is room
                            // to send it.
                            if due_since.is_some() {
                                due_since = Some(now);
                            }
                            if let Some(s) = &source {
                                s.set_room(delivery.room(
                                    active_fps,
                                    last_kbps,
                                    out.video_bytes() + out.inflight_bytes(),
                                    now,
                                ));
                            }
                        }
                    }
                    // The controller echoes probes at once; the host measures them.
                    // The host starts its sound for a controller that may
                    // hear it and asks; it stops when asked, or when it
                    // cannot capture (it then sends none).
                    Message::Audio { on } if matches!(side, Side::Host { .. }) => {
                        if on && may_hear {
                            if sound.is_none() {
                                // Opening may wait on the system: off the
                                // network's threads.
                                sound = tokio::task::spawn_blocking(audio::Source::open)
                                    .await
                                    .map_err(|e| e.to_string())
                                    .and_then(|r| r)
                                    .inspect_err(|e| log::info!("sound did not open: {e}"))
                                    .ok();
                            }
                        } else {
                            sound = None;
                        }
                    }
                    Message::Audio { .. } => {}
                    // Only a session that may give input may lock the
                    // screen.
                    #[cfg(windows)]
                    Message::LockAfter { on } if injector.is_some() && matches!(side, Side::Host { .. }) => {
                        lock_after.0 = on;
                    }
                    Message::LockAfter { .. } => {}
                    Message::TestDelay { reply: false } => {
                        out.once(&out.echo, &Message::TestDelay { reply: true })?;
                    }
                    Message::TestDelay { reply: true } => {
                        if let Some(t) = probe_sent.take() {
                            returned();
                            if std::mem::take(&mut stale_probe) {
                                continue;
                            }
                            let now = Instant::now();
                            last_delay = t.elapsed().as_millis() as u32;
                            delivery.on_probe(last_delay);
                            diag.note_probe(now, last_delay, delivery.queue_ms());
                            window = video::window(active_fps, delivery.min_rtt_ms());
                            if let Some(m) = &meter {
                                m.delay(last_delay);
                            }
                            qos.user_network_delay(QOS_VIEWER, last_delay);
                        }
                    }
                    Message::Stats {
                        delay_ms,
                        fps,
                        bitrate,
                        encode_ms,
                        frames,
                        video,
                        sent_bitrate,
                        wire_bitrate,
                        queue_ms,
                        transport,
                        underlay,
                        loss_pct,
                        fec_active,
                        pacing_kbps,
                    } => {
                        if !host_sends_video {
                            host_sends_video = true;
                            if let Some((g, _)) = &gate {
                                g.video_started(heard);
                            }
                        }
                        if let Some(m) = &meter {
                            // Only record route throughput when active traffic is
                            // flowing and either rate is substantial or the path
                            // showed queuing/congestion — never let a still screen
                            // or low user-selected preset poison Auto routing.
                            let delivered_kbps = if sent_bitrate > 0 {
                                sent_bitrate / 1000
                            } else {
                                bitrate / 1000
                            };
                            let congested = queue_ms >= 45 || delay_ms >= 150;
                            if frames >= 5 && (delivered_kbps >= 4_000 || congested) {
                                m.bitrate(delivered_kbps);
                            }
                            // The round trip the host's probes measured: the
                            // route's, for Auto and for a move to a better one.
                            if delay_ms > 0 {
                                m.delay(delay_ms);
                            }
                        }
                        if let Some(q) = &queue {
                            let mut packet = vec![media::packet::STATS];
                            packet.extend(serde_json::to_vec(&json!({
                                "delay_ms": delay_ms,
                                "fps": fps,
                                "bitrate": bitrate,
                                "encode_ms": encode_ms,
                                "frames": frames,
                                "video": video,
                                "sent_bitrate": sent_bitrate,
                                "wire_bitrate": wire_bitrate,
                                "queue_ms": queue_ms,
                                "transport": transport,
                                "underlay": underlay,
                                "loss_pct": loss_pct,
                                "fec_active": fec_active,
                                "pacing_kbps": pacing_kbps,
                            })).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                    Message::Bye => return Ok(()),
                    Message::Clipboard { text } => {
                        if let Some(c) = &clip
                            && text_ok
                            && clip_use.share
                            && clip_use.front
                            && text.len() <= crate::clipboard::MAX_TEXT
                        {
                            decode_png.retire();
                            clip_history(&queue, "host", Crossed::Text(&text));
                            let _ = c.writes.send(crate::clipboard::Item::Text(text));
                        }
                    }
                    Message::ClipboardImage { png } => {
                        if let Some(c) = &clip
                            && text_ok
                            && clip_use.share
                            && clip_use.front
                        {
                            if crate::agent::link().is_some() {
                                // The helper is privileged and never decodes remote
                                // media: forward the bounded opaque base64 PNG to
                                // the session agent, which decodes it only in an
                                // unprivileged user process.
                                if !png.is_empty()
                                    && png.len() <= crate::clipboard::MAX_PNG * 4 / 3 + 4
                                {
                                    clip_history(&queue, "host", Crossed::Png(&png));
                                    let _ = c.writes.send(crate::clipboard::Item::Png(png));
                                }
                            } else {
                                // A blocking decoder must not hold up this session's
                                // video, control traffic or clipboard ownership changes.
                                decode_png.submit(png);
                            }
                        }
                    }
                    Message::ClipboardFiles { id, files } => {
                        receiving_files = (queue.is_some() && clip_use.share && clip_use.front).then(|| files.clone());
                        if let Some(t) = transfers.as_mut()
                            && clip_use.share
                            && clip_use.front
                            && t.offered(id, files)
                        {
                            decode_png.retire();
                            out.json(&Message::FilesGet { id })?;
                        }
                    }
                    Message::FilesGet { id } => {
                        if let Some(t) = transfers.as_mut() {
                            t.get(id);
                        }
                    }
                    Message::FilesStop { id } => {
                        if let Some(t) = transfers.as_mut() {
                            t.stop(id);
                        }
                    }
                    Message::FilesCancel { id } => {
                        if let Some(t) = transfers.as_mut() {
                            t.cancelled(id);
                        }
                    }
                    Message::Cursor { x, y, visible, display } => {
                        if let Some(q) = &queue {
                            let mut packet = vec![media::packet::CURSOR];
                            let mut obj = json!({"x": x, "y": y, "visible": visible});
                            if let Some(d) = display {
                                obj["display"] = json!(d);
                            }
                            packet.extend(serde_json::to_vec(&obj).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                    Message::VideoStart(v) => {
                        if let Some(q) = &queue {
                            // The ordered description commits the mode change.
                            // An old single-stream request would otherwise ask
                            // every new display for a key frame once a second.
                            if receiving_multi != v.stream.is_some() {
                                receiving_multi = v.stream.is_some();
                                q.reset_video();
                                reassembler = media::Reassembler::default();
                                stream_reassemblers = media::StreamReassemblers::default();
                            }
                            let mut packet = vec![media::packet::VIDEO_START];
                            packet.extend(serde_json::to_vec(&v).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                    // The controller picks another display: capture it
                    // instead, and map input and the pointer onto it.
                    Message::Display { index } => {
                        let was_multi = !watched.is_empty() || !multi_streams.is_empty() || multi_opening.is_some();
                        watched.clear();
                        multi_streams.clear();
                        multi_opening = None;
                        if let Some(&d) = displays.get(index)
                            && (was_multi || source.as_ref().is_some_and(|s| s.display != Some(d)))
                        {
                            auto_res.reset(auto_res.preset);
                            reopen!(Some(d));
                        }
                    }
                    // The controller selects one or more displays to watch
                    // simultaneously (`multi-display`).
                    Message::DisplaysWatch { indices } if wants_video && !wired => {
                        if displays.is_empty() {
                            displays = tokio::task::spawn_blocking(video::displays)
                                .await
                                .unwrap_or_default();
                        }
                        let mut uniq = Vec::new();
                        for i in indices {
                            if i < displays.len() && !uniq.contains(&i) {
                                uniq.push(i);
                                if uniq.len() >= MAX_WATCH_DISPLAYS {
                                    break;
                                }
                            }
                        }
                        if uniq.len() <= 1 {
                            let was_multi = !watched.is_empty() || !multi_streams.is_empty() || multi_opening.is_some();
                            watched.clear();
                            multi_streams.clear();
                            multi_opening = None;
                            let target = uniq.first().and_then(|&i| displays.get(i).copied());
                            if !chosen.is_empty() && (was_multi || source.as_ref().is_some_and(|s| s.display != target)) {
                                auto_res.reset(auto_res.preset);
                                reopen!(target);
                            } else {
                                want_display = target;
                            }
                        } else if watched != uniq || (multi_streams.is_empty() && multi_opening.is_none()) {
                            auto_res.reset(auto_res.preset);
                            watched = uniq;
                            if !chosen.is_empty() {
                                reopen_multi!();
                            }
                        }
                    }
                    Message::DisplaysWatch { .. } => {}
                    #[cfg(any(windows, target_os = "macos"))]
                    Message::DisplayConfig {
                        width,
                        height,
                        scale,
                        restore,
                        virtual_display,
                    } if injector.is_some() && !wired => {
                        let state = display_state.clone();
                        if restore {
                            let restored = tokio::task::spawn_blocking(move || {
                                state.lock().ok().is_some_and(|mut st| st.restore())
                            })
                            .await
                            .unwrap_or(false);
                            dynamic_size_active = false;
                            if restored && wants_video && !chosen.is_empty() && watched.is_empty() {
                                reopen!(None);
                            }
                        } else if width > 0 && height > 0 {
                            let applied = tokio::task::spawn_blocking(move || {
                                state
                                    .lock()
                                    .ok()
                                    .and_then(|mut st| st.apply(width, height, scale, virtual_display))
                            })
                            .await
                            .ok()
                            .flatten();
                            if let Some(applied) = applied {
                                auto_res.reset(auto_res.preset);
                                dynamic_size_active = true;
                                if applied.changed
                                    && wants_video
                                    && !chosen.is_empty()
                                    && watched.is_empty()
                                {
                                    reopen!(applied.display.or(want_display));
                                }
                            }
                        }
                    }
                    Message::DisplayConfig { .. } => {}
                    // The controller's codecs: the video starts in the best
                    // of them this host can send.
                    Message::Codecs { decode, i444 } => {
                        codecs_due = None;
                        decodes = (decode, i444);
                        // Listing the encoders asks the system: off the
                        // network's threads.
                        hevc_first = tokio::task::spawn_blocking(video::hevc_hardware).await.unwrap_or(false);
                        let c = pick(&decodes, auto_res.preset, full_colour, hevc_first, preferred.as_deref(), raw);
                        if wants_video {
                            offer = video::offer(&decodes.0, &video::encodable()).iter().map(|c| c.to_string()).collect();
                            #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                            if raw && decodes.0.iter().any(|d| d == crate::kvm::RAW) {
                                offer.push(crate::kvm::RAW.into());
                            }
                            out.json(&Message::CodecOffer { codecs: offer.clone() })?;
                        }
                        // The video opens again only when the first choice
                        // changes: the fallbacks after it differing (codecs
                        // that came after the wait) is no reason to drop a
                        // stream and its hardware encoder.
                        let active = source.is_some() || !multi_streams.is_empty() || multi_opening.is_some();
                        let first_changed = !active || c.first() != chosen.first();
                        chosen = c;
                        if wants_video && first_changed {
                            if watched.len() >= 2 {
                                reopen_multi!();
                            } else {
                                reopen!(want_display);
                            }
                        }
                    }
                    // The viewer picks a codec of the offer, or Auto (a name
                    // the host does not send changes nothing); the video
                    // restarts when that changes which one goes first. A
                    // resumed session's choice comes before the codecs.
                    Message::Codec { codec } => {
                        preferred = (codec != "auto").then_some(codec).or_else(|| auto.clone());
                        if wants_video && !decodes.0.is_empty() {
                            let c = pick(&decodes, auto_res.preset, full_colour, hevc_first, preferred.as_deref(), raw);
                            let first_changed = c.first() != chosen.first();
                            chosen = c;
                            if first_changed {
                                if watched.len() >= 2 && (!multi_streams.is_empty() || multi_opening.is_some()) {
                                    reopen_multi!();
                                } else if source.is_some() || opening.is_some() {
                                    reopen!(want_display);
                                }
                            }
                        }
                    }
                    // A controller shows what the host can send.
                    Message::CodecOffer { codecs } => {
                        if let Some(q) = &queue {
                            let mut packet = vec![media::packet::CODECS];
                            packet.extend(serde_json::to_vec(&json!({"codecs": codecs})).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                    Message::Displays { list, current } => {
                        if let Some(q) = &queue {
                            let mut packet = vec![media::packet::DISPLAYS];
                            packet.extend(serde_json::to_vec(&json!({"list": list, "current": current})).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                    // A viewer that (re)opens asks for a key frame: describe the
                    // stream, its displays and the codecs again and start a
                    // new group of pictures.
                    Message::KeyFrame { stream } => {
                        if !multi_streams.is_empty() {
                            if stream.is_none() {
                                if displays.len() >= 2 {
                                    out.in_video(&Message::Displays {
                                        list: displays.clone(),
                                        current: multi_streams[0].index,
                                    })?;
                                }
                                if !offer.is_empty() {
                                    out.json(&Message::CodecOffer { codecs: offer.clone() })?;
                                }
                            }
                            for ms in &multi_streams {
                                if stream.is_some_and(|want| want != ms.index) {
                                    continue;
                                }
                                if !key_in_flight(ms.key_sent, ms.acked) {
                                    ms.source.key_frame();
                                }
                                out.in_video(&Message::VideoStart(ms.source.start.clone()))?;
                            }
                            continue;
                        }
                        let mut unused = false;
                        if let Some(s) = &source {
                            // A key frame already on its way answers this ask:
                            // no new one, and no picture counted as due. Under
                            // active congestion, also coalesce duplicate asks
                            // within 500 ms of a recently delivered key frame
                            // to prevent keyframe storms on jittery links.
                            let in_flight = key_in_flight(key_sent, acked);
                            let cooled = delivery.is_congested()
                                && key_sent.is_some_and(|(_, at)| at.elapsed() < Duration::from_millis(500));
                            if !in_flight && !cooled {
                                s.key_frame();
                            }
                            announce(&out, s, &displays)?;
                            if !offer.is_empty() {
                                out.json(&Message::CodecOffer { codecs: offer.clone() })?;
                            }
                            if s.why.is_none() && !in_flight {
                                due_since.get_or_insert_with(Instant::now);
                                // A key frame that arrived (acknowledged) and
                                // was asked for again a while later is one
                                // the viewer could not use: after three, the
                                // next recovery step (for viewers that do
                                // not say so themselves).
                                if !viewer_says
                                    && let Some((no, at)) = key_sent
                                    && at.elapsed() >= KEY_UNUSED
                                    && (acked.wrapping_sub(no) as i32) >= 0
                                    && stepped_at.is_none_or(|t| t.elapsed() >= STEP_GRACE)
                                {
                                    key_sent = None;
                                    unused_keys += 1;
                                    unused = unused_keys >= 3;
                                }
                            }
                        }
                        if unused {
                            trouble!("the viewer could not use the key frames it got".to_string());
                        }
                    }
                    // The viewer has shown no picture for a while (a
                    // `recovery` controller says so each second): after
                    // VIEWER_WAIT the next recovery step, each given
                    // STEP_GRACE to work.
                    Message::NoPicture { for_ms, why, stream } => {
                        if !multi_streams.is_empty() {
                            for ms in &multi_streams {
                                if stream.is_some_and(|want| want != ms.index) {
                                    continue;
                                }
                                if !key_in_flight(ms.key_sent, ms.acked) {
                                    ms.source.key_frame();
                                }
                            }
                            continue;
                        }
                        if source.as_ref().is_some_and(|s| s.why.is_none())
                            && reopen_at.is_none()
                            // A key frame on its way, or one due that the
                            // host's own check follows (NO_PICTURE), is
                            // waited for.
                            && !key_in_flight(key_sent, acked)
                            && due_since.is_none_or(|t| t.elapsed() >= NO_PICTURE)
                            && u128::from(for_ms) >= VIEWER_WAIT.as_millis()
                            && stepped_at.is_none_or(|t| t.elapsed() >= STEP_GRACE)
                        {
                            trouble!(format!("the viewer shows no picture ({})", picture_why(&why)));
                        }
                    }
                    // Input reaches the host only with control-input; a
                    // malformed event is dropped, not fatal.
                    // A person's input takes over from the host's AI task:
                    // it pauses before the event is injected. Pointer moves
                    // alone (a hand resting on the viewer) neither take over
                    // nor reach the desktop while the AI acts.
                    // A controller's `sync` (after a stall or a resume): the
                    // host lets go of whatever else this session holds. It
                    // only releases, so it takes nothing over.
                    // A NanoKVM session's input goes to the wired computer
                    // (its keys by their USB usages); a `sync` releases what
                    // the controller no longer holds.
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    Message::Input { event } if hid.is_some() => {
                        let hid = hid.as_mut().expect("checked");
                        if event["kind"] == "sync" {
                            if let Ok(s) = serde_json::from_value::<crate::input::Sync>(event)
                                && s.held.valid()
                            {
                                for e in held.releases_beyond_on(&s.held, pointer_at, pointer_display) {
                                    held.follow(&e);
                                    hid.inject(&e);
                                }
                            }
                        } else if let Ok(e) = serde_json::from_value::<crate::input::Event>(event) {
                            if let crate::input::Event::Pointer { x, y, display, .. } = e {
                                pointer_at = (x, y);
                                pointer_display = display;
                            }
                            held.follow(&e);
                            hid.inject(&e);
                            let quiet = input_at.is_none_or(|t| t.elapsed() >= INPUT_BOOST);
                            input_at = Some(Instant::now());
                            if quiet && last_kbps > 0 && let Some(s) = &source {
                                let fps = boosted(
                                    qos.fps(),
                                    delivery.fps_cap(fps_cap, Some(&s.start), auto_res.preset),
                                    input_at,
                                    last_delay,
                                    delivery.queue_ms(),
                                    qos.user_in_congestion(QOS_VIEWER) || delivery.is_congested(),
                                    out.video_bytes(),
                                );
                                active_fps = fps;
                                s.set_targets(fps, last_kbps.saturating_mul(1000));
                            }
                        }
                    }
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    Message::Input { event } if event["kind"] == "sync" => {
                        if let (Some(inj), Ok(s), Side::Host { access, .. }) = (injector.as_mut(), serde_json::from_value::<crate::input::Sync>(event), &side)
                            && s.held.valid()
                        {
                            for e in held.releases_beyond_on(&s.held, pointer_at, pointer_display) {
                                held.follow(&e);
                                inject_event(
                                    inj,
                                    &e,
                                    default_area,
                                    &mut displays,
                                    kyokai_reachable(crate::input::kyokai_input(), access),
                                );
                            }
                        }
                    }
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    Message::Input { event } => {
                        if let (Some(inj), Ok(e), Side::Host { access, .. }) = (injector.as_mut(), serde_json::from_value::<crate::input::Event>(event), &side) {
                            if let crate::input::Event::Pointer { x, y, display, .. } = e {
                                pointer_at = (x, y);
                                pointer_display = display;
                            }
                            held.follow(&e);
                            inject_event(
                                inj,
                                &e,
                                default_area,
                                &mut displays,
                                kyokai_reachable(crate::input::kyokai_input(), access),
                            );
                            note_remote_input();
                            // The first input after a quiet spell raises
                            // the frame rate now, not at the next probe.
                            let quiet = input_at.is_none_or(|t| t.elapsed() >= INPUT_BOOST);
                            input_at = Some(Instant::now());
                            if quiet && last_kbps > 0 {
                                let fps = boosted(
                                    qos.fps(),
                                    delivery.fps_cap(fps_cap, source.as_ref().map(|s| &s.start), auto_res.preset),
                                    input_at,
                                    last_delay,
                                    delivery.queue_ms(),
                                    qos.user_in_congestion(QOS_VIEWER) || delivery.is_congested(),
                                    out.video_bytes(),
                                );
                                active_fps = fps;
                                if !multi_streams.is_empty() {
                                    let rates = multi_stream_bitrates(
                                        &multi_streams,
                                        qos.ratio(),
                                        fps,
                                        delivery.cap_kbps(),
                                        pointer_display,
                                    );
                                    for (ms, rate) in multi_streams.iter().zip(rates.iter()) {
                                        ms.source.set_targets(fps, rate.saturating_mul(1000));
                                    }
                                    last_kbps = rates.iter().copied().sum();
                                } else if let Some(s) = &source {
                                    s.set_targets(fps, last_kbps.saturating_mul(1000));
                                }
                            }
                        }
                    }
                    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
                    Message::Input { .. } => {}
                    // A newer controller's action this build does not know.
                    Message::Action { action: SessionAction::Unknown } => {}
                    // Session actions need control-input, like input; a
                    // person acting takes over from the host's AI task.
                    // Waking the display does neither: it changes nothing
                    // on the desktop, so no window guard stands in its way
                    // (regression: Wake it's Shift press was refused while
                    // Kyokai's window had the focus).
                    // The wired computer: Ctrl+Alt+Del as keys, and waking
                    // its display with a Shift press; nothing else applies.
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    Message::Action { action } if hid.is_some() => {
                        let hid = hid.as_mut().expect("checked");
                        match action {
                            SessionAction::CtrlAltDel => {
                                hid.ctrl_alt_del();
                            }
                            SessionAction::Wake => {
                                for down in [true, false] {
                                    hid.inject(&crate::input::Event::Scan { code: 0x2A, down, caps: false, num: false });
                                }
                                if let Some(s) = &source {
                                    s.key_frame();
                                }
                            }
                            _ => {}
                        }
                    }
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    Message::Action { action: SessionAction::Wake } => {
                        if injector.is_some() {
                            log::info!("host session: the viewer asks to wake the display");
                            crate::power::wake_display();
                            if let Some(s) = &source {
                                s.key_frame();
                            }
                        }
                    }
                    #[cfg(windows)]
                    Message::Action { action } => {
                        if let (Some(inj), Side::Host { .. }) = (injector.as_mut(), &side) {
                            match action {
                                SessionAction::Lock => {
                                    inj.lock_screen();
                                }
                                SessionAction::CtrlAltDel => {
                                    inj.ctrl_alt_del();
                                }
                                SessionAction::Block | SessionAction::Unblock => {
                                    inj.block_input(action == SessionAction::Block);
                                }
                                SessionAction::PrivacyOn | SessionAction::PrivacyOff => {
                                    inj.privacy(action == SessionAction::PrivacyOn);
                                }
                                SessionAction::Wake | SessionAction::Unknown => {}
                            }
                            if matches!(action, SessionAction::Block | SessionAction::Unblock | SessionAction::PrivacyOn | SessionAction::PrivacyOff) {
                                let now = offered(inj);
                                holding = matches!(now, Message::Actions { blocked: true, .. });
                                out.json(&now)?;
                            }
                        }
                    }
                    #[cfg(not(windows))]
                    Message::Action { .. } => {}
                    Message::Actions { ctrl_alt_del, blocked, privacy } => {
                        if let Some(q) = &queue {
                            let mut packet = vec![media::packet::ACTIONS];
                            packet.extend(serde_json::to_vec(&json!({"ctrl_alt_del": ctrl_alt_del, "blocked": blocked, "privacy": privacy})).map_err(|_| Failure::Broken)?);
                            q.push(packet);
                        }
                    }
                }
            }
        }
    } }
    .await;
    // Input waits for the next connection no more: it is refused until a
    // resumed one opens the gate again, and the GUI says so.
    if let Some((g, _)) = &gate {
        g.stop();
        if let Some(q) = &queue {
            let mut packet = vec![media::packet::INPUT];
            packet.extend(br#"{"paused":true}"#);
            q.push(packet);
        }
    }
    // A write that failed because the peer left after saying bye (its bye
    // waiting behind our frames) is an orderly close, not a broken one.
    if outcome.is_err() {
        while let Ok(frame) = frames.try_recv() {
            if let Ok(mut noise) = noise.lock()
                && let Ok(n) = noise.read_message(&frame, &mut plain)
                && matches!(
                    serde_json::from_slice::<Message>(&plain[..n]),
                    Ok(Message::Bye)
                )
            {
                return Ok(());
            }
        }
        if let Some(q) = &queue {
            q.reset_video();
        }
    }
    outcome
}

/// Frozen copies of what 0.4.0 (protocol 10, no features) parses, to check
/// that everything a newer build sends it still reads.
#[cfg(test)]
mod legacy {
    use serde::Deserialize;

    /// 0.4.0's permissions.
    #[derive(Deserialize, Debug, PartialEq)]
    #[serde(rename_all = "kebab-case")]
    pub enum Permission {
        ViewScreen,
        ControlInput,
        RunAiTask,
        ApproveAiAction,
        Clipboard,
        Files,
        HearSound,
    }

    /// 0.4.0's host_hello.
    #[derive(Deserialize)]
    #[allow(dead_code)]
    pub struct HostHello {
        pub protocol: u32,
        pub version: String,
        pub source: String,
        pub device_key: String,
        pub signature: String,
    }

    /// 0.4.0's client_hello.
    #[derive(Deserialize)]
    #[allow(dead_code)]
    pub struct ClientHello {
        pub protocol: u32,
        pub version: String,
        pub device_key: String,
        pub signature: String,
        pub want: Vec<Permission>,
        pub requests: Option<[String; 2]>,
        #[serde(default)]
        pub resume: Option<String>,
    }

    /// 0.4.0's verdict.
    #[derive(Deserialize)]
    #[allow(dead_code)]
    pub struct Verdict {
        pub accepted: bool,
        #[serde(default)]
        pub granted: Vec<Permission>,
    }
}

#[cfg(test)]
mod compat_tests {
    use super::*;

    #[test]
    fn legacy_peers_parse_the_hellos_a_new_build_sends() {
        let host = HostHello {
            protocol: PROTOCOL,
            version: "0.4.1".into(),
            source: SOURCE_URL.into(),
            device_key: "k".into(),
            signature: "s".into(),
            features: vec![feature::STATUS.into(), feature::TUNNEL.into()],
            name: None,
            pq_kem: Some(PqKemHello {
                alg: crate::pq::KEM_ALG.into(),
                ek: "ek".into(),
            }),
            pq_device_key: Some("pqk".into()),
            pq_signature: Some("pqs".into()),
            mygo_node_id: Some("e4a91c087b3d2f10".into()),
            mygo_node_id_sig: Some("nsig".into()),
            mygo_node_id_pq_sig: Some("npqsig".into()),
        };
        let old: legacy::HostHello =
            serde_json::from_value(serde_json::to_value(&host).unwrap()).unwrap();
        assert_eq!(old.protocol, 10);
        // What a new controller sends a legacy host: no permission it lacks.
        let want = crate::access::wire_want(
            &[
                Permission::ViewScreen,
                Permission::SeeStatus,
                Permission::UseSsh,
            ],
            &Peer::default(),
        );
        let client = ClientHello {
            protocol: PROTOCOL,
            version: "0.4.1".into(),
            device_key: "k".into(),
            signature: "s".into(),
            want: want.into(),
            requests: None,
            about: None,
            resume: None,
            features: our_features(),
            keys: vec![crate::keys::Proof {
                key: "k".into(),
                signature: "s".into(),
                kind: None,
            }],
            tunnel: Some(crate::tunnel::Service::Ssh),
            watch: true,
            nanokvm: false,
            moves: false,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: Some("e4a91c087b3d2f10".into()),
            mygo_node_id_sig: Some("nsig".into()),
            mygo_node_id_pq_sig: None,
        };
        let old: legacy::ClientHello =
            serde_json::from_value(serde_json::to_value(&client).unwrap()).unwrap();
        assert_eq!(old.want, vec![legacy::Permission::ViewScreen]);
        let verdict = Verdict {
            accepted: true,
            granted: vec![Permission::ViewScreen],
            reason: None,
            resume: None,
            about: None,
            via: Some(Via::Key),
            key: Some("k".into()),
            media_key: None,
            direct_endpoints: Some(vec!["192.168.1.20".into(), "workstation.local".into()]),
        };
        let old: legacy::Verdict =
            serde_json::from_value(serde_json::to_value(&verdict).unwrap()).unwrap();
        assert!(old.accepted);
    }

    #[test]
    fn want_is_filtered_by_what_the_host_announced() {
        let want = [
            Permission::ViewScreen,
            Permission::SeeStatus,
            Permission::UseRdp,
        ];
        let cases: [(&[&str], &[Permission]); 4] = [
            (&[], &[Permission::ViewScreen]),
            (
                &[feature::STATUS],
                &[Permission::ViewScreen, Permission::SeeStatus],
            ),
            (
                &[feature::TUNNEL],
                &[Permission::ViewScreen, Permission::UseRdp],
            ),
            (&[feature::STATUS, feature::TUNNEL], &want),
        ];
        for (features, expect) in cases {
            let peer = Peer {
                features: features.iter().map(|f| f.to_string()).collect(),
            };
            assert_eq!(
                crate::access::wire_want(&want, &peer),
                expect,
                "{features:?}"
            );
        }
    }

    #[test]
    fn new_builds_ignore_unknown_types_and_names() {
        // A hello from 0.4.0: no features.
        let old =
            r#"{"protocol":10,"version":"0.4.0","source":"s","device_key":"k","signature":"s"}"#;
        let host: HostHello = serde_json::from_str(old).unwrap();
        assert!(host.features.is_empty());
        let m: Message = serde_json::from_str(r#"{"type":"from-the-future","x":1}"#).unwrap();
        assert!(matches!(m, Message::Unknown));
        let m: Message = serde_json::from_str(r#"{"type":"action","action":"teleport"}"#).unwrap();
        assert!(matches!(
            m,
            Message::Action {
                action: SessionAction::Unknown
            }
        ));
        let m: Message =
            serde_json::from_str(r#"{"type":"ai-command","id":1,"command":"dance"}"#).unwrap();
        assert!(matches!(m, Message::Unknown));
        let m: Message =
            serde_json::from_str(r#"{"type":"ai-start","key":"k","instruction":"hi"}"#).unwrap();
        assert!(matches!(m, Message::Unknown));
        let v: Verdict = serde_json::from_str(
            r#"{"accepted":true,"granted":["view-screen","run-ai-task","levitate"]}"#,
        )
        .unwrap();
        assert_eq!(v.granted, vec![Permission::ViewScreen]);
        // A protocol outside the range is still refused.
        assert!(speaks(10) && !speaks(9) && !speaks(PROTOCOL + 1));
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;

    /// A writer like EasyTier's TCP stream, whose flush waits until the
    /// peer acknowledged everything: it never does here.
    struct AckFlush(Vec<u8>);

    impl AsyncWrite for AckFlush {
        fn poll_write(
            mut self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
            b: &[u8],
        ) -> std::task::Poll<std::io::Result<usize>> {
            self.0.extend_from_slice(b);
            std::task::Poll::Ready(Ok(b.len()))
        }
        fn poll_flush(
            self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
        ) -> std::task::Poll<std::io::Result<()>> {
            std::task::Poll::Pending
        }
        fn poll_shutdown(
            self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
        ) -> std::task::Poll<std::io::Result<()>> {
            std::task::Poll::Pending
        }
    }

    /// A host's end of a connection that can drop without the host noticing:
    /// once cut, the other end sees it close while the host's reads wait
    /// forever and its writes vanish (a network gone, not yet timed out).
    #[derive(Clone)]
    struct Stall(Arc<Mutex<Option<tokio::io::DuplexStream>>>);

    impl Stall {
        fn cut(&self) {
            *self.0.lock().unwrap() = None;
        }
    }

    impl AsyncRead for Stall {
        fn poll_read(
            self: std::pin::Pin<&mut Self>,
            cx: &mut std::task::Context<'_>,
            buf: &mut tokio::io::ReadBuf<'_>,
        ) -> std::task::Poll<std::io::Result<()>> {
            match self.0.lock().unwrap().as_mut() {
                Some(s) => std::pin::Pin::new(s).poll_read(cx, buf),
                None => std::task::Poll::Pending,
            }
        }
    }

    impl AsyncWrite for Stall {
        fn poll_write(
            self: std::pin::Pin<&mut Self>,
            cx: &mut std::task::Context<'_>,
            b: &[u8],
        ) -> std::task::Poll<std::io::Result<usize>> {
            match self.0.lock().unwrap().as_mut() {
                Some(s) => std::pin::Pin::new(s).poll_write(cx, b),
                None => std::task::Poll::Ready(Ok(b.len())),
            }
        }
        fn poll_flush(
            self: std::pin::Pin<&mut Self>,
            cx: &mut std::task::Context<'_>,
        ) -> std::task::Poll<std::io::Result<()>> {
            match self.0.lock().unwrap().as_mut() {
                Some(s) => std::pin::Pin::new(s).poll_flush(cx),
                None => std::task::Poll::Ready(Ok(())),
            }
        }
        fn poll_shutdown(
            self: std::pin::Pin<&mut Self>,
            cx: &mut std::task::Context<'_>,
        ) -> std::task::Poll<std::io::Result<()>> {
            match self.0.lock().unwrap().as_mut() {
                Some(s) => std::pin::Pin::new(s).poll_shutdown(cx),
                None => std::task::Poll::Ready(Ok(())),
            }
        }
    }

    /// Writing a frame never waits for the peer's acknowledgement: with
    /// EasyTier's flush that allowed one message per round trip, which
    /// starved video and sound and stalled the session.
    #[tokio::test]
    async fn frames_do_not_wait_for_acknowledgement() {
        let mut w = AckFlush(Vec::new());
        for _ in 0..100 {
            tokio::time::timeout(Duration::from_millis(100), write_frame(&mut w, b"sound"))
                .await
                .expect("a frame write waited for the peer")
                .unwrap();
        }
        assert_eq!(w.0.len(), 100 * (2 + 5));
    }

    /// A short RTT only accelerates recovery after a complete blackout on
    /// a modern transport, never a slow relay or a legacy host.
    #[test]
    fn desktop_control_ping_grace_tracks_the_path() {
        for (grace, rtt, receiving, ms) in [
            (SILENT, 32, false, 1000),
            (SILENT, 150, false, 1500),
            (SILENT, 270, false, 2000),
            (SILENT, 0, false, 2000),
            (SILENT, 32, true, 2000),
            (SILENT_OLD, 32, false, 6000),
        ] {
            assert_eq!(
                ping_timeout(grace, rtt, receiving),
                Duration::from_millis(ms)
            );
        }
    }

    /// A person's recent input lifts the frame rate to the viewer's cap only
    /// while the path is uncongested (low delay, low queue, QoS not congested,
    /// low writer backlog); lowering the cap always clamps the output.
    #[test]
    fn input_lifts_the_frame_rate() {
        let now = Some(Instant::now());
        let old = Instant::now().checked_sub(INPUT_BOOST + Duration::from_secs(1));
        for (qos, cap, at, delay, queue, congested, backlog, want) in [
            (15, 30, now, 20, 0, false, 0, 30),
            (15, 60, now, 20, 0, false, 0, 60),
            (15, 240, now, 20, 10, false, 0, 240),
            (15, 30, now, BOOST_DELAY_MS, 0, false, 0, 15),
            (15, 240, now, 40, 40, false, 0, 15), // excess queue suppresses boost
            (15, 240, now, 40, 0, true, 0, 15),   // QoS congestion suppresses boost
            (15, 240, now, 20, 0, false, 300 << 10, 15), // writer backlog suppresses boost
            (15, 30, old, 20, 0, false, 0, 15),
            (15, 30, None, 20, 0, false, 0, 15),
            (30, 10, now, 20, 0, false, 0, 10), // lower cap clamps immediately
        ] {
            assert_eq!(
                boosted(qos, cap, at, delay, queue, congested, backlog),
                want,
                "{qos} {cap} {delay} {queue} {congested} {backlog}"
            );
        }
    }

    /// The viewer's sound request crosses as `{"type": "audio", on}`.
    #[test]
    fn the_sound_request_crosses_by_name() {
        let m: Message = serde_json::from_str(r#"{"type":"audio","on":false}"#).unwrap();
        assert!(matches!(m, Message::Audio { on: false }));
        assert_eq!(
            serde_json::to_value(Message::Audio { on: true }).unwrap(),
            json!({"type": "audio", "on": true})
        );
    }

    #[test]
    fn only_a_version_from_an_incompatible_host_is_kept() {
        for (v, ok) in [
            ("0.1.2", true),
            ("1.0.0-beta.1", true),
            ("", false),
            ("v0.1.2", false),
            ("0.1.2 please update", false),
            ("0.1.2\nnext", false),
            ("1234567890123456789012345", false),
        ] {
            assert_eq!(is_version(v), ok, "{v:?}");
        }
    }
    use crate::store::Secrets;
    use std::sync::atomic::Ordering;

    /// A test device with an empty clipboard.
    pub(crate) fn device(version: &str) -> Arc<Ctx> {
        device_full(Arc::default(), version)
    }

    /// A device whose clipboard is `board`. A password grants nothing
    /// without asking, so every login here is confirmed unless a test
    /// sets the password grants.
    fn device_full(board: crate::clipboard::fake::Board, version: &str) -> Arc<Ctx> {
        let secrets = Arc::new(Secrets::memory());
        let access = Access::load(secrets.clone()).unwrap();
        access.set_password_grants(Vec::new()).unwrap();
        Arc::new(Ctx {
            clipboard: crate::clipboard::fake::opener(board),
            identity: Arc::new(Identity::load_or_create(&secrets).unwrap()),
            access: Arc::new(access),
            sessions: Arc::new(Sessions::default()),
            watching: Arc::default(),
            version: version.into(),
            about: Mutex::new(crate::about::Local::load(&test_dir(), None)),
        })
    }

    /// An empty state folder of its own for a test device.
    fn test_dir() -> std::path::PathBuf {
        static N: AtomicUsize = AtomicUsize::new(0);
        let dir = std::env::temp_dir().join(format!(
            "kyokai-session-{}-{}",
            std::process::id(),
            N.fetch_add(1, Ordering::Relaxed)
        ));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn connect_without_asking_and_the_accepted_passwords_decide_admission() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        {
            let mut slots = host.access.slots.lock().unwrap();
            let key = host.identity.public_key();
            slots.set_temporary("k7mq2xpa", &key).unwrap();
            slots
                .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
                .unwrap();
        }
        // What a password grants without asking (the test devices grant
        // nothing by default).
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        let dialed = host.identity.device_id();
        let view = vec![Permission::ViewScreen];
        let try_pw = |pw: &'static str, decide: Option<Vec<Permission>>| {
            let (host, controller, dialed, view) = (
                host.clone(),
                controller.clone(),
                dialed.clone(),
                view.clone(),
            );
            async move {
                let id = attempt_with(&host, &controller, &dialed, pw, decide, view).await;
                let s = session(&controller, id);
                if s["state"] == "connected" {
                    controller.sessions.close(id).unwrap();
                }
                s
            }
        };
        // Nobody at the computer (Background service): the permanent
        // password admits, Connect without asking being on by default,
        // with what a password grants; the temporary one finds nobody.
        host.access.set_serve(Serve::Unattended);
        let s = try_pw("long-lived-pw", None).await;
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        assert_eq!(
            try_pw("k7mq2xpa", None).await["failure"],
            json!({"refused": "absent"})
        );
        // Turned off, even the permanent password finds nobody to ask.
        host.access.set_without_asking(false).unwrap();
        assert_eq!(
            try_pw("long-lived-pw", None).await["failure"],
            json!({"refused": "absent"})
        );
        // With someone there, a correct password asks (and is denied here).
        host.access.set_serve(Serve::All);
        assert_eq!(
            try_pw("k7mq2xpa", None).await["failure"],
            json!({"refused": "denied"})
        );
        // Only the permanent password accepted: the temporary one is wrong.
        host.access.set_without_asking(true).unwrap();
        host.access
            .set_password_mode(crate::access::PasswordMode::Permanent)
            .unwrap();
        assert_eq!(
            try_pw("k7mq2xpa", None).await["failure"],
            json!({"refused": "password"})
        );
        assert_eq!(try_pw("long-lived-pw", None).await["state"], "connected");
        // A host that serves no one refuses even the permanent password.
        host.access.set_serve(Serve::None);
        assert_eq!(
            try_pw("long-lived-pw", None).await["failure"],
            json!({"refused": "absent"})
        );
    }

    /// A host that stops (its user quits Kyokai) says goodbye: the
    /// controller's session ends at once, closed, instead of waiting for the
    /// connection to time out and then trying to resume it.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_stopping_host_ends_the_controllers_session() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        {
            let mut slots = host.access.slots.lock().unwrap();
            let key = host.identity.public_key();
            slots
                .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
                .unwrap();
        }
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host.access.set_serve(Serve::Unattended);
        let dialed = host.identity.device_id();
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "long-lived-pw",
            None,
            vec![Permission::ViewScreen],
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        // The host marks its side connected on its own task.
        let until = Instant::now() + Duration::from_secs(2);
        while !host.sessions.any_connected() && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert!(host.sessions.any_connected());
        host.sessions.close_all();
        let until = Instant::now() + Duration::from_secs(2);
        while session(&controller, id)["state"] == "connected" && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        let s = session(&controller, id);
        assert_eq!(s["state"], "closed", "{s}");
        // The host unmarks its side on its own task too.
        let until = Instant::now() + Duration::from_secs(2);
        while host.sessions.any_connected() && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert!(!host.sessions.any_connected());
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_password_admits_within_its_grants_and_a_request_without_one_asks() {
        use Permission::*;
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        host.access
            .set_password_grants(vec![ViewScreen, ControlInput])
            .unwrap();
        let dialed = host.identity.device_id();
        // Within the grants: in at once (an open confirmation would be
        // denied here).
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen", "control-input"]));
        controller.sessions.close(id).unwrap();
        // More than the grants: the host's user is asked and chooses.
        let want = vec![ViewScreen, UseSsh];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(vec![ViewScreen]),
            want,
        )
        .await;
        let s = session(&controller, id);
        assert_eq!(s["granted"], json!(["view-screen"]), "{s}");
        controller.sessions.close(id).unwrap();
        // Without a password: asked, and allowed with what the user chose;
        // the host learns who asks.
        let id = attempt(&host, &controller, &dialed, "", Some(vec![ViewScreen])).await;
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        let hosted = host
            .sessions
            .list()
            .as_array()
            .unwrap()
            .last()
            .unwrap()
            .clone();
        assert_eq!(hosted["peer"], json!(controller.about()));
        controller.sessions.close(id).unwrap();
        // A denied request counts as a failed login: the fifth blocks the
        // address.
        for _ in 0..crate::access::FAILS_PER_ADDRESS {
            let id = attempt(&host, &controller, &dialed, "", None).await;
            assert_eq!(
                session(&controller, id)["failure"],
                json!({"refused": "denied"})
            );
        }
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "rate-limited"})
        );
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn names_cross_only_after_the_login() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.about
            .lock()
            .unwrap()
            .set(Some("Living room"), None)
            .unwrap();
        controller
            .about
            .lock()
            .unwrap()
            .set(Some("Laptop"), None)
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        // A wrong password learns nothing, and tells nothing.
        let stranger = device("1.0.2");
        stranger
            .about
            .lock()
            .unwrap()
            .set(Some("Stranger"), None)
            .unwrap();
        let id = attempt(&host, &stranger, &dialed, "wrong-one", None).await;
        assert_eq!(session(&stranger, id)["peer"]["name"], "");
        let hosts = host.sessions.list();
        assert!(
            hosts
                .as_array()
                .unwrap()
                .iter()
                .all(|e| e["peer"]["name"] == ""),
            "the host kept a name from a failed login"
        );
        let view = vec![Permission::ViewScreen];
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(view)).await;
        assert_eq!(session(&controller, id)["state"], "connected");
        assert_eq!(session(&controller, id)["peer"]["name"], "Living room");
        assert_eq!(controller.access.recent()[0].1.about.name, "Living room");
        let trusted = host.access.trusted();
        assert_eq!(trusted.values().next().unwrap().about.name, "Laptop");
        let hosts = host.sessions.list();
        assert!(
            hosts
                .as_array()
                .unwrap()
                .iter()
                .any(|e| e["state"] == "connected" && e["peer"]["name"] == "Laptop")
        );
    }

    /// A host offers its session actions only to a controller that may
    /// control input; the user mode cannot send Ctrl+Alt+Del. (Locking and
    /// blocking would act on this machine's desktop and are not run here.)
    #[cfg(windows)]
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn session_actions_are_offered_with_control_input_only() {
        for (granted, offered) in [
            (vec![Permission::ViewScreen, Permission::ControlInput], true),
            (vec![Permission::ViewScreen], false),
        ] {
            let host = device("1.0.0");
            let controller = device("1.0.1");
            host.access
                .slots
                .lock()
                .unwrap()
                .set_temporary("k7mq2xpa", &host.identity.public_key())
                .unwrap();
            let dialed = host.identity.device_id();
            let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(granted)).await;
            let (queue, _) = controller.sessions.media(id).unwrap();
            let until = Instant::now() + Duration::from_secs(3);
            let mut actions = None;
            while actions.is_none() && Instant::now() < until {
                if let Ok(p) = queue.pop(Duration::from_millis(200))
                    && p[0] == media::packet::ACTIONS
                {
                    actions = Some(serde_json::from_slice::<Value>(&p[1..]).unwrap());
                }
            }
            match (offered, actions) {
                (true, Some(a)) => assert_eq!(
                    a,
                    json!({"ctrl_alt_del": false, "blocked": false, "privacy": false})
                ),
                (false, None) => {}
                (_, a) => panic!("offered {offered}, got {a:?}"),
            }
            controller.sessions.close(id).unwrap();
        }
    }

    /// A Map-mode key travels from the controller's GUI through the session
    /// to the host's injector by scan code, press and release. (The
    /// injector's test sink records instead of injecting.)
    #[cfg(windows)]
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn map_mode_keys_reach_the_host_by_scan_code() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let granted = vec![Permission::ViewScreen, Permission::ControlInput];
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(granted)).await;
        assert_eq!(session(&controller, id)["state"], "connected");
        let (_, control) = controller.sessions.media(id).unwrap();
        // Right Ctrl (extended) and D, which no other test presses.
        let ours = |s: &(u16, u16, u32, usize)| s.2 & 0x8 != 0 && matches!(s.1, 0x1D | 0x20);
        for (code, down) in [(0xE01D, true), (0x20, true), (0x20, false), (0xE01D, false)] {
            let event = json!({"kind": "scan", "code": code, "down": down});
            control
                .send(json!({"type": "input", "event": event}))
                .await
                .unwrap();
        }
        let until = Instant::now() + Duration::from_secs(3);
        let mut sent = Vec::new();
        while sent.len() < 4 && Instant::now() < until {
            sent.extend(crate::input::take_sent(ours));
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        // The injector drops presses while a Kyokai window is in front (its
        // releases always pass, so nothing stays held): nothing to compare.
        if sent.iter().all(|s| s.2 & 0x2 != 0) {
            controller.sessions.close(id).unwrap();
            return;
        }
        let tag = crate::input::INJECTED_TAG;
        assert_eq!(
            sent,
            [
                (0, 0x1D, 0x8 | 0x1, tag),
                (0, 0x20, 0x8, tag),
                (0, 0x20, 0x8 | 0x2, tag),
                (0, 0x1D, 0x8 | 0x1 | 0x2, tag),
            ]
        );
        controller.sessions.close(id).unwrap();
    }

    #[test]
    fn session_actions_have_wire_names() {
        for (action, name) in [
            (SessionAction::Lock, "lock"),
            (SessionAction::CtrlAltDel, "ctrl-alt-del"),
            (SessionAction::Block, "block"),
            (SessionAction::Unblock, "unblock"),
            (SessionAction::PrivacyOn, "privacy-on"),
            (SessionAction::PrivacyOff, "privacy-off"),
            (SessionAction::Wake, "wake"),
        ] {
            let m = serde_json::to_value(Message::Action { action }).unwrap();
            assert_eq!(m, json!({"type": "action", "action": name}));
        }
    }

    fn state(ctx: &Ctx) -> Value {
        ctx.sessions.list()[0].clone()
    }

    /// Runs one session over an in-memory pipe and lets `decide` answer the
    /// host's confirmation.
    pub(super) async fn attempt(
        host: &Arc<Ctx>,
        controller: &Arc<Ctx>,
        dialed: &str,
        password: &str,
        decide: Option<Vec<Permission>>,
    ) -> u64 {
        let want = vec![Permission::ViewScreen, Permission::ControlInput];
        attempt_with(host, controller, dialed, password, decide, want).await
    }

    /// `attempt`, asking for `want`.
    pub(super) async fn attempt_with(
        host: &Arc<Ctx>,
        controller: &Arc<Ctx>,
        dialed: &str,
        password: &str,
        decide: Option<Vec<Permission>>,
        want: Vec<Permission>,
    ) -> u64 {
        attempt_remembering(
            host,
            controller,
            dialed,
            password,
            decide,
            want,
            Remember::default(),
        )
        .await
    }

    /// `attempt_with`, doing `remember` with the password.
    async fn attempt_remembering(
        host: &Arc<Ctx>,
        controller: &Arc<Ctx>,
        dialed: &str,
        password: &str,
        decide: Option<Vec<Permission>>,
        want: Vec<Permission>,
        remember: Remember,
    ) -> u64 {
        let (a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(controller, dialed, remember);
        let c = controller.clone();
        let (dialed_owned, password) = (
            dialed.to_owned(),
            zeroize::Zeroizing::new(password.to_owned()),
        );
        tokio::spawn(async move {
            // As the dialer does: a wrong or changed device key ends the
            // attempt here.
            match connect(c.clone(), id, stop, a, dialed_owned, password, want, None).await {
                Outcome::WrongDevice => give_up(&c, id, Failure::WrongDevice),
                Outcome::KeyChanged => give_up(&c, id, Failure::KeyChanged),
                _ => {}
            }
        });
        for _ in 0..200 {
            tokio::time::sleep(Duration::from_millis(20)).await;
            let open = host.access.pending();
            if let Some(q) = open.as_array().and_then(|a| a.first()) {
                let qid = q["id"].as_u64().unwrap();
                host.access.decide(qid, decide.clone()).unwrap();
                break;
            }
            let s = session(controller, id);
            if s["state"] != "connecting" && s["state"] != "confirming" {
                break;
            }
        }
        for _ in 0..200 {
            let s = controller.sessions.list();
            let s = s
                .as_array()
                .unwrap()
                .iter()
                .find(|e| e["id"] == id)
                .unwrap()
                .clone();
            if s["state"] != "connecting" && s["state"] != "confirming" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        id
    }

    pub(super) fn session(ctx: &Ctx, id: u64) -> Value {
        ctx.sessions
            .list()
            .as_array()
            .unwrap()
            .iter()
            .find(|e| e["id"] == id)
            .unwrap()
            .clone()
    }

    /// Regression: an older 1.1.x controller requesting only discontinued AI
    /// permissions (`"want": ["run-ai-task"]`) filters down to an empty `want`
    /// and must be refused with `Refusal::Denied` rather than vacuously admitted.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn legacy_ai_only_want_is_refused_cleanly() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        let (mut a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: std::net::IpAddr::V4(std::net::Ipv4Addr::LOCALHOST),
        };
        let server = tokio::spawn(serve(host.clone(), b, from));
        let (mut chs, cstatic) = noise(true).unwrap();
        let mut cbuf = vec![0u8; MAX_FRAME];
        let n = chs.write_message(&[], &mut cbuf).unwrap();
        write_frame(&mut a, &cbuf[..n]).await.unwrap();
        let f2 = read_frame(&mut a).await.unwrap();
        let n = chs.read_message(&f2, &mut cbuf).unwrap();
        let _: HostHello = serde_json::from_slice(&cbuf[..n]).unwrap();
        let raw_client = json!({
            "protocol": PROTOCOL,
            "version": "1.1.6",
            "device_key": STANDARD.encode(controller.identity.public_key()),
            "signature": sign_static(&controller.identity, &cstatic),
            "want": ["run-ai-task"],
            "requests": null,
        });
        let n = chs
            .write_message(&serde_json::to_vec(&raw_client).unwrap(), &mut cbuf)
            .unwrap();
        write_frame(&mut a, &cbuf[..n]).await.unwrap();
        let mut transport = Transport::Classical(chs.into_transport_mode().unwrap());
        let f4 = read_frame(&mut a).await.unwrap();
        let n = transport.read_message(&f4, &mut cbuf).unwrap();
        let verdict: Verdict = serde_json::from_slice(&cbuf[..n]).unwrap();
        assert!(!verdict.accepted);
        assert_eq!(verdict.reason, Some(Refusal::Denied));
        drop(a);
        let _ = server.await;
    }

    // Multithreaded: the test waits for media with a blocking pop, which
    // must not stop the session tasks.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_right_password_and_a_confirmation_connect() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let id = attempt(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(vec![Permission::ViewScreen]),
        )
        .await;
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        assert_eq!(s["peer_version"], "1.0.0");
        assert_eq!(s["peer_source"], SOURCE_URL);
        assert_eq!(state(&host)["state"], "connected");
        // Video flows: the stream description, then whole frames: the screen
        // through H.264 where this machine can capture, else the test pattern.
        let (queue, _) = controller.sessions.media(id).unwrap();
        // The host's codec offer, whether input is paused, its stats and
        // pointer may come first: they go ahead of the video.
        let start = loop {
            let p = queue.pop(Duration::from_secs(5)).unwrap();
            if p[0] == media::packet::VIDEO_START {
                break p;
            }
            assert_ne!(
                p[0],
                media::packet::FRAME,
                "a frame before the stream's description"
            );
        };
        let v: media::VideoStart = serde_json::from_slice(&start[1..]).unwrap();
        // The host's QoS stats and pointer arrive between frames; the test
        // wants frames.
        let mut stats = 0;
        let frame = loop {
            let p = queue.pop(Duration::from_secs(5)).unwrap();
            if p[0] == media::packet::STATS {
                stats += 1;
                continue;
            }
            if matches!(
                p[0],
                media::packet::CURSOR | media::packet::DISPLAYS | media::packet::INPUT
            ) {
                continue;
            }
            break p;
        };
        assert_eq!(frame[0], media::packet::FRAME);
        // Within two seconds a stats report (delay, frame rate, bitrate) arrives.
        let until = Instant::now() + Duration::from_secs(3);
        while stats == 0 && Instant::now() < until {
            if let Ok(p) = queue.pop(Duration::from_millis(200)) {
                stats += (p[0] == media::packet::STATS) as usize;
            }
        }
        assert!(stats > 0, "no QoS stats from the host");
        match v.codec.as_str() {
            "raw-rgba" => assert_eq!(frame.len(), 1 + 1 + 8 + 320 * 180 * 4),
            "h264" | "hevc" | "vp9" | "vp9-sw" | "av1" | "vp8" => assert_eq!(
                frame[1] & media::KEY_FRAME,
                media::KEY_FRAME,
                "a stream starts with a key frame"
            ),
            other => panic!("unexpected codec {other}"),
        }
        // The host now trusts the controller; the controller pinned the host.
        assert_eq!(host.access.trusted().len(), 1);
        assert!(controller.access.known_host(&dialed).is_some());
        // Closing from the controller ends both sides.
        controller.sessions.close(id).unwrap();
        let until = Instant::now() + Duration::from_secs(5);
        while (session(&controller, id)["state"] != "closed" || state(&host)["state"] != "closed")
            && Instant::now() < until
        {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&controller, id)["state"], "closed");
        assert_eq!(state(&host)["state"], "closed");
    }

    #[tokio::test]
    async fn refusals_are_named() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let id = attempt(&host, &controller, &dialed, "wrong", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "password"})
        );
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "denied"})
        );
        let id = attempt(&host, &controller, "100000002", "k7mq2xpa", None).await;
        assert_eq!(session(&controller, id)["failure"], "wrong-device");
    }

    /// A password is kept only after a login the host accepts, and a kept
    /// one the host refuses (it changed) is forgotten.
    #[tokio::test]
    async fn saved_passwords_are_kept_on_success_and_forgotten_when_refused() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::ViewScreen];
        let save = Remember {
            save: true,
            saved: false,
        };
        // A refused password is not kept.
        let id = attempt_remembering(
            &host,
            &controller,
            &dialed,
            "wrong-one",
            None,
            want.clone(),
            save,
        )
        .await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "password"})
        );
        assert!(controller.access.saved_password(&dialed).is_none());
        // An accepted one is.
        let id = attempt_remembering(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want.clone(),
            save,
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        assert_eq!(
            controller.access.saved_password(&dialed).unwrap().as_str(),
            "k7mq2xpa"
        );
        // The host's password changes: the kept one is refused and forgotten.
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("n3wpassw", &host.identity.public_key())
            .unwrap();
        let used = Remember {
            save: false,
            saved: true,
        };
        let id =
            attempt_remembering(&host, &controller, &dialed, "k7mq2xpa", None, want, used).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "password"})
        );
        assert!(controller.access.saved_password(&dialed).is_none());
    }

    #[tokio::test]
    async fn a_dropped_session_resumes_without_a_new_login() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        let (a, b) = tokio::io::duplex(1 << 16);
        let host_side = tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let first = tokio::spawn(connect(
            controller.clone(),
            id,
            stop.clone(),
            a,
            dialed.clone(),
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            vec![Permission::ViewScreen],
            None,
        ));
        let until = |want: &'static str| {
            let controller = controller.clone();
            async move {
                for _ in 0..200 {
                    if session(&controller, id)["state"] == want {
                        return;
                    }
                    tokio::time::sleep(Duration::from_millis(20)).await;
                }
                panic!("never {want}: {}", session(&controller, id));
            }
        };
        for _ in 0..200 {
            if let Some(q) = host
                .access
                .pending()
                .as_array()
                .and_then(|a| a.first().cloned())
            {
                host.access
                    .decide(
                        q["id"].as_u64().unwrap(),
                        Some(vec![Permission::ViewScreen]),
                    )
                    .unwrap();
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        until("connected").await;
        // The connection drops (the host side goes away).
        host_side.abort();
        let Outcome::Lost { token, .. } = first.await.unwrap() else {
            panic!("a dropped session should be resumable");
        };
        assert_eq!(session(&controller, id)["state"], "reconnecting");
        // A new connection resumes: no password check, no confirmation.
        let (a, b) = tokio::io::duplex(1 << 16);
        tokio::spawn(serve(host.clone(), b, from));
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            zeroize::Zeroizing::new("not the password".into()),
            vec![Permission::ViewScreen],
            Some(token),
        ));
        until("connected").await;
        assert_eq!(session(&controller, id)["granted"], json!(["view-screen"]));
        assert_eq!(host.access.pending(), json!([]));
    }

    /// A host that has not noticed its connection drop ends that session as
    /// the controller resumes it, instead of keeping it (with its capture and
    /// hardware encoder) until its idle limit: one host session is left
    /// connected (regression: the resumed stream fell to the software
    /// encoder).
    #[tokio::test]
    async fn a_resumed_session_ends_the_one_it_replaces() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        // The host's connected sessions, by id.
        let connected_hosts = |ctx: &Ctx| -> Vec<u64> {
            ctx.sessions
                .list()
                .as_array()
                .unwrap()
                .iter()
                .filter(|e| e["role"] == "host" && e["state"] == "connected")
                .filter_map(|e| e["id"].as_u64())
                .collect()
        };
        let (a, b) = tokio::io::duplex(1 << 16);
        let line = Stall(Arc::new(Mutex::new(Some(b))));
        tokio::spawn(serve(host.clone(), line.clone(), from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        // Nothing asked for beyond the login: no capture in the test.
        let first = tokio::spawn(connect(
            controller.clone(),
            id,
            stop.clone(),
            a,
            dialed.clone(),
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            Vec::new(),
            None,
        ));
        for _ in 0..200 {
            if session(&controller, id)["state"] == "connected" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        let old = connected_hosts(&host);
        assert_eq!(old.len(), 1);
        // The network drops: the controller sees it, the host does not.
        line.cut();
        let Outcome::Lost { token, .. } = first.await.unwrap() else {
            panic!("a dropped session should be resumable");
        };
        assert_eq!(connected_hosts(&host), old, "the host has not noticed");
        let (a, b) = tokio::io::duplex(1 << 16);
        tokio::spawn(serve(host.clone(), b, from));
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            zeroize::Zeroizing::new("not the password".into()),
            Vec::new(),
            Some(token),
        ));
        for _ in 0..200 {
            let now = connected_hosts(&host);
            if session(&controller, id)["state"] == "connected" && now.len() == 1 && now != old {
                return;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        panic!(
            "host sessions connected after the resume: {:?} (before: {old:?})",
            connected_hosts(&host)
        );
    }

    /// Waits for the next media packet of `kind`, skipping the others.
    fn next_packet(queue: &media::Queue, kind: u8, what: &str) -> Value {
        let until = Instant::now() + Duration::from_secs(8);
        while Instant::now() < until {
            if let Ok(p) = queue.pop(Duration::from_millis(200))
                && p[0] == kind
            {
                return serde_json::from_slice(&p[1..]).unwrap_or(Value::Null);
            }
        }
        panic!("no {what} from the host");
    }

    // Multithreaded: the test waits for media with a blocking pop.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_viewer_s_choices_reach_the_host_and_survive_a_resume() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.3".parse().unwrap(),
        };
        let (a, b) = tokio::io::duplex(1 << 20);
        let host_side = tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let first = tokio::spawn(connect(
            controller.clone(),
            id,
            stop.clone(),
            a,
            dialed.clone(),
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            vec![Permission::ViewScreen],
            None,
        ));
        for _ in 0..200 {
            if let Some(q) = host
                .access
                .pending()
                .as_array()
                .and_then(|a| a.first().cloned())
            {
                let id = q["id"].as_u64().unwrap();
                host.access
                    .decide(id, Some(vec![Permission::ViewScreen]))
                    .unwrap();
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        let (queue, control) = controller.sessions.media(id).unwrap();
        // The host offers what it can send: the software codecs at least.
        let offer = next_packet(&queue, media::packet::CODECS, "codec offer");
        let codecs: Vec<String> = serde_json::from_value(offer["codecs"].clone()).unwrap();
        assert!(codecs.iter().any(|c| c == "vp9-sw"), "{codecs:?}");
        // A frame-rate cap of 5 shows in the host's stats (it starts at 15).
        control
            .try_send(json!({"type": "quality", "preset": "balanced", "fps": 5, "i444": false}))
            .unwrap();
        let capped = |queue: &media::Queue| {
            let until = Instant::now() + Duration::from_secs(8);
            while Instant::now() < until {
                let stats = next_packet(queue, media::packet::STATS, "stats");
                if stats["fps"] == 5 {
                    return true;
                }
            }
            false
        };
        assert!(capped(&queue), "the cap never reached the host");
        // Choosing a codec restarts the video in it (the test pattern where
        // this machine cannot capture). A description of the old stream sent
        // just before may still come first: it keeps its place among the
        // video's chunks (session::Out).
        control
            .try_send(json!({"type": "codec", "codec": "vp8"}))
            .unwrap();
        let until = Instant::now() + Duration::from_secs(8);
        loop {
            let start = next_packet(&queue, media::packet::VIDEO_START, "restarted video");
            if matches!(start["codec"].as_str(), Some("vp8" | "raw-rgba")) {
                break;
            }
            assert!(
                Instant::now() < until,
                "the video never restarted in vp8: {start}"
            );
        }
        // The hardware codec off: the controller names software codecs
        // only, and the host offers no other.
        control
            .try_send(json!({"type": "hardware", "on": false}))
            .unwrap();
        let soft = ["vp9-sw", "av1", "vp8", crate::kvm::RAW];
        let until = Instant::now() + Duration::from_secs(8);
        loop {
            let offer = next_packet(&queue, media::packet::CODECS, "software offer");
            let codecs: Vec<String> = serde_json::from_value(offer["codecs"].clone()).unwrap();
            if codecs.iter().all(|c| soft.contains(&c.as_str())) {
                assert!(codecs.iter().any(|c| c == "vp8"), "{codecs:?}");
                break;
            }
            assert!(Instant::now() < until, "still offered: {codecs:?}");
        }
        // The connection drops and resumes: the host gets the choices again
        // before the video starts.
        host_side.abort();
        let Outcome::Lost { token, .. } = first.await.unwrap() else {
            panic!("a dropped session should be resumable");
        };
        while queue.pop(Duration::from_millis(50)).is_ok() {}
        let (a, b) = tokio::io::duplex(1 << 20);
        tokio::spawn(serve(host.clone(), b, from));
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            zeroize::Zeroizing::new("not the password".into()),
            vec![Permission::ViewScreen],
            Some(token),
        ));
        let start = next_packet(&queue, media::packet::VIDEO_START, "resumed video");
        assert!(
            matches!(start["codec"].as_str(), Some("vp8" | "raw-rgba")),
            "{start}"
        );
        assert!(capped(&queue), "a resumed session lost the viewer's cap");
    }

    /// Regression: the host's wait for the controller's codecs stayed ready
    /// once it had fired, and ran again whenever a recovery step dropped the
    /// video before opening it again: the host opened the primary display
    /// as for a controller that names no codecs (H.264 on Windows; on a Mac
    /// none, the "no codec" placeholder for good). A recovery opens the
    /// video again in the controller's codec.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_recovery_keeps_the_controller_s_codec() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.3".parse().unwrap(),
        };
        let (a, b) = tokio::io::duplex(1 << 20);
        tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop.clone(),
            a,
            dialed,
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            vec![Permission::ViewScreen],
            None,
        ));
        for _ in 0..200 {
            if let Some(q) = host
                .access
                .pending()
                .as_array()
                .and_then(|a| a.first().cloned())
            {
                let id = q["id"].as_u64().unwrap();
                host.access
                    .decide(id, Some(vec![Permission::ViewScreen]))
                    .unwrap();
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        let (queue, control) = controller.sessions.media(id).unwrap();
        // The controller decodes VP8 alone, which every host encodes (said
        // once the video runs: what a GUI sends before its session runs is
        // dropped).
        next_packet(&queue, media::packet::VIDEO_START, "video");
        control
            .try_send(json!({"type": "codecs", "decode": ["vp8"], "i444": []}))
            .unwrap();
        let until = Instant::now() + Duration::from_secs(8);
        loop {
            let start = next_packet(&queue, media::packet::VIDEO_START, "video in vp8");
            if start["codec"] == "vp8" {
                break;
            }
            // A machine that cannot capture shows the placeholder, which
            // takes no recovery step.
            if start["placeholder"].is_string() && start["placeholder"] != "no-codec" {
                stop.notify_one();
                return;
            }
            assert!(
                Instant::now() < until,
                "the video never started in vp8: {start}"
            );
        }
        // The viewer says it shows nothing: two recovery steps, opening the
        // video again at once and then after a pause.
        let until = Instant::now() + STEP_GRACE * 2 + REOPEN_PAUSE;
        let mut said: Option<Instant> = None;
        let mut reopened = 0;
        while reopened < 2 && Instant::now() < until {
            if said.is_none_or(|t| t.elapsed() >= Duration::from_millis(500)) {
                control
                    .try_send(json!({"type": "no-picture", "for_ms": 60_000, "why": "waiting"}))
                    .unwrap();
                said = Some(Instant::now());
            }
            let Ok(p) = queue.pop(Duration::from_millis(100)) else {
                continue;
            };
            if p[0] == media::packet::VIDEO_START {
                let start: Value = serde_json::from_slice(&p[1..]).unwrap();
                assert_eq!(
                    start["codec"], "vp8",
                    "a recovery left the controller's codec: {start}"
                );
                reopened += 1;
            }
        }
        assert_eq!(reopened, 2, "recovery steps");
        stop.notify_one();
    }

    /// A small xorshift generator: the fuzz rounds are random but repeatable.
    fn rng(seed: u64) -> impl FnMut() -> u64 {
        let mut s = seed;
        move || {
            s ^= s << 13;
            s ^= s >> 7;
            s ^= s << 17;
            s
        }
    }

    /// Writes 1–3 random frames, with a well-formed length prefix or none.
    async fn garbage(
        w: &mut (impl AsyncWrite + Unpin),
        next: &mut impl FnMut() -> u64,
        prefixed: bool,
    ) {
        for _ in 0..next() % 3 + 1 {
            let len = (next() % 700) as usize;
            let bytes: Vec<u8> = (0..len).map(|_| next() as u8).collect();
            if prefixed {
                let _ = w.write_u16(len as u16).await;
            }
            let _ = w.write_all(&bytes).await;
        }
    }

    #[tokio::test]
    async fn garbage_never_panics_and_always_ends_the_host_side() {
        let host = device("1.0.0");
        let from = Source {
            network: 1,
            ip: "10.126.126.9".parse().unwrap(),
        };
        let mut next = rng(0x9e37_79b9_7f4a_7c15);
        for round in 0..400 {
            let (mut a, b) = tokio::io::duplex(1 << 16);
            let served = tokio::spawn(serve(host.clone(), b, from));
            if round % 3 == 2 {
                // A real first message, then garbage where frame 3 belongs.
                let (mut hs, _) = noise(true).unwrap();
                let mut buf = vec![0u8; MAX_FRAME];
                let n = hs.write_message(&[], &mut buf).unwrap();
                write_frame(&mut a, &buf[..n]).await.unwrap();
                let _ = read_frame(&mut a).await;
            }
            garbage(&mut a, &mut next, round % 2 == 0).await;
            drop(a);
            tokio::time::timeout(Duration::from_secs(5), served)
                .await
                .expect("the host gives up on garbage")
                .expect("no panic");
        }
        assert!(host.access.pending().as_array().unwrap().is_empty());
        let sessions = host.sessions.list();
        assert!(
            sessions
                .as_array()
                .unwrap()
                .iter()
                .all(|s| s["state"] == "failed" || s["state"] == "closed"),
            "{sessions}"
        );
    }

    #[tokio::test]
    async fn garbage_never_panics_the_controller() {
        let controller = device("1.0.0");
        let mut next = rng(0x2545_f491_4f6c_dd1d);
        for round in 0..200 {
            let (a, mut b) = tokio::io::duplex(1 << 16);
            let (id, stop) = begin(&controller, "100000002", Remember::default());
            let dialing = tokio::spawn(connect(
                controller.clone(),
                id,
                stop,
                a,
                "100000002".into(),
                zeroize::Zeroizing::new("k7mq2xpa".into()),
                vec![Permission::ViewScreen],
                None,
            ));
            let _ = read_frame(&mut b).await;
            garbage(&mut b, &mut next, round % 2 == 0).await;
            drop(b);
            let outcome = tokio::time::timeout(Duration::from_secs(5), dialing)
                .await
                .expect("the controller gives up on garbage")
                .expect("no panic");
            assert!(
                !matches!(outcome, Outcome::Lost { .. }),
                "nothing to resume"
            );
        }
    }

    #[tokio::test]
    async fn a_changed_host_key_is_refused() {
        let host = device("1.0.0");
        let controller = device("1.0.0");
        let dialed = host.identity.device_id();
        controller
            .access
            .pin_host(
                &dialed,
                "c29tZW9uZSBlbHNl",
                &About::default(),
                "",
                &[],
                None,
                None,
            )
            .unwrap();
        let id = attempt(&host, &controller, &dialed, "x", None).await;
        assert_eq!(session(&controller, id)["failure"], "key-changed");
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn revoking_a_device_ends_its_sessions_and_its_resumes() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Clipboard];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want,
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        let key = STANDARD.encode(controller.identity.public_key());
        assert!(host.access.trusted().contains_key(&key));
        untrust(&host, &key).unwrap();
        assert!(!host.access.trusted().contains_key(&key));
        // The host's side ends at once; the controller cannot resume it.
        for _ in 0..100 {
            if state(&host)["state"] == "closed" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(state(&host)["state"], "closed");
        tokio::time::sleep(Duration::from_millis(300)).await;
        let s = session(&controller, id);
        assert_ne!(s["state"], "connected", "{s}");
        assert!(untrust(&host, &key).is_err(), "already revoked");
    }

    /// Waits until a fake clipboard holds `want`.
    async fn board_holds(board: &crate::clipboard::fake::Board, want: &str) -> bool {
        board_has(board, &crate::clipboard::Item::Text(want.into())).await
    }

    /// Waits until a fake clipboard holds `want`.
    async fn board_has(
        board: &crate::clipboard::fake::Board,
        want: &crate::clipboard::Item,
    ) -> bool {
        for _ in 0..150 {
            if board.lock().unwrap().as_ref() == Some(want) {
                return true;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        false
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_clipboard_is_shared_both_ways_only_with_its_permission() {
        let (host_board, controller_board) = (
            Arc::new(std::sync::Mutex::new(Some(crate::clipboard::Item::Text(
                "on the host before".to_string(),
            )))),
            Arc::new(std::sync::Mutex::new(None)),
        );
        let host = device_full(host_board.clone(), "1.0.0");
        let controller = device_full(controller_board.clone(), "1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Clipboard];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want,
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        // What was on a clipboard before the session is not offered.
        tokio::time::sleep(Duration::from_millis(700)).await;
        assert_eq!(*controller_board.lock().unwrap(), None);
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(
            "copied on the controller".into(),
        ));
        assert!(board_holds(&host_board, "copied on the controller").await);
        *host_board.lock().unwrap() =
            Some(crate::clipboard::Item::Text("copied on the host".into()));
        assert!(board_holds(&controller_board, "copied on the host").await);
        // An image crosses as PNG.
        let image = crate::clipboard::Item::Image(crate::clipboard::Image {
            width: 32,
            height: 16,
            rgba: (0..32 * 16 * 4).map(|i| i as u8).collect(),
        });
        *controller_board.lock().unwrap() = Some(image.clone());
        assert!(board_has(&host_board, &image).await);
        controller.sessions.close(id).unwrap();

        // Without the permission nothing crosses (a second controller).
        let other_board: crate::clipboard::fake::Board = Arc::default();
        let other = device_full(other_board.clone(), "1.0.2");
        let want = vec![Permission::ViewScreen];
        let id = attempt_with(&host, &other, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
        assert_eq!(session(&other, id)["state"], "connected");
        *other_board.lock().unwrap() = Some(crate::clipboard::Item::Text("private".into()));
        assert!(!board_holds(&host_board, "private").await);
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_clipboard_follows_the_tab_in_front_and_the_viewer_s_switch() {
        use crate::clipboard::Item;
        let text = |t: &str| Some(Item::Text(t.into()));
        let (host_board, controller_board): (
            crate::clipboard::fake::Board,
            crate::clipboard::fake::Board,
        ) = (Arc::default(), Arc::default());
        let host = device_full(host_board.clone(), "1.0.0");
        let controller = device_full(controller_board.clone(), "1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Clipboard];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want,
        )
        .await;
        let (queue, control) = controller.sessions.media(id).unwrap();
        let send = |share: bool, front: bool| {
            control
                .try_send(json!({"type": "clipboard-use", "share": share, "front": front}))
                .unwrap();
        };
        // Behind: nothing crosses either way; the copy waits.
        send(true, false);
        tokio::time::sleep(Duration::from_millis(700)).await;
        *controller_board.lock().unwrap() = text("copied while behind");
        *host_board.lock().unwrap() = text("the host's while behind");
        assert!(!board_holds(&controller_board, "the host's while behind").await);
        assert!(!board_holds(&host_board, "copied while behind").await);
        // In front: the waiting copy goes, and the host's copies come again.
        send(true, true);
        assert!(board_holds(&host_board, "copied while behind").await);
        *host_board.lock().unwrap() = text("the host's in front");
        assert!(board_holds(&controller_board, "the host's in front").await);
        // Not shared: nothing crosses, and what was copied meanwhile is not
        // sent once it is shared again; later copies are.
        send(false, true);
        tokio::time::sleep(Duration::from_millis(700)).await;
        *controller_board.lock().unwrap() = text("copied while off");
        *host_board.lock().unwrap() = text("the host's while off");
        assert!(!board_holds(&controller_board, "the host's while off").await);
        send(true, true);
        assert!(!board_holds(&host_board, "copied while off").await);
        *controller_board.lock().unwrap() = text("copied again");
        assert!(board_holds(&host_board, "copied again").await);
        // The local message never reached the host: the session is up.
        assert_eq!(session(&controller, id)["state"], "connected");
        // The history holds what crossed, by side, in order.
        let mut history = Vec::new();
        while let Ok(p) = queue.pop(Duration::from_millis(100)) {
            if p.first() == Some(&media::packet::CLIPBOARD) {
                let v: Value = serde_json::from_slice(&p[1..]).unwrap();
                assert!(v["at"].as_u64().unwrap() > 0, "{v}");
                history.push((
                    v["from"].as_str().unwrap().to_owned(),
                    v["text"].as_str().unwrap().to_owned(),
                ));
            }
        }
        let want: Vec<(String, String)> = [
            ("controller", "copied while behind"),
            ("host", "the host's in front"),
            ("controller", "copied again"),
        ]
        .iter()
        .map(|(a, b)| (a.to_string(), b.to_string()))
        .collect();
        assert_eq!(history, want);
    }

    #[test]
    fn a_reader_that_is_not_reading_keeps_a_few_clipboard_packets() {
        let q = media::Queue::default();
        for i in 0..20u8 {
            q.push(vec![media::packet::CLIPBOARD, i]);
        }
        let mut kept = Vec::new();
        while let Ok(p) = q.pop(Duration::from_millis(10)) {
            kept.push(p[1]);
        }
        assert_eq!(kept, (12..20).collect::<Vec<u8>>(), "the newest stay");
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_host_serves_a_few_sessions_at_once_and_refuses_more_as_busy() {
        let host = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Clipboard];
        let mut controllers = Vec::new();
        for _ in 0..MAX_HOST_SESSIONS {
            let c = device("1.0.1");
            let id = attempt_with(
                &host,
                &c,
                &dialed,
                "k7mq2xpa",
                Some(want.clone()),
                want.clone(),
            )
            .await;
            assert_eq!(session(&c, id)["state"], "connected");
            controllers.push(c);
        }
        let extra = device("1.0.1");
        let id = attempt_with(&host, &extra, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
        assert_eq!(session(&extra, id)["failure"], json!({"refused": "busy"}));
    }

    #[test]
    fn long_messages_go_in_parts_and_come_back_whole() {
        for len in [MAX_PLAINTEXT + 1, 3 * MAX_PLAINTEXT + 17, 1 << 20] {
            let msg: Vec<u8> = (0..len).map(|i| (i % 251) as u8).collect();
            let parts = split(&msg).unwrap();
            assert!(parts.iter().all(|p| p.len() <= MAX_PLAINTEXT));
            let mut back = Parts::default();
            let mut whole = None;
            for p in &parts {
                whole = back.push(p).unwrap();
            }
            assert_eq!(whole.unwrap(), msg);
        }
        assert!(split(&vec![0; MAX_MESSAGE + 1]).is_none());
        let parts = split(&vec![7; 3 * MAX_PLAINTEXT]).unwrap();
        assert!(Parts::default().push(&parts[1]).is_err(), "out of order");
        assert!(Parts::default().push(&[PART_TAG, 0]).is_err(), "malformed");
        assert!(
            Parts::default().push(&[PART_TAG, 0, 2, 0, 1]).is_err(),
            "index past the count"
        );
    }

    /// Regression: a message longer than one frame (a long copied text) used
    /// to fail its encryption and end the session.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_long_clipboard_text_crosses_in_parts() {
        let (host_board, controller_board): (
            crate::clipboard::fake::Board,
            crate::clipboard::fake::Board,
        ) = (Arc::default(), Arc::default());
        let host = device_full(host_board.clone(), "1.0.0");
        let controller = device_full(controller_board.clone(), "1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Clipboard];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want,
        )
        .await;
        let long: String = "kyokai ".repeat(30_000);
        // Sharing starts after the session does, and what was copied before
        // stays put: a short text arriving first shows it is live (a fixed
        // wait raced a busy machine).
        let mut live = false;
        for n in 0..20 {
            let marker = format!("ready {n}");
            *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(marker.clone()));
            if board_holds(&host_board, &marker).await {
                live = true;
                break;
            }
        }
        assert!(live, "clipboard sharing never started");
        // Escaping control characters can take a legal UTF-8 copy past MAX_MESSAGE.
        // The next ordinary copy must still get through on this session.
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(
            "\u{1}".repeat(crate::clipboard::MAX_TEXT),
        ));
        tokio::time::sleep(Duration::from_millis(700)).await;
        assert_eq!(
            session(&controller, id)["state"],
            "connected",
            "JSON expansion ended the session"
        );
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(long.clone()));
        assert!(
            board_holds(&host_board, &long).await,
            "the long text arrived"
        );
        assert_eq!(
            session(&controller, id)["state"],
            "connected",
            "the session goes on"
        );
    }

    /// Waits for the named control message from a synthetic desktop, ignoring unrelated updates.
    async fn clipboard_peer_message(
        peer: &mut Channel<tokio::io::DuplexStream>,
        kind: &str,
    ) -> Value {
        tokio::time::timeout(Duration::from_secs(5), async {
            loop {
                let m: Value = peer.recv().await.unwrap();
                if m["type"] == kind {
                    break m;
                }
            }
        })
        .await
        .unwrap_or_else(|_| panic!("clipboard transfer blocked {kind}"))
    }

    /// A delayed image must neither stall control traffic nor replace a later text.
    #[test]
    fn clipboard_decode_does_not_block_session_or_overwrite_new_text() {
        use crate::clipboard::{Image, fake};
        tokio::runtime::Builder::new_current_thread()
            .max_blocking_threads(1)
            .enable_all()
            .build().unwrap().block_on(async {
                let (end, mut peer) = raw_channels();
                let (_tx, rx) = mpsc::channel(4);
                let queue: Arc<media::Queue> = Arc::default();
                let side = Side::controller(queue.clone(), Arc::new(tokio::sync::Mutex::new(rx)),
                    Arc::default(), Arc::default(), Peer::default(), Arc::default());
                let board: fake::Board = Arc::default();
                let clip = Shared { board: Box::new(fake::Fake(board.clone())), text: true, files: false };
                let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
                clipboard_peer_message(&mut peer, "codecs").await;
                let (release, gate) = std::sync::mpsc::channel::<()>();
                let (started, busy) = tokio::sync::oneshot::channel();
                let held = tokio::task::spawn_blocking(move || {
                    let _ = started.send(());
                    let _ = gate.recv();
                });
                busy.await.unwrap();
                let png = crate::clipboard::to_png(&Image { width: 2, height: 2, rgba: vec![75; 16] }).unwrap();
                for _ in 0..3 {
                    peer.send(&Message::ClipboardImage { png: png.clone() }).await.unwrap();
                }
                peer.send(&Message::Clipboard { text: "after image".into() }).await.unwrap();
                peer.send(&Message::Ping).await.unwrap();
                clipboard_peer_message(&mut peer, "pong").await;
                assert!(board_holds(&board, "after image").await);
                drop(release);
                held.await.unwrap();
                tokio::task::spawn_blocking(|| ()).await.unwrap();
                peer.send(&Message::Ping).await.unwrap();
                clipboard_peer_message(&mut peer, "pong").await;
                assert!(board_holds(&board, "after image").await);
                while let Ok(p) = queue.pop(Duration::ZERO) {
                    if p.first() == Some(&media::packet::CLIPBOARD) {
                        let item: Value = serde_json::from_slice(&p[1..]).unwrap();
                        assert!(item["png"].is_null(), "retired image reached history");
                    }
                }
                peer.send(&Message::ClipboardImage { png }).await.unwrap();
                tokio::time::timeout(Duration::from_secs(5), async {
                    loop {
                        if matches!(board.lock().unwrap().as_ref(), Some(crate::clipboard::Item::Image(img)) if img.width == 2 && img.height == 2) {break;}
                        tokio::time::sleep(Duration::from_millis(10)).await;
                    }
                }).await.expect("next image should be delivered");
                task.abort();
            });
    }

    /// A focus change between the first and last parts retires just that copy.
    #[tokio::test]
    async fn clipboard_document_crossing_focus_is_not_replayed() {
        let (end, mut peer) = raw_channels();
        let (tx, rx) = mpsc::channel(4);
        let choices: Arc<Mutex<Choices>> = Arc::default();
        let queue: Arc<media::Queue> = Arc::default();
        let side = Side::controller(
            queue.clone(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            choices.clone(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let board: crate::clipboard::fake::Board = Arc::default();
        let clip = Shared {
            board: Box::new(crate::clipboard::fake::Fake(board.clone())),
            text: true,
            files: false,
        };
        let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
        clipboard_peer_message(&mut peer, "codecs").await;
        let parts = plaintexts(&Message::Clipboard {
            text: "z".repeat(MAX_PLAINTEXT),
        })
        .unwrap();
        assert_eq!(parts.len(), 2);
        seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &parts[0])
            .await
            .unwrap();
        peer.send(&Message::Ping).await.unwrap();
        clipboard_peer_message(&mut peer, "pong").await;
        for front in [false, true] {
            tx.send(json!({"type":"clipboard-use", "share":true, "front":front}))
                .await
                .unwrap();
            tokio::time::timeout(Duration::from_secs(3), async {
                while choices.lock().unwrap().clipboard.front != front {
                    tokio::task::yield_now().await;
                }
            })
            .await
            .unwrap();
        }
        seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &parts[1])
            .await
            .unwrap();
        peer.send(&Message::Clipboard {
            text: "fresh".into(),
        })
        .await
        .unwrap();
        assert!(board_holds(&board, "fresh").await);
        let mut count = 0;
        while let Ok(p) = queue.pop(Duration::ZERO) {
            if p.first() == Some(&media::packet::CLIPBOARD) {
                let item: Value = serde_json::from_slice(&p[1..]).unwrap();
                assert!(
                    item["text"] == "fresh",
                    "copy from previous foreground interval"
                );
                count += 1;
            }
        }
        assert_eq!(count, 1);
        task.abort();
    }

    /// Moving away from the viewer cancels the outstanding incoming file offer.
    #[tokio::test]
    async fn clipboard_focus_loss_stops_incoming_file() {
        let (end, mut peer) = raw_channels();
        let (tx, rx) = mpsc::channel(4);
        let choices: Arc<Mutex<Choices>> = Arc::default();
        let side = Side::controller(
            Arc::default(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            choices.clone(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let board: crate::clipboard::fake::Board = Arc::default();
        let clip = Shared {
            board: Box::new(crate::clipboard::fake::Fake(board.clone())),
            text: false,
            files: true,
        };
        let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
        clipboard_peer_message(&mut peer, "codecs").await;
        peer.send(&Message::ClipboardFiles {
            id: 7,
            files: vec![crate::files::Entry {
                path: "test.txt".into(),
                size: 4,
                dir: false,
            }],
        })
        .await
        .unwrap();
        assert_eq!(
            clipboard_peer_message(&mut peer, "files-get").await["id"],
            7
        );
        tx.send(json!({"type":"clipboard-use", "share":true, "front":false}))
            .await
            .unwrap();
        assert_eq!(
            clipboard_peer_message(&mut peer, "files-stop").await["id"],
            7
        );
        let mut piece = vec![crate::files::TAG];
        piece.extend_from_slice(&7u64.to_be_bytes());
        piece.extend_from_slice(b"late");
        seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
            .await
            .unwrap();
        peer.send(&Message::Ping).await.unwrap();
        clipboard_peer_message(&mut peer, "pong").await;
        assert!(board.lock().unwrap().is_none());
        task.abort();
    }

    /// A queued PNG must not cross after the controller disables sharing during encoding.
    #[test]
    fn disabling_sharing_retires_pending_png() {
        use crate::clipboard::{Image, Item, fake};
        tokio::runtime::Builder::new_current_thread()
            .max_blocking_threads(1)
            .enable_all()
            .build().unwrap().block_on(async {
                let (end, mut peer) = raw_channels();
                let (tx, rx) = mpsc::channel(4);
                let choices: Arc<Mutex<Choices>> = Arc::default();
                let side = Side::controller(Arc::default(), Arc::new(tokio::sync::Mutex::new(rx)),
                    choices.clone(), Arc::default(), Peer::default(), Arc::default());
                let board: fake::Board = Arc::default();
                let clip = Shared { board: Box::new(fake::Fake(board.clone())), text: true, files: false };
                let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
                let wait_for = |kind: &'static str, mut peer: Channel<tokio::io::DuplexStream>| async move {
                    loop {
                        let m: Value = peer.recv().await.unwrap();
                        if m["type"] == kind { return peer; }
                    }
                };
                peer = tokio::time::timeout(Duration::from_secs(10), wait_for("codecs", peer)).await.unwrap();
                // Hold the only blocking worker until the image is overtaken by the next copy.
                let (release, gate) = std::sync::mpsc::channel::<()>();
                let held = tokio::task::spawn_blocking(move || gate.recv());
                tokio::time::sleep(Duration::from_millis(400)).await;
                *board.lock().unwrap() = Some(Item::Image(Image { width: 2, height: 2, rgba: vec![31; 16] }));
                tokio::time::sleep(Duration::from_millis(500)).await;
                *board.lock().unwrap() = Some(Item::Text("newer".into()));
                peer = tokio::time::timeout(Duration::from_secs(5), wait_for("clipboard", peer)).await.unwrap();
                tx.send(json!({"type":"clipboard-use", "share":false, "front":true})).await.unwrap();
                tokio::time::timeout(Duration::from_secs(2), async {
                    while choices.lock().unwrap().clipboard.share { tokio::task::yield_now().await; }
                }).await.unwrap();
                release.send(()).unwrap();
                held.await.unwrap().unwrap();
                tokio::task::spawn_blocking(|| ()).await.unwrap();
                assert!(tokio::time::timeout(Duration::from_millis(500), wait_for("clipboard-image", peer)).await.is_err(),
                    "a delayed PNG was shared after disabling the clipboard");
                task.abort();
            });
    }

    /// Waits until a fake clipboard holds files.
    async fn board_files(board: &crate::clipboard::fake::Board) -> Option<Vec<std::path::PathBuf>> {
        for _ in 0..250 {
            if let Some(crate::clipboard::Item::Files(f)) = board.lock().unwrap().clone() {
                return Some(f);
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        None
    }

    /// A folder of its own for a test's files.
    fn files_dir(name: &str) -> std::path::PathBuf {
        let d = test_dir().join(name);
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn files_cross_both_ways_only_with_their_own_permission() {
        let (host_board, controller_board): (
            crate::clipboard::fake::Board,
            crate::clipboard::fake::Board,
        ) = (Arc::default(), Arc::default());
        let host = device_full(host_board.clone(), "1.0.0");
        let controller = device_full(controller_board.clone(), "1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let want = vec![Permission::Files];
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want,
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        tokio::time::sleep(Duration::from_millis(600)).await;
        // A folder and a file copied on the controller paste on the host.
        let src = files_dir("controller-copy");
        std::fs::create_dir_all(src.join("photos/empty")).unwrap();
        let big: Vec<u8> = (0..300_000u32).map(|i| (i % 253) as u8).collect();
        std::fs::write(src.join("photos/big.bin"), &big).unwrap();
        std::fs::write(src.join("notes.txt"), b"hello").unwrap();
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![
            src.join("photos"),
            src.join("notes.txt"),
        ]));
        let got = board_files(&host_board).await.expect("the files arrived");
        assert_eq!(got.len(), 2);
        assert!(
            got.iter().all(|p| !p.starts_with(&src)),
            "copies, not the originals"
        );
        assert_eq!(std::fs::read(got[0].join("big.bin")).unwrap(), big);
        assert!(got[0].join("empty").is_dir());
        assert_eq!(std::fs::read(&got[1]).unwrap(), b"hello");
        let inbox = got[0].parent().unwrap().parent().unwrap().to_path_buf();
        // And the other way round.
        *controller_board.lock().unwrap() = None;
        let back = files_dir("host-copy").join("report.txt");
        std::fs::write(&back, b"from the host").unwrap();
        *host_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![back]));
        let got = board_files(&controller_board)
            .await
            .expect("files to the controller");
        assert_eq!(std::fs::read(&got[0]).unwrap(), b"from the host");
        // `files` alone shares no text.
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text("words".into()));
        assert!(!board_holds(&host_board, "words").await);
        // The received files go when the session ends.
        controller.sessions.close(id).unwrap();
        let mut gone = false;
        for _ in 0..150 {
            if !inbox.exists() {
                gone = true;
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert!(gone, "{} was left behind", inbox.display());

        // `clipboard` alone carries no files (a second controller).
        let other_board: crate::clipboard::fake::Board = Arc::default();
        let other = device_full(other_board.clone(), "1.0.2");
        let want = vec![Permission::Clipboard];
        let id = attempt_with(&host, &other, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
        assert_eq!(session(&other, id)["state"], "connected");
        *host_board.lock().unwrap() = None;
        tokio::time::sleep(Duration::from_millis(600)).await;
        let secret = files_dir("other-copy").join("secret.txt");
        std::fs::write(&secret, b"private").unwrap();
        *other_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![secret]));
        assert!(board_files(&host_board).await.is_none());
    }

    /// Two ends of an established channel in memory, without a login.
    pub(super) fn raw_channels() -> (
        Channel<tokio::io::DuplexStream>,
        Channel<tokio::io::DuplexStream>,
    ) {
        let (a, b) = tokio::io::duplex(1 << 20);
        let (mut i, _) = noise(true).unwrap();
        let (mut r, _) = noise(false).unwrap();
        let (mut msg, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
        for initiator in [true, false, true] {
            let (w, rd) = if initiator {
                (&mut i, &mut r)
            } else {
                (&mut r, &mut i)
            };
            let n = w.write_message(&[], &mut msg).unwrap();
            rd.read_message(&msg[..n], &mut out).unwrap();
        }
        let channel = |stream, hs: snow::HandshakeState| Channel {
            stream,
            noise: Transport::Classical(hs.into_transport_mode().unwrap()),
            buf: vec![0u8; MAX_FRAME],
        };
        (channel(a, i), channel(b, r))
    }

    /// A large copy must yield to input, acknowledgements and queued video, in that order.
    #[tokio::test]
    async fn clipboard_copy_yields_to_input_ack_and_video() {
        let (a, mut peer) = raw_channels();
        let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
        let text = "a".repeat(256 * 1024);
        out.clipboard(&None, &Message::Clipboard { text: text.clone() })
            .unwrap();
        let video = vec![1, 3, 5, 7];
        out.chunk(video.clone()).unwrap();
        let input = Message::Input {
            event: json!({"kind":"key", "key":"shift", "down":false}),
        };
        let ack = Message::Received {
            frame: 42,
            stream: None,
        };
        out.json(&input).unwrap();
        out.latest(&out.received, &ack).unwrap();
        let mut plain = vec![0u8; MAX_FRAME];
        for expected in [
            serde_json::to_vec(&input).unwrap(),
            serde_json::to_vec(&ack).unwrap(),
            video,
        ] {
            let frame = read_frame(&mut peer.stream).await.unwrap();
            let n = peer.noise.read_message(&frame, &mut plain).unwrap();
            assert!(
                &plain[..n] == expected.as_slice(),
                "copy preceded interactive traffic, first tag {}, bytes {n}",
                plain[0]
            );
        }
        let mut parts = Parts::default();
        loop {
            let frame = read_frame(&mut peer.stream).await.unwrap();
            let n = peer.noise.read_message(&frame, &mut plain).unwrap();
            if let Some(bytes) = parts.push(&plain[..n]).unwrap() {
                assert!(
                    matches!(serde_json::from_slice(&bytes), Ok(Message::Clipboard { text: s }) if s == text)
                );
                break;
            }
        }
    }

    /// A second copy made while a multipart image is still in flight must not break reassembly.
    #[tokio::test]
    async fn clipboard_copy_during_image_preserves_document_order() {
        let (a, mut peer) = raw_channels();
        let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
        let image = Message::ClipboardImage {
            png: "a".repeat(1536 * 1024),
        };
        let text = Message::Clipboard {
            text: "b".repeat(256 * 1024),
        };
        out.clipboard(&None, &image).unwrap();
        let mut parts = Parts::default();
        let mut plain = vec![0u8; MAX_FRAME];
        let mut received = 0;
        let mut first = true;
        while received < 2 {
            let frame = read_frame(&mut peer.stream).await.unwrap();
            let n = peer.noise.read_message(&frame, &mut plain).unwrap();
            let message = parts
                .push(&plain[..n])
                .expect("overlapping clipboard documents");
            if first {
                first = false;
                assert!(message.is_none());
                out.clipboard(&None, &text).unwrap();
            }
            if let Some(bytes) = message {
                let expected = if received == 0 { &image } else { &text };
                assert!(bytes == serde_json::to_vec(expected).unwrap());
                received += 1;
            }
        }
    }

    /// Regression: the session wrote each frame whole before it did anything
    /// else, so on a slow path input, acknowledgements and the host's word
    /// waited behind seconds of video. The writer sends what is urgent ahead
    /// of the video waiting, and queuing never waits on the network.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn urgent_messages_pass_the_video_waiting_for_a_stalled_path() {
        let (a, mut peer) = raw_channels();
        let (_, wr) = tokio::io::split(a.stream);
        let (out, _writer) = Out::start(wr, Arc::new(Mutex::new(a.noise)), a.buf);
        // More video than the path takes before the peer reads.
        const CHUNKS: usize = 30;
        for i in 0..CHUNKS {
            out.chunk(vec![i as u8; 60_000]).unwrap();
        }
        tokio::time::sleep(Duration::from_millis(200)).await;
        out.json(&Message::Ping).unwrap();
        let mut plain = vec![0u8; MAX_FRAME];
        let mut at = None;
        for i in 0..=CHUNKS {
            let frame = read_frame(&mut peer.stream).await.unwrap();
            let n = peer.noise.read_message(&frame, &mut plain).unwrap();
            if matches!(serde_json::from_slice(&plain[..n]), Ok(Message::Ping)) {
                at = Some(i);
            }
        }
        let at = at.expect("the ping arrived");
        assert!(at < CHUNKS - 5, "the ping waited behind the video: {at}");
    }

    /// How long the tests read a new stream's first frames.
    const FIRST_FRAMES: Duration = Duration::from_secs(3);

    /// Reads a raw channel for `wait` and counts the frames whose last chunk
    /// arrived. Returns: the count and the newest frame's number.
    async fn raw_frames(
        ch: &mut Channel<tokio::io::DuplexStream>,
        wait: Duration,
    ) -> (usize, Option<u32>) {
        let until = Instant::now() + wait;
        let (mut count, mut newest) = (0, None);
        let mut plain = vec![0u8; MAX_FRAME];
        while let Some(left) = until.checked_duration_since(Instant::now()) {
            let Ok(Ok(frame)) = tokio::time::timeout(left, read_frame(&mut ch.stream)).await else {
                break;
            };
            let n = ch.noise.read_message(&frame, &mut plain).unwrap();
            if let Some(no) = media::last_chunk(&plain[..n]) {
                count += 1;
                newest = Some(no);
            }
        }
        (count, newest)
    }

    /// Regression: on a slow relay the host kept writing frames into the
    /// transport, seconds of video queued ahead of the picture and of the
    /// delay probe. It sends at most IN_FLIGHT frames ahead of the
    /// controller's acknowledgements.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_host_sends_only_a_few_frames_ahead_of_the_acknowledgements() {
        let (host_end, mut peer) = raw_channels();
        let stop = Arc::new(Notify::new());
        let host = device("1.0.0");
        let side = Side::Host {
            video: true,
            sound: false,
            input: false,
            access: host.access.clone(),
            says_no_picture: true,
            compact_ctrl: false,
            path: None,
            kvm: None,
        };
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(host_end, &stopped, side, None).await });
        // No codec this host encodes: the 30 fps test pattern.
        peer.send(&Message::Codecs {
            decode: vec!["none".into()],
            i444: vec![],
        })
        .await
        .unwrap();
        // The window includes opening the video, which first waits for the
        // capture threads other tests left stopping (STOP_WAIT); without
        // acknowledgements no more than IN_FLIGHT come however long it is
        // (regression: an 800 ms window saw 2 on a macOS runner).
        let (count, newest) = raw_frames(&mut peer, FIRST_FRAMES).await;
        assert_eq!(count, IN_FLIGHT as usize, "frames without acknowledgements");
        // An acknowledgement of a frame never sent moves nothing.
        peer.send(&Message::Received {
            frame: 1000,
            stream: None,
        })
        .await
        .unwrap();
        assert_eq!(raw_frames(&mut peer, Duration::from_millis(300)).await.0, 0);
        peer.send(&Message::Received {
            frame: newest.unwrap(),
            stream: None,
        })
        .await
        .unwrap();
        let (count, _) = raw_frames(&mut peer, Duration::from_secs(2)).await;
        assert_eq!(
            count, IN_FLIGHT as usize,
            "frames after one acknowledgement"
        );
        stop.notify_one();
        let _ = task.await;
    }

    /// Late acknowledgements hold the frames back however long they take,
    /// and the acknowledgement opens the window again (regression: after
    /// 3 s the host took the frames in flight for lost and sent three more
    /// and a fresh key frame onto a slow path every 3 s, until the picture
    /// froze, input paused and the session broke).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn late_acknowledgements_hold_the_window_until_they_come() {
        let (host_end, mut peer) = raw_channels();
        let stop = Arc::new(Notify::new());
        let host = device("1.0.0");
        let side = Side::Host {
            video: true,
            sound: false,
            input: false,
            access: host.access.clone(),
            says_no_picture: true,
            compact_ctrl: false,
            path: None,
            kvm: None,
        };
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(host_end, &stopped, side, None).await });
        peer.send(&Message::Codecs {
            decode: vec!["none".into()],
            i444: vec![],
        })
        .await
        .unwrap();
        // The window includes opening the video, which first waits for the
        // capture threads other tests left stopping (STOP_WAIT); without
        // acknowledgements no more than IN_FLIGHT come however long it is
        // (regression: an 800 ms window saw 2 on a macOS runner).
        let (count, newest) = raw_frames(&mut peer, FIRST_FRAMES).await;
        assert_eq!(count, IN_FLIGHT as usize);
        let held = raw_frames(&mut peer, Duration::from_secs(4)).await.0;
        assert_eq!(held, 0, "nothing more while the acknowledgements are late");
        peer.send(&Message::Received {
            frame: newest.unwrap(),
            stream: None,
        })
        .await
        .unwrap();
        let (count, _) = raw_frames(&mut peer, Duration::from_secs(2)).await;
        assert_eq!(
            count, IN_FLIGHT as usize,
            "the window opens with the acknowledgement"
        );
        stop.notify_one();
        let _ = task.await;
    }

    /// A key frame still on its way satisfies requests for another, so a
    /// slow path is not sent one key frame after another.
    #[test]
    fn a_key_frame_on_its_way_is_waited_for() {
        let now = Instant::now();
        for (key_sent, acked, waits) in [
            (None, 7, false),
            (Some((8, now)), 7, true),
            (Some((8, now)), 8, false),
            (Some((8, now)), 9, false),
            (Some((1, now)), u32::MAX, true),
        ] {
            assert_eq!(
                key_in_flight(key_sent, acked),
                waits,
                "{key_sent:?} {acked}"
            );
        }
    }

    /// A missing chunk invalidates the next delta, including across a frame
    /// number wrap. The first independent picture restores decoding in place.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn long_session_incomplete_frame_does_not_leak_dependent_deltas() {
        let (ctl, mut host) = raw_channels();
        let queue = Arc::new(media::Queue::with_limits(
            media::PROD_KEEP_FRAMES,
            media::MAX_QUEUE_BYTES,
        ));
        let (_tx, rx) = mpsc::channel(4);
        let side = Side::controller(
            queue.clone(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            Arc::default(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let task = tokio::spawn(async move { run(ctl, &Notify::new(), side, None).await });
        let mut packets = Vec::new();
        for (frame, flags, data) in [
            (u32::MAX, media::KEY_FRAME, 1),
            (0, 0, 2),
            (1, 0, 3),
            (2, 0, 4),
            (3, 0, 5),
            (4, media::KEY_FRAME, 6),
            (5, 0, 7),
        ] {
            let mut parts = media::chunks(frame, flags, 0, &[data; 9], 22);
            if frame == 1 {
                parts.remove(1);
            }
            packets.extend(parts);
        }
        for chunk in packets {
            seal(&mut host.noise, &mut host.buf, &mut host.stream, &chunk)
                .await
                .unwrap();
        }
        host.send(&Message::Bye).await.unwrap();
        tokio::time::timeout(Duration::from_secs(5), task)
            .await
            .unwrap()
            .unwrap()
            .unwrap();
        let pictures: Vec<_> = std::iter::from_fn(|| queue.pop(Duration::ZERO).ok())
            .filter(|p| p[0] == media::packet::FRAME)
            .map(|p| p[10])
            .collect();
        assert_eq!(pictures, [1, 2, 6, 7]);
    }

    /// A controller whose viewer lost frames asks for a key frame each
    /// second while none comes, a still screen sending nothing (regression:
    /// it asked only as a frame arrived).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_controller_asks_for_a_key_frame_each_second_without_frames() {
        let (ctl_end, mut peer) = raw_channels();
        let stop = Arc::new(Notify::new());
        let queue: Arc<media::Queue> = Arc::default();
        // A viewer reads, and fell behind: frames were left out.
        queue.push(vec![media::packet::STATS]);
        queue.pop(Duration::ZERO).unwrap();
        for _ in 0..4 {
            queue.push(vec![media::packet::FRAME, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1]);
        }
        assert!(queue.waiting_for_key(None));
        let reader = queue.clone();
        let reading = std::thread::spawn(move || {
            for _ in 0..20 {
                reader.push(vec![media::packet::STATS]);
                let _ = reader.pop(Duration::from_millis(200));
                std::thread::sleep(Duration::from_millis(200));
            }
        });
        let (_control_tx, control_rx) = mpsc::channel(4);
        let side = Side::controller(
            queue,
            Arc::new(tokio::sync::Mutex::new(control_rx)),
            Arc::default(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(ctl_end, &stopped, side, None).await });
        let until = Instant::now() + Duration::from_millis(3500);
        let mut asked = 0;
        while let Some(left) = until.checked_duration_since(Instant::now()) {
            let Ok(Ok(m)) = tokio::time::timeout(left, peer.recv::<Value>()).await else {
                break;
            };
            asked += usize::from(m["type"] == "key-frame");
        }
        assert!((2..=4).contains(&asked), "asked {asked} times in 3.5 s");
        stop.notify_one();
        let _ = task.await;
        reading.join().unwrap();
    }

    /// Input never waits and never jams: presses are refused while the
    /// session cannot take them (never delivered late), releases never are,
    /// and what a release could not deliver is reconciled once the path
    /// moves — as one `sync` to a host that announced `input-sync`, as the
    /// releases themselves to an older host.
    #[test]
    fn input_is_refused_while_behind_and_releases_are_reconciled() {
        use crate::input::Event;
        let key = |code, down| Event::Scan {
            code,
            down,
            caps: false,
            num: false,
        };
        let text = Event::Text { text: "x".into() };
        let g = InputGate::default();
        let queued = std::cell::RefCell::new(Vec::new());
        let write = |e: &Event, room: bool| {
            g.write(e, || {
                if room {
                    queued.borrow_mut().push(e.clone());
                }
                room
            })
        };
        // No connection yet: a press is refused, a release is not.
        assert_eq!(write(&key(0x1E, true), true), -3);
        g.start();
        assert_eq!(write(&key(0x1E, true), true), 0);
        assert_eq!(write(&key(0x2A, true), true), 0);
        // A full queue refuses a press and the GUI hears input is paused.
        assert_eq!(write(&text, false), -3);
        assert!(g.paused());
        // The path stalls: presses and text are refused, never sent late.
        g.heard(Instant::now() - 2 * STALL);
        assert_eq!(write(&key(0x30, true), true), -3);
        assert_eq!(write(&text, true), -3);
        // A release goes on into the queue, in order behind its press.
        assert_eq!(write(&key(0x1E, false), true), 0);
        g.heard(Instant::now());
        assert_eq!(queued.borrow().len(), 3, "{queued:?}");
        // The connection drops with Shift held: its release cannot be
        // delivered, and is owed.
        g.stop();
        assert_eq!(write(&key(0x2A, false), true), 0);
        assert_eq!(
            queued.borrow().len(),
            3,
            "nothing queued for a dead connection"
        );
        assert!(
            g.reconcile(true).is_empty(),
            "not while there is no connection"
        );
        g.start();
        let sync = g.reconcile(true);
        assert_eq!(
            sync,
            vec![json!({"kind": "sync", "held": {"scans": [], "keys": [], "buttons": []}})]
        );
        assert!(g.reconcile(true).is_empty(), "reconciled once");
        // To an older host the lost releases go again, unless pressed since.
        g.stop();
        assert_eq!(write(&key(0x1D, false), true), 0);
        assert_eq!(write(&key(0x38, false), true), 0);
        g.start();
        assert_eq!(write(&key(0x38, true), true), 0);
        assert_eq!(
            g.reconcile(false),
            vec![serde_json::to_value(key(0x1D, false)).unwrap()]
        );
    }

    /// Input and AI commands queued while a session reconnected are dropped
    /// at the resume, never delivered late; the viewer's settings among
    /// them reach the host.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn input_queued_across_a_resume_is_dropped() {
        let (ctl_end, mut peer) = raw_channels();
        let stop = Arc::new(Notify::new());
        let (control_tx, control_rx) = mpsc::channel(8);
        for m in [
            json!({"type": "input", "event": {"kind": "text", "text": "late"}}),
            json!({"type": "ai-command", "id": 1, "command": "cancel"}),
            json!({"type": "quality", "preset": "speed", "fps": 15, "i444": false}),
        ] {
            control_tx.try_send(m).unwrap();
        }
        let side = Side::controller(
            Arc::default(),
            Arc::new(tokio::sync::Mutex::new(control_rx)),
            Arc::default(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(ctl_end, &stopped, side, None).await });
        let until = Instant::now() + Duration::from_millis(800);
        let mut seen = Vec::new();
        while let Some(left) = until.checked_duration_since(Instant::now()) {
            let Ok(Ok(m)) = tokio::time::timeout(left, peer.recv::<Value>()).await else {
                break;
            };
            seen.push(m["type"].as_str().unwrap_or_default().to_owned());
        }
        assert!(seen.contains(&"quality".to_owned()), "{seen:?}");
        assert!(
            !seen.iter().any(|t| t == "input" || t == "ai-command"),
            "{seen:?}"
        );
        stop.notify_one();
        let _ = task.await;
    }

    #[test]
    fn key_frames_are_asked_for_at_most_each_second() {
        let now = Instant::now() + Duration::from_secs(10);
        let ago = |ms| Some(now - Duration::from_millis(ms));
        for (waiting, asked, want) in [
            (false, None, false),
            (true, None, true),
            (true, ago(400), false),
            (true, ago(1000), true),
            (false, ago(5000), false),
        ] {
            assert_eq!(key_due(waiting, asked, now), want, "{waiting} {asked:?}");
        }
    }

    /// The recovery of a host's picture: open again at once, then after a
    /// pause, then in the next codec, then the placeholder while the screen
    /// is tried again ever less often but never given up (regression: the
    /// third end within 30 s gave the test pattern for good).
    #[test]
    fn the_host_never_gives_up_on_the_picture() {
        let s = Duration::from_secs;
        let cases = [
            (0, Recovery::Reopen(Duration::ZERO)),
            (1, Recovery::Reopen(REOPEN_PAUSE)),
            (2, Recovery::NextCodec),
            (3, Recovery::Placeholder(s(2))),
            (4, Recovery::Placeholder(s(4))),
            (5, Recovery::Placeholder(s(8))),
            (6, Recovery::Placeholder(PROBE_MAX)),
            (40, Recovery::Placeholder(PROBE_MAX)),
            (u32::MAX, Recovery::Placeholder(PROBE_MAX)),
        ];
        for (trouble, want) in cases {
            assert_eq!(recovery(trouble), want, "trouble {trouble}");
        }
    }

    /// Reads from a raw channel until a message of `kind` arrives.
    /// Returns: its id, or None after a second without one.
    async fn raw_wait(ch: &mut Channel<tokio::io::DuplexStream>, kind: &str) -> Option<u64> {
        let until = Instant::now() + Duration::from_secs(1);
        loop {
            let left = until.checked_duration_since(Instant::now())?;
            let m: Value = tokio::time::timeout(left, ch.recv()).await.ok()?.ok()?;
            if m["type"] == kind {
                return m["id"].as_u64();
            }
        }
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn offers_with_unsafe_names_or_over_the_limits_are_refused() {
        let board: crate::clipboard::fake::Board = Arc::default();
        let (host_end, mut peer) = raw_channels();
        let stop = Arc::new(Notify::new());
        let host = device("1.0.0");
        let side = Side::Host {
            video: false,
            sound: false,
            input: false,
            access: host.access.clone(),
            says_no_picture: true,
            compact_ctrl: false,
            path: None,
            kvm: None,
        };
        let shared = Shared {
            board: Box::new(crate::clipboard::fake::Fake(board.clone())),
            text: false,
            files: true,
        };
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(host_end, &stopped, side, Some(shared)).await });
        let entry = |path: &str, size: u64| crate::files::Entry {
            path: path.into(),
            size,
            dir: false,
        };
        for (id, files) in [
            (1, vec![entry("../escape.txt", 4)]),
            (2, vec![entry("C:/Windows/evil.dll", 4)]),
            (3, vec![entry("folder/NUL", 4)]),
            (4, vec![entry("a.txt", 4), entry("A.TXT", 4)]),
            (5, vec![entry("huge.bin", crate::files::MAX_TOTAL + 1)]),
            (
                6,
                (0..=crate::files::MAX_ENTRIES)
                    .map(|i| entry(&format!("f{i}"), 0))
                    .collect(),
            ),
        ] {
            peer.send(&Message::ClipboardFiles { id, files })
                .await
                .unwrap();
            assert_eq!(
                raw_wait(&mut peer, "files-get").await,
                None,
                "offer {id} accepted"
            );
        }
        // A good offer is accepted, and only exactly its bytes are taken.
        peer.send(&Message::ClipboardFiles {
            id: 7,
            files: vec![entry("ok.txt", 4)],
        })
        .await
        .unwrap();
        assert_eq!(raw_wait(&mut peer, "files-get").await, Some(7));
        let mut piece = vec![crate::files::TAG];
        piece.extend_from_slice(&7u64.to_be_bytes());
        piece.extend_from_slice(b"data");
        seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
            .await
            .unwrap();
        let got = board_files(&board).await.expect("the good offer arrived");
        assert_eq!(std::fs::read(&got[0]).unwrap(), b"data");
        // More bytes than offered: the writer refuses, the sender is told.
        peer.send(&Message::ClipboardFiles {
            id: 8,
            files: vec![entry("short.txt", 2)],
        })
        .await
        .unwrap();
        assert_eq!(raw_wait(&mut peer, "files-get").await, Some(8));
        let mut piece = vec![crate::files::TAG];
        piece.extend_from_slice(&8u64.to_be_bytes());
        piece.extend_from_slice(b"toolong");
        seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
            .await
            .unwrap();
        assert_eq!(raw_wait(&mut peer, "files-stop").await, Some(8));
        stop.notify_one();
        assert!(task.await.unwrap().is_ok());
    }

    /// A device at an address tells its Device ID before any login, and its
    /// friendly name only while its user shows it in their networks; the
    /// host is left with no session.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn identify_learns_the_device_id_at_an_address() {
        let host = device("0.3.0");
        host.about
            .lock()
            .unwrap()
            .set(Some("Living room"), None)
            .unwrap();
        let look = async |host: &Arc<Ctx>| {
            let (a, b) = tokio::io::duplex(1 << 16);
            tokio::spawn(serve(
                host.clone(),
                b,
                Source {
                    network: 0,
                    ip: "192.168.1.20".parse().unwrap(),
                },
            ));
            let info = identify(a).await.unwrap();
            (info.canonical_id().to_owned(), info.name)
        };
        assert_eq!(look(&host).await, (host.identity.device_id(), None));
        host.about.lock().unwrap().set(None, Some(true)).unwrap();
        assert_eq!(
            look(&host).await,
            (host.identity.device_id(), Some("Living room".into()))
        );
        host.about.lock().unwrap().set(None, Some(false)).unwrap();
        assert!(host.sessions.list().as_array().unwrap().is_empty());
    }

    /// A session closed while it waits for the host's answer ends at once
    /// and never connects (regression: the close took effect only once the
    /// host accepted; the connection showed connected for a moment and the
    /// GUI opened a tab of its own for it).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_session_closed_while_it_waits_never_connects() {
        let (host, controller) = (device("0.5.4"), device("0.5.4"));
        let dialed = host.identity.device_id();
        let (a, b) = tokio::io::duplex(1 << 16);
        tokio::spawn(serve(
            host.clone(),
            b,
            Source {
                network: 0,
                ip: "192.168.1.20".parse().unwrap(),
            },
        ));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let run = tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                a,
                d,
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        for _ in 0..500 {
            if session(&controller, id)["state"] == "confirming"
                && !host.access.pending().as_array().unwrap().is_empty()
            {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&controller, id)["state"], "confirming");
        controller.sessions.close(id).unwrap();
        tokio::time::timeout(Duration::from_secs(2), run)
            .await
            .expect("the close ends the wait at once")
            .unwrap();
        assert_eq!(session(&controller, id)["state"], "closed");
        // The host's user saying yes afterwards changes nothing here.
        let q = host.access.pending()[0]["id"].as_u64();
        if let Some(q) = q {
            let _ = host.access.decide(q, Some(vec![Permission::ViewScreen]));
        }
        tokio::time::sleep(Duration::from_millis(300)).await;
        assert_eq!(session(&controller, id)["state"], "closed");
    }

    /// Removing a host from Home ends its sessions from here and leaves
    /// none of them listed (regression: a removed device came back from
    /// its finished session).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn removing_a_host_drops_its_sessions_from_the_list() {
        let (host, controller) = (device("0.3.0"), device("0.3.0"));
        let dialed = host.identity.device_id();
        // Refused: a finished session.
        attempt(&host, &controller, &dialed, "", None).await;
        // Waiting for the host's user: a live one.
        let (a, b) = tokio::io::duplex(1 << 16);
        tokio::spawn(serve(
            host.clone(),
            b,
            Source {
                network: 0,
                ip: "192.168.1.20".parse().unwrap(),
            },
        ));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let run = tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                a,
                d,
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        // Until the host's user is asked (slow under a full test run).
        for _ in 0..500 {
            if session(&controller, id)["state"] == "confirming"
                && !host.access.pending().as_array().unwrap().is_empty()
            {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(controller.sessions.list().as_array().unwrap().len(), 2);
        controller.sessions.remove_host(&dialed);
        assert!(controller.sessions.list().as_array().unwrap().is_empty());
        // Once it ends (here: the host's user says no) it is gone.
        let q = host.access.pending()[0]["id"].as_u64().unwrap();
        host.access.decide(q, None).unwrap();
        tokio::time::timeout(Duration::from_secs(5), run)
            .await
            .unwrap()
            .unwrap();
        assert!(controller.sessions.inner.lock().unwrap().1.is_empty());
    }

    /// A host that accepts connections by address answers on its own
    /// addresses, keeps listening when its ranges change (regression: the
    /// old listener still held the port), and closes a connection from
    /// outside them.
    #[test]
    fn a_host_accepts_by_address_from_its_ranges() {
        use crate::access::ByAddress;
        if std::net::TcpListener::bind(("0.0.0.0", crate::net::KYOKAI_PORT)).is_err() {
            return eprintln!("skipped: port 47310 is taken on this computer");
        }
        let host = device("0.3.0");
        let mut net = crate::net::Network::start(
            host.access.secrets(),
            host.clone(),
            false,
            &std::env::temp_dir().join("kyokai-net-test"),
        )
        .unwrap();
        let on = |ranges: &[&str]| ByAddress {
            on: true,
            ranges: ranges.iter().map(|r| r.to_string()).collect(),
            announced: String::new(),
        };
        let identify = |net: &crate::net::Network| {
            net.handle()
                .block_on(crate::net::identify("127.0.0.1"))
                .map(|info| info.canonical_id().to_owned())
        };
        host.access.set_by_address(on(&["10.0.0.0/8"])).unwrap();
        net.accept_by_address();
        assert_eq!(identify(&net), Err("broken"), "outside the ranges");
        host.access.set_by_address(on(&["127.0.0.1"])).unwrap();
        net.accept_by_address();
        assert_eq!(net.by_address_status()["port"], crate::net::KYOKAI_PORT);
        assert_eq!(identify(&net), Ok(host.identity.device_id()));
        host.access
            .set_by_address(ByAddress {
                on: false,
                ..ByAddress::default()
            })
            .unwrap();
        net.accept_by_address();
        assert!(net.by_address_status()["port"].is_null());
        // A macOS runner once answered right after the listener closed:
        // the port must refuse within 2 s.
        let refused = (0..20).any(|_| {
            std::thread::sleep(Duration::from_millis(100));
            identify(&net) == Err("unreachable")
        });
        assert!(refused, "off");
    }

    /// A network's node is restarted by itself only while no other session
    /// works over it (doc/en-us/networking.md, "One-way routes"): one
    /// connected or waiting for its host's user holds it, whichever end
    /// this device is; one over another network or by address, one
    /// connecting or reconnecting, a status watch and the dialing session
    /// itself do not.
    #[test]
    fn only_working_sessions_hold_a_network() {
        let ctx = device("0.3.0");
        let open = |role, network, state, kind| {
            let (id, _) = ctx.sessions.open(role, "100000002");
            ctx.sessions.update(id, |e| {
                e.network = network;
                e.state = state;
                e.kind = kind;
            });
            id
        };
        let me = open(Role::Controller, 7, State::Reconnecting, Kind::Desktop);
        open(Role::Controller, 8, State::Connected, Kind::Desktop);
        open(Role::Controller, 0, State::Connected, Kind::Desktop);
        open(Role::Host, 7, State::Connecting, Kind::Desktop);
        open(Role::Controller, 7, State::Reconnecting, Kind::Desktop);
        open(Role::Host, 7, State::Connected, Kind::Watch);
        assert!(!network_busy(&ctx, me, 7));
        let waiting = open(Role::Host, 7, State::Confirming, Kind::Desktop);
        assert!(network_busy(&ctx, me, 7), "a host's user deciding");
        ctx.sessions.end(waiting, None);
        assert!(!network_busy(&ctx, me, 7));
        open(
            Role::Host,
            7,
            State::Connected,
            Kind::Tunnel(crate::tunnel::Service::Ssh),
        );
        assert!(network_busy(&ctx, me, 7), "a tunnel");
    }

    /// A session whose network is left to its user to restart fails as
    /// broken and names the network in the status; one that failed
    /// before reaching its host counts as unanswered, one refused does not.
    #[test]
    fn a_restart_is_offered_on_a_broken_session() {
        let ctx = device("0.3.0");
        let (id, _) = ctx.sessions.open(Role::Controller, "100000002");
        ctx.sessions.end(id, Some(Failure::Unreachable));
        assert!(unanswered(&ctx, id));
        offer_restart(&ctx, id, "ba21dc6c28cb55b1");
        let listed = ctx.sessions.list();
        assert_eq!(listed[0]["failure"], "broken");
        assert_eq!(listed[0]["restart_network"], "ba21dc6c28cb55b1");
        let (refused, _) = ctx.sessions.open(Role::Controller, "100000002");
        ctx.sessions
            .end(refused, Some(Failure::Refused(Refusal::Password)));
        assert!(!unanswered(&ctx, refused));
        assert!(ctx.sessions.list()[1]["restart_network"].is_null());
    }

    /// Restarting a joined network starts its node again; a network not
    /// joined, or unknown, is refused.
    #[test]
    fn a_joined_network_restarts() {
        let host = device("0.3.0");
        host.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let dir = std::env::temp_dir().join(format!("kyokai-restart-{}", std::process::id()));
        let mut net =
            crate::net::Network::start(host.access.secrets(), host.clone(), false, &dir).unwrap();
        let change = |v: Value| serde_json::from_value::<crate::net::ProfileUpdate>(v).unwrap();
        net.set_profile(
            host.access.secrets(),
            change(json!({"servers": ["tcp://127.0.0.1:9"], "name": "restart", "secret": "a-secret-of-16-chars"})),
        )
        .unwrap();
        let id = net.profiles()["profiles"][0]["id"]
            .as_str()
            .unwrap()
            .to_owned();
        net.restart_node(&id).unwrap();
        let networks = net.status(true)["networks"].clone();
        assert_eq!(networks.as_array().unwrap().len(), 1);
        assert_ne!(networks[0]["state"], "off", "{networks}");
        assert!(net.restart_node("0000000000000000").is_err());
        net.set_profile(
            host.access.secrets(),
            change(json!({"id": id, "joined": false})),
        )
        .unwrap();
        assert!(net.restart_node(&id).is_err(), "not joined");
    }
}

/// Sign-in with keys (doc/en-us/identity-and-access.md, "Keys").
#[cfg(test)]
mod login_tests {
    use super::tests::{attempt_with, device, session};
    use super::*;

    /// Gives the controller an ML-DSA-65 sign-in key from `seed` and lets it
    /// connect to the host under `name`. Returns: the controller's key id.
    pub(super) fn pair(host: &Ctx, controller: &Ctx, seed: [u8; 32], name: &str) -> String {
        let kept = crate::keys::add_login(
            controller.access.secrets(),
            "",
            &STANDARD.encode(seed),
            Some(crate::keys::KeyType::MlDsa65),
        )
        .unwrap();
        let line = kept["public"].as_str().unwrap();
        crate::keys::add_authorized(host.access.secrets(), name, line).unwrap();
        kept["id"].as_str().unwrap().to_owned()
    }

    /// Ends a controller's session that connected.
    fn close(controller: &Ctx, id: u64) {
        let _ = controller.sessions.close(id);
    }

    /// What a key login signs is the handshake after frame 2: the host
    /// reads it right after writing frame 2, the controller right after
    /// reading it, and both must see the same.
    #[test]
    fn both_sides_hash_frame_2_alike() {
        let (mut i, _) = noise(true).unwrap();
        let (mut r, _) = noise(false).unwrap();
        let (mut msg, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
        let n = i.write_message(&[], &mut msg).unwrap();
        r.read_message(&msg[..n], &mut out).unwrap();
        let n = r.write_message(b"{\"host_hello\":1}", &mut msg).unwrap();
        let host_h2 = r.get_handshake_hash().to_vec();
        i.read_message(&msg[..n], &mut out).unwrap();
        let controller_h2 = i.get_handshake_hash().to_vec();
        assert_eq!(host_h2, controller_h2);
        let n = i.write_message(b"{\"client_hello\":1}", &mut msg).unwrap();
        r.read_message(&msg[..n], &mut out).unwrap();
        assert_eq!(i.get_handshake_hash(), r.get_handshake_hash());
        assert_ne!(
            i.get_handshake_hash(),
            host_h2.as_slice(),
            "frame 3 moves it on"
        );
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_key_admits_within_the_grants_and_is_remembered() {
        use Permission::*;
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access.set_password_grants(vec![ViewScreen]).unwrap();
        let key = pair(&host, &controller, [11; 32], "laptop");
        let dialed = host.identity.device_id();
        // No password: the key admits within the grants, without asking.
        let id = attempt_with(&host, &controller, &dialed, "", None, vec![ViewScreen]).await;
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        assert_eq!(
            controller.access.saved(&dialed).key.as_deref(),
            Some(key.as_str())
        );
        assert!(crate::keys::authorized(host.access.secrets())[0].last > 0);
        close(&controller, id);
        // More than the grants: the host's user is asked (and allows).
        let want = vec![ViewScreen, UseSsh];
        let id = attempt_with(&host, &controller, &dialed, "", Some(want.clone()), want).await;
        let s = session(&controller, id);
        assert_eq!(s["granted"], json!(["view-screen", "use-ssh"]), "{s}");
        close(&controller, id);
        // The key no longer authorized: the password gets in, and the key
        // remembered for this host is forgotten.
        let a = crate::keys::authorized(host.access.secrets());
        crate::keys::remove_authorized(host.access.secrets(), &a[0].id).unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "k7mq2xpa",
            None,
            vec![ViewScreen],
        )
        .await;
        assert_eq!(session(&controller, id)["state"], "connected");
        assert_eq!(controller.access.saved(&dialed).key, None);
        close(&controller, id);
    }

    /// With nobody at the computer a key admits like the permanent
    /// password, while Connect without asking is on.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn nobody_there_a_key_admits_like_the_permanent_password() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        pair(&host, &controller, [12; 32], "laptop");
        host.access.set_serve(Serve::Unattended);
        let dialed = host.identity.device_id();
        let want = vec![Permission::ViewScreen, Permission::ControlInput];
        let id = attempt_with(&host, &controller, &dialed, "", None, want.clone()).await;
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        close(&controller, id);
        host.access.set_without_asking(false).unwrap();
        let id = attempt_with(&host, &controller, &dialed, "", None, want).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "absent"})
        );
    }

    /// Regression: a host whose engine restarted (as when its helper is
    /// updated) no longer knows the resume token, and the controller's
    /// next attempt fell back to a login without its key, so the host asked
    /// its user, whom a controller at a distance cannot be. Now the key goes
    /// with a resume too, and the password stays with every attempt: either
    /// signs in again without asking.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_resume_the_host_forgot_signs_in_again_without_asking() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        pair(&host, &controller, [14; 32], "laptop");
        let dialed = host.identity.device_id();
        for password in ["", "k7mq2xpa"] {
            let (a, b) = tokio::io::duplex(1 << 16);
            let from = Source {
                network: 1,
                ip: "10.126.126.2".parse().unwrap(),
            };
            tokio::spawn(serve(host.clone(), b, from));
            let (id, stop) = begin(&controller, &dialed, Remember::default());
            tokio::spawn(connect(
                controller.clone(),
                id,
                stop,
                a,
                dialed.clone(),
                zeroize::Zeroizing::new(password.to_owned()),
                vec![Permission::ViewScreen],
                Some(zeroize::Zeroizing::new("forgotten".to_owned())),
            ));
            let mut state = Value::Null;
            for _ in 0..200 {
                assert_eq!(
                    host.access.pending(),
                    json!([]),
                    "password {password:?}: the host's user was asked"
                );
                state = session(&controller, id);
                if state["state"] == "connected" || state["state"] == "failed" {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
            assert_eq!(
                state["state"], "connected",
                "password {password:?}: {state}"
            );
            close(&controller, id);
        }
    }

    /// Plays a host announcing `features` up to the controller's hello,
    /// which dials it with a password; `pinned`: the controller pinned the
    /// host's key before.
    /// Returns: the hello as it came, as JSON.
    async fn hello_to(features: &[&str], pinned: bool) -> Value {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        pair(&host, &controller, [13; 32], "laptop");
        let dialed = host.identity.device_id();
        if pinned {
            let key = STANDARD.encode(host.identity.public_key());
            controller
                .access
                .pin_host(&dialed, &key, &About::default(), "", &[], None, None)
                .unwrap();
        }
        let (a, mut b) = tokio::io::duplex(1 << 16);
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
        let want = vec![Permission::ViewScreen];
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            password,
            want,
            None,
        ));
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let f = read_frame(&mut b).await.unwrap();
        hs.read_message(&f, &mut buf).unwrap();
        let hello = HostHello {
            protocol: PROTOCOL,
            version: "1.0.0".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(host.identity.public_key()),
            signature: sign_static(&host.identity, &my_static),
            features: features.iter().map(|f| f.to_string()).collect(),
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        let f = read_frame(&mut b).await.unwrap();
        let n = hs.read_message(&f, &mut buf).unwrap();
        serde_json::from_slice(&buf[..n]).unwrap()
    }

    /// Keys go only to a host that announced `key-login` (and `pq-identity`
    /// for ML-DSA-65 keys): a 0.4.0 or classical-only host gets no ML-DSA-65
    /// key proofs.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn keys_go_only_to_hosts_that_take_them() {
        let old = hello_to(&[], true).await;
        assert!(old.get("keys").is_none(), "{old}");
        let classical = hello_to(&[feature::KEY_LOGIN], true).await;
        assert!(
            classical.get("keys").is_none(),
            "ML-DSA-65 keys require pq-identity: {classical}"
        );
        let new = hello_to(&[feature::KEY_LOGIN, feature::PQ_IDENTITY], true).await;
        assert_eq!(new["keys"].as_array().map(Vec::len), Some(1), "{new}");
        assert!(new["about"].is_object(), "a key may admit before any login");
    }

    /// Regression: with a password typed, keys went to a host not pinned
    /// yet, and the verdict of a member who ground the Device ID was taken
    /// "via key" and pinned. Now only the password authenticates such a
    /// host, so no key goes to it.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn with_a_password_keys_go_only_to_a_pinned_host() {
        let unpinned = hello_to(&[feature::KEY_LOGIN, feature::PQ_IDENTITY], false).await;
        assert!(unpinned.get("keys").is_none(), "{unpinned}");
        assert!(unpinned["about"].is_null(), "{unpinned}");
    }
}

/// Tunnels to a host's own services (doc/en-us/remote-services.md).
#[cfg(test)]
mod tunnel_tests {
    use super::tests::{device, session};
    use super::*;
    use crate::tunnel::Service;
    use crate::tunnel::tests::serve_on;

    /// A listener standing in for a service on this computer, which `reach`
    /// dials for `s`.
    async fn service(s: Service) -> tokio::net::TcpListener {
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        serve_on(s, l.local_addr().unwrap().port());
        l
    }

    /// Lets a host's temporary password admit within `grants`.
    fn host_with(grants: Vec<Permission>) -> Arc<Ctx> {
        let host = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        host.access.set_password_grants(grants).unwrap();
        host
    }

    /// Opens a tunnel to `s` from the controller over an in-memory pipe and
    /// lets `decide` answer the host's confirmation.
    /// Returns: the controller's session id once it settled, and the
    /// confirmation the host showed, if any.
    async fn open(
        host: &Arc<Ctx>,
        controller: &Arc<Ctx>,
        s: Service,
        password: &str,
        decide: Option<Vec<Permission>>,
    ) -> (u64, Option<Value>) {
        let (a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let dialed = host.identity.device_id();
        let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Tunnel(s));
        let password = zeroize::Zeroizing::new(password.to_owned());
        let want = vec![s.permission()];
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            password,
            want,
            None,
        ));
        let mut asked = None;
        for _ in 0..400 {
            tokio::time::sleep(Duration::from_millis(20)).await;
            if asked.is_none()
                && let Some(q) = host
                    .access
                    .pending()
                    .as_array()
                    .and_then(|a| a.first().cloned())
            {
                host.access
                    .decide(q["id"].as_u64().unwrap(), decide.clone())
                    .unwrap();
                asked = Some(q);
            }
            let st = session(controller, id)["state"].clone();
            if st != "connecting" && st != "confirming" {
                break;
            }
        }
        (id, asked)
    }

    /// Reads the host's next bytes through the GUI's end of a tunnel.
    async fn next(ends: &crate::tunnel::Ends) -> Option<Vec<u8>> {
        tokio::time::timeout(Duration::from_secs(5), async {
            ends.down.lock().await.recv().await
        })
        .await
        .expect("bytes or the end in time")
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_tunnel_carries_bytes_and_ends_with_its_service() {
        let listener = service(Service::Ssh).await;
        let served = tokio::spawn(async move {
            let (mut s, _) = listener.accept().await.unwrap();
            s.write_all(b"SSH-2.0-test\r\n").await.unwrap();
            let mut hello = [0u8; 5];
            s.read_exact(&mut hello).await.unwrap();
            s.write_all(&hello.to_ascii_uppercase()).await.unwrap();
            // The service ends the connection.
        });
        let host = host_with(vec![Permission::UseSsh]);
        let controller = device("1.0.1");
        let (id, asked) = open(&host, &controller, Service::Ssh, "k7mq2xpa", None).await;
        assert!(asked.is_none(), "within the grants: nobody is asked");
        let s = session(&controller, id);
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["service"], "ssh");
        assert_eq!(s["granted"], json!(["use-ssh"]));
        // The host lists it with its service, apart from desktop sessions.
        let listed = host.sessions.list();
        assert_eq!(listed[0]["service"], "ssh", "{listed}");
        assert_eq!(host.sessions.connected_hosts(), 0, "not a desktop session");
        assert_eq!(host.sessions.connected(|k| matches!(k, Kind::Tunnel(_))), 1);
        let ends = controller.sessions.tunnel(id).unwrap();
        assert_eq!(next(&ends).await.unwrap(), b"SSH-2.0-test\r\n");
        ends.up.send(b"hello".to_vec()).await.unwrap();
        assert_eq!(next(&ends).await.unwrap(), b"HELLO");
        served.await.unwrap();
        assert!(next(&ends).await.is_none(), "it ends with the service");
        let until = Instant::now() + Duration::from_secs(5);
        while session(&controller, id)["state"] == "connected" && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&controller, id)["state"], "closed");
    }

    /// A service's permission works like any other: outside the password
    /// grants the host's user is asked, and with nobody there it is refused.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn outside_the_grants_the_host_user_is_asked() {
        let listener = service(Service::Rdp).await;
        // A service that keeps its connections open.
        tokio::spawn(async move {
            let mut open = Vec::new();
            while let Ok((s, _)) = listener.accept().await {
                open.push(s);
            }
        });
        let host = host_with(vec![Permission::ViewScreen]);
        let controller = device("1.0.1");
        let rdp = Some(vec![Permission::UseRdp]);
        let (id, asked) = open(&host, &controller, Service::Rdp, "k7mq2xpa", rdp).await;
        let asked = asked.expect("the host's user is asked");
        assert_eq!(asked["service"], "rdp");
        assert_eq!(asked["want"], json!(["use-rdp"]));
        assert_eq!(session(&controller, id)["granted"], json!(["use-rdp"]));
        // Denied, or allowed without the service's permission: refused.
        let (id, _) = open(&host, &controller, Service::Rdp, "k7mq2xpa", Some(vec![])).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "denied"})
        );
        // Nobody at the computer: refused, the permanent password too.
        host.access.set_serve(Serve::Unattended);
        host.access
            .slots
            .lock()
            .unwrap()
            .set_permanent(
                host.access.secrets(),
                Some("long-lived-pw"),
                &host.identity.public_key(),
            )
            .unwrap();
        let (id, _) = open(&host, &controller, Service::Rdp, "long-lived-pw", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "absent"})
        );
        // Within the grants it goes unattended.
        host.access
            .set_password_grants(vec![Permission::UseRdp])
            .unwrap();
        let (id, _) = open(&host, &controller, Service::Rdp, "long-lived-pw", None).await;
        assert_eq!(session(&controller, id)["state"], "connected");
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_service_that_is_down_is_refused_by_name() {
        // A port nothing listens on.
        drop(service(Service::Vnc).await);
        let host = host_with(vec![Permission::UseVnc]);
        let controller = device("1.0.1");
        let (id, _) = open(&host, &controller, Service::Vnc, "k7mq2xpa", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "service-down"})
        );
    }

    /// A tunnel reaches its service on the port the host's user set, not the
    /// standard one; port 0 is refused.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_tunnel_reaches_the_port_its_host_set() {
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let host = host_with(vec![Permission::UseSsh]);
        let ports = crate::access::ServicePorts {
            ssh: Some(l.local_addr().unwrap().port()),
            ..Default::default()
        };
        host.access.set_service_ports(ports).unwrap();
        assert_eq!(host.access.service_ports(), ports);
        let controller = device("1.0.1");
        let (id, _) = open(&host, &controller, Service::Ssh, "k7mq2xpa", None).await;
        assert_eq!(session(&controller, id)["state"], "connected");
        let reached = tokio::time::timeout(Duration::from_secs(5), l.accept()).await;
        assert!(matches!(reached, Ok(Ok(_))), "the set port was dialed");
        let zero = crate::access::ServicePorts {
            vnc: Some(0),
            ..Default::default()
        };
        assert!(host.access.set_service_ports(zero).is_err());
        assert_eq!(host.access.service_ports(), ports, "unchanged");
    }

    /// A host that announced no tunnels never gets asked for one: the
    /// controller stops after its hello, before frame 3.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn legacy_hosts_never_get_a_tunnel_request() {
        let host = device("0.4.0");
        let controller = device("1.0.1");
        let dialed = host.identity.device_id();
        let (a, mut b) = tokio::io::duplex(1 << 16);
        let kind = Kind::Tunnel(Service::Ssh);
        let (id, stop) = begin_as(&controller, &dialed, Remember::default(), kind);
        let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
        let want = vec![Permission::UseSsh];
        let c = controller.clone();
        let dialing =
            tokio::spawn(
                async move { connect(c, id, stop, a, dialed, password, want, None).await },
            );
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let f = read_frame(&mut b).await.unwrap();
        hs.read_message(&f, &mut buf).unwrap();
        let hello = HostHello {
            protocol: PROTOCOL,
            version: "0.4.0".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(host.identity.public_key()),
            signature: sign_static(&host.identity, &my_static),
            features: Vec::new(),
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        assert!(matches!(dialing.await.unwrap(), Outcome::Done));
        assert!(read_frame(&mut b).await.is_err(), "no frame 3");
        assert_eq!(session(&controller, id)["failure"], "unsupported");
    }
}

/// Quiet status watchers (doc/en-us/remote-desktop.md, "Host status").
#[cfg(all(test, any(windows, target_os = "macos", target_os = "linux")))]
mod nanokvm_tests {
    use super::tests::{device, session};
    use super::*;

    fn host_with(grants: Vec<Permission>) -> Arc<Ctx> {
        let host = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        host.access.set_password_grants(grants).unwrap();
        host
    }

    /// Asks the host for its NanoKVM over an in-memory pipe.
    /// Returns: the controller's session once it settled, and whether the
    /// host's user was asked.
    async fn open(host: &Arc<Ctx>, controller: &Arc<Ctx>) -> (Value, bool) {
        open_with(host, controller, "k7mq2xpa").await
    }

    /// `open` with a password, or with "" none: then the controller's
    /// sign-in keys prove who it is, or it asks.
    async fn open_with(host: &Arc<Ctx>, controller: &Arc<Ctx>, password: &str) -> (Value, bool) {
        let (a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let dialed = host.identity.device_id();
        let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Nanokvm);
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            zeroize::Zeroizing::new(password.to_owned()),
            vec![Permission::UseNanokvm],
            None,
        ));
        let mut asked = false;
        for _ in 0..250 {
            tokio::time::sleep(Duration::from_millis(20)).await;
            asked |= host
                .access
                .pending()
                .as_array()
                .is_some_and(|a| !a.is_empty());
            let st = session(controller, id)["state"].clone();
            if st != "connecting" && st != "confirming" {
                break;
            }
        }
        (session(controller, id), asked)
    }

    /// A NanoKVM the host's user does not offer is down, and nobody is
    /// asked; offered with a serial port that does not open, it is down
    /// too.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_nanokvm_not_offered_or_not_there_is_down() {
        let host = host_with(vec![Permission::UseNanokvm]);
        let controller = device("1.0.1");
        let (s, asked) = open(&host, &controller).await;
        assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
        assert!(!asked);
        // Turned on without its devices: refused by the setting itself.
        assert!(
            host.access
                .set_nanokvm(crate::kvm::Settings {
                    on: true,
                    ..Default::default()
                })
                .is_err()
        );
        let gone = if cfg!(windows) {
            "COM250"
        } else {
            "/dev/kyokai-no-such-port"
        };
        host.access
            .set_nanokvm(crate::kvm::Settings {
                on: true,
                video: "card".into(),
                serial: gone.into(),
                layout: Default::default(),
            })
            .unwrap();
        let (s, _) = open(&host, &controller).await;
        assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
    }

    /// Against a NanoKVM USB attached to this computer
    /// (`KYOKAI_TEST_NANOKVM=1`): a session shows the wired computer encoded,
    /// then Raw once the viewer chooses it, offers Ctrl+Alt+Del, and takes a
    /// pointer move to the middle of the picture (the only input it sends).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn live_nanokvm_session() {
        if std::env::var_os("KYOKAI_TEST_NANOKVM").is_none() {
            return;
        }
        let host = host_with(vec![Permission::UseNanokvm]);
        let pair = tokio::task::spawn_blocking(crate::kvm::devices)
            .await
            .unwrap()
            .suggested
            .expect("a NanoKVM pair");
        host.access
            .set_nanokvm(crate::kvm::Settings {
                on: true,
                video: pair.video,
                serial: pair.serial,
                layout: Default::default(),
            })
            .unwrap();
        let controller = device("1.0.1");
        let (a, b) = tokio::io::duplex(1 << 22);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let dialed = host.identity.device_id();
        let (id, stop) = begin_as(&controller, &dialed, Remember::default(), Kind::Nanokvm);
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed,
            zeroize::Zeroizing::new("k7mq2xpa".to_owned()),
            vec![Permission::UseNanokvm],
            None,
        ));
        let until = Instant::now() + Duration::from_secs(10);
        while session(&controller, id)["state"] != "connected" && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&controller, id)["granted"], json!(["use-nanokvm"]));
        assert_eq!(host.sessions.list()[0]["service"], "nanokvm");
        let (queue, control) = controller.sessions.media(id).unwrap();
        // Counts the frames of a stream for a few seconds, from its start.
        let measure = |queue: Arc<media::Queue>, codec: &'static str| {
            tokio::task::spawn_blocking(move || {
                let until = Instant::now() + Duration::from_secs(15);
                let mut start = Value::Null;
                let (mut frames, mut bytes, mut since) = (0u32, 0usize, None::<Instant>);
                let mut first = Vec::new();
                while Instant::now() < until {
                    let Ok(p) = queue.pop(Duration::from_millis(200)) else {
                        continue;
                    };
                    match p[0] {
                        media::packet::VIDEO_START => {
                            let s: Value = serde_json::from_slice(&p[1..]).unwrap();
                            if s["codec"] == codec {
                                (start, frames, bytes, since) = (s, 0, 0, Some(Instant::now()));
                            }
                        }
                        media::packet::FRAME if since.is_some() => {
                            frames += 1;
                            bytes += p.len();
                            if first.is_empty() {
                                first = p[10..].to_vec();
                            }
                            if since.unwrap().elapsed() >= Duration::from_secs(4) {
                                break;
                            }
                        }
                        _ => {}
                    }
                }
                let secs = since.map_or(1.0, |s| s.elapsed().as_secs_f64());
                (
                    start,
                    frames as f64 / secs,
                    bytes as f64 * 8.0 / secs / 1e6,
                    first,
                )
            })
        };
        // A frame rate the card gives, not the default 30.
        control
            .try_send(json!({"type": "quality", "preset": "balanced", "fps": 60, "i444": false}))
            .unwrap();
        // Auto: the first codec both sides have (the GPU's where there is
        // one), as the host chooses.
        let (decode, _) = video::decodable(true);
        let encodes = video::encodable();
        let auto = video::choose(&decode, &[], false, video::hevc_hardware())
            .into_iter()
            .find(|c| encodes.contains(&c.codec))
            .map_or("vp9-sw", |c| c.codec);
        let (start, fps, mbps, _) = measure(queue.clone(), auto).await.unwrap();
        println!("encoded: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
        assert_eq!(start["codec"], auto, "{start}");
        assert!(fps > 1.0);
        control
            .try_send(json!({"type": "input", "event": {"kind": "pointer", "action": "move", "x": 0.5, "y": 0.5}}))
            .unwrap();
        control
            .try_send(json!({"type": "codec", "codec": crate::kvm::RAW}))
            .unwrap();
        let (start, fps, mbps, first) = measure(queue.clone(), crate::kvm::RAW).await.unwrap();
        println!("raw: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
        assert_eq!(start["codec"], crate::kvm::RAW, "{start}");
        let mut rgba = Vec::new();
        let size = crate::kvm::JpegDecoder.decode(&first, &mut rgba).unwrap();
        assert_eq!(
            size,
            Some((
                start["width"].as_u64().unwrap() as u32,
                start["height"].as_u64().unwrap() as u32
            ))
        );
        assert_eq!(session(&controller, id)["state"], "connected");
        // This computer's own GUI: refused while the controller uses it,
        // then taking it over; Auto is Raw there.
        assert_eq!(local_kvm(&host, false).err().as_deref(), Some(KVM_IN_USE));
        let (local, work) = local_kvm(&host, true).map_err(|e| e.to_string()).unwrap();
        tokio::spawn(work);
        let until = Instant::now() + Duration::from_secs(10);
        while session(&host, local)["state"] != "connected" && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&host, local)["state"], "connected");
        let (own, own_control) = host.sessions.media(local).unwrap();
        own_control
            .try_send(json!({"type": "quality", "preset": "balanced", "fps": 60, "i444": false}))
            .unwrap();
        own_control
            .try_send(json!({"type": "codec", "codec": "auto"}))
            .unwrap();
        let (start, fps, mbps, _) = measure(own, crate::kvm::RAW).await.unwrap();
        println!("local: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
        assert_eq!(start["codec"], crate::kvm::RAW, "{start}");
        assert_ne!(session(&controller, id)["state"], "connected", "taken over");
        host.sessions.close(local).unwrap();
    }

    /// This computer's own NanoKVM needs its devices chosen (not offered);
    /// while it is opening or open, controllers asking for it are busy.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn the_local_nanokvm_and_controllers_exclude_each_other() {
        let host = host_with(vec![Permission::UseNanokvm]);
        assert!(local_kvm(&host, false).is_err(), "no devices chosen");
        let gone = if cfg!(windows) {
            "COM250"
        } else {
            "/dev/kyokai-no-such-port"
        };
        host.access
            .set_nanokvm(crate::kvm::Settings {
                on: true,
                video: "card".into(),
                serial: gone.into(),
                layout: Default::default(),
            })
            .unwrap();
        // Opening (its work not run): listed as connecting, and local.
        let (id, _work) = local_kvm(&host, false).map_err(|e| e.to_string()).unwrap();
        let listed = host.sessions.list();
        let own = listed
            .as_array()
            .unwrap()
            .iter()
            .find(|e| e["id"] == id)
            .unwrap();
        assert_eq!(own["service"], "nanokvm");
        assert_eq!(own["device_id"], host.identity.device_id());
        let controller = device("1.0.1");
        let (s, asked) = open(&host, &controller).await;
        assert_eq!(s["failure"], json!({"refused": "busy"}), "{s}");
        assert!(!asked);
        // Its work runs: the serial port does not open within the wait,
        // and it fails as down, after which nothing is busy.
        host.sessions.end(id, None);
        let (id, work) = local_kvm(&host, false).map_err(|e| e.to_string()).unwrap();
        work.await;
        assert_eq!(
            session(&host, id)["failure"],
            json!({"refused": "service-down"})
        );
        assert!(!host.sessions.local_kvm());
    }

    /// Offering the NanoKVM lets a correct password or a sign-in key in
    /// without asking (as the host's user expects of "offer"); taking the
    /// offer back takes the grant with it.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn offering_the_nanokvm_grants_it_with_a_password() {
        let host = host_with(vec![Permission::ViewScreen]);
        let gone = if cfg!(windows) {
            "COM250"
        } else {
            "/dev/kyokai-no-such-port"
        };
        let offer = |on| crate::kvm::Settings {
            on,
            video: "card".into(),
            serial: gone.into(),
            layout: Default::default(),
        };
        host.access.set_nanokvm(offer(true)).unwrap();
        assert!(
            host.access
                .password_grants()
                .contains(&Permission::UseNanokvm)
        );
        // Admitted by the password, nobody asked; the serial port that does
        // not open then refuses it as down.
        let controller = device("1.0.1");
        let (s, asked) = open(&host, &controller).await;
        assert!(!asked);
        assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
        // A sign-in key is admitted the same way, with no password.
        let kept = crate::keys::add_login(
            controller.access.secrets(),
            "",
            &STANDARD.encode([7u8; 32]),
            Some(crate::keys::KeyType::MlDsa65),
        )
        .unwrap();
        crate::keys::add_authorized(
            host.access.secrets(),
            "laptop",
            kept["public"].as_str().unwrap(),
        )
        .unwrap();
        let (s, asked) = open_with(&host, &controller, "").await;
        assert!(!asked, "a key asked the host's user: {s}");
        assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
        host.access.set_nanokvm(offer(false)).unwrap();
        // Taken back: it is down again, before anyone is asked, and the
        // grant is gone with it.
        let (s, asked) = open_with(&host, &controller, "").await;
        assert!(!asked);
        assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
        assert!(
            !host
                .access
                .password_grants()
                .contains(&Permission::UseNanokvm)
        );
        assert!(
            host.access
                .password_grants()
                .contains(&Permission::ViewScreen)
        );
    }

    /// `use-nanokvm` never reaches a host that did not announce `nanokvm`
    /// (an older host ends a session on a name it does not know).
    #[test]
    fn the_permission_needs_its_feature() {
        let want = [Permission::ViewScreen, Permission::UseNanokvm];
        assert_eq!(
            crate::access::wire_want(&want, &Peer::default()),
            vec![Permission::ViewScreen]
        );
        let peer = Peer {
            features: vec![feature::NANOKVM.into()],
        };
        assert_eq!(crate::access::wire_want(&want, &peer), want.to_vec());
    }

    /// The viewer's presets reach RustDesk's QoS as its own client sends
    /// them: the custom percentage in the bits above the low byte, kept in
    /// the slider's range.
    #[test]
    fn quality_presets_as_rustdesk_takes_them() {
        for (preset, custom, want) in [
            ("best", 0, Some(4)),
            ("balanced", 0, Some(3)),
            ("speed", 0, Some(2)),
            ("custom", 50, Some(50 << 8)),
            ("custom", 0, Some(10 << 8)),
            ("custom", 9999, Some(2000 << 8)),
            ("sharper", 0, None),
        ] {
            assert_eq!(
                image_quality(preset, custom).map(|(_, q)| q),
                want,
                "{preset} {custom}"
            );
        }
    }

    /// Sharper favours software while video remains decodable with a
    /// restricted codec offer. Manual codec and full colour keep precedence.
    #[test]
    fn desktop_presets_respect_codec_and_colour_choices() {
        let mut codecs = (
            vec!["hevc".into(), "h264".into(), "vp9-sw".into(), "av1".into()],
            vec!["vp9-sw".into()],
        );
        for (name, first) in [
            ("best", "av1"),
            ("balanced", "hevc"),
            ("speed", "hevc"),
            ("custom", "hevc"),
        ] {
            let (preset, _) = image_quality(name, 50).unwrap();
            let choices = pick(&codecs, preset, false, true, None, false);
            assert_eq!(choices[0].codec, first);
            assert_eq!(
                pick(&codecs, preset, false, true, Some("h264"), false)[0].codec,
                "h264"
            );
            let colour = pick(&codecs, preset, true, true, None, false)[0];
            assert_eq!((colour.codec, colour.i444), ("vp9-sw", true));
        }
        let sharper = video::Preset::Sharper;
        codecs.0.pop();
        assert_eq!(
            pick(&codecs, sharper, false, true, None, false)[0].codec,
            "vp9-sw"
        );
        codecs.0.pop();
        assert_eq!(
            pick(&codecs, sharper, false, true, None, false)[0].codec,
            "hevc"
        );
    }

    /// Raw goes first only on a NanoKVM host that can send it, when the
    /// viewer chose it and decodes it; Auto never picks it.
    #[test]
    fn raw_only_when_chosen() {
        let raw = crate::kvm::RAW;
        let decodes = (vec!["vp8".to_string(), raw.to_string()], Vec::new());
        let first = |preferred: Option<&str>, here: bool| {
            pick(
                &decodes,
                video::Preset::Balanced,
                false,
                false,
                preferred,
                here,
            )
            .first()
            .map(|c| c.codec)
        };
        assert_eq!(first(Some(raw), true), Some(raw));
        assert_eq!(first(None, true), Some("vp8"));
        assert_eq!(first(Some(raw), false), Some("vp8"));
        let no_raw = (vec!["vp8".to_string()], Vec::new());
        assert_eq!(
            pick(
                &no_raw,
                video::Preset::Balanced,
                false,
                false,
                Some(raw),
                true
            )[0]
            .codec,
            "vp8"
        );
    }
}

#[cfg(test)]
mod watch_tests {
    use super::tests::device;
    use super::*;

    /// A host whose temporary and permanent passwords admit within
    /// `grants`.
    fn host_with(grants: Vec<Permission>) -> Arc<Ctx> {
        let host = device("1.0.0");
        {
            let mut slots = host.access.slots.lock().unwrap();
            let key = host.identity.public_key();
            slots.set_temporary("k7mq2xpa", &key).unwrap();
            slots
                .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
                .unwrap();
        }
        host.access.set_password_grants(grants).unwrap();
        host
    }

    /// Starts watching the host from the controller over an in-memory
    /// pipe. Returns: the controller's session id, once it is connected or
    /// has ended, and the task running it.
    async fn watch(
        host: &Arc<Ctx>,
        controller: &Arc<Ctx>,
        password: &str,
    ) -> (u64, tokio::task::JoinHandle<Outcome>) {
        let (a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let dialed = host.identity.device_id();
        controller.watching.expect(&dialed);
        let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Watch);
        let password = zeroize::Zeroizing::new(password.to_owned());
        let want = vec![Permission::SeeStatus];
        let c = controller.clone();
        let task =
            tokio::spawn(
                async move { connect(c, id, stop, a, dialed, password, want, None).await },
            );
        for _ in 0..200 {
            if !matches!(
                state(controller, id),
                Some(State::Connecting | State::Confirming)
            ) {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        (id, task)
    }

    /// A session's state and failure from the books (watches are never
    /// listed).
    fn state(ctx: &Ctx, id: u64) -> Option<State> {
        let s = ctx.sessions.inner.lock().unwrap();
        s.1.iter().find(|e| e.id == id).map(|e| e.state)
    }

    fn failure(ctx: &Ctx, id: u64) -> Option<Failure> {
        let s = ctx.sessions.inner.lock().unwrap();
        s.1.iter().find(|e| e.id == id).and_then(|e| e.failure)
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_watcher_gets_samples_quietly() {
        let host = host_with(vec![Permission::ViewScreen, Permission::SeeStatus]);
        let controller = device("1.0.1");
        let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
        assert_eq!(state(&controller, id), Some(State::Connected));
        // Samples arrive, the first within a sampling period or so.
        let dialed = host.identity.device_id();
        let until = Instant::now() + crate::system::SAMPLE_EVERY * 3;
        let mut listed = Value::Null;
        while Instant::now() < until {
            listed = controller.watching.list();
            if listed[0]["state"] == "watching" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        assert_eq!(listed[0]["device_id"], json!(dialed), "{listed}");
        assert!(listed[0]["sample"]["memory"]["total"].as_u64().unwrap() > 0);
        // The sample says what the password grants without asking, so the
        // controller offers only that.
        let offers = listed[0]["sample"]["offers"].as_array().unwrap();
        assert!(offers.contains(&json!("view-screen")), "{listed}");
        assert!(!offers.contains(&json!("run-ai-task")), "{listed}");
        assert!(listed[0]["sample"]["ai"].is_null(), "{listed}");
        // Quiet on both sides: not among the sessions, no trace among the
        // host's trusted devices, nobody asked; the host lists its watcher.
        assert_eq!(controller.sessions.list(), json!([]));
        assert_eq!(host.sessions.list(), json!([]));
        assert!(host.access.trusted().is_empty());
        let watchers = host.sessions.watchers();
        assert_eq!(
            watchers[0]["device_id"],
            json!(controller.identity.device_id())
        );
        assert!(watchers[0]["since"].as_u64().unwrap() > 0);
        // `see-status` turned off ends it at the next sample.
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        let until = Instant::now() + crate::system::SAMPLE_EVERY * 3;
        while state(&controller, id) == Some(State::Connected) && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        assert_eq!(state(&controller, id), Some(State::Closed));
        let until = Instant::now() + Duration::from_secs(2);
        while host.sessions.watchers() != json!([]) && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(host.sessions.watchers(), json!([]));
    }

    /// A watcher whose Home hides asks its host for the slow pace, and for
    /// the usual one as Home shows again, on the session it has (regression:
    /// Home dropped its watches as it hid and dialed every host again as it
    /// showed).
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_watcher_changes_its_pace_on_the_same_session() {
        let host = host_with(vec![Permission::SeeStatus]);
        let controller = device("1.0.1");
        let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
        assert_eq!(state(&controller, id), Some(State::Connected));
        let dialed = host.identity.device_id();
        for (slow, watchers) in [(true, 1), (false, 0)] {
            controller.watching.expect_slow(&dialed, slow);
            let until = Instant::now() + Duration::from_secs(2);
            while crate::system::slow_watchers() != watchers && Instant::now() < until {
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
            assert_eq!(crate::system::slow_watchers(), watchers, "slow: {slow}");
            assert_eq!(state(&controller, id), Some(State::Connected));
        }
    }

    /// A watcher is admitted only by a password or key within the grants,
    /// never by asking the host's user; with nobody at the computer only
    /// the permanent password (or a key) admits.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_watcher_never_asks() {
        let host = host_with(vec![Permission::ViewScreen]);
        let controller = device("1.0.1");
        let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
        assert_eq!(
            failure(&controller, id),
            Some(Failure::Refused(Refusal::Denied))
        );
        let (id, _task) = watch(&host, &controller, "").await;
        assert_eq!(
            failure(&controller, id),
            Some(Failure::Refused(Refusal::Denied))
        );
        assert_eq!(host.access.pending(), json!([]), "nobody was asked");
        host.access
            .set_password_grants(vec![Permission::SeeStatus])
            .unwrap();
        host.access.set_serve(Serve::Unattended);
        let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
        assert_eq!(
            failure(&controller, id),
            Some(Failure::Refused(Refusal::Absent))
        );
        let (id, task) = watch(&host, &controller, "long-lived-pw").await;
        assert_eq!(state(&controller, id), Some(State::Connected));
        task.abort();
    }

    /// Watchers have a limit of their own, apart from the desktop sessions.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn watchers_have_a_limit_of_their_own() {
        let host = host_with(vec![Permission::SeeStatus]);
        for _ in 0..crate::watch::MAX_WATCHERS {
            let (id, _) = host.sessions.open(Role::Host, "100000009");
            host.sessions.update(id, |e| {
                e.kind = Kind::Watch;
                e.state = State::Connected;
            });
        }
        assert_eq!(host.sessions.connected_hosts(), 0, "not desktop sessions");
        let controller = device("1.0.1");
        let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
        assert_eq!(
            failure(&controller, id),
            Some(Failure::Refused(Refusal::Busy))
        );
    }
}

/// Refusals over a connection that loses what it has not sent when it
/// closes, as EasyTier's data plane does.
#[cfg(test)]
mod refusal_tests {
    use super::tests::{device, session};
    use super::*;
    use std::pin::Pin;
    use std::task::{Context, Poll, Waker};

    /// A real TCP connection whose writes leave a little later, on a task of
    /// their own, and whose unsent bytes are lost when it is dropped; a
    /// flush waits until they left.
    struct Lossy {
        rd: tokio::net::tcp::OwnedReadHalf,
        tx: mpsc::UnboundedSender<Vec<u8>>,
        pending: Arc<AtomicUsize>,
        waker: Arc<Mutex<Option<Waker>>>,
        sending: tokio::task::JoinHandle<()>,
    }

    impl Lossy {
        fn new(stream: tokio::net::TcpStream) -> Lossy {
            let (rd, mut wr) = stream.into_split();
            let (tx, mut rx) = mpsc::unbounded_channel::<Vec<u8>>();
            let pending = Arc::new(AtomicUsize::new(0));
            let waker: Arc<Mutex<Option<Waker>>> = Arc::default();
            let (left, wake) = (pending.clone(), waker.clone());
            let sending = tokio::spawn(async move {
                while let Some(bytes) = rx.recv().await {
                    tokio::time::sleep(Duration::from_millis(20)).await;
                    if wr.write_all(&bytes).await.is_err() {
                        return;
                    }
                    if left.fetch_sub(bytes.len(), Ordering::SeqCst) == bytes.len()
                        && let Some(w) = wake.lock().unwrap().take()
                    {
                        w.wake();
                    }
                }
            });
            Lossy {
                rd,
                tx,
                pending,
                waker,
                sending,
            }
        }
    }

    impl Drop for Lossy {
        fn drop(&mut self) {
            // What has not left is lost with the socket.
            self.sending.abort();
        }
    }

    impl AsyncRead for Lossy {
        fn poll_read(
            mut self: Pin<&mut Self>,
            cx: &mut Context<'_>,
            buf: &mut tokio::io::ReadBuf<'_>,
        ) -> Poll<std::io::Result<()>> {
            Pin::new(&mut self.rd).poll_read(cx, buf)
        }
    }

    impl AsyncWrite for Lossy {
        fn poll_write(
            self: Pin<&mut Self>,
            _: &mut Context<'_>,
            buf: &[u8],
        ) -> Poll<std::io::Result<usize>> {
            self.pending.fetch_add(buf.len(), Ordering::SeqCst);
            let _ = self.tx.send(buf.to_vec());
            Poll::Ready(Ok(buf.len()))
        }

        fn poll_flush(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
            if self.pending.load(Ordering::SeqCst) == 0 {
                return Poll::Ready(Ok(()));
            }
            *self.waker.lock().unwrap() = Some(cx.waker().clone());
            if self.pending.load(Ordering::SeqCst) == 0 {
                Poll::Ready(Ok(()))
            } else {
                Poll::Pending
            }
        }

        fn poll_shutdown(self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<std::io::Result<()>> {
            self.poll_flush(cx)
        }
    }

    /// Regression: the host dropped the connection right after writing its
    /// refusal, and over EasyTier the refusal never left: the controller's
    /// tunnel ended `broken` instead of naming why it was refused.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_refusal_reaches_the_controller_before_the_connection_closes() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access.set_serve(Serve::None);
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let at = listener.local_addr().unwrap();
        let h = host.clone();
        tokio::spawn(async move {
            let (stream, from) = listener.accept().await.unwrap();
            let from = Source {
                network: 0,
                ip: from.ip(),
            };
            serve(h, Lossy::new(stream), from).await;
        });
        let stream = tokio::net::TcpStream::connect(at).await.unwrap();
        let dialed = host.identity.device_id();
        let kind = Kind::Tunnel(crate::tunnel::Service::Ssh);
        let (id, stop) = begin_as(&controller, &dialed, Remember::default(), kind);
        let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
        let want = vec![Permission::UseSsh];
        let done = connect(
            controller.clone(),
            id,
            stop,
            stream,
            dialed,
            password,
            want,
            None,
        );
        let outcome = tokio::time::timeout(Duration::from_secs(10), done)
            .await
            .expect("the controller hears back");
        assert!(matches!(outcome, Outcome::Done));
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "absent"})
        );
    }
}

/// Device routes (doc/en-us/networking.md, "Routes").
#[cfg(test)]
mod route_tests {
    use super::tests::device;
    use super::*;
    use crate::net::{Ask, Choice, Network};

    /// Serves `host` on a fresh port of 127.0.0.1, as it serves connections
    /// by address. Returns: the address.
    async fn listen(host: Arc<Ctx>) -> String {
        let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = l.local_addr().unwrap().port();
        tokio::spawn(async move {
            while let Ok((stream, from)) = l.accept().await {
                let from = Source {
                    network: 0,
                    ip: from.ip(),
                };
                tokio::spawn(serve(host.clone(), stream, from));
            }
        });
        format!("127.0.0.1:{port}")
    }

    /// A host whose temporary password admits a viewer without asking.
    fn host() -> Arc<Ctx> {
        let host = device("1.0.0");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host
    }

    /// Connects to `device_id` over `route` and waits until the session
    /// connected or ended. Returns: its entry in the status.
    fn connect(net: &Network, controller: &Ctx, device_id: &str, route: Choice) -> Value {
        let id = net
            .connect(Ask {
                device_id: device_id.to_owned(),
                route,
                password: zeroize::Zeroizing::new("k7mq2xpa".into()),
                want: vec![Permission::ViewScreen],
                remember: Remember::default(),
                kind: Kind::Desktop,
            })
            .unwrap();
        let until = Instant::now() + Duration::from_secs(20);
        loop {
            let list = controller.sessions.list();
            let entry = list
                .as_array()
                .unwrap()
                .iter()
                .find(|e| e["id"] == id)
                .cloned()
                .unwrap_or(Value::Null);
            if matches!(
                entry["state"].as_str(),
                Some("connected" | "failed" | "closed")
            ) || Instant::now() > until
            {
                let _ = controller.sessions.close(id);
                return entry;
            }
            std::thread::sleep(Duration::from_millis(50));
        }
    }

    /// A known host keeps every address it was reached at; Auto skips an
    /// address that does not answer and one where another device answers,
    /// connects over the one that is the device and remembers how it went;
    /// a route fixed by hand is used alone.
    #[test]
    fn auto_takes_the_route_that_is_the_device() {
        let (host, squatter, controller) = (host(), self::host(), device("1.0.0"));
        controller
            .access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let net = Network::start(
            controller.access.secrets(),
            controller.clone(),
            false,
            &std::env::temp_dir().join("kyokai-net-test"),
        )
        .unwrap();
        let rt = net.handle();
        let (good, other) =
            rt.block_on(async { (listen(host.clone()).await, listen(squatter).await) });
        let id = host.identity.device_id();
        // The first connection, typed by address, makes it a known host.
        let first = connect(&net, &controller, &id, Choice::Address(good.clone()));
        assert_eq!(first["state"], "connected", "{first}");
        assert_eq!(first["route"], json!(good));
        let dead = "127.0.0.1:9";
        for a in [dead, other.as_str()] {
            controller
                .access
                .set_routes(&id, Some(a), None, None)
                .unwrap();
        }
        // What answers where.
        let probes = rt.block_on(net.dialer().probe(&id));
        let states: Vec<_> = probes
            .iter()
            .map(|p| (p.address.as_str(), p.state))
            .collect();
        assert_eq!(
            states,
            [
                (good.as_str(), "ok"),
                (dead, "unreachable"),
                (other.as_str(), "other-device")
            ]
        );
        assert!(probes[0].rtt_ms.is_some());
        // Auto connects over the device's own address.
        let auto = connect(&net, &controller, &id, Choice::Auto);
        assert_eq!(auto["state"], "connected", "{auto}");
        assert_eq!(auto["route"], json!(good));
        let known = controller.access.known(&id).unwrap();
        let addresses: Vec<_> = known.routes.iter().map(|r| r.address.as_str()).collect();
        assert_eq!(addresses, [good.as_str(), dead, other.as_str()]);
        assert!(known.routes[0].stats.last_ok > 0);
        // Fixed by hand on the squatter's address: that route alone, refused.
        controller
            .access
            .set_routes(&id, None, None, Some(&other))
            .unwrap();
        let route = Choice::ask(&controller, &id, None, None);
        assert_eq!(route, Choice::Address(other.clone()));
        let fixed = connect(&net, &controller, &id, route);
        assert_eq!(fixed["state"], "failed", "{fixed}");
        assert_eq!(fixed["failure"], "wrong-device");
    }
}

#[cfg(test)]
mod hardening_tests {
    use super::tests::{device, session};
    use super::*;
    use tokio::io::duplex;

    /// Which way a fake host (a network member whose key derives the
    /// dialed Device ID, but who knows no password) answers a login.
    #[derive(Clone, Copy)]
    enum Fake {
        /// An accepting verdict at once, as frame 4.
        AtOnce,
        /// A challenge that opens with no password, then an acceptance.
        Garbage,
        /// A real challenge from the host's slots, then an acceptance that
        /// grants more than was asked for.
        Real,
    }

    /// Answers one controller as `host` would, but accepts whatever comes
    /// (`Fake`), granting more than any controller asks for.
    async fn fake_host(host: Arc<Ctx>, mut stream: DuplexStream, mode: Fake) {
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let frame = read_frame(&mut stream).await.unwrap();
        hs.read_message(&frame, &mut buf).unwrap();
        let hello = HostHello {
            protocol: PROTOCOL,
            version: "1.0.0".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(host.identity.public_key()),
            signature: sign_static(&host.identity, &my_static),
            features: our_features(),
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut stream, &buf[..n]).await.unwrap();
        let frame = read_frame(&mut stream).await.unwrap();
        let n = hs.read_message(&frame, &mut buf).unwrap();
        let client: ClientHello = serde_json::from_slice(&buf[..n]).unwrap();
        let context = hs.get_handshake_hash().to_vec();
        let mut ch = Channel {
            stream,
            noise: Transport::Classical(hs.into_transport_mode().unwrap()),
            buf,
        };
        let challenge = match mode {
            Fake::AtOnce => None,
            Fake::Garbage => Some(Challenge {
                responses: [STANDARD.encode([7u8; 64]), STANDARD.encode([7u8; 64])],
            }),
            Fake::Real => {
                let (responses, _) = host
                    .access
                    .slots
                    .lock()
                    .unwrap()
                    .respond(
                        client.requests.as_ref().unwrap(),
                        &host.identity.public_key(),
                        &context,
                    )
                    .unwrap();
                Some(Challenge { responses })
            }
        };
        if let Some(c) = challenge {
            ch.send(&c).await.unwrap();
            let _: Login = ch.recv().await.unwrap();
        }
        ch.send(&Verdict {
            accepted: true,
            granted: vec![Permission::ViewScreen, Permission::ControlInput],
            reason: None,
            resume: None,
            about: None,
            via: Some(Via::Password),
            key: None,
            media_key: None,
            direct_endpoints: None,
        })
        .await
        .unwrap();
        // Stays until the controller leaves.
        while ch.recv::<Value>().await.is_ok() {}
    }

    #[test]
    fn a_controller_with_a_password_takes_only_a_verdict_the_password_proved() {
        // (asks without a password, host proved, host pinned) -> takes it.
        // Offered keys are no reason: they go to an unpinned host only
        // without a password, and prove nothing about the host.
        let cases = [
            ((false, false, false), false),
            ((false, true, false), true),
            ((false, false, true), true),
            ((true, false, false), true),
        ];
        for ((asks, proved, pinned), want) in cases {
            assert_eq!(
                takes_verdict(asks, proved, pinned),
                want,
                "{asks} {proved} {pinned}"
            );
        }
    }

    /// Regression (X11): whether queued input may reach Kyokai's windows
    /// was decided when it was queued; the gate the injector's thread asks
    /// reads the state each time.
    #[test]
    fn the_kyokai_gate_reads_the_state_when_asked() {
        let host = device("1.0.0");
        let gate = kyokai_gate(host.access.clone());
        assert_eq!(
            gate(),
            kyokai_reachable(crate::input::kyokai_input(), &host.access)
        );
        assert!(kyokai_reachable(true, &host.access));
        let _asked = host
            .access
            .ask(
                "key-B",
                "100000002",
                None,
                vec![Permission::ViewScreen],
                &About::default(),
                false,
                None,
                None,
            )
            .unwrap();
        assert!(!kyokai_reachable(true, &host.access));
        assert!(!gate(), "a connection request appeared after it was made");
    }

    /// Regression: a host that accepted at once, or after a response the
    /// password did not open, was taken, pinned and operated: anyone whose
    /// key derives the Device ID could pose as a host not yet pinned. Also
    /// when the controller holds a sign-in key: it was offered, and the
    /// impostor's verdict taken "via key".
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_host_that_did_not_prove_the_password_is_not_taken() {
        let modes = [Fake::AtOnce, Fake::Garbage];
        for (mode, keyed) in modes.iter().flat_map(|&m| [(m, false), (m, true)]) {
            let impostor = device("1.0.0");
            let controller = device("1.0.1");
            if keyed {
                super::login_tests::pair(&impostor, &controller, [21; 32], "laptop");
            }
            let dialed = impostor.identity.device_id();
            let (a, b) = duplex(1 << 16);
            tokio::spawn(fake_host(impostor.clone(), b, mode));
            let (id, stop) = begin(&controller, &dialed, Remember::default());
            let outcome = tokio::time::timeout(
                Duration::from_secs(20),
                connect(
                    controller.clone(),
                    id,
                    stop,
                    a,
                    dialed.clone(),
                    zeroize::Zeroizing::new("k7mq2xpa".into()),
                    vec![Permission::ViewScreen],
                    None,
                ),
            )
            .await
            .unwrap();
            assert!(matches!(outcome, Outcome::WrongDevice), "keyed {keyed}");
            assert_eq!(controller.access.known_host(&dialed), None, "not pinned");
        }
    }

    /// Regression: the controller took whatever the verdict granted, even
    /// permissions it never asked for.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_controller_holds_no_more_than_it_asked_for() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let (a, b) = duplex(1 << 16);
        tokio::spawn(fake_host(host.clone(), b, Fake::Real));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let stopper = stop.clone();
        let running = tokio::spawn(async move {
            connect(
                c,
                id,
                stopper,
                a,
                dialed,
                zeroize::Zeroizing::new("k7mq2xpa".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        let mut s = session(&controller, id);
        for _ in 0..500 {
            if s["state"] != "connecting" && s["state"] != "confirming" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
            s = session(&controller, id);
        }
        assert_eq!(s["state"], "connected", "{s}");
        assert_eq!(s["granted"], json!(["view-screen"]));
        stop.notify_one();
        let _ = running.await;
    }

    /// Regression: a controller that learned from the challenge that its
    /// guess was wrong, and left (or let the step run out), was never
    /// counted, so guessing went around every rate limit.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn leaving_after_the_challenge_counts_as_a_failed_login() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        for _ in 0..crate::access::FAILS_PER_ADDRESS {
            let (c_end, mut relay_c) = duplex(1 << 16);
            let (mut relay_h, h_end) = duplex(1 << 16);
            let served = tokio::spawn(serve(host.clone(), h_end, from));
            let (id, stop) = begin(&controller, &dialed, Remember::default());
            let c = controller.clone();
            let d = dialed.clone();
            tokio::spawn(async move {
                connect(
                    c,
                    id,
                    stop,
                    c_end,
                    d,
                    zeroize::Zeroizing::new("wrong-guess".into()),
                    vec![Permission::ViewScreen],
                    None,
                )
                .await
            });
            // Frames 1 to 3 pass; the challenge (frame 4) reaches the
            // relay, which then leaves.
            for to_host in [true, false, true] {
                let (from_side, to_side) = if to_host {
                    (&mut relay_c, &mut relay_h)
                } else {
                    (&mut relay_h, &mut relay_c)
                };
                let f = read_frame(from_side).await.unwrap();
                write_frame(to_side, &f).await.unwrap();
            }
            let _challenge = read_frame(&mut relay_h).await.unwrap();
            drop((relay_c, relay_h));
            tokio::time::timeout(Duration::from_secs(20), served)
                .await
                .unwrap()
                .unwrap();
        }
        assert_eq!(
            host.access.admit(from, "", false),
            Err(Refusal::RateLimited),
            "every guess counted"
        );
    }

    /// Regression: a challenge the host could not send counted as a failed
    /// login, though the controller learned nothing: a flaky link got a
    /// legitimate address blocked.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn a_challenge_that_was_not_sent_counts_for_nothing() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: "10.126.126.3".parse().unwrap(),
        };
        for _ in 0..crate::access::FAILS_PER_ADDRESS {
            let (c_end, mut relay_c) = duplex(1 << 16);
            let (mut relay_h, h_end) = duplex(1 << 16);
            let served = tokio::spawn(serve(host.clone(), h_end, from));
            let (id, stop) = begin(&controller, &dialed, Remember::default());
            let c = controller.clone();
            let d = dialed.clone();
            tokio::spawn(async move {
                connect(
                    c,
                    id,
                    stop,
                    c_end,
                    d,
                    zeroize::Zeroizing::new("wrong-guess".into()),
                    vec![Permission::ViewScreen],
                    None,
                )
                .await
            });
            // Frames 1 to 3 pass; the link breaks before the challenge.
            for to_host in [true, false, true] {
                let (from_side, to_side) = if to_host {
                    (&mut relay_c, &mut relay_h)
                } else {
                    (&mut relay_h, &mut relay_c)
                };
                let f = read_frame(from_side).await.unwrap();
                write_frame(to_side, &f).await.unwrap();
            }
            drop((relay_c, relay_h));
            tokio::time::timeout(Duration::from_secs(20), served)
                .await
                .unwrap()
                .unwrap();
        }
        assert_eq!(
            host.access.admit(from, "", false),
            Ok(()),
            "nothing counted"
        );
    }

    /// Regression: the host's Disconnect left the controller's resume
    /// token valid, and a resume skips the password and every question.
    #[test]
    fn a_session_the_host_closed_cannot_be_resumed() {
        use crate::access::{GrantOrigin, ResumeKind};
        let ctx = device("1.0.0");
        let (closed, _) = ctx.sessions.open(Role::Host, "100000002");
        let t = ctx
            .access
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                closed,
            )
            .unwrap();
        ctx.sessions.close(closed).unwrap();
        assert!(ctx.sessions.closing(closed), "refused before it has ended");
        // Even if the closing connection then breaks.
        end_host(&ctx, closed, Some(Failure::Broken));
        assert_eq!(
            ctx.access
                .take_resume(&t, "key-A", None, ResumeKind::Desktop),
            None
        );
        // A connection that only dropped stays resumable.
        let (dropped, _) = ctx.sessions.open(Role::Host, "100000002");
        let t = ctx
            .access
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                dropped,
            )
            .unwrap();
        end_host(&ctx, dropped, Some(Failure::Broken));
        assert!(
            ctx.access
                .take_resume(&t, "key-A", None, ResumeKind::Desktop)
                .is_some()
        );
        // A goodbye leaves nothing to resume.
        let (bye, _) = ctx.sessions.open(Role::Host, "100000002");
        let t = ctx
            .access
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                bye,
            )
            .unwrap();
        end_host(&ctx, bye, None);
        assert_eq!(
            ctx.access
                .take_resume(&t, "key-A", None, ResumeKind::Desktop),
            None
        );
    }

    /// Regression: each of a peer's pings was answered into a queue with no
    /// bound; a peer that never read let it fill memory. Then a bound of
    /// 1024 plaintexts, one per frame acknowledgement or input event, broke
    /// a healthy session after a write stall of about 5 s.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[tokio::test]
    async fn the_urgent_queue_coalesces_and_is_bounded_by_bytes() {
        let (a, mut peer) = local_channels().unwrap();
        let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
        // The writer has not run yet (one thread, no await): nothing leaves.
        // A minute of video at 60 frames a second, pointer moves alike, and
        // a flood of pings take one place each.
        for frame in 0..3600 {
            out.once(&out.pong, &Message::Pong).unwrap();
            out.once(&out.echo, &Message::TestDelay { reply: true })
                .unwrap();
            out.latest(
                &out.received,
                &Message::Received {
                    frame,
                    stream: None,
                },
            )
            .unwrap();
            let x = frame as f32 / 3600.0;
            out.latest(
                &out.cursor,
                &Message::Cursor {
                    x,
                    y: x,
                    visible: true,
                    display: None,
                },
            )
            .unwrap();
        }
        assert_eq!(out.urgent_bytes.load(Ordering::Relaxed), 0);
        // STEP_TIMEOUT of input at 250 events a second and sound at 50
        // packets a second fit.
        let secs = STEP_TIMEOUT.as_secs() as usize;
        let event = json!({"kind": "pointer", "action": "move", "x": 0.5, "y": 0.5});
        for _ in 0..secs * 250 {
            out.json(&Message::Input {
                event: event.clone(),
            })
            .unwrap();
        }
        for _ in 0..secs * 50 {
            out.plain(sound_packet(&[0; 400])).unwrap();
        }
        // A peer that floods on purpose meets the bound.
        let mut sent = 0;
        while out.plain(vec![0; 4096]).is_ok() {
            sent += 1;
            assert!(sent <= URGENT_BYTES / 4096, "the queue has a bound");
        }
        assert!(sent > 0);
        assert!(out.urgent_bytes.load(Ordering::Relaxed) <= URGENT_BYTES);
        // The writer sends each coalesced kind once, the newest.
        let mut plain = vec![0u8; MAX_FRAME];
        let mut got = Vec::new();
        for _ in 0..4 {
            let frame = read_frame(&mut peer.stream).await.unwrap();
            let n = peer.noise.read_message(&frame, &mut plain).unwrap();
            got.push(serde_json::from_slice::<Value>(&plain[..n]).unwrap());
        }
        assert_eq!(got[0]["type"], "pong", "{got:?}");
        assert_eq!(got[2]["type"], "received", "{got:?}");
        assert_eq!(got[2]["frame"], 3599, "the newest acknowledgement");
        assert_eq!(got[3]["type"], "cursor", "{got:?}");
        let next = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&next, &mut plain).unwrap();
        let input: Value = serde_json::from_slice(&plain[..n]).unwrap();
        assert_eq!(
            input["type"], "input",
            "nothing more of the coalesced kinds"
        );
    }

    /// Regression: the peer's `why` (up to 4 MiB) went into the host's log
    /// as it came.
    #[test]
    fn only_known_reasons_for_no_picture_reach_the_log() {
        for (why, logged) in [
            ("waiting", "waiting"),
            ("decode-error", "decode-error"),
            ("stale", "stale"),
            ("", "other"),
            ("x\ninjected log line", "other"),
        ] {
            assert_eq!(picture_why(why), logged);
        }
    }

    /// `wait` returns as soon as the session connects (regression: it
    /// looked every 50 ms).
    #[test]
    fn waiting_for_a_session_wakes_when_it_changes() {
        let sessions = Arc::new(Sessions::default());
        let (id, _) = sessions.open(Role::Controller, "100000002");
        let s = sessions.clone();
        let t = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(100));
            s.update(id, |e| e.state = State::Connected);
        });
        let started = Instant::now();
        let got = sessions.wait(id, Duration::from_secs(30));
        assert_eq!(got["state"], "connected");
        assert!(started.elapsed() < Duration::from_secs(10));
        t.join().unwrap();
        // Ran out: as it then is.
        let (other, _) = sessions.open(Role::Controller, "100000003");
        let got = sessions.wait(other, Duration::from_millis(50));
        assert_eq!(got["state"], "connecting");
    }

    /// A session shares clipboard files only where this process may act on
    /// them (`files::available`: never as root on macOS or Linux).
    #[test]
    fn files_are_shared_only_where_they_are_available() {
        let ctx = device("1.0.0");
        let s = shared(&ctx, &[Permission::Clipboard, Permission::Files]).unwrap();
        assert!(s.text);
        assert_eq!(s.files, crate::files::available());
    }

    /// The length and the frame leave in one write, and read back whole.
    #[tokio::test]
    async fn a_frame_is_written_in_one_piece() {
        let (mut a, mut b) = duplex(1 << 16);
        write_frame(&mut a, b"hello").await.unwrap();
        let mut buf = vec![0u8; 2 + 5];
        buf[2..].copy_from_slice(b"world");
        write_sealed(&mut a, &mut buf, 5).await.unwrap();
        assert_eq!(read_frame(&mut b).await.unwrap(), b"hello");
        assert_eq!(read_frame(&mut b).await.unwrap(), b"world");
    }

    /// Two current peers negotiate hybrid ML-KEM-1024 transport and ML-DSA-65
    /// dual identity authentication, pin each other's post-quantum keys, and
    /// support ML-DSA-65 sign-in keys end to end.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn hybrid_pq_session_negotiates_mlkem1024_and_pins_mldsa65() {
        use super::tests::attempt_with;
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("pqpass99", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let id = attempt_with(
            &host,
            &controller,
            &dialed,
            "pqpass99",
            None,
            vec![Permission::ViewScreen],
        )
        .await;
        let cs = session(&controller, id);
        assert_eq!(cs["state"], "connected", "{cs}");
        assert_eq!(cs["pq"], true, "controller negotiated ML-KEM-1024");
        assert_eq!(
            cs["pq_identity"], true,
            "controller verified host ML-DSA-65"
        );
        let hs_list = host.sessions.list();
        let hs = hs_list
            .as_array()
            .unwrap()
            .iter()
            .find(|s| s["role"] == "host" && s["state"] == "connected")
            .expect("host session");
        assert_eq!(hs["pq"], true, "host negotiated ML-KEM-1024");
        assert_eq!(
            hs["pq_identity"], true,
            "host verified controller ML-DSA-65"
        );
        let known = controller.access.known(&dialed).expect("known host");
        assert_eq!(
            known.pq_key.as_deref(),
            Some(STANDARD.encode(host.identity.pq_public_key()).as_str())
        );
        let ctrl_ed = STANDARD.encode(controller.identity.public_key());
        let trusted = host.access.trusted();
        assert_eq!(
            trusted.get(&ctrl_ed).and_then(|t| t.pq_key.as_deref()),
            Some(
                STANDARD
                    .encode(controller.identity.pq_public_key())
                    .as_str()
            )
        );
        let _ = controller.sessions.close(id);
        // ML-DSA-65 sign-in key admits over a hybrid PQ session without a password.
        let added = crate::keys::add_login(
            controller.access.secrets(),
            "pq-key",
            &STANDARD.encode([0x55u8; 32]),
            Some(crate::keys::KeyType::MlDsa65),
        )
        .unwrap();
        crate::keys::add_authorized(
            host.access.secrets(),
            "pq-key",
            added["public"].as_str().unwrap(),
        )
        .unwrap();
        let id2 = attempt_with(
            &host,
            &controller,
            &dialed,
            "",
            None,
            vec![Permission::ViewScreen],
        )
        .await;
        let cs2 = session(&controller, id2);
        assert_eq!(cs2["state"], "connected", "{cs2}");
        assert_eq!(cs2["pq"], true);
        assert_eq!(
            controller.access.saved(&dialed).key.as_deref(),
            added["id"].as_str()
        );
        let _ = controller.sessions.close(id2);
    }

    /// `require_pq` refuses classical-only peers on both controller and host;
    /// when off, a classical host still connects with `pq == false`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn require_pq_refuses_classical_peer_on_both_sides() {
        // 1. Controller with require_pq = true dialing a classical host (no pq-kem).
        let host = device("0.8.3");
        let controller = device("0.8.4");
        controller.access.set_require_pq(true).unwrap();
        let dialed = host.identity.device_id();
        let (a, mut b) = duplex(1 << 16);
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let dialed_c = dialed.clone();
        let dialing = tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                a,
                dialed_c,
                zeroize::Zeroizing::new("pw".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let f = read_frame(&mut b).await.unwrap();
        hs.read_message(&f, &mut buf).unwrap();
        let legacy_hello = HostHello {
            protocol: PROTOCOL,
            version: "0.8.3".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(host.identity.public_key()),
            signature: sign_static(&host.identity, &my_static),
            features: vec![feature::KEY_LOGIN.into()],
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&legacy_hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        assert!(matches!(dialing.await.unwrap(), Outcome::Done));
        assert!(read_frame(&mut b).await.is_err(), "no frame 3 sent");
        assert_eq!(session(&controller, id)["failure"], "pq-required");

        // 2. Host with require_pq = true receiving a classical controller (plain frame 3).
        let pq_host = device("0.8.4");
        pq_host.access.set_require_pq(true).unwrap();
        let legacy_ctrl = device("0.8.3");
        let (mut a, b) = duplex(1 << 16);
        let h = pq_host.clone();
        let serving = tokio::spawn(async move {
            serve(
                h,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let (mut chs, cstatic) = noise(true).unwrap();
        let mut cbuf = vec![0u8; MAX_FRAME];
        let n = chs.write_message(&[], &mut cbuf).unwrap();
        write_frame(&mut a, &cbuf[..n]).await.unwrap();
        let f2 = read_frame(&mut a).await.unwrap();
        let n = chs.read_message(&f2, &mut cbuf).unwrap();
        let _: HostHello = serde_json::from_slice(&cbuf[..n]).unwrap();
        // Send a plain classical ClientHello without pq_kem/pq_sealed.
        let legacy_client = ClientHello {
            protocol: PROTOCOL,
            version: "0.8.3".into(),
            device_key: STANDARD.encode(legacy_ctrl.identity.public_key()),
            signature: sign_static(&legacy_ctrl.identity, &cstatic),
            want: vec![Permission::ViewScreen].into(),
            requests: None,
            about: None,
            resume: None,
            features: vec![],
            keys: vec![],
            tunnel: None,
            watch: false,
            nanokvm: false,
            moves: false,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = chs
            .write_message(&serde_json::to_vec(&legacy_client).unwrap(), &mut cbuf)
            .unwrap();
        write_frame(&mut a, &cbuf[..n]).await.unwrap();
        let mut transport = Transport::Classical(chs.into_transport_mode().unwrap());
        let f4 = read_frame(&mut a).await.unwrap();
        let n = transport.read_message(&f4, &mut cbuf).unwrap();
        let verdict: Verdict = serde_json::from_slice(&cbuf[..n]).unwrap();
        assert!(!verdict.accepted, "classical controller refused");
        drop(a);
        serving.await.unwrap();
        let list = pq_host.sessions.list();
        assert_eq!(list[0]["failure"], "pq-required", "{list}");
    }

    /// `require_pq` requires both hybrid ML-KEM-1024 (`pq-kem`) and ML-DSA-65
    /// identity authentication (`pq-identity`): a peer that strips
    /// `pq-identity` on an unpinned first connection is refused with
    /// `Failure::PqRequired`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn require_pq_refuses_pq_kem_without_pq_identity() {
        // Controller with require_pq = true dialing a host offering pq-kem but
        // omitting pq_device_key / pq_signature.
        let host = device("0.9.1");
        let controller = device("0.9.1");
        controller.access.set_require_pq(true).unwrap();
        let dialed = host.identity.device_id();
        let (a, mut b) = duplex(1 << 16);
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let dialed_c = dialed.clone();
        let dialing = tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                a,
                dialed_c,
                zeroize::Zeroizing::new("pw".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let f = read_frame(&mut b).await.unwrap();
        hs.read_message(&f, &mut buf).unwrap();
        let kem = crate::pq::EphemeralKem::generate();
        let stripped_hello = HostHello {
            protocol: PROTOCOL,
            version: "0.9.1".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(host.identity.public_key()),
            signature: sign_static(&host.identity, &my_static),
            features: vec![feature::KEY_LOGIN.into(), feature::PQ_KEM.into()],
            name: None,
            pq_kem: Some(PqKemHello {
                alg: crate::pq::KEM_ALG.into(),
                ek: STANDARD.encode(kem.ek_bytes()),
            }),
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&stripped_hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        assert!(matches!(dialing.await.unwrap(), Outcome::Done));
        assert!(read_frame(&mut b).await.is_err(), "no frame 3 sent");
        assert_eq!(session(&controller, id)["failure"], "pq-required");
    }

    /// Once a host's ML-DSA-65 identity key is pinned, stripping it (downgrade)
    /// or presenting a different ML-DSA-65 key is refused as `key-changed`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn pq_identity_downgrade_or_key_change_is_refused() {
        let host = device("0.8.4");
        let controller = device("0.8.4");
        let dialed = host.identity.device_id();
        let host_ed = STANDARD.encode(host.identity.public_key());
        let host_pq = STANDARD.encode(host.identity.pq_public_key());
        controller
            .access
            .pin_host(
                &dialed,
                &host_ed,
                &About::default(),
                "",
                &[],
                Some(&host_pq),
                None,
            )
            .unwrap();
        // Downgrade attempt: same Ed25519 key, pq_device_key omitted.
        let (a, mut b) = duplex(1 << 16);
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let dialing = tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                a,
                d,
                zeroize::Zeroizing::new("pw".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let f = read_frame(&mut b).await.unwrap();
        hs.read_message(&f, &mut buf).unwrap();
        let downgraded = HostHello {
            protocol: PROTOCOL,
            version: "0.8.4".into(),
            source: SOURCE_URL.into(),
            device_key: host_ed,
            signature: sign_static(&host.identity, &my_static),
            features: vec![],
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: None,
            mygo_node_id_sig: None,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&downgraded).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        assert!(matches!(dialing.await.unwrap(), Outcome::KeyChanged));
    }

    /// Multi-display control messages keep protocol-10 wire compatibility
    /// when `stream`/`display` are omitted and round-trip when set.
    #[test]
    fn multi_display_messages_are_backward_compatible_and_round_trip() {
        assert_eq!(
            serde_json::to_value(Message::KeyFrame { stream: None }).unwrap(),
            json!({"type": "key-frame"})
        );
        let kf: Message = serde_json::from_str(r#"{"type":"key-frame"}"#).unwrap();
        assert!(matches!(kf, Message::KeyFrame { stream: None }));
        let kf1: Message = serde_json::from_str(r#"{"type":"key-frame","stream":1}"#).unwrap();
        assert!(matches!(kf1, Message::KeyFrame { stream: Some(1) }));

        assert_eq!(
            serde_json::to_value(Message::Received {
                frame: 7,
                stream: None
            })
            .unwrap(),
            json!({"type": "received", "frame": 7})
        );
        assert_eq!(
            serde_json::to_value(Message::Received {
                frame: 7,
                stream: Some(2)
            })
            .unwrap(),
            json!({"type": "received", "frame": 7, "stream": 2})
        );
        let dw: Message =
            serde_json::from_str(r#"{"type":"displays-watch","indices":[0,2]}"#).unwrap();
        assert!(matches!(dw, Message::DisplaysWatch { indices } if indices == vec![0, 2]));

        assert_eq!(
            serde_json::to_value(Message::Cursor {
                x: 0.5,
                y: 0.25,
                visible: true,
                display: None,
            })
            .unwrap(),
            json!({"type": "cursor", "x": 0.5, "y": 0.25, "visible": true})
        );
        assert_eq!(
            serde_json::to_value(Message::Cursor {
                x: 0.5,
                y: 0.25,
                visible: true,
                display: Some(1),
            })
            .unwrap(),
            json!({"type": "cursor", "x": 0.5, "y": 0.25, "visible": true, "display": 1})
        );
    }

    /// Controller sessions forward `displays-watch` and display-targeted
    /// pointer events to a `multi-display` host, demux `STREAM_CHUNK_TAG`
    /// frames onto `media::Queue` as `packet::STREAM_FRAME`, acknowledge each
    /// stream independently, and forward `cursor.display`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn controller_multiplexes_stream_frames_acks_and_display_input() {
        let (ctrl_end, mut host_peer) = local_channels().unwrap();
        let stop = Arc::new(Notify::new());
        let queue = Arc::new(media::Queue::default());
        // The reader lost a delta just before switching from one display.
        queue.push(vec![media::packet::STATS]);
        queue.pop(Duration::ZERO).unwrap();
        for n in 0..4 {
            queue.push(vec![media::packet::FRAME, 0, n]);
        }
        assert!(queue.waiting_for_key(None));
        let (control_tx, control_rx) = mpsc::channel(32);
        let choices = Arc::new(Mutex::new(Choices::default()));
        let input = Arc::new(InputGate::default());
        input.start();
        let side = Side::Controller {
            queue: queue.clone(),
            control: Arc::new(tokio::sync::Mutex::new(control_rx)),
            choices: choices.clone(),
            input,
            meter: Arc::new(RouteMeter::default()),
            host: Peer {
                features: vec![feature::MULTI_DISPLAY.into()],
            },
        };
        let stopped = stop.clone();
        let task = tokio::spawn(async move { run(ctrl_end, &stopped, side, None).await });

        // Ask to watch displays 0 and 1, and send a display-1 pointer move.
        control_tx
            .send(json!({"type": "displays-watch", "indices": [0, 1]}))
            .await
            .unwrap();
        control_tx
            .send(json!({
                "type": "input",
                "event": {"kind": "pointer", "action": "move", "button": 0, "x": 0.25, "y": 0.75, "display": 1}
            }))
            .await
            .unwrap();

        // Host sends VideoStart + multiplexed STREAM_CHUNK_TAG frames for streams 0 & 1, plus Cursor on display 1.
        host_peer
            .send(&Message::VideoStart(media::VideoStart {
                codec: "raw-rgba".into(),
                width: 64,
                height: 32,
                stream: Some(0),
                ..Default::default()
            }))
            .await
            .unwrap();
        host_peer
            .send(&Message::VideoStart(media::VideoStart {
                codec: "raw-rgba".into(),
                width: 32,
                height: 64,
                stream: Some(1),
                ..Default::default()
            }))
            .await
            .unwrap();
        for c in media::stream_chunks(0, 1, media::KEY_FRAME, 1000, b"frame-zero", MAX_PLAINTEXT) {
            seal(
                &mut host_peer.noise,
                &mut host_peer.buf,
                &mut host_peer.stream,
                &c,
            )
            .await
            .unwrap();
        }
        for c in media::stream_chunks(1, 2, media::KEY_FRAME, 2000, b"frame-one", MAX_PLAINTEXT) {
            seal(
                &mut host_peer.noise,
                &mut host_peer.buf,
                &mut host_peer.stream,
                &c,
            )
            .await
            .unwrap();
        }
        host_peer
            .send(&Message::Cursor {
                x: 0.3,
                y: 0.4,
                visible: true,
                display: Some(1),
            })
            .await
            .unwrap();

        // Drain queue and verify both starts, both STREAM_FRAMEs, and Cursor with display: 1.
        let mut got_starts = Vec::new();
        let mut got_frames = Vec::new();
        let mut got_cursor = None;
        let until = Instant::now() + Duration::from_secs(5);
        while (got_starts.len() < 2 || got_frames.len() < 2 || got_cursor.is_none())
            && Instant::now() < until
        {
            if let Ok(p) = queue.pop(Duration::from_millis(200)) {
                match p[0] {
                    media::packet::VIDEO_START => {
                        let v: media::VideoStart = serde_json::from_slice(&p[1..]).unwrap();
                        got_starts.push(v);
                    }
                    media::packet::STREAM_FRAME => {
                        let stream_id = p[1];
                        let data = p[11..].to_vec();
                        got_frames.push((stream_id, data));
                    }
                    media::packet::CURSOR => {
                        let c: Value = serde_json::from_slice(&p[1..]).unwrap();
                        got_cursor = Some(c);
                    }
                    _ => {}
                }
            }
        }
        assert_eq!(got_starts.len(), 2);
        assert!(
            !queue.waiting_for_key(None),
            "retired single stream kept asking for all displays' keys"
        );
        assert_eq!(got_starts[0].stream, Some(0));
        assert_eq!(got_starts[1].stream, Some(1));
        assert_eq!(
            got_frames,
            vec![(0, b"frame-zero".to_vec()), (1, b"frame-one".to_vec())]
        );
        assert_eq!(got_cursor.unwrap()["display"], 1);

        // Read messages sent from controller to host peer: expect displays-watch, pointer with display:1, and independent stream acks.
        let mut plain = vec![0u8; MAX_FRAME];
        let mut saw_watch = false;
        let mut saw_input = false;
        let mut acks = std::collections::BTreeSet::new();
        let until = Instant::now() + Duration::from_secs(5);
        while (!saw_watch || !saw_input || acks.len() < 2) && Instant::now() < until {
            let Ok(Ok(f)) = tokio::time::timeout(
                Duration::from_millis(200),
                read_frame(&mut host_peer.stream),
            )
            .await
            else {
                continue;
            };
            let n = host_peer.noise.read_message(&f, &mut plain).unwrap();
            if let Ok(v) = serde_json::from_slice::<Value>(&plain[..n]) {
                match v["type"].as_str() {
                    Some("displays-watch") if v["indices"] == json!([0, 1]) => saw_watch = true,
                    Some("input") if v["event"]["display"] == 1 => saw_input = true,
                    Some("received") => {
                        if let (Some(fr), Some(st)) = (v["frame"].as_u64(), v["stream"].as_u64()) {
                            acks.insert((st, fr));
                        }
                    }
                    _ => {}
                }
            }
        }
        assert!(saw_watch, "host received displays-watch");
        assert!(saw_input, "host received display-targeted pointer event");
        assert!(acks.contains(&(0, 1)), "stream 0 acked: {acks:?}");
        assert!(acks.contains(&(1, 2)), "stream 1 acked: {acks:?}");
        assert!(
            choices.lock().unwrap().displays_watch.is_some(),
            "displays-watch choice saved for resume"
        );

        stop.notify_one();
        let _ = task.await;
    }

    #[test]
    fn multi_display_budget_caps_aggregate_and_prioritizes_active_display() {
        let mk = |index: usize| {
            let mut s = video::Source::pattern("retrying", "test");
            s.start.codec = "hevc".into();
            s.start.width = 1920;
            s.start.height = 1080;
            s.start.hardware = true;
            MultiStream {
                index,
                display: video::Display {
                    x: (index as i32) * 1920,
                    y: 0,
                    width: 1920,
                    height: 1080,
                    primary: index == 0,
                },
                source: s,
                frame_no: 0,
                acked: 0,
                key_sent: None,
            }
        };
        let streams: Vec<_> = (0..4).map(mk).collect();
        let single = video::bitrate_kbps_for_fps(1920, 1080, 0.67, "hevc", true, 30);
        let rates = multi_stream_bitrates(&streams, 0.67, 30, None, Some(2));
        let sum: u32 = rates.iter().sum();
        assert!(
            sum <= ((single as f32) * 1.85).ceil() as u32,
            "4 displays capped near 1.8x single: sum={sum} single={single}"
        );
        assert!(
            rates[2] > rates[0] && rates[2] > rates[1] && rates[2] > rates[3],
            "active display 2 gets priority share: {rates:?}"
        );
        // Congestion budget cap bounds total across all streams while keeping 250 kbps floor.
        let capped = multi_stream_bitrates(&streams, 0.67, 30, Some(2_000), Some(1));
        assert!(capped.iter().sum::<u32>() <= 2_050, "{capped:?}");
        assert!(capped.iter().all(|&r| r >= 250));
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn unpinned_no_password_request_minimizes_pre_auth_device_info() {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        controller
            .about
            .lock()
            .unwrap()
            .set(Some("My Laptop"), None)
            .unwrap();
        let dialed = host.identity.device_id();
        let from = Source {
            network: 1,
            ip: std::net::IpAddr::from([10, 0, 0, 2]),
        };
        let (a, b) = duplex(1 << 16);
        let served = tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let stopper = stop.clone();
        let dialed_task = tokio::spawn(async move {
            connect(
                c,
                id,
                stopper,
                a,
                d,
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        let until = Instant::now() + Duration::from_secs(5);
        let req = loop {
            let pending = host.access.pending();
            if let Some(first) = pending.as_array().and_then(|arr| arr.first()).cloned() {
                break first;
            }
            assert!(Instant::now() < until, "confirmation never arrived");
            tokio::time::sleep(Duration::from_millis(20)).await;
        };
        assert_eq!(req["about"]["name"], "My Laptop");
        assert_eq!(req["about"]["maker"], "", "maker omitted before pinning");
        assert_eq!(req["about"]["model"], "", "model omitted before pinning");
        assert_eq!(req["about"]["os"], "", "os omitted before pinning");
        host.access
            .decide(req["id"].as_u64().unwrap(), None)
            .unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(5), dialed_task).await;
        let _ = tokio::time::timeout(Duration::from_secs(5), served).await;
    }

    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn disabling_key_or_tightening_grants_revokes_auto_grant_resume() {
        let host = device("1.0.0");
        host.access
            .set_password_grants(vec![Permission::ViewScreen, Permission::Files])
            .unwrap();
        let controller = device("1.0.1");
        let key_id = login_tests::pair(&host, &controller, [0x77u8; 32], "work-laptop");
        let dialed = host.identity.device_id();

        // First connection admitted automatically by ML-DSA-65 sign-in key.
        let from = Source {
            network: 1,
            ip: std::net::IpAddr::from([10, 0, 0, 3]),
        };
        let (c_end, h_end) = duplex(1 << 16);
        let (mut relay_c, host_side) = (c_end, h_end);
        let served = tokio::spawn(serve(host.clone(), host_side, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let s = stop.clone();
        // Run controller through a disconnectable proxy so we can force a drop and grab Outcome::Lost.
        let (c_inner, mut proxy_c) = duplex(1 << 16);
        let (cut_tx, mut cut_rx) = tokio::sync::oneshot::channel::<()>();
        let bridge = tokio::spawn(async move {
            tokio::select! {
                _ = &mut cut_rx => {}
                _ = tokio::io::copy_bidirectional(&mut proxy_c, &mut relay_c) => {}
            }
        });
        let conn_task = tokio::spawn(async move {
            connect(
                c,
                id,
                s,
                c_inner,
                d,
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen, Permission::Files],
                None,
            )
            .await
        });
        let until = Instant::now() + Duration::from_secs(5);
        while session(&controller, id)["state"] != "connected" && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(session(&controller, id)["state"], "connected");

        // Disable the authorized key on the host, then cut the link.
        crate::keys::set_authorized(host.access.secrets(), &key_id, true).unwrap();
        host.access.prune_invalid_resumes();
        let _ = cut_tx.send(());
        let _ = bridge.await;
        let _ = tokio::time::timeout(Duration::from_secs(5), served).await;
        let Outcome::Lost { token, .. } = tokio::time::timeout(Duration::from_secs(5), conn_task)
            .await
            .unwrap()
            .unwrap()
        else {
            panic!("expected Outcome::Lost with resume token");
        };

        // Resuming with the previously issued token MUST NOT auto-admit: it
        // falls through to fresh login (where the disabled key is ignored and
        // host asks for confirmation instead of silently resuming).
        let (c2, h2) = duplex(1 << 16);
        let served2 = tokio::spawn(serve(host.clone(), h2, from));
        let (id2, stop2) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        let s2 = stop2.clone();
        let resume_task = tokio::spawn(async move {
            connect(
                c,
                id2,
                s2,
                c2,
                d,
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen, Permission::Files],
                Some(token),
            )
            .await
        });
        let until = Instant::now() + Duration::from_secs(5);
        let ask_id = loop {
            if let Some(first) = host
                .access
                .pending()
                .as_array()
                .and_then(|a| a.first())
                .and_then(|v| v["id"].as_u64())
            {
                break first;
            }
            assert!(
                Instant::now() < until,
                "revoked auto-grant token must not resume without confirmation"
            );
            tokio::time::sleep(Duration::from_millis(20)).await;
        };
        host.access.decide(ask_id, None).unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(5), resume_task).await;
        let _ = tokio::time::timeout(Duration::from_secs(5), served2).await;
    }

    /// Reproducible end-to-end encrypted Kyokai session streaming benchmark
    /// (`cargo test --release -p kyokai-core streambench -- --ignored --nocapture`).
    /// Exercises real Noise transport, Out priority writer, adaptive chunking,
    /// DeliveryControl byte/age pacing, VideoQoS, frame acks and concurrent
    /// reverse input over rate-limited/delayed pipes.
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    #[ignore = "streaming performance benchmark; run by hand in release"]
    async fn streambench() {
        async fn shaper(
            mut src: tokio::io::ReadHalf<DuplexStream>,
            mut dst: tokio::io::WriteHalf<DuplexStream>,
            one_way: Duration,
            rate_bps: u64,
        ) {
            use tokio::io::{AsyncReadExt, AsyncWriteExt};
            let mut buf = vec![0u8; 16 * 1024];
            let mut next_free = Instant::now();
            let mut queue: std::collections::VecDeque<(Instant, Vec<u8>)> =
                std::collections::VecDeque::new();
            loop {
                let next_due = queue
                    .front()
                    .map(|(t, _)| tokio::time::Instant::from_std(*t));
                tokio::select! {
                    biased;
                    () = async {
                        match next_due {
                            Some(t) => tokio::time::sleep_until(t).await,
                            None => std::future::pending().await,
                        }
                    } => {
                        if let Some((_, chunk)) = queue.pop_front()
                            && dst.write_all(&chunk).await.is_err()
                        {
                            return;
                        }
                    }
                    res = src.read(&mut buf), if queue.len() < 256 => {
                        match res {
                            Ok(0) | Err(_) => return,
                            Ok(n) => {
                                let now = Instant::now();
                                let serial = if rate_bps > 0 {
                                    Duration::from_secs_f64((n as f64 * 8.0) / rate_bps as f64)
                                } else {
                                    Duration::ZERO
                                };
                                let depart = next_free.max(now) + serial;
                                next_free = depart;
                                queue.push_back((depart + one_way, buf[..n].to_vec()));
                            }
                        }
                    }
                }
            }
        }

        let scenarios: &[(&str, u64, u64, u32)] = &[
            ("lan_2ms_unlim", 1, 0, 120),
            ("limited_40ms_12m", 20, 12_000_000, 60),
            ("narrow_40ms_4m", 20, 4_000_000, 60),
            ("high_rtt_230ms_3m", 115, 3_000_000, 60),
        ];
        let run_secs = std::env::var("STREAMBENCH_SECONDS")
            .ok()
            .and_then(|s| s.parse::<u64>().ok())
            .unwrap_or(8);

        for &(name, one_way_ms, rate_bps, want_fps) in scenarios {
            let (host_end, s_host) = duplex(1 << 18);
            let (ctrl_end, s_ctrl) = duplex(1 << 18);
            let (hr, hw) = tokio::io::split(s_host);
            let (cr, cw) = tokio::io::split(s_ctrl);
            let one_way = Duration::from_millis(one_way_ms);
            let fwd = tokio::spawn(shaper(hr, cw, one_way, rate_bps));
            let rev = tokio::spawn(shaper(cr, hw, one_way, rate_bps));

            // Real Noise transport channels over the shaped link.
            let (mut ni, _) = noise(true).unwrap();
            let (mut nr, _) = noise(false).unwrap();
            let (mut b1, mut b2) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
            let n = ni.write_message(&[], &mut b1).unwrap();
            nr.read_message(&b1[..n], &mut b2).unwrap();
            let n = nr.write_message(&[], &mut b1).unwrap();
            ni.read_message(&b1[..n], &mut b2).unwrap();
            let n = ni.write_message(&[], &mut b1).unwrap();
            nr.read_message(&b1[..n], &mut b2).unwrap();
            let host_ch = Channel {
                stream: host_end,
                noise: Transport::Classical(nr.into_transport_mode().unwrap()),
                buf: b2,
            };
            let ctrl_ch = Channel {
                stream: ctrl_end,
                noise: Transport::Classical(ni.into_transport_mode().unwrap()),
                buf: b1,
            };

            let host = device("1.3.0");
            let ctrl = device("1.3.0");
            let host_stop = Arc::new(Notify::new());
            let ctrl_stop = Arc::new(Notify::new());
            let h_side = Side::Host {
                video: true,
                sound: false,
                input: false,
                access: host.access.clone(),
                says_no_picture: true,
                compact_ctrl: true,
                path: None,
                kvm: None,
            };
            let (cid, _) = begin(&ctrl, &host.identity.device_id(), Remember::default());
            let c_side = ctrl
                .sessions
                .side(cid, vec![Permission::ViewScreen])
                .unwrap();
            let (queue, ctrl_tx) = ctrl.sessions.media(cid).unwrap();

            let hs = host_stop.clone();
            let h_task = tokio::spawn(async move { run(host_ch, &hs, h_side, None).await });
            let cs = ctrl_stop.clone();
            let c_task = tokio::spawn(async move { run(ctrl_ch, &cs, c_side, None).await });

            // Ask for the synthetic placeholder stream at want_fps.
            let _ = ctrl_tx
                .send(json!({"type": "codecs", "decode": ["none"], "i444": []}))
                .await;
            let _ = ctrl_tx
                .send(json!({"type": "quality", "preset": "balanced", "fps": want_fps, "i444": false}))
                .await;

            let start = Instant::now();
            let mut gaps_ms = Vec::<u64>::new();
            let mut last_at: Option<Instant> = None;
            let mut frames = 0u64;
            let mut total_bytes = 0u64;
            let mut last_stats: Option<Value> = None;
            let mut queue_samples = Vec::<u64>::new();
            let mut delay_samples = Vec::<u64>::new();
            while start.elapsed() < Duration::from_secs(run_secs) {
                match queue.pop(Duration::from_millis(50)) {
                    Ok(p) if p.first() == Some(&media::packet::FRAME) => {
                        let now = Instant::now();
                        frames += 1;
                        total_bytes += p.len() as u64;
                        if let Some(prev) = last_at {
                            gaps_ms.push(now.duration_since(prev).as_millis() as u64);
                        }
                        last_at = Some(now);
                    }
                    Ok(p) if p.first() == Some(&media::packet::STATS) => {
                        if let Ok(v) = serde_json::from_slice::<Value>(&p[1..]) {
                            if let Some(qms) = v["queue_ms"].as_u64() {
                                queue_samples.push(qms);
                            }
                            if let Some(dms) = v["delay_ms"].as_u64()
                                && dms > 0
                            {
                                delay_samples.push(dms);
                            }
                            last_stats = Some(v);
                        }
                    }
                    _ => {}
                }
            }
            ctrl_stop.notify_one();
            host_stop.notify_one();
            let _ = tokio::time::timeout(Duration::from_secs(2), c_task).await;
            let _ = tokio::time::timeout(Duration::from_secs(2), h_task).await;
            fwd.abort();
            rev.abort();

            gaps_ms.sort_unstable();
            queue_samples.sort_unstable();
            delay_samples.sort_unstable();
            let pct = |xs: &[u64], p: usize| -> u64 {
                if xs.is_empty() {
                    0
                } else {
                    xs[(xs.len() * p / 100).min(xs.len() - 1)]
                }
            };
            let stalls = gaps_ms.iter().filter(|&&g| g > 200).count();
            let stats_str = last_stats
                .map(|v| {
                    format!(
                        "delay p50={} p95={} max={}ms queue p95={}ms fps={} sent={}kbps wire={}kbps pacing={}kbps",
                        pct(&delay_samples, 50),
                        pct(&delay_samples, 95),
                        delay_samples.last().copied().unwrap_or(0),
                        pct(&queue_samples, 95),
                        v["fps"],
                        v["sent_bitrate"].as_u64().unwrap_or(0) / 1000,
                        v["wire_bitrate"].as_u64().unwrap_or(0) / 1000,
                        v["pacing_kbps"].as_u64().unwrap_or(0),
                    )
                })
                .unwrap_or_default();
            println!(
                "streambench {name:<18} | frames {frames:4} ({:.1} fps, {:.2} Mbit/s) | gap p50 {:3} p99 {:4} max {:4} ms stalls>200ms {stalls:2} | {stats_str}",
                frames as f64 / run_secs as f64,
                total_bytes as f64 * 8.0 / run_secs as f64 / 1_000_000.0,
                pct(&gaps_ms, 50),
                pct(&gaps_ms, 99),
                gaps_ms.last().copied().unwrap_or(0),
            );
        }
    }

    /// Opens loopback QUIC streams with the test handshake and paired media
    /// keys so each direction can fail independently of the other streams.
    async fn desktop_quic_ends() -> [(Channel<Box<dyn crate::transport::Io>>, ActiveMedia); 2] {
        use crate::transport::{ChannelKeys, UdpHub};
        let sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let addr = sock.local_addr().unwrap();
        let server = UdpHub::from_os(sock, true).unwrap();
        let client = UdpHub::from_os(
            tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap(),
            false,
        )
        .unwrap();
        let (link, peer) = tokio::join!(
            async {
                let mut link = client
                    .connect_quic(addr, Duration::from_secs(3))
                    .await
                    .unwrap();
                link.control.write_all(b"open").await.unwrap();
                link
            },
            tokio::time::timeout(Duration::from_secs(5), server.accept())
        );
        let (mut peer, _) = peer.unwrap().unwrap();
        peer.control.read_exact(&mut [0; 4]).await.unwrap();
        let (opened, other) = tokio::join!(
            link.media.unwrap().activate(false),
            peer.media.unwrap().activate(true)
        );
        let aux = ActiveMedia {
            opened: opened.unwrap(),
            keys: ChannelKeys::derive(false, &[7; 32], b"control", None),
        };
        let mut other = other.unwrap();
        other._hub = Some(server);
        let keys = ChannelKeys::derive(true, &[7; 32], b"control", None);
        let (controller, host) = super::tests::raw_channels();
        let ch = Channel {
            stream: link.control,
            noise: controller.noise,
            buf: controller.buf,
        };
        let host = Channel {
            stream: peer.control,
            noise: host.noise,
            buf: host.buf,
        };
        [
            (ch, aux),
            (
                host,
                ActiveMedia {
                    opened: other,
                    keys,
                },
            ),
        ]
    }

    /// A healthy control stream cannot repair a terminated video stream.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn long_session_video_eof_with_live_control_reports_a_broken_connection() {
        use crate::transport::TransportKind;
        let [(ch, aux), (mut host, mut other)] = desktop_quic_ends().await;
        let (_tx, rx) = mpsc::channel(4);
        let queue: Arc<media::Queue> = Arc::default();
        let side = Side::controller(
            queue.clone(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            Arc::default(),
            Arc::default(),
            Peer::default(),
            Arc::default(),
        );
        let session = tokio::spawn(async move {
            run_with_media(
                ch,
                &Notify::new(),
                side,
                None,
                TransportKind::Quic,
                Some(aux),
            )
            .await
        });
        let mut sealed = Vec::new();
        for chunk in media::chunks(1, media::KEY_FRAME, 1, b"picture", MAX_PLAINTEXT) {
            other.keys.video.seal(&chunk, &mut sealed).unwrap();
            write_frame(&mut other.opened.video_tx, &sealed)
                .await
                .unwrap();
        }
        host.send(&Message::TestDelay { reply: false })
            .await
            .unwrap();
        tokio::time::timeout(Duration::from_secs(5), async {
            let (mut ack, mut echo) = (false, false);
            while !ack || !echo {
                match host.recv::<Message>().await.unwrap() {
                    Message::Received {
                        frame: 1,
                        stream: None,
                    } => ack = true,
                    Message::TestDelay { reply: true } => echo = true,
                    Message::Ping => host.send(&Message::Pong).await.unwrap(),
                    _ => {}
                }
            }
        })
        .await
        .expect("video and control must both work first");
        other.opened.video_tx.shutdown().await.unwrap();
        let started = Instant::now();
        let mut echoes = 0;
        let mut probes = tokio::time::interval(Duration::from_millis(100));
        tokio::select! {
            result = session => assert!(matches!(result.unwrap(), Err(Failure::Broken))),
            () = async {
                loop {
                    probes.tick().await;
                    if host.send(&Message::TestDelay { reply: false }).await.is_err() { break; }
                    match host.recv::<Message>().await {
                        Ok(Message::TestDelay { reply: true }) => echoes += 1,
                        Ok(Message::Ping) => { let _ = host.send(&Message::Pong).await; }
                        Ok(_) => {}
                        Err(_) => break,
                    }
                }
                std::future::pending::<()>().await
            } => unreachable!(),
            _ = tokio::time::sleep(Duration::from_secs(2)) => panic!("video EOF went unnoticed for 2 s with {echoes} live control echoes"),
        }
        eprintln!("video EOF reported after {:?}", started.elapsed());
        while let Ok(p) = queue.pop(Duration::ZERO) {
            assert_ne!(
                p[0],
                media::packet::FRAME,
                "stale video remained for the resume"
            );
        }
    }

    /// Losing the video writer after a frame fills the budget must surface
    /// the failure even when no further frame can reach the writer.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn desktop_video_writer_failure_with_no_room_for_another_send() {
        use crate::transport::TransportKind;
        let [(mut controller, _peer), (ch, mut aux)] = desktop_quic_ends().await;
        let (writer, mut stalled) = duplex(1);
        aux.opened.video_tx = Box::new(writer);
        let side = Side::Host {
            video: true,
            sound: false,
            input: false,
            access: device("1.0.0").access.clone(),
            says_no_picture: true,
            compact_ctrl: false,
            path: None,
            kvm: None,
        };
        let session = tokio::spawn(async move {
            run_with_media(
                ch,
                &Notify::new(),
                side,
                None,
                TransportKind::Quic,
                Some(aux),
            )
            .await
        });
        // No common codec selects the synthetic raw pattern. Leave the first
        // write blocked and wait until the host reports a frame in flight.
        controller
            .send(&Message::Codecs {
                decode: vec!["none".into()],
                i444: vec![],
            })
            .await
            .unwrap();
        tokio::time::timeout(Duration::from_secs(6), async {
            stalled.read_u8().await.unwrap();
            loop {
                match controller.recv::<Message>().await.unwrap() {
                    Message::Stats { frames, .. } if frames > 0 => break,
                    Message::TestDelay { reply: false } => controller
                        .send(&Message::TestDelay { reply: true })
                        .await
                        .unwrap(),
                    Message::Ping => controller.send(&Message::Pong).await.unwrap(),
                    _ => {}
                }
            }
        })
        .await
        .expect("control stalled behind a blocked video writer");
        drop(stalled);
        let result = tokio::time::timeout(Duration::from_secs(2), session)
            .await
            .expect("host waited for an impossible ACK")
            .unwrap();
        assert!(matches!(result, Err(Failure::Broken)));
    }

    /// A one-way failure can leave cursor datagrams and peer pings coming
    /// while none of our control pings gets an answer. The dialer must be
    /// told to move on before EasyTier's own peer timeout.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn desktop_one_way_traffic_cannot_mask_a_failed_control_path() {
        use crate::transport::TransportKind;
        let [(ch, aux), (mut host, other)] = desktop_quic_ends().await;
        let ActiveMedia {
            opened: other,
            mut keys,
        } = other;
        let (_tx, rx) = mpsc::channel(4);
        let meter = Arc::new(RouteMeter::default());
        let side = Side::controller(
            Arc::default(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            Arc::default(),
            Arc::default(),
            Peer {
                features: vec![feature::MOVE.into()],
            },
            meter.clone(),
        );
        let stop = Notify::new();
        let session = run_with_media(ch, &stop, side, None, TransportKind::Quic, Some(aux));
        let inbound = async {
            loop {
                let cursor = media::encode_cursor(0.4, 0.3, true, None);
                let _ = other.dgram_tx.send(keys.dgram.seal(&cursor).unwrap());
                host.send(&Message::Ping).await.unwrap();
                tokio::time::sleep(Duration::from_millis(100)).await;
            }
        };
        tokio::select! {
            result = session => assert!(matches!(result, Err(Failure::Broken))),
            () = inbound => unreachable!(),
            _ = tokio::time::sleep(Duration::from_secs(5)) => panic!("one-way traffic hid the failed return path"),
        }
        assert!(
            meter.silent.load(Ordering::Relaxed),
            "dialer must drop the failed link"
        );
    }

    /// A single-stream TCP session must not treat an inbound video stream as
    /// proof that the reverse control path works. The controller must detect a
    /// missing pong even while the host keeps sending pictures.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn tcp_inbound_video_cannot_mask_a_failed_control_path() {
        let (ch, mut peer) = super::tests::raw_channels();
        let (_tx, rx) = mpsc::channel(4);
        let meter = Arc::new(RouteMeter::default());
        let input = Arc::new(InputGate::default());
        let side = Side::controller(
            Arc::default(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            Arc::default(),
            input.clone(),
            Peer {
                features: vec![feature::MOVE.into()],
            },
            meter.clone(),
        );
        let stop = Notify::new();
        let session = run(ch, &stop, side, None);
        tokio::pin!(session);
        peer.send(&Message::Stats {
            delay_ms: 0,
            fps: 30,
            bitrate: 1_000_000,
            encode_ms: 1,
            frames: 1,
            video: "live".into(),
            sent_bitrate: 1_000_000,
            wire_bitrate: 1_000_000,
            queue_ms: 0,
            transport: "tcp".into(),
            underlay: "direct-ip".into(),
            loss_pct: 0.0,
            fec_active: false,
            pacing_kbps: 0,
        })
        .await
        .unwrap();
        let inbound = tokio::spawn(async move {
            let mut frame = 1u32;
            loop {
                for chunk in media::chunks(frame, media::KEY_FRAME, 0, b"picture", MAX_PLAINTEXT) {
                    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &chunk)
                        .await
                        .unwrap();
                }
                frame = frame.wrapping_add(1);
                tokio::time::sleep(Duration::from_millis(50)).await;
            }
        });
        let until = Instant::now() + Duration::from_millis(2600);
        while !input.paused() && Instant::now() < until {
            tokio::select! {
                result = &mut session => panic!("session ended before input paused: {result:?}"),
                _ = tokio::time::sleep(Duration::from_millis(50)) => {}
            }
        }
        assert!(
            input.paused(),
            "video traffic hid the missing control return"
        );
        assert_eq!(
            input.write(&crate::input::Event::Text { text: "x".into() }, || true),
            -3,
            "input was accepted after the reverse path stalled"
        );
        let result = tokio::time::timeout(Duration::from_secs(5), &mut session)
            .await
            .expect("session did not detect the failed return path");
        assert!(matches!(result, Err(Failure::Broken)));
        inbound.abort();
        assert!(
            meter.silent.load(Ordering::Relaxed),
            "dialer must drop the failed TCP link"
        );
    }

    /// A delayed TCP control reply must not make a healthy video stream
    /// reconnect to a slower route. The input gate still pauses until the
    /// delayed pong confirms the return path.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn tcp_queued_video_does_not_trigger_a_false_reconnect() {
        let (ch, mut peer) = super::tests::raw_channels();
        let (_tx, rx) = mpsc::channel(4);
        let input = Arc::new(InputGate::default());
        let side = Side::controller(
            Arc::default(),
            Arc::new(tokio::sync::Mutex::new(rx)),
            Arc::default(),
            input.clone(),
            Peer {
                features: vec![feature::MOVE.into()],
            },
            Arc::default(),
        );
        peer.send(&Message::Stats {
            delay_ms: 0,
            fps: 30,
            bitrate: 1_000_000,
            encode_ms: 1,
            frames: 1,
            video: "live".into(),
            sent_bitrate: 1_000_000,
            wire_bitrate: 1_000_000,
            queue_ms: 0,
            transport: "tcp".into(),
            underlay: "direct-ip".into(),
            loss_pct: 0.0,
            fec_active: false,
            pacing_kbps: 0,
        })
        .await
        .unwrap();
        let (mut peer_read, mut peer_write) = tokio::io::split(peer.stream);
        let mut peer_noise = peer.noise;
        let ping_seen = Arc::new(Notify::new());
        let ping_seen_peer = ping_seen.clone();
        let peer_task = tokio::spawn(async move {
            let mut read_buf = vec![0u8; MAX_FRAME];
            let mut write_buf = vec![0u8; MAX_FRAME];
            let mut pings = 0;
            loop {
                let incoming = read_frame(&mut peer_read).await.unwrap();
                let n = peer_noise.read_message(&incoming, &mut read_buf).unwrap();
                if matches!(
                    serde_json::from_slice::<Message>(&read_buf[..n]).unwrap(),
                    Message::Ping
                ) {
                    pings += 1;
                    if pings == 1 {
                        continue;
                    }
                    ping_seen_peer.notify_one();
                    for chunk in media::chunks(1, media::KEY_FRAME, 0, b"picture", MAX_PLAINTEXT) {
                        let n = peer_noise.write_message(&chunk, &mut write_buf).unwrap();
                        write_frame(&mut peer_write, &write_buf[..n]).await.unwrap();
                    }
                    tokio::time::sleep(Duration::from_millis(2500)).await;
                    let pong = serde_json::to_vec(&Message::Pong).unwrap();
                    let n = peer_noise.write_message(&pong, &mut write_buf).unwrap();
                    write_frame(&mut peer_write, &write_buf[..n]).await.unwrap();
                }
            }
        });
        let stop = Notify::new();
        let session = run(ch, &stop, side, None);
        tokio::pin!(session);
        tokio::select! {
            _ = ping_seen.notified() => {}
            result = &mut session => panic!("session ended before the delayed control reply: {result:?}"),
        }
        tokio::time::sleep(Duration::from_millis(1700)).await;
        assert!(input.paused(), "input stayed open before the delayed pong");
        tokio::select! {
            result = &mut session => panic!("queued video caused a reconnect: {result:?}"),
            _ = tokio::time::sleep(Duration::from_millis(1200)) => {}
        }
        stop.notify_one();
        let result = tokio::time::timeout(Duration::from_secs(2), &mut session)
            .await
            .expect("session did not stop after the test");
        assert!(result.is_ok(), "session ended with {result:?}");
        peer_task.abort();
    }

    /// Full end-to-end authenticated PQ Kyokai sessions running over both QUIC
    /// (BBR + multi-stream + RFC 9221 datagrams) and pure-Rust KCP-Turbo ARQ
    /// sharing one UDP port: verifies handshake, ML-KEM-1024 + ML-DSA-65 auth,
    /// auxiliary Video/Bulk/Datagram channel derivation, compact ACKs, frames,
    /// and transport telemetry in `Message::Stats`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn full_pq_sessions_run_over_quic_and_kcp_on_one_udp_hub() {
        let srv_sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let srv_addr = srv_sock.local_addr().unwrap();
        let srv_hub = crate::transport::UdpHub::from_os(srv_sock, true).unwrap();

        let host = device("1.3.1");
        host.access
            .set_password_grants(vec![Permission::ViewScreen, Permission::ControlInput])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("secret-pass-1234", &host.identity.public_key())
            .unwrap();
        let host_id = host.identity.device_id();

        let host_srv = host.clone();
        let accept_hub = srv_hub.clone();
        let server_loop = tokio::spawn(async move {
            for _ in 0..2 {
                if let Some((link, from)) = accept_hub.accept().await {
                    let h = host_srv.clone();
                    tokio::spawn(serve_link(
                        h,
                        link,
                        Source {
                            network: 0,
                            ip: from.ip(),
                        },
                    ));
                }
            }
        });

        for want_kind in [
            crate::transport::TransportKind::Quic,
            crate::transport::TransportKind::Kcp,
        ] {
            let ctrl = device("1.3.1");
            let cli_sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
            let cli_hub = crate::transport::UdpHub::from_os(cli_sock, false).unwrap();
            let link = match want_kind {
                crate::transport::TransportKind::Quic => cli_hub
                    .connect_quic(srv_addr, Duration::from_secs(4))
                    .await
                    .unwrap(),
                crate::transport::TransportKind::Kcp => cli_hub
                    .connect_kcp(srv_addr, Duration::from_secs(4))
                    .await
                    .unwrap(),
                crate::transport::TransportKind::Tcp => unreachable!(),
            };
            assert_eq!(link.kind, want_kind);

            let (cid, stop) = begin(&ctrl, &host_id, Remember::default());
            let (queue, ctrl_tx) = ctrl.sessions.media(cid).unwrap();
            let c_task = tokio::spawn(connect_link(
                ctrl.clone(),
                cid,
                stop.clone(),
                link,
                host_id.clone(),
                zeroize::Zeroizing::new("secret-pass-1234".into()),
                vec![Permission::ViewScreen, Permission::ControlInput],
                None,
            ));

            // Wait until `Sessions::side` has marked the session `Connected`
            // (after `Side::controller` drains pre-connect control messages)
            // before requesting the headless `no-codec` test pattern; sending
            // earlier lets `Side::controller` discard the request and leaves a
            // static headless Windows desktop emitting only 1 initial keyframe.
            let conn_deadline = Instant::now() + Duration::from_secs(4);
            while Instant::now() < conn_deadline {
                if ctrl
                    .sessions
                    .inner
                    .lock()
                    .unwrap()
                    .1
                    .iter()
                    .any(|e| e.id == cid && e.state == State::Connected)
                {
                    break;
                }
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            let _ = ctrl_tx
                .send(json!({"type": "codecs", "decode": ["none"], "i444": []}))
                .await;

            let deadline = Instant::now() + Duration::from_secs(10);
            let mut in_pattern = false;
            let mut got_frames = 0usize;
            let mut got_transport = String::new();
            while Instant::now() < deadline
                && (!in_pattern || got_frames < 3 || got_transport.is_empty())
            {
                match queue.pop(Duration::from_millis(100)) {
                    Ok(p) if p.first() == Some(&media::packet::VIDEO_START) => {
                        if let Ok(v) = serde_json::from_slice::<Value>(&p[1..])
                            && v["codec"].as_str() == Some("raw-rgba")
                        {
                            in_pattern = true;
                        }
                    }
                    Ok(p) if p.first() == Some(&media::packet::FRAME) && in_pattern => {
                        got_frames += 1;
                    }
                    Ok(p) if p.first() == Some(&media::packet::STATS) => {
                        if let Ok(v) = serde_json::from_slice::<Value>(&p[1..])
                            && let Some(t) = v["transport"].as_str()
                            && !t.is_empty()
                        {
                            got_transport = t.to_string();
                        }
                    }
                    _ => {}
                }
            }
            stop.notify_one();
            let _ = tokio::time::timeout(Duration::from_secs(3), c_task).await;
            assert!(
                in_pattern && got_frames >= 3,
                "{want_kind:?}: expected >= 3 raw-rgba frames over multi-channel link, got {got_frames} (in_pattern={in_pattern})"
            );
            assert_eq!(
                got_transport,
                want_kind.as_str(),
                "{want_kind:?}: stats should report active transport"
            );
        }
        server_loop.abort();
    }

    /// Dual-signed unified 16-hex `NodeID` handshake:
    /// - Upgraded host & controller authenticate with dual Ed25519 + ML-DSA-65
    ///   `mygo_node_id` bindings; controller dials by 16-hex `NodeID`, host
    ///   surfaces controller's verified 16-hex `NodeID` in sessions & trusted_devices.
    /// - Legacy `<= v1.5.4` peers without `mygo_node_id` interoperate when dialed
    ///   by 9-digit ID, and fail with `WrongDevice` when dialed by 16-hex `NodeID`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn unified_node_id_handshake_and_legacy_v10_interop() {
        let host = device("1.6.0");
        let controller = device("1.6.0");
        let host_nid = "e4a91c087b3d2f10";
        let ctrl_nid = "a1b2c3d4e5f60708";
        host.identity.set_node_id(Some(host_nid)).unwrap();
        controller.identity.set_node_id(Some(ctrl_nid)).unwrap();
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("pw-dual-id", &host.identity.public_key())
            .unwrap();

        // 1. Upgraded controller dials upgraded host by 16-hex NodeID.
        let (a, b) = tokio::io::duplex(1 << 16);
        let h = host.clone();
        let srv = tokio::spawn(async move {
            serve(
                h,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let (cid, stop) = begin(&controller, host_nid, Remember::default());
        let c = controller.clone();
        let run = tokio::spawn(async move {
            connect(
                c,
                cid,
                stop.clone(),
                a,
                host_nid.into(),
                zeroize::Zeroizing::new("pw-dual-id".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        for _ in 0..200 {
            if session(&controller, cid)["state"] == "connected" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert_eq!(session(&controller, cid)["state"], "connected");
        assert_eq!(session(&controller, cid)["device_id"], host_nid);
        // Host sees controller's verified 16-hex NodeID in sessions and trusted_devices.
        let host_sessions = host.sessions.list();
        assert_eq!(host_sessions[0]["device_id"], ctrl_nid);
        let ctrl_key = STANDARD.encode(controller.identity.public_key());
        let trusted = host.access.trusted();
        assert_eq!(trusted[&ctrl_key].device_id, ctrl_nid);
        assert_eq!(
            trusted[&ctrl_key].legacy_id.as_deref(),
            Some(controller.identity.device_id().as_str())
        );
        // Controller pinned host under 16-hex NodeID with legacy_id recorded.
        let known = controller.access.known(host_nid).unwrap();
        assert_eq!(
            known.legacy_id.as_deref(),
            Some(host.identity.device_id().as_str())
        );
        controller.sessions.close(cid).unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(2), run).await;
        let _ = tokio::time::timeout(Duration::from_secs(2), srv).await;

        // 2. Dialing a legacy host (no mygo_node_id) by 16-hex NodeID fails WrongDevice,
        //    while dialing it by 9-digit legacy ID succeeds.
        let legacy_host = device("1.5.4");
        legacy_host
            .access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        legacy_host
            .access
            .slots
            .lock()
            .unwrap()
            .set_temporary("pw-legacy", &legacy_host.identity.public_key())
            .unwrap();
        let (a, b) = tokio::io::duplex(1 << 16);
        let lh = legacy_host.clone();
        tokio::spawn(async move {
            serve(
                lh,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let (cid2, stop2) = begin(&controller, "1111222233334444", Remember::default());
        let outcome = connect(
            controller.clone(),
            cid2,
            stop2,
            a,
            "1111222233334444".into(),
            zeroize::Zeroizing::new("pw-legacy".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await;
        assert!(matches!(outcome, Outcome::WrongDevice));

        let legacy_id = legacy_host.identity.device_id();
        let (a, b) = tokio::io::duplex(1 << 16);
        let lh = legacy_host.clone();
        let srv2 = tokio::spawn(async move {
            serve(
                lh,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let (cid3, stop3) = begin(&controller, &legacy_id, Remember::default());
        let c3 = controller.clone();
        let lid3 = legacy_id.clone();
        let run3 = tokio::spawn(async move {
            connect(
                c3,
                cid3,
                stop3,
                a,
                lid3,
                zeroize::Zeroizing::new("pw-legacy".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        for _ in 0..200 {
            if session(&controller, cid3)["state"] == "connected" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert_eq!(session(&controller, cid3)["state"], "connected");
        controller.sessions.close(cid3).unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(2), run3).await;
        let _ = tokio::time::timeout(Duration::from_secs(2), srv2).await;

        // 3. Un-upgraded controller (no mygo_node_id) connects to upgraded host;
        //    host falls back to 9-digit legacy ID cleanly.
        let legacy_ctrl = device("1.5.4");
        let (a, b) = tokio::io::duplex(1 << 16);
        let h2 = host.clone();
        let srv3 = tokio::spawn(async move {
            serve(
                h2,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let host_legacy = host.identity.device_id();
        let (cid4, stop4) = begin(&legacy_ctrl, &host_legacy, Remember::default());
        let lc = legacy_ctrl.clone();
        let hl = host_legacy.clone();
        let run4 = tokio::spawn(async move {
            connect(
                lc,
                cid4,
                stop4,
                a,
                hl,
                zeroize::Zeroizing::new("pw-dual-id".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        for _ in 0..200 {
            if session(&legacy_ctrl, cid4)["state"] == "connected" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert_eq!(session(&legacy_ctrl, cid4)["state"], "connected");
        let lc_key = STANDARD.encode(legacy_ctrl.identity.public_key());
        assert_eq!(
            host.access.trusted()[&lc_key].device_id,
            legacy_ctrl.identity.device_id()
        );
        legacy_ctrl.sessions.close(cid4).unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(2), run4).await;
        let _ = tokio::time::timeout(Duration::from_secs(2), srv3).await;
    }

    /// Any tampering, stripping, or partial encoding of `mygo_node_id` or its
    /// Ed25519 / ML-DSA-65 static signatures is strictly rejected as `Broken`.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn node_id_signature_tampering_or_pq_stripping_is_rejected() {
        let host = device("1.6.0");
        let real_nid = "e4a91c087b3d2f10";
        host.identity.set_node_id(Some(real_nid)).unwrap();

        enum Tamper {
            WrongNodeId,
            BadEdSig,
            MissingEdSig,
            BadPqSig,
            MissingPqSigWithPqKey,
            AllZeroNodeId,
        }
        for case in [
            Tamper::WrongNodeId,
            Tamper::BadEdSig,
            Tamper::MissingEdSig,
            Tamper::BadPqSig,
            Tamper::MissingPqSigWithPqKey,
            Tamper::AllZeroNodeId,
        ] {
            let (a, mut b) = tokio::io::duplex(1 << 16);
            let h = host.clone();
            tokio::spawn(async move {
                let (mut hs, my_static) = noise(false).unwrap();
                let mut buf = vec![0u8; MAX_FRAME];
                let f = read_frame(&mut b).await.unwrap();
                hs.read_message(&f, &mut buf).unwrap();
                let kem = crate::pq::EphemeralKem::generate();
                let ek = kem.ek_bytes().to_vec();
                let (mut nid, mut ed_sig, mut pq_sig) =
                    sign_node_id(&h.identity, &my_static, &ek, true);
                match case {
                    Tamper::WrongNodeId => nid = Some("ffffffffffffffff".into()),
                    Tamper::BadEdSig => {
                        let mut raw = STANDARD.decode(ed_sig.unwrap()).unwrap();
                        raw[0] ^= 0xff;
                        ed_sig = Some(STANDARD.encode(raw));
                    }
                    Tamper::MissingEdSig => ed_sig = None,
                    Tamper::BadPqSig => {
                        let mut raw = STANDARD.decode(pq_sig.unwrap()).unwrap();
                        raw[0] ^= 0xff;
                        pq_sig = Some(STANDARD.encode(raw));
                    }
                    Tamper::MissingPqSigWithPqKey => pq_sig = None,
                    Tamper::AllZeroNodeId => nid = Some("0000000000000000".into()),
                }
                let hello = HostHello {
                    protocol: PROTOCOL,
                    version: "1.6.0".into(),
                    source: SOURCE_URL.into(),
                    device_key: STANDARD.encode(h.identity.public_key()),
                    signature: sign_static(&h.identity, &my_static),
                    features: our_features(),
                    name: None,
                    pq_kem: Some(PqKemHello {
                        alg: crate::pq::KEM_ALG.into(),
                        ek: STANDARD.encode(&ek),
                    }),
                    pq_device_key: Some(STANDARD.encode(h.identity.pq_public_key())),
                    pq_signature: Some(sign_pq_static(&h.identity, &my_static, &ek)),
                    mygo_node_id: nid,
                    mygo_node_id_sig: ed_sig,
                    mygo_node_id_pq_sig: pq_sig,
                };
                let n = hs
                    .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
                    .unwrap();
                write_frame(&mut b, &buf[..n]).await.unwrap();
            });
            assert_eq!(identify(a).await, Err(Failure::Broken));
        }
    }

    /// Controller in-place promotion during `connect_link`: a host previously
    /// pinned under its 9-digit legacy ID with saved password and SSH creds
    /// upgrades to a 16-hex `NodeID`; dialing by EITHER the new 16-hex `NodeID`
    /// (with empty password -> uses promoted saved password!) or the old 9-digit
    /// ID promotes cleanly without splitting pins or credentials.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn controller_promotes_legacy_known_host_in_place_on_connect() {
        let host = device("1.6.0");
        let controller = device("1.6.0");
        let old_id = host.identity.device_id();
        let new_id = "e4a91c087b3d2f10";
        host.identity.set_node_id(Some(new_id)).unwrap();
        host.access
            .set_password_grants(vec![Permission::ViewScreen])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("saved-pw-999", &host.identity.public_key())
            .unwrap();

        // Seed legacy 1.5 controller state under old 9-digit ID.
        let host_ed = STANDARD.encode(host.identity.public_key());
        let host_pq = STANDARD.encode(host.identity.pq_public_key());
        controller
            .access
            .pin_host(
                &old_id,
                &host_ed,
                &About::default(),
                "192.168.1.99",
                &[feature::TUNNEL.into()],
                Some(&host_pq),
                None,
            )
            .unwrap();
        controller
            .access
            .save_password(&old_id, "saved-pw-999")
            .unwrap();
        controller
            .access
            .save_credentials(
                &old_id,
                crate::tunnel::Service::Ssh,
                crate::access::Credentials {
                    method: "password".into(),
                    user: "dev".into(),
                    host_key: "ssh-ed25519 TEST".into(),
                    ..Default::default()
                },
            )
            .unwrap();

        // Dial the upgraded host by its NEW 16-hex NodeID with empty password:
        // connect_link matches the pinned Ed25519+ML-DSA-65 key, promotes old_id -> new_id
        // in-place, and authenticates seamlessly with the promoted saved password!
        let (a, b) = tokio::io::duplex(1 << 16);
        let h = host.clone();
        let srv = tokio::spawn(async move {
            serve(
                h,
                b,
                Source {
                    network: 0,
                    ip: std::net::IpAddr::from([127, 0, 0, 1]),
                },
            )
            .await
        });
        let (cid, stop) = begin(&controller, new_id, Remember::default());
        let c = controller.clone();
        let run = tokio::spawn(async move {
            connect(
                c,
                cid,
                stop,
                a,
                new_id.into(),
                zeroize::Zeroizing::new(String::new()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        for _ in 0..200 {
            if session(&controller, cid)["state"] == "connected" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        assert_eq!(session(&controller, cid)["state"], "connected");
        assert_eq!(controller.access.recent().len(), 1);
        assert_eq!(controller.access.recent()[0].0, new_id);
        assert_eq!(
            controller.access.recent()[0].1.legacy_id.as_deref(),
            Some(old_id.as_str())
        );
        assert_eq!(
            controller.access.saved(new_id).ssh.unwrap().host_key,
            "ssh-ed25519 TEST"
        );
        assert_eq!(
            controller
                .access
                .promoted_ids()
                .get(&old_id)
                .map(String::as_str),
            Some(new_id)
        );
        controller.sessions.close(cid).unwrap();
        let _ = tokio::time::timeout(Duration::from_secs(2), run).await;
        let _ = tokio::time::timeout(Duration::from_secs(2), srv).await;
    }

    /// Anti-grinding (`takes_verdict`): when dialing an unpinned 16-hex `NodeID`
    /// with a typed password, a fake host that accepts immediately without
    /// proving OPAQUE is refused as `WrongDevice` and never pinned.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn unpinned_node_id_dial_enforces_takes_verdict() {
        let fake = device("1.6.0");
        let fake_nid = "deadbeefcafebabe";
        fake.identity.set_node_id(Some(fake_nid)).unwrap();
        let controller = device("1.6.0");
        let (a, mut b) = tokio::io::duplex(1 << 16);
        let f = fake.clone();
        tokio::spawn(async move {
            let (mut hs, my_static) = noise(false).unwrap();
            let mut buf = vec![0u8; MAX_FRAME];
            let frame = read_frame(&mut b).await.unwrap();
            hs.read_message(&frame, &mut buf).unwrap();
            let (nid, ed_sig, _) = sign_node_id(&f.identity, &my_static, &[], false);
            let hello = HostHello {
                protocol: PROTOCOL,
                version: "1.6.0".into(),
                source: SOURCE_URL.into(),
                device_key: STANDARD.encode(f.identity.public_key()),
                signature: sign_static(&f.identity, &my_static),
                features: vec![feature::NODE_ID.into()],
                name: None,
                pq_kem: None,
                pq_device_key: None,
                pq_signature: None,
                mygo_node_id: nid,
                mygo_node_id_sig: ed_sig,
                mygo_node_id_pq_sig: None,
            };
            let n = hs
                .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
                .unwrap();
            write_frame(&mut b, &buf[..n]).await.unwrap();
            let frame = read_frame(&mut b).await.unwrap();
            hs.read_message(&frame, &mut buf).unwrap();
            let mut ch = Channel {
                stream: b,
                noise: Transport::Classical(hs.into_transport_mode().unwrap()),
                buf,
            };
            // Accept immediately without proving OPAQUE password.
            let _ = ch
                .send(&Verdict {
                    accepted: true,
                    granted: vec![Permission::ViewScreen],
                    reason: None,
                    resume: None,
                    about: None,
                    via: Some(Via::Password),
                    key: None,
                    media_key: None,
                    direct_endpoints: None,
                })
                .await;
        });
        let (cid, stop) = begin(&controller, fake_nid, Remember::default());
        let outcome = connect(
            controller.clone(),
            cid,
            stop,
            a,
            fake_nid.into(),
            zeroize::Zeroizing::new("real-password".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await;
        assert!(matches!(outcome, Outcome::WrongDevice));
        assert!(controller.access.known(fake_nid).is_none());
    }

    /// Direct endpoints are exchanged strictly AFTER authentication (never on
    /// refusal), sync as `"auto"` routes without touching `"manual"` routes
    /// (including EasyTier & Tailscale IPs and `*.ts.net`/`*.et.net` domains
    /// even when Host runs EasyTier MyGo Assistant and Controller does not),
    /// and clear when the host disables `by_address.on` across sessions and
    /// authenticated status watches.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn direct_endpoints_sync_only_after_auth_and_clear_when_disabled() {
        let host = device("1.6.2");
        let controller = device("1.6.2");
        let host_id = host.identity.device_id();
        let src = |ip: &str| Source {
            network: 1,
            ip: ip.parse().unwrap(),
        };
        host.access
            .set_password_grants(vec![Permission::ViewScreen, Permission::SeeStatus])
            .unwrap();
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("correct-pass", &host.identity.public_key())
            .unwrap();
        // Host advertises LAN, .local, Tailscale IP + *.ts.net, EasyTier IP + *.et.net,
        // and *.mygo.internal alongside forbidden entries that must be stripped.
        host.access.set_local_direct_endpoints(vec![
            "10.22.33.44:47310".into(),
            "100.64.22.10:47310".into(),
            "workstation.local:47310".into(),
            "workstation.tail12345.ts.net:47310".into(),
            "workstation.et.net:47310".into(),
            "workstation.home.mygo.internal:47310".into(),
            "127.0.0.1:47310".into(),
            "198.18.0.5:47310".into(),
            "100.100.100.1:47310".into(),
            "100.100.100.2:47310".into(),
            "100.100.100.53:47310".into(),
            "et.net".into(),
            "tail12345.ts.net".into(),
            "mygo.internal".into(),
        ]);
        host.access
            .set_by_address(crate::access::ByAddress {
                on: true,
                ranges: crate::access::DEFAULT_BY_ADDRESS_RANGES
                    .map(String::from)
                    .to_vec(),
                announced: "https://home.example.com:54321/path".into(),
            })
            .unwrap();

        // 1. Wrong password: refused -> zero endpoints leaked or recorded.
        let (a, b) = tokio::io::duplex(1 << 16);
        let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.1")));
        let (cid, stop) = begin(&controller, &host_id, Remember::default());
        let _ = connect(
            controller.clone(),
            cid,
            stop,
            a,
            host_id.clone(),
            zeroize::Zeroizing::new("wrong-pass".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await;
        h_task.abort();
        assert!(controller.access.known(&host_id).is_none());

        // 2. Correct password: host accepts and shares clean direct endpoints
        //    (including Tailscale 100.x + *.ts.net and EasyTier 10.x + *.et.net);
        //    controller without Assistant records them as "auto" routes.
        let (a, b) = tokio::io::duplex(1 << 16);
        let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.2")));
        let (cid, stop) = begin(&controller, &host_id, Remember::default());
        let stop_later = stop.clone();
        let c_task = tokio::spawn(connect(
            controller.clone(),
            cid,
            stop,
            a,
            host_id.clone(),
            zeroize::Zeroizing::new("correct-pass".into()),
            vec![Permission::ViewScreen],
            None,
        ));
        // Wait for OPAQUE handshake & Verdict to settle (debug Argon2id may take > 1s).
        for _ in 0..300 {
            if controller
                .access
                .known(&host_id)
                .is_some_and(|h| !h.routes.is_empty())
            {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        let _ = controller.sessions.close(cid);
        stop_later.notify_one();
        let _ = tokio::time::timeout(Duration::from_secs(2), c_task).await;
        h_task.abort();

        let known = controller.access.known(&host_id).expect("pinned host");
        let addrs: Vec<(&str, &str)> = known
            .routes
            .iter()
            .map(|r| (r.address.as_str(), r.source_name()))
            .collect();
        assert_eq!(
            addrs,
            vec![
                ("10.22.33.44", "auto"),
                ("100.64.22.10", "auto"),
                ("workstation.local", "auto"),
                ("workstation.tail12345.ts.net", "auto"),
                ("workstation.et.net", "auto"),
                ("workstation.home.mygo.internal", "auto"),
                ("home.example.com:54321", "auto"),
            ]
        );

        // Add a manual route; connect an authenticated status watch while
        // by_address is still on, wait for a live sample, then turn off
        // by_address on host -> live watch Sample clears auto routes while
        // manual route survives!
        controller
            .access
            .set_routes(
                &host_id,
                Some("https://manual.example.org:47310/x"),
                None,
                None,
            )
            .unwrap();
        controller.watching.expect(&host_id);
        let (a, b) = tokio::io::duplex(1 << 16);
        let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.3")));
        let (wid, wstop) = begin_as(&controller, &host_id, Remember::default(), Kind::Watch);
        let wstop_later = wstop.clone();
        let w_task = tokio::spawn(connect(
            controller.clone(),
            wid,
            wstop,
            a,
            host_id.clone(),
            zeroize::Zeroizing::new("correct-pass".into()),
            vec![Permission::SeeStatus],
            None,
        ));
        // Wait for the authenticated watch to deliver at least one sample.
        let has_sample = || {
            controller.watching.list().as_array().is_some_and(|rows| {
                rows.iter()
                    .any(|v| v["device_id"] == host_id && v["sample"].is_object())
            })
        };
        for _ in 0..300 {
            if has_sample() {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        assert!(has_sample());
        host.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        for _ in 0..300 {
            if controller
                .access
                .known(&host_id)
                .is_some_and(|h| h.routes.len() == 1)
            {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        let _ = controller.sessions.close(wid);
        wstop_later.notify_one();
        let _ = tokio::time::timeout(Duration::from_secs(2), w_task).await;
        h_task.abort();

        let after = controller.access.known(&host_id).expect("still pinned");
        assert_eq!(after.routes.len(), 1);
        assert_eq!(after.routes[0].address, "manual.example.org");
        assert_eq!(after.routes[0].source_name(), "manual");
    }
}
