package gui

import (
	"github.com/YuanZhe-99/MyGo-UI/forms"

	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/engine"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

const sourceURL = "https://github.com/YuanZhe-99/Kyokai"

// engineState shows, in place of a page, why there is no status yet:
// Starting…, or that the engine is not running and why; a profile parked
// by a move to the helper shows its own (movedCard).
// Returns: whether there is a status to show the page with.
func (a *App) engineState() bool {
	a.mu.Lock()
	connected, errText, st := a.connected, a.engineErr, a.status
	a.mu.Unlock()
	if connected && st != nil && st.Moved == "" {
		return true
	}
	switch {
	case connected && st != nil:
		a.movedCard()
	case errText == "":
		emptyState("engine-starting", func() { busyMark(L.EngineStarting(), busySizeLarge) }, "", L.EngineStarting(), nil)
	default:
		emptyState("engine-down", func() { noticeIcon(rowPower, s.Palette.Danger) }, L.EngineDown(), errText, nil)
	}
	return false
}

// emptyState is what a pane or page shows in place of its content,
// centred: a mark, a title and the words under it ("" for none, the words
// selectable), then its actions (nil for none).
func emptyState(key string, mark func(), title, about string, actions func()) {
	ui.Column().Key(key).Style(s.Width(s.Fill), s.Padding(emptyTop, 24, 24, 24), s.Gap(10), s.Align(s.Center)).Children(func() {
		mark()
		if title != "" {
			ui.Text(title).Style(s.FontSize(sizeHeading), s.FontWeight(600), s.TextAlign(s.Center), s.MaxWidth(emptyW))
		}
		if about != "" {
			ui.Text(about).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.TextAlign(s.Center), s.MaxWidth(emptyW)).Selectable()
		}
		if actions != nil {
			ui.Row().Style(s.Gap(8), s.Margin(6, 0, 0, 0)).Children(actions)
		}
	})
}

func secretsNote(p string) string {
	switch p {
	case "os-store":
		return L.SecretsOSStore()
	case "memory-only":
		return L.SecretsMemoryOnly()
	case "unreadable":
		return L.SecretsUnreadable()
	case "denied":
		return L.SecretsDenied()
	}
	return p
}

// engineStateKey returns the coarse connection state for DynamicOn so pages
// mount once when the engine is ready instead of remounting every 500 ms.
func (a *App) engineStateKey() string {
	a.ensureSigs()
	a.statusRev.Get()
	a.mu.Lock()
	connected, errText, st := a.connected, a.engineErr, a.status
	a.mu.Unlock()
	if connected && st != nil && st.Moved == "" {
		return "ready"
	}
	if connected && st != nil {
		return "moved:" + st.Moved
	}
	if errText == "" {
		return "starting"
	}
	return "down:" + errText
}

// withEngineReady shows the engine status placeholder until the engine is
// ready, and mounts body once ready (without remounting on status ticks).
func (a *App) withEngineReady(body func()) {
	ui.DynamicOn(a.engineStateKey, func(k string) {
		if k == "ready" {
			body()
			return
		}
		a.engineState()
	})
}

// securityView is the Security page: the device identity, protected mode,
// and what Kyokai lets others see and keeps on this computer.
func (a *App) securityView() {
	settingsPage(L.NavSecurityPrivacy(), L.SettingsAboutSecurity(), func() {
		a.withEngineReady(func() {
			a.identitySettings()
			a.keysSettings()
			a.privacySettings()
		})
	})
}

