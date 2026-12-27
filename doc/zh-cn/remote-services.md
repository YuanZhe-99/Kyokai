# 远程服务

控制端可通过 Kyokai 加密会话承载的隧道直达被控端回环地址上的 **SSH**、**远程桌面（RDP）** 或 **VNC / Apple 屏幕共享**服务，无需在被控端对外开放任何端口。被控端亦可共享通过 **Sipeed NanoKVM USB** 有线连接的另一台电脑（[NanoKVM USB](#nanokvm-usb)）。

## 支持的服务

| 服务 | 所需权限 | 被控端默认回环端口 |
|---|---|---|
| `ssh` | `use-ssh` | `22` |
| `rdp` | `use-rdp` | `3389` |
| `vnc` | `use-vnc` | `5900` |

被控端依次连接 `127.0.0.1` 与 `::1` 上的默认端口或用户在**设置 › 访问 › 本机服务的端口**中自定义的端口（`access.settings` `service_ports`，在 `status` 中回传）。控制端仅按服务名请求，无法指定任意 TCP 端口。Kyokai 从不修改系统服务配置，由被控端用户自行启用 OpenSSH/远程登录、RDP 或 VNC/屏幕共享；主页卡片会自动展示在这些端口上监听的服务。

## 准入

每个服务拥有独立权限（[identity-and-access.md](identity-and-access.md)），在**无需确认的权限**下默认关闭。勾选后凭有效密码或授权密钥可直接放行（含无人值守主机）；未勾选时向被控端用户弹窗显示具体服务名（无人值守时返回 `absent`）。

仅当被控端在 3 秒内成功连上本地服务时才放行隧道（不通返回 `service-down`）。被控端在 4 个桌面会话之外最多支持 **8 条并发隧道**（超出返回 `busy`），每条隧道均保持被控端唤醒并列在**已连接到此设备**中。双方支持 `move` 时，隧道在断网或切路后可在 60 秒内无缝续传，期间被控端保持本地服务套接字不断开并重传未确认字节（[protocol.md](protocol.md)、[networking.md](networking.md#切换路径)）。

## 隧道机制

每条隧道运行在独立会话内（`0x05` 流帧，双向 32 × 64 KiB 有界缓冲背压，60 秒静默超时）。特权助手仅原样转发隧道字节而不做任何解析。

- **优雅取消与排空**：本地关闭隧道可立即打断阻塞写入并释放读取器；本地服务读取端结束后允许最多 500 ms 排空待发队列（同样适用于承载 SFTP 的 SSH 连接）；RDP 与 VNC 关闭前给予 1 秒刷出收尾报文，提前关闭 VNC 也会立即释放已协商媒体流并停止 UDP 读取。
- **经核验的 macOS VNC UDP 媒体**：仅在 macOS 被控端处理 `use-vnc` 隧道时，桥接器在观察到 TCP 上的 Apple 屏幕共享 `RFB 003.889\n` 握手问候且核验目标 UDP 端口确由 Apple 媒体守护进程（`avconferenced`、`ScreensharingAgent` 或 `screensharingd`）持有后，才启用用于 Apple 高性能屏幕共享的本地 UDP 转发（`tunnel::bridge_vnc_udp_verified`，线缆 `0x07` 帧 / 本地 API 包 `18`）。未通过核验一律失效关闭（不影响常规 TCP RFB 画面），通道数限 2 个、端口限 `>= 1024`、报文长度受限；非 macOS 被控端永不开放 VNC UDP 中继。
- **本地 API 与命令行**：图形界面通过 `tunnel.open`（90 秒准入超时，包 `14` 传字节流、包 `18` 传 VNC UDP，`localapi.Client.Tunnel` 封装为 `net.Conn`）打开隧道。命令行支持映射到本地监听端口（`--listen PORT`）或通过标准输入输出对接 OpenSSH `ProxyCommand`：

```bash
ssh -o ProxyCommand="kyokai-svc ctl tunnel --device e4a91c087b3d2f10 --service ssh" me@kyokai
```

## 保存的登录信息

控制端将各服务的登录信息加密保存在 `secrets.bin` 的 `saved.<设备 ID>` 下（与 Kyokai 密码和密钥并存）：SSH 用户名、认证方式、密码或密钥及首次固定的服务器主机密钥；RDP 用户名、域与密码；VNC 用户名与密码。

| 请求 | 行为 |
|---|---|
| `credentials.set`（`{device_id, service, credentials}`） | 更新服务登录信息（`method`：`key`、`password`、`account` 或 `none`，含用户名/域）；省略密码或主机密钥保留原值，空密码清除 |
| `credentials.get`（`{device_id, service}`） | 返回已保存凭据（含密码），仅在登录瞬间向引擎所有者或助手操作者开放 |
| `credentials.forget`（`{device_id, service?}`） | 清除单项服务凭据、`key`、`password` 或该设备的全部已保存凭据 |

状态快照仅暴露布尔标记（`recent[].saved`：`password`、`key`、`ssh`、`rdp`、`vnc`）。SSH 私钥永不离开 `kyokai-core`（通过 `keys.sign` 签名）。

## 安全边界

- 本机服务可能信任来自回环地址的连接，因此所有服务权限均默认不随密码自动授予。
- 隧道内的 RDP 与 VNC 由被控端系统服务直接渲染并接收输入，不经过 Kyokai 的采集与输入过滤，因此**在屏幕采集中隐藏 Kyokai** 不生效，访问权限由对应系统服务自身认证控制。
- 已保存的服务密码绝不写入状态或日志，且仅限所有者/操作者调用 `credentials.get` 读取。
- NanoKVM USB 提供目标电脑完整的物理键鼠控制（含 BIOS/固件界面）；共享默认关闭，开启共享时会为密码授权点亮 `use-nanokvm`（用户仍可单独关闭该图块以要求每次确认）。

## 内置客户端

内置客户端（`internal/gui`：`remote.go`、`servicetab.go`、`ssh.go`、`desktops.go`、`screen.go`；协议包 `internal/remotedesk`、`internal/rdp`、`internal/rfb`）严格只经由 Kyokai 隧道连接（仅在开发开关 `KYOKAI_DEV_SERVICES=1` 时使用本地桩）：

- **小窗规则**：每次打开 SSH 新建独立编号小窗（`SSH`、`SSH 2`…）；同一设备的 RDP 或 VNC 复用单个小窗。
- **显式登录方式**：绝不盲目试探认证方式。无记忆方式时在拨号前先弹出表单：**SSH**（**密钥**或**密码**）、**VNC**（**仅密码**、Apple SRP **用户名和密码**或**无需登录**）、**RDP**（NLA **用户名和密码**或 TLS **在远程屏幕上**）。勾选**记住**在登录成功后保存，失败则重新展示表单。
- **SSH（`golang.org/x/crypto/ssh` + `libghostty-vt`）**：密钥认证使用引擎签名的 `ssh.Signer`（`keys.sign`，支持 `rsa-sha2-512` / `rsa-sha2-256` / ECDSA / 历史 Ed25519），私钥永不进入界面进程。密码认证同时应答不回显的 keyboard-interactive 提示（同一连接拒绝一次后不再重复发送）。首次连接固定服务器主机密钥（`Credentials.HostKey`）并在每次重协商时复核，变更则阻断直至确认**信任新密钥**。握手、PTY（`xterm-256color`，请求 `LANG` 与 `COLORTERM=truecolor`）与启动 shell 共享 30 秒超时。禁用 OSC 52 写剪贴板，Ctrl/Cmd+单击仅放行 `http`、`https`、`mailto` 链接（`ui.SafeToOpen`）。关闭小窗可打断阻塞写，拆入独立窗口保持 shell 与文件队列不断。
- **远程桌面（`internal/rdp`）**：**用户名和密码**强制要求 NLA（CredSSP + NTLMv2，对拒绝 NLA 的服务器返回 `rdp.ErrNLAUnavailable` 绝不降级明文发密码），**在远程屏幕上**使用纯 TLS。因传输层已由 Kyokai 端到端认证，直接信任隧道内的服务器证书。桌面全平台（Windows Media Foundation、macOS VideoToolbox、Linux FFmpeg）均通过零 cgo `kyokai_core` 解码 RDPGFX H.264/AVC420/AVC444，Android 通过 NDK `AMediaCodec` 解码，同时支持 ClearCodec、RemoteFX、NSCodec、Planar 与 Interleaved。按键按扫描码发送，音频跨包保留小数采样计数并在关闭时清除状态。
- **VNC 与 Apple 屏幕共享（`internal/rfb`、`internal/rfb/media`、`internal/rfb/mvs`）**：支持无密码、VNC 密码（2）、`VeNCrypt`、`RSA-AES`、`Tight`/`Tight-JPEG`、`ExtendedDesktopSize`（`SetDesktopSize`）、Apple MVS 以及 Apple 高性能屏幕共享（`RFB 003.889` 经核验 macOS UDP 媒体传输 HEVC/H.264 分带与 AAC-ELD 音频，支持 20 ms 乱序等待与 32 包缓冲）。**用户名和密码**仅接受 Apple SRP（36，或配合 36 的 RSA 33）绝不降级。拒绝单边超 8192 px 或超 3200 万像素的桌面，按小窗捕获 panic 隔离畸形服务端数据；对拒绝回环的服务器（如默认禁回环的 TightVNC/UltraVNC）给出明确配置提示。
- **统一画面查看器（`screenClient`）**：支持适应窗口、原始大小（HiDPI/Retina 1:1 物理像素）、动态调整分辨率、高 DPI（视网膜）、远程缩放（`自动`、`100%–300%`）、固定分辨率预设（`1280×720` 至 `3840×2160`）、滚动方向、硬件编解码开关、音频静音、多显示器切换、连接统计浮层及按 `(设备, 服务)` 持久化至 `gui.json`（`service_viewers`）。支持映射/翻译/传统键盘模式（关闭本地输入法）、连续触控板滚动、**键入剪贴板**、**Ctrl+Alt+Del** 与前台小窗文本剪贴板同步（450 ms 单读取轮询、重聚焦刷新、`clipboard.mine` 过滤、VNC 100 MiB 文本上限与 Apple 剪贴板解压长度核验）。

### Android 端支持

Android 直接在进程内本地 API 隧道上运行同一套 Go SSH（`sshDial`、`remoteFiles`）、RDP（`internal/rdp` + NDK `AMediaCodec` H.264）与 VNC（`internal/rfb`）客户端，复用 `keys.sign` 与 `credentials.set`。SSH 会话在软键盘上方提供扩展按键条（`Esc`、`Tab`、`Ctrl`、`Alt`、方向键、常用符号）与原生文件抽屉（`mygo.Dialog.Open`、`SaveCopy`、`Share`）。

## 通过 SSH 传输文件

每个 SSH 小窗均内置**文件**面板（`sshfiles.go`、`sshpanel.go`），直接复用当前 SSH 连接（不额外占用 8 条隧道限额，也无需 `use-ssh` 之外的任何权限，严格受所登录 SSH 账户权限约束）：

- **SFTP（`github.com/pkg/sftp`）**：首次展开面板时惰性启动 `sftp` 子系统，从主目录按需加载目录树（文件夹优先、忽略大小写；点文件由**显示隐藏文件**控制）。支持新建文件夹、重命名、确认后递归删除、拖放或选取上传以及下载至 `Downloads` 或**下载到…**。每个下载文件名均经本机合法性校验（`localName`，拒绝路径穿越、分隔符、NUL 及 Windows 保留名/字符）并附加系统来源标记（Windows Mark of the Web / macOS quarantine）。**在终端中打开**安全转义路径并拒绝含危险元字符的目录名。
- **SCP 回退**：服务器未开启 SFTP 时自动转为按路径的单文件 `scp -f` / `scp -t` 传输，按目标系统自动使用单/双引号转义并保留开头 `~/` 展开。
- **传输可靠性**：任务按队列顺序在独立 SFTP 通道（若服务器允许）执行，使取消操作能立即中断卡死请求而不阻塞目录浏览。下载先写入目标目录唯一临时文件，校验完整字节数、关闭成功（SCP 还须确认结束应答与退出码）后再原子替换；SFTP 上传同样在远端临时文件核验字节数后重命名。重名时弹窗选择**替换**、**保留两者**（`name (2).ext`）或**跳过**（可应用于本次全部），不合并目录、不跨类型覆盖，并在大小写不敏感文件系统上自动避开同名碰撞。SSH 断开时活动传输一并终止。

## NanoKVM USB

接入 **Sipeed NanoKVM USB** 的被控端可将有线目标电脑的 HDMI 画面（UVC 采集卡）与 USB HID 键鼠（CH340 串口，57,600 波特 CH9329 协议）独立呈现给本机或远端控制端，与被控端自身桌面、剪贴板和声音完全隔离：

- **设备发现与配置**：**设置 › 访问 › NanoKVM USB**（`nanokvm.devices`）自动枚举采集卡与 USB 串口（Linux V4L2 + `ttyUSB`/`ttyACM`、Windows Media Foundation + 端口按 USB Hub 配对、macOS AVFoundation + `/dev/cu.usbserial*`/`cu.wchusbserial*`/`cu.usbmodem*`），推荐匹配的 MacroSilicon（`345F`）与 CH340（`1A86:7523`）组合，并设置目标电脑键盘布局（`us`、`uk`、`de`、`fr`）。
- **本机与远程使用**：被控端自身无需网络或密码即可直接本地打开（`session::local_kvm`，默认走原始 MJPEG，本地**接管**优先于远端控制端）。开启**提供给其他设备**后广播 `nanokvm` 并将 `use-nanokvm` 加入密码授权（同时仅允许一个会话，冲突返回 `busy`）。
- **画面与输入**：采集卡以 MJPEG 输出（最高 1080p/50 fps、1440p/30、720p/60），默认用 `zune-jpeg` 解码后按查看器协商编码重新压缩；Linux 与 Windows 被控端还支持选择**原始（MJPEG）**直出采集卡 JPEG 帧（局域网约 50–120 Mbit/s，零二次压缩）。支持按位置发送 USB HID 键码、按目标布局键入文本、绝对指针（`0–4095`）与滚轮（串口忙时合并移动事件至 ~400 帧/秒，按下/释放/按键永不丢弃）、每秒 `GET_INFO` 同步大小写/数字锁灯、**键入剪贴板**、**Ctrl+Alt+Del** 与**唤醒**。Linux 运行用户需加入 `video` 与 `dialout`（或 `uucp`）组；macOS 首次打开会请求相机权限。
