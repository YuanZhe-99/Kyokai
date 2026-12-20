//! Pixel formats between capture, the codec and the viewer: captured BGRA
//! scaled into NV12 for the encoder, decoded NV12 into RGBA for the viewer
//! (BT.601, limited range, as the H.264 transforms expect by default).
//!
//! The conversions and the screen source run on Windows only so far; macOS
//! capture (ScreenCaptureKit) and its codec come with the Mac pass.
#![cfg_attr(not(windows), allow(dead_code))]

/// The encoded size for a captured screen: the screen scaled down to fit
/// `max_w`×`max_h`, keeping its aspect, with even sides (4:2:0 needs them).
pub fn fit(width: u32, height: u32, max_w: u32, max_h: u32) -> (u32, u32) {
    let scale = (max_w as f64 / width as f64)
        .min(max_h as f64 / height as f64)
        .min(1.0);
    let even = |v: f64| ((v.round() as u32) & !1).max(2);
    (even(width as f64 * scale), even(height as f64 * scale))
}

/// A captured BGRA picture: top-down rows of `stride` bytes.
#[derive(Clone, Copy)]
pub struct Picture<'a> {
    pub bgra: &'a [u8],
    pub width: usize,
    pub height: usize,
    pub stride: usize,
}

/// Where each output column's and row's nearest source pixel is, for one
/// size pair: computed when the sizes change, so that scaling costs no
/// division per pixel.
#[derive(Default)]
struct Nearest {
    /// Source width, height and stride; output width and height.
    size: (usize, usize, usize, usize, usize),
    /// Byte offset in its row of each output column's source pixel.
    cols: Vec<usize>,
    /// Byte offset of each output row's source row.
    rows: Vec<usize>,
}

impl Nearest {
    /// The offsets for `src` shown as `out_w`×`out_h`.
    fn offsets(&mut self, src: &Picture<'_>, out_w: usize, out_h: usize) -> (&[usize], &[usize]) {
        let size = (src.width, src.height, src.stride, out_w, out_h);
        if self.size != size {
            self.size = size;
            self.cols = (0..out_w).map(|x| x * src.width / out_w * 4).collect();
            self.rows = (0..out_h)
                .map(|y| y * src.height / out_h * src.stride)
                .collect();
        }
        (&self.cols, &self.rows)
    }
}

thread_local! {
    /// The scaling offsets of this thread's stream: a capture thread
    /// converts one stream, whose size seldom changes.
    static NEAREST: std::cell::RefCell<Nearest> = std::cell::RefCell::default();
}

/// Converts a BGRA picture (`stride` bytes per row) into NV12 of
/// `out_w`×`out_h`, scaling with the nearest pixel, for the tests (the
/// encoders convert into their own buffers, `bgra_to_nv12_planes`).
/// Notes: `nv12` is resized to out_w × out_h × 3/2; no allocation once it
/// has that size.
#[cfg(test)]
pub fn bgra_to_nv12(
    bgra: &[u8],
    width: usize,
    height: usize,
    stride: usize,
    out_w: usize,
    out_h: usize,
    nv12: &mut Vec<u8>,
) {
    nv12.resize(out_w * out_h * 3 / 2, 0);
    let (y, uv) = nv12.split_at_mut(out_w * out_h);
    let src = Picture {
        bgra,
        width,
        height,
        stride,
    };
    bgra_to_nv12_planes(src, out_w, out_h, y, out_w, uv, out_w);
}

/// Converts a BGRA picture into NV12 planes of `out_w`×`out_h`: `y`, and
/// `uv` with U and V interleaved, each `*_stride` bytes per row, scaling
/// with the nearest pixel; a 2×2 block's chroma is the average of its four
/// pixels.
/// Notes: processes two output rows per pass so each source row is read once
/// while hot in cache; uses a bit-exact NEON fast path on aarch64 for unscaled
/// and exact 2× downscale (e.g. 4K → 1080p); nothing allocates once sizes settle.
pub fn bgra_to_nv12_planes(
    src: Picture<'_>,
    out_w: usize,
    out_h: usize,
    y: &mut [u8],
    y_stride: usize,
    uv: &mut [u8],
    uv_stride: usize,
) {
    let same = src.width == out_w && src.height == out_h;
    let half2x = src.width == out_w * 2 && src.height == out_h * 2;
    NEAREST.with_borrow_mut(|near| {
        let (cols, rows) = near.offsets(&src, out_w, out_h);
        let pairs_h = out_h / 2;
        for cy in 0..pairs_h {
            let (a, b) = (&src.bgra[rows[2 * cy]..], &src.bgra[rows[2 * cy + 1]..]);
            let (y_top, y_rest) = y[(2 * cy) * y_stride..].split_at_mut(y_stride);
            let y0 = &mut y_top[..out_w];
            let y1 = &mut y_rest[..out_w];
            let uv_line = &mut uv[cy * uv_stride..][..out_w / 2 * 2];

            #[cfg(target_arch = "aarch64")]
            let mut x = if same {
                neon_nv12_pair_1x(a, b, y0, y1, uv_line, out_w)
            } else if half2x {
                neon_nv12_pair_2x(a, b, y0, y1, uv_line, out_w)
            } else {
                0
            };
            #[cfg(not(target_arch = "aarch64"))]
            let mut x = {
                let _ = half2x;
                0
            };

            if same {
                while x + 2 <= out_w {
                    let off = x * 4;
                    let (a0, a1) = (&a[off..off + 4], &a[off + 4..off + 8]);
                    let (b0, b1) = (&b[off..off + 4], &b[off + 4..off + 8]);
                    y0[x] = luma(a0[2].into(), a0[1].into(), a0[0].into());
                    y0[x + 1] = luma(a1[2].into(), a1[1].into(), a1[0].into());
                    y1[x] = luma(b0[2].into(), b0[1].into(), b0[0].into());
                    y1[x + 1] = luma(b1[2].into(), b1[1].into(), b1[0].into());
                    let r = (a0[2] as i32 + a1[2] as i32 + b0[2] as i32 + b1[2] as i32) / 4;
                    let g = (a0[1] as i32 + a1[1] as i32 + b0[1] as i32 + b1[1] as i32) / 4;
                    let bl = (a0[0] as i32 + a1[0] as i32 + b0[0] as i32 + b1[0] as i32) / 4;
                    (uv_line[x], uv_line[x + 1]) = chroma_of(r, g, bl);
                    x += 2;
                }
                if x < out_w {
                    let off = x * 4;
                    y0[x] = luma(a[off + 2].into(), a[off + 1].into(), a[off].into());
                    y1[x] = luma(b[off + 2].into(), b[off + 1].into(), b[off].into());
                }
            } else {
                while x + 2 <= out_w {
                    let (c0, c1) = (cols[x], cols[x + 1]);
                    let (a0, a1) = (&a[c0..c0 + 4], &a[c1..c1 + 4]);
                    let (b0, b1) = (&b[c0..c0 + 4], &b[c1..c1 + 4]);
                    y0[x] = luma(a0[2].into(), a0[1].into(), a0[0].into());
                    y0[x + 1] = luma(a1[2].into(), a1[1].into(), a1[0].into());
                    y1[x] = luma(b0[2].into(), b0[1].into(), b0[0].into());
                    y1[x + 1] = luma(b1[2].into(), b1[1].into(), b1[0].into());
                    let r = (a0[2] as i32 + a1[2] as i32 + b0[2] as i32 + b1[2] as i32) / 4;
                    let g = (a0[1] as i32 + a1[1] as i32 + b0[1] as i32 + b1[1] as i32) / 4;
                    let bl = (a0[0] as i32 + a1[0] as i32 + b0[0] as i32 + b1[0] as i32) / 4;
                    (uv_line[x], uv_line[x + 1]) = chroma_of(r, g, bl);
                    x += 2;
                }
                if x < out_w {
                    let c = cols[x];
                    y0[x] = luma(a[c + 2].into(), a[c + 1].into(), a[c].into());
                    y1[x] = luma(b[c + 2].into(), b[c + 1].into(), b[c].into());
                }
            }
        }
        if out_h % 2 == 1 {
            let oy = out_h - 1;
            let from = &src.bgra[rows[oy]..];
            let line = &mut y[oy * y_stride..][..out_w];
            if same {
                for (px, out) in from[..out_w * 4].as_chunks::<4>().0.iter().zip(line) {
                    *out = luma(px[2].into(), px[1].into(), px[0].into());
                }
            } else {
                for (out, &c) in line.iter_mut().zip(cols) {
                    *out = luma(from[c + 2].into(), from[c + 1].into(), from[c].into());
                }
            }
        }
    });
}

/// Computes 16 BT.601 limited-range luma bytes from deinterleaved B, G, R lanes,
/// bit-exact with scalar `luma`.
#[cfg(target_arch = "aarch64")]
#[inline(always)]
unsafe fn neon_luma16(
    b: std::arch::aarch64::uint8x16_t,
    g: std::arch::aarch64::uint8x16_t,
    r: std::arch::aarch64::uint8x16_t,
) -> std::arch::aarch64::uint8x16_t {
    use std::arch::aarch64::*;
    // SAFETY: NEON is part of the aarch64 baseline; register-only intrinsics.
    unsafe {
        let c66 = vdup_n_u8(66);
        let c129 = vdup_n_u8(129);
        let c25 = vdup_n_u8(25);
        let c128 = vdupq_n_u16(128);
        let c16 = vdupq_n_u8(16);
        let lo = vmlal_u8(
            vmlal_u8(vmull_u8(vget_low_u8(r), c66), vget_low_u8(g), c129),
            vget_low_u8(b),
            c25,
        );
        let hi = vmlal_u8(
            vmlal_u8(vmull_u8(vget_high_u8(r), c66), vget_high_u8(g), c129),
            vget_high_u8(b),
            c25,
        );
        let y = vcombine_u8(
            vshrn_n_u16::<8>(vaddq_u16(lo, c128)),
            vshrn_n_u16::<8>(vaddq_u16(hi, c128)),
        );
        vaddq_u8(y, c16)
    }
}

/// Computes 8 interleaved BT.601 limited-range (U, V) chroma pairs from two rows
/// of 16 deinterleaved B, G, R pixels, bit-exact with scalar `chroma_of`.
#[cfg(target_arch = "aarch64")]
#[inline(always)]
unsafe fn neon_chroma8(
    ba: std::arch::aarch64::uint8x16_t,
    ga: std::arch::aarch64::uint8x16_t,
    ra: std::arch::aarch64::uint8x16_t,
    bb: std::arch::aarch64::uint8x16_t,
    gb: std::arch::aarch64::uint8x16_t,
    rb: std::arch::aarch64::uint8x16_t,
) -> std::arch::aarch64::uint8x8x2_t {
    use std::arch::aarch64::*;
    // SAFETY: NEON is part of the aarch64 baseline; register-only intrinsics.
    unsafe {
        let avg =
            |a, b| vreinterpretq_s16_u16(vshrq_n_u16::<2>(vaddq_u16(vpaddlq_u8(a), vpaddlq_u8(b))));
        let r = avg(ra, rb);
        let g = avg(ga, gb);
        let b = avg(ba, bb);
        let c128 = vdupq_n_s16(128);
        let u = vmlaq_s16(
            vmlaq_s16(vmlaq_s16(c128, b, vdupq_n_s16(112)), g, vdupq_n_s16(-74)),
            r,
            vdupq_n_s16(-38),
        );
        let v = vmlaq_s16(
            vmlaq_s16(vmlaq_s16(c128, r, vdupq_n_s16(112)), g, vdupq_n_s16(-94)),
            b,
            vdupq_n_s16(-18),
        );
        let u8s = vmovn_u16(vreinterpretq_u16_s16(vaddq_s16(vshrq_n_s16::<8>(u), c128)));
        let v8s = vmovn_u16(vreinterpretq_u16_s16(vaddq_s16(vshrq_n_s16::<8>(v), c128)));
        uint8x8x2_t(u8s, v8s)
    }
}

/// Processes 16-pixel blocks of an unscaled BGRA row pair into NV12 using NEON.
/// Returns: number of output columns completed (a multiple of 16).
#[cfg(target_arch = "aarch64")]
fn neon_nv12_pair_1x(
    a: &[u8],
    b: &[u8],
    y0: &mut [u8],
    y1: &mut [u8],
    uv: &mut [u8],
    out_w: usize,
) -> usize {
    use std::arch::aarch64::*;
    let chunks = out_w / 16;
    let done = chunks * 16;
    // SAFETY: NEON is baseline on aarch64; each iteration reads 64 bytes from
    // `a` and `b` (up to `done * 4 <= out_w * 4`) and writes 16 bytes into
    // `y0`, `y1` and `uv` (up to `done <= out_w` and `done <= uv.len()`).
    unsafe {
        for i in 0..chunks {
            let x = i * 16;
            let pa = vld4q_u8(a.as_ptr().add(x * 4));
            let pb = vld4q_u8(b.as_ptr().add(x * 4));
            vst1q_u8(y0.as_mut_ptr().add(x), neon_luma16(pa.0, pa.1, pa.2));
            vst1q_u8(y1.as_mut_ptr().add(x), neon_luma16(pb.0, pb.1, pb.2));
            let c = neon_chroma8(pa.0, pa.1, pa.2, pb.0, pb.1, pb.2);
            vst2_u8(uv.as_mut_ptr().add(x), c);
        }
    }
    done
}

/// Processes 16-pixel output blocks of an exact 2× horizontal downscale BGRA
/// row pair (e.g. 4K → 1080p, sampling even source pixels `2*x`) into NV12
/// using NEON. Returns: number of output columns completed (a multiple of 16).
#[cfg(target_arch = "aarch64")]
fn neon_nv12_pair_2x(
    a: &[u8],
    b: &[u8],
    y0: &mut [u8],
    y1: &mut [u8],
    uv: &mut [u8],
    out_w: usize,
) -> usize {
    use std::arch::aarch64::*;
    let chunks = out_w / 16;
    let done = chunks * 16;
    // SAFETY: NEON is baseline on aarch64; each iteration reads 128 bytes
    // (32 source BGRA pixels) from `a` and `b` (up to `done * 8 <= src.width * 4`)
    // and writes 16 bytes into `y0`, `y1` and `uv`.
    unsafe {
        for i in 0..chunks {
            let x = i * 16;
            let s = x * 8;
            let pa0 = vld4q_u8(a.as_ptr().add(s));
            let pa1 = vld4q_u8(a.as_ptr().add(s + 64));
            let ba = vuzp1q_u8(pa0.0, pa1.0);
            let ga = vuzp1q_u8(pa0.1, pa1.1);
            let ra = vuzp1q_u8(pa0.2, pa1.2);
            let pb0 = vld4q_u8(b.as_ptr().add(s));
            let pb1 = vld4q_u8(b.as_ptr().add(s + 64));
            let bb = vuzp1q_u8(pb0.0, pb1.0);
            let gb = vuzp1q_u8(pb0.1, pb1.1);
            let rb = vuzp1q_u8(pb0.2, pb1.2);
            vst1q_u8(y0.as_mut_ptr().add(x), neon_luma16(ba, ga, ra));
            vst1q_u8(y1.as_mut_ptr().add(x), neon_luma16(bb, gb, rb));
            let c = neon_chroma8(ba, ga, ra, bb, gb, rb);
            vst2_u8(uv.as_mut_ptr().add(x), c);
        }
    }
    done
}

/// BT.601 limited-range luma of an RGB pixel.
fn luma(r: i32, g: i32, b: i32) -> u8 {
    (((66 * r + 129 * g + 25 * b + 128) >> 8) + 16) as u8
}

/// BT.601 limited-range chroma (U, V) of an RGB pixel.
fn chroma_of(r: i32, g: i32, b: i32) -> (u8, u8) {
    (
        (((-38 * r - 74 * g + 112 * b + 128) >> 8) + 128) as u8,
        (((112 * r - 94 * g - 18 * b + 128) >> 8) + 128) as u8,
    )
}

#[cfg(not(target_os = "android"))]
/// Converts a BGRA picture (`stride` bytes per row) into planar YUV laid
/// out as `layout` (the software encoders' I420 or, with `i444`, I444),
/// scaling to the layout's size with the nearest pixel.
/// Notes: `out` is resized to hold the layout; no allocation once it has
/// that size.
pub fn bgra_to_planar(
    bgra: &[u8],
    width: usize,
    height: usize,
    stride: usize,
    layout: &rustdesk_codec::EncodeYuvFormat,
    i444: bool,
    out: &mut Vec<u8>,
) {
    let (out_w, out_h) = (layout.w, layout.h);
    let (cw, ch) = if i444 {
        (out_w, out_h)
    } else {
        (out_w.div_ceil(2), out_h.div_ceil(2))
    };
    let [ys, us, vs] = [layout.stride[0], layout.stride[1], layout.stride[2]];
    out.resize(layout.v + vs * ch, 0);
    let src = Picture {
        bgra,
        width,
        height,
        stride,
    };
    NEAREST.with_borrow_mut(|near| {
        let (cols, rows) = near.offsets(&src, out_w, out_h);
        let px = |x: usize, y: usize| {
            let i = rows[y.min(out_h - 1)] + cols[x.min(out_w - 1)];
            (bgra[i + 2] as i32, bgra[i + 1] as i32, bgra[i] as i32)
        };
        let (luma_plane, chroma) = out.split_at_mut(layout.u);
        for (y, &row) in rows.iter().enumerate() {
            let from = &bgra[row..];
            for (o, &c) in luma_plane[y * ys..][..out_w].iter_mut().zip(cols) {
                *o = luma(from[c + 2].into(), from[c + 1].into(), from[c].into());
            }
        }
        let (u_plane, v_plane) = chroma.split_at_mut(layout.v - layout.u);
        for y in 0..ch {
            let (u_line, v_line) = (&mut u_plane[y * us..][..cw], &mut v_plane[y * vs..][..cw]);
            for (x, (u, v)) in u_line.iter_mut().zip(v_line).enumerate() {
                let (r, g, b) = if i444 {
                    px(x, y)
                } else {
                    // The average of the 2×2 block's corners.
                    let (mut r, mut g, mut b) = (0, 0, 0);
                    for (dx, dy) in [(0, 0), (1, 0), (0, 1), (1, 1)] {
                        let p = px(x * 2 + dx, y * 2 + dy);
                        r += p.0;
                        g += p.1;
                        b += p.2;
                    }
                    (r / 4, g / 4, b / 4)
                };
                (*u, *v) = chroma_of(r, g, b);
            }
        }
    });
}

/// The chroma terms of a BT.601 limited-range U, V pair, shared by the
/// pixels the pair covers.
#[cfg(test)]
#[inline(always)]
fn chroma_terms(u: u8, v: u8) -> (i32, i32, i32) {
    let (d, e) = (u as i32 - 128, v as i32 - 128);
    (409 * e, -100 * d - 208 * e, 516 * d)
}

/// The RGBA pixel of a luma sample with its chroma terms.
#[cfg(test)]
#[inline(always)]
fn pixel(y: u8, (r, g, b): (i32, i32, i32)) -> [u8; 4] {
    let c = 298 * (y as i32 - 16) + 128;
    let clip = |v: i32| (v >> 8).clamp(0, 255) as u8;
    [clip(c + r), clip(c + g), clip(c + b), 255]
}

