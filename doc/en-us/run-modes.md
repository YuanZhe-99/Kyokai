# Run modes

Kyokai keeps the graphical interface unprivileged at all times. Administrator authorization happens **once**, only when installing or uninstalling the optional privileged helper (or updating an unsigned helper build), and never when the GUI starts.

## The three modes

| Mode | Requirement | Engine location | Adds |
|---|---|---|---|
| **No privileges** (default) | None | User-level child process of the GUI | Normal signed-in user desktop |
| **Follow Kyokai** | Privileged helper installed once | Runs inside the helper while a GUI is attached | Windows: elevated windows (UIPI), UAC secure desktop, lock screen; macOS/Linux: system-managed interactive console session |
| **Background service** | Same privileged helper | Runs inside the helper from system boot | Reachable before user sign-in (unattended access with permanent password or authorized key only) |

The helper stores its mode in `state/mode.json` (`helper.background`). While a GUI maintains an open `session.attach` stream, the helper serves all configured login methods; without an attached GUI, **Background service** serves only permanent-password and authorized-key unattended logins while **Follow Kyokai** stops serving and closes host sessions ([identity-and-access.md](identity-and-access.md)).

## Switching

**Settings › Run mode** switches cleanly across all three modes:

1. **Moving into helper mode**: Leaving **No privileges** installs the helper if missing (one administrator prompt), brings an outdated helper up to the app's build via a [signed update](#updates), and transfers the encrypted store via `localapi.MoveStore`:
   - Both endpoints verify opposite run modes (user vs. helper) and matching version/build; `MoveStore` rejects `denied` or `unreadable` source stores and non-`os-store` destinations so locked or non-durable identities are never stranded.
   - The source exports all secrets (`secrets.bin`), `device.json` (plus any legacy AI files if still present), and in-memory **No logs** connection history encrypted under a single-use passphrase (`store.export`, version 2 document).
   - The destination verifies durable storage, stages state files, commits `secrets.bin` last (`store.import`), reopens the store to verify the imported device key, and only then removes any `moved.json` marker and resumes serving. If any file step fails, earlier files roll back cleanly.
   - Only after the destination confirms its run mode, version, build, durable `os-store` persistence, non-empty Device ID (with `MyGo-Network/nodeid.LocalNodeID()` yielding the identical `4x4` `NodeID` in user and helper modes, and `store.clear` accepting either the `16`-hex `NodeID` or `9`-digit legacy ID), and exact public key fingerprint matching the source does the source end host sessions, leave `moved.json` naming the destination mode, wipe its copy, and stop (`store.clear`). If clearing fails after a confirmed copy, the source retains its files with incoming host sessions disabled so only the destination serves that identity.
2. **Parked engines and conflict protection**: A move never silently overwrites another identity that already has history (trusted devices, known hosts, networks, permanent password, keys, or saved sign-ins); the GUI prompts the user to choose which identity to keep. An engine that finds `moved.json` in its state directory starts **parked**—creating no new identity, refusing incoming sessions, and accepting only recovery (`store.import` or user-confirmed `store.forget_move`), authorized updates, or operator removal. A damaged `moved.json` blocks normal startup rather than silently creating a duplicate identity.
3. **Switching between Follow Kyokai and Background service**: Uses `helper.background` directly without moving the store.
4. **Returning to No privileges**: Moves the store back to the user engine, then asks the helper to uninstall itself without prompting (`helper.remove`, falling back to an administrator prompt only if needed). `kyokai move --socket SOURCE --to DESTINATION` performs the same transfer from the command line.

When the GUI quits while attached to a helper, only the GUI stops; it asks the helper to end its controller sessions immediately (`sessions.close_controllers`), or the helper closes them 15 seconds after the last GUI disconnects.

**Cleanup of unused stores**: On startup, once the attached engine confirms a durable `os-store` identity with a valid Device ID (never during transient storage errors, mode transitions, or helper updates), the GUI reconciles leftover stores left by interrupted switches—cleaning the unused user store when attached to the helper, or updating and removing an unused helper when attached to the user engine (skipped for `KYOKAI_PROFILE` development instances). If the inactive mode holds saved devices, networks, or a permanent password while the active mode is empty, the user chooses which set to keep.

## The helper (Windows)

