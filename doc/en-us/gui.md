# GUI

On Android the selected device receives detailed status updates while its details are visible.
Opening a session or leaving Devices drops that request. Returning to the details restores it.
Navigation changes and background status reads share the app lock. Notifications and window updates
run after unlocking.

Android releases held keys and mouse buttons, cancels repeat and stops scrolling when a session is covered, the screen layout is replaced or the window loses focus. Input resumes on the active picture after dismissal or foregrounding. Canceling part of a gesture cannot turn the remaining fingers into a click. A mouse release uses the button from its press even if Android reports no buttons held. The viewer applies the Ctrl and Command swap once. Closing a tab discards its touch and keyboard targets.

Returning to a tab preserves the cursor position and zoom. Both the picture and the split keyboard's touchpad use the new picture's dimensions. When Remote Desktop or VNC reconnects in the same tab, Kyokai directs outstanding releases to the previous client and sends fresh input only to the new one. A closed connection cannot guarantee delivery of a release. The viewer never replays it on the next connection.

MyGo can mount a replacement picture before disposing of the old one. `bindStage` assigns each mount an ID. The first `ui.Watch` callback releases the previous picture's keys and buttons before giving focus to the new one. The keyboard can safely update its signals in this callback. A late cleanup or input callback from an earlier mount cannot act on the new picture.

When the native touch bridge is unavailable, the viewer handles MyGo pointer events directly. It tracks held buttons in both input modes. Opening a menu or replacing a picture releases the button on its original connection. Lifting the button afterwards sends no second release.

The interface is for people using Kyokai, not an engineering console (`internal/gui`).
`internal/gui/gui_test.go` renders every page in each language and theme and writes screenshots
when `SCREENSHOT_DIR` is set.

The viewer's reconnect warning uses the time of the last newly decoded screen picture. An existing
bitmap is not treated as a fresh picture, so a stale image can reach the ten-second reconnect state.

Kyokai supplies all localized text, icons, session actions and screen capture rules to MyGo-UI. The shared desktop shell mounts the tabs or sidebar while Kyokai owns pane splits, drag state and focus. Each tray panel registers its own signals with `tray.FlyoutHost`. The click router checks elapsed time even when a busy UI thread delays its timer, so two clicks more than 250 ms apart remain separate actions.

The shared settings sheet keeps device avatars, help popovers and separators between visible rows. Selecting a search result scrolls to it once and highlights the row for two seconds. An idle window dismisses toasts after four seconds. The window cancels both timers on unmount. `CommandPalette` respects the active remote keyboard target and other modal layers. `TourShell` keeps the language control mounted between steps and leaves a drag region on the first run.

The active tab, its neighbours and the copy used to measure a label have distinct keys during a switch. Terminal and remote display preferences share the same background writer. It coalesces edits, exits when idle and retries a failed save on the next edit or exit. An earlier settings page cannot undo a completed run mode change.

The GUI marks a lost status stream disconnected and waits two seconds before reconnecting. Switching engines cancels that wait. Password replies must match the current engine and password serial. A reconnect clears the previous password, key previews, pending permission choices and device caches. A late reply cannot populate a different engine's page.

## Live viewer playback

The delay in the toolbar measures the network path. Acknowledgements are sent when the last video chunk arrives, before the viewer decodes or displays it. A low delay can therefore accompany a stale picture.

The viewer keeps decoding reference frames in order. If a newer frame is waiting, it usually skips the pixel conversion. After 100 ms without a converted picture it tries to convert the next frame, independently for each display. Once the queue drains, it converts the newest frame immediately. This interval governs conversion attempts. Decoder and rendering time can still delay the picture.

The main thread takes the newest ready picture from each display in one pending update. The decoder leaves the pixels MyGo is displaying untouched until that picture is replaced, including during a stream change. When the control queue fills, the viewer retries the current quality setting and outstanding refresh requests without removing queued input. This includes returning to a hidden tab or enlarging a scaled picture. A new connection discards the old connection's pending input, including deferred moves and releases.

The media reader reuses the most recently returned packet buffer first. Each connection retains at most 32 MiB of spare packet buffers. Packets still in use and decoded picture slots are separate. On Android each successful MediaCodec output resets the wait. A timeout requires at least five consecutive empty results spanning more than four seconds. Explicit decoder errors still trigger immediate recovery.

## Windows

- **The main window** is a sidebar on the window's base — Mica on Windows 11, the sidebar
  material on macOS, the theme's background elsewhere — and beside it the panes: rounded boxes
  (rounded per "Corners at the window's" below, a border and a faint shadow) floating 8 points from the window's edges and
  from each other (`shellView`). Home, each device's desktop and each of its services (SSH, Remote
  Desktop, VNC) and a host's status is a pane (`tab`: `homeTab`, `viewer`,
  `serviceTab`, `statusTab`). Requests waiting for the
  user and a device connected here show as cards above the panes — each a pane
  of its own lined up with them (`noticeCard`), tinted in the accent for a decision the user makes
  (a request), in the warning colour for someone at work on this
  computer (a device connected here); when leftover local files or secrets from an earlier version's
  discontinued AI feature exist, a notice banner (`legacyAIBanner`) offers a **Clean up** button.
  A passing message (a toast, 4
  seconds) floats at the bottom of the window in an overlay of its own, above Settings and any other
  sheet open as it comes (`toastView`). The window
  is named after the pane in focus, again whenever a device name changes.
- **Sidebar** (`sidebarView`): at the top Hide the sidebar and + (the + picker, below), after the
  traffic lights on macOS; Home, with Kyokai's mark; "Open" with how
  many panes are open, then one entry per group in the order they opened — a pane alone as a row
  (its kind's icon, the device's name, the kind in words: Desktop, SSH, Remote Desktop, VNC), a
  group of several as a card with its devices' names ("Studio Mac + NUC") over its panes' rows —
  and last the panes in windows of their own, which a click brings forward. The entry shown
  stands out, and in a group the pane in focus in the accent's tint; a row drags its pane as its
  header does, and a pane's row ends in its × (`sbRow`), as its top tab and its header do. At the bottom: search (below), the appearance (follow the system, light and dark in
  turn — a half-filled monitor, a sun, a moon), the gear (Settings), and the networks' state as a dot and a
  word (Online, Connecting…, Could not connect, Offline; before the engine answers, Starting… or
  Engine not running) that opens Settings at Network. Hide the sidebar folds it to a rail of
  icons, a group's with its count and names in tooltips (`sidebar_rail` in `gui.json`), whose
  first button unfolds it again. A double click on either button (a second click within 500 ms,
  `sidebarButton`) hides the sidebar altogether (`sidebar_hidden`): its button then starts the
  top-left pane's header, after the traffic lights on macOS, and the panes keep the window's margin
  on that side too, their material round them as ever, unlike a window of its own; a click on it
  brings the sidebar back as it was before the double click, whole or the rail. Search's Show
  the sidebar does the same.
