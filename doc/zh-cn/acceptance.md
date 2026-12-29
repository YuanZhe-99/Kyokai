# 验收标准

本文档汇总 Kyokai 的核心产品验收标准与验证场景。下列每项契约均由 CI 自动回归测试（`go test ./...`、`cargo test --workspace`、`scripts/smoke.sh`）或明确的实机/双机验证场景守护（[development.md](development.md)、[platform-notes.md](platform-notes.md)）。

## 设备身份

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 重启与切换运行方式后设备 ID 保持不变 | 主 `4x4` 设备 ID（`16` 位十六进制）基于系统安装指纹（Android 为 `MyGoIdentityProvider` 共识）确定性计算，跨重启与用户态/特权助手模式完全一致；Ed25519 + ML-DSA-65 密码学密钥持久保存在受系统凭据库保护的 `secrets.bin` 中。 | `scripts/smoke.sh user`、`TestCoreUpgrade`、`store::tests`、`MyGo-Network/nodeid` 测试 |
| 网络切换不改变设备 ID | 增删 EasyTier 网络、开关组网助手、虚拟 IP 变动或监听端口变动绝不影响 `4x4` 设备 ID 或旧版 9 位兼容 ID。 | `net::tests`、`session::tests` |
| 旧版 9 位兼容与原位自动升级 | `host_hello` / `client_hello` 中双签绑定的 `mygo_node_id` 完整兼容按 9 位旧版 ID 拨号的对端，并将已保存的 9 位 `known_hosts`、服务凭据与 `gui.json` 偏好原子升级为 `16` 位十六进制 `NodeID`，不拆分既有 TOFU 固定密钥。 | `session::tests`、`access::tests`、`internal/gui` 偏好升级测试 |
| 加密身份备份与恢复 | `identity.export` / `identity.import` 仅凭正确口令（≥ 10 字符）完整恢复 Ed25519 + ML-DSA-65 密钥、OPAQUE 固定密码记录、受信任设备与已知主机。 | `backup::tests::a_backup_restores_the_same_identity_and_only_with_its_passphrase` |
| 拒绝密码学身份不匹配 | 被控端出示变更的 Ed25519 或 ML-DSA-65 公钥（或固定后剥离 ML-DSA-65）时，在登录前即拒绝。 | `session::tests::a_changed_host_key_is_refused`、`session::hardening_tests` |

## 认证与访问控制

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 双密码槽位独立可控 | 临时密码（仅内存、重启/手动刷新即失效）与固定密码（OPAQUE 记录）可任意组合开关（`temporary`、`permanent`、`both`、`none`），且不暴露未设置槽位。 | `auth::tests`、`session::tests::connect_without_asking_and_the_accepted_passwords_decide_admission`、`scripts/smoke.sh user` |
| ML-DSA-65 登录密钥 | 授权 `kyokai-mldsa65` 密钥免密登录并将证明绑定握手哈希；停用或移除后立即作废对应恢复令牌；拒绝新增 Ed25519 密钥。 | `keys::tests`、`session::hardening_tests::mldsa65_login_keys_authenticate_kyokai_sessions` |
| 独立权限与被控端确认 | 网络成员身份不赋予任何权限；人工确认严格只授予用户勾选的子集，并警示未固定或变更的公钥。 | `session::tests::confirmations_grant_only_what_was_asked_and_flag_new_keys` |
| 速率限制与立即撤销 | 连续登录失败按源地址与设备公钥限速（10 分钟 5 次封禁 10 分钟），全局退避豁免已固定设备；移除受信任设备立即踢下线并作废恢复令牌。 | `session::tests::an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff`、`session::tests::revoking_a_device_ends_its_sessions_and_its_resumes` |
| 后量子策略与保护模式 | 开启 `require_pq` 双向拒绝纯传统加密；保护模式用固定密码锁定设置与对外连接，同时保持入站确认与断开可用。 | `session::hardening_tests`、`internal/engine` 保护模式测试 |

