//! Pure-Rust ISO/IEC 14496-3 AAC-ELD (`AOT 39`, 48 kHz stereo, 480-sample)
//! software decoder for Apple High Performance Screen Sharing system audio.
//!
//! Used on Windows (where Media Foundation's stock AAC MFT rejects `AOT 39`),
//! Android, and Linux when system `libavcodec` is unavailable.
//!
//! Static Huffman, scale-factor band, and low-delay synthesis window tables live
//! in `aac_eld_tables.rs` (extracted from FFmpeg `libavcodec/aactab.c`,
//! LGPL-2.1+, compatible with AGPL-3.0-only).

use std::f32::consts::PI;
use std::sync::OnceLock;

use crate::aac_eld_tables::{
    CB1_BITS, CB1_CODES, CB2_BITS, CB2_CODES, CB3_BITS, CB3_CODES, CB4_BITS, CB4_CODES, CB5_BITS,
    CB5_CODES, CB6_BITS, CB6_CODES, CB7_BITS, CB7_CODES, CB8_BITS, CB8_CODES, CB9_BITS, CB9_CODES,
    CB10_BITS, CB10_CODES, CB11_BITS, CB11_CODES, ELD_WINDOW_480, SF_BITS, SF_CODES,
    SWB_OFFSET_480_48,
};

/// Frame length per channel for Apple Screen Sharing AAC-ELD (10 ms at 48 kHz).
pub const FRAME_LEN: usize = 480;
/// Stereo channel count.
pub const CHANNELS: usize = 2;
/// Number of scale-factor bands in a 480-sample 48 kHz frame.
const NUM_SWB: usize = SWB_OFFSET_480_48.len() - 1;
/// Special codebook numbers per ISO/IEC 14496-3 Table 4.109.
const ZERO_BT: u8 = 0;
const ESC_BT: u8 = 11;
const NOISE_BT: u8 = 13;
const INTENSITY_BT2: u8 = 14;
const INTENSITY_BT: u8 = 15;
/// Maximum TNS filter order for non-MAIN profiles.
const TNS_MAX_ORDER: usize = 12;
/// Maximum TNS filters per long window (2-bit `n_filt`).
const TNS_MAX_FILTERS: usize = 3;
/// Maximum TNS bands for 48 kHz 480-sample LD/ELD (`ff_tns_max_bands_480[3]`).
const TNS_MAX_BANDS_480_48: usize = 35;

/// MSB-first bit reader over a single raw AAC-ELD access unit.
struct BitReader<'a> {
    data: &'a [u8],
    bit_pos: usize,
}

impl<'a> BitReader<'a> {
    /// Creates a bit reader starting at bit 0 of `data`.
    fn new(data: &'a [u8]) -> Self {
        Self { data, bit_pos: 0 }
    }

    /// Returns the number of unread bits remaining in the buffer.
    fn bits_left(&self) -> usize {
        self.data
            .len()
            .saturating_mul(8)
            .saturating_sub(self.bit_pos)
    }

    /// Reads a single bit (0 or 1), returning `Err` on end-of-buffer.
    fn read_bit(&mut self) -> Result<u32, String> {
        if self.bit_pos >= self.data.len() * 8 {
            return Err("AAC-ELD bitstream truncated".into());
        }
        let byte = self.data[self.bit_pos >> 3];
        let shift = 7 - (self.bit_pos & 7);
        self.bit_pos += 1;
        Ok(u32::from((byte >> shift) & 1))
    }

    /// Reads `n` bits (0..=24) MSB-first as a `u32`.
    fn read_bits(&mut self, n: u8) -> Result<u32, String> {
        if n == 0 {
            return Ok(0);
        }
        if usize::from(n) > self.bits_left() {
            return Err("AAC-ELD bitstream truncated".into());
        }
        let mut val = 0u32;
        for _ in 0..n {
            val = (val << 1) | self.read_bit()?;
        }
        Ok(val)
    }
}

/// Binary-trie node for canonical Huffman decoding.
#[derive(Clone, Copy)]
struct HuffNode {
    /// Child node indices (`>= 0`) or decoded symbol (`< 0`, stored as `!(sym as i32)`).
    child: [i32; 2],
}

/// Prefix-tree Huffman table supporting arbitrary codeword bit lengths up to 32.
struct HuffTable {
    nodes: Vec<HuffNode>,
}

