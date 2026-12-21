# Identity and access

This document describes how Kyokai authenticates connecting devices, authorizes permissions, pins cryptographic identities, enforces post-quantum and Protected mode policies, and rate-limits failed logins. See [protocol.md](protocol.md) for wire framing and [security.md](security.md) for the encrypted secrets store.

## Passwords

| Slot | Lifetime | Storage of OPAQUE record |
|---|---|---|
| **Temporary** | Rotated on every engine start and on demand | Core memory only |
| **Permanent** | Set and removable by the host user | Encrypted secrets store (`secrets.bin`) |

The host never stores or receives plaintext passwords—only OPAQUE server records derived with a persistent `ServerSetup` key kept in `secrets.bin`. Connecting devices cannot tell which password slots are configured.

## Saved passwords

Controllers can save a host's password (**Remember password** / `session.connect` `remember`) once a login succeeds. Saved passwords live encrypted under `saved_password.<Device ID>` in `secrets.bin` and are never displayed or returned over the local API; status reports only boolean presence flags (`saved_password` and `recent[].saved`). Supplying an empty password uses the saved one automatically, and if the host rejects a saved password, the controller forgets it. Other saved host sign-ins (admitted key and SSH/RDP/VNC credentials; [remote-services.md](remote-services.md)) live under `saved.<Device ID>`; **Forget** (`password.forget_saved`) and removing the device clear them together.

## Keys

Post-quantum **ML-DSA-65** keys (`kyokai-mldsa65`) authenticate to Kyokai without a password ([protocol.md](protocol.md)). Generating, importing, or authorizing new Ed25519 keys is disabled; any previously stored legacy Ed25519 keys remain usable for Kyokai sign-in and SSH until removed.

