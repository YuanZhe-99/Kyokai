# 架构

## 进程

| 进程 | 可执行文件 | 运行身份 | 职责 |
|---|---|---|---|
| 界面 | `Kyokai`（MyGo） | 当前用户，从不提权 | 窗口、托盘、设置（在 Android 上为自适应控制端应用，在同一进程内以 `host.serve = "none"` 运行 `internal/engine`）。自身不持有身份，只显示引擎推送的内容。 |
| 引擎 | `kyokai-svc run --host user` | 当前用户，界面的子进程 | 加载 Rust 核心（由它持有设备身份、密码、内嵌的 EasyTier 节点（[networking.md](networking.md)）以及会话两端（[protocol.md](protocol.md)））；提供本地 API。 |
| 命令行 | `kyokai …`（也可用 `kyokai-svc ctl …`） | 当前用户 | 面向人与脚本的本地 API 客户端（[cli.md](cli.md)）。 |

引擎与界面同生同灭：macOS 上界面持有的生命线管道关闭时引擎停止，Windows 上界面进程消失时引擎停止（`--parent-pid`）；
从托盘退出时也会请求它关闭。同一套接字上的第二个引擎会在接触身份之前拒绝启动。`KYOKAI_PROFILE` 让开发实例拥有自己的
应用名（因而有自己的单实例锁）、套接字与状态目录。

## 运行方式

| 运行方式 | 前提 | 引擎 | 状态 |
|---|---|---|---|
| 免授权 | 无 | 界面的用户级子进程 | 已实现 |
| 随界面 | 安装一次特权助手 | 界面运行期间在助手中 | 桌面端 |
| 后台服务 | 同一个助手 | 开机即运行 | 桌面端 |

界面启动时从不请求管理员权限。助手与各运行方式见 [run-modes.md](run-modes.md)。

## 包与 crate

| 包 / crate | 职责 |
|---|---|
| `cmd/kyokai` | 界面入口 |
| `cmd/kyokai-svc` | 引擎入口（`run`、`ctl`、`helper`、`agent`、`version`） |
| `cmd/kyokai-cli` | 控制台程序 `kyokai` |
| `internal/ctl` | 命令行（[cli.md](cli.md)） |
| `internal/gui` | 界面状态、视图、托盘、应用更新、引擎子进程 |
| `internal/engine` | 引擎宿主：生命线、基于核心的本地 API 处理 |
| `internal/localapi` | 基于 AF_UNIX 的带版本 NDJSON 协议、对端凭据授权 |
| `internal/core` | 通过 purego 绑定 Rust 核心（在 Android 上按 SONAME 加载 `libkyokai_core.so`） |
| `internal/androidhost` | Android 原生模块（Kotlin + Cgo）：Keystore `"kyokai-master"`、`SessionService` 前台服务、`MediaCodec` 探测与 NDK `AMediaCodec` + `AImageReader`（`NV12`）解码器、Opus 声音、剪贴板图片、折叠屏铰链姿态 |
| `internal/fsutil` | 供界面调用 MyGo-Helper 原子写入与 JSON 文档的兼容函数 |
| `internal/helper`、`internal/bundlesig` | 为 MyGo-Helper 提供 Kyokai 服务配置、平台生命周期、发布公钥与文件白名单 |
| `internal/version` | 唯一的产品版本 |
| `core/kyokai-core` | Rust 核心库：C ABI、机密存储、设备身份、密码与 OPAQUE（`auth`）、访问决定（`access`）、会话（`session`）、多通道 QUIC（BBR 与 RFC 9221 数据报）、纯 Rust KCP-Turbo ARQ 与 TCP 传输（`transport`、`kcp`）、环形缓冲流式诊断与尖峰捕获（`diag`）、EasyTier 节点（`net`）、屏幕采集与编解码器（`video`；Media Foundation 为 `mf`，VideoToolbox 为 `vt`，VA-API 的 H.264 与 HEVC 为 `va`，系统的 FFmpeg 为 `ff`，libvpx 与 libaom 为 `soft`，H.264 与 HEVC 的封装格式为 `annexb`，查看窗口把解码后的画面转换进界面缓冲区为 `convert`）、被控端的声音（`audio`、`opus`）、输入服务（`input`）、查看窗口的键盘抓取（`keyboard`）、NanoKVM USB（`kvm`：它的采集卡、经串口的键盘和鼠标）、登录密钥（`keys`）、通往被控端自身服务的隧道（`tunnel`）、被控端的状态（`system`）及其查看者（`watch`） |
| `core/third_party/rustdesk-codec` | 复用的 RustDesk libvpx 与 libaom 编解码器，以及 vcpkg 构建的静态库（[remote-desktop.md](remote-desktop.md)） |
| `core/third_party/rustdesk-dxgi` | 复用的 RustDesk DXGI 与 GDI 屏幕采集（[remote-desktop.md](remote-desktop.md)） |
| `core/third_party/rustdesk-qos` | 复用的 RustDesk 视频 QoS |
| `core/third_party/thunk-noop` | 替代 EasyTier 的 `thunk-rs` 构建步骤，使 Windows 构建保持静态 C 运行时 |
| `core/third_party/smoltcp` | 内置的 smoltcp 0.14.0（EasyTier 的进程内 TCP/IP 协议栈），为有丢包的路径做了修改：重传超时的下限改为 200 毫秒、尾包丢失探测（RFC 8985）、选择性确认丢包恢复，CUBIC 按确认的字节数增长并区分随机丢包与拥塞（[networking.md](networking.md)） |

