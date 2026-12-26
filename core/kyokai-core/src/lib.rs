//! The Kyokai core: the native library that the GUI and the engine load with
//! purego (doc/en-us/architecture.md, "FFI").
//!
//! The C ABI takes and returns integers and pointers only. Requests and
//! results are JSON documents: `kyokai_start` and `kyokai_call` write a
//! response `{"ok": true, "result": …}` or `{"ok": false, "error": "…"}` into a
//! buffer the core allocates, which the caller hands back to `kyokai_free`.

mod aac_eld;
#[cfg(not(target_os = "macos"))]
mod aac_eld_sw;
#[cfg(not(target_os = "macos"))]
mod aac_eld_tables;
mod about;
mod access;
mod agent;
#[cfg(target_os = "android")]
mod android;
mod annexb;
mod audio;
mod auth;
mod backup;
mod clipboard;
mod convert;
mod decode;
mod diag;
#[cfg(any(windows, target_os = "macos"))]
mod display_mode;
mod external;
#[cfg(target_os = "linux")]
mod ff;
mod files;
mod identity;
mod input;
mod kcp;
mod keyboard;
mod keys;
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
mod kvm;
#[cfg(test)]
mod linkbench;
#[cfg(target_os = "linux")]
mod linux;
#[cfg(target_os = "macos")]
mod mac;
mod media;
#[cfg(windows)]
mod mf;
mod net;
#[cfg_attr(target_os = "android", path = "android/opus.rs")]
mod opus;
mod password;
mod pointer;
mod power;
mod pq;
#[cfg(windows)]
mod privacy;
mod session;
mod socks5;
#[cfg_attr(target_os = "android", path = "android/soft.rs")]
mod soft;
mod store;
mod system;
#[cfg(test)]
mod testproxy;
#[cfg(test)]
mod threenode;
mod transport;
mod tunnel;
#[cfg(target_os = "linux")]
mod va;
mod video;
#[cfg(target_os = "macos")]
mod vt;
mod watch;
#[cfg(target_os = "linux")]
mod wayland;

use serde::Deserialize;
use serde_json::{Value, json};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

/// Version of the C ABI. Hosts compare it with their own before any other
/// call; changing an export's signature or meaning bumps it.
pub const ABI_VERSION: u32 = 11;

/// The running core: what `kyokai_start` set up, until `kyokai_stop`.
struct Core {
    generation: u64,
    /// What the core started with, to rebuild it after a restore or reset.
    cfg: StartConfig,
    state_dir: PathBuf,
    persistence: store::Persistence,
    /// Identity, access state and sessions, shared with the session tasks.
    ctx: Arc<session::Ctx>,
    password: password::Temporary,
    network: net::Network,
    /// Whether legacy AI files or API keys from an earlier 1.x version remain
    /// on this device, until the user chooses to clean them up.
    legacy_ai: AtomicBool,
    /// Watches the Linux Secret Service while secrets are `Denied` and reopens
    /// the store without prompting once the keyring unlocks.
    #[cfg(target_os = "linux")]
    _unlock_watch: Option<store::UnlockWatch>,
}

/// Names of legacy AI state files and directories created by Kyokai 1.1.x and
/// earlier inside `state_dir`.
const LEGACY_AI_FILES: [&str; 2] = ["ai.json", "ai-tasks.json"];
const LEGACY_AI_DIR: &str = "ai-conversations";

/// Returns whether a secret name is a legacy AI provider API key (`ai.*.key`).
fn is_legacy_ai_key(name: &str) -> bool {
    name.starts_with("ai.") && name.ends_with(".key")
}

/// Checks whether legacy AI files, conversation directories, or API keys exist
/// in `state_dir` or `secrets`.
/// Returns: true if any legacy AI artifact is present.
fn detect_legacy_ai(state_dir: &Path, secrets: &store::Secrets) -> bool {
    if secrets.names().iter().any(|n| is_legacy_ai_key(n)) {
        return true;
    }
    if LEGACY_AI_FILES
        .iter()
        .any(|name| state_dir.join(name).exists())
    {
        return true;
    }
    state_dir.join(LEGACY_AI_DIR).exists()
}

/// Removes legacy AI provider API keys from `secrets` and legacy AI files and
/// conversation history from `state_dir`.
/// Returns: Ok(()) when every existing legacy artifact has been removed.
/// Side effects: deletes `ai.*.key` secrets and removes `ai.json`,
/// `ai-tasks.json`, and `ai-conversations/` under `state_dir`.
fn clear_legacy_ai(state_dir: &Path, secrets: &store::Secrets) -> Result<(), String> {
    for name in secrets.names() {
        if is_legacy_ai_key(&name) {
            secrets.remove(&name)?;
        }
    }
    for name in LEGACY_AI_FILES {
        let path = state_dir.join(name);
        if let Err(e) = std::fs::remove_file(&path)
            && e.kind() != std::io::ErrorKind::NotFound
        {
            return Err(format!("removing {name}: {e}"));
        }
    }
    let convs = state_dir.join(LEGACY_AI_DIR);
    if let Err(e) = std::fs::remove_dir_all(&convs)
        && e.kind() != std::io::ErrorKind::NotFound
    {
        return Err(format!("removing {LEGACY_AI_DIR}: {e}"));
    }
    Ok(())
}

impl Core {
    /// Replaces the temporary password and its OPAQUE record.
    fn new_password(&mut self) -> Result<(), String> {
        let password = password::Temporary::generate();
        self.ctx
            .access
            .slots
            .lock()
            .map_err(|_| "access state poisoned")?
            .set_temporary(password.reveal(), &self.ctx.identity.public_key())?;
        self.password = password;
        self.ctx.access.note_temp_password_changed();
        Ok(())
    }
}

/// A `session.connect` request.
#[derive(Deserialize)]
struct Connect {
    device_id: String,
    /// Dial this address (IP address or domain name) alone, typed for this
    /// connection; the device there must prove to be `device_id`, and the
    /// known host keeps the address.
    #[serde(default)]
    address: Option<String>,
    /// The route: `auto`, `network` or one of the host's addresses; absent,
    /// the one chosen for the host (doc/en-us/networking.md, "Routes").
    #[serde(default)]
    route: Option<String>,
    password: zeroize::Zeroizing<String>,
    #[serde(default)]
    want: Vec<access::Permission>,
    /// Keep the password for this host after a login it accepts.
    #[serde(default)]
    remember: bool,
    /// The computer wired to the host's NanoKVM USB instead of its desktop
    /// (`want` is then `use-nanokvm` alone); to this device's own ID, its
    /// own NanoKVM, opened here (`session::local_kvm`).
    #[serde(default)]
    nanokvm: bool,
    /// Opening this device's own NanoKVM ends a controller's session of it.
    #[cfg_attr(target_os = "android", allow(dead_code))]
    #[serde(default)]
    take_over: bool,
}

/// A `request.decide` answer to a host confirmation.
#[derive(Deserialize)]
struct Decide {
    id: u64,
    allow: bool,
    #[serde(default)]
    permissions: Vec<access::Permission>,
}

static CORE: Mutex<Option<Core>> = Mutex::new(None);

/// Held across a change to the running core's secrets and across any
/// rebuild of the core (`set_permanent`, `replace_identity`, `start_over`,
/// `reopen_store`), so that a rebuild never drops a change that reported
/// success and two rebuilds never interleave. Taken before CORE, never
/// while holding it; the slow parts (Argon2id, the Keychain's prompt) run
/// under it, CORE's lock stays short.
static REBUILD: Mutex<()> = Mutex::new(());

/// Takes REBUILD (it guards no data, so a poisoned lock is still good).
fn rebuilding() -> std::sync::MutexGuard<'static, ()> {
    REBUILD.lock().unwrap_or_else(|e| e.into_inner())
}

/// What the media and tunnel paths of controller sessions need, apart from
/// CORE so that a long hold of the core's lock (a status, a store export)
/// never stalls a session's video, input or tunnel. Set whenever CORE gets
/// a core, cleared before it loses one.
static MEDIA: std::sync::RwLock<Option<Media>> = std::sync::RwLock::new(None);

/// The sessions and the network runtime of the running core, for MEDIA.
#[derive(Clone)]
struct Media {
    sessions: Arc<session::Sessions>,
    rt: tokio::runtime::Handle,
}

/// Points MEDIA at `core`'s sessions and runtime, or at none.
fn set_media(core: Option<&Core>) {
    let media = core.map(|c| Media {
        sessions: c.ctx.sessions.clone(),
        rt: c.network.handle(),
    });
    if let Ok(mut m) = MEDIA.write() {
        *m = media;
    }
}

/// The running core's sessions and runtime, without CORE's lock.
fn media() -> Option<Media> {
    MEDIA.read().ok()?.clone()
}

/// What the host passes to `kyokai_start`.
#[derive(Clone, Deserialize)]
struct StartConfig {
    /// Product version of the host binary (internal/version).
    version: String,
    /// Directory of this installation's state: secrets, identity.
    state_dir: PathBuf,
    /// Name of a development profile, which keys the OS credential store
    /// entry so a second instance on one machine stays apart.
    #[serde(default)]
    profile: String,
    /// Deterministic 16-lowercase-hex MyGo unified `NodeID` supplied by the
    /// Go host (`MyGo-Network/nodeid`). Legacy callers omit it.
    #[serde(default)]
    node_id: Option<String>,
    /// Local hardware maker and model from the engine. Legacy callers omit them.
    #[serde(default)]
    hardware: Option<(String, String)>,
    /// When the engine is the privileged helper: the kyokai-svc it starts
    /// as the session agent in the console session (Windows), or the socket
    /// its LaunchAgent connects to (macOS).
    #[serde(default)]
    agent: Option<PathBuf>,
    /// Linux root engine's key, unsealed in-process by the Go host.
    #[cfg(target_os = "linux")]
    #[serde(default)]
    helper_key: Option<zeroize::Zeroizing<String>>,
    /// Android: the secrets store's key (base64 of 32 bytes), which the app
    /// keeps under the Android Keystore; without it secrets stay in memory.
    #[cfg(target_os = "android")]
    #[serde(default)]
    master_key: Option<zeroize::Zeroizing<String>>,
    /// Android: the app's cache folder, where clipboard files the hosts
    /// copied are received.
    #[cfg(target_os = "android")]
    #[serde(default)]
    cache_dir: Option<PathBuf>,
}

/// A request to `kyokai_call`.
#[derive(Deserialize)]
struct Call {
    method: String,
    #[serde(default)]
    params: Value,
}

/// Returns the C ABI version, the first call every host makes.
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_abi_version() -> u32 {
    ABI_VERSION
}

/// Starts the core with a JSON `StartConfig`.
/// Inputs: `cfg`/`cfg_len` — the UTF-8 JSON, borrowed for the call.
/// Returns: 0, with a JSON response (the status) written to `*out`/`*out_len`,
/// which the caller frees with `kyokai_free`; -1 when the arguments are
/// unusable (nothing is written).
/// Side effects: creates the state directory, reads or creates the device
/// identity, generates a temporary password.
///
/// # Safety
/// `cfg` points to `cfg_len` readable bytes; `out` and `out_len` are valid
/// for writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_start(
    cfg: *const u8,
    cfg_len: usize,
    out: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    #[cfg(windows)]
    {
        use windows::Win32::UI::HiDpi::{
            DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2, SetProcessDpiAwarenessContext,
        };
        // Ensure headless `kyokai-svc` and helper processes observe physical
        // pixels on HiDPI displays instead of virtualized 96-DPI coordinates.
        // SAFETY: process-wide DPI awareness query/set is safe to call early;
        // returns an error harmlessly if the manifest or GUI already set it.
        let _ =
            unsafe { SetProcessDpiAwarenessContext(DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2) };
    }
    // SAFETY: forwarded from this function's contract.
    unsafe {
        exchange(cfg, cfg_len, out, out_len, |input| {
            start(input).map(|()| status(false))
        })
    }
}

/// Enables or disables OS-level relative pointer grab for 3D gaming mouse input.
/// Inputs: `window_handle` — native window handle (`HWND` / `NSWindow*`);
/// `grab` — non-zero to lock, `0` to release.
/// Returns: `0` on success, `-1` if unsupported or failed.
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_pointer_grab(window_handle: usize, grab: u32) -> i32 {
    if pointer::grab(window_handle, grab != 0) {
        0
    } else {
        -1
    }
}

/// Reads and resets the accumulated relative pointer delta `(dx, dy)` in pixels
/// while pointer grab is active.
/// Inputs: `dx`, `dy` — caller-owned output pointers written on success.
/// Returns: `0` when grabbed and written, `-1` when not grabbed or null pointer.
///
/// # Safety
/// `dx` and `dy` must be valid, aligned, non-null pointers for `i32` writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_pointer_read(dx: *mut i32, dy: *mut i32) -> i32 {
    if dx.is_null() || dy.is_null() {
        return -1;
    }
    let Some((x, y)) = pointer::read() else {
        return -1;
    };
    // SAFETY: caller guarantees `dx` and `dy` are valid aligned pointers.
    unsafe {
        *dx = x;
        *dy = y;
    }
    0
}

/// Answers one JSON `Call` (`{"method": …, "params": …}`).
/// Returns: as `kyokai_start`.
///
/// # Safety
/// As `kyokai_start`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_call(
    req: *const u8,
    req_len: usize,
    out: *mut *mut u8,
    out_len: *mut usize,
) -> i32 {
    // SAFETY: forwarded from this function's contract.
    unsafe { exchange(req, req_len, out, out_len, call) }
}

