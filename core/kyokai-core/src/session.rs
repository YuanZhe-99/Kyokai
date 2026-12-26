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

mod video_recovery;
use video_recovery::{KEY_AGAIN, Recovery, key_due, key_in_flight, recovery};
#[cfg(test)]
use video_recovery::{PROBE_MAX, REOPEN_PAUSE};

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
    /// Discovery route used by this attempt, separate from persisted manual addresses.
    endpoint: Option<crate::net::AssistantEndpointKey>,
    route_accepted: bool,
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
            endpoint: None,
            route_accepted: false,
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
    /// Keeps a simulated device's state until the last context owner leaves.
    #[cfg(test)]
    pub(crate) test_dir: Option<tests::TestDir>,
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
            e.route_accepted = true;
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
pub fn dials(
    ctx: &Ctx,
    id: u64,
    address: &str,
    network: u64,
    route_kind: &str,
    endpoint: Option<crate::net::AssistantEndpointKey>,
) {
    ctx.sessions.update(id, |e| {
        e.address = address.to_owned();
        e.network = network;
        e.route_kind = route_kind.to_owned();
        e.endpoint = endpoint;
        e.route_accepted = false;
    });
}

/// Whether the authenticated host accepted this specific connection attempt.
pub fn route_accepted(ctx: &Ctx, id: u64) -> bool {
    ctx.sessions
        .inner
        .lock()
        .is_ok_and(|s| s.1.iter().any(|e| e.id == id && e.route_accepted))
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

/// Manual address, transport kind, discovery endpoint and round trip in milliseconds.
pub(crate) type CurrentRoute = (
    String,
    String,
    Option<crate::net::AssistantEndpointKey>,
    u32,
);

/// Read a controller's current route without persisting its discovery address.
pub(crate) fn route_now(ctx: &Ctx, id: u64) -> Option<CurrentRoute> {
    let s = ctx.sessions.inner.lock().ok()?;
    let e = s.1.iter().find(|e| e.id == id)?;
    Some((
        e.address.clone(),
        e.route_kind.clone(),
        e.endpoint.clone(),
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
mod legacy;

#[cfg(test)]
mod compat_tests;

#[cfg(test)]
pub(crate) mod tests;

/// Sign-in with keys (doc/en-us/identity-and-access.md, "Keys").
#[cfg(test)]
mod login_tests;

/// Tunnels to a host's own services (doc/en-us/remote-services.md).
#[cfg(test)]
mod tunnel_tests;

/// Quiet status watchers (doc/en-us/remote-desktop.md, "Host status").
#[cfg(all(test, any(windows, target_os = "macos", target_os = "linux")))]
mod nanokvm_tests;

#[cfg(test)]
mod watch_tests;

/// Refusals over a connection that loses what it has not sent when it
/// closes, as EasyTier's data plane does.
#[cfg(test)]
mod refusal_tests;

/// Device routes (doc/en-us/networking.md, "Routes").
#[cfg(test)]
mod route_tests;

#[cfg(test)]
mod hardening_tests;
