# Upstream contracts

Verified API contracts, runtime behaviors, and platform quirks Kyokai relies on from upstream projects and host operating systems. Anything not documented here is not assumed.

## MyGo v1.0.0-beta.16

- **Retained, signal-driven UI**: Views construct an element tree once, binding attributes, subtrees (`ui.Dynamic`, `ui.DynamicOn`, `ui.Show`), and side effects (`ui.Watch`, `ui.Effect`) to `*ui.Signal[T]` updates. Element constructors read ambient `ui.Current()` during view construction (outside a window—such as background goroutines or unit tests—closures must capture `*ui.Context` explicitly). `Window.Update(fn)` executes on the UI thread and schedules only affected bindings and repaints. Styling uses `github.com/egoist/mygo/style` (`style.Palette`, `style.Dynamic`, `c.SetThemes`, `ui.Themed`). `ui.Image` owns `Element.Draw`, so overlays or measurement hooks on images must use `Element.DrawOver`.
- **GPU rendering and live bitmaps**: Native GPU backends (Direct3D 11 on Windows, Metal on macOS, OpenGL/Vulkan on Linux/Android, CPU fallback) run with `CGO_ENABLED=0` on desktop via `purego`. `(*ui.Bitmap).Update` and `UpdateYUV` swap pixel buffers in place without rebuilding views (an `*image.RGBA` with `Stride == 4*Width` uploads zero-copy and must remain immutable until the next update; half-size or smaller scaling is performed off the main thread in `kyokai-core` to avoid per-frame CPU box-filtering on the UI thread).
- **Platform renderer and window quirks guarded in Kyokai**:
  - **Windows ARM64 D3D11 partial redraw**: Under DirectComposition behind Mica, `DXGI_SWAP_EFFECT_FLIP_SEQUENTIAL` with `Present1` dirty rects lacks per-buffer damage age tracking on tiled Adreno GPUs and can leave untouched areas blank. `internal/gui/winpartial` defaults `MYGO_PARTIAL=0` on `windows && arm64` before `d3d11`'s `init()` (respecting explicit user env vars).
  - **Windows window bounds**: `Window.Bounds()` (`GetWindowRect`) includes ~7–8 DIP invisible DWM resize borders; Kyokai uses `ContentBounds()` / `SetContentBounds()` for accurate visible window placement across Windows, macOS, and Linux.
  - **macOS title bar & login launch**: `TitleBarHiddenInset` provides native unified-toolbar traffic-light positioning; `App.WasOpenedAtLogin` checks too early (`applicationWillFinishLaunching:`), so Kyokai inspects the launch Apple Event inside `applicationDidFinishLaunching:` (`LaunchedAsLoginItem`).
  - **Android IME suppression**: Android's `SetTextInput` triggers `imm.showSoftInput` on focus even when `NoInputMethod()` is set; mobile viewer stages omit `TextInputClient` and use non-text `Focusable()` so Kyokai's custom keyboard never collides with the system IME.
- **Input and native plugins**: `HandleInput` delivers pointer, scroll, key, and text events in DIPs (hover moves arrive with `Button == -1`), and `InputMethod(false)` detaches the local IME strictly while the remote picture holds focus. Because toolkit key events omit physical scan codes, left/right modifiers, lock keys, and OS shortcuts (`Win`, `Alt+Tab`, `Cmd+Tab`), Map and Translate keyboard modes rely on `kyokai-core`'s native keyboard grab. MyGo bundles `plugins/terminal` (`libghostty-vt`) and `plugins/loading` (`loading-dev`).
- **Updater & packaging**: `go tool mygo keygen -o <dir>` creates an Ed25519 signing pair (always pass `-o` so the shared default directory is never overwritten); `mygo build` packages native bundles, embeds `resources/<goos>-<goarch>/`, signs macOS Mach-O binaries with `--options runtime --timestamp` when `-sign` is passed, and emits signed whole-app updates and binary deltas when `MYGO_UPDATER_PRIVATE_KEY` is set.
- **purego constraints**: On Windows, DLLs load via `syscall.LoadLibrary`/`LoadLibraryEx`; callbacks are finite (~1,000–2,000) and cannot pass floats; on Windows ARM64, FFI calls cannot pass float parameters at all.