- **A pane's header** (44 points): the kind's icon, the device's name (at most 200 points) and
  its Device ID (or the service), which drag the pane — with room
  running short the second line gives way first, then the name, and
  what still does not fit is cut at its end rather than drawn under the buttons; an empty part
  that moves the window, a double click maximizing it, with a desktop's toolbar in its middle
  while it has room (see [Connections](#connections)); in the main window Open in a window of
  its own (not on Home), Split right and Split down — the + picker, opening beside this pane on that side;
  with other panes open, first a menu of them, the one chosen going beside this one, and Open a
  device… for the picker; greyed out, its tooltip saying why, while the pane has no room for
  that split —, in a group of several Maximize (the pane alone over its group, the
  others still running) or Restore, and close (×; not on Home alone, which has nothing to close
  to). A pane narrower than 560 points folds Open in a window of its own, the splits and Maximize
  into ⋯, each split a submenu
  of the other panes and Open a device…, or without room a greyed-out item saying why
  (`foldedButtons`). In a group the pane in focus has an
  accent edge; the focus follows the keyboard and clicks into a pane.
- **Top tabs** (`topTabsView`; Settings › General › Navigation layout, `nav_layout` in
  `gui.json`; a new install starts with them, an install from before keeps its sidebar): instead of the sidebar, a bar across the window's top — Home, + (the + picker), a
  tab per entry (a pane alone by its name, its second line in the tooltip; a group by its devices'
  names) and the panes in windows of their own; then
  search, the appearance, the gear, the networks' state and, on Windows and Linux, the window's
  buttons. The tabs never scroll: the shown one keeps its name and its ×, and a pane's tab has its × as its header does; when the others do not fit
  with theirs they all lose their names (their icon and × left, 56 points each, `tabIconXW`),
  then their × as well (their icon alone, 32 points, `tabIconW`), the name in their tooltip; when
  not even their icons fit, those nearest the shown tab keep theirs and the rest go into More at
  the bar's end (`tabMoreW`), which says how many it holds and lists them (`fitTabs`,
  `keptTabs`). Their widths with their names are measured on a copy never seen, so the form
  depends only on the window, the tabs and the controls in the shown tab, never on itself, and
  does not go back and forth. While the group shown shows one pane (alone, or maximized) and the bar has room, that
  pane's controls go into its tab and its header is not drawn (`controlsInTab`, `tabControls`):
  after its name, each after a rule, the toolbar (a desktop's,
  Remote Desktop's or VNC's, as in the header) and the pane's own buttons (Files,
  Open in a window of its own, the splits, Maximize or Restore); the tab's × closes the pane, and a
  pane maximized in a group, whose tab has none, has its own last. The tab is dragged by its name
  then. Holding them, the tab keeps 5 points above and below their highlights (40 points tall,
  `tabCtlInset`), its corners theirs plus those 5 so that the curves run alike, and the bar grows
  from 40 points to 46 (`tabCtlBarH`), with as much room above the tab, to the window's edge, as
  below it, to its pane: 5 points, the panes' own half margin counted (`topBarMetrics`; by macOS's
  traffic lights the top stays level with them and the bar ends as far below). They go there with room for the tab with them, the other tabs by their icons alone,
  48 points of empty bar to move the window by, and 48 more
  (`tabCtlSlack`); they stay until the room without those 48 more runs out, so they never go back
  and forth. So as the window narrows the other tabs lose their names and their × first, then the
  controls go to the header (and the other tabs may take their names back in the room they leave),
  and only then do tabs go into More. Each width compared is the same whichever row holds the controls — the bar's room for
  its tabs and its empty part (measured on a single `top-strip` container so `list` and `drag` trading width never spikes it), the tab's own width without them (`pillOwnSig`, measured directly from the tab title + chrome rather than subtracting `ctl`), the controls at their widest yet (`measureHeadBar` updating both the tab's `headW` and `ctlW` before signaling) —
  and the networks' state counts at its widest yet, so that something in them that comes and goes
  moves them at most once; a toolbar in a pane's header goes by its widest there too. Switching to
  another tab carries the controls along at once when they were in a tab and its own have been laid
  out before, so that no frame shows the pane with its header between; a pane shown for the first
  time lays them out in its header once. A toolbar goes there only once its width
  is known from the header; back from the tab it goes to the header, not floating, while the header
  has room for it and 48 points each side. Nothing moves while a tab is dragged, or while a menu, the
  picker, search or Settings is open; leaving the top tabs
  gives every pane its header back. A Dynamic resize host is asked once per move for the 38 points
  the picture gains or loses (the header's 44, less the 6 the bar grows).
- **Groups.** Each pane opened gets an entry of its own and shows. A pane from elsewhere —
  another entry of the sidebar, or a window of its own — dropped on an edge of another splits
  that pane there — beside, above or below it — and joins its group, so one side may hold one
  pane at full height and the other two (`split`, a tree of panes; at most four shown: over a
  group of four only the middle shows); dropped in a pane's middle it takes that pane's place, and
  that pane keeps an entry of its own. A pane of the group shown, dragged by its header or its row
  in the group's card, only swaps places with the pane it is dropped on: that pane shows one zone,
  Swap places (`viewerWindow.zonesFor`). Dropped on the sidebar's list a pane leaves its group for an
  entry of its own. While a drag is active (`attachTabDrag`), `panesView` keeps the panes' drop zones
  mounted across pointer transitions between the panes container and child zones (never clearing
  `dragged` on `area.OnDragOver(false)`) and clears `dragged` when the drag drops or ends. A group left with one pane is that pane's entry; an emptied entry goes and the one
  before it shows; with nothing left, Home shows. The dividers move, and stop where a pane would
  go below its minimum (`keepRoom`; MyGo's split keeps none of its own).
- **Pane sizes.** A pane in a group is at least 360 × 280 points (`paneMinW`, `paneMinH`), so
  that Home keeps one column of cards. A pane splits only where both halves keep that (`fits`):
  side by side from 737 points wide with its margin, above and below from 577 tall. Without room
  the split buttons and their ⋯ items grey out and say why; a pane dragged over another shows only
  the zones that fit, each named (Left, Right, Above, Below, In its place), the middle taking the
  room of the sides that do not, and a pill says which way there is no room (`dropZonesFor`; a
  pane from elsewhere only);
  anything else that puts a pane beside another (the + picker's Beside current)
  takes the other way, or an entry of its own (`sideLocked`). The main window's
  minimum follows the group shown: the sidebar or the rail, the panes' least room and the margins,
  never below 760 × 520 (`windowNeed`) — about 990 for two side by side, about 800 beside the
  rail. A window smaller than that, as when the sidebar comes back, grows on its display; when its
  display cannot hold the group (moved to a smaller display, a resolution change) the group comes
  apart into entries of their own, the pane in focus shown, and a toast says so (`fitWindow`).
- **A window of its own:** a pane dragged out of Kyokai's windows, or its header's Open in a
  window of its own, moves it into a window of its own — one pane, no sidebar, never split — whose
  pane fills it, with no margin, corners or border round it; the window closes with its pane
  (the window's ×), disconnecting it. Its header has no close of its own: in its place Back to
  the main window, while the main window is open (not in the tray), moves the pane back as an
  entry of its own and brings the main window forward (`backToMain`); dropped on the main window's
  sidebar or panes, it comes back too. Its header keeps the room of the traffic lights on macOS.
- **The + picker** (`pickerView`): a popover under the sidebar's + (the rail's), or under a pane
  header's split button. First the kind — Desktop, SSH, Remote Desktop or VNC, the one
  chosen last kept —, then a search by name, Device ID (spaces aside) or address, then the devices
  (`pickRows`) under Devices, a heading left out when only devices of the networks are listed:
  a Device ID typed that no
  device has (Connect by Device ID), or an address typed — with a dot or a colon, or a word that
  nothing else matches — (Connect by address); the devices this one
  connected to, each with its way (direct or relayed and its delay, connected, or when it was last
  connected), greyed with "… isn't available" when its status of the last minute says it does not
  open the kind (`kindOffered`: the service does not answer or the saved sign-in does not grant
  it), never for want of a status; for the desktop, last, the
  Kyokai devices the joined networks reach and this one never connected to, with a dashed icon
  and the name each shows in its networks, if it does, under In your networks. At its foot, where it opens — On its own (an entry of its own) or Beside
  current (a split with the pane in focus, or on its side with the pane whose split button opened
  the picker, which then starts at Beside current) — and Open (Open SSH, …). The
  search takes the keys as it opens, and again once a kind is chosen; ↑ and ↓ choose among the
  devices that open the kind, Enter opens the one chosen or else the first, Escape or a click
  outside closes it, and Tab reaches the kinds and the rest.
- **Search** (`paletteView`): Ctrl+K (⌘K on macOS) in the main window, or the magnifier at the
  sidebar's bottom, opens a palette 72 points from the window's top over the window lightly
  dimmed: a field that takes the keys, then the results by group, at most six each, the first
  word typed marked in their titles — This device (the temporary password to copy, while it is
  accepted, and New password; the Device ID to copy), Open panes, Devices (connect, or show the
  one open), Actions (Connect to a device: the + picker; Settings; Hide or Show the sidebar; the
  three appearances) and Settings (every setting the Settings search finds, opened on its page
  scrolled to it). Every word typed must be in a result's title, the line under it or a
  setting's words, ignoring case; titles that match come first in their group; with nothing
  typed, all but the settings (`searchPalette`). ↑ and ↓ choose around the ends, Enter or a click
  opens the one chosen (copies, for the password and the Device ID), and Escape, a click outside
  or Ctrl+K again closes it. While a desktop's picture, a Remote Desktop or VNC screen or an SSH
  terminal has the keyboard, Ctrl+K goes to that computer instead (`keysAway`); the magnifier
  still opens search. While the picker or search is open, no picture takes the keyboard
  (`covered`).
- **The window's controls:** on macOS `TitleBarOptions` uses `TitleBarHiddenInset` (with no
  hardcoded `TrafficLightPosition`), attaching an empty unified toolbar so AppKit places the
  traffic lights at macOS 27's standard inset position and rounds the window accordingly; the top
  tab bar (`topTabsView`), the sidebar's top row (`sidebarView`), the folded rail (`railView`,
  width `railMacW = 82` on macOS, `railMacWidth`), protected mode's strip and a detached viewer
  window's header (`paneHeader`) align controls to the traffic lights' vertical centre line from
  `c.TitleBar().Bottom` (`titleBarMetrics`, avoiding macOS 27 `contentLayoutRect`'s extra toolbar
  safe-area height) and stay clear of `c.TitleBar().Left`. Every non-control area of `topTabsView`
  moves the window (a double click zooms or maximizes it), and tab pills drag to reorder along the
  bar (or sidebar, `dropTabOnBar`), split or swap onto panes, or tear off outside Kyokai's windows
  into a window of their own (`tearOffTab`). With the sidebar hidden the traffic lights sit over
  the top-left pane's header, which keeps their room. On Windows the system's
  buttons would sit on the window's corner, half outside the pane, and on Linux GTK draws them
  over the pane's own controls, so on both the window hides them
  (`HideWindowButtons`) and the view draws minimize, maximize or restore, and close after a
  separator at the end of the top-right pane's header (`windowButtons`), maximize with Windows
  11's snap layouts; while Settings covers the panes they stay in that place, light over the
  dimmed window, never beside the sheet's × (an overlay; the header keeps their room unseen).
- **Corners at the window's.** On Windows and Linux every corner of a pane, of a card above the
  panes, of protected mode's pane and of the tour's takes 4 points instead of 14 (`paneCorner`,
  `paneTightRadius`): a corner that meets the window's never bulges past its curve (Windows 11
  rounds the window at 8), and the left and right corners match whatever the sidebar and the
  cards do. macOS keeps 14 everywhere, its window corners being larger; a window of its own and
  full screen are unchanged (no corners).