/// Stops the core, dropping its in-memory secrets. Calling it twice is
/// harmless.
/// Side effects: sessions end first, each connected one with a goodbye its
/// peer acknowledged (waiting up to GOODBYE_WAIT).
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_stop() {
    let _ = catch_unwind(|| {
        // Every session says goodbye first, so the other device ends it at
        // once instead of waiting for the connection to time out (an ended
        // session's goodbye was acknowledged, or its wait ran out).
        let ctx = CORE
            .lock()
            .ok()
            .and_then(|c| c.as_ref().map(|c| c.ctx.clone()));
        if let Some(ctx) = ctx
            && ctx.sessions.any_connected()
        {
            ctx.sessions.close_all();
            let until = std::time::Instant::now() + GOODBYE_WAIT;
            while ctx.sessions.any_connected() && std::time::Instant::now() < until {
                std::thread::sleep(std::time::Duration::from_millis(20));
            }
        }
        if let Ok(mut core) = CORE.lock() {
            set_media(None);
            *core = None;
        }
    });
}

/// How long stopping waits for the sessions' goodbyes.
const GOODBYE_WAIT: std::time::Duration = std::time::Duration::from_secs(1);

/// Waits for the next media packet of a controller session, for the GUI
/// (doc/en-us/architecture.md, "FFI"); a tunnel's session gives its bytes as
/// packet 14.
/// Inputs: `buf`/`cap` — memory the caller owns, written by the core.
/// Returns: the packet's length; -1 when `timeout_ms` passed without one;
/// -2 when the session's media ended or there is no such session; -3 when
/// the packet does not fit `cap` (it is dropped).
///
/// # Safety
/// `buf` is valid for `cap` bytes of writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_media_read(
    session: u64,
    buf: *mut u8,
    cap: usize,
    timeout_ms: u32,
) -> i64 {
    let wait = std::time::Duration::from_millis(timeout_ms.into());
    let got = catch_unwind(|| {
        // A tunnel's bytes (packet 14).
        if let Some(read) = tunnel_read(session, wait) {
            return Some(read);
        }
        // Never the core's lock (MEDIA): a long hold of it must not stall
        // the picture.
        let queue = media()?.sessions.media(session).map(|(q, _)| q)?;
        Some(queue.pop(std::time::Duration::from_millis(timeout_ms.into())))
    });
    let packet = match got {
        Ok(Some(Ok(p))) => p,
        Ok(Some(Err(media::Empty::Timeout))) => return -1,
        _ => return -2,
    };
    if buf.is_null() || packet.len() > cap {
        return -3;
    }
    // SAFETY: the caller guarantees `cap` writable bytes; `packet.len() <= cap`.
    unsafe { std::ptr::copy_nonoverlapping(packet.as_ptr(), buf, packet.len()) };
    packet.len() as i64
}

/// Passes one packet from the GUI to a controller session: a control message
/// (`media::packet::CONTROL` + JSON) for the host, or a tunnel's bytes
/// (packet 14), which always wait for room.
/// Inputs: `ptr`/`len` — the packet, borrowed for the call.
/// Returns: 0; -1 for a malformed packet; -2 when there is no such session
/// or it ended; -3 when the session is behind and refused it (input: a
/// pointer move, press, click or text while it cannot take input; another
/// message that found no room within CONTROL_WAIT).
/// Notes: input never waits (`session::InputGate`): a release is never
/// refused, and what could not be delivered is reconciled with the host
/// later. Other messages wait CONTROL_WAIT at most, so the caller (the
/// engine's media thread, outside any runtime) never hangs on a stalled
/// session.
///
/// # Safety
/// `ptr` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_media_write(session: u64, ptr: *const u8, len: usize) -> i32 {
    if ptr.is_null() {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `ptr`.
    let packet = unsafe { std::slice::from_raw_parts(ptr, len) };
    catch_unwind(|| {
        // A tunnel's bytes (packet 14), lossless: waits for room.
        if let Some((&media::packet::TUNNEL, bytes)) = packet.split_first() {
            return tunnel_write(session, bytes);
        }
        // A VNC tunnel's loopback UDP datagram (packet 18), unreliable.
        if let Some((&media::packet::TUNNEL_UDP, bytes)) = packet.split_first() {
            return tunnel_udp_write(session, bytes);
        }
        let Some((&media::packet::CONTROL, json)) = packet.split_first() else {
            return -1;
        };
        let Ok(mut msg) = serde_json::from_slice::<Value>(json) else {
            return -1;
        };
        let Some((tx, gate)) = media().and_then(|m| m.sessions.input(session)) else {
            return -2;
        };
        // Input is a stream: the gate decides at once (a malformed event
        // goes on, and the host drops it).
        if msg["type"] == "input"
            && let Ok(e) = serde_json::from_value::<input::Event>(msg["event"].clone())
        {
            return gate.write(&e, || tx.try_send(msg).is_ok());
        }
        let until = std::time::Instant::now() + CONTROL_WAIT;
        loop {
            match tx.try_send(msg) {
                Ok(()) => return 0,
                Err(tokio::sync::mpsc::error::TrySendError::Closed(_)) => return -2,
                Err(tokio::sync::mpsc::error::TrySendError::Full(m)) => msg = m,
            }
            if std::time::Instant::now() >= until {
                return -3;
            }
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
    })
    .unwrap_or(-2)
}

/// Longest a control message other than input waits for room in its
/// session (a quality, codec or AI request while the session is behind).
const CONTROL_WAIT: std::time::Duration = std::time::Duration::from_millis(200);

/// Opens a viewer decoder for a stream described by `media::VideoStart`
/// JSON (`start`/`len`, borrowed). Needs no started core.
/// Returns: the decoder's handle, or 0 when the codec is not available.
///
/// # Safety
/// `start` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_decoder_open(start: *const u8, len: usize) -> u64 {
    if start.is_null() {
        return 0;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `start`.
    let start = unsafe { std::slice::from_raw_parts(start, len) };
    catch_unwind(|| decode::open(start).unwrap_or(0)).unwrap_or(0)
}

/// Decodes one frame; a finished picture is converted straight into `out`,
/// as `want` asks: 0 RGBA at its size, 1 RGBA at half its size (each side
/// rounded up), 2 not at all (a newer frame waits; nothing is written),
/// 3 tightly packed NV12 planes (luma w×h then interleaved UV), or
/// 4 BGRA at its size (w×h×4).
/// Inputs: `frame`/`len` — the encoded frame, borrowed; `out`/`cap` —
/// memory the caller owns, written from its start.
/// Returns: 1 with the picture's full size in `*width`/`*height`; 0 when
/// the decoder needs more input; -1 on an error or an unknown `want`; -3
/// when the picture as wanted does not fit `cap`.
///
/// # Safety
/// `frame` points to `len` readable bytes; `out` points to `cap`
/// initialized bytes, valid for reads and writes and not otherwise
/// accessed during the call; `width` and `height` are valid for writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_decoder_decode(
    id: u64,
    frame: *const u8,
    len: usize,
    want: u32,
    out: *mut u8,
    cap: usize,
    width: *mut u32,
    height: *mut u32,
) -> i32 {
    if frame.is_null() || out.is_null() || width.is_null() || height.is_null() {
        return -1;
    }
    let want = match want {
        0 => convert::Want::Full,
        1 => convert::Want::Half,
        2 => convert::Want::Skip,
        3 => convert::Want::Nv12,
        4 => convert::Want::Bgra,
        _ => return -1,
    };
    // SAFETY: the caller guarantees `len` readable bytes at `frame`, and
    // `cap` initialized bytes at `out` that nothing else touches meanwhile.
    let (frame, out) = unsafe {
        (
            std::slice::from_raw_parts(frame, len),
            std::slice::from_raw_parts_mut(out, cap),
        )
    };
    let result = catch_unwind(AssertUnwindSafe(|| {
        let mut sink = convert::Sink::new(want, out);
        match decode::decode(id, frame, &mut sink) {
            Ok(Some((w, h))) => {
                // SAFETY: the size pointers are valid, per the contract.
                unsafe {
                    *width = w;
                    *height = h;
                }
                1
            }
            Ok(None) => 0,
            Err(_) if sink.short() => -3,
            Err(_) => -1,
        }
    }));
    result.unwrap_or(-1)
}

/// Asks macOS for a privacy permission from the calling process: the app
/// calls it so that the system's prompt names and comes from Kyokai itself
/// (a request from the background engine is refused without one). Needs no
/// started core.
/// Inputs: `name`/`len` — `screen`, `accessibility` or `input-monitoring`,
/// borrowed for the call.
/// Returns: 1 granted now, 0 not (yet), -1 an unknown name or a system
/// without these permissions.
/// Side effects: macOS may show its prompt.
///
/// # Safety
/// `name` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_privacy_request(name: *const u8, len: usize) -> i32 {
    if name.is_null() {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `name`.
    let bytes = unsafe { std::slice::from_raw_parts(name, len) };
    let Ok(name) = std::str::from_utf8(bytes) else {
        return -1;
    };
    if name == "keychain" {
        return -1;
    }
    match catch_unwind(|| request_permission(name)) {
        Ok(Ok(granted)) => i32::from(granted),
        _ => -1,
    }
}

/// Reports whether this platform has a working decoder for `codec`
/// (`"h264"`, `"hevc"`, `"vp9"`, `"av1"`, `"raw-rgba"`). Needs no started core.
/// Inputs: `codec`/`len` — UTF-8 codec name, borrowed for the call.
/// Returns: 1 if available, 0 if unavailable, -1 on invalid arguments.
///
/// # Safety
/// `codec` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_decoder_available(codec: *const u8, len: usize) -> i32 {
    if codec.is_null() || len == 0 {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `codec`.
    let bytes = unsafe { std::slice::from_raw_parts(codec, len) };
    let Ok(name) = std::str::from_utf8(bytes) else {
        return -1;
    };
    catch_unwind(|| i32::from(decode::available(name))).unwrap_or(-1)
}

/// Describes a viewer decoder as `{"decoder": name, "hardware": bool}`
/// JSON written into `out`: which decoder it is and whether it decodes in
/// hardware, as it reports (a VideoToolbox decoder knows once its first key
/// frame opened it).
/// Inputs: `out`/`cap` — memory the caller owns.
/// Returns: the length written; -1 for an unknown handle; -3 when it does
/// not fit `cap`.
///
/// # Safety
/// `out` is valid for `cap` bytes of writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_decoder_info(id: u64, out: *mut u8, cap: usize) -> i32 {
    if out.is_null() {
        return -1;
    }
    let Ok(Some((decoder, hardware))) = catch_unwind(|| decode::info(id)) else {
        return -1;
    };
    let json = serde_json::json!({"decoder": decoder, "hardware": hardware}).to_string();
    if json.len() > cap {
        return -3;
    }
    // SAFETY: `out` has `cap >= json.len()` writable bytes, per the contract.
    unsafe { std::ptr::copy_nonoverlapping(json.as_ptr(), out, json.len()) };
    json.len() as i32
}

/// Opens a decoder of the host's sound (Opus, 48 kHz stereo). Needs no
/// started core.
/// Returns: its handle, or 0 when it cannot be opened.
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_audio_open() -> u64 {
    catch_unwind(|| decode::audio_open().unwrap_or(0)).unwrap_or(0)
}

/// Opens a 48 kHz stereo sound decoder for `codec` (`"opus"` or `"aac-eld"`).
/// Needs no started core.
/// Inputs: `codec`/`len` — UTF-8 codec name, borrowed for the call.
/// Returns: its handle, or 0 when the codec is unavailable or invalid.
///
/// # Safety
/// `codec` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_audio_open_codec(codec: *const u8, len: usize) -> u64 {
    if codec.is_null() || len == 0 {
        return 0;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `codec`.
    let bytes = unsafe { std::slice::from_raw_parts(codec, len) };
    let Ok(name) = std::str::from_utf8(bytes) else {
        return 0;
    };
    catch_unwind(|| decode::audio_open_codec(name).unwrap_or(0)).unwrap_or(0)
}

thread_local! {
    /// The calling thread's sound buffer, reused between packets.
    static SOUND: std::cell::RefCell<Vec<f32>> = const { std::cell::RefCell::new(Vec::new()) };
}