/// Converts planar YUV (I420, or I444 with `i444`; planes Y, U, V with
/// their strides) into RGBA of width×height.
#[cfg(test)]
pub fn planar_to_rgba(
    planes: [&[u8]; 3],
    strides: [usize; 3],
    width: usize,
    height: usize,
    i444: bool,
    rgba: &mut Vec<u8>,
) {
    rgba.resize(width * height * 4, 0);
    if width == 0 {
        return;
    }
    for (y, line) in rgba.chunks_exact_mut(width * 4).enumerate() {
        let cy = if i444 { y } else { y / 2 };
        let luma_row = &planes[0][y * strides[0]..][..width];
        let (ur, vr) = (&planes[1][cy * strides[1]..], &planes[2][cy * strides[2]..]);
        if i444 {
            let pixels = line.as_chunks_mut::<4>().0.iter_mut();
            for (((out, &l), &u), &v) in pixels.zip(luma_row).zip(ur).zip(vr) {
                *out = pixel(l, chroma_terms(u, v));
            }
        } else {
            let pairs = width / 2;
            let whole = line[..pairs * 8]
                .as_chunks_mut::<8>()
                .0
                .iter_mut()
                .zip(luma_row.as_chunks::<2>().0)
                .zip(ur.iter().zip(vr));
            for ((out, l), (&u, &v)) in whole {
                let t = chroma_terms(u, v);
                out[..4].copy_from_slice(&pixel(l[0], t));
                out[4..].copy_from_slice(&pixel(l[1], t));
            }
            if width % 2 == 1 {
                let t = chroma_terms(ur[pairs], vr[pairs]);
                line[pairs * 8..].copy_from_slice(&pixel(luma_row[width - 1], t));
            }
        }
    }
}

/// Converts NV12 (`stride` bytes per luma row; chroma follows the luma
/// plane of `stride` × `rows`) into RGBA of width×height.
#[cfg(test)]
pub fn nv12_to_rgba(
    nv12: &[u8],
    width: usize,
    height: usize,
    stride: usize,
    rows: usize,
    rgba: &mut Vec<u8>,
) {
    let (y, uv) = nv12.split_at(stride * rows);
    nv12_planes_to_rgba(y, stride, uv, stride, width, height, rgba);
}

/// Converts NV12 planes (`y`, and `uv` with U and V interleaved, with their
/// strides) into RGBA of width×height.
#[cfg(test)]
pub fn nv12_planes_to_rgba(
    y: &[u8],
    y_stride: usize,
    uv: &[u8],
    uv_stride: usize,
    width: usize,
    height: usize,
    rgba: &mut Vec<u8>,
) {
    rgba.resize(width * height * 4, 0);
    if width == 0 {
        return;
    }
    let pairs = width / 2;
    for (row, line) in rgba.chunks_exact_mut(width * 4).enumerate() {
        let luma_row = &y[row * y_stride..][..width];
        let chroma = &uv[row / 2 * uv_stride..][..width.div_ceil(2) * 2];
        let whole = line[..pairs * 8]
            .as_chunks_mut::<8>()
            .0
            .iter_mut()
            .zip(luma_row.as_chunks::<2>().0)
            .zip(chroma.as_chunks::<2>().0);
        for ((out, l), c) in whole {
            let t = chroma_terms(c[0], c[1]);
            out[..4].copy_from_slice(&pixel(l[0], t));
            out[4..].copy_from_slice(&pixel(l[1], t));
        }
        if width % 2 == 1 {
            let t = chroma_terms(chroma[pairs * 2], chroma[pairs * 2 + 1]);
            line[pairs * 8..].copy_from_slice(&pixel(luma_row[width - 1], t));
        }
    }
}

use crate::media::{self, VideoStart};
use serde::{Deserialize, Serialize};
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tokio::sync::mpsc;

/// Frame rate the host captures and encodes at.
pub const FPS: u32 = 30;
/// Highest frame-rate cap a viewer may choose (supports 90/120/144/240 Hz gaming monitors).
pub const MAX_FPS: u32 = 240;
/// Largest picture a NanoKVM USB's card is sent at; bigger ones are scaled
/// down.
pub(crate) const MAX_SIZE: (u32, u32) = (1920, 1080);
/// Target bitrate before a session sets one (a stream opens at the
/// session's own, `Want`).
const BITRATE: u32 = 4_000_000;
/// The QoS ratio of the Balanced preset (RustDesk's), for a stream opened
/// without a session's.
const BALANCED: f32 = 0.67;
/// The ceilings a stream falls back through when an encoder refuses a
/// larger picture, largest first (the shorter side, in pixels).
const STEPS: [u32; 3] = [2160, 1440, 1080];
/// The ceiling where the host encodes or the viewer decodes in software:
/// what every stream had before the controller chose (1080p).
const SOFT_SHORT: u32 = 1080;

/// How large a picture the controller wants (`quality`'s `size`): Auto,
/// the display as it is, or a ceiling on the picture's shorter side. A
/// picture is only ever scaled down, its shape kept.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Size {
    /// The display as it is up to 2160 where the host encodes and the
    /// viewer decodes in hardware, else 1080.
    #[default]
    Auto,
    /// The display as it is.
    Native,
    /// At most this many pixels on the shorter side: 2160, 1440, 1080 or
    /// 720.
    Max(u32),
}

impl Size {
    /// The size a wire name stands for (`auto`, `native`, `2160`, `1440`,
    /// `1080`, `720`), None for anything else.
    pub fn parse(name: &str) -> Option<Size> {
        match name {
            "auto" => Some(Size::Auto),
            "native" => Some(Size::Native),
            "2160" => Some(Size::Max(2160)),
            "1440" => Some(Size::Max(1440)),
            "1080" => Some(Size::Max(1080)),
            "720" => Some(Size::Max(720)),
            _ => None,
        }
    }

    /// The size's wire name.
    pub fn name(self) -> String {
        match self {
            Size::Auto => "auto".into(),
            Size::Native => "native".into(),
            Size::Max(n) => n.to_string(),
        }
    }

    /// The ceilings to try, largest first: the next ones are taken when an
    /// encoder refuses a picture that large.
    /// Inputs: `hardware`, whether the viewer decodes the codec in hardware
    /// (Auto's rule; the host's own encoder is checked once it opens).
    pub fn ceilings(self, hardware: bool) -> Vec<u32> {
        match self {
            Size::Auto if hardware => STEPS.to_vec(),
            Size::Auto => vec![SOFT_SHORT],
            Size::Native => std::iter::once(u32::MAX).chain(STEPS).collect(),
            Size::Max(n) => std::iter::once(n)
                .chain(STEPS.into_iter().filter(|s| *s < n))
                .collect(),
        }
    }
}

impl Serialize for Size {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.name())
    }
}

impl<'de> Deserialize<'de> for Size {
    fn deserialize<D: serde::Deserializer<'de>>(d: D) -> Result<Size, D::Error> {
        let name = String::deserialize(d)?;
        Ok(Size::parse(&name).unwrap_or_default())
    }
}

/// The encoded size for a captured screen under a ceiling on its shorter
/// side: scaled down so that the shorter side is at most `short` and the
/// longer at most 32/9 of that (room for ultrawide displays), its aspect
/// kept, with even sides (4:2:0 needs them).
pub fn fit_short(width: u32, height: u32, short: u32) -> (u32, u32) {
    let (s, l) = (width.min(height).max(1), width.max(height).max(1));
    let short = f64::from(short);
    let scale = (short / f64::from(s))
        .min(short * 32.0 / 9.0 / f64::from(l))
        .min(1.0);
    let even = |v: f64| ((v.round() as u32) & !1).max(2);
    (
        even(f64::from(width) * scale),
        even(f64::from(height) * scale),
    )
}

/// Maximum target bitrate ceiling (150 Mbps) for 4K 120–240 Hz LAN game streaming.
pub const MAX_BITRATE_KBPS: u32 = 150_000;

/// The bitrate a stream of `width`×`height` gets at QoS `ratio`, in kbit/s:
/// RustDesk's base for the size times the ratio, plus a hardware-encoder
/// allowance (×2.0 for H.264, ×1.35 for HEVC below a 2 Mbit/s base, tapering
/// smoothly towards ×1 above) reflecting HEVC's higher compression efficiency
/// over H.264 while preserving sharp text on hardware encoders.
pub fn bitrate_kbps(width: u32, height: u32, ratio: f32, codec: &str, hardware: bool) -> u32 {
    let base = rustdesk_qos::base_bitrate(width, height) as f32 * ratio;
    let extra = match (hardware, codec) {
        (true, "h264") => 1.0,
        (true, "hevc") => 0.35,
        _ => 0.0,
    };
    let factor = if base > 2000.0 {
        1.0 + extra / (1.0 + (base - 2000.0) * 0.001)
    } else {
        1.0 + extra
    };
    ((base * factor) as u32).min(MAX_BITRATE_KBPS)
}

/// Extends `bitrate_kbps` with gentle sublinear scaling for high frame rates
/// (`fps > 30`, up to ×2.0 at 240 fps) so high-refresh motion stays sharp on
/// fast paths while congested links remain bounded by `DeliveryControl`.
pub fn bitrate_kbps_for_fps(
    width: u32,
    height: u32,
    ratio: f32,
    codec: &str,
    hardware: bool,
    fps: u32,
) -> u32 {
    let base = bitrate_kbps(width, height, ratio, codec, hardware);
    if fps <= FPS {
        return base;
    }
    let scale = (fps as f32 / FPS as f32).powf(0.45).min(2.0);
    ((base as f32 * scale).round() as u32).min(MAX_BITRATE_KBPS)
}

/// Chooses the media chunk plaintext ceiling from the current target bitrate
/// (`kbps`) targeting ~8 ms of wire serialization time per chunk, clamped to
/// `[2 KiB, max_plaintext]`. Keeps urgent interleave latency tiny on narrow
/// 1–4 Mbit/s links while preserving full 64 KiB framing efficiency on LAN.
pub fn chunk_plaintext_size(kbps: u32, max_plaintext: usize) -> usize {
    let cap = match kbps {
        0 | 32_000.. => max_plaintext,
        16_000..32_000 => 32_768,
        8_000..16_000 => 16_384,
        4_000..8_000 => 8_192,
        2_000..4_000 => 4_096,
        _ => 2_048,
    };
    cap.min(max_plaintext)
}

/// One encoded frame currently in flight toward the controller.
struct InFlightFrame {
    stream: u8,
    frame: u32,
    bytes: usize,
    sent_at: Instant,
    /// Old-route frames still occupy the window but cannot train the new path.
    previous_path: bool,
}

/// Delivery-aware pacing and queue-delay controller paired with RustDesk's QoS
/// on the host: tracks in-flight frames/bytes across single and multi-display
/// streams, delivered payload goodput (automatically reflecting EasyTier
/// framing, encryption, retransmissions and UDP FEC without double-counting),
/// and excess queuing delay above baseline RTT. Reacts within 80–160 ms via
/// `on_fast_tick` so sudden narrow-link bottlenecks drain before 1 s spikes form.
#[derive(Default)]
pub struct DeliveryControl {
    in_flight: std::collections::VecDeque<InFlightFrame>,
    in_flight_bytes: usize,
    rtts: std::collections::VecDeque<u32>,
    ack_window: std::collections::VecDeque<(Instant, usize)>,
    goodput_kbps: Option<u32>,
    /// Some(0) is a fresh acknowledgement at baseline RTT. None is no sample.
    last_frame_excess_ms: Option<u32>,
    last_probe_excess_ms: Option<u32>,
    queue_ms: u32,
    cap_kbps: Option<u32>,
    congested_ticks: u8,
    fast_congested_ticks: u8,
    clean_ticks: u8,
    last_cut: Option<Instant>,
}

impl DeliveryControl {
    /// Sliding RTT sample count used for baseline minimum RTT estimation.
    const RTT_WINDOW: usize = 20;
    /// Sliding duration over which acknowledged payload bytes estimate goodput.
    const GOODPUT_WINDOW: Duration = Duration::from_secs(2);
    /// Minimum active payload span and bytes required before learning goodput.
    const MIN_GOODPUT_SPAN: Duration = Duration::from_millis(120);
    const MIN_GOODPUT_BYTES: usize = 16 << 10;
    /// Minimum bitrate floor for congestion capping (kbit/s).
    const MIN_CAP_KBPS: u32 = 250;
    /// Give the encoder time to apply a change before cutting another flight.
    const CUT_COOLDOWN: Duration = Duration::from_millis(600);

    /// Lowest RTT observed in the recent sliding window (0 if none yet).
    pub fn min_rtt_ms(&self) -> u32 {
        self.rtts.iter().copied().min().unwrap_or(0)
    }

    /// Current excess queuing delay above baseline RTT (milliseconds).
    pub fn queue_ms(&self) -> u32 {
        self.queue_ms
    }

    /// Current congestion bitrate cap in kbit/s, or None when uncongested.
    pub fn cap_kbps(&self) -> Option<u32> {
        self.cap_kbps
    }

    /// Whether the path is currently showing congestion or an active cap.
    pub fn is_congested(&self) -> bool {
        self.cap_kbps.is_some()
            || self.congested_ticks > 0
            || self.fast_congested_ticks > 0
            || self.queue_ms >= 35
    }

    /// Smoothed acknowledged payload goodput in kbit/s, if measured.
    pub fn goodput_kbps(&self) -> Option<u32> {
        self.goodput_kbps
    }

    /// Age in milliseconds of the oldest unacknowledged frame in flight (0 if none).
    pub fn oldest_inflight_ms(&self, now: Instant) -> u32 {
        self.in_flight
            .front()
            .map(|f| now.saturating_duration_since(f.sent_at).as_millis() as u32)
            .unwrap_or(0)
    }

    /// Resets per-stream in-flight frame state (e.g. when reopening capture on
    /// a new stream or display) while retaining learned RTT baseline.
    pub fn clear_in_flight(&mut self) {
        self.in_flight.clear();
        self.in_flight_bytes = 0;
        self.last_frame_excess_ms = None;
    }

    /// Clears learned RTT baseline and capacity after a route or transport change
    /// so stale measurements from the previous path never hold back the new one.
    pub fn on_path_change(&mut self) {
        for frame in &mut self.in_flight {
            frame.previous_path = true;
        }
        self.rtts.clear();
        self.ack_window.clear();
        self.goodput_kbps = None;
        self.last_frame_excess_ms = None;
        self.last_probe_excess_ms = None;
        self.queue_ms = 0;
        self.cap_kbps = None;
        self.congested_ticks = 0;
        self.fast_congested_ticks = 0;
        self.clean_ticks = 0;
        self.last_cut = None;
    }

    /// Records a stream delay-probe reply RTT sample.
    pub fn on_probe(&mut self, rtt_ms: u32) {
        let rtt = rtt_ms.max(1);
        if self.rtts.len() == Self::RTT_WINDOW {
            self.rtts.pop_front();
        }
        self.rtts.push_back(rtt);
        let base = self.min_rtt_ms();
        self.last_probe_excess_ms = Some(rtt.saturating_sub(base));
    }

    /// Records an unbiased transport/datagram RTT sample (e.g. QUIC/KCP datagram
    /// probe bypassing video queues) to sharpen baseline RTT estimation.
    pub fn on_unbiased_rtt(&mut self, rtt_ms: u32) {
        let rtt = rtt_ms.max(1);
        if self.rtts.len() == Self::RTT_WINDOW {
            self.rtts.pop_front();
        }
        self.rtts.push_back(rtt);
    }

    /// Records one sent frame on the primary stream (`stream = 0`).
    pub fn on_send(&mut self, frame: u32, bytes: usize, now: Instant) {
        self.on_send_stream(0, frame, bytes, now);
    }

    /// Records one sent frame on `stream` so its delivery time and bytes count
    /// against the aggregate session budget.
    pub fn on_send_stream(&mut self, stream: u8, frame: u32, bytes: usize, now: Instant) {
        self.in_flight.push_back(InFlightFrame {
            stream,
            frame,
            bytes,
            sent_at: now,
            previous_path: false,
        });
        self.in_flight_bytes = self.in_flight_bytes.saturating_add(bytes);
    }

    /// Processes a cumulative acknowledgement on the primary stream (`stream = 0`).
    pub fn on_ack(&mut self, acked_frame: u32, now: Instant) {
        self.on_ack_stream(0, acked_frame, now);
    }

    /// Processes a cumulative acknowledgement through `acked_frame` on `stream`,
    /// updating frame delivery excess delay (against probe baseline RTT) and
    /// delivered payload goodput.
    /// Notes: never seeds baseline `rtts` from frame acknowledgements, because
    /// a late acknowledgement after a stall reflects queuing/reader delay
    /// rather than propagation RTT.
    pub fn on_ack_stream(&mut self, stream: u8, acked_frame: u32, now: Instant) {
        let mut acked_bytes = 0usize;
        let mut oldest_sent: Option<Instant> = None;
        let mut idx = 0usize;
        while idx < self.in_flight.len() {
            let item = &self.in_flight[idx];
            if item.stream == stream && (acked_frame.wrapping_sub(item.frame) as i32) >= 0 {
                let removed = self.in_flight.remove(idx).expect("checked");
                self.in_flight_bytes = self.in_flight_bytes.saturating_sub(removed.bytes);
                if !removed.previous_path {
                    acked_bytes = acked_bytes.saturating_add(removed.bytes);
                    oldest_sent.get_or_insert(removed.sent_at);
                }
            } else {
                idx += 1;
            }
        }
        if let Some(sent_at) = oldest_sent
            && self.last_cut.is_none_or(|cut| sent_at > cut)
            && let Some(base) = self.rtts.iter().copied().min()
        {
            let rtt = now.saturating_duration_since(sent_at).as_millis() as u32;
            self.last_frame_excess_ms = Some(rtt.saturating_sub(base));
        }
        if acked_bytes > 0 {
            self.ack_window.push_back((now, acked_bytes));
            while self
                .ack_window
                .front()
                .is_some_and(|(t, _)| now.saturating_duration_since(*t) > Self::GOODPUT_WINDOW)
            {
                self.ack_window.pop_front();
            }
            if let (Some(&(first_t, first_bytes)), Some(&(last_t, _))) =
                (self.ack_window.front(), self.ack_window.back())
            {
                let span = last_t.saturating_duration_since(first_t);
                // The first ACK starts the clock. Its bytes arrived before it.
                let total = self.ack_window.iter().map(|(_, b)| *b).sum::<usize>() - first_bytes;
                if span >= Self::MIN_GOODPUT_SPAN && total >= Self::MIN_GOODPUT_BYTES {
                    let sample_kbps = ((total as f64 * 8.0) / span.as_secs_f64() / 1000.0)
                        .round()
                        .clamp(Self::MIN_CAP_KBPS as f64, MAX_BITRATE_KBPS as f64)
                        as u32;
                    self.goodput_kbps = Some(match self.goodput_kbps {
                        Some(prev) => ((u64::from(prev) * 3 + u64::from(sample_kbps)) / 4) as u32,
                        None => sample_kbps,
                    });
                }
            }
        }
    }

    /// Excess age of the oldest frame measured on the current path. Without
    /// a baseline even a normal long round trip would look like congestion.
    fn flight_delay(&self, now: Instant) -> u32 {
        let base = self.min_rtt_ms();
        if base == 0 || self.in_flight.front().is_none_or(|f| f.previous_path) {
            return 0;
        }
        self.oldest_inflight_ms(now).saturating_sub(base)
    }

