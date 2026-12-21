# Remote desktop

How Kyokai captures, encodes, transports, decodes, displays, and controls a remote desktop, along with audio, sleep management, clipboard and file sharing, and live host status telemetry.

## Video

### Pipeline stages

| Stage | Where | Implementation |
|---|---|---|
| **Capture** | Host engine / agent | **Windows**: RustDesk DXGI Desktop Duplication (`core/third_party/rustdesk-dxgi`) with automatic GDI fallback (retrying DXGI every 2 s around transient interruptions such as UAC prompts). **macOS**: ScreenCaptureKit stream at pixel resolution. **Linux**: X11 MIT-SHM root capture or Wayland PipeWire stream via XDG Desktop Portal. Unchanged screens emit no frames and never count as display loss. |
| **Scale & color** | Host engine / agent | Windows DXGI uses a 4-tap bilinear GPU shader (`dxgi/scale.rs`, exact 2×2 average for 4K → 1080p) and GPU rotation into one reusable staging texture per size; ScreenCaptureKit scales on the GPU on macOS; GDI/CPU captures use cached nearest-neighbor scaling. `BGRA → NV12` processes two rows per pass (with bit-exact `aarch64` NEON paths for unscaled and 2× downscale); `libvpx`/`libaom` take planar I420 or I444 (BT.601 limited range). After 250 ms of stillness following motion, one sharpening P-frame is sent when queue room permits. |
| **Hardware encode** | Host engine / agent | **Windows**: Media Foundation H.264/HEVC/VP9 (one async GPU encoder verified over its first 30 black frames, falling back to synchronous software or other codecs; low-latency CBR, quantizer capped at 38, no B-frames, `CODECAPI_AVScenarioInfo` display-remoting, GOP 65,535 so key frames are on-demand only, pooled reusable input/output samples with zero per-frame allocations). **macOS**: VideoToolbox hardware H.264/HEVC (`vt.rs`, real-time, no frame reordering, 1.5× 1 s peak cap, NV12 pixel-buffer pool, Annex B output). **Linux**: VA-API H.264 (`cros-codecs`) and HEVC (`va/hevc.rs` directly over `libva` with packed VPS/SPS/PPS/slice headers), CBR with max QP 38. |
| **Software encode** | Host engine / agent | `libvpx` (`vp9-sw`, `vp8`) and `libaom` (`av1`) via `core/third_party/rustdesk-codec`: real-time CBR, zero look-ahead, on-demand key frames; VP9 profile 1 and AV1 profile 1 carry 4:4:4 full colour. |
| **Transport & pacing** | Host session | Encrypted chunks of 2–64 KiB (`chunk_plaintext_size`) over QUIC-BBR, KCP-Turbo, or paced TCP (1.25× target during congestion, control messages prioritized). `DeliveryControl` bounds in-flight frames, bytes, and age from cumulative `received` / `0x0A` ACKs. Direct capture holds 1 frame; helper agent link holds 4 frames. `SessionDiag` samples every 100 ms into an 8 s ring classifying ≥ 200 ms spikes without recording user content. |
| **Forwarding queue** | Controller engine | Cumulative ACK triggers on the last chunk before GUI reads. Enforces `MAX_FRAME_BYTES` (32 MiB − 64 B), 48 MiB shared multi-stream reassembly ceiling, and up to 48 frames per stream (`media::PROD_KEEP_FRAMES`) within 64 MiB total (`MAX_QUEUE_BYTES`). Requests a key frame (≤ 1/s per stream) if ≥ 3 queued frames span 200 ms of arrival time, or skips to the latest key frame on overflow. |
| **Decode & convert** | GUI (`kyokai_core`) | Windows Media Foundation (D3D11 HEVC/H.264 hardware, software VP9), macOS VideoToolbox, Linux system FFmpeg (`libavcodec` 58–62), Android NDK `AMediaCodec`, plus `libvpx`/`libaom` software decoders and `zune-jpeg` for NanoKVM MJPEG. Frames behind newer queued frames run decode-only (`core.Skip`, zero allocation). Full-size even-dimension 4:2:0 YUV streams decode directly to packed NV12 for `Bitmap.UpdateYUV`; `raw-rgba` and `mjpeg` decode to RGBA; half-size downscaling folds into `convert.rs`. |
| **Present** | GUI | Three lazily allocated per-format bitmap slots per display (shown, ready for main thread, decoding). Never blocks decoding on UI painting; tabs hidden for 2 s throttle requested FPS to 2 fps without changing the user's cap, immediately restoring full FPS and requesting a key frame on return. |

