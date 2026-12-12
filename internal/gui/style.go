package gui

import (
	_ "embed"
	"runtime"
	"time"

	"github.com/egoist/mygo/plugins/loading"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The sidebar's icons: original line drawings in one style (24×24,
// stroke 2), drawn in the text colour.
var (
	//go:embed assets/icons/home.svg
	homeSVG []byte
	//go:embed assets/icons/network.svg
	networkSVG []byte
	//go:embed assets/icons/permissions.svg
	permissionsSVG []byte
	//go:embed assets/icons/security.svg
	securitySVG []byte
	//go:embed assets/icons/general.svg
	generalSVG []byte
	//go:embed assets/icons/about.svg
	aboutSVG []byte
	//go:embed assets/icons/mark.svg
	markSVG []byte

	navHome        = ui.MustParseSVG(homeSVG)
	navNetwork     = ui.MustParseSVG(networkSVG)
	navPermissions = ui.MustParseSVG(permissionsSVG)
	navSecurity    = ui.MustParseSVG(securitySVG)
	navGeneral     = ui.MustParseSVG(generalSVG)
	navAbout       = ui.MustParseSVG(aboutSVG)
	// appMark is the app's mark (a ring split by a boundary) for the
	// sidebar's title.
	appMark = ui.MustParseSVG(markSVG)
)

// The viewer toolbar's icons, in the same style.
var (
	//go:embed assets/icons/display.svg
	displaySVG []byte
	//go:embed assets/icons/quality.svg
	qualitySVG []byte
	//go:embed assets/icons/keyboard.svg
	keyboardSVG []byte
	//go:embed assets/icons/actions.svg
	actionsSVG []byte
	//go:embed assets/icons/sound.svg
	soundSVG []byte
	//go:embed assets/icons/sound-off.svg
	soundOffSVG []byte
	//go:embed assets/icons/pointer.svg
	pointerSVG []byte
	//go:embed assets/icons/clipboard.svg
	clipboardSVG []byte
	//go:embed assets/icons/full-screen.svg
	fullScreenSVG []byte
	//go:embed assets/icons/exit-full-screen.svg
	exitFullScreenSVG []byte
	//go:embed assets/icons/grip.svg
	gripSVG []byte
	//go:embed assets/icons/fold.svg
	foldSVG []byte
	//go:embed assets/icons/unfold.svg
	unfoldSVG []byte

	barDisplay        = ui.MustParseSVG(displaySVG)
	barQuality        = ui.MustParseSVG(qualitySVG)
	barKeyboard       = ui.MustParseSVG(keyboardSVG)
	barActions        = ui.MustParseSVG(actionsSVG)
	barSound          = ui.MustParseSVG(soundSVG)
	barSoundOff       = ui.MustParseSVG(soundOffSVG)
	barPointer        = ui.MustParseSVG(pointerSVG)
	barClipboard      = ui.MustParseSVG(clipboardSVG)
	barFullScreen     = ui.MustParseSVG(fullScreenSVG)
	barExitFullScreen = ui.MustParseSVG(exitFullScreenSVG)
	barGrip           = ui.MustParseSVG(gripSVG)
	barFold           = ui.MustParseSVG(foldSVG)
	barUnfold         = ui.MustParseSVG(unfoldSVG)
)

// The shell's icons, in the same style: the sidebar's controls, the kinds of
// pane, and a pane header's buttons.
var (
	//go:embed assets/icons/sidebar.svg
	sidebarSVG []byte
	//go:embed assets/icons/plus.svg
	plusSVG []byte
	//go:embed assets/icons/search.svg
	searchSVG []byte
	//go:embed assets/icons/gear.svg
	gearSVG []byte
	//go:embed assets/icons/sun.svg
	sunSVG []byte
	//go:embed assets/icons/moon.svg
	moonSVG []byte
	//go:embed assets/icons/auto.svg
	autoSVG []byte
	//go:embed assets/icons/split-right.svg
	splitRightSVG []byte
	//go:embed assets/icons/split-down.svg
	splitDownSVG []byte
	//go:embed assets/icons/maximize.svg
	maximizeSVG []byte
	//go:embed assets/icons/restore.svg
	restoreSVG []byte
	//go:embed assets/icons/close.svg
	closeSVG []byte
	//go:embed assets/icons/terminal.svg
	terminalSVG []byte
	//go:embed assets/icons/remote-desktop.svg
	remoteDesktopSVG []byte
	//go:embed assets/icons/vnc.svg
	vncSVG []byte
	//go:embed assets/icons/nanokvm.svg
	nanokvmSVG []byte
	//go:embed assets/icons/pop-out.svg
	popOutSVG []byte
	//go:embed assets/icons/pop-in.svg
	popInSVG []byte

	shellSidebar   = ui.MustParseSVG(sidebarSVG)
	shellPlus      = ui.MustParseSVG(plusSVG)
	shellSearch    = ui.MustParseSVG(searchSVG)
	shellGear      = ui.MustParseSVG(gearSVG)
	shellSun       = ui.MustParseSVG(sunSVG)
	shellMoon      = ui.MustParseSVG(moonSVG)
	shellAuto      = ui.MustParseSVG(autoSVG)
	paneSplitRight = ui.MustParseSVG(splitRightSVG)
	paneSplitDown  = ui.MustParseSVG(splitDownSVG)
	paneMaximize   = ui.MustParseSVG(maximizeSVG)
	paneRestore    = ui.MustParseSVG(restoreSVG)
	panePopOut     = ui.MustParseSVG(popOutSVG)
	panePopIn      = ui.MustParseSVG(popInSVG)
	paneClose      = ui.MustParseSVG(closeSVG)
	kindDesktop    = barDisplay
	kindSSH        = ui.MustParseSVG(terminalSVG)
	kindRDP        = ui.MustParseSVG(remoteDesktopSVG)
	kindVNC        = ui.MustParseSVG(vncSVG)
	kindNanokvm    = ui.MustParseSVG(nanokvmSVG)
)

// The icons of Settings' rows (settings.go), in the same style.
var (
	//go:embed assets/icons/power.svg
	powerSVG []byte
	//go:embed assets/icons/refresh.svg
	refreshSVG []byte
	//go:embed assets/icons/lock.svg
	lockSVG []byte
	//go:embed assets/icons/eye.svg
	eyeSVG []byte
	//go:embed assets/icons/eye-off.svg
	eyeOffSVG []byte
	//go:embed assets/icons/mouse.svg
	mouseSVG []byte
	//go:embed assets/icons/folder.svg
	folderSVG []byte
	//go:embed assets/icons/check.svg
	checkSVG []byte
	//go:embed assets/icons/pulse.svg
	pulseSVG []byte
	//go:embed assets/icons/tray.svg
	traySVG []byte
	//go:embed assets/icons/archive.svg
	archiveSVG []byte
	//go:embed assets/icons/tag.svg
	tagSVG []byte
	//go:embed assets/icons/id-card.svg
	idCardSVG []byte
	//go:embed assets/icons/plug.svg
	plugSVG []byte
	//go:embed assets/icons/log.svg
	logSVG []byte
	//go:embed assets/icons/user.svg
	userSVG []byte
	//go:embed assets/icons/server.svg
	serverSVG []byte
	//go:embed assets/icons/download.svg
	downloadSVG []byte
	//go:embed assets/icons/copy.svg
	copySVG []byte
	//go:embed assets/icons/more.svg
	moreSVG []byte

	rowPower    = ui.MustParseSVG(powerSVG)
	rowRefresh  = ui.MustParseSVG(refreshSVG)
	rowLock     = ui.MustParseSVG(lockSVG)
	rowEye      = ui.MustParseSVG(eyeSVG)
	rowEyeOff   = ui.MustParseSVG(eyeOffSVG)
	rowMouse    = ui.MustParseSVG(mouseSVG)
	rowFolder   = ui.MustParseSVG(folderSVG)
	rowCheck    = ui.MustParseSVG(checkSVG)
	rowPulse    = ui.MustParseSVG(pulseSVG)
	rowTray     = ui.MustParseSVG(traySVG)
	rowArchive  = ui.MustParseSVG(archiveSVG)
	rowTag      = ui.MustParseSVG(tagSVG)
	rowID       = ui.MustParseSVG(idCardSVG)
	rowPlug     = ui.MustParseSVG(plugSVG)
	rowLog      = ui.MustParseSVG(logSVG)
	rowUser     = ui.MustParseSVG(userSVG)
	rowServer   = ui.MustParseSVG(serverSVG)
	rowDownload = ui.MustParseSVG(downloadSVG)
	rowMore     = ui.MustParseSVG(moreSVG)
	rowCopy     = ui.MustParseSVG(copySVG)
	rowGlobe    = statusIconNetwork
)

// An SSH pane's icons: its files panel in the header; a file, an upload, a new folder, and up and down in the panel.
var (
	//go:embed assets/icons/files-panel.svg
	filesPanelSVG []byte
	//go:embed assets/icons/file.svg
	fileSVG []byte
	//go:embed assets/icons/upload.svg
	uploadSVG []byte
	//go:embed assets/icons/folder-plus.svg
	folderPlusSVG []byte
	//go:embed assets/icons/arrow-up.svg
	arrowUpSVG []byte
	//go:embed assets/icons/arrow-down.svg
	arrowDownSVG []byte

	sshFiles    = ui.MustParseSVG(filesPanelSVG)
	filesFile   = ui.MustParseSVG(fileSVG)
	filesUpload = ui.MustParseSVG(uploadSVG)
	filesNewDir = ui.MustParseSVG(folderPlusSVG)
	filesUp     = ui.MustParseSVG(arrowUpSVG)
	filesDown   = ui.MustParseSVG(arrowDownSVG)
)

// An AI session's icons: send and stop in the prompt box, pause and
// resume, rename in the header, approvals' shield, a menu chip's chevron,
// a step that did not run, and the suggestions' image and printer.
var (
	//go:embed assets/icons/send.svg
	sendSVG []byte
	//go:embed assets/icons/stop.svg
	stopSVG []byte
	//go:embed assets/icons/pause.svg
	pauseSVG []byte
	//go:embed assets/icons/play.svg
	playSVG []byte
	//go:embed assets/icons/pencil.svg
	pencilSVG []byte
	//go:embed assets/icons/shield.svg
	shieldSVG []byte
	//go:embed assets/icons/chevron-down.svg
	chevronDownSVG []byte
	//go:embed assets/icons/chevron-right.svg
	chevronRightSVG []byte
	//go:embed assets/icons/dash.svg
	dashSVG []byte
	//go:embed assets/icons/image.svg
	imageSVG []byte
	//go:embed assets/icons/printer.svg
	printerSVG []byte

	aiSend    = ui.MustParseSVG(sendSVG)
	aiStop    = ui.MustParseSVG(stopSVG)
	aiPause   = ui.MustParseSVG(pauseSVG)
	aiResume  = ui.MustParseSVG(playSVG)
	aiRename  = ui.MustParseSVG(pencilSVG)
	aiShield  = ui.MustParseSVG(shieldSVG)
	aiChevron = ui.MustParseSVG(chevronDownSVG)
	// aiChevronRight is a folded group of steps.
	aiChevronRight = ui.MustParseSVG(chevronRightSVG)
	aiDash         = ui.MustParseSVG(dashSVG)
	aiImage        = ui.MustParseSVG(imageSVG)
	aiPrinter      = ui.MustParseSVG(printerSVG)
)

// A warning, before the words it goes with (a connection request's).
var (
	//go:embed assets/icons/alert.svg
	alertSVG []byte

	rowAlert = ui.MustParseSVG(alertSVG)
)

// The window buttons the view draws on Windows (windowButtons): Windows
// 11's glyphs, 10 points with lines of one.
var (
	//go:embed assets/icons/window-minimize.svg
	winMinimizeSVG []byte
	//go:embed assets/icons/window-maximize.svg
	winMaximizeSVG []byte
	//go:embed assets/icons/window-restore.svg
	winRestoreSVG []byte
	//go:embed assets/icons/window-close.svg
	winCloseSVG []byte

	winMinimize = ui.MustParseSVG(winMinimizeSVG)
	winMaximize = ui.MustParseSVG(winMaximizeSVG)
	winRestore  = ui.MustParseSVG(winRestoreSVG)
	winClose    = ui.MustParseSVG(winCloseSVG)
)

// paneShadow is a pane's shadow over the window's base.
var paneShadow = s.RGBA(16, 24, 40, 0.07)

// Words against WCAG AA's 4.5:1: in the light appearance MyGo's muted text
// (#71717a) reaches 4.4:1 on the surface Home's cards use, so a shade
// darker (5.2:1 there); a status colour or the accent as words moves this
// far toward black, or toward white in the dark appearance (textTone).
var (
	mygoMuted  = s.Hex("#71717a")
	mutedLight = s.Hex("#66666e")
)

const statusTextMix = 0.3

// readableTheme is a window's theme with the light appearance's muted text
// a shade darker, unless the system chose its own colours.
func readableTheme(t *ui.Theme) *ui.Theme {
	if t.Dark || t.TextMuted != mygoMuted {
		return t
	}
	r := *t
	r.TextMuted = mutedLight
	return &r
}

// textTone is a status colour — warning, success, danger — or the accent
// as the colour of words: 30% of the way toward black in the light
// appearance, toward white in the dark one, which reaches 4.5:1 on the
// page, on the surface and on the colour's own tint (a pill, a chosen
// tile); any other colour as it is.
func textTone(t *ui.Theme, col s.Color) s.Color {
	resolved := t.Resolve(col)
	if resolved != t.Warning && resolved != t.Success && resolved != t.Danger && resolved != t.Accent {
		return col
	}
	var to float32 // black
	if t.Dark {
		to = 255
	}
	mix := func(v uint8) uint8 { return uint8(float32(v)*(1-statusTextMix) + to*statusTextMix) }
	return s.RGBA(mix(resolved.R), mix(resolved.G), mix(resolved.B), float32(resolved.A)/255)
}

// toneTextColor returns a dynamic text-color attribute that resolves col
// through textTone against the current theme.
func toneTextColor(col s.Color) s.Attr {
	c := ui.Current()
	return s.Dynamic(func() s.Attr {
		return s.TextColor(textTone(c.Theme(), col))
	})
}

// bumpSignal advances sig by one so reactive views reading it update.
func bumpSignal(sig *ui.Signal[uint64]) {
	if sig != nil {
		sig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

// syncedSignal creates a signal seeded from get() that tracks updates whenever
// any of revs changes, writing sig only when the value actually differs.
func syncedSignal[T comparable](get func() T, revs ...*ui.Signal[uint64]) *ui.Signal[T] {
	sig := ui.NewSignal(get())
	if len(revs) > 0 {
		ui.WatchFunc(func() T {
			for _, r := range revs {
				if r != nil {
					r.Get()
				}
			}
			return get()
		}, func(v, _ T) {
			if sig.Peek() != v {
				sig.Set(v)
			}
		}, nil)
	}
	return sig
}

// The Settings sheet's dimming over the window, its shadow, and the
// window's buttons on the dimming: their glyphs and their face under the
// pointer.
var (
	sheetScrim  = s.RGBA(0, 0, 0, 0.4)
	sheetShadow = s.RGBA(0, 0, 0, 0.3)
	scrimGlyph  = s.RGB(244, 245, 247)
	scrimHover  = s.RGBA(255, 255, 255, 0.14)
)

// paletteScrim is the search palette's dimming, lighter than the Settings
// sheet's: the palette is gone with the next choice.
var paletteScrim = s.RGBA(0, 0, 0, 0.18)

// closeHover is the window's close button under the pointer, white on
// Windows' red.
var (
	closeHover     = s.RGB(196, 43, 28)
	closeHoverText = s.RGB(255, 255, 255)
)

// A host's status tiles: their icons, in the same style, and their
// colours, one per metric, the second part of a history in its own.
var (
	//go:embed assets/icons/cpu.svg
	cpuSVG []byte
	//go:embed assets/icons/memory.svg
	memorySVG []byte
	//go:embed assets/icons/gpu.svg
	gpuSVG []byte
	//go:embed assets/icons/disk.svg
	diskSVG []byte
	//go:embed assets/icons/globe.svg
	globeSVG []byte
	//go:embed assets/icons/battery.svg
	batterySVG []byte

	statusIconCPU     = ui.MustParseSVG(cpuSVG)
	statusIconMemory  = ui.MustParseSVG(memorySVG)
	statusIconGPU     = ui.MustParseSVG(gpuSVG)
	statusIconDisk    = ui.MustParseSVG(diskSVG)
	statusIconNetwork = ui.MustParseSVG(globeSVG)
	statusIconBattery = ui.MustParseSVG(batterySVG)

	statusCPU        = s.Hex("#3b82f6") // programs' share; the system's in statusCPUSystem
	statusCPUSystem  = s.Hex("#ef4444")
	statusMemory     = s.Hex("#22a35a")
	statusGPU        = s.Hex("#e5484d")
	statusDisk       = s.Hex("#f08c1a") // reads; writes in statusDiskWrite
	statusDiskWrite  = s.Hex("#3b82f6")
	statusNetwork    = s.Hex("#14a3a3") // received; sent in statusNetworkUp
	statusNetworkUp  = s.Hex("#3b82f6")
	statusBattery    = s.Hex("#22a35a")
	statusBatteryLow = s.Hex("#f08c1a")
)

// Layout and type scale (doc/en-us/gui.md: body 14, titles 20–24, nothing
// below 12).
const (
	sizeSmall       float32 = 12
	sizeBody        float32 = 14
	sizeHeading     float32 = 16
	sizeTitle       float32 = 22
	sizeDeviceID    float32 = 34
	navIconSize     float32 = 16 // the sidebar's icons
	cardRadius      float32 = 12
	cardPad         float32 = 16
	gap             float32 = 12
	inputAreaH      float32 = 72  // a multi-line input of about three lines
	tomlAreaH       float32 = 160 // a network's EasyTier options, about eight lines
	engineSelectW   float32 = 260 // the Runs on menu
	aiColumnW       float32 = 720 // an AI session's conversation and box
	aiNewW          float32 = 680 // a new session's column
	aiMarkSize      float32 = 48  // the AI's round mark over it
	sizeAIAsk       float32 = 22  // what the AI should do, under it, and the mark's glyph
	aiSuggestH      float32 = 34  // a suggestion under its box
	aiRecentWhereW  float32 = 110 // a recent task's device
	aiRecentStateW  float32 = 128 // and its state
	aiBubbleMaxW    float32 = 520 // a message of yours
	aiBubbleRadius  float32 = 16  // its corners
	aiCardRadius    float32 = 12  // an approval waiting
	aiBoxRadius     float32 = 16  // the prompt box
	aiBoxMinH       float32 = 44  // its text, two lines
	aiBoxMaxH       float32 = 168 // and at most about seven, scrolling beyond
	aiSendSize      float32 = 32  // its round send or stop button
	aiChipH         float32 = 28  // a chip under it
	aiStepMark      float32 = 18  // a step's round mark
	aiStepGlyph     float32 = 11  // its glyph
	aiStepRowH      float32 = 28  // a step's row
	aiChevronSize   float32 = 12  // a menu chip's chevron
	aiRecentH       float32 = 40  // a recent task's row
	aiRenameW       float32 = 260 // a session's title being typed in the header
	clipPanelW      float32 = 300 // the viewer's clipboard panel
	filesPanelW     float32 = 320 // an SSH pane's files panel
	filesTermMinW   float32 = 360 // the terminal beside it; narrower, the panel goes over it
	filesRowH       float32 = 30  // a row of its tree
	filesTabH       float32 = 28  // a tab of the panel
	filesIndent     float32 = 16  // a level of the tree
	termFieldW      float32 = 240 // a choice of the terminal's look
	termLookW       float32 = 380 // a device's terminal look, under its button
	findBarW        float32 = 340 // the terminal's find bar
	shellSidebarW   float32 = 248 // the sidebar beside the panes
	railW           float32 = 56  // the sidebar folded to its icons (railWidth)
	railMacW        float32 = 82  // on macOS: AppKit's inset traffic lights plus margin before the pane border
	sbRowH          float32 = 32  // a row of the sidebar
	sbNameMaxW      float32 = 140 // its name, before the kind beside it gives way
	sbTopH          float32 = 40  // its top row: hide the sidebar and +
	paneMargin      float32 = 8   // between the panes, and from the window's edges
	paneHeaderH     float32 = 44  // a pane's header
	paneNarrowW     float32 = 560 // narrower, a header folds its split and maximize buttons into ⋯
	paneMinW        float32 = 360 // a pane in a group, at least: Home keeps one column of cards
	paneMinH        float32 = 280 // and its height
	mainMinW        float32 = 760 // the main window, at least, whatever the group shown
	mainMinH        float32 = 520 // and its height
	paneNameMaxW    float32 = 200 // a header's name, at most
	paneRadius      float32 = 14  // a pane's corners
	paneTightRadius float32 = 4   // a pane's corners on Windows and Linux (paneCorner)
	paneButton      float32 = 28  // a button in a pane's header or the sidebar
	winButtonW      float32 = 40  // a window button the view draws on Windows
	winButtonH      float32 = 30
	winGlyph        float32 = 10      // its glyph
	settingsNavW    float32 = 240     // the Settings sheet's sections
	sheetX          float32 = 64      // the Settings sheet, from the window's sides
	sheetTop        float32 = 48      // and from its top
	sheetBottom     float32 = 32      // and its bottom
	sheetHeaderH    float32 = 52      // its header
	settingsPageW   float32 = 720     // a Settings page's column
	sizePageTitle   float32 = 20      // its title
	listRadius      float32 = 12      // a list of rows on it
	rowMinH         float32 = 54      // a row
	tileSize        float32 = 32      // the tile a row starts with
	permTileH       float32 = 60      // a permission's toggle tile
	askTileMinW     float32 = 140     // one a connection request asks for, at least
	noticePadX      float32 = 16      // a card above the panes, from its sides
	noticePadY      float32 = 14      // and from its top and bottom
	emptyTop        float32 = 96      // what a pane shows in place of its content, from its top
	emptyW          float32 = 440     // and its words' width, at most
	routeRowH       float32 = 48      // a route in a device's Addresses editor
	unlockW         float32 = 240     // protected mode's permanent password field
	moreW           float32 = 360     // a row's longer explanation (How it works)
	splitMenuW      float32 = 280     // a pane header's split menu
	pickerW         float32 = 424     // the + picker
	pickerRowH      float32 = 44      // a device in it
	pickerRowsMaxH  float32 = 300     // its devices, scrolling beyond
	paletteW        float32 = 600     // the search palette
	paletteTop      float32 = 72      // from the window's top
	paletteMaxH     float32 = 380     // its results, scrolling beyond
	deviceCardW     float32 = 236     // a recent device's card on Home
	onlineDot       float32 = 8       // a device's online dot
	connectPanelW   float32 = 420     // a connection tab's panel before the picture, at most
	pointerR        float32 = 6       // the host's pointer marker in the viewer
	barTop          float32 = 8       // the viewer toolbar, from the picture's top edge
	barMargin       float32 = 8       // the least room it keeps from the picture's sides
	barDragRoom     float32 = 48      // in a pane's header, the least empty room it leaves either side to move the window
	barHeadSlack    float32 = 16      // and the more it needs to go there than to stay, so that it never goes back and forth
	tabCtlSlack     float32 = 48      // the more a pane's controls need to go into its top tab than to stay there (controlsInTab)
	tabGap          float32 = 4       // between top tabs
	tabIconW        float32 = 32      // a top tab drawn by its icon alone
	tabIconXW       float32 = 56      // a top tab drawn by its icon and its ×
	tabMoreW        float32 = 44      // the top tabs' More button: its chevron and how many it holds
	tabMarkW        float32 = 16      // a top tab's icon: a logo, or the pane's kind
	tabBadge        float32 = 9       // the pane's kind in a corner of a logo
	tabCtlGap       float32 = 4       // between the parts of a tab holding its pane's controls
	tabCtlRule      float32 = 13      // a rule between those parts: 1 point and its margins
	tabCtlInset     float32 = 5       // room round those controls' highlights inside the tab, above and below; its corners are theirs plus this, so the curves run alike
	tabCtlH         float32 = 30      // the tallest of those controls: the viewer toolbar's buttons
	tabCtlBarH      float32 = 46      // the top tab bar while a tab holds its pane's controls (else 40)
	pathChipH       float32 = 28      // the path chip's capsule in the viewer toolbar: its word above its delay
	pathLeading     float32 = 3       // of a line of it, the room above and below its letters that its two lines share
	pathLineH       float32 = 4.0 / 3 // a line of it before it is laid out, as a multiple of its font size
	toastBottom     float32 = 24      // a passing message, from the window's bottom edge
	toastMaxW       float32 = 560     // and at most this wide
	barRadius       float32 = 10      // its corners
	barIconSize     float32 = 16      // its icons
	grabDot         float32 = 4       // a keyboard dot under the keyboard icon (grabDots)
	grabDotGap      float32 = 3       // between the two
	grabDotBottom   float32 = 1       // from the button's bottom edge
	avatarSize      float32 = 36      // a device's round avatar
	logoSize        float32 = 22      // a vendor logo inside it (about 64%)
	busySize        float32 = 16      // a loading indicator beside text
	busySizeLarge   float32 = 28      // a loading indicator on its own
	chipRadius      float32 = 10      // a chip (a saved sign-in, a state)
	homeMaxW        float32 = 1120
	homeCardMinW    float32 = 300 // a device's card on Home, at least
	homeCardH       float32 = 208 // and its height: the cards of a row match
	homeActionW     float32 = 32  // a service's button on it
	homeOtherH      float32 = 58  // a device in my networks never connected to
	homeTopGap      float32 = 14  // between This device and Connect to a device
	homeTwoColumnsW float32 = 640 // the room they need side by side
	openAsSegmentsW float32 = 560 // Connect's Open as as six segments, in the widest language with room to spare
	openAsMenuW     float32 = 200 // and as a menu in less
	homeColumns     int     = 3   // Home's device cards side by side, at most
	tileGap         float32 = 8   // between a card's status tiles
	sizeMetric      float32 = 34  // a status figure in a host's details
	statusIconSize  float32 = 14  // a status tile's icon
	tileRadius      float32 = 10  // a status tile's corners
	statusTileMinW  float32 = 280 // a status tile in a host's details, at least
	dotSize         float32 = 4   // a dot of a status history
	dotPitch        float32 = 6   // from one dot to the next
	dotInset        float32 = 6   // around the dots
	dotRowsCard     int     = 4   // a history's rows on a device card
	dotRowsFull     int     = 6   // and in a host's details
	noticeBottom    float32 = 24  // the viewer's notices over the picture, from its bottom edge
)

// macOS TitleBarHiddenInset geometry used by headless UI tests when simulating
// AppKit's unified toolbar traffic-light inset on macOS 26/27, where
// contentLayoutRect reserves extra toolbar safe-area height (Height = 67)
// below the 14pt traffic lights (Bottom = 33, centerline = 26pt).
const (
	macTitleBarH       = 67
	macTitleBarLeft    = 80
	macTitleBarBottom  = 33
	macTrafficLightDia = 14
)

// titleBarMetrics computes the bar height and vertical padding for a top bar
// holding controls of height controlH alongside macOS traffic lights.
// Inputs: tb is c.TitleBar().Get(); baseH is the minimum bar height; controlH
// is the height of pills or icon buttons aligned to the traffic lights.
// Returns: the bar height, top padding, and bottom padding in DIPs.
// Notes: on macOS 26/27 with TitleBarHiddenInset, tb.Height includes extra
// contentLayoutRect toolbar margin (~67pt) below the traffic lights; deriving
// the centerline from tb.Bottom aligns controls dead-on with the traffic
// lights without dead vertical whitespace.
func titleBarMetrics(tb ui.TitleBar, baseH, controlH float32) (height, topPad, bottomPad float32) {
	if tb.Bottom <= 0 {
		pad := max((baseH-controlH)/2, 0)
		return baseH, pad, pad
	}
	centerY := tb.Bottom - macTrafficLightDia/2
	topPad = max(centerY-controlH/2, 4)
	bottomPad = 4
	height = max(baseH, topPad+controlH+bottomPad)
	return height, topPad, bottomPad
}

// railMacWidth returns the folded rail width clearing macOS traffic lights
// without adding excessive horizontal whitespace.
func railMacWidth(tb ui.TitleBar) float32 {
	if tb.Left > 0 {
		return max(railWidth(), tb.Left+4)
	}
	return railWidth()
}

// railTopSpacerH returns the top clearance above the folded rail's first
// control (or the tour illustration) so macOS traffic lights never overlap it
// without inheriting contentLayoutRect's extra toolbar safe-area height.
func railTopSpacerH(tb ui.TitleBar) float32 {
	if tb.Bottom > 0 {
		return tb.Bottom + 6
	}
	if tb.Height > 0 {
		return tb.Height
	}
	return 0
}

// paneCorner is the radius of every corner of a pane, a card above the
// panes and protected mode's and the tour's pane (doc/en-us/gui.md,
// "Windows"): paneRadius on macOS; on Windows and Linux, which round the
// window less (Windows 11 at 8 points), paneTightRadius, so that a corner
// meeting the window's never bulges past its curve and the left and right
// corners match.
func paneCorner(goos string) float32 {
	if goos == "darwin" {
		return paneRadius
	}
	return paneTightRadius
}

// sbDoubleClick is how soon a second click on the sidebar's button hides
// the sidebar altogether (sidebarButton): Windows' default double-click
// time.
const sbDoubleClick = 500 * time.Millisecond

// railWidth is the width of the sidebar folded to its icons: on macOS the
// traffic lights' with their inset on either side, so that they and the
// icons share one centre line.
func railWidth() float32 {
	if runtime.GOOS == "darwin" {
		return railMacW
	}
	return railW
}

// busyMark is the loading indicator shown while something is under way:
// loading.dev's Arc (MyGo's loading plugin) in the theme's accent, named
// for assistive technology.
// Inputs: label says what is loading; size is busySize beside text or
// busySizeLarge on its own.
func busyMark(label string, size float32) ui.Element {
	return busyMarkIn(label, size, s.Palette.Accent)
}

// busyMarkIn is busyMark in another colour, such as white on the viewer's black
// stage.
func busyMarkIn(label string, size float32, col s.Color) ui.Element {
	return loading.Arc(loading.Options{Size: size, Color: col}).Label(label)
}

// labelled puts a switch and its visible label side by side (a switch's
// Label names it only for assistive technology).
func labelled(control func(), label string) {
	ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
		control()
		ui.Text(label).Style(s.FontSize(sizeSmall))
	})
}

// groupDigits writes a Device ID in groups of three: "482 916 735".
func groupDigits(id string) string {
	out := make([]byte, 0, len(id)+len(id)/3)
	for i := range len(id) {
		if i > 0 && (len(id)-i)%3 == 0 {
			out = append(out, ' ')
		}
		out = append(out, id[i])
	}
	return string(out)
}

// groupHex splits a fingerprint into groups of four for reading aloud.
func groupHex(fp string) string {
	out := make([]byte, 0, len(fp)+len(fp)/4)
	for i := range len(fp) {
		if i > 0 && i%4 == 0 {
			out = append(out, ' ')
		}
		out = append(out, fp[i])
	}
	return string(out)
}
