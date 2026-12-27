package gui

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// accessView is the Access page (doc/en-us/gui.md, "Settings"): what this
// Mac lets Kyokai do, how another device signs in and what a correct
// password grants, the ports of this computer's services, who watches its
// status, the trusted devices, and the sound it shares.
func (a *App) accessView() {
	settingsPage(L.NavAccess(), L.SettingsAboutAccess(), func() {
		a.withEngineReady(func() {
			a.privacySection()
			a.signInSection()
			a.grantsSection()
			a.portsSection()
			a.nanokvmSection()
			a.watchersSection()
			a.trustedSection()
			a.section("sound", L.SectionSound(), nil, func(r *rows) { a.soundRow(r) })
		})
	})
}

// privacySection is Access's Privacy permissions (macOS): each permission
// Kyokai needs, Allowed or with Allow.
func (a *App) privacySection() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		var p *localapi.Permissions
		if a.status != nil {
			p = a.status.Permissions
		}
		helperMode := a.status != nil && a.status.RunMode == "helper"
		a.mu.Unlock()
		if p == nil {
			return
		}
		a.section("perms", L.PermissionsTitle(), nil, func(r *rows) { a.privacyList(r, "perm", p, helperMode) })
	})
}

// privacyList adds the privacy permissions Kyokai needs (macOS) to a list
// of rows, keyed after key — Access's and Home's show at once while the
// Settings sheet covers Home: each with its tile, a sentence and its
// control (permissionControl), How it works on the first; in the helper
// modes, first what to do there.
func (a *App) privacyList(r *rows, key string, p *localapi.Permissions, helperMode bool) {
	if helperMode {
		r.block(key+"-helper", func() {
			ui.Text(L.PermissionsHelperHint()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning))
		})
	}
	for i, pr := range privacyRows(p) {
		s := setting{title: pr.title, about: pr.hint}
		if i == 0 {
			s.more = L.PermissionsHint()
		}
		k := key + "-" + pr.name
		r.row(k, tile(pr.icon), s, func() { a.permissionControl(k, pr.name, pr.granted) })
	}
}

// privacyRow is a privacy permission Kyokai needs (macOS).
type privacyRow struct {
	name, title, hint string
	icon              *ui.SVG
	granted           bool
}

// privacyRows are the privacy permissions Kyokai needs, as p reports them.
func privacyRows(p *localapi.Permissions) []privacyRow {
	return []privacyRow{
		{"screen", L.PermissionScreen(), L.PermissionScreenHint(), rowEye, p.Screen},
		{"accessibility", L.PermissionAccessibility(), L.PermissionAccessibilityHint(), rowMouse, p.Accessibility},
		{"keychain", L.PermissionKeychain(), L.PermissionKeychainHint(), rowLock, p.Keychain},
	}
}

// permissionControl is what a privacy permission's row (keyed key) offers:
// Allowed, or Allow (with Reopen Kyokai once asked in this run, since
// macOS counts a new grant only in an engine started after it; in the
// helper modes, Restart Kyokai Helper).
func (a *App) permissionControl(key, name string, granted bool) {
	a.mu.Lock()
	asked := maps.Clone(a.asked)
	helperMode := a.status != nil && a.status.RunMode == "helper"
	a.mu.Unlock()
	if granted {
		ui.Text(L.PermissionGranted()).Style(toneTextColor(style.Palette.Success))
		return
	}
	if helperMode && name != "keychain" {
		ui.Button(L.ActionRestartHelper()).Key(key + "-restart").OnClick(func() {
			a.restartAgent()
		})
	}
	if asked[name] && !helperMode {
		ui.Button(L.ActionReopen()).Key(key + "-reopen").OnClick(func() {
			a.reopen()
		})
	}
	ui.Button(L.ActionAllowPermission()).Key(key + "-ask").OnClick(func() {
		a.mu.Lock()
		a.markAsked(name)
		a.mu.Unlock()
		a.bumpUI()
		a.askPermission(name, true)
	})
}

