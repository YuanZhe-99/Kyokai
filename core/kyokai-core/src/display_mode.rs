//! Host dynamic display resolution & macOS Virtual Retina Display management (`dynamic-display`).
//!
//! Manages session-scoped display configuration changes:
//! - On macOS: creates and updates a dynamic-resolution `CGVirtualDisplay`
//!   ("Kyokai Retina Display", HiDPI 2× Retina when `scale >= 125`), mirroring
//!   the primary physical display onto it so open windows, Dock, and Menu Bar
//!   appear on the virtual Retina screen, and automatically bootstrapping a
//!   virtual Retina display on headless Macs; or switches the physical
//!   display's CoreGraphics mode when `virtual_display == Some(false)`.
//! - On Windows: switches the primary display mode via `CDS_FULLSCREEN` and
//!   restores the registry default on restore or drop.
//! - In helper run modes (`Follow Kyokai` / `Background service`): delegates
//!   display operations over [`crate::agent::link`] to the user console session
//!   agent so CoreGraphics / Win32 calls execute inside the interactive session.

use crate::video::Display;
use serde::{Deserialize, Serialize};

/// Result of applying a host display configuration.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct Applied {
    /// Whether the display configuration or resolution changed (stream should reopen).
    pub changed: bool,
    /// Specific display bounds to capture when a virtual display is active.
    pub display: Option<Display>,
}

/// Session-scoped RAII controller for dynamic host resolution & macOS Virtual Retina Display.
///
/// Updates in place across consecutive resizes without prematurely restoring the
/// previous mode, and restores the original display state (and removes any
/// virtual display) on [`DisplayModeState::restore`] or [`Drop`].
pub struct DisplayModeState {
    remote: Option<u64>,
    active: bool,
    local: imp::State,
}

impl Default for DisplayModeState {
    /// Creates a new display mode controller, attaching to the session agent
    /// when running in helper mode.
    fn default() -> Self {
        let remote = crate::agent::link().map(|l| l.open_display_mode());
        Self {
            remote,
            active: false,
            local: imp::State::default(),
        }
    }
}

impl DisplayModeState {
    /// Applies a dynamic or preset host display resolution and Retina/HiDPI scale.
    ///
    /// Inputs: `width`×`height` target physical pixels; `scale` UI scale percent
    /// (`>= 125` enables Retina 2× HiDPI on macOS); `virtual_display` selects
    /// macOS `CGVirtualDisplay` (`None` defaults to enabled on macOS).
    /// Returns: `Some(Applied)` when applied or already at the requested mode,
    /// or `None` if unsupported or out of bounds.
    pub fn apply(
        &mut self,
        width: u32,
        height: u32,
        scale: u32,
        virtual_display: Option<bool>,
    ) -> Option<Applied> {
        if !(320..=7680).contains(&width) || !(240..=4320).contains(&height) {
            return None;
        }
        let applied = if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            link.apply_display_mode(id, width, height, scale, virtual_display)
        } else {
            self.local.apply(width, height, scale, virtual_display)
        };
        if applied.is_some() {
            self.active = true;
        }
        applied
    }

    /// Bootstraps a default 2880×1800 @ 2× Retina virtual display on a headless
    /// macOS host that has no active physical display.
    /// Returns: `Some(Applied)` if a virtual display was created.
    pub fn ensure_headless_display(&mut self) -> Option<Applied> {
        let applied = if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            link.ensure_headless_display(id)
        } else {
            self.local.ensure_headless_display()
        };
        if applied.is_some() {
            self.active = true;
        }
        applied
    }

    /// Restores the host's original display mode and removes any virtual display.
    /// Returns: `true` if a mode or virtual display was active and restored.
    pub fn restore(&mut self) -> bool {
        let was_active = self.active;
        self.active = false;
        if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            link.restore_display_mode(id) || was_active
        } else {
            self.local.restore() || was_active
        }
    }
}

impl Drop for DisplayModeState {
    fn drop(&mut self) {
        if let (Some(id), Some(link)) = (self.remote, crate::agent::link()) {
            link.close_display_mode(id);
        }
        let _ = self.local.restore();
    }
}

/// Computes normalized macOS logical points, backing pixels, and HiDPI flag
/// from a physical pixel request and scale percentage, matching Apple virtual
/// display minimum point bounds (`800×600`) and 8K backing limits.
///
/// Returns: `(logical_w, logical_h, pixel_w, pixel_h, want_hidpi)`.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
pub(crate) fn plan_retina(width: u32, height: u32, scale: u32) -> (u32, u32, u32, u32, bool) {
    const MIN_LONG: f64 = 800.0;
    const MIN_SHORT: f64 = 600.0;
    const MAX_W: u32 = 7680;
    const MAX_H: u32 = 4320;

    let eff_scale = if scale == 0 {
        200
    } else {
        scale.clamp(100, 300)
    };
    let want_hidpi = eff_scale >= 125;
    let density = if want_hidpi { 2u32 } else { 1u32 };

    let mut lw = ((f64::from(width) * 100.0 / f64::from(eff_scale)).round() as u32).max(1);
    let mut lh = ((f64::from(height) * 100.0 / f64::from(eff_scale)).round() as u32).max(1);

    // Respect Apple's minimum virtual display logical point bounds.
    let long = f64::from(lw.max(lh));
    let short = f64::from(lw.min(lh));
    let grow = (MIN_LONG / long).max(MIN_SHORT / short).max(1.0);
    if grow > 1.0 {
        lw = (f64::from(lw) * grow + 0.001).floor() as u32;
        lh = (f64::from(lh) * grow + 0.001).floor() as u32;
    }

    // Clamp to max backing dimensions and keep backing pixels even.
    let max_lw = MAX_W / density;
    let max_lh = MAX_H / density;
    if lw > max_lw || lh > max_lh {
        let ratio = (f64::from(max_lw) / f64::from(lw)).min(f64::from(max_lh) / f64::from(lh));
        lw = ((f64::from(lw) * ratio).floor() as u32).max(1);
        lh = ((f64::from(lh) * ratio).floor() as u32).max(1);
    }

    if !want_hidpi {
        lw = (lw & !1).max(2);
        lh = (lh & !1).max(2);
    }
    let pw = (lw * density).min(MAX_W) & !1;
    let ph = (lh * density).min(MAX_H) & !1;
    let lw = (pw / density).max(1);
    let lh = (ph / density).max(1);
    (lw, lh, pw, ph, want_hidpi)
}

/// A display mode's size: logical points and backing pixels.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct ModeSize {
    /// Width and height in points.
    pub points: (u32, u32),
    /// Width and height in pixels.
    pub pixels: (u32, u32),
}