## EasyTier v2.7.2

- **Source & licensing**: Pinned stable release (`v2.7.2`, commit `2d5d1c9`, LGPL-3.0, Rust 2024 edition). Built without TUN (`no_tun`), `faketcp`, `upnp`, or `tcp-hole-punching`; requires `dns-resolver` for STUN TXT/DNS resolution.
- **Build considerations**: Requires external `PROTOC` (without it, upstream's build script attempts an unverified download on Windows); `ring` requires Clang on `aarch64-pc-windows-msvc`; `core/third_party/thunk-noop` replaces EasyTier's `thunk-rs` step so Windows builds keep the static CRT instead of relinking `msvcrt.dll`.
- **Embedding & data plane**: `create_native_instance(TomlConfig)` must execute inside an entered Tokio runtime (`Runtime::enter`). `data_plane_tcp_bind`/`connect` and `data_plane_udp_bind` expose IPv4 streams over EasyTier's in-process `smoltcp` stack (streams close if the node's virtual IPv4 changes). Under `no_tun`, packets to the node's virtual IPv4 forward to `127.0.0.1:<port>` unless restricted by `tcp_whitelist`/`udp_whitelist`.
- **Peers, routes, and security**: Route snapshots include `inst_id`, `hostname` (≤ 32 chars), IPv4, NAT type, and latency (`peer_id` is ephemeral; unreachable routes purge after 90 s). Any network member can spoof `inst_id` or `hostname`, so EasyTier routes serve only as discovery hints. Direct connections dial only peers exposing a listener; setting `disable_p2p` disables direct paths bidirectionally. EasyTier's legacy shared-secret cipher uses one static per-network AES-128-GCM key without forward secrecy, which is why Kyokai runs full end-to-end Noise + ML-KEM encryption on top.
- **Supported server URL schemes**: `tcp`, `udp` (default `11010`), `wg` (`11011`), `quic` (`11012`), `ws` (`80`), `wss` (`443`); connector-only discovery schemes `http`/`https`/`txt`/`srv` are not enabled for user network URLs.
- **macOS `SIGCHLD` quirk**: On macOS, EasyTier runs `networksetup -listallhardwareports` via `tokio::process`, causing `signal-hook-registry` to install a `SIGCHLD` handler without `SA_ONSTACK`—which aborts a Go host process. Kyokai pre-installs `SIGCHLD` with `SA_ONSTACK` before starting the network runtime.

## RustDesk 1.5.5

| Upstream component | License | Kyokai usage |
|---|---|---|
| `libs/scrap/src/dxgi/{mod,gdi,hdr}.rs` | AGPL-3.0 (MIT base) | Vendored and decoupled in `core/third_party/rustdesk-dxgi` (no `hbb_common`, `base`, Magnification, or `libyuv`); adds GPU scaling/rotation (`dxgi/scale.rs`), reusable staging textures, and explicit `TimedOut` handling for still screens |
| `libs/scrap/src/common/{vpxcodec,vpx,aom}.rs` + `vpx_ffi.h`/`aom_ffi.h` | AGPL-3.0 | Vendored in `core/third_party/rustdesk-codec` with pre-generated bindings, forced key-frame flag, dynamic bitrate updates, zero look-ahead (`g_lag_in_frames = 0`), and VP9/AV1 profile 1 I444 support |
| `src/server/video_qos.rs` | AGPL-3.0 | Vendored in `core/third_party/rustdesk-qos` |
| `libs/enigo` | MIT | Reference design for virtual-desktop absolute pointer mapping (`MOUSEEVENTF_VIRTUALDESK`) and scan-code key handling |
| `libs/hbb_common`, `rustdesk-org/hwcodec` | No license grant | **Never copied or used** |

