# Development

Kyokai builds and tests natively on **Windows**, **macOS**, and **Linux**, and cross-builds for **Android (`arm64-v8a`)**.

## Requirements

- **Go 1.27.5+** (`go.mod`; `mygo` is declared as a Go tool dependency and invoked via `go tool mygo …`).
- **Rust 1.101.0** with `rustfmt` and `clippy` (`rust-toolchain.toml`; installed automatically by `rustup`).
- **`cargo-deny`** (`cargo install cargo-deny --locked`) for dependency license and advisory checks, and **`cargo-about`** (`cargo install cargo-about --locked --features cli`) for generating `RUST_LICENSES.txt` during packaging.
- **`protoc` (`37.1`)**: `scripts/protoc.sh` downloads and SHA-256-verifies the pinned `protoc` release into `build/tools` (using PowerShell `Expand-Archive` on Windows when `unzip` is unavailable). `scripts/build.sh` and `scripts/smoke.sh` invoke it automatically; for direct `cargo` commands, run `export PROTOC=$(scripts/protoc.sh)` first so EasyTier's build script does not download an unverified compiler.
- **Native static codecs (`libvpx` 1.16.0, `libaom` 3.15.2, `Opus` 1.6.1)**: Run `scripts/codecs.sh` once per target (and after bumping `vcpkg`) to build static libraries via `vcpkg` manifest mode (`core/vcpkg.json`, pinned baseline in `core/vcpkg-configuration.json`, overlay triplets in `core/vcpkg-triplets`) into `core/vcpkg_installed/<triplet>` (override with `KYOKAI_CODECS_DIR`). Uses `VCPKG_ROOT`, Visual Studio's bundled `vcpkg` on Windows, or `vcpkg` on `PATH`.
- **Android bridge template verification (`tools/check-androidbridge.ps1`)**: PowerShell (`pwsh`) compares `MyGoBridgeClient.kt`, `MyGoCertAllowlist.kt`, `MyGoIdentityProvider.kt`, and `MyGoNetworkSnapshot.kt` under `internal/androidhost` byte-for-byte against the resolved `MyGo-Network` module's `androidbridge/android` templates (verifying signing certificate SHA-256 pins, normalizing line endings, and substituting `package com.yuanzhe.kyokai`; pass `-Write` to regenerate those four files while keeping lifecycle glue in `Androidhost.kt` and `BridgePackages.kt` separate).
- **Platform prerequisites**:
  - **Windows** (x64, ARM64): Visual Studio 2026 (or Build Tools) with C++ tools for the target architecture, Windows SDK, and "C++ Clang Compiler for Windows" (needed by `ring` on ARM64; add `VC\Tools\Llvm\ARM64\bin` to `PATH`). Git for Windows provides `bash` and OpenSSL.
  - **macOS** (Apple silicon, Intel): Xcode Command Line Tools, `pkgconf` (`brew install pkgconf`), and `nasm` (`brew install nasm` for x64 builds).
  - **Linux** (x64, ARM64): `build-essential`, `cmake`, `ninja-build`, `pkg-config`, `nasm`, `curl`, `zip`, `unzip`, `libpipewire-0.3-dev`, `libva-dev`, `libgbm-dev`, `libclang-dev`, and a Secret Service (GNOME Keyring or KWallet) for persistent stores. Clone the pinned `vcpkg` commit (`third_party/upstream.json`) into `build/tools/vcpkg`, run `bootstrap-vcpkg.sh -disableMetrics`, and set `VCPKG_ROOT`.
  - **Android** (`arm64-v8a`): JDK 17, Android SDK (platform 36, build-tools), and Android NDK (`scripts/build-android-core.sh` adds `aarch64-linux-android`).

### Regenerating `libvpx` / `libaom` bindings

Pre-generated Rust bindings live in `core/third_party/rustdesk-codec/generated` so ordinary builds need neither `bindgen` nor `libclang`. After moving the `vcpkg` baseline, regenerate them with `bindgen-cli` (`cargo install bindgen-cli --locked`):