// generalView is the General page: the app's language and look, and how it
// starts and closes.
func (a *App) generalView() {
	a.ensureSigs()
	settingsPage(L.SettingsGeneral(), L.SettingsAboutGeneral(), func() {
		a.section("look", L.SectionLook(), nil, func(r *rows) {
			r.layout.Field("lang", prefLanguage, L.SettingsLanguage(), L.SettingsLanguageAbout(), func() {
				a.languageSelect("lang-select")
			})
			themes := []string{"system", "light", "dark"}
			themeIdx := syncedSignal(func() int {
				a.mu.Lock()
				th := a.prefs.Theme
				a.mu.Unlock()
				return max(slices.Index(themes, th), 0)
			}, a.prefsRev)
			r.layout.Field("theme", prefSystem, L.SettingsTheme(), "", func() {
				forms.Choices("theme-seg", L.SettingsTheme(), themeIdx, []string{L.ThemeSystem(), L.ThemeLight(), L.ThemeDark()}, func(idx int) { a.setAppearance(themes[idx]) })
			})
			navLayouts := []string{"sidebar", "top"}
			navIdx := syncedSignal(func() int {
				return max(slices.Index(navLayouts, a.effectiveNavLayout()), 0)
			}, a.prefsRev)
			r.layout.Field("nav-layout", prefLayout, L.SettingsNavLayout(), "", func() {
				forms.Choices("nav-layout-seg", L.SettingsNavLayout(), navIdx, []string{L.SettingsNavSidebar(), L.SettingsNavTop()}, func(idx int) {
					a.setNavLayout(navLayouts[idx])
				})
			})
		})
		a.section("start", L.SectionStart(), nil, func(r *rows) {
			login := syncedSignal(func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.openAtLogin
			}, a.uiRev)
			r.row("login", tile(rowPower), setting{title: L.SettingsOpenAtLogin(), about: L.SettingsOpenAtLoginHint()}, func() {
				ui.Switch(login, "").Key("login-sw").Label(L.SettingsOpenAtLogin()).OnChange(func() {
					a.setOpenAtLogin(login.Peek())
				})
			})
			tray := syncedSignal(func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				return !a.prefs.ShowAtLogin
			}, a.prefsRev)
			r.row("login-tray", tile(rowTray), setting{title: L.SettingsStartHidden(), about: L.SettingsStartHiddenAbout()}, func() {
				ui.Switch(tray, "").Key("login-tray-sw").Label(L.SettingsStartHidden()).OnChange(func() {
					a.mu.Lock()
					p := a.prefs
					a.mu.Unlock()
					p.ShowAtLogin = !tray.Peek()
					a.setPrefs(p)
				})
			})
			closeIdx := syncedSignal(func() int {
				a.mu.Lock()
				q := a.prefs.CloseQuits
				a.mu.Unlock()
				if q {
					return 1
				}
				return 0
			}, a.prefsRev)
			r.layout.Field("close", prefClose, L.SettingsCloseButton(), L.SettingsCloseButtonAbout(), func() {
				forms.Choices("close-seg", L.SettingsCloseButton(), closeIdx, []string{L.CloseHide(), L.CloseQuit()}, func(idx int) {
					a.mu.Lock()
					p := a.prefs
					a.mu.Unlock()
					p.CloseQuits = idx == 1
					a.setPrefs(p)
				})
			})
		})
	})
}

