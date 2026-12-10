# CI/CD

工作流位于 `.github/workflows`，在 GitHub 上运行。私有远端没有 runner，推送到那里只由本地检查把关。

| 工作流 | 触发 | 作用 |
|---|---|---|
| `ci.yml` → changes | 推送到 `main`、拉取请求、手动 | 自推送的上一个提交或拉取请求的基准以来，`doc/`、Markdown 文件、`dependabot.yml` 与非 CI 工作流以外是否有改动（`code`），并分别判断是否涉及 Rust/sidecar（`rust`）或会影响 Android 的文件（`android`）（手动运行时总是全部视为有）；只改文档或配置时运行检查，但不运行构建作业 |
| `ci.yml` → checks | 推送到 `main`、拉取请求、手动 | gofmt、Windows、macOS 与 Linux 的 `go vet`、界面目录、文档镜像、`cargo fmt`、`cargo deny`、Go 安全公告（govulncheck，针对 Windows、macOS 与 Linux：只报代码实际调用到的）、机密扫描（gitleaks）、上游版本（仅提示） |
| `ci.yml` → rust | 同上，当 `rust` 有改动时 | `windows-11-arm`、`macos-latest` 与 `ubuntu-24.04`（带 `libpipewire-0.3-dev`、`libva-dev`、`libgbm-dev`、`libclang-dev` 与 NASM）：clippy 与 Rust 测试，与测试任务并行，而不是排在它们前面 |
| `ci.yml` → test | 同上，当 `code` 有改动时 | `windows-11-arm` 与 `macos-latest`：使用真实核心的 Go 测试（ABI 冒烟测试）、`mygo vet`、`scripts/smoke.sh user`，在 `main`/手动运行时上传未签名安装包作为产物（拉取请求跳过打包）；`windows-latest` 与 `macos-15-intel`：构建核心与 Go 测试，`windows-latest` 在 `main`/手动运行时还会上传未签名的 x64 安装包（安装在远程测试虚拟机上）。所有任务（包括 rust 任务）都使用固定版本的 `protoc`（`scripts/protoc.sh`），并通过 `.github/actions/codecs` 取得 libvpx 与 libaom：按运行器的系统与架构、目标以及 `core/vcpkg*.json` 与三元组从 `main` 的缓存取得安装树 `core/vcpkg_installed`，未命中时才运行 vcpkg（在固定提交克隆并引导 vcpkg，其二进制缓存按运行器的系统与架构以及同样的文件恢复最新保存的一份（发布标签也恢复 main 的），只在本次运行构建了新内容时再保存，因为 vcpkg 自己的键包含编译器，编译器较新的运行器镜像会错过已有的二进制；macOS 上从 Homebrew 安装 NASM；然后运行 `scripts/codecs.sh`），之后由 `main` 保存安装树；`windows-11-arm` 把 LLVM 的 clang 加入 `PATH` 供 `ring` 使用，并在 Windows 上为 `setup-bun` 设置 `no-cache: true` 以避免工作区盘符变化导致缓存失效；macOS 任务使用各自已解锁的默认钥匙串。核心只按运行器自身的目标三元组以 release 构建一次，`scripts/smoke.sh` 在那里找到它，安装包直接使用构建好的核心（`CORE_PREBUILT`）；关闭 LTO 并使用 16 个代码生成单元（`CARGO_PROFILE_RELEASE_*`），不打包的 `macos-15-intel` 使用优化级别 1：这些安装包用于测试，正式发布仍使用 `core/Cargo.toml` 的配置。每个任务在 Rust 缓存之前卸载固定版本以外的所有工具链，使运行器镜像自带的 Rust 不改变缓存的键；只有 `main` 保存 Rust 缓存（测试任务使用自己的键：它们只保存 release 构建），其他引用只恢复它；`ubuntu-24.04`：完整检查，再在竞态检测器下运行一遍 Go 测试（它需要 cgo；一个运行器就够了），冒烟测试在自己的会话总线上配合 gnome-keyring 与未加密的默认钥匙环运行（运行器没有 Secret Service，以空密码解锁也不会创建默认集合），并在 `main`/手动运行时生成未签名的 `.deb`；`ubuntu-24.04-arm`：构建核心、Go 测试，并在 `main`/手动运行时生成 `.deb` |
| `ci.yml` → android | 同上，当 `android` 有改动时 | `ubuntu-24.04`：用 NDK clang 构建 `libkyokai_core.so`（`aarch64-linux-android`），恢复/保存 Gradle 缓存（`~/.gradle/{caches,wrapper}`），以 Temurin 17 运行 `mygo build -platform android/arm64` 并在遇到 Maven Central 限流等瞬态错误时最多重试 3 次（设置 `KYOKAI_ANDROID_KEYSTORE` 时正式签名，否则调试签名），用 `zipalign -c -P 16 4` 校验 16 KB 对齐，并上传 `Kyokai-<version>-android-arm64.apk`（产物 `android-arm64`） |
| `release.yml` | 标签 `v*`、手动 | Windows 核心在 `windows-latest`（x64）与 `windows-11-arm` 上构建，各自带上编解码库（`.github/actions/codecs`），在 Ubuntu 上用 NSIS 打包；macOS 在 `macos-latest` 上构建打包：两种架构的编解码库（x64 交叉构建），两个核心在同一次 cargo 运行中构建，打包时直接使用（`CORE_PREBUILT`）；在 `main` 上手动运行会保存编解码安装树，供之后的标签恢复；并检查每个磁盘映像（`hdiutil verify`、对其中应用的严格 `codesign --verify`，并打印 Gatekeeper 的判定）；Linux 在 `ubuntu-24.04`（x64）与 `ubuntu-24.04-arm` 上构建与打包：`.deb`、带 `install.sh` 的归档（只发布一份）与 AppImage（`scripts/appimage.sh`）；Android 在 `ubuntu-24.04` 上启用 Gradle 缓存与构建重试并构建打包（`Kyokai-<version>-android-arm64.apk`，设置 `KYOKAI_ANDROID_KEYSTORE` 时签名并校验 16 KB 对齐）；标签会在核对与 `internal/version` 一致后附带 `SHA256SUMS.txt` 发布；文件名中的空格先改为点，与 GitHub 保存的名称一致 |
| `upstream.yml` | 每周、手动 | `go run ./tools/deps check -strict`；MyGo、EasyTier、RustDesk、vcpkg、Rust、Bun 或 Pi 有更新时开 issue |
| `dependabot.yml` | 每周 | Actions、Go 模块（分组，不含 MyGo）与 Cargo（分组，不含 `windows` ≥ 0.63） |