- **Keys that can connect (host side)**: Up to 32 authorized keys stored in `authorized_keys` (`kyokai-mldsa65 AAAA… comment`), each recording a display name, creation time, last sign-in time, and an `off` toggle (`authorized.list`, `authorized.add`, `authorized.set`, `authorized.remove`). New `ssh-ed25519` or unsupported key lines are rejected. Disabling or removing an authorized key immediately invalidates all automatic-grant resume tokens issued under it.
- **This device's keys (controller side)**: Up to 16 keys in `login_keys`. ML-DSA-65 keys sign in to Kyokai only; RSA (≥ 2048 bits), ECDSA P-256/P-384, and any pre-existing legacy Ed25519 keys sign in to SSH servers via the built-in client. Private key material (32-byte ML-DSA-65 seed or PKCS#8 DER) passes to the engine once via `keys.add` and never leaves `kyokai-core`; `keys.list` returns only metadata and public key lines, keyed by the first 16 hex digits of the public key's SHA-256.
- **Selection and fallback**: Controllers offer up to 8 eligible keys to hosts announcing `key-login` (ML-DSA-65 keys only to hosts announcing `pq-identity`, ordered with the last admitted key first, ahead of any legacy Ed25519 keys). Hosts admit using the first enabled authorized key whose proof verifies. Unknown or disabled keys are ignored without counting as failed logins (falling back to password or confirmation); an invalid proof for an authorized key counts as a failed login.
- **Scope**: An admitted sign-in key behaves like the permanent password for admission (including unattended access), granting password grants while **Connect without asking** is on and prompting the host user for extra permissions (displaying the key's name). Sign-in keys cannot disable Protected mode.
- **SSH signing boundary**: `keys.sign` (`{key_id, algorithm, data}`) signs only RFC 4252 §7 SSH public-key user-auth payloads matching the key's algorithm (`rsa-sha2-256`, `rsa-sha2-512`, `ecdsa-sha2-nistp256`, `ecdsa-sha2-nistp384`, or legacy `ssh-ed25519`), restricted exclusively to the engine owner or helper operator.

## Permissions

Every permission is independent and never implies another; EasyTier network membership grants none of them:

| Permission | Grants |
|---|---|
| `view-screen` | View the host's display(s) |
| `control-input` | Send mouse, keyboard, wake, display-resize, and Windows session actions |
| `clipboard` | Exchange clipboard text and images |
| `files` | Transfer files and folders over the clipboard (independent of `clipboard`) |
| `hear-sound` | Receive host audio (independent of `view-screen`) |
| `see-status` | Quietly watch live host CPU/memory/GPU/disk/network/battery telemetry |
| `use-ssh`, `use-rdp`, `use-vnc` | Open an encrypted loopback tunnel to the host's SSH, RDP, or VNC service |
| `use-nanokvm` | Operate the computer wired to the host's Sipeed NanoKVM USB |

Unknown permission names from newer peers are ignored on deserialization; a non-empty request whose permissions are all unknown is refused as `denied`. Revoking a trusted device immediately terminates its live host sessions and voids its resume tokens.

## Admission

| Controller presents | Host response |
|---|---|
| Accepted password requesting only enabled password grants | Admits immediately while **Connect without asking** is on |
| Accepted password requesting additional permissions | Prompts the host user |
| Accepted password with a new device key claiming an already trusted Device ID | Prompts the host user with a key-change warning |
| Valid proof for an enabled authorized key requesting only password grants | Admits immediately while **Connect without asking** is on |
| Invalid proof for an authorized key | Refuses as wrong password (`password`) |
| Only unknown or disabled keys | Ignores keys and continues with password or confirmation |
| Status watch (`see-status`) with valid password/key within grants | Admits quietly while **Connect without asking** is on; never prompts (`denied` otherwise) |
| Request without a password | Prompts the host user (denial or timeout counts as a failed login) |
| Permanent password or authorized key with nobody at the computer | Admits within password grants (see [Unattended access](#unattended-access)) |
| Password for a disabled slot | Refuses as wrong password (`password`) |

**Settings › Access** controls `password_mode` (`temporary`, `permanent`, `both`, or `none`; default `both`), **Connect without asking** (default on), and per-permission **With a correct password** grants (default: `view-screen`, `control-input`, `clipboard`, `files`, `hear-sound`, and `see-status` on; `use-ssh`, `use-rdp`, `use-vnc`, and `use-nanokvm` off). `password_grants_known` tracks which permissions have been explicitly stored so newly introduced permissions receive safe defaults on upgrade.

## Host confirmation

When confirmation is required, the host displays the controller's friendly name, Device ID, whether its key is known (or flagged as a new key claiming a trusted Device ID), whether a password or named sign-in key was verified, the requested permissions, and any requested service tunnel. The host user toggles individual permissions and clicks **Allow** or **Deny** within **60 seconds** (silence denies). At most 1 confirmation may be open per controller key and 4 in total; additional requests receive `busy`.

## Pinned keys

- **Trusted devices (host side)**: Accepting a controller records its Ed25519 device key, Device ID, first/last connection timestamps, and last granted permissions. A known Device ID arriving with a different key is explicitly flagged.
- **Known hosts (controller side)**: The first accepted session pins the host's Ed25519 device key for its Device ID; subsequent sessions presenting a different key are refused until the user explicitly chooses **Forget old identity**. Accepted sessions also record the dialed address as a host route ([networking.md](networking.md#routes)) and the host's advertised `features` list. The 8 most recent hosts appear on Home. Removing a device clears its pinned key, saved sign-ins, and session history.
- **Post-quantum pinning**: With `pq-identity`, both sides pin the peer's ML-DSA-65 key (`pq_key`) alongside its Ed25519 key on first observation. A pinned peer returning without `pq_key` or with a different key is refused as a changed key, preventing downgrade attacks.
- **No logs**: Under **No logs** ([security.md](security.md)), trusted devices and known hosts stay in memory only and reset on restart.

## Post-quantum policy

**Settings › Security & privacy › Require post-quantum encryption** (off by default, `require_pq` in `secrets.bin`, CLI `kyokai access -require-pq true|false`) requires both hybrid ML-KEM-1024 key exchange and verified ML-DSA-65 device signatures. If either is missing, the controller aborts before login and the host replies `denied`, recording `pq-required`. When off, classical peers remain compatible (subject to pinned keys) and display a **Legacy encryption** indicator. The policy migrates with `secrets.bin`.

## Friendly names

Each device has a friendly name (up to 64 characters, defaulting to the computer's OS name, stored in `device.json`), paired with hardware maker/model and OS metadata (`About`).

- Toward **pinned** hosts, a controller asking without a password or offering a sign-in key sends full `About` in encrypted `client_hello`; toward **unpinned** hosts, `client_hello` sends only the friendly name (`About::name_only`), withholding hardware/OS metadata until authentication succeeds.
- For password-only logins, full `About` travels in `login` once a slot unlocks; hosts return `About` in an accepting `verdict`.
- EasyTier hostnames remain `Kyokai-<Device ID>`. Enabling **Show in my networks** (`publish` in `device.json`, off by default) includes the friendly name alone (no hardware or OS fields) in `host_hello`, allowing joined peers to read verified names in memory (`net::Names`, refreshed every 5 minutes) before connecting.
- Received metadata is sanitized (control characters and bidi overrides stripped, fields truncated to 64 characters) and always displayed beside—never instead of—the Device ID. Users can also set local-only display aliases in `gui.json` (**Rename…**).

## Protected mode

**Settings › Security & privacy › Protected mode** (off by default) locks settings changes and outgoing connections behind the permanent password while keeping incoming connection confirmations and Disconnect controls available to the local user.

- Requires a permanent password to enable (and prevents removing it while active).
- Disabling verifies the permanent password locally by running both ends of an OPAQUE exchange against the permanent record (`Slots::check_permanent`; the temporary password is not accepted).
- Persists in `secrets.bin` across restarts and run-mode migrations, and is enforced at the local API boundary (so `kyokai` CLI requests are equally restricted to `protectedAllows`).

## Identity backup, restore and reset

An identity backup exports the Ed25519 and ML-DSA-65 device keys, OPAQUE server key and permanent password record, trusted devices, and known hosts as JSON encrypted with XChaCha20-Poly1305 under an Argon2id key (64 MiB, 3 passes) derived from a user passphrase of at least 10 characters. Restoring validates and decrypts the entire document before writing; resetting discards those records and generates a fresh Device ID. Both immediately rebuild the core, ending live sessions and reconnecting networks. EasyTier network settings are not included in identity backups.

## Unattended access

When nobody is attached to the GUI—specifically in **Background service** mode without an attached GUI—only the **permanent password** or an **enabled authorized sign-in key** can admit connections (while **Connect without asking** is on, limited to enabled password grants). Temporary passwords, passwordless requests, and unpinned key changes require a human and are rejected immediately with `absent`.

Host serving posture follows the active run mode ([run-modes.md](run-modes.md)):
- **No privileges** or helper with an attached GUI: serves all configured authentication paths.
- **Background service** without a GUI: serves permanent password and authorized keys only (`unattended`).
- **Follow Kyokai** without a GUI: serves nobody (`none`) and ends active host sessions.

## Rate limits

| Limit | Value |
|---|---|
| Failed logins per source address / controller device key | 5 failures within 10 minutes blocks that source address or device key for 10 minutes (denied/timed-out passwordless requests and post-challenge drops count; up to 1,024 addresses and 1,024 keys tracked without evicting active blocks) |
| Global failed-login backoff | More than 20 failures in 1 minute imposes a 30-second backoff on unpinned controllers; pinned device keys skip the global wait (and on shared loopback from an official EasyTier core, unblocked pinned keys are isolated from another device's loopback failures while still limited on their own key) |
| Concurrent handshakes / logins | 16 maximum; excess connections are dropped |
| Active desktop sessions on a host | 4 maximum; excess requests receive `busy` |
| Active service tunnels on a host | 8 maximum (separate from desktop sessions); excess requests receive `busy` |
| Active status watchers on a host | 16 maximum (separate from desktop and tunnel sessions); excess requests receive `busy` |
| Pending host confirmations | 4 maximum (1 per controller key); excess requests receive `busy` |

The embedded EasyTier backend tracks source counters per `(network, source virtual IP)` as well as by authenticated controller device key (connections by address use their own scope). Official EasyTier cores forward inbound sessions over `127.0.0.1`, sharing one loopback source counter for unpinned peers while enforcing independent per-key limits for pinned devices ([networking.md](networking.md)).
