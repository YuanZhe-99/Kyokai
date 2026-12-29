# 架构设计

Kyokai 将无特权的用户界面与网络及会话管理清晰分离：原生 Go + MyGo 图形界面与可脚本化命令行工具通过本地 IPC 套接字与后台引擎（`kyokai-svc`）通信，引擎加载共享 Rust 核心库（`kyokai-core`）。图形界面自身也直接加载 `kyokai-core`，用于本地音视频解码、原生键盘抓取与相对鼠标锁定。

## 进程结构

| 进程 | 可执行文件 | 运行身份 | 职责 |
|---|---|---|---|
| **图形界面** | `Kyokai`（MyGo） | 当前用户（绝不提权） | 桌面窗口、托盘快捷面板、设置面板、远程查看器与内置 SSH/RDP/VNC 客户端。Android 端以进程内方式托管 `internal/engine`（`host.serve = "none"`）。不持有权威设备身份，仅展示引擎推送的状态。 |
| **引擎** | `kyokai-svc run --host user` 或 `--host helper` | 当前用户（免授权）或 `root` / `LocalSystem`（特权助手） | 加载 `kyokai-core`，持有加密机密存储、设备身份、内嵌 EasyTier 节点（[networking.md](networking.md)）及会话两端（[protocol.md](protocol.md)）；对外提供本地 API 服务。 |
| **会话代理** | `kyokai-svc agent` | 活动桌面用户（macOS/Linux）或活动控制台会话中的 `LocalSystem`（Windows） | 仅在特权助手模式下运行，负责在活动图形会话中执行桌面采集、视频编码、输入注入、显示模式切换与剪贴板访问（[run-modes.md](run-modes.md)）。 |
| **命令行** | `kyokai`（别名 `kyokai-svc ctl`） | 当前用户 | 面向交互操作与自动化脚本的本地 API 客户端（[cli.md](cli.md)）。 |

在**免授权**模式下，引擎生命周期与图形界面完全绑定：macOS 与 Linux 上随界面持有的生命线管道关闭而退出，Windows 上随父进程结束（`--parent-pid`）而退出；从托盘退出也会请求引擎有序关闭。若同一套接字已有引擎运行，第二个引擎在打开身份存储前即会拒绝启动。设置 `KYOKAI_PROFILE` 可隔离出拥有独立应用名、单实例锁、套接字与状态目录的开发实例。

## 运行方式

| 运行方式 | 前提条件 | 引擎位置 | 支持平台 |
|---|---|---|---|
| **免授权**（默认） | 无 | 图形界面的用户级子进程 | Windows、macOS、Linux（Android 为进程内托管） |
| **随界面** | 安装一次特权助手 | 在特权助手中运行，仅在界面附着时提供被控服务 | Windows、macOS、Linux |
| **后台服务** | 同一特权助手 | 随系统开机常驻特权助手 | Windows、macOS、Linux |

启动图形界面绝不请求管理员权限。助手安装、鉴权、存储迁移与签名自动更新详见 [run-modes.md](run-modes.md)。

## 代码包与 crate

逐包逐 crate 的完整目录与入口声明见 [functions/INDEX.md](functions/INDEX.md)。顶层模块划分如下：

