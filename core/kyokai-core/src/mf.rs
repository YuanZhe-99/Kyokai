//! Video codecs through Windows Media Foundation (doc/en-us/remote-desktop.md,
//! "Video"): the system's encoder on the host and its decoder on the
//! controller, so the OS vendor's codec licences cover them. H.264 is on
//! every Windows edition with Media Foundation; HEVC and VP9 come with the
//! GPU or the Store's video extensions. The encoder is the GPU's hardware
//! transform where one works (one per process), else a synchronous software
//! transform; the decoder is Microsoft's for H.264, the extensions' for the
//! others (HEVC on the GPU only, H.264 on the GPU where it has a decoder,
//! through Direct3D 11).
//!
//! Every object here belongs to the thread that made it (COM, multithreaded
//! apartment); pixels cross as NV12. As on a Mac, nothing is allocated or
//! copied per frame beyond the conversion: pictures are converted straight
//! into input samples used again, output samples are used again, and a
//! decoded picture is read in place (a GPU surface mapped).

use crate::convert::{Sink, Want};
use std::mem::ManuallyDrop;
use windows::Win32::Media::MediaFoundation::*;
use windows::Win32::System::Com::{
    CLSCTX_INPROC_SERVER, COINIT_MULTITHREADED, CoCreateInstance, CoInitializeEx, CoTaskMemFree,
};
use windows::Win32::System::Variant::{VARIANT, VT_BOOL, VT_UI4};
use windows::core::{GUID, Interface};

/// A codec the stream can be in: the ones Media Foundation offers on
/// Windows (HEVC and VP9 through the GPU or the Store's video extensions).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Codec {
    H264,
    Hevc,
    Vp9,
}

impl Codec {
    /// Every codec, in the host's order of preference.
    pub const ALL: [Codec; 3] = [Codec::H264, Codec::Hevc, Codec::Vp9];

    /// The name the wire and the stream description use.
    pub fn name(self) -> &'static str {
        match self {
            Codec::H264 => "h264",
            Codec::Hevc => "hevc",
            Codec::Vp9 => "vp9",
        }
    }

    /// The codec a name stands for.
    pub fn from_name(name: &str) -> Option<Codec> {
        Codec::ALL.into_iter().find(|c| c.name() == name)
    }

    fn subtype(self) -> GUID {
        match self {
            Codec::H264 => MFVideoFormat_H264,
            Codec::Hevc => MFVideoFormat_HEVC,
            Codec::Vp9 => MFVideoFormat_VP90,
        }
    }
}

/// The codecs this computer decodes: those whose decoder opens (checked
/// once per process).
pub fn decodable() -> Vec<Codec> {
    static FOUND: std::sync::OnceLock<Vec<Codec>> = std::sync::OnceLock::new();
    FOUND
        .get_or_init(|| {
            Codec::ALL
                .into_iter()
                .filter(|&c| Decoder::new(c, 1280, 720).is_ok())
                .collect()
        })
        .clone()
}

/// The codecs this computer has an encoder for, in hardware or software
/// (looked up once per process; an encoder found may still fail to open).
pub fn encodable() -> Vec<Codec> {
    static FOUND: std::sync::OnceLock<Vec<Codec>> = std::sync::OnceLock::new();
    FOUND
        .get_or_init(|| {
            if startup().is_err() {
                return Vec::new();
            }
            Codec::ALL
                .into_iter()
                .filter(|c| {
                    [true, false].into_iter().any(|hardware| {
                        !transforms(
                            MFT_CATEGORY_VIDEO_ENCODER,
                            hardware,
                            MFVideoFormat_NV12,
                            c.subtype(),
                        )
                        .is_empty()
                    })
                })
                .collect()
        })
        .clone()
}

/// An encoded access unit and whether it is a key frame.
pub type Unit = (Vec<u8>, bool);

/// Input samples one encoder keeps: a hardware transform holds a frame or
/// two while it encodes.
const INPUTS: usize = 4;
/// Marks a used output sample's time as unknown until the transform sets it.
const NO_TIME: i64 = i64::MIN;

/// Starts COM and Media Foundation for the calling thread.
pub(crate) fn startup() -> Result<(), String> {
    // SAFETY: plain initialization calls; a repeated CoInitializeEx on the
    // same thread only returns S_FALSE.
    unsafe {
        let _ = CoInitializeEx(None, COINIT_MULTITHREADED);
        MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET).map_err(|e| format!("Media Foundation: {e}"))
    }
}

fn pack(hi: u32, lo: u32) -> u64 {
    ((hi as u64) << 32) | lo as u64
}

fn video_type(
    subtype: &GUID,
    width: u32,
    height: u32,
    fps: u32,
) -> windows::core::Result<IMFMediaType> {
    // SAFETY: COM calls on an object this function owns.
    unsafe {
        let t = MFCreateMediaType()?;
        t.SetGUID(&MF_MT_MAJOR_TYPE, &MFMediaType_Video)?;
        t.SetGUID(&MF_MT_SUBTYPE, subtype)?;
        if width > 0 {
            t.SetUINT64(&MF_MT_FRAME_SIZE, pack(width, height))?;
        }
        if fps > 0 {
            t.SetUINT64(&MF_MT_FRAME_RATE, pack(fps, 1))?;
        }
        t.SetUINT64(&MF_MT_PIXEL_ASPECT_RATIO, pack(1, 1))?;
        t.SetUINT32(&MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive.0 as u32)?;
        Ok(t)
    }
}

/// Sets one codec property; transforms that lack it keep their default.
fn codec_value(t: &IMFTransform, api: &GUID, value: u32, boolean: bool) {
    let Ok(codec) = t.cast::<ICodecAPI>() else {
        return;
    };
    let mut v = VARIANT::default();
    // SAFETY: the union is written as the tag it is given, then passed by
    // pointer for the call only.
    unsafe {
        let inner = &mut *v.Anonymous.Anonymous;
        if boolean {
            inner.vt = VT_BOOL;
            inner.Anonymous.boolVal = (value != 0).into();
        } else {
            inner.vt = VT_UI4;
            inner.Anonymous.ulVal = value;
        }
        let _ = codec.SetValue(api, &v);
    }
}

/// A buffer-backed sample holding `data`.
fn sample_from(
    data: &[u8],
    time_100ns: i64,
    duration_100ns: i64,
) -> windows::core::Result<IMFSample> {
    // SAFETY: the buffer is locked while written and holds data.len() bytes.
    unsafe {
        let buffer = MFCreateMemoryBuffer(data.len() as u32)?;
        let mut ptr = std::ptr::null_mut();
        buffer.Lock(&mut ptr, None, None)?;
        std::ptr::copy_nonoverlapping(data.as_ptr(), ptr, data.len());
        buffer.Unlock()?;
        buffer.SetCurrentLength(data.len() as u32)?;
        let sample = MFCreateSample()?;
        sample.AddBuffer(&buffer)?;
        sample.SetSampleTime(time_100ns)?;
        sample.SetSampleDuration(duration_100ns)?;
        Ok(sample)
    }
}

/// Copies a sample's bytes out.
fn bytes_of(sample: &IMFSample) -> windows::core::Result<Vec<u8>> {
    // SAFETY: the contiguous buffer is locked while read, for its length.
    unsafe {
        let buffer = sample.ConvertToContiguousBuffer()?;
        let mut ptr = std::ptr::null_mut();
        let mut len = 0u32;
        buffer.Lock(&mut ptr, None, Some(&mut len))?;
        let out = std::slice::from_raw_parts(ptr, len as usize).to_vec();
        buffer.Unlock()?;
        Ok(out)
    }
}