/// Decodes one packet of the host's sound into `out` as interleaved stereo
/// 32-bit floats at 48 kHz.
/// Inputs: `packet`/`len` — the Opus packet, borrowed; `out`/`cap` — room
/// for `cap` floats the caller owns.
/// Returns: the frames written (2 floats each); -1 on an error; -3 when
/// they do not fit `cap`.
///
/// # Safety
/// `packet` points to `len` readable bytes; `out` is valid for `cap` floats
/// of writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_audio_decode(
    id: u64,
    packet: *const u8,
    len: usize,
    out: *mut f32,
    cap: usize,
) -> i32 {
    if packet.is_null() || out.is_null() {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `packet`.
    let packet = unsafe { std::slice::from_raw_parts(packet, len) };
    let result = catch_unwind(AssertUnwindSafe(|| {
        SOUND.with_borrow_mut(|pcm| match decode::audio_decode(id, packet, pcm) {
            Ok(_) if pcm.len() > cap => -3,
            Ok(frames) => {
                // SAFETY: `out` has `cap >= pcm.len()` writable floats, per
                // the contract.
                unsafe { std::ptr::copy_nonoverlapping(pcm.as_ptr(), out, pcm.len()) };
                frames as i32
            }
            Err(_) => -1,
        })
    }));
    result.unwrap_or(-1)
}

/// Closes a sound decoder; an unknown handle is ignored.
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_audio_close(id: u64) {
    let _ = catch_unwind(|| decode::audio_close(id));
}

/// Closes a viewer decoder; an unknown handle is ignored.
#[unsafe(no_mangle)]
pub extern "C" fn kyokai_decoder_close(id: u64) {
    let _ = catch_unwind(|| decode::close(id));
}

/// Grabs the keyboard for a viewer window, or ends its grab
/// (doc/en-us/remote-desktop.md, "Keyboard modes"); a grab asked again
/// renews it (the macOS tap switched on again or started anew, the Windows
/// hook installed again, the Linux seat grab taken again). Needs no started
/// core.
/// Inputs: `window` — the viewer's native window handle (on Linux its
/// GtkWindow); `mode`/`len` — the mode's name (`map`, `translate`, `off`),
/// borrowed for the call.
/// Returns: 0; -1 for an unknown mode or no window; -2 when the keyboard cannot be
/// grabbed here (no hook; on macOS, no Accessibility permission; on Linux,
/// no GTK 3 in the process).
///
/// # Safety
/// `mode` points to `len` readable bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_keyboard_grab(window: usize, mode: *const u8, len: usize) -> i32 {
    if mode.is_null() {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `mode`.
    let name = unsafe { std::slice::from_raw_parts(mode, len) };
    let Some(ask) = std::str::from_utf8(name)
        .ok()
        .and_then(keyboard::Ask::from_name)
    else {
        return -1;
    };
    let off = ask == keyboard::Ask::Off;
    // No window is in front at times (handle 0): a grab for it would take
    // keys from whatever comes next.
    if window == 0 && !off {
        return -1;
    }
    match catch_unwind(|| keyboard::grab(window, ask)) {
        Ok(true) => 0,
        Ok(false) if off => 0,
        _ => -2,
    }
}

/// Waits for the next key the keyboard grab took for a viewer.
/// Inputs: `out` — a `keyboard::KeyEvent` the caller owns, written by the
/// core.
/// Returns: 1 with the key in `*out`; 0 when `timeout_ms` passed without
/// one; -2 when the keyboard cannot be grabbed here.
///
/// # Safety
/// `out` is valid for a write of one `keyboard::KeyEvent`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_keyboard_read(
    out: *mut keyboard::KeyEvent,
    timeout_ms: u32,
) -> i32 {
    // Regression: this answered -2 off Windows, so a Mac viewer's reader
    // stopped and the keys its grab took went nowhere.
    if out.is_null() || !cfg!(any(windows, target_os = "macos", target_os = "linux")) {
        return -2;
    }
    match catch_unwind(|| keyboard::next(std::time::Duration::from_millis(timeout_ms.into()))) {
        Ok(Some(e)) => {
            // SAFETY: the caller guarantees `out` is writable.
            unsafe { out.write(e) };
            1
        }
        Ok(None) => 0,
        Err(_) => -2,
    }
}

/// Describes how a viewer window's keyboard grab stands as
/// `{"state": name, "holder": program}` JSON written into `out`: the
/// state's name is `taking`, `none`, `off`, `secure-input`, `other-window`,
/// `no-reader` or `behind` (`keyboard::Standing`); `holder`, present when
/// known, names the program holding Secure Event Input or in front. Needs
/// no started core.
/// Inputs: `window` — the viewer's native window handle; `out`/`cap` —
/// memory the caller owns.
/// Returns: the length written; -1 for a null `out`; -2 when the keyboard
/// cannot be grabbed here; -3 when it does not fit `cap`.
/// Side effects: on macOS reads the session's Secure Event Input holder
/// and the on-screen window list.
///
/// # Safety
/// `out` is valid for `cap` bytes of writes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_keyboard_state(window: usize, out: *mut u8, cap: usize) -> i32 {
    if out.is_null() {
        return -1;
    }
    if !cfg!(any(windows, target_os = "macos", target_os = "linux")) {
        return -2;
    }
    let Ok(standing) = catch_unwind(|| keyboard::state(window)) else {
        return -2;
    };
    let mut v = json!({"state": standing.name()});
    if !standing.holder().is_empty() {
        v["holder"] = json!(standing.holder());
    }
    let json = v.to_string();
    if json.len() > cap {
        return -3;
    }
    // SAFETY: `out` has `cap >= json.len()` writable bytes, per the contract.
    unsafe { std::ptr::copy_nonoverlapping(json.as_ptr(), out, json.len()) };
    json.len() as i32
}

/// Frees a response buffer from `kyokai_start` or `kyokai_call`.
///
/// # Safety
/// `ptr`/`len` are exactly a pair the core returned, freed once.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn kyokai_free(ptr: *mut u8, len: usize) {
    if !ptr.is_null() {
        // SAFETY: the pair came from `Box<[u8]>::into_raw` in `exchange`.
        drop(unsafe { Box::from_raw(std::ptr::slice_from_raw_parts_mut(ptr, len)) });
    }
}

/// Writes the log records of Kyokai's own code and of the vendored capturer,
/// and of EasyTier's only `EASYTIER_FORGETS`, to stderr with the local time,
/// like the engine's own lines: the engine points stderr at its log while
/// logs are on (doc/en-us/security.md, "Logging").
struct StderrLog;

/// Where EasyTier's route sync logs (its tracing events reach the `log`
/// crate under their module path).
const EASYTIER_ROUTES: &str = "easytier_core::peers::route::peer_ospf_route";
/// What EasyTier's route sync logs when its node forgets a peer's routes,
/// the only EasyTier record kept (doc/en-us/networking.md, "One-way routes").
const EASYTIER_FORGETS: &str = "remove_peer from synced_route_info";

impl StderrLog {
    /// The line a record makes in the log, or None when it is not kept.
    fn line(target: &str, level: log::Level, message: &str) -> Option<String> {
        if target.starts_with(EASYTIER_ROUTES) {
            return message
                .contains(EASYTIER_FORGETS)
                .then(|| format!("core {level}: easytier: {message}"));
        }
        (level <= log::Level::Info
            && (target.starts_with("kyokai_core") || target.starts_with("rustdesk_")))
        .then(|| format!("core {level}: {message}"))
    }
}

impl log::Log for StderrLog {
    fn enabled(&self, m: &log::Metadata) -> bool {
        let t = m.target();
        if t.starts_with(EASYTIER_ROUTES) {
            return m.level() <= log::Level::Warn;
        }
        m.level() <= log::Level::Info
            && (t.starts_with("kyokai_core") || t.starts_with("rustdesk_"))
    }

    fn log(&self, r: &log::Record) {
        if !self.enabled(r.metadata()) {
            return;
        }
        if let Some(line) = Self::line(r.target(), r.level(), &r.args().to_string()) {
            eprintln!("{} {line}", now());
            crate::agent::forward_log(&line);
        }
    }

    fn flush(&self) {}
}

/// The local time as the engine's log writes it.
pub(crate) fn now() -> String {
    chrono::Local::now().format("%Y/%m/%d %H:%M:%S").to_string()
}

/// Installs, once per process, the core's logger and a panic hook that
/// records each panic with its thread, place and backtrace (the default
/// hook wrote the message alone, to a stderr nothing kept).
fn diagnostics() {
    static ONCE: std::sync::Once = std::sync::Once::new();
    ONCE.call_once(|| {
        // In a Go host process, Go's SIGPIPE handler aborts on a non-Go
        // thread (an X11 or Wayland clipboard socket or pipe closed by the
        // peer); ignoring SIGPIPE lets write return EPIPE as Rust expects.
        #[cfg(any(target_os = "linux", target_os = "macos"))]
        // SAFETY: sets SIGPIPE's disposition to SIG_IGN for the process.
        unsafe {
            libc::signal(libc::SIGPIPE, libc::SIG_IGN);
        }
        if log::set_logger(&StderrLog).is_ok() {
            log::set_max_level(log::LevelFilter::Info);
        }
        std::panic::set_hook(Box::new(|info| {
            let thread = std::thread::current();
            let line = format!(
                "core panic on thread {}: {info}\n{}",
                thread.name().unwrap_or("unnamed"),
                std::backtrace::Backtrace::force_capture()
            );
            eprintln!("{} {line}", now());
            crate::agent::forward_log(&line);
        }));
    });
}

/// Runs the body of a callback that a system framework calls, so that a
/// panic (logged by the panic hook) ends the callback instead of unwinding
/// into foreign code or aborting the process.
#[cfg(target_os = "macos")]
pub(crate) fn guarded(f: impl FnOnce()) {
    let _ = std::panic::catch_unwind(std::panic::AssertUnwindSafe(f));
}

/// Runs `f` on the request bytes and writes its JSON response, catching
/// panics so none crosses the C boundary.
/// Side effects: installs the core's diagnostics on the first call
/// (`diagnostics`).
///
/// # Safety
/// `input` points to `len` readable bytes; `out` and `out_len` are valid for
/// writes.
unsafe fn exchange(
    input: *const u8,
    len: usize,
    out: *mut *mut u8,
    out_len: *mut usize,
    f: impl FnOnce(&[u8]) -> Result<Value, String>,
) -> i32 {
    diagnostics();
    if input.is_null() || out.is_null() || out_len.is_null() {
        return -1;
    }
    // SAFETY: the caller guarantees `len` readable bytes at `input`.
    let bytes = unsafe { std::slice::from_raw_parts(input, len) };
    let response = match catch_unwind(AssertUnwindSafe(|| f(bytes))) {
        Ok(Ok(result)) => json!({"ok": true, "result": result}),
        Ok(Err(error)) => json!({"ok": false, "error": error}),
        Err(_) => json!({"ok": false, "error": "internal error"}),
    };
    let data = serde_json::to_vec(&response)
        .unwrap_or_default()
        .into_boxed_slice();
    let n = data.len();
    // SAFETY: the caller guarantees `out` and `out_len` are writable.
    unsafe {
        *out_len = n;
        *out = Box::into_raw(data) as *mut u8;
    }
    0
}

fn start(input: &[u8]) -> Result<(), String> {
    let cfg: StartConfig =
        serde_json::from_slice(input).map_err(|e| format!("bad start config: {e}"))?;
    let mut guard = CORE.lock().map_err(|_| "core state poisoned")?;
    if guard.is_some() {
        #[cfg(target_os = "android")]
        return Ok(());
        #[cfg(not(target_os = "android"))]
        return Err("the core is already started".into());
    }
    let core = build(cfg, None)?;
    set_media(Some(&core));
    *guard = Some(core);
    Ok(())
}

/// Opens the secrets store (skipping the blocking unlock prompt on a locked
/// Linux session), loads the identity and access state, starts the network and
/// generates a temporary password.
fn build(
    cfg: StartConfig,
    previous: Option<(access::Serve, net::AssistantSnapshot)>,
) -> Result<Core, String> {
    std::fs::create_dir_all(&cfg.state_dir).map_err(|e| format!("state directory: {e}"))?;
    #[cfg(target_os = "linux")]
    wayland::set_state_dir(&cfg.state_dir);
    #[cfg(target_os = "android")]
    if let Some(key) = &cfg.master_key {
        android::set_master_key(key)?;
    }
    #[cfg(target_os = "android")]
    if let Some(dir) = &cfg.cache_dir {
        android::set_cache_dir(dir.clone());
    }
    let (secrets, persistence) = configured_store(&cfg, store::open_startup);
    build_on(cfg, secrets, persistence, previous)
}

/// Reuses the Linux service credential during identity rebuilds and explicit recovery.
fn configured_store(
    cfg: &StartConfig,
    opener: fn(&Path, &str) -> (store::Secrets, store::Persistence),
) -> (store::Secrets, store::Persistence) {
    #[cfg(target_os = "linux")]
    if let Some(key) = &cfg.helper_key {
        return store::open_helper(&cfg.state_dir, key);
    }
    opener(&cfg.state_dir, &cfg.profile)
}

/// `build` on a store already opened.
fn build_on(
    mut cfg: StartConfig,
    secrets: store::Secrets,
    persistence: store::Persistence,
    previous: Option<(access::Serve, net::AssistantSnapshot)>,
) -> Result<Core, String> {
    let secrets = Arc::new(secrets);
    let identity = Arc::new(identity::Identity::load_or_create(&secrets)?);
    if let Some(raw) = cfg
        .node_id
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        cfg.node_id = identity.set_node_id(Some(raw))?;
    } else {
        cfg.node_id = None;
    }
    let ctx = Arc::new(session::Ctx {
        clipboard: Arc::new(clipboard::system),
        identity,
        access: Arc::new(initial_access(&cfg, secrets.clone())?),
        sessions: Arc::default(),
        watching: Arc::default(),
        version: cfg.version.clone(),
        about: std::sync::Mutex::new(about::Local::load(&cfg.state_dir, cfg.hardware.clone())),
        #[cfg(test)]
        test_dir: None,
    });
    if let Some(agent) = &cfg.agent {
        agent::start_helper(agent.clone());
    }
    let initial = previous
        .map(|(serve, state)| {
            ctx.access.set_serve(serve);
            state
        })
        .unwrap_or_default();
    let network = net::Network::start_with_state(
        &secrets,
        ctx.clone(),
        cfg.agent.is_some(),
        &cfg.state_dir,
        initial,
    )?;
    let legacy_ai = AtomicBool::new(detect_legacy_ai(&cfg.state_dir, &secrets));
    #[cfg(target_os = "linux")]
    let _unlock_watch = if matches!(persistence, store::Persistence::Denied) {
        store::watch_unlock(watch_reopen)
    } else {
        None
    };
    static NEXT_GENERATION: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(1);
    let mut core = Core {
        generation: NEXT_GENERATION.fetch_add(1, Ordering::Relaxed),
        state_dir: cfg.state_dir.clone(),
        cfg,
        persistence,
        ctx,
        password: password::Temporary::generate(),
        network,
        legacy_ai,
        #[cfg(target_os = "linux")]
        _unlock_watch,
    };
    core.new_password()?;
    Ok(core)
}

/// Loads the session policy before the network can accept callers.
fn initial_access(
    cfg: &StartConfig,
    secrets: Arc<store::Secrets>,
) -> Result<access::Access, String> {
    let access = access::Access::load(secrets)?;
    if cfg.agent.is_some()
        || cfg
            .state_dir
            .join(backup::MOVED_MARKER)
            .try_exists()
            .unwrap_or(true)
    {
        access.set_serve(access::Serve::None);
    }
    Ok(access)
}

