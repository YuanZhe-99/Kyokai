//! Host dynamic display resolution & Retina/HiDPI mode management (`dynamic-display`).
//!
//! Temporarily switches the host's active display mode to match the controller's
//! requested physical pixel dimensions and HiDPI scale (Retina 2x on macOS,
//! `CDS_FULLSCREEN` on Windows), and restores the original display mode
//! automatically when [`DisplayModeGuard`] is dropped or restored.

/// RAII guard that restores the host's original display mode on drop.
pub struct DisplayModeGuard {
    #[cfg(windows)]
    _restore: bool,
    #[cfg(target_os = "macos")]
    display_id: u32,
    #[cfg(target_os = "macos")]
    orig_mode: *mut std::ffi::c_void,
}

// SAFETY: `DisplayModeGuard` owns its saved display mode reference exclusively
// and only touches CoreGraphics / Win32 display configuration on drop.
unsafe impl Send for DisplayModeGuard {}

/// Applies the closest host display mode matching `width`×`height` physical pixels
/// and `scale` percent (`>= 150` requests HiDPI/Retina on macOS).
/// Returns: `Some(DisplayModeGuard)` when a mode change was applied (or updated),
/// or `None` if unsupported or unchanged.
pub fn apply(width: u32, height: u32, scale: u32) -> Option<DisplayModeGuard> {
    if !(320..=7680).contains(&width) || !(240..=4320).contains(&height) {
        return None;
    }
    imp::apply(width, height, scale)
}

#[cfg(windows)]
mod imp {
    use super::DisplayModeGuard;
    use windows::Win32::Graphics::Gdi::{
        CDS_FULLSCREEN, CDS_TYPE, ChangeDisplaySettingsExW, DEVMODEW, DISP_CHANGE_SUCCESSFUL,
        DM_PELSHEIGHT, DM_PELSWIDTH, ENUM_CURRENT_SETTINGS, ENUM_DISPLAY_SETTINGS_MODE,
        EnumDisplaySettingsExW,
    };

    /// Finds the closest supported Windows display mode to `(width, height)` and
    /// applies it via `CDS_FULLSCREEN` so Windows also auto-restores on process exit.
    pub fn apply(width: u32, height: u32, _scale: u32) -> Option<DisplayModeGuard> {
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
        if cur.dmPelsWidth == width && cur.dmPelsHeight == height {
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
            // Prefer exact or closest pixel dimensions, then higher refresh rate.
            let score = (dw * dw + dh * dh) * 1000
                + (1000u64.saturating_sub(u64::from(mode.dmDisplayFrequency)));
            if score < best_score {
                best_score = score;
                best = Some(mode);
            }
        }
        let mut chosen = best?;
        chosen.dmFields = DM_PELSWIDTH | DM_PELSHEIGHT;
        // SAFETY: applying enumerated display mode with CDS_FULLSCREEN.
        let rc =
            unsafe { ChangeDisplaySettingsExW(None, Some(&chosen), None, CDS_FULLSCREEN, None) };
        if rc == DISP_CHANGE_SUCCESSFUL {
            Some(DisplayModeGuard { _restore: true })
        } else {
            None
        }
    }

    impl Drop for DisplayModeGuard {
        fn drop(&mut self) {
            // SAFETY: passing None restores the registry default display mode.
            let _ = unsafe { ChangeDisplaySettingsExW(None, None, None, CDS_TYPE(0), None) };
        }
    }
}

#[cfg(target_os = "macos")]
mod imp {
    use super::DisplayModeGuard;
    use std::ffi::c_void;

    type CGDirectDisplayID = u32;
    type CGDisplayModeRef = *mut c_void;
    type CGDisplayConfigRef = *mut c_void;
    type CFArrayRef = *const c_void;
    type CFDictionaryRef = *const c_void;
    type CFStringRef = *const c_void;
    type CFBooleanRef = *const c_void;

    const K_CG_CONFIGURE_FOR_SESSION: u32 = 1;

    #[link(name = "CoreGraphics", kind = "framework")]
    unsafe extern "C" {
        static kCGDisplayShowDuplicateLowResolutionModes: CFStringRef;
        fn CGMainDisplayID() -> CGDirectDisplayID;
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
        fn CGCompleteDisplayConfiguration(config: CGDisplayConfigRef, option: u32) -> i32;
        fn CGCancelDisplayConfiguration(config: CGDisplayConfigRef) -> i32;
    }

