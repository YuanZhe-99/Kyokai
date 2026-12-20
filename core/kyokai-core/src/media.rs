//! Media inside a session (doc/en-us/protocol.md, "Media"): frames split
//! into binary chunks for the Noise channel and reassembled on the other
//! side, the controller's queue that the engine drains for its GUI, and the
//! host's test-pattern source.

use serde::{Deserialize, Serialize};
use std::collections::{HashMap, VecDeque};
use std::sync::{Condvar, Mutex};
use std::time::{Duration, Instant};

/// First plaintext byte of a media chunk (JSON control messages start with
/// `{`).
pub const CHUNK_TAG: u8 = 0x01;

/// First plaintext byte of a multiplexed multi-display video chunk
/// (`multi-display`).
pub const STREAM_CHUNK_TAG: u8 = 0x06;

/// A plaintext that starts with this byte is one Opus packet of the
/// host's sound (the rest of it).
pub const AUDIO_TAG: u8 = 0x04;
/// Compact binary RTT probe/echo (`[0x08, reply: u8, id: u32 BE]`, 6 bytes).
pub const PROBE_TAG: u8 = 0x08;
/// Compact binary cursor position (`[0x09, flags: u8, display: u8, x: f32 BE, y: f32 BE]`, 11 bytes).
pub const CURSOR_TAG: u8 = 0x09;
/// Compact binary frame acknowledgement (`[0x0A, has_stream: u8, stream: u8, frame: u32 BE]`, 7 bytes).
pub const ACK_TAG: u8 = 0x0A;

/// Encodes a compact 6-byte binary RTT probe (`reply = false`) or echo (`reply = true`).
pub fn encode_probe(reply: bool, id: u32) -> [u8; 6] {
    let mut b = [0u8; 6];
    b[0] = PROBE_TAG;
    b[1] = u8::from(reply);
    b[2..6].copy_from_slice(&id.to_be_bytes());
    b
}

/// Decodes a compact 6-byte binary RTT probe/echo, returning `(reply, id)`.
pub fn decode_probe(pkt: &[u8]) -> Option<(bool, u32)> {
    if pkt.len() != 6 || pkt[0] != PROBE_TAG {
        return None;
    }
    let reply = pkt[1] != 0;
    let id = u32::from_be_bytes([pkt[2], pkt[3], pkt[4], pkt[5]]);
    Some((reply, id))
}

/// Encodes a compact 11-byte binary cursor update.
pub fn encode_cursor(x: f32, y: f32, visible: bool, display: Option<usize>) -> [u8; 11] {
    let mut b = [0u8; 11];
    b[0] = CURSOR_TAG;
    b[1] = u8::from(visible) | (u8::from(display.is_some()) << 1);
    b[2] = display.unwrap_or(0).min(u8::MAX as usize) as u8;
    b[3..7].copy_from_slice(&x.to_be_bytes());
    b[7..11].copy_from_slice(&y.to_be_bytes());
    b
}

/// Decodes a compact 11-byte binary cursor update into `(x, y, visible, display)`.
pub fn decode_cursor(pkt: &[u8]) -> Option<(f32, f32, bool, Option<usize>)> {
    if pkt.len() != 11 || pkt[0] != CURSOR_TAG {
        return None;
    }
    let visible = pkt[1] & 1 != 0;
    let display = (pkt[1] & 2 != 0).then_some(pkt[2] as usize);
    let x = f32::from_be_bytes([pkt[3], pkt[4], pkt[5], pkt[6]]);
    let y = f32::from_be_bytes([pkt[7], pkt[8], pkt[9], pkt[10]]);
    if !x.is_finite() || !y.is_finite() {
        return None;
    }
    Some((x, y, visible, display))
}

/// Encodes a compact 7-byte binary frame acknowledgement.
pub fn encode_ack(frame: u32, stream: Option<usize>) -> [u8; 7] {
    let mut b = [0u8; 7];
    b[0] = ACK_TAG;
    b[1] = u8::from(stream.is_some());
    b[2] = stream.unwrap_or(0).min(u8::MAX as usize) as u8;
    b[3..7].copy_from_slice(&frame.to_be_bytes());
    b
}

/// Decodes a compact 7-byte binary frame acknowledgement into `(frame, stream)`.
pub fn decode_ack(pkt: &[u8]) -> Option<(u32, Option<usize>)> {
    if pkt.len() != 7 || pkt[0] != ACK_TAG {
        return None;
    }
    let stream = (pkt[1] != 0).then_some(pkt[2] as usize);
    let frame = u32::from_be_bytes([pkt[3], pkt[4], pkt[5], pkt[6]]);
    Some((frame, stream))
}
/// Chunk header: tag, frame number (u32), chunk index and count (u16 each),
/// flags (u8), presentation time in microseconds (u64).
const HEADER: usize = 1 + 4 + 2 + 2 + 1 + 8;
/// Multiplexed chunk header: tag (u8), stream_id (u8), frame (u32), chunk
/// index and count (u16 each), flags (u8), presentation time (u64).
const STREAM_HEADER: usize = 1 + 1 + 4 + 2 + 2 + 1 + 8;
/// Maximum simultaneous multiplexed streams accepted per session.
const MAX_STREAMS: usize = 16;
/// The frame is a key frame (decodable on its own).
pub const KEY_FRAME: u8 = 1;
/// Largest frame accepted on the wire and deliverable over the local API
/// (`localapi.MaxPacket` = 32 MiB, minus room for the 11-byte local header).
/// A 4K raw RGBA picture (3840×2160×4 = 33 177 600 bytes) still fits.
pub const MAX_FRAME_BYTES: usize = (32 << 20) - 64;
/// Total in-progress reassembly bytes budgeted across all concurrent streams
/// of one session, preventing a peer from pinning memory across many streams.
pub const MAX_REASSEMBLY_BYTES: usize = 48 << 20;
/// Total queued media bytes budgeted per controller session (`Queue`), so a
/// slow reader or multi-display burst has a strict memory ceiling.
pub const MAX_QUEUE_BYTES: usize = 64 << 20;
/// Buffer capacity ceiling retained by an idle `Reassembler` after a frame
/// fails or is abandoned (prevents a large aborted frame pinning capacity).
const MAX_IDLE_REASSEMBLY_CAP: usize = 2 << 20;

