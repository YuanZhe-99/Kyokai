# 上游契约

Kyokai 依赖各上游的哪些行为。均于 2026-10-16 通过阅读固定版本的源码或官方文档核实。Phase 0 可行性验证运行后，
会把实测结果补充到对应小节；这里没有列出的内容一律不作假设。

## MyGo v1.0.0-beta.11

- **v1.0.0-beta.10（2026-12-09 升级）。** 保留式、基于信号（signal）的原生界面引擎（2026-12-08 自 v1.0.0-beta.7 迁移，新增 Windows DirectManipulation 平滑滚动与图像模糊修复；`TitleBarHiddenInset` 提供 macOS 26/27 原生统一工具栏红绿灯内边距与 26 点窗口圆角）：视图函数只执行一次来构建元素树，
  各属性、子树（`ui.Dynamic`、`ui.DynamicOn`、`ui.Show`）与副作用（`ui.Watch`、`ui.Effect`）细粒度订阅 `*ui.Signal[T]`，
  不再每帧重建整个窗口。构建元素时无需显式传递 `*ui.Context`（视图构建期间通过 `ui.Current()` 获取，主题通过
  `c.SetThemes(light, dark)` 与 `ui.Themed(...)` 响应式跟随系统外观）；样式集中在 `github.com/egoist/mygo/style`
  （`style.Palette`、`style.Dynamic`）；`ui.Element` 提供强类型事件回调（`OnKey`、`OnKeyUp`、`OnText`、
  `OnPointer`、`OnPointerMove`、`OnScroll`、`OnCommand`、`OnPressInside`、`OnHover`、`TextInputClient`、
  `Draggable`、`Size()`）。`Window.Update(fn)` 在主线程执行 `fn`，仅触发受影响的绑定与重绘。`ui.Image` 通过内部注册
  `Element.Draw` 回调来绘制位图，因此在 `Image` 元素上挂载尺寸/缩放测量或叠层回调时必须使用 `Element.DrawOver`
  （调用 `Draw` 会覆盖位图绘制回调，导致画面空白）。
- **v1.0.0-beta.11（2026-12-11 升级）。** `go tool mygo migrate-ui -write .` 去掉视图与处理函数的
  `*ui.Context` 参数，改用 `ui.Current()`。`ui.Current()` 在窗口之外调用会 panic：从窗口之外（测试、goroutine）设置信号时
  求值的样式或绑定，必须保留其视图捕获的 `*ui.Context`，Android 主题的绑定即是如此（`mobilePaletteForCtx`；否则
  `TestMobileViewsResponsiveAndLocales` 会 panic）。
- **Windows 窗口外观与材质（验证，2026-10-23）。** 以 `Vibrancy` 创建的窗口，在界面不画背景的地方显示材质
  （Windows 11 上 `Context.Vibrancy` 为 true；根元素须为 `ui.Transparent`）；`PrintWindow` 截图不包含背景材质。
  隐藏标题栏时，系统的标题栏按钮每个 46 点，位于窗口右上角之上，高度等于 `TitleBarHeight`，所占位置见
  `Context.TitleBar()`——它们在窗口的角上，从不在小窗之内。`HideWindowButtons` 去掉这些按钮，保留调整大小的边缘、
  阴影与圆角；界面随后自己画按钮，调用 `Minimize`、`Maximize`、`Unmaximize` 与 `Close`，`Element.MaximizeButton`
  让它的最大化按钮带上 Windows 11 的贴靠布局。会话锁定时，向界面的子窗口（最大的那个）投递消息可以点击它。
  `Bitmap.Update` 只重绘、不重建界面，因此圆角裁剪元素中的实时画面不会引起界面重建。
- **0.7.4（2026-11-01 核实）。** “编辑”菜单跟随焦点，带 `HandleInput` 的元素（桌面的画面、远程桌面或 VNC 小窗、终端）算作能接收其命令，
  因此在那里“复制”与“粘贴”保持可用；在 Windows 与 Linux 上，按键仍先到达窗口、再到菜单。原生窗口打开时已完整绘制（Kyokai 仍以
  `Hidden` 打开自己的窗口再调用 `Show`）。网格的百分比相对于它自己的单元格；Kyokai 的网格显示不变。