    #[link(name = "CoreFoundation", kind = "framework")]
    unsafe extern "C" {
        static kCFBooleanTrue: CFBooleanRef;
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

    /// Selects the closest macOS CoreGraphics display mode (including Retina HiDPI
    /// modes when `scale >= 150`) and applies it for the current session.
    pub fn apply(width: u32, height: u32, scale: u32) -> Option<DisplayModeGuard> {
        let want_hidpi = scale >= 150;
        // SAFETY: CoreGraphics display mode enumeration and session-scoped switch;
        // every CF/CG retained object is released on error or in Drop.
        unsafe {
            let display_id = CGMainDisplayID();
            let orig_mode = CGDisplayCopyDisplayMode(display_id);
            if orig_mode.is_null() {
                return None;
            }
            let keys = [kCGDisplayShowDuplicateLowResolutionModes as *const c_void];
            let vals = [kCFBooleanTrue as *const c_void];
            let opts = CFDictionaryCreate(
                std::ptr::null(),
                keys.as_ptr(),
                vals.as_ptr(),
                1,
                std::ptr::null(),
                std::ptr::null(),
            );
            let modes = CGDisplayCopyAllDisplayModes(display_id, opts);
            if !opts.is_null() {
                CFRelease(opts);
            }
            if modes.is_null() {
                CFRelease(orig_mode as *const c_void);
                return None;
            }
            let count = CFArrayGetCount(modes);
            let mut best: CGDisplayModeRef = std::ptr::null_mut();
            let mut best_score = u64::MAX;
            for i in 0..count {
                let m = CFArrayGetValueAtIndex(modes, i) as CGDisplayModeRef;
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
                let dw = pw.abs_diff(width) as u64;
                let dh = ph.abs_diff(height) as u64;
                let dpi_penalty = if is_hidpi == want_hidpi { 0 } else { 500_000 };
                let hz = CGDisplayModeGetRefreshRate(m).clamp(0.0, 240.0) as u64;
                let score = (dw * dw + dh * dh) * 1000 + dpi_penalty + (240 - hz);
                if score < best_score {
                    best_score = score;
                    best = m;
                }
            }
            if best.is_null() {
                CFRelease(modes);
                CFRelease(orig_mode as *const c_void);
                return None;
            }
            let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
            if CGBeginDisplayConfiguration(&mut cfg) != 0 || cfg.is_null() {
                CFRelease(modes);
                CFRelease(orig_mode as *const c_void);
                return None;
            }
            let ok = CGConfigureDisplayWithDisplayMode(cfg, display_id, best, std::ptr::null())
                == 0
                && CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION) == 0;
            if !ok {
                let _ = CGCancelDisplayConfiguration(cfg);
            }
            CFRelease(modes);
            if !ok {
                CFRelease(orig_mode as *const c_void);
                return None;
            }
            Some(DisplayModeGuard {
                display_id,
                orig_mode,
            })
        }
    }

    impl Drop for DisplayModeGuard {
        fn drop(&mut self) {
            if self.orig_mode.is_null() {
                return;
            }
            // SAFETY: restoring the saved display mode and releasing its CF reference.
            unsafe {
                let mut cfg: CGDisplayConfigRef = std::ptr::null_mut();
                if CGBeginDisplayConfiguration(&mut cfg) == 0 && !cfg.is_null() {
                    if CGConfigureDisplayWithDisplayMode(
                        cfg,
                        self.display_id,
                        self.orig_mode,
                        std::ptr::null(),
                    ) == 0
                    {
                        let _ = CGCompleteDisplayConfiguration(cfg, K_CG_CONFIGURE_FOR_SESSION);
                    } else {
                        let _ = CGCancelDisplayConfiguration(cfg);
                    }
                }
                CFRelease(self.orig_mode as *const c_void);
            }
        }
    }
}

#[cfg(not(any(windows, target_os = "macos")))]
mod imp {
    use super::DisplayModeGuard;

    /// Returns `None` on platforms without dynamic display mode switching.
    pub fn apply(_width: u32, _height: u32, _scale: u32) -> Option<DisplayModeGuard> {
        None
    }
}
