//! macOS (doc/en-us/computer-use.md): the displays through Core Graphics
//! (in points, the unit of its global coordinates), the screen through
//! ScreenCaptureKit with Kyokai's own windows left out, the pointer, and
//! the privacy permissions capture and input need.

use crate::ai::desktop::{Desktop, Frame};
use crate::input::{Area, Event, Guard, INJECTED_TAG, LocalInput, Mods, PointerAction, lock_for};
use crate::video::{Display, Got, Grab, MAX_FPS, Take, order};
use block2::RcBlock;
use dispatch2::DispatchQueue;
use objc2::rc::Retained;
use objc2::runtime::ProtocolObject;
use objc2::{AllocAnyThread, DefinedClass, define_class, msg_send};
use objc2_application_services::{
    AXIsProcessTrusted, AXIsProcessTrustedWithOptions, kAXTrustedCheckOptionPrompt,
};
use objc2_core_foundation::{
    CFBoolean, CFDictionary, CFMachPort, CFNumber, CFRetained, CFRunLoop, CFString, CFType,
    CGPoint, CGRect, kCFRunLoopCommonModes, kCFRunLoopDefaultMode,
};
use objc2_core_graphics::{
    CGDirectDisplayID, CGDisplayBounds, CGDisplayCopyDisplayMode, CGDisplayIsAsleep,
    CGDisplayIsMain, CGDisplayMirrorsDisplay, CGDisplayMode, CGError, CGEvent, CGEventField,
    CGEventFlags, CGEventMask, CGEventSource, CGEventSourceStateID, CGEventTapLocation,
    CGEventTapOptions, CGEventTapPlacement, CGEventTapProxy, CGEventType, CGGetActiveDisplayList,
    CGGetOnlineDisplayList, CGKeyCode, CGMainDisplayID, CGMouseButton,
    CGPreflightListenEventAccess, CGPreflightScreenCaptureAccess,
    CGRectMakeWithDictionaryRepresentation, CGRequestListenEventAccess,
    CGRequestScreenCaptureAccess, CGScrollEventUnit, CGSessionCopyCurrentDictionary,
    CGWindowListCopyWindowInfo, CGWindowListOption, kCGWindowBounds, kCGWindowLayer,
    kCGWindowOwnerPID,
};
use objc2_core_media::{CMSampleBuffer, CMTime, CMTimeFlags};
use objc2_core_video::{
    CVPixelBufferGetBaseAddress, CVPixelBufferGetBytesPerRow, CVPixelBufferGetHeight,
    CVPixelBufferGetWidth, CVPixelBufferLockBaseAddress, CVPixelBufferLockFlags,
    CVPixelBufferUnlockBaseAddress, kCVPixelFormatType_32BGRA, kCVReturnSuccess,
};
use objc2_foundation::{NSArray, NSError, NSObject, NSObjectProtocol, NSString};
use objc2_screen_capture_kit::{
    SCContentFilter, SCRunningApplication, SCShareableContent, SCStream, SCStreamConfiguration,
    SCStreamDelegate, SCStreamOutput, SCStreamOutputType,
};
use serde::Serialize;
use std::collections::BTreeSet;
use std::ffi::c_void;
use std::ptr::NonNull;
use std::sync::atomic::{AtomicBool, AtomicPtr, Ordering};
use std::sync::mpsc::sync_channel;
use std::sync::{Arc, Condvar, Mutex};
use std::time::{Duration, Instant};

/// The app's bundle identifier (mygo.json): its windows are left out of
/// every capture.
const BUNDLE_ID: &str = "com.yuanzhe.kyokai";
/// How long ScreenCaptureKit may take to answer a request.
const WAIT: Duration = Duration::from_secs(5);
/// Displays listed at most.
const MAX_DISPLAYS: usize = 16;

/// The privacy permissions Kyokai needs here, as granted now.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, serde::Deserialize)]
pub struct Permissions {
    /// Screen Recording: capture.
    pub screen: bool,
    /// Accessibility: injecting input.
    pub accessibility: bool,
    /// Input Monitoring: the listen-only tap that notices the host user's
    /// own keyboard and mouse (and the emergency stop).
    pub input_monitoring: bool,
    /// The Keychain item that keeps the secrets' key was not refused.
    pub keychain: bool,
}

/// What this process may do now; `keychain` says whether the secrets
/// store opened without a refusal.
/// Notes: a Screen Recording grant counts only after the app restarts.
pub fn permissions(keychain: bool) -> Permissions {
    Permissions {
        keychain,
        screen: CGPreflightScreenCaptureAccess(),
        // SAFETY: a plain query.
        accessibility: unsafe { AXIsProcessTrusted() },
        input_monitoring: CGPreflightListenEventAccess(),
    }
}

/// Asks macOS for a permission (`screen`, `accessibility` or
/// `input-monitoring`): it shows its prompt, or for a permission asked
/// before, nothing (System Settings grants it then).
/// Returns: whether it is granted now.
pub fn request(name: &str) -> Result<bool, String> {
    match name {
        "screen" => Ok(CGRequestScreenCaptureAccess()),
        "accessibility" => {
            // SAFETY: an immutable constant of the framework.
            let key: &CFString = unsafe { kAXTrustedCheckOptionPrompt };
            let options = CFDictionary::from_slices(&[key], &[CFBoolean::new(true)]);
            // SAFETY: the options dictionary maps the prompt key to a boolean.
            Ok(unsafe { AXIsProcessTrustedWithOptions(Some(options.as_ref())) })
        }
        "input-monitoring" => Ok(CGRequestListenEventAccess()),
        "microphone" => Ok(microphone()),
        _ => Err("unknown permission".into()),
    }
}

// AVFoundation, for the Microphone permission (AVCaptureDevice).
#[link(name = "AVFoundation", kind = "framework")]
unsafe extern "C" {}

/// Whether this process may use the microphone (and other sound inputs);
/// asks macOS when it has not been asked yet.
/// Returns: true when granted now (an answer to the prompt comes later).
fn microphone() -> bool {
    let Some(class) = objc2::runtime::AnyClass::get(c"AVCaptureDevice") else {
        return false;
    };
    // AVMediaTypeAudio.
    let audio = NSString::from_str("soun");
    // SAFETY: a class method of AVCaptureDevice taking a media type.
    let status: isize = unsafe { msg_send![class, authorizationStatusForMediaType: &*audio] };
    // 0: not asked yet, 3: allowed.
    if status == 0 {
        let done = RcBlock::new(|_: objc2::runtime::Bool| {});
        // SAFETY: a class method taking a media type and a block that
        // receives the answer.
        let () = unsafe {
            msg_send![class, requestAccessForMediaType: &*audio, completionHandler: &*done]
        };
    }
    status == 3
}

/// The ids of the active displays.
fn active() -> Vec<CGDirectDisplayID> {
    let mut ids = [0 as CGDirectDisplayID; MAX_DISPLAYS];
    let mut n = 0u32;
    // SAFETY: `ids` has room for MAX_DISPLAYS ids and `n` receives how many
    // were written.
    let err = unsafe { CGGetActiveDisplayList(MAX_DISPLAYS as u32, ids.as_mut_ptr(), &mut n) };
    if err != CGError::Success {
        return Vec::new();
    }
    ids[..(n as usize).min(MAX_DISPLAYS)].to_vec()
}

/// Whether the displays are asleep: the main display sleeps, or a display
/// is connected while none is active (a sleeping display leaves the active
/// list, so a stream opened then finds none).
pub fn asleep() -> bool {
    if CGDisplayIsAsleep(CGMainDisplayID()) {
        return true;
    }
    let mut ids = [0 as CGDirectDisplayID; MAX_DISPLAYS];
    let mut n = 0u32;
    // SAFETY: `ids` has room for MAX_DISPLAYS ids and `n` receives how many
    // were written.
    let err = unsafe { CGGetOnlineDisplayList(MAX_DISPLAYS as u32, ids.as_mut_ptr(), &mut n) };
    err == CGError::Success && n > 0 && active().is_empty()
}

/// A display's place in global coordinates (points, top left at the main
/// display's top left).
fn bounds(id: CGDirectDisplayID) -> Display {
    let b = CGDisplayBounds(id);
    Display {
        x: b.origin.x.round() as i32,
        y: b.origin.y.round() as i32,
        width: b.size.width.round() as u32,
        height: b.size.height.round() as u32,
        primary: CGDisplayIsMain(id),
    }
}

/// An active display as display lookups weigh it: its id, its place, and
/// the display it mirrors (0 when none).
#[derive(Clone, Copy, Debug)]
struct Seen {
    id: CGDirectDisplayID,
    at: Display,
    mirrors: CGDirectDisplayID,
}

/// The active displays with their places and mirror masters.
fn seen() -> Vec<Seen> {
    active()
        .into_iter()
        .map(|id| Seen {
            id,
            at: bounds(id),
            mirrors: CGDisplayMirrorsDisplay(id),
        })
        .collect()
}

/// The displays to show and capture: a display that mirrors another one in
/// the list is left out, its picture being the other's (a physical display
/// mirroring the session's virtual Retina display shares its place).
fn shown(list: &[Seen]) -> impl Iterator<Item = &Seen> {
    list.iter()
        .filter(|s| s.mirrors == 0 || !list.iter().any(|o| o.id == s.mirrors))
}

/// The active displays, in the viewer's order.
pub fn displays() -> Vec<Display> {
    let list = seen();
    let mut out: Vec<Display> = shown(&list).map(|s| s.at).collect();
    order(&mut out);
    out
}

/// Returns the bounds of `id` if it is currently among the active displays.
pub(crate) fn display_by_id(id: CGDirectDisplayID) -> Option<Display> {
    active().into_iter().find(|&a| a == id).map(bounds)
}

/// The virtual Retina display this process made for a session
/// (display_mode.rs): its id and the backing pixels it was set to.
static VIRTUAL: Mutex<Option<(CGDirectDisplayID, u32, u32)>> = Mutex::new(None);

/// Records the session's virtual Retina display, `None` once it is gone, so
/// that capture finds it among displays sharing its place and knows its
/// backing pixels while it masters a mirror set.
pub(crate) fn set_virtual(virt: Option<(CGDirectDisplayID, u32, u32)>) {
    if let Ok(mut v) = VIRTUAL.lock() {
        *v = virt;
    }
}

/// The session's virtual Retina display, if there is one.
fn virtual_display() -> Option<(CGDirectDisplayID, u32, u32)> {
    VIRTUAL.lock().ok().and_then(|v| *v)
}

/// The id of the display at `d`'s place.
fn display_id(d: Display) -> Option<CGDirectDisplayID> {
    pick_display(&seen(), d, virtual_display().map(|v| v.0))
}

/// Which of `list` is the display wanted at `want`'s place: of those there,
/// the session's virtual display (`virt`) first, then one of the same size,
/// then one that mirrors no other, then the first listed.
/// Notes: regression: the first display at the place was taken, and with
/// the physical display mirroring the virtual one both sit at (0, 0).
fn pick_display(
    list: &[Seen],
    want: Display,
    virt: Option<CGDirectDisplayID>,
) -> Option<CGDirectDisplayID> {
    list.iter()
        .filter(|s| (s.at.x, s.at.y) == (want.x, want.y))
        .min_by_key(|s| {
            (
                Some(s.id) != virt,
                (s.at.width, s.at.height) != (want.width, want.height),
                s.mirrors != 0,
            )
        })
        .map(|s| s.id)
}

/// A display's current mode in pixels, or `None` when Core Graphics gives
/// none (the master of a mirror set may have no mode of its own).
fn mode_pixels(id: CGDirectDisplayID) -> Option<(u32, u32)> {
    let mode = CGDisplayCopyDisplayMode(id);
    let (w, h) = (
        CGDisplayMode::pixel_width(mode.as_deref()),
        CGDisplayMode::pixel_height(mode.as_deref()),
    );
    (w > 0 && h > 0).then_some((w as u32, h as u32))
}