/// What one ProcessOutput call gave.
enum Output {
    /// A sample: the transform's own, or the spare it was given.
    Sample(IMFSample),
    /// The transform has nothing until it gets more input.
    NeedInput,
    /// The output format changed (decoders, before their first frame).
    StreamChange,
}

/// Calls ProcessOutput once. A transform that does not provide its output
/// samples writes into `spare`, made on first use (or when it needs more
/// room) and given again each time, cleared of the last output's attributes
/// and time so that no key-frame flag or time stays from it.
fn output_once(t: &IMFTransform, spare: &mut Option<IMFSample>) -> windows::core::Result<Output> {
    // SAFETY: COM calls on the transform and on the spare sample, which is
    // ours; the sample handed to ProcessOutput is taken back below.
    unsafe {
        let info = t.GetOutputStreamInfo(0)?;
        let provides = info.dwFlags & MFT_OUTPUT_STREAM_PROVIDES_SAMPLES.0 as u32 != 0;
        let mine = if provides {
            None
        } else {
            let room = info.cbSize.max(1 << 20);
            let fits = spare.as_ref().is_some_and(|s| {
                s.GetBufferByIndex(0)
                    .and_then(|b| b.GetMaxLength())
                    .is_ok_and(|n| n >= room)
            });
            if !fits {
                let s = MFCreateSample()?;
                s.AddBuffer(&MFCreateMemoryBuffer(room)?)?;
                *spare = Some(s);
            }
            let s = spare.clone().expect("made above");
            s.DeleteAllItems()?;
            s.SetSampleTime(NO_TIME)?;
            s.GetBufferByIndex(0)?.SetCurrentLength(0)?;
            Some(s)
        };
        let mut buffers = [MFT_OUTPUT_DATA_BUFFER {
            dwStreamID: 0,
            pSample: ManuallyDrop::new(mine),
            dwStatus: 0,
            pEvents: ManuallyDrop::new(None),
        }];
        let mut status = 0u32;
        let result = t.ProcessOutput(0, &mut buffers, &mut status);
        let sample = ManuallyDrop::take(&mut buffers[0].pSample);
        drop(ManuallyDrop::take(&mut buffers[0].pEvents));
        match result {
            Ok(()) => Ok(sample.map_or(Output::NeedInput, Output::Sample)),
            Err(e) if e.code() == MF_E_TRANSFORM_NEED_MORE_INPUT => Ok(Output::NeedInput),
            Err(e) if e.code() == MF_E_TRANSFORM_STREAM_CHANGE => Ok(Output::StreamChange),
            Err(e) => Err(e),
        }
    }
}

/// A new input sample with room for one picture of `len` bytes.
fn input_sample(len: usize) -> windows::core::Result<IMFSample> {
    // SAFETY: a buffer and a sample this function owns.
    unsafe {
        let sample = MFCreateSample()?;
        sample.AddBuffer(&MFCreateMemoryBuffer(len as u32)?)?;
        Ok(sample)
    }
}

/// Lets `fill` write one NV12 picture of `len` bytes into a sample's buffer:
/// the luma plane (its first `luma` bytes), then the chroma plane.
fn write_nv12(
    sample: &IMFSample,
    len: usize,
    luma: usize,
    fill: impl FnOnce(&mut [u8], &mut [u8]),
) -> windows::core::Result<()> {
    // SAFETY: the buffer is locked while written, within the room it has.
    unsafe {
        let buffer = sample.GetBufferByIndex(0)?;
        let mut ptr = std::ptr::null_mut();
        let mut room = 0u32;
        buffer.Lock(&mut ptr, Some(&mut room), None)?;
        if (room as usize) < len {
            buffer.Unlock()?;
            return Err(MF_E_BUFFERTOOSMALL.into());
        }
        let (y, uv) = std::slice::from_raw_parts_mut(ptr, len).split_at_mut(luma);
        fill(y, uv);
        buffer.Unlock()?;
        buffer.SetCurrentLength(len as u32)
    }
}

/// Copies the picture in one input sample into another.
fn copy_nv12(from: &IMFSample, to: &IMFSample, len: usize) -> windows::core::Result<()> {
    // SAFETY: `from`'s buffer is locked while read, for the length it has.
    unsafe {
        let buffer = from.GetBufferByIndex(0)?;
        let mut ptr = std::ptr::null_mut();
        let mut have = 0u32;
        buffer.Lock(&mut ptr, None, Some(&mut have))?;
        let result = if (have as usize) < len {
            Err(MF_E_BUFFERTOOSMALL.into())
        } else {
            let src = std::slice::from_raw_parts(ptr, len);
            write_nv12(to, len, len, |y, _| y.copy_from_slice(src))
        };
        buffer.Unlock()?;
        result
    }
}

/// The system's encoder for a codec, fed NV12 frames.
pub struct Encoder {
    t: IMFTransform,
    width: u32,
    height: u32,
    fps: u32,
    n: i64,
    /// A hardware transform's events (it is asynchronous); None for the
    /// software one.
    events: Option<IMFMediaEventGenerator>,
    /// Inputs the hardware transform asked for and has not had yet.
    wanted: u32,
    /// The samples pictures are converted into, each with the frame it went
    /// in as last (-1: none): one is used again only once that frame came
    /// out, so the transform never reads a picture being written.
    inputs: Vec<(IMFSample, i64)>,
    /// The newest frame that came out (its output's time): every input up
    /// to it has left the transform.
    out_frame: i64,
    /// Which of `inputs` holds the picture to encode next.
    next: Option<usize>,
    /// The output sample, given again, for a transform that wants one.
    spare: Option<IMFSample>,
    /// How often the transform changed its output format.
    changes: u32,
    /// Pictures fed to the transform, and empty outputs it gave.
    fed: u32,
    empty: u32,
}

/// Maximum concurrent hardware encode streams in this process (modern NVENC /
/// Intel QSV / AMD VCN support 3–8+ sessions; cap at 4 to keep VRAM bounded).
const MAX_HARDWARE_STREAMS: usize = 4;

/// Active hardware encoder count in this process.
static HARDWARE_STREAMS: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);

/// Acquires one hardware encoder slot if below `MAX_HARDWARE_STREAMS`.
fn acquire_hardware_slot() -> bool {
    HARDWARE_STREAMS
        .try_update(
            std::sync::atomic::Ordering::AcqRel,
            std::sync::atomic::Ordering::Acquire,
            |cur| (cur < MAX_HARDWARE_STREAMS).then_some(cur + 1),
        )
        .is_ok()
}

/// Releases one hardware encoder slot.
fn release_hardware_slot() {
    let _ = HARDWARE_STREAMS.try_update(
        std::sync::atomic::Ordering::AcqRel,
        std::sync::atomic::Ordering::Acquire,
        |cur| Some(cur.saturating_sub(1)),
    );
}

/// How long one encode waits for a hardware transform's output before the
/// frame's output is left for the next call.
const HARDWARE_WAIT: std::time::Duration = std::time::Duration::from_millis(12);
/// Frames a hardware transform may take before its first output, when it
/// is tried at start.
const HARDWARE_TRIAL: usize = 30;
/// Frames between key frames the encoder may go: as good as never. Key
/// frames come when the viewer asks (it joined, lost a frame or could not
/// decode one), as RustDesk's do; a periodic one re-coded the whole screen
/// on one frame's bits every 4 seconds, a blur and a hitch.
const GOP: u32 = u16::MAX as u32;
/// The coarsest quantizer the rate control may use, as VA-API's: a key
/// frame goes over the bitrate for a moment instead of turning to noise.
const MAX_QP: u32 = 38;

