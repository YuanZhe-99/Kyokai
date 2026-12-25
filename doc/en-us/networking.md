# Networking

Kyokai devices reach each other through three complementary channels: shared EasyTier and Tailscale networks exposed by the local **EasyTier MyGo App Network Assistant** (`mygo-netbridge/v1`), standalone EasyTier nodes embedded in `kyokai-core` (`net.rs`, or an optional [official EasyTier core](#official-easytier-core)), and proxy-clean [connections by address](#connections-by-address). None requires a custom coordination server, and standalone nodes run with no TUN virtual adapter and no administrator rights.

## EasyTier MyGo App Network Assistant

When **Connect via EasyTier MyGo App Network Assistant** (`UseAppAssistant`, default **on**) is enabled and **EasyTier MyGo** is running on the same desktop or Android device, the Go engine connects via `MyGo-Network/bridge.NewDefaultClient()` (`mygo-netbridge/v1` over desktop `bridge.sock` or Android `com.yuanzhe.easytiermygo.BridgeService` Binder `Os.socketpair`, strictly isolated from EasyTier MyGo's privileged `ctl.sock` with zero network secret exposure):

- **Shared EasyTier & Tailscale dataplanes (`QUIC-BBR` + `KCP-Turbo` + `TCP`)**:
  - **`tun` / `android_vpn`**: `kyokai-core` dials peer virtual IPs and scoped domains directly over OS TCP and UDP (`UdpHub` on `:47310`) and, when public/LAN **Accept connections by address** is off, binds TCP and UDP `:47310` strictly on `127.0.0.1` (for Fusion Mode userspace-to-loopback forwarding) and any OS-assigned Assistant `overlay_local_ips` (for Independent TUN adapters, never wildcard physical LAN interfaces) while admitting only loopback and Assistant `overlay_cidrs` (failing closed when empty, gated by host access being enabled).
  - **`userspace_socks5` (desktop No privileges) / `android_userspace` (Android no-VPN coexistence alongside third-party system VPNs)**: The Go engine bridges `bridge.OpenSOCKS5` onto a loopback-only RFC 1928 SOCKS5 adapter (`socks5_addr`, supporting both TCP `CONNECT` and UDP `UDP ASSOCIATE` including portless stream-framed UDP in `socks5.rs`) and forwards inbound `bridge.ListenInbound` virtual streams to `127.0.0.1:47310`, preserving full multi-stream QUIC-BBR and KCP-Turbo performance without a system TUN or `VpnService`.
- **Service registration, peer resolution, and wake leases**: Desktop hosts with incoming access active maintain `bridge.RegisterServiceSession` (`{AppID: "com.yuanzhe.kyokai", AppName: "Kyokai", Service: "kyokai", Port: 47310, Protos: ["tcp", "udp"], Meta: {"legacy_id": legacyID}}`). Controllers resolve `4x4` `NodeID`s and 9-digit legacy IDs via `bridge.Resolve` and shared peer tables (`Kyokai-<9-digit>` hostnames), feeding candidates into `kyokai-core` (`assistant.sync` / `assistant.routes`). Active Android controller sessions and unattended desktop hosts hold `bridge.AcquireLease` standby wake leases that auto-release on close.
- **Duplicate-network arbitration & legacy host broadcast (`MyGo-Network/arbitrator`)**: `kyokai-core` computes each saved EasyTier profile's non-reversible `public_net_id` (`SHA-256("mygo-netkey-pub\x00" || EasyTierKey(name, secret))[:16]`, 16 bytes / 32 lowercase hex characters) inside Rust without exposing `network_secret` across FFI. When an active EasyTier MyGo network matches a saved profile, `arbitrator.Evaluate` pauses the duplicate standalone node (`paused_by_assistant`, state `paused`, resuming after a 3-second debounce if EasyTier MyGo disconnects). On desktop hosts with incoming access and **Broadcast standalone hostname to Kyokai 1.5 clients** (`KeepLegacyHostBroadcast`, default **on** on desktop, **off** on Android), Kyokai preserves passive `Kyokai-<9-digit>` hostname discovery when needed for un-upgraded controllers while still routing sessions across all shared EasyTier and Tailscale networks.

## The node

| Setting | Value |
|---|---|
| Instance ID | UUIDv5 over the 9-digit legacy Device ID (namespace `6b796f6b-6169-4e00-8000-000000005331`), identical across every joined standalone network |
| Hostname | `Kyokai-<9-digit legacy ID>` (`16` ASCII bytes), preserved so legacy controllers continue discovering upgraded hosts |
| Instance name | `kyokai-<network id>` |
| TUN | None (`no_tun`); traffic stays inside EasyTier's in-process data plane (`smoltcp`) |
| Address | IPv4 assigned via EasyTier DHCP |
| Listeners | With **Try direct connections** on (default), binds TCP and UDP on all interfaces at the first port in `47311–47320` free for both protocols and unused by sibling nodes (no listener when disabled or all ports are taken) |
| Direct paths | On by default (`direct`, always on in privileged helper modes): enables UDP hole punching, STUN, and direct listeners preferring UDP (`default_protocol`). Off: disables hole punching, STUN, and listeners so no unsolicited inbound sockets open (NAT reads `unknown`), dialing listening peers outbound (TCP first) or relaying through the server. TCP hole punching and UPnP are excluded from the build |
| Data-plane whitelists | TCP and UDP port `47310` only; all other ports from the virtual network are dropped |
| Proxy input & foreign networks | Refuses EasyTier QUIC/KCP proxy input (`disable_quic_input`, `disable_kcp_input`) and foreign-network relay traffic (`private_mode`); Kyokai sessions terminate directly inside `kyokai-core` on data-plane port `47310` |
| Routing | Fewest hops by default, or lowest delay when **Latency-first routing** (`latency_first`) is enabled |
| Session transport | `auto` (default), `quic`, `kcp`, or `tcp`: `auto` dials native QUIC (BBR congestion control, independent Control/Video/Bulk streams, RFC 9221 unreliable datagrams for audio, cursor, and RTT probes) over UDP `47310` with Happy-Eyeballs fallback (350 ms stagger) to TCP `47310` for TCP-only peers, official cores, or UDP-filtered paths; `kcp` runs pure-Rust KCP-Turbo ARQ (10 ms tick, 30 ms min RTO, 1.5× backoff, fast-resend=2, 32-bit SACK bitmask, independent streams + zero-HOL datagrams) sharing UDP `47310` cleanly with QUIC via header bit 6 |
| Tokio runtime | Owned by `kyokai-core` and shared by nodes and sessions: half of logical CPUs (clamped to `2..=4` worker threads) |
| Forward error correction | `udp_fec` (`auto`, `on`, `off`): `on` enables EasyTier `enable_udp_fec` (1 repair packet per 5 data packets) on UDP links; `off` disables it; `auto` enables it for `tcp` sessions to prevent TCP stalls on lone losses and leaves it off for `quic`/`kcp` where fast ARQ avoids fixed 20% parity overhead |

Modifying a network restarts only that network's node; toggling **Try direct connections** restarts all joined nodes.

### In-process TCP stack (`smoltcp`)

TCP sessions over EasyTier's data plane run on Kyokai's vendored `smoltcp` 0.14.0 (`core/third_party/smoltcp`, `socket-tcp-cubic` enabled) with 128 KiB send/receive buffers. Writes stream without flushing after each message (only `bye` waits briefly) so media and input are never serialized to one message per RTT. Kyokai patches `smoltcp` specifically for interactive lossy links (`core/third_party/smoltcp/KYOKAI.md`):

- **200 ms minimum RTO** (instead of 1,000 ms) so isolated losses recover quickly on fast links.
- **RFC 6675 SACK recovery** repairing multiple losses per window within 1–2 RTTs, counting duplicate ACKs even when piggybacked on reverse-direction video traffic.
- **Byte-counted CUBIC growth** with Veno-style random-loss differentiation (10% window reduction when queuing delay is near zero vs. 30% on true queue buildup).
- **Tail Loss Probe (RFC 8985)** firing after `max(2 × srtt, 25 ms)` (+ 10 ms delayed-ACK margin for a single segment) to recover tail drops without collapsing `cwnd`.

## Settings

Users can store up to **8 networks**, each with up to 8 server URLs (`tcp`, `udp`, `ws`, `wss`, `quic`, `wg`; `faketcp` and unsupported schemes are rejected), a network name (up to 64 characters), a network secret, an optional display label, and a `joined` toggle. Each network is identified by a random 16-hex-digit ID and stored inside the encrypted `networks` entry of `secrets.bin` ([security.md](security.md)). Secrets shorter than 16 characters are flagged as weak.

Each network requires at least one server URL and a network name; joining two networks with the same name and secret is rejected. Removing a network disconnects it and erases its configuration and secret. Reaching a device by IP address or domain name requires no EasyTier network ([Connections by address](#connections-by-address)).

**Connecting by Device ID**: Controllers dial by either `4x4` `NodeID` or 9-digit legacy ID. Over standalone EasyTier networks, dialing a `4x4` `NodeID` matches `Kyokai-<legacy_id>` immediately when `KnownHost.legacy_id` is already cached, or probes online `Kyokai-*` peers in parallel via 1-RTT `session.identify` (`:47310`) to discover and cache the peer owning that `NodeID`. Every active Assistant route and joined standalone network routing to the target contributes up to 3 candidates (limiting squatter noise from any single network), tried direct-first and lowest-latency-first while cryptographic handshake authentication verifies identity. A dropped session resumes across whichever Assistant and standalone networks are currently active.

## Direct paths

**Try direct connections** (`direct`, global across networks, on by default) enables UDP hole punching, STUN, and direct TCP/UDP listeners (`47311–47320`). Because NAT hairpinning is frequently unavailable on home and office routers, direct listeners allow peers on the same LAN to connect directly (having **Try direct connections** enabled on at least one side suffices on a LAN). On Windows, enabling listeners may trigger a one-time Windows Firewall prompt (privileged helper installs add an explicit `Kyokai helper` inbound firewall rule automatically); on macOS, the first local direct dial requests the Local Network permission (root helper daemons are exempt).

When turned off in **No privileges** mode, EasyTier starts with `disable_udp_hole_punching`, `disable_tcp_hole_punching`, `disable_sym_hole_punching`, `disable_upnp`, and empty STUN server lists (without setting `disable_p2p`, so outbound direct dials to listening peers remain possible while opening zero inbound sockets).

## Connections by address

A controller can connect directly to a host's IP address or domain name (LAN, Tailscale, or routable address; default port `47310`, or `host:port` / `[ipv6]:port`) without joining any EasyTier network. `MyGo-Network/netaddr` and `dialer` sanitize local interface enumeration and resolution against proxy TUN interfaces, `198.18.0.0/15` Fake-IPs, Android cellular CGNAT (`rmnet`/`ccmni`/`pdp_ip`/`clat`), and `100.100.100.2` Fusion sentinels, and resolve `.local`, `.ts.net`, `.et.net`, and `.mygo.internal` names directly via MagicDNS or Hub DNS when available. The controller first reads `host_hello` (`session.identify`, [protocol.md](protocol.md)) to learn the answering `4x4` `NodeID` (and legacy ID), then runs the normal authenticated session over TCP/UDP and saves the address as a route on the known host.

Hosts accept direct address connections only when **Accept connections by address** is turned on in **Settings › Network** (off by default). When enabled, the engine binds port `47310` on IPv4 and IPv6 (with `IPV6_V6ONLY` and IPv4-mapped IPv6 classified as IPv4) and immediately closes connections outside the allowed IP/CIDR ranges before reading any bytes. Default allowed ranges cover RFC 1918 private IPv4 (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`), IPv4 link-local (`169.254.0.0/16`), CGNAT / Tailscale (`100.64.0.0/10`), and IPv6 ULA (`fc00::/7`) and link-local (`fe80::/10`), customizable up to 32 entries. All session authentication, encryption, and rate limits apply identically.

## Routes

Each known host maintains **routes**: active EasyTier MyGo App Network Assistant routes (EasyTier and Tailscale), joined standalone EasyTier networks, and up to **8 addresses** (IP or hostname, port `47310` default), managed via `routes.set` (**Addresses…**). `NetworkDevice` preserves independent `kyokai_path` and `assistant_path` reachability metadata alongside the deduplicated primary summary so Desktop and Android route selectors present **Auto** (`""`), **EasyTier MyGo** (`"assistant"`), **Kyokai network** (`"kyokai"`, with backward-compatible `"network"` support), and saved manual addresses in parallel. Active sessions report their `route_kind` (`kyokai`, `assistant-easytier`, `assistant-tailscale`, or `direct`). Routes are purely local dialing hints; cryptographic identity verification and resume tokens are independent of the route taken.

- **Auto (default)**: Re-ranks routes on every connect and resume. Built-in Kyokai Network paths use EasyTier's live direct/relay and RTT metrics without dialing; both `EasyTier MyGo` Assistant endpoints (direct or via loopback SOCKS5) and saved manual addresses are probed in parallel (3 s timeout) by verifying Kyokai's `:47310` `host_hello` (`ok`, `unreachable`, `other-device`, `incompatible`, `broken`) and tracking consecutive dial failures so an online Assistant peer that is not running Kyokai never stalls failover to a working Kyokai Network route. Redials after a drop rank immediately from recent measurements while refreshing probes in parallel. `rank_routes` prioritizes routes answering as the expected device, then routes without two consecutive dial failures, then routes not marked slow (below 8 Mbit/s and under half the best route's throughput), ordered by lowest RTT and direct before relayed. Dialing uses happy eyeballs (300 ms stagger), advancing past wrong devices or mismatched keys (reporting `key-changed` only if no route reaches the pinned key).
- **EasyTier failover**: On resume, when the EasyTier network route is reached in ranking order, the first candidate in each joined network starts simultaneously (additional candidates per network retain the 300 ms stagger), and `auto` transport races QUIC and TCP in parallel on the embedded data plane. Only the winning link proceeds to authentication; mismatched devices or keys leave slower candidates eligible.
- **Manual route**: Selecting **EasyTier MyGo** (`"assistant"`), **Kyokai network** (`"kyokai"`), or a specific address pins dialing and resume strictly to that channel. If `"kyokai"` is chosen while all joined built-in profiles are paused locally because they are delegated to EasyTier MyGo, the core gracefully falls back to EasyTier MyGo's EasyTier endpoints instead of blackholing the connection.
- **Route memory (`RouteMeter`)**: Stores last success timestamp, consecutive dial failures, smoothed RTT, and delivered throughput (updated only during active video load with substantial throughput or observed queuing, so idle screens or low quality presets never penalize fast routes). Home refreshes address probes every 60 seconds while visible (`routes.probe`, up to 16 devices).

## Switching paths

Because silent NAT timeouts, Wi-Fi handoffs, or unplugged cables often go unnoticed by TCP and EasyTier for tens of seconds, sessions monitor liveness proactively:

- **Control round-trip liveness**: Sessions require confirmed control round trips (reliable `pong` or probe replies on QUIC/KCP; advancing frame acknowledgements confirm controller-to-host delivery). One-way inbound video, audio, or cursor traffic never confirms the return path. Multi-stream sessions ping after 500 ms without a confirmed round trip and time out after `10 × RTT` (clamped to `1–2 s`, or `2 s` with one-way traffic / no RTT estimate). Single-stream TCP pings after 1 s and allows 2 s (6 s for peers without `move`); when inbound media is still arriving over TCP, one missed window gets one extra probe window so a control reply queued behind video does not cause a false reconnect, while input remains paused until confirmed. On timeout, the controller redials immediately (skipping the 3 s retry delay on the first attempt).
- **Video stream failure**: On QUIC and KCP, if the dedicated video stream fails or hits EOF while the control stream stays alive, the session detects the failure and triggers standard resume/recovery (a still screen, late ACK, or lost datagram alone does not).
- **Dropping a direct link**: On a silent timeout over Kyokai Network, both ends call `net::drop_direct` / `close_direct` (rate-limited to once every 30 s per peer) so EasyTier fails over immediately to the server relay instead of waiting ~12–15 s for EasyTier's own dead-peer timeout; EasyTier's connector automatically restores the direct link once it recovers. Official EasyTier cores manage their own peer paths.
- **Proactive route migration**: Under **Auto** with peers announcing `move`, routes are re-evaluated every 30 s. If another route is clearly superior on two consecutive checks (under half the current RTT and at least 20 ms lower, or direct instead of relayed at equal or better RTT), the session migrates seamlessly (at most once per minute)—desktop sessions resume cleanly, and resumable tunnels continue without dropping or duplicating bytes ([protocol.md](protocol.md)).

## One-way routes

If an EasyTier peer's route entry expires on one side during a transient stall while the relay considers route info already synced, connections can become one-way until routes re-announce:

- **Detection (`net::Stale`)**: Controllers count consecutive connection failures (`unreachable` or pre-connect `broken`) per `(host, network)` while that network advertises the host and carries no working connection (status watches excluded). Two consecutive failures flag the network as one-way for that host.
- **Automatic recovery**: If no other active or pending session uses that network (`session::network_busy`), the controller restarts that network's embedded node once (`Network::restart_node`, at most once per 10 minutes per network and once per session), re-announcing fresh routes and waiting up to 30 s (`await_routes`).
- **Manual recovery**: If other sessions are active on that network, the failed session reports `restart_network` so the user can trigger **Restart network and reconnect** in the viewer (`kyokai network-restart --network ID`, local API `network.restart`).

## Status

`kyokai-core` polls node snapshots every 2 seconds (snapshots older than 10 seconds report `connecting`). On status refreshes, the Go engine aggregates public per-network snapshots in profile order (retaining the first device on ties) for display while the core drives actual route selection; `network.get` projects the first profile cleanly for backward-compatible callers.

| Field | Meaning |
|---|---|
| `state` | `off`, `connecting`, `online`, `paused` (per-profile when delegated to EasyTier MyGo via `paused_by_assistant`), or `error` (aggregate: `online` if any joined network or Assistant network is online, `connecting` if any is connecting, `error` only if all active networks failed) |
| `error` | Reason a node failed to start |
| `address` | Assigned virtual IPv4 address (aggregate: first online network) |
| `nat` | STUN-detected NAT type (`unknown`, `open`, `no-pat`, `full-cone`, `restricted`, `port-restricted`, `symmetric`, `symmetric-easy`, `symmetric-firewall`) |
| `listen_port` | Active direct listener port (`47311–47320`) |
| `devices` | Routable Kyokai peers: announced Device ID, `direct`/`relay`, latency (ms), optional published friendly `name`, optional per-channel `kyokai_path` / `assistant_path` reachability snapshots, and `lan` (true when a relayed peer's `GetIpList` interface address falls within a local private IPv4 subnet on this host, checked at most once per minute with a 3 s timeout on the embedded backend) |
| `networks` | Per-network breakdown in profile order (`id`, `label`, `joined`, `public_net_id`, `delegated_to_assistant`, `legacy_broadcast_active`, and the fields above), paired with `Status.assistant` for shared EasyTier MyGo networks |
| `unreachable` | Under an official EasyTier core, indicates loopback port `47310` is occupied so inbound sessions cannot reach this host |

## Official EasyTier core

Under **Settings › Network › Runs on**, desktop users can switch from **Kyokai Network** (embedded) to an official EasyTier `2.6` or `2.7` release (`cores.list`, `cores.install`, `network.backend`, CLI `kyokai network-backend --easytier TAG`). Releases are downloaded from GitHub, verified against GitHub's SHA-256 digest before extraction, and installed into `<state>/cores/<tag>/`. `easytier-mini` is excluded because without TUN it lacks a SOCKS5 portal and loopback virtual-address forwarding.

Each joined network runs one hidden `easytier-core` child process (`external.rs`, stdout/stderr discarded so secrets are never leaked):
- **TOML overrides**: Merges Kyokai's managed config with optional per-network **EasyTier options** TOML, forbidding overrides of Kyokai-owned keys (`external::OWNED`: identity, name, servers, portals, whitelists, `no_tun`, proxy input disables, `private_mode`). The combined config is validated with `--check-config`, written to an owner-only temporary file `<state>/cores/run/<id>.toml`, and deleted as soon as the core's RPC portal responds (or on startup cleanup).
- **Data path & status**: Outbound sessions dial `<virtual-ip>:47310` via the core's loopback SOCKS5 portal; inbound sessions arrive via `127.0.0.1:47310` (sharing one loopback rate-limit bucket for unpinned callers while preserving per-key limits for pinned devices). Peer status is read strictly via `easytier-cli -o json peer` (never `node`, which includes `network_secret`). Switching back to **Kyokai Network** prompts if any network holds custom EasyTier options.

## Trust

EasyTier is treated strictly as an untrusted transport. Any network member can advertise any `instance_id` or hostname, so Device IDs listed in `devices` are lookup hints only. Every Kyokai session runs independent end-to-end authentication and hybrid post-quantum encryption on top of the data plane.

## Build

`kyokai-core` enables EasyTier's `smoltcp`, `aes-gcm`, `dhcp-ipv4`, `dns-resolver`, `websocket`, `quic`, and `wireguard` features (omitting TUN, `faketcp`, `upnp`, and `tcp-hole-punching`). `core/third_party/thunk-noop` replaces EasyTier's `thunk-rs` step so Windows builds preserve static CRT linking, and `scripts/protoc.sh` provides a pinned, SHA-256-verified `protoc` compiler ([development.md](development.md)).
