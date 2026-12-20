# CI/CD

工作流位于 `.github/workflows`，在 GitHub 上运行。私有远端没有 runner，推送到那里只由本地检查把关。

| 工作流 | 触发 | 作用 |
|---|---|---|
| `ci.yml` → changes | 推送到 `main`、拉取请求、手动 | 自推送的上一个提交或拉取请求的基准以来，`doc/`、Markdown 文件、`dependabot.yml` 与非 CI 工作流以外是否有改动（`code`），并分别判断是否涉及 Rust（`rust`）或会影响 Android 的文件（`android`）（手动运行时总是全部视为有）；只改文档或配置时运行检查，但不运行构建作业 |
| `ci.yml` → checks | 推送到 `main`、拉取请求、手动 | gofmt、Windows、macOS 与 Linux 的 `go vet`、界面目录、文档镜像、`cargo fmt`、`cargo deny`、Go 安全公告（govulncheck，针对 Windows、macOS 与 Linux：只报代码实际调用到的）、机密扫描（gitleaks）、上游版本（仅提示） |
| `ci.yml` → rust | 同上，当 `rust` 有改动时 | `windows-11-arm`、`macos-latest` 与 `ubuntu-24.04`（带 `libpipewire-0.3-dev`、`libva-dev`、`libgbm-dev`、`libclang-dev` 与 NASM）：clippy 与 Rust 测试，与测试任务并行，而不是排在它们前面 |
| `ci.yml` → test | 同上，当 `code` 有改动时 | 六个桌面运行器使用[经校验的核心](#桌面核心复用)运行 Go 测试。`windows-11-arm`、`macos-latest` 和 `ubuntu-24.04` 还运行 `mygo vet` 和 `scripts/smoke.sh user`。Ubuntu x64 另跑 Go 竞态检测。在 `main` 上或手动运行时，这三个运行器及 `windows-latest` 和 `ubuntu-24.04-arm` 上传未签名安装包。`macos-15-intel` 仅做测试。 |
| `ci.yml` → android | 同上，当 `android` 有改动时 | `ubuntu-24.04` 用 NDK clang 构建 `libkyokai_core.so`，缓存 Gradle，以 Temurin 17 运行 `mygo build -platform android/arm64`，最多尝试三次。仅 `main` 可使用已配置的签名密钥库。其他分支、标签或未配置密钥时使用 `-debug`。CI 用 `zipalign -c -P 16 4` 校验 16 KB 对齐，并上传 `Kyokai-<version>-android-arm64.apk`（产物 `android-arm64`）。 |
| `release.yml` | 标签 `v*`、手动 | Windows 核心在 `windows-latest`（x64）与 `windows-11-arm` 上构建，各自带上编解码库（`.github/actions/codecs`），在 Ubuntu 上用 NSIS 打包；macOS 在 `macos-latest` 上构建打包：两种架构的编解码库（x64 交叉构建），两个核心在同一次 cargo 运行中构建，打包时直接使用（`CORE_PREBUILT`）；在 `main` 上手动运行会保存编解码安装树，供之后的标签恢复；并检查每个磁盘映像（`hdiutil verify`、对其中应用的严格 `codesign --verify`，并打印 Gatekeeper 的判定）；Linux 在 `ubuntu-24.04`（x64）与 `ubuntu-24.04-arm` 上构建与打包：`.deb`、带 `install.sh` 的归档（只发布一份）与 AppImage（`scripts/appimage.sh`）；Android 在 `ubuntu-24.04` 上启用 Gradle 缓存与构建重试并构建打包（`Kyokai-<version>-android-arm64.apk`，设置 `KYOKAI_ANDROID_KEYSTORE` 时签名并校验 16 KB 对齐）；矩阵作业（`core-windows`、`linux`）设置 `fail-fast: false`，`scripts/appimage.sh` 与 `scripts/protoc.sh` 会在下载失败时重试，`scripts/build.sh` 在设置 `CI` 时最多重试 `mygo build` 3 次；标签会在核对与 `internal/version` 一致后附带 `SHA256SUMS.txt` 发布；文件名中的空格先改为点，与 GitHub 保存的名称一致 |
| `upstream.yml` | 每周、手动 | `go run ./tools/deps check -strict`；MyGo、EasyTier、RustDesk、vcpkg 或 Rust 有更新时开 issue |
| `dependabot.yml` | 每周 | Actions、Go 模块（分组，不含 MyGo）与 Cargo（分组，不含 `windows` ≥ 0.63） |

## 桌面核心复用

Rust 和桌面测试任务使用 `scripts/protoc.sh` 与 `.github/actions/codecs`。编解码库操作按运行器系统、
架构、目标、`core/vcpkg*.json` 和三元组恢复 `core/vcpkg_installed`。未命中时引导固定版本的 vcpkg，
恢复最近匹配的二进制缓存，再运行 `scripts/codecs.sh` 构建 libvpx、libaom 和 Opus。编译器变化可能需要
重建二进制文件。仅 `main` 保存安装树。构建新增文件时会更新二进制缓存。发布标签可复用这些编解码库缓存。
macOS 从 Homebrew 安装 NASM。Windows ARM64 将 LLVM 的 clang 加入 `PATH` 供 `ring` 使用。

桌面测试仅按精确的构建键恢复未签名原生库及其摘要。只有 `main` 上成功的任务可以保存该缓存。
缓存缺失、键不符或文件损坏都会触发构建。ABI 测试、引擎冒烟测试和打包使用同一份经过核对的库。
正式发布独立构建，单凭 ABI 相同无法判定构建一致。

构建键覆盖原生目标、Rust 与平台工具、编译参数、运行器镜像、核心源码与本地补丁、Cargo 输入、
上游固定版本、构建工具、实际编解码静态库及 `protoc` 和它导入的文件。修改 Go 应用可以复用同一构建键。
`tools/corecache` 仅读取大小受限的普通文件，校验 SHA-256 摘要后原子替换暂存库。命中后跳过下载 Cargo
构建缓存。摘要用于检测损坏，缓存应由可信的构建环境管理。签名构建与正式发布工作流跳过该开发缓存。

`CORE_RELEASE` 将测试和冒烟检查指向 `build/test-core/<target>`。打包时把该库复制到资源目录，
使用 `CORE_PREBUILT=1`。桌面测试关闭 LTO，使用 16 个代码生成单元，Intel macOS 的优化级别为 1，
其他平台为 3。正式发布采用 `core/Cargo.toml` 的配置。每个运行器仅保留固定版本的 Rust 工具链，
避免其他工具链影响 Cargo 缓存键。仅 `main` 保存此缓存。测试任务单独使用一个键保存 release 构建产物。
macOS 使用独立且已解锁的钥匙串。Ubuntu 冒烟测试使用独立会话总线和未加密的默认钥匙环，
因为仅用 gnome-keyring 解锁空钥匙环不会创建默认集合。

Windows 通过 `scripts/core-cargo.sh` 使用固定版本的 `easytier-proto` 源码和外部 `protoc`。
构建时只在独立源码副本中移除未使用的下载器。更新 EasyTier 时先检查构建脚本，
用相同编译器对照普通构建生成的 Rust 文件和描述符，再更新适配逻辑。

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
7. 运行完整检查，并在 [version-history.md](version-history.md) 记录“MyGo vX / EasyTier vY / RustDesk Z / vcpkg V / Rust W
   （YYYY-MM-DD 检查）”，没有变化时也要记录。
