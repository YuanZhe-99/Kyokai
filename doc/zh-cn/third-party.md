# 第三方代码

Kyokai 采用 AGPL-3.0-only 许可。本清单列出它复用或内嵌的每个上游、用到了什么以及由此产生的义务。
声明文本本身在 `THIRD_PARTY_NOTICES.md` 中。

## 清单

| 组件 | 仓库与版本 | 用途 | 许可证 | 修改 | 义务 |
|---|---|---|---|---|---|
| MyGo | `egoist/mygo` v1.0.0-beta.11 | 界面框架、打包、更新器、加载指示器 | MIT | 无 | 保留版权声明；其内嵌的 Kage 编译器与 MingCute 图标为 Apache-2.0；其加载插件沿用 loading-dev（MIT，Jakub Krehel） |
| Easytier-MyGo 的文件 | `YuanZhe-99/Easytier-MyGo` | `tools/checkdocs`、`internal/fsutil`、`internal/version` 的写法、MyGo 维护技能、工作规范、厂商标志匹配（`internal/gui/vendorlogo.go`）、助手（`internal/helper`）与 bundle 签名（`internal/bundlesig`） | GPL-3.0，由其作者以 AGPL-3.0 重新授权 | 调整了名称与注释；匹配改为读取设备的说明而不是主机名 | 只需遵守 Kyokai 自身的许可证 |
| MyApps-AI | `YuanZhe-99/MyApps-AI`（同一作者） | 模型命名规则（`internal/gui/modelname.go`，由 `model_naming.dart` 及其测试用例移植）与服务商模板的地址（`internal/gui/aisources.go`） | GPL-3.0，由其作者以 AGPL-3.0 重新授权 | 移植为 Go；不支持图片与工具的模板未采用 | 只需遵守 Kyokai 自身的许可证 |
| Pi | `earendil-works/pi` 1.10.0（`@earendil-works/pi-coding-agent`、`pi-agent-core`、`pi-ai`） | `kyokai-agent`（`sidecar/`）中 AI 任务的 agent 循环 | MIT | 无（通过其 SDK 使用；Kyokai 的提供方是自己的） | 保留版权声明（`third_party/licenses/pi-LICENSE.txt`）；与它一起编译的 npm 包（MIT、Apache-2.0、BSD-3-Clause、ISC、BlueOak-1.0.0、Unlicense、0BSD）在 `licenses/SIDECAR_LICENSES.txt` 中附上声明 |
| Bun | `oven-sh/bun` 1.4.5 | 把 `kyokai-agent` 构建为单个可执行文件；其运行时是该文件的一部分 | MIT，以及 Bun 的 `LICENSE.md` 列出的库（其中 JavaScriptCore 为 LGPL-2.1） | 无 | 随应用附上 Bun 的许可证及其库的声明（`third_party/licenses/bun-LICENSE.txt` 进入 `licenses/`） |
| 厂商标志 | Simple Icons 与 Wikimedia Commons，经由 EasyTier MyGo | 设备头像（`internal/gui/assets/logos/`） | CC0 1.0（18 个文件）、公有领域（1 个）；均为其所有者的商标 | 无 | 保留 `SOURCES.md`；只作指名性使用，所有者要求时移除 |
| EasyTier | `EasyTier/EasyTier` v2.7.1，提交 `0d9c52b` | P2P 网络，内嵌于引擎的核心库 | LGPL-3.0 | 无；其构建依赖 `thunk-rs` 被一个空操作 crate 取代 | 随附 LGPL 与 GPL 文本及源码位置；Kyokai 自身源码公开，用户可以重新链接 |
| EasyTier 发布版本 | `EasyTier/EasyTier` 2.6 与 2.7 发布（`easytier-core`、`easytier-cli` 及其库） | 网络可运行的官方核心，选中时由引擎从 GitHub 下载，从不随 Kyokai 分发 | LGPL-3.0 | 无 | 对 Kyokai 无：它们不随 Kyokai 分发；EasyTier 自己的声明随每个发布提供 |
| smoltcp | `smoltcp-rs/smoltcp` 0.14.0，提交 `cbfe05f835cfc75bf781addc1c0eb2e1a0df1ea3`（crates.io 上的发布），内置于 `core/third_party/smoltcp` | EasyTier 的进程内 TCP/IP 协议栈，承载 Kyokai 网络上的每个会话；Kyokai 启用其 CUBIC 拥塞控制 | 0BSD | 重传超时的下限 `RTTE_MIN_RTO` 为 200 毫秒而不是 1000；选择性确认丢包恢复，每个确认最多报告三个区间；CUBIC 按确认的字节数增长，遇到背后没有排队的丢包时窗口只减小十分之一而不是 30 %（`src/socket/tcp.rs` 与 `src/socket/tcp/congestion/cubic.rs`，每处修改都标有 `Kyokai:`；`KYOKAI.md` 列出它们并说明如何更新） | 无（0BSD 不要求保留声明）；其许可证文本随源代码提供 |
| arboard | `1Password/arboard` 3.7.0 | 剪贴板（文本与图片，借助 `image` crate） | MIT OR Apache-2.0；其 Windows 依赖 `clipboard-win` 与 `error-code` 为 BSL-1.0 | 无 | 其声明随 `RUST_LICENSES.txt` 提供 |
| RustCrypto 后量子 crate | `RustCrypto` `ml-kem` 0.3.4、`ml-dsa` 0.1.2、`hkdf` 0.13.0 | 混合 ML-KEM-1024 会话、`rustls` 的 `X25519MLKEM768`、ML-DSA-65 身份与登录密钥（`core/kyokai-core/src/pq.rs`） | MIT OR Apache-2.0 | 无 | 其声明随 `RUST_LICENSES.txt` 提供 |
| CIRCL | `cloudflare/circl` v1.6.5 | 助手程序包的 ML-DSA-65 签名与验证（`internal/bundlesig`、`tools/sign`），以及界面中的 ML-DSA-65 公钥 | BSD-3-Clause | 无 | 保留版权声明 |
| notify | `notify-rs/notify` 9.0.0（以及 `notify-types`） | AI 范围的文件夹：授权了文件夹时主文件夹中被更改的文件 | CC0-1.0（`notify-types`：MIT OR Apache-2.0） | 无 | 其声明随 `RUST_LICENSES.txt` 一起提供 |
| cros-codecs、cros-libva | `chromeos/cros-codecs` 0.0.6、`chromeos/cros-libva` 0.0.12 | Linux 被控端的 VA-API：`cros-codecs` 的 H.264 编码器，以及 `cros-libva` 的 libva 绑定（核心构建时生成），HEVC 编码器直接调用它；链接进核心；libva 本身（MIT，Intel）用系统的，随核心加载 | BSD-3-Clause | 无 | 其声明随 `RUST_LICENSES.txt` 提供 |
| FFmpeg | 系统的 `libavcodec`（58 到 62），不随应用提供；另从 `libavcodec/aactab.c` 提取的静态 AAC-ELD 哈夫曼、比例因子带与 480 采样合成窗表（`core/kyokai-core/src/aac_eld_tables.rs`） | Linux 查看窗口中的 H.264 与 HEVC 解码（运行时加载）、参照 FFmpeg `hevc_vaapi` 设计，以及 Windows、Android 与 Linux 回退路径上用于 Apple 屏幕共享音频的内置纯 Rust ISO/IEC 14496-3 AAC-ELD（`AOT 39`）软解 | LGPL-2.1+（与 AGPL-3.0-only 兼容） | 仅提取静态查表（`aac_eld_tables.rs`）；不随应用分发或链接任何 FFmpeg 二进制 | 在 `aac_eld_tables.rs` 保留 LGPL-2.1+ 来源声明并按 AGPL-3.0-only 提供 Kyokai 对应源码 |
| libvpx | `webmproject/libvpx` 1.16.0，由 vcpkg 构建（`microsoft/vcpkg` 2026.10.16，提交 `5d4a3dc`，启用其 `realtime` 特性） | 软件 VP8 与 VP9，静态链接进核心 | BSD-3-Clause，附 Google 的额外专利授权 | 无 | 随附 `libvpx-LICENSE.txt` 与 `libvpx-PATENTS.txt`（`third_party/licenses`） |
| Opus | `xiph/opus` 1.6.1，由 vcpkg 构建（同一提交） | 被控端的声音（48 kHz 立体声，20 毫秒一包），静态链接进核心 | BSD-3-Clause | 无（vcpkg 移植） | 随附 `opus-LICENSE.txt`（`third_party/licenses`）；Opus 另有其贡献者提供的免版税专利许可 |
| libaom | `aomedia/aom` 3.15.2，由 vcpkg 构建（同一提交） | 软件 AV1，静态链接进核心 | BSD-2-Clause，附 Alliance for Open Media Patent License 1.0 | 无（vcpkg 移植自带的补丁） | 随附 `libaom-LICENSE.txt` 与 `libaom-PATENTS.txt`（`third_party/licenses`）；对就 AV1 提出专利主张的被许可人，专利许可终止 |
| RustDesk | `rustdesk/rustdesk` 1.5.5，提交 `c8fcee5` | Windows 屏幕采集：`core/third_party/rustdesk-dxgi` 中的 `libs/scrap/src/dxgi/{mod,gdi,hdr}.rs`（去掉 Magnification 模块，日志改用 `log`，scrap 的类型与 libyuv 的旋转放在一个 shim 中；Kyokai 自己的 GPU 处理在复制前缩放并转正画面，即 `dxgi/scale.rs` 及其测试，每种尺寸一个暂存纹理，GDI 的位图自上而下读取，并记下每帧取到的时间）；视频 QoS：`core/third_party/rustdesk-qos` 中的 `src/server/video_qos.rs` 及其测试（它所需的 server 模块与 scrap 内容放在一个 shim 中，其余未改）。软件编解码器：`core/third_party/rustdesk-codec` 中的 `libs/scrap/src/common/{vpxcodec,vpx,aom}.rs` 及绑定头文件 `libs/scrap/src/bindings/{vpx,aom}_ffi.h`（与 `hbb_common` 和 RustDesk 的 protobuf 消息解耦，绑定预先生成，增加强制关键帧与码率设置，libvpx 不做前瞻，去掉 libyuv 转换；`common/mod.rs` 与 `codec.rs` 中的错误类型、调用宏与画面类型放在 crate 根中）。只参照设计、未复制代码的部分：由 SYSTEM 服务在控制台会话中启动的会话代理、用 `SendSAS` 发送 Ctrl+Alt+Del、以不参与采集的窗口实现隐私模式、GDI 回退的用法以及会话操作；键盘模式随后加入 | AGPL-3.0 | 每个复用文件保留原文件头，并加上 “Modified by Kyokai” 说明 | 提供对应源码，远程用户也包括在内 |
| open-screen-sharing | `nekohasekai/open-screen-sharing`，提交 `5137abb` | 内置的远程桌面、Apple 屏幕共享与 VNC 客户端：`internal/rdp`（含 `codec/*` 与 `ntlm`）、`internal/rfb`（含 `media/` 与 `mvs/`）、`internal/bgra`、`internal/outbox` | GPL-3.0-or-later，附加条款：未经事先同意，衍生作品不得使用该应用的名称或暗示与其有关联 | 只保留客户端：去掉 rdpeudp、multitransport、磁盘上的图形缓存、RFB 服务器、文件复制与 Kerberos；`sagernet/sing` 换成标准库（`internal/exceptions`）；通过 `Conn`/`DialConn`/`PacketDialer` 将 TCP 与 Apple 高性能 UDP 经 Kyokai 加密会话隧道转发；桌面端 H.264/HEVC 解码桥接至 `kyokai_core` ABI v9；新增 `Tight`/`Tight-JPEG` 与 `SetDesktopSize`；RDP 客户端以 Kyokai 自称；每个文件保留来源文件头并加上 “Modified by Kyokai” 说明 | GPL-3.0 的条款，由 Kyokai 的 AGPL-3.0 源码满足；产品中绝不出现上游的名称（只出现在来源文件头与这些记录中）；随附 `open-screen-sharing-LICENSE.txt` 与 `GPL-3.0.txt` |
| NanoKVM-USB | `sipeed/NanoKVM-USB`，提交 `1d1dd5e` | 仅作为设计参照，未复制代码：CH9329 命令帧、键盘与绝对指针报告、速率与 GET_INFO 的应答（`core/kyokai-core/src/kvm.rs`） | GPL-3.0 | 无（未复制任何内容） | 无 |
| libghostty-vt | `ghostty-org/ghostty`，经由 MyGo 的终端插件（MyGo 发布的构建） | SSH 终端的模拟器，运行时加载 | MIT | 无 | 保留版权声明 |
| pkg/sftp | `pkg/sftp` v1.13.13，含 `kr/fs` v0.1.0 | SSH 小窗通过 SFTP 传输文件（`internal/gui/sshfiles.go`） | BSD-2-Clause（`kr/fs`：BSD-3-Clause） | 无 | 保留版权声明 |
| Ghostty 的主题 | iTerm2-Color-Schemes，即 MyGo 终端插件所绑定的 Ghostty 附带的版本 | 可供选择的 SSH 终端主题 | MIT | 无 | 保留版权声明 |

## 绝不使用

`rustdesk/hbb_common` 与 `rustdesk-org/hwcodec` 没有许可授权，RustDesk 的 FFmpeg 构建使用了 `--enable-gpl`，
RustDesk 的会合（hbbs）与中继（hbbr）服务器也不在 Kyokai 的设计之内。
