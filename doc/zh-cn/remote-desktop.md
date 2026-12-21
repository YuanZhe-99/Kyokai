# 远程桌面

本文档说明 Kyokai 如何完成远程桌面的采集、编码、传输、解码、显示与输入控制，以及声音、防休眠、剪贴板与文件传输、被控端实时状态和各操作系统实现细节。

## 视频

### 流水线各阶段

| 阶段 | 所在位置 | 实现 |
|---|---|---|
| **采集** | 被控端引擎 / 代理 | **Windows**：RustDesk DXGI 桌面复制（`core/third_party/rustdesk-dxgi`），在无法打开桌面复制时自动回退 GDI（UAC 切换等瞬断场景每 2 秒重试 DXGI）。**macOS**：ScreenCaptureKit 按物理像素采集。**Linux**：X11 MIT-SHM 根窗口采集或 Wayland 经 XDG Desktop Portal 的 PipeWire 流。静止画面不产出帧，且不视为显示器丢失。 |
| **缩放与色彩转换** | 被控端引擎 / 代理 | Windows DXGI 使用 4 抽头双线性 GPU 着色器（`dxgi/scale.rs`，4K → 1080p 精确 2×2 平均）并完成 GPU 旋转，每个尺寸复用单个暂存纹理；macOS 由 ScreenCaptureKit 在 GPU 缩放；GDI/CPU 画面使用缓存最近邻缩放。`BGRA → NV12` 每次处理两行并内置位精确的 `aarch64` NEON 加速路径；`libvpx`/`libaom` 使用平面 I420 或 I444（BT.601 有限范围）。画面运动停止 250 ms 且发送队列有余量时补发一帧非关键 P 帧以锐化文字边缘。 |
| **硬件编码** | 被控端引擎 / 代理 | **Windows**：Media Foundation H.264/HEVC/VP9（异步 GPU 编码器经前 30 帧黑屏探测确认可用，否则回退软件编码或其他编码；低延迟 CBR、量化上限 38、无 B 帧、`CODECAPI_AVScenarioInfo` 显示远程场景、GOP 65,535 仅按需发关键帧、复用输入/输出采样池零逐帧分配）。**macOS**：VideoToolbox 硬件 H.264/HEVC（`vt.rs`，实时模式、无重排、1 秒 1.5× 峰值上限、NV12 像素缓冲池、输出 Annex B）。**Linux**：VA-API H.264（`cros-codecs`）与 HEVC（`va/hevc.rs` 直接调用 `libva` 并手写打包 VPS/SPS/PPS 与条带头），CBR 量化上限 38。 |
| **软件编码** | 被控端引擎 / 代理 | 基于 `core/third_party/rustdesk-codec` 的 `libvpx`（`vp9-sw`、`vp8`）与 `libaom`（`av1`）：实时 CBR、零前瞻延迟、仅按需关键帧；VP9 Profile 1 与 AV1 Profile 1 支持 4:4:4 全彩。 |
| **传输与平滑发送** | 被控端会话 | 2–64 KiB 加密分块（`chunk_plaintext_size`），通过 QUIC-BBR、KCP-Turbo 或拥塞期 1.25× 平滑节拍的 TCP 发送（控制消息优先）。`DeliveryControl` 依据 `received` / `0x0A` 累计确认约束在途帧数、字节数与帧龄。直接采集持 1 帧缓冲，特权助手通道持 4 帧缓冲。`SessionDiag` 每 100 ms 采样写入 8 秒环形缓冲，对 ≥ 200 ms 卡顿归类且不记录用户内容。 |
| **转发队列** | 控制端引擎 | 收到最后一块即触发累计确认（早于界面读取）。执行 `MAX_FRAME_BYTES`（32 MiB − 64 B）、多流共享 48 MiB 重组上限以及每流最多 48 帧（`media::PROD_KEEP_FRAMES`）且总计 64 MiB（`MAX_QUEUE_BYTES`）的队列上限。若单流至少 3 帧在本地到达跨度超过 200 ms，则请求关键帧（每流 ≤ 1 次/秒）；溢出时保留最新关键帧并跳过旧依赖帧。 |
| **解码与转换** | 图形界面（`kyokai_core`） | Windows Media Foundation（D3D11 HEVC/H.264 硬件，VP9 软件）、macOS VideoToolbox、Linux 系统 FFmpeg（`libavcodec` 58–62）、Android NDK `AMediaCodec`，加上 `libvpx`/`libaom` 软件解码与 NanoKVM `zune-jpeg`。后面已有更新帧等待时仅解码不转像素（`core.Skip`，零缓冲分配）。满尺寸偶数维 4:2:0 YUV 流直接解为紧凑 NV12 供 `Bitmap.UpdateYUV` 绘制；`raw-rgba` 与 `mjpeg` 直接转 RGBA；半尺寸缩放折叠在 `convert.rs` 内完成。 |
| **呈现** | 图形界面 | 每块显示器按格式惰性分配 3 个位图槽位（显示中、待主线程提交、解码写入中）。解码永不阻塞于绘制；隐藏超过 2 秒的桌面小窗自动将请求帧率降至 2 fps（不改用户上限），切回前台立刻恢复满帧率并请求关键帧。 |