/// Ranks a display mode for `pw`×`ph` backing pixels (lower is better):
/// first its density — with `want_hidpi` an exact 2× mode, then another
/// HiDPI mode, then a 1× mode last; without it a 1× mode — then its
/// distance from the wanted pixels, then a higher refresh rate.
/// Notes: regression: a 1× mode near the wanted pixels won over the 2× mode
/// for a Retina request, and the Mac drew at 1×.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
pub(crate) fn mode_score(mode: ModeSize, hz: f64, pw: u32, ph: u32, want_hidpi: bool) -> u64 {
    let ((lw, lh), (mpw, mph)) = (mode.points, mode.pixels);
    let hidpi = mpw > lw;
    let double = mpw == 2 * lw && mph == 2 * lh;
    let tier: u64 = match (want_hidpi, double, hidpi) {
        (true, true, _) | (false, _, false) => 0,
        (true, false, true) | (false, _, true) => 1,
        (true, false, false) => 2,
    };
    let dw = u64::from(mpw.abs_diff(pw));
    let dh = u64::from(mph.abs_diff(ph));
    let hz = hz.clamp(0.0, 240.0) as u64;
    (tier << 48) + (dw * dw + dh * dh) * 1000 + (240 - hz)
}

/// The size to register a `CGVirtualDisplayMode` at: the logical points with
/// HiDPI (WindowServer offers the mode on twice as many pixels), the pixels
/// at 1×.
/// Notes: regression: the mode was given in pixels, and WindowServer offered
/// no exact 2× mode for it, so the Mac drew a scaled 1× display.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
pub(crate) fn mode_points(lw: u32, lh: u32, pw: u32, ph: u32, hidpi: bool) -> (u32, u32) {
    if hidpi { (lw, lh) } else { (pw, ph) }
}

/// What a display configuration made apart (`display.select`) did.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub(crate) struct Selection {
    /// The mode chosen, when the display's modes could be read.
    pub chosen: Option<ModeSize>,
    /// The mode in force afterwards.
    pub current: Option<ModeSize>,
    /// Whether the mirroring asked for was set.
    pub mirrored: bool,
    /// Whether WindowServer took the configuration.
    pub configured: bool,
}

/// A display configuration made in a process of its own
/// (`kyokai-svc display-mode`, on its stdin): a process that configures a
/// virtual display keeps it from being removed until it exits, and does not
/// see the modes of one it made.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub(crate) struct SelectRequest {
    /// The display whose mode is set.
    pub display: u32,
    /// The mode wanted (logical points on backing pixels), if any.
    pub wanted: Option<ModeSize>,
    /// Whether a HiDPI (2×) mode is wanted.
    pub hidpi: bool,
    /// A mirroring to set: the first display mirrors the second, or stops
    /// mirroring when the second is 0.
    pub mirror: Option<(u32, u32)>,
}

impl SelectRequest {
    /// Whether the request names a display and sizes a display can have
    /// (checked where it crosses the FFI).
    #[cfg_attr(not(target_os = "macos"), allow(dead_code))]
    pub(crate) fn valid(&self) -> bool {
        let fits = |(w, h): (u32, u32)| (1..=16_384).contains(&w) && (1..=16_384).contains(&h);
        self.display != 0
            && self.wanted.is_none_or(|m| fits(m.points) && fits(m.pixels))
            && self.mirror.is_none_or(|(d, master)| d != 0 && d != master)
            && (self.wanted.is_some() || self.mirror.is_some())
    }
}

/// Picks the display to mirror onto a new virtual display: the main display
/// when it is a physical one, else the first online physical display.
/// Inputs: `online` lists each online display with whether it is virtual
/// (macOS's headless stub or a Kyokai display); `made` holds the virtual
/// displays this process made, whose model the process may not see.
/// Notes: regression: a lingering Kyokai virtual display that had become the
/// main display was mirrored onto the new one.
#[cfg_attr(not(target_os = "macos"), allow(dead_code))]
pub(crate) fn mirror_source(main: u32, online: &[(u32, bool)], made: &[u32]) -> Option<u32> {
    let physical =
        |id: u32| id != 0 && !made.contains(&id) && online.iter().any(|&(d, v)| d == id && !v);
    if physical(main) {
        return Some(main);
    }
    online.iter().map(|&(d, _)| d).find(|&d| physical(d))
}

/// Chooses a virtual display's mode for `kyokai-svc display-mode`
/// (`display.select`).
/// Inputs: `params`, a [`SelectRequest`], checked here.
/// Returns: the [`Selection`], or why the request was refused.
#[cfg(target_os = "macos")]
pub(crate) fn select_request(params: serde_json::Value) -> Result<serde_json::Value, String> {
    let req: SelectRequest =
        serde_json::from_value(params).map_err(|e| format!("bad display request: {e}"))?;
    if !req.valid() {
        return Err("bad display request".into());
    }
    let sel = imp::select(req, true);
    serde_json::to_value(sel).map_err(|e| e.to_string())
}

#[cfg(windows)]
mod imp {
    use super::Applied;
    use windows::Win32::Graphics::Gdi::{
        CDS_FULLSCREEN, CDS_TYPE, ChangeDisplaySettingsExW, DEVMODEW, DISP_CHANGE_SUCCESSFUL,
        DM_PELSHEIGHT, DM_PELSWIDTH, ENUM_CURRENT_SETTINGS, ENUM_DISPLAY_SETTINGS_MODE,
        EnumDisplaySettingsExW,
    };

    /// Windows session display state updated in place via `CDS_FULLSCREEN`.
    #[derive(Default)]
    pub struct State {
        active: bool,
        applied: Option<(u32, u32)>,
    }

    impl State {
        /// Finds the closest supported Windows display mode to `(width, height)`
        /// and applies it via `CDS_FULLSCREEN` so Windows also auto-restores on exit.
        pub fn apply(
            &mut self,
            width: u32,
            height: u32,
            _scale: u32,
            _virtual_display: Option<bool>,
        ) -> Option<Applied> {
            let mut cur = DEVMODEW {
                dmSize: std::mem::size_of::<DEVMODEW>() as u16,
                ..Default::default()
            };
            // SAFETY: querying current primary display settings into initialized DEVMODEW.
            if !unsafe {
                EnumDisplaySettingsExW(None, ENUM_CURRENT_SETTINGS, &mut cur, Default::default())
            }
            .as_bool()
            {
                return None;
            }
            let mut best: Option<DEVMODEW> = None;
            let mut best_score = u64::MAX;
            let mut idx = 0u32;
            loop {
                let mut mode = DEVMODEW {
                    dmSize: std::mem::size_of::<DEVMODEW>() as u16,
                    ..Default::default()
                };
                // SAFETY: enumerating display modes into initialized DEVMODEW.
                if !unsafe {
                    EnumDisplaySettingsExW(
                        None,
                        ENUM_DISPLAY_SETTINGS_MODE(idx),
                        &mut mode,
                        Default::default(),
                    )
                }
                .as_bool()
                {
                    break;
                }
                idx += 1;
                if mode.dmBitsPerPel != cur.dmBitsPerPel {
                    continue;
                }
                let dw = mode.dmPelsWidth.abs_diff(width) as u64;
                let dh = mode.dmPelsHeight.abs_diff(height) as u64;
                let score = (dw * dw + dh * dh) * 1000
                    + (1000u64.saturating_sub(u64::from(mode.dmDisplayFrequency)));
                if score < best_score {
                    best_score = score;
                    best = Some(mode);
                }
            }
            let mut chosen = best?;
            if chosen.dmPelsWidth == cur.dmPelsWidth && chosen.dmPelsHeight == cur.dmPelsHeight {
                self.applied = Some((cur.dmPelsWidth, cur.dmPelsHeight));
                return Some(Applied {
                    changed: false,
                    display: None,
                });
            }
            chosen.dmFields = DM_PELSWIDTH | DM_PELSHEIGHT;
            // SAFETY: applying enumerated display mode with CDS_FULLSCREEN.
            let rc = unsafe {
                ChangeDisplaySettingsExW(None, Some(&chosen), None, CDS_FULLSCREEN, None)
            };
            if rc == DISP_CHANGE_SUCCESSFUL {
                self.active = true;
                self.applied = Some((chosen.dmPelsWidth, chosen.dmPelsHeight));
                Some(Applied {
                    changed: true,
                    display: None,
                })
            } else {
                None
            }
        }

