# 版本历史

## 1.6.7（2026-12-27）

- 修复关闭设置后 Windows 最大化按钮的贴靠布局有时无法显示的问题。
- 更新 MyGo-UI 至 `v0.3.1`。核对 Go `1.27.5`、MyGo `v1.0.0-beta.17`、MyGo-Helper `v0.1.2`、MyGo-Network `v0.3.2`、EasyTier `v2.7.2`、Rust `1.101.0`、RustDesk `1.5.5`、vcpkg `2026.10.16`、smoltcp `0.14.0`。

## 1.6.6（2026-12-26）

- 在设置上方可拖动窗口，点击面板外侧会保留当前页。窄窗也可打开目录搜索。会话、快捷键、终端外观与多显示器选项集中管理。
- 改进桌面连接、远控与手机设置界面，补充权限和通知译文。可以跟随系统或手动选择四种界面语言。
- 修复使用较宽字体时，会话工具栏即使有足够空间仍浮在画面上的问题。
- 更新 MyGo-UI 至 `v0.3.0`、MyGo-Network 至 `v0.3.2`。核对 Go `1.27.5`、MyGo `v1.0.0-beta.17`、MyGo-Helper `v0.1.2`、EasyTier `v2.7.2`、Rust `1.101.0`、RustDesk `1.5.5`、vcpkg `2026.10.16` 和 smoltcp `0.14.0`。

## 1.6.5（2026-12-26）

- Android 返回手势预览持续跟随窗口尺寸和安全区域。远程桌面和 VNC 连接等待页随系统切换浅色与深色模式。
- 移动端分享文件前等待传输完成。下载或导出失败时，在写入结束后回收临时文件。分享成功的文件仍可供接收应用读取。
- EasyTier 启动中断时清理运行配置。限制 Windows 会话代理重复报错的频率，保持原有重试节奏。回收会话测试目录，减少开发构建的调试数据。
- 候选列表满时优先保留手动路径，并兼顾不同网络的备用路径。
- MyGo-Network 升至 `v0.3.1`，MyGo 升至 `v1.0.0-beta.17`。已核对 Go `1.27.5`、MyGo-UI `v0.2.0`、MyGo-Helper `v0.1.2`、EasyTier `v2.7.2`、Rust `1.101.0`、RustDesk `1.5.5`、vcpkg `2026.10.16` 和 smoltcp `0.14.0`，版本未变。

## 1.6.4（2026-12-26）

- 对端地址、代理和服务端口均保留所选网络归属。必须使用代理的连接会在拨号前检查代理是否可用。覆盖网名称走专用解析器，UDP 关联同时核对中继和对端。
- 只宣告确认监听的端口，撤回失效地址。排队连接在交付前复核路由，旧探测结果不能覆盖较新的选路决定。保留旧版主机名广播选项。
- 窗口隐藏时保留用户选择的后台接入策略，丢弃过期的挂起和重启结果。Android 核对前台服务和唤醒锁回执，重试未确认请求，并在租约到期时释放资源。
- MyGo-Network 升至 `v0.3.0`、MyGo-UI 升至 `v0.2.0`、MyGo-Helper 升至 `v0.1.2`、Rust 升至 `1.101.0`。已核对 Go `1.27.5`、MyGo `v1.0.0-beta.16`、EasyTier `v2.7.2`、RustDesk `1.5.5`、vcpkg `2026.10.16` 和 smoltcp `0.14.0`，版本未变。

## 1.6.3（2026-12-25）

- **通道 1（`EasyTier MyGo`）与通道 3（`_mygo._tcp.local.` 局域网 mDNS）统一 `NodeID` 设备发现及界面对齐（`internal/engine`、`internal/localapi`、`internal/gui`、`kyokai-core`、`locales`）**：
  - 将 `internal/engine/assistant.go` 重构为基于 `MyGo-Network v0.2.1` 的零轮询 `bridge.Manager`、`peerdisc.Engine`（`EnableLAN: true`）与 `arbitrator.Arbitrator.ManagerHook`，彻底消除后台周期定时器。
  - 在每个已连接的 EasyTier / Tailscale 共享网络下完整发现 Kyokai 主机：综合已验证的 `service == "kyokai"` 注册信息、规范主机名 `peerdisc.ParseMeshHostname`（`kyokai-<16hex>-<4hexport>` 与旧版 `Kyokai-<9 位 ID>`）以及严格按需缓存的 `ProbeEndpoint` 探测（经 TUN 或回环 SOCKS5 调用 `session.identify`，零后台定时即可发现运行官方独立 Tailscale/EasyTier 客户端的对端），填充 `SharedNetwork.Devices` 并将全部候选端点同步给 `kyokai-core`，即使关闭所有 Kyokai 自建组网也能仅凭 `NodeID` 独立连通。
  - 新增通道 3 `_mygo._tcp.local.` 局域网 mDNS 广播（仅在桌面端开启被控服务与**接受地址直接连接**时启用，Android 控制端永不广播）与独立局域网发现（`AssistantStatus.LANDevices`，`assistant.sync` 中 `network_kind: "lan"` 对端在 EasyTier MyGo 未运行时仍保持可用）。
  - 实现桌面端（`network.go`）与 Android 端（`mobile_shell.go`）**设置 › 网络**完全对齐：在每个已连接共享 EasyTier/Tailscale 网络下方直接展示发现的 Kyokai 设备行（头像 + 名称 · `4x4 NodeID`、直连/延迟、**复制**、**连接**），新增局域网设备区与非阻塞按需**刷新**（`assistant.refresh`；[networking.md](networking.md)、[gui.md](gui.md)）。
- **兼容旧版的动态端口回退（`kyokai-core`、`internal/engine`）**：
  - 被控端 TCP/UDP 监听优先绑定 `47310`（确保未升级的 Kyokai 1.5 与裸 IP 控制端在端口空闲时无缝直达 `:47310`）；若 `47310` 被其他进程占用，通过 `listen_dynamic_tcp` / `endpoints.ListenDynamicTCP` 自动回退至系统分配的动态空闲端口（`:0`）而非绑定失败。
  - 将实际绑定的宿主端口同步传播至通道 1 `ServiceRegistration.Port`、通道 2 `peerdisc.FormatMeshHostname("kyokai", nodeHex, actualPort)`（桌面开启 `KeepLegacyHostBroadcast` 时继续保留 `Kyokai-<legacy9>`，且内嵌数据面同时白名单放行并监听 `47310` 与动态回退端口）、通道 3 局域网 mDNS 广播、本机检测直连地址气泡以及认证后 `direct_endpoints` 自动同步。
- **Android `BackgroundSuspend` 极致省电与设置行换行修复（`internal/androidhost`、`internal/engine`、`internal/gui`）**：
  - 将 Android Kotlin 辅助类（`MyGoIdentityProvider.kt` 10 分钟共识冷却、`MyGoBridgeClient.kt` `attachLifecycle` / `wake()` / `close()` / 中心安装状态缓存、`MyGoCertAllowlist.kt`）同步至 `MyGo-Network v0.2.1`，并经进程级单例 `BridgeHolder`（`autoIdleUnbind = false`）统一管理生命周期。
  - 为 Android 控制端配置 `bridge.BackgroundSuspend`，仅在存在活动远程控制会话时持有 `AcquireActivity` 租约：切入后台且无活动会话满 15 秒后自动关闭 `OpWatch`、暂停局域网 mDNS 与自建 EasyTier 节点（`assistant.sync` `suspended: true`）并解绑 `BridgeService`（`CloseBridge()` -> `unbindService`），实现后台 0% CPU / 0 mAh 耗电。
  - 升级至 `MyGo-UI v0.1.3` 并优化 `rows.row`，确保窄/中等窗口宽度（`640px–820px`）下分栏设置页中的**通过 EasyTier MyGo 组网助手接入**绝不折成单字竖排，并补充 `ui.NewTester` 回归测试。
- 核心 ABI 11、本地 API 2、会话协议 10 与既有身份存储保持向后兼容。Android 使用 `versionCode = 10603`。
- 上游于 2026-12-25 检查：更新 MyGo-Network v0.1.4 → v0.2.1、MyGo-UI v0.1.2 → v0.1.3；检查未变更：Go 1.27.5、MyGo v1.0.0-beta.16、MyGo-Helper v0.1.1、EasyTier v2.7.2（`2d5d1c9`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16（`5d4a3dc`）、smoltcp 0.14.0。

## 1.6.2（2026-12-25）

- **桌面端默认开启按地址直连、URL 归一化与认证后对端直连地址自动同步（`kyokai-core`、`internal/engine`、`internal/localapi`）**：
  - 在桌面被控端默认开启**接受地址直接连接**（`ByAddress::default().on = true`），继续严格受限于 `DEFAULT_BY_ADDRESS_RANGES`（私网局域网、链路本地、`100.64.0.0/10` CGNAT/Tailscale、`fc00::/7`、`fe80::/10`）与完整 Kyokai 密码学认证；已保存的历史用户偏好保持原样不变，仅作控制端的 Android 设备仍默认关闭。
  - 在直连拨号、服务隧道、路径管理与对外公布地址输入中统一支持 URL 格式（`http://`、`https://`、`tcp://`、`kyokai://`），自动剥离协议前缀与尾部路径/查询/锚点并归一化为 `host` 或 `host:port`（默认端口 `47310`）。
  - 新增被控端直连端点公布（`assistant.sync` `direct_endpoints` + 可选用户配置 `by_address.announced`）与严格认证后对端自动同步（仅在同意 `verdict` 与已认证 `watch` `system` 采样中携带 `direct_endpoints`，认证前零泄漏）：被控端公布最多 12 条纯净直连地址（局域网 IP、`.local`、Tailscale `100.x`/`*.ts.net`、EasyTier `10.x`/`*.et.net`、`*.mygo.internal` 及可选 DDNS/URL——即便本机已启用 EasyTier MyGo 组网助手也始终保留 EasyTier 与 Tailscale 虚拟 IP 和域名，关闭按地址直连或停用被控服务时公布 `[]`）；控制端通过 `KnownHost::sync_auto_routes` 同步 `"auto"` 路径且绝不改动或删除 `"manual"` 手动路径，过滤回环、Fake-IP、哨兵、链路本地、裸后缀及控制端本机非回环 IP，并保留未变地址的 `RouteStats`，让 `Choice::Auto` 自动探测并升级至局域网或直连线速（[networking.md](networking.md)、[protocol.md](protocol.md)）。
- **桌面端、Android 与命令行展示检测到的直连地址、对外公布地址与“对端自动同步”路径（`internal/gui`、`internal/ctl`、`locales`）**：
  - 在桌面端**设置 › 网络 › 接受地址直接连接**下展示可一键复制的本机检测直连地址与可选**对外公布地址（DDNS / URL）**输入框（同步在 `kyokai access --announced`、`kyokai status` 与 Android 诊断页展示）。
  - 更新桌面端**地址…**（`routes.go`）、Android 设备详情**路径**（`mobile_shell.go`）及四种语言目录（`en`、`zh-Hans`、`zh-Hant`、`ja`），为对端同步的 `"auto"` 路径标注**对端自动同步**，同时保留手动路径的移除能力与 URL 输入支持（[gui.md](gui.md)）。
- 核心 ABI 11、本地 API 2、会话协议 10 与既有身份存储保持向后兼容。Android 使用 `versionCode = 10602`。
- 上游于 2026-12-25 检查：更新 MyGo-Network v0.1.3 → v0.1.4；检查未变更：Go 1.27.5、MyGo v1.0.0-beta.16、MyGo-UI v0.1.2、MyGo-Helper v0.1.1、EasyTier v2.7.2（`2d5d1c9`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16（`5d4a3dc`）、smoltcp 0.14.0。

## 1.6.1（2026-12-25）

- **Android 签名白名单、双向 `NodeID` 共识与在线 `NodeID` 热同步（`internal/androidhost`、`internal/engine`、`kyokai-core`）**：
  - 在 `MyGoCertAllowlist.kt` 中预置已核验的官方发布版 APK 活动签名证书 SHA-256 指纹（`DEFAULT_OFFICIAL_SHA256`），并升级 `MyGoIdentityProvider.kt`：结合 `queryIntentContentProviders` 与已导出 `*.mygo.netid` `GET_PROVIDERS` 双重发现以适配各类 OEM Android ROM，引入无锁跨进程调用、`Binder.clearCallingIdentity()` 与双向“最早时间戳优先”共识（`caller_node_id`、`caller_created_at_ms`、5 分钟时钟偏移防护，且始终绑定至本应用自身的 `Settings.Secure.ANDROID_ID`）。
  - 在 `internal/engine` 中新增在线 `NodeID` 热收敛（于连接 EasyTier MyGo、组网助手 `NodeID` 变化及启动后自动触发），配合 `kyokai-core` 新增的 `device.set_node_id` RPC 原地更新 `4x4` `NodeID`，Android 主页与设置页无需重启 Kyokai 即可立即同步统一设备 ID。
- **自动路径智能探测与并列分路选择器（`kyokai-core`、`internal/localapi`、`internal/engine`、`internal/gui`、`internal/ctl`、`locales`）**：
  - 将虚拟网络路径选择拆分为显式的 `assistant`（**EasyTier MyGo**）与 `kyokai`（**Kyokai 网络**，继续向后兼容旧版 `network`，并在所有已加入自建网络均交由 EasyTier MyGo 接管时平滑回退至组网助手的 EasyTier 端点），并升级 `kyokai-core` 的 `Choice::Auto` 主动探测组网助手 `:47310` 端点（直连或经 SOCKS5）及连续失败降级，防止仅在线于 Tailscale/EasyTier 但未运行 Kyokai 的对端阻塞 Kyokai 网络回退（[networking.md](networking.md)）。
  - 在 `AnnotateStatus` 去重汇总 `NetworkDevice` 时独立保留 `kyokai_path` 与 `assistant_path` 可达性信息，更新桌面端（`routes.go`、`home.go`）与 Android 端（`mobile_shell.go`）路径菜单、地址卡片与设备详情路径卡片以及四种语言目录（`en`、`zh-Hans`、`zh-Hant`、`ja`），并列展示**自动**、**EasyTier MyGo**、**Kyokai 网络**（含**已由 EasyTier MyGo 接管**状态）与手动地址，同时修复选择 `assistant` 时地址卡片顶部按钮显示错误标签的问题（[gui.md](gui.md)）。
- **Windows `AF_UNIX` 断连恢复（`internal/localapi`）**：
  - 为 Windows `AF_UNIX` 客户端连接增加周期性读取截止时间探测，规避对端关闭通知丢失问题（`golang/go#83125`）。
- 核心 ABI 11、本地 API 2、会话协议 10 与既有身份存储保持向后兼容。Android 使用 `versionCode = 10601`。
- 上游于 2026-12-25 检查：更新 MyGo-Network v0.1.2 → v0.1.3；检查未变更：Go 1.27.5、MyGo v1.0.0-beta.16、MyGo-UI v0.1.2、MyGo-Helper v0.1.1、EasyTier v2.7.2（`2d5d1c9`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16（`5d4a3dc`）、smoltcp 0.14.0。

## 1.6.0（2026-12-24）

- **统一 `4x4` `NodeID`、线缆双签 `"node-id"` 握手扩展与原位自动升级（`kyokai-core`、`internal/*`、`locales`）**：
  - 将主页、设备卡片、查看器标题栏、被控端入站确认卡片、系统托盘、Android 控制端页面及 `kyokai` 命令行（`kyokai id`）的主设备 ID 切换为确定性的 16 位十六进制 `4x4` `NodeID`（`e4a9 1c08 7b3d 2f10`，桌面端经 `MyGo-Network/nodeid.LocalNodeID()` 跨用户态与特权助手保持一致，Android 端通过经活动签名证书校验的 `MyGoIdentityProvider`“最早时间戳优先”共识达成一致）。`secrets.bin` 中的 `Ed25519`、`ML-DSA-65` 密钥与 `opaque_permanent` 保持原样不变，只读的 9 位**旧版兼容 ID**（`kyokai id --legacy`）移至**设置 › 安全与隐私**。
  - 新增向后兼容的线缆协议 10 能力标记 `"node-id"`，使用 `Ed25519`（`mygo_node_id_sig`）与 `ML-DSA-65`（`mygo_node_id_pq_sig`）双重签名绑定 `mygo_node_id`；支持 `MyGo-Network/nodeid.ParseTarget` 单框解析 `4x4` `NodeID`、9 位旧版 ID 与直接 IP/域名地址，并在握手核验后对 `known_hosts`、`saved.<id>`、`saved_password.<id>`、`trusted_devices` 与 `gui.json` 设备偏好执行原位原子升级（`promoted_ids`；[identity-and-access.md](identity-and-access.md)、[protocol.md](protocol.md)）。
- **EasyTier MyGo 组网助手接入、重复组网仲裁与纯净直连地址（`kyokai-core`、`internal/engine`、`internal/androidhost`、`internal/gui`、`internal/ctl`）**：
  - 新增**通过 EasyTier MyGo 组网助手接入**（`UseAppAssistant`，默认开启，持久化于 `assistant.json`，命令行 `kyokai assistant`），经 `mygo-netbridge/v1` 本地 IPC（桌面 `bridge.sock`、Android `BridgeService` Binder 五参数 `Os.socketpair`）自动共享运行中的 EasyTier 与 Tailscale 网络——同时支持系统 TUN/VPN（关闭**接受地址直接连接**时仅绑定融合模式 `127.0.0.1:47310` 回环与独立 TUN `overlay_local_ips` 并对空 `overlay_cidrs` 失效关闭，零物理网卡暴露）以及免 TUN 用户态与 Android **无系统 VPN 协同模式**（基于回环 RFC 1928 SOCKS5 `CONNECT` + 双模式 `UDP ASSOCIATE` 的 `socks5.rs` + `UdpHub` 完整承载 QUIC-BBR 与 KCP-Turbo）、桌面 `:47310` 服务注册、入站虚拟流转发与待机唤醒租约（[networking.md](networking.md)、[gui.md](gui.md)）。
  - 新增零密钥跨 FFI 的 `PublicNetID`（`[:16]`）重复组网仲裁（`MyGo-Network/arbitrator`，以 3 秒断开防抖自动暂停重叠自建 EasyTier 网络，桌面端可选保留 `KeepLegacyHostBroadcast` 被动 1.5 主机名广播），以及 `MyGo-Network/netaddr` 对代理 TUN、`198.18.0.0/15` Fake-IP、蜂窝 CGNAT 与 `100.100.100.2` 融合哨兵地址的过滤与 `.local`、`.ts.net`、`.et.net`、`.mygo.internal` 的 Hub DNS / MagicDNS 直查解析。
- 核心 ABI 11、本地 API 2、会话协议 10 与既有身份存储保持向后兼容。Android 使用 `versionCode = 10600`。
- 上游于 2026-12-24 检查：更新 MyGo v1.0.0-beta.15 → v1.0.0-beta.16、MyGo-UI v0.1.1 → v0.1.2、MyGo-Helper v0.1.0 → v0.1.1，新增 MyGo-Network v0.1.2（`golang.org/x/mod` v0.44.0，已同步更新 `THIRD_PARTY_NOTICES.md` MIT 声明）；检查未变更：Go 1.27.5、EasyTier v2.7.2（`2d5d1c9`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16（`5d4a3dc`）、smoltcp 0.14.0。

## 1.5.4（2026-12-23）

- 将内嵌 EasyTier 从 v2.7.1 预发布版（`0d9c52b`）升级至 v2.7.2 正式版（`2d5d1c9`），同步更新 Windows `protoc` 构建适配脚本（`scripts/core-cargo.sh`），并随 `easytier-proto` 的 `zip` 构建依赖移除 `zstd` 特性，清理 `core/deny.toml` 中已失效的 `zstd` 告警忽略项与 `bzip2-1.0.6` 许可项。
- 将 MyGo 从 v1.0.0-beta.14 升级至 v1.0.0-beta.15，并将界面无障碍测试迁移至 `Tester.AccessAll`。
- 刷新 Cargo 锁文件依赖（含 `boringtun` 0.7.1、`ml-kem` 0.3.8、`tokio` 1.55.0 与 `zbus` 6.8.0）、GitHub Actions 固定版本（编解码动作中的 `actions/cache` v6.1.0、`taiki-e/install-action` v2.91.7、`softprops/action-gh-release` v3.1.0）以及 `govulncheck` v1.11.0。Android 使用 `versionCode = 10504`。
- 上游于 2026-12-23 检查：更新 MyGo v1.0.0-beta.14 → v1.0.0-beta.15、EasyTier v2.7.1（`0d9c52b`）→ v2.7.2（`2d5d1c9`）；未变更：Go 1.27.5、MyGo-UI v0.1.1、MyGo-Helper v0.1.0、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16（`5d4a3dc`）、smoltcp 0.14.0。

## 1.5.3（2026-12-20）

- 单流 TCP 静默恢复在视频仍然到达时允许一次延迟的控制探测，避免排队中的控制回复触发错误重连和高延迟路径切换。确认收到控制回复前，输入保持暂停。
- 增加入站视频期间 TCP 控制回复延迟的回归测试。Android 使用 `versionCode = 10503`。
- 上游于 2026-12-20 检查，版本均未变。MyGo v1.0.0-beta.14、EasyTier v2.7.1、RustDesk 1.5.5、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.5.2（2026-12-20）

- 远程桌面恢复在硬件编码器运行中失败后结束当前采集源并重新打开新的采集源。新打开会重试硬件编码器，自动软件回退使用安全尺寸，下一条流描述报告实际使用的编码器。
- 输入链路健康现在要求已确认的控制往返。仅有入站视频不能继续掩盖单向或反向阻塞的路径，单流 TCP 后备连接也适用。
- 查看器的屏幕丢失计时器跟随最近一次新解码的画面，旧位图持续存在时也能识别画面过期。
- 增加硬件编码器重试、入站视频持续但反向控制路径丢失以及旧画面检测的回归测试。Android 使用 `versionCode = 10502`。
- 上游于 2026-12-20 检查，版本均未变。MyGo v1.0.0-beta.14、EasyTier v2.7.1、RustDesk 1.5.5、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.5.1（2026-12-20）

