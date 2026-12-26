//! The session agent (doc/en-us/run-modes.md, "The session agent").
//!
//! In the helper modes the engine runs as SYSTEM in session 0, which has no
//! desktop. It starts a copy of kyokai-svc as SYSTEM in the console session
//! (`kyokai-svc agent`), which follows the input desktop (also the UAC
//! secure desktop and the lock screen) and does the desktop's work there:
//! capture and encoding, input, the pointer and the clipboard. Only encoded
//! video, input events, clipboard text, images this computer copied and the
//! paths of copied files cross between them; nothing decodes remote media.
//!
//! This module is both ends: [`Link`] in the helper, [`serve`] in the agent.
//! Video, input, the pointer and the clipboard check [`link`] and send their
//! work through it when it is set.
//!
//! On macOS the helper is a root LaunchDaemon and the agent a LaunchAgent
//! in the signed-in user's session (and at the login window); they meet on
//! a Unix socket instead of the two pipes. The Linux system and user units
//! meet over the same protocol in the active seat's graphical session.
#![cfg_attr(not(windows), allow(dead_code))]

use crate::input::{Area, Event};
use crate::media::VideoStart;
use crate::video::{Choice, Display, Encoded, Targets};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::HashMap;
use std::io::{BufWriter, Read, Write};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, OnceLock, mpsc as std_mpsc};
use std::time::{Duration, Instant};
use tokio::sync::mpsc;

/// Message kinds on the pipes, after a u32 little-endian length.
const JSON: u8 = 0;
/// A video frame: stream u32, flags u8, presentation time u64, capture to
/// frame in µs u32, bytes.
const VIDEO: u8 = 1;
/// A sound packet: stream u32, Opus bytes.
const AUDIO: u8 = 3;

/// Longest message accepted (a 4K BGRA screenshot is 33 MB).
const MAX_MESSAGE: usize = 64 << 20;

/// How long a call waits for the agent.
const CALL_TIMEOUT: Duration = Duration::from_secs(5);

/// What a call answers while no agent is connected.
pub const NO_DESKTOP: &str = "the desktop is not available (no session agent)";

/// The helper's link, set when the engine runs as the helper.
static LINK: OnceLock<Arc<Link>> = OnceLock::new();

/// Whether this process is the agent (its capture threads follow the input
/// desktop).
static AGENT: AtomicBool = AtomicBool::new(false);

/// The current Unix agent connection owns its log channel. The global reference
/// must let it go on disconnect so the writer can release the old socket.
static LOG_TO_HELPER: Mutex<std::sync::Weak<std_mpsc::Sender<String>>> =
    Mutex::new(std::sync::Weak::new());

/// Sends one of this Unix agent's log lines to its current helper.
pub(crate) fn forward_log(line: &str) {
    if let Some(tx) = LOG_TO_HELPER.lock().ok().and_then(|slot| slot.upgrade()) {
        let _ = tx.send(line.to_owned());
    }
}

/// The helper's link to its agent, when this engine is the helper.
pub fn link() -> Option<&'static Arc<Link>> {
    LINK.get()
}

/// Whether this process is the session agent.
pub fn is_agent() -> bool {
    AGENT.load(Ordering::Relaxed)
}

/// Writes one message.
fn write_message(w: &mut impl Write, kind: u8, parts: &[&[u8]]) -> std::io::Result<()> {
    let len = 1 + parts.iter().map(|p| p.len()).sum::<usize>();
    w.write_all(&(len as u32).to_le_bytes())?;
    w.write_all(&[kind])?;
    for p in parts {
        w.write_all(p)?;
    }
    w.flush()
}

/// Reads one message: its kind and body (read apart, so the body is not
/// moved to drop the kind: a video frame's crosses once).
fn read_message(r: &mut impl Read) -> std::io::Result<(u8, Vec<u8>)> {
    let mut head = [0u8; 5];
    r.read_exact(&mut head[..4])?;
    let len = u32::from_le_bytes(head[..4].try_into().expect("4 bytes")) as usize;
    if len == 0 || len > MAX_MESSAGE {
        return Err(std::io::Error::other("bad agent message length"));
    }
    r.read_exact(&mut head[4..])?;
    let mut body = vec![0u8; len - 1];
    r.read_exact(&mut body)?;
    Ok((head[4], body))
}

/// A reply the link waits for.
enum Reply {
    Json(Result<Value, String>),
}

/// A video stream the agent produces for one session.
struct Stream {
    tx: mpsc::Sender<Encoded>,
    /// A frame did not fit while the session was busy: the frames up to
    /// the next key frame cannot be decoded without it and are left out.
    skipping: bool,
    /// When the agent was last asked for a key frame while skipping.
    asked: Option<Instant>,
}

/// How often a stream that skips frames asks its agent for a key frame
/// again: the key frame asked for may find the channel still full.
const KEY_AGAIN: Duration = Duration::from_millis(250);

/// A video stream of the agent, held by the session's source: dropping it
/// closes the stream at once, ahead of any stream the session opens next,
/// so that the agent lets go of its encoder first (the thread following
/// the stream would close it only at its next look at `stop`).
pub struct AgentVideo {
    link: Arc<Link>,
    stream: u32,
}

impl Drop for AgentVideo {
    fn drop(&mut self) {
        let _ = self
            .link
            .send("video.close", json!({"stream": self.stream}));
        self.link
            .streams
            .lock()
            .expect("agent link")
            .remove(&self.stream);
    }
}

/// The helper's end: calls into the agent and the video it streams.
pub struct Link {
    out: Mutex<Option<BufWriter<Box<dyn Write + Send>>>>,
    next: AtomicU64,
    waiting: Mutex<HashMap<u64, std_mpsc::Sender<Reply>>>,
    streams: Mutex<HashMap<u32, Stream>>,
    /// The sound streams, by the same numbering as the video's.
    sounds: Mutex<HashMap<u32, mpsc::Sender<Vec<u8>>>>,
    next_stream: AtomicU32,
    /// Counts the agents attached: only the newest one's end clears the
    /// link (an older connection may end after a newer agent attached).
    generation: AtomicU64,
    /// A wake asked for while no agent was attached, sent to the next one.
    wake_pending: AtomicBool,
}

impl Link {
    fn new() -> Link {
        Link {
            out: Mutex::new(None),
            next: AtomicU64::new(1),
            waiting: Mutex::default(),
            streams: Mutex::default(),
            sounds: Mutex::default(),
            next_stream: AtomicU32::new(1),
            generation: AtomicU64::new(0),
            wake_pending: AtomicBool::new(false),
        }
    }

    /// Releases the previous agent's callers and stream receivers while the writer is locked.
    fn retire_calls(&self) {
        self.waiting.lock().expect("agent link").clear();
        self.streams.lock().expect("agent link").clear();
        self.sounds.lock().expect("agent link").clear();
    }

    /// Attaches one authenticated Unix peer and ties the cloned reader to its writer.
    #[cfg(unix)]
    fn attach_socket(
        self: &Arc<Self>,
        stream: std::os::unix::net::UnixStream,
    ) -> std::io::Result<()> {
        self.attach(
            Box::new(stream.try_clone()?),
            Box::new(socket::Writer(stream)),
        );
        Ok(())
    }

    /// Uses a newly connected agent: `out` carries requests to it, `input`
    /// its replies and video, read on a thread of its own until it ends.
    /// Side effects: when the agent goes, every call waiting fails and every
    /// video stream ends.
    fn attach(self: &Arc<Self>, input: Box<dyn Read + Send>, out: Box<dyn Write + Send>) {
        let generation = {
            let mut writer = self.out.lock().expect("agent link");
            let generation = self.generation.fetch_add(1, Ordering::Relaxed) + 1;
            if writer.is_some() {
                self.retire_calls();
            }
            *writer = Some(BufWriter::new(out));
            generation
        };
        if self.wake_pending.swap(false, Ordering::Relaxed) {
            self.wake_display();
        }
        // A new agent captures as the host user chose: Kyokai's windows
        // shown or not, and the sound to share (regression: an agent that
        // started again shared what the computer plays, whatever was chosen).
        self.show_kyokai(crate::video::show_kyokai());
        self.sound_source(&crate::audio::chosen().1);
        let link = self.clone();
        std::thread::spawn(move || {
            let mut input = input;
            while let Ok((kind, body)) = read_message(&mut input) {
                if link.generation.load(Ordering::Relaxed) != generation {
                    return;
                }
                link.received(kind, body);
            }
            let mut writer = link.out.lock().expect("agent link");
            if link.generation.load(Ordering::Relaxed) != generation {
                return;
            }
            *writer = None;
            link.retire_calls();
        });
    }

    /// Hands one message from the agent to whoever waits for it; a frame,
    /// sound or a screenshot keeps the message's buffer, its header drained.
    fn received(&self, kind: u8, mut body: Vec<u8>) {
        match kind {
            JSON => {
                let Ok(v) = serde_json::from_slice::<Value>(&body) else {
                    return;
                };
                // A line of the Unix agent's log, kept in the helper's.
                if let Some(line) = v["log"].as_str() {
                    eprintln!("{} agent {line}", crate::now());
                    return;
                }
                // A stream whose capture ended (its thread could not follow
                // the input desktop, its encoder failed twice): the session
                // sees its frames end and opens it again.
                if let Some(stream) = v["ended"].as_u64() {
                    self.streams
                        .lock()
                        .expect("agent link")
                        .remove(&(stream as u32));
                    return;
                }
                let Some(id) = v["id"].as_u64() else {
                    return;
                };
                let reply = match v.get("err").and_then(Value::as_str) {
                    Some(e) => Err(e.to_owned()),
                    None => Ok(v["ok"].clone()),
                };
                if let Some(w) = self.waiting.lock().expect("agent link").remove(&id) {
                    let _ = w.send(Reply::Json(reply));
                }
            }
            VIDEO if body.len() >= 17 => {
                let stream = u32::from_le_bytes(body[0..4].try_into().expect("4 bytes"));
                let flags = body[4];
                let pts = u64::from_le_bytes(body[5..13].try_into().expect("8 bytes"));
                let took_us = u32::from_le_bytes(body[13..17].try_into().expect("4 bytes"));
                let key = flags & crate::media::KEY_FRAME != 0;
                let mut ask = false;
                if let Some(s) = self.streams.lock().expect("agent link").get_mut(&stream) {
                    let kept = (key || !s.skipping) && {
                        body.drain(..17);
                        let frame = Encoded {
                            flags,
                            pts,
                            data: body,
                            took_us,
                        };
                        // A full channel drops this frame, and the ones
                        // after it until a key frame, which the agent is
                        // asked for.
                        match s.tx.try_send(frame) {
                            Ok(()) => true,
                            Err(mpsc::error::TrySendError::Full(_)) => false,
                            Err(mpsc::error::TrySendError::Closed(_)) => true,
                        }
                    };
                    if kept {
                        (s.skipping, s.asked) = (false, None);
                    } else {
                        // Asked again while frames are left out, a dropped
                        // key frame too (regression: one that found the
                        // channel full was never asked for again, and the
                        // picture stopped for good).
                        s.skipping = true;
                        ask = s.asked.is_none_or(|t| t.elapsed() >= KEY_AGAIN);
                        if ask {
                            s.asked = Some(Instant::now());
                        }
                    }
                }
                if ask {
                    let _ = self.send("video.key", json!({"stream": stream}));
                }
            }
            AUDIO if body.len() >= 4 => {
                let stream = u32::from_le_bytes(body[0..4].try_into().expect("4 bytes"));
                if let Some(tx) = self.sounds.lock().expect("agent link").get(&stream) {
                    // A session that falls behind loses sound, not time.
                    body.drain(..4);
                    let _ = tx.try_send(body);
                }
            }
            _ => {}
        }
    }

    /// Sends a request without waiting.
    fn send(&self, op: &str, params: Value) -> Result<(), String> {
        self.post(0, op, params, None)
    }

    /// Registers the caller and writes its request to the same agent, even during a switch.
    fn post(
        &self,
        id: u64,
        op: &str,
        mut params: Value,
        reply: Option<std_mpsc::Sender<Reply>>,
    ) -> Result<(), String> {
        params["op"] = json!(op);
        params["id"] = json!(id);
        let body = serde_json::to_vec(&params).map_err(|e| e.to_string())?;
        let mut out = self.out.lock().expect("agent link");
        let w = out.as_mut().ok_or(NO_DESKTOP)?;
        if let Some(tx) = reply {
            self.waiting.lock().expect("agent link").insert(id, tx);
        }
        write_message(w, JSON, &[&body]).map_err(|_| NO_DESKTOP.to_string())
    }

