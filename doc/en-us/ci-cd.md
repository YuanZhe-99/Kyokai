# CI/CD

Workflows live in `.github/workflows` and run on GitHub. The private remote has no runner, so a
push there is checked only by the local gate.

| Workflow | Trigger | Does |
|---|---|---|
| `ci.yml` → changes | push to `main`, pull requests, manual | whether anything outside `doc/`, Markdown files, `dependabot.yml` or non-CI workflows changed since the push's previous commit or the pull request's base (`code`), and separately whether Rust (`rust`) or Android-affecting files (`android`) changed (always yes when run by hand); docs-only or config-only changes run the checks without the build jobs |
| `ci.yml` → checks | push to `main`, pull requests, manual | gofmt, `go vet` for Windows, macOS and Linux, interface catalogs, doc mirror, `cargo fmt`, `cargo deny`, Go advisories (govulncheck for Windows, macOS and Linux: only what the code reaches), secret scan (gitleaks), upstream pins (informational) |
| `ci.yml` → rust | same, when `rust` changed | `windows-11-arm`, `macos-latest` and `ubuntu-24.04` (with `libpipewire-0.3-dev`, `libva-dev`, `libgbm-dev`, `libclang-dev` and NASM): clippy and the Rust tests, beside the test jobs instead of before them |
| `ci.yml` → test | same, when `code` changed | Six desktop runners test Go against a [verified core](#desktop-core-reuse). `windows-11-arm`, `macos-latest` and `ubuntu-24.04` also run `mygo vet` and `scripts/smoke.sh user`. Ubuntu x64 runs Go with the race detector. On `main` or manual runs, those three runners plus `windows-latest` and `ubuntu-24.04-arm` upload unsigned packages. `macos-15-intel` runs tests only. |
| `ci.yml` → android | same, when `android` changed | `ubuntu-24.04` builds `libkyokai_core.so` with NDK clang, caches Gradle and runs `mygo build -platform android/arm64` with Temurin 17 and up to three attempts. Only `main` can use the configured keystore. Other refs and builds without that key use `-debug`. CI verifies 16 KB alignment with `zipalign -c -P 16 4` and uploads `Kyokai-<version>-android-arm64.apk` as `android-arm64`. |
| `release.yml` | tag `v*`, manual | Windows cores on `windows-latest` (x64) and `windows-11-arm`, each with its codec libraries (`.github/actions/codecs`), packaged on Ubuntu with NSIS; macOS built and packaged on `macos-latest`: the codec libraries for both slices (x64 cross-built), both cores in one cargo run, packaged as built (`CORE_PREBUILT`); a run by hand on `main` saves the codec trees a tag then restores; each disk image verified (`hdiutil verify`, a strict `codesign --verify` of the app in it, Gatekeeper's verdict printed); Linux built and packaged on `ubuntu-24.04` (x64) and `ubuntu-24.04-arm`: the `.deb`, the archive with `install.sh` (published once) and the AppImage (`scripts/appimage.sh`); Android built and packaged on `ubuntu-24.04` with Gradle caching and transient build retries (`Kyokai-<version>-android-arm64.apk`, signed when `KYOKAI_ANDROID_KEYSTORE` is set and 16 KB checked); matrix jobs (`core-windows`, `linux`) set `fail-fast: false`, `scripts/appimage.sh` and `scripts/protoc.sh` retry failed downloads, and `scripts/build.sh` retries `mygo build` up to three times when `CI` is set; a tag publishes with `SHA256SUMS.txt` after checking that it matches `internal/version`; spaces in file names become dots first, as GitHub stores them |
| `upstream.yml` | weekly, manual | `go run ./tools/deps check -strict`; opens an issue when MyGo, EasyTier, RustDesk, vcpkg or Rust has moved |
| `dependabot.yml` | weekly | Actions, Go modules (grouped, MyGo excluded) and Cargo (grouped, `windows` ≥ 0.63 excluded) |

## Desktop core reuse

The Rust and desktop test jobs use `scripts/protoc.sh` and `.github/actions/codecs`. The codec
action restores `core/vcpkg_installed` by runner OS, architecture, targets, `core/vcpkg*.json`
and triplets. On a miss it bootstraps the pinned vcpkg, restores its latest matching binary cache
and runs `scripts/codecs.sh` for libvpx, libaom and Opus. A compiler change can require new
binaries. Only `main` saves the install tree. The binary cache updates when a build adds files.
Release tags can reuse those codec caches. macOS gets NASM from Homebrew. Windows ARM64 adds
LLVM's clang to `PATH` for `ring`.

Desktop tests restore only the unsigned native library and its digest from an exact build key.
Only a successful run on `main` can publish this cache. A missing entry, wrong key or damaged
file triggers a build. The ABI tests, engine smoke test and packaging use the same checked
library. Release jobs build their own libraries. A matching ABI alone cannot identify a build.

The key covers the native target, Rust and platform tools, compile flags, runner image,
core sources and local patches, Cargo inputs, upstream pins, build helpers, actual codec
archives and `protoc` with its imports. Go application edits can reuse the same key.
`tools/corecache` limits cache reads to regular files, verifies the SHA-256 digest and
atomically replaces the staged library. A cache hit skips the Cargo build cache download.
The digest detects corruption. Keep the cache private to trusted builders. Signed builds
and the release workflow bypass this development cache.

`CORE_RELEASE` points tests and smoke checks at `build/test-core/<target>`. Packaging copies
that library into resources and uses `CORE_PREBUILT=1`. Desktop tests disable LTO and use
16 code generation units, with optimization level 1 on Intel macOS and 3 elsewhere. Releases
use the profile in `core/Cargo.toml`. Each runner keeps only the pinned Rust toolchain so the
runner's other toolchains cannot change the Cargo cache key. Only `main` saves this cache.
The test jobs have a separate key for release artifacts. macOS uses a dedicated unlocked
keychain. The Ubuntu smoke test uses a private session bus and an unencrypted default keyring
because unlocking an empty keyring with gnome-keyring alone creates no default collection.

Windows uses `scripts/core-cargo.sh` to build with the pinned `easytier-proto` sources and
external `protoc`. The build removes the unused downloader from its private source copy.
On an EasyTier upgrade review the build script and compare generated Rust and descriptor files
against a regular build with the same compiler before updating the adapter.

## Secrets

| Secret | Used by | Effect when unset |
|---|---|---|
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`, `mygo build` | no signed updates are published; installed apps stay on their version |
| `KYOKAI_SIGNING_KEY` | `release.yml` (Windows, Linux), `scripts/build.sh` | the helper's files are unsigned; an installed helper updates only with an administrator prompt |
| `KYOKAI_MACOS_CERT_P12`, `KYOKAI_MACOS_CERT_PASSWORD` | `release.yml` (macOS): the Apple Development certificate (`.p12`, base64) and its password | the macOS build is ad hoc signed, so privacy grants and Keychain access do not survive updates, and the release notes must say so |
| `KYOKAI_ANDROID_KEYSTORE`, `KYOKAI_ANDROID_KEYSTORE_PASSWORD`, `KYOKAI_ANDROID_KEY_ALIAS`, `KYOKAI_ANDROID_KEY_PASSWORD` | `ci.yml` and `release.yml` (Android): the upload/release keystore (base64 `.jks`), alias and passwords | the Android APK is signed with the debug key and cannot upgrade over an existing release installation |

The private halves live only in these secrets and in the maintainer's offline copy; the public
update key is `updates.publicKey` in `mygo.json`. Generate a MyGo key pair only with
`go tool mygo keygen -o <new directory>`: the default directory is shared by every MyGo project, and
`-force` would replace another app's key. The helper bundle key (`go run ./tools/sign keygen`) signs the
helper's files (`go run ./tools/sign bundle`); its public half is `internal/bundlesig/release.pub`.

Every action in the workflows and in `.github/actions/codecs` is pinned to a commit, with its
version in a comment beside it, which is what Dependabot moves. A tag or branch moved upstream then
runs nothing new in a release job, where any step could read these secrets, nor in `main`'s CI, whose
codec trees a release restores and links into the core it signs.

## Upstream update procedure

Every change set starts with `go run ./tools/deps check`. When an upstream has moved:

1. MyGo: `go run ./tools/deps update`, then `go tool mygo migrate-ui .` (preview), `-write`, and
   review identity and bound-value changes by hand.
2. EasyTier: move `third_party/upstream.json` (tag and commit) and the two Cargo pins in
   `core/kyokai-core/Cargo.toml` together; check that `thunk-noop` still matches the `thunk-rs`
   features EasyTier asks for; drop every `core/deny.toml` advisory ignore that the update makes
   unnecessary; then run two engines against a standard server (`ctl network-set`, `ctl status`
   shows both online and each other).
3. RustDesk: review the upstream diff of every vendored file before moving the pin.
4. vcpkg: move `third_party/upstream.json` (tag and commit) and the baseline in
   `core/vcpkg-configuration.json` together (`tools/deps` checks they match); run
   `scripts/codecs.sh`, regenerate the bindings ([development.md](development.md)), review the
   libvpx and libaom release notes and license files (`third_party/licenses`), and run the codec
   round-trip tests (`cargo test -p kyokai-core soft`).
5. smoltcp: unpack the new release's `.crate` into `core/third_party/smoltcp`, make Kyokai's changes
   again (`KYOKAI.md`) and run `cargo test --manifest-path core/Cargo.toml --workspace`
   (`kyokai-core/tests/smoltcp.rs`), then the crate's own tests (`KYOKAI.md` gives the command).
6. Rust: change `rust-toolchain.toml` and the toolchain in the workflows.
7. Run the full gate and record "MyGo vX / EasyTier vY / RustDesk Z / vcpkg V / Rust W (checked YYYY-MM-DD)"
   in [version-history.md](version-history.md), also when nothing changed.
