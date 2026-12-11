# 线路协议

控制端经由 EasyTier 数据面连接被控端的引擎：TCP 连到被控端的虚拟 IPv4 地址、端口 47310（[networking.md](networking.md)），
或者按地址连接时，用普通 TCP 连到被控端自己的地址（未写端口时为 47310）。两条路径都不可信，所以会话在其上做端到端的认证与加密，两者相同。协议版本为 10（版本 2 加入了 AI 与剪贴板消息，版本 3 加入了会话操作，版本 4 加入了键盘模式的扫描码按键事件与剪贴板中的文件，版本 5 加入了不使用密码的请求，版本 6 加入了被控端唯一的 AI 记录与共享草稿，版本 7 加入了编码清单与查看者的编码，以及被控端统计信息中的编码时间，版本 8 加入了帧确认与视频流描述中的编码器，版本 9 加入了被控端的声音，版本 10 加入了 `hear-sound` 权限与 10 毫秒的声音数据包）。

## 分帧

每帧是 2 字节大端长度加上相应字节（最多 65 535）。前三帧是 Noise 握手消息；之后的每一帧都是一条 Noise 传输消息，其明文
是一个 JSON 文档、一个媒体分片（见下文），或超过一帧的 JSON 文档的一部分：字节 `0x02`、该部分的序号与部分总数（各 u16，大端），
然后是一段内容。一个文档的各部分按顺序到达，一次一个文档，总计最多 4 MiB；其他任何情况都会关闭会话。

## 握手

Noise `XX_25519_ChaChaPoly_BLAKE2s`，前言（prologue）为 `kyokai/session/v1`。双方每个会话都使用新的 X25519 静态密钥，
并通过签名它来证明自己的设备身份。

| 帧 | 方向 | Noise | 载荷（JSON） |
|---|---|---|---|
| 1 | 控制端 → 被控端 | `e` | 无 |
| 2 | 被控端 → 控制端 | `e, ee, s, es` | `host_hello`：协议、产品版本、源码地址、设备密钥、签名，以及从 0.6.11 起被控端用户在其网络中显示别名时的别名（`name`，[identity-and-access.md](identity-and-access.md) 的“别名”） |
| 3 | 控制端 → 被控端 | `s, se` | `client_hello`：协议、产品版本、设备密钥、签名、请求的权限、两个 OPAQUE 凭据请求（或者不带凭据请求、附上控制端的说明 `about`，表示不使用密码而请求同意），恢复会话时还有恢复令牌、登录密钥的证明（见“密钥登录”）、隧道的服务（见“隧道”），以及状态查看的 `watch`（见“状态查看者”） |

签名是设备密钥对 `kyokai/noise-static/v1` 加上发送方 Noise 静态公钥所做的 Ed25519 签名。为了知道一个地址上是哪台设备，
控制端发送第 1 帧、读取第 2 帧、检查其签名后关闭连接（`session.identify`；控制端也以此探测已知被控端的地址，[networking.md](networking.md)，
“路径”）；被控端不会为此保留会话。控制端走哪条路径不会改变线路上的任何内容。若被控端的设备密钥推导不出控制端
所拨打的设备 ID，或者与控制端为该 ID 固定的密钥不同，控制端会拒绝它
（[identity-and-access.md](identity-and-access.md)）。输入了密码时，它只向已固定密钥的被控端提供登录密钥；并且只在以下情况接受结果：它没有使用密码而请求同意、被控端证明了密码
（自己的 OPAQUE 收尾成功），或被控端的密钥早已固定——密钥登录从不证明被控端的身份。否则这次尝试以 `wrong-device` 失败，并尝试下一条路径。
帧确认与光标只以最新的值等待发送，pong 与延迟回显各只排一次；其他紧急消息上限为 32 MiB，占满即视为会话中断。无论结果授予了什么，它只持有自己请求的权限。`host_hello` 携带被控端的源码地址，由控制端显示（AGPL-3.0 第 13 条）。

## 后量子加密