- **0.6.3（2026-10-23 核实）。** Kyokai 依赖的行为没有变化。Windows 上消息对话框的结果不再放在会移动的 Go
  栈上，Direct3D 对没有变化的帧按显示器刷新率限速；按下可以穿过隐藏滚动条的轨道；获得焦点的文本框接收自己的
  按键，因此 Windows 上“编辑 › 粘贴”的 Ctrl+V 只粘贴一次（画面不是文本框，其按键不变）；WebKit 内容规则引入了
  `golang.org/x/net`（`publicsuffix`）。
- **0.6 起（2026-10-21 核实）。** `plugins/loading` 原生绘制 loading-dev 的 29 种加载指示器
  （`loading.Arc(c, loading.Options{Size, Color}).Label(...)`；系统要求减少动态效果时保持静止）；
  `transfer.Result.Escaped` 区分按 Escape 放弃的拖动与拖到所有窗口之外的拖动；`ui.Tester.Click`、`ClickWith`
  与 `RightClick` 对窗口外的元素返回错误；位于屏幕外的窗口不绘制。`plugins/terminal`（0.5 起）显示由任意
  `io.ReadWriteCloser` 供数据的终端（`Options.Conn`；带 `Resize(cols, rows int) error` 的会被告知尺寸），由
  libghostty-vt 绘制，`mygo build` 会把它打包进应用。插件是 mygo 模块中的包。

- **渲染。** 自带 GPU 渲染器：Windows 上为 Direct3D 11，macOS 上为 Metal，CPU 光栅化作为回退。系统调用经由
  purego 与手写的 COM；全部可用 `CGO_ENABLED=0` 构建。界面为即时模式并按标识保留状态；`Window.Update(fn)`
  在主线程运行 `fn` 并重建视图。
- **实时画面。** `(*ui.Bitmap).Update(img)` 保留纹理、替换像素；步长为 4 × 宽度的 `*image.RGBA` 不复制直接使用，
  在下一次 `Update` 之前不得修改。必须在主线程调用。每帧都完整上传预乘 RGBA（没有 BGRA、YUV、脏矩形或共享纹理）；
  Metal 会等待在途帧。以一半或更小的尺寸绘制的位图每次更新后都会在 CPU 上做盒式降采样，经由 `ui/shader`
  绘制则不会。`ui.Image(c, bm).Fit(...)` 负责缩放；`Pixelated()` 为最近邻。
- **输入。** `Element.Focusable().HandleInput(func(ui.InputEvent) bool)` 提供按键按下/抬起、文本、输入法组字、
  命令、指针按下/抬起/移动、滚动（`DX`、`DY`、`Precise`），坐标为元素内的 DIP。`TextCaret` 为获得焦点的元素打开系统的
  输入法，`InputMethod(false)` 再把它关闭，按键仍以文本输入键盘布局上的字符（2026-10-23 检查：Windows 从窗口取走 IMM
  上下文，`ImmAssociateContextEx(hwnd, 0, 0)`，并完成正在进行的输入组合；macOS 跳过 `interpretKeyEvents:`，插入事件的
  `characters`）；浏览器做不到。缺口：没有扫描码；约 70 个
  `Key` 值（没有小键盘键、CapsLock、NumLock、PrintScreen、F13–F24、媒体键）；修饰键只有位掩码（不分左右）；
  Windows 丢弃未映射的键，并且总把 `WM_SYSKEYDOWN`（Alt、F10、Alt+F4）交给 `DefWindowProc`；X1/X2 在抬起时以
  `KeyBack`/`KeyForward` 到达；macOS 把 Control 加单击变成右键、忽略 CapsLock、菜单快捷键（Cmd+Q/W/H/C/V）优先；
  没有指针锁定，也没有底层钩子。没有按住按键时的指针移动带 `Button` −1（按住按键拖动时带该按键），所以只放行
  按键 0–2 的过滤会丢掉所有悬停移动（Kyokai 在 0.2.0 之前就是如此）。
- **应用的窗口。** 多窗口、全屏、位置尺寸、置顶、`SetContentProtection`，以及 `NativeHandle()`（HWND / NSWindow）。
- **应用服务。** 托盘（菜单、图标）、通知（Windows 上为气泡）、剪贴板（文本、HTML、PNG 图片；没有变化事件）、
  对话框、外部打开、按应用名称区分的单实例锁、登录时启动、电源事件（锁定/解锁、空闲时间）、`App.Path`
  的各种目录（没有单独的 config 类）、`Relaunch`、可取消的退出钩子。macOS 上 `App.WasOpenedAtLogin`（截至 v0.7.4）
  在 `applicationWillFinishLaunching:` 中读取启动的 Apple 事件，那时 AppKit 还没有分派它，所以登录项总是读到“否”；
  该事件只在 `applicationDidFinishLaunching:` 运行期间是当前事件，`WhenReady` 的函数也在那里运行，因此 Kyokai
  自己在那里读取（`gui.LaunchedAsLoginItem`）。
