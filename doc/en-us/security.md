# Security

## Secrets store

- The core keeps every secret in one JSON map encrypted with XChaCha20-Poly1305 (24-byte random
  nonce, associated data `kyokai/secrets/v1`) in `secrets.bin`, written atomically.
- The 32-byte master key comes from the operating system: on Windows a DPAPI blob for the current
  user (`master.key`), on macOS a generic password in the login Keychain (service
  `com.yuanzhe.kyokai`, account `master-key` or `master-key.<profile>`; the macOS helper, as root,
  in the System keychain, deleted with its state), on Linux an item in the Secret Service's default
  collection (GNOME Keyring, KWallet; attributes `service` `com.yuanzhe.kyokai` and `account` as
  on macOS), reached over the session D-Bus with an encrypted session; dismissing the keyring's
  unlock prompt counts as refused, as a denied Keychain does; the Linux helper, as root, which has
  no Secret Service, seals the key with `systemd-creds` in its state folder (`master.cred`).
- Without a working OS store nothing is persisted: secrets live in memory for that run and the
  interface says the Device ID will change. A store that exists but cannot be decrypted is never
  overwritten; that run uses a temporary identity and says so, and Start over moves it aside
  (`secrets.bin.unreadable-<time>`, kept) for a new store and identity kept from then on. On macOS a new Keychain item is
  created only when there is none: when the user denies access to the existing one, nothing is
  replaced, the run keeps secrets in memory (persistence `denied`), and Allow on the Keychain row of
  the permissions card opens the store again — macOS asks again — and rebuilds the core on it.
- Secrets are zeroized when dropped; `kyokai_stop` drops them all.
- The store holds the device key, the networks kept with their network secrets
  ([networking.md](networking.md)), the OPAQUE server key and the permanent password's record, the
  trusted devices, the known hosts, the hosts' saved passwords and what else is saved for them (their
  services' sign-ins, [remote-services.md](remote-services.md)), the
  sign-in keys (this device's, private parts included, and those that can connect to it)
  ([identity-and-access.md](identity-and-access.md)) and the AI
  providers' API keys. The local API carries the network secret only from the GUI (or
  `ctl`) to the engine, never back; `ctl` reads it from the environment, not the command line. The same
  holds for the permanent password and the password typed to connect (`KYOKAI_PERMANENT_PASSWORD`,
  `KYOKAI_PASSWORD`); the core keeps a typed password in memory only until that session ends and then zeroizes it.
  A provider key travels the same way (`KYOKAI_AI_KEY` for `ctl ai-key`) and is never returned.
  A sign-in key's private part goes only from the GUI to the engine (`keys.add`) and never leaves the
  core again: the engine signs with it — a Kyokai key login, or an SSH user-auth request for the
  engine's owner — and never returns it.

## Clipboard

Sharing needs the `clipboard` permission, starts with copies made after the session began and
never offers text that Kyokai itself copied ([computer-use.md](computer-use.md)): on Windows by the
clipboard's owner, and on every system by its SHA-256, which the GUI records with the engine
(`clipboard.mine`) before each copy of its own, the last 8 kept.

Files need the separate `files` permission. The receiving side checks every offered path (no
absolute paths, `..`, reserved characters or device names, no duplicates) and the limits (1000
entries, 1 GiB) before anything is written, writes only inside a folder created for the session
with names it creates new (never overwriting), and deletes that folder when the session ends.
The sender never follows links or junctions, and reads a file only while it is still the one it
listed (its device and inode, or volume and file index). The receiving folder is the user's own:
`Kyokai/<session>` made 0700 in the user's cache folder on Linux (`$XDG_CACHE_HOME`, else `~/.cache`) and macOS (a link or
someone else's folder there is refused), and a newer offer received whole replaces the previous
one's folder. In the helper modes on Windows the files are read and written while impersonating
the console's signed-in user, so a path put on the clipboard grants nothing that user could not
read; the macOS and Linux helpers, which run as root, send and receive no files at all.

## Remote services