/// Imports a store into the engine that will be reopened after the handoff.
fn import_core_store(
    secrets: &store::Secrets,
    dir: &Path,
    document: &str,
    passphrase: &str,
    replace: bool,
) -> Result<(), String> {
    if !secrets.persistent() {
        return Err("cannot import a store without durable storage".into());
    }
    backup::import_store(secrets, dir, document, passphrase, replace)
}

/// Changes the identity's secrets, then rebuilds the core so every part
/// uses the new identity.
/// Side effects: ends every session and reconnects the network.
/// Notes: the change (a backup's Argon2id key, say) runs without the core's
/// lock; only the rebuild holds it. Both run under REBUILD, so no other
/// rebuild comes between them and drops the change. For a store move the marker stays
/// in place until the new core reopens the same device key from disk.
fn replace_identity(
    change: impl FnOnce(&store::Secrets) -> Result<(), String>,
    move_dir: Option<&Path>,
) -> Result<Value, String> {
    let _rebuilding = rebuilding();
    let imported = {
        let ctx = core_ctx()?;
        let secrets = ctx.access.secrets();
        change(secrets)?;
        if let Some(dir) = move_dir {
            Some((
                dir,
                secrets
                    .get("device_key")
                    .ok_or("missing imported identity")?,
            ))
        } else {
            None
        }
    };
    let mut guard = CORE.lock().map_err(|_| "core state poisoned")?;
    let core = guard.as_ref().ok_or("the core is not started")?;
    let cfg = core.cfg.clone();
    // Whom the host serves is the engine's decision and outlives the
    // identity (a helper without a GUI must not start serving everyone).
    let previous = (core.ctx.access.serve(), core.network.restart_state());
    set_media(None);
    *guard = None; // stops the network and drops the old identity
    let core = build(cfg, Some(previous))?;
    if let Some((dir, expected)) = imported {
        backup::finish_import(core.ctx.access.secrets(), dir, &expected)?;
    }
    let mut out = json!({
        "core_generation": core.generation,
        "device_id": core.ctx.identity.canonical_id(),
        "legacy_device_id": core.ctx.identity.device_id(),
    });
    if let Some(nid) = core.ctx.identity.node_id() {
        out["node_id"] = json!(nid);
    }
    set_media(Some(&core));
    *guard = Some(core);
    Ok(out)
}

/// Reports whether a newly opened store may replace a `Denied` one.
/// Keeping `Denied` on a transient `MemoryOnly` or repeated `Denied` leaves the
/// unlock watcher active instead of dropping into a permanent in-memory state.
fn should_rebuild_from_denied(next: store::Persistence) -> bool {
    matches!(
        next,
        store::Persistence::OsStore | store::Persistence::Unreadable
    )
}

/// Reopens a `Denied` store without prompting after the Linux Secret Service
/// unlocks. Returns `true` when watching can stop (reopened, no longer
/// `Denied`, or the core stopped).
#[cfg(target_os = "linux")]
fn watch_reopen() -> bool {
    reopen_store(false).unwrap_or(true)
}

/// Opens the secrets store again after the OS store refused it, and
/// rebuilds the core on it when it opens: the stored identity, passwords
/// and settings come back, and what this run kept in memory is dropped.
/// Inputs: `interactive` allows the OS to prompt when the store is locked
/// (used on explicit retry; the Linux unlock watcher passes `false`).
/// Returns: whether the store is open now (or no longer `Denied`).
/// Side effects: ends every session and reconnects the network when the
/// store opened.
fn reopen_store(interactive: bool) -> Result<bool, String> {
    let _rebuilding = rebuilding();
    #[cfg(target_os = "linux")]
    let opener = if interactive {
        store::open
    } else {
        store::open_unlocked
    };
    #[cfg(not(target_os = "linux"))]
    let opener = {
        let _ = interactive;
        store::open
    };
    rebuild_on_store(
        |p| matches!(p, store::Persistence::Denied),
        opener,
        should_rebuild_from_denied,
    )
}

/// Starts over when the saved store cannot be unlocked (its key is gone):
/// the old store is moved aside, untouched, and a new one with a new
/// identity is created and kept from now on.
/// Returns: whether the new store is kept by the OS store.
/// Side effects: renames secrets.bin; rebuilds the core on the new store,
/// with a new Device ID.
/// Notes: under REBUILD, so a second call waits and then finds the store
/// readable (regression: two at once, and the second moved aside the store
/// the first had just made).
fn start_over() -> Result<bool, String> {
    let _rebuilding = rebuilding();
    {
        let guard = CORE.lock().map_err(|_| "core state poisoned")?;
        let core = guard.as_ref().ok_or("the core is not started")?;
        if !matches!(core.persistence, store::Persistence::Unreadable) {
            return Err("the saved identity is readable".into());
        }
        store::set_aside(&core.cfg.state_dir)?;
    }
    rebuild_on_store(
        |p| matches!(p, store::Persistence::Unreadable),
        store::open,
        |p| !matches!(p, store::Persistence::Denied),
    )
}

/// Opens the store again with `opener` and rebuilds the core on it when
/// `accept` allows the resulting persistence, while the core's store still
/// stands as `stands` says (another call may have rebuilt it meanwhile).
/// Returns: whether the store was rebuilt (or no longer matches `stands`).
/// Notes: opening the store (which may wait for the Keychain's prompt)
/// runs without the core's lock; only the rebuild holds it. The caller
/// holds REBUILD.
fn rebuild_on_store(
    stands: fn(&store::Persistence) -> bool,
    opener: fn(&Path, &str) -> (store::Secrets, store::Persistence),
    accept: fn(store::Persistence) -> bool,
) -> Result<bool, String> {
    let cfg = {
        let guard = CORE.lock().map_err(|_| "core state poisoned")?;
        let core = guard.as_ref().ok_or("the core is not started")?;
        if !stands(&core.persistence) {
            return Ok(true);
        }
        core.cfg.clone()
    };
    // Still locked/unavailable: this run goes on with what it keeps in memory.
    let (secrets, persistence) = configured_store(&cfg, opener);
    if !accept(persistence) {
        return Ok(false);
    }
    let mut guard = CORE.lock().map_err(|_| "core state poisoned")?;
    let core = guard.as_ref().ok_or("the core is not started")?;
    if !stands(&core.persistence) {
        return Ok(true);
    }
    let previous = (core.ctx.access.serve(), core.network.restart_state());
    set_media(None);
    *guard = None; // stops the network and drops the in-memory identity
    let core = build_on(cfg, secrets, persistence, Some(previous))?;
    let id = core.ctx.identity.canonical_id();
    let kept = core.persistence.as_str();
    set_media(Some(&core));
    *guard = Some(core);
    log::info!("secrets store reopened: device {id}, secrets {kept}");
    Ok(true)
}