- **更新器。** `go tool mygo keygen` 把一对 Ed25519 密钥（64 字节私钥与 32 字节公钥的 base64）写到 `-o DIR`，
  默认是所有 MyGo 项目共用的按用户目录；不加 `-force` 时拒绝覆盖。设置 `MYGO_UPDATER_PRIVATE_KEY` 后，
  `mygo build` 为每个目标签名整个应用的归档和最多三个增量包；`update-<target>.json` 本身不签名。应用通过 HTTPS
  读取 GitHub 最新发布的清单，安装前校验大小与签名。Windows 把旧文件改名挪开（已加载的 DLL 可以改名）；
  macOS 替换整个 `.app`。更新需要对安装位置有写权限。
- **打包。** Windows：`.exe` 与按用户安装的 NSIS 安装包（`%LOCALAPPDATA%\Programs\<Name>`，不提权）。
  macOS：`.app` 与 `.dmg`，只能在 macOS 主机上签名。`resources/` 与 `resources/<goos>-<goarch>/` 下的文件随应用放在
  exe 旁或 `Contents/Resources` 中，运行时用 `App.Path(PathResources)` 找到。嵌套的 Mach-O 文件会用应用的身份重新签名；
  非 ad-hoc 身份会加上 `--options runtime --timestamp`（`.dmg` 也会加 `--timestamp`）。`macos.helperEntitlements`
  为嵌套代码单独指定 entitlements；`minimumSystemVersion` 默认为 12.0。
- **purego。** Windows 上用 `syscall.LoadLibrary` 加载库（purego 的 `Dlopen` 在那里不编译）；macOS 上用
  `purego.Dlopen`。回调永不释放（共享上限约 1000–2000 个），不能带浮点参数；在 Windows ARM64 上调用完全不能传浮点。
- **实测（S2，Windows ARM64，`spikes/s2-viewer`）。** 来自 Rust 库的 1920×1080 RGBA 帧经 `Bitmap.Update` 显示在 500 行列表旁：
  每秒显示 59–60 帧，MyGo 的帧统计显示受垂直同步约束的约 16 毫秒帧，构建与布局约 1 毫秒；画面显示约占一个核心的
  21–25 %（进程 31–37 % 减去测试图案的绘制）。

## EasyTier v2.7.1

- **来源。** 2026-10-06 的预发布版（最新稳定版：v2.6.4）。根目录许可证为 LGPL-3.0（没有“或更新版本”条款）。
  crates.io 上停在 2.0.3，因此按提交固定为 git 依赖（`0d9c52b169dc2112687ddefcf571cd01d383193c`）；它自己的若干依赖也是
  git 依赖。Edition 2024，rust-version 1.95。会移动的 `nightly` 标签不算发布。
- **构建。** 需要 `protoc`（构建脚本只在 Windows 上下载一个 x64 版本）；在 `aarch64-pc-windows-msvc` 上 `ring` 需要 clang；
  在 x86/x64 Windows 上 `thunk-rs` 会下载 VC-LTL/YY-Thunks，WinDivert 从 C 源码编译。`kcp` 功能需要 libclang。
  v2.7.0 只有启用 `faketcp` 时才链接 `Packet`。
- **功能开关。** TUN 是一个功能开关，可以不启用（上游没有在 Windows 与 macOS 上测试过不带 TUN 的构建）。
  不启用 `wireguard`、`aes-gcm` 或 `openssl-crypto` 时，网络加密会静默退化为 XOR。
- **嵌入 API。** `easytier::instance::factory::create_native_instance(TomlConfig)` →
  `start()` / `stop()`；`route_snapshots()`、`peer_snapshots()`、`node_snapshot()`、`add_connector()`。
  数据面：`data_plane_tcp_connect`、`data_plane_tcp_bind`、`data_plane_udp_bind` 返回虚拟网络上的 tokio 流
  （仅 IPv4，128 KiB 缓冲，smoltcp 不带拥塞控制）；`accept()` 给出对端的虚拟地址；节点的 IPv4 变化时流会关闭。
