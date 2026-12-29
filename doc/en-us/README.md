# Kyokai Documentation

Kyokai (鏡界) is a native cross-platform remote desktop and encrypted service-tunnel application for **Windows, macOS, Linux, and Android (controller)**, built in Go with [MyGo](https://github.com/egoist/mygo) and a shared Rust core library (`kyokai-core`).

`doc/en-us/` is the primary English reference and `doc/zh-cn/` is its full Simplified Chinese mirror.

## Reading Map by Audience

### Users & Operators

| Document | Covers |
|---|---|
| [user-guide.md](user-guide.md) | Installation, first-run tour, unified `4x4` Device ID, EasyTier MyGo App Network Assistant, standalone EasyTier networks and direct addresses, remote desktop, SSH/RDP/VNC and NanoKVM USB, Android controller, run modes, safety, CLI quick reference, local data/updates/uninstallation, and troubleshooting |
| [run-modes.md](run-modes.md) | Desktop privilege modes (No privileges, Follow Kyokai, Background service), store migration, privileged helper and session agent, signed self-updates, and self-disable |
| [cli.md](cli.md) | The `kyokai` command-line client: invocation paths, `--json` output, exit codes, secret handling, subcommands, screenshots, and loopback/`ProxyCommand` tunnels |

### Architecture, Security & Features

| Document | Covers |
|---|---|
| [architecture.md](architecture.md) | Process topology, run modes, Go packages and Rust crates, C ABI (FFI), local API protocol, on-disk state, and cross-cutting invariants |
| [security.md](security.md) | Encrypted secrets store, clipboard safeguards, device identity, hybrid post-quantum cryptography, temporary passwords, logging and No logs, local API authorization, and threat model |
| [identity-and-access.md](identity-and-access.md) | Unified `4x4` Device ID and legacy 9-digit promotion, temporary and permanent passwords, ML-DSA-65 sign-in keys, independent permissions, admission and host confirmation, pinned keys, post-quantum policy, Protected mode, unattended access, and rate limits |
| [networking.md](networking.md) | EasyTier MyGo App Network Assistant (`mygo-netbridge/v1`), embedded EasyTier nodes and duplicate-network arbitration, direct paths, proxy-filtered connections by address, multi-route selection, path switching and one-way route recovery, and official EasyTier cores |
| [protocol.md](protocol.md) | Session wire protocol (version 10): framing, Noise XX + ML-KEM-1024/ML-DSA-65 handshake, OPAQUE and key login, resuming, media streams, multi-display, tunnels, NanoKVM, status watchers, and feature tokens |
| [remote-desktop.md](remote-desktop.md) | Screen capture, hardware/software codecs, adaptive QoS, audio, input and keyboard modes, clipboard and files, host status telemetry, and macOS/Linux specifics |
| [remote-services.md](remote-services.md) | Built-in SSH (+ SFTP/SCP files), Remote Desktop (RDP), VNC / Apple Screen Sharing tunnels, saved service sign-ins, and Sipeed NanoKVM USB |
| [gui.md](gui.md) | Desktop and Android interface design: live viewer playback, window chrome, top tabs and sidebar, Settings, first-run tour, Home, multi-display layouts, terminal look, Android M3 shell, and tray quick panel |
| [platform-notes.md](platform-notes.md) | OS-specific integration across Windows, macOS, Linux, and Android, RDP/VNC server compatibility, verification coverage, and known limitations |

### Development, Packaging & CI/CD

| Document | Covers |
|---|---|
| [development.md](development.md) | Build prerequisites, Android bridge template verification, local verification gates, iterative dev loop, network/transport benchmarks, and spikes |
| [packaging.md](packaging.md) | Build scripts, platform release artifacts, `.github/distribution.json` download filenames vs. update feeds, code/bundle signing, bundled licenses, and vendor logo maintenance |
| [ci-cd.md](ci-cd.md) | GitHub Actions workflows, runner selection, macOS native vs. Linux-hosted Darwin verification, desktop core cache reuse, release staging and signing secrets, and upstream update procedure |
| [acceptance.md](acceptance.md) | Product acceptance criteria and automated/live verification scenarios |

### Reference & History

| Document | Covers |
|---|---|
| [functions/INDEX.md](functions/INDEX.md) | Single-unit-per-row directory of every Go package and Rust crate, its responsibility, and entry declarations |
| [upstream.md](upstream.md) | Verified upstream contracts and quirks for MyGo, EasyTier, RustDesk, NanoKVM USB, VA-API, FFmpeg, and host operating systems |
| [third-party.md](third-party.md) | Inventory of reused and embedded third-party components, licenses, modifications, and distribution obligations |
| [translation-guide.md](translation-guide.md) | Structural mirror rules between `doc/en-us/` and `doc/zh-cn/`, style guidelines, and English–Chinese glossary |
| [version-history.md](version-history.md) | Release notes and pinned upstream versions across releases |

## Pinned Upstream Versions

| Component | Version | Source of Truth |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo | v1.0.0-beta.18 | `go.mod` |
| MyGo-UI / MyGo-Helper / MyGo-Network | v0.3.1 / v0.1.2 / v0.4.0 | `go.mod` |
| Rust | 1.101.0 | `rust-toolchain.toml` |
| Tokio runtime | 1.55.1 | `core/Cargo.lock` |
| Hickory DNS (`hickory-proto`) | 0.26.4 | `core/kyokai-core/Cargo.toml` |
| AndroidX Window (`androidx.window:window`) | 1.5.1 | `internal/androidhost/kotlin/build.gradle.kts` |
| Protocol Buffers (`protoc`) | 37.1 | `scripts/protoc.sh` |
| EasyTier (embedded) | v2.7.2 (commit `2d5d1c9`) | `third_party/upstream.json` |
| RustDesk (vendored reference) | 1.5.5 (commit `c8fcee5`) | `third_party/upstream.json` |
| vcpkg (`libvpx` 1.16.0, `libaom` 3.15.2, `Opus` 1.6.1) | 2026.10.16 (commit `5d4a3dc`) | `third_party/upstream.json` |
| smoltcp (vendored) | 0.14.0 | `core/third_party/smoltcp/KYOKAI.md` |
| Open Screen Sharing (vendored reference) | commit `5137abb` | `third_party/upstream.json` |
