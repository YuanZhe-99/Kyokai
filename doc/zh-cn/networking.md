# 网络

Kyokai 设备通过三条互补通道彼此互联：通道 1 经由本机 **EasyTier MyGo 组网助手**（`mygo-netbridge/v1`）共享的 EasyTier 与 Tailscale 网络、通道 2 内嵌在 `kyokai-core` 中的自建 EasyTier 节点（`net.rs`，或可选的[官方 EasyTier 核心](#官方-easytier-核心)），以及通道 3 零固定端口 `_mygo._tcp.local.` 局域网 mDNS 发现与自动剔除代理网卡干扰的[按地址连接](#按地址连接)。三者均无需自建协调服务器，自建节点亦无需 TUN 虚拟网卡或管理员权限。

## EasyTier MyGo 组网助手接入

开启**通过 EasyTier MyGo 组网助手接入**（`UseAppAssistant`，默认**开启**）且同机桌面或 Android 设备正在运行 **EasyTier MyGo** 时，Go 引擎通过零轮询 `MyGo-Network/bridge.Manager` 连接组网助手（`mygo-netbridge/v1`，桌面端经 `bridge.sock`，Android 端经 `com.yuanzhe.easytiermygo.BridgeService` Binder `Os.socketpair`；零周期定时器，与管理套接字 `ctl.sock` 严格隔离且零网络密钥暴露）：

- **共享 EasyTier 与 Tailscale 多数据面传输（`QUIC-BBR` + `KCP-Turbo` + `TCP`）**：
  - **`tun` / `android_vpn`**：`kyokai-core` 直接通过系统 TCP 与 UDP（`UdpHub`，优先 `:47310` 并支持动态端口回退）拨号对端虚拟 IP 与作用域域名；在未开启面向局域网/公网的**接受地址直接连接**时，仅在 `127.0.0.1`（承载融合模式用户态回环转发）及系统已分配的组网助手 `overlay_local_ips`（独立 TUN 网卡，绝不在通配物理网卡上监听）绑定 TCP 与 UDP，且仅放行本机回环与组网助手 `overlay_cidrs`（为空时失效关闭，并受被控访问开关门控）。
  - **`userspace_socks5`（桌面免授权模式）/ `android_userspace`（Android 无系统 VPN 协同模式，可与第三方系统 VPN 并存）**：Go 引擎将 `bridge.OpenSOCKS5` 桥接至仅监听本机回环的 RFC 1928 SOCKS5 适配器（`endpoints.ListenDynamicTCP("127.0.0.1", 0)`，在 `socks5.rs` 中同时支持 TCP `CONNECT` 与含无端口流式分帧在内的 UDP `UDP ASSOCIATE`），并将 `bridge.ListenInbound` 入站虚拟流转发至 `127.0.0.1:<实际端口>`，无需系统 TUN 或 `VpnService` 即可跑满多流 QUIC-BBR 与 KCP-Turbo。
- **零轮询生命周期、Android `BackgroundSuspend` 与 `peerdisc` 统一发现**：
  - 开启入站访问的桌面被控端在 `bridge.BackgroundPassiveInbound` 下维持被动 `ServiceRegistration`（`{AppID: "com.yuanzhe.kyokai", AppName: "Kyokai", Service: "kyokai", Port: actualPort, Protos: ["tcp", "udp"], Meta: {"node_id": ..., "name": ..., "legacy_id": ..., "kyokai_legacy_id": ...}}`），无界面附着时自动关闭 `OpWatch`，仅在存在活动控制会话或无人值守被控服务时持有唤醒租约。
  - Android 仅控制端构建启用 `bridge.BackgroundSuspend`，严格仅在远程会话打开期间持有 `AcquireActivity` 租约：切入后台且无活动会话满 15 秒后，`bridge.Manager` 自动关闭 `OpWatch`、暂停 `peerdisc` / `landisc` 与自建 EasyTier 节点（`assistant.sync` `suspended: true`），并调用 `androidhost.CloseBridge()`（`MyGoBridgeClient.close()` -> `unbindService`）实现后台 0% CPU / 0 mAh 耗电。
  - `peerdisc.Engine`（`EnableLAN: true`）在每个已连接共享网络下发现通道 1 Kyokai 主机（`SharedNetwork.Devices`）：综合已验证 `service == "kyokai"` 注册、规范 `kyokai-<16hex>-<4hexport>` 与旧版 `Kyokai-<9 位 ID>` 主机名，以及严格按需缓存的 `ProbeEndpoint` 探测（仅在打开**设置 › 网络**、点击**刷新**或拨号未知 `NodeID` 触发 `ResolveNodeID` 时经 `session.identify` 执行）；同时在通道 3 发现 `_mygo._tcp.local.` 局域网 mDNS 主机（`AssistantStatus.LANDevices`，仅在桌面开启被控服务与**接受地址直接连接**时广播，Android 永不广播），并将全部端点同步至 `kyokai-core`，确保即使关闭全部 Kyokai 自建网络也能仅凭 `NodeID` 独立连通。
- **重复组网仲裁与旧版主机名广播（`MyGo-Network/arbitrator`）**：`kyokai-core` 在 Rust 内部单向计算每个已保存网络的 `public_net_id`（`SHA-256("mygo-netkey-pub\x00" || EasyTierKey(name, secret))[:16]`，16 字节 / 32 位小写十六进制），绝不跨 FFI 传出 `network_secret`。当 EasyTier MyGo 中已有相同活动网络时，`arbitrator.Arbitrator.ManagerHook` 自动暂停重复的自建节点（`paused_by_assistant`，状态为 `paused`，断开后经一次性 3 秒防抖恢复）。桌面被控端开启**向旧版 1.5 客户端广播独立主机名**（`KeepLegacyHostBroadcast`，桌面默认**开启**、Android 为**关闭**）时保留 `Kyokai-<9 位 ID>` 广播供旧版控制端发现；关闭后通道 2 改为广播规范主机名 `peerdisc.FormatMeshHostname("kyokai", nodeHex, actualPort)`（`kyokai-<16hex>-<4hexport>`）。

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

**按设备 ID 连接**：控制端支持按 `4x4` `NodeID` 或 9 位旧版 ID 拨号。在自建 EasyTier 网络上拨号 `4x4` `NodeID` 时，若 `KnownHost.legacy_id` 已缓存映射则立即匹配 `Kyokai-<legacy_id>`，否则对在线 `Kyokai-*` 节点并行发起单次往返 `session.identify`（`:47310`）探测并缓存该 `NodeID` 的持有者。所有路由到目标设备的组网助手网络与已加入自建网络各提供最多 3 个候选地址（避免单一网络内的冒名节点挤占候选名额），按直连优先、低延迟优先排序，再由密码学握手确认真实身份。会话掉线时会在当前所有可用的组网助手与自建网络上自动恢复。

## 直连路径

**尝试直连**（`direct`，跨网络全局生效，默认开启）启用 UDP 打洞、STUN 与 TCP/UDP 直连监听（`47311–47320`）。由于许多家庭与办公路由器不支持 NAT 回环，直连监听使同一局域网内的设备可直接互连（局域网内只需至少一端开启即可）。Windows 开启监听可能触发一次防火墙弹窗（安装特权助手时会自动添加 `Kyokai helper` 入站放行规则）；macOS 首次局域网直连会请求本地网络权限（root 守护进程除外）。

在**免授权**模式下关闭该开关后，节点会设置 `disable_udp_hole_punching`、`disable_tcp_hole_punching`、`disable_sym_hole_punching`、`disable_upnp` 并清空 STUN 服务器列表（但**不**设置 `disable_p2p`，从而保持零入站端口的同时仍可主动直连已监听的对端）。

## 按地址连接

无需加入 EasyTier 网络，控制端可直接输入被控端的 IP 地址、域名或 URL（支持 `http://`、`https://`、`tcp://`、`kyokai://`，自动剥离协议前缀与尾部路径/查询/锚点并归一化为 `host` 或 `host:port`，默认端口 `47310`，亦支持 `[ipv6]:port`）。`MyGo-Network/netaddr` 与 `dialer` 在枚举和解析地址时自动排除代理 TUN 网卡、`198.18.0.0/15` Fake-IP、Android 蜂窝 CGNAT（`rmnet`/`ccmni`/`pdp_ip`/`clat`）、`100.100.100.1`/`100.100.100.2`/`100.100.100.53` 哨兵地址以及裸覆盖网后缀（`et.net`、`<tailnet>.ts.net`、`mygo.internal`），并在可用时直接通过 MagicDNS 或组网助手 DNS 解析 `.local`、`.ts.net`、`.et.net` 与 `.mygo.internal` 域名。控制端先读取 `host_hello`（`session.identify`，[protocol.md](protocol.md)）获知应答方的 `4x4` `NodeID`（及旧版 ID），再建立完整的认证加密会话，并将该地址保存为已知主机的一条手动路径。

桌面端被控端默认开启**设置 › 网络 › 接受地址直接连接**（已保存的既有用户设置保持不变；仅作控制端的 Android 设备仍默认关闭）。开启后，引擎在所有 IPv4 与 IPv6 地址（IPv6 套接字启用 `IPV6_V6ONLY`，IPv4 映射地址按 IPv4 处理）优先绑定 `47310` 端口（若 `47310` 被其他进程占用，通过 `listen_dynamic_tcp` 自动回退至系统分配的空闲端口 `:0`），并在读取任何字节前直接断开不在允许网段内的连接。默认允许网段涵盖 RFC 1918 私有 IPv4（`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`）、链路本地（`169.254.0.0/16`）、CGNAT / Tailscale（`100.64.0.0/10`）以及 IPv6 ULA（`fc00::/7`）与链路本地（`fe80::/10`），最多可自定义 32 条。连接建立后的握手、密码、确认与限流规则与网络路径完全相同。

当**接受地址直接连接**开启且被控服务处于启用状态时，Go 引擎会将本机已检测到的纯净直连端点（局域网 IP、`.local`、Tailscale `100.x` / `*.ts.net`、EasyTier `10.x` / `*.et.net` 与 `*.mygo.internal`——即便本机已启用 EasyTier MyGo 组网助手也始终保留 EasyTier 与 Tailscale 虚拟 IP 与域名，确保运行独立客户端的远端对端仍可直接连通）以及可选的用户自填**对外公布地址**（`by_address.announced`，用于端口映射 DDNS 或 URL）推送至 `kyokai-core`，经 `by_address.ranges` 与禁用地址过滤并去重后上限 12 条。关闭**接受地址直接连接**或被控服务设为 `none` 时，被控端公布空列表（`[]`），使控制端立即清理陈旧的对端共享路径。公布端点**严格仅在密码学认证通过后**随同意 `verdict` 及已认证 `watch` `system` 采样发送，绝不在认证前泄漏（[protocol.md](protocol.md)）。

## 路径

每个已知主机维护一组**路径**：活动的 EasyTier MyGo 组网助手路径（EasyTier 与 Tailscale）、已加入的自建 EasyTier 网络、最多 **8 条手动地址**（`source: "manual"`，用户保存的 IP、域名或 URL，默认端口 `47310`，永不自动删除），以及最多 **12 条对端共享地址**（`source: "auto"`，在认证会话与状态查看后通过 `sync_auto_routes` 自动同步，剔除回环、Fake-IP、哨兵、链路本地、裸后缀与控制端本机非回环接口 IP，并在替换陈旧自动项时保留未变地址的 `RouteStats`），均通过 `routes.set`（**地址…**）管理。`NetworkDevice` 在保持按设备去重汇总的同时独立保留 `kyokai_path` 与 `assistant_path` 通道状态，使桌面端与 Android 路径选择器能够并列呈现**自动**（`""`）、**EasyTier MyGo**（`"assistant"`）、**Kyokai 网络**（`"kyokai"`，并向后兼容旧版 `"network"`）以及手动/对端共享直连地址。活动会话通过 `route_kind` 报告当前路由类型（`kyokai`、`assistant-easytier`、`assistant-tailscale` 或 `direct`）。路径仅指明“去哪里找设备”，不影响密码学身份校验或恢复令牌的有效性。

- **自动（默认）**：每次连接与重连时重新评估路径。自建 Kyokai 网络直接读取节点路由表的直连/中继与延迟，无需额外拨号；`EasyTier MyGo` 组网助手端点（直连或经由本机回环 SOCKS5）与已保存/对端共享直连地址（`"manual"` 与 `"auto"`）均在 3 秒超时内并行探测 `:47310` `host_hello`（`ok`、`unreachable`、`other-device`、`incompatible`、`broken`）并记录连续拨号失败次数，确保仅在线于 Tailscale/EasyTier 但未运行 Kyokai 的对端不会拖慢向可用 Kyokai 网络路径的切换，且最初经由中继连上的设备在收到对端共享端点后会自动探测升级至局域网或直连线速。掉线重拨立即依据最近测速排序并同步刷新探测。`rank_routes` 依次优先：确认为目标设备、近期未连续两次拨号失败、未被记为慢速（低于 8 Mbit/s 且低于最优路径一半），再按低延迟与直连优于中继排序。拨号采用快速回退并行连接（300 ms 错峰），自动跳过错误设备或公钥不匹配的地址（仅当全部路径均无法匹配固定密钥时才报 `key-changed`）。
- **EasyTier 故障切换**：断线重连轮到 EasyTier 网络路径时，每个已加入网络的首个候选会同时起拨（同一网络其余候选保持 300 ms 错峰），`auto` 传输在内嵌数据面上同时竞速 QUIC 与 TCP。仅胜出链路进入会话认证，遇到错误设备或密钥变更时较慢候选仍保持有效。
- **手动固定路径**：指定 **EasyTier MyGo**（`"assistant"`）、**Kyokai 网络**（`"kyokai"`）或单个地址后，拨号与重连严格限定在该通道。若指定 `"kyokai"` 时所有已加入的自建网络配置均因交由 EasyTier MyGo 接管而本地暂停，核心会自动回退至 EasyTier MyGo 的 EasyTier 端点而不会造成黑洞断联。
- **路径记忆（`RouteMeter`）**：记录上次成功时间、连续失败次数、平滑 RTT 与有效吞吐（仅在活动视频流达到足够吞吐或出现排队拥塞时更新，因此静止画面或低画质预设不会误判高速路径为慢速）。主页显示期间每 60 秒后台探测最多 16 台带地址设备的延迟（`routes.probe`）。

## 切换路径

NAT 映射老化、Wi-Fi 切换或拔网线常造成无声断链，TCP 与 EasyTier 往往需十余秒才能察觉，因此 Kyokai 会话主动监测链路活性：

- **控制往返活性检测**：会话要求得到确认的控制消息往返（QUIC/KCP 上为可靠 `pong` 或延迟探测回包；持续前进的帧确认证明控制端到被控端方向通畅）。单向到达的音视频或光标包不能证明反向控制链路存活。多流会话在 500 ms 无确认往返后发送 ping，超时窗口为 `10 × RTT`（钳制在 `1–2 秒`，单向流或无 RTT 样本时为 `2 秒`）。单流 TCP 在 1 秒后发送 ping，超时窗口 2 秒（不支持 `move` 的旧对端为 6 秒）；若 TCP 仍在持续收到画面，首次未按时收到控制回包时会宽限一个探测窗口，避免控制回包排在视频队列后引发误重连，同时保持输入暂停直至收到确认。超时后控制端跳过 3 秒间隔立刻重拨。
- **视频流异常检测**：在 QUIC 与 KCP 上，若独立视频流在控制流仍存活的情况下出错或到达 EOF，会话会立即判定链路故障并触发正常恢复（静止画面、迟到确认或单包数据报丢失不会触发）。
- **主动断开失效直连**：在 Kyokai 网络上发生静默超时时，双方调用 `net::drop_direct` / `close_direct`（对同一对端每 30 秒最多一次），让 EasyTier 立即切回中继转发而不必干等其 ~12–15 秒的死链超时；底层链路恢复后，EasyTier 连接器会自动重新建立直连。官方 EasyTier 核心由其自身管理对端链路。
- **健康会话主动迁移**：在**自动**模式下且对端声明 `move` 时，每 30 秒重新评估一次路径。若另一条路径连续两次明显更优（RTT 不足当前一半且至少低 20 ms，或相对当前中继路径为直连且不更慢），会话会在每分钟至多一次的节拍下无缝迁移——桌面会话热恢复，可恢复隧道不断流且不丢不重（[protocol.md](protocol.md)）。

## 单向路由

当一侧节点因短暂卡顿清理了超时对端路由而中继误认为路由已同步时，网络可能陷入单向不可达状态：

- **检测（`net::Stale`）**：控制端按 `(被控端, 网络)` 统计连续连接失败次数（在网络已列出目标设备且未承载可用连接时发生 `unreachable` 或连接前 `broken`，状态查看除外）。连续失败 2 次即判定该网络对目标单向失步。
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
