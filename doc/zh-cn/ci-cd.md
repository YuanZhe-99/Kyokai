# CI/CD

GitHub Actions 工作流位于 `.github/workflows/`，运行于 `github` 远端。

## 工作流一览

| 工作流 | 触发条件 | 职责 |
|---|---|---|
| `ci.yml` → `changes` | 推送至 `main`、PR、手动 | 识别变更范围（`code`、`rust`、`android`）；纯文档变更仅运行静态检查而不触发原生编译或打包。 |
| `ci.yml` → `checks` | 推送至 `main`、PR、手动 | 运行 `gofmt`、跨系统 `go vet`（Windows、macOS、Linux）、`mygo i18n check`、`checkdocs`、`cargo fmt`、`cargo deny`、三平台 `govulncheck`、`gitleaks` 以及信息性 `tools/deps check`。 |
| `ci.yml` → `rust` | `rust` 变更时 | 在 `windows-11-arm`、`macos-latest` 与 `ubuntu-24.04` 上运行 `cargo clippy --all-targets -- -D warnings` 与 `cargo test --workspace`。 |
| `ci.yml` → `test` | `code` 变更时 | 在六台桌面运行器（`windows-11-arm`、`windows-latest`、`macos-latest`、`macos-15-intel`、`ubuntu-24.04`、`ubuntu-24.04-arm`）上结合[经校验核心](#桌面核心复用)运行 Go 测试（Linux x64 启用 `-race`），主要运行器额外执行 `mygo vet` 与 `scripts/smoke.sh user`，并在 `main`/手动触发时上传未签名包。 |
| `ci.yml` → `android` | `android` 变更时 | 使用 NDK clang 构建 16 KB 对齐的 `libkyokai_core.so`，运行 `mygo build -platform android/arm64`（Temurin 17、Gradle 缓存与瞬断重试；仅 `main` 可用发布密钥库，其余使用 `-debug`），以 `zipalign -c -P 16 4` 校验对齐并上传 `Kyokai-<version>-android-arm64.apk`。 |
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
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`、`mygo build` | 不生成签名桌面应用内更新归档与更新清单 |
| `KYOKAI_SIGNING_KEY` | `release.yml`（Windows、Linux）、`scripts/build.sh` | 特权助手组件包未签名，已安装助手更新需管理员授权弹窗 |
| `KYOKAI_MACOS_CERT_P12`、`KYOKAI_MACOS_CERT_PASSWORD` | `release.yml`（macOS：base64 `.p12` Apple Development 证书与密码） | macOS 产物退回临时（ad-hoc）签名，隐私授权与钥匙串无法跨更新保留 |
| `KYOKAI_ANDROID_KEYSTORE`、`KYOKAI_ANDROID_KEYSTORE_PASSWORD`、`KYOKAI_ANDROID_KEY_ALIAS`、`KYOKAI_ANDROID_KEY_PASSWORD` | `ci.yml`、`release.yml`（Android：base64 `.jks` 发布密钥库） | Android APK 以调试密钥签名，无法在已有发布版上覆盖升级 |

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