## FFI

Linux 的 root 引擎在启动时通过进程内绑定传入可选的 `helper_key`。`sealedkey` 在 `master.cred` 中读取或创建原有名称为 `kyokai-master` 的凭据。
只有封装后的字节会写入磁盘，打开失败不会替换已有凭据。

核心是一个 C ABI 库（`kyokai_core.dll`、`libkyokai_core.dylib`），以 `crate-type = ["cdylib", "rlib"]` 构建，通过 purego
加载（`CGO_ENABLED=0`）。导出函数只收发整数与指针：

| 导出 | 作用 |
|---|---|
| `kyokai_abi_version() -> u32` | ABI 版本（11）；不一致时宿主拒绝加载 |
| `kyokai_decoder_available(codec, len) -> i32` | 本平台是否存在可用的 `"h264"`、`"hevc"`、`"opus"`、`"aac-eld"` 等解码器（`1` / `0`） |
| `kyokai_start(json, len, *out, *out_len) -> i32` | 以 `{version, state_dir, profile?, hardware?, agent?, helper_key?, master_key?, cache_dir?}` 启动核心。桌面引擎以 `[maker, model]` 形式提供 `hardware`。只有 Linux 宿主提供 `helper_key`。Android 使用 `master_key` 和 `cache_dir`。 |
| `kyokai_call(json, len, *out, *out_len) -> i32` | 应答 `{method, params}`；调用可并发进行（Go 绑定为每个调用提供自己的响应槽；`kyokai_stop` 会等待它们）。耗时的工作——各网络的视图（每 2 秒在后台刷新；超过 10 秒的视图显示为正在连接）、导出及其密钥派生、固定密码、`protect.set`、`keys.sign`、macOS 助手的权限、钥匙串提示——都不持有核心的锁，只在读取与替换时才取锁；重建核心仍持有它 |
| `kyokai_free(ptr, len)` | 释放响应缓冲区 |
| `kyokai_stop()` | 结束所有会话（已连接的会话各发送告别，最多等待一秒），然后丢弃核心的状态，包括内存中的机密 |
| `kyokai_media_read(session, buf, cap, timeout_ms) -> i64` | 等待控制端会话的下一个媒体包（它与 `kyokai_media_write` 查找会话时不取核心的锁，因此任何调用都不会拖慢视频、输入或隧道）（隧道会话为其字节，包 14），并复制到调用方的缓冲区；-1 超时，-2 已结束，-3 过大 |
| `kyokai_media_write(session, ptr, len) -> i32` | 把界面发来的控制包（输入、关键帧请求）交给会话：0，-1 格式错误，-2 已结束，-3 因落后而被拒绝；输入从不等待——会话无法接收输入时，移动、按下、点击与文字被拒绝，松开从不被拒绝（`session::InputGate`）——其他消息最多等待 200 毫秒；隧道的字节（包 14）总是等待空间 |
| `kyokai_decoder_open(json, len) -> u64` | 为视频流（`{codec, width, height}`）打开查看用的解码器；编解码器不可用时返回 0。不需要已启动的核心 |
| `kyokai_decoder_decode(id, frame, len, want, out, cap, *w, *h) -> i32` | 借用调用方的缓冲区，从开头写入解码结果。`want` 可选 0 原尺寸 RGBA、1 一半尺寸 RGBA（每边向上取整）、2 只解码不写入、3 紧密排列的 NV12（Y 后接交错 UV，适用于 YUV 源）或 4 原尺寸 BGRA。有画面时返回 1 并把完整尺寸写入 `*w`、`*h`，需要更多输入时返回 0，出错或不支持该转换时返回 -1，`cap` 不足时返回 -3。 |
| `kyokai_decoder_info(id, out, cap) -> i32` | 把 `{decoder, hardware}` JSON 写入调用方的缓冲区：它是哪个解码器（`videotoolbox`、`media-foundation`、`libvpx`、`libaom`）以及是否用硬件解码，由解码器自己报告；返回长度，-1 未知句柄，-3 放不下 |
| `kyokai_decoder_close(id)` | 释放解码器 |
| `kyokai_audio_open() -> u64` | 打开被控端声音（Opus）的解码器；无法打开时为 0。不需要已启动的核心 |
| `kyokai_audio_open_codec(codec, len) -> u64` | 为 `"opus"` 或 `"aac-eld"` 打开 48 kHz 立体声解码器；不可用时为 0。不需要已启动的核心 |
| `kyokai_pointer_grab(window_handle, grab) -> i32` | 开启或释放操作系统级相对鼠标锁定（成功返回 `0`，不支持返回 `-1`），用于 3D 游戏相对鼠标输入 |
| `kyokai_pointer_read(dx, dy) -> i32` | 在鼠标锁定期间读取并清零累计相对位移 `(dx, dy)`（像素；成功返回 `0`，否则 `-1`） |
| `kyokai_audio_decode(id, packet, len, out, cap) -> i32` | 把一个音频数据包（Opus 或 AAC-ELD）解码到调用方的浮点缓冲区，为 48 kHz 交错立体声：返回写入的帧数，-1 错误，-3 放不下 |
| `kyokai_audio_close(id)` | 释放声音解码器 |
| `kyokai_keyboard_grab(window, mode, len) -> i32` | 以 `map` 或 `translate` 模式为查看窗口（其原生句柄）抓取键盘，或以 `off` 结束抓取；再次请求抓取即重新持有它（macOS 的事件监听被重新打开或重新创建，Windows 的钩子被重新安装，Linux 的 GTK 4 捕获阶段控制器与 X11 键盘抓取 / Wayland 快捷键抑制器被重新持有；Linux 上句柄是 GTK 4 `GtkWindow`，且只在 GTK 的主线程上调用 GTK）：0，-1 未知模式或没有窗口，-2 此处不可用（没有钩子；在 macOS 上，事件监听需要应用的“辅助功能”权限；在 Linux 上，进程中没有 GTK 4）。不需要已启动的核心 |
| `kyokai_keyboard_read(*event, timeout_ms) -> i32` | 等待抓取到的下一个按键，并写入调用方的 `{window: usize, code: u32, down, caps, num: u8, pad: u8}`：1 有按键，0 超时，-2 不可用 |
| `kyokai_keyboard_state(window, *out, cap) -> i32` | 查看窗口的抓取状态，以 `{"state", "holder"}` JSON 写入调用方的缓冲区：`taking`、`none`、`off`、`secure-input`、`other-window`、`no-reader` 或 `behind`，已知时 `holder` 给出持有 Secure Event Input 或位于前台的程序；返回长度，-1 `out` 为空，-2 不可用，-3 缓冲区太小。不需要已启动的核心 |
| `kyokai_privacy_request(name, len) -> i32` | 在调用进程中向 macOS 请求 `screen` 或 `accessibility`（由应用调用，因此提示属于应用本身）：1 已授权，0 尚未授权，-1 名称未知或本系统没有该权限。无需已启动的核心 |

