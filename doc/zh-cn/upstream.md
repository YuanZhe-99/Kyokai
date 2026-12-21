# 上游契约与注意事项

本文档记录 Kyokai 依赖的各上游项目与宿主操作系统的已验证 API 契约、运行特性与已知 quirks。未列于此处的能力一律不作隐含假设。

## MyGo v1.0.0-beta.14

- **保留式、信号驱动界面**：视图仅构建一次元素树，将属性、子树（`ui.Dynamic`、`ui.DynamicOn`、`ui.Show`）与副作用（`ui.Watch`、`ui.Effect`）细粒度绑定到 `*ui.Signal[T]`。视图构建期间通过 `ui.Current()` 获取上下文（在窗口之外如后台协程或单元测试中求值时必须显式捕获 `*ui.Context`）。`Window.Update(fn)` 在主线程执行并仅调度受影响绑定的重绘。样式由 `github.com/egoist/mygo/style` 管理（`style.Palette`、`style.Dynamic`、`c.SetThemes`、`ui.Themed`）。`ui.Image` 内部占用 `Element.Draw`，在其上叠加测量或绘制必须使用 `Element.DrawOver`。
- **GPU 渲染与实时位图**：桌面端通过零 cgo 的 `purego` 驱动原生 GPU 后端（Windows Direct3D 11、macOS Metal、Linux/Android OpenGL/Vulkan 及 CPU 回退）。`(*ui.Bitmap).Update` 与 `UpdateYUV` 原地更新纹理而不重建视图（步幅为 `4*Width` 的 `*image.RGBA` 零拷贝上传且在下一次更新前须保持不变；半尺寸及更小缩放卸载到 `kyokai-core` 在后台完成，避免主线程逐帧 CPU 盒式滤波）。
- **Kyokai 中防护的平台渲染与窗口特性**：
  - **Windows ARM64 D3D11 局部重绘**：Mica 背后的 DirectComposition 结合 `DXGI_SWAP_EFFECT_FLIP_SEQUENTIAL` 与 `Present1` 脏矩形在 Adreno 分块 GPU 上缺少逐缓冲脏龄跟踪，可能造成未刷新区域空白。`internal/gui/winpartial` 在 `d3d11` 初始化前为 `windows && arm64` 默认设置 `MYGO_PARTIAL=0`（尊重用户显式环境变量）。
  - **Windows 窗口边界**：`Window.Bounds()`（`GetWindowRect`）包含约 7–8 DIP 不可见 DWM 边框；Kyokai 在 Windows、macOS 与 Linux 上统一使用 `ContentBounds()` / `SetContentBounds()` 匹配可见内容区域。
  - **macOS 标题栏与登录项启动**：`TitleBarHiddenInset` 提供原生统一工具栏红绿灯内边距；`App.WasOpenedAtLogin` 检查时机过早（`applicationWillFinishLaunching:`），故 Kyokai 在 `applicationDidFinishLaunching:` 中自行检查启动 Apple Event（`LaunchedAsLoginItem`）。
  - **Android 输入法抑制**：Android 端 `SetTextInput` 在获得焦点时忽略 `NoInputMethod()` 而弹出软键盘，因此移动端查看器舞台省略 `TextInputClient` 并改用非文本 `Focusable()`，防止系统输入法与自定义键盘冲突。
- **输入与原生插件**：`HandleInput` 以 DIP 坐标传递指针、滚动、按键与文本（悬停移动 `Button == -1`），`InputMethod(false)` 在远程画面聚焦期间临时关闭本机输入法。由于框架按键事件不含物理扫描码、左右修饰键、锁定键与系统快捷键，映射与翻译模式依赖 `kyokai-core` 的原生键盘抓取。MyGo 随附 `plugins/terminal`（`libghostty-vt`）与 `plugins/loading`（`loading-dev`）。
- **更新器与打包**：`go tool mygo keygen -o <dir>` 生成 Ed25519 签名密钥对（务必传 `-o` 避免覆盖共享默认目录）；`mygo build` 打包原生应用、嵌入 `resources/<goos>-<goarch>/`、传入 `-sign` 时为 macOS Mach-O 附加 `--options runtime --timestamp`，并在配置 `MYGO_UPDATER_PRIVATE_KEY` 时生成签名全量更新包与差分包。
- **purego 限制**：Windows 经 `syscall.LoadLibrary`/`LoadLibraryEx` 加载 DLL；回调数量有限（约 1,000–2,000）且不支持浮点参数；Windows ARM64 FFI 调用整体不支持浮点参数。

