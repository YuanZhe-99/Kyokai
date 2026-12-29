# 开发指南

Kyokai 可在 **Windows**、**macOS** 与 **Linux** 开发机上原生编译与测试，并支持交叉构建 **Android（`arm64-v8a`）**。

## 环境要求

- **Go 1.27.5+**（`go.mod`；MyGo 声明为 Go tool 依赖，通过 `go tool mygo …` 自动调用）。
- **Rust 1.101.0** 及 `rustfmt`、`clippy`（`rust-toolchain.toml`，`rustup` 首次运行时自动安装）。
- **`cargo-deny`**（`cargo install cargo-deny --locked`）用于依赖许可证与安全公告检查；**`cargo-about`**（`cargo install cargo-about --locked --features cli`）用于在打包时生成 `RUST_LICENSES.txt`。
- **`protoc`（`37.1`）**：`scripts/protoc.sh` 会将锁定的 `protoc` 下载至 `build/tools` 并校验 SHA-256（Windows 缺少 `unzip` 时自动使用 PowerShell `Expand-Archive`）。`scripts/build.sh` 与 `scripts/smoke.sh` 会自动调用它；手动执行 `cargo` 前请先运行 `export PROTOC=$(scripts/protoc.sh)`，防止 EasyTier 构建脚本下载未校验版本。
- **原生静态编解码库（`libvpx` 1.16.0、`libaom` 3.15.2、`Opus` 1.6.1）**：每个目标平台首次编译前（及 `vcpkg` 基线更新后）运行一次 `scripts/codecs.sh`，以 `vcpkg` 清单模式（`core/vcpkg.json`、`core/vcpkg-configuration.json`、`core/vcpkg-triplets`）构建到 `core/vcpkg_installed/<triplet>`（可用 `KYOKAI_CODECS_DIR` 覆盖）。优先使用 `VCPKG_ROOT`、Windows Visual Studio 内置 `vcpkg` 或 `PATH` 中的 `vcpkg`。
- **Android 桥接模板核验（`tools/check-androidbridge.ps1`）**：通过 PowerShell（`pwsh`）将 `internal/androidhost` 下的 `MyGoBridgeClient.kt`、`MyGoCertAllowlist.kt`、`MyGoIdentityProvider.kt` 与 `MyGoNetworkSnapshot.kt` 与当前解析到的 `MyGo-Network` 模块 `androidbridge/android` 模板逐字节比对（同时校验签名证书 SHA-256 指纹集合、统一换行符并替换为 `package com.yuanzhe.kyokai`；传入 `-Write` 可重新生成这四个模板文件，而宿主生命周期代码独立保留在 `Androidhost.kt` 与 `BridgePackages.kt` 中）。
- **各平台依赖**：
  - **Windows**（x64、ARM64）：Visual Studio 2026（或 Build Tools）及目标架构 C++ 工具链、Windows SDK 与 “C++ Clang Compiler for Windows”（`ring` 在 ARM64 上需要 Clang，须将 `VC\Tools\Llvm\ARM64\bin` 加入 `PATH`）；Git for Windows 提供 `bash` 与 OpenSSL。
  - **macOS**（Apple 芯片、Intel）：Xcode 命令行工具、`pkgconf`（`brew install pkgconf`）及 `nasm`（构建 x64 切片需 `brew install nasm`）。
  - **Linux**（x64、ARM64）：`build-essential`、`cmake`、`ninja-build`、`pkg-config`、`nasm`、`curl`、`zip`、`unzip`、`libpipewire-0.3-dev`、`libva-dev`、`libgbm-dev`、`libclang-dev`，以及用于持久化的 Secret Service（GNOME Keyring 或 KWallet）。从 `third_party/upstream.json` 锁定提交克隆 `vcpkg` 至 `build/tools/vcpkg`，运行 `bootstrap-vcpkg.sh -disableMetrics` 并设置 `VCPKG_ROOT`。
  - **Android**（`arm64-v8a`）：JDK 17、Android SDK（platform 36、build-tools）与 Android NDK（`scripts/build-android-core.sh` 自动添加 `aarch64-linux-android`）。

### 重新生成 `libvpx` / `libaom` 绑定

预生成的 Rust 绑定存放在 `core/third_party/rustdesk-codec/generated`，常规构建无需 `bindgen` 或 `libclang`。更新 `vcpkg` 基线后，使用 `bindgen-cli`（`cargo install bindgen-cli --locked`）重新生成：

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

## 验证命令

日常修改 Go 或界面代码时，请保持构建与测试缓存温热，先从最小受影响包开始验证（例如 `GOWORK=off go test -p 1 ./internal/ctl`），仅在明确需要无缓存重跑时才加 `-count=1`，未修改 `core/` 时可将跨平台 Rust 编译交由 CI 执行。完整验证门禁请在仓库根目录运行（确保读取根目录的 `rust-toolchain.toml` 与 `.cargo/config.toml`）：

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

`go.mod` 通过 `ignore` 忽略 `build/`、`core/target/` 与 `core/vcpkg_installed/`，防止并发 Cargo 或 `vcpkg` 构建干扰 `go test ./...` 与 `go mod tidy`。修改协程并发同步逻辑后，请在 Linux、macOS、Windows x64 或 WSL 下运行 `go test -race ./...`（Go 竞态检测器不支持 Windows ARM64）。