响应是核心分配的缓冲区中的 `{"ok": true, "result": …}` 或 `{"ok": false, "error": "…"}`；panic 在边界处捕获并作为错误返回。
方法包括 `status`（`{separate_networks?}` 返回公开状态，可省略网络汇总）、`password.reveal`、`password.regenerate`、`network.get`（第一个网络不含密钥的设置，供旧版界面和 `ctl` 使用）、
`network.set`（`{servers, name, secret?, direct?}`：第一个网络；缺少密钥时保留已存的密钥，空密钥则清除，没有服务器也没有名称时移除它）、`network.profiles`（→ `{direct, latency_first, transport, udp_fec, easytier, profiles}`，其中每个已保存网络包含
`{id, label, servers, name, has_secret, weak_secret, joined, toml, options}`）、`network.profile.set`（`{id?, label?, servers?, name?, secret?, joined?}`：没有 id 时添加一个网络，
除非另有说明否则加入；有 id 时未给出的字段保留原值，密钥也一样；答复所有网络）、`network.profile.remove`（`{id}`）、`network.direct`
（`{direct}`：在每个网络中尝试直接路径，[networking.md](networking.md)）、`network.latency_first`、`network.transport`（`{transport}`：`auto`、`quic`、`kcp` 或 `tcp`）、`network.udp_fec`（`{udp_fec}`：`auto`、`on` 或 `off`）、`network.restart`（`{id}`：重启一个已加入网络的节点，它会重新公布本设备；答复所有网络；[networking.md](networking.md)，“单向路由”）、`password.set_permanent`（`{password}`，null 表示移除）、
`session.connect`（`{device_id, password, want, remember, address?, route?, nanokvm?}`；空密码使用为该被控端保存的密码；`nanokvm` 表示请求经其 NanoKVM USB 有线连接的电脑，此时 `want` 只有 `use-nanokvm`——对本机自己的设备 ID 则是本机自己的 NanoKVM，在本引擎中打开，`take_over` 会结束控制端对它的会话，否则答复 `nanokvm-in-use`；`address` 表示只拨打该 IP 地址或域名，并把它加入该被控端的路径，`route`（`auto`、`network` 或它的某个地址）覆盖为它选定的路径（[networking.md](networking.md)，“路径”）；立即返回会话 id，进度见状态）、`session.identify`（`{address}` → `{device_id}` 或 `{failure}`：`unreachable`、`incompatible`、`broken` 或 `self`；拨号时不持有核心的锁）、`device.remove`（`{device_id}`：结束本机与该被控端的会话，并把它们移出列表，忘记其固定的密钥与为它保存的一切）、`protect.set`（`{on, password?}`：保护模式，设置了固定密码时才能打开，用它关闭，[identity-and-access.md](identity-and-access.md)）、`access.history`（`{keep}`：连接记录保存在机密存储中，或在完全无日志时只保存在内存中，[security.md](security.md)）、`password.forget_saved`（`{device_id}`：它的密码与为它保存的其他一切）、`session.close`、`request.decide`
（`{id, allow, permissions}`）、`trusted.list`、`trusted.remove`、`host.forget`、登录密钥（[identity-and-access.md](identity-and-access.md)，“密钥”）：`keys.list`（只有公开部分）、`keys.add`（`{name, private}`）、`keys.remove`（`{id}`）、`keys.sign`（`{key_id, algorithm, data}` → `{signature}`）、`authorized.list`、`authorized.add`（`{name, public}`）、`authorized.set`（`{id, off}`：关闭或打开一个密钥，并保留它）、`authorized.remove`（`{id}`）、隧道与保存的服务登录信息（[remote-services.md](remote-services.md)）：`tunnel.open`（`{device_id, address?, route?, service}` → `{id}`）、`tunnel.wait`（`{id, timeout_ms}` → `{state, failure}`，等待时不持有核心的锁）、`credentials.get`、`credentials.set`、`credentials.forget`、路径（[networking.md](networking.md)，“路径”）：`routes.set`（`{device_id, add?, remove?, prefer?}`）、`routes.probe`（`{devices}`：在后台探测它们的地址，最多 16 台）、`watch.set`（`{devices, slow?}`：在 30 秒内查看这些被控端的状态，`slow` 为其中以慢速查看的，[remote-desktop.md](remote-desktop.md)，“被控端状态”）、`identity.export`（`{passphrase}` → `{document}`）、`identity.import`
（`{document, passphrase}`）、`identity.reset`、`device.set_name`（`{name?, publish?}`：二者之一或都有；"" 表示使用电脑的名称，`publish` 让它在登录之前就显示在网络中；状态中带有 `name`、`publish_name` 与本机的 `about`）、`access.settings`（`{password_mode?: temporary|permanent|both|none, without_asking?, by_address?: {on, ranges}, service_ports?: {ssh?, rdp?, vnc?}, nanokvm?: {on, video, serial}}`；`by_address` 立即启动或停止监听；`service_ports` 是隧道到达的回环端口，`nanokvm` 是提供的 NanoKVM USB，[remote-services.md](remote-services.md)）、`nanokvm.devices`（→ `{video, serial, suggested}`：本机的采集卡与 USB 串口，以及看起来属于同一台 NanoKVM USB 的那一对）、`permission.request`（`{name}`：macOS 上的 `screen`、`accessibility`，或 macOS 与 Linux 上的 `keychain` → `{granted}`；`keychain` 会交互式重新打开存储，打开后重建核心；在助手中由代理请求）、`store.start_over`（已保存的存储无法解锁：把它移到一旁，在新存储上重建核心 → `{kept}`）、`agent.restart`（助手的会话代理退出，由其监管者再次启动）、`store.export`（`{passphrase}` → `{document}`）、`store.import`（`{document, passphrase, replace?}`：整个存储，版本 2；带有历史记录的另一个身份只有在 `replace` 时才会被替换）、
`store.clear`（`{to, device_id?, fingerprint?}` 在切换运行方式时留下 `moved.json`，见 [run-modes.md](run-modes.md)）、
`sessions.close_controllers`（结束本引擎的控制端会话）、`host.serve`（`{serve}`：`all`、`unattended` 或 `none`，由引擎依据运行方式设定）、`capture.show`（`{show}`：采集中是否显示 Kyokai 的窗口，依“安全”中的“在屏幕采集中隐藏 Kyokai”；macOS 的采集即时跟随；助手会转告其代理；在界面说明之前保持隐藏）、`input.kyokai`（`{allow}`：人的远程输入能否到达 Kyokai 的窗口，依同一个开关，界面与 `capture.show` 一起发送；每个会话按事件判断，有确认在等待时也不能，并随事件告知助手的代理；在界面说明之前拒绝；旧引擎会拒绝这个请求并继续保护）、`kyokai.shown`（`{shown}`：Kyokai 的某个窗口显示在 Wayland 桌面上，而 Wayland 既不能把它排除在画面之外，也不能让输入避开它，因此在它显示期间画面保持不动，除非关闭了“对采集隐藏 Kyokai”，否则不注入任何远程输入；其他系统忽略）、`sound.source`（`{source}`：共享的声音，"" 为本机正在播放的声音，否则为输入设备的 id；正在进行的流随之切换；助手会转告其代理）、`sound.devices`（→ `[{id, name}]`，输入设备；助手模式下为代理的），以及 `ai.legacy.clear`（清理旧版本遗留的已停止支持的本地 AI 配置文件与密钥）。
状态中还包含 `permanent_password`、`password_mode` 与 `without_asking`（访问设置）、`service_ports`（实际使用的 `{ssh, rdp, vnc}`）、`nanokvm`（`{on, video, serial}`）、`by_address`（`{on, ranges, port, error}`：地址直接连接，[networking.md](networking.md)）、`keeps_history`、`protected`、`legacy_ai`（本机是否存在旧版 AI 遗留数据）、`permissions`（macOS 上为 `{screen, accessibility, keychain}`，在助手中为代理的权限；其他系统为 null）、`password_grants`（正确密码无需确认即可授予的权限；用 `access.password_grants` `{grants}` 设置）、`requests`（待处理的被控端确认，各带 `password`：控制端是否给出了密码或密钥，以及 `key`：该密钥的名称）、`sessions`（隧道的带有其 `service`；控制端的带有其 `route`）、`recent`（连接过的被控端，最新的在前，各带其 `routes`（`{address, added, last_ok, rtt_ms, kbps, fails, probe}`）、`network_route`、`prefer`（手动选择的路径）、被控端声明的 `features`，以及 `saved`：为它保存的每种登录方式一个标志），以及 `watching` 与 `watchers`（本机发起的与针对本机的状态查看）。Go 绑定把传给核心的响应槽放在堆内存中，从不放在
goroutine 栈上，因为栈可能在取地址与调用之间移动。Windows 上以绝对路径、
`LoadLibraryEx(LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32)` 加载该库，并静态链接 C 运行时，
因此不会经由搜索路径解析任何文件。