从 0.8.4 起，双方在不增加往返的前提下加入一层混合后量子保护，以 `pq-kem` 与 `pq-identity`
宣告（见兼容性）。第 2 帧的 `host_hello` 携带 `pq_kem`（`{alg: "ml-kem-1024", ek}`：每个连接新生成的
ML-KEM-1024 封装密钥，FIPS 203），以及被控端的 `pq_device_key`（其 ML-DSA-65 验证密钥，FIPS 204）与
`pq_signature`（对 `kyokai/pq-static/v1`、发送方 Noise 静态密钥、其 Ed25519 设备密钥与 `ek` 的
ML-DSA-65 签名）。支持 `pq-kem` 的控制端以信封 `{protocol, pq_kem: {alg, ct}, pq_sealed}` 作为第 3 帧：
ML-KEM-1024 密文，以及用 ChaCha20-Poly1305 封装的 `client_hello`，其密钥由 HKDF-SHA256 从 KEM 共享
秘密派生，以 h2 与 `ct` 为盐。其 `client_hello` 附带自己的 `pq_device_key` 与 `pq_signature`（对其 Noise
静态密钥、Ed25519 密钥与 `ct` 签名）。握手之后，每个明文加密两次：先用 ChaCha20-Poly1305，密钥按方向
由 KEM 秘密与最终 Noise 握手哈希派生（`kyokai/pq-transport/c2h/v1` 与 `…/h2c/v1`，计数器 nonce），再由
Noise 加密，因此一个明文最多 65 503 字节。OPAQUE 的上下文改为握手哈希与 KEM 秘密的 HKDF。被录下的会话
只有在 X25519 与 ML-KEM-1024 同时被攻破时才会泄露。

有 `pq-identity` 时，双方在 Ed25519 签名之外再检查对方的 ML-DSA-65 签名；控制端把被控端的 ML-DSA-65
密钥与其设备密钥一同固定，被控端对受信任的控制端同样如此。一旦固定，对方不带该密钥或换了密钥都会作为
密钥已更改被拒绝（不允许降级）。不带这些标记的对方走上面的经典握手，双方都把会话显示为经典加密；开启
“强制使用后量子加密”（[identity-and-access.md](identity-and-access.md)，“后量子策略”）时，控制端拒绝这样的
被控端，被控端拒绝这样的控制端（`denied`），会话以 `pq-required` 失败。

## 密码认证

OPAQUE（`opaque-ke` 4：Ristretto255、使用 SHA-512 的 TripleDH、Argon2id）在 Noise 通道内运行，以被控端的设备密钥为服务器标识（记录在任何控制端出现之前就已存在）、
以 Noise 握手哈希为上下文，因此一次登录无法被重放到另一个通道。被控端有两个槽位：临时密码与固定密码；控制端为每个槽位
各发送一个凭据请求，二者都来自用户输入的同一个密码。

| 帧 | 方向 | 消息 |
|---|---|---|
| 4 | 被控端 → 控制端 | `challenge`：每个槽位一个凭据响应；未设置的槽位以伪造记录应答，因此控制端无法得知哪些槽位存在 |
| 5 | 控制端 → 被控端 | `login`：被密码打开的槽位及其凭据终结消息，以及控制端的说明（`about`：别名、厂商、型号、系统）；两个都打不开时不带槽位 |
| 6 | 被控端 → 控制端 | `verdict`：接受并附上授予的权限、恢复令牌、被控端的说明（`about`）以及控制端如何接入（`via`：`key` 并附上接入所用的 `key`、`password`、`confirmation` 或 `resume`；0.4.0 不发送），或以原因名称拒绝（`password`、`denied`、`timeout`、`busy`、`rate-limited`、`absent`：无人能确认，`service-down`：隧道的服务没有应答） |

一次失败的 `login` 计为一次失败（[identity-and-access.md](identity-and-access.md)）。拒绝的被控端会冲刷其结果，并保持连接打开，直到控制端关闭它（最多 3 秒）：否则在关闭套接字时丢弃未发出字节的数据面会让拒绝原因丢失。密码正确后，若请求在密码授予的权限之内，被控端立即答复，
否则先请它的用户确认（最多 60 秒）再给出结果。不带凭据请求的 `client_hello` 跳过第 4、5 帧：被控端请它的用户确认，并以第 4 帧发送结果。

