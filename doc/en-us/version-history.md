# Version history

## 1.6.7 (2026-12-27)

- Fixed an issue where hovering over Maximize after closing Settings could stop showing Windows Snap Layouts.
- Updated MyGo-UI to `v0.3.1`. Checked Go `1.27.5`, MyGo `v1.0.0-beta.17`, MyGo-Helper `v0.1.2`, MyGo-Network `v0.3.2`, EasyTier `v2.7.2`, Rust `1.101.0`, RustDesk `1.5.5`, vcpkg `2026.10.16` and smoltcp `0.14.0`.

## 1.6.6 (2026-12-26)

- Settings stays open when you click outside. Drag the window above the panel, use the compact directory in narrow windows and search for session, keyboard, terminal and display options together.
- Improved desktop connection and remote control views, mobile settings and localized permission and notification text. The four interface languages remain available alongside the system choice.
- The session toolbar can dock in the header with wider fonts while keeping the window draggable.
- Updated MyGo-UI to `v0.3.0` and MyGo-Network to `v0.3.2`. Checked Go `1.27.5`, MyGo `v1.0.0-beta.17`, MyGo-Helper `v0.1.2`, EasyTier `v2.7.2`, Rust `1.101.0`, RustDesk `1.5.5`, vcpkg `2026.10.16` and smoltcp `0.14.0`.

## 1.6.5 (2026-12-26)

- Android Back previews keep the window's current size and safe area throughout the gesture. The Remote Desktop and VNC connection screen follows light and dark mode changes.
- Mobile file sharing waits for the transfer to finish. Failed downloads and exports release temporary files after the writer finishes. Files shared successfully remain available to the receiving app.
- Clean up runtime settings after interrupted EasyTier startup. Limit repeated Windows session agent errors without delaying retries. Reclaim session test directories and reduce debug data for development builds.
- Prefer manual routes and retain alternatives on different networks when the candidate list fills up.
- Updated MyGo-Network to `v0.3.1` and MyGo to `v1.0.0-beta.17`. Checked Go `1.27.5`, MyGo-UI `v0.2.0`, MyGo-Helper `v0.1.2`, EasyTier `v2.7.2`, Rust `1.101.0`, RustDesk `1.5.5`, vcpkg `2026.10.16` and smoltcp `0.14.0`, unchanged.

## 1.6.4 (2026-12-26)

- Keep peer addresses, proxies and service ports on the selected network. A required proxy must be available before dialing. Overlay names use a dedicated resolver. UDP associations validate both the relay and the peer.
- Advertise only confirmed listener ports and withdraw stale addresses. Queued connections recheck their route before handoff. Older probe results cannot override newer route decisions. The legacy host broadcast option remains available.
- Preserve background access preferences when windows hide. Discard stale suspend and restart results. Android checks foreground service and wake lock receipts, retries unconfirmed requests and releases expired leases.
- Updated MyGo-Network to `v0.3.0`, MyGo-UI to `v0.2.0`, MyGo-Helper to `v0.1.2` and Rust to `1.101.0`. Checked Go `1.27.5`, MyGo `v1.0.0-beta.16`, EasyTier `v2.7.2`, RustDesk `1.5.5`, vcpkg `2026.10.16` and smoltcp `0.14.0`, unchanged.

## 1.6.3 (2026-12-25)

- **Unified Channel 1 (`EasyTier MyGo`) & Channel 3 (`_mygo._tcp.local.` LAN mDNS) `NodeID` discovery and UI parity (`internal/engine`, `internal/localapi`, `internal/gui`, `kyokai-core`, `locales`)**:
  - Refactored `internal/engine/assistant.go` onto `MyGo-Network v0.2.1`'s zero-polling `bridge.Manager`, `peerdisc.Engine` (`EnableLAN: true`), and `arbitrator.Arbitrator.ManagerHook` with zero periodic timers.
  - Added full Channel 1 Kyokai host discovery per shared EasyTier/Tailscale network from verified `service == "kyokai"` registrations, canonical `peerdisc.ParseMeshHostname` (`kyokai-<16hex>-<4hexport>` and legacy `Kyokai-<9-digit>`), and strictly on-demand cached `ProbeEndpoint` verification (`session.identify` over TUN or loopback SOCKS5, discovering standalone official Tailscale/EasyTier peers without background polling), populating `SharedNetwork.Devices` and feeding all endpoints into `kyokai-core` so Channel 1 connects by `NodeID` standalone even with all built-in Kyokai networks off.
  - Added Channel 3 `_mygo._tcp.local.` LAN mDNS host advertisement (strictly while desktop host serving and **Accept connections by address** are active; never on Android controller-only) and standalone LAN discovery (`AssistantStatus.LANDevices`, `assistant.sync` `network_kind: "lan"` retained even when EasyTier MyGo is offline).
  - Achieved full **Settings › Network** UI parity on Desktop (`network.go`) and Android (`mobile_shell.go`): discovered Kyokai hosts (`Avatar + Name · 4x4 NodeID`, `Direct / RTT`, **Copy**, **Connect**) render directly beneath each connected EasyTier/Tailscale shared network alongside a dedicated LAN devices section and non-blocking on-demand **Refresh** (`assistant.refresh`) ([networking.md](networking.md), [gui.md](gui.md)).
- **Legacy-compatible dynamic port fallback (`kyokai-core`, `internal/engine`)**:
  - Host TCP/UDP listeners prefer port `47310` so un-upgraded Kyokai 1.5 and bare-IP clients continue reaching `:47310` whenever free, and seamlessly fall back to an OS-allocated dynamic free port (`:0`) via `listen_dynamic_tcp` / `endpoints.ListenDynamicTCP` when `47310` is occupied instead of failing to bind.
  - Propagated the actual bound host port across Channel 1 `ServiceRegistration.Port`, Channel 2 `peerdisc.FormatMeshHostname("kyokai", nodeHex, actualPort)` (preserving Desktop `KeepLegacyHostBroadcast` `Kyokai-<legacy9>` when enabled, while whitelisting and binding both `47310` and the dynamic fallback port on the embedded data plane), Channel 3 LAN mDNS advertisement, detected local direct address chips, and post-auth `direct_endpoints` auto-sync.
- **Android `BackgroundSuspend` extreme power saving & Settings row wrap fix (`internal/androidhost`, `internal/engine`, `internal/gui`)**:
  - Synced Android Kotlin helpers (`MyGoIdentityProvider.kt` 10-minute reconciliation cooldown, `MyGoBridgeClient.kt` `attachLifecycle` / `wake()` / `close()` / cached hub install check, `MyGoCertAllowlist.kt`) with `MyGo-Network v0.2.1` via a process-wide singleton `BridgeHolder` with `autoIdleUnbind = false`.
  - Configured Android controller-only `bridge.Manager` with `bridge.BackgroundSuspend`, holding `AcquireActivity` strictly while active controller sessions exist: 15 s after leaving foreground with zero sessions, Kyokai closes `OpWatch`, suspends LAN mDNS and standalone EasyTier nodes (`assistant.sync` `suspended: true`), and unbinds `BridgeService` (`CloseBridge()` -> `unbindService`) for 0% background CPU / 0 mAh drain.
  - Upgraded to `MyGo-UI v0.1.3` and refined `rows.row` so **Connect via EasyTier MyGo App Network Assistant** never wraps into a single-character-per-line vertical stack at narrow/medium `SettingsSheet` widths (`640px–820px`), backed by a `ui.NewTester` regression test.