        /// Headless virtual display bootstrap is macOS-only.
        pub fn ensure_headless_display(&mut self) -> Option<Applied> {
            None
        }

        /// Restores the registry default display mode if changed by this session.
        pub fn restore(&mut self) -> bool {
            if !self.active {
                return false;
            }
            self.active = false;
            self.applied = None;
            // SAFETY: passing None restores the registry default display mode.
            let _ = unsafe { ChangeDisplaySettingsExW(None, None, None, CDS_TYPE(0), None) };
            true
        }
    }
}

#[cfg(target_os = "macos")]
mod imp {
    use super::{
        Applied, ModeSize, SelectRequest, Selection, mirror_source, mode_points, mode_score,
        plan_retina,
    };
    use dispatch2::{DispatchQueue, DispatchRetained};
    use objc2::rc::{Allocated, Retained};
    use objc2::runtime::{AnyClass, AnyObject, Bool, Sel};
    use objc2::{msg_send, sel};
    use objc2_core_foundation::{CGPoint, CGSize};
    use objc2_foundation::{NSArray, NSObject, NSString};
    use std::ffi::c_void;
    use std::io::{Read, Write};
    use std::process::{Command, Stdio};
    use std::sync::Mutex;
    use std::sync::atomic::{AtomicU32, Ordering};
    use std::time::Duration;
    use std::time::Instant;

    type CGDirectDisplayID = u32;
    type CGDisplayModeRef = *mut c_void;
    type CGDisplayConfigRef = *mut c_void;
    type CFArrayRef = *const c_void;
    type CFDictionaryRef = *const c_void;
    type CFStringRef = *const c_void;
    type CFBooleanRef = *const c_void;

    const K_CG_CONFIGURE_FOR_SESSION: u32 = 1;
    const K_CG_NULL_DIRECT_DISPLAY: CGDirectDisplayID = 0;
    /// FourCC `'virt'` reported by `CGDisplayModelNumber` for macOS's headless stub.
    const K_VIRTUAL_MODEL_NUMBER: u32 = 0x7669_7274;
    /// How long WindowServer may take to offer a virtual display's new modes.
    const MODE_WAIT: Duration = Duration::from_millis(1000);
    /// How often the modes are looked at meanwhile.
    const MODE_POLL: Duration = Duration::from_millis(25);

    static NEXT_SERIAL: AtomicU32 = AtomicU32::new(1);
    /// The product (and model number) of Kyokai's virtual displays.
    const K_KYOKAI_PRODUCT: u32 = 0x4B59;
    /// How long a `kyokai-svc display-mode` process may take (within the
    /// session agent's answer time).
    const APART_WAIT: Duration = Duration::from_millis(2000);
    /// The virtual displays this process made: Core Graphics may not tell
    /// this process their model.
    static MADE: Mutex<Vec<CGDirectDisplayID>> = Mutex::new(Vec::new());

    /// Whether a display model is a virtual display's: macOS's headless stub
    /// or one of Kyokai's.
    fn virtual_model(model: u32) -> bool {
        model == K_VIRTUAL_MODEL_NUMBER || model == K_KYOKAI_PRODUCT
    }

    #[link(name = "CoreGraphics", kind = "framework")]
    unsafe extern "C" {
        static kCGDisplayShowDuplicateLowResolutionModes: CFStringRef;
        fn CGMainDisplayID() -> CGDirectDisplayID;
        fn CGGetOnlineDisplayList(
            max_displays: u32,
            online_displays: *mut CGDirectDisplayID,
            display_count: *mut u32,
        ) -> i32;
        fn CGDisplayModelNumber(display: CGDirectDisplayID) -> u32;
        fn CGDisplayCopyDisplayMode(display: CGDirectDisplayID) -> CGDisplayModeRef;
        fn CGDisplayCopyAllDisplayModes(
            display: CGDirectDisplayID,
            options: CFDictionaryRef,
        ) -> CFArrayRef;
        fn CGDisplayModeGetWidth(mode: CGDisplayModeRef) -> usize;
        fn CGDisplayModeGetHeight(mode: CGDisplayModeRef) -> usize;
        fn CGDisplayModeGetPixelWidth(mode: CGDisplayModeRef) -> usize;
        fn CGDisplayModeGetPixelHeight(mode: CGDisplayModeRef) -> usize;
        fn CGDisplayModeGetRefreshRate(mode: CGDisplayModeRef) -> f64;
        fn CGBeginDisplayConfiguration(config: *mut CGDisplayConfigRef) -> i32;
        fn CGConfigureDisplayWithDisplayMode(
            config: CGDisplayConfigRef,
            display: CGDirectDisplayID,
            mode: CGDisplayModeRef,
            options: CFDictionaryRef,
        ) -> i32;
        fn CGConfigureDisplayMirrorOfDisplay(
            config: CGDisplayConfigRef,
            display: CGDirectDisplayID,
            master: CGDirectDisplayID,
        ) -> i32;
        fn CGCompleteDisplayConfiguration(config: CGDisplayConfigRef, option: u32) -> i32;
        fn CGCancelDisplayConfiguration(config: CGDisplayConfigRef) -> i32;
    }

    #[link(name = "CoreFoundation", kind = "framework")]
    unsafe extern "C" {
        static kCFBooleanTrue: CFBooleanRef;
        static kCFTypeDictionaryKeyCallBacks: c_void;
        static kCFTypeDictionaryValueCallBacks: c_void;
        fn CFDictionaryCreate(
            allocator: *const c_void,
            keys: *const *const c_void,
            values: *const *const c_void,
            num_values: isize,
            key_callbacks: *const c_void,
            value_callbacks: *const c_void,
        ) -> CFDictionaryRef;
        fn CFArrayGetCount(array: CFArrayRef) -> isize;
        fn CFArrayGetValueAtIndex(array: CFArrayRef, idx: isize) -> *const c_void;
        fn CFRelease(cf: *const c_void);
    }

