//! AAC-ELD (48 kHz stereo, 480 frames per packet) decoding for Apple High
//! Performance Screen Sharing system audio (`internal/rfb/media/audio.go`).
//!
//! Platform backends:
//! - macOS: AudioToolbox (`AudioConverter` with `kAudioFormatMPEG4AAC_ELD`).
//! - Linux: system FFmpeg (`libavcodec` `AV_CODEC_ID_AAC_LATM`), falling back
//!   to the built-in pure-Rust `aac_eld_sw` decoder when `libavcodec` is absent.
//! - Windows & Android: built-in pure-Rust `aac_eld_sw` decoder (`AOT 39`,
//!   48 kHz stereo, 480-sample frames).

/// Sample rate of Apple Screen Sharing system audio, in Hz.
#[cfg(target_os = "macos")]
pub const RATE: u32 = 48_000;
/// Stereo channel count.
#[cfg(target_os = "macos")]
pub const CHANNELS: u32 = 2;
/// Samples per channel per AAC-ELD access unit (10 ms at 48 kHz).
#[cfg(target_os = "macos")]
pub const FRAMES_PER_PACKET: usize = 480;

/// ISO/IEC 14496-3 AudioSpecificConfig for 48 kHz stereo 480-sample AAC-ELD
/// (`AOT = 39`, `sfi = 3`, `ch = 2`, `frameLengthFlag = 1`, no SBR/resilience).
#[cfg(any(target_os = "macos", target_os = "linux", test))]
pub const AUDIO_SPECIFIC_CONFIG: [u8; 4] = [0xf8, 0xe6, 0x50, 0x00];

/// Builds the ISO/IEC 14496-3 LOAS/LATM `AudioSyncStream` carrying one raw
/// AAC-ELD access unit alongside `AUDIO_SPECIFIC_CONFIG` in-band.
/// Inputs: `payload` — raw AAC-ELD access unit bytes; `out` — reused buffer.
#[cfg(any(target_os = "linux", test))]
pub(crate) fn wrap_loas_latm(payload: &[u8], out: &mut Vec<u8>) {
    // Bit writer for AudioMuxElement(muxConfigPresent = 1).
    struct Bits {
        buf: Vec<u8>,
        cur: u8,
        used: u8,
    }
    impl Bits {
        fn push(&mut self, val: u32, n: u8) {
            for i in (0..n).rev() {
                self.cur = (self.cur << 1) | (((val >> i) & 1) as u8);
                self.used += 1;
                if self.used == 8 {
                    self.buf.push(self.cur);
                    self.cur = 0;
                    self.used = 0;
                }
            }
        }
        fn finish(mut self) -> Vec<u8> {
            if self.used > 0 {
                self.buf.push(self.cur << (8 - self.used));
            }
            self.buf
        }
    }

    let mut b = Bits {
        buf: Vec::with_capacity(payload.len() + 16),
        cur: 0,
        used: 0,
    };
    // useSameStreamMux = 0 -> StreamMuxConfig follows.
    b.push(0, 1);
    // audioMuxVersion = 0, allStreamsSameTimeFraming = 1.
    b.push(0, 1);
    b.push(1, 1);
    // numSubFrames = 0 (6b), numProgram = 0 (4b), numLayer = 0 (3b).
    b.push(0, 6);
    b.push(0, 4);
    b.push(0, 3);
    // AudioSpecificConfig (32 bits: 0xf8, 0xe6, 0x50, 0x00).
    for &byte in &AUDIO_SPECIFIC_CONFIG {
        b.push(u32::from(byte), 8);
    }
    // frameLengthType = 0 (3b), latmBufferFullness = 0xff (8b),
    // otherDataPresent = 0 (1b), crcCheckPresent = 0 (1b).
    b.push(0, 3);
    b.push(0xff, 8);
    b.push(0, 1);
    b.push(0, 1);
    // PayloadLengthInfo: 0xff chunks + remainder.
    let mut rem = payload.len();
    while rem >= 255 {
        b.push(0xff, 8);
        rem -= 255;
    }
    b.push(rem as u32, 8);
    // PayloadMux: raw AAC-ELD access unit.
    for &byte in payload {
        b.push(u32::from(byte), 8);
    }
    let mux = b.finish();
    let mux_len = mux.len();
    out.clear();
    out.reserve(3 + mux_len);
    // LOAS AudioSyncStream 11-bit syncword 0x2b7 + 13-bit mux length.
    out.push(0x56);
    out.push(0xe0 | (((mux_len >> 8) & 0x1f) as u8));
    out.push((mux_len & 0xff) as u8);
    out.extend_from_slice(&mux);
}