A tunnel reaches the host's own SSH, Remote Desktop or VNC on its loopback
([remote-services.md](remote-services.md)). Those services trust that address as the host's own: one
that treats local connections specially grants it to every controller admitted for it, so each
service is a permission of its own, off by default, which asks the host's user. Inside a Remote
Desktop or VNC session the controller works through the service, not Kyokai's capture and input:
Hide Kyokai from capture and the guard on Kyokai's windows do not apply there, and the service's
own sign-in decides what it may do. Saved service passwords are narrowed like the keys: kept in the
engine's store, returned only by `credentials.get` to the owner or the operator for a client
signing in right then, never in the status, a log or another device.

## Status watchers

A device that holds a password or a key within the password grants may watch this computer's
status ([computer-use.md](computer-use.md), "Host status"): its load, memory, disk, network rates,
battery, uptime and which of its remote services listen — nothing on the screen, no input, no
files. Watchers are never asked about, so the host's user turns `see-status` off in the password
grants to keep everyone out, and Access lists who watches now. On the controller the samples
stay in memory, and only for the hosts its GUI shows while its main window is open.

## AI tasks

- The model runs on the host's provider account: each source's key goes only to that source, over
  HTTPS (plain HTTP is allowed only to a server on this computer, which is never sent a key);
  changing a source's address or protocol deletes its key,
  and never into a log, an error, the status, the history or another device.
