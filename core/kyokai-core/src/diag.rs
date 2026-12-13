//! Per-stage streaming diagnostics and automatic spike capture.
//!
//! Keeps an 8-second ring buffer of 100 ms buckets (5 s pre-spike + 3 s
//! post-spike) with zero per-frame heap allocations on the media hot path.
//! Every log line emitted here is rate-limited and strictly redacted: no
//! device IDs, peer IDs, IP addresses, secrets, keys or screen/input contents.

use std::time::{Duration, Instant};

/// Number of 100 ms buckets kept in the sliding ring buffer (8 seconds total).
const BUCKETS: usize = 80;
/// Duration of one diagnostic bucket.
const BUCKET_MS: u64 = 100;
/// Active stall threshold that starts a spike capture window (ms).
pub const SPIKE_WARN_MS: u32 = 200;
/// Elevated spike severity threshold (ms).
pub const SPIKE_HIGH_MS: u32 = 500;
/// Severe spike threshold (ms).
pub const SPIKE_SEVERE_MS: u32 = 1000;
/// Post-spike observation window before finalizing a coalesced report.
const POST_WINDOW: Duration = Duration::from_secs(3);
/// Minimum interval between emitted spike log lines to avoid log spam.
const LOG_COOLDOWN: Duration = Duration::from_secs(10);

/// One 100 ms bucket of host-side streaming telemetry.
#[derive(Clone, Copy, Debug, Default)]
pub struct Bucket {
    /// Bucket index since session start (`elapsed_ms / 100`).
    pub index: u64,
    /// Video frames enqueued in this 100 ms bucket.
    pub frames_sent: u16,
    /// Key frames enqueued in this 100 ms bucket.
    pub key_frames: u8,
    /// Largest single frame size in bytes seen in this bucket.
    pub max_frame_bytes: u32,
    /// Total encoded frame bytes enqueued in this bucket.
    pub frame_bytes: u32,
    /// Latest stream delay-probe RTT observed in this bucket (ms).
    pub probe_rtt_ms: u16,
    /// Latest unbiased datagram RTT observed in this bucket (ms).
    pub unbiased_rtt_ms: u16,
    /// Longest pending delay-probe age observed in this bucket (ms).
    pub probe_pending_ms: u16,
    /// Peak excess delivery queuing delay in this bucket (ms).
    pub queue_ms: u16,
    /// Peak age of the oldest unacknowledged in-flight frame (ms).
    pub oldest_inflight_ms: u16,
    /// Cumulative frame acknowledgements processed in this bucket.
    pub acked_frames: u16,
    /// Smoothed acknowledged payload goodput (kbit/s).
    pub goodput_kbps: u32,
    /// Peak queued video bytes waiting in the session writer.
    pub writer_video_bytes: u32,
    /// Peak currently-writing chunk bytes inside the session writer.
    pub writer_inflight_bytes: u32,
    /// Peak encode duration (capture-to-encoded) in this bucket (ms).
    pub encode_max_ms: u16,
    /// Active pacing target bitrate (kbit/s).
    pub pacing_kbps: u32,
    /// Audio datagrams transmitted in this bucket.
    pub dgram_audio_tx: u16,
}

/// Underlay transport telemetry sampled from EasyTier (or direct IP).
#[derive(Clone, Debug, Default)]
pub struct UnderlaySample {
    /// Whether the active EasyTier path is direct (true) or relayed (false).
    pub direct: bool,
    /// Underlay tunnel protocol (`udp`, `tcp`, `quic`, `wg`, `ws`, `wss`, `direct-ip`, `unknown`).
    pub tunnel: String,
    /// EasyTier route or link latency estimate in milliseconds.
    pub latency_ms: u32,
    /// EasyTier link ping loss rate as a percentage (`0.0..=100.0`).
    pub loss_pct: f32,
    /// Whether EasyTier UDP FEC is active on the current peer connection.
    pub fec_active: bool,
    /// Cumulative packets recovered by EasyTier UDP FEC.
    pub fec_recovered: u64,
    /// Cumulative repair bytes transmitted by EasyTier UDP FEC.
    pub fec_repair_bytes: u64,
    /// Cumulative underlay TX bytes on the active peer link.
    pub tx_bytes: u64,
    /// Cumulative underlay RX bytes on the active peer link.
    pub rx_bytes: u64,
    /// Observed next-hop or path transitions during the session.
    pub path_switches: u32,
    /// Age of this underlay reading in milliseconds.
    pub sample_age_ms: u32,
    /// Whether the underlying EasyTier link is shared (e.g. relay server).
    pub shared_conn: bool,
}

