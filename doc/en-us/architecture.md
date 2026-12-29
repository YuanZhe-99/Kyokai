# Architecture

Kyokai separates unprivileged user interaction from network and session management: a native Go + MyGo GUI and a scriptable CLI communicate over a local IPC socket with an engine (`kyokai-svc`) that loads the shared Rust core library (`kyokai-core`). The GUI also loads `kyokai-core` directly for video and audio decoding, keyboard grabbing, and relative pointer locking.

## Processes

| Process | Binary | Runs as | Role |
|---|---|---|---|
| **GUI** | `Kyokai` (MyGo) | Current user (never elevated) | Desktop windows, tray quick panel, Settings, viewers, and built-in SSH/RDP/VNC clients. On Android, runs `internal/engine` in-process (`host.serve = "none"`). Holds no authoritative identity; renders state pushed by the engine. |
| **Engine** | `kyokai-svc run --host user` or `--host helper` | Current user (No privileges) or `root` / `LocalSystem` (privileged helper) | Loads `kyokai-core`, owns the encrypted secrets store, device identity, EasyTier nodes ([networking.md](networking.md)), and both ends of remote sessions ([protocol.md](protocol.md)); serves the local API. |
| **Session agent** | `kyokai-svc agent` | Active console user (macOS/Linux) or `LocalSystem` in the active console session (Windows) | Runs only in privileged helper modes to perform interactive desktop capture, encoding, input injection, display-mode switching, and clipboard access inside the active graphical session ([run-modes.md](run-modes.md)). |
| **Command line** | `kyokai` (alias `kyokai-svc ctl`) | Current user | Scriptable local API client ([cli.md](cli.md)). |

In **No privileges** mode, the engine lives as long as the GUI: on macOS and Linux it exits when the lifeline pipe held by the GUI closes, and on Windows when the GUI parent process exits (`--parent-pid`); quitting from the tray also requests a clean shutdown. A second engine binding the same socket refuses to start before opening the identity store. Setting `KYOKAI_PROFILE` isolates a development instance with its own app name, single-instance lock, socket path, and state directory.

## Run modes

| Mode | Requirement | Engine | Platforms |
|---|---|---|---|
| **No privileges** (default) | None | User-level child of the GUI | Windows, macOS, Linux (in-process on Android) |
| **Follow Kyokai** | Privileged helper installed once | Runs in the helper while a GUI is attached | Windows, macOS, Linux |
| **Background service** | Same privileged helper | Runs in the helper from system boot | Windows, macOS, Linux |

Administrator privileges are never requested when the GUI starts. See [run-modes.md](run-modes.md) for helper installation, authorization, store migration, and signed self-updates.

## Packages and crates

See [functions/INDEX.md](functions/INDEX.md) for the complete package-by-package and crate-by-crate directory. At a high level:

| Component | Role |
|---|---|
| `cmd/kyokai`, `cmd/kyokai-svc`, `cmd/kyokai-cli` | GUI, headless engine / privileged helper / session agent, and CLI entry points. |
| `internal/gui`, `internal/gui/winpartial` | Reactive MyGo desktop and Android views, window/pane chrome, tray quick panel, viewers, SSH terminal and SFTP/SCP files panel, multi-display profiles, and Windows ARM64 D3D11 partial-redraw guard. |
| `internal/engine`, `internal/localapi`, `internal/ctl` | Engine host (`MyGo-Network` unified `4x4` `NodeID`, EasyTier MyGo App Network Assistant `mygo-netbridge/v1` client, SOCKS5/loopback bridging, `arbitrator` deduplication, `netaddr` proxy-filtered resolution), versioned NDJSON local API over `AF_UNIX`, peer-credential authorization, store moves, and CLI command implementation. |
| `internal/core`, `internal/androidhost` | Zero-cgo `purego` binding to `kyokai-core` on desktop; Kotlin + Cgo Android native module (Keystore, `MyGoIdentityProvider` `NodeID` consensus, `MyGoBridgeClient` Binder `Os.socketpair` bridge, foreground service, NDK `AMediaCodec`, Opus audio, clipboard images, Material You, touch routing, foldable hinge posture). |
| `internal/helper`, `internal/bundlesig`, `internal/fsutil`, `internal/cores`, `internal/version` | Privileged helper registration (Windows SCM, macOS `launchd`, Linux `systemd`), signed bundle verification, atomic file utilities, official EasyTier core downloads, and shared product version. |
| `internal/remotedesk`, `internal/rdp/...`, `internal/rfb/...`, `internal/bgra`, `internal/outbox`, `internal/exceptions` | Unified remote desktop session layer and vendored RDP, VNC, and Apple High Performance Screen Sharing clients. |
| `core/kyokai-core` | Shared Rust core library (`cdylib` + `rlib`): C ABI, secrets store, Ed25519 + ML-DSA-65 identity with dual-signed `4x4` `mygo_node_id` and legacy 9-digit promotion, OPAQUE/key auth, Noise XX + ML-KEM-1024 sessions, QUIC-BBR / KCP-Turbo / TCP + SOCKS5 TCP/UDP (`socks5`) transports, EasyTier nodes, capture and codecs (`mf`, `vt`, `va`, `ff`, `soft`, `convert`), audio (`audio`, `opus`, `aac_eld`), input and keyboard grab, NanoKVM USB (`kvm`), tunnels (`tunnel`), host status (`system`, `watch`), session agent IPC (`agent`), display modes (`display_mode`), and diagnostics (`diag`). |
| `core/third_party/*` | Vendored `rustdesk-codec` (static `libvpx`/`libaom`), `rustdesk-dxgi` (Windows DXGI/GDI capture + GPU scaling), `rustdesk-qos` (video QoS), `smoltcp` (patched TCP/IP stack), and `thunk-noop` (static CRT stub on Windows). |

## FFI

`kyokai-core` builds as a C-ABI shared library (`kyokai_core.dll`, `libkyokai_core.dylib`, `libkyokai_core.so`) loaded via `purego` (`CGO_ENABLED=0`) on desktop and by SONAME on Android. Exports accept and return integers and raw pointers only, catch Rust panics at the boundary, and return UTF-8 JSON buffers (`{"ok": true, "result": …}` or `{"ok": false, "error": "…"}`) owned by the core until released with `kyokai_free`.

On Windows, the library is loaded by absolute path with `LoadLibraryEx(LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR | LOAD_LIBRARY_SEARCH_SYSTEM32)` and links the MSVC C runtime statically. The Go binding allocates response slots on the heap rather than on movable goroutine stacks. On Linux, the privileged root helper supplies an optional `helper_key` sealed via `systemd-creds` (`master.cred`, via `MyGo-Helper/sealedkey`) so only sealed key material touches disk and a failed open never replaces an existing credential.