    /// macOS session display state: owns either an active `CGVirtualDisplay`
    /// (with optional physical display mirroring) or a saved physical `CGDisplayModeRef`.
    #[derive(Default)]
    pub struct State {
        vdisp: Option<Retained<NSObject>>,
        vdisp_id: CGDirectDisplayID,
        /// The backing pixels the virtual display was made for (its
        /// descriptor's `maxPixelsWide`/`maxPixelsHigh`).
        max_pixels: (u32, u32),
        /// The queue the virtual display's descriptor was given, kept for
        /// the display's life.
        queue: Option<DispatchRetained<DispatchQueue>>,
        mirrored_physical: Option<CGDirectDisplayID>,
        orig_physical: Option<(CGDirectDisplayID, CGDisplayModeRef)>,
        last_spec: Option<(u32, u32, bool, bool)>,
    }

    // SAFETY: `State` exclusively owns its `CGVirtualDisplay`, its queue and
    // its saved `CGDisplayModeRef` and is only accessed serially under
    // `&mut self`.
    unsafe impl Send for State {}

    /// Reports whether this Mac currently has no attached physical monitor
    /// (zero online displays, or only macOS's `'virt'` headless stub).
    fn is_headless() -> bool {
        let mut ids = [0 as CGDirectDisplayID; 16];
        let mut count = 0u32;
        // SAFETY: `ids` holds 16 elements and `count` receives the online display count.
        if unsafe { CGGetOnlineDisplayList(ids.len() as u32, ids.as_mut_ptr(), &mut count) } != 0 {
            return false;
        }
        if count == 0 {
            return true;
        }
        let n = (count as usize).min(ids.len());
        // SAFETY: querying model number of online displays returned by CoreGraphics.
        ids[..n]
            .iter()
            .all(|&id| virtual_model(unsafe { CGDisplayModelNumber(id) }))
    }

    /// Creates the options dictionary requesting duplicate low-resolution modes
    /// alongside Retina HiDPI modes from `CGDisplayCopyAllDisplayModes`.
    ///
    /// SAFETY: caller must `CFRelease` the returned non-null dictionary.
    unsafe fn duplicate_modes_dict() -> CFDictionaryRef {
        // SAFETY: CoreFoundation dictionary creation with standard CFType callbacks.
        unsafe {
            let keys = [kCGDisplayShowDuplicateLowResolutionModes];
            let vals = [kCFBooleanTrue];
            CFDictionaryCreate(
                std::ptr::null(),
                keys.as_ptr(),
                vals.as_ptr(),
                1,
                &raw const kCFTypeDictionaryKeyCallBacks,
                &raw const kCFTypeDictionaryValueCallBacks,
            )
        }
    }

    /// The points and backing pixels of a display mode.
    ///
    /// SAFETY: `mode` must be a valid, non-null `CGDisplayModeRef`.
    unsafe fn mode_size(mode: CGDisplayModeRef) -> ModeSize {
        // SAFETY: plain reads of a valid mode (caller's contract).
        unsafe {
            ModeSize {
                points: (
                    CGDisplayModeGetWidth(mode) as u32,
                    CGDisplayModeGetHeight(mode) as u32,
                ),
                pixels: (
                    CGDisplayModeGetPixelWidth(mode) as u32,
                    CGDisplayModeGetPixelHeight(mode) as u32,
                ),
            }
        }
    }

    /// A display's current mode, or `None` when Core Graphics gives none
    /// (the master of a mirror set may have none of its own).
    fn current_mode(display: CGDirectDisplayID) -> Option<ModeSize> {
        // SAFETY: the copied mode, when not null, is read and released.
        unsafe {
            let mode = CGDisplayCopyDisplayMode(display);
            if mode.is_null() {
                return None;
            }
            let size = mode_size(mode);
            CFRelease(mode.cast_const());
            Some(size)
        }
    }

    /// A display's modes, duplicate low-resolution (HiDPI) modes included;
    /// the array is released on drop, and the mode references it hands out
    /// are valid while it lives.
    struct Modes(CFArrayRef);

    impl Modes {
        /// The modes `display` offers now, or `None` (always for a virtual
        /// display this process made: Core Graphics does not list its
        /// modes to its maker).
        /// Notes: regression: `then_some(Modes(modes))` built the value
        /// eagerly, so a null array was dropped and released, and
        /// `CFRelease(NULL)` aborted the session agent on every resize.
        fn of(display: CGDirectDisplayID) -> Option<Modes> {
            // SAFETY: the options dictionary is released after the copy; the
            // copied array is owned by the returned `Modes`.
            unsafe {
                let opts = duplicate_modes_dict();
                let modes = CGDisplayCopyAllDisplayModes(display, opts);
                if !opts.is_null() {
                    CFRelease(opts);
                }
                if modes.is_null() {
                    None
                } else {
                    Some(Modes(modes))
                }
            }
        }

        /// The mode closest to `pw`×`ph` backing pixels at the wanted
        /// density (`mode_score`), with its size.
        fn best(&self, pw: u32, ph: u32, want_hidpi: bool) -> Option<(CGDisplayModeRef, ModeSize)> {
            let mut best: Option<(CGDisplayModeRef, ModeSize, u64)> = None;
            // SAFETY: indices within the array's count; every element of a
            // display mode array is a `CGDisplayModeRef`.
            unsafe {
                for i in 0..CFArrayGetCount(self.0) {
                    let m = CFArrayGetValueAtIndex(self.0, i).cast_mut();
                    if m.is_null() {
                        continue;
                    }
                    let size = mode_size(m);
                    if size.points.0 == 0
                        || size.points.1 == 0
                        || size.pixels.0 == 0
                        || size.pixels.1 == 0
                    {
                        continue;
                    }
                    let score =
                        mode_score(size, CGDisplayModeGetRefreshRate(m), pw, ph, want_hidpi);
                    if best.is_none_or(|b| score < b.2) {
                        best = Some((m, size, score));
                    }
                }
            }
            best.map(|(m, size, _)| (m, size))
        }
    }

    impl Drop for Modes {
        fn drop(&mut self) {
            // SAFETY: the array was copied (owned) in `Modes::of`.
            unsafe { CFRelease(self.0) };
        }
    }

