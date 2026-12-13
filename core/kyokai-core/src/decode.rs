//! The viewer's decoders, for the GUI's own copy of the core
//! (doc/en-us/architecture.md, "FFI"): encoded frames in, RGBA out. They
//! need no started core; each lives under a handle until closed.

use crate::convert::Sink;
use std::collections::HashMap;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};

/// One stream's decoder.
enum Decoder {
    /// The test pattern: frames are already RGBA.
    Raw { width: u32, height: u32 },
    /// libvpx or libaom, which give the picture in full.
    Soft(crate::soft::Decoder),
    /// Media Foundation's, which converts in place into the RGBA.
    #[cfg(windows)]
    Mf {
        dec: crate::mf::Decoder,
        width: u32,
        height: u32,
    },
    /// VideoToolbox's H.264 and HEVC.
    #[cfg(target_os = "macos")]
    Vt(crate::vt::Decoder),
    /// The system's FFmpeg's H.264 and HEVC (Linux).
    #[cfg(target_os = "linux")]
    Ff(crate::ff::Decoder),
    /// A NanoKVM's own pictures (Raw), each a JPEG.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    /// Each picture is decoded into its own buffer first.
    Jpeg(crate::kvm::JpegDecoder, Vec<u8>),
}

/// A decoder kept between calls, under its own lock: viewers decode side
/// by side, and the map's lock is held only to find one.
struct Kept(Mutex<Decoder>);

// SAFETY: the Media Foundation decoder is created in the multithreaded
// apartment, whose objects may be called from any of its threads; libvpx
// and libaom decoders, FFmpeg's contexts and VideoToolbox sessions keep no
// thread affinity; the GUI drives each decoder from one goroutine at a time
// (locked to an OS thread it initialized), and its own lock serializes
// every call into it.
unsafe impl Send for Kept {}
// SAFETY: as for Send: every use of the decoder goes through its lock.
unsafe impl Sync for Kept {}

static DECODERS: Mutex<Option<HashMap<u64, Arc<Kept>>>> = Mutex::new(None);
static NEXT: AtomicU64 = AtomicU64::new(1);

/// The decoder under a handle, out of the map (whose lock is let go).
fn find(id: u64) -> Option<Arc<Kept>> {
    DECODERS.lock().ok()?.as_ref()?.get(&id).cloned()
}

/// Opens a decoder for a stream (`media::VideoStart` JSON).
/// Returns: its handle, or why it cannot be opened.
/// Notes: `width` and `height` may be 0 for H.264/HEVC streams whose size
/// comes from in-band parameter sets (e.g. RDPGFX and Apple Screen Sharing).
pub fn open(start: &[u8]) -> Result<u64, String> {
    let s: crate::media::VideoStart =
        serde_json::from_slice(start).map_err(|e| format!("bad stream: {e}"))?;
    let dynamic_size = matches!(s.codec.as_str(), "h264" | "hevc");
    if s.width > 16384 || s.height > 16384 || (!dynamic_size && (s.width == 0 || s.height == 0)) {
        return Err("bad picture size".into());
    }
    let d = match s.codec.as_str() {
        "raw-rgba" => Decoder::Raw {
            width: s.width,
            height: s.height,
        },
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        crate::kvm::RAW => Decoder::Jpeg(crate::kvm::JpegDecoder, Vec::new()),
        name if crate::soft::Codec::from_name(name).is_some() => Decoder::Soft(
            crate::soft::Decoder::new(crate::soft::Codec::from_name(name).expect("checked"))?,
        ),
        #[cfg(windows)]
        name if crate::mf::Codec::from_name(name).is_some() => Decoder::Mf {
            dec: crate::mf::Decoder::new(
                crate::mf::Codec::from_name(name).expect("checked"),
                s.width,
                s.height,
            )?,
            width: s.width,
            height: s.height,
        },
        #[cfg(target_os = "macos")]
        name if crate::vt::Codec::from_name(name).is_some() => Decoder::Vt(
            crate::vt::Decoder::new(crate::vt::Codec::from_name(name).expect("checked")),
        ),
        #[cfg(target_os = "linux")]
        name @ ("h264" | "hevc") => Decoder::Ff(crate::ff::Decoder::new(name)?),
        other => return Err(format!("no decoder for {other}")),
    };
    let id = NEXT.fetch_add(1, Ordering::Relaxed);
    DECODERS
        .lock()
        .map_err(|_| "decoders poisoned")?
        .get_or_insert_with(HashMap::new)
        .insert(id, Arc::new(Kept(Mutex::new(d))));
    Ok(id)
}

