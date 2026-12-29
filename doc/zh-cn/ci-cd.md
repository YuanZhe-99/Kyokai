# CI/CD

GitHub Actions 工作流位于 `.github/workflows/`（配套脚本与交付契约单测位于 `.github/scripts/`），在 `github` 远端以 `GOWORK=off` 运行，所有第三方 Action 均锁定至不可变提交 SHA。

## 工作流一览

| 工作流 / 任务 | 触发条件 | 职责 |
|---|---|---|
| `ci.yml` → `changes` | 推送至 `main`、PR、手动 | 识别变更范围（`code`、`rust`、`android`），选择目标运行器（`.github/scripts/ci.py`），运行交付契约单元测试（`python3 -B -m unittest discover -s .github/scripts -p 'test_*.py'`），并使用经 SHA-256 校验的 `actionlint` `1.7.12` 检查全部工作流语法。常规纯文档改动跳过原生编译任务；基准不明、改动 `version-history.md` 或手动触发时执行完整矩阵。 |
| `ci.yml` → `check` | 推送至 `main`、PR、手动 | 运行 `go mod tidy -diff`、`go mod verify`、`gofmt`、跨系统 `go vet`（Windows、macOS、Linux）、`mygo i18n check`、`checkdocs`、面向已解析 `MyGo-Network` 模块的 `./tools/check-androidbridge.ps1`、`cargo fmt`、`cargo deny`、三平台 `govulncheck`、`gitleaks` 及信息性 `tools/deps check`。 |
| `ci.yml` → `rust` | `rust` 变更时 | 在 `windows-11-arm`、`macos-latest` 与 `ubuntu-24.04` 上通过 `scripts/core-cargo.sh` 运行 `cargo clippy --locked --workspace --all-targets -- -D warnings` 与 `cargo test --locked --workspace`。 |
| `ci.yml` → `test` | `code` 变更时 | 在六台桌面运行器（`windows-11-arm`、`windows-latest`、`macos-latest`、`macos-15-intel`、`ubuntu-24.04`、`ubuntu-24.04-arm`）上结合[桌面核心复用](#桌面核心复用)运行 Go 测试（常规与 `CGO_ENABLED=0`），Linux x64 启用 `-race`，主要运行器额外执行 `mygo vet` 与 `scripts/smoke.sh user`，并在 `main` 或手动触发时构建上传未签名桌面安装包。 |
| `ci.yml` → `android` | `android` 变更时 | 生成开源许可文件，使用 NDK clang 构建 16 KB 对齐的 `libkyokai_core.so`，运行 `CGO_ENABLED=1 GOOS=android GOARCH=arm64 go vet ./...` 与 `mygo build -platform android/arm64 -debug .`（Temurin 17、Gradle 缓存与瞬断重试），以 `zipalign -c -P 16 4` 校验对齐并上传 `Kyokai-<version>-android-arm64.apk`。 |
| `ci.yml` → `result` | 所有 CI 任务结束后始终运行 | 按 `changes` 分类核验所有必需任务均以 `success` 完成；当 `code`、`rust` 与 `android` 全部执行且通过时记录 `Full verification passed.`。 |
| `release.yml` | 标签推送 `v*`、手动、交付脚本 PR | 执行发布预检，独立编译发布级核心与全平台安装包（Windows x64/ARM64、macOS `arm64`/`amd64`、Linux x64/ARM64、Android `arm64-v8a`）；手动或 PR 运行时生成不公开的 `release-preview`，推送附注标签 `vX.Y.Z` 时执行签名、验签、暂存与非破坏性正式发布。 |
| `macos-under-linux.yml` | 手动（`hosted-arm64`、`hosted-x64`、`configured`），或 `MYGO_MACOS_UNDER_LINUX=shadow` 时推送至 `main` | Linux 辅助 Darwin 校验：以无 SDK 的 `CGO_ENABLED=0` 交叉编译 Darwin `arm64` 与 `amd64` Go 二进制（`./cmd/kyokai`），使用最新稳定版 `owngoal` 核验 Mach-O 架构头，并在显式授权的隔离一次性 Linux ARM64 实验运行器上按需执行客体烟测。 |
| `upstream.yml` | 每周定时、手动 | 运行 `go run ./tools/deps check -strict`，当 MyGo、EasyTier、RustDesk、`vcpkg`、`smoltcp` 或 Rust 有新版本时自动创建去重 Issue。 |
| `dependabot.yml` | 每周定时 | 自动维护 GitHub Actions、Go 模块（排除 MyGo）与 Cargo 依赖（排除 `windows` ≥ 0.63）。 |

## 桌面核心复用

桌面端 `rust`、`test` 与 `release` 任务共用 `.github/actions/codecs` 与 `scripts/protoc.sh`。编解码 Action 按运行器操作系统、架构、目标列表、`core/vcpkg*.json` 与自定义 triplet 缓存 `core/vcpkg_installed`；未命中时引导锁定提交的 `vcpkg`、恢复二进制缓存并执行 `scripts/codecs.sh`。仅 `main` 分支写入编解码安装树缓存，且在 `main` 推送时，`macos-latest` 测试任务会一次性准备 `darwin/arm64` 与 `darwin/amd64` 两套编解码缓存供后续发布任务直接复用。

`core/kyokai-core` 作为工作区内部库固定使用 Cargo 版本 `0.0.0`，由 Go 宿主在启动时传入产品版本号，并在加载前严格核验 `kyokai_abi_version()`（`11`）。在非发布桌面 `test` 任务中，`tools/corecache` 严格按精确构建键（覆盖目标三元组、Rust 与平台工具链、编译参数、运行器镜像、核心源码与补丁、`core/Cargo.lock`、上游锁定文件、构建脚本、静态编解码库与 `protoc`）恢复未签名原生核心库。仅 `main` 成功运行可发布该缓存；缺少缓存、键不匹配或 SHA-256 校验不通过均自动回退完整编译。测试任务将 `CORE_RELEASE` 指向 `build/test-core/<target>` 并通过 `CORE_PREBUILT=1` 打包开发产物（关闭 LTO、启用 16 个 codegen 单元加速 CI）。`release.yml` 始终绕过 `tools/corecache`，按 `core/Cargo.toml` 的发布配置独立全新编译。

macOS CI 运行器在任务期间创建并解锁独立临时默认钥匙串（在 `always()` 清理步骤中恢复原钥匙串配置）；Ubuntu `smoke.sh` 运行于带已解锁测试 `gnome-keyring` 的私有 `dbus-run-session` 中。Windows 通过 `scripts/core-cargo.sh` 使用锁定的 `easytier-proto` 源码与外部 `protoc`（`37.1`）编译而不调用上游构建期下载器；每次升级 EasyTier 时均须复核该脚本并比对生成的 Rust 与描述符输出。

## 运行器选择与 Linux 辅助 Darwin 校验

### 运行器路由策略

所有工作流默认使用 GitHub 托管运行器；拉取请求始终留在托管运行器上执行，确保外部未受信任代码不会触及自建节点。对于 `main` 推送与标签发布，可通过仓库变量（`MYGO_MACOS_ARM64_RUNNER`、`MYGO_MACOS_X64_RUNNER`、`MYGO_LINUX_ARM64_RUNNER`，以及专用签名 Mac 的 `MYGO_MACOS_RELEASE_RUNNER`）选择 `github` 或 `self-hosted`。配置只读 `MYGO_RUNNER_READ_TOKEN` 后，`.github/scripts/ci.py` 会在派发前查询在线空闲自建运行器：默认 `MYGO_RUNNER_FALLBACK=github` 在无可用自建节点时自动回退至同平台托管运行器，设为 `stop` 则直接报错中止。任务派发后由 GitHub 队列接管；若机器在排队期间离线，需取消并重跑任务。

自建运行器必须为仅面向受信任工作流开放的隔离一次性环境，并在注册前完成访问控制配置（单靠标签不构成安全隔离）。标准单角色标签组合包含 `self-hosted`、系统、架构以及单一职责标签：测试节点使用 `mygo-native`，专用签名节点使用 `mygo-release`，隔离 Linux ARM64 实验节点使用 `mygo-apple-lab`。

### 原生 macOS 构建与 Linux 辅助 Darwin 校验的边界

- **原生 macOS 运行器（`ci.yml` 与 `release.yml`）**：提供完整 Apple SDK、Objective-C / ScreenCaptureKit / VideoToolbox / Keychain / `launchd` 系统框架、真实 macOS 环境下的 Rust 与 Go 测试（含 `scripts/smoke.sh user`）、Apple Development 代码签名、严格的 `hdiutil` + `codesign` 校验以及 `.app` / `.dmg` 正式打包。Linux 辅助校验绝不替代原生 macOS 测试或发布签名门禁。
- **Linux 辅助 Darwin 校验（`macos-under-linux.yml`）**：
  - **无 SDK 托管检查**：在 `main` 上手动触发 `macos-under-linux.yml` 并选择 `hosted-arm64` 或 `hosted-x64` 时，即便未开启常驻实验，也会直接在 GitHub 托管的 Ubuntu 运行器上以 `CGO_ENABLED=0` 交叉编译 `GOOS=darwin`（`arm64` 与 `amd64`）全量 Go 包并链接 `./cmd/kyokai`，随后通过 [`owngoal-dev/xcodebuild-linux-action-arm64`](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/releases) 核验 Mach-O 结构与目标架构。`.github/scripts/owngoal.py` 查询 GitHub 已发布版本并**自动解析已发布的最高 `vX.Y.Z` 稳定正式版**（支持跨大版本升级，自动排除草稿、预发布/预览版与工具链标签），在任务摘要（`$GITHUB_STEP_SUMMARY`）中记录实际解析的标签与提交 SHA，并在 `always()` 清理阶段移除临时检出与产物。该路径不使用 Apple SDK、不涉及 Rust/CGO 原生框架、不启动客体系统、不接触签名密钥，也不上传任何发布产物。
  - **可选授权 Apple 实验客体**：`configured` 路径遵循 `MYGO_MACOS_UNDER_LINUX`（默认 `off` 关闭，`manual` 允许手动触发，`shadow` 随 `main` 推送并行运行）。仅当另行获得授权的独立一次性 Linux ARM64（`aarch64`）自建运行器显式设置 `MYGO_APPLE_LAB_APPROVED=true` 时才允许启动客体：默认 `adapter` 驱动调用 `/opt/mygo-lab/bin/macos-under-linux --source --output --commit`；设为 `MYGO_APPLE_LAB_DRIVER=idroid` 时，`.github/scripts/idroid-smoke.sh` 按检出阶段记录的 SHA-256 校验 `owngoal` 启动器，独占锁定预置的 `/opt/mygo-lab/guest/root` 与 `/opt/mygo-lab/guest/build-ikernel/ikernel`，并要求交叉编译的 `./internal/version` Darwin ARM64 测试二进制（`TestOlder`）在客体内实际运行通过。运维方在部署前须核实适用的 Apple 授权并在单次任务结束后销毁运行器；原生 macOS 检查与发布签名始终保持独立。

## 发布核验、产物暂存与密钥配置

- **发布预检与 `main` 完整 CI 认证**：仅推送至 `main` 的附注语义化版本标签（`vX.Y.Z`）可触发正式发布。发布时须先将提交推送至 `origin` 与 `github` 并等待 `main` 完整推送 `CI` 通过：`.github/scripts/release.py preflight` 严格核验 `vX.Y.Z` 与 `internal/version/version.go`、`mygo.json`（`version` 与 `android.versionCode = major*10000 + minor*100 + patch`）及 `doc/{en-us,zh-cn}/version-history.md` 中非空版本章节一致，确认标签为指向 `main` 历史的附注标签，且同一提交 SHA 已通过包含 `Full verification` 的 `main` 推送 `ci.yml`（PR 或纯文档 CI 无法通过发布认证）。
- **预览与非破坏性发布**：手动触发 `release.yml` 或在修改交付脚本的 PR 中运行时，工作流在不注入生产签名密钥的前提下构建全平台产物，并将双语发布页渲染为 `release-preview` 构件供审阅而不公开版本。推送标签正式发布时，`.github/scripts/packages.py` 按 `.github/distribution.json` 将独立安装程序、`.dmg` 与便携 `.zip` 重命名为规范公开下载文件名（历史版本及应用内读取的 `update-<os>-<arch>.json` / `.tar.gz` / `.delta` 自动更新流文件名保持不变），调用 OpenSSL 按 `mygo.json` → `updates.publicKey` 逐项核验每个 `update-<os>-<arch>.json` 的目标平台、HTTPS 地址、精确字节数与 Ed25519 签名，生成 `SHA256SUMS.txt`，拒绝覆盖任何冲突草稿或已公开版本，并在发布后通过 GitHub Releases API 复核全部公开文件。

### 发布密钥配置

| Secret 名称 | 使用方 | 未配置时的影响 |
|---|---|---|
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`（桌面端打包任务）、`mygo build` | 缺少签名的桌面 `update-<os>-<arch>.json` 更新流会导致标签发布核验失败 |
| `KYOKAI_SIGNING_KEY` | `release.yml`（Windows、Linux）、`scripts/build.sh` | 特权助手组件包（`bundle.json`、`bundle.sig`）未签名，已安装助手更新时需管理员授权弹窗 |
| `KYOKAI_SIGNING_PQ_KEY` | `release.yml`（Windows、Linux）、`scripts/build.sh` | 可选特权助手 ML-DSA-65 私钥（`bundle.pqsig`）；内置 `internal/bundlesig/release.pqpub` 后须与 `KYOKAI_SIGNING_KEY` 一并提供 |
| `KYOKAI_MACOS_CERT_P12`、`KYOKAI_MACOS_CERT_PASSWORD` | `release.yml`（macOS：base64 `.p12` Apple Development 证书与密码） | macOS 产物退回临时（ad-hoc）签名（发布页如实标注），TCC 隐私授权与钥匙串无法跨更新保留 |
| `KYOKAI_ANDROID_KEYSTORE`、`KYOKAI_ANDROID_KEYSTORE_PASSWORD`、`KYOKAI_ANDROID_KEY_ALIAS`、`KYOKAI_ANDROID_KEY_PASSWORD` | `release.yml`（Android：base64 `.jks` 发布密钥库） | 标签正式发布失败（`apksigner` 拒绝调试证书）；CI 与预览构建使用调试签名 |
| `MYGO_RUNNER_READ_TOKEN` | `ci.yml`、`release.yml`、`macos-under-linux.yml` | 可选只读令牌，用于派发前查询仓库自建运行器在线空闲状态 |

所有私钥仅存于 GitHub Secrets 与离线备份中，绝不进入仓库。执行 `go tool mygo keygen` 时务必指定 `-o <新目录>`，避免覆盖本机多项目共用的默认目录。特权助手签名密钥（`go run ./tools/sign keygen`）对应 `internal/bundlesig/release.pub`（及可选 `release.pqpub`）。

## 上游依赖同步流程

每次变更前先执行 `go run ./tools/deps check`。若有上游更新：

1. **MyGo 与共享 `MyGo-*` 模块**：升级 `MyGo` 时执行 `go run ./tools/deps update`，先预览再运行 `go tool mygo migrate-ui -write .`，并人工复核响应式信号绑定与列表身份；升级 `MyGo-UI`、`MyGo-Helper` 或 `MyGo-Network` 时以 `GOWORK=off go get github.com/YuanZhe-99/<Module>@vX.Y.Z` 与 `go mod tidy` 更新 `go.mod`（`MyGo-Network` Android 桥接模板变更时同步执行 `./tools/check-androidbridge.ps1 -NetworkRoot <module-dir> -Write`）。
2. **EasyTier**：同步更新 `third_party/upstream.json`（标签与提交）及 `core/kyokai-core/Cargo.toml` 中的两处 Cargo 锁定；检查 `thunk-noop` 特性与 `scripts/core-cargo.sh` 生成文件；清理 `core/deny.toml` 中不再需要的忽略项；通过标准服务器验证双引擎实连。
3. **RustDesk**：逐一审查所有引入文件的上游 diff 后再推进锁定版本。
4. **vcpkg（`libvpx`、`libaom`、`Opus`）**：同步更新 `third_party/upstream.json` 与 `core/vcpkg-configuration.json`，运行 `scripts/codecs.sh`，按 [development.md](development.md) 重新生成 `rustdesk-codec` 绑定，核对 `third_party/licenses/` 许可文本，并运行 `cargo test --manifest-path core/Cargo.toml -p kyokai-core soft`。
5. **smoltcp**：将新版本 `.crate` 解包至 `core/third_party/smoltcp`，按 `KYOKAI.md` 重新应用 Kyokai 改动，同时跑通 `kyokai-core` 的 `smoltcp` 测试与该 crate 自身测试套件。
6. **Rust**：更新 `rust-toolchain.toml` 与工作流工具链版本。
7. **验证与记录**：运行完整验证门禁，更新 `doc/*/README.md` 中的锁定版本表（通过 `checkdocs`），并在下次发布时于 [version-history.md](version-history.md) 记录全部已检查版本（含未变更项）。
