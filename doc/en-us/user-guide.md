# User guide

Kyokai lets you see and operate another computer, and lets an AI operate a computer for its user —
always on the computer being operated, with that computer's own AI provider key. This guide is
for the people using it; how it works is in the other pages of this folder.

## Install and start

On Windows, run the installer: it installs for your user only and asks for no administrator rights.
On Linux, install the Debian package, or run `install.sh`, which installs Kyokai for your user in
`~/.local` and keeps it up to date, or start the AppImage; GNOME shows the tray icon only with its
AppIndicator extension.
Kyokai starts with its window and an icon in the notification area; closing the window keeps it
running there (**General** can make the close button quit instead). Kyokai does not start
with Windows unless you switch on "Open at login"; started at login, it opens no window and waits
in the notification area (the menu bar on a Mac), unless you switch off "Start in the tray when opened
at login". **About & updates** can install updates on its own — when the computer is idle, or every
day at an hour you choose — but only while nothing is connected, no request waits and no AI task
runs; Kyokai restarts into the new version as it was, in the tray if it was there.

The first time Kyokai starts, a short tour shows what it does, step by step: networks, connecting,
letting others in, AI, how far others reach while nobody is at the computer, and keeping it awake
(on Windows, that a computer needs a monitor or a dummy plug to show a picture, else Remote
Desktop or a virtual display driver). **Skip** asks first, then starts with No privileges, which
needs no administrator. **General**, **Show the tour again**, shows it later; closing it then
changes nothing.

The window is a sidebar and, beside it, panes: Home, and each connection. The gear at the bottom of
the sidebar opens **Settings** over the whole window: **General**, **Access**, **Network**,
**Security & privacy**, **Run mode**, **AI providers** and **About & updates**; Escape or × closes it.
Beside the gear, the appearance follows the system or stays light or dark, and the networks'
state opens Network. The magnifier there, or Ctrl+K (⌘K on a Mac), searches the devices, the open
panes, the settings and a few actions: type a few letters, choose with ↑ and ↓, and press Enter.

On macOS, open the disk image and drag Kyokai to Applications. Kyokai is signed but not notarized
by Apple, so macOS may call the downloaded app damaged: run
`xattr -dr com.apple.quarantine /Applications/Kyokai.app` in Terminal once, then open it.
Its first-run tour asks for **Screen Recording** (so others can see this screen),
**Accessibility** (so they can use the mouse and keyboard) and **Input Monitoring** (so your own
keyboard and mouse pause an AI task, and Control+Option+Shift+Esc stops it). Allow them in System
Settings, Privacy & Security; **Privacy permissions** on Home and in Access shows what is still
missing and opens the right page of System Settings with **Allow…**. A permission you allow counts only after Kyokai
starts again: click **Reopen Kyokai** on its row. Allow Kyokai to use its
Keychain item too (**Always Allow**); if you denied it, **Allow…** on the Keychain row asks again.

Kyokai keeps its secrets — this device's identity, passwords, keys — encrypted with your Windows
account. If that is not possible, Home says so: the Device ID then changes on every start.

## This device

Home shows **This device**: the Device ID, nine digits that others use to reach this computer, and
the **Temporary password**, hidden until you choose Show. The temporary password changes every
time Kyokai starts and whenever you choose **New password**; give it only to someone you want to let
in. Access can also set a permanent password, for devices you trust over time.
Security & privacy, Device identity, sets this computer's **Friendly name**, which others see beside the
Device ID once they have logged in; left empty, it is the computer's name. Turn on **Show in my
networks** for the devices of your networks to see it before they connect, too.

## Join a network

