# 开发

## 环境要求

- Go 1.27.5（`go.mod`；较旧的 Go 会自动下载它）。MyGo 是 Go 工具依赖（`go tool mygo …`）。
- Rust 1.100.1，带 `rustfmt` 与 `clippy`（`rust-toolchain.toml`；rustup 首次使用时安装）。
- Windows：Visual Studio 2026（或其 Build Tools），装好目标架构（ARM64 和/或 x64）的 C++ 工具、Windows SDK，以及
  “C++ Clang Compiler for Windows” 组件——`ring` 在 `aarch64-pc-windows-msvc` 上需要 clang；请把 VS 安装中的 `VC\Tools\Llvm\ARM64\bin`
  加入 `PATH`（该组件不会自动加入）。Git for Windows 提供 bash 与 OpenSSL。
- Linux（Debian 13 / Ubuntu 24.04，x86_64）：Go 与 rustup、`build-essential`、`cmake`、`ninja-build`、`pkg-config`、`nasm`
  （x64 上的 libvpx 与 aom）、`curl`、`zip` 与 `unzip`（vcpkg），`libpipewire-0.3-dev`、`libva-dev`、`libgbm-dev` 与 `libclang-dev`（核心构建时生成 PipeWire 与 libva 绑定；之后核心运行时需要 `libpipewire-0.3`、`libva` 与 `libva-drm`，有 FFmpeg 的 libavcodec 时会加载它），以及一个 Secret Service（GNOME Keyring 或 KWallet），存储才会
  持久保存。不影响桌面地试验 X11 被控：`Xvfb :99` 加上 `DISPLAY=:99` 的引擎；Wayland：在自己的总线上（`dbus-run-session`）运行无头 sway（`WLR_BACKENDS=headless`，用 GL 渲染器而非 pixman）以及 `xdg-desktop-portal` 与 `xdg-desktop-portal-wlr`（`chooser_type=none`），它不询问即共享屏幕，但没有 RemoteDesktop。系统不带 vcpkg：把固定的提交（`third_party/upstream.json`）克隆到 `build/tools/vcpkg`，运行其
  `bootstrap-vcpkg.sh -disableMetrics`，并让 `VCPKG_ROOT` 指向它。Linux 移植进行中（`PLAN.md`）：核心、引擎与本地 API
  可以构建并通过测试；采集与输入尚不存在。
- macOS：Xcode 命令行工具；Go 与 rustup（可用 Homebrew）；vcpkg 构建 aom 需要的 `pkg-config`
  （`brew install pkgconf`），以及在 Apple 芯片的 Mac 上构建 aom 的 x64 版本需要的 `nasm`（`brew install nasm`）。
- EasyTier 协议文件需要的 `protoc`：`scripts/protoc.sh` 把固定版本（36.2）下载到 `build/tools`（只下载一次），校验
  其 SHA-256 并输出路径。Windows 没有 `unzip` 时使用 PowerShell 的 `Expand-Archive`。`scripts/build.sh` 与 `scripts/smoke.sh` 会自行使用它；直接运行 cargo 命令前先执行
  `export PROTOC=$(scripts/protoc.sh)`。没有 `PROTOC` 时，EasyTier 的构建会在 Windows 上下载未经校验的候选版本。
- 依赖检查用 `cargo-deny`（`cargo install cargo-deny --locked`）；在 Windows ARM64 上要装好 clang 才能构建。
- `scripts/build.sh` 放入每个安装包的许可证文件需要 `cargo-about`（`cargo install cargo-about --locked --features cli`）。
- libvpx 1.16.0、libaom 3.15.2 与 Opus 1.6.1 静态链接进核心：`scripts/codecs.sh` 以清单模式用 vcpkg 构建它们（`core/vcpkg.json`，
  注册表固定在 `core/vcpkg-configuration.json`，覆盖三元组在 `core/vcpkg-triplets`），装到
  `core/vcpkg_installed/<triplet>`（不提交）；每个目标在 cargo 之前运行一次，vcpkg 固定版本变动后再运行。它优先用
  `VCPKG_ROOT`，否则在 Windows 上用 Visual Studio 2026 自带的 vcpkg（“vcpkg package manager” 组件，在其安装目录中只读），
  再否则用 `PATH` 中的 `vcpkg`。vcpkg 把它的工具（CMake、供 libvpx 的 configure 使用的便携 MSYS2 与 Perl、x64 用的
  NASM）、下载与二进制缓存放在它共用的默认位置（Windows 上为 `%LOCALAPPDATA%\vcpkg`）；不做系统级安装，也不修改
  `PATH`。macOS 的 x64 部分需要 `brew install nasm`。`KYOKAI_CODECS_DIR` 让核心的构建改用另一个安装目录。
