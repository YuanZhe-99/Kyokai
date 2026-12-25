# 函数索引

每个 Go 代码包与 Rust crate 严格占一行，标明其职责及优先阅读的核心类型与函数。所有导出及非平凡声明均在源码注释中遵循函数解释层规范（首句说明职责，按需附 `Inputs:`、`Returns:`、`Side effects:` 与 `Notes:`）。

| 代码包 / crate | 职责 | 入口声明 |
|---|---|---|
| `cmd/kyokai` | 桌面端与 Android 图形界面入口 | `main` |
| `cmd/kyokai-cli` | 独立 `kyokai` 命令行客户端入口 | `main` |
| `cmd/kyokai-svc` | 后台引擎、特权助手 CLI、会话代理及显示/剪贴板辅助子进程入口 | `run`, `helperCmd`, `runHelper`, `asService`, `watchApp`, `appWatch.confirm`, `agentCmd`, `agentArgs`, `clipImageCmd`, `displayModeCmd` |
| `internal/androidhost` | Android 原生模块（Kotlin + Cgo）：Keystore 主密钥、`MyGoIdentityProvider` `NodeID` 共识、`MyGoBridgeClient` Binder `Os.socketpair` 桥接、前台会话服务、NDK `AMediaCodec` NV12 解码、Opus 音频、受限剪贴板读图、Material You 取色、触控捕获路由与折叠屏铰链姿态 | `Host`, `NewHost`, `RegisterHostBridge`, `RegisterNetworkBridge`, `Host.ResolveNodeID`, `Host.OpenBridgeFD`, `Host.LinkSnapshotsJSON`, `Host.ClipboardImage`, `DynamicPalette`, `WatchTouch`, `WatchTaskRemoved`, `SetTouchBounds`, `Posture.Orientation`, `OpenVideoDecoder`, `SplitParameterSets`, `SplitH264ParameterSets`, `readClipboardPng`, `encodeClipboardPng` |
| `internal/bgra` | 引入的 RDP/VNC 客户端共用 BGRA 帧缓冲与光标图像类型 | `Image`, `New`, `Cursor` |
| `internal/bundlesig` | Kyokai 发布签名公钥、Ed25519/ML-DSA-65 校验策略与助手允许文件白名单 | `Verifier`, `Files`, `RequireSigned` |
| `internal/core` | 零 cgo 的 `purego` Rust 核心 C ABI 绑定 | `Load`, `Config.NodeID`, `Config.HelperKey`, `Config.Hardware`, `Status.NodeID`, `Status.LegacyDeviceID`, `Status.PromotedIDs`, `Status.PQFingerprint`, `Status.RequirePQ`, `Lib.Start`, `Lib.Call`, `Lib.PointerGrab`, `Lib.PointerRead` |
| `internal/cores` | 官方 EasyTier 发布版本查询、SHA-256 校验下载与本地内核目录管理 | `Releases`, `Install`, `Installed`, `AssetName` |
| `internal/ctl` | 命令行接口实现（`kyokai` 与 `kyokai-svc ctl`） | `Main`, `run`, `resolveConnectTarget`, `ctlID`, `ctlAssistant`, `move`, `requests`, `commands`, `newFlags`, `parse`, `flagFor`, `screenshot`, `watch`, `ctlKeys`, `ctlTunnel`, `ctlCredentials`, `ctlWatchStatus` |
| `internal/engine` | 引擎宿主生命周期、统一 `4x4` `NodeID` 注入、EasyTier MyGo 组网助手（`mygo-netbridge/v1`）IPC 与 SOCKS5/回环桥接、重复组网仲裁、过滤代理网卡的地址解析、公开网络状态汇总、硬件信息探测、日志与驻留存储恢复 | `Run`, `Options`, `startCore`, `helperKey`, `movedTo`, `parked.awake`, `DefaultStateDir`, `Logger`, `CrashLog`, `SetLogsOff`, `LogsOff`, `ReadLogs`, `protectedAllows`, `assistantManager`, `newAssistantManager`, `assistantProxy`, `startAssistantProxy`, `sanitizeDirectAddress`, `sanitizeAnnouncedAddress`, `detectCleanDirectEndpoints`, `handler.services`, `handler.tunnel`, `handler.pump`, `handler.localStatus`, `networkSummary`, `firstNetwork`, `hardware` |
| `internal/exceptions` | 引入的 RDP/VNC 协议包使用的标准库错误辅助函数 | `New`, `Cause`, `Extend`, `Errors` |
| `internal/fsutil` | 面向 `MyGo-Helper/fsutil` 原子写盘与 JSON 读写的兼容封装 | `WriteFileAtomic`, `WriteJSON`, `ReadJSON` |
| `internal/gui` | 响应式桌面与 Android 界面：外壳、顶栏选项卡与侧边栏、主页、设置、并列 EasyTier MyGo 组网助手视图、`gui.json` 设备 ID 原位迁移、首次运行引导、托盘快捷面板、实时查看器播放（[实时查看器播放](../gui.md#实时查看器播放)）、多显示器 Profile、SSH 终端与 SFTP/SCP 文件面板、RDP/VNC/NanoKVM 查看器、剪贴板保护与移动端输入 | `App`, `App.View`, `App.MobileView`, `App.shellView`, `App.sidebarView`, `App.topTabsView`, `App.homeView`, `App.hostStatusView`, `App.settingsSheet`, `App.assistantSection`, `App.setUseAppAssistant`, `App.setKeepLegacyBroadcast`, `App.applyPromotedIDsLocked`, `migratePromotedIDs`, `parseTarget`, `App.tourShell`, `App.trayPanelView`, `App.connectLoop`, `App.statusPushed`, `App.syncWatch`, `App.connectDevice`, `App.openService`, `App.beginSecretCopy`, `App.copyText`, `App.syncFront`, `App.switchMode`, `App.mobileEnsureViewerUI`, `App.selectMobileSession`, `App.selectMobileDevice`, `App.selectMobileNavTab`, `mobileState.bindStage`, `mobileViewerUI.releaseInput`, `Touchpad.SetSink`, `MobileKeyboard.SetSink`, `viewer.pumpMedia`, `viewer.show`, `viewer.showStream`, `viewer.postFrame`, `viewer.present`, `viewer.watchdog`, `viewer.drainOut`, `androidDecoderWait.timedOut`, `viewerWindow.fitWindow`, `viewerWindow.panesView`, `profileEditor`, `mobileProfileEditor`, `planProfileApply`, `remoteFiles`, `filesPanel`, `TermLook`, `clipTyper`, `screenClient`, `decideClose` |
| `internal/gui/winpartial` | Windows ARM64 D3D11 局部重绘防护（在 MyGo `d3d11` 初始化前默认设置 `MYGO_PARTIAL=0`） | `defaultDisablePartial` |
| `internal/helper` | 跨 Windows SCM、macOS `launchd` 与 Linux `systemd` 的特权助手生命周期与注册管理 | `newManager`, `configure`, `Install`, `Uninstall`, `Installed`, `Inspect`, `CheckBinaries`, `CheckState`, `ReadSettings`, `GroupSID`, `GroupGID`, `SocketPath`, `AgentSocket`, `SelfUpdate`, `signedUpdate`, `checkUpdate`, `Retire`, `Settings.AppGone` |
| `internal/localapi` | 版本化 NDJSON 本地 IPC 协议、`4x4` `NodeID` 格式化与归一化、组网助手数据结构、对端凭据鉴权、请求作用域控制、隧道与存储迁移 | `ProtocolVersion`, `FormatNodeID`, `NormalizeDeviceID`, `Request`, `Status`, `AssistantSettings`, `AssistantStatus`, `RequestNetworkAssistant`, `RequestAssistantStatus`, `ByAddress`, `RequestLegacyAIClear`, `NetworkSettings`, `NetworkProfiles`, `NetworkChange`, `NetworkStatus`, `NetworkState`, `SessionInfo`, `HostRequest`, `Client.Attach`, `Client.Tunnel`, `ListenWith`, `ServeWith`, `Authorizer.Allows`, `Authorizer.Owner`, `IsOwner`, `AllowsRequest`, `requestScopes`, `MoveStore`, `SameSocketPath`, `socketKey` |
| `internal/outbox` | 引入的 RDP/VNC 客户端使用的有序合并网络写入器 | `Outbox`, `Writer` |
| `internal/rdp` | 引入的远程桌面（RDP）客户端：TLS/NLA/CredSSP、RDPGFX、DisplayControl、音频、剪贴板与输入 | `Dial`, `Probe`, `Options`, `Events`, `Client.Run`, `Client.SendScancode`, `Client.SendPointer`, `Client.SetDisplay` |
| `internal/rdp/codec/alpha` | 引入的 RDPGFX Alpha 通道解码器 | `Decode` |
| `internal/rdp/codec/bulk` | 引入的 RDP 批量流解压器（MPPC、NCrush、XCrush） | `Decompressor`, `Decompress` |
| `internal/rdp/codec/clear` | 引入的 RDP ClearCodec 图形解码器 | `Decoder`, `NewDecoder`, `Decode` |
| `internal/rdp/codec/h264` | 基于 `kyokai_core`（桌面）与 NDK `AMediaCodec`（Android）的 RDPGFX H.264/AVC420/AVC444 解码器 | `Available`, `Hardware`, `Decoder`, `Close`, `DecodeAVC420`, `DecodeAVC444` |
| `internal/rdp/codec/interleaved` | 引入的 RDP 交错 RLE 位图解码器 | `Decoder`, `Decode`, `DecodeUncompressed` |
| `internal/rdp/codec/internal/bitio` | 引入的 RDP 编解码器内部位流读取与 LZ 匹配辅助包 | `Refill`, `CopyMatch` |
| `internal/rdp/codec/nsc` | 引入的 RDP NSCodec 图形解码器 | `Decoder`, `Decode` |
| `internal/rdp/codec/planar` | 引入的 RDP Planar RLE 图形解码器 | `Decoder`, `Decode` |
| `internal/rdp/codec/rfx` | 引入的 RDP RemoteFX / Progressive 小波解码器 | `Decoder`, `NewDecoder`, `Decode`, `ProgressiveSurface`, `NewProgressiveSurface` |
| `internal/rdp/codec/zgfx` | 引入的 RDP ZGFX 分段流解压器 | `Decompressor`, `NewDecompressor`, `Decompress` |
| `internal/rdp/ntlm` | 引入的 RDP NLA NTLMv2 认证与 CredSSP 密封实现 | `Options`, `Client`, `NewClient`, `Negotiate`, `Authenticate`, `Seal`, `Unseal` |
| `internal/remotedesk` | 覆盖 RDP、Apple 屏幕共享与 VNC 的统一远程桌面会话抽象（生命周期、光标、48 kHz 重采样、显示控制与统计） | `Dial`, `Config`, `Session`, `Handler`, `Stats`, `AudioResampler`, `Error` |
| `internal/rfb` | 引入的 VNC 与 Apple 屏幕共享（`RFB 003.889`）客户端：`RSA-AES`、`VeNCrypt`、`Tight`/`Tight-JPEG`、`SetDesktopSize`、Apple MVS 与高性能模式 | `Dial`, `Probe`, `Options`, `Handler`, `Client.Run`, `Client.StartMediaStream`, `Client.SetVirtualDisplay`, `Client.SetDesktopSize` |
| `internal/rfb/media` | 经由 VNC UDP 隧道承载的 Apple 高性能屏幕共享 SRTP/SRTCP 媒体流、AAC-ELD 音频抖动缓冲与多分带 HEVC/H.264 解码 | `Stream`, `Offer`, `Sink`, `BandDecoder`, `VideoDecoderAvailable` |
| `internal/rfb/mvs` | 引入的 Apple 屏幕共享 MVS 视频帧解码器 | `Decoder`, `NewDecoder`, `Reset`, `Decode` |
| `internal/version` | 统一产品版本号常量、VCS 构建修订号与语义化版本比较 | `Version`, `Older`, `Build` |
| `locales` | 生成的 ARB 多语言消息目录（`en`、`zh-Hans`、`zh-Hant`、`ja`） | `Messages`, `In` |
| `core/kyokai-core` | 共享 Rust 核心库：C ABI（版本 11）、加密机密存储、带双签 `4x4` `mygo_node_id` 与旧版 9 位原位升级的 Ed25519 + ML-DSA-65 身份与备份/迁移、OPAQUE 与访问控制、混合 ML-KEM-1024 会话、内嵌与官方 EasyTier 节点、组网助手 SOCKS5 TCP+UDP 与覆盖网路由、认证后直连地址自动同步、多路径探测与故障切换、QUIC-BBR / KCP-Turbo / TCP 传输、流诊断、屏幕采集、软硬件视频编解码、Opus/AAC-ELD 音频、输入注入与键盘抓取、会话代理 IPC、NanoKVM USB、有序剪贴板与文件传输、服务隧道及被控端状态采样 | `kyokai_start`, `kyokai_call`, `kyokai_media_read`, `kyokai_media_write`, `kyokai_decoder_open`, `kyokai_decoder_decode`, `kyokai_audio_open_codec`, `kyokai_keyboard_grab`, `kyokai_pointer_grab`, `store::open`, `Identity::load_or_create`, `backup::export_store`, `backup::import_store`, `pq::EphemeralKem`, `pq::DsaKey`, `auth::Slots`, `access::Access`, `access::Access::sync_auto_routes`, `keys::proofs`, `net::Network`, `net::normalize_address`, `net::rank_routes`, `net::race_links`, `socks5::connect_tcp`, `socks5::Socks5UdpSocket`, `external::External`, `transport::SessionLink`, `kcp::KcpEndpoint`, `session::serve`, `session::connect`, `session::run_with_media`, `session::InputGate`, `session::Out`, `media::Reassembler`, `media::Queue`, `video::Source`, `video::DeliveryControl`, `video::AutoResolution`, `video::Preset`, `mf::Encoder`, `vt::Encoder`, `va::Encoder`, `ff::Decoder`, `soft::Encoder`, `audio::Source`, `opus::Encoder`, `input::Injector`, `keyboard::grab`, `clipboard::share`, `files::Transfers`, `tunnel::relay`, `tunnel::bridge_vnc_udp_verified`, `kvm::start`, `system::watch`, `watch::host`, `agent::start_helper`, `agent::Link`, `display_mode::DisplayModeState`, `diag::SessionDiag` |
| `core/third_party/rustdesk-codec` | 引入的 RustDesk 静态 `libvpx`（VP8/VP9）与 `libaom`（AV1）编解码封装 | `VpxEncoder`, `VpxDecoder`, `AomEncoder`, `AomDecoder`, `EncodeYuvFormat` |
| `core/third_party/rustdesk-dxgi` | 引入的 RustDesk Windows DXGI/GDI 屏幕采集及 Kyokai GPU 缩放旋转着色器 | `Displays`, `Capturer::frame`, `Capturer::scale_to`, `scale::Scaler` |
| `core/third_party/rustdesk-qos` | 引入的 RustDesk 自适应视频 QoS 控制器 | `VideoQoS`, `base_bitrate` |
| `core/third_party/smoltcp` | 引入并修改的 `smoltcp` 0.14.0 TCP/IP 协议栈（200 ms 最低 RTO、SACK 恢复、CUBIC 调优与尾包丢失探测） | `Socket::poll`, `cubic::Cubic` |
| `core/third_party/thunk-noop` | 替代 EasyTier `thunk-rs` 构建步骤的空实现，保持 Windows 静态 CRT 链接 | `thunk` |
| `tools/checkdocs` | `doc/en-us` 与 `doc/zh-cn` 结构一致性校验工具 | `main`, `read` |
| `tools/corecache` | 桌面原生核心库构建键哈希、SHA-256 校验与本地缓存复用工具 | `buildKey`, `restore`, `store` |
| `tools/deps` | 上游依赖版本检查与锁定更新工具（MyGo、EasyTier、RustDesk、vcpkg、smoltcp、Rust） | `check`, `update` |
| `tools/icon` | 参数化应用图标与托盘图标生成器 | `app`, `tray`, `render` |
| `tools/netdelay` | 本地 TCP 弱网仿真代理（延迟、限速、抖动、卡顿与断网黑洞），用于测试路径恢复 | `proxy`, `pipe`, `path.stallEnd`, `path.cutEnd` |
| `tools/sign` | Kyokai 发布密钥生成与特权助手清单签名 CLI | `run`, `signcli.Config.Run` |
