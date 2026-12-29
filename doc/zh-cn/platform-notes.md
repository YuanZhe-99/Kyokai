# 平台说明

Kyokai 支持 **Windows**、**macOS**、**Linux** 与 **Android（仅控制端）**。本文档客观总结各操作系统在画面采集、编解码、输入、剪贴板、凭据存储、特权助手与打包分发上的具体集成方式，以及 RDP/VNC 兼容性、测试覆盖范围与当前已知限制。

## 平台总览

| 平台 | 架构 | 角色 | 特权助手 | 采集与视频编解码 | 输入与剪贴板 | 凭据存储 | 打包格式 |
|---|---|---|---|---|---|---|---|
| **Windows** | x64、ARM64 | 被控端与控制端 | `KyokaiHelper` Windows 服务（`LocalSystem`）+ 会话代理 | DXGI 桌面复制（含 GPU 缩放）/ GDI 回退；Media Foundation 硬件 H.264/HEVC/VP9 + `libvpx`/`libaom` | `SendInput` + 底层钩子；Windows 剪贴板（`PNG`、`CF_DIBV5`、`CF_DIB`、`CF_HDROP`） | DPAPI（`master.key`） | 单用户 NSIS `.exe` 安装程序、便携 `.zip` |
| **macOS 14+** | Apple 芯片（`arm64`）、Intel（`x64`） | 被控端与控制端 | `com.yuanzhe.kyokai.helper` LaunchDaemon（`root`）+ LaunchAgent（`Kyokai Helper.app`） | ScreenCaptureKit + `CGVirtualDisplay`（虚拟视网膜）；VideoToolbox 硬件 H.264/HEVC + `libvpx`/`libaom` | Core Graphics HID 事件 + `CGEventTap`；AppKit 粘贴板（`public.png`、`public.tiff`、文件） | 登录钥匙串（用户）/ 系统钥匙串（助手） | 签名 `.app` 与 `.dmg` |
| **Linux** | x64、ARM64 | 被控端与控制端 | `kyokai-helper.service`（`systemd`，`root`）+ 全局 `kyokai-agent.service` | X11 MIT-SHM 与 Wayland PipeWire（XDG Desktop Portal）；VA-API H.264/HEVC 编码、系统 FFmpeg 解码 + `libvpx`/`libaom` | X11 XTest / Wayland RemoteDesktop 门户 + GTK 4 捕获控制器；Portal / `ext-data-control` / X11 `INCR` 剪贴板 | Secret Service（用户）/ `systemd-creds` `master.cred`（助手） | `.deb`、`.tar.gz`（`install.sh`）、`.AppImage` |
| **Android 8.0+** | ARM64（`arm64-v8a`） | 仅控制端 | 单进程应用（`SessionService` + `TaskGuardService`） | NDK `AMediaCodec` + `AImageReader` NV12 硬件 H.264/HEVC + `libvpx`/`libaom` 软件回退 | 原生 `TouchBridge` 触控板、M3 电脑键盘、折叠屏笔记本模式；Android 剪贴板 + 文件保存/分享 | Android Keystore（`"kyokai-master"`） | 签名 16 KB 对齐 `.apk` |

## Windows

- **采集、缩放与编解码**：基于 RustDesk DXGI 桌面复制并结合 4 抽头双线性 GPU 缩放/旋转着色器（`dxgi/scale.rs`）与自动 GDI 回退（UAC 切换等瞬断每 2 秒重试 DXGI）。硬件编解码调用 Media Foundation（D3D11 HEVC/H.264 硬件，VP9 或无 Media Foundation 的 Windows N/Server 版本自动软件回退）。`kyokai_core.dll` 静态链接 MSVC C 运行库，仅依赖系统 DLL。
- **特权助手与桌面隔离**：`KyokaiHelper` 以 `LocalSystem` 运行于 Session 0（`%ProgramFiles%\Kyokai\helper`、`%ProgramData%\Kyokai\state`，自动注册 `Kyokai helper` 防火墙入站规则），并在活动控制台会话（`winsta0\default`）托管 `kyokai-svc agent`，支持普通桌面、UIPI 提权窗口、UAC 安全桌面与锁屏/登录界面。远程剪贴板 PNG 由受保护子进程 `kyokai-svc clip-image` 在活动控制台用户的非提权受限令牌下解码；剪贴板文件模拟控制台用户身份读写。
- **界面与 IPC 细节**：`internal/gui/winpartial` 在 MyGo Direct3D 11 合成器初始化前为 Windows ARM64 默认设置 `MYGO_PARTIAL=0`，规避 Qualcomm Adreno 分块 GPU 的局部重绘缺块问题并保留完整 GPU 渲染与 Mica 材质。用户态 `AF_UNIX` 套接字置于 `%TEMP%\kyokai`（避免 `AppData` 遗留无法删除的套接字占位项）。Windows 被控端完整支持**锁屏**、**会话结束后锁屏**、**Ctrl+Alt+Del**（助手模式 `SendSAS`）、**屏蔽对方键鼠**与**隐私模式**（`WDA_EXCLUDEFROMCAPTURE`）。
- **音频与性能**：通过默认输出设备 WASAPI 回环（设备切换自动重开，静音冲刷平滑防爆音）或选定输入设备采集声音，流传输期间自动退出 `EcoQoS` 能效限频。