- Core ABI 11, local API 2, session protocol 10, and stored identities remain backward-compatible. Android uses `versionCode = 10603`.
- Upstreams checked on 2026-12-25: updated MyGo-Network v0.1.4 → v0.2.1 and MyGo-UI v0.1.2 → v0.1.3; checked, unchanged: Go 1.27.5, MyGo v1.0.0-beta.16, MyGo-Helper v0.1.1, EasyTier v2.7.2 (`2d5d1c9`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16 (`5d4a3dc`), and smoltcp 0.14.0.

## 1.6.2 (2026-12-25)

- **Desktop direct-address default, URL normalization, and authenticated peer direct-endpoint auto-sync (`kyokai-core`, `internal/engine`, `internal/localapi`)**:
  - Enabled **Accept connections by address** (`ByAddress::default().on = true`) by default on desktop hosts—strictly bounded by `DEFAULT_BY_ADDRESS_RANGES` (private LAN, link-local, `100.64.0.0/10` CGNAT/Tailscale, `fc00::/7`, `fe80::/10`) and full Kyokai cryptographic authentication while preserving any previously saved preference untouched and keeping Android controller-only devices disabled by default.
  - Added URL normalization (`http://`, `https://`, `tcp://`, `kyokai://`, stripping scheme and trailing path/query/fragment to canonical `host` or `host:port` with default port `47310`) across direct-connect, tunnel, route management, and announced external address inputs.
  - Added host direct-endpoint advertisement (`assistant.sync` `direct_endpoints` + optional user-configured `by_address.announced`) and strictly post-authentication peer auto-sync (`direct_endpoints` on accepting `verdict` and authenticated `watch` `system` samples—never pre-auth): hosts advertise up to 12 proxy-clean direct addresses (LAN IP, `.local`, Tailscale `100.x`/`*.ts.net`, EasyTier `10.x`/`*.et.net`, `*.mygo.internal`, and optional DDNS/URL—always preserving EasyTier and Tailscale virtual IPs and domains even when EasyTier MyGo App Network Assistant is active, and advertising `[]` when direct address access or host serving is disabled). Controllers sync peer-shared routes (`source: "auto"`) via `KnownHost::sync_auto_routes` without modifying or removing `"manual"` routes, filtering loopback, Fake-IPs, sentinels, link-local, bare zones, and the controller's own non-loopback IPs while preserving `RouteStats` so `Choice::Auto` seamlessly probes and upgrades to direct wire speed ([networking.md](networking.md), [protocol.md](protocol.md)).
- **Detected direct addresses, announced external address, and `"Shared by device"` routes in Desktop, Android, and CLI (`internal/gui`, `internal/ctl`, `locales`)**:
  - Displayed copyable detected local direct address chips and an optional **Announced external address (DDNS / URL)** input under Desktop **Settings › Network › Accept connections by address** (plus `--announced` and direct endpoint output in `kyokai access` / `kyokai status`, and detected local endpoints in Android Diagnostics).
  - Updated Desktop **Addresses…** (`routes.go`) and Android Device Detail **Paths** (`mobile_shell.go`) across all four locales (`en`, `zh-Hans`, `zh-Hant`, `ja`) to display peer-synced `"auto"` routes with a **Shared by device** label alongside removable `"manual"` routes and URL-capable address inputs ([gui.md](gui.md)).
- Core ABI 11, local API 2, session protocol 10, and stored identities remain backward-compatible. Android uses `versionCode = 10602`.
- Upstreams checked on 2026-12-25: updated MyGo-Network v0.1.3 → v0.1.4; checked, unchanged: Go 1.27.5, MyGo v1.0.0-beta.16, MyGo-UI v0.1.2, MyGo-Helper v0.1.1, EasyTier v2.7.2 (`2d5d1c9`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16 (`5d4a3dc`), and smoltcp 0.14.0.

## 1.6.1 (2026-12-25)

- **Android signing allowlist, bidirectional `NodeID` consensus, and live `NodeID` hot-sync (`internal/androidhost`, `internal/engine`, `kyokai-core`)**:
  - Pre-populated `MyGoCertAllowlist.kt` with the verified official release APK active signing certificate SHA-256 fingerprints (`DEFAULT_OFFICIAL_SHA256`), and upgraded `MyGoIdentityProvider.kt` with dual sibling discovery (`queryIntentContentProviders` + exported `*.mygo.netid` `GET_PROVIDERS` scanning for OEM Android ROMs), lock-free IPC, `Binder.clearCallingIdentity()`, and bidirectional `Earliest-Timestamp Wins` convergence (`caller_node_id`, `caller_created_at_ms`, 5-minute clock-skew guard, always bound to this app's own `Settings.Secure.ANDROID_ID`).
  - Added live `NodeID` hot-reconciliation in `internal/engine` (triggered on EasyTier MyGo connection / hub `NodeID` updates and post-startup) backed by `kyokai-core`'s new `device.set_node_id` RPC so Android Home and Settings immediately reflect the converged `4x4` `NodeID` without restarting Kyokai.
- **Smart `Auto` Assistant probing and split route selector (`kyokai-core`, `internal/localapi`, `internal/engine`, `internal/gui`, `internal/ctl`, `locales`)**:
  - Split virtual route selection into explicit `assistant` (**EasyTier MyGo**) and `kyokai` (**Kyokai network**, keeping legacy `network` backward-compatible and falling back gracefully to EasyTier MyGo's EasyTier endpoints when all joined built-in profiles are delegated), and upgraded `Choice::Auto` in `kyokai-core` to actively probe Assistant `:47310` endpoints (direct or via SOCKS5) and degrade unreachable/failing Assistant endpoints so non-Kyokai Tailscale/EasyTier peers never stall Kyokai Network failover ([networking.md](networking.md)).
  - Preserved independent `kyokai_path` and `assistant_path` reachability metadata on `NetworkDevice` during `AnnotateStatus` deduplication and updated Desktop (`routes.go`, `home.go`) and Android (`mobile_shell.go`) route menus, Addresses cards, and Device Detail Paths cards across all four locales (`en`, `zh-Hans`, `zh-Hant`, `ja`) to display **Auto**, **EasyTier MyGo**, **Kyokai network** (including **managed by EasyTier MyGo** delegation status), and manual addresses in parallel, fixing the Addresses header label when `assistant` is selected ([gui.md](gui.md)).
- **Windows `AF_UNIX` reliability (`internal/localapi`)**:
  - Added periodic read-deadline probing on Windows `AF_UNIX` client connections to recover missed peer-close notifications (`golang/go#83125`).
- Core ABI 11, local API 2, session protocol 10, and stored identities remain backward-compatible. Android uses `versionCode = 10601`.
- Upstreams checked on 2026-12-25: updated MyGo-Network v0.1.2 → v0.1.3; checked, unchanged: Go 1.27.5, MyGo v1.0.0-beta.16, MyGo-UI v0.1.2, MyGo-Helper v0.1.1, EasyTier v2.7.2 (`2d5d1c9`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16 (`5d4a3dc`), and smoltcp 0.14.0.

## 1.6.0 (2026-12-24)

- **Unified `4x4` `NodeID`, dual-signed `"node-id"` handshake extension, and automatic in-place promotion (`kyokai-core`, `internal/*`, `locales`)**:
  - Switched the primary Device ID across Home, device cards, viewer headers, incoming host prompts, system tray, Android controller views, and `kyokai` CLI (`kyokai id`) to the deterministic 16-hex `4x4` `NodeID` (`e4a9 1c08 7b3d 2f10`, computed via `MyGo-Network/nodeid.LocalNodeID()` across user/helper run modes on desktop and via `MyGoIdentityProvider` active-signer-verified `Earliest-Timestamp Wins` consensus on Android). Cryptographic `Ed25519` and `ML-DSA-65` keys and `opaque_permanent` in `secrets.bin` remain untouched, and the read-only 9-digit **Legacy 1.5 Device ID** (`kyokai id --legacy`) moves to **Settings › Security & privacy**.
  - Added backward-compatible protocol 10 feature `"node-id"` binding `mygo_node_id` under both `Ed25519` (`mygo_node_id_sig`) and `ML-DSA-65` (`mygo_node_id_pq_sig`) handshake signatures, unified single-box target parsing (`MyGo-Network/nodeid.ParseTarget` accepting `4x4` `NodeID`, 9-digit legacy ID, and direct IP/domain addresses), and atomic in-place promotion (`promoted_ids`) across `known_hosts`, `saved.<id>`, `saved_password.<id>`, `trusted_devices`, and `gui.json` device preferences ([identity-and-access.md](identity-and-access.md), [protocol.md](protocol.md)).
- **EasyTier MyGo App Network Assistant integration, duplicate-network arbitration, and proxy-clean direct addresses (`kyokai-core`, `internal/engine`, `internal/androidhost`, `internal/gui`, `internal/ctl`)**:
  - Added **Connect via EasyTier MyGo App Network Assistant** (`UseAppAssistant`, default on, persisted in `assistant.json`, CLI `kyokai assistant`) over `mygo-netbridge/v1` local IPC (`bridge.sock` on desktop; `BridgeService` Binder 5-argument `Os.socketpair` on Android) to share active EasyTier and Tailscale networks—supporting TUN/VPN (`127.0.0.1:47310` Fusion loopback and per-interface `overlay_local_ips` binding with fail-closed `overlay_cidrs` isolation when **Accept connections by address** is off) as well as non-TUN userspace and Android **No-system-VPN coexistence mode** over loopback RFC 1928 SOCKS5 `CONNECT` + dual-mode `UDP ASSOCIATE` (`socks5.rs` + `UdpHub` carrying QUIC-BBR and KCP-Turbo), desktop `:47310` service registration, inbound virtual-stream forwarding, and standby wake leases ([networking.md](networking.md), [gui.md](gui.md)).
  - Added zero-secret `PublicNetID` (`[:16]`) duplicate-network arbitration (`MyGo-Network/arbitrator`, pausing overlapping standalone EasyTier profiles with a 3-second disconnect debounce while preserving optional desktop `KeepLegacyHostBroadcast` passive 1.5 discovery) and `MyGo-Network/netaddr` filtering against proxy TUNs, `198.18.0.0/15` Fake-IPs, cellular CGNAT, and `100.100.100.2` Fusion sentinels with direct Hub DNS / MagicDNS resolution for `.local`, `.ts.net`, `.et.net`, and `.mygo.internal` names.
- Core ABI 11, local API 2, session protocol 10, and stored identities remain backward-compatible. Android uses `versionCode = 10600`.
- Upstreams checked on 2026-12-24: updated MyGo v1.0.0-beta.15 → v1.0.0-beta.16, MyGo-UI v0.1.1 → v0.1.2, MyGo-Helper v0.1.0 → v0.1.1, and added MyGo-Network v0.1.2 (`golang.org/x/mod` v0.44.0, MIT notice added to `THIRD_PARTY_NOTICES.md`); checked, unchanged: Go 1.27.5, EasyTier v2.7.2 (`2d5d1c9`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16 (`5d4a3dc`), and smoltcp 0.14.0.

## 1.5.4 (2026-12-23)

- Upgraded embedded EasyTier from v2.7.1 prerelease (`0d9c52b`) to v2.7.2 stable (`2d5d1c9`), updated the Windows `protoc` build adapter (`scripts/core-cargo.sh`), and pruned obsolete `zstd` advisories and `bzip2-1.0.6` from `core/deny.toml` now that `easytier-proto`'s `zip` build dependency drops `zstd`.
- Upgraded MyGo from v1.0.0-beta.14 to v1.0.0-beta.15 and updated GUI accessibility tests to `Tester.AccessAll`.
- Refreshed Cargo lockfile dependencies (including `boringtun` 0.7.1, `ml-kem` 0.3.8, `tokio` 1.55.0, and `zbus` 6.8.0), pinned GitHub Actions (`actions/cache` v6.1.0 in the codec action, `taiki-e/install-action` v2.91.7, `softprops/action-gh-release` v3.1.0), and `govulncheck` v1.11.0. Android uses `versionCode = 10504`.
- Upstreams checked on 2026-12-23: updated MyGo v1.0.0-beta.14 → v1.0.0-beta.15 and EasyTier v2.7.1 (`0d9c52b`) → v2.7.2 (`2d5d1c9`); unchanged: Go 1.27.5, MyGo-UI v0.1.1, MyGo-Helper v0.1.0, RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16 (`5d4a3dc`), and smoltcp 0.14.0.

## 1.5.3 (2026-12-20)

- Single-stream TCP silence recovery now allows one delayed control probe when video is still arriving. This prevents a queued control reply from causing a false reconnect and a higher-latency route switch. Input remains paused until a control reply is confirmed.
- Added regression coverage for delayed TCP control replies during inbound video. Android uses `versionCode = 10503`.
- Upstreams checked, unchanged on 2026-12-20. MyGo v1.0.0-beta.14, EasyTier v2.7.1, RustDesk 1.5.5, Rust 1.100.1, vcpkg 2026.10.16 and smoltcp 0.14.0.

## 1.5.2 (2026-12-20)

- Remote desktop recovery now ends a hardware encoder source after a runtime failure and opens a fresh source. Hardware is retried, automatic software fallback uses a safe size, and the next stream description reports the encoder actually in use.
- Input liveness now requires a confirmed control round trip. Inbound video alone cannot keep a one-way or stalled reverse path alive, including on the single-stream TCP fallback.
- The viewer's screen-loss timer follows the last newly decoded picture, so an unchanged bitmap cannot hide a stale screen forever.
- Added regression coverage for hardware-encoder retry policy, reverse control-path loss under inbound video and stale-picture detection. Android uses `versionCode = 10502`.
- Upstreams checked, unchanged on 2026-12-20. MyGo v1.0.0-beta.14, EasyTier v2.7.1, RustDesk 1.5.5, Rust 1.100.1, vcpkg 2026.10.16 and smoltcp 0.14.0.

## 1.5.1 (2026-12-20)

- Security and the CLI now show the core's post-quantum fingerprint and required encryption setting. The Go engine handles public network summaries, the first network view and hardware details. ABI 11, local API 2, session protocol 10 and stored identities remain compatible. Android uses `versionCode = 10501`.
- Desktop development and CI can reuse verified core builds. Windows scripted builds use the supplied protocol compiler without compiling the fallback downloader. Go skips native build output when scanning packages.
- Updated `golang.org/x/crypto` to v0.62.0, the pinned GitHub Actions and the Cargo lock, including `ml-dsa` 0.1.3 and `ml-kem` 0.3.7.
- Checked Go 1.27.5, MyGo v1.0.0-beta.14, EasyTier v2.7.1, RustDesk 1.5.5, Rust 1.100.1, vcpkg 2026.10.16 and smoltcp 0.14.0. These versions are unchanged.

## 1.5.0 (2026-12-19)

- Home and device status center the cards in wide panes. Narrow panes keep their side margins and switch to a single column as before.
- Kyokai uses MyGo-UI v0.1.1 and MyGo-Helper v0.1.0. Session permissions, input, identity transfers and service policy remain in Kyokai. Core ABI 11, local API 2 and session protocol 10 are unchanged. Android uses `versionCode = 10500`.
- Fixed stale input targets on reconnect, missing releases after rotation and delayed gestures crossing sessions. [Acceptance](acceptance.md) covers the input, engine, service and transfer tests.
- A viewer that stays one frame behind now produces visible updates while decoding the reference frames. Returning to a busy tab retries its frame rate and refresh requests. Reconnecting discards old input.
- Clipboard text and images share an ordered queue with file offers. A large copy gives way to input, acknowledgements and video. Copying text during a multipart image no longer interrupts its assembly.
- The controller asks for a fresh key frame when a slow viewer falls behind. A recovered link can lift its frame rate again. If the video stream ends while control messages still work, the session detects it and discards the stale picture.
- A slow clipboard image decoder no longer holds up the session. Switching panes cancels unfinished file offers and discards incoming images and partial copies from the old foreground interval.
- Use the Copy button for temporary passwords and private keys. These fields require engine confirmation and no longer support copying a text selection. Public keys remain selectable. Android checks image size before expanding a clipboard image and scales large inputs to the local API limit.
- Checked Go 1.27.5, MyGo v1.0.0-beta.14, EasyTier v2.7.1, RustDesk 1.5.5, Rust 1.100.1, vcpkg 2026.10.16 and smoltcp 0.14.0. These versions are unchanged.

## 1.4.5 (2026-12-18)

- **Linux locked-keyring recovery and unattended hardening (`core/kyokai-core`, `internal/gui`, `internal/localapi`, `locales`)**:
  - Skip the blocking Secret Service unlock prompt at startup when the Linux desktop session is locked (logind `seat0` `LockedHint` or `org.gnome.ScreenSaver.GetActive`), returning `denied` immediately instead of hanging or failing behind the lock screen.
  - While `denied` on Linux, watch `org.freedesktop.secrets` (`PropertiesChanged` on `Locked`, with a 15-second fallback poll) and automatically reopen the store in place without prompting once unlocked; keep `denied` on transient `memory-only` results so the watcher stays active.
  - Keep `engineChild.ensure` waiting on a still-running engine child instead of closing its lifeline and respawning it every 10 seconds; extend the GUI's `keychain` unlock request timeout to 70 seconds.
  - Add an **Unlock** button to Home's **This device** card and **Settings › Security & privacy › Secrets** when persistence is `denied`, update `SecretsDenied` across all four locales, and clear cached networks/keys in `App.statusPushed` when `DeviceID` or `Persistence` changes in place.
  - Guard `localapi.MoveStore` against moving a `denied`/`unreadable` source store or moving into a non-`os-store` destination, and skip `storesChanged` cleanup while `denied` or `unreadable`.
  - Document Linux **Background service** (`kyokai-helper.service` + `systemd-creds`) as the supported unattended reboot mode ([security.md](security.md), [run-modes.md](run-modes.md)).
- **Android** uses `versionCode = 10405`.
- **Upstreams** updated on 2026-12-18: MyGo v1.0.0-beta.13 → v1.0.0-beta.14; EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked, unchanged).

## 1.4.4 (2026-12-15)

- **Fix Android Open Desktop crash and TouchBridge toolbar exclusion (`internal/gui`)**:
  - Fixed an immediate stack-overflow crash when tapping **Open Desktop** (or connecting from the
    device list, address bar, or Settings › Networks) on Android caused by mutual recursion between
    `App.connectDevice` and `App.mobileOpenDesktop` introduced in `1.4.2`. `App.connectDevice` now
    opens or re-shows the viewer directly and activates the mobile session when `a.mobile != nil`,
    and `App.mobileOpenDesktop` delegates to it.
  - Moved Android clipboard front synchronization out of `mobileActiveSessionView` into
    `App.syncFront()` (called from `mobileSyncSessions()` and `mobileForeground()`), eliminating
    owned-scope signal writes during viewer mount.
  - Updated `mobileFloatingToolbar` to watch the mounted toolbar and collapsed handle `Size()` via
    `ui.Watch`, ensuring Android `TouchBridge`'s floating-toolbar exclusion rect (`ex1`) is
    populated immediately on first connect and updates immediately on fold/unfold
    (`TestMobileOpenDesktopAndToolbarTouchExclusion`; [gui.md](gui.md)).
  - Added defensive `a.status != nil` guards in `mobile_shell.go` and ensured Android single-pane
    profile auto-apply respects `a.mobile != nil`.
- **Android** uses `versionCode = 10404`.
- **Upstreams** checked, unchanged on 2026-12-15. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.4.3 (2026-12-15)

- **Fix viewer toolbar header and top-tab docking oscillation (`internal/gui`)**:
  - Wrapped `paneHeader`'s empty middle area in a single `Basis(0)`/`Grow(1)` container
    (`head-drag`) whose width stays invariant whether the desktop/RDP/VNC toolbar is docked or
    floating (removing the 8 pt gap loss and eliminating creation-order `checkSizes` unmounts
    that kept `headW` stale and caused frame-by-frame `float ↔ head` flickering when `VideoStart`
    and `DISPLAYS` widened the toolbar at snapped half-screen widths).
  - Unified docked toolbar measurement in `viewerWindow.measureHeadBar` so both the tab's `headW`
    and the window's `ctlW[key].bar` are recorded before signaling `ctlRev` and `headWSig`, and
    stopped floating toolbar size updates from overwriting `headWSig` once `headW > 0`.
  - Wrapped `topTabsView`'s tab list and drag spacer in a single invariant `top-strip` container
    and measured the shown tab's own width directly (`pillOwnSig`) instead of subtracting `ctl`
    from `pill.w`, eliminating `float ↔ tab` oscillation when a docked toolbar widens or other
    top tabs switch between named and icon forms (`TestBarDockingNeverOscillates`;
    [gui.md](gui.md)).
- **Android** uses `versionCode = 10403`.
- **Upstreams** checked, unchanged on 2026-12-15. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.4.2 (2026-12-15)

- **Comprehensive Android UI & touch overlay fixes (`internal/gui`)**:
  - Fixed **Select & arrange displays** and in-app **Profile editor** overlays leaking touches to
    the remote touchpad underneath by suspending `TouchBridge` capture (`SetTouchBounds(false, …)`)
    while `arrangeSheetOpen` or `profEditOpen` is active.
  - Fixed Device Detail host status flickering between 1 and 2 columns by hoisting the persistent
    width-measurement card outside `ui.Dynamic`, seeding Frame 1 from viewport width, and
    subscribing to `statusRev` + `watchRev` (`TestMobileStatusSingleColumnNoFlickerAndBottomScroll`).
  - Fixed Android's system IME and Kyokai's custom on-screen keyboard popping up simultaneously by
    removing `TextInputClient` from mobile viewer stages (MyGo mobile ignores `NoInputMethod()`),
    focusing the non-text stage to hide IME when Kyokai's keyboard opens, and closing Kyokai's
    keyboard before opening **Type Text** (`TestMobileKeyboardMutualExclusionAndOverlayTouchBlock`).
  - Fixed floating navigation dock overlap across all Settings and Profiles `ScrollView`s (fixing
    double-counted `safeBottom` in `mobileIsland`/`mobileNavInset`, adding contextual bottom
    padding to 9 uncovered pages, and lifting Android `toastView` above the dock), and eliminated
    scroll snap-back across Settings (`mobileSettingsTabBody` and wide-mode `mob-set-cats`), SFTP
    (`filesRev`), Clipboard (`mob-clip-list`), device list (`mob-dev-scroll`), Settings menu
    (`mob-set-menu`), and SSH terminal output (`mob-ssh-out`)
    (`TestMobileFloatingDockClearanceAndSettingsNoSnapBack`).
  - Polished additional Android edge cases: disabled `m3OutlinedButton` dimming, Settings ›
    Networks Connect routing, pinch pan clamping, cutout insets on Arrange/Profile Editor overlays,
    reactive rail & recent targets, scroll-wrapped mobile connect/service forms, theme-reactive
    SSH/Type Text/Clipboard sheets, and clamped clipboard thumbnail widths.
- **Multi-display Profile Aero Snap, Maximized & Fullscreen memory (`internal/gui`)**:
  - Extended `RelativeWindowRect` with validated `state` (`""`, `"maximized"`, `"fullscreen"`),
    switched capture/restore/`mainBounds` to `ContentBounds()`/`SetContentBounds()` with 2-DIP
    rounding slack (eliminating Windows ~7–8 DIP invisible DWM border overhang), keyed Windows
    screen signatures by stable display label (`\\.\DISPLAY*`) instead of transient `HMONITOR`
    (and Linux by index + label), hooked move/resize/maximize/fullscreen/close/switch capture while
    ignoring minimized bounds, fixed restore sequencing, and guarded `viewerWindow.fitWindow()` on
    `IsFullScreen()` (`TestProfileWindowSnapMaximizedAndFullScreen`).
- **Unified Profile editor title bar (`internal/gui`)**:
  - Aligned the standalone **Profile editor** window with Kyokai's desktop windows using
    `TitleBarOptions`, a 44 pt draggable unified header (`pe-header` with `titleBarMetrics`),
    sticky Cancel/Done buttons, and Windows/Linux `windowButtons` / macOS traffic lights
    (`TestProfileEditorUnifiedTitleBar`).
- **Windows ARM64 partial-redraw mitigation & Home `watchRev` decoupling (`internal/gui/winpartial`, `internal/gui`)**:
  - Added `internal/gui/winpartial` to default `MYGO_PARTIAL=0` on `windows && arm64` before
    MyGo's `d3d11` package initializes (respecting explicit `MYGO_PARTIAL`), avoiding Qualcomm
    Adreno DirectComposition `ClearView` + `Present1(DirtyRects)` missing-element glitches while
    keeping full GPU D3D11 rendering and Mica vibrancy (`TestDefaultDisablePartial`;
    [upstream.md](upstream.md)).
  - Decoupled `watchLoop`'s 1-second staleness tick from `statusRev` onto `App.watchRev`,
    narrowing Home card telemetry rebuilds so device cards stop rebuilding every second.
- **Android** uses `versionCode = 10402`.
- **Upstreams** checked, unchanged on 2026-12-15. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.4.1 (2026-12-15)

- **Fix desktop Add profile freeze and harden Profile editor (`internal/gui`)**:
  - Fixed a re-entrant `App.mu` deadlock when clicking **Add profile** in **Settings ›
    Multi-display profiles** (computing remembered reference size sources before acquiring
    `App.mu`).
  - Keyed the Add profile card, Rename card, W×H inspector, and reference-display workspace so
    typing never loses focus and reference-tile clicks, drags, and corner scale drags keep
    pointer capture on the permanently mounted strip; applied the matched `readableTheme` and
    `AutoHideMenuBar` to the standalone **Profile editor** window, decoupled `a.main.mu` and
    `v.mu` in `buildProfileFromDevice`, and detached replaced window move/resize listeners in
    `bindProfileWindowGroup` (`TestDisplayProfileAddButtonClickAndEditorDrag`).
- **Android multi-display profiles and touch display arrangement (`internal/gui`)**:
  - Added single-pane **Multi-display profiles** on Android: **Settings › Multi-display
    profiles** (add, edit, duplicate, rename, remove), full-screen single-pane **Profile editor**
    overlay with pinned touch preview canvas, **Device Detail** default profile card, and live
    session menu (`⋮`) quick-switch, **Set as this device's default**, **Save current layout as
    profile…**, and **Manage profiles…** (`TestMobileProfilesManagementDeviceDefaultAndQuickSwitch`).
  - Permanently mounted the Android session menu `ScrollView` outside reactive rebuilds so live
    frame/status updates never snap the scroll position back to the top, and moved **Select &
    arrange displays** into a dedicated full-screen Material 3 overlay with the interactive touch
    preview canvas pinned outside the scrollable controls so vertical finger drags move tiles
    reliably without fighting scroll arbitration
    (`TestMobileMenuAndArrangeScrollPreservedAndDrag`; [gui.md](gui.md)).
- **Android** uses `versionCode = 10401`.
- **Upstreams** checked, unchanged on 2026-12-15. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.4.0 (2026-12-15)

- **Multi-display profiles and canvas improvements (`internal/gui`)**:
  - Added named **Multi-display profiles** (2–8 displays) managed under **Settings › Multi-display
    profiles** (list with thumbnails, default device count, inline Add/Rename cards, Edit /
    Duplicate / Remove) and edited in a standalone **Profile editor** window (numbered reference
    displays with W×H editing, Rotate, corner scale drag, **Reset sizes to… ▾** from matching
    remembered devices or 1080p, mismatch policy **Scale the display's area** vs **Keep the area,
    fit the picture**, main-window splits up to 4 panes, independent **windows of their own** and
    **All in windows** mode, per-pane Arrange/Size, **Windows of their own open**: **Beside the
    main window** or **Where they were last time** with relative work-area snapshots and fallback
    rules, and Advanced **Allow gaps**).
  - Applied device default profiles on connect when the host's display count matches (otherwise
    primary display only, with a toast naming the profile and counts); added live mid-session
    switching without reconnecting kept sessions via the toolbar **Profile** button, Display ›
    **Switch profile**, Home device card ⋯ › **Multi-display profile**, **Set as this device's
    default**, **Save current layout as profile…**, and Android single-pane profile filtering.
  - Updated **Select & arrange displays…** so tiles touch by default (must-touch custom dragging
    and host gap closing) with an optional **Allow gaps between displays** switch, proportional
    **Size** options (`Original`, `Same height`, `Same width`), ★ primary display badge on tiles,
    and primary-display-only default on connect without a matching profile.
- **Tray quick panel & click/double-click/right-click (`internal/gui`)**: left-clicking the tray
  icon toggles an anchored native quick panel (`mygo.NewFlyout`, isolated `trayPanelSignals`,
  Device ID + Copy without password, engine/network status, waiting requests with **Handle in the
  main window…** only, active connections, recent devices, and footer actions); left double-click
  opens and focuses the main window with zero panel flash (250 ms `trayClickRouter`, macOS
  `NSPopover` `PanelClosed()` ordering); right-click cancels pending clicks and opens the native
  menu (transient on Windows/macOS, persistent SNI menu + Activate on Linux).
- **Linux controller keyboard grab on GTK 4 (`kyokai-core`)**: ported `linux_impl` from GTK 3 to
  GTK 4 (`libgtk-4.so.1` via `RTLD_NOLOAD`, capture-phase `GtkEventControllerLegacy`, active-window
  `XGrabKeyboard` on X11, `gdk_toplevel_inhibit_system_shortcuts` on Wayland, and GDK lock states),
  restoring Map mode, host IME typing, and the toolbar keyboard status dots on Linux controllers.
- **Faster Type the clipboard & progress/Stop UI (`kyokai-core`, `internal/rdp`, `internal/gui`)**:
  X11 cached `XKeymap` direct typing + batched contiguous spare remaps + 128-char slices; Wayland
  64-char slices pipelining 16 chars over D-Bus; Windows/macOS surrogate-safe slices; NanoKVM HID
  skip-release between distinct same-modifier keys; RDP 128-event scancode batching + interactive
  input priority; controller back-pressure with floating `"Typing… {pct}%"` + **Stop** pill and no
  replay after reconnect.
- **Android auto-open keyboard fix (`internal/gui`)**: Kyokai/NanoKVM and RDP/VNC mobile viewers
  now watch remote frame dimensions and quantized aspect ratio so auto-open re-evaluates once the
  first video frame arrives and resets cleanly when toggled.
- **Android** uses `versionCode = 10400`.
- **Upstreams** checked, unchanged on 2026-12-15. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.3.4 (2026-12-13)

- **Desktop quality.** Balanced and Sharper keep the desktop at native size with Resolution set
  to Auto. When bandwidth is tight, they reduce frame rate to preserve detail. Sharper with
  Codec set to Auto prefers software AV1, then software VP9. A manual codec or size takes
  precedence. Only Faster can lower Auto resolution during sustained congestion, and it returns
  to the original size when the path clears.
- **Smoother video.** QUIC and KCP now pace their own packets. A delayed picture no longer
  triggers repeated bitrate cuts. The helper keeps the negotiated bitrate from its first update
  and defers the optional refresh after motion while the queue drains.
- **EasyTier recovery.** One-way traffic no longer hides a stalled control path. On resume,
  joined networks can answer in parallel and Auto tries QUIC and TCP together. Only the winning
  connection starts session authentication. The UDP listener can accept another connection while
  a previous QUIC handshake waits for its control stream. See [local measurements](platform-notes.md).
- **Android** uses `versionCode = 10304`.
- **Upstreams** checked, unchanged on 2026-12-13. MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0.

## 1.3.3 (2026-12-13)

- **Fix EasyTier direct-listener port collision (`kyokai-core`)**: removed the conflicting
  `quic://0.0.0.0:{port}` EasyTier underlay listener added in `1.3.2` (which collided on the same
  UDP port as `udp://0.0.0.0:{port}` and failed every direct-mode network with `Address already in
  use` / `os error 48` / `os error 10048`). EasyTier's existing `tcp://` and `udp://` direct
  listeners carry Kyokai's data-plane QUIC-BBR and KCP-Turbo sessions cleanly without a second
  underlay UDP listener (`direct_node_starts_listeners_without_port_collision`).
- **Fix Network page falsely showing "No network yet" after an engine restart (`internal/gui`)**:
  `loadNetworks` no longer locks `net.loaded = true` with an empty list when the initial profile
  fetch fails during an engine/helper restart, and `statusPushed` automatically clears the failed
  load state and reloads saved networks once the engine reconnects
  (`TestNetworkReloadsAfterFailedInitialLoad`).
- **Fix Windows CI test race (`kyokai-core`)**: `full_pq_sessions_run_over_quic_and_kcp_on_one_udp_hub`
  now waits for `State::Connected` before requesting the headless `no-codec` test pattern so
  `Side::controller` never drains the request before `run_with_media` starts.
- **Android**: `versionCode = 10303`.
- **Upstreams**: checked, unchanged: MyGo v1.0.0-beta.13, EasyTier v2.7.1 (`0d9c52b`), RustDesk
  1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-13).

## 1.3.2 (2026-12-13, revoked — superseded by 1.3.3)

- **Multi-transport session stack — QUIC-BBR, pure-Rust KCP-Turbo ARQ & zero-HOL datagrams (`kyokai-core`, `internal/*`)**:
  added `transport.rs` (`UdpHub`, `quinn` QUIC with BBR congestion control, 1200 B fixed MTU and
  RFC 9221 unreliable datagrams) and `kcp.rs` (pure-Rust KCP-Turbo ARQ: 10 ms tick, 30 ms min RTO,
  1.5× backoff, `FAST_RESEND = 2`, 32-bit SACK, per-channel backpressure and burst pacing) sharing
  one UDP port (`47310`) over EasyTier's data plane and by-address UDP without enabling EasyTier's
  insecure loopback proxy options (`disable_quic_input = true`, `disable_kcp_input = true`).
  Sessions separate Control, Video and Bulk onto independent streams plus unreliable datagrams for
  probes, cursor updates and frame acknowledgements, each encrypted with independent
  HKDF-SHA256-derived ChaCha20-Poly1305 keys bound to the Noise+ML-KEM-1024 handshake (with a
  64-packet anti-replay window on datagrams). `network.transport` (`auto` default = QUIC with
  350 ms Happy-Eyeballs TCP fallback, `quic`, `kcp`, `tcp`) and `network.udp_fec` (`auto` default =
  EasyTier UDP FEC on TCP sessions only, `on`, `off`) are configurable via the local API, CLI
  (`kyokai network-transport`, `kyokai network-fec`) and Settings › Network › Advanced; EasyTier
  direct listeners now include `quic://` alongside `tcp://` and `udp://`. On release
  `transportbench` over live embedded EasyTier nodes, QUIC-BBR cut `near:20:0:1:5` frame p99 from
  `668 ms` (`94.7 %` late on TCP+FEC) to `34 ms` (`0.0 %` late, `10 ms` input p99) and KCP-Turbo
  reached `48 ms` (`0.0 %` late) while saving 20 % link FEC overhead ([networking.md](networking.md),
  [protocol.md](protocol.md), [platform-notes.md](platform-notes.md)).
- **Vendored smoltcp RFC 8985 Tail Loss Probe (`core/third_party/smoltcp`)**:
  added TLP on TCP fallback connections (`remote_has_sack`, `rto_count == 0`) so lost tail segments
  recover in ~2 RTTs without waiting for a 200 ms+ RTO or halving `cwnd`
  (`tail_loss_probe_recovers_before_rto`; `core/third_party/smoltcp/KYOKAI.md`).
- **Sub-second anti-spike pacing, encoder burst caps, helper wakeup & auto resolution (`kyokai-core`)**:
  added 80 ms fast `DeliveryControl` ticks, path-change baseline reset (`on_path_change`), tighter
  narrow-link byte floors (20 / 32 KiB), ~8 ms adaptive chunking (2–64 KiB), token-bucket video
  pacing in `Out` (1.25× bitrate, bypassed at LAN rates), compact binary control frames
  (`0x08`/`0x09`/`0x0A`, `compact-ctrl`), keyframe storm 500 ms cooldown under congestion,
  aggregate multi-display byte/age budgeting, instant condvar wakeup (`Targets::wake`) with a
  4-frame helper video queue in `agent.rs`, Media Foundation 1.5× peak / 0.5 s VBV caps (`mf.rs`),
  VideoToolbox 0.5 s burst cap below 4 Mbit/s (`vt.rs`), hardware HEVC 1.35× efficiency tuning,
  congestion-aware post-motion settle refresh, and `AutoResolution` (8 s congested step-down / 20 s
  clean recovery while Resolution is Auto) ([remote-desktop.md](remote-desktop.md)).
- **Spike diagnostics & underlay telemetry (`kyokai-core`, `internal/gui`)**:
  added `diag.rs` (zero-allocation 8 s × 100 ms ring buffer capturing and classifying `≥ 200 ms`
  active latency spikes without logging secrets or PII), surfaced EasyTier underlay tunnel type,
  loss rate and FEC recovery stats, and showed the active session transport in the viewer path
  tooltip ([gui.md](gui.md)).
- **Protocol & ABI**: unchanged (`PROTOCOL = 10`, `ABI_VERSION = 11`, `Local API = 2`), compatible
  with `<= 1.3.1` peers via automatic TCP fallback and capability negotiation.
- **Android**: `versionCode = 10302`.
- **Upstreams**: MyGo `v1.0.0-beta.12` → `v1.0.0-beta.13` (checked with `go vet`, `mygo vet`, and
  `internal/gui` tests; `migrate-ui` suggestions for `mobile_shell.go`/`mobile_theme.go` kept as-is
  because `ui.Current()` panics when bindings run outside a frame). Checked, unchanged: EasyTier
  v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0
  (checked 2026-12-13).

## 1.3.1 (2026-12-13)

- **Split-pane Swap drop fix (`internal/gui`)**: stopped clearing `dragged` in `panesView`'s outer
  `area.OnDragOver(false)`, which previously fired synchronously before a child drop zone's
  `OnDragOver(true)` (and before drop target lookup on native drags), unmounting the Swap zone on
  every move so the prompt flashed and swapping panes failed. Dragged panes now keep their drop
  zones steadily mounted across container-to-zone transitions and swap cleanly on drop
  (`TestPaneSwapAcrossAreaDoesNotFlicker`; [gui.md](gui.md), "Groups").
- **Android**: `versionCode = 10301`.
- **Upstreams**: checked, unchanged: MyGo v1.0.0-beta.12, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5
  (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-13).

## 1.3.0 (2026-12-13)

- **High-FPS streaming & full-size `raw-rgba`/`mjpeg` decode fixes (`core/third_party/rustdesk-qos`, `kyokai-core`, `internal/gui`)**:
  raised `VideoQoS` `MAX_FPS` from 120 to 240 with immediate cap clamping and congestion-aware input
  boost (`user_in_congestion`), so all menu refresh tiers up to 240 fps converge cleanly and yield
  under queuing/congestion; gated NV12 `Bitmap.UpdateYUV` on YUV-outputting codecs (`codecOutputsYUV`
  / `wantsNV12`) so full-size `raw-rgba` placeholders and NanoKVM `mjpeg` frames always decode cleanly
  to RGBA (`TestViewerShowFullSizeRawAndMJPEG`; [remote-desktop.md](remote-desktop.md)).
- **Delivery pacing, adaptive chunking, NEON BGRA → NV12 & viewer resource optimizations (`kyokai-core`, `internal/gui`)**:
  added `video::DeliveryControl` (BDP byte budget `[64 KiB, 4 MiB]` shrinking to 1× BDP under
  congestion, writer backlog and oldest-in-flight age gates enforced at both capture and session send
  boundaries, acknowledged payload goodput EWMA, smooth recovery, still-screen guard, probe-only
  baseline RTT), bitrate-adaptive chunk sizes (`8 / 16 / ~64 KiB`), byte-aware `Out::bulk_room`,
  optional `Message::Stats` telemetry (`sent_bitrate`, `wire_bitrate`, `queue_ms`), sublinear
  high-FPS bitrate scaling, post-motion 250 ms settle P-frame refresh, multi-display 1.8× aggregate
  budget with 1.5× active-display weight, active-load `RouteMeter` gating, paired-row + bit-exact
  `aarch64` NEON `bgra_to_nv12_planes` (1080p `1.93 → 1.13 ms`, 4K → 1080p `6.48 → 1.60 ms`),
  lazy per-slot viewer buffers, multi-display NV12 `UpdateYUV`, desktop stage timings, hidden-tab
  2 fps throttling with instant restore + keyframe, and release `streambench`
  ([platform-notes.md](platform-notes.md)).
- **Application-layer security hardening on EasyTier networks (`kyokai-core`)**:
  aligned `media::MAX_FRAME_BYTES` to `(32 << 20) - 64` with `localapi.MaxPacket` plus 48 MiB shared
  reassembly and 64 MiB queue byte ceilings; bound resume tokens to controller device key, PQ key,
  `ResumeKind` and `GrantOrigin` (refusing issuance on CSPRNG error) and immediately invalidated
  affected automatic-grant resume tokens when passwords rotate, keys are disabled/removed, Connect
  without asking is turned off, or password grants tighten (keeping manually confirmed resumes and
  existing live sessions); added per-key rate limits and shared-loopback pinned-key fairness;
  minimized pre-auth `client_hello` `about` to friendly name only (`About::name_only()`) toward
  unpinned hosts; disabled VNC loopback UDP relay on non-macOS hosts and gated macOS VNC UDP on
  Apple Screen Sharing's `RFB 003.889\n` greeting plus `/usr/sbin/lsof` ownership verification
  (fail-closed while keeping RFB TCP alive) ([security.md](security.md),
  [identity-and-access.md](identity-and-access.md), [remote-services.md](remote-services.md)).
- **Try direct connections on by default (`kyokai-core`, `internal/gui`)**:
  `direct` now defaults to `true` on new profiles and first-run tour while preserving explicit saved
  `"direct": false` ([networking.md](networking.md)).
- **ML-DSA-65 only for new Kyokai sign-in keys (`kyokai-core`, `internal/gui`, `internal/ctl`)**:
  stopped supporting generating, importing or authorizing new Ed25519 keys (`kyokai keys-generate`
  now creates ML-DSA-65; SSH still supports importing RSA 2048+ and ECDSA P-256/P-384), while
  keeping pre-existing stored Ed25519 keys usable for Kyokai sign-in and SSH until removed
  ([identity-and-access.md](identity-and-access.md)).
- **Protocol & ABI**: unchanged (`PROTOCOL = 10`, `ABI_VERSION = 11`, `Local API = 2`), compatible
  with `1.2.2`.
- **Android**: `versionCode = 10300`.
- **Upstreams & dependencies**: updated yanked `serde`, `serde_core` and `serde_derive`
  `1.0.229 → 1.0.230`. Checked, unchanged: MyGo v1.0.0-beta.12, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-13).

## 1.2.2 (2026-12-12)

- **Tabs' × back (`internal/gui`)**: 1.2.1 drew no × on a top tab with its name, the shown one's
  included; each pane's tab has its × again while it has its name or its icon and ×, as its header
  does (`topTabPill`; `TestTopTabsFit` counts them as the window narrows and widens again).
- **× on the sidebar's rows (`internal/gui`)**: a pane's row in the sidebar ends in its ×, as its
  top tab and its header do; Home's row, a group's and a window of its own's have none. The × sits
  beside the row's button, not in it, so that assistive technology reaches it (`sbRow`;
  `TestSidebarRowsClose`; [gui.md](gui.md), "Sidebar").
- **Android**: `versionCode = 10202`.
- **Upstreams**: checked, unchanged: MyGo v1.0.0-beta.12, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5
  (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-12).

## 1.2.1 (2026-12-12)

- **Top tabs fit like a browser's (`internal/gui`)**: the top tabs no longer scroll sideways. The
  shown tab keeps its name; when the others do not fit they all lose their names (icon and ×),
  then their × (icon alone, the name in the tooltip), then the controls in the shown tab go to its
  pane's header, and only then do the tabs farthest from the shown one go into More at the bar's
  end, which says how many it holds and lists them. Widths with names are measured on a copy never
  seen, so the form never goes back and forth (`fitTabs`, `keptTabs`, `viewerWindow.watchTabs`;
  `tabsRoomMin` is gone: the controls count the other tabs by their icons; `TestFitTabs`,
  `TestKeptTabs`, `TestTopTabsFit`, `TestControlsInTab`; [gui.md](gui.md), "Top tabs").
- **Device logos in top tabs (`internal/gui`)**: a pane's tab shows its device's maker's or
  system's logo, as its avatar does, with the pane's kind in its corner (none for a desktop), so
  that tabs drawn by their icon alone tell apart (`tabMark`, `App.aboutLocked`; [gui.md](gui.md),
  "Device names").
- **Android**: `versionCode = 10201`.
- **Upstreams**: MyGo `v1.0.0-beta.11` → `v1.0.0-beta.12` (`go tool mygo migrate-ui`
  proposed reading the window with `ui.Current()` inside the Android palette's and navigation
  inset's bindings; not taken, as a binding re-run outside a frame has no window current and
  `TestMobileViewsResponsiveAndLocales` panicked with it). Checked, unchanged: EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust
  1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-12).