/// Decodes one frame into `out` (as its `Want` says: RGBA at full or half
/// size, or not converted).
/// Returns: the picture's full size when one is ready, None while the
/// decoder waits for more input; an error also when the picture does not
/// fit (`out.short()`).
pub fn decode(id: u64, frame: &[u8], out: &mut Sink) -> Result<Option<(u32, u32)>, String> {
    let kept = find(id).ok_or("no such decoder")?;
    let mut d = kept.0.lock().map_err(|_| "decoder poisoned")?;
    match &mut *d {
        Decoder::Raw { width, height } => {
            let (w, h) = (*width as usize, *height as usize);
            if frame.len() != w * h * 4 {
                return Err("frame size does not match the stream".into());
            }
            out.rgba(frame, w, h)?;
            Ok(Some((*width, *height)))
        }
        Decoder::Soft(dec) => dec.decode(frame, out),
        #[cfg(windows)]
        Decoder::Mf { dec, width, height } => dec.decode(frame, *width, *height, out),
        #[cfg(target_os = "macos")]
        Decoder::Vt(dec) => dec.decode(frame, out),
        #[cfg(target_os = "linux")]
        Decoder::Ff(dec) => dec.decode(frame, out),
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        Decoder::Jpeg(dec, rgba) => {
            let Some((w, h)) = dec.decode(frame, rgba)? else {
                return Ok(None);
            };
            out.rgba(rgba, w as usize, h as usize)?;
            Ok(Some((w, h)))
        }
    }
}

/// Which decoder a handle is, by name (`videotoolbox`, `media-foundation`,
/// `ffmpeg`, `libvpx`, `libaom`, `jpeg`; empty for the test pattern), and whether it decodes
/// in hardware, as it reports.
/// Returns: None for an unknown handle.
pub fn info(id: u64) -> Option<(&'static str, bool)> {
    let kept = find(id)?;
    let d = kept.0.lock().ok()?;
    Some(match &*d {
        Decoder::Raw { .. } => ("", false),
        Decoder::Soft(dec) => (dec.library(), false),
        #[cfg(windows)]
        Decoder::Mf { dec, .. } => ("media-foundation", dec.hardware()),
        #[cfg(target_os = "macos")]
        Decoder::Vt(dec) => ("videotoolbox", dec.hardware()),
        #[cfg(target_os = "linux")]
        Decoder::Ff(_) => ("ffmpeg", false),
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        Decoder::Jpeg(..) => ("jpeg", false),
    })
}

/// One sound stream's decoder (Opus or Apple Screen Sharing AAC-ELD).
enum SoundDecoder {
    Opus(crate::opus::Decoder),
    AacEld(Box<crate::aac_eld::Decoder>),
}

impl SoundDecoder {
    fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
        match self {
            SoundDecoder::Opus(d) => d.decode(packet, pcm),
            SoundDecoder::AacEld(d) => d.decode(packet, pcm),
        }
    }
}

/// The viewer's sound decoders (Opus / AAC-ELD), each under its own lock so
/// concurrent remote desktop streams never block each other.
static SOUNDS: Mutex<Option<HashMap<u64, Arc<Mutex<SoundDecoder>>>>> = Mutex::new(None);

/// Opens a decoder of the host's sound (Opus, 48 kHz stereo).
/// Returns: its handle, or why libopus refused it.
pub fn audio_open() -> Result<u64, String> {
    audio_open_codec("opus")
}

