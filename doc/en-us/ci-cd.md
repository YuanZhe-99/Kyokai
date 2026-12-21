# CI/CD

GitHub Actions workflows live in `.github/workflows/` and run on the `github` remote.

## Workflows

| Workflow | Trigger | Purpose |
|---|---|---|
| `ci.yml` → `changes` | Push to `main`, PRs, manual | Classifies changes (`code`, `rust`, `android`); docs-only changes run static checks without compiling native cores or packages. |
| `ci.yml` → `checks` | Push to `main`, PRs, manual | Runs `gofmt`, cross-OS `go vet` (Windows, macOS, Linux), `mygo i18n check`, `checkdocs`, `cargo fmt`, `cargo deny`, `govulncheck` across all desktop OSes, `gitleaks`, and informational `tools/deps check`. |
| `ci.yml` → `rust` | When `rust` changed | Runs `cargo clippy --all-targets -- -D warnings` and `cargo test --workspace` on `windows-11-arm`, `macos-latest`, and `ubuntu-24.04`. |
| `ci.yml` → `test` | When `code` changed | Runs Go tests against a [verified core](#desktop-core-reuse) across six desktop runners (`windows-11-arm`, `windows-latest`, `macos-latest`, `macos-15-intel`, `ubuntu-24.04`, `ubuntu-24.04-arm`), including `-race` on Linux x64, `mygo vet`, and `scripts/smoke.sh user` on primary runners; uploads unsigned packages on `main`/manual runs. |
| `ci.yml` → `android` | When `android` changed | Builds 16 KB-aligned `libkyokai_core.so` with NDK clang, runs `mygo build -platform android/arm64` (Temurin 17, cached Gradle, retries on transient errors; release keystore on `main` only, `-debug` otherwise), verifies `zipalign -c -P 16 4`, and uploads `Kyokai-<version>-android-arm64.apk`. |
| `release.yml` | Tag push `v*`, manual | Builds, verifies, signs, and publishes all desktop packages (Windows x64/ARM64 NSIS installers + portable `.zip`s, macOS Apple silicon & Intel signed `.dmg`s verified with `hdiutil` and strict `codesign`, Linux x64/ARM64 `.deb`, `.tar.gz` + `install.sh`, and `.AppImage`), signed Android ARM64 `.apk`, signed MyGo auto-update archives/deltas/manifests, and `SHA256SUMS.txt` after verifying the tag matches `internal/version.Version`. |
| `upstream.yml` | Weekly, manual | Runs `go run ./tools/deps check -strict` and opens an issue whenever MyGo, EasyTier, RustDesk, `vcpkg`, `smoltcp`, or Rust moves. |
| `dependabot.yml` | Weekly | Keeps GitHub Actions, Go modules (excluding MyGo), and Cargo dependencies (excluding `windows` ≥ 0.63) up to date. |

## Desktop core reuse

Desktop Rust and test jobs share `.github/actions/codecs` and `scripts/protoc.sh`. The codec action caches `core/vcpkg_installed` by runner OS, architecture, targets, `core/vcpkg*.json`, and triplets; on a miss it bootstraps the pinned `vcpkg`, restores its binary cache, and runs `scripts/codecs.sh`. Only `main` writes the codec install tree cache, which release jobs may restore.

For non-release desktop test jobs, `tools/corecache` restores an unsigned native core library strictly by an exact build key covering target triple, Rust/platform toolchains, compile flags, runner image, core sources and patches, Cargo lockfile, upstream pins, build scripts, codec archives, and `protoc`. Only successful `main` runs publish this cache; missing entries, mismatched keys, or SHA-256 mismatches fall back to compiling from scratch. Signed builds and `release.yml` always bypass this cache and compile cleanly using the release profile in `core/Cargo.toml`.

Test jobs point `CORE_RELEASE` at `build/test-core/<target>` and stage unsigned dev packages with `CORE_PREBUILT=1` (with LTO disabled and 16 codegen units for fast CI iteration). On macOS, CI uses an ephemeral unlocked keychain; on Ubuntu, `smoke.sh` runs under a private session bus with an unlocked test keyring. On Windows, `scripts/core-cargo.sh` builds pinned `easytier-proto` sources with external `protoc` instead of invoking EasyTier's build-time downloader; review `scripts/core-cargo.sh` and compare generated Rust/descriptor outputs whenever EasyTier is updated.

## Secrets

| Secret | Used by | Effect when unset |
|---|---|---|
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`, `mygo build` | No signed desktop self-update archives or manifests are published |
| `KYOKAI_SIGNING_KEY` | `release.yml` (Windows, Linux), `scripts/build.sh` | Helper bundles are unsigned; installed helpers prompt for administrator approval on update |
| `KYOKAI_MACOS_CERT_P12`, `KYOKAI_MACOS_CERT_PASSWORD` | `release.yml` (macOS: base64 `.p12` Apple Development cert + password) | macOS builds are ad-hoc signed, so TCC privacy grants and Keychain access reset across updates |
| `KYOKAI_ANDROID_KEYSTORE`, `KYOKAI_ANDROID_KEYSTORE_PASSWORD`, `KYOKAI_ANDROID_KEY_ALIAS`, `KYOKAI_ANDROID_KEY_PASSWORD` | `ci.yml`, `release.yml` (Android: base64 `.jks` release keystore) | Android APKs are debug-signed and cannot upgrade existing release installs in place |

Private keys live exclusively in GitHub Secrets and offline backups (never in the repository). Always pass `-o <new-dir>` to `go tool mygo keygen` so shared per-user MyGo keys are not overwritten. Helper bundle keys (`go run ./tools/sign keygen`) correspond to `internal/bundlesig/release.pub`. Every GitHub Action in `.github/workflows/` and `.github/actions/` is pinned to an immutable commit SHA.

## Upstream update procedure

Begin every change set with `go run ./tools/deps check`. When any upstream has moved:

1. **MyGo**: Run `go run ./tools/deps update`, preview and apply `go tool mygo migrate-ui .` (`-write`), and review reactive signal bindings and list identities by hand.
2. **EasyTier**: Update `third_party/upstream.json` (tag and commit) together with both Cargo pins in `core/kyokai-core/Cargo.toml`; verify `thunk-noop` features and `scripts/core-cargo.sh` generated proto files; prune obsolete ignores in `core/deny.toml`; verify two live engines connecting over a standard server.
3. **RustDesk**: Review the upstream diff of every vendored file before advancing the pin.
4. **vcpkg (`libvpx`, `libaom`, `Opus`)**: Update `third_party/upstream.json` and `core/vcpkg-configuration.json` together, run `scripts/codecs.sh`, regenerate `rustdesk-codec` bindings ([development.md](development.md)), review codec release notes and licenses under `third_party/licenses/`, and run `cargo test --manifest-path core/Cargo.toml -p kyokai-core soft`.
5. **smoltcp**: Unpack the new `.crate` into `core/third_party/smoltcp`, reapply Kyokai's patches per `KYOKAI.md`, and run both `kyokai-core`'s `smoltcp` tests and the crate's own test suite.
6. **Rust**: Update `rust-toolchain.toml` and workflow toolchain pins.
7. **Verify and record**: Run the full verification gate, update pinned versions in `doc/*/README.md` (`checkdocs`), and record checked versions (including unchanged pins) in [version-history.md](version-history.md) at release time.
