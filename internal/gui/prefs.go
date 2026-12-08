package gui

import (
	"log"
	"maps"
	"path/filepath"
	"runtime"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/fsutil"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// Prefs are the GUI's own settings, kept in the state directory.
type Prefs struct {
	// Theme is "system", "light" or "dark".
	Theme string `json:"theme,omitempty"`
	// Language is the chosen interface language ("" follows the system).
	Language string `json:"language,omitempty"`
	// CloseQuits makes the close button quit instead of hiding to the tray.
	CloseQuits bool `json:"close_quits,omitempty"`
	// ShowAtLogin opens the window when Kyokai starts at login; off (the zero
	// value) starts it in the tray.
	ShowAtLogin bool `json:"show_at_login,omitempty"`
	// ShowInCapture lets screenshots, screen sharing, other remote-desktop
	// tools, Kyokai's own video and the AI's screenshots see Kyokai's
	// windows. Off (the zero value) keeps them out of every capture.
	ShowInCapture bool `json:"show_in_capture,omitempty"`
	// Helper: this device lives in the privileged helper (Follow GUI or
	// Background service), so the GUI uses the helper's socket.
	Helper bool `json:"helper,omitempty"`
	// TrayHintShown records that the hide-to-tray notice was shown once.
	TrayHintShown bool `json:"tray_hint_shown,omitempty"`
	// SidebarRail keeps the main window's sidebar folded to its icons.
	SidebarRail bool `json:"sidebar_rail,omitempty"`
	// SidebarHidden hides the sidebar altogether, its button on the
	// top-left pane's header; SidebarRail still says how it comes back.
	SidebarHidden bool `json:"sidebar_hidden,omitempty"`
	// OthersInNetworks also shows on Home the Kyokai devices the joined
	// networks reach that this one never connected to (off by default).
	OthersInNetworks bool `json:"others_in_networks,omitempty"`
	// CheckAppUpdates checks GitHub for a newer signed app once a day;
	// LastAppCheck and AnnouncedApp keep it to one notification a version.
	CheckAppUpdates bool      `json:"check_app_updates"`
	LastAppCheck    time.Time `json:"last_app_check,omitzero"`
	AnnouncedApp    string    `json:"announced_app,omitempty"`
	// AutoInstall installs a found app update without asking: "" (off),
	// autoIdle or autoDaily at AutoInstallHour (0–23, local time); either
	// waits while anything is live (autoInstallNow).
	AutoInstall     string `json:"auto_install,omitempty"`
	AutoInstallHour int    `json:"auto_install_hour"`
	// ResumeInTray: an automatic install relaunched Kyokai while its window
	// was hidden, so the next start stays in the tray; that start clears it.
	ResumeInTray bool `json:"resume_in_tray,omitempty"`
	// KeyboardMode is the viewers' keyboard mode: "map" (also when empty),
	// "translate" or "legacy".
	KeyboardMode string `json:"keyboard_mode,omitempty"`
	// SoundSource is the sound this device shares: "" for what it plays,
	// else an input device's id (Permissions, Sound to share).
	SoundSource string `json:"sound_source,omitempty"`
	// HidePointer hides the ring that marks the host's pointer in the
	// viewers (for hosts whose picture shows their cursor already).
	HidePointer bool `json:"hide_pointer,omitempty"`
	// ToolbarAt is where the viewers' toolbar sits along the picture's top
	// edge, as a share of the room it has: -0.5 at the left, 0 (the zero
	// value) in the middle, 0.5 at the right.
	ToolbarAt float32 `json:"toolbar_at,omitempty"`
	// StoresUnified is the app version whose first start removed the store
	// of the run mode not in use (cleanup.go).
	StoresUnified string `json:"stores_unified,omitempty"`
	// AskedPermissions is the app version that last asked macOS for the
	// privacy permissions on its own.
	AskedPermissions string `json:"asked_permissions,omitempty"`
	// Viewers are the viewer settings chosen for each device, by Device ID.
	Viewers map[string]ViewerPrefs `json:"viewers,omitempty"`
	// NoLogs keeps no logs, crash traces or connection history on this
	// computer, in the GUI and its engine (Security, No logs).
	NoLogs bool `json:"no_logs,omitempty"`
	// Aliases are the names this device's user gave other devices, by
	// Device ID: shown here instead of the names the devices give
	// themselves, and never sent anywhere.
	Aliases map[string]string `json:"aliases,omitempty"`
	// Uses count how often each of a device card's actions ("rdp", "ssh",
	// "vnc", "ai") was used, by Device ID: the card shows the most used first.
	Uses map[string]map[string]int `json:"uses,omitempty"`
	// AISessions are the AI sessions kept on this computer, newest first
	// (aisession.go); never written while NoLogs is on.
	AISessions []AIRecord `json:"ai_sessions,omitempty"`
	// Tour is the first-run tour (tour.go): "pending" from a fresh
	// profile's first start until it is finished or skipped, then "done";
	// "" for a profile from before the tour, which never sees it.
	Tour string `json:"tour,omitempty"`
	// Terminal is how SSH panes' terminals look by default (Settings,
	// General); Terminals a device's own choices over it, by Device ID, a
	// field left zero following the default (TermLook.over).
	Terminal  TermLook            `json:"terminal,omitzero"`
	Terminals map[string]TermLook `json:"terminals,omitempty"`
	// HiddenFiles shows the files whose names start with a dot in SSH
	// panes' files panels.
	HiddenFiles bool `json:"hidden_files,omitempty"`
	// SendKey is what sends an AI prompt: "" Enter (Shift+Enter breaks the
	// line), "shift-enter" the reverse, "button" only the send button.
	SendKey string `json:"send_key,omitempty"`

	// Mobile controller preferences (Android).
	// NavPlacement is "side_on_wide" (default), "bottom" or "side".
	NavPlacement string `json:"nav_placement,omitempty"`
	// RailOnRight places the side navigation rail on the right edge.
	RailOnRight bool `json:"rail_on_right,omitempty"`
	// PointerMode is "trackpad" (default) or "touch".
	PointerMode string `json:"pointer_mode,omitempty"`
	// PointerSpeed scales touchpad motion (0 means 1.6).
	PointerSpeed float32 `json:"pointer_speed,omitempty"`
	// CursorSize is the drawn remote cursor diameter in DIPs (0 means 16).
	CursorSize float32 `json:"cursor_size,omitempty"`
	// PictureTop aligns letterboxed remote pictures to the top edge.
	PictureTop bool `json:"picture_top,omitempty"`
	// SplitKeyboard splits wide on-screen keyboards around a center touchpad.
	SplitKeyboard bool `json:"split_keyboard,omitempty"`
	// AutoKeyboard opens the on-screen keyboard automatically when the screen
	// has generous vertical blank space outside the remote picture (nil means true).
	AutoKeyboard *bool `json:"auto_keyboard,omitempty"`
	// LaptopMode auto-splits at the hinge on half-opened foldables.
	LaptopMode bool `json:"laptop_mode,omitempty"`
	// LaptopSafeArea keeps clear of system bars in laptop mode (nil means true).
	LaptopSafeArea *bool `json:"laptop_safe_area,omitempty"`
	// VideoOverlay shows the live codec/decoder/FPS/RTT bar over the picture.
	VideoOverlay bool `json:"video_overlay,omitempty"`
	// SoundMuted mutes host sound by default on mobile (false means sound on).
	SoundMuted bool `json:"sound_muted,omitempty"`
	// KeepBackgroundSessions keeps remote sessions open in the background
	// via a foreground service; false (the zero value) disconnects sessions
	// when the app moves to the background to save battery and data.
	KeepBackgroundSessions bool `json:"keep_background_sessions,omitempty"`
	// ToolbarHandle is the normalized (0..1) edge position of the collapsed
	// floating toolbar arrow on mobile; nil means top-center (0.5, 0).
	ToolbarHandle *[2]float32 `json:"toolbar_handle,omitempty"`
	// KeyboardOS overrides the on-screen keyboard layout per "<device>:<kind>"
	// ("windows", "macos", "linux", or "" auto).
	KeyboardOS map[string]string `json:"keyboard_os,omitempty"`
	// MobileRecentTargets holds up to 8 recent address/ID strings typed into Connect.
	MobileRecentTargets []string `json:"mobile_recent_targets,omitempty"`
	// MobileAIHistory holds up to 100 task summaries per host seen while connected
	// (never written while NoLogs is on).
	MobileAIHistory map[string][]MobileAITaskSummary `json:"mobile_ai_history,omitempty"`
}

// MobileAITaskSummary is one host AI task summary persisted on mobile across
// restarts (no screenshots or full step payloads).
type MobileAITaskSummary struct {
	ID          uint64 `json:"id"`
	Instruction string `json:"instruction"`
	State       string `json:"state"`
	Steps       int    `json:"steps,omitempty"`
	InputTokens int    `json:"input_tokens,omitempty"`
	OutTokens   int    `json:"output_tokens,omitempty"`
	Updated     int64  `json:"updated"`
}

// AIRecord is an AI session as this computer keeps it (doc/en-us/gui.md,
// "AI sessions"): its id, the device its tasks run on ("" this computer),
// the task it follows there (0 before its first instruction), its title
// (the first instruction until renamed), the task's state as last seen,
// and when it started and last changed (Unix seconds). Never a screenshot.
type AIRecord struct {
	ID      string `json:"id"`
	Device  string `json:"device,omitempty"`
	Task    uint64 `json:"task,omitempty"`
	Title   string `json:"title,omitempty"`
	State   string `json:"state,omitempty"`
	Created int64  `json:"created"`
	Updated int64  `json:"updated"`
}

// autoKeyboardOn reports whether generous blank screen space opens the mobile
// keyboard automatically (true by default when AutoKeyboard is nil).
func (p Prefs) autoKeyboardOn() bool {
	return p.AutoKeyboard == nil || *p.AutoKeyboard
}

// named is what a device says about itself, with the name this device's
// user gave it, if any, in place of its own.
func (p Prefs) named(device string, about localapi.About) localapi.About {
	if alias := p.Aliases[device]; alias != "" {
		about.Name = alias
	}
	return about
}

// ViewerPrefs are the settings a device's viewer opens with: the quality
// preset (0 Faster, 1 Balanced, 2 Sharper), the frame-rate cap ("30 fps"),
// full colour, the codec ("auto" or a codec's name), the resolution
// ("auto", "native", "2160", "1440", "1080", "720"), whether the host's
// sound is muted, and whether Ctrl and
// Cmd (the Windows key) are swapped (nil: the default, swapped between a
// Mac and Windows).
type ViewerPrefs struct {
	Preset int    `json:"preset"`
	FPS    string `json:"fps,omitempty"`
	Full   bool   `json:"full,omitempty"`
	Codec  string `json:"codec,omitempty"`
	Size   string `json:"size,omitempty"`
	Swap   *bool  `json:"swap,omitempty"`
	// Mute: the host's sound is not played.
	Mute bool `json:"mute,omitempty"`
	// Folded: the toolbar is folded to its handle.
	Folded bool `json:"folded,omitempty"`
	// Original: the picture shows at one point per pixel, scrolled,
	// instead of fitted to the window.
	Original bool `json:"original,omitempty"`
	// NoClipboard: the clipboard is not shared with the device, even with
	// its tab in front.
	NoClipboard bool `json:"no_clipboard,omitempty"`
	// Custom: the custom quality's percentage (with the custom preset).
	Custom int `json:"custom,omitempty"`
	// Software: the hardware codec is off.
	Software bool `json:"software,omitempty"`
	// LockAfter: the host locks its screen when the session ends.
	LockAfter bool `json:"lock_after,omitempty"`
	// MultiDisplay holds this device's saved multi-display selection and
	// custom arrangement (multidisplay.go); nil for single-display mode.
	MultiDisplay *MultiDisplayPrefs `json:"multi_display,omitempty"`
}

// MultiDisplayPrefs persists a viewer's multi-display selection and canvas
// arrangement per host display topology.
type MultiDisplayPrefs struct {
	// Sig is the host display topology signature ("x,y,w,h;...") the custom
	// arrangement belongs to; a topology change resets to host layout.
	Sig string `json:"sig,omitempty"`
	// Selected holds the watched host display indices (2+ for multi-display).
	Selected []int `json:"selected,omitempty"`
	// Mode is "host", "horizontal", "vertical", "grid", or "custom".
	Mode string `json:"mode,omitempty"`
	// Offsets holds user-dragged virtual positions [x, y] per display index
	// when Mode is "custom".
	Offsets map[int][2]float32 `json:"offsets,omitempty"`
}

func defaultPrefs() Prefs {
	p := Prefs{Theme: "system", CheckAppUpdates: true, AutoInstallHour: 3}
	if runtime.GOOS == "android" {
		p.OthersInNetworks = true
	}
	return p
}

func prefsPath(stateDir string) string { return filepath.Join(stateDir, "gui.json") }

func loadPrefs(stateDir string) Prefs {
	p := defaultPrefs()
	_, _ = fsutil.ReadJSON(prefsPath(stateDir), &p)
	return p
}

// savePrefs writes the preferences; with No logs on, the AI sessions stay
// out of the file (in memory only).
func savePrefs(stateDir string, p Prefs) error {
	if p.NoLogs {
		p.AISessions = nil
		p.MobileAIHistory = nil
	}
	return fsutil.WriteJSON(prefsPath(stateDir), p)
}

// prefsSaver writes gui.json for writePrefs; tests replace it.
var prefsSaver = savePrefs

// ThemePref is the remembered appearance.
func (a *App) ThemePref() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prefs.Theme
}