impl Encoder {
    /// Opens an encoder for `width`×`height` (even) at `fps` and a target
    /// bitrate, tuned for low latency (no B-frames, key frames only when asked):
    /// the GPU's when `hardware` allows it and one is free, else the
    /// software one.
    /// Returns: an error when this system has no encoder for the codec
    /// (Windows N and Server editions lack even H.264).
    pub fn new(
        codec: Codec,
        width: u32,
        height: u32,
        fps: u32,
        bitrate: u32,
        hardware: bool,
    ) -> Result<Self, String> {
        startup()?;
        // Try every enumerated hardware encoder (fixes Optimus dual-GPU laptops
        // where the first MFT belongs to an adapter that rejects system memory).
        if hardware && acquire_hardware_slot() {
            for act in transforms(
                MFT_CATEGORY_VIDEO_ENCODER,
                true,
                MFVideoFormat_NV12,
                codec.subtype(),
            ) {
                // SAFETY: activating one enumerated IMFActivate into an IMFTransform.
                let Ok(t) = (unsafe { act.ActivateObject::<IMFTransform>() }) else {
                    continue;
                };
                if let Ok(mut e) = Encoder::open(t, codec, width, height, fps, bitrate, true)
                    && e.works()
                {
                    return Ok(e);
                }
            }
            release_hardware_slot();
        }
        let t = find_transform(
            MFT_CATEGORY_VIDEO_ENCODER,
            false,
            MFVideoFormat_NV12,
            codec.subtype(),
        )
        .ok_or_else(|| format!("this system has no {} encoder", codec.name()))?;
        Encoder::open(t, codec, width, height, fps, bitrate, false)
    }

    /// Whether this is the GPU's encoder (the software one otherwise).
    pub fn hardware(&self) -> bool {
        self.events.is_some()
    }

    /// What the transform did, for the log when it fails: pictures fed,
    /// empty outputs, output format changes.
    pub fn counts(&self) -> String {
        format!(
            "{} pictures fed, {} empty outputs, {} format changes",
            self.fed, self.empty, self.changes
        )
    }

    /// The bytes of one NV12 picture of the stream's size, and of its luma
    /// plane.
    fn sizes(&self) -> (usize, usize) {
        let luma = (self.width * self.height) as usize;
        (luma * 3 / 2, luma)
    }

    /// Encodes black pictures until an output comes, as a trial.
    fn works(&mut self) -> bool {
        let (len, luma) = self.sizes();
        let black = self.free_input().and_then(|i| {
            write_nv12(&self.inputs[i].0, len, luma, |y, uv| {
                y.fill(16);
                uv.fill(128);
            })
            .map(|()| i)
        });
        let Ok(i) = black else {
            return false;
        };
        self.next = Some(i);
        let works = (0..HARDWARE_TRIAL).any(|i| self.encode(i == 0).is_ok_and(|u| !u.is_empty()));
        if works {
            self.settle();
        }
        // The stream's first picture is its own, never the trial's.
        self.next = None;
        works
    }

    /// Lets a hardware transform finish the trial's frames, their outputs
    /// dropped, so the stream's first output is its own key frame.
    fn settle(&mut self) {
        let Some(events) = self.events.clone() else {
            return;
        };
        let until = std::time::Instant::now() + std::time::Duration::from_millis(250);
        let mut heard = std::time::Instant::now();
        while std::time::Instant::now() < until
            && heard.elapsed() < std::time::Duration::from_millis(40)
        {
            // SAFETY: a non-blocking event query on the transform.
            match unsafe { events.GetEvent(MF_EVENT_FLAG_NO_WAIT) } {
                Ok(ev) => {
                    heard = std::time::Instant::now();
                    // SAFETY: reading the event's type.
                    match unsafe { ev.GetType() } {
                        Ok(k) if k == METransformNeedInput.0 as u32 => self.wanted += 1,
                        Ok(k) if k == METransformHaveOutput.0 as u32 => {
                            let _ = self.output();
                        }
                        _ => {}
                    }
                }
                Err(_) => std::thread::sleep(std::time::Duration::from_millis(1)),
            }
        }
    }

