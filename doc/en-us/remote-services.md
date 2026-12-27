# Remote services

A controller can reach a host's own **SSH**, **Remote Desktop (RDP)**, or **VNC / Apple Screen Sharing** server through an encrypted tunnel inside a Kyokai session—connecting strictly to the host's loopback interface so nothing listens on the public network. Hosts can also share a computer wired to a **Sipeed NanoKVM USB** ([NanoKVM USB](#nanokvm-usb)).

## Services

| Service | Permission | Default host loopback port |
|---|---|---|
| `ssh` | `use-ssh` | `22` |
| `rdp` | `use-rdp` | `3389` |
| `vnc` | `use-vnc` | `5900` |

Hosts dial `127.0.0.1` then `::1` on the default port or on custom ports configured in **Settings › Access › Ports of this computer's services** (`access.settings` `service_ports`, reported in `status`). Controllers request services strictly by name, never arbitrary TCP ports. Kyokai never modifies OS service settings; users enable OpenSSH/Remote Login, RDP, or VNC/Screen Sharing on the host themselves. Home cards show services detected listening on those loopback ports.

## Admission

Each service permission is independent ([identity-and-access.md](identity-and-access.md)) and disabled by default under **Permissions without confirmation**. When enabled there, a valid password or authorized key connects without prompting (including unattended hosts); when disabled, the host user is prompted with the service name (or refused as `absent` when unattended).

Tunnels are admitted only after the host connects to the local service within 3 seconds (failing as `service-down` otherwise). Hosts allow up to **8 concurrent tunnels** alongside 4 desktop sessions (excess requests receive `busy`), and each tunnel keeps the host awake and appears under **Connected here**. Between `move`-capable peers, tunnels survive network drops and route switches: the host keeps the loopback service socket open for up to 60 seconds while the controller resumes and retransmits unconfirmed bytes ([protocol.md](protocol.md), [networking.md](networking.md#switching-paths)).

## Tunnels

Each tunnel runs in its own Kyokai session (`0x05` stream frames, bounded queues of 32 × 64 KiB chunks per direction applying back-pressure, 60 s idle timeout). Privileged helpers relay tunnel bytes opaquely without decoding.

- **Clean cancellation and drain**: Closing a tunnel locally interrupts stalled writes and releases readers cleanly even when cancelled. Once the service reader closes, the bridge allows up to 500 ms for queued writes to drain (also applying to SSH/SFTP channels); RDP and VNC clients allow 1 s for final writes before closing, and closing VNC early releases any negotiated media streams and stops UDP readers immediately.
- **Verified macOS VNC UDP media**: Exclusively on macOS hosts serving `use-vnc`, the bridge enables local UDP relaying for Apple High Performance Screen Sharing (`0x07` wire frames / local API packet `18`) **only** after observing Apple Screen Sharing's `RFB 003.889\n` greeting on TCP and verifying that an Apple media daemon (`avconferenced`, `ScreensharingAgent`, or `screensharingd`) owns the destination UDP socket (`tunnel::bridge_vnc_udp_verified`). Unverified endpoints fail closed (TCP RFB continues unaffected), channel count is capped at 2, ports must be `>= 1024`, datagram sizes are bounded, and non-macOS hosts never open VNC UDP relays.
- **Local API & CLI**: The GUI opens tunnels via `tunnel.open` (90 s admission timeout, carrying stream bytes as packet `14` and VNC UDP datagrams as packet `18`; `localapi.Client.Tunnel` wraps them as a `net.Conn`). The CLI exposes tunnels either on a local loopback port (`--listen PORT`) or over stdio for OpenSSH `ProxyCommand`:

```bash
ssh -o ProxyCommand="kyokai-svc ctl tunnel --device e4a91c087b3d2f10 --service ssh" me@kyokai
```

## Saved sign-ins

Controller-side service credentials live encrypted under `saved.<Device ID>` in `secrets.bin` alongside saved Kyokai passwords and keys: SSH username, auth method, password or key, and pinned host key; RDP username, domain, and password; VNC username and password.

| Request | Behavior |
|---|---|
| `credentials.set` (`{device_id, service, credentials}`) | Updates saved service sign-in (`method`: `key`, `password`, `account`, or `none`, plus user/domain); omitting password or host key preserves the existing value; empty password clears it |
| `credentials.get` (`{device_id, service}`) | Returns saved credentials (including password) exclusively to the engine owner or helper operator at sign-in time |
| `credentials.forget` (`{device_id, service?}`) | Clears one service's credentials, `key`, `password`, or all saved credentials for that host |

Status snapshots expose only boolean presence flags (`recent[].saved`: `password`, `key`, `ssh`, `rdp`, `vnc`). Private SSH keys never leave `kyokai-core` (`keys.sign`).

## Security

- Because loopback services may treat localhost specially, every service tunnel permission is opt-in and off by default under password grants.
- Tunneled RDP and VNC sessions render and accept input through the host OS service rather than Kyokai's capture/input pipeline, so **Hide Kyokai from capture** does not apply there and the service's own login enforces OS privileges.
- Saved service passwords never appear in status snapshots or logs and are restricted to owner/operator `credentials.get` calls.
- NanoKVM USB gives full physical keyboard/mouse control (including BIOS/firmware setup); sharing is off by default, and turning the offer on enables `use-nanokvm` under password grants (which can be toggled off independently to require confirmation).

## Clients

Built-in clients (`internal/gui`: `remote.go`, `servicetab.go`, `ssh.go`, `desktops.go`, `screen.go`; protocol packages `internal/remotedesk`, `internal/rdp`, `internal/rfb`) operate strictly through Kyokai tunnels (never dialing host ports directly except under explicit dev override `KYOKAI_DEV_SERVICES=1`):

- **Panes**: Each SSH connection opens its own numbered pane (`SSH`, `SSH 2`, …); each device's RDP or VNC opens a single reusable pane.
- **Explicit sign-in methods**: Panes never guess authentication methods. Without a remembered method, the sign-in form prompts before dialing: **SSH** (`Key` or `Password`), **VNC** (`Password only`, `User name and password` for Apple SRP, or `No sign-in`), **RDP** (`User name and password` via NLA or `On the remote screen` via TLS). Checking **Remember** saves the method and credentials on success; failures reopen the form.
- **SSH (`golang.org/x/crypto/ssh` + `libghostty-vt`)**: Key auth uses engine-backed `ssh.Signer` (`keys.sign`, `rsa-sha2-512` / `rsa-sha2-256` / ECDSA / legacy Ed25519) so private keys stay inside `kyokai-core`. Password auth also answers non-echo keyboard-interactive prompts (never retrying a refused password twice in one connection). Server host keys pin on first use (`Credentials.HostKey`) and are re-verified across every re-key; changes block authentication until **Trust the new key** is confirmed. Handshake, PTY (`xterm-256color`, requesting `LANG` and `COLORTERM=truecolor`), and shell startup enforce a 30 s deadline. OSC 52 clipboard writes are disabled, and Ctrl/Cmd+click allows only `http`, `https`, and `mailto` URLs (`ui.SafeToOpen`). Closing a pane interrupts blocked writes; tearing a pane into another window preserves the live shell and file queue.
- **Remote Desktop (`internal/rdp`)**: Enforces NLA (CredSSP + NTLMv2) for **User name and password** (refusing downgrade to TLS-only via `rdp.ErrNLAUnavailable` so passwords are never leaked before NLA) and plain TLS for **On the remote screen**. Accepts the server certificate because transport is already authenticated end-to-end by Kyokai. Decodes RDPGFX H.264/AVC420/AVC444 via zero-cgo `kyokai_core` across all desktop platforms (Windows Media Foundation, macOS VideoToolbox, Linux FFmpeg) and NDK `AMediaCodec` on Android, alongside ClearCodec, RemoteFX, NSCodec, Planar, and Interleaved codecs. Sends keys as scan codes, streams audio with continuous fractional resampling, and clears audio state on disconnect.
- **VNC & Apple Screen Sharing (`internal/rfb`, `internal/rfb/media`, `internal/rfb/mvs`)**: Supports None, VNC Password (2), `VeNCrypt`, `RSA-AES`, `Tight`/`Tight-JPEG`, `ExtendedDesktopSize` (`SetDesktopSize`), Apple MVS, and Apple High Performance Screen Sharing (`RFB 003.889` over verified macOS UDP media with HEVC/H.264 bands and AAC-ELD audio holding up to 32 packets / 20 ms reorder wait). **User name and password** accepts only Apple SRP (36, or RSA 33 alongside 36) without insecure downgrade. Desktops larger than 8192 px per side or 32 MP are rejected, and per-pane panic recovery isolates malformed server output. Servers blocking loopback (such as TightVNC/UltraVNC with loopback disabled) display actionable hints.
- **Shared RDP/VNC viewer (`screenClient`)**: Supports Fit, Original size (1:1 physical pixels on HiDPI/Retina), Dynamic resize, High-DPI (Retina), remote UI Scale (`Auto`, `100%–300%`), fixed resolution presets (`1280×720` to `3840×2160`), scroll direction (`Standard` / `Reversed`), hardware codec toggle, audio mute, multi-display switching, connection stats overlay, and per-`(device, service)` settings in `gui.json` (`service_viewers`). Supports Map/Translate/Legacy keyboard modes (with local IME disabled), continuous trackpad scrolling, **Type the clipboard**, **Ctrl+Alt+Del**, and active-pane text clipboard sync (450 ms single-reader poll, refocus sync, `clipboard.mine` filtering, 100 MiB VNC cut-text cap, and strict Apple pasteboard expansion checks).

### On Android

Android runs the exact same Go SSH (`sshDial`, `remoteFiles`), RDP (`internal/rdp` with NDK `AMediaCodec` H.264), and VNC (`internal/rfb`) clients over in-process local API tunnels (`openTunnel`, `keys.sign`, `credentials.set`). SSH sessions add a dedicated extra-key strip (`Esc`, `Tab`, `Ctrl`, `Alt`, arrows, symbols) above the soft keyboard and a native Files drawer (`mygo.Dialog.Open`, `SaveCopy`, `Share`).

## Files over SSH

Each SSH pane includes a built-in **Files** panel (`sshfiles.go`, `sshpanel.go`) sharing the pane's existing SSH connection (zero extra tunnels or permissions beyond `use-ssh`, bounded strictly by the signed-in SSH account's permissions):

- **SFTP (`github.com/pkg/sftp`)**: Starts the `sftp` subsystem lazily when opened, browsing lazily from the home directory (folders first, case-insensitive; dotfiles via **Show hidden files**). Supports folder creation, rename, confirmed recursive delete, drag-and-drop or picker upload, and download to `Downloads` or **Download to…**. Every downloaded filename is validated against local OS rules (`localName`, rejecting traversal, separators, NUL, and Windows reserved names/characters) and tagged with OS download provenance (Windows Mark of the Web / macOS quarantine). **Open in terminal** quotes safely and rejects shell-unsafe names.
- **SCP fallback**: When SFTP is disabled on the server, offers single-file path-based `scp -f` / `scp -t` transfers with OS-appropriate shell quoting (`~/` expansion preserved).
- **Transfer reliability**: Runs transfers sequentially in a dedicated SFTP channel (when permitted by the server) so cancelling interrupts stalled I/O cleanly without freezing browsing. Downloads write to a unique temporary file and rename atomically only after exact byte count, close, and (for SCP) exit verification; SFTP uploads stage to a remote temporary file and verify byte count before renaming. Name collisions prompt **Replace**, **Keep both** (`name (2).ext`), or **Skip** (per item or remaining batch), never merging folders or overwriting files with folders, and disambiguating case-colliding names on case-insensitive filesystems. Ending the SSH session ends active transfers cleanly.

## NanoKVM USB

Hosts with a **Sipeed NanoKVM USB** connected expose the wired target computer's HDMI display (UVC capture card) and USB HID keyboard/mouse (CH340 serial running CH9329 at 57,600 baud) completely independent of the host's own desktop, clipboard, or sound:

- **Device discovery & setup**: **Settings › Access › NanoKVM USB** (`nanokvm.devices`) enumerates capture cards and USB serial ports (Linux V4L2 + `ttyUSB`/`ttyACM`, Windows Media Foundation + Ports matched by USB hub, macOS AVFoundation + `/dev/cu.usbserial*`/`cu.wchusbserial*`/`cu.usbmodem*`) and auto-suggests matching MacroSilicon (`345F`) + CH340 (`1A86:7523`) pairs, along with target keyboard layout (`us`, `uk`, `de`, `fr`).
- **Local & remote operation**: Hosts can open their own NanoKVM locally without a network or password (`session::local_kvm`, defaulting to Raw MJPEG with local **Take over** priority over remote controllers). Enabling **Offer it to other devices** advertises `nanokvm` and adds `use-nanokvm` to password grants (single concurrent session; `busy` otherwise).
- **Video & input**: Captures MJPEG at up to 1080p/50 fps (1440p/30, 720p/60), decoding with `zune-jpeg` and encoding into the viewer's negotiated codec—or forwarding **Raw (MJPEG)** directly on Linux/Windows hosts for zero re-encoding on fast LANs (~50–120 Mbit/s). Sends USB HID usages by physical position, mapped layout text, absolute pointer (`0–4095`), scroll wheel (coalescing moves at ~400 frames/s while never dropping presses/keys), 1 Hz `GET_INFO` lock-LED sync, **Type the clipboard**, **Ctrl+Alt+Del**, and **Wake**. Linux users need `video` and `dialout` (or `uucp`) groups; macOS requests Camera permission on first open.