- 安全设置和命令行正确显示核心的后量子指纹和强制加密设置。Go 引擎负责公开网络汇总、首个网络视图及硬件信息。ABI 11、本地 API 2、会话协议 10 和原有身份存储保持兼容。Android 使用 `versionCode = 10501`。
- 桌面开发和 CI 可以复用校验过的核心构建。Windows 构建脚本使用提供的协议编译器，省去编译备用下载器的开销。Go 扫描软件包时跳过原生构建产物。
- `golang.org/x/crypto` 更新到 v0.62.0，更新 GitHub Actions 固定版本及 Cargo 锁文件，其中包括 `ml-dsa` 0.1.3 和 `ml-kem` 0.3.7。
- 已核对 Go 1.27.5、MyGo v1.0.0-beta.14、EasyTier v2.7.1、RustDesk 1.5.5、Rust 1.100.1、vcpkg 2026.10.16 和 smoltcp 0.14.0，版本均未变。

## 1.5.0（2026-12-19）

- 宽窗格中，主页和设备状态页的卡片整体居中。窄窗格保留两侧边距，仍按原来的宽度规则切换为单列。
- 接入 MyGo-UI v0.1.1 和 MyGo-Helper v0.1.0。会话授权、输入、身份转移及服务策略由 Kyokai 负责。核心 ABI 11、本地 API 2 和会话协议 10 保持不变。Android 使用 `versionCode = 10500`。
- 修复重连后仍向旧客户端发输入、旋转时漏松键和延迟手势串到下一次会话的问题。[验收记录](acceptance.md)覆盖输入、引擎、服务和传输测试。
- 查看器持续落后一帧时，在按序解码参考帧的同时更新画面。回到繁忙的标签页时会重试恢复帧率和刷新请求，重连时丢弃旧连接的输入。
- 剪贴板文本、图片和文件清单按序发送。大段复制内容会让输入、帧确认和视频先通过。在图片分片传输中复制文本，不再打断图片重组。
- 查看器持续落后时，控制端会主动请求关键帧。网络恢复后能再次提高帧率。控制消息仍畅通但视频流已结束时，会话能检测到中断并清除旧画面。
- 剪贴板图片解码慢时不再阻塞会话。切换窗格会取消未完成的文件传输，丢弃上一次前台期间尚未解码或重组完毕的远端内容。
- 临时密码和私钥请用复制按钮复制。写入前需收到引擎确认，这两处不再提供选区复制。公钥仍可选中。Android 会先检查剪贴板图片尺寸，再按本地 API 限制缩小大图。
- 已核对 Go 1.27.5、MyGo v1.0.0-beta.14、EasyTier v2.7.1、RustDesk 1.5.5、Rust 1.100.1、vcpkg 2026.10.16 和 smoltcp 0.14.0，版本均未变。

## 1.4.5（2026-12-18）

- **Linux 锁定密钥环自动恢复与无人值守加固（`core/kyokai-core`、`internal/gui`、`internal/localapi`、`locales`）**：
  - 启动时若 Linux 桌面会话处于锁屏状态（logind `seat0` 的 `LockedHint` 或 `org.gnome.ScreenSaver.GetActive`），跳过阻塞的 Secret Service 解锁提示并立即以 `denied` 启动，避免卡在锁屏之后。
  - 在 Linux 上处于 `denied` 状态时监听 `org.freedesktop.secrets`（`Locked` 属性的 `PropertiesChanged` 信号，辅以 15 秒轮询兜底），密钥环解锁后无需弹窗即自动原地重新打开存储；遇到瞬时 `memory-only` 时保持 `denied` 以免监听器提前退出。
  - 让 `engineChild.ensure` 在引擎子进程仍存活时继续等待，不再每 10 秒关闭 `lifeline` 并重复拉起；界面发起 `keychain` 解锁请求的超时延长至 70 秒。
  - 当持久化状态为 `denied` 时，在主页**本机**卡片与**设置 › 安全与隐私 › 机密**行添加**解锁**按钮，更新四种语言的 `SecretsDenied` 文案，并在 `App.statusPushed` 中于 `DeviceID` 或 `Persistence` 原地变化时清空已缓存的网络与密钥。
  - `localapi.MoveStore` 拒绝迁移处于 `denied`/`unreadable` 状态的源存储或迁入非 `os-store` 的目标引擎；`storesChanged` 清理在 `denied` 或 `unreadable` 期间跳过等待。
  - 在文档中明确 Linux **后台服务**（`kyokai-helper.service` + `systemd-creds`）为无人值守重启的受支持模式（[security.md](security.md)、[run-modes.md](run-modes.md)）。
- **Android** 使用 `versionCode = 10405`。
- **上游**于 2026-12-18 更新：MyGo v1.0.0-beta.13 → v1.0.0-beta.14；EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（已检查，未变更）。

## 1.4.4（2026-12-15）

- **修复 Android 打开桌面立即闪退与悬浮工具栏触控排除区问题（`internal/gui`）**：
  - 修复 `1.4.2` 引入的 `App.connectDevice` 与 `App.mobileOpenDesktop` 相互递归导致的栈溢出闪退（在 Android 上点击**打开桌面**、设备列表快捷入口、地址栏连接或设置 › 网络中的连接时立即崩溃）。`App.connectDevice` 现直接打开或切回桌面查看器并在 `a.mobile != nil` 时激活移动端全屏会话，`App.mobileOpenDesktop` 直接委托给它。
  - 将 Android 剪贴板前台状态同步移出 `mobileActiveSessionView` 视图构建期，统一由 `App.syncFront()`（在 `mobileSyncSessions()` 与 `mobileForeground()` 中调用）维护，消除挂载查看器时的构建期信号写入。
  - 调整 `mobileFloatingToolbar` 改为通过 `ui.Watch` 监听已挂载工具栏与收起手柄的 `Size()`，确保 Android `TouchBridge` 的悬浮工具栏排除矩形（`ex1`）在首次连接以及收起/展开时立即更新（`TestMobileOpenDesktopAndToolbarTouchExclusion`；[gui.md](gui.md)）。
  - 在 `mobile_shell.go` 补充 `a.status != nil` 防护，并让 Android 单窗格 Profile 自动套用同时识别 `a.mobile != nil`。
- **Android** 使用 `versionCode = 10404`。
- **上游**于 2026-12-15 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.4.3（2026-12-15）

- **修复查看器控制栏在标题栏与顶栏选项卡边界持续闪烁（`internal/gui`）**：
  - 将 `paneHeader` 中间空白区域包裹在单一 `Basis(0)`/`Grow(1)` 容器（`head-drag`）内，使其测量宽度无论桌面/RDP/VNC 控制栏停靠或浮动都保持不变（消除 8 点额外间距损耗，并根除因 `checkSizes` 创建顺序在 `headBar` 汇报新宽度前即卸载控制栏导致 `headW` 滞留旧值、在贴靠半屏宽度下 `VideoStart` 与 `DISPLAYS` 到来后逐帧在标题栏与悬浮栏之间反复闪烁的问题）。
  - 通过 `viewerWindow.measureHeadBar` 统一测量停靠中的控制栏宽度，在触发 `ctlRev` 与 `headWSig` 信号之前同时写入 `headW` 与 `ctlW[key].bar`，并在已知 `headW > 0` 后不再让悬浮控制栏尺寸覆盖 `headWSig`。
  - 将 `topTabsView` 的选项卡列表与拖动区包裹在单一不变容器 `top-strip` 内，并直接测量当前选项卡自身标题与边框宽度（`pillOwnSig`）替代 `pill.w - ctl` 减法，消除控制栏变宽或其他选项卡切换名称/图标形态时顶栏与悬浮栏之间的反复闪烁（`TestBarDockingNeverOscillates`；[gui.md](gui.md)）。
- **Android** 使用 `versionCode = 10403`。
- **上游**于 2026-12-15 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.4.2（2026-12-15）

- **Android 全面摸排与叠层触控修复（`internal/gui`）**：
  - 修复**选择与排布显示器**及应用内 **Profile 编辑器** 浮层打开时未暂停 `TouchBridge` 捕获（`SetTouchBounds(false, …)`）导致手势穿透操作底层触控板的问题。
  - 修复设备详情页主机状态在 1 列与 2 列间闪烁的问题：将宽度测量容器提升至 `ui.Dynamic` 外部常驻挂载、首帧以视口宽度预估初始宽度，并细粒度订阅 `statusRev` 与 `watchRev`（`TestMobileStatusSingleColumnNoFlickerAndBottomScroll`）。
  - 修复 Android 系统输入法与 Kyokai 虚拟键盘同时弹出的问题：移除移动端查看器画布上的 `TextInputClient`（因 MyGo 移动端忽略 `NoInputMethod()`），在进入画布或展开虚拟键盘时聚焦非文本控件以收起系统键盘，并在点击**输入文本**前先收起 Kyokai 虚拟键盘（`TestMobileKeyboardMutualExclusionAndOverlayTouchBlock`）。
  - 修复悬浮胶囊导航栏遮挡内容的问题（修正 `mobileIsland` 与 `mobileNavInset` 重复叠加 `safeBottom`，为 9 个未留白的设置/Profile 滚动页补齐自适应底部净空，并将 Android `toastView` 抬升至悬浮栏上方）；修复设置页（`mobileSettingsTabBody` 与宽屏左侧 `mob-set-cats`）、SFTP（`filesRev`）、剪贴板面板（`mob-clip-list`）、设备列表（`mob-dev-scroll`）、设置菜单（`mob-set-menu`）与 SSH 输出（`mob-ssh-out`）的滚动回弹到顶部问题（`TestMobileFloatingDockClearanceAndSettingsNoSnapBack`）。
  - 补充修复 Android 端多项细节：`m3OutlinedButton` 禁用态置灰、设置 › 网络中的连接入口路由、捏合平移边界裁剪、排布与 Profile 编辑器浮层挖孔屏左右安全区、导航栏与最近目标响应性、移动端连接与服务登录表单滚动包装、SSH/输入文本/剪贴板面板主题响应性以及剪贴板图片缩略图宽度限制。
- **多显示器 Profile 贴靠、最大化与全屏位置记忆（`internal/gui`）**：
  - 扩展 `RelativeWindowRect` 增加经校验的 `state`（`""`、`"maximized"`、`"fullscreen"`），采集/恢复与 `mainBounds` 改用 `ContentBounds()`/`SetContentBounds()` 并加 2 DIP 舍入容差（规避 Windows 约 7–8 DIP 不可见 DWM 缩放边框），Windows 上改用稳定的显示器标签（`\\.\DISPLAY*`）代替易变的 `HMONITOR` 生成 `screens` 签名（Linux 使用索引加标签），接入移动/缩放/最大化/全屏/关闭/切换 Profile 监听并忽略最小化坐标，修正恢复顺序并在 `viewerWindow.fitWindow()` 中保护全屏状态（`TestProfileWindowSnapMaximizedAndFullScreen`）。
- **Profile 编辑器统一标题栏（`internal/gui`）**：
  - 独立 **Profile 编辑器** 窗口改用与其他 Kyokai 桌面窗口一致的 `TitleBarOptions`、44 点可拖动统一标题栏（`pe-header` 与 `titleBarMetrics`）、顶栏固定取消/完成按钮及 Windows/Linux `windowButtons` / macOS 红绿灯（`TestProfileEditorUnifiedTitleBar`）。
- **Windows ARM64 局部重绘规避与主页 `watchRev` 解耦（`internal/gui/winpartial`、`internal/gui`）**：
  - 新增 `internal/gui/winpartial`，在 MyGo `d3d11` 初始化前于 `windows && arm64` 默认设置 `MYGO_PARTIAL=0`（尊重显式设置的 `MYGO_PARTIAL`），避免 Qualcomm Adreno 上 DirectComposition `ClearView` + `Present1(DirtyRects)` 导致的元素缺失，同时保留完整 GPU D3D11 渲染与 Mica 材质（`TestDefaultDisablePartial`；[upstream.md](upstream.md)）。
  - 将 `watchLoop` 每秒过期刷新从 `statusRev` 解耦至 `App.watchRev`，收窄主页设备卡片指标更新范围，避免每秒整卡重建。
- **Android** 使用 `versionCode = 10402`。
- **上游**于 2026-12-15 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.4.1（2026-12-15）

- **修复桌面端“添加 Profile”卡死并加固 Profile 编辑器（`internal/gui`）**：
  - 修复在**设置 › 多显示器 Profile** 点击**添加 Profile** 时的 `App.mu` 重入死锁（改为在加锁前计算记忆中的参考设备尺寸来源）。
  - 为添加 Profile 卡片、重命名卡片、宽高属性栏与参考显示器工作区设置稳定键，避免输入时丢失焦点，并将参考显示器块的点击、拖动与拖角缩放移至常驻挂载的参考条上保持指针捕获；为独立的 **Profile 编辑器** 窗口应用一致的 `readableTheme` 与 `AutoHideMenuBar`，在 `buildProfileFromDevice` 中解耦 `a.main.mu` 与 `v.mu`，并在 `bindProfileWindowGroup` 中注销被替换的窗口移动/缩放监听（`TestDisplayProfileAddButtonClickAndEditorDrag`）。
- **Android 多显示器 Profile 与触控显示器排布（`internal/gui`）**：
  - 在 Android 控制端新增单窗格**多显示器 Profile**：**设置 › 多显示器 Profile**（添加、编辑、复制、重命名、删除）、内置全屏单窗格 **Profile 编辑器** 浮层（带固定触控预览画布）、设备详情页默认 Profile 卡片，以及会话菜单（`⋮`）中的即时切换、**设为此设备的默认 Profile**、**将当前排布存为 Profile…** 与 **管理 Profile…**（`TestMobileProfilesManagementDeviceDefaultAndQuickSwitch`）。
  - 将 Android 会话菜单的 `ScrollView` 固定挂载于响应式重建之外，修复实时画面/状态刷新导致向下滑动立刻回弹到顶部的问题，并将**选择与排布显示器**升级为独立的全屏 Material 3 浮层，把交互式触控预览画布固定在滚动控件区之外，使手指上下拖动显示器块不再被滚动手势抢占（`TestMobileMenuAndArrangeScrollPreservedAndDrag`；[gui.md](gui.md)）。
- **Android** 使用 `versionCode = 10401`。
- **上游**于 2026-12-15 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.4.0（2026-12-15）

- **多显示器 Profile 与画布改进（`internal/gui`）**：
  - 新增命名的**多显示器 Profile**（支持 2–8 块显示器），可在**设置 › 多显示器 Profile** 中管理（列表含布局缩略图、默认设备数、内联添加/重命名卡片与编辑/复制/删除），并在独立的 **Profile 编辑器** 窗口中配置（编号参考显示器支持宽高编辑、旋转、拖角缩放、**重置尺寸为… ▾** 匹配设备或 1080p、分辨率不一致策略**按比例缩放显示器窗格**或**保持窗格大小，内容适应（Fit）**、主窗口最多 4 格分屏、独立窗口及**全部改为独立窗口**模式、窗格内排列与尺寸、独立窗口打开位置**在主窗口旁**或**上次用这个 Profile 时的位置**及相对位置快照与回退规则、高级中的**允许分开**）。
  - 连接时在被控端显示器数量一致时自动套用设备默认 Profile（否则仅打开主显示器并提示）；支持会话中通过控制栏 **Profile** 按钮、显示器 › **切换 Profile**、主页设备卡片 ⋯ › **多显示器 Profile** 即时切换布局而不重连保持不变的会话，并提供**设为此设备的默认 Profile**、**将当前排布存为 Profile…** 与 Android 单窗格 Profile 过滤。
  - 更新**选择与排布显示器…**：显示器块默认必须贴紧（自定义拖动吸附边缘、被控端布局合拢空隙），提供按设备记住的**允许显示器之间分开（留空隙）**开关、按比例缩放的**尺寸**选项（原始大小、等高、等宽）、预览方框上的 ★ 主屏标记，以及无匹配 Profile 连接时默认仅打开被控端主显示器。
- **托盘快捷面板与单击/双击/右键交互（`internal/gui`）**：左键单击托盘图标切换原生悬浮快捷面板（`mygo.NewFlyout`、独立隔离的 `trayPanelSignals`、设备 ID 与复制且绝不显示密码、引擎与网络状态、待处理连接请求仅提供“在主窗口中处理…”、活动连接、最近设备与页脚入口）；左键双击直接打开并聚焦主窗口且零闪现（250 ms `trayClickRouter` 与 macOS `NSPopover` `PanelClosed()` 时序兼容）；右键取消挂起单击并弹出原生菜单（Windows/macOS 临时挂载，Linux SNI 常驻菜单并接入 `Activate`）。
- **Linux 控制端 GTK 4 键盘抓取（`kyokai-core`）**：将 `linux_impl` 从 GTK 3 迁移至 GTK 4（经 `RTLD_NOLOAD` 解析 `libgtk-4.so.1`、捕获阶段 `GtkEventControllerLegacy`、X11 活动窗口 `XGrabKeyboard`、Wayland `gdk_toplevel_inhibit_system_shortcuts` 及 GDK 锁定键状态），修复 Linux 控制端映射模式失效、被控端输入法失效与工具栏键盘状态点保持灰色的问题。
- **全面提速“强制粘贴（键入剪贴板）”与进度/停止界面（`kyokai-core`、`internal/rdp`、`internal/gui`）**：X11 缓存 `XKeymap` 直接键码输入 + 连续空闲键码合并重映射 + 128 字符分片；Wayland 64 字符分片并发管线化 16 字符；Windows/macOS 代理对安全分片；NanoKVM 同修饰键不同按键跳过中间释放报告；RDP 128 事件扫描码批处理与交互输入优先；控制端改为背压发送，显示“正在输入… {pct}%”+ **停止**悬浮胶囊，断开即止且重连不重发。
- **修复 Android 黑边自动弹出键盘（`internal/gui`）**：Kyokai/NanoKVM 与 RDP/VNC 移动端查看器监听远程画面尺寸与量化宽高比，首帧到达后立即重新评估自动弹出，并在开关关闭重开时重置几何桶缓存。
- **Android** 使用 `versionCode = 10400`。
- **上游**于 2026-12-15 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.3.4（2026-12-13）

- **桌面画质。** 分辨率设为“自动”时，“均衡”和“更清晰”保持桌面原生尺寸，带宽紧张时降低帧率以保留细节。“更清晰”搭配自动编码时优先使用软件 AV1，其次是软件 VP9。手动指定的编码或尺寸优先。仅“更流畅”会在持续拥塞时降低自动分辨率，网络通畅后恢复原有尺寸。
- **画面流畅度。** QUIC 和 KCP 自行控制发包节奏，单张画面延迟不再触发反复降码率。助手首次同步时就使用已协商的码率，队列排空期间推迟运动停止后的可选刷新。
- **EasyTier 连接恢复。** 单向流量不再掩盖控制回程故障。恢复会话时，各张已加入的网络可以并行应答，自动传输模式同时尝试 QUIC 和 TCP。只有胜出的连接开始会话认证。前一个 QUIC 握手等待控制流时，UDP 监听仍可接受新连接。详见[本机实测](platform-notes.md)。
- **Android** 使用 `versionCode = 10304`。
- **上游**于 2026-12-13 检查，均未变更。MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0。

## 1.3.3（2026-12-13）

- **修复 EasyTier 直连监听端口冲突（`kyokai-core`）**：移除 `1.3.2` 中新增并与 `udp://0.0.0.0:{port}` 占用同一 UDP 端口的 `quic://0.0.0.0:{port}` 底层监听（该冲突会导致所有开启“尝试直接连接”或助手模式的网络启动即报 `Address already in use` / `os error 48` / `os error 10048`）。EasyTier 原有的 `tcp://` 与 `udp://` 直连监听已可稳定承载 Kyokai 数据面的 QUIC-BBR 与 KCP-Turbo 会话（新增真机节点启动回归测试 `direct_node_starts_listeners_without_port_collision`）。
- **修复引擎重启期间网络页误显示“暂无网络”（`internal/gui`）**：`loadNetworks` 在引擎/助手重启瞬间拉取配置失败时不再将 `net.loaded` 锁死为 `true`，引擎恢复并推送状态后 `statusPushed` 会自动清除错误标记并重新拉取已保存网络列表（`TestNetworkReloadsAfterFailedInitialLoad`）。
- **修复 Windows CI 测试竞态（`kyokai-core`）**：`full_pq_sessions_run_over_quic_and_kcp_on_one_udp_hub` 改为等待会话进入 `State::Connected` 后再发送无界面 `no-codec` 测试流请求，避免被 `Side::controller` 提前排空丢弃。
- **Android**：`versionCode = 10303`。
- **上游**：已检查，未变：MyGo v1.0.0-beta.13、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-13 检查）。

## 1.3.2（2026-12-13，已撤销，由 1.3.3 替代）