- Screenshots exist in memory for the task's conversation and go only to the chosen provider; the
  history (`ai-tasks.json`) keeps instructions, the model's text and the actions, never a picture.
  Kyokai's own windows are excluded from capture (`SetContentProtection`), so the AI sessions and
  approvals never reach the model. The host user can turn this off in Security (Privacy, "Hide
  Kyokai from screen capture", on by default) to see and change Kyokai through another
  remote-desktop tool, or through Kyokai itself, on an unattended computer (turning it off asks
  first); the windows then appear in every capture, including Kyokai's own video and the AI's
  screenshots, and a person's input from a session with `control-input` reaches them too — the
  host's AI never, and nobody while a controller waits for the host user's answer or the AI for
  an approval, so no one answers those in the host user's place. The GUI tells the engine with
  `input.kyokai`; an engine of an older version refuses it and keeps them guarded.
- The model's proposals are only input: every action is parsed, bounds-checked against the latest
  screenshot and executed by the host's own executor; the approval policy decides from facts the
  system gives about the action's target, never from the model ([computer-use.md](computer-use.md#approvals)); nothing runs commands or code, and nothing
  the AI does is injected into a Kyokai window, whatever the host user lets people do (pointer input
  by the window under it, keys by the focused window).
- Local input, pause, cancel and the emergency stop revoke the task's input lease at once; a
  response that arrives afterwards never acts ([computer-use.md](computer-use.md)).
- A controller's task runs with the host's key under the host's approval policy; the controller
  needs `run-ai-task` to start or steer and `approve-ai-action` to approve; the host keeps one AI
  record, so any such controller steers the host's task, whoever started it. The host's user sees every task and can pause, stop or approve any of them.

## Device identity

- An Ed25519 signing key, created with the OS random source and kept in the secrets store.
- The Device ID is derived from the public key: SHA-256 over `kyokai/device-id/v1` and the key, its
  first 8 bytes as a number, reduced into 100 000 000–999 999 999. It locates a device; it never
  proves one. The fingerprint (SHA-256 of the public key) is the full identity.
- From 0.8.4 an ML-DSA-65 key (FIPS 204) beside it, created the same way from a 32-byte seed kept
  in the secrets store (`device_pq_key`) and in identity backups; the Device ID still comes from the
  Ed25519 key alone, so it does not change. Its fingerprint (SHA-256 of the ML-DSA-65 public key)
  shows in Security next to the Ed25519 one.

## Post-quantum cryptography

Kyokai follows the migration to post-quantum algorithms (NIST FIPS 203 and 204, CNSA 2.0), so that
traffic recorded today cannot be decrypted by a future quantum computer and signatures cannot be
forged by one. Each part is hybrid: it stays as strong as the classical algorithm even if the new
one were broken.

| Where | Classical | Post-quantum added |
|---|---|---|
| Sessions between Kyokai devices | Noise XX with X25519 | ML-KEM-1024, both layers sealing every plaintext ([protocol.md](protocol.md), "Post-quantum encryption") |
| Device identity | Ed25519 | ML-DSA-65, pinned beside the device key ([identity-and-access.md](identity-and-access.md)) |
| Sign-in keys | Ed25519 | ML-DSA-65 keys (`kyokai-mldsa65`) |
| Helper bundles | Ed25519 (`bundle.sig`) | ML-DSA-65 (`bundle.pqsig`), both required once the build embeds its release key ([run-modes.md](run-modes.md), "Updates") |
| HTTPS from the Rust core (AI providers) | X25519 | `X25519MLKEM768` (TLS 1.3, `rustls`), offered first |
| HTTPS from Go and the sidecar | X25519 | `X25519MLKEM768`, the default of Go 1.27 and Bun 1.4 |
| The built-in SSH client | curve25519 | `mlkem768x25519-sha256` where the server offers it |

A session with a peer that has no post-quantum support still works, encrypted classically; the
viewer then shows **Legacy encryption** and its tooltip says why. Security, **Require post-quantum
encryption** (off by default, `require_pq` in the secrets store) requires both hybrid ML-KEM-1024
(`pq-kem`) and ML-DSA-65 (`pq-identity`) authentication and refuses classical-only sessions in both
directions. Generated unencrypted ML-DSA-65 sign-in keys export in standard IETF RFC 9881 PKCS#8
`PRIVATE KEY` form (`OID 2.16.840.1.101.3.4.3.18`, `both`), write a companion `.pub` file on save,
and remain backward-compatible with legacy `KYOKAI [ENCRYPTED] ML-DSA-65 PRIVATE KEY` files.
Shared secrets and keys derived from ML-KEM are zeroized after use; the ML-DSA-65
seed never leaves the secrets store except inside an encrypted identity backup.

## Temporary password

8 symbols from `abcdefghijkmnpqrstuvwxyz23456789` (no 0, 1, l, o), about 40 bits, from the OS
random source. It exists only in the core's memory, is new on every start and on request, and
reaches the GUI only when the user shows or copies it; a random serial tells the GUI it changed
without revealing it.

## Logging

Logs record versions, the Device ID and how secrets are kept — never a password, key or secret.
The engine writes `logs/engine.log` in the state directory and, while logs are on, points its
stderr there; the GUI points its own at `logs/gui-crash.log`. Audited on 2026-10-17 and again on
2026-10-19: the engine logs its start (version, Device ID, how secrets are kept) and why it stops
(lifeline or parent gone); the core logs, through stderr, how each stream captures and encodes
(the capture method, the codec, the encoder and whether it runs in hardware), why video or sound
did not open (with the system's error), and on a Mac host the privacy permissions it has — never a
password, key, address or Device ID; a panic in the core is recorded with its thread, place and
backtrace; a provider's error carries its status and message, never the key. A Go crash trace (in
`engine.log`, and `gui-crash.log` for the GUI, which also notes an engine that ended with an
error and every goroutine's stack when its main thread has not answered for 10 seconds) holds the stack and the runtime's message, which never include secrets. The macOS helper's
launchd job sends its stderr to `helper.log` in its state directory until the engine points it at
`engine.log`. The Windows helper's session agent writes its own stderr, the core's lines about capture and
the desktop it follows, to `logs/agent.log` in the helper's state directory; the macOS agent sends
the same lines (and its panics) to the helper over their link, which writes them to its own log.
The video's recovery logs each step with why (one of its known reasons: a peer's own text never
reaches a log) and what the stream had sent, and the viewer one
line per stretch without a picture — counts and states, never a picture. The helper's logs need
administrator rights to open; `logs.read` returns the logs of the engine's state directory (each
cut to its newest megabyte) to the engine's owner or the helper's operator only, never to the
`kyokai` group, nor in protected mode, and nothing while No logs is on. Each log file (`engine.log`, `agent.log`, `gui-crash.log`, `helper.log`) is capped at 10 MiB in place by trimming oldest lines when exceeded. Of EasyTier's own records the core keeps one only: a node forgetting a peer's routes, with that peer's EasyTier id ([networking.md](networking.md), "One-way routes").