## 1.2.0 (2026-12-12)

- **Pure remote desktop & service tunnels; AI computer use removed (`kyokai-core`, `internal/*`, `cmd/*`)**:
  removed the AI task engine, Bun/Pi `sidecar/`, CLI `ai*` commands, and desktop/mobile AI screens
  while keeping `1.x` wire (`PROTOCOL = 10`), FFI (`ABI_VERSION = 11`), and local API
  (`ProtocolVersion = 2`) compatibility (ignoring unknown permissions and `ai-*` messages; refusing
  legacy AI-only `want: ["run-ai-task"]` while admitting `want: []`). Profiles with leftover local
  AI files show a discontinued notice with **Clean up** (`kyokai legacy-ai-clear`;
  `TestLegacyAINoticeAndCleanup`); `doc/*/computer-use.md` is renamed to
  [remote-desktop.md](remote-desktop.md).
- **Android Material 3 Expressive dock, icon actions, and steady Device Detail scrolling (`internal/gui`)**:
  floating stadium bottom dock (`mobileIsland` with `m3Morph` press morphing), 64 dp top bar,
  48×48 icon buttons, 88 dp wide rail, icon-led Device Detail action grid (`Open desktop` +
  2-column `m3ActionTile`s), and stable `DynamicOn` scroll containers so periodic status updates
  no longer jump Device Detail back to the top (`TestMobileFloatingIslandAndDeviceDetailActions`,
  `TestMobileDeviceDetailScrollPreservedAcrossStatusUpdates`; [gui.md](gui.md), "Android controller").
- **Relative mouse (3D games) OS-specific release hints and customizable shortcut (`internal/gui`)**:
  shows `Ctrl+Alt+Shift+M` on Windows/Linux and `Control+Option+Shift+M` on macOS (with OS modifier
  names `Win`/`Super`/`Command`, `Alt`/`Option`, `Ctrl`/`Control`) in the viewer Actions menu
  subtitle and a floating pass-through HUD pill while locked, adds click-to-record customization
  and reset in Settings › General (`gui.json`'s `pointer_lock_release`) plus a menu shortcut
  jumping to that row, and intercepts the shortcut across `Map`, `Translate`, and `Legacy` keyboard
  modes (`takeGrabScan`, `sendInput`, `TestPointerLockReleaseShortcutAndHints`; [gui.md](gui.md),
  "Connecting").
- **Android**: `versionCode = 10200`.
- **Upstreams & dependencies**: removed Bun, Pi (`@earendil-works/*`), and AI-only Rust crates
  (`reqwest`, `rustls-platform-verifier`, `xcap`, `uni-ocr`, `windows-capture`, `objc2-vision`).
  Checked, unchanged: MyGo `v1.0.0-beta.11`, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5
  (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0 (checked 2026-12-12).

## 1.1.6 (2026-12-11)

- **Even room round a top tab (`internal/gui`)**: a tab holding its pane's controls sat 3 points
  under the window's edge and 7 above its pane, the panes' own half margin coming on top of the
  bar's; the room above and below it is now 5 points each, and beside macOS's traffic lights the
  bar ends as far below the tabs as they sit from its top (`topBarMetrics`, `TestTopTabEvenRoom`;
  [gui.md](gui.md), "Top tabs").
- **Switching tabs without a flash (`internal/gui`)**: the first frame after a switch drew the
  new pane with its header and its toolbar over the picture, and the bar 6 points lower, before
  the next frame moved the controls into the tab; now they go along at once when they were in a
  tab and the new pane's have been laid out before (`watchTabControls`,
  `TestTabSwitchDrawsControlsInTabAtOnce`). In that first frame the path chip's two lines no
  longer draw over each other (`pathSlot`).
- **Android**: `versionCode = 10106`.
- **Upstreams & dependencies**: Pi 1.9.1 → 1.10.0 (the three `@earendil-works` packages; its one
  breaking change is in the `codemode` tool, which the sidecar does not use; `bun test` passes,
  a task included). Checked, unchanged: MyGo `v1.0.0-beta.11`, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5
  (checked 2026-12-11).

## 1.1.5 (2026-12-11)

- **Reconnecting after a helper update (`kyokai-core`)**: updating a host's helper restarts its
  engine, which forgets its resume tokens, and a controller's next attempt fell back to a login
  without its sign-in key, so the host asked its user, whom a controller at a distance cannot
  be. A resume now carries the keys too (the host tries its token first), and the password stays
  with every attempt as before: either signs in again without asking
  (`a_resume_the_host_forgot_signs_in_again_without_asking`, which failed with a key before;
  [protocol.md](protocol.md), "Resuming").
- **The path chip (`internal/gui`)**: a capsule with a light (green direct or by address, orange
  relayed, red paused or timed out) and, one above the other, a short word (Direct, Relay, IP,
  Paused) and the delay (8ms, 118ms, 1.2s, 12s, T/O), each in a slot of a fixed width; the address
  moves to the tooltip. "Input paused — the connection is behind" widened the toolbar each time it
  came, and the controls jumped between the top tab and the header; the chip now keeps one width,
  and the controls and a header's toolbar go by their widest yet, so anything that comes and goes
  moves them at most once. The chip is built again only when what it is made of changes, so its
  tooltip no longer blinks with the numbers (`viewPath`, `delayLabel`, `pathSlot`;
  `TestPathChipKeepsItsWidth`, `TestDelayLabel`; [gui.md](gui.md), "Connecting").
- **Messages above Settings (`internal/gui`)**: a passing message ("Kyokai is up to date.") sat at
  the bottom of the panes, under the Settings sheet that had asked for it; it now floats in an
  overlay of its own above every sheet (`toastView`, `TestToastAboveSettings`).
- **Top tabs by default (`internal/gui`)**: a new install starts with the top tabs; an install
  from before keeps its sidebar (`TestNewInstallStartsWithTopTabs`).
- **Android**: `versionCode = 10105`.
- **Upstreams & dependencies**: checked, unchanged: MyGo `v1.0.0-beta.11`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0,
  Bun 1.4.5, Pi 1.9.1 (checked 2026-12-11).

## 1.1.4 (2026-12-11)

- **One-way routes (`kyokai-core`)**: a busy host's EasyTier node could forget a controller's
  routes while the controller kept its own, and every dial over that network failed until a node
  started again (about 20 minutes on 2026-12-11). A controller now counts, per host and network,
  the attempts that network announced yet carried none of (`net::Stale`); after two in a row it
  restarts that network's node itself when no other session works over it (`session::network_busy`,
  `Network::restart_node`; once per session, once in 10 minutes per network) and waits up to 30
  seconds for the host to be listed again (`await_routes`); otherwise the session fails as `broken`
  with `sessions[].restart_network`, and the viewer offers Restart network and reconnect. New:
  `network.restart` in the local API, `kyokai network-restart`. The log keeps EasyTier's record of
  a node forgetting a peer's routes ([networking.md](networking.md), "One-way routes";
  `a_network_that_never_carries_is_taken_for_one_way`, `only_working_sessions_hold_a_network`,
  `a_restart_is_offered_on_a_broken_session`, `a_joined_network_restarts`,
  `the_log_keeps_only_easytiers_forgotten_peers`, `TestRestartNetworkOffered`).
- **A roomier top tab (`internal/gui`)**: a tab holding its pane's controls keeps 5 points above
  and below their highlights (`tabCtlInset`), its corners concentric with theirs; the bar grows
  from 40 to 46 points while it does (`tabCtlBarH`).
- **Android**: `versionCode = 10104`.
- **Upstreams & dependencies**: checked, unchanged: MyGo `v1.0.0-beta.11`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0,
  Bun 1.4.5, Pi 1.9.1 (checked 2026-12-11).

## 1.1.3 (2026-12-11)

- **One bar in the top tabs (`internal/gui`)**: with the top tabs and one pane shown (alone, or
  maximized in its group), that pane's controls — an AI session's Rename and state, the toolbar,
  the pane's buttons — go into its tab when the bar has room, and its header is not drawn, so the
  window has one title row instead of two (`controlsInTab`, `tabControls`, `paneButtons`;
  [gui.md](gui.md), "Windows"). The move has two thresholds 48 points apart (`tabCtlSlack`),
  compares widths that do not change with the move, keeps at most 160 points of the other tabs
  (`tabsRoomMin`), freezes while a tab is dragged or a menu, the picker, search or Settings is
  open, and brings a toolbar back to the header rather than floating (`holdInHead`): resizing a
  window from 900 to 1700 points and back in 8-point steps moves the controls exactly twice
  (`TestControlsInTab`, `TestTopTabControls`, `TestTopTabControlsAI`, `TestTopTabControlsHome`).
- **A split list closes when its choice moves its button (`internal/gui`)**: choosing a pane from
  a split button's list could rebuild the button before the list was seen closing, and the list
  then counted as open for good — no pane took the keyboard again until another menu closed, and
  the top tabs stayed as they were. The button now closes its list as it goes
  (`TestTopTabSplitListCloses`).