/// Coarse first-signal classification of a captured latency/frame spike.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SpikeCause {
    /// Local writer backlog, unacknowledged bytes, and frame age rose together.
    LocalBacklog,
    /// Local queue stayed low while underlay delay, loss, or next-hop moved.
    UnderlayLossOrSwitch,
    /// Capture or encoder duration spiked while acknowledgements kept pace.
    EncoderOrCaptureLag,
    /// Not enough corroborating signals to attribute cleanly.
    Unknown,
}

impl SpikeCause {
    /// Short stable label used in diagnostics and logs.
    pub fn as_str(self) -> &'static str {
        match self {
            SpikeCause::LocalBacklog => "local-backlog",
            SpikeCause::UnderlayLossOrSwitch => "underlay-loss-or-switch",
            SpikeCause::EncoderOrCaptureLag => "encoder-lag",
            SpikeCause::Unknown => "unknown",
        }
    }
}

/// Active spike window waiting up to `POST_WINDOW` to coalesce consecutive spikes.
#[derive(Clone, Debug)]
struct ActiveSpike {
    started_at: Instant,
    peak_ms: u32,
    peak_queue_ms: u32,
    peak_writer_bytes: u32,
    peak_encode_ms: u32,
    peak_inflight_ms: u32,
    start_switches: u32,
    start_fec_recovered: u64,
    start_underlay_ms: u32,
    underlay_loss_pct: f32,
    trigger: &'static str,
}

/// Summary produced when a spike capture window completes.
#[derive(Clone, Debug, PartialEq)]
pub struct SpikeReport {
    /// Trigger kind (`probe-delay`, `probe-wait`, `frame-gap`, `ack-age`).
    pub trigger: &'static str,
    /// Peak observed spike magnitude in milliseconds.
    pub peak_ms: u32,
    /// Peak excess delivery queue delay in milliseconds.
    pub peak_queue_ms: u32,
    /// Peak writer backlog bytes.
    pub peak_writer_bytes: u32,
    /// Peak encode time in milliseconds.
    pub peak_encode_ms: u32,
    /// Classified root cause.
    pub cause: SpikeCause,
    /// Session transport in use (`quic`, `kcp`, `tcp`).
    pub transport: &'static str,
    /// Underlay tunnel label (`udp`, `tcp`, `quic`, `direct-ip`, `unknown`).
    pub underlay: String,
    /// Whether the path is direct.
    pub direct: bool,
    /// Whether EasyTier UDP FEC was active.
    pub fec_active: bool,
    /// FEC packets recovered during the spike window.
    pub fec_recovered_delta: u64,
}

/// Per-session ring-buffer diagnostics collector.
pub struct SessionDiag {
    started: Instant,
    transport: &'static str,
    ring: [Bucket; BUCKETS],
    current_idx: u64,
    underlay: UnderlaySample,
    last_frame_at: Option<Instant>,
    active_spike: Option<ActiveSpike>,
    last_log_at: Option<Instant>,
    spikes_200: u32,
    spikes_500: u32,
    spikes_1000: u32,
}

impl SessionDiag {
    /// Creates a new diagnostics collector for `transport` (`"quic"`, `"kcp"`, `"tcp"`).
    pub fn new(transport: &'static str, now: Instant) -> Self {
        Self {
            started: now,
            transport,
            ring: [Bucket::default(); BUCKETS],
            current_idx: 0,
            underlay: UnderlaySample::default(),
            last_frame_at: None,
            active_spike: None,
            last_log_at: None,
            spikes_200: 0,
            spikes_500: 0,
            spikes_1000: 0,
        }
    }

    /// Updates the underlay telemetry snapshot from EasyTier / route state.
    pub fn set_underlay(&mut self, sample: UnderlaySample) {
        self.underlay = sample;
    }