// sessionsView edits local session defaults without changing a device's overrides.
func (a *App) sessionsView() {
	a.ensureSigs()
	settingsPage(L.SettingsSessions(), "", func() {
		a.section("pointer", L.MobileSectionInput(), nil, func(r *rows) {
			recSig := ui.NewSignal(false)
			r.row("pointer-lock-release", tile(barPointer), setting{title: L.SettingsPointerLockRelease(), about: L.SettingsPointerLockReleaseAbout()}, func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					rec := ui.ButtonBase().Key("pointer-lock-record").Focusable().
						Label(L.SettingsPointerLockRelease()).
						Style(
							s.Padding(5, 12), s.Radius(8), s.BorderWidth(1),
							s.BorderColor(func() s.Color {
								if recSig.Get() {
									return s.Palette.Accent
								}
								return s.Palette.Border
							}),
							s.Background(func() s.Color {
								if recSig.Get() {
									return s.Palette.Accent.Alpha(0.14)
								}
								return s.Palette.Surface
							}),
						)
					rec.Children(func() {
						ui.Text(func() string {
							a.prefsRev.Get()
							if recSig.Get() {
								return L.PointerLockPressKeys()
							}
							return a.pointerLockReleaseKeysFor(runtime.GOOS)
						}).Style(s.FontSize(sizeSmall), s.FontWeight(s.Medium), s.NoWrap(true), s.TextColor(func() s.Color {
							if recSig.Get() {
								return s.Palette.Accent
							}
							return s.Palette.Text
						}))
					})
					rec.OnClick(func() {
						recSig.Set(!recSig.Peek())
						if recSig.Peek() {
							rec.Focus()
						}
					})
					rec.OnFocusLeave(func() {
						recSig.Set(false)
					})
					rec.OnKey(func(ev ui.KeyEvent) bool {
						if !recSig.Peek() {
							return false
						}
						if ev.Key == ui.KeyEscape && ev.Mods&(ui.Ctrl|ui.Alt|ui.Shift|ui.Super) == 0 {
							recSig.Set(false)
							return true
						}
						if spec, ok := recordPointerReleaseSpec(ev.Key, ev.Mods); ok {
							a.mu.Lock()
							p := a.prefs
							a.mu.Unlock()
							p.PointerLockRelease = spec
							_ = a.setPrefs(p)
							a.bumpPrefs()
							recSig.Set(false)
							return true
						}
						return true
					})
					ui.Show(func() bool {
						a.prefsRev.Get()
						a.mu.Lock()
						custom := a.prefs.PointerLockRelease != ""
						a.mu.Unlock()
						return custom
					}, func() {
						ui.Button(L.PointerLockReset()).Key("pointer-lock-reset").OnClick(func() {
							a.mu.Lock()
							p := a.prefs
							a.mu.Unlock()
							p.PointerLockRelease = ""
							_ = a.setPrefs(p)
							a.bumpPrefs()
						})
					})
				})
			})
		})
		a.section("terminal", L.SectionTerminal(), nil, func(r *rows) {
			ui.Dynamic(func() {
				a.prefsRev.Get()
				a.mu.Lock()
				term := a.prefs.Terminal
				a.mu.Unlock()
				termLookForm("term", term, nil, func(id, title string, control func()) {
					about := ""
					if id == "term-light" {
						about = L.SettingsTermAbout()
					}
					r.layout.Field(id, kindSSH, title, about, control)
				}, func(l TermLook) {
					a.setTermLook("", l)
				})
				r.block("term-preview", func() {
					preview := ui.Column().Style(s.Width(s.Fill))
					size := preview.Size()
					preview.Children(func() {
						ui.DynamicOn(func() bool { return size.Get().Width < 2*homeCardMinW }, func(stacked bool) {
							termPreview("term-preview-in", term.over(TermLook{}), stacked)
						})
					})
				})
			})
		})
	})
}

// runModeView is the Run mode page: where this device runs
// (runModeSection).
func (a *App) runModeView() {
	settingsPage(L.SettingsRunMode(), L.SettingsAboutRunMode(), func() {
		a.withEngineReady(func() {
			a.runModeSection()
		})
	})
}

// aboutView is the About & updates page: Kyokai, its license and the open
// source licenses; updates; and diagnostics.
func (a *App) aboutView() {
	settingsPage(L.NavAboutUpdates(), L.SettingsAboutAbout(), func() {
		a.aboutSection()
		a.updateSection()
		a.section("help", L.PrefHelp(), nil, func(r *rows) {
			r.row("tour", tile(navAbout), setting{title: L.TourAgain(), about: L.TourAgainAbout()}, func() {
				ui.Button(L.TourAgainShow()).Key("tour-again").OnClick(func() {
					a.openTour()
				})
			})
		})
		a.withEngineReady(func() {
			a.diagnostics()
		})
	})
}

