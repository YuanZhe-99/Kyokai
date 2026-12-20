# Remote services

A controller reaches a host's own SSH server, Remote Desktop or VNC (Screen Sharing on macOS)
through a tunnel inside a Kyokai session, to the host's loopback. Nothing listens on the network
for them: the services stay where they are, reached only by whoever Kyokai admitted. A host may
also offer the computer wired to it through a NanoKVM USB ([NanoKVM USB](#nanokvm-usb)).

## Services

| Service | Permission | Standard port on the host |
|---|---|---|
| `ssh` | `use-ssh` | 22 |
| `rdp` | `use-rdp` | 3389 |
| `vnc` | `use-vnc` | 5900 |

The host connects to 127.0.0.1, then ::1, on the service's port: the standard one, or the one
its user set under Access, "Ports of this computer's services" (`access.settings`
`{service_ports: {ssh?, rdp?, vnc?}}`, a port of 0 or left out is the standard one; the status
answers the ports in effect as `service_ports`). The controller names only the service for the TCP
connection. VNC's local UDP media has separate limits (below). Home's card offers the services
that answer on those ports. Its user turns a service on
(SSH in Windows' optional features or macOS's Remote Login, Remote Desktop, a VNC server or Screen
Sharing); Kyokai never changes them.

## Admission

Each service is a permission like the others ([identity-and-access.md](identity-and-access.md)):
none implies another, and a tunnel asks for its own alone. They are listed under "With a correct
password" and off by default. Switched on there, a correct Kyokai password or a key that can
connect reaches the service without asking, and so does an unattended host; off, the host's user
is asked, who sees the service in the confirmation, and with nobody at the computer the tunnel is
refused (`absent`). A controller with neither a saved password nor a key asks without one.

A tunnel is admitted only once the host reached its service, within 3 seconds; otherwise it is
refused as `service-down`. A host serves at most 8 tunnels besides its 4 desktop sessions (more
are refused as `busy`); each keeps the host awake like a desktop session and shows in Connected
here with its service. Between two devices that both announce `move` (0.6.15 and later), a tunnel
survives a dropped or silent connection: the controller resumes it over a new connection within
60 seconds, the host keeping its connection to the service open meanwhile, and the bytes either
side missed go again first, so an SSH shell, a file copy or a Remote Desktop screen carries on
without its client noticing more than a pause ([protocol.md](protocol.md), "Tunnels";
[networking.md](networking.md), "Switching paths"). With an older peer a dropped tunnel ends, and
the client reconnects.

## Tunnels

One session carries one tunnel ([protocol.md](protocol.md), "Tunnels"): the controller names the
service in its hello, only to a host that announced `tunnel`, and the bytes then travel as
plaintexts tagged `0x05`. The core's stream queues hold 32 pieces of up to 64 KiB in each direction
between service and session and between session and GUI. A fast service waits for a slow reader.
A tunnel with no frame from its peer for 60 seconds ends. In the helper modes the helper relays
the bytes and decodes nothing.

Closing a tunnel locally interrupts a stalled write. The relay releases its reader even if the
session task is cancelled. Once the service reader ends, the bridge allows up to 500 ms for
queued writes to drain before releasing the socket.
This also applies to the SSH connection carrying SFTP. The engine skips packet reads on an
already cancelled stream. RDP and VNC allow one second for their final writes before closing the
underlying connection. Closing VNC before its receive loop starts also releases any negotiated
media. Cancelling the UDP bridge stops both video and audio readers, including idle sockets.

Only a macOS `use-vnc` tunnel carries local UDP for Apple High Performance Screen Sharing, and only
after the host's TCP bridge observes Apple Screen Sharing's plaintext `RFB 003.889\n` greeting and
verifies that an Apple media daemon (`avconferenced`, `ScreensharingAgent`, or `screensharingd`)
owns the destination UDP socket (`tunnel::bridge_vnc_udp_verified`). Unverified endpoints fail
closed and are dropped while normal RFB TCP screen updates continue; non-macOS hosts never open VNC
UDP relays. The bridge also enforces channel count (at most two), port range (`>= 1024`) and
datagram length. These datagrams travel inside the encrypted tunnel and use packet 18 on the local
API. They have no byte acknowledgements or retransmission on resume.

On the controller the GUI opens a tunnel with `tunnel.open` (`{device_id, address?, service}`)
on the local API: the engine dials the host like a desktop session, with the saved password if
there is one, else the sign-in keys, else asking; waits up to 90 seconds for the host (its user may
be asked); and answers OK, after which the connection carries the bytes as packets of kind 14
both ways, until either side closes it. A refusal names why: `unsupported` (the host announced no
tunnels: nothing was asked of it), `service-down`, `denied`, `timeout`, `absent`, `busy`,
`password`, `rate-limited`, `unreachable`, `key-changed`, `wrong-device`, `incompatible`,
`broken` or `closed` (it ended before it connected). `localapi.Client.Tunnel` returns the bytes as a `net.Conn`. `kyokai-svc ctl tunnel
--device ID --service ssh` pipes a tunnel to its standard input and output, for OpenSSH's
`ProxyCommand`:

```bash
ssh -o ProxyCommand="kyokai-svc ctl tunnel --device 482916735 --service ssh" me@kyokai
```

## Saved sign-ins

The controller keeps each service's sign-in to a host under `saved.<Device ID>` in its secrets
store, next to the Kyokai password and the key the host admitted
([identity-and-access.md](identity-and-access.md), "Saved passwords"): for SSH a user, a
password or a sign-in key, and the server's key pinned on first use; for Remote Desktop a user, a
domain and a password; for VNC a user (Apple's Screen Sharing asks for one) and a password.

| Request | Does |
|---|---|
| `credentials.set` (`{device_id, service, credentials}`) | replaces the service's sign-in — its `method` (`key`, `password`, `account` or `none`, remembered with Remember) and user included —, except that a password or a server key left out stays and an empty password is removed |
| `credentials.get` (`{device_id, service}`) | answers it, the password included; served only to the engine's owner or the helper's operator, for a client signing in right then |
| `credentials.forget` (`{device_id, service?}`) | forgets the service's sign-in, the admitted key (`key`), the Kyokai password (`password`), or everything saved for the host (no service) |

The status says only which are kept (`recent[].saved`: `password`, `key`, `ssh`, `rdp`, `vnc`), never a
secret. Private keys never leave the engine: the SSH client signs through `keys.sign`
([identity-and-access.md](identity-and-access.md), "Keys").

## Security

- A tunnel reaches a service that trusts its loopback as the host's own: a service that treats
  local connections specially (no password from localhost) grants that to every controller
  admitted for it. Its permission is therefore off by default and asks the host's user.
- Inside a Remote Desktop or VNC session the controller works through the host's own service, not
  Kyokai's capture and input: Hide Kyokai from capture and the guard on Kyokai's windows do not
  apply there, and the service's own sign-in decides what the controller may do.
- Saved service passwords stay in the engine's store and reach the GUI's client only through
  `credentials.get`, at its sign-in, for the owner or the operator; never in the status or a log
  ([security.md](security.md)).
- A NanoKVM USB gives whoever is admitted the wired computer's keyboard and mouse, even at sign-in
  or in firmware setup. Sharing is off by default. Enabling the offer adds `use-nanokvm` to the
  password grants. The host user can then turn that grant off separately to require confirmation.

## Clients

The GUI's clients (`internal/gui`: `remote.go`, `servicetab.go`, `ssh.go`, `desktops.go`,
`screen.go`) run on the controller and reach the service only through the tunnel; a service pane
is a pane like a desktop's ([gui.md](gui.md), "Connections").

- **Panes** (`openService`). Each SSH opened is a pane and a connection of its own, numbered from
  the second (SSH 2, SSH 3), within the host's 8 tunnels; a device's Remote Desktop or VNC, a
  session of its screen, is one pane, shown when opened again and connected again when it ended.
- **The link (`serviceLink`).** `Open` is the tunnel (`tunnel.open` through the engine, a
  `net.Conn` carrying the service's bytes); `Credential` and `SaveCredential` are
  `credentials.get` and `credentials.set`; `Keys` and `Sign` are `keys.list` and `keys.sign`.
  `credentials.get` runs right before a client signs in; the password goes from the answer to the
  client and is never kept in the GUI's state. `credentials.set` replaces a service's saved
  sign-in. In development `KYOKAI_DEV_SERVICES=1` replaces the engine with a stub that dials
  `127.0.0.1` (ports from `KYOKAI_DEV_SSH_PORT`, `KYOKAI_DEV_RDP_PORT`, `KYOKAI_DEV_VNC_PORT`) and
  keeps sign-ins in memory; an engine that opens no tunnels is refused, never replaced by this
  computer's own ports.
- **The sign-in method** (`signInMethods`, `signInPlan`): a pane tries nothing the person did not
  choose. With no method remembered for the device's service (a first connection, Remember off, or
  a sign-in saved before 0.5.1) it shows the form before any tunnel opens: SSH offers Key (a user
  name and this device's keys) or Password (a user name and password); VNC Password only, User name
  and password (a Mac's) or No sign-in; Remote Desktop User name and password or On the remote
  screen. A sign-in from the form that works is saved with its method when Remember is on (the
  password too, for a method that has one), so the next connection signs in the same way without
  asking; with Remember off only the user name and domain stay, and a method remembered before is
  forgotten. A remembered method that fails, or "no sign-in" meeting a server that needs one, shows
  the form again with that method chosen.
- **SSH** (`golang.org/x/crypto/ssh`), by the method alone: Key offers this device's keys — each
  an `ssh.Signer` whose signature the engine makes (`keys.sign`, the exact user-auth request; RSA as
  `rsa-sha2-512` or `rsa-sha2-256`), so a private key never reaches the GUI — and never a password;
  Password never offers a key: the password also answers keyboard-interactive prompts that do not
  echo, but never a second time in a connection whose
  server refused it once (a Mac answers each failure about a minute late and counts it against the
  address, which for every tunnel is its own loopback). After the key exchange a refusal or a
  closed connection is a refused sign-in, and silence until the 30-second limit says the server did
  not answer. The same deadline covers opening the terminal and starting the shell. Closing the
  pane interrupts blocked writes. Moving it to another window keeps the shell and file queue.
  The server's key is pinned on first use
  (`Credentials.HostKey`, an authorized_keys line); a different key is refused before any password
  is sent, and only the key the person chose with Trust the new key is accepted instead. Every later
  key exchange of the connection (a re-key) must show the key the first one accepted, or the
  connection ends. The shell
  has a PTY of `xterm-256color` and asks for `LANG` (the interface's language in UTF-8:
  `en_US`, `zh_CN`, `zh_TW` or `ja_JP`) and `COLORTERM=truecolor`, which a server takes only as
  its `AcceptEnv` allows (OpenSSH: `LANG` and `LC_*`); MyGo's terminal (`plugins/terminal`,
  libghostty-vt) shows it with the tunnel as its `Conn`, whose `Resize` sends a window change, in
  the look chosen for the device ([gui.md](gui.md), "Terminal look"). A program in it may not write
  the clipboard (OSC 52), and Command or Control+click opens only web and mail links (`http`,
  `https`, `mailto`, `ui.SafeToOpen`): anything else a program names, a file, a share or another
  scheme, is ignored. The typed password is dropped once the sign-in ends. Its files: [Files over
  SSH](#files-over-ssh).
- **Remote Desktop** (vendored, `internal/rdp`): Network Level Authentication (CredSSP with NTLMv2)
  for User name and password, TLS alone for On the remote screen, which shows the Windows sign-in
  screen (a server that allows only Network Level Authentication asks for another method). With a
  user name or password only Network Level Authentication is asked for: a server that refuses it,
  or picks TLS alone, gets no password (`rdp.ErrNLAUnavailable`), and the form says so and points to
  On the remote screen; the password goes in Client Info only after it. The graphics
  pipeline uses H.264 on macOS (VideoToolbox) and in the Android clients library (the NDK's
  MediaCodec, decoding into an image reader), and none elsewhere. The server's certificate is accepted
  without pinning: the tunnel reaches the device's own port inside an authenticated Kyokai
  session. Keys go as scan codes.
- **VNC** (vendored, `internal/rfb`): security None, VNC password (2), Apple's Diffie-Hellman (30),
  RSA (33) and SRP (36) sign-ins with a user name and password when the server offers them; keys go
  as keysyms. A Mac signed in by someone else shares its screen (the console session). On Windows,
  TigerVNC works as installed; TightVNC and UltraVNC refuse connections from their own computer
  until "Allow loopback connections" (TightVNC) or `AllowLoopback` (UltraVNC) is on, and need a VNC
  password (UltraVNC: MS-Logon and encryption plugins off); RealVNC Server's own sign-ins (RA2) are
  not supported, only its VNC password with encryption allowed off. The pane says which: a server
  that closes before its greeting (`rfb.ErrClosedBeforeGreeting`) is named with the loopback
  setting, a refusal shows the server's own reason (`rfb.RefusedError`), and a server offering no
  supported sign-in (`rfb.ErrUnsupportedServer`, an RFB 3.3 type beyond a byte named whole) asks
  for VNC password authentication. Password only asks the server for the VNC password (2) alone,
  User name and password for Apple's SRP alone (36, or RSA 33 only beside 36), never falling back
  to Diffie-Hellman (30), RSA alone, the VNC password or no security, which would show the password
  to whatever answers on the port (a Mac offering only those needs Password only), No sign-in for no
  security alone; a server's desktop larger than 8192 a side or 32 megapixels is refused, and data
  either client cannot read ends only its pane, with a note (a panic is recovered per pane); a server
  that needs a sign-in it did not get asks for another method, never after a blank attempt that a
  Mac counts as a failure, and a server that closes the connection during a sign-in (`rfb.ErrSignInDropped`, what a
  Mac does to repeated failures) is a refused sign-in.
- **Both pictures** (`screenClient`): the framebuffer is converted to RGBA on the protocol's
  goroutine and shown on the main thread — fitted, at 1:1 physical pixels on Retina/HiDPI displays
  in Original size (or 1:1 logical points with High-DPI off), or dynamically resized to the pane's
  physical Retina/HiDPI pixels; Display also offers High-DPI (Retina), remote UI Scale (`Auto`
  matching the controller display, or `100%`–`300%`), fixed resolution presets (`1280×720` to
  `3840×2160`), Scroll direction (`Standard` or `Reversed (Natural)`), hardware codec, audio mute
  (RDP and Apple High Performance Screen Sharing AAC-ELD where decoded by the platform),
  multi-display switching, and the connection overlay, saved per `(device, service)` in `gui.json`
  (`service_viewers`). The toolbar docks automatically into the middle of the pane header when
  width allows, drags horizontally along the top edge (`ToolbarAt`), folds (`Folded`), and returns
  to floating in full screen. Apple Screen Sharing virtual displays use 2× Retina density with 2×
  cursor compositing, RDP sends physical pixels with `DesktopScaleFactor`, and standard VNC
  (`ExtendedDesktopSize`) keeps 1:1 physical pixels under `Auto` or scales by `100 / Scale` under
  explicit scale overrides. The pointer and its buttons go in the other desktop's pixels; discrete
  wheel notches scroll 20 pixels a notch and precise trackpad events preserve pixel-level continuous
  deltas (`flags = 2` on Apple `0x17`). In Map and Translate the
  keyboard grab takes keys as for a desktop (`App.takeKey`); in Legacy named keys go with their
  modifiers and text as text; in every mode the controller's input method is off in the picture,
  as in a desktop's. The clipboard's text crosses while the pane is in front (polled locally while
  focused, skipping Kyokai secrets, resolving promised macOS pasteboards and supporting UTF-8 on
  standard VNC, with a brief bottom-center update bubble naming the direction and preview).
  Local polling and refocus share one reader. A later remote copy invalidates a slow local read.
  The GUI filters its own credential copies using [local markers](security.md#clipboard).
  RDP discards pending text replies after the local or remote clipboard changes. VNC applies the
  same 100 MiB limit to standard and extended cut text. An Apple pasteboard must expand to its
  declared length. For audio, the RDP client carries fractional sample counts across packets
  until the format changes and clears the active indicator when the session closes.
  Apple media audio waits up to 20 ms for missing packets and holds at most 32 packets. Each
  packet keeps its original arrival time across consecutive gaps in the sequence.
  Actions has Type the clipboard (this computer's clipboard text typed as keys: Remote Desktop by
  scan codes and Unicode key events, VNC by keysyms) and Ctrl+Alt+Del.
- **Sign-ins kept**: see the sign-in method above; SSH also saves the server's key pinned on first
  use, with the remembered method and user when the key is new to a remembered sign-in.


### On Android

On Android (`cmd/kyokai`), `internal/engine` runs in-process (`host.serve = "none"`), and
`internal/gui` drives the same Go SSH (`sshDial`, `remoteFiles`), Remote Desktop (`internal/rdp`,
decoding H.264 through NDK `AMediaCodec`) and VNC (`internal/rfb`) clients directly over the local
API's tunnels (`openTunnel`), signing SSH keys with `keys.sign` and saving credentials with
`credentials.set` by the same rules as the desktop. SSH sessions provide an extra-key bar (`Esc`,
`Tab`, `Ctrl`, `Alt`, arrows, symbols) above the soft keyboard and a Files drawer (`mygo.Dialog.Open`
for uploads, `SaveCopy` and `Share` for downloads).

## Files over SSH

An SSH pane's files panel (its header's Files button; `internal/gui`: `sshfiles.go`,
`sshpanel.go`) shows the server's files and copies them both ways over the pane's own SSH
connection. It opens no tunnel of its own (it does not count against the host's 8), asks for no
permission beyond `use-ssh`, and can do only what the account signed in may do on the server —
what its shell can reach already. Nothing changes on the host: its engine passes the bytes
through the tunnel as it does the shell's.

- **SFTP.** The first time the panel opens, it starts the server's `sftp` subsystem
  (`github.com/pkg/sftp`) on a channel of the pane's connection, at the account's home folder
  (the server's working directory). Folders are read as they are opened: folders first, then by
  name ignoring case; names starting with "." only with Show hidden files (`gui.json`
  `hidden_files`). It makes folders ("New folder", then "New folder 2"…), renames (a name taken is
  refused, as are an empty name and one holding `/`, `\` or NUL), deletes after asking (a folder
  with all it holds), uploads files and folders (chosen, or dropped on a folder of the tree, or on
  the tree for the folder shown) and downloads them, to the Downloads folder in the home folder
  (made when missing) or to a folder chosen with Download to…. Every name the
  server gives must be a plain name on this computer (`localName`: no `/`, `\`, NUL, `.` or `..`;
  on Windows no device name, `:` or trailing dot or space): a download holding another fails with
  "A name there can't be a file name on this computer", having written nothing outside the folder
  chosen. Downloads carry the system's mark for files from elsewhere (Mark of the Web on Windows,
  quarantine on macOS), so running one asks first. A listing ends with the connection and after a
  minute at most. Open in terminal types `cd` only for a folder whose name no shell reads as more
  (no control characters; on Windows no `"`, `$`, `` ` ``, `%` or typographic quotes, which PowerShell reads as `"`), and otherwise says so.
- **SCP.** Where the server refuses the SFTP subsystem, the panel says so and copies by path with
  SCP, one file at a time (`scp -f path`, `scp -t folder`; a folder is refused): a path typed is
  downloaded (the server must send that very name), and files chosen are uploaded into the folder of the path typed (a path ending in
  `/` is that folder), replacing a name taken there, which SCP cannot look at first. The path is
  quoted for the server's shell: in double quotes on a Windows host (as the device says it runs),
  in single quotes elsewhere, a leading `~/` left for the shell to expand.
- **Transfers** run one at a time, in the order asked. Transfers lists each with its progress and
  speed: Cancel while it waits or runs, Show in folder once a download is done, Try again after
  one failed or was canceled — a new transfer the person asks for: nothing is resumed or sent
  again on its own. Canceling a queued item leaves its destination alone, even for an empty file.
  Each download uses a unique temporary file in the destination folder. It replaces the target
  only after the byte count matches and the file closes successfully. SCP also requires the final
  acknowledgment and a successful command exit. SFTP uploads use a temporary file on the server
  and check the byte count before renaming. If the server cannot rename over an existing file,
  replacement fails and the old file stays. A lost connection can prevent cleanup on the server.
  SFTP transfers use a separate channel on the same connection so canceling one can interrupt a
  stalled request. If the server refuses that channel, the transfer shares the browser channel
  and cancellation may have to wait for a reply. Replacing a folder still removes the old tree
  before copying its contents. Canceling cannot restore that tree.
  SCP uploads write directly to the server, which controls cleanup if interrupted.
  A name taken where a file or folder goes is
  asked over the pane: Replace (a folder there is replaced, never merged; a file never replaces a
  folder nor a folder a file, which go beside it instead), Keep both (`name (2).ext`), or Skip, for
  this one or for the rest of what the same action started. Inside a folder downloaded, names that
  meet in one file (differing only in case) go beside each other, never over. The tree
  marks a path being uploaded ↑, downloaded ↓, or whose transfer failed !.
- When the pane's connection ends, its transfers end with it; the next connection starts with an
  empty panel.

## NanoKVM USB

A host may offer the computer wired to it through Sipeed's NanoKVM USB: a UVC capture card for
that computer's HDMI output and a CH340 serial chip that types and points on it through its USB
keyboard and mouse (the CH9329 command frames at 57,600 baud). A controller sees and operates that
computer in a pane of its own, as a desktop; nothing of the host's own screen, input, sound or
clipboard reaches it.

- **Choosing it.** Under Access, "NanoKVM USB", the host's user chooses the capture card and the
  serial port and turns "Offer it to other devices" on (`access.settings`
  `{nanokvm: {on, video, serial, layout}}`, `layout` `us`, `uk`, `de` or `fr`; on without both is refused; the status says `nanokvm`).
  `nanokvm.devices` lists this computer's capture cards and USB serial ports (`{video, serial,
  suggested}`, each port `{id, name, nanokvm}`) and suggests the pair that looks like one NanoKVM:
  the MacroSilicon capture chip (USB vendor 345F) and the CH340 (1A86:7523) on the same hub, or
  the only one of each. Linux lists V4L2 capture nodes and `ttyUSB`/`ttyACM` ports from sysfs;
  Windows, Media Foundation's video capture devices and the Ports class, paired by their hub in the
  device tree; macOS, AVFoundation's external devices and `/dev/cu.usbserial*`,
  `/dev/cu.wchusbserial*` and `/dev/cu.usbmodem*`, paired only when there is one of each. Nothing
  is offered until the host's user turns it on.
- **On this computer.** Its own user opens it too, without a network session, a password or a
  permission, as soon as its devices are chosen (offered or not): `session.connect` to this
  device's own Device ID with `nanokvm` (`session::local_kvm`) lists a controller session whose
  host side runs in the same engine, the two joined in memory. Raw is its Auto (where the host
  can send it): nothing is encoded or sent over a network. The host's user always wins: while a
  controller's NanoKVM session is connected the request answers `nanokvm-in-use`, and with
  `take_over` it ends that session first and opens the serial port once it is free (3 seconds at
  most, else `service-down`); while it is open or opening, controllers asking for it are `busy`.
  Home's This device card (Open), Access (Open), the + picker's This computer row and search open
  it, as a pane named This computer.
- **Admission.** Its permission is `use-nanokvm`, asked for alone like a service's. Offering it is
  letting a correct password or an authorized sign-in key use it: turning the offer on adds
  `use-nanokvm` to "With a correct password" (whose tile can still change it on its own), turning it
  off takes it out (`Access::set_nanokvm`); without a password or key the host's user is asked. A host that does not offer it refuses as
  `service-down` before anyone is asked, and so does one whose serial port does not open (another
  program holds it, no permission); one session at a time (`busy`). Its verdict carries no resume
  token: a dropped session ends and the viewer connects again. The controller names it in its
  hello only to a host that announced `nanokvm` ([protocol.md](protocol.md), "NanoKVM sessions");
  Home's card and the + picker offer it while the host's status sample says `nanokvm` and the saved
  sign-in grants it.
- **The picture.** The host reads the card's MJPEG at 1920×1080 or the size it gives, at its
  fastest rate (V4L2 on Linux, Media Foundation on Windows; AVFoundation on macOS, which decodes
  it); a picture that is not one whole JPEG (the first after it opens) is dropped. By default it
  decodes them (zune-jpeg) and encodes them like a screen, in the codec the viewer chooses, with
  the same QoS and acknowledgements, an unchanged picture not encoded again. **Raw** — the codec
  `mjpeg`, offered by a Linux or Windows host to a controller that decodes it, never chosen by
  Auto — sends the card's JPEG as it comes, each a key frame, at the viewer's frame-rate cap: no
  encoding on the host and no second compression, but some 50 to 120 Mbit/s at 1080p with no
  bitrate control, for a local network. A card that does not open shows the placeholder
  `nanokvm`, tried again like a screen.
- **Input.** Keys by position go to the wired computer as USB usages (US positions, which its own
  layout reads), keys by name with their modifiers, text typed as the wired computer's
  keyboard layout types it — "Keyboard layout" under NanoKVM USB: US (as before), United
  Kingdom, German (QWERTZ) or French (AZERTY), with Shift or AltGr; characters without a key
  there and those only a dead key types are skipped —, the pointer absolute across the picture (0–4095)
  with three buttons and the wheel. Moves are merged while the serial line is busy (it carries
  some 400 frames a second); presses, releases and keys never are. Every second the host asks the
  device how the wired computer stands (GET_INFO): its Caps Lock and Num Lock are brought in line
  with the controller's before a letter or a keypad key, as on a desktop. Actions has Type the
  clipboard (as text, above), Ctrl+Alt+Del and Wake (a Shift press); everything held is released when the session ends.
- **Platforms.** On Linux the engine's user needs the capture card (the `video` group, or the
  seat's) and the serial port (`dialout`; `uucp` on Arch). macOS asks for the Camera the first
  time a card opens (`NSCameraUsageDescription` and `com.apple.security.device.camera`). In the
  helper modes the engine opens the devices itself.