    /// Sends a request and waits for its reply.
    fn request(&self, op: &str, params: Value) -> Result<Reply, String> {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = std_mpsc::channel();
        if let Err(e) = self.post(id, op, params, Some(tx)) {
            self.waiting.lock().expect("agent link").remove(&id);
            return Err(e);
        }
        rx.recv_timeout(CALL_TIMEOUT).map_err(|_| {
            self.waiting.lock().expect("agent link").remove(&id);
            NO_DESKTOP.to_string()
        })
    }

    /// Sends a request and decodes its JSON reply.
    pub(crate) fn call<T: for<'de> Deserialize<'de>>(
        &self,
        op: &str,
        params: Value,
    ) -> Result<T, String> {
        match self.request(op, params)? {
            Reply::Json(r) => serde_json::from_value(r?).map_err(|e| e.to_string()),
        }
    }

    /// Asks the agent to exit, so that its supervisor (the helper on
    /// Windows, launchd on macOS) starts it anew: macOS counts a privacy
    /// grant only in a process started after it.
    pub fn restart(&self) -> Result<(), String> {
        self.send("exit", json!({}))
    }

    /// The agent's displays (empty without an agent).
    pub fn displays(&self) -> Vec<Display> {
        self.call("displays", json!({})).unwrap_or_default()
    }

    /// Starts a video stream in the agent: `display` (the primary when
    /// None) in the first of `choices` that opens; its frames go to `tx`,
    /// and `key` and `targets` are followed until `stop` is set.
    /// Returns: the stream's start, the display shown and the stream, whose
    /// drop closes it, or why the agent cannot start it (the link is down,
    /// or the agent has no display or encoder): the caller shows the
    /// placeholder and tries again.
    #[allow(clippy::too_many_arguments)]
    pub fn open_video(
        self: &Arc<Self>,
        display: Option<Display>,
        choices: &[Choice],
        want: crate::video::Want,
        tx: mpsc::Sender<Encoded>,
        key: Arc<AtomicBool>,
        targets: Arc<Targets>,
        stop: Arc<AtomicBool>,
    ) -> Result<(VideoStart, Option<Display>, AgentVideo), String> {
        let stream = self.next_stream.fetch_add(1, Ordering::Relaxed);
        self.streams.lock().expect("agent link").insert(
            stream,
            Stream {
                tx,
                skipping: false,
                asked: None,
            },
        );
        #[derive(Deserialize)]
        struct Opened {
            start: VideoStart,
            display: Option<Display>,
        }
        let opened: Opened = match self.call(
            "video.open",
            json!({"stream": stream, "display": display, "choices": choices, "want": want}),
        ) {
            Ok(o) => o,
            Err(e) => {
                self.streams.lock().expect("agent link").remove(&stream);
                // An open that timed out may still finish in the agent, which
                // handles requests in turn: this close follows it there.
                let _ = self.send("video.close", json!({"stream": stream}));
                return Err(e);
            }
        };
        // The helper has not seen the stream dimensions until now. Mirror
        // the opened encoder's target before forwarding room updates, so
        // the first one cannot replace the negotiated rate with 4 Mbit/s.
        let start = &opened.start;
        let kbps = crate::video::bitrate_kbps_for_fps(
            start.width,
            start.height,
            want.ratio,
            &start.codec,
            start.hardware,
            want.fps,
        );
        targets
            .bitrate
            .store(kbps.saturating_mul(1000), Ordering::Relaxed);
        // Follows the session's requests on the stream's behalf, waking
        // immediately via `Targets::wake` instead of sleeping 20 ms per poll.
        let link = self.clone();
        std::thread::spawn(move || {
            let mut sent = (0, 0, 0, false);
            while !stop.load(Ordering::Relaxed) {
                if key.swap(false, Ordering::Relaxed) {
                    let _ = link.send("video.key", json!({"stream": stream}));
                }
                let now = (
                    targets.fps.load(Ordering::Relaxed),
                    targets.bitrate.load(Ordering::Relaxed),
                    targets.room.load(Ordering::Relaxed),
                    targets.congested.load(Ordering::Relaxed),
                );
                if now != sent {
                    sent = now;
                    let _ = link.send(
                        "video.targets",
                        json!({"stream": stream, "fps": now.0, "bitrate": now.1, "room": now.2, "congested": now.3}),
                    );
                }
                targets.nap(Duration::from_millis(50));
            }
        });
        let video = AgentVideo {
            link: self.clone(),
            stream,
        };
        Ok((opened.start, opened.display, video))
    }

    /// Starts the computer's sound in the agent for one session.
    /// Returns: the source, or why the agent cannot capture it.
    pub fn open_audio(self: &Arc<Self>) -> Result<crate::audio::Source, String> {
        let stream = self.next_stream.fetch_add(1, Ordering::Relaxed);
        let (tx, rx) = mpsc::channel(50);
        self.sounds.lock().expect("agent link").insert(stream, tx);
        if let Err(e) = self.call::<Value>("audio.open", json!({"stream": stream})) {
            self.sounds.lock().expect("agent link").remove(&stream);
            return Err(e);
        }
        Ok(crate::audio::Source::from_agent(rx, self.clone(), stream))
    }

    /// Stops a sound stream the agent captures.
    pub fn close_audio(&self, stream: u32) {
        self.sounds.lock().expect("agent link").remove(&stream);
        let _ = self.send("audio.close", json!({"stream": stream}));
    }

    /// Tells the agent whether its captures show Kyokai's windows.
    pub fn show_kyokai(&self, show: bool) {
        let _ = self.send("capture.show", json!({"show": show}));
    }

    /// Tells the agent which sound to share ("" for what the computer
    /// plays, else an input device's id).
    pub fn sound_source(&self, source: &str) {
        let _ = self.send("sound.source", json!({"source": source}));
    }

    /// A new input session in the agent.
    pub fn injector(&self) -> u64 {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let _ = self.send("input.open", json!({"injector": id}));
        id
    }

    /// Injects an event through the agent's injector `id`, without waiting
    /// for the agent's answer, which nobody reads: a person's input never
    /// holds up the session (each key and click used to wait for it on one
    /// of the network's two threads).
    /// Inputs: `kyokai` says whether the event may reach Kyokai's own windows,
    /// which this engine decides for a person's input (the agent keeps no state
    /// of its own about it).
    /// Returns: whether it was sent (false without an agent).
    pub fn inject(&self, id: u64, e: &Event, area: Option<Area>, kyokai: bool) -> bool {
        self.send(
            "input",
            json!({"injector": id, "event": e, "area": area, "kyokai": kyokai}),
        )
        .is_ok()
    }

    /// Releases what injector `id` holds.
    pub fn release(&self, id: u64) {
        let _ = self.send("input.release", json!({"injector": id}));
    }

    /// Ends injector `id`.
    pub fn drop_injector(&self, id: u64) {
        let _ = self.send("input.close", json!({"injector": id}));
    }

    /// Opens a session-scoped display mode controller in the agent.
    #[cfg(any(windows, target_os = "macos"))]
    pub fn open_display_mode(&self) -> u64 {
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        let _ = self.send("display.open", json!({"injector": id}));
        id
    }

    /// Applies a dynamic resolution / macOS Virtual Retina Display config in the agent.
    #[cfg(any(windows, target_os = "macos"))]
    pub fn apply_display_mode(
        &self,
        id: u64,
        width: u32,
        height: u32,
        scale: u32,
        virtual_display: Option<bool>,
    ) -> Option<crate::display_mode::Applied> {
        self.call(
            "display.apply",
            json!({
                "injector": id,
                "width": width,
                "height": height,
                "scale": scale,
                "virtual_display": virtual_display,
            }),
        )
        .ok()
        .flatten()
    }

    /// Bootstraps a headless virtual Retina display in the agent (macOS).
    #[cfg(any(windows, target_os = "macos"))]
    pub fn ensure_headless_display(&self, id: u64) -> Option<crate::display_mode::Applied> {
        self.call("display.headless", json!({"injector": id}))
            .ok()
            .flatten()
    }

    /// Restores the display mode owned by controller `id` in the agent.
    #[cfg(any(windows, target_os = "macos"))]
    pub fn restore_display_mode(&self, id: u64) -> bool {
        self.call("display.restore", json!({"injector": id}))
            .unwrap_or(false)
    }

    /// Closes display mode controller `id` in the agent, restoring any active mode.
    #[cfg(any(windows, target_os = "macos"))]
    pub fn close_display_mode(&self, id: u64) {
        let _ = self.send("display.close", json!({"injector": id}));
    }

    /// Locks the screen of the console session.
    /// Returns: whether Windows locked it (false without an agent).
    pub fn lock_screen(&self) -> bool {
        self.call("lock", json!({})).unwrap_or(false)
    }

    /// Wakes the console session's displays (`crate::power::wake_display`).
    /// Side effects: while no agent is attached the wake waits for the next
    /// one (a display left dark otherwise stays dark).
    pub fn wake_display(&self) {
        if self.send("wake", json!({})).is_err() {
            self.wake_pending.store(true, Ordering::Relaxed);
        }
    }

    /// Blocks or unblocks the host's own input for injector `id`.
    /// Returns: whether it is blocked for it now (false without an agent).
    pub fn block_input(&self, id: u64, on: bool) -> bool {
        self.call("input.block", json!({"injector": id, "on": on}))
            .unwrap_or(false)
    }

    /// Turns privacy mode on or off for injector `id`.
    /// Returns: whether it is on for it now (false without an agent).
    pub fn privacy(&self, id: u64, on: bool) -> bool {
        self.call("privacy", json!({"injector": id, "on": on}))
            .unwrap_or(false)
    }

    /// Whether privacy mode is still on for injector `id`.
    pub fn privacy_on(&self, id: u64) -> bool {
        self.call("privacy.on", json!({"injector": id}))
            .unwrap_or(false)
    }

    /// Whether the host's input is still blocked for injector `id`.
    pub fn input_blocked(&self, id: u64) -> bool {
        self.call("input.blocked", json!({"injector": id}))
            .unwrap_or(false)
    }

    /// The pointer as fractions of `area` (the primary when None).
    pub fn pointer(&self, area: Option<Area>) -> Option<(f32, f32)> {
        self.call("pointer", json!({"area": area})).ok().flatten()
    }

    /// The agent's clipboard.
    pub fn clipboard(self: &Arc<Self>) -> Box<dyn crate::clipboard::Clipboard> {
        Box::new(RemoteClipboard(self.clone()))
    }
}

/// A clipboard item on the pipe: text, an image as PNG (encoded by the
/// agent from this computer's clipboard, or forwarded opaque from a
/// controller so the privileged helper never decodes remote media), or the
/// paths of copied files (the helper reads and writes the files themselves as
/// the console's user).
#[derive(Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "kebab-case")]
enum ClipItem {
    Text { text: String },
    Image { png: String },
    Files { paths: Vec<std::path::PathBuf> },
}

/// The agent's clipboard, seen from the helper.
struct RemoteClipboard(Arc<Link>);

impl crate::clipboard::Clipboard for RemoteClipboard {
    fn serial(&mut self) -> Option<u32> {
        self.0.call("clip.serial", json!({})).ok().flatten()
    }

    fn item(&mut self) -> Option<crate::clipboard::Item> {
        self.item_for(true)
    }

    fn item_for(&mut self, allow_files: bool) -> Option<crate::clipboard::Item> {
        match self
            .0
            .call::<Option<ClipItem>>("clip.item", json!({ "files": allow_files }))
            .ok()??
        {
            ClipItem::Text { text } => Some(crate::clipboard::Item::Text(text)),
            // A privileged process never decodes images; it forwards the PNG.
            ClipItem::Image { png } => Some(crate::clipboard::Item::Png(png)),
            ClipItem::Files { paths } => Some(crate::clipboard::Item::Files(paths)),
        }
    }

    fn set(&mut self, item: &crate::clipboard::Item) -> bool {
        let item = match item {
            crate::clipboard::Item::Text(text) => ClipItem::Text { text: text.clone() },
            crate::clipboard::Item::Png(png) => ClipItem::Image { png: png.clone() },
            crate::clipboard::Item::Files(paths) => ClipItem::Files {
                paths: paths.clone(),
            },
            _ => return false,
        };
        self.0
            .call("clip.set", json!({ "item": item }))
            .unwrap_or(false)
    }
}