fn call(input: &[u8]) -> Result<Value, String> {
    let mut req: Call = serde_json::from_slice(input).map_err(|e| format!("bad call: {e}"))?;
    match req.method.as_str() {
        "status" => Ok(status(req.params["separate_networks"] == true)),
        // The session agent's whole life: serves the helper until it goes.
        #[cfg(windows)]
        "agent.serve" => {
            let p = &req.params;
            let (down, up) = (p["down"].as_str(), p["up"].as_str());
            let helper = p["helper_pid"].as_u64();
            match (down, up, helper) {
                (Some(down), Some(up), Some(pid)) => {
                    agent::run_agent(down, up, pid as u32).map(|()| json!({}))
                }
                _ => Err("bad agent request".into()),
            }
        }
        #[cfg(unix)]
        "agent.serve" => match req.params["socket"].as_str() {
            Some(socket) => agent::run_agent_socket(socket).map(|()| json!({})),
            None => Err("bad agent request".into()),
        },
        // Makes a display configuration for `kyokai-svc display-mode`, the
        // process the session agent (or engine) starts for it on macOS.
        #[cfg(target_os = "macos")]
        "display.select" => display_mode::select_request(req.params.take()),
        "password.reveal" => with_core(|c| json!({"temporary": c.password.reveal()})),
        "password.regenerate" => try_core(|c| {
            c.new_password()?;
            Ok(json!({"serial": c.password.serial()}))
        }),
        "password.set_permanent" => {
            // {"password": "…"} sets it, {"password": null} removes it.
            let password: Option<zeroize::Zeroizing<String>> =
                serde_json::from_value(req.params["password"].take())
                    .map_err(|e| format!("bad password: {e}"))?;
            if password.is_none() && with_core(|c| json!(c.ctx.access.protected()))? == json!(true)
            {
                return Err(
                    "protected mode needs the permanent password: turn it off first".into(),
                );
            }
            if password
                .as_ref()
                .is_some_and(|p| p.chars().count() < MIN_PERMANENT)
            {
                return Err(format!(
                    "the permanent password needs at least {MIN_PERMANENT} characters"
                ));
            }
            // The OPAQUE record's key stretching: not under the core's lock,
            // but under REBUILD, so no rebuild drops the new password.
            let _rebuilding = rebuilding();
            let ctx = core_ctx()?;
            let mut slots = ctx
                .access
                .slots
                .lock()
                .map_err(|_| "access state poisoned")?;
            let key = ctx.identity.public_key();
            slots.set_permanent(
                ctx.access.secrets(),
                password.as_deref().map(String::as_str),
                &key,
            )?;
            let has_permanent = slots.has_permanent();
            drop(slots);
            ctx.access.note_perm_password_changed();
            Ok(json!({"permanent_password": has_permanent}))
        }
        "identity.export" => {
            let passphrase: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["passphrase"].take())
                    .map_err(|e| format!("bad passphrase: {e}"))?;
            // Argon2id: not under the core's lock.
            let doc = backup::export(core_ctx()?.access.secrets(), &passphrase)?;
            Ok(json!({"document": doc}))
        }
        "identity.import" => {
            let document = req.params["document"]
                .as_str()
                .ok_or("bad backup")?
                .to_owned();
            let passphrase: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["passphrase"].take())
                    .map_err(|e| format!("bad passphrase: {e}"))?;
            replace_identity(|s| backup::import(s, &document, &passphrase), None)
        }
        "identity.reset" => replace_identity(backup::reset, None),
        "identity.set_node_id" => {
            let node_id: Option<String> = match &req.params["node_id"] {
                Value::Null => None,
                Value::String(s) if s.trim().is_empty() => None,
                Value::String(s) => Some(s.clone()),
                _ => return Err("bad node_id".into()),
            };
            try_core(|c| apply_live_node_id(c, node_id.as_deref()))
        }
        "device.set_node_id" => {
            let raw = req.params["node_id"]
                .as_str()
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .ok_or("a NodeID must be 16 non-zero hexadecimal characters")?
                .to_owned();
            let canonical = identity::parse_node_id(&raw)
                .ok_or("a NodeID must be 16 non-zero hexadecimal characters")?;
            try_core(|c| apply_live_node_id(c, Some(&canonical)))
        }
        "assistant.sync" => {
            let sync: net::AssistantSync = serde_json::from_value(req.params)
                .map_err(|e| format!("bad assistant sync: {e}"))?;
            let (generation, mut result, stops) = {
                let mut guard = CORE.lock().map_err(|_| "core state poisoned")?;
                let c = guard.as_mut().ok_or("the core is not started")?;
                let (mut result, stops) = c.network.apply_assistant(sync)?;
                if stops.is_empty() {
                    c.network.report_stops(&mut result, &Default::default());
                }
                (c.generation, result, stops)
            };
            result["core_generation"] = json!(generation);
            if !stops.is_empty() {
                let reports = net::wait_for_stops(stops);
                try_core(|c| {
                    if generation != c.generation {
                        return Err("core changed during sync".into());
                    }
                    c.network.finish_stops(&reports);
                    c.network.report_stops(&mut result, &reports);
                    Ok(Value::Null)
                })?;
            }
            Ok(result)
        }
        "assistant.routes" => {
            let update: net::AssistantRoutesUpdate = serde_json::from_value(req.params)
                .map_err(|e| format!("bad assistant routes: {e}"))?;
            try_core(|c| c.network.update_assistant_routes(update))
        }
        // A run-mode change moves the whole store between this device's
        // engines (doc/en-us/run-modes.md).
        "store.export" => {
            let passphrase: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["passphrase"].take())
                    .map_err(|e| format!("bad passphrase: {e}"))?;
            // Argon2id: not under the core's lock.
            let (ctx, dir) = {
                let guard = CORE.lock().map_err(|_| "core state poisoned")?;
                let c = guard.as_ref().ok_or("the core is not started")?;
                (c.ctx.clone(), c.state_dir.clone())
            };
            let doc = backup::export_store(
                ctx.access.secrets(),
                ctx.access.held_history(),
                &dir,
                &passphrase,
            )?;
            Ok(json!({"document": doc}))
        }
        "store.import" => {
            let document = req.params["document"]
                .as_str()
                .ok_or("bad document")?
                .to_owned();
            let passphrase: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["passphrase"].take())
                    .map_err(|e| format!("bad passphrase: {e}"))?;
            let replace = req.params["replace"].as_bool().unwrap_or(false);
            let dir = try_core(|c| Ok(json!(c.state_dir)))?;
            let dir = PathBuf::from(dir.as_str().unwrap_or_default());
            replace_identity(
                |s| import_core_store(s, &dir, &document, &passphrase, replace),
                Some(&dir),
            )
        }
        "store.clear" => {
            let to = match req.params["to"].as_str() {
                Some(to @ ("helper" | "user")) => to.to_owned(),
                _ => return Err("bad destination".into()),
            };
            let _rebuilding = rebuilding();
            try_core(|c| {
                let id = c.ctx.identity.canonical_id();
                if let Some(v) = req.params.get("device_id") {
                    let matched = v
                        .as_str()
                        .and_then(identity::parse_device_id)
                        .is_some_and(|parsed| c.ctx.identity.is_self(&parsed));
                    if !matched {
                        return Err("the source identity changed during the move".into());
                    }
                }
                if req
                    .params
                    .get("fingerprint")
                    .is_some_and(|v| v != &c.ctx.identity.fingerprint())
                {
                    return Err("the source identity changed during the move".into());
                }
                // The caller stops this engine next: it must not serve the
                // identity the other engine now holds.
                c.ctx.access.set_serve(access::Serve::None);
                c.network.reconcile_listeners();
                c.ctx.sessions.close_hosts();
                let res = backup::clear_store(c.ctx.access.secrets(), &c.state_dir, &to, &id);
                c.legacy_ai.store(
                    detect_legacy_ai(&c.state_dir, c.ctx.access.secrets()),
                    Ordering::Relaxed,
                );
                res.map(|()| json!({}))
            })
        }
        "device.set_name" => {
            // The name, whether it shows in the networks, or both.
            let name = match &req.params["name"] {
                Value::Null => None,
                v => Some(v.as_str().ok_or("bad name")?.to_owned()),
            };
            let publish = match &req.params["publish"] {
                Value::Null => None,
                v => Some(v.as_bool().ok_or("bad publish")?),
            };
            if name
                .as_ref()
                .is_some_and(|n| n.chars().count() > about::MAX_NAME)
            {
                return Err(format!("a name has at most {} characters", about::MAX_NAME));
            }
            try_core(|c| {
                let mut l = c.ctx.about.lock().map_err(|_| "core state poisoned")?;
                l.set(name.as_deref(), publish)?;
                Ok(json!({"name": l.chosen(), "publish": l.publish(), "about": l.about()}))
            })
        }
        "network.get" => with_core(|c| c.network.settings()),
        "network.set" => {
            let update: net::Update = serde_json::from_value(req.params)
                .map_err(|e| format!("bad network settings: {e}"))?;
            try_core(|c| {
                c.network.update(c.ctx.access.secrets(), update)?;
                Ok(c.network.settings())
            })
        }
        // The networks this device keeps, joined or not (each answers with
        // them all, without the secrets).
        "network.profiles" => with_core(|c| c.network.profiles()),
        "network.profile.set" => {
            let update: net::ProfileUpdate = serde_json::from_value(req.params)
                .map_err(|e| format!("bad network settings: {e}"))?;
            edit_network(|network, secrets| network.set_profile(secrets, update))
        }
        "network.profile.remove" => {
            let id = req.params["id"].as_str().ok_or("bad network")?;
            edit_network(|network, secrets| network.remove_profile(secrets, id))
        }
        "network.direct" => set_preference(net::Preference::Direct(
            req.params["direct"].as_bool().ok_or("bad direct choice")?,
        )),
        "network.latency_first" => set_preference(net::Preference::LatencyFirst(
            req.params["latency_first"]
                .as_bool()
                .ok_or("bad latency choice")?,
        )),
        "network.transport" => {
            set_preference(net::Preference::Transport(transport::TransportMode::parse(
                req.params["transport"]
                    .as_str()
                    .ok_or("bad transport choice")?,
            )?))
        }
        "network.udp_fec" => set_preference(net::Preference::UdpFec(transport::UdpFecMode::parse(
            req.params["udp_fec"].as_str().ok_or("bad udp_fec choice")?,
        )?)),
        "network.backend" => {
            let easytier = match &req.params["easytier"] {
                Value::Null => None,
                Value::String(tag) => Some(tag.clone()),
                _ => return Err("bad network backend".into()),
            };
            edit_network(|network, secrets| network.set_backend(secrets, easytier))
        }
        "network.restart" => {
            let id = req.params["id"].as_str().ok_or("network missing")?;
            edit_network(|network, _| network.restart_node(id))
        }
        "session.connect" => {
            let r: Connect = serde_json::from_value(req.params)
                .map_err(|e| format!("bad connect request: {e}"))?;
            let device_id = identity::parse_device_id(&r.device_id)
                .ok_or("a Device ID has 16 hex digits or 9 digits")?;
            try_core(|c| {
                if c.ctx.identity.is_self(&device_id) {
                    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                    if r.nanokvm {
                        let (id, work) = session::local_kvm(&c.ctx, r.take_over)?;
                        c.network.spawn(work);
                        return Ok(json!({"id": id}));
                    }
                    return Err("that is this device's own ID".into());
                }
                // An empty password uses the one saved for this host, if any.
                let saved = r
                    .password
                    .is_empty()
                    .then(|| c.ctx.access.saved_password(&device_id))
                    .flatten();
                let remember = session::Remember {
                    save: r.remember,
                    saved: saved.is_some(),
                };
                let route =
                    net::Choice::ask(&c.ctx, &device_id, r.address.as_deref(), r.route.as_deref());
                let id = c.network.connect(net::Ask {
                    device_id,
                    route,
                    password: saved.unwrap_or(r.password),
                    want: r.want,
                    remember,
                    kind: if r.nanokvm {
                        session::Kind::Nanokvm
                    } else {
                        session::Kind::Desktop
                    },
                })?;
                Ok(json!({"id": id}))
            })
        }
        // A tunnel to a device's own service: the saved password if any,
        // else sign-in keys or the host user's answer (doc/en-us/remote-services.md).
        "tunnel.open" => {
            #[derive(Deserialize)]
            struct Open {
                device_id: String,
                #[serde(default)]
                address: Option<String>,
                #[serde(default)]
                route: Option<String>,
                service: tunnel::Service,
            }
            let r: Open = serde_json::from_value(req.params)
                .map_err(|e| format!("bad tunnel request: {e}"))?;
            let device_id = identity::parse_device_id(&r.device_id)
                .ok_or("a Device ID has 16 hex digits or 9 digits")?;
            try_core(|c| {
                let saved = c.ctx.access.saved_password(&device_id);
                let route =
                    net::Choice::ask(&c.ctx, &device_id, r.address.as_deref(), r.route.as_deref());
                let id = c.network.connect(net::Ask {
                    remember: session::Remember {
                        save: false,
                        saved: saved.is_some(),
                    },
                    password: saved.unwrap_or_default(),
                    device_id,
                    route,
                    want: vec![r.service.permission()],
                    kind: session::Kind::Tunnel(r.service),
                })?;
                Ok(json!({"id": id}))
            })
        }
        // Watches these hosts' status for a while: a lease the GUI renews
        // (doc/en-us/remote-desktop.md, "Host status").
        // Changes a known host's routes: adds or removes an address, or
        // chooses the route (doc/en-us/networking.md, "Routes").
        "routes.set" => {
            #[derive(Deserialize)]
            struct Set {
                device_id: String,
                #[serde(default)]
                add: Option<String>,
                #[serde(default)]
                remove: Option<String>,
                #[serde(default)]
                prefer: Option<String>,
            }
            let r: Set = serde_json::from_value(req.params)
                .map_err(|e| format!("bad routes request: {e}"))?;
            let device_id = identity::parse_device_id(&r.device_id).ok_or("bad Device ID")?;
            let add = match r.add.as_deref().map(str::trim).filter(|a| !a.is_empty()) {
                Some(a) => Some(net::normalize_address(a)?),
                None => None,
            };
            try_core(|c| {
                let host = c.ctx.access.set_routes(
                    &device_id,
                    add.as_deref(),
                    r.remove.as_deref(),
                    r.prefer.as_deref().map(str::trim),
                )?;
                let key = c.ctx.access.resolve_known_id(&device_id);
                if add.is_some() {
                    c.network.probe(vec![key.clone()]);
                }
                Ok(
                    json!({"routes": routes_json(&host, &c.network.probes(&key)), "prefer": host.prefer}),
                )
            })
        }
        // Looks at the addresses of these known hosts in the background;
        // the status shows what was found.
        "routes.probe" => {
            let raw_devices: Vec<String> = serde_json::from_value(req.params["devices"].take())
                .map_err(|e| format!("bad devices: {e}"))?;
            if raw_devices.len() > 16 {
                return Err("too many devices".into());
            }
            let devices: Vec<String> = raw_devices
                .iter()
                .map(|d| identity::parse_device_id(d).ok_or_else(|| "bad Device ID".to_owned()))
                .collect::<Result<_, _>>()?;
            try_core(|c| {
                c.network.probe(devices);
                Ok(json!({}))
            })
        }
        "watch.set" => {
            let raw_devices: Vec<String> = serde_json::from_value(req.params["devices"].take())
                .map_err(|e| format!("bad devices: {e}"))?;
            let devices: Vec<String> = raw_devices
                .iter()
                .map(|d| {
                    identity::parse_device_id(d)
                        .ok_or_else(|| "a Device ID has 16 hex digits or 9 digits".to_owned())
                })
                .collect::<Result<_, _>>()?;
            // Those of them at the slow pace (Home hidden); none from an
            // older GUI.
            let raw_slow: Option<Vec<String>> = serde_json::from_value(req.params["slow"].take())
                .map_err(|e| format!("bad slow: {e}"))?;
            let slow: Vec<String> = raw_slow
                .unwrap_or_default()
                .iter()
                .map(|d| {
                    identity::parse_device_id(d)
                        .ok_or_else(|| "a Device ID has 16 hex digits or 9 digits".to_owned())
                })
                .collect::<Result<_, _>>()?;
            try_core(|c| {
                c.ctx
                    .watching
                    .set(&devices, &slow, &c.network.dialer(), &c.network.handle());
                Ok(json!({}))
            })
        }
        // Waits (without the core's lock) until a session is connected or
        // ended, for at most `timeout_ms`.
        "tunnel.wait" => {
            let id = req.params["id"].as_u64().ok_or("bad session id")?;
            let wait = req.params["timeout_ms"]
                .as_u64()
                .unwrap_or(90_000)
                .min(90_000);
            let sessions = {
                let guard = CORE.lock().map_err(|_| "core state poisoned")?;
                guard
                    .as_ref()
                    .ok_or("the core is not started")?
                    .ctx
                    .sessions
                    .clone()
            };
            Ok(sessions.wait(id, std::time::Duration::from_millis(wait)))
        }
        "credentials.get" => {
            let (device, service) = device_service(&req.params)?;
            try_core(|c| {
                let mut saved = c.ctx.access.saved(&device);
                Ok(json!(saved.service(service).take().unwrap_or_default()))
            })
        }
        "credentials.set" => {
            let (device, service) = device_service(&req.params)?;
            let creds: access::Credentials =
                serde_json::from_value(req.params["credentials"].take())
                    .map_err(|e| format!("bad credentials: {e}"))?;
            try_core(|c| {
                c.ctx
                    .access
                    .save_credentials(&device, service, creds)
                    .map(|()| json!({}))
            })
        }
        // Forgets one service's sign-in, the key a host admitted (`key`),
        // or everything saved for the host (no service).
        "credentials.forget" => {
            let device = req.params["device_id"]
                .as_str()
                .and_then(identity::parse_device_id)
                .ok_or("bad Device ID")?;
            let what = req.params["service"].as_str().unwrap_or("").to_owned();
            try_core(|c| {
                match what.as_str() {
                    "" => c.ctx.access.forget_saved(&device),
                    w => c.ctx.access.forget_credentials(&device, w),
                }
                .map(|()| json!({}))
            })
        }
        "session.identify" => {
            let raw_address = req.params["address"]
                .as_str()
                .ok_or("bad address")?
                .to_owned();
            let timeout = req.params["timeout_ms"]
                .as_u64()
                .map(std::time::Duration::from_millis);
            let via_socks5 = req.params["via_socks5"].as_bool();
            let network_id = req.params["network_id"].as_str().unwrap_or_default();
            let address = net::normalize_address(&raw_address)?;
            // Dialing may take seconds: not under the core's lock.
            let (handle, ctx, assistant) = {
                let guard = CORE.lock().map_err(|_| "core state poisoned")?;
                let c = guard.as_ref().ok_or("the core is not started")?;
                (
                    c.network.handle(),
                    c.ctx.clone(),
                    c.network.assistant_state(),
                )
            };
            Ok(
                match handle.block_on(net::identify_with_assistant_opts(
                    &address, &ctx, &assistant, timeout, via_socks5, network_id,
                )) {
                    Ok(info)
                        if ctx.identity.is_self(info.canonical_id())
                            || ctx.identity.is_self(&info.legacy_id) =>
                    {
                        json!({"failure": "self"})
                    }
                    Ok(info) => {
                        let mut out = json!({
                            "device_id": info.canonical_id(),
                            "legacy_device_id": info.legacy_id,
                        });
                        if let Some(nid) = info.node_id {
                            out["node_id"] = json!(nid);
                        }
                        if let Some(name) = info.name
                            && !name.is_empty()
                        {
                            out["name"] = json!(name);
                        }
                        out
                    }
                    Err(failure) => json!({"failure": failure}),
                },
            )
        }
        "protect.set" => {
            let on = req.params["on"]
                .as_bool()
                .ok_or("bad protected-mode choice")?;
            let password: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["password"].take()).unwrap_or_default();
            // Checking the password stretches it: not under the core's lock.
            let ctx = core_ctx()?;
            let key = ctx.identity.public_key();
            ctx.access
                .set_protected(on, &password, &key)
                .map(|()| json!({}))
        }
        "access.history" => {
            let keep = req.params["keep"].as_bool().ok_or("bad history choice")?;
            try_core(|c| c.ctx.access.keep_history(keep).map(|()| json!({})))
        }
        "device.remove" => {
            let id = req.params["device_id"]
                .as_str()
                .and_then(identity::parse_device_id)
                .ok_or("bad Device ID")?;
            try_core(|c| {
                let mut ids = vec![id.clone()];
                let resolved = c.ctx.access.resolve_known_id(&id);
                if !ids.contains(&resolved) {
                    ids.push(resolved);
                }
                if let Some(leg) = c.ctx.access.known(&id).and_then(|h| h.legacy_id)
                    && !ids.contains(&leg)
                {
                    ids.push(leg);
                }
                let id_refs: Vec<&str> = ids.iter().map(String::as_str).collect();
                c.ctx.sessions.remove_host_ids(&id_refs);
                c.ctx.access.forget_saved(&id)?;
                // A device never connected to has no pinned key.
                let _ = c.ctx.access.forget_host(&id);
                Ok(json!({}))
            })
        }
        // Forgets everything kept for signing in to the host: its password,
        // the key it admitted and its services' sign-ins.
        "password.forget_saved" => {
            let device = req.params["device_id"]
                .as_str()
                .and_then(identity::parse_device_id)
                .ok_or("bad Device ID")?;
            try_core(|c| c.ctx.access.forget_saved(&device).map(|()| json!({})))
        }
        "keys.list" => with_core(|c| keys::list_login(c.ctx.access.secrets())),
        "keys.add" => {
            let name = req.params["name"].as_str().unwrap_or("").to_owned();
            let private: zeroize::Zeroizing<String> =
                serde_json::from_value(req.params["private"].take())
                    .map_err(|_| "the private key is missing")?;
            let hint: Option<keys::KeyType> = match &req.params["type"] {
                Value::Null => None,
                Value::String(s) if s.is_empty() => None,
                v => Some(serde_json::from_value(v.clone()).map_err(|_| "unsupported key type")?),
            };
            try_core(|c| keys::add_login(c.ctx.access.secrets(), &name, &private, hint))
        }
        "keys.remove" => {
            let id = req.params["id"].as_str().ok_or("bad key")?.to_owned();
            try_core(|c| keys::remove_login(c.ctx.access.secrets(), &id).map(|()| json!({})))
        }
        "keys.sign" => {
            let p = &req.params;
            let (Some(id), Some(algorithm), Some(data)) = (
                p["key_id"].as_str(),
                p["algorithm"].as_str(),
                p["data"].as_str(),
            ) else {
                return Err("bad signing request".into());
            };
            // An RSA signature: not under the core's lock.
            keys::sign_ssh(core_ctx()?.access.secrets(), id, algorithm, data)
                .map(|s| json!({"signature": s}))
        }
        "authorized.list" => with_core(|c| json!(keys::authorized(c.ctx.access.secrets()))),
        "authorized.add" => {
            let name = req.params["name"].as_str().unwrap_or("").to_owned();
            let public = req.params["public"]
                .as_str()
                .ok_or("bad public key")?
                .to_owned();
            try_core(|c| {
                keys::add_authorized(c.ctx.access.secrets(), &name, &public).map(|a| json!(a))
            })
        }
        "authorized.set" => {
            let id = req.params["id"].as_str().ok_or("bad key")?.to_owned();
            let off = req.params["off"].as_bool().ok_or("bad switch")?;
            try_core(|c| {
                keys::set_authorized(c.ctx.access.secrets(), &id, off)?;
                if off {
                    c.ctx.access.prune_invalid_resumes();
                }
                Ok(json!({}))
            })
        }
        "authorized.remove" => {
            let id = req.params["id"].as_str().ok_or("bad key")?.to_owned();
            try_core(|c| {
                keys::remove_authorized(c.ctx.access.secrets(), &id)?;
                c.ctx.access.prune_invalid_resumes();
                Ok(json!({}))
            })
        }
        "session.close" => {
            let id = req.params["id"].as_u64().ok_or("bad session id")?;
            try_core(|c| c.ctx.sessions.close(id).map(|()| json!({})))
        }
        "request.decide" => {
            let d: Decide =
                serde_json::from_value(req.params).map_err(|e| format!("bad decision: {e}"))?;
            try_core(|c| {
                let granted = d.allow.then_some(d.permissions);
                c.ctx.access.decide(d.id, granted).map(|()| json!({}))
            })
        }
        "host.serve" => {
            let s: access::Serve = serde_json::from_value(req.params["serve"].take())
                .map_err(|e| format!("bad serve: {e}"))?;
            try_core(|c| {
                c.ctx.access.set_serve(s);
                c.network.reconcile_listeners();
                // Follow GUI without a GUI serves no one: its sessions end.
                if s == access::Serve::None {
                    c.ctx.sessions.close_hosts();
                }
                Ok(json!({}))
            })
        }
        "sessions.close_controllers" => try_core(|c| {
            c.ctx.sessions.close_controllers();
            Ok(json!({}))
        }),
        "agent.restart" => match agent::link() {
            Some(link) => link.restart().map(|()| json!({})),
            None => Err("this engine has no session agent".into()),
        },
        "store.start_over" => start_over().map(|kept| json!({"kept": kept})),
        // A person's remote input may reach Kyokai's windows, or not (the
        // host user's Hide Kyokai from capture). Each session decides per
        // event and tells the helper's agent with it.
        "input.kyokai" => {
            let allow = req.params["allow"].as_bool().ok_or("bad input setting")?;
            input::set_kyokai_input(allow);
            Ok(json!({}))
        }
        // One of Kyokai's windows shows on a Wayland desktop, where it can
        // be neither left out of the picture nor kept from input: while one
        // does, the picture holds and input waits (doc/en-us/remote-desktop.md,
        // "Linux").
        "kyokai.shown" => {
            let shown = req.params["shown"].as_bool().ok_or("bad shown setting")?;
            #[cfg(target_os = "linux")]
            wayland::set_kyokai_shown(shown);
            #[cfg(not(target_os = "linux"))]
            let _ = shown;
            Ok(json!({}))
        }
        "capture.show" => {
            let show = req.params["show"].as_bool().ok_or("bad capture setting")?;
            video::set_show_kyokai(show);
            // In the helper the session agent captures: it follows too.
            if let Some(link) = agent::link() {
                link.show_kyokai(show);
            }
            Ok(json!({}))
        }
        // A text Kyokai is about to put on the clipboard (a password, the
        // Device ID): no session ever offers it. Allowed in protected mode.
        // Android: what the person copied on the device, offered to hosts.
        #[cfg(target_os = "android")]
        "android.clipboard" => {
            // Text, or an image as base64 PNG (8-bit RGBA), offered as is.
            if let Some(png) = req.params["png"].as_str() {
                android::put_clipboard_png(png.to_owned());
                return Ok(Value::Null);
            }
            let text = req.params["text"].as_str().ok_or("bad clipboard text")?;
            android::put_clipboard(text.to_owned());
            Ok(Value::Null)
        }
        // Android: the codecs the app decodes, named to hosts from the next
        // session on.
        #[cfg(target_os = "android")]
        "android.decoders" => {
            let decode: Vec<String> =
                serde_json::from_value(req.params["decode"].clone()).map_err(|_| "bad decoders")?;
            android::set_decoders(decode);
            Ok(Value::Null)
        }
        "clipboard.mine" => {
            let hex = req.params["digest"].as_str().ok_or("bad digest")?;
            clipboard::mine(sha256_hex(hex).ok_or("bad digest")?);
            Ok(Value::Null)
        }
        // Writes a base64 PNG to the system clipboard in an unprivileged child
        // process (`kyokai-svc clip-image`); refused in the privileged helper
        // and session agent.
        "clipboard.set_image" => {
            if agent::link().is_some() || agent::is_agent() {
                return Err("privileged process cannot decode clipboard images".into());
            }
            let png = req.params["png"].as_str().ok_or("bad clipboard image")?;
            if clipboard::write_png_to_system(png) {
                Ok(json!({}))
            } else {
                Err("could not write clipboard image".into())
            }
        }
        "sound.source" => {
            let source = req.params["source"].as_str().ok_or("bad sound source")?;
            audio::set_source(source);
            // In the helper the session agent captures: it follows too.
            if let Some(link) = agent::link() {
                link.sound_source(source);
            }
            Ok(json!({}))
        }
        // This computer's capture cards and serial ports, for the NanoKVM
        // USB its user offers (doc/en-us/remote-services.md, "NanoKVM USB").
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        "nanokvm.devices" => Ok(json!(kvm::devices())),
        "sound.devices" => match agent::link() {
            Some(link) => link.call::<Value>("sound.devices", json!({})),
            None => Ok(json!(audio::devices())),
        },
        "permission.request" => {
            let name = req.params["name"].as_str().ok_or("bad permission")?;
            request_permission(name).map(|granted| json!({"granted": granted}))
        }
        "access.password_grants" => {
            let grants: Vec<access::Permission> =
                serde_json::from_value(req.params["grants"].take())
                    .map_err(|e| format!("bad permissions: {e}"))?;
            try_core(|c| c.ctx.access.set_password_grants(grants).map(|()| json!({})))
        }
        "access.settings" => {
            #[derive(Deserialize)]
            struct Settings {
                password_mode: Option<access::PasswordMode>,
                without_asking: Option<bool>,
                require_pq: Option<bool>,
                by_address: Option<access::ByAddress>,
                service_ports: Option<access::ServicePorts>,
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                nanokvm: Option<kvm::Settings>,
            }
            let p: Settings = serde_json::from_value(req.params)
                .map_err(|e| format!("bad access settings: {e}"))?;
            try_core(|c| {
                if let Some(m) = p.password_mode {
                    c.ctx.access.set_password_mode(m)?;
                }
                if let Some(on) = p.without_asking {
                    c.ctx.access.set_without_asking(on)?;
                }
                if let Some(on) = p.require_pq {
                    c.ctx.access.set_require_pq(on)?;
                }
                if let Some(by) = p.by_address {
                    c.ctx.access.set_by_address(by)?;
                    c.network.accept_by_address();
                }
                if let Some(ports) = p.service_ports {
                    c.ctx.access.set_service_ports(ports)?;
                }
                #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
                if let Some(k) = p.nanokvm {
                    c.ctx.access.set_nanokvm(k)?;
                }
                Ok(json!({}))
            })
        }
        "trusted.list" => with_core(|c| {
            c.ctx
                .access
                .trusted()
                .into_iter()
                .map(|(key, t)| {
                    let mut entry = json!({
                        "key": key,
                        "device_id": t.device_id,
                        "first": t.first,
                        "last": t.last,
                        "granted": t.granted,
                        "about": t.about,
                    });
                    if let Some(leg) = t.legacy_id {
                        entry["legacy_id"] = json!(leg);
                    }
                    entry
                })
                .collect::<Value>()
        }),
        "trusted.remove" => {
            let key = req.params["key"].as_str().ok_or("bad key")?.to_owned();
            try_core(|c| session::untrust(&c.ctx, &key).map(|()| json!({})))
        }
        "host.forget" => {
            let id = req.params["device_id"]
                .as_str()
                .and_then(identity::parse_device_id)
                .ok_or("bad Device ID")?;
            try_core(|c| c.ctx.access.forget_host(&id).map(|()| json!({})))
        }
        "ai.legacy.clear" => try_core(|c| {
            clear_legacy_ai(&c.state_dir, c.ctx.access.secrets())?;
            c.legacy_ai.store(false, Ordering::Relaxed);
            Ok(json!({"cleared": true}))
        }),
        other => Err(format!("unknown method {other:?}")),
    }
}

