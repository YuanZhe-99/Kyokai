# Wire protocol

A controller connects to a host over the EasyTier data plane (port `47310`, UDP or TCP; [networking.md](networking.md)), through the **EasyTier MyGo App Network Assistant** (TUN/VPN or local SOCKS5 TCP+UDP relay), or directly by address (TCP/UDP, port `47310` by default). None of these transports is trusted: every session runs identical end-to-end authentication and encryption on top. The wire protocol version is **10**; optional capabilities beyond the base protocol 10 set are negotiated via feature tokens in `host_hello` and `client_hello` ([Compatibility](#compatibility)).

## Framing

Every frame begins with a 2-byte big-endian length (at most 65,535 bytes) followed by that payload. Frames 1–3 carry the Noise handshake; subsequent frames are encrypted transport plaintexts carrying:
- A UTF-8 JSON document (`{…}`).
- A multipart JSON chunk: leading byte `0x02`, part index (`u16` BE), total part count (`u16` BE), and payload slice (reassembled strictly in order, one document at a time, capped at 4 MiB; any violation closes the session).
- Typed binary frames: `0x01` single-stream video chunk, `0x03` clipboard file chunk, `0x04` audio packet, `0x05` tunnel stream bytes, `0x06` multi-display video chunk, `0x07` verified VNC UDP media datagram, and compact binary control frames (`0x08` RTT probe/echo, `0x09` cursor, `0x0A` frame acknowledgement when `compact-ctrl` is negotiated).

## Handshake

Noise `XX_25519_ChaChaPoly_BLAKE2s` with prologue `kyokai/session/v1`. Both endpoints generate fresh per-session X25519 static keys and authenticate them by signing `kyokai/noise-static/v1 || noise_static_pub` with their Ed25519 device key.

| Frame | Direction | Noise pattern | Payload (JSON) |
|---|---|---|---|
| 1 | controller → host | `e` | Empty |
| 2 | host → controller | `e, ee, s, es` | `host_hello`: `protocol`, product `version`, AGPL `source` URL, `features`, Ed25519 device key and `signature`, optional `pq_kem` / `pq_device_key` / `pq_signature`, optional dual-signed `mygo_node_id` (`mygo_node_id_sig` and `mygo_node_id_pq_sig`), and optional published friendly `name` |
| 3 | controller → host | `s, se` | `client_hello` (wrapped in a `pq_sealed` envelope when `pq-kem` is active): `protocol`, `version`, `features`, device key and `signature`, optional `pq_device_key` / `pq_signature`, optional dual-signed `mygo_node_id` (`mygo_node_id_sig` and `mygo_node_id_pq_sig`), requested `want` permissions, two OPAQUE credential requests (or omitted to ask without a password), optional `resume` token and `move` flag, optional `keys` proofs, `tunnel` service, `nanokvm` flag, or `watch` flag, and controller `about` (name-only toward unpinned hosts) |

When `node-id` is announced, `mygo_node_id` carries the endpoint's canonical 16-lowercase-hex `4x4` `NodeID` (8 bytes) while keeping the base protocol 10 `signature` and `pq_signature` unchanged for backward compatibility with older peers. `mygo_node_id_sig` signs `kyokai/node-id/ed25519/v1 || noise_static_pub || ed25519_pub || kem || node_id_bytes` with Ed25519, and `mygo_node_id_pq_sig` signs `kyokai/node-id/mldsa65/v1 || noise_static_pub || ed25519_pub || kem || node_id_bytes` with ML-DSA-65 (mandatory whenever `pq_device_key` is present; any missing or invalid signature closes the session as `broken`).

Address identification (`session.identify`) and route probing send frame 1, verify frame 2's signatures, and close immediately without creating a host session. Target verification depends on what the controller dialed ([identity-and-access.md](identity-and-access.md)): dialing by **9-digit legacy ID** requires `identity::device_id(&host_key) == legacy_id`, whereas dialing by **16-hex `4x4` `NodeID`** requires `host.mygo_node_id == Some(dialed_node_id)` (failing as `wrong-device` if absent or mismatched); both require pinned-key consistency (`Ed25519` and `pq_key`). With a typed password, sign-in keys are offered only to already-pinned hosts, and acceptance requires passwordless confirmation, verified OPAQUE completion, or a previously pinned host key (otherwise failing as `wrong-device`). On the host side, a verified client `mygo_node_id` (falling back to the 9-digit legacy ID only for legacy controllers without `mygo_node_id`) identifies the controller in prompts, sessions, and `trusted_devices`. `host_hello` carries the host's source URL for AGPL-3.0 §13 compliance.

## Post-quantum encryption

Peers announcing `pq-kem` and `pq-identity` add a hybrid post-quantum layer with zero extra round trips:

- **ML-KEM-1024 key exchange (`pq-kem`)**: Frame 2's `host_hello` includes a fresh per-connection ML-KEM-1024 encapsulation key (`pq_kem: {alg: "ml-kem-1024", ek}`). Frame 3 wraps `client_hello` in `{protocol, pq_kem: {alg, ct}, pq_sealed}`, sealing `client_hello` with ChaCha20-Poly1305 under an HKDF-SHA256 key derived from the KEM shared secret, `h2`, and `ct`. After the handshake, every plaintext is double-sealed: first by ChaCha20-Poly1305 using per-direction counter-nonce keys derived from the KEM secret and final Noise handshake hash (`kyokai/pq-transport/c2h/v1` and `…/h2c/v1`), then by Noise (maximum inner plaintext 65,503 bytes). OPAQUE binds to `HKDF(handshake_hash, kem_secret)`.
- **ML-DSA-65 device signatures (`pq-identity`)**: Both hellos include `pq_device_key` and `pq_signature` (signing `kyokai/pq-static/v1`, the Noise static key, the Ed25519 device key, and `ek` on frame 2 / `ct` on frame 3). Both sides pin the peer's ML-DSA-65 key alongside Ed25519 and refuse later sessions lacking it or presenting a different key.
- **Policy**: When **Require post-quantum encryption** is active, classical-only peers are refused (`pq-required` / `denied`).

## Password authentication

OPAQUE (`opaque-ke` 4: Ristretto255, TripleDH + SHA-512, Argon2id) runs inside the encrypted channel using the host's device key as server identifier and the handshake hash (plus KEM secret when hybrid PQ is active) as context. Controllers submit credential requests for both slots (temporary and permanent).

| Frame | Direction | Message |
|---|---|---|
| 4 | host → controller | `challenge`: one OPAQUE response per slot (unset slots return synthetic fake responses so configured slots remain indistinguishable) |
| 5 | controller → host | `login`: the matched slot and OPAQUE finalization plus controller `about`, or empty slot if neither opened |
| 6 | host → controller | `verdict`: accepted (`granted` permissions, optional `resume` token, host `about`, `via`: `key`/`password`/`confirmation`/`resume`, optional `media_key` for multi-stream QUIC/KCP, and optional `direct_endpoints` advertising the host's clean direct addresses strictly post-auth), or refused (`password`, `denied`, `timeout`, `busy`, `rate-limited`, `absent`, `service-down`, never carrying `direct_endpoints`) |

A passwordless `client_hello` skips frames 4–5 and delivers `verdict` as frame 4 after host confirmation (up to 60 s). On refusal, the host flushes `verdict` and waits up to 3 seconds for the controller to close so the refusal reason is not lost in transit.

## Key login

Toward hosts announcing `key-login`, `client_hello` may carry up to 8 `keys` proofs (`{key, signature}` signing `kyokai/key-login/v1 || h2 || host_device_key || controller_device_key`, where `h2` is the Noise handshake hash after frame 2). If an enabled authorized key verifies, frames 4–5 are skipped and `verdict` follows immediately (or after confirmation if extra permissions were requested); unknown/disabled keys fall through to password or confirmation; an invalid proof for an authorized key fails as `password`.

## Resuming

A dropped connection (not ended by `bye`) can resume for **60 seconds**: the controller redials immediately on drop, then every 3 seconds, presenting the single-use `resume` token from the latest `verdict`.

- Each resume token lives only in host memory, bound to controller Ed25519 key, ML-DSA-65 key, `ResumeKind` (session kind/service), and `GrantOrigin` (valid while live plus 60 s after drop; never issued if OS RNG fails).
- Explicit `bye`, host Disconnect, trusted-device removal, or session replacement voids the token immediately. Rotating a password, disabling/removing the admitting key, turning off **Connect without asking**, or narrowing password grants immediately invalidates affected automatic-grant tokens; manually confirmed sessions retain their grant unless the trusted device is removed or serving stops.
- A valid token replies directly to frame 3 with an accepting `verdict` (preserving permissions and issuing a fresh token) and replaces the prior session without counting against `busy`. If the host restarted and lost its in-memory tokens, the controller falls back seamlessly to key/password login without prompting unless admission originally required manual confirmation.
- Desktop input in flight is never replayed. With `move`-capable hosts, resuming sets `move: true` on `client_hello`.

## Session messages

Connected sessions exchange JSON `{"type": …}` messages alongside binary frames:
- **Keepalive and shutdown**: `ping` / `pong` every 5 s (plus proactive liveness pings after 500 ms without a confirmed round trip on QUIC/KCP or 1 s on single-stream TCP; [networking.md](networking.md#switching-paths)), and `bye` (the closing side waits up to 500 ms for peer close so it is not misclassified as a drop). A session silent for 15 s closes.
- **Outbound writer priority and ordering**: Desktop sessions hand plaintexts to a dedicated writer that selects (1) urgent messages first (input, audio, frame acknowledgements, cursor, delay probes/pongs—coalescing latest ACK/cursor/pong and bounding other urgent traffic at 32 MiB), (2) video chunks (`video-start` and `displays` stay ordered between old and new frames), and (3) one ordered bulk queue shared by clipboard text, clipboard images, file offers, and file data. A new clipboard copy never interleaves into an active multipart document, file cancellation follows its offer, and bulk pieces wait until fewer than 8 video/bulk plaintexts and under 128 KiB of video are queued. A newer local copy replaces one still waiting for queue room while an already-started document finishes cleanly; disabling sharing discards waiting copies.
- **Clipboard budgets**: Wire text is capped at 1 MiB UTF-8 (fitting within the 4 MiB JSON document cap), wire PNG images at 3 MiB (≤ 3840×2160), and file offers at 1,000 entries / 1 GiB. The [Android local API](architecture.md#local-api) enforces a 786,387-byte PNG limit on controller submissions prior to session framing.

## Media

- **Video chunks (`0x01`)**: `[0x01, frame u32, chunk_idx u16, chunk_cnt u16, flags u8 (bit 0 = keyframe), pts_us u64, payload]` (big-endian). Chunk size adapts to target bitrate (up to 65,503 B at high bitrate, 16 KiB at medium, 8 KiB below 4 Mbit/s to prevent audio/input head-of-line blocking). Newer frames drop incomplete older frames; frames above `MAX_FRAME_BYTES` (32 MiB − 64 B) are dropped; multi-stream reassembly shares a 48 MiB ceiling.
- **Codec and quality negotiation**: Controllers send `codecs` (`decode`, `i444`); hosts reply with `codec-offer` (mutual codecs in host order) and `video-start` (`codec`, `width`, `height`, `i444`, `encoder`, `hardware`, optional `placeholder` and `size`). Controllers select codecs (`codec`), quality (`quality`: `preset`, `fps`, `i444`, `size`, `custom`), audio (`audio`: `on`, 10 ms 48 kHz stereo Opus in `0x04` frames), `lock-after`, and `display` / `display-config` (`dynamic-display` resize or macOS Virtual Retina display). On resume, controllers resend `quality`, `codec`, `audio`, `lock-after`, and `displays-watch` before `codecs`.
- **Flow control and recovery**: On receiving the final chunk of a frame, the controller queues cumulative `received` (`frame`, or compact `0x0A`) before decoding; hosts pause when their in-flight window (`3..=48` frames per stream) is full. Skipped frame numbers or reassembly errors withhold dependent delta frames until a complete key frame arrives (frame numbers wrap from `u32::MAX` to `0`; timestamps do not dictate order). Switching between single and multiplexed video retires queued pictures and key-frame requests from the previous mode. Controllers send `key-frame` on demand (throttled to 1/s per stream) and `no-picture` (`for_ms`, `why`: `decode-error` / `waiting` / `stale`) after 5 s without display output; hosts hold duplicate requests while an unacknowledged key frame is already in flight.
- **Telemetry, cursor, input, and actions**: Hosts emit `test-delay` (echoed with `reply: true`, or compact `0x08`), `stats` (`delay_ms`, `fps`, `bitrate`, `encode_ms`, `frames`, `sent_bitrate`, `wire_bitrate`, `queue_ms`, `video`, plus optional transport/underlay telemetry), `cursor` (`x`, `y`, `visible`, or compact `0x09`), `displays`, and `actions` (`ctrl_alt_del`, `blocked`, `privacy`). Controllers send `input` events (including `sync` held-key reconciliation when `input-sync` is negotiated) and `action` (`lock`, `ctrl-alt-del`, `block`, `unblock`, `privacy-on`, `privacy-off`, `wake`).
- **Clipboard & files**: `clipboard` (`text`), `clipboard-image` (`png`), `clipboard-files` (`id`, `files`), `files-get`, `files-stop`, `files-cancel`, and `0x03` `[0x03, offer_id u64, data]` file stream packets.

## Multiple displays in one view

With `multi-display`, controllers send `displays-watch` (`indices`, up to 6 display indices; empty list returns to single display). Each display runs an independent stream: `video-start` includes `stream`, chunks use tag `0x06` (`[0x06, stream u8, …chunk header…]`), `received` / `key-frame` / `no-picture` carry `stream`, and `cursor` / pointer `input` carry `display`. One stalled stream never blocks sibling streams. Over the local API, multi-display frames travel as packet `17` (`[17, stream, flags, time u64, data]`).

## Tunnels

With `tunnel`, `client_hello` specifies `tunnel: "ssh" | "rdp" | "vnc"` and requests only its corresponding permission (`use-ssh`, `use-rdp`, `use-vnc`). Hosts admit the permission, dial loopback (`127.0.0.1` then `::1`, 3 s timeout, refusing as `service-down` on failure), and send `verdict` once connected. Stream bytes cross in `0x05` frames (and verified macOS VNC UDP media datagrams in `0x07` frames; [remote-services.md](remote-services.md)). Tunnels close after 60 s of silence or on `bye`.

When both peers announce `move`, tunnels are **resumable**: each side buffers up to 16 MiB of unconfirmed outbound stream bytes, acknowledges received totals via `got` (`n`) every 512 KiB or 250 ms (at least every 1 s), and retransmits unconfirmed bytes first upon resume. If a controller hears nothing for 3 s, it redials and resumes within 60 s while the host keeps the loopback service connection open seamlessly.

## NanoKVM sessions

With `nanokvm`, `client_hello` sets `nanokvm: true` and requests `use-nanokvm` alone. Hosts refuse with `service-down` if NanoKVM sharing is off or the serial port fails to open, and `busy` if another session is active. NanoKVM sessions issue no resume token, add `mjpeg` (Raw) to `codec-offer` on Linux/Windows hosts, support `ctrl-alt-del` and `wake` actions, and omit sound, clipboard, files, display lists, and host cursor messages.

## Status watchers

With `status`, `client_hello` sets `watch: true` and requests `see-status` alone. Hosts admit silently via password/key grants (never prompting; no resume token) and push `system` snapshots (`at`, `uptime_s`, `cpu`, `memory`, `gpu`, `disk`, `disk_io`, `net`, `battery`, `services`, `offers`, and optional `direct_endpoints`, where `[]` clears stale peer-shared `"auto"` routes when direct address access is turned off) every 2 s, or every 5 s while all active watchers request `{"type": "pace", "slow": true}`. Watchers close after 15 s of silence or immediately if `see-status` is revoked.

## Compatibility

Protocol version `10` remains stable; optional capabilities are declared in `features` on both hellos. Peers sending `features` ignore unknown message types, permission names, and session actions (while refusing a non-empty `want` containing only unknown permissions as `denied`). Peers outside protocol `10..=10` are refused as `incompatible`.

| Token | Capability |
|---|---|
| `key-login` | Sign-in with authorized keys ([identity-and-access.md](identity-and-access.md)) |
| `tunnel` | Loopback service tunnels (`ssh`, `rdp`, `vnc`) and `use-*` permissions |
| `status` | Quiet status watchers (`system`, `pace`, `see-status`) |
| `input-sync` | Held-key/button reconciliation (`sync` input event) |
| `wake` | Dedicated `wake` session action |
| `recovery` | Viewer `no-picture` notifications, `placeholder` reasons, and `stats.video` state |
| `nanokvm` | Sipeed NanoKVM USB sessions (`use-nanokvm`) |
| `resolution` | Stream resolution ceiling selection (`quality.size`, `video-start.size`) |
| `custom-quality` | Custom quality percentage (`10–2000%`) |
| `lock-after` | Lock Windows host automatically when session ends |
| `move` | Session path migration, resumable tunnels (`got`), and proactive route switching |
| `pq-kem` | Hybrid X25519 + ML-KEM-1024 handshake and double-sealed transport |
| `pq-identity` | ML-DSA-65 device signatures and anti-downgrade pinning |
| `multi-display` | Multi-stream `displays-watch`, `0x06` chunks, per-display cursor/pointer routing |
| `quic-v1` | Multi-stream QUIC (BBR + Control/Video/Bulk streams + RFC 9221 datagrams) with HKDF channel keys |
| `kcp-v1` | Pure-Rust KCP-Turbo ARQ multi-stream + datagram transport sharing UDP `47310` |
| `compact-ctrl` | Compact binary control frames (`0x08` RTT, `0x09` cursor, `0x0A` ACK) |
| `dynamic-display` | Dynamic host resolution switching and macOS Virtual Retina display (`display-config`) |
| `node-id` | Dual-signed 16-hex `4x4` `mygo_node_id` in `host_hello` and `client_hello` with automatic legacy 9-digit promotion ([identity-and-access.md](identity-and-access.md)) |

## Decoders

Every incoming frame is length-checked before allocation, decrypted before parsing, and deserialized into strongly typed Rust structures. Unknown feature-gated messages are ignored safely; malformed packets close the session without panicking. Randomized fuzz/property tests exercise truncated, misframed, and corrupted inputs on both handshake/transport boundaries and encrypted identity backups.