// signInSection is Access's Sign-in: each way another device signs in,
// switched on its own — the temporary password, the permanent one (set,
// changed or removed in a form under its row), and the keys that can
// connect (shown under theirs, with Add a key and Generate a pair).
func (a *App) signInSection() {
	a.ensureSigs()
	a.mu.Lock()
	needLoad := !a.keys.loaded && !a.keys.busy
	a.mu.Unlock()
	if needLoad {
		a.loadKeys()
	}
	busy := func() bool { return a.isBusy("access") }
	tempSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status == nil {
			return true
		}
		t, _ := passwordsAccepted(a.status.PasswordMode)
		return t
	}, a.statusRev, a.uiRev)
	permSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status == nil {
			return true
		}
		_, p := passwordsAccepted(a.status.PasswordMode)
		return p
	}, a.statusRev, a.uiRev)
	setMode := func() {
		a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings, PasswordMode: passwordMode(tempSig.Peek(), permSig.Peek())}, nil)
	}
	permOpen := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.access.permanentOpen
	}
	keysOpen := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.access.keysOpen
	}
	hasPerm := func() bool {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.PermanentPassword
	}
	a.section("sign-in", L.SignInTitle(), nil, func(r *rows) {
		ui.Dynamic(func() {
			a.uiRev.Get()
			a.mu.Lock()
			shown := a.keys.shown
			a.mu.Unlock()
			if shown != nil && shown.pair {
				r.block("pair-shown", func() { a.shownKey(*shown) })
			}
		})
		r.row("sign-temp", tile(rowRefresh), setting{title: L.SignInTemporary(), about: L.SignInTemporaryAbout()}, func() {
			ui.Switch(tempSig, "").Key("sign-temp-sw").Label(L.SignInTemporary()).Disabled(busy).OnChange(setMode)
		})
		permState := func() int {
			hp, on := hasPerm(), permSig.Get()
			switch {
			case !hp && on:
				return 1
			case !hp:
				return 2
			default:
				return 0
			}
		}
		ui.DynamicOn(permState, func(st int) {
			perm := setting{title: L.PermanentTitle(), about: L.PermanentSetAbout()}
			switch st {
			case 1:
				perm.about, perm.col = L.SignInPermanentMissing(), style.Palette.Warning
			case 2:
				perm.about = L.PermanentNotSet()
			}
			r.row("sign-perm", tile(rowLock), perm, func() {
				label := L.PermanentChange()
				if st != 0 {
					label = L.PermanentSetButton()
				}
				ui.Button(label).Key("perm-open").Disabled(func() bool { return busy() || permOpen() }).OnClick(func() {
					a.mu.Lock()
					a.access.permanentOpen = true
					a.mu.Unlock()
					a.bumpUI()
				})
				ui.Switch(permSig, "").Key("sign-perm-sw").Label(L.PermanentTitle()).Disabled(busy).OnChange(setMode)
			})
		})
		ui.Show(permOpen, func() {
			r.block("perm-form", func() { a.permanentForm() })
		})
		ui.DynamicOn(func() int {
			a.uiRev.Get()
			a.mu.Lock()
			n := len(a.keys.authorized)
			a.mu.Unlock()
			return n
		}, func(count int) {
			keys := setting{title: L.SignInKeys(), about: L.SignInKeysAbout(count)}
			if count == 0 {
				keys.about = L.SignInKeysNone()
			}
			r.row("sign-keys", tile(navPermissions), keys, func() {
				ui.Button(func() string {
					if keysOpen() {
						return L.ActionHide()
					}
					return L.ActionManage()
				}).Key("sign-keys-open").OnClick(func() {
					a.mu.Lock()
					a.access.keysOpen = !a.access.keysOpen
					a.mu.Unlock()
					a.bumpUI()
				})
			})
		})
		ui.Show(keysOpen, func() {
			a.authorizedKeys(r)
		})
		ui.Show(func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			keysOn := slices.ContainsFunc(a.keys.authorized, func(key localapi.AuthorizedKey) bool { return !key.Off })
			a.mu.Unlock()
			return !tempSig.Get() && !permSig.Get() && !keysOn
		}, func() {
			r.block("sign-none", func() {
				ui.Text(L.SignInNone()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning))
			})
		})
	})
}

