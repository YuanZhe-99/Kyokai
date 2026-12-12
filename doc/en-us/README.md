# Kyokai documentation

**These docs are the authoritative description of the code.** `doc/en-us/` is the source;
`doc/zh-cn/` mirrors it file for file. Plans and open work are not documented here; while a
multi-step plan is active it lives only in the repository's `PLAN.md`.

Kyokai is a cross-platform remote desktop and encrypted service-tunnel application: view and
control another computer over an embedded EasyTier P2P network or direct address, or open built-in
SSH, Remote Desktop, VNC and NanoKVM sessions. It runs on Windows (x64, ARM64), macOS (Apple
silicon, Intel), Linux (x64, ARM64; X11 and Wayland) and Android (`arm64-v8a`, Android 8.0+,
controller only).

| Document | Covers |
|---|---|
| [user-guide.md](user-guide.md) | Using Kyokai, step by step: connecting, control, services, safety |
| [architecture.md](architecture.md) | Processes, run modes, packages and crates, the FFI, the local API, state |
| [security.md](security.md) | Secrets store, device identity, temporary password, logging, clipboard, threat model |
| [networking.md](networking.md) | The embedded EasyTier node: settings, status, trust, build |
| [protocol.md](protocol.md) | The session wire protocol: framing, Noise handshake, OPAQUE login, messages |
| [identity-and-access.md](identity-and-access.md) | Passwords, permissions, admission and host confirmation, pinned keys, rate limits |
| [remote-desktop.md](remote-desktop.md) | Seeing and operating a host: video, quality, input, clipboard, sound, host status |
| [cli.md](cli.md) | The `kyokai` command line: commands, output, exit codes, secrets, screenshots |
| [remote-services.md](remote-services.md) | The host's own SSH, Remote Desktop and VNC through tunnels, and their saved sign-ins |
| [gui.md](gui.md) | Interface structure, wording, tray, languages, Android controller |
| [upstream.md](upstream.md) | Verified upstream contracts and quirks: MyGo, EasyTier, RustDesk |
| [third-party.md](third-party.md) | Reused code and dependencies, licenses and obligations |
| [platform-notes.md](platform-notes.md) | What is implemented and verified on each platform |
| [acceptance.md](acceptance.md) | The specification's test scenarios and two-computer acceptance, with evidence |
| [development.md](development.md) | Environment, commands, the dev loop, spikes |
| [ci-cd.md](ci-cd.md) | Workflows, secrets, the upstream update procedure |
| [packaging.md](packaging.md) | Build script, artifacts, signing, licenses |
| [translation-guide.md](translation-guide.md) | Mirror rules and the glossary |
| [version-history.md](version-history.md) | Releases and the upstream versions they pin |
| [functions/INDEX.md](functions/INDEX.md) | Per-package and per-crate roles and key declarations |

## Pinned versions

| Component | Version | Source of truth |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo | v1.0.0-beta.11 | `go.mod` |
| Rust | 1.100.1 | `rust-toolchain.toml` |
| EasyTier (embedded) | v2.7.1, prerelease, commit `0d9c52b` | `third_party/upstream.json` |
| RustDesk (source of vendored code) | 1.5.5, commit `c8fcee5` | `third_party/upstream.json` |