/// Packet kinds between the engine and its GUI (one per packet, first byte).
pub mod packet {
    /// engine → GUI: `{codec, width, height}` JSON, before the first frame
    /// and whenever the stream changes.
    pub const VIDEO_START: u8 = 1;
    /// engine → GUI: flags (u8), presentation time (u64 µs), frame bytes.
    pub const FRAME: u8 = 2;
    /// GUI → engine: a JSON control message for the host (input, key frame).
    pub const CONTROL: u8 = 3;
    /// engine → GUI: the host's `{delay_ms, fps, bitrate}` JSON, every second.
    pub const STATS: u8 = 4;
    /// engine → GUI: the host's pointer `{x, y, visible}` JSON.
    pub const CURSOR: u8 = 7;
    /// engine → GUI: the host's displays `{list, current}` JSON.
    pub const DISPLAYS: u8 = 8;
    /// engine → GUI: the session actions the host offers
    /// `{ctrl_alt_del, blocked, privacy}` JSON.
    pub const ACTIONS: u8 = 9;
    /// engine → GUI: `{codecs}` JSON, what the host can send that this
    /// controller decodes, for the viewer's codec choice.
    pub const CODECS: u8 = 11;
    /// engine → GUI: one Opus packet of the host's sound.
    pub const AUDIO: u8 = 12;
    /// engine → GUI: what crossed the session's clipboard, for the viewer's
    /// history: `{from, at, text | png | files}` JSON (`from`: "controller"
    /// for what this side sent, "host" for what the host's side put here;
    /// `at`: Unix milliseconds).
    pub const CLIPBOARD: u8 = 13;
    /// Either way, for a tunnel's session: its bytes (doc/en-us/remote-services.md).
    pub const TUNNEL: u8 = 14;
    /// engine → GUI: `{paused}` JSON, whether the session refuses input as
    /// behind now (`session::InputGate`); a newer one replaces one waiting.
    pub const INPUT: u8 = 15;
    /// engine → GUI (`multi-display`): stream_id (u8), flags (u8),
    /// presentation time (u64 µs), frame bytes.
    pub const STREAM_FRAME: u8 = 17;
    /// Either way, for a VNC tunnel's loopback UDP datagrams (Apple High
    /// Performance Screen Sharing): leg (u8), port (u16 big-endian), payload.
    pub const TUNNEL_UDP: u8 = 18;
}

/// What a video stream carries, sent before its first frame.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct VideoStart {
    /// `raw-rgba` (the test pattern) or a codec name.
    pub codec: String,
    pub width: u32,
    pub height: u32,
    /// Full colour (4:4:4); left out when false.
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub i444: bool,
    /// The host's encoder: `videotoolbox`, `media-foundation`, `libvpx` or
    /// `libaom` (empty for the test pattern), and whether it runs in
    /// hardware, as the encoder itself reports.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub encoder: String,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    pub hardware: bool,
    /// Why the host sends a placeholder (the test pattern) instead of its
    /// screen, while it keeps trying the screen; left out for the screen.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub placeholder: Option<String>,
    /// The size the viewer chose that is in force (`video::Size`'s names),
    /// from a host that takes the choice (`resolution`); left out by older
    /// hosts, whose viewers then offer no choice.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub size: Option<String>,
    /// Display index when multiplexed in multi-display mode (`multi-display`);
    /// absent in single-display mode.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub stream: Option<usize>,
}

/// Calls `emit` with each chunk of one frame that fits `max_plaintext`
/// without allocating an outer `Vec<Vec<u8>>`.
pub fn for_each_chunk<E>(
    frame: u32,
    flags: u8,
    pts_us: u64,
    data: &[u8],
    max_plaintext: usize,
    mut emit: impl FnMut(Vec<u8>) -> Result<(), E>,
) -> Result<(), E> {
    let room = max_plaintext.saturating_sub(HEADER).max(1);
    let count = data.len().div_ceil(room).max(1);
    for i in 0..count {
        let part = &data[(i * room).min(data.len())..((i + 1) * room).min(data.len())];
        let mut c = Vec::with_capacity(HEADER + part.len());
        c.push(CHUNK_TAG);
        c.extend_from_slice(&frame.to_be_bytes());
        c.extend_from_slice(&(i as u16).to_be_bytes());
        c.extend_from_slice(&(count as u16).to_be_bytes());
        c.push(flags);
        c.extend_from_slice(&pts_us.to_be_bytes());
        c.extend_from_slice(part);
        emit(c)?;
    }
    Ok(())
}

/// Calls `emit` with each multiplexed display chunk (`STREAM_CHUNK_TAG`) that
/// fits `max_plaintext` without allocating an outer `Vec<Vec<u8>>`.
pub fn for_each_stream_chunk<E>(
    stream_id: u8,
    frame: u32,
    flags: u8,
    pts_us: u64,
    data: &[u8],
    max_plaintext: usize,
    mut emit: impl FnMut(Vec<u8>) -> Result<(), E>,
) -> Result<(), E> {
    let room = max_plaintext.saturating_sub(STREAM_HEADER).max(1);
    let count = data.len().div_ceil(room).max(1);
    for i in 0..count {
        let part = &data[(i * room).min(data.len())..((i + 1) * room).min(data.len())];
        let mut c = Vec::with_capacity(STREAM_HEADER + part.len());
        c.push(STREAM_CHUNK_TAG);
        c.push(stream_id);
        c.extend_from_slice(&frame.to_be_bytes());
        c.extend_from_slice(&(i as u16).to_be_bytes());
        c.extend_from_slice(&(count as u16).to_be_bytes());
        c.push(flags);
        c.extend_from_slice(&pts_us.to_be_bytes());
        c.extend_from_slice(part);
        emit(c)?;
    }
    Ok(())
}

/// Splits one frame into chunks that each fit one Noise message.
#[cfg(test)]
pub fn chunks(
    frame: u32,
    flags: u8,
    pts_us: u64,
    data: &[u8],
    max_plaintext: usize,
) -> Vec<Vec<u8>> {
    let mut out = Vec::new();
    let _ = for_each_chunk::<()>(frame, flags, pts_us, data, max_plaintext, |c| {
        out.push(c);
        Ok(())
    });
    out
}

/// Splits one multiplexed display frame into `STREAM_CHUNK_TAG` chunks.
#[cfg(test)]
pub fn stream_chunks(
    stream_id: u8,
    frame: u32,
    flags: u8,
    pts_us: u64,
    data: &[u8],
    max_plaintext: usize,
) -> Vec<Vec<u8>> {
    let mut out = Vec::new();
    let _ =
        for_each_stream_chunk::<()>(stream_id, frame, flags, pts_us, data, max_plaintext, |c| {
            out.push(c);
            Ok(())
        });
    out
}

/// A frame put back together from its chunks.
pub struct Frame {
    pub flags: u8,
    pub pts_us: u64,
    pub data: Vec<u8>,
    /// Only consecutive deltas can follow the previous completed frame.
    missing_reference: bool,
}

/// Reads a media chunk's frame number when it is the frame's last chunk.
/// Returns: the frame number, or None for any other chunk or a malformed one.
pub fn last_chunk(chunk: &[u8]) -> Option<u32> {
    if chunk.len() < HEADER || chunk[0] != CHUNK_TAG {
        return None;
    }
    let index = u16::from_be_bytes([chunk[5], chunk[6]]);
    let count = u16::from_be_bytes([chunk[7], chunk[8]]);
    (index.checked_add(1) == Some(count))
        .then(|| u32::from_be_bytes([chunk[1], chunk[2], chunk[3], chunk[4]]))
}

/// Reads a multiplexed chunk's `(stream_id, frame)` when it is the frame's
/// last chunk.
pub fn last_stream_chunk(chunk: &[u8]) -> Option<(u8, u32)> {
    if chunk.len() < STREAM_HEADER || chunk[0] != STREAM_CHUNK_TAG {
        return None;
    }
    let index = u16::from_be_bytes([chunk[6], chunk[7]]);
    let count = u16::from_be_bytes([chunk[8], chunk[9]]);
    (index.checked_add(1) == Some(count)).then(|| {
        (
            chunk[1],
            u32::from_be_bytes([chunk[2], chunk[3], chunk[4], chunk[5]]),
        )
    })
}