/// The agent's end: serves the helper's requests on this desktop until the
/// helper goes.
/// Inputs: `input` carries requests, `out` replies and video.
/// Side effects: captures, injects, reads and writes the clipboard.
/// Notes: requests are answered in order on this thread, except the slow
/// ones (opening a video or sound stream, a clipboard image), which finish
/// on workers and are answered by their id when done, so that input never
/// waits behind them.
pub fn serve(input: Box<dyn Read + Send>, out: Box<dyn Write + Send>) {
    AGENT.store(true, Ordering::Relaxed);
    let out = Arc::new(Mutex::new(BufWriter::new(out)));
    // Log lines go out on a thread of their own: a line logged while this
    // thread holds `out` must not wait for it.
    #[cfg(unix)]
    let _log_channel = {
        let (tx, lines) = std_mpsc::channel::<String>();
        let tx = Arc::new(tx);
        *LOG_TO_HELPER.lock().expect("agent log") = Arc::downgrade(&tx);
        let out = out.clone();
        std::thread::spawn(move || {
            for line in lines {
                let body = serde_json::to_vec(&json!({ "log": line })).expect("json");
                if write_message(&mut *out.lock().expect("agent out"), JSON, &[&body]).is_err() {
                    break;
                }
            }
        });
        tx
    };
    // Requests are read on a thread of their own, so that the work slow
    // requests finish on their workers (`Work::Done`) comes in between.
    let (work, jobs) = std_mpsc::channel::<Work>();
    {
        let work = work.clone();
        let mut input = input;
        std::thread::spawn(move || {
            while let Ok((kind, body)) = read_message(&mut input) {
                if kind != JSON {
                    continue;
                }
                let Ok(req) = serde_json::from_slice::<Value>(&body) else {
                    continue;
                };
                if work.send(Work::Request(req)).is_err() {
                    return;
                }
            }
            let _ = work.send(Work::Ended);
        });
    }
    let mut agent = Agent {
        out: out.clone(),
        sources: HashMap::new(),
        sounds: HashMap::new(),
        injectors: HashMap::new(),
        #[cfg(any(windows, target_os = "macos"))]
        display_modes: HashMap::new(),
        clipboard: None,
        last_clip_image: None,
        awake: None,
        busy: None,
        work,
        opening: HashMap::new(),
    };
    for job in jobs {
        let (id, reply) = match job {
            Work::Ended => break,
            Work::Request(req) => {
                follow_input_desktop();
                let id = req["id"].as_u64().unwrap_or(0);
                match agent.handle(id, &req) {
                    Ok(Some(v)) => (id, Ok(v)),
                    Ok(None) => continue,
                    Err(e) => (id, Err(e)),
                }
            }
            Work::Done(id, finish) => (id, finish(&mut agent)),
        };
        let msg = match reply {
            Ok(v) => json!({"id": id, "ok": v}),
            Err(e) => json!({"id": id, "err": e}),
        };
        if id != 0 {
            let body = serde_json::to_vec(&msg).expect("json");
            if write_message(&mut *out.lock().expect("agent out"), JSON, &[&body]).is_err() {
                break;
            }
        }
    }
}

/// What the agent keeps for the helper's sessions.
struct Agent {
    out: Arc<Mutex<BufWriter<Box<dyn Write + Send>>>>,
    sources: HashMap<u32, crate::video::Source>,
    sounds: HashMap<u32, crate::audio::Source>,
    injectors: HashMap<u64, Injector>,
    #[cfg(any(windows, target_os = "macos"))]
    display_modes: HashMap<u64, Arc<Mutex<crate::display_mode::DisplayModeState>>>,
    clipboard: Option<Box<dyn crate::clipboard::Clipboard>>,
    /// The last image `clip.set` placed on the desktop clipboard (`(w, h, rgba
    /// hash, wire base64 PNG)`), so `clip.item` returns the exact wire PNG
    /// without re-encoding or echoing it back to the controller.
    last_clip_image: Option<(u32, u32, u64, String)>,
    /// Keeps the console session's displays awake while video streams: a
    /// display request from the helper in session 0 does not count.
    awake: Option<crate::power::Awake>,
    /// Keeps the system from slowing the agent while video streams.
    busy: Option<crate::power::Busy>,
    /// Where the workers of slow requests hand their results back.
    work: std_mpsc::Sender<Work>,
    /// The streams opening on a worker, by kind (`video`, `audio`) and
    /// number, with whether the helper closed them meanwhile.
    opening: HashMap<(&'static str, u32), bool>,
}

/// What the agent's loop takes next.
enum Work {
    /// A request from the helper.
    Request(Value),
    /// A slow request (opening a stream, encoding a clipboard image)
    /// finished on its worker: the loop applies the result to the agent and
    /// replies to the request with this id. Input and the other quick
    /// requests never wait behind one.
    Done(u64, Finish),
    /// The helper's connection ended.
    Ended,
}

/// What a worker's result does on the agent's loop (`Work::Done`).
type Finish = Box<dyn FnOnce(&mut Agent) -> Result<Value, String> + Send>;

#[cfg(windows)]
type Injector = crate::input::Injector;

/// The agent's input on macOS and Linux: injection only; blocking the
/// user's input, privacy mode and locking are not offered there.
#[cfg(any(target_os = "macos", target_os = "linux"))]
#[derive(Default)]
struct Injector(crate::input::Injector);

#[cfg(any(target_os = "macos", target_os = "linux"))]
impl Injector {
    fn set_area(&mut self, area: Option<Area>) {
        self.0.set_area(area);
    }
    fn inject(&mut self, e: &Event, kyokai_ok: bool) -> bool {
        self.0.inject(e, kyokai_ok)
    }
    fn release_all(&mut self) {
        self.0.release_all();
    }
    fn block_input(&mut self, _: bool) -> bool {
        false
    }
    fn input_blocked(&self) -> bool {
        false
    }
    fn lock_screen(&self) -> bool {
        false
    }
    fn privacy(&mut self, _: bool) -> bool {
        false
    }
    fn privacy_on(&self) -> bool {
        false
    }
}

/// Elsewhere there is nothing to inject into yet.
#[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
#[derive(Default)]
struct Injector {}

#[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
impl Injector {
    fn set_area(&mut self, _: Option<Area>) {}
    fn inject(&mut self, _: &Event, _: bool) -> bool {
        false
    }
    fn release_all(&mut self) {}
    fn block_input(&mut self, _: bool) -> bool {
        false
    }
    fn input_blocked(&self) -> bool {
        false
    }
    fn lock_screen(&self) -> bool {
        false
    }
    fn privacy(&mut self, _: bool) -> bool {
        false
    }
    fn privacy_on(&self) -> bool {
        false
    }
}

impl Agent {
    /// Answers one request.
    /// Returns: the reply, or None when the reply was sent already (a
    /// screenshot), a worker sends it later (opening a stream, encoding a
    /// clipboard image: `Work::Done`) or none is due; an error is sent as
    /// the reply.
    fn handle(&mut self, id: u64, req: &Value) -> Result<Option<Value>, String> {
        let stream = req["stream"].as_u64().unwrap_or(0) as u32;
        let injector = req["injector"].as_u64().unwrap_or(0);
        let area: Option<Area> = serde_json::from_value(req["area"].clone()).unwrap_or(None);
        Ok(Some(match req["op"].as_str().unwrap_or_default() {
            "displays" => json!(crate::video::displays()),
            "video.open" => {
                let display: Option<Display> =
                    serde_json::from_value(req["display"].clone()).unwrap_or(None);
                #[derive(Deserialize)]
                struct Wanted {
                    codec: String,
                    i444: bool,
                }
                let wanted: Vec<Wanted> =
                    serde_json::from_value(req["choices"].clone()).unwrap_or_default();
                let choices: Vec<_> = wanted
                    .iter()
                    .filter_map(|w| crate::video::Choice::parse(&w.codec, w.i444))
                    .collect();
                // The session's frame rate, ratio and size (an older engine
                // sends none: the defaults).
                let want: crate::video::Want =
                    serde_json::from_value(req["want"].clone()).unwrap_or_default();
                // Opening a capture can take seconds: on a worker, while
                // input goes on (`Work::Done`).
                self.opening.insert(("video", stream), false);
                let work = self.work.clone();
                std::thread::spawn(move || {
                    follow_input_desktop();
                    let source = crate::video::Source::open(display, &choices, want);
                    let finish = move |agent: &mut Agent| agent.video_opened(stream, source);
                    let _ = work.send(Work::Done(id, Box::new(finish)));
                });
                return Ok(None);
            }
            "video.key" => {
                if let Some(s) = self.sources.get(&stream) {
                    s.key_frame();
                }
                return Ok(None);
            }
            "video.targets" => {
                if let Some(s) = self.sources.get(&stream) {
                    s.set_congested(req["congested"].as_bool().unwrap_or(false));
                    s.set_targets(
                        req["fps"].as_u64().unwrap_or(30) as u32,
                        req["bitrate"].as_u64().unwrap_or(4_000_000) as u32,
                    );
                    // An older helper says nothing of room: as before.
                    s.set_room(
                        req["room"]
                            .as_u64()
                            .map_or(crate::video::IN_FLIGHT, |r| r as u32),
                    );
                }
                return Ok(None);
            }
            "video.close" => {
                if let Some(closed) = self.opening.get_mut(&("video", stream)) {
                    *closed = true;
                }
                self.sources.remove(&stream);
                if self.sources.is_empty() {
                    self.awake = None;
                    self.busy = None;
                }
                return Ok(None);
            }
            "audio.open" => {
                self.opening.insert(("audio", stream), false);
                let work = self.work.clone();
                std::thread::spawn(move || {
                    let source = crate::audio::Source::local();
                    let finish = move |agent: &mut Agent| agent.audio_opened(stream, source);
                    let _ = work.send(Work::Done(id, Box::new(finish)));
                });
                return Ok(None);
            }
            "audio.close" => {
                if let Some(closed) = self.opening.get_mut(&("audio", stream)) {
                    *closed = true;
                }
                self.sounds.remove(&stream);
                return Ok(None);
            }
            "input.open" => {
                self.injectors.insert(injector, Injector::default());
                return Ok(None);
            }
            "capture.show" => {
                crate::video::set_show_kyokai(req["show"].as_bool().unwrap_or(false));
                return Ok(None);
            }
            "sound.source" => {
                crate::audio::set_source(req["source"].as_str().unwrap_or_default());
                return Ok(None);
            }
            "sound.devices" => json!(crate::audio::devices()),
            "input" => {
                let Ok(e) = serde_json::from_value::<Event>(req["event"].clone()) else {
                    return Ok(Some(json!(false)));
                };
                let inj = self.injectors.entry(injector).or_default();
                inj.set_area(area);
                // The engine decides whether a person's input may reach
                // Kyokai's windows; a helper that says nothing keeps them
                // guarded.
                json!(inj.inject(&e, req["kyokai"].as_bool().unwrap_or(false)))
            }
            "input.release" => {
                if let Some(i) = self.injectors.get_mut(&injector) {
                    i.release_all();
                }
                return Ok(None);
            }
            "input.close" => {
                if let Some(mut i) = self.injectors.remove(&injector) {
                    i.release_all();
                }
                return Ok(None);
            }
            #[cfg(any(windows, target_os = "macos"))]
            "display.open" => {
                self.display_modes.insert(
                    injector,
                    Arc::new(Mutex::new(crate::display_mode::DisplayModeState::default())),
                );
                return Ok(None);
            }
            #[cfg(any(windows, target_os = "macos"))]
            "display.apply" => {
                let state = self
                    .display_modes
                    .entry(injector)
                    .or_insert_with(|| {
                        Arc::new(Mutex::new(crate::display_mode::DisplayModeState::default()))
                    })
                    .clone();
                let width = req["width"].as_u64().unwrap_or(0) as u32;
                let height = req["height"].as_u64().unwrap_or(0) as u32;
                let scale = req["scale"].as_u64().unwrap_or(0) as u32;
                let virtual_display = req["virtual_display"].as_bool();
                let work = self.work.clone();
                std::thread::spawn(move || {
                    let applied = state
                        .lock()
                        .ok()
                        .and_then(|mut s| s.apply(width, height, scale, virtual_display));
                    let _ = work.send(Work::Done(id, Box::new(move |_| Ok(json!(applied)))));
                });
                return Ok(None);
            }
            #[cfg(any(windows, target_os = "macos"))]
            "display.headless" => {
                let state = self
                    .display_modes
                    .entry(injector)
                    .or_insert_with(|| {
                        Arc::new(Mutex::new(crate::display_mode::DisplayModeState::default()))
                    })
                    .clone();
                let work = self.work.clone();
                std::thread::spawn(move || {
                    let applied = state
                        .lock()
                        .ok()
                        .and_then(|mut s| s.ensure_headless_display());
                    let _ = work.send(Work::Done(id, Box::new(move |_| Ok(json!(applied)))));
                });
                return Ok(None);
            }
            #[cfg(any(windows, target_os = "macos"))]
            "display.restore" => {
                let state = self.display_modes.get(&injector).cloned();
                let work = self.work.clone();
                std::thread::spawn(move || {
                    let restored =
                        state.is_some_and(|st| st.lock().ok().is_some_and(|mut s| s.restore()));
                    let _ = work.send(Work::Done(id, Box::new(move |_| Ok(json!(restored)))));
                });
                return Ok(None);
            }
            #[cfg(any(windows, target_os = "macos"))]
            "display.close" => {
                self.display_modes.remove(&injector);
                return Ok(None);
            }
            "input.block" => json!(
                self.injectors
                    .entry(injector)
                    .or_default()
                    .block_input(req["on"].as_bool().unwrap_or(false))
            ),
            "input.blocked" => json!(
                self.injectors
                    .get(&injector)
                    .is_some_and(|i| i.input_blocked())
            ),
            "privacy" => json!(
                self.injectors
                    .entry(injector)
                    .or_default()
                    .privacy(req["on"].as_bool().unwrap_or(false))
            ),
            "privacy.on" => json!(
                self.injectors
                    .get(&injector)
                    .is_some_and(|i| i.privacy_on())
            ),
            "lock" => json!(Injector::default().lock_screen()),
            "wake" => {
                crate::power::wake_display();
                return Ok(None);
            }
            // Its supervisor starts it again (Link::restart).
            "exit" => std::process::exit(0),
            // The privacy permissions of this process (macOS: the agent's
            // own, as "Kyokai Helper").
            #[cfg(target_os = "macos")]
            "permissions" => json!(crate::mac::permissions(true)),
            #[cfg(target_os = "macos")]
            "permission" => json!(crate::mac::request(
                req["name"].as_str().unwrap_or_default()
            )?),
            "pointer" => json!(match area {
                Some(a) => crate::input::pointer_in(a),
                None => crate::input::pointer(),
            }),
            "clip.serial" => json!(self.clip().and_then(|c| c.serial())),
            "clip.item" => {
                let allow_files = req["files"].as_bool().unwrap_or(true);
                match self.clip().and_then(|c| c.item_for(allow_files)) {
                    // Encoding a large picture takes a while: on a worker.
                    Some(crate::clipboard::Item::Image(img)) => {
                        if let Some((w, h, hash, ref png)) = self.last_clip_image
                            && w == img.width
                            && h == img.height
                            && hash == image_hash(&img)
                        {
                            json!(ClipItem::Image { png: png.clone() })
                        } else {
                            let work = self.work.clone();
                            std::thread::spawn(move || {
                                let png = crate::clipboard::to_png(&img)
                                    .map(|png| ClipItem::Image { png });
                                let _ =
                                    work.send(Work::Done(id, Box::new(move |_| Ok(json!(png)))));
                            });
                            return Ok(None);
                        }
                    }
                    Some(crate::clipboard::Item::Text(text)) => json!(ClipItem::Text { text }),
                    Some(crate::clipboard::Item::Png(png)) => json!(ClipItem::Image { png }),
                    Some(crate::clipboard::Item::Files(paths)) => json!(ClipItem::Files { paths }),
                    None => Value::Null,
                }
            }
            "clip.set" => match serde_json::from_value::<ClipItem>(req["item"].clone()) {
                Ok(ClipItem::Text { text }) => {
                    self.last_clip_image = None;
                    json!(
                        self.clip()
                            .is_some_and(|c| c.set(&crate::clipboard::Item::Text(text)))
                    )
                }
                Ok(ClipItem::Files { paths }) => {
                    self.last_clip_image = None;
                    json!(
                        self.clip()
                            .is_some_and(|c| c.set(&crate::clipboard::Item::Files(paths)))
                    )
                }
                Ok(ClipItem::Image { png }) => {
                    // Never decode remote media in a privileged process:
                    // - macOS/Linux: the session agent runs as the unprivileged
                    //   desktop user (refused when running as root at a login
                    //   window).
                    // - Windows: spawn the helper's protected `kyokai-svc
                    //   clip-image` under the signed-in console user's limited
                    //   token on `winsta0\default`.
                    #[cfg(unix)]
                    {
                        // SAFETY: plain POSIX query for the effective UID.
                        if unsafe { libc::geteuid() } == 0 {
                            json!(false)
                        } else {
                            let work = self.work.clone();
                            std::thread::spawn(move || {
                                let decoded = crate::clipboard::from_png(&png);
                                let _ = work.send(Work::Done(
                                    id,
                                    Box::new(move |agent| {
                                        let Some(img) = decoded else {
                                            return Ok(json!(false));
                                        };
                                        let sig = (img.width, img.height, image_hash(&img), png);
                                        let ok = agent.clip().is_some_and(|c| {
                                            c.set(&crate::clipboard::Item::Image(img))
                                        });
                                        if ok {
                                            agent.last_clip_image = Some(sig);
                                        }
                                        Ok(json!(ok))
                                    }),
                                ));
                            });
                            return Ok(None);
                        }
                    }
                    #[cfg(windows)]
                    {
                        let work = self.work.clone();
                        std::thread::spawn(move || {
                            let ok = windows_impl::write_clipboard_image_as_user(&png);
                            let _ = work.send(Work::Done(
                                id,
                                Box::new(move |agent| {
                                    if ok {
                                        agent.last_clip_image = None;
                                    }
                                    Ok(json!(ok))
                                }),
                            ));
                        });
                        return Ok(None);
                    }
                    #[cfg(not(any(unix, windows)))]
                    {
                        let _ = png;
                        json!(false)
                    }
                }
                Err(_) => json!(false),
            },
            _ => return Err("unknown request".into()),
        }))
    }

