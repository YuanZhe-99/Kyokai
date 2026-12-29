# 第三方组件与开源许可

Kyokai 采用 **AGPL-3.0-only**（`LICENSE`）许可。本清单汇总项目复用、本地引入或内嵌的全部第三方组件、许可证、本地改动及分发合规义务。完整声明文本见 [THIRD_PARTY_NOTICES.md](../../THIRD_PARTY_NOTICES.md)。

## 组件清单

| 组件 | 仓库与版本 | 用途 | 许可证 | 本地改动 | 分发义务 |
|---|---|---|---|---|---|
| **Hickory DNS** | `hickory-dns/hickory-dns`，`hickory-proto` 0.26.4 | 为已保存的覆盖网地址编码和校验专用 DNS 请求与应答 | MIT 或 Apache-2.0 | 无 | 在 `RUST_LICENSES.txt` 中包含所选许可证 |
| **Tokio** | `tokio-rs/tokio` 1.55.1 | `kyokai-core` 内供 EasyTier 节点、会话与隧道共用的异步运行时 | MIT | 无 | 声明汇总于 `RUST_LICENSES.txt` |
| **AndroidX Window** | `androidx.window:window` 1.5.1 | `internal/androidhost`（Android APK）中的折叠屏铰链边界与姿态检测 | Apache-2.0 | 无 | 在 `THIRD_PARTY_NOTICES.md` 中随附 Apache-2.0 声明 |
| **MyGo** | `egoist/mygo` v1.0.0-beta.18 | 原生 GUI 框架、打包器、更新器与加载指示器 | MIT（内嵌 Kage 编译器与 MingCute 图标：Apache-2.0；加载插件源自 `loading-dev`：MIT） | 无 | 随附版权与许可声明 |
| **MyGo-UI** | `YuanZhe-99/MyGo-UI` v0.3.1 | 共享桌面/移动端窗口外壳、表单、导航、面板、主题与首次运行引导 | MIT | 由 Kyokai 提供本地化文案、图标、会话操作与输入处理 | 随附版权与许可声明 |
| **MyGo-Helper** | `YuanZhe-99/MyGo-Helper` v0.1.2 | 共享 `fsutil`、`bundlesig`、`signcli`、`service`、`localipc`、`sessionagent`、`storemove`、`sealedkey` | MIT | 由 Kyokai 提供发布公钥、文件白名单、请求作用域、服务注册与原生桥接 | 随附版权与许可声明 |
| **MyGo-Network** | `YuanZhe-99/MyGo-Network` v0.4.0 | 共享 `nodeid`、`netkey`、`bridge`（连接可选 EasyTier MyGo 组网助手的 `mygo-netbridge/v1` 本地 IPC）、`arbitrator`、`netaddr`、`dialer`、`endpoints`、`etcores` 与 `androidbridge` | MIT | 由 Kyokai 提供引擎生命周期集成、服务注册元数据、SOCKS5/回环桥接与界面状态绑定 | 随附版权与许可声明 |
| **Easytier-MyGo 复用代码** | `YuanZhe-99/Easytier-MyGo` | `tools/checkdocs`、`internal/version` 模式、厂商标志匹配器（`internal/gui/vendorlogo.go`）与初始助手集成 | GPL-3.0（经同一作者在此重新授权为 AGPL-3.0） | 调整命名、注释及设备描述匹配规则 | 遵循 Kyokai 的 AGPL-3.0-only 许可 |
| **厂商标志** | Simple Icons 与 Wikimedia Commons | 设备头像（`internal/gui/assets/logos/`） | CC0 1.0（19 个文件）、公有领域（1 个文件）；各自商标归其权利人所有 | 无 | 保留 `SOURCES.md`；仅作指称性设备识别，如商标权利人要求立即移除 |
| **EasyTier** | `EasyTier/EasyTier` v2.7.2（提交 `2d5d1c9`） | 内嵌于 `kyokai-core` 的 P2P 组网引擎 | LGPL-3.0 | 以 `core/third_party/thunk-noop` 替代 `thunk-rs`；Windows 通过 `scripts/core-cargo.sh` 使用外部 `protoc` | 随附 LGPL-3.0 与 GPL-3.0 文本及源码地址；公开源码支持重新链接 |
| **官方 EasyTier 发布版** | `EasyTier/EasyTier` 2.6 / 2.7 发布版 | 用户按需从 GitHub 下载的可选外部核心（不随安装包分发） | LGPL-3.0 | 无 | 未随 Kyokai 分发；上游随发布包提供自身声明 |
| **smoltcp** | `smoltcp-rs/smoltcp` 0.14.0（提交 `cbfe05f835cfc75bf781addc1c0eb2e1a0df1ea3`） | EasyTier 进程内 TCP/IP 协议栈（`core/third_party/smoltcp`） | 0BSD | 针对交互式弱网修改（200 ms 最低 RTO、RFC 6675 SACK、字节计数 CUBIC 随机丢包调优、RFC 8985 尾包探测；详见 `KYOKAI.md`） | 源码中保留许可文本 |
| **arboard** | `1Password/arboard` 3.7.0 | 跨平台剪贴板辅助库（Windows 依赖 `clipboard-win` / `error-code` BSL-1.0） | MIT OR Apache-2.0 | 无 | 声明汇总于 `RUST_LICENSES.txt` |
| **RustCrypto 后量子 crate** | `ml-kem` 0.3.8、`ml-dsa` 0.1.3、`hkdf` 0.13.0 | 混合 ML-KEM-1024 会话与 ML-DSA-65 设备/登录密钥（`core/kyokai-core/src/pq.rs`） | MIT OR Apache-2.0 | 无 | 声明汇总于 `RUST_LICENSES.txt` |
| **CIRCL** | `cloudflare/circl` v1.6.5 | 特权助手 ML-DSA-65 签名/验签与界面公钥解析 | BSD-3-Clause | 无 | 随附版权声明 |
| **cros-codecs / cros-libva** | `chromeos/cros-codecs` 0.0.6、`chromeos/cros-libva` 0.0.12 | Linux VA-API H.264 编码器与 HEVC 编码所需 `libva` 绑定（系统 `libva` 为 MIT） | BSD-3-Clause | 无 | 声明汇总于 `RUST_LICENSES.txt` |
| **FFmpeg** | 系统 `libavcodec` 58–62（运行时加载，不随包分发）+ 提取自 `libavcodec/aactab.c` 的静态 AAC-ELD 查找表（`aac_eld_tables.rs`） | Linux H.264/HEVC 解码；纯 Rust ISO/IEC 14496-3 AAC-ELD（`AOT 39`）Apple 屏幕共享音频解码 | LGPL-2.1+（兼容 AGPL-3.0-only） | 仅提取静态查找表，未链接或分发任何 FFmpeg 二进制 | 在 `aac_eld_tables.rs` 保留 LGPL-2.1+ 来源声明，并按 AGPL-3.0-only 提供对应源码 |
| **libvpx** | `webmproject/libvpx` 1.16.0（vcpkg `2026.10.16`，`realtime`） | 静态链接的软件 VP8/VP9 编解码 | BSD-3-Clause + Google 专利授权 | 无 | 随附 `libvpx-LICENSE.txt` 与 `libvpx-PATENTS.txt` |
| **Opus** | `xiph/opus` 1.6.1（vcpkg `2026.10.16`） | 静态链接的 48 kHz 立体声低延迟音频编解码 | BSD-3-Clause + 免版税专利授权 | 无 | 随附 `opus-LICENSE.txt` |
| **libaom** | `aomedia/aom` 3.15.2（vcpkg `2026.10.16`） | 静态链接的软件 AV1 编解码 | BSD-2-Clause + AOM 专利许可 1.0 | 无 | 随附 `libaom-LICENSE.txt` 与 `libaom-PATENTS.txt` |
| **RustDesk** | `rustdesk/rustdesk` 1.5.5（提交 `c8fcee5`） | 引入 `rustdesk-dxgi`（Windows DXGI/GDI 采集 + Kyokai GPU 缩放）、`rustdesk-qos`（视频 QoS）与 `rustdesk-codec`（`libvpx`/`libaom` 封装）；会话代理、`SendSAS`、隐私模式与键盘模式设计参考 | AGPL-3.0 | 剥离 `hbb_common`、`base`、protobuf 与 `libyuv`；每个引入文件均保留来源头并标注 "Modified by Kyokai" | 依法向含远程网络用户在内的使用者提供对应源码 |
| **Open Screen Sharing** | `nekohasekai/open-screen-sharing`（提交 `5137abb`） | 引入 RDP（`internal/rdp/...`）、VNC / Apple 屏幕共享（`internal/rfb/...`）、`internal/bgra`、`internal/outbox` | GPL-3.0-or-later + 命名限制条款（未经许可衍生作品不得使用上游应用名或暗示关联） | 仅保留客户端；以 `internal/exceptions` 替代 `sagernet/sing`；接入 Kyokai 隧道与 `kyokai_core` H.264/HEVC 解码；新增 `Tight`/`Tight-JPEG` 与 `SetDesktopSize`；保留完整来源头 | 由 Kyokai AGPL-3.0 源码满足；产品界面不出现上游名称；随附 `open-screen-sharing-LICENSE.txt` 与 `GPL-3.0.txt` |
| **NanoKVM-USB** | `sipeed/NanoKVM-USB`（提交 `1d1dd5e`） | CH9329 串口命令协议参考（`core/kyokai-core/src/kvm.rs`） | GPL-3.0 | 仅参考协议设计，未复制代码 | 无 |
| **libghostty-vt** | `ghostty-org/ghostty`（经 MyGo 终端插件） | 内置 SSH 终端模拟器（运行时加载） | MIT | 无 | 随附版权声明 |
| **pkg/sftp** | `pkg/sftp` v1.13.13（含 `kr/fs` v0.1.0） | SSH SFTP 文件浏览与传输客户端 | BSD-2-Clause（`kr/fs`：BSD-3-Clause） | 无 | 随附版权声明 |
| **Ghostty 终端主题** | `iTerm2-Color-Schemes`（随 MyGo 终端插件提供） | 可选 SSH 终端配色主题 | MIT | 无 | 随附版权声明 |

## 明确排除的组件

`rustdesk/hbb_common` 与 `rustdesk-org/hwcodec` 不含开源许可授权，绝不复制或使用；RustDesk 的 GPL 配置 FFmpeg 以及 `hbbs`/`hbbr` 协调与中继基础设施均不属于 Kyokai 设计范围。