/// Collects one frame at a time; a chunk of a newer frame drops the
/// unfinished older one (latest frame wins).
#[derive(Default)]
pub struct Reassembler {
    frame: Option<u32>,
    /// Last complete wire number. A partial reset must not erase a gap.
    completed: Option<u32>,
    next: u16,
    flags: u8,
    pts_us: u64,
    data: Vec<u8>,
}

impl Reassembler {
    /// Adds one chunk (starting with CHUNK_TAG).
    /// Returns: a finished frame, or None while it is incomplete.
    /// Notes: malformed, out-of-order or oversized chunks reset the frame
    /// and are otherwise ignored; they never panic.
    pub fn push(&mut self, chunk: &[u8]) -> Option<Frame> {
        if chunk.len() < HEADER || chunk[0] != CHUNK_TAG {
            return None;
        }
        let frame = u32::from_be_bytes(chunk[1..5].try_into().ok()?);
        let index = u16::from_be_bytes(chunk[5..7].try_into().ok()?);
        let count = u16::from_be_bytes(chunk[7..9].try_into().ok()?);
        let flags = chunk[9];
        let pts_us = u64::from_be_bytes(chunk[10..18].try_into().ok()?);
        self.push_parts(
            frame,
            index,
            count,
            flags,
            pts_us,
            &chunk[HEADER..],
            MAX_FRAME_BYTES,
        )
    }

    /// Drops the partial frame and releases oversized capacity so aborted
    /// frames never pin memory.
    fn reset(&mut self) {
        self.frame = None;
        self.next = 0;
        self.data.clear();
        if self.data.capacity() > MAX_IDLE_REASSEMBLY_CAP {
            self.data = Vec::new();
        }
    }

    /// Bytes currently held in the incomplete frame buffer.
    fn buffered_bytes(&self) -> usize {
        self.data.len()
    }

    /// Reassembles a parsed chunk payload into a complete `Frame` within
    /// `limit` bytes.
    #[allow(clippy::too_many_arguments)]
    fn push_parts(
        &mut self,
        frame: u32,
        index: u16,
        count: u16,
        flags: u8,
        pts_us: u64,
        part: &[u8],
        limit: usize,
    ) -> Option<Frame> {
        if index == 0 {
            self.frame = Some(frame);
            self.next = 0;
            self.flags = flags;
            self.pts_us = pts_us;
            self.data.clear();
        }
        if self.frame != Some(frame) || index != self.next || index >= count {
            self.reset();
            return None;
        }
        if self
            .data
            .len()
            .checked_add(part.len())
            .is_none_or(|n| n > limit)
        {
            self.reset();
            return None;
        }
        self.data.extend_from_slice(part);
        self.next += 1;
        if self.next < count {
            return None;
        }
        self.frame = None;
        let previous = self.completed.replace(frame);
        Some(Frame {
            flags: self.flags,
            pts_us: self.pts_us,
            data: std::mem::take(&mut self.data),
            missing_reference: self.flags & KEY_FRAME == 0
                && previous != Some(frame.wrapping_sub(1)),
        })
    }
}

/// Reassembles multiplexed multi-display frames independently per stream ID,
/// enforcing a shared total memory ceiling (`max_bytes`) across all streams.
pub struct StreamReassemblers {
    streams: HashMap<u8, Reassembler>,
    max_bytes: usize,
    total_bytes: usize,
}

impl Default for StreamReassemblers {
    fn default() -> Self {
        StreamReassemblers {
            streams: HashMap::new(),
            max_bytes: MAX_REASSEMBLY_BYTES,
            total_bytes: 0,
        }
    }
}

impl StreamReassemblers {
    /// Creates a reassembler set with a custom total memory budget (for tests).
    #[cfg(test)]
    pub fn with_budget(max_bytes: usize) -> Self {
        StreamReassemblers {
            streams: HashMap::new(),
            max_bytes,
            total_bytes: 0,
        }
    }

    /// Drops buffered state for streams not in `keep`, freeing their memory
    /// when the watched display set changes.
    pub fn retain_streams(&mut self, keep: &[usize]) {
        self.streams
            .retain(|&id, _| keep.contains(&usize::from(id)));
        self.total_bytes = self.streams.values().map(Reassembler::buffered_bytes).sum();
    }

    /// Current total in-progress reassembly bytes held across all streams.
    #[cfg(test)]
    pub fn total_bytes(&self) -> usize {
        self.total_bytes
    }

    /// Adds one multiplexed chunk (`STREAM_CHUNK_TAG`).
    /// Returns: `(stream_id, Frame)` when that stream's frame is complete.
    /// Notes: if accepting the chunk would exceed `max_bytes` across all
    /// streams, only that stream's partial frame is reset while other streams
    /// continue unaffected.
    pub fn push(&mut self, chunk: &[u8]) -> Option<(u8, Frame)> {
        if chunk.len() < STREAM_HEADER || chunk[0] != STREAM_CHUNK_TAG {
            return None;
        }
        let stream_id = chunk[1];
        if !self.streams.contains_key(&stream_id) && self.streams.len() >= MAX_STREAMS {
            return None;
        }
        let frame = u32::from_be_bytes(chunk[2..6].try_into().ok()?);
        let index = u16::from_be_bytes(chunk[6..8].try_into().ok()?);
        let count = u16::from_be_bytes(chunk[8..10].try_into().ok()?);
        let flags = chunk[10];
        let pts_us = u64::from_be_bytes(chunk[11..19].try_into().ok()?);
        let part = &chunk[STREAM_HEADER..];
        let entry = self.streams.entry(stream_id).or_default();
        let before = entry.buffered_bytes();
        let other = self.total_bytes.saturating_sub(before);
        let stream_limit = MAX_FRAME_BYTES.min(self.max_bytes.saturating_sub(other));
        let assembled = entry.push_parts(frame, index, count, flags, pts_us, part, stream_limit);
        let after = entry.buffered_bytes();
        self.total_bytes = other + after;
        assembled.map(|f| (stream_id, f))
    }
}

/// The controller's media for its GUI: packets waiting to be read; a
/// reader that falls behind loses the stale frames and goes on from the
/// next key frame.
pub struct Queue {
    inner: Mutex<Inner>,
    ready: Condvar,
}

/// A queue's packets and state.
struct Inner {
    /// Local arrival times keep host clock changes and PTS resets out of queue age.
    packets: VecDeque<(Instant, Vec<u8>)>,
    queued_bytes: usize,
    keep_frames: usize,
    max_bytes: usize,
    closed: bool,
    /// Frames were dropped for a slow reader: the frames up to the next
    /// key frame cannot be decoded without them, so they are left out too.
    skipping: bool,
    /// Per-stream drop state for multiplexed multi-display frames
    /// (`packet::STREAM_FRAME`), isolated so a slow stream does not disrupt
    /// another display.
    skipping_streams: HashMap<u8, bool>,
    /// When a reader last took a packet: a session with no viewer open
    /// drops frames too, but asks for no key frames.
    read: Option<Instant>,
}

impl Inner {
    fn new(keep_frames: usize, max_bytes: usize) -> Self {
        Inner {
            packets: VecDeque::new(),
            queued_bytes: 0,
            keep_frames,
            max_bytes,
            closed: false,
            skipping: false,
            skipping_streams: HashMap::new(),
            read: None,
        }
    }