- **`no_tun` 入站。** 发往本节点虚拟 IPv4 的包在 smoltcp 中终止（16 KiB 窗口），再转发到 `127.0.0.1:<同一端口>`，
  因此除非用 `tcp_whitelist` / `udp_whitelist` 限制，本机所有回环服务都能被网络访问；应用看到的来源是 `127.0.0.1`。
  入站需要 IPv4（静态或 DHCP；存在对端路由后 DHCP 才分配）。
- **节点与路由。** 路由条目带有 `inst_id`（配置的 `instance_id`）、`hostname`（去掉控制字符，最多 32 个字符）、
  IPv4、NAT 类型、版本与功能标志；`peer_id` 每次运行都会变化。只列出可达的节点；不可达条目 90 秒后清除。
  没有可自由填写的元数据字段。
- **网络密钥。** 传统模式用名称 + 密钥的非密码学哈希检查成员身份（在首个握手中发送，也会发给公共服务器，
  因此弱密钥可被离线猜测），并且整个网络使用同一把静态 AES-128-GCM 密钥加密，没有前向保密。中继只转发密文。
  安全模式（每条链路 Noise）必须整个网络一致；普通公共服务器很可能拒绝它。
- **服务器 URL。**

| 协议 | 默认端口 | 说明 |
|---|---|---|
| `tcp`、`udp` | 11010 | |
| `wg` | 11011 | |
| `quic` | 11012 | |
| `faketcp` | 11013 | 需要 `faketcp` 功能 |
| `ws`、`wss` | 80、443 | |
| `http`、`https` | — | 仅作连接器：跟随重定向或读取 URL 列表 |
| `txt` | — | 仅作连接器：DNS TXT 记录中的 URL |
| `srv` | — | 仅作连接器：`_easytier._<proto>.<domain>` |

- **公共服务器。** 不属于网络 N 的公共服务器以 `PublicServer_…` 节点身份加入 N，始终中继 RPC，除非另行配置也会中继数据；
  N 中的节点会对所有可达但未直连的节点尝试 UDP 打洞。
- **直接连接。** 直连器只能连上列出了监听的对端：对 `0.0.0.0` 监听，它会依次尝试对端的各个网卡地址和公网地址，
  优先 `default_protocol` 的协议，其次 UDP。没有监听时只剩打洞，而打洞需要共用的路由器把设备的数据包转回它自己的
  网络，所以同一局域网中的两台设备走了中继（2026-10-18 所见）。配置的监听必须能绑定，否则实例的 `start()` 失败；
  `disable_p2p` 会双向停止直接连接（对端会遵守对方的这一标志）。
- **子进程。** 在 macOS 上，列举网卡时会通过 `tokio::process` 启动 `networksetup -listallhardwareports`
  （结果保留一分钟）。tokio 在它的第一个子进程时通过 signal-hook-registry 安装 SIGCHLD 处理器，不带 SA_ONSTACK，
  此后不再安装；在 Go 宿主中，子进程退出的信号若落在 Go 线程上，进程就会中止（"non-Go code set up signal
  handler without SA_ONSTACK flag"；2026-12-10 在 CI 的 macOS ABI 冒烟测试中所见）。Kyokai 在网络运行时启动时、
  任何节点之前自行安装该处理器并加上这个标志。
- **实测（S1，Windows ARM64，`spikes/s1-easytier`）。** 两个内嵌节点加一个原版 v2.7.0 `easytier-core`（也以外部网络公共服务器方式）：
  路由带有 `inst_id` 与 hostname；`data_plane_tcp_bind/connect` 经 tcp、udp、ws、quic、wg 连接器双向可用，`accept()` 给出对端虚拟地址；
  `tcp_whitelist` 拦截其他端口（表现为连接超时）且不影响出站；十次停止/启动无泄漏；无需管理员、无 TUN、无 `wintun`/`Packet.dll`。
  两个节点可以宣告同一个 `inst_id` 且都可路由，因此路由只是线索，绝不是身份。同机吞吐约 1 Gbit/s（中继）、1.4 Gbit/s（直连）。
  v2.7.0 中不可用的加密算法会报错，不会静默退化为 XOR。构建：`ring` 需要 PATH 中有 clang；未设 `PROTOC` 时会未经校验地自动下载 `protoc`；
  x64 上 `thunk-rs` 会下载 VC-LTL 并把程序改为链接 `msvcrt.dll`。此处未证实：UDP 打洞（本网络两端都是对称型 NAT）。
  也已经过一台运行稳定版 v2.6.4 的真实公共服务器验证（网络以外部网络方式承载；45 毫秒建立连接）。最小功能集无法解析 STUN 服务器
  （没有 TXT DNS 解析），而 NAT 探测与打洞需要它；`dns-resolver` 特性（hickory，不含 magic DNS 服务器）可恢复
  这一能力。`create_native_instance` 必须在 Tokio 运行时内调用（`Runtime::enter`）。EasyTier 无条件启用 `thunk-rs`
  的 `win7` 特性，所以只能替换、无法配置：Kyokai 用一个空操作 crate 替代它。EasyTier 的 crate 没有 license 字段（仓库
  为 LGPL-3.0），其固定版本让 hickory-proto 停在 0.25、zip 停在 8，这些安全公告记录在 `core/deny.toml` 中，并写明
  每条为何不适用。

