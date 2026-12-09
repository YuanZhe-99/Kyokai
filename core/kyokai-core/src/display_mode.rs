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
    use super::{Applied, plan_retina};
    use dispatch2::DispatchQueue;
    use objc2::msg_send;
    use objc2::rc::{Allocated, Retained};
    use objc2::runtime::{AnyClass, AnyObject, Bool};
    use objc2_core_foundation::{CGPoint, CGSize};
    use objc2_foundation::{NSArray, NSObject, NSString};
    use std::ffi::c_void;
    use std::sync::atomic::{AtomicU32, Ordering};
    use std::time::Duration;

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

    static NEXT_SERIAL: AtomicU32 = AtomicU32::new(1);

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
        fn CGDisplaySetDisplayMode(
            display: CGDirectDisplayID,
            mode: CGDisplayModeRef,
            options: CFDictionaryRef,
        ) -> i32;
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
        mirrored_physical: Option<CGDirectDisplayID>,
        orig_physical: Option<(CGDirectDisplayID, CGDisplayModeRef)>,
        last_spec: Option<(u32, u32, bool, bool)>,
    }

    // SAFETY: `State` exclusively owns its `CGVirtualDisplay` and saved
    // `CGDisplayModeRef` and is only accessed serially under `&mut self`.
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
            .all(|&id| unsafe { CGDisplayModelNumber(id) } == K_VIRTUAL_MODEL_NUMBER)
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

    /// Selects the closest `CGDisplayMode` on `display_id` for `(pixel_w, pixel_h, want_hidpi)`
    /// and activates it synchronously.
    unsafe fn select_best_mode(
        display_id: CGDirectDisplayID,
        pixel_w: u32,
        pixel_h: u32,
        want_hidpi: bool,
        session_config: bool,
    ) -> bool {
        // SAFETY: CoreGraphics display mode enumeration and activation; every CF object released.
        unsafe {
            let opts = duplicate_modes_dict();
            let modes = CGDisplayCopyAllDisplayModes(display_id, opts);
            if !opts.is_null() {
                CFRelease(opts);
            }
            if modes.is_null() {
                return false;
            }
            let count = CFArrayGetCount(modes);
            let mut best: CGDisplayModeRef = std::ptr::null_mut();
            let mut best_score = u64::MAX;
            for i in 0..count {
                let m = CFArrayGetValueAtIndex(modes, i).cast_mut();
                if m.is_null() {
                    continue;
                }
                let lw = CGDisplayModeGetWidth(m) as u32;
                let lh = CGDisplayModeGetHeight(m) as u32;
                let pw = CGDisplayModeGetPixelWidth(m) as u32;
                let ph = CGDisplayModeGetPixelHeight(m) as u32;
                if lw == 0 || lh == 0 || pw == 0 || ph == 0 {
                    continue;
                }
                let is_hidpi = pw > lw;
                let dw = pw.abs_diff(pixel_w) as u64;
                let dh = ph.abs_diff(pixel_h) as u64;
                let dpi_penalty = if is_hidpi == want_hidpi { 0 } else { 500_000 };
                let hz = CGDisplayModeGetRefreshRate(m).clamp(0.0, 240.0) as u64;
                let score = (dw * dw + dh * dh) * 1000 + dpi_penalty + (240 - hz);
                if score < best_score {
                    best_score = score;
                    best = m;
                }
            }
            let ok = if best.is_null() {
                false
            } else if session_config {
                let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
                if CGBeginDisplayConfiguration(&mut cfg) != 0 || cfg.is_null() {
                    false
                } else if CGConfigureDisplayWithDisplayMode(cfg, display_id, best, std::ptr::null())
                    == 0
                    && CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION) == 0
                {
                    true
                } else {
                    let _ = CGCancelDisplayConfiguration(cfg);
                    false
                }
            } else {
                CGDisplaySetDisplayMode(display_id, best, std::ptr::null()) == 0
            };
            CFRelease(modes);
            ok
        }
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

        /// Creates or updates a `CGVirtualDisplay` ("Kyokai Retina Display")
        /// with exact `(lw, lh)` logical points and `hiDPI` Retina backing.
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

            let desc_cls = AnyClass::get(c"CGVirtualDisplayDescriptor")?;
            let disp_cls = AnyClass::get(c"CGVirtualDisplay")?;
            let settings_cls = AnyClass::get(c"CGVirtualDisplaySettings")?;
            let mode_cls = AnyClass::get(c"CGVirtualDisplayMode")?;

            // SAFETY: interacting with macOS CoreGraphics private `CGVirtualDisplay*`
            // Objective-C classes using binary-verified property types and selectors.
            unsafe {
                let mut phys_to_mirror: Option<CGDirectDisplayID> = None;
                if self.vdisp.is_none() {
                    if !headless {
                        let main_id = CGMainDisplayID();
                        if main_id != K_CG_NULL_DIRECT_DISPLAY
                            && CGDisplayModelNumber(main_id) != K_VIRTUAL_MODEL_NUMBER
                        {
                            phys_to_mirror = Some(main_id);
                        }
                    }

                    let desc: Option<Retained<NSObject>> = msg_send![desc_cls, new];
                    let desc = desc?;
                    let queue = DispatchQueue::new("com.yuanzhe.kyokai.vdisplay", None);
                    let queue_obj: &AnyObject = &*(&*queue as *const DispatchQueue).cast();
                    let () = msg_send![&*desc, setDispatchQueue: queue_obj];
                    let name = NSString::from_str("Kyokai Retina Display");
                    let () = msg_send![&*desc, setName: &*name];
                    let () = msg_send![&*desc, setMaxPixelsWide: 7680_u32];
                    let () = msg_send![&*desc, setMaxPixelsHigh: 4320_u32];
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
                    let () = msg_send![&*desc, setProductID: 0x4B59_u32];
                    let () = msg_send![&*desc, setSerialNum: serial];

                    let alloc: Allocated<NSObject> = msg_send![disp_cls, alloc];
                    let disp: Option<Retained<NSObject>> =
                        msg_send![alloc, initWithDescriptor: &*desc];
                    let disp = disp?;
                    let id: CGDirectDisplayID = msg_send![&*disp, displayID];
                    if id == K_CG_NULL_DIRECT_DISPLAY {
                        return None;
                    }
                    self.vdisp = Some(disp);
                    self.vdisp_id = id;
                }

                let disp = self.vdisp.as_ref()?;
                let mode_alloc: Allocated<NSObject> = msg_send![mode_cls, alloc];
                let mode: Option<Retained<NSObject>> =
                    msg_send![mode_alloc, initWithWidth: lw, height: lh, refreshRate: 60.0_f64];
                let mode = mode?;
                let modes = NSArray::from_retained_slice(&[mode]);

                let settings: Option<Retained<NSObject>> = msg_send![settings_cls, new];
                let settings = settings?;
                let hi_dpi: u32 = u32::from(want_hidpi);
                let () = msg_send![&*settings, setHiDPI: hi_dpi];
                let () = msg_send![&*settings, setRotation: 0_u32];
                let () = msg_send![&*settings, setModes: &*modes];

                let applied: Bool = msg_send![&**disp, applySettings: &*settings];
                if !applied.as_bool() {
                    log::warn!("display_mode: CGVirtualDisplay applySettings failed");
                    return None;
                }

                let vdisp_id = self.vdisp_id;
                let _ = select_best_mode(vdisp_id, pw, ph, want_hidpi, false);

                if let Some(phys_id) = phys_to_mirror
                    && phys_id != vdisp_id
                    && self.mirrored_physical.is_none()
                {
                    let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
                    if CGBeginDisplayConfiguration(&mut cfg) == 0 && !cfg.is_null() {
                        if CGConfigureDisplayMirrorOfDisplay(cfg, phys_id, vdisp_id) == 0
                            && CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION) == 0
                        {
                            self.mirrored_physical = Some(phys_id);
                        } else {
                            let _ = CGCancelDisplayConfiguration(cfg);
                        }
                    }
                }

                // Wait briefly for WindowServer to publish the updated virtual display bounds.
                let mut found = None;
                for _ in 0..16 {
                    if let Some(d) = crate::mac::display_by_id(vdisp_id)
                        && d.width == lw
                        && d.height == lh
                    {
                        found = Some(d);
                        break;
                    }
                    std::thread::sleep(Duration::from_millis(15));
                }
                if found.is_none() {
                    found = crate::mac::display_by_id(vdisp_id);
                }

                self.last_spec = Some(spec);
                log::info!(
                    "display_mode: macOS virtual Retina display id={vdisp_id} logical={lw}x{lh} pixels={pw}x{ph} hiDPI={want_hidpi} mirrored={:?}",
                    self.mirrored_physical
                );
                Some(Applied {
                    changed: true,
                    display: found,
                })
            }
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
                if select_best_mode(display_id, pw, ph, want_hidpi, true) {
                    self.last_spec = Some(spec);
                    Some(Applied {
                        changed: true,
                        display: None,
                    })
                } else {
                    None
                }
            }
        }

        /// Unmirrors any mirrored physical display and destroys the virtual display.
        fn teardown_virtual(&mut self) -> bool {
            let had = self.vdisp.is_some() || self.mirrored_physical.is_some();
            if let Some(phys_id) = self.mirrored_physical.take() {
                // SAFETY: unmirroring the physical display for the current session.
                unsafe {
                    let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
                    if CGBeginDisplayConfiguration(&mut cfg) == 0 && !cfg.is_null() {
                        if CGConfigureDisplayMirrorOfDisplay(cfg, phys_id, K_CG_NULL_DIRECT_DISPLAY)
                            == 0
                        {
                            let _ = CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION);
                        } else {
                            let _ = CGCancelDisplayConfiguration(cfg);
                        }
                    }
                }
            }
            self.vdisp = None;
            self.vdisp_id = K_CG_NULL_DIRECT_DISPLAY;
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
                let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
                if CGBeginDisplayConfiguration(&mut cfg) == 0 && !cfg.is_null() {
                    if CGConfigureDisplayWithDisplayMode(
                        cfg,
                        display_id,
                        orig_mode,
                        std::ptr::null(),
                    ) == 0
                    {
                        let _ = CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION);
                    } else {
                        let _ = CGCancelDisplayConfiguration(cfg);
                    }
                }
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
}

#[cfg(test)]
mod tests {
    use super::plan_retina;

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
    }
}