## macOS

- **隐私权限与代码签名**：需要**屏幕录制**（画面与系统声音）、**辅助功能** / **设备控制与数据访问**（远程输入与 `CGEventTap` 键盘抓取），以及按需的**麦克风**（录音输入）与**相机**（NanoKVM USB）。发布 `.app` 与 `.dmg` 使用稳定 Team ID 的 Apple Development 证书签名（启用 hardened runtime 与安全时间戳），使 TCC 隐私授权与钥匙串“始终允许”跨更新保持，并让特权助手通过 `codesign --verify --deep --strict` 无弹窗完成自更新。由于未提交 Apple 公证，浏览器下载首次运行前需执行一次 `xattr -dr com.apple.quarantine /Applications/Kyokai.app`。
- **采集、虚拟视网膜与编解码**：使用 ScreenCaptureKit 采集并通过内容过滤器排除 Kyokai 自身窗口；VideoToolbox 硬件编解码 H.264 与 HEVC（全链路 NV12）；通过进程内 `CGVirtualDisplay` 支持**动态调整分辨率**与**虚拟视网膜显示器**（2× HiDPI，由短生命周期 `kyokai-svc display-mode` 配置，兼容无物理显示器的无头 Mac）。
- **特权助手**：`Contents/Resources/bin` 随包携带 `Kyokai Helper.app`（`com.yuanzhe.kyokai.helper`，`LSUIElement = true`），使系统设置将其权限独立列为 **Kyokai Helper**。安装 `com.yuanzhe.kyokai.helper`（`root` LaunchDaemon）与 `/Library/LaunchAgents/com.yuanzhe.kyokai.agent`（覆盖用户图形会话与登录窗口），主密钥存放在系统钥匙串。
- **信号栈与登录项行为**：启动 EasyTier 运行时前预装带 `SA_ONSTACK` 的 `SIGCHLD` 处理器，兼容 Go 信号栈与 macOS 子进程（`networksetup`）。在 `applicationDidFinishLaunching:` 内检测登录项启动（`LaunchedAsLoginItem`），仅剩菜单栏图标时自动隐藏程序坞图标。

## Linux

- **X11 与 Wayland 双栈支持**：自动识别 Wayland（`$WAYLAND_DISPLAY` / `$XDG_SESSION_TYPE`）与 X11（`$DISPLAY`）。
  - **Wayland**：通过 XDG Desktop Portal 请求持久化 `RemoteDesktop` + `ScreenCast`（无 RemoteDesktop 的 wlroots 合成器自动回退纯 `ScreenCast`，令牌存为 `portal-token`），经 PipeWire 采集视频与系统音频。由于 Wayland 不暴露跨应用窗口位置，远程控制期间自动最小化 Kyokai 自身窗口，若被重开则经 `kyokai.shown` 冻结画面与输入。
  - **X11**：RandR 枚举显示器，用户私有 MIT-SHM 采集（经 X-Resource / `_NET_WM_PID` 遮黑 Kyokai 可见窗口），XTest 配合缓存 `XKeymap` 高速注入按键与 Unicode 文本，DPMS 唤醒熄屏。
- **编解码与键盘抓取**：VA-API 硬件编码 HEVC（`va/hevc.rs` 直接调 `libva` 生成打包头）与 H.264（`cros-codecs`，低延迟 CBR，QP ≤ 38）；运行时动态加载系统 FFmpeg（`libavcodec` 58–62）低延迟解码 H.264/HEVC，辅以静态 `libvpx`/`libaom` 软件编解码。键盘抓取基于 GTK 4（`libgtk-4.so.1`、`GTK_PHASE_CAPTURE`）配合 X11 `XGrabKeyboard` 或 Wayland `gdk_toplevel_inhibit_system_shortcuts`。
- **机密、助手与打包**：用户态使用 Secret Service（GNOME Keyring / KWallet），桌面锁屏启动时不阻塞弹窗并在解锁后原地自动重开存储；特权助手（`kyokai-helper.service` + 全局用户 `kyokai-agent.service`）通过 `systemd-creds`（`master.cred`）密封密钥，支持开机无人值守上线。提供 `.deb`（依赖 GTK 4、`libayatana-appindicator3-1`、`libpipewire-0.3`、`libva`、`libavcodec`）、免 root `.tar.gz`（`install.sh` 装至 `~/.local`）与 `.AppImage`。