// StartHidden reports whether a start at login stays in the tray.
func (a *App) StartHidden() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.prefs.ShowAtLogin
}

// TakeResumeInTray reports whether an automatic install relaunched Kyokai
// from the tray (Prefs.ResumeInTray), and clears it.
// Side effects: writes gui.json when it was set.
func (a *App) TakeResumeInTray() bool {
	a.mu.Lock()
	p := a.prefs
	a.prefs.ResumeInTray = false
	a.mu.Unlock()
	if p.ResumeInTray {
		p.ResumeInTray = false
		_ = savePrefs(a.stateDir, p)
		return true
	}
	return false
}

// LanguagePref is the remembered interface language ("" follows the system).
func (a *App) LanguagePref() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.prefs.Language
}

// viewerPrefs are the settings remembered for a device's viewer, if any.
func (a *App) viewerPrefs(device string) (ViewerPrefs, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	vp, ok := a.prefs.Viewers[device]
	return vp, ok
}

// setViewerPrefs remembers a device's viewer settings.
// Side effects: writes gui.json.
func (a *App) setViewerPrefs(device string, vp ViewerPrefs) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	viewers := make(map[string]ViewerPrefs, len(p.Viewers)+1)
	for k, v := range p.Viewers {
		viewers[k] = v
	}
	viewers[device] = vp
	p.Viewers = viewers
	a.setPrefs(p)
}