    /// Applies, in one session-scoped display configuration, `mode` to
    /// `display` and the mirroring `mirror` gives (`(display, master)`).
    /// Returns: whether WindowServer took the configuration.
    /// Notes: a mode set outside a configuration is ignored for the master of
    /// a mirror set, so both always go through one.
    ///
    /// SAFETY: `mode`, when given, must be a valid `CGDisplayModeRef` of `display`.
    unsafe fn configure(
        display: CGDirectDisplayID,
        mode: Option<CGDisplayModeRef>,
        mirror: Option<(CGDirectDisplayID, CGDirectDisplayID)>,
    ) -> bool {
        // SAFETY: a display configuration that is completed or cancelled on
        // every path; the mode is valid (caller's contract).
        unsafe {
            let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
            if CGBeginDisplayConfiguration(&mut cfg) != 0 || cfg.is_null() {
                return false;
            }
            let mode_ok = mode.is_none_or(|m| {
                CGConfigureDisplayWithDisplayMode(cfg, display, m, std::ptr::null()) == 0
            });
            let mirror_ok = mirror
                .is_none_or(|(d, master)| CGConfigureDisplayMirrorOfDisplay(cfg, d, master) == 0);
            if mode_ok && mirror_ok {
                CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION) == 0
            } else {
                let _ = CGCancelDisplayConfiguration(cfg);
                false
            }
        }
    }

    /// Makes `req`'s configuration in one session-scoped display
    /// configuration: the mode of `req.display` closest to `req.wanted`
    /// (`mode_score`) and `req.mirror`, then the mode alone if the mirroring
    /// is refused.
    /// Inputs: `wait` keeps looking for the display's modes while Core
    /// Graphics lists none (a process sees a new display's modes a moment
    /// after it appears); without it, none listed means no mode is set.
    /// Returns: the mode chosen, the mode in force afterwards and what
    /// WindowServer took.
    pub(super) fn select(req: SelectRequest, wait: bool) -> Selection {
        let display = req.display;
        let mut list = None;
        if let Some(wanted) = req.wanted {
            let (pw, ph) = wanted.pixels;
            let deadline = Instant::now() + MODE_WAIT;
            loop {
                match Modes::of(display) {
                    Some(modes) => {
                        let exact = modes
                            .best(pw, ph, req.hidpi)
                            .is_some_and(|(_, size)| size == wanted);
                        list = Some(modes);
                        if exact {
                            break;
                        }
                    }
                    None if !wait => break,
                    None => {}
                }
                if Instant::now() >= deadline {
                    break;
                }
                std::thread::sleep(MODE_POLL);
            }
        }
        let best = req
            .wanted
            .and_then(|w| list.as_ref()?.best(w.pixels.0, w.pixels.1, req.hidpi));
        let mode = best.map(|(m, _)| m);
        let mut sel = Selection {
            chosen: best.map(|(_, size)| size),
            ..Selection::default()
        };
        if mode.is_some() || req.mirror.is_some() {
            // SAFETY: `mode` comes from `list`, alive here.
            sel.configured = unsafe { configure(display, mode, req.mirror) };
            sel.mirrored = sel.configured && req.mirror.is_some();
            if !sel.configured && req.mirror.is_some() && mode.is_some() {
                // SAFETY: as above.
                sel.configured = unsafe { configure(display, mode, None) };
            }
        }
        drop(list);
        sel.current = current_mode(display);
        sel
    }

    /// Makes `req`'s configuration in a `kyokai-svc display-mode` process
    /// started for it, so that this process sees the modes of a virtual
    /// display it made and does not keep it from being removed by having
    /// configured it.
    /// Returns: what the process did, or what this process did itself when
    /// none could run (a core loaded by another program).
    fn configure_apart(req: SelectRequest) -> Selection {
        match run_apart(&req) {
            Ok(sel) => sel,
            Err(e) => {
                log::warn!("display_mode: the display-mode process failed ({e}); configuring here");
                select(req, false)
            }
        }
    }

    /// Runs this protected `kyokai-svc` as `display-mode` with `req` on its
    /// stdin and reads its [`Selection`] from its stdout.
    /// Side effects: starts a child process, killed after `APART_WAIT`.
    fn run_apart(req: &SelectRequest) -> Result<Selection, String> {
        let exe = std::env::current_exe().map_err(|e| e.to_string())?;
        if exe.file_stem().is_none_or(|s| s != "kyokai-svc") {
            return Err("not started by kyokai-svc".into());
        }
        let body = serde_json::to_vec(req).map_err(|e| e.to_string())?;
        let mut child = Command::new(&exe)
            .arg("display-mode")
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .spawn()
            .map_err(|e| e.to_string())?;
        // The request is written whole and stdin closed (dropped) at once.
        let wrote = child.stdin.take().map(|mut i| i.write_all(&body));
        let deadline = Instant::now() + APART_WAIT;
        let status = loop {
            match child.try_wait() {
                Ok(Some(status)) => break status,
                Ok(None) if Instant::now() < deadline => std::thread::sleep(MODE_POLL),
                _ => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return Err("no answer in time".into());
                }
            }
        };
        if !matches!(wrote, Some(Ok(()))) || !status.success() {
            return Err(format!("it ended with {status}"));
        }
        let mut out = String::new();
        child
            .stdout
            .take()
            .ok_or("no output")?
            .read_to_string(&mut out)
            .map_err(|e| e.to_string())?;
        serde_json::from_str(out.trim()).map_err(|e| format!("bad answer: {e}"))
    }

    /// The physical display to mirror onto a new virtual display
    /// (`mirror_source`), if any.
    fn mirror_target() -> Option<CGDirectDisplayID> {
        let mut ids = [0 as CGDirectDisplayID; 16];
        let mut count = 0u32;
        // SAFETY: `ids` holds 16 elements and `count` receives the online display count.
        if unsafe { CGGetOnlineDisplayList(ids.len() as u32, ids.as_mut_ptr(), &mut count) } != 0 {
            return None;
        }
        let n = (count as usize).min(ids.len());
        // SAFETY: plain Core Graphics queries of the online displays.
        let online: Vec<(CGDirectDisplayID, bool)> = ids[..n]
            .iter()
            .map(|&id| (id, virtual_model(unsafe { CGDisplayModelNumber(id) })))
            .collect();
        let made = MADE.lock().map(|m| m.clone()).unwrap_or_default();
        // SAFETY: a plain Core Graphics query.
        mirror_source(unsafe { CGMainDisplayID() }, &online, &made)
    }

    /// Whether `obj` answers `sel`: the private `CGVirtualDisplay*` classes
    /// change between macOS releases, and an unknown selector raises.
    fn responds(obj: &NSObject, sel: Sel) -> bool {
        // SAFETY: `respondsToSelector:` takes a selector and returns a BOOL.
        let ok: Bool = unsafe { msg_send![obj, respondsToSelector: sel] };
        ok.as_bool()
    }

    impl State {
        /// Applies dynamic resolution / Retina HiDPI via `CGVirtualDisplay`
        /// (default on macOS, or when headless) or physical display mode switching.
        pub fn apply(
            &mut self,
            width: u32,
            height: u32,
            scale: u32,
            virtual_display: Option<bool>,
        ) -> Option<Applied> {
            let (lw, lh, pw, ph, want_hidpi) = plan_retina(width, height, scale);
            let headless = is_headless();
            let use_virtual = virtual_display.unwrap_or(true) || headless;

            if use_virtual {
                if let Some(applied) = self.apply_virtual(lw, lh, pw, ph, want_hidpi, headless) {
                    return Some(applied);
                }
                if headless {
                    return None;
                }
            }
            self.apply_physical(pw, ph, want_hidpi)
        }

        /// Bootstraps a 2880×1800 @ 2× Retina virtual display when no physical
        /// monitor is attached.
        pub fn ensure_headless_display(&mut self) -> Option<Applied> {
            if self.vdisp.is_some() || !is_headless() {
                return None;
            }
            self.apply(2880, 1800, 200, Some(true))
        }

        /// Creates the `CGVirtualDisplay` ("Kyokai Retina Display") for up to
        /// `pw`×`ph` backing pixels.
        /// Returns: `None` when macOS lacks or refuses the private classes.
        ///
        /// SAFETY: messages macOS's private `CGVirtualDisplay*` classes with
        /// the property types their binaries declare; optional selectors are
        /// checked first.
        unsafe fn create_virtual(&mut self, pw: u32, ph: u32, want_hidpi: bool) -> Option<()> {
            let desc_cls = AnyClass::get(c"CGVirtualDisplayDescriptor")?;
            let disp_cls = AnyClass::get(c"CGVirtualDisplay")?;
            // SAFETY: see the function's contract.
            unsafe {
                let desc: Option<Retained<NSObject>> = msg_send![desc_cls, new];
                let desc = desc?;
                let queue = DispatchQueue::new("com.yuanzhe.kyokai.vdisplay", None);
                let queue_obj: &AnyObject = &*(&*queue as *const DispatchQueue).cast();
                if responds(&desc, sel!(setQueue:)) {
                    let () = msg_send![&*desc, setQueue: queue_obj];
                } else if responds(&desc, sel!(setDispatchQueue:)) {
                    let () = msg_send![&*desc, setDispatchQueue: queue_obj];
                }
                let name = NSString::from_str("Kyokai Retina Display");
                let () = msg_send![&*desc, setName: &*name];
                // The largest backing this display may show: WindowServer
                // offers the 2× mode for the size asked when it fits.
                let () = msg_send![&*desc, setMaxPixelsWide: pw];
                let () = msg_send![&*desc, setMaxPixelsHigh: ph];
                let ppi = if want_hidpi { 220.0 } else { 110.0 };
                let size_mm = CGSize {
                    width: 25.4 * f64::from(pw) / ppi,
                    height: 25.4 * f64::from(ph) / ppi,
                };
                let () = msg_send![&*desc, setSizeInMillimeters: size_mm];
                let () = msg_send![&*desc, setRedPrimary: CGPoint { x: 0.6797, y: 0.3203 }];
                let () = msg_send![&*desc, setGreenPrimary: CGPoint { x: 0.2559, y: 0.6983 }];
                let () = msg_send![&*desc, setBluePrimary: CGPoint { x: 0.1494, y: 0.0557 }];
                let () = msg_send![&*desc, setWhitePoint: CGPoint { x: 0.3125, y: 0.3291 }];
                let serial = NEXT_SERIAL.fetch_add(1, Ordering::Relaxed);
                let () = msg_send![&*desc, setVendorID: 505_u32];
                let () = msg_send![&*desc, setProductID: K_KYOKAI_PRODUCT];
                if responds(&desc, sel!(setSerialNum:)) {
                    let () = msg_send![&*desc, setSerialNum: serial];
                } else if responds(&desc, sel!(setSerialNumber:)) {
                    let () = msg_send![&*desc, setSerialNumber: serial];
                }

                let alloc: Allocated<NSObject> = msg_send![disp_cls, alloc];
                let disp: Option<Retained<NSObject>> = msg_send![alloc, initWithDescriptor: &*desc];
                let disp = disp?;
                let id: CGDirectDisplayID = msg_send![&*disp, displayID];
                if id == K_CG_NULL_DIRECT_DISPLAY {
                    return None;
                }
                self.vdisp = Some(disp);
                self.vdisp_id = id;
                if let Ok(mut made) = MADE.lock() {
                    made.push(id);
                }
                self.max_pixels = (pw, ph);
                self.queue = Some(queue);
                Some(())
            }
        }

        /// Creates or updates a `CGVirtualDisplay` ("Kyokai Retina Display")
        /// with exact `(lw, lh)` logical points on `(pw, ph)` backing pixels
        /// (2× when `want_hidpi`), mirroring the physical main display onto
        /// it the first time.
        /// Notes: the display offers one mode of `lw`×`lh` points
        /// (`mode_points`), which WindowServer offers @ 2× on `pw`×`ph`
        /// pixels with `want_hidpi`; that mode and the
        /// mirroring are set in one configuration by a `kyokai-svc
        /// display-mode` process (`configure_apart`), and the points the
        /// display came up at are logged.
        fn apply_virtual(
            &mut self,
            lw: u32,
            lh: u32,
            pw: u32,
            ph: u32,
            want_hidpi: bool,
            headless: bool,
        ) -> Option<Applied> {
            let spec = (lw, lh, want_hidpi, true);
            if self.vdisp.is_some() && self.last_spec == Some(spec) {
                return Some(Applied {
                    changed: false,
                    display: crate::mac::display_by_id(self.vdisp_id),
                });
            }

            // Restore any prior physical mode change before switching to virtual.
            self.restore_physical();
            // A display is made for the largest backing it may show: a larger
            // one needs a new display.
            if self.vdisp.is_some() && (pw > self.max_pixels.0 || ph > self.max_pixels.1) {
                self.teardown_virtual();
            }

            let settings_cls = AnyClass::get(c"CGVirtualDisplaySettings")?;
            let mode_cls = AnyClass::get(c"CGVirtualDisplayMode")?;

            let mut phys_to_mirror: Option<CGDirectDisplayID> = None;
            if self.vdisp.is_none() {
                if !headless {
                    phys_to_mirror = mirror_target();
                }
                // SAFETY: see `create_virtual`.
                unsafe { self.create_virtual(pw, ph, want_hidpi)? };
            }

            // SAFETY: messages to the private `CGVirtualDisplaySettings` and
            // `CGVirtualDisplayMode` classes with their binaries' types; the
            // display configuration is done through `configure`.
            unsafe {
                let disp = self.vdisp.as_ref()?;
                // One mode, in points: with hiDPI, WindowServer offers it on
                // twice its size in pixels (the exact Retina mode) and comes
                // up in it; at 1× points and pixels are the same. Given in
                // pixels, the mode gave no `lw`×`lh` @ 2× (measured on macOS
                // 27: only 2× modes up to 1920 pixels wide, and the display
                // came up at a scaled 1× size).
                let (mw, mh) = mode_points(lw, lh, pw, ph, want_hidpi);
                let mode_alloc: Allocated<NSObject> = msg_send![mode_cls, alloc];
                let mode: Option<Retained<NSObject>> =
                    msg_send![mode_alloc, initWithWidth: mw, height: mh, refreshRate: 60.0_f64];
                let modes = NSArray::from_retained_slice(&[mode?]);

                let settings: Option<Retained<NSObject>> = msg_send![settings_cls, new];
                let settings = settings?;
                let hi_dpi: u32 = u32::from(want_hidpi);
                let () = msg_send![&*settings, setHiDPI: hi_dpi];
                if responds(&settings, sel!(setRotation:)) {
                    let () = msg_send![&*settings, setRotation: 0_u32];
                }
                let () = msg_send![&*settings, setModes: &*modes];

                let applied: Bool = msg_send![&**disp, applySettings: &*settings];
                if !applied.as_bool() {
                    log::warn!("display_mode: CGVirtualDisplay applySettings failed");
                    return None;
                }
            }

            let vdisp_id = self.vdisp_id;
            let wanted = ModeSize {
                points: (lw, lh),
                pixels: (pw, ph),
            };
            // The mode and the mirroring are set by a process of their own:
            // Core Graphics lists a virtual display's modes only to processes
            // other than its maker, and a display its maker configured stays
            // until the maker exits.
            let mirror =
                phys_to_mirror.filter(|&p| p != vdisp_id && self.mirrored_physical.is_none());
            let sel = configure_apart(SelectRequest {
                display: vdisp_id,
                wanted: Some(wanted),
                hidpi: want_hidpi,
                mirror: mirror.map(|p| (p, vdisp_id)),
            });
            if sel.mirrored {
                self.mirrored_physical = mirror;
            } else if mirror.is_some() {
                log::warn!("display_mode: mirroring onto the virtual display failed");
            }
            if !sel.configured {
                log::warn!("display_mode: setting the virtual display's mode failed");
            }
            // Wait briefly for WindowServer to publish the updated virtual
            // display bounds: `lw`×`lh` points when it came up Retina,
            // `pw`×`ph` when at 1× (the same pixels either way).
            let mut found = None;
            for _ in 0..16 {
                if let Some(d) = crate::mac::display_by_id(vdisp_id)
                    && ((d.width, d.height) == (lw, lh) || (d.width, d.height) == (pw, ph))
                {
                    found = Some(d);
                    break;
                }
                std::thread::sleep(Duration::from_millis(15));
            }
            if found.is_none() {
                found = crate::mac::display_by_id(vdisp_id);
            }

            crate::mac::set_virtual(Some((vdisp_id, pw, ph)));
            self.last_spec = Some(spec);
            let (chosen, current) = (sel.chosen, sel.current);
            let points = found.map(|d| (d.width, d.height));
            let retina = points == Some((lw, lh)) && want_hidpi;
            log::info!(
                "display_mode: macOS virtual Retina display id={vdisp_id} logical={lw}x{lh} pixels={pw}x{ph} hiDPI={want_hidpi} points={points:?} retina={retina} chosen={chosen:?} current={current:?} mirrored={:?}",
                self.mirrored_physical
            );
            if want_hidpi && !retina {
                log::warn!(
                    "display_mode: the virtual display shows {points:?} points on {pw}x{ph} pixels, not the {lw}x{lh} Retina mode"
                );
            }
            Some(Applied {
                changed: true,
                display: found,
            })
        }

        /// Switches the physical main display's CoreGraphics mode, preserving
        /// the original mode across consecutive resizes.
        fn apply_physical(&mut self, pw: u32, ph: u32, want_hidpi: bool) -> Option<Applied> {
            let spec = (pw, ph, want_hidpi, false);
            if self.vdisp.is_none() && self.orig_physical.is_some() && self.last_spec == Some(spec)
            {
                return Some(Applied {
                    changed: false,
                    display: None,
                });
            }
            self.teardown_virtual();

            // SAFETY: CoreGraphics display mode enumeration and session-scoped switch.
            unsafe {
                let display_id = CGMainDisplayID();
                if self.orig_physical.is_none() {
                    let orig_mode = CGDisplayCopyDisplayMode(display_id);
                    if orig_mode.is_null() {
                        return None;
                    }
                    self.orig_physical = Some((display_id, orig_mode));
                }
                let list = Modes::of(display_id)?;
                let (mode, size) = list.best(pw, ph, want_hidpi)?;
                if !configure(display_id, Some(mode), None) {
                    return None;
                }
                log::info!(
                    "display_mode: macOS physical display id={display_id} pixels={pw}x{ph} hiDPI={want_hidpi} chosen={size:?}"
                );
                self.last_spec = Some(spec);
                Some(Applied {
                    changed: true,
                    display: None,
                })
            }
        }

        /// Unmirrors any mirrored physical display and destroys the virtual display.
        fn teardown_virtual(&mut self) -> bool {
            let had = self.vdisp.is_some() || self.mirrored_physical.is_some();
            if let Some(phys_id) = self.mirrored_physical.take() {
                let none = K_CG_NULL_DIRECT_DISPLAY;
                // Apart, like the mirroring: see `configure_apart`.
                let _ = configure_apart(SelectRequest {
                    display: phys_id,
                    wanted: None,
                    hidpi: false,
                    mirror: Some((phys_id, none)),
                });
            }
            if had {
                crate::mac::set_virtual(None);
            }
            self.vdisp = None;
            self.vdisp_id = K_CG_NULL_DIRECT_DISPLAY;
            self.max_pixels = (0, 0);
            self.queue = None;
            self.last_spec = None;
            had
        }

        /// Restores the saved physical display mode and releases its CF reference.
        fn restore_physical(&mut self) -> bool {
            let Some((display_id, orig_mode)) = self.orig_physical.take() else {
                return false;
            };
            if orig_mode.is_null() {
                return false;
            }
            // SAFETY: restoring the saved display mode and releasing its CF reference.
            unsafe {
                let _ = configure(display_id, Some(orig_mode), None);
                CFRelease(orig_mode.cast_const());
            }
            true
        }

        /// Restores all virtual and physical display changes made by this session.
        pub fn restore(&mut self) -> bool {
            self.last_spec = None;
            let a = self.teardown_virtual();
            let b = self.restore_physical();
            a || b
        }
    }

    #[cfg(test)]
    mod tests {
        use super::Modes;

        /// A display whose modes Core Graphics does not give (as for the
        /// virtual display a process made itself) has none, and nothing is
        /// released (regression: `CFRelease(NULL)` aborted the session agent
        /// on every Dynamic resize).
        #[test]
        fn modes_of_a_display_without_modes_is_none() {
            assert!(Modes::of(0xFFFF_FFF0).is_none());
        }
    }
}

