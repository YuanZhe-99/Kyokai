# Platform notes

Kyokai supports **Windows**, **macOS**, **Linux**, and **Android (controller only)**. This document summarizes OS-specific integration for capture, codecs, input, clipboard, credential storage, privileged helpers, and packaging, along with RDP/VNC compatibility, verification coverage, and known platform limitations.

## Platform overview

| Platform | Architectures | Role | Privileged Helper | Capture & Video Codecs | Input & Clipboard | Credential Store | Packaging |
|---|---|---|---|---|---|---|---|
| **Windows** | x64, ARM64 | Host & Controller | `KyokaiHelper` Windows Service (`LocalSystem`) + Session Agent | DXGI Desktop Duplication (+ GPU scaling) / GDI fallback; Media Foundation hardware H.264/HEVC/VP9 + `libvpx`/`libaom` | `SendInput` + low-level hook; Windows clipboard (`PNG`, `CF_DIBV5`, `CF_DIB`, `CF_HDROP`) | DPAPI (`master.key`) | Per-user NSIS `.exe` installer, portable `.zip` |
| **macOS 14+** | Apple silicon (`arm64`), Intel (`x64`) | Host & Controller | `com.yuanzhe.kyokai.helper` LaunchDaemon (`root`) + LaunchAgent (`Kyokai Helper.app`) | ScreenCaptureKit + `CGVirtualDisplay` (Virtual Retina); VideoToolbox hardware H.264/HEVC + `libvpx`/`libaom` | Core Graphics HID events + `CGEventTap`; AppKit pasteboard (`public.png`, `public.tiff`, files) | Login Keychain (user) / System Keychain (helper) | Signed `.app` & `.dmg` |
| **Linux** | x64, ARM64 | Host & Controller | `kyokai-helper.service` (`systemd`, `root`) + global `kyokai-agent.service` | X11 MIT-SHM & Wayland PipeWire (XDG Desktop Portal); VA-API H.264/HEVC encode, system FFmpeg decode + `libvpx`/`libaom` | X11 XTest / Wayland RemoteDesktop portal + GTK 4 capture controller; Portal / `ext-data-control` / X11 `INCR` clipboard | Secret Service (user) / `systemd-creds` `master.cred` (helper) | `.deb`, `.tar.gz` (`install.sh`), `.AppImage` |
| **Android 8.0+** | ARM64 (`arm64-v8a`) | Controller only | Single-process app (`SessionService` + `TaskGuardService`) | NDK `AMediaCodec` + `AImageReader` NV12 hardware H.264/HEVC + `libvpx`/`libaom` software fallback | Native `TouchBridge` touchpad, M3 computer keyboard, Foldable Laptop Mode; Android clipboard + file Save/Share | Android Keystore (`"kyokai-master"`) | Signed 16 KB-aligned `.apk` |

## Windows

- **Capture, scaling, and codecs**: Uses RustDesk's DXGI Desktop Duplication with a 4-tap bilinear GPU scaling/rotation shader (`dxgi/scale.rs`) and automatic GDI fallback (retrying DXGI every 2 s around UAC transitions). Hardware encoding and decoding use Media Foundation (D3D11 HEVC/H.264 hardware; software fallback for VP9 or Windows N/Server editions lacking Media Foundation). `kyokai_core.dll` links the MSVC C runtime statically and imports only system DLLs.
- **Privileged helper and desktop isolation**: `KyokaiHelper` runs as `LocalSystem` in Session 0 (`%ProgramFiles%\Kyokai\helper`, `%ProgramData%\Kyokai\state`, inbound firewall rule `Kyokai helper`), spawning `kyokai-svc agent` in the active console session (`winsta0\default`) so sessions seamlessly follow user desktops, elevated UIPI windows, UAC secure desktops, and the lock/sign-in screen. Remote clipboard PNG decoding runs in `kyokai-svc clip-image` under the console user's non-elevated limited token, and file transfers impersonate the console user.
- **UI and IPC specifics**: `internal/gui/winpartial` defaults `MYGO_PARTIAL=0` on Windows ARM64 before MyGo's Direct3D 11 compositor initializes to prevent Qualcomm Adreno partial-redraw artifacts while keeping full GPU rendering and Mica vibrancy. User-mode `AF_UNIX` sockets live under `%TEMP%\kyokai` (avoiding stale `AppData` reparse/socket lock behavior). Windows hosts support full session actions: **Lock screen**, **Lock when the session ends**, **Ctrl+Alt+Del** (via `SendSAS` in helper modes), **Block their keyboard and mouse**, and **Privacy mode** (`WDA_EXCLUDEFROMCAPTURE`).
- **Audio & sleep**: Captures WASAPI loopback on the default render device (reopening automatically on endpoint changes and pacing silence flush cleanly to prevent crackling) or selected capture devices, and opts out of `EcoQoS` throttling during active streaming.

## macOS

