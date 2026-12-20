# Acceptance

The specification's mandatory test scenarios (§26) and its two-computer acceptance scenario (§27),
each with where it stands and the evidence. **Verified** means a real run, recorded in
[platform-notes.md](platform-notes.md); **Tested** means automated tests only; **In code** means
implemented and not yet run; **Open** means not done.

## Long-session viewer regression checks

**Tested** on Windows ARM64 and Debian ARM64 under WSL with the Go race detector on Linux. The [viewer](gui.md#live-viewer-playback) tests use an isolated Go clock, local decoder libraries, generated 16 × 16 VP8 pictures and a headless MyGo renderer. The host delay field stays at 8 ms. These checks isolate local causes of slow playback. The reported session's network, hardware and codec were unavailable.

| Scenario | Before | After | Regression |
|---|---|---|---|
| One newer frame always waiting, 25 fps for 30 simulated minutes, separately on the single-display path and a multi-display tile | 45,000 frames per path without a bitmap update. Longest gap 1,800.04 s including the final drain. | 15,000 updates per path while behind. Longest gap 120 ms. The last picture also appeared when the queue emptied. | `TestViewerContinuousBacklog` with `KYOKAI_TEST_LONG_SESSION=1` |
| Main thread held for 1,200 frame notifications | 1,200 callbacks queued | One callback painted the newest pixels and delivered the stats notification. The following frame also painted. | `TestViewerFramePosts` |
| Switching streams before the next bitmap update | The luma sample on screen changed from 130 to 40 early. | The old NV12 planes stayed unchanged until presentation on both paths. | `TestViewerStreamChangeKeepsVisiblePlanes` |
| 50 spare buffers after an audio burst, then 50 large packets interleaved with small ones | 50 buffer growths, 52,428,800 spare bytes | One growth, 1,073,664 spare bytes. A separate check enforces the 32 MiB idle limit. | `TestViewerPacketReuseAfterBurst` |
| Restoring a 60 fps tab from 2 fps with the control queue full | No rate restore or refresh request in 30 simulated seconds | One of each. All 256 text events and a deferred key release arrived in order. A blocked refresh preserved valid delta frames. | `TestViewerRestoreAfterBackpressure`, `TestViewerRefreshKeepsReferences` |
| Reconnect and recovery on two in-memory connections | Deferred input crossed connections. The second connection inherited a one-second delay before its first error recovery request. | Only new input reached the new writer. Both connections asked immediately on error and waited for a key frame before resuming. | `TestViewerReconnectDrainsInput`, `TestViewerMediaReconnect` |
| Android decoder timing in Go | One empty output after 118 good pictures triggered software fallback. | A single miss keeps the decoder. Sustained silence permits fallback at startup and later. | `TestAndroidDecoderStartup` |

The long run measures bitmap updates with controlled arrivals. It does not measure physical refresh, throughput on a real desktop or total process memory. The default run uses 10 simulated seconds. The native tests require a built decoder library. The Android check exercises Go timing logic only.

## Clipboard lifetime checks

**Tested** with an isolated Go clock, synthetic clipboard services, in-memory input streams and headless views. All 32 selected GUI tests passed on Windows ARM64 and Debian ARM64 under WSL. Windows also passed three runs with Cgo disabled, and Debian passed three runs with the Go race detector.

| Scenario | Before | After | Regression |
|---|---|---|---|
| Stop, replace the connection, resume on the same socket, leave and return to a pane, or start another paste during a clipboard read | Each case queued one stale text packet. | Zero stale packets. A 700-byte paste retained three UTF-8 pieces in order. A deferred release preceded the next paste. | `TestClipboardTypingLateRead`, `TestClipboardTypingOrder`, `TestClipboardTypingDeferredRelease`, `TestClipboardScreenTypingLifetime` |
| A history update spans a reconnect or a temporary change from text to files only | Both the old and the current entry appeared. | Only the fresh entry appeared. Clearing history also invalidated waiting work. | `TestClipboardHistorySameConnection`, `TestClipboardHistoryGrantAndClear` |
| A 450 ms Remote Desktop or VNC poll overlaps a newer remote copy or refocus | The old local text went back to the peer. Two reads could overlap. | One read at a time. A burst of 32 refocus events caused one follow-up read. A stalled writer applied its active copy and the last waiting copy out of 130. | `TestClipboardSlowScreenPoll`, `TestClipboardScreenWriteBurst` |
| Android foreground sync and copy markers | Background and unauthorized panes read both formats. A failed send suppressed retry. A host write overlapping a read caused two redundant submissions. | No unauthorized reads or redundant submissions. Text and images retry after failure. Late reads and acknowledgements cannot mark a new session's clipboard. | `TestClipboardMobileReadGate`, `TestClipboardMobileMarkers`, `TestClipboardMobileWriteWins`, `TestClipboardMobileReadCoalesces`, `TestClipboardMobileCancelledRead` |

These checks cover Go callbacks. They do not exercise native Android clipboard access, installed services, a live desktop or a real RDP or VNC peer. An operation already handed to the OS or transport can still complete.

`TestAndroidClipboardRequestLimit` used a temporary socket and the real local API encoder and
server. The 786,387-byte Base64 source fit, while one extra byte prevented dispatch. Sixteen
synthetic Kotlin/JVM cases passed three times. SDK 36 compiled the production sources. Real
Android provider permissions, platform codec behavior, peak memory and cross-device paste remain
open. [Platform notes](platform-notes.md) record the separate two-desktop test and its limits.

## 1.4.5 Rev 4 regression checks (2026-12-19)

On Windows ARM64 with CGO disabled and Debian ARM64 under WSL with `-race` and Xvfb, all 61 selected GUI tests passed once per platform. The six tests in the first three rows also passed three consecutive runs per platform. The fourth row names subtests of the same selection. Counts exclude subtests. MyGo mounted the views with simulated Android callbacks and recording desktop clients. [Platform notes](platform-notes.md) cover the separate native, local-process and network runs. The older two-computer results below retain their original scope.

| Reproduced failure | Corrected behavior | Automated evidence |
|---|---|---|
| A tab kept its zero-width input target. Moving 100 points on a 400-point picture sent the cursor to 1.000. | Both pads bind to the new picture. The main pad moves from 0.50 to about 0.75 and the keyboard pad moves back to about 0.50. | `TestMobileCompactSettingsDrilldownAndSessionOrder` |
| Reconnecting RDP or VNC sent every pointer event to the old client and a stray key release to the new one. Covering a rotated picture lost a release. An intermediate fix wrote keyboard signals during view construction. | The new mount releases the old client's input in a watch callback. Retired callbacks cannot send gestures or clear the new handler. Both clients see matching presses and releases. | `TestMobileServiceReconnect`, `TestMobileInputLifetime`, `TestMobileKeyboardMutualExclusionAndOverlayTouchBlock` |
| A tap released on the next target and cancelling one finger produced a right click. | Reset releases the original button once. The tests also hold queued release, scroll and key-repeat callbacks until after the target changes or the keyboard is dismissed. | `TestTouchpadRetarget`, `TestMobileDeferredInput` |
| Without the native touch bridge, covering the picture or replacing an RDP or VNC client left the right button pressed. | MyGo pointer events now use the same record of held buttons. The original client receives one release. A late release has no effect on the replacement. | `TestMobileInputLifetime/localMouse`, `TestMobileInputLifetime/localDirect`, `TestMobileServiceReconnect/rdp/local`, `TestMobileServiceReconnect/vnc/local` |
| An incomplete or volatile identity allowed cleanup. A failed preference write was lost, service errors disappeared and automatic updates overlapped a mode change. | Require a durable identity, retain failed writes for retry, report both failures and serialize transitions. | `TestCleanupNeedsDurableIdentity`, `TestModeSaveRetry`, `TestModeFinish`, `TestModeUpdateExclusion` |
| Old status or password replies survived handoff. A cancelled probe tried to launch the previous engine. A dropped stream still looked connected. | Bind status and credentials to the current connection and identity, invalidate delayed replies on regeneration and mark a lost stream disconnected immediately. | `TestModeHandoff`, `TestModeCredentialScope`, `TestModeDelayedReveal`, `TestCancelledModeStart`, `TestModeStreamDrop` |
| A slow save overwrote a display setting. An idle writer remained blocked. | Serialize writes, keep the latest display choice and let the writer exit when idle. | `TestServiceViewerWriteOrder`, `TestIdlePrefsWriter`, `TestPrefsWriter` |
| Startup removed an unrelated cache file. Navigation used the wrong inset with the IME or a hinge. A vertical fold opened the laptop keyboard and incomplete palettes lost readable text. | Limit cleanup to the app cache, use orientation and keyboard visibility for layout and supply readable fallback colors. | `TestMobileCacheScope`, `TestMobileAdaptiveInsets`, `TestMobileVerticalFold`, `TestMobilePartialPalette` |
| Back missed split selections and editors. Hidden status changes caused multiple redraws. | Dismiss the top surface first and refresh once with the latest status on return. A cancelled Back preview retains input. | `TestMobileModalAndWideBack`, `TestMobilePredictiveBack`, `TestMobileHiddenStatus` |
| Two slow tray clicks acted as a double click, tabs shared a control key during a switch and an idle toast stayed visible. | Use elapsed time for clicks, give each tab distinct controls and expire the toast without user input. | `TestTrayClickRouter`, `TestTabSwitchDrawsControlsInTabAtOnce`, `TestToastExpiresWhileIdle` |

The runs also covered read-only input, Ctrl/Command mapping, mouse releases with an empty button mask, navigation, backgrounding, returning to the foreground and closing a tab. Four additional checks covered Android multi-display routing, pointer coordinates on a scaled picture, coalescing moves and preserving releases when the queue is full. These runs did not exercise a physical Android keyboard, a real RDP or VNC server, two-computer input, a privileged install or a native macOS session.

## Device identity

| Scenario | Status | Evidence |
|---|---|---|
| Device ID survives application restart | Verified (Windows) | platform notes: Secrets, App (ARM64 package) |
| Device ID survives EasyTier reconnection | Verified (Windows) | platform notes: Remote x64 VM (the session resumed after the node restarted) |
| Device ID unchanged when the network address changes | Verified (Windows) | platform notes: Listener rebinding; the ID derives from the device key only |
| Identity restored securely from backup | Verified (Windows) | platform notes: Identity backup; `a_backup_restores_the_same_identity_and_only_with_its_passphrase` |
| Cryptographic identity mismatch rejected | Tested | `a_changed_host_key_is_refused` |

## Authentication

| Scenario | Status | Evidence |
|---|---|---|
| Temporary password works | Verified (Windows) | platform notes: Sessions |
| Refreshing the temporary password invalidates the old one | Verified (Windows) | platform notes: Engine (`smoke.sh user` regenerates); the old record is replaced in memory |
| Permanent password works | Verified (Windows) | platform notes: Sessions |
| Temporary and permanent passwords independently enabled | Tested | the two OPAQUE slots; `connect_without_asking_and_the_accepted_passwords_decide_admission` |
| Invalid passwords rejected | Verified (Windows) | platform notes: Sessions; `refusals_are_named` |
| Repeated failures rate-limited | Tested | `an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff` |
| Trusted devices can be revoked | Tested | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## EasyTier networking

| Scenario | Status | Evidence |
|---|---|---|
| Two devices join a standard EasyTier network | Verified (Windows ↔ Windows) | platform notes: EasyTier in the engine, Remote x64 VM |
| Only standard EasyTier settings are needed | Verified | server address, network name and secret ([networking.md](networking.md)) |
| Device ID resolution without IP addresses | Verified | platform notes: Sessions, Remote x64 VM |
| No-TUN connectivity | Verified (Windows) | platform notes: S1 EasyTier spike, Firewall prompts |
| Dynamic addresses do not break identity | Verified (Windows) | platform notes: Listener rebinding |
| Network interruption handled cleanly | Verified (Windows) | platform notes: Remote x64 VM; `a_dropped_session_resumes_without_a_new_login` |
| Several networks joined at once, one Device ID | Verified (macOS, two engines on one Mac) | platform notes: 0.3.2; a session resumes through another joined network |

## Remote desktop

| Scenario | Status | Evidence |
|---|---|---|
| Remote screen viewing | Verified (Windows) | platform notes: The VM's real desktop, Screen video |
| Mouse control | Verified (Windows) | platform notes: The helper (a click on the UAC secure desktop) |
| Keyboard control | Verified (Windows) | platform notes: Typing into Windows 11 Notepad |
| Multi-monitor selection | Verified (Windows VM) | platform notes: Displays |
| DPI coordinate mapping | Tested | the input mapping tests over the virtual desktop; a mixed-DPI setup has not been tried |
| Disconnection releases resources | Tested | held keys and buttons released, capture and encoder dropped with the session |
| The picture returns after a dark display | Tested | platform notes: Encoders in the dark, No picture after a dark display, Session to a dark display (user mode on Windows; the helper modes and the Mac mini host pending) |

## Authorization and safety

| Scenario | Status | Evidence |
|---|---|---|
| Confirmations grant only requested permissions | Tested | `confirmations_grant_only_what_was_asked_and_flag_new_keys` |
| Revocation stops unauthorized access | Tested | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## Application lifecycle

| Scenario | Status | Evidence |
|---|---|---|
| No automatic startup by default | Verified (Windows) | platform notes: App (ARM64 package) |
| No privileged service installed by default | Verified (Windows) | the helper installs only when asked, with one administrator prompt |
| Exit stops networking | Verified (Windows) | platform notes: App (killing the GUI ends the engine) |
| No permanent networking daemon remains | Verified (Windows) | platform notes: The helper (uninstall leaves nothing) |
| Configuration paths displayed | Verified (Windows) | About → Diagnostics (data and logs folders) |
| No window at a start in the tray | Tested | platform notes: White window at sign-in (the main window exists only while shown; a real sign-in pending) |

## Build and release

| Scenario | Status | Evidence |
|---|---|---|
| Each platform builds | Verified | local Windows ARM64 and x64; CI on macOS Apple silicon and Intel |
| Rust native libraries load | Verified | ABI smoke test on Windows and macOS CI |
| GUI works with the packaged core | Verified (Windows) | platform notes: App (ARM64 and x64 packages) |
| CI artifacts are real packages | Verified (Windows x64) | platform notes: Remote x64 VM (the CI installer) |
| Release checksums match | Verified (0.1.0) | the downloaded `Kyokai.Setup.0.1.0.arm64.exe` matches `SHA256SUMS.txt`; 0.1.0 lists the installers under their names with spaces, later releases under the names GitHub serves |
| Missing signing reported | Verified | unsigned builds are labelled; the helper refuses unsigned updates without a prompt |
| README acknowledgements | Done | README, Acknowledgements |
| Third-party obligations | Done | [third-party.md](third-party.md), `THIRD_PARTY_NOTICES.md`, `RUST_LICENSES.txt` |

## Two-computer acceptance (§27)

| Step | Status | Evidence |
|---|---|---|
| 1 Network setup on a standard server | Verified (Windows ↔ Windows VM) | platform notes: Remote x64 VM |
| 2 B shows its Device ID and a password | Verified | Home |
| 3 A connects by Device ID and password, no IP address | Verified | platform notes: Remote x64 VM |
| 4 Remote desktop control | Verified | platform notes: The VM's real desktop |
| 5 Exit ends sessions and networking, releases resources | Verified (Windows) | platform notes: App |

macOS: capture, input and the helper ran on one Mac ([platform-notes.md](platform-notes.md),
"macOS"); the list waits for the rest of the Mac pass.