    /// Takes a video source a worker opened for `stream` (`video.open`):
    /// streams its frames to the helper and keeps it, unless the helper
    /// closed the stream meanwhile.
    /// Returns: the reply to `video.open`.
    fn video_opened(
        &mut self,
        stream: u32,
        mut source: crate::video::Source,
    ) -> Result<Value, String> {
        let closed = self.opening.remove(&("video", stream)).unwrap_or(false);
        // A capture that did not open says why: the helper's session
        // shows its own placeholder and tries again, rather than
        // streaming a test pattern it would take for the screen.
        if let Some(why) = source.why.take() {
            let code = source.start.placeholder.take().unwrap_or_default();
            return Err(format!("{code}: {why}"));
        }
        if closed {
            return Err("the stream was closed".into());
        }
        let reply = json!({"start": source.start, "display": source.display});
        let (_, empty) = mpsc::channel(1);
        let mut frames = std::mem::replace(&mut source.frames, empty);
        let out = self.out.clone();
        std::thread::spawn(move || {
            while let Some(f) = frames.blocking_recv() {
                let head = [
                    &stream.to_le_bytes()[..],
                    &[f.flags],
                    &f.pts.to_le_bytes(),
                    &f.took_us.to_le_bytes(),
                ]
                .concat();
                let mut w = out.lock().expect("agent out");
                if write_message(&mut *w, VIDEO, &[&head, &f.data]).is_err() {
                    return;
                }
            }
            // The capture ended by itself (a stream the helper
            // closed is gone from its list already): the helper
            // ends the session's stream, which opens it again.
            let body = serde_json::to_vec(&json!({"ended": stream})).expect("json");
            let _ = write_message(&mut *out.lock().expect("agent out"), JSON, &[&body]);
        });
        self.sources.insert(stream, source);
        self.awake.get_or_insert_with(crate::power::keep_awake);
        self.busy.get_or_insert_with(crate::power::busy);
        Ok(reply)
    }

    /// Takes the sound source a worker opened for `stream` (`audio.open`):
    /// streams its packets to the helper and keeps it, unless the helper
    /// closed the stream meanwhile.
    /// Returns: the reply to `audio.open`.
    fn audio_opened(
        &mut self,
        stream: u32,
        opened: Result<crate::audio::Source, String>,
    ) -> Result<Value, String> {
        let closed = self.opening.remove(&("audio", stream)).unwrap_or(false);
        let mut source = opened?;
        if closed {
            return Err("the stream was closed".into());
        }
        let (_, empty) = mpsc::channel(1);
        let mut packets = std::mem::replace(&mut source.packets, empty);
        let out = self.out.clone();
        std::thread::spawn(move || {
            while let Some(p) = packets.blocking_recv() {
                let mut w = out.lock().expect("agent out");
                if write_message(&mut *w, AUDIO, &[&stream.to_le_bytes(), &p]).is_err() {
                    break;
                }
            }
        });
        self.sounds.insert(stream, source);
        Ok(json!({}))
    }

    /// The agent's clipboard, opened on first use.
    fn clip(&mut self) -> Option<&mut Box<dyn crate::clipboard::Clipboard>> {
        if self.clipboard.is_none() {
            self.clipboard = crate::clipboard::system();
        }
        self.clipboard.as_mut()
    }
}

/// Fast hash of an RGBA clipboard image's dimensions and pixels, used by the
/// agent to recognize an image it just placed on the desktop clipboard.
fn image_hash(img: &crate::clipboard::Image) -> u64 {
    use std::hash::{DefaultHasher, Hash, Hasher};
    let mut h = DefaultHasher::new();
    img.width.hash(&mut h);
    img.height.hash(&mut h);
    img.rgba.hash(&mut h);
    h.finish()
}

#[cfg(unix)]
pub use unix_impl::{run_agent_socket, start_helper};

/// Moves this thread to the desktop that receives input now (the user's,
/// the UAC secure desktop or the lock screen), when this process is the
/// agent.
/// Returns: what it did; `Desk::Failed` is logged.
#[cfg(windows)]
pub fn follow_input_desktop() -> Desk {
    if is_agent() {
        windows_impl::follow_input_desktop()
    } else {
        Desk::Same
    }
}

#[cfg(not(windows))]
pub fn follow_input_desktop() -> Desk {
    Desk::Same
}

/// What following the input desktop did (`follow_input_desktop`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Desk {
    /// The thread is on it (or this process is not the agent).
    Same,
    /// The thread moved to it.
    Switched,
    /// The thread cannot move (it owns windows or hooks) or the desktop
    /// does not open: it cannot capture or inject there.
    Failed,
}

/// Whether the desktop that receives input is another than this thread's,
/// when this process is the agent: the lock screen, the sign-in screen or
/// a UAC prompt came or went, and a capture there sees the old desktop.
#[cfg(windows)]
pub fn input_desktop_moved() -> bool {
    is_agent() && windows_impl::input_desktop_moved()
}

#[cfg(not(windows))]
pub fn input_desktop_moved() -> bool {
    false
}

#[cfg(windows)]
pub use windows_impl::{run_agent, send_sas, start_helper};

#[cfg(windows)]
mod windows_impl {
    //! The pipes, the agent's process and its desktop on Windows.
    use super::*;
    use std::cell::Cell;
    use std::fs::File;
    use std::os::windows::io::FromRawHandle;
    use std::path::{Path, PathBuf};
    use windows::Win32::Foundation::{
        CloseHandle, HANDLE, HANDLE_FLAG_INHERIT, HLOCAL, LocalFree, SetHandleInformation,
        WAIT_OBJECT_0, WAIT_TIMEOUT,
    };
    use windows::Win32::Security::Authorization::{
        ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1,
    };
    use windows::Win32::Security::{
        DuplicateTokenEx, GetTokenInformation, PSECURITY_DESCRIPTOR, SECURITY_ATTRIBUTES,
        SecurityIdentification, SetTokenInformation, TOKEN_ALL_ACCESS, TOKEN_ASSIGN_PRIMARY,
        TOKEN_DUPLICATE, TOKEN_ELEVATION_TYPE, TOKEN_LINKED_TOKEN, TOKEN_QUERY, TokenElevationType,
        TokenElevationTypeFull, TokenLinkedToken, TokenPrimary, TokenSessionId,
    };
    use windows::Win32::Storage::FileSystem::{
        FILE_FLAG_FIRST_PIPE_INSTANCE, PIPE_ACCESS_INBOUND, PIPE_ACCESS_OUTBOUND,
    };
    use windows::Win32::System::Pipes::{
        ConnectNamedPipe, CreateNamedPipeW, CreatePipe, GetNamedPipeClientProcessId,
        GetNamedPipeServerProcessId, PIPE_READMODE_BYTE, PIPE_TYPE_BYTE, PIPE_WAIT,
    };
    use windows::Win32::System::RemoteDesktop::{WTSGetActiveConsoleSessionId, WTSQueryUserToken};
    use windows::Win32::System::StationsAndDesktops::{
        CloseDesktop, DESKTOP_ACCESS_FLAGS, DESKTOP_CONTROL_FLAGS, GetThreadDesktop,
        GetUserObjectInformationW, HDESK, OpenInputDesktop, SetThreadDesktop, UOI_NAME,
    };
    use windows::Win32::System::Threading::{
        CREATE_NO_WINDOW, CREATE_UNICODE_ENVIRONMENT, CreateProcessAsUserW, GetCurrentProcess,
        GetCurrentProcessId, GetCurrentThreadId, GetExitCodeProcess, OpenProcessToken,
        PROCESS_INFORMATION, STARTF_USESTDHANDLES, STARTUPINFOW, TerminateProcess,
        WaitForSingleObject,
    };
    use windows::core::{HSTRING, PCWSTR, PWSTR};