/// Opens a 48 kHz stereo sound decoder for `codec` (`"opus"` or `"aac-eld"`).
/// Returns: its handle, or why the codec is unavailable.
pub fn audio_open_codec(codec: &str) -> Result<u64, String> {
    let d = match codec {
        "opus" => SoundDecoder::Opus(crate::opus::Decoder::new()?),
        "aac-eld" => SoundDecoder::AacEld(Box::new(crate::aac_eld::Decoder::new()?)),
        other => return Err(format!("no audio decoder for {other}")),
    };
    let id = NEXT.fetch_add(1, Ordering::Relaxed);
    SOUNDS
        .lock()
        .map_err(|_| "decoders poisoned")?
        .get_or_insert_with(HashMap::new)
        .insert(id, Arc::new(Mutex::new(d)));
    Ok(id)
}

/// Decodes one audio packet into `pcm` (interleaved stereo at 48 kHz).
/// Returns: the frames decoded.
pub fn audio_decode(id: u64, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
    let dec = SOUNDS
        .lock()
        .map_err(|_| "decoders poisoned")?
        .as_ref()
        .and_then(|m| m.get(&id))
        .cloned()
        .ok_or("no such decoder")?;
    let mut guard = dec.lock().map_err(|_| "audio decoder poisoned")?;
    guard.decode(packet, pcm)
}

/// Closes a sound decoder.
pub fn audio_close(id: u64) {
    if let Ok(mut all) = SOUNDS.lock()
        && let Some(m) = all.as_mut()
    {
        m.remove(&id);
    }
}

/// Reports whether this platform can decode `codec` (`"h264"`, `"hevc"`,
/// `"vp9"`, `"av1"`, `"raw-rgba"`, `"opus"`, `"aac-eld"`).
/// Notes: probes each codec at most once per process and caches the result.
pub fn available(codec: &str) -> bool {
    static CACHE: Mutex<Option<HashMap<String, bool>>> = Mutex::new(None);
    if let Ok(guard) = CACHE.lock()
        && let Some(map) = guard.as_ref()
        && let Some(&ok) = map.get(codec)
    {
        return ok;
    }
    let ok = match codec {
        "raw-rgba" => true,
        "opus" => crate::opus::Decoder::new().is_ok(),
        "aac-eld" => crate::aac_eld::available(),
        name if crate::soft::Codec::from_name(name).is_some() => true,
        #[cfg(windows)]
        name if crate::mf::Codec::from_name(name).is_some() => {
            let c = crate::mf::Codec::from_name(name).expect("checked");
            crate::mf::decodable().contains(&c)
        }
        #[cfg(target_os = "macos")]
        name if crate::vt::Codec::from_name(name).is_some() => true,
        #[cfg(target_os = "linux")]
        name @ ("h264" | "hevc") => crate::ff::Decoder::new(name).is_ok(),
        _ => false,
    };
    if let Ok(mut guard) = CACHE.lock() {
        guard
            .get_or_insert_with(HashMap::new)
            .insert(codec.to_owned(), ok);
    }
    ok
}