## 本地 API

Go 引擎把核心的 `pq_fingerprint` 和 `require_pq` 转发给 `status` 和 `session.attach`。
旧核心缺少指纹时保留空值，缺少策略字段时默认显示为关闭。`access.settings` 接受可选布尔值 `require_pq`。连接双方各自执行本地策略。
引擎启动时提供本机的硬件厂商和型号。旧引擎可以省略 `hardware`，由核心读取。
核心继续清理字段并限制登录前可见的信息。

刷新状态时，引擎在 `status` 请求中启用 `separate_networks`，由 Go 汇总返回的公开网络列表。
旧核心返回完整汇总时，引擎直接采用它。启动和普通 ABI 11 `status` 调用仍返回汇总视图。
本地 API 仍为版本 2，远程会话仍用协议 10。

第 2 版 `android.clipboard` 请求携带文本或 Base64 图片。使用 `clipboard_png` 时，JSON 外层与换行在 1 MiB 的请求行中占 60 字节，
最多容纳 786,387 字节的 PNG。修改封装时需同步核对 `maxLocalPngBytes` 和 `TestAndroidClipboardRequestLimit`。
本地提交成功后才会应用远程协议中较大的图片限制。

复制凭据前，`clipboard.mine` 会登记系统原生文本的摘要。Windows 引擎按 CRLF 换行计算，MyGo 读取的是 LF，界面在本地保留后者的摘要。
确认流程和离线行为见[剪贴板](security.md#剪贴板)。

`localipc` 校验套接字与对端。Kyokai 在分发前检查每个请求所需的最低权限，包括流式请求，拒绝未知请求。
`storemove` 适配层保留第 2 版文档和协议。迁移客户端在 `store.clear` 中附上预期的 `device_id` 与 `fingerprint`，核心在持有身份锁时核对两者。旧客户端可省略这两个字段。

- 传输：AF_UNIX 套接字（Windows 上也是），位于 `%TEMP%\kyokai\engine.sock`、`$TMPDIR/kyokai-<uid>/engine.sock`（macOS）
  或 `$XDG_RUNTIME_DIR/kyokai/engine.sock`（Linux；未设置时为用户的缓存目录，绝不用共享的 `/tmp`）（开发配置为 `engine-<profile>.sock`；`KYOKAI_SOCKET` 可覆盖）；以换行分隔的 JSON，带 `version` 字段（2）。每个连接一个
  请求，`session.attach` 除外：它保持连接，状态变化时收到推送。
- 请求：`status`（含网络状态，以及 `build`：引擎构建所用的提交，用来区分同一版本的两次构建）、`password.reveal`、`password.regenerate`、`network.get`、`network.set`、`network.profiles`、`network.profile.set`、`network.profile.remove`、`network.direct`、`network.latency_first`、`network.transport`、`network.udp_fec`、`network.restart`（被拒绝的设置
  以 `invalid` 和原因答复；状态中的 `network` 在所有网络合在一起的状态上增加 `networks`，即每个网络各自的状态，因此旧版界面照常读取）、`password.set_permanent`、`session.connect`、`session.identify`、`device.remove`、`protect.set`（保护模式打开期间，引擎只答复 `protectedAllows` 中的请求，其余以 `invalid` 拒绝；状态中为 `protected`）、`logs.set`（`{logs_off}`：完全无日志；引擎写入或删除其状态目录中的 `no-logs` 标记，关闭或重新打开它的日志，删除日志并调用 `access.history`；状态中为 `logs_off`；界面在连接引擎时以及设置改变时发送）、`password.forget_saved`、`session.close`、`request.decide`、`trusted.list`、
  `trusted.remove`、`host.forget`、`keys.list`、`keys.add`、`keys.remove`、`keys.sign`、`authorized.list`、`authorized.add`、`authorized.set`、`authorized.remove`、`credentials.get`（仅所有者或操作者）、`credentials.set`、`credentials.forget`、`watch.set`、`tunnel.open`（流式，见下文）、`identity.export`、`identity.import`、`identity.reset`、`device.set_name`、`access.settings`、`system.permission`（`{permission}`，macOS 隐私权限以及 macOS/Linux 的 `keychain` 存储重试打开；界面对 `keychain` 使用 70 秒超时）、`capture.show`（`{show}`；界面在所连接的引擎报告核心已运行（未驻留）后发送，未送达则每秒重发，设置改变时也发送）、`kyokai.shown`（`{shown}`；Wayland 上的 Linux）、`input.kyokai`（`{kyokai_input}`；与 `capture.show` 一起发送；不认识它的引擎会继续保护 Kyokai 的窗口）、`sound.source`（`{sound_source}`，同样）、`sound.devices`（→ `sound_devices`）、`nanokvm.devices`（→ `nanokvm_devices`）、`clipboard.mine`、`secrets.start_over`、`helper.background`、`helper.agent_restart` 与 `helper.remove`（仅助手；在存储迁出之后）、`store.forget_move`（驻留的引擎重新开始）、`sessions.close_controllers`、`store.export`、`store.import`、`store.clear`（之后停止引擎）、`session.attach`、`session.media`、`ai.legacy.clear` 与 `shutdown`。`session.media`（某个进行中的控制端会话的 `{id}`）先答复 OK，
  之后双向传输带长度前缀的包。引擎发出视频、统计、被控端的编码清单、经过剪贴板的内容（包 13）以及输入是否暂停（包 15，`{paused}`），从 0.8.4 起还有多显示器视图的帧（包 17，`[17, stream, flags, time u64, data]`，[protocol.md](protocol.md)，“一个视图中的多个显示器”），界面发出控制消息，其中的 `clipboard-use` 由引擎为该会话保存，从不转发。界面首先请求关键帧。
  引擎转交给界面的包连同本地包头最大为 32 MiB（`localapi.MaxPacket`），与线路单帧重组上限对齐（`media::MAX_FRAME_BYTES` 为 32 MiB 减 64 字节，仍可容纳 4K 原始 RGBA 画面），确保每帧获准重组的画面都可送达；核心同时限制多流进行中的重组总内存（48 MiB）与控制端队列总字节（64 MiB）。
  `tunnel.open`（`{tunnel: {device_id, address?, route?, service}}`）在被控端准入隧道之后（最多等待 90 秒）答复，或说明原因，之后双向以包 14 承载隧道字节、以包 18 承载 VNC 媒体数据报（[remote-services.md](remote-services.md)）。这些新增内容不改变任何请求的含义，因此本地 API 仍为版本 2。旧引擎会忽略 `clipboard-use`，旧界面会忽略包 13 与包 15。状态包含待处理的被控端确认与会话，机密只朝引擎方向传递
  （网络密钥、固定密码、用户输入的密码）。会话在每个改变状态的命令之后、以及网络状态变化时收到状态：每个引擎由一个生产者生成状态，在变化后 100 毫秒、
  以及有会话连接时每 500 毫秒生成一次，把最新的交给每个会话，从不等待读得慢的一方。`clipboard.mine`（`{digest}`，界面即将复制的文字的 SHA-256，
  64 个小写十六进制字符）告诉核心不要把这段文字提供给控制端；所有级别与受保护模式都可以发送它。
- 授权来自操作系统的对端凭据（macOS 为 `LOCAL_PEERCRED`；Linux 为 `SO_PEERCRED` 与 `SO_PEERGROUPS`；Windows 为 `SIO_AF_UNIX_GETPEERPID` 与进程令牌的 SID），
  从不取自请求内容：只服务引擎自己的用户；读不出身份的连接一律拒绝。服务器在请求的上下文中标记每个连接的级别
  （`localapi.IsOwner`）：所有者或助手的操作者还可以用引擎的密钥签名（`keys.sign`）并读取保存的服务密码（`credentials.get`）；
  助手的 `kyokai` 组不可以。

## 状态

| 路径 | 内容 |
|---|---|
| `%APPDATA%\Kyokai\` / `~/Library/Application Support/Kyokai/` | 状态目录（开发配置为 `Kyokai-<profile>`） |
| `secrets.bin` | 加密的机密存储（[security.md](security.md)） |
| `moved.json` | 切换运行方式时本引擎的存储去向：它存在期间引擎处于驻留状态，不生成身份（[run-modes.md](run-modes.md)） |
| `master.key`（Windows） | 存储密钥的 DPAPI 数据块；macOS 上密钥在登录钥匙串中，Linux 上在 Secret Service 中 |
| `gui.json` | 界面偏好设置 |
| `logs/engine.log` | 引擎日志，不含机密：引擎自己的记录、核心的记录（其 stderr）与崩溃跟踪 |
| `logs/gui-crash.log` | 界面的 stderr：它的崩溃跟踪、它所加载核心中的 panic、以错误结束的引擎 |

## 通用规则

- **机密从不外传**（[security.md](security.md)）。
- **绝不把陈旧数据显示为当前数据。** 只有引擎会话连接时界面才显示引擎状态，否则显示“正在启动”或引擎未运行的原因。
- **带版本的边界。** ABI 与本地 API 都带版本；枚举以名称传递。
- **主线程不做慢工作。** `gui.json` 由一个写入 goroutine 写入，保证最后的改动最后写入，退出时刷新（需要结果的调用方使用 `setPrefsNow`）；
  生成密钥、首次加载核心库与查询键盘抓取的状态都不在主线程上；长列表（SSH 文件树、传输）只构建可见的行。Kyokai 复制的文字在写入前用
  `clipboard.mine` 告知（`App.copyText`）。
- **持有应用锁时绝不等待主线程。** MyGo 的通知、剪贴板与窗口调用都要等待主线程，而主线程绘制时要取界面的锁：这些调用都在放开锁之后进行（`statusPushed`、`revealPassword`）；主线程 10 秒没有响应时，看门狗会把每个 goroutine 的调用栈写入 `gui-crash.log`（`watchMain`）。
