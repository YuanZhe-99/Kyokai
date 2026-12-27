# Packaging

`scripts/build.sh [goos/goarch …]` orchestrates desktop builds per target:

1. Builds static `libvpx`, `libaom`, and `Opus` via `scripts/codecs.sh` (unless already present).
2. Builds `kyokai-core` (`cargo build --release`), `kyokai-svc` (`CGO_ENABLED=0`), and `kyokai` (`cmd/kyokai-cli`) into `resources/<goos>-<goarch>/bin/`.
3. Copies `LICENSE`, `THIRD_PARTY_NOTICES.md`, `third_party/licenses/*`, and `cargo-about`-generated `RUST_LICENSES.txt` into `resources/licenses/` (failing the build if `cargo-about` is missing).
4. Runs `go tool mygo build` to produce platform packages under `build/`.

Native host requirements: Windows targets build on Windows (MSVC; ARM64 Windows can also build x64); macOS targets build on macOS; Linux targets build on Linux of the matching architecture with `libpipewire-0.3-dev`, `libva-dev`, `libgbm-dev`, and `libclang-dev`. `scripts/appimage.sh [arch]` builds Linux AppImages using SHA-256-verified `appimagetool` `1.9.1`. Passing `CORE_PREBUILT=1` reuses pre-staged core libraries (used by `release.yml`), and `MYGO_SIGN` forwards a signing identity to `mygo build -sign`. Unsigned local dev builds validate cached native libraries against current inputs before staging ([ci-cd.md](ci-cd.md#desktop-core-reuse)).

## Artifacts

| Platform | Outputs |
|---|---|
| **Windows** (`amd64`, `arm64`) | `Kyokai.exe` with `bin/kyokai-svc.exe`, `bin/kyokai.exe` ([cli.md](cli.md)), `bin/kyokai_core.dll`, and `licenses/`; per-user NSIS installer (`%LOCALAPPDATA%\Programs\Kyokai`, no admin required); portable `.zip`. |
| **macOS** (`arm64`, `amd64`) | `Kyokai.app` bundling `Contents/Resources/bin/kyokai-svc`, `bin/kyokai`, `bin/Kyokai Helper.app` (`libkyokai_core.dylib` + helper `kyokai-svc`, [run-modes.md](run-modes.md)), and `licenses/`; `.dmg` disk image. Both bundles include local network, camera and microphone explanations from `resources/darwin/*.lproj/InfoPlist.strings` in four languages. |
| **Linux** (`amd64`, `arm64`) | `kyokai` with `bin/kyokai-svc`, `bin/kyokai`, `bin/libkyokai_core.so`, and `licenses/`; `.deb` installing into `/opt/kyokai` (depends on GTK 4 `libgtk-4-1` 4.14+, `libayatana-appindicator3-1`, `libpipewire-0.3-0t64`, `libva2`, `libva-drm2`, and `libavcodec` 60–62; upgraded manually via `.deb`), rootless `.tar.gz` with `install.sh` (installs into `~/.local`, supports self-updates), and `.AppImage` (no self-update; helpers installed from AppImage do not auto-remove). |
| **Android** (`arm64-v8a`, Android 8.0+) | `Kyokai-<version>-android-arm64.apk` (`com.yuanzhe.kyokai`, controller only, 16 KB page-size aligned, packing `libmygoapp.so`, `libkyokai_core.so` from `scripts/build-android-core.sh`, and `assets/resources/licenses/`). |
| **Desktop updates** | With `MYGO_UPDATER_PRIVATE_KEY`: signed whole-app update archive, binary deltas, and `update-<target>.json` per target. |

Generated artifacts under `resources/<goos>-<goarch>/`, `resources/licenses/`, and `build/` are never committed.

## Signing

- **Helper bundles (Windows & Linux)**: When `KYOKAI_SIGNING_KEY` is configured, `scripts/build.sh` enables `internal/bundlesig.RequireSigned` at link time and writes `bundle.json` + `bundle.sig` (via `tools/sign bundle`; optional `bundle.pqsig` once `release.pqpub` is populated) so installed helpers verify self-updates without elevation ([run-modes.md](run-modes.md#updates)). Stripping signature files from a signed build prevents helper installation.
- **Desktop self-updater**: Ed25519 signature via `MYGO_UPDATER_PRIVATE_KEY` covering the complete application archive (including `kyokai-core`), verified against `mygo.json` → `updates.publicKey`.
- **macOS code signing**: Release builds sign `Kyokai.app`, nested binaries, `Kyokai Helper.app`, and `.dmg` images with an Apple Development certificate (hardened runtime + secure timestamp; `packaging/macos/app.entitlements` and `engine.entitlements` configure library validation, microphone, and camera entitlements for NanoKVM USB). Using a consistent Team ID preserves Screen Recording, Accessibility, and Keychain grants across updates and enables passwordless helper self-updates via `codesign --verify --deep --strict`. Because builds are not Apple-notarized, downloaded copies require clearing `com.apple.quarantine` once. Without a signing certificate, builds fall back to ad-hoc signing.
- **Windows code signing**: Executables and NSIS installers are currently unsigned, so Windows SmartScreen may prompt on first run.
- **Android APK signing**: Release APKs are signed with the release keystore (`KYOKAI_ANDROID_KEYSTORE*`) and verified with `zipalign -c -P 16 4` and `apksigner`.

## Licenses

Kyokai is licensed under **AGPL-3.0-only**. Every distribution includes `licenses/LICENSE`, `licenses/THIRD_PARTY_NOTICES.md` (viewable in **Settings › About & updates** beside the source URL), `licenses/RUST_LICENSES.txt` (generated from `core/about.toml` and `core/about.hbs`), `licenses/GPL-3.0.txt` (accompanying LGPL-3.0 EasyTier and GPL-3.0-or-later Open Screen Sharing), and static library texts from `third_party/licenses/` (`libvpx-LICENSE.txt`, `libvpx-PATENTS.txt`, `libaom-LICENSE.txt`, `libaom-PATENTS.txt`, `opus-LICENSE.txt`, `open-screen-sharing-LICENSE.txt`). `mygo build` also bundles `libghostty-vt` (MIT) into application resources.

## Vendor logos

Device vendor avatars ([gui.md](gui.md#structure)) are monochrome SVGs embedded at compile time from `internal/gui/assets/logos/` (never downloaded at runtime): 19 [Simple Icons](https://simpleicons.org/) files (CC0 1.0) and 1 public-domain Wikimedia Commons file, each attributed in `internal/gui/assets/logos/SOURCES.md`.

To add a vendor logo:
1. Save a path-only monochrome CC0 or public-domain SVG as `internal/gui/assets/logos/<slug>.svg`.
2. Document its file, brand, source URL, license, and trademark owner in `internal/gui/assets/logos/SOURCES.md`.
3. Map its whole-word matching keywords in `vendorKeywords` (`internal/gui/vendorlogo.go`) and add coverage in `TestDeviceLogoName` (`TestVendorLogosParse` enforces valid SVG parsing and keyword-to-file integrity).