## RustDesk 1.5.5

- **1.5.5 核对（2026-12-09 核实）。** 从 `1.5.4`（`244a2dc`）到 `1.5.5`（`c8fcee5`）的差异未改动任何复用文件。
- **1.5.4 核对（2026-12-08 核实）。** 已对照 RustDesk `1.5.4`（`244a2dc`）复核复用的 `scrap`（DXGI）、
  `enigo` 与编解码器源码，并在 `core/kyokai-core/src/input.rs` 中同步补充 `VK_RWIN`（`0x5B..=0x5D`）。

| 模块 | 许可状态 | Kyokai 的用法 |
|---|---|---|
| 仓库 | AGPL-3.0 | 复用的文件保留其声明 |
| `libs/scrap` | 上游 scrap 为 MIT；RustDesk 新增部分为 AGPL | Windows DXGI 采集器，解除耦合后复用 |
| `libs/enigo` | 来自上游 enigo 的 MIT 文件，含 RustDesk 的修改 | 虚拟桌面移动与扫描码逻辑 |
| `libs/clipboard` | AGPL，另含来自 FreeRDP 的 Apache-2.0 C 代码 | 不使用（基于 RDP 的文件复制） |
| `libs/hbb_common` | 没有许可授权 | 绝不复制 |
| `rustdesk-org/hwcodec` | 没有许可授权 | 绝不复制 |

- `libs/scrap` 引用了 `hbb_common` 与 `libs/base`，并读取 RustDesk 的配置存储，不能直接当作 crate 使用。
  Windows 采集为 DXGI 桌面复制，带 HDR 色调映射与 GDI 回退；旋转的屏幕经过 libyuv。macOS 采集为 CGDisplayStream，
  已在 macOS 15 SDK 中废弃，macOS 15 与 26 上有黑帧报告。
- 编解码：通过 vcpkg 的 libvpx（VP8/VP9）、aom（AV1）与 libyuv，另有基于 FFmpeg 的硬件编解码；Windows ARM64
  版本（自 1.4.8 起提供）只做软件编码。
- 上游 `enigo` 0.6.1（MIT）只把绝对移动换算到主显示器；RustDesk 的分支用 `MOUSEEVENTF_VIRTUALDESK` 覆盖整个虚拟桌面。
- macOS 权限：`CGPreflightScreenCaptureAccess` / `CGRequestScreenCaptureAccess`、`AXIsProcessTrustedWithOptions`、
  `IOHIDCheckAccess` / `IOHIDRequestAccess`。
- 没有 SYSTEM 服务时，RustDesk 无法采集 UAC 安全桌面或锁屏，向提权窗口发送的 `SendInput` 会被丢弃（UIPI）。
- **实测（S3-lite，Windows ARM64，`spikes/s3-capture`）。** 用一个小的替代模块（帧类型、纯 Rust 的旋转/镜像）取代 `hbb_common`、
  `base` 与 libyuv 并去掉 Magnification 模块后，`libs/scrap/src/dxgi` 中的 DXGI 采集器可以独立构建；它以约 60 fps 采集
  3840×2160 显示器。
- **屏幕静止时会超时。** `dxgi/mod.rs` 把 `AcquireNextFrame` 的 `DXGI_ERROR_WAIT_TIMEOUT` 报告为
  `io::ErrorKind::TimedOut`；scrap 自己对它的封装会把它变成 `WouldBlock`，单独引入的模块则不会。若把它当作显示器丢失，Windows
  被控端会在每个静止的帧周期拆掉采集、半秒后重新打开（0.1.0–0.3.2）。上游还会为每一帧新建一个暂存纹理。