// identitySettings is the Security & privacy page's Device identity: the
// Device ID, the friendly name and whether it shows in the networks, the
// fingerprint, back up or restore, and reset.
func (a *App) identitySettings() {
	a.ensureSigs()
	a.section("identity", L.SettingsIdentity(), nil, func(r *rows) {
		r.row("id", tile(rowID), setting{title: L.HomeDeviceID(), about: L.IdentityIDAbout()}, func() {
			ui.Text(func() string {
				a.statusRev.Get()
				a.mu.Lock()
				defer a.mu.Unlock()
				if a.status == nil {
					return ""
				}
				return formatDeviceID(a.status.DeviceID)
			}).Style(s.FontFeatures("tnum")).Selectable()
			ui.Button(L.ActionCopy()).Key("id-copy").Disabled(func() bool {
				a.statusRev.Get()
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.status == nil || a.status.DeviceID == ""
			}).OnClick(func() {
				a.mu.Lock()
				id := ""
				if a.status != nil {
					id = a.status.DeviceID
				}
				a.mu.Unlock()
				if id == "" {
					return
				}
				a.copyText(id)
				a.update(func() { a.setToast(L.Copied(), false) })
			})
		})
		ui.DynamicOn(func() string {
			a.statusRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.status == nil || a.status.LegacyDeviceID == "" || a.status.LegacyDeviceID == a.status.DeviceID {
				return ""
			}
			return a.status.LegacyDeviceID
		}, func(legacy string) {
			if legacy == "" {
				return
			}
			r.row("legacy-id", tile(rowID), setting{title: L.IdentityLegacyID(), about: L.IdentityLegacyIDAbout()}, func() {
				ui.Text(groupDigits(legacy)).Style(s.FontFeatures("tnum")).Selectable()
				ui.Button(L.ActionCopy()).Key("legacy-id-copy").OnClick(func() {
					a.copyText(legacy)
					a.update(func() { a.setToast(L.Copied(), false) })
				})
			})
		})
		a.nameSetting(r)
		ui.DynamicOn(func() [2]string {
			a.statusRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.status == nil {
				return [2]string{}
			}
			return [2]string{a.status.Fingerprint, a.status.PQFingerprint}
		}, func(fps [2]string) {
			r.row("fingerprint", tile(navSecurity), setting{title: L.IdentityFingerprint(), about: groupHex(fps[0]), more: L.IdentityFingerprintHint()}, func() {
				ui.Button(L.ActionCopy()).Key("fp-copy").OnClick(func() {
					a.copyText(fps[0])
					a.update(func() { a.setToast(L.Copied(), false) })
				})
			})
			if fps[1] != "" {
				r.row("pq-fingerprint", tile(navSecurity), setting{title: L.IdentityPQFingerprint(), about: groupHex(fps[1]), more: L.IdentityPQFingerprintHint()}, func() {
					ui.Button(L.ActionCopy()).Key("pq-fp-copy").OnClick(func() {
						a.copyText(fps[1])
						a.update(func() { a.setToast(L.Copied(), false) })
					})
				})
			}
		})
		a.identityBackup(r)
	})
}

// privacySettings is the Security & privacy page's Privacy: Hide Kyokai
// from screen capture, No logs, how secrets are kept, and protected mode.
func (a *App) privacySettings() {
	a.ensureSigs()
	a.section("privacy", L.SettingsPrivacy(), nil, func(r *rows) {
		reqPQ := syncedSignal(func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.status != nil && a.status.RequirePQ
		}, a.statusRev)
		r.row("require-pq", tile(navSecurity), setting{title: L.RequirePQTitle(), about: L.RequirePQAbout(), more: L.RequirePQHint()}, func() {
			ui.Switch(reqPQ, "").Key("require-pq-sw").Label(L.RequirePQTitle()).Disabled(func() bool {
				a.uiRev.Get()
				return a.isBusy("access")
			}).OnChange(func() {
				on := reqPQ.Peek()
				a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings, RequirePQ: &on}, nil)
			})
		})
		hide := syncedSignal(func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return !a.prefs.ShowInCapture
		}, a.prefsRev)
		r.row("capture", tile(rowEyeOff), setting{title: L.SettingsHideFromCapture(), about: L.HideFromCaptureAbout(), more: L.SettingsHideFromCaptureHint()}, func() {
			ui.Switch(hide, "").Key("capture-sw").Label(L.SettingsHideFromCapture()).OnChange(func() {
				wantHide := hide.Peek()
				a.mu.Lock()
				p := a.prefs
				a.mu.Unlock()
				if wantHide {
					a.setShowInCapture(p, false)
					return
				}
				// Snap back until confirmed.
				hide.Set(true)
				// Shown, Kyokai's windows take the input of the people
				// controlling this device too: ask first (a dialog: off the
				// main thread).
				go func() {
					if a.confirm(L.SettingsHideFromCaptureConfirm(), L.SettingsHideFromCaptureOff()) {
						a.mu.Lock()
						p := a.prefs
						a.mu.Unlock()
						a.later(func() { a.setShowInCapture(p, true) })
					}
				}()
			})
		})
		ui.Dynamic(func() {
			a.prefsRev.Get()
			a.statusRev.Get()
			a.mu.Lock()
			p, st := a.prefs, a.status
			a.mu.Unlock()
			logsOffEngine := st != nil && st.LogsOff
			logs := setting{title: L.NoLogsTitle(), about: L.NoLogsAbout(), more: L.NoLogsHint()}
			if p.NoLogs && !logsOffEngine {
				logs.about, logs.col = L.NoLogsEngineBehind(), s.Palette.Warning
			}
			off := ui.NewSignal(p.NoLogs)
			r.row("no-logs", tile(rowLog), logs, func() {
				ui.Switch(off, "").Key("no-logs-sw").Label(L.NoLogsTitle()).OnChange(func() {
					wantOff := off.Peek()
					a.mu.Lock()
					p := a.prefs
					a.mu.Unlock()
					if !wantOff {
						a.setNoLogs(p, false)
						return
					}
					off.Set(false)
					// A dialog: off the main thread.
					go func() {
						if a.confirm(L.NoLogsConfirm(), L.NoLogsTurnOn()) {
							a.mu.Lock()
							p := a.prefs
							a.mu.Unlock()
							a.later(func() { a.setNoLogs(p, true) })
						}
					}()
				})
			})
			persistence := ""
			if st != nil {
				persistence = st.Persistence
			}
			secrets := setting{title: L.StorageSecrets(), about: secretsNote(persistence)}
			if persistence != "os-store" {
				secrets.col = s.Palette.Warning
			}
			var action func()
			if persistence == "denied" {
				action = func() {
					ui.Button(L.ActionUnlock()).Key("secrets-unlock").Disabled(func() bool {
						a.uiRev.Get()
						return a.isBusy("unlock")
					}).OnClick(func() {
						a.unlockSecrets()
					})
				}
			}
			r.row("secrets", tile(rowLock), secrets, action)
		})
		a.protectedSetting(r)
	})
}