impl HuffTable {
    /// Builds a prefix tree from parallel codeword and bit-length slices.
    /// Inputs: `codes` — right-aligned codewords; `bits` — bit lengths (`0` entries skipped).
    fn build(codes: &[u32], bits: &[u8]) -> Self {
        let mut nodes = vec![HuffNode { child: [0, 0] }];
        for (sym, (&code, &len)) in codes.iter().zip(bits.iter()).enumerate() {
            if len == 0 {
                continue;
            }
            let mut cur = 0usize;
            for shift in (1..len).rev() {
                let bit = ((code >> shift) & 1) as usize;
                let next = nodes[cur].child[bit];
                if next == 0 {
                    let idx = nodes.len() as i32;
                    nodes.push(HuffNode { child: [0, 0] });
                    nodes[cur].child[bit] = idx;
                    cur = idx as usize;
                } else {
                    cur = next as usize;
                }
            }
            let last_bit = (code & 1) as usize;
            nodes[cur].child[last_bit] = !(sym as i32);
        }
        Self { nodes }
    }

    /// Builds a prefix tree from `u16` spectral codewords and `u8` bit lengths.
    fn build_u16(codes: &[u16], bits: &[u8]) -> Self {
        let wide: Vec<u32> = codes.iter().map(|&c| u32::from(c)).collect();
        Self::build(&wide, bits)
    }

    /// Decodes one symbol from `br`, returning `Err` on invalid prefix or EOF.
    fn decode(&self, br: &mut BitReader<'_>) -> Result<usize, String> {
        let mut cur = 0usize;
        loop {
            let bit = br.read_bit()? as usize;
            let next = self.nodes[cur].child[bit];
            if next < 0 {
                return Ok((!next) as usize);
            }
            if next == 0 {
                return Err("AAC-ELD invalid Huffman codeword".into());
            }
            cur = next as usize;
        }
    }
}

/// Precomputed Huffman tables and 480-point inverse half-MDCT cosine matrix.
struct Tables {
    sf: HuffTable,
    cb: [HuffTable; 11],
    /// Precomputed `cos(pi / 480 * (n + 0.5 + 240) * (k + 0.5)) * (1.0 / 480.0)`
    /// laid out row-major `[n * 480 + k]` for cache-friendly inner dot products.
    mdct_cos: Vec<f32>,
}

/// Returns the lazily initialized static AAC-ELD lookup tables.
fn tables() -> &'static Tables {
    static TABLES: OnceLock<Tables> = OnceLock::new();
    TABLES.get_or_init(|| {
        let sf = HuffTable::build(&SF_CODES, &SF_BITS);
        let cb = [
            HuffTable::build_u16(&CB1_CODES, &CB1_BITS),
            HuffTable::build_u16(&CB2_CODES, &CB2_BITS),
            HuffTable::build_u16(&CB3_CODES, &CB3_BITS),
            HuffTable::build_u16(&CB4_CODES, &CB4_BITS),
            HuffTable::build_u16(&CB5_CODES, &CB5_BITS),
            HuffTable::build_u16(&CB6_CODES, &CB6_BITS),
            HuffTable::build_u16(&CB7_CODES, &CB7_BITS),
            HuffTable::build_u16(&CB8_CODES, &CB8_BITS),
            HuffTable::build_u16(&CB9_CODES, &CB9_BITS),
            HuffTable::build_u16(&CB10_CODES, &CB10_BITS),
            HuffTable::build_u16(&CB11_CODES, &CB11_BITS),
        ];
        // FFmpeg `MDCT_INIT(..., 480, 1.0/480)` uses `scale_float = (1.0/480.0) / 32768.0`
        // because FFmpeg's `dequant_scalefactors` keeps PCM at 16-bit full scale (32768).
        // We divide by `32768.0` here so output is directly normalized `f32` in `[-1.0, 1.0]`.
        let scale = (1.0f64 / (FRAME_LEN as f64)) / 32768.0;
        let half_n = (FRAME_LEN / 2) as f64;
        let mut mdct_cos = Vec::with_capacity(FRAME_LEN * FRAME_LEN);
        for n in 0..FRAME_LEN {
            let angle_n = std::f64::consts::PI / (FRAME_LEN as f64) * (n as f64 + 0.5 + half_n);
            for k in 0..FRAME_LEN {
                let c = (angle_n * (k as f64 + 0.5)).cos() * scale;
                mdct_cos.push(c as f32);
            }
        }
        Tables { sf, cb, mdct_cos }
    })
}

/// Decoded Temporal Noise Shaping filter set for one long window.
#[derive(Default)]
struct TnsData {
    present: bool,
    n_filt: usize,
    length: [usize; TNS_MAX_FILTERS],
    order: [usize; TNS_MAX_FILTERS],
    direction: [bool; TNS_MAX_FILTERS],
    lpc: [[f32; TNS_MAX_ORDER]; TNS_MAX_FILTERS],
}

/// Per-channel synthesis state (overlap-add history and per-frame working buffers).
struct ChannelState {
    max_sfb: usize,
    band_type: [u8; NUM_SWB],
    sf_idx: [i32; NUM_SWB],
    sf: [f32; NUM_SWB],
    tns: TnsData,
    coeffs: [f32; FRAME_LEN],
    output: [f32; FRAME_LEN],
    /// Overlap-add history of the 3 previous half-IMDCT outputs (`3 * 480` samples).
    saved: [f32; 3 * FRAME_LEN],
    /// Simple deterministic PRNG state for Perceptual Noise Substitution (codebook 13).
    pns_seed: u32,
}

