# Development

## Requirements

- Go 1.27.5 (`go.mod`; an older Go downloads it automatically). MyGo is a Go tool dependency
  (`go tool mygo …`).
- Rust 1.100.1 with `rustfmt` and `clippy` (`rust-toolchain.toml`; rustup installs it on first use).
- Windows: Visual Studio 2026 (or its Build Tools) with the C++ tools for the target architecture
  (ARM64 and/or x64), the Windows SDK, and the component "C++ Clang Compiler for Windows" — `ring`
  needs clang on `aarch64-pc-windows-msvc`; put the installation's `VC\Tools\Llvm\ARM64\bin` on
  `PATH` (the component does not). Git for Windows provides bash and OpenSSL.
- Linux (Debian 13 / Ubuntu 24.04, x86_64): Go and rustup, `build-essential`, `cmake`, `ninja-build`,
  `pkg-config`, `nasm` (libvpx and aom on x64), `curl`, `zip` and `unzip` (vcpkg),
  `libpipewire-0.3-dev`, `libva-dev`, `libgbm-dev` and `libclang-dev` (the PipeWire and libva
  bindings are generated as the core builds; the core then needs `libpipewire-0.3`, `libva` and
  `libva-drm` at run time, and loads FFmpeg's libavcodec where there is one), and a Secret Service (GNOME Keyring or
  KWallet) for a store that persists. To try X11 hosting without touching the desktop: `Xvfb :99`
  and an engine with `DISPLAY=:99`; Wayland: a headless sway (`WLR_BACKENDS=headless`, the GL
  renderer, not pixman) with `xdg-desktop-portal` and `xdg-desktop-portal-wlr` (`chooser_type=none`)
  on a bus of its own (`dbus-run-session`), which shares the screen without asking but has no
  RemoteDesktop. No vcpkg ships with the system:
  clone the pinned commit (`third_party/upstream.json`) into `build/tools/vcpkg`, run its
  `bootstrap-vcpkg.sh -disableMetrics`, and point `VCPKG_ROOT` at it. The Linux port is in
  progress (`PLAN.md`): the core, the engine and the local API build and test; capture and input
  do not exist yet.
- macOS: the Xcode command line tools; Go and rustup (Homebrew works); `pkg-config`
  (`brew install pkgconf`), which vcpkg needs for aom, and `nasm` (`brew install nasm`), which
  aom's x64 build needs on an Apple silicon Mac.
- `protoc` for EasyTier's protocol files: `scripts/protoc.sh` downloads the pinned release
  (36.2) into `build/tools` once, checks its SHA-256 and prints its path. Windows uses
  PowerShell's `Expand-Archive` when `unzip` is unavailable. `scripts/build.sh` and
  `scripts/smoke.sh` use it on their own; for plain cargo commands run
  `export PROTOC=$(scripts/protoc.sh)` first. Without `PROTOC`, EasyTier's build would download
  an unverified release candidate on Windows.
- `cargo-deny` (`cargo install cargo-deny --locked`) for the dependency check; on Windows ARM64 it
  builds only once clang is installed.
- `cargo-about` (`cargo install cargo-about --locked --features cli`) for the license file that
  `scripts/build.sh` puts into every package.
