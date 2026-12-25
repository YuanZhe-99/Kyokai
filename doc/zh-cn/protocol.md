# 线缆协议

控制端经由 EasyTier 数据面（UDP 或 TCP `47310` 端口；[networking.md](networking.md)）、**EasyTier MyGo 组网助手**（系统 TUN/VPN 或本地 SOCKS5 TCP+UDP 中继）或按地址直接连接（TCP/UDP，默认 `47310` 端口）到达被控端引擎。无论底层路径如何，传输管道本身均不被信任，会话在传输层之上执行完全一致的端到端认证与加密。线缆协议版本为 **10**；基础能力之外的扩展特性由双方在 `host_hello` 与 `client_hello` 中通过能力标记（`features`）协商（[兼容性](#兼容性)）。

## 分帧格式

每个帧以 2 字节大端无符号长度（上限 65,535 字节）开头，后接等长载荷。前 3 帧为 Noise 握手消息，其余均为加密后的传输明文，承载：
- UTF-8 JSON 文档（`{…}`）。
- 多分片 JSON 文档：首字节 `0x02`，后接分片序号（大端 `u16`）、分片总数（大端 `u16`）与片段数据（严格按序重组，同一时刻仅重组一份文档，总大小上限 4 MiB；违规则立即断开会话）。
- 类型化二进制帧：`0x01` 单流视频分块、`0x03` 剪贴板文件分块、`0x04` 音频数据包、`0x05` 隧道流字节、`0x06` 多显示器视频分块、`0x07` 经核验的 VNC UDP 媒体数据报，以及在协商 `compact-ctrl` 后的紧凑二进制控制帧（`0x08` RTT 探测/回显、`0x09` 光标、`0x0A` 帧确认）。

## 握手

采用 Noise `XX_25519_ChaChaPoly_BLAKE2s`，前导（prologue）为 `kyokai/session/v1`。双方每次会话生成全新的 X25519 静态密钥，并使用各自 Ed25519 设备私钥对 `kyokai/noise-static/v1 || noise_static_pub` 签名以证明身份。

| 帧 | 方向 | Noise 模式 | 载荷（JSON） |
|---|---|---|---|
| 1 | 控制端 → 被控端 | `e` | 空 |
| 2 | 被控端 → 控制端 | `e, ee, s, es` | `host_hello`：`protocol`、产品 `version`、AGPL `source` 地址、`features`、Ed25519 设备公钥与 `signature`、可选 `pq_kem` / `pq_device_key` / `pq_signature`、可选双签绑定的 `mygo_node_id`（`mygo_node_id_sig` 与 `mygo_node_id_pq_sig`）及可选公开友好名称 `name` |
| 3 | 控制端 → 被控端 | `s, se` | `client_hello`（启用 `pq-kem` 时封装于 `pq_sealed` 外壳中）：`protocol`、`version`、`features`、设备公钥与 `signature`、可选 `pq_device_key` / `pq_signature`、可选双签绑定的 `mygo_node_id`（`mygo_node_id_sig` 与 `mygo_node_id_pq_sig`）、请求的 `want` 权限、两组 OPAQUE 凭据请求（无密码请求时省略）、可选 `resume` 令牌与 `move` 标志、可选 `keys` 证明、`tunnel` 服务名、`nanokvm` 或 `watch` 标志以及控制端 `about`（面向未固定被控端仅含友好名称） |

双方声明 `node-id` 时，`mygo_node_id` 携带端点的规范 16 位小写十六进制 `4x4` `NodeID`（8 字节），同时保持基础协议 10 的 `signature` 与 `pq_signature` 不变以完整兼容旧版节点。`mygo_node_id_sig` 使用 Ed25519 对 `kyokai/node-id/ed25519/v1 || noise_static_pub || ed25519_pub || kem || node_id_bytes` 签名，`mygo_node_id_pq_sig` 使用 ML-DSA-65 对 `kyokai/node-id/mldsa65/v1 || noise_static_pub || ed25519_pub || kem || node_id_bytes` 签名（只要附带 `pq_device_key` 即强制要求；任何缺失或验签失败均按 `broken` 立即断开）。

地址探测（`session.identify`）与路径测速仅发送第 1 帧、验证第 2 帧签名后立即关闭，不在被控端创建会话。目标身份校验取决于控制端所拨标识（[identity-and-access.md](identity-and-access.md)）：按 **9 位旧版 ID** 拨号时核验 `identity::device_id(&host_key) == legacy_id`；按 **16 位十六进制 `4x4` `NodeID`** 拨号时核验 `host.mygo_node_id == Some(dialed_node_id)`（缺失或不匹配均判定 `wrong-device`），且两者均严格校验已固定的 `Ed25519` 与 `pq_key`。用户输入密码时仅向已固定公钥的被控端出示登录密钥，且仅在无密码确认、OPAQUE 校验通过或被控端公钥此前已固定时接受连接（否则判定 `wrong-device`）。被控端在入站确认卡片、会话列表与 `trusted_devices` 中优先展示经核验的控制端 `mygo_node_id`（仅对未携带 `mygo_node_id` 的旧版控制端回退显示 9 位旧版 ID）。`host_hello` 携带源码地址以满足 AGPL-3.0 第 13 条义务。

## 后量子加密

双方声明 `pq-kem` 与 `pq-identity` 后，在不增加任何额外往返的前提下叠加混合后量子保护层：

- **ML-KEM-1024 密钥封装（`pq-kem`）**：第 2 帧 `host_hello` 携带一次性 ML-KEM-1024 封装公钥（`pq_kem: {alg: "ml-kem-1024", ek}`）。第 3 帧以 `{protocol, pq_kem: {alg, ct}, pq_sealed}` 封装 `client_hello`，用 KEM 共享密钥、第 2 帧握手哈希 `h2` 与 `ct` 经 HKDF-SHA256 派生的密钥以 ChaCha20-Poly1305 加密。握手结束后，所有传输明文均双重加密：先使用由 KEM 共享密钥与最终握手哈希派生的双向计数密钥（`kyokai/pq-transport/c2h/v1` 与 `…/h2c/v1`）以 ChaCha20-Poly1305 密封，再由 Noise 加密（内层单帧上限 65,503 字节）。OPAQUE 上下文同步绑定 `HKDF(handshake_hash, kem_secret)`。
- **ML-DSA-65 设备签名（`pq-identity`）**：双方 hello 附带 `pq_device_key` 与 `pq_signature`（对 `kyokai/pq-static/v1`、Noise 静态公钥、Ed25519 设备公钥以及第 2 帧的 `ek` / 第 3 帧的 `ct` 签名）。双方将对端 ML-DSA-65 公钥与 Ed25519 一并固定，后续缺失或更换均按密钥变更拒绝。
- **强制策略**：开启**强制使用后量子加密**时，双向拒绝纯传统会话（`pq-required` / `denied`）。

## 密码认证

OPAQUE（`opaque-ke` 4：Ristretto255、TripleDH + SHA-512、Argon2id）在加密通道内执行，以被控端设备公钥为服务端标识，以握手哈希（后量子模式下结合 KEM 共享密钥）为上下文。控制端同时提交临时密码与固定密码两个槽位的凭据请求。

| 帧 | 方向 | 消息 |
|---|---|---|
| 4 | 被控端 → 控制端 | `challenge`：两个槽位各返回一条 OPAQUE 响应（未设置的槽位返回伪造响应，防止探测槽位状态） |
| 5 | 控制端 → 被控端 | `login`：密码解开的槽位编号、OPAQUE 完成载荷与控制端 `about`（若两个槽位均未解开则为空槽位） |
| 6 | 被控端 → 控制端 | `verdict`：同意（`granted` 权限、可选 `resume` 令牌、被控端 `about`、准入途径 `via`：`key`/`password`/`confirmation`/`resume`、供多流 QUIC/KCP 使用的 `media_key` 及严格仅在认证后公布本机纯净直连地址的可选 `direct_endpoints`），或拒绝（`password`、`denied`、`timeout`、`busy`、`rate-limited`、`absent`、`service-down`，绝不携带 `direct_endpoints`） |

无密码 `client_hello` 跳过第 4–5 帧，待被控端用户确认（最长 60 秒）后在第 4 帧直接返回 `verdict`。拒绝连接时，被控端刷新写出 `verdict` 并保持连接最多 3 秒等待控制端关闭，确保拒绝原因可靠送达。

## 密钥登录

向声明 `key-login` 的被控端连接时，`client_hello` 可携带最多 8 条 `keys` 证明（`{key, signature}`，对 `kyokai/key-login/v1 || h2 || host_device_key || controller_device_key` 签名，其中 `h2` 为第 2 帧后的握手哈希）。若某把已启用授权密钥验签通过，则跳过第 4–5 帧直接进入 `verdict`（请求额外权限时先走人工确认）；未知或停用密钥回退至密码或人工确认；已授权密钥验签失败按 `password` 拒绝。

## 断线恢复

非 `bye` 导致的意外断连可在 **60 秒**内恢复：控制端掉线瞬间立即重拨，随后每 3 秒重试一次，并在 `client_hello` 中携带上次 `verdict` 返回的单次 `resume` 令牌。

- 恢复令牌仅存于被控端内存，绑定控制端 Ed25519 公钥、ML-DSA-65 公钥、会话类型/服务（`ResumeKind`）与授权来源（`GrantOrigin`），在会话存活期及断线后 60 秒内有效（系统随机源异常时不签发）。
- 收到 `bye`、被控端手动断开、移除受信任设备或被新会话替代时令牌立即作废。更换密码、停用/删除准入密钥、关闭**无需确认即可连接**或收紧密码授权，会立即作废受影响的自动授权令牌；人工确认建立的会话除非移除受信任设备或停止服务，否则保留原授权。
- 有效令牌在第 3 帧后立即返回同意 `verdict`（延续原权限并签发新令牌）并接替原会话而不受 `busy` 限制。若被控端重启导致内存令牌丢失，控制端自动回退密钥/密码重新登录（原人工确认会话除外）。
- 桌面会话在途输入绝不重放。对声明 `move` 的被控端，恢复时在 `client_hello` 中附加 `move: true`。

## 会话消息

建立会话后，双方在二进制帧之外交换 JSON `{"type": …}` 消息：
- **保活与有序关闭**：每 5 秒交换 `ping` / `pong`（多流链路在 500 ms 无确认往返、单流 TCP 在 1 秒无消息时主动触发探测；[networking.md](networking.md#切换路径)），关闭时发送 `bye` 并最多等待 500 ms 待对端关闭，避免误判为异常掉线。连续 15 秒无任何帧则关闭会话。
- **写入优先级与有序队列**：桌面会话通过独立写入器按优先级调度明文：（1）紧急消息优先（输入、音频、帧确认、光标、延迟探测与 pong；帧确认/光标/pong 仅保留最新值，其余紧急队列上限 32 MiB）；（2）视频分块（`video-start` 与 `displays` 严格夹在旧帧与新帧之间）；（3）由剪贴板文本、图片、文件清单与文件数据共用的单一有序批量队列。新复制绝不插入正在发送的多分片文档中间，文件取消消息紧随其清单；发送剪贴板或文件分片前需等待队列中视频与批量明文少于 8 个且排队视频低于 128 KiB。等待队空期间若有更新的本地复制则直接替换旧项，已开始发送的文档保持完整，关闭共享则丢弃等待项。
- **剪贴板配额**：线缆文本上限 1 MiB UTF-8（完整 JSON 上限 4 MiB），PNG 图片上限 3 MiB（≤ 3840×2160），文件清单上限 1,000 项 / 1 GiB。[Android 本地 API](architecture.md#本地-api) 在提交至会话前对控制端 PNG 施加 786,387 字节上限。

## 媒体传输

- **视频分块（`0x01`）**：`[0x01, frame u32, chunk_idx u16, chunk_cnt u16, flags u8 (bit 0 = 关键帧), pts_us u64, payload]`（大端）。分块大小随码率自适应（高码率至 65,503 B、中码率 16 KiB、4 Mbit/s 以下 8 KiB，降低音频与输入队头阻塞）。新帧到达立即丢弃未拼完的旧帧；超过 `MAX_FRAME_BYTES`（32 MiB − 64 B）的帧直接丢弃；多流重组共享 48 MiB 上限。
- **编解码与画质协商**：控制端发送 `codecs`（`decode`、`i444`），被控端回复 `codec-offer` 与 `video-start`（`codec`、`width`、`height`、`i444`、`encoder`、`hardware` 及可选 `placeholder`、`size`）。控制端可发送 `codec`、`quality`（`preset`、`fps`、`i444`、`size`、`custom`）、`audio`（`on`，以 `0x04` 帧传输 10 ms 48 kHz 立体声 Opus）、`lock-after`、`display` 与 `display-config`（`dynamic-display` 动态分辨率或 macOS 虚拟视网膜显示器）。断线恢复时控制端在 `codecs` 之前重新发送 `quality`、`codec`、`audio`、`lock-after` 与 `displays-watch`。
- **流控与恢复**：控制端收到单帧最后一块后即入队累计 `received`（`frame` 或紧凑帧 `0x0A`），无需等待解码与绘制；被控端在途窗口满（每流 `3..=48` 帧）时暂停采集。若帧号跳跃或重组失败，控制端拦截后续依赖帧直至收到完整关键帧（帧号从 `u32::MAX` 回绕至 `0`；时间戳不决定帧序）。单流与多流模式切换会清理旧模式的排队画面与关键帧请求。控制端按需发送 `key-frame`（每流限 1 次/秒），5 秒无画面时发送 `no-picture`（`for_ms`、`why`：`decode-error` / `waiting` / `stale`）；被控端若有未确认的在途关键帧则不重复强制编码。
- **统计、光标、输入与操作**：被控端发送 `test-delay`（回显 `reply: true` 或紧凑帧 `0x08`）、`stats`（`delay_ms`、`fps`、`bitrate`、`encode_ms`、`frames`、`sent_bitrate`、`wire_bitrate`、`queue_ms`、`video` 及传输/底层遥测）、`cursor`（或紧凑帧 `0x09`）、`displays` 与 `actions`（`ctrl_alt_del`、`blocked`、`privacy`）。控制端发送 `input`（含 `input-sync` 对齐事件 `sync`）与 `action`（`lock`、`ctrl-alt-del`、`block`、`unblock`、`privacy-on`、`privacy-off`、`wake`）。
- **剪贴板与文件**：`clipboard`（`text`）、`clipboard-image`（`png`）、`clipboard-files`（`id`、`files`）、`files-get`、`files-stop`、`files-cancel` 以及 `0x03` `[0x03, offer_id u64, data]` 文件流帧。

## 同屏多显示器

协商 `multi-display` 后，控制端可发送 `displays-watch`（`indices`，最多 6 块屏幕；空列表切回单屏）。每块屏幕运行独立编码流：`video-start` 附带 `stream`，分块使用 `0x06` 帧（`[0x06, stream u8, …标准块头…]`），`received`、`key-frame`、`no-picture` 均带 `stream`，`cursor` 与指针 `input` 携带 `display`。单路画面卡顿不会阻塞其余屏幕。本地 API 中多显示器帧以包 `17`（`[17, stream, flags, time u64, data]`）传递。

## 服务隧道

协商 `tunnel` 后，`client_hello` 指定 `tunnel: "ssh" | "rdp" | "vnc"` 并仅申请对应权限（`use-ssh`、`use-rdp`、`use-vnc`）。被控端准入后拨号回环端口（先 `127.0.0.1` 再 `::1`，超时 3 秒，不通返回 `service-down`），连通后回复 `verdict`。流字节走 `0x05` 帧（经核验的 macOS VNC UDP 媒体走 `0x07` 帧；[remote-services.md](remote-services.md)）。静默 60 秒或收到 `bye` 即关闭。

双方均声明 `move` 时隧道支持**断线续传**：各自缓冲最多 16 MiB 未确认出站字节，每收 512 KiB 或 250 ms（至少每秒一次）发送 `got`（`n`）确认累计接收字节，恢复后先重传对方未确认字节。控制端静默 3 秒即自动在 60 秒内重拨恢复，被控端期间保持本地服务连接不中断。

## NanoKVM 会话

协商 `nanokvm` 后，`client_hello` 置 `nanokvm: true` 并仅申请 `use-nanokvm`。未开启共享或串口打不开返回 `service-down`，已被占用返回 `busy`。NanoKVM 会话不签发恢复令牌，在 Linux/Windows 被控端向 `codec-offer` 追加 `mjpeg`（原始），提供 `ctrl-alt-del` 与 `wake` 操作，不含声音、剪贴板、文件、显示器列表与光标消息。

## 状态查看者

协商 `status` 后，`client_hello` 置 `watch: true` 并仅申请 `see-status`。被控端仅在密码/密钥自动授权内静默放行（不弹窗、不发恢复令牌），每 2 秒推送 `system` 采样（`at`、`uptime_s`、`cpu`、`memory`、`gpu`、`disk`、`disk_io`、`net`、`battery`、`services`、`offers` 及可选 `direct_endpoints`，关闭按地址直连时以 `[]` 通知控制端清理陈旧的 `"auto"` 对端共享路径）；全部查看者均请求 `{"type": "pace", "slow": true}` 时放缓至每 5 秒。静默 15 秒或移除 `see-status` 授权即结束。

## 兼容性

协议版本号保持为 `10`，所有扩展能力均通过双方 `features` 标记显式宣告。携带 `features` 的对端会安全忽略未知消息类型、权限名与操作（若非空 `want` 全部为未知权限则拒绝为 `denied`）。协议版本不在 `10..=10` 范围内的对端按 `incompatible` 拒绝。

| 标记 | 能力 |
|---|---|
| `key-login` | 授权登录密钥认证（[identity-and-access.md](identity-and-access.md)） |
| `tunnel` | 回环服务隧道（`ssh`、`rdp`、`vnc`）及 `use-*` 权限 |
| `status` | 静默状态查看者（`system`、`pace`、`see-status`） |
| `input-sync` | 按下状态同步（`sync` 输入事件） |
| `wake` | 专用 `wake` 唤醒操作 |
| `recovery` | 查看器 `no-picture` 报告、`video-start.placeholder` 原因与 `stats.video` 状态 |
| `nanokvm` | Sipeed NanoKVM USB 会话（`use-nanokvm`） |
| `resolution` | 分辨率上限选择（`quality.size`、`video-start.size`） |
| `custom-quality` | 自定义画质百分比（`10–2000%`） |
| `lock-after` | Windows 被控端会话结束后自动锁屏 |
| `move` | 会话热迁移、可恢复隧道（`got`）与健康会话主动切路（[networking.md](networking.md#切换路径)） |
| `pq-kem` | 混合 X25519 + ML-KEM-1024 握手与双重密封传输 |
| `pq-identity` | ML-DSA-65 设备签名及防降级固定 |
| `multi-display` | 多显示器流 `displays-watch`、`0x06` 分块及按屏光标/指针路由 |
| `quic-v1` | 多流 QUIC（BBR + 控制/视频/批量流 + RFC 9221 数据报）及 HKDF 分通道密钥 |
| `kcp-v1` | 纯 Rust KCP-Turbo ARQ 多流与数据报传输，复用 UDP `47310` |
| `compact-ctrl` | 紧凑二进制控制帧（`0x08` RTT、`0x09` 光标、`0x0A` 确认） |
| `dynamic-display` | 动态分辨率调整与 macOS 虚拟视网膜显示器（`display-config`） |
| `node-id` | `host_hello` 与 `client_hello` 中双签绑定的 16 位十六进制 `4x4` `mygo_node_id` 及旧版 9 位记录原位升级（[identity-and-access.md](identity-and-access.md)） |

## 解析安全

所有入站帧均先校验长度再分配缓冲、先解密再反序列化为强类型 Rust 结构。未知的特性门控消息安全忽略，任何畸形帧直接断开会话而不触发 panic。随机化鲁棒性测试持续向握手、传输与身份备份解析器投喂截断、错帧与损坏数据，验证零崩溃且不破坏既有身份。