## Android

- **单进程控制端与同机 MyGo 组网协同**：支持 ARM64（`arm64-v8a`，Android 8.0+ / API 26+），进程内托管 `internal/engine`（`host.serve = "none"`），`libkyokai_core.so` 满足 16 KB 页对齐（`-Wl,-z,max-page-size=16384`），主密钥由 Android Keystore（`"kyokai-master"`）保护。内置 `MyGoIdentityProvider`（`com.yuanzhe.kyokai.mygo.netid`，Intent Action `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`）通过经活动签名证书校验的“最早时间戳优先”共识在同机支持该功能的 MyGo 应用间统一 `4x4` `NodeID`，并按需通过 Binder `Os.socketpair`（`mygo-netbridge/v1`）连接 `EasyTier MyGo` 的 `BridgeService`——同时支持系统 `VpnService` 模式与兼容第三方系统 VPN 并存的无系统 VPN 用户态 SOCKS5 TCP+UDP 协同模式，以及活动会话期间的待机唤醒租约。
- **Android 桥接生命周期**：进程监听应用包变更以失效身份缓存并关闭已替换桥接，绑定时严格核验目标组件与当前活动签名证书。Go 侧同时只允许一次原生桥接打开操作并最多等待 3 秒（调用方期限更短时从其期限），无参数宿主绑定在 Kotlin 侧另有 3 秒预算；取消后请求立即作废并关闭迟到的文件描述符（在途同步 Binder 事务仍可能在调用方返回后短暂占用工作线程）。
- **硬件媒体与界面**：通过 NDK `AMediaCodec` + `AImageReader` 将 H.264/HEVC 直接解为 NV12（`Bitmap.UpdateYUV`）并支持软件回退，播放 48 kHz Opus 音频；提供 Material 3 Expressive 自适应界面（Android 12+ Material You 取色、手机悬浮导航岛、平板/折叠屏双栏侧边导航栏与横向半开折叠屏笔记本模式）以及与桌面一致的 SSH（含 SFTP/SCP）、RDP、VNC 与 NanoKVM 客户端。
- **省电与剪贴板**：默认退至后台断开会话并释放唤醒锁。开启**在后台保持连接**时，`SessionService` 本地确认前台服务提升与 60 秒唤醒锁（每 20 秒续期），未获确认的启停请求依次在 0.5、1、2、4 秒后重试并自动淘汰旧回执。从最近任务划掉时经 `onTaskRemoved` 清理会话与内置引擎。剪贴板读图限制源文件不超过 32 MiB 与 6400 万像素，并缩放至本地 API 的 786,387 字节 PNG 上限内。

## 远程桌面（RDP）与 VNC 兼容性

| 服务端 / 协议 | 认证与媒体模式 | 已支持能力 |
|---|---|---|
| **Windows 原生远程桌面（`TermService`）** | TLS + NLA（CredSSP / NTLMv2）或纯 TLS（**在远程屏幕上**） | RDPGFX H.264/AVC420/AVC444（`kyokai_core` / Android `AMediaCodec`）、ClearCodec、RemoteFX、NSCodec、DisplayControl 动态缩放与 HiDPI、音频、剪贴板、扫描码输入 |
| **`xrdp`**（Linux） | TLS + Planar / RFX | 动态缩放、剪贴板、扫描码输入 |
| **`weston`（`--backend=rdp`，FreeRDP）** | TLS + RemoteFX | 动态缩放、剪贴板、扫描码输入 |
| **macOS Apple 屏幕共享（`RFB 003.889`）** | Apple SRP（36）/ VNC 密码（2） | Apple 高性能屏幕共享（经核验 macOS 回环 UDP 传输 HEVC/H.264 分带与 AAC-ELD 音频）、Apple MVS 回退、2× 虚拟视网膜显示、连续触控板滚动、剪贴板 |
| **TigerVNC** | `VeNCrypt`（`X509Vnc`）/ VNC 密码（2） | `Tight`/`Tight-JPEG`、`ZRLE`、`ExtendedDesktopSize` 实时调尺寸、UTF-8 剪贴板 |
| **TightVNC / UltraVNC** | VNC 密码（2）（需在服务端允许回环连接；UltraVNC 须关闭 MS-Logon 与加密插件） | `Tight`、剪贴板、输入 |
| **`wayvnc`**（Wayland） | `VeNCrypt` / `RSA-AES` | `ExtendedDesktopSize` 实时调尺寸、剪贴板、输入 |