- libvpx 1.16.0, libaom 3.15.2 and Opus 1.6.1, linked statically into the core: `scripts/codecs.sh`
  builds them with vcpkg in manifest mode (`core/vcpkg.json`, the registry pinned in
  `core/vcpkg-configuration.json`, overlay triplets in `core/vcpkg-triplets`) into
  `core/vcpkg_installed/<triplet>` (not committed); run it once per target before cargo, and
  again when the vcpkg pin moves. It uses `VCPKG_ROOT` when set, else the vcpkg that ships with
  Visual Studio 2026 (the "vcpkg package manager" component, read-only in its installation folder)
  on Windows, else `vcpkg` from `PATH`. vcpkg keeps its tools (CMake, a portable MSYS2 and Perl for
  libvpx's configure, NASM for x64), downloads and binary cache in its shared default places
  (`%LOCALAPPDATA%\vcpkg` on Windows); nothing is installed system-wide and `PATH` is not changed.
  macOS needs `brew install nasm` for the x64 slice. `KYOKAI_CODECS_DIR` points the core's build
  at another install tree.
- The libvpx and libaom bindings (`core/third_party/rustdesk-codec/generated`) are generated ahead
  of time, so builds need neither bindgen nor libclang. After moving the vcpkg pin, regenerate them
  with `bindgen-cli` (`cargo install bindgen-cli --locked`) and clang's `libclang` (Visual Studio's
  `VC\Tools\Llvm\ARM64\bin` as `LIBCLANG_PATH` on Windows):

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

  These are RustDesk's settings (`libs/scrap/build.rs`). The declarations are the same on every
  64-bit target Kyokai builds: C `long` stays `c_long`.

## Commands

```bash
go run ./tools/deps check          # pinned vs latest MyGo, EasyTier, RustDesk, vcpkg, Rust
scripts/codecs.sh                  # libvpx and libaom for this platform (once, before cargo)
gofmt -l cmd internal tools
go vet ./...
go test ./...
CGO_ENABLED=0 go test ./...
go tool mygo vet .
go tool mygo i18n check
go run ./tools/checkdocs           # doc/en-us and doc/zh-cn mirror each other
cargo fmt --manifest-path core/Cargo.toml --all --check
cargo clippy --manifest-path core/Cargo.toml --workspace --all-targets -- -D warnings
cargo test --manifest-path core/Cargo.toml --workspace
cargo deny --manifest-path core/Cargo.toml check
```

Run cargo from the repository root: `rust-toolchain.toml` and `.cargo/config.toml` are read from
the current directory, not from `--manifest-path`.

Go package discovery skips `build/`, `core/target/` and `core/vcpkg_installed/` through
the `ignore` block in `go.mod`. This keeps `go test ./...` and `go mod tidy` out of the
temporary directories that Cargo and vcpkg create and remove during a concurrent build.

Go's race detector (`go test -race ./...`) does not run on Windows on ARM: run it under WSL, or on
Linux or macOS, after a change to what goroutines hand the main thread. CI runs it on Linux.

## Dev loop

`bash scripts/core-cargo.sh` runs Cargo for the core. On Windows it uses the pinned EasyTier
protocol sources in a separate build directory with the fallback downloader disabled.
It needs the external `protoc` and its includes. Cargo's source cache and `core/Cargo.lock`
remain untouched. Direct Cargo commands with `PROTOC` set still work with the upstream graph.

Desktop development builds can reuse a matching unsigned core from `build/core-cache`.
`scripts/build.sh` and `scripts/smoke.sh` check the build inputs and library digest before use.
Removing that cache forces the normal build path. Use the original `CORE_PREBUILT` path only
for libraries staged by a trusted build, such as the release workflow.

On Windows `TestCoreUpgrade` opens a fresh DPAPI profile with `KYOKAI_PREVIOUS_CORE` if
supplied, opens it with `KYOKAI_CORE_LIB`, changes the global network preferences and checks
the older build can still read the identity, policy and preferences. It also restores an identity
backup in a separate directory. Use absolute paths to trusted ABI 11 builds for the same CPU.
Setting just `KYOKAI_CORE_LIB` tests restart and restore with the same library.

```bash
bash scripts/core-cargo.sh build --locked --manifest-path core/Cargo.toml -p kyokai-core
KYOKAI_PREVIOUS_CORE="$previous" KYOKAI_CORE_LIB="$current" go test -count=1 -run '^TestCoreUpgrade$' ./internal/engine
```