- libvpx 与 libaom 的绑定（`core/third_party/rustdesk-codec/generated`）预先生成，构建既不需要 bindgen 也不需要
  libclang。移动 vcpkg 固定版本后，用 `bindgen-cli`（`cargo install bindgen-cli --locked`）与 clang 的 `libclang`
  （Windows 上把 Visual Studio 的 `VC\Tools\Llvm\ARM64\bin` 设为 `LIBCLANG_PATH`）重新生成：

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

  这是 RustDesk 的设置（`libs/scrap/build.rs`）。在 Kyokai 构建的每个 64 位目标上，声明都相同：C 的 `long` 保持为
  `c_long`。

## 命令

```bash
go run ./tools/deps check          # pinned vs latest MyGo, EasyTier, RustDesk, vcpkg, Rust
scripts/codecs.sh                  # libvpx and libaom for this platform (once, before cargo)
gofmt -l cmd internal tools
go vet ./...
go test ./...
CGO_ENABLED=0 go test ./...
go tool mygo vet .
go tool mygo i18n check
go run ./tools/checkdocs           # doc/en-us and doc/zh-cn mirror each other
cargo fmt --manifest-path core/Cargo.toml --all --check
cargo clippy --manifest-path core/Cargo.toml --workspace --all-targets -- -D warnings
cargo test --manifest-path core/Cargo.toml --workspace
cargo deny --manifest-path core/Cargo.toml check
```

请在仓库根目录运行 cargo：`rust-toolchain.toml` 与 `.cargo/config.toml` 是从当前目录读取的，而不是从
`--manifest-path` 所在目录。

`go.mod` 的 `ignore` 块让 Go 扫描软件包时跳过 `build/`、`core/target/` 和 `core/vcpkg_installed/`。
这样并行构建时，`go test ./...` 与 `go mod tidy` 不会进入 Cargo 和 vcpkg 正在创建和删除的临时目录。

Go 的竞态检测器（`go test -race ./...`）不能在 ARM 上的 Windows 运行：改动了 goroutine 交给主线程的内容后，请在 WSL
中运行，或在 Linux、macOS 上运行。CI 在 Linux 上运行它。

## 开发流程

`bash scripts/core-cargo.sh` 调用 Cargo 构建核心。在 Windows 上，它在单独的构建目录中使用固定版本的
EasyTier 协议源码，禁用备用下载器，要求提供外部 `protoc` 和配套头文件。脚本不改动 Cargo 源码缓存和
`core/Cargo.lock`。设置 `PROTOC` 后仍可直接用 Cargo 按上游依赖图构建。

桌面开发构建可复用 `build/core-cache` 中匹配的未签名核心。`scripts/build.sh` 和 `scripts/smoke.sh`
使用前核对构建输入和库文件摘要。删除该缓存后会按正常路径构建。原有的 `CORE_PREBUILT` 路径只用于
可信构建已放到指定位置的库，例如发布工作流提供的库。

在 Windows 上，`TestCoreUpgrade` 会用指定的 `KYOKAI_PREVIOUS_CORE` 创建独立的 DPAPI 测试配置，
用 `KYOKAI_CORE_LIB` 读取并修改全局网络偏好，然后确认旧构建仍能读取原身份、策略和新偏好。
测试还会把身份备份恢复到另一个目录。两个路径都应指向架构相同、来源可信的 ABI 11 核心，使用绝对路径。
只设置 `KYOKAI_CORE_LIB` 时，用同一个库验证重启和恢复。

```bash
bash scripts/core-cargo.sh build --locked --manifest-path core/Cargo.toml -p kyokai-core
KYOKAI_PREVIOUS_CORE="$previous" KYOKAI_CORE_LIB="$current" go test -count=1 -run '^TestCoreUpgrade$' ./internal/engine
```