// setAlias names a device on this device only; an empty name goes back
// to the one the device gives itself.
// Side effects: writes gui.json.
func (a *App) setAlias(device, name string) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	aliases := maps.Clone(p.Aliases)
	if aliases == nil {
		aliases = map[string]string{}
	}
	if name == "" {
		delete(aliases, device)
	} else {
		aliases[device] = name
	}
	p.Aliases = aliases
	a.setPrefs(p)
}

// setPrefs stores new prefs (caller does not hold a.mu); the preferences'
// writer saves them soon after, off the main thread (prefsChangedLocked).
// Returns: nil; a caller that needs to know whether gui.json took the
// change uses setPrefsNow.
func (a *App) setPrefs(p Prefs) error {
	a.updatePrefs(func() {
		a.prefs = p
		a.prefsChangedLocked()
	})
	return nil
}

// setPrefsNow stores new prefs and writes gui.json before it returns
// (caller does not hold a.mu; not on the main thread for long: the write
// syncs to disk).
// Returns: the error writing gui.json, if any (the change holds for this
// run).
func (a *App) setPrefsNow(p Prefs) error {
	a.updatePrefs(func() {
		a.prefs = p
		a.prefsGen++
	})
	return a.writePrefs()
}

// prefsChangedLocked records a change of a.prefs and wakes the preferences'
// writer, started here the first time: changes made while it writes
// become one write after it, so the last change is always the one saved.
// Notes: the caller holds a.mu; never blocks.
func (a *App) prefsChangedLocked() {
	a.prefsGen++
	if a.prefsDirty == nil {
		a.prefsDirty = make(chan struct{}, 1)
		go func(dirty <-chan struct{}) {
			for range dirty {
				_ = a.writePrefs()
			}
		}(a.prefsDirty)
	}
	select {
	case a.prefsDirty <- struct{}{}:
	default: // a write is already due, and takes this change too
	}
}