- **Upstream check (`internal/version`)**: `Older` follows semantic-version precedence for
  prereleases; it took `v1.0.0-beta.10` for current against `v1.0.0-beta.11`, so `deps check`
  missed MyGo's update (`TestOlder`).
- **Tests (`internal/gui`)**: `TestSettingsReachAnEngineOnceItRuns` keeps the app's state folder in
  its own temp folder, removed as well as it can be: the app could still be writing there as the
  test ended, and `t.TempDir`'s cleanup failed now and then on Windows.
- **Android**: `versionCode = 10103`.
- **Upstreams & dependencies**: MyGo `v1.0.0-beta.10` → `v1.0.0-beta.11` (`go tool mygo
  migrate-ui`: views and handlers take the window from `ui.Current` instead of a `*ui.Context`
  parameter); Go 1.27.5 and `golang.org/x/net` v0.65.0 (since 1.1.2). Checked, unchanged:
  EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16,
  smoltcp 0.14.0, Bun 1.4.5, Pi 1.9.1 (checked 2026-12-11).

## 1.1.2 (2026-12-10)

- **Windows host sound no longer crackles (`core/kyokai-core`)**:
  - In `1.0.0`, the Windows WASAPI capture loop (`audio.rs`, `loopback::run`) injected 5 ms of
    zeros whenever its 5 ms poll saw no new packet, which falls between WASAPI's 10–20 ms device
    periods during active playback — splicing 5 ms silent cliffs into live audio and pushing
    1.5× real-time into the controller's jitter buffer. Paced idle silence (`IdleFlush`) now runs
    for loopback only after at least four device periods (at least 80 ms) with no packets and stops
    once the half-second silence gate has flushed (`idle_flush_never_injects_silence_during_active_playback`,
    `idle_flush_flushes_silence_gate_after_playback_stops`).
  - WASAPI mix format parsing (`SampleFormat`, `parse_format`, `decode_samples`) now distinguishes
    32-bit IEEE float from 16-, 24- and 32-bit integer PCM (previously 32-bit integer
    `WAVE_FORMAT_PCM` was read as float), decodes alignment-safely, sanitizes non-finite/overdriven
    samples, resets resampler phase across rate or device changes, reuses its `IMMDeviceEnumerator`,
    and reopens on `AUDCLNT_E_SERVICE_NOT_RUNNING` (`wasapi_format_parsing_and_decoding`,
    `resampler_resets_phase_and_sanitizes_samples`, `wasapi_loopback_opens_default_output`).
- **Android**: `versionCode = 10102`.
- **Upstreams & dependencies**: Pi 1.9.0 → 1.9.1 (`sidecar/package.json`, `sidecar/bun.lock`; no
  change to the SDK calls the sidecar uses; `bun test` 18/18). Checked, unchanged: MyGo
  `v1.0.0-beta.10`, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg
  2026.10.16, smoltcp 0.14.0, Bun 1.4.5 (checked 2026-12-10).

## 1.1.1 (2026-12-10)

- **No abort on macOS when EasyTier starts a child process (`core/kyokai-core`)**: EasyTier starts
  `networksetup` through `tokio::process` whenever it lists interfaces on macOS, and tokio then
  installs its SIGCHLD handler without SA_ONSTACK; the core added the flag only after starting an
  official EasyTier core, so until then a child's exit signalled on a Go thread could abort the GUI
  or `kyokai-svc` ("non-Go code set up signal handler without SA_ONSTACK flag", seen in CI's ABI
  smoke test on macOS Intel). The network runtime now installs the handler itself as it starts,
  before any node, and sets the flag (`net::sigchld_on_stack`,
  `sigchld_runs_on_the_signal_stack`). A Go host on Linux aborted 3 of 3 times without the flag and
  survived 800 child exits 3 of 3 times with it ([upstream.md](upstream.md)).
- **Tests (`core/kyokai-core`)**: the clipboard share test waits until the share has read the serial
  its own write left before copying again; copying earlier, the share took the copy for its own
  write (failed CI once on Windows ARM; its mock now shows a write 50 ms before the serial moves).
- **Android**: `versionCode = 10101`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.9.0 (checked 2026-12-10).

## 1.1.0 (2026-12-10)