### Encoder resilience and stream recovery

- **Hardware encoder lifecycle**: If a hardware encoder fails at runtime (or stays silent for 2 s while fed frames, as some GPUs do when the display is off), the capture source ends and session recovery opens a fresh source—retrying hardware once the display reports on, or selecting a safe automatic software size if hardware remains unavailable, and reporting the active encoder in `video-start`. On Windows, GPU encoding starts only after the display reports on (waking dark displays for up to 2 s first).
- **Host recovery ladder**: If frames stop, an open fails, a required frame is 5 s overdue (excluding full ACK windows), or a `recovery`-capable viewer reports `no-picture` for 5 s, the host steps asynchronously through: immediate reopen → reopen after 2 s → next mutual codec (retrying the primary codec after 60 s clean, up to twice) → a `raw-rgba` placeholder carrying the structured reason (`asleep`, `no-display`, `agent`, `no-encoder`, `no-codec`, `cannot-capture`, `nanokvm`) while retrying capture after 2 s, 4 s, 8 s, and every 10 s. Unacknowledged key frames already in flight suppress redundant key-frame requests. On desktop switches (lock screen, sign-in, UAC), helper agents reopen capture on the active input desktop (using GDI briefly on still lock screens while retrying DXGI every 2 s).
- **Viewer watchdog**: If no decoded picture arrives for 2 s while the host reports sending frames, the viewer shows **Recovering the picture…** and requests a key frame; after 5 s it sends `no-picture`; after 10 s (or on non-retryable placeholders) it displays **Reconnect**.

### Codec selection, hardware switch, and full colour (4:4:4)

After receiving the controller's `codecs` list (waiting up to 1 s on initial start), the host sends `codec-offer` in preference order: hardware HEVC (when a hardware HEVC encoder is available and the controller decodes HEVC in hardware) → hardware H.264 / Media Foundation VP9 → software VP9 (`vp9-sw`), AV1, VP8.

- Choosing a specific codec in **Quality › Codec** moves it to the front while preserving fallbacks.
- Turning **Hardware codec** off sends only software codecs (`vp9-sw`, `av1`, `vp8`, plus `mjpeg` for NanoKVM) so both sides avoid faulty GPU drivers.
- Turning **Full colour (4:4:4)** on prioritizes 4:4:4-capable software VP9 and AV1 (I444 chroma at every pixel for crisp colored text).
- On Windows, HEVC decoding uses Direct3D 11 hardware only (preventing software decoder failures on tiled hardware encoder bitstreams).

### Multi-display viewing and cursor