/// The mode of a display that mirrors `id`, in pixels.
fn follower_pixels(id: CGDirectDisplayID) -> Option<(u32, u32)> {
    let mut ids = [0 as CGDirectDisplayID; MAX_DISPLAYS];
    let mut n = 0u32;
    // SAFETY: `ids` has room for MAX_DISPLAYS ids and `n` receives how many
    // were written.
    let err = unsafe { CGGetOnlineDisplayList(MAX_DISPLAYS as u32, ids.as_mut_ptr(), &mut n) };
    if err != CGError::Success {
        return None;
    }
    ids[..(n as usize).min(MAX_DISPLAYS)]
        .iter()
        .filter(|&&o| o != id && CGDisplayMirrorsDisplay(o) == id)
        .find_map(|&o| mode_pixels(o))
}

/// A display's size in pixels (twice its points on a Retina display).
fn pixel_size(id: CGDirectDisplayID, points: Display) -> (u32, u32) {
    let virt = virtual_display().filter(|v| v.0 == id).map(|v| (v.1, v.2));
    backing_pixels(mode_pixels(id), virt, || follower_pixels(id), points)
}

/// A display's backing pixels from what is known of it: its own mode, else
/// the size the session's virtual display was set to, else the mode of a
/// display mirroring it, else its points.
/// Notes: regression: a virtual Retina display mastering a mirror set has
/// no mode, and its points (half its pixels) were captured.
fn backing_pixels(
    own: Option<(u32, u32)>,
    virt: Option<(u32, u32)>,
    follower: impl FnOnce() -> Option<(u32, u32)>,
    points: Display,
) -> (u32, u32) {
    own.or(virt)
        .or_else(follower)
        .unwrap_or((points.width, points.height))
}

/// Where the pointer is, as fractions of the main display (outside 0–1 on
/// another display).
pub fn pointer() -> Option<(f32, f32)> {
    if let Some(link) = crate::agent::link() {
        return link.pointer(None);
    }
    let main = displays().into_iter().find(|d| d.primary)?;
    pointer_in(Area {
        x: main.x,
        y: main.y,
        width: main.width,
        height: main.height,
    })
}

/// Where the pointer is, as fractions of `area` (points; outside 0–1
/// elsewhere).
pub fn pointer_in(area: Area) -> Option<(f32, f32)> {
    if let Some(link) = crate::agent::link() {
        return link.pointer(Some(area));
    }
    let event = CGEvent::new(None)?;
    let at = CGEvent::location(Some(&event));
    Some((
        ((at.x - area.x as f64) / area.width.max(1) as f64) as f32,
        ((at.y - area.y as f64) / area.height.max(1) as f64) as f32,
    ))
}

/// An error a framework call handed back, in words.
fn error_text(error: *mut NSError, otherwise: &str) -> String {
    // SAFETY: the error, when not null, is valid for the callback's
    // duration.
    match unsafe { error.as_ref() } {
        Some(e) => e.localizedDescription().to_string(),
        None => otherwise.into(),
    }
}

/// A snapshot of what can be captured, handed from ScreenCaptureKit's
/// queue to the thread that waits for it.
struct Content(Retained<SCShareableContent>);

// SAFETY: the snapshot is immutable; the waiting thread only reads it after
// the callback handed it over.
unsafe impl Send for Content {}

/// The displays and applications that can be captured now.
/// Returns: an error without the Screen Recording permission, at once: asking
/// ScreenCaptureKit then may show macOS's prompt and leave its answer
/// pending past `WAIT`.
fn shareable() -> Result<Retained<SCShareableContent>, String> {
    if !CGPreflightScreenCaptureAccess() {
        return Err("capturing the screen needs the Screen Recording permission".into());
    }
    let (tx, rx) = sync_channel(1);
    let done = RcBlock::new(
        move |content: *mut SCShareableContent, error: *mut NSError| {
            // SAFETY: `content` is null or valid for the callback; retaining it
            // keeps it past the call.
            let got = unsafe { Retained::retain(content) }
                .map(Content)
                .ok_or_else(|| error_text(error, "nothing can be captured"));
            let _ = tx.try_send(got);
        },
    );
    // SAFETY: the handler is a block of the expected signature.
    unsafe { SCShareableContent::getShareableContentWithCompletionHandler(&done) };
    rx.recv_timeout(WAIT)
        .map_err(|_| "ScreenCaptureKit did not answer".to_string())?
        .map(|c| c.0)
}

/// Runs a ScreenCaptureKit call that reports back through a completion
/// handler, and waits for it.
fn finished(call: impl FnOnce(&block2::DynBlock<dyn Fn(*mut NSError)>)) -> Result<(), String> {
    let (tx, rx) = sync_channel(1);
    let done = RcBlock::new(move |error: *mut NSError| {
        let result = if error.is_null() {
            Ok(())
        } else {
            Err(error_text(error, ""))
        };
        let _ = tx.try_send(result);
    });
    call(&done);
    rx.recv_timeout(WAIT)
        .map_err(|_| "ScreenCaptureKit did not answer".to_string())?
}

/// How long dropping a stream waits for ScreenCaptureKit to let go of it.
const STOP_WAIT: Duration = Duration::from_secs(2);

/// Stops a stream: removes its output, so that no more pictures or sound
/// arrive, then stops it and waits up to `STOP_WAIT` for the answer.
/// Side effects: the completion block keeps the stream and the output alive
/// until ScreenCaptureKit answers, even after the wait gave up (regression
/// candidate: a stream released while stopping, or still starting, called
/// into freed objects).
fn stop(
    stream: &Retained<SCStream>,
    output: Retained<ProtocolObject<dyn SCStreamOutput>>,
    kind: SCStreamOutputType,
) {
    // SAFETY: the output was added for `kind`; an error (it was never
    // added, the stream already ended) leaves nothing to remove.
    if let Err(e) = unsafe { stream.removeStreamOutput_type_error(&output, kind) } {
        log::info!("removing a stream's output: {}", e.localizedDescription());
    }
    let (tx, rx) = sync_channel(1);
    let keep = (stream.clone(), output);
    let done = RcBlock::new(move |_: *mut NSError| {
        let _ = &keep;
        let _ = tx.try_send(());
    });
    // SAFETY: the handler is a block of the expected signature; an error
    // (the stream never started) is the same as stopped.
    unsafe { stream.stopCaptureWithCompletionHandler(Some(&done)) };
    if rx.recv_timeout(STOP_WAIT).is_err() {
        log::info!("ScreenCaptureKit did not answer the stop");
    }
}

/// The newest picture of a stream.
#[derive(Default)]
struct Latest {
    bgra: Vec<u8>,
    width: usize,
    height: usize,
    stride: usize,
    /// Counts the pictures; the reader knows which it took.
    seq: u64,
    /// The stream stopped (the display went away, the permission was
    /// taken back).
    stopped: bool,
}

/// What the stream's callbacks and the capture thread share.
#[derive(Default)]
struct Shared {
    latest: Mutex<Latest>,
    ready: Condvar,
}

impl Shared {
    /// Copies a sample buffer's picture as the newest one.
    /// Notes: idle frames (an unchanged screen) carry no picture.
    fn take(&self, sample: &CMSampleBuffer) {
        // SAFETY: the sample buffer is valid for the callback.
        let Some(pixels) = (unsafe { sample.image_buffer() }) else {
            return;
        };
        let lock = CVPixelBufferLockFlags::ReadOnly;
        // SAFETY: locks a valid pixel buffer for reading.
        if unsafe { CVPixelBufferLockBaseAddress(&pixels, lock) } != kCVReturnSuccess {
            return;
        }
        let (width, height) = (
            CVPixelBufferGetWidth(&pixels),
            CVPixelBufferGetHeight(&pixels),
        );
        let stride = CVPixelBufferGetBytesPerRow(&pixels);
        let base = CVPixelBufferGetBaseAddress(&pixels) as *const u8;
        if !base.is_null()
            && let Ok(mut l) = self.latest.lock()
        {
            // SAFETY: while the buffer is locked, `base` points at `height`
            // rows of `stride` bytes.
            let rows = unsafe { std::slice::from_raw_parts(base, stride * height) };
            // Reuses the buffer: nothing allocates once the size settled.
            l.bgra.clear();
            l.bgra.extend_from_slice(rows);
            (l.width, l.height, l.stride) = (width, height, stride);
            l.seq += 1;
        }
        // SAFETY: balances the lock above.
        unsafe { CVPixelBufferUnlockBaseAddress(&pixels, lock) };
        self.ready.notify_all();
    }

    /// Marks the stream as stopped.
    fn stop(&self) {
        if let Ok(mut l) = self.latest.lock() {
            l.stopped = true;
        }
        self.ready.notify_all();
    }
}

define_class!(
    // SAFETY: NSObject has no subclassing requirements, and `Output` has
    // no Drop logic beyond its ivars.
    #[unsafe(super(NSObject))]
    #[name = "KyokaiStreamOutput"]
    #[ivars = Arc<Shared>]
    /// Receives a stream's pictures and its end.
    struct Output;

    unsafe impl NSObjectProtocol for Output {}

    unsafe impl SCStreamOutput for Output {
        #[unsafe(method(stream:didOutputSampleBuffer:ofType:))]
        fn stream_did_output(
            &self,
            _stream: &SCStream,
            sample: &CMSampleBuffer,
            kind: SCStreamOutputType,
        ) {
            if kind == SCStreamOutputType::Screen {
                crate::guarded(|| self.ivars().take(sample));
            }
        }
    }

    unsafe impl SCStreamDelegate for Output {
        #[unsafe(method(stream:didStopWithError:))]
        fn stream_did_stop(&self, _stream: &SCStream, error: &NSError) {
            log::info!(
                "the screen stream stopped: {} ({} {})",
                error.localizedDescription(),
                error.domain(),
                error.code()
            );
            crate::guarded(|| self.ivars().stop());
        }
    }
);

impl Output {
    fn new(shared: Arc<Shared>) -> Retained<Self> {
        let this = Self::alloc().set_ivars(shared);
        // SAFETY: NSObject's init on a freshly allocated object.
        unsafe { msg_send![super(this), init] }
    }
}

/// A display through a ScreenCaptureKit stream, without the pointer (the
/// viewer draws it) and without Kyokai's windows unless the host user lets
/// capture see them.
pub struct Capture {
    stream: Retained<SCStream>,
    _output: Retained<Output>,
    shared: Arc<Shared>,
    /// The last picture taken.
    seen: u64,
    /// Whether the stream's filter shows Kyokai's windows.
    show: bool,
}

/// Whether captures leave an application's windows out: Kyokai's own (this
/// process or the app, by its bundle) while the host user hides them.
fn left_out(pid: i32, bundle: &str, own: i32, show_kyokai: bool) -> bool {
    !show_kyokai && (pid == own || bundle == BUNDLE_ID)
}

/// The filter of a display's stream: the display without the applications
/// `left_out` names.
/// Returns: an error without the Screen Recording permission.
fn filter(id: CGDirectDisplayID, show_kyokai: bool) -> Result<Retained<SCContentFilter>, String> {
    let content = shareable()?;
    // SAFETY: plain reads of the snapshot.
    let display = unsafe { content.displays() }
        .iter()
        .find(|d| unsafe { d.displayID() } == id)
        .ok_or("the display cannot be captured")?;
    let own = std::process::id() as i32;
    // SAFETY: plain reads of the snapshot.
    let hidden: Vec<Retained<SCRunningApplication>> = unsafe { content.applications() }
        .iter()
        .filter(|a| {
            // Read as optional: a program without a bundle (a command-line
            // tool with a window) has none, and the generated binding
            // panics on nil.
            // SAFETY: `bundleIdentifier` takes no arguments and returns a
            // nullable NSString.
            let bundle: Option<Retained<NSString>> = unsafe { msg_send![&**a, bundleIdentifier] };
            let bundle = bundle.map(|b| b.to_string()).unwrap_or_default();
            // SAFETY: a plain read of the snapshot.
            left_out(unsafe { a.processID() }, &bundle, own, show_kyokai)
        })
        .collect();
    // SAFETY: a filter of a display of the snapshot, without those
    // applications' windows.
    Ok(unsafe {
        SCContentFilter::initWithDisplay_excludingApplications_exceptingWindows(
            SCContentFilter::alloc(),
            &display,
            &NSArray::from_retained_slice(&hidden),
            &NSArray::new(),
        )
    })
}