```bash
scripts/build.sh windows/arm64           # or no target: this machine's platform
KYOKAI_PROFILE=dev build/windows-arm64/Kyokai.exe
KYOKAI_PROFILE=dev build/windows-arm64/bin/kyokai-svc.exe ctl status
KYOKAI_NETWORK_SECRET=… kyokai-svc ctl network-set --server tcp://host:11010 --name net
KYOKAI_PASSWORD=… kyokai-svc ctl connect --device 482916735   # then on the host: ctl allow --id N
KYOKAI_BACKUP_PASSPHRASE=… kyokai-svc ctl backup --file id.json   # restore --file, reset-identity --yes
scripts/smoke.sh user                    # the engine end to end with the real core
SCREENSHOT_DIR=$PWD/.dev/shots go test ./internal/gui/
KYOKAI_CORE_LIB=/abs/path/kyokai_core.dll go test ./internal/core/
```

`KYOKAI_PROFILE` 让开发实例与已安装的 Kyokai 分开：拥有自己的应用名、单实例锁、套接字与状态目录（`Kyokai-<profile>`）。
`KYOKAI_SVC` 让界面使用另一个引擎可执行文件，`KYOKAI_SOCKET` 指定另一个套接字。ABI 冒烟测试需要库的绝对路径。在 macOS 上以及有 Secret Service 的 Linux 上，启动真实核心的测试（`cargo test`、ABI 冒烟测试、`scripts/smoke.sh`，它在 Linux 上用 `libsecret-tools` 的 `secret-tool` 删除其项目）会为新的配置创建钥匙串或 Secret Service 项目（`master-key.test-…`、`master-key.smoke-…`），并在结束时删除；Rust 与 Go 测试在其项目残留时失败。`ctl network-set`（第一个网络）
与 `ctl network-profile`（添加一个网络，或修改 `--network` 指定的网络）从 `KYOKAI_NETWORK_SECRET` 读取网络密钥，从不从命令行读取；
`ctl network` 和 `ctl networks` 显示不含密钥的设置，`ctl network-remove` 忘记一个网络，`ctl network-direct` 为所有网络设置直接路径。`ctl cores` 列出已下载和可下载的官方 EasyTier 核心，`ctl core-install --tag <tag>` 下载一个，`ctl network-backend --easytier <tag>` 让网络运行在它上面（不带 `--easytier`：Kyokai 网络），`ctl network-profile --toml-file <file>` 设置一个网络的 EasyTier 选项。
同一台机器上使用不同配置、状态目录和套接字的两个引擎，可以通过同一个网络互相看到：没有外部服务器时，一个打开直接路径的引擎列出一个不会
应答的服务器（`tcp://127.0.0.1:9`），另一个列出本机自己的地址上前者的监听端口（`tcp://<地址>:<端口>`，端口见其状态）：EasyTier 不会拨号回环地址上的对端（2026-10-21）。它们之间的链路也可以这样经过 `tools/netdelay`（见下文）。

在 macOS 上，发布用的签名身份进入登录钥匙串后，请用它为本地构建签名（`MYGO_SIGN=<身份或其 SHA-1> scripts/build.sh`）：临时签名的构建每次都是新身份，会丢失隐私授权。请用 `open` 而不是从 shell 启动应用，这样 macOS 才会把它的引擎算作 Kyokai 的一部分；从 shell 启动的引擎没有授权，只会发送占位画面。`ctl watch --type T --keys meta+a,enter` 会像查看窗口那样向被控端输入（`--keys-every D` 在观察结束前每隔 D 再按一次这些键）。

`ctl watch` 每秒打印一行：到达的帧数、两帧之间最长的间隔，以及在被控端说它发送了帧、该间隔却超过一秒时的“stall”（静止的屏幕
不发送帧，打印“still”），结束时打印整个观察中最长的间隔。`ctl logs` 向引擎的所有者或助手的操作者打印引擎的日志
（`logs.read`：助手模式下是助手及其代理的日志）。`tools/netdelay` 把一条快速的路径变成缓慢、不均匀的路径，用于在一台机器上
测试高延迟下的会话：一个 TCP 代理，把每个方向延迟半个往返时间、限制到一个速率、加上随机抖动，并不时冻结路径，同时保持字节的顺序，
等待的字节数有上限。`-cut AFTER/FOR`（例如 `20s/5s`；FOR 为 `0` 表示永久）在开始后 AFTER 时把路径双向切断一次：是黑洞而不是关闭，
因此什么都不通过、什么都不关闭，已发送的字节在等待，切断恢复后按顺序到达，切断期间接受的连接届时到达目标。它用于观察会话与隧道如何切换
路径（[networking.md](networking.md)，“切换路径”）；核心的 `threenode` 测试（`cargo test -p kyokai-core threenode -- --ignored`，约一分钟，
使用局域网地址）用一个进程中的三个 EasyTier 节点测量同样的情况。开发用的被控端接受按地址连接（包括 `127.0.0.1/32`）时：