## 网络与多路径恢复

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 助手与监听生命周期 | 多网卡主机遇到 TCP 端口冲突时先在所需接口上预留统一替代端口再替换工作套接字，UDP 绑定失败时仅注册 TCP 服务，协议集为空时撤回注册并在恢复后重新公布；跨越挂起与核心重建的延迟同步严格校验核心代次与修订号，已主动退出的配置在防抖后不再启动，且断开的组网助手在 3 秒仲裁防抖期间不承载任何流量。 | `internal/engine`、`net::tests`、多接口主机 |
| 免 TUN 标准 EasyTier 网络 | 最多同时加入 8 个标准 EasyTier 网络，无需 TUN 与管理员权限，凭 `4x4` 设备 ID 或旧版 9 位 ID 自动寻址。 | `net::tests`、`threenode`（`--ignored`） |
| 按地址连接与多路径排序 | 支持按 IP/域名连接（自动过滤代理 TUN、Fake-IP、蜂窝 CGNAT 与 `100.100.100.2` 融合哨兵地址并直接解析 MagicDNS 域名），**自动**模式下综合组网助手、自建网络与已保存地址择优，拒绝冒名设备且不破坏已固定密钥。 | `net::route_tests`、`MyGo-Network/netaddr` 测试 |
| 发现与路径作用域 | 仅开启局域网且初始设备列表为空时提交设备 ID，可直接通过局域网直连传输建连且不虚构可选自建网络路径；网络作用域准确区分跨共享网络与委托网络的相同覆盖网地址，并在缺少必需 SOCKS5 代理时跳过对应候选；旧版 9 位 ID 探测在单个候选提前失败后继续收集其余匹配结果，且重叠探测批次逆序完成时旧批次绝不覆盖较新路径样本。 | `internal/gui`、`internal/engine`、`net::tests`、双设备 |
| 可见性与 Android 生命周期 | 可见界面跟踪汇总主窗口、独立查看器窗口与展开的托盘面板——仅在所有界面隐藏、锁屏或系统挂起时暂停状态订阅与探测需求，同时保持被控准入策略不变；Android 端在取消后才迟到返回的 Binder 打开调用会立即关闭文件描述符，前台服务提升被拒或未获确认时以新请求代次按有界退避重试并保留会话标题，关闭最后一个会话后彻底释放所有文件描述符、前台通知与唤醒锁。 | `internal/localapi`、`internal/gui`、`internal/androidhost`、桌面和 Android 真机 |
| 故障切换与主动迁路 | 断线或静默超时（含 QUIC/KCP 单视频流中断及 TCP 延迟控制回包宽限）在 60 秒内经中继或备用网络自动恢复且不重放输入；健康 `move` 会话在出现明显更优路径时平滑迁移。 | `session::tests::a_dropped_session_resumes_without_a_new_login`、`threenode`、`desktop_recovery_after_direct_cut`（`--ignored`） |