impl Grab for Capture {
    /// Opens `want` at its backing pixels, the larger of what Core Graphics
    /// and the stream's filter say, within the `short` ceiling.
    fn open(want: Display, short: u32) -> Result<(Self, u32, u32), String> {
        let id = display_id(want).ok_or("the display is gone")?;
        let show = crate::video::show_kyokai();
        let filter = filter(id, show)?;
        let (pw, ph) = larger(pixel_size(id, want), filter_pixels(&filter));
        let (w, h) = crate::video::fit_short(pw, ph, short);
        log::debug!(
            "mac: capture display {id} points={}x{} pixels={pw}x{ph} stream={w}x{h}",
            want.width,
            want.height
        );
        Ok((Capture::run(filter, show, w, h)?, w, h))
    }

    fn frame(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got {
        self.next(timeout, take)
    }
}

/// The backing pixels ScreenCaptureKit gives a filter's content: its points
/// times its pixels per point (macOS 14 and later), or `None` earlier.
fn filter_pixels(filter: &SCContentFilter) -> Option<(u32, u32)> {
    // SAFETY: `respondsToSelector:` takes a selector and returns a BOOL.
    let can: objc2::runtime::Bool =
        unsafe { msg_send![filter, respondsToSelector: objc2::sel!(pointPixelScale)] };
    if !can.as_bool() {
        return None;
    }
    // SAFETY: plain reads of the filter; both exist where `pointPixelScale`
    // does (macOS 14).
    let (scale, rect) = unsafe { (filter.pointPixelScale(), filter.contentRect()) };
    let w = (rect.size.width * f64::from(scale)).round();
    let h = (rect.size.height * f64::from(scale)).round();
    (w >= 1.0 && h >= 1.0).then_some((w as u32, h as u32))
}

/// The larger by area of a display's pixels and those its filter reports.
fn larger(pixels: (u32, u32), filter: Option<(u32, u32)>) -> (u32, u32) {
    match filter {
        Some(f) if u64::from(f.0) * u64::from(f.1) > u64::from(pixels.0) * u64::from(pixels.1) => f,
        _ => pixels,
    }
}

impl Capture {
    /// Starts a stream of `want` scaled to `w`×`h` pixels.
    /// Returns: an error without the Screen Recording permission.
    fn start(want: Display, w: u32, h: u32) -> Result<Capture, String> {
        let id = display_id(want).ok_or("the display is gone")?;
        let show = crate::video::show_kyokai();
        Capture::run(filter(id, show)?, show, w, h)
    }

    /// Starts a stream of `filter`'s display scaled to `w`×`h` pixels;
    /// `show` is whether the filter shows Kyokai's windows.
    fn run(
        filter: Retained<SCContentFilter>,
        show: bool,
        w: u32,
        h: u32,
    ) -> Result<Capture, String> {
        // SAFETY: plain setters of a new configuration.
        let config = unsafe {
            let config = SCStreamConfiguration::new();
            config.setWidth(w as usize);
            config.setHeight(h as usize);
            config.setPixelFormat(kCVPixelFormatType_32BGRA);
            config.setMinimumFrameInterval(CMTime {
                value: 1,
                timescale: MAX_FPS as i32,
                flags: CMTimeFlags::Valid,
                epoch: 0,
            });
            config.setShowsCursor(false);
            config.setQueueDepth(3);
            config
        };
        let shared = Arc::new(Shared::default());
        let output = Output::new(shared.clone());
        // SAFETY: the stream keeps the delegate weakly; `Capture` holds it
        // for the stream's life.
        let stream = unsafe {
            SCStream::initWithFilter_configuration_delegate(
                SCStream::alloc(),
                &filter,
                &config,
                Some(ProtocolObject::from_ref(&*output)),
            )
        };
        let queue = DispatchQueue::new("com.yuanzhe.kyokai.capture", None);
        // SAFETY: the output lives as long as the stream (both in `Capture`);
        // the serial queue runs its callbacks.
        unsafe {
            stream.addStreamOutput_type_sampleHandlerQueue_error(
                ProtocolObject::from_ref(&*output),
                SCStreamOutputType::Screen,
                Some(&queue),
            )
        }
        .map_err(|e| e.localizedDescription().to_string())?;
        let started = finished(|done| {
            // SAFETY: the handler is a block of the expected signature.
            unsafe { stream.startCaptureWithCompletionHandler(Some(done)) }
        });
        if let Err(e) = started {
            // A start that did not answer in time may still come: stop it.
            let output = ProtocolObject::from_retained(output);
            stop(&stream, output, SCStreamOutputType::Screen);
            return Err(e);
        }
        Ok(Capture {
            stream,
            _output: output,
            shared,
            seen: 0,
            show,
        })
    }

    /// Waits up to `timeout` for a picture newer than the last one taken.
    /// Returns: `Got::Lost` once the host user changed whether capture sees
    /// Kyokai's windows, so that the capture loop opens the display again,
    /// with the new filter from the start, as it does when Kyokai starts
    /// (regression: the running stream's filter was updated once, and when
    /// that did not take, Kyokai stayed hidden after the switch was off).
    fn next(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got {
        if crate::video::show_kyokai() != self.show {
            return Got::Lost;
        }
        let seen = self.seen;
        let Ok(latest) = self.shared.latest.lock() else {
            return Got::Lost;
        };
        let Ok((l, _)) = self
            .shared
            .ready
            .wait_timeout_while(latest, timeout, |l| l.seq == seen && !l.stopped)
        else {
            return Got::Lost;
        };
        if l.stopped {
            return Got::Lost;
        }
        if l.seq == seen {
            return Got::Nothing;
        }
        self.seen = l.seq;
        take(&l.bgra, l.width, l.height, l.stride);
        Got::Picture
    }
}

impl Drop for Capture {
    fn drop(&mut self) {
        let output = ProtocolObject::from_retained(self._output.clone());
        stop(&self.stream, output, SCStreamOutputType::Screen);
    }
}

define_class!(
    // SAFETY: NSObject has no subclassing requirements, and `SoundOutput`
    // has no Drop logic beyond its ivars.
    #[unsafe(super(NSObject))]
    #[name = "KyokaiSoundOutput"]
    #[ivars = Sound]
    /// Receives a stream's sound and its end.
    struct SoundOutput;

    unsafe impl NSObjectProtocol for SoundOutput {}

    unsafe impl SCStreamOutput for SoundOutput {
        #[unsafe(method(stream:didOutputSampleBuffer:ofType:))]
        fn stream_did_output(
            &self,
            _stream: &SCStream,
            sample: &CMSampleBuffer,
            kind: SCStreamOutputType,
        ) {
            if kind == SCStreamOutputType::Audio {
                crate::guarded(|| take_sound(sample, &self.ivars().pcm));
            }
        }
    }

    unsafe impl SCStreamDelegate for SoundOutput {
        #[unsafe(method(stream:didStopWithError:))]
        fn stream_did_stop(&self, _stream: &SCStream, error: &NSError) {
            log::info!(
                "the sound stream stopped: {} ({} {})",
                error.localizedDescription(),
                error.domain(),
                error.code()
            );
            self.ivars().stopped.store(true, Ordering::Relaxed);
        }
    }
);

/// What a sound stream's callbacks share with its `AudioCapture`.
struct Sound {
    pcm: Arc<crate::audio::Pcm>,
    /// The stream stopped by itself (the display slept or went away).
    stopped: AtomicBool,
}

impl SoundOutput {
    fn new(pcm: Arc<crate::audio::Pcm>) -> Retained<Self> {
        let this = Self::alloc().set_ivars(Sound {
            pcm,
            stopped: AtomicBool::new(false),
        });
        // SAFETY: NSObject's init on a freshly allocated object.
        unsafe { msg_send![super(this), init] }
    }
}

/// Copies one buffer of a sound stream into `pcm`: 32-bit floats at 48 kHz,
/// the channels one after the other (or interleaved), as the stream's
/// configuration asks.
fn take_sound(sample: &CMSampleBuffer, pcm: &crate::audio::Pcm) {
    // SAFETY: plain reads of a valid sample buffer.
    let (frames, block) = unsafe { (sample.num_samples().max(0) as usize, sample.data_buffer()) };
    let Some(block) = block else {
        return;
    };
    // SAFETY: a plain read of the block buffer.
    let len = unsafe { block.data_length() };
    if frames == 0 || len % (frames * 4) != 0 {
        return;
    }
    let channels = len / (frames * 4);
    let mut raw = vec![0f32; frames * channels];
    // SAFETY: `raw` holds `len` bytes.
    if unsafe { block.copy_data_bytes(0, len, NonNull::new(raw.as_mut_ptr().cast()).expect("vec")) }
        != 0
    {
        return;
    }
    // ScreenCaptureKit gives each channel's samples in turn.
    let interleaved: Vec<f32> = (0..frames)
        .flat_map(|i| (0..channels).map(move |c| (i, c)))
        .map(|(i, c)| raw[c * frames + i])
        .collect();
    pcm.push(&interleaved, channels, crate::opus::RATE as u32);
}

/// What the computer plays, through a ScreenCaptureKit stream of the main
/// display that carries only sound (Kyokai's own left out).
pub struct AudioCapture {
    stream: Retained<SCStream>,
    _output: Retained<SoundOutput>,
}

// SAFETY: the capture is only started and then stopped (on drop), never
// used from two threads at once; ScreenCaptureKit streams may be stopped
// from any thread, and the output object is touched only by the stream's
// own queue.
unsafe impl Send for AudioCapture {}

impl AudioCapture {
    /// Starts capturing the computer's sound into `pcm`.
    /// Returns: an error without the Screen Recording permission.
    pub fn start(pcm: Arc<crate::audio::Pcm>) -> Result<AudioCapture, String> {
        let main = active()
            .into_iter()
            .find(|&id| CGDisplayIsMain(id))
            .ok_or("no display")?;
        let filter = filter(main, false)?;
        // SAFETY: plain setters of a new configuration: sound at 48 kHz in
        // stereo, and the smallest, slowest picture the stream must carry.
        let config = unsafe {
            let config = SCStreamConfiguration::new();
            config.setCapturesAudio(true);
            config.setExcludesCurrentProcessAudio(true);
            config.setSampleRate(crate::opus::RATE as isize);
            config.setChannelCount(crate::opus::CHANNELS as isize);
            config.setWidth(2);
            config.setHeight(2);
            config.setMinimumFrameInterval(CMTime {
                value: 1,
                timescale: 1,
                flags: CMTimeFlags::Valid,
                epoch: 0,
            });
            config
        };
        let output = SoundOutput::new(pcm);
        // SAFETY: the stream keeps the delegate weakly; `AudioCapture` holds
        // it, as the output, for the stream's life.
        let stream = unsafe {
            SCStream::initWithFilter_configuration_delegate(
                SCStream::alloc(),
                &filter,
                &config,
                Some(ProtocolObject::from_ref(&*output)),
            )
        };
        let queue = DispatchQueue::new("com.yuanzhe.kyokai.sound", None);
        // SAFETY: the output lives as long as the stream (both in
        // `AudioCapture`); the serial queue runs its callbacks.
        unsafe {
            stream.addStreamOutput_type_sampleHandlerQueue_error(
                ProtocolObject::from_ref(&*output),
                SCStreamOutputType::Audio,
                Some(&queue),
            )
        }
        .map_err(|e| e.localizedDescription().to_string())?;
        let started = finished(|done| {
            // SAFETY: the handler is a block of the expected signature.
            unsafe { stream.startCaptureWithCompletionHandler(Some(done)) }
        });
        if let Err(e) = started {
            let output = ProtocolObject::from_retained(output);
            stop(&stream, output, SCStreamOutputType::Audio);
            return Err(e);
        }
        Ok(AudioCapture {
            stream,
            _output: output,
        })
    }

