# Translation guide

## 1. Scope

`doc/en-us/` is the authoritative English documentation tree and `doc/zh-cn/` is its full Simplified Chinese mirror. User-interface strings live separately in the ARB localization catalogs (`locales/*.json`: English, Simplified Chinese, Traditional Chinese, and Japanese).

## 2. Structural parity

Every language directory under `doc/` must contain the exact same Markdown files, with the exact same heading count, table row count, and byte-identical fenced code blocks. `go run ./tools/checkdocs` enforces this automatically in local verification and CI.

## 3. Never translated

Source code, CLI commands, file paths, TOML/JSON keys, Go/Rust package and symbol identifiers, version numbers, permission names (`view-screen`, `control-input`, …), protocol feature tokens (`pq-kem`, `multi-display`, …), product names (`Kyokai`, `EasyTier`, `MyGo`, `RustDesk`, `NanoKVM`, `Ghostty`), and cryptographic protocol names (`Noise`, `OPAQUE`, `ML-KEM-1024`, `ML-DSA-65`) always stay in their original form.

## 4. Style

Write clear, concise, idiomatic prose aimed at users and developers rather than word-for-word literal translations. Chinese text uses standard full-width punctuation, adding spaces around inline Latin words or numbers where it improves readability.

## 5. Glossary