| 组件 | 职责 |
|---|---|
| `cmd/kyokai`、`cmd/kyokai-svc`、`cmd/kyokai-cli` | 图形界面、后台引擎/特权助手/会话代理以及命令行客户端的入口。 |
| `internal/gui`、`internal/gui/winpartial` | 响应式 MyGo 桌面与 Android 界面、窗口与分屏外壳、托盘快捷面板、查看器、SSH 终端与 SFTP/SCP 文件面板、多显示器 Profile 及 Windows ARM64 D3D11 局部重绘防护。 |
| `internal/engine`、`internal/localapi`、`internal/ctl` | 引擎宿主（`MyGo-Network` 统一 `4x4` `NodeID`、EasyTier MyGo 组网助手 `mygo-netbridge/v1` 客户端、SOCKS5/回环桥接、`arbitrator` 重复组网仲裁、`netaddr` 过滤代理网卡的地址解析）、基于 `AF_UNIX` 的版本化 NDJSON 本地 API、对端凭据鉴权、存储迁移及命令行实现。 |
| `internal/core`、`internal/androidhost` | 桌面端零 cgo 的 `purego` `kyokai-core` 绑定；Android 原生 Kotlin + Cgo 模块（Keystore、`MyGoIdentityProvider` `NodeID` 共识、`MyGoBridgeClient` Binder `Os.socketpair` 桥接、前台服务、NDK `AMediaCodec`、Opus 音频、剪贴板图片、Material You、触控路由与折叠屏铰链姿态）。 |
| `internal/helper`、`internal/bundlesig`、`internal/fsutil`、`internal/cores`、`internal/version` | 跨平台特权助手注册（Windows SCM、macOS `launchd`、Linux `systemd`）、签名组件包校验、原子文件工具、官方 EasyTier 内核下载及统一版本号。 |
| `internal/remotedesk`、`internal/rdp/...`、`internal/rfb/...`、`internal/bgra`、`internal/outbox`、`internal/exceptions` | 统一远程桌面会话层，以及引入的 RDP、VNC 与 Apple 高性能屏幕共享客户端。 |
| `core/kyokai-core` | 共享 Rust 核心库（`cdylib` + `rlib`）：C ABI、机密存储、带双签 `4x4` `mygo_node_id` 与旧版 9 位原位升级的 Ed25519 + ML-DSA-65 身份、OPAQUE 与密钥认证、Noise XX + ML-KEM-1024 会话、QUIC-BBR / KCP-Turbo / TCP + SOCKS5 TCP/UDP（`socks5`）传输、EasyTier 节点、采集与编解码（`mf`、`vt`、`va`、`ff`、`soft`、`convert`）、音频（`audio`、`opus`、`aac_eld`）、输入与键盘抓取、NanoKVM USB（`kvm`）、服务隧道（`tunnel`）、主机状态（`system`、`watch`）、会话代理 IPC（`agent`）、显示模式（`display_mode`）与诊断（`diag`）。 |
| `core/third_party/*` | 引入的 `rustdesk-codec`（静态 `libvpx`/`libaom`）、`rustdesk-dxgi`（Windows DXGI/GDI 采集与 GPU 缩放）、`rustdesk-qos`（视频 QoS）、`smoltcp`（针对弱网修改的 TCP/IP 栈）及 `thunk-noop`（保持 Windows 静态 CRT 链接的空替代）。 |

## FFI

`kyokai-core` 编译为 C ABI 动态库（`kyokai_core.dll`、`libkyokai_core.dylib`、`libkyokai_core.so`），桌面端以零 cgo 的 `purego` 加载，Android 端按 SONAME 加载。所有导出函数仅收发整数与裸指针，在边界捕获 Rust panic，并返回由核心分配、需由调用方以 `kyokai_free` 释放的 UTF-8 JSON 缓冲区（`{"ok": true, "result": …}` 或 `{"ok": false, "error": "…"}`）。

Windows 上通过 `LoadLibraryEx(LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32)` 按绝对路径加载并静态链接 MSVC C 运行库。Go 绑定将响应槽固定在堆内存而非可移动的协程栈上。Linux 特权助手在启动时通过进程内绑定传入由 `systemd-creds` 密封的 `helper_key`（`master.cred`，借助 `MyGo-Helper/sealedkey`），确保落盘仅有密文且打开失败绝不覆盖既有凭据。

