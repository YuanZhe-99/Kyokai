# Security

## Secrets store

- `kyokai-core` keeps all secrets in a single JSON map encrypted with XChaCha20-Poly1305 (24-byte random nonce, associated data `kyokai/secrets/v1`) stored atomically in `secrets.bin`.
- The 32-byte master key is protected by the operating system's credential store:
  - **Windows**: DPAPI blob (`master.key`) scoped to the current user (or `LocalSystem` in helper modes).
  - **macOS**: Generic password in the login Keychain (service `com.yuanzhe.kyokai`, account `master-key` or `master-key.<profile>`), or in the System keychain for the privileged helper (deleted on `--purge`).
  - **Linux**: Secret Service default collection (GNOME Keyring / KWallet) over an encrypted session D-Bus channel (attributes `service=com.yuanzhe.kyokai`, `account=master-key[.<profile>]`). If the Linux desktop session is locked at startup, Kyokai skips blocking unlock prompts and starts with persistence `denied`, watching `org.freedesktop.secrets` (with a 15-second fallback poll) to reopen the store automatically once unlocked. The Linux privileged helper runs as `root` without a user Secret Service and seals its master key with `systemd-creds` (`master.cred`) so unattended reboots come online before desktop login.
  - **Android**: Master key backed by Android Keystore (`"kyokai-master"`).
- **Fail-safe persistence**: Without a working OS credential store, secrets stay strictly in memory for the current run and the UI warns that the Device ID will not persist. An existing `secrets.bin` that cannot be decrypted is never overwritten; Kyokai runs with a temporary identity until the user clicks **Unlock** (for a locked keyring/Keychain) or **Start over** (which archives the unreadable file as `secrets.bin.unreadable-<time>` before creating a fresh store).
- **Zeroization and directionality**: In-memory secrets are zeroized on drop and on `kyokai_stop`. Stored secrets include the device identity keys, saved EasyTier networks and secrets, the OPAQUE server key and permanent password record, trusted devices, known hosts, saved host passwords and service credentials, and sign-in keys. Passwords and network secrets travel strictly from GUI/CLI toward the engine, never back in status snapshots or logs. Private sign-in keys never leave `kyokai-core`: the engine performs Kyokai key-login proofs and owner-only SSH user-auth signatures in place.

## Clipboard

Clipboard sharing requires the `clipboard` permission and applies only to copies made after the session starts.