    /// Only SYSTEM may open the pipes.
    const PIPE_SDDL: &str = "D:P(A;;GA;;;SY)";

    /// How often the helper looks at the console session.
    const WATCH: Duration = Duration::from_secs(2);

    /// How long a newly started agent has to connect.
    const CONNECT_WAIT: Duration = Duration::from_secs(15);

    /// Where Windows keeps the policy that lets services send Ctrl+Alt+Del.
    const SAS_POLICY_KEY: &str = r"SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System";
    const SAS_POLICY: &str = "SoftwareSASGeneration";
    /// The policy's bit for services.
    const SAS_BY_SERVICES: u32 = 1;

    /// Sends Ctrl+Alt+Del (the secure attention sequence) to the console
    /// session, as RustDesk's service does with `SendSAS`.
    /// Returns: whether it was sent.
    /// Side effects: lets services send it for the moment of the call
    /// (`SoftwareSASGeneration`), then puts the policy back as it was.
    /// Notes: works only in a service running as SYSTEM: the helper.
    pub fn send_sas() -> bool {
        use windows::Win32::Foundation::FreeLibrary;
        use windows::Win32::System::LibraryLoader::{
            GetProcAddress, LOAD_LIBRARY_SEARCH_SYSTEM32, LoadLibraryExW,
        };
        use windows::Win32::System::Registry::{
            HKEY, HKEY_LOCAL_MACHINE, KEY_QUERY_VALUE, KEY_SET_VALUE, REG_DWORD, RRF_RT_REG_DWORD,
            RegCloseKey, RegDeleteValueW, RegGetValueW, RegOpenKeyExW, RegSetValueExW,
        };
        use windows::core::{s, w};
        let key_name = HSTRING::from(SAS_POLICY_KEY);
        let value = HSTRING::from(SAS_POLICY);
        // SAFETY: the key and the library are closed and freed below; the
        // function pointer has SendSAS's documented signature.
        unsafe {
            let mut before = 0u32;
            let mut size = 4u32;
            let had = RegGetValueW(
                HKEY_LOCAL_MACHINE,
                &key_name,
                &value,
                RRF_RT_REG_DWORD,
                None,
                Some(&mut before as *mut u32 as *mut _),
                Some(&mut size),
            )
            .is_ok();
            let mut key = HKEY::default();
            if RegOpenKeyExW(
                HKEY_LOCAL_MACHINE,
                &key_name,
                None,
                KEY_QUERY_VALUE | KEY_SET_VALUE,
                &mut key,
            )
            .is_err()
            {
                return false;
            }
            let set = |v: u32| RegSetValueExW(key, &value, None, REG_DWORD, Some(&v.to_le_bytes()));
            let allowed = had && before & SAS_BY_SERVICES != 0;
            if !allowed {
                let _ = set(before | SAS_BY_SERVICES);
            }
            let sent = match LoadLibraryExW(w!("sas.dll"), None, LOAD_LIBRARY_SEARCH_SYSTEM32) {
                Ok(lib) => {
                    let sent = match GetProcAddress(lib, s!("SendSAS")) {
                        Some(f) => {
                            let send: unsafe extern "system" fn(i32) = std::mem::transmute(f);
                            // FALSE: as a service, not as the user.
                            send(0);
                            true
                        }
                        None => false,
                    };
                    let _ = FreeLibrary(lib);
                    sent
                }
                Err(_) => false,
            };
            if !allowed {
                let _ = if had {
                    set(before)
                } else {
                    RegDeleteValueW(key, &value)
                };
            }
            let _ = RegCloseKey(key);
            sent
        }
    }

    /// Sets the link and keeps an agent running in the console session,
    /// starting `exe agent …` there with this process's SYSTEM token and
    /// replacing it when the console session changes.
    /// Side effects: starts a supervising thread and agent processes.
    pub fn start_helper(exe: PathBuf) {
        let link = Arc::new(Link::new());
        if LINK.set(link.clone()).is_err() {
            return;
        }
        std::thread::spawn(move || supervise(&link, &exe));
    }

    /// An agent process and the console session it runs in.
    struct Child {
        process: HANDLE,
        session: u32,
    }

    impl Child {
        fn alive(&self) -> bool {
            // SAFETY: a wait on a process handle this struct owns.
            unsafe { WaitForSingleObject(self.process, 0) == WAIT_TIMEOUT }
        }
    }

    impl Drop for Child {
        fn drop(&mut self) {
            // SAFETY: ends and closes the process handle this struct owns.
            unsafe {
                let _ = TerminateProcess(self.process, 0);
                let _ = CloseHandle(self.process);
            }
        }
    }

    fn supervise(link: &Arc<Link>, exe: &Path) {
        let mut child: Option<Child> = None;
        let mut last_failure: Option<(u32, String, Instant)> = None;
        loop {
            // SAFETY: a plain query.
            let session = unsafe { WTSGetActiveConsoleSessionId() };
            let current = child
                .as_ref()
                .is_some_and(|c| c.alive() && c.session == session && link.connected());
            if !current {
                child = None; // ends the old agent
                if session != u32::MAX {
                    match start(link, exe, session) {
                        Ok(c) => {
                            child = Some(c);
                            last_failure = None;
                        }
                        Err(e) => {
                            // Limit repeated diagnostics without delaying the next launch.
                            let repeated = last_failure.as_ref().is_some_and(|(id, msg, at)| {
                                *id == session
                                    && msg == &e
                                    && at.elapsed() < Duration::from_secs(60)
                            });
                            if !repeated {
                                eprintln!("kyokai: session agent: {e}");
                                last_failure = Some((session, e, Instant::now()));
                            }
                        }
                    }
                } else {
                    last_failure = None;
                }
            }
            std::thread::sleep(WATCH);
        }
    }

    impl Link {
        fn connected(&self) -> bool {
            self.out.lock().expect("agent link").is_some()
        }
    }

    /// Starts an agent in `session` and attaches the link once both of its
    /// pipes are connected by that process.
    fn start(link: &Arc<Link>, exe: &Path, session: u32) -> Result<Child, String> {
        let tag = random_tag()?;
        let down_name = format!(r"\\.\pipe\Kyokai.agent.{tag}.down");
        let up_name = format!(r"\\.\pipe\Kyokai.agent.{tag}.up");
        let down = pipe(&down_name, PIPE_ACCESS_OUTBOUND.0)?;
        let up = pipe(&up_name, PIPE_ACCESS_INBOUND.0)?;
        // SAFETY: a plain query.
        let me = unsafe { GetCurrentProcessId() };
        let cmd = format!(
            "\"{}\" agent --down {down_name} --up {up_name} --helper-pid {me}",
            exe.display()
        );
        let (process, pid) = spawn_in_session(exe, &cmd, session)?;
        let child = Child { process, session };
        // Both ends connect, or the agent is ended and the next round tries
        // again.
        for (h, name) in [(down, &down_name), (up, &up_name)] {
            let (tx, rx) = std_mpsc::channel();
            let raw = h.0 as usize;
            std::thread::spawn(move || {
                // SAFETY: waits for a client on a pipe handle created above.
                let ok = unsafe { ConnectNamedPipe(HANDLE(raw as _), None) }.is_ok();
                let _ = tx.send(ok);
            });
            if rx.recv_timeout(CONNECT_WAIT).is_err() {
                // Unblocks the waiting thread, then gives up.
                let _ = std::fs::OpenOptions::new()
                    .read(true)
                    .write(true)
                    .open(name);
                return Err("the agent did not connect".into());
            }
            let mut client = 0u32;
            // SAFETY: a plain query of a connected pipe.
            let _ = unsafe { GetNamedPipeClientProcessId(h, &mut client) };
            if client != pid {
                return Err("a process other than the agent opened its pipe".into());
            }
        }
        // SAFETY: the handles are connected pipes this function created;
        // each File takes ownership of one.
        let (out, input) = unsafe {
            (
                File::from_raw_handle(down.0 as _),
                File::from_raw_handle(up.0 as _),
            )
        };
        link.attach(Box::new(input), Box::new(out));
        Ok(child)
    }

    /// Sixteen random bytes in hex, for the pipes' names.
    fn random_tag() -> Result<String, String> {
        let mut b = [0u8; 16];
        getrandom::fill(&mut b).map_err(|e| format!("OS random source: {e}"))?;
        Ok(b.iter().map(|x| format!("{x:02x}")).collect())
    }

    /// Creates one end of a SYSTEM-only pipe, refusing a name that exists.
    fn pipe(name: &str, access: u32) -> Result<HANDLE, String> {
        let mut sd = PSECURITY_DESCRIPTOR::default();
        // SAFETY: parses a constant SDDL string into `sd`, freed below.
        unsafe {
            ConvertStringSecurityDescriptorToSecurityDescriptorW(
                &HSTRING::from(PIPE_SDDL),
                SDDL_REVISION_1,
                &mut sd,
                None,
            )
        }
        .map_err(|e| format!("pipe security: {e}"))?;
        let sa = SECURITY_ATTRIBUTES {
            nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32,
            lpSecurityDescriptor: sd.0,
            bInheritHandle: false.into(),
        };
        // SAFETY: creates a pipe with the security attributes above, which
        // outlive the call.
        let h = unsafe {
            CreateNamedPipeW(
                &HSTRING::from(name),
                windows::Win32::Storage::FileSystem::FILE_FLAGS_AND_ATTRIBUTES(
                    access | FILE_FLAG_FIRST_PIPE_INSTANCE.0,
                ),
                PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT,
                1,
                1 << 20,
                1 << 20,
                0,
                Some(&sa),
            )
        };
        // SAFETY: frees the descriptor allocated above.
        unsafe {
            let _ = LocalFree(Some(HLOCAL(sd.0)));
        }
        if h.is_invalid() {
            return Err(format!("pipe {name}: {}", std::io::Error::last_os_error()));
        }
        Ok(h)
    }

    /// Starts `cmd` as SYSTEM in `session` on its interactive desktop.
    /// Returns: the process handle and id.
    fn spawn_in_session(exe: &Path, cmd: &str, session: u32) -> Result<(HANDLE, u32), String> {
        // SAFETY: duplicates this process's token, moves the copy to the
        // console session and starts a process with it; every handle is
        // closed below or returned.
        unsafe {
            let mut token = HANDLE::default();
            OpenProcessToken(GetCurrentProcess(), TOKEN_ALL_ACCESS, &mut token)
                .map_err(|e| format!("token: {e}"))?;
            let mut dup = HANDLE::default();
            let r = DuplicateTokenEx(
                token,
                TOKEN_ALL_ACCESS,
                None,
                SecurityIdentification,
                TokenPrimary,
                &mut dup,
            );
            let _ = CloseHandle(token);
            r.map_err(|e| format!("token: {e}"))?;
            let r = SetTokenInformation(
                dup,
                TokenSessionId,
                &session as *const u32 as *const _,
                std::mem::size_of::<u32>() as u32,
            );
            if let Err(e) = r {
                let _ = CloseHandle(dup);
                return Err(format!("session: {e}"));
            }
            let mut desktop: Vec<u16> = "winsta0\\default\0".encode_utf16().collect();
            let si = STARTUPINFOW {
                cb: std::mem::size_of::<STARTUPINFOW>() as u32,
                lpDesktop: PWSTR(desktop.as_mut_ptr()),
                ..Default::default()
            };
            let mut line: Vec<u16> = cmd.encode_utf16().chain(Some(0)).collect();
            let app = HSTRING::from(exe.as_os_str());
            let mut pi = PROCESS_INFORMATION::default();
            let r = CreateProcessAsUserW(
                Some(dup),
                PCWSTR(app.as_ptr()),
                Some(PWSTR(line.as_mut_ptr())),
                None,
                None,
                false,
                CREATE_NO_WINDOW | CREATE_UNICODE_ENVIRONMENT,
                None,
                None,
                &si,
                &mut pi,
            );
            let _ = CloseHandle(dup);
            r.map_err(|e| format!("start: {e}"))?;
            let _ = CloseHandle(pi.hThread);
            Ok((pi.hProcess, pi.dwProcessId))
        }
    }