#[cfg(test)]
mod tests {
    use super::{ModeSize, SelectRequest, mirror_source, mode_points, mode_score, plan_retina};

    #[test]
    fn plan_retina_scales_and_clamps() {
        // 2x Retina controller pane (1200x800 logical -> 2400x1600 pixels @ 200%).
        assert_eq!(plan_retina(2400, 1600, 200), (1200, 800, 2400, 1600, true));
        // 150% Windows DPI controller -> HiDPI 2x backing at 1600x1067 logical.
        assert_eq!(plan_retina(2400, 1600, 150), (1600, 1067, 3200, 2134, true));
        // 100% standard density -> 1x non-HiDPI.
        assert_eq!(
            plan_retina(1920, 1080, 100),
            (1920, 1080, 1920, 1080, false)
        );
        // Small window grows to Apple's 800x600 logical minimum.
        let (lw, lh, pw, ph, hidpi) = plan_retina(800, 600, 200);
        assert!(hidpi);
        assert!(lw >= 800 && lh >= 600);
        assert_eq!((pw, ph), (lw * 2, lh * 2));
        // Oversized request stays within 7680x4320 backing pixels.
        let (lw, lh, pw, ph, hidpi) = plan_retina(7680, 4320, 150);
        assert!(hidpi);
        assert!(pw <= 7680 && ph <= 4320);
        assert_eq!((pw, ph), (lw * 2, lh * 2));
        // Every HiDPI plan is exactly 2x: the virtual display's mode matches it.
        for (w, h, s) in [
            (2880, 1800, 200),
            (3024, 1964, 200),
            (2560, 1440, 125),
            (1366, 768, 175),
        ] {
            let (lw, lh, pw, ph, hidpi) = plan_retina(w, h, s);
            assert!(hidpi);
            assert_eq!((pw, ph), (lw * 2, lh * 2), "plan_retina({w}, {h}, {s})");
        }
    }