    /// Configures a transform as a low-latency H.264 encoder.
    fn open(
        t: IMFTransform,
        codec: Codec,
        width: u32,
        height: u32,
        fps: u32,
        bitrate: u32,
        hardware: bool,
    ) -> Result<Self, String> {
        let open = || -> windows::core::Result<Option<IMFMediaEventGenerator>> {
            // A hardware transform is asynchronous: it must be unlocked
            // before anything else, and it says by events when it wants
            // input and has output.
            let events = if hardware {
                // SAFETY: an attribute on the transform's own store.
                unsafe {
                    t.GetAttributes()?
                        .SetUINT32(&MF_TRANSFORM_ASYNC_UNLOCK, 1)?
                };
                Some(t.cast::<IMFMediaEventGenerator>()?)
            } else {
                None
            };
            // Low latency first: some transforms read it only when their types
            // are set.
            // SAFETY: an attribute on the transform's own store.
            unsafe {
                if let Ok(attrs) = t.GetAttributes() {
                    let _ = attrs.SetUINT32(&MF_LOW_LATENCY, 1);
                }
            }
            codec_value(&t, &CODECAPI_AVLowLatencyMode, 1, true);
            let out = video_type(&codec.subtype(), width, height, fps)?;
            // SAFETY: COM calls on the transform and the types made here.
            unsafe {
                out.SetUINT32(&MF_MT_AVG_BITRATE, bitrate)?;
                match codec {
                    Codec::H264 => {
                        out.SetUINT32(&MF_MT_MPEG2_PROFILE, eAVEncH264VProfile_High.0 as u32)?
                    }
                    Codec::Hevc => {
                        out.SetUINT32(&MF_MT_MPEG2_PROFILE, eAVEncH265VProfile_Main_420_8.0 as u32)?
                    }
                    Codec::Vp9 => {}
                }
                t.SetOutputType(0, &out, 0)?;
                t.SetInputType(0, &video_type(&MFVideoFormat_NV12, width, height, fps)?, 0)?;
            }
            codec_value(&t, &CODECAPI_AVLowLatencyMode, 1, true);
            codec_value(
                &t,
                &CODECAPI_AVEncCommonRateControlMode,
                eAVEncCommonRateControlMode_CBR.0 as u32,
                false,
            );
            codec_value(&t, &CODECAPI_AVEncCommonMeanBitRate, bitrate, false);
            // Cap hardware peak burst rate (1.5× mean) and leaky-bucket VBV
            // buffer (0.5 s) so keyframes and scrolling bursts do not flood
            // narrow WAN/relay links.
            codec_value(
                &t,
                &CODECAPI_AVEncCommonMaxBitRate,
                bitrate.saturating_add(bitrate / 2),
                false,
            );
            codec_value(
                &t,
                &CODECAPI_AVEncCommonBufferSize,
                (bitrate / 2).max(64_000),
                false,
            );
            codec_value(&t, &CODECAPI_AVEncMPVGOPSize, GOP, false);
            codec_value(&t, &CODECAPI_AVEncMPVDefaultBPictureCount, 0, false);
            codec_value(&t, &CODECAPI_AVEncVideoMaxQP, MAX_QP, false);
            codec_value(
                &t,
                &CODECAPI_AVScenarioInfo,
                eAVScenarioInfo_DisplayRemoting.0 as u32,
                false,
            );
            // SAFETY: streaming messages on the configured transform.
            unsafe {
                t.ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0)?;
                t.ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0)?;
            }
            Ok(events)
        };
        let events = open().map_err(|e| format!("{} encoder: {e}", codec.name()))?;
        Ok(Encoder {
            t,
            width,
            height,
            fps,
            n: 0,
            events,
            wanted: 0,
            inputs: Vec::new(),
            out_frame: -1,
            next: None,
            spare: None,
            changes: 0,
            fed: 0,
            empty: 0,
        })
    }

    /// Changes the target bitrate and peak/VBV burst cap while running.
    pub fn set_bitrate(&self, bitrate: u32) {
        codec_value(&self.t, &CODECAPI_AVEncCommonMeanBitRate, bitrate, false);
        codec_value(
            &self.t,
            &CODECAPI_AVEncCommonMaxBitRate,
            bitrate.saturating_add(bitrate / 2),
            false,
        );
        codec_value(
            &self.t,
            &CODECAPI_AVEncCommonBufferSize,
            (bitrate / 2).max(64_000),
            false,
        );
    }

    /// An input sample no frame in the transform still uses: one whose frame
    /// came out, or a new one while there are fewer than INPUTS. When every
    /// one is still in the transform (it took more frames than usual, or its
    /// outputs carry no time), the oldest is left to it — it holds its own
    /// reference — and a new one takes its place.
    fn free_input(&mut self) -> windows::core::Result<usize> {
        let free = (0..self.inputs.len())
            .find(|&i| Some(i) != self.next && self.inputs[i].1 <= self.out_frame);
        if let Some(i) = free {
            return Ok(i);
        }
        let fresh = (input_sample(self.sizes().0)?, -1);
        if self.inputs.len() < INPUTS {
            self.inputs.push(fresh);
            return Ok(self.inputs.len() - 1);
        }
        let oldest = (0..self.inputs.len())
            .filter(|&i| Some(i) != self.next)
            .min_by_key(|&i| self.inputs[i].1)
            .expect("INPUTS > 1");
        self.inputs[oldest] = fresh;
        Ok(oldest)
    }

    /// Takes a captured BGRA picture as the next one to encode, converted to
    /// NV12 of the stream's size straight into an input sample.
    pub fn picture(&mut self, src: crate::video::Picture<'_>) {
        let (len, luma) = self.sizes();
        let (w, h) = (self.width as usize, self.height as usize);
        let Ok(i) = self.free_input() else {
            return;
        };
        let written = write_nv12(&self.inputs[i].0, len, luma, |y, uv| {
            crate::video::bgra_to_nv12_planes(src, w, h, y, w, uv, w)
        });
        if written.is_ok() {
            self.next = Some(i);
        }
    }

    /// Whether a picture was taken yet.
    pub fn has_picture(&self) -> bool {
        self.next.is_some()
    }

    /// How many pictures given are still inside the transform (a hardware
    /// one may run a frame behind its input).
    pub fn inside(&self) -> u32 {
        (self.n - 1 - self.out_frame).max(0) as u32
    }

    /// Encodes the last picture; `key` forces a key frame.
    /// Returns: the encoded access units ready now (Annex B), each with
    /// whether it is a key frame.
    pub fn encode(&mut self, key: bool) -> Result<Vec<Unit>, String> {
        self.feed(key).map_err(|e| format!("encoder: {e}"))
    }

    /// Feeds the last picture to the transform and collects what it gives.
    /// The same picture again (a still screen while frames wait inside the
    /// transform) goes in a copy while its sample may still be in there.
    fn feed(&mut self, key: bool) -> windows::core::Result<Vec<Unit>> {
        let Some(mut i) = self.next else {
            return Ok(Vec::new());
        };
        if self.inputs[i].1 > self.out_frame {
            let j = self.free_input()?;
            copy_nv12(&self.inputs[i].0, &self.inputs[j].0, self.sizes().0)?;
            self.next = Some(j);
            i = j;
        }
        if key {
            codec_value(&self.t, &CODECAPI_AVEncVideoForceKeyFrame, 1, false);
        }
        let step = 10_000_000 / self.fps as i64;
        let sample = self.inputs[i].0.clone();
        // SAFETY: the timing of a sample this encoder owns.
        unsafe {
            sample.SetSampleTime(self.n * step)?;
            sample.SetSampleDuration(step)?;
        }
        self.inputs[i].1 = self.n;
        let out = match self.events.clone() {
            None => {
                // SAFETY: the transform takes its own reference to the sample.
                unsafe { self.t.ProcessInput(0, &sample, 0)? };
                self.fed += 1;
                let mut out = Vec::new();
                while let Some(u) = self.output()? {
                    out.push(u);
                }
                out
            }
            Some(events) => self.pump(&events, &sample)?,
        };
        self.n += 1;
        Ok(out)
    }

    /// Takes one output from the transform: its bytes and whether it is a
    /// key frame; its time frees the inputs up to the frame it carries.
    /// Returns: None when the transform has no output now.
    fn output(&mut self) -> windows::core::Result<Option<Unit>> {
        let mut changed = 0;
        let s = loop {
            match output_once(&self.t, &mut self.spare)? {
                Output::Sample(s) => break s,
                Output::NeedInput => return Ok(None),
                // A transform that changed its output format holds its
                // output, and asks for no more input, until the new type is
                // set (Media Foundation's rule; ignored, it would go silent).
                Output::StreamChange if changed < 3 => {
                    changed += 1;
                    self.changes += 1;
                    // SAFETY: COM calls on the transform and the type it
                    // offers.
                    unsafe {
                        let t = self.t.GetOutputAvailableType(0, 0)?;
                        self.t.SetOutputType(0, &t, 0)?;
                    }
                }
                Output::StreamChange => return Err(windows::Win32::Foundation::E_FAIL.into()),
            }
        };
        // SAFETY: plain reads of the output sample.
        let (key, time) = unsafe {
            (
                s.GetUINT32(&MFSampleExtension_CleanPoint).unwrap_or(0) != 0,
                s.GetSampleTime().unwrap_or(NO_TIME),
            )
        };
        if time >= 0 {
            let step = 10_000_000 / self.fps as i64;
            self.out_frame = self.out_frame.max((time + step / 2) / step);
        }
        Ok(Some((bytes_of(&s)?, key)))
    }

    /// Feeds a hardware transform one frame when it wants it and collects
    /// the outputs it has, waiting a little for this frame's own (an
    /// output of a frame it held before does not end the wait).
    /// Returns: the outputs, or the transform's error (`MEError`: it failed
    /// and gives nothing more, which the capture answers by opening an
    /// encoder again).
    fn pump(
        &mut self,
        events: &IMFMediaEventGenerator,
        sample: &IMFSample,
    ) -> windows::core::Result<Vec<Unit>> {
        let mut out = Vec::new();
        let mut fed = false;
        let until = std::time::Instant::now() + HARDWARE_WAIT;
        loop {
            if !fed && self.wanted > 0 {
                // SAFETY: the transform takes its own reference to the sample.
                unsafe { self.t.ProcessInput(0, sample, 0)? };
                self.wanted -= 1;
                self.fed += 1;
                fed = true;
            }
            // SAFETY: a non-blocking event query on the transform.
            match unsafe { events.GetEvent(MF_EVENT_FLAG_NO_WAIT) } {
                Ok(ev) => {
                    // SAFETY: reading the event's type and status.
                    let (kind, status) = unsafe { (ev.GetType()?, ev.GetStatus()?) };
                    if kind == MEError.0 as u32 || status.is_err() {
                        return Err(if status.is_err() {
                            status.into()
                        } else {
                            windows::Win32::Foundation::E_FAIL.into()
                        });
                    }
                    if kind == METransformNeedInput.0 as u32 {
                        self.wanted += 1;
                    } else if kind == METransformHaveOutput.0 as u32
                        && let Some(u) = self.output()?
                    {
                        // Some GPUs' encoders give empty outputs between frames.
                        if u.0.is_empty() {
                            self.empty += 1;
                        } else {
                            out.push(u);
                        }
                    }
                }
                Err(e) if e.code() == MF_E_NO_EVENTS_AVAILABLE => {
                    // This frame's own output came (outputs without a time
                    // cannot tell: any output does).
                    let own = self.out_frame >= self.n || self.out_frame < 0;
                    if (fed && !out.is_empty() && own) || std::time::Instant::now() >= until {
                        return Ok(out);
                    }
                    // Yield instead of `sleep(1ms)` (which stalls 15.6 ms on
                    // Windows' default timer tick) so hardware MFT output is
                    // picked up within microseconds.
                    std::thread::yield_now();
                }
                Err(e) => return Err(e),
            }
        }
    }
}