// diagnostics is About & updates' Diagnostics: the version and ABI, when
// the engine started, the run mode, the data folder, and the logs (Open
// folder, Save logs…) or that there are none.
func (a *App) diagnostics() {
	a.ensureSigs()
	a.section("diagnostics", L.SettingsDiagnostics(), nil, func(r *rows) {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.uiRev.Get()
			a.mu.Lock()
			if a.status == nil {
				a.mu.Unlock()
				return
			}
			st := *a.status
			busy := a.busy["logs"]
			a.mu.Unlock()
			r.row("ver", tile(navAbout), setting{title: L.DiagVersion(), about: version.Version + " · ABI " + strconv.Itoa(st.ABI)}, nil)
			r.row("eng", tile(rowServer), setting{title: L.DiagEngine(), about: L.DiagEngineRunning(st.Started.Local().Format(time.DateTime))}, nil)
			r.row("mode", tile(navSecurity), setting{title: L.DiagRunMode(), about: []string{L.RunModeUser(), L.RunModeFollow(), L.RunModeBackground()}[a.currentMode()]}, nil)
			r.row("dir", tile(rowFolder), setting{title: L.StorageLocation(), about: st.StateDir}, func() {
				ui.Button(L.ActionOpenFolder()).Key("open-dir").OnClick(func() {
					_ = mygo.Shell.OpenPath(st.StateDir)
				})
			})
			if st.LogsOff {
				r.row("logs", tile(rowLog), setting{title: L.DiagLogs(), about: L.DiagLogsOff()}, nil)
				return
			}
			logs := filepath.Join(st.StateDir, "logs")
			r.row("logs", tile(rowLog), setting{title: L.DiagLogs(), about: logs}, func() {
				ui.Button(L.ActionOpenFolder()).Key("open-logs").OnClick(func() {
					_ = mygo.Shell.OpenPath(logs)
				})
				ui.Button(L.ActionSaveLogs()).Key("save-logs").Disabled(busy).OnClick(func() {
					go a.saveLogs(st.StateDir)
				})
			})
		})
	})
}