    /// The agent's entry: opens the helper's pipes, checks that their server
    /// is the helper that started it, and serves until the helper goes.
    pub fn run_agent(down: &str, up: &str, helper_pid: u32) -> Result<(), String> {
        let open = |name: &str, write: bool| {
            std::fs::OpenOptions::new()
                .read(!write)
                .write(write)
                .open(name)
                .map_err(|e| format!("{name}: {e}"))
        };
        let input = open(down, false)?;
        let out = open(up, true)?;
        for f in [&input, &out] {
            let mut server = 0u32;
            use std::os::windows::io::AsRawHandle;
            // SAFETY: a plain query of an open pipe handle.
            let _ =
                unsafe { GetNamedPipeServerProcessId(HANDLE(f.as_raw_handle() as _), &mut server) };
            if server != helper_pid {
                return Err("the pipe does not belong to the helper".into());
            }
        }
        serve(Box::new(input), Box::new(out));
        Ok(())
    }

    thread_local! {
        /// The desktop this thread was moved to last.
        static DESKTOP: Cell<isize> = const { Cell::new(0) };
        /// Why this thread last failed to follow the input desktop, logged
        /// once.
        static FAILED: std::cell::RefCell<String> = const { std::cell::RefCell::new(String::new()) };
    }

    /// Opens the desktop that receives input now.
    /// Returns: its handle, which the caller closes or keeps, or why not.
    fn input_desktop() -> windows::core::Result<HDESK> {
        // SAFETY: a plain open; the caller owns the handle.
        unsafe {
            OpenInputDesktop(
                DESKTOP_CONTROL_FLAGS(0),
                false,
                DESKTOP_ACCESS_FLAGS(0x01FF), // GENERIC_ALL for desktops
            )
        }
    }

    /// The name of the desktop this thread is on.
    fn thread_desktop() -> String {
        // SAFETY: the thread's own desktop handle, which is not closed.
        unsafe { GetThreadDesktop(GetCurrentThreadId()) }
            .map(name)
            .unwrap_or_default()
    }

    /// Moves this thread to the input desktop when it changed.
    /// Returns: whether it was there already, moved, or could not move
    /// (logged once per desktop: a thread that owns windows or hooks
    /// cannot, and the agent's request thread asks at every request).
    pub fn follow_input_desktop() -> Desk {
        thread_local! {
            static LAST_CHECK: Cell<Option<std::time::Instant>> = const { Cell::new(None) };
        }
        let now = std::time::Instant::now();
        if let Some(prev) = LAST_CHECK.with(Cell::get)
            && now.duration_since(prev) < Duration::from_millis(50)
        {
            return Desk::Same;
        }
        LAST_CHECK.with(|t| t.set(Some(now)));
        let failed = |why: String| {
            if FAILED.with(|f| f.replace(why.clone())) != why {
                log::info!("agent: {why}");
            }
            Desk::Failed
        };
        let input = match input_desktop() {
            Ok(d) => d,
            Err(e) => return failed(format!("the input desktop does not open: {e}")),
        };
        let want = name(input);
        if thread_desktop() == want {
            // SAFETY: the handle opened above, not kept.
            let _ = unsafe { CloseDesktop(input) };
            return Desk::Same;
        }
        // SAFETY: switches this thread to the desktop opened above, which
        // is kept while the thread is on it; the one it replaces is closed.
        unsafe {
            if let Err(e) = SetThreadDesktop(input) {
                let _ = CloseDesktop(input);
                return failed(format!(
                    "this thread cannot move to the {want} desktop: {e}"
                ));
            }
            let current = DESKTOP.with(Cell::get);
            if current != 0 {
                let _ = CloseDesktop(HDESK(current as _));
            }
        }
        DESKTOP.with(|d| d.set(input.0 as isize));
        FAILED.with(|f| f.take());
        log::info!("agent: moved to the {want} desktop");
        Desk::Switched
    }

    /// Whether the desktop that receives input is another than this
    /// thread's (the lock screen or a UAC prompt came or went).
    pub fn input_desktop_moved() -> bool {
        let Ok(input) = input_desktop() else {
            return false;
        };
        let moved = name(input) != thread_desktop();
        // SAFETY: the handle opened above, not kept.
        let _ = unsafe { CloseDesktop(input) };
        moved
    }

    /// A desktop's name ("Default", "Winlogon", …).
    fn name(d: HDESK) -> String {
        let mut buf = [0u16; 64];
        let mut need = 0u32;
        // SAFETY: fills `buf`, whose size in bytes is passed.
        let ok = unsafe {
            GetUserObjectInformationW(
                HANDLE(d.0),
                UOI_NAME,
                Some(buf.as_mut_ptr().cast()),
                std::mem::size_of_val(&buf) as u32,
                Some(&mut need),
            )
        }
        .is_ok();
        if !ok {
            return String::new();
        }
        let n = buf.iter().position(|&c| c == 0).unwrap_or(buf.len());
        String::from_utf16_lossy(&buf[..n])
    }

    /// How long the unprivileged Windows `clip-image` child has to decode a
    /// remote PNG and write it to the signed-in user's clipboard.
    const CLIP_IMAGE_WAIT_MS: u32 = 4_000;

    /// Writes an opaque base64 PNG from a controller to the active console
    /// user's clipboard by running this protected `kyokai-svc` binary with
    /// `clip-image` under the user's non-elevated limited token, so neither
    /// the SYSTEM helper nor the SYSTEM session agent ever decodes remote
    /// media.
    /// Inputs: `png` — base64 PNG string bounded by `MAX_PNG`.
    /// Returns: whether the child exited 0 after placing the image on the
    /// clipboard.
    pub fn write_clipboard_image_as_user(png: &str) -> bool {
        if png.is_empty() || png.len() > crate::clipboard::MAX_PNG * 4 / 3 + 4 {
            return false;
        }
        let Ok(exe) = std::env::current_exe() else {
            return false;
        };
        // SAFETY: queries the active console user's token (dropping to its
        // linked non-elevated token when split-token elevated), creates an
        // inheritable stdin pipe, runs `exe clip-image` on `winsta0\default`,
        // writes `png` on a helper thread, waits up to `CLIP_IMAGE_WAIT_MS`,
        // and closes every handle before returning.
        unsafe {
            let session = WTSGetActiveConsoleSessionId();
            if session == u32::MAX {
                return false;
            }
            let mut user_tok = HANDLE::default();
            if WTSQueryUserToken(session, &mut user_tok).is_err() {
                return false;
            }
            let mut elev = TOKEN_ELEVATION_TYPE::default();
            let mut ret_len = 0u32;
            let base_tok = if GetTokenInformation(
                user_tok,
                TokenElevationType,
                Some((&mut elev as *mut TOKEN_ELEVATION_TYPE).cast()),
                std::mem::size_of::<TOKEN_ELEVATION_TYPE>() as u32,
                &mut ret_len,
            )
            .is_ok()
                && elev == TokenElevationTypeFull
            {
                let mut linked = TOKEN_LINKED_TOKEN::default();
                let mut linked_len = 0u32;
                if GetTokenInformation(
                    user_tok,
                    TokenLinkedToken,
                    Some((&mut linked as *mut TOKEN_LINKED_TOKEN).cast()),
                    std::mem::size_of::<TOKEN_LINKED_TOKEN>() as u32,
                    &mut linked_len,
                )
                .is_ok()
                    && !linked.LinkedToken.is_invalid()
                {
                    let _ = CloseHandle(user_tok);
                    linked.LinkedToken
                } else {
                    // Never fall back to an elevated token when decoding
                    // remote media.
                    let _ = CloseHandle(user_tok);
                    return false;
                }
            } else {
                user_tok
            };

            let mut primary = HANDLE::default();
            let dup_ok = DuplicateTokenEx(
                base_tok,
                TOKEN_QUERY | TOKEN_DUPLICATE | TOKEN_ASSIGN_PRIMARY,
                None,
                SecurityIdentification,
                TokenPrimary,
                &mut primary,
            )
            .is_ok();
            let _ = CloseHandle(base_tok);
            if !dup_ok {
                return false;
            }

            let sa = SECURITY_ATTRIBUTES {
                nLength: std::mem::size_of::<SECURITY_ATTRIBUTES>() as u32,
                lpSecurityDescriptor: std::ptr::null_mut(),
                bInheritHandle: true.into(),
            };
            let mut read_pipe = HANDLE::default();
            let mut write_pipe = HANDLE::default();
            if CreatePipe(&mut read_pipe, &mut write_pipe, Some(&sa), 0).is_err() {
                let _ = CloseHandle(primary);
                return false;
            }
            if SetHandleInformation(write_pipe, HANDLE_FLAG_INHERIT.0, Default::default()).is_err()
            {
                let _ = CloseHandle(read_pipe);
                let _ = CloseHandle(write_pipe);
                let _ = CloseHandle(primary);
                return false;
            }

            let mut desktop: Vec<u16> = "winsta0\\default\0".encode_utf16().collect();
            let si = STARTUPINFOW {
                cb: std::mem::size_of::<STARTUPINFOW>() as u32,
                lpDesktop: PWSTR(desktop.as_mut_ptr()),
                dwFlags: STARTF_USESTDHANDLES,
                hStdInput: read_pipe,
                ..Default::default()
            };
            let cmd = format!("\"{}\" clip-image", exe.display());
            let mut line: Vec<u16> = cmd.encode_utf16().chain(Some(0)).collect();
            let app = HSTRING::from(exe.as_os_str());
            let mut pi = PROCESS_INFORMATION::default();
            let started = CreateProcessAsUserW(
                Some(primary),
                PCWSTR(app.as_ptr()),
                Some(PWSTR(line.as_mut_ptr())),
                None,
                None,
                true,
                CREATE_NO_WINDOW,
                None,
                None,
                &si,
                &mut pi,
            );
            let _ = CloseHandle(primary);
            let _ = CloseHandle(read_pipe);
            if started.is_err() {
                let _ = CloseHandle(write_pipe);
                return false;
            }
            let _ = CloseHandle(pi.hThread);

            let bytes = png.as_bytes().to_vec();
            let mut writer = File::from_raw_handle(write_pipe.0 as _);
            let feeder = std::thread::spawn(move || {
                let _ = writer.write_all(&bytes);
                let _ = writer.flush();
            });

            let wait = WaitForSingleObject(pi.hProcess, CLIP_IMAGE_WAIT_MS);
            let ok = if wait == WAIT_OBJECT_0 {
                let mut code = 1u32;
                GetExitCodeProcess(pi.hProcess, &mut code).is_ok() && code == 0
            } else {
                let _ = TerminateProcess(pi.hProcess, 1);
                false
            };
            let _ = CloseHandle(pi.hProcess);
            let _ = feeder.join();
            ok
        }
    }
}

#[cfg(unix)]
mod socket;

#[cfg(unix)]
mod unix_impl {
    //! The link over a Unix socket on macOS and Linux (doc/en-us/run-modes.md,
    //! "The session agent"): the helper listens in its root-owned folder and
    //! takes a connection only from its own engine binary, run by the user
    //! at the screen (or, on macOS, by root at the login window); the agent
    //! connects only to a socket held by root. The newest agent replaces an
    //! older one.
    use super::{LINK, Link, serve};
    #[cfg(not(target_os = "android"))]
    use std::os::unix::io::AsRawFd;
    use std::os::unix::net::UnixStream;
    use std::path::{Path, PathBuf};
    use std::sync::Arc;
    use std::time::Duration;

    /// How long the agent waits before trying the helper again.
    const RETRY: Duration = Duration::from_secs(2);