| 导出函数 | 用途 |
|---|---|
| `kyokai_abi_version() -> u32` | 返回 ABI 版本号 `11`；宿主拒绝版本不匹配的核心库。 |
| `kyokai_decoder_available(codec, len) -> i32` | 查询当前平台是否具备 `"h264"`、`"hevc"`、`"opus"`、`"aac-eld"` 等解码器（`1` / `0`）。 |
| `kyokai_start(json, len, *out, *out_len) -> i32` | 使用 `{version, state_dir, profile?, node_id?, hardware?, agent?, helper_key?, master_key?, cache_dir?}` 启动核心。引擎传入 `node_id`（`16` 位小写十六进制）；桌面端传入 `hardware`（`[厂商, 型号]`）；Linux root 助手传入 `helper_key`；Android 传入 `master_key` 与 `cache_dir`。 |
| `kyokai_call(json, len, *out, *out_len) -> i32` | 并发分发 `{method, params}`，慢速操作（每 2 秒刷新一次的网络快照、密钥派生、OPAQUE 密码设置、签名、权限检查、钥匙串弹窗）不持有核心全局锁；`kyokai_stop` 会等待在途调用结束。 |
| `kyokai_free(ptr, len)` | 释放核心返回的响应缓冲区。 |
| `kyokai_stop()` | 有序结束所有活动会话（发送 `bye` 并最多等待 1 秒），随后释放并清零所有内存状态与机密。 |
| `kyokai_media_read(session, buf, cap, timeout_ms) -> i64` | 不获取核心锁读取控制端会话或隧道的下一数据包（`-1` 超时、`-2` 已结束、`-3` 缓冲区不足）。 |
| `kyokai_media_write(session, ptr, len) -> i32` | 写入查看器控制包或隧道字节（`0` 成功、`-1` 格式错误、`-2` 已结束、`-3` 发送落后）。非释放类输入在 `session::InputGate` 拒绝时立即丢弃；释放事件绝不丢弃；其余控制消息最多等待 200 ms；隧道字节（包 14）施加背压。 |
| `kyokai_decoder_open(json, len) -> u64` | 为指定流（`{codec, width, height}`）打开视频解码器；不可用时返回 `0`。无需启动核心。 |
| `kyokai_decoder_decode(id, frame, len, want, out, cap, *w, *h) -> i32` | 将帧解码至调用方缓冲区。`want`：`0` 原始 RGBA、`1` 半尺寸 RGBA、`2` 仅解码跳过像素转换、`3` 紧凑 NV12、`4` 原始 BGRA。返回 `1` 有画面输出、`0` 需更多输入、`-1` 错误或不支持转换、`-3` 缓冲区不足。 |
| `kyokai_decoder_info(id, out, cap) -> i32` | 写入 `{"decoder", "hardware"}` JSON，说明实际解码器名称及是否启用硬件加速。 |
| `kyokai_decoder_close(id)` | 释放视频解码器句柄。 |
| `kyokai_audio_open() -> u64` / `kyokai_audio_open_codec(codec, len) -> u64` | 打开 48 kHz 立体声音频解码器（`"opus"` 或 `"aac-eld"`）。无需启动核心。 |
| `kyokai_audio_decode(id, packet, len, out, cap) -> i32` | 将单包音频解码为 48 kHz 交错立体声 `f32` 采样。 |
| `kyokai_audio_close(id)` | 释放音频解码器句柄。 |
| `kyokai_keyboard_grab(window, mode, len) -> i32` | 为查看器窗口句柄开启（`map`、`translate`）、续期或关闭（`off`）原生键盘抓取（Windows 底层钩子、macOS 事件监听、Linux GTK 4 捕获控制器 + X11 `XGrabKeyboard` / Wayland 快捷键抑制器）。 |
| `kyokai_keyboard_read(*event, timeout_ms) -> i32` | 读取下一条抓取按键 `{window, code, down, caps, num, pad}`（`1` 有按键、`0` 超时、`-2` 不可用）。 |
| `kyokai_keyboard_state(window, *out, cap) -> i32` | 写入 `{"state", "holder"}` JSON，报告抓取状态（`taking`、`none`、`off`、`secure-input`、`other-window`、`no-reader`、`behind`）。 |
| `kyokai_pointer_grab(window, grab) -> i32` | 开启或关闭用于 3D 游戏的系统级相对指针锁定（`0` 成功、`-1` 不支持）。 |
| `kyokai_pointer_read(dx, dy) -> i32` | 读取并清零锁定期间累计的像素级相对位移 `(dx, dy)`。 |
| `kyokai_privacy_request(name, len) -> i32` | 在当前图形界面进程中向 macOS 请求 `screen` 或 `accessibility` 隐私权限（`1` 已授予、`0` 未完成、`-1` 不支持）。 |

`kyokai_call` 暴露的核心 RPC 方法涵盖状态查询（支持 `separate_networks` 选项的 `status`，返回 `device_id`、`node_id`、`legacy_device_id` 与 `promoted_ids`）、密码管理（`password.reveal`、`password.regenerate`、`password.set_permanent`、`password.forget_saved`）、网络、组网助手与传输（`network.get`、`network.set`、`network.profiles`、`network.profile.set`、`network.profile.remove`、`network.direct`、`network.latency_first`、`network.transport`、`network.udp_fec`、`network.restart`、`network.backend`、`assistant.sync`、`assistant.routes`）、会话与访问控制（`session.connect`、`session.identify`、`session.close`、`sessions.close_controllers`、`request.decide`、`trusted.list`、`trusted.remove`、`host.forget`、`device.remove`、`device.set_name`、`access.settings`、`access.password_grants`、`access.history`、`protect.set`、`host.serve`）、密钥与凭据（`keys.list`、`keys.add`、`keys.remove`、`keys.sign`、`authorized.list`、`authorized.add`、`authorized.set`、`authorized.remove`、`credentials.get`、`credentials.set`、`credentials.forget`）、隧道与路径（`tunnel.open`、`tunnel.wait`、`routes.set`、`routes.probe`、`watch.set`）、身份与存储迁移（`identity.set_node_id`、`identity.export`、`identity.import`、`identity.reset`、`store.export`、`store.import`、`store.clear`、`store.start_over`）、宿主采集/音频/NanoKVM/权限（`capture.show`、`input.kyokai`、`kyokai.shown`、`sound.source`、`sound.devices`、`nanokvm.devices`、`permission.request`、`agent.restart`）以及旧版清理（`ai.legacy.clear`）。