// saveLogs asks where to save, then writes there the engine's logs (the
// helper's and its agent's in the helper modes, which only administrators
// open) and, when the engine keeps them elsewhere, this GUI's own.
// Side effects: writes a file readable only by this user.
func (a *App) saveLogs(engineDir string) {
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent: a.window, Title: L.ActionSaveLogs(), DefaultPath: "kyokai-logs-" + time.Now().Format("20060102-150405") + ".txt",
		Filters: []mygo.FileFilter{{Name: L.LogsFileKind(), Extensions: []string{"txt"}}},
	})
	if err != nil || path == "" {
		return
	}
	a.update(func() { a.busy["logs"] = true })
	resp, err := a.requestWith(localapi.Request{Type: localapi.RequestLogsRead})
	var refused *localapi.RequestError
	var werr error
	if err == nil {
		text := resp.Document
		if filepath.Clean(engineDir) != filepath.Clean(a.stateDir) {
			text += engine.ReadLogs(a.stateDir)
		}
		werr = os.WriteFile(path, []byte(text), 0o600)
	}
	a.update(func() {
		delete(a.busy, "logs")
		switch {
		case errors.As(err, &refused):
			a.setToast(refused.Message, true)
		case err != nil:
			a.setToast(L.EngineDown(), true)
		case werr != nil:
			a.setToast(werr.Error(), true)
		default:
			a.setToast(L.LogsSaved(), false)
		}
	})
}

// aboutSection is About & updates' Kyokai: the version with the source
// code, and the license with the open source notices it ships (shown on
// request).
func (a *App) aboutSection() {
	a.ensureSigs()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.showLicenses
	}, a.uiRev)
	a.section("kyokai", "Kyokai", nil, func(r *rows) {
		r.row("version", tile(appMark), setting{title: "Kyokai (鏡界) " + version.Version, about: L.AboutTagline()}, func() {
			ui.Button(L.AboutSource()).Key("source").OnClick(func() {
				_ = mygo.Shell.OpenExternal(sourceURL)
			})
		})
		r.row("lic", tile(rowLog), setting{title: L.SettingsLicenses(), about: L.AboutLicense()}, func() {
			ui.Button(func() string {
				if open.Get() {
					return L.ActionHide()
				}
				return L.ActionShow()
			}).Key("lic-toggle").OnClick(func() {
				next := !open.Peek()
				a.mu.Lock()
				a.showLicenses = next
				a.mu.Unlock()
				open.Set(next)
			})
		})
		ui.Show(open, func() {
			r.block("lic-text", func() {
				ui.Text(noticesText()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted)).Selectable()
			})
		})
	})
}

// noticesText reads the shipped THIRD_PARTY_NOTICES.md (resources/licenses
// in a package; the repository root in development), once: Licenses shows
// it in every frame while open.
var noticesText = sync.OnceValue(func() string {
	var paths []string
	if res, err := mygo.App.Path(mygo.PathResources); err == nil {
		paths = append(paths, filepath.Join(res, "licenses", "THIRD_PARTY_NOTICES.md"))
	}
	paths = append(paths, "THIRD_PARTY_NOTICES.md")
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			return string(data)
		}
	}
	return sourceURL
})

// toastView is a passing message ("Kyokai is up to date.", an error in the
// danger colour) for 4 seconds: a card at the bottom of the window, in an
// overlay of its own made as it comes, so that it shows above Settings and
// every other sheet open then. Regression: it sat at the bottom of the panes,
// under the Settings sheet that had asked for it.
func (a *App) toastView() {
	a.ensureSigs()
	type message struct {
		text  string
		isErr bool
		at    time.Time
	}
	c := ui.Current()
	padding := a.mobileScrollPadding(0, 0)
	forms.ToastManager(func() message {
		a.toastRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return message{a.toast, a.toastErr, a.toastAt}
	}, func(m message) time.Duration {
		if m.text == "" {
			return 0
		}
		return 4*time.Second - a.nowTime().Sub(m.at)
	}, func(m message) {
		a.mu.Lock()
		if a.toastAt == m.at && a.toast == m.text && a.toastErr == m.isErr {
			a.toast = ""
		}
		a.mu.Unlock()
		bumpSignal(a.toastRev)
	}, func(m message) {
		bg, fg := s.Palette.Surface, s.Palette.Text
		if m.isErr {
			bg, fg = s.Palette.Danger, s.Hex("#ffffff")
		}
		bottomFn := func() float32 {
			if a.mobile == nil {
				return toastBottom
			}
			a.mobile.rev.Get()
			sa := c.SafeArea().Get().Bottom
			if a.mobile.activeSession != "" {
				return sa + 16
			}
			return sa + padding().Bottom
		}
		ui.Row().Key("toast").Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(bottomFn), s.Justify(s.Center)).PassThrough(true).Children(func() {
			ui.Row().Key("toast-card").Style(s.MaxWidth(toastMaxW), s.Padding(10, 16), s.Radius(paneRadius), s.Background(bg), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
				s.Shadow(s.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: 0, Color: paneShadow})).Children(func() {
				ui.Text(m.text).Style(s.TextColor(fg))
			})
		})
	})
}