`kyokai-svc helper install` (elevated via UAC) copies `kyokai-svc.exe` and `kyokai_core.dll` into `%ProgramFiles%\Kyokai\helper` (administrator-writable only), creates `%ProgramData%\Kyokai` with protected DACLs (allowing local users to reach `ctl.sock` while locking `%ProgramData%\Kyokai\state` to `SYSTEM` and `Administrators`), records the installing **operator** SID in `state\helper.json`, adds an inbound Windows Firewall rule (`Kyokai helper`) for `kyokai-svc.exe`, and registers the automatic `KyokaiHelper` Windows Service running `kyokai-svc run --host helper` as `LocalSystem` with automatic restart on failure.

- State and secrets live in `%ProgramData%\Kyokai\state` encrypted with `LocalSystem` DPAPI.
- `%ProgramData%\Kyokai\ctl.sock` authorizes only `SYSTEM`, the operator, and members of a local `kyokai` group ([security.md](security.md)).
- `helper status` queries the Service Control Manager without elevation or spawning a console process; `helper uninstall` removes the service, firewall rule, binaries, and socket (`--purge` also deletes `state`).

## The helper (macOS)

The macOS app bundle includes `Contents/Resources/bin/Kyokai Helper.app` (`com.yuanzhe.kyokai.helper`, `LSUIElement = true`) containing `kyokai-svc` and `libkyokai_core.dylib`, so macOS System Settings tracks the helper's Screen Recording and Accessibility grants separately as **Kyokai Helper**.

- `kyokai-svc helper install --from BIN --operator-uid N` (elevated once via `osascript`) copies `Kyokai Helper.app` with `ditto --noacl --noextattr` into `/Library/Application Support/Kyokai` (clearing ACLs with `chmod -R -N`, root-owned `u=rwX,go=rX`), creates root-only `state`, records the operator UID in `state/helper.json`, and loads two `launchd` jobs:
  - System daemon `com.yuanzhe.kyokai.helper` (`run --host helper` as `root`, from boot).
  - LaunchAgent `com.yuanzhe.kyokai.agent` in `/Library/LaunchAgents` (`agent --socket …`, running in each graphical user session and at the login window).
- Secrets live in `state` with the master key in the System keychain; `ctl.sock` authorizes `root`, the operator, and the local `kyokai` group.
- `helper uninstall` unloads both jobs and removes the bundle and sockets (`--purge` also removes `state` and the System keychain entry).

## The helper (Linux)

`kyokai-svc helper install --from BIN --operator-uid N` (elevated once via `pkexec`) copies `kyokai-svc` and `libkyokai_core.so` into root-owned `/usr/local/lib/kyokai/helper`, records operator UID and app directory in root-only `/var/lib/kyokai/helper.json`, and installs two `systemd` units:

- System unit `kyokai-helper.service` (`run --host helper` as `root` from boot, managing `/run/kyokai` for sockets and root-only `/var/lib/kyokai` for state).
- Global user unit `kyokai-agent.service` in `/etc/systemd/user` (`agent --socket /run/kyokai/agent.sock`, bound to `graphical-session.target`, enabled globally and started in active graphical user managers).

Because `root` has no desktop Secret Service, the Linux helper seals its store key using `systemd-creds` (`/var/lib/kyokai/master.cred`, backed by the host credential key and TPM where present), enabling unattended **Background service** recovery after reboot even before anyone unlocks the desktop. `ctl.sock` authorizes `root`, the operator, and the local `kyokai` group. Linux display managers (GDM, SDDM) do not permit external screen capture on the sign-in greeter, so the agent operates once a graphical user session is active. `helper uninstall` stops, disables, and removes both units, binaries, and sockets (`--purge` deletes `/var/lib/kyokai`).

## The session agent

In helper modes, desktop capture, encoding, input injection, display-mode switching, and clipboard interaction run inside a dedicated session agent (`kyokai-svc agent`) so the core network engine stays isolated from graphical sessions and the privileged helper never decodes remote media:

