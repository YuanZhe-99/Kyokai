# 命令行

`kyokai` 是 Kyokai 面向交互操作与自动化脚本的命令行客户端（代码包 `internal/ctl`）。每条命令通过本地 API（[architecture.md](architecture.md#本地-api)）向本机引擎发起一次请求并输出结果；它与图形界面享有完全相同的权限边界，遵循同样的对端凭据鉴权与保护模式限制。

## 运行方式

| 平台 | 路径 |
|---|---|
| Windows | 应用目录下的 `bin\kyokai.exe`（标准安装位于 `%LOCALAPPDATA%\Programs\Kyokai\bin\kyokai.exe`） |
| macOS | `/Applications/Kyokai.app/Contents/Resources/bin/kyokai` |
| Linux | 应用目录下的 `bin/kyokai`（`.deb` 安装位于 `/opt/kyokai/bin/kyokai`，`install.sh` 位于 `~/.local/share/kyokai/bin/kyokai`） |

安装程序不会自动修改 `PATH`，如需全局直接调用请自行将该目录加入 `PATH` 或创建软链接。`kyokai-svc ctl COMMAND …` 是完全等价的别名。

默认情况下，命令自动连接当前运行的用户引擎（若已安装特权助手则连接助手套接字）。可通过 `--socket PATH` 显式指定套接字，或设置 `KYOKAI_PROFILE` 访问隔离的开发实例。

执行 `kyokai help` 查看全部子命令，执行 `kyokai help COMMAND` 或 `kyokai COMMAND --help` 查看具体参数。所有选项标志均放在子命令名之后。

## 输出与退出码

默认输出面向人工阅读；传入 `--json` 则直接输出本地 API 的原始 JSON 响应（`screenshot` 输出文件路径与大小，`move` 输出设备 ID 与目标套接字）。流式命令（`watch`、`watch-status`、`tunnel`、`logs`）不接受 `--json`，`backup --json` 仍只将加密身份写入目标文件。JSON 结构遵循本地 API 版本 2，仅以向后兼容的方式新增可选字段。

| 退出码 | 含义 |
|---|---|
| 0 | 执行成功（含显示帮助） |
| 1 | 运行时或操作失败 |
| 2 | 未知命令或参数错误 |
| 3 | 目标套接字上无引擎监听 |
| 4 | 引擎拒绝了该请求（输出信息说明原因） |

## 机密传递

密码、网络密钥、口令等敏感内容只能通过环境变量或标准输入提供，绝不接受命令行参数（防止被本机其他进程读取）。传入 `--secret-stdin` 可从标准输入的第一行读取对应机密以替代环境变量。

| 环境变量 | 读取该变量的命令 |
|---|---|
| `KYOKAI_PASSWORD` | `connect`：被控端密码（留空则无密码请求被控端确认） |
| `KYOKAI_PERMANENT_PASSWORD` | `permanent`；关闭保护模式时的 `protect` |
| `KYOKAI_NETWORK_SECRET` | `network-set`、`network-profile`（未设置时保留已保存密钥） |
| `KYOKAI_BACKUP_PASSPHRASE` | `backup`、`restore` |
| `KYOKAI_SERVICE_PASSWORD` | `credentials-set` |

## 命令一览

| 分组 | 命令 |
|---|---|
| 此设备 | `status`、`id`、`password`、`regenerate`、`permanent`、`name-set`、`access`、`password-grants`、`trusted`、`untrust`、`backup`、`restore`、`reset-identity` |
| 网络 | `network`、`network-set`、`networks`、`assistant`、`network-profile`、`network-remove`、`network-direct`、`network-transport`、`network-fec`、`network-restart`、`network-backend`、`cores`、`core-install` |
| 会话与设备 | `connect`、`identify`、`close`、`allow`、`deny`、`forget`、`remove`、`devices`、`route-add`、`route-remove`、`route-prefer`、`screenshot`、`watch`、`watch-status` |
| 密钥、隧道与登录 | `keys`、`keys-generate`、`keys-remove`、`authorized`、`authorized-add`、`authorized-remove`、`tunnel`、`credentials-set`、`credentials-get`、`credentials-forget` |
| 引擎与助手 | `background`、`helper-update`、`move`、`capture-show`、`no-logs`、`protect`、`clipboard-mine`、`legacy-ai-clear`、`logs`、`shutdown` |
| 帮助与版本 | `help`、`version` |

常见用法说明：
- `id` 输出本机统一 `4x4` `NodeID`（例如 `e4a9 1c08 7b3d 2f10`），传入 `--legacy` 则输出 9 位旧版兼容 ID（`--json` 输出 `device_id`、`node_id`、`node_id_formatted` 与 `legacy_device_id`）。
- `assistant` 查看 EasyTier MyGo 组网助手连接状态、宿主 `NodeID`、数据面类型、共享 EasyTier/Tailscale 网络、在线节点及过滤代理网卡后的直连地址，或通过 `--enabled true|false` 与 `--keep-legacy-broadcast true|false` 更新配置。
- `connect`、`tunnel`、`forget`、`remove`、`route-*`、`credentials-*` 与 `watch-status` 的 `--device` 参数同时接受 `4x4` `NodeID`（空格分隔、连字符、`mg:` 前缀或连续 16 位十六进制）与 9 位旧版 ID；`connect` 与 `tunnel` 的 `--device` 还直接接受 IP 或域名地址（`MyGo-Network/nodeid.ParseTarget`），未指定设备 ID 时自动先执行 `session.identify`。
- `devices` 列出已知设备及其保存的路径（图形界面自定义的本地别名保存在 `gui.json` 中）。
- `tunnel --listen PORT` 将被控端的 SSH、远程桌面或 VNC 映射至本机回环地址（`127.0.0.1`），每个入站连接开启一条加密隧道。省略 `--listen` 时则直接桥接标准输入输出，供 OpenSSH `ProxyCommand`（含 `sftp` 与 `scp`）使用：
  ```bash
  sftp -o ProxyCommand="kyokai tunnel --device e4a91c087b3d2f10 --service ssh" user@kyokai
  ```
- `access -require-pq true|false` 配置**强制使用后量子加密**（[identity-and-access.md](identity-and-access.md)）。`keys-generate` 生成后量子 ML-DSA-65 登录密钥并输出 `kyokai-mldsa65` 公钥行；`authorized-add` 仅接受 `kyokai-mldsa65` 公钥并拒绝新的 `ssh-ed25519` 密钥。`status` 显示后量子指纹（`pq_fingerprint`）、策略开关（`require_pq`）以及每个会话的 `pq` 与 `pq_identity` 标志。
- `move --socket SOURCE --to DESTINATION` 在用户引擎与特权助手之间迁移加密存储，采用与服务端鉴权一致的规范化路径校验（Windows 忽略大小写），在清空源端前核验对端运行方式相反且已导入一致的设备 ID 与公钥指纹（[run-modes.md](run-modes.md)）。
- `watch` 监控活动桌面会话的帧率、帧间隔、主机统计及可选模拟输入。
- `legacy-ai-clear` 清理早期版本遗留的已停用 AI 本地文件与密钥。

## 截屏

`kyokai screenshot --id N --out FILE.png [--display D]` 从控制端会话 `N`（由 `connect` 返回）抓取下一幅完整画面并保存为 PNG 文件。该命令需要会话的 `view-screen` 权限，会主动向被控端请求新的关键帧并在本地解码，即使屏幕完全静止也能获得完整图像；若 10 秒内未收到画面则报错退出。