### No logs

Security, Privacy, **No logs** (off by default; turning it on asks first, warning that afterwards
nobody can tell who connected or whom this device connected to) keeps as little as possible on
the computer. The GUI and its engine (the user engine or the helper, told on every attach and
change with `logs.set`) then:

- write no log and no crash trace: a `no-logs` marker in the state directory keeps every process
  started there from opening its log, the crash output is switched off, and stderr goes to the
  null device (launchd would keep it in `helper.log`);
- delete the logs already written: the `logs` folder and `helper.log` (launchd creates an empty one
  at each helper start, which the helper deletes);
- keep the connection history only in memory (`access.history`): trusted devices and known hosts
  move out of the secrets store and are gone when the engine stops, so after a restart a known
  Device ID with a new key is no longer flagged and Recent starts empty. The choice itself
  (`no_history`) is kept, so the next start keeps none either;
- keep the GUI's AI sessions (`ai_sessions` in `gui.json`: which device each ran on, and when)
  and the AI tasks' kept conversations (`ai-conversations`) only in memory.

Saved passwords, names given to devices, per-device viewer settings and this computer's AI task
history (`ai-tasks.json`) are the user's own settings and stay. Reports the system writes itself (macOS crash reports in
`~/Library/Logs/DiagnosticReports`, Windows Error Reporting) are outside Kyokai's control. Turning
No logs off writes this run's history to the store again and logs from then on.

## Local API