- **Windows**: `KyokaiHelper` runs as `LocalSystem` in Session 0 (which has no desktop) and spawns `kyokai-svc agent` in the active console session (`winsta0\default`), checking every 2 seconds and replacing the agent on session switches. The agent switches threads to follow the active input desktop (user desktop, UAC secure desktop, or lock screen) every 500 ms. They communicate over two one-way random-name named pipes created as first instances with `SYSTEM`-only DACLs, cross-checking PIDs on both ends. To ensure remote clipboard PNGs are never decoded as `SYSTEM`, the agent spawns `kyokai-svc clip-image` under the active console user's non-elevated limited token (`WTSQueryUserToken` / `TokenLinkedToken`, 4-second timeout). Clipboard file copy runs while impersonating the console user. Agent logs go to `logs/agent.log`.
- **macOS and Linux**: `launchd` or `systemd --user` starts the agent in the user's graphical session and connects to the root-owned `agent.sock`. The helper verifies the connecting binary path (`/proc/<pid>/exe` on Linux, `LOCAL_PEERPID` + `proc_pidpath` on macOS) and active console/seat UID (on Linux, a single non-zero `ACTIVE_UID` from `/run/systemd/seats/seat0`; on macOS, the console user or `root` at the login window). The unprivileged user agent decodes incoming clipboard PNGs directly (refusing to do so as `root`); macOS/Linux helpers disable clipboard file sharing. Unix agents reconnect cleanly with a fresh socket and forward log lines to the helper.
- **Session coordination**: `MyGo-Helper/sessionagent` validates pipe/socket arguments and bounds clipboard and display requests. When a newer agent attaches, the helper retires the previous agent's pending calls and streams and ignores late replies. Video frames flow through a bounded 4-frame channel controlled by `video.targets` (frame room, target FPS, bitrate, congestion state); input is forwarded asynchronously without blocking network threads. While no agent is connected, viewers display the **Kyokai Helper getting ready** placeholder and retry automatically. On macOS, **Settings › Access › Privacy permissions** reflects the agent's TCC status and provides **Restart Kyokai Helper** (`helper.agent_restart`) so newly granted permissions take effect.

## Updates

App self-updates wait for an active engine connection and replace the application folder rather than the helper's protected copy: while replacing application files, the GUI pauses reconnection to its own user-mode child engine (resuming the connection loop if installation fails, with retries starting at 2 seconds and backing off up to 30 seconds while hidden, waking immediately on visibility changes), whereas an independently installed privileged helper keeps its attachment and host admission policy intact throughout. Whenever the updated GUI subsequently attaches to an outdated helper (older version or different VCS `build` identifier) with no active sessions, it requests an automatic signed update (`helper.update`) without prompting; **Settings › Run mode** also provides a manual **Update** button:

- **Windows and Linux**: Signed release builds embed `internal/bundlesig/release.pub` (Ed25519; optionally also `release.pqpub` for ML-DSA-65 hybrid verification) and set `bundlesig.RequireSigned` at link time, shipping `bundle.json` and `bundle.sig` (plus `bundle.pqsig` when configured) beside `kyokai-svc`. On `helper.update`, the helper reads the bundle from the recorded local `app_dir` **once**, verifies the signature(s), platform/CPU match, non-downgrade version (or distinct build ID for same-version rebuilds), and SHA-256 of every required file, stages those exact verified bytes under an open directory handle, swaps active files transactionally (rolling back in reverse order on rename error), and exits so the service manager restarts the new binary. Unsigned development builds require an explicit administrator prompt.
- **macOS**: The helper copies `Kyokai Helper.app` from the recorded `app_dir` into a root-owned staging directory (stripping ACLs and extended attributes), runs `codesign --verify --deep --strict` against the installed bundle's designated requirement (matching bundle ID and Team ID) and checks that the version is not older, then atomically swaps the bundle and restarts both daemon and agent. Ad-hoc signed builds fail the designated requirement and require an administrator prompt.

## Self-disable

At installation, the helper records the app's directory (`app_dir` in `helper.json`). If two consecutive checks one minute apart confirm that the recorded local installation's `kyokai-svc` binary is gone—interrupting the count on any missing setting, unavailable parent, symlinked directory, access error, or path change—the helper cleanly removes its service/units, sockets, state, and scheduled files so uninstalling Kyokai leaves no orphaned system service. Because AppImage mounts are transient, helpers installed from an AppImage record an empty `--app-dir=` and never self-disable (switching back to **No privileges** removes them cleanly).