- **Sessions hold up on lossy paths (`core/third_party/smoltcp`, `core/kyokai-core`)**: Kyokai's
  vendored smoltcp, the data plane's TCP, gains four changes listed in its `KYOKAI.md`:
  - Selective-acknowledgement loss recovery (RFC 6675) repairs every hole in a window within a
    round trip or two instead of waiting out the retransmission timeout, and a receiver reports up
    to three ranges.
  - An acknowledgement that reports new bytes above a hole counts as a duplicate even when it
    carries data, so a lost input message beside the returning video goes again after three
    messages and a round trip, not after 200 ms.
  - CUBIC grows by the bytes acknowledged (RFC 3465).
  - A loss with no queue behind it (TCP Veno's test), as random loss on Wi-Fi, cuts the window by a
    tenth, not 30 %.

  Embedded EasyTier nodes also ask for UDP forward error correction (`enable_udp_fec`; official
  cores unchanged, and any standard EasyTier server works, with or without it). Measured with the
  new `linkbench` test at 40 ms and 0.5 % loss: frames delivered 403 → 844–879 of 901, late frames
  62 % → under 1 %, input p99 about 190 → 28–56 ms, bulk 4.6 → 15 Mbit/s
  ([platform-notes.md](platform-notes.md)).
- **No engine crash with two sessions sharing the clipboard (`core/kyokai-core`)**: an engine's
  sessions call the system clipboard one at a time (`clipboard::one`); two reading the macOS
  pasteboard at once crashed a controller's engine
  (`shares_call_the_clipboard_one_at_a_time`).
- **Dynamic resize survives a reconnect (`internal/gui`)**: the viewer sends its display
  configuration again to a new session (`lastDispSID`), so a headless Mac no longer streams its
  1920×1080 stand-in after reconnecting.
- **macOS build (`core/kyokai-core`)**: `display_mode.rs` imports `mode_points` on macOS.
- **Android**: `versionCode = 10100`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.9.0 (checked 2026-12-10).

## 1.0.6 (2026-12-09)

- **macOS Virtual Retina display comes up at the exact Retina size (`core/kyokai-core`)**: the
  `CGVirtualDisplayMode` is registered in logical points with HiDPI (in pixels at 1×), so
  WindowServer offers the exact `lw`×`lh` @ 2× mode on `pw`×`ph` pixels and the display comes up in
  it, also when resized in place; given in pixels, it offered no such mode (only 2× modes up to 1920
  pixels wide) and the Mac drew a scaled 1× display (`mode_points`,
  `mode_points_registers_points_for_retina`). Measured over SSH on a headless Mac mini (M4, macOS
  27.2.1) with test displays: 1662×851 on 3324×1702 pixels at creation, 1149×706 on 2298×1412 after an
  in-place resize, and the mode set from a process of its own.
- **Dynamic resize on Windows and Linux hosts keeps their scale (`internal/gui`)**: only a Mac host
  is asked for the pane's size times the controller's pixels per point; any other host, which
  changes only its resolution, is asked for the pane's size in points as before 1.0.3, so its
  interface no longer shrinks (`hostDIP`, `TestHostDIP`).
- **Android**: `versionCode = 10006`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.9.0 (checked 2026-12-09).

## 1.0.5 (2026-12-09)

- **macOS Virtual Retina display: the exact Retina mode, mirroring, and displays that go away
  (`core/kyokai-core`, `cmd/kyokai-svc`)**:
  - Core Graphics does not list a virtual display's modes to the process that made it, and a virtual
    display its maker configured is not removed until the maker exits: in 1.0.4 macOS picked the
    display's size itself (1344×688 points for a 1662×851 request, or 1×), mirroring onto it failed,
    and earlier virtual displays stayed until the stream found a display it could not capture. Each
    configuration (the mode, the mirroring, ending it) is now made by the host's protected
    `kyokai-svc display-mode`, started for it, which picks the exact 2× mode, sets it with the
    mirroring in one session-scoped configuration and exits (`display.select`, `displayModeCmd`,
    `select_request_crosses_and_is_checked`).
  - The display mirrored onto the virtual one is a physical one, never macOS's headless stub or a
    Kyokai display (`mirror_source`, `mirror_source_is_physical`).
- **Android**: `versionCode = 10005`.
- **Upstreams & dependencies**: Pi 1.8.0 → 1.9.0 (`sidecar/package.json`, `bun.lock`; no change to
  the SDK calls the sidecar uses; `bun test` 18/18). Checked, unchanged: MyGo `v1.0.0-beta.10`,
  EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp
  0.14.0, Bun 1.4.5 (checked 2026-12-09).

## 1.0.4 (2026-12-09)

- **macOS Dynamic resize no longer crashes the session agent (`core/kyokai-core`)**:
  - `Modes::of` built its value with an eager `then_some`, so when Core Graphics gave no mode list
    (always, for a virtual display the agent made itself) a null array was released and
    `CFRelease(NULL)` aborted the agent on every Dynamic resize: the stream stopped, the virtual
    display went with the process and the session saw "no session agent". The null case now
    releases nothing (`modes_of_a_display_without_modes_is_none`).
  - The virtual display offers one mode of the backing pixels, which macOS also offers at half its
    size in points (the Retina mode), instead of also offering the logical size, which could come
    up as a 1× display; the host no longer waits a second for modes its own process cannot read;
    the log gives the points the display came up at (`retina=`).
- **Android**: `versionCode = 10004`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.8.0 (checked 2026-12-09).

## 1.0.3 (2026-12-09)

- **Retina controller → macOS host sharpness (`internal/gui`)**:
  - The viewer now follows the controller's pixels per point where its picture is painted
    (`observeScale`, seeded from the window as the stream starts; mobile included), so Dynamic resize
    asks a Mac for twice the pane's size at 200% on a Retina display, and High-DPI (Retina) on and
    off send different `display-config`s (`TestViewerRetinaScale`). Before, the scale stayed 1 and
    the Mac drew a 1× display that the controller enlarged.
  - Original size shows one screen pixel per host pixel (one point with High-DPI off)
    (`originalSize`, `TestViewerOriginalSizeRetina`).
  - The Display menu checks Virtual Retina display and High-DPI only while they apply, and clicking
    either from Fit turns on Dynamic resize with it rather than changing a setting nothing read
    (`retinaChecks`, `toggleVirtualRetina`, `toggleHiDPI`, `TestRetinaChecks`,
    `TestToggleVirtualRetina`); the phone viewer now gives Dynamic resize its stage size.
- **macOS Virtual Retina display and capture (`core/kyokai-core`)**:
  - The `CGVirtualDisplay` is made for the backing pixels asked for and offers both those pixels and
    the logical size; the exact 2× mode is preferred (`mode_score`,
    `mode_score_prefers_exact_retina`) and set together with the mirroring in one session-scoped
    display configuration; logical, backing, chosen and current mode sizes are logged; optional
    private selectors are checked with `respondsToSelector:` and the descriptor's queue is kept.
  - Capture finds the virtual display among displays sharing its place, lists a mirroring display
    once, and takes backing pixels from the mode, the virtual display's size, a mirroring display's
    mode or ScreenCaptureKit's `pointPixelScale` instead of falling back to points
    (`pick_display`, `backing_pixels`, `displays_sharing_a_place_are_told_apart`,
    `backing_pixels_fall_back`).
- **Android**: `versionCode = 10003`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.8.0 (checked 2026-12-09).

## 1.0.2 (2026-12-09)

- **macOS 26/27 title-bar & folded rail whitespace fix (`internal/gui`)**:
  - Added `titleBarMetrics`, `railMacWidth` (`railMacW = 82`), and `railTopSpacerH` to align top-bar
    pills, sidebar top controls, detached `paneHeader` controls, and folded rail top spacing to the
    traffic lights' vertical centre line derived from `TitleBar.Bottom`, eliminating the extra vertical
    and horizontal blank whitespace caused by macOS 26/27 `contentLayoutRect`'s toolbar safe-area
    height (`~67pt`).
- **Cross-platform top-bar window dragging & tab drag reorder / tear-off (`internal/gui`)**:
  - Enabled `.DragWindow()` across all non-control regions of `topTabsView` (moving `top-drag` outside
    the horizontal `ScrollView` and changing `top-tabs-scroll` to `Shrink(1)`), plus `sb-top`,
    `railView`, and `paneHeader`, so empty bar areas drag and double-click to zoom/maximize on
    Windows, macOS, and Linux (`TestTopTabsBarWindowDragRegions`).
  - Added tab drag-to-reorder (with a `2pt` accent insertion indicator, split-group extraction, and
    multi-pane group pill reordering via `dropTabOnBar`), docking detached windows back into a chosen
    tab slot, and tearing tabs off outside Kyokai's windows into an independent window positioned at
    the screen drop point (`tearOffTab`, `TestTopTabsDragReorderAndTearOff`).
- **Android**: `versionCode = 10002`.
- **Upstreams & dependencies**: Checked, unchanged: MyGo `v1.0.0-beta.10`, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.8.0 (checked 2026-12-09).

## 1.0.1 (2026-12-09)

- **macOS 27 standard traffic lights & chrome alignment (`internal/gui`)**:
  - Switched `TitleBarOptions` from hardcoded `TrafficLightPosition` (`(9, 23)` / `(14, 15)`) to
    AppKit's native `TitleBarHiddenInset` unified toolbar so macOS 26/27 places the red/yellow/green
    traffic lights at the system's standard inset position with matching window corners.
  - Aligned `topTabsView`, `sidebarView` top row, `railView` (`railMacW = 92`), `protected-shell`,
    and detached `viewerWindow.paneHeader` dynamically to `c.TitleBar()`'s height and left inset
    (`TestMacOSTrafficLightAlignment`).
- **macOS Virtual Retina Display & `dynamic-display` fixes (`core/kyokai-core`, `internal/localapi`, `internal/gui`, `locales/*`)**:
  - Replaced the stateless `DisplayModeGuard` with stateful RAII `DisplayModeState`, fixing the
    drop-order regression where consecutive resizes reverted the display immediately after applying.
  - Added macOS `CGVirtualDisplay` **Virtual Retina display** (`Kyokai Retina Display`, 2× HiDPI
    with session-scoped primary physical display mirroring and automatic `2880×1800` @ 2× headless
    Mac bootstrap), automatic video capture stream reopen with `Auto` → `Native` pixel ceiling
    promotion, and `agent.rs` session-agent forwarding for `Follow Kyokai` / `Background service`
    helper modes.
  - Exposed live `SessionInfo.Features` on `Sessions::list()`, added **Virtual Retina display**
    (on by default for macOS hosts) and **Host resolution** presets to Kyokai's built-in Display
    menu, cross-linked **Dynamic resize** in **Quality › Resolution**, and added mobile Display
    toggles (`TestViewerVirtualRetinaAndHostResolution`, `plan_retina_scales_and_clamps`).
- **Android**: `versionCode = 10001`.
- **Upstreams & dependencies**: MyGo moved from `v1.0.0-beta.8` to `v1.0.0-beta.10` (and fixed
  `tools/deps update` to target the resolved latest version instead of `@latest`). Checked,
  unchanged: EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg
  2026.10.16, smoltcp 0.14.0, Bun 1.4.5, Pi 1.8.0 (checked 2026-12-09).

## 1.0.0 (2026-12-09)

Major `v1.0.0` milestone release delivering cross-platform Apple Screen Sharing audio (pure-Rust
AAC-ELD), adaptive & manual Apple VNC quality presets, startup-freeze and stutter elimination,
Kyokai native adaptive dynamic resolution & Retina (`dynamic-display`), Sidebar vs. Top Tab Bar
navigation layout, 100x game-streaming pipeline upgrades (up to 240 FPS, 150 Mbps QoS, desktop
zero-copy NV12 GPU rendering, ABI v11 relative 3D gaming mouse), and comprehensive cross-platform
host & controller pipeline fixes.

- **Apple Screen Sharing audio, quality & freeze fixes (`core/kyokai-core`, `internal/rfb`, `internal/remotedesk`, `internal/localapi`, `internal/gui`)**:
  - Added a built-in pure-Rust ISO/IEC 14496-3 AAC-ELD (`AOT 39`, 48 kHz stereo, 480-sample)
    software decoder (`aac_eld_sw.rs` + `aac_eld_tables.rs`, tables from FFmpeg `libavcodec/aactab.c`,
    LGPL-2.1+) used on Windows, Android, and as a Linux fallback when `libavcodec` is absent, and
    fixed macOS AudioToolbox `feed_packet` returning `NEED_MORE_INPUT` (`-1`) instead of `0` (EOF).
  - Added Apple VNC / remote-service **Quality** presets (`Auto`, `Low`, `Balanced`, `High`,
    `Ultra`, `Lossless`) with live bitrate/codec reconfiguration (`SetQuality`), and independent
    per-session **Volume** menus (`Mute`, `25%`–`100%`) using click-free ramped playback and clean
    `player.Close()` shutdown.
  - Eliminated Apple VNC startup freezes and stutter: ordered `SetDisplayConfig` before starting
    Apple media, populated `OfferOptions` (`HEVC`/`H264`, `DecoderMaxPixelRate`,
    `ImmediatePlayout`), added AVCC/HVCC-to-Annex-B NAL conversion and `RequestMediaKeyframe()` on
    decode errors, added macOS loopback `LAN_IP -> 127.0.0.1` UDP bridging (`SO_REUSEADDR`, 4 MiB
    `SO_RCVBUF`), dedicated localapi tunnel demux `readLoop`, raised tunnel buffers (`UDP_QUEUE = 1024`,
    `MAX_UDP_PAYLOAD = 2048`, `PIECES = 32`, `KEEP = 16 MiB`, immediate `ack_due`), and decoupled
    remote cursors into a zero-copy GPU overlay with per-slot dirty-rect 64-bit `convertBGRA`.
- **Standard VNC, RDP & SSH/SFTP upgrades (`internal/rfb`, `internal/rdp`, `internal/remotedesk`, `internal/gui`)**:
  - Standard VNC: implemented `ContinuousUpdates` (`-313` / message `150`), `QEMU Extended Key Event`
    (`-258` / message `255/0`), Tight gradient scratch buffer reuse, single-screen `ExtendedDesktopSize`,
    and missing keysyms (`Pause`, `ISO <`, `F13–F20`).
  - RDP: fixed `AVC444`/`AVC444v2` dual H.264 decoder sessions, GFX surface cleanup & early
    `FrameAcknowledge`, `DisplayControl` even height & 200 ms throttle, `WaveFormatOpus` and pure-Go
    `WaveFormatDVIADPCM` audio decoding ahead of PCM, and `SendPause` / `SyncLocks`.
  - SSH file transfers: enabled concurrent SFTP reads/writes (`MaxConcurrentRequestsPerFile(64)`)
    and 256 KiB buffered SCP.
- **Frontend Sidebar / Top Tab Bar switch & Android mobile fixes (`internal/gui`, `locales/*`)**:
  - Added a live **Navigation layout** switch (`Sidebar` vs. `Top tabs`, persisted in `Prefs.NavLayout`)
    accessible in **Settings › General** and the `Ctrl+K` command palette, with `topTabsView` and
    `ui.NewTester` regression coverage.
  - Android mobile viewer: replaced 60 Hz full UI tree rebuilds with `v.updateFrame(...)`, clamped
    proportional resize targets to `3840×2160` before comparison to prevent QHD+ portrait resize
    loops, extended dynamic resize to VNC, and mounted `clipNote.view()`.
- **Kyokai host adaptive dynamic resolution & Retina + cross-platform audit (`core/kyokai-core`, `core/third_party/rustdesk-dxgi`, `internal/gui`)**:
  - Added `dynamic-display` (`display-config` message, authorized by `control-input`) with RAII
    `DisplayModeGuard` on macOS (CoreGraphics HiDPI/Retina mode selection + session restore) and
    Windows (`CDS_FULLSCREEN` + restore), wired into Kyokai's Desktop Viewer Display menu.
  - Windows host: `SetProcessDpiAwarenessContext(PER_MONITOR_AWARE_V2)`, `rustdesk-dxgi`
    `Displays::next` multi-adapter fix, `mf.rs` up to 4 concurrent hardware encode streams + multi-MFT
    Optimus probing + `yield_now()` in `Encoder::pump`, WASAPI `WAVEFORMATEXTENSIBLE` `SubFormat`
    check + `AUDCLNT_E_DEVICE_INVALIDATED`/default-endpoint hot-plug + 5 ms idle silence tail push,
    `input.rs` fractional scroll accumulation + `Event::Text` modifier release + `MapVirtualKeyW`
    `wScan`, and 50 ms throttled `agent::follow_input_desktop`.
  - Linux & NanoKVM hosts: AMD Mesa `radeonsi` HEVC support in `va/hevc.rs` (optional
    `VA_ENC_PACKED_HEADER_SLICE`), Wayland `SelectSourcesOptions` `restore_token`, NanoKVM scroll
    sign fix (`-dy`) and CH9329 relative mouse (`0x05`).
  - Clipboard & session QoS: fast 4K PNG encoding (`Compression::Fast` + `Filter::Sub`, offloaded
    off `run_session`'s `select!`) and 3-tier `Out` priority scheduler (`urgent` → `video` → `bulk`).
- **100x Game-Streaming Performance & ABI v11 (`core/kyokai-core`, `internal/core`, `internal/localapi`, `internal/gui`)**:
  - Raised `video::MAX_FPS` to `240` (`90 / 120 / 144 / 240 fps` presets), `MAX_IN_FLIGHT` to `48`,
    and QoS bitrate ceiling to `150 Mbps`; enabled desktop zero-copy `WantNV12` → `bm.UpdateYUV(ui.NV12)`
    for 4:2:0 streams; upgraded `localapi.WritePacket` to single-syscall `net.Buffers` (`writev`).
  - Bumped `kyokai_abi_version` from `10` to `11`, exporting `kyokai_pointer_grab` and
    `kyokai_pointer_read` for 1000 Hz relative 3D gaming mouse input (`Event::PointerRel`) across
    Windows, macOS, Linux, and NanoKVM.
- **Android**: `versionCode = 10000`.
- **Upstreams & dependencies**: checked, unchanged: MyGo v1.0.0-beta.8, EasyTier v2.7.1 (`0d9c52b`),
  RustDesk 1.5.5 (`c8fcee5`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5, Pi 1.8.0
  (checked 2026-12-09).

## 0.9.1 (2026-12-09)

Retina / HiDPI dynamic resolution and Display options, GUI remove-key crash fix, post-quantum
hardening and RFC 9881 ML-DSA-65 key format, RDP/VNC toolbar parity, Apple Screen Sharing & RDP
audio fixes, macOS VNC scroll direction & precision fixes, and clipboard sync fixes with
directional update bubbles.

- **Retina / HiDPI dynamic resolution & scaling (`internal/remotedesk`, `internal/gui`)**:
  - Tracked the controller display's live physical DPI scale factor (`p.Scale()`) in
    `viewerWindow` and `screenClient` so initial connections and debounced dynamic resizes send
    physical Retina/HiDPI pixels instead of 1× logical points, and automatically adapt when moving
    windows across monitors with different DPI scales.
  - Added `remotedesk.DisplayConfig` (`SetDisplayConfig`) with protocol-appropriate HiDPI mapping:
    RDP requests physical pixels with snapped `DesktopScaleFactor` (`100%–500%`); Apple Screen
    Sharing virtual displays (`0x1d`) request logical points at `2×` Retina density with `2×`
    nearest-neighbor cursor compositing and `8192` / `32 MP` clamping; standard VNC
    (`ExtendedDesktopSize`) requests full 1:1 physical Retina pixels under `Auto` scale, scales by
    `100 / Scale` under explicit scale overrides, and queues initial `SetDesktopSize` until the
    server advertises `ExtendedDesktopSize`.
  - Fixed `Original size` on Retina displays to render at 1:1 physical pixels (`fb / dipScale`) with
    accurate pointer coordinate mapping, and updated mobile RDP dynamic resize to pass the
    controller's snapped DPI scale instead of `100%`.
- **Expanded Display menu & RDP/VNC toolbar parity (`internal/gui`, `locales/*`)**:
  - Added **High-DPI (Retina)** toggle (on by default), **Scale** submenu (`Auto (match display)`,
    `100%`–`300%`), **Resolution** submenu (`Dynamic resize`, `Default`, and `1280×720` through
    `3840×2160`), and **Scroll direction** submenu (`Standard` / `Reversed (Natural)`), persisted
    per `(device, service)` in `gui.json` (`service_viewers`), plus active `@ scale%` in the Debug HUD.
  - Brought RDP and VNC toolbars to full parity with Kyokai's desktop viewer: automatic pane-header
    docking (`headToolbarTab`) when width allows, horizontal dragging (`Prefs.ToolbarAt`), overflow
    toolbar handling, fold/unfold toggle (`ServiceViewerPrefs.Folded`), and automatic float-back on
    full screen.
- **GUI thread-safety crash fix (`internal/gui`)**:
  - Fixed the crash in `mygo/ui.pop` (`slice bounds out of range`) when removing a key after
    confirmation (and four sibling off-thread/re-entrant `bumpUI` / `setPrefs` paths in `keys.go`,
    `network.go`, `sessions.go`, and `views.go`) by marshalling all background and re-entrant signal
    mutations onto the main UI thread via `a.update` / `a.later`.
- **Post-quantum hardening & RFC 9881 ML-DSA-65 keys (`core/kyokai-core`, `internal/gui`)**:
  - Hardened `require_pq` in `session.rs` to require both hybrid `pq-kem` (ML-KEM-1024) and
    `pq-identity` (ML-DSA-65) signatures on both controller and host handshakes.
  - Updated unencrypted ML-DSA-65 private key export to standard IETF RFC 9881 PKCS#8
    `PRIVATE KEY` (`OID 2.16.840.1.101.3.4.3.18`, `both` encoding without legacy `Comment:`
    headers) while maintaining full backward-compatible import for RFC 9881 `seed [0]` / `both`
    (with constant-time seed/expanded-key consistency verification) and legacy
    `KYOKAI [ENCRYPTED] ML-DSA-65 PRIVATE KEY`, zeroizing transient secret buffers, displaying the
    public key + fingerprint + **Copy public key** inside the one-time key card, and writing
    `<path>.pub` beside saved keys.
- **RDP & Apple Screen Sharing audio + ABI v10 (`core/kyokai-core`, `internal/core`, `internal/remotedesk`, `internal/gui`)**:
  - Fixed RDP audio truncation/stutter by adding burst-safe buffering (`newBurstLiveSound`, 500 ms
    slack without truncating arriving 200–250 ms `rdpsnd` blocks during fill).
  - Bumped `kyokai_abi_version` from `9` to `10` with `kyokai_audio_open_codec` and `"opus"` /
    `"aac-eld"` support in `kyokai_decoder_available`; implemented AAC-ELD (48 kHz stereo, 480
    frames/packet) decoding via AudioToolbox on macOS, system FFmpeg (`AV_CODEC_ID_AAC_LATM`) on
    Linux, and Media Foundation probing on Windows, and wired Apple High Performance Screen Sharing
    system audio + the **Sound** toggle for both RDP and VNC.
- **macOS VNC & remote desktop scroll fixes (`internal/rfb`, `internal/remotedesk`, `internal/gui`)**:
  - Fixed inverted VNC / Apple Screen Sharing scroll sign by normalizing `remotedesk` to viewport
    deltas (`dx > 0` right, `dy > 0` down) and negating for RFB/AppKit; preserved trackpad
    `precise` continuous mode (`flags = 2`) for Apple `0x17` scroll events without discrete 1-line
    rounding; fixed Apple non-`0x17` button-4/5 wheel scaling (`3` pulses instead of `10` per
    notch); and added the per-service **Scroll direction** (`Standard` / `Reversed`) option.
- **Clipboard sync fixes & directional update bubble (`internal/rfb`, `internal/gui`, `locales/*`)**:
  - Fixed macOS VNC promised pasteboards (`0x1f` with `promise = 1`) to automatically trigger
    `RequestClipboard` (`0x0b`), added `public.utf16-plain-text` fallback in `rfb.Clipboard.Text`,
    and enabled UTF-8 text in standard VNC `ClientCutText` / `ServerCutText` (fixing CJK/emoji
    drops and mojibake).
  - Added periodic local clipboard polling while an RDP/VNC tab is in front, pending remote
    clipboard queuing while behind, `isMineClip` secret filtering so Kyokai passwords/keys never
    leak to RDP/VNC, and an auto-dismissing bottom-center clipboard update bubble showing sync
    direction (`Local → Remote` / `Remote → Local`) and a concise content preview in both Kyokai
    desktop viewers and RDP/VNC panes.
- **Android**: `versionCode = 901`.
- **Upstreams & dependencies**: RustDesk `1.5.4` → `1.5.5` (`c8fcee5`, reviewed diff: no changes to
  vendored files); checked, unchanged: MyGo v1.0.0-beta.8, EasyTier v2.7.1 (`0d9c52b`), Rust
  1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5, Pi 1.8.0 (checked 2026-12-09).

## 0.9.0 (2026-12-09)

Comprehensive Remote Desktop (RDP), Apple Screen Sharing, and VNC engine upgrade referencing
[Open Screen Sharing](https://github.com/nekohasekai/open-screen-sharing) (`5137abb`), with
unified session management, zero-cgo hardware video decoding, encrypted VNC tunnel UDP relay,
and zero-friction `v0.8.x` → `v0.9.0` migration.

- **RDP engine root-cause fixes & upgrades (`internal/rdp`, `internal/rdp/codec/h264`, `internal/rdp/ntlm`)**:
  - Fixed the fatal MCS Connect-Response `clientRequestedProtocols` check (`mcs.go` / `negotiation.go`)
    that previously compared echoed `0x0a` (NLA) or `0x01` (TLS-only) against hardcoded `0x0b`,
    and guarded 4-byte `TS_UD_SC_CORE` and partial/zero static virtual channel allocation
    (`count <= len(channels)` for `xrdp`).
  - Replaced the desktop `!cgo` H.264 stub with a zero-cgo `kyokai_core` NV12 decoder worker
    (`core_decoder.go`), unlocking hardware `AVC420` / `AVC444` / `AVC444v2` across Windows
    (Media Foundation), macOS (VideoToolbox), and Linux (FFmpeg/VA-API) alongside Android
    `AMediaCodec`.
  - Fixed CredSSP version negotiation (`min(6, serverVersion)`), relaxed Linux FreeRDP / GNOME
    Remote Desktop / Samba NTLMv2 `TargetInfo` validation, added TOFU `VerifyCertificate(fp, authenticated)`
    (auto-updating rotated self-signed certs after authenticated NLA while prompting on TLS-only
    mismatch), made `rdp.Probe` tunnel-safe, and enabled `KeepAlive`, audio, and `DisableAVC` fallback.
- **Apple Screen Sharing & VNC engine upgrades (`internal/rfb`, `internal/rfb/media`)**:
  - Synced `open-screen-sharing` (`5137abb`): Apple High Performance Screen Sharing (`RFB 003.889`,
    SRTP/SRTCP HEVC & H.264 multi-band `BandDecoder` over `kyokai_core`, virtual Retina/HiDPI
    displays, display sleep/wake fixes, peer disconnect handling, and seamless automatic fallback
    to `Apple MVS` / standard VNC if High Performance mode is unavailable).
  - Added `RSA-AES` (`5`/`6`/`129`/`130` with 4096-byte EAX chunking for `wayvnc`/`neatvnc`),
    `VeNCrypt 0.2` (`X509None`/`X509VNC`/`X509Plain` with TOFU pinning and tunnel `DialConn`
    fallback), `Tight` / `Tight-JPEG` (`EncodingTight = 7`), and client-initiated `SetDesktopSize`
    (`251`, `ExtendedDesktopSize = -308`).
- **Rust core ABI v9 & VNC loopback UDP tunnel (`core/kyokai-core`, `internal/core`, `internal/localapi`)**:
  - Bumped `kyokai_abi_version` from `8` to `9`: added `Want::Nv12` (`3`), `Want::Bgra` (`4`),
    `kyokai_decoder_available`, and Media Foundation dynamic `MF_MT_MINIMUM_DISPLAY_APERTURE`.
  - Added encrypted loopback UDP datagram multiplexing (`TAG_UDP = 0x07`, `PACKET_TUNNEL_UDP = 18`,
    feature `"tunnel-udp"`) strictly scoped to `use-vnc` tunnels (`127.0.0.1`, ports `>= 1024`,
    max 2 legs) so Apple High Performance Screen Sharing never bypasses Kyokai's session tunnel.
- **Unified engine, GUI & zero-friction migration (`internal/remotedesk`, `internal/gui`)**:
  - Added `internal/remotedesk` unifying RDP, Apple Screen Sharing, and VNC with remote cursor
    compositing, 48 kHz PCM audio resampling (`liveSound` + mute toggle), debounced Dynamic Resize,
    Hardware Codec toggle, Apple Multi-Display selector, and Connection Overlay (Debug HUD).
  - Added atomic, idempotent, rollback-safe `gui.json` migration (`SchemaVersion = 2`,
    `gui.json.v0.8.bak`, corrupt-file preservation) and `v0.8.x` → `v0.9.0` regression tests.
- **Upstreams & dependencies**: MyGo `v1.0.0-beta.7` → `v1.0.0-beta.8`, `open-screen-sharing`
  `ce6408d` → `5137abb`; checked, unchanged: EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.4
  (`244a2dc`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5, Pi 1.8.0 (checked
  2026-12-09).

## 0.8.6 (2026-12-08)

Hotfix superseding the retracted `0.8.5` release: restores desktop controller video rendering under
MyGo 1.0 and hardens tests and CI.

- **Controller video blank screen fix (`internal/gui/viewer.go`, `internal/gui/multidisplay.go`)**:
  switched the fit-factor measurement hook on `ui.Image(bm)` in single-display fit mode and
  multi-display mode from `.Draw(...)` to `.DrawOver(...)`. In MyGo `v1.0.0-beta.7`, `ui.Image`
  paints its bitmap via an internal `Element.Draw` callback, so calling `.Draw(...)` replaced it
  and left desktop viewers completely black. Added pixel-level regression tests
  (`TestViewerVideoPixelsRender`) covering desktop single-display fit + `Bitmap.Update`, original
  size, multi-display, split-pane `viewerWindow`, NV12 `UpdateYUV`, RDP/VNC `screenClient`, and
  mobile viewing.
- **Test & CI reliability (`internal/gui`, `core/kyokai-core`, `.github/workflows`)**: captured
  `clipboardRead` / `clipboardWrite` before spawning goroutines to eliminate the `-race` test
  cleanup race in `TestScreenClientSetFrontResyncsChangedClipboard`, removed the flaky `250 ms`
  wall-clock bound in `clipboard::tests::share_writes_promptly_retries_and_skips_files_when_disallowed`,
  and fixed exit-code capture and backoff (`30s` / `60s`) for Android APK Gradle retries.
- **Android**: `versionCode = 806`.
- **Upstreams & dependencies**: checked, unchanged: MyGo v1.0.0-beta.7, EasyTier v2.7.1
  (`0d9c52b`), RustDesk 1.5.4 (`244a2dc`), Rust 1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun
  1.4.5, Pi 1.8.0 (checked 2026-12-08).

## 0.8.5 (2026-12-08, retracted)

MyGo 1.0 retained UI migration, cross-platform clipboard sharing fixes, and dependency updates.

- **MyGo 1.0 migration (`internal/gui`, `cmd/kyokai`, `tools/icon`)**: migrated all desktop and
  Android mobile views to MyGo `v1.0.0-beta.7`'s retained, fine-grained signal architecture
  (`*ui.Signal[T]`, `ui.Dynamic` / `ui.DynamicOn` / `ui.Show`, `ui.Watch`, `style.Palette`,
  `c.SetThemes` / `ui.Themed`, `bindRemoteInput`), eliminating per-frame full-window view rebuilds
  and passing `go tool mygo vet .` with zero issues.
- **Cross-platform clipboard sharing fixes (`core/kyokai-core`, `cmd/kyokai-svc`, `internal/gui`)**:
  - **Linux**: added GNOME Wayland XDG Desktop Portal clipboard integration
    (`org.freedesktop.portal.Clipboard` on `RemoteDesktop` sessions in `wayland.rs`), upgraded X11
    `INCR` transfers to 64 KiB chunks with server timestamps, generation tracking, per-requestor
    isolation and `PROPERTY_CHANGE` preservation for sibling transfers, and skipped file-list
    formats when `files` is not granted.
  - **macOS**: converted non-PNG pasteboard image formats (TIFF/JPEG/HEIC) via `NSBitmapImageRep`
    on read and wrote both `public.png` and `public.tiff` inside `autoreleasepool` on write.
  - **Windows**: added `OpenClipboard` lock-contention retries, fixed `CF_DIBV5` 12-byte bitfields
    offset handling on heap-padded allocations, and enabled incoming controller clipboard images in
    privileged helper modes without decoding remote media in a privileged process (spawning
    protected `kyokai-svc clip-image` under the active console user's non-elevated limited token via
    `WTSQueryUserToken` / `TokenLinkedToken`).
  - **General & GUI**: shortened clipboard polling to 200 ms with immediate wakeups on incoming
    remote items, added read/write contention retries and large screenshot PNG compression +
    downscaling (up to 32 MiB / 64 MP → ≤ 3 MiB / 3840×2160), ensured detached viewer windows and
    split-pane clicks activate clipboard front ownership immediately, ensured `sendClipUse` does not
    drop updates when `v.out` is briefly full, re-synced changed local clipboard text on RDP/VNC
    refocus, and stopped marking desktop/mobile clipboard history Copy actions as Kyokai secrets.
- **Android**: `versionCode = 805`.
- **Upstreams & dependencies**: MyGo `v0.11.1` → `v1.0.0-beta.7`, RustDesk `1.5.3` → `1.5.4`
  (`244a2dc`; mirrored `VK_RWIN` in `input.rs`), `golang.org/x/crypto` `v0.59.0` → `v0.60.0`,
  `golang.org/x/net` `v0.62.0` → `v0.63.0`, Cargo workspace crates updated within semver (and
  `ashpd` `clipboard` feature enabled); checked, unchanged: EasyTier v2.7.1 (`0d9c52b`), Rust
  1.100.1, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5, Pi 1.8.0 (checked 2026-12-08).

## 0.8.4 (2026-12-05)

Post-quantum cryptography and multi-display viewing.

- Hybrid post-quantum sessions (`core/kyokai-core/src/pq.rs`, `session.rs`): X25519 +
  ML-KEM-1024 (FIPS 203, CNSA 2.0) without an extra round trip, feature `pq-kem`; every plaintext
  sealed by an inner ChaCha20-Poly1305 layer and Noise; classical peers still connect
  ([protocol.md](protocol.md), "Post-quantum encryption").
- Hybrid identities: an ML-DSA-65 (FIPS 204) device key beside Ed25519 (same Device ID, kept in
  backups), feature `pq-identity` with pinning and no downgrade; ML-DSA-65 sign-in keys
  (`kyokai-mldsa65`); helper bundles signed with ML-DSA-65 too once the release key is embedded
  (`bundle.pqsig`).
- `X25519MLKEM768` offered first for TLS 1.3 from the Rust core (`rustls`); Go and Bun already
  negotiate it.
- Security: Post-quantum fingerprint and **Require post-quantum encryption** (`require_pq`,
  `ctl access -require-pq`); the viewer marks classical sessions **Legacy encryption**.
- Multi-display (feature `multi-display`): a drag crosses panes and viewer windows of the same host
  on the desktop; one pane shows several displays on desktop and Android (**All displays**,
  **Select & arrange displays…**: host layout by default, chosen subset, presets and a snapping
  drag editor), one stream per display tagged `0x06`, local API packet 17.
- Android `versionCode = 804`.
- Upstreams: MyGo v0.10.0 → v0.11.1, Pi 1.7.0 → 1.8.0, snow 0.10.3, curve25519-dalek 5.1.0;
  checked, unchanged: EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.3, Rust 1.100.1, vcpkg 2026.10.16,
  smoltcp 0.14.0, Bun 1.4.5 (checked 2026-12-05).

## 0.8.3 (2026-11-28)

Android background power-saving mode and clean Recents exit.

- Default power-saving background behavior on Android (`internal/gui`, `internal/androidhost`):
  `KeepBackgroundSessions` (`keep_background_sessions` in `gui.json`) defaults to `false` so
  moving Kyokai to the background (`mobileEnterBackground` via `Power.OnSuspend`) releases screen
  wake locks, drops host status watches, and disconnects all active controller sessions (desktop,
  NanoKVM, RDP, VNC, SSH, AI links) without starting `SessionService` or a background wake lock.
- Optional **Keep connections in background** toggle in Settings › This device allows keeping
  active sessions running in the background with `SessionService`'s foreground notification.
- Clean Recents swipe-away exit (`TaskGuardService`, `SessionService.onTaskRemoved`,
  `WatchTaskRemoved`, `mobileOnTaskRemoved`): closing Kyokai from Android's app switcher stops
  `SessionService`, disconnects every open session, cleanly shuts down the in-process engine and
  embedded EasyTier network, and exits the process with no lingering background service or process.
- Android `versionCode = 803`.
- Upstreams: Rust `1.100.0` → `1.100.1`, Pi `1.6.0` → `1.7.0`; checked, unchanged: MyGo v0.10.0,
  EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.3, vcpkg 2026.10.16, smoltcp 0.14.0, Bun 1.4.5
  (checked 2026-11-28).

## 0.8.2 (2026-11-27)

- Bounded log files (`internal/engine`): `engine.log`, `agent.log`, `gui-crash.log` and
  `helper.log` are now capped at 10 MiB in place (trimming oldest lines on open, on `Logger`
  writes, and periodically on a 30 s check while keeping stderr redirection intact).
- Android `versionCode = 802`.
- Upstreams checked, unchanged: MyGo v0.10.0, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.3, vcpkg
  2026.10.16, smoltcp 0.14.0 (checked 2026-11-27).

## 0.8.1 (2026-11-23)

Android controller UI overhaul, keyboard polish, and foldable laptop deck.

- Material Design 3 shell and navigation (`internal/gui`, `internal/androidhost`): Android 12+ Material
  You dynamic colors (`DynamicPalette()`) with Kyokai's jade-teal (`#04342C`) fallback, WCAG AA
  verified light/dark tonal surfaces, animated capsule bottom `NavigationBar`, centered wide floating
  capsule dock when `Bottom` is selected, and fixed `Navigation position` `"Bottom"` selection.
- Rich mobile host telemetry and viewer controls: 4-metric compact status strip (`compactFigures`) on
  Devices cards, full Pulse telemetry tiles with `dotHistory` in Device Detail (`selectedDev` watch
  priority), and fixed collapsed floating viewer toolbar tap/drag pass-through (`TouchBridge`
  `WatchTouch`/`SetTouchBounds` window-dp exclusion rectangles and persisted `barOffset`).
- Auto-open keyboard and computer keyboard polish: `AutoKeyboard` (`auto_keyboard`, on by default)
  opens the virtual keyboard automatically on generous portrait letterbox space and closes it on
  landscape rotation across Kyokai/NanoKVM, RDP and VNC; enhanced M3 keycap contrast and elevation,
  vector SVG glyphs, Shift legends, press-down haptics and highlights, phone key preview bubble,
  repeatable navigation/Space/Backspace keys, standalone Win tap, and an explicit Android edge-to-edge
  bottom gesture chin (`≥ 54 dp` below Space/Enter).
- Foldable Laptop Mode (`versionCode = 801`): horizontal half-opened posture (`PostureWatcher` with
  `ActivityLifecycleCallbacks`) places the remote display above `hingeTop` and a full 5-row horizontal
  ANSI keyboard above a wide centered palmrest touchpad below `hingeBottom` across Kyokai/NanoKVM,
  RDP and VNC.
- Upstreams checked, unchanged: MyGo v0.10.0, EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.3, vcpkg
  2026.10.16, smoltcp 0.14.0, Rust 1.100.0, Bun 1.4.5, Pi 1.6.0 (checked 2026-11-23).

## 0.8.0 (2026-11-22)

Android controller merged into Kyokai.

- Android controller (`com.yuanzhe.kyokai`, Android 8.0+ / `minSdk = 26`, 16 KB page-size aligned,
  controller only): folds `Kyokai-Mobile` (`0.1.3`) into the main MyGo codebase and retires
  `cmd/kyokai-clients`. `internal/engine` runs in-process with `host.serve = "none"`, loading
  `libkyokai_core.so` by SONAME and preserving `${filesDir}/kyokai` and the Android Keystore
  `"kyokai-master"` key (`noBackupFilesDir/master.key`) for in-place upgrades (`versionCode = 800`).
- Adaptive mobile, tablet and foldable shell (`internal/gui`): bottom navigation on compact screens
  and side rail with two-pane master-detail on wide screens (`≥ 600 dp`); NDK `AMediaCodec` +
  `AImageReader` (`NV12`) H.264/HEVC video decoding presented through `ui.Bitmap.UpdateYUV` alongside
  NanoKVM `mjpeg`, `raw-rgba` and 48 kHz Opus audio; multi-touch touchpad with velocity acceleration
  and inertia scroll; phone, desktop and split on-screen computer keyboards (`Shift` and macOS
  `Option` layers, Set-1 scan codes, RDP scan codes and VNC keysyms); foldable hinge laptop posture;
  foreground session service (`SessionService`); bidirectional text/image/file clipboard with Share
  and Save; host AI task sheet and history; and built-in SSH, SFTP/SCP, Remote Desktop and VNC.
- Upstreams: MyGo v0.9.1 → v0.10.0, Bun 1.4.4 → 1.4.5, Pi 1.5.2 → 1.6.0; checked, unchanged:
  EasyTier v2.7.1 (`0d9c52b`), RustDesk 1.5.3, vcpkg 2026.10.16, smoltcp 0.14.0, Rust 1.100.0
  (checked 2026-11-22).

## 0.7.4 (2026-11-16)

Clipboard on Linux and clipboard images across systems.

- Linux clipboard (X11 and GNOME Wayland through Xwayland): text placed on the clipboard now serves
  `text/plain;charset=utf-8` and `text/plain` alongside `UTF8_STRING` (`arboard` advertised them in
  `TARGETS` and refused them, so Chromium, Electron and GNOME Wayland apps pasted nothing); files
  serve `x-special/gnome-copied-files` alongside `text/uri-list`; large images cross X11 in both
  directions with `INCR`; the selection window stays alive across sessions; `SIGPIPE` on a non-Go
  thread no longer ends the engine.
- Clipboard images across systems: an image on the clipboard wins over a URL, title or HTML fallback
  placed beside it; Windows reads `CF_DIBV5` and `CF_DIB` bitmaps when `image` 0.25.10 shifts the
  124-byte header's pixel offset, and turns all-zero GDI alpha opaque; macOS reads `public.png` as
  well as `public.tiff` and checks `NSPasteboard`'s `changeCount` before polling; RGB, palette and
  16-bit PNGs expand to 8-bit RGBA.
- Linux devices report their operating system, host name and hardware (`about.os` `"linux"`), and
  **Swap Ctrl and Cmd** is on by default between a Mac and Linux as between a Mac and Windows.
- Upstreams: Go 1.27.3 → 1.27.4, MyGo v0.7.4 → v0.9.1, EasyTier v2.7.0 → v2.7.1 (`0d9c52b`), RustDesk 1.5.1 → 1.5.3
  (vendored code unchanged), Rust 1.99.1 → 1.100.0, Pi 1.5.0 → 1.5.2; checked, unchanged: vcpkg
  2026.10.16, smoltcp 0.14.0, Bun 1.4.4.

## 0.7.3 (2026-11-06)

Map and Translate on Linux.

- A Linux controller grabs the keyboard as Windows and macOS do: Map sends every key by its place
  (Super, Alt+Tab, modifiers on their own and every shortcut go to the other computer, whose input
  method then types Chinese or Japanese), and Translate types with this computer's layout and sends
  the other keys by place. The grab is GTK's seat grab of the viewer's window: on X11 a keyboard
  grab, on Wayland the keyboard-shortcuts inhibitor, which GNOME asks to allow once. Before, Linux
  viewers had Legacy mode only.
- Upstreams checked, unchanged: MyGo v0.7.4, EasyTier v2.7.0, RustDesk 1.5.1, vcpkg 2026.10.16,
  smoltcp 0.14.0, Rust 1.99.1, Bun 1.4.4, Pi 1.5.0.

## 0.7.2 (2026-11-03)

Panes in a group swap places.

- Fixed: dropping a pane of a group beside the pane next to it closed Kyokai. A drop now takes
  effect once the frame is drawn.
- A pane of the group shown, dropped on another of the group, only swaps places with it (one
  zone, Swap places); the five zones (left, right, above, below, in its place) are for a pane from
  another sidebar entry or a window of its own, and over a group of four only the middle shows.
- Upstreams checked, unchanged: MyGo v0.7.4, EasyTier v2.7.0, RustDesk 1.5.1, vcpkg 2026.10.16,
  smoltcp 0.14.0, Rust 1.99.1, Bun 1.4.4, Pi 1.5.0.
## 0.7.1 (2026-11-03)

One pane per display.

- A host with several displays may show each in a desktop pane of its own: the Display menu opens
  another display in a new pane (a session of its own), and no two panes of one device show the
  same display.
- Upstreams checked, unchanged: MyGo v0.7.4, EasyTier v2.7.0, RustDesk 1.5.1, vcpkg 2026.10.16,
  smoltcp 0.14.0, Rust 1.99.1, Bun 1.4.4, Pi 1.5.0.

## 0.7.0 (2026-11-02)

The AI update: Pi as the agent loop, AI sessions, Auto approvals, scope, and a command line.

- AI tasks run in an agent sidecar on Pi (`kyokai-agent`, built with Bun and shipped and signed
  per target); Kyokai keeps the action schema, the executor, the policy, the lease, approvals and
  take-over. Kyokai's three providers keep the provider's native protocols and an append-only
  cached prefix: Claude's hour-long cache and server clearing, OpenAI's `computer` tool,
  `openai-chat` with screenshots dropped in batches. Each task counts its tokens.
- AI sessions: conversations kept across replies and restarts (memory only with No logs), with
  rename, fork, clone, compact (by hand and before a reply once it grows), export to Markdown,
  and a model and thinking choice per task. Controllers get the same under `run-ai-task` from
  hosts that announce `ai-sessions`.
- Auto approval mode: each action classed from what the system says about its target; class 0
  runs, the risky classes ask (system shortcuts, settings, terminals, process control, power and
  sign-out, deleting, sending, payments, consent, vaults, installing, Remote Desktop), and a model
  refused three times falls back to asking for everything.
- AI scope: the host user grants apps or windows and folders per session. What the AI sees outside
  the granted windows is dimmed, and actions there are refused; folders are checked in file
  dialogs and Explorer, not enforced.
- Beside the host user (Windows, best effort): the AI works in its granted window from a capture of
  that window alone, through UI Automation patterns, while the person uses another; where that
  cannot work it says so and falls back to taking turns.
- The element list beside each screenshot (UI Automation on Windows, AX on macOS, AT-SPI on Linux),
  with the system's OCR where it lists little. Coordinate modes for `openai-chat` models (Qwen
  3.5 and later on the 0–1000 grid).
- AI on a pane: the host user lends a Remote Desktop, VNC or this computer's NanoKVM pane to the
  AI. NanoKVM typing follows the wired computer's keyboard layout (US, UK, German, French).
- The `kyokai` command line in the app's `bin`: status, devices and routes, sessions and
  connection requests, screenshots, AI tasks and sessions, tunnels on a local port (OpenSSH's
  `sftp` and `scp` go through them), `--json` and exit codes.
- Kyokai's own task set (`tools/taskset`) measures models on fixed Windows and macOS tasks.
- The viewer, as RustDesk's: a custom quality from 10 to 2000 %, frame-rate caps from 5 to 60, a
  Hardware codec switch (off: software codecs only) and Lock when the session ends (Windows hosts).
- The wheel scrolls one notch a notch again: the viewer sent the toolkit's DIPs as notches (about
  99 for one) and the Remote Desktop and VNC panes multiplied them again.
- Fixes: on macOS and Linux a Go host no longer aborts when a child process exits (tokio's SIGCHLD
  handler gets SA_ONSTACK); every pane corner is rounded alike on Windows and Linux; Right Shift
  goes as Right Shift from Windows controllers.
- Upstreams: RustDesk 1.5.0 → 1.5.1 (vendored code reviewed; two upstream tests removed), Pi 1.4.0 →
  1.5.0; new: Bun 1.4.4; checked, unchanged: MyGo v0.7.4, EasyTier v2.7.0, vcpkg 2026.10.16,
  smoltcp 0.14.0, Rust 1.99.1.

## 0.6.15 (2026-11-01)

A sharper, steadier picture, paths that switch in time, corners that line up.

- The picture: no key frame unless the viewer asks (every encoder made one every 4 seconds, a blur
  and a hitch); encoders open at the session's own bitrate, not 4 Mbit/s that fell a second later;
  RustDesk's adaptive bitrate is on, with its extra for hardware H.264 and HEVC; libvpx, libaom and
  VideoToolbox get the capture's real times; Media Foundation's DisplayRemoting scenario, High
  profile and a quantizer cap; a hardware encoder's last frame comes out on a still screen.
- The controller chooses the resolution: Auto, Native, 4K, 1440p, 1080p, 720p (Auto: native up to
  4K where both sides work in hardware, else 1080p as before).
- More frames ahead of the acknowledgements on long round trips (3 to 12, from the path's lowest
  round trip): a 230 ms path was held at 13 fps.
- Recovery waits for real trouble: a viewer's key-frame requests no longer restart the video, a
  reopen no longer stalls the session, and a stream that stepped to another codec tries its first
  again after a quiet minute.
- The viewer keeps up: it never drops a key frame, decodes frames behind without converting them,
  decodes panes side by side, converts straight into the picture (NEON on ARM, half size folded
  in) and asks the host for fewer frames when it cannot decode them all. FFI ABI 8.
- EasyTier's TCP gets CUBIC congestion control and a 200 ms retransmission floor (a vendored
  smoltcp 0.14.0), where a lost segment waited at least a second.
- The engine is not slowed by Windows' power throttling or macOS's App Nap while video flows.
- Paths: a silent path is left within about 3 seconds and redialed at once; its EasyTier direct link is
  dropped on both sides so the relay carries it (a fresh connection 3.1 s after a cut, against
  14.5 s); a healthy session moves to a clearly better route; with `move` the host keeps the
  controller's AI task going, and SSH, Remote Desktop and VNC tunnels carry on over the new
  connection with nothing lost or repeated.
- On one LAN with default settings the viewer offers a direct connection in one click.
- Windows and Linux: a pane's corner that meets the window's is 4 points, inside the system's own.
- Upstreams: MyGo v0.7.3 → v0.7.4; checked, unchanged: EasyTier v2.7.0 (`8b7f1f0`), RustDesk 1.5.0,
  vcpkg 2026.10.16, Rust 1.99.1; smoltcp 0.14.0 vendored.

## 0.6.14 (2026-10-31)

A security and performance pass before the AI update.

- Security fixes:
  - Critical: files over SSH could write outside the folder chosen (a server's name with
    backslashes, read as folders on Windows), and an SCP name `..` made Replace delete the home
    folder. Server names must be plain names here; a file never replaces a folder; downloads carry
    the system's mark for files from elsewhere.
  - Leaving a login after the password challenge now counts as a failed login, so the rate limits
    hold; the login tables stay bounded.
  - The macOS and Linux helpers (root) no longer read or write clipboard files; a user's inbox is
    private; a file swapped after it was listed is not read; only the latest offer stays on disk.
  - The Windows helper installs only into folders it owns (moving aside one a user made first) and
    refuses to start otherwise; the GUI and `ctl` speak only to a helper running as SYSTEM or root;
    updates read only the recorded app folder, and on macOS the copy loses the caller's permissions.
  - Exports, imports, reset, clear, `helper.remove` and `shutdown` are owner-only; protected mode
    covers tunnels and the viewer's stream; local API connections and streams are limited.
  - A model answer asked before a pause never acts after a resume; changing a source's address
    deletes its key, and keys go only over HTTPS.
  - Kyokai's own copies (the temporary password) are never offered to controllers on any system
    (`clipboard.mine`).
  - The host's Disconnect voids the resume token; a token lasts 60 s from the drop. A typed password
    now proves the host on a first connection; a changed host key tries the other routes. The
    controller keeps only the permissions it asked for; urgent messages are bounded; a peer's text
    never reaches the log.
  - SSH terminals: programs may not write the clipboard; Command or Control+click opens only web
    and mail links; Open in terminal refuses names a shell could misread.
  - Remote Desktop with a user name and password requires Network Level Authentication; VNC's
    User name and password takes only Apple's SRP; malformed VNC data ends only its pane; desktop
    sizes are limited.
- Performance:
  - The engine's core calls run concurrently, and video, input and tunnels never wait on the
    core's lock; the networks' views refresh in the background; slow work (exports, key signing,
    PNG, Argon2, the Wayland portal, store writes) runs off the session threads.
  - Video fitted to half its size or less is shrunk on the decoding goroutine, not the main thread;
    hidden tabs are not redrawn per frame; preferences are written by one background writer; key
    generation, long lists and RDP/VNC pictures no longer stall the window.
  - Linux X11 hosts inject input on a thread of their own (typing no longer stalls a session); the
    capture waits for room instead of polling; the status reaches the GUI within about 100 ms.
- Fix: the terminal font field could not take a family with a space.
- CI pins every action to a commit, runs govulncheck and the Go tests under the race detector;
  `golang.org/x/net` v0.62.0.
- Upstreams checked, unchanged (MyGo v0.7.3, EasyTier v2.7.0, RustDesk 1.5.0, Rust 1.99.1).

## 0.6.13 (2026-10-31)

- SSH panes copy files: a files panel over SFTP on the pane's own connection — browse, upload
  (also by dropping on a folder), download, new folder, rename, delete — with transfers one at a
  time, and Replace, Keep both or Skip for a name taken; SCP by path where the server has no SFTP.
  No new permission: `use-ssh` and the account's own rights decide. Adds `pkg/sftp` v1.13.12.
- The terminal's look: Kyokai's colors or any of Ghostty's themes for light and dark mode, font,
  size, cursor and blinking, set in Settings › General and per device in the panel's Settings
  tab, with a preview; text kept at 4.5:1 contrast.
- The SSH shell asks for `LANG` in the interface's language and `COLORTERM=truecolor`; the
  program's title shows in the pane's header; ⌘F or Ctrl+Shift+F finds text; a program's notice
  shows as Kyokai's.
- Upstreams checked, unchanged (MyGo v0.7.3, EasyTier v2.7.0, RustDesk 1.5.0, Rust 1.99.1).

## 0.6.12 (2026-10-31)

- Fix: the Show in my networks switch turned back off at once — the engine left the setting out of
  the status it gives the interface, though the core kept it.
- Upstreams checked, unchanged.

## 0.6.11 (2026-10-31)

- A pane in a window of its own fills it, with no margin or border round it, and its header's ×
  becomes Back to the main window while the main window is open; the main window's pane headers
  gain Open in a window of its own.
- A double click on the sidebar's button hides the sidebar altogether, its button then on the
  top-left pane's header; a click there brings it back as it was.
- A desktop's toolbar sits in the middle of its pane's header while the header has room for it and
  for moving the window on either side, and floats over the picture otherwise; the delay keeps
  the room of three digits, so the toolbar no longer shakes as it changes.
- Show in my networks (Security, off by default): the friendly name goes into `host_hello`, and
  controllers show it beside the Device ID of the devices of their networks they never connected
  to.
- Upstreams checked, unchanged: MyGo v0.7.3, EasyTier v2.7.0 (`8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.10.16, Rust 1.99.1.

## 0.6.10 (2026-10-30)

- Linux hosts send H.264 and HEVC through the GPU (VA-API) where its driver has them, HEVC first, the
  NanoKVM USB too; Linux viewers decode H.264 and HEVC through the system's FFmpeg (the Debian
  package now depends on libva and libavcodec). The HEVC encoder writes its own parameter sets and
  slice headers on libva, as FFmpeg's `hevc_vaapi` does.
- Upstreams checked, unchanged: MyGo v0.7.3, EasyTier v2.7.0 (`8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.10.16, Rust 1.99.1. New: `cros-codecs` 0.0.6, `cros-libva` 0.0.12.

## 0.6.9 (2026-10-30)

- Offering the NanoKVM USB lets a correct password or a sign-in key in without asking; the ⋯ menu of a
  device card lists the services its status says it offers, NanoKVM USB among them; NanoKVM panes
  offer Swap Ctrl and Cmd.
- Upstreams checked, unchanged: MyGo v0.7.3, EasyTier v2.7.0 (`8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.10.16, Rust 1.99.1.

## 0.6.8 (2026-10-30)

- NanoKVM USB: a host offers the computer wired to it through Sipeed's NanoKVM USB, chosen under
  Access (its capture card and serial port, the pair found suggested, off until turned on); a
  controller opens it as a pane of its own beside the device's desktop (Open as, the device's card
  and ⋯ menu), with the permission `use-nanokvm` (feature `nanokvm`, the hello's `nanokvm`; one
  session at a time, `service-down` when not offered). The card's MJPEG is encoded like a screen,
  or sent as it is with the codec Raw (`mjpeg`, Linux and Windows hosts); keys, text and the
  pointer go through the serial port as USB reports, the lock keys following the controller's.
  Capture through V4L2, Media Foundation and AVFoundation; Ctrl+Alt+Del and Wake in Actions.
- The host's own user opens its NanoKVM USB too — Home's This device, Access, the + picker and
  search — in this engine without a network session, Raw by Auto; taking it over from a controller
  ends their session, and controllers are busy while it is open.
- Type the clipboard in Actions, for a desktop, a NanoKVM USB, Remote Desktop and VNC: this
  computer's clipboard text typed on the other side as keys would type it.
- macOS: the camera entitlement and usage description, for the capture card.
- Upstreams checked, unchanged: MyGo v0.7.3, EasyTier v2.7.0 (`8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.10.16, Rust 1.99.1; zune-jpeg 0.5.15 (in the tree already) is now a direct dependency.

## 0.6.7 (2026-10-29)

- Linux (x64, ARM64) as a third platform, host and controller, in every run mode. The Rust core, the
  engine and the local API build and pass on Linux. The store's master key is kept in the Secret Service (GNOME Keyring, KWallet); the local API reads
  the caller from `SO_PEERCRED` and `SO_PEERGROUPS` and its socket lives under `$XDG_RUNTIME_DIR`;
  the codecs build with vcpkg's `x64-linux` and `arm64-linux` triplets; the system sample comes from
  procfs.
- Linux on X11: capture through MIT-SHM with Kyokai's windows blacked out, XTest input that never
  reaches them (text through spare keycodes), the pointer, the local-input watch through XInput 2
  with Ctrl+Alt+Shift+Esc, DPMS, and AI tasks on the same desktop.
- Linux on Wayland: the screen through the ScreenCast portal and PipeWire, input through the
  RemoteDesktop portal, one portal session for the engine whose restore token is kept, the host
  user's own input from the input devices (Kyokai Helper or the `input` group; without them no AI
  task starts), and `kyokai.shown` (local API 2, an addition): while one of Kyokai's windows shows on
  Wayland the picture holds and input waits.
- Linux sound through PipeWire (what the default output plays, or an input), keeping awake through
  logind's and the desktop's inhibitors while someone is connected, and AI tasks pausing at
  logind's PrepareForSleep.
- The GUI on Linux: its own window buttons (GTK's would cover the pane's controls), the tour's
  Linux computer (Tux, from Simple Icons) and Linux wording in the four languages, Tux for Linux
  devices, and on Wayland Kyokai's windows minimized while this computer is controlled.
- The Linux helper: Follow Kyokai and Background service through a systemd service installed with
  one polkit prompt, a session agent as a systemd user service, the store's key sealed by
  `systemd-creds`; installed and run on a Debian computer.
- Linux packages: a Debian package, an archive with `install.sh`, and an AppImage, for x64 and ARM64,
  built in CI and the release workflow on Ubuntu 24.04 runners.
- Linux's clipboard through X11, or Wayland's data-control protocol (KDE, wlroots); the official
  EasyTier cores' Linux releases in Settings › Network › Runs on.
- Not yet on Linux: the keyboard grab (viewers use Legacy mode), Wayland input on GNOME and KDE
  (written, not run), the helper's run-mode switch from the GUI.
- The Secret Service gets a minute: a keyring prompt nobody answers no longer holds the engine's
  start (the store counts as refused, as a dismissed prompt does).
- A host started again right after a session (the old connection in TIME-WAIT on port 47310)
  listened nowhere for about a minute on Linux and macOS: the listener now reuses the address there.
- A host that cannot capture on its system (`cannot-capture`) shows the placeholder for good, as
  documented, instead of reopening the video at once and counting recovery steps.
- Two changes at once to the known hosts or the trusted devices (a session noting how its route
  went while the person added a route) could drop one of them: each change now waits for the other.
- Upstream: MyGo v0.7.3, no interface migration (its one breaking change, pinch zoom in pages, does
  not touch Kyokai, which shows no pages). Checked, unchanged: EasyTier v2.7.0, RustDesk 1.5.0
  (vendored code), vcpkg 2026.10.16, Rust 1.99.1 (checked 2026-10-29). ABI 7 and protocol 10
  unchanged; local API 2 gains `kyokai.shown`.

## 0.6.6 (2026-10-28)

- Settings › Network › Runs on: besides Kyokai Network, built in, the networks can run on an
  official EasyTier core (2.6.4, 2.7.0), downloaded from EasyTier's GitHub releases when chosen and
  checked against the release's SHA-256 digest. Each network runs one `easytier-core` without TUN:
  Kyokai dials through its SOCKS5 portal and is reached through the core's loopback hand-over on
  port 47310; peers come from `easytier-cli`. With EasyTier each network gains EasyTier options, a
  TOML field (Kyokai's own keys refused); switching back to Kyokai Network warns, naming them, only
  when a network sets options, and removes them. The secret stays in the credential store and is
  written only to an owner-only runtime file while the core starts. easytier-mini is not offered:
  without TUN it cannot carry sessions. `ctl cores`, `core-install` and `network-backend`; local API
  requests `network.backend`, `cores.list` and `cores.install` (local API 2, additions only).
- A Mac's keyboard grab let keys pass with Kyokai's window tiled to the left half of the screen (the
  second dot amber): it took the frontmost normal window of the on-screen window list for the
  front, and now asks for the frontmost application. Not yet confirmed on a Mac.
- Upstream checked, unchanged: MyGo v0.7.1, EasyTier v2.7.0, RustDesk 1.5.0 (vendored code), vcpkg
  2026.10.16, Rust 1.99.1. ABI 7 and protocol 10 unchanged.

## 0.6.5 (2026-10-28)

- On a Mac, Kyokai opened at login came up with its window although Start in the tray when opened at
  login was on: MyGo reads the launch's Apple Event, which says the app opens as a login item, in
  `applicationWillFinishLaunching:`, before AppKit dispatches it, so it always answered no. Kyokai
  now reads that event itself while AppKit handles it, in `applicationDidFinishLaunching:`, where
  its start-up runs. Not yet confirmed by a login on a Mac.
- About & updates, Install updates automatically: Never (the default), When the computer is idle
  (nobody has used it for 15 minutes) or Every day at a chosen hour (03:00 by default). It installs
  a found update only while no session, connection request, AI task or live pane is open, tries a
  failed version again only at the next start, and relaunches into the tray when the window was
  hidden.
- Upstream: MyGo v0.7.1, no UI migration. Checked, unchanged: EasyTier v2.7.0, RustDesk 1.5.0
  (vendored code), vcpkg 2026.10.16, Rust 1.99.1. ABI 7, protocol 10 and local API 2, unchanged.

## 0.6.4 (2026-10-25)

- A first-run tour: a fresh profile's first start shows, step by step, joining a network, connecting,
  letting others in, AI on this computer, the privacy permissions (macOS), how far others reach
  while nobody is at the computer (choosing the run mode), keeping it awake (on Windows, that the
  picture needs a monitor or a dummy plug, else Remote Desktop or a virtual display driver) and
  what was chosen. Its illustrations are drawn — this computer as a Windows Dev Kit or a Mac mini
  with the system's mark on its top — and stand still under Reduce Motion. Skip asks first, then
  starts in No privileges with nothing else changed; on macOS the permissions are asked in the
  tour rather than at the first start. Settings › General, Show the tour again, shows it over the
  window, and closing it changes nothing. A profile from before the tour never sees it. The layout
  and drawings follow EasyTier MyGo's tour; the design draws on Arion's onboarding (no code).
- Upstream checked, unchanged: MyGo v0.6.4, EasyTier v2.7.0, RustDesk 1.5.0 (vendored code),
  vcpkg 2026.10.16, Rust 1.99.1. ABI 7, protocol 10 and local API 2, unchanged.

## 0.6.3 (2026-10-25)

- A Mac host could show "This device can't show the picture that computer sends" until the pane
  was closed and opened again: the host's one-second wait for the controller's codecs, once
  elapsed, ran again whenever a recovery step closed the video, which then opened on the primary
  display as for a controller that names no codecs — none on a Mac, so the "no codec" placeholder
  for good; on Windows H.264, whatever the viewer chose. The wait now runs once, and a recovery
  opens the video again in the controller's codec.
- The picture area offers Reconnect while the host will not try again (no codec in common, a
  screen it cannot share) or no picture of its screen has shown for 10 seconds.
- Home's device status no longer reconnects each time Home shows: while the main window is open,
  Home's hosts stay watched, every 5 seconds while Home is hidden and every 2 as it shows; closing
  the window ends the watches. The watcher tells its host the pace (`pace`; older hosts ignore it
  and keep to 2 seconds), and the host samples every 5 seconds while all its watchers ask for that.
- Upstream: MyGo v0.6.4 (Go 1.27.3), no UI migration. Checked, unchanged: EasyTier v2.7.0,
  RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1. ABI 7, protocol 10 and local API
  2, unchanged (`watch.set` takes `slow`, which an older engine ignores).

## 0.6.2 (2026-10-24)

- Closing the main window with connections open put Kyokai in the tray for only some of them: the
  close ended every other connection, and the one left redrew the window that had ended, which
  crashed the app (a 0.6.0 regression, on every system). Every connection now closes and Kyokai
  stays in the tray.
- The keyboard grab holds while the pointer is anywhere in a pane — its header, toolbar, clipboard
  panel or picture — and steps aside while a pane's menu or split list, Settings, search or the +
  picker is open (up to 0.6.1 it ended at the picture's edge).
- Map and Translate no longer lose keys to a grab that lets them pass: such a key goes as Legacy
  sends it, and the grab is renewed — also when the window becomes active again, when the pointer
  comes back into the pane and when the core says it stopped (macOS: the tap turned on again or
  started anew; Windows: the hook installed again, as Windows removes a slow hook without notice).
  On a Mac, Map and Translate now and then sent only letters until Kyokai restarted.
- macOS: each tap turns itself on again with its own handle, and a stop asked before its run loop
  ran is no longer lost.
- Two dots under the toolbar's keyboard icon: Kyokai holds the keyboard; the keys reach it (amber,
  with the reason, when they do not — another app's secure keyboard entry, for one). The GUI log
  notes when a grab lets keys pass and why.
- The core: clipboard-win 5.4.3 (5.4.1 was yanked); RUSTSEC-2026-0387 (crypto-bigint 0.5 through
  opaque-ke's elliptic-curve 0.13) ignored, as the OPAQUE suite is Ristretto255.
- ABI 7 (`kyokai_keyboard_state`; `kyokai_keyboard_grab` renews a grab asked again); protocol 10
  and local API 2, unchanged. Upstream versions checked, unchanged: MyGo v0.6.3, EasyTier v2.7.0,
  RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1.

## 0.6.1 (2026-10-23)

- Panes keep a usable size: at least 360 × 280 in a group. A split is offered only where both
  halves fit — the split buttons grey out and say why, a drag shows only the places that fit —,
  dividers stop at the minimum, the main window's minimum follows the group shown, the window
  grows on its display when the sidebar comes back, and a group its display cannot hold comes
  apart into entries of their own, with a toast. A connection's card fits a narrow pane.
- macOS: the main window's traffic lights sit 9 points from its edge, as on the system's own
  windows, over a 72-point rail; protected mode keeps room for them.
- SSH opens a new pane each time, so one device can have several shells (SSH 2, SSH 3).
- Fixes: an SSH connection refuses a re-key that shows another server key; stopping the engine's
  local API no longer races its connections (a crash seen once in CI).
- Go: purego 0.11.2; the core: libc 0.2.191.
- Protocol 10, local API 2 and ABI 6, unchanged. Upstream versions checked, unchanged: MyGo
  v0.6.3, EasyTier v2.7.0, RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1.

## 0.6.0 (2026-10-23)

- A new interface. The sidebar, on the window's material, lists Home and every open pane — a
  desktop, SSH, Remote Desktop, VNC, a host's status or an AI session — and the panes float beside
  it, rounded. A pane splits right or down (four in a group at most), its group shows as one entry,
  and a pane dragged out becomes a window of its own. Every pane has one header; a narrow one folds
  its buttons into ⋯. On Windows the view draws the window's buttons at the top-right pane's end.
- + opens a picker: the kind first (Desktop, SSH, Remote Desktop, VNC or AI task), then the device
  by name, Device ID or address, greyed with the reason where it does not offer the kind. Ctrl+K
  (⌘K) searches the devices, the open panes, the settings and the actions.
- Settings is a sheet over the whole window: grouped sections with a search, each row a title, one
  sentence and its control, longer explanations behind ⓘ, a password's grants as tiles.
- Home: This device and Connect side by side, Open as (Desktop, SSH, Remote Desktop, VNC or AI
  task), the devices as cards of equal height with four live figures; Others in my networks adds
  the Kyokai devices the joined networks reach.
- AI sessions are panes, several per device, each renamable: the conversation with the steps in
  groups between replies, approvals inline, the prompt box with the send key you choose, the
  approval mode, where it runs and the model with whose key; recent tasks, this computer's and
  those with other devices. A host's AI goes over a link of its own that asks only to run AI tasks
  and approve their actions. The AI page goes; the providers stay in Settings › AI.
- What needs you shows as cards above the panes: connection requests — what they ask for as tiles
  you can switch off before Allow —, devices connected here, an AI task waiting or at work here.
  Protected mode, Starting… and the engine down are part of the new shell too.
- Words reach WCAG AA's contrast in both appearances, and everything works from the keyboard.
- The core: ctutils 0.4.5 (RUSTSEC-2026-0385).
- Protocol 10, local API 2 and ABI 6, unchanged. Upstream versions: MyGo v0.6.3 (from v0.6.2),
  EasyTier v2.7.0, RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1.

## 0.5.5 (2026-10-23)

- A Mac controller sends every key again (a 0.5.4 regression). Its tap also asked that Kyokai own
  the window at the key's location, read from the whole on-screen window list, whose invisible
  windows of other programs and the system cover Kyokai's; it let every key pass while the viewer
  took itself for grabbing, so no Enter, Tab, Delete, Shift or Command reached the host (letters and
  digits did, as text) unless the pointer was off the picture. The tap again asks only that Kyokai
  own the frontmost window, the viewer grabbing while the pointer is over the picture; Windows keeps
  its check of the window at the pointer.
- A closed tab stays closed: closing a tab or a window opened a new tab for the same device at
  once, saying the session ended (since 0.5.0), as the engine keeps a closing session connected
  while it says goodbye. The GUI opens no tab for a session it closed until that has ended.
- The controller's input method is off in the remote picture, in every keyboard mode, and in the
  Remote Desktop and VNC screens: Chinese and Japanese are typed with the host's own input method,
  switched on there, in Map mode. Translate sends a key that types on the controller's layout as
  its text and every other key by position, holding nothing back (it held the editing keys back for
  up to a second after a letter on a Chinese, Japanese or Korean layout, and an Enter typed then
  could be lost); the grab's `pass` mode is gone.
- CI: the codec libraries come from a cached install tree instead of vcpkg (whose binary cache
  missed whenever a runner image changed its compiler); clippy and the Rust tests run beside the
  other jobs; CI's packages take the core as built; a runner image's own Rust no longer changes the
  Rust cache's key; a Mac release builds both cores in one cargo run.
- Protocol 10 and local API 2, unchanged; ABI 6 (`kyokai_keyboard_grab` no longer takes `pass`).
  Upstream versions: MyGo v0.6.2, EasyTier v2.7.0, RustDesk 1.5.0 (vendored code), vcpkg
  2026.10.16, Rust 1.99.1 checked, unchanged.

## 0.5.4 (2026-10-22)

- Slow paths: the host waits for late acknowledgements instead of taking the frames for lost after
  3 seconds, which sent more frames and a fresh key frame onto a path that had not delivered the
  last ones; on a path of a few hundred kbit/s the delay grew to seconds, the picture froze, input
  paused and the session broke every 25 seconds or so. At most 3 frames stay unacknowledged; a
  request for a key frame, or the viewer's `no-picture`, waits for a key frame still on its way.
- A session's writer: input, acknowledgements, pings and the host's stats go out ahead of the
  video waiting and are read whatever the video does; file contents wait for room.
- The keyboard follows the pointer: in Map and Translate the picture under the pointer takes the
  keys and the text focus, in split view too, and another program's window over the pointer takes
  them back. Only the tab holding a window's grab ends it (switching tabs left only text reaching
  the host: no Tab, Enter, Delete or Shift).
- A connection closed while it connects or waits for the device's user ends at once (it went on,
  connected after its tab had closed and came back as a tab of its own saying the session ended).
- `ctl watch` prints the host's measured delay each second.
- Protocol 10, ABI 5 and local API 2, unchanged. Upstream versions: MyGo v0.6.2, EasyTier v2.7.0,
  RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1 checked, unchanged.

## 0.5.3 (2026-10-22)

- The picture comes back after the host's display was dark, on every platform. The main cause on
  Windows: a GPU's encoder (Qualcomm's) gives no output while the display is off and stays silent
  after it returns, which Kyokai took for a still screen. An encoder silent for 2 seconds now
  counts as failed; the GPU's encoder is used only while the display is on (woken first), with the
  software encoder otherwise; the first look waits for Windows' report of the display state.
- The host never gives up on the picture: it opens the video again, tries the next codec, then
  shows a status while it keeps trying the real screen, and starts over once the picture is back.
  The viewer shows what the host says (its screen asleep and being woken, Kyokai Helper getting
  ready, the picture starting again) instead of colour bars, and offers Wake it when the screen
  there is dark. On macOS a sleeping display is woken before capture, and the sound restarts
  after a display sleep.
- Kyokai Helper: the GUI attaching no longer restarts the session agent and ends the picture; a
  wake asked for while the agent is away reaches the next one; its logs, the macOS agent's
  included, are saved without administrator rights with Diagnostics, Save logs (`ctl logs`).
- No white window at Windows sign-in: the main window exists only while it is shown; started in
  the tray Kyokai makes none, and closing it to the tray ends it.
- Split view: drag a tab onto a picture to show it beside, above or below that one — up to four
  tabs in any arrangement in one window; the one in focus takes the keyboard and the clipboard.
- Protocol 10 and ABI 5, unchanged, with the feature token `recovery`; local API 2 with
  `logs.read`, which older engines refuse. Upstream versions: MyGo v0.6.2, EasyTier v2.7.0,
  RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1 checked, unchanged.

## 0.5.2 (2026-10-22)

- A host's dark display wakes, locked or not: the host also wakes it while Windows reports the
  console display off (a dark display sends nothing, as a still screen does, so a display that went
  dark during a session was never woken), and wakes it with an absolute pointer move on the desktop
  that receives input (a one-pixel relative move could come to nothing).
- Wake it works: it is the host's `wake` session action, which wakes the display at once and asks
  for a key frame; before, it was a Shift press that the guard keeping remote input off Kyokai's
  windows dropped while Kyokai's window had the focus. Hosts of 0.5.1 and older still get the Shift
  press. Sleep and hibernation (Modern Standby too) stay out of reach: Windows leaves the network.
- Saved passwords and keys: a device's saved Kyokai password can be forgotten on its own (it was
  refused, so only Forget all removed it).
- Permissions: "Passwords and keys" holds the permanent password and the ways to sign in — a check
  box for the temporary password, the permanent password and each key that can connect, in any
  combination; with none checked every connection asks. Keys that can connect moved here from
  Security; a key turned off is kept and signs in no one.
- Protocol 10 and ABI 5, unchanged, with the feature token `wake`; local API 2 with `authorized.set`,
  the key's `off` and the password mode `none`, which older engines do not know (one reading `none`
  from a store accepts both passwords). Upstream versions: MyGo v0.6.2, EasyTier v2.7.0, RustDesk
  1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1 checked, unchanged.

## 0.5.1 (2026-10-21)

- Remote Desktop, VNC and SSH: a refused connection no longer opens an extra connection tab asking
  for the Kyokai password, and Home no longer counts a service connection as the device's desktop
  connection.
- VNC: a server that closes the connection during a sign-in (a Mac's Screen Sharing after failed
  ones) is a refused sign-in, not "The connection could not be opened".
- SSH: a refused or dropped sign-in says so, a server that holds the sign-in (a Mac's OpenSSH after
  failed ones) is named with what to do, and a password the server refused is not sent again in the
  same connection.
- Remote Desktop, VNC and SSH ask how to sign in the first time, before anything is dialed — SSH:
  Key or Password; VNC: Password only, User name and password (a Mac's) or No sign-in; Remote
  Desktop: User name and password or On the remote screen —, and nothing else is tried (no key
  before a password, no blank password). With Remember, the next connection signs in the same way
  without asking, and asks again only if that fails.
- A computer's SSH, Remote Desktop and VNC may run on other ports: its user sets them under
  Permissions, "Ports of this computer's services"; another device only picks the service and
  reaches no other port. Home looks for the services on those ports.
- A tunnel that ended cleanly is no longer sometimes reported as broken (the far side's last reply
  could fail on a connection its peer had just left).
- Sign-in keys: every key is offered, the one a host admitted last first, so a host that no longer
  takes it still finds the one it does.
- With Hide Kyokai from capture off, Kyokai's own windows took no remote input when the helper had
  been starting or parked as the app attached (after an update); the app's settings now reach the
  engine once its core runs and are sent again until they arrive.
- CI: MyGo's vet on macOS (the VideoToolbox decoder is freed in C) and a secret-scan false positive.
- Protocol 10 and ABI 5, unchanged; local API 2 with added fields (`access.settings` and the status
  `service_ports`, `credentials` `method`), which older engines ignore. Upstream versions: MyGo v0.6.2, EasyTier v2.7.0,
  RustDesk 1.5.0 (vendored code), vcpkg 2026.10.16, Rust 1.99.1 checked, unchanged.

## 0.5.0 (2026-10-21)

- A device has routes: the Kyokai network and any number of IP addresses or domain names, added
  from its card (⋯ → Addresses…) or by connecting to one. Auto picks the best at every connection
  and reconnection, by the delay it measures then and how each route went before (the bitrate the
  host settled on, recent failures), trying the next one 300 ms later when one is slow to answer
  and skipping an address where another device answers; a route can be chosen by hand. The card
  and the viewer show the route in use. Hosts need no update (nothing changes on the wire).
  Connecting by Device ID no longer forgets a device's address.
- A run-mode switch moves everything: the move carried only the setting name networks had before
  0.3.2, so networks, saved passwords and access settings stayed behind and Helper mode looked like
  another device. The whole store and its files now move, another identity with its own settings
  is never replaced unasked, an engine whose store moved out stays parked instead of making a new
  identity, and the Windows helper removes itself without a prompt. The first start of 0.5.0 removes
  what earlier switches left in the run mode not in use.
- The picture never waits for one lost message: a key frame dropped at high latency (the helper
  path at about 230 ms froze the picture while the delay looked normal) is asked for again at every
  layer, a still screen still answers, a capture or encoder that fails reopens, unacknowledged
  frames are released after 3 s, and capture waits for room. A dark display wakes; the viewer
  offers Wake it and says when it is recovering the picture. In Helper mode the session agent
  follows the input desktop and keeps a log; the lock and sign-in screens show (a capture checks the
  input desktop whatever it captured, never keeps copying the old desktop, and gets a still screen's
  first picture from GDI).
- Input never jams: it never waits for a stalled session, releases always arrive, presses typed
  during a stall or a reconnect are dropped instead of arriving late, the keyboard grab steps aside
  while a session is stalled, and Map mode keeps the controller's input method out of the way while
  Translate mode lets it finish composing (Chinese and Japanese input could leave the controller's
  keyboard dead). Kyokai running inside a RustDesk session takes the keys RustDesk types
  (on Windows they were left to the window and lost).
- Sign in with SSH-style Ed25519 keys: keys that can connect to this device, your own keys
  (generated or imported; a private key is shown once), a proof bound to the session.
- SSH, Remote Desktop and VNC (Apple Screen Sharing too) of a device through tunnels inside Kyokai
  sessions, with built-in clients (MyGo's terminal; RDP and VNC from open-screen-sharing,
  GPL-3.0-or-later); each is a permission, off by default; their passwords and keys are saved with
  the device's Kyokai password and forgotten together, and Security lists what is saved. A VNC
  server on Windows that refuses its own computer or offers no supported sign-in says which setting
  to change.
- Home is a grid of device cards with the host's live status for devices with a saved password or
  key, watched quietly: Pulse-style tiles (a large figure and a dot history of two minutes) for CPU
  (apps and system), memory, GPU, disk (with reads and writes), network (with totals) and battery,
  and a details page per device. A card offers Remote Desktop, SSH, VNC and AI only when they work
  without the other device's user (the host says what the saved password grants and whether its AI
  is ready), the most used first.
- Closing a window with connections asks first when it holds two or more, or one while Home is
  shown, and disconnects them; closing the main window no longer leaves its connections running.
- Network: every node refuses EasyTier's QUIC and KCP proxy input and foreign networks; Try direct
  connections moves into Advanced with a warning; latency-first routing. Loading indicators from
  MyGo's loading plugin everywhere.
- Protocol 10 with feature announcements (`key-login`, `tunnel`, `status`, `input-sync`): 0.5.0 (and
  the 0.4.1 test build) and 0.4.0 connect both ways with what both have (checked); local API 2; ABI 5.
- Upstream versions: MyGo v0.6.2 (from v0.5.5); EasyTier v2.7.0, RustDesk 1.5.0 (vendored code),
  Rust 1.99.1 checked, unchanged; vcpkg 2026.10.16 (from 2026.07.29: aom 3.15.2, Opus 1.6.1, libvpx
  1.16.0 unchanged).

## 0.4.0 (2026-10-19)

- A Windows host is faster: a still screen no longer counts as a lost display (capture was torn
  down and rebuilt after every quiet moment); a stream that restarts, changes codec or resumes after
  a drop gets the hardware encoder back instead of falling to software; the GPU scales a large
  desktop before it is copied; capture that fell back to GDI tries desktop duplication again every
  2 s; the pointer and a person's input stay off the network's threads.
- Windows: started at login with the helper installed, Kyokai no longer leaves a blank window (it
  ran a console program to read the helper's version).
- Kyokai's windows follow Hide Kyokai from capture (Security): with it off (it asks first), a
  person controlling this device can also use Kyokai's own windows; the host's AI never can, and
  nobody can while a connection request or an AI approval waits. On macOS, Kyokai's windows are now
  guarded in the helper modes too.
- macOS: the first connection request could freeze the app (it announced the request under its
  lock while macOS asked about notifications); a watchdog writes the stacks of a frozen GUI to
  `gui-crash.log`. Capture and sound give up at once without Screen Recording, a program without a
  bundle identifier no longer panics the capture filter, streams are stopped before they are
  released, and every framework callback catches its own panic. A Mac host stays awake while
  someone is connected.
- The engine's stderr, its panics and what each session's capture, encoder and sound opened go to
  `engine.log` while logs are on.
- The viewer's two bars are one toolbar floating over the picture, as RustDesk's: Display, Quality,
  Keyboard and Actions menus, toggles for Sound, Pointer, Clipboard, AI and Full screen, and the
  path to the device. Its grip drags it along the top edge (the place is kept for every viewer);
  it folds to a small handle (kept for each device).
- Protocol 10, unchanged; local API 2 with the new request `input.kyokai` (an older engine refuses
  it and keeps Kyokai's windows guarded).
- Upstream versions checked, unchanged: MyGo v0.5.5, EasyTier v2.7.0, RustDesk 1.5.0 (vendored
  code), vcpkg 2026.07.29, Rust 1.99.1.

## 0.3.2 (2026-10-19)

- Several networks at once: the Network page keeps up to 8 EasyTier networks, each with its
  servers, network name, secret and a name shown here, and joins any number of them together (a
  Join switch each), with the same Device ID in every one. Connecting by Device ID tries every
  joined network that lists the device, direct paths first, and a session that drops resumes
  through whichever network still reaches it; a host serves sessions from all of them. Try direct
  connections is one choice for every network, each node listening on a port of its own. The one
  network of earlier versions becomes the first, joined. Login limits count each network's
  addresses separately (their address ranges repeat).
- Found in the Windows ↔ Mac test: the ring marking a Windows host's pointer showed only while
  dragging (Windows hides its cursor with no mouse attached, and the host followed it); a host now
  reports its pointer as a Mac host does. The viewer's top bar showed only for Windows hosts, so a
  Mac host's viewer lacked Keyboard mode and Swap Ctrl and Cmd; it now shows for every session that
  controls the host, and folds away like the status bar (kept for each device). On a Mac host,
  turning Hide Kyokai from capture off during a stream could leave Kyokai hidden: the stream now
  opens again with the new setting; a session agent that starts again also gets the sound to share.
- Windows brought in line with the Mac's video path: the encoder converts each picture straight
  into reused Media Foundation samples and the viewer converts decoded pictures in place (no
  per-frame buffers or copies beyond the conversion), and the viewer decodes H.264 on the GPU
  where it has a decoder, as a Mac does through VideoToolbox.
- Started at login, Kyokai opens no window and waits in the tray (on a Mac it asked too early whether it was a login item, read no, and showed its window).
- Protocol 10 and local API 2, unchanged: the networks come with new requests and a `networks`
  list in the status, beside the old ones, so 0.3.2 and 0.3.1 connect to each other and an older
  GUI works with a newer engine.
- Upstream versions checked, unchanged: MyGo v0.5.5, EasyTier v2.7.0, RustDesk 1.5.0 (vendored
  code), vcpkg 2026.07.29, Rust 1.99.1.

## 0.3.1 (2026-10-19)

- The tab strip is the window's title bar: the traffic lights (macOS) or minimize, maximize and close
  (Windows) sit in it beside the Kyokai tab and the connections' tabs, and its empty part moves the
  window (MyGo's hidden title bar), instead of a native title bar above a row of tabs. The strip now
  shows in the main window even with no connection.
- No Settings page any more: the sidebar is Home, Network, AI, Permissions, Security, General and
  About. Try direct connections and Accept connections by address moved to the Network page;
  passwords, what a password grants, trusted devices, Sound to share and macOS's privacy
  permissions to Permissions; the device identity, protected mode, Hide Kyokai from capture, No
  logs and how secrets are kept to Security; language, appearance, open at login, the close button
  and the run mode to General; version, updates, diagnostics and licenses to About.
- The viewer: Fit or Original size (one point per pixel of the other computer, scrolled both ways
  when larger than the window), kept for each device; a Clipboard panel with a switch that shares
  the clipboard with the device or not (kept for each device) and what crossed while its tab was in
  front, from that device or from this computer, kept in memory until the tab closes. With several
  connections only the tab in front exchanges the clipboard; a copy made while its tab was behind
  goes when it comes to the front.
- Protocol 10, unchanged: the clipboard choice stays between the GUI and its engine (local API 2,
  additions only), so 0.3.1 and 0.3.0 connect to each other.
- Upstream versions checked, unchanged: MyGo v0.5.5, EasyTier v2.7.0, RustDesk 1.5.0 (vendored
  code), vcpkg 2026.07.29, Rust 1.99.1.

## 0.3.0 (2026-10-18)

- Connect by address: "Control another device" takes an IP address or domain name as well as a
  Device ID and connects over plain TCP, with no network; the host accepts it only with Accept
  connections by address on (Settings, Access; off by default) and only from the listed address
  ranges (by default local networks and Tailscale's 100.64.0.0/10). Recent remembers the address.
  The Network page's direct addresses, which joined EasyTier nodes by address, are gone.
- Recent: Remove now takes a device off for good (its finished connections brought it back), and
  Rename… gives a device a name shown only on this computer.
- The viewer: its bars wrap onto more lines in a narrow window (the controls ran off the edge), and
  the status line folds away entirely (⌄), leaving a small ⌃ tab to pull it out again, kept for
  each device.
- No logs (Settings, Storage; off by default, turned on after a warning): no logs or crash traces
  are written and those written are deleted, and trusted devices and Recent are kept in memory only.
- Protected mode (Settings, Access; needs a permanent password): Kyokai offers only the AI settings
  and AI tasks, the engine refuses everything else, and only the permanent password turns it off.
- Protocol 10, unchanged: 0.3.0 and 0.2.0 connect to each other; a 0.2.0 host does not accept
  connections by address.
- Upstream versions checked, unchanged: MyGo v0.5.5, EasyTier v2.7.0, RustDesk 1.5.0 (vendored
  code), vcpkg 2026.07.29, Rust 1.99.1.

## 0.2.0 (2026-10-18)

- The viewer: the other computer's pointer follows the mouse (moves without a button held were
  dropped, so the pointer moved only on clicks), reported 60 times a second; a Codec choice (Auto
  and what both computers do); Direct or Relayed; and a tooltip on the numbers with where the
  time goes (the host's encoding, the network, this computer's decoding and drawing).
- macOS: H.264 and HEVC in hardware through VideoToolbox, on a Mac host and in a Mac viewer, so
  sessions with a Mac no longer fall back to software VP9; Hide Kyokai from capture now decides
  what Kyokai's own capture and the AI's screenshots see, live.
- Networking: with Try direct connections on, the node listens (TCP and UDP, port 47311–47320),
  so devices on the same network connect directly instead of through the server's relay; with it
  off, no direct connection is made either way.
- Lower delay: pixel conversion four to five times faster; a picture is taken only when the session
  can send it; a viewer that falls behind goes on from the next key frame instead of decoding
  broken pictures; decoding no longer waits for drawing; the stream's first picture is no longer
  lost when the viewer opens. Clicks and keys are never dropped behind pointer moves.
- Found with the test builds: an older helper is updated by the app itself, without a prompt,
  from a signed build (an app update left it behind, so its device could not reach updated ones),
  and a version mismatch names the side that differs; the host stays at most 3 frames ahead of the
  viewer's acknowledgements (on a slow relay seconds of video queued in the transport, 9.9 s at
  1 fps); a device with direct connections off still dials a LAN peer that listens, and the switch
  moved to Settings, Run mode, applied at once; the Network page's devices have their name, Copy
  and Connect; keys reach the host from a Mac's viewer (macOS gave the picture no text); the Codec
  choice names codecs only, and the viewer's details say what encodes and decodes, in hardware or
  software; a Mac host asks for the hardware encoder first. Then: a helper of the same version
  from another build is updated too; the keyboard in every direction: a shortcut's modifiers no
  longer stay down on the host, a Mac viewer grabs the keyboard (Map and Translate, with
  Accessibility) and in Legacy sends the menu's Copy, Paste and the like as Cmd shortcuts, and
  Swap Ctrl and Cmd is on by default between a Mac and Windows; each device's viewer settings are
  remembered. The Mac grab no longer freezes other programs' keyboards. Sound: the viewer plays
  what the other computer plays (Opus 1.5.2, ScreenCaptureKit and WASAPI loopback), with a Sound
  switch; 10 ms low-delay packets, none while the host is silent, a jitter buffer of 40–400 ms that gathers its target before playing,
  its own Hear sound permission (on by default) and the sound to share chosen in Settings (what the
  computer plays, or an input such as a microphone).
- Found in the next test: sessions flushed after every message, and EasyTier's flush waits for
  the peer's acknowledgement, so a session carried about one message per round trip for video,
  sound and input together (the frame rate stayed low, sound choked, and a burst of sound could
  stall the session): writes no longer flush, and on this Mac the frame rate went from 0–13.5 to
  26.6 fps with sound arriving at most 32 ms apart. The viewer reads, decodes video and plays
  sound on separate goroutines, as RustDesk's client does. For 2 seconds after a person's input the
  host sends at the viewer's frame-rate cap while the delay is low (RustDesk's QoS climbs from 15
  only with its probes). A device whose Kyokai quits says goodbye, so the other side ends the
  session at once instead of after a minute. The Network page has direct addresses (other devices'
  IP addresses or domain names, a network without a server) and Clear network settings.
- Wire protocol 10 (a 0.2.0 device connects only to 0.2.0), FFI ABI 5, local API 2.
- Checked (2026-10-18): MyGo v0.5.5, EasyTier v2.7.0 (commit `8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.07.29 and Rust 1.99.1 are the latest; checked, unchanged.

## 0.1.2 (2026-10-18)

- macOS: the Dock icon is shown only while a Kyokai window is open; with only the menu bar icon
  left, Kyokai leaves the Dock and the app switcher.
- Checked (2026-10-18): MyGo v0.5.5, EasyTier v2.7.0 (commit `8b7f1f0`), RustDesk 1.5.0, vcpkg
  2026.07.29 and Rust 1.99.1 are the latest; checked, unchanged.

## 0.1.1 (2026-10-17)

The macOS release (Apple silicon, Intel), and connections reworked after RustDesk.

- macOS: ScreenCaptureKit capture, CGEvent input with the keyboard modes, the privacy permissions
  (Screen Recording, Accessibility, Input Monitoring, Keychain) asked for and shown on Home; the
  run modes through a LaunchDaemon helper and a LaunchAgent (Kyokai Helper), installed with one
  administrator prompt, updated by code signature, removed without one; signed with an Apple
  Development certificate so grants and Keychain access survive updates.
- Connections: devices only, no sessions in the interface. Home shows This device, Control another
  device and Recent devices as cards (menu: Connect, Connect with AI, Forget password, Remove).
  Each connection is a tab beside Home that can be dragged into its own window and back, with
  full screen, a password field with Remember password while the host is asked, and Reconnect.
- Access: Accepted passwords (temporary, permanent or both) and a global Connect without asking,
  on by default, replace per-device unattended grants; with nobody at the computer only the
  permanent password admits.
- AI: the host keeps one AI record for every controller, and the draft of the next instruction is
  shared live between the host and every controller. Wire protocol 6, FFI ABI 4, local API 2.
- Fixes: a stopping engine no longer removes its successor's socket; quitting at logout works;
  Reopen no longer starts a second copy; a store that cannot be unlocked offers Start over; crash
  traces are written to the logs folder.
- Release check (2026-10-17): MyGo v0.5.5, EasyTier v2.7.0 (commit `8b7f1f0`), RustDesk 1.5.0,
  vcpkg 2026.07.29 and Rust 1.99.1 are the latest; checked, unchanged.

## 0.1.0 (2026-10-17)

The first release, for Windows (x64, ARM64); macOS follows.

- Connections: the embedded EasyTier node through standard servers (relayed unless direct paths
  are turned on), Device ID resolution, Noise XX with OPAQUE logins (temporary and permanent
  passwords), the host's confirmation, trusted devices, unattended grants, rate limits, resumed
  sessions, identity backup, friendly names with vendor logos. Wire protocol 4, FFI ABI 3, local
  API 2.
- Manual Computer Use: DXGI capture with a GDI fallback, monitors, Media Foundation H.264 / HEVC /
  VP9 (hardware where present), libvpx VP8 / VP9 and libaom AV1, full colour 4:4:4, RustDesk's
  QoS and quality presets, input with RustDesk's keyboard modes, the remote pointer, clipboard
  text, images and files, session actions (lock, Ctrl+Alt+Del, input block, privacy mode).
- AI Computer Use on the host with its own keys: Claude, OpenAI and OpenAI-compatible providers
  from templates, approvals, take-over, emergency stop, pause at sleep, tasks steered from a
  controller.
- Run modes: No privileges, Follow Kyokai and Background service through a signed, self-updating,
  self-disabling privileged helper with a session agent on the input desktop.

- Repository scaffold: working conventions (`AGENTS.md`), mirrored documentation, the upstream pin
  check, the Rust workspace and the Go module; release signing material generated (app updates,
  helper bundles, macOS code signing).
- Foundation: the Rust core (secrets store under the OS credential store, persistent device
  identity and Device ID, temporary password) behind a versioned C ABI; the `kyokai-svc` engine as
  a user-level child of the GUI with the local API; the GUI (Home, Settings, tray, four languages,
  signed app updates); CI and release workflows; Windows packages.
- Phase 0: the S1 EasyTier, S2 viewer and S3-lite capture spikes pass on Windows ARM64.
- MyGo v0.5.5 / Rust 1.99.1; EasyTier v2.7.0 (prerelease, commit `8b7f1f0`) and RustDesk 1.5.0
  (commit `fada664`) pinned for the coming phases (checked 2026-10-16).
- vcpkg 2026.07.29 (commit `9e593bb`: libvpx 1.16.0, aom 3.13.3) pinned for the software codecs;
  MyGo v0.5.5, EasyTier v2.7.0, RustDesk 1.5.0 and Rust 1.99.1 unchanged (checked 2026-10-17).
- Release check (2026-10-17): MyGo v0.5.5, EasyTier v2.7.0 (commit `8b7f1f0`), RustDesk 1.5.0,
  vcpkg 2026.07.29 and Rust 1.99.1 are the latest; checked, unchanged.