    fn retain_packets(&mut self, mut keep: impl FnMut(usize, &Vec<u8>) -> bool) {
        let mut idx = 0usize;
        let mut bytes = 0usize;
        self.packets.retain(|(_, p)| {
            let ok = keep(idx, p);
            idx += 1;
            if ok {
                bytes += p.len();
            }
            ok
        });
        self.queued_bytes = bytes;
    }

    fn remove_packet(&mut self, idx: usize) {
        if let Some((_, p)) = self.packets.remove(idx) {
            self.queued_bytes = self.queued_bytes.saturating_sub(p.len());
        }
    }

    /// Detects sustained local backlog on one display, including an optional
    /// incoming key frame. A single still picture and a burst arriving together
    /// do not qualify, regardless of their age on the host.
    fn behind(&self, stream: Option<u8>, incoming: Option<Instant>) -> bool {
        if self.packets.len() + usize::from(incoming.is_some()) < 3 {
            return false;
        }
        let mut arrivals = self
            .packets
            .iter()
            .filter_map(|(at, p)| match (stream, p.as_slice()) {
                (None, [packet::FRAME, ..]) => Some(*at),
                (Some(id), [packet::STREAM_FRAME, s, ..]) if id == *s => Some(*at),
                _ => None,
            })
            .chain(incoming);
        let (Some(first), Some(last)) = (arrivals.next(), arrivals.next_back()) else {
            return false;
        };
        last.saturating_duration_since(first) >= VIDEO_BACKLOG && arrivals.next().is_some()
    }
}

/// Start catching up at the same delay that streaming diagnostics flag as a spike.
const VIDEO_BACKLOG: Duration = Duration::from_millis(crate::diag::SPIKE_WARN_MS as u64);

/// How long after its last packet a reader counts as gone.
const READER_GONE: Duration = Duration::from_secs(2);

/// Production per-stream frame limit: matches `video::MAX_IN_FLIGHT` so a
/// burst after a stall on a long round trip is not taken for a slow reader.
pub const PROD_KEEP_FRAMES: usize = crate::video::MAX_IN_FLIGHT as usize;
/// Frames kept for a slow reader; older ones are dropped first.
#[cfg(not(test))]
const KEEP_FRAMES: usize = PROD_KEEP_FRAMES;
/// The unit tests' default queue keeps 3 frames, which their counts rely on;
/// production depth (`PROD_KEEP_FRAMES`) is exercised via `Queue::with_limits`.
#[cfg(test)]
const KEEP_FRAMES: usize = 3;
/// Sound packets kept for a reader that fell behind: 200 ms; older ones go.
const KEEP_SOUND: usize = 20;
/// Clipboard packets kept for a reader that is not reading (an image's
/// packet holds up to 4 MiB); older ones go.
const KEEP_CLIPBOARD: usize = 8;

/// Why `Queue::pop` returned nothing.
#[derive(Debug, PartialEq, Eq)]
pub enum Empty {
    Timeout,
    Closed,
}

impl Default for Queue {
    fn default() -> Self {
        Queue::with_limits(KEEP_FRAMES, MAX_QUEUE_BYTES)
    }
}

impl Queue {
    /// Creates a media queue enforcing per-stream frame count `keep_frames` and
    /// total queued byte budget `max_bytes`.
    pub fn with_limits(keep_frames: usize, max_bytes: usize) -> Self {
        Queue {
            inner: Mutex::new(Inner::new(keep_frames.max(1), max_bytes.max(1))),
            ready: Condvar::new(),
        }
    }

    /// Current total packet bytes waiting in the queue (for diagnostics/tests).
    #[cfg(test)]
    pub fn queued_bytes(&self) -> usize {
        self.inner.lock().map(|q| q.queued_bytes).unwrap_or(0)
    }

    /// Hands a last chunk's result to the viewer. A failed assembly or a gap
    /// breaks that display's prediction chain until a key frame arrives.
    pub fn push_frame(&self, stream: Option<u8>, frame: Option<Frame>) {
        let Some(f) = frame.filter(|f| !f.missing_reference) else {
            if let Ok(mut q) = self.inner.lock() {
                if let Some(id) = stream {
                    q.skipping_streams.insert(id, true);
                } else {
                    q.skipping = true;
                }
            }
            return;
        };
        let mut packet = Vec::with_capacity(10 + usize::from(stream.is_some()) + f.data.len());
        if let Some(id) = stream {
            packet.extend_from_slice(&[packet::STREAM_FRAME, id]);
        } else {
            packet.push(packet::FRAME);
        }
        packet.push(f.flags);
        packet.extend_from_slice(&f.pts_us.to_be_bytes());
        packet.extend_from_slice(&f.data);
        self.push(packet);
    }

    /// Retires a previous stream's pictures and key requests without touching
    /// input state, clipboard history or other packets in the shared queue.
    pub fn reset_video(&self) {
        if let Ok(mut q) = self.inner.lock() {
            q.retain_packets(|_, p| {
                !matches!(
                    p[0],
                    packet::VIDEO_START | packet::FRAME | packet::STREAM_FRAME
                )
            });
            q.skipping = false;
            q.skipping_streams.clear();
        }
    }

    /// Adds a packet. A newer stats, pointer, displays, actions or codecs
    /// packet replaces one still waiting. A frame that exceeds `keep_frames` or
    /// the total byte budget (`max_bytes`) drops waiting frames of that stream
    /// (keeping the newest key frame when it fits) and skips until the next key
    /// frame (`waiting_for_key`).
    pub fn push(&self, packet: Vec<u8>) {
        self.push_at(packet, Instant::now());
    }