    /// Whether the stream stopped by itself: a display sleep ends it, and
    /// the sound comes back only through a new stream.
    pub fn stopped(&self) -> bool {
        self._output.ivars().stopped.load(Ordering::Relaxed)
    }
}

impl Drop for AudioCapture {
    fn drop(&mut self) {
        let output = ProtocolObject::from_retained(self._output.clone());
        stop(&self.stream, output, SCStreamOutputType::Audio);
    }
}

/// Where a fraction of `area` lies in global coordinates (points).
fn point_in(area: Area, fx: f32, fy: f32) -> CGPoint {
    CGPoint {
        x: area.x as f64 + fx.clamp(0.0, 1.0) as f64 * (area.width.max(1) - 1) as f64,
        y: area.y as f64 + fy.clamp(0.0, 1.0) as f64 * (area.height.max(1) - 1) as f64,
    }
}

/// The main display as an input area.
fn main_area() -> Area {
    let d = displays()
        .into_iter()
        .find(|d| d.primary)
        .unwrap_or(Display {
            x: 0,
            y: 0,
            width: 1,
            height: 1,
            primary: true,
        });
    Area {
        x: d.x,
        y: d.y,
        width: d.width,
        height: d.height,
    }
}

/// The Mac key code of a key name (`input::vk`'s names).
/// Returns: None for a key a Mac keyboard lacks (F21–F24).
pub fn keycode(name: &str) -> Option<CGKeyCode> {
    const LETTERS: [CGKeyCode; 26] = [
        0x00, 0x0B, 0x08, 0x02, 0x0E, 0x03, 0x05, 0x04, 0x22, 0x26, 0x28, 0x25, 0x2E, 0x2D, 0x1F,
        0x23, 0x0C, 0x0F, 0x01, 0x11, 0x20, 0x09, 0x0D, 0x07, 0x10, 0x06,
    ];
    const DIGITS: [CGKeyCode; 10] = [0x1D, 0x12, 0x13, 0x14, 0x15, 0x17, 0x16, 0x1A, 0x1C, 0x19];
    const FKEYS: [CGKeyCode; 20] = [
        0x7A, 0x78, 0x63, 0x76, 0x60, 0x61, 0x62, 0x64, 0x65, 0x6D, 0x67, 0x6F, 0x69, 0x6B, 0x71,
        0x6A, 0x40, 0x4F, 0x50, 0x5A,
    ];
    let b = name.as_bytes();
    if b.len() == 1 && b[0].is_ascii_lowercase() {
        return Some(LETTERS[(b[0] - b'a') as usize]);
    }
    if b.len() == 1 && b[0].is_ascii_digit() {
        return Some(DIGITS[(b[0] - b'0') as usize]);
    }
    if let Some(n) = name.strip_prefix('f').and_then(|n| n.parse::<usize>().ok()) {
        return (1..=FKEYS.len()).contains(&n).then(|| FKEYS[n - 1]);
    }
    Some(match name {
        "enter" => 0x24,
        "escape" => ESCAPE,
        "backspace" => 0x33,
        "tab" => 0x30,
        "space" => 0x31,
        "delete" => 0x75,
        "insert" => 0x72,
        "home" => 0x73,
        "end" => 0x77,
        "page-up" => 0x74,
        "page-down" => 0x79,
        "left" => 0x7B,
        "up" => 0x7E,
        "right" => 0x7C,
        "down" => 0x7D,
        "minus" => 0x1B,
        "equal" => 0x18,
        "comma" => 0x2B,
        "period" => 0x2F,
        "slash" => 0x2C,
        "semicolon" => 0x29,
        "quote" => 0x27,
        "bracket-left" => 0x21,
        "bracket-right" => 0x1E,
        "backslash" => 0x2A,
        "backquote" => 0x32,
        "context-menu" => 0x6E,
        "caps-lock" => CAPS_LOCK,
        "print-screen" => 0x69,
        "shift" => 0x38,
        "ctrl" => 0x3B,
        "alt" => 0x3A,
        "meta" => 0x37,
        _ => return None,
    })
}

/// The PC scan code of a Mac key code: `scan_keycode` read backwards, for
/// the keys a Mac viewer's grab takes.
/// Returns: None for a key no PC scan code names (Fn, the media keys).
pub fn keycode_scan(code: CGKeyCode) -> Option<u32> {
    static TABLE: std::sync::OnceLock<std::collections::HashMap<CGKeyCode, u32>> =
        std::sync::OnceLock::new();
    TABLE
        .get_or_init(|| {
            let mut t = std::collections::HashMap::new();
            for scan in (0x01..=0xFF).chain(0xE001..=0xE0FF).chain([0xE11D]) {
                if let Some(k) = scan_keycode(scan) {
                    t.entry(k).or_insert(scan);
                }
            }
            t
        })
        .get(&code)
        .copied()
}

/// The Mac key code of a PC scan code (set 1, `0xE0..` extended), as the
/// viewer's Map mode sends them.
/// Returns: None for a key a Mac keyboard lacks (NumLock, ScrollLock).
pub fn scan_keycode(code: u32) -> Option<CGKeyCode> {
    const DIGITS: [CGKeyCode; 10] = [0x12, 0x13, 0x14, 0x15, 0x17, 0x16, 0x1A, 0x1C, 0x19, 0x1D];
    const TOP: [CGKeyCode; 10] = [0x0C, 0x0D, 0x0E, 0x0F, 0x11, 0x10, 0x20, 0x22, 0x1F, 0x23];
    const HOME: [CGKeyCode; 9] = [0x00, 0x01, 0x02, 0x03, 0x05, 0x04, 0x26, 0x28, 0x25];
    const BOTTOM: [CGKeyCode; 7] = [0x06, 0x07, 0x08, 0x09, 0x0B, 0x2D, 0x2E];
    const FKEYS: [CGKeyCode; 10] = [0x7A, 0x78, 0x63, 0x76, 0x60, 0x61, 0x62, 0x64, 0x65, 0x6D];
    const KEYPAD: [CGKeyCode; 13] = [
        0x59, 0x5B, 0x5C, 0x4E, 0x56, 0x57, 0x58, 0x45, 0x53, 0x54, 0x55, 0x52, 0x41,
    ];
    let i = code as usize;
    Some(match code {
        0x01 => ESCAPE,
        0x02..=0x0B => DIGITS[i - 0x02],
        0x0C => 0x1B,
        0x0D => 0x18,
        0x0E => 0x33,
        0x0F => 0x30,
        0x10..=0x19 => TOP[i - 0x10],
        0x1A => 0x21,
        0x1B => 0x1E,
        0x1C => 0x24,
        0x1D => 0x3B,
        0x1E..=0x26 => HOME[i - 0x1E],
        0x27 => 0x29,
        0x28 => 0x27,
        0x29 => 0x32,
        0x2A => 0x38,
        0x2B => 0x2A,
        0x2C..=0x32 => BOTTOM[i - 0x2C],
        0x33 => 0x2B,
        0x34 => 0x2F,
        0x35 => 0x2C,
        0x36 => 0x3C,
        0x37 => 0x43,
        0x38 => 0x3A,
        0x39 => 0x31,
        0x3A => CAPS_LOCK,
        0x3B..=0x44 => FKEYS[i - 0x3B],
        0x47..=0x53 => KEYPAD[i - 0x47],
        0x56 => 0x0A,
        0x57 => 0x67,
        0x58 => 0x6F,
        0xE01C => 0x4C,
        0xE01D => 0x3E,
        0xE035 => 0x4B,
        0xE037 => 0x69,
        0xE038 => 0x3D,
        0xE047 => 0x73,
        0xE048 => 0x7E,
        0xE049 => 0x74,
        0xE04B => 0x7B,
        0xE04D => 0x7C,
        0xE04F => 0x77,
        0xE050 => 0x7D,
        0xE051 => 0x79,
        0xE052 => 0x72,
        0xE053 => 0x75,
        0xE05B => 0x37,
        0xE05C => 0x36,
        0xE05D => 0x6E,
        0xE11D => 0x71,
        _ => return None,
    })
}

/// Caps Lock's key code.
const CAPS_LOCK: CGKeyCode = 0x39;
/// Escape's key code (the emergency stop is Ctrl+Option+Shift+Esc).
const ESCAPE: CGKeyCode = 0x35;
/// A press within this long of the last on the same button and place
/// continues its click count (a double or triple click).
const CLICK_INTERVAL: Duration = Duration::from_millis(500);
/// How far (points) a further click may land from the first.
const CLICK_SLOP: f64 = 4.0;
/// Most UTF-16 units one keyboard event carries.
const TEXT_CHUNK: usize = 20;
/// The mouse buttons by the protocol's number (left, right, middle).
const BUTTONS: [CGMouseButton; 3] = [
    CGMouseButton::Left,
    CGMouseButton::Right,
    CGMouseButton::Center,
];

/// The modifier flag a modifier key sets.
pub(crate) fn modifier_flag(code: CGKeyCode) -> Option<CGEventFlags> {
    Some(match code {
        0x38 | 0x3C => CGEventFlags::MaskShift,
        0x3B | 0x3E => CGEventFlags::MaskControl,
        0x3A | 0x3D => CGEventFlags::MaskAlternate,
        0x37 | 0x36 => CGEventFlags::MaskCommand,
        _ => return None,
    })
}

/// Whether a modifier set asks for one modifier.
type Wanted = fn(&Mods) -> bool;

/// The modifiers of a key event: their key codes (Control for ctrl,
/// Option for alt, Command for meta) and whether each is wanted.
const MODIFIERS: [(CGKeyCode, Wanted); 4] = [
    (0x38, |m| m.shift),
    (0x3B, |m| m.ctrl),
    (0x3A, |m| m.alt),
    (0x37, |m| m.meta),
];

/// Tags an event as Kyokai's and posts it at the HID level.
fn post(event: Option<CFRetained<CGEvent>>) {
    let Some(event) = event else {
        return;
    };
    CGEvent::set_integer_value_field(
        Some(&event),
        CGEventField::EventSourceUserData,
        INJECTED_TAG as i64,
    );
    CGEvent::post(CGEventTapLocation::HIDEventTap, Some(&event));
}

/// The process of the frontmost application, the one macOS sends the keys
/// to (NSWorkspace's `frontmostApplication`); None outside an app (AppKit
/// not loaded) or with none in front.
/// Notes: the keyboard grab asks this rather than the window list
/// (`window_owner(None)`): with Kyokai's window tiled to half the screen
/// the grab let keys pass while Kyokai was in front (filling the screen did
/// not), most likely because the list's first normal window was then
/// another program's; the window list is not what decides where keys go.
pub(crate) fn front_app() -> Option<i32> {
    let class = objc2::runtime::AnyClass::get(c"NSWorkspace")?;
    objc2::rc::autoreleasepool(|_| {
        // SAFETY: class and instance methods of NSWorkspace and
        // NSRunningApplication without arguments; both may answer nil.
        unsafe {
            let ws: Option<Retained<NSObject>> = msg_send![class, sharedWorkspace];
            let app: Option<Retained<NSObject>> = msg_send![&*ws?, frontmostApplication];
            let pid: i32 = msg_send![&*app?, processIdentifier];
            Some(pid)
        }
    })
}

/// The owner of the frontmost on-screen window at `at` (points), or of the
/// frontmost normal window (the focused application's) when None.
pub(crate) fn window_owner(at: Option<CGPoint>) -> Option<i32> {
    owner_in(&shown_windows(), at)
}

/// An on-screen window as the input guard reads it: its process, whether
/// it is a normal window (layer 0), and its bounds (points) when they read.
#[derive(Clone, Copy)]
struct Shown {
    pid: i32,
    normal: bool,
    bounds: Option<CGRect>,
}

/// The on-screen windows, front to back.
fn shown_windows() -> Vec<Shown> {
    let Some(list) = CGWindowListCopyWindowInfo(
        CGWindowListOption::OptionOnScreenOnly | CGWindowListOption::ExcludeDesktopElements,
        0,
    ) else {
        return Vec::new();
    };
    // SAFETY: the window list holds dictionaries with string keys.
    let windows = unsafe { list.cast_unchecked::<CFDictionary<CFString, CFType>>() };
    // SAFETY: immutable constants of the framework.
    let (pid_key, layer_key, bounds_key) =
        unsafe { (kCGWindowOwnerPID, kCGWindowLayer, kCGWindowBounds) };
    let mut out = Vec::new();
    for w in windows.iter() {
        let number = |key: &CFString| {
            w.get(key)
                .and_then(|v| v.downcast::<CFNumber>().ok())
                .and_then(|n| n.as_i64())
        };
        let Some(pid) = number(pid_key) else {
            continue;
        };
        let mut r = CGRect::default();
        let read = w
            .get(bounds_key)
            .and_then(|v| v.downcast::<CFDictionary>().ok())
            // SAFETY: a bounds dictionary and a rectangle to fill.
            .is_some_and(|b| unsafe { CGRectMakeWithDictionaryRepresentation(Some(&b), &mut r) });
        out.push(Shown {
            pid: pid as i32,
            normal: number(layer_key) == Some(0),
            bounds: read.then_some(r),
        });
    }
    out
}

/// The owner of the frontmost window of `windows` at `at` (points), or of
/// the frontmost normal window when None.
fn owner_in(windows: &[Shown], at: Option<CGPoint>) -> Option<i32> {
    windows
        .iter()
        .find(|w| match at {
            None => w.normal,
            Some(p) => w.bounds.is_some_and(|r| {
                p.x >= r.origin.x
                    && p.y >= r.origin.y
                    && p.x < r.origin.x + r.size.width
                    && p.y < r.origin.y + r.size.height
            }),
        })
        .map(|w| w.pid)
}

/// The program holding Secure Event Input, while one has it on: macOS then
/// keeps keys from every event tap, the keyboard grab's too. Its name ("" when
/// unknown), from the session's `kCGSSessionSecureInputPID`.
pub(crate) fn secure_input_holder() -> Option<String> {
    let session = CGSessionCopyCurrentDictionary()?;
    // SAFETY: the session dictionary has string keys.
    let session = unsafe { CFRetained::cast_unchecked::<CFDictionary<CFString, CFType>>(session) };
    let key = CFString::from_static_str("kCGSSessionSecureInputPID");
    let pid = session.get(&key)?.downcast::<CFNumber>().ok()?.as_i64()?;
    (pid > 0).then(|| process_name(pid as i32))
}

/// A process's name as people know it: its app's ("" when unknown).
pub(crate) fn process_name(pid: i32) -> String {
    let mut path = [0u8; libc::PROC_PIDPATHINFO_MAXSIZE as usize];
    // SAFETY: proc_pidpath writes at most the buffer's length and returns
    // the length it wrote (0 or less for an unknown process).
    let n = unsafe { libc::proc_pidpath(pid, path.as_mut_ptr().cast(), path.len() as u32) };
    if n <= 0 {
        return String::new();
    }
    program_name(&String::from_utf8_lossy(&path[..n as usize]))
}

/// A program's name from its executable's path: its outermost app bundle's
/// name without `.app`, else the file's name.
fn program_name(path: &str) -> String {
    let path = path.find(".app/").map_or(path, |i| &path[..i]);
    path.rsplit('/').next().unwrap_or(path).to_string()
}

/// Whether a process is one of Kyokai's: the app, the engine or Kyokai
/// Helper, told by its executable's name as on Windows, whoever started it
/// (regression: "this engine or its parent" missed the app in the helper
/// modes, where launchd starts the agent, so remote input and the AI reached
/// Kyokai's windows there).
fn kyokai_process(pid: i32) -> bool {
    let mut path = [0u8; libc::PROC_PIDPATHINFO_MAXSIZE as usize];
    // SAFETY: proc_pidpath writes at most the buffer's length and returns
    // the length it wrote (0 or less for an unknown process).
    let n = unsafe { libc::proc_pidpath(pid, path.as_mut_ptr().cast(), path.len() as u32) };
    n > 0 && crate::input::is_kyokai(&String::from_utf8_lossy(&path[..n as usize]))
}

/// How long the answer for a window's process is reused (`kyokai_owner`),
/// so pointer moves do not ask for each event.
const OWNER_TTL: Duration = Duration::from_secs(1);

/// A mouse press: its button, place (points), time and click count.
#[derive(Clone, Copy)]
struct Press {
    button: u8,
    at: (f64, f64),
    when: Instant,
    clicks: i64,
}

/// The host's input on macOS: events posted through Core Graphics, tagged
/// as Kyokai's; nothing reaches Kyokai's own windows, and whatever is held
/// is released at the end. Needs the Accessibility permission. In the
/// helper (a root daemon) it sends its work to the session agent.
pub struct Injector {
    /// The agent's injector, when this engine is the helper.
    remote: Option<u64>,
    area: Option<Area>,
    keys: BTreeSet<CGKeyCode>,
    buttons: BTreeSet<u8>,
    /// Where the pointer was last put (points).
    at: (f64, f64),
    /// The last press, for double and triple clicks.
    press: Option<Press>,
    /// Wheel movement not sent yet (less than a line).
    scroll: (f32, f32),
    /// The last window owner asked about: its process, whether it is
    /// Kyokai's, and when (`kyokai_owner`).
    owner: (i32, bool, Instant),
    /// The on-screen windows the last hover was guarded with, and when
    /// they were read: reused by hovers within HOVER_TTL, forgotten at any
    /// other event (a press, a drag, a key may change them).
    hover_windows: Option<(Instant, Vec<Shown>)>,
}

/// How long a hover (a pointer move with no button held) reuses the window
/// list the guard read: the 60 Hz moves no longer read it each.
const HOVER_TTL: Duration = Duration::from_millis(100);

impl Default for Injector {
    fn default() -> Self {
        Injector {
            remote: crate::agent::link().map(|l| l.injector()),
            area: None,
            keys: BTreeSet::new(),
            buttons: BTreeSet::new(),
            at: (0.0, 0.0),
            press: None,
            scroll: (0.0, 0.0),
            // No process has this number: the first owner is asked about.
            owner: (i32::MIN, false, Instant::now()),
            hover_windows: None,
        }
    }
}

impl Injector {
    /// Sets the display pointer positions refer to (None: the main one).
    pub fn set_area(&mut self, area: Option<Area>) {
        self.area = area;
    }