    /// Applies at most one reduction per batch of outstanding frames, shared
    /// by the fast and slow checks. Sparse desktop updates measure the offered
    /// load, so even a very low goodput sample can only trim one step.
    fn cut(&mut self, now: Instant, desired_kbps: u32) -> bool {
        self.clean_ticks = 0;
        if self.last_cut.is_some_and(|cut| {
            now.saturating_duration_since(cut) < Self::CUT_COOLDOWN
                || self.in_flight.front().is_some_and(|f| f.sent_at <= cut)
        }) {
            return false;
        }
        let current = self.apply_cap(desired_kbps);
        let target = self.goodput_kbps.unwrap_or(current).saturating_mul(9) / 10;
        let next = target
            .clamp(current * 3 / 4, current * 9 / 10)
            .max(Self::MIN_CAP_KBPS);
        if next >= current {
            return false;
        }
        self.last_cut = Some(now);
        self.last_frame_excess_ms = None;
        self.last_probe_excess_ms = None;
        self.cap_kbps = Some(next);
        true
    }

    /// Checks live queue growth every 80 ms. One large picture already stops
    /// capture through `room`. Only a backlog of distinct frames warrants a
    /// fast cut. Completed probe and frame samples belong to the slow tick.
    pub fn on_fast_tick(
        &mut self,
        now: Instant,
        desired_kbps: u32,
        writer_bytes: usize,
        writer_inflight_bytes: usize,
    ) -> bool {
        let age = self.flight_delay(now);
        self.queue_ms = age
            .max(self.last_probe_excess_ms.unwrap_or(0))
            .max(self.last_frame_excess_ms.unwrap_or(0));
        if self.in_flight.len() < 2 || age < 45 {
            self.fast_congested_ticks = 0;
            return false;
        }
        self.fast_congested_ticks = self.fast_congested_ticks.saturating_add(1);
        let backed_up = writer_bytes.saturating_add(writer_inflight_bytes)
            > (self.byte_budget(desired_kbps) / 2).max(24 << 10);
        (age >= 85 || backed_up || self.fast_congested_ticks >= 2) && self.cut(now, desired_kbps)
    }

    /// Consumes each probe and frame delay once. Two busy seconds with late
    /// delivery confirm congestion, and clean round trips release the cap
    /// even when the desktop has come to rest.
    pub fn on_tick(
        &mut self,
        now: Instant,
        desired_kbps: u32,
        sent_frames: usize,
        writer_bytes: usize,
    ) {
        let probe = self.last_probe_excess_ms.take();
        let frame = self.last_frame_excess_ms.take();
        self.queue_ms = self
            .flight_delay(now)
            .max(frame.unwrap_or(0))
            .max(probe.unwrap_or(0));
        // A path delivering fewer than three pictures a second may be
        // saturated by one large frame at a time. Count a fresh, severely
        // delayed ACK even there. A pending frame alone is not a new sample.
        if self.queue_ms >= 45 && (sent_frames >= 3 || frame.is_some_and(|ms| ms >= 250)) {
            self.clean_ticks = 0;
            self.congested_ticks = self.congested_ticks.saturating_add(1);
            if self.congested_ticks >= 2 {
                self.cut(now, desired_kbps);
            }
        } else if self.queue_ms < 35
            && writer_bytes < (32 << 10)
            // A sparse stream may send the next frame just before every tick.
            // Its previous ACK still proves delivery, even at zero excess RTT.
            && (sent_frames >= 3 || frame.is_some() || (probe.is_some() && self.in_flight.is_empty()))
        {
            self.congested_ticks = 0;
            self.fast_congested_ticks = 0;
            self.clean_ticks = self.clean_ticks.saturating_add(1);
            if let Some(cap) = self.cap_kbps
                && self.clean_ticks >= 2
            {
                let grown = cap + (cap / 4).max(200);
                self.cap_kbps = (grown < desired_kbps).then_some(grown);
            }
        } else {
            self.congested_ticks = 0;
            self.clean_ticks = 0;
        }
    }

    /// Effective bitrate after applying any active congestion cap.
    pub fn apply_cap(&self, desired_kbps: u32) -> u32 {
        match self.cap_kbps {
            Some(cap) => desired_kbps
                .min(cap)
                .max(Self::MIN_CAP_KBPS.min(desired_kbps)),
            None => desired_kbps,
        }
    }

    /// Protects bits per picture at the selected resolution. Faster favours
    /// motion and Custom keeps the viewer's own rate/quality combination.
    pub fn fps_cap(&self, requested: u32, stream: Option<&VideoStart>, preset: Preset) -> u32 {
        let (Some(cap), Some(start)) = (self.cap_kbps, stream) else {
            return requested;
        };
        let ratio = match preset {
            Preset::Faster | Preset::Custom => return requested,
            Preset::Balanced => BALANCED,
            Preset::Sharper => 1.5,
        };
        let normal = bitrate_kbps(
            start.width,
            start.height,
            ratio,
            &start.codec,
            start.hardware,
        );
        if cap >= normal || normal == 0 {
            return requested;
        }
        requested.min((cap * FPS / normal).max(5))
    }

    /// TCP writer pacing during congestion. Encoder output is application
    /// limited on still screens and must never throttle the next large update.
    pub fn pacing_kbps(&self, target_kbps: u32) -> u32 {
        if self.cap_kbps.is_none() || self.min_rtt_ms() == 0 {
            return 0;
        }
        self.apply_cap(target_kbps) * 5 / 4
    }

    /// In-flight byte budget sized to ~2× BDP when uncongested (or 1× BDP while
    /// draining congestion), bounded to `[20 KiB, 4 MiB]` congested /
    /// `[32 KiB, 4 MiB]` uncongested so 1 Mbit/s links never accumulate 500+ ms
    /// of pre-queued frames while empty pipes still admit a keyframe.
    fn byte_budget(&self, kbps: u32) -> usize {
        let rate = self.apply_cap(kbps).max(Self::MIN_CAP_KBPS);
        let rtt = self.min_rtt_ms().max(15);
        let bdp = (u64::from(rate) * 1000 / 8) * u64::from(rtt) / 1000;
        let draining =
            self.congested_ticks > 0 || self.fast_congested_ticks > 0 || self.cap_kbps.is_some();
        let (mult, floor) = if draining {
            (1, 20 << 10)
        } else {
            (2, 32 << 10)
        };
        (bdp.saturating_mul(mult) as usize).clamp(floor, 4 << 20)
    }

    /// Computes how many frames the capture thread may produce right now,
    /// combining the effective-FPS frame window with byte and queue-age limits.
    /// Notes: always grants room when nothing is in flight or queued so a
    /// single large key frame never deadlocks the stream.
    pub fn room(
        &self,
        effective_fps: u32,
        target_kbps: u32,
        writer_bytes: usize,
        now: Instant,
    ) -> u32 {
        let frame_win = window(effective_fps, self.min_rtt_ms());
        if self.in_flight.is_empty() && writer_bytes == 0 {
            return frame_win.max(1);
        }
        // Before the first delay probe returns, keep the initial IN_FLIGHT
        // frame window bounded only by a writer backlog guard so an unmeasured
        // link (or a peer that does not echo probes) is never prematurely
        // choked below IN_FLIGHT.
        if self.rtts.is_empty() {
            if writer_bytes >= (256 << 10) {
                return 0;
            }
            return frame_win.saturating_sub(self.in_flight.len() as u32);
        }
        let budget = self.byte_budget(if target_kbps == 0 {
            BITRATE / 1000
        } else {
            target_kbps
        });
        let writer_cap = (budget / 2).max(20 << 10);
        let oldest_age = self.oldest_inflight_ms(now);
        let max_age = self
            .min_rtt_ms()
            .saturating_mul(2)
            .saturating_add(65)
            .clamp(120, 500);
        if self.in_flight_bytes >= budget || writer_bytes >= writer_cap || oldest_age >= max_age {
            return 0;
        }
        frame_win.saturating_sub(self.in_flight.len() as u32)
    }
}

/// The viewer's quality policy, independent of the adaptive bitrate ratio.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum Preset {
    Faster,
    #[default]
    Balanced,
    Sharper,
    Custom,
}

/// Resolves Auto for the selected preset and tracks Faster's temporary
/// resolution ceiling. Explicit sizes always take precedence.
#[derive(Default)]
pub struct AutoResolution {
    pub preset: Preset,
    cap_short: Option<u32>,
    /// Actual size before the first reduction. The desktop can be smaller
    /// than the largest tier, or capped by the software encoder.
    original_short: u32,
    low_secs: u8,
    high_secs: u8,
}

impl AutoResolution {
    /// Ordered short-side tiers for automatic downscale / restore.
    const TIERS: [u32; 4] = [2160, 1440, 1080, 720];
    /// Consecutive seconds of sustained low bitrate before stepping down.
    const DOWN_SECS: u8 = 8;
    /// Consecutive clean uncongested seconds before stepping back up.
    const UP_SECS: u8 = 20;

    /// Resolves the size to open, including full-size software encoding for
    /// Balanced and Sharper. The wire still reports the viewer's choice.
    pub fn effective(&self, requested: Size) -> Size {
        if requested != Size::Auto {
            return requested;
        }
        match self.preset {
            Preset::Balanced | Preset::Sharper => Size::Native,
            Preset::Custom => Size::Auto,
            Preset::Faster => self.cap_short.map_or(Size::Auto, Size::Max),
        }
    }

    /// Discards the previous tier when changing preset or display settings.
    pub fn reset(&mut self, preset: Preset) {
        *self = Self {
            preset,
            ..Self::default()
        };
    }

    /// Evaluates one active streaming second and returns `true` when the
    /// enforced automatic ceiling changed (caller should reopen capture).
    pub fn on_second(
        &mut self,
        requested: Size,
        current_short: u32,
        effective_kbps: u32,
        congested: bool,
        sent_frames: usize,
    ) -> bool {
        if self.preset != Preset::Faster
            || requested != Size::Auto
            || sent_frames == 0
            || current_short == 0
        {
            self.low_secs = 0;
            self.high_secs = 0;
            return false;
        }
        let down_kbps = match current_short {
            1600.. => 2_400,
            1200..1600 => 1_300,
            800..1200 => 650,
            _ => 0,
        };
        if down_kbps > 0 && congested && effective_kbps < down_kbps {
            self.high_secs = 0;
            self.low_secs = self.low_secs.saturating_add(1);
            if self.low_secs >= Self::DOWN_SECS {
                self.low_secs = 0;
                if let Some(&next) = Self::TIERS.iter().find(|&&t| t < current_short) {
                    if self.cap_short.is_none() {
                        self.original_short = current_short;
                    }
                    self.cap_short = Some(next);
                    return true;
                }
            }
            return false;
        }
        self.low_secs = 0;

        if let Some(capped) = self.cap_short {
            // The smaller picture's own target may never reach the bitrate
            // of the larger tier, even on a perfectly clear path.
            if !congested {
                self.high_secs = self.high_secs.saturating_add(1);
                if self.high_secs >= Self::UP_SECS {
                    self.high_secs = 0;
                    let higher = Self::TIERS.iter().rev().find(|&&t| t > capped).copied();
                    self.cap_short = higher.filter(|&h| h < self.original_short);
                    return true;
                }
            } else {
                self.high_secs = 0;
            }
        }
        false
    }
}

/// What a stream opens with: the session's frame rate and QoS ratio, so
/// that the encoder starts at the bitrate the session keeps (not at a
/// guess it drops from a second later, a sharp first picture and blurred
/// ones after), and the size the controller chose.
#[derive(Clone, Copy, Debug, Serialize, Deserialize)]
pub struct Want {
    pub fps: u32,
    pub ratio: f32,
    #[serde(default)]
    pub size: Size,
}

impl Default for Want {
    fn default() -> Self {
        Want {
            fps: FPS,
            ratio: BALANCED,
            size: Size::Auto,
        }
    }
}
/// How many frames the host sends ahead of the controller's
/// acknowledgements: enough for the frame-rate cap over a relay's round
/// trip, few enough that a slow path delays the picture by a few frames,
/// not seconds. The helper's channel from its agent holds as many.
pub const IN_FLIGHT: u32 = 3;
/// The most frames the host sends ahead on a long round trip (`window`),
/// sized for up to 240 fps over WAN RTTs without stalling.
pub const MAX_IN_FLIGHT: u32 = 48;

/// How many frames the host may send ahead of the acknowledgements: enough
/// for `fps` over the path's round trip `rtt_ms` (its lowest of late, so
/// that frames waiting in the path do not widen the window that made them
/// wait), plus one, between IN_FLIGHT and MAX_IN_FLIGHT. Three frames a
/// round trip held a 230 ms path at 13 fps whatever its bandwidth.
pub fn window(fps: u32, rtt_ms: u32) -> u32 {
    (fps.saturating_mul(rtt_ms).saturating_mul(5) / 4)
        .div_ceil(1000)
        .saturating_add(1)
        .clamp(IN_FLIGHT, MAX_IN_FLIGHT)
}
/// Times a still screen's last picture goes into the encoder again to
/// bring out a frame it still held (RustDesk re-encodes up to 10).
const DRAIN: u32 = 3;

/// One encoded frame.
pub struct Encoded {
    /// media::KEY_FRAME when it decodes on its own.
    pub flags: u8,
    /// Presentation time in µs.
    pub pts: u64,
    pub data: Vec<u8>,
    /// From taking the captured picture to its encoded frame (conversion
    /// and encoding), in µs: what the host adds to the delay.
    pub took_us: u32,
}

/// Whether captures show Kyokai's own windows: the host user turned "Hide
/// Kyokai from capture" off. Hidden until the GUI says otherwise. macOS's
/// capture filter follows it (live); on Windows the GUI keeps its windows
/// out by display affinity.
static SHOW_KYOKAI: AtomicBool = AtomicBool::new(false);

/// Whether captures show Kyokai's own windows (SHOW_KYOKAI).
pub fn show_kyokai() -> bool {
    SHOW_KYOKAI.load(Ordering::Relaxed)
}

/// Sets whether captures show Kyokai's own windows; running streams follow.
pub fn set_show_kyokai(show: bool) {
    SHOW_KYOKAI.store(show, Ordering::Relaxed);
}

/// A way the host may send its video: a codec name and full colour.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize)]
pub struct Choice {
    pub codec: &'static str,
    pub i444: bool,
}

impl Choice {
    /// The choice a codec name stands for, None for a codec this build
    /// does not know.
    pub fn parse(codec: &str, i444: bool) -> Option<Choice> {
        #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
        if codec == crate::kvm::RAW {
            return Some(Choice {
                codec: crate::kvm::RAW,
                i444: false,
            });
        }
        #[cfg(target_os = "android")]
        if codec == "mjpeg" {
            return Some(Choice {
                codec: "mjpeg",
                i444: false,
            });
        }
        ORDER
            .into_iter()
            .find(|c| *c == codec)
            .map(|codec| Choice { codec, i444 })
    }
}

/// The codecs a host tries, best first: the system's (Media Foundation on
/// Windows, VideoToolbox on macOS, VA-API on Linux) before the
/// software ones; H.264 first
/// unless `choose` is told the host has a free hardware HEVC encoder.
#[cfg(windows)]
const ORDER: [&str; 6] = ["h264", "hevc", "vp9", "vp9-sw", "av1", "vp8"];
#[cfg(target_os = "macos")]
const ORDER: [&str; 5] = ["h264", "hevc", "vp9-sw", "av1", "vp8"];
#[cfg(not(any(windows, target_os = "macos")))]
const ORDER: [&str; 5] = ["h264", "hevc", "vp9-sw", "av1", "vp8"];

/// The ways a host tries to send, best first, from what the controller
/// decodes (`decode`) and decodes in full colour (`i444`).
/// Inputs: `full_colour` is the viewer's wish; full colour is chosen only
/// when the viewer wants it and both sides do it for the codec.
/// Returns: the candidates; the host opens the first whose encoder works.
/// `hevc_first` puts HEVC before H.264 (the host has a free hardware HEVC
/// encoder: better pictures for the bits).
/// Notes: a controller that names no codecs (older builds wait for none)
/// gets H.264 on Windows.
pub fn choose(
    decode: &[String],
    i444: &[String],
    full_colour: bool,
    hevc_first: bool,
) -> Vec<Choice> {
    let has = |list: &[String], c: &str| list.iter().any(|d| d == c);
    let mut out = Vec::new();
    if full_colour {
        for c in ORDER {
            if has(i444, c)
                && has(decode, c)
                && crate::soft::Codec::from_name(c).is_some_and(|s| s.full_colour())
            {
                out.push(Choice {
                    codec: c,
                    i444: true,
                });
            }
        }
    }
    let plain = out.len();
    out.extend(
        ORDER
            .into_iter()
            .filter(|c| has(decode, c))
            .map(|codec| Choice { codec, i444: false }),
    );
    if hevc_first && let Some(i) = out[plain..].iter().position(|c| c.codec == "hevc") {
        out[plain..=plain + i].rotate_right(1);
    }
    if decode.is_empty() && cfg!(windows) {
        out.push(Choice {
            codec: "h264",
            i444: false,
        });
    }
    out
}

/// The codecs this host encodes, by name: the system's (the encoders Media
/// Foundation has registered, VideoToolbox's, VA-API's H.264 and HEVC where
/// the GPU has them) and the software ones.
pub fn encodable() -> Vec<&'static str> {
    #[cfg(windows)]
    let mut list: Vec<&'static str> = crate::mf::encodable().iter().map(|c| c.name()).collect();
    #[cfg(target_os = "macos")]
    let mut list: Vec<&'static str> = crate::vt::encodable().iter().map(|c| c.name()).collect();
    #[cfg(target_os = "linux")]
    let mut list = crate::va::encodable();
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let mut list = Vec::new();
    list.extend(crate::soft::Codec::ALL.iter().map(|c| c.name()));
    list
}

/// The codecs a viewer may choose from: what this host encodes
/// (`encodes`) that the controller decodes (`decode`), in the host's
/// order.
pub fn offer(decode: &[String], encodes: &[&str]) -> Vec<&'static str> {
    ORDER
        .into_iter()
        .filter(|c| encodes.contains(c) && decode.iter().any(|d| d == c))
        .collect()
}

/// Puts the choices of the viewer's `codec` first (its full-colour one
/// before its plain one) and keeps the others after them in their order;
/// None (Auto) keeps the order as it is.
pub fn prefer(mut choices: Vec<Choice>, codec: Option<&str>) -> Vec<Choice> {
    if let Some(codec) = codec {
        // A stable sort: the chosen codec's entries move up, nothing else moves.
        choices.sort_by_key(|c| c.codec != codec);
    }
    choices
}

/// Whether this host has a free hardware HEVC encoder (`choose`'s
/// `hevc_first`).
pub fn hevc_hardware() -> bool {
    #[cfg(windows)]
    {
        crate::mf::hardware_free(crate::mf::Codec::Hevc)
    }
    #[cfg(target_os = "macos")]
    {
        crate::vt::hevc_hardware()
    }
    #[cfg(target_os = "linux")]
    {
        crate::va::hevc::available()
    }
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    {
        false
    }
}