## 密钥登录

对声明了 `key-login` 的被控端，控制端（恢复会话时也一样：被控端先检查令牌，引擎重新启动后已不认得它时，由密钥重新登录）在 `client_hello` 中加入 `keys`：它提供的每把密钥一项
`{key, signature}`，即 Ed25519 公钥，以及它对 `kyokai/key-login/v1` 后接 h2、被控端设备密钥与控制端设备密钥（各 32 字节）
所做的签名，二者都是 base64。h2 是第 2 帧之后的 Noise 握手哈希：被控端在写出第 2 帧后立即读取，控制端在读入第 2 帧后立即读取，
因此一份证明只在它自己的通道中、在这两台设备之间成立。带密钥时，问候消息中也附上控制端的说明（`about`），因为密钥可能在任何登录
之前就让它接入。被控端最多查看 8 份证明（[identity-and-access.md](identity-and-access.md)，“密钥”）：能接入的密钥跳过第 4、5 帧，
结果随即发出，请求更多权限时则在被控端用户决定之后发出；否则如上继续密码登录（或不带密码的请求）。证明不成立的可连接密钥以
`password` 拒绝。提供了密钥的控制端等待第一个答复的时间与等待确认相同。

## 恢复会话

意外断开的连接（不是 `bye`）可在断开后的 60 秒内恢复（恢复后再次断开的会话重新有 60 秒）：控制端立即重新拨号，之后每 3 秒一次，并发送上一次结果中的令牌。令牌只能使用一次，与控制端的
设备密钥绑定，只保存在被控端内存中，在其会话存续期间以及被控端发现断开后的 60 秒内有效；告别、被控端的“断开连接”、撤销权限或会话被取代都会使它作废，
即使那个会话还在关闭中。有效的令牌会让被控端对第 3 帧立即回以接受的结果（相同权限，无需密码与确认，
并附新令牌），并结束它所恢复的会话——被控端可能还没发现那个会话已断开（否则它会一直占着采集与编码器，直到空闲时限；与任何断开之后一样，该控制端启动的 AI 任务会暂停）；恢复从不会因繁忙被拒绝，因为它取代的是那个会话的位置。其他情况回到正常登录，它与第一次尝试一样带着控制端的密钥与给定的密码：引擎重新启动过的被控端（例如更新了助手）不认得任何令牌，控制端会重新登录而不询问任何人，除非它当初是靠被控端用户的回应进入的。断开时正在传输的内容不会重发。

对声明了 `move` 的被控端，恢复会话的控制端在 `client_hello` 中加上 `move: true`：会话迁移到这条连接，旧会话结束时被控端不会暂停该控制端的
AI 任务。除此之外，这与其他恢复一样：它的视频重新开始（采集与编码器），旧连接上的任何东西都不会移交过来。隧道的恢复方式不同（见“隧道”）。

## 会话消息

结果为接受之后，双方交换 `{"type": …}` 文档：每 5 秒一次 `ping` / `pong`，对端安静满一秒时也立即发送（因此静默的路径约 3 秒就能发现，
[networking.md](networking.md)，“切换路径”），以及 `bye`。结束会话的一方（会话被关闭，或其引擎停止：
引擎停止前结束所有会话，最多等待一秒）发送 `bye`，并保持连接打开，直到另一方据此结束会话并关闭连接，或 500 毫秒过去：若先关闭，
另一方的下一次写入会失败，它会把连接当作丢失并尝试恢复。15 秒内没有任何帧的会话会被关闭。
视频与输入见“媒体”，AI 任务见其单独一节。