```bash
scripts/build.sh windows/arm64           # or no target: this machine's platform
KYOKAI_PROFILE=dev build/windows-arm64/Kyokai.exe
KYOKAI_PROFILE=dev build/windows-arm64/bin/kyokai-svc.exe ctl status
KYOKAI_NETWORK_SECRET=… kyokai-svc ctl network-set --server tcp://host:11010 --name net
KYOKAI_PASSWORD=… kyokai-svc ctl connect --device 482916735   # then on the host: ctl allow --id N
KYOKAI_BACKUP_PASSPHRASE=… kyokai-svc ctl backup --file id.json   # restore --file, reset-identity --yes
scripts/smoke.sh user                    # the engine end to end with the real core
SCREENSHOT_DIR=$PWD/.dev/shots go test ./internal/gui/
KYOKAI_CORE_LIB=/abs/path/kyokai_core.dll go test ./internal/core/
```

`KYOKAI_PROFILE` keeps a development instance apart from an installed Kyokai: its own app name,
single-instance lock, socket and state directory (`Kyokai-<profile>`). `KYOKAI_SVC` points the GUI at
another engine binary, `KYOKAI_SOCKET` at another socket. The ABI smoke test needs an absolute
library path. On macOS and on Linux with a Secret Service the tests that start a real core
(`cargo test`, the ABI smoke test, `scripts/smoke.sh`, which on Linux removes its item with
`secret-tool` from `libsecret-tools`) make a Keychain or Secret Service item for a fresh profile (`master-key.test-…`, `master-key.smoke-…`)
and delete it when they finish; the Rust and Go tests fail if theirs remains. `ctl network-set` (the first network) and `ctl network-profile` (add one, or change
the one `--network` names) take the network secret from `KYOKAI_NETWORK_SECRET`, never from the
command line; `ctl network` and `ctl networks` show the settings without it, `ctl network-remove`
forgets one and `ctl network-direct` sets direct paths for all of them. `ctl cores` lists the
official EasyTier cores downloaded and downloadable, `ctl core-install --tag <tag>` downloads one,
`ctl network-backend --easytier <tag>` runs the networks on it (no `--easytier`: Kyokai Network) and
`ctl network-profile --toml-file <file>` sets a network's EasyTier options. Two engines with different
profiles, state directories and sockets on one machine see each other through the same network:
with no outside server, one engine with direct paths on lists a server that answers nowhere
(`tcp://127.0.0.1:9`) and the other lists that engine's listen port at this machine's own address
(`tcp://<address>:<port>`, the port from its status): EasyTier does not dial a loopback peer
(2026-10-21). Its link can run through `tools/netdelay` (below) the same way.

On macOS, sign local builds with the release identity (`MYGO_SIGN=<identity or its SHA-1>
scripts/build.sh`) once it is in the login keychain: ad hoc builds get a new identity each time,
which drops the privacy grants. Start the app with `open`, not from a shell, so that macOS counts
its engine as part of Kyokai; an engine started from a shell has no grants and sends the
placeholder picture. `ctl watch --type T --keys meta+a,enter` types into the host as the viewer
does (`--keys-every D` presses the keys again every D until the watch ends).

`ctl watch` prints a line each second: the frames that came, the longest gap between two, and
"stall" when that passed a second while the host says it sent frames ("still" for a still
screen, which sends none), and at the end the longest gap of the watch. `ctl logs` prints the engine's logs
(`logs.read`: the helper's and its agent's in the helper modes) to its owner or the helper's operator. `tools/netdelay` turns a
fast path into a slow, uneven one for trying sessions over high latency on one machine: a TCP
proxy that delays each direction by half the round trip, limits it to a rate, adds random jitter
and freezes the path now and then, keeping the bytes in order and the bytes waiting bounded.
`-cut AFTER/FOR` (such as `20s/5s`; FOR `0` for good) cuts the path once, both ways, AFTER past its
start: a black hole, not a close, so nothing passes and nothing is closed, the bytes sent wait and
arrive in order when the cut heals, and a connection accepted during the cut reaches its target
then. It shows how sessions and tunnels switch paths ([networking.md](networking.md), "Switching
paths"); the core's `threenode` test (`cargo test -p kyokai-core threenode -- --ignored`, about a
minute, on the LAN address) measures the same with three EasyTier nodes in one process.
With a development host accepting connections by address (including `127.0.0.1/32`):