    /// The flags the held modifier keys set.
    fn flags(&self) -> CGEventFlags {
        self.keys
            .iter()
            .filter_map(|k| modifier_flag(*k))
            .fold(CGEventFlags::empty(), |a, f| a | f)
    }

    /// Posts a key going down or up, as a modifier change for modifiers.
    fn key(&mut self, code: CGKeyCode, down: bool) {
        if down {
            self.keys.insert(code);
        } else {
            self.keys.remove(&code);
        }
        let event = CGEvent::new_keyboard_event(None, code, down);
        if let Some(e) = &event {
            if modifier_flag(code).is_some() {
                CGEvent::set_type(Some(e), CGEventType::FlagsChanged);
            }
            CGEvent::set_flags(Some(e), self.flags());
        }
        post(event);
    }

    /// Presses or releases modifiers so they match `mods`.
    fn sync_mods(&mut self, mods: &Mods) {
        for (code, wanted) in MODIFIERS {
            let held = self.keys.contains(&code);
            if wanted(mods) != held {
                self.key(code, !held);
            }
        }
    }

    /// Posts a mouse event at a place.
    fn mouse(&self, kind: CGEventType, button: CGMouseButton, at: (f64, f64), clicks: i64) {
        let event = CGEvent::new_mouse_event(None, kind, CGPoint { x: at.0, y: at.1 }, button);
        if let Some(e) = &event {
            CGEvent::set_integer_value_field(Some(e), CGEventField::MouseEventClickState, clicks);
            CGEvent::set_flags(Some(e), self.flags());
        }
        post(event);
    }

    /// Whether a window's process is one of Kyokai's (the answer for the last
    /// process is reused for OWNER_TTL).
    fn kyokai_owner(&mut self, pid: i32) -> bool {
        let (last, kyokai, at) = self.owner;
        if pid == last && at.elapsed() < OWNER_TTL {
            return kyokai;
        }
        let kyokai = kyokai_process(pid);
        self.owner = (pid, kyokai, Instant::now());
        kyokai
    }

    /// Whether the window `guard` names is one of Kyokai's; a `hover`
    /// reuses the window list of the hovers within HOVER_TTL.
    fn blocked(&mut self, guard: Guard, hover: bool) -> bool {
        let owner = match guard {
            Guard::None => return false,
            Guard::At(x, y) => {
                let p = point_in(self.area.unwrap_or_else(main_area), x, y);
                if hover {
                    if self
                        .hover_windows
                        .as_ref()
                        .is_none_or(|(at, _)| at.elapsed() >= HOVER_TTL)
                    {
                        self.hover_windows = Some((Instant::now(), shown_windows()));
                    }
                    self.hover_windows
                        .as_ref()
                        .and_then(|(_, list)| owner_in(list, Some(p)))
                } else {
                    window_owner(Some(p))
                }
            }
            Guard::Pointer => {
                let Some(event) = CGEvent::new(None) else {
                    return true;
                };
                window_owner(Some(CGEvent::location(Some(&event))))
            }
            Guard::Focus => window_owner(None),
        };
        owner.is_some_and(|pid| self.kyokai_owner(pid))
    }