    /// Queues a packet at its local arrival time, independent of the host clock.
    fn push_at(&self, packet: Vec<u8>, now: Instant) {
        let Ok(mut q) = self.inner.lock() else {
            return;
        };
        if q.closed || packet.is_empty() {
            return;
        }
        // Reject a single impossible non-frame before replacing any useful packet.
        // Frames must still go through the decoder's key-frame recovery below.
        if packet.len() > q.max_bytes && !matches!(packet[0], packet::FRAME | packet::STREAM_FRAME)
        {
            return;
        }
        match packet.first() {
            // The same stream described again (a key frame was asked for)
            // adds nothing to the description still waiting.
            Some(&packet::VIDEO_START)
                if q.packets
                    .iter()
                    .rev()
                    .find_map(|(_, p)| (p.first() == Some(&packet::VIDEO_START)).then_some(p))
                    == Some(&packet) =>
            {
                return;
            }
            Some(
                &kind @ (packet::STATS
                | packet::CURSOR
                | packet::DISPLAYS
                | packet::ACTIONS
                | packet::CODECS
                | packet::INPUT),
            ) => q.retain_packets(|_, p| p.first() != Some(&kind)),
            Some(&kind @ (packet::AUDIO | packet::CLIPBOARD)) => {
                let keep = if kind == packet::AUDIO {
                    KEEP_SOUND
                } else {
                    KEEP_CLIPBOARD
                };
                let mut waiting = q
                    .packets
                    .iter()
                    .filter(|(_, p)| p.first() == Some(&kind))
                    .count();
                while waiting >= keep || q.queued_bytes.saturating_add(packet.len()) > q.max_bytes {
                    let Some(i) = q.packets.iter().position(|(_, p)| p.first() == Some(&kind))
                    else {
                        return;
                    };
                    q.remove_packet(i);
                    waiting -= 1;
                }
            }
            Some(&packet::FRAME) => {
                let key = packet.get(1).is_some_and(|f| f & KEY_FRAME != 0);
                if key {
                    q.skipping = false;
                } else if q.skipping {
                    return;
                }
                let frames = q
                    .packets
                    .iter()
                    .filter(|(_, p)| p.first() == Some(&packet::FRAME))
                    .count();
                let over_bytes = q.queued_bytes.saturating_add(packet.len()) > q.max_bytes;
                if frames >= q.keep_frames || over_bytes || (key && q.behind(None, Some(now))) {
                    // Before a frame that is not a key frame, the newest key
                    // frame waiting stays, alone: a reader that has not
                    // caught up (a viewer still opening) gets one picture it
                    // can decode instead of none (regression: the stream's
                    // first key frame went before the viewer read it).
                    let keep = if key {
                        None
                    } else {
                        q.packets.iter().rposition(|(_, p)| {
                            p.first() == Some(&packet::FRAME)
                                && p.get(1).is_some_and(|f| f & KEY_FRAME != 0)
                        })
                    };
                    q.retain_packets(|idx, p| {
                        p.first() != Some(&packet::FRAME) || Some(idx) == keep
                    });
                    if !key {
                        q.skipping = true;
                        return;
                    }
                    // Even a key frame cannot push the queue past max_bytes: if
                    // it still does not fit, skip and wait for a smaller one.
                    if q.queued_bytes.saturating_add(packet.len()) > q.max_bytes {
                        q.skipping = true;
                        return;
                    }
                }
            }
            Some(&packet::STREAM_FRAME) if packet.len() >= 3 => {
                let stream = packet[1];
                let key = packet[2] & KEY_FRAME != 0;
                if key {
                    q.skipping_streams.insert(stream, false);
                } else if q.skipping_streams.get(&stream).copied().unwrap_or(false) {
                    return;
                }
                let frames = q
                    .packets
                    .iter()
                    .filter(|(_, p)| {
                        p.first() == Some(&packet::STREAM_FRAME) && p.get(1) == Some(&stream)
                    })
                    .count();
                let over_bytes = q.queued_bytes.saturating_add(packet.len()) > q.max_bytes;
                if frames >= q.keep_frames
                    || over_bytes
                    || (key && q.behind(Some(stream), Some(now)))
                {
                    let keep = if key {
                        None
                    } else {
                        q.packets.iter().rposition(|(_, p)| {
                            p.first() == Some(&packet::STREAM_FRAME)
                                && p.get(1) == Some(&stream)
                                && p.get(2).is_some_and(|f| f & KEY_FRAME != 0)
                        })
                    };
                    q.retain_packets(|idx, p| {
                        p.first() != Some(&packet::STREAM_FRAME)
                            || p.get(1) != Some(&stream)
                            || Some(idx) == keep
                    });
                    if !key {
                        q.skipping_streams.insert(stream, true);
                        return;
                    }
                    if q.queued_bytes.saturating_add(packet.len()) > q.max_bytes {
                        q.skipping_streams.insert(stream, true);
                        return;
                    }
                }
            }
            _ => {}
        }
        if q.queued_bytes.saturating_add(packet.len()) > q.max_bytes {
            return;
        }
        q.queued_bytes += packet.len();
        q.packets.push_back((now, packet));
        self.ready.notify_one();
    }

    /// Reports loss or sustained backlog on the arriving display while a
    /// reader is active. Before actual loss it can still decode every delta.
    pub fn waiting_for_key(&self, stream: Option<u8>) -> bool {
        self.inner.lock().is_ok_and(|q| {
            let skipping = match stream {
                Some(id) => q.skipping_streams.get(&id) == Some(&true),
                None => q.skipping,
            };
            q.read.is_some_and(|t| t.elapsed() < READER_GONE)
                && (skipping || q.behind(stream, None))
        })
    }

    /// Reports the displays needing a fresh key frame for an active reader.
    pub fn waiting_for_key_streams(&self) -> Vec<u8> {
        self.inner
            .lock()
            .map(|q| {
                if !q.read.is_some_and(|t| t.elapsed() < READER_GONE) {
                    return Vec::new();
                }
                let mut out: Vec<u8> = q
                    .skipping_streams
                    .iter()
                    .filter_map(|(&s, &skip)| (skip || q.behind(Some(s), None)).then_some(s))
                    .collect();
                out.sort_unstable();
                out
            })
            .unwrap_or_default()
    }

    /// Waits up to `timeout` for the next packet.
    pub fn pop(&self, timeout: Duration) -> Result<Vec<u8>, Empty> {
        let deadline = Instant::now() + timeout;
        let mut q = self.inner.lock().map_err(|_| Empty::Closed)?;
        loop {
            if let Some((_, p)) = q.packets.pop_front() {
                q.queued_bytes = q.queued_bytes.saturating_sub(p.len());
                q.read = Some(Instant::now());
                return Ok(p);
            }
            if q.closed {
                return Err(Empty::Closed);
            }
            let now = Instant::now();
            if now >= deadline {
                return Err(Empty::Timeout);
            }
            q = self
                .ready
                .wait_timeout(q, deadline - now)
                .map_err(|_| Empty::Closed)?
                .0;
        }
    }

    /// Ends the stream: readers see Closed once the queue is drained.
    pub fn close(&self) {
        if let Ok(mut q) = self.inner.lock() {
            q.closed = true;
        }
        self.ready.notify_all();
    }
}

/// The host's test-pattern source: moving colour bars, raw RGBA.
pub struct TestPattern {
    pub width: u32,
    pub height: u32,
    n: u32,
}

impl TestPattern {
    pub const FPS: u32 = 15;

    pub fn new() -> Self {
        TestPattern {
            width: 320,
            height: 180,
            n: 0,
        }
    }

    /// The stream description sent before the first frame.
    pub fn start(&self) -> VideoStart {
        VideoStart {
            codec: "raw-rgba".into(),
            width: self.width,
            height: self.height,
            ..VideoStart::default()
        }
    }