- **Separate panes & cross-pane dragging**: Multi-monitor hosts report displays with the primary first. Opening another display in a separate pane opens an independent session per display (preventing duplicate display panes). On desktop with `multi-display`, dragging across panes of the same host continues through the originating session while tagging pointer coordinates with the target display index.
- **Combined canvas & profiles**: **All displays** and **Select & arrange displays…** multiplex up to 6 displays in one session (`displays-watch`, `0x06` chunks), supporting **Host layout**, **Side by side**, **Stacked**, **Grid**, custom snapped/gapped dragging, and reusable **Multi-display profiles** ([gui.md](gui.md#connections)).
- **Pointer overlay**: Because DXGI and ScreenCaptureKit omit the OS cursor, hosts send `cursor` updates (≤ 60 Hz) rendered as a subtle click-through ring so remote pointer position stays visible even when the host OS hides its cursor.

## Quality and bandwidth

The host combines RustDesk's `VideoQoS` (`MAX_FPS = 240`) with `video::DeliveryControl`:

- **Adaptive rate control**: 1 Hz RTT probes (`test-delay`) and cumulative frame ACKs track acknowledged payload goodput and excess queuing delay above baseline RTT. Sustained queuing or delayed ACKs reduce target bitrate (up to 25% per step, one cut per flight shared across 80 ms / 1 s checks) and step down frame rate under scarcity to preserve per-frame sharpness. Clean, timely ACKs recover bitrate even while a new frame is in flight; path switches reset old route timing samples. Idle screens never drag down pacing estimates.
- **Bitrate scaling & budgets**: Starts from RustDesk's resolution base bitrate × quality ratio, scaled sublinearly above 30 fps (`video::bitrate_kbps_for_fps`, up to 2× at 240 fps) with hardware H.264/HEVC low-bitrate boosts and VBV burst caps, capped at **150 Mbit/s** per stream. When watching `N` displays together, total bitrate caps at `1.8×` the largest single stream (minimum 250 kbit/s per stream), weighting the display receiving input `1.5×`.
- **Presets & caps**:
  - **Faster** (ratio `0.5`): Favors frame rate; on a single desktop with **Resolution › Auto**, can step down through `2160 → 1440 → 1080 → 720` after 8 active seconds of congestion and step back up to the starting size after 20 clear seconds.
  - **Balanced** (ratio `0.67`, ~1.4 Mbit/s at 1080p) and **Sharper** (ratio `1.5`): Keep native resolution under **Auto**, trading FPS for sharper frames under congestion. With **Codec › Auto**, **Sharper** prefers software AV1 then software VP9 (respecting 4:4:4).
  - **Custom**: RustDesk percentage `10%–2000%` (ratio `percent × 2 / 100`, clamped `0.2..=40`).
  - **FPS cap**: `5, 10, 15, 20, 24, 30, 45, 60, 90, 120, 144, 240` fps (default 30 fps). Active input briefly lifts FPS toward `fps_cap` for 2 s while delay < 100 ms, queue < 35 ms, and backlog < 256 KiB. Viewers also self-throttle requested FPS to ~90% of sustainable local decode rate when CPU/GPU decoding falls behind.
- **Resolution ceilings**: `auto`, `native`, `2160`, `1440`, `1080`, or `720` (short-side ceiling, preserving aspect ratio up to `32:9`, never upscaling).
- **Dynamic host resolution & macOS Virtual Retina display (`dynamic-display`)**: Windows (`CDS_FULLSCREEN`) and macOS hosts accept `display-config` (`width`, `height`, `scale`, `restore`, `virtual_display`) from sessions with `control-input`. On macOS, **Virtual Retina display** creates an in-process `CGVirtualDisplay` ("Kyokai Retina Display", 2× HiDPI when `scale >= 125`, auto-bootstrapping `2880×1800 @ 2×` on headless Macs) configured via a short-lived `kyokai-svc display-mode` subprocess (`display.select`) that picks the exact 2× point mode and mirrors the physical main display onto it, automatically promoting `auto` stream size to `native`. Helper modes forward display-mode calls over the session agent. Restoring or ending the session unmirrors and destroys the virtual display cleanly.

## Sound

When a session holds `hear-sound` and the viewer enables **Sound**, the host captures either system audio output or a chosen input device (**Settings › Access › Sound to share**, live-switchable via `sound.source`):

- **Windows**: WASAPI loopback on the default render endpoint (reopening automatically on default-device switches) or chosen capture endpoint, decoding 32-bit float or 16/24/32-bit PCM. Paced silence to flush the silence gate begins only after ≥ 4 empty device periods (≥ 80 ms) so active packets never crackle.
- **macOS**: Audio-only ScreenCaptureKit stream excluding Kyokai's own audio (covered by Screen Recording, auto-restarting every 2 s after sleep), or Core Audio input queue (requests Microphone permission).
- **Linux**: PipeWire default output monitor (`stream.capture.sink`) or selected `Audio/Source` node (`target.object`) delivered as 48 kHz stereo float.

Audio is resampled to 48 kHz stereo, encoded as 10 ms Opus low-delay packets at 96 kbit/s (`0x04` frames, gated off after 500 ms of silence), prioritized ahead of video chunks (bounded at 500 ms host-side / 200 ms controller-side), and played on the controller through an adaptive jitter buffer (starting at 80 ms, growing by 40 ms on underruns up to 400 ms, shrinking by 10 ms per 10 clean seconds down to 40 ms, trimming excess beyond +60 ms).

## Input

Remote input requires `control-input` and is validated on both ends.

- **Control-path liveness**: Input liveness depends strictly on confirmed control round trips (inbound video, audio, or cursor packets alone do not keep input unpaused). If a host sends video without a confirmed control reply for 1.5 s, or while reconnecting or queue-full, `kyokai_media_write` pauses input (path chip turns red **Paused**) and immediately drops stale moves, presses, clicks, and text.
- **No stuck keys and no replay**: Releases are never dropped—held keys and buttons are tracked and reconciled on recovery via `{"kind": "sync", held}` (`input-sync`, or explicit releases for legacy peers). Queued input is discarded across reconnects and never replayed; ending a host session releases everything held.
- **Events**: Pointer moves (coalesced to ≤ 125 Hz / 8 ms, flushed before clicks), fractional coordinates on the active display (plus raw pixel deltas in **Relative mouse (3D games)** mode via `kyokai_pointer_grab` / `kyokai_pointer_read`), wheel/trackpad scroll notches, Set-1 scan codes with `caps`/`num` lock bits (Map/Translate), Unicode text (Translate/Legacy), and named keys (Legacy).
- **Kyokai window guard**: On Windows (`SendInput`, tagged via `dwExtraInfo`), macOS (HID-level Core Graphics events), and Linux (X11 XTest / Wayland RemoteDesktop portal), pointer presses and keystrokes targeting Kyokai's own windows are dropped unless **Hide Kyokai from screen capture** is off *and* no host confirmation is pending. Releases always pass.

### Keyboard modes

| Mode | On controller | On host |
|---|---|---|
| **Map** (default) | Native grab (Windows low-level hook, macOS `CGEventTap` with Accessibility, Linux GTK 4 capture controller + X11 `XGrabKeyboard` / Wayland `inhibit_system_shortcuts`) intercepts keys by physical scan code whenever the pointer is inside a pane and Kyokai is active | Injected by scan code so the host's keyboard layout, IME (Chinese/Japanese), and system shortcuts (`Win`, `Alt+Tab`, `Cmd+Tab`) apply directly |
| **Translate** | Printable characters stay with the local layout and transmit as Unicode text; shortcuts, navigation, and modifier keys cross by scan code | Text typed as Unicode; non-text keys and shortcuts injected by scan code |
| **Legacy** | Standard GUI toolkit key/text events without a system grab | Named keys with modifiers and Unicode text |

- **Pointer-follow and safety**: The keyboard grab activates while the pointer is anywhere inside an active desktop/RDP/VNC pane (header, toolbar, clipboard panel, or picture), steps aside automatically when a menu, picker, search palette, Settings sheet, or stall (> 500 ms paused / 3 s stalled) occurs, and releases immediately if the GUI reader stops polling for 1 s so the local keyboard is never trapped.
- **Self-healing grab & indicators**: The viewer polls `kyokai_keyboard_state` twice per second and renews the grab if the OS disables it (e.g., macOS Secure Event Input, Windows hook timeout, or another X11 grab). Any key slipping past an active grab falls back to Legacy transmission instead of being dropped. Two status dots under the toolbar's **Keyboard** icon show active grab (first dot green) and key delivery health (second dot green, or amber with tooltip explanation when keys pass around the grab).
- **IME & Swap Ctrl/Cmd**: The controller's local IME is disabled strictly while a remote picture element holds focus (`InputMethod(false)`) and restored immediately on blur. **Swap Ctrl and Cmd** is on by default between macOS and Windows/Linux (and configurable on NanoKVM panes). Caps Lock and Num Lock sync automatically before letters and numpad keys.

### Session actions

Available on Windows hosts with `control-input`:

| Action | Host behavior |
|---|---|
| **Lock screen** | Calls `LockWorkStation` in the user's console session |
| **Lock when the session ends** | Sends `lock-after`; locks the workstation automatically whenever the session ends (including drops) |
| **Ctrl+Alt+Del** | Privileged helper modes only: calls `SendSAS` as `SYSTEM` (temporarily enabling `SoftwareSASGeneration` only for the call) |
| **Block their keyboard and mouse** | Installs low-level hooks blocking physical host input while allowing Kyokai's tagged input; cancelled immediately by `Ctrl+Alt+Shift+Esc`, `Ctrl+Alt+Del`, or session end |
| **Privacy mode** | Displays a black, click-through, topmost window excluded from capture (`WDA_EXCLUDEFROMCAPTURE`) over the virtual desktop and blocks host input; cancelled the same way |

macOS and Linux hosts do not expose OS-level input blocking, Privacy mode, or `Ctrl+Alt+Del` (`actions` reports availability accurately so the viewer shows only supported controls).

## Sleep

- **Keeping hosts awake**: Connected desktop and tunnel sessions hold OS idle sleep and display-sleep assertions (Windows power requests + session-agent display request, macOS `IOPMAssertion` idle/display assertions, Linux `logind` `sleep:idle` + `org.freedesktop.ScreenSaver` inhibitors) and opt out of OS throttling (`EcoQoS` on Windows, user-interactive `NSProcessInfo` activity on macOS) while streaming.
- **Waking dark displays**: If a display reports asleep/off or yields no frame for 1 s, the host wakes it (at most every 5 s: Windows `SetThreadExecutionState(ES_DISPLAY_REQUIRED)` + tagged 1-pixel nudge on the active input desktop; macOS `IOPMAssertionDeclareUserActivity`; Linux X11 DPMS wake + screensaver reset). Viewers also show **Wake it** (`wake` action) when the host reports a dark/sleeping display. A suspended or hibernated computer leaves the network and requires Wake-on-LAN or hardware outside Kyokai.

## Clipboard

- **Ordered, non-blocking sync**: Both sides watch the OS clipboard every 200 ms while `clipboard` is granted and wake immediately on incoming remote items (serialized via `clipboard::one` so AppKit pasteboard calls never race across sessions). Image conversion runs off the session loop with one active job and at most one waiting image per direction; newer copies supersede pending conversions.
- **Active-pane scoping and pause**: On desktop controllers with multiple panes, only the active front pane exchanges clipboard data (`clipboard-use` `{share, front}`); local copies made while behind transfer when that pane comes to front, while incoming copies for background panes are discarded. Moving a pane to the background cancels active file transfers, retires queued writes and incoming images, and drains any in-progress multipart document cleanly before discarding it. Turning sharing off pauses the watcher and discards pending work; re-enabling establishes a fresh baseline.
- **Format handling & safeguards**: Supports UTF-8 text (≤ 1 MiB, 4 MiB JSON ceiling) and PNG images (≤ 3 MiB wire / 3840×2160; local captures up to 32 MiB / 64 MP are scaled/recompressed to fit). Windows reads `PNG`, `CF_DIBV5`, and `CF_DIB`; macOS converts TIFF/JPEG/HEIC via `NSBitmapImageRep` and writes both `public.png` and `public.tiff`; Linux uses XDG Desktop Portal `org.freedesktop.portal.Clipboard` (GNOME Wayland), `ext-data-control`/`wlr-data-control` (KDE/wlroots), or X11 with 64 KiB `INCR` transfers and UTF-8 MIME targets; Android reads image URIs once (≤ 32 MiB / 64 MP) and scales within the [local API](architecture.md#local-api) PNG ceiling. File-list formats are ignored when `files` is not granted so screenshots carrying file URLs still share as images. Sensitive copies use confirmed `clipboard.mine` ([security.md](security.md#clipboard)).
- **Viewer history**: The controller engine sends media packet `13` to populate the viewer's in-memory clipboard panel (up to 30 entries, cleared on pane close). Under 64 MiB controller queue pressure, newer audio and clipboard entries replace older entries of the same kind.

### Files

With the separate `files` permission, copied files and folders (up to 1,000 entries and 1 GiB) stream eagerly in 64 KiB pieces (walking folders, skipping symlinks/junctions, verifying file identity during read) into a per-session directory (`Kyokai/<random>` in Windows `%TEMP%`, mode `0700` user cache on macOS/Linux, app cache on Android) and are placed on the receiver's clipboard once complete (with local sequence numbers preventing late writes from clobbering newer offers). Replacing an offer deletes the previous folder, and ending the session deletes the session folder (already-pasted files stay at their destination). On Android, received file paths appear in clipboard history with **Save** and **Share**. Windows helpers perform file I/O impersonating the console user; macOS and Linux root helpers disable file sharing.

## Host status

Controllers with a saved password or admitted key watch recent `status`-capable hosts quietly via `see-status` (never prompting, up to 16 concurrent watchers per host, no awake assertion). Hosts sample every 2 s (or every 5 s when all watchers request `slow` pace):

| Field | Windows | macOS | Linux |
|---|---|---|---|
| `cpu` `{usage, cores, user, system}` | `GetSystemTimes` | `host_statistics` (`HOST_CPU_LOAD_INFO`) | `/proc/stat` |
| `memory` `{used, total}` | `GlobalMemoryStatusEx` | `hw.memsize` + `host_statistics64` | `/proc/meminfo` (`MemTotal − MemAvailable`) |
| `gpu` `{usage}` or null | PDH 3D Engine Utilization | Busiest `IOAccelerator` utilization | `null` |
| `disk` `{used, total}` | System drive | Data volume | Home filesystem (`statvfs`) |
| `disk_io` `{read_bps, write_bps}` or null | PDH `PhysicalDisk(_Total)` | `IOBlockStorageDriver` statistics | `null` |
| `net` `{rx_bps, tx_bps, rx_total, tx_total}` | `GetIfTable2` (hardware up) | `getifaddrs` (non-loopback up) | `/proc/net/dev` (sysfs devices) |
| `battery` `{percent, charging}` or null | `GetSystemPowerStatus` | IOKit power sources | `/sys/class/power_supply` |
| `uptime_s`, `at` | `GetTickCount64` + clock | `kern.boottime` + clock | `/proc/uptime` + clock |
| `services` / `offers` | Loopback port check (30 s) & granted permissions | Same | Same |

The GUI holds a 30-second watch lease (`watch.set`, up to 8 hosts, renewed every 10 s while the main window or a status pane is open, slowing automatically when Home is hidden). Reconnects back off from 10 s to 5 minutes (`rate-limited` waits 10 minutes; rejected passwords stop watching). Samples carry controller arrival timestamps so stale figures dim after 6 s and clear after 60 s.

## macOS

| Subsystem | Implementation |
|---|---|
| **Permissions** | Screen Recording (capture + system audio), Accessibility / Device Control and Data Access (input + keyboard grab), Microphone (optional audio input), Camera (NanoKVM USB), and Keychain. GUI requests privacy permissions in-process (`kyokai_privacy_request`) and guides users to System Settings with **Reopen Kyokai** (or **Restart Kyokai Helper** in helper modes). |
| **Displays & capture** | Core Graphics active displays (excluding mirrors) captured via ScreenCaptureKit in BGRA at pixel resolution, omitting Kyokai windows via content filter when **Hide Kyokai from capture** is on (reopening live when toggled). All framework callbacks catch panics and log them. |
| **Codecs** | VideoToolbox hardware H.264 and HEVC (encode and decode), plus `libvpx`/`libaom` software codecs. |
| **Input** | Core Graphics HID events tagged as Kyokai's, mapping scan codes to Mac keycodes, syncing Caps Lock, and dropping events targeting any Kyokai process executable when guarded. |

## Linux

Wayland embeds the cursor into the captured PipeWire picture, so separate pointer coordinate queries immediately report unavailable.

| Subsystem | Implementation |
|---|---|
| **Session detection** | Detects Wayland (`$WAYLAND_DISPLAY` / `$XDG_SESSION_TYPE`), else X11 (`$DISPLAY`), else headless (`cannot-capture` placeholder). |
| **Wayland portal & capture** | Registers `com.yuanzhe.kyokai` with the XDG Desktop Portal, requests persistent RemoteDesktop + ScreenCast (falling back to ScreenCast-only, storing the restore token in `portal-token`), and reads shared-memory PipeWire frames. Because Wayland hides window geometry, the GUI minimizes Kyokai windows during active remote control and signals `kyokai.shown` if reopened (freezing video and blocking input while guarded). |
| **X11 displays & capture** | RandR monitors captured via user-private MIT-SHM (detached immediately after server attach). When **Hide Kyokai from capture** is on, visible Kyokai window regions (identified via X-Resource / `_NET_WM_PID` + executable) are masked black in the captured frame. |
| **Codecs** | VA-API hardware encoding for HEVC (`va/hevc.rs`) and H.264 (`cros-codecs`, low-delay CBR, QP ≤ 38), plus `libvpx`/`libaom` software encode/decode and runtime-loaded system FFmpeg (`libavcodec` 58–62) for low-delay H.264/HEVC decoding. |
| **Input & power** | X11: dedicated `kyokai-x11-input` thread using XTest, evdev+8 scan codes, cached `XKeymap` for fast Unicode typing (packing only absent characters into batched `ChangeKeyboardMapping` slices), and DPMS display wake. Wayland: RemoteDesktop portal calls on the portal thread with pipelined 64-character text batches. |