## Secrets

| Secret | 使用方 | 未设置时 |
|---|---|---|
| `MYGO_UPDATER_PRIVATE_KEY` | `release.yml`、`mygo build` | 不发布签名更新；已安装的应用停留在原版本 |
| `KYOKAI_SIGNING_KEY` | `release.yml`（Windows、Linux）、`scripts/build.sh` | 助手的文件未签名；已安装的助手只能通过管理员提示更新 |
| `KYOKAI_MACOS_CERT_P12`、`KYOKAI_MACOS_CERT_PASSWORD` | `release.yml`（macOS）：Apple Development 证书（`.p12`，base64）及其密码 | macOS 版本为 ad-hoc 签名，隐私授权与钥匙串访问无法跨更新保留，发布说明必须写明 |
| `KYOKAI_ANDROID_KEYSTORE`、`KYOKAI_ANDROID_KEYSTORE_PASSWORD`、`KYOKAI_ANDROID_KEY_ALIAS`、`KYOKAI_ANDROID_KEY_PASSWORD` | `ci.yml` 与 `release.yml`（Android）：发布密钥库（base64 `.jks`）、别名与密码 | Android APK 使用调试密钥签名，无法在已安装的正式版上覆盖升级 |

私钥只存在于这些 secrets 和维护者的离线副本中；更新公钥是 `mygo.json` 的 `updates.publicKey`。只用
`go tool mygo keygen -o <新目录>` 生成 MyGo 密钥对：默认目录为所有 MyGo 项目共用，`-force` 会替换其他应用的密钥。
特权助手的 bundle 密钥（`go run ./tools/sign keygen`）为助手的文件签名（`go run ./tools/sign bundle`）；其公钥是 `internal/bundlesig/release.pub`。

工作流和 `.github/actions/codecs` 中的每个 action 都固定到某个提交，旁边的注释写明其版本，Dependabot
更新的就是这些固定值。这样即使上游移动了标签或分支，也不会有新代码在发布作业中运行（发布作业的任何一步都能读到这些
secrets），也不会在 `main` 的 CI 中运行（发布会恢复 CI 保存的编解码安装树，并链接进它签名的核心）。

## 上游更新流程

每次变更都从 `go run ./tools/deps check` 开始。上游有更新时：

1. MyGo：`go run ./tools/deps update`，然后 `go tool mygo migrate-ui .`（预览）、`-write`，并手工检查标识与绑定值的变化。
2. EasyTier：一起更新 `third_party/upstream.json`（标签与提交）和 `core/kyokai-core/Cargo.toml` 中的两个 Cargo 固定版本；
   检查 `thunk-noop` 是否仍覆盖 EasyTier 所需的 `thunk-rs` 特性；删除更新后不再需要的 `core/deny.toml` 安全公告忽略项；
   然后让两个引擎经标准服务器运行（`ctl network-set`，`ctl status` 显示两者都在线并互相可见）。
3. RustDesk：移动固定版本之前，审阅每个复用文件的上游差异。
4. vcpkg：一起移动 `third_party/upstream.json`（标签与提交）和 `core/vcpkg-configuration.json` 中的 baseline
   （`tools/deps` 会检查两者一致）；运行 `scripts/codecs.sh`，重新生成绑定（[development.md](development.md)），审阅
   libvpx 与 libaom 的发布说明和许可证文件（`third_party/licenses`），并运行编解码往返测试（`cargo test -p kyokai-core soft`）。
5. smoltcp：把新发布的 `.crate` 解包到 `core/third_party/smoltcp`，重新做 Kyokai 的各处修改（`KYOKAI.md`），
   并运行 `cargo test --manifest-path core/Cargo.toml --workspace`（`kyokai-core/tests/smoltcp.rs`），再运行该 crate 自己的测试（命令见 `KYOKAI.md`）。
6. Rust：修改 `rust-toolchain.toml` 与工作流中的工具链。
   Bun 与 Pi（agent sidecar）：修改 `sidecar/package.json` 中的 `packageManager` 与三个 `@earendil-works` 版本，
   `bun install` 重写 `bun.lock`，阅读 Pi 的更新说明中 sidecar 用到的 SDK 调用（`sidecar/src/main.ts`），在那里运行
   `bun test`，并让一个任务通过 sidecar 运行；Bun 更新时，还要把新标签下的 `LICENSE.md` 取到
   `third_party/licenses/bun-LICENSE.txt`。
7. 运行完整检查，并在 [version-history.md](version-history.md) 记录“MyGo vX / EasyTier vY / RustDesk Z / vcpkg V / Rust W
   （YYYY-MM-DD 检查）”，没有变化时也要记录。
