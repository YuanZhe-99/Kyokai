# 打包与发布产物

`scripts/build.sh [goos/goarch …]` 按目标平台编排桌面端完整打包流程：

1. 调用 `scripts/codecs.sh` 构建静态 `libvpx`、`libaom` 与 `Opus`（除非已就绪或传入了 `CORE_PREBUILT=1`）。
2. 编译 `kyokai-core`（`cargo build --release`）、`kyokai-svc`（`CGO_ENABLED=0`）与 `kyokai`（`cmd/kyokai-cli`）至 `resources/<goos>-<goarch>/bin/`（macOS 上将 `libkyokai_core.dylib` 与助手版 `kyokai-svc` 放入 `Contents/Resources/bin/Kyokai Helper.app`）。
3. 复制 `LICENSE`、`THIRD_PARTY_NOTICES.md`、`third_party/licenses/*` 及由 `cargo-about` 生成的 `RUST_LICENSES.txt` 至 `resources/licenses/`（缺少 `cargo-about` 时立即中止构建）。
4. 调用 `go tool mygo build` 在 `build/` 下生成各平台安装包（配置 `MYGO_UPDATER_PRIVATE_KEY` 时一并生成签名更新流文件）。

宿主要求：Windows Rust 核心须在 Windows 宿主编译（MSVC；Windows ARM64 可同时编译 x64，`release.yml` 随后在 Ubuntu 上通过 `CORE_PREBUILT=1` 打包 NSIS 与便携 ZIP）；macOS 目标须在 macOS 宿主构建（`MACOSX_DEPLOYMENT_TARGET=14.0`）；Linux 目标须在对应架构的 Linux 宿主构建且具备 `libpipewire-0.3-dev`、`libva-dev`、`libgbm-dev` 与 `libclang-dev`。`scripts/appimage.sh [arch]` 使用经 SHA-256 校验的 `appimagetool` `1.9.1` 制作 Linux AppImage。传入 `CORE_PREBUILT=1` 可复用预置核心库，`MYGO_SIGN` 将签名身份透传给 `mygo build -sign`。未签名本地开发构建在暂存前会按当前输入核验缓存库（[ci-cd.md](ci-cd.md#桌面核心复用)）。

## 发布产物与分发命名

`.github/distribution.json` 定义了内部 `build/` 产出到 GitHub Releases 公开手动下载文件名的映射关系，同时保持应用内自动更新清单与归档文件名不变以兼容既有客户端：

| 平台 | 包内组成 | 公开手动下载文件名（`.github/distribution.json`） |
|---|---|---|
| **Windows**（`amd64`、`arm64`） | `Kyokai.exe` 附带 `bin/kyokai-svc.exe`、`bin/kyokai.exe`（[cli.md](cli.md)）、`bin/kyokai_core.dll` 与 `licenses/` | `kyokai-<v>-windows-<arch>-setup.exe`（安装至 `%LOCALAPPDATA%\Programs\Kyokai` 的免管理员单用户 NSIS 安装包，由 `kyokai-setup-<v>-<arch>.exe` 暂存改名）；`kyokai-<v>-windows-<arch>-portable.zip`（由 `Kyokai-<v>-windows-<arch>.zip` 暂存改名） |
| **macOS**（`arm64`、`amd64`） | `Kyokai.app` 内含 `Contents/Resources/bin/kyokai-svc`、`bin/kyokai`、`bin/Kyokai Helper.app`（`libkyokai_core.dylib` 与助手用 `kyokai-svc`，[run-modes.md](run-modes.md)）、四语隐私用途说明（`resources/darwin/*.lproj/InfoPlist.strings`）与 `licenses/` | `kyokai-<v>-darwin-<arch>-installer.dmg`（由 `kyokai-<v>-<arch>.dmg` 暂存改名） |
| **Linux**（`amd64`、`arm64`） | `kyokai` 附带 `bin/kyokai-svc`、`bin/kyokai`、`bin/libkyokai_core.so` 与 `licenses/` | `kyokai_<v>_<arch>.deb`（安装至 `/opt/kyokai`，依赖 GTK 4 `libgtk-4-1` 4.14+、`libayatana-appindicator3-1`、`libpipewire-0.3-0t64`、`libva2`、`libva-drm2` 及 `libavcodec` 60–62，升级时手动覆盖安装新 `.deb`）、`kyokai-<v>-linux-<arch>.tar.gz` + `install.sh`（免 root 安装至 `~/.local`，支持自动更新）及 `Kyokai-<v>-<x86_64\|aarch64>.AppImage`（不支持自动更新；由此安装的助手记录空 `--app-dir` 而不触发自停用） |
| **Android**（`arm64-v8a`，Android 8.0+） | `com.yuanzhe.kyokai`（仅控制端，16 KB 页对齐，打包 `libmygoapp.so`、`scripts/build-android-core.sh` 产出的 `libkyokai_core.so`、AndroidX Window `1.5.1` 与 `assets/resources/licenses/`） | `Kyokai-<v>-android-arm64.apk` |
| **桌面自动更新与校验清单** | 签名全量更新归档、二进制差分包、各平台更新清单及全量校验值 | `update-<os>-<arch>.json`、`kyokai-<v>-<os>-<arch>.tar.gz`、`kyokai-<old>-to-<v>-<os>-<arch>.delta`（发布前经 OpenSSL Ed25519 验签）以及 `SHA256SUMS.txt` |

`resources/<goos>-<goarch>/`、`resources/licenses/` 与 `build/` 下的生成文件一律不提交至仓库。

## 签名机制

- **特权助手组件包（Windows 与 Linux）**：配置 `KYOKAI_SIGNING_KEY` 时，`scripts/build.sh` 在链接阶段置位 `internal/bundlesig.RequireSigned` 并通过 `tools/sign bundle` 生成 `bundle.json` 与 `bundle.sig`（同时提供 `KYOKAI_SIGNING_PQ_KEY` 且嵌入 `release.pqpub` 时一并生成 `bundle.pqsig`），使已安装助手无需提权即可校验自更新（[run-modes.md](run-modes.md#更新)）。移除签名文件会阻止助手安装。
- **桌面应用自更新**：通过 `MYGO_UPDATER_PRIVATE_KEY` 进行 Ed25519 签名，覆盖包含 `kyokai-core` 在内的整个应用归档，在发布暂存阶段（`.github/scripts/packages.py`）与客户端安装前均按 `mygo.json` → `updates.publicKey` 校验。
- **macOS 代码签名**：发布构建使用 Apple Development 证书对 `Kyokai.app`、嵌套二进制、`Kyokai Helper.app` 与 `.dmg` 签名（启用 hardened runtime 与安全时间戳；`packaging/macos/app.entitlements` 与 `engine.entitlements` 声明库校验豁免、麦克风及 NanoKVM USB 相机权限）。稳定 Team ID 让屏幕录制、辅助功能与钥匙串授权跨更新保留，并使助手通过 `codesign --verify --deep --strict` 无弹窗自更新。由于未经 Apple 公证，浏览器下载后需清除一次 `com.apple.quarantine`。未配置证书时退回临时签名。
- **Windows 代码签名**：可执行文件与 NSIS 安装程序目前未做代码签名，首次运行可能出现 Windows SmartScreen 提示。
- **Android APK 签名**：发布 APK 使用发布密钥库（`KYOKAI_ANDROID_KEYSTORE*`）签名，并通过 `zipalign -c -P 16 4` 与 `apksigner` 校验（正式标签发布严格拒绝 `CN=Android Debug` 调试证书）。

## 许可证文件

Kyokai 采用 **AGPL-3.0-only**。每个分发包均附带 `licenses/LICENSE`、`licenses/THIRD_PARTY_NOTICES.md`（可在**设置 › 关于与更新**旁查看并附源码链接）、`licenses/RUST_LICENSES.txt`（由 `core/about.toml` 与 `core/about.hbs` 自动生成）、`licenses/GPL-3.0.txt`（随 LGPL-3.0 EasyTier 与 GPL-3.0-or-later Open Screen Sharing 附带），以及来自 `third_party/licenses/` 的静态库许可文本（`libvpx-LICENSE.txt`、`libvpx-PATENTS.txt`、`libaom-LICENSE.txt`、`libaom-PATENTS.txt`、`opus-LICENSE.txt`、`open-screen-sharing-LICENSE.txt`）。`mygo build` 亦会将 `libghostty-vt`（MIT）打包至资源目录。

## 厂商标志

设备头像使用的厂商标志（[gui.md](gui.md#结构)）为编译期嵌入的单色 SVG（`internal/gui/assets/logos/`，绝不在线拉取），包含 19 个 [Simple Icons](https://simpleicons.org/) 文件（CC0 1.0）与 1 个 Wikimedia Commons 公有领域文件，来源与权利人均登记在 `internal/gui/assets/logos/SOURCES.md`。

新增厂商标志的步骤：
1. 准备仅含路径的单色 CC0 或公有领域 SVG，保存为 `internal/gui/assets/logos/<slug>.svg`。
2. 在 `internal/gui/assets/logos/SOURCES.md` 登记文件名、品牌、来源 URL、许可证与商标权利人。
3. 在 `internal/gui/vendorlogo.go` 的 `vendorKeywords` 中添加整词匹配关键词，并在 `TestDeviceLogoName` 补充用例（`TestVendorLogosParse` 自动校验所有 SVG 解析与映射完整性）。
