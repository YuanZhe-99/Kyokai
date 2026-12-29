# 网络

Kyokai 设备通过三条互补通道彼此互联：通道 1 经由本机 **EasyTier MyGo 组网助手**（`mygo-netbridge/v1`）共享的 EasyTier 与 Tailscale 网络、通道 2 内嵌在 `kyokai-core` 中的自建 EasyTier 节点（`net.rs`，或可选的[官方 EasyTier 核心](#官方-easytier-核心)），以及通道 3 零固定端口 `_mygo._tcp.local.` 局域网 mDNS 发现与自动剔除代理网卡干扰的[按地址连接](#按地址连接)。三者均无需自建协调服务器，自建节点亦无需 TUN 虚拟网卡或管理员权限。

## EasyTier MyGo 组网助手接入

开启**通过 EasyTier MyGo 组网助手接入**（`UseAppAssistant`，默认**开启**）且同机桌面或 Android 设备正在运行 **EasyTier MyGo** 时，Go 引擎通过零轮询 `MyGo-Network/bridge.Manager` 连接组网助手（`mygo-netbridge/v1`，桌面端经 `bridge.sock`，Android 端经 `com.yuanzhe.easytiermygo.BridgeService` Binder `Os.socketpair`；零周期定时器，与管理套接字 `ctl.sock` 严格隔离且零网络密钥暴露）：

- **出站选路**：系统 TUN 或 Android VPN 已接管当前应用时直接走系统路由；用户态网络、排除 Kyokai 的 Android VPN 以及标记为 `via_socks5` 的端点必须经由本机回环 SOCKS5 代理（代理不可用时识别、探测与拨号均直接跳过该候选，绝不回退系统 DNS 或明文直连 TCP）。
  - 代理支持 TCP `CONNECT` 与 UDP `UDP ASSOCIATE`（中继或流式封装）。每个关联锁定首个合法本地发送方，Rust 仅接受协商中继发来的报文；每条入站虚拟 UDP 流绑定单一对端（来源变更须新建流）。对于字面 IP，`UdpHub` 核对内层 IP 与端口；对于域名，接受 `(域名, 端口)` 匹配的应答，或在该关联内锁定目标端口首次返回的 IP。
  - 发现记录按网络作用域区分跨网络相同端点，而手动输入地址与入站报文按 IP、前缀或域名归类（网段重叠时通配 UDP 可能无法唯一归属，且作用域元数据本身不强制绑定系统网卡）。`assistant.routes` 增量更新按网络类型、本地 `network_id`、`public_net_id` 与设备身份替换对应同伴组，同时保留同批次内已验证与未验证地址。探测键由 `(地址:端口, 代理, 网络作用域)` 组成。
- **被控端监听与回执**：提供被控服务的桌面端可在后台维持助手被动转发。关闭**接受地址直接连接**时，转发仅绑定回环地址及覆盖网网段非空的本机虚拟地址，绝不开放局域网通配监听。遇到 TCP 端口冲突时，核心先尝试在所需接口上预留统一的替代端口再替换工作套接字（预留失败时可能仅覆盖部分接口）。
  - `assistant.sync` 返回 `inbound_port`、`inbound_protocols` 与 `inbound_error`。具备协议回执时，注册服务必须包含 TCP；UDP 绑定失败时仅公布 TCP，协议集为空则撤销注册（在首次收到核心代次或协议回执前，Go 为兼容旧核心假定 TCP 与 UDP 均就绪，但单一公共端口/协议回执本身不代表所有网卡均可达）。桌面端通过原生 IPv4 回环转交委托网络时，核心的专用回环 TCP 监听回执、本应用确认注册的服务端口与目标网络的 `loopback_tcp_ports` 必须一致（覆盖网与回环合并的回执无法证明具体绑定套接字；省略回执的旧核心保留既有回退策略，旧版主机名广播偏好继续生效）。
- **挂起与恢复**：提供被控服务的桌面端采用 `BackgroundPassiveInbound`；未开启被控服务的桌面端与 Android 控制端在后台无活动会话满 15 秒后按 `BackgroundSuspend` 挂起——Go 暂停发现、清空补充节点、关闭本地代理、同步 `suspended: true` 并释放桥接，Rust 则阻止自建节点启动或重启、关闭通配监听与官方核心监听，仅在桥接仍活跃且明确请求被动转发时保留对应监听（挂起快照不请求任何转发）。回到前台或有活动唤醒时重新开放桥接，并按当前加入意图与仲裁结果恢复同步。
- **设备发现**：`peerdisc` 合并共享网络记录、服务识别结果与独立的 `_mygo._tcp.local.` 局域网 mDNS。仅当桌面端开启被控服务、允许按地址连接、持有有效设备 ID 且按上述回执规则确认监听就绪时，才在局域网发布 mDNS 公告。打开网络设置、点击**刷新**或按设备 ID 连接均可按需触发发现（读取快照时核验 `ValidUntil` 有效期；旧版 ID 查询命中后替换补充记录并最多保留 30 秒，遇助手或节点变化及挂起立即失效）。
- **重复组网仲裁与旧版主机名广播（`MyGo-Network/arbitrator`）**：`kyokai-core` 在 Rust 内部单向计算每个已保存网络的 `public_net_id`（`SHA-256("mygo-netkey-pub\x00" || EasyTierKey(name, secret))[:16]`，16 字节 / 32 位小写十六进制），绝不跨 FFI 传出 `network_secret`。当 EasyTier MyGo 中已有相同活动网络时，`assistantManager.arbitrateLocked` 自动暂停重复的自建节点（`paused_by_assistant`，状态为 `paused`，断开后经一次性 3 秒防抖恢复）。桌面被控端开启**向旧版 1.5 客户端广播独立主机名**（`KeepLegacyHostBroadcast`，桌面默认**开启**、Android 为**关闭**）时保留 `Kyokai-<9 位 ID>` 广播供旧版控制端发现；关闭后通道 2 改为广播规范主机名 `peerdisc.FormatMeshHostname("kyokai", nodeHex, actualPort)`（`kyokai-<16hex>-<4hexport>`）。 断开防抖期间，重复节点仍暂停，助手路径已不可用。期间退出该网络后不会自动恢复。 引擎在状态锁外读取配置，回锁后仅接受请求序号和状态修订号均有效的结果。排队路径在拨号和交付前重新核对，迁移只计入当前批次的探测样本，旧连接结果无法清除较新的故障记录。

## 节点配置

| 配置项 | 说明 |
|---|---|
| 实例 ID | 基于 9 位旧版设备 ID 计算的 UUIDv5（命名空间 `6b796f6b-6169-4e00-8000-000000005331`），所有自建网络一致 |
| 主机名 | 桌面开启 `KeepLegacyHostBroadcast` 时为 `Kyokai-<9 位旧版 ID>`，否则为编码实际宿主端口的规范格式 `kyokai-<16hex>-<4hexport>`（`peerdisc.FormatMeshHostname`） |
| 实例名 | `kyokai-<网络 ID>` |
| TUN | 关闭（`no_tun`）；全部流量走 EasyTier 进程内数据面（`smoltcp`） |
| 虚拟地址 | 由 EasyTier DHCP 分配 IPv4 |
| 监听端口 | 开启**尝试直连**（默认）时，在全网口绑定 `47311–47320` 中首个 TCP 与 UDP 均空闲且未被同引擎其他节点占用的端口（关闭或端口全满时不监听） |
| 直连路径 | 默认开启（`direct`，特权助手模式下恒为开启）：启用 UDP 打洞、STUN 与直连监听并优先 UDP（`default_protocol`）。关闭后停用打洞、STUN 与监听，不开放任何入站套接字（NAT 显示 `unknown`），仅主动连接已监听对端（TCP 优先）或经服务器中继。TCP 打洞与 UPnP 未编入构建 |
| 数据面白名单 | 放行 TCP 与 UDP `47310` 端口（当宿主 `47310` 被占用而启用动态回退端口时一并放行回退端口）；来自虚拟网络的其他端口流量一律丢弃 |
| 代理入站与外部网络 | 禁用 EasyTier QUIC/KCP 代理入站（`disable_quic_input`、`disable_kcp_input`）与跨网络中转（`private_mode`）；Kyokai 会话直接在 `kyokai-core` 数据面 `47310` 端口终结 |
| 路由策略 | 默认最少跳数；开启**延迟优先路由**（`latency_first`）时优先最低延迟路径 |
| 会话传输 | `auto`（默认）、`quic`、`kcp` 或 `tcp`：`auto` 在 UDP `47310` 上拨号原生 QUIC（BBR 拥塞控制、独立控制/视频/批量流及用于音频/光标/RTT 探测的 RFC 9221 不可靠数据报），并以 Happy-Eyeballs（350 ms 错峰）回退至 TCP `47310` 以兼容纯 TCP 节点、官方核心或禁 UDP 链路；`kcp` 运行纯 Rust KCP-Turbo ARQ（10 ms 节拍、30 ms 最低 RTO、1.5× 退避、fast-resend=2、32 位 SACK 位图、独立流 + 零队头阻塞数据报），通过首字节第 6 位与 QUIC 干净复用 UDP `47310` |
| Tokio 运行时 | 由 `kyokai-core` 持有并供全部节点与会话共享：逻辑 CPU 核数的一半（钳制在 `2..=4` 个工作线程） |
| 前向纠错 | `udp_fec`（`auto`、`on`、`off`）：`on` 在 UDP 链路开启 EasyTier `enable_udp_fec`（每 5 个数据包附带 1 个冗余修复包）；`off` 关闭；`auto` 仅为 `tcp` 会话开启以防止单包丢失拖垮 TCP，而 `quic`/`kcp` 交由自身快速 ARQ 恢复，避免窄带承受固定 20% 冗余开销 |

修改单个网络仅重启该节点；切换**尝试直连**会重启全部已加入节点。

### 进程内 TCP 协议栈（`smoltcp`）

经由 EasyTier 数据面的 TCP 会话运行在 Kyokai 本地引入并修改的 `smoltcp` 0.14.0（`core/third_party/smoltcp`，启用 `socket-tcp-cubic`）上，收发缓冲均为 128 KiB。发送消息后不逐条强制 flush（仅发送 `bye` 时短暂等待），避免音视频与输入被串行限制在每 RTT 一条消息。针对交互式弱网链路所做改动记录于 `core/third_party/smoltcp/KYOKAI.md`：

- **200 ms 最低 RTO**（替代默认 1,000 ms），使高速链路上的零星丢包快速重传。
- **RFC 6675 SACK 恢复**，在一两个 RTT 内修复同一窗口中的多处丢包，并将搭便车携带在回传视频上的重复 ACK 纳入统计。
- **按确认字节增长的 CUBIC** 与类似 Veno 的随机丢包识别（无排队积压的随机丢包仅降窗 10%，真实拥塞排队降窗 30%）。
- **尾包丢失探测（RFC 8985）**，在 `max(2 × srtt, 25 ms)`（单段额外加 10 ms 延迟确认余量）后主动重发尾段而不骤降 `cwnd`。

## 网络设置

最多保存 **8 个网络**，每个网络可配置最多 8 条服务器 URL（`tcp`、`udp`、`ws`、`wss`、`quic`、`wg`；拒绝 `faketcp` 及不支持协议）、网络名称（≤ 64 字符）、网络密钥、可选显示名称与 `joined` 开关。每个网络以随机 16 位十六进制 ID 标识，整体存于加密的 `secrets.bin` `networks` 条目中（[security.md](security.md)）。少于 16 字符的密钥会被标记为弱密钥。

每个网络必须同时具备服务器地址与网络名称；不允许同时加入两个名称与密钥完全相同的网络。移除网络会断开该节点并彻底删除其配置与密钥。若按 IP 或域名直连，无需加入任何 EasyTier 网络（[按地址连接](#按地址连接)）。

**按设备 ID 连接**：同时接受统一的 `4x4` ID 与 9 位旧版 ID。自建网络优先匹配规范主机名或已知缓存别名；若统一 ID 未直接命中主机名，核心按 `(网络, IP)` 去重后在公告端口或默认端口并行探测最多 32 个旧名候选，即便先返回的结果失败也会继续收集其余响应。经验证的 ID 映射在内存中缓存 5 分钟，原位升级已保存主机 ID 时始终严格核验其固定的密码学身份。

## 直连路径

**尝试直连**（`direct`，跨网络全局生效，默认开启）启用 UDP 打洞、STUN 与 TCP/UDP 直连监听（`47311–47320`）。由于许多家庭与办公路由器不支持 NAT 回环，直连监听使同一局域网内的设备可直接互连（局域网内只需至少一端开启即可）。Windows 开启监听可能触发一次防火墙弹窗（安装特权助手时会自动添加 `Kyokai helper` 入站放行规则）；macOS 首次局域网直连会请求本地网络权限（root 守护进程除外）。

在**免授权**模式下关闭该开关后，节点会设置 `disable_udp_hole_punching`、`disable_tcp_hole_punching`、`disable_sym_hole_punching`、`disable_upnp` 并清空 STUN 服务器列表（但**不**设置 `disable_p2p`，从而保持零入站端口的同时仍可主动直连已监听的对端）。

## 按地址连接

无需加入任何 EasyTier 网络，控制端可直接输入被控端的 IP 地址、域名或 URL（支持 `http://`、`https://`、`tcp://`、`kyokai://`，自动剥离协议前缀与尾部路径/查询/锚点并归一化为 `host` 或 `host:port`，默认端口 `47310`，亦支持 `[ipv6]:port`）。`MyGo-Network/netaddr` 与 `dialer` 在枚举和解析地址时自动排除代理 TUN 网卡、`198.18.0.0/15` Fake-IP、Android 蜂窝 CGNAT（`rmnet`/`ccmni`/`pdp_ip`/`clat`）、`100.100.100.1`/`100.100.100.2`/`100.100.100.53` 哨兵地址以及裸覆盖网后缀（`et.net`、`<tailnet>.ts.net`、`mygo.internal`），并在显式连接时将 `.ts.net`、`.et.net` 与 `.mygo.internal` 查询限定在所选助手 DNS 或对应 MagicDNS 解析器（复用已保存覆盖网路径时，原生传输先核实目标网络及必需代理，在单一专用解析器上为 A 与 AAAA 请求共享 800 ms 时限，仅接受直接匹配问题的应答，遇截断或需继续追踪别名的结果直接失败而不回退系统 DNS；手填 `.local` 域名保留系统解析，通配 UDP 监听无法确认本地目的 IP 时须另有独立的直连授权）。原生传输在建立 TCP 或 UDP 套接字前过滤解析结果。控制端先读取 `host_hello`（`session.identify`，[protocol.md](protocol.md)）获知应答方的 `4x4` `NodeID`（及旧版 ID），再建立完整的认证加密会话，并将该地址保存为已知主机的一条手动路径。

桌面端被控端默认开启**设置 › 网络 › 接受地址直接连接**（已保存的既有用户设置保持不变；仅作控制端的 Android 设备仍默认关闭）。开启后，引擎在所有 IPv4 与 IPv6 地址（IPv6 套接字启用 `IPV6_V6ONLY`，IPv4 映射地址按 IPv4 处理）优先绑定 `47310` 端口（若 `47310` 被其他进程占用，通过 `listen_dynamic_tcp` 自动回退至系统分配的空闲端口 `:0`），并在读取任何字节前直接断开不在允许网段内的连接。默认允许网段涵盖 RFC 1918 私有 IPv4（`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`）、链路本地（`169.254.0.0/16`）、CGNAT / Tailscale（`100.64.0.0/10`）以及 IPv6 ULA（`fc00::/7`）与链路本地（`fe80::/10`），最多可自定义 32 条。连接建立后的握手、密码、确认与限流规则与网络路径完全相同。

当**接受地址直接连接**开启且被控服务处于启用状态时，Go 引擎会将本机已检测到的纯净直连端点（局域网 IP、`.local`、Tailscale `100.x` / `*.ts.net`、EasyTier `10.x` / `*.et.net` 与 `*.mygo.internal`——即便本机已启用 EasyTier MyGo 组网助手也始终保留 EasyTier 与 Tailscale 虚拟 IP 与域名，确保运行独立客户端的远端对端仍可直接连通）以及可选的用户自填**对外公布地址**（`by_address.announced`，用于端口映射 DDNS 或 URL）推送至 `kyokai-core`，经 `by_address.ranges` 与禁用地址过滤并去重后上限 12 条。关闭**接受地址直接连接**或被控服务设为 `none` 时，被控端公布空列表（`[]`），使控制端立即清理陈旧的对端共享路径。公布端点**严格仅在密码学认证通过后**随同意 `verdict` 及已认证 `watch` `system` 采样发送，绝不在认证前泄漏（[protocol.md](protocol.md)）。 本地 `assistant.sync` 请求省略 `direct_endpoints` 时保留上次检测结果，传 `[]` 则撤回。Go 显式发送列表。端口变化会使检测结果失效，核心按地址监听的实际端口过滤检测条目。 Go 检测器只返回列表，因此枚举失败且无结果时也可能撤回地址。

## 路径

每个已知主机维护一组**路径**：活动的 EasyTier MyGo 组网助手路径（EasyTier 与 Tailscale）、已加入的自建 EasyTier 网络、最多 **8 条手动地址**（`source: "manual"`，用户保存的 IP、域名或 URL，默认端口 `47310`，永不自动删除），以及最多 **12 条对端共享地址**（`source: "auto"`，在认证会话与状态查看后通过 `sync_auto_routes` 自动同步，剔除回环、Fake-IP、哨兵、链路本地、裸后缀与控制端本机非回环接口 IP，并在替换陈旧自动项时保留未变地址的 `RouteStats`），均通过 `routes.set`（**地址…**）管理。`NetworkDevice` 在保持按设备去重汇总的同时独立保留 `kyokai_path` 与 `assistant_path` 通道状态，使桌面端与 Android 路径选择器能够并列呈现**自动**（`""`）、**EasyTier MyGo**（`"assistant"`）、**Kyokai 网络**（`"kyokai"`，并向后兼容旧版 `"network"`）以及手动/对端共享直连地址。活动会话通过 `route_kind` 报告当前路由类型（`kyokai`、`assistant-easytier`、`assistant-tailscale` 或 `direct`）。路径仅指明“去哪里找设备”，不影响密码学身份校验或恢复令牌的有效性。

- **自动**：在连接与恢复时综合评估自建网络、共享网络、局域网发现及已保存地址。首次拨号并行执行自建网络查找与地址探测；重拨或已有验证通过的发现端点时先使用缓存样本并异步刷新。TCP `host_hello` 用于核验该端点上的服务身份（不代表 UDP 可达或已获登录授权）。排序综合身份匹配、失败次数、有效吞吐、RTT 以及直连/中继拓扑，候选间隔 300 ms 错峰尝试，遇到 `wrong-device` 时其余候选继续有效。
- **EasyTier 故障切换**：断线重连轮到 EasyTier 网络路径时，每个已加入网络的首个候选会同时起拨（同一网络其余候选保持 300 ms 错峰），`auto` 传输在内嵌数据面上同时竞速 QUIC 与 TCP。仅胜出链路进入会话认证，遇到错误设备或密钥变更时较慢候选仍保持有效。
- **固定路径**：`assistant` 仅尝试组网助手共享网络；`kyokai` 先尝试自建网络候选，再尝试已委托的 EasyTier 候选（按 `public_net_id` 匹配已加入且暂停的配置，或在存在委托配置时兼容缺失双网络 ID 的旧版 EasyTier 记录；跨多网络的原始记录仅保留首个网络类型）。旧偏好值 `network` 在有自建节点运行时沿用 `kyokai`，无自建节点运行时同时涵盖助手与局域网发现。固定到某条具体地址时仅拨号该地址。
- **路径记忆（`RouteMeter`）**：记录上次成功时间、连续失败次数、平滑 RTT 与有效吞吐（仅在活动视频流达到足够吞吐或出现排队拥塞时更新，因此静止画面或低画质预设不会误判高速路径为慢速）。主页显示期间每 60 秒后台探测最多 16 台带地址设备的延迟（`routes.probe`）。 后台路径探测在进程内共享 16 个并发名额，每设备最多 8 个，取得名额后才开始计算 3 秒查询时限。旧批次不能覆盖新样本。相互重叠的批次仍可能重复探测。

## 切换路径

NAT 映射老化、Wi-Fi 切换或拔网线常造成无声断链，TCP 与 EasyTier 往往需十余秒才能察觉，因此 Kyokai 会话主动监测链路活性：

- **控制往返活性检测**：会话要求得到确认的控制消息往返（QUIC/KCP 上为可靠 `pong` 或延迟探测回包；持续前进的帧确认证明控制端到被控端方向通畅）。单向到达的音视频或光标包不能证明反向控制链路存活。多流会话在 500 ms 无确认往返后发送 ping，超时窗口为 `10 × RTT`（钳制在 `1–2 秒`，单向流或无 RTT 样本时为 `2 秒`）。单流 TCP 在 1 秒后发送 ping，超时窗口 2 秒（不支持 `move` 的旧对端为 6 秒）；若 TCP 仍在持续收到画面，首次未按时收到控制回包时会宽限一个探测窗口，避免控制回包排在视频队列后引发误重连，同时保持输入暂停直至收到确认。超时后控制端跳过 3 秒间隔立刻重拨。
- **视频流异常检测**：在 QUIC 与 KCP 上，若独立视频流在控制流仍存活的情况下出错或到达 EOF，会话会立即判定链路故障并触发正常恢复（静止画面、迟到确认或单包数据报丢失不会触发）。
- **主动断开失效直连**：在 Kyokai 网络上发生静默超时时，双方调用 `net::drop_direct` / `close_direct`（对同一对端每 30 秒最多一次），让 EasyTier 立即切回中继转发而不必干等其 ~12–15 秒的死链超时；底层链路恢复后，EasyTier 连接器会自动重新建立直连。官方 EasyTier 核心由其自身管理对端链路。
- **健康会话主动迁移**：在**自动**模式下且对端声明 `move` 时，每 30 秒重新评估一次路径。若另一条路径连续两次明显更优（RTT 不足当前一半且至少低 20 ms，或相对当前中继路径为直连且不更慢），会话会在每分钟至多一次的节拍下无缝迁移——桌面会话热恢复，可恢复隧道不断流且不丢不重（[protocol.md](protocol.md)）。 局域网会话记录为 `direct`。迁移依据实际路径类型排除当前发现端点，不将其保存为手动地址。

## 单向路由

当一侧节点因短暂卡顿清理了超时对端路由而中继误认为路由已同步时，网络可能陷入单向不可达状态：

- **检测（`net::Stale`）**：非状态订阅拨号对同一目标主机的每个失败自建网络每轮最多计一次失败；会话获准仅清除实际承载该会话的网络计数（其余网络的失败计数保留），仅当当轮拨号未获应答且对应网络累计至少两次失败时才触发恢复。
- **自动恢复**：若该网络当前未承载其他活动或待确认会话（`session::network_busy`），控制端自动重启该网络的内嵌节点一次（`Network::restart_node`，每网络每 10 分钟最多一次、每会话最多一次），重新广播路由并最多等待 30 秒（`await_routes`）。
- **手动触发**：若该网络正承载其他活动会话，失败状态会附带 `restart_network`，由用户在查看器点击**重启网络并重新连接**（命令行 `kyokai network-restart --network ID`，本地 API `network.restart`）。

## 状态汇总

`kyokai-core` 每 2 秒读取一次节点快照（超过 10 秒未更新视为 `connecting`）。刷新状态时，Go 引擎按配置顺序合并公开的分网络快照供界面展示（完全平局保留首个设备），实际会话路由仍由核心决策；`network.get` 向兼容调用方投影首个网络配置。

| 字段 | 含义 |
|---|---|
| `state` | `off`、`connecting`、`online`、`paused`（由 `paused_by_assistant` 交由 EasyTier MyGo 接管的单个网络）或 `error`（汇总规则：任一已加入网络或组网助手网络在线则 `online`，任一连接中则 `connecting`，全部活动网络失败才 `error`） |
| `error` | 节点启动失败原因 |
| `address` | 分配到的虚拟 IPv4 地址（汇总取首个在线网络） |
| `nat` | STUN 探测的 NAT 类型（`unknown`、`open`、`no-pat`、`full-cone`、`restricted`、`port-restricted`、`symmetric`、`symmetric-easy`、`symmetric-firewall`） |
| `listen_port` | 当前直连监听端口（`47311–47320`） |
| `devices` | 网络可达的 Kyokai 设备：广播设备 ID、`direct`/`relay`、延迟（ms）、可选公开友好名称 `name`、独立的 `kyokai_path` / `assistant_path` 通道可达快照及 `lan`（内嵌后端检测到中继对端的 `GetIpList` 接口地址落在本机私有 IPv4 网段内时为真，每分钟至多探测一次、超时 3 秒） |
| `networks` | 按添加顺序排列的分网络状态（`id`、`label`、`joined`、`public_net_id`、`delegated_to_assistant`、`legacy_broadcast_active` 及上述字段），配合 `Status.assistant` 展示 EasyTier MyGo 共享网络 |
| `unreachable` | 使用官方 EasyTier 核心时，提示本机回环 `47310` 端口被占用，导致其他设备无法连入 |

## 官方 EasyTier 核心

在**设置 › 网络 › 运行于**中，桌面用户可将后端从内置 **Kyokai 网络**切换为官方 EasyTier `2.6` 或 `2.7` 发布版（`cores.list`、`cores.install`、`network.backend`，命令行 `kyokai network-backend --easytier TAG`）。发布包从 GitHub 下载并在解压前校验 GitHub 公布的 SHA-256，安装至 `<state>/cores/<tag>/`。不包含 `easytier-mini`，因其在无 TUN 模式下缺少 SOCKS5 入口与回环虚拟地址转发能力。

每个已加入网络以隐藏子进程运行独立 `easytier-core`（`external.rs`，丢弃标准输出与标准错误以免泄漏配置中的密钥）：
- **TOML 扩展选项**：将 Kyokai 基础配置与单网络的 **EasyTier 选项**合并，禁止覆盖 Kyokai 托管键（`external::OWNED`：实例身份、名称、服务器、入口、白名单、`no_tun`、代理禁用项、`private_mode`）。合并结果经 `--check-config` 校验后短暂写入仅属主可读的 `<state>/cores/run/<id>.toml`，待 RPC 端口就绪（或下次启动清理）后立即删除。
- **数据通路与状态**：出站通过官方核心的本地 SOCKS5 入口拨号 `<虚拟 IP>:47310`；入站由核心转发至 `127.0.0.1:47310`（未固定对端共享回环限速，已固定设备仍按公钥独立限速）。节点信息仅通过 `easytier-cli -o json peer` 读取（绝不调用含 `network_secret` 的 `node`）。切回 **Kyokai 网络**时若存在自定义 TOML 选项会先提示确认。

## 信任边界

EasyTier 被严格视为不可信传输管道。同网络内任何成员均可任意广播 `instance_id` 或主机名，因此 `devices` 中的设备 ID 仅作寻址线索。每个 Kyokai 会话均在数据面之上运行独立的端到端密码学认证与混合后量子加密。

## 构建说明

`kyokai-core` 仅启用 EasyTier 的 `smoltcp`、`aes-gcm`、`dhcp-ipv4`、`dns-resolver`、`websocket`、`quic` 与 `wireguard` 特性（排除 TUN、`faketcp`、`upnp` 与 `tcp-hole-punching`）。`core/third_party/thunk-noop` 替代 `thunk-rs` 以保持 Windows 静态 CRT 链接，`scripts/protoc.sh` 提供锁定且经 SHA-256 校验的 `protoc` 编译器（[development.md](development.md)）。