/// A controller tunnel's next bytes (packet 14) or VNC loopback UDP datagram
/// (packet 18) for the GUI, for `kyokai_media_read`.
/// Returns: None when `session` is no tunnel; else the packet, or why there
/// is none (the wait ran out, or the tunnel ended).
fn tunnel_read(session: u64, wait: std::time::Duration) -> Option<Result<Vec<u8>, media::Empty>> {
    // Never the core's lock (MEDIA).
    let Media { sessions, rt } = media()?;
    let ends = sessions.tunnel(session)?;
    enum Next {
        Tcp(Option<Vec<u8>>),
        Udp(tunnel::UdpDatagram),
    }
    let next = rt.block_on(async {
        let mut down = ends.down.lock().await;
        let mut udp = ends.udp_down.lock().await;
        tokio::time::timeout(wait, async {
            tokio::select! {
                tcp = down.recv() => Next::Tcp(tcp),
                Some(dgram) = udp.recv() => Next::Udp(dgram),
            }
        })
        .await
    });
    Some(match next {
        Ok(Next::Tcp(Some(bytes))) => {
            let mut packet = Vec::with_capacity(1 + bytes.len());
            packet.push(media::packet::TUNNEL);
            packet.extend_from_slice(&bytes);
            Ok(packet)
        }
        Ok(Next::Tcp(None)) => Err(media::Empty::Closed),
        Ok(Next::Udp(dgram)) => {
            let mut packet = Vec::with_capacity(4 + dgram.payload.len());
            dgram.encode_into(media::packet::TUNNEL_UDP, &mut packet);
            Ok(packet)
        }
        Err(_) => Err(media::Empty::Timeout),
    })
}

/// Passes a controller's VNC loopback UDP datagram (`[leg][port_be][payload]`)
/// to a tunnel, dropping when the bounded queue is full.
/// Returns: 0, -1 for a malformed datagram, or -2 when the tunnel ended.
fn tunnel_udp_write(session: u64, bytes: &[u8]) -> i32 {
    let Some(dgram) = tunnel::UdpDatagram::decode(bytes) else {
        return -1;
    };
    let Some(ends) = media().and_then(|m| m.sessions.tunnel(session)) else {
        return -2;
    };
    match ends.udp_up.try_send(dgram) {
        Ok(()) | Err(tokio::sync::mpsc::error::TrySendError::Full(_)) => 0,
        Err(tokio::sync::mpsc::error::TrySendError::Closed(_)) => -2,
    }
}

/// Passes the GUI's bytes to a controller tunnel, waiting for room, for
/// `kyokai_media_write` (outside any runtime).
/// Returns: 0, or -2 when there is no such tunnel or it ended.
fn tunnel_write(session: u64, bytes: &[u8]) -> i32 {
    let Some(ends) = media().and_then(|m| m.sessions.tunnel(session)) else {
        return -2;
    };
    for piece in bytes.chunks(tunnel::PIECE) {
        if ends.up.blocking_send(piece.to_vec()).is_err() {
            return -2;
        }
    }
    0
}