```bash
go run ./tools/netdelay -listen 127.0.0.1:47400 -to 127.0.0.1:47310 -rtt 230ms -rate 3mbit -jitter 20ms -stall 45s/3s
KYOKAI_PROFILE=ctl KYOKAI_PASSWORD=… kyokai-svc ctl connect --device 482916735 --address 127.0.0.1:47400
KYOKAI_PROFILE=ctl kyokai-svc ctl watch --id 1 --seconds 600 --keys shift --keys-every 300ms
```

`desktop_recovery_after_direct_cut` starts isolated EasyTier nodes on the LAN address and runs
an authenticated view-only desktop session. It cuts the direct path and measures time to the first
frame after resuming, first with a relay and then with a second joined network available.
For encoded capture, check the resolution and codec printed for both paths. The transport test can
also pass with a `raw-rgba` placeholder. Under WSL, verify that the Xvfb display has its own socket
file in `/tmp/.X11-unix`. If the host directory is read-only, use a private mount namespace for
the test display. Leave the host's sockets untouched.

```bash
cargo test --manifest-path core/Cargo.toml -p kyokai-core desktop_recovery_after_direct_cut -- --ignored --nocapture
```

The core's `linkbench` test measures a session's transport between two EasyTier nodes in one
process, the controller reaching the host only through a UDP relay on this computer that delays,
drops (at random or in bursts) and queues datagrams at a bottleneck rate: a stream of 60 frames a
second with input beside it on one connection, as a session sends, then a bulk transfer on another,
each path with and without forward error correction ([networking.md](networking.md)). Run it in
release on the LAN address (EasyTier refuses loopback peers), about half a minute for each path and
setting; `LINKBENCH_PATHS` (`name:rtt_ms:loss_pct:burst:mbit`, comma-separated, mbit 0 for no
bottleneck), `LINKBENCH_FEC` (`0,1`), `LINKBENCH_MBIT` and `LINKBENCH_SECONDS` change what it runs:

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core linkbench -- --ignored --nocapture
```

The core's `transportbench` test compares `tcp` (vendored smoltcp with CUBIC + TLP), `quic`
(BBR + multi-stream + RFC 9221 datagrams) and `kcp` (pure-Rust KCP-Turbo ARQ + multi-stream +
datagrams) head-to-head over two live embedded EasyTier nodes through the same impaired relay:

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core transportbench -- --ignored --nocapture
```

The core's `streambench` test runs the full Kyokai session path (PQ/Noise framing, chunking,
`DeliveryControl`, `VideoQoS`, frame acknowledgements, input probes and optional bulk transfer)
over `testproxy`'s simulated links (`STREAMBENCH_SECONDS` controls duration per scenario):

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core streambench -- --ignored --nocapture
```

## Spikes

`spikes/` holds the Phase 0 feasibility programs, each with its own `go.mod` or Cargo workspace so
that the product gate never builds them. Their results go into [upstream.md](upstream.md) and
[platform-notes.md](platform-notes.md); code that proves itself moves into the product in a later
phase.

## Testing principles

Tests protect product contracts and error-prone logic, preferably table-driven; every fixed bug
gets a regression test. No tests for wording, internal state details or evidence collection.
Tests that need the network or an official EasyTier core run only when their
environment variables are set. `go test ./...` stays under a minute.

`cargo test ... real_screen -- --ignored` checks the real capture and the
input hooks on a machine with a desktop (it reads the screen into memory only and injects nothing).