- **多传输协议会话栈——QUIC-BBR、纯 Rust KCP-Turbo ARQ 与零队头阻塞数据报（`kyokai-core`、`internal/*`）**：新增 `transport.rs`（`UdpHub`、`quinn` QUIC + BBR 拥塞控制 + 1200 B 固定 MTU + RFC 9221 不可靠数据报）与 `kcp.rs`（纯 Rust KCP-Turbo ARQ：10 ms 滴答、30 ms 最小 RTO、1.5× 退避、2 次快重传、32 位 SACK、按通道背压与突发匀流），在不开启 EasyTier 不安全回环代理（保持 `disable_quic_input = true`、`disable_kcp_input = true`）的前提下，在 EasyTier 数据面与按地址直连的同一 UDP 端口（`47310`）上自动复用。会话将控制、视频与批量数据拆分为独立多流，并将探测、光标与帧确认迁移至不可靠数据报，各通道采用绑定 Noise + ML-KEM-1024 握手的独立 HKDF-SHA256 ChaCha20-Poly1305 密钥加密（数据报附带 64 包抗重放滑窗）。本地 API、CLI（`kyokai network-transport`、`kyokai network-fec`）与“设置 › 网络 › 高级”新增 `network.transport`（默认 `auto` = QUIC 优先 + 350 ms Happy-Eyeballs 回退 TCP；可选 `quic`/`kcp`/`tcp`）与 `network.udp_fec`（默认 `auto` = 仅 TCP 会话开启 EasyTier UDP FEC；可选 `on`/`off`）；EasyTier 直连监听同时加入 `quic://`。在真实双内嵌 EasyTier 节点发布构建 `transportbench` 中，`near:20:0:1:5` 帧耗时 p99 由 TCP+FEC 的 `668 ms`（`94.7 %` 迟到）降至 QUIC-BBR 的 `34 ms`（`0.0 %` 迟到，输入 p99 `10 ms`）与 KCP-Turbo 的 `48 ms`（`0.0 %` 迟到），同时省去 20 % 链路 FEC 冗余流量（[networking.md](networking.md)、[protocol.md](protocol.md)、[platform-notes.md](platform-notes.md)）。
- **内置 smoltcp RFC 8985 尾包丢失探测（`core/third_party/smoltcp`）**：在 TCP 回退路径新增 TLP（`remote_has_sack`、`rto_count == 0`），丢尾包时约 2 个 RTT 即可恢复，无需等待 200 ms 以上 RTO 或折半拥塞窗口（`tail_loss_probe_recovers_before_rto`；`core/third_party/smoltcp/KYOKAI.md`）。
- **亚秒级防跳变匀流、编码器突发上限、助手即时唤醒与自动分辨率（`kyokai-core`）**：新增 80 ms 快速 `DeliveryControl` 滴答、路径切换自动重置基线（`on_path_change`）、更紧的窄带在途字节下限（20 / 32 KiB）、约 8 ms 自适应分片（2–64 KiB）、`Out` 写入器令牌桶视频匀流（1.25× 码率，局域网直通）、紧凑二进制热路径控制帧（`0x08`/`0x09`/`0x0A`，`compact-ctrl`）、拥塞期关键帧 500 ms 防风暴冷却、多屏聚合字节与帧龄预算、`agent.rs` 条件变量即时唤醒（`Targets::wake`）与 4 帧助手队列、Media Foundation 1.5× 峰值 / 0.5 s VBV 突发上限（`mf.rs`）、VideoToolbox 4 Mbit/s 以下 0.5 s 窗口（`vt.rs`）、硬件 HEVC 1.35× 码率系数、拥塞感知静止后锐化刷新，以及 `AutoResolution`（分辨率为自动时持续拥塞 8 s 降档、干净 20 s 恢复）（[remote-desktop.md](remote-desktop.md)）。
- **尖峰诊断与底层隧道遥测（`kyokai-core`、`internal/gui`）**：新增 `diag.rs`（零分配 8 s × 100 ms 环形缓冲，捕获并归类 `≥ 200 ms` 活动延迟尖峰且不记录任何密钥或敏感信息），暴露 EasyTier 底层隧道类型、丢包率与 FEC 修复统计，并在查看器路径胶囊提示中显示当前会话传输协议（[gui.md](gui.md)）。
- **协议与 ABI**：保持不变（`PROTOCOL = 10`、`ABI_VERSION = 11`、`本地 API = 2`），通过自动 TCP 回退与能力协商兼容 `<= 1.3.1` 旧版对端。
- **Android**：`versionCode = 10302`。
- **上游**：MyGo `v1.0.0-beta.12` → `v1.0.0-beta.13`（已通过 `go vet`、`mygo vet` 与 `internal/gui` 测试；继续保留未采纳 `migrate-ui` 对 `mobile_shell.go`/`mobile_theme.go` 的 `ui.Current()` 改写，因绑定函数在帧外执行会触发 panic）。已检查、未变：EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-13 检查）。

## 1.3.1（2026-12-13）

- **修复分屏小窗交换位置失效与闪烁（`internal/gui`）**：不再在 `panesView` 外层容器 `area.OnDragOver(false)` 中清除 `dragged`——此前指针从容器移入子放置区时 MyGo 会先同步触发 `area.OnDragOver(false)`（原生拖放放下前也会先清理悬停），导致“交换位置”放置区在每次移动时反复卸载与重新挂载、提示持续闪烁且松手无法交换。现在拖动期间放置区保持稳定挂载，放下即可正常交换位置（`TestPaneSwapAcrossAreaDoesNotFlicker`；[gui.md](gui.md)，“分组”）。
- **Android**：`versionCode = 10301`。
- **上游**：已检查，未变：MyGo v1.0.0-beta.12、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-13 检查）。

## 1.3.0（2026-12-13）

- **高刷串流与原尺寸 `raw-rgba`/`mjpeg` 解码修复（`core/third_party/rustdesk-qos`、`kyokai-core`、`internal/gui`）**：将 `VideoQoS` `MAX_FPS` 由 120 提升至 240，下调帧率上限立即生效并引入拥塞感知输入提帧（`user_in_congestion`），使最高 240 fps 的各档位稳定收敛并在排队/拥塞时及时退让；将 NV12 `Bitmap.UpdateYUV` 限定为仅对输出 YUV 的编解码器启用（`codecOutputsYUV` / `wantsNV12`），修复原尺寸 `raw-rgba` 占位画面与 NanoKVM `mjpeg` 解码失败（`TestViewerShowFullSizeRawAndMJPEG`；[remote-desktop.md](remote-desktop.md)）。
- **交付限速、自适应分片、NEON BGRA → NV12 与查看端资源优化（`kyokai-core`、`internal/gui`）**：新增 `video::DeliveryControl`（`[64 KiB, 4 MiB]` BDP 字节预算，拥塞排空收紧至 1× BDP；在采集与会话发送两端同步执行写入积压与最老在途帧时长门控；已确认载荷有效吞吐 EWMA、平滑恢复、静屏保护与仅探测学习基线 RTT）、按码率动态分片（`8 / 16 / ~64 KiB`）、字节感知的 `Out::bulk_room`、可选 `Message::Stats` 遥测（`sent_bitrate`、`wire_bitrate`、`queue_ms`）、高帧率次线性码率缩放、运动停止 250 ms 单帧 P 帧锐化刷新、多屏 1.8× 总预算与活动屏 1.5× 加权、活动负载 `RouteMeter` 门控、成对行 + 按位精确 `aarch64` NEON `bgra_to_nv12_planes`（1080p `1.93 → 1.13 ms`，4K → 1080p `6.48 → 1.60 ms`）、查看端按需槽位分配、多屏 NV12 `UpdateYUV`、桌面分段计时、隐藏标签页 2 fps 节流与即时恢复关键帧，以及发布构建 `streambench`（[platform-notes.md](platform-notes.md)）。
- **EasyTier 网内应用层安全加固（`kyokai-core`）**：将 `media::MAX_FRAME_BYTES` 对齐至 `(32 << 20) - 64`（匹配 `localapi.MaxPacket`）并新增 48 MiB 共享重组与 64 MiB 队列字节上限；恢复令牌绑定控制端设备密钥、后量子密钥、`ResumeKind` 与 `GrantOrigin`（系统随机源失败拒绝签发），更换密码、关闭/移除密钥、关闭“无需确认即可连接”或收紧密码授权时立即作废受影响的自动授权恢复令牌（保留手动确认恢复与已在线会话）；新增按设备密钥限流及官方核心共用回环下已固定设备的公平放行；向未固定被控端发送的 `client_hello` 仅附别名（`About::name_only()`）；非 macOS 主机禁用 VNC 回环 UDP 中继，macOS 仅在观测到 Apple 屏幕共享明文 `RFB 003.889\n` 问候并经 `/usr/sbin/lsof` 核实套接字进程归属后放行，否则 fail-closed 且保持普通 RFB TCP 可用（[security.md](security.md)、[identity-and-access.md](identity-and-access.md)、[remote-services.md](remote-services.md)）。
- **默认开启“尝试直接连接”（`kyokai-core`、`internal/gui`）**：新配置与首次运行引导的 `direct` 默认设为 `true`，同时保留已显式保存的 `"direct": false`（[networking.md](networking.md)）。
- **新增 Kyokai 登录密钥仅支持 ML-DSA-65（`kyokai-core`、`internal/gui`、`internal/ctl`）**：停止支持生成、导入或授权新的 Ed25519 密钥（`kyokai keys-generate` 改为生成 ML-DSA-65；SSH 仍支持导入 2048 位以上 RSA 与 ECDSA P-256/P-384），机密存储中既有旧 Ed25519 密钥在移除前仍可继续用于 Kyokai 登录与 SSH（[identity-and-access.md](identity-and-access.md)）。
- **协议与 ABI**：保持不变（`PROTOCOL = 10`、`ABI_VERSION = 11`、`本地 API = 2`），与 `1.2.2` 双向兼容。
- **Android**：`versionCode = 10300`。
- **上游与依赖**：将已撤回的 `serde`、`serde_core`、`serde_derive` 由 `1.0.229` 升至 `1.0.230`。已检查、未变：MyGo v1.0.0-beta.12、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-13 检查）。

## 1.2.2（2026-12-12）

- **选项卡的 × 恢复（`internal/gui`）**：1.2.1 中带名称的顶栏选项卡（包括显示中的那个）不画 ×；现在每个小窗的选项卡在带名称或只剩图标与 × 时都重新有 ×，与它的标题栏一样（`topTabPill`；`TestTopTabsFit` 在窗口变窄与重新变宽时清点它们）。
- **侧边栏的行带 ×（`internal/gui`）**：侧边栏中小窗的行以它的 × 结尾，与它的顶栏选项卡和标题栏一样；主页、分组与独立窗口的行没有。× 位于行按钮旁边而不在其中，以便辅助技术能访问到它（`sbRow`；`TestSidebarRowsClose`；[gui.md](gui.md)，“侧边栏”）。
- **Android**：`versionCode = 10202`。
- **上游**：已检查，未变：MyGo v1.0.0-beta.12、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-12 检查）。

## 1.2.1（2026-12-12）

- **顶栏选项卡像浏览器一样适应宽度（`internal/gui`）**：顶栏选项卡不再横向滚动。显示中的选项卡保留名称；其他选项卡放不下时，它们一起去掉名称（剩图标与 ×），再去掉 ×（只剩图标，名称移到提示中），然后显示中选项卡里的控件回到小窗的标题栏，最后才把离显示中选项卡最远的那些收进栏末端的“更多”，它显示收了几个并列出它们。带名称时的宽度在一份看不见的副本上测量，因此形态不会来回跳动（`fitTabs`、`keptTabs`、`viewerWindow.watchTabs`；移除 `tabsRoomMin`：控件按图标计算其他选项卡；`TestFitTabs`、`TestKeptTabs`、`TestTopTabsFit`、`TestControlsInTab`；[gui.md](gui.md)，“顶栏选项卡”）。
- **顶栏选项卡显示设备标志（`internal/gui`）**：小窗的选项卡与它的头像一样显示设备厂商或系统的标志，并在角上标出小窗的类型（桌面不标），使只剩图标的选项卡也能区分（`tabMark`、`App.aboutLocked`；[gui.md](gui.md)，“设备名称”）。
- **Android**：`versionCode = 10201`。
- **上游**：MyGo `v1.0.0-beta.11` → `v1.0.0-beta.12`（`go tool mygo migrate-ui` 建议在 Android 调色板与导航栏留白的绑定函数中通过 `ui.Current()` 读取窗口；未采纳，因为绑定函数在帧之外重新运行时没有当前窗口，`TestMobileViewsResponsiveAndLocales` 因此崩溃）。已检查、未变化：EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-12 检查）。

## 1.2.0（2026-12-12）

- **纯粹的远程桌面与加密服务隧道；移除 AI 计算机操作功能（`kyokai-core`、`internal/*`、`cmd/*`）**：移除了 AI 任务引擎、Bun/Pi `sidecar/`、CLI `ai*` 命令以及桌面端与移动端全部 AI 界面，同时保留 `1.x` 线路协议（`PROTOCOL = 10`）、FFI（`ABI_VERSION = 11`）与本地 API（`ProtocolVersion = 2`）兼容（忽略未知权限与入站 `ai-*` 消息；拒绝仅请求 `run-ai-task` 的旧客户端，允许空权限 `want: []`）。检测到旧版 AI 本地遗留文件的配置会显示停止支持提示与 **清理** 按钮（`kyokai legacy-ai-clear`；`TestLegacyAINoticeAndCleanup`）；`doc/*/computer-use.md` 重命名为 [remote-desktop.md](remote-desktop.md)。
- **Android Material 3 Expressive 悬浮胶囊导航、图标化操作区与设备详情页防回顶滚动（`internal/gui`）**：采用居中的悬浮胶囊底部导航岛（`mobileIsland` 与按压圆角形变 `m3Morph`）、64 dp 顶栏、48×48 图标按钮、88 dp 宽屏侧栏、带图标的设备详情操作区（全宽“打开桌面”主按钮 + 双列 `m3ActionTile` 图标操作瓷砖），以及稳定的 `DynamicOn` 滚动容器，定期状态刷新不再将设备详情页重置回顶部（`TestMobileFloatingIslandAndDeviceDetailActions`、`TestMobileDeviceDetailScrollPreservedAcrossStatusUpdates`；[gui.md](gui.md)，“Android 控制端”）。
- **相对鼠标（3D 游戏）按系统区分释放提示与自定义释放快捷键（`internal/gui`）**：在查看器“操作”菜单副标题及锁定期间的顶置点击穿透悬浮提示条中按当前操作系统显示释放快捷键（Windows / Linux 默认 `Ctrl+Alt+Shift+M`，macOS 默认 `Control+Option+Shift+M`，修饰键按系统显示 `Win`/`Super`/`Command`、`Alt`/`Option`、`Ctrl`/`Control`），在“设置 › 通用”新增点击录制自定义快捷键与恢复默认（持久化至 `gui.json` 的 `pointer_lock_release`）并在“操作”菜单提供直达入口，在 `Map`、`Translate`、`Legacy` 三种键盘模式下均可靠拦截并释放鼠标锁定（`takeGrabScan`、`sendInput`、`TestPointerLockReleaseShortcutAndHints`；[gui.md](gui.md)，“连接”）。
- **Android**：`versionCode = 10200`。
- **上游与依赖**：移除 Bun、Pi（`@earendil-works/*`）及仅 AI 使用的 Rust crate（`reqwest`、`rustls-platform-verifier`、`xcap`、`uni-ocr`、`windows-capture`、`objc2-vision`）。已检查、未变化：MyGo `v1.0.0-beta.11`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0（2026-12-12 检查）。

## 1.1.6（2026-12-11）

- **顶栏选项卡上下空间一致（`internal/gui`）**：容纳小窗控件的选项卡离窗口边缘 3 点、离其小窗 7 点，因为小窗自身的半个外边距叠加在栏的下边距上；现在上下各 5 点，在 macOS 的红绿灯旁，栏在选项卡下方留出与上方相同的距离（`topBarMetrics`、`TestTopTabEvenRoom`；[gui.md](gui.md)，“顶栏选项卡”）。
- **切换选项卡不再闪一下（`internal/gui`）**：切换后的第一帧先画出带标题栏的新小窗、浮在画面上的控制栏，栏也矮 6 点，下一帧才把控件移进选项卡；现在如果控件原本在选项卡中，并且新小窗的控件之前排布过，它们会立即跟过去（`watchTabControls`、`TestTabSwitchDrawsControlsInTabAtOnce`）。那一帧中路径胶囊的两行也不再叠在一起（`pathSlot`）。
- **Android**：`versionCode = 10106`。
- **上游与依赖**：Pi 1.9.1 → 1.10.0（三个 `@earendil-works` 包；它唯一的不兼容改动在 `codemode` 工具中，sidecar 并未使用；`bun test` 通过，包括完整执行一个任务的测试）。已检查、未变化：MyGo `v1.0.0-beta.11`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5（2026-12-11 检查）。

## 1.1.5（2026-12-11）

- **更新助手后重新连接（`kyokai-core`）**：更新被控端的助手会重启其引擎，引擎随之忘掉恢复令牌，控制端的下一次尝试便退回不带登录密钥的登录，被控端于是询问它的用户——而远程的控制端无人可答。现在恢复时也带上密钥（被控端先检查令牌），密码也像以前一样随每次尝试发送：两者都会重新登录而不询问（`a_resume_the_host_forgot_signs_in_again_without_asking`，此前用密钥时会失败；[protocol.md](protocol.md)，“恢复会话”）。
- **路径胶囊（`internal/gui`）**：一个胶囊，内有一盏灯（直连或按地址为绿色，中继为橙色，暂停或超时为红色），以及上下叠放的短词（直连、中继、IP、已暂停）与延迟（8ms、118ms、1.2s、12s、超时），两者各占固定宽度的位置；地址移到提示中。“输入已暂停——连接跟不上”每次出现都会使控制栏变宽，控件随之在顶栏选项卡与标题栏之间跳动；现在胶囊宽度不变，控件与标题栏中的控制栏都按迄今最宽时计算，时有时无的内容最多让它们移动一次。胶囊只在构成它的内容变化时才重建，提示不再随数字闪烁（`viewPath`、`delayLabel`、`pathSlot`；`TestPathChipKeepsItsWidth`、`TestDelayLabel`；[gui.md](gui.md)，“连接”）。
- **提示消息位于“设置”之上（`internal/gui`）**：短暂的提示消息（“Kyokai 已是最新版本。”）曾位于小窗底部，被请求它的“设置”面板挡住；现在它以单独的叠加层浮在所有面板之上（`toastView`、`TestToastAboveSettings`）。
- **默认使用顶栏选项卡（`internal/gui`）**：新安装默认使用顶栏选项卡；此前的安装保留侧边栏（`TestNewInstallStartsWithTopTabs`）。
- **Android**：`versionCode = 10105`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.11`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.1（2026-12-11 检查）。

## 1.1.4（2026-12-11）

- **单向路由（`kyokai-core`）**：繁忙的被控端上，EasyTier 节点可能忘掉控制端的路由，而控制端仍保留着自己的，经该网络的每次拨号都会失败，直到某个节点重新启动（2026-12-11 持续约 20 分钟）。现在控制端按被控端与网络分别计数该网络公布了被控端、却没有承载其中任何连接的尝试（`net::Stale`）；连续两次后，没有其他会话在该网络上工作时，它自行重启该网络的节点（`session::network_busy`、`Network::restart_node`；每个会话一次，每个网络 10 分钟一次），并最多等待 30 秒直到被控端再次被列出（`await_routes`）；否则会话以 `broken` 失败并带 `sessions[].restart_network`，查看窗口提供“重启网络并重新连接”。新增：本地 API 的 `network.restart`、`kyokai network-restart`。日志保留 EasyTier 关于节点忘掉对端路由的记录（[networking.md](networking.md)，“单向路由”；`a_network_that_never_carries_is_taken_for_one_way`、`only_working_sessions_hold_a_network`、`a_restart_is_offered_on_a_broken_session`、`a_joined_network_restarts`、`the_log_keeps_only_easytiers_forgotten_peers`、`TestRestartNetworkOffered`）。
- **更宽松的顶栏选项卡（`internal/gui`）**：容纳小窗控件的选项卡在它们的高亮上下各留 5 点（`tabCtlInset`），圆角与它们的同心；此时栏从 40 点增高到 46 点（`tabCtlBarH`）。
- **Android**：`versionCode = 10104`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.11`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.1（2026-12-11 检查）。

## 1.1.3（2026-12-11）

- **顶栏选项卡只剩一行（`internal/gui`）**：使用顶栏选项卡且只显示一个小窗（单独的，或在分组中最大化的）时，栏中有空间，这个小窗的控件——AI 会话的“重命名”与状态、控制栏、小窗的按钮——即进入它的选项卡，它的标题栏不再绘制，窗口只有一行标题而不是两行（`controlsInTab`、`tabControls`、`paneButtons`；[gui.md](gui.md) 的“窗口”）。移动有相差 48 点的两个阈值（`tabCtlSlack`），比较的宽度不随移动而变，其他选项卡至多保留 160 点（`tabsRoomMin`），拖动选项卡或菜单、选择器、搜索、设置打开期间冻结，控制栏回到标题栏而不是浮在画面上（`holdInHead`）：窗口以 8 点为一步从 900 点拉到 1700 点再拉回，控件恰好移动两次（`TestControlsInTab`、`TestTopTabControls`、`TestTopTabControlsAI`、`TestTopTabControlsHome`）。
- **分屏列表在其选择移动了它的按钮时关闭（`internal/gui`）**：从分屏按钮的列表中选择一个小窗，可能在察觉列表关闭之前就重建了这个按钮，列表随后一直被当作打开——在另一个菜单关闭之前，没有小窗再接收键盘，顶栏选项卡也保持原样。现在按钮在离开时关闭它的列表（`TestTopTabSplitListCloses`）。
- **上游检查（`internal/version`）**：`Older` 对预发布版本遵循语义化版本的优先级；此前它把 `v1.0.0-beta.10` 相对 `v1.0.0-beta.11` 视为最新，`deps check` 因此漏报了 MyGo 的更新（`TestOlder`）。
- **测试（`internal/gui`）**：`TestSettingsReachAnEngineOnceItRuns` 把应用的状态文件夹放在它自己的临时文件夹中，尽力删除：测试结束时应用可能仍在那里写入，`t.TempDir` 的清理在 Windows 上偶尔失败。
- **Android**：`versionCode = 10103`。
- **上游与依赖**：MyGo `v1.0.0-beta.10` → `v1.0.0-beta.11`（`go tool mygo migrate-ui`：视图与处理函数从 `ui.Current` 取得窗口，而不是通过 `*ui.Context` 参数）；Go 1.27.5 与 `golang.org/x/net` v0.65.0（1.1.2 之后）。已检查、未变化：EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.1（2026-12-11 检查）。

## 1.1.2（2026-12-10）