/// Reads a SHA-256 digest written as 64 lowercase hex digits.
/// Returns: None for anything else.
fn sha256_hex(hex: &str) -> Option<[u8; 32]> {
    let b = hex.as_bytes();
    if b.len() != 64 {
        return None;
    }
    let nibble = |c: u8| match c {
        b'0'..=b'9' => Some(c - b'0'),
        b'a'..=b'f' => Some(c - b'a' + 10),
        _ => None,
    };
    let mut out = [0u8; 32];
    for (o, [hi, lo]) in out.iter_mut().zip(b.as_chunks::<2>().0) {
        *o = nibble(*hi)? << 4 | nibble(*lo)?;
    }
    Some(out)
}

/// Reads a credential request's `device_id` and `service`.
fn device_service(params: &Value) -> Result<(String, tunnel::Service), String> {
    let device = params["device_id"]
        .as_str()
        .and_then(identity::parse_device_id)
        .ok_or("bad Device ID")?;
    let service = serde_json::from_value(params["service"].clone())
        .map_err(|_| "bad service: ssh, rdp or vnc")?;
    Ok((device, service))
}

/// Applies a network edit and reads the resulting public profiles under one core lock.
fn edit_network(
    edit: impl FnOnce(&mut net::Network, &store::Secrets) -> Result<(), String>,
) -> Result<Value, String> {
    try_core(|c| {
        edit(&mut c.network, c.ctx.access.secrets())?;
        Ok(c.network.profiles())
    })
}

/// Persists one validated network preference and returns the updated profiles.
fn set_preference(choice: net::Preference) -> Result<Value, String> {
    edit_network(|network, secrets| network.set_preference(secrets, choice))
}

/// Runs an infallible read or update on the active core.
fn with_core(f: impl FnOnce(&mut Core) -> Value) -> Result<Value, String> {
    try_core(|c| Ok(f(c)))
}

fn try_core(f: impl FnOnce(&mut Core) -> Result<Value, String>) -> Result<Value, String> {
    let mut guard = CORE.lock().map_err(|_| "core state poisoned")?;
    let core = guard.as_mut().ok_or("the core is not started")?;
    f(core)
}

/// Atomically updates this device's live unified 16-hex `NodeID` across
/// `Identity`, `StartConfig`, and `Network` peer metadata caches without
/// restarting `kyokai-core`.
fn apply_live_node_id(c: &mut Core, raw: Option<&str>) -> Result<Value, String> {
    let prev = c.ctx.identity.node_id();
    let canonical = c.ctx.identity.set_node_id(raw)?;
    c.cfg.node_id = canonical.clone();
    c.network
        .on_node_id_changed(prev.as_deref(), canonical.as_deref());
    let mut out = json!({
        "device_id": c.ctx.identity.canonical_id(),
        "legacy_device_id": c.ctx.identity.device_id(),
    });
    if let Some(nid) = canonical {
        out["node_id"] = json!(nid);
    }
    Ok(out)
}

/// Restarts a joined network's node for a dialer that found the network
/// announcing a host yet carrying none of its connections
/// (`net::Network::restart_node`).
/// Notes: blocks while the old node stops: call off the network's async
/// threads (`spawn_blocking`).
pub(crate) fn restart_network(id: &str, owner: &Arc<session::Ctx>) -> Result<(), String> {
    // Shutdown can be joining this runtime's blocking workers under CORE.
    let mut guard = CORE.try_lock().map_err(|_| "core busy")?;
    let core = guard
        .as_mut()
        .filter(|c| Arc::ptr_eq(&c.ctx, owner))
        .ok_or("core changed")?;
    core.network.restart_node(id)
}

/// The running core's shared state, for slow work done without the core's
/// lock (an Argon2id key, a signature, a store write).
fn core_ctx() -> Result<Arc<session::Ctx>, String> {
    let guard = CORE.lock().map_err(|_| "core state poisoned")?;
    Ok(guard.as_ref().ok_or("the core is not started")?.ctx.clone())
}

/// Shortest permanent password accepted.
const MIN_PERMANENT: usize = 8;

/// The NanoKVM USB this host offers, for the status: `{on, video,
/// serial}`, or null where there is none.
fn nanokvm_status(access: &access::Access) -> Value {
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    {
        json!(access.nanokvm())
    }
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    {
        let _ = access;
        Value::Null
    }
}

/// Builds the public status. The Go engine can request only per-network snapshots.
/// Notes: the system's permissions (in the macOS helper, a question to its
/// agent) are read after the core's lock is released.
fn status(separate_networks: bool) -> Value {
    let mut persistence = None;
    let mut status = with_core(|c| {
        c.network.reap_stops();
        persistence = Some(c.persistence);
        let node_id = c.ctx.identity.node_id();
        let promoted_ids = c.ctx.access.promoted_ids();
        let mut out = json!({
            "version": c.ctx.version,
            "abi": ABI_VERSION,
            "device_id": c.ctx.identity.canonical_id(),
            "legacy_device_id": c.ctx.identity.device_id(),
            "fingerprint": c.ctx.identity.fingerprint(),
            "pq_fingerprint": c.ctx.identity.pq_fingerprint(),
            "state_dir": c.state_dir,
            "persistence": c.persistence,
            "password_serial": c.password.serial(),
            "network": c.network.status(separate_networks),
            "permanent_password": c.ctx.access.slots.lock().is_ok_and(|s| s.has_permanent()),
            "password_grants": c.ctx.access.password_grants(),
            "password_mode": c.ctx.access.password_mode(),
            "without_asking": c.ctx.access.without_asking(),
            "require_pq": c.ctx.access.require_pq(),
            "service_ports": c.ctx.access.service_ports().status(),
            "nanokvm": nanokvm_status(&c.ctx.access),
            "by_address": c.network.by_address_status(),
            "keeps_history": c.ctx.access.keeps_history(),
            "protected": c.ctx.access.protected(),
            "legacy_ai": c.legacy_ai.load(Ordering::Relaxed),
            "requests": c.ctx.access.pending(),
            "sessions": c.ctx.sessions.list(),
            "watching": c.ctx.watching.list(),
            "watchers": c.ctx.sessions.watchers(),
            "name": c.ctx.about.lock().map(|l| l.chosen().to_owned()).unwrap_or_default(),
            "publish_name": c.ctx.about.lock().is_ok_and(|l| l.publish()),
            "serve": c.ctx.access.serve(),
            "about": c.ctx.about(),
        });
        out["core_generation"] = json!(c.generation);
        // Build each recent entry outside the outer JSON macro's recursion budget.
        out["recent"] = c
            .ctx
            .access
            .recent()
            .into_iter()
            .map(|(id, h)| {
                let password = c.ctx.access.saved_password(&id).is_some();
                let saved = c.ctx.access.saved(&id);
                let key = saved
                    .key
                    .as_ref()
                    .is_some_and(|k| keys::is_login(c.ctx.access.secrets(), k));
                let mut entry = json!({
                    "device_id": id, "last": h.last, "about": h.about, "saved_password": password,
                    "routes": routes_json(&h, &c.network.probes(&id)),
                    "network_route": h.network, "prefer": h.prefer, "features": h.features,
                    "saved": {
                        "password": password, "key": key, "ssh": saved.ssh.is_some(),
                        "rdp": saved.rdp.is_some(), "vnc": saved.vnc.is_some(),
                    },
                });
                entry["assistant_route"] = json!(h.assistant);
                if let Some(leg) = h.legacy_id {
                    entry["legacy_id"] = json!(leg);
                }
                entry
            })
            .collect::<Value>();
        if let Some(nid) = node_id {
            out["node_id"] = json!(nid);
        }
        if !promoted_ids.is_empty() {
            out["promoted_ids"] = json!(promoted_ids);
        }
        out
    })
    .unwrap_or_else(|e| json!({"error": e}));
    if let Some(p) = persistence {
        status["permissions"] = permissions(p);
    }
    status
}

/// A known host's addresses for the status: each with its provenance
/// (`"manual"` or `"auto"`), what earlier sessions remember of it and the
/// latest look at it (`probe`, or null).
fn routes_json(host: &access::KnownHost, probes: &[net::Probe]) -> Value {
    host.routes
        .iter()
        .map(|r| {
            json!({
                "address": r.address, "source": r.source_name(), "added": r.added,
                "last_ok": r.stats.last_ok, "rtt_ms": r.stats.rtt_ms,
                "kbps": r.stats.kbps, "fails": r.stats.fails,
                "probe": probes.iter().find(|p| p.address == r.address),
            })
        })
        .collect()
}

/// The privacy permissions this system asks for and whether they are
/// granted (macOS, with whether the Keychain was refused), or null where it
/// asks for none.
fn permissions(persistence: store::Persistence) -> Value {
    #[cfg(target_os = "macos")]
    {
        let keychain = !matches!(persistence, store::Persistence::Denied);
        // The helper (root) captures and injects through its agent, whose
        // own permissions count; none while no agent is connected.
        let mut p = match agent::link() {
            Some(link) => link
                .call::<mac::Permissions>("permissions", json!({}))
                .unwrap_or(mac::Permissions {
                    screen: false,
                    accessibility: false,
                    keychain,
                }),
            None => mac::permissions(keychain),
        };
        p.keychain = keychain;
        json!(p)
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = persistence;
        Value::Null
    }
}