| Export | Purpose |
|---|---|
| `kyokai_abi_version() -> u32` | Returns ABI version `11`; hosts refuse mismatches. |
| `kyokai_decoder_available(codec, len) -> i32` | Reports whether a decoder is available for `"h264"`, `"hevc"`, `"opus"`, `"aac-eld"`, etc. (`1` / `0`). |
| `kyokai_start(json, len, *out, *out_len) -> i32` | Starts the core with `{version, state_dir, profile?, node_id?, hardware?, agent?, helper_key?, master_key?, cache_dir?}`. Engines pass `node_id` (`16` lowercase hex); desktop hosts pass `hardware` (`[maker, model]`); Linux root helpers pass `helper_key`; Android passes `master_key` and `cache_dir`. |
| `kyokai_call(json, len, *out, *out_len) -> i32` | Dispatches `{method, params}` concurrently without holding the core lock across slow I/O (network snapshot refreshes every 2 s, key derivation, OPAQUE password updates, signing, permission checks, Keychain prompts). `kyokai_stop` waits for in-flight calls. |
| `kyokai_free(ptr, len)` | Releases a response buffer returned by the core. |
| `kyokai_stop()` | Ends all active sessions cleanly (sending `bye` and waiting up to 1 s), then drops and zeroizes all in-memory core state and secrets. |
| `kyokai_media_read(session, buf, cap, timeout_ms) -> i64` | Reads the next packet for a controller session or tunnel without acquiring the core lock (`-1` timeout, `-2` ended, `-3` buffer too small). |
| `kyokai_media_write(session, ptr, len) -> i32` | Writes a viewer control packet or tunnel bytes (`0` ok, `-1` malformed, `-2` ended, `-3` behind). Non-release input drops immediately when `session::InputGate` refuses it; releases never drop; other control messages wait up to 200 ms; tunnel bytes (packet 14) apply back-pressure. |
| `kyokai_decoder_open(json, len) -> u64` | Opens a viewer video decoder (`{codec, width, height}`); returns `0` if unavailable. Does not require a started core. |
| `kyokai_decoder_decode(id, frame, len, want, out, cap, *w, *h) -> i32` | Decodes a frame into a caller buffer. `want`: `0` full RGBA, `1` half RGBA, `2` decode only (skip conversion), `3` packed NV12, `4` full BGRA. Returns `1` picture ready, `0` need more input, `-1` error/unsupported conversion, `-3` buffer too small. |
| `kyokai_decoder_info(id, out, cap) -> i32` | Writes `{"decoder", "hardware"}` JSON identifying the active decoder implementation and hardware status. |
| `kyokai_decoder_close(id)` | Releases a video decoder handle. |
| `kyokai_audio_open() -> u64` / `kyokai_audio_open_codec(codec, len) -> u64` | Opens a 48 kHz stereo audio decoder (`"opus"` or `"aac-eld"`). Does not require a started core. |
| `kyokai_audio_decode(id, packet, len, out, cap) -> i32` | Decodes one audio packet into interleaved 48 kHz stereo `f32` samples. |
| `kyokai_audio_close(id)` | Releases an audio decoder handle. |
| `kyokai_keyboard_grab(window, mode, len) -> i32` | Enables (`map`, `translate`), renews, or disables (`off`) native keyboard capture for a viewer window handle (Windows low-level hook, macOS event tap, Linux GTK 4 capture controller + X11 `XGrabKeyboard` / Wayland shortcuts inhibitor). |
| `kyokai_keyboard_read(*event, timeout_ms) -> i32` | Reads the next grabbed key event `{window, code, down, caps, num, pad}` (`1` key, `0` timeout, `-2` unavailable). |
| `kyokai_keyboard_state(window, *out, cap) -> i32` | Writes `{"state", "holder"}` JSON reporting grab status (`taking`, `none`, `off`, `secure-input`, `other-window`, `no-reader`, `behind`). |
| `kyokai_pointer_grab(window, grab) -> i32` | Enables or disables OS-level relative pointer capture for 3D gaming mouse input (`0` ok, `-1` unsupported). |
| `kyokai_pointer_read(dx, dy) -> i32` | Reads and resets accumulated relative pointer deltas `(dx, dy)` in pixels while grabbed. |
| `kyokai_privacy_request(name, len) -> i32` | Requests macOS `screen` or `accessibility` privacy access from the calling GUI process (`1` granted, `0` pending, `-1` unsupported). |

Core RPC methods exposed through `kyokai_call` cover status (`status` with optional `separate_networks` projection, returning `device_id`, `node_id`, `legacy_device_id`, and `promoted_ids`), passwords (`password.reveal`, `password.regenerate`, `password.set_permanent`, `password.forget_saved`), networks, App Network Assistant, and transport (`network.get`, `network.set`, `network.profiles`, `network.profile.set`, `network.profile.remove`, `network.direct`, `network.latency_first`, `network.transport`, `network.udp_fec`, `network.restart`, `network.backend`, `assistant.sync`, `assistant.routes`), sessions and access (`session.connect`, `session.identify`, `session.close`, `sessions.close_controllers`, `request.decide`, `trusted.list`, `trusted.remove`, `host.forget`, `device.remove`, `device.set_name`, `access.settings`, `access.password_grants`, `access.history`, `protect.set`, `host.serve`), keys and credentials (`keys.list`, `keys.add`, `keys.remove`, `keys.sign`, `authorized.list`, `authorized.add`, `authorized.set`, `authorized.remove`, `credentials.get`, `credentials.set`, `credentials.forget`), tunnels and routes (`tunnel.open`, `tunnel.wait`, `routes.set`, `routes.probe`, `watch.set`), identity and store migration (`identity.set_node_id`, `identity.export`, `identity.import`, `identity.reset`, `store.export`, `store.import`, `store.clear`, `store.start_over`), host capture/audio/NanoKVM/permissions (`capture.show`, `input.kyokai`, `kyokai.shown`, `sound.source`, `sound.devices`, `nanokvm.devices`, `permission.request`, `agent.restart`), and legacy cleanup (`ai.legacy.clear`).