impl ChannelState {
    /// Creates a zero-initialized channel synthesis state with a non-zero PNS seed.
    fn new(seed: u32) -> Self {
        Self {
            max_sfb: 0,
            band_type: [0; NUM_SWB],
            sf_idx: [0; NUM_SWB],
            sf: [0.0; NUM_SWB],
            tns: TnsData::default(),
            coeffs: [0.0; FRAME_LEN],
            output: [0.0; FRAME_LEN],
            saved: [0.0; 3 * FRAME_LEN],
            pns_seed: seed,
        }
    }

    /// Generates the next deterministic pseudo-random `f32` in `[-1.0, 1.0]` for PNS.
    fn next_pns(&mut self) -> f32 {
        self.pns_seed = self
            .pns_seed
            .wrapping_mul(1_664_525)
            .wrapping_add(1_013_904_223);
        let signed = self.pns_seed as i32;
        (signed as f32) * (1.0 / (i32::MAX as f32))
    }
}

/// Software ISO/IEC 14496-3 AAC-ELD (`AOT 39`, 48 kHz stereo, 480-sample) decoder.
pub struct Decoder {
    ch: [ChannelState; CHANNELS],
    ms_mask: [bool; NUM_SWB],
    buf_mdct: [f32; FRAME_LEN],
}

impl Decoder {
    /// Creates a new stereo 48 kHz 480-sample AAC-ELD software decoder.
    pub fn new() -> Result<Self, String> {
        let _ = tables();
        Ok(Self {
            ch: [
                ChannelState::new(0x1f2e_3d4c),
                ChannelState::new(0x5a6b_7c8d),
            ],
            ms_mask: [false; NUM_SWB],
            buf_mdct: [0.0; FRAME_LEN],
        })
    }

    /// Decodes one raw AAC-ELD CPE access unit into interleaved stereo `f32` PCM (`[-1.0, 1.0]`).
    /// Inputs: `packet` — raw AAC-ELD access unit bytes; `pcm` — reused output buffer.
    /// Returns: number of stereo sample frames decoded (`480` on success, `0` on empty packet).
    pub fn decode(&mut self, packet: &[u8], pcm: &mut Vec<f32>) -> Result<usize, String> {
        pcm.clear();
        if packet.is_empty() {
            return Ok(0);
        }
        let mut br = BitReader::new(packet);

        // AOT_ER_AAC_ELD CPE: `common_window` is implicitly 1, and there is no
        // 4-bit element_instance_tag prefix.
        let max_sfb = br.read_bits(6)? as usize;
        if max_sfb > NUM_SWB {
            return Err(format!("AAC-ELD max_sfb {max_sfb} exceeds {NUM_SWB}"));
        }
        self.ch[0].max_sfb = max_sfb;
        self.ch[1].max_sfb = max_sfb;

        let ms_present = br.read_bits(2)?;
        if ms_present == 3 {
            return Err("AAC-ELD reserved ms_present=3".into());
        }
        self.ms_mask.fill(false);
        if ms_present == 1 {
            for slot in self.ms_mask.iter_mut().take(max_sfb) {
                *slot = br.read_bit()? != 0;
            }
        } else if ms_present == 2 {
            self.ms_mask[..max_sfb].fill(true);
        }

        decode_ics(&mut br, &mut self.ch[0])?;
        decode_ics(&mut br, &mut self.ch[1])?;

        if ms_present != 0 {
            apply_mid_side_stereo(&mut self.ch, &self.ms_mask, max_sfb);
        }
        apply_intensity_stereo(&mut self.ch, &self.ms_mask, ms_present != 0, max_sfb);

        for c in 0..CHANNELS {
            if self.ch[c].tns.present {
                apply_tns(&mut self.ch[c]);
            }
            imdct_and_windowing_eld(&mut self.ch[c], &mut self.buf_mdct);
        }

        pcm.resize(FRAME_LEN * CHANNELS, 0.0);
        for i in 0..FRAME_LEN {
            pcm[i * 2] = self.ch[0].output[i].clamp(-1.0, 1.0);
            pcm[i * 2 + 1] = self.ch[1].output[i].clamp(-1.0, 1.0);
        }
        Ok(FRAME_LEN)
    }
}