/// The codecs this controller decodes, by name, and those it decodes in
/// full colour: the system's (Media Foundation, checked once; VideoToolbox;
/// the system's FFmpeg on Linux) and the software ones (always).
/// Inputs: `system` false leaves the system's decoders out: with the
/// viewer's hardware codec off, the stream comes in a software codec.
#[cfg(not(target_os = "android"))]
pub fn decodable(system: bool) -> (Vec<String>, Vec<String>) {
    #[cfg(windows)]
    let mut decode: Vec<String> = crate::mf::decodable()
        .iter()
        .map(|c| c.name().to_string())
        .collect();
    #[cfg(target_os = "macos")]
    let mut decode: Vec<String> = crate::vt::decodable()
        .iter()
        .map(|c| c.name().to_string())
        .collect();
    #[cfg(target_os = "linux")]
    let mut decode: Vec<String> = crate::ff::decodable()
        .into_iter()
        .map(String::from)
        .collect();
    #[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
    let mut decode = Vec::new();
    if !system {
        decode.clear();
    }
    let soft = crate::soft::Codec::ALL;
    decode.extend(soft.iter().map(|c| c.name().to_string()));
    // A NanoKVM's own pictures (Raw), which only a NanoKVM host offers.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    decode.push(crate::kvm::RAW.to_string());
    let i444 = soft
        .iter()
        .filter(|c| c.full_colour())
        .map(|c| c.name().to_string())
        .collect();
    (decode, i444)
}

/// `decodable` on Android: the codecs the app decodes through MediaCodec
/// (`crate::android`), and `mjpeg` (decoded in Go for a NanoKVM's Raw
/// stream), none in full colour; the core has no software codecs there, and
/// the app names what MediaCodec has whatever `system`.
#[cfg(target_os = "android")]
pub fn decodable(_system: bool) -> (Vec<String>, Vec<String>) {
    let mut decode = crate::android::decoders();
    if !decode.iter().any(|c| c == "mjpeg") {
        decode.push("mjpeg".into());
    }
    (decode, Vec::new())
}

/// A display of the host: its place on the virtual desktop, in pixels.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Display {
    pub x: i32,
    pub y: i32,
    pub width: u32,
    pub height: u32,
    pub primary: bool,
}

/// The host's displays: the primary first, the others left to right (empty
/// where it cannot capture).
pub fn displays() -> Vec<Display> {
    if let Some(link) = crate::agent::link() {
        return link.displays();
    }
    #[cfg(windows)]
    {
        screen::displays()
    }
    #[cfg(target_os = "macos")]
    {
        crate::mac::displays()
    }
    #[cfg(target_os = "linux")]
    {
        crate::linux::displays()
    }
    #[cfg(target_os = "android")]
    Vec::new()
}

/// Puts displays in the order the viewer numbers them: the primary first,
/// the others left to right, then top to bottom.
pub fn order(list: &mut [Display]) {
    list.sort_by_key(|d| (!d.primary, d.x, d.y));
}

/// The host's video: its screen in the best codec it can send, else the
/// test pattern. Dropping it stops the producer; the next source waits for
/// it to let go of its display and encoder (`wait_stopped`).
pub struct Source {
    pub start: VideoStart,
    /// The display shown, None for the test pattern.
    pub display: Option<Display>,
    pub frames: mpsc::Receiver<Encoded>,
    key: Arc<AtomicBool>,
    stop: Arc<AtomicBool>,
    targets: Arc<Targets>,
    /// The capture thread, which ends with the display and the encoder let
    /// go.
    done: Option<std::thread::JoinHandle<()>>,
    /// A stream of the helper's agent, closed as the source drops.
    _agent: Option<crate::agent::AgentVideo>,
    /// Why this is the placeholder (the test pattern) and not the screen;
    /// None for the screen.
    pub why: Option<String>,
}

/// Why a host sends its placeholder, as the viewer is told
/// (`VideoStart::placeholder`).
const PLACEHOLDERS: [&str; 8] = [
    "asleep",
    "no-display",
    "agent",
    "no-encoder",
    "retrying",
    "no-codec",
    "cannot-capture",
    "nanokvm",
];

/// Capture threads of dropped sources that may still hold their display
/// and encoder: a new source waits for them first, STOP_WAIT at most, so
/// that it gets the hardware encoder back (one per process, `mf.rs`).
static STOPPING: Mutex<Vec<std::thread::JoinHandle<()>>> = Mutex::new(Vec::new());
/// Longest a new source waits for the capture threads still stopping.
const STOP_WAIT: Duration = Duration::from_secs(1);

/// Waits until the capture threads of dropped sources have ended (STOP_WAIT
/// at most; a thread that takes longer is left be).
fn wait_stopped() {
    let pending = std::mem::take(&mut *STOPPING.lock().unwrap_or_else(|e| e.into_inner()));
    let until = Instant::now() + STOP_WAIT;
    while pending.iter().any(|t| !t.is_finished()) && Instant::now() < until {
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// What QoS asks of the producer, read on every frame.
pub struct Targets {
    pub fps: AtomicU32,
    /// Bits per second.
    pub bitrate: AtomicU32,
    /// Frames the session may send now (`IN_FLIGHT` less those the
    /// controller has not acknowledged): the capture takes a picture only
    /// while there is room, so the picture that goes out is the newest one,
    /// not one that waited a round trip for the acknowledgements. Set
    /// through `set_room`, which wakes a capture waiting for room.
    pub room: AtomicU32,
    /// Whether the path is currently congested (defers optional post-motion
    /// sharpen P-frames until the queue drains).
    pub congested: AtomicBool,
    /// Wakes the capture thread waiting in `wait_room` (with `room_lock`,
    /// so that no change of room is missed between its look and its wait).
    room_set: std::sync::Condvar,
    room_lock: Mutex<()>,
}

impl Default for Targets {
    fn default() -> Self {
        Targets {
            fps: AtomicU32::new(FPS),
            bitrate: AtomicU32::new(BITRATE),
            room: AtomicU32::new(IN_FLIGHT),
            congested: AtomicBool::new(false),
            room_set: std::sync::Condvar::new(),
            room_lock: Mutex::new(()),
        }
    }
}

impl Targets {
    /// Sets how many frames the session may send now, waking the capture.
    pub fn set_room(&self, room: u32) {
        self.room.store(room.min(MAX_IN_FLIGHT), Ordering::Relaxed);
        self.wake();
    }

    /// Wakes the capture thread waiting in `wait_room` or `nap` (room
    /// changed, a frame was taken, or the stream stops).
    pub fn wake(&self) {
        let _held = self.room_lock.lock().unwrap_or_else(|e| e.into_inner());
        self.room_set.notify_all();
    }

    /// Waits until the session has room for a frame, or `timeout` passed.
    /// Returns: whether there is room now.
    pub fn wait_room(&self, timeout: Duration) -> bool {
        let held = self.room_lock.lock().unwrap_or_else(|e| e.into_inner());
        drop(
            self.room_set
                .wait_timeout_while(held, timeout, |_| self.room.load(Ordering::Relaxed) == 0)
                .unwrap_or_else(|e| e.into_inner()),
        );
        self.room.load(Ordering::Relaxed) > 0
    }

    /// Waits until `wake` is called or `timeout` passed.
    pub fn nap(&self, timeout: Duration) {
        let held = self.room_lock.lock().unwrap_or_else(|e| e.into_inner());
        drop(
            self.room_set
                .wait_timeout(held, timeout)
                .unwrap_or_else(|e| e.into_inner()),
        );
    }
}

impl Source {
    /// Starts the best source this host has: `display` (the primary when
    /// None) in the first of `choices` whose encoder opens, or else the
    /// placeholder (the test pattern), saying why (`Source::why`): the
    /// helper's agent is not there or refused, there is no display (or it
    /// sleeps), no encoder opened, or this computer cannot capture at all.
    /// Notes: waits first for the capture threads of dropped sources
    /// (`wait_stopped`), and opening a capture can take a second: call it
    /// off the async runtime. `want` is the session's frame rate, QoS
    /// ratio and the controller's size (`Want`).
    pub fn open(display: Option<Display>, choices: &[Choice], want: Want) -> Source {
        wait_stopped();
        let key = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let targets = Arc::new(Targets::default());
        targets
            .fps
            .store(want.fps.clamp(1, MAX_FPS), Ordering::Relaxed);
        // One frame waits for the session at most: the capture loop takes a
        // picture only once the session has room for it (`Targets::room`).
        // Frames from the helper's agent arrive as it captures, a little
        // behind the room the session reports: they get the whole window.
        // Bound the helper agent's frame channel tightly (4 frames instead of 48)
        // so stale frames never pile up ahead of a sudden narrow-link bottleneck;
        // room updates reach the agent immediately via `Targets::wake()`.
        const AGENT_IN_FLIGHT: usize = 4;
        let link = crate::agent::link();
        let (tx, frames) = mpsc::channel(if link.is_some() { AGENT_IN_FLIGHT } else { 1 });
        if let Some(link) = link {
            let opened = link.open_video(
                display,
                choices,
                want,
                tx,
                key.clone(),
                targets.clone(),
                stop.clone(),
            );
            return match opened {
                Ok((start, shown, agent)) => Source {
                    start,
                    display: shown,
                    frames,
                    key,
                    stop,
                    targets,
                    done: None,
                    _agent: Some(agent),
                    why: None,
                },
                // The agent says why as `code: reason` (`Source::pattern`);
                // a link that failed only says why.
                Err(e) => match e.split_once(": ") {
                    Some((code, why)) if PLACEHOLDERS.contains(&code) => Source::pattern(code, why),
                    _ => Source::pattern("agent", &format!("the session agent: {e}")),
                },
            };
        }
        #[cfg(windows)]
        type Platform = screen::Dxgi;
        #[cfg(target_os = "macos")]
        type Platform = crate::mac::Capture;
        #[cfg(target_os = "linux")]
        type Platform = crate::linux::Capture;
        // A service or an SSH login has no display at all.
        #[cfg(target_os = "linux")]
        if crate::linux::session() == crate::linux::Session::None {
            let _ = (display, choices, tx, frames);
            return Source::pattern("cannot-capture", "this session's screen cannot be captured");
        }
        // An Android device is only a controller (Kyokai-Mobile).
        #[cfg(target_os = "android")]
        {
            let _ = (display, choices, tx, frames, want);
            Source::pattern("cannot-capture", "an Android device is only a controller")
        }
        #[cfg(not(target_os = "android"))]
        return {
            // A sleeping display is missing from macOS's active displays:
            // it is woken and looked for again.
            let mut found = display.or_else(|| displays().first().copied());
            if found.is_none() && capture::display_on(&stop) {
                found = display.or_else(|| displays().first().copied());
            }
            let Some(d) = found else {
                return if crate::power::display_off() {
                    Source::pattern("asleep", "the display is asleep")
                } else {
                    Source::pattern("no-display", "no display")
                };
            };
            if choices.is_empty() {
                return Source::pattern(
                    "no-codec",
                    "no codec this host sends is one the controller decodes",
                );
            }
            let mut why = String::new();
            for &c in choices {
                match capture::start::<Platform>(
                    tx.clone(),
                    key.clone(),
                    stop.clone(),
                    targets.clone(),
                    d,
                    c,
                    want,
                ) {
                    Ok((start, done)) => {
                        return Source {
                            start,
                            display: Some(d),
                            frames,
                            key,
                            stop,
                            targets,
                            done: Some(done),
                            _agent: None,
                            why: None,
                        };
                    }
                    Err(e) => why = e,
                }
            }
            Source::pattern("no-encoder", &why)
        };
    }

    /// The placeholder alone, the test pattern: for a host that cannot
    /// capture (yet). `code` tells the viewer why in the stream
    /// description (`asleep`, `no-display`, `agent`, `no-encoder`,
    /// `retrying`, `no-codec`, `cannot-capture`); `why` is the reason in
    /// full, for the host's log.
    pub fn pattern(code: &str, why: &str) -> Source {
        let stop = Arc::new(AtomicBool::new(false));
        let (tx, frames) = mpsc::channel(1);
        let mut start = test_pattern(tx, stop.clone());
        start.placeholder = Some(code.into());
        Source {
            start,
            display: None,
            frames,
            key: Arc::new(AtomicBool::new(true)),
            stop,
            targets: Arc::new(Targets::default()),
            done: None,
            _agent: None,
            why: Some(why.into()),
        }
    }

    /// Starts the NanoKVM USB's capture card `video` in the first of
    /// `choices` that opens (Raw, `crate::kvm::RAW`, among them), or else
    /// the placeholder, `nanokvm`, saying why.
    /// Notes: waits first for the capture threads of dropped sources;
    /// opening the card can take a second: call it off the async runtime.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    pub fn kvm(video: &str, choices: &[Choice]) -> Source {
        wait_stopped();
        let key = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let targets = Arc::new(Targets::default());
        let (tx, frames) = mpsc::channel(1);
        let mut why = String::from("no codec this host sends is one the controller decodes");
        for &c in choices {
            match crate::kvm::start(
                video.to_owned(),
                c,
                tx.clone(),
                key.clone(),
                stop.clone(),
                targets.clone(),
            ) {
                Ok((start, done)) => {
                    return Source {
                        start,
                        display: None,
                        frames,
                        key,
                        stop,
                        targets,
                        done: Some(done),
                        _agent: None,
                        why: None,
                    };
                }
                Err(e) => why = e,
            }
        }
        Source::pattern("nanokvm", &why)
    }

    /// Sets the frame rate and bitrate QoS chose (the test pattern keeps its
    /// own), waking any agent target forwarder immediately.
    pub fn set_targets(&self, fps: u32, bitrate: u32) {
        self.targets
            .fps
            .store(fps.clamp(1, MAX_FPS), Ordering::Relaxed);
        self.targets.bitrate.store(
            bitrate.clamp(100_000, MAX_BITRATE_KBPS * 1000),
            Ordering::Relaxed,
        );
        self.targets.wake();
    }

    /// Sets how many frames the session may send now (`Targets::room`).
    pub fn set_room(&self, room: u32) {
        self.targets.set_room(room);
    }

    /// Sets whether the transport path is currently congested (suppresses
    /// optional post-motion sharpen P-frames while draining queues).
    pub fn set_congested(&self, congested: bool) {
        self.targets.congested.store(congested, Ordering::Relaxed);
    }

    /// Asks for a key frame next (a viewer opened or lost a frame), waking any
    /// agent forwarder immediately.
    pub fn key_frame(&self) {
        self.key.store(true, Ordering::Relaxed);
        self.targets.wake();
    }
}

impl Drop for Source {
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        self.targets.wake();
        if let Some(done) = self.done.take() {
            STOPPING
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .push(done);
        }
    }
}

/// The 320×180 raw-RGBA test pattern, for hosts that cannot capture.
fn test_pattern(tx: mpsc::Sender<Encoded>, stop: Arc<AtomicBool>) -> VideoStart {
    let mut pattern = media::TestPattern::new();
    let start = pattern.start();
    std::thread::spawn(move || {
        let t0 = Instant::now();
        while !stop.load(Ordering::Relaxed) {
            std::thread::sleep(Duration::from_secs(1) / media::TestPattern::FPS);
            let frame = Encoded {
                flags: media::KEY_FRAME,
                pts: t0.elapsed().as_micros() as u64,
                data: pattern.next_frame(),
                took_us: 0,
            };
            // The newest frame wins: a full channel drops this one.
            if let Err(mpsc::error::TrySendError::Closed(_)) = tx.try_send(frame) {
                break;
            }
        }
    });
    start
}

/// What one capture attempt gave.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
#[derive(Debug, PartialEq)]
pub(crate) enum Got {
    Picture,
    Nothing,
    /// The display was lost: a mode change, the lock screen or a UAC
    /// prompt took the desktop, or the display went away.
    Lost,
}

/// Receives a captured picture: top-down BGRA, width, height, bytes per row.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub(crate) type Take<'a> = dyn FnMut(&[u8], usize, usize, usize) + 'a;

/// A display capturer the encode loop reads: DXGI (or GDI) on Windows,
/// ScreenCaptureKit on macOS.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub(crate) trait Grab: Sized {
    /// Opens a display.
    /// Inputs: `short`, the ceiling on the stream's shorter side
    /// (`fit_short`): a capturer that scales (desktop duplication,
    /// ScreenCaptureKit) gives its pictures that size, others the display's,
    /// which the encode loop scales.
    /// Returns: the capturer and its pictures' size in pixels.
    fn open(display: Display, short: u32) -> Result<(Self, u32, u32), String>;

    /// Waits up to `timeout` for a picture newer than the last one and hands
    /// it to `take` (top-down BGRA, width, height, bytes per row).
    fn frame(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got;

    /// When the last picture handed over was taken, if the capturer knows
    /// better than `take` being called (before a copy of its own).
    fn taken(&self) -> Option<Instant> {
        None
    }
}

#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
pub(crate) mod capture {
    //! The capture-and-encode loop shared by the platforms, on one thread
    //! (DXGI and Media Foundation are tied to the thread that made them).
    use super::*;

    /// How long the capture thread waits before opening the display again
    /// after it was lost.
    const REOPEN_AFTER: Duration = Duration::from_millis(500);
    /// Longest the capture thread waits for room (`Targets::wait_room`,
    /// woken as soon as the session sets it) before it looks at its stop
    /// flag and the display again.
    const ROOM_WAIT: Duration = Duration::from_millis(50);
    /// Longest the capture thread waits for the session to take the frame
    /// waiting in its channel (woken when the session sets its room).
    const FULL_WAIT: Duration = Duration::from_millis(5);
    /// How often the capture thread looks whether the display is off.
    const OFF_CHECK: Duration = Duration::from_millis(250);
    /// Longest the capture thread waits for a picture before it looks at
    /// its stop flag again.
    const FRAME_WAIT: Duration = Duration::from_millis(100);
    /// How often a sleeping capture thread looks at its stop flag.
    const STOP_POLL: Duration = Duration::from_millis(20);
    /// How often a key frame that has not come out is asked of the encoder
    /// again.
    const KEY_FORCE_AGAIN: Duration = Duration::from_millis(500);
    /// How often a capture compares the input desktop with
    /// its own (the agent's, in the helper modes).
    const DESK_CHECK: Duration = Duration::from_millis(500);
    /// How long an encoder may take pictures and give nothing before it
    /// counts as failed (an asynchronous one answers within two frames).
    const ENCODER_SILENT: Duration = Duration::from_secs(2);
    /// How long a stream waits for a display it woke before it opens its
    /// encoder.
    const WAKE_WAIT: Duration = Duration::from_secs(2);
    /// How long after motion stops before sending one non-key P-frame to
    /// sharpen residual text/UI edges when the send queue has room.
    const SETTLE_AFTER: Duration = Duration::from_millis(250);
    /// Minimum recent motion frames required before a still-screen settle
    /// refresh triggers (keeps quiet single-pixel blinks silent).
    const SETTLE_MIN_MOTION: u32 = 3;

    /// Whether the display is on, after waking it and giving it WAKE_WAIT
    /// when the system reports it off.
    /// Notes: a stream takes the GPU's encoder only while this holds. A
    /// GPU's encoder may give no output
    /// then, and keep giving none once the display is back (Qualcomm's, on
    /// the ARM64 test computer: no key frame of 20 asked for came while the
    /// display was off, all 20 within 55 ms once it was on; an encoder opened
    /// in the dark stayed silent after the display came on). The display is
    /// woken first and given WAKE_WAIT.
    pub(super) fn display_on(stop: &AtomicBool) -> bool {
        if !crate::power::display_off() {
            return true;
        }
        crate::power::wake_display();
        let until = Instant::now() + WAKE_WAIT;
        while Instant::now() < until && !stop.load(Ordering::Relaxed) {
            std::thread::sleep(STOP_POLL);
            if !crate::power::display_off() {
                return true;
            }
        }
        false
    }

