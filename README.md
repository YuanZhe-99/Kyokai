# Kyokai (鏡界)

**Kyokai (鏡界)** is a native cross-platform remote desktop and encrypted service-tunnel application for **Windows, macOS, Linux, and Android (controller)**, built in Go with [MyGo](https://github.com/egoist/mygo) and a shared Rust core library (`kyokai-core`).

**[English Documentation](doc/en-us/README.md)** · **[中文文档](doc/zh-cn/README.md)** · **[User Guide](doc/en-us/user-guide.md)** · **[用户指南](doc/zh-cn/user-guide.md)** · **[Changelog](doc/en-us/version-history.md)**

---

## Overview & Use Cases

Kyokai connects devices using a deterministic `4x4` **Device ID** (such as `e4a9 1c08 7b3d 2f10`) over standard [EasyTier](https://github.com/EasyTier/EasyTier) peer-to-peer networks, shared EasyTier and Tailscale networks exposed by the local **EasyTier MyGo App Network Assistant**, local LAN mDNS discovery, or direct IP/domain addresses—without requiring a virtual network adapter, administrator privileges, or a custom coordination server.

Primary scenarios:
- **Interactive remote desktop & unattended workstation access**: Hardware-accelerated multi-display streaming up to 240 fps with hybrid post-quantum end-to-end encryption, scan-code keyboard mapping, bidirectional clipboard/file copy, and optional boot-time background service access.
- **Zero-exposed-port remote administration**: Built-in **SSH** (GPU terminal + SFTP/SCP file manager), **Remote Desktop (RDP)**, and **VNC / Apple Screen Sharing** clients tunneled strictly to the host's loopback interface so no service ports listen on public networks.
- **Hardware-level KVM over IP**: Local and remote HDMI video + USB HID control of a target machine wired to a host's **Sipeed NanoKVM USB**, including BIOS/UEFI setup and OS recovery.
- **Mobile & foldable workstation control**: Full Android controller (`arm64-v8a`) with Material Design 3 Expressive adaptive navigation, multi-touch touchpad, computer keyboard layers, and **Foldable Laptop Mode**.

## Supported Platforms

| Platform | System Requirements | Architectures | Role | Package Formats | Implementation Highlights |
|---|---|---|---|---|---|
| **Windows** | Windows 10 / 11 | x64 (`amd64`), ARM64 | Host & Controller | Per-user NSIS installer (`-setup.exe`), portable `-portable.zip` | DXGI/GDI capture with GPU scaling, Media Foundation hardware H.264/HEVC/VP9, WASAPI loopback audio, optional `KyokaiHelper` Windows Service |
| **macOS** | macOS 14 (Sonoma)+ | Apple silicon (`arm64`), Intel (`amd64`) | Host & Controller | Signed `-installer.dmg` (`Kyokai.app`) | ScreenCaptureKit capture, VideoToolbox hardware H.264/HEVC, `CGVirtualDisplay` Virtual Retina Display, optional `Kyokai Helper` LaunchDaemon |
| **Linux** | X11 or Wayland (GTK 4.14+, `glibc`) | x64 (`amd64`), ARM64 | Host & Controller | `.deb`, `.tar.gz` (`install.sh`), `.AppImage` | X11 MIT-SHM & Wayland PipeWire (XDG Desktop Portal), VA-API H.264/HEVC encode, runtime FFmpeg decode, PipeWire audio, optional `systemd` helper with `systemd-creds` |
| **Android** | Android 8.0+ (API 26+) | ARM64 (`arm64-v8a`) | Controller only | Signed 16 KB-aligned `.apk` | Material 3 Expressive UI, NDK `AMediaCodec` NV12 hardware decode, Foldable Laptop Mode, in-process engine, `MyGoIdentityProvider` `NodeID` consensus |

## Core Capabilities

### Remote Desktop
- **Hardware-accelerated, full-colour streaming**: Streams in H.264, HEVC, VP9, AV1, and VP8 using platform hardware encoders/decoders (Media Foundation, VideoToolbox, VA-API, system FFmpeg, and Android `AMediaCodec`) with software `libvpx`/`libaom` fallbacks, optional 4:4:4 full colour (VP9/AV1), up to 240 fps, adaptive quality presets (**Faster**, **Balanced**, **Sharper**, and **Custom**), and automatic recovery across dark displays or lossy links.
- **Multi-display & Virtual Retina**: View individual displays in separate panes with cross-pane pointer dragging, combine up to 6 displays on one canvas with custom layouts, save and switch reusable **Multi-display layouts** across desktop and Android, and use **Dynamic resize** with a macOS **Virtual Retina display** (`CGVirtualDisplay`, including headless Macs).
- **Accurate input & keyboard modes**: Supports **Map** (physical scan-code position, letting the host's own layout and IME handle Chinese/Japanese input and system shortcuts), **Translate**, and **Legacy** modes; **Swap Ctrl and Cmd** enabled by default between macOS and Windows/Linux; and **Relative mouse (3D games)** with customizable release shortcuts.
- **Audio, clipboard, files & host status**: 48 kHz low-delay Opus audio, bidirectional clipboard sharing (text, images, and file/folder copy up to 1,000 items / 1 GiB) scoped to the active front pane, live host telemetry cards and two-minute status views on Home, and Windows host session actions (Lock screen, Lock when the session ends, Ctrl+Alt+Del, Block host input, and Privacy mode).

### Built-in Remote Services & NanoKVM USB
- **Zero-exposed-port service tunnels**: Reach a host's loopback **SSH**, **Remote Desktop (RDP)**, and **VNC / Apple Screen Sharing** (including Apple High Performance Screen Sharing over verified macOS loopback UDP) through built-in clients inside Kyokai's encrypted session—each service governed by an independent opt-in host permission.
- **SSH terminal & file manager**: Native GPU terminal (`libghostty-vt`) with bundled Ghostty color themes, custom fonts, and search, paired with a built-in **Files** panel supporting **SFTP** (lazy directory tree, drag-and-drop upload, atomic download, rename, delete, transfer queue) with automatic **SCP** fallback, plus saved sign-in keys whose private halves never leave `kyokai-core`.
- **Sipeed NanoKVM USB**: Capture HDMI video (re-encoded or low-overhead Raw MJPEG) and forward USB HID keyboard/mouse input over CH9329 serial to a separate computer wired to the host's NanoKVM USB—with local **Take over** priority and zero software installed on the target machine.

### Networking & Multi-Route Transport
- **Unified `4x4` Device ID & EasyTier MyGo App Network Assistant**: Every machine presents a deterministic 16-hex `4x4` **Device ID** (`e4a9 1c08 7b3d 2f10`) unified across desktop run modes and supported MyGo apps on Android, while keeping the read-only 9-digit **Legacy 1.5 Device ID** in Settings and automatically promoting saved 9-digit hosts in place. When **EasyTier MyGo** is running locally, Kyokai connects to its **App Network Assistant** (`mygo-netbridge/v1`) to share active EasyTier and Tailscale networks—including non-TUN userspace SOCKS5 TCP+UDP and Android no-VPN coexistence modes—while automatically pausing duplicate standalone profiles.
- **Embedded EasyTier networking without TUN**: Join up to 8 standard, unmodified EasyTier networks simultaneously with no virtual network adapter, no administrator rights, and no custom coordination server, or optionally switch to an official EasyTier release core (`2.6`/`2.7`) with custom TOML options.
- **Three ways to reach a host**: Dial by `4x4` Device ID, legacy 9-digit ID, or direct IP/domain/URL even before discovery lists populate. **Auto** ranks shared App Network Assistant paths, built-in EasyTier networks, `_mygo._tcp.local.` LAN mDNS discovery, up to 8 saved manual addresses, and up to 12 post-auth peer-shared direct addresses in parallel—or lets you [pin a specific route](doc/en-us/networking.md#routes) per device and seamlessly migrate healthy sessions when a faster path appears.
- **Resilient streaming transport**: Negotiates multi-stream **QUIC** (BBR + RFC 9221 unreliable datagrams for audio, cursor, and RTT probes), **KCP-Turbo** ARQ, or **TCP** (vendored `smoltcp` patched with CUBIC, RFC 6675 SACK, 200 ms minimum RTO, and RFC 8985 Tail Loss Probe) with configurable UDP Forward Error Correction (FEC).

### Security & Post-Quantum Encryption
- **Hybrid post-quantum cryptography**: End-to-end Noise XX (`X25519`) paired with hybrid **ML-KEM-1024** key encapsulation and **ML-DSA-65** device signatures, TOFU host key pinning with anti-downgrade refusal, optional **Require post-quantum encryption** policy, OPAQUE password authentication (passwords never cross the wire), and ML-DSA-65 sign-in keys.
- **Strict isolation & host agency**: Network membership grants zero access; permissions (`view-screen`, `control-input`, `clipboard`, `files`, `hear-sound`, `see-status`, `use-ssh`, `use-rdp`, `use-vnc`, `use-nanokvm`) are independent and never imply each other. Local input always wins (`Ctrl+Alt+Shift+Esc` immediately lifts remote input block and Privacy mode).
- **Safe defaults & privacy**: No autostart, no background service, no TUN, and no unattended access by default. The GUI never runs elevated; an optional privileged helper handles UAC/lock screens and boot-time unattended access after a single install prompt. Kyokai's own windows are excluded from capture and remote input by default. **Protected mode** locks settings behind the permanent password, and **No logs** disables log/crash files and disk connection history.

### Native Desktop & Android Experience
- **Flexible desktop workspace**: Switch between **Top tabs** and **Sidebar** navigation, split windows into up to 4 panes, tear panes into independent windows, press `Ctrl+K` / `⌘K` for quick search, `Ctrl+,` / `⌘,` for searchable Settings, and manage active sessions from a floating tray / menu-bar **Quick panel**.
- **Adaptive Android controller**: Material Design 3 Expressive interface with Android 12+ Material You dynamic colors, floating navigation island on phones and two-pane side rail on tablets/foldables, predictive Back gestures, multi-touch touchpad, computer keyboard with `Shift` and macOS `Option` layers, **Foldable Laptop Mode** on horizontal half-open hinges, and battery-conscious background suspension by default.
- **Four interface languages**: English, Simplified Chinese (简体中文), Traditional Chinese (繁體中文), and Japanese (日本語).

## Download, Installation & Quick Start

Download the latest release for your platform from [GitHub Releases](https://github.com/YuanZhe-99/Kyokai/releases/latest) (`SHA256SUMS.txt` lists SHA-256 checksums for every published file):

- **Windows**: Run `kyokai-<version>-windows-amd64-setup.exe` or `kyokai-<version>-windows-arm64-setup.exe` (installs per user into `%LOCALAPPDATA%\Programs\Kyokai` without administrator rights), or extract `kyokai-<version>-windows-<arch>-portable.zip`. Windows executables are currently unsigned, so SmartScreen may prompt on first launch.
- **macOS**: Open `kyokai-<version>-darwin-arm64-installer.dmg` (Apple silicon) or `kyokai-<version>-darwin-amd64-installer.dmg` (Intel) and drag **Kyokai** into `/Applications`. Because builds are signed with an Apple Development certificate rather than Apple-notarized, clear quarantine once after downloading via a browser:
  ```bash
  xattr -dr com.apple.quarantine /Applications/Kyokai.app
  ```
- **Linux**: Install `kyokai_<version>_amd64.deb` / `_arm64.deb` (`sudo apt install ./kyokai_<version>_<arch>.deb`), extract `kyokai-<version>-linux-<arch>.tar.gz` and run `./install.sh` for a rootless per-user install in `~/.local`, or run `Kyokai-<version>-x86_64.AppImage` / `Kyokai-<version>-aarch64.AppImage`. GNOME requires an AppIndicator extension to display the system tray icon.
- **Android**: Install `Kyokai-<version>-android-arm64.apk` on an ARM64 device running Android 8.0 or newer.

Desktop installs (except `.deb` and `.AppImage`) support signed in-app updates under **Settings › About & updates**. On first launch, an interactive first-run tour walks through joining a network, connecting, permissions, and run modes. For step-by-step instructions, see the **[User Guide](doc/en-us/user-guide.md)** ([中文用户指南](doc/zh-cn/user-guide.md)).

## Command-Line Quick Reference (`kyokai`)

Desktop packages bundle the `kyokai` command-line client (`kyokai-svc ctl` is an alias) for interactive and scripted control over the local API (all commands support `--json` where applicable; secrets are read strictly from environment variables or `--secret-stdin`, never command-line arguments):

```bash
kyokai id                                                             # Unified 4x4 Device ID (pass --legacy for 1.5 ID)
kyokai status --json                                                  # Device ID, networks, assistant, sessions, and PQ status
kyokai assistant                                                      # Inspect EasyTier MyGo App Network Assistant status
KYOKAI_NETWORK_SECRET=… kyokai network-set --server tcp://host:11010 --name mynet
kyokai devices                                                        # List known hosts and routes
KYOKAI_PASSWORD=… kyokai connect --device e4a91c087b3d2f10            # Open a remote desktop session
kyokai screenshot --id 1 --out screen.png                             # Capture a single PNG frame from session 1
ssh -o ProxyCommand="kyokai tunnel --device e4a91c087b3d2f10 --service ssh" user@kyokai
kyokai tunnel --device e4a91c087b3d2f10 --service rdp --listen 13389  # Expose a host's RDP on 127.0.0.1:13389
kyokai keys-generate --name laptop                                    # Generate a post-quantum ML-DSA-65 sign-in key
KYOKAI_BACKUP_PASSPHRASE=… kyokai backup --file identity.json         # Export encrypted device identity
```

## Build from Source

### Prerequisites

- **Go 1.27.5+** (`go.mod`; `mygo` is invoked automatically via `go tool mygo`) and **Rust 1.101.0** (`rust-toolchain.toml`).
- **Protocol Buffers (`protoc` 37.1)**: Downloaded and SHA-256-verified automatically into `build/tools` by `scripts/protoc.sh`.
- **`cargo-about`** (`cargo install cargo-about --locked --features cli`) for license bundle generation during packaging, and **`cargo-deny`** (`cargo install cargo-deny --locked`) for dependency license/advisory checks.
- **Windows**: Visual Studio 2026 (or Build Tools) with C++ tools for the target architecture, Windows SDK, and "C++ Clang Compiler for Windows" (needed by `ring` on ARM64).
- **macOS**: Xcode Command Line Tools, plus `pkgconf` and `nasm` (for x64 codec builds).
- **Linux**: `build-essential`, `cmake`, `ninja-build`, `pkg-config`, `nasm`, `libpipewire-0.3-dev`, `libva-dev`, `libgbm-dev`, and `libclang-dev`.
- **Android**: JDK 17, Android SDK (platform 36, build-tools), and Android NDK.

### Build Commands

```bash
# Desktop (current host platform)
scripts/codecs.sh                        # Once per target: build static libvpx, libaom, and Opus via vcpkg
scripts/build.sh                         # Build Rust core, engine, CLI, and native desktop package

# Android (arm64-v8a)
scripts/build-android-core.sh arm64-v8a  # Build 16 KB-aligned libkyokai_core.so
go tool mygo build -platform android/arm64 .
```

Build outputs are written to `build/`. See [doc/en-us/development.md](doc/en-us/development.md) for local development workflows, full verification gates, and live integration tests.

## Network Access, Permissions, Data Storage & Privacy

- **Zero telemetry**: Kyokai includes no analytics, crash-reporting uploaders, ad SDKs, or background telemetry. Device vendor logos are embedded at compile time and never fetched online.
- **Explicit network endpoints only**: Kyokai contacts external hosts only when configured or requested:
  - **EasyTier servers** added in **Settings › Network** (plus STUN servers when **Try direct connections** is enabled).
  - **Local LAN multicast (`_mygo._tcp.local.`)** only when **Accept connections by address** is enabled on a serving desktop or during user-triggered peer discovery.
  - **GitHub** (`api.github.com`, `github.com`) when checking for or downloading signed desktop updates (daily checks can be turned off in **Settings › About & updates**) or downloading an optional official EasyTier core release.
  - **Local EasyTier MyGo App Network Assistant** over local `AF_UNIX` (`bridge.sock`) or Android Binder `Os.socketpair` when **Connect via EasyTier MyGo App Network Assistant** is enabled and EasyTier MyGo is running on the same device (zero network secrets cross process boundaries).
- **Privilege boundaries**: The GUI runs strictly unprivileged. Default **No privileges** mode installs no system service or virtual adapter. Optional **Follow Kyokai** and **Background service** modes install an OS-registered privileged helper once (`LocalSystem` on Windows, `root` LaunchDaemon on macOS, `root` `systemd` service on Linux) authorized exclusively via kernel peer credentials.
- **Encrypted local data & credential storage**: Identity keys, OPAQUE records, saved passwords, sign-in keys, and EasyTier network secrets are stored in `secrets.bin` encrypted with XChaCha20-Poly1305 under a 32-byte master key protected by the OS credential store (Windows DPAPI, macOS Keychain, Linux Secret Service or `systemd-creds`, Android Keystore) inside `%APPDATA%\Kyokai` (Windows), `~/Library/Application Support/Kyokai` (macOS), `~/.local/share/kyokai` (Linux), or app internal files (Android). Without an unlocked OS credential store, secrets stay in memory only. Local logs are capped at 10 MiB, redact all credentials and user content, and can be disabled completely with **No logs**.

## Documentation

- **For Users**: [User Guide](doc/en-us/user-guide.md) · [Run Modes](doc/en-us/run-modes.md) · [Remote Desktop](doc/en-us/remote-desktop.md) · [Remote Services & NanoKVM](doc/en-us/remote-services.md) · [Command Line](doc/en-us/cli.md) · [Security](doc/en-us/security.md)
- **For Developers**: [Architecture](doc/en-us/architecture.md) · [Package & Crate Index](doc/en-us/functions/INDEX.md) · [Networking](doc/en-us/networking.md) · [Wire Protocol](doc/en-us/protocol.md) · [Identity & Access](doc/en-us/identity-and-access.md) · [GUI Design](doc/en-us/gui.md) · [Platform Notes](doc/en-us/platform-notes.md) · [Acceptance](doc/en-us/acceptance.md) · [Development](doc/en-us/development.md) · [Packaging](doc/en-us/packaging.md) · [CI/CD](doc/en-us/ci-cd.md)
- **References**: [Documentation Hub](doc/en-us/README.md) · [Upstream Contracts](doc/en-us/upstream.md) · [Third-Party Code](doc/en-us/third-party.md) · [Translation Guide](doc/en-us/translation-guide.md) · [Version History](doc/en-us/version-history.md)
- **中文文档**: [文档首页](doc/zh-cn/README.md) · [用户指南](doc/zh-cn/user-guide.md) · [运行方式](doc/zh-cn/run-modes.md) · [网络](doc/zh-cn/networking.md) · [安全设计](doc/zh-cn/security.md) · [架构设计](doc/zh-cn/architecture.md) · [函数索引](doc/zh-cn/functions/INDEX.md) · [开发指南](doc/zh-cn/development.md) · [版本历史](doc/zh-cn/version-history.md)

## Acknowledgements

- **[Open Screen Sharing](https://github.com/nekohasekai/open-screen-sharing)** — Kyokai's Remote Desktop (RDP), Apple High Performance Screen Sharing (`RFB 003.889`, SRTP/SRTCP media, virtual displays, MVS), and VNC (`RSA-AES`, `VeNCrypt`) protocol clients are vendored from and informed by Open Screen Sharing (commit `5137abb`, GPL-3.0-or-later, adapted for Kyokai's encrypted session tunnels and zero-cgo `kyokai_core` decoders; Kyokai is an independent project and is not affiliated with or endorsed by Open Screen Sharing).
- **[RustDesk](https://github.com/rustdesk/rustdesk)** — Desktop capture (`rustdesk-dxgi`), software codec wrappers (`rustdesk-codec`), video QoS (`rustdesk-qos`), and cross-platform input/session design (AGPL-3.0).
- **[EasyTier](https://github.com/EasyTier/EasyTier)** — Embedded peer-to-peer mesh networking, NAT traversal, and connectivity (LGPL-3.0).
- **[MyGo](https://github.com/egoist/mygo)**, **[MyGo-UI](https://github.com/YuanZhe-99/MyGo-UI)**, **[MyGo-Helper](https://github.com/YuanZhe-99/MyGo-Helper)**, and **[MyGo-Network](https://github.com/YuanZhe-99/MyGo-Network)** — Native cross-platform desktop/mobile UI framework, window chrome and adaptive controls, privileged helper primitives, and local network/identity bridge modules (MIT).
- **[Arion](https://github.com/AstraFoundry/Arion)** — Layout inspiration for the first-run onboarding tour (no code copied).
- **Vendor logos** — Monochrome device marks sourced from [Simple Icons](https://simpleicons.org/) (CC0 1.0) and Wikimedia Commons (public domain) for nominative device identification; see [SOURCES.md](internal/gui/assets/logos/SOURCES.md).

## License

Kyokai is licensed under [AGPL-3.0-only](LICENSE). Third-party components, notices, and distribution obligations are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [doc/en-us/third-party.md](doc/en-us/third-party.md).