```bash
inc=core/vcpkg_installed/arm64-windows-static/arm64-windows-static/include
out=core/third_party/rustdesk-codec
bindgen $out/src/bindings/vpx_ffi.h -o $out/generated/vpx_ffi.rs --allowlist-type '^[vV].*' \
  --allowlist-var '^[vV].*' --allowlist-function '^[vV].*' --rustified-enum '^[vV].*' \
  --distrust-clang-mangling --no-layout-tests --no-doc-comments -- -I$inc
bindgen $out/src/bindings/aom_ffi.h -o $out/generated/aom_ffi.rs \
  --allowlist-type '^(aom|AOM|OBU|AV1).*' --allowlist-var '^(aom|AOM|OBU|AV1).*' \
  --allowlist-function '^(aom|AOM|OBU|AV1).*' --rustified-enum '^(aom|AOM|OBU|AV1).*' \
  --distrust-clang-mangling --no-layout-tests --no-doc-comments -- -I$inc
```

## Commands

For daily Go or UI edits, keep Go build/test caches warm and start with the smallest affected package (for example `GOWORK=off go test -p 1 ./internal/ctl`), reserving `-count=1` for deliberate uncached runs and relying on CI for multi-platform Rust builds unless changing `core/`. Run the full verification gate from the repository root (so `rust-toolchain.toml` and `.cargo/config.toml` are loaded):

```bash
GOWORK=off go run ./tools/deps check          # pinned vs latest MyGo, EasyTier, RustDesk, vcpkg, smoltcp, Rust
scripts/codecs.sh                             # build static libvpx, libaom, and Opus for this platform (once)
GOWORK=off go mod tidy -diff
GOWORK=off go mod verify
gofmt -l cmd internal tools
GOWORK=off go vet ./...
GOWORK=off go test ./...
GOWORK=off CGO_ENABLED=0 go test ./...
GOWORK=off go tool mygo vet .
GOWORK=off go tool mygo i18n check
GOWORK=off go run ./tools/checkdocs           # verify doc/en-us and doc/zh-cn structural parity
./tools/check-androidbridge.ps1 -NetworkRoot "$(GOWORK=off go list -m -f '{{.Dir}}' github.com/YuanZhe-99/MyGo-Network)"
python3 -B -m unittest discover -s .github/scripts -p 'test_*.py'
cargo fmt --manifest-path core/Cargo.toml --all --check
cargo clippy --manifest-path core/Cargo.toml --workspace --all-targets -- -D warnings
cargo test --manifest-path core/Cargo.toml --workspace
cargo deny --manifest-path core/Cargo.toml check
```