    /// Sleeps `d`, or less once `stop` is set: a dropped source's thread
    /// ends within STOP_POLL, so the next source gets its encoder soon.
    fn nap(d: Duration, stop: &AtomicBool) {
        let until = Instant::now() + d;
        loop {
            let left = until.saturating_duration_since(Instant::now());
            if left.is_zero() || stop.load(Ordering::Relaxed) {
                return;
            }
            std::thread::sleep(left.min(STOP_POLL));
        }
    }

    /// The stream's encoder with the picture it encodes next.
    pub(crate) enum Encoder {
        /// Media Foundation, fed NV12 in samples of its own.
        #[cfg(windows)]
        Mf(crate::mf::Encoder),
        /// libvpx or libaom, fed planar YUV (boxed: it is far larger than
        /// the system encoders' handles).
        Soft(Box<crate::soft::Encoder>),
        /// VideoToolbox, fed NV12 in buffers of its own.
        #[cfg(target_os = "macos")]
        Vt(crate::vt::Encoder),
        /// VA-API's H.264 or HEVC, fed NV12 in surfaces of the driver's
        /// (boxed, as `Soft`).
        #[cfg(target_os = "linux")]
        Va(Box<crate::va::Encoder>),
        /// For the tests: an encoder that takes pictures and gives nothing
        /// while `silent` (as a GPU's encoder did in the dark), else a key
        /// frame per picture. `mute-once` is silent on its first open only,
        /// `mute-always` on every one. A `mute-gpu-*` name reports hardware so
        /// the capture recovery policy can be tested.
        #[cfg(test)]
        Mute {
            silent: bool,
            picture: bool,
            hardware: bool,
        },
    }

    impl Encoder {
        /// Opens the encoder a choice names for `width`×`height` at `fps` and
        /// `bitrate` (bit/s); with `hardware` false, Media Foundation's
        /// software encoder, never the GPU's.
        pub(crate) fn open(
            choice: Choice,
            width: u32,
            height: u32,
            hardware: bool,
            fps: u32,
            bitrate: u32,
        ) -> Result<Encoder, String> {
            #[cfg(test)]
            if let Some(kind) = choice.codec.strip_prefix("mute-") {
                static OPENED: AtomicBool = AtomicBool::new(false);
                let hardware = kind.starts_with("gpu-");
                let kind = kind.strip_prefix("gpu-").unwrap_or(kind);
                let silent = kind == "always" || !OPENED.swap(true, Ordering::SeqCst);
                return Ok(Encoder::Mute {
                    silent,
                    picture: false,
                    hardware,
                });
            }
            if let Some(c) = crate::soft::Codec::from_name(choice.codec) {
                return crate::soft::Encoder::new(c, width, height, fps, bitrate, choice.i444)
                    .map(|e| Encoder::Soft(Box::new(e)));
            }
            #[cfg(windows)]
            {
                let c = crate::mf::Codec::from_name(choice.codec).ok_or("unknown codec")?;
                crate::mf::Encoder::new(c, width, height, fps, bitrate, hardware).map(Encoder::Mf)
            }
            #[cfg(target_os = "macos")]
            {
                let _ = hardware;
                let c = crate::vt::Codec::from_name(choice.codec).ok_or("unknown codec")?;
                crate::vt::Encoder::new(c, width, height, fps, bitrate).map(Encoder::Vt)
            }
            #[cfg(target_os = "linux")]
            {
                let _ = hardware;
                crate::va::Encoder::new(choice.codec, width, height, fps, bitrate)
                    .map(|e| Encoder::Va(Box::new(e)))
            }
        }

        /// Which encoder this is, by name, and whether it runs in hardware,
        /// as it reports (a system encoder may fall back to software).
        pub(crate) fn kind(&self) -> (&'static str, bool) {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => ("media-foundation", e.hardware()),
                Encoder::Soft(e) => (e.library(), false),
                #[cfg(target_os = "macos")]
                Encoder::Vt(e) => ("videotoolbox", e.hardware()),
                #[cfg(target_os = "linux")]
                Encoder::Va(_) => ("va-api", true),
                #[cfg(test)]
                Encoder::Mute { hardware, .. } => ("test", *hardware),
            }
        }

        /// What the encoder did, for the log when it fails (Media
        /// Foundation's counts; empty for the others).
        fn counts(&self) -> String {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.counts(),
                _ => String::new(),
            }
        }

        /// Whether the stream is in full colour.
        pub(crate) fn i444(&self) -> bool {
            matches!(self, Encoder::Soft(e) if e.i444())
        }

        /// Takes a captured BGRA picture as the next one to encode.
        pub(crate) fn picture(&mut self, bgra: &[u8], width: usize, height: usize, stride: usize) {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.picture(Picture {
                    bgra,
                    width,
                    height,
                    stride,
                }),
                Encoder::Soft(e) => e.picture(bgra, width, height, stride),
                #[cfg(target_os = "macos")]
                Encoder::Vt(e) => e.picture(bgra, width, height, stride),
                #[cfg(target_os = "linux")]
                Encoder::Va(e) => e.picture(bgra, width, height, stride),
                #[cfg(test)]
                Encoder::Mute { picture, .. } => *picture = true,
            }
        }

        /// Whether a picture was taken yet.
        fn has_picture(&self) -> bool {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.has_picture(),
                Encoder::Soft(e) => e.has_picture(),
                #[cfg(target_os = "macos")]
                Encoder::Vt(e) => e.has_picture(),
                #[cfg(target_os = "linux")]
                Encoder::Va(e) => e.has_picture(),
                #[cfg(test)]
                Encoder::Mute { picture, .. } => *picture,
            }
        }

        /// How many pictures are still inside the encoder: Media
        /// Foundation's hardware transforms may run a frame behind, so a
        /// still screen's last change waits in it until fed again; the
        /// others give each picture's frame at once.
        fn inside(&self) -> u32 {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.inside(),
                _ => 0,
            }
        }

        /// Encodes the last picture, taken `at` since the stream started;
        /// `key` asks for a key frame. libvpx, libaom and VideoToolbox time
        /// their rate control by `at`; Media Foundation matches its outputs
        /// to its inputs by frame-numbered times, and VA-API plans by the
        /// frame rate, so those two leave it.
        pub(crate) fn encode(
            &mut self,
            key: bool,
            at: Duration,
        ) -> Result<Vec<(Vec<u8>, bool)>, String> {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.encode(key),
                Encoder::Soft(e) => e.encode(key, at),
                #[cfg(target_os = "macos")]
                Encoder::Vt(e) => e.encode(key, at),
                #[cfg(target_os = "linux")]
                Encoder::Va(e) => e.encode(key),
                #[cfg(test)]
                Encoder::Mute {
                    silent, picture, ..
                } => Ok(if *silent || !*picture {
                    Vec::new()
                } else {
                    vec![(vec![0, 0, 0, 1, 0x65], true)]
                }),
            }
        }

        /// Sets the target bitrate in bit/s.
        pub(crate) fn set_bitrate(&mut self, bitrate: u32) {
            match self {
                #[cfg(windows)]
                Encoder::Mf(e) => e.set_bitrate(bitrate),
                Encoder::Soft(e) => e.set_bitrate(bitrate),
                #[cfg(target_os = "macos")]
                Encoder::Vt(e) => e.set_bitrate(bitrate),
                #[cfg(target_os = "linux")]
                Encoder::Va(e) => e.set_bitrate(bitrate),
                #[cfg(test)]
                Encoder::Mute { .. } => {}
            }
        }
    }

    /// Starts capturing `display` with `G` and encoding it.
    /// Returns: the stream description once the capturer and the encoder
    /// work, with the capture thread (it ends with the display and the
    /// encoder let go), or why not (no interactive desktop, no permission,
    /// no encoder).
    pub fn start<G: Grab>(
        tx: mpsc::Sender<Encoded>,
        key: Arc<AtomicBool>,
        stop: Arc<AtomicBool>,
        targets: Arc<Targets>,
        display: Display,
        choice: Choice,
        want: Want,
    ) -> Result<(VideoStart, std::thread::JoinHandle<()>), String> {
        let (ready_tx, ready) = std::sync::mpsc::channel();
        let thread = std::thread::spawn(move || {
            // A dark display is woken before anything opens: desktop
            // duplication and the GPU's encoder both want it on.
            let mut gpu_wanted = display_on(&stop);
            // The ceilings the controller's size allows, largest first: an
            // encoder that refuses a picture that large is tried at the
            // next, and Auto goes above 1080p only through a hardware
            // encoder. The encoder opens at the session's frame rate and
            // bitrate for its size.
            let opened = (|| {
                let mut why = String::from("no size opened");
                // A viewer decodes H.264, HEVC and Media Foundation's VP9
                // through its system (in hardware where it has it).
                let viewer_hw = matches!(choice.codec, "h264" | "hevc" | "vp9");
                for short in want.size.ceilings(viewer_hw) {
                    let (capturer, dw, dh) = G::open(display, short)?;
                    let (w, h) = fit_short(dw, dh, short);
                    let kbps =
                        bitrate_kbps_for_fps(w, h, want.ratio, choice.codec, gpu_wanted, want.fps);
                    let bitrate = kbps
                        .saturating_mul(1000)
                        .clamp(100_000, MAX_BITRATE_KBPS * 1000);
                    match Encoder::open(choice, w, h, gpu_wanted, want.fps, bitrate) {
                        Ok(e)
                            if want.size == Size::Auto && w.min(h) > SOFT_SHORT && !e.kind().1 =>
                        {
                            why = format!("{w}x{h} would be encoded in software");
                        }
                        Ok(e) => return Ok::<_, String>((capturer, e, w, h, short, bitrate)),
                        Err(e) => why = format!("{w}x{h}: {e}"),
                    }
                }
                Err(why)
            })();
            let colour = if choice.i444 { " 4:4:4" } else { "" };
            let (capturer, mut encoder, w, h, short, opened_bitrate) = match opened {
                Ok(v) => v,
                Err(e) => {
                    log::info!("video: {}{colour} did not open: {e}", choice.codec);
                    let _ = ready_tx.send(Err(e));
                    return;
                }
            };
            let (name, hardware) = encoder.kind();
            log::info!(
                "video: {}{colour} at {w}x{h} through {name} in {}",
                choice.codec,
                if hardware { "hardware" } else { "software" }
            );
            let _ = ready_tx.send(Ok(VideoStart {
                codec: choice.codec.into(),
                width: w,
                height: h,
                i444: encoder.i444(),
                encoder: name.into(),
                hardware,
                placeholder: None,
                size: None,
                stream: None,
            }));
            let t0 = Instant::now();
            // The session sets its own each second from now on.
            targets.bitrate.store(opened_bitrate, Ordering::Relaxed);
            let mut bitrate = opened_bitrate;
            // Frames the encoder took without giving output yet: it holds a
            // few before its first output, so a still screen repeats the last
            // picture until they come out.
            let mut held = 0u32;
            // Times the last picture went in again to bring out the frames
            // a hardware encoder still held (DRAIN at most per still spell).
            let mut drained = 0u32;
            // Motion frames since the last crispness settle refresh and when
            // the last picture arrived (used to send one P-frame refinement
            // once scrolling/dragging stops and the send queue has room).
            let mut moved_since_settle = 0u32;
            let mut last_picture_at: Option<Instant> = None;
            // A key frame was asked for and has not come out yet: the last
            // picture is encoded again on a still screen until it does, and
            // the encoder is asked again every KEY_FORCE_AGAIN (an
            // asynchronous encoder may answer with frames it held).
            let mut key_pending = false;
            let mut forced: Option<Instant> = None;
            // Since when there has been no picture (the stream's start, a
            // lost display), to wake a dark display, and when it was woken.
            let mut dark_since = Some(t0);
            // Since when the system has reported the display off: a dark
            // display gives nothing, as a still screen does, so a capture
            // that had pictures would never wake it (regression).
            let mut off_since: Option<Instant> = None;
            let mut woke: Option<Instant> = None;
            // When the input desktop was last compared with this thread's.
            let mut desk_checked = t0;
            // A software encoder is opened again once after an encode error.
            // A hardware encoder ends this source instead, so the session can
            // retry hardware and let Source::open choose a safe software size
            // if hardware remains unavailable.
            let mut reopened = false;
            // Since when the encoder has taken pictures and given nothing.
            let mut silent_since: Option<Instant> = None;
            // Why the display last failed to open again, logged once.
            let mut open_failed = String::new();
            // None while the display is lost: the old capturer is released
            // before a new one is made. The stream keeps its size; a new
            // display mode is scaled into it.
            let mut capturer = Some(capturer);
            // Whether the display is off, looked at every OFF_CHECK at most
            // (on X11 each look is a DPMS round trip).
            let mut off = (t0, crate::power::display_off());
            while !stop.load(Ordering::Relaxed) {
                if off.0.elapsed() >= OFF_CHECK {
                    off = (Instant::now(), crate::power::display_off());
                }
                off_since = if off.1 {
                    off_since.or(Some(Instant::now()))
                } else {
                    None
                };
                if crate::power::wake_due(dark_since.or(off_since), woke, Instant::now()) {
                    woke = Some(Instant::now());
                    log::info!("capture: no picture, or the display is off: waking it");
                    crate::power::wake_display();
                }
                // A stream that took the software encoder because the display
                // was off goes back to the GPU's once it is on.
                if !gpu_wanted
                    && off_since.is_none()
                    && encoder.kind() == ("media-foundation", false)
                {
                    gpu_wanted = true;
                    match Encoder::open(
                        choice,
                        w,
                        h,
                        true,
                        targets.fps.load(Ordering::Relaxed),
                        bitrate,
                    ) {
                        Ok(e) => {
                            log::info!(
                                "video: the display is on: {} back on the GPU's encoder",
                                choice.codec
                            );
                            encoder = e;
                        }
                        Err(e) => {
                            log::info!("video: {}{colour} did not open again: {e}", choice.codec)
                        }
                    }
                    (key_pending, forced, held, silent_since) = (true, None, 0, None);
                    capturer = None;
                    continue;
                }
                let Some(cap) = capturer.as_mut() else {
                    nap(REOPEN_AFTER, &stop);
                    if stop.load(Ordering::Relaxed) {
                        continue;
                    }
                    // A thread that cannot move to the input desktop (one
                    // that came to own a window or a hook) never captures
                    // it: it ends, and the session opens the stream again
                    // on a fresh thread.
                    if crate::agent::follow_input_desktop() == crate::agent::Desk::Failed {
                        log::info!("capture: ends to start again on a fresh thread");
                        return;
                    }
                    capturer = match G::open(display, short) {
                        Ok((c, _, _)) => {
                            open_failed.clear();
                            Some(c)
                        }
                        Err(why) => {
                            if why != open_failed {
                                log::info!("capture: the display does not open again: {why}");
                                open_failed = why;
                            }
                            None
                        }
                    };
                    continue;
                };
                // The lock screen, the sign-in screen or a UAC prompt took
                // the input desktop, which a capture does not always report
                // (GDI keeps copying the old desktop's black): followed as a
                // lost display, whatever the capture gives.
                if desk_checked.elapsed() >= DESK_CHECK {
                    desk_checked = Instant::now();
                    if crate::agent::input_desktop_moved() {
                        log::info!("capture: the input desktop moved");
                        capturer = None;
                        dark_since.get_or_insert_with(Instant::now);
                        continue;
                    }
                }
                // Room for the frame first: a picture is taken only when the
                // session can send it, so what goes out is the newest picture
                // rather than one that waited behind the network.
                if !targets.wait_room(ROOM_WAIT) {
                    continue;
                }
                let permit = match tx.try_reserve() {
                    Ok(permit) => permit,
                    // The session takes the frame waiting, then sets its
                    // room (which wakes this wait).
                    Err(mpsc::error::TrySendError::Full(())) => {
                        targets.nap(FULL_WAIT);
                        continue;
                    }
                    Err(mpsc::error::TrySendError::Closed(())) => return,
                };
                let begun = Instant::now();
                let period = Duration::from_secs(1) / targets.fps.load(Ordering::Relaxed).max(1);
                let wanted_rate = targets.bitrate.load(Ordering::Relaxed);
                if wanted_rate != bitrate {
                    bitrate = wanted_rate;
                    encoder.set_bitrate(bitrate);
                }
                key_pending |= key.swap(false, Ordering::Relaxed);
                let force = key_pending && forced.is_none_or(|t| t.elapsed() >= KEY_FORCE_AGAIN);
                // Unchanged screens time out: nothing is encoded or sent,
                // unless a key frame was asked for.
                let mut taken = None;
                let got = cap.frame(
                    period.min(FRAME_WAIT),
                    &mut |bgra, width, height, stride| {
                        taken = Some(Instant::now());
                        encoder.picture(bgra, width, height, stride)
                    },
                );
                // On a still screen the last picture goes in again while the
                // encoder still holds its frame, so the last change shows.
                let drain = matches!(got, Got::Nothing) && encoder.inside() > 0 && drained < DRAIN;
                if drain {
                    drained += 1;
                }
                // After a burst of motion (scrolling/dragging) stops and the
                // queue has room, re-encode the last picture once as a non-key
                // P-frame to sharpen text edges, then stay silent while still.
                let settle = matches!(got, Got::Nothing)
                    && !drain
                    && moved_since_settle >= SETTLE_MIN_MOTION
                    && last_picture_at.is_some_and(|t| t.elapsed() >= SETTLE_AFTER)
                    && !targets.congested.load(Ordering::Relaxed)
                    && targets.room.load(Ordering::Relaxed) >= IN_FLIGHT
                    && encoder.has_picture();
                if settle {
                    moved_since_settle = 0;
                }
                match got {
                    // The encode time counts from the capture's own copy.
                    Got::Picture => {
                        taken = cap.taken().or(taken);
                        dark_since = None;
                        drained = 0;
                        moved_since_settle = moved_since_settle.saturating_add(1);
                        last_picture_at = Some(Instant::now());
                    }
                    Got::Nothing
                        if (key_pending || held > 0 || drain || settle)
                            && encoder.has_picture() => {}
                    Got::Lost => {
                        capturer = None;
                        dark_since.get_or_insert_with(Instant::now);
                        continue;
                    }
                    Got::Nothing => {
                        // GDI answers at once instead of waiting the timeout.
                        if let Some(rest) = period.checked_sub(begun.elapsed()) {
                            nap(rest, &stop);
                        }
                        continue;
                    }
                }
                let taken = taken.unwrap_or_else(Instant::now);
                // An encoder that takes pictures and gives nothing has failed
                // as surely as one that says so (regression: a GPU's encoder
                // opened while the display was off answered nothing for
                // good, which looked like a still screen, and the viewer
                // waited forever).
                let encoded = encoder.encode(force, t0.elapsed()).and_then(|units| {
                    if !units.is_empty() {
                        silent_since = None;
                    } else if silent_since.get_or_insert_with(Instant::now).elapsed()
                        >= ENCODER_SILENT
                    {
                        return Err(format!("no output for {} s", ENCODER_SILENT.as_secs()));
                    }
                    Ok(units)
                });
                let units = match encoded {
                    Ok(units) => units,
                    Err(e) => {
                        // A hardware failure ends this source. The session
                        // opens a fresh source, which retries hardware and
                        // falls through the automatic size ceilings before it
                        // accepts a software encoder. Keeping the fallback in
                        // Source::open avoids a high-resolution software stream
                        // and lets the next video-start report the real mode.
                        let (name, gpu) = encoder.kind();
                        log::info!(
                            "video: {}{colour} failed: {e} ({name}{} {})",
                            choice.codec,
                            if gpu { " on the GPU" } else { "" },
                            encoder.counts()
                        );
                        drop(permit);
                        if gpu {
                            log::info!(
                                "video: {}{colour} hardware encoder ended the source for a fresh retry",
                                choice.codec
                            );
                            return;
                        }
                        if reopened {
                            return;
                        }
                        reopened = true;
                        gpu_wanted = display_on(&stop);
                        match Encoder::open(
                            choice,
                            w,
                            h,
                            gpu_wanted,
                            targets.fps.load(Ordering::Relaxed),
                            bitrate,
                        ) {
                            Ok(e) => encoder = e,
                            Err(e) => {
                                log::info!(
                                    "video: {}{colour} did not open again: {e}",
                                    choice.codec
                                );
                                return;
                            }
                        }
                        (key_pending, forced, held, silent_since) = (true, None, 0, None);
                        capturer = None;
                        continue;
                    }
                };
                if force {
                    forced = Some(Instant::now());
                }
                if units.iter().any(|(_, is_key)| *is_key) {
                    (key_pending, forced, reopened) = (false, None, false);
                }
                held = if units.is_empty() {
                    (held + 1).min(FPS)
                } else {
                    0
                };
                let pts = t0.elapsed().as_micros() as u64;
                let took_us = taken.elapsed().as_micros().min(u32::MAX as u128) as u32;
                let mut frames = units.into_iter().map(|(data, is_key)| Encoded {
                    flags: if is_key { media::KEY_FRAME } else { 0 },
                    pts,
                    data,
                    took_us,
                });
                match frames.next() {
                    Some(f) => permit.send(f),
                    None => drop(permit),
                }
                // More than one unit (an encoder that held frames): the rest
                // wait for the session in turn.
                for f in frames {
                    if tx.blocking_send(f).is_err() {
                        return;
                    }
                }
                if let Some(rest) = period.checked_sub(begun.elapsed()) {
                    nap(rest, &stop);
                }
            }
        });
        ready
            .recv()
            .unwrap_or_else(|_| Err("the capture thread ended".into()))
            .map(|start| (start, thread))
    }
}