- **修复 Windows 被控端严重破音（`core/kyokai-core`）**：
  - `1.0.0` 起 Windows WASAPI 采集循环（`audio.rs`，`loopback::run`）每 5 毫秒轮询一次，在未读到新包时立即插入 5 毫秒全零静音，而共享模式 WASAPI 周期通常为 10–20 毫秒，导致正常播放期间每隔一个周期就被切入 5 毫秒断层静音并以 1.5 倍速撑爆控制端抖动缓冲。现在仅在回环模式下连续至少四个设备周期（不少于 80 毫秒）未收到包后才由 `IdleFlush` 按实时速率补送静音，冲刷半秒静音门限后即停止（`idle_flush_never_injects_silence_during_active_playback`、`idle_flush_flushes_silence_gate_after_playback_stops`）。
  - WASAPI 混音格式解析（`SampleFormat`、`parse_format`、`decode_samples`）现明确区分 32 位 IEEE 浮点与 16、24、32 位整型 PCM（此前 32 位整型 `WAVE_FORMAT_PCM` 会被误作浮点解码），采用对齐安全的按字节解包并清洗超界与非有限样本，在切换设备或采样率时重置重采样器相位，复用 `IMMDeviceEnumerator`，并在遇到 `AUDCLNT_E_SERVICE_NOT_RUNNING` 时重新打开流（`wasapi_format_parsing_and_decoding`、`resampler_resets_phase_and_sanitizes_samples`、`wasapi_loopback_opens_default_output`）。
- **Android**：`versionCode = 10102`。
- **上游与依赖**：Pi 1.9.0 → 1.9.1（`sidecar/package.json`、`sidecar/bun.lock`；sidecar 使用的 SDK 调用无变化；`bun test` 18/18）。已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5（2026-12-10 检查）。

## 1.1.1（2026-12-10）

- **EasyTier 启动子进程时 macOS 上不再中止（`core/kyokai-core`）**：EasyTier 在 macOS 上每次列举网卡都会通过 `tokio::process` 启动 `networksetup`，tokio 随之安装不带 SA_ONSTACK 的 SIGCHLD 处理器；核心原先只在启动官方 EasyTier 核心之后才加上这个标志，在那之前，子进程退出的信号若落在 Go 线程上，就可能使 GUI 或 `kyokai-svc` 中止（"non-Go code set up signal handler without SA_ONSTACK flag"，见于 CI 在 macOS Intel 上的 ABI 冒烟测试）。现在网络运行时在启动时、任何节点之前自行安装该处理器并加上标志（`net::sigchld_on_stack`、`sigchld_runs_on_the_signal_stack`）。Linux 上的 Go 宿主不加标志时 3 次中止 3 次，加上后 3 次都撑过了 800 个子进程退出（[upstream.md](upstream.md)）。
- **测试（`core/kyokai-core`）**：剪贴板共享测试等共享读到自己写入后的序号再复制；更早复制时，共享会把这次复制当成自己的写入（曾使 Windows ARM 上的 CI 失败一次；其模拟剪贴板现在在序号变化前 50 毫秒就显示写入）。
- **Android**：`versionCode = 10101`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.0（2026-12-10 检查）。

## 1.1.0（2026-12-10）

- **会话在有丢包的路径上保持顺畅（`core/third_party/smoltcp`、`core/kyokai-core`）**：Kyokai 内置的 smoltcp（数据面的 TCP）增加了四处修改，列于其 `KYOKAI.md`：
  - 选择性确认丢包恢复（RFC 6675）在一两个往返内修复一个窗口中的每一处空洞，不再等待重传超时；接收方最多报告三个区间。
  - 报告了空洞之上新字节的确认即使携带数据也算作重复确认，因此与回传视频并行的输入消息丢失后，再发出三条消息、经过一个往返就会重发，而不是等 200 毫秒。
  - CUBIC 按确认的字节数增长（RFC 3465）。
  - 背后没有排队的丢包（TCP Veno 的判断），例如 Wi-Fi 上的随机丢包，只把窗口减小十分之一而不是 30 %。

  内嵌的 EasyTier 节点还请求启用 UDP 前向纠错（`enable_udp_fec`；官方核心不变，任何标准 EasyTier 服务器都可使用，无论是否支持它）。用新的 `linkbench` 测试在 40 毫秒、0.5 % 丢包下实测：送达帧数 403 → 844–879（共 901），晚到帧 62 % → 不到 1 %，输入 p99 约 190 → 28–56 毫秒，批量 4.6 → 15 Mbit/s（[platform-notes.md](platform-notes.md)）。
- **两个会话共享剪贴板时引擎不再崩溃（`core/kyokai-core`）**：引擎的各会话轮流调用系统剪贴板（`clipboard::one`）；两个会话同时读取 macOS 剪贴板曾使控制端引擎崩溃（`shares_call_the_clipboard_one_at_a_time`）。
- **重连后“动态分辨率”依然生效（`internal/gui`）**：查看器向新会话再次发送显示配置（`lastDispSID`），无头 Mac 重连后不再推流其 1920×1080 的替身显示器。
- **macOS 构建（`core/kyokai-core`）**：`display_mode.rs` 在 macOS 上导入 `mode_points`。
- **Android**：`versionCode = 10100`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.0（2026-12-10 检查）。

## 1.0.6（2026-12-09）

- **macOS 虚拟 Retina 显示器以精确的 Retina 尺寸出现（`core/kyokai-core`）**：开启 HiDPI 时 `CGVirtualDisplayMode` 以逻辑点数注册（1× 时以像素注册），WindowServer 因此在 `pw`×`ph` 像素上提供精确的 `lw`×`lh` @ 2× 模式，显示器以该模式出现，原地调整大小时亦然；以像素注册时不提供这样的模式（只有宽度不超过 1920 像素的 2× 模式），Mac 绘制缩放后的 1× 显示器（`mode_points`、`mode_points_registers_points_for_retina`）。经 SSH 在无头 Mac mini（M4，macOS 27.2.1）上用测试显示器实测：创建时为 3324×1702 像素上的 1662×851，原地调整后为 2298×1412 像素上的 1149×706，并由独立进程设置模式。
- **Windows 与 Linux 被控端的“动态分辨率”保持其缩放（`internal/gui`）**：只有 Mac 被控端会被请求小窗尺寸乘以控制端每点的像素数；其他被控端只改变分辨率，按 1.0.3 之前的做法请求以点计的小窗尺寸，界面不再缩小（`hostDIP`、`TestHostDIP`）。
- **Android**：`versionCode = 10006`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.9.0（2026-12-09 检查）。

## 1.0.5（2026-12-09）

- **macOS 虚拟 Retina 显示器：精确的 Retina 模式、镜像，以及能够移除的显示器（`core/kyokai-core`、`cmd/kyokai-svc`）**：
  - Core Graphics 不向创建虚拟显示器的进程列出其模式，而创建者配置过的虚拟显示器在创建者退出前不会移除：1.0.4 中显示器尺寸由 macOS 自行决定（请求 1662×851 时为 1344×688 点，或 1×），镜像到它失败，之前的虚拟显示器一直残留，直到视频流找到一个无法采集的显示器。现在每次配置（模式、镜像、结束镜像）都由受控端为此启动的受保护 `kyokai-svc display-mode` 完成：它选择恰好 2× 的模式，在同一次会话级配置中连同镜像一起设置后退出（`display.select`、`displayModeCmd`、`select_request_crosses_and_is_checked`）。
  - 镜像到虚拟显示器的是物理显示器，绝不是 macOS 的无头占位显示器或 Kyokai 的显示器（`mirror_source`、`mirror_source_is_physical`）。
- **Android**：`versionCode = 10005`。
- **上游与依赖**：Pi 1.8.0 → 1.9.0（`sidecar/package.json`、`bun.lock`；sidecar 使用的 SDK 调用无变化；`bun test` 18/18）。已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5（2026-12-09 检查）。

## 1.0.4（2026-12-09）

- **macOS“动态分辨率”不再使会话代理崩溃（`core/kyokai-core`）**：
  - `Modes::of` 用立即求值的 `then_some` 构造返回值，因此 Core Graphics 不给出模式列表时（对代理自己创建的虚拟显示器总是如此）会释放一个空数组，`CFRelease(NULL)` 在每次“动态分辨率”时终止代理：视频流停止，虚拟显示器随进程消失，会话显示“没有会话代理”。现在空值时不释放任何东西（`modes_of_a_display_without_modes_is_none`）。
  - 虚拟显示器只提供一个后备像素的模式，macOS 另以其一半的点数提供它（即 Retina 模式），不再同时提供逻辑尺寸（那样可能以 1× 显示器出现）；受控端不再为本进程读不到的模式等待一秒；日志记录显示器出现时的点数（`retina=`）。
- **Android**：`versionCode = 10004`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 1.0.3（2026-12-09）

- **Retina 控制端 → macOS 受控端清晰度（`internal/gui`）**：
  - 查看窗口现在跟随绘制画面处控制端每点的像素数（`observeScale`，视频流开始时以窗口的比例为初值；含手机端），因此在 Retina 显示器上“动态分辨率”会以 200% 向 Mac 请求两倍于小窗的尺寸，开与关“高清渲染 (Retina / HiDPI)”发送不同的 `display-config`（`TestViewerRetinaScale`）。此前该比例始终为 1，Mac 绘制 1× 显示器，再由控制端放大。
  - “原始大小”按被控端每个像素一个屏幕像素显示（关闭“高清渲染”时一个点）（`originalSize`、`TestViewerOriginalSizeRetina`）。
  - “显示器”菜单只在“虚拟 Retina 显示器”与“高清渲染”适用时勾选它们；在“适应窗口”下点击其中任一项会连同它一起打开“动态分辨率”，而不是改变一个无人读取的设置（`retinaChecks`、`toggleVirtualRetina`、`toggleHiDPI`、`TestRetinaChecks`、`TestToggleVirtualRetina`）；手机端查看窗口现在把画面区域尺寸交给“动态分辨率”。
- **macOS 虚拟 Retina 显示器与采集（`core/kyokai-core`）**：
  - `CGVirtualDisplay` 按所请求的后备像素创建，同时提供这些像素与逻辑尺寸；优先选择恰好 2× 的模式（`mode_score`、`mode_score_prefers_exact_retina`），并与镜像在同一次会话级显示配置中设置；记录逻辑尺寸、后备像素、所选模式与当前模式的尺寸；可选的私有选择器先用 `respondsToSelector:` 检查，并保留描述符的队列。
  - 采集时在位置相同的显示器中找到虚拟显示器，镜像的显示器只列出一次，后备像素取自模式、虚拟显示器的尺寸、镜像它的显示器的模式或 ScreenCaptureKit 的 `pointPixelScale`，不再退回到点数（`pick_display`、`backing_pixels`、`displays_sharing_a_place_are_told_apart`、`backing_pixels_fall_back`）。
- **Android**：`versionCode = 10003`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 1.0.2（2026-12-09）

- **macOS 26/27 顶栏与折叠图标栏留白修复（`internal/gui`）**：
  - 新增 `titleBarMetrics`、`railMacWidth`（`railMacW = 82`）与 `railTopSpacerH`，改为直接依据 `TitleBar.Bottom` 对齐红绿灯垂直中心线，消除 macOS 26/27 `contentLayoutRect` 额外工具栏安全区高度（约 `67pt`）造成的顶栏、侧边栏顶行、独立窗口标题栏与折叠图标栏大片留白。
- **三平台顶栏窗口拖动与选项卡拖动换位 / 独立窗口（`internal/gui`）**：
  - 在 `topTabsView`（将 `top-drag` 移出横向 `ScrollView` 并将 `top-tabs-scroll` 设为 `Shrink(1)`）、`sb-top`、`railView` 与 `paneHeader` 的全部非控件空白区域启用 `.DragWindow()`，修复 Windows、macOS、Linux 上顶栏空白区域无法拖动窗口的问题（`TestTopTabsBarWindowDragRegions`）。
  - 支持在顶栏与侧边栏拖动选项卡（含分屏组合标签）调整顺序并显示 `2pt` 强调色插入指示线、从分屏组拆出为独立标签、将独立窗口标签拖回指定位置（`dropTabOnBar`），以及拖出 Kyokai 窗口在鼠标释放位置创建独立窗口（`tearOffTab`、`TestTopTabsDragReorderAndTearOff`）。
- **Android**：`versionCode = 10002`。
- **上游与依赖**：已检查、未变化：MyGo `v1.0.0-beta.10`、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 1.0.1（2026-12-09）

- **macOS 27 标准红绿灯位置与顶栏/侧边栏对齐（`internal/gui`）**：
  - 将 `TitleBarOptions` 从硬编码的 `TrafficLightPosition`（`(9, 23)` / `(14, 15)`）切换为 AppKit 原生
    `TitleBarHiddenInset` 统一工具栏，使 macOS 26/27 按系统标准内边距放置红绿灯并呈现匹配的窗口圆角。
  - 将 `topTabsView`、`sidebarView` 顶行、`railView`（`railMacW = 92`）、`protected-shell` 及独立窗口
    `paneHeader` 动态对齐到 `c.TitleBar()` 的高度与左侧宽度（`TestMacOSTrafficLightAlignment`）。
- **macOS 虚拟 Retina 显示器与 `dynamic-display` 修复（`core/kyokai-core`、`internal/localapi`、`internal/gui`、`locales/*`）**：
  - 将无状态 `DisplayModeGuard` 重构为有状态 RAII `DisplayModeState`，修复连续调整窗口尺寸时旧守卫析构顺序导致画面立刻回滚的问题。
  - 新增 macOS `CGVirtualDisplay` **虚拟 Retina 显示器**（`Kyokai Retina Display`，支持 2× HiDPI、物理主屏会话级镜像与无头 Mac 自动引导 `2880×1800` @ 2×），生效期间自动将 `auto` 画面尺寸提升为 `native` 并重新打开采集流，同时通过 `agent.rs` 转发至用户会话代理以完整支持 `跟随 Kyokai` / `后台服务` 助手模式。
  - 在 `Sessions::list()` 中暴露实时 `SessionInfo.Features`，在 Kyokai 原生桌面查看器的“显示器”菜单新增 **虚拟 Retina 显示器**（macOS 受控端默认开启）与 **受控端分辨率** 预设、在“画质 › 分辨率”中联动 **动态分辨率**，并同步支持 Android 移动端显示切换（`TestViewerVirtualRetinaAndHostResolution`、`plan_retina_scales_and_clamps`）。
- **Android**：`versionCode = 10001`。
- **上游与依赖**：MyGo 自 `v1.0.0-beta.8` 升级至 `v1.0.0-beta.10`（同时修复 `tools/deps update` 使用解析出的最新版本而非 `@latest`）。已检查、未变化：EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 1.0.0（2026-12-09）

`v1.0.0` 正式里程碑版本：新增跨平台纯 Rust AAC-ELD 音频解码彻底修复 Apple 屏幕共享无声问题，支持 Apple VNC 自适应与手动画质档位、消除启动丢包冻结与极度卡顿，为 Kyokai 原生受控端新增自适应动态分辨率与 Retina（`dynamic-display`），新增前端侧边栏 / 顶栏选项卡布局切换，全面推进面向高帧率游戏串流的性能架构升级（最高 240 FPS、150 Mbps QoS、桌面端零拷贝 NV12 GPU 渲染、ABI v11 3D 相对鼠标），并完成全平台受控端与控制端管线审查修复。

- **Apple 屏幕共享音频、画质与卡顿冻结修复（`core/kyokai-core`、`internal/rfb`、`internal/remotedesk`、`internal/localapi`、`internal/gui`）**：
  - 内置纯 Rust ISO/IEC 14496-3 AAC-ELD（`AOT 39`，48 kHz 立体声，480 帧/包）软解器（`aac_eld_sw.rs` + `aac_eld_tables.rs`，静态表取自 FFmpeg `libavcodec/aactab.c`，LGPL-2.1+），在 Windows、Android 以及缺少系统 `libavcodec` 的 Linux 上开箱即用；同时修复 macOS AudioToolbox `feed_packet` 误返回 `0`（EOF）而非 `NEED_MORE_INPUT`（`-1`）的问题。
  - 新增 Apple VNC / 远程服务 **画质** 档位菜单（`自动`、`低`、`均衡`、`高`、`极高`、`无损`）并支持会话内实时动态调整（`SetQuality`）；为 Kyokai 桌面查看器及 RDP/VNC 查看器新增独立于受控端系统音量的 **音量** 菜单（`静音`、`25%`–`100%`），配合无爆音淡入淡出与 `player.Close()` 干净退出。
  - 彻底消除 Apple VNC 启动冻结与卡顿：确保 `SetDisplayConfig` 在启动 Apple 媒体流前下发，补齐 `OfferOptions`（`HEVC`/`H264`、`DecoderMaxPixelRate`、`ImmediatePlayout`），新增 AVCC/HVCC 转 Annex B 与解码错误自动 `RequestMediaKeyframe()`，为 macOS 环回 UDP 隧道新增 `LAN_IP -> 127.0.0.1` 桥接（`SO_REUSEADDR`、4 MiB `SO_RCVBUF`）、独立 localapi 解复用 `readLoop`、加大隧道缓冲（`UDP_QUEUE = 1024`、`MAX_UDP_PAYLOAD = 2048`、`PIECES = 32`、`KEEP = 16 MiB`、即时 `ack_due`），并将远端光标解耦为零拷贝 GPU 叠加层配合按槽位脏矩形 64 位 `convertBGRA`。
- **标准 VNC、RDP 与 SSH/SFTP 升级（`internal/rfb`、`internal/rdp`、`internal/remotedesk`、`internal/gui`）**：
  - 标准 VNC：实现 `ContinuousUpdates`（`-313` / 消息 `150`）、`QEMU Extended Key Event`（`-258` / 消息 `255/0`）、Tight 梯度缓冲复用、单屏 `ExtendedDesktopSize` 与补全缺失键符号（`Pause`、`ISO <`、`F13–F20`）。
  - RDP：修复 `AVC444`/`AVC444v2` 双路 H.264 解码会话、GFX 表面清理与提前 `FrameAcknowledge`、`DisplayControl` 偶数高度与 200 ms 节流，优先于 PCM 协商 `WaveFormatOpus` 与纯 Go `WaveFormatDVIADPCM` 音频解码，并支持 `SendPause` / `SyncLocks`。
  - SSH 文件传输：启用 SFTP 并发读写（`MaxConcurrentRequestsPerFile(64)`）与 256 KiB 缓冲 SCP。
- **前端侧边栏 / 顶栏选项卡切换与 Android 移动端修复（`internal/gui`、`locales/*`）**：
  - 在 **设置 › 通用** 与 `Ctrl+K` 命令面板中新增实时 **导航栏布局** 切换（`侧边栏` / `顶栏选项卡`，持久化至 `Prefs.NavLayout`），实现 `topTabsView` 并补充 `ui.NewTester` 回归测试。
  - Android 移动端查看器：将视频帧到达时的 60 Hz 全树重建改为 `v.updateFrame(...)`，在比较 `(fbW, fbH)` 前先按比例钳位至 `3840×2160` 消除 QHD+ 竖屏无限重设分辨率循环，将动态分辨率扩展至 VNC，并挂载 `clipNote.view()` 气泡。
- **Kyokai 受控端自适应动态分辨率与 Retina 及跨平台全面审查（`core/kyokai-core`、`core/third_party/rustdesk-dxgi`、`internal/gui`）**：
  - 新增 `dynamic-display` 能力（`display-config` 消息，严格校验 `control-input` 权限）与 RAII `DisplayModeGuard`（macOS CoreGraphics HiDPI/Retina 模式切换与退出恢复，Windows `CDS_FULLSCREEN` 切换与恢复），并接入 Kyokai 原生桌面查看器“显示”菜单。
  - Windows 受控端：启动时调用 `SetProcessDpiAwarenessContext(PER_MONITOR_AWARE_V2)`，修复 `rustdesk-dxgi` `Displays::next` 跳过无输出适配器，升级 `mf.rs` 支持最多 4 路并发硬件编码、遍历多硬件 MFT（修复双显卡 Optimus）与 `Encoder::pump` `yield_now()`，修复 WASAPI `WAVEFORMATEXTENSIBLE.SubFormat` 校验、`AUDCLNT_E_DEVICE_INVALIDATED`/默认音频设备热插拔重连及空闲 5 ms 静音尾帧推送，修复 `input.rs` 触控板分数滚动累积、`Event::Text` 释放修饰键与 `MapVirtualKeyW` `wScan`，并将 `agent::follow_input_desktop` 节流至 50 ms。
  - Linux 与 NanoKVM 受控端：`va/hevc.rs` 将 `VA_ENC_PACKED_HEADER_SLICE` 改为可选以解锁 AMD Mesa `radeonsi` HEVC 硬编，Wayland `SelectSourcesOptions` 传入 `restore_token`，修复 NanoKVM 滚轮方向（`-dy`）并支持 CH9329 相对鼠标（`0x05`）。
  - 剪贴板与会话 QoS：4K 剪贴板图片改用 `Compression::Fast` + `Filter::Sub` 且脱离 `run_session` `select!` 异步编码；将 `Out` 发送器升级为三级优先级队列（`urgent` → `video` → `bulk`）。
- **100x 游戏串流性能架构与 ABI v11（`core/kyokai-core`、`internal/core`、`internal/localapi`、`internal/gui`）**：
  - 将 `video::MAX_FPS` 提升至 `240`（新增 `90 / 120 / 144 / 240 fps` 选项）、`MAX_IN_FLIGHT` 提升至 `48`、QoS 码率上限提升至 `150 Mbps`；桌面端 4:2:0 原始比例流启用零拷贝 `WantNV12` → `bm.UpdateYUV(ui.NV12)`；将 `localapi.WritePacket` 升级为单次系统调用 `net.Buffers`（`writev`）。
  - 将 `kyokai_abi_version` 从 `10` 升至 `11`，导出 `kyokai_pointer_grab` 与 `kyokai_pointer_read`，为 Windows、macOS、Linux 与 NanoKVM 提供 1000 Hz 3D 游戏相对鼠标输入（`Event::PointerRel`）。
