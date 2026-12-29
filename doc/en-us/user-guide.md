# User Guide

This guide walks through installing Kyokai, joining EasyTier networks or connecting directly by address, operating remote desktops, using built-in SSH, Remote Desktop, VNC, and NanoKVM USB sessions, controlling computers from Android, managing host permissions and run modes, using the `kyokai` command line, and managing local data, updates, and uninstallation.

## 1. Installation and First Run

Download the release package for your platform from [GitHub Releases](https://github.com/YuanZhe-99/Kyokai/releases/latest) (`SHA256SUMS.txt` lists SHA-256 checksums for every file):

| Platform | Package | Installation |
|---|---|---|
| **Windows** (x64, ARM64) | `kyokai-<version>-windows-<arch>-setup.exe` or `-portable.zip` | Run the installer for a per-user installation in `%LOCALAPPDATA%\Programs\Kyokai` (no administrator rights required), or extract the portable `.zip`. Windows builds are unsigned, so SmartScreen may warn on first launch. |
| **macOS 14+** (Apple silicon, Intel) | `kyokai-<version>-darwin-<arch>-installer.dmg` | Open the `.dmg` and drag **Kyokai** into `/Applications`. |
| **Linux** (x64, ARM64) | `kyokai_<version>_<arch>.deb`, `kyokai-<version>-linux-<arch>.tar.gz` (`install.sh`), or `Kyokai-<version>-<x86_64\|aarch64>.AppImage` | Install with `sudo apt install ./kyokai_<version>_<arch>.deb`, extract the `.tar.gz` and run `./install.sh` for a rootless per-user install in `~/.local`, or run the `.AppImage`. GNOME requires an AppIndicator extension for the system tray icon. |
| **Android 8.0+** (`arm64-v8a`, controller only) | `Kyokai-<version>-android-arm64.apk` | Open the APK on your device and allow installation. |

### macOS Gatekeeper and Privacy Permissions

macOS release builds are signed with an Apple Development certificate rather than Apple-notarized. If macOS reports that the downloaded app cannot be verified or is damaged on first open, clear its quarantine attribute once in Terminal:

```bash
xattr -dr com.apple.quarantine /Applications/Kyokai.app
```

To let other devices view or control your Mac, grant **Screen Recording** and **Accessibility** (listed as **Device Control and Data Access** on newer macOS releases) in **System Settings › Privacy & Security**. Home and **Settings › Access** show any missing permissions under **Privacy permissions** with an **Allow…** button and **Reopen Kyokai** once granted. When prompted for Keychain access, choose **Always Allow** so your Device ID persists across restarts (if denied, click **Allow…** on the Keychain row to retry).

### Startup, Tray, and First-Run Tour

On desktop, Kyokai opens with a main window and a system tray (or menu bar) icon. Closing the main window keeps Kyokai running in the tray unless you change the close button behavior to **Quit** in **Settings › General**. Kyokai never starts automatically at sign-in unless you enable **Open at login** (which starts silently in the tray by default).

On first launch, an interactive first-run tour walks through joining a network, connecting, permissions, run modes, and keeping a host awake. Skipping the tour starts in **No privileges** mode with zero administrator prompts; you can replay the tour anytime from **Settings › About & updates › Help › Show the tour again**.

## 2. This Device and Identity

Open **Home** to view **This device**:

- **Device ID**: A deterministic 16-hex `4x4` identifier (such as `e4a9 1c08 7b3d 2f10`) unified across desktop run modes and supported MyGo apps on the same device. Others use this ID to locate and connect to your computer. For un-upgraded Kyokai 1.5 controllers, **Settings › Security & privacy** also displays your read-only **Legacy 1.5 Device ID** (`482 916 735`); when you connect to an upgraded host previously saved under a 9-digit ID, Kyokai automatically upgrades its saved card, alias, multi-display layout, and service sign-ins in place.
- **Temporary password**: Masked until you click **Show** (use the **Copy** button to copy it safely). It rotates on every engine start and whenever you click **New password**.
- **Friendly name**: Set in **Settings › Security & privacy › Device identity** (defaults to the computer's name). Turn on **Show in my networks** if you want peers on your joined EasyTier networks to see this friendly name before signing in.
- **Encrypted storage**: Kyokai keeps your device identity, passwords, keys, and network secrets encrypted with your operating system's credential store (Windows DPAPI, macOS Keychain, Linux Secret Service or `systemd-creds`, Android Keystore). If the credential store is unavailable or locked, Home warns that the Device ID will not persist and offers **Unlock** (or **Start over** if an existing store cannot be decrypted).
- **Identity backup, restore, and reset**: Under **Settings › Security & privacy › Device identity**, use **Back up…** to export your identity, permanent password record, trusted devices, and known hosts encrypted with a passphrase (10+ characters), **Restore…** to move that identity to another computer, or **Reset…** to generate fresh cryptographic identity keys (rotating the 9-digit legacy ID while keeping the OS-derived `4x4` Device ID deterministic).

## 3. Joining Networks and Connecting by Address

### EasyTier MyGo App Network Assistant

Under **Settings › Network** (or **Networks** on Android), **Connect via EasyTier MyGo App Network Assistant** is enabled by default:
- Whenever **EasyTier MyGo** is running on the same desktop or Android device with its App Network Assistant turned on, Kyokai automatically shares all connected EasyTier and Tailscale networks from EasyTier MyGo—without duplicating connections or exposing network secrets.
- Works both when EasyTier MyGo runs with a system TUN/VPN and in non-TUN userspace modes (including Android's **No-system-VPN coexistence mode**, so third-party VPN apps continue working alongside Kyokai).
- Overlapping standalone EasyTier networks saved in Kyokai automatically pause (**Managed by EasyTier MyGo**) and resume after a 3-second debounce if EasyTier MyGo stops (leaving a profile during that interval keeps it disconnected). On desktop hosts, **Broadcast standalone hostname to Kyokai 1.5 clients** (on by default) keeps a passive announcement (**Legacy 1.5 broadcast**) so un-upgraded Kyokai 1.5 controllers can still discover this host; once all controllers have upgraded, you can turn it off.

### Kyokai's Own EasyTier Networks

In **Settings › Network**, click **Add a network** and enter:
1. One or more standard EasyTier **Servers** (one URL per line, such as `tcp://server.example:11010`).
2. The **Network name** and **Network secret** shared by your devices.
3. An optional **Name shown here** label.

You can save up to **8 networks** and join several at the same time—this computer keeps the same Device ID in all of them, with no TUN virtual adapter and no administrator rights. Connecting by Device ID tries every joined network that lists the target, preferring direct paths and lower latency.

Under **Settings › Network**:
- **Runs on**: Uses **Kyokai Network** (the embedded EasyTier engine) by default, or lets you download and run an official EasyTier release (`2.6`/`2.7`) if you need custom **EasyTier options** in TOML (such as custom listeners or MTU).
- **Advanced**:
  - **Try direct connections** (on by default): Enables UDP hole punching and direct listeners on ports `47311–47320` (Windows Firewall or macOS Local Network may prompt once). Turn it off to relay strictly through outbound server connections.
  - **Latency-first routing**: Prefers the lowest-latency EasyTier path over fewest hops.
  - **Session transport**: Choose **Auto** (multi-stream QUIC with BBR and automatic TCP fallback), **QUIC**, **KCP**, or **TCP**.
  - **Packet loss protection**: Configures EasyTier UDP Forward Error Correction (**Auto**, **On**, or **Off**).

### Direct Connections by Address and Local LAN Discovery

You can connect without joining any EasyTier network—for example over a local LAN, Tailscale, or a routable address:
1. On the host, check **Accept connections by address** in **Settings › Network** (on by default for new desktop settings) and configure the allowed IP/CIDR ranges (defaults to private LANs, link-local, and Tailscale `100.64.0.0/10` / `fc00::/7`). You can also specify an optional **Announced external address (DDNS / URL)** for port-forwarded hosts.
2. On the controller, enter the host's `4x4` Device ID, legacy 9-digit ID, IP address, domain name (`.local`, `.ts.net`, `.et.net`, or `host:port` if not `47310`), or URL in **Connect to a device** on Home and click **Connect**. You can submit a Device ID as soon as the engine is ready, even before the device list fills in: with **Auto** selected and local multicast reachable, LAN mDNS (`_mygo._tcp.local.`) discovers serving desktop hosts automatically; otherwise enter the reachable address and listening port directly. Kyokai automatically filters out local proxy TUN adapters and Fake-IP ranges so direct LAN and overlay addresses resolve cleanly.

### Multiple Routes per Device

Leaving a device's route choice on **Auto** evaluates shared App Network Assistant networks, standalone EasyTier networks, LAN mDNS discovery, up to **8 manual addresses** saved under **Addresses…** (or **Paths** on Android), and up to **12 Shared by device** addresses synchronized automatically after authenticated sessions. You can also pin a device to **EasyTier MyGo**, **Kyokai network** (which still uses its delegated EasyTier path when managed by EasyTier MyGo), or a specific saved address; switching back to **Auto** tries every available channel again, and healthy sessions can migrate automatically when a superior route appears.

## 4. Controlling a Remote Desktop

### Opening and Organizing Panes

Enter a Device ID or address under **Connect to a device** on Home, click a device card under **Devices**, click **+** in the navigation bar, or press `Ctrl+K` (`⌘K` on macOS) to search devices, open panes, settings, and actions. Toggle **Others in my networks** on Home to discover other Kyokai devices on your joined networks.

- **Settings shortcut**: Press `Ctrl+,` (`⌘,` on macOS) to open Settings (when a remote screen or SSH terminal holds keyboard focus, click the Settings gear button instead; in narrow windows, select **Settings** at the top of the sheet to open the directory and search box).
- **Navigation layout**: Switch between **Top tabs** and **Sidebar** in **Settings › General › Navigation layout**. In Sidebar mode, click **Hide the sidebar** to collapse it to an icon rail (double-click to hide it completely).
- **Split panes and windows**: Split the main window into up to **4 panes** (**Split right**, **Split down**, or drag a pane onto an edge of another), swap panes inside a group, click **Maximize** to temporarily focus one pane, or drag a pane out (**Open in a window of its own**) and bring it back anytime.
- **Connection permissions**: By default, a desktop request asks for **See the screen**, **Use the mouse and keyboard**, **Share the clipboard**, **Copy files**, and **Hear sound**. Check **Remember password** to store an encrypted password for future sessions (managed in **Settings › Security & privacy › Saved passwords and keys**).

### Viewer Controls and Display Options

The viewer toolbar docks in the pane header (or top tab) when space allows, floats along the top edge otherwise (draggable by its left grip and foldable with `⌃`), and floats in **Full screen**:

- **Display**:
  - Switch between individual host displays or open another display in a separate pane (dragging a window or selection can cross panes of the same host).
  - View multiple host displays together with **All displays** or **Select & arrange displays…** (choose **Host layout**, **Side by side**, **Stacked**, **Grid**, or drag tiles freely; toggle **Allow gaps between displays** as needed).
  - Create reusable layouts for 2–8 displays in **Settings › Multi-display layouts** and assign a default layout per device or switch layouts live via **Layout** / **Display › Switch layout**.
  - Choose **Fit** or **Original size** (1:1 pixels with **High-DPI (Retina)** on), or enable **Dynamic resize** (with **Virtual Retina display** on macOS hosts, including headless Macs) to match your viewer window's size and DPI automatically.
- **Quality**:
  - Presets: **Faster** (prioritizes frame rate; can step resolution down under congestion when **Resolution** is **Auto**), **Balanced** (keeps native size), **Sharper** (favors software AV1 then VP9 when **Codec** is **Auto**), or **Custom** (10%–2000%).
  - Set a **Frame rate** cap (5–240 fps), **Resolution** ceiling (**Auto**, **Native**, 4K, 1440p, 1080p, 720p), **Codec** (**Auto**, H.264, HEVC, VP9, AV1, VP8), **Full colour (4:4:4)**, and **Hardware codec**.
- **Keyboard, mouse, and session controls**:
  - **Map** (default): Sends keys by physical scan code so the host's keyboard layout, input method (Chinese/Japanese IME), and system shortcuts (`Win`, `Alt+Tab`, `Cmd+Tab`) work directly on the host. Requires **Accessibility** on macOS and allowing shortcut inhibition on GNOME Wayland.
  - **Translate**: Types characters using your local keyboard layout while sending shortcuts and navigation keys by scan code.
  - **Legacy**: Uses standard window key events without a system keyboard grab.
  - **Swap Ctrl and Cmd**: Enabled automatically between macOS and Windows/Linux so familiar copy/paste shortcuts work naturally.
  - Two dots under the **Keyboard** icon indicate grab health (green when active; amber if another app such as Secure Event Input intercepts keys, automatically falling back to Legacy for those keys).
  - **Session controls** remains accessible even when the toolbar is collapsed: choose **Release mouse and keyboard** to keep input local until you move the pointer back onto the remote screen, or **Disconnect** to close that session.
  - **Relative mouse (3D games)** (under **Actions**): Locks the pointer to send raw relative movement. Press `Ctrl+Alt+Shift+M` (Windows/Linux) or `Control+Option+Shift+M` (macOS)—customizable in **Settings › Sessions and input**—to release the pointer.
- **Sound, Clipboard, and Files**:
  - **Sound** toggles 48 kHz Opus audio from the host (hosts choose system audio or an input device in **Settings › Access › Sound to share**).
  - **Clipboard** opens the session's clipboard panel to toggle **Share the clipboard with this device** and inspect in-memory history for that pane. When multiple panes are open, only the active front pane exchanges clipboard data. With the `files` permission, copying files or folders (up to 1,000 items / 1 GiB) transfers them automatically for pasting on the other side.
- **Actions**:
  - **Type the clipboard** types plain clipboard text as keystrokes (useful for login fields or NanoKVM targets), with a live progress pill and **Stop** button.
  - On Windows hosts: **Lock screen**, **Lock when the session ends**, **Ctrl+Alt+Del** (in helper modes), **Block their keyboard and mouse**, and **Privacy mode** (blacks out the host's physical monitor while remaining visible to you).
  - **Wake it** appears when a host reports its display is asleep or off.
- **Path chip**: Shows **Direct** (green), **Relay** (orange), **IP** (green), or **Paused** (red when the path stalls) alongside live latency. Hover for codec, hardware acceleration, encode/decode/network timings, and bitrate details.

### Host Status on Home

For known hosts with a saved password or admitted key (and `see-status` enabled on the host), Home cards show live CPU, memory, download rate, and battery/GPU/free disk metrics. Click the metrics strip to open the full **Status** pane with two-minute dot histories and uptime. Stale readings are dimmed after 6 seconds and hidden after 60 seconds so outdated figures are never shown as live.

## 5. Built-in Remote Services and NanoKVM USB

Without opening any firewall ports on the host, Kyokai can tunnel directly to the host's loopback **SSH**, **Remote Desktop (RDP)**, and **VNC / Apple Screen Sharing** servers, or connect to a **Sipeed NanoKVM USB** attached to the host.

1. Enable the target OS service on the host (OpenSSH / Remote Login, Windows Remote Desktop / `xrdp`, VNC / macOS Screen Sharing). If a service uses a non-standard port, configure it under **Settings › Access › Ports of this computer's services**.
2. By default, each service asks the host user for confirmation. To allow unattended or password/key access, turn on **Connect without asking** in **Settings › Access**, then select its tile under **Permissions without confirmation**. Review the full set of permissions before allowing the change.
3. On the controller, open the service from **Open as**, the device card's icons or `⋯` menu, or the **+** picker.

### SSH Terminal and Files (SFTP / SCP)

- Sign in with **Key** (your keys stored in Kyokai, never leaving the engine) or **Password**. The server's host key is pinned on first connection; if it changes later, Kyokai blocks sign-in until you explicitly click **Trust the new key**.
- Press `⌘F` (macOS) or `Ctrl+Shift+F` (Windows/Linux) to search terminal output.
- Customize default themes (Kyokai or any bundled Ghostty theme), font, size, and cursor in **Settings › Sessions and input › SSH terminal**, or per device under the **Files** panel's **Settings** tab.
- Click **Files** in an SSH pane header to browse remote directories over **SFTP** (upload via button or drag-and-drop, download, rename, create folder, copy path, open folder in terminal, delete, and track progress in **Transfers**). If a server disables SFTP, the panel falls back to single-file **SCP** transfers by path.

### Remote Desktop (RDP) and VNC / Apple Screen Sharing

- Choose your sign-in method (**User name and password** or **On the remote screen** for RDP; **Password only**, **User name and password** for Apple SRP, or **No sign-in** for VNC) and optionally check **Remember**.
- Use the viewer toolbar for **Fit**, **Original size**, **Dynamic resize**, **High-DPI (Retina)**, **Scale** (100%–300%), resolution presets, multi-display switching, hardware decoding, audio (RDP and Apple High Performance Screen Sharing), **Keyboard** modes, **Type the clipboard**, and **Ctrl+Alt+Del**.

### Sipeed NanoKVM USB

1. Connect a NanoKVM USB to the host computer and wire its HDMI and USB outputs to the target computer.
2. On the host, open **Settings › Access › NanoKVM USB** (Kyokai automatically suggests matching capture card and serial port pairs) and choose the target's **Keyboard layout** (US, UK, German, or French). On Linux, the user running Kyokai needs `video` and `dialout` (or `uucp`) group membership; macOS requests Camera permission on first open.
3. Click **Open** on the host itself to operate the wired computer locally without a network, or turn on **Offer it to other devices** to share it remotely (`use-nanokvm` permission; one controller at a time, and the local host user can always **Take over**).
4. In **Quality › Codec**, choose **Raw (MJPEG)** on fast LANs to forward the capture card's JPEG frames directly without re-encoding.

## 6. Using Kyokai on Android

Kyokai on Android (`arm64-v8a`, Android 8.0+) is a full controller supporting desktop sessions, multi-display viewing and single-pane layouts, SSH (+ SFTP/SCP), RDP, VNC, and NanoKVM USB:

- **Adaptive Material 3 Expressive UI**: Uses Android 12+ Material You dynamic colors (falling back to Kyokai's jade-teal palette), a floating bottom navigation island on phones, and a two-pane master-detail layout with a side rail on tablets and unfolded foldables.
- **Touchpad and Computer Keyboard**: Multi-touch touchpad supports tap, double-tap, two-finger right-click, three-finger middle-click, inertia scroll, and tap-hold drag. The built-in computer keyboard provides `Shift` and macOS `Option` layers, repeats navigation/backspace keys, opens automatically when portrait letterbox space is generous (toggleable under **Settings › Input**), and stays mutually exclusive with Android's system IME (opened via **Type Text**).
- **Foldable Laptop Mode**: Half-folding a foldable device horizontally places the remote screen above the hinge and a full 5-row ANSI keyboard plus palmrest touchpad below it across Kyokai desktops, NanoKVM, RDP, and VNC.
- **Clipboard**: Bidirectional foreground text and image clipboard sync (large images are automatically scaled to fit), plus **Save** and **Share** actions for received files.
- **Power-saving and Recents exit**: By default, moving Kyokai to the background disconnects active sessions and releases wake locks to save battery. Enable **Keep connections in background** in **Settings › This device** to maintain live sessions with a foreground notification (idle sign-in tabs and ended terminals do not keep the foreground service running, and Android OS battery policies may still restrict background execution). Swiping Kyokai away from Recents closes all sessions and stops the in-process engine cleanly.

## 7. Letting Others In, Run Modes, and Safety

### Managing Access and Sign-In Keys

In **Settings › Access**:
- **Ways to sign in**: Independently enable or disable the **Temporary password**, **Permanent password**, and individual **Keys** (`kyokai-mldsa65` post-quantum sign-in keys).
- **Connect without asking** (on by default): Lets a matching password or authorized key connect immediately with the permissions toggled under **Permissions without confirmation** (by default `view-screen`, `control-input`, `clipboard`, `files`, `hear-sound`, and `see-status`; service tunnels are off until enabled). Any request asking for extra permissions—or connecting without a password—prompts you with a confirmation card where you can toggle individual permissions before clicking **Allow** or **Deny**.
- **Trusted devices & Status watchers**: Review connected devices, status watchers, and previously trusted devices, or click **Remove** to revoke access and end active sessions immediately.
- **Your keys** (**Settings › Security & privacy**): Generate post-quantum ML-DSA-65 keys for Kyokai sign-in, or import ML-DSA-65 keys (for Kyokai) and RSA (2048-bit+) / ECDSA (P-256/P-384) keys (for SSH).

### Desktop Run Modes (Privileged Helper)

In **Settings › Run mode**, choose how the engine runs on Windows, macOS, or Linux:

| Mode | Admin Prompt | Reachable Desktops | When Host Accepts Connections |
|---|---|---|---|
| **No privileges** (default) | Never | Normal signed-in user desktop | While Kyokai is open |
| **Follow Kyokai** | Once (to install helper) | User desktop plus UAC prompts and lock screen (Windows) / interactive console session | While Kyokai is open (including in the tray) |
| **Background service** | None after helper install | Same as above, plus sign-in screen before login (Windows/macOS) | Always on from system boot (permanent password or authorized key only when unattended) |

Switching modes automatically migrates your Device ID, networks, trusted devices, saved sign-ins, and keys between the user engine and the helper. Switching back to **No privileges** migrates everything back and uninstalls the helper without prompting. On macOS, grant **Kyokai Helper** its own Screen Recording and Accessibility permissions in **Settings › Access › Privacy permissions** and click **Restart Kyokai Helper**.

### Safety Controls

- **Emergency host regain**: Press `Ctrl+Alt+Shift+Esc` (or `Ctrl+Alt+Del` on Windows) at any time to immediately cancel remote input blocking and Privacy mode. Local input always overrides remote input.
- **Hide Kyokai from screen capture** (**Settings › Security & privacy**, on by default): Excludes Kyokai's own windows from capture and blocks remote input to them. Even if turned off, remote input can never interact with Kyokai windows while a connection request is waiting.
- **Require post-quantum encryption** (**Settings › Security & privacy**): Enforces hybrid ML-KEM-1024 + ML-DSA-65 encryption in both directions and rejects classical-only peers.
- **Protected mode** (**Settings › Security & privacy**): Locks settings and outgoing connections behind your permanent password while keeping incoming connection confirmations and Disconnect controls accessible.
- **No logs** (**Settings › Security & privacy**): Deletes existing log files, disables log/crash output, and keeps trusted devices and recent hosts in memory only (cleared on exit).

## 8. Command-Line Quick Reference (`kyokai`)

Desktop installs include `kyokai` (also callable as `kyokai-svc ctl`; see [cli.md](cli.md) for binary paths, `--json`, and exit codes). Secrets are supplied through environment variables or `--secret-stdin`, never as command-line arguments:

| Task | Command |
|---|---|
| Show `4x4` Device ID, legacy ID, networks, sessions, and PQ status | `kyokai id` / `kyokai id --legacy` / `kyokai status --json` |
| Inspect or toggle EasyTier MyGo App Network Assistant | `kyokai assistant` / `kyokai assistant --enabled true` |
| Reveal or rotate temporary password | `kyokai password` / `kyokai regenerate` |
| Set or remove permanent password | `KYOKAI_PERMANENT_PASSWORD=… kyokai permanent` |
| Add or update an EasyTier network | `KYOKAI_NETWORK_SECRET=… kyokai network-set --server URL --name NAME` |
| Manage multiple networks / transport / FEC | `kyokai networks` / `network-profile` / `network-transport` / `network-fec` |
| List or install official EasyTier cores | `kyokai cores` / `kyokai core-install --tag TAG` / `kyokai network-backend --easytier TAG` |
| Connect to a device or capture a screenshot | `KYOKAI_PASSWORD=… kyokai connect --device ID` / `kyokai screenshot --id N --out FILE.png` |
| Open a loopback or ProxyCommand service tunnel | `kyokai tunnel --device ID --service ssh` / `--service rdp --listen 13389` |
| Generate or authorize ML-DSA-65 sign-in keys | `kyokai keys-generate --name NAME` / `kyokai authorized-add --name NAME --public "…"` |
| Require post-quantum encryption | `kyokai access -require-pq true` |
| Back up or restore device identity | `KYOKAI_BACKUP_PASSPHRASE=… kyokai backup --file id.json` / `restore --file id.json` |
| Export engine logs | `kyokai logs` |

## 9. Local Data, Updates, and Uninstallation

### Local Data and Credential Storage

| Platform | User State Directory | Privileged Helper State & Master Key |
|---|---|---|
| **Windows** | `%APPDATA%\Kyokai\` (`secrets.bin`, `master.key` via user DPAPI, `device.json`, `assistant.json`, `gui.json`, `logs\`) | `%ProgramData%\Kyokai\state\` (`LocalSystem` DPAPI `master.key`), binaries in `%ProgramFiles%\Kyokai\helper\` |
| **macOS** | `~/Library/Application Support/Kyokai/` + Login Keychain (`com.yuanzhe.kyokai` / `master-key`) | `/Library/Application Support/Kyokai/state/` + System Keychain (`com.yuanzhe.kyokai`) |
| **Linux** | `$XDG_DATA_HOME/kyokai/` or `~/.local/share/kyokai/` + Secret Service (`com.yuanzhe.kyokai`) | `/var/lib/kyokai/` (`systemd-creds` `master.cred`), binaries in `/usr/local/lib/kyokai/helper/` |
| **Android** | App internal files directory + Android Keystore (`"kyokai-master"`) | Not applicable (single-process controller) |

You can open the active state and logs folders directly from **Settings › About & updates › Diagnostics**.

### Updating Kyokai

- **In-app desktop updates**: Windows installations (NSIS installer and portable `.zip`), macOS `Kyokai.app`, and Linux rootless `install.sh` installs verify Ed25519-signed updates under **Settings › About & updates**, supporting manual checks, daily checks, or automatic installation **When the computer is idle** or **Every day at** a chosen hour while no session or pending request is active. When a privileged helper is installed, the updated GUI automatically applies a signed `helper.update` on next attach once no sessions are active.
- **Package-managed and mobile installs**: Upgrade Linux `.deb` installs by installing the new `.deb`, replace `.AppImage` files directly, and upgrade Android by installing the newer signed `.apk`.

### Uninstalling Kyokai

1. **Remove the privileged helper (if enabled)**: Before uninstalling on desktop, switch **Settings › Run mode** back to **No privileges** so Kyokai migrates your store back and removes the system service/daemon cleanly without leaving background units behind. (If you delete the application folder directly without switching first, an installed helper other than AppImage detects the missing local binary across two consecutive one-minute checks and self-disables automatically, or an administrator can run `kyokai-svc helper uninstall --purge`.)
2. **Remove the application**:
   - **Windows**: Uninstall **Kyokai** from **Windows Settings › Apps › Installed apps** (or delete the extracted portable folder). Delete `%APPDATA%\Kyokai` if you also want to erase saved local identity, preferences, and logs.
   - **macOS**: Quit Kyokai, move `/Applications/Kyokai.app` to the Trash, and optionally remove `~/Library/Application Support/Kyokai` and the `com.yuanzhe.kyokai` item in Keychain Access.
   - **Linux**: Run `sudo apt remove kyokai` (for `.deb`), delete `~/.local/share/kyokai`, `~/.local/bin/kyokai`, and `~/.local/share/applications/kyokai.desktop` (for `install.sh`), or delete the `.AppImage` file; optionally remove the `com.yuanzhe.kyokai` secret from GNOME Keyring / KWallet.
   - **Android**: Uninstall **Kyokai** from system settings or the launcher, which removes all app files and its Android Keystore master key automatically.

## 10. Troubleshooting and Diagnostics

- **Engine not running**: Home displays why the background engine stopped and retries automatically. Open **Settings › About & updates › Diagnostics** to open the data/logs folder or click **Save logs…** to bundle GUI, engine, and helper/agent logs into one redacted text file.
- **Relayed connection on the same LAN**: Enable **Try direct connections** under **Settings › Network › Advanced** on at least one device (or click **Connect directly** on the viewer banner). If firewalls block direct UDP, relayed connections still work automatically.
- **Device online in network but unreachable**: If EasyTier's route table goes one-way, Kyokai automatically restarts that network's node once when no other sessions are using it, or offers **Restart network and reconnect** in the viewer pane.
- **Blank or sleeping remote screen**: Click **Wake it** in the viewer when the host reports a dark display. On Windows hosts without a physical monitor attached, use an HDMI/DisplayPort dummy plug, a virtual display driver, or a built-in Remote Desktop (RDP) session. On macOS hosts, enable **Virtual Retina display** for headless sessions.
- **Unresponsive window or crash**: With logging enabled, inspect `gui-crash.log` and `engine.log` in the logs folder (a frozen UI automatically dumps goroutine stacks after 10 seconds). On macOS, system crash reports are stored in `~/Library/Logs/DiagnosticReports`.
