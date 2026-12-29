# CI/CD

GitHub Actions workflows live in `.github/workflows/` and run on the `github` remote.

## Workflows

| Workflow | Trigger | Purpose |
|---|---|---|
| `ci.yml` → `changes` | Push to `main`, PRs, manual | Classifies changes (`code`, `rust`, `android`); docs-only changes run static checks without compiling native cores or packages. |
| `ci.yml` → `checks` | Push to `main`, PRs, manual | Runs `gofmt`, cross-OS `go vet` (Windows, macOS, Linux), `mygo i18n check`, `checkdocs`, `cargo fmt`, `cargo deny`, `govulncheck` across all desktop OSes, `gitleaks`, and informational `tools/deps check`. |
| `ci.yml` → `rust` | Full checks except UI-only PRs | Runs `cargo clippy --all-targets -- -D warnings` and `cargo test --workspace` on `windows-11-arm`, `macos-latest`, and `ubuntu-24.04`. |
| `ci.yml` → `test` | When `code` changed | Runs Go tests against a [verified core](#desktop-core-reuse) across six desktop runners (`windows-11-arm`, `windows-latest`, `macos-latest`, `macos-15-intel`, `ubuntu-24.04`, `ubuntu-24.04-arm`), including `-race` on Linux x64, `mygo vet`, and `scripts/smoke.sh user` on primary runners; uploads unsigned packages on `main`/manual runs. |
| `ci.yml` → `android` | When `android` changed | Builds 16 KB-aligned `libkyokai_core.so` with NDK clang, runs `mygo build -platform android/arm64` (Temurin 17, cached Gradle, retries on transient errors; debug signing only), verifies `zipalign -c -P 16 4`, and uploads `Kyokai-<version>-android-arm64.apk`. |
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
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`, `mygo build` | A stable release fails without signed updates |
| `KYOKAI_SIGNING_KEY` | `release.yml` (Windows, Linux), `scripts/build.sh` | Helper bundles are unsigned; installed helpers prompt for administrator approval on update |
| `KYOKAI_MACOS_CERT_P12`, `KYOKAI_MACOS_CERT_PASSWORD` | `release.yml` (macOS: base64 `.p12` Apple Development cert + password) | macOS builds are ad-hoc signed, so TCC privacy grants and Keychain access reset across updates |
| `KYOKAI_ANDROID_KEYSTORE`, `KYOKAI_ANDROID_KEYSTORE_PASSWORD`, `KYOKAI_ANDROID_KEY_ALIAS`, `KYOKAI_ANDROID_KEY_PASSWORD` | `release.yml` (Android: base64 `.jks` release keystore) | Tag publication fails. CI uses debug signing |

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

## CI and release verification

`CI` runs on pull requests, pushes to `main` and manual dispatch. The `Result` job checks the expected jobs against the change classification. Ordinary documentation edits can omit platform jobs. An unknown base, a change to the version history or a manual check runs the full matrix. `GOWORK=off` isolates the module. CI runs `python3 -B -m unittest discover -s .github/scripts` and validates the workflow syntax with a checksum-pinned actionlint binary.

Run `Release` manually for a preview without production signing keys or publication. Pull requests that change delivery scripts also get a preview. Only a pushed annotated `vX.Y.Z` tag can publish. Push the commit first, let the full `main` CI pass, then push the tag. Preflight checks the exact commit, the version and both histories. Publication verifies the remote draft and the published files. A conflicting draft or a public release is never overwritten. The `release-preview` artifact contains the bilingual page.

`.github/distribution.json` lists the platform targets and the mapping from build outputs to manual downloads. Only the public names of standalone installers, disk images and portable ZIPs change during staging. Older releases keep their original names. The application continues to read the existing `update-<os>-<arch>.json` feed. Every signed update must have a matching target, URL, byte count and signature. The release publishes the platform download table, signing status, checksums and links to the tagged sources.

On `main`, the Apple Silicon test job prepares both codec targets for the release cache. The Rust core is a private workspace library with Cargo version `0.0.0`. The host passes the product version at startup. The host checks the separate ABI version before loading the core. Release builds compile the core independently.

### Runner selection

Hosted runners are the default. `MYGO_MACOS_ARM64_RUNNER`, `MYGO_MACOS_X64_RUNNER` and `MYGO_LINUX_ARM64_RUNNER` select `github` or `self-hosted` for existing targets. `MYGO_MACOS_RELEASE_RUNNER` selects a separate signing Mac where applicable. Provide a read-only `MYGO_RUNNER_READ_TOKEN` for the repository runner inventory. Before dispatch, `MYGO_RUNNER_FALLBACK=github` chooses the matching hosted platform if no eligible runner is available. Set `stop` to fail instead. After dispatch, GitHub queues the selected job. Cancel and rerun it if the machine goes offline.

Use isolated ephemeral workers restricted to trusted workflows. Standard self-hosted labels must include OS, architecture and `mygo-native` for tests, `mygo-release` for signing or `mygo-apple-lab` for the isolated Linux ARM64 job. Labels alone cannot restrict access. Keep untrusted pull requests on hosted runners. Configure access controls before registering a worker.

Run **macOS under Linux** manually on `main` with `hosted-arm64` or `hosted-x64` for a single GitHub-hosted check, even when the lab is off. It builds Darwin ARM64 / x86_64 with `CGO_ENABLED=0`, links `./cmd/kyokai` and verifies the Mach-O architecture with the [owngoal verifier](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/releases). Each run selects the highest published stable `vX.Y.Z`, including new major versions. Drafts, previews and toolchain releases are excluded. The job records the tag and commit in its summary. These runs use no Apple SDK, guest, signing keys or release uploads.

`configured` follows `MYGO_MACOS_UNDER_LINUX`. The default `off` disables this route. `manual` enables manual runs and `shadow` also runs on pushes to `main`. Only a separately authorized, disposable Linux ARM64 worker with `MYGO_APPLE_LAB_APPROVED=true` may run a guest. The default `adapter` driver calls `/opt/mygo-lab/bin/macos-under-linux` with `--source`, `--output` and `--commit`. For `MYGO_APPLE_LAB_DRIVER=idroid`, provision an isolated guest at `/opt/mygo-lab/guest/root` and the matching `/opt/mygo-lab/guest/build-ikernel/ikernel`. The launcher comes from the same checkout as the verifier. The probe checks it against the digest captured at checkout, locks the guest and requires `TestOlder` to pass. The operator must verify applicable Apple authorization before provisioning. Discard the worker after the job. Native macOS checks and release signing stay separate.