Go 串行提交 `assistant.sync` 全量快照与 `assistant.routes` 增量更新，在落盘生效前核对状态修订号并丢弃已被取代的旧回执。`core_generation` 用于区分重建前后的核心实例，确保内容完全一致的状态在核心重启后也能重新同步，Rust 则在新运行时中延续挂起与委托标记。同步期间，Rust 先在核心锁内摘除待停止节点，再在锁外按统一截止时间并行等待退出，并在重启前重新核对核心代次与加入意图（`stopped_profiles` 中的 `false` 表示节点仍在退出中，会使快照去重缓存失效；详见 [networking.md](networking.md#easytier-mygo-组网助手接入)）。

## 本地 API

- **传输层**：基于 `AF_UNIX` 套接字（含 Windows）的按行分隔 JSON。路径位于 `%TEMP%\kyokai\engine.sock`（Windows）、`$TMPDIR/kyokai-<uid>/engine.sock`（macOS）或 `$XDG_RUNTIME_DIR/kyokai/engine.sock`（Linux，未设置时回退用户缓存目录，绝不使用共享 `/tmp`）。具名配置使用 `engine-<profile>.sock`，可通过 `KYOKAI_SOCKET` 覆盖。
- **协议版本（`ProtocolVersion = 2`）**：每个请求携带 `"version": 2`，枚举以可读字符串传输。新增可选字段或请求类型保持版本 2 向后兼容；变更既有字段语义时递增 `ProtocolVersion`。
- **对端凭据鉴权与作用域**：`MyGo-Helper/localipc` 校验套接字路径与内核对端凭据（Windows 为 `SIO_AF_UNIX_GETPEERPID` 与进程令牌 SID/提权/完整性级别，macOS 为 `LOCAL_PEERCRED`，Linux 为 `SO_PEERCRED` 与 `SO_PEERGROUPS`，Android 为应用 UID），绝不轻信请求体。Kyokai 在分发前将每个请求（含流式请求）映射到最小权限作用域，默认拒绝未知请求。高敏感的所有者/操作者专属请求（`keys.sign`、`credentials.get`、`logs.read`、身份或存储导入/导出/重置/清空、`secrets.start_over`、`helper.remove`、`shutdown`）绝不向 `kyokai` 用户组开放（`localapi.IsOwner`）。
- **状态投影与推送**：刷新状态时，Go 引擎启用 `separate_networks` 向核心请求原始分网络快照，融合组网助手实时状态（`network.assistant`、`assistant.status`、`Status.Assistant`）与逐配置仲裁标记（`delegated_to_assistant`、`legacy_broadcast_active`），在 Go 层按配置顺序汇总公开视图（完全平局时保留首个设备，仅用于展示，路由选择仍由核心负责），将 `node_id`、`legacy_device_id`、`promoted_ids`、`pq_fingerprint` 与 `require_pq` 一致透传给 `status` 与 `session.attach`，并在启动时提供本机硬件厂商与型号。每个引擎由单个生产者合并推送（变更防抖 100 ms），向 `session.attach` 交付最新快照而不被慢客户端阻塞。
- **可见性与附着关系**：`session.attach` 接受可选的 `status_visible`（默认 `true`）。仅当服务端声明 `supports_visibility` 后，启用该特性的客户端才可继续逐行发送 NDJSON 布尔状态更新（快速挂起与恢复的两次状态切换均按序保留）。隐藏窗口不会断开引擎附着或改变被控准入策略，而桌面端组网助手的前台状态跟随是否仍有可见客户端附着。存在可见客户端、活动控制端会话、待确认请求或活动流时，状态生产者每 500 ms 采样一次；仅剩空闲隐藏客户端时放缓至每 2 秒一次；无客户端附着时暂停周期读取。`AttachVisible` 的建连超时仅覆盖至首帧状态到达，后续每次可见性写入各有 5 秒超时。
- **流式端点**：
  - `session.attach`：持久连接，在状态变化时推送最新快照。
  - `session.media`（`{id}`）：用于实时桌面与 NanoKVM 会话的双向长度前缀二进制流（视频帧、统计、编码清单、包 13 剪贴板历史、包 15 输入暂停状态、包 17 多显示器帧 `[17, stream, flags, time u64, data]` 以及包括仅限本地的 `clipboard-use` 在内的控制消息）。严格执行 `localapi.MaxPacket`（含头部 32 MiB，与线缆重组上限 `MAX_FRAME_BYTES` 32 MiB − 64 B 对齐），同时核心对多流并发重组设 48 MiB 上限、控制端队列设 64 MiB 上限。
  - `tunnel.open`（`{tunnel: {device_id, address?, route?, service}}`）：最长等待 90 秒完成被控端准入与本地回环连接，随后以包 14 双向传输隧道字节、以包 18 传输经核验的 macOS VNC UDP 媒体报文（[remote-services.md](remote-services.md)）。
- **剪贴板与存储迁移边界**：
  - `clipboard.mine`（`{digest}`：64 位小写十六进制 SHA-256）在复制敏感信息前向引擎登记摘要以抑制对外共享；Windows 上引擎校验原生 CRLF 文本，界面本地维护 MyGo 的 LF 摘要（[security.md](security.md#剪贴板)）。
  - `android.clipboard` 在 1 MiB 本地 JSON 请求行上限内接受文本或 Base64 PNG（扣除 60 字节 JSON 封装后最大 PNG 为 786,387 字节；会话线缆 3 MiB PNG / 4 MiB 文档上限仍随后生效）。
  - `MoveStore` 执行 `store.clear` 时附带预期的 `device_id` 与 `fingerprint`，由核心在身份锁内校验通过后才清空源端（[run-modes.md](run-modes.md)）。

## 状态目录与文件

| 路径 | 内容 |
|---|---|
| `%APPDATA%\Kyokai\`（Windows）/ `~/Library/Application Support/Kyokai/`（macOS）/ `$XDG_DATA_HOME/kyokai/` 或 `~/.local/share/kyokai/`（Linux）/ 应用数据目录（Android） | 用户状态目录（具名配置为 `Kyokai-<profile>`；特权助手使用系统级数据目录，见 [run-modes.md](run-modes.md)） |
| `secrets.bin` | 加密机密存储（[security.md](security.md)） |
| `device.json` | 友好名称与 `publish` 网络可见性开关 |
| `assistant.json` | 不含密钥的组网助手设置（`use_app_assistant`、`keep_legacy_host_broadcast`） |
| `moved.json` | 运行方式迁移标记；存在时引擎保持驻留且不新建身份（[run-modes.md](run-modes.md)） |
| `master.key`（Windows）/ `master.cred`（Linux 助手） | 受保护的主密钥密文（Windows DPAPI、Linux 助手 `systemd-creds`；macOS 存钥匙串、Linux 用户态存密钥环、Android 存 Keystore） |
| `gui.json` | 非敏感界面偏好、本机设备别名、按设备记忆的查看器配置、终端外观与多显示器 Profile |
| `logs/engine.log`、`logs/agent.log`、`logs/gui-crash.log` | 脱敏运行日志与崩溃堆栈，单文件上限 10 MiB（开启**完全无日志**时不存在） |

## 跨模块规则

- **机密绝不外传**（[security.md](security.md)）。
- **绝不将陈旧数据冒充实时状态**：图形界面仅在 `session.attach` 流保持连接时显示引擎状态，断流时立即清空缓存凭据并标记断开。
- **版本化边界**：核心 ABI（`11`）、本地 API（`2`）与线缆协议（`10`）均显式版本化，枚举按名称跨边界传递。
- **主线程不执行耗时操作**：`gui.json` 由单个合并后台写入协程落盘并在退出时刷盘；密钥生成、首次加载核心库与键盘抓取状态查询均在后台运行；SFTP 文件树与传输列表仅渲染可视行；敏感复制在写入剪贴板前等待 `clipboard.mine` 确认。
- **持锁期间不等待主线程**：MyGo 通知、剪贴板与窗口调用一律在释放界面互斥锁后执行；看门狗（`watchMain`）在主线程无响应超过 10 秒时将全部协程栈写入 `gui-crash.log`。