/// Decodes one Individual Channel Stream (ICS) under `AOT_ER_AAC_ELD` (`common_window = true`).
fn decode_ics(br: &mut BitReader<'_>, ch: &mut ChannelState) -> Result<(), String> {
    let global_gain = br.read_bits(8)? as i32;
    decode_band_types(br, ch)?;
    decode_scalefactors(br, ch, global_gain)?;
    dequant_scalefactors(ch);

    // ELD omits `pulse_present` and `gain_control`; `tns_present` is read before
    // TNS data (and with `er_syntax = true`, TNS payload follows immediately).
    ch.tns = TnsData::default();
    ch.tns.present = br.read_bit()? != 0;
    if ch.tns.present {
        decode_tns(br, &mut ch.tns)?;
    }

    decode_spectrum_and_dequant(br, ch)
}

/// Decodes section codebook assignments for `0..max_sfb`.
fn decode_band_types(br: &mut BitReader<'_>, ch: &mut ChannelState) -> Result<(), String> {
    ch.band_type.fill(ZERO_BT);
    let mut idx = 0usize;
    while idx < ch.max_sfb {
        let sect_cb = br.read_bits(4)? as u8;
        if sect_cb == 12 {
            return Err("AAC-ELD reserved codebook 12".into());
        }
        let mut sect_len = 0usize;
        loop {
            let incr = br.read_bits(5)? as usize;
            sect_len += incr;
            if incr < 31 {
                break;
            }
            if idx + sect_len > ch.max_sfb {
                return Err("AAC-ELD section length exceeds max_sfb".into());
            }
        }
        if idx + sect_len > ch.max_sfb {
            return Err("AAC-ELD section length exceeds max_sfb".into());
        }
        ch.band_type[idx..(idx + sect_len)].fill(sect_cb);
        idx += sect_len;
    }
    Ok(())
}

/// Decodes differential Huffman scale factors, PNS noise energies, and IS positions.
fn decode_scalefactors(
    br: &mut BitReader<'_>,
    ch: &mut ChannelState,
    global_gain: i32,
) -> Result<(), String> {
    let sf_tab = &tables().sf;
    let mut offset_sf = global_gain;
    let mut offset_noise = global_gain - 90;
    let mut offset_is = 0i32;
    let mut noise_flag = true;

    ch.sf_idx.fill(0);
    for sfb in 0..ch.max_sfb {
        match ch.band_type[sfb] {
            ZERO_BT => ch.sf_idx[sfb] = 0,
            INTENSITY_BT | INTENSITY_BT2 => {
                let diff = sf_tab.decode(br)? as i32 - 60;
                offset_is += diff;
                ch.sf_idx[sfb] = offset_is.clamp(-155, 100);
            }
            NOISE_BT => {
                let diff = if noise_flag {
                    noise_flag = false;
                    br.read_bits(9)? as i32 - 256
                } else {
                    sf_tab.decode(br)? as i32 - 60
                };
                offset_noise += diff;
                ch.sf_idx[sfb] = offset_noise.clamp(-100, 155);
            }
            _ => {
                let diff = sf_tab.decode(br)? as i32 - 60;
                offset_sf += diff;
                if !(0..=255).contains(&offset_sf) {
                    return Err(format!("AAC-ELD scalefactor {offset_sf} out of range"));
                }
                ch.sf_idx[sfb] = offset_sf;
            }
        }
    }
    Ok(())
}

/// Converts integer scale-factor indices into floating-point multipliers.
fn dequant_scalefactors(ch: &mut ChannelState) {
    for sfb in 0..ch.max_sfb {
        let bt = ch.band_type[sfb];
        if bt == ZERO_BT {
            ch.sf[sfb] = 0.0;
        } else if bt == INTENSITY_BT || bt == INTENSITY_BT2 {
            // Intensity stereo gain: `0.5^(0.25 * is_position) = 2^(-0.25 * is_position)`.
            ch.sf[sfb] = 2.0f32.powf(-0.25 * (ch.sf_idx[sfb] as f32));
        } else if bt == NOISE_BT {
            // PNS noise energy does not subtract 100 (FFmpeg `sfo = clipped_offset`).
            ch.sf[sfb] = -2.0f32.powf(0.25 * (ch.sf_idx[sfb] as f32));
        } else {
            // Standard spectral scale factor: `-2^(0.25 * (sf_idx - 100))` (matches FFmpeg).
            ch.sf[sfb] = -2.0f32.powf(0.25 * ((ch.sf_idx[sfb] - 100) as f32));
        }
    }
}