### 编码器容错与画面恢复

- **硬件编码器生命周期**：硬件编码器运行出错或喂帧 2 秒无输出（部分 GPU 在熄屏期间静默）时，立即结束当前采集源并由会话恢复新建源——显示器点亮后重新尝试硬件编码，硬件仍不可用时选用安全的自动软件分辨率并在下一条 `video-start` 中如实上报编码器。Windows 仅在系统报告显示器点亮后才启用 GPU 编码（先尝试唤醒熄屏最多 2 秒）。
- **被控端恢复阶梯**：遇到帧流中断、打开失败、应发画面超 5 秒未产出（不含已满窗口等待确认）或 `recovery` 查看器报告 `no-picture` 满 5 秒时，异步依次推进：立即重开 → 2 秒后重开 → 切换下一共同编码（60 秒无异常后最多尝试切回首选编码 2 次）→ 发送带结构化原因（`asleep`、`no-display`、`agent`、`no-encoder`、`no-codec`、`cannot-capture`、`nanokvm`）的 `raw-rgba` 占位画面，并按 2 s、4 s、8 s 及每 10 s 持续重试采集。已有在途未确认关键帧时不重复响应关键帧请求。桌面切换（锁屏、登录、UAC）时，助手代理自动切到新活动输入桌面（静止锁屏期短暂使用 GDI 并每 2 秒重试 DXGI）。
- **查看器看门狗**：被控端上报正在发帧但 2 秒无新解码画面时提示**正在恢复画面…**并请求关键帧；5 秒发送 `no-picture`；10 秒（或遇到不可恢复占位）提供**重新连接**。

### 编码选择、硬件开关与全彩（4:4:4）

收到控制端 `codecs` 列表后（首次启动最多等 1 秒），被控端按优先级下发 `codec-offer`：硬件 HEVC（被控端有空闲硬件 HEVC 编码且控制端支持硬件解码）→ 硬件 H.264 / Media Foundation VP9 → 软件 VP9（`vp9-sw`）、AV1、VP8。

- 在**画质 › 编码**中手动指定编码会将其置顶同时保留其余回退项。
- 关闭**硬件编解码**会重新发送仅含软件编码（`vp9-sw`、`av1`、`vp8` 及 NanoKVM `mjpeg`）的 `codecs`，用于规避异常显卡驱动。
- 开启**全彩（4:4:4）**优先使用支持 4:4:4 的软件 VP9 与 AV1（逐像素保留色度，使彩色细字锐利清晰）。
- Windows 控制端仅通过 Direct3D 11 硬件解码 HEVC，避免软件解码器对硬件分块（tile）码流无输出。

### 多显示器与远程光标