## 本地开发循环

- **核心库构建辅助脚本**：`bash scripts/core-cargo.sh` 负责调用 Cargo 构建 `kyokai-core`（在 Windows 上复用锁定 `easytier-proto` 源码与外部 `protoc`，不修改 `core/Cargo.lock`）。未签名桌面开发构建可通过 `build/core-cache`（`tools/corecache`）复用经摘要核验的核心库；删除该目录即可强制重新编译，`CORE_PREBUILT=1` 仅用于发布 CI 等受信任的预置库。
- **隔离开发实例**：设置 `KYOKAI_PROFILE=<name>` 可与正式安装的 Kyokai 并行运行，拥有独立单实例锁、套接字与状态目录（`Kyokai-<profile>`）；`KYOKAI_SVC` 与 `KYOKAI_SOCKET` 可分别覆盖引擎二进制与套接字路径。在 macOS 或 Linux Secret Service 上启动真实核心的测试会创建临时项（`master-key.test-…`、`master-key.smoke-…`）并在结束时自动清理。
- **macOS 本地签名与启动**：向 `scripts/build.sh` 传入 `MYGO_SIGN=<证书 SHA-1>` 以跨重建保持 TCC 隐私授权，并通过 `open` 启动 `.app`（而非从终端直接运行）以便系统将引擎归属于 `Kyokai.app`。
- **无头 Linux 采集测试**：X11 可使用 `Xvfb :99` 配合 `DISPLAY=:99`（在容器/WSL 中需确保 `/tmp/.X11-unix` 可写）；Wayland 可在 `dbus-run-session` 下使用无头 `sway`（`WLR_BACKENDS=headless` + GL 渲染器）配合 `xdg-desktop-portal-wlr`（`chooser_type=none`）测试 ScreenCast。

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

### 跨版本升级、弱网与传输基准测试

- **存储跨版本兼容测试（Windows）**：`TestCoreUpgrade` 在两份受信任的 ABI 11 核心库间验证 DPAPI 存储兼容、网络偏好修改、旧版回读与身份备份恢复：

```bash
bash scripts/core-cargo.sh build --locked --manifest-path core/Cargo.toml -p kyokai-core
KYOKAI_PREVIOUS_CORE="$previous" KYOKAI_CORE_LIB="$current" go test -count=1 -run '^TestCoreUpgrade$' ./internal/engine
```

- **本地弱网仿真代理（`tools/netdelay`）**：面向允许 `127.0.0.1/32` 的开发主机注入延迟、限速、抖动、周期卡顿（`-stall`）与单次断网黑洞（`-cut AFTER/FOR`）：

```bash
go run ./tools/netdelay -listen 127.0.0.1:47400 -to 127.0.0.1:47310 -rtt 230ms -rate 3mbit -jitter 20ms -stall 45s/3s
KYOKAI_PROFILE=ctl KYOKAI_PASSWORD=… kyokai connect --device e4a91c087b3d2f10 --address 127.0.0.1:47400
KYOKAI_PROFILE=ctl kyokai watch --id 1 --seconds 600 --keys shift --keys-every 300ms
```

- **按需运行的 Rust 故障切换与传输基准套件**（注意：同机两个 EasyTier 节点必须拨号宿主局域网 IP 而非 `127.0.0.1`）：

```bash
# Multi-node EasyTier failover & view-only desktop recovery
cargo test --manifest-path core/Cargo.toml -p kyokai-core desktop_recovery_after_direct_cut -- --ignored --nocapture

# Impaired UDP relay transport comparison (smoltcp TCP+TLP vs QUIC-BBR vs KCP-Turbo, with/without FEC)
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core linkbench -- --ignored --nocapture
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core transportbench -- --ignored --nocapture

# Full session stack benchmark over simulated links (STREAMBENCH_SECONDS adjusts duration)
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core streambench -- --ignored --nocapture
```

`cargo test --manifest-path core/Cargo.toml -p kyokai-core real_screen -- --ignored` 可在图形桌面上测试真实屏幕采集与只读输入钩子，不注入任何输入事件。

## 可行性验证（Spikes）

`spikes/` 存放独立的可行性验证程序，各自拥有独立的 `go.mod` 或 Cargo 清单，不进入主产品构建与测试门禁。经验证成熟的方案合入正式代码包与 crate，上游结论沉淀在 [upstream.md](upstream.md)。

## 测试原则

- 优先编写表驱动测试，守护产品契约、安全边界、协议/API 解析与状态机逻辑；每次缺陷修复均附回归测试。
- 不编写针对界面具体措辞或私有内部细节的脆弱测试（多语言目录由 `go tool mygo i18n check` 统一校验）。
- 保持默认离线单元测试（`go test ./...`）在 1 分钟内完成，确保测试自建临时目录在所有成功与错误分支均被清理；依赖实时网络、官方 EasyTier 内核或真实屏幕采集的测试通过环境变量或 `#[ignore]` 门控。