- **Credential copy protection**: Temporary passwords and displayed private keys cannot be copied through plain text selection; use their adjacent **Copy** button instead. Before writing either secret to the system clipboard, the GUI registers its digest with the current engine via `clipboard.mine` and waits for confirmation. A timeout, refusal, newer copy, or engine replacement cancels the pending write. Public keys remain selectable, and non-sensitive copy actions (such as Device IDs) continue to work offline.
- **Echo suppression**: Both engine and GUI remember the 8 most recent SHA-256 copy markers. On Windows, the engine checks native CRLF text and clipboard owner while the GUI tracks MyGo's LF text locally; other platforms compare native bytes. Deliberately copying an entry from the viewer's [clipboard history](remote-desktop.md#clipboard) omits `clipboard.mine` so it can be shared intentionally.
- **File copy safety**: Copying files requires the separate `files` permission. The receiver validates every relative path (rejecting absolute paths, `.`, `..`, reserved Windows characters or device names, and duplicate paths) and enforces limits of 1,000 entries and 1 GiB before writing anything. Senders skip symlinks and junctions and verify file identity (device/inode or volume/file index) while streaming. Receivers write exclusively into a fresh per-session directory (`Kyokai/<random>`, mode `0700` on Unix inside user cache, rejecting symlinks or foreign ownership), replacing the prior offer's folder once a new offer completes and deleting the session folder on disconnect. In Windows helper modes, file I/O impersonates the active console user; macOS and Linux helpers run as `root` and disable clipboard file sharing altogether.

## Remote services

Service tunnels forward to the host's loopback interface (`127.0.0.1` / `::1`) for SSH, Remote Desktop, or VNC ([remote-services.md](remote-services.md)). Because local services often grant implicit trust to loopback connections, each service has its own permission (`use-ssh`, `use-rdp`, `use-vnc`), disabled by default under password grants so the host user confirms explicitly unless opted in.

Inside a tunneled Remote Desktop or VNC session, the controller interacts with the host OS service rather than Kyokai's capture and input pipeline, so **Hide Kyokai from capture** does not apply there and the service's own authentication governs access. Saved service passwords live in the encrypted secrets store and are returned only by `credentials.get` to the engine owner or helper operator at sign-in time—never in status snapshots, logs, or to the `kyokai` group.

## Status watchers

Controllers holding an accepted password or key with `see-status` in the host's password grants may watch host telemetry (CPU, memory, disk, network rates, battery, uptime, and reachable service ports; [remote-desktop.md](remote-desktop.md)). Watchers cannot view the screen, inject input, or access files, never trigger confirmation dialogs, and do not keep the host awake. Disabling `see-status` in **Settings › Access** disconnects active watchers immediately. On the controller, status samples stay strictly in memory.

## Device identity

- **Unified `4x4` Device ID (`NodeID`)**: A deterministic 64-bit lookup identifier (`16` lowercase hex characters formatted as `e4a9 1c08 7b3d 2f10`) computed via `MyGo-Network/nodeid.LocalNodeID()` (`HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || parts...)[:8]` from OS installation fingerprints on Windows, macOS, and Linux—setting byte 7 to `1` if all zero, identical across user mode and the privileged helper; on Android, agreed across supported MyGo apps via `MyGoIdentityProvider` `Earliest-Timestamp Wins` consensus bound to `ANDROID_ID` and gated by `MyGoCertAllowlist` active-signer SHA-256 verification). Cryptographic keys are never derived from `NodeID`.
- **Ed25519 device key & legacy 9-digit compatibility ID**: Generated from the OS CSPRNG and stored in `secrets.bin`. The legacy 9-digit compatibility ID (`100 000 000–999 999 999`, displayed read-only in Settings for legacy controllers) is derived from the first 8 bytes of `SHA-256("kyokai/device-id/v1" || ed25519_pub)`. Both the `4x4` Device ID and the 9-digit legacy ID are lookup handles only; the full SHA-256 public key fingerprint and signed handshake bindings identify the device cryptographically.
- **ML-DSA-65 device key**: Generated alongside the Ed25519 key from a 32-byte seed (`device_pq_key`, included in encrypted identity backups). Its SHA-256 fingerprint appears beside the Ed25519 fingerprint on the Security page and in `kyokai status`.

## Post-quantum cryptography

Kyokai pairs classical cryptography with NIST FIPS 203 / FIPS 204 post-quantum algorithms in a hybrid design so security holds as long as either primitive remains unbroken:

| Layer | Classical | Post-quantum |
|---|---|---|
| Kyokai sessions | Noise XX (`X25519`, ChaCha20-Poly1305) | Hybrid **ML-KEM-1024** key exchange with double-sealed transport plaintexts ([protocol.md](protocol.md)) |
| Device identity | Ed25519 | **ML-DSA-65** device signature, pinned beside Ed25519 with anti-downgrade refusal ([identity-and-access.md](identity-and-access.md)) |
| Kyokai sign-in keys | Legacy stored Ed25519 only | **ML-DSA-65** (`kyokai-mldsa65`, sole format for new sign-in keys; exported as RFC 9881 PKCS#8 `PRIVATE KEY`) |
| Privileged helper bundles | Ed25519 (`bundle.sig`) | Optional **ML-DSA-65** (`bundle.pqsig`), required alongside Ed25519 when `release.pqpub` is embedded ([run-modes.md](run-modes.md#updates)) |
| Go HTTPS requests | X25519 | `X25519MLKEM768` (Go 1.27 default) |
| Built-in SSH client | `curve25519` | `mlkem768x25519-sha256` when supported by the server |

The engine reports `pq_fingerprint` and `require_pq` from the same core snapshot to both the Security page and `kyokai status`, while each session reports its negotiated `pq` and `pq_identity` flags independently. Classical-only sessions with peers lacking post-quantum support display a **Legacy encryption** indicator. Enabling **Require post-quantum encryption** (`require_pq`) rejects classical-only sessions in both directions. All ML-KEM shared secrets and derived keys are zeroized after use.

## Temporary password

8 characters chosen uniformly from the unambiguous 32-symbol alphabet `abcdefghijkmnpqrstuvwxyz23456789` (~40 bits of entropy) using the OS CSPRNG. It lives exclusively in `kyokai-core` memory, rotates on every engine start and on demand, and reaches the GUI only when explicitly revealed or copied (a random serial notifies the GUI of rotations without exposing the password).

## Logging

Logs record product versions, Device ID, persistence mode, capture/codec selection, system error codes, macOS privacy status, video recovery reasons, and crash/panic traces—never passwords, private keys, network secrets, peer-supplied text, or screen frames.

- `logs/engine.log` captures engine logs, core stderr, and Go crash traces.
- `logs/gui-crash.log` captures GUI stderr, panics, engine errors, and 10-second main-thread hang stacks.
- Helper modes also write `logs/agent.log` (Windows) or forward agent logs into `helper.log` / `engine.log` (macOS/Linux).
- Every log file is capped in place at **10 MiB** by trimming oldest lines.
- `logs.read` returns the latest 1 MiB per file exclusively to the engine owner or helper operator (never to the `kyokai` group, never in Protected mode, and disabled under **No logs**).
- From EasyTier's internal diagnostics, only expired-peer route eviction notices (`remove_peer from synced_route_info`) are logged to aid one-way route troubleshooting ([networking.md](networking.md)).

### No logs

Turning on **Settings › Security & privacy › No logs** (off by default, requires confirmation) minimizes local traces across the GUI, engine, and helper (`logs.set`):

- Writes a `no-logs` marker in the state directory so processes skip log creation, disable crash output, and redirect stderr to the null device.
- Deletes existing `logs/` directories and `helper.log`.
- Moves trusted devices and known hosts out of `secrets.bin` into memory only (`access.history`), clearing them on engine shutdown (after restart, Recent starts empty and key-change history resets). Saved passwords, local aliases, and per-device viewer settings remain intact. OS-level crash reporters (macOS DiagnosticReports, Windows Error Reporting) operate outside Kyokai's control.

## Local API

- **User mode**: Only the engine's own OS user is authorized via kernel peer credentials. Socket directories and parent directories up to the runtime root must not be symlinks, foreign-owned, or writable by other users. Listeners only replace an unowned stale socket after a refused connect and never overwrite ordinary files.
- **Privileged helper**: The socket is reachable by local users, but the helper authorizes only `SYSTEM`/`root`, the recorded installing operator, and members of a local `kyokai` group (never a domain group of that name); unrelated administrators are also refused. On Windows, the server verifies process creation time on the same handle (preventing PID reuse), queries token SID, elevation, and integrity level (requiring at least Medium integrity, rejecting Restricted tokens, AppContainers, deny-only groups, and incomplete checks; normal operators need no elevation). On Linux, authorization relies strictly on `SO_PEERCRED` and `SO_PEERGROUPS` without post-hoc PID lookups.
- **Client verification & helper directories**: The GUI and `kyokai` CLI verify that a helper socket's peer is `SYSTEM` or `root` (`localapi.RequireServer`) before sending any request or secret. Helper binary and state directories must be owned exclusively by `root` or `SYSTEM`/`Administrators` with protected ACLs/permissions and no symlinks or junctions.
- **Scope & limits**: Owner/operator-only requests (signing, reading saved service passwords, reading logs, exporting/importing/clearing/resetting identity or secrets, uninstalling the helper, and shutting down) are denied to the `kyokai` group. Protected mode restricts both control calls and streams (`session.media`, `tunnel.open`). Connections enforce a 10-second request timeout, up to 256 concurrent connections, 64 streams, 16 media streams, and inbound packet limits of 8 MiB (128 KiB for tunnels).

## Threat model

| Asset | Threat | Mitigation |
|---|---|---|
| Remote session | Network member or relay impersonating a host, eavesdropping, or tampering | End-to-end Noise XX + hybrid ML-KEM-1024 over EasyTier or TCP; ephemeral static keys signed by Ed25519 + ML-DSA-65 device keys; first-use host key pinning with anti-downgrade refusal |
| Host passwords | Online or offline password guessing | OPAQUE (zero offline guessing from wire traffic), per-source and per-device-key rate limiting with global backoff sparing pinned keys, host confirmation for permissions beyond password grants |
| Session permissions | Controller exceeding granted authority | Host enforces every message against granted session permissions; permissions never imply each other; network membership grants nothing |
| Message & token replay | Replaying input, commands, or logins | Noise/PQ transport nonces; single-use resume tokens bound to device key, PQ key, session kind/service, and grant origin (valid for 60 s after drop, never issued if OS RNG fails); desktop input never replayed |
| Revoked devices or credentials | Resuming a revoked session | Removing a trusted device ends live sessions and drops resume tokens; rotating passwords, disabling/removing authorized keys, disabling Connect without asking, or tightening password grants invalidates affected automatic-grant resume tokens immediately |
| Tunneled local services | Unauthorized reach into services trusting localhost | Independent opt-in permission per service (off by default); host controls target TCP port; macOS VNC UDP media activates only after observing `RFB 003.889\n` and verifying Apple media daemon socket ownership; bounded buffers; saved passwords restricted to owner/operator |
| Sign-in keys | Proof replay or private key leakage | Proofs sign the post-frame-2 Noise handshake hash and both device keys; private keys stay in `kyokai-core`; `keys.sign` enforces RFC 4252 SSH user-auth format and owner/operator scope; new Kyokai keys are ML-DSA-65 only |
| Local API & helper | Another local user driving the engine or swapping helper binaries | Kernel peer credentials (`operator` + local `kyokai` group only); administrator-owned binary/state directories; signed bundle or Apple code-signature verification read once before staging |
| App Network Assistant IPC | Untrusted local process spoofing the bridge, reading network secrets, or bypassing host admission | Strictly isolated from EasyTier MyGo's privileged `ctl.sock` with zero secret exposure (`PublicNetID` computed via one-way `SHA-256("mygo-netkey-pub\x00" \|\| netkey)[:16]`—16 bytes / 32 lowercase hex characters—inside `kyokai-core`); Android `BridgeService` and `MyGoIdentityProvider` enforce `GET_SIGNING_CERTIFICATES` active-signer SHA-256 allowlists (`hasMultipleSigners` rejected); every Assistant-routed connection runs full Noise XX + ML-KEM-1024 authentication and per-permission admission |
| Session agent | Impersonating the agent/helper or feeding untrusted media to a privileged process | Random first-instance SYSTEM-only named pipes (Windows) or root-owned Unix socket with executable/seat-UID verification; privileged helper never decodes remote video, audio, or clipboard images |
| Clipboard files | Path traversal, overwrites, disk exhaustion, or privileged reads | Separate `files` permission; strict relative path validation; 1,000-entry / 1 GiB limits; per-session directory deleted on close; Windows helper impersonates console user; macOS/Linux root helpers disable file sharing |
| Host user agency | Remote input block or Privacy mode locking out the local user | Both require `control-input`, end automatically on disconnect, and cancel immediately via `Ctrl+Alt+Shift+Esc` or `Ctrl+Alt+Del` |

Out of scope: malware executing as the same OS user (which already has full desktop access) and physical access at an unlocked desktop.

## Known limitations

- **Official EasyTier core runtime config**: When using an optional downloaded official EasyTier binary instead of the embedded node ([networking.md](networking.md#official-easytier-core)), Kyokai writes an owner-only temporary configuration file containing the network secret while starting `easytier-core` and removes it once the node responds (or on next startup after a crash). Official releases are verified against GitHub's published SHA-256 digest (upstream EasyTier does not publish detached signatures) and run under the engine's account. Because official-core inbound sessions arrive via `127.0.0.1`, unpinned devices share one loopback rate-limit bucket while pinned devices remain rate-limited independently by device key.
- **Missing or locked OS credential store**: Without an unlocked OS credential store, identity and secrets are not persisted across restarts.
- **Unlocked desktop visibility**: Anyone seated at an unlocked desktop can reveal the temporary password in the main window (the tray menu and quick panel never show passwords).
- **Automatic password grants**: Any device holding an accepted password receives all permissions enabled under **With a correct password** without confirmation while **Connect without asking** is enabled; tighten those tiles, rotate the password, or disable **Connect without asking** to require manual approval.