运行中的会话把明文交给它自己的写入器，从不等待网络。写入器先发送紧急的内容——视频分片与文件内容以外的一切——并在其间穿插视频分片；
视频流的说明（`video-start` 与显示器消息）在视频分片中保持其位置，位于旧视频流的帧之后、新视频流的帧之前；排队的视频与文件明文
达到 8 个或更多时，文件内容等待，因此复制既不会占满内存，也不会阻塞输入。因此消息可能先于一帧剩余的分片到达；接收方本来就接受
一帧的分片之间穿插的其他明文，与声音一样。

## 媒体

以字节 `0x01` 开头的明文是媒体分片，而不是 JSON：帧号（u32）、分片序号与分片数（各 u16）、标志（第 0 位：关键帧）以及以微秒计的
显示时间（u64），均为大端，之后是帧的一部分。一帧按需拆成若干分片，在另一端重新拼合；较新帧的分片会丢弃尚未拼完的旧帧
（最新帧优先），超过 64 MiB 的帧会被丢弃。会话开始时，控制端发送 `{"type": "codecs", decode, i444}`：它能解码的编解码器（经 Media Foundation 或 VideoToolbox 的
`h264` 与 `hevc`，经 Media Foundation 的 `vp9`，软件的 `vp9-sw`、`av1` 与 `vp8`，以及 NanoKVM 自己的画面 `mjpeg`），以及其中能以全彩解码的（`vp9-sw`、`av1`；旧版本不带此字段）。
被控端回复 `{"type": "codec-offer", codecs}`：它能发送且控制端能解码的编码，按它的顺序；控制端可以用 `{"type": "codec", codec}`
选择其中之一（`auto`，或清单中的名称；其他名称不改变任何东西），并用 `{"type": "audio", on}` 请求被控端的声音（被控端只发给获得 `hear-sound` 的
控制端，以字节 `0x04` 开头的明文，后接一个 48 kHz 立体声、10 毫秒的 Opus 数据包，静音时不发送，发送某帧的一个分片时已在等待的数据包在
该帧下一个分片之前发出，[computer-use.md](computer-use.md)“声音”）；恢复的控制端
会在发送其 `codecs` 之前再次发送查看者的 `quality`、`codec`、`audio` 与 `lock-after`。
查看窗口切换硬件编解码时，控制端再次发送 `codecs`（关闭期间只列软件编解码器）；被控端改用其中最好的一个。
被控端在第一帧之前发送 `{"type": "video-start", codec, width, height, i444, encoder, hardware}`（`i444` 与 `hardware` 仅在为真时出现；`encoder`：`videotoolbox`、`media-foundation`、`libvpx` 或 `libaom`，由编码器自己报告，测试图案不带此字段；声明了 `recovery` 的被控端会在测试图案的 `video-start` 中加上 `placeholder`：`asleep`、`no-display`、`agent`、`no-encoder`、`retrying`、`no-codec`、`cannot-capture` 或 `nanokvm`；声明了 `resolution` 的被控端加上 `size`，即正在生效的分辨率选择：`auto`、`native`、`2160`、`1440`、`1080` 或 `720`）。每帧的最后一个分片到达时，控制端发送 `{"type": "received", frame}`（该帧的编号）；被控端只在未确认的帧少于其窗口允许的数量时发送新帧（3 至 12，由帧率与路径的往返时间决定，[computer-use.md](computer-use.md)“视频”），只接受对它已发送且尚未确认的帧的确认，并且无论确认多久才到都等待：每个控制端（协议 10）都通过有序、可靠的流确认每一帧，因此确认迟到意味着路径慢，而不是帧丢失（断开的连接会在空闲时限时结束）。控制端可以发送
`{"type": "key-frame"}`（被控端随后重新说明视频流、其显示器与编码清单，并发送关键帧，除非它上一个发出的关键帧尚未确认：那时等待那一个，这个请求既不强制再发一个，也不开始计算应有画面的时间）——即其界面的请求（打开时、丢失某帧或解码失败之后，以及在关键帧到达之前每秒一次），以及控制端在其队列丢弃帧期间自己的请求
（最多每秒一次，用它自己的计时器，因此没有帧到达时也会请求），以及发给声明了 `recovery` 的被控端的 `{"type": "no-picture", for_ms, why}`，即其查看窗口已 5 秒没有显示画面（`why`：`decode-error`、`waiting` 或 `stale`；最多每秒一次；被控端把它视为故障，除非其上一个关键帧尚未确认，或画面应到但未满 5 秒，[computer-use.md](computer-use.md)“视频”）——在拥有 `control-input` 时还可发送 `{"type": "input", event}`；发给声明了 `input-sync` 的被控端时，事件可以是 `{"kind": "sync", held: {scans, keys, buttons}}`，即控制端在停顿或恢复之后按住的按键（按扫描码与按名称）与按钮，被控端随即松开该会话按住的其他一切（最多 64 项，且都必须是已知的，否则丢弃）。发送视频期间，被控端每秒发送一次 `{"type": "test-delay"}`，控制端以 `reply: true`
回传；被控端还会发送 `{"type": "stats", delay_ms, fps, bitrate, encode_ms, frames}`（`encode_ms`：上一秒各帧从画面到编码完成的平均时间；`frames`：它在这一秒发送的帧数，0.4.0 不带此字段；声明了 `recovery` 的被控端加上 `video`：`live`、`dark`、`recovering` 或 `placeholder`）（[computer-use.md](computer-use.md)）；控制端可用
`{"type": "quality", preset, fps, i444, size, custom}` 设置画质，其中 `preset` 为 `speed`、`balanced`、`best`，
或发给声明了 `custom-quality` 的被控端时为 `custom`，`custom` 即其百分比（10 至 2000，同 RustDesk）；`fps` 是查看窗口的上限，解码不了那么多帧时更低；`i444` 表示在双方都支持时要求全彩（4:4:4）；
`size` 发给声明了 `resolution` 的被控端，用于选择分辨率（`auto`、`native`、`2160`、`1440`、`1080` 或 `720`）。控制端可向声明了 `lock-after` 的被控端发送
`{"type": "lock-after", on}`：拥有 `control-input` 时，被控端在会话结束时锁定屏幕。有多个显示器时，被控端还会发送 `{"type": "displays", list, current}`（各显示器的位置与尺寸，主显示器在前），控制端可以用
`{"type": "display", index}` 请求另一个显示器。向声明了 `dynamic-display` 的被控端，拥有 `control-input` 的控制端可发送 `{"type": "display-config", width, height, scale, restore, virtual_display}` 动态调整分辨率或创建 macOS 虚拟 Retina 显示器（`CGVirtualDisplay`），`restore` 为真时恢复原状。发送视频期间，被控端还会在指针移动时发送 `{"type": "cursor", x, y, visible}`，即以画面比例表示的指针位置；`visible` 表示它是否在所显示的显示器上。拥有 `control-input` 时，被控端在会话开始时发送
`{"type": "actions", ctrl_alt_del, blocked, privacy}`（阻止或隐私模式变化时也会发送），控制端可以发送 `{"type": "action", action}`，其值为 `lock`、`ctrl-alt-del`、`block`、`unblock`、
`privacy-on`、`privacy-off`，或在被控端声明了 `wake` 时为 `wake`（较旧的被控端改由控制端引擎发送一次 Shift 按下与松开）（[computer-use.md](computer-use.md)）。拥有 `clipboard` 时，任一端都会为本端复制的文本发送 `{"type": "clipboard", text}`（最大 1 MiB），为图片发送
`{"type": "clipboard-image", png}`（8 位 RGBA PNG 的 base64，最多 3 MiB、3840×2160）。拥有 `files` 时，任一端用 `{"type": "clipboard-files", id,
files}` 提供本端复制的文件，每个文件为 `{path, size, dir}`（名称之间用 `/` 分隔的相对路径；最多 1000 项、1 GiB）；
另一端用 `{"type": "files-get", id}` 接受，之后可以用 `{"type": "files-stop", id}` 请发送方停止，发送方用
`{"type": "files-cancel", id}` 放弃已被接受的提供（[computer-use.md](computer-use.md)，“文件”）。内容随后以明文发送：以字节 `0x03`
和提供的 id（u64，大端）开头，然后是字节：按顺序依次为该提供的每个文件，每个恰好 `size` 字节；较新的提供取代较旧的。只有在控制端可以查看屏幕时，被控端才发送视频：它的屏幕（以从 `codecs` 中选定的编解码器），或在它无法采集期间发送
320×180 的原始 RGBA 测试图案（编解码器 `raw-rgba`），声明了 `recovery` 的被控端从不把这种情况视为最终状态。

