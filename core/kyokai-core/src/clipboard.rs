//! Clipboard sharing in a session (doc/en-us/remote-desktop.md,
//! "Clipboard"): while a session may share the clipboard, text or an image
//! copied on either side is offered to the other, and with `files` copied
//! files (crate::files moves them). What Kyokai itself put there (the
//! Device ID, a password) is never offered: on Windows its owner window is
//! Kyokai's, and on every system its text was recorded with [`mine`].

use base64::Engine;
use std::collections::VecDeque;
use std::hash::{DefaultHasher, Hash, Hasher};
use std::path::PathBuf;
use std::sync::{Arc, Condvar, Mutex};
use std::time::Duration;
use tokio::sync::mpsc;

/// Most text one side offers.
pub const MAX_TEXT: usize = 1 << 20;
/// Most pixels of an image one side offers (a 4K screenshot).
pub const MAX_PIXELS: u64 = 3840 * 2160;
/// Most pixels read from a local clipboard image before downscaling to fit
/// `MAX_PIXELS` (handles 5K/6K Retina screenshots and high-resolution copies).
const MAX_LOCAL_PIXELS: u64 = 64_000_000;
/// Most bytes of an image's PNG, so it fits one message in base64.
pub const MAX_PNG: usize = 3 << 20;
/// Most bytes of a local clipboard PNG read before downscaling/re-encoding.
#[cfg_attr(target_os = "android", allow(dead_code))]
const MAX_LOCAL_PNG: usize = 32 << 20;
/// Room kept below `MAX_PNG` so the base64 PNG and its JSON envelope fit
/// within `session::MAX_MESSAGE` (4 MiB).
const MAX_PNG_WIRE: usize = MAX_PNG - 64;
/// How often the clipboard is looked at for changes (it announces none).
const POLL: Duration = Duration::from_millis(200);
/// Retries when a clipboard change bumps the system serial before the source
/// app finishes writing or releases the clipboard lock.
const READ_RETRIES: u8 = 4;
/// Retries when writing to the system clipboard fails transiently (for
/// example, another Windows process briefly holding `OpenClipboard`).
const WRITE_RETRIES: usize = 10;
const WRITE_RETRY_WAIT: Duration = Duration::from_millis(20);
/// Texts of Kyokai's own that are remembered (see [`mine`]).
const MINE: usize = 8;

/// The last remote write to this clipboard. Other sessions must recognize it
/// even when their own watcher never saw the incoming packet.
#[derive(Clone, Copy, PartialEq, Eq)]
struct RemoteCopy {
    serial: Option<u32>,
    fingerprint: u64,
}

/// Serializes access and records provenance for the process's one system clipboard.
static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);

/// Runs one call on a clipboard, never two at once in this process.
/// Notes: every session shares its clipboard on a thread of its own, so a
/// controller connected to two devices read the macOS pasteboard from two
/// threads at once, which AppKit does not promise to survive (a controller's
/// engine died of a SIGSEGV on a thread of its own as a second session
/// started, while another thread was in `NSPasteboard`); arboard warns that
/// parallel calls fail, and on Windows may deadlock. The lock is held for the
/// call only, never across the waits between retries.
fn one<T>(calls: &Mutex<Option<RemoteCopy>>, call: impl FnOnce(&mut Option<RemoteCopy>) -> T) -> T {
    let mut held = calls.lock().unwrap_or_else(|e| e.into_inner());
    call(&mut held)
}

/// SHA-256 digests of the latest texts Kyokai put on the clipboard itself,
/// oldest first.
static MINE_DIGESTS: Mutex<VecDeque<[u8; 32]>> = Mutex::new(VecDeque::new());

/// Records a text Kyokai is about to put on the clipboard (a password, the
/// Device ID), so that no session of this process ever offers it.
/// Inputs: `digest` — SHA-256 of the text's UTF-8 bytes.
/// Side effects: remembers the digest, in place of the oldest of the last 8.
/// Notes: call it before the text is written, so the clipboard watch never
/// sees it unrecorded.
pub fn mine(digest: [u8; 32]) {
    let mut d = MINE_DIGESTS.lock().expect("clipboard digests");
    if d.contains(&digest) {
        return;
    }
    if d.len() == MINE {
        d.pop_front();
    }
    d.push_back(digest);
}

/// Whether an item is a text recorded with [`mine`].
fn is_mine(item: &Item) -> bool {
    let Item::Text(t) = item else {
        return false;
    };
    let digest: [u8; 32] = <sha2::Sha256 as sha2::Digest>::digest(t.as_bytes()).into();
    MINE_DIGESTS
        .lock()
        .expect("clipboard digests")
        .contains(&digest)
}

/// An image on a clipboard: RGBA pixels, row after row.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Image {
    pub width: u32,
    pub height: u32,
    pub rgba: Vec<u8>,
}

/// What one side offers the other.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Item {
    Text(String),
    Image(Image),
    /// An image as base64 PNG, as the session agent hands this computer's
    /// clipboard to the helper: forwarded, never decoded there.
    Png(String),
    /// Copied files and folders (on Windows `CF_HDROP`).
    Files(Vec<PathBuf>),
}

/// A clipboard: the system's, or a test double.
pub trait Clipboard: Send {
    /// A number that changes whenever the clipboard does, where the system
    /// keeps one; reading is skipped while it stays the same.
    fn serial(&mut self) -> Option<u32>;
    /// What the clipboard holds (files, then an image, then text), unless it
    /// is empty, something else, or Kyokai put it there.
    fn item(&mut self) -> Option<Item>;
    /// Like [`Clipboard::item`], skipping file lists when `allow_files` is
    /// false so apps that put both a temp file path and an image/text on the
    /// clipboard still share the image or text without `files` permission.
    fn item_for(&mut self, allow_files: bool) -> Option<Item> {
        let _ = allow_files;
        self.item()
    }
    /// Puts an item on the clipboard. Returns: whether it worked.
    fn set(&mut self, item: &Item) -> bool;
}

/// How a session opens its side's clipboard: the system's, or a test
/// double.
pub type Open = Arc<dyn Fn() -> Option<Box<dyn Clipboard>> + Send + Sync>;

/// Opens this computer's clipboard.
pub fn system() -> Option<Box<dyn Clipboard>> {
    if let Some(link) = crate::agent::link() {
        return Some(link.clipboard());
    }
    #[cfg(target_os = "android")]
    return Some(Box::new(crate::android::Board));
    #[cfg(target_os = "linux")]
    return linux_system();
    #[cfg(not(any(target_os = "android", target_os = "linux")))]
    {
        let c = arboard::Clipboard::new().ok()?;
        Some(Box::new(System(c)))
    }
}

/// Opens the clipboard on Linux: prefers the active Wayland RemoteDesktop
/// Clipboard portal (`org.freedesktop.portal.Clipboard`, required by GNOME
/// Wayland where unfocused Xwayland writes are blocked), falling back to
/// Wayland's data-control protocol (KDE, wlroots) or X11.
#[cfg(target_os = "linux")]
fn linux_system() -> Option<Box<dyn Clipboard>> {
    use arboard::{GetExtLinux as _, LinuxClipboardKind};
    let wayland = std::env::var_os("WAYLAND_DISPLAY").is_some();
    let fallback: Option<Box<dyn Clipboard>> = if wayland
        && let Ok(mut c) = arboard::Clipboard::new()
        && matches!(
            c.get().clipboard(LinuxClipboardKind::Secondary).text(),
            Err(arboard::Error::ClipboardNotSupported)
        ) {
        Some(Box::new(System(c)))
    } else {
        x11::Board::new().map(|b| Box::new(b) as Box<dyn Clipboard>)
    };
    if wayland {
        return Some(Box::new(LinuxBoard { fallback }));
    }
    fallback
}

/// Linux clipboard adapter that delegates to the active Wayland
/// `org.freedesktop.portal.Clipboard` session when present (GNOME Wayland),
/// and otherwise uses `fallback` (`wlr-data-control` or X11).
#[cfg(target_os = "linux")]
struct LinuxBoard {
    fallback: Option<Box<dyn Clipboard>>,
}

#[cfg(target_os = "linux")]
impl Clipboard for LinuxBoard {
    fn serial(&mut self) -> Option<u32> {
        if let Some(s) = crate::wayland::clipboard_serial() {
            return Some(s);
        }
        self.fallback.as_mut().and_then(|b| b.serial())
    }

    fn item(&mut self) -> Option<Item> {
        self.item_for(true)
    }

    fn item_for(&mut self, allow_files: bool) -> Option<Item> {
        if crate::wayland::clipboard_active() {
            return crate::wayland::clipboard_item(allow_files);
        }
        self.fallback.as_mut().and_then(|b| b.item_for(allow_files))
    }

    fn set(&mut self, item: &Item) -> bool {
        if crate::wayland::clipboard_active() {
            return crate::wayland::clipboard_set(item);
        }
        self.fallback.as_mut().is_some_and(|b| b.set(item))
    }
}

#[cfg(not(target_os = "android"))]
struct System(arboard::Clipboard);

#[cfg(not(target_os = "android"))]
impl System {
    /// Reads an image from the system clipboard: checks native platform
    /// formats (`public.png` / `NSBitmapImageRep` on macOS; `PNG` / `CF_DIBV5`
    /// / `CF_DIB` with retries on Windows) alongside `arboard`, downscaling
    /// images larger than `MAX_PIXELS` instead of dropping them.
    fn image(&mut self) -> Option<Image> {
        #[cfg(target_os = "macos")]
        if let Some(img) = mac_read_image() {
            return Some(img);
        }
        if let Ok(img) = self.0.get_image()
            && let (Ok(width), Ok(height)) = (u32::try_from(img.width), u32::try_from(img.height))
            && let Some(image) = fit_pixels(Image {
                width,
                height,
                rgba: img.bytes.into_owned(),
            })
        {
            return Some(image);
        }
        #[cfg(windows)]
        if let Some(img) = win_read_image() {
            return Some(img);
        }
        None
    }
}

#[cfg(not(target_os = "android"))]
impl Clipboard for System {
    fn serial(&mut self) -> Option<u32> {
        #[cfg(windows)]
        {
            // SAFETY: a plain query.
            Some(unsafe { windows::Win32::System::DataExchange::GetClipboardSequenceNumber() })
        }
        #[cfg(target_os = "macos")]
        {
            mac_serial()
        }
        #[cfg(not(any(windows, target_os = "macos")))]
        {
            None
        }
    }

    fn item(&mut self) -> Option<Item> {
        self.item_for(true)
    }

    fn item_for(&mut self, allow_files: bool) -> Option<Item> {
        if owned_by_kyokai() {
            return None;
        }
        if allow_files
            && let Ok(files) = self.0.get().file_list()
            && !files.is_empty()
        {
            return Some(Item::Files(files));
        }
        if let Some(img) = self.image() {
            return Some(Item::Image(img));
        }
        if let Ok(text) = self.0.get_text()
            && !text.is_empty()
        {
            return Some(Item::Text(text));
        }
        None
    }

    fn set(&mut self, item: &Item) -> bool {
        #[cfg(target_os = "macos")]
        return objc2::rc::autoreleasepool(|_| match item {
            Item::Text(t) => self.0.set_text(t).is_ok(),
            Item::Png(_) => false,
            Item::Files(f) => self.0.set().file_list(f).is_ok(),
            Item::Image(i) => mac_set_image(i),
        });
        #[cfg(not(target_os = "macos"))]
        match item {
            Item::Text(t) => self.0.set_text(t).is_ok(),
            Item::Png(_) => false,
            Item::Files(f) => self.0.set().file_list(f).is_ok(),
            Item::Image(i) => self
                .0
                .set_image(arboard::ImageData {
                    width: i.width as usize,
                    height: i.height as usize,
                    bytes: std::borrow::Cow::Borrowed(&i.rgba),
                })
                .is_ok(),
        }
    }
}

/// Whether one of Kyokai's processes put the clipboard's contents there
/// (its owner window belongs to the GUI or the engine).
#[cfg(windows)]
fn owned_by_kyokai() -> bool {
    use windows::Win32::System::DataExchange::GetClipboardOwner;
    use windows::Win32::UI::WindowsAndMessaging::GetWindowThreadProcessId;
    // SAFETY: plain queries; the owner window is only read.
    unsafe {
        let Ok(owner) = GetClipboardOwner() else {
            return false;
        };
        let mut pid = 0u32;
        GetWindowThreadProcessId(owner, Some(&mut pid));
        pid != 0 && crate::input::kyokai_process(pid)
    }
}

#[cfg(all(not(windows), not(target_os = "android")))]
fn owned_by_kyokai() -> bool {
    false
}

