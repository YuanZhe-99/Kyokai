# Kyokai（鏡界）文档

Kyokai（鏡界）是面向 **Windows、macOS、Linux 与 Android（仅控制端）** 的跨平台原生远程桌面与加密服务隧道应用，基于 Go 与 [MyGo](https://github.com/egoist/mygo) 构建界面，并由共享 Rust 核心库驱动网络、编解码与系统交互。

`doc/en-us/` 为英文源文档，`doc/zh-cn/` 为结构完整对应的简体中文文档。

## 使用指南与开发参考

| 文档 | 面向读者 | 内容概览 |
|---|---|---|
| [user-guide.md](user-guide.md) | 一般用户 | 下载安装、首次运行引导、统一 `4x4` 设备 ID、EasyTier MyGo 组网助手、自建 EasyTier 网络与按地址连接、远程桌面、SSH/RDP/VNC 与 NanoKVM USB、Android 控制端、运行方式、安全设置、命令行速查与故障排查 |
| [run-modes.md](run-modes.md) | 用户与开发者 | 桌面端三种运行方式（免授权、随界面、后台服务）、数据存储迁移、特权助手与会话代理、签名自动更新与自停用机制 |
| [remote-desktop.md](remote-desktop.md) | 用户与开发者 | 屏幕采集、硬件与软件编解码、自适应 QoS、声音、输入与键盘模式、剪贴板与文件传输、被控端实时状态、macOS 与 Linux 实现细节 |
| [remote-services.md](remote-services.md) | 用户与开发者 | 内置 SSH（含 SFTP/SCP 文件管理）、远程桌面（RDP）、VNC / Apple 屏幕共享隧道、已保存登录信息与 Sipeed NanoKVM USB |
| [cli.md](cli.md) | 用户与开发者 | `kyokai` 命令行工具：可执行文件路径、`--json` 输出、退出码、机密传递规则、子命令一览、截屏与本地/ProxyCommand 隧道 |
| [security.md](security.md) | 用户与开发者 | 加密机密存储、剪贴板安全防护、设备身份、混合后量子密码体系、临时密码、日志与完全无日志、本地 API 鉴权与威胁模型 |
| [identity-and-access.md](identity-and-access.md) | 用户与开发者 | 统一 `4x4` 设备 ID 与旧版 9 位 ID 原位升级、临时密码与固定密码、ML-DSA-65 登录密钥、独立权限模型、准入与被控端确认、密钥固定、后量子策略、保护模式、无人值守访问与速率限制 |
| [networking.md](networking.md) | 用户与开发者 | EasyTier MyGo 组网助手（`mygo-netbridge/v1`）、内嵌 EasyTier 节点与重复组网仲裁、直连路径、过滤代理网卡的按地址连接、多路径优选、路径切换与单向路由自愈、官方 EasyTier 内核切换 |
| [architecture.md](architecture.md) | 开发者 | 进程拓扑、运行方式、Go 代码包与 Rust crate 划分、C ABI（FFI）、本地 API 协议、磁盘状态文件与跨模块不变量 |
| [protocol.md](protocol.md) | 开发者 | 会话线缆协议：分帧、Noise XX + ML-KEM-1024/ML-DSA-65 握手、OPAQUE 与密钥登录、断线恢复、媒体流、多显示器、隧道、NanoKVM、状态查看者与能力标记 |
| [gui.md](gui.md) | 开发者 | 桌面端与 Android 界面设计：实时查看器播放、窗口外观、顶栏选项卡与侧边栏、设置面板、首次运行引导、主页、多显示器 Profile、终端外观、Android Material 3 架构与托盘快捷面板 |
| [platform-notes.md](platform-notes.md) | 用户与开发者 | Windows、macOS、Linux 与 Android 各平台系统集成细节、RDP/VNC 服务端兼容性、测试验证覆盖范围与已知限制 |
| [acceptance.md](acceptance.md) | 开发者 | 产品验收标准与自动化及跨机实测验证场景 |
| [upstream.md](upstream.md) | 开发者 | MyGo、EasyTier、RustDesk、NanoKVM USB、VA-API、FFmpeg 及各宿主操作系统的已验证上游契约与注意事项 |
| [third-party.md](third-party.md) | 开发者 | 复用与内嵌第三方组件清单、许可证、本地改动及分发合规义务 |
| [development.md](development.md) | 开发者 | 构建环境要求、本地验证命令、本地开发调试循环、网络传输基准测试与可行性验证程序 |
| [packaging.md](packaging.md) | 开发者 | 构建脚本、各平台发布产物、代码与组件包签名、随包许可证文件及厂商标志维护 |
| [ci-cd.md](ci-cd.md) | 维护者 | GitHub Actions 工作流、桌面核心缓存复用、发布签名密钥与上游依赖同步流程 |
| [translation-guide.md](translation-guide.md) | 贡献者 | `doc/en-us/` 与 `doc/zh-cn/` 的镜像结构规范、写作风格与中英术语对照表 |
| [version-history.md](version-history.md) | 用户与开发者 | 历次版本发布说明及锁定的上游版本记录 |
| [functions/INDEX.md](functions/INDEX.md) | 开发者 | 按 Go 代码包与 Rust crate 整理的职责速查与核心入口声明索引 |

## 当前锁定的上游版本

| 组件 | 版本 | 权威定义位置 |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo | v1.0.0-beta.18 | `go.mod` |
| MyGo-UI / MyGo-Helper / MyGo-Network | v0.3.1 / v0.1.2 / v0.4.0 | `go.mod` |
| Rust | 1.101.0 | `rust-toolchain.toml` |
| Tokio 运行时 | 1.55.1 | `core/Cargo.lock` |
| EasyTier（内嵌） | v2.7.2（提交 `2d5d1c9`） | `third_party/upstream.json` |
| RustDesk（参考与部分引入代码） | 1.5.5（提交 `c8fcee5`） | `third_party/upstream.json` |
| vcpkg（`libvpx`、`libaom`、`Opus`） | 2026.10.16（提交 `5d4a3dc`） | `third_party/upstream.json` |
| smoltcp（本地修改副本） | 0.14.0 | `core/third_party/smoltcp/KYOKAI.md` |
| Open Screen Sharing（参考与部分引入代码） | 提交 `5137abb` | `third_party/upstream.json` |