/// Decodes Temporal Noise Shaping (TNS) parameters and computes LPC coefficients.
fn decode_tns(br: &mut BitReader<'_>, tns: &mut TnsData) -> Result<(), String> {
    let n_filt = br.read_bits(2)? as usize;
    tns.n_filt = n_filt;
    if n_filt == 0 {
        return Ok(());
    }
    let coef_res = br.read_bit()? as usize;
    let iqfac = ((1 << (coef_res + 2)) as f32 - 0.5) / (PI / 2.0);
    let iqfac_m = ((1 << (coef_res + 2)) as f32 + 0.5) / (PI / 2.0);

    for filt in 0..n_filt {
        tns.length[filt] = br.read_bits(6)? as usize;
        let order = br.read_bits(5)? as usize;
        if order > TNS_MAX_ORDER {
            return Err(format!("AAC-ELD TNS order {order} exceeds {TNS_MAX_ORDER}"));
        }
        tns.order[filt] = order;
        if order == 0 {
            continue;
        }
        tns.direction[filt] = br.read_bit()? != 0;
        let coef_compress = br.read_bit()? as usize;
        let coef_len = coef_res + 3 - coef_compress;
        let sign_bit = 1u32 << (coef_len - 1);
        let sign_mask = (1u32 << coef_len) - 1;

        let mut tmp = [0.0f32; TNS_MAX_ORDER];
        for slot in tmp.iter_mut().take(order) {
            let raw = br.read_bits(coef_len as u8)?;
            let signed = if (raw & sign_bit) != 0 {
                (raw | !sign_mask) as i32
            } else {
                raw as i32
            };
            let fac = if signed >= 0 { iqfac } else { iqfac_m };
            *slot = ((signed as f32) / fac).sin();
        }
        // Levinson-Durbin recursion: reflection coefficients `tmp` -> LPC `a`.
        let mut a = [0.0f32; TNS_MAX_ORDER + 1];
        let mut b = [0.0f32; TNS_MAX_ORDER + 1];
        a[0] = 1.0;
        for m in 1..=order {
            b[1..m].copy_from_slice(&a[1..m]);
            for i in 1..m {
                a[i] = b[i] + tmp[m - 1] * b[m - i];
            }
            a[m] = tmp[m - 1];
        }
        tns.lpc[filt][..order].copy_from_slice(&a[1..=order]);
    }
    Ok(())
}

/// Applies Temporal Noise Shaping all-pole filtering in-place to `ch.coeffs`.
fn apply_tns(ch: &mut ChannelState) {
    let mmm = ch.max_sfb.min(TNS_MAX_BANDS_480_48);
    if mmm == 0 {
        return;
    }
    let mut bottom = NUM_SWB;
    for filt in 0..ch.tns.n_filt {
        let top = bottom;
        bottom = top.saturating_sub(ch.tns.length[filt]);
        let order = ch.tns.order[filt];
        if order == 0 || bottom >= top {
            continue;
        }
        let start = usize::from(SWB_OFFSET_480_48[bottom.min(mmm)]);
        let end = usize::from(SWB_OFFSET_480_48[top.min(mmm)]).min(FRAME_LEN);
        if start >= end {
            continue;
        }
        let lpc = &ch.tns.lpc[filt][..order];
        if ch.tns.direction[filt] {
            for m in (start..end).rev() {
                let mut acc = ch.coeffs[m];
                let avail = (end - 1 - m).min(order);
                for i in 0..avail {
                    acc -= lpc[i] * ch.coeffs[m + 1 + i];
                }
                ch.coeffs[m] = acc;
            }
        } else {
            for m in start..end {
                let mut acc = ch.coeffs[m];
                let avail = (m - start).min(order);
                for i in 0..avail {
                    acc -= lpc[i] * ch.coeffs[m - 1 - i];
                }
                ch.coeffs[m] = acc;
            }
        }
    }
}