- **Kyokai 中的编解码器。** 去掉对 `hbb_common`、protobuf 与 libyuv 的使用后，`libs/scrap/src/common/{vpxcodec,vpx,aom}.rs`
  可以独立构建（`core/third_party/rustdesk-codec`）；绑定使用 RustDesk 的头文件与 bindgen 设置，预先生成。RustDesk 把
  vcpkg 固定在 `9e593bb`（发布版 2026.07.29：libvpx 1.16.0、aom 3.13.3）；Kyokai 跟随更新的 2026.10.16（`5d4a3dc`：libvpx 1.16.0、aom 3.15.2、Opus 1.6.1，2026-10-21 核实）。依赖的约定：libvpx 与 libaom 每次调用
  都可强制关键帧（`VPX_EFLAG_FORCE_KF`、`AOM_EFLAG_FORCE_KF`）；`vpx_codec_enc_config_set` 可改变运行中编码器的码率；
  不做前瞻时（`g_lag_in_frames` 为 0，Kyokai 为 libvpx 设置它；libaom 的实时用法本就如此），两者每幅画面输出一帧或丢弃它，
  因此无需冲刷；VP9 profile 1 与 AV1 profile 1 接受 I444 输入，其解码器按格式报告 I444 画面。vcpkg 把 Windows ARM64 的
  aom 构建为通用 C 代码（`AOM_TARGET_CPU=generic`），Windows ARM64 的 libvpx 不含 SVE。


## OpenAI 电脑操作

2026-10-16 依据 computer use 指南与 openai-python 的类型定义核实。

- Responses API，`tools: [{"type": "computer"}]`（没有其他字段）。指南中点名的模型：computer 工具用 `gpt-6.1-sol`；
  `gpt-6-astra` 更推荐代码执行，Kyokai 不使用。`computer-use-preview` 仍供旧集成使用。
- 输出项 `computer_call`：`id`、`call_id`、`status`、`pending_safety_checks`（`id`、`code`、`message`），以及有序的
  `actions` 列表（另有旧式的单个 `action`）。
- 动作：`click`（`button`：left、right、wheel、back、forward；`x`、`y`；可选 `keys`）、`double_click`（`x`、`y`、`keys`）、
  `drag`（点组成的 `path`、`keys`）、`keypress`（`keys`）、`move`（`x`、`y`、`keys`）、`screenshot`、`scroll`
  （`x`、`y`、`scroll_x`、`scroll_y`、`keys`）、`type`（`text`）、`wait`。
- 回复为 `computer_call_output`，带 `call_id`、`output: {type: "computer_screenshot", image_url: "data:image/png;base64,…"}`，
  批准后还有 `acknowledged_safety_checks`；请求带上 `previous_response_id`。坐标位于截图的像素空间；截图缩小后，
  坐标需要换算回去。

## Claude 电脑操作

2026-10-16 依据 Anthropic 的 computer use 文档与 API 参考核实。

- 工具项 `{"type": "computer_toolset_20260801"}`：在 Claude API 上正式可用，无需 beta 头，没有 `name` 也没有显示尺寸；
  可选的 `configs` 用来关闭成员（17 个默认全开）；不能与 `computer_20251124` 出现在同一请求中。Claude Opus 5.5 与
  Sonnet 5.5 在 Claude API 上只接受该 toolset。支持的模型：Fable 5.1、Fable 5、Opus 5.5、Opus 5、Sonnet 5.5、
  Sonnet 5、Opus 4.8、Haiku 5.5。
- 调用是 `tool_use` 块，其 `name` 即成员名，带 `"toolset_name": "computer"`；一轮可以有多个，按顺序执行。每个块在下一条
  用户消息中对应一个 `tool_result`，并都回显 `"toolset_name": "computer"`；第一次失败之后的其余块以 `is_error`
  （“Not executed …”）作答。`screenshot` 与 `zoom` 返回图片，`cursor_position` 返回文本，其余返回简短的 `OK`。