## EasyTier v2.7.1

- **源码与许可**：锁定预发布版 `v2.7.1`（提交 `0d9c52b`，LGPL-3.0，Rust 2024 版）。构建时关闭 TUN（`no_tun`）、`faketcp`、`upnp` 与 `tcp-hole-punching`，启用 `dns-resolver` 供 STUN 解析使用。
- **构建注意事项**：需要外部 `PROTOC`（否则上游构建脚本会在 Windows 上未经校验地下载编译器）；`ring` 在 `aarch64-pc-windows-msvc` 需要 Clang；`core/third_party/thunk-noop` 替换 `thunk-rs` 以保持 Windows 静态 CRT 链接而不重链 `msvcrt.dll`。
- **嵌入 API 与数据面**：`create_native_instance(TomlConfig)` 须在进入的 Tokio 运行时（`Runtime::enter`）内调用。`data_plane_tcp_bind`/`connect` 与 `data_plane_udp_bind` 通过进程内 `smoltcp` 暴露 IPv4 流（节点虚拟 IPv4 变更时流会关闭）。`no_tun` 模式下发往自身虚拟 IPv4 的流量若不受 `tcp_whitelist`/`udp_whitelist` 约束会转发至 `127.0.0.1:<端口>`。
- **节点、路由与安全**：路由快照携带 `inst_id`、`hostname`（≤ 32 字符）、IPv4、NAT 类型与延迟（`peer_id` 每次重启变化，不可达路由 90 秒后清理）。任何网络成员均可伪造 `inst_id` 或主机名，故仅作寻址线索。直连连接器仅拨号暴露监听端口的对端；设置 `disable_p2p` 会双向阻断直连。EasyTier 传统共享密钥加密在全网共享单一静态 AES-128-GCM 密钥且无前向保密，因此 Kyokai 在其上叠加完整的端到端 Noise + ML-KEM 加密。
- **支持的服务器 URL 协议**：`tcp`、`udp`（默认 `11010`）、`wg`（`11011`）、`quic`（`11012`）、`ws`（`80`）、`wss`（`443`）；仅限连接器的发现协议 `http`/`https`/`txt`/`srv` 不开放给用户网络 URL。
- **macOS `SIGCHLD` 兼容**：EasyTier 在 macOS 上经 `tokio::process` 调用 `networksetup -listallhardwareports`，会使 `signal-hook-registry` 安装不带 `SA_ONSTACK` 的 `SIGCHLD` 处理器从而导致 Go 进程中止。Kyokai 在启动网络运行时前先注册带 `SA_ONSTACK` 的 `SIGCHLD` 处理器。

## RustDesk 1.5.5

| 上游组件 | 许可证 | Kyokai 使用方式 |
|---|---|---|
| `libs/scrap/src/dxgi/{mod,gdi,hdr}.rs` | AGPL-3.0（MIT 基础） | 引入并解耦至 `core/third_party/rustdesk-dxgi`（移除 `hbb_common`、`base`、Magnification 与 `libyuv`）；新增 GPU 缩放旋转（`dxgi/scale.rs`）、复用暂存纹理及静止画面 `TimedOut` 处理 |
| `libs/scrap/src/common/{vpxcodec,vpx,aom}.rs` 与 `vpx_ffi.h`/`aom_ffi.h` | AGPL-3.0 | 引入至 `core/third_party/rustdesk-codec`，预生成绑定、增加强制关键帧与动态码率接口、关闭前瞻延迟（`g_lag_in_frames = 0`）并启用 VP9/AV1 Profile 1 I444 |
| `src/server/video_qos.rs` | AGPL-3.0 | 引入至 `core/third_party/rustdesk-qos` |
| `libs/enigo` | MIT | 仅作设计参考：跨虚拟桌面绝对坐标映射（`MOUSEEVENTF_VIRTUALDESK`）与扫描码按键处理 |
| `libs/hbb_common`、`rustdesk-org/hwcodec` | 无开源许可授权 | **绝不复制或使用** |