/// Decodes quantized spectral coefficients for all scale-factor bands and dequantizes them.
fn decode_spectrum_and_dequant(
    br: &mut BitReader<'_>,
    ch: &mut ChannelState,
) -> Result<(), String> {
    ch.coeffs.fill(0.0);
    let tab = tables();

    for sfb in 0..ch.max_sfb {
        let bt = ch.band_type[sfb];
        let start = usize::from(SWB_OFFSET_480_48[sfb]);
        let end = usize::from(SWB_OFFSET_480_48[sfb + 1]).min(FRAME_LEN);
        let sf = ch.sf[sfb];

        if bt == ZERO_BT || bt == INTENSITY_BT || bt == INTENSITY_BT2 {
            continue;
        }
        if bt == NOISE_BT {
            let mut energy = 0.0f32;
            for k in start..end {
                let v = ch.next_pns();
                ch.coeffs[k] = v;
                energy += v * v;
            }
            if energy > 0.0 {
                let scale = sf / energy.sqrt();
                for c in &mut ch.coeffs[start..end] {
                    *c *= scale;
                }
            }
            continue;
        }

        let cb_idx = (bt - 1) as usize;
        if cb_idx >= tab.cb.len() {
            return Err(format!("AAC-ELD invalid codebook {bt}"));
        }
        let huff = &tab.cb[cb_idx];

        match bt {
            // 4-tuple signed codebooks (base 3, offset -1).
            1 | 2 => {
                let mut k = start;
                while k + 3 < end {
                    let sym = huff.decode(br)?;
                    let w = (sym / 27) as i32 - 1;
                    let x = ((sym / 9) % 3) as i32 - 1;
                    let y = ((sym / 3) % 3) as i32 - 1;
                    let z = (sym % 3) as i32 - 1;
                    ch.coeffs[k] = dequant_val(w) * sf;
                    ch.coeffs[k + 1] = dequant_val(x) * sf;
                    ch.coeffs[k + 2] = dequant_val(y) * sf;
                    ch.coeffs[k + 3] = dequant_val(z) * sf;
                    k += 4;
                }
            }
            // 4-tuple unsigned codebooks (base 3, trailing sign bits for non-zero entries).
            3 | 4 => {
                let mut k = start;
                while k + 3 < end {
                    let sym = huff.decode(br)?;
                    let vals = [
                        (sym / 27) as i32,
                        ((sym / 9) % 3) as i32,
                        ((sym / 3) % 3) as i32,
                        (sym % 3) as i32,
                    ];
                    for (off, &v) in vals.iter().enumerate() {
                        let signed = if v != 0 && br.read_bit()? != 0 { -v } else { v };
                        ch.coeffs[k + off] = dequant_val(signed) * sf;
                    }
                    k += 4;
                }
            }
            // 2-tuple signed codebooks (base 9, offset -4).
            5 | 6 => {
                let mut k = start;
                while k + 1 < end {
                    let sym = huff.decode(br)?;
                    let y = (sym / 9) as i32 - 4;
                    let z = (sym % 9) as i32 - 4;
                    ch.coeffs[k] = dequant_val(y) * sf;
                    ch.coeffs[k + 1] = dequant_val(z) * sf;
                    k += 2;
                }
            }
            // 2-tuple unsigned codebooks (7..8 base 8, 9..10 base 13).
            7..=10 => {
                let dim = if bt <= 8 { 8usize } else { 13usize };
                let mut k = start;
                while k + 1 < end {
                    let sym = huff.decode(br)?;
                    let y = (sym / dim) as i32;
                    let z = (sym % dim) as i32;
                    let sy = if y != 0 && br.read_bit()? != 0 { -y } else { y };
                    let sz = if z != 0 && br.read_bit()? != 0 { -z } else { z };
                    ch.coeffs[k] = dequant_val(sy) * sf;
                    ch.coeffs[k + 1] = dequant_val(sz) * sf;
                    k += 2;
                }
            }
            // 2-tuple unsigned escape codebook (base 17, escape when mag == 16).
            ESC_BT => {
                let mut k = start;
                while k + 1 < end {
                    let sym = huff.decode(br)?;
                    let mut y = (sym / 17) as i32;
                    let mut z = (sym % 17) as i32;
                    let y_neg = y != 0 && br.read_bit()? != 0;
                    let z_neg = z != 0 && br.read_bit()? != 0;
                    if y == 16 {
                        y = read_escape(br)?;
                    }
                    if z == 16 {
                        z = read_escape(br)?;
                    }
                    let sy = if y_neg { -y } else { y };
                    let sz = if z_neg { -z } else { z };
                    ch.coeffs[k] = dequant_val(sy) * sf;
                    ch.coeffs[k + 1] = dequant_val(sz) * sf;
                    k += 2;
                }
            }
            _ => return Err(format!("AAC-ELD unsupported codebook {bt}")),
        }
    }
    Ok(())
}

/// Reads an ISO/IEC 14496-3 codebook-11 escape value (`(1 << n) + read_bits(n)`).
fn read_escape(br: &mut BitReader<'_>) -> Result<i32, String> {
    let mut n = 4u8;
    while br.read_bit()? != 0 {
        n += 1;
        if n > 20 {
            return Err("AAC-ELD escape prefix overflow".into());
        }
    }
    let tail = br.read_bits(n)?;
    Ok(((1u32 << n) + tail) as i32)
}

/// Computes `sign(v) * |v|^(4/3)` for a quantized spectral coefficient.
#[inline]
fn dequant_val(v: i32) -> f32 {
    if v == 0 {
        return 0.0;
    }
    let mag = v.unsigned_abs() as f32;
    let q = mag * mag.cbrt();
    if v < 0 { -q } else { q }
}

/// Applies Mid/Side stereo decoding to bands marked in `ms_mask`.
fn apply_mid_side_stereo(
    ch: &mut [ChannelState; CHANNELS],
    ms_mask: &[bool; NUM_SWB],
    max_sfb: usize,
) {
    for (sfb, &use_ms) in ms_mask.iter().enumerate().take(max_sfb) {
        if !use_ms {
            continue;
        }
        let bt0 = ch[0].band_type[sfb];
        let bt1 = ch[1].band_type[sfb];
        if bt0 >= NOISE_BT || bt1 >= NOISE_BT {
            continue;
        }
        let start = usize::from(SWB_OFFSET_480_48[sfb]);
        let end = usize::from(SWB_OFFSET_480_48[sfb + 1]).min(FRAME_LEN);
        for k in start..end {
            let m = ch[0].coeffs[k];
            let s = ch[1].coeffs[k];
            ch[0].coeffs[k] = m + s;
            ch[1].coeffs[k] = m - s;
        }
    }
}