    /// Cumulative count of active spikes `>= 200 ms`, `>= 500 ms`, and `>= 1000 ms`.
    #[cfg(test)]
    pub fn spike_counts(&self) -> (u32, u32, u32) {
        (self.spikes_200, self.spikes_500, self.spikes_1000)
    }

    /// Advances the ring buffer to `now` and returns a mutable reference to its bucket.
    fn bucket_mut(&mut self, now: Instant) -> &mut Bucket {
        let idx = now.saturating_duration_since(self.started).as_millis() as u64 / BUCKET_MS;
        if idx > self.current_idx {
            let steps = (idx - self.current_idx).min(BUCKETS as u64);
            for s in 1..=steps {
                let clear_idx = self.current_idx + s;
                let slot = (clear_idx as usize) % BUCKETS;
                self.ring[slot] = Bucket {
                    index: clear_idx,
                    ..Bucket::default()
                };
            }
            self.current_idx = idx;
        }
        let slot = (self.current_idx as usize) % BUCKETS;
        self.ring[slot].index = self.current_idx;
        &mut self.ring[slot]
    }

    /// Records one encoded video frame entering the session writer.
    #[allow(clippy::too_many_arguments)]
    pub fn note_frame(
        &mut self,
        now: Instant,
        bytes: usize,
        key: bool,
        encode_us: u32,
        target_fps: u32,
        writer_video_bytes: usize,
        writer_inflight_bytes: usize,
    ) {
        let encode_ms = (encode_us / 1000).min(u32::from(u16::MAX)) as u16;
        let gap_ms = self
            .last_frame_at
            .map(|prev| now.saturating_duration_since(prev).as_millis() as u32)
            .unwrap_or(0);
        self.last_frame_at = Some(now);
        let b = self.bucket_mut(now);
        b.frames_sent = b.frames_sent.saturating_add(1);
        if key {
            b.key_frames = b.key_frames.saturating_add(1);
        }
        let sz = bytes.min(u32::MAX as usize) as u32;
        b.max_frame_bytes = b.max_frame_bytes.max(sz);
        b.frame_bytes = b.frame_bytes.saturating_add(sz);
        b.encode_max_ms = b.encode_max_ms.max(encode_ms);
        b.writer_video_bytes = b
            .writer_video_bytes
            .max(writer_video_bytes.min(u32::MAX as usize) as u32);
        b.writer_inflight_bytes = b
            .writer_inflight_bytes
            .max(writer_inflight_bytes.min(u32::MAX as usize) as u32);

        // Exclude normal low-FPS intervals and still-screen pauses (> 1500 ms
        // without frames while queue is empty are treated as still desktop).
        let normal_gap = 1000u32
            .checked_div(target_fps)
            .map_or(100, |ms| ms.saturating_mul(2));
        let threshold = SPIKE_WARN_MS.max(normal_gap);
        if gap_ms >= threshold && (gap_ms < 1500 || writer_video_bytes > 0 || encode_ms >= 80) {
            self.observe_spike(now, "frame-gap", gap_ms, 0, encode_ms as u32, 0);
        }
    }

    /// Records a processed frame acknowledgement.
    pub fn note_ack(&mut self, now: Instant, acked_delta: u32, goodput_kbps: Option<u32>) {
        let b = self.bucket_mut(now);
        b.acked_frames = b
            .acked_frames
            .saturating_add(acked_delta.min(u32::from(u16::MAX)) as u16);
        if let Some(gp) = goodput_kbps {
            b.goodput_kbps = gp;
        }
    }

    /// Records a stream delay-probe RTT reply.
    pub fn note_probe(&mut self, now: Instant, rtt_ms: u32, queue_ms: u32) {
        let b = self.bucket_mut(now);
        b.probe_rtt_ms = rtt_ms.min(u32::from(u16::MAX)) as u16;
        b.queue_ms = b.queue_ms.max(queue_ms.min(u32::from(u16::MAX)) as u16);
        if queue_ms >= SPIKE_WARN_MS || rtt_ms >= SPIKE_HIGH_MS {
            self.observe_spike(now, "probe-delay", rtt_ms.max(queue_ms), queue_ms, 0, 0);
        }
    }

    /// Records an unbiased datagram RTT sample (QUIC/KCP datagram echo).
    pub fn note_unbiased_rtt(&mut self, now: Instant, rtt_ms: u32) {
        let b = self.bucket_mut(now);
        b.unbiased_rtt_ms = rtt_ms.min(u32::from(u16::MAX)) as u16;
    }