## 一个视图中的多个显示器

对宣告了 `multi-display` 的被控端，控制端可以发送 `{"type": "displays-watch", indices}`（被控端的
显示器序号，最多 16 个；空列表回到单个显示器）：被控端随后为每个显示器发送一路流，各有自己的编码器、
帧号、窗口与确认。每路流由带 `stream`（其显示器序号）的 `video-start` 描述，其帧以字节 `0x06` 开头的
明文传输，后跟流号（u8）与通常的媒体块头（帧 u32、块序号与块数 u16、标志 u8、时间 u64）。控制端以带
`stream` 的 `received` 确认，以带 `stream` 的 `key-frame` 或 `no-picture` 请求某路流的关键帧，并收到带
`display` 的 `cursor`（指针所在的显示器；`x` 与 `y` 是该显示器的比例）。一路流丢帧或等待关键帧绝不会
拖住其他流。输入事件的指针可以携带 `display`：被控端把 `x` 与 `y` 当作该显示器而非当前显示器的比例。
恢复的控制端在 `codecs` 之前再次发送 `displays-watch`。经本地 API，每路流的帧是数据包 17（`[17, stream,
flags, time u64, data]`，[architecture.md](architecture.md)）。

## 隧道

会话可以不承载桌面，而承载一条通往被控端自身某项服务的隧道（[remote-services.md](remote-services.md)）。对声明了 `tunnel` 的被控端，
控制端在 `client_hello` 中指明服务（`tunnel`：`ssh`、`rdp` 或 `vnc`），并只请求它的权限（`use-ssh`、`use-rdp` 或 `use-vnc`）；控制端从不
把它发给没有声明 `tunnel` 的被控端，而是在第 2 帧之后就停下（`unsupported`）。被控端像对待任何权限一样准入它，然后在自己的回环地址上
连接该服务（127.0.0.1，然后是 ::1），只有在连接打开之后才发送表示接受的结果；服务在 3 秒内没有应答时，以 `service-down` 拒绝。结果之后，
字节以字节 `0x05` 开头的明文传输，每个明文后接最多一帧容量的数据流，按顺序、双向传输，此外只有 `ping`、`pong` 与 `bye`；
没有视频、输入或其他消息。服务或客户端结束的一方在发出它读到的字节之后发送 `bye`，另一方随之结束。60 秒内未收到对端任何帧的隧道会被关闭。