impl Drop for Encoder {
    fn drop(&mut self) {
        if self.events.is_some() {
            // An asynchronous transform runs threads of its own: it is shut
            // down before its last reference goes, so none of them calls
            // into freed objects.
            // SAFETY: streaming messages and shutdown on the transform, which
            // is not used afterwards.
            unsafe {
                let _ = self.t.ProcessMessage(MFT_MESSAGE_NOTIFY_END_OF_STREAM, 0);
                let _ = self.t.ProcessMessage(MFT_MESSAGE_NOTIFY_END_STREAMING, 0);
                if let Ok(s) = self.t.cast::<IMFShutdown>() {
                    let _ = s.Shutdown();
                }
            }
            release_hardware_slot();
        }
    }
}

/// Whether this process may open a hardware encoder for `codec` now: the
/// GPU has one and a hardware slot is free (the host prefers HEVC then).
/// Notes: it only looks; the hardware encoder may still fail its trial, and
/// then the codec's software encoder is used.
pub fn hardware_free(codec: Codec) -> bool {
    HARDWARE_STREAMS.load(std::sync::atomic::Ordering::Acquire) < MAX_HARDWARE_STREAMS
        && startup().is_ok()
        && !transforms(
            MFT_CATEGORY_VIDEO_ENCODER,
            true,
            MFVideoFormat_NV12,
            codec.subtype(),
        )
        .is_empty()
}

/// Finds the first transform of a category from `from` to `to`: the GPU's
/// (asynchronous) when `hardware`, else a synchronous software one.
fn find_transform(category: GUID, hardware: bool, from: GUID, to: GUID) -> Option<IMFTransform> {
    transforms(category, hardware, from, to)
        .into_iter()
        // SAFETY: activating a registered transform.
        .find_map(|a| unsafe { a.ActivateObject::<IMFTransform>() }.ok())
}

/// The registered transforms of a category from `from` to `to`, best first,
/// not yet activated.
fn transforms(category: GUID, hardware: bool, from: GUID, to: GUID) -> Vec<IMFActivate> {
    let input = MFT_REGISTER_TYPE_INFO {
        guidMajorType: MFMediaType_Video,
        guidSubtype: from,
    };
    let output = MFT_REGISTER_TYPE_INFO {
        guidMajorType: MFMediaType_Video,
        guidSubtype: to,
    };
    let mut list: *mut Option<IMFActivate> = std::ptr::null_mut();
    let mut count = 0u32;
    // SAFETY: MFTEnumEx fills `list` with `count` activates, which are taken
    // out (the caller owns them) and whose array is freed with CoTaskMemFree.
    unsafe {
        if MFTEnumEx(
            category,
            if hardware {
                MFT_ENUM_FLAG_HARDWARE | MFT_ENUM_FLAG_SORTANDFILTER
            } else {
                MFT_ENUM_FLAG_SYNCMFT | MFT_ENUM_FLAG_LOCALMFT | MFT_ENUM_FLAG_SORTANDFILTER
            },
            Some(&input),
            Some(&output),
            &mut list,
            &mut count,
        )
        .is_err()
        {
            return Vec::new();
        }
        let activates = (0..count as usize)
            .filter_map(|i| (*list.add(i)).take())
            .collect();
        CoTaskMemFree(Some(list as *const _));
        activates
    }
}

/// A Direct3D 11 device manager on the default GPU, for a decoder of the
/// codec `profile` names (a `D3D11_DECODER_PROFILE_*`).
/// Returns: an error when the GPU has no such decoder.
fn gpu(profile: &GUID) -> windows::core::Result<IMFDXGIDeviceManager> {
    use windows::Win32::Graphics::Direct3D::D3D_DRIVER_TYPE_HARDWARE;
    use windows::Win32::Graphics::Direct3D11::*;
    use windows::Win32::Graphics::Dxgi::Common::DXGI_FORMAT_NV12;
    // SAFETY: creating and configuring a device and a manager this function
    // owns; the manager keeps its own reference to the device.
    unsafe {
        let mut device = None;
        D3D11CreateDevice(
            None,
            D3D_DRIVER_TYPE_HARDWARE,
            Default::default(),
            D3D11_CREATE_DEVICE_VIDEO_SUPPORT,
            None,
            D3D11_SDK_VERSION,
            Some(&mut device),
            None,
            None,
        )?;
        let device = device.ok_or_else(|| windows::core::Error::from(MF_E_TOPO_CODEC_NOT_FOUND))?;
        let video = device.cast::<ID3D11VideoDevice>()?;
        if !video
            .CheckVideoDecoderFormat(profile, DXGI_FORMAT_NV12)?
            .as_bool()
        {
            return Err(MF_E_TOPO_CODEC_NOT_FOUND.into());
        }
        // Media Foundation uses the device from its own threads too.
        let _ = device
            .cast::<ID3D11Multithread>()?
            .SetMultithreadProtected(true);
        let mut token = 0;
        let mut manager = None;
        MFCreateDXGIDeviceManager(&mut token, &mut manager)?;
        let manager =
            manager.ok_or_else(|| windows::core::Error::from(MF_E_TOPO_CODEC_NOT_FOUND))?;
        manager.ResetDevice(&device, token)?;
        Ok(manager)
    }
}