## 远程桌面与实时查看器播放

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 软硬件采集与编解码容错 | 被控端完成桌面采集（DXGI/GDI、ScreenCaptureKit、X11 MIT-SHM、Wayland PipeWire）、协商软硬件编码（H.264、HEVC、VP9、AV1、VP8、4:4:4），并在熄屏或硬件编码运行时故障后自动恢复。 | `video::tests`、`soft::tests`、`mf::tests`、`vt::tests`、`va::tests`、`ff::tests`、双机实测 |
| 持续积压下的画面更新（[实时查看器播放](gui.md#实时查看器播放)） | 单屏与多屏在持续 1 帧积压下按序解码参考帧的同时仍规律提交可见位图，合并主线程帧回调，并在流切换期间保持可见 NV12 平面不被提前改写。 | `TestViewerContinuousBacklog`（`KYOKAI_TEST_LONG_SESSION=1` 扩展长测）、`TestViewerFramePosts`、`TestViewerStreamChangeKeepsVisiblePlanes`、`TestViewerPacketReuseAfterBurst` |
| 控制背压、重连清理与 Android 解码容忍 | 恢复隐藏小窗或放大画面在队满时重试画质与刷新且不丢输入；重连清空旧延迟输入并重置恢复计时；Android MediaCodec 偶发空输出不误退软件解码。 | `TestViewerRestoreAfterBackpressure`、`TestViewerRefreshKeepsReferences`、`TestViewerReconnectDrainsInput`、`TestViewerMediaReconnect`、`TestAndroidDecoderStartup` |
| 多显示器、DPI 映射与虚拟视网膜 | 多屏选择、同屏画布、多显示器配置、跨小窗拖拽、坐标缩放及 macOS `CGVirtualDisplay` 虚拟视网膜模式准确工作并在断连时释放资源。 | `input::tests`、`display_mode::tests`、`TestMultiDisplayLayoutEngine`、`TestDesktopMultiDisplayViewAndInput`、`TestViewerRetinaScale`、`TestDisplayProfileAddButtonClickAndEditorDrag` |
| 输入活性与绝不重放 | 反向控制链路停顿时即使持续收到画面也暂停输入；恢复后对齐按下状态，绝不重放过期按键或文本。 | `session::tests`、`input::tests`、双机输入实测 |

## 剪贴板与文件

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 有序剪贴板与焦点生命周期 | 剪贴板文本、图片与文件共享独立有序批量队列且让路于输入与视频；切换焦点、重连或关共享干净取消在途读写与传输；临时密码与私钥复制须经引擎 `clipboard.mine` 确认。 | `session::tests`、`clipboard::tests`、`TestClipboardTypingLateRead`、`TestClipboardTypingOrder`、`TestClipboardHistorySameConnection`、`TestClipboardSlowScreenPoll`、`TestClipboardMobileReadGate`、`TestAndroidClipboardRequestLimit`、`ClipImageReaderTest` |
| 安全剪贴板文件传输 | 接收端落盘前校验全部相对路径与 1,000 项 / 1 GiB 上限，仅写入会话专属隔离目录并在断连时删除；助手文件 I/O 绝不以 `root` 或未模拟 `SYSTEM` 运行。 | `files::tests` |

## 远程服务与 NanoKVM USB

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 回环服务隧道 | SSH（含 SFTP/SCP）、RDP（强制 NLA、`kyokai_core` / `AMediaCodec` H.264）与 VNC / Apple 屏幕共享（`RFB 003.889`、经核验 macOS UDP 媒体）严格运行于显式授权的加密隧道并在关闭时优雅排空。 | `tunnel::tests`、`internal/rdp`、`internal/rfb`、`internal/remotedesk`、`internal/gui` SSH/SFTP 测试 |
| NanoKVM USB | 自动发现采集卡与 CH340 串口配对，支持本机接管与远端 `use-nanokvm` 会话、编码或原始 MJPEG 流及 HID 键鼠转发。 | `kvm::tests`、`live_nanokvm_session`（`KYOKAI_TEST_NANOKVM=1`） |

## 应用生命周期、运行方式与移动控制端

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 默认安全姿态与干净退出 | 默认无自启、无后台服务、无 TUN、无无人值守；退出界面即停止用户引擎并释放会话与资源。 | `scripts/smoke.sh user`、`TestDecideClose` |
| 特权助手与存储迁移 | 切换模式在清空源端前严格核验对端模式相反、构建一致、持久化 `os-store`、设备 ID 与完整公钥指纹；签名更新单次校验后暂存替换；自停用要求连续两次确认安装路径缺失。 | `internal/localapi` `MoveStore` 测试、`internal/helper` 更新与自停用测试、`internal/engine` 切换测试（`TestNativeStoreRoundTrip`、`TestNativeClearFailure`）、实机提权安装卸载测试 |
| 桌面设置 | 设置面板沿用主窗口三键位置，点击面板外侧保留草稿，窄窗可搜索会话设置和旧名称。 | `TestSettingsCaptionPositions`、`TestCompactSettingsDirectory`、`TestSessionSettingsSearch` |
| 移动控制端输入与自适应布局 | 画面重定向、旋转、遮罩浮层与 RDP/VNC 重连向旧目标释放按下键鼠且不重放到新目标；悬浮底栏、侧边栏、预测式返回、折叠屏笔记本模式与后台省电在各尺寸与语言下稳定工作。 | `TestMobileSplitHinge`、`TestSessionNoticeMetadata`、`TestMobileCompactSettingsDrilldownAndSessionOrder`、`TestMobileServiceReconnect`、`TestMobileInputLifetime`、`TestTouchpadRetarget`、`TestMobileDeferredInput`、`TestMobileKeyboardMutualExclusionAndOverlayTouchBlock`、`TestMobileModalAndWideBack`、`TestMobilePredictiveBack`、`TestMobileBackgroundPowerSavingDefault`、`TestMobileTaskRemovedStopsEngineAndSessions` |

## 构建与发布

| 场景 | 契约要求 | 验证方式 |
|---|---|---|
| 跨平台产物与原生核心 | 桌面安装包（Windows x64/ARM64、macOS arm64/x64、Linux x64/arm64）与 16 KB 对齐的 Android arm64 APK 构建通过、ABI 校验通过、匹配 `SHA256SUMS.txt` 并随附 `LICENSE`、`THIRD_PARTY_NOTICES.md` 与 `RUST_LICENSES.txt`。 | `ci.yml`、`release.yml`、`TestRealLibrary`、`TestManifestMatches`、`zipalign -c -P 16 4` |

## 双机端到端验收场景

由于单机桌面上注入的输入事件会回传给自身，完整远程桌面端到端验收须在两台电脑（A 为控制端，B 为被控端）上进行：

1. A 与 B 通过 **EasyTier MyGo 组网助手**共享同一网络，或加入同一标准 EasyTier 网络（或 B 开启**接受地址直接连接**）。
2. B 在主页显示其持久化设备 ID 与临时（或固定）密码。
3. A 仅凭 B 的设备 ID 与密码发起连接（无需手填 IP），确认协商为混合后量子加密。
4. A 查看 B 的桌面画面并操作鼠标与键盘（含快捷键与剪贴板同步），并按需打开 SSH/RDP/VNC 隧道。
5. 关闭会话或退出 Kyokai 后，双方会话有序断开，用户态网络停止，所有采集、编码与输入钩子彻底释放。