Go serializes full `assistant.sync` snapshots and incremental `assistant.routes` updates, checking state revisions before committing and discarding superseded receipts. `core_generation` distinguishes replacement cores so even byte-identical state is re-synchronized across restarts, while Rust carries suspension and delegation state into the new runtime. During sync, Rust detaches stopping nodes under the core lock, waits concurrently outside the lock under one shared deadline, and rechecks generation and profile intent before restarting (`stopped_profiles` false entries indicate pending shutdown and invalidate snapshot deduplication; see [networking.md](networking.md#easytier-mygo-app-network-assistant)).

## Local API

- **Transport**: Newline-delimited JSON over `AF_UNIX` sockets (including Windows) at `%TEMP%\kyokai\engine.sock` (Windows), `$TMPDIR/kyokai-<uid>/engine.sock` (macOS), or `$XDG_RUNTIME_DIR/kyokai/engine.sock` (Linux, falling back to user cache, never shared `/tmp`). Profiles use `engine-<profile>.sock`; `KYOKAI_SOCKET` overrides.
- **Protocol versioning (`ProtocolVersion = 2`)**: Every request carries `"version": 2` and string enum names. Adding optional fields or new request names stays backward-compatible within version 2; changing existing field semantics bumps `ProtocolVersion`.
- **Peer-credential authorization and scoping**: `MyGo-Helper/localipc` verifies the socket path and kernel peer credentials (`SIO_AF_UNIX_GETPEERPID` + process token SID/elevation/integrity on Windows, `LOCAL_PEERCRED` on macOS, `SO_PEERCRED` + `SO_PEERGROUPS` on Linux, app UID on Android)—never trusting payload fields. Kyokai maps every request (including streaming requests) to a minimum authorization scope before dispatch and denies unknown requests by default. High-privilege owner/operator-only requests (`keys.sign`, `credentials.get`, `logs.read`, identity/store export/import/reset/clear, `secrets.start_over`, `helper.remove`, `shutdown`) are never granted to the `kyokai` group (`localapi.IsOwner`).
- **Status projection and pushing**: For live status refreshes, the Go engine requests `status` with `separate_networks` enabled, merges App Network Assistant state (`network.assistant`, `assistant.status`, `Status.Assistant`) and per-profile arbitration (`delegated_to_assistant`, `legacy_broadcast_active`), summarizes public network snapshots in Go (preserving profile order and first-device tie-breaking for display while `kyokai-core` still drives route selection), forwards `node_id`, `legacy_device_id`, `promoted_ids`, `pq_fingerprint`, and `require_pq` identically to `status` and `session.attach`, and supplies local hardware maker/model at startup. One status producer per engine coalesces changes (100 ms debounce) and pushes the newest snapshot to `session.attach` streams without blocking on slow readers.
- **Visibility and ownership**: `session.attach` accepts optional `status_visible` (default `true`). Only after `supports_visibility` is advertised may an opted-in client send subsequent NDJSON boolean updates (preserving rapid suspend-and-restore transitions in order). Hiding a window keeps engine attachment and host admission policy intact, while desktop App Network Assistant foreground state follows whether any visible client remains attached. The status producer polls every 500 ms while visible clients, live controller sessions, pending requests, or streams exist, slows to every 2 s when only idle hidden clients remain, and parks periodic reads when no clients are attached. For `AttachVisible`, the setup timeout covers up to the initial status snapshot, and subsequent visibility writes enforce a 5-second deadline.
- **Streaming endpoints**:
  - `session.attach`: Persistent stream delivering status snapshots whenever state changes.
  - `session.media` (`{id}`): Bidirectional length-prefixed binary packet stream for live desktop/NanoKVM sessions (video frames, stats, codec offers, clipboard history as packet 13, input-paused state as packet 15, multi-display frames as packet 17 `[17, stream, flags, time u64, data]`, and viewer control messages including local-only `clipboard-use`). Enforces `localapi.MaxPacket` (32 MiB including header, matching the wire `MAX_FRAME_BYTES` ceiling of 32 MiB minus 64 bytes), alongside core ceilings of 48 MiB for concurrent multi-stream reassembly and 64 MiB for queued controller packets.
  - `tunnel.open` (`{tunnel: {device_id, address?, route?, service}}`): Waits up to 90 s for host admission and loopback connection, then carries bidirectional tunnel stream bytes as packet 14 and verified macOS VNC UDP media datagrams as packet 18 ([remote-services.md](remote-services.md)).
- **Clipboard & store-move boundaries**:
  - `clipboard.mine` (`{digest}`: 64 lowercase hex SHA-256) registers a digest before copying sensitive values so the engine suppresses sharing; on Windows, the engine matches native CRLF text while the GUI tracks MyGo LF digests locally ([security.md](security.md#clipboard)).
  - `android.clipboard` accepts text or a Base64 PNG within the 1 MiB local JSON request line (leaving a 786,387-byte maximum PNG after the 60-byte JSON envelope; the session's 3 MiB PNG / 4 MiB document budget still applies afterward).
  - `store.clear` during `MoveStore` carries the expected `device_id` and `fingerprint`, verified by the core under the identity lock before clearing source files ([run-modes.md](run-modes.md)).

## State

| Path | Holds |
|---|---|
| `%APPDATA%\Kyokai\` (Windows) / `~/Library/Application Support/Kyokai/` (macOS) / `$XDG_DATA_HOME/kyokai/` or `~/.local/share/kyokai/` (Linux) / app files dir (Android) | User state directory (`Kyokai-<profile>` for named profiles; privileged helpers use OS system data paths per [run-modes.md](run-modes.md)) |
| `secrets.bin` | Encrypted secrets store ([security.md](security.md)) |
| `device.json` | Friendly name and `publish` visibility flag |
| `assistant.json` | Non-secret App Network Assistant settings (`use_app_assistant`, `keep_legacy_host_broadcast`) |
| `moved.json` | Run-mode migration marker; while present, the engine stays parked and creates no new identity ([run-modes.md](run-modes.md)) |
| `master.key` (Windows) / `master.cred` (Linux helper) | Protected master key blob (DPAPI on Windows; `systemd-creds` on Linux helper; macOS uses Keychain, Linux user mode uses Secret Service, Android uses Keystore) |
| `gui.json` | Non-secret GUI preferences, local device aliases, per-device viewer settings, terminal look, and multi-display profiles |
| `logs/engine.log`, `logs/agent.log`, `logs/gui-crash.log` | Redacted runtime and crash logs, each capped at 10 MiB (absent when **No logs** is active) |

## Cross-cutting rules

- **Secrets never travel** ([security.md](security.md)).
- **Never show stale data as current.** The GUI renders engine state only while its `session.attach` stream is active, clearing cached credentials and marking the stream disconnected immediately on drop.
- **Versioned boundaries.** Core ABI (`11`), local API (`2`), and wire protocol (`10`) are explicitly versioned; enums cross as names.
- **Non-blocking UI thread.** `gui.json` persistence runs on a coalescing background writer flushed on quit; key generation, first core load, and keyboard grab state queries run off the main thread; long SFTP/transfer lists virtualize visible rows; sensitive copy calls confirm `clipboard.mine` before writing.
- **No main-thread waits under locks.** MyGo notifications, clipboard, and window calls run only after releasing the GUI mutex. A watchdog dumps all goroutine stacks to `gui-crash.log` if the main thread stays unresponsive for 10 seconds (`watchMain`).