    /// Records one audio datagram transmitted.
    pub fn note_audio_dgram(&mut self, now: Instant) {
        let b = self.bucket_mut(now);
        b.dgram_audio_tx = b.dgram_audio_tx.saturating_add(1);
    }

    /// Samples writer/delivery state on the periodic fast tick and returns a
    /// completed spike report when a post-spike window finishes.
    #[allow(clippy::too_many_arguments)]
    pub fn on_tick(
        &mut self,
        now: Instant,
        active_streaming: bool,
        queue_ms: u32,
        oldest_inflight_ms: u32,
        probe_pending_ms: u32,
        writer_video_bytes: usize,
        writer_inflight_bytes: usize,
        pacing_kbps: u32,
    ) -> Option<SpikeReport> {
        let b = self.bucket_mut(now);
        b.queue_ms = b.queue_ms.max(queue_ms.min(u32::from(u16::MAX)) as u16);
        b.oldest_inflight_ms = b
            .oldest_inflight_ms
            .max(oldest_inflight_ms.min(u32::from(u16::MAX)) as u16);
        b.probe_pending_ms = b
            .probe_pending_ms
            .max(probe_pending_ms.min(u32::from(u16::MAX)) as u16);
        b.writer_video_bytes = b
            .writer_video_bytes
            .max(writer_video_bytes.min(u32::MAX as usize) as u32);
        b.writer_inflight_bytes = b
            .writer_inflight_bytes
            .max(writer_inflight_bytes.min(u32::MAX as usize) as u32);
        b.pacing_kbps = pacing_kbps;

        if active_streaming {
            if probe_pending_ms >= SPIKE_WARN_MS {
                self.observe_spike(
                    now,
                    "probe-wait",
                    probe_pending_ms,
                    queue_ms,
                    0,
                    oldest_inflight_ms,
                );
            } else if oldest_inflight_ms >= SPIKE_WARN_MS {
                self.observe_spike(
                    now,
                    "ack-age",
                    oldest_inflight_ms,
                    queue_ms,
                    0,
                    oldest_inflight_ms,
                );
            }
        }

        if let Some(active) = &mut self.active_spike {
            active.peak_queue_ms = active.peak_queue_ms.max(queue_ms);
            active.peak_inflight_ms = active.peak_inflight_ms.max(oldest_inflight_ms);
            active.peak_writer_bytes = active
                .peak_writer_bytes
                .max((writer_video_bytes + writer_inflight_bytes).min(u32::MAX as usize) as u32);
            active.underlay_loss_pct = active.underlay_loss_pct.max(self.underlay.loss_pct);

            if now.saturating_duration_since(active.started_at) >= POST_WINDOW {
                let finished = self.active_spike.take().expect("checked");
                return Some(self.finalize_spike(now, finished));
            }
        }
        None
    }

    /// Starts or coalesces into an active spike capture window.
    fn observe_spike(
        &mut self,
        now: Instant,
        trigger: &'static str,
        magnitude_ms: u32,
        queue_ms: u32,
        encode_ms: u32,
        inflight_ms: u32,
    ) {
        if let Some(active) = &mut self.active_spike {
            active.peak_ms = active.peak_ms.max(magnitude_ms);
            active.peak_queue_ms = active.peak_queue_ms.max(queue_ms);
            active.peak_encode_ms = active.peak_encode_ms.max(encode_ms);
            active.peak_inflight_ms = active.peak_inflight_ms.max(inflight_ms);
            active.underlay_loss_pct = active.underlay_loss_pct.max(self.underlay.loss_pct);
            return;
        }
        self.active_spike = Some(ActiveSpike {
            started_at: now,
            peak_ms: magnitude_ms,
            peak_queue_ms: queue_ms,
            peak_writer_bytes: 0,
            peak_encode_ms: encode_ms,
            peak_inflight_ms: inflight_ms,
            start_switches: self.underlay.path_switches,
            start_fec_recovered: self.underlay.fec_recovered,
            start_underlay_ms: self.underlay.latency_ms,
            underlay_loss_pct: self.underlay.loss_pct,
            trigger,
        });
    }