| 成员 | 输入 |
|---|---|
| `screenshot`、`cursor_position`、`left_mouse_down`、`left_mouse_up` | 无 |
| `zoom` | `region` `[x0, y0, x1, y1]` |
| `left_click`、`right_click`、`middle_click`、`double_click`、`triple_click` | 可选 `coordinate` `[x, y]`，可选修饰键 `text`（`shift`、`ctrl`、`alt`、`super`，以 `+` 连接） |
| `left_click_drag` | `start_coordinate`、`coordinate`，可选 `text` |
| `mouse_move` | `coordinate` |
| `scroll` | `scroll_direction`（up、down、left、right）、`scroll_amount`，可选 `coordinate`、`text` |
| `type` | `text` |
| `key` | `text`（`Return`、`ctrl+s`、`alt+Tab`），可选 `repeat` 1–100 |
| `hold_key` | `text`、`duration` 秒，最多 300 |
| `wait` | `duration` 秒，最多 300 |

- 坐标位于所返回完整截图的像素空间，`zoom` 之后也是如此。图片：长边最多 2576 像素、约 3.75 MP，API 不会替你缩小；
  一个请求中超过 20 张图片后，每边最多 2000 像素。建议约 1280×720 到 1366×768；macOS Retina 截图要缩小，或把坐标减半。
- 历史只能追加：修改或删除较早的轮次（例如裁掉旧截图）会使之后的思考块失效，新账号上会被拒绝；用服务端清除工具结果
  （`context-management-2025-06-27`）或压缩来控制上下文。
- Claude Opus 5.5：自适应思考无法关闭，effort 默认为 `medium`，强制 `tool_choice` 返回 400，拒绝以
  `stop_reason: "refusal"` 和 `stop_details` 返回；服务端回退（`server-side-fallback-2026-07-01`、`fallbacks: "default"`）
  会换模型重试。工具调用之间的进度说明以 `thinking` 块返回，用 `thinking.display: "updates"`
  （`thinking-display-updates-2026-08-18`）即可读取。
- 分类器会扫描返回的截图以发现提示注入，并引导模型向用户确认；Anthropic 仍要求对有后果的操作进行人工确认。
- **实测（S4，`spikes/s4-providers`）。** 用 `claude-opus-5-5` 完成一次真实的两轮往返：第 1 轮针对合成的 1280×720 截图返回三个批量成员
  （`left_click`、`wait`、`screenshot`）；我们带第二张截图的 `tool_result` 被接受，第 2 轮以 `end_turn` 结束任务。两次请求都带上
  `fallbacks: "default"` 与两个 beta 头且无报错。
- **实测（核心的运行时，2026-10-17）。** 经产品自己的客户端完成同样的往返，同时带上 `context_management`（`clear_tool_uses_20250919`）
  与 `context-management-2025-06-27` beta；请求被接受，任务在三个操作后结束。

## NanoKVM USB

在 USB2 款上（2026-10-30）对照 `sipeed/NanoKVM-USB` `1d1dd5e` 检查：

- 设备自带的集线器后有两个 USB 功能：一块 UVC 采集卡（MacroSilicon，`345f:2131`；其他型号为 `345f` 的其他产品）与一颗 CH340
  串口芯片（`1a86:7523`）。
- 采集卡以 MJPEG 给出全速画面（1920×1080 最高 50 fps，2560×1440 为 30，1280×720 为 60）；YUYV 在 1080p 时只有 10 fps。刚打开后的
  最初几帧可能被截断（没有 EOI）；JPEG 带有自己的霍夫曼表。macOS 上 UVC 的型号 ID 以十进制给出厂商（`VendorID_13407`）。
- 串口为 57,600 波特，8N1。命令帧为 `57 AB`、地址 0、命令、数据长度、数据，以及之前所有字节之和的低字节。GET_INFO（`0x01`）以 `0x81`
  答复固件版本（`0x30` 加上 1.0 之上的十分位）、被控机的 USB 是否已连接以及指示灯（位 0 Num、1 Caps、2 Scroll）；键盘（`0x02`）接受 8 字节
  的引导报告；绝对指针（`0x04`）接受 `02`、按键、小端的 x 与 y（0–4095）以及滚轮；设备对每条命令都有应答（`0x80` | 命令），官方应用从不等待它。

## VA-API（cros-codecs 0.0.6）

在这台 Debian 电脑的 Intel GPU 上核对（2026-10-30，`intel-media-va-driver-non-free` 25.2.3）：

- `cros-codecs` 是为 ChromeOS 写的：它的帧用 minigbm 的视频用途标志从 GBM 分配，而 Mesa 的 GBM
  无论用什么标志都不分配 NV12 缓冲区，所以它的 `GbmVideoFrame` 和解码器（只解码进这样的帧，其表面不公开）
  在桌面上都不能用。Kyokai 的编码器给它一种自己的帧类型，表面由驱动分配。