- **Permissions and signing**: Requires **Screen Recording** (capture and system audio) and **Accessibility** / **Device Control and Data Access** (remote input and `CGEventTap` keyboard grab), plus **Microphone** (only when sharing an audio input) and **Camera** (only for NanoKVM USB). Release `.app` bundles and `.dmg` images are signed with an Apple Development certificate (stable Team ID, hardened runtime, secure timestamp) so macOS TCC privacy grants and Keychain "Always Allow" persist across updates and helper self-updates verify strictly via `codesign --verify --deep --strict`. Because builds are not Apple-notarized, downloaded copies require clearing quarantine once (`xattr -dr com.apple.quarantine /Applications/Kyokai.app`).
- **Capture, Virtual Retina, and codecs**: Captures via ScreenCaptureKit with window-level exclusion for Kyokai processes, encodes/decodes H.264 and HEVC in hardware via VideoToolbox (NV12 throughout), and supports **Dynamic resize** via an in-process `CGVirtualDisplay` (**Virtual Retina display**, 2× HiDPI, configured through `kyokai-svc display-mode`, including headless Macs without a physical display attached).
- **Privileged helper**: Ships `Kyokai Helper.app` (`com.yuanzhe.kyokai.helper`, `LSUIElement = true`) inside `Contents/Resources/bin` so macOS tracks its TCC grants distinctly as **Kyokai Helper**. Installs `com.yuanzhe.kyokai.helper` (LaunchDaemon as `root`) and `com.yuanzhe.kyokai.agent` (LaunchAgent in `/Library/LaunchAgents` running in graphical sessions and at the login window), storing its master key in the System keychain.
- **Signal safety and app behavior**: Installs `SIGCHLD` with `SA_ONSTACK` before starting EasyTier's runtime so Go's signal stack stays compatible with macOS subprocesses (`networksetup`). Detects login-item launches inside `applicationDidFinishLaunching:` (`LaunchedAsLoginItem`) and hides the Dock icon when minimized to the menu bar.

## Linux

- **X11 and Wayland support**: Automatically detects Wayland (`$WAYLAND_DISPLAY` / `$XDG_SESSION_TYPE`) or X11 (`$DISPLAY`).
  - **Wayland**: Uses the XDG Desktop Portal (`RemoteDesktop` + `ScreenCast`, falling back to `ScreenCast` alone on wlroots compositors without RemoteDesktop) with persistent restore tokens (`portal-token`), PipeWire video streams, and PipeWire audio capture. Because Wayland hides global window geometry, Kyokai minimizes its own windows during remote control and suspends video/input (`kyokai.shown`) if reopened while **Hide Kyokai from capture** is enabled.
  - **X11**: Uses RandR monitor discovery, user-private MIT-SHM capture (blacking out visible Kyokai window regions via X-Resource / `_NET_WM_PID`), XTest input injection with a cached `XKeymap` for fast Unicode typing, and DPMS display wake.
- **Codecs and keyboard grab**: Hardware H.264 (`cros-codecs`) and HEVC (`va/hevc.rs` directly on `libva` with packed VPS/SPS/PPS/slice headers) encoding via VA-API; H.264 and HEVC decoding via runtime-loaded system FFmpeg (`libavcodec` 58–62) alongside static `libvpx`/`libaom` software codecs. Keyboard grab uses GTK 4 (`libgtk-4.so.1`, `GtkEventControllerLegacy` at `GTK_PHASE_CAPTURE`) paired with `XGrabKeyboard` on X11 or `gdk_toplevel_inhibit_system_shortcuts` on Wayland.
- **Secrets, helper, and packaging**: User mode persists secrets in the Secret Service (GNOME Keyring / KWallet), automatically deferring without hanging if the desktop session is locked at login and reopening once unlocked. The privileged helper (`kyokai-helper.service` + global user `kyokai-agent.service`) seals its master key with `systemd-creds` (`master.cred`) so **Background service** recovers unattended after reboots before desktop unlock. Packages ship as `.deb` (GTK 4, `libayatana-appindicator3-1`, `libpipewire-0.3`, `libva`, `libavcodec`), rootless `.tar.gz` (`install.sh` into `~/.local`), and `.AppImage`.

## Android