    /// Classifies and optionally logs a completed spike capture window.
    fn finalize_spike(&mut self, now: Instant, s: ActiveSpike) -> SpikeReport {
        if s.peak_ms >= SPIKE_WARN_MS {
            self.spikes_200 = self.spikes_200.saturating_add(1);
        }
        if s.peak_ms >= SPIKE_HIGH_MS {
            self.spikes_500 = self.spikes_500.saturating_add(1);
        }
        if s.peak_ms >= SPIKE_SEVERE_MS {
            self.spikes_1000 = self.spikes_1000.saturating_add(1);
        }

        let fec_delta = self
            .underlay
            .fec_recovered
            .saturating_sub(s.start_fec_recovered);
        let switched = self.underlay.path_switches > s.start_switches;
        let underlay_jumped = self.underlay.latency_ms > s.start_underlay_ms.saturating_add(60);

        let cause =
            if s.peak_encode_ms >= 100 && s.peak_queue_ms < 50 && s.peak_writer_bytes < 32_768 {
                SpikeCause::EncoderOrCaptureLag
            } else if switched || underlay_jumped || s.underlay_loss_pct >= 1.0 || fec_delta > 0 {
                SpikeCause::UnderlayLossOrSwitch
            } else if s.peak_writer_bytes >= 32_768
                || (s.peak_writer_bytes > 0 && s.peak_queue_ms >= 80 && s.peak_inflight_ms >= 120)
            {
                SpikeCause::LocalBacklog
            } else {
                SpikeCause::Unknown
            };

        let underlay_name = if self.underlay.tunnel.is_empty() {
            "unknown".to_string()
        } else {
            self.underlay.tunnel.clone()
        };
        let report = SpikeReport {
            trigger: s.trigger,
            peak_ms: s.peak_ms,
            peak_queue_ms: s.peak_queue_ms,
            peak_writer_bytes: s.peak_writer_bytes,
            peak_encode_ms: s.peak_encode_ms,
            cause,
            transport: self.transport,
            underlay: underlay_name,
            direct: self.underlay.direct,
            fec_active: self.underlay.fec_active,
            fec_recovered_delta: fec_delta,
        };

        // Emit one rate-limited, redacted summary line (never logs device IDs,
        // peer IDs, IP addresses, keys, or user contents).
        if self
            .last_log_at
            .is_none_or(|t| now.saturating_duration_since(t) >= LOG_COOLDOWN)
        {
            self.last_log_at = Some(now);
            log::info!(
                "stream spike: trigger={} peak={}ms queue={}ms writer={}KiB encode={}ms cause={} transport={} underlay={} direct={} shared={} fec={} fec_rec=+{} fec_rep={}KiB ul_tx={}KiB ul_rx={}KiB age={}ms",
                report.trigger,
                report.peak_ms,
                report.peak_queue_ms,
                report.peak_writer_bytes / 1024,
                report.peak_encode_ms,
                report.cause.as_str(),
                report.transport,
                report.underlay,
                report.direct,
                self.underlay.shared_conn,
                report.fec_active,
                report.fec_recovered_delta,
                self.underlay.fec_repair_bytes / 1024,
                self.underlay.tx_bytes / 1024,
                self.underlay.rx_bytes / 1024,
                self.underlay.sample_age_ms,
            );
        }
        report
    }

