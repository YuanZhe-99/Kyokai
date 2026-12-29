# 运行方式

Kyokai 始终保持图形界面无特权运行。管理员授权仅在安装或卸载可选特权助手（或更新未签名开发版助手）时出现**一次**，启动图形界面绝不请求提权。

## 三种运行方式

| 运行方式 | 前提条件 | 引擎位置 | 额外能力 |
|---|---|---|---|
| **免授权**（默认） | 无 | 图形界面的用户级子进程 | 当前已登录用户的普通桌面 |
| **随界面** | 安装一次特权助手 | 运行于特权助手内，仅界面附着期间提供被控服务 | Windows：管理员提权窗口（UIPI）、UAC 安全桌面与锁屏；macOS/Linux：系统托管交互式控制台会话 |
| **后台服务** | 同一特权助手 | 随系统开机常驻特权助手 | 系统登录前即可连接（无人值守时仅允许固定密码或授权密钥） |

特权助手在 `state/mode.json` 中记录模式开关（`helper.background`）。只要有图形界面维持 `session.attach` 流连接，助手即受理所有已启用登录方式；无界面附着时，**后台服务**仅受理固定密码与授权密钥的无人值守登录，**随界面**则停止被控服务并结束活动被控会话（[identity-and-access.md](identity-and-access.md)）。

## 模式切换

在**设置 › 运行方式**中可在三种模式间无缝切换：