    /// Injects an event, unless it would reach a Kyokai window and
    /// `kyokai_ok` is false: a person's input while the host user lets it
    /// reach them (`input::kyokai_input`), never the AI's.
    /// Returns: whether it was injected.
    pub fn inject(&mut self, e: &Event, kyokai_ok: bool) -> bool {
        if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            return link.inject(id, e, self.area, kyokai_ok);
        }
        // Only a pointer move with no button held reuses the hovers' window
        // list; any other event may change the windows.
        let hover = self.buttons.is_empty()
            && matches!(
                e,
                Event::Pointer {
                    action: PointerAction::Move,
                    ..
                }
            );
        if !hover {
            self.hover_windows = None;
        }
        if !e.valid() || (!kyokai_ok && self.blocked(e.guard(), hover)) {
            return false;
        }
        match e {
            Event::Pointer {
                action,
                button,
                x,
                y,
                ..
            } => {
                let p = point_in(self.area.unwrap_or_else(main_area), *x, *y);
                let at = (p.x, p.y);
                let b = *button as usize;
                match action {
                    PointerAction::Move => {
                        let (kind, held) = match self.buttons.first() {
                            Some(0) => (CGEventType::LeftMouseDragged, BUTTONS[0]),
                            Some(1) => (CGEventType::RightMouseDragged, BUTTONS[1]),
                            Some(_) => (CGEventType::OtherMouseDragged, BUTTONS[2]),
                            None => (CGEventType::MouseMoved, BUTTONS[0]),
                        };
                        self.mouse(kind, held, at, 0);
                    }
                    PointerAction::Down => {
                        let clicks = match self.press {
                            Some(p)
                                if p.button == *button
                                    && p.when.elapsed() < CLICK_INTERVAL
                                    && (p.at.0 - at.0).abs() <= CLICK_SLOP
                                    && (p.at.1 - at.1).abs() <= CLICK_SLOP =>
                            {
                                p.clicks + 1
                            }
                            _ => 1,
                        };
                        self.press = Some(Press {
                            button: *button,
                            at,
                            when: Instant::now(),
                            clicks,
                        });
                        let kind = [
                            CGEventType::LeftMouseDown,
                            CGEventType::RightMouseDown,
                            CGEventType::OtherMouseDown,
                        ][b];
                        self.mouse(kind, BUTTONS[b], at, clicks);
                        self.buttons.insert(*button);
                    }
                    PointerAction::Up => {
                        let clicks = self
                            .press
                            .filter(|p| p.button == *button)
                            .map_or(1, |p| p.clicks);
                        let kind = [
                            CGEventType::LeftMouseUp,
                            CGEventType::RightMouseUp,
                            CGEventType::OtherMouseUp,
                        ][b];
                        self.mouse(kind, BUTTONS[b], at, clicks);
                        self.buttons.remove(button);
                    }
                }
                self.at = at;
            }
            Event::PointerRel { dx, dy } => {
                if *dx != 0 || *dy != 0 {
                    let next = (self.at.0 + f64::from(*dx), self.at.1 + f64::from(*dy));
                    let (kind, held) = match self.buttons.first() {
                        Some(0) => (CGEventType::LeftMouseDragged, BUTTONS[0]),
                        Some(1) => (CGEventType::RightMouseDragged, BUTTONS[1]),
                        Some(_) => (CGEventType::OtherMouseDragged, BUTTONS[2]),
                        None => (CGEventType::MouseMoved, BUTTONS[0]),
                    };
                    self.mouse(kind, held, next, 0);
                    self.at = next;
                }
            }
            Event::Scroll { dx, dy } => {
                // Wheel notches as lines; fractions add up to a line.
                self.scroll.0 += dx;
                self.scroll.1 += dy;
                let (lx, ly) = (self.scroll.0.trunc(), self.scroll.1.trunc());
                self.scroll.0 -= lx;
                self.scroll.1 -= ly;
                if lx != 0.0 || ly != 0.0 {
                    post(CGEvent::new_scroll_wheel_event2(
                        None,
                        CGScrollEventUnit::Line,
                        2,
                        -ly as i32,
                        -lx as i32,
                        0,
                    ));
                }
            }
            // A key brings its modifiers and lets them go with its release
            // (regression: they stayed down after a shortcut, so the
            // letters typed next came with Command or Control).
            Event::Key { key, down, .. } => {
                let Some(code) = keycode(key) else {
                    return false;
                };
                let held = e.mods_held().unwrap_or_default();
                if *down {
                    self.sync_mods(&held);
                    self.key(code, true);
                } else {
                    self.key(code, false);
                    self.sync_mods(&held);
                }
            }
            Event::Text { text } => {
                self.sync_mods(&e.mods_held().unwrap_or_default());
                let units: Vec<u16> = text.encode_utf16().collect();
                for chunk in units.chunks(TEXT_CHUNK) {
                    for down in [true, false] {
                        let event = CGEvent::new_keyboard_event(None, 0, down);
                        if let Some(e) = &event {
                            // SAFETY: `chunk` holds `chunk.len()` UTF-16 units.
                            unsafe {
                                CGEvent::keyboard_set_unicode_string(
                                    Some(e),
                                    chunk.len() as _,
                                    chunk.as_ptr(),
                                )
                            };
                        }
                        post(event);
                    }
                }
            }
            Event::Scan {
                code, down, caps, ..
            } => {
                let Some(key) = scan_keycode(*code) else {
                    return false;
                };
                // The host's Caps Lock follows the controller's before a key
                // it changes (a Mac has no NumLock).
                if *down
                    && let Some((0x3A, on)) = lock_for(*code, *caps, false)
                    && caps_lock() != on
                {
                    self.key(CAPS_LOCK, true);
                    self.key(CAPS_LOCK, false);
                }
                self.key(key, *down);
            }
        }
        true
    }

    /// Releases every key and button this session holds.
    pub fn release_all(&mut self) {
        if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            link.release(id);
            return;
        }
        let keys: Vec<CGKeyCode> = self.keys.iter().rev().copied().collect();
        for k in keys {
            self.key(k, false);
        }
        let buttons: Vec<u8> = std::mem::take(&mut self.buttons).into_iter().collect();
        for b in buttons {
            let kind = [
                CGEventType::LeftMouseUp,
                CGEventType::RightMouseUp,
                CGEventType::OtherMouseUp,
            ][b as usize];
            self.mouse(kind, BUTTONS[b as usize], self.at, 1);
        }
    }
}

impl Drop for Injector {
    fn drop(&mut self) {
        match (self.remote, crate::agent::link()) {
            (Some(id), Some(link)) => link.drop_injector(id),
            _ => self.release_all(),
        }
    }
}

/// Whether Caps Lock is on.
pub(crate) fn caps_lock() -> bool {
    CGEventSource::flags_state(CGEventSourceStateID::HIDSystemState)
        .contains(CGEventFlags::MaskAlphaShift)
}

/// What the event tap and the AI task share.
#[derive(Default)]
struct Watched {
    press: Mutex<Option<Instant>>,
    moved: Mutex<Option<Instant>>,
    stop: AtomicBool,
    /// The tap, to switch it on again when macOS turned it off.
    tap: AtomicPtr<CFMachPort>,
    /// The watch was dropped: its thread ends even when the drop came
    /// before its run loop ran.
    ended: AtomicBool,
}

/// The run loop of the watch's thread, stopped from the thread that drops
/// the watch.
struct Loop(CFRetained<CFRunLoop>);

// SAFETY: CFRunLoopStop may be called from any thread.
unsafe impl Send for Loop {}

/// Watches the host user's own keyboard and mouse through an event tap
/// that only listens (Kyokai's tagged events are skipped), and the
/// emergency-stop shortcut Ctrl+Option+Shift+Esc.
pub struct LocalWatch {
    watched: Arc<Watched>,
    run_loop: Loop,
}

/// The event tap's callback: notes local input and the stop shortcut; the
/// event always goes on (the tap only listens).
unsafe extern "C-unwind" fn tapped(
    _proxy: CGEventTapProxy,
    kind: CGEventType,
    event: NonNull<CGEvent>,
    info: *mut c_void,
) -> *mut CGEvent {
    // SAFETY: `info` is the watch's `Watched`, kept alive by the tap's
    // thread while its run loop runs; the event is valid for the callback.
    let (watched, e) = unsafe { (&*(info as *const Watched), event.as_ref()) };
    crate::guarded(|| note(watched, kind, e));
    event.as_ptr()
}

/// Notes one event the tap saw.
fn note(watched: &Watched, kind: CGEventType, e: &CGEvent) {
    if kind == CGEventType::TapDisabledByTimeout || kind == CGEventType::TapDisabledByUserInput {
        // SAFETY: the tap lives as long as its thread's run loop runs.
        if let Some(tap) = unsafe { watched.tap.load(Ordering::Acquire).as_ref() } {
            CGEvent::tap_enable(tap, true);
        }
        return;
    }
    if CGEvent::integer_value_field(Some(e), CGEventField::EventSourceUserData)
        == INJECTED_TAG as i64
    {
        return;
    }
    let now = Some(Instant::now());
    let moved = [
        CGEventType::MouseMoved,
        CGEventType::LeftMouseDragged,
        CGEventType::RightMouseDragged,
        CGEventType::OtherMouseDragged,
    ]
    .contains(&kind);
    let slot = if moved {
        &watched.moved
    } else {
        &watched.press
    };
    if let Ok(mut t) = slot.lock() {
        *t = now;
    }
    let stop = CGEventFlags::MaskControl | CGEventFlags::MaskAlternate | CGEventFlags::MaskShift;
    if kind == CGEventType::KeyDown
        && CGEvent::integer_value_field(Some(e), CGEventField::KeyboardEventKeycode)
            == ESCAPE as i64
        && CGEvent::flags(Some(e)).contains(stop)
    {
        watched.stop.store(true, Ordering::Relaxed);
    }
}

impl LocalWatch {
    /// Starts the tap on a thread of its own.
    /// Returns: an error without the Input Monitoring (or Accessibility)
    /// permission.
    pub fn start() -> Result<LocalWatch, String> {
        let watched = Arc::new(Watched::default());
        let (tx, rx) = sync_channel(1);
        let shared = watched.clone();
        std::thread::spawn(move || {
            let mask: CGEventMask = [
                CGEventType::KeyDown,
                CGEventType::FlagsChanged,
                CGEventType::LeftMouseDown,
                CGEventType::RightMouseDown,
                CGEventType::OtherMouseDown,
                CGEventType::MouseMoved,
                CGEventType::LeftMouseDragged,
                CGEventType::RightMouseDragged,
                CGEventType::OtherMouseDragged,
                CGEventType::ScrollWheel,
            ]
            .iter()
            .fold(0, |m, t| m | 1 << t.0);
            let info = Arc::as_ptr(&shared) as *mut c_void;
            // SAFETY: `tapped` matches the callback type; `info` stays valid
            // while this thread holds `shared`.
            let tap = unsafe {
                CGEvent::tap_create(
                    CGEventTapLocation::SessionEventTap,
                    CGEventTapPlacement::HeadInsertEventTap,
                    CGEventTapOptions::ListenOnly,
                    mask,
                    Some(tapped),
                    info,
                )
            };
            let Some(tap) = tap else {
                let _ = tx.send(Err(
                    "watching local input needs the Input Monitoring permission".to_string(),
                ));
                return;
            };
            shared
                .tap
                .store(CFRetained::as_ptr(&tap).as_ptr(), Ordering::Release);
            let (Some(source), Some(run_loop)) = (
                CFMachPort::new_run_loop_source(None, Some(&tap), 0),
                CFRunLoop::current(),
            ) else {
                let _ = tx.send(Err("no run loop for the input watch".to_string()));
                return;
            };
            // SAFETY: an immutable constant of the framework.
            run_loop.add_source(Some(&source), unsafe { kCFRunLoopCommonModes });
            CGEvent::tap_enable(&tap, true);
            let _ = tx.send(Ok(Loop(run_loop)));
            // Short turns, so that a stop sent before the loop ran is not
            // lost.
            while !shared.ended.load(Ordering::Acquire) {
                // SAFETY: an immutable constant of the framework.
                let _ = CFRunLoop::run_in_mode(unsafe { kCFRunLoopDefaultMode }, 0.5, false);
            }
            // The tap goes with its run loop, as the keyboard grab's does
            // (keyboard.rs).
            shared.tap.store(std::ptr::null_mut(), Ordering::Release);
            CGEvent::tap_enable(&tap, false);
            source.invalidate();
            tap.invalidate();
        });
        let run_loop = rx
            .recv()
            .map_err(|_| "the input watch did not start".to_string())??;
        Ok(LocalWatch { watched, run_loop })
    }

    /// When the host user last pressed something and moved the pointer.
    pub fn input(&self) -> LocalInput {
        LocalInput {
            press: self.watched.press.lock().ok().and_then(|p| *p),
            moved: self.watched.moved.lock().ok().and_then(|m| *m),
        }
    }

    /// Whether the stop shortcut was pressed since the last call.
    pub fn stop_requested(&self) -> bool {
        self.watched.stop.swap(false, Ordering::Relaxed)
    }
}

impl Drop for LocalWatch {
    fn drop(&mut self) {
        self.watched.ended.store(true, Ordering::Release);
        self.run_loop.0.stop();
    }
}

/// The real desktop for AI tasks: the main display through
/// ScreenCaptureKit at full resolution, Core Graphics input, and a watch on
/// local input.
pub struct Screen {
    injector: Injector,
    watch: LocalWatch,
}