- **DXGI still-screen timeout**: `AcquireNextFrame` returns `DXGI_ERROR_WAIT_TIMEOUT` (`io::ErrorKind::TimedOut`) whenever a screen is unchanged; Kyokai treats it as an idle frame rather than tearing down capture.
- **Software codec contracts**: `libvpx` 1.16.0, `libaom` 3.15.2, and `Opus` 1.6.1 are built via pinned `vcpkg` (`2026.10.16`). Both `libvpx` and `libaom` honor per-frame `VPX_EFLAG_FORCE_KF`/`AOM_EFLAG_FORCE_KF` and zero-lag real-time encoding without draining delays. `vcpkg` compiles `libaom` for Windows ARM64 with `AOM_TARGET_CPU=generic` and `libvpx` without SVE.

## NanoKVM USB

Protocol details follow Sipeed's `NanoKVM-USB` specification (commit `1d1dd5e`, design reference only, no code copied):
- Composite USB hub exposing a MacroSilicon UVC capture card (vendor `0x345F`, decimal `VendorID_13407` on macOS) and a CH340 serial port (`1A86:7523`).
- UVC MJPEG delivers up to 1080p/50 fps, 1440p/30 fps, or 720p/60 fps with embedded Huffman tables (initial partial frames without EOI markers are dropped cleanly).
- Serial runs at 57,600 baud 8N1 using CH9329 frames (`57 AB 00 <cmd> <len> <data> <checksum>`): `0x01` `GET_INFO` (firmware version, USB connection, Num/Caps/Scroll lock LEDs), `0x02` 8-byte USB HID boot keyboard report, and `0x04` absolute mouse report (`0–4095`, buttons, wheel).

## VA-API (`cros-codecs` / `cros-libva`)

- `cros-codecs` expects ChromeOS `minigbm` NV12 buffers that standard desktop Mesa GBM refuses to allocate; Kyokai supplies driver-allocated VA surfaces directly for H.264 encoding (`cros-codecs` 0.0.6, full entry point, max QP 38).
- Because `cros-codecs`'s low-delay H.264 predictor emits a non-IDR I-frame on `force_keyframe`, Kyokai reopens the H.264 encoder when a true IDR key frame is requested.
- For HEVC encoding, Kyokai calls `cros-libva`'s raw `libva` bindings directly (`va/hevc.rs`) and writes packed VPS/SPS/PPS headers (`VAEncPackedHeaderTypeHEVC` type 1) and per-slice headers (type 3, matching `hevc_vaapi` parameters: CTB 32→8, transform 4→32 depth 3, AMP on, no SAO/TMVP, coded buffer `3 × W × H + 64 KiB`).
- Because desktop VA-API `USER_PTR` decode surfaces return driver-specific Y-tiled layouts instead of linear pitch, Linux decoding uses runtime-loaded FFmpeg rather than VA-API readback.

## FFmpeg (`libavcodec`)

On Linux, `ff.rs` loads the system's `libavcodec` (`58–62`) via `dlopen` at runtime (no FFmpeg binaries shipped):
- Relies on stable initial struct field layouts of `AVFrame` and `AVPacket` (`AV_CODEC_ID_H264 = 27`, `AV_CODEC_ID_HEVC = 173`, `AV_PIX_FMT_YUV420P = 0`, `YUVJ420P = 12`) with 64 zero padding bytes after packet payloads and single-threaded `flags=+low_delay` decoding.

## Operating systems

- **Windows**: Unprivileged processes cannot capture UAC secure desktops or lock screens and are blocked by UIPI from injecting input into elevated windows; privileged helper modes run a `LocalSystem` session agent in the active console session.
- **macOS**: ScreenCaptureKit excludes Kyokai windows via content filters (ignoring window sharing type); macOS Sequoia and later prompt monthly for persistent screen capture unless entitled; TCC privacy grants bind to the code signature's Team ID; local network discovery triggers a one-time Local Network permission prompt for non-root processes. VideoToolbox uses length-prefixed NALUs converted to/from Annex B (`annexb.rs`) and BT.601 limited-range NV12 throughout.
- **Linux**: X11 supports MIT-SHM capture, XTest injection, and `XGrabKeyboard`; Wayland requires XDG Desktop Portal `ScreenCast`/`RemoteDesktop` consent (with persistent restore tokens) and `gdk_toplevel_inhibit_system_shortcuts`.