/// Closes a decoder.
pub fn close(id: u64) {
    if let Ok(mut all) = DECODERS.lock()
        && let Some(m) = all.as_mut()
    {
        m.remove(&id);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::convert::Want;

    #[test]
    fn raw_frames_pass_through_and_handles_close() {
        let id = open(br#"{"codec":"raw-rgba","width":2,"height":1}"#).unwrap();
        let mut rgba = Vec::new();
        assert_eq!(
            decode(id, &[1, 2, 3, 4, 5, 6, 7, 8], &mut Sink::vec(&mut rgba)).unwrap(),
            Some((2, 1))
        );
        assert_eq!(rgba, [1, 2, 3, 4, 5, 6, 7, 8]);
        // At half size, the 2×1 picture is one pixel, the average.
        let mut half = [0; 4];
        let mut sink = Sink::new(Want::Half, &mut half);
        assert_eq!(
            decode(id, &[1, 2, 3, 4, 5, 6, 7, 8], &mut sink).unwrap(),
            Some((2, 1))
        );
        assert_eq!(half, [3, 4, 5, 6]);
        // A buffer too small says so.
        let mut small = [0; 4];
        let mut sink = Sink::new(Want::Full, &mut small);
        assert!(decode(id, &[1, 2, 3, 4, 5, 6, 7, 8], &mut sink).is_err() && sink.short());
        assert!(decode(id, &[1, 2, 3], &mut Sink::vec(&mut rgba)).is_err());
        close(id);
        assert!(decode(id, &[0; 8], &mut Sink::vec(&mut rgba)).is_err());
        assert!(open(br#"{"codec":"av9","width":2,"height":1}"#).is_err());
    }

    /// Regression: one lock over every decoder made each viewer wait for
    /// the others' decoding. A decoder held (decoding) leaves the rest free.
    #[test]
    fn a_busy_decoder_leaves_the_others_free() {
        let start = br#"{"codec":"raw-rgba","width":1,"height":1}"#;
        let (busy, free) = (open(start).unwrap(), open(start).unwrap());
        let held = find(busy).unwrap();
        let _decoding = held.0.lock().unwrap();
        let mut rgba = Vec::new();
        assert_eq!(
            decode(free, &[9, 8, 7, 6], &mut Sink::vec(&mut rgba)).unwrap(),
            Some((1, 1))
        );
        assert_eq!(info(free), Some(("", false)));
        close(free);
        close(busy);
    }

    #[test]
    fn software_streams_open_on_every_platform() {
        for (codec, library) in [("vp9-sw", "libvpx"), ("av1", "libaom"), ("vp8", "libvpx")] {
            let start = format!(r#"{{"codec":"{codec}","width":320,"height":192,"i444":true}}"#);
            let id = open(start.as_bytes()).unwrap_or_else(|e| panic!("{codec}: {e}"));
            // Software decoders say so, by library.
            assert_eq!(info(id), Some((library, false)), "{codec}");
            close(id);
            assert_eq!(info(id), None);
        }
    }

    #[test]
    fn rgba_decoders_support_full_half_skip_and_refuse_nv12() {
        let id = open(br#"{"codec":"raw-rgba","width":4,"height":2}"#).unwrap();
        let raw = vec![0x80u8; 4 * 2 * 4];
        let mut full = vec![0u8; 4 * 2 * 4];
        assert_eq!(
            decode(id, &raw, &mut Sink::new(Want::Full, &mut full)).unwrap(),
            Some((4, 2))
        );
        let mut half = vec![0u8; 2 * 4];
        assert_eq!(
            decode(id, &raw, &mut Sink::new(Want::Half, &mut half)).unwrap(),
            Some((4, 2))
        );
        let mut dummy = [0u8; 1];
        assert_eq!(
            decode(id, &raw, &mut Sink::new(Want::Skip, &mut dummy)).unwrap(),
            Some((4, 2))
        );
        let mut nv12 = vec![0u8; 4 * 2 * 3 / 2];
        assert!(decode(id, &raw, &mut Sink::new(Want::Nv12, &mut nv12)).is_err());
        close(id);
    }

    #[test]
    fn yuv_decoder_supports_nv12_full_half_and_skip() {
        let mut enc =
            crate::soft::Encoder::new(crate::soft::Codec::Vp9, 64, 36, 30, 500_000, false).unwrap();
        let bgra = vec![0x60u8; 64 * 36 * 4];
        enc.picture(&bgra, 64, 36, 64 * 4);
        let units = enc.encode(true, std::time::Duration::ZERO).unwrap();
        let frame = &units[0].0;
        let id = open(br#"{"codec":"vp9-sw","width":64,"height":36}"#).unwrap();
        let mut nv12 = vec![0u8; 64 * 36 * 3 / 2];
        assert_eq!(
            decode(id, frame, &mut Sink::new(Want::Nv12, &mut nv12)).unwrap(),
            Some((64, 36))
        );
        let mut full = vec![0u8; 64 * 36 * 4];
        assert_eq!(
            decode(id, frame, &mut Sink::new(Want::Full, &mut full)).unwrap(),
            Some((64, 36))
        );
        let mut half = vec![0u8; 32 * 18 * 4];
        assert_eq!(
            decode(id, frame, &mut Sink::new(Want::Half, &mut half)).unwrap(),
            Some((64, 36))
        );
        let mut dummy = [0u8; 1];
        assert_eq!(
            decode(id, frame, &mut Sink::new(Want::Skip, &mut dummy)).unwrap(),
            Some((64, 36))
        );
        close(id);
    }
}
