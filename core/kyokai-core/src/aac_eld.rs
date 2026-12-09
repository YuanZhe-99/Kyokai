//! AAC-ELD (48 kHz stereo, 480 frames per packet) decoding for Apple High
//! Performance Screen Sharing system audio (`internal/rfb/media/audio.go`).
//!
//! Platform backends:
//! - macOS: AudioToolbox (`AudioConverter` with `kAudioFormatMPEG4AAC_ELD`).
//! - Linux: system FFmpeg (`libavcodec` `AV_CODEC_ID_AAC_LATM`, carrying the
//!   4-byte `AudioSpecificConfig` in-band via LOAS/LATM framing).
//! - Windows: Media Foundation (`MFAudioFormat_AAC` -> `MFAudioFormat_Float`)
//!   when an installed transform accepts AAC-ELD (`AOT 39`); otherwise
//!   `available()` returns `false` without affecting video.

/// Sample rate of Apple Screen Sharing system audio, in Hz.
#[cfg(any(target_os = "macos", windows))]
pub const RATE: u32 = 48_000;
/// Stereo channel count.
#[cfg(any(target_os = "macos", windows))]
pub const CHANNELS: u32 = 2;
/// Samples per channel per AAC-ELD access unit (10 ms at 48 kHz).
#[cfg(target_os = "macos")]
pub const FRAMES_PER_PACKET: usize = 480;