Devices find each other through EasyTier networks. In Settings, **Network**, choose **Add a
network** and enter the **Servers** (one address per line), the **Network name** and the **Network
secret** that whoever runs your network gave you, optionally a name to show for it, and save: the
device joins it at once. You can keep up to 8 networks and join several at the same time (each
has its **Join** switch); this device has the same Device ID in all of them, so a device in any of
your networks reaches it. Each network shows its state, this device's address in it and the
Kyokai devices it can reach, directly or through a relay. A device's announced ID is only a hint:
who a device is gets proven when you connect. Connecting by Device ID tries every joined network
that lists the device, direct paths first. **Edit** changes a network; **Remove** leaves it and
forgets its settings.

**Runs on** chooses what your networks run on: **Kyokai Network**, built in, or an official
EasyTier release, which Kyokai downloads from EasyTier's GitHub releases and checks when you
choose it. With EasyTier, each network's **Edit** also shows **EasyTier options**, TOML for that
core (listeners, MTU, its `[flags]`); the servers, name and secret stay in their own fields.
Switching back to Kyokai Network asks first only when a network has such options, and removes
them; without any, you can switch back and forth freely. Other devices reach this one through
EasyTier only while no other program here uses port 47310 (the network then says so).

Connections go through the server unless you switch on **Try direct connections** (under Advanced in Network; it applies
at once), which is faster where both networks allow it; Windows may then ask to let Kyokai through
its firewall, and a Mac to let it find devices on the local network. On one network it is enough on
one of the two computers; turn it on on both for computers on different networks. Each device in
the list has Copy and Connect. Without a network you can still connect by address (below).

## Control another device

Under **Connect to a device** on Home, enter the other device's Device ID and choose **Connect**
(or press Enter), or choose **Connect** on its card under **Devices** (a green dot means it is on
your network; **Online** shows only those). By default you ask to see the screen, use the mouse
and keyboard, share the clipboard and copy files. **Open as** chooses what Connect opens: the
**Desktop**, its **SSH**, **Remote Desktop** or **VNC** (see below), or an **AI task**, which asks
for the AI permissions as well, as **Connect with AI** in a device's ⋯ menu does. Switch on
**Others in my networks** to also see the Kyokai devices your networks reach that you never
connected to, each with Connect. The connection opens as a pane of its own, listed in the sidebar.
The **+** at the top of the sidebar opens one from anywhere: choose what to open — **Desktop**,
**SSH**, **Remote Desktop**, **VNC** or **AI task** —, then the device (type to find it by name,
Device ID or address; a device that does not offer that kind is greyed and says so), whether it
opens **On its own** or **Beside current**, and open it.
While the other computer's user is asked, the pane offers to enter its password instead; with
**Remember password** it is kept (encrypted) for next time, and Security & privacy, **Saved
passwords and keys**, forgets it. With
the right password you are in at once with what the other computer lets a password grant; for
anything more its user is asked. The other computer's user chooses what to allow:

| Permission | Lets you |
|---|---|
| See the screen | watch the other computer's screen |
| Use the mouse and keyboard | operate it from the picture |
| Share the clipboard | copy text on one side and paste it on the other |
| Copy files | copy files or folders on one side and paste them on the other (up to 1000 items and 1 GiB at a time) |
| Run AI tasks | give the other computer's AI a task and steer it |
| Approve AI actions | answer the approvals of those tasks |