- **Android**：`versionCode = 10000`。
- **上游与依赖**：已检查、未变化：MyGo v1.0.0-beta.8、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.5（`c8fcee5`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 0.9.1（2026-12-09）

优化远程桌面（RDP）、Apple 屏幕共享与 VNC 在 Retina / HiDPI 控制端上的清晰度与显示选项，修复移除密钥导致界面闪退的线程安全问题，加固后量子认证并升级至 RFC 9881 标准 ML-DSA-65 密钥格式，补齐 RDP/VNC 标题栏与悬浮工具栏体验，修复 RDP 与 Apple 屏幕共享音频，修正 macOS VNC 鼠标/触控板滚动逻辑并支持滚动方向切换，以及修复剪贴板同步并新增剪贴板更新方向气泡。

- **Retina / HiDPI 动态分辨率与缩放（`internal/remotedesk`、`internal/gui`）**：
  - 在 `viewerWindow` 与 `screenClient` 中实时跟踪控制端显示器的物理 DPI 缩放系数（`p.Scale()`），使首次连接与防抖动态分辨率均按控制端物理 Retina/HiDPI 像素请求，而非 1× 逻辑点，并在窗口跨不同 DPI 显示器拖动时自动适配。
  - 新增 `remotedesk.DisplayConfig`（`SetDisplayConfig`）并按协议分别处理 HiDPI：RDP 发送物理像素与标准档位 `DesktopScaleFactor`（`100%–500%`）；Apple 屏幕共享虚拟显示器（`0x1d`）按 `2×` Retina 密度请求逻辑点、执行 `2×` 光标合成并保持在 `8192` / `32 MP` 帧缓冲上限内；标准 VNC（`ExtendedDesktopSize`）在“自动”缩放下保持 1:1 物理 Retina 像素，在手动选择缩放比例时按 `100 / 缩放比例` 缩放桌面尺寸，并在服务端首次宣告 `ExtendedDesktopSize` 前排队暂存首帧 `SetDesktopSize` 请求。
  - 修复 Retina 屏幕上“原始大小”按 1:1 物理像素（`fb / dipScale`）显示及指针坐标映射，并修复移动端 RDP 动态分辨率写入控制端 DPI 缩放比例而非固定 `100%`。
- **扩展“显示”菜单与 RDP/VNC 工具栏对齐（`internal/gui`、`locales/*`）**：
  - 新增 **高清渲染 (Retina / HiDPI)** 开关（默认开启）、**缩放比例**子菜单（`自动（匹配当前屏幕）`、`100%`–`300%`）、**分辨率**子菜单（`动态分辨率`、`默认` 及 `1280×720` 至 `3840×2160`）以及 **滚动方向**子菜单（`标准` / `反向（自然滚动）`），按 `(设备, 服务)` 持久化至 `gui.json`（`service_viewers`），并在连接统计叠加层（Debug HUD）中显示当前 `@ scale%`。
  - 使 RDP 与 VNC 工具栏与 Kyokai 桌面查看器保持一致：宽度允许时自动停靠到窗格标题栏中间（`headToolbarTab`），浮动时支持沿顶部横向拖动（共享 `Prefs.ToolbarAt`）、溢出菜单、折叠/展开（`ServiceViewerPrefs.Folded`）以及进入全屏时自动恢复浮动。
- **界面移除密钥闪退修复（`internal/gui`）**：
  - 修复在确认弹窗后移除密钥时因后台 goroutine 直接修改 MyGo 信号导致 `mygo/ui.pop` 越界闪退的问题（以及 `keys.go`、`network.go`、`sessions.go`、`views.go` 中 4 处同类后台/重入信号竞态），全部改为经 `a.update` / `a.later` 调度回主线程。
- **后量子密码加固与 RFC 9881 ML-DSA-65 密钥格式（`core/kyokai-core`、`internal/gui`）**：
  - 在 `session.rs` 中将 `require_pq` 加固为同时要求混合 `pq-kem`（ML-KEM-1024）与 `pq-identity`（ML-DSA-65）身份签名，防止首次未固定连接时被剥离后量子身份认证。
  - 将未加密 ML-DSA-65 私钥导出升级为标准 IETF RFC 9881 PKCS#8 `PRIVATE KEY`（`OID 2.16.840.1.101.3.4.3.18`，`both` 编码，移除旧版 `Comment:` 头），同时完整向后兼容导入 RFC 9881 `seed [0]` / `both`（恒定时间校验种子与展开私钥一致性）及旧版 `KYOKAI [ENCRYPTED] ML-DSA-65 PRIVATE KEY`；清零临时密钥缓冲区，在一次性密钥卡片中同时显示公钥、指纹与 **复制公钥**，并在保存私钥时自动写入同路径 `.pub` 公钥文件。
- **RDP 与 Apple 屏幕共享音频及 ABI v10（`core/kyokai-core`、`internal/core`、`internal/remotedesk`、`internal/gui`）**：
  - 通过新增突发块安全缓冲（`newBurstLiveSound`，500 ms 裕量且填充阶段不截断到来的 200–250 ms `rdpsnd` 音频块）修复 RDP 音频被截断与卡顿问题。
  - 将 `kyokai_abi_version` 从 `9` 升至 `10`，新增 `kyokai_audio_open_codec` 并在 `kyokai_decoder_available` 中支持 `"opus"` 与 `"aac-eld"`；实现 AAC-ELD（48 kHz 立体声，480 帧/包）解码（macOS 使用 AudioToolbox，Linux 使用系统 FFmpeg `AV_CODEC_ID_AAC_LATM`，Windows 按需探测 Media Foundation），并打通 Apple 高性能屏幕共享系统音频与 VNC/RDP **声音**开关。
- **macOS VNC 与远程桌面鼠标/触控板滚动修复（`internal/rfb`、`internal/remotedesk`、`internal/gui`）**：
  - 统一 `remotedesk` 滚动符号约定（`dx > 0` 向右、`dy > 0` 向下）并在 RFB/Apple 侧取反，修复 VNC / Apple 屏幕共享滚动反向问题；为 Apple `0x17` 保留触控板 `precise` 连续滚动模式（`flags = 2`），消除逐帧强制取整为整行的跳动；修正 Apple 非 `0x17` 按钮 4/5 滚轮步进（每格 3 次脉冲而非 10 次）；新增按服务保存的 **滚动方向**（`标准` / `反向`）选项。
- **剪贴板同步修复与方向更新气泡（`internal/rfb`、`internal/gui`、`locales/*`）**：
  - 修复 macOS VNC 收到延迟承诺剪贴板（`0x1f` 且 `promise = 1`）时自动发送 `RequestClipboard`（`0x0b`）拉取完整内容；为 `rfb.Clipboard.Text` 增加 `public.utf16-plain-text` 回退；为标准 VNC `ClientCutText` / `ServerCutText` 支持 UTF-8，修复中文/Emoji 复制失败与乱码。
  - 为 RDP/VNC 窗格新增前台定期本地剪贴板轮询、后台到达的远端剪贴板暂存、`isMineClip` 机密过滤（防止 Kyokai 密码/密钥泄露至 RDP/VNC），并在 Kyokai 原生查看器与 RDP/VNC 窗格底部中央新增自动消失的剪贴板更新气泡，明确提示同步方向（`控制端 → 受控端` / `受控端 → 控制端`）与简短内容摘要。
- **Android**：`versionCode = 901`。
- **上游与依赖**：RustDesk `1.5.4` → `1.5.5`（`c8fcee5`，已审阅差异：复用文件无改动）；已检查、未变化：MyGo v1.0.0-beta.8、EasyTier v2.7.1（`0d9c52b`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 0.9.0（2026-12-09）