- 它的 H.264 编码器唯一公开的构造函数接受 `VideoFrame` 输入；每个输入变成一个表面，编码器用后销毁。
- 带 `force_keyframe` 的帧给出的是不是 IDR 的 I 帧（低延迟预测器只在周期开始时传 “IDR”），解码器
  无法从那里开始。
- 用新的码率控制调用 `tune` 会开始新的序列：下一个 P 帧再次带上参数集；别的不变。
- 恒定码率下量化参数由驱动决定，最高到 51，除非 `max_quality` 给它设上限；在这里低功耗入口点拒绝
  恒定码率。
- `cros-libva` 有 HEVC 编码参数类型，但没有打包头缓冲区，且显示句柄不公开，所以 Kyokai 的 HEVC 编码器
  在自己的显示上使用它的原始绑定（`vaCreateBuffer` 等）。Intel 的驱动要有 VPS、SPS、PPS 的打包头（类型 1）
  和每个切片的打包头（类型 3）才编码 HEVC 切片；打包头的类型是 `VAEncPackedHeaderTypeHEVC`，不是配置里的
  `VA_ENC_PACKED_HEADER_*` 位（切片的位是 4，而类型 4 是原始数据）：没有切片头时视频引擎会卡死，编码
  缓冲区报告编码错误。
- 在这块 Gen 9 GPU 上驱动既不报告 HEVC 块尺寸也不报告特性；FFmpeg 的选择可用：编码树块 32 到 8，变换
  4 到 32、深度 3，开启 AMP，不用 SAO 和时域运动矢量预测，P 切片的参考帧标记为 `RPS_ST_CURR_BEFORE`，
  同位索引 255；FFmpeg 的编码缓冲区大小为 3 × 宽 × 高 + 64 KB。
- 解码进 Kyokai 自己的内存（`USER_PTR` 表面）：驱动接受，但不管要求的线性行距，写入的都是它的 Y 平铺布局。

## FFmpeg（libavcodec）

系统的 libavcodec，在 Linux 上运行时加载（`ff.rs`；按 FFmpeg 7.1 的头文件核对，2026-10-30）：

- `AVFrame` 以 `data[8]`、`linesize[8]`、`extended_data`、`width`、`height`、`nb_samples`、`format`
  开头（64 位上偏移为 0、64、96、104、108、112、116），`AVPacket` 以 `buf`、`pts`、`dts`、`data`、`size`
  开头（`data` 在 24，`size` 在 32），自 FFmpeg 2 起未变，所以同一布局适用于 libavcodec 58 到 62。
- `AV_CODEC_ID_H264` 为 27，`AV_CODEC_ID_HEVC` 为 173，`AV_PIX_FMT_YUV420P` 为 0，`YUVJ420P` 为 12；
  数据包的数据之后需要 64 个零字节；在 libavcodec 的句柄上 `dlsym` 也能找到 libavutil 的函数。
- 上下文默认单线程（没有帧延迟）；`flags=+low_delay` 让 H.264 每进一帧就出一帧。

## 操作系统

- **macOS：** 自 Sequoia 起，不经系统选择器采集屏幕的应用每月需要重新确认；可以免除此事的
  “Persistent Content Capture” entitlement 需要 Apple 批准。隐私授权跟随代码签名：ad-hoc 签名每次构建都会变化。
  连接本地网络中设备的进程需要“本地网络”权限（为该进程所属的应用询问一次；root 守护进程不会被询问）。
  ScreenCaptureKit 通过内容过滤器排除窗口；窗口的共享类型并不决定 Kyokai 自己的采集能看到什么。
- **VideoToolbox：** 所有 Mac 都有 H.264；HEVC 的编码与解码由 Apple 芯片的媒体引擎完成；`VTCopyVideoEncoderList`
  列出硬件编码器，`VTIsHardwareDecodeSupported` 说明硬件解码器。会话使用带长度前缀的单元，参数集放在格式描述里；
  不带异步标志的解压会话会在 `DecodeFrame` 返回前调用输出回调，`CompleteFrames` 会等到某一时间之前的帧完成。
  Kyokai 交给它 NV12 并取回 NV12，所以颜色不取决于由哪一方的系统转换（始终是 BT.601 有限范围）。
- **Windows：** 普通用户进程只能采集和控制普通桌面；提权窗口（UIPI）、UAC 安全桌面与锁屏需要 SYSTEM 进程。
