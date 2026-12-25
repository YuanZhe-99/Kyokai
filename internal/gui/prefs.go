package gui

import (
	"bytes"
	"encoding/json"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// currentPrefsSchema is the current gui.json schema version (v0.9.0 = 2).
const currentPrefsSchema = 2

// ServiceViewerPrefs stores per-(device, service) display, scaling, hardware
// codec, audio mute, and Debug HUD preferences for RDP and VNC / Apple Screen
// Sharing.
type ServiceViewerPrefs struct {
	// DisplayMode is "fit", "original", or "dynamic" (empty defaults to
	// "dynamic" for RDP and "fit" for VNC).
	DisplayMode string `json:"display_mode,omitempty"`
	// Resolution is a fixed target pixel resolution ("3840x2160", "2560x1600",
	// "2560x1440", "1920x1200", "1920x1080", "1600x900", "1280x720") or ""
	// for dynamic / server default.
	Resolution string `json:"resolution,omitempty"`
	// Scale is the remote UI scale percentage override (100, 125, 150, 175,
	// 200, 250, 300), or 0 for Auto (match this display's Retina/HiDPI scale).
	Scale int `json:"scale,omitempty"`
	// DisableHiDPI uses 1x logical points instead of physical Retina/HiDPI
	// pixels when true (false by default = High-DPI / Retina enabled).
	DisableHiDPI bool `json:"disable_hidpi,omitempty"`
	// DisableHardwareCodec forces software / fallback codecs when true.
	DisableHardwareCodec bool `json:"disable_hardware_codec,omitempty"`
	// SoundMuted mutes remote desktop audio playback when true.
	SoundMuted bool `json:"sound_muted,omitempty"`
	// Volume is the independent controller playback volume (1..100; 0 means 100%).
	Volume int `json:"volume,omitempty"`
	// Quality selects the VNC / Apple Screen Sharing quality preset
	// ("", "low", "balanced", "high", "ultra", "lossless").
	Quality string `json:"quality,omitempty"`
	// MaxFPS caps Apple Screen Sharing refresh rate (30 or 60; 0 means 60).
	MaxFPS int `json:"max_fps,omitempty"`
	// ShowHUD shows the live protocol / FPS / RTT / decode Debug HUD overlay.
	ShowHUD bool `json:"show_hud,omitempty"`
	// Folded keeps the floating remote desktop toolbar folded to its handle.
	Folded bool `json:"folded,omitempty"`
	// ReverseScroll inverts mouse/trackpad scroll direction for this service.
	ReverseScroll bool `json:"reverse_scroll,omitempty"`
}

// Prefs are the GUI's own settings, kept in the state directory.
type Prefs struct {
	// SchemaVersion records the gui.json migration level (0/1 = v0.8.x, 2 = v0.9.0+).
	SchemaVersion int `json:"schema_version,omitempty"`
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
	// tools and Kyokai's own video see Kyokai's windows. Off (the zero value)
	// keeps them out of every capture.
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
	// NavLayout selects the main window navigation layout: "" or "sidebar" for
	// the left sidebar, "top" for a horizontal top tab bar, which a new
	// install starts with (loadPrefsWithStatus).
	NavLayout string `json:"nav_layout,omitempty"`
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
	// DisplayProfiles holds named multi-display window and split-pane layouts
	// applied on connect or switched mid-session when display count matches.
	DisplayProfiles []DisplayProfile `json:"display_profiles,omitempty"`
	// ServiceViewers are the per-service remote desktop settings keyed by
	// "<device_id>:<service>" ("rdp" or "vnc").
	ServiceViewers map[string]ServiceViewerPrefs `json:"service_viewers,omitempty"`
	// NoLogs keeps no logs, crash traces or connection history on this
	// computer, in the GUI and its engine (Security, No logs).
	NoLogs bool `json:"no_logs,omitempty"`
	// Aliases are the names this device's user gave other devices, by
	// Device ID: shown here instead of the names the devices give
	// themselves, and never sent anywhere.
	Aliases map[string]string `json:"aliases,omitempty"`
	// Uses count how often each of a device card's actions ("rdp", "ssh",
	// "vnc", "nanokvm") was used, by Device ID: the card shows the most used first.
	Uses map[string]map[string]int `json:"uses,omitempty"`
	// LegacyAINotice records that leftover AI fields were detected in gui.json
	// on upgrade and have not yet been cleaned up by the user.
	LegacyAINotice bool `json:"legacy_ai_notice,omitempty"`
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
	// PointerLockRelease is the canonical shortcut ("ctrl+alt+shift+m" when empty)
	// that releases OS relative mouse lock in 3D games.
	PointerLockRelease string `json:"pointer_lock_release,omitempty"`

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
	// Volume is the independent controller playback volume (1..100; 0 means 100%).
	Volume int `json:"volume,omitempty"`
	// DynamicResize enables dynamic host display resolution matching the viewer pane.
	DynamicResize bool `json:"dynamic_resize,omitempty"`
	// DisableHiDPI uses 1x logical points instead of physical Retina/HiDPI pixels.
	DisableHiDPI bool `json:"disable_hidpi,omitempty"`
	// NoVirtualDisplay disables macOS CGVirtualDisplay and switches the physical display mode instead.
	NoVirtualDisplay bool `json:"no_virtual_display,omitempty"`
	// HostResolution holds an explicit host resolution preset (e.g. "2560x1600") for dynamic-display.
	HostResolution string `json:"host_resolution,omitempty"`
	// Scale overrides remote HiDPI UI scale percentage (0 = Auto, 100..300).
	Scale int `json:"scale,omitempty"`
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
	// Profile is the default DisplayProfile ID for this device (empty opens
	// only the host's primary display).
	Profile string `json:"profile,omitempty"`
	// Displays remembers the host's last observed display resolutions (non-secret)
	// for profile reference sizing and device menu display-count hints.
	Displays []DisplayRef `json:"displays,omitempty"`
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
	// SizeMode is "original" (default), "height" (same height), or "width"
	// (same width), scaling displays proportionally in the canvas.
	SizeMode string `json:"size_mode,omitempty"`
	// AllowGap allows empty space between tiles; when false (default), host
	// layouts close gaps and custom drags snap to touch.
	AllowGap bool `json:"allow_gap,omitempty"`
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

func prefsBackupPath(stateDir string) string { return filepath.Join(stateDir, "gui.json.v0.8.bak") }

// loadPrefs reads gui.json from stateDir, performing an atomic, idempotent,
// rollback-safe v0.8.x -> v0.9.0 schema migration when an older file exists.
// Side effects: writes gui.json.v0.8.bak before migrating; on corrupt JSON,
// preserves the unreadable file as gui.json.corrupt and restores from backup
// when available instead of silently discarding data.
func loadPrefs(stateDir string) Prefs {
	p, _ := loadPrefsWithStatus(stateDir)
	return p
}

// loadPrefsWithStatus loads and migrates gui.json, returning whether a corrupt
// file had to be preserved/recovered.
func loadPrefsWithStatus(stateDir string) (Prefs, bool) {
	p := defaultPrefs()
	path := prefsPath(stateDir)
	ok, err := fsutil.ReadJSON(path, &p)
	if err != nil {
		// Never silently discard unreadable preferences: preserve the corrupt
		// copy and attempt rollback from the pre-migration backup.
		corruptPath := filepath.Join(stateDir, "gui.json.corrupt")
		if raw, rerr := os.ReadFile(path); rerr == nil {
			_ = os.WriteFile(corruptPath, raw, 0o600)
		}
		recovered := defaultPrefs()
		if bok, berr := fsutil.ReadJSON(prefsBackupPath(stateDir), &recovered); berr == nil && bok {
			recovered.SchemaVersion = currentPrefsSchema
			_ = savePrefs(stateDir, recovered)
			log.Printf("gui: recovered gui.json from %s (corrupt copy kept at %s)", prefsBackupPath(stateDir), corruptPath)
			return recovered, true
		}
		log.Printf("gui: gui.json unreadable (%v); kept corrupt copy at %s", err, corruptPath)
		return defaultPrefs(), true
	}
	if !ok {
		// A new install starts with the top tabs; a file from before keeps
		// what it says, where "" is the sidebar.
		p.SchemaVersion = currentPrefsSchema
		p.NavLayout = "top"
		return p, false
	}
	if raw, rerr := os.ReadFile(path); rerr == nil && hasLegacyAIPrefs(raw) {
		p.LegacyAINotice = true
	}
	if len(p.DisplayProfiles) > 0 {
		p.DisplayProfiles = sanitizeDisplayProfiles(p.DisplayProfiles)
	}
	if p.SchemaVersion < currentPrefsSchema {
		bak := prefsBackupPath(stateDir)
		if _, statErr := os.Stat(bak); os.IsNotExist(statErr) {
			if raw, rerr := os.ReadFile(path); rerr == nil {
				_ = os.WriteFile(bak, raw, 0o600)
			}
		}
		p.SchemaVersion = currentPrefsSchema
		_ = savePrefs(stateDir, p)
	}
	return p, false
}

// hasLegacyAIPrefs reports whether raw gui.json bytes contain leftover fields
// from the discontinued AI Computer Use feature.
func hasLegacyAIPrefs(raw []byte) bool {
	var probe struct {
		AISessions      json.RawMessage           `json:"ai_sessions"`
		SendKey         string                    `json:"send_key"`
		MobileAIHistory json.RawMessage           `json:"mobile_ai_history"`
		OpenAs          string                    `json:"open_as"`
		Uses            map[string]map[string]int `json:"uses"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return false
	}
	nonEmptyJSON := func(b json.RawMessage) bool {
		b = bytes.TrimSpace(b)
		return len(b) > 0 && !bytes.Equal(b, []byte("null")) && !bytes.Equal(b, []byte("[]")) && !bytes.Equal(b, []byte("{}"))
	}
	if nonEmptyJSON(probe.AISessions) || nonEmptyJSON(probe.MobileAIHistory) || probe.SendKey != "" || probe.OpenAs == "ai" {
		return true
	}
	for _, counts := range probe.Uses {
		if counts["ai"] > 0 {
			return true
		}
	}
	return false
}

// legacyAIFilesExist reports whether any discontinued AI state files or
// folders remain in stateDir.
func legacyAIFilesExist(stateDir string) bool {
	if stateDir == "" {
		return false
	}
	for _, name := range []string{"ai.json", "ai-tasks.json", "ai-conversations"} {
		if _, err := os.Stat(filepath.Join(stateDir, name)); err == nil {
			return true
		}
	}
	return false
}

// hasLegacyAI reports whether leftover data from the discontinued AI feature
// remains in the engine, in gui.json, or in this profile's state directory.
func (a *App) hasLegacyAI() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status != nil && a.status.LegacyAI {
		return true
	}
	if a.prefs.LegacyAINotice {
		return true
	}
	return legacyAIFilesExist(a.stateDir)
}

// cleanLegacyAI removes leftover local files, saved API keys, and GUI
// preference fields from the discontinued AI feature after user confirmation.
// Side effects: sends ai.legacy.clear to the engine, deletes legacy files in
// stateDir, rewrites gui.json cleanly, and shows a confirmation toast.
func (a *App) cleanLegacyAI() {
	a.update(func() { a.busy["legacy-ai"] = true })
	go func() {
		a.mu.Lock()
		connected, stateDir := a.connected, a.stateDir
		a.mu.Unlock()
		var err error
		if connected {
			_, err = a.request(localapi.RequestLegacyAIClear)
		}
		if err == nil && stateDir != "" {
			for _, name := range []string{"ai.json", "ai-tasks.json"} {
				if rerr := os.Remove(filepath.Join(stateDir, name)); rerr != nil && !os.IsNotExist(rerr) && err == nil {
					err = rerr
				}
			}
			if rerr := os.RemoveAll(filepath.Join(stateDir, "ai-conversations")); rerr != nil && err == nil {
				err = rerr
			}
		}
		if err == nil {
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			p.LegacyAINotice = false
			if len(p.Uses) > 0 {
				uses := make(map[string]map[string]int, len(p.Uses))
				for dev, counts := range p.Uses {
					next := maps.Clone(counts)
					delete(next, "ai")
					if len(next) > 0 {
						uses[dev] = next
					}
				}
				if len(uses) == 0 {
					uses = nil
				}
				p.Uses = uses
			}
			err = a.setPrefsNow(p)
		}
		a.update(func() {
			delete(a.busy, "legacy-ai")
			if err != nil {
				a.setToast(err.Error(), true)
				return
			}
			if a.status != nil {
				a.status.LegacyAI = false
			}
			a.setToast(L.LegacyAiCleanedToast(), false)
		})
	}()
}

// savePrefs writes the preferences to gui.json.
func savePrefs(stateDir string, p Prefs) error {
	if len(p.DisplayProfiles) > 0 {
		p.DisplayProfiles = sanitizeDisplayProfiles(p.DisplayProfiles)
	}
	if p.SchemaVersion < currentPrefsSchema {
		p.SchemaVersion = currentPrefsSchema
	}
	return fsutil.WriteJSON(prefsPath(stateDir), p)
}

// serviceViewerPrefs returns saved per-(device, service) viewer preferences.
func (a *App) serviceViewerPrefs(device, service string) ServiceViewerPrefs {
	if a == nil {
		return ServiceViewerPrefs{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.prefs.ServiceViewers == nil {
		return ServiceViewerPrefs{}
	}
	return a.prefs.ServiceViewers[device+":"+service]
}

// setServiceViewerPrefs persists per-(device, service) viewer preferences.
// Side effects: writes gui.json.
func (a *App) setServiceViewerPrefs(device, service string, sv ServiceViewerPrefs) {
	if a == nil {
		return
	}
	a.mu.Lock()
	next := make(map[string]ServiceViewerPrefs, len(a.prefs.ServiceViewers)+1)
	maps.Copy(next, a.prefs.ServiceViewers)
	next[device+":"+service] = sv
	a.prefs.ServiceViewers = next
	a.prefsChangedLocked()
	a.mu.Unlock()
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
		// The handoff and cleanup own these fields. An editor may have opened earlier.
		p.Helper, p.StoresUnified = a.prefs.Helper, a.prefs.StoresUnified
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
		p.Helper, p.StoresUnified = a.prefs.Helper, a.prefs.StoresUnified
		a.prefs = p
		a.prefsGen++
	})
	return a.writePrefs()
}

// prefsChangedLocked schedules one writer for a burst of edits.
// Notes: the caller holds a.mu. Release the writer slot under the same lock
// as the last generation check, including on failure. Retry on edits or quit.
func (a *App) prefsChangedLocked() {
	a.prefsGen++
	if a.prefsWriting {
		return
	}
	a.prefsWriting = true
	go func(gen uint64) {
		for {
			_ = a.writePrefs()
			a.mu.Lock()
			if gen == a.prefsGen {
				a.prefsWriting = false
				a.mu.Unlock()
				return
			}
			gen = a.prefsGen
			a.mu.Unlock()
		}
	}(a.prefsGen)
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
	if err != nil {
		log.Printf("gui: saving the preferences: %v", err)
	} else {
		a.prefsSaved = gen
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

// mergeViewerPrefs merges a promoted legacy 9-digit ViewerPrefs into a newer
// 16-hex NodeID entry, keeping explicit non-zero values on cur while carrying
// over saved display modes, profiles, and viewer preferences from old.
func mergeViewerPrefs(cur, old ViewerPrefs) ViewerPrefs {
	if cur.Preset == 0 && old.Preset != 0 {
		cur.Preset = old.Preset
	}
	if cur.FPS == "" {
		cur.FPS = old.FPS
	}
	cur.Full = cur.Full || old.Full
	if cur.Codec == "" {
		cur.Codec = old.Codec
	}
	if cur.Size == "" {
		cur.Size = old.Size
	}
	if cur.Swap == nil && old.Swap != nil {
		v := *old.Swap
		cur.Swap = &v
	}
	cur.Mute = cur.Mute || old.Mute
	if cur.Volume == 0 {
		cur.Volume = old.Volume
	}
	cur.DynamicResize = cur.DynamicResize || old.DynamicResize
	cur.DisableHiDPI = cur.DisableHiDPI || old.DisableHiDPI
	cur.NoVirtualDisplay = cur.NoVirtualDisplay || old.NoVirtualDisplay
	if cur.HostResolution == "" {
		cur.HostResolution = old.HostResolution
	}
	if cur.Scale == 0 {
		cur.Scale = old.Scale
	}
	cur.Folded = cur.Folded || old.Folded
	cur.Original = cur.Original || old.Original
	cur.NoClipboard = cur.NoClipboard || old.NoClipboard
	if cur.Custom == 0 {
		cur.Custom = old.Custom
	}
	cur.Software = cur.Software || old.Software
	cur.LockAfter = cur.LockAfter || old.LockAfter
	if cur.MultiDisplay == nil && old.MultiDisplay != nil {
		cp := *old.MultiDisplay
		cp.Selected = slices.Clone(old.MultiDisplay.Selected)
		cp.Offsets = maps.Clone(old.MultiDisplay.Offsets)
		cur.MultiDisplay = &cp
	}
	if cur.Profile == "" {
		cur.Profile = old.Profile
	}
	if len(cur.Displays) == 0 && len(old.Displays) > 0 {
		cur.Displays = slices.Clone(old.Displays)
	}
	return cur
}

// mergeServiceViewerPrefs merges a promoted legacy ServiceViewerPrefs into cur,
// preserving explicit settings on cur and filling unset fields from old.
func mergeServiceViewerPrefs(cur, old ServiceViewerPrefs) ServiceViewerPrefs {
	if cur.DisplayMode == "" {
		cur.DisplayMode = old.DisplayMode
	}
	if cur.Resolution == "" {
		cur.Resolution = old.Resolution
	}
	if cur.Scale == 0 {
		cur.Scale = old.Scale
	}
	cur.DisableHiDPI = cur.DisableHiDPI || old.DisableHiDPI
	cur.DisableHardwareCodec = cur.DisableHardwareCodec || old.DisableHardwareCodec
	cur.SoundMuted = cur.SoundMuted || old.SoundMuted
	if cur.Volume == 0 {
		cur.Volume = old.Volume
	}
	if cur.Quality == "" {
		cur.Quality = old.Quality
	}
	if cur.MaxFPS == 0 {
		cur.MaxFPS = old.MaxFPS
	}
	cur.ShowHUD = cur.ShowHUD || old.ShowHUD
	cur.Folded = cur.Folded || old.Folded
	cur.ReverseScroll = cur.ReverseScroll || old.ReverseScroll
	return cur
}

// migratePromotedIDs atomically and idempotently migrates per-device maps and
// slices inside p from legacy 9-digit IDs to verified 16-hex unified NodeIDs
// reported by the engine in Status.PromotedIDs.
// Inputs: p is the GUI Prefs struct to update; promoted maps old_9d -> new_16hex.
// Returns: true if any entry in p changed (requiring gui.json persistence).
func migratePromotedIDs(p *Prefs, promoted map[string]string) bool {
	if p == nil || len(promoted) == 0 {
		return false
	}
	pairs := make(map[string]string, len(promoted))
	for oldRaw, newRaw := range promoted {
		oldID := localapi.NormalizeDeviceID(oldRaw)
		newID := localapi.NormalizeDeviceID(newRaw)
		if oldID == "" || newID == "" || oldID == newID {
			continue
		}
		pairs[oldID] = newID
	}
	if len(pairs) == 0 {
		return false
	}

	changed := false

	// 1. Viewers (includes DisplayProfile default assignment and display refs).
	if len(p.Viewers) > 0 {
		var viewers map[string]ViewerPrefs
		for oldID, newID := range pairs {
			oldVP, ok := p.Viewers[oldID]
			if !ok {
				continue
			}
			if viewers == nil {
				viewers = maps.Clone(p.Viewers)
			}
			if curVP, exists := viewers[newID]; exists {
				viewers[newID] = mergeViewerPrefs(curVP, oldVP)
			} else {
				viewers[newID] = oldVP
			}
			delete(viewers, oldID)
			changed = true
		}
		if viewers != nil {
			p.Viewers = viewers
		}
	}

	// 2. ServiceViewers ("<device_id>:<service>").
	if len(p.ServiceViewers) > 0 {
		var svs map[string]ServiceViewerPrefs
		for k, oldSV := range p.ServiceViewers {
			dev, svc, ok := strings.Cut(k, ":")
			if !ok {
				continue
			}
			newID, ok := pairs[dev]
			if !ok {
				continue
			}
			if svs == nil {
				svs = maps.Clone(p.ServiceViewers)
			}
			newKey := newID + ":" + svc
			if curSV, exists := svs[newKey]; exists {
				svs[newKey] = mergeServiceViewerPrefs(curSV, oldSV)
			} else {
				svs[newKey] = oldSV
			}
			delete(svs, k)
			changed = true
		}
		if svs != nil {
			p.ServiceViewers = svs
		}
	}

	// 3. Aliases.
	if len(p.Aliases) > 0 {
		var aliases map[string]string
		for oldID, newID := range pairs {
			oldAlias, ok := p.Aliases[oldID]
			if !ok {
				continue
			}
			if aliases == nil {
				aliases = maps.Clone(p.Aliases)
			}
			if aliases[newID] == "" && oldAlias != "" {
				aliases[newID] = oldAlias
			}
			delete(aliases, oldID)
			changed = true
		}
		if aliases != nil {
			p.Aliases = aliases
		}
	}

	// 4. Uses (additive merge of service action counts).
	if len(p.Uses) > 0 {
		var uses map[string]map[string]int
		for oldID, newID := range pairs {
			oldUses, ok := p.Uses[oldID]
			if !ok {
				continue
			}
			if uses == nil {
				uses = make(map[string]map[string]int, len(p.Uses))
				for k, v := range p.Uses {
					uses[k] = maps.Clone(v)
				}
			}
			dst := uses[newID]
			if dst == nil {
				dst = map[string]int{}
			}
			for act, n := range oldUses {
				dst[act] += n
			}
			if len(dst) > 0 {
				uses[newID] = dst
			}
			delete(uses, oldID)
			changed = true
		}
		if uses != nil {
			p.Uses = uses
		}
	}

	// 5. Terminals (per-device SSH look overrides).
	if len(p.Terminals) > 0 {
		var terms map[string]TermLook
		for oldID, newID := range pairs {
			oldTerm, ok := p.Terminals[oldID]
			if !ok {
				continue
			}
			if terms == nil {
				terms = maps.Clone(p.Terminals)
			}
			if curTerm, exists := terms[newID]; exists {
				terms[newID] = curTerm.over(oldTerm)
			} else {
				terms[newID] = oldTerm
			}
			delete(terms, oldID)
			changed = true
		}
		if terms != nil {
			p.Terminals = terms
		}
	}

	// 6. KeyboardOS ("<device_id>:<kind>").
	if len(p.KeyboardOS) > 0 {
		var kb map[string]string
		for k, val := range p.KeyboardOS {
			dev, kind, ok := strings.Cut(k, ":")
			if !ok {
				continue
			}
			newID, ok := pairs[dev]
			if !ok {
				continue
			}
			if kb == nil {
				kb = maps.Clone(p.KeyboardOS)
			}
			newKey := newID + ":" + kind
			if kb[newKey] == "" && val != "" {
				kb[newKey] = val
			}
			delete(kb, k)
			changed = true
		}
		if kb != nil {
			p.KeyboardOS = kb
		}
	}

	// 7. MobileRecentTargets (rewrite formatted/compact old IDs and deduplicate).
	if len(p.MobileRecentTargets) > 0 {
		rewritten := false
		out := make([]string, 0, len(p.MobileRecentTargets))
		seen := make(map[string]bool, len(p.MobileRecentTargets))
		for _, rt := range p.MobileRecentTargets {
			next := rt
			if dev, addr := parseTarget(rt); addr == "" && dev != "" {
				if newID, ok := pairs[dev]; ok {
					next = formatDeviceID(newID)
					rewritten = true
				}
			}
			norm := next
			if dev, addr := parseTarget(next); addr == "" && dev != "" {
				norm = dev
			}
			if seen[norm] {
				rewritten = true
				continue
			}
			seen[norm] = true
			out = append(out, next)
		}
		if rewritten {
			p.MobileRecentTargets = out
			changed = true
		}
	}

	return changed
}

// applyPromotedIDsLocked migrates persisted Prefs and live in-memory UI state
// for any old_9d -> new_16hex promotions reported by the engine.
// Notes: caller holds a.mu.
func (a *App) applyPromotedIDsLocked(promoted map[string]string) bool {
	if len(promoted) == 0 {
		return false
	}
	prefsChanged := migratePromotedIDs(&a.prefs, promoted)
	for oldRaw, newRaw := range promoted {
		oldID := localapi.NormalizeDeviceID(oldRaw)
		newID := localapi.NormalizeDeviceID(newRaw)
		if oldID == "" || newID == "" || oldID == newID {
			continue
		}
		if a.activeProfiles != nil {
			if prof, ok := a.activeProfiles[oldID]; ok {
				if a.activeProfiles[newID] == "" {
					a.activeProfiles[newID] = prof
				}
				delete(a.activeProfiles, oldID)
			}
		}
		if a.watch.rings != nil {
			if ring, ok := a.watch.rings[oldID]; ok {
				if a.watch.rings[newID] == nil {
					a.watch.rings[newID] = ring
				}
				delete(a.watch.rings, oldID)
			}
		}
		if a.rename.device == oldID {
			a.rename.device = newID
		}
		if a.routesEdit.device == oldID {
			a.routesEdit.device = newID
		}
		if a.mobile != nil {
			if a.mobile.selectedDev == oldID {
				a.mobile.selectedDev = newID
			}
			if a.mobile.aliasDev == oldID {
				a.mobile.aliasDev = newID
			}
		}
	}
	if prefsChanged {
		a.prefsChangedLocked()
	}
	return prefsChanged
}
