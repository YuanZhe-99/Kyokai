# Command line

`kyokai` is Kyokai's command-line client for interactive use and automation (package `internal/ctl`). Each command sends one request to the local engine over the local API ([architecture.md](architecture.md#local-api)) and prints the response. It holds no extra trust beyond the GUI and obeys the same peer-credential and protected-mode boundaries.

## Running it

| Platform | Path |
|---|---|
| Windows | `bin\kyokai.exe` inside the application folder (`%LOCALAPPDATA%\Programs\Kyokai\bin\kyokai.exe` for standard installs) |
| macOS | `/Applications/Kyokai.app/Contents/Resources/bin/kyokai` |
| Linux | `bin/kyokai` inside the application folder (`/opt/kyokai/bin/kyokai` for `.deb`, `~/.local/share/kyokai/bin/kyokai` for `install.sh`) |

The installer does not modify `PATH`; add the binary folder or create a symlink if you want `kyokai` available globally. `kyokai-svc ctl COMMAND …` is an alias for the exact same commands.

By default, commands connect to the active user engine (or to the privileged helper socket when the helper is installed). Use `--socket PATH` to target another socket directly, or set `KYOKAI_PROFILE` to target a separate development profile.

Run `kyokai help` to list commands, and `kyokai help COMMAND` or `kyokai COMMAND --help` for per-command flags. Flags are placed after the subcommand name.

## Output and exit codes

Output is formatted for human reading by default. Pass `--json` to print the raw local API JSON response instead (`screenshot` prints the file path and size; `move` prints the device ID and destination socket). Streaming commands (`watch`, `watch-status`, `tunnel`, `logs`) do not accept `--json`, and `backup --json` still writes the encrypted identity only to its target file. JSON output follows local API version 2, evolving only by adding optional fields.

| Code | Meaning |
|---|---|
| 0 | Succeeded (including `help`) |
| 1 | Runtime or operation failure |
| 2 | Unknown command or invalid flags |
| 3 | No engine listening on the target socket |
| 4 | Engine refused the request (message explains why) |

## Secrets

Secrets are read strictly from environment variables or standard input, never from command-line flags (which other local processes could inspect). Pass `--secret-stdin` to read the command's secret from the first line of `stdin` instead of its environment variable.

| Variable | Read by |
|---|---|
| `KYOKAI_PASSWORD` | `connect`: host password (leave unset or empty to request confirmation without a password) |
| `KYOKAI_PERMANENT_PASSWORD` | `permanent`; `protect` when disabling Protected mode |
| `KYOKAI_NETWORK_SECRET` | `network-set`, `network-profile` (unset preserves the stored secret) |
| `KYOKAI_BACKUP_PASSPHRASE` | `backup`, `restore` |
| `KYOKAI_SERVICE_PASSWORD` | `credentials-set` |

## Commands

| Group | Commands |
|---|---|
| This device | `status`, `id`, `password`, `regenerate`, `permanent`, `name-set`, `access`, `password-grants`, `trusted`, `untrust`, `backup`, `restore`, `reset-identity` |
| Networks | `network`, `network-set`, `networks`, `assistant`, `network-profile`, `network-remove`, `network-direct`, `network-transport`, `network-fec`, `network-restart`, `network-backend`, `cores`, `core-install` |
| Sessions and devices | `connect`, `identify`, `close`, `allow`, `deny`, `forget`, `remove`, `devices`, `route-add`, `route-remove`, `route-prefer`, `screenshot`, `watch`, `watch-status` |
| Keys, tunnels, and sign-ins | `keys`, `keys-generate`, `keys-remove`, `authorized`, `authorized-add`, `authorized-remove`, `tunnel`, `credentials-set`, `credentials-get`, `credentials-forget` |
| Engine and helper | `background`, `helper-update`, `move`, `capture-show`, `no-logs`, `protect`, `clipboard-mine`, `legacy-ai-clear`, `logs`, `shutdown` |
| Help and version | `help`, `version` |

Notable behaviors:
- `id` prints this device's unified `4x4` `NodeID` (e.g. `e4a9 1c08 7b3d 2f10`), or the 9-digit legacy compatibility ID when `--legacy` is passed (`--json` outputs `device_id`, `node_id`, `node_id_formatted`, and `legacy_device_id`).
- `assistant` inspects live EasyTier MyGo App Network Assistant status, hub `NodeID`, dataplane, shared EasyTier/Tailscale networks, peers, and proxy-clean direct endpoints, or updates settings via `--enabled true|false` and `--keep-legacy-broadcast true|false`.
- `--device` on `connect`, `tunnel`, `forget`, `remove`, `route-*`, `credentials-*`, and `watch-status` accepts `4x4` `NodeID`s (grouped, hyphenated, `mg:`-prefixed, or bare 16-hex) and 9-digit legacy IDs; `connect` and `tunnel` also accept a direct IP or domain in `--device` (`MyGo-Network/nodeid.ParseTarget`), automatically running `session.identify` first when no Device ID was supplied.
- `devices` lists known hosts and their saved routes (local GUI aliases stay in `gui.json`).
- `tunnel --listen PORT` binds a host's SSH, Remote Desktop, or VNC service on local loopback (`127.0.0.1`), opening one encrypted tunnel per accepted connection. Without `--listen`, `tunnel` bridges stdin/stdout for OpenSSH `ProxyCommand` (including `sftp` and `scp`):
  ```bash
  sftp -o ProxyCommand="kyokai tunnel --device e4a91c087b3d2f10 --service ssh" user@kyokai
  ```
- `access -require-pq true|false` configures **Require post-quantum encryption** ([identity-and-access.md](identity-and-access.md)). `keys-generate` creates a post-quantum ML-DSA-65 sign-in key and prints its `kyokai-mldsa65` public line; `authorized-add` accepts `kyokai-mldsa65` public keys and refuses new `ssh-ed25519` keys. `status` displays the post-quantum fingerprint (`pq_fingerprint`), policy (`require_pq`), and per-session `pq` / `pq_identity` flags.
- `move --socket SOURCE --to DESTINATION` migrates the encrypted store between user and helper engines using the same normalized path checks as server authorization (case-insensitive on Windows), verifying opposite run modes and confirming the imported Device ID and fingerprint before clearing the source ([run-modes.md](run-modes.md)).
- `watch` monitors a live desktop session's frame rate, inter-frame gaps, host stats, and optional scripted input.
- `legacy-ai-clear` removes leftover local files and secrets from earlier installations that included the discontinued AI feature.

## Screenshots

`kyokai screenshot --id N --out FILE.png [--display D]` captures the next complete frame from controller session `N` (printed by `connect`) and saves it as a PNG. It requires the session's `view-screen` permission, requests a fresh key frame from the host, and decodes it with the local viewer decoder so even a completely still screen produces an image. If no frame arrives within 10 seconds, the command fails.
