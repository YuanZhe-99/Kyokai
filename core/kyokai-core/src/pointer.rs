//! Relative 3D gaming mouse pointer lock (`kyokai_pointer_grab`, `kyokai_pointer_read`).
//!
//! Confines the OS cursor to the active viewer window and reports unbounded
//! relative `(dx, dy)` movement deltas in pixels without hitting screen edges.
//! Platforms without a native pointer-lock implementation return `false` cleanly
//! so normal absolute mouse input continues unaffected.

/// Enables or disables relative pointer grab on `window_handle`.
/// Inputs: `window_handle` — native `HWND` (Windows) or `NSWindow*` (macOS);
/// `grab` — `true` to lock, `false` to release.
/// Returns: `true` if the operation succeeded.
pub fn grab(window_handle: usize, grab: bool) -> bool {
    imp::grab(window_handle, grab)
}

/// Reads and resets the accumulated relative pointer delta `(dx, dy)` in pixels
/// since the previous call while grabbed.
/// Returns: `Some((dx, dy))` while grabbed, or `None` when not grabbed.
pub fn read() -> Option<(i32, i32)> {
    imp::read()
}

#[cfg(windows)]
mod imp {
    use std::sync::Mutex;
    use windows::Win32::Foundation::{HWND, POINT, RECT};
    use windows::Win32::Graphics::Gdi::ClientToScreen;
    use windows::Win32::UI::WindowsAndMessaging::{
        ClipCursor, GetClientRect, GetCursorPos, SetCursorPos,
    };

    struct State {
        hwnd: usize,
        center: POINT,
    }

    static GRABBED: Mutex<Option<State>> = Mutex::new(None);

    /// Confines the cursor to `window_handle`'s client rect and centers it,
    /// or releases `ClipCursor(None)` when `grab` is `false`.
    pub fn grab(window_handle: usize, grab: bool) -> bool {
        let Ok(mut guard) = GRABBED.lock() else {
            return false;
        };
        if !grab {
            *guard = None;
            // SAFETY: ClipCursor(None) releases any cursor confinement.
            let _ = unsafe { ClipCursor(None) };
            return true;
        }
        if window_handle == 0 {
            return false;
        }
        let hwnd = HWND(window_handle as *mut _);
        let mut rect = RECT::default();
        // SAFETY: querying the client area of a live window handle.
        if unsafe { GetClientRect(hwnd, &mut rect) }.is_err() {
            return false;
        }
        let mut tl = POINT {
            x: rect.left,
            y: rect.top,
        };
        let mut br = POINT {
            x: rect.right,
            y: rect.bottom,
        };
        // SAFETY: converting client coordinates to screen coordinates.
        unsafe {
            if !ClientToScreen(hwnd, &mut tl).as_bool() || !ClientToScreen(hwnd, &mut br).as_bool()
            {
                return false;
            }
        }
        let screen_rect = RECT {
            left: tl.x,
            top: tl.y,
            right: br.x,
            bottom: br.y,
        };
        let center = POINT {
            x: tl.x + (br.x - tl.x) / 2,
            y: tl.y + (br.y - tl.y) / 2,
        };
        // SAFETY: confining cursor to the window's screen rect and warping to center.
        unsafe {
            if ClipCursor(Some(&screen_rect)).is_err() {
                return false;
            }
            let _ = SetCursorPos(center.x, center.y);
        }
        *guard = Some(State {
            hwnd: window_handle,
            center,
        });
        true
    }

    /// Reads cursor displacement from the window center and re-centers the cursor.
    pub fn read() -> Option<(i32, i32)> {
        let guard = GRABBED.lock().ok()?;
        let st = guard.as_ref()?;
        if st.hwnd == 0 {
            return None;
        }
        let mut cur = POINT::default();
        // SAFETY: reading current cursor screen position and warping back to center.
        unsafe {
            if GetCursorPos(&mut cur).is_err() {
                return Some((0, 0));
            }
            let dx = cur.x - st.center.x;
            let dy = cur.y - st.center.y;
            if dx != 0 || dy != 0 {
                let _ = SetCursorPos(st.center.x, st.center.y);
            }
            Some((dx, dy))
        }
    }
}

#[cfg(target_os = "macos")]
mod imp {
    use std::sync::atomic::{AtomicBool, Ordering};

    #[link(name = "CoreGraphics", kind = "framework")]
    unsafe extern "C" {
        fn CGAssociateMouseAndMouseCursorPosition(connected: u32) -> i32;
        fn CGGetLastMouseDelta(dx: *mut i32, dy: *mut i32);
    }

    static GRABBED: AtomicBool = AtomicBool::new(false);

    /// Disassociates or re-associates macOS mouse motion from the cursor position.
    pub fn grab(_window_handle: usize, grab: bool) -> bool {
        // SAFETY: CoreGraphics mouse-cursor association toggle; zeroing delta on grab.
        unsafe {
            let err = CGAssociateMouseAndMouseCursorPosition(u32::from(!grab));
            if err != 0 {
                return false;
            }
            if grab {
                let (mut dx, mut dy) = (0i32, 0i32);
                CGGetLastMouseDelta(&mut dx, &mut dy);
            }
        }
        GRABBED.store(grab, Ordering::Release);
        true
    }

    /// Reads CoreGraphics relative mouse delta since the previous call.
    pub fn read() -> Option<(i32, i32)> {
        if !GRABBED.load(Ordering::Acquire) {
            return None;
        }
        let (mut dx, mut dy) = (0i32, 0i32);
        // SAFETY: `dx` and `dy` are valid stack pointers for `CGGetLastMouseDelta`.
        unsafe { CGGetLastMouseDelta(&mut dx, &mut dy) };
        Some((dx, dy))
    }
}

#[cfg(not(any(windows, target_os = "macos")))]
mod imp {
    /// Returns `false` when native pointer lock is not implemented on this platform.
    pub fn grab(_window_handle: usize, _grab: bool) -> bool {
        false
    }

    /// Returns `None` when native pointer lock is not active.
    pub fn read() -> Option<(i32, i32)> {
        None
    }
}