隧道的结果只对声明了 `move` 的控制端带恢复令牌；对其他控制端，隧道仍随其连接结束，与以前一样。可恢复的隧道双向计数字节。每一方保留
已发送但对方尚未确认的字节，最多 4 MiB，超出时停止读取它的服务（或界面）；它每 256 KiB 或 250 毫秒、且至少每秒一次用
`{"type": "got", n}` 确认自己总共收到了多少，使对方始终能听到它。每条连接上双方都先发送 `got`，对方漏收的字节先于任何新字节重发；
每段数据在写出之前就已保留，因此写入失败时带走的那段也会重发。控制端在 3 秒什么都没收到时（把被控端的字节交给缓慢界面所花的时间不算；
这项检查与写入并行进行）放开这条连接，并用令牌恢复隧道。被控端的隧道在此期间保持与服务的连接，
最多等待 60 秒，接手恢复后的连接；恢复所开的会话悄然结束，下一个令牌仍绑定在隧道自己的会话上。

## NanoKVM 会话

会话可以不承载被控端的桌面，而承载经被控端的 NanoKVM USB 有线连接的电脑（[remote-services.md](remote-services.md)，“NanoKVM USB”）。
对声明了 `nanokvm` 的被控端，控制端在 `client_hello` 中设置 `nanokvm: true`，并只请求 `use-nanokvm`；控制端从不把它发给没有声明 `nanokvm`
的被控端，而是在第 2 帧之后就停下（`unsupported`）。被控端没有提供它的 NanoKVM（在询问任何人之前）或串口打不开时以 `service-down` 拒绝，
另一个已连接时以 `busy` 拒绝；否则像对待任何权限一样准入它，不带续接令牌。此后会话像桌面会话一样运行——带有 `codecs`、`codec-offer`
与确认的视频、输入事件、`actions`——作用于有线连接的电脑：被控端能发送采集卡自己的画面且控制端能解码时，编码清单加上 `mjpeg`
（每帧一个 JPEG，都是关键帧），被控端提供 `ctrl-alt-del` 与 `wake`（按一下 Shift）两个操作，没有声音、剪贴板、文件、显示器列表、指针或 AI。