- **Single-process controller**: Runs on ARM64 (`arm64-v8a`, Android 8.0+ / API 26+) with `internal/engine` in-process (`host.serve = "none"`), `libkyokai_core.so` 16 KB page-size aligned (`-Wl,-z,max-page-size=16384`), and secrets backed by Android Keystore (`"kyokai-master"`).
- **Hardware media & UI**: Decodes H.264/HEVC via NDK `AMediaCodec` + `AImageReader` directly to NV12 (`Bitmap.UpdateYUV`) with automatic software fallback, plays 48 kHz Opus audio, renders an adaptive Material 3 Expressive shell (Material You dynamic colors on Android 12+, floating navigation island on phones, two-pane rail on tablets/foldables, Foldable Laptop Mode on horizontal half-open hinges), and runs the same Go SSH (+ SFTP/SCP), RDP, VNC, and NanoKVM clients as desktop.
- **Power & clipboard**: Disconnects active sessions and releases wake locks on background by default (optional **Keep connections in background** runs `SessionService`); swiping from Recents stops sessions and engine via `onTaskRemoved`. Bounds clipboard image reads (≤ 32 MiB / 64 MP source scaled within the local API's 786,387-byte PNG limit).

## Remote Desktop and VNC compatibility

| Server / Protocol | Authentication & Media | Supported Capabilities |
|---|---|---|
| **Windows Remote Desktop (`TermService`)** | TLS + NLA (CredSSP / NTLMv2) or TLS-only (**On the remote screen**) | RDPGFX H.264/AVC420/AVC444 (`kyokai_core` / Android `AMediaCodec`), ClearCodec, RemoteFX, NSCodec, DisplayControl dynamic resize & HiDPI scaling, audio, clipboard, scan-code input |
| **`xrdp`** (Linux) | TLS + Planar / RFX | Dynamic resize, clipboard, scan-code input |
| **`weston` (`--backend=rdp`, FreeRDP)** | TLS + RemoteFX | Dynamic resize, clipboard, scan-code input |
| **macOS Apple Screen Sharing (`RFB 003.889`)** | Apple SRP (36) / VNC Password (2) | Apple High Performance Screen Sharing (HEVC/H.264 bands + AAC-ELD audio over verified macOS loopback UDP), Apple MVS fallback, 2× Virtual Retina display, continuous trackpad scrolling, clipboard |
| **TigerVNC** | `VeNCrypt` (`X509Vnc`) / VNC Password (2) | `Tight`/`Tight-JPEG`, `ZRLE`, `ExtendedDesktopSize` live resize, UTF-8 clipboard |
| **TightVNC / UltraVNC** | VNC Password (2) (requires loopback connections enabled in server settings; UltraVNC MS-Logon/encryption plugins off) | `Tight`, clipboard, input |
| **`wayvnc`** (Wayland) | `VeNCrypt` / `RSA-AES` | `ExtendedDesktopSize` live resize, clipboard, input |

## Verification coverage

GitHub Actions (`ci.yml`) validates formatting, cross-OS `go vet`, ARB i18n catalogs, bilingual doc parity (`checkdocs`), `cargo fmt`, `cargo deny`, `govulncheck`, and `gitleaks` on every push and PR, and runs full Rust/Go test suites (including `-race` on Linux, `mygo vet`, ABI checks, and live `scripts/smoke.sh user` engine runs) across six desktop runners (`windows-11-arm`, `windows-latest`, `macos-latest`, `macos-15-intel`, `ubuntu-24.04`, `ubuntu-24.04-arm`) plus Android ARM64 NDK + Gradle APK builds with 16 KB `zipalign` verification.

Additional opt-in suites ([development.md](development.md)) cover live EasyTier multi-node failover and desktop recovery (`threenode`, `desktop_recovery_after_direct_cut`), impaired-link transport benchmarks (`linkbench`, `transportbench`, `streambench`), cross-version store upgrade tests (`TestCoreUpgrade`), native Linux X11/Wayland/VA-API and Windows DXGI/Media Foundation checks, and headless UI screenshot tests across all four locales and themes.

## Known limitations

- **Code signing & notarization**: Windows installers are unsigned (SmartScreen prompts on first launch); macOS builds are signed with an Apple Development certificate rather than Apple-notarized (browser downloads require clearing `com.apple.quarantine` once).
- **Host session actions**: **Lock screen**, **Lock when the session ends**, **Ctrl+Alt+Del**, **Block host input**, and **Privacy mode** are implemented on Windows hosts only; macOS and Linux hosts omit them.
- **Helper clipboard file sharing**: In privileged helper modes on macOS and Linux, the helper runs as `root` and disables clipboard file sharing (`files`); text and image clipboard sharing continue through the unprivileged user session agent.
- **Linux display-manager sign-in screens & Wayland window masking**: GDM and SDDM do not allow external capture on the login greeter, and Wayland does not expose foreign window coordinates for per-window blackout (Kyokai mitigates this by minimizing its windows and pausing capture/input while `kyokai.shown` is active). Linux host telemetry leaves `gpu` and `disk_io` as `null`.
- **Linux GPU decoding**: Linux viewers decode H.264/HEVC through runtime-loaded system FFmpeg (`libavcodec`) rather than VA-API/GBM because desktop Mesa GBM does not allocate portable NV12 surfaces for direct CPU readback.
- **Windows ARM64 AV1 software speed**: `vcpkg` compiles `libaom` for Windows ARM64 with `AOM_TARGET_CPU=generic` (no SIMD), so AV1 software encoding is slower there; automatic codec selection favors hardware encoders and `libvpx` VP9 first.
- **Windows `AppData` Unix sockets**: User-mode `AF_UNIX` sockets are placed in `%TEMP%\kyokai` rather than `%LOCALAPPDATA%` to avoid stale inaccessible socket files left after listener close.
- **RealVNC proprietary auth**: RealVNC Server's proprietary `RA2` authentication is unsupported; use standard VNC Password with encryption off (inside Kyokai's encrypted tunnel).
- **Android host role**: Android is controller-only (`host.serve = "none"`).
- **Official EasyTier core runtime config**: Optional official EasyTier cores briefly write an owner-only runtime TOML file containing the network secret during startup and forward inbound connections via `127.0.0.1` ([security.md](security.md)).