#[cfg(windows)]
mod screen {
    //! A display through RustDesk's DXGI capturer. Where desktop
    //! duplication cannot open a display (no GPU output, some virtual
    //! machines and remote sessions), the capturer reads it through GDI
    //! instead and reports an unchanged screen the same way.
    use super::*;
    use rustdesk_dxgi::{Capturer, Displays, Frame};

    /// Lists the displays attached to the desktop: DXGI's outputs, or GDI's
    /// display devices when DXGI has none.
    fn attached() -> Vec<rustdesk_dxgi::Display> {
        let dxgi: Vec<_> = Displays::new()
            .map(|all| all.filter(|d| d.attached_to_desktop()).collect())
            .unwrap_or_default();
        if dxgi.is_empty() {
            Displays::get_from_gdi()
        } else {
            dxgi
        }
    }

    /// The displays attached to the desktop, in the viewer's order.
    pub fn displays() -> Vec<Display> {
        let mut list: Vec<Display> = attached()
            .iter()
            .map(|d| {
                let (x, y) = d.origin();
                Display {
                    x,
                    y,
                    width: d.width() as u32,
                    height: d.height() as u32,
                    primary: (x, y) == (0, 0),
                }
            })
            .collect();
        order(&mut list);
        list
    }

    /// How often a capture that fell back to GDI tries desktop duplication
    /// again (it fails for a moment around a UAC prompt or the lock screen).
    const GDI_RETRY: Duration = Duration::from_secs(2);
    /// How long a new desktop duplication may give no picture before GDI
    /// copies one: duplication hands a frame over only once something is
    /// drawn, and a still lock or sign-in screen may draw nothing for long.
    const FIRST_PICTURE: Duration = Duration::from_secs(1);

    /// A display through desktop duplication (or GDI), scaled on the GPU to
    /// the stream's size.
    pub struct Dxgi {
        cap: Capturer,
        /// The display, by its place on the virtual desktop.
        want: Display,
        /// The stream's size, which the GPU scales to.
        size: (usize, usize),
        /// When desktop duplication was last tried while on GDI.
        tried: Instant,
        /// When the capture opened, and whether it gave a picture since.
        opened: Instant,
        pictured: bool,
    }

    impl Grab for Dxgi {
        /// Opens a display by its place on the virtual desktop, on the
        /// input desktop (the agent follows it to a UAC prompt or the lock
        /// screen), and asks the GPU for pictures of the stream's size: a
        /// 4K desktop crosses to the CPU as 1080p, as ScreenCaptureKit
        /// hands a Mac host its pictures. GDI, a desktop image kept in
        /// system memory and a GPU the pass fails on deliver the display's
        /// size, which the encoder scales.
        fn open(want: Display, short: u32) -> Result<(Self, u32, u32), String> {
            if crate::agent::follow_input_desktop() == crate::agent::Desk::Failed {
                return Err("this thread cannot move to the input desktop".into());
            }
            let display = attached()
                .into_iter()
                .find(|d| d.origin() == (want.x, want.y))
                .ok_or("the display is gone")?;
            let (dw, dh) = (display.width() as u32, display.height() as u32);
            let mut cap = Capturer::new(display).map_err(|e| format!("capturer: {e}"))?;
            // The input desktop moved while the capture opened (around the
            // lock screen DXGI refuses, and GDI would copy the old desktop):
            // opened again on the new one.
            if crate::agent::input_desktop_moved() {
                return Err("the input desktop moved while the display opened".into());
            }
            let (w, h) = fit_short(dw, dh, short);
            let size = (w as usize, h as usize);
            cap.scale_to(size.0, size.1);
            log::info!(
                "capture: a {dw}x{dh} display through {}",
                if cap.is_gdi() {
                    "GDI"
                } else {
                    "desktop duplication"
                }
            );
            let tried = Instant::now();
            Ok((
                Dxgi {
                    cap,
                    want,
                    size,
                    tried,
                    opened: tried,
                    pictured: false,
                },
                w,
                h,
            ))
        }

        fn frame(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got {
            if self.cap.is_gdi() && self.tried.elapsed() >= GDI_RETRY {
                self.tried = Instant::now();
                // Duplication opens only on the input desktop: a capture
                // whose thread had to move there is opened again, never
                // kept on what it copied before (regression: GDI made on the
                // user's desktop went on copying it under the lock screen).
                if self.duplicate_again() {
                    return Got::Lost;
                }
            }
            // A still lock or sign-in screen gives a new duplication nothing
            // to hand over: GDI copies a picture, and duplication is tried
            // again GDI_RETRY later. GDI that cannot start yet is tried again
            // FIRST_PICTURE later (regression: one failed try left the stream
            // without a picture for good).
            if !self.pictured && !self.cap.is_gdi() && self.opened.elapsed() >= FIRST_PICTURE {
                if self.cap.set_gdi() {
                    self.pictured = true;
                    self.tried = Instant::now();
                    log::info!("capture: no picture yet: GDI copies one");
                } else {
                    self.opened = Instant::now();
                }
            }
            match self.cap.frame(timeout.as_millis() as u32) {
                Ok(Frame::PixelBuffer(pb)) => {
                    self.pictured = true;
                    take(pb.data, pb.width, pb.height, pb.stride);
                    Got::Picture
                }
                Err(e) => missed(e.kind()),
                Ok(Frame::Texture(_)) => Got::Nothing,
            }
        }

        /// When desktop duplication handed the last frame over, or GDI began
        /// copying it: the copy to system memory counts in the encode time.
        fn taken(&self) -> Option<Instant> {
            self.cap.acquired()
        }
    }

    impl Dxgi {
        /// Switches a capture that fell back to GDI to desktop duplication
        /// again where it opens now (regression: a moment's failure, as
        /// around a UAC prompt, kept the stream on GDI to its end). A display
        /// that DXGI does not list (no GPU output, some virtual machines) is
        /// left on GDI without trying. The thread follows the input desktop
        /// first: duplication opens only on the desktop that has the input.
        /// Returns: whether the thread moved to another desktop, where this
        /// capture must open again.
        fn duplicate_again(&mut self) -> bool {
            match crate::agent::follow_input_desktop() {
                crate::agent::Desk::Failed => return false,
                crate::agent::Desk::Switched => return true,
                crate::agent::Desk::Same => {}
            }
            let Some(display) = Displays::new().ok().and_then(|mut all| {
                all.find(|d| d.attached_to_desktop() && d.origin() == (self.want.x, self.want.y))
            }) else {
                return false;
            };
            if let Ok(mut cap) = Capturer::new(display)
                && !cap.is_gdi()
            {
                cap.scale_to(self.size.0, self.size.1);
                self.cap = cap;
                // The new duplication gets its own FIRST_PICTURE and fallback.
                (self.opened, self.pictured) = (Instant::now(), false);
                log::info!("capture: desktop duplication is back");
            }
            false
        }
    }

    /// What a frame that did not come means: the wait timing out on a still
    /// screen (TimedOut, as the vendored capturer reports
    /// DXGI_ERROR_WAIT_TIMEOUT) or a frame where only the pointer moved
    /// (WouldBlock) is nothing new; anything else lost the display (access
    /// lost to a mode change, the lock screen or a UAC prompt, the session
    /// gone, no duplication).
    /// Notes: RustDesk's own wrapper turns the timeout into WouldBlock; the
    /// vendored module alone does not (regression: every still frame period
    /// reopened the display after half a second).
    pub(super) fn missed(kind: std::io::ErrorKind) -> Got {
        match kind {
            std::io::ErrorKind::WouldBlock | std::io::ErrorKind::TimedOut => Got::Nothing,
            _ => Got::Lost,
        }
    }
}

#[cfg(all(test, windows))]
mod screen_tests {
    use super::*;

    /// Desktop duplication's wait timing out on a still screen is nothing
    /// new, never a lost display (regression: every still frame period tore
    /// the capture down and opened it again half a second later).
    #[test]
    fn a_still_screen_is_not_a_lost_display() {
        use std::io::ErrorKind::*;
        for (kind, want) in [
            (TimedOut, Got::Nothing),
            (WouldBlock, Got::Nothing),
            (ConnectionReset, Got::Lost),
            (ConnectionAborted, Got::Lost),
            (PermissionDenied, Got::Lost),
            (InvalidData, Got::Lost),
            (AddrNotAvailable, Got::Lost),
            (Interrupted, Got::Lost),
            (Other, Got::Lost),
        ] {
            assert_eq!(screen::missed(kind), want, "{kind:?}");
        }
    }

    /// The GDI fallback reads a picture of the display's size and then
    /// reports the unchanged screen as nothing new. Needs an interactive
    /// desktop (skipped otherwise).
    #[test]
    fn the_gdi_fallback_captures_and_skips_unchanged_frames() {
        let Some(display) = rustdesk_dxgi::Displays::get_from_gdi().into_iter().next() else {
            return eprintln!("skipped: no display");
        };
        let (w, h) = (display.width() as usize, display.height() as usize);
        let mut cap = match rustdesk_dxgi::Capturer::new(display) {
            Ok(c) => c,
            Err(e) => return eprintln!("skipped: {e}"),
        };
        assert!(cap.is_gdi());
        match cap.frame(0) {
            Ok(rustdesk_dxgi::Frame::PixelBuffer(pb)) => {
                assert_eq!((pb.width, pb.height), (w, h));
                assert!(pb.data.len() >= w * h * 4);
            }
            Ok(_) => panic!("not a pixel buffer"),
            Err(e) => return eprintln!("skipped: {e}"),
        }
        // A still screen gives WouldBlock (a blinking caret may change it).
        let second = cap.frame(0).map(|_| ());
        eprintln!("second frame: {second:?}");
    }