    /// The mode a display list's scoring picks, by index.
    fn pick(modes: &[(ModeSize, f64)], pw: u32, ph: u32, hidpi: bool) -> usize {
        (0..modes.len())
            .min_by_key(|&i| mode_score(modes[i].0, modes[i].1, pw, ph, hidpi))
            .unwrap()
    }

    fn size(lw: u32, lh: u32, pw: u32, ph: u32) -> ModeSize {
        ModeSize {
            points: (lw, lh),
            pixels: (pw, ph),
        }
    }

    #[test]
    fn mode_score_prefers_exact_retina() {
        // Regression: a 1x mode with the wanted pixels' size near it won
        // over the 2x mode, and the Mac drew at 1x.
        let modes = [
            (size(1440, 900, 1440, 900), 60.0),
            (size(2880, 1800, 2880, 1800), 60.0),
            (size(1440, 900, 2880, 1800), 60.0),
            (size(720, 450, 1440, 900), 60.0),
        ];
        assert_eq!(pick(&modes, 2880, 1800, true), 2);
        // 1x wanted: the 1x mode of those pixels.
        assert_eq!(pick(&modes, 2880, 1800, false), 1);
        // Only 1x modes offered: the nearest of them.
        let plain = [
            (size(1440, 900, 1440, 900), 60.0),
            (size(2880, 1800, 2880, 1800), 60.0),
        ];
        assert_eq!(pick(&plain, 2880, 1800, true), 1);
        // A 2x mode far from the size still beats a HiDPI mode that is not 2x
        // and a 1x mode of the exact size.
        let odd = [
            (size(2880, 1800, 2880, 1800), 60.0),
            (size(1920, 1200, 2880, 1800), 60.0),
            (size(1280, 800, 2560, 1600), 60.0),
        ];
        assert_eq!(pick(&odd, 2880, 1800, true), 2);
        // Same size: the higher refresh rate.
        let rates = [
            (size(1440, 900, 2880, 1800), 30.0),
            (size(1440, 900, 2880, 1800), 60.0),
        ];
        assert_eq!(pick(&rates, 2880, 1800, true), 1);
    }