/// ISO/IEC 14496-3 AudioSpecificConfig for 48 kHz stereo 480-sample AAC-ELD
/// (`AOT = 39`, `sfi = 3`, `ch = 2`, `frameLengthFlag = 1`, no SBR/resilience).
#[cfg(any(target_os = "macos", target_os = "linux", windows, test))]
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

    unsafe extern "C" fn feed_packet(
        _converter: *mut c_void,
        io_number_data_packets: *mut u32,
        io_data: *mut AudioBufferList,
        out_data_packet_description: *mut *mut AudioStreamPacketDescription,
        in_user_data: *mut c_void,
    ) -> i32 {
        // SAFETY: `in_user_data` points to the stack-pinned `FeedState` in
        // `decode` for the synchronous duration of `AudioConverterFillComplexBuffer`.
        let state = unsafe { &mut *(in_user_data as *mut FeedState<'_>) };
        // SAFETY: AudioToolbox provides valid non-null pointers for
        // `io_number_data_packets` and `io_data`.
        unsafe {
            if state.consumed || state.packet.is_empty() {
                *io_number_data_packets = 0;
                (*io_data).buffers[0].data_byte_size = 0;
                (*io_data).buffers[0].data = std::ptr::null_mut();
                return 0;
            }
            state.consumed = true;
            *io_number_data_packets = 1;
            (*io_data).number_buffers = 1;
            (*io_data).buffers[0].number_channels = CHANNELS;
            (*io_data).buffers[0].data_byte_size = state.packet.len() as u32;
            (*io_data).buffers[0].data = state.packet.as_ptr() as *mut c_void;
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
                    (&mut state as *mut FeedState<'_>).cast(),
                    &mut out_packets,
                    &mut abl,
                    std::ptr::null_mut(),
                )
            };
            if status != 0 && out_packets == 0 {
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
// Linux: system FFmpeg (libavcodec) via LOAS/LATM
// ---------------------------------------------------------------------------
#[cfg(target_os = "linux")]
mod imp {
    /// Linux AAC-ELD decoder backed by system `libavcodec` (`ff::AacEldDecoder`).
    pub struct Decoder(crate::ff::AacEldDecoder);

    impl Decoder {
        /// Opens a Linux FFmpeg AAC-ELD decoder.
        pub fn new() -> Result<Self, String> {
            Ok(Self(crate::ff::AacEldDecoder::new()?))
        }

        /// Decodes one raw AAC-ELD access unit into interleaved 48 kHz stereo `f32`.
        pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            self.0.decode(packet, pcm)
        }
    }
}

// ---------------------------------------------------------------------------
// Windows: Media Foundation AAC decoder probe (only active if an MFT accepts ELD)
// ---------------------------------------------------------------------------
#[cfg(windows)]
mod imp {
    use super::{AUDIO_SPECIFIC_CONFIG, CHANNELS, RATE};
    use std::mem::ManuallyDrop;
    use windows::Win32::Media::MediaFoundation::*;
    use windows::Win32::System::Com::CoTaskMemFree;

    /// Windows Media Foundation AAC-ELD decoder when an installed MFT accepts
    /// `AUDIO_SPECIFIC_CONFIG` (`AOT 39`).
    pub struct Decoder {
        mft: IMFTransform,
        out_buf_size: u32,
        need_sample: bool,
    }

    // SAFETY: Media Foundation objects created in COINIT_MULTITHREADED may be
    // called across threads when serialized by `&mut self`.
    unsafe impl Send for Decoder {}

    impl Decoder {
        /// Probes Media Foundation audio decoders for an AAC-ELD transform.
        pub fn new() -> Result<Self, String> {
            crate::mf::startup()?;
            let input_reg = MFT_REGISTER_TYPE_INFO {
                guidMajorType: MFMediaType_Audio,
                guidSubtype: MFAudioFormat_AAC,
            };
            let output_reg = MFT_REGISTER_TYPE_INFO {
                guidMajorType: MFMediaType_Audio,
                guidSubtype: MFAudioFormat_Float,
            };
            let mut list: *mut Option<IMFActivate> = std::ptr::null_mut();
            let mut count = 0u32;
            // SAFETY: MFTEnumEx allocates `list` of `count` activates; freed below.
            unsafe {
                MFTEnumEx(
                    MFT_CATEGORY_AUDIO_DECODER,
                    MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_LOCALMFT | MFT_ENUM_FLAG_SORTANDFILTER,
                    Some(&input_reg),
                    Some(&output_reg),
                    &mut list,
                    &mut count,
                )
                .map_err(|e| format!("MFTEnumEx(aac-eld): {e}"))?;
            }
            let mut activates = Vec::with_capacity(count as usize);
            if !list.is_null() {
                // SAFETY: `list` holds `count` elements from MFTEnumEx.
                unsafe {
                    for i in 0..count as usize {
                        if let Some(a) = (*list.add(i)).take() {
                            activates.push(a);
                        }
                    }
                    CoTaskMemFree(Some(list.cast()));
                }
            }
            for act in activates {
                // SAFETY: activating a Media Foundation audio transform.
                let Ok(mft) = (unsafe { act.ActivateObject::<IMFTransform>() }) else {
                    continue;
                };
                if let Ok(dec) = Self::configure(mft) {
                    return Ok(dec);
                }
            }
            Err("no Media Foundation AAC-ELD decoder available".into())
        }

        fn configure(mft: IMFTransform) -> Result<Self, String> {
            // SAFETY: configuring IMFMediaType attributes and probing SetInputType/SetOutputType.
            unsafe {
                let in_type = MFCreateMediaType().map_err(|e| e.to_string())?;
                in_type
                    .SetGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Audio)
                    .map_err(|e| e.to_string())?;
                in_type
                    .SetGUID(&MF_MT_SUBTYPE, &MFAudioFormat_AAC)
                    .map_err(|e| e.to_string())?;
                in_type
                    .SetUINT32(&MF_MT_AAC_PAYLOAD_TYPE, 0)
                    .map_err(|e| e.to_string())?;
                in_type
                    .SetUINT32(&MF_MT_AUDIO_NUM_CHANNELS, CHANNELS)
                    .map_err(|e| e.to_string())?;
                in_type
                    .SetUINT32(&MF_MT_AUDIO_SAMPLES_PER_SECOND, RATE)
                    .map_err(|e| e.to_string())?;
                in_type
                    .SetUINT32(&MF_MT_AUDIO_BITS_PER_SAMPLE, 16)
                    .map_err(|e| e.to_string())?;
                // HEAACWAVEINFO 12-byte header + AudioSpecificConfig (AOT 39).
                let mut user_data = vec![0u8; 12 + AUDIO_SPECIFIC_CONFIG.len()];
                user_data[2] = 0xfe; // wAudioProfileLevelIndication unspecified
                user_data[12..].copy_from_slice(&AUDIO_SPECIFIC_CONFIG);
                in_type
                    .SetBlob(&MF_MT_USER_DATA, &user_data)
                    .map_err(|e| e.to_string())?;
                mft.SetInputType(0, &in_type, 0)
                    .map_err(|e| format!("SetInputType(aac-eld): {e}"))?;

                let out_type = MFCreateMediaType().map_err(|e| e.to_string())?;
                out_type
                    .SetGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Audio)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetGUID(&MF_MT_SUBTYPE, &MFAudioFormat_Float)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetUINT32(&MF_MT_AUDIO_NUM_CHANNELS, CHANNELS)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetUINT32(&MF_MT_AUDIO_SAMPLES_PER_SECOND, RATE)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetUINT32(&MF_MT_AUDIO_BITS_PER_SAMPLE, 32)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetUINT32(&MF_MT_AUDIO_BLOCK_ALIGNMENT, CHANNELS * 4)
                    .map_err(|e| e.to_string())?;
                out_type
                    .SetUINT32(&MF_MT_AUDIO_AVG_BYTES_PER_SECOND, RATE * CHANNELS * 4)
                    .map_err(|e| e.to_string())?;
                mft.SetOutputType(0, &out_type, 0)
                    .map_err(|e| format!("SetOutputType(aac-eld): {e}"))?;

                let info = mft.GetOutputStreamInfo(0).map_err(|e| e.to_string())?;
                let need_sample = (info.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES.0 as u32) == 0;
                let out_buf_size = info.cbSize.max(4096);
                let _ = mft.ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
                let _ = mft.ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);
                Ok(Self {
                    mft,
                    out_buf_size,
                    need_sample,
                })
            }
        }

        /// Decodes one raw AAC-ELD access unit into interleaved 48 kHz stereo `f32`.
        pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            pcm.clear();
            if packet.is_empty() {
                return Ok(0);
            }
            // SAFETY: creating temporary MF input/output samples and locking their buffers.
            unsafe {
                let sample = MFCreateSample().map_err(|e| e.to_string())?;
                let buf = MFCreateMemoryBuffer(packet.len() as u32).map_err(|e| e.to_string())?;
                let mut ptr = std::ptr::null_mut();
                buf.Lock(&mut ptr, None, None).map_err(|e| e.to_string())?;
                std::ptr::copy_nonoverlapping(packet.as_ptr(), ptr, packet.len());
                let _ = buf.Unlock();
                buf.SetCurrentLength(packet.len() as u32)
                    .map_err(|e| e.to_string())?;
                sample.AddBuffer(&buf).map_err(|e| e.to_string())?;
                self.mft
                    .ProcessInput(0, &sample, 0)
                    .map_err(|e| format!("ProcessInput(aac-eld): {e}"))?;

                let out_sample = if self.need_sample {
                    let s = MFCreateSample().map_err(|e| e.to_string())?;
                    let b = MFCreateMemoryBuffer(self.out_buf_size).map_err(|e| e.to_string())?;
                    s.AddBuffer(&b).map_err(|e| e.to_string())?;
                    Some(s)
                } else {
                    None
                };
                let mut out_data = [MFT_OUTPUT_DATA_BUFFER {
                    dwStreamID: 0,
                    pSample: ManuallyDrop::new(out_sample),
                    dwStatus: 0,
                    pEvents: ManuallyDrop::new(None),
                }];
                let mut status = 0u32;
                let res = self.mft.ProcessOutput(0, &mut out_data, &mut status);
                let produced = ManuallyDrop::into_inner(std::ptr::read(&out_data[0].pSample));
                let _events = ManuallyDrop::into_inner(std::ptr::read(&out_data[0].pEvents));
                if res.is_err() {
                    return Ok(0);
                }
                if let Some(s) = produced
                    && let Ok(mb) = s.ConvertToContiguousBuffer()
                {
                    let mut out_ptr = std::ptr::null_mut();
                    let mut len = 0u32;
                    if mb.Lock(&mut out_ptr, None, Some(&mut len)).is_ok() {
                        let floats = (len as usize) / 4;
                        let frames = floats / CHANNELS as usize;
                        pcm.resize(frames * CHANNELS as usize, 0.0);
                        std::ptr::copy_nonoverlapping(
                            out_ptr as *const f32,
                            pcm.as_mut_ptr(),
                            pcm.len(),
                        );
                        let _ = mb.Unlock();
                        return Ok(frames);
                    }
                }
                Ok(0)
            }
        }
    }
}

// ---------------------------------------------------------------------------
// Other platforms (e.g. Android): unavailable
// ---------------------------------------------------------------------------
#[cfg(not(any(target_os = "macos", target_os = "linux", windows)))]
mod imp {
    /// Placeholder AAC-ELD decoder on platforms without a native backend.
    pub struct Decoder;

    impl Decoder {
        /// Always returns an error on platforms without an AAC-ELD backend.
        pub fn new() -> Result<Self, String> {
            Err("AAC-ELD decoder unavailable on this platform".into())
        }

        /// Unreachable placeholder decode method.
        pub fn decode(&mut self, _packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
            pcm.clear();
            Err("AAC-ELD decoder unavailable on this platform".into())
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