    /// Draws the next frame (every frame is a key frame).
    pub fn next_frame(&mut self) -> Vec<u8> {
        let (w, h) = (self.width as usize, self.height as usize);
        let mut px = vec![0u8; w * h * 4];
        let shift = self.n as usize * 4;
        for y in 0..h {
            for x in 0..w {
                let band = ((x + shift) / 40) % 6;
                let rgb: [u8; 3] = match band {
                    0 => [229, 75, 74],
                    1 => [239, 159, 39],
                    2 => [99, 153, 34],
                    3 => [29, 158, 117],
                    4 => [55, 138, 221],
                    _ => [127, 119, 221],
                };
                let shade = 160 + (y * 95 / h) as u8;
                let i = (y * w + x) * 4;
                px[i] = (rgb[0] as u16 * shade as u16 / 255) as u8;
                px[i + 1] = (rgb[1] as u16 * shade as u16 / 255) as u8;
                px[i + 2] = (rgb[2] as u16 * shade as u16 / 255) as u8;
                px[i + 3] = 255;
            }
        }
        self.n = self.n.wrapping_add(1);
        px
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Audio and clipboard history share the frame budget even below their packet limits.
    #[test]
    fn mixed_media_stays_bounded_and_sound_recovers() {
        for kind in [packet::AUDIO, packet::CLIPBOARD] {
            let q = Queue::with_limits(3, 9);
            q.push(vec![packet::FRAME, KEY_FRAME, 0]);
            for i in 1..=5 {
                q.push(vec![kind, i, i]);
                assert!(
                    q.queued_bytes() <= 9,
                    "kind {kind} exceeded the shared budget"
                );
            }
            q.push(vec![kind; 10]);
            assert_eq!(
                q.pop(Duration::ZERO).unwrap(),
                [packet::FRAME, KEY_FRAME, 0]
            );
            for i in [4, 5] {
                assert_eq!(q.pop(Duration::ZERO).unwrap(), [kind, i, i]);
            }
            assert_eq!(q.pop(Duration::ZERO), Err(Empty::Timeout));
            q.push(vec![kind, 6]);
            q.close();
            assert_eq!(q.pop(Duration::ZERO).unwrap(), [kind, 6]);
            assert_eq!(q.pop(Duration::ZERO), Err(Empty::Closed));
        }
    }

    /// Descriptions and state changes must respect the same ceiling as frames.
    #[test]
    fn queued_descriptions_and_stats_obey_the_byte_limit() {
        let q = Queue::with_limits(3, 6);
        q.push(vec![packet::VIDEO_START, 1]);
        q.push(vec![packet::STATS, 1]);
        q.push(vec![packet::VIDEO_START, 2]);
        q.push(vec![packet::STATS; 7]);
        assert!(q.queued_bytes() <= 6);
        assert_eq!(q.pop(Duration::ZERO).unwrap(), [packet::VIDEO_START, 1]);
        assert_eq!(q.pop(Duration::ZERO).unwrap(), [packet::STATS, 1]);
        assert_eq!(q.pop(Duration::ZERO).unwrap(), [packet::VIDEO_START, 2]);
    }

    /// Sound waits at most KEEP_SOUND packets for a slow reader, the oldest
    /// going first, and never makes video frames go.
    #[test]
    fn sound_waits_at_most_200_ms() {
        let q = Queue::default();
        q.push(vec![packet::FRAME, KEY_FRAME, 0]);
        for i in 0..(KEEP_SOUND as u8 + 5) {
            q.push(vec![packet::AUDIO, i]);
        }
        let mut got = Vec::new();
        while let Ok(p) = q.pop(Duration::ZERO) {
            got.push(p);
        }
        assert_eq!(got[0][0], packet::FRAME);
        let sound: Vec<u8> = got[1..].iter().map(|p| p[1]).collect();
        assert_eq!(sound, (5..KEEP_SOUND as u8 + 5).collect::<Vec<_>>());
    }

    #[test]
    fn only_a_frame_s_last_chunk_is_acknowledged() {
        let data = vec![7u8; 150_000];
        let parts = chunks(9, 0, 1, &data, 65_000);
        assert_eq!(parts.len(), 3);
        let seen: Vec<_> = parts.iter().map(|c| last_chunk(c)).collect();
        assert_eq!(seen, [None, None, Some(9)]);
        assert_eq!(last_chunk(&chunks(4, 0, 1, b"x", 65_000)[0]), Some(4));
        assert_eq!(last_chunk(&[CHUNK_TAG, 0, 0]), None);
        assert_eq!(last_chunk(b"{\"type\":\"ping\"}"), None);
    }

    #[test]
    fn frames_survive_chunking_and_newer_frames_win() {
        let data: Vec<u8> = (0..200_000u32).map(|i| i as u8).collect();
        let mut r = Reassembler::default();
        let a = chunks(1, KEY_FRAME, 42, &data, 65_000);
        assert!(a.len() > 1);
        let b = chunks(2, 0, 43, &data[..10], 65_000);
        // Frame 1 is cut off by frame 2: only frame 2 arrives.
        assert!(r.push(&a[0]).is_none());
        let f = r.push(&b[0]).expect("frame 2");
        assert_eq!(f.data, &data[..10]);
        for c in &a[..a.len() - 1] {
            assert!(r.push(c).is_none());
        }
        let f = r.push(a.last().unwrap()).expect("frame 1");
        assert_eq!(
            (f.flags, f.pts_us, f.data.len()),
            (KEY_FRAME, 42, data.len())
        );
        assert!(
            r.push(&[CHUNK_TAG, 0, 1]).is_none(),
            "short chunks are ignored"
        );
    }

    /// Regression: a slow reader lost the oldest frame and decoded the next
    /// ones without it, which smeared the picture until a key frame; and a
    /// reader that had not read yet lost the stream's first key frame with
    /// the frames after it, and showed nothing.
    #[test]
    fn a_slow_reader_goes_on_from_the_next_key_frame() {
        let q = Queue::default();
        let frame = |n: u8, key: bool| vec![packet::FRAME, if key { KEY_FRAME } else { 0 }, n];
        // With no reader yet (a viewer still opening), the frames after the
        // first key frame go but the key frame stays; no key frame is asked
        // for.
        for n in 0..5 {
            q.push(frame(n, n == 0));
        }
        assert!(!q.waiting_for_key(None));
        q.push(frame(5, true));
        assert_eq!(q.pop(Duration::ZERO).unwrap(), frame(0, true));
        assert_eq!(q.pop(Duration::ZERO).unwrap(), frame(5, true));
        // A reader that took a packet and fell behind waits for a key frame.
        q.push(vec![packet::VIDEO_START]);
        q.push(frame(0, true));
        q.push(frame(1, false));
        q.push(frame(2, false));
        assert!(!q.waiting_for_key(None));
        // A fourth frame finds the reader behind: the frames after the key
        // frame go, and so do the frames until the next key frame.
        q.push(frame(3, false));
        assert!(q.waiting_for_key(None));
        q.push(frame(4, false));
        q.push(frame(5, true));
        assert!(!q.waiting_for_key(None));
        q.push(frame(6, false));
        // The newest key frame waiting is the one that stays.
        q.push(frame(7, false));
        // A full queue keeps a key frame coming (it decodes on its own).
        q.push(frame(8, true));
        let got: Vec<Vec<u8>> = std::iter::from_fn(|| q.pop(Duration::ZERO).ok()).collect();
        assert_eq!(
            got,
            vec![vec![packet::VIDEO_START], frame(5, true), frame(8, true)]
        );
        assert!(!q.waiting_for_key(None));
    }

    /// Regression: with no viewer open, the descriptions a key frame
    /// request brings piled up for the next one.
    #[test]
    fn the_same_stream_description_waits_once() {
        let q = Queue::default();
        let start = |codec: u8| vec![packet::VIDEO_START, codec];
        for _ in 0..10 {
            q.push(start(1));
        }
        q.push(vec![packet::FRAME, KEY_FRAME, 0]);
        q.push(start(1));
        q.push(start(2));
        q.push(start(2));
        let got: Vec<Vec<u8>> = std::iter::from_fn(|| q.pop(Duration::ZERO).ok()).collect();
        assert_eq!(
            got,
            vec![start(1), vec![packet::FRAME, KEY_FRAME, 0], start(2)]
        );
    }

    #[test]
    fn the_queue_reports_closing_after_it_drained() {
        let q = Queue::default();
        q.push(vec![packet::VIDEO_START]);
        q.push(vec![packet::FRAME, KEY_FRAME, 1]);
        q.close();
        q.push(vec![packet::FRAME, 0, 2]);
        assert_eq!(q.pop(Duration::ZERO).unwrap(), vec![packet::VIDEO_START]);
        assert_eq!(
            q.pop(Duration::ZERO).unwrap(),
            vec![packet::FRAME, KEY_FRAME, 1]
        );
        assert_eq!(q.pop(Duration::ZERO), Err(Empty::Closed));
        let open = Queue::default();
        assert_eq!(open.pop(Duration::from_millis(10)), Err(Empty::Timeout));
    }

    /// Regression: with no reader, a stats report a second piled up for as
    /// long as the session lived.
    #[test]
    fn stats_and_the_pointer_keep_only_the_newest_while_clipboard_entries_stay() {
        let q = Queue::default();
        for i in 0..100u8 {
            q.push(vec![packet::STATS, i]);
            q.push(vec![packet::CURSOR, i]);
        }
        q.push(vec![packet::CLIPBOARD, 1]);
        q.push(vec![packet::CLIPBOARD, 2]);
        let got: Vec<Vec<u8>> = std::iter::from_fn(|| q.pop(Duration::ZERO).ok()).collect();
        assert_eq!(
            got,
            vec![
                vec![packet::STATS, 99],
                vec![packet::CURSOR, 99],
                vec![packet::CLIPBOARD, 1],
                vec![packet::CLIPBOARD, 2],
            ]
        );
    }

    #[test]
    fn stream_chunks_reassemble_independently_per_stream() {
        let mut r = StreamReassemblers::default();
        let a: Vec<u8> = (0..200).map(|i| (i % 251) as u8).collect();
        let b: Vec<u8> = (0..180).map(|i| (255 - (i % 251)) as u8).collect();
        let ca = stream_chunks(0, 7, KEY_FRAME, 111, &a, 80);
        let cb = stream_chunks(1, 3, 0, 222, &b, 80);
        assert!(ca.len() > 1 && cb.len() > 1);
        assert_eq!(last_stream_chunk(&ca[0]), None);
        assert_eq!(last_stream_chunk(ca.last().unwrap()), Some((0, 7)));
        assert_eq!(last_stream_chunk(cb.last().unwrap()), Some((1, 3)));
        // Interleave stream 0 and stream 1 chunks.
        let mut got = Vec::new();
        for i in 0..ca.len().max(cb.len()) {
            if let Some(c) = ca.get(i)
                && let Some(f) = r.push(c)
            {
                got.push(f);
            }
            if let Some(c) = cb.get(i)
                && let Some(f) = r.push(c)
            {
                got.push(f);
            }
        }
        assert_eq!(got.len(), 2);
        let f0 = got.iter().find(|(id, _)| *id == 0).unwrap();
        let f1 = got.iter().find(|(id, _)| *id == 1).unwrap();
        assert_eq!(f0.1.flags, KEY_FRAME);
        assert_eq!(f0.1.pts_us, 111);
        assert_eq!(f0.1.data, a);
        assert_eq!(f1.1.flags, 0);
        assert_eq!(f1.1.pts_us, 222);
        assert_eq!(f1.1.data, b);
    }

    #[test]
    fn stream_frames_isolate_slow_reader_drops_per_stream() {
        let q = Queue::default();
        // Prime reader activity so waiting_for_key_streams reports.
        q.push(vec![packet::VIDEO_START, 1]);
        let _ = q.pop(Duration::ZERO).unwrap();

        let sf = |stream: u8, n: u8, key: bool| {
            vec![
                packet::STREAM_FRAME,
                stream,
                if key { KEY_FRAME } else { 0 },
                n,
            ]
        };
        // Stream 0 overflows KEEP_FRAMES (3), stream 1 stays within budget.
        q.push(sf(0, 1, true));
        q.push(sf(1, 1, true));
        q.push(sf(0, 2, false));
        q.push(sf(0, 3, false));
        q.push(sf(0, 4, false)); // overflows stream 0 only
        q.push(sf(1, 2, false)); // stream 1 stays intact
        assert_eq!(q.waiting_for_key_streams(), vec![0]);

        // A key frame on stream 0 clears its skip state.
        q.push(sf(0, 5, true));
        assert!(q.waiting_for_key_streams().is_empty());

        let got: Vec<Vec<u8>> = std::iter::from_fn(|| q.pop(Duration::ZERO).ok()).collect();
        assert_eq!(
            got,
            vec![
                sf(0, 1, true),
                sf(1, 1, true),
                sf(1, 2, false),
                sf(0, 5, true)
            ]
        );
    }

    #[test]
    fn max_frame_bytes_fits_local_api_packet_and_4k_raw_rgba() {
        // 4K raw RGBA (3840x2160x4) fits, and with the 11-byte STREAM_FRAME
        // local API header stays inside localapi.MaxPacket (32 MiB).
        const {
            assert!(3840 * 2160 * 4 <= MAX_FRAME_BYTES);
            assert!(11 + MAX_FRAME_BYTES <= (32 << 20));
        }
    }

    #[test]
    fn stream_reassemblers_enforce_shared_total_budget_without_starving_peers() {
        let mut r = StreamReassemblers::with_budget(1_000);
        // Stream 0 buffers 600 bytes (incomplete).
        let big0 = vec![0xAAu8; 900];
        let c0 = stream_chunks(0, 1, KEY_FRAME, 10, &big0, 320);
        assert!(r.push(&c0[0]).is_none());
        assert!(r.push(&c0[1]).is_none());
        let held0 = r.total_bytes();
        assert!(held0 > 500 && held0 <= 1_000);
        // Stream 1 tries to buffer 600 bytes which would push total over 1000:
        // stream 1 is reset cleanly while stream 0 completes intact!
        let big1 = vec![0xBBu8; 700];
        let c1 = stream_chunks(1, 1, KEY_FRAME, 20, &big1, 320);
        assert!(r.push(&c1[0]).is_none());
        assert!(r.push(&c1[1]).is_none()); // exceeds budget -> stream 1 resets
        assert_eq!(r.total_bytes(), held0);
        // Stream 0 finishes its remaining chunk cleanly.
        let (sid, done0) = r.push(&c0[2]).expect("stream 0 must complete");
        assert_eq!((sid, done0.data.len()), (0, 900));
        assert_eq!(r.total_bytes(), 0);
        // Stream 1 can now complete a fresh frame within budget.
        let ok1 = vec![0xCCu8; 500];
        let c1_ok = stream_chunks(1, 2, KEY_FRAME, 30, &ok1, 320);
        assert!(r.push(&c1_ok[0]).is_none());
        let (sid, done1) = r.push(&c1_ok[1]).expect("stream 1 recovers");
        assert_eq!((sid, done1.data.len()), (1, 500));
        assert_eq!(r.total_bytes(), 0);
    }

    #[test]
    fn queue_enforces_production_depth_and_total_byte_budget() {
        // Production queue depth (48) with a tight byte budget (10 KiB).
        let q = Queue::with_limits(PROD_KEEP_FRAMES, 10_000);
        q.push(vec![packet::VIDEO_START, 1]);
        let _ = q.pop(Duration::ZERO).unwrap();

        let mk = |stream: u8, key: bool, size: usize| {
            let mut v = vec![0u8; size];
            v[0] = packet::STREAM_FRAME;
            v[1] = stream;
            v[2] = if key { KEY_FRAME } else { 0 };
            v
        };
        // Stream 0 pushes two 3 KiB frames (6 KiB total), stream 1 pushes one 3 KiB keyframe (9 KiB).
        q.push(mk(0, true, 3_000));
        q.push(mk(0, false, 3_000));
        q.push(mk(1, true, 3_000));
        assert!(q.queued_bytes() <= 10_000);

        // Stream 0 pushing another 3 KiB non-key frame breaches the 10 KiB budget:
        // stream 0 drops its non-key frame and requests a key frame; stream 1 stays intact.
        q.push(mk(0, false, 3_000));
        assert!(q.queued_bytes() <= 10_000);
        assert_eq!(q.waiting_for_key_streams(), vec![0]);

        // Draining frees queued_bytes back to 0.
        while q.pop(Duration::ZERO).is_ok() {}
        assert_eq!(q.queued_bytes(), 0);
    }

    /// Losing one read every two minutes at 25 fps must not leave the viewer
    /// permanently behind when the reader resumes the producer's exact rate.
    #[test]
    fn long_session_reader_catches_up_before_the_frame_limit() {
        let q = Queue::with_limits(PROD_KEEP_FRAMES, MAX_QUEUE_BYTES);
        let start = Instant::now();
        let (mut previous, mut peak_ms, mut requests) = (0, 0, 0);
        let mut key = true;
        for n in 1..=90_000u64 {
            let mut frame = vec![packet::FRAME, if key { KEY_FRAME } else { 0 }];
            frame.extend_from_slice(&(n * 40_000).to_be_bytes());
            q.push_at(frame, start + Duration::from_millis(n * 40));
            key = q.waiting_for_key(None);
            requests += usize::from(key);
            if n % 3_000 != 0 {
                let got = q.pop(Duration::ZERO).expect("continuous picture");
                let shown = u64::from_be_bytes(got[2..].try_into().unwrap()) / 40_000;
                assert!(shown == previous + 1 || got[1] & KEY_FRAME != 0);
                previous = shown;
                peak_ms = peak_ms.max((n - shown) * 40);
            }
        }
        eprintln!("25 fps, 1 hour, 30 missed reads: peak {peak_ms} ms, {requests} key requests");
        assert!(
            peak_ms <= 200,
            "oldest delivered picture lagged by {peak_ms} ms"
        );
        assert!((1..=6).contains(&requests));
    }

    /// A slow display may jump to a fresh key frame but never lose a delta
    /// while it waits. A burst on another display still arrives in full.
    #[test]
    fn long_session_slow_display_preserves_dependencies_and_other_streams() {
        let q = Queue::with_limits(PROD_KEEP_FRAMES, MAX_QUEUE_BYTES);
        let start = Instant::now();
        let frame = |stream, n, flags| vec![packet::STREAM_FRAME, stream, flags, n];
        q.push(frame(0, 0, KEY_FRAME));
        assert_eq!(q.pop(Duration::ZERO).unwrap(), frame(0, 0, KEY_FRAME));
        for n in 1..=8 {
            q.push_at(
                frame(0, n, 0),
                start + Duration::from_millis(40 * u64::from(n)),
            );
        }
        let burst = start + Duration::from_millis(321);
        for n in 0..PROD_KEEP_FRAMES as u8 {
            q.push_at(frame(1, n, if n == 0 { KEY_FRAME } else { 0 }), burst);
        }
        assert_eq!(q.waiting_for_key_streams(), [0]);
        assert_eq!(q.pop(Duration::ZERO).unwrap(), frame(0, 1, 0));
        q.push_at(frame(0, 9, KEY_FRAME), start + Duration::from_millis(360));
        assert!(q.waiting_for_key_streams().is_empty());
        for n in 0..PROD_KEEP_FRAMES as u8 {
            assert_eq!(
                q.pop(Duration::ZERO).unwrap(),
                frame(1, n, if n == 0 { KEY_FRAME } else { 0 })
            );
        }
        assert_eq!(q.pop(Duration::ZERO).unwrap(), frame(0, 9, KEY_FRAME));
        assert_eq!(q.queued_bytes(), 0);
    }

    /// A restart, duplicate time or distant timestamp on the host cannot age
    /// frames that reached the controller in a single burst.
    #[test]
    fn long_session_remote_pts_does_not_age_the_local_queue() {
        let q = Queue::with_limits(PROD_KEEP_FRAMES, MAX_QUEUE_BYTES);
        let now = Instant::now();
        q.push(vec![packet::VIDEO_START]);
        q.pop(Duration::ZERO).unwrap();
        let stamps = [1, 1, u32::MAX as u64 + 1, u64::MAX, 0, 10];
        for pts in stamps {
            let mut p = vec![packet::FRAME, if pts == 0 { KEY_FRAME } else { 0 }];
            p.extend_from_slice(&pts.to_be_bytes());
            q.push_at(p, now);
        }
        assert!(!q.waiting_for_key(None));
        for pts in stamps {
            assert_eq!(q.pop(Duration::ZERO).unwrap()[2..], pts.to_be_bytes());
        }
        assert_eq!(q.queued_bytes(), 0);
    }

    /// A missing frame or reordered chunks only invalidate their own display.
    /// The sibling stream advances without waiting for a recovery key.
    #[test]
    fn long_session_gaps_recover_per_display() {
        let q = Queue::with_limits(PROD_KEEP_FRAMES, MAX_QUEUE_BYTES);
        q.push(vec![packet::STATS]);
        q.pop(Duration::ZERO).unwrap();
        let mut rx = StreamReassemblers::default();
        let mut send = |id, n, flags, order: &[usize]| {
            let chunks = stream_chunks(id, n, flags, 0, &[n as u8; 9], STREAM_HEADER + 4);
            for &i in order {
                let chunk = &chunks[i];
                let frame = rx.push(chunk);
                if last_stream_chunk(chunk).is_some() {
                    q.push_frame(Some(id), frame.map(|(_, f)| f));
                }
            }
        };
        let full = &[0, 1, 2];
        send(0, 1, KEY_FRAME, full);
        send(1, 1, KEY_FRAME, full);
        send(0, 3, 0, full);
        assert_eq!(q.waiting_for_key_streams(), [0]);
        send(1, 2, 0, full);
        send(0, 4, KEY_FRAME, &[1, 0, 2]);
        send(0, 5, 0, full);
        assert_eq!(q.waiting_for_key_streams(), [0]);
        send(1, 3, 0, full);
        send(0, 6, KEY_FRAME, full);
        send(0, 7, 0, full);
        assert!(q.waiting_for_key_streams().is_empty());
        let got: Vec<_> = std::iter::from_fn(|| q.pop(Duration::ZERO).ok())
            .map(|p| (p[1], p[11]))
            .collect();
        assert_eq!(got, [(0, 1), (1, 1), (1, 2), (1, 3), (0, 6), (0, 7)]);
    }
}
