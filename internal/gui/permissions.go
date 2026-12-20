package gui

import (
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// permissionPanes are System Settings' Privacy & Security panes per
// permission (macOS).
var permissionPanes = map[string]string{
	"screen":        "x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture",
	"accessibility": "x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility",
	"microphone":    "x-apple.systempreferences:com.apple.preference.security?Privacy_Microphone",
}

// permissionsMissing reports whether a privacy permission Kyokai needs is
// missing (macOS); false where the system has none.
func permissionsMissing(p *localapi.Permissions) bool {
	return p != nil && !(p.Screen && p.Accessibility && p.Keychain)
}

// permissionsCard shows on Home, while one is missing, the system's privacy
// permissions Kyokai needs (macOS): under its title as Home's sections
// have one, a card of the rows Access lists them in (privacyList), each
// Allowed or with Allow (Access lists them always: privacySection).
func (a *App) permissionsCard() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.mu.Lock()
		var p *localapi.Permissions
		if a.status != nil {
			p = a.status.Permissions
		}
		helperMode := a.status != nil && a.status.RunMode == "helper"
		a.mu.Unlock()
		if p == nil || !permissionsMissing(p) {
			return
		}
		ui.Text(L.PermissionsTitle()).Style(s.FontSize(sizeHeading), s.FontWeight(s.Bold), s.Padding(14, 2, 0, 2))
		ui.Column().Key("home-perms").Style(s.Width(s.Fill), s.Radius(cardRadius), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Background(s.Palette.Surface), s.Overflow(s.Clip)).Children(func() {
			a.privacyList(&rows{a: a, layout: a.formRows()}, "home-perm", p, helperMode)
		})
	})
}

// keychainUnlockTimeout covers Linux's 60-second Secret Service unlock prompt
// wait (store::WAIT) plus margin for macOS's Keychain prompt and core rebuild.
const keychainUnlockTimeout = 70 * time.Second

// unlockSecrets asks the engine to reopen a denied or locked credential store
// interactively (allowing the OS to show its unlock prompt) and rebuild the
// core on the saved store.
// Side effects: disables Unlock controls while the request runs; shows a toast
// if the request fails.
func (a *App) unlockSecrets() {
	a.mu.Lock()
	if a.busy == nil {
		a.busy = map[string]bool{}
	}
	if a.busy["unlock"] {
		a.mu.Unlock()
		return
	}
	a.busy["unlock"] = true
	a.mu.Unlock()
	a.bumpUI()
	go func() {
		client := localapi.NewClient(a.sock())
		client.Timeout = keychainUnlockTimeout
		_, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestPermission, Permission: "keychain"})
		a.update(func() {
			delete(a.busy, "unlock")
			if err != nil {
				a.setToast(err.Error(), true)
			}
		})
	}()
}

// askPermission asks the system for a permission. In No privileges the app
// asks for a privacy permission itself, so that a prompt is the app's own;
// the grant covers the engine, which macOS counts as part of the app. In
// the helper modes the engine asks its session agent, Kyokai Helper, whose
// own grants count. For the Keychain, the engine opens its store again and
// the OS may ask. With open it also shows a privacy permission's pane in System
// Settings, where a permission asked for before is granted.
func (a *App) askPermission(name string, open bool) {
	if name == "keychain" {
		a.unlockSecrets()
		return
	}
	go func() {
		a.mu.Lock()
		helperMode := a.status != nil && a.status.RunMode == "helper"
		a.mu.Unlock()
		_, pane := permissionPanes[name]
		if lib, err := coreLib(); pane && !helperMode && err == nil {
			_, _ = lib.PrivacyRequest(name)
		} else {
			_, _ = a.requestWith(localapi.Request{Type: localapi.RequestPermission, Permission: name})
		}
		if open {
			if pane, ok := permissionPanes[name]; ok {
				_ = mygo.Shell.OpenExternal(pane)
			}
		}
	}()
}

// reopen quits Kyokai and starts it again, so that the engine started anew
// sees a Screen Recording grant.
func (a *App) reopen() {
	go a.relaunch()
}

// markAsked notes that this run asked for a privacy permission (the
// Keychain needs no restart). Notes: the caller holds a.mu.
func (a *App) markAsked(name string) {
	if _, privacy := permissionPanes[name]; !privacy {
		return
	}
	if a.asked == nil {
		a.asked = map[string]bool{}
	}
	a.asked[name] = true
}

// restartAgent starts the helper's session agent anew, which then has the
// privacy permissions granted to Kyokai Helper since it started.
func (a *App) restartAgent() {
	go func() {
		_, err := a.request(localapi.RequestAgentRestart)
		a.update(func() {
			if err != nil {
				a.setToast(err.Error(), true)
			} else {
				a.setToast(L.HelperRestarted(), false)
			}
		})
	}()
}

// permissionsChanged asks once per app version, at the first status that
// names permissions, for the missing ones (macOS shows its own prompts).
// Notes: the caller holds a.mu.
func (a *App) permissionsChanged(st *localapi.Status) {
	if st.Permissions == nil || a.permissionsAsked {
		return
	}
	a.permissionsAsked = true
	if a.prefs.AskedPermissions == version.Version {
		return
	}
	a.prefs.AskedPermissions = version.Version
	a.prefsChangedLocked()
	for name, granted := range map[string]bool{"screen": st.Permissions.Screen,
		"accessibility": st.Permissions.Accessibility} {
		if !granted {
			a.markAsked(name)
			a.askPermission(name, false)
		}
	}
}