1. **迁入特权助手模式**：从**免授权**切换出去时，若未安装助手则执行一次管理员安装提示，若助手版本落后于当前应用则先触发[签名自动更新](#更新)，随后通过 `localapi.MoveStore` 迁移加密存储：
   - 双方校验运行模式相反（用户端对助手端）且版本与构建号一致；`MoveStore` 拒绝迁出 `denied` 或 `unreadable` 源存储，也拒绝迁入非 `os-store` 目标，避免锁定或临时身份被滞留。
   - 源端使用一次性口令将全部机密（`secrets.bin`）、`device.json`（及若仍残留的旧版 AI 状态文件）以及**完全无日志**模式下的内存连接历史打包加密导出（`store.export`，版本 2 文档）。
   - 目标端先确认具备持久化存储，暂存状态文件，最后原子提交 `secrets.bin`（`store.import`），重新打开存储核验已导入的设备密钥，随后才移除既有 `moved.json` 标记并开放服务。任一文件操作失败都会回滚已改文件。
   - 仅当目标端确认了预期运行模式、版本、构建号、持久化 `os-store`、非空设备 ID（`MyGo-Network/nodeid.LocalNodeID()` 在用户态与特权助手模式下生成一致的 `4x4` `NodeID`，且 `store.clear` 同时接受 `16` 位十六进制 `NodeID` 或 `9` 位旧版 ID）以及与源端完全一致的公钥指纹后，源端才会结束被控会话、写入指向目标模式的 `moved.json`、清空自身副本并退出（`store.clear`）。若复制确认后清空失败，源端保留文件但禁用入站被控服务，确保不会双端同时以同一身份提供服务。
2. **驻留引擎与冲突保护**：迁移绝不未经确认覆盖已有历史记录（受信任设备、已知主机、网络、固定密码、密钥或已保存凭据）的另一份身份，界面会提示用户二选一。目录中存在 `moved.json` 的引擎启动后进入**驻留**状态——不新建身份、拒绝入站会话，仅接受恢复操作（`store.import` 或经用户确认的 `store.forget_move`）、合法更新与操作者卸载请求。损坏的 `moved.json` 会阻止正常启动，防止静默生成重复身份。
3. **随界面与后台服务互切**：直接通过 `helper.background` 切换，无需迁移存储。
4. **切回免授权**：先将存储反向迁回用户引擎，再通知助手免弹窗自卸载（`helper.remove`，仅在必要时回退管理员提示）。命令行亦可通过 `kyokai move --socket SOURCE --to DESTINATION` 执行相同迁移。

界面退出时仅关闭自身进程（若附着于助手，则立即请求 `sessions.close_controllers` 结束控制端会话；未主动通知时助手会在最后一个界面断开 15 秒后自动清理）。

**自动清理闲置旧存储**：启动后一旦附着引擎确认持有带有效设备 ID 的持久化 `os-store` 身份（临时存储异常、模式切换或助手更新期间跳过），界面会清理中断切换遗留的未用模式存储——附着助手时清理旧用户存储，附着用户引擎时先更新并移除闲置助手（`KYOKAI_PROFILE` 开发实例跳过）。若闲置模式存有设备、网络或固定密码而当前模式为空，则由用户决定保留哪一份。

## 特权助手（Windows）

`kyokai-svc helper install`（经 UAC 提权）将 `kyokai-svc.exe` 与 `kyokai_core.dll` 复制到仅管理员可写的 `%ProgramFiles%\Kyokai\helper`，以受保护 DACL 创建 `%ProgramData%\Kyokai`（允许本机用户访问 `ctl.sock`，同时将 `%ProgramData%\Kyokai\state` 锁定为仅 `SYSTEM` 与 `Administrators` 可访问），在 `state\helper.json` 中记录安装者为**操作者（operator）**，为 `kyokai-svc.exe` 添加入站防火墙规则（`Kyokai helper`），并注册以 `LocalSystem` 自动启动且故障自重启的 Windows 服务 `KyokaiHelper`（`kyokai-svc run --host helper`）。

- 状态与机密存放在 `%ProgramData%\Kyokai\state`，由 `LocalSystem` DPAPI 加密。
- `%ProgramData%\Kyokai\ctl.sock` 仅授权 `SYSTEM`、操作者及本机 `kyokai` 组成员（[security.md](security.md)）。
- `helper status` 直接查询服务控制管理器，无需提权也不拉起控制台进程；`helper uninstall` 移除服务、防火墙规则、程序文件与套接字（`--purge` 同步删除 `state`）。

## 特权助手（macOS）

macOS 应用包在 `Contents/Resources/bin` 内自带 `Kyokai Helper.app`（`com.yuanzhe.kyokai.helper`，`LSUIElement = true`），内置 `kyokai-svc` 与 `libkyokai_core.dylib`，以便 macOS 系统设置将助手的屏幕录制与辅助功能授权独立归类为 **Kyokai Helper**。

- `kyokai-svc helper install --from BIN --operator-uid N`（经 `osascript` 提示一次管理员授权）使用 `ditto --noacl --noextattr` 将 `Kyokai Helper.app` 复制到 `/Library/Application Support/Kyokai`（`chmod -R -N` 清除 ACL 并设为 root 所有 `u=rwX,go=rX`），创建 root 独占的 `state`，记录操作者 UID 到 `state/helper.json`，并加载两项 `launchd` 任务：
  - 系统守护进程 `com.yuanzhe.kyokai.helper`（以 `root` 身份开机运行 `run --host helper`）。
  - 位于 `/Library/LaunchAgents` 的启动代理 `com.yuanzhe.kyokai.agent`（`agent --socket …`，运行于各图形用户会话及登录窗口）。
- 机密存于 `state`，主密钥存于系统钥匙串；`ctl.sock` 仅授权 `root`、操作者与本机 `kyokai` 组。
- `helper uninstall` 卸载两项任务并删除组件包与套接字（`--purge` 同时清除 `state` 与系统钥匙串项）。

## 特权助手（Linux）

`kyokai-svc helper install --from BIN --operator-uid N`（经 `pkexec` 提示一次管理员授权）将 `kyokai-svc` 与 `libkyokai_core.so` 复制到 root 独占的 `/usr/local/lib/kyokai/helper`，将操作者 UID 与应用目录记录到 root 独占的 `/var/lib/kyokai/helper.json`，并安装两份 `systemd` 单元：

- 系统服务 `kyokai-helper.service`（以 `root` 身份开机运行 `run --host helper`，自动管理 `/run/kyokai` 套接字目录与 root 独占的 `/var/lib/kyokai` 状态目录）。
- 位于 `/etc/systemd/user` 的全局用户服务 `kyokai-agent.service`（`agent --socket /run/kyokai/agent.sock`，绑定 `graphical-session.target`，全局启用并在当前运行的用户管理器中立即启动）。

由于 `root` 没有桌面密钥环，Linux 助手使用 `systemd-creds` 将主密钥密封于 `/var/lib/kyokai/master.cred`（基于主机凭据密钥及可用 TPM），使**后台服务**在无人值守重启后无需解锁桌面即可自动恢复身份与网络。`ctl.sock` 仅授权 `root`、操作者与本机 `kyokai` 组。Linux 显示管理器（GDM、SDDM）不允许外部程序采集登录欢迎界面，因此代理在图形用户会话启动后工作。`helper uninstall` 停用并移除两份单元、程序文件与套接字（`--purge` 同步删除 `/var/lib/kyokai`）。

## 会话代理

在特权助手模式下，桌面采集、编码、输入注入、显示模式切换与剪贴板交互均交由独立的会话代理（`kyokai-svc agent`）执行，从而隔离核心网络引擎与图形会话，并确保特权助手永不解码远程媒体：

- **Windows**：`KyokaiHelper` 作为 `LocalSystem` 运行于无桌面的 Session 0，每隔 2 秒检测活动控制台会话并在其中拉起 `kyokai-svc agent`（位于 `winsta0\default`，会话切换时自动重建）。代理每 500 ms 跟随当前活动输入桌面（普通桌面、UAC 安全桌面或锁屏）。双方通过两条随机命名的单向命名管道通信（首次实例创建 + `SYSTEM` 独占 DACL，双向核对进程 PID）。为避免以 `SYSTEM` 身份解码远程剪贴板图片，代理使用活动控制台用户的非提权受限令牌（`WTSQueryUserToken` / `TokenLinkedToken`，4 秒超时）拉起受保护的 `kyokai-svc clip-image` 解码 PNG；剪贴板文件读写亦模拟控制台用户身份执行。代理日志写入 `logs/agent.log`。
- **macOS 与 Linux**：`launchd` 或 `systemd --user` 在用户图形会话中启动代理并连接 root 独占的 `agent.sock`。助手核验连接方可执行路径（Linux `/proc/<pid>/exe`，macOS `LOCAL_PEERPID` + `proc_pidpath`）及活动控制台/座席 UID（Linux 要求 `/run/systemd/seats/seat0` 存在唯一非零 `ACTIVE_UID` 与连接方一致；macOS 允许当前桌面用户或登录窗口下的 `root`）。无特权的用户会话代理直接解码入站剪贴板 PNG（以 `root` 运行时拒绝解码）；macOS/Linux 助手禁用剪贴板文件共享。Unix 代理断线后自动以新套接字重连并将日志转发给助手。
- **会话协调**：`MyGo-Helper/sessionagent` 校验套接字或管道参数并约束剪贴板与显示请求。新代理连入时，助手立即终止旧代理的挂起调用与流并忽略迟到响应。视频经由 4 帧有界通道回传并受 `video.targets`（帧窗口、目标帧率、码率、拥塞状态）调节；输入异步转发而不阻塞网络线程。暂无代理在线时，查看器显示**Kyokai Helper 准备中**占位提示并自动重试。macOS 助手模式下，**设置 › 访问 › 隐私权限**反映代理自身的 TCC 授权状态，并提供**重启 Kyokai Helper**（`helper.agent_restart`）使新授予权限立即生效。

## 更新

应用自更新需在已建立引擎连接的前提下执行，并仅替换应用程序目录而不直接覆盖特权助手的受保护副本：替换文件期间，图形界面暂停重连自身拉起的用户态子进程引擎（若安装失败则恢复原连接循环；常规重连从 2 秒起步，界面隐藏时退避延长至最高 30 秒，可见性变化会立即唤醒重试），而独立安装的特权助手服务全程保持附着关系与被控准入策略不变。更新后的图形界面一旦附着到版本落后（旧版本或不同 VCS `build` 号）的助手且当前无活动会话，便会自动请求签名更新（`helper.update`）而无需弹窗；**设置 › 运行方式**也提供手动**更新**按钮：

- **Windows 与 Linux**：签名发布版在链接时置位 `internal/bundlesig.RequireSigned`、内置 `release.pub`（Ed25519；配置 `release.pqpub` 后同步启用 ML-DSA-65 混合双签），并在 `kyokai-svc` 同目录附带 `bundle.json` 与 `bundle.sig`（及可选 `bundle.pqsig`）。收到 `helper.update` 后，助手仅从安装时记录的本地 `app_dir` **单次读取**组件包，校验签名、平台与架构匹配、不降级（同版本重建须具不同构建号）及全部必需文件的 SHA-256，在打开的目录句柄下暂存这批已校验字节，事务性地替换运行文件（重命名失败时逆序回滚）并退出交由服务管理器重启新版本。未签名开发构建需要显式管理员授权提示。
- **macOS**：助手先将记录的 `app_dir` 中 `Kyokai Helper.app` 复制至 root 独占暂存目录（清除 ACL 与扩展属性），使用 `codesign --verify --deep --strict` 按已安装副本的指定要求（同一包 ID 与 Team ID）校验代码签名并确认不降级，再原子替换并重启守护进程与代理。临时（ad-hoc）签名无法满足指定要求，须经管理员弹窗更新。

## 自停用

安装助手时会在 `helper.json` 中记录应用程序目录（`app_dir`）。若相隔 1 分钟的连续两次检查均确认该本地安装路径下的 `kyokai-svc` 已不存在（配置缺失、父目录不可用、符号链接、权限错误或路径变动都会打断计数），助手会自动删除服务/单元、套接字、状态并安排清理自身文件，确保卸载 Kyokai 后不留孤立后台服务。由于 AppImage 挂载路径是临时的，从 AppImage 安装的助手记录空 `--app-dir=` 而不触发自停用（切回**免授权**即可干净移除）。