- **独立小窗与跨窗拖拽**：多屏被控端主屏排在首位。从显示器菜单打开其他屏幕会建立独立会话（防止重复打开同一屏幕）。桌面端协商 `multi-display` 后，在同一主机的不同小窗间拖拽窗口或选区会由起始会话接续并附带目标屏幕编号。
- **同屏画布与 Profile**：**全部显示器**与**选择与排布显示器…**在单会话内复用最多 6 块屏幕（`displays-watch`、`0x06` 分块），支持**跟随被控端**、**横向并排**、**纵向堆叠**、**网格**、自由拖拽对齐/留缝以及可复用的**多显示器 Profile**（[gui.md](gui.md#连接)）。
- **光标指示环**：因 DXGI 与 ScreenCaptureKit 默认不含鼠标指针，被控端以最高 60 Hz 发送 `cursor` 坐标，控制端绘制可穿透点击的小圆环，即使被控端系统隐藏了鼠标也能看清落点。

## 画质与带宽

被控端结合 RustDesk `VideoQoS`（`MAX_FPS = 240`）与 `video::DeliveryControl` 进行自适应控制：

- **自适应码率与帧率**：每秒发送 RTT 探测（`test-delay`）并结合累计帧确认估算有效净吞吐与超额排队延迟。持续排队或确认滞后时单步最多降码率 25%（80 ms 与 1 s 检查共享每轮一次降幅），并在带宽紧张时降低帧率以保证单帧清晰度；及时干净的确认会稳步恢复码率，路径切换立即清空旧路径延迟样本；静止桌面低流量不会拉低平滑速率。
- **码率缩放与预算**：以 RustDesk 按分辨率的基础码率乘以画质系数起步，超过 30 fps 按次线性放大（`video::bitrate_kbps_for_fps`，240 fps 最高 2×），对硬件 H.264/HEVC 低码段加权并限制 VBV 突发，单流上限 **150 Mbit/s**。同时观看 `N` 块屏幕时总码率上限为最大单流的 `1.8×`（单流下限 250 kbit/s），正在接收输入的屏幕享有 `1.5×` 权重。
- **预设与上限**：
  - **更流畅**（系数 `0.5`）：优先帧率；单屏且**分辨率 › 自动**遇到持续 8 秒拥塞时可逐级降至 `2160 → 1440 → 1080 → 720`，恢复通畅 20 秒后逐步升回起始尺寸。
  - **均衡**（系数 `0.67`，1080p 约 1.4 Mbit/s）与**更清晰**（系数 `1.5`）：**自动**模式下保持原生尺寸，拥塞时以帧率换取清晰度。**更清晰**配合**编码 › 自动**优先选用软件 AV1、其次软件 VP9（遵循 4:4:4 设置）。
  - **自定义**：RustDesk 百分比 `10%–2000%`（系数 `百分比 × 2 / 100`，钳制 `0.2..=40`）。
  - **帧率上限**：`5, 10, 15, 20, 24, 30, 45, 60, 90, 120, 144, 240` fps（默认 30 fps）。发生输入且延迟 < 100 ms、排队 < 35 ms、视频积压 < 256 KiB 时，2 秒内主动提频至上限。控制端解码跟不上时也会按实测解码速率的约 90% 自动调低请求帧率。
- **分辨率上限**：`auto`、`native`、`2160`、`1440`、`1080`、`720`（约束短边上限，保持原纵横比至多 `32:9`，绝不放大）。
- **动态分辨率与 macOS 虚拟视网膜显示器（`dynamic-display`）**：Windows（`CDS_FULLSCREEN`）与 macOS 被控端接受拥有 `control-input` 权限的 `display-config`。macOS 启用**虚拟视网膜显示器**时创建进程内 `CGVirtualDisplay`（"Kyokai Retina Display"，`scale >= 125` 时启用 2× HiDPI，无头 Mac 自动创建 `2880×1800 @ 2×`），由短生命周期子进程 `kyokai-svc display-mode`（`display.select`）选定精确 2× 点数模式并将物理主屏镜像其上，同时将 `auto` 画面提升至 `native` 以 1:1 传输视网膜像素。助手模式通过会话代理转发显示切换；还原或结束会话时解除镜像并销毁虚拟显示器。

## 声音

会话具备 `hear-sound` 且控制端开启**声音**时，被控端采集系统输出或指定输入设备（**设置 › 访问 › 共享的声音**，`sound.source` 支持热切换）：

- **Windows**：默认输出设备的 WASAPI 回环采集（默认设备切换时自动重开，仅在连续 ≥ 4 个空周期即 ≥ 80 ms 无包后才补静音以触发静音门控，杜绝卡顿爆音）或选定录音设备，兼容 32 位浮点及 16/24/32 位整型 PCM。
- **macOS**：仅采集音频的 ScreenCaptureKit 流（排除 Kyokai 自身声音，由屏幕录制权限覆盖，休眠后每 2 秒自动重连），或 Core Audio 录音队列（请求麦克风权限）。
- **Linux**：PipeWire 默认输出监视器（`stream.capture.sink`）或选定 `Audio/Source` 节点（`target.object`），直接输出 48 kHz 立体声浮点。

音频统一重采样为 48 kHz 立体声，以 96 kbit/s 低延迟 Opus 编码为 10 ms 数据包（`0x04` 帧，连续静音 500 ms 停发），优先于视频分块发送（被控端队列上限 500 ms、控制端 200 ms），在控制端经自适应抖动缓冲播放（初始 80 ms，欠载每次 +40 ms 至多 400 ms，每 10 秒稳定 −10 ms 至低 40 ms，超目标 60 ms 裁剪最旧包）。

## 输入

远程输入需要 `control-input` 并在两端双重校验。

- **控制链路活性**：输入活性严格取决于确认的控制消息往返（持续收到的画面、声音或光标不代表反向控制通畅）。若被控端持续发帧但控制回包超 1.5 秒未达，或会话正在重连/队列满，`kyokai_media_write` 暂停输入（路径胶囊亮红显示**已暂停**）并丢弃过期移动、点击、按键与文本。
- **零卡键、绝不重放**：释放事件永不丢弃——引擎跟踪当前按下的键与鼠标按键，链路恢复后发送 `{"kind": "sync", held}`（`input-sync`，或面向旧对端补发释放）对齐状态。重连期间积压的输入全部丢弃且永不重放；会话结束时自动释放全部按下状态。
- **事件类型**：指针移动（合并至 ≤ 125 Hz / 8 ms，点击前先发待发移动）、当前屏幕相对坐标（开启**相对鼠标（3D 游戏）**时通过 `kyokai_pointer_grab`/`kyokai_pointer_read` 发送原始像素位移）、滚轮/触控板滚动、带 `caps`/`num` 锁状态的 Set-1 扫描码（映射/翻译）、Unicode 文本（翻译/传统）及具名按键（传统）。
- **Kyokai 窗口保护**：Windows（带 `dwExtraInfo` 标记的 `SendInput`）、macOS（HID 级 Core Graphics 事件）与 Linux（X11 XTest / Wayland RemoteDesktop 门户）均会丢弃落入 Kyokai 自身窗口的指针按下与按键，除非用户关闭了**在屏幕采集中隐藏 Kyokai** 且当前无待处理连接请求；释放事件始终放行。

### 键盘模式

| 模式 | 控制端行为 | 被控端行为 |
|---|---|---|
| **映射**（默认） | 原生抓取（Windows 底层钩子、macOS 需辅助功能的 `CGEventTap`、Linux GTK 4 捕获控制器 + X11 `XGrabKeyboard` / Wayland 快捷键抑制）在指针位于小窗且窗口激活时按物理扫描码截获全部按键 | 按扫描码注入，由被控端自身键盘布局、中文/日文输入法及系统快捷键（`Win`、`Alt+Tab`、`Cmd+Tab`）直接处理 |
| **翻译** | 可打印字符交由本机键盘布局生成 Unicode 文本发送；快捷键、方向键与修饰键按扫描码发送 | 文本按 Unicode 键入，其余按键与快捷键按扫描码注入 |
| **传统** | 仅使用常规图形界面按键与文本事件，不启用底层抓取 | 具名按键（附带修饰键）与 Unicode 文本 |

- **指针跟随与防卡死**：指针停留在活动桌面/RDP/VNC 小窗任意区域（标题栏、控制栏、剪贴板面板或画面）时生效；打开菜单、选择器、搜索面板、设置或链路停顿（暂停 > 500 ms / 无帧 3 秒）时自动让开；若界面停止读取超 1 秒自动释放抓取，绝不困住本机键盘。
- **抓取自愈与双点状态**：查看器每秒查询两次 `kyokai_keyboard_state`，在系统静默关闭抓取（如 macOS Secure Event Input、Windows 钩子超时或 X11 抢占）后自动续期；任何漏过抓取的按键自动以传统模式补发而不丢失。控制栏键盘图标下两颗状态点分别指示抓取持有与按键到达状态（异常时第二颗变琥珀色并给出悬停说明）。
- **输入法与键位交换**：焦点位于远程画面时自动暂停本机输入法（`InputMethod(false)`），失焦即恢复。macOS 与 Windows/Linux 之间默认开启**交换 Ctrl 与 Cmd**（NanoKVM 小窗亦可独立开关）。键入字母或小键盘按键前自动同步 Caps Lock 与 Num Lock。

### 会话操作

Windows 被控端在具备 `control-input` 时提供以下会话操作：

| 操作 | 被控端执行方式 |
|---|---|
| **锁屏** | 在用户控制台会话调用 `LockWorkStation` |
| **会话结束后锁屏** | 发送 `lock-after`，会话无论正常关闭或掉线结束均自动锁屏 |
| **Ctrl+Alt+Del** | 仅特权助手模式：以 `SYSTEM` 调用 `SendSAS`（仅在调用瞬间临时开启 `SoftwareSASGeneration` 并立即还原） |
| **屏蔽对方键鼠** | 安装底层钩子屏蔽本机物理键鼠并放行 Kyokai 标记输入；按 `Ctrl+Alt+Shift+Esc`、`Ctrl+Alt+Del` 或结束会话立即解除 |
| **隐私模式** | 在虚拟桌面上覆盖全屏黑色可穿透顶层窗口（`WDA_EXCLUDEFROMCAPTURE` 排除在采集之外）并屏蔽本地键鼠；解除方式同上 |

macOS 与 Linux 被控端不提供系统级键鼠屏蔽、隐私模式与 `Ctrl+Alt+Del`（通过 `actions` 如实上报，查看器仅显示可用操作）。

## 防休眠与唤醒

- **保持唤醒**：活动桌面与服务隧道会话期间持有系统防休眠与防熄屏断言（Windows 电源请求及会话代理显示请求、macOS `IOPMAssertion`、Linux `logind` `sleep:idle` 与 `org.freedesktop.ScreenSaver` 抑制），并在流传输期间关闭系统降频节能（Windows 退出 `EcoQoS`、macOS 持有用户交互式 `NSProcessInfo` 活动）。
- **唤醒熄屏**：显示器熄灭或 1 秒无画面时自动唤醒（每 5 秒至多一次：Windows 在活动输入桌面调用 `SetThreadExecutionState(ES_DISPLAY_REQUIRED)` 加 1 像素标记微移；macOS 调用 `IOPMAssertionDeclareUserActivity`；Linux X11 唤醒 DPMS 并重置屏保）。查看器在收到熄屏状态时亦显示**唤醒它**（`wake`）。已进入睡眠或休眠的电脑已离线，需依靠 Kyokai 之外的 Wake-on-LAN 或硬件方案唤醒。

## 剪贴板

- **有序且不阻塞会话**：拥有 `clipboard` 权限时，两端每 200 ms 轮询系统剪贴板并在收到对端数据时立刻唤醒（通过 `clipboard::one` 串行调用系统接口，防止 AppKit 多会话并发崩溃）。图片编解码在会话主循环之外异步执行，每个方向至多 1 个执行中任务与 1 个待处理最新任务，新复制自动覆盖排队中的旧图。
- **前台小窗作用域与暂停**：多小窗桌面控制端仅允许当前前台小窗参与剪贴板交换（`clipboard-use` `{share, front}`）；小窗在后台时本机所复制的内容切回前台后发出，后台期间收到的远端复制直接丢弃。小窗退到后台会取消活动文件传输、作废排队写入与入站图片，并将已开始的多分片文档按序收完后丢弃。关闭共享会暂停轮询并清空待发任务，重新开启时刷新基线。
- **格式与安全约束**：支持 UTF-8 文本（≤ 1 MiB，JSON 上限 4 MiB）与 PNG 图片（线缆 ≤ 3 MiB / 3840×2160；本地至多 32 MiB / 6400 万像素截图自动缩放重压适配）。Windows 支持 `PNG`、`CF_DIBV5`、`CF_DIB`；macOS 通过 `NSBitmapImageRep` 转换 TIFF/JPEG/HEIC 并同时写入 `public.png` 与 `public.tiff`；Linux 依次支持 GNOME Wayland 门户 `org.freedesktop.portal.Clipboard`、KDE/wlroots `ext-data-control`/`wlr-data-control` 及 X11 64 KiB `INCR` 分块传输；Android 单次打开图片 URI（≤ 32 MiB / 6400 万像素）并缩放至[本地 API](architecture.md#本地-api) 上限内。未授予 `files` 时自动忽略文件列表格式以免遮蔽同时携带文件 URL 的截图。敏感复制受 `clipboard.mine` 确认保护（[security.md](security.md#剪贴板)）。
- **查看器历史**：控制端引擎经包 `13` 推送传输记录至仅存于内存的剪贴板面板（最多 30 条，关窗清除）。在 64 MiB 控制端队列承压时，新音频或剪贴板记录可替换同类旧项。

### 文件传输

拥有独立 `files` 权限时，一端复制的文件与文件夹（上限 1,000 项、1 GiB）会立即以 64 KiB 分片流式发送（遍历目录、跳过符号链接与挂载点、读取期间复核文件身份），接收端写入会话专属隔离目录（Windows `%TEMP%\Kyokai\<random>`、macOS/Linux 用户缓存下 `0700` 目录、Android 应用缓存）并在全部到达后写入系统剪贴板供直接粘贴（本地单调序号防止迟到旧任务覆盖新批次）。新批次完成后删除旧目录，会话关闭即删除会话目录（已粘贴到目标位置的文件不受影响）。Android 在历史面板提供**保存**与**分享**。Windows 助手模拟控制台用户读写文件；macOS 与 Linux root 助手禁用文件共享。

## 被控端实时状态

持有有效密码或密钥的控制端可通过 `see-status` 静默监测支持 `status` 的已知主机（不弹窗、每被控端最多 16 个查看者、不阻止休眠）。被控端每 2 秒采样一次（全部查看者请求 `slow` 时每 5 秒）：

| 字段 | Windows | macOS | Linux |
|---|---|---|---|
| `cpu` `{usage, cores, user, system}` | `GetSystemTimes` | `host_statistics`（`HOST_CPU_LOAD_INFO`） | `/proc/stat` |
| `memory` `{used, total}` | `GlobalMemoryStatusEx` | `hw.memsize` + `host_statistics64` | `/proc/meminfo`（`MemTotal − MemAvailable`） |
| `gpu` `{usage}` 或 null | PDH 3D 引擎占用率 | 最忙 `IOAccelerator` 利用率 | `null` |
| `disk` `{used, total}` | 系统盘 | 数据卷 | 主目录文件系统（`statvfs`） |
| `disk_io` `{read_bps, write_bps}` 或 null | PDH `PhysicalDisk(_Total)` | `IOBlockStorageDriver` 统计 | `null` |
| `net` `{rx_bps, tx_bps, rx_total, tx_total}` | `GetIfTable2`（启用硬件网卡） | `getifaddrs`（非回环启用网卡） | `/proc/net/dev`（sysfs 物理网卡） |
| `battery` `{percent, charging}` 或 null | `GetSystemPowerStatus` | IOKit 电源信息 | `/sys/class/power_supply` |
| `uptime_s`、`at` | `GetTickCount64` + 系统时钟 | `kern.boottime` + 系统时钟 | `/proc/uptime` + 系统时钟 |
| `services` / `offers` | 每 30 秒探测回环服务端口与密码授权集 | 同左 | 同左 |

图形界面维护 30 秒查看租约（`watch.set`，最多 8 台设备，主窗口或状态小窗打开期间每 10 秒续期；主页隐藏时降为慢速）。断线重试从 10 秒退避至 5 分钟（遇 `rate-limited` 等待 10 分钟，密码被拒则停看）。每条采样记录控制端接收时间戳，超过 6 秒变暗、超过 60 秒清除。

## macOS

| 子系统 | 实现说明 |
|---|---|
| **隐私权限** | 屏幕录制（画面与系统声音）、辅助功能 / 设备控制与数据访问（输入与 `CGEventTap` 键盘抓取）、麦克风（可选录音输入）、相机（NanoKVM USB）与钥匙串。界面在自身进程发起请求（`kyokai_privacy_request`）并引导前往系统设置，授权后提供**重新打开 Kyokai**（助手模式为**重启 Kyokai Helper**）。 |
| **显示与采集** | 通过 Core Graphics 枚举活动显示器（排除镜像），以 ScreenCaptureKit 按像素采集 BGRA，并在开启**在屏幕采集中隐藏 Kyokai** 时经内容过滤器排除 Kyokai 窗口（开关切换时热重开流）。所有系统框架回调均捕获 panic 并记入日志。 |
| **编解码** | VideoToolbox 硬件 H.264 与 HEVC（编解码全支持），配合 `libvpx`/`libaom` 软件编解码。 |
| **输入** | 以带 Kyokai 标记的 Core Graphics HID 事件注入，映射扫描码到 Mac 键码，同步 Caps Lock，并在保护开启时拦截落入任意 Kyokai 进程窗口的事件。 |

## Linux

Wayland 会将鼠标指针直接合成在采集画面中，因此单独的指针坐标查询会立即返回不可用。

| 子系统 | 实现说明 |
|---|---|
| **会话探测** | 优先检测 Wayland（`$WAYLAND_DISPLAY` / `$XDG_SESSION_TYPE`），否则检测 X11（`$DISPLAY`），无图形会话返回 `cannot-capture` 占位。 |
| **Wayland 门户与采集** | 以 `com.yuanzhe.kyokai` 注册 XDG Desktop Portal，申请持久化 `RemoteDesktop` + `ScreenCast`（无 RemoteDesktop 时回退仅 `ScreenCast`，令牌存于 `portal-token`），通过 PipeWire 共享内存流读取画面。因 Wayland 不暴露其他窗口几何位置，远程控制期间界面自动最小化自身窗口，若被重新打开则上报 `kyokai.shown` 冻结画面并暂停输入。 |
| **X11 显示与采集** | 通过 RandR 获取显示器列表，经仅当前用户可读的 MIT-SHM 采集（X 服务器附加后立即移除共享段）。开启**在屏幕采集中隐藏 Kyokai** 时通过 X-Resource / `_NET_WM_PID` 识别 Kyokai 可见窗口区域并在画面中涂黑。 |
| **编解码** | VA-API 硬件编码 HEVC（`va/hevc.rs`）与 H.264（`cros-codecs`，低延迟 CBR，QP ≤ 38），配合静态 `libvpx`/`libaom` 软件编解码及运行时加载的系统 FFmpeg（`libavcodec` 58–62）低延迟解码 H.264/HEVC。 |
| **输入与电源** | X11：独立 `kyokai-x11-input` 线程经 XTest 注入，evdev+8 扫描码，缓存 `XKeymap` 直接键入已有字符并按批重映射缺失字符，支持 DPMS 唤醒。Wayland：在门户线程通过 RemoteDesktop 注入，文本以 64 字符分片并行管线发送。 |