// ApplyTheme sets the appearance: "system", "light" or "dark".
func ApplyTheme(theme string) {
	switch theme {
	case "light":
		mygo.Theme.SetSource(mygo.ThemeLight)
	case "dark":
		mygo.Theme.SetSource(mygo.ThemeDark)
	default:
		mygo.Theme.SetSource(mygo.ThemeSystem)
	}
}

// nameForm is the friendly-name field while it is edited.
type nameForm struct {
	text    string
	editing bool
}

// nameSetting is Device identity's friendly-name rows: the name other
// devices see beside this Device ID once their login succeeded, and Show
// in my networks, which shows it to the devices of the networks before
// any login.
func (a *App) nameSetting(r *rows) {
	a.ensureSigs()
	textSig := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.name.editing {
			return a.name.text
		}
		if a.status != nil {
			return a.status.Name
		}
		return ""
	}, a.uiRev, a.statusRev)
	editingSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.name.editing
	}, a.uiRev)
	busy := func() bool {
		a.uiRev.Get()
		return a.isBusy("name")
	}
	placeholder := func() string {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status != nil && a.status.Name == "" {
			return a.status.About.Name
		}
		return ""
	}
	r.row("name", tile(rowTag), setting{title: L.SettingsName(), about: L.SettingsNameAbout(), more: L.SettingsNameHint()}, func() {
		ui.TextInput(textSig).Placeholder(placeholder).Key("name-in").Style(s.Width(200)).Disabled(busy).OnChange(func() {
			a.mu.Lock()
			a.name = nameForm{text: textSig.Peek(), editing: true}
			a.mu.Unlock()
			editingSig.Set(true)
		})
		ui.Button(L.ActionSave()).Key("name-save").Disabled(func() bool { return busy() || !editingSig.Get() }).OnClick(func() {
			a.saveName(textSig.Peek())
		})
	})
	publish := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.PublishName
	}, a.statusRev)
	r.row("name-publish", tile(navNetwork), setting{title: L.SettingsNamePublish(), about: L.SettingsNamePublishAbout(), more: L.SettingsNamePublishHint()}, func() {
		ui.Switch(publish, "").Key("name-publish-sw").Label(L.SettingsNamePublish()).Disabled(busy).OnChange(func() {
			a.publishName(publish.Peek())
		})
	})
}

// publishName shows the friendly name in the networks before any login, or
// stops showing it.
// Side effects: asks the engine; the status push shows the choice.
func (a *App) publishName(on bool) {
	a.mu.Lock()
	a.busy["name"] = true
	a.mu.Unlock()
	a.bumpUI()
	go func() {
		_, err := a.requestWith(localapi.Request{Type: localapi.RequestNameSet, PublishName: &on})
		a.update(func() {
			delete(a.busy, "name")
			if err != nil {
				a.setToast(L.EngineDown(), true)
			}
		})
	}()
}

// saveName stores the friendly name ("" follows the computer's name).
// Side effects: asks the engine; the status push shows the new name.
func (a *App) saveName(name string) {
	a.mu.Lock()
	a.busy["name"] = true
	a.mu.Unlock()
	a.bumpUI()
	go func() {
		_, err := a.requestWith(localapi.Request{Type: localapi.RequestNameSet, Name: &name})
		a.update(func() {
			delete(a.busy, "name")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			default:
				a.name = nameForm{}
				a.setToast(L.NameSaved(), false)
			}
		})
	}()
}