    /// Sets the link and accepts the session agent on `socket`.
    /// Side effects: binds the socket (readable and writable by everyone:
    /// each connection is checked) on a thread of its own.
    pub fn start_helper(socket: PathBuf) {
        let link = Arc::new(Link::new());
        if LINK.set(link.clone()).is_err() {
            return;
        }
        std::thread::spawn(move || {
            if let Err(e) = accept(&link, &socket) {
                eprintln!("kyokai: session agent socket: {e}");
            }
        });
    }

    /// Accepts agents only when their executable and active session match.
    fn accept(link: &Arc<Link>, socket: &Path) -> Result<(), String> {
        let listener = super::socket::listen(socket).map_err(|e| e.to_string())?;
        let own = std::env::current_exe().map_err(|e| e.to_string())?;
        for stream in listener.incoming() {
            let Ok(stream) = stream else { continue };
            if !is_own_agent(&stream, &own) {
                continue;
            }
            let _ = link.attach_socket(stream);
        }
        Ok(())
    }

    /// Whether the peer runs this engine's own binary as the user at the
    /// screen, or as root (macOS's login window).
    fn is_own_agent(stream: &UnixStream, own: &Path) -> bool {
        let Some((uid, path)) = peer(stream) else {
            return false;
        };
        path == own && super::socket::session_user(uid, console_uid())
    }

    /// The peer's uid and executable (macOS: getpeereid, LOCAL_PEERPID and
    /// proc_pidpath).
    #[cfg(target_os = "macos")]
    fn peer(stream: &UnixStream) -> Option<(u32, PathBuf)> {
        use std::os::unix::ffi::OsStrExt;
        let fd = stream.as_raw_fd();
        let (mut uid, mut gid) = (0, 0);
        // SAFETY: getpeereid writes two ids for a connected socket.
        if unsafe { libc::getpeereid(fd, &mut uid, &mut gid) } != 0 {
            return None;
        }
        let mut pid: libc::pid_t = 0;
        let mut len = std::mem::size_of::<libc::pid_t>() as libc::socklen_t;
        // SAFETY: LOCAL_PEERPID writes the peer's pid into `pid`, whose size
        // `len` gives.
        let ok = unsafe {
            libc::getsockopt(
                fd,
                libc::SOL_LOCAL,
                libc::LOCAL_PEERPID,
                (&mut pid as *mut libc::pid_t).cast(),
                &mut len,
            )
        } == 0;
        if !ok || pid <= 0 {
            return None;
        }
        let mut buf = [0u8; libc::PROC_PIDPATHINFO_MAXSIZE as usize];
        // SAFETY: proc_pidpath writes at most `buf.len()` bytes of the
        // pid's executable path.
        let n = unsafe { libc::proc_pidpath(pid, buf.as_mut_ptr().cast(), buf.len() as u32) };
        if n <= 0 {
            return None;
        }
        Some((
            uid,
            PathBuf::from(std::ffi::OsStr::from_bytes(&buf[..n as usize])),
        ))
    }

    /// The peer's uid and executable (Linux: SO_PEERCRED and /proc).
    #[cfg(target_os = "linux")]
    fn peer(stream: &UnixStream) -> Option<(u32, PathBuf)> {
        let mut cred = libc::ucred {
            pid: 0,
            uid: 0,
            gid: 0,
        };
        let mut len = std::mem::size_of::<libc::ucred>() as libc::socklen_t;
        // SAFETY: SO_PEERCRED writes one ucred, whose size `len` gives.
        let ok = unsafe {
            libc::getsockopt(
                stream.as_raw_fd(),
                libc::SOL_SOCKET,
                libc::SO_PEERCRED,
                (&mut cred as *mut libc::ucred).cast(),
                &mut len,
            )
        } == 0;
        if !ok || cred.pid <= 0 {
            return None;
        }
        let path = std::fs::read_link(format!("/proc/{}/exe", cred.pid)).ok()?;
        Some((cred.uid, path))
    }

    /// Android has no helper and no session agent (only a controller).
    #[cfg(target_os = "android")]
    fn peer(_stream: &UnixStream) -> Option<(u32, PathBuf)> {
        None
    }

    #[cfg(target_os = "android")]
    fn console_uid() -> Option<u32> {
        None
    }

    /// The user signed in at the screen (macOS: the owner of /dev/console).
    #[cfg(target_os = "macos")]
    fn console_uid() -> Option<u32> {
        use std::os::unix::fs::MetadataExt;
        std::fs::metadata("/dev/console")
            .ok()
            .map(|m| m.uid())
            .filter(|&u| u != 0)
    }

    /// The user of the active session on the first seat (logind's
    /// /run/systemd/seats/seat0).
    #[cfg(target_os = "linux")]
    fn console_uid() -> Option<u32> {
        super::socket::seat_uid(&std::fs::read_to_string("/run/systemd/seats/seat0").ok()?)
    }

    /// The agent's life: connects to the helper's socket, held by root, and
    /// serves it until it goes, then tries again.
    pub fn run_agent_socket(socket: &str) -> Result<(), String> {
        loop {
            if let Ok(stream) = UnixStream::connect(socket)
                && held_by_root(&stream)
                && let Ok(input) = stream.try_clone()
            {
                serve(Box::new(input), Box::new(stream));
            }
            std::thread::sleep(RETRY);
        }
    }

    fn held_by_root(stream: &UnixStream) -> bool {
        #[cfg(target_os = "android")]
        {
            let _ = stream;
            false
        }
        #[cfg(target_os = "macos")]
        {
            let (mut uid, mut gid) = (1, 1);
            // SAFETY: getpeereid writes two ids for a connected socket.
            unsafe { libc::getpeereid(stream.as_raw_fd(), &mut uid, &mut gid) == 0 && uid == 0 }
        }
        #[cfg(target_os = "linux")]
        {
            let mut cred = libc::ucred {
                pid: 0,
                uid: 1,
                gid: 1,
            };
            let mut len = std::mem::size_of::<libc::ucred>() as libc::socklen_t;
            // SAFETY: SO_PEERCRED writes one ucred, whose size `len` gives.
            let ok = unsafe {
                libc::getsockopt(
                    stream.as_raw_fd(),
                    libc::SOL_SOCKET,
                    libc::SO_PEERCRED,
                    (&mut cred as *mut libc::ucred).cast(),
                    &mut len,
                )
            } == 0;
            ok && cred.uid == 0
        }
    }

    #[cfg(all(test, target_os = "linux"))]
    mod tests {
        use super::*;