/// Asks the system for a permission (macOS: `screen`, `accessibility`,
/// `keychain`; Linux: `keychain` reopens the Secret Service store).
/// Returns: whether it is granted now.
/// Side effects: the OS may show its prompt; `keychain` opens the secrets
/// store again interactively and, when it opens, rebuilds the core on it.
fn request_permission(name: &str) -> Result<bool, String> {
    if name == "keychain" {
        return reopen_store(true);
    }
    #[cfg(target_os = "macos")]
    {
        match agent::link() {
            Some(link) => link.call("permission", json!({"name": name})),
            None => mac::request(name),
        }
    }
    #[cfg(not(target_os = "macos"))]
    {
        let _ = name;
        Err("this system asks for no permissions".into())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The log keeps Kyokai's and the vendored capturer's records from
    /// Info up, and of EasyTier's only a node forgetting a peer's routes
    /// (doc/en-us/networking.md, "One-way routes").
    #[test]
    fn the_log_keeps_only_easytiers_forgotten_peers() {
        use log::Level::{Debug, Info, Warn};
        use log::Log as _;
        let line = |t, l, m| StderrLog::line(t, l, m);
        assert_eq!(
            line("kyokai_core::net", Info, "network: hello").as_deref(),
            Some("core INFO: network: hello")
        );
        assert_eq!(line("kyokai_core::net", Debug, "x"), None);
        assert!(line("rustdesk_dxgi", Warn, "x").is_some());
        assert_eq!(
            line(
                EASYTIER_ROUTES,
                Warn,
                "remove_peer from synced_route_info peer_id=3"
            )
            .as_deref(),
            Some("core WARN: easytier: remove_peer from synced_route_info peer_id=3")
        );
        assert_eq!(
            line(EASYTIER_ROUTES, Warn, "stop ospf sync session peer_id=3"),
            None
        );
        assert_eq!(
            line("easytier_core::peers::peer_manager", Warn, EASYTIER_FORGETS),
            None
        );
        assert!(
            StderrLog.enabled(
                &log::Metadata::builder()
                    .target(EASYTIER_ROUTES)
                    .level(Warn)
                    .build()
            )
        );
        assert!(
            !StderrLog.enabled(
                &log::Metadata::builder()
                    .target("easytier_core::x")
                    .level(Warn)
                    .build()
            )
        );
    }

    /// No session may be accepted during temporary startup of a parked store.
    #[test]
    fn move_refuses_sessions_before_activation() {
        let dir = std::env::temp_dir().join(format!("kyokai-inactive-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        std::fs::write(dir.join(backup::MOVED_MARKER), r#"{"to":"helper"}"#).unwrap();
        let cfg: StartConfig =
            serde_json::from_value(json!({"state_dir":dir,"version":"1.4.5","profile":""}))
                .unwrap();
        let access = initial_access(&cfg, Arc::new(store::Secrets::memory())).unwrap();
        std::fs::remove_dir_all(dir).unwrap();
        assert_eq!(access.serve(), access::Serve::None);
    }

    /// A destination with no usable OS key must keep the parked marker intact.
    #[test]
    fn move_refuses_volatile_import() {
        let dir = std::env::temp_dir().join(format!("kyokai-volatile-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let src = store::Secrets::memory();
        identity::Identity::load_or_create(&src).unwrap();
        let doc = backup::export_store(&src, Vec::new(), &dir, "test").unwrap();
        let marker = dir.join(backup::MOVED_MARKER);
        std::fs::write(&marker, r#"{"to":"user"}"#).unwrap();
        let dst = store::Secrets::memory();
        let result = import_core_store(&dst, &dir, &doc, "test", false);
        let parked = marker.exists();
        std::fs::remove_dir_all(dir).unwrap();
        assert!(result.is_err() && parked && dst.get("device_key").is_none());
    }

    /// Regression: a change to the core's secrets and a rebuild of the core
    /// could interleave, and the rebuild dropped the change that reported
    /// success. A change waits for REBUILD (this one changes nothing: it
    /// fails, or the core is not started).
    #[test]
    fn a_change_to_the_secrets_waits_for_a_rebuild() {
        let held = rebuilding();
        let (done_tx, done) = std::sync::mpsc::channel();
        let t = std::thread::spawn(move || {
            let r = replace_identity(|_| Err("unchanged".into()), None);
            let _ = done_tx.send(());
            r
        });
        let wait = std::time::Duration::from_millis(200);
        assert!(done.recv_timeout(wait).is_err(), "it waited");
        drop(held);
        done.recv_timeout(std::time::Duration::from_secs(10))
            .unwrap();
        assert!(t.join().unwrap().is_err());
    }

    fn roundtrip(
        f: unsafe extern "C" fn(*const u8, usize, *mut *mut u8, *mut usize) -> i32,
        input: &str,
    ) -> Value {
        let (mut out, mut len) = (std::ptr::null_mut(), 0usize);
        // SAFETY: valid input slice and output pointers; the buffer is freed below.
        let rc = unsafe { f(input.as_ptr(), input.len(), &mut out, &mut len) };
        assert_eq!(rc, 0);
        // SAFETY: the core returned `out`/`len`.
        let v = serde_json::from_slice(unsafe { std::slice::from_raw_parts(out, len) }).unwrap();
        // SAFETY: freed once.
        unsafe { kyokai_free(out, len) };
        v
    }

    #[test]
    fn digests_are_64_lowercase_hex_digits() {
        let mut want = [0u8; 32];
        want[0] = 0x0f;
        want[31] = 0xa9;
        let ok = format!("0f{}a9", "00".repeat(30));
        for (hex, expect) in [
            (ok.as_str(), Some(want)),
            (&ok[..62], None),
            (&format!("{ok}00"), None),
            (&ok.to_uppercase(), None),
            (&format!("0g{}", &ok[2..]), None),
            ("", None),
        ] {
            assert_eq!(sha256_hex(hex), expect, "{hex}");
        }
    }

    #[test]
    fn abi_version_is_exported_unchanged() {
        assert_eq!(kyokai_abi_version(), ABI_VERSION);
    }

    #[test]
    fn calls_report_errors_as_json_and_password_rotates() {
        let before = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(before["result"]["error"], "the core is not started");
        let dir = std::env::temp_dir().join(format!("kyokai-core-test-{}", std::process::id()));
        // A fresh profile per run: a Keychain item made by another test binary
        // would raise an access prompt that nobody answers on CI.
        let profile = format!("test-{}", std::process::id());
        // The Keychain item outlives the state directory; remove it even when
        // the test fails.
        struct Forget<'a>(&'a str);
        impl Drop for Forget<'_> {
            fn drop(&mut self) {
                store::forget_master_key(self.0);
            }
        }
        let _forget = Forget(&profile);
        let cfg = json!({"version": "0.0.0", "state_dir": dir, "profile": profile}).to_string();
        let started = roundtrip(kyokai_start, &cfg);
        assert_eq!(started["ok"], true, "{started}");
        let id = started["result"]["device_id"].as_str().unwrap().to_owned();
        assert_eq!(id.len(), 9);
        let first =
            roundtrip(kyokai_call, r#"{"method":"password.reveal"}"#)["result"]["temporary"]
                .clone();
        roundtrip(kyokai_call, r#"{"method":"password.regenerate"}"#);
        let second =
            roundtrip(kyokai_call, r#"{"method":"password.reveal"}"#)["result"]["temporary"]
                .clone();
        assert_ne!(first, second);
        let unknown = roundtrip(kyokai_call, r#"{"method":"nope"}"#);
        assert_eq!(unknown["ok"], false);
        // A new identity keeps whom the host serves (regression: a helper
        // without a GUI served everyone after a store moved in).
        roundtrip(
            kyokai_call,
            r#"{"method":"host.serve","params":{"serve":"none"}}"#,
        );
        let reset = roundtrip(kyokai_call, r#"{"method":"identity.reset"}"#);
        assert_eq!(reset["ok"], true, "{reset}");
        let after = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(after["result"]["serve"], "none");
        // Regression: the media paths locked the core for every packet, so
        // a long hold of it froze a controller's video, input and tunnels.
        // With the core's lock held here, they still answer (a deadlock
        // otherwise).
        {
            let _held = CORE.lock().unwrap();
            let mut buf = [0u8; 8];
            // SAFETY: `buf` has 8 writable bytes.
            let read = unsafe { kyokai_media_read(999, buf.as_mut_ptr(), buf.len(), 10) };
            assert_eq!(read, -2);
            let packet = [media::packet::TUNNEL, 1, 2];
            // SAFETY: `packet` has `packet.len()` readable bytes.
            let write = unsafe { kyokai_media_write(999, packet.as_ptr(), packet.len()) };
            assert_eq!(write, -2);
        }
        let digest = "ab".repeat(32);
        let mine = roundtrip(
            kyokai_call,
            &json!({"method": "clipboard.mine", "params": {"digest": digest}}).to_string(),
        );
        assert_eq!(mine, json!({"ok": true, "result": null}));
        let bad = roundtrip(
            kyokai_call,
            r#"{"method":"clipboard.mine","params":{"digest":"AB"}}"#,
        );
        assert_eq!(bad["ok"], false);

        // Unified 4x4 NodeID runtime update, dual-ID validation, and Assistant RPCs.
        let set_nid = roundtrip(
            kyokai_call,
            r#"{"method":"identity.set_node_id","params":{"node_id":"mg:0123-4567-89AB-CDEF"}}"#,
        );
        assert_eq!(set_nid["ok"], true, "{set_nid}");
        assert_eq!(set_nid["result"]["device_id"], "0123456789abcdef");
        assert_eq!(set_nid["result"]["node_id"], "0123456789abcdef");
        assert_eq!(
            set_nid["result"]["legacy_device_id"]
                .as_str()
                .unwrap()
                .len(),
            9
        );
        let st_nid = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(st_nid["result"]["device_id"], "0123456789abcdef");
        assert_eq!(st_nid["result"]["node_id"], "0123456789abcdef");
        assert_eq!(
            st_nid["result"]["legacy_device_id"],
            set_nid["result"]["legacy_device_id"]
        );
        // Reject all-zero or malformed NodeID.
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"identity.set_node_id","params":{"node_id":"0000000000000000"}}"#,
            )["ok"],
            false
        );
        // Live runtime NodeID hot-update via `device.set_node_id` without restart.
        let hot = roundtrip(
            kyokai_call,
            r#"{"method":"device.set_node_id","params":{"node_id":"mg:FEDC-BA98-7654-3210"}}"#,
        );
        assert_eq!(hot["ok"], true, "{hot}");
        assert_eq!(hot["result"]["device_id"], "fedcba9876543210");
        assert_eq!(hot["result"]["node_id"], "fedcba9876543210");
        assert_eq!(
            hot["result"]["legacy_device_id"],
            set_nid["result"]["legacy_device_id"]
        );
        let st_hot = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(st_hot["result"]["device_id"], "fedcba9876543210");
        assert_eq!(st_hot["result"]["node_id"], "fedcba9876543210");
        // `device.set_node_id` rejects missing, empty, null, all-zero, or invalid NodeIDs.
        for bad_call in [
            r#"{"method":"device.set_node_id","params":{}}"#,
            r#"{"method":"device.set_node_id","params":{"node_id":null}}"#,
            r#"{"method":"device.set_node_id","params":{"node_id":""}}"#,
            r#"{"method":"device.set_node_id","params":{"node_id":"0000000000000000"}}"#,
            r#"{"method":"device.set_node_id","params":{"node_id":"not-16-hex"}}"#,
        ] {
            assert_eq!(roundtrip(kyokai_call, bad_call)["ok"], false, "{bad_call}");
        }
        // Self-dial is rejected by BOTH the hot-updated 16-hex NodeID and 9-digit legacy ID.
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"session.connect","params":{"device_id":"fedc ba98 7654 3210","password":""}}"#,
            )["ok"],
            false
        );
        // Restore earlier NodeID via `device.set_node_id` so subsequent watch.set
        // test targets a remote peer cleanly.
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"device.set_node_id","params":{"node_id":"0123456789abcdef"}}"#,
            )["ok"],
            true
        );
        // Self-dial is rejected by BOTH 16-hex NodeID and 9-digit legacy ID.
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"session.connect","params":{"device_id":"0123 4567 89ab cdef","password":""}}"#,
            )["ok"],
            false
        );
        // watch.set accepts BOTH 16-hex NodeIDs (with hyphens/mg:) and 9-digit legacy IDs.
        let watch_ok = roundtrip(
            kyokai_call,
            r#"{"method":"watch.set","params":{"devices":["mg:fedc-ba98-7654-3210","482916735"],"slow":["fedcba9876543210"]}}"#,
        );
        assert_eq!(watch_ok["ok"], true, "{watch_ok}");
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"watch.set","params":{"devices":["not-an-id"]}}"#,
            )["ok"],
            false
        );
        // assistant.sync and assistant.routes roundtrip cleanly, including direct_endpoints.
        let mut sync = json!({"method":"assistant.sync","params":{
            "enabled":true,"connected":true,"dataplane":"userspace_socks5",
            "socks5_addr":"127.0.0.1:19877",
            "direct_endpoints":["192.168.1.20:47310","workstation.local:47310","127.0.0.1:47310","et.net"],
            "peers":[{"node_id":"fedcba9876543210","endpoints":["10.0.0.2:47310"],"network_kind":"easytier","via_socks5":true}]
        }});
        let sync_ok = roundtrip(kyokai_call, &sync.to_string());
        assert_eq!(sync_ok["ok"], true, "{sync_ok}");
        // While host.serve == "none", advertised direct endpoints stay empty.
        let st_none = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(st_none["result"]["by_address"]["endpoints"], json!([]));
        // Enabling host.serve == "all" + announced external URL surfaces clean endpoints.
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"host.serve","params":{"serve":"all"}}"#,
            )["ok"],
            true
        );
        let ba_set = roundtrip(
            kyokai_call,
            r#"{"method":"access.settings","params":{"by_address":{"on":true,"ranges":["192.168.0.0/16"],"announced":"https://home.example.com:54321/kyokai"}}}"#,
        );
        assert_eq!(ba_set["ok"], true, "{ba_set}");
        let st_ba = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        assert_eq!(
            st_ba["result"]["by_address"]["announced"],
            "home.example.com:54321"
        );
        // Detection before a successful bind must not survive a listener change.
        let bound = &st_ba["result"]["by_address"];
        assert_eq!(bound["endpoints"], json!(["home.example.com:54321"]));
        let port = u16::try_from(bound["port"].as_u64().unwrap()).unwrap();
        assert_ne!(port, 0);
        sync["params"]["direct_endpoints"] = json!([
            format!("192.168.1.20:{port}"),
            format!("workstation.local:{port}"),
            format!("127.0.0.1:{port}"),
            "et.net"
        ]);
        assert_eq!(roundtrip(kyokai_call, &sync.to_string())["ok"], true);
        let refreshed = roundtrip(kyokai_call, r#"{"method":"status"}"#);
        let suffix = if port == net::KYOKAI_PORT {
            String::new()
        } else {
            format!(":{port}")
        };
        assert_eq!(
            refreshed["result"]["by_address"]["endpoints"],
            json!([
                format!("192.168.1.20{suffix}"),
                format!("workstation.local{suffix}"),
                "home.example.com:54321"
            ])
        );
        assert_eq!(
            roundtrip(
                kyokai_call,
                r#"{"method":"access.settings","params":{"by_address":{"on":false,"ranges":["192.168.0.0/16"],"announced":""}}}"#,
            )["ok"],
            true
        );
        let routes_ok = roundtrip(
            kyokai_call,
            r#"{"method":"assistant.routes","params":{"replace":false,"peers":[{"node_id":"1122334455667788","endpoints":["100.64.0.2:47310"],"network_kind":"tailscale"}]}}"#,
        );
        assert_eq!(routes_ok["ok"], true, "{routes_ok}");
        assert_eq!(routes_ok["result"]["peers"], 2);
        let sync_off = roundtrip(
            kyokai_call,
            r#"{"method":"assistant.sync","params":{"enabled":false,"connected":false}}"#,
        );
        assert_eq!(sync_off["ok"], true, "{sync_off}");

        kyokai_stop();
        assert!(media().is_none(), "stopping clears the media paths");
        let _ = std::fs::remove_dir_all(dir);
        // Regression: every run left a `master-key.test-<pid>` Keychain item.
        assert!(
            store::forget_master_key(&profile),
            "the Keychain item remains"
        );
    }

    #[test]
    fn legacy_ai_detection_and_cleanup_cover_files_dirs_and_secrets() {
        let dir = std::env::temp_dir().join(format!("kyokai-legacy-ai-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = store::Secrets::memory();
        assert!(!detect_legacy_ai(&dir, &secrets));

        secrets.set("ai.openai.key", "sk-test").unwrap();
        secrets.set("other_secret", "keep-me").unwrap();
        std::fs::write(dir.join("ai.json"), "{}").unwrap();
        std::fs::write(dir.join("ai-tasks.json"), "[]").unwrap();
        std::fs::create_dir_all(dir.join("ai-conversations")).unwrap();
        std::fs::write(dir.join("ai-conversations").join("1.json"), "{}").unwrap();
        assert!(detect_legacy_ai(&dir, &secrets));

        clear_legacy_ai(&dir, &secrets).unwrap();
        assert!(!detect_legacy_ai(&dir, &secrets));
        assert_eq!(secrets.get("ai.openai.key"), None);
        assert_eq!(
            secrets.get("other_secret").as_deref().map(String::as_str),
            Some("keep-me")
        );
        assert!(!dir.join("ai.json").exists());
        assert!(!dir.join("ai-tasks.json").exists());
        assert!(!dir.join("ai-conversations").exists());
        let _ = std::fs::remove_dir_all(&dir);
    }

    #[test]
    fn denied_store_rebuild_rules() {
        for (next, want) in [
            (store::Persistence::OsStore, true),
            (store::Persistence::Unreadable, true),
            (store::Persistence::Denied, false),
            (store::Persistence::MemoryOnly, false),
        ] {
            assert_eq!(should_rebuild_from_denied(next), want);
        }
    }
}