/// Reports whether this machine can decode AAC-ELD (`"aac-eld"`).
pub fn available() -> bool {
    static AVAIL: std::sync::OnceLock<bool> = std::sync::OnceLock::new();
    *AVAIL.get_or_init(|| Decoder::new().is_ok())
}

// ---------------------------------------------------------------------------
// macOS: AudioToolbox AudioConverter
// ---------------------------------------------------------------------------
#[cfg(target_os = "macos")]
mod imp {
    use super::{AUDIO_SPECIFIC_CONFIG, CHANNELS, FRAMES_PER_PACKET, RATE};
    use std::ffi::c_void;
    use std::ptr::NonNull;

    const FORMAT_AAC_ELD: u32 = 0x6161_6365; // 'aace'
    const FORMAT_LPCM: u32 = 0x6c70_636d; // 'lpcm'
    const FLAG_IS_FLOAT: u32 = 1 << 0;
    const FLAG_IS_PACKED: u32 = 1 << 3;
    const PROP_DECOMPRESSION_MAGIC_COOKIE: u32 = 0x646d_6763; // 'dmgc'

    #[repr(C)]
    #[derive(Clone, Copy)]
    struct AudioStreamBasicDescription {
        sample_rate: f64,
        format_id: u32,
        format_flags: u32,
        bytes_per_packet: u32,
        frames_per_packet: u32,
        bytes_per_frame: u32,
        channels_per_frame: u32,
        bits_per_channel: u32,
        reserved: u32,
    }

    #[repr(C)]
    #[derive(Clone, Copy)]
    struct AudioStreamPacketDescription {
        start_offset: i64,
        variable_frames_in_packet: u32,
        data_byte_size: u32,
    }

    #[repr(C)]
    struct AudioBuffer {
        number_channels: u32,
        data_byte_size: u32,
        data: *mut c_void,
    }

    #[repr(C)]
    struct AudioBufferList {
        number_buffers: u32,
        buffers: [AudioBuffer; 1],
    }

    type InputDataProc = unsafe extern "C" fn(
        converter: *mut c_void,
        io_number_data_packets: *mut u32,
        io_data: *mut AudioBufferList,
        out_data_packet_description: *mut *mut AudioStreamPacketDescription,
        in_user_data: *mut c_void,
    ) -> i32;

    #[link(name = "AudioToolbox", kind = "framework")]
    unsafe extern "C" {
        fn AudioConverterNew(
            in_source_format: *const AudioStreamBasicDescription,
            in_destination_format: *const AudioStreamBasicDescription,
            out_audio_converter: *mut *mut c_void,
        ) -> i32;
        fn AudioConverterSetProperty(
            in_audio_converter: *mut c_void,
            in_property_id: u32,
            in_property_data_size: u32,
            in_property_data: *const c_void,
        ) -> i32;
        fn AudioConverterFillComplexBuffer(
            in_audio_converter: *mut c_void,
            in_input_data_proc: InputDataProc,
            in_input_data_proc_user_data: *mut c_void,
            io_output_data_packet_size: *mut u32,
            out_output_data: *mut AudioBufferList,
            out_packet_description: *mut AudioStreamPacketDescription,
        ) -> i32;
        fn AudioConverterDispose(in_audio_converter: *mut c_void) -> i32;
    }

    /// Builds the ESDS decompression magic cookie for `AUDIO_SPECIFIC_CONFIG`.
    fn magic_cookie() -> Vec<u8> {
        let mut decoder_specific = Vec::with_capacity(2 + AUDIO_SPECIFIC_CONFIG.len());
        decoder_specific.push(0x05);
        decoder_specific.push(AUDIO_SPECIFIC_CONFIG.len() as u8);
        decoder_specific.extend_from_slice(&AUDIO_SPECIFIC_CONFIG);

        let mut decoder_config = vec![
            0x04,
            (13 + decoder_specific.len()) as u8,
            0x40,
            0x15,
            0x00,
            0x18,
            0x00,
            0,
            0,
            0,
            0,
            0,
            0,
            0,
            0,
        ];
        decoder_config.extend_from_slice(&decoder_specific);

        let mut cookie = vec![0x03, (3 + decoder_config.len()) as u8, 0x00, 0x01, 0x00];
        cookie.extend_from_slice(&decoder_config);
        cookie
    }