Once connected, the pane shows the other screen; click a connection in the sidebar to show it, and
**Hide the sidebar** at its top keeps only its icons; double-click it to hide the sidebar
altogether, its button then at the start of the top-left pane's header, where a click brings it
back. To see several at once, choose **Split
right** or **Split down** in a pane's header and pick another open pane, or **Open a device…** to
open one there, or drag a pane by its
title (or its row in the sidebar, or a window of its own) onto another: drop it at an edge to show
it beside, above or below that one (up to four, in any arrangement), and the sidebar lists them
together as one group. Two panes of the same group only swap places: drag one onto the other and
drop it on **Swap places**. The one you click in takes the
keyboard, and **Maximize** in its header shows it alone until **Restore**; dropped on the sidebar,
a pane leaves its group. Drag a pane out of the window, or choose **Open in a window of its own**
in its header, for a window of its own; **Back to the main window** in that window's header, or
dragging it back onto the main window, returns it. The toolbar floating
over the top of the picture holds the controls — or, when the pane's header has room, sits in the
middle of the header, leaving room on either side to move the window; rest the pointer on an icon to see its name. Drag
it by its grip at the left end to wherever along the top edge suits you, and fold it with ⌃ to a small handle;
Kyokai remembers both. **Display** chooses the screen when the other computer has several (or opens another of them in a
new pane beside this one, so each screen shows in a pane of its own), and
**Fit** (the whole screen in the window) or **Original size** (one point per pixel of the other
computer, with scroll bars to drag when it is larger than the window). **Quality** sets
**Faster**, **Balanced** or **Sharper**, a frame-rate cap, the **Resolution** where the other
computer runs 0.6.15 or later (**Auto** sends up to 4K where both computers handle it in hardware,
else 1080p; **Native** sends the screen as it is; 4K, 1440p, 1080p and 720p are ceilings, never
enlarging the picture) and the **Codec** (**Auto** lets the
other computer choose; the list shows what both computers support). Beside the icons the toolbar
says whether the connection is **Direct** or **Relayed**; its tooltip shows where the time goes.
When the connection is relayed although the other computer is on your local network, the picture
offers **Connect directly**, which turns on Try direct connections, or **Not now**.
**Full screen** fills the display.
Click the picture to use the mouse and keyboard there; Kyokai's own windows on the other computer take your input only
where its user turned off **Hide Kyokai from screen capture**, and not while a connection request or an AI approval waits
there. **Actions** can **Lock screen**, send **Ctrl+Alt+Del** (when the other computer runs
Kyokai as a helper) and **Block their keyboard and mouse** while you work, or turn on **Privacy mode**, which also
blacks out their screen while you still see it; its user can always lift both with
Ctrl+Alt+Shift+Esc or Ctrl+Alt+Del. **Keyboard** chooses how your keyboard reaches the other
computer: **Map** (the default) sends each key by its place, so the other computer's layout
decides what it types and shortcuts such as the Windows key, Alt+Tab or Cmd+Tab go there too;
**Translate** types with your own layout; **Legacy** sends only the keys the viewer window
receives. On a Mac, Map and Translate need **Accessibility** for Kyokai in System Settings,
Privacy & Security; on Linux under GNOME on Wayland, GNOME asks once whether Kyokai may inhibit
shortcuts: allow it, so that the system's shortcuts reach the other computer. Your own input method is off inside the picture, in every mode (only there;
elsewhere it works as usual): to type Chinese or Japanese, use **Map** and the other computer's own
input method — switch it on there, for example with Win+Space. If the connection stalls, typing pauses
(the toolbar's light turns red and says Paused) instead of arriving late, and your own keyboard keeps working. Between a Mac and Windows, **Swap Ctrl and Cmd** (on by default) makes
your usual shortcuts work there: Cmd+C copies on a Windows PC, Ctrl+C on a Mac. Keys go there
while the pointer is anywhere in the connection's pane, its toolbar too; with connections side by
side, to the one under the pointer. Move the pointer out of the pane (to the sidebar, for example)
to type in Kyokai itself; a menu opened in the pane gets the keys while it is open. In Map and
Translate two dots under the toolbar's **Keyboard** icon say how it goes: the first is green while
Kyokai holds your keyboard, the second while your keys reach it. An amber second dot means some keys
are not getting through — for example while another app (Terminal's secure keyboard entry, a
password prompt) keeps the keyboard to itself; its tooltip says why. Kyokai then sends those keys
as **Legacy** does and takes the keyboard again on its own. You hear what the other computer plays (or the input
its user chose in Access, **Sound to share**, such as a microphone; a Mac asks for its
Microphone permission then); **Sound** in the toolbar turns it off. **Clipboard** pulls out the
clipboard panel: **Share the clipboard with this device** turns sharing off or on for that device,
and below it is what crossed the clipboard while its pane was in front — from that device or from
this computer, newest first, with **Copy** for text — kept only until the pane closes. With several
devices connected, only the one whose pane is in front (in the Kyokai window you used last) shares
the clipboard; switching to a pane sends what you copied meanwhile. Quality, frame rate, resolution, Fit or
Original size, codec, sound, the swap and the clipboard switch are remembered for each device. While you are connected the other computer does not go to
sleep by itself, and a screen that was dark already is woken. If the picture does not come, the
other computer keeps trying to bring it back by itself, and the picture area says what is happening
there (its screen asleep, Kyokai Helper getting ready, the picture starting again); when it says
the screen is asleep or off, **Wake it** wakes it for you. When it cannot come, or has not come for
ten seconds, **Reconnect** under it connects again without closing the pane. Closing the pane (×) disconnects; when a connection ends, its pane says why and offers
**Reconnect**. A connection that drops reconnects by itself for a minute without asking again.
Closing a window disconnects its panes: Kyokai asks first when that ends two connections or more, or
one you cannot see; with **Quit** chosen for the close button, closing the
main window asks while any connection is open, then quits.
**Remove** in a device's menu takes it off Home and forgets its saved password. **Rename…** gives
it a name of your own, shown only on this device; leave it empty to use the device's own name
again.

### Connect by address

On the same local network, over Tailscale, or wherever the other computer can be reached, you can
connect without joining a network: enter its IP address or domain name (add `:port` when it is not
47310) instead of a Device ID and choose **Connect**. Kyokai first asks who answers there, then
connects to that device; its card then keeps the address among its routes. The other computer must allow it:
Network, **Accept connections by address** (off by default). It accepts them only from the
listed address ranges — by default local networks and Tailscale — and still needs a password or
its user's approval. Windows may ask to let Kyokai through its firewall.

### Several ways to reach one device

A device can be reached through the Kyokai network and any number of addresses — its LAN address
at home, a public address or domain name, a Tailscale address. Open its card's ⋯ menu →
**Addresses…** to add or remove them; each shows its delay now, when it was last used and the
speed it reached. The line under the device's name shows the route a connection would take and
opens a menu: **Auto** (the default) picks, at every connection and reconnection, the route that
answers fastest, passing over one that was slow or failed lately; or choose the Kyokai network or
one address to use only that. A connection that drops reconnects over the next-best route under
Auto; a working one is never moved. The viewer's path badge shows the route in use.

### SSH, Remote Desktop and VNC

A device running Kyokai 0.4.1 or later lets you reach its own SSH, Remote Desktop or VNC (Screen
Sharing on a Mac) through Kyokai, with no port opened to the network. Its card on Home shows
**SSH**, **Remote Desktop** or **VNC** for the services it has switched on and lets you use
without asking, and its ⋯ menu offers every service it has switched on (its NanoKVM USB too), even
those its user must allow first. Each opens as a pane like a desktop's; SSH opens a new pane each time, so you can
have several shells on one device (SSH 2, SSH 3). Its user allows each one like any other
permission (Access, **With a correct password**, has a tile for each, off by default).
The first time, Kyokai asks how to sign in before it connects: for SSH with **Key** (your keys, see
below) or **Password**; for VNC with **Password only**, **User name and password** (a Mac's) or
**No sign-in**; for Remote Desktop with **User name and password** or **On the remote screen** (the
Windows sign-in screen). With **Remember**, the next connection signs in the same way without
asking, and asks again only if that fails. The first time, Kyokai also remembers the SSH server's
key, and if it ever changes, it sends no password and asks whether to trust the new one. If the
other computer runs a service on another port, its user enters that port under Access, **Ports
of this computer's services**; you only pick the service. The
picture of Remote Desktop and VNC fits the window or shows at its original size (**Display**),
takes the keyboard like a desktop's (**Keyboard**), sends **Ctrl+Alt+Del** from **Actions**, types your clipboard's text with **Type the clipboard** there
(for a field that refuses pasting), and
shares the clipboard's text while its pane is in front.

### Files and the terminal over SSH

An SSH pane copies files too, with no extra permission: what the account you signed in with may
do there is all it can do. Click **Files** in the pane's header. **Files** shows your home folder
on that computer: open a folder with its arrow, go into it with a double click, and right-click
anything to **Download** it (into your Downloads folder), **Download to…** a folder you choose,
**Rename** it, **Copy path**, **Open the folder in the terminal** or **Delete…** it (Kyokai asks
first; nothing goes to a trash). Drop files from your desktop or Explorer or Finder on a folder to
upload them there, or use **Upload**. **Transfers** shows each copy with its progress; **Cancel**
stops one, **Try again** starts it anew. If a name is taken, Kyokai asks: **Replace**, **Keep both**
or **Skip**, for one file or for the rest. If the other computer's SSH has no SFTP, the panel copies
by path with SCP instead: type the path of a file to download, or choose files to upload into a
folder.

The panel's **Settings** tab sets how that device's terminal looks — its themes for light and dark
mode (Kyokai's or any of Ghostty's), font, text size and cursor — with a preview; what you leave at
**Default** follows Settings › General › **SSH terminal**, which sets it for every device.
**Use the defaults for all** forgets the device's own choices. Press ⌘F on a Mac, or Ctrl+Shift+F
on Windows and Linux, to find text in the terminal. To see colors from the other computer's shell,
turn them on there (for example `ls --color` on Linux, `ls -G` on a Mac); Kyokai does not change
that computer's settings.

### NanoKVM USB

A device with a Sipeed NanoKVM USB plugged in can let you use the computer wired to it — its HDMI
screen through the NanoKVM's capture card, its keyboard and mouse through the NanoKVM's USB — even
when that computer runs nothing of Kyokai's, or is in its firmware setup. On that device, open
Settings › Access, **NanoKVM USB**: Kyokai suggests the capture card and serial port it found
(**Look again** after plugging it in). To use it on that device itself, press **Open** there or
on Home's **This device** card: no password, no network, and the picture as the card gives it. To
let others use it, turn on **Offer it to other devices**; then
from another device choose **NanoKVM USB** in Open as, on the device's card or in its ⋯ menu; its
user allows it like a service (Access, **With a correct password**, has a tile for it, off by
default). It opens as a pane beside the device's own desktop, one at a time; if you open it on the device
while someone uses it, **Take over** ends their session. In **Quality**,
**Codec**, **Raw (MJPEG)** sends the capture card's pictures as they are: sharper and lighter on
that device, but heavy on the network (up to about 100 Mbit/s), so for a local network. Text you
type goes as a US keyboard types it; **Keyboard**, **Swap Ctrl and Cmd** makes your Ctrl the wired
Mac's Command (or the other way round), remembered for that pane. On Linux, that device's user must be in the `video` and
`dialout` groups; a Mac asks for the Camera the first time.

### Status on Home

Home shows each device as a card. A device with a saved password or key that runs Kyokai 0.4.1 or
later shows four figures — processor, memory, download and its battery (else graphics, else free
disk) — updated every two seconds while Home is in front, and every five while the Kyokai window
shows something else, so they are current again as soon as you come back to Home; closing the
window stops watching. Click them to open its status in a pane
of its own: every figure in full with the last two minutes, and how long it has been up.
Values older than six seconds are dimmed with their age, and after a minute they are no longer
shown. The other computer sees who is watching in its Access settings and can turn
**See this computer's status** off; watching keeps nothing awake there.

### Sign in with keys

Security & privacy, **Your keys**: **Generate a key** makes an Ed25519 key and shows its private part once, to
copy or save (with an optional passphrase) for other SSH clients; Kyokai keeps it and never lets it
out. **Import a key** takes an existing OpenSSH or PEM key. To let a key sign in to this device, go
to Access, **Keys**, **Manage**, and **Add a key** with its public key, or **Generate a
pair** there and take the private part away. A key that can connect counts as a correct password;
switching it off keeps it but stops it signing in. **Saved passwords and keys** (Security & privacy) lists what
is kept for each device you connect to, with × to forget one — the Kyokai password, the key, or a
service's sign-in — or **Forget all**.

## Let someone control this device

Someone with your password gets in at once with what Access, **With a correct password**,
allows — the tiles turned on (by default seeing the screen, the mouse and keyboard, the clipboard and files, but no AI
tasks). Otherwise — they ask for more, ask without a password, or a known Device ID arrives with a
new key — a request appears above the panes with their Device ID, a warning in the last
two cases, and a tile for each permission they asked for, all on at first: turn off what you do not want to give, then **Allow**, or **Deny**. Devices you allowed are listed in
Access; **Remove** revokes one at once and ends its connections. There, **Ways to sign in**
chooses what lets a device in: the temporary password, the permanent password and each key that can
connect, each with its own switch, in any combination; with none on, every connection asks
you. **Connect without asking** (on by default) lets a way that is on in without asking you; switched
off, you are always asked. With nobody at the computer (Background service), only the permanent
password or a key gets in. Your own use
of the keyboard and mouse always wins over theirs and over any AI.

## Run Kyokai as a helper

**Run mode** chooses where this device runs: **Switch** on the one you want. **No privileges** (the default) needs
nothing. **Follow Kyokai** and **Background service** install a helper once, after one
administrator prompt, so the other side can also see and use sign-in screens and administrator
prompts on this computer; Background service also lets devices you allowed to connect without
asking in before anyone signs in. Everything moves along — your Device ID, trusted devices,
networks, passwords saved for other devices, keys and settings — and nothing stays behind in the
other mode. Choosing No privileges again moves it all back and removes the helper, without another
prompt. If the other mode already holds a different identity with its own settings, Kyokai asks
which one to keep. The first start of 0.5.0 removes what earlier switches left behind in the mode
not in use.

On a Mac the helper sees and controls the screen as **Kyokai Helper**, which needs its own Screen
Recording and Accessibility (Device Control and Data Access) permissions: after switching, open
**Privacy permissions** in Access, click **Allow…**, switch Kyokai Helper on in the page of System Settings that
opens, then click **Restart Kyokai Helper**. Switching back to No privileges on a Mac needs no
password.

## AI on this computer

In Settings, **AI providers**, add a provider from its template (Claude and OpenAI
are there already; OpenRouter, Gemini, Qwen, Ollama and many more are a click away, or **Custom**
for any other), enter your API key, add models by id or with **List models**, and choose the
**Model** tasks use. Other providers need a model that accepts images and calls tools. Choose also and when to be asked: **Risky steps (Auto)** (the default: it asks before terminals,
password managers, settings, installers, sending, paying and the like, and whenever it cannot tell
what an action reaches; [computer-use.md](computer-use.md#approvals)) or **Every action**. The key stays in this computer's secrets store and is never shown again or sent anywhere
but to the provider.

Then open an AI task: **+** at the top of the sidebar, **AI task**, **This computer** (or search
for **New AI task**). Describe the task in the box and press Enter, or pick one of the
suggestions. Each AI task is a pane of its own, named after its first instruction; **Rename** in
its header gives it another name, and you can open several, though one computer runs one task at
a time. While the task works you see what the model says and each action it takes; an action that
needs your approval waits in the conversation with **Allow** and **Deny**, and a card above the
panes and a notification tell you when its pane is not in view. **Pause**, **Resume** and **Stop**
sit where Send was. When the task is done, write again to continue it. A new task's pane lists
your recent tasks, here and on other computers (never screenshots); Settings, **AI providers**, clears
them, and chooses whether Enter or Shift+Enter sends.

The AI sends screenshots of this computer's screen to the provider you chose. Kyokai's own windows
are left out of them, and out of screen sharing and other remote-desktop tools too. To see and
change Kyokai through another remote-desktop tool, for example on a computer nobody sits at, turn
off **Hide Kyokai from screen capture** in Security & privacy (Kyokai asks first): the AI then sees Kyokai's
windows as well, and people controlling this computer through Kyokai can use them too. The AI never
can, and nobody can while a connection request or an AI approval waits for you.

## AI on another computer

Open an AI task on another computer from **+** (**AI task**, then the device), from **Open as**
**AI task** on Home, from **AI** on its card, or with **AI** in its desktop's toolbar, which puts
the task beside the desktop. Kyokai asks that computer for **Run AI tasks** and **Approve AI
actions** only — its user is asked as for any connection — and the task runs there with that
computer's provider and key. **Watch its screen** in the task's header opens its desktop beside
the task. Everyone connected to that computer sees the same task and the same draft as it is
typed, and so does its own user. With **Approve AI actions** you can answer its approvals; the
other computer's user can always answer them too, and sees a card above its panes while your task works there,
with **Stop** at hand. Closing the task's pane pauses the task there.

## Safety

- Using the keyboard or mouse on a computer pauses its AI task at once; moving the mouse just after
  clicking Resume or Allow does not.
- **Ctrl+Alt+Shift+Esc** stops a running AI task, as does **Stop AI task** in the tray menu. It also
  gives you your keyboard and mouse back when a controlling person blocked them.
- A person at the controlling device who uses the mouse or keyboard in the viewer takes over: the
  AI task pauses first.
- When the controlling device disconnects, its AI task pauses.
- Network membership alone grants nothing; every session needs your password or your confirmation.
- **Protected mode** (Security & privacy; needs a permanent password) leaves only the AI settings and
  AI tasks in Kyokai on this computer, for someone who should use the AI here but change nothing
  else. To turn it off, enter the permanent password in the card above the AI task.
- **No logs** (Security & privacy) keeps Kyokai from writing logs or crash reports and from keeping a
  record of connections: trusted devices and Home's devices last only until Kyokai quits, and the logs
  already written are deleted. It is a trade-off: afterwards you can't find out who connected to
  this computer or which devices it connected to, so Kyokai asks before turning it on.

## Back up your identity

Security & privacy, **Device identity**, can **Back up…** this device's identity into a file protected by a
passphrase you choose, and **Restore…** it on this or another computer, which then has this Device
ID. **Reset…** gives this computer a new identity and Device ID; devices that knew the old one see a
warning and can choose **Forget old identity**.

## When something is wrong

- "The Kyokai engine is not running.": its background part stopped; the reason is shown, and Kyokai
  starts it again. Logs are in the folder that About & updates, Diagnostics, opens; **Save logs…** there puts
  them, Kyokai Helper's included (whose folder needs administrator rights), into one file to send.
- The network shows an error: check the server addresses, the name and the secret.
- The other device is reached through a relay: turn on **Try direct connections** (Advanced in Network
  settings) on both devices; if it stays relayed, the networks block direct paths: it works, a little slower.
- A device in your network cannot be reached although it is on: if no other connection uses that
  network, Kyokai restarts its own part in it once and tries again; otherwise the failed connection
  offers **Restart network and reconnect**, which briefly drops your other connections over that
  network ([networking.md](networking.md), "One-way routes").
- An AI task stops with an error: the reason (an unaccepted key, a provider that did not answer)
  is shown with the task.
- Kyokai stops answering or closes: with logs on, `gui-crash.log` and `engine.log` in the logs
  folder (About & updates, Diagnostics) say where it was — a frozen window writes its state there after 10
  seconds. On a Mac, `kill -QUIT` and the Kyokai process number write it at once, the system keeps a
  crashed engine's report in `~/Library/Logs/DiagnosticReports` (`kyokai-svc-…`), and
  `log show --last 1h --predicate 'process == "Kyokai" OR process == "kyokai-svc"'` shows what
  macOS noted; send those with a description of what happened.