/// Converts a decoded NV12 sample of `w`×`h` into `out`, reading it in
/// place: a 2D buffer (a GPU surface, mapped) with its own pitch and plane
/// height, else the contiguous bytes, `stride` per row with the chroma after
/// `rows` rows (the output type's). A picture not wanted is not mapped.
fn sample_to_rgba(
    sample: &IMFSample,
    (w, h): (u32, u32),
    (stride, rows): (u32, u32),
    out: &mut Sink,
) -> windows::core::Result<()> {
    if out.want() == Want::Skip {
        return Ok(());
    }
    let (w, h) = (w as usize, h as usize);
    let convert = |out: &mut Sink, bytes: &[u8], stride: usize, rows: usize| {
        let (y, uv) = bytes.split_at(stride * rows);
        out.nv12(y, stride, uv, stride, w, h)
            .map_err(|e| windows::core::Error::new(MF_E_INVALIDMEDIATYPE, e))
    };
    // SAFETY: a decoder's sample holds one buffer, returned as it is; each
    // lock is released below, and the bytes are read only within the length
    // it reports while it is held.
    unsafe {
        let buffer = sample.ConvertToContiguousBuffer()?;
        if let Ok(planes) = buffer.cast::<IMF2DBuffer2>() {
            let (mut scan0, mut pitch, mut start, mut len) =
                (std::ptr::null_mut(), 0i32, std::ptr::null_mut(), 0u32);
            planes.Lock2DSize(
                MF2DBuffer_LockFlags_Read,
                &mut scan0,
                &mut pitch,
                &mut start,
                &mut len,
            )?;
            // NV12 is top-down: the luma plane, then the chroma plane at
            // the surface's height (which the length tells).
            let pitch = pitch.max(0) as usize;
            let rows = (len as usize).checked_div(pitch).unwrap_or(0) * 2 / 3;
            let fits = scan0 == start && pitch >= w && rows >= h;
            let done = if fits {
                let bytes = std::slice::from_raw_parts(start, len as usize);
                convert(out, bytes, pitch, rows)
            } else {
                Err(MF_E_INVALIDMEDIATYPE.into())
            };
            planes.Unlock2D()?;
            return done;
        }
        let mut ptr = std::ptr::null_mut();
        let mut len = 0u32;
        buffer.Lock(&mut ptr, None, Some(&mut len))?;
        let (stride, rows) = (stride as usize, rows as usize);
        let fits = len as usize >= stride * rows * 3 / 2 && stride >= w && rows >= h;
        let done = if fits {
            let bytes = std::slice::from_raw_parts(ptr, len as usize);
            convert(out, bytes, stride, rows)
        } else {
            Err(MF_E_INVALIDMEDIATYPE.into())
        };
        buffer.Unlock()?;
        done
    }
}

/// The system's decoder for a codec, giving NV12 frames.
pub struct Decoder {
    t: IMFTransform,
    /// The decoded picture's size and row stride, once known.
    format: Option<(u32, u32, u32)>,
    /// The display aperture (unpadded picture size) when the output media
    /// type advertises `MF_MT_MINIMUM_DISPLAY_APERTURE`.
    aperture: Option<(u32, u32)>,
    n: i64,
    /// Whether it decodes on the GPU (it was given a Direct3D device).
    gpu: bool,
    /// The output sample, given again, for a transform that wants one.
    spare: Option<IMFSample>,
    /// The stream's unit syntax (H.264, HEVC; None for VP9), and whether
    /// parameter sets came yet.
    syntax: Option<crate::annexb::Syntax>,
    sets_seen: bool,
}