- **DXGI 静止超时**：屏幕无变化时 `AcquireNextFrame` 返回 `DXGI_ERROR_WAIT_TIMEOUT`（`io::ErrorKind::TimedOut`），Kyokai 将其视为空闲帧而不重建采集。
- **软件编解码契约**：`libvpx` 1.16.0、`libaom` 3.15.2 与 `Opus` 1.6.1 通过锁定的 `vcpkg`（`2026.10.16`）编译。两者均支持逐帧强制关键帧（`VPX_EFLAG_FORCE_KF`/`AOM_EFLAG_FORCE_KF`）与零前瞻实时输出。`vcpkg` 在 Windows ARM64 上以 `AOM_TARGET_CPU=generic` 编译 `libaom`、无 SVE 编译 `libvpx`。

## NanoKVM USB

协议细节参考 Sipeed `NanoKVM-USB`（提交 `1d1dd5e`，仅参考协议，未复制代码）：
- 单 USB Hub 下的复合设备：MacroSilicon UVC 采集卡（USB 厂商 `0x345F`，macOS 模型 ID 中为十进制 `VendorID_13407`）与 CH340 串口（`1A86:7523`）。
- UVC MJPEG 最高支持 1080p/50 fps、1440p/30 fps 或 720p/60 fps 并自带 Huffman 表（刚打开时的残缺首帧若缺 EOI 则直接丢弃）。
- 串口 57,600 波特 8N1，CH9329 帧格式 `57 AB 00 <cmd> <len> <data> <checksum>`：`0x01` `GET_INFO`（固件版本、目标 USB 状态与 Num/Caps/Scroll 指示灯）、`0x02` 8 字节 USB HID 键盘报告、`0x04` 绝对鼠标报告（`0–4095`、按键与滚轮）。

## VA-API（`cros-codecs` / `cros-libva`）

- `cros-codecs` 默认面向 ChromeOS `minigbm` NV12 缓冲，而桌面 Mesa GBM 拒绝分配该格式；Kyokai 为 H.264 编码直接提供驱动分配的 VA 表面（`cros-codecs` 0.0.6，完整入口点，最大 QP 38）。
- 因 `cros-codecs` 低延迟预测器响应 `force_keyframe` 时生成非 IDR 的 I 帧，请求真正 IDR 关键帧时 Kyokai 重新打开 H.264 编码器。
- HEVC 编码直接调用 `cros-libva` 底层 `libva` 绑定（`va/hevc.rs`），按 `hevc_vaapi` 参数手写打包 VPS/SPS/PPS 头（`VAEncPackedHeaderTypeHEVC` 类型 1）与逐条带头（类型 3：CTB 32→8、变换 4→32 深度 3、开启 AMP、禁用 SAO/TMVP、码流缓冲 `3 × W × H + 64 KiB`）。
- 桌面 VA-API `USER_PTR` 解码表面返回厂商专有 Y-tiled 布局而非线性步幅，因此 Linux 查看器解码改用运行时加载的 FFmpeg。

## FFmpeg（`libavcodec`）

Linux 上 `ff.rs` 在运行时通过 `dlopen` 加载系统 `libavcodec`（`58–62`，不随包分发 FFmpeg 二进制）：
- 依赖跨版本保持稳定的 `AVFrame` 与 `AVPacket` 头部字段布局（`AV_CODEC_ID_H264 = 27`、`AV_CODEC_ID_HEVC = 173`、`AV_PIX_FMT_YUV420P = 0`、`YUVJ420P = 12`），数据包尾部补 64 字节零填充，并以单线程 `flags=+low_delay` 解码。

## 宿主操作系统

- **Windows**：普通用户进程无法采集 UAC 安全桌面或锁屏，且受 UIPI 阻挡无法向提权窗口注入输入；特权助手模式在活动控制台会话中托管 `LocalSystem` 会话代理。
- **macOS**：ScreenCaptureKit 通过内容过滤器排除 Kyokai 窗口（忽略窗口共享类型属性）；macOS Sequoia 及以后版本每月提示复核持续屏幕采集权限；TCC 授权绑定代码签名 Team ID；非 root 进程访问局域网会触发一次本地网络权限弹窗。VideoToolbox 采用长度前缀 NALU（经 `annexb.rs` 双向转换）与全链路 BT.601 有限范围 NV12。
- **Linux**：X11 使用 MIT-SHM 采集、XTest 注入与 `XGrabKeyboard`；Wayland 需要 XDG Desktop Portal `ScreenCast`/`RemoteDesktop` 授权（含持久化恢复令牌）及 `gdk_toplevel_inhibit_system_shortcuts`。
