# 验收

规格中的必测场景（§26）与双机验收场景（§27），逐项列出现状与证据。**已验证**表示真实运行过，记录在
[platform-notes.md](platform-notes.md)；**已测试**表示只有自动化测试；**已实现**表示已实现但尚未运行；**未完成**表示尚未做。

## 查看器长会话回归检查

**已测试**，平台为 Windows ARM64 和 WSL 下的 Debian ARM64，Linux 启用 Go 竞态检测。[查看器](gui.md#实时查看器播放)测试使用隔离的 Go 时钟、本地解码库、生成的 16 × 16 VP8 画面及无窗口 MyGo 渲染器。主机延迟字段固定为 8 毫秒。测试隔离了可能导致播放卡顿的本地问题，未取得反馈会话的网络、硬件和编码信息。

| 场景 | 修复前 | 修复后 | 回归测试 |
|---|---|---|---|
| 队列始终多等一帧，每秒 25 帧，模拟 30 分钟，分别测试单屏路径和多屏中的一个画面 | 每条路径 45,000 帧期间位图未更新，计入最后排空时最长间隔为 1,800.04 秒。 | 积压时每条路径更新 15,000 次，最长间隔 120 毫秒。排空时末帧也正常显示。 | `TestViewerContinuousBacklog`，设置 `KYOKAI_TEST_LONG_SESSION=1` |
| 主线程暂缓处理 1,200 次画面通知 | 排队 1,200 个回调 | 一个回调绘制最新像素并更新统计，后续帧也能绘制。 | `TestViewerFramePosts` |
| 位图更新前切换视频流 | 屏幕上的亮度样本提前从 130 变成 40。 | 两条路径均在提交新画面前保持原 NV12 数据不变。 | `TestViewerStreamChangeKeepsVisiblePlanes` |
| 音频突发后有 50 个空闲缓冲区，随后交替接收 50 个大包及若干小包 | 扩容 50 次，空闲缓冲容量 52,428,800 字节 | 扩容 1 次，空闲缓冲容量 1,073,664 字节。另验证 32 MiB 空闲容量上限。 | `TestViewerPacketReuseAfterBurst` |
| 控制队列已满时将标签页从每秒 2 帧恢复到 60 帧 | 模拟 30 秒内没有发出恢复帧率或请求关键帧的消息 | 两种消息各一次，256 个文本事件及一次延迟松键按顺序送达。刷新请求受阻时仍能解码有效的依赖帧。 | `TestViewerRestoreAfterBackpressure`、`TestViewerRefreshKeepsReferences` |
| 两次内存连接之间的重连与恢复 | 延迟输入跨连接误发，第二次连接沿用旧计时，首个错误恢复请求晚发一秒。 | 新写入端只收到新输入。两次连接均在解码错误后立即请求关键帧，等关键帧到达后恢复。 | `TestViewerReconnectDrainsInput`、`TestViewerMediaReconnect` |
| Android 解码器的 Go 计时逻辑 | 成功输出 118 幅画面后，一次没有输出就触发软件解码回退。 | 单次没有输出时保持当前解码器，启动和后续运行期间持续没有输出仍可回退。 | `TestAndroidDecoderStartup` |

长时测试测量受控到帧条件下的位图更新。物理刷新率、真实桌面吞吐量及进程总内存不在测量范围内。默认测试模拟 10 秒。原生测试需要已构建的解码库。Android 仅验证 Go 计时逻辑。

## 剪贴板任务生命周期检查

**已测试**，使用隔离的 Go 时钟、剪贴板服务替身、内存输入流和无窗口视图。Windows ARM64 与 WSL 下的 Debian ARM64 均通过 32 个定向 GUI 测试。Windows 关闭 Cgo 后连续通过三轮，Debian 启用 Go 竞态检测后连续通过三轮。

| 场景 | 修复前 | 修复后 | 回归测试 |
|---|---|---|---|
| 剪贴板读取期间停止、更换连接、在同一套接字上恢复、离开小窗后返回或开始另一次粘贴 | 每种情况都会排入一个过期文本包。 | 过期包为零。700 字节粘贴分成三个 UTF-8 片段按序到达。延迟的松键先于下一次粘贴送达。 | `TestClipboardTypingLateRead`、`TestClipboardTypingOrder`、`TestClipboardTypingDeferredRelease`、`TestClipboardScreenTypingLifetime` |
| 历史更新跨越重连，或授权短暂从文本变为仅文件 | 新旧两条同时出现。 | 只出现新条目。清空历史时待处理工作也失效。 | `TestClipboardHistorySameConnection`、`TestClipboardHistoryGrantAndClear` |
| 远程桌面或 VNC 的 450 毫秒轮询与远端新复制或重新聚焦重叠 | 旧本地文本被发回对端，两次读取可并发执行。 | 同时只读一次。连续 32 个聚焦事件仅触发一次补读。写入受阻期间到达的 130 项中，仅处理在途项与最后一个待写项。 | `TestClipboardSlowScreenPoll`、`TestClipboardScreenWriteBurst` |
| Android 前台同步及复制标记 | 后台和无授权小窗均读取两种格式。发送失败后无法重试。主机写入与读取重叠时产生两次多余提交。 | 无越权读取或多余提交。文本和图片失败后均能重试。迟到的读取与确认不能更新新会话的剪贴板标记。 | `TestClipboardMobileReadGate`、`TestClipboardMobileMarkers`、`TestClipboardMobileWriteWins`、`TestClipboardMobileReadCoalesces`、`TestClipboardMobileCancelledRead` |

这些检查覆盖 Go 回调，未操作 Android 原生剪贴板、已安装的服务、真实桌面或真实 RDP、VNC 对端。已经交给操作系统或传输层的操作仍可能完成。

`TestAndroidClipboardRequestLimit` 使用临时套接字及真实本地 API 编码器和服务端。Base64 编码前为 786,387 字节时能分发，
再加一字节就不会进入处理器。16 项 Kotlin/JVM 合成用例连续三轮通过，生产源码通过 SDK 36 编译。
Android 真实提供方权限、系统编解码器行为、峰值内存和跨设备粘贴仍待实测。独立的双桌面测试与边界见[平台说明](platform-notes.md)。

## 1.4.5 Rev 4 回归检查（2026-12-19）

Windows ARM64 关闭 CGO，WSL 下的 Debian ARM64 使用 `-race` 和 Xvfb。两端各通过一轮 61 个定向 GUI 测试，表中前三行的六个测试在两端另各连续通过三轮。第四行列出同一组中的子测试。计数均不含子测试。MyGo 挂载实际视图，模拟 Android 回调，使用记录输入的桌面客户端替身。原生库、本地进程及网络的独立实测见[平台说明](platform-notes.md)。下文历史双机结果保留原有范围。

| 复现的失败 | 修复后的行为 | 自动化证据 |
|---|---|---|
| 标签页沿用宽度为零的输入目标。在宽 400 点的画面上移动 100 点，光标到达 1.000。 | 两块触控板均绑定到新画面。主触控板将光标从 0.50 移到约 0.75，键盘触控板再将其移回约 0.50。 | `TestMobileCompactSettingsDrilldownAndSessionOrder` |
| RDP 或 VNC 重连后，全部指针事件发给旧客户端，旧键的松开事件发给新客户端。旋转后再遮挡会漏发松键。中间修复曾在构建视图时写入键盘信号。 | 新画面在监听回调中释放旧客户端持有的输入。旧回调不能发送手势或清除新处理器。两个客户端各自收到配对的按下和松开事件。 | `TestMobileServiceReconnect`、`TestMobileInputLifetime`、`TestMobileKeyboardMutualExclusionAndOverlayTouchBlock` |
| 轻点后在下一个目标上松开，取消一根手指会触发右键。 | 重置只向原目标释放一次按键。另将已排队的松开、滚动和按键连发回调延迟到目标切换或键盘关闭后执行，确认不会误发。 | `TestTouchpadRetarget`、`TestMobileDeferredInput` |
| 无原生触控桥时，遮挡画面或更换 RDP、VNC 客户端会使右键一直处于按下状态。 | MyGo 指针事件也使用同一份按键记录。原客户端收到一次松开事件，迟到的松开事件不影响新客户端。 | `TestMobileInputLifetime/localMouse`、`TestMobileInputLifetime/localDirect`、`TestMobileServiceReconnect/rdp/local`、`TestMobileServiceReconnect/vnc/local` |
| 身份信息不完整或仅存内存仍允许清理。偏好写入失败后丢失重试，服务错误未报告，自动更新与模式切换重叠。 | 要求身份已持久化，保留待重试的写入，同时报告两处失败并串行处理切换。 | `TestCleanupNeedsDurableIdentity`、`TestModeSaveRetry`、`TestModeFinish`、`TestModeUpdateExclusion` |
| 切换后仍接受旧状态或密码回复。已取消的探测仍尝试启动旧引擎，状态流中断后仍显示已连接。 | 将状态和凭据绑定到当前连接与身份，密码重新生成后作废迟到回复，状态流丢失时立即标记断开。 | `TestModeHandoff`、`TestModeCredentialScope`、`TestModeDelayedReveal`、`TestCancelledModeStart`、`TestModeStreamDrop` |
| 较慢的保存覆盖显示设置，空闲写入协程仍在阻塞。 | 串行写入，保留最新显示选项，空闲时退出写入协程。 | `TestServiceViewerWriteOrder`、`TestIdlePrefsWriter`、`TestPrefsWriter` |
| 启动时误删无关缓存文件。输入法或铰链使导航留白出错。竖向折叠误开笔记本模式键盘，调色板残缺时文字难以辨认。 | 清理限定在应用缓存内，按方向和键盘可见性布局，补齐可读的回退颜色。 | `TestMobileCacheScope`、`TestMobileAdaptiveInsets`、`TestMobileVerticalFold`、`TestMobilePartialPalette` |
| 返回键无法退出分栏选择和编辑器，隐藏时收到状态更新造成多次重绘。 | 优先关闭最上层界面，回到前台时仅按最新状态刷新一次。取消返回预览后仍能输入。 | `TestMobileModalAndWideBack`、`TestMobilePredictiveBack`、`TestMobileHiddenStatus` |
| 两次相隔较久的托盘点击被当成双击，切换标签页时控件键冲突，闲置时提示不消失。 | 按实际间隔区分点击，为各标签页分配独立控件键，提示无需用户输入即可到期消失。 | `TestTrayClickRouter`、`TestTabSwitchDrawsControlsInTabAtOnce`、`TestToastExpiresWhileIdle` |

另覆盖只读输入、Ctrl 与 Command 互换、鼠标松开时按键掩码为空、导航、退至后台、返回前台和关闭标签页。扩展的四项检查覆盖 Android 多屏输入定位、缩放画面的指针坐标、移动事件合并和队列满时保留松开事件。本轮未涉及 Android 实体键盘、真实 RDP 或 VNC 服务器、双机输入、特权安装或原生 macOS 会话。

## 设备身份

| 场景 | 状态 | 证据 |
|---|---|---|
| 设备 ID 在应用重启后保持不变 | 已验证（Windows） | 平台说明：机密、应用（ARM64 安装包） |
| 设备 ID 在 EasyTier 重连后保持不变 | 已验证（Windows） | 平台说明：远程 x64 虚拟机（节点重启后会话恢复） |
| 网络地址变化时设备 ID 不变 | 已验证（Windows） | 平台说明：监听重新绑定；ID 只由设备密钥得出 |
| 可从备份安全恢复身份 | 已验证（Windows） | 平台说明：身份备份；`a_backup_restores_the_same_identity_and_only_with_its_passphrase` |
| 拒绝加密身份不匹配 | 已测试 | `a_changed_host_key_is_refused` |

## 认证

| 场景 | 状态 | 证据 |
|---|---|---|
| 临时密码可用 | 已验证（Windows） | 平台说明：会话 |
| 刷新临时密码后旧密码失效 | 已验证（Windows） | 平台说明：引擎（`smoke.sh user` 会重新生成）；旧记录在内存中被替换 |
| 固定密码可用 | 已验证（Windows） | 平台说明：会话 |
| 临时密码与固定密码可分别启用 | 已测试 | 两个 OPAQUE 槽位；`connect_without_asking_and_the_accepted_passwords_decide_admission` |
| 拒绝错误密码 | 已验证（Windows） | 平台说明：会话；`refusals_are_named` |
| 多次失败会被限速 | 已测试 | `an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff` |
| 可撤销受信任设备 | 已测试 | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## EasyTier 网络

| 场景 | 状态 | 证据 |
|---|---|---|
| 两台设备加入标准 EasyTier 网络 | 已验证（Windows ↔ Windows） | 平台说明：引擎中的 EasyTier、远程 x64 虚拟机 |
| 只需要标准 EasyTier 设置 | 已验证 | 服务器地址、网络名称与密钥（[networking.md](networking.md)） |
| 无需 IP 地址即可解析设备 ID | 已验证 | 平台说明：会话、远程 x64 虚拟机 |
| 无 TUN 连接 | 已验证（Windows） | 平台说明：S1 EasyTier 试验、防火墙提示 |
| 动态地址不影响身份 | 已验证（Windows） | 平台说明：监听重新绑定 |
| 网络中断得到妥善处理 | 已验证（Windows） | 平台说明：远程 x64 虚拟机；`a_dropped_session_resumes_without_a_new_login` |
| 同时加入多个网络，设备 ID 相同 | 已验证（macOS，同一台 Mac 上的两个引擎） | 平台说明：0.3.2；会话通过另一个已加入的网络恢复 |

## 远程桌面

| 场景 | 状态 | 证据 |
|---|---|---|
| 查看远程屏幕 | 已验证（Windows） | 平台说明：虚拟机的真实桌面、屏幕视频 |
| 鼠标控制 | 已验证（Windows） | 平台说明：助手（在 UAC 安全桌面上的一次点击） |
| 键盘控制 | 已验证（Windows） | 平台说明：在 Windows 11 记事本中输入 |
| 多显示器选择 | 已验证（Windows 虚拟机） | 平台说明：显示器 |
| DPI 坐标映射 | 已测试 | 虚拟桌面上的输入映射测试；尚未试过混合 DPI |
| 断开时释放资源 | 已测试 | 按住的键与按钮被松开，采集与编码器随会话释放 |
| 显示器变黑后画面恢复 | 已测试 | 平台说明：黑屏时的编码器、显示器变黑后没有画面、连接到黑屏的显示器（Windows 无授权模式；Helper 模式与 Mac mini 被控端待做） |

## 授权与安全

| 场景 | 状态 | 证据 |
|---|---|---|
| 确认只授予所请求的权限 | 已测试 | `confirmations_grant_only_what_was_asked_and_flag_new_keys` |
| 撤销后停止未授权的访问 | 已测试 | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## 应用生命周期

| 场景 | 状态 | 证据 |
|---|---|---|
| 默认不注册自动启动 | 已验证（Windows） | 平台说明：应用（ARM64 安装包） |
| 默认不安装特权服务 | 已验证（Windows） | 助手只在要求时安装，并弹出一次管理员提示 |
| 退出时停止网络 | 已验证（Windows） | 平台说明：应用（结束图形界面即结束引擎） |
| 不会残留常驻网络守护进程 | 已验证（Windows） | 平台说明：助手（卸载后不留任何东西） |
| 显示配置路径 | 已验证（Windows） | 关于 → 诊断（数据与日志文件夹） |
| 在托盘中启动时没有窗口 | 已测试 | 平台说明：登录时的白色窗口（主窗口只在显示时存在；真实登录待做） |

## 构建与发布

| 场景 | 状态 | 证据 |
|---|---|---|
| 每个平台都能构建 | 已验证 | 本地 Windows ARM64 与 x64；CI 上的 macOS Apple 芯片与 Intel |
| Rust 原生库可以加载 | 已验证 | Windows 与 macOS CI 上的 ABI 冒烟测试 |
| 图形界面与打包的核心库配合工作 | 已验证（Windows） | 平台说明：应用（ARM64 与 x64 安装包） |
| CI 产物是真实的安装包 | 已验证（Windows x64） | 平台说明：远程 x64 虚拟机（CI 构建的安装程序） |
| 发布校验和一致 | 已验证（0.1.0） | 下载的 `Kyokai.Setup.0.1.0.arm64.exe` 与 `SHA256SUMS.txt` 一致；0.1.0 中安装程序以带空格的文件名列出，之后的版本使用 GitHub 提供的文件名 |
| 报告缺少签名 | 已验证 | 未签名的构建会被标注；助手在没有提示的情况下拒绝未签名的更新 |
| README 致谢 | 已完成 | README 的致谢部分 |
| 第三方义务 | 已完成 | [third-party.md](third-party.md)、`THIRD_PARTY_NOTICES.md`、`RUST_LICENSES.txt` |

## 双机验收（§27）

| 步骤 | 状态 | 证据 |
|---|---|---|
| 1 在标准服务器上设置网络 | 已验证（Windows ↔ Windows 虚拟机） | 平台说明：远程 x64 虚拟机 |
| 2 B 显示设备 ID 与密码 | 已验证 | 主页 |
| 3 A 用设备 ID 与密码连接，无需 IP 地址 | 已验证 | 平台说明：远程 x64 虚拟机 |
| 4 远程桌面控制 | 已验证 | 平台说明：虚拟机的真实桌面 |
| 5 退出时结束会话与网络，并释放资源 | 已验证（Windows） | 平台说明：应用 |

macOS：采集、输入与助手已在一台 Mac 上运行（[platform-notes.md](platform-notes.md) 的“macOS”）；清单的其余部分等待 Mac 测试的剩余部分。