- **Full screen** shows the pane in focus alone, with no header or sidebar.

## Settings

- Settings opens from the gear at the sidebar's bottom, and from what leads there — the networks'
  state, a device card's Saved passwords and keys… —, never in a split
  (`settingsSheet`): the top layer, a sheet over the whole window, the sidebar included, 64 points
  from its sides, 48 from its top and 32 from its bottom, over the window dimmed. Its header says
  Settings, with × (and the window's buttons on Windows); on the left its sections — Preferences:
  General, Multi-display profiles; This computer: Access, Network, Security & privacy, Run mode;
  Kyokai: About & updates — and beside them the page chosen ([Structure](#structure)). Escape, a
  click outside it or × closes it; while it is up, no picture takes the keyboard (`covered`).
- **Search** sits above the sections: while it holds words, the settings whose title or words
  hold every one of them, ignoring case, replace the sections, titles that match first, each with
  its page (`settingsHits`, `searchSettings`; every entry shows on its page, a test checks it);
  choosing one opens its page scrolled to it and tints it for two seconds.
- **A page** (`settingsPage`) is a title and one sentence on what it is for, no wider than 720
  points, then sections: a muted title, with a note or buttons on its right, over a rounded list
  of rows (`App.section`). A row (`rows.row`) starts with an icon in a tile (a letter for a
  provider, the avatar for a device), then its title and one short sentence, and ends with its
  control; a longer explanation sits behind a small ⓘ beside the title ("How it works"), in a
  popover. A form, a list of devices or a key shown once takes a row of its own under the row it
  belongs to. What a correct password grants are tiles that toggle, four to a line (`toggleTile`).

## First run

- A fresh profile's first start is a tour in the main window, without the sidebar (`tourShell`):
  on the left, on the window's material, the step's illustration (the traffic lights over it on
  macOS); beside it a pane with the dots of the steps, the language and Skip (the window's buttons
  on Windows), the step, then Back and Continue. Each step slides in from the way it was reached;
  every page scrolls; requests and connections still show as cards above the pane. Its layout and
  drawings follow EasyTier MyGo's tour, and its design draws on Arion's onboarding (ideas only).
- The steps (`tourSteps`): **Welcome** (what Kyokai does); **Join a network** (Through the server
  or Direct as a switch the illustration follows, direct on by default and how to turn it off; the Network
  page's form to add one, or later); **Connect to a device** (Open as's five kinds, the pane in the
  illustration following); **Let others in** (this Device ID with Copy and the temporary password
  with Show, Copy and New password; with the right password or without one; the person here always
  wins); **Privacy permissions**, macOS only (Access's rows, asked here rather than at the first status);
  **When nobody is at this computer** (the three run modes by what others reach — the desktop;
  also administrator prompts and the lock screen; also the sign-in screen — chosen here, applied
  on finishing; Open at login, applied at once); **Keep it awake** (asleep, a computer is offline
  in every run mode; where the system keeps it awake, Open power settings; on Windows, that the
  picture needs a monitor or a dummy plug, else Remote Desktop or a virtual display driver; on
  Linux, that the picture is the desktop someone is signed in to and that Wayland asks once, with
  no Open power settings, since Linux desktops share no address for them);
  **Ready** (what was chosen; Finish, or Install and finish when the run mode chosen needs the
  helper: one administrator prompt, a failure shown beside the button until the next try).
- The illustrations (`tourart.go`) are drawn, not pictures: this computer in perspective, seen from
  the front left — a Windows Dev Kit, a Mac mini on macOS, a small dark box with Tux on Linux — with the system's mark lying square on
  its top (`tour.ComputerModel`, the marks from `assets/logos`); data as moving dashes, the picture in
  the accent and the input of someone let in in orange. With Reduce Motion on, nothing moves by
  itself.
- Skip asks first; Skip then starts in No privileges with every setting as it was, asking for no
  macOS permission (Home's Privacy permissions card still shows what is missing).
- Only a fresh profile — no `gui.json`, engine store or helper marker in its folder — gets the tour:
  `tour` in `gui.json` is `pending` until it is finished or skipped, then `done`; a profile from
  before the tour never sees it.
- Settings › General's Show the tour again (search finds it) shows it as a sheet over the window,
  as Settings is (`tourSheet`): each step shows the current state, with Open Network settings
  in place of the inline changes; Close, Escape or a click outside goes back to
  Settings and changes nothing; only the last step may switch to the run mode looked at.

## Structure

Home and the full host status view center their content within each pane. Both keep 24 points of padding on each side and share the available width up to 1120 points. On wider panes the extra space is split evenly. Resizing keeps the connection field and the scroll view mounted.

- **Home** (`homeView`), no wider than 1120 points (`homeMaxW`): two cards side by side (5 to 7;
  one above the other below 640 points). **This device** — the networks' state as a pill, the
  Device ID in groups of three with a copy button, then the temporary password, masked, with
  Show (Hide), Copy and New password as icons (when only the permanent password is accepted, a
  line saying so instead, or a warning that none is set; when no password is accepted, a line
  saying other devices sign in with a key or ask); a note when secrets are not persisted, and
  when the saved identity cannot be unlocked, Start over (the old store moved aside, a new
  identity kept from then on; `secrets.start_over`). **Connect to a device** — a Device ID or an
  address (an IP address or domain name, for a device that accepts connections by address;
  "Looking for the device…" while it is asked who it is) and Connect (Enter too; a Device ID needs
  a network), and **Open as**: Desktop, SSH, Remote Desktop, VNC or NanoKVM USB,
  what Connect opens (`connectAs`) — five segments, or a menu where the card
  is narrower than they need in the widest language (560 points). On macOS, while Screen
  Recording, Accessibility or the Keychain is missing, **Privacy permissions**
  under its title as Home's sections have one: a card of the rows Settings › Access lists them in
  (`privacyList`) — each its tile, one sentence and Allow, or Allowed; the longer explanation
  behind ⓘ —; a permission asked for in this run also offers "Reopen Kyokai", since macOS counts
  a new grant only in an engine started after it. In the helper modes the card says first that the
  permissions are Kyokai Helper's, and a missing one offers Restart Kyokai Helper. Below,
  **Devices** and how many, with Others in my networks (off by default,
  `others_in_networks` in `gui.json`) and All or Online beside the title: a grid of device cards
  of equal height — one per device, never one per session — each at least 300 wide, one to three
  side by side (`homeColumnsFor`). A card has a header (avatar, its name — the one given here,
  else its friendly name — its Device ID and system, its state as a pill: connected, connecting,
  online or offline, and ⋯); its route, a menu (`cardPath`): a dot and the route in use while
  connected, else the route chosen by hand ("… · chosen") or the one Auto would take now —
  "Direct · 12 ms", "Relayed · 231 ms" in the warning colour, an address "192.168.1.20 · 2 ms" —
  why the last attempt failed, or when it was last connected; the menu has Auto, the Kyokai
  network and each address with its latency now or why it does not answer, then Addresses…
  ([networking.md](networking.md), "Routes"); its live status; and its actions: Open while
  connected or connecting, else Connect (the primary button while the device is online), then as
  icons only what will work without the other device's user (`cardActions`): Remote Desktop, SSH
  and VNC for the services its status reports answering, each only when its status says the saved
  password or key grants it (`offers`); the most
  used for that device first (`Prefs.Uses`, counted on this device only), else in that order.
  Everything else stays in the ⋯ menu, which has Connect, Open Remote Desktop /
  SSH / VNC / NanoKVM USB for what the host's current status says it offers, granted or not (the
  services that answer, its NanoKVM; without a status, what its version does: `menuServices`),
  Addresses… (an editor card of Home's above the devices, like Rename: the device's
  avatar, what routes are and Route — the same choice as the route menu — across from them; every
  route with its latency, when it was last used and the bitrate it reached, Remove for an address,
  a line between each; a field to add one (Enter adds it), and Done; Home looks at the shown
  devices' addresses every 60 s while visible), Rename… (a name shown only on this device, edited
  in a card above the devices with the device's avatar, its field taking the keys — Enter saves,
  Escape leaves it; empty goes back to the device's own), Saved passwords and keys… (Settings ›
  Security & privacy), Forget old identity (after a key change) and Remove (disconnects it, takes
  it and its finished connections off Home, and forgets its pinned key, saved sign-ins and the name
  given here). With Others in my networks on, **In your networks** follows: the Kyokai devices the
  joined networks reach that this one never connected to, each once by its best way — direct
  before relayed, then the lowest latency (`networkOthers`) — as dashed cards with the Device ID
  (after the name the device shows in its networks, if it does), the network and the way with its
  latency, and Connect.
- **Live status on Home:** while the main window is open, the GUI leases a watch of the recent
  devices (`watch.set`, eight at most, renewed every 10 s): at the usual pace while Home shows (its
  Home pane shown and Settings closed), at the slow pace while it is hidden, so that coming back
  needs no new connection; closing the main window lets them go. A host whose status pane is open
  stays in the lease, first, at the usual pace, the window open or not (`watchLease`). A watched device's card shows four figures
  (`compactFigures`): CPU now, memory in use and the download rate, then the battery, else the
  GPU, else the free disk — each with its name, value and unit, and a thin bar in the metric's
  colour (CPU blue; memory green; GPU red; disk orange; network teal, its bar against the last
  two minutes' highest; battery green, orange when low). A click on them opens the device's
  **status** as a pane of its own (`statusTab`, "NUC · Status", in the sidebar like any pane):
  every metric in full after the system monitor Pulse, up to three side by side, each with its
  icon and name in its colour, its caption ("Now", "In use of 16 GB", "Free of 512 GB",
  "Downloading", "Charging"), the figure, three smaller ones (CPU: apps, system, cores; memory:
  used, available, total; GPU: average and peak of the history; disk: reading, writing, used;
  network: uploading, received, sent), and the last two minutes as a dot history — columns of
  dots, newest on the right, each lit from the bottom as far as its value reaches, the parts of a
  stacked metric in their colours (`dotHistory`); GPU and battery are hidden when the host has
  none to report, and the uptime is beside the name. Never stale data as current: a sample up to
  6 s old shows as it is; from 6 to 60 s the figures are dimmed with "Updated N s ago"; older, no
  values show, only "Status from HH:MM", and the histories are cleared. Without a sample the card
  says how the watch goes: "Getting its status…" with the loading indicator, no saved password or
  key, needs Kyokai 0.4.1 there, or refused.
- **Confirmations:** a controller waiting for this host's user shows as a card above the panes, in
  the accent: its avatar, "… wants to connect", its Device ID and whether it connected before, and
  across from them Deny and Allow (the primary button); one warning callout when it gave no
  password, when another key claims a Device ID known here, and on macOS when Screen Recording or
  Accessibility is missing for what it asks; then what it asks for as tiles that toggle, all on
  at first, as wide as the card while each keeps 140 points, else in the fewest rows, as even as
  they go (`askColumns`) — a tile switched off is left out of what Allow grants. A notification and the window coming forward announce it.
- **Connected here:** while another device is connected to this one (or resuming), a card above
  the panes, in the warning colour, names it, gives its Device ID and what it may do, and has
  Disconnect.
- **Network:** first how the networks are doing (`networkSummary`): online, connecting, could not
  connect or offline, and how many of those joined are connected. Then **Networks**, the ones kept
  (up to 8; Add a network beside the title), with a note behind ⓘ that this device has the same
  Device ID in each. Each row shows its name here (or its network name), and under it the network
  name and its live state — while connected its Kyokai devices, the virtual address, the NAT type
  in plain words and the port for direct connections while it listens; connecting; "Couldn't
  connect" with the reason in the danger colour; or not joined — then Connected, a Join switch
  (applied at once; refused with the engine's reason, after which the page reads the networks
  again) and a ⋯ menu of Edit and Remove (after a confirmation: Kyokai leaves it and forgets its
  servers, name and secret). Under a connected network, the Kyokai devices it routes to (the name a
  device gave in its last session here, if any, its Device ID, direct or relayed, latency, Copy and
  Connect; ⓘ: announced Device IDs are not proof). Add a network and Edit open the same form under
  the row: the name shown here (optional), servers (one URL per line), network name, and a
  write-only secret field (empty keeps the stored secret; a weak secret is flagged), Save (once
  there is a server and a name) and Cancel; refused settings show the engine's reason. **Other
  ways in**: Accept connections by address, off by default, and while on the accepted ranges, one
  per line, with Save and Cancel; the row warns when it cannot listen. Last, **Advanced**: Try
  direct connections (on by default; on and fixed in the helper modes; applied as it is switched,
  [networking.md](networking.md)), its ⓘ warning that it makes this device listen and easier to
  find, which a protocol choice does not; Latency-first routing; Session transport (Auto / QUIC / KCP /
  TCP); and Packet loss protection (Auto / On / Off). Between the summary and the
  networks, **Runs on** (`engineSection`): Kyokai Network (built in), then the official EasyTier
  cores this system can run, newest first, marked preview or "download"; choosing one not
  downloaded downloads it with a loading indicator, and choosing Kyokai Network asks first, naming
  each network's EasyTier options, only when some network sets any (`optionsLost`). With EasyTier
  chosen the network form adds **EasyTier options**, a TOML field, and a network whose loopback
  port is taken says "other devices can't reach this one".
- **Device names:** wherever a device appears (a confirmation, Home's devices, the panes and the sidebar, trusted
  devices, the viewer's title, the Network page) its name — the one this device's user gave it
  (`gui.json` `aliases`, never sent anywhere), else the friendly name it gives itself, and for a
  device of the networks never connected to the name it shows there, if it does (the + picker's
  In your networks, Home's Others in my networks) — goes beside the Device ID, never instead of it,
  with a round avatar (`deviceAvatar`): the vendor's monochrome logo when the device's maker,
  model, name or system (tried in that order; whole words only, so `hp` does not match `php-dev`)
  names a known maker or system (`deviceLogoName`), else the name's first letter. A pane's top tab
  shows the same logo in place of its kind's icon, with the kind (SSH, Remote Desktop, VNC, the
  NanoKVM USB, Status) in its corner, none for a desktop (`tabMark`); a device no logo matches
  keeps its kind's icon. Vendor logos are
  trademarks of their owners, used only to identify a device's maker; their sources are listed in
  `internal/gui/assets/logos/SOURCES.md` (see [packaging.md](packaging.md), "Vendor logos").
- **Access:** on macOS "Privacy permissions" first, each with Allow (ⓘ: what macOS asks and that a
  grant counts once Kyokai is reopened). **Ways to sign in**, each switched on its own and in any
  combination: the temporary password (the one shown on Home); the permanent password — "Set.",
  "Not set." or, while it is on but unset, a warning — with Set… or Change… opening a form under
  it (write-only, Save, Remove, Cancel); and Keys, how many can connect, with Manage showing each
  under it — its name with its type and `SHA256:` fingerprint, Copy public key, Remove after a
  confirmation and its own switch — then Add a key (an ML-DSA-65 public key line `kyokai-mldsa65 …` or a `.pub` file, its comment
  naming it; new `ssh-ed25519` keys are refused) and Generate a pair (ML-DSA-65; the public key may connect here, the private part shown once on
  this page and never stored). With none on, every connection asks, and with nobody at the
  computer no one gets in (a warning says so). **When the password is right**: Connect without
  asking, on by default, which admits a way that is on without asking — with nobody at the
  computer only the permanent password or a key —; while it is on, "With a correct password"
  shows what a password grants without asking as tiles (See the screen, Mouse & keyboard,
  Clipboard, Copy files, Hear sound, See status, SSH, Remote
  Desktop, VNC; See status on and the services off by default), "Anything else waits for your OK"
  beside the title. **Ports of this computer's services**: a port each for SSH, Remote Desktop and
  VNC, empty for the standard one, with Save and Cancel while edited. **NanoKVM USB**: Capture card
  and Serial port, each a choice of the devices found (the saved one, else the one picked, else the
  pair found; one that is gone shown as not connected; None found when there are none), Offer it
  to other devices (off until both are chosen; a change while it is on takes effect at once), Keyboard layout (US, United Kingdom, German, French: the wired computer's, which typed text follows), and
  Look again and Open (this computer's own, once its devices are saved; a choice is saved at once),
  with "Found a NanoKVM USB" while a pair was found (`nanokvmSection`). Then the devices watching
  this computer's status, with since when; trusted devices with their last connection and Remove;
  and **Sound**: Sound to share — what this computer plays unless an input device is chosen, a
  device that is gone shown as not connected, an input asking macOS for the Microphone permission.
- **Security & privacy:** **Device identity** — Device ID with Copy, friendly name with Save,
  Show in my networks (a switch, off by default: the devices of the joined networks see the name
  before any login, [identity-and-access.md](identity-and-access.md), "Friendly names"),
  fingerprint with Copy, from 0.8.4 the Post-quantum fingerprint (ML-DSA-65) with Copy and the
  **Require post-quantum encryption** switch ([identity-and-access.md](identity-and-access.md),
  "Post-quantum policy"), back up or restore with a passphrase through a file dialog, and reset
  after a warning; **Your keys**, Generate a key and Import a key beside the title (name, type and
  `SHA256:` fingerprint, Copy public key, Remove after a confirmation; Generate — ML-DSA-65, its
  private part shown once in RFC 9881 PKCS#8 form with Copy and Save to a file…, encrypted with the
  passphrase given, then kept by the engine; Import — pasted or from a file, ML-DSA-65, or OpenSSH/PEM
  RSA of 2048 bits or more or ECDSA P-256 or P-384 for SSH, the passphrase asked for an encrypted one;
  new Ed25519 keys are no longer generated or imported);
  **Saved passwords and keys** (each device with something kept: a chip per sign-in — the Kyokai
  password, the admitted key, each service's sign-in — with × to forget that one, and Forget all);
  **Privacy**: Hide Kyokai from screen capture — on by default, applied to the main window and
  every viewer at once and told to the engine, whose macOS capture follows it; turned off (after
  a warning), Kyokai's windows also take the input of the people controlling this device, never
  while a request waits —, No logs — off by default, turning
  it on after a warning that nobody can tell any more who connected or whom this device connected
  to, with a note when the engine in use cannot do it yet —, how secrets are kept, and Protected
  mode (only with a permanent password, after a confirmation).
- **General:** **Language and look** — the language, and the appearance (also the sidebar's
  button); **SSH terminal** — the default look of SSH panes ([Terminal look](#terminal-look)),
  with its preview; **Start and close** — open at login, off by default (started at login, Kyokai shows no
  window, only its tray icon; on a Mac as a login item, read from the launch's Apple Event while
  AppKit handles it, inside `applicationDidFinishLaunching:` (`LaunchedAsLoginItem`): MyGo's own
  check reads it earlier and always answers no), Start in the tray when opened at login (on by default), and the
  close button, then Show the tour again ([First run](#first-run)).
- **Run mode:** No privileges, Follow Kyokai and Background service as three rows, the one in use
  marked and the others with Switch (ⓘ on Follow Kyokai: the one administrator prompt and what
  moves along); switching runs in the background with a loading indicator and a toast
  ([run-modes.md](run-modes.md)); Windows and macOS; a helper behind the app has its row with
  Update. While this profile's own engine is parked (its identity moved to Kyokai Helper, which
  is gone), every page shows a card to install the helper again or start over here.
- **About & updates:** **Kyokai** — the version with Source code, and the license with Show for the
  open source notices it ships; **Updates** — a new version with Install and restart, installing's
  progress, or the version installed with Check for updates, the daily check, and Install updates
  automatically (Never, When the computer is idle, or Every day at an hour); **Diagnostics**
  — version and ABI, engine start time, run mode, data folder with Open folder, logs folder with
  Open folder and **Save logs…** (the engine's logs through `logs.read`, the helper's and its
  agent's in the helper modes, which only administrators open, and this GUI's own, into one text
  file), or "Off" with No logs.
- **Protected mode:** the main window is one pane, with no sidebar: a lock card — its shield, what
  protected mode is, and across from them the permanent password's field and Turn off (Enter too;
  a wrong password says so). Confirmations and the devices connected here still show.
- Until the engine's session is attached, pages that need it show in their place, centred,
  "Starting…" or that the engine is not running and why (`emptyState`); a profile whose identity
  moved to Kyokai Helper while the helper is gone says so the same way, with Install Kyokai
  Helper and Start over here.
- **App updates (About & updates):** a daily check (switchable) and "Check for updates" read the signed
  update of the latest GitHub release; "Install and restart" stops the engine, installs in place
  and relaunches. Development builds say they cannot update themselves. Install updates
  automatically (off by default) installs a found update without asking, checked each minute
  (`autoInstallNow`): when the computer is idle (nobody has used it for 15 minutes) or within the
  chosen hour of every day (03:00 by default), and only while no session, connection request or
  live pane is open; the daily check then runs even with its own switch off. A failed
  automatic install is not tried again until the next start; a relaunch from the tray comes back in
  the tray (`Prefs.ResumeInTray`).

## Connections

- From 0.8.4 the Display menu also offers **All displays** and **Select & arrange displays…**
  when the host announces `multi-display`: the pane then shows the chosen displays on one canvas
  ([remote-desktop.md](remote-desktop.md), "Video"). On the desktop the choice opens as a card over the
  picture; on Android it opens a dedicated full-screen touch overlay (`mobileArrangeOverlay`,
  `mobile_profiles.go`) with the interactive drag preview pinned outside the permanently mounted
  controls `ScrollView` (above on portrait screens, beside on landscape) so touch drags never fight
  scrolling and live session updates never snap scroll back to the top (the session menu sheet's
  `mob-menu-scroll` stays permanently mounted the same way). Both platforms offer a pill/chip per
  display (number, ★ Primary, size), the layouts Host layout, Side by side, Stacked and Grid, a Size
  picker (Original, Same height, Same width — scaled proportionally), an **Allow gaps between
  displays** switch (off by default: custom drags snap to the nearest touching, non-overlapping edge
  and host layouts close gaps), a preview whose tiles mark the primary display (★) and can be dragged
  into an arrangement of the person's own, and Reset to host layout (plus **Save current layout as
  profile…** on Android). Connecting to a device without a matching multi-display profile opens only
  the host's primary display (the saved multi-display arrangement stays the card's starting setup
  rather than auto-restoring on connect). A drag can also leave one pane for another of the same host
  on the desktop.
- **Multi-display profiles** (`profiles.go`, `profile_apply.go`, `mobile_profiles.go`, `gui.json`
  `display_profiles`): named arrangements for 2–8 displays created and managed under **Settings ›
  Multi-display profiles** on both desktop and Android (list with layout thumbnails, default device
  count, Edit / Rename / Duplicate / Remove, plus an inline **Add profile** card seeded from a
  remembered device with that display count or 1080p). On desktop each profile opens in its own
  **Profile editor** window (`profileEditor`, isolated signals, excluded from capture with Kyokai's
  other windows, styled with Kyokai's unified custom title bar via `TitleBarOptions`, `pe-header`,
  sticky Cancel/Done, and `windowButtons` / macOS traffic lights): an upper **Reference displays**
  strip (numbered tiles with width × height editing,
  Rotate, corner scale drag, **Reset sizes to… ▾**, and mismatch policy **Scale the display's area**
  vs **Keep the area, fit the picture** — no primary display stored, since hosts differ) above a
  **Session windows** workspace (main window splits up to 4 panes, independent **windows of their
  own**, **All in windows** / **Put a pane in the main window**, total panes + windows ≤ display
  count, drag displays from strip into/between/out of panes, per-pane Arrange and Size, **Windows of
  their own open**: **Beside the main window** or **Where they were last time**, and Advanced **Allow
  gaps**). On Android, single-pane profiles open in an in-app full-screen **Profile editor** overlay
  (`mobileProfileEditor`, pinned touch drag preview + reference display sizes/Rotate/Scale/Reset,
  mismatch policy, Arrange, Size, and Advanced **Allow gaps**; multi-pane desktop profiles are marked
  desktop-only). A device's default profile is chosen in its Home card ⋯ › **Multi-display profile**
  menu on desktop or the **Multi-display profile** card on Android's Device Detail screen; on connect
  it applies only when the host's display count matches (otherwise primary display only, with a toast
  naming the profile and counts). While connected, the desktop toolbar **Profile** button, Display ›
  **Switch profile**, and Android's session menu (`⋮`) switch layouts live without reconnecting kept
  sessions, and offer **Set as this device's default**, **Save current layout as profile…** and
  **Manage profiles…**; Android lists and applies only single-pane profiles. Independent windows set
  to **Where they were last time** snapshot each window's normal `ContentBounds()` fractions of its
  controller display's logical work area plus window state (`""`, `"maximized"`, `"fullscreen"`) —
  preserving Windows Aero Snap halves/quarters, maximized and fullscreen states across resolution
  and DPI changes, ignoring minimized bounds, and keying Windows screens by stable display label
  (`\\.\DISPLAY*`) instead of transient `HMONITOR` — only while every window of the profile is open
  (updated on move, resize, maximize, fullscreen, close and profile switch), allowing partial
  overhang (with 2-DIP rounding slack) while the window fits its display and its entire title bar
  remains on a display, and falling back to **Beside the main window** with a toast otherwise.
  The control bar shows **Legacy encryption** (amber) for a session without post-quantum encryption;
  the connection's tooltip names the encryption in use. While **Type the clipboard** is typing long
  text, a floating progress pill ("Typing… 40%") with **Stop** shows over the stage and cancels cleanly
  on Stop or disconnect without replaying after reconnect.
- One connection per device, shown as a pane from the start, as RustDesk shows a tab; a host with
  several displays may have one desktop pane per display, opened from the Display menu's "Open
  Display 2 in a new pane" (its header names the display; [remote-desktop.md](remote-desktop.md),
  "Video"). Connecting
  opens its pane in the main window, in an entry of its own, a card of Home's in its middle with
  the device's avatar and name: Connecting…; while the device's user
  is asked, "Waiting for the other device to allow it…" with "Or enter its password", Remember
  password and Connect (the waiting request is given up, so the device has one at a time); then
  the picture. When the connection ends or fails, the pane says why (a wrong password among them),
  with the password field and Reconnect. A session that failed because a network lists the device
  yet carried none of its connections ([networking.md](networking.md), "One-way routes") names that
  network and offers Restart network and reconnect. An empty password uses the one saved for the device, else
  asks its user. Closing a pane (×) disconnects, also while it connects or waits for the device's
  user: that request ends at once and never comes back as a pane of its own. How panes move,
  split and get windows of their own: [Windows](#windows). Every pane shown keeps its connection
  running; only the one in focus takes the keyboard and the clipboard; in Map and Translate the
  keys go to the pane under the pointer (anywhere in it: header, toolbar or picture), whose picture
  takes the focus with them, a pane's menu or split list taking them while open, and in
  every mode a picture (a Remote Desktop or VNC screen's too) keeps the controller's input method
  off ([remote-desktop.md](remote-desktop.md), "Keyboard modes"). A pane is a desktop or one of a
  device's services (SSH, Remote Desktop, VNC; `viewer`, `serviceTab`), one per device and kind (a
  desktop one per display, SSH any number), and every kind drags, moves and closes alike.
- A service pane ([remote-services.md](remote-services.md), "Clients") is headed by the device's
  name with the service beside it. It shows "Connecting to SSH…" with the loading indicator, then, when nothing saved
  is remembered, a sign-in form: the way to sign in (a segmented choice — SSH: Key, Password; VNC:
  Password only, User name and password, No sign-in; Remote Desktop: User name and password, On the
  remote screen), the fields that way needs (user name; domain for Remote Desktop; password), a
  hint for Key and the no-sign-in ways, Remember, and Cancel and Sign in (until the fields are
  filled, Sign in is off), then the client: MyGo's terminal for SSH,
  in the device's [Terminal look](#terminal-look), or the other desktop's picture for Remote Desktop and VNC, with
  a toolbar of Display (Fit, Original size, Dynamic resize, High-DPI (Retina), Scale, Resolution
  presets, multi-display, Hardware codec, Sound for RDP, Connection overlay), Keyboard (the keyboard
  mode), Actions (Type the clipboard, Ctrl+Alt+Del) and Full screen. When it ends it says why, with
  Reconnect, and after a server's key changed, Trust the new key.
- **An SSH pane** has a Files button in its header, tinted while its files panel shows. The
  header's second line adds, after SSH, the title the program in the shell set (cleaned of
  control characters, at most 80 characters). ⌘F on macOS, Ctrl+Shift+F elsewhere (Ctrl+F stays
  the shell's), opens the find bar over the terminal's top right: what to find, "2 of 5" or No
  matches, the previous and the next match, and × or Escape. A program's notice (OSC 9, OSC 777)
  shows as Kyokai's notice, naming its pane.
- **The files panel** ([remote-services.md](remote-services.md), "Files over SSH") stands beside
  the terminal, 320 points wide, and over the terminal's right side when the pane leaves the
  terminal less than 360 points. Three tabs across its width, as wide as each other: **Files**,
  **Transfers** (with how many wait or run) and **Settings**. Files: the folder shown as a path
  from `~`, each folder on the way a button (cut at its start when long), then Up, New folder,
  Upload, Refresh and Show or hide hidden files; the tree (a chevron for each folder, which opens
  on a click and is shown on a double click; a file's size; its mark ↑, ↓ or !; the size and the
  time changed as a tooltip), whose rows open a menu on a right click — Download, Download to…,
  Upload here… and New folder for a folder, Rename (in place: Enter keeps it, Escape drops it),
  Copy path, Open the folder in the terminal (a `cd` typed into the shell), Delete…; and at its
  foot where files dropped go, which turns to the folder under them while they are dragged over
  it. Transfers: each transfer with its direction, name, where it goes, progress, state and
  amount, and its button; Clear finished. Settings: the device's [Terminal look](#terminal-look).
  Where the server has no SFTP, Files says so and offers the path, Download and Upload here…. A
  question — a name taken (Replace, Keep both, Skip, and for the rest), or Delete — shows over the
  pane, dimmed.
- The picture is scaled to fit on black, or with Original size at one screen pixel per pixel of
  the host (one point per pixel with High-DPI (Retina) off), scrolled both ways when larger than the window (its scroll bars' thumbs move it; the wheel
  goes to the host while the session controls it) and centred when smaller; the host's pointer is
  marked with a small ring that follows the mouse. A toolbar floats over the picture's top edge,
  as RustDesk's: its grip (or any gap between its controls) drags it along that edge, and where it
  is let go is kept for every viewer (`toolbar_at` in `gui.json`); ⌃ folds it to a small handle
  (the grip and ⌄) at the same place, kept for each device. While the pane's header has room for
  it — its width and at least 48 points of empty header on each side to move the window by
  (`barDragRoom`), measured on a single `Basis(0)`/`Grow(1)` middle container (`head-drag`) whose
  width stays invariant whether the toolbar is docked or floating — it sits in the middle of the
  header instead, without the grip and ⌃ (`barInHead`, `headBar`, width recorded into both `headW`
  and `ctlW` by `measureHeadBar` before signaling), on a desktop pane in the main window or in a
  window of its own; it
  goes there only with 16 points more than it needs to stay (`barHeadSlack`), so it never goes
  back and forth, and floats again when the room runs out and in full screen, which has no
  header. With the pane's controls in its top tab (Top tabs, in [Windows](#windows)) it sits
  there instead. Its icons, each named by its tooltip:
  Display (the display by number when the host has several; Fit, Original size, and for a
  `dynamic-display` host with `control-input`: Dynamic resize, macOS Virtual Retina display,
  High-DPI (Retina), Scale and Host resolution presets; Virtual Retina display is checked while
  Dynamic resize or a Host resolution is in force and not turned off, High-DPI then and with
  Original size, and clicking either while nothing it applies to is in force turns on Dynamic resize
  with it;
  Dynamic resize asks a Mac for the pane's size times the pixels per point where the picture is
  painted, 2 on a Retina display, which the viewer follows as the window moves between displays, and
  any other host for the pane's size in points, since it changes only its resolution, not its scale
  (`hostDIP`)), Quality (the
  preset, Custom with its percentages for a host that takes it (0.7.0 and later), Frame rate with
  the cap such as "30 fps", Resolution — Dynamic resize when supported, then Auto, Native, 4K,
  1440p, 1080p, 720p — only for a host whose stream says which applies (0.6.15 and later,
  [remote-desktop.md](remote-desktop.md), "Quality and bandwidth"), Codec with Auto and what both
  computers do, by codec name only, when there is a choice, Full colour and Hardware codec), Keyboard (with `control-input`, on
  Windows, macOS and Linux: the keyboard mode Map, Translate or Legacy, remembered for every viewer, and
  Swap Ctrl and Cmd where a Mac is on either side and on every NanoKVM pane (off there until chosen: the wired computer's system is not known); on a Mac without Kyokai's Accessibility
  permission the icon takes the warning colour and its tooltip says to allow it; in Map and
  Translate two dots under the icon, the first green while Kyokai holds the keyboard, the second
  green while the keys reach it and amber when they do not, both grey without a grab, the tooltip
  saying why: `grabDots`, `grabHint`, [remote-desktop.md](remote-desktop.md), "Keyboard modes"), Actions (with
  `control-input`: Type the clipboard — this computer's clipboard text typed on the host as keys
  would type it, in text events of at most 4,096 bytes, for a field that refuses pasting or a
  computer behind a NanoKVM, which has no clipboard (`typeClipboard`); Relative mouse (3D games) —
  confines the local pointer to send raw relative deltas (`pointer-rel`), showing the OS-specific
  release shortcut (`Ctrl+Alt+Shift+M` on Windows and Linux, `Control+Option+Shift+M` on macOS, or
  the custom shortcut set in Settings › General / `gui.json`'s `pointer_lock_release`) in the
  Actions menu subtitle, in a floating pass-through HUD pill while locked, and via a "Customize
  release shortcut…" item that jumps straight to that setting; then, when the host offers
  them, a Windows host: Lock screen, Lock when the session ends (0.7.0 and later), Ctrl+Alt+Del in the
  helper modes, Block their keyboard and mouse and Privacy mode, checked as the host reports),
  then toggles for Sound (plays the host's sound; on unless chosen, kept for each device), Pointer
  (shows or hides the ring, remembered for every viewer), Clipboard (pulls out the clipboard panel,
  with `clipboard` or `files`) and Full screen; a NanoKVM USB's pane (`connectNanokvm`, keyed
  `<Device ID>/nanokvm` beside the device's desktop) has Actions with Ctrl+Alt+Del and Wake only, and
  no Sound or Clipboard, and its Codec adds Raw (MJPEG) when the host offers it; this computer's
  own (`openOwnNanokvm`: Home's This device row NanoKVM USB with Open, Access's Open, the + picker's
  This computer row, search's NanoKVM USB) is named This computer, and before its picture says
  Opening the NanoKVM USB…, or why it ended with Reconnect, or who is using it with Take over
  (`ownPanel`); what does not fit a
  narrow window goes into the toolbar's » menu. Beside them the path chip (`pathChip`, `viewPath`): a capsule with a light and, one
  above the other, a short word and the host's measured delay. The light is green for a direct path
  or a session by address, orange for a relayed one, red while input is paused or nothing has come
  for 2 seconds; the text stays neutral. The word is Direct, Relay, IP for a session by address
  (`sessions[].route`: the address itself only in the tooltip) or Paused; the delay is 8ms, 118ms,
  1.2s, 12s, 99s+, or T/O when nothing has come (`delayLabel`). Each sits in a slot as wide as its
  widest value (`pathSlot`), so the chip keeps one width and nothing beside it moves (regression:
  "Input paused" widened the toolbar, and the controls jumped between a top tab and the header);
  it is built again only when what it is made of changes, so its tooltip stays open while the
  numbers change. The tooltip has the address, why input is paused, for a relayed path a hint to
  turn on direct connections on both devices, and size, codec, frame rate and
  bitrate, what encodes and what decodes, each in hardware or software as it reports, and where
  the time goes (the host's encoding, the network, this computer's decoding and drawing, the frame
  rate against the host's target) — or, for the test pattern of a host that may not record its
  screen, a warning sign saying "this is a placeholder picture". Before the first picture the
  picture area says "Waiting for the picture…"; when no picture came for 2 seconds although the
  host sends frames, a strip near the picture's bottom edge says "Recovering the picture…" over
  the last one. A host showing its placeholder gets a status over the dark picture area instead of
  the colour bars, saying what the host says: its screen asleep or off and being woken, no screen
  to show, Kyokai Helper getting ready, the picture starting again, no codec in common, or a screen
  it cannot share. A session with `control-input` offers **Wake it** when the host says its
  display is dark or asleep — an older host, which does not say, after 3 seconds of waiting or
  recovering ([remote-desktop.md](remote-desktop.md), "Sleep"). Under that status, **Reconnect**
  shows while the host will not try again (no codec in common, a screen it cannot share) or no
  picture of its screen has shown for 10 seconds; it connects the pane again as its Reconnect
  after an end does. While the
  engine refuses input as behind, the path chip says Paused with a red light, and the keyboard grab
  steps aside after half a second
  ([remote-desktop.md](remote-desktop.md), "Input"). After a choice in the toolbar the
  picture takes the keyboard again; the mouse, the wheel and the keyboard on the picture go to the
  host ([remote-desktop.md](remote-desktop.md)), a press on the toolbar never does. While the device's
  path is relayed yet it is on this device's LAN (`lan` in the status,
  [networking.md](networking.md), "Status") and Try direct connections is off, the viewer offers
  over the picture, where "Recovering the picture…" goes and never with it, "This device is on your
  network, but the connection goes through the server." with **Connect directly**, which turns Try
  direct connections on as the Network page does (on Windows the offer adds that Windows may ask
  once to allow Kyokai), and **Not now**, which hides it for that pane (`offersDirect`,
  `directOffer`); never for a session by address or to a NanoKVM. The quality preset,
  frame-rate cap, Resolution, Fit or Original size, Full colour, Codec, Hardware codec, Lock when the
  session ends, Swap Ctrl and Cmd, the clipboard switch
  and the folded toolbar are kept for each device (`viewers` in `gui.json`): a device's viewer
  opens with the settings chosen for it last.
- The clipboard panel: "Share the clipboard with this device" (on unless switched off, kept for
  each device) and what crossed the clipboard with the device while its pane was in front, newest
  first (at most 30, in memory only, gone when the pane closes): each entry's source — from the
  device (the host) or from this computer (the controller) — and time, then the text with Copy,
  the image as a thumbnail with its size, or the files' names, count and size; Clear empties it.
  Only the pane in front — the one in focus in the Kyokai window used last; none while that is
  Home — exchanges the clipboard ([remote-desktop.md](remote-desktop.md), "Clipboard"); the panel
  says so when its pane is behind.
- **Type the clipboard** belongs to the pane and connection selected when the action starts.
  Stop, another paste, leaving the pane and reconnecting cancel a pending read and any unsent
  pieces. The action uses input permission independently of automatic sharing. A transport
  reconnect also retires pending clipboard history, even if the local stream stays open.
- Use the adjacent **Copy** button for a temporary password or private key. Selecting part of
  those fields for copying would bypass the [credential safeguards](security.md#clipboard).
  The public key remains selectable and **Save** remains available for the private key.
- Remote Desktop and VNC check for local text on focus and every 450 ms in front. Only one
  read runs per pane. A newer remote copy, leaving the pane or closing the client invalidates
  a slow result. Remote writes run outside the protocol reader with one waiting copy.
- On Android, foreground clipboard sync requires an active, connected desktop with clipboard
  permission and sharing enabled. A successful submission remembers the current text or image
  marker. A failed submission can be retried. Switching panes or backgrounding cancels stale
  reads. Clearing history also discards entries waiting to appear. An unchanged or unreadable
  image never triggers a copy of its companion text. Large images may be downscaled.
- A desktop's connection asks for viewing, input, the clipboard, files and sound.

## Terminal look

SSH panes' terminals take the look Settings › General › SSH terminal sets (`Prefs.Terminal`), and
over it each device's own choices (`Prefs.Terminals`, by Device ID), field by field: a field a
device leaves at Default follows Settings (`TermLook.over`); Use the defaults for all clears the
device's. The parts: the theme in light mode and in dark mode (Kyokai's — the terminal's own
colors with the accent as the cursor and its tint as the selection — or any of the themes Ghostty
ships, typed to find in a combobox; a name no longer there reads as Kyokai's), the font (empty:
the system's monospaced font; a family typed is saved on Enter or as the field loses the focus), the text size (9 to 24, 13 by default), the cursor (block, bar,
underline) and its blinking. Every terminal keeps text at least 4.5:1 against its background
(MyGo's minimum contrast). Colors and font reach open panes at once; the cursor, from their next
connection. A preview shows the look in light and dark mode side by side in Settings, one above the
other in the files panel's Settings tab: a prompt, a listing, an error and a warning in the program
colors a shell uses most, and the cursor (`termPreview`).

## Android controller

`BackRouter.FollowStack` previews the previous page without switching remote input. Cancel keeps the current session and its touch capture. Committing a return to device details releases capture and leaves the connection available in Sessions. The top editor, sheet or custom keyboard takes Back first. On wide screens Back clears a device selection. At the empty root Android handles Back. A vertical hinge can split the layout but only a tabletop fold opens the laptop keyboard. Hidden activities keep the latest engine status and refresh once on return.

The shared mobile layout uses two panes at 600 × 480 dp or larger with a width-to-height ratio of at least 0.82. A vertical half-open hinge also permits two panes at 520 dp wide. The keyboard threshold includes 120 dp. A partial system palette keeps readable foregrounds and falls back to the app's jade surface colors. Only the app's own cache is eligible for cleanup on startup. If the native host cannot provide it, the controller uses a `Kyokai` subdirectory of the user cache for received files.

- **Material 3 Expressive shell and floating navigation island**: `MobileView` renders a tonal Material 3
  Expressive interface (`mobile_theme.go`), sourcing Android 12+ Material You system colors via
  `DynamicPalette()` and falling back to Kyokai's jade-teal (`#04342C` seed) light/dark tonal surface
  ladder (`resolveMobileColors`), verified to meet WCAG AA 4.5:1 contrast (`TestMobileMaterialContrast`).
  Compact phones and wide screens set to `Bottom` navigation render a centered floating stadium
  navigation island (`mobileIsland`, 64 dp tall, positioned `mobileIslandBottom` above MyGo's root
  safe-area inset without double-counting `safeBottom`; active item expanding into a tinted
  icon+label pill, inactive items icon-only, with press-radius morphing via `m3Morph` and
  `mobile.Ink` ripples), paired with a 64 dp top bar, 48×48 icon buttons, and an 88 dp navigation
  rail when `Side on wide` (default) or `Side` is active in Settings › Appearance. `mobileNavInset`
  reserves contextual bottom clearance (92 dp when the floating dock is visible, collapsing to
  16 dp when the system IME opens or 20 dp when the side rail is active) across all tabs, Settings
  and Profiles `ScrollView`s, and non-scrolling screens; Android toasts (`toastView`) also lift
  above `safeBottom` and the floating dock.
- **Host telemetry and icon-backed actions**: Devices cards embed the 4-metric compact progress strip
  (`compactFigures`), and display a discontinued notice with a **Clean up** button at the top when
  leftover legacy AI data is detected. Device Detail renders an icon-backed actions card (full-width
  `Open desktop` primary button above a 2-column grid of `m3ActionTile` buttons for Wake, SSH, RDP,
  VNC, and NanoKVM) alongside the full Pulse telemetry tiles with `dotHistory`
  (`mobileDeviceStatusSection`), prioritizing the open detail device in `statusHosts()` and honouring
  the same freshness and staleness rules as desktop Home. `mobileDeviceStatusSection` measures width
  on a persistent card container hoisted outside `ui.Dynamic` (seeding the first frame from viewport
  width so narrow phones render 1-column immediately without 1↔2 column flicker or scroll clamp) and
  subscribes to `statusRev` and `watchRev`. Permanently mounted `ScrollView` containers across
  Device Detail, Settings (`mobileSettingsTabBody` and wide-mode `mob-set-cats`), SFTP
  (`mob-sftp-list` isolated on `filesRev`), and Clipboard (`mob-clip-list`), plus persistent
  `*ui.ScrollState` bindings (`.TrackScroll`) on `mob-dev-scroll`, `mob-set-menu` and `mob-ssh-out`,
  prevent periodic updates from snapping pages back to the top
  (`TestMobileDeviceDetailScrollPreservedAcrossStatusUpdates`,
  `TestMobileStatusSingleColumnNoFlickerAndBottomScroll`,
  `TestMobileFloatingDockClearanceAndSettingsNoSnapBack`).
- **Floating viewer toolbar and overlay touch routing**: the translucent pill bar
  (`mobileFloatingToolbar`) collapses into a 44×44 edge-snapping handle persisted across sessions
  (`barOffset`, `ToolbarHandle`). Window-dp exclusion rectangles (`barRect` watched on the mounted
  bar/handle `Size()` and drag position so it stays current on initial connect as well as fold/unfold,
  plus `zoomRect` on Kyokai/NanoKVM, RDP and VNC) are synced through `TouchBridge`
  (`WatchTouch`/`SetTouchBounds`) so tapping or dragging the toolbar or collapsed handle never leaks
  to the remote cursor (`TestMobileOpenDesktopAndToolbarTouchExclusion`); full-screen sheets and
  modal overlays (including **Select & arrange displays** `arrangeSheetOpen`, the in-app **Profile
  editor** `profEditOpen`, session menu, clipboard, Type Text and display picker) suspend
  `TouchBridge` capture (`SetTouchBounds(false, …)`) so touches never drive the touchpad underneath.
- **Auto-open keyboard and IME mutual exclusion**: when `AutoKeyboard` (`auto_keyboard`, Settings ›
  Input, on by default) is enabled, Kyokai/NanoKVM and RDP/VNC viewers watch the remote picture's
  dimensions (so auto-open re-evaluates as soon as the first video frame arrives rather than staying
  stuck on `0×0`), evaluate `shouldAutoOpenKeyboard` per viewport + quantized picture aspect geometry
  bucket, and open the keyboard automatically when vertical letterbox space is generous (at least
  240 dp and 34% of available height). Rotating to landscape or switching to a portrait remote
  picture closes an auto-opened keyboard automatically while preserving manual show/hide choices
  within that bucket; toggling `AutoKeyboard` off resets the bucket cache so re-enabling evaluates
  afresh. Mobile viewer stages omit `TextInputClient` (because MyGo mobile ignores `NoInputMethod()`)
  and take non-text focus when entering the stage or opening Kyokai's custom keyboard so Android's
  system IME stays hidden, while opening **Type Text** closes Kyokai's custom keyboard first so the
  two keyboards never appear together (`TestMobileKeyboardMutualExclusionAndOverlayTouchBlock`).
- **Computer keyboard and Foldable Laptop Mode**: elevated M3 keycaps keep lighter character key
  faces above tonal function keys and the deeper tray in both light and dark appearances, with
  vector SVG glyphs, secondary Shift legend hints on wide layouts, immediate press-down highlights
  and haptics, a compact-phone key preview bubble (`ui.Overlay`), repeatable Backspace/Space/arrow
  keys, standalone Win/Super tap when latched, and an Android edge-to-edge bottom chin bar providing
  at least 54 dp of gesture clearance below Space and Enter even when the system gesture bar is
  hidden (`safeBottom == 0`). When `LaptopMode` is enabled and `PostureWatcher` reports a
  horizontal half-opened fold (`HalfOpened` with `Orientation == "horizontal"`), `mobileLaptopGeometry`
  places the remote picture strictly above `hingeTop` and a dedicated lower laptop deck below
  `hingeBottom` across Kyokai/NanoKVM, RDP and VNC: a full 5-row ANSI horizontal keyboard with
  inverted-T arrow keys above a wide centered palmrest touchpad and integrated Left/Right click
  buttons (`renderLaptopDeck`), honouring `LaptopSafeArea`.
- **Background power-saving and Recents exit**: by default (`KeepBackgroundSessions` /
  `keep_background_sessions` in `gui.json` is `false`, toggleable under Settings › This device),
  moving Kyokai to the background (`mobileEnterBackground` on `Power.OnSuspend`) releases any screen
  wake lock, stops host status watches, and disconnects all active controller sessions (desktops,
  NanoKVM, RDP, VNC and SSH) via `mobileDisconnectAllSessions`, without starting
  `SessionService` or holding a foreground wake lock. Enabling **Keep connections in background**
  keeps sessions open in the background with `SessionService`'s ongoing notification. Swiping Kyokai
  away from Android's Recents screen triggers `onTaskRemoved` on `SessionService` and the lightweight
  `TaskGuardService` (`WatchTaskRemoved`), which stops `SessionService`, calls `mobileOnTaskRemoved`
  to disconnect every session and stop the in-process engine (disconnecting the EasyTier network),
  and terminates the process so no background process or network usage remains.

## Wording rules

- Copy is written for the person using the app.
- Never shown: reason codes, keys, socket paths, internal identifiers other than the Device ID (the
  fingerprint appears only on the Security page, sign-in keys and their fingerprints only there and
  in Access's Ways to sign in; saved
  sign-ins show as flags, never their passwords).

## Visual language

- MyGo light/dark themes plus the desktop accent; layout numbers and colours are named in
  `style.go`. The sidebar sits on the window's material, the panes on the theme's background.
  Icons are original line drawings in `internal/gui/assets/icons`; the window buttons drawn on
  Windows copy Windows 11's glyphs.
- Body text 14, titles 20–24, nothing below 12; the Device ID is 34 with tabular digits.
- Words reach WCAG AA's 4.5:1 in both appearances (`TestWordsContrast`): in the light one, muted
  text is a shade darker than MyGo's (`readableTheme`), and a status colour or the accent as words
  is 30% darker — 30% lighter in the dark one — than as a dot, an edge or a tint (`textTone`).
- Everything works from the keyboard: Tab goes through the sidebar, then the pane's header and
  its content in reading order, the cards above the panes among them; the control with the keys
  has a ring; Space or Enter acts; Escape closes the picker, search, an editor and the Settings
  sheet, which keeps Tab inside it while it is up.
- Whatever is under way shows one loading indicator, loading-dev's Arc from MyGo's loading plugin in the
  accent colour (white on the viewer's black stage), named for assistive technology by what is loading.
- The app icon is original artwork: a ring split by a boundary line (鏡界), solid on one side and
  an outline on the other, with a pointer reaching across. The tray shows the same mark as a
  one-colour template glyph: white, or black (`tray-black.png`) while Windows draws the taskbar
  light (`SystemUsesLightTheme`), checked with each status update; macOS tints the template
  itself. `go run ./tools/icon resources/icon.png internal/gui/assets/tray.png` draws them all
  from their geometry.

## Tray

- **Click, double-click and right-click (`tray.go`, `tray.ClickRouter`):** left-clicking the tray icon
  toggles a native floating **quick panel** (`mygo.NewFlyout`, `PlacementBottom`, `FitContent`,
  anchored at the icon); left double-clicking opens and focuses the main window directly with zero
  panel flash (250 ms disambiguation window on the UI main thread with `timerGen` cancellation, and
  `PanelClosed()` handling macOS `NSPopover` closing before `OnClick`); right-clicking (or
  Control+clicking on macOS) cancels any pending single-click timer, closes an open quick panel and
  pops up the native menu (Device ID disabled, Show Kyokai, Quit Kyokai — never the password). On
  Windows and macOS the menu is attached transiently inside `OnRightClick` so it never intercepts
  left clicks; on Linux (`StatusNotifierItem`) the native menu stays attached with a **Quick panel**
  entry while `OnClick` (`Activate`) feeds the same click router for KDE and Waybar.
- **Quick panel content and signal isolation:** the quick panel shows this device's Device ID with
  Copy (using `c.After` feedback; never the temporary or permanent password), engine/network state,
  waiting connection requests with **Handle in the main window…** only (never Accept/Decline in the
  panel, so identity and permission review always happens in the main window), active host and
  outgoing connections with Disconnect/Open, up to four recent devices with Connect, and footer
  buttons for Open Kyokai, Settings and Quit. Its reactive state lives in an isolated
  `trayPanelSignals` bundle (`App.traySigs`) whose `ui.OnCleanup` never touches main-window signals;
  while open it wakes Home's status refresh even if the main window is hidden, is excluded from
  screen capture (`SetContentProtection`), closes automatically on `Focus()`, `Quit()`, tray
  teardown or Wayland control, and matches native surface styling (transparent vibrancy on macOS,
  solid surface without duplicate rounded border on Windows 11 DWM, rounded bordered surface on Linux
  and tests).
- Kyokai's windows are excluded from screen capture, so a viewer does not see them,
  and remote input never reaches them, unless Security's Hide Kyokai from capture is off.
  On a Wayland desktop, which cannot leave a window out of the picture,
  Kyokai minimizes its windows when this computer starts being controlled (a connected session
  with control-input), and tells the engine every half second whether one
  shows anyway (`guardWayland`, `kyokai.shown`); while one does, the picture holds still and no
  remote input arrives.
- The main window exists only while it is shown: started in the tray Kyokai makes none, and
  closing it to the tray ends it (its place and size are kept for the next one); Show Kyokai, a
  second launch, a connection request, a connection's pane or the Dock make it anew. A hidden
  window kept for later came up at Windows sign-in as a white frame Kyokai took for hidden:
  Windows' rearranging of windows when the displays changed (lock, a dark display, a KVM's
  monitor coming back) made it visible behind MyGo's back. On Windows the GUI log notes every
  window of Kyokai's that turns visible.
- Closing the window puts Kyokai in the tray and says so the first time; without a tray, or with
  "Quit" chosen for the close button, closing quits. Quitting the app itself (its menu, the Dock,
  logging out or shutting down) always quits, never asks, and has the engine end this GUI's
  connections (`sessions.close_controllers`, waiting a second at most).
- Closing a window decides by `decideClose`: the main window with Quit chosen asks while any
  connection is live anywhere, then quits; otherwise a window asks when it holds two live
  connections or more (connecting, waiting, connected or reconnecting; desktops and services
  alike), or one it does not show (none of its live panes shown), then disconnects its panes and closes
  (the main window into the tray). The question is a dialog naming the connections, with "Disconnect
  and close" (or "Disconnect and quit") and Cancel.
- On macOS the Dock icon is shown only while a Kyokai window is open (the main window or a
  connection's own window); with only the menu bar icon left, Kyokai leaves the Dock and the app
  switcher, and opening the window brings the icon back.

## Languages

English, Simplified Chinese, Traditional Chinese and Japanese through MyGo's ARB catalogs
(`go tool mygo i18n check`). The app follows the system language and can be switched manually.