    struct FeedState<'a> {
        packet: &'a [u8],
        consumed: bool,
        desc: AudioStreamPacketDescription,
    }

    const NEED_MORE_INPUT: i32 = -1;

    unsafe extern "C" fn feed_packet(
        _converter: *mut c_void,
        io_number_data_packets: *mut u32,
        io_data: *mut AudioBufferList,
        out_data_packet_description: *mut *mut AudioStreamPacketDescription,
        in_user_data: *mut c_void,
    ) -> i32 {
        // SAFETY: `in_user_data` points to the stack-pinned `FeedState` in
        // `decode` for the synchronous duration of `AudioConverterFillComplexBuffer`.
        let state = unsafe { &mut *in_user_data.cast::<FeedState<'_>>() };
        // SAFETY: AudioToolbox provides valid non-null pointers for
        // `io_number_data_packets` and `io_data`.
        unsafe {
            if state.consumed || state.packet.is_empty() {
                *io_number_data_packets = 0;
                (*io_data).buffers[0].data_byte_size = 0;
                (*io_data).buffers[0].data = std::ptr::null_mut();
                // Return a non-zero sentinel status rather than `noErr` (0):
                // CoreAudio treats `noErr` + 0 packets as end-of-stream (EOF),
                // draining the AAC-ELD overlap-add decoder.
                return NEED_MORE_INPUT;
            }
            state.consumed = true;
            *io_number_data_packets = 1;
            (*io_data).number_buffers = 1;
            (*io_data).buffers[0].number_channels = CHANNELS;
            (*io_data).buffers[0].data_byte_size = state.packet.len() as u32;
            (*io_data).buffers[0].data = state.packet.as_ptr().cast_mut().cast();
            if !out_data_packet_description.is_null() {
                state.desc = AudioStreamPacketDescription {
                    start_offset: 0,
                    variable_frames_in_packet: 0,
                    data_byte_size: state.packet.len() as u32,
                };
                *out_data_packet_description = &mut state.desc;
            }
        }
        0
    }

    /// AudioToolbox AAC-ELD decoder (48 kHz stereo float32).
    pub struct Decoder(NonNull<c_void>);

    // SAFETY: AudioConverterRef has no thread affinity when serialized by `&mut self`.
    unsafe impl Send for Decoder {}

    impl Decoder {
        /// Opens an AudioToolbox AAC-ELD converter.
        pub fn new() -> Result<Self, String> {
            let input = AudioStreamBasicDescription {
                sample_rate: f64::from(RATE),
                format_id: FORMAT_AAC_ELD,
                format_flags: 0,
                bytes_per_packet: 0,
                frames_per_packet: FRAMES_PER_PACKET as u32,
                bytes_per_frame: 0,
                channels_per_frame: CHANNELS,
                bits_per_channel: 0,
                reserved: 0,
            };
            let output = AudioStreamBasicDescription {
                sample_rate: f64::from(RATE),
                format_id: FORMAT_LPCM,
                format_flags: FLAG_IS_FLOAT | FLAG_IS_PACKED,
                bytes_per_packet: CHANNELS * 4,
                frames_per_packet: 1,
                bytes_per_frame: CHANNELS * 4,
                channels_per_frame: CHANNELS,
                bits_per_channel: 32,
                reserved: 0,
            };
            let mut conv: *mut c_void = std::ptr::null_mut();
            // SAFETY: valid descriptors and out-pointer.
            let status = unsafe { AudioConverterNew(&input, &output, &mut conv) };
            let conv = NonNull::new(conv)
                .filter(|_| status == 0)
                .ok_or_else(|| format!("AudioConverterNew(aac-eld): {status}"))?;
            let cookie = magic_cookie();
            // SAFETY: `conv` is valid and `cookie` is readable for `cookie.len()` bytes.
            let status = unsafe {
                AudioConverterSetProperty(
                    conv.as_ptr(),
                    PROP_DECOMPRESSION_MAGIC_COOKIE,
                    cookie.len() as u32,
                    cookie.as_ptr().cast(),
                )
            };
            if status != 0 {
                // SAFETY: `conv` was created by AudioConverterNew.
                unsafe { AudioConverterDispose(conv.as_ptr()) };
                return Err(format!("AudioConverterSetProperty(cookie): {status}"));
            }
            Ok(Self(conv))
        }

        /// Decodes one raw AAC-ELD access unit into interleaved 48 kHz stereo `f32`.
        /// Returns: frames decoded (`pcm.len() == frames * 2`).
        pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            if packet.is_empty() {
                pcm.clear();
                return Ok(0);
            }
            pcm.resize(FRAMES_PER_PACKET * CHANNELS as usize, 0.0);
            let mut out_packets = FRAMES_PER_PACKET as u32;
            let mut abl = AudioBufferList {
                number_buffers: 1,
                buffers: [AudioBuffer {
                    number_channels: CHANNELS,
                    data_byte_size: (pcm.len() * std::mem::size_of::<f32>()) as u32,
                    data: pcm.as_mut_ptr().cast(),
                }],
            };
            let mut state = FeedState {
                packet,
                consumed: false,
                desc: AudioStreamPacketDescription {
                    start_offset: 0,
                    variable_frames_in_packet: 0,
                    data_byte_size: 0,
                },
            };
            // SAFETY: `self.0`, `state`, and `abl` remain valid for the
            // synchronous call to `AudioConverterFillComplexBuffer`.
            let status = unsafe {
                AudioConverterFillComplexBuffer(
                    self.0.as_ptr(),
                    feed_packet,
                    std::ptr::from_mut(&mut state).cast(),
                    &mut out_packets,
                    &mut abl,
                    std::ptr::null_mut(),
                )
            };
            if status != 0 && status != NEED_MORE_INPUT && out_packets == 0 {
                pcm.clear();
                return Err(format!("AudioConverterFillComplexBuffer: {status}"));
            }
            let frames = out_packets as usize;
            pcm.truncate(frames * CHANNELS as usize);
            Ok(frames)
        }
    }

    impl Drop for Decoder {
        fn drop(&mut self) {
            // SAFETY: `self.0` was created by AudioConverterNew.
            unsafe { AudioConverterDispose(self.0.as_ptr()) };
        }
    }
}