    /// Returns a snapshot of the most recent `n` non-empty buckets (oldest first).
    #[cfg(test)]
    pub fn recent_buckets(&self, n: usize) -> Vec<Bucket> {
        let count = n.min(BUCKETS);
        let mut out = Vec::with_capacity(count);
        let start = self.current_idx.saturating_sub(count as u64 - 1);
        for idx in start..=self.current_idx {
            let b = self.ring[(idx as usize) % BUCKETS];
            if b.index == idx {
                out.push(b);
            }
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn classifies_local_backlog_underlay_loss_encoder_lag_and_unknown() {
        let t0 = Instant::now();

        // 1. Local backlog spike: writer bytes + queue + in-flight age rise together.
        let mut d = SessionDiag::new("tcp", t0);
        d.set_underlay(UnderlaySample {
            direct: false,
            tunnel: "tcp".into(),
            latency_ms: 20,
            ..Default::default()
        });
        d.on_tick(
            t0 + Duration::from_millis(500),
            true,
            180,
            450,
            260,
            96 << 10,
            16 << 10,
            1200,
        );
        let r = d
            .on_tick(
                t0 + Duration::from_millis(3600),
                true,
                20,
                30,
                0,
                0,
                0,
                1200,
            )
            .expect("backlog spike finalized");
        assert_eq!(r.cause, SpikeCause::LocalBacklog);
        assert!(r.peak_ms >= 260);
        assert_eq!(d.spike_counts(), (1, 0, 0));

        // 2. Underlay loss / route switch while local queue stays low.
        let mut d = SessionDiag::new("quic", t0);
        d.set_underlay(UnderlaySample {
            direct: true,
            tunnel: "udp".into(),
            latency_ms: 20,
            loss_pct: 0.0,
            fec_active: true,
            fec_recovered: 10,
            path_switches: 0,
            ..Default::default()
        });
        d.note_probe(t0 + Duration::from_millis(500), 650, 20);
        d.set_underlay(UnderlaySample {
            direct: false,
            tunnel: "udp".into(),
            latency_ms: 140,
            loss_pct: 4.5,
            fec_active: true,
            fec_recovered: 18,
            path_switches: 1,
            ..Default::default()
        });
        let r = d
            .on_tick(
                t0 + Duration::from_millis(3600),
                true,
                15,
                25,
                0,
                0,
                0,
                4000,
            )
            .expect("underlay spike finalized");
        assert_eq!(r.cause, SpikeCause::UnderlayLossOrSwitch);
        assert_eq!(r.fec_recovered_delta, 8);
        assert_eq!(d.spike_counts(), (1, 1, 0));

        // 3. Pure encoder lag with low network queue.
        let mut d = SessionDiag::new("kcp", t0);
        d.note_frame(t0, 12_000, false, 8_000, 60, 0, 0);
        d.note_frame(
            t0 + Duration::from_millis(320),
            14_000,
            false,
            180_000,
            60,
            0,
            0,
        );
        let r = d
            .on_tick(
                t0 + Duration::from_millis(3500),
                true,
                10,
                20,
                0,
                0,
                0,
                8000,
            )
            .expect("encoder lag spike finalized");
        assert_eq!(r.cause, SpikeCause::EncoderOrCaptureLag);

        // 4. Insufficient corroborating evidence stays Unknown.
        let mut d = SessionDiag::new("quic", t0);
        d.note_probe(t0 + Duration::from_millis(200), 1100, 10);
        let r = d
            .on_tick(t0 + Duration::from_millis(3300), true, 5, 10, 0, 0, 0, 4000)
            .expect("unknown spike finalized");
        assert_eq!(r.cause, SpikeCause::Unknown);
        assert_eq!(d.spike_counts(), (1, 1, 1));
    }

    /// A path switch with a stalled acknowledgement and an empty writer
    /// cannot be attributed to the local writer.
    #[test]
    fn desktop_route_switch_with_empty_writer() {
        let t = Instant::now();
        let mut d = SessionDiag::new("quic", t);
        d.set_underlay(UnderlaySample {
            direct: true,
            ..Default::default()
        });
        d.on_tick(t, true, 500, 530, 440, 0, 0, 0);
        d.set_underlay(UnderlaySample {
            path_switches: 1,
            ..Default::default()
        });
        let report = d
            .on_tick(t + Duration::from_secs(3), true, 8391, 8429, 7202, 0, 0, 0)
            .unwrap();
        assert_eq!(report.cause, SpikeCause::UnderlayLossOrSwitch);
    }

    #[test]
    fn still_screen_does_not_trigger_false_spikes() {
        let t0 = Instant::now();
        let mut d = SessionDiag::new("quic", t0);
        d.note_frame(t0, 8_000, true, 5_000, 60, 0, 0);
        // 5 seconds of completely still desktop with empty writer.
        d.note_frame(t0 + Duration::from_secs(5), 8_000, false, 5_000, 60, 0, 0);
        assert!(
            d.on_tick(t0 + Duration::from_secs(9), false, 0, 0, 0, 0, 0, 4000)
                .is_none()
        );
        assert_eq!(d.spike_counts(), (0, 0, 0));
        assert!(!d.recent_buckets(5).is_empty());
    }
}