impl Decoder {
    /// Opens the system's (synchronous) decoder for a codec in low-latency
    /// mode: Microsoft's for H.264, the video extensions' for HEVC and VP9.
    /// Inputs: the stream's picture size, which the extensions' decoders need
    /// up front.
    /// Notes: HEVC decodes only on the GPU: the extension's software path
    /// never outputs pictures for streams with uneven tile columns (what
    /// Qualcomm's hardware encoder sends above 1024 pixels wide). H.264
    /// decodes on the GPU where it has a decoder, as a Mac's viewer does
    /// through VideoToolbox, else in software; VP9 in software.
    pub fn new(codec: Codec, width: u32, height: u32) -> Result<Self, String> {
        startup()?;
        let open = || -> windows::core::Result<(IMFTransform, bool)> {
            let t = match codec {
                // SAFETY: creating a transform this function owns.
                Codec::H264 => unsafe {
                    CoCreateInstance(&CLSID_MSH264DecoderMFT, None, CLSCTX_INPROC_SERVER)?
                },
                _ => find_transform(
                    MFT_CATEGORY_VIDEO_DECODER,
                    false,
                    codec.subtype(),
                    MFVideoFormat_NV12,
                )
                .ok_or_else(|| windows::core::Error::from(MF_E_TOPO_CODEC_NOT_FOUND))?,
            };
            let mut on_gpu = false;
            // SAFETY: configuring the transform this function owns; the
            // transform keeps its own reference to the device manager.
            unsafe {
                if let Ok(attrs) = t.GetAttributes() {
                    let _ = attrs.SetUINT32(&MF_LOW_LATENCY, 1);
                }
                match codec {
                    Codec::Hevc => {
                        let gpu = gpu(&windows::Win32::Graphics::Direct3D11::D3D11_DECODER_PROFILE_HEVC_VLD_MAIN)?;
                        t.ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, gpu.as_raw() as usize)?;
                        on_gpu = true;
                    }
                    Codec::H264 => {
                        let aware = t
                            .GetAttributes()
                            .and_then(|a| a.GetUINT32(&MF_SA_D3D11_AWARE))
                            .unwrap_or(0)
                            != 0;
                        if aware
                            && let Ok(gpu) = gpu(&windows::Win32::Graphics::Direct3D11::D3D11_DECODER_PROFILE_H264_VLD_NOFGT)
                            && t.ProcessMessage(MFT_MESSAGE_SET_D3D_MANAGER, gpu.as_raw() as usize).is_ok()
                        {
                            on_gpu = true;
                        }
                    }
                    Codec::Vp9 => {}
                }
                let (init_w, init_h) = if width > 0 && height > 0 {
                    (width, height)
                } else {
                    (1280, 720)
                };
                t.SetInputType(0, &video_type(&codec.subtype(), init_w, init_h, 0)?, 0)?;
            }
            Ok((t, on_gpu))
        };
        let (t, gpu) = open().map_err(|e| format!("{} decoder: {e}", codec.name()))?;
        let mut d = Decoder {
            t,
            format: None,
            aperture: None,
            n: 0,
            gpu,
            spare: None,
            syntax: match codec {
                Codec::H264 => Some(crate::annexb::Syntax::H264),
                Codec::Hevc => Some(crate::annexb::Syntax::Hevc),
                Codec::Vp9 => None,
            },
            sets_seen: false,
        };
        d.pick_output()
            .map_err(|e| format!("{} decoder: {e}", codec.name()))?;
        // SAFETY: streaming messages on the configured transform.
        unsafe {
            let _ = d.t.ProcessMessage(MFT_MESSAGE_NOTIFY_BEGIN_STREAMING, 0);
            let _ = d.t.ProcessMessage(MFT_MESSAGE_NOTIFY_START_OF_STREAM, 0);
        }
        Ok(d)
    }

    /// Whether it decodes on the GPU: HEVC does, and H.264 where the GPU has
    /// a decoder; VP9 gets no Direct3D device, so it decodes in software.
    pub fn hardware(&self) -> bool {
        self.gpu
    }

    /// Chooses NV12 output and reads the picture's size and stride.
    fn pick_output(&mut self) -> windows::core::Result<()> {
        // SAFETY: COM calls on the transform and the types it offers.
        unsafe {
            for i in 0.. {
                let t = self.t.GetOutputAvailableType(0, i)?;
                if t.GetGUID(&MF_MT_SUBTYPE)? != MFVideoFormat_NV12 {
                    continue;
                }
                self.t.SetOutputType(0, &t, 0)?;
                self.format = t.GetUINT64(&MF_MT_FRAME_SIZE).ok().map(|size| {
                    let (w, h) = ((size >> 32) as u32, size as u32);
                    let stride = t.GetUINT32(&MF_MT_DEFAULT_STRIDE).unwrap_or(w);
                    (w, h, stride.max(w))
                });
                let mut area = MFVideoArea::default();
                let area_bytes = std::slice::from_raw_parts_mut(
                    (&mut area as *mut MFVideoArea).cast::<u8>(),
                    std::mem::size_of::<MFVideoArea>(),
                );
                self.aperture = if t
                    .GetBlob(&MF_MT_MINIMUM_DISPLAY_APERTURE, area_bytes, None)
                    .is_ok()
                    && area.Area.cx > 0
                    && area.Area.cy > 0
                {
                    Some((area.Area.cx as u32, area.Area.cy as u32))
                } else {
                    None
                };
                return Ok(());
            }
        }
        Ok(())
    }

    /// Decodes one access unit (Annex B for H.264 and HEVC, a frame for VP9)
    /// into `out`, of the stream's `width`×`height` (the decoder pads to whole
    /// macroblocks).
    /// Returns: the picture's size when one came out, None while the decoder
    /// needs more input.
    pub fn decode(
        &mut self,
        unit: &[u8],
        width: u32,
        height: u32,
        out: &mut Sink,
    ) -> Result<Option<(u32, u32)>, String> {
        // A key frame before any parameter set cannot start the decoder,
        // which would take it and the frames after it and give nothing, for
        // good: an error, so that the viewer asks for another key frame.
        if let Some(syntax) = self.syntax
            && !self.sets_seen
        {
            let mut key = false;
            for u in crate::annexb::units(unit) {
                self.sets_seen |= syntax.parameter_set(u);
                key |= syntax.key(u);
            }
            if key && !self.sets_seen {
                return Err("decoder: a key frame without its parameter sets".into());
            }
        }
        let picture = self
            .decode_unit(unit, width, height, out)
            .map_err(|e| format!("decoder: {e}"))?;
        self.n += 1;
        Ok(picture)
    }

    /// Feeds one access unit and converts every picture that comes out (the
    /// newest stays in `out`).
    fn decode_unit(
        &mut self,
        unit: &[u8],
        width: u32,
        height: u32,
        out: &mut Sink,
    ) -> windows::core::Result<Option<(u32, u32)>> {
        let sample = sample_from(unit, self.n * 166_666, 166_666)?;
        // SAFETY: the transform takes its own reference to the sample.
        unsafe { self.t.ProcessInput(0, &sample, 0)? };
        let mut shown = None;
        loop {
            match output_once(&self.t, &mut self.spare)? {
                Output::Sample(s) => {
                    if let Some((pw, ph, stride)) = self.format {
                        let size = if width > 0 && height > 0 {
                            (width.min(pw), height.min(ph))
                        } else if let Some((aw, ah)) = self.aperture {
                            (aw.min(pw), ah.min(ph))
                        } else {
                            (pw, ph)
                        };
                        sample_to_rgba(&s, size, (stride, ph), out)?;
                        shown = Some(size);
                    }
                }
                Output::NeedInput => return Ok(shown),
                Output::StreamChange => self.pick_output()?,
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::video;

    /// Every codec this machine both encodes and decodes carries a moving
    /// picture through (H.264 wherever Media Foundation is; HEVC and VP9
    /// with the GPU or the Store's video extensions).
    #[test]
    fn frames_survive_encoding_and_decoding() {
        let mut tried = Vec::new();
        for codec in Codec::ALL {
            let (Ok(encoder), Ok(decoder)) = (
                Encoder::new(codec, 320, 192, 30, 1_000_000, true),
                Decoder::new(codec, 320, 192),
            ) else {
                // Windows N and Server images without Media Foundation; a
                // codec without its extension.
                eprintln!("skipped: {}", codec.name());
                continue;
            };
            tried.push((codec.name(), encoder.events.is_some()));
            round_trip(encoder, decoder, 320, 192);
        }
        eprintln!("round trips (codec, hardware): {tried:?}");
    }

    /// The GPU's HEVC encoder's 1080p stream decodes (Qualcomm's splits it
    /// into uneven tile columns, which only the GPU decoder takes).
    #[test]
    #[ignore = "needs a GPU that encodes and decodes HEVC; run alone"]
    fn hardware_hevc_survives_at_1080p() {
        let (w, h) = (1920, 1080);
        let encoder = Encoder::new(Codec::Hevc, w, h, 30, 4_000_000, true).unwrap();
        assert!(encoder.events.is_some(), "no hardware HEVC encoder");
        round_trip(encoder, Decoder::new(Codec::Hevc, w, h).unwrap(), w, h);
    }

    /// Frame `n` of a grey picture with a bright square moving across it.
    fn moving(w: u32, h: u32, n: usize) -> Vec<u8> {
        (0..(w * h) as usize)
            .flat_map(|i| {
                let (x, y) = (i % w as usize, i / w as usize);
                let on = (x + 300 - n * 8 % 300) % 300 < 40 && (60..120).contains(&y);
                if on {
                    [240u8, 240, 240, 255]
                } else {
                    [90, 90, 90, 255]
                }
            })
            .collect()
    }

    /// Gives the encoder one BGRA picture of `w`×`h`.
    fn give(e: &mut Encoder, bgra: &[u8], w: u32, h: u32) {
        e.picture(video::Picture {
            bgra,
            width: w as usize,
            height: h as usize,
            stride: w as usize * 4,
        });
    }

    /// The H.264 or HEVC encoders this machine has, each with whether it is
    /// the GPU's: that one after the trial a stream gives it (left out when
    /// it fails it), and the software one.
    fn encoders(codec: Codec, w: u32, h: u32) -> Vec<(bool, Encoder)> {
        startup().expect("Media Foundation");
        let mut found = Vec::new();
        for hardware in [true, false] {
            if let Some(t) = find_transform(
                MFT_CATEGORY_VIDEO_ENCODER,
                hardware,
                MFVideoFormat_NV12,
                codec.subtype(),
            ) && let Ok(mut e) = Encoder::open(t, codec, w, h, 30, 4_000_000, hardware)
                && (!hardware || e.works())
            {
                found.push((hardware, e));
            }
        }
        found
    }

    /// Wakes the display and keeps it on while it lives: the GPU's
    /// encoders give nothing while it is off (see the test below).
    struct DisplayOn;

    impl DisplayOn {
        fn new() -> DisplayOn {
            use windows::Win32::System::Power::{
                ES_CONTINUOUS, ES_DISPLAY_REQUIRED, SetThreadExecutionState,
            };
            // SAFETY: execution states, no pointers.
            unsafe {
                SetThreadExecutionState(ES_DISPLAY_REQUIRED);
                SetThreadExecutionState(ES_CONTINUOUS | ES_DISPLAY_REQUIRED);
            }
            std::thread::sleep(std::time::Duration::from_secs(3));
            DisplayOn
        }
    }

    impl Drop for DisplayOn {
        fn drop(&mut self) {
            use windows::Win32::System::Power::{ES_CONTINUOUS, SetThreadExecutionState};
            // SAFETY: an execution state, no pointers.
            unsafe { SetThreadExecutionState(ES_CONTINUOUS) };
        }
    }

    /// The unit syntax of an H.264 or HEVC stream.
    fn syntax(codec: Codec) -> crate::annexb::Syntax {
        match codec {
            Codec::Hevc => crate::annexb::Syntax::Hevc,
            _ => crate::annexb::Syntax::H264,
        }
    }

    /// Every key frame of every H.264 and HEVC encoder here carries its
    /// parameter sets, so a decoder that missed the stream's first key frame
    /// opens on the next one, as the viewer expects (true of Qualcomm's and
    /// Microsoft's encoders, 2026-10-22, doc/en-us/platform-notes.md).
    #[test]
    #[ignore = "uses the GPU's encoders; run alone"]
    fn every_key_frame_carries_its_parameter_sets() {
        let _on = DisplayOn::new();
        let (w, h) = (1280u32, 720u32);
        for codec in [Codec::H264, Codec::Hevc] {
            let syntax = syntax(codec);
            for (hardware, mut e) in encoders(codec, w, h) {
                let what = format!("{} (GPU: {hardware})", codec.name());
                let mut stream = Vec::new();
                for n in 0..60usize {
                    give(&mut e, &moving(w, h, n), w, h);
                    stream.extend(e.encode(n % 20 == 0).unwrap());
                }
                let keys: Vec<usize> = (0..stream.len()).filter(|&i| stream[i].1).collect();
                assert!(keys.len() >= 2, "{what}: key frames {keys:?}");
                for &i in &keys {
                    assert!(
                        crate::annexb::units(&stream[i].0).any(|u| syntax.parameter_set(u)),
                        "{what}: key frame {i} without its parameter sets"
                    );
                }
                let mut d = Decoder::new(codec, w, h).expect("a decoder");
                let mut rgba = Vec::new();
                assert!(
                    stream[keys[1]..].iter().any(|(unit, _)| matches!(
                        d.decode(unit, w, h, &mut Sink::vec(&mut rgba)),
                        Ok(Some(_))
                    )),
                    "{what}: no picture from the second key frame"
                );
            }
        }
    }

    /// With the display on, the GPU's encoder answers every key frame asked
    /// for on a still screen after a dark start, fed as the capture loop
    /// feeds it (the last picture again while a key frame is asked for or
    /// frames are held). With the display off, Qualcomm's answered none, and
    /// none once the display was back either (2026-10-22,
    /// doc/en-us/platform-notes.md): the capture opens the GPU's encoder only
    /// with the display on and counts silence as a failure. The test wakes
    /// the display and keeps it on while it runs.
    #[test]
    #[ignore = "uses the GPU's encoders and keeps the display on; run alone"]
    fn the_gpu_encoder_answers_every_key_frame_with_the_display_on() {
        use std::time::{Duration, Instant};
        let _on = DisplayOn::new();
        let (w, h) = (1920u32, 1080u32);
        let black: Vec<u8> = [0u8, 0, 0, 255].repeat((w * h) as usize);
        for codec in [Codec::Hevc, Codec::H264] {
            let Some((_, mut e)) = encoders(codec, w, h).into_iter().find(|(gpu, _)| *gpu) else {
                eprintln!("skipped: no GPU encoder for {}", codec.name());
                continue;
            };
            for n in 0..10 {
                give(&mut e, &black, w, h);
                e.encode(n == 0).unwrap();
            }
            give(&mut e, &moving(w, h, 7), w, h);
            e.encode(false).unwrap();
            let (mut asked, mut answered) = (0, 0);
            let (mut pending, mut forced, mut held) = (false, None::<Instant>, 0);
            for i in 0..300usize {
                std::thread::sleep(Duration::from_millis(33));
                if i % 30 == 0 {
                    (pending, asked) = (true, asked + 1);
                }
                if !(pending || held > 0) {
                    continue;
                }
                let force =
                    pending && forced.is_none_or(|t| t.elapsed() >= Duration::from_millis(500));
                if force {
                    forced = Some(Instant::now());
                }
                let out = e.encode(force).unwrap();
                held = if out.is_empty() {
                    (held + 1).min(30)
                } else {
                    0
                };
                if pending && out.iter().any(|(_, key)| *key) {
                    (pending, forced, answered) = (false, None, answered + 1);
                }
            }
            assert_eq!(answered, asked, "{}: key frames answered", codec.name());
        }
    }

    /// A key frame that reaches a fresh decoder without its parameter sets
    /// is an error, for the viewer to ask for another, not a silent wait (a
    /// decoder that misses them would take every frame after and show
    /// nothing, for good); the whole key frame then starts it.
    #[test]
    fn a_key_frame_without_its_parameter_sets_is_an_error() {
        let (w, h) = (320u32, 192u32);
        let (Ok(mut e), Ok(mut d)) = (
            Encoder::new(Codec::H264, w, h, 30, 1_000_000, false),
            Decoder::new(Codec::H264, w, h),
        ) else {
            return eprintln!("skipped: no H.264 encoder or decoder");
        };
        give(&mut e, &moving(w, h, 0), w, h);
        let (key, _) = e
            .encode(true)
            .unwrap()
            .into_iter()
            .find(|(_, key)| *key)
            .expect("a key frame");
        let syntax = crate::annexb::Syntax::H264;
        let mut bare = Vec::new();
        for u in crate::annexb::units(&key).filter(|u| !syntax.parameter_set(u)) {
            crate::annexb::append_annexb(u, &mut bare);
        }
        let mut rgba = Vec::new();
        assert!(d.decode(&bare, w, h, &mut Sink::vec(&mut rgba)).is_err());
        let mut shown = d.decode(&key, w, h, &mut Sink::vec(&mut rgba)).unwrap();
        for n in 1..5 {
            give(&mut e, &moving(w, h, n), w, h);
            for (unit, _) in e.encode(false).unwrap() {
                shown = shown.or(d.decode(&unit, w, h, &mut Sink::vec(&mut rgba)).unwrap());
            }
        }
        assert_eq!(shown, Some((w, h)), "no picture after the whole key frame");
    }

    /// Carries 30 frames of a moving picture through, checking the last one.
    fn round_trip(mut encoder: Encoder, mut decoder: Decoder, w: u32, h: u32) {
        let mut rgba = Vec::new();
        let mut shown = None;
        for n in 0..30usize {
            give(&mut encoder, &moving(w, h, n), w, h);
            for (unit, _) in encoder.encode(n == 0).unwrap() {
                if let Some(size) = decoder
                    .decode(&unit, w, h, &mut Sink::vec(&mut rgba))
                    .unwrap()
                {
                    shown = Some(size);
                }
            }
        }
        assert_eq!(shown, Some((w, h)), "no picture came back");
        // The grey background is grey again (within codec loss).
        let corner = &rgba[..4];
        assert!(
            corner[..3].iter().all(|c| (*c as i32 - 90).abs() < 12),
            "{corner:?}"
        );
        // Nothing is allocated per frame: the pictures went into the same
        // few input samples (regression: a new buffer for every frame).
        assert!(
            encoder.inputs.len() <= INPUTS,
            "{} input samples",
            encoder.inputs.len()
        );
    }
}

#[cfg(test)]
mod latency {
    use super::*;

    /// How many frames the encoder takes before its first output: each one
    /// held is a frame period of added latency.
    #[test]
    fn the_encoder_answers_within_two_frames() {
        let (w, h) = (640u32, 360u32);
        let Ok(mut e) = Encoder::new(Codec::H264, w, h, 30, 2_000_000, true) else {
            return eprintln!("skipped: no encoder");
        };
        let mut n = 0;
        let first = loop {
            n += 1;
            let bgra: Vec<u8> = (0..(w * h * 4) as usize)
                .map(|i| (i + n * 7) as u8)
                .collect();
            e.picture(crate::video::Picture {
                bgra: &bgra,
                width: w as usize,
                height: h as usize,
                stride: w as usize * 4,
            });
            if !e.encode(n == 1).unwrap().is_empty() || n == 60 {
                break n;
            }
        };
        eprintln!(
            "first output after {first} frames (hardware: {})",
            e.events.is_some()
        );
        assert!(first <= 2, "the encoder holds {first} frames");
    }
}