    /// Every encoder kind starts with a key frame: Media Foundation's H.264
    /// and libvpx's VP9 in full colour. Needs an interactive desktop
    /// (skipped when capture is unavailable).
    #[test]
    fn the_screen_source_produces_key_frames_first() {
        let Some(display) = displays().first().copied() else {
            return eprintln!("skipped: no display");
        };
        for choice in [
            Choice {
                codec: "h264",
                i444: false,
            },
            Choice {
                codec: "vp9-sw",
                i444: true,
            },
        ] {
            let key = Arc::new(AtomicBool::new(true));
            let stop = Arc::new(AtomicBool::new(false));
            let (tx, mut rx) = mpsc::channel(1);
            let start = match capture::start::<screen::Dxgi>(
                tx,
                key,
                stop.clone(),
                Arc::new(Targets::default()),
                display,
                choice,
                Want::default(),
            ) {
                Ok((s, _)) => s,
                Err(e) => return eprintln!("skipped: {e}"),
            };
            eprintln!("stream {start:?}");
            assert_eq!(start.i444, choice.i444);
            let first = rx.blocking_recv().expect("a first frame");
            assert_eq!(first.flags & media::KEY_FRAME, media::KEY_FRAME);
            stop.store(true, Ordering::Relaxed);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The controller's size choice: names round-trip, each ceiling caps
    /// the shorter side (ultrawide and portrait kept whole), nothing is
    /// scaled up, and a refused size falls back through the steps.
    #[test]
    fn sizes_cap_the_shorter_side_and_fall_back() {
        for name in ["auto", "native", "2160", "1440", "1080", "720"] {
            assert_eq!(Size::parse(name).unwrap().name(), name);
        }
        assert_eq!(Size::parse("8k"), None);
        let cases = [
            ((3840, 2160), 1080, (1920, 1080)),
            ((3840, 2160), 2160, (3840, 2160)),
            ((2560, 1600), 1440, (2304, 1440)),
            ((1920, 1080), 2160, (1920, 1080)),
            ((3440, 1440), 1080, (2580, 1080)),
            ((1080, 1920), 1080, (1080, 1920)),
            ((5120, 1440), 720, (2560, 720)),
            ((2560, 1600), u32::MAX, (2560, 1600)),
        ];
        for ((w, h), short, want) in cases {
            assert_eq!(fit_short(w, h, short), want, "{w}x{h} at {short}");
        }
        assert_eq!(Size::Auto.ceilings(true), [2160, 1440, 1080]);
        assert_eq!(Size::Auto.ceilings(false), [1080]);
        assert_eq!(Size::Native.ceilings(false), [u32::MAX, 2160, 1440, 1080]);
        assert_eq!(Size::Max(1440).ceilings(true), [1440, 1080]);
        assert_eq!(Size::Max(720).ceilings(true), [720]);
    }

    /// Hardware H.264 and HEVC get RustDesk's extra below a 2 Mbit/s base;
    /// software codecs the base times the ratio.
    #[test]
    fn hardware_codecs_get_more_bits() {
        let soft = bitrate_kbps(1920, 1080, 0.67, "vp9-sw", false);
        assert_eq!(soft, (2073.0f32 * 0.67) as u32);
        assert!(bitrate_kbps(1920, 1080, 0.67, "h264", true).abs_diff(soft * 2) <= 1);
        let hevc = bitrate_kbps(1920, 1080, 0.67, "hevc", true);
        let expected_hevc = (soft as f32 * 1.35) as u32;
        assert!(
            hevc.abs_diff(expected_hevc) <= 2,
            "hevc={hevc} expected~{expected_hevc}"
        );
        assert!(bitrate_kbps(3840, 2160, 1.0, "h264", true) < 5000 * 2);
    }

    /// The window covers the frame-rate cap over the round trip, never
    /// fewer than IN_FLIGHT or more than MAX_IN_FLIGHT.
    #[test]
    fn the_window_follows_the_round_trip() {
        assert_eq!(window(30, 0), IN_FLIGHT);
        assert_eq!(window(30, 20), IN_FLIGHT);
        assert_eq!(window(30, 230), 10);
        assert_eq!(window(60, 150), 13.min(MAX_IN_FLIGHT));
        assert_eq!(window(60, 1000), MAX_IN_FLIGHT);
    }

    #[test]
    fn displays_are_numbered_primary_first_then_left_to_right() {
        let d = |x, y, primary| Display {
            x,
            y,
            width: 1920,
            height: 1080,
            primary,
        };
        let mut list = vec![
            d(1920, 0, false),
            d(-1920, 0, false),
            d(0, 0, true),
            d(0, 1080, false),
        ];
        order(&mut list);
        assert_eq!(
            list,
            vec![
                d(0, 0, true),
                d(-1920, 0, false),
                d(0, 1080, false),
                d(1920, 0, false)
            ]
        );
    }

    /// A choice case: what the controller decodes, in full colour, whether
    /// the viewer wants full colour, and what the host tries.
    type Case<'a> = (&'a [&'a str], &'a [&'a str], bool, &'a [&'a str]);

    /// The codecs a host tries, by name with `+444` for full colour.
    fn tried(decode: &[&str], i444: &[&str], full_colour: bool, hevc_first: bool) -> Vec<String> {
        let names = |v: &[&str]| v.iter().map(|s| s.to_string()).collect::<Vec<_>>();
        choose(&names(decode), &names(i444), full_colour, hevc_first)
            .into_iter()
            .map(|c| format!("{}{}", c.codec, if c.i444 { "+444" } else { "" }))
            .collect()
    }

    #[test]
    fn hosts_choose_codecs_by_capability() {
        let all = ["h264", "hevc", "vp9", "vp9-sw", "av1", "vp8"];
        let full = ["vp9-sw", "av1"];
        #[cfg(windows)]
        let cases: &[Case] = &[
            // H.264 stays first; the software codecs follow the system's.
            (&all, &full, false, &all),
            (&["vp9", "hevc"], &[], false, &["hevc", "vp9"]),
            // A controller without H.264 (Windows N) gets software VP9.
            (
                &["vp9-sw", "av1", "vp8"],
                &full,
                false,
                &["vp9-sw", "av1", "vp8"],
            ),
            // Full colour only when the viewer wants it and both sides do it.
            (
                &all,
                &full,
                true,
                &[
                    "vp9-sw+444",
                    "av1+444",
                    "h264",
                    "hevc",
                    "vp9",
                    "vp9-sw",
                    "av1",
                    "vp8",
                ],
            ),
            (&all, &[], true, &all),
            (&["h264", "vp8"], &["vp8"], true, &["h264", "vp8"]),
            // Codecs this build does not know are skipped.
            (&["h266", "av1"], &["h266"], true, &["av1"]),
            // A controller that names none gets H.264.
            (&[], &[], false, &["h264"]),
        ];
        // VideoToolbox's H.264 and HEVC go before the software codecs.
        #[cfg(target_os = "macos")]
        let cases: &[Case] = &[
            (
                &all,
                &full,
                false,
                &["h264", "hevc", "vp9-sw", "av1", "vp8"],
            ),
            (
                &all,
                &full,
                true,
                &[
                    "vp9-sw+444",
                    "av1+444",
                    "h264",
                    "hevc",
                    "vp9-sw",
                    "av1",
                    "vp8",
                ],
            ),
            (&["h264"], &[], false, &["h264"]),
            // Media Foundation's VP9 is not a Mac's.
            (&["vp9", "vp8"], &[], false, &["vp8"]),
        ];
        // VA-API's H.264 and HEVC first; Media Foundation's VP9 is not
        // Linux's.
        #[cfg(not(any(windows, target_os = "macos")))]
        let cases: &[Case] = &[
            (
                &all,
                &full,
                false,
                &["h264", "hevc", "vp9-sw", "av1", "vp8"],
            ),
            (
                &all,
                &full,
                true,
                &[
                    "vp9-sw+444",
                    "av1+444",
                    "h264",
                    "hevc",
                    "vp9-sw",
                    "av1",
                    "vp8",
                ],
            ),
            (&["h264"], &[], false, &["h264"]),
            (&["hevc", "vp9"], &[], false, &["hevc"]),
        ];
        for (decode, i444, want, expected) in cases {
            assert_eq!(
                tried(decode, i444, *want, false),
                expected.to_vec(),
                "{decode:?} {i444:?} {want}"
            );
        }
        // A free hardware HEVC encoder puts HEVC before H.264 (full colour
        // stays first).
        #[cfg(target_os = "macos")]
        let cases: &[Case] = &[
            (
                &all,
                &full,
                false,
                &["hevc", "h264", "vp9-sw", "av1", "vp8"],
            ),
            (
                &all,
                &full,
                true,
                &[
                    "vp9-sw+444",
                    "av1+444",
                    "hevc",
                    "h264",
                    "vp9-sw",
                    "av1",
                    "vp8",
                ],
            ),
            (&["h264", "vp8"], &[], false, &["h264", "vp8"]),
        ];
        #[cfg(windows)]
        let cases: &[Case] = &[
            (
                &all,
                &full,
                false,
                &["hevc", "h264", "vp9", "vp9-sw", "av1", "vp8"],
            ),
            (
                &all,
                &full,
                true,
                &[
                    "vp9-sw+444",
                    "av1+444",
                    "hevc",
                    "h264",
                    "vp9",
                    "vp9-sw",
                    "av1",
                    "vp8",
                ],
            ),
            (&["h264", "vp9"], &[], false, &["h264", "vp9"]),
            (&[], &[], false, &["h264"]),
        ];
        #[cfg(not(any(windows, target_os = "macos")))]
        let cases: &[Case] = &[
            (
                &all,
                &full,
                false,
                &["hevc", "h264", "vp9-sw", "av1", "vp8"],
            ),
            (&["h264", "vp8"], &[], false, &["h264", "vp8"]),
        ];
        for (decode, i444, want, expected) in cases {
            assert_eq!(
                tried(decode, i444, *want, true),
                expected.to_vec(),
                "{decode:?} {i444:?} {want}"
            );
        }
    }

    #[test]
    fn the_viewer_s_codec_goes_first() {
        let names = |v: &[Choice]| {
            v.iter()
                .map(|c| format!("{}{}", c.codec, if c.i444 { "+444" } else { "" }))
                .collect::<Vec<_>>()
        };
        let c = |codec, i444| Choice { codec, i444 };
        let order = vec![
            c("vp9-sw", true),
            c("av1", true),
            c("h264", false),
            c("vp9-sw", false),
            c("av1", false),
        ];
        let cases: &[(Option<&str>, &[&str])] = &[
            // Auto keeps the host's order.
            (None, &["vp9-sw+444", "av1+444", "h264", "vp9-sw", "av1"]),
            // A codec without full colour goes first, as it is.
            (
                Some("h264"),
                &["h264", "vp9-sw+444", "av1+444", "vp9-sw", "av1"],
            ),
            // A codec with full colour: in full colour first, then plain.
            (
                Some("av1"),
                &["av1+444", "av1", "vp9-sw+444", "h264", "vp9-sw"],
            ),
            // A name the host does not send changes nothing.
            (
                Some("h266"),
                &["vp9-sw+444", "av1+444", "h264", "vp9-sw", "av1"],
            ),
        ];
        for (codec, want) in cases {
            assert_eq!(names(&prefer(order.clone(), *codec)), *want, "{codec:?}");
        }
        // The offer: what both sides do, in the host's order (H.264 only
        // where this platform has it in ORDER).
        let decode: Vec<String> = ["vp8", "av1", "h264"].map(String::from).to_vec();
        let want: Vec<&str> = ["h264", "av1", "vp8"]
            .into_iter()
            .filter(|c| ORDER.contains(c))
            .collect();
        assert_eq!(offer(&decode, &["h264", "vp9-sw", "av1", "vp8"]), want);
        assert_eq!(offer(&decode, &["vp9-sw"]), Vec::<&str>::new());
        assert!(encodable().contains(&"vp9-sw"));
    }

    #[test]
    fn this_build_decodes_every_software_codec() {
        let (decode, i444) = decodable(true);
        for c in ["vp9-sw", "av1", "vp8"] {
            assert!(decode.iter().any(|d| d == c), "{c}");
        }
        assert_eq!(i444, ["vp9-sw", "av1"]);
        // The hardware codec off: the software codecs only, and a NanoKVM's
        // pictures.
        let (decode, _) = decodable(false);
        let only = ["vp9-sw", "av1", "vp8", "mjpeg"];
        assert!(
            decode.iter().all(|d| only.contains(&d.as_str())),
            "{decode:?}"
        );
    }

    /// Whether a test capturer (`Fake`) is open.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    static FAKE_OPEN: AtomicBool = AtomicBool::new(false);

    /// A capturer for the tests: a still grey picture, let go slowly as a
    /// GPU capturer is.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    struct Fake;

    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    impl Grab for Fake {
        fn open(_: Display, _: u32) -> Result<(Self, u32, u32), String> {
            FAKE_OPEN.store(true, Ordering::SeqCst);
            Ok((Fake, 64, 48))
        }

        fn frame(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got {
            std::thread::sleep(timeout.min(Duration::from_millis(5)));
            take(&[128u8; 64 * 48 * 4], 64, 48, 64 * 4);
            Got::Picture
        }
    }

    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    impl Drop for Fake {
        fn drop(&mut self) {
            std::thread::sleep(Duration::from_millis(100));
            FAKE_OPEN.store(false, Ordering::SeqCst);
        }
    }

    /// A dropped source's capture lets go of its display and its encoder
    /// before the next source opens (regression: the next one opened at once
    /// and found the one hardware encoder still taken).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn the_next_source_waits_for_the_last_one_to_let_go() {
        let (tx, frames) = mpsc::channel(1);
        let key = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let targets = Arc::new(Targets::default());
        let display = Display {
            x: 0,
            y: 0,
            width: 64,
            height: 48,
            primary: true,
        };
        let choice = Choice {
            codec: "vp8",
            i444: false,
        };
        let (start, done) = capture::start::<Fake>(
            tx,
            key.clone(),
            stop.clone(),
            targets.clone(),
            display,
            choice,
            Want::default(),
        )
        .expect("VP8 opens");
        let source = Source {
            start,
            display: Some(display),
            frames,
            key,
            stop,
            targets,
            done: Some(done),
            _agent: None,
            why: None,
        };
        assert!(FAKE_OPEN.load(Ordering::SeqCst));
        drop(source);
        wait_stopped();
        assert!(
            !FAKE_OPEN.load(Ordering::SeqCst),
            "the capture still held its display"
        );
    }

    /// A capturer for the tests whose screen stays still after its first
    /// picture.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    struct Still(bool);

    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    impl Grab for Still {
        fn open(_: Display, _: u32) -> Result<(Self, u32, u32), String> {
            Ok((Still(false), 64, 48))
        }

        fn frame(&mut self, timeout: Duration, take: &mut Take<'_>) -> Got {
            if std::mem::replace(&mut self.0, true) {
                std::thread::sleep(timeout);
                return Got::Nothing;
            }
            take(&[90u8; 64 * 48 * 4], 64, 48, 64 * 4);
            Got::Picture
        }
    }

    /// Starts a VP8 stream from a test capturer.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    fn test_stream<G: Grab>(
        targets: Arc<Targets>,
    ) -> (mpsc::Receiver<Encoded>, Arc<AtomicBool>, Arc<AtomicBool>) {
        test_stream_in::<G>(targets, "vp8")
    }

    /// Starts a stream in `codec` from a test capturer.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    fn test_stream_in<G: Grab>(
        targets: Arc<Targets>,
        codec: &'static str,
    ) -> (mpsc::Receiver<Encoded>, Arc<AtomicBool>, Arc<AtomicBool>) {
        let (tx, frames) = mpsc::channel(1);
        let key = Arc::new(AtomicBool::new(true));
        let stop = Arc::new(AtomicBool::new(false));
        let display = Display {
            x: 0,
            y: 0,
            width: 64,
            height: 48,
            primary: true,
        };
        let choice = Choice { codec, i444: false };
        capture::start::<G>(
            tx,
            key.clone(),
            stop.clone(),
            targets,
            display,
            choice,
            Want::default(),
        )
        .expect("the encoder opens");
        (frames, key, stop)
    }

    /// An encoder that takes pictures and gives nothing is opened again and
    /// the stream goes on (regression: a GPU's encoder opened while the
    /// display was off gave no output for good, which looked like a still
    /// screen, and the viewer waited for its picture forever).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn a_silent_encoder_is_opened_again() {
        let (mut frames, _key, stop) =
            test_stream_in::<Still>(Arc::new(Targets::default()), "mute-once");
        let first = next_frame(&mut frames, Duration::from_secs(8))
            .expect("a frame from the encoder opened again");
        assert_eq!(first.flags & media::KEY_FRAME, media::KEY_FRAME);
        stop.store(true, Ordering::SeqCst);
    }

    /// A hardware encoder failure ends the source so the session can reopen it
    /// and retry hardware or select a safe software size. It must not silently
    /// leave the current source on a software encoder at the old size.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn a_hardware_encoder_failure_ends_the_source_for_session_retry() {
        let (mut frames, _key, _stop) =
            test_stream_in::<Still>(Arc::new(Targets::default()), "mute-gpu-always");
        assert!(
            next_frame(&mut frames, Duration::from_secs(3)).is_none(),
            "a failed hardware source must end for the session to reopen"
        );
    }

    /// An encoder that stays silent ends the stream, for the session to
    /// open again, instead of keeping it silent forever.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn an_encoder_that_stays_silent_ends_the_stream() {
        let (mut frames, _key, stop) =
            test_stream_in::<Still>(Arc::new(Targets::default()), "mute-always");
        assert!(
            next_frame(&mut frames, Duration::from_secs(10)).is_none(),
            "a frame from a silent encoder"
        );
        assert!(
            matches!(
                frames.try_recv(),
                Err(mpsc::error::TryRecvError::Disconnected)
            ),
            "the stream did not end"
        );
        stop.store(true, Ordering::SeqCst);
    }

    /// The next frame within `wait`.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    fn next_frame(frames: &mut mpsc::Receiver<Encoded>, wait: Duration) -> Option<Encoded> {
        let until = Instant::now() + wait;
        while Instant::now() < until {
            match frames.try_recv() {
                Ok(f) => return Some(f),
                Err(mpsc::error::TryRecvError::Empty) => {
                    std::thread::sleep(Duration::from_millis(5))
                }
                Err(mpsc::error::TryRecvError::Disconnected) => return None,
            }
        }
        None
    }