// permanentForm sets, changes or removes the permanent password (a block
// under its row); the field is write-only and cleared once saved.
func (a *App) permanentForm() {
	pwSig := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.access.permanent
	}, a.uiRev)
	busy := func() bool { return a.isBusy("access") }
	hasPerm := func() bool {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.PermanentPassword
	}
	ui.Row().Key("perm-form-row").Style(style.Gap(gap), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
		ui.TextInput(pwSig).Password(true).Placeholder(L.PermanentTitle()).Key("perm-in").Label(L.PermanentTitle()).
			Style(style.Grow(1)).Disabled(busy).OnChange(func() {
			v := pwSig.Peek()
			a.mu.Lock()
			a.access.permanent = v
			a.mu.Unlock()
		})
		ui.PrimaryButton(L.ActionSave()).Key("perm-set").Disabled(func() bool {
			return busy() || pwSig.Get() == ""
		}).OnClick(func() {
			p := pwSig.Peek()
			a.setPermanent(&p)
		})
		ui.Show(hasPerm, func() {
			ui.Button(L.ActionRemove()).Key("perm-remove").Disabled(busy).OnClick(func() {
				a.setPermanent(nil)
			})
		})
		ui.Button(L.ActionCancel()).Key("perm-cancel").Disabled(busy).OnClick(func() {
			a.mu.Lock()
			a.access.permanentOpen, a.access.permanent = false, ""
			a.mu.Unlock()
			a.bumpUI()
		})
	})
}

// authorizedKeys are the keys that can connect, under Sign-in's Keys: each
// switched on or off as a way to sign in, with Copy public key and Remove,
// then Add a key and Generate a pair (or their form).
func (a *App) authorizedKeys(r *rows) {
	ui.Dynamic(func() {
		a.uiRev.Get()
		a.mu.Lock()
		auth := slices.Clone(a.keys.authorized)
		kbusy := a.keys.busy
		a.mu.Unlock()
		for _, key := range auth {
			id := key.ID
			onSig := ui.NewSignal(!key.Off)
			fp, kind := keyFingerprint(key.Public)
			r.row("auth-"+id, nil, setting{title: key.Name, about: kind + " · " + fp}, func() {
				a.keyActions("auth-"+id, key.Name, key.Public, kbusy, func() {
					a.keysCommand(localapi.Request{Type: localapi.RequestAuthorizedRemove, Authorized: &localapi.AuthorizedKey{ID: id}}, "")
				})
				ui.Switch(onSig, "").Key("auth-" + id + "-on").Label(key.Name).Disabled(kbusy).OnChange(func() {
					a.keysCommand(localapi.Request{Type: localapi.RequestAuthorizedSet, Authorized: &localapi.AuthorizedKey{ID: id, Off: !onSig.Peek()}}, "")
				})
			})
		}
	})
	formKind := func() string {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.keys.form.kind == "authorize" || a.keys.form.kind == "pair" {
			return a.keys.form.kind
		}
		return ""
	}
	ui.DynamicOn(formKind, func(kind string) {
		if kind != "" {
			r.block("auth-form", func() { a.keyForm() })
			return
		}
		kbusy := func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.keys.busy
		}
		r.block("auth-add", func() {
			ui.Row().Style(style.Gap(gap)).Children(func() {
				ui.Button(L.KeysAuthorize()).Key("auth-add-btn").Disabled(kbusy).OnClick(func() {
					a.openKeyForm("authorize")
				})
				ui.Button(L.KeysPair()).Key("auth-pair").Disabled(kbusy).OnClick(func() {
					a.openKeyForm("pair")
				})
			})
		})
	})
}

