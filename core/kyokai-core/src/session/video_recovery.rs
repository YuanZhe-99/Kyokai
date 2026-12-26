//! Key-frame request timing and host recovery decisions for video streams.

use std::time::{Duration, Instant};

/// How often a controller whose GUI lost frames asks the host for a key
/// frame at most.
pub(super) const KEY_AGAIN: Duration = Duration::from_secs(1);

/// Whether a controller asks the host for a key frame now: a gap or backlog
/// persists and it last asked KEY_AGAIN ago or never. Checked as frames come
/// and once a second, so a still screen, which sends nothing, is asked too
/// (regression: the request went out only as a frame arrived).
pub(super) fn key_due(waiting: bool, asked: Option<Instant>, now: Instant) -> bool {
    waiting && asked.is_none_or(|t| now.saturating_duration_since(t) >= KEY_AGAIN)
}

/// Whether the key frame sent last is still on its way to the controller:
/// a request for another, or the viewer saying it has no picture, waits
/// for it (a fresh key frame would queue behind it, and on a slow path
/// both arrive later).
pub(super) fn key_in_flight(key_sent: Option<(u32, Instant)>, acked: u32) -> bool {
    key_sent.is_some_and(|(no, _)| (acked.wrapping_sub(no) as i32) < 0)
}

/// The pause before the second reopening, and how often the screen is tried
/// again while the placeholder shows: sooner at first, then every
/// PROBE_MAX.
pub(super) const REOPEN_PAUSE: Duration = Duration::from_secs(2);
const PROBE_FIRST: Duration = Duration::from_secs(2);
pub(super) const PROBE_MAX: Duration = Duration::from_secs(10);

/// What a host does next for a stream whose picture does not reach the
/// viewer: it ended, did not open, sends nothing although a picture is due,
/// or the viewer says it shows none (doc/en-us/remote-desktop.md, "Video").
#[derive(Debug, PartialEq, Eq)]
pub(super) enum Recovery {
    /// Open the capture and its encoder again, after this long.
    Reopen(Duration),
    /// Open them again with the next codec the controller decodes first.
    NextCodec,
    /// Show the placeholder and try the screen again after this long.
    Placeholder(Duration),
}

/// The recovery step for the `trouble`-th trouble in a row (0 first): open
/// again at once, again after REOPEN_PAUSE, in the next codec, then the
/// placeholder while the screen is tried again after PROBE_FIRST, doubling
/// up to PROBE_MAX. It never gives up: the screen is tried as long as the
/// session lasts, and a stream that goes RECOVERED without trouble starts
/// over (regression: after three ends within 30 s the host sent the test
/// pattern for good, and a Mac whose display had slept never showed its
/// screen again).
pub(super) fn recovery(trouble: u32) -> Recovery {
    match trouble {
        0 => Recovery::Reopen(Duration::ZERO),
        1 => Recovery::Reopen(REOPEN_PAUSE),
        2 => Recovery::NextCodec,
        n => Recovery::Placeholder(
            PROBE_FIRST
                .saturating_mul(2u32.saturating_pow((n - 3).min(8)))
                .min(PROBE_MAX),
        ),
    }
}