impl Screen {
    /// Opens the desktop and starts watching for local input.
    pub fn open() -> Result<Screen, String> {
        Ok(Screen {
            injector: Injector::default(),
            watch: LocalWatch::start()?,
        })
    }
}

/// The main display: its id and place.
fn main_display() -> Result<(CGDirectDisplayID, Display), String> {
    let id = active()
        .into_iter()
        .find(|&id| CGDisplayIsMain(id))
        .ok_or("no main display")?;
    Ok((id, bounds(id)))
}

impl Desktop for Screen {
    fn size(&mut self) -> Result<(u32, u32), String> {
        let (id, d) = main_display()?;
        Ok(pixel_size(id, d))
    }

    fn capture(&mut self) -> Result<Frame, String> {
        let (id, d) = main_display()?;
        let (w, h) = pixel_size(id, d);
        let mut cap = Capture::start(d, w, h)?;
        let mut frame = None;
        // The stream's first picture comes within a few frames.
        cap.next(WAIT, &mut |bgra, width, height, stride| {
            let mut tight = Vec::with_capacity(width * height * 4);
            for row in bgra.chunks(stride).take(height) {
                tight.extend_from_slice(&row[..width * 4]);
            }
            frame = Some(Frame {
                bgra: tight,
                width: width as u32,
                height: height as u32,
            });
        });
        frame.ok_or_else(|| "the screen gave no picture".into())
    }

    fn inject(&mut self, e: &Event) -> bool {
        // The AI never reaches Kyokai's windows, whatever the host user lets.
        self.injector.inject(e, false)
    }

    fn release(&mut self) {
        self.injector.release_all();
    }

    fn cursor(&mut self) -> Option<(f32, f32)> {
        let (x, y) = pointer()?;
        Some((x.clamp(0.0, 1.0), y.clamp(0.0, 1.0)))
    }

    fn local_input(&mut self) -> LocalInput {
        self.watch.input()
    }

    fn stop_requested(&mut self) -> bool {
        self.watch.stop_requested()
    }

    /// The program (its app's name, lowercase) of the window at `at` or of
    /// the frontmost one; the lock screen; a password field, which macOS
    /// marks by turning Secure Event Input on while it has the focus.
    fn target(&mut self, at: Option<(f32, f32)>) -> crate::ai::policy::Target {
        use crate::ai::policy::{Role, Surface, Target};
        if screen_locked() {
            return Target {
                surface: Surface::Locked,
                ..Default::default()
            };
        }
        let point = match at {
            Some((x, y)) => {
                let Ok((_, d)) = main_display() else {
                    return Target::default();
                };
                Some(CGPoint {
                    x: d.x as f64 + x as f64 * d.width as f64,
                    y: d.y as f64 + y as f64 * d.height as f64,
                })
            }
            None => None,
        };
        let program = window_owner(point)
            .map(process_name)
            .filter(|n| !n.is_empty())
            .map(|n| n.to_lowercase());
        Target {
            role: (at.is_none() && secure_input_holder().is_some()).then_some(Role::Password),
            program,
            ..Default::default()
        }
    }

    /// The on-screen windows front to back, each with its app's name, in
    /// the main display's pixels.
    fn elements(&mut self) -> Option<crate::ai::elements::Listed> {
        ax_elements()
    }

    fn windows(&mut self) -> Vec<crate::ai::desktop::Shown> {
        let Ok((id, d)) = main_display() else {
            return Vec::new();
        };
        let (pw, ph) = pixel_size(id, d);
        let (sx, sy) = (pw as f64 / d.width as f64, ph as f64 / d.height as f64);
        let (ox, oy) = (d.x as f64, d.y as f64);
        shown_windows()
            .into_iter()
            .filter_map(|w| {
                let r = w.bounds?;
                let name = process_name(w.pid);
                Some(crate::ai::desktop::Shown {
                    program: (!name.is_empty()).then(|| name.to_lowercase()),
                    rect: [
                        ((r.origin.x - ox) * sx) as i32,
                        ((r.origin.y - oy) * sy) as i32,
                        ((r.origin.x + r.size.width - ox) * sx) as i32,
                        ((r.origin.y + r.size.height - oy) * sy) as i32,
                    ],
                })
            })
            .collect()
    }
}

/// Whether the screen is locked: the session's dictionary carries
/// `CGSSessionScreenIsLocked` only then.
fn screen_locked() -> bool {
    let Some(session) = CGSessionCopyCurrentDictionary() else {
        return false;
    };
    // SAFETY: the session dictionary has string keys.
    let session = unsafe { CFRetained::cast_unchecked::<CFDictionary<CFString, CFType>>(session) };
    session
        .get(&CFString::from_static_str("CGSSessionScreenIsLocked"))
        .is_some()
}

/// The text lines Vision reads in a frame, for the element list's OCR layer
/// (`ai::ocr`): accurate recognition in the system's languages, each line's
/// bounds in the frame's pixels.
/// Returns: None when Vision is not there or fails.
pub fn ocr_lines(frame: &crate::ai::desktop::Frame) -> Option<Vec<crate::ai::elements::Element>> {
    use objc2::AnyThread;
    use objc2_core_foundation::CFRetained;
    use objc2_core_video::CVPixelBufferCreate;
    use objc2_foundation::NSDictionary;
    use objc2_vision::{
        VNImageRequestHandler, VNRecognizeTextRequest, VNRequest, VNRequestTextRecognitionLevel,
    };
    let (w, h) = (frame.width as usize, frame.height as usize);
    if w == 0 || h == 0 || frame.bgra.len() < w * h * 4 {
        return None;
    }
    let mut made: *mut objc2_core_video::CVPixelBuffer = std::ptr::null_mut();
    // SAFETY: `made` is a valid place for the new buffer, which comes back
    // retained once and is taken over by CFRetained below.
    let r = unsafe {
        CVPixelBufferCreate(
            None,
            w,
            h,
            kCVPixelFormatType_32BGRA,
            None,
            std::ptr::NonNull::from(&mut made),
        )
    };
    let made = std::ptr::NonNull::new(made)?;
    if r != kCVReturnSuccess {
        return None;
    }
    // SAFETY: CVPixelBufferCreate returned it with a +1 retain count.
    let pixels = unsafe { CFRetained::from_raw(made) };
    let lock = CVPixelBufferLockFlags(0);
    // SAFETY: locks the buffer made above for writing.
    if unsafe { CVPixelBufferLockBaseAddress(&pixels, lock) } != kCVReturnSuccess {
        return None;
    }
    let stride = CVPixelBufferGetBytesPerRow(&pixels);
    let base = CVPixelBufferGetBaseAddress(&pixels) as *mut u8;
    if !base.is_null() {
        for y in 0..h {
            // SAFETY: while locked, `base` holds `h` rows of `stride` bytes,
            // each at least `w * 4` long; the frame's rows are `w * 4`.
            unsafe {
                std::ptr::copy_nonoverlapping(
                    frame.bgra.as_ptr().add(y * w * 4),
                    base.add(y * stride),
                    w * 4,
                );
            }
        }
    }
    // SAFETY: unlocks what was locked above.
    unsafe { CVPixelBufferUnlockBaseAddress(&pixels, lock) };
    if base.is_null() {
        return None;
    }
    // SAFETY: a handler over a valid pixel buffer with no options.
    let handler = unsafe {
        VNImageRequestHandler::initWithCVPixelBuffer_options(
            VNImageRequestHandler::alloc(),
            &pixels,
            &NSDictionary::new(),
        )
    };
    let request = VNRecognizeTextRequest::new();
    request.setRecognitionLevel(VNRequestTextRecognitionLevel::Accurate);
    let base_request: &VNRequest = &request;
    handler
        .performRequests_error(&NSArray::from_slice(&[base_request]))
        .ok()?;
    let mut out = Vec::new();
    for observation in request.results()?.iter() {
        let Some(best) = observation.topCandidates(1).firstObject() else {
            continue;
        };
        let text = best.string().to_string();
        if text.trim().is_empty() {
            continue;
        }
        // SAFETY: a plain property read; Vision's boxes are normalized with
        // the origin at the bottom left.
        let b = unsafe { observation.boundingBox() };
        let (fw, fh) = (w as f64, h as f64);
        let x0 = b.origin.x * fw;
        let y0 = (1.0 - b.origin.y - b.size.height) * fh;
        out.push(crate::ai::elements::Element {
            role: crate::ai::ocr::ROLE.into(),
            name: text,
            text: String::new(),
            rect: [
                x0 as i32,
                y0 as i32,
                (x0 + b.size.width * fw).ceil() as i32,
                (y0 + b.size.height * fh).ceil() as i32,
            ],
        });
    }
    out.sort_by_key(|e| (e.rect[1], e.rect[0]));
    Some(out)
}

/// One accessibility attribute of an element, when it has one.
fn ax_attr(e: &objc2_application_services::AXUIElement, name: &str) -> Option<CFRetained<CFType>> {
    let mut value: *const CFType = std::ptr::null();
    // SAFETY: `value` is a valid place for the copied attribute, which
    // comes back retained once and is taken over by CFRetained.
    let err = unsafe {
        e.copy_attribute_value(
            &CFString::from_str(name),
            std::ptr::NonNull::from(&mut value),
        )
    };
    if err != objc2_application_services::AXError::Success {
        return None;
    }
    // SAFETY: on success the attribute is a CF object retained for us.
    std::ptr::NonNull::new(value.cast_mut()).map(|v| unsafe { CFRetained::from_raw(v) })
}

/// An attribute as a string (a title, a value), when it is one.
fn ax_string(e: &objc2_application_services::AXUIElement, name: &str) -> Option<String> {
    ax_attr(e, name)?
        .downcast_ref::<CFString>()
        .map(|s| s.to_string())
}

/// The element list's role for an AX role, None for containers and parts
/// not acted on (groups, scroll areas, toolbars, the window).
fn ax_role(role: &str, subrole: Option<&str>) -> Option<&'static str> {
    Some(match role {
        "AXButton" | "AXDisclosureTriangle" | "AXMenuButton" => "button",
        "AXTextField" | "AXTextArea" | "AXSearchField" => "edit",
        "AXComboBox" | "AXPopUpButton" => "combobox",
        "AXCheckBox" => "checkbox",
        "AXRadioButton" if subrole == Some("AXTabButton") => "tabitem",
        "AXRadioButton" => "radiobutton",
        "AXLink" => "link",
        "AXMenuItem" | "AXMenuBarItem" => "menuitem",
        "AXStaticText" => "text",
        "AXImage" => "image",
        "AXSlider" => "slider",
        "AXIncrementor" => "spinner",
        "AXRow" | "AXCell" => "listitem",
        "AXOutlineRow" => "treeitem",
        "AXWebArea" | "AXDocument" => "document",
        _ => return None,
    })
}