## 状态查看者

会话可以不承载桌面，而查看被控端的状态（[computer-use.md](computer-use.md)，“被控端状态”）。对声明了 `status` 的被控端，控制端在
`client_hello` 中发送 `watch: true`，并只请求 `see-status`；控制端从不把它发给没有声明 `status` 的被控端，而是在第 2 帧之后就停下
（`unsupported`）。被控端只在“无需确认即可连接”开启、且正确的密码或密钥在其密码授予的权限之内时才准入查看者，从不询问其用户：其他情况一律以
`denied` 拒绝。查看者的结果不带续接令牌。此后被控端每次采样都发送 `{"type": "system", at, uptime_s, cpu, memory, gpu, disk, disk_io,
net, battery, services, offers, ai}`，每 2 秒一次，此外只有 `ping`、`pong` 与 `bye`；没有视频、输入或其他消息。查看者在查看开始时以及每当速度改变时以
`{"type": "pace", "slow": bool}` 说明它要的速度，所有查看者都要求 `slow` 时被控端每 5 秒采样一次；0.6.3 以前的被控端忽略它（每个声明了 `status`
的被控端都忽略它不认识的消息类型），仍为 2 秒。`see-status` 离开密码授予的权限时，被控端以 `bye` 结束查看；15 秒内没有任何帧时，任一方都会关闭它。

## AI 任务