        /// A connection from this test binary is its own executable, by
        /// this user.
        #[test]
        fn a_peer_is_told_by_its_executable_and_user() {
            let (a, _b) = UnixStream::pair().unwrap();
            let (uid, path) = peer(&a).unwrap();
            // SAFETY: getuid has no preconditions.
            assert_eq!(uid, unsafe { libc::getuid() });
            assert_eq!(path, std::env::current_exe().unwrap());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A helper's link and an agent serving it over in-memory pipes.
    fn linked() -> Arc<Link> {
        let (down_r, down_w) = std::io::pipe().unwrap();
        let (up_r, up_w) = std::io::pipe().unwrap();
        std::thread::spawn(move || serve(Box::new(down_r), Box::new(up_w)));
        let link = Arc::new(Link::new());
        link.attach(Box::new(up_r), Box::new(down_w));
        link
    }

    /// Regression: the agent served one request at a time, so input waited
    /// behind a stream opening (up to about 2 s). Input is answered while a
    /// stream opens on its worker.
    #[test]
    fn input_is_answered_while_a_stream_opens() {
        let link = linked();
        let opening = {
            let link = link.clone();
            std::thread::spawn(move || {
                let t = Instant::now();
                let choices = json!([{"codec": "vp9-sw", "i444": false}]);
                let opened =
                    link.call::<Value>("video.open", json!({"stream": 99, "choices": choices}));
                (t.elapsed(), opened.is_ok())
            })
        };
        std::thread::sleep(Duration::from_millis(20));
        let t = Instant::now();
        link.call::<Value>("pointer", json!({}))
            .expect("the pointer");
        let answered = t.elapsed();
        let (took, opened) = opening.join().unwrap();
        if opened {
            let _ = link.send("video.close", json!({"stream": 99}));
        }
        // A capture that opens at once proves nothing either way.
        assert!(
            took < Duration::from_millis(500) || answered + Duration::from_millis(200) < took,
            "the pointer took {answered:?} while the stream opened in {took:?}"
        );
    }

    /// Replacing a live agent must retire its calls and streams before any late replies arrive.
    #[test]
    fn replacement_retires_previous_calls_and_streams() {
        let link = Arc::new(Link::new());
        let (mut old_down, down) = std::io::pipe().unwrap();
        let (up, mut old_up) = std::io::pipe().unwrap();
        link.attach(Box::new(up), Box::new(down));
        let (sound, mut audio) = mpsc::channel(1);
        link.sounds.lock().unwrap().insert(123, sound);
        let caller = link.clone();
        let pending = std::thread::spawn(move || caller.call::<Value>("pointer", json!({})));
        let id = loop {
            let (_, message) = read_message(&mut old_down).unwrap();
            let v: Value = serde_json::from_slice(&message).unwrap();
            if v["op"] == "pointer" {
                break v["id"].as_u64().unwrap();
            }
        };
        let (_new_down, down) = std::io::pipe().unwrap();
        let (up, _new_up) = std::io::pipe().unwrap();
        link.attach(Box::new(up), Box::new(down));
        let late = serde_json::to_vec(&json!({"id":id, "ok":[0.2,0.3]})).unwrap();
        let _ = write_message(&mut old_up, JSON, &[&late]);
        assert_eq!(pending.join().unwrap(), Err(NO_DESKTOP.to_owned()));
        assert_eq!(
            audio.try_recv(),
            Err(mpsc::error::TryRecvError::Disconnected)
        );
    }

    /// A reconnect redirects the agent's log to the current helper and releases the old socket.
    #[cfg(unix)]
    #[test]
    fn reconnect_redirects_the_agent_log() {
        use std::net::Shutdown;
        use std::os::unix::net::UnixStream;
        // Production has one agent per process. Keep its log channel independent of other tests.
        const CHILD: &str = "KYOKAI_TEST_AGENT_LOG";
        if std::env::var_os(CHILD).is_none() {
            let result = std::process::Command::new(std::env::current_exe().unwrap())
                .args(["--exact", "agent::tests::reconnect_redirects_the_agent_log"])
                .env(CHILD, "1")
                .output()
                .unwrap();
            assert!(
                result.status.success(),
                "{}",
                String::from_utf8_lossy(&result.stdout)
            );
            return;
        }
        for line in ["first", "second"] {
            let (mut helper, agent) = UnixStream::pair().unwrap();
            helper
                .set_read_timeout(Some(Duration::from_secs(2)))
                .unwrap();
            let worker = std::thread::spawn(move || {
                serve(Box::new(agent.try_clone().unwrap()), Box::new(agent))
            });
            write_message(&mut helper, JSON, &[br#"{"op":"test","id":1}"#]).unwrap();
            read_message(&mut helper).unwrap();
            forward_log(line);
            let (_, body) = read_message(&mut helper).unwrap();
            assert_eq!(serde_json::from_slice::<Value>(&body).unwrap()["log"], line);
            helper.shutdown(Shutdown::Write).unwrap();
            worker.join().unwrap();
            assert_eq!(helper.read(&mut [0]).unwrap(), 0);
        }
    }

    /// An idle Unix agent must see EOF on replacement, even with the helper's reader still open.
    #[cfg(unix)]
    #[test]
    fn replacement_closes_the_old_socket() {
        use std::os::unix::net::UnixStream;
        let link = Arc::new(Link::new());
        let (mut old, stream) = UnixStream::pair().unwrap();
        old.set_read_timeout(Some(Duration::from_secs(2))).unwrap();
        link.attach_socket(stream).unwrap();
        for _ in 0..2 {
            read_message(&mut old).unwrap();
        }
        let (_new, stream) = UnixStream::pair().unwrap();
        link.attach_socket(stream).unwrap();
        assert_eq!(old.read(&mut [0]).unwrap(), 0);
    }

    /// Regression: an older agent's connection that ended after a newer
    /// agent attached took the newer one's link down (and ended its
    /// streams); a wake asked for while no agent was attached was lost.
    #[test]
    fn only_the_newest_agent_owns_the_link_and_a_wake_waits_for_one() {
        let link = Arc::new(Link::new());
        let (old_up_r, old_up_w) = std::io::pipe().unwrap();
        let (_old_down_r, old_down_w) = std::io::pipe().unwrap();
        link.attach(Box::new(old_up_r), Box::new(old_down_w));
        let (new_up_r, _new_up_w) = std::io::pipe().unwrap();
        let (_new_down_r, new_down_w) = std::io::pipe().unwrap();
        link.attach(Box::new(new_up_r), Box::new(new_down_w));
        drop(old_up_w);
        std::thread::sleep(Duration::from_millis(100));
        assert!(
            link.out.lock().unwrap().is_some(),
            "the old agent's end took the link"
        );
        // The next agent gets the wake asked for while none was attached
        // (among the capture settings every attach sends).
        let link = Arc::new(Link::new());
        link.wake_display();
        let (up_r, _up_w) = std::io::pipe().unwrap();
        let (mut down_r, down_w) = std::io::pipe().unwrap();
        link.attach(Box::new(up_r), Box::new(down_w));
        let wake = (0..3)
            .map(|_| read_message(&mut down_r).unwrap().1)
            .any(|body| serde_json::from_slice::<Value>(&body).unwrap()["op"] == "wake");
        assert!(wake, "the waiting wake was not sent");
    }

    #[test]
    fn messages_keep_their_kind_and_body_and_refuse_bad_lengths() {
        let mut buf = Vec::new();
        write_message(&mut buf, VIDEO, &[b"ab", b"cd"]).unwrap();
        let (kind, body) = read_message(&mut buf.as_slice()).unwrap();
        assert_eq!((kind, body.as_slice()), (VIDEO, &b"abcd"[..]));
        for len in [0u32, (MAX_MESSAGE + 1) as u32] {
            let bad = len.to_le_bytes();
            assert!(read_message(&mut &bad[..]).is_err(), "length {len}");
        }
    }

    /// An agent opening a 1080p software stream receives the preset's
    /// bitrate on the first room update, plus the current congestion signal.
    #[test]
    fn desktop_agent_keeps_the_negotiated_rate() {
        let (mut reader, writer) = std::io::pipe().unwrap();
        let link = Arc::new(Link::new());
        *link.out.lock().unwrap() = Some(BufWriter::new(Box::new(writer)));
        let agent = link.clone();
        let (seen, result) = std_mpsc::channel();
        std::thread::spawn(move || {
            let (_, body) = read_message(&mut reader).unwrap();
            let open: Value = serde_json::from_slice(&body).unwrap();
            let start = VideoStart {
                codec: "av1".into(),
                width: 1920,
                height: 1080,
                ..Default::default()
            };
            let reply = json!({"id": open["id"], "ok": {"start": start}});
            agent.received(JSON, serde_json::to_vec(&reply).unwrap());
            let (_, body) = read_message(&mut reader).unwrap();
            seen.send(serde_json::from_slice::<Value>(&body).unwrap())
                .unwrap();
        });
        let targets = Arc::new(Targets::default());
        targets.congested.store(true, Ordering::Relaxed);
        let stop = Arc::new(AtomicBool::new(false));
        let (tx, _rx) = mpsc::channel(1);
        let _opened = link
            .open_video(
                None,
                &[Choice {
                    codec: "av1",
                    i444: false,
                }],
                crate::video::Want::default(),
                tx,
                Arc::default(),
                targets,
                stop.clone(),
            )
            .unwrap();
        let first = result.recv_timeout(Duration::from_secs(2));
        stop.store(true, Ordering::Relaxed);
        let first = first.unwrap();
        assert_eq!(first["op"], "video.targets");
        assert_eq!(first["bitrate"], 1_388_000);
        assert_eq!(first["congested"], true);
    }

    #[test]
    fn video_streams_through_the_agent_until_the_session_stops_it() {
        let link = linked();
        let (tx, mut rx) = mpsc::channel(2);
        let key = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let targets = Arc::new(Targets::default());
        // The screen comes through the agent, in the choice that crossed to
        // it: software VP9 in full colour.
        let choices = [Choice {
            codec: "vp9-sw",
            i444: true,
        }];
        let (start, _, video) = match link.open_video(
            None,
            &choices,
            crate::video::Want::default(),
            tx,
            key,
            targets,
            stop.clone(),
        ) {
            Ok(opened) => opened,
            // A machine that cannot capture (no display, no permission)
            // says why; the helper's session then shows its placeholder.
            Err(why) => {
                assert!(!why.is_empty(), "a refusal without a reason");
                return;
            }
        };
        assert!(start.width > 0 && start.height > 0);
        assert_eq!((start.codec.as_str(), start.i444), ("vp9-sw", true));
        let frame = rx.blocking_recv().expect("a frame through the agent");
        assert!(!frame.data.is_empty());
        // The stream ends as its source drops it: the link forgets it at
        // once, before any stream the session opens next.
        stop.store(true, Ordering::Relaxed);
        drop(video);
        assert!(link.streams.lock().unwrap().is_empty(), "stream not closed");
    }

    /// Regression: the key frame asked for after the helper's channel from
    /// the agent filled found it still full on a slow path; it was dropped
    /// and never asked for again, and the picture stopped for good. The
    /// link asks again while it leaves frames out, at most every KEY_AGAIN.
    #[test]
    fn a_dropped_key_frame_is_asked_for_again() {
        let (mut down_r, down_w) = std::io::pipe().unwrap();
        let link = Link::new();
        *link.out.lock().unwrap() = Some(BufWriter::new(Box::new(down_w)));
        let (tx, mut rx) = mpsc::channel(1);
        link.streams.lock().unwrap().insert(
            7,
            Stream {
                tx,
                skipping: false,
                asked: None,
            },
        );
        let frame = |key: bool| {
            let mut body = 7u32.to_le_bytes().to_vec();
            body.push(if key { crate::media::KEY_FRAME } else { 0 });
            body.extend_from_slice(&[0; 12]);
            body.extend_from_slice(b"data");
            body
        };
        link.received(VIDEO, frame(false)); // fills the channel
        link.received(VIDEO, frame(false)); // left out: asked
        link.received(VIDEO, frame(true)); // the key frame finds it full: too soon
        std::thread::sleep(KEY_AGAIN);
        link.received(VIDEO, frame(true)); // full again: asked again
        rx.try_recv().unwrap();
        link.received(VIDEO, frame(true)); // fits
        assert!(!link.streams.lock().unwrap()[&7].skipping);
        assert_eq!(
            rx.try_recv().unwrap().flags & crate::media::KEY_FRAME,
            crate::media::KEY_FRAME
        );
        *link.out.lock().unwrap() = None;
        let mut asked = 0;
        while let Ok((_, body)) = read_message(&mut down_r) {
            let v: Value = serde_json::from_slice(&body).unwrap();
            asked += usize::from(v["op"] == "video.key" && v["stream"] == 7);
        }
        assert_eq!(asked, 2, "asked once per loss and again after KEY_AGAIN");
    }

    /// A stream whose capture ended in the agent ends in the helper too, so
    /// the session sees its frames end and opens it again.
    #[test]
    fn a_stream_the_agent_ended_ends_in_the_helper() {
        let link = Link::new();
        let (tx, mut rx) = mpsc::channel(1);
        link.streams.lock().unwrap().insert(
            3,
            Stream {
                tx,
                skipping: false,
                asked: None,
            },
        );
        link.received(JSON, br#"{"ended": 3}"#.to_vec());
        assert!(link.streams.lock().unwrap().is_empty());
        assert!(rx.blocking_recv().is_none(), "the session's frames end");
    }

    /// A new agent first hears how the host user chose to capture: whether
    /// Kyokai's windows show and the sound to share (regression: an agent
    /// that started again shared what the computer plays).
    #[test]
    fn a_new_agent_hears_the_capture_choices_first() {
        let (down_r, down_w) = std::io::pipe().unwrap();
        let (up_r, _up_w) = std::io::pipe().unwrap();
        let link = Arc::new(Link::new());
        link.attach(Box::new(up_r), Box::new(down_w));
        let mut down = down_r;
        let mut heard = Vec::new();
        for _ in 0..2 {
            let (kind, body) = read_message(&mut down).unwrap();
            assert_eq!(kind, JSON);
            let v: Value = serde_json::from_slice(&body).unwrap();
            heard.push((v["op"].as_str().unwrap_or_default().to_owned(), v));
        }
        assert_eq!(heard[0].0, "capture.show");
        assert_eq!(heard[0].1["show"], json!(crate::video::show_kyokai()));
        assert_eq!(heard[1].0, "sound.source");
        assert_eq!(heard[1].1["source"], json!(crate::audio::chosen().1));
    }

    /// A person's input goes to the agent with the engine's decision whether
    /// it may reach Kyokai's windows, and without waiting for an answer.
    #[test]
    fn input_carries_whether_it_may_reach_kyokai() {
        let (down_r, down_w) = std::io::pipe().unwrap();
        let (up_r, _up_w) = std::io::pipe().unwrap();
        let link = Arc::new(Link::new());
        link.attach(Box::new(up_r), Box::new(down_w));
        let mut down = down_r;
        // The capture choices come first (a_new_agent_hears_the_capture_choices_first).
        for _ in 0..2 {
            read_message(&mut down).unwrap();
        }
        for kyokai in [true, false] {
            assert!(link.inject(7, &Event::Text { text: "x".into() }, None, kyokai));
            let (_, body) = read_message(&mut down).unwrap();
            let v: Value = serde_json::from_slice(&body).unwrap();
            assert_eq!(v["op"], "input");
            assert_eq!(v["kyokai"], kyokai);
            assert_eq!(v["id"], 0, "no answer awaited");
        }
    }

    #[test]
    fn calls_fail_cleanly_without_an_agent_and_after_it_left() {
        let link = Arc::new(Link::new());
        assert_eq!(link.displays(), Vec::new());
        assert!(!link.inject(1, &Event::Text { text: "x".into() }, None, false));
        // An agent that goes away mid-session: calls answer at once.
        let (down_r, down_w) = std::io::pipe().unwrap();
        let (up_r, up_w) = std::io::pipe().unwrap();
        let link = Arc::new(Link::new());
        link.attach(Box::new(up_r), Box::new(down_w));
        drop((down_r, up_w));
        let t0 = Instant::now();
        while link.connected_for_tests() {
            assert!(t0.elapsed() < Duration::from_secs(5));
            std::thread::sleep(Duration::from_millis(10));
        }
        assert!(link.pointer(None).is_none());
    }

    /// Regression: in helper modes, `RemoteClipboard::set` rejected images and
    /// `clip.item` did not pass `allow_files`. Verify the helper forwards
    /// opaque PNGs without decoding and passes the `files` flag.
    #[test]
    fn remote_clipboard_forwards_opaque_png_and_allow_files() {
        let (mut down_r, down_w) = std::io::pipe().unwrap();
        let (up_r, mut up_w) = std::io::pipe().unwrap();
        let link = Arc::new(Link::new());
        link.attach(Box::new(up_r), Box::new(down_w));

        let responder = std::thread::spawn(move || {
            let mut seen = Vec::new();
            // Skip initial 2 capture-choice notifications (`capture.show`, `sound.source`).
            for _ in 0..2 {
                let _ = read_message(&mut down_r).unwrap();
            }
            for _ in 0..2 {
                let (_, body) = read_message(&mut down_r).unwrap();
                let v: Value = serde_json::from_slice(&body).unwrap();
                let id = v["id"].as_u64().unwrap();
                let reply = match v["op"].as_str().unwrap() {
                    "clip.item" => json!({"id": id, "ok": Value::Null}),
                    "clip.set" => json!({"id": id, "ok": true}),
                    _ => json!({"id": id, "err": "unexpected"}),
                };
                seen.push(v);
                let out = serde_json::to_vec(&reply).unwrap();
                write_message(&mut up_w, JSON, &[&out]).unwrap();
            }
            seen
        });

        let mut board = link.clipboard();
        assert_eq!(board.item_for(false), None);
        assert!(board.set(&crate::clipboard::Item::Png("AQID".into())));
        drop(link);

        let seen = responder.join().unwrap();
        assert_eq!(seen[0]["op"], "clip.item");
        assert_eq!(seen[0]["files"], json!(false));
        assert_eq!(seen[1]["op"], "clip.set");
        assert_eq!(seen[1]["item"]["kind"], "image");
        assert_eq!(seen[1]["item"]["png"], "AQID");
    }

    impl Link {
        fn connected_for_tests(&self) -> bool {
            self.out.lock().unwrap().is_some()
        }
    }
}