| English | 简体中文 |
|---|---|
| user guide | 用户指南 |
| controller | 控制端 |
| host | 被控端 |
| Device ID | 设备 ID |
| temporary password | 临时密码 |
| permanent password | 固定密码 |
| trusted device | 受信任设备 |
| known host | 已知主机（已知设备） |
| friendly name | 别名（友好名称） |
| centered column | 居中内容列 |
| run mode | 运行方式 |
| No privileges | 免授权 |
| Follow Kyokai / Follow GUI | 随界面 |
| Background service | 后台服务 |
| privileged helper | 特权助手 |
| parked engine / session agent | 驻留引擎 / 会话代理 |
| active seat / restricted token | 活动座席 / 受限令牌 |
| operator | 操作者（operator） |
| engine | 引擎 |
| vendor logo | 厂商标志 |
| permission | 权限 |
| approval | 批准 |
| take over | 接管 |
| placeholder (picture) | 占位画面 |
| recovery (of the picture) | 画面恢复 |
| Save logs | 保存日志 |
| silent encoder | 无输出的编码器 |
| Screen Recording / Accessibility (macOS) | 屏幕录制 / 辅助功能 |
| emergency stop | 紧急停止 |
| input lease | 输入租约 |
| unattended access | 无人值守访问 |
| Passwords and keys / Ways to sign in / Connect without asking | 密码与密钥 / 登录方式 / 无需确认即可连接 |
| Permissions without confirmation / Session controls / Release mouse and keyboard | 无需确认的权限 / 会话控制 / 释放鼠标和键盘 |
| connection (to a device) | 连接 |
| public key fingerprint | 公钥指纹 |
| build key | 构建键 |
| network name / network secret | 网络名称 / 网络密钥 |
| server address | 服务器地址 |
| EasyTier node | EasyTier 节点 |
| data plane | 数据面 |
| hole punching | 打洞 |
| relay | 中继 |
| session | 会话 |
| host confirmation | 被控端确认 |
| admission | 准入 |
| password grants | 密码授予的权限 |
| pinned key | 固定的密钥 |
| rate limit | 速率限制 |
| Copy files (the `files` permission) | 复制文件 |
| temporary folder | 临时文件夹 |
| impersonate (a user) | 模拟（用户身份） |
| local API | 本地 API |
| lifeline | 生命线 |
| state directory | 状态目录 |
| secrets store | 机密存储 |
| keyboard mode (Map / Translate / Legacy) | 键盘模式（映射 / 翻译 / 传统） |
| scan code | 扫描码 |
| spike | 可行性验证（spike） |
| software codec | 软件编解码器 |
| full colour (4:4:4) | 全彩（4:4:4） |
| key frame | 关键帧 |
| tile (HEVC picture partition) | 图块 |
| patent grant | 专利授权 |
| codec choice / codec offer | 编码选择 / 编码清单 |
| frame acknowledgement | 帧确认 |
| Swap Ctrl and Cmd | 交换 Ctrl 与 Cmd |
| Sound (the host's, in the viewer) | 声音 |
| Hear sound (permission) / Sound to share | 听到声音 / 共享的声音 |
| jitter buffer | 抖动缓冲 |
| Connect by address / Accept connections by address / Accepted from | 按地址连接 / 接受地址直接连接 / 接受来自 |
| Networks / Add a network / Join (a network) / Not joined | 网络 / 添加网络 / 加入 / 未加入 |
| Name shown here (a network's) | 在此显示的名称 |
| No logs | 完全无日志 |
| Protected mode | 保护模式 |
| Rename… (a name shown only on this device) | 重命名…（只在本机显示的名称） |
| event tap (macOS) | 事件监听 |
| in hardware / in software (an encoder, a decoder) | 硬件 / 软件 |
| direct (path) | 直连 |
| listener | 监听 |
| parameter set (H.264, HEVC) | 参数集 |
| media engine (Apple silicon) | 媒体引擎 |
| General / Sessions and input / Access / Security & privacy / Run mode / About & updates (Settings pages) | 常规 / 会话与输入 / 访问 / 安全与隐私 / 运行方式 / 关于与更新（设置的页面） |
| Install updates automatically / Never / When the computer is idle / Every day at (About & updates) | 自动安装更新 / 从不 / 电脑空闲时 / 每天定时 |
| Runs on / Kyokai Network (built in) / EasyTier options / other devices cannot reach this one (Network) | 运行于 / Kyokai 网络（内置） / EasyTier 选项 / 其他设备无法连到这台电脑 |
| Fit / Original size (the viewer) | 适应窗口 / 原始大小 |
| command line / exit code | 命令行 / 退出码 |
| clipboard history / Share the clipboard with this device | 剪贴板历史 / 与这台设备共享剪贴板 |
| (the pane) in front | （小窗）位于前台 |
| pane / pane header / group (panes split together) | 小窗 / 小窗标题栏 / 分组（分屏在一起的小窗） |
| sidebar / rail (the sidebar hidden to its icons) | 侧边栏 / 图标栏（隐藏后只剩图标的侧边栏） |
| Settings sheet / a window of its own | 设置面板 / 独立窗口 |
| Open in a window of its own / Back to the main window / hide the sidebar altogether | 在独立窗口中打开 / 收回主窗口 / 完全收起侧边栏 |
| Show in my networks (the friendly name, before any login) | 在我的网络中显示 |
| files panel / Files / Transfers / Settings (an SSH pane's) | 文件面板 / 文件 / 传输 / 设置 |
| transfer / Replace / Keep both / Skip (a name taken) | 传输 / 替换 / 保留两者 / 跳过 |
| Terminal look / SSH terminal (Settings) / Default (…) / Use the defaults for all / preview | 终端外观 / SSH 终端 / 默认（…） / 全部恢复默认 / 预览 |
| find bar (the terminal's) | 查找栏 |
| Search settings / How it works (the ⓘ beside a setting) | 搜索设置 / 工作原理 |
| tile (a permission a password grants) / Manage (the keys) | 图块 / 管理 |
| In use / Switch (a run mode) | 使用中 / 切换 |
| Split right / Split down / Maximize, Restore (a pane) | 向右分屏 / 向下分屏 / 最大化、还原（小窗） |
| Swap places (a pane dropped on another of its group) | 交换位置（放到同一分组另一个小窗上的小窗） |
| + picker / On its own / Beside current / Open a device… | + 选择器 / 单独打开 / 在当前小窗旁 / 打开设备… |
| search (the palette, Ctrl+K) / Open panes / Actions | 搜索（面板，Ctrl+K） / 已打开的小窗 / 操作 |
| … isn't available (a kind a device does not offer) | …不可用 |
| window buttons (drawn on Windows) / snap layouts | 窗口按钮（Windows 上自绘） / 贴靠布局 |
| appearance: follow the system / light / dark | 外观：跟随系统 / 浅色 / 深色 |
| accent (colour) / muted text / tint (a colour under another) / focus ring / contrast | 强调色 / 次要文字 / 底色 / 焦点环 / 对比度 |
| toolbar (the viewer's) / Hide controls / Show controls | 控制栏 / 收起控制栏 / 展开控制栏 |
| grip / handle (the folded toolbar) | 拖动柄 / 把手 |
| feature token (protocol) | 标记 |
| sign-in key / keys that can connect | 登录密钥 / 可连接的密钥 |
| saved passwords and keys | 已保存的密码与密钥 |
| tunnel (to a service) | 隧道 |
| status watcher / see this computer's status | 状态查看者 / 查看本机状态 |
| Remote Desktop (RDP) / Screen Sharing (VNC) | 远程桌面（RDP） / 屏幕共享（VNC） |
| capture card / serial port (NanoKVM USB) | 采集卡 / 串口 |
| the wired computer (behind a NanoKVM USB) | 有线连接的电脑 |
| Raw (codec) | 原始 |
| input paused (the path chip: Paused) | 输入已暂停（路径胶囊中：已暂停） |
| path chip: Direct / Relay / IP / T/O | 路径胶囊：直连 / 中继 / IP / 超时 |
| input method / composition (IME) | 输入法 / 输入组合 |
| keyboard grab / the grab steps aside | 键盘抓取 / 抓取让开 |
| seat grab (GTK) / keyboard-shortcuts inhibitor (Wayland) | 座席抓取（GTK） / 键盘快捷键抑制器（Wayland） |
| the keyboard follows the pointer | 键盘跟随指针 |
| renew the grab / a key got past the grab / the keyboard dots | 重新持有抓取 / 按键绕过抓取 / 键盘状态点 |
| secure keyboard entry (Terminal) / Secure Event Input (macOS) | 安全键盘输入（终端） / Secure Event Input（macOS，不翻译） |
| slow path / the session's writer | 慢速路径 / 会话的写入器 |
| wake (a display) | 唤醒（显示器） |
| loading indicator | 加载指示器 |
| proof (with a sign-in key) | 证明 |
| sample (of a host's status) / lease (on watching it) | 采样 / 租约 |
| saved sign-in (of a service) | 保存的登录信息 |
| Your keys / Generate a key / Import a key / Generate a pair | 你的密钥 / 生成密钥 / 导入密钥 / 生成密钥对 |
| passphrase (of a key) | 口令 |
| service pane / Sign in / Trust the new key | 服务小窗 / 登录 / 信任新密钥 |
| live status / sparkline / Getting its status… | 实时状态 / 走势线 / 正在获取状态… |
| watch lease (Home's status watch) | 查看租约 |
| slow pace / usual pace (a status watch's `pace`) | 慢速 / 常速 |
| first-run tour / Show the tour again / Skip | 首次运行引导 / 重看引导 / 跳过 |
| Keep it awake (the tour's step) | 保持唤醒 |
| dummy plug (display emulator) / virtual display driver | 诱骗器（显示器诱骗器、假负载） / 虚拟显示驱动 |
| dot history / a host's status (its pane) | 点阵历史 / 状态（其小窗） |
| Open as (Home's Connect) | 打开为 |
| Others in my networks / In your networks | 我的网络中的其他设备 / 在你的网络中 |
| Disconnect and close / Disconnect and quit | 断开并关闭 / 断开并退出 |
| route (to a device) / Addresses… | 路径 / 地址… |
| one-way route / Restart network and reconnect | 单向路由 / 重启网络并重新连接 |
| Auto (route choice) | 自动 |
| happy eyeballs | 快速回退并行连接（happy eyeballs） |
| sign-in method (Key, Password only, User name and password, No sign-in, On the remote screen) | 登录方式（密钥、仅密码、用户名和密码、无需登录、在远程屏幕上） |
| Ports of this computer's services | 本机服务的端口 |
| Resolution / Native / Auto (the viewer's resolution choice) | 分辨率 / 原生 / 自动 |
| frame window (frames sent ahead of acknowledgements) | 窗口 |
| decode rate (the viewer's) | 解码速率 |
| switching paths / silent (a path) / drop a direct link | 切换路径 / 静默 / 断开直连 |
| move (a session or tunnel to another connection) | 迁移 |
| congestion control / retransmission timeout | 拥塞控制 / 重传超时 |
| control round trip / frame budget | 控制消息往返 / 帧预算 |
| failover / Faster / Balanced / Sharper | 故障切换 / 更流畅 / 均衡 / 更清晰 |
| forward error correction / selective acknowledgement / random loss | 前向纠错 / 选择性确认 / 随机丢包 |
| Connect directly / Not now / on your network (the LAN offer) | 直接连接 / 暂不 / 在你的网络中 |
| corners at the window's (a pane's corner meeting the window's) | 与窗口相接的圆角 |
| post-quantum encryption / Require post-quantum encryption | 后量子加密 / 强制使用后量子加密 |
| Legacy encryption (classical-only session) | 传统加密 |
| Post-quantum fingerprint | 后量子指纹 |
| All displays / Select & arrange displays… | 全部显示器 / 选择与排布显示器… |
| Host layout / Side by side / Stacked / Grid | 跟随被控端 / 横向并排 / 纵向堆叠 / 网格 |
| Navigation layout / Sidebar / Top tabs | 导航布局 / 侧边栏 / 顶栏选项卡 |
| Relative mouse (3D games) | 相对鼠标（3D 游戏） |
| Session transport (Auto / QUIC / KCP / TCP) | 会话传输（自动 / QUIC / KCP / TCP） |
| Packet loss protection (Auto / On / Off) | 丢包保护（自动 / 开启 / 关闭） |
| Tail Loss Probe | 尾包丢失探测 |
| Multi-display layouts / Layout | 多显示器配置 / 配置 |
| quick panel (tray flyout) | 快捷面板 |
| Allow gaps between displays | 允许显示器之间分开（留空隙） |
| Beside the main window / Where they were last time | 在主窗口旁 / 上次用此配置时的位置 |
| Scale the display's area / Keep the area, fit the picture | 按比例缩放显示器窗格 / 保持窗格大小，内容适应（Fit） |
| Foldable Laptop Mode | 折叠屏笔记本模式 |
| Virtual Retina display / Dynamic resize | 虚拟视网膜显示器 / 动态调整分辨率 |
| Device ID (4×4 `NodeID`) / Legacy 1.5 Device ID | 设备 ID（4×4 `NodeID`） / 旧版兼容 ID |
| in-place ID promotion (`promoted_ids`) | 原位自动升级（`promoted_ids`） |
| EasyTier MyGo App Network Assistant | EasyTier MyGo 组网助手 |
| Connect via EasyTier MyGo App Network Assistant | 通过 EasyTier MyGo 组网助手接入 |
| Network scope / delegated path | 网络作用域 / 委托路径 |
| Listener receipt / suspension / wake | 监听回执 / 挂起 / 唤醒 |
| Shared networks | 共享网络 |
| No-system-VPN coexistence mode (Android) | 无系统 VPN 协同模式（Android） |
| Managed by EasyTier MyGo (`delegated_to_assistant`) | 已由 EasyTier MyGo 接管（`delegated_to_assistant`） |
| Broadcast standalone hostname to Kyokai 1.5 clients / Legacy 1.5 broadcast | 向旧版 1.5 客户端广播独立主机名 / 旧版兼容广播中 |
| standby wake lease / on-demand standby | 待机唤醒租约 / 按需待机 |
| App Network Assistant | App 组网助手 |
| navigation island / side rail | 导航岛 / 侧边导航栏 |
| predictive back | 预测式返回 |
| bounded recovery | 有限恢复 |
| trust anchor / peer credentials | 信任锚点 / 对端凭据 |
| Function Explanation Layer | 函数说明层 |

## 6. Review checklist

- Same files, headings, table rows, and byte-identical fenced code blocks in every language tree.
- Glossary terms used consistently.
- Relative links and section anchors resolve in every tree.