参考 [Open Screen Sharing](https://github.com/nekohasekai/open-screen-sharing)（`5137abb`）全面升级远程桌面（RDP）、Apple 屏幕共享与 VNC 引擎，引入统一会话层、零 cgo 硬件视频解码、VNC 加密隧道 UDP 中继及 `v0.8.x` → `v0.9.0` 无感平滑迁移。

- **RDP 引擎根因修复与升级（`internal/rdp`、`internal/rdp/codec/h264`、`internal/rdp/ntlm`）**：
  - 修复 MCS Connect-Response 中 `clientRequestedProtocols` 校验写死 `0x0b` 导致 NLA（`0x0a`）与仅 TLS（`0x01`）握手必败的致命故障，并兼容 4 字节短 `TS_UD_SC_CORE` 及 `xrdp` 等服务端分配部分或零个静态虚拟通道（`count <= len(channels)`）。
  - 将桌面端 `!cgo` H.264 占位实现替换为基于 `kyokai_core` 的零 cgo NV12 解码工作线程（`core_decoder.go`），在 Windows（Media Foundation）、macOS（VideoToolbox）和 Linux（FFmpeg/VA-API）上解锁硬件 `AVC420` / `AVC444` / `AVC444v2`（Android 保持 `AMediaCodec`）。
  - 修复 CredSSP 版本协商（`min(6, serverVersion)`），放宽 Linux FreeRDP / GNOME Remote Desktop / Samba 的 NTLMv2 `TargetInfo` 校验，加入 TOFU 证书校验 `VerifyCertificate(fp, authenticated)`（NLA 认证通过后自动更新轮换的自签证书，仅 TLS 时严格提示变更），使 `rdp.Probe` 兼容隧道连接，并启用 `KeepAlive`、音频及 `DisableAVC` 回退。
- **Apple 屏幕共享与 VNC 引擎升级（`internal/rfb`、`internal/rfb/media`）**：
  - 同步 `open-screen-sharing`（`5137abb`）：支持 Apple 高性能屏幕共享（`RFB 003.889`、基于 `kyokai_core` 的 SRTP/SRTCP HEVC 与 H.264 多分带 `BandDecoder`、虚拟 Retina/HiDPI 显示器、休眠唤醒与分辨率切换防冻结、对端接管断连处理，以及高性能模式不可用时自动无缝回退至 `Apple MVS` / 标准 VNC）。
  - 新增 `RSA-AES`（`5`/`6`/`129`/`130`，含面向 `wayvnc`/`neatvnc` 的 4096 字节 EAX 分块）、`VeNCrypt 0.2`（`X509None`/`X509VNC`/`X509Plain`、TOFU 主机密钥固定与隧道 `DialConn` 回退重连）、`Tight` / `Tight-JPEG`（`EncodingTight = 7`）及客户端主动发起的 `SetDesktopSize`（`251`，`ExtendedDesktopSize = -308`）。
- **Rust 核心 ABI v9 与 VNC 环回 UDP 隧道（`core/kyokai-core`、`internal/core`、`internal/localapi`）**：
  - 将 `kyokai_abi_version` 从 `8` 升至 `9`：新增 `Want::Nv12`（`3`）、`Want::Bgra`（`4`）、`kyokai_decoder_available` 与 Media Foundation 动态 `MF_MT_MINIMUM_DISPLAY_APERTURE`。
  - 在 `use-vnc` 隧道内新增受限加密环回 UDP 数据报复用（`TAG_UDP = 0x07`、`PACKET_TUNNEL_UDP = 18`、特性 `"tunnel-udp"`，严格限定 `127.0.0.1`、端口 `>= 1024`、最多 2 路），确保 Apple 高性能屏幕共享绝不绕过 Kyokai 会话隧道。
- **统一引擎、界面集成与无感迁移（`internal/remotedesk`、`internal/gui`）**：
  - 新增 `internal/remotedesk` 统一封装 RDP、Apple 屏幕共享与 VNC，支持远端光标合成、48 kHz PCM 音频重采样播放（`liveSound` + 静音开关）、防抖动态分辨率、硬件编解码开关、Apple 多显示器切换及连接统计叠加层（Debug HUD）。
  - 实现原子化、幂等且可回滚的 `gui.json` 迁移机制（`SchemaVersion = 2`、`gui.json.v0.8.bak`、损坏文件保留与自动恢复）并补充 `v0.8.x` → `v0.9.0` 回归测试。
- **上游与依赖**：MyGo `v1.0.0-beta.7` → `v1.0.0-beta.8`，`open-screen-sharing` `ce6408d` → `5137abb`；已检查、未变化：EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.4（`244a2dc`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-09 检查）。

## 0.8.6（2026-12-08）

紧急修复版本，替代已撤回的 `0.8.5`：恢复 MyGo 1.0 下桌面端控制端视频画面渲染，并加固测试与 CI。

- **控制端黑屏修复（`internal/gui/viewer.go`、`internal/gui/multidisplay.go`）**：将单屏自适应模式与多屏模式中挂在 `ui.Image(bm)` 上的缩放系数测量回调由 `.Draw(...)` 改为 `.DrawOver(...)`。MyGo `v1.0.0-beta.7` 的 `ui.Image` 通过内部 `Element.Draw` 回调绘制位图，调用 `.Draw(...)` 会将其覆盖导致桌面查看器全黑。新增像素级渲染回归测试（`TestViewerVideoPixelsRender`），覆盖桌面单屏自适应 + `Bitmap.Update` 帧更新、原始尺寸、多屏、分屏 `viewerWindow`、NV12 `UpdateYUV`、RDP/VNC `screenClient` 与移动端查看器。
- **测试与 CI 稳定性修复（`internal/gui`、`core/kyokai-core`、`.github/workflows`）**：在启动 goroutine 前捕获 `clipboardRead` / `clipboardWrite` 消除 `TestScreenClientSetFrontResyncsChangedClipboard` 在 `-race` 下的清理竞态；移除 `clipboard::tests::share_writes_promptly_retries_and_skips_files_when_disallowed` 中易受负载抖动影响的 `250 ms` 墙钟断言；修复 Android APK 重试循环的退出码捕获并将退避调整为 `30s` / `60s`。
- **Android**：`versionCode = 806`。
- **上游与依赖**：已检查、未变化：MyGo v1.0.0-beta.7、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.4（`244a2dc`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-08 检查）。

## 0.8.5（2026-12-08，已撤回）

MyGo 1.0 保留式界面引擎迁移、全平台剪贴板共享修复与依赖更新。

- **MyGo 1.0 迁移（`internal/gui`、`cmd/kyokai`、`tools/icon`）**：将桌面端与 Android 移动端全部视图迁移至
  MyGo `v1.0.0-beta.7` 的保留式、细粒度信号架构（`*ui.Signal[T]`、`ui.Dynamic` / `ui.DynamicOn` /
  `ui.Show`、`ui.Watch`、`style.Palette`、`c.SetThemes` / `ui.Themed`、`bindRemoteInput`），消除了每帧
  整窗重建，并通过 `go tool mygo vet .` 零告警检查。
- **跨平台剪贴板共享修复（`core/kyokai-core`、`cmd/kyokai-svc`、`internal/gui`）**：
  - **Linux**：在 GNOME Wayland 的 `RemoteDesktop` 会话中接入 XDG 桌面门户剪贴板协议
    （`wayland.rs` 中的 `org.freedesktop.portal.Clipboard`）；修复 X11 `INCR` 传输（64 KiB 分块、服务端时间戳、
    代际防竞态、按请求者隔离并保留并行传输的 `PROPERTY_CHANGE`）；未授予 `files` 权限时跳过文件列表格式避免遮蔽图片与文本。
  - **macOS**：读取剪贴板时通过 `NSBitmapImageRep` 将 TIFF/JPEG/HEIC 转为 PNG，写入时在 `autoreleasepool` 中同时写入
    `public.png` 与 `public.tiff`。
  - **Windows**：为 `OpenClipboard` 增加锁冲突重试；修复 `CF_DIBV5` 在堆对齐分配下的 12 字节位掩码偏移错位；在特权助手模式下支持接收来自控制端的剪贴板图片，且特权进程本身从不解码远程媒体（通过 `WTSQueryUserToken` / `TokenLinkedToken` 以当前控制台已登录用户的非提权受限令牌启动受保护的 `kyokai-svc clip-image` 子进程完成解码与写入）。
  - **通用与界面**：剪贴板轮询缩短至 200 毫秒并在收到对端数据时立即唤醒写入，增加读写冲突重试与大图 PNG 重压缩及等比缩放（本机最大 32 MiB / 6400 万像素 → ≤ 3 MiB / 3840×2160）；修复独立查看窗口打开/显示以及分屏点击未立即切换前台剪贴板归属的问题；`v.out` 短暂满载时 `sendClipUse` 不再静默丢弃更新；重新聚焦 RDP/VNC 小窗时重新读取并同步变更后的本机文本；桌面端与移动端剪贴板历史“复制”不再标记为 Kyokai 机密，便于粘贴至其他被控端。
- **Android**：`versionCode = 805`。
- **上游与依赖**：MyGo `v0.11.1` → `v1.0.0-beta.7`，RustDesk `1.5.3` → `1.5.4`（`244a2dc`；在 `input.rs`
  中补充 `VK_RWIN`），`golang.org/x/crypto` `v0.59.0` → `v0.60.0`，`golang.org/x/net` `v0.62.0` → `v0.63.0`，
  Rust Cargo 依赖在语义化版本范围内更新（并启用 `ashpd` 的 `clipboard` 特性）；已检查、未变化：EasyTier v2.7.1
  （`0d9c52b`）、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5、Pi 1.8.0（2026-12-08 检查）。

## 0.8.4（2026-12-05）

后量子密码与多显示器查看。

- 混合后量子会话（`core/kyokai-core/src/pq.rs`、`session.rs`）：X25519 + ML-KEM-1024（FIPS 203、CNSA 2.0），
  不增加往返，特性 `pq-kem`；每个明文由内层 ChaCha20-Poly1305 与 Noise 共同加密；经典对方仍可连接
  （[protocol.md](protocol.md)，“后量子加密”）。
- 混合身份：Ed25519 旁新增 ML-DSA-65（FIPS 204）设备密钥（设备 ID 不变，随备份保存），特性 `pq-identity`，
  带固定且不可降级；ML-DSA-65 登录密钥（`kyokai-mldsa65`）；内置发布密钥后助手程序包也以 ML-DSA-65 签名（`bundle.pqsig`）。
- Rust 核心（`rustls`）的 TLS 1.3 优先提供 `X25519MLKEM768`；Go 与 Bun 已默认协商它。
- 安全：后量子指纹与 **强制使用后量子加密**（`require_pq`、`ctl access -require-pq`）；查看器把经典会话标为 **传统加密**。
- 多显示器（特性 `multi-display`）：桌面端拖动可跨越同一被控端的小窗与查看窗口；桌面端与 Android 的一个小窗可显示多个显示器
  （**全部显示器**、**选择与排布显示器…**：默认跟随被控端排布、可选子集、预设与可吸附的拖动编辑器），每个显示器一路以 `0x06`
  标记的流，本地 API 包 17。
- Android `versionCode = 804`。
- 上游：MyGo v0.10.0 → v0.11.1，Pi 1.7.0 → 1.8.0，snow 0.10.3，curve25519-dalek 5.1.0；已检查、未变化：EasyTier v2.7.1
  （`0d9c52b`）、RustDesk 1.5.3、Rust 1.100.1、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5（2026-12-05 检查）。

## 0.8.3（2026-11-28）

Android 后台省电模式与从最近任务界面彻底退出。

- Android 默认后台省电行为（`internal/gui`、`internal/androidhost`）：`KeepBackgroundSessions`
  （`gui.json` 中的 `keep_background_sessions`）默认为 `false`；应用切到后台时（经 `Power.OnSuspend`
  触发 `mobileEnterBackground`）自动释放屏幕唤醒锁、停止主机状态查看租约，并断开全部活动控制端会话（桌面、
  NanoKVM、RDP、VNC、SSH、AI 链接），同时不再启动 `SessionService` 前台保活服务与唤醒锁。
- “设置 › 本机”新增可选开关**后台保持连接**，开启后可在后台通过 `SessionService` 前台通知保持会话连接。
- 在系统最近任务界面关闭时彻底退出（`TaskGuardService`、`SessionService.onTaskRemoved`、`WatchTaskRemoved`、
  `mobileOnTaskRemoved`）：从应用管理界面划掉 Kyokai 后，立即停止 `SessionService`、断开全部会话、关闭进程内引擎与
  内嵌 EasyTier 网络并退出进程，不再占用流量、电量或驻留任何后台进程。
- Android `versionCode = 803`。
- 上游：Rust `1.100.0` → `1.100.1`，Pi `1.6.0` → `1.7.0`；已检查、未变化：MyGo v0.10.0、EasyTier v2.7.1
  （`0d9c52b`）、RustDesk 1.5.3、vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.5（2026-11-28 检查）。

## 0.8.2（2026-11-27）

- 为日志文件添加大小上限（`internal/engine`）：`engine.log`、`agent.log`、`gui-crash.log` 与 `helper.log`
  现在原地限制上限为 10 MiB（在打开、`Logger` 写入及每 30 秒检查时原地裁剪最旧行，同时保持 stderr 重定向不断开）。
- Android `versionCode = 802`。
- 已检查上游，未变化：MyGo v0.10.0、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.3、vcpkg 2026.10.16、smoltcp 0.14.0（2026-11-27 检查）。

## 0.8.1（2026-11-23）

Android 控制端界面重构、键盘质感优化与折叠屏笔记本底座。

- Material Design 3 外壳与导航（`internal/gui`、`internal/androidhost`）：支持 Android 12+ Material You
  动态取色（`DynamicPalette()`）与 Kyokai 青玉绿（`#04342C`）默认回退色阶、通过 WCAG AA 对比度检查的浅色/深色表面层级、
  带动画指示器的胶囊底部 `NavigationBar`、宽屏选择“底部”时的居中悬浮胶囊底栏，并修复“导航位置”无法选中“底部”的问题。
- 移动端主机状态遥测与查看器控制：设备列表卡片新增 4 项紧凑指标进度条（`compactFigures`），设备详情页升级为带 `dotHistory`
  点阵图的完整 Pulse 状态面板（优先保活 `selectedDev` 订阅）；修复悬浮工具栏收起后点击展不开、拖拽被鼠标覆盖的问题（`TouchBridge`
  `WatchTouch`/`SetTouchBounds` 窗口坐标系排除矩形与持久化 `barOffset`）。
- 自动展开键盘与电脑键盘质感优化：新增 `AutoKeyboard`（`auto_keyboard`，默认开启），在 Kyokai/NanoKVM、RDP 与 VNC
  竖屏空白充足时自动展开虚拟键盘、横屏时自动收起；优化 M3 键帽明暗对比与层级阴影、矢量 SVG 图标、Shift 副字符提示、按下即触发的触觉反馈与高亮、
  手机端放大预览气泡、方向/空格/退格长按连发、Win 键单按触发，以及 Android 全面屏底部手势留白底栏（空格/Enter 下方至少 `54 dp`）。
- 折叠屏笔记本模式（`versionCode = 801`）：横向半折姿态（`PostureWatcher` 与 `ActivityLifecycleCallbacks`）在
  Kyokai/NanoKVM、RDP 与 VNC 下均将远程画面置于 `hingeTop` 上方，并在 `hingeBottom` 下方渲染上方完整 5 行横排 ANSI 键盘、
  下方宽幅居中掌托触控板的专用笔记本底座。
- 已检查上游，未变化：MyGo v0.10.0、EasyTier v2.7.1（`0d9c52b`）、RustDesk 1.5.3、vcpkg 2026.10.16、smoltcp 0.14.0、
  Rust 1.100.0、Bun 1.4.5、Pi 1.6.0（2026-11-23 检查）。

## 0.8.0（2026-11-22）

Android 控制端合入 Kyokai。

- Android 控制端（`com.yuanzhe.kyokai`，Android 8.0+ / `minSdk = 26`，16 KB 页大小对齐，仅作控制端）：将 `Kyokai-Mobile`
  （`0.1.3`）完整合入主仓库的 MyGo 代码库，并移除 `cmd/kyokai-clients`。`internal/engine` 在同一进程内以
  `host.serve = "none"` 运行，按 SONAME 加载 `libkyokai_core.so`，并保留 `${filesDir}/kyokai` 与 Android Keystore
  `"kyokai-master"` 主密钥（`noBackupFilesDir/master.key`），支持就地覆盖升级（`versionCode = 800`）。
- 自适应手机、平板与折叠屏界面（`internal/gui`）：紧凑屏幕使用底部导航栏，宽屏（`≥ 600 dp`）使用侧边栏与双栏主从视图；通过 NDK
  `AMediaCodec` + `AImageReader`（`NV12`）解码 H.264/HEVC 并经 `ui.Bitmap.UpdateYUV` 渲染，同时支持 NanoKVM
  `mjpeg`、`raw-rgba` 与 48 kHz Opus 声音；带速度加速与惯性滚动的多指触控板；手机、全尺寸与分体式电脑屏幕键盘（`Shift` 与
  macOS `Option` 层、Set-1 扫描码、RDP 扫描码与 VNC keysym）；折叠屏半折笔记本姿态；会话前台保活服务（`SessionService`）；
  双向文本、图片与文件剪贴板（支持保存与分享）；被控端 AI 任务面板与历史记录；以及内置 SSH、SFTP/SCP、远程桌面与 VNC。
- 上游：MyGo v0.9.1 → v0.10.0、Bun 1.4.4 → 1.4.5、Pi 1.5.2 → 1.6.0；已检查、未变化：EasyTier v2.7.1
  （`0d9c52b`）、RustDesk 1.5.3、vcpkg 2026.10.16、smoltcp 0.14.0、Rust 1.100.0（2026-11-22 检查）。

## 0.7.4（2026-11-16）

Linux 剪贴板与跨系统剪贴板图片。

- Linux 剪贴板（X11 以及经 Xwayland 的 GNOME Wayland）：写入剪贴板的文本同时提供 `text/plain;charset=utf-8`、`text/plain` 与 `UTF8_STRING`（`arboard` 在 `TARGETS` 中声明了它们却拒绝读取，导致 Chromium、Electron 与 GNOME Wayland 应用无法粘贴）；文件除 `text/uri-list` 外还提供 `x-special/gnome-copied-files`；较大的图片在 X11 上双向支持 `INCR` 分块传输；剪贴板窗口在会话结束时保留；非 Go 线程上的 `SIGPIPE` 不再使引擎退出。
- 跨系统的剪贴板图片：剪贴板上同时有图片和 URL、标题或 HTML 等后备文本时优先发送图片；Windows 在 `image` 0.25.10 偏移 124 字节文件头的像素起点时仍能读取 `CF_DIBV5` 与 `CF_DIB` 位图，并把 GDI 全零的透明通道转为不透明；macOS 除 `public.tiff` 外也读取 `public.png`，并在轮询前先看 `NSPasteboard` 的 `changeCount`；RGB、调色板与 16 位 PNG 均展开为 8 位 RGBA。
- Linux 设备报告其操作系统、主机名与硬件型号（`about.os` 为 `"linux"`），Mac 与 Linux 之间像 Mac 与 Windows 之间一样默认开启**互换 Ctrl 与 Cmd**。
- 上游：Go 1.27.3 → 1.27.4、MyGo v0.7.4 → v0.9.1、EasyTier v2.7.0 → v2.7.1（`0d9c52b`）、RustDesk 1.5.1 → 1.5.3（所复用的代码未变）、Rust 1.99.1 → 1.100.0、Pi 1.5.0 → 1.5.2；已检查、未变化：vcpkg 2026.10.16、smoltcp 0.14.0、Bun 1.4.4。

## 0.7.3（2026-11-06）

Linux 上的映射与翻译。

- Linux 控制端像 Windows 与 macOS 一样抓取键盘：映射模式按位置发送每个按键（Super、Alt+Tab、单独按下的修饰键与所有快捷键都送往对方电脑，由对方的输入法输入中文或日文），翻译模式用这台电脑的键盘布局输入，其他按键按位置发送。抓取是 GTK 对查看窗口的座席抓取：X11 上是键盘抓取，Wayland 上是键盘快捷键抑制器，GNOME 会请你允许一次。此前 Linux 的查看窗口只有传统模式。
- 已检查上游，未变：MyGo v0.7.4、EasyTier v2.7.0、RustDesk 1.5.1、vcpkg 2026.10.16、smoltcp 0.14.0、Rust 1.99.1、Bun 1.4.4、Pi 1.5.0。

## 0.7.2（2026-11-03）

分组中的小窗交换位置。

- 修复：把分组中的小窗放到旁边那个小窗的边缘时，Kyokai 会关闭。现在放下的操作在这一帧绘制完后才生效。
- 正在显示的分组中的小窗，放到同一分组的另一个小窗上时只与它交换位置（一个区域，“交换位置”）；五个区域（左侧、右侧、上方、下方、原位）只用于来自侧边栏其他条目或独立窗口的小窗，在四个小窗的分组上只显示中间区域。
- 已检查上游，未变：MyGo v0.7.4、EasyTier v2.7.0、RustDesk 1.5.1、vcpkg 2026.10.16、smoltcp 0.14.0、Rust 1.99.1、Bun 1.4.4、Pi 1.5.0。
## 0.7.1（2026-11-03）

每个显示器一个小窗。

- 有多个显示器的被控端可以把每个显示器显示在单独的桌面小窗中：“显示器”菜单可在新小窗中打开另一个显示器（单独的会话），同一设备的两个小窗不会显示同一个显示器。
- 已检查上游，未变：MyGo v0.7.4、EasyTier v2.7.0、RustDesk 1.5.1、vcpkg 2026.10.16、smoltcp 0.14.0、Rust 1.99.1、Bun 1.4.4、Pi 1.5.0。

## 0.7.0（2026-11-02）

AI 更新：以 Pi 作为代理循环、AI 会话、自动批准、范围，以及命令行。

- AI 任务在基于 Pi 的代理进程中运行（`kyokai-agent`，用 Bun 构建，按目标平台发布并签名）；动作模式、执行器、策略、租约、批准与接管仍归 Kyokai。
  Kyokai 的三种服务商保留各自原生的协议与只追加的缓存前缀：Claude 的一小时缓存与服务端清理、OpenAI 的 `computer` 工具、
  分批移除截图的 `openai-chat`。每个任务统计其令牌用量。
- AI 会话：对话在回复与重启之间保留（无日志时只在内存中），可重命名、分叉、克隆、压缩（手动，以及对话变长后在回复前自动压缩）、
  导出为 Markdown，每个任务可选择模型与思考程度。对声明了 `ai-sessions` 的被控端，控制端在 `run-ai-task` 下也能使用这些功能。
- 自动批准模式：每个动作按系统对其目标的描述分类；0 类直接执行，有风险的类别会询问（系统快捷键、设置、终端、进程控制、电源与注销、
  删除、发送、付款、同意、密码库、安装、远程桌面），模型被拒绝三次后退回为每个动作都询问。
- AI 范围：被控端用户按会话授予应用或窗口以及文件夹。AI 看到的授权窗口以外的部分会变暗，在那里的动作会被拒绝；文件夹在文件对话框与
  资源管理器中检查，但不强制。
- 在被控端用户旁边工作（Windows，尽力而为）：AI 只截取授权窗口本身，通过 UI 自动化模式在其中工作，而用户使用另一个窗口；做不到时
  它会说明，并退回为轮流操作。
- 每张截图旁的元素列表（Windows 上为 UI 自动化，macOS 上为 AX，Linux 上为 AT-SPI），列出的元素很少时加上系统的 OCR。`openai-chat`
  模型的坐标模式（Qwen 3.5 及以后使用 0–1000 网格）。
- 小窗中的 AI：被控端用户把远程桌面、VNC 或本机的 NanoKVM 小窗借给 AI。NanoKVM 的键入跟随有线连接电脑的键盘布局（美式、英式、德语、法语）。
- 应用 `bin` 中的 `kyokai` 命令行：状态、设备与路径、会话与连接请求、截图、AI 任务与会话、本地端口上的隧道（OpenSSH 的 `sftp` 与
  `scp` 经由它们）、`--json` 与退出码。
- Kyokai 自己的任务集（`tools/taskset`）在固定的 Windows 与 macOS 任务上衡量模型。
- 查看窗口对齐 RustDesk：10 % 至 2000 % 的自定义画质、5 至 60 的帧率上限、“硬件编解码”开关（关闭时只用软件编解码器）与“会话结束时锁定”
  （Windows 被控端）。
- 滚轮重新一格滚一格：查看窗口把界面工具包的 DIP 当作格数发送（一格约为 99），远程桌面与 VNC 小窗还会再乘一次。
- 修复：在 macOS 与 Linux 上，Go 宿主进程不再因子进程退出而中止（tokio 的 SIGCHLD 处理器加上 SA_ONSTACK）；Windows 与 Linux 上每个
  小窗的圆角一致；Windows 控制端的右 Shift 按右 Shift 发送。
- 上游：RustDesk 1.5.0 → 1.5.1（已审阅引入的代码；移除两个上游测试），Pi 1.4.0 → 1.5.0；新增：Bun 1.4.4；已检查、未变化：MyGo v0.7.4、
  EasyTier v2.7.0、vcpkg 2026.10.16、smoltcp 0.14.0、Rust 1.99.1。

## 0.6.15（2026-11-01）

画面更清晰稳定，线路及时切换，圆角协调。

- 画面：只在查看端请求时才发关键帧（以前每个编码器每 4 秒强制一个，造成模糊与卡顿）；编码器按会话自己的码率启动，
  不再先用 4 Mbit/s、一秒后又降下来；开启 RustDesk 的自适应码率，并给硬件 H.264 与 HEVC 加上它的额外码率；
  libvpx、libaom 与 VideoToolbox 使用采集的真实时间；Media Foundation 使用 DisplayRemoting 场景、High 档次与量化上限；
  画面静止时硬件编码器的最后一帧也会输出。
- 控制端可以选择分辨率：自动、原生、4K、1440p、1080p、720p（自动：两端都用硬件时按原生最高 4K，否则与以前一样为 1080p）。
- 往返时间较长时，允许在确认之前多发几帧（按线路最低往返时间，3 到 12 帧）：以前 230 ms 的线路被限制在 13 fps。
- 恢复只针对真正的问题：查看端请求关键帧不再导致视频重启，重新打开视频不再卡住会话，换成其他编码的视频流
  在平稳一分钟后会再试回第一种编码。
- 查看端跟得上：从不丢弃关键帧，落后的帧只解码不转换，多个小窗同时解码，直接转换到画面缓冲区
  （ARM 上用 NEON，并合并半尺寸缩小），解码跟不上时请被控端少发帧。FFI ABI 8。
- EasyTier 的 TCP 加上 CUBIC 拥塞控制与 200 ms 的重传下限（内置的 smoltcp 0.14.0），以前丢失一个分段至少要等一秒。
- 视频传输期间，引擎不再被 Windows 的电源节流或 macOS 的 App Nap 降速。
- 线路：无响应的线路约 3 秒内放弃并立即重拨；两端都断开它的 EasyTier 直连，让中继接管
  （切断后 3.1 秒就能建立新连接，以前要 14.5 秒）；健康的会话会切到明显更好的路线；有 `move` 时，被控端
  让控制端的 AI 任务继续运行，SSH、远程桌面与 VNC 隧道在新连接上继续，数据不丢失也不重复。
- 默认设置下处于同一局域网时，查看窗口提供一键直接连接。
- Windows 与 Linux：小窗碰到窗口角的那个角为 4 点，落在系统自己的圆角之内。
- 上游：MyGo v0.7.3 → v0.7.4；已检查、未变：EasyTier v2.7.0（`8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.10.16、
  Rust 1.99.1；内置 smoltcp 0.14.0。

## 0.6.14（2026-10-31）

AI 更新之前的一次安全与性能检查。

- 安全修复：
  - 严重：通过 SSH 传输文件时可能写到所选文件夹之外（服务器给出的含反斜杠的名称在 Windows 上被读成文件夹），SCP 的名称 `..`
    会让“替换”删除主文件夹。服务器给出的名称必须是这里的普通名称；文件从不替换文件夹；下载的文件带有系统对外来文件的标记。
  - 在密码质询之后离开登录现在计为一次登录失败，速率限制因此有效；登录表的大小有上限。
  - macOS 与 Linux 的助手（root）不再读写剪贴板文件；用户的接收文件夹是私有的；列出后被替换的文件不会被读取；磁盘上只保留最新一批。
  - Windows 助手只安装到属于自己的文件夹（把用户抢先创建的移到一边），否则拒绝启动；界面与 `ctl` 只与以 SYSTEM 或 root 运行的助手通信；
    更新只读取记录的应用文件夹，macOS 上的复制件去掉调用方的权限。
  - 导出、导入、重置、清除、`helper.remove` 与 `shutdown` 只对所有者开放；受保护模式覆盖隧道与查看器的数据流；本地 API 的连接与数据流有上限。
  - 暂停前请求的模型回复在恢复后绝不执行；更改来源地址会删除其密钥，密钥只经 HTTPS 发送。
  - Kyokai 自己复制的内容（临时密码）在任何系统上都不会提供给控制端（`clipboard.mine`）。
  - 被控端的“断开连接”会使恢复令牌作废；令牌自断开起有效 60 秒。首次连接时输入的密码现在也证明被控端的身份；被控端密钥改变时会尝试其他路径。
    控制端只保留自己请求的权限；紧急消息有上限；对端的文字从不进入日志。
  - SSH 终端：程序不能写入剪贴板；Command 或 Control+点击只打开网页与邮件链接；“在终端中打开”拒绝外壳可能误读的名称。
  - 使用用户名和密码的远程桌面要求网络级身份验证；VNC 的“用户名和密码”只用 Apple 的 SRP；格式错误的 VNC 数据只结束其小窗；桌面尺寸有上限。
- 性能：
  - 引擎的核心调用可并发进行，视频、输入与隧道从不等待核心的锁；各网络的视图在后台刷新；耗时的工作（导出、密钥签名、PNG、Argon2、
    Wayland 门户、写入存储）不再占用会话线程。
  - 适应窗口后不超过一半尺寸的视频在解码 goroutine 上缩小，而不是在主线程上；隐藏的标签页不再每帧重绘；偏好设置由一个后台写入器保存；
    生成密钥、长列表与 RDP/VNC 画面不再让窗口卡顿。
  - Linux X11 被控端在单独的线程上注入输入（打字不再拖住会话）；采集等待空位而不再轮询；状态约 100 毫秒内到达界面。
- 修复：终端字体输入框无法输入带空格的字体名。
- CI 把每个 action 固定到提交，运行 govulncheck，并在竞态检测器下运行 Go 测试；`golang.org/x/net` v0.62.0。
- 已检查上游，未变（MyGo v0.7.3、EasyTier v2.7.0、RustDesk 1.5.0、Rust 1.99.1）。

## 0.6.13（2026-10-31）

- SSH 小窗可以复制文件：经小窗自己的连接通过 SFTP 使用的文件面板——浏览、上传（也可拖放到文件夹上）、下载、新建文件夹、重命名、删除——
  传输一次一个进行，名称已被占用时可替换、保留两者或跳过；服务器没有 SFTP 时用 SCP 按路径复制。不新增权限：由 `use-ssh` 与账户自身的权限决定。
  新增 `pkg/sftp` v1.13.12。
- 终端外观：浅色与深色模式可用 Kyokai 的颜色或 Ghostty 的任一主题，以及字体、字号、光标与闪烁，在“设置 › 通用”中设置，并可在面板的“设置”选项卡中
  按设备设置，附预览；文字保持 4.5:1 的对比度。
- SSH 外壳请求界面语言的 `LANG` 与 `COLORTERM=truecolor`；程序的标题显示在小窗标题栏；⌘F 或 Ctrl+Shift+F 查找文字；程序的通知以 Kyokai 的提示显示。
- 已检查上游版本，未变化（MyGo v0.7.3、EasyTier v2.7.0、RustDesk 1.5.0、Rust 1.99.1）。

## 0.6.12（2026-10-31）

- 修复：“在我的网络中显示”开关打开后立即弹回关闭——核心已保存该设置，但引擎提供给界面的状态中遗漏了它。
- 已检查上游版本，未变化。

## 0.6.11（2026-10-31）

- 独立窗口中的小窗铺满整个窗口，四周不再有边距和边框；主窗口开着时，其标题栏的 × 换成“收回主窗口”；主窗口中小窗的
  标题栏新增“在独立窗口中打开”。
- 双击侧边栏按钮可将侧边栏完全收起，按钮随之移到左上角小窗的标题栏上；单击即恢复到收起前的样子。
- 桌面的工具栏在小窗标题栏放得下、且两侧仍留有拖动窗口的空间时，位于标题栏正中，否则浮在画面上方；延迟数字保留三位数的宽度，
  工具栏不再随延迟变化而抖动。
- 在我的网络中显示（安全，默认关闭）：别名写入 `host_hello`，控制端在从未连接过的网络设备的设备 ID 旁显示它。
- 已检查上游，未变：MyGo v0.7.3、EasyTier v2.7.0（`8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.10.16、
  Rust 1.99.1。

## 0.6.10（2026-10-30）

- Linux 被控端在 GPU 驱动支持时经 VA-API 发送 H.264 与 HEVC，HEVC 优先，NanoKVM USB 也一样；Linux
  查看窗口经系统的 FFmpeg 解码 H.264 与 HEVC（Debian 包现在依赖 libva 与 libavcodec）。HEVC 编码器像
  FFmpeg 的 `hevc_vaapi` 一样，在 libva 上自己写参数集和切片头。
- 已检查上游，未变：MyGo v0.7.3、EasyTier v2.7.0（`8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.10.16、
  Rust 1.99.1。新增：`cros-codecs` 0.0.6、`cros-libva` 0.0.12。

## 0.6.9（2026-10-30）

- 提供 NanoKVM USB 即让正确的密码或登录密钥无需询问即可进入；设备卡片的 ⋯ 菜单列出其状态表明提供的服务，包括 NanoKVM USB；NanoKVM 小窗提供“交换 Ctrl 与 Cmd”。
- 上游已检查，未变化：MyGo v0.7.3、EasyTier v2.7.0（`8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.10.16、Rust 1.99.1。

## 0.6.8（2026-10-30）

- NanoKVM USB：被控端可提供经 Sipeed 的 NanoKVM USB 与它有线连接的电脑，在“访问”中选择（它的采集卡与串口，建议找到的那一对，
  打开之前关闭）；控制端以单独的小窗在该设备的桌面旁打开它（“打开为”、设备卡片与 ⋯ 菜单），需要权限 `use-nanokvm`（功能 `nanokvm`、
  问候消息的 `nanokvm`；同一时间一个会话，未提供时为 `service-down`）。采集卡的 MJPEG 像屏幕一样编码，或以编码“原始”（`mjpeg`，
  Linux 与 Windows 被控端）原样发送；按键、文字与指针经串口以 USB 报告发送，锁定键跟随控制端。采集经 V4L2、Media Foundation 与
  AVFoundation；“操作”中有 Ctrl+Alt+Del 与“唤醒”。
- 被控端用户自己也能打开它的 NanoKVM USB——主页“本机”、“访问”、+ 选择器与搜索——在本引擎中打开，不经网络会话，“自动”即原始；
  从控制端接管会结束对方的会话，本机打开期间控制端得到 busy。
- “操作”中的“强制粘贴”，用于桌面、NanoKVM USB、远程桌面与 VNC：把本机剪贴板中的文本像按键一样在另一端键入。
- macOS：为采集卡加入摄像头权限声明与使用说明。
- 上游已检查，未变化：MyGo v0.7.3、EasyTier v2.7.0（`8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.10.16、Rust 1.99.1；zune-jpeg 0.5.15
  （原已在依赖树中）现为直接依赖。

## 0.6.7（2026-10-29）

- Linux（x64、ARM64）成为第三个平台，作为被控端与控制端，支持所有运行方式。Rust 核心、引擎与本地 API 可在 Linux 上构建并通过测试。存储的主密钥保存在 Secret Service（GNOME Keyring、KWallet）中；本地 API 通过 `SO_PEERCRED` 与 `SO_PEERGROUPS` 识别调用方，其套接字位于 `$XDG_RUNTIME_DIR` 下；编解码库以 vcpkg 的 `x64-linux` 与 `arm64-linux` triplet 构建；系统采样来自 procfs。
- X11 上的 Linux：经 MIT-SHM 采集并把 Kyokai 窗口涂黑，经 XTest 输入且永不到达这些窗口（文字经空闲键码），指针，经 XInput 2 的本地输入监视及 Ctrl+Alt+Shift+Esc，DPMS，以及在同一桌面上的 AI 任务。
- Wayland 上的 Linux：经 ScreenCast 门户与 PipeWire 采集屏幕，经 RemoteDesktop 门户输入，整个引擎一个门户会话并保留其恢复令牌，被控端用户自己的输入来自输入设备（Kyokai Helper 或 `input` 组；没有时不启动 AI 任务），以及 `kyokai.shown`（本地 API 2，新增）：Kyokai 的某个窗口显示在 Wayland 上时，画面保持不动，输入等待。
- Linux 上经 PipeWire 的声音（默认输出播放的内容或某个输入），有人连接期间经 logind 与桌面的抑制器保持唤醒，以及 AI 任务在 logind 的 PrepareForSleep 时暂停。
- Linux 上的界面：自己的窗口按钮（GTK 的会盖住小窗的控件），导览中的 Linux 电脑（Tux，取自 Simple Icons）与四种语言的 Linux 措辞，Linux 设备显示 Tux，以及 Wayland 上本机受控时最小化 Kyokai 的窗口。
- Linux 的助手：通过一次 polkit 提示安装的 systemd 服务实现“跟随 Kyokai”与“后台服务”，会话代理为 systemd 用户服务，存储的密钥由 `systemd-creds` 封存；已在一台 Debian 电脑上安装运行。
- Linux 安装包：x64 与 ARM64 的 Debian 包、带 `install.sh` 的归档与 AppImage，由 CI 与发布工作流在 Ubuntu 24.04 运行器上构建。
- Linux 的剪贴板经 X11，或 Wayland 的 data-control 协议（KDE、wlroots）；“设置 › 网络 › 运行于”中可选官方 EasyTier 核心的 Linux 发布。
- Linux 上尚未完成：键盘独占（查看窗口使用 Legacy 模式）、GNOME 与 KDE 上的 Wayland 输入（已实现，未运行）、界面中经助手的运行方式切换。
- Secret Service 最多等一分钟：无人回答的密钥环提示不再阻挡引擎启动（存储视为已拒绝，与关闭提示相同）。
- 会话结束后立即重新启动的被控端（旧连接在端口 47310 上处于 TIME-WAIT）在 Linux 与 macOS 上约一分钟内不监听任何地址：现在监听器在这些系统上复用地址。
- 在其系统上无法采集的被控端（`cannot-capture`）按文档所述一直显示占位画面，不再立即重新打开视频并计入恢复步骤。
- 同时对已知被控端或受信任设备做两处修改（会话记录其线路的情况时，用户正好添加了一条线路）可能丢失其中一处：现在每次修改会等待另一次完成。
- 上游：MyGo v0.7.3，无需界面迁移（其唯一的不兼容变更是网页的双指缩放，Kyokai 不显示网页，不受影响）。已检查，未变：EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1（检查于 2026-10-29）。ABI 7 与协议 10 不变；本地 API 2 新增 `kyokai.shown`。

## 0.6.6（2026-10-28）

- 设置 › 网络 › 运行于：除了内置的 Kyokai 网络，网络还可以运行在官方 EasyTier 核心（2.6.4、2.7.0）上，选中时从 EasyTier 的
  GitHub 发布下载，并用该发布的 SHA-256 摘要校验。每个网络运行一个不带 TUN 的 `easytier-core`：Kyokai 经它的 SOCKS5 入口拨号，
  并通过核心在端口 47310 上的回环交接被连到；对端信息来自 `easytier-cli`。使用 EasyTier 时每个网络多出 EasyTier 选项这一 TOML
  字段（拒绝 Kyokai 自己的键）；切回 Kyokai 网络时，只有网络设置了选项才会警告并列出它们，然后移除。密钥仍在凭据存储中，只在核心
  启动期间写入仅所有者可读的运行文件。不提供 easytier-mini：没有 TUN 时它无法承载会话。新增 `ctl cores`、`core-install` 与
  `network-backend`；本地 API 请求 `network.backend`、`cores.list` 与 `cores.install`（本地 API 2，只有新增）。
- Kyokai 窗口平铺到屏幕左半边时，Mac 的键盘抓取会放行按键（第二个圆点为琥珀色）：它把屏幕窗口列表中最前面的普通窗口当作最前面，
  现在改为询问最前面的应用。尚未在 Mac 上确认。
- 上游已检查，未变：MyGo v0.7.1、EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1。ABI 7 与协议 10 不变。

## 0.6.5（2026-10-28）

- Mac 上登录时打开的 Kyokai 即使打开了“登录时启动后隐藏到托盘”也会显示窗口：MyGo 在
  `applicationWillFinishLaunching:` 中读取说明应用作为登录项打开的启动 Apple 事件，那时 AppKit 还没有分派它，
  所以总是回答“否”。Kyokai 现在在 AppKit 处理该事件时、于其启动代码运行的 `applicationDidFinishLaunching:` 中
  自己读取。尚未在 Mac 上登录确认。
- “关于与更新”新增“自动安装更新”：从不（默认）、电脑空闲时（15 分钟无人使用），或每天定时到所选整点（默认 03:00）。
  只在没有会话、连接请求、AI 任务或活动的小窗时安装找到的更新；某个版本安装失败后直到下次启动才重试；窗口原来隐藏时
  重启后回到托盘。
- 上游：MyGo v0.7.1，无需界面迁移。已检查，未变：EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、
  Rust 1.99.1。ABI 7、协议 10 与本地 API 2 不变。

## 0.6.4（2026-10-25）

- 首次运行引导：新配置第一次启动时，一步步介绍加入网络、连接、让别人连进来、本机上的 AI、隐私权限（macOS）、无人在电脑前时别人能操作到哪里（选择运行方式）、保持唤醒（Windows 上说明画面需要显示器或诱骗器，否则要用远程桌面或虚拟显示驱动），以及所做的选择。插图是绘制的——本机画成 Windows Dev Kit 或 Mac mini，顶面印着系统标志——开启“减少动态效果”时静止。“跳过”先确认，然后以“免授权”开始，其他什么都不改；macOS 上权限在引导中申请，而不是在首次启动时。“设置 › 通用”中的“重看引导”在窗口上方显示它，关闭时不改变任何东西。引导出现之前的配置不会看到它。布局与插图沿用 EasyTier MyGo 的引导；设计参考了 Arion 的 onboarding（未使用其代码）。
- 上游已检查，未变：MyGo v0.6.4、EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1。ABI 7、协议 10 与本地 API 2 不变。

## 0.6.3（2026-10-25）

- Mac 被控端可能一直显示“本设备无法显示那边的电脑发送的画面”，直到关闭并重新打开小窗：被控端等待控制端编解码器的一秒，到期之后，每当恢复步骤关闭视频就再次生效，视频随之像对不说明编解码器的控制端那样在主显示器上打开——在 Mac 上没有可用的编解码器，于是一直是“没有共同的编解码器”占位画面；在 Windows 上则是 H.264，不管查看窗口选了什么。现在只等待一次，恢复时以控制端的编解码器重新打开视频。
- 被控端不会再尝试时（没有共同的编解码器、屏幕无法共享），或 10 秒没有显示其屏幕的画面时，画面区域提供“重新连接”。
- 主页的设备状态不再在每次显示主页时重新连接：主窗口打开期间，主页的被控端保持被查看，主页隐藏时每 5 秒、显示时每 2 秒；关闭窗口才结束查看。查看者把速度告诉被控端（`pace`；较旧的被控端忽略它，仍为 2 秒），所有查看者都要求慢速时被控端每 5 秒采样一次。
- 上游：MyGo v0.6.4（Go 1.27.3），无需界面迁移。已检查，未变：EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1。ABI 7、协议 10 与本地 API 2 不变（`watch.set` 接受 `slow`，较旧的引擎忽略它）。

## 0.6.2（2026-10-24）

- 有连接时关闭主窗口，只有部分连接随之收到托盘：关闭只结束了隔一个的连接，留下的连接重绘已结束的窗口，导致程序崩溃（0.6.0 引入的回归，各系统都有）。现在每个连接都会关闭，Kyokai 留在托盘中。
- 指针位于小窗内任何位置——标题栏、控制栏、剪贴板面板或画面——键盘抓取都保持；小窗的菜单或分屏列表、设置、搜索或 + 选择器打开时让开（0.6.1 及以前，抓取在画面边缘就结束）。
- 映射与翻译不再因抓取放过按键而丢键：这样的按键按传统模式发送，并重新持有抓取；窗口重新激活、指针回到小窗、核心报告抓取已停止时也会重新持有（macOS：重新打开或新建事件监听；Windows：重新安装钩子，因为 Windows 会悄悄移除处理过慢的钩子）。在 Mac 上，映射与翻译曾时而只发送字母，直到重启 Kyokai。
- macOS：每个事件监听用自己的句柄重新打开自己；在运行循环运行之前发出的停止不再丢失。
- 控制栏键盘图标下方的两个点：Kyokai 持有键盘；按键到达抓取（未到达时为琥珀色并说明原因——例如另一个应用开启了安全键盘输入）。界面日志记录抓取放过按键的时间与原因。
- 核心：clipboard-win 5.4.3（5.4.1 已被撤回）；忽略 RUSTSEC-2026-0387（经 opaque-ke 的 elliptic-curve 0.13 引入的 crypto-bigint 0.5），因为 OPAQUE 套件用的是 Ristretto255。
- ABI 7（`kyokai_keyboard_state`；再次请求抓取时 `kyokai_keyboard_grab` 重新持有它）；协议 10 与本地 API 2 不变。上游版本已检查，未变：MyGo v0.6.3、EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1。

## 0.6.1（2026-10-23）

- 小窗保持可用的尺寸：分组中至少 360 × 280。只有两半都放得下时才能分屏——分屏按钮变灰并说明原因，拖动时只显示放得下的位置——，分隔条拖到最小尺寸即停住，主窗口的最小尺寸跟着显示的分组走，侧边栏重新展开时窗口在所在屏幕上变大，所在屏幕放不下的分组会拆开成各自的条目，并有提示。连接的卡片能放进窄的小窗。
- macOS：主窗口的红绿灯离窗口边缘 9 点，与系统自己的窗口相同，位于 72 点宽的图标栏之上；受保护模式为它们留出位置。
- SSH 每次都打开一个新的小窗，因此一台设备可以同时开多个终端（SSH 2、SSH 3）。
- 修复：SSH 连接拒绝出示另一个服务器密钥的重新协商；停止引擎的本地 API 时不再与其连接发生竞争（CI 中出现过一次崩溃）。
- Go：purego 0.11.2；核心：libc 0.2.191。
- 协议 10、本地 API 2 与 ABI 6 不变。上游版本已检查，未变：MyGo v0.6.3、EasyTier v2.7.0、RustDesk 1.5.0（复用代码）、vcpkg 2026.10.16、Rust 1.99.1。

## 0.6.0（2026-10-23）

- 全新的界面。侧边栏位于窗口的材质之上，列出主页与每个打开的小窗——桌面、SSH、远程桌面、VNC、被控端的状态或 AI 会话——小窗以圆角浮在它旁边。小窗可以向右或向下分屏（每组最多四个），一个分组在侧边栏中显示为一个条目，拖出去的小窗会得到独立窗口。每个小窗都有同样的标题栏；窄的标题栏把按钮收进 ⋯。在 Windows 上，窗口按钮由界面绘制在右上角小窗标题栏的末端。
- + 打开选择器：先选类型（桌面、SSH、远程桌面、VNC 或 AI 任务），再按名称、设备 ID 或地址选设备，不提供该类型的设备变灰并说明原因。Ctrl+K（⌘K）搜索设备、打开的小窗、设置与操作。
- 设置是覆盖整个窗口的面板：分组的部分带搜索，每行是一个标题、一句话与它的控件，较长的说明在 ⓘ 后面，密码授予的权限以图块显示。
- 主页：“本机”与“连接到设备”并排，“打开为”（桌面、SSH、远程桌面、VNC 或 AI 任务），设备以等高的卡片显示并带四项实时数据；“我的网络中的其他设备”加入已加入的网络能到达的 Kyokai 设备。
- AI 会话是小窗，每台设备可以有多个，各自可以重命名：对话中的步骤按回复分组，批准就地进行，输入框使用你选择的发送键，并显示批准方式、在哪里运行以及使用谁的密钥的模型；最近的任务包括本机的与和其他设备的会话。被控端的 AI 通过单独的链接运行，只请求运行 AI 任务与批准其操作。AI 页面取消；服务商仍在设置 › AI 中。
- 需要你处理的事情以卡片显示在小窗上方：连接请求——它请求的权限以图块显示，可以在“允许”之前关掉——、连接到本机的设备、在本机等待或工作的 AI 任务。保护模式、“正在启动…”与引擎未运行也都在新界面中。
- 两种外观下文字都达到 WCAG AA 的对比度，一切都能用键盘操作。
- 核心：ctutils 0.4.5（RUSTSEC-2026-0385）。
- 协议 10、本地 API 2 与 ABI 6，均未改变。上游版本：MyGo v0.6.3（原为 v0.6.2）、EasyTier v2.7.0、RustDesk 1.5.0（内置的代码）、vcpkg 2026.10.16、Rust 1.99.1。

## 0.5.5（2026-10-23）

- Mac 控制端重新能发送每个按键（0.5.4 引入的回归）。它的事件监听还要求按键位置处的窗口属于 Kyokai，并从屏幕上的整个
  窗口列表中读取，而其中其他程序与系统的不可见窗口盖住了 Kyokai 的窗口；查看窗口以为自己在抓取时，事件监听却放行了所有
  按键，于是除非指针在画面之外，Enter、Tab、Delete、Shift 与 Command 都到不了被控端（字母与数字作为文字到达）。事件监听
  重新只要求 Kyokai 拥有最前面的窗口，查看窗口在指针位于画面上方时抓取；Windows 仍检查指针处的窗口。
- 关闭的标签页不再回来：关闭标签页或窗口曾立即为同一设备打开一个新的标签页，显示会话已结束（自 0.5.0 起），因为引擎在
  发送告别期间仍让正在关闭的会话保持连接。界面不会为自己关闭的会话打开标签页，直到该会话结束。
- 控制端的输入法在远程画面中关闭，每种键盘模式下都是如此，远程桌面与 VNC 的画面也一样：中文与日文用被控端自己的输入法
  输入，在那边打开它，并使用映射模式。翻译模式把在控制端键盘布局上产生字符的按键作为其文字发送，其他按键按位置发送，
  不扣留任何按键（以前在中文、日文或韩文布局上，字母之后最多一秒内会扣留编辑键，这期间输入的 Enter 可能丢失）；抓取的
  `pass` 模式已移除。
- CI：编解码库从缓存的安装树取得，不再经过 vcpkg（运行器镜像一换编译器，它的二进制缓存就会错过）；clippy 与
  Rust 测试与其他任务并行；CI 的安装包直接使用构建好的核心；运行器镜像自带的 Rust 不再改变 Rust 缓存的键；Mac
  发布在同一次 cargo 运行中构建两个核心。
- 协议 10 与本地 API 2 不变；ABI 6（`kyokai_keyboard_grab` 不再接受 `pass`）。上游版本：MyGo v0.6.2、EasyTier v2.7.0、
  RustDesk 1.5.0（内置代码）、vcpkg 2026.10.16、Rust 1.99.1，已检查，未变。

## 0.5.4（2026-10-22）

- 慢速路径：被控端等待迟到的确认，不再在 3 秒后把帧视为丢失——那会往一条还没送达上几帧的路径上发送更多帧与一个新的
  关键帧；在每秒几百 kbit 的路径上，延迟增长到数秒，画面冻结，输入暂停，会话大约每 25 秒断开一次。最多 3 帧未确认；
  关键帧请求或查看窗口的 `no-picture` 会等待仍在途中的关键帧。
- 会话的写入器：输入、确认、ping 与被控端的统计排在等待中的视频之前发出，并且无论视频如何都会被读取；文件内容等待空位。
- 键盘跟随指针：在映射与翻译模式下，指针下方的画面接收按键与文字焦点，分屏时也是如此；指针上方的其他程序窗口会把按键
  取回。只有持有窗口抓取的标签页才能结束它（切换标签页曾使只有文字到达被控端：没有 Tab、Enter、Delete 或 Shift）。
- 正在连接或等待设备用户时关闭的连接会立即结束（以前它会继续，在标签页关闭后连上，并以单独的标签页再出现，显示会话已结束）。
- `ctl watch` 每秒打印被控端测得的延迟。
- 协议 10、ABI 5 与本地 API 2 不变。上游版本：MyGo v0.6.2、EasyTier v2.7.0、RustDesk 1.5.0（内置代码）、vcpkg 2026.10.16、
  Rust 1.99.1，已检查，未变。

## 0.5.3（2026-10-22）

- 被控端显示器黑屏后画面会恢复，适用于所有平台。Windows 上的主要原因：GPU 的编码器（高通）在显示器
  关闭时没有任何输出，显示器重新点亮后仍然没有输出，而 Kyokai 把它当成了静止的画面。现在编码器 2 秒
  没有输出即算失败；只在显示器开启时使用 GPU 的编码器（先唤醒），否则使用软件编码器；第一次查看会
  等待 Windows 对显示器状态的报告。
- 被控端从不放弃画面：它会重新打开视频、尝试下一个编码，然后在继续重试真实屏幕的同时显示状态说明，
  画面恢复后重新计数。控制端显示被控端报告的状态（屏幕已休眠正在唤醒、Kyokai Helper 正在准备、画面
  正在重新开始），不再显示彩条，并在对方屏幕变黑时提供唤醒。macOS 上采集前会唤醒休眠的显示器，显示器
  休眠后声音会重新开始。
- Kyokai Helper：界面连接时不再重启会话代理并中断画面；代理不在时请求的唤醒会发给下一个代理；它的
  日志（包括 macOS 代理的）不需管理员权限即可通过诊断中的保存日志保存（`ctl logs`）。
- Windows 登录时不再出现白色窗口：主窗口只在显示时存在；在托盘中启动时不创建窗口，关闭到托盘时窗口
  随之结束。
- 分屏：把标签页拖到某个画面上，即显示在那个画面的旁边、上方或下方——一个窗口中最多四个标签页，可
  任意排列；焦点所在的标签页接收键盘与剪贴板。
- 协议 10 与 ABI 5 不变，新增功能标记 `recovery`；本地 API 2 新增 `logs.read`，旧版引擎会拒绝。上游
  版本：MyGo v0.6.2、EasyTier v2.7.0、RustDesk 1.5.0（内置代码）、vcpkg 2026.10.16、Rust 1.99.1，
  已检查，未变。

## 0.5.2 (2026-10-22)

- 被控端变暗的显示器无论是否锁屏都能唤醒：Windows 报告控制台显示器已关闭时被控端也会唤醒它（变暗的显示器和静止的屏幕一样不发送任何东西，
  因此会话中途变暗的显示器从未被唤醒），并在接收输入的桌面上用绝对坐标的指针移动来唤醒（一像素的相对移动可能毫无效果）。
- “唤醒”按钮生效：它现在是被控端的 `wake` 会话操作，立即唤醒显示器并请求关键帧；以前它是一次 Shift 按下，在 Kyokai 窗口拥有焦点时
  会被“远程输入不触及 Kyokai 窗口”的防护丢弃。0.5.1 及更早的被控端仍收到 Shift 按下。睡眠与休眠（包括现代待机）依然无法远程唤醒：Windows 会断开网络。
- 保存的密码与密钥：可以单独忘记为某设备保存的 Kyokai 密码（以前会被拒绝，只有“全部忘记”能删除它）。
- 权限：“密码与密钥”包含固定密码和登录方式——临时密码、固定密码以及每个可连接的密钥各有一个复选框，可任意组合；一项都不勾选时每次连接都会询问。
  可连接本设备的密钥从“安全”移到了这里；关闭的密钥会保留，但不能让任何设备登录。
- 协议 10 与 ABI 5 不变，新增功能标记 `wake`；本地 API 2 新增 `authorized.set`、密钥的 `off` 与密码方式 `none`，较旧的引擎不认识它们
  （从存储中读到 `none` 的旧引擎会接受两种密码）。上游版本：MyGo v0.6.2、EasyTier v2.7.0、RustDesk 1.5.0（内置代码）、vcpkg 2026.10.16、
  Rust 1.99.1，已检查，未变。

## 0.5.1 (2026-10-21)

- 远程桌面、VNC 与 SSH：连接被拒绝时不再多打开一个询问 Kyokai 密码的连接标签，主页也不再把服务连接算作设备的桌面连接。
- VNC：在登录过程中关闭连接的服务器（登录失败后的 Mac 屏幕共享）视为登录被拒绝，而不是“无法建立连接”。
- SSH：登录被拒绝或连接被断开时会如实说明；把登录搁置的服务器（登录失败后的 Mac OpenSSH）会说明情况和处理办法；
  服务器拒绝过的密码在同一连接中不会再发送。
- 远程桌面、VNC 与 SSH 第一次连接时会在拨号之前询问登录方式——SSH：密钥或密码；VNC：仅密码、用户名和密码（Mac 的）或无需登录；
  远程桌面：用户名和密码或在远程屏幕上——且不会尝试其他任何方式（不会先试密钥再用密码，也不会用空密码）。打开“记住”后，
  下次连接用同样的方式登录而不再询问，只有失败时才再次询问。
- 电脑的 SSH、远程桌面与 VNC 可以运行在其他端口上：由其用户在“权限”的“本机服务的端口”中设置；其他设备只选择服务，
  到达不了其他端口。主页在这些端口上查找服务。
- 正常结束的隧道不再偶尔被报告为中断（对端刚离开时，这一端最后的回应可能写入失败）。
- 登录密钥：每一把密钥都会提供，被控端上次接受的那把排在最前，因此被控端不再接受它时，仍能找到它接受的那一把。
- 关闭“在捕获中隐藏 Kyokai”时，如果应用连接时助手正在启动或处于驻留状态（更新之后），Kyokai 自己的窗口收不到远程输入；
  现在应用的设置在核心运行后才发送给引擎，未送达则重发。
- CI：macOS 上 MyGo 的 vet（VideoToolbox 解码器改在 C 中释放），以及一处密钥扫描误报。
- 协议 10 与 ABI 5 未变；本地 API 2 增加了字段（`access.settings` 与状态中的 `service_ports`、`credentials` 的 `method`），
  旧版引擎会忽略它们。上游版本：MyGo v0.6.2、EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、
  vcpkg 2026.10.16、Rust 1.99.1 已检查，未变。

## 0.5.0 (2026-10-21)

- 设备有了路径：Kyokai 网络以及任意多个 IP 地址或域名，可在它的卡片中添加（⋯ → 地址…），也可通过连接到某个地址添加。自动模式
  在每次连接与重连时，按当时测得的延迟以及每条路径以往的表现（被控端稳定下来的码率、最近的失败）选出最佳路径；某条路径应答较慢时
  300 ms 后尝试下一条，并跳过由另一台设备应答的地址；也可以手动选择路径。卡片与查看窗口显示正在使用的路径。被控端无需更新
  （线路上没有任何变化）。按设备 ID 连接不再忘记设备的地址。
- 切换运行方式时一切都会迁移：此前迁移只带上 0.3.2 之前网络所用的设置名称，所以网络、已保存的密码与访问设置都被留下，
  助手模式看起来像另一台设备。现在整个存储及其文件都会迁移，带有自己设置的另一个身份不会在未经询问时被替换，存储已迁出的引擎
  保持驻留而不生成新身份，Windows 上的助手无需提示即可自行移除。0.5.0 首次启动时会移除此前的切换在未使用的运行方式中遗留的内容。
- 画面从不等待某一条丢失的消息：高延迟下丢掉的关键帧（助手路径在约 230 毫秒时画面冻结，而延迟显示正常）会在每一层再次请求，
  静止的屏幕也会回应，失败的采集或编码器会重新打开，3 秒未确认的帧会被释放，采集会等待空位。熄灭的显示器会被唤醒；查看窗口
  提供“唤醒”，并在恢复画面时告知。助手模式下会话代理跟随输入桌面并保留日志；锁屏与登录屏幕可以显示（采集无论采集到什么都检查
  输入桌面，从不一直复制旧桌面，并从 GDI 取得静止屏幕的第一幅画面）。
- 输入从不卡住：它从不等待卡住的会话，松开总能送达，停顿或重连期间按下的键会被丢弃而不是迟到，会话卡住时键盘抓取让开，
  映射模式让控制端的输入法让开，翻译模式让它完成组字（中文与日文输入曾会让控制端的键盘失去响应）。在 RustDesk 会话中运行的 Kyokai 会取走 RustDesk 输入的按键（Windows 上这些按键曾被留给窗口而丢失）。
- 使用 SSH 式 Ed25519 密钥登录：可连接本机的密钥、你自己的密钥（生成或导入；私钥只显示一次），以及与会话绑定的证明。
- 通过 Kyokai 会话内的隧道连接设备的 SSH、远程桌面与 VNC（包括 Apple 屏幕共享），使用内置客户端（MyGo 的终端；RDP 与 VNC
  来自 open-screen-sharing，GPL-3.0-or-later）；每项都是一个权限，默认关闭；它们的密码与密钥和该设备的 Kyokai 密码保存在一起，
  一并忘记，“安全”中列出保存了什么。Windows 上拒绝本机连接或不提供受支持登录方式的 VNC 服务器会说明
  应更改哪项设置。
- 主页改为设备卡片网格，对保存了密码或密钥的设备静默查看并显示被控端的实时状态：Pulse 风格的图块（大号数值与两分钟的点阵历史），
  涵盖 CPU（应用与系统）、内存、GPU、磁盘（含读写）、网络（含总量）与电池，并为每台设备提供详情页。卡片只在远程桌面、SSH、VNC 与 AI
  无需对方用户即可使用时才提供它们（被控端说明保存的密码授予了什么、其 AI 是否就绪），最常用的排在前面。
- 关闭带有连接的窗口时，若其中有两个及以上连接，或在显示主页时有一个连接，会先询问，并断开它们；关闭主窗口不再让其中的连接继续运行。
- 网络：每个节点都拒绝 EasyTier 的 QUIC 与 KCP 代理入站以及外部网络；“尝试直接连接”移入“高级”并附警告；延迟优先路由。
  各处使用 MyGo 加载插件中的加载指示器。
- 协议 10 并声明功能（`key-login`、`tunnel`、`status`、`input-sync`）：0.5.0（以及 0.4.1 测试版）与 0.4.0 以双方共有的能力双向连接（已验证）；
  本地 API 2；ABI 5。
- 上游版本：MyGo v0.6.2（原为 v0.5.5）；EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、Rust 1.99.1 已检查，未变；vcpkg 2026.10.16（原为 2026.07.29：aom 3.15.2、Opus 1.6.1，libvpx 1.16.0 未变）。

## 0.4.0 (2026-10-19)

- Windows 被控端更快：画面静止不再被当作显示器丢失（以前每次安静片刻都会拆除并重建采集）；重新开始、更换编码或断开后恢复的视频流会重新用上硬件编码器，
  而不是退回软件编码；大分辨率桌面先由 GPU 缩放再复制；退回 GDI 的采集每 2 秒重新尝试桌面复制；指针与人的输入不再占用网络线程。
- Windows：安装了助手时开机启动，Kyokai 不再留下一个空白窗口（它曾运行一个控制台程序来读取助手的版本）。
- Kyokai 的窗口跟随“安全”中的“在屏幕采集中隐藏 Kyokai”：关闭它时（会先询问），控制这台设备的人也可以使用 Kyokai 自己的窗口；
  被控端的 AI 永远不能，有连接请求或 AI 批准在等待时谁都不能。macOS 上，助手模式下 Kyokai 的窗口现在也受到保护。
- macOS：第一次连接请求可能让应用卡住（它在持有锁时通告请求，而 macOS 正在询问通知权限）；看门狗会把卡住的界面的调用栈写入
  `gui-crash.log`。没有“屏幕录制”权限时采集与声音立即放弃，没有 bundle 标识的程序不再让采集过滤器 panic，视频流在释放前先停止，
  系统框架的每个回调都自行捕获 panic。有人连接期间 Mac 被控端保持唤醒。
- 打开日志时，引擎的 stderr、它的 panic 以及每个会话的采集、编码器与声音打开了什么都会写入 `engine.log`。
- 查看窗口的两条栏合并为一条浮在画面上的控制栏，与 RustDesk 一样：“显示器”“画质”“键盘”与“操作”菜单，“声音”“指针”“剪贴板”“AI”
  与“全屏”开关，以及到该设备的路径。拖动其拖动柄可沿顶边移动它（位置对所有查看窗口保留）；它可收起为一个小把手（按设备保存）。
- 协议 10 不变；本地 API 2 新增请求 `input.kyokai`（旧引擎会拒绝它并继续保护 Kyokai 的窗口）。
- 已检查上游版本，均未变化：MyGo v0.5.5、EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、vcpkg 2026.07.29、Rust 1.99.1。

## 0.3.2 (2026-10-19)

- 同时加入多个网络：“网络”页面最多保存 8 个 EasyTier 网络，每个都有自己的服务器、网络名称、密钥和在此显示的名称，可以同时加入任意多个
  （每个都有“加入”开关），本设备在每个网络中的设备 ID 都相同。按设备 ID 连接时会尝试每个列出该设备的已加入网络，先试直接路径；断开的
  会话会通过仍能到达对方的网络恢复；被控端接受来自所有网络的会话。“尝试直接连接”对所有网络是同一个选择，每个节点在自己的端口上监听。
  早期版本的那一个网络成为第一个网络，保持加入。登录限制按网络分别计算各自的地址（各网络的地址范围会重复）。
- Windows ↔ Mac 测试中发现：Windows 被控端的指针圆环只在拖动时出现（没有接鼠标时 Windows 会隐藏光标，被控端照此报告）；现在被控端像
  Mac 被控端一样报告指针。查看窗口的顶部栏只在 Windows 被控端时出现，因此控制 Mac 时没有“键盘模式”和“交换 Ctrl 与 Cmd”；现在只要会话
  控制被控端就会显示，并且可以像状态栏一样收起（按设备保存）。在 Mac 被控端上，视频流进行中关闭“在屏幕采集中隐藏 Kyokai”可能让 Kyokai
  仍被隐藏：现在视频流会按新设置重新打开；重新启动的会话代理也会收到要共享的声音。
- Windows 的视频路径与 Mac 对齐：编码器把每个画面直接转换进重复使用的 Media Foundation 样本，查看窗口直接在解码后的缓冲区中转换画面
  （除转换本身外，每帧不再有缓冲区或复制），并在 GPU 有 H.264 解码器时用 GPU 解码 H.264，与 Mac 用 VideoToolbox 一样。
- 登录时启动的 Kyokai 不打开窗口，只在托盘中等待（Mac 上它过早询问自己是否为登录项，得到“否”，因此会显示窗口）。
- 协议 10 与本地 API 2 不变：网络功能通过新的请求以及状态中的 `networks` 列表提供，旧请求保留，因此 0.3.2 与 0.3.1 可以互相连接，旧版
  界面也能配合新版引擎使用。
- 已检查上游版本，均未变化：MyGo v0.5.5、EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、vcpkg 2026.07.29、Rust 1.99.1。

## 0.3.1（2026-10-19）

- 标签栏就是窗口的标题栏：红绿灯（macOS）或最小化、最大化与关闭（Windows）位于其中，旁边是 Kyokai 标签页与各连接的标签页，
  空白部分可拖动窗口（MyGo 的隐藏标题栏），不再是原生标题栏下方再加一行标签页。现在即使没有连接，主窗口也显示标签栏。
- 不再有“设置”页面：侧栏为主页、网络、AI、权限、安全、通用与关于。“尝试直接连接”与“接受地址直接连接”移到网络页面；
  密码、密码授予的权限、受信任设备、共享的声音以及 macOS 的隐私权限移到“权限”；设备身份、保护模式、在屏幕采集中隐藏 Kyokai、
  完全无日志与机密的保存方式移到“安全”；语言、外观、登录时打开、关闭按钮与运行方式移到“通用”；版本、更新、诊断与许可证移到“关于”。
- 查看窗口：“适应窗口”或“原始大小”（按对方电脑每个像素一个点显示，比窗口大时可双向滚动），按设备保存；“剪贴板”面板，带一个
  是否与该设备共享剪贴板的开关（按设备保存），以及其标签页位于前台期间经过的内容，来自该设备或来自本机，只在内存中保留到关闭标签页。
  有多个连接时，只有位于前台的标签页交换剪贴板；标签页在后台时复制的内容会在它回到前台时发送。
- 协议 10，未变：剪贴板选择只在界面与其引擎之间传递（本地 API 2，只有新增），因此 0.3.1 与 0.3.0 可以互相连接。
- 已检查上游版本，均未变化：MyGo v0.5.5、EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、vcpkg 2026.07.29、Rust 1.99.1。

## 0.3.0（2026-10-18）

- 按地址连接：“控制另一台设备”除设备 ID 外也接受 IP 地址或域名，经普通 TCP 连接，无需网络；被控端只有在打开“接受地址直接连接”
  （设置、访问；默认关闭）时才接受，并且只接受来自所列地址网段的连接（默认为局域网和 Tailscale 的 100.64.0.0/10）。“最近”会记住该地址。
  网络页面中经由地址连接 EasyTier 节点的直连地址已删除。
- 最近：“移除”现在会真正移除设备（之前它已结束的连接会让它再次出现），“重命名…”为设备起一个只在本机显示的名称。
- 查看窗口：窗口较窄时各栏换成多行（之前控件会超出边缘），状态行可以完全收起（⌄），只留一个小 ⌃ 标签用来重新拉出，按设备保存。
- 完全无日志（设置、存储；默认关闭，警告后打开）：不写日志或崩溃跟踪并删除已写下的，受信任设备与“最近”只保存在内存中。
- 保护模式（设置、访问；需要固定密码）：Kyokai 只提供 AI 设置和 AI 任务，引擎拒绝其他一切，只有固定密码能关闭它。
- 协议 10，未变：0.3.0 与 0.2.0 可以互相连接；0.2.0 的被控端不接受地址直接连接。
- 已检查上游版本，均未变化：MyGo v0.5.5、EasyTier v2.7.0、RustDesk 1.5.0（引入的代码）、vcpkg 2026.07.29、Rust 1.99.1。

## 0.2.0（2026-10-18）

- 查看窗口：对方电脑的指针跟随鼠标（之前没有按住按键的移动被丢弃，所以指针只在点击时移动），每秒报告 60 次；“编码”选择（“自动”
  以及两台电脑都支持的编码）；直连或中继；以及数字上的提示，说明时间花在哪里（被控端的编码、网络、本机的解码与绘制）。
- macOS：经 VideoToolbox 以硬件编解码 H.264 与 HEVC，在 Mac 被控端与 Mac 查看窗口中都是如此，因此有 Mac 参与的会话不再退回到软件 VP9；
  “在屏幕采集中隐藏 Kyokai”现在即时决定 Kyokai 自己的采集与 AI 截图能看到什么。
- 网络：打开“尝试直接连接”时，节点会监听（TCP 与 UDP，端口 47311–47320），因此同一网络中的设备直接相连，而不再经由服务器中转；
  关闭时，任何方向都不建立直接连接。
- 更低的延迟：像素转换快四到五倍；只在会话能发送时才取画面；落后的查看窗口从下一个关键帧继续，而不是解码损坏的画面；解码不再等待
  绘制；查看窗口打开时不再丢失视频流的第一幅画面。点击与按键绝不会因指针移动而被丢弃。
- 测试版中发现的问题：较旧的助手由应用自行更新，签名版本不弹出提示（应用更新会把它落下，使它所在的设备连不上已更新的设备），版本不一致时会说明哪一端不同；被控端最多领先查看窗口的确认 3 帧（在慢速中继上，数秒的视频曾堆积在传输中，9.9 秒、1 fps）；关闭直接连接的设备仍会连接正在监听的局域网对端，该开关移到“设置”的“运行方式”中，切换后立即生效；网络页面的设备显示名称，并有“复制”与“连接”；从 Mac 的查看窗口输入的按键能到达被控端（macOS 之前没有给画面文字）；“编码”选择只显示编码名称，查看窗口的详情说明用什么编码与解码、是硬件还是软件；Mac 被控端优先请求硬件编码器。随后：同一版本但构建不同的助手也会更新；各个方向的键盘：快捷键的修饰键不再一直按在被控端上，Mac 查看窗口会抓取键盘（映射与翻译，需要“辅助功能”），在传统模式下把菜单的拷贝、粘贴等作为 Cmd 快捷键发送，Mac 与 Windows 之间默认打开“交换 Ctrl 与 Cmd”；每台设备的查看设置都会记住。Mac 的键盘抓取不再让其他程序的键盘失灵。声音：查看窗口播放对方电脑正在播放的声音（Opus 1.5.2、ScreenCaptureKit 与 WASAPI 回环），并带有“声音”开关；10 毫秒的低延迟数据包，被控端静音时不发送，40–400 毫秒、先攒够目标再播放的抖动缓冲，单独的“听到声音”权限（默认打开），以及在设置中选择共享的声音（本机播放的声音，或麦克风等输入）。
- 下一轮测试中发现：会话在每条消息之后都 flush，而 EasyTier 的 flush 会等待对端确认，因此视频、声音和输入加起来每个往返只能传一条
  消息（帧率上不去，声音卡顿，一阵声音甚至会让会话卡住）：写入不再 flush，在这台 Mac 上帧率从 0–13.5 提升到 26.6 fps，声音的
  间隔最多 32 毫秒。查看窗口像 RustDesk 的客户端一样，在不同的 goroutine 中读取、解码视频与播放声音。有人输入后的 2 秒内，只要
  延迟较低，被控端就按查看者的帧率上限发送（RustDesk 的 QoS 只靠探测从 15 慢慢提升）。Kyokai 退出的设备会发送告别，另一端立即结束
  会话，而不是一分钟之后。网络页面新增直连地址（其他设备的 IP 地址或域名，无需服务器的网络）与“清除网络设置”。
- 线路协议 10（0.2.0 的设备只与 0.2.0 相连）、FFI ABI 5、本地 API 2。
- 检查（2026-10-18）：MyGo v0.5.5、EasyTier v2.7.0（提交 `8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.07.29 与 Rust 1.99.1
  均为最新；已检查，未变化。

## 0.1.2（2026-10-18）

- macOS：只有打开着 Kyokai 窗口时程序坞中才显示图标；只剩菜单栏图标时，Kyokai 会离开程序坞与应用切换器。
- 检查（2026-10-18）：MyGo v0.5.5、EasyTier v2.7.0（提交 `8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.07.29 与 Rust 1.99.1
  均为最新；已检查，未变化。

## 0.1.1（2026-10-17）

macOS 版本（Apple 芯片、Intel），并参照 RustDesk 重做了连接。

- macOS：ScreenCaptureKit 采集、带键盘模式的 CGEvent 输入、隐私权限（屏幕录制、辅助功能、输入监控、钥匙串）的请求及其在主页上的显示；
  通过 LaunchDaemon 助手与 LaunchAgent（Kyokai Helper）提供运行方式，安装时只需一次管理员提示，按代码签名更新，移除时无需提示；
  使用 Apple Development 证书签名，授权与钥匙串访问可跨更新保留。
- 连接：只有设备，界面中没有会话。主页显示本机、控制另一台设备与最近设备的卡片（菜单：连接、连接并使用 AI、忘记密码、移除）。
  每个连接是主页旁的一个标签页，可拖出成为单独的窗口再拖回，支持全屏；询问被控端期间可输入密码并记住密码，结束后可重新连接。
- 访问：接受的密码（临时密码、固定密码或两者）与全局的无需确认即可连接（默认开启）取代了按设备的无人值守授权；无人在电脑前时只有固定密码可以进入。
- AI：被控端为所有控制端保留同一份 AI 记录，下一条指令的草稿在被控端与每个控制端之间实时共享。线路协议 6、FFI ABI 4、本地 API 2。
- 修复：停止中的引擎不再删除后继引擎的套接字；注销时可以正常退出；“重新打开”不再启动第二个副本；无法解锁的存储提供“重新开始”；
  崩溃跟踪写入日志文件夹。
- 发布检查（2026-10-17）：MyGo v0.5.5、EasyTier v2.7.0（提交 `8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.07.29 与 Rust 1.99.1
  均为最新；已检查，未变化。

## 0.1.0（2026-10-17）

首个发布版本，适用于 Windows（x64、ARM64）；macOS 随后提供。

- 连接：内嵌的 EasyTier 节点经标准服务器连接（未打开直接路径时经中继）、设备 ID 解析、带 OPAQUE 登录的 Noise XX（临时与固定密码）、
  被控端确认、受信任设备、无人值守授权、限速、会话恢复、身份备份、带厂商标志的友好名称。线路协议 4、FFI ABI 3、本地 API 2。
- 手动 Computer Use：DXGI 采集与 GDI 回退、多显示器、Media Foundation H.264 / HEVC / VP9（有硬件时使用硬件）、libvpx VP8 / VP9
  与 libaom AV1、全彩 4:4:4、RustDesk 的 QoS 与画质预设、带 RustDesk 键盘模式的输入、远程指针、剪贴板文本、图片与文件、
  会话操作（锁定、Ctrl+Alt+Del、输入阻止、隐私模式）。
- 在被控端用其自己的密钥运行的 AI Computer Use：从模板添加的 Claude、OpenAI 与 OpenAI 兼容服务商、批准、接管、紧急停止、
  睡眠时暂停、由控制端操控的任务。
- 运行方式：免授权、跟随 Kyokai 与后台服务，经由签名、可自我更新、可自行停用的特权助手及位于输入桌面的会话代理。

- 仓库脚手架：工作规范（`AGENTS.md`）、镜像文档、上游版本检查、Rust 工作区与 Go 模块；生成发布签名材料
  （应用更新、特权助手 bundle、macOS 代码签名）。
- 基础：Rust 核心（系统凭据存储保护的机密存储、持久的设备身份与设备 ID、临时密码）及带版本的 C ABI；作为界面用户级
  子进程运行并提供本地 API 的 `kyokai-svc` 引擎；界面（主页、设置、托盘、四种语言、签名的应用更新）；CI 与发布工作流；
  Windows 安装包。
- Phase 0：S1 EasyTier、S2 画面与 S3-lite 采集可行性验证在 Windows ARM64 上通过。
- MyGo v0.5.5 / Rust 1.99.1；为后续阶段固定 EasyTier v2.7.0（预发布版，提交 `8b7f1f0`）与 RustDesk 1.5.0
  （提交 `fada664`）（2026-10-16 检查）。
- 为软件编解码器固定 vcpkg 2026.07.29（提交 `9e593bb`：libvpx 1.16.0、aom 3.13.3）；MyGo v0.5.5、EasyTier v2.7.0、
  RustDesk 1.5.0 与 Rust 1.99.1 未变（2026-10-17 检查）。
- 发布检查（2026-10-17）：MyGo v0.5.5、EasyTier v2.7.0（提交 `8b7f1f0`）、RustDesk 1.5.0、vcpkg 2026.07.29 与 Rust 1.99.1
  均为最新；已检查，未变。
