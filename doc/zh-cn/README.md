# Kyokai 文档

**这些文档是代码的权威描述。** `doc/en-us/` 是源；`doc/zh-cn/` 逐文件镜像它。计划与未完成的工作不写在这里；
多步骤计划进行期间只存在于仓库的 `PLAN.md` 中。

Kyokai 是一款跨平台远程桌面与加密服务隧道应用：通过内嵌的 EasyTier P2P 网络或直连地址查看并控制另一台电脑，或打开内置的 SSH、远程桌面、VNC 与 NanoKVM 会话。支持 Windows（x64、ARM64）、macOS（Apple 芯片、Intel）、Linux（x64、ARM64；X11 与 Wayland）以及 Android（`arm64-v8a`，Android 8.0+，仅控制端）。

| 文档 | 内容 |
|---|---|
| [user-guide.md](user-guide.md) | 逐步使用 Kyokai：连接、控制、服务、安全 |
| [architecture.md](architecture.md) | 进程、运行方式、包与 crate、FFI、本地 API、状态 |
| [security.md](security.md) | 机密存储、设备身份、临时密码、日志、剪贴板、威胁模型 |
| [networking.md](networking.md) | 内嵌 EasyTier 节点：设置、状态、信任、构建 |
| [protocol.md](protocol.md) | 会话线路协议：分帧、Noise 握手、OPAQUE 登录、消息 |
| [identity-and-access.md](identity-and-access.md) | 密码、权限、准入与被控端确认、固定的密钥、速率限制 |
| [remote-desktop.md](remote-desktop.md) | 查看并操作被控端：视频、画质、输入、剪贴板、声音、主机状态 |
| [cli.md](cli.md) | `kyokai` 命令行：命令、输出、退出码、机密、截图 |
| [remote-services.md](remote-services.md) | 通过隧道使用被控端自身的 SSH、远程桌面与 VNC，以及保存的登录信息 |
| [gui.md](gui.md) | 界面结构、措辞、托盘、语言、Android 控制端 |
| [upstream.md](upstream.md) | 已核实的上游契约与特殊行为：MyGo、EasyTier、RustDesk |
| [third-party.md](third-party.md) | 复用的代码与依赖、许可证与义务 |
| [platform-notes.md](platform-notes.md) | 各平台已实现与已验证的内容 |
| [acceptance.md](acceptance.md) | 规格中的测试场景与双机验收，附证据 |
| [development.md](development.md) | 环境、命令、开发流程、可行性验证 |
| [ci-cd.md](ci-cd.md) | 工作流、secrets、上游更新流程 |
| [packaging.md](packaging.md) | 构建脚本、产物、签名、许可证 |
| [translation-guide.md](translation-guide.md) | 镜像规则与术语表 |
| [version-history.md](version-history.md) | 各版本及其固定的上游版本 |
| [functions/INDEX.md](functions/INDEX.md) | 各包与各 crate 的职责和关键声明 |

## 固定版本

| 组件 | 版本 | 依据 |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo | v1.0.0-beta.11 | `go.mod` |
| Rust | 1.100.1 | `rust-toolchain.toml` |
| EasyTier（已内嵌） | v2.7.1，预发布版，提交 `0d9c52b` | `third_party/upstream.json` |
| RustDesk（所复用代码的来源） | 1.5.5，提交 `c8fcee5` | `third_party/upstream.json` |