/// Applies Intensity Stereo decoding to right-channel bands using `INTENSITY_BT`/`INTENSITY_BT2`.
fn apply_intensity_stereo(
    ch: &mut [ChannelState; CHANNELS],
    ms_mask: &[bool; NUM_SWB],
    ms_present: bool,
    max_sfb: usize,
) {
    for sfb in 0..max_sfb {
        let bt = ch[1].band_type[sfb];
        if bt != INTENSITY_BT && bt != INTENSITY_BT2 {
            continue;
        }
        let mut sign = if bt == INTENSITY_BT { 1.0f32 } else { -1.0f32 };
        if ms_present && ms_mask[sfb] {
            sign = -sign;
        }
        let gain = sign * ch[1].sf[sfb];
        let start = usize::from(SWB_OFFSET_480_48[sfb]);
        let end = usize::from(SWB_OFFSET_480_48[sfb + 1]).min(FRAME_LEN);
        for k in start..end {
            ch[1].coeffs[k] = ch[0].coeffs[k] * gain;
        }
    }
}

/// Performs the 480-sample AAC-ELD inverse transform and 4-tap low-delay windowing.
/// Mirrors FFmpeg `imdct_and_windowing_eld` (Chivukula et al., ICALIP 2008).
fn imdct_and_windowing_eld(ch: &mut ChannelState, buf: &mut [f32; FRAME_LEN]) {
    let n = FRAME_LEN;
    let n2 = n >> 1;
    let n4 = n >> 2;
    let input = &mut ch.coeffs;

    // Pre-swap mapping ELD IMDCT onto the conventional half-IMDCT.
    let mut i = 0;
    while i < n2 {
        let t0 = input[i];
        input[i] = -input[n - 1 - i];
        input[n - 1 - i] = t0;
        let t1 = -input[i + 1];
        input[i + 1] = input[n - 2 - i];
        input[n - 2 - i] = t1;
        i += 2;
    }

    // 480-point inverse half-MDCT using the precomputed cosine matrix.
    let cos_mat = &tables().mdct_cos;
    for (row, out_slot) in buf.iter_mut().enumerate() {
        let row_slice = &cos_mat[row * n..(row + 1) * n];
        let mut sum = 0.0f32;
        for k in 0..n {
            sum += input[k] * row_slice[k];
        }
        *out_slot = sum;
    }

    // Post-sign flip for even indices.
    let mut j = 0;
    while j < n {
        buf[j] = -buf[j];
        j += 2;
    }

    // 4-tap ELD window overlap-add (`ELD_WINDOW_480` has 1800 = 3.75 * 480 taps).
    let saved = &mut ch.saved;
    let out = &mut ch.output;
    for i in n4..n2 {
        out[i - n4] = buf[n2 - 1 - i] * ELD_WINDOW_480[i - n4]
            + saved[i + n2] * ELD_WINDOW_480[i + n - n4]
            + (-saved[n + n2 - 1 - i]) * ELD_WINDOW_480[i + 2 * n - n4]
            + (-saved[2 * n + n2 + i]) * ELD_WINDOW_480[i + 3 * n - n4];
    }
    for i in 0..n2 {
        out[n4 + i] = buf[i] * ELD_WINDOW_480[i + n2 - n4]
            + (-saved[n - 1 - i]) * ELD_WINDOW_480[i + n2 + n - n4]
            + (-saved[n + i]) * ELD_WINDOW_480[i + n2 + 2 * n - n4]
            + saved[2 * n + n - 1 - i] * ELD_WINDOW_480[i + n2 + 3 * n - n4];
    }
    for i in 0..n4 {
        out[n2 + n4 + i] = buf[i + n2] * ELD_WINDOW_480[i + n - n4]
            + (-saved[n2 - 1 - i]) * ELD_WINDOW_480[i + 2 * n - n4]
            + (-saved[n + n2 + i]) * ELD_WINDOW_480[i + 3 * n - n4];
    }

    // Shift overlap-add history by `n` samples.
    saved.copy_within(0..(2 * n), n);
    saved[..n].copy_from_slice(buf);
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Verifies that every codeword in a Huffman table round-trips through `HuffTable::decode`
    /// and that the table satisfies Kraft's equality (`sum 2^(-len) == 1`).
    fn check_huff_table(name: &str, tab: &HuffTable, codes: &[u32], bits: &[u8]) {
        let mut kraft = 0.0f64;
        for (sym, (&code, &len)) in codes.iter().zip(bits.iter()).enumerate() {
            if len == 0 {
                continue;
            }
            kraft += 2.0f64.powi(-(i32::from(len)));
            // Pack the `len`-bit codeword MSB-first into a 4-byte buffer.
            let shifted = code << (32 - u32::from(len));
            let bytes = shifted.to_be_bytes();
            let mut br = BitReader::new(&bytes);
            let got = tab
                .decode(&mut br)
                .unwrap_or_else(|e| panic!("{name} sym {sym} failed: {e}"));
            assert_eq!(got, sym, "{name} sym mismatch");
            assert_eq!(br.bit_pos, usize::from(len), "{name} bit_pos mismatch");
        }
        assert!(
            (kraft - 1.0).abs() < 1e-6,
            "{name} Kraft sum expected 1.0, got {kraft}"
        );
    }

    #[test]
    fn huffman_tables_roundtrip_and_complete() {
        let t = tables();
        check_huff_table("SF", &t.sf, &SF_CODES, &SF_BITS);
        let all_cb: [(&str, &[u16], &[u8]); 11] = [
            ("CB1", &CB1_CODES, &CB1_BITS),
            ("CB2", &CB2_CODES, &CB2_BITS),
            ("CB3", &CB3_CODES, &CB3_BITS),
            ("CB4", &CB4_CODES, &CB4_BITS),
            ("CB5", &CB5_CODES, &CB5_BITS),
            ("CB6", &CB6_CODES, &CB6_BITS),
            ("CB7", &CB7_CODES, &CB7_BITS),
            ("CB8", &CB8_CODES, &CB8_BITS),
            ("CB9", &CB9_CODES, &CB9_BITS),
            ("CB10", &CB10_CODES, &CB10_BITS),
            ("CB11", &CB11_CODES, &CB11_BITS),
        ];
        for (idx, (name, codes, bits)) in all_cb.iter().enumerate() {
            let wide: Vec<u32> = codes.iter().map(|&c| u32::from(c)).collect();
            check_huff_table(name, &t.cb[idx], &wide, bits);
        }
    }

    #[test]
    fn decode_silence_cpe_frame_produces_480_zero_frames() {
        // Minimal valid ELD CPE frame:
        // max_sfb = 0 (6b), ms_present = 0 (2b),
        // ch0: global_gain = 0 (8b), tns_present = 0 (1b),
        // ch1: global_gain = 0 (8b), tns_present = 0 (1b), padding (6b) = 32 bits = 4 bytes.
        let pkt = [0x00u8, 0x00, 0x00, 0x00];
        let mut dec = Decoder::new().expect("init");
        let mut pcm = Vec::new();
        let frames = dec.decode(&pkt, &mut pcm).expect("decode silence");
        assert_eq!(frames, FRAME_LEN);
        assert_eq!(pcm.len(), FRAME_LEN * CHANNELS);
        assert!(pcm.iter().all(|&s| s == 0.0));
    }

    #[test]
    fn decode_nonzero_cpe_frame_produces_bounded_pcm() {
        // Build a valid ELD CPE frame with max_sfb = 1 (4 bins), codebook 1,
        // global_gain = 150, non-zero spectral codeword.
        struct BitWriter {
            buf: Vec<u8>,
            cur: u8,
            used: u8,
        }
        impl BitWriter {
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
        let mut bw = BitWriter {
            buf: Vec::new(),
            cur: 0,
            used: 0,
        };
        bw.push(1, 6); // max_sfb = 1
        bw.push(0, 2); // ms_present = 0
        for _ in 0..2 {
            bw.push(180, 8); // global_gain = 180
            bw.push(1, 4); // sect_cb = 1 (4-tuple signed)
            bw.push(1, 5); // sect_len_incr = 1
            // scalefactor diff = 0 -> sym 60
            bw.push(SF_CODES[60], SF_BITS[60]);
            bw.push(0, 1); // tns_present = 0
            // 4 bins in sfb 0: sym 0 = (-1, -1, -1, -1)
            bw.push(u32::from(CB1_CODES[0]), CB1_BITS[0]);
        }
        let pkt = bw.finish();
        let mut dec = Decoder::new().expect("init");
        let mut pcm = Vec::new();
        let frames = dec.decode(&pkt, &mut pcm).expect("decode nonzero");
        assert_eq!(frames, FRAME_LEN);
        assert!(
            pcm.iter()
                .all(|s| s.is_finite() && (-1.0..=1.0).contains(s))
        );
        assert!(pcm.iter().any(|&s| s.abs() > 1e-4), "expected non-zero PCM");
    }

    #[test]
    fn truncated_packet_returns_error() {
        let mut dec = Decoder::new().expect("init");
        let mut pcm = Vec::new();
        assert!(dec.decode(&[0x04], &mut pcm).is_err());
    }
}