// grantsSection is Access's When the password is right: whether a correct
// password (or key) admits without asking, and then what it grants, as
// tiles that toggle; anything else waits for the user.
func (a *App) grantsSection() {
	a.ensureSigs()
	busy := func() bool { return a.isBusy("access") }
	withoutSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.WithoutAsking
	}, a.statusRev, a.uiRev)
	a.section("without", L.SectionPasswordRight(), nil, func(r *rows) {
		r.row("without-asking", tile(navSecurity), setting{title: L.WithoutAskingTitle(), about: L.WithoutAskingAbout(), more: L.WithoutAskingHint()}, func() {
			ui.Switch(withoutSig, "").Key("without-asking-sw").Label(L.WithoutAskingTitle()).Disabled(busy).OnChange(func() {
				on := withoutSig.Peek()
				request := localapi.Request{Type: localapi.RequestAccessSettings, WithoutAsking: &on}
				if on {
					withoutSig.Set(false)
					a.confirmGrants(request)
					return
				}
				a.accessCommand(request, nil)
			})
		})
	})
	a.sectionHead("grants", L.PasswordGrantsTitle(), nil)
	ui.Show(withoutSig.Get, func() {
		ui.Text(L.PasswordGrantsNote()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		grid := ui.Box().Key("grants").Style(style.Gap(10), style.Width(style.Fill))
		size := grid.Size()
		grid.Style(style.Columns(func() style.TrackList {
			return style.Repeat(max(1, min(4, int(size.Get().Width/(askTileMinW+10)))), style.Fr(1))
		})).Children(func() {
			for _, p := range allPermissions {
				onSig := syncedSignal(func() bool {
					a.mu.Lock()
					defer a.mu.Unlock()
					return a.status != nil && slices.Contains(a.status.PasswordGrants, p)
				}, a.statusRev, a.uiRev)
				toggleTile("pwgrant-"+p, permissionIcon(p), permissionShort(p), onSig, busy, func(on bool) {
					a.mu.Lock()
					var cur []string
					if a.status != nil {
						cur = a.status.PasswordGrants
					}
					a.mu.Unlock()
					// Never nil: an empty list (no grants) must not read as missing.
					next := slices.DeleteFunc(append([]string{}, cur...), func(x string) bool { return x == p })
					if on {
						next = append(next, p)
						onSig.Set(false)
						a.confirmGrants(localapi.Request{Type: localapi.RequestPasswordGrants, Grants: &next})
						return
					}
					a.accessCommand(localapi.Request{Type: localapi.RequestPasswordGrants, Grants: &next}, nil)
				})
			}
		})
	}, func() {
		ui.Text(L.GrantsDisabledHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	})
}

// grantReview identifies the device and access policy shown in a confirmation.
type grantReview struct {
	id, mode           string
	enabled, permanent bool
	grants             []string
}

// reviewGrants snapshots permissions without copying credentials or an entire status.
func reviewGrants(st *localapi.Status) grantReview {
	return grantReview{id: st.DeviceID, mode: st.PasswordMode, enabled: st.WithoutAsking, permanent: st.PermanentPassword, grants: slices.Clone(st.PasswordGrants)}
}

// matches rejects approvals made on another device or against stale settings.
func (r grantReview) matches(st *localapi.Status) bool {
	return st != nil && !st.Protected && r.id == st.DeviceID && r.mode == st.PasswordMode && r.enabled == st.WithoutAsking && r.permanent == st.PermanentPassword && slices.Equal(r.grants, st.PasswordGrants)
}

// confirmGrants names the resulting unattended permissions before expanding access.
// Discard the answer if the engine, device or policy changed during the dialog.
func (a *App) confirmGrants(req localapi.Request) {
	a.mu.Lock()
	if !a.connected || a.status == nil || a.busy["access"] || a.protected() {
		a.mu.Unlock()
		return
	}
	gen, review := a.engineGen, reviewGrants(a.status)
	a.busy["access"] = true
	a.mu.Unlock()
	a.bumpUI()
	next := review.grants
	if req.Grants != nil {
		next = *req.Grants
	}
	var labels []string
	for _, grant := range next {
		labels = append(labels, permissionLabel(grant))
	}
	summary := strings.Join(labels, "\n")
	if summary == "" {
		summary = L.UnattendedNone()
	}
	message := L.EnableUnattended() + "\n\n" + L.UnattendedAccessScope("\n\n"+summary)
	go func() {
		confirmed := a.confirm(message, L.ActionAllow())
		a.later(func() {
			a.mu.Lock()
			delete(a.busy, "access")
			apply := confirmed && a.connected && !a.quitting && a.engineGen == gen && review.matches(a.status)
			a.mu.Unlock()
			if apply {
				a.accessCommand(req, nil)
			} else {
				a.bumpUI()
			}
		})
	}()
}

// permissionIcon is a permission's icon on its tile.
func permissionIcon(p string) *ui.SVG {
	switch p {
	case localapi.PermViewScreen:
		return rowEye
	case localapi.PermControlInput:
		return rowMouse
	case localapi.PermClipboard:
		return barClipboard
	case localapi.PermFiles:
		return rowFolder
	case localapi.PermHearSound:
		return barSound
	case localapi.PermSeeStatus:
		return rowPulse
	case localapi.PermUseSSH:
		return kindSSH
	case localapi.PermUseRDP:
		return kindRDP
	case localapi.PermUseVNC:
		return kindVNC
	case localapi.PermUseNanokvm:
		return kindNanokvm
	}
	return navPermissions
}

// permissionShort is a permission's short name, as its tile shows it.
func permissionShort(p string) string {
	switch p {
	case localapi.PermControlInput:
		return L.PermShortInput()
	case localapi.PermClipboard:
		return L.PermShortClipboard()
	case localapi.PermSeeStatus:
		return L.PermShortStatus()
	case localapi.PermUseSSH:
		return L.ServiceSSH()
	case localapi.PermUseRDP:
		return L.ServiceRDP()
	case localapi.PermUseVNC:
		return L.ServiceVNC()
	case localapi.PermUseNanokvm:
		return L.ServiceNanokvm()
	}
	return permissionLabel(p)
}

// portsSection is Access's ports of this computer's SSH, Remote Desktop and
// VNC (edited, then saved): another device only names the service, and its
// tunnel reaches the port set here.
func (a *App) portsSection() {
	a.ensureSigs()
	busy := func() bool { return a.isBusy("access") }
	var sigs [3]*ui.Signal[string]
	for i := range 3 {
		idx := i
		sigs[idx] = syncedSignal(func() string {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.access.ports != nil {
				return a.access.ports[idx]
			}
			if a.status == nil {
				return ""
			}
			return portFields(a.status.ServicePorts)[idx]
		}, a.statusRev, a.uiRev)
	}
	edited := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.access.ports != nil
	}
	validPorts := func() bool {
		_, ok := parsePorts([3]string{sigs[0].Get(), sigs[1].Get(), sigs[2].Get()})
		return ok
	}
	a.section("ports", L.ServicePortsTitle(), nil, func(r *rows) {
		for i, s := range servicePortNames {
			icon := map[string]*ui.SVG{serviceSSH: kindSSH, serviceRDP: kindRDP, serviceVNC: kindVNC}[s]
			st := setting{title: serviceName(s), about: L.ServicePortStandard(strconv.Itoa(standardPorts[i]))}
			if i == 0 {
				st.more = L.ServicePortsHint()
			}
			r.row("svc-port-"+s, tile(icon), st, func() {
				ui.TextInput(sigs[i]).Placeholder(strconv.Itoa(standardPorts[i])).Key("svc-port-in-" + s).Label(serviceName(s)).
					Style(style.Width(110)).Disabled(busy).OnChange(func() {
					cur := [3]string{sigs[0].Peek(), sigs[1].Peek(), sigs[2].Peek()}
					a.mu.Lock()
					a.access.ports = &cur
					a.mu.Unlock()
					a.bumpUI()
				})
			})
		}
		ui.Show(edited, func() {
			r.block("svc-ports-save", func() {
				ui.Row().Style(style.Gap(gap), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
					ui.Show(func() bool { return !validPorts() }, func() {
						ui.Text(L.ServicePortsInvalid()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Danger))
					})
					ui.Box().Style(style.Grow(1))
					ui.Button(L.ActionCancel()).Key("svc-ports-cancel").Disabled(busy).OnClick(func() {
						a.mu.Lock()
						a.access.ports = nil
						a.mu.Unlock()
						a.bumpUI()
					})
					ui.PrimaryButton(L.ActionSave()).Key("svc-ports-save-btn").Disabled(func() bool {
						return busy() || !validPorts()
					}).OnClick(func() {
						ports, ok := parsePorts([3]string{sigs[0].Peek(), sigs[1].Peek(), sigs[2].Peek()})
						if !ok {
							return
						}
						a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings, ServicePorts: &ports}, func() {
							a.access.ports = nil
							a.setToast(L.ServicePortsSaved(), false)
						})
					})
				})
			})
		})
	})
}