Only the engine's own user is served (peer credentials, never the request body); see
[architecture.md](architecture.md). The privileged helper's socket can be opened by every local
user, and the helper serves only SYSTEM, its operator and the `kyokai` group, judged by the
caller's token (its user and its enabled groups); an administrator outside them is refused too
([run-modes.md](run-modes.md)). Signing with the engine's keys (`keys.sign`) and reading a saved service
password (`credentials.get`) are served only to the owner or the operator, never to the group, by
the tier the server marks on each connection from the same peer credentials. So are the
requests that hand over or replace every secret or stop the engine: `identity.export`,
`store.export`, `identity.import`, `store.import`, `store.clear`, `identity.reset`, `store.forget_move`,
`helper.remove` and `shutdown`. Protected mode covers the streams too (`session.media`, `tunnel.open`). A request
must arrive within 10 seconds; at most 256 connections, 64 streams and 16 media streams are served
at once, and a packet from a client is cut at 8 MiB (a tunnel's at 128 KiB). Only a local `kyokai`
group counts, never a domain's of that name. On Windows a peer process created after the
connection was accepted is refused (its PID was reused). A socket folder that is a link, someone
else's, or writable by others is refused, and so is any folder above it up to the user's runtime
folder.

The GUI and `ctl` send nothing to the helper's socket unless its server is SYSTEM (the helper
service's process) or root (`localapi.RequireServer`), so a socket someone else bound in its place
receives no secret. The helper's folders must be its own: installing moves aside a
`%ProgramData%Kyokai` or `state` that is a link or junction or is not owned by SYSTEM or
Administrators, then makes them owned by Administrators with a protected DACL; the helper refuses to
start while its folders (on Linux `/var/lib/kyokai` and `/run/kyokai`, on macOS its Application
Support folder and `state`) are not owned by root or SYSTEM and writable only by them. An update
reads only the app folder recorded at install, on a local disk, and only regular files (at most
512 MiB each); on macOS the copy loses the caller's ACLs and extended attributes and gets
`u=rwX,go=rX` before its signature is checked.

## Threat model

| Asset | Threat | Mitigation |
|---|---|---|
| A session with a host | a network member or relay impersonating a device, reading or changing traffic | Noise XX end to end over EasyTier, each static key signed by the device key; host keys pinned on first use; a changed key is refused |
| The host's passwords | guessing them online or offline | OPAQUE (nothing to guess offline from the wire), rate limits per address with a global backoff that spares pinned keys, the host's confirmation for anything beyond the password grants |
| Permissions | a controller doing more than it was granted | each request checked against the session's permissions on the host; no permission implies another; network membership grants none |
| Provider keys and secrets | leaking through logs, the status, sessions or files | only towards the engine on the local API, kept in the secrets store, never logged or returned; a provider key reaches the agent sidecar over its pipe for one request at a time and is never written ([architecture.md](architecture.md#the-agent-sidecar)) |
| The host's desktop under AI | a model (or text on the screen steering it) acting against the user | proposals are only input, validated and executed by the host; approvals; local input and take-over pause at once; late responses never act; Kyokai's windows are neither captured nor injected into by the AI (people controlling the host reach them only while the host user lets it, and never while a request or an approval waits) |
| Old messages | replaying input, commands or logins | Noise nonces; resume tokens single-use, bound to the controller's key and valid 2 minutes; commands never re-sent after a reconnect; idempotent task start |
| A revoked device | coming back | revoking ends its live sessions and drops its resume tokens; its task pauses when its session ends |
| Services behind tunnels | a controller reaching a host's SSH, Remote Desktop or VNC, or a service trusting its loopback | each service its own permission, off by default and asking the host's user; tunnels only to the loopback port of the service named; a service that does not answer is refused by name; buffers bounded both ways; saved service passwords returned only to the owner or operator at a client's sign-in |
| Sign-in keys | a proof replayed into another session, a key put to other uses, a private key leaking | a proof signs the handshake after frame 2 and both device keys; private keys never leave the core; the engine signs SSH only for an SSH user-auth request with that key, for the owner or operator only; removing a key that can connect keeps it out at once |
| The local API | another local user driving the engine | peer credentials, the engine's own user only |
| The helper | a local user driving the SYSTEM service, or swapping what it runs | peer credentials, the operator and the `kyokai` group only; its files are administrator-owned copies; the state folder is SYSTEM and Administrators only |
| Helper updates | a local user swapping the app's files to have SYSTEM run them | the release key's signature over every file's hash, read once and installed as verified; unsigned builds need an administrator prompt |
| The session agent | a local process posing as the helper or the agent to inject as SYSTEM, or feeding them media to decode | random pipe names created as the first instance, SYSTEM-only DACLs, each side checks the other's process id; neither decodes remote media |
| Files on the clipboard | a peer writing outside the receiving folder, overwriting files, filling the disk, or making the helper read files as SYSTEM | the `files` permission; every path checked (no `..`, absolute paths, reserved names or devices) and written only as new files inside the session's folder, deleted when the session ends; 1000 entries and 1 GiB per offer, checked on both sides and while receiving; the helper reads and writes as the console's user and never interprets the bytes |
| The host user's control | a controller locking them out with the input block or privacy mode | both need `control-input`, end with the session, and the host user lifts them with Ctrl+Alt+Shift+Esc (seen by the block's own hook) or Ctrl+Alt+Del (never hookable); Ctrl+Alt+Del is sent only by the helper, with the services policy switched on just for the call |

Out of scope: malware running as the same user (it can drive the desktop anyway), someone at the
unlocked desktop, and a compromised provider.

## Known limitations

- With an official EasyTier core ([networking.md](networking.md#official-easytier-core)) the
  network secret is written to an owner-only runtime file in the state directory while the core
  starts, removed once it answers (and at the next start after a crash): the one place a secret
  touches the disk unencrypted, decided on 2026-10-28. The core runs downloaded code, checked
  against the SHA-256 digest GitHub publishes for the release (no signature of EasyTier's), as root
  or SYSTEM in the helper modes. Every session through it comes from loopback, so the login limits
  count them together and one device in the network can slow logins for the others.

- On a machine without a working credential store (or with it locked) the identity is not
  persisted.
- The temporary password can be shown and copied by anyone at the unlocked desktop; the tray never
  shows it.
- A device that knows the password gets the password grants without anyone confirming; turning the
  grants off in Access (or a password change) keeps it out. A device without the password
  can still ask, and is held back by the confirmation and the rate limits.
- An AI task sends the screen to the provider the host's user chose, including whatever other
  apps show; the approval policy and local input are defence in depth, not a classifier of every
  sensitive action.