    /// The display mirrored onto a new virtual display is a physical one:
    /// never macOS's headless stub, a Kyokai display (by model) or one this
    /// process made (regression: a lingering Kyokai display that had become
    /// the main display was mirrored onto the new one).
    #[test]
    fn mirror_source_is_physical() {
        type Case<'a> = (u32, &'a [(u32, bool)], &'a [u32], Option<u32>);
        let cases: &[Case] = &[
            (1, &[(1, false)], &[], Some(1)),
            (100, &[(1, false), (100, true)], &[], Some(1)),
            (100, &[(100, false), (2, false)], &[100], Some(2)),
            (100, &[(100, true), (101, false)], &[101], None),
            (0, &[], &[], None),
        ];
        for &(main, online, made, want) in cases {
            assert_eq!(mirror_source(main, online, made), want, "main {main}");
        }
    }

    /// A configuration request crosses to the `display-mode` process as
    /// JSON and is checked there.
    #[test]
    fn select_request_crosses_and_is_checked() {
        let wanted = ModeSize {
            points: (1662, 851),
            pixels: (3324, 1702),
        };
        let req = SelectRequest {
            display: 98,
            wanted: Some(wanted),
            hidpi: true,
            mirror: Some((1, 98)),
        };
        let json = serde_json::to_string(&req).unwrap();
        assert_eq!(serde_json::from_str::<SelectRequest>(&json).unwrap(), req);
        assert!(req.valid());
        let unmirror = SelectRequest {
            display: 1,
            wanted: None,
            hidpi: false,
            mirror: Some((1, 0)),
        };
        assert!(unmirror.valid());
        for bad in [
            SelectRequest { display: 0, ..req },
            SelectRequest {
                mirror: Some((98, 98)),
                ..req
            },
            SelectRequest {
                mirror: Some((0, 98)),
                ..req
            },
            SelectRequest {
                wanted: Some(ModeSize {
                    points: (0, 851),
                    pixels: (3324, 1702),
                }),
                ..req
            },
            SelectRequest {
                wanted: None,
                mirror: None,
                ..req
            },
        ] {
            assert!(!bad.valid(), "{bad:?}");
        }
        assert!(serde_json::from_str::<SelectRequest>(r#"{"display":1,"extra":1}"#).is_err());
    }

    /// A Retina request registers the logical points (WindowServer offers
    /// them on twice the pixels); a 1× request the pixels (regression: the
    /// pixels were registered for Retina too, and no exact 2× mode came).
    #[test]
    fn mode_points_registers_points_for_retina() {
        let (lw, lh, pw, ph, hidpi) = plan_retina(3324, 1702, 200);
        assert_eq!((lw, lh, pw, ph, hidpi), (1662, 851, 3324, 1702, true));
        assert_eq!(mode_points(lw, lh, pw, ph, hidpi), (1662, 851));
        let (lw, lh, pw, ph, hidpi) = plan_retina(1662, 850, 100);
        assert_eq!(mode_points(lw, lh, pw, ph, hidpi), (1662, 850));
    }
}
