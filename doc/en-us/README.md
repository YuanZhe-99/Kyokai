# Kyokai Documentation

Kyokai (鏡界) is a native cross-platform remote desktop and encrypted service-tunnel application for **Windows, macOS, Linux, and Android (controller)**, built in Go with [MyGo](https://github.com/egoist/mygo) and a shared Rust core library.

`doc/en-us/` is the primary English reference and `doc/zh-cn/` is its full Simplified Chinese mirror.

## Guides and Reference

| Document | Audience | Covers |
|---|---|---|
| [user-guide.md](user-guide.md) | Users | Installation, first-run tour, unified `4x4` Device ID, EasyTier MyGo App Network Assistant, standalone EasyTier networks and direct addresses, remote desktop, SSH/RDP/VNC and NanoKVM USB, Android controller, run modes, safety, CLI quick reference, troubleshooting |
| [run-modes.md](run-modes.md) | Users & Developers | Desktop privilege modes (No privileges, Follow Kyokai, Background service), store migration, privileged helper and session agent, signed self-updates, self-disable |
| [remote-desktop.md](remote-desktop.md) | Users & Developers | Screen capture, hardware/software codecs, adaptive QoS, audio, input and keyboard modes, clipboard and files, host status telemetry, macOS and Linux specifics |
| [remote-services.md](remote-services.md) | Users & Developers | Built-in SSH (+ SFTP/SCP files), Remote Desktop (RDP), VNC / Apple Screen Sharing tunnels, saved service sign-ins, and Sipeed NanoKVM USB |
| [cli.md](cli.md) | Users & Developers | The `kyokai` command-line client: invocation paths, `--json` output, exit codes, secret handling, subcommands, screenshots, and loopback/ProxyCommand tunnels |
| [security.md](security.md) | Users & Developers | Encrypted secrets store, clipboard safeguards, device identity, hybrid post-quantum cryptography, temporary passwords, logging and No logs, local API authorization, threat model |
| [identity-and-access.md](identity-and-access.md) | Users & Developers | Unified `4x4` Device ID and legacy 9-digit promotion, temporary and permanent passwords, ML-DSA-65 sign-in keys, independent permissions, admission and host confirmation, pinned keys, post-quantum policy, Protected mode, unattended access, rate limits |
| [networking.md](networking.md) | Users & Developers | EasyTier MyGo App Network Assistant (`mygo-netbridge/v1`), embedded EasyTier nodes and duplicate-network arbitration, direct paths, proxy-filtered connections by address, multi-route selection, path switching and one-way route recovery, official EasyTier cores |
| [architecture.md](architecture.md) | Developers | Process topology, run modes, Go packages and Rust crates, C ABI (FFI), local API protocol, on-disk state, cross-cutting invariants |
| [protocol.md](protocol.md) | Developers | Session wire protocol: framing, Noise XX + ML-KEM-1024/ML-DSA-65 handshake, OPAQUE and key login, resuming, media streams, multi-display, tunnels, NanoKVM, status watchers, feature tokens |
| [gui.md](gui.md) | Developers | Desktop and Android interface design: live viewer playback, window chrome, top tabs and sidebar, Settings, first-run tour, Home, multi-display profiles, terminal look, Android M3 shell, tray quick panel |
| [platform-notes.md](platform-notes.md) | Users & Developers | OS-specific integration across Windows, macOS, Linux, and Android, RDP/VNC server compatibility, verification coverage, and known limitations |
| [acceptance.md](acceptance.md) | Developers | Product acceptance criteria and automated/live verification scenarios |
| [upstream.md](upstream.md) | Developers | Verified upstream contracts and quirks for MyGo, EasyTier, RustDesk, NanoKVM USB, VA-API, FFmpeg, and host operating systems |
| [third-party.md](third-party.md) | Developers | Inventory of reused and embedded third-party components, licenses, modifications, and distribution obligations |
| [development.md](development.md) | Developers | Build prerequisites, verification commands, local dev loop, network/transport benchmarks, and spikes |
| [packaging.md](packaging.md) | Developers | Build scripts, platform release artifacts, code and bundle signing, bundled licenses, and vendor logo maintenance |
| [ci-cd.md](ci-cd.md) | Maintainers | GitHub Actions workflows, desktop core cache reuse, release signing secrets, and upstream update procedure |
| [translation-guide.md](translation-guide.md) | Contributors | Structural mirror rules between `doc/en-us/` and `doc/zh-cn/`, style guidelines, and English–Chinese glossary |
| [version-history.md](version-history.md) | Users & Developers | Release notes and pinned upstream versions across releases |
| [functions/INDEX.md](functions/INDEX.md) | Developers | Package-by-package and crate-by-crate directory of roles and entry declarations |

## Pinned Upstream Versions

| Component | Version | Source of Truth |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo | v1.0.0-beta.18 | `go.mod` |
| MyGo-UI / MyGo-Helper / MyGo-Network | v0.3.1 / v0.1.2 / v0.4.0 | `go.mod` |
| Rust | 1.101.0 | `rust-toolchain.toml` |
| Tokio runtime | 1.55.1 | `core/Cargo.lock` |
| EasyTier (embedded) | v2.7.2 (commit `2d5d1c9`) | `third_party/upstream.json` |
| RustDesk (vendored reference) | 1.5.5 (commit `c8fcee5`) | `third_party/upstream.json` |
| vcpkg (`libvpx`, `libaom`, `Opus`) | 2026.10.16 (commit `5d4a3dc`) | `third_party/upstream.json` |
| smoltcp (vendored) | 0.14.0 | `core/third_party/smoltcp/KYOKAI.md` |
| Open Screen Sharing (vendored reference) | commit `5137abb` | `third_party/upstream.json` |