// writePrefs writes the prefs as they are now to gui.json, unless the file
// has them already; the writer, setPrefsNow and quitting call it.
// Returns: the write's error.
// Side effects: writes and syncs gui.json outside a.mu; writes go one at
// a time, each with the newest prefs when it starts.
func (a *App) writePrefs() error {
	a.prefsMu.Lock()
	defer a.prefsMu.Unlock()
	a.mu.Lock()
	p, gen := a.prefs, a.prefsGen
	a.mu.Unlock()
	if gen == a.prefsSaved {
		return nil
	}
	err := prefsSaver(a.stateDir, p)
	a.prefsSaved = gen
	if err != nil {
		log.Printf("gui: saving the preferences: %v", err)
	}
	return err
}

// noteUse counts a use of a device card's action (Prefs.Uses).
// Side effects: writes gui.json.
func (a *App) noteUse(device, action string) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	uses := maps.Clone(p.Uses)
	if uses == nil {
		uses = map[string]map[string]int{}
	}
	counts := maps.Clone(uses[device])
	if counts == nil {
		counts = map[string]int{}
	}
	counts[action]++
	uses[device] = counts
	p.Uses = uses
	a.setPrefs(p)
}

// forgetUses drops what a removed device's card counted.
// Side effects: writes gui.json when there was something.
func (a *App) forgetUses(device string) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	if _, ok := p.Uses[device]; !ok {
		return
	}
	uses := maps.Clone(p.Uses)
	delete(uses, device)
	p.Uses = uses
	a.setPrefs(p)
}