// ---------------------------------------------------------------------------
// Linux: system FFmpeg (libavcodec) via LOAS/LATM, with pure-Rust fallback
// ---------------------------------------------------------------------------
#[cfg(target_os = "linux")]
mod imp {
    /// Linux AAC-ELD decoder: prefers system `libavcodec` (`ff::AacEldDecoder`),
    /// falling back to the built-in pure-Rust `aac_eld_sw::Decoder`.
    pub enum Decoder {
        Ffmpeg(crate::ff::AacEldDecoder),
        Software(Box<crate::aac_eld_sw::Decoder>),
    }

    impl Decoder {
        /// Opens a Linux AAC-ELD decoder (FFmpeg if available, otherwise pure-Rust).
        pub fn new() -> Result<Self, String> {
            match crate::ff::AacEldDecoder::new() {
                Ok(d) => Ok(Self::Ffmpeg(d)),
                Err(_) => Ok(Self::Software(Box::new(crate::aac_eld_sw::Decoder::new()?))),
            }
        }

        /// Decodes one raw AAC-ELD access unit into interleaved 48 kHz stereo `f32`.
        pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            match self {
                Self::Ffmpeg(d) => d.decode(packet, pcm),
                Self::Software(d) => d.decode(packet, pcm),
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Windows, Android, and other platforms: built-in pure-Rust AAC-ELD decoder
// ---------------------------------------------------------------------------
#[cfg(not(any(target_os = "macos", target_os = "linux")))]
mod imp {
    /// Software AAC-ELD decoder (`AOT 39`, 48 kHz stereo, 480-sample frames).
    pub struct Decoder(crate::aac_eld_sw::Decoder);

    impl Decoder {
        /// Creates a new pure-Rust AAC-ELD software decoder.
        pub fn new() -> Result<Self, String> {
            Ok(Self(crate::aac_eld_sw::Decoder::new()?))
        }

        /// Decodes one raw AAC-ELD access unit into interleaved 48 kHz stereo `f32`.
        pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            self.0.decode(packet, pcm)
        }
    }
}

pub use imp::Decoder;

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn loas_latm_wraps_audio_specific_config_and_payload() {
        let mut out = Vec::new();
        wrap_loas_latm(&[0xaa, 0xbb, 0xcc], &mut out);
        // 11-bit LOAS syncword 0x2b7 -> 0x56 0xe0..
        assert_eq!(out[0], 0x56);
        assert_eq!(out[1] & 0xe0, 0xe0);
        let mux_len = (usize::from(out[1] & 0x1f) << 8) | usize::from(out[2]);
        assert_eq!(out.len(), 3 + mux_len);
    }

    #[test]
    fn probe_available_does_not_panic() {
        let _ = available();
    }
}