// watchersSection is Access's devices watching this computer's status,
// with when they started.
func (a *App) watchersSection() {
	a.ensureSigs()
	a.section("watchers", L.WatchersTitle(), nil, func(r *rows) {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.mu.Lock()
			var watchers []localapi.Watcher
			if a.status != nil {
				watchers = a.status.Watchers
			}
			prefs := a.prefs
			a.mu.Unlock()
			if len(watchers) == 0 {
				r.block("watchers-none", func() {
					ui.Text(L.WatchersNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				})
				return
			}
			for i, w := range watchers {
				about := prefs.named(w.DeviceID, w.About)
				s := setting{title: deviceTitle(about, w.DeviceID), about: L.WatchersSince(time.Unix(w.Since, 0).Local().Format("15:04"))}
				if i == 0 {
					s.more = L.WatchersHint()
				}
				r.row("watcher-"+w.DeviceID, avatarLead(about), s, nil)
			}
		})
	})
}

// soundRow is Access's choice of the sound this device shares with the
// devices that control it: what it plays, or one input device.
func (a *App) soundRow(r *rows) {
	a.ensureSigs()
	a.loadSoundDevices()
	list := func() (ids, labels []string, picked string) {
		a.mu.Lock()
		devices, cur := a.soundDevices, a.prefs.SoundSource
		a.mu.Unlock()
		ids, labels = []string{""}, []string{L.SettingsSoundSystem()}
		for _, d := range devices {
			name := d.Name
			if name == "" {
				name = L.SettingsSoundUnnamed()
			}
			ids, labels = append(ids, d.ID), append(labels, name)
		}
		// A device chosen before that is gone now still shows as chosen.
		if !slices.Contains(ids, cur) {
			ids, labels = append(ids, cur), append(labels, L.SettingsSoundMissing())
		}
		picked = labels[slices.Index(ids, cur)]
		return ids, labels, picked
	}
	pickedSig := syncedSignal(func() string {
		_, _, p := list()
		return p
	}, a.prefsRev, a.uiRev)
	r.row("sound-source", tile(barSound), setting{title: L.SettingsSoundSource(), about: L.SoundSourceAbout(), more: L.SettingsSoundSourceHint()}, func() {
		ui.Select(pickedSig, func() []string {
			a.prefsRev.Get()
			a.uiRev.Get()
			_, labels, _ := list()
			return labels
		}).Key("sound-source-sel").Style(style.Width(240)).OnChange(func() {
			ids, labels, _ := list()
			if i := slices.Index(labels, pickedSig.Peek()); i >= 0 {
				a.mu.Lock()
				p := a.prefs
				a.mu.Unlock()
				a.setSoundSource(p, ids[i])
			}
		})
	})
}

