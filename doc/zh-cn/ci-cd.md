# CI/CD

GitHub Actions 工作流位于 `.github/workflows/`，运行于 `github` 远端。

## 工作流一览

| 工作流 | 触发条件 | 职责 |
|---|---|---|
| `ci.yml` → `changes` | 推送至 `main`、PR、手动 | 识别变更范围（`code`、`rust`、`android`）；纯文档变更仅运行静态检查而不触发原生编译或打包。 |
| `ci.yml` → `checks` | 推送至 `main`、PR、手动 | 运行 `gofmt`、跨系统 `go vet`（Windows、macOS、Linux）、`mygo i18n check`、`checkdocs`、`cargo fmt`、`cargo deny`、三平台 `govulncheck`、`gitleaks` 以及信息性 `tools/deps check`。 |
| `ci.yml` → `rust` | 完整检查，纯界面 PR 除外 | 在 `windows-11-arm`、`macos-latest` 与 `ubuntu-24.04` 上运行 `cargo clippy --all-targets -- -D warnings` 与 `cargo test --workspace`。 |
| `ci.yml` → `test` | `code` 变更时 | 在六台桌面运行器（`windows-11-arm`、`windows-latest`、`macos-latest`、`macos-15-intel`、`ubuntu-24.04`、`ubuntu-24.04-arm`）上结合[经校验核心](#桌面核心复用)运行 Go 测试（Linux x64 启用 `-race`），主要运行器额外执行 `mygo vet` 与 `scripts/smoke.sh user`，并在 `main`/手动触发时上传未签名包。 |
| `ci.yml` → `android` | `android` 变更时 | 使用 NDK clang 构建 16 KB 对齐的 `libkyokai_core.so`，运行 `mygo build -platform android/arm64`（Temurin 17、Gradle 缓存与瞬断重试；使用调试签名），以 `zipalign -c -P 16 4` 校验对齐并上传 `Kyokai-<version>-android-arm64.apk`。 |
| `release.yml` | 标签推送 `v*`、手动 | 核验标签与 `internal/version.Version` 一致后，构建、验证、签名并发布全部桌面安装包（Windows x64/ARM64 NSIS 安装程序与便携 `.zip`、macOS Apple 芯片与 Intel 经 `hdiutil` 和严格 `codesign` 校验的 `.dmg`、Linux x64/ARM64 `.deb` / `.tar.gz` + `install.sh` / `.AppImage`）、签名 Android ARM64 `.apk`、签名 MyGo 自动更新归档/差分/清单及 `SHA256SUMS.txt`。 |
| `upstream.yml` | 每周定时、手动 | 运行 `go run ./tools/deps check -strict`，在 MyGo、EasyTier、RustDesk、`vcpkg`、`smoltcp` 或 Rust 有新版本时自动提交 Issue。 |
| `dependabot.yml` | 每周定时 | 自动维护 GitHub Actions、Go 模块（排除 MyGo）与 Cargo 依赖（排除 `windows` ≥ 0.63）。 |

## 桌面核心复用

桌面 Rust 与测试任务共用 `.github/actions/codecs` 与 `scripts/protoc.sh`。编解码 Action 按运行器系统、架构、目标、清单与 triplet 缓存 `core/vcpkg_installed`；未命中时引导锁定 `vcpkg`、恢复二进制缓存并执行 `scripts/codecs.sh`。仅 `main` 写入编解码安装树缓存，供后续发布任务复用。

在非发布桌面测试任务中，`tools/corecache` 严格按构建键（覆盖目标三元组、Rust 与平台工具链、编译选项、运行器镜像、核心源码与补丁、Cargo 锁文件、上游锁定、构建脚本、编解码静态库及 `protoc`）恢复未签名原生核心库。仅 `main` 成功运行可发布该缓存；缺少条目、键不匹配或 SHA-256 异常均回退完整编译。签名构建与 `release.yml` 始终绕过此开发缓存，使用 `core/Cargo.toml` 的发布配置全新编译。

测试任务通过 `CORE_RELEASE` 指向 `build/test-core/<target>` 并以 `CORE_PREBUILT=1` 打包开发产物（关闭 LTO 并用 16 个 codegen 单元加速 CI）。macOS CI 使用临时已解锁钥匙串；Ubuntu `smoke.sh` 在私有会话总线与未加密测试密钥环中运行。Windows 通过 `scripts/core-cargo.sh` 使用锁定 `easytier-proto` 源码与外部 `protoc` 构建而不触发上游下载器；升级 EasyTier 时须同步复核该脚本并比对生成的 Rust/描述符文件。

## 发布密钥配置

| Secret 名称 | 使用方 | 未配置时的影响 |
|---|---|---|
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`、`mygo build` | 缺少签名更新包时无法发布正式版 |
| `KYOKAI_SIGNING_KEY` | `release.yml`（Windows、Linux）、`scripts/build.sh` | 特权助手组件包未签名，已安装助手更新需管理员授权弹窗 |
| `KYOKAI_MACOS_CERT_P12`、`KYOKAI_MACOS_CERT_PASSWORD` | `release.yml`（macOS：base64 `.p12` Apple Development 证书与密码） | macOS 产物退回临时（ad-hoc）签名，隐私授权与钥匙串无法跨更新保留 |
| `KYOKAI_ANDROID_KEYSTORE`、`KYOKAI_ANDROID_KEYSTORE_PASSWORD`、`KYOKAI_ANDROID_KEY_ALIAS`、`KYOKAI_ANDROID_KEY_PASSWORD` | `release.yml`（Android：base64 `.jks` 发布密钥库） | 标签发布失败，CI 只使用调试签名 |

所有私钥仅存于 GitHub Secrets 与离线备份中，绝不进入仓库。使用 `go tool mygo keygen` 时务必传 `-o <新目录>`，避免覆盖本机多项目共用的默认目录。特权助手签名密钥（`go run ./tools/sign keygen`）对应 `internal/bundlesig/release.pub`。工作流与 `.github/actions/` 中的全部 Action 均锁定至不可变提交 SHA。

## 上游依赖同步流程

每次变更前先执行 `go run ./tools/deps check`。若有上游更新：

1. **MyGo**：执行 `go run ./tools/deps update`，先预览再运行 `go tool mygo migrate-ui -write .`，并人工复核响应式信号绑定与列表身份。
2. **EasyTier**：同步更新 `third_party/upstream.json`（标签与提交）及 `core/kyokai-core/Cargo.toml` 中的两处 Cargo 锁定；检查 `thunk-noop` 特性与 `scripts/core-cargo.sh` 生成文件；清理 `core/deny.toml` 中不再需要的忽略项；通过标准服务器验证双引擎实连。
3. **RustDesk**：逐一审查所有引入文件的上游 diff 后再推进锁定版本。
4. **vcpkg（`libvpx`、`libaom`、`Opus`）**：同步更新 `third_party/upstream.json` 与 `core/vcpkg-configuration.json`，运行 `scripts/codecs.sh`，按 [development.md](development.md) 重新生成 `rustdesk-codec` 绑定，核对 `third_party/licenses/` 许可文本，并运行 `cargo test --manifest-path core/Cargo.toml -p kyokai-core soft`。
5. **smoltcp**：将新版本 `.crate` 解包至 `core/third_party/smoltcp`，按 `KYOKAI.md` 重新应用 Kyokai 改动，同时跑通 `kyokai-core` 的 `smoltcp` 测试与该 crate 自身测试套件。
6. **Rust**：更新 `rust-toolchain.toml` 与工作流工具链版本。
7. **验证与记录**：运行完整验证门禁，更新 `doc/*/README.md` 中的锁定版本表（通过 `checkdocs`），并在下次发布时于 [version-history.md](version-history.md) 记录全部已检查版本（含未变更项）。

## 持续集成与发布验证

`CI` 检查拉取请求、推送到 `main` 的提交和手动运行。`Result` 按变更分类检查各任务的结果。普通文档改动可跳过平台任务。基准不明、修改版本历史或手动检查时运行完整矩阵。`GOWORK=off` 隔离当前模块。CI 执行 `python3 -B -m unittest discover -s .github/scripts`，并使用经过摘要校验的 actionlint 检查工作流语法。

手动运行 `Release` 可预览发布结果，无需正式签名密钥，也不会公开版本。修改交付脚本的拉取请求同样会生成预览。仅推送附注标签 `vX.Y.Z` 才能发布。先推送提交，等待 `main` 的完整 CI 通过，再推送标签。预检核对同一提交、版本号和两种语言的版本历史。发布时检查远端草稿和公开后的文件，不覆盖有冲突的草稿或已公开版本。可在 `release-preview` 产物中查看双语页面。

`.github/distribution.json` 定义平台目标和手动下载文件名。分发阶段仅调整独立安装程序、磁盘映像与便携 ZIP 的公开名称。历史版本仍沿用原名。应用继续读取原有的 `update-<os>-<arch>.json` 清单。每个签名更新包均须通过目标、地址、字节数和签名检查。发布页包含平台下载表、签名状态、校验清单及对应标签的源码链接。

在 `main` 上，Apple Silicon 测试任务为发布缓存准备两套目标编解码库。Rust 核心是工作区内部库，Cargo 版本固定为 `0.0.0`。宿主启动时传入产品版本，并在使用核心前检查独立的 ABI 版本。正式发布仍独立编译核心。

### 运行器选择

默认使用 GitHub 托管运行器。`MYGO_MACOS_ARM64_RUNNER`、`MYGO_MACOS_X64_RUNNER` 和 `MYGO_LINUX_ARM64_RUNNER` 可为已有目标选择 `github` 或 `self-hosted`。有签名需求时，`MYGO_MACOS_RELEASE_RUNNER` 单独选择发布用 Mac。自建机清单查询需要只读的 `MYGO_RUNNER_READ_TOKEN`。派发前若找不到符合条件的空闲主机，默认的 `MYGO_RUNNER_FALLBACK=github` 会选择同平台托管机。设为 `stop` 则停止。任务派发后由 GitHub 排队，主机中途离线时需要取消并重跑。

自建机应使用隔离的一次性环境，仅对受信任的工作流开放。在系统、架构及 `self-hosted` 标签外，测试机使用 `mygo-native`，签名机使用 `mygo-release`，独立的 Linux ARM64 实验任务使用 `mygo-apple-lab`。仅靠标签无法限制访问。注册前需配置访问控制，来自外部的拉取请求继续使用托管环境。

在 `main` 手动运行 **macOS under Linux** 时，选择 `hosted-arm64` 或 `hosted-x64` 即可在 GitHub 托管机器上检查一次，无需开启常驻实验。工作流使用 `CGO_ENABLED=0` 交叉编译 Darwin ARM64 / x86_64，链接 `./cmd/kyokai`，再用固定版本的 [owngoal 验证器](https://github.com/owngoal-dev/xcodebuild-linux-action-arm64/tree/v1.3.0/actions/verify) 核对 Mach-O 架构。编译用时见任务摘要，环境准备和验证用时见对应步骤。该路径不使用 Apple SDK、客体系统或签名密钥，也不上传发布文件。

`configured` 遵循 `MYGO_MACOS_UNDER_LINUX`。默认 `off` 关闭这条路径，`manual` 允许手动运行，`shadow` 还会随 `main` 推送并行运行。只有另行授权的独立一次性 Linux ARM64 运行器设置 `MYGO_APPLE_LAB_APPROVED=true` 后才可启动客体。默认的 `adapter` 驱动向 `/opt/mygo-lab/bin/macos-under-linux` 传入 `--source`、`--output` 和 `--commit`。使用 `MYGO_APPLE_LAB_DRIVER=idroid` 时，将 v1.3.0 启动脚本置于 `/opt/mygo-lab/bin/run-xcodebuild-linux.sh`，并预置隔离的 `/opt/mygo-lab/guest/root` 和配套的 `/opt/mygo-lab/guest/build-ikernel/ikernel`。脚本校验启动文件摘要，独占客体，并要求 `TestOlder` 实际通过。部署前须核实适用的 Apple 授权，任务结束后销毁运行器。原生 macOS 检查和发布签名保持独立。