## 测试验证覆盖范围

GitHub Actions（`ci.yml`）在 `main` 代码推送与 PR 时运行交付脚本单测、工作流语法检查（`actionlint`）、格式检查、跨平台 `go vet`、ARB 国际化校验、`checkdocs` 中英镜像校验、Android 桥接 Kotlin 模板核验（`tools/check-androidbridge.ps1`）、`cargo fmt`、`cargo deny`、`govulncheck` 与 `gitleaks`。全量构建在六台原生桌面运行器（`windows-11-arm`、`windows-latest`、`macos-latest`、`macos-15-intel`、`ubuntu-24.04`、`ubuntu-24.04-arm`）与 Android ARM64 NDK/Gradle 流水线上执行完整的 Rust 与 Go 测试（含 Linux `-race`、`mygo vet`、ABI 烟测、`scripts/smoke.sh user` 及 APK 16 KB `zipalign` 校验）。辅助工作流 `macos-under-linux.yml`（[ci-cd.md](ci-cd.md)）在 Linux 上使用最新稳定版 `owngoal` 验证器检查无 SDK 的 `CGO_ENABLED=0` Darwin `arm64`/`amd64` Go 构建与 `./cmd/kyokai` Mach-O 架构头，且不替代原生 macOS 测试或发布签名。

额外的按需集成测试（[development.md](development.md)）覆盖多节点 EasyTier 故障切换与桌面恢复（`threenode`、`desktop_recovery_after_direct_cut`）、弱网传输基准测试（`linkbench`、`transportbench`、`streambench`）、跨版本存储升级测试（`TestCoreUpgrade`）、Linux X11/Wayland/VA-API 与 Windows DXGI/Media Foundation 实测，以及四语双主题的无头界面截图验证。

## 已知限制

- **代码签名与公证**：Windows 安装程序目前未签名（首次启动可能触发 SmartScreen 提示）；macOS 发布包使用 Apple Development 证书签名而未经 Apple 公证（浏览器下载首次打开需清除一次 `com.apple.quarantine`）。
- **被控端会话操作**：**锁屏**、**会话结束后锁屏**、**Ctrl+Alt+Del**、**屏蔽对方键鼠**与**隐私模式**仅适用于 Windows 被控端；macOS 与 Linux 被控端不提供这些操作。
- **特权助手剪贴板文件共享**：macOS 与 Linux 的特权助手以 `root` 运行，禁用剪贴板文件传输（`files`）；文本与图片剪贴板仍由无特权用户会话代理正常同步。
- **Linux 登录界面与 Wayland 窗口遮蔽**：GDM 与 SDDM 不允许外部采集登录欢迎界面，Wayland 也不暴露其他窗口坐标以做局部遮黑（Kyokai 通过被控期间自动最小化自身窗口并在重开时经 `kyokai.shown` 暂停采集与输入予以缓解）。Linux 被控端状态采样中 `gpu` 与 `disk_io` 暂返回 `null`。
- **Linux GPU 解码**：由于桌面 Mesa GBM 无法分配可供 CPU 直接回读的便携式 NV12 缓冲，Linux 查看器通过运行时加载的系统 FFmpeg（`libavcodec`）解码 H.264/HEVC，而非 VA-API/GBM。
- **Windows ARM64 软件 AV1 速度**：`vcpkg` 在 Windows ARM64 上以 `AOM_TARGET_CPU=generic`（无 SIMD）编译 `libaom`，软件 AV1 编码较慢；自动编码策略优先选择硬件编码与 `libvpx` VP9。
- **Windows `AppData` Unix 套接字**：用户态 `AF_UNIX` 套接字放置在 `%TEMP%\kyokai` 而非 `%LOCALAPPDATA%`，避免监听关闭后残留无法访问的占位文件。
- **RealVNC 专有认证**：不支持 RealVNC Server 的专有 `RA2` 认证；在 Kyokai 加密隧道内请改用标准 VNC 密码并关闭服务器自带加密。
- **Android 仅作控制端**：Android 不提供被控端服务（`host.serve = "none"`）。
- **官方 EasyTier 内核临时配置**：选用官方 EasyTier 可执行文件时，启动阶段会在状态目录短暂写入仅属主可读的含密钥运行时配置，并经 `127.0.0.1` 转发入站连接（[security.md](security.md)）。