| 消息 | 方向 | 需要 | 作用 |
|---|---|---|---|
| `{"type": "ai-start", key, instruction, thinking?}` | 控制端 → 被控端 | `run-ai-task` | 为该控制端在被控端上启动任务；重复的 key 只启动一个任务；`thinking`（`ai-sessions`）：`low`、`medium`、`high` 或 `max` |
| `{"type": "ai-command", id, command, text, run?, thinking?}` | 控制端 → 被控端 | `run-ai-task` | 对被控端的任务执行 `pause`、`resume`、`cancel` 或 `reply`（带 `text`，有 `ai-sessions` 时还可带 `thinking`），无论由谁发起；有 `ai-sessions` 时还有 `fork`（在第 `run` 次运行之后，没有则为复制；副本属于被控端自己，并成为它最新的任务）、`compact`、`rename`（`text` 为名称）与 `export`（[computer-use.md](computer-use.md#历史与设置)） |
| `{"type": "ai-decide", id, approve}` | 控制端 → 被控端 | `approve-ai-action` | 答复被控端任务的批准请求 |
| `{"type": "ai-draft", text}` | 双向 | `run-ai-task`（控制端 → 被控端） | 下一条指令的草稿：控制端的草稿发给被控端，被控端把共享草稿（任何人最后输入的内容）发给每个控制端 |
| `{"type": "ai-task", task}` | 被控端 → 控制端 | — | 被控端最新的任务，无论由谁发起，每个控制端看到的都相同；在它变化时以及会话（重新）开始时发送；带最近 20 个操作与 3 条进度说明 |
| `{"type": "ai-error", error}` | 被控端 → 控制端 | — | 请求被拒绝的原因 |
| `{"type": "ai-export", id, markdown}` | 被控端 → 控制端 | — | 以 Markdown 表示的任务，`export` 的回答（`ai-sessions`） |

重新连接后命令绝不会重发；被控端改为发送当前的任务。拥有 `control-input` 的控制端发来的输入会在注入之前暂停正在占用桌面的任务（接管）；
任务执行期间，单纯的指针移动会被丢弃。控制端的引擎把 `ai-task`、`ai-error` 与 `ai-draft` 作为媒体包 5、6 与 10 交给界面；与统计（包 4）一样，较新的任务会替换仍在等待的那个。

## 兼容性

线路协议保持为 10；0.4.0 之后新增的能力通过声明告知，从不假定。`host_hello` 与 `client_hello` 携带 `features`，
即一组标记；发送这一列表（即使为空）的版本会忽略它不认识的消息类型、权限名称、会话操作与 AI 命令，而 0.4.0 及更早
的版本不发送该列表，遇到这些就会结束会话。因此较新的版本只向声明了相应标记的对端发送新的消息类型、新的权限（在
`want` 或 `granted` 中）或新的拒绝原因；没有该列表即表示 0.4.0 的能力集合。两条问候消息其余部分不变，0.4.0
也会忽略它不认识的字段，所以双方以共同具备的能力通信。`host_hello` 的 `name`（0.6.11）不需要标记：不认识它的版本会忽略它。协议版本不在本版本所支持范围（10 至 10）内的对端会被当作
不兼容而拒绝。

| 标记 | 带来 |
|---|---|
| `key-login` | 使用 SSH 式密钥登录（[identity-and-access.md](identity-and-access.md)） |
| `tunnel` | 通往被控端自身 SSH、远程桌面与 VNC 的隧道；权限 `use-ssh`、`use-rdp`、`use-vnc` |
| `status` | 静默的状态查看者与 `system` 消息；权限 `see-status` |
| `input-sync` | 控制端的 `sync` 输入事件（它按住的键与按钮） |
| `wake` | `wake` 会话操作（被控端唤醒其显示器） |
| `recovery` | 控制端的 `no-picture`；被控端 `video-start` 中的 `placeholder` 与其统计信息中的 `video` |
| `nanokvm` | 经被控端的 NanoKVM USB 有线连接的电脑的会话（`client_hello` 的 `nanokvm`）；权限 `use-nanokvm` |
| `resolution` | 控制端的分辨率选择（`quality` 的 `size`）；被控端 `video-start` 中的 `size` |
| `custom-quality` | `quality` 的 `custom` 预设与百分比 |
| `lock-after` | `lock-after`：被控端在会话结束时锁定屏幕（Windows 被控端） |
| `ai-sessions` | `ai-start` 与 `reply` 的 `thinking`；AI 命令 `fork`、`compact`、`rename` 与 `export`；`ai-export` |
| `move` | 迁移会话的恢复（`client_hello` 的 `move`：控制端的 AI 任务继续）；可恢复的隧道与 `got`；健康的会话迁移到更好的路径（[networking.md](networking.md)，“切换路径”） |
| `pq-kem` | 混合 X25519 + ML-KEM-1024 握手与传输（`host_hello` 的 `pq_kem`、第 3 帧的信封；见后量子加密） |
| `pq-identity` | ML-DSA-65 设备签名（`pq_device_key`、`pq_signature`）及其固定 |
| `multi-display` | `displays-watch`、以 `0x06` 标记的流、流消息上的 `stream` 与 `display`、指针的 `display` |

## 解码

每一帧在读取前检查大小、在解析前先解密，并解析为固定类型；本版本不认识的消息类型或名称会被忽略（见“兼容性”），
其他格式错误会关闭会话。协议带版本号：不在本版本所支持范围内的对端会以原因被拒绝。
随机化测试向两端输入垃圾数据、错误分帧和截断的数据（也包括在真实的首条握手消息之后），以及损坏的身份备份：每个连接都会结束，
不会 panic，损坏的备份也从不改变身份。