`go.mod` ignores `build/`, `core/target/`, and `core/vcpkg_installed/` so concurrent Cargo or `vcpkg` builds never interfere with `go test ./...` or `go mod tidy`. Run `go test -race ./...` on Linux, macOS, Windows x64, or WSL when changing goroutine synchronization (Go's race detector is unavailable on Windows ARM64).

## Dev loop

- **Core build helper**: `bash scripts/core-cargo.sh` runs Cargo for `kyokai-core` (on Windows, using pinned `easytier-proto` sources and external `protoc` without touching `core/Cargo.lock`). Unsigned desktop dev builds can reuse a digest-verified core from `build/core-cache` (`tools/corecache`); delete that directory to force a fresh compile, and reserve `CORE_PREBUILT=1` for trusted pre-staged binaries such as release CI.
- **Isolated development instances**: Use `KYOKAI_PROFILE=<name>` to run alongside an installed Kyokai with its own single-instance lock, socket, and state directory (`Kyokai-<profile>`). `KYOKAI_SVC` and `KYOKAI_SOCKET` override the engine binary and socket path. Tests opening a real core on macOS or Linux Secret Service create disposable items (`master-key.test-…`, `master-key.smoke-…`) and delete them on exit.
- **macOS signing & launch**: Pass `MYGO_SIGN=<certificate SHA-1>` to `scripts/build.sh` so macOS TCC permissions persist across local rebuilds, and launch via `open` (not from a shell) so macOS attributes the child engine to `Kyokai.app`.
- **Headless Linux capture testing**: Use `Xvfb :99` with `DISPLAY=:99` for X11 tests (ensuring `/tmp/.X11-unix` has a writable socket in containerized/WSL environments), or headless `sway` (`WLR_BACKENDS=headless` with GL renderer) plus `xdg-desktop-portal-wlr` (`chooser_type=none`) on `dbus-run-session` for Wayland ScreenCast checks.

```bash
scripts/build.sh                                   # build for current desktop OS/arch
KYOKAI_PROFILE=dev build/windows-arm64/Kyokai.exe  # isolated dev GUI instance
KYOKAI_PROFILE=dev kyokai status
KYOKAI_NETWORK_SECRET=… kyokai network-set --server tcp://host:11010 --name devnet
KYOKAI_PASSWORD=… kyokai connect --device e4a91c087b3d2f10
KYOKAI_BACKUP_PASSPHRASE=… kyokai backup --file id.json
scripts/smoke.sh user                              # end-to-end engine check with real core
SCREENSHOT_DIR=$PWD/.dev/shots go test ./internal/gui/
KYOKAI_CORE_LIB=/abs/path/libkyokai_core.dylib go test ./internal/core/
```

### Cross-version upgrade, impaired-link, and benchmark tests

- **Store upgrade compatibility (Windows)**: `TestCoreUpgrade` verifies DPAPI store compatibility, preference updates, old-version readback, and backup recovery between two trusted ABI 11 libraries:

```bash
bash scripts/core-cargo.sh build --locked --manifest-path core/Cargo.toml -p kyokai-core
KYOKAI_PREVIOUS_CORE="$previous" KYOKAI_CORE_LIB="$current" go test -count=1 -run '^TestCoreUpgrade$' ./internal/engine
```

- **Local impaired-link proxy (`tools/netdelay`)**: Injects RTT, bandwidth caps, jitter, periodic stalls (`-stall`), and black-hole cuts (`-cut AFTER/FOR`) against a host accepting connections on `127.0.0.1/32`:

```bash
go run ./tools/netdelay -listen 127.0.0.1:47400 -to 127.0.0.1:47310 -rtt 230ms -rate 3mbit -jitter 20ms -stall 45s/3s
KYOKAI_PROFILE=ctl KYOKAI_PASSWORD=… kyokai connect --device e4a91c087b3d2f10 --address 127.0.0.1:47400
KYOKAI_PROFILE=ctl kyokai watch --id 1 --seconds 600 --keys shift --keys-every 300ms
```

- **Opt-in Rust failover and transport suites** (note: two local EasyTier nodes on one machine must dial a host LAN IP rather than `127.0.0.1`):

```bash
# Multi-node EasyTier failover & view-only desktop recovery
cargo test --manifest-path core/Cargo.toml -p kyokai-core desktop_recovery_after_direct_cut -- --ignored --nocapture

# Impaired UDP relay transport comparison (smoltcp TCP+TLP vs QUIC-BBR vs KCP-Turbo, with/without FEC)
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core linkbench -- --ignored --nocapture
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core transportbench -- --ignored --nocapture

# Full session stack benchmark over simulated links (STREAMBENCH_SECONDS adjusts duration)
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core streambench -- --ignored --nocapture
```

`cargo test --manifest-path core/Cargo.toml -p kyokai-core real_screen -- --ignored` exercises live screen capture and read-only input hooks on a graphical desktop without injecting events.

## Spikes

`spikes/` contains standalone feasibility experiments with isolated `go.mod` / Cargo manifests so they are excluded from the main product build and test gate. Proven designs graduate into product packages and crates, while upstream findings live in [upstream.md](upstream.md).

## Testing principles

- Write table-driven tests covering product contracts, security boundaries, wire/API parsing, and state machines; include a regression test for every fixed bug.
- Avoid brittle tests asserting exact UI copy or private internal state (`go tool mygo i18n check` validates localization catalogs).
- Keep default offline unit tests (`go test ./...`) under one minute, clean up test-owned temporary paths across all return paths, and gate live-network, official-core, and hardware-capture tests behind environment variables or `#[ignore]`.