/// The front window's controls through the Accessibility API, as the
/// element list keeps them (`Desktop::elements`): those people act on and
/// named text and images, on the main display, at most `MAX_ELEMENTS`, in
/// the tree's order; a secure text field's value is never read. Each
/// element's bounds are in the main display's pixels.
/// Returns: None without Accessibility permission, a front window, or for
/// Kyokai's own.
fn ax_elements() -> Option<crate::ai::elements::Listed> {
    use crate::ai::elements::{Element, Listed, MAX_ELEMENTS};
    use objc2_application_services::{AXUIElement, AXValue, AXValueType};
    use objc2_core_foundation::{CFArray, CGSize};
    // SAFETY: a plain query of this process's Accessibility permission.
    if !unsafe { AXIsProcessTrusted() } {
        return None;
    }
    let pid = window_owner(None)?;
    if kyokai_process(pid) {
        return None;
    }
    let (id, d) = main_display().ok()?;
    let (pw, ph) = pixel_size(id, d);
    let (sx, sy) = (pw as f64 / d.width as f64, ph as f64 / d.height as f64);
    // SAFETY: an element for a running process; Accessibility checked above.
    let app = unsafe { AXUIElement::new_application(pid) };
    // SAFETY: a plain setting on the element; a slow app is not waited on
    // for long.
    let _ = unsafe { app.set_messaging_timeout(0.5) };
    let window = ax_attr(&app, "AXFocusedWindow")?;
    let window = window.downcast_ref::<AXUIElement>()?;
    let title = ax_string(window, "AXTitle").unwrap_or_default();
    // The window's elements depth first, the tree's order.
    let mut stack: Vec<CFRetained<CFType>> = Vec::new();
    let mut elements = Vec::new();
    let mut seen = 0;
    if let Some(kids) = ax_attr(window, "AXChildren") {
        stack.push(kids);
    }
    let point = |e: &AXUIElement, name: &str, ty: AXValueType| -> Option<(f64, f64)> {
        let v = ax_attr(e, name)?;
        let v = v.downcast_ref::<AXValue>()?;
        let mut out = CGSize {
            width: 0.0,
            height: 0.0,
        };
        // SAFETY: a CGPoint and a CGSize are both two doubles, the size of
        // `out`, which the value is read into.
        let ok = unsafe { v.value(ty, std::ptr::NonNull::from(&mut out).cast()) };
        ok.then_some((out.width, out.height))
    };
    while let Some(node) = stack.pop() {
        if elements.len() >= MAX_ELEMENTS || seen > 3000 {
            break;
        }
        if let Some(list) = node.downcast_ref::<CFArray>() {
            // SAFETY: an AX children list holds CF objects.
            let list = unsafe { list.cast_unchecked::<CFType>() };
            // Children are pushed in reverse so the first comes off first.
            for i in (0..list.len()).rev() {
                if let Some(child) = list.get(i) {
                    stack.push(child);
                }
            }
            continue;
        }
        let Some(e) = node.downcast_ref::<AXUIElement>() else {
            continue;
        };
        seen += 1;
        if let Some(kids) = ax_attr(e, "AXChildren") {
            stack.push(kids);
        }
        let Some(r) = ax_string(e, "AXRole") else {
            continue;
        };
        let subrole = ax_string(e, "AXSubrole");
        let Some(role) = ax_role(&r, subrole.as_deref()) else {
            continue;
        };
        let (Some((x, y)), Some((w, h))) = (
            point(e, "AXPosition", AXValueType::CGPoint),
            point(e, "AXSize", AXValueType::CGSize),
        ) else {
            continue;
        };
        let rect = [
            ((x - d.x as f64) * sx).max(0.0) as i32,
            ((y - d.y as f64) * sy).max(0.0) as i32,
            ((x + w - d.x as f64) * sx).min(pw as f64) as i32,
            ((y + h - d.y as f64) * sy).min(ph as f64) as i32,
        ];
        if rect[2] <= rect[0] || rect[3] <= rect[1] {
            continue;
        }
        let name = ax_string(e, "AXTitle")
            .filter(|t| !t.is_empty())
            .or_else(|| ax_string(e, "AXDescription"))
            .unwrap_or_default();
        let secure = subrole.as_deref() == Some("AXSecureTextField");
        let text = if secure {
            String::new()
        } else {
            ax_string(e, "AXValue").unwrap_or_default()
        };
        let name = if role == "text" && name.is_empty() {
            text.clone()
        } else {
            name
        };
        if matches!(role, "text" | "image") && name.trim().is_empty() {
            continue;
        }
        let text = if role == "text" { String::new() } else { text };
        elements.push(Element {
            role: role.into(),
            name,
            text,
            rect,
        });
    }
    Some(Listed {
        window: title,
        program: Some(process_name(pid).to_lowercase()).filter(|p| !p.is_empty()),
        elements,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn at(
        id: CGDirectDisplayID,
        x: i32,
        width: u32,
        height: u32,
        mirrors: CGDirectDisplayID,
    ) -> Seen {
        Seen {
            id,
            at: Display {
                x,
                y: 0,
                width,
                height,
                primary: x == 0,
            },
            mirrors,
        }
    }

    /// The physical display mirroring the session's virtual Retina display
    /// sits at its place: the virtual one is captured, and listed once
    /// (regression: the first display at (0, 0) was taken).
    #[test]
    fn displays_sharing_a_place_are_told_apart() {
        let want = at(0, 0, 1512, 982, 0).at;
        // Physical display (id 1) mirrors the virtual one (id 7).
        let list = [at(1, 0, 1512, 982, 7), at(7, 0, 1512, 982, 0)];
        assert_eq!(pick_display(&list, want, Some(7)), Some(7));
        // Without knowing the virtual one: the display that mirrors none.
        assert_eq!(pick_display(&list, want, None), Some(7));
        let listed: Vec<_> = shown(&list).map(|s| s.id).collect();
        assert_eq!(listed, [7]);
        // The virtual display before the same size (a stale place of the
        // physical display), then the same size, then the first there.
        let list = [at(1, 0, 1920, 1080, 0), at(7, 0, 1512, 982, 0)];
        assert_eq!(
            pick_display(&list, at(0, 0, 1920, 1080, 0).at, Some(7)),
            Some(7)
        );
        assert_eq!(
            pick_display(&list, at(0, 0, 1920, 1080, 0).at, None),
            Some(1)
        );
        assert_eq!(
            pick_display(&list, at(0, 0, 1280, 800, 0).at, None),
            Some(1)
        );
        // Another place: that display; none there: none.
        let list = [at(1, 0, 1920, 1080, 0), at(2, 1920, 2560, 1440, 0)];
        assert_eq!(
            pick_display(&list, at(0, 1920, 2560, 1440, 0).at, None),
            Some(2)
        );
        assert_eq!(pick_display(&list, at(0, 5000, 800, 600, 0).at, None), None);
        // Displays mirroring one not listed stay listed.
        let list = [at(1, 0, 1920, 1080, 9)];
        assert_eq!(shown(&list).count(), 1);
    }

    /// A display's backing pixels fall back from its own mode to the
    /// virtual display's size, a follower's mode and its points (regression:
    /// a virtual Retina display mastering a mirror set has no mode, and its
    /// points, half its pixels, were captured).
    #[test]
    fn backing_pixels_fall_back() {
        let points = at(0, 0, 1440, 900, 0).at;
        assert_eq!(
            backing_pixels(Some((2880, 1800)), Some((1, 1)), || None, points),
            (2880, 1800)
        );
        assert_eq!(
            backing_pixels(None, Some((2880, 1800)), || Some((1, 1)), points),
            (2880, 1800)
        );
        assert_eq!(
            backing_pixels(None, None, || Some((3840, 2160)), points),
            (3840, 2160)
        );
        assert_eq!(backing_pixels(None, None, || None, points), (1440, 900));
        // The filter's larger size wins; a smaller or missing one does not.
        assert_eq!(larger((1440, 900), Some((2880, 1800))), (2880, 1800));
        assert_eq!(larger((2880, 1800), Some((1440, 900))), (2880, 1800));
        assert_eq!(larger((2880, 1800), None), (2880, 1800));
    }

    /// Kyokai's processes are told by their executable, whoever started them
    /// (regression: "this engine or its parent" missed the app in the helper
    /// modes, where launchd starts the agent).
    #[test]
    fn kyokai_processes_are_told_by_their_executable() {
        // This test binary is kyokai_core-….
        assert!(kyokai_process(std::process::id() as i32));
        assert!(!kyokai_process(1), "launchd");
        assert!(!kyokai_process(-1), "no such process");
    }

    /// The program the keyboard grab's status names: an app by its bundle,
    /// a bare executable by its file.
    #[test]
    fn programs_are_named_by_their_app() {
        for (path, name) in [
            (
                "/System/Applications/Utilities/Terminal.app/Contents/MacOS/Terminal",
                "Terminal",
            ),
            (
                "/Applications/1Password.app/Contents/MacOS/1Password",
                "1Password",
            ),
            (
                "/Applications/Xcode.app/Contents/Developer/Applications/Simulator.app/Contents/MacOS/Simulator",
                "Xcode",
            ),
            (
                "/System/Library/CoreServices/loginwindow.app/Contents/MacOS/loginwindow",
                "loginwindow",
            ),
            ("/usr/bin/sudo", "sudo"),
        ] {
            assert_eq!(program_name(path), name, "{path}");
        }
        assert_eq!(process_name(-1), "", "no such process");
    }

    /// Every key the Map table names comes back to its scan code, so a Mac
    /// viewer sends what a Mac host turns into the same key.
    #[test]
    fn mac_key_codes_and_scan_codes_round_trip() {
        for scan in (0x01..=0xFF).chain(0xE001..=0xE0FF).chain([0xE11D]) {
            if let Some(k) = scan_keycode(scan) {
                assert_eq!(keycode_scan(k), Some(scan), "{scan:#x} → {k:#x}");
            }
        }
        assert_eq!(
            keycode_scan(0x37),
            Some(0xE05B),
            "Command is the Windows key"
        );
        assert_eq!(keycode_scan(0x3F), None, "Fn has no scan code");
    }

    /// Kyokai's windows (this process, the app) are left out of capture
    /// while the host user hides them, and only theirs.
    #[test]
    fn capture_leaves_out_kyokai_only_while_hidden() {
        let own = 4242;
        let cases = [
            (own, "", false, true),
            (17, BUNDLE_ID, false, true),
            (17, "com.apple.finder", false, false),
            (own, "", true, false),
            (17, BUNDLE_ID, true, false),
        ];
        for (pid, bundle, show, out) in cases {
            assert_eq!(
                left_out(pid, bundle, own, show),
                out,
                "{pid} {bundle} {show}"
            );
        }
    }

    #[test]
    fn named_keys_and_scan_codes_reach_the_same_mac_keys() {
        let pairs = [
            ("a", 0x1E),
            ("z", 0x2C),
            ("q", 0x10),
            ("m", 0x32),
            ("1", 0x02),
            ("0", 0x0B),
            ("escape", 0x01),
            ("enter", 0x1C),
            ("space", 0x39),
            ("tab", 0x0F),
            ("backspace", 0x0E),
            ("minus", 0x0C),
            ("equal", 0x0D),
            ("bracket-left", 0x1A),
            ("bracket-right", 0x1B),
            ("backslash", 0x2B),
            ("semicolon", 0x27),
            ("quote", 0x28),
            ("backquote", 0x29),
            ("comma", 0x33),
            ("period", 0x34),
            ("slash", 0x35),
            ("f1", 0x3B),
            ("f10", 0x44),
            ("f11", 0x57),
            ("f12", 0x58),
            ("left", 0xE04B),
            ("right", 0xE04D),
            ("up", 0xE048),
            ("down", 0xE050),
            ("home", 0xE047),
            ("end", 0xE04F),
            ("page-up", 0xE049),
            ("page-down", 0xE051),
            ("delete", 0xE053),
            ("insert", 0xE052),
            ("shift", 0x2A),
            ("ctrl", 0x1D),
            ("alt", 0x38),
            ("meta", 0xE05B),
            ("caps-lock", 0x3A),
            ("context-menu", 0xE05D),
            ("print-screen", 0xE037),
        ];
        for (name, scan) in pairs {
            assert!(keycode(name).is_some(), "{name}");
            assert_eq!(keycode(name), scan_keycode(scan), "{name}");
        }
        assert_eq!(keycode("f21"), None, "a Mac has no F21");
        // Distinct keys stay distinct.
        let mut seen = std::collections::HashMap::new();
        for code in (0x01..=0xFF).chain(0xE001..=0xE0FF).chain([0xE11D]) {
            if let Some(k) = scan_keycode(code)
                && let Some(other) = seen.insert(k, code)
            {
                panic!("{other:#x} and {code:#x} both reach {k:#x}");
            }
        }
    }
}
