# Kyokai (鏡界)

**Kyokai (鏡界)** is a native cross-platform remote desktop and encrypted service-tunnel application for **Windows, macOS, Linux, and Android (controller)**, built in Go with [MyGo](https://github.com/egoist/mygo) and a shared Rust core library.

It lets you view and control remote computers using a unified `4x4` **Device ID** (e.g. `e4a9 1c08 7b3d 2f10`) over standard [EasyTier](https://github.com/EasyTier/EasyTier) peer-to-peer networks, shared EasyTier and Tailscale networks via the optional **EasyTier MyGo App Network Assistant**, or direct IP/domain addresses without requiring a virtual network adapter or custom coordination server—and open built-in SSH, Remote Desktop (RDP), VNC / Apple Screen Sharing, and NanoKVM USB sessions through end-to-end encrypted tunnels.

**[English Documentation](doc/en-us/README.md)** · **[中文文档](doc/zh-cn/README.md)** · **[User Guide](doc/en-us/user-guide.md)** · **[用户指南](doc/zh-cn/user-guide.md)** · **[Changelog](doc/en-us/version-history.md)**

---

## Supported Platforms

| Platform | Architectures | Role | Package Formats | Notes |
|---|---|---|---|---|
| **Windows** | x64, ARM64 | Host & Controller | Per-user NSIS installer (`.exe`), portable `.zip` | DXGI/GDI capture, Media Foundation hardware H.264/HEVC/VP9, WASAPI loopback audio, optional `KyokaiHelper` Windows Service |
| **macOS** | Apple silicon (`arm64`), Intel (`x64`) | Host & Controller | Signed `.dmg` (`Kyokai.app`) | macOS 14+, ScreenCaptureKit capture, VideoToolbox hardware H.264/HEVC, Virtual Retina Display, optional `Kyokai Helper` LaunchDaemon |
| **Linux** | x64, ARM64 | Host & Controller | `.deb`, `.tar.gz` (`install.sh`), `.AppImage` | X11 & Wayland (PipeWire / XDG Desktop Portal), VA-API H.264/HEVC encode, FFmpeg decode, PipeWire audio, optional `systemd` helper |
| **Android** | ARM64 (`arm64-v8a`) | Controller only | Signed `.apk` (16 KB aligned) | Android 8.0+ (API 26+), Material 3 Expressive UI, NDK `AMediaCodec` hardware decode, Foldable Laptop Mode, in-process engine |

## Key Features

### Remote Desktop
- **Hardware-accelerated, full-colour streaming**: Streams in H.264, HEVC, VP9, AV1, and VP8 using hardware acceleration where available (Media Foundation, VideoToolbox, VA-API, and Android `AMediaCodec`), with optional 4:4:4 full colour (VP9/AV1), up to 240 fps, adaptive quality presets (**Faster**, **Balanced**, **Sharper**, and **Custom**), and automatic recovery on dark displays or lossy paths.
- **Multi-display & Virtual Retina**: View individual displays in separate panes with cross-pane dragging, combine multiple displays on one canvas with custom layouts, save and switch **Multi-display profiles** across desktop and Android, and use **Dynamic resize** with a macOS **Virtual Retina display** (`CGVirtualDisplay`) on Mac hosts.
- **Accurate input & keyboard modes**: Supports **Map** (scan-code position, letting the host's own layout and IME type Chinese/Japanese and forwarding system shortcuts), **Translate**, and **Legacy** modes; **Swap Ctrl and Cmd** enabled by default between macOS and Windows/Linux; and **Relative mouse (3D games)** with customizable release shortcuts.
- **Audio, clipboard, files & host status**: 48 kHz low-latency Opus audio, bidirectional clipboard sharing (text, images, and file/folder copy up to 1,000 items / 1 GiB) scoped to the active pane, live host telemetry cards and status views on Home, and Windows host session actions (Lock screen, Lock when the session ends, Ctrl+Alt+Del, Block host input, and Privacy mode).

### Built-in Remote Services & NanoKVM USB
- **Zero-exposed-port service tunnels**: Reach a host's loopback **SSH**, **Remote Desktop (RDP)**, and **VNC / Apple Screen Sharing** (including Apple High Performance Screen Sharing over verified macOS loopback UDP) through built-in clients inside Kyokai's encrypted session—nothing listens on the public network, and each service requires explicit host permission.
- **SSH terminal & file manager**: Native GPU terminal (`libghostty-vt`) with customizable themes, fonts, and search, paired with a built-in **Files** panel supporting **SFTP** (tree browse, drag-and-drop upload, download, rename, delete, transfer queue) with automatic **SCP** fallback, plus saved sign-in keys whose private halves never leave the engine.
- **Sipeed NanoKVM USB**: Capture HDMI video (encoded or low-overhead Raw MJPEG) and forward USB keyboard/mouse input to a separate computer wired to a host's NanoKVM USB—including BIOS/firmware setup—with zero software installed on that target computer.

### Networking & Multi-Route Transport
- **Unified `4x4` Device ID & EasyTier MyGo App Network Assistant**: Every machine presents a deterministic 16-hex `4x4` **Device ID** (e.g. `e4a9 1c08 7b3d 2f10`) unified across desktop privilege modes and Android, while keeping the legacy 9-digit ID in Settings for backward compatibility and automatically promoting known 9-digit hosts in place. When **EasyTier MyGo** is running locally, Kyokai connects to its **App Network Assistant** (`mygo-netbridge/v1`) to reuse active EasyTier and Tailscale networks—including non-TUN userspace SOCKS5 TCP+UDP and Android no-VPN coexistence modes—while automatically pausing duplicate standalone profiles.
- **Embedded EasyTier networking without TUN**: Join up to 8 standard, unmodified EasyTier networks simultaneously with no virtual network adapter, no administrator rights, and no custom Kyokai server. Optionally switch to an official EasyTier release core (`2.6`/`2.7`) with custom TOML options.
- **Three ways to reach a host**. Enter a Device ID even before the device list fills in. **Auto** considers shared networks, Kyokai’s own EasyTier networks, and direct paths including local mDNS discovery and up to eight saved addresses per device. LAN discovery works with both network providers off when the host accepts connections by address and multicast reaches the controller. You can also [pin a route](doc/en-us/networking.md#routes). A discovered device still needs to authenticate.
- **Resilient streaming transport**: Negotiates multi-stream **QUIC** (BBR + RFC 9221 unreliable datagrams for audio, cursor, and RTT probes), **KCP-Turbo** ARQ, or **TCP** (vendored `smoltcp` with CUBIC, SACK, 200 ms minimum RTO, and Tail Loss Probe) with configurable UDP Forward Error Correction (FEC).

### Security & Post-Quantum Encryption
- **Hybrid post-quantum cryptography**: End-to-end Noise XX (`X25519`) paired with hybrid **ML-KEM-1024** key encapsulation and **ML-DSA-65** device signatures, host key pinning with anti-downgrade checks, optional **Require post-quantum encryption** policy, OPAQUE password authentication (passwords never cross the wire), and ML-DSA-65 sign-in keys.
- **Strict isolation & host control**: Network membership grants zero access; permissions (`view-screen`, `control-input`, `clipboard`, `files`, `hear-sound`, `see-status`, `use-ssh`, `use-rdp`, `use-vnc`, `use-nanokvm`) are independent and never imply each other. Local input always wins (`Ctrl+Alt+Shift+Esc` lifts host input block and privacy mode).
- **Safe defaults & privacy**: No autostart, no background service, no TUN, and no unattended access by default. The GUI never runs elevated; an optional privileged helper handles UAC/lock screens and unattended access after a single install prompt. Kyokai's own windows are excluded from capture and remote input by default. **Protected mode** locks settings behind the permanent password, and **No logs** disables log/crash files and disk connection history.

### Native Desktop & Android Experience
- **Flexible workspace**: Choose **Top tabs** or **Sidebar** navigation, split windows into up to 4 panes, tear panes into independent windows, use `Ctrl+K` / `⌘K` quick search, and control active sessions from a floating tray / menu-bar **Quick panel**.
- **Adaptive Android controller**: Material Design 3 Expressive interface with Android 12+ Material You dynamic colors, floating navigation island on phones and side rail on tablets/foldables, multi-touch on-screen touchpad, computer keyboard with `Shift` and macOS `Option` layers, **Foldable Laptop Mode** for half-folded horizontal hinges, and battery-conscious background disconnect by default.
- **Four languages**: English, Simplified Chinese (简体中文), Traditional Chinese (繁體中文), and Japanese (日本語).

## Installation & Quick Start

Download the latest release for your platform from [GitHub Releases](https://github.com/YuanZhe-99/Kyokai/releases/latest) (`SHA256SUMS.txt` lists checksums for every file):

- **Windows**: Run `kyokai-<version>-windows-amd64-setup.exe` or `kyokai-<version>-windows-arm64-setup.exe` (installs per user without administrator rights), or extract the portable `.zip`. Windows builds are currently unsigned, so SmartScreen may prompt on first launch.
- **macOS**: Open `kyokai-<version>-darwin-arm64-installer.dmg` (Apple silicon) or `kyokai-<version>-darwin-amd64-installer.dmg` (Intel) and drag **Kyokai** into `/Applications`. Because builds are signed with an Apple Development certificate rather than Apple-notarized, clear quarantine once after downloading via a browser:
  ```bash
  xattr -dr com.apple.quarantine /Applications/Kyokai.app
  ```
- **Linux**: Install `kyokai_<version>_amd64.deb` / `_arm64.deb` (`sudo apt install ./kyokai_<version>_<arch>.deb`), run `install.sh` from the `.tar.gz` archive for a rootless per-user install in `~/.local`, or run the `.AppImage`. GNOME requires an AppIndicator extension to display the system tray icon.
- **Android**: Install `Kyokai-<version>-android-arm64.apk` on an ARM64 device running Android 8.0 or newer.

Desktop installs (except `.deb` and AppImage) support signed in-app updates under **Settings › About & updates**. On first launch, an interactive onboarding tour walks through joining a network, connecting, permissions, and run modes. For complete step-by-step instructions, see the **[User Guide](doc/en-us/user-guide.md)** ([中文用户指南](doc/zh-cn/user-guide.md)).

### Command-Line Control (`kyokai`)

Desktop packages bundle the `kyokai` command-line client (`kyokai-svc ctl` is an alias) for interactive and scripted control over the local API (all commands support `--json` where applicable; secrets are read from environment variables or `--secret-stdin`, never command-line arguments):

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
- **`cargo-about`** (`cargo install cargo-about --locked --features cli`) for desktop packages, and **`cargo-deny`** for local verification.
- **Windows**: Visual Studio 2026 (or Build Tools) with C++ tools for the target architecture, Windows SDK, and the "C++ Clang Compiler for Windows" component.
- **macOS**: Xcode Command Line Tools, plus `pkgconf` and `nasm` (e.g. via Homebrew) when building native codecs.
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

Build outputs are written to `build/`. See [doc/en-us/development.md](doc/en-us/development.md) for local development workflows, full verification commands, and live integration tests.

## Network Access & Privacy

Kyokai contacts external hosts only when explicitly configured or requested:
- **EasyTier servers** that you add in **Settings › Network** (plus STUN servers when **Try direct connections** is on).
- **GitHub** (`api.github.com`, `github.com`) when checking for or downloading signed desktop app updates (daily checks can be turned off in **Settings › About & updates**) or downloading an optional official EasyTier core release.
- **Local EasyTier MyGo App Network Assistant** (optional local IPC over `AF_UNIX` / Android Binder `Os.socketpair` when **Connect via EasyTier MyGo App Network Assistant** is enabled and EasyTier MyGo is running on the same device; no network secrets cross process boundaries).

Device vendor logos are embedded offline and never fetched over the network. Secrets, passwords, private keys, and network secrets live encrypted in your OS credential store (DPAPI on Windows, Keychain on macOS, Secret Service or `systemd-creds` on Linux, Android Keystore on Android) and are never logged, cached in API snapshots, or written to disk unencrypted. A sleeping computer leaves the network; waking a powered-off or sleeping host requires Wake-on-LAN or dedicated hardware outside Kyokai.

## Documentation

- **For Users**: [User Guide](doc/en-us/user-guide.md) · [Run Modes](doc/en-us/run-modes.md) · [Remote Desktop](doc/en-us/remote-desktop.md) · [Remote Services & NanoKVM](doc/en-us/remote-services.md) · [Command Line](doc/en-us/cli.md) · [Security](doc/en-us/security.md)
- **For Developers**: [Architecture](doc/en-us/architecture.md) · [Package & Crate Index](doc/en-us/functions/INDEX.md) · [Networking](doc/en-us/networking.md) · [Wire Protocol](doc/en-us/protocol.md) · [Identity & Access](doc/en-us/identity-and-access.md) · [GUI Design](doc/en-us/gui.md) · [Platform Notes](doc/en-us/platform-notes.md) · [Acceptance](doc/en-us/acceptance.md) · [Development](doc/en-us/development.md) · [Packaging](doc/en-us/packaging.md) · [CI/CD](doc/en-us/ci-cd.md)
- **References**: [Upstream Contracts](doc/en-us/upstream.md) · [Third-Party Code](doc/en-us/third-party.md) · [Translation Guide](doc/en-us/translation-guide.md) · [Version History](doc/en-us/version-history.md)
- **中文文档**: [文档首页](doc/zh-cn/README.md) · [用户指南](doc/zh-cn/user-guide.md) · [架构设计](doc/zh-cn/architecture.md) · [开发指南](doc/zh-cn/development.md)

## Acknowledgements

- **[Open Screen Sharing](https://github.com/nekohasekai/open-screen-sharing)** — Kyokai's Remote Desktop (RDP), Apple High Performance Screen Sharing (`RFB 003.889`, SRTP/SRTCP media, virtual displays, MVS), and VNC (`RSA-AES`, `VeNCrypt`) protocol clients are vendored from and informed by Open Screen Sharing (commit `5137abb`, GPL-3.0-or-later, adapted for Kyokai's encrypted session tunnels and zero-cgo `kyokai_core` decoders).
- **[RustDesk](https://github.com/rustdesk/rustdesk)** — Desktop capture, software codec wrappers, video QoS, and cross-platform input/session design (AGPL-3.0).
- **[EasyTier](https://github.com/EasyTier/EasyTier)** — Embedded peer-to-peer mesh networking, NAT traversal, and connectivity (LGPL-3.0).
- **[MyGo](https://github.com/egoist/mygo)** — Native cross-platform desktop and mobile UI framework, packaging, and updater (MIT).
- **[Arion](https://github.com/AstraFoundry/Arion)** — Layout inspiration for the first-run onboarding tour (no code copied).
- **Vendor logos** — Monochrome device marks sourced from [Simple Icons](https://simpleicons.org/) (CC0 1.0) and Wikimedia Commons (public domain); see [SOURCES.md](internal/gui/assets/logos/SOURCES.md).

## License

Kyokai is licensed under [AGPL-3.0-only](LICENSE). Third-party components, notices, and license obligations are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [doc/en-us/third-party.md](doc/en-us/third-party.md).