    /// The capture takes a picture only while the session has room for its
    /// frame: none while the controller's acknowledgements are behind, the
    /// newest one once there is room again.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn the_capture_takes_pictures_only_with_room() {
        let targets = Arc::new(Targets::default());
        targets.set_room(0);
        let (mut frames, _, stop) = test_stream::<Fake>(targets.clone());
        assert!(
            next_frame(&mut frames, Duration::from_millis(300)).is_none(),
            "a frame without room"
        );
        targets.set_room(1);
        assert!(next_frame(&mut frames, Duration::from_secs(2)).is_some());
        stop.store(true, Ordering::Relaxed);
    }

    /// A capture waiting for room sleeps until the session sets it
    /// (regression: it looked every 2 ms, and at the display each time).
    #[test]
    fn room_wakes_the_capture_waiting_for_it() {
        let targets = Arc::new(Targets::default());
        targets.set_room(0);
        assert!(!targets.wait_room(Duration::from_millis(20)), "no room yet");
        let waiting = {
            let targets = targets.clone();
            std::thread::spawn(move || {
                let t = Instant::now();
                (targets.wait_room(Duration::from_secs(30)), t.elapsed())
            })
        };
        std::thread::sleep(Duration::from_millis(50));
        targets.set_room(2);
        let (room, took) = waiting.join().unwrap();
        assert!(room && took < Duration::from_secs(10), "{took:?}");
    }

    /// A key frame asked for on a still screen comes out: the last picture
    /// is encoded again for it (regression: a still screen never answered,
    /// and a viewer that lost a frame waited for a change on the host).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    #[test]
    fn a_key_frame_asked_for_comes_out_on_a_still_screen() {
        let (mut frames, key, stop) = test_stream::<Still>(Arc::new(Targets::default()));
        let first = next_frame(&mut frames, Duration::from_secs(2)).expect("a first frame");
        assert_eq!(first.flags & media::KEY_FRAME, media::KEY_FRAME);
        while next_frame(&mut frames, Duration::from_millis(200)).is_some() {}
        key.store(true, Ordering::Relaxed);
        let again = next_frame(&mut frames, Duration::from_secs(2)).expect("an answer");
        assert_eq!(again.flags & media::KEY_FRAME, media::KEY_FRAME);
        stop.store(true, Ordering::Relaxed);
    }

    #[test]
    fn sizes_fit_and_stay_even() {
        assert_eq!(fit(3840, 2160, 1920, 1080), (1920, 1080));
        assert_eq!(fit(1280, 720, 1920, 1080), (1280, 720));
        assert_eq!(fit(2560, 1600, 1920, 1080), (1728, 1080));
        assert_eq!(fit(1366, 769, 1920, 1080), (1366, 768));
    }

    /// The conversions as they were first written, a pixel at a time: the
    /// faster ones must give the same bytes.
    mod reference {
        use super::super::{chroma_of, luma};

        pub fn bgra_to_nv12(
            bgra: &[u8],
            w: usize,
            h: usize,
            stride: usize,
            ow: usize,
            oh: usize,
        ) -> Vec<u8> {
            let mut nv12 = vec![0u8; ow * oh * 3 / 2];
            let src = |x: usize, y: usize| {
                let i = (y * h / oh) * stride + (x * w / ow) * 4;
                (bgra[i + 2] as i32, bgra[i + 1] as i32, bgra[i] as i32)
            };
            for y in 0..oh {
                for x in 0..ow {
                    let (r, g, b) = src(x, y);
                    nv12[y * ow + x] = luma(r, g, b);
                }
            }
            for y in 0..oh / 2 {
                for x in 0..ow / 2 {
                    let (mut r, mut g, mut b) = (0, 0, 0);
                    for (dx, dy) in [(0, 0), (1, 0), (0, 1), (1, 1)] {
                        let p = src(x * 2 + dx, y * 2 + dy);
                        (r, g, b) = (r + p.0, g + p.1, b + p.2);
                    }
                    let i = ow * oh + y * ow + x * 2;
                    (nv12[i], nv12[i + 1]) = chroma_of(r / 4, g / 4, b / 4);
                }
            }
            nv12
        }

        pub fn rgb(y: u8, u: u8, v: u8) -> [u8; 4] {
            let clip = |v: i32| v.clamp(0, 255) as u8;
            let (c, d, e) = (y as i32 - 16, u as i32 - 128, v as i32 - 128);
            [
                clip((298 * c + 409 * e + 128) >> 8),
                clip((298 * c - 100 * d - 208 * e + 128) >> 8),
                clip((298 * c + 516 * d + 128) >> 8),
                255,
            ]
        }

        pub fn nv12_to_rgba(
            nv12: &[u8],
            w: usize,
            h: usize,
            stride: usize,
            rows: usize,
        ) -> Vec<u8> {
            let chroma = &nv12[stride * rows..];
            let mut rgba = vec![0u8; w * h * 4];
            for y in 0..h {
                for x in 0..w {
                    let ci = (y / 2) * stride + (x & !1);
                    let o = (y * w + x) * 4;
                    rgba[o..o + 4].copy_from_slice(&rgb(
                        nv12[y * stride + x],
                        chroma[ci],
                        chroma[ci + 1],
                    ));
                }
            }
            rgba
        }
    }

    /// Bytes that look like nothing in particular, the same every run.
    fn noise(len: usize, seed: u32) -> Vec<u8> {
        let mut x = seed.wrapping_mul(2_654_435_761).max(1);
        (0..len)
            .map(|_| {
                x ^= x << 13;
                x ^= x >> 17;
                x ^= x << 5;
                x as u8
            })
            .collect()
    }

    #[test]
    fn faster_conversions_give_the_same_bytes() {
        // (source width, height, stride padding; output width, height):
        // unscaled, halved, an odd scale, and a padded source.
        let sizes = [
            (64, 36, 0, 64, 36),
            (64, 36, 0, 32, 18),
            (97, 55, 0, 50, 28),
            (320, 180, 16, 214, 120),
            (40, 30, 8, 40, 30),
        ];
        for (n, (w, h, pad, ow, oh)) in sizes.into_iter().enumerate() {
            let stride = w * 4 + pad;
            let bgra = noise(stride * h, n as u32 + 1);
            let mut nv12 = Vec::new();
            bgra_to_nv12(&bgra, w, h, stride, ow, oh, &mut nv12);
            assert_eq!(
                nv12,
                reference::bgra_to_nv12(&bgra, w, h, stride, ow, oh),
                "{w}×{h} → {ow}×{oh}"
            );
            // And back, with a padded stride and rows as decoders give.
            let (stride, rows) = (ow + 32, oh + 8);
            let mut padded = vec![0u8; stride * rows * 3 / 2];
            for y in 0..oh {
                padded[y * stride..][..ow].copy_from_slice(&nv12[y * ow..][..ow]);
            }
            for y in 0..oh / 2 {
                padded[stride * rows + y * stride..][..ow]
                    .copy_from_slice(&nv12[ow * oh + y * ow..][..ow]);
            }
            let mut rgba = Vec::new();
            nv12_to_rgba(&padded, ow, oh, stride, rows, &mut rgba);
            assert_eq!(
                rgba,
                reference::nv12_to_rgba(&padded, ow, oh, stride, rows),
                "{ow}×{oh} back"
            );
        }
        // Planar YUV, 4:2:0 and 4:4:4, against the per-pixel formula.
        for i444 in [false, true] {
            let (w, h) = (34, 20);
            let (cw, ch) = if i444 { (w, h) } else { (w / 2, h / 2) };
            let (y, u, v) = (noise(w * h, 7), noise(cw * ch, 8), noise(cw * ch, 9));
            let mut rgba = Vec::new();
            planar_to_rgba([&y, &u, &v], [w, cw, cw], w, h, i444, &mut rgba);
            for (i, px) in rgba.chunks(4).enumerate() {
                let (x, row) = (i % w, i / w);
                let c = if i444 {
                    row * cw + x
                } else {
                    row / 2 * cw + x / 2
                };
                assert_eq!(
                    px,
                    reference::rgb(y[row * w + x], u[c], v[c]),
                    "pixel {x},{row}"
                );
            }
        }
    }

    /// How long the conversions take for a 1080p stream (run with
    /// `--ignored --nocapture`, in release).
    #[test]
    #[ignore]
    fn conversion_speed_at_1080p() {
        let time = |name: &str, f: &mut dyn FnMut()| {
            f();
            let t = Instant::now();
            for _ in 0..20 {
                f();
            }
            eprintln!(
                "{name}: {:.2} ms",
                t.elapsed().as_secs_f64() * 1000.0 / 20.0
            );
        };
        let bgra = noise(1920 * 1080 * 4, 1);
        let big = noise(3840 * 2160 * 4, 2);
        let mut nv12 = Vec::new();
        time("BGRA → NV12, 1080p, a pixel at a time", &mut || {
            nv12 = reference::bgra_to_nv12(&bgra, 1920, 1080, 1920 * 4, 1920, 1080)
        });
        time("BGRA → NV12, 1080p", &mut || {
            bgra_to_nv12(&bgra, 1920, 1080, 1920 * 4, 1920, 1080, &mut nv12)
        });
        time("BGRA → NV12, 4K scaled to 1080p", &mut || {
            bgra_to_nv12(&big, 3840, 2160, 3840 * 4, 1920, 1080, &mut nv12)
        });
        let mut rgba = Vec::new();
        time("NV12 → RGBA, 1080p, a pixel at a time", &mut || {
            rgba = reference::nv12_to_rgba(&nv12, 1920, 1080, 1920, 1080)
        });
        time("NV12 → RGBA, 1080p", &mut || {
            nv12_to_rgba(&nv12, 1920, 1080, 1920, 1080, &mut rgba)
        });
        let (y, u, v) = (
            noise(1920 * 1080, 3),
            noise(960 * 540, 4),
            noise(960 * 540, 5),
        );
        time("I420 → RGBA, 1080p", &mut || {
            planar_to_rgba([&y, &u, &v], [1920, 960, 960], 1920, 1080, false, &mut rgba)
        });
    }

    #[test]
    fn colours_survive_the_round_trip() {
        // Flat colour blocks: BGRA → NV12 → RGBA stays within a few levels.
        let colours = [
            [30u8, 60, 200],
            [250, 250, 250],
            [10, 10, 10],
            [200, 120, 40],
        ];
        let (w, h) = (8, 8);
        for [r, g, b] in colours {
            let bgra: Vec<u8> = (0..w * h).flat_map(|_| [b, g, r, 255]).collect();
            let mut nv12 = Vec::new();
            bgra_to_nv12(&bgra, w, h, w * 4, w, h, &mut nv12);
            let mut rgba = Vec::new();
            nv12_to_rgba(&nv12, w, h, w, h, &mut rgba);
            for px in rgba.chunks(4) {
                for (got, want) in px[..3].iter().zip([r, g, b]) {
                    assert!(
                        (*got as i32 - want as i32).abs() <= 3,
                        "{px:?} vs {:?}",
                        [r, g, b]
                    );
                }
            }
        }
    }

    #[test]
    fn chunk_size_and_fps_bitrate_scale_cleanly() {
        assert_eq!(chunk_plaintext_size(0, 65_503), 65_503);
        assert_eq!(chunk_plaintext_size(40_000, 65_503), 65_503);
        assert_eq!(chunk_plaintext_size(25_000, 65_503), 32_768);
        assert_eq!(chunk_plaintext_size(8_000, 65_503), 16_384);
        assert_eq!(chunk_plaintext_size(5_000, 65_503), 8_192);
        assert_eq!(chunk_plaintext_size(2_500, 65_503), 4_096);
        assert_eq!(chunk_plaintext_size(1_000, 65_503), 2_048);
        let b30 = bitrate_kbps_for_fps(1920, 1080, 0.67, "hevc", true, 30);
        let b120 = bitrate_kbps_for_fps(1920, 1080, 0.67, "hevc", true, 120);
        let b240 = bitrate_kbps_for_fps(1920, 1080, 0.67, "hevc", true, 240);
        assert_eq!(b30, bitrate_kbps(1920, 1080, 0.67, "hevc", true));
        assert!(b120 > b30 && b240 >= b120 && b240 <= b30 * 2);
    }

    #[test]
    fn delivery_control_caps_bitrate_on_queue_growth_and_recovers_cleanly() {
        let mut dc = DeliveryControl::default();
        let t0 = Instant::now();
        // Establish 40 ms baseline RTT on a 10 Mbps stream.
        dc.on_probe(40);
        dc.on_tick(t0 + Duration::from_secs(1), 10_000, 30, 0);
        assert_eq!(dc.cap_kbps(), None);
        assert_eq!(dc.queue_ms(), 0);

        // Simulate 6 Mbps actual delivered goodput while queue grows to +85 ms.
        for i in 1..=10u32 {
            let sent = t0 + Duration::from_secs(1) + Duration::from_millis(u64::from(i) * 30);
            dc.on_send(i, 22_500, sent); // ~6 Mbps at 30ms spacing
            dc.on_ack(i, sent + Duration::from_millis(125)); // 85 ms excess over 40 ms RTT
        }
        assert!(dc.goodput_kbps().is_some());
        dc.on_probe(125); // +85 ms excess
        dc.on_tick(t0 + Duration::from_secs(2), 10_000, 30, 0);
        // Moderate excess requires 2 consecutive ticks so single jitter spikes do not cut.
        assert_eq!(dc.cap_kbps(), None);
        dc.on_probe(125);
        dc.on_tick(t0 + Duration::from_secs(3), 10_000, 30, 0);
        let capped = dc.cap_kbps().expect("sustained queue must cap bitrate");
        assert!(
            (250..10_000).contains(&capped),
            "expected cap below 10_000, got {capped}"
        );

        // A single clean probe on a still screen cannot change the cap.
        dc.on_probe(40);
        dc.on_tick(t0 + Duration::from_secs(4), 10_000, 0, 0);
        assert_eq!(dc.cap_kbps(), Some(capped));

        // Clean active streaming grows cap back smoothly and eventually uncaps.
        for s in 5..30u64 {
            dc.on_probe(42);
            dc.on_tick(t0 + Duration::from_secs(s), 10_000, 30, 0);
        }
        assert_eq!(dc.cap_kbps(), None);
    }

    #[test]
    fn delivery_control_room_enforces_byte_and_age_budgets_without_deadlocking() {
        let mut dc = DeliveryControl::default();
        let t0 = Instant::now();
        dc.on_probe(40);
        // Empty pipe always grants room even for a single large keyframe.
        assert!(dc.room(60, 2_000, 0, t0) >= IN_FLIGHT);
        // Push 100 KiB into flight on a 2 Mbps / 40 ms link (budget = 32 KiB):
        // room drops to 0 before capture grabs another frame.
        dc.on_send(1, 100 << 10, t0);
        assert_eq!(dc.room(60, 2_000, 0, t0 + Duration::from_millis(10)), 0);
        // Acknowledging frame 1 immediately restores room.
        dc.on_ack(1, t0 + Duration::from_millis(45));
        assert!(dc.room(60, 2_000, 0, t0 + Duration::from_millis(45)) >= IN_FLIGHT);
    }

    #[test]
    fn delivery_control_fast_tick_and_multistream_pacing() {
        let mut dc = DeliveryControl::default();
        let t0 = Instant::now();
        dc.on_unbiased_rtt(20);
        assert_eq!(dc.min_rtt_ms(), 20);
        // No writer pacing until the link shows congestion.
        assert_eq!(dc.pacing_kbps(80_000), 0);
        assert_eq!(dc.pacing_kbps(4_000), 0);

        // Two multi-display streams share aggregate byte/age tracking cleanly.
        dc.on_send_stream(0, 1, 20 << 10, t0);
        dc.on_send_stream(1, 1, 20 << 10, t0 + Duration::from_millis(5));
        assert_eq!(dc.room(60, 2_000, 0, t0 + Duration::from_millis(10)), 0);

        // Severe queue age at +130 ms (excess 110 ms >= 85 ms) triggers a fast cut
        // immediately without waiting 1 second.
        assert!(dc.on_fast_tick(t0 + Duration::from_millis(130), 4_000, 32 << 10, 8 << 10));
        assert!(dc.cap_kbps().is_some_and(|c| c < 4_000));
        assert!(dc.is_congested());
        assert_eq!(dc.pacing_kbps(4_000), dc.apply_cap(4_000) * 5 / 4);

        // Independent per-stream acks drain each stream without dropping the other.
        dc.on_ack_stream(1, 1, t0 + Duration::from_millis(135));
        assert_eq!(dc.oldest_inflight_ms(t0 + Duration::from_millis(140)), 140);
        dc.on_ack_stream(0, 1, t0 + Duration::from_millis(145));
        assert_eq!(dc.oldest_inflight_ms(t0 + Duration::from_millis(145)), 0);

        // Path change resets stale baseline and congestion cap cleanly.
        dc.on_path_change();
        assert_eq!(dc.cap_kbps(), None);
        assert_eq!(dc.min_rtt_ms(), 0);
    }

    /// One large update on a mostly still 1080p desktop must not set the
    /// bandwidth estimate for the rest of the session.
    #[test]
    fn desktop_burst_does_not_ratchet_down_the_encoder() {
        let mut dc = DeliveryControl::default();
        let start = Instant::now();
        let desired = bitrate_kbps(1920, 1080, BALANCED, "av1", false);
        dc.on_probe(32);
        for i in 0..8 {
            let sent = start + Duration::from_millis(200 * i);
            dc.on_send(i as u32, 2_400, sent);
            dc.on_ack(i as u32, sent + Duration::from_millis(32));
        }
        // A screen change after those small updates. The same frame is still
        // waiting at the 80 ms checks and at the one-second check.
        let sent = start + Duration::from_secs(2);
        dc.on_send(8, 86 << 10, sent);
        for tick in 1..=20 {
            let at = sent + Duration::from_millis(tick * 80);
            dc.on_fast_tick(at, desired, 86 << 10, 0);
            if tick == 13 {
                dc.on_probe(32);
                dc.on_tick(at, desired, 1, 86 << 10);
            }
        }
        dc.on_ack(8, sent + Duration::from_millis(1650));
        dc.on_tick(sent + Duration::from_secs(2), desired, 0, 0);
        let target = dc.apply_cap(desired);
        assert_eq!(
            target, desired,
            "one delayed picture cannot set a new bitrate"
        );
        assert!(dc.room(30, target, 0, sent + Duration::from_secs(2)) > 0);
    }

    /// A saturated path may complete just one picture per second. Repeated
    /// late pictures must lower the load, then fresh clean probes release it.
    #[test]
    fn desktop_slow_individual_frames_reduce_load_and_recover() {
        let mut dc = DeliveryControl::default();
        let start = Instant::now();
        dc.on_probe(32);
        for i in 0..3 {
            let sent = start + Duration::from_secs(i);
            dc.on_send(i as u32, 86 << 10, sent);
            dc.on_ack(i as u32, sent + Duration::from_millis(750));
            dc.on_probe(32);
            dc.on_tick(sent + Duration::from_secs(1), 2_000, 1, 0);
            assert_eq!(dc.cap_kbps().is_some(), i > 0);
        }
        for second in 4..=10 {
            dc.on_probe(32);
            dc.on_tick(start + Duration::from_secs(second), 2_000, 0, 0);
        }
        assert_eq!(dc.apply_cap(2_000), 2_000);
        assert!(!dc.is_congested());
    }

    /// At low frame rates, the next frame can be in flight at every tick
    /// even though every acknowledgement arrives exactly one RTT later.
    #[test]
    fn long_session_clean_acks_release_the_cap_with_a_frame_in_flight() {
        let mut dc = DeliveryControl::default();
        let start = Instant::now();
        let stream = VideoStart {
            width: 1920,
            height: 1080,
            codec: "av1".into(),
            ..Default::default()
        };
        let target = bitrate_kbps(1920, 1080, BALANCED, "av1", false);
        dc.on_probe(20);
        for n in 0..12 {
            let sent = start + Duration::from_secs(n);
            dc.on_send(n as u32, 12_000, sent);
            dc.on_ack(n as u32, sent + Duration::from_millis(750));
            dc.on_probe(20);
            dc.on_tick(sent + Duration::from_secs(1), target, 1, 0);
        }
        let capped = dc.apply_cap(target);
        let fps = |dc: &DeliveryControl| dc.fps_cap(30, Some(&stream), Preset::Balanced);
        let slow = fps(&dc);
        assert!(capped < target && slow < 30);
        let first = start + Duration::from_millis(12_990);
        dc.on_send(12, 1_000, first);
        dc.on_probe(20);
        dc.on_tick(first + Duration::from_millis(10), target, 1, 0);
        assert_eq!(dc.apply_cap(target), capped);
        let mut recovered = None;
        for n in 0..240 {
            let sent = first + Duration::from_millis(n * 500);
            dc.on_ack(12 + n as u32, sent + Duration::from_millis(20));
            dc.on_send(13 + n as u32, 1_000, sent + Duration::from_millis(500));
            if n % 2 == 1 {
                dc.on_probe(20);
                dc.on_tick(sent + Duration::from_millis(510), target, 2, 0);
                assert_eq!(dc.queue_ms(), 0);
                if dc.cap_kbps().is_none() {
                    recovered.get_or_insert(n / 2 + 1);
                }
            }
        }
        eprintln!(
            "20 ms RTT, 120 clean seconds: {capped} -> {} kbit/s, {slow} -> {} fps, recovery at {recovered:?} s",
            dc.apply_cap(target),
            fps(&dc)
        );
        assert_eq!((dc.apply_cap(target), fps(&dc)), (target, 30));
        assert_eq!(dc.pacing_kbps(target), 0);
    }

    /// Delayed and duplicate acknowledgements around the u32 wire counter
    /// wrap must not release a newer frame or stall the following window.
    #[test]
    fn long_session_cumulative_ack_wrap_keeps_the_window_bounded() {
        let mut dc = DeliveryControl::default();
        let sent = Instant::now() + Duration::from_secs(60 * 86400);
        let ack = sent + Duration::from_millis(20);
        dc.on_probe(20);
        for n in [u32::MAX - 1, u32::MAX, 0] {
            dc.on_send(n, 1000, sent);
        }
        let room = |dc: &DeliveryControl| dc.room(30, 2_000, 0, ack);
        dc.on_ack(u32::MAX - 2, ack);
        assert_eq!(room(&dc), 0);
        dc.on_ack(u32::MAX, ack);
        assert_eq!(room(&dc), 2);
        dc.on_ack(u32::MAX - 1, ack);
        dc.on_ack(u32::MAX, ack);
        assert_eq!(room(&dc), 2);
        dc.on_ack(0, ack);
        assert_eq!(room(&dc), IN_FLIGHT);
    }

    /// Multiple checks of one stalled batch can only make one cut. A fresh
    /// batch can reduce the rate again if the link is still overloaded.
    #[test]
    fn desktop_congestion_requires_new_feedback_for_each_cut() {
        let mut dc = DeliveryControl::default();
        let start = Instant::now();
        dc.on_probe(32);
        for batch in 0..2u32 {
            let sent = start + Duration::from_secs(2 * u64::from(batch));
            dc.on_send(2 * batch, 12_000, sent);
            dc.on_send(2 * batch + 1, 12_000, sent + Duration::from_millis(16));
            let before = dc.apply_cap(4_000);
            dc.on_fast_tick(sent + Duration::from_millis(160), 4_000, 0, 0);
            let cut = dc.apply_cap(4_000);
            assert!(cut < before && cut >= before * 3 / 4);
            for tick in 3..=20 {
                let at = sent + Duration::from_millis(tick * 80);
                dc.on_fast_tick(at, 4_000, 0, 0);
                if tick == 13 {
                    dc.on_tick(at, 4_000, 2, 0);
                }
            }
            dc.on_ack(2 * batch + 1, sent + Duration::from_millis(1700));
            assert_eq!(dc.apply_cap(4_000), cut, "one delayed batch");
        }
    }

    /// Leaving Faster must restore native pixels immediately. Repeated slow
    /// seconds must not downscale the other presets or a fixed size.
    #[test]
    fn desktop_resolution_keeps_1080p_and_honours_explicit_720p() {
        let mut ar = AutoResolution::default();
        for preset in [Preset::Balanced, Preset::Sharper, Preset::Custom] {
            ar.reset(Preset::Faster);
            for _ in 0..8 {
                ar.on_second(Size::Auto, 1080, 370, true, 15);
            }
            assert_eq!(ar.effective(Size::Auto), Size::Max(720));
            ar.reset(preset);
            for short in [1080, 1440, 2160] {
                for _ in 0..30 {
                    assert!(!ar.on_second(Size::Auto, short, 370, true, 15));
                }
            }
            let expected = if preset == Preset::Custom {
                Size::Auto
            } else {
                Size::Native
            };
            assert_eq!(ar.effective(Size::Auto), expected);
            assert_eq!(ar.effective(Size::Max(720)), Size::Max(720));
        }
    }

    /// Frame budgets favour detail under pressure, but never raise a viewer
    /// cap or apply a congestion limit to a clean desktop.
    #[test]
    fn desktop_detail_trades_frame_rate_before_pixels() {
        let start = VideoStart {
            width: 1920,
            height: 1080,
            codec: "av1".into(),
            ..Default::default()
        };
        let mut dc = DeliveryControl::default();
        let cap = |dc: &DeliveryControl, fps, preset| dc.fps_cap(fps, Some(&start), preset);
        assert_eq!(cap(&dc, 60, Preset::Sharper), 60);
        let now = Instant::now();
        dc.on_probe(32);
        dc.on_send(1, 3000, now);
        dc.on_send(2, 3000, now);
        assert!(dc.on_fast_tick(now + Duration::from_millis(140), 1200, 0, 0));
        assert_eq!(cap(&dc, 60, Preset::Faster), 60);
        let balanced = cap(&dc, 60, Preset::Balanced);
        assert!((5..30).contains(&balanced));
        assert!(cap(&dc, 60, Preset::Sharper) < balanced);
        assert_eq!(cap(&dc, 2, Preset::Sharper), 2);
    }

    /// Delayed replies from an old route release room without training the
    /// new link or providing spurious feedback to the rate controller.
    #[test]
    fn desktop_old_path_frames_still_need_acks() {
        let now = Instant::now();
        let mut dc = DeliveryControl::default();
        dc.on_probe(32);
        dc.on_send(1, 96 << 10, now);
        dc.on_path_change();
        dc.on_probe(40);
        let late = now + Duration::from_secs(8);
        assert_eq!(dc.room(30, 2_000, 0, late), 0);
        dc.on_ack(1, late);
        dc.on_tick(late, 2_000, 10, 0);
        assert!(dc.room(30, 2_000, 0, late) > 0);
        assert_eq!(dc.queue_ms(), 0);
        assert_eq!(dc.cap_kbps(), None);
    }

    #[test]
    fn auto_resolution_steps_down_and_recovers_with_hysteresis() {
        let mut ar = AutoResolution::default();
        ar.reset(Preset::Faster);
        assert_eq!(ar.effective(Size::Auto), Size::Auto);
        assert_eq!(ar.effective(Size::Max(1080)), Size::Max(1080));

        // Explicit non-Auto choice is never overridden.
        for _ in 0..12 {
            assert!(!ar.on_second(Size::Max(1080), 1080, 400, true, 15));
        }

        // Only Faster may trade a 1080p picture for frame rate.
        let mut changed = false;
        for _ in 0..8 {
            changed = ar.on_second(Size::Auto, 1080, 500, true, 1);
        }
        assert!(changed);
        assert_eq!(ar.effective(Size::Auto), Size::Max(720));

        // The smaller picture can only ask for Faster's 720p target.
        let mut restored = false;
        for _ in 0..20 {
            restored = ar.on_second(Size::Auto, 720, 500, false, 30);
        }
        assert!(restored);
        assert_eq!(ar.effective(Size::Auto), Size::Auto);
        // There is no 1440p or 2160p image to recover on this display.
        for _ in 0..60 {
            assert!(!ar.on_second(Size::Auto, 1080, 1_036, false, 30));
        }
    }
}