// trustedSection is Access's devices this one allowed, with their last
// connection and Remove.
func (a *App) trustedSection() {
	a.ensureSigs()
	a.mu.Lock()
	needLoad := !a.access.loaded && !a.busy["access"]
	a.mu.Unlock()
	if needLoad {
		a.loadTrusted()
	}
	a.section("trusted", L.TrustedTitle(), nil, func(r *rows) {
		ui.Dynamic(func() {
			a.uiRev.Get()
			a.prefsRev.Get()
			a.mu.Lock()
			f, busy, prefs := a.access, a.busy["access"], a.prefs
			a.mu.Unlock()
			if !f.loaded && !busy {
				a.loadTrusted()
			}
			if f.loaded && len(f.trusted) == 0 {
				r.block("trusted-none", func() {
					ui.Text(L.TrustedHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				})
				return
			}
			for _, d := range f.trusted {
				about := prefs.named(d.DeviceID, d.About)
				last := L.TrustedLast(time.Unix(d.Last, 0).Local().Format(time.DateTime))
				r.row("trust-"+d.Key, avatarLead(about), setting{title: deviceTitle(about, d.DeviceID), about: last}, func() {
					ui.Button(L.ActionRemove()).Key("trust-rm-" + d.Key).Disabled(busy).OnClick(func() {
						a.untrust(d.Key)
					})
				})
			}
		})
	})
}