```bash
go run ./tools/netdelay -listen 127.0.0.1:47400 -to 127.0.0.1:47310 -rtt 230ms -rate 3mbit -jitter 20ms -stall 45s/3s
KYOKAI_PROFILE=ctl KYOKAI_PASSWORD=… kyokai-svc ctl connect --device 482916735 --address 127.0.0.1:47400
KYOKAI_PROFILE=ctl kyokai-svc ctl watch --id 1 --seconds 600 --keys shift --keys-every 300ms
```

`desktop_recovery_after_direct_cut` 在局域网地址上启动隔离的 EasyTier 节点，运行已认证的只读桌面会话。测试切断直连，测量从断线到恢复后收到首帧的时间，先测仅有中继，再测另有一张已加入网络可用的情况。
验证编码画面时，核对两条路径输出的分辨率与编码格式。收到 `raw-rgba` 占位图也能通过传输测试。WSL 下检查 Xvfb 的测试显示器是否在 `/tmp/.X11-unix` 有自己的套接字文件。宿主目录只读时，在独立挂载命名空间中运行测试显示器，保留宿主的原有套接字。

```bash
cargo test --manifest-path core/Cargo.toml -p kyokai-core desktop_recovery_after_direct_cut -- --ignored --nocapture
```

核心的 `linkbench` 测试测量会话在同一进程中两个 EasyTier 节点之间的传输：控制端只能经由本机上的一个 UDP 中转到达被控端，
该中转对数据报施加延迟、丢弃（随机或成串）并按瓶颈速率排队。它先在一个连接上发送每秒 60 帧的流并同时附带输入（与会话的发送方式
相同），再在另一个连接上批量传输；每条路径分别在启用与不启用前向纠错时测量（[networking.md](networking.md)）。请以 release
模式在局域网地址上运行（EasyTier 拒绝回环对端），每条路径的每种设置约半分钟；`LINKBENCH_PATHS`（`name:rtt_ms:loss_pct:burst:mbit`，
以逗号分隔，mbit 为 0 表示没有瓶颈）、`LINKBENCH_FEC`（`0,1`）、`LINKBENCH_MBIT` 与 `LINKBENCH_SECONDS` 改变它运行的内容：

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core linkbench -- --ignored --nocapture
```

核心的 `transportbench` 测试在两个真实内嵌 EasyTier 节点与同一受限中继上横向对比 `tcp`（含 CUBIC 与 TLP 的内置 smoltcp）、`quic`（BBR、多流与 RFC 9221 数据报）和 `kcp`（纯 Rust KCP-Turbo ARQ、多流与数据报）：

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core transportbench -- --ignored --nocapture
```

核心的 `streambench` 测试通过 `testproxy` 模拟链路运行完整的 Kyokai 会话路径（后量子/Noise 加密成帧、自适应分片、`DeliveryControl`、`VideoQoS`、帧确认、反向输入探测与并发批量传输；`STREAMBENCH_SECONDS` 控制每场景秒数）：

```bash
cargo test --release --manifest-path core/Cargo.toml -p kyokai-core streambench -- --ignored --nocapture
```

## 可行性验证

`spikes/` 存放 Phase 0 的可行性验证程序，各自带有自己的 `go.mod` 或 Cargo 工作区，产品检查不会构建它们。结果写入
[upstream.md](upstream.md) 与 [platform-notes.md](platform-notes.md)；验证成功的代码在之后的阶段移入产品。

## 测试原则

测试保护产品契约和容易出错的逻辑，优先使用表驱动；每个修复的缺陷都要有回归测试。不为措辞、内部状态细节或收集证据写测试。
需要网络或官方 EasyTier 内核的测试只在设置了相应环境变量时运行。`go test ./...` 保持在一分钟以内。

`cargo test ... real_screen -- --ignored` 在有桌面的电脑上检查真实采集与输入钩子
（只把屏幕读入内存，不注入任何输入）。