/// Reads `"PNG"`, `"image/png"`, `CF_DIBV5` or `CF_DIB` from the Windows
/// clipboard with `OpenClipboard` retries when `arboard`'s own reader failed
/// or dropped a large image (see [`dib_to_image`]).
#[cfg(windows)]
fn win_read_image() -> Option<Image> {
    use windows::Win32::Foundation::HGLOBAL;
    use windows::Win32::System::DataExchange::{
        CloseClipboard, GetClipboardData, IsClipboardFormatAvailable, OpenClipboard,
        RegisterClipboardFormatW,
    };
    use windows::Win32::System::Memory::{GlobalLock, GlobalSize, GlobalUnlock};
    use windows::core::w;

    const CF_DIB: u32 = 8;
    const CF_DIBV5: u32 = 17;

    // SAFETY: retries opening the clipboard on this thread, copies global
    // memory blocks while locked, and closes the clipboard on drop.
    unsafe {
        let mut opened = false;
        for _ in 0..20 {
            if OpenClipboard(None).is_ok() {
                opened = true;
                break;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        if !opened {
            return None;
        }
        struct Guard;
        impl Drop for Guard {
            fn drop(&mut self) {
                // SAFETY: paired with the successful OpenClipboard above.
                let _ = unsafe { CloseClipboard() };
            }
        }
        let _guard = Guard;

        let read_fmt = |fmt: u32, max_len: usize| -> Option<Vec<u8>> {
            if fmt == 0 || IsClipboardFormatAvailable(fmt).is_err() {
                return None;
            }
            let handle = GetClipboardData(fmt).ok()?;
            if handle.is_invalid() {
                return None;
            }
            let hglobal = HGLOBAL(handle.0);
            let len = GlobalSize(hglobal);
            if len == 0 || len > max_len {
                return None;
            }
            let ptr = GlobalLock(hglobal);
            if ptr.is_null() {
                return None;
            }
            let bytes = std::slice::from_raw_parts(ptr.cast::<u8>(), len).to_vec();
            let _ = GlobalUnlock(hglobal);
            Some(bytes)
        };

        for name in [w!("PNG"), w!("image/png")] {
            let fmt = RegisterClipboardFormatW(name);
            if let Some(bytes) = read_fmt(fmt, MAX_LOCAL_PNG)
                && let Some(img) = from_local_png_bytes(&bytes)
            {
                return Some(img);
            }
        }

        let max_dib = (MAX_LOCAL_PIXELS as usize) * 4 + 4096;
        for fmt in [CF_DIBV5, CF_DIB] {
            if let Some(bytes) = read_fmt(fmt, max_dib)
                && let Some(img) = dib_to_image_limit(&bytes, MAX_LOCAL_PIXELS).and_then(fit_pixels)
            {
                return Some(img);
            }
        }
        None
    }
}

/// The pasteboard's `changeCount` on macOS, so the clipboard is read only
/// when it changed.
#[cfg(target_os = "macos")]
fn mac_serial() -> Option<u32> {
    use objc2::msg_send;
    use objc2::rc::{Retained, autoreleasepool};
    use objc2::runtime::AnyClass;
    use objc2_foundation::NSObject;
    let class = AnyClass::get(c"NSPasteboard")?;
    autoreleasepool(|_| {
        // SAFETY: `generalPasteboard` and `changeCount` are standard
        // NSPasteboard selectors taking no arguments.
        unsafe {
            let pb: Option<Retained<NSObject>> = msg_send![class, generalPasteboard];
            let count: isize = msg_send![&*pb?, changeCount];
            Some(count as u32)
        }
    })
}

/// Reads an image from `NSPasteboard` on macOS (`public.png` directly, else
/// `public.tiff`, `public.jpeg` or `public.heic` converted to PNG through
/// `NSBitmapImageRep` so Retina, P3, 16-bit and LZW TIFFs all decode cleanly).
#[cfg(target_os = "macos")]
fn mac_read_image() -> Option<Image> {
    use objc2::msg_send;
    use objc2::rc::{Retained, autoreleasepool};
    use objc2::runtime::AnyClass;
    use objc2_foundation::{NSData, NSDictionary, NSObject, NSString};
    // `NSBitmapImageFileTypePNG` in AppKit.
    const NS_BITMAP_IMAGE_FILE_TYPE_PNG: usize = 4;

    let pb_class = AnyClass::get(c"NSPasteboard")?;
    let png_bytes = autoreleasepool(|_| {
        // SAFETY: standard AppKit NSPasteboard and NSBitmapImageRep selectors;
        // the returned bytes are copied into a Rust Vec before the pool drains.
        unsafe {
            let pb: Option<Retained<NSObject>> = msg_send![pb_class, generalPasteboard];
            let pb = pb?;
            let png_uti = NSString::from_str("public.png");
            let data: Option<Retained<NSData>> = msg_send![&*pb, dataForType: &*png_uti];
            if let Some(data) = data {
                return Some(data.to_vec());
            }
            let rep_class = AnyClass::get(c"NSBitmapImageRep")?;
            let props: Retained<NSDictionary<NSString, NSObject>> = NSDictionary::new();
            for uti_name in ["public.tiff", "public.jpeg", "public.heic"] {
                let uti = NSString::from_str(uti_name);
                let Some(raw): Option<Retained<NSData>> = msg_send![&*pb, dataForType: &*uti]
                else {
                    continue;
                };
                let Some(rep): Option<Retained<NSObject>> =
                    msg_send![rep_class, imageRepWithData: &*raw]
                else {
                    continue;
                };
                let png: Option<Retained<NSData>> = msg_send![
                    &*rep,
                    representationUsingType: NS_BITMAP_IMAGE_FILE_TYPE_PNG,
                    properties: &*props
                ];
                if let Some(png) = png {
                    return Some(png.to_vec());
                }
            }
            None
        }
    })?;
    from_local_png_bytes(&png_bytes)
}

/// Writes an RGBA [`Image`] to `NSPasteboard` on macOS as both `public.png`
/// and `public.tiff` on one `NSPasteboardItem`, so Chromium/Electron/chat apps
/// (which prefer PNG) and native AppKit apps (which prefer TIFF) all paste it.
#[cfg(target_os = "macos")]
fn mac_set_image(img: &Image) -> bool {
    use objc2::msg_send;
    use objc2::rc::{Retained, autoreleasepool};
    use objc2::runtime::AnyClass;
    use objc2_foundation::{NSArray, NSData, NSObject, NSString};

    let Some(png) = encode_png(img, png::Compression::Fast) else {
        return false;
    };
    let Some(pb_class) = AnyClass::get(c"NSPasteboard") else {
        return false;
    };
    let Some(item_class) = AnyClass::get(c"NSPasteboardItem") else {
        return false;
    };
    autoreleasepool(|_| {
        // SAFETY: standard AppKit NSPasteboard, NSPasteboardItem and
        // NSBitmapImageRep selectors; every retained object stays inside this
        // autorelease pool.
        unsafe {
            let pb: Option<Retained<NSObject>> = msg_send![pb_class, generalPasteboard];
            let Some(pb) = pb else { return false };
            let item: Option<Retained<NSObject>> = msg_send![item_class, new];
            let Some(item) = item else { return false };
            let png_data = NSData::with_bytes(&png);
            let png_uti = NSString::from_str("public.png");
            let ok: bool = msg_send![&*item, setData: &*png_data, forType: &*png_uti];
            if !ok {
                return false;
            }
            if let Some(rep_class) = AnyClass::get(c"NSBitmapImageRep") {
                let rep: Option<Retained<NSObject>> =
                    msg_send![rep_class, imageRepWithData: &*png_data];
                if let Some(rep) = rep {
                    let tiff: Option<Retained<NSData>> = msg_send![&*rep, TIFFRepresentation];
                    if let Some(tiff) = tiff {
                        let tiff_uti = NSString::from_str("public.tiff");
                        let _: bool = msg_send![&*item, setData: &*tiff, forType: &*tiff_uti];
                    }
                }
            }
            let _: isize = msg_send![&*pb, clearContents];
            let items = NSArray::from_slice(&[&*item]);
            msg_send![&*pb, writeObjects: &*items]
        }
    })
}

/// Decodes a Windows `CF_DIB` (`BITMAPINFOHEADER`) or `CF_DIBV5`
/// (`BITMAPV4HEADER` / `BITMAPV5HEADER`) buffer (or a BMP file with its
/// 14-byte `BM` header) into an RGBA [`Image`].
/// Notes: handles both 124-byte `BITMAPV5HEADER`s whose pixels start
/// immediately after the header (Chrome, Firefox, `arboard`) and those
/// followed by 12 bytes of RGB bitfield masks (GDI), as well as 32-bit GDI
/// bitmaps whose alpha channel is all zero.
#[cfg_attr(not(any(target_os = "linux", test)), allow(dead_code))]
pub(crate) fn dib_to_image(dib: &[u8]) -> Option<Image> {
    dib_to_image_limit(dib, MAX_PIXELS)
}

/// Like [`dib_to_image`], accepting images up to `max_pixels` (for local
/// clipboard reads that are downscaled to `MAX_PIXELS` afterwards).
#[cfg_attr(not(any(windows, target_os = "linux", test)), allow(dead_code))]
fn dib_to_image_limit(dib: &[u8], max_pixels: u64) -> Option<Image> {
    let dib = if dib.len() > 54 && &dib[0..2] == b"BM" {
        &dib[14..]
    } else {
        dib
    };
    if dib.len() < 40 {
        return None;
    }
    let u32_at = |off: usize| -> Option<u32> {
        Some(u32::from_le_bytes(dib.get(off..off + 4)?.try_into().ok()?))
    };
    let i32_at = |off: usize| -> Option<i32> {
        Some(i32::from_le_bytes(dib.get(off..off + 4)?.try_into().ok()?))
    };
    let u16_at = |off: usize| -> Option<u16> {
        Some(u16::from_le_bytes(dib.get(off..off + 2)?.try_into().ok()?))
    };
    let header_size = u32_at(0)? as usize;
    if header_size < 40 || dib.len() < header_size {
        return None;
    }
    let width = u32::try_from(i32_at(4)?).ok()?;
    let raw_height = i32_at(8)?;
    let top_down = raw_height < 0;
    let height = raw_height.unsigned_abs();
    let planes = u16_at(12)?;
    let bpp = u16_at(14)?;
    let compression = u32_at(16)?;
    let pixels_count = width as u64 * height as u64;
    if width == 0 || height == 0 || planes != 1 || pixels_count > max_pixels {
        return None;
    }
    // BI_RGB = 0, BI_BITFIELDS = 3.
    if compression != 0 && compression != 3 {
        return None;
    }
    let (w, h) = (width as usize, height as usize);
    let mut rgba = vec![0u8; w * h * 4];
    match bpp {
        24 if compression == 0 => {
            let stride = (w * 3 + 3) & !3;
            let needed = stride.checked_mul(h)?;
            let src = dib.get(header_size..header_size.checked_add(needed)?)?;
            for y in 0..h {
                let sy = if top_down { y } else { h - 1 - y };
                let row = &src[sy * stride..sy * stride + w * 3];
                let dst = &mut rgba[y * w * 4..(y + 1) * w * 4];
                for (px, bgr) in dst
                    .as_chunks_mut::<4>()
                    .0
                    .iter_mut()
                    .zip(row.as_chunks::<3>().0)
                {
                    *px = [bgr[2], bgr[1], bgr[0], 0xFF];
                }
            }
        }
        32 => {
            let stride = w * 4;
            let needed = stride.checked_mul(h)?;
            // `BITMAPINFOHEADER` (40 bytes) with `BI_BITFIELDS` always puts
            // three 4-byte channel masks immediately after the header.
            // `BITMAPV4HEADER`/`BITMAPV5HEADER` (>= 108 bytes) embed the masks
            // inside the header, though GDI sometimes appends 12 mask bytes:
            // check exact length so Windows `GlobalSize` heap rounding does
            // not mis-shift V5 pixels by 12 bytes.
            let offset = if header_size == 40 && compression == 3 {
                if dib.len() >= header_size + 12 + needed {
                    header_size + 12
                } else {
                    return None;
                }
            } else if compression == 3 && dib.len() == header_size + 12 + needed {
                header_size + 12
            } else if dib.len() >= header_size + needed {
                header_size
            } else {
                return None;
            };
            let (mut rm, mut gm, mut bm, mut am) =
                (0x00FF_0000u32, 0x0000_FF00u32, 0x0000_00FFu32, 0u32);
            if compression == 3 || header_size >= 56 {
                let (r, g, b) = (u32_at(40)?, u32_at(44)?, u32_at(48)?);
                if r != 0 || g != 0 || b != 0 {
                    (rm, gm, bm) = (r, g, b);
                }
                if header_size >= 56 {
                    am = u32_at(52)?;
                }
            }
            let src = dib.get(offset..offset + needed)?;
            let mut any_alpha = false;
            for y in 0..h {
                let sy = if top_down { y } else { h - 1 - y };
                let row = &src[sy * stride..(sy + 1) * stride];
                let dst = &mut rgba[y * w * 4..(y + 1) * w * 4];
                for (px, raw) in dst
                    .as_chunks_mut::<4>()
                    .0
                    .iter_mut()
                    .zip(row.as_chunks::<4>().0)
                {
                    let v = u32::from_le_bytes(*raw);
                    px[0] = extract_channel(v, rm);
                    px[1] = extract_channel(v, gm);
                    px[2] = extract_channel(v, bm);
                    px[3] = if am != 0 {
                        let a = extract_channel(v, am);
                        any_alpha |= a != 0;
                        a
                    } else {
                        let a = raw[3];
                        any_alpha |= a != 0;
                        a
                    };
                }
            }
            if !any_alpha {
                for px in rgba.as_chunks_mut::<4>().0 {
                    px[3] = 0xFF;
                }
            }
        }
        _ => return None,
    }
    Some(Image {
        width,
        height,
        rgba,
    })
}

/// Extracts an 8-bit channel from a 32-bit pixel word using a contiguous bitmask.
#[cfg_attr(not(any(windows, target_os = "linux", test)), allow(dead_code))]
fn extract_channel(pixel: u32, mask: u32) -> u8 {
    if mask == 0 {
        return 0;
    }
    let shift = mask.trailing_zeros();
    let bits = (mask >> shift).count_ones();
    let val = (pixel & mask) >> shift;
    if bits >= 8 {
        (val >> (bits - 8)) as u8
    } else {
        ((val * 255 + ((1 << bits) - 1) / 2) / ((1 << bits) - 1)) as u8
    }
}

/// Whether an item may be offered: some text up to MAX_TEXT, an image up
/// to MAX_PIXELS whose pixels match its size, some files (their limits are
/// checked when they are listed).
fn fits(item: &Item) -> bool {
    match item {
        Item::Text(t) => !t.is_empty() && t.len() <= MAX_TEXT,
        Item::Files(f) => !f.is_empty() && f.len() <= crate::files::MAX_ENTRIES,
        Item::Png(p) => !p.is_empty() && p.len() <= MAX_PNG_WIRE * 4 / 3 + 4,
        Item::Image(i) => {
            let pixels = i.width as u64 * i.height as u64;
            pixels > 0 && pixels <= MAX_PIXELS && i.rgba.len() as u64 == pixels * 4
        }
    }
}

/// Tells a local copy from what this side last saw or wrote, so a copy is
/// offered once and an item from the other side never echoes back.
pub struct Watch {
    last: Option<u64>,
}

impl Watch {
    /// Starts from what the clipboard holds now, which is not offered: only
    /// later copies are.
    pub fn new(now: Option<&Item>) -> Self {
        Watch {
            last: now.map(fingerprint),
        }
    }

    /// Returns the local item to offer, when it changed, fits and is not a
    /// text Kyokai put there itself ([`mine`]).
    pub fn changed(&mut self, now: Option<Item>) -> Option<Item> {
        let item = now.filter(fits)?;
        let f = fingerprint(&item);
        if self.last == Some(f) {
            return None;
        }
        self.last = Some(f);
        (!is_mine(&item)).then_some(item)
    }

    /// Records the mark of a successful remote write without hashing its pixels twice.
    fn wrote(&mut self, mark: u64) {
        self.last = Some(mark);
    }
}

fn fingerprint(item: &Item) -> u64 {
    let mut h = DefaultHasher::new();
    item.hash(&mut h);
    h.finish()
}

impl Hash for Item {
    fn hash<H: Hasher>(&self, h: &mut H) {
        match self {
            Item::Text(t) => (0u8, t).hash(h),
            Item::Image(i) => (1u8, i.width, i.height, &i.rgba).hash(h),
            Item::Png(p) => (2u8, p).hash(h),
            Item::Files(f) => (3u8, f).hash(h),
        }
    }
}

/// Downscales `img` to `dst_w × dst_h` by area averaging.
fn downscale_image(img: &Image, dst_w: u32, dst_h: u32) -> Image {
    let (sw, sh) = (img.width as usize, img.height as usize);
    let (dw, dh) = (dst_w.max(1) as usize, dst_h.max(1) as usize);
    let mut rgba = vec![0u8; dw * dh * 4];
    for y in 0..dh {
        let y0 = y * sh / dh;
        let y1 = ((y + 1) * sh / dh).max(y0 + 1).min(sh);
        for x in 0..dw {
            let x0 = x * sw / dw;
            let x1 = ((x + 1) * sw / dw).max(x0 + 1).min(sw);
            let (mut r, mut g, mut b, mut a, mut n) = (0u64, 0u64, 0u64, 0u64, 0u64);
            for sy in y0..y1 {
                let row = &img.rgba[sy * sw * 4..(sy + 1) * sw * 4];
                for sx in x0..x1 {
                    let i = sx * 4;
                    r += row[i] as u64;
                    g += row[i + 1] as u64;
                    b += row[i + 2] as u64;
                    a += row[i + 3] as u64;
                    n += 1;
                }
            }
            let di = (y * dw + x) * 4;
            rgba[di] = (r / n) as u8;
            rgba[di + 1] = (g / n) as u8;
            rgba[di + 2] = (b / n) as u8;
            rgba[di + 3] = (a / n) as u8;
        }
    }
    Image {
        width: dw as u32,
        height: dh as u32,
        rgba,
    }
}

/// Ensures `img` has valid RGBA dimensions and fits within [`MAX_PIXELS`],
/// downscaling proportionally when larger (for example a 5K Retina screenshot).
#[cfg_attr(target_os = "android", allow(dead_code))]
fn fit_pixels(img: Image) -> Option<Image> {
    let pixels = img.width as u64 * img.height as u64;
    if pixels == 0 || pixels > MAX_LOCAL_PIXELS || img.rgba.len() as u64 != pixels * 4 {
        return None;
    }
    if pixels <= MAX_PIXELS {
        return Some(img);
    }
    let scale = (MAX_PIXELS as f64 / pixels as f64).sqrt();
    let mut w = ((img.width as f64 * scale).floor() as u32).max(1);
    let mut h = ((img.height as f64 * scale).floor() as u32).max(1);
    while w as u64 * h as u64 > MAX_PIXELS {
        if w >= h && w > 1 {
            w -= 1;
        } else if h > 1 {
            h -= 1;
        } else {
            break;
        }
    }
    Some(downscale_image(&img, w, h))
}

/// Encodes `image` as an 8-bit RGBA PNG at `comp` compression without wire
/// size filtering.
pub(crate) fn encode_png(image: &Image, comp: png::Compression) -> Option<Vec<u8>> {
    let pixels = image.width as u64 * image.height as u64;
    if pixels == 0 || image.rgba.len() as u64 != pixels * 4 {
        return None;
    }
    let mut png_bytes = Vec::new();
    let mut enc = png::Encoder::new(&mut png_bytes, image.width, image.height);
    enc.set_color(png::ColorType::Rgba);
    enc.set_depth(png::BitDepth::Eight);
    enc.set_compression(comp);
    enc.set_filter(png::Filter::Sub);
    let mut w = enc.write_header().ok()?;
    w.write_image_data(&image.rgba).ok()?;
    drop(w);
    Some(png_bytes)
}

/// Encodes an image as an 8-bit RGBA PNG within [`MAX_PNG_WIRE`].
/// Notes: borrows the original pixels for the first attempt. A 4K copy saves
/// a 31.6 MiB clone. Only downscaling needs an owned image.
pub(crate) fn to_png_bytes(image: &Image) -> Option<Vec<u8>> {
    use std::borrow::Cow;
    let mut current = if image.width as u64 * image.height as u64 <= MAX_PIXELS {
        Cow::Borrowed(image)
    } else {
        Cow::Owned(fit_pixels(image.clone())?)
    };
    if let Some(bytes) = encode_png(&current, png::Compression::Fast)
        && bytes.len() <= MAX_PNG_WIRE
    {
        return Some(bytes);
    }
    for _ in 0..2 {
        let w = (current.width * 3 / 4).max(1);
        let h = (current.height * 3 / 4).max(1);
        if w == current.width && h == current.height {
            break;
        }
        current = Cow::Owned(downscale_image(&current, w, h));
        if let Some(bytes) = encode_png(&current, png::Compression::Fast)
            && bytes.len() <= MAX_PNG_WIRE
        {
            return Some(bytes);
        }
    }
    if let Some(bytes) = encode_png(&current, png::Compression::Balanced)
        && bytes.len() <= MAX_PNG_WIRE
    {
        return Some(bytes);
    }
    None
}

/// An image as the wire carries it: base64 PNG.
/// Returns: None when the PNG would be too large for one message.
pub fn to_png(image: &Image) -> Option<String> {
    to_png_bytes(image).map(|b| base64::engine::general_purpose::STANDARD.encode(&b))
}

/// Decodes PNG bytes (RGB, RGBA, palette or grayscale, 8-bit or 16-bit)
/// into an 8-bit RGBA [`Image`] within `max_bytes` and `max_pixels`.
fn from_png_bytes_limit(bytes: &[u8], max_bytes: usize, max_pixels: u64) -> Option<Image> {
    if bytes.is_empty() || bytes.len() > max_bytes {
        return None;
    }
    let mut dec = png::Decoder::new(std::io::Cursor::new(bytes));
    dec.set_transformations(
        png::Transformations::EXPAND | png::Transformations::STRIP_16 | png::Transformations::ALPHA,
    );
    let mut reader = dec.read_info().ok()?;
    let (width, height) = (reader.info().width, reader.info().height);
    if width == 0 || height == 0 || width as u64 * height as u64 > max_pixels {
        return None;
    }
    let (color, depth) = reader.output_color_type();
    if depth != png::BitDepth::Eight {
        return None;
    }
    let mut buf = vec![0; reader.output_buffer_size()?];
    let frame = reader.next_frame(&mut buf).ok()?;
    buf.truncate(frame.buffer_size());
    let rgba = match color {
        png::ColorType::Rgba => buf,
        png::ColorType::GrayscaleAlpha => {
            let mut out = Vec::with_capacity((width as usize) * (height as usize) * 4);
            for &[g, a] in buf.as_chunks::<2>().0 {
                out.extend_from_slice(&[g, g, g, a]);
            }
            out
        }
        _ => return None,
    };
    let pixels = width as u64 * height as u64;
    if rgba.len() as u64 != pixels * 4 {
        return None;
    }
    Some(Image {
        width,
        height,
        rgba,
    })
}

/// Decodes wire PNG bytes into an 8-bit RGBA [`Image`] strictly within
/// [`MAX_PNG`] and [`MAX_PIXELS`].
pub(crate) fn from_png_bytes(bytes: &[u8]) -> Option<Image> {
    from_png_bytes_limit(bytes, MAX_PNG, MAX_PIXELS)
}

/// Decodes a local clipboard PNG (up to [`MAX_LOCAL_PNG`] and
/// [`MAX_LOCAL_PIXELS`]), downscaling to fit [`MAX_PIXELS`].
#[cfg_attr(target_os = "android", allow(dead_code))]
pub(crate) fn from_local_png_bytes(bytes: &[u8]) -> Option<Image> {
    from_png_bytes_limit(bytes, MAX_LOCAL_PNG, MAX_LOCAL_PIXELS).and_then(fit_pixels)
}

/// An image from the wire, checked: PNG decoded to 8-bit RGBA within the
/// limits.
pub fn from_png(b64: &str) -> Option<Image> {
    if b64.len() > MAX_PNG * 4 / 3 + 4 {
        return None;
    }
    let bytes = base64::engine::general_purpose::STANDARD.decode(b64).ok()?;
    from_png_bytes(&bytes)
}

/// One session's clipboard sharing, until dropped.
pub struct Share {
    /// Local copies to offer to the other side.
    pub offers: Offers,
    /// Items from the other side (or files received), to put on the local
    /// clipboard.
    pub writes: Arc<Writes>,
}

impl Share {
    /// Applies the viewer's local sharing and foreground choice without waiting
    /// for the system clipboard. An OS write already entered can still finish.
    /// Behind panes keep watching local copies. Switching sharing off forgets
    /// them and requires a new baseline even if it is reenabled before a poll.
    pub fn set_use(&mut self, share: bool, front: bool) {
        let mut state = self.writes.state.lock().expect("clipboard write");
        if (state.share, state.front) == (share, front) {
            return;
        }
        state.share = share;
        state.front = front;
        state.generation = state.generation.wrapping_add(1);
        self.offers.active = share && front;
        let pending = state.pending.take();
        if !share {
            state.reseed = true;
            *self.offers.latest.lock().expect("clipboard offer") = None;
        }
        drop(state);
        self.writes.wake.notify_one();
        drop(pending);
    }
}

/// One unsent local copy. The channel carries only a wakeup, so a stalled
/// session neither retains old images nor replays them when it catches up.
pub struct Offers {
    latest: Arc<Mutex<Option<Item>>>,
    ready: mpsc::Receiver<()>,
    active: bool,
}

impl Offers {
    /// Takes the latest copy. A remote write can invalidate a queued wakeup.
    pub async fn recv(&mut self) -> Option<Item> {
        // The session selects again after set_use. Leave the wakeup in place
        // while behind so refocusing can take the newest copy immediately.
        if !self.active {
            return std::future::pending().await;
        }
        loop {
            self.ready.recv().await?;
            if let Some(item) = self.latest.lock().expect("clipboard offer").take() {
                return Some(item);
            }
        }
    }
}

impl Drop for Share {
    fn drop(&mut self) {
        let mut state = self.writes.state.lock().expect("clipboard write");
        state.stopped = true;
        state.pending = None;
        self.writes.wake.notify_one();
    }
}

/// The latest item waiting behind the one in the OS. The session never waits
/// for a slow clipboard or accumulates a channel of decoded images.
#[derive(Default)]
pub struct Writes {
    state: Mutex<WriteState>,
    wake: Condvar,
}

/// One worker owns the board. A choice change can invalidate both its
/// current write and the next one without waiting for that board's lock.
struct WriteState {
    pending: Option<Item>,
    stopped: bool,
    share: bool,
    front: bool,
    generation: u64,
    /// Set by disabling, cleared only when the worker starts a new baseline.
    reseed: bool,
}

impl Default for WriteState {
    /// Older viewers and hosts exchange copies until told otherwise.
    fn default() -> Self {
        Self {
            pending: None,
            stopped: false,
            share: true,
            front: true,
            generation: 0,
            reseed: true,
        }
    }
}

impl WriteState {
    /// A newer item, a focus change or closing the session retires a write.
    fn current(&self, generation: u64) -> bool {
        !self.stopped && self.generation == generation && self.pending.is_none()
    }

    /// A read spanning even a full off/on cycle belongs to the old baseline.
    fn watching(&self) -> bool {
        !self.stopped && self.share && !self.reseed
    }
}

/// The next operation selected under the worker's short-lived state lock.
enum Work {
    Read { baseline: bool },
    Write(Item, u64),
}

impl Writes {
    /// Rechecks permission after a potentially blocking clipboard operation.
    fn watching(&self) -> bool {
        self.state.lock().expect("clipboard write").watching()
    }

    /// Replaces a pending item and wakes the clipboard thread, including during retries.
    pub fn send(&self, item: Item) -> Result<(), std::sync::mpsc::SendError<Item>> {
        let mut state = self.state.lock().expect("clipboard write");
        if state.stopped || !state.share || !state.front {
            return Err(std::sync::mpsc::SendError(item));
        }
        let old = state.pending.replace(item);
        drop(state);
        self.wake.notify_one();
        drop(old);
        Ok(())
    }

    /// Waits for a write or poll. Disabled watchers sleep until resumed or
    /// stopped, and sample a fresh baseline before processing the next item.
    fn wait(&self, timeout: Duration) -> Option<Work> {
        let (state, _) = self
            .wake
            .wait_timeout_while(self.state.lock().expect("clipboard write"), timeout, |s| {
                !s.stopped && !s.reseed && s.pending.is_none()
            })
            .expect("clipboard wait");
        let mut state = self
            .wake
            .wait_while(state, |s| !s.stopped && !s.share)
            .expect("clipboard paused");
        if state.stopped {
            return None;
        }
        let baseline = std::mem::take(&mut state.reseed);
        if !baseline && let Some(item) = state.pending.take() {
            return Some(Work::Write(item, state.generation));
        }
        Some(Work::Read { baseline })
    }
}

/// Retries transient lock contention. Recheck the newest item and session
/// after waiting for another session's system call, before touching the OS.
fn write_with_retry(
    clipboard: &mut dyn Clipboard,
    item: Item,
    generation: u64,
    writes: &Writes,
    calls: &Mutex<Option<RemoteCopy>>,
) -> Option<RemoteCopy> {
    let mark = fingerprint(&item);
    for attempt in 1..=WRITE_RETRIES {
        let written = one(calls, |last| {
            if !writes
                .state
                .lock()
                .expect("clipboard write")
                .current(generation)
            {
                return None;
            }
            if !clipboard.set(&item) {
                return None;
            }
            let written = RemoteCopy {
                serial: clipboard.serial(),
                fingerprint: mark,
            };
            *last = Some(written);
            Some(written)
        });
        if written.is_some() || attempt == WRITE_RETRIES {
            return written;
        }
        let (state, _) = writes
            .wake
            .wait_timeout_while(
                writes.state.lock().expect("clipboard write"),
                WRITE_RETRY_WAIT,
                |s| s.current(generation),
            )
            .expect("clipboard retry");
        if !state.current(generation) {
            return None;
        }
    }
    None
}

/// Starts sharing a clipboard on a thread of its own (the system
/// clipboard's calls block and may wait for other programs); its calls take
/// turns with every other share's in the process ([`one`]).
/// Inputs: `allow_files` — whether copied file lists are read; false skips
/// file lists so apps placing a temp file beside an image/text still share
/// that image or text.
pub fn share(clipboard: Box<dyn Clipboard>, allow_files: bool) -> Share {
    share_on(clipboard, allow_files, &CALLS)
}

/// Starts a watcher in the same serialization domain as the other users of
/// this board. An isolated in-memory board can have its own domain in tests.
fn share_on(
    mut clipboard: Box<dyn Clipboard>,
    allow_files: bool,
    calls: &'static Mutex<Option<RemoteCopy>>,
) -> Share {
    let (offer_tx, ready) = mpsc::channel(1);
    let latest = Arc::new(Mutex::new(None));
    let offers = Offers {
        latest: latest.clone(),
        ready,
        active: true,
    };
    let writes = Arc::new(Writes::default());
    let worker = writes.clone();
    std::thread::spawn(move || {
        let mut seen = None;
        let mut watch = Watch::new(None);
        let mut empty_retries: u8 = 0;
        let mut next_poll = std::time::Instant::now();

        loop {
            let wait = next_poll.saturating_duration_since(std::time::Instant::now());
            let baseline = match worker.wait(wait) {
                Some(Work::Write(item, generation)) => {
                    if let Some(written) =
                        write_with_retry(&mut *clipboard, item, generation, &worker, calls)
                    {
                        watch.wrote(written.fingerprint);
                        seen = written.serial;
                        *latest.lock().expect("clipboard offer") = None;
                        empty_retries = 0;
                    }
                    continue;
                }
                None => break,
                Some(Work::Read { baseline }) => baseline,
            };
            next_poll = std::time::Instant::now() + POLL;

            // Read only when the clipboard changed (where the system says).
            let sample = one(calls, |last| {
                if !worker.watching() {
                    return None;
                }
                let serial = clipboard.serial();
                if !worker.watching() {
                    return None;
                }
                if baseline {
                    return Some((serial, clipboard.item_for(allow_files), *last));
                }
                if serial.is_some() && serial == seen {
                    return None;
                }
                if let Some(remote) = *last
                    && serial.is_some()
                    && remote.serial == serial
                {
                    // A later local re-copy with a fresh serial must still be
                    // shareable, including a copy from another pane's history.
                    watch.last = None;
                    *latest.lock().expect("clipboard offer") = None;
                    seen = serial;
                    empty_retries = 0;
                    return None;
                }
                Some((serial, clipboard.item_for(allow_files), *last))
            });
            if let Some((serial, now, remote)) = sample
                && worker.watching()
            {
                if baseline {
                    seen = serial;
                    watch = Watch::new(now.as_ref());
                    empty_retries = 0;
                    continue;
                }
                if serial.is_some() {
                    if now.is_some() {
                        seen = serial;
                        empty_retries = 0;
                    } else {
                        // A source app may still hold the clipboard lock or
                        // render delayed data right after bumping the serial:
                        // retry a few polls before committing `seen`.
                        empty_retries = empty_retries.saturating_add(1);
                        if empty_retries >= READ_RETRIES {
                            seen = serial;
                            empty_retries = 0;
                        }
                    }
                }
                if let Some(item) = watch.changed(now) {
                    // Another session can see this write as well. A subsequent
                    // local copy has its own serial where the platform supplies one.
                    if let Some(mark) = remote {
                        if (mark.serial.is_none() || serial.is_none())
                            && watch.last == Some(mark.fingerprint)
                        {
                            *latest.lock().expect("clipboard offer") = None;
                            continue;
                        }
                        // Without serials, stop suppressing the old fingerprint
                        // after a distinct local copy. Preserve a concurrent write.
                        one(calls, |last| {
                            if *last == remote && worker.watching() {
                                *last = None;
                            }
                        });
                    }
                    // Commit under the same lock as disabling. A read or
                    // fingerprint that finished late must not refill the slot.
                    let state = worker.state.lock().expect("clipboard write");
                    if !state.watching() {
                        continue;
                    }
                    *latest.lock().expect("clipboard offer") = Some(item);
                    // A full channel already holds the required wakeup.
                    let _ = offer_tx.try_send(());
                }
            }
        }
    });
    Share { offers, writes }
}

/// Writes an encoded base64 PNG to this computer's system clipboard with
/// retries (used by the unprivileged Windows `kyokai-svc clip-image` child so
/// no privileged process decodes remote media).
/// Returns: whether the PNG decoded cleanly and was placed on the clipboard.
pub fn write_png_to_system(png_b64: &str) -> bool {
    let Some(img) = from_png(png_b64) else {
        return false;
    };
    let Some(mut board) = system() else {
        return false;
    };
    let item = Item::Image(img);
    for attempt in 0..WRITE_RETRIES {
        if board.set(&item) {
            return true;
        }
        if attempt + 1 < WRITE_RETRIES {
            std::thread::sleep(WRITE_RETRY_WAIT);
        }
    }
    false
}

#[cfg(target_os = "linux")]
pub(crate) mod x11 {
    //! The X11 clipboard (also used on GNOME Wayland through Xwayland): a
    //! persistent selection server that serves all advertised UTF-8 text,
    //! PNG image (with `INCR` chunking) and file-list targets (`text/uri-list`
    //! and `x-special/gnome-copied-files`), and a persistent reader that
    //! checks the owner and timestamp before fetching a new item.

    use super::{
        Clipboard, Item, MAX_LOCAL_PIXELS, MAX_LOCAL_PNG, dib_to_image_limit, encode_png,
        fit_pixels, from_local_png_bytes,
    };
    use std::ffi::OsString;
    use std::os::unix::ffi::{OsStrExt as _, OsStringExt as _};
    use std::path::PathBuf;
    use std::sync::atomic::{AtomicBool, Ordering};
    use std::sync::{Arc, Mutex};
    use std::time::{Duration, Instant};
    use x11rb::connection::Connection as _;
    use x11rb::protocol::Event;
    use x11rb::protocol::xproto::{
        Atom, AtomEnum, ChangeWindowAttributesAux, ConnectionExt as _, CreateWindowAux, EventMask,
        PropMode, Property, SELECTION_NOTIFY_EVENT, SelectionNotifyEvent, SelectionRequestEvent,
        WindowClass,
    };
    use x11rb::rust_connection::RustConnection;
    use x11rb::wrapper::ConnectionExt as _;
    use x11rb::{COPY_DEPTH_FROM_PARENT, COPY_FROM_PARENT, CURRENT_TIME, NONE};

    /// Largest property written in one piece before switching to `INCR`
    /// (well below X11's 262 140-byte core maximum request length).
    const INCR_CHUNK: usize = 64 * 1024;
    /// How long one selection read waits for the owner.
    const READ_TIMEOUT: Duration = Duration::from_millis(2000);
    /// How long an unfinished outbound `INCR` transfer is kept.
    const INCR_TTL: Duration = Duration::from_secs(10);

    x11rb::atom_manager! {
        pub Atoms: AtomCookies {
            CLIPBOARD,
            TARGETS,
            TIMESTAMP,
            SAVE_TARGETS,
            ATOM,
            INTEGER,
            INCR,
            UTF8_STRING,
            UTF8_MIME_0: b"text/plain;charset=utf-8",
            UTF8_MIME_1: b"text/plain;charset=UTF-8",
            TEXT_PLAIN: b"text/plain",
            STRING,
            TEXT,
            URI_LIST: b"text/uri-list",
            GNOME_FILES: b"x-special/gnome-copied-files",
            MATE_FILES: b"x-special/mate-copied-files",
            IMAGE_PNG: b"image/png",
            IMAGE_BMP: b"image/bmp",
            IMAGE_X_BMP: b"image/x-bmp",
            IMAGE_X_MS_BMP: b"image/x-MS-bmp",
            PROP: b"KYOKAI_CLIPBOARD",
            TEST_SEL: b"KYOKAI_TEST_SELECTION",
        }
    }

    /// Opens an X11 connection and creates a 1x1 unmapped window for
    /// selection events.
    fn open_context() -> Option<(RustConnection, u32, Atoms)> {
        let (conn, screen_num) = RustConnection::connect(None).ok()?;
        let screen = conn.setup().roots.get(screen_num)?;
        let win_id = conn.generate_id().ok()?;
        let mask = EventMask::PROPERTY_CHANGE | EventMask::STRUCTURE_NOTIFY;
        conn.create_window(
            COPY_DEPTH_FROM_PARENT,
            win_id,
            screen.root,
            0,
            0,
            1,
            1,
            0,
            WindowClass::COPY_FROM_PARENT,
            COPY_FROM_PARENT,
            &CreateWindowAux::new().event_mask(mask),
        )
        .ok()?;
        conn.flush().ok()?;
        let atoms = Atoms::new(&conn).ok()?.reply().ok()?;
        Some((conn, win_id, atoms))
    }

    #[derive(Default)]
    struct ServerState {
        /// Monotonic ownership generation, incremented on every `set()`, so an
        /// older `SelectionClear` arriving concurrently never wipes newer data.
        generation: u64,
        /// Server timestamp used for the latest `SetSelectionOwner` (ICCCM).
        timestamp: u32,
        /// Target atoms and their payloads for `SelectionRequest`.
        targets: Vec<(Atom, Arc<[u8]>)>,
    }

    /// Acquires a fresh X11 server timestamp by appending zero bytes to a
    /// property on `win_id` and reading the resulting `PropertyNotify.time`.
    fn server_timestamp(conn: &RustConnection, win_id: u32, prop: Atom) -> u32 {
        while conn.poll_for_event().ok().flatten().is_some() {}
        if conn
            .change_property8(PropMode::APPEND, win_id, prop, AtomEnum::STRING, &[])
            .is_err()
            || conn.flush().is_err()
        {
            return CURRENT_TIME;
        }
        let deadline = Instant::now() + Duration::from_millis(200);
        while Instant::now() < deadline {
            match conn.poll_for_event() {
                Ok(Some(Event::PropertyNotify(ev))) if ev.window == win_id && ev.atom == prop => {
                    return ev.time;
                }
                Ok(Some(_)) => {}
                Ok(None) => std::thread::sleep(Duration::from_millis(1)),
                Err(_) => break,
            }
        }
        CURRENT_TIME
    }

    struct IncrSend {
        requestor: u32,
        property: Atom,
        target: Atom,
        bytes: Arc<[u8]>,
        offset: usize,
        updated: Instant,
    }

    /// Process-wide X11 selection owner, kept alive across sessions so
    /// closing a session never destroys the clipboard window.
    pub(super) struct Server {
        conn: RustConnection,
        win_id: u32,
        selection: Atom,
        atoms: Atoms,
        state: Mutex<ServerState>,
        alive: AtomicBool,
    }

    static SERVER: Mutex<Option<Arc<Server>>> = Mutex::new(None);

    impl Server {
        fn get() -> Option<Arc<Server>> {
            let mut guard = SERVER.lock().ok()?;
            if let Some(s) = guard.as_ref()
                && s.alive.load(Ordering::Acquire)
            {
                return Some(s.clone());
            }
            let server = Self::spawn(false)?;
            *guard = Some(server.clone());
            Some(server)
        }

        pub(super) fn spawn(test_selection: bool) -> Option<Arc<Server>> {
            let (conn, win_id, atoms) = open_context()?;
            let selection = if test_selection {
                atoms.TEST_SEL
            } else {
                atoms.CLIPBOARD
            };
            let server = Arc::new(Server {
                conn,
                win_id,
                selection,
                atoms,
                state: Mutex::new(ServerState::default()),
                alive: AtomicBool::new(true),
            });
            let bg = server.clone();
            std::thread::Builder::new()
                .name("kyokai-x11-clip".into())
                .spawn(move || bg.serve())
                .ok()?;
            Some(server)
        }

        /// Offers the encoded targets without retaining a second copy of the raw image.
        fn set(&self, item: &Item, ts: u32) -> bool {
            if !self.alive.load(Ordering::Acquire) {
                return false;
            }
            let targets = match item {
                Item::Text(text) => {
                    let b: Arc<[u8]> = Arc::from(text.as_bytes());
                    vec![
                        (self.atoms.UTF8_STRING, b.clone()),
                        (self.atoms.UTF8_MIME_0, b.clone()),
                        (self.atoms.UTF8_MIME_1, b.clone()),
                        (self.atoms.TEXT_PLAIN, b.clone()),
                        (self.atoms.STRING, b.clone()),
                        (self.atoms.TEXT, b),
                    ]
                }
                Item::Image(img) => {
                    let Some(png) = encode_png(img, png::Compression::Fast) else {
                        return false;
                    };
                    vec![(self.atoms.IMAGE_PNG, Arc::from(png))]
                }
                Item::Files(paths) => {
                    let Some((uri_list, gnome, plain)) = encode_file_list(paths) else {
                        return false;
                    };
                    let uri_b: Arc<[u8]> = Arc::from(uri_list.into_bytes());
                    let gnome_b: Arc<[u8]> = Arc::from(gnome.into_bytes());
                    let plain_b: Arc<[u8]> = Arc::from(plain.into_bytes());
                    vec![
                        (self.atoms.URI_LIST, uri_b),
                        (self.atoms.GNOME_FILES, gnome_b.clone()),
                        (self.atoms.MATE_FILES, gnome_b),
                        (self.atoms.UTF8_STRING, plain_b.clone()),
                        (self.atoms.UTF8_MIME_0, plain_b),
                    ]
                }
                Item::Png(_) => return false,
            };
            // Hold `self.state` across `set_selection_owner` and bump
            // `generation` so `serve`'s `SelectionClear` handler never races
            // and clears freshly installed targets.
            let Ok(mut st) = self.state.lock() else {
                return false;
            };
            st.generation = st.generation.wrapping_add(1);
            st.timestamp = ts;
            st.targets = targets;
            self.conn
                .set_selection_owner(self.win_id, self.selection, ts)
                .is_ok()
                && self.conn.flush().is_ok()
        }

        fn serve(&self) {
            let mut incrs: Vec<IncrSend> = Vec::new();
            while let Ok(event) = self.conn.wait_for_event() {
                incrs.retain(|i| i.updated.elapsed() < INCR_TTL);
                match event {
                    Event::DestroyNotify(ev) if ev.window == self.win_id => break,
                    Event::SelectionClear(ev) if ev.selection == self.selection => {
                        let gen_before = self.state.lock().ok().map(|st| st.generation);
                        let still_ours = self
                            .conn
                            .get_selection_owner(self.selection)
                            .ok()
                            .and_then(|c| c.reply().ok())
                            .is_some_and(|r| r.owner == self.win_id);
                        if !still_ours
                            && let Ok(mut st) = self.state.lock()
                            && Some(st.generation) == gen_before
                            && (ev.time == CURRENT_TIME
                                || st.timestamp == CURRENT_TIME
                                || ev.time >= st.timestamp)
                        {
                            st.targets.clear();
                        }
                    }
                    Event::SelectionRequest(req) => {
                        self.handle_request(req, &mut incrs);
                    }
                    Event::PropertyNotify(ev) if ev.state == Property::DELETE => {
                        if let Some(idx) = incrs
                            .iter()
                            .position(|i| i.requestor == ev.window && i.property == ev.atom)
                        {
                            let requestor = incrs[idx].requestor;
                            let done = {
                                let incr = &mut incrs[idx];
                                if incr.offset < incr.bytes.len() {
                                    let end = (incr.offset + INCR_CHUNK).min(incr.bytes.len());
                                    let _ = self.conn.change_property8(
                                        PropMode::REPLACE,
                                        incr.requestor,
                                        incr.property,
                                        incr.target,
                                        &incr.bytes[incr.offset..end],
                                    );
                                    let _ = self.conn.flush();
                                    incr.offset = end;
                                    incr.updated = Instant::now();
                                    false
                                } else {
                                    let _ = self.conn.change_property8(
                                        PropMode::REPLACE,
                                        incr.requestor,
                                        incr.property,
                                        incr.target,
                                        &[],
                                    );
                                    let _ = self.conn.flush();
                                    true
                                }
                            };
                            if done {
                                incrs.swap_remove(idx);
                                if !incrs.iter().any(|i| i.requestor == requestor) {
                                    let _ = self.conn.change_window_attributes(
                                        requestor,
                                        &ChangeWindowAttributesAux::new()
                                            .event_mask(EventMask::NO_EVENT),
                                    );
                                    let _ = self.conn.flush();
                                }
                            }
                        }
                    }
                    _ => {}
                }
            }
            self.alive.store(false, Ordering::Release);
        }

        fn handle_request(&self, req: SelectionRequestEvent, incrs: &mut Vec<IncrSend>) {
            let prop = if req.property == NONE {
                req.target
            } else {
                req.property
            };
            let ok = if req.selection != self.selection || prop == NONE {
                false
            } else if req.target == self.atoms.TARGETS {
                let mut list = vec![
                    self.atoms.TARGETS,
                    self.atoms.TIMESTAMP,
                    self.atoms.SAVE_TARGETS,
                ];
                if let Ok(st) = self.state.lock() {
                    for &(atom, _) in &st.targets {
                        if !list.contains(&atom) {
                            list.push(atom);
                        }
                    }
                }
                self.conn
                    .change_property32(
                        PropMode::REPLACE,
                        req.requestor,
                        prop,
                        AtomEnum::ATOM,
                        &list,
                    )
                    .is_ok()
            } else if req.target == self.atoms.TIMESTAMP {
                let ts = self.state.lock().ok().map_or(0u32, |st| st.timestamp);
                self.conn
                    .change_property32(
                        PropMode::REPLACE,
                        req.requestor,
                        prop,
                        AtomEnum::INTEGER,
                        &[ts],
                    )
                    .is_ok()
            } else if req.target == self.atoms.SAVE_TARGETS {
                self.conn
                    .change_property8(PropMode::REPLACE, req.requestor, prop, AtomEnum::ATOM, &[])
                    .is_ok()
            } else {
                let found = self
                    .state
                    .lock()
                    .ok()
                    .and_then(|st| st.targets.iter().find(|(a, _)| *a == req.target).cloned());
                match found {
                    Some((format_atom, bytes)) if bytes.len() <= INCR_CHUNK => self
                        .conn
                        .change_property8(
                            PropMode::REPLACE,
                            req.requestor,
                            prop,
                            format_atom,
                            &bytes,
                        )
                        .is_ok(),
                    Some((format_atom, bytes)) => {
                        let _ = self.conn.change_window_attributes(
                            req.requestor,
                            &ChangeWindowAttributesAux::new()
                                .event_mask(EventMask::PROPERTY_CHANGE),
                        );
                        let ok = self
                            .conn
                            .change_property32(
                                PropMode::REPLACE,
                                req.requestor,
                                prop,
                                self.atoms.INCR,
                                &[bytes.len().min(u32::MAX as usize) as u32],
                            )
                            .is_ok();
                        if ok {
                            incrs.retain(|i| i.requestor != req.requestor || i.property != prop);
                            incrs.push(IncrSend {
                                requestor: req.requestor,
                                property: prop,
                                target: format_atom,
                                bytes,
                                offset: 0,
                                updated: Instant::now(),
                            });
                        }
                        ok
                    }
                    None => false,
                }
            };
            let notify = SelectionNotifyEvent {
                response_type: SELECTION_NOTIFY_EVENT,
                sequence: req.sequence,
                time: req.time,
                requestor: req.requestor,
                selection: req.selection,
                target: req.target,
                property: if ok { prop } else { NONE },
            };
            let _ = self
                .conn
                .send_event(false, req.requestor, EventMask::NO_EVENT, notify);
            let _ = self.conn.flush();
        }
    }

    /// A session's X11 clipboard handle: reads through its own window and
    /// writes through the process-wide [`Server`].
    pub(super) struct Board {
        conn: RustConnection,
        win_id: u32,
        selection: Atom,
        pub(super) atoms: Atoms,
        server: Arc<Server>,
    }

    impl Board {
        pub(super) fn new() -> Option<Self> {
            Self::with_server(Server::get()?)
        }

        pub(super) fn with_server(server: Arc<Server>) -> Option<Self> {
            let (conn, win_id, atoms) = open_context()?;
            let selection = server.selection;
            Some(Board {
                conn,
                win_id,
                selection,
                atoms,
                server,
            })
        }

        /// Reads one target format from `selection` (with `INCR` when
        /// chunked by the owner).
        pub(super) fn read_bytes(&self, target: Atom) -> Option<Vec<u8>> {
            while self.conn.poll_for_event().ok()?.is_some() {}
            self.conn
                .delete_property(self.win_id, self.atoms.PROP)
                .ok()?;
            self.conn
                .convert_selection(
                    self.win_id,
                    self.selection,
                    target,
                    self.atoms.PROP,
                    CURRENT_TIME,
                )
                .ok()?;
            self.conn.flush().ok()?;

            let mut deadline = Instant::now() + READ_TIMEOUT;
            let mut using_incr = false;
            let mut incr_data = Vec::new();
            while Instant::now() < deadline {
                let Some(event) = self.conn.poll_for_event().ok()? else {
                    std::thread::sleep(Duration::from_millis(1));
                    continue;
                };
                match event {
                    Event::SelectionNotify(ev) if ev.selection == self.selection => {
                        if ev.target != target {
                            continue;
                        }
                        if ev.property == NONE {
                            return None;
                        }
                        let reply = self
                            .conn
                            .get_property(
                                true,
                                self.win_id,
                                ev.property,
                                AtomEnum::ANY,
                                0,
                                u32::MAX / 4,
                            )
                            .ok()?
                            .reply()
                            .ok()?;
                        if reply.type_ == self.atoms.INCR {
                            using_incr = true;
                            if let Some(mut vals) = reply.value32()
                                && let Some(n) = vals.next()
                            {
                                incr_data.reserve((n as usize).min(MAX_LOCAL_PNG));
                            }
                            deadline = Instant::now() + READ_TIMEOUT;
                        } else {
                            return Some(reply.value);
                        }
                    }
                    Event::PropertyNotify(ev)
                        if using_incr
                            && ev.window == self.win_id
                            && ev.atom == self.atoms.PROP
                            && ev.state == Property::NEW_VALUE =>
                    {
                        let reply = self
                            .conn
                            .get_property(
                                true,
                                self.win_id,
                                self.atoms.PROP,
                                AtomEnum::ANY,
                                0,
                                u32::MAX / 4,
                            )
                            .ok()?
                            .reply()
                            .ok()?;
                        if reply.value.is_empty() {
                            return Some(incr_data);
                        }
                        if incr_data.len() + reply.value.len() > MAX_LOCAL_PNG {
                            return None;
                        }
                        incr_data.extend_from_slice(&reply.value);
                        deadline = Instant::now() + READ_TIMEOUT;
                    }
                    _ => {}
                }
            }
            None
        }

        /// The target atoms the current `CLIPBOARD` owner advertises.
        fn read_targets(&self) -> Vec<Atom> {
            let Some(bytes) = self.read_bytes(self.atoms.TARGETS) else {
                return Vec::new();
            };
            bytes
                .as_chunks::<4>()
                .0
                .iter()
                .map(|c| u32::from_ne_bytes(*c))
                .collect()
        }

        /// Identifies the window that currently owns the selection.
        fn owner(&self) -> Option<u32> {
            Some(
                self.conn
                    .get_selection_owner(self.selection)
                    .ok()?
                    .reply()
                    .ok()?
                    .owner,
            )
        }

        /// The owner's selection timestamp when it reports one (`0` otherwise).
        fn read_timestamp(&self) -> u32 {
            let Some(bytes) = self.read_bytes(self.atoms.TIMESTAMP) else {
                return 0;
            };
            bytes
                .get(0..4)
                .map_or(0, |c| u32::from_ne_bytes([c[0], c[1], c[2], c[3]]))
        }
    }

    impl Drop for Board {
        fn drop(&mut self) {
            let _ = self.conn.destroy_window(self.win_id);
            let _ = self.conn.flush();
        }
    }

    impl Clipboard for Board {
        /// Combines the ICCCM ownership timestamp with the owner's window ID.
        /// Owners without TIMESTAMP still use full polling. Never use an XID
        /// alone, as the same window can replace the selection indefinitely.
        fn serial(&mut self) -> Option<u32> {
            let owner = self.owner()?;
            if owner == NONE {
                return Some(0);
            }
            let stamp = if owner == self.server.win_id {
                self.server.state.lock().ok()?.generation as u32
            } else {
                self.read_timestamp()
            };
            (stamp != CURRENT_TIME).then_some(owner.rotate_left(16) ^ stamp)
        }

        fn item(&mut self) -> Option<Item> {
            self.item_for(true)
        }

        fn item_for(&mut self, allow_files: bool) -> Option<Item> {
            let owner = self.owner()?;
            if owner == NONE || owner == self.server.win_id {
                return None;
            }
            let targets = self.read_targets();
            if allow_files
                && (targets.contains(&self.atoms.URI_LIST)
                    || targets.contains(&self.atoms.GNOME_FILES))
            {
                let target = if targets.contains(&self.atoms.URI_LIST) {
                    self.atoms.URI_LIST
                } else {
                    self.atoms.GNOME_FILES
                };
                if let Some(bytes) = self.read_bytes(target) {
                    let files = paths_from_uri_list(&bytes);
                    if !files.is_empty() {
                        return Some(Item::Files(files));
                    }
                }
            }
            let img_target = [
                self.atoms.IMAGE_PNG,
                self.atoms.IMAGE_BMP,
                self.atoms.IMAGE_X_BMP,
                self.atoms.IMAGE_X_MS_BMP,
            ]
            .into_iter()
            .find(|a| targets.contains(a));
            if let Some(target) = img_target
                && let Some(bytes) = self.read_bytes(target)
            {
                let img = if target == self.atoms.IMAGE_PNG {
                    from_local_png_bytes(&bytes)
                } else {
                    dib_to_image_limit(&bytes, MAX_LOCAL_PIXELS).and_then(fit_pixels)
                };
                if let Some(img) = img {
                    return Some(Item::Image(img));
                }
            }
            let text_atoms = [
                self.atoms.UTF8_STRING,
                self.atoms.UTF8_MIME_0,
                self.atoms.UTF8_MIME_1,
                self.atoms.TEXT_PLAIN,
                self.atoms.STRING,
                self.atoms.TEXT,
            ];
            let text_target = if targets.is_empty() {
                Some(self.atoms.UTF8_STRING)
            } else {
                text_atoms.into_iter().find(|a| targets.contains(a))
            };
            if let Some(target) = text_target
                && let Some(bytes) = self.read_bytes(target)
            {
                let text = if target == self.atoms.STRING {
                    bytes.into_iter().map(|b| b as char).collect()
                } else {
                    String::from_utf8(bytes).ok()?
                };
                let text = text.trim_end_matches('\0').to_owned();
                if !text.is_empty() {
                    return Some(Item::Text(text));
                }
            }
            None
        }

        fn set(&mut self, item: &Item) -> bool {
            let ts = server_timestamp(&self.conn, self.win_id, self.atoms.PROP);
            self.server.set(item, ts)
        }
    }

    /// Decodes a `text/uri-list` or `x-special/gnome-copied-files` payload
    /// into local file paths.
    pub(crate) fn paths_from_uri_list(bytes: &[u8]) -> Vec<PathBuf> {
        bytes
            .split(|&b| b == b'\n')
            .map(|line| line.strip_suffix(b"\r").unwrap_or(line))
            .filter(|line| !line.is_empty() && !line.starts_with(b"#"))
            .filter_map(|line| {
                line.strip_prefix(b"file://localhost/")
                    .map(|rest| {
                        let mut p = Vec::with_capacity(1 + rest.len());
                        p.push(b'/');
                        p.extend_from_slice(rest);
                        p
                    })
                    .or_else(|| line.strip_prefix(b"file://").map(|s| s.to_vec()))
            })
            .map(|raw| PathBuf::from(OsString::from_vec(percent_decode(&raw))))
            .collect()
    }

    /// Encodes local file paths as `(text/uri-list, x-special/gnome-copied-files, plain)`.
    pub(crate) fn encode_file_list(paths: &[PathBuf]) -> Option<(String, String, String)> {
        let mut uris = Vec::with_capacity(paths.len());
        let mut plain = Vec::with_capacity(paths.len());
        for p in paths {
            let abs = p.canonicalize().ok().unwrap_or_else(|| p.clone());
            if !abs.is_absolute() {
                continue;
            }
            uris.push(format!(
                "file://{}",
                percent_encode(abs.as_os_str().as_bytes())
            ));
            plain.push(abs.to_string_lossy().into_owned());
        }
        if uris.is_empty() {
            return None;
        }
        let uri_list = format!("{}\r\n", uris.join("\r\n"));
        let gnome = format!("copy\n{}", uris.join("\n"));
        Some((uri_list, gnome, plain.join("\n")))
    }

    fn percent_decode(input: &[u8]) -> Vec<u8> {
        let hex = |b: u8| -> Option<u8> {
            match b {
                b'0'..=b'9' => Some(b - b'0'),
                b'a'..=b'f' => Some(b - b'a' + 10),
                b'A'..=b'F' => Some(b - b'A' + 10),
                _ => None,
            }
        };
        let mut out = Vec::with_capacity(input.len());
        let mut i = 0;
        while i < input.len() {
            if input[i] == b'%'
                && i + 2 < input.len()
                && let (Some(hi), Some(lo)) = (hex(input[i + 1]), hex(input[i + 2]))
            {
                out.push((hi << 4) | lo);
                i += 3;
            } else {
                out.push(input[i]);
                i += 1;
            }
        }
        out
    }

    fn percent_encode(input: &[u8]) -> String {
        const HEX: &[u8; 16] = b"0123456789ABCDEF";
        let mut out = String::with_capacity(input.len());
        for &b in input {
            let safe = b.is_ascii_alphanumeric()
                || matches!(
                    b,
                    b'-' | b'.'
                        | b'_'
                        | b'~'
                        | b'/'
                        | b':'
                        | b'@'
                        | b'!'
                        | b'$'
                        | b'&'
                        | b'\''
                        | b'('
                        | b')'
                        | b'*'
                        | b'+'
                        | b','
                        | b'='
                );
            if safe {
                out.push(b as char);
            } else {
                out.push('%');
                out.push(HEX[(b >> 4) as usize] as char);
                out.push(HEX[(b & 0x0F) as usize] as char);
            }
        }
        out
    }
}

#[cfg(test)]
pub(crate) mod fake {
    //! A clipboard in memory for the session tests.
    use super::*;
    use std::sync::Mutex;

    /// What a fake clipboard holds; tests read and write it.
    pub type Board = Arc<Mutex<Option<Item>>>;

    pub struct Fake(pub Board);

    impl Clipboard for Fake {
        fn serial(&mut self) -> Option<u32> {
            None
        }

        fn item(&mut self) -> Option<Item> {
            self.0.lock().unwrap().clone()
        }

        fn set(&mut self, item: &Item) -> bool {
            *self.0.lock().unwrap() = Some(item.clone());
            true
        }
    }

    /// An opener that gives every session the same fake clipboard.
    pub fn opener(board: Board) -> Open {
        Arc::new(move || Some(Box::new(Fake(board.clone())) as Box<dyn Clipboard>))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn text(t: &str) -> Option<Item> {
        Some(Item::Text(t.into()))
    }

    fn image(w: u32, h: u32, v: u8) -> Item {
        Item::Image(Image {
            width: w,
            height: h,
            rgba: vec![v; (w * h * 4) as usize],
        })
    }

    #[test]
    fn copies_are_offered_once_and_never_echo() {
        let mut w = Watch::new(text("before the session").as_ref());
        assert_eq!(
            w.changed(text("before the session")),
            None,
            "what was there is not offered"
        );
        assert_eq!(w.changed(text("copied")), text("copied"));
        assert_eq!(w.changed(text("copied")), None, "offered once");
        w.wrote(fingerprint(&Item::Text("from the other side".into())));
        assert_eq!(w.changed(text("from the other side")), None, "no echo");
        assert_eq!(w.changed(None), None);
        assert_eq!(w.changed(text("")), None);
        let big = "x".repeat(MAX_TEXT + 1);
        assert_eq!(w.changed(text(&big)), None, "too large to offer");
        assert_eq!(
            w.changed(text("copied")),
            text("copied"),
            "a copy again after another"
        );
        assert_eq!(w.changed(Some(image(4, 3, 9))), Some(image(4, 3, 9)));
        assert_eq!(w.changed(Some(image(4, 3, 9))), None);
        let bad = Item::Image(Image {
            width: 4,
            height: 3,
            rgba: vec![0; 5],
        });
        assert_eq!(
            w.changed(Some(bad)),
            None,
            "pixels that do not match the size"
        );
    }

    /// Regression: on macOS and Linux text Kyokai copied itself (the
    /// temporary password) was offered to controllers, since only Windows
    /// tells who owns the clipboard.
    #[test]
    fn texts_kyokai_copied_are_never_offered() {
        let digest =
            |t: &str| -> [u8; 32] { <sha2::Sha256 as sha2::Digest>::digest(t.as_bytes()).into() };
        let password = "kyokai-test-password-7f3a";
        mine(digest(password));
        let mut w = Watch::new(None);
        assert_eq!(w.changed(text(password)), None, "Kyokai's own text");
        assert_eq!(w.changed(text("typed")), text("typed"));
        assert_eq!(w.changed(text(password)), None, "again after another copy");
        // Only the last 8 are kept: the oldest is forgotten.
        for i in 0..MINE {
            mine(digest(&format!("kyokai-test-later-{i}")));
        }
        assert_eq!(w.changed(text("typed")), text("typed"));
        assert_eq!(w.changed(text(password)), text(password));
    }

    /// A complete first frame alone does not make a complete clipboard PNG.
    #[test]
    fn clipboard_png_needs_a_complete_end_chunk() {
        let Item::Image(img) = image(4, 3, 128) else {
            unreachable!()
        };
        let png = to_png_bytes(&img).unwrap();
        assert_eq!(from_png_bytes(&png), Some(img));
        assert!(
            from_png_bytes(&png[..png.len() - 12]).is_none(),
            "missing IEND"
        );
        assert!(from_png_bytes(&vec![0; MAX_PNG + 1]).is_none());
    }

    #[test]
    fn images_cross_as_png_and_come_back_checked() {
        let Item::Image(img) = image(64, 48, 200) else {
            unreachable!()
        };
        let wire = to_png(&img).unwrap();
        assert_eq!(from_png(&wire), Some(img.clone()));
        assert_eq!(from_png("not base64!"), None);
        assert_eq!(
            from_png(&base64::engine::general_purpose::STANDARD.encode(b"not a png")),
            None
        );

        // 24-bit RGB PNGs (as Android or system tools may hand over) expand
        // to 8-bit RGBA on decode.
        let mut rgb_png = Vec::new();
        {
            let mut enc = png::Encoder::new(&mut rgb_png, 2, 2);
            enc.set_color(png::ColorType::Rgb);
            enc.set_depth(png::BitDepth::Eight);
            let mut w = enc.write_header().unwrap();
            w.write_image_data(&[10, 20, 30, 40, 50, 60, 70, 80, 90, 100, 110, 120])
                .unwrap();
        }
        let b64 = base64::engine::general_purpose::STANDARD.encode(&rgb_png);
        assert_eq!(
            from_png(&b64),
            Some(Image {
                width: 2,
                height: 2,
                rgba: vec![
                    10, 20, 30, 255, 40, 50, 60, 255, 70, 80, 90, 255, 100, 110, 120, 255,
                ],
            })
        );
    }

    /// Regression: `image` 0.25.10 shifts the pixel offset of a 124-byte
    /// `BITMAPV5HEADER` with `BI_BITFIELDS` by 12 bytes, so Chrome's and
    /// `arboard`'s own `CF_DIBV5` images failed with `UnexpectedEof` on
    /// Windows; GDI 32-bit `BI_RGB` bitmaps leave alpha at 0.
    #[test]
    fn windows_dib_and_dibv5_images_decode() {
        // Chrome's 5x5 32-bit CF_DIBV5 (124-byte header + 100 pixel bytes).
        let chrome = vec![
            124, 0, 0, 0, 5, 0, 0, 0, 5, 0, 0, 0, 1, 0, 32, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
            0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 255,
            32, 110, 105, 87, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
            0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 4, 0, 0, 0,
            0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 32, 38, 145, 192, 38, 65, 111, 158, 46, 73, 68,
            107, 50, 73, 50, 92, 55, 79, 55, 100, 31, 46, 139, 190, 41, 76, 100, 152, 49, 81, 60,
            110, 53, 83, 53, 108, 60, 91, 60, 118, 32, 59, 131, 187, 44, 86, 89, 150, 51, 89, 56,
            121, 57, 95, 57, 127, 63, 103, 63, 139, 35, 71, 122, 186, 46, 95, 76, 150, 52, 99, 54,
            136, 59, 105, 59, 146, 65, 113, 65, 156, 37, 86, 109, 184, 46, 103, 63, 155, 52, 107,
            53, 152, 60, 114, 60, 162, 68, 123, 68, 174,
        ];
        let img = dib_to_image(&chrome).expect("Chrome CF_DIBV5");
        assert_eq!((img.width, img.height), (5, 5));
        assert_eq!(&img.rgba[0..4], &[109, 86, 37, 184]);

        // The same with BI_BITFIELDS (3) and explicit masks in the 124-byte header,
        // both without and with 12 trailing mask bytes.
        let mut bitfields = chrome.clone();
        bitfields[16] = 3;
        bitfields[40..44].copy_from_slice(&0x00FF_0000u32.to_le_bytes());
        bitfields[44..48].copy_from_slice(&0x0000_FF00u32.to_le_bytes());
        bitfields[48..52].copy_from_slice(&0x0000_00FFu32.to_le_bytes());
        assert_eq!(dib_to_image(&bitfields), Some(img.clone()));
        let mut with_extra = Vec::new();
        with_extra.extend_from_slice(&bitfields[..124]);
        with_extra.extend_from_slice(&[0u8; 12]);
        with_extra.extend_from_slice(&bitfields[124..]);
        assert_eq!(dib_to_image(&with_extra), Some(img.clone()));

        // Windows GlobalSize rounds HGLOBAL allocations up (e.g. +16 bytes):
        // a V5 BI_BITFIELDS buffer padded beyond +12 bytes must not shift pixels.
        let mut heap_padded = bitfields.clone();
        heap_padded.extend_from_slice(&[0u8; 16]);
        assert_eq!(dib_to_image(&heap_padded), Some(img));

        // A GDI 32-bit BI_RGB BITMAPINFOHEADER (40 bytes) with 0 alpha bytes
        // becomes opaque RGBA.
        let mut gdi = vec![0u8; 40 + 4];
        gdi[0..4].copy_from_slice(&40u32.to_le_bytes());
        gdi[4..8].copy_from_slice(&1i32.to_le_bytes());
        gdi[8..12].copy_from_slice(&1i32.to_le_bytes());
        gdi[12..14].copy_from_slice(&1u16.to_le_bytes());
        gdi[14..16].copy_from_slice(&32u16.to_le_bytes());
        gdi[40..44].copy_from_slice(&[30, 20, 10, 0]);
        assert_eq!(
            dib_to_image(&gdi),
            Some(Image {
                width: 1,
                height: 1,
                rgba: vec![10, 20, 30, 255],
            })
        );
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn linux_uri_lists_round_trip() {
        let raw = b"copy\nfile:///tmp/bar.log\r\nfile:///tmp/white%20space.txt\n";
        let got = x11::paths_from_uri_list(raw);
        assert_eq!(
            got,
            vec![
                PathBuf::from("/tmp/bar.log"),
                PathBuf::from("/tmp/white space.txt"),
            ]
        );
        let dir = std::env::temp_dir();
        let (uri_list, gnome, plain) = x11::encode_file_list(std::slice::from_ref(&dir)).unwrap();
        assert!(uri_list.starts_with("file:///") && uri_list.ends_with("\r\n"));
        assert!(gnome.starts_with("copy\nfile:///"));
        assert!(!plain.is_empty());
        assert_eq!(
            x11::paths_from_uri_list(uri_list.as_bytes()),
            vec![dir.canonicalize().unwrap_or(dir)]
        );
    }

    /// A second viewer watching one clipboard must never forward a remote
    /// write from the first. An explicit new local copy still reaches both.
    #[test]
    fn remote_writes_do_not_become_other_sessions_local_copies() {
        // Two sessions share a single board, isolated from other concurrent tests.
        static TEST_CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
        /// Reports every sample so the test can wait for actual reads instead of sleeping.
        struct Observed(fake::Fake, std::sync::mpsc::Sender<Option<Item>>);
        impl Clipboard for Observed {
            fn serial(&mut self) -> Option<u32> {
                None
            }
            fn item(&mut self) -> Option<Item> {
                let value = self.0.item();
                let _ = self.1.send(value.clone());
                value
            }
            fn set(&mut self, item: &Item) -> bool {
                self.0.set(item)
            }
        }
        let board: fake::Board = Arc::default();
        let open = || {
            let (tx, reads) = std::sync::mpsc::channel();
            let sh = share_on(
                Box::new(Observed(fake::Fake(board.clone()), tx)),
                false,
                &TEST_CALLS,
            );
            assert_eq!(reads.recv_timeout(Duration::from_secs(5)).unwrap(), None);
            (sh, reads)
        };
        let (mut a, reads_a) = open();
        let (mut b, reads_b) = open();
        a.writes.send(Item::Text("remote-a".into())).unwrap();
        for reads in [reads_a, reads_b] {
            let until = std::time::Instant::now() + Duration::from_secs(5);
            while reads
                .recv_timeout(until.saturating_duration_since(std::time::Instant::now()))
                .unwrap()
                != text("remote-a")
            {}
        }
        *board.lock().unwrap() = text("local-again");
        let rt = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        rt.block_on(async {
            for sh in [&mut a, &mut b] {
                let next = tokio::time::timeout(Duration::from_secs(5), sh.offers.recv()).await;
                assert_eq!(
                    next.unwrap(),
                    text("local-again"),
                    "only local copies may cross"
                );
            }
        });
    }

    /// A session that was unable to take offers must receive the current copy
    /// first when it resumes. Old queued copies would replace it on the peer.
    #[test]
    fn a_slow_session_offers_only_the_current_copy() {
        static TEST_CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
        /// Advances once per read, signalling after the final copy was observed.
        struct Copies(usize, std::sync::mpsc::Sender<()>);
        impl Clipboard for Copies {
            fn serial(&mut self) -> Option<u32> {
                None
            }
            fn item(&mut self) -> Option<Item> {
                self.0 += 1;
                match self.0 {
                    1 => None,
                    2 => text("old"),
                    3 => text("intermediate"),
                    4 => text("current"),
                    _ => {
                        let _ = self.1.send(());
                        text("current")
                    }
                }
            }
            fn set(&mut self, _: &Item) -> bool {
                unreachable!()
            }
        }
        let (tx, seen) = std::sync::mpsc::channel();
        let mut sh = share_on(Box::new(Copies(0, tx)), false, &TEST_CALLS);
        seen.recv_timeout(Duration::from_secs(5)).unwrap();
        let rt = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        rt.block_on(async {
            let next = tokio::time::timeout(Duration::from_secs(2), sh.offers.recv()).await;
            assert_eq!(next.unwrap(), text("current"));
        });
    }

    /// Control each OS call independently so the choice can change while it blocks.
    mod use_tests {
        use super::*;
        use std::sync::mpsc::{Receiver, Sender, channel};
        use std::task::{Context, Poll, Waker};

        /// A sample or write waiting for the simulated clipboard to return.
        enum Call {
            Serial(Sender<u32>),
            Read(Sender<Option<Item>>),
            Write(Item, Sender<bool>),
        }

        /// An in-memory clipboard whose caller specifies when each operation finishes.
        struct Board(Sender<Call>, bool);

        impl Clipboard for Board {
            /// Simulate either serial-based change detection or content polling.
            fn serial(&mut self) -> Option<u32> {
                if !self.1 {
                    return None;
                }
                let (tx, rx) = channel();
                self.0.send(Call::Serial(tx)).ok()?;
                rx.recv().ok()
            }

            /// Signal the read before waiting for its result.
            fn item(&mut self) -> Option<Item> {
                let (tx, rx) = channel();
                self.0.send(Call::Read(tx)).ok()?;
                rx.recv().ok().flatten()
            }

            /// Signal entry into an OS write and allow a retryable failure.
            fn set(&mut self, item: &Item) -> bool {
                let (tx, rx) = channel();
                self.0.send(Call::Write(item.clone(), tx)).is_ok() && rx.recv().unwrap_or(false)
            }
        }

        /// Starts a watcher isolated from all other tests' clipboard calls.
        fn open(calls: &'static Mutex<Option<RemoteCopy>>) -> (Share, Receiver<Call>) {
            let (tx, rx) = channel();
            (share_on(Box::new(Board(tx, false)), false, calls), rx)
        }

        /// Waits for a serial query without allowing an intervening content read.
        fn serial(rx: &Receiver<Call>) -> Sender<u32> {
            let Call::Serial(reply) = rx.recv_timeout(Duration::from_secs(4)).unwrap() else {
                panic!("unexpected clipboard access before the next serial");
            };
            reply
        }

        /// Waits for the next poll, which also confirms the previous result was processed.
        fn read(rx: &Receiver<Call>) -> Sender<Option<Item>> {
            match rx.recv_timeout(Duration::from_secs(4)).unwrap() {
                Call::Read(reply) => reply,
                Call::Write(item, _) => panic!("obsolete write reached the board: {item:?}"),
                Call::Serial(_) => panic!("missed a content read"),
            }
        }

        /// Checks the next OS write and returns the handle for completing it.
        fn write(rx: &Receiver<Call>, expected: &str) -> Sender<bool> {
            let Call::Write(item, reply) = rx.recv_timeout(Duration::from_secs(4)).unwrap() else {
                panic!("expected a write");
            };
            assert_eq!(Some(item), text(expected));
            reply
        }

        /// Polls the same async receiver the session selects, without a timing assumption.
        fn offer(sh: &mut Share) -> Poll<Option<Item>> {
            std::pin::pin!(sh.offers.recv()).poll(&mut Context::from_waker(Waker::noop()))
        }

        /// Rapid off/on clears a waiting offer and rejects a late pre-disable read.
        #[test]
        fn off_on_reseeds_after_an_inflight_read() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            let (mut sh, rx) = open(&CALLS);
            read(&rx).send(None).unwrap();
            read(&rx).send(text("pending")).unwrap();
            let late = read(&rx);
            sh.set_use(false, true);
            sh.set_use(true, true);
            assert_eq!(offer(&mut sh), Poll::Pending);
            late.send(text("stale")).unwrap();
            let seed = read(&rx);
            assert_eq!(offer(&mut sh), Poll::Pending);
            seed.send(text("copied while off")).unwrap();
            read(&rx).send(text("copied while off")).unwrap();
            let next = read(&rx);
            assert_eq!(offer(&mut sh), Poll::Pending);
            next.send(text("later")).unwrap();
            let _blocked = read(&rx);
            assert_eq!(offer(&mut sh), Poll::Ready(text("later")));
        }

        /// A late serial query cannot trigger a stale content read. On restart
        /// even a reused serial needs a baseline before normal polling resumes.
        #[test]
        fn rapid_switches_during_a_serial_query_reseed_once() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            let (tx, rx) = channel();
            let mut sh = share_on(Box::new(Board(tx, true)), false, &CALLS);
            serial(&rx).send(1).unwrap();
            read(&rx).send(text("initial")).unwrap();
            let late = serial(&rx);
            for _ in 0..32 {
                sh.set_use(false, true);
                sh.set_use(true, true);
            }
            late.send(2).unwrap();
            serial(&rx).send(1).unwrap();
            read(&rx).send(text("off")).unwrap();
            serial(&rx).send(1).unwrap();
            let changed = serial(&rx);
            assert_eq!(offer(&mut sh), Poll::Pending);
            changed.send(2).unwrap();
            read(&rx).send(text("new")).unwrap();
            let _blocked = serial(&rx);
            assert_eq!(offer(&mut sh), Poll::Ready(text("new")));
        }

        /// A disabled share stops polling, drops remote input and wakes up on close.
        #[test]
        fn disabled_watcher_sleeps_until_reenabled_or_dropped() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            let (mut sh, rx) = open(&CALLS);
            let initial = read(&rx);
            sh.set_use(false, false);
            initial.send(None).unwrap();
            sh.set_use(false, true);
            assert!(matches!(
                rx.recv_timeout(POLL * 2),
                Err(std::sync::mpsc::RecvTimeoutError::Timeout)
            ));
            assert!(sh.writes.send(text("off").unwrap()).is_err());
            drop(sh);
            assert!(matches!(
                rx.recv_timeout(Duration::from_secs(3)),
                Err(std::sync::mpsc::RecvTimeoutError::Disconnected)
            ));
        }

        /// Focus loss keeps only the newest local item and does not permit remote writes.
        #[test]
        fn behind_keeps_the_latest_local_copy_for_refocus() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            let (mut sh, rx) = open(&CALLS);
            read(&rx).send(None).unwrap();
            let first = read(&rx);
            sh.set_use(true, false);
            first.send(text("older")).unwrap();
            read(&rx).send(text("newest")).unwrap();
            let _blocked = read(&rx);
            assert_eq!(offer(&mut sh), Poll::Pending);
            assert!(sh.writes.send(text("background").unwrap()).is_err());
            sh.set_use(true, true);
            sh.set_use(true, true);
            assert_eq!(offer(&mut sh), Poll::Ready(text("newest")));
            assert_eq!(offer(&mut sh), Poll::Pending);
        }

        /// A write already in the OS may finish, but its retries and replacement
        /// must expire even if the same pane immediately regains ownership.
        #[test]
        fn delayed_write_and_retry_expire_across_quick_switches() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            for (share, success) in [(true, false), (false, false), (true, true), (false, true)] {
                let (mut sh, rx) = open(&CALLS);
                let initial = read(&rx);
                sh.writes.send(text("entered").unwrap()).unwrap();
                initial.send(None).unwrap();
                let started = write(&rx, "entered");
                sh.writes.send(text("pending").unwrap()).unwrap();
                sh.set_use(share, false);
                sh.set_use(true, true);
                started.send(success).unwrap();
                let poll = read(&rx);
                sh.writes.send(text("fresh").unwrap()).unwrap();
                sh.set_use(true, true);
                poll.send(None).unwrap();
                write(&rx, "fresh").send(true).unwrap();
            }
        }

        /// Split dequeue from execution at the real worker boundary. The
        /// clipboard lock cannot open until after both ownership changes.
        #[test]
        fn a_dequeued_write_waiting_for_the_board_cannot_outlive_ownership() {
            static CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
            for share in [true, false] {
                let (mut sh, rx) = open(&CALLS);
                let _held_read = read(&rx);
                let writes = sh.writes.clone();
                writes.send(text("obsolete").unwrap()).unwrap();
                let Some(Work::Write(item, generation)) = writes.wait(Duration::ZERO) else {
                    panic!("write not ready");
                };
                let calls = Mutex::new(None);
                let held = calls.lock().unwrap();
                let mut board = fake::Fake(Arc::default());
                std::thread::scope(|scope| {
                    scope.spawn(|| write_with_retry(&mut board, item, generation, &writes, &calls));
                    sh.set_use(share, false);
                    sh.set_use(true, true);
                    drop(held);
                });
                assert_eq!(board.item(), None);
            }
        }
    }

    /// Only the last copy waiting for a stalled system clipboard should land.
    #[test]
    fn stalled_clipboard_keeps_only_the_newest_waiting_write() {
        use std::sync::mpsc::{channel, sync_channel};
        /// A slow board reports every write and waits until its owner releases it.
        struct Busy {
            start: std::sync::mpsc::Sender<usize>,
            release: std::sync::mpsc::Receiver<()>,
        }
        impl Clipboard for Busy {
            fn serial(&mut self) -> Option<u32> {
                Some(0)
            }
            fn item(&mut self) -> Option<Item> {
                None
            }
            fn set(&mut self, item: &Item) -> bool {
                let Item::Text(value) = item else {
                    return false;
                };
                self.start.send(value.len()).unwrap();
                self.release.recv().is_ok()
            }
        }
        let (start, written) = channel();
        let (permit, release) = sync_channel(1);
        static TEST_CALLS: Mutex<Option<RemoteCopy>> = Mutex::new(None);
        let sh = share_on(Box::new(Busy { start, release }), false, &TEST_CALLS);
        sh.writes.send(Item::Text("a".into())).unwrap();
        assert_eq!(written.recv_timeout(Duration::from_secs(3)).unwrap(), 1);
        for _ in 0..64 {
            sh.writes.send(Item::Text("x".repeat(512 << 10))).unwrap();
        }
        sh.writes.send(Item::Text("last".into())).unwrap();
        permit.send(()).unwrap();
        assert_eq!(written.recv_timeout(Duration::from_secs(3)).unwrap(), 4);
        permit.send(()).unwrap();
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn x11_clipboard_serves_utf8_mimes_incr_images_and_gnome_files() {
        let (Some(srv_a), Some(srv_b)) = (x11::Server::spawn(true), x11::Server::spawn(true))
        else {
            return;
        };
        let (Some(mut a), Some(mut b)) = (
            x11::Board::with_server(srv_a),
            x11::Board::with_server(srv_b),
        ) else {
            return;
        };
        // Text: serves both `text/plain;charset=utf-8` (asked by Chromium,
        // Electron and Mutter) and `UTF8_STRING`.
        assert!(a.set(&Item::Text("剪贴板 Kyokai".into())));
        assert_eq!(
            b.read_bytes(b.atoms.UTF8_MIME_0).as_deref(),
            Some("剪贴板 Kyokai".as_bytes())
        );
        assert_eq!(b.item(), Some(Item::Text("剪贴板 Kyokai".into())));
        let first = b
            .serial()
            .expect("an X11 owner with TIMESTAMP has a serial");
        assert_eq!(b.serial(), Some(first));

        // A large image (> 256 KiB PNG) crosses X11 both ways through INCR.
        let (w, h) = (400u32, 300u32);
        let mut rgba = vec![0u8; (w * h * 4) as usize];
        let mut s = 0x1234_5678u32;
        for byte in &mut rgba {
            s = s.wrapping_mul(1664525).wrapping_add(1013904223);
            *byte = (s >> 24) as u8;
        }
        let big = Image {
            width: w,
            height: h,
            rgba,
        };
        assert!(to_png_bytes(&big).unwrap().len() > 256 * 1024);
        assert!(a.set(&Item::Image(big.clone())));
        let next = b.serial().unwrap();
        assert_ne!(next, first, "same X11 owner changed the selection");
        assert_eq!(b.item(), Some(Item::Image(big)));
        for _ in 0..20 {
            assert_eq!(b.serial(), Some(next), "an idle image needs no new read");
        }

        // Files: serves both `text/uri-list` and `x-special/gnome-copied-files`.
        let dir = std::env::temp_dir().canonicalize().unwrap();
        assert!(a.set(&Item::Files(vec![dir.clone()])));
        let gnome = b.read_bytes(b.atoms.GNOME_FILES).unwrap();
        assert!(gnome.starts_with(b"copy\nfile:///"));
        assert_eq!(b.item(), Some(Item::Files(vec![dir])));
    }

    /// Sessions' clipboards are called one at a time in a process
    /// (regression: each session's watcher read the macOS pasteboard on a
    /// thread of its own, and two at once crashed a controller's engine).
    #[test]
    fn shares_call_the_clipboard_one_at_a_time() {
        use std::sync::atomic::{AtomicU32, AtomicUsize, Ordering};

        static BUSY: AtomicUsize = AtomicUsize::new(0);
        static MOST: AtomicUsize = AtomicUsize::new(0);
        /// Counts the calls under way while each one lasts.
        fn call<T>(value: T) -> T {
            let now = BUSY.fetch_add(1, Ordering::SeqCst) + 1;
            MOST.fetch_max(now, Ordering::SeqCst);
            std::thread::sleep(Duration::from_millis(5));
            BUSY.fetch_sub(1, Ordering::SeqCst);
            value
        }
        /// A clipboard whose serial changes at every look, so each poll
        /// reads it too.
        struct Slow(AtomicU32);
        impl Clipboard for Slow {
            fn serial(&mut self) -> Option<u32> {
                call(Some(self.0.fetch_add(1, Ordering::SeqCst)))
            }
            fn item(&mut self) -> Option<Item> {
                call(Some(Item::Text("x".into())))
            }
            fn set(&mut self, _: &Item) -> bool {
                call(true)
            }
        }

        let shares: Vec<Share> = (0..3)
            .map(|_| share(Box::new(Slow(AtomicU32::new(0))), false))
            .collect();
        for sh in &shares {
            sh.writes.send(Item::Text("y".into())).unwrap();
        }
        // The first reads, the writes and a few polls of every share.
        std::thread::sleep(POLL * 3);
        drop(shares);
        assert_eq!(MOST.load(Ordering::SeqCst), 1, "clipboard calls overlapped");
    }

    /// Regression: `share()` used to sleep 500 ms before applying incoming
    /// writes, dropped items on transient `set()` failures, committed `seen`
    /// when a newly bumped serial temporarily read `None`, and let `Files`
    /// shadow images/text when `files` permission was not granted.
    #[test]
    fn share_writes_promptly_retries_and_skips_files_when_disallowed() {
        use std::sync::atomic::{AtomicU32, Ordering};
        use std::time::Instant;

        struct MockState {
            serial: AtomicU32,
            /// Serials read so far, counted once each read is done.
            serial_reads: AtomicU32,
            fail_sets: AtomicU32,
            empty_reads: AtomicU32,
            written: Mutex<Vec<Item>>,
            current: Mutex<Option<Item>>,
            fallback_no_files: Mutex<Option<Item>>,
        }
        struct Mock(Arc<MockState>);
        impl Clipboard for Mock {
            fn serial(&mut self) -> Option<u32> {
                let serial = self.0.serial.load(Ordering::SeqCst);
                self.0.serial_reads.fetch_add(1, Ordering::SeqCst);
                Some(serial)
            }
            fn item(&mut self) -> Option<Item> {
                self.item_for(true)
            }
            fn item_for(&mut self, allow_files: bool) -> Option<Item> {
                let rem = self.0.empty_reads.load(Ordering::SeqCst);
                if rem > 0 {
                    self.0.empty_reads.fetch_sub(1, Ordering::SeqCst);
                    return None;
                }
                let cur = self.0.current.lock().unwrap().clone();
                if !allow_files && matches!(cur, Some(Item::Files(_))) {
                    return self.0.fallback_no_files.lock().unwrap().clone();
                }
                cur
            }
            fn set(&mut self, item: &Item) -> bool {
                let rem = self.0.fail_sets.load(Ordering::SeqCst);
                if rem > 0 {
                    self.0.fail_sets.fetch_sub(1, Ordering::SeqCst);
                    return false;
                }
                self.0.written.lock().unwrap().push(item.clone());
                // As a system clipboard does, the write shows before its
                // serial moves.
                std::thread::sleep(Duration::from_millis(50));
                *self.0.current.lock().unwrap() = Some(item.clone());
                self.0.serial.fetch_add(1, Ordering::SeqCst);
                true
            }
        }

        let state = Arc::new(MockState {
            serial: AtomicU32::new(1),
            serial_reads: AtomicU32::new(0),
            fail_sets: AtomicU32::new(2),
            empty_reads: AtomicU32::new(0),
            written: Mutex::new(Vec::new()),
            current: Mutex::new(None),
            fallback_no_files: Mutex::new(None),
        });
        let mut sh = share(Box::new(Mock(state.clone())), false);

        // Incoming write wakes share() without waiting a full poll cycle and
        // survives 2 transient clipboard-lock failures.
        sh.writes.send(Item::Text("incoming".into())).unwrap();
        let deadline = Instant::now() + Duration::from_secs(2);
        while state.written.lock().unwrap().is_empty() {
            assert!(Instant::now() < deadline, "write was not applied");
            std::thread::sleep(Duration::from_millis(5));
        }
        assert_eq!(state.fail_sets.load(Ordering::SeqCst), 0);
        assert_eq!(
            state.written.lock().unwrap().as_slice(),
            &[Item::Text("incoming".into())]
        );
        // The share reads the serial its write left before the next copy, as
        // a person copying again would: a serial read after the write shows
        // up first. Copying earlier, the share took the copy for its own
        // write and never offered it (failed CI on Windows ARM).
        let reads = state.serial_reads.load(Ordering::SeqCst);
        while state.serial_reads.load(Ordering::SeqCst) == reads {
            assert!(Instant::now() < deadline, "serial not read after the write");
            std::thread::sleep(Duration::from_millis(5));
        }

        // Serial bumps while clipboard temporarily reads None (lock / delayed
        // rendering): share() retries instead of committing `seen` early.
        *state.current.lock().unwrap() = Some(Item::Text("delayed".into()));
        state.empty_reads.store(2, Ordering::SeqCst);
        state.serial.fetch_add(1, Ordering::SeqCst);
        let rt = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        let got = rt
            .block_on(async {
                tokio::time::timeout(Duration::from_secs(2), sh.offers.recv()).await
            })
            .expect("delayed copy timed out");
        assert_eq!(got, Some(Item::Text("delayed".into())));

        // When `allow_files` is false, an app placing both a file path and an
        // image on the clipboard still shares the image.
        let pic = image(8, 6, 123);
        *state.current.lock().unwrap() = Some(Item::Files(vec![PathBuf::from("/tmp/a.png")]));
        *state.fallback_no_files.lock().unwrap() = Some(pic.clone());
        state.serial.fetch_add(1, Ordering::SeqCst);
        let got_pic = rt
            .block_on(async {
                tokio::time::timeout(Duration::from_secs(2), sh.offers.recv()).await
            })
            .expect("fallback image timed out");
        assert_eq!(got_pic, Some(pic));
    }

    /// Regression: noisy high-resolution screenshots whose PNG exceeded 3 MiB
    /// were silently dropped instead of downscaled to fit the wire limit.
    #[test]
    fn oversized_noisy_images_downscale_to_fit_wire_limit() {
        let (w, h) = (1100u32, 900u32);
        let mut rgba = vec![0u8; (w * h * 4) as usize];
        let mut s = 0xCAFE_BABEu32;
        for b in &mut rgba {
            s = s.wrapping_mul(1664525).wrapping_add(1013904223);
            *b = (s >> 24) as u8;
        }
        let img = Image {
            width: w,
            height: h,
            rgba,
        };
        assert!(
            encode_png(&img, png::Compression::Fast).unwrap().len() > MAX_PNG_WIRE,
            "test image must exceed wire limit before downscaling"
        );
        let wire = to_png_bytes(&img).expect("downscaled PNG fits wire limit");
        assert!(wire.len() <= MAX_PNG_WIRE);
        let decoded = from_png_bytes(&wire).expect("downscaled PNG decodes cleanly");
        assert!(decoded.width < w && decoded.height < h);
    }
}
