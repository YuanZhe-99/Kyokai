package gui

import (
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// connectForm is Home's Connect to a device.
type connectForm struct {
	// target is a Device ID or an address, as typed.
	target string
	// as is what Open as opens: "" the desktop, a service, or actionAI (the
	// desktop asking to run AI tasks there and approve their actions).
	as string
	// identifying: the device at an address is being asked for its ID.
	identifying bool
}

// renameForm is the name being given to a recent device (Home), while
// device is set.
type renameForm struct {
	device string
	name   string
}

// accessForm is the Access and Network pages' state: the permanent
// password's form (open, and what is typed in it), whether the keys that
// can connect are shown, the connections-by-address ranges and the service
// ports while edited (nil follows the engine), and the trusted devices last
// fetched (nil until fetched).
type accessForm struct {
	permanentOpen bool
	permanent     string
	keysOpen      bool
	ranges        *string
	announced     *string
	// ports are the service ports while edited (nil follows the engine).
	ports   *[3]string
	trusted []localapi.TrustedDevice
	loaded  bool
}

// parseTarget classifies Connect's single input box using MyGo-Network's
// nodeid.ParseTarget: a 4x4 hex NodeID (spaces, hyphens, mg: prefix, or bare
// 16-hex) or a legacy 9-digit Kyokai 1.5 ID returns (device, ""); partial
// numeric-only input returns ("", ""); IPs, .local / .ts.net / .et.net
// domains, host:port, and hostnames return ("", address).
func parseTarget(s string) (device, address string) {
	t, err := nodeid.ParseTarget(s)
	if err != nil {
		return "", ""
	}
	switch t.Kind {
	case nodeid.KindNodeID:
		return t.NodeID.Hex(), ""
	case nodeid.KindLegacyKyokaiID:
		return t.LegacyID, ""
	default:
		compact := strings.Join(strings.Fields(t.Address), "")
		if compact != "" && strings.Trim(compact, "0123456789") == "" {
			return "", ""
		}
		return "", t.Address
	}
}

// requestsView shows every controller waiting for this host's user, on
// every page, each a card in the accent (noticeCard): who it is — its
// name, then its Device ID and whether it connected before — with Deny
// and Allow across from it; what to beware of (no password, another key
// for a Device ID known here, macOS permissions missing) in one callout;
// what it asks for as tiles that toggle, as wide as the card
// (askColumns).
func (a *App) requestsView() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.prefsRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		var reqs []localapi.HostRequest
		var perms *localapi.Permissions
		if a.connected && a.status != nil {
			reqs = a.status.Requests
			if len(reqs) > 0 {
				perms = a.status.Permissions
			}
		}
		grants, prefs := a.grants, a.prefs
		gen := a.engineGen
		a.mu.Unlock()
		for _, r := range reqs {
			key := "req-" + itoa(r.ID)
			name, facts := whoIs(prefs.named(r.DeviceID, r.About), r.DeviceID)
			var warnings []string
			switch {
			case r.NewKey:
				warnings = append(warnings, L.RequestNewKey())
			case r.Known:
				facts = append(facts, L.RequestKnown())
			default:
				facts = append(facts, L.RequestFirstTime())
			}
			if !r.Password {
				warnings = append(warnings, L.RequestNoPassword())
			}
			if perms != nil && (slices.Contains(r.Want, localapi.PermViewScreen) && !perms.Screen ||
				slices.Contains(r.Want, localapi.PermControlInput) && !perms.Accessibility) {
				warnings = append(warnings, L.RequestPermissionsMissing())
			}
			chosen, ok := grants[r.ID]
			if !ok {
				chosen = slices.Clone(r.Want)
			}
			a.noticeCard(key, style.Palette.Accent, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
					deviceAvatar(r.About)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(L.RequestTitle(name)).Style(style.FontWeight(600))
						ui.Text(strings.Join(facts, " · ")).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					})
					ui.Button(L.ActionDeny()).Key(key + "-deny").OnClick(func() {
						a.decide(gen, r.ID, false, nil)
					})
					ui.PrimaryButton(L.ActionAllow()).Key(key + "-allow").OnClick(func() {
						a.mu.Lock()
						cur, ok := a.grants[r.ID]
						if !ok {
							cur = slices.Clone(r.Want)
						} else {
							cur = slices.Clone(cur)
						}
						a.mu.Unlock()
						a.decide(gen, r.ID, true, cur)
					})
				})
				if len(warnings) > 0 {
					// The warning's tint on the page's face, not on the accent's.
					ui.Column().Key(key+"-warn").Style(style.Width(style.Fill), style.Radius(tileRadius), style.Overflow(style.Clip), style.Background(style.Palette.Background)).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Padding(10, 12), style.Background(style.Palette.Warning.Alpha(0.12))).Children(func() {
							for i, w := range warnings {
								ui.Row().Key(key+"-warn-"+strconv.Itoa(i)).Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Start)).Children(func() {
									ui.Icon(rowAlert).Style(style.FontSize(statusIconSize), style.TextColor(style.Palette.Warning), style.NoShrink(true), style.Margin(1, 0, 0, 0))
									ui.Text(w).Style(style.FontSize(sizeSmall), style.Grow(1), style.MinWidth(0))
								})
							}
						})
					})
				}
				ui.Text(L.RequestAsks()).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted), style.Margin(2, 0, 0, 0))
				asks := ui.Box().Key(key+"-asks").Style(style.Width(style.Fill), style.Gap(tileGap))
				asksSize := asks.Size()
				asks.Style(style.Columns(func() style.TrackList {
					return style.Repeat(askColumns(asksSize.Get().Width, len(r.Want)), style.Fr(1))
				})).Children(func() {
					for _, p := range r.Want {
						onSig := ui.NewSignal(slices.Contains(chosen, p))
						toggleTile(key+"-"+p, permissionIcon(p), permissionShort(p), onSig, nil, func(on bool) {
							a.mu.Lock()
							if gen != a.engineGen {
								a.mu.Unlock()
								return
							}
							cur, ok := a.grants[r.ID]
							if !ok {
								cur = slices.Clone(r.Want)
							}
							next := slices.DeleteFunc(slices.Clone(cur), func(x string) bool { return x == p })
							if on {
								next = append(next, p)
							}
							a.grants[r.ID] = next
							a.mu.Unlock()
						})
					}
				})
			})
		}
	})
}

// askColumns are how many of a request's n permission tiles stand side by
// side in a row w wide (the last frame's; 0 before the first): all of
// them, as wide as the card, while each keeps askTileMinW; else the fewest
// rows that fit, as even as they go (five in rows of three and two, not
// four and one).
func askColumns(w float32, n int) int {
	fit := 4
	if w > 0 {
		fit = int((w + tileGap) / (askTileMinW + tileGap))
	}
	fit = max(1, min(n, fit))
	rows := (n + fit - 1) / fit
	return max(1, (n+rows-1)/max(rows, 1))
}

// whoIs is a device as a card above the panes names it: its name (its
// Device ID without one), and the facts under it, its Device ID first
// when the name took its place.
func whoIs(about localapi.About, id string) (name string, facts []string) {
	if about.Name == "" {
		return formatDeviceID(id), nil
	}
	return about.Name, []string{formatDeviceID(id)}
}

// hostBanner shows, on every page, each device connected to this one
// right now as a card in the warning colour (noticeCard): who it is, what
// it may do, and Disconnect, so the host's user always sees who is here
// and can end it.
func (a *App) hostBanner() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.prefsRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		var here []localapi.SessionInfo
		if a.connected && a.status != nil {
			for _, s := range a.status.Sessions {
				if s.Role == "host" && (s.State == "connected" || s.State == "reconnecting") {
					here = append(here, s)
				}
			}
		}
		prefs := a.prefs
		a.mu.Unlock()
		for _, s := range here {
			key := "here-" + itoa(s.ID)
			name, facts := whoIs(prefs.named(s.DeviceID, s.Peer), s.DeviceID)
			facts = append(facts, sessionState(s, a.outdatedHelper()))
			a.noticeCard(key, style.Palette.Warning, func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
					deviceAvatar(s.Peer)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(L.HostConnected(name)).Style(style.FontWeight(600))
						ui.Text(strings.Join(facts, " · ")).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					})
					ui.Button(L.ActionDisconnect()).Key(key + "-close").OnClick(func() {
						id := s.ID
						go func() { _, _ = a.requestWith(localapi.Request{Type: localapi.RequestClose, ID: id}) }()
					})
				})
			})
		}
	})
}

// decide answers a host confirmation.
func (a *App) decide(gen, id uint64, allow bool, granted []string) {
	a.mu.Lock()
	if gen != a.engineGen || !a.connected {
		a.mu.Unlock()
		return
	}
	client, _ := a.engineClientLocked()
	a.mu.Unlock()
	go func() {
		_, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestDecide,
			Decide: &localapi.Decision{ID: id, Allow: allow, Permissions: granted}})
		a.updateEngine(gen, func() {
			delete(a.grants, id)
			if err != nil {
				a.setToast(L.RequestGone(), true)
			}
		})
	}()
}

// identify asks the device at an address for its Device ID, then opens it
// there (open, called on the main thread).
// Side effects: a toast when no device answers.
func (a *App) identify(address string, open func(device, address string)) {
	a.mu.Lock()
	a.connect.identifying = true
	a.mu.Unlock()
	a.bumpUI()
	go func() {
		resp, err := a.requestWith(localapi.Request{Type: localapi.RequestIdentify, Address: address})
		a.update(func() {
			a.connect.identifying = false
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			case resp.DeviceID == "":
				a.setToast(identifyFailure(resp.Failure), true)
			}
		})
		// On the main thread and not under a.mu, which what opens takes
		// itself.
		if err == nil && resp.DeviceID != "" {
			a.later(func() { open(resp.DeviceID, address) })
		}
	}()
}

// identifyFailure words why no device answered at an address.
func identifyFailure(name string) string {
	switch name {
	case "unreachable":
		return L.IdentifyUnreachable()
	case "incompatible":
		return L.FailIncompatible()
	case "self":
		return L.IdentifySelf()
	}
	return L.IdentifyBroken()
}

// recentAbout is what a recent device said about itself, if anything.
func (a *App) recentAbout(device string) localapi.About {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return localapi.About{}
	}
	for _, r := range a.status.Recent {
		if r.DeviceID == device {
			return r.About
		}
	}
	return localapi.About{}
}

// desktopWant is what a desktop's connection asks the host for: the
// screen, the mouse and keyboard, the clipboard, files and sound (its AI
// asks on a link of its own, aiWant).
var desktopWant = []string{localapi.PermViewScreen, localapi.PermControlInput, localapi.PermClipboard, localapi.PermFiles, localapi.PermHearSound}

// deviceRow is one device on Home: what it said about itself and its
// connection from here, if any.
type deviceRow struct {
	id       string
	legacyID string
	// about carries the name this device's user gave it, if any.
	about localapi.About
	last  int64
	// saved says what is kept for the device (flags only); features what
	// it announced in its last session.
	saved    localapi.Saved
	features []string
	// routes are its addresses besides the virtual networks, netRoute how
	// Kyokai Network went, assistantRoute how EasyTier MyGo went, and prefer
	// the route chosen by hand (empty: Auto).
	routes         []localapi.Route
	netRoute       localapi.RouteStats
	assistantRoute localapi.RouteStats
	prefer         string
	// session is the newest connection to it in the engine's list, or nil.
	session *localapi.SessionInfo
}

// deviceRows are the devices this one connected to, newest first, with
// the ones being connected to for the first time, by the names p gives
// them.
func deviceRows(st *localapi.Status, p Prefs) []deviceRow {
	var rows []deviceRow
	index := map[string]int{}
	for _, r := range st.Recent {
		index[r.DeviceID] = len(rows)
		saved := r.Saved
		// An engine of 0.4.0 says only whether a password is saved.
		saved.Password = saved.Password || r.SavedPassword
		rows = append(rows, deviceRow{id: r.DeviceID, legacyID: r.LegacyID, about: p.named(r.DeviceID, r.About), last: r.Last, saved: saved, features: r.Features,
			routes: r.Routes, netRoute: r.NetworkRoute, assistantRoute: r.AssistantRoute, prefer: r.Prefer})
	}
	for _, s := range st.Sessions {
		if !desktopController(s) {
			continue
		}
		i, ok := index[s.DeviceID]
		if !ok {
			index[s.DeviceID] = len(rows)
			rows = append(rows, deviceRow{id: s.DeviceID, about: p.named(s.DeviceID, s.Peer)})
			i = len(rows) - 1
		}
		if cur := rows[i].session; cur == nil || s.ID > cur.ID {
			s := s
			rows[i].session = &s
		}
	}
	return rows
}

// forgetPassword forgets the password saved for a device.
func (a *App) forgetPassword(device string) {
	go func() {
		_, _ = a.requestWith(localapi.Request{Type: localapi.RequestForgetPassword, DeviceID: device})
		a.update(func() { a.setToast(L.PasswordForgotten(), false) })
	}()
}

// renameCard edits the name a recent device has on this device only: a
// card of Home's over its devices, the device's avatar and what the name
// is for, then the name (taking the keys: Enter saves it, Escape leaves
// it), Cancel and Save.
func (a *App) renameCard(device string) {
	a.mu.Lock()
	initial := a.rename.name
	var about localapi.About
	if a.status != nil {
		for _, r := range deviceRows(a.status, Prefs{}) {
			if r.id == device {
				about = r.about
			}
		}
	}
	a.mu.Unlock()
	nameSig := ui.NewSignal(initial)
	cancel := func() {
		a.mu.Lock()
		a.rename = renameForm{}
		a.mu.Unlock()
		a.bumpUI()
	}
	save := func() {
		n := nameSig.Peek()
		a.mu.Lock()
		a.rename = renameForm{}
		a.mu.Unlock()
		a.bumpUI()
		a.setAlias(device, strings.TrimSpace(n))
	}
	homeCard("rename-" + device).Style(style.Width(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
			deviceAvatar(about)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(L.RenameTitle(deviceTitle(about, device))).Style(style.FontWeight(600))
				ui.Text(L.RenameHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
		})
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			ui.TextInput(nameSig).Placeholder(about.Name).OnSubmit(save).Key("rename-in").Label(L.RenameTitle(deviceTitle(about, device))).
				Style(style.Grow(1), style.MinWidth(0)).AutoFocus().OnShortcut(0, ui.KeyEscape, cancel).OnChange(func() {
				v := nameSig.Peek()
				a.mu.Lock()
				a.rename.name = v
				a.mu.Unlock()
			})
			ui.Button(L.ActionCancel()).Key("rename-cancel").OnClick(cancel)
			ui.PrimaryButton(L.ActionSave()).Key("rename-save").OnClick(save)
		})
	})
}

// removeDevice takes a device off Home: its connection ends, its
// sessions leave the list, its pinned key, saved password and the name
// given here are forgotten.
// Notes: call on the main thread.
func (a *App) removeDevice(device string) {
	for _, v := range append(a.desktops(device), a.kvmViewerFor(device)) {
		if v == nil {
			continue
		}
		if w := v.home.Load(); w != nil {
			w.closeTab(v)
		} else {
			v.disconnect()
		}
	}
	a.setAlias(device, "")
	a.forgetUses(device)
	go func() {
		_, err := a.requestWith(localapi.Request{Type: localapi.RequestDeviceRemove, DeviceID: device})
		if err != nil {
			a.update(func() { a.setToast(L.EngineDown(), true) })
		}
	}()
}

// sessionState words a session's state, permissions or failure; behind is
// the attached helper's gap to this app, if any (outdatedHelper).
func sessionState(s localapi.SessionInfo, behind helperGap) string {
	switch s.State {
	case "connecting":
		return L.SessionConnecting()
	case "confirming":
		if s.Role == "host" {
			return L.SessionConfirmingHere()
		}
		return L.SessionConfirmingThere()
	case "reconnecting":
		return L.SessionReconnecting()
	case "connected":
		names := make([]string, len(s.Granted))
		for i, p := range s.Granted {
			names[i] = permissionLabel(p)
		}
		return L.SessionConnected(strings.Join(names, " · "))
	case "closed":
		return L.SessionClosed()
	}
	return failureText(s, behind)
}

// failureText words why a session failed. A version mismatch names the side
// that differs: this device's helper when it is behind this app, else the
// other device's version when it is known.
func failureText(s localapi.SessionInfo, behind helperGap) string {
	raw := s.Failure
	var name string
	var refused struct {
		Refused string `json:"refused"`
	}
	if json.Unmarshal(raw, &refused) == nil && refused.Refused != "" {
		name = "refused-" + refused.Refused
	} else {
		_ = json.Unmarshal(raw, &name)
	}
	switch name {
	case "refused-password":
		return L.FailPassword()
	case "refused-denied":
		return L.FailDenied()
	case "refused-timeout":
		return L.FailTimeout()
	case "refused-busy":
		return L.FailBusy()
	case "refused-rate-limited":
		return L.FailRateLimited()
	case "refused-absent":
		return L.FailAbsent()
	case "unreachable":
		return L.FailUnreachable()
	case "wrong-device":
		return L.FailWrongDevice()
	case "key-changed":
		return L.FailKeyChanged()
	case "pq-required":
		return L.FailPQRequired()
	case "incompatible":
		switch {
		case behind.helper != "":
			return L.FailHelperOutdated(behind.helper, behind.app)
		case s.PeerVersion != "":
			return L.FailIncompatibleVersion(s.PeerVersion, version.Version)
		}
		return L.FailIncompatible()
	}
	return L.FailBroken()
}

// permissionLabel words a permission name.
func permissionLabel(p string) string {
	switch p {
	case localapi.PermViewScreen:
		return L.PermViewScreen()
	case localapi.PermControlInput:
		return L.PermControlInput()
	case localapi.PermClipboard:
		return L.PermClipboard()
	case localapi.PermFiles:
		return L.PermFiles()
	case localapi.PermHearSound:
		return L.PermHearSound()
	case localapi.PermSeeStatus:
		return L.PermSeeStatus()
	case localapi.PermUseSSH:
		return L.PermUseSSH()
	case localapi.PermUseRDP:
		return L.PermUseRDP()
	case localapi.PermUseVNC:
		return L.PermUseVNC()
	case localapi.PermUseNanokvm:
		return L.PermUseNanokvm()
	}
	return p
}

// passwordsAccepted are the two passwords' check boxes for an accepted
// passwords mode (an engine that says nothing accepts both).
func passwordsAccepted(mode string) (temporary, permanent bool) {
	switch mode {
	case "temporary":
		return true, false
	case "permanent":
		return false, true
	case "none":
		return false, false
	}
	return true, true
}

// passwordMode is the accepted passwords mode for the two check boxes.
func passwordMode(temporary, permanent bool) string {
	switch {
	case temporary && permanent:
		return "both"
	case temporary:
		return "temporary"
	case permanent:
		return "permanent"
	}
	return "none"
}

// protected reports whether protected mode is on (caller holds a.mu).
func (a *App) protected() bool {
	// The last status counts while the engine is away.
	return a.status != nil && a.status.Protected
}

// protectedSetting is Privacy's protected mode: on only with a permanent
// password, after a confirmation.
func (a *App) protectedSetting(r *rows) {
	a.ensureSigs()
	hasPerm := func() bool {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.PermanentPassword
	}
	onSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.protected()
	}, a.statusRev, a.uiRev)
	ui.DynamicOn(hasPerm, func(hasPermanent bool) {
		s := setting{title: L.ProtectedTitle(), about: L.ProtectedAbout(), more: L.ProtectedHint()}
		if !hasPermanent {
			s.about = L.ProtectedNeedsPermanent()
		}
		r.row("protected", tile(navSecurity), s, func() {
			ui.Switch(onSig, "").Key("protected-sw").Label(L.ProtectedTitle()).Disabled(func() bool {
				return a.isBusy("access") || !hasPermanent
			}).OnChange(func() {
				if !onSig.Peek() {
					return
				}
				// A dialog: off the main thread.
				go func() {
					if a.confirm(L.ProtectedConfirm(), L.ProtectedTurnOn()) {
						a.accessCommand(localapi.Request{Type: localapi.RequestProtect, Protect: &localapi.ProtectRequest{On: true}}, nil)
					} else {
						a.update(func() {})
					}
				}()
			})
		})
	})
}

// protectedCard tops protected mode's session (noticeCard): what it is,
// and across from it the permanent password to turn it off (Enter too).
func (a *App) protectedCard() {
	a.ensureSigs()
	pwSig := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.unlock
	}, a.uiRev)
	busy := func() bool { return a.isBusy("access") }
	submit := func() {
		pw := pwSig.Peek()
		if pw == "" || a.isBusy("access") {
			return
		}
		a.mu.Lock()
		a.unlock = ""
		a.busy["access"] = true
		a.mu.Unlock()
		pwSig.Set("")
		a.bumpUI()
		go func() {
			_, err := a.requestWith(localapi.Request{Type: localapi.RequestProtect, Protect: &localapi.ProtectRequest{Password: pw}})
			a.update(func() {
				delete(a.busy, "access")
				if err != nil {
					a.setToast(L.ProtectedWrongPassword(), true)
				}
			})
		}()
	}
	a.noticeCard("protected-card", style.Color{}, func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
			noticeIcon(aiShield, style.Palette.Accent)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(L.ProtectedTitle()).Style(style.FontWeight(600))
				ui.Text(L.ProtectedOnHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
			ui.TextInput(pwSig).Password(true).Placeholder(L.PermanentTitle()).OnSubmit(submit).Key("unlock-in").Label(L.PermanentTitle()).
				Style(style.Width(unlockW), style.Shrink(1), style.MinWidth(0)).Disabled(busy).OnChange(func() {
				v := pwSig.Peek()
				a.mu.Lock()
				a.unlock = v
				a.mu.Unlock()
			})
			ui.Button(L.ProtectedTurnOff()).Key("unlock-go").Disabled(func() bool {
				return busy() || pwSig.Get() == ""
			}).OnClick(submit)
		})
	})
}

// formatDirectEndpointDisplay formats a clean direct endpoint for Settings
// display and clipboard copy: IP literals show explicit ":47310" (e.g.
// "192.168.1.20:47310", "[fd7a::1]:47310") while hostnames omit the default
// port ("host.local", "host.tail1234.ts.net", "host.et.net") and retain custom
// ports ("ddns.example.com:54321").
func formatDirectEndpointDisplay(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if h, p, err := net.SplitHostPort(s); err == nil {
		if ip := net.ParseIP(h); ip != nil {
			return net.JoinHostPort(ip.String(), p)
		}
		if p == "47310" {
			return h
		}
		return net.JoinHostPort(h, p)
	}
	if ip := net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")); ip != nil {
		return net.JoinHostPort(ip.String(), "47310")
	}
	return s
}

// byAddressRows are the Network page's connections by address: the switch,
// and while it is on the host's detected clean direct addresses (copyable),
// optional external announced DDNS/URL, and accepted source address ranges.
func (a *App) byAddressRows(r *rows) {
	a.ensureSigs()
	busy := func() bool { return a.isBusy("access") }
	byOn := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.ByAddress.On
	}, a.statusRev, a.uiRev)
	byFailed := func() bool {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.ByAddress.On && a.status.ByAddress.Port == 0
	}
	ui.DynamicOn(byFailed, func(failed bool) {
		s := setting{title: L.ByAddressTitle(), about: L.ByAddressAbout(), more: L.ByAddressHint()}
		if failed {
			s.about, s.col = L.ByAddressFailed(), style.Palette.Warning
		}
		r.row("by-address", tile(rowGlobe), s, func() {
			ui.Switch(byOn, "").Key("by-address-sw").Label(L.ByAddressTitle()).Disabled(busy).OnChange(func() {
				on := byOn.Peek()
				a.mu.Lock()
				var ranges []string
				var announced string
				if a.status != nil {
					ranges = a.status.ByAddress.Ranges
					announced = a.status.ByAddress.Announced
				}
				a.mu.Unlock()
				a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings,
					ByAddress: &localapi.ByAddress{On: on, Ranges: ranges, Announced: announced}}, nil)
			})
		})
	})
	ui.Show(byOn.Get, func() {
		rangesSig := syncedSignal(func() string {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.access.ranges != nil {
				return *a.access.ranges
			}
			if a.status == nil {
				return ""
			}
			return strings.Join(a.status.ByAddress.Ranges, "\n")
		}, a.statusRev, a.uiRev)
		announcedSig := syncedSignal(func() string {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.access.announced != nil {
				return *a.access.announced
			}
			if a.status == nil {
				return ""
			}
			return a.status.ByAddress.Announced
		}, a.statusRev, a.uiRev)
		edited := func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.access.ranges != nil || a.access.announced != nil
		}
		r.block("by-address-detected", func() {
			ui.Text(L.ByAddressDetected()).Style(style.FontWeight(500))
			ui.Dynamic(func() {
				a.statusRev.Get()
				a.mu.Lock()
				var eps []string
				if a.status != nil {
					if len(a.status.ByAddress.Endpoints) > 0 {
						eps = slices.Clone(a.status.ByAddress.Endpoints)
					} else if a.status.Assistant != nil && len(a.status.Assistant.DirectEndpoints) > 0 {
						eps = slices.Clone(a.status.Assistant.DirectEndpoints)
					}
				}
				a.mu.Unlock()
				if len(eps) == 0 {
					ui.Text(L.ByAddressDetectedNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				} else {
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
						for i, raw := range eps {
							disp := formatDirectEndpointDisplay(raw)
							if disp == "" {
								continue
							}
							addrCopy := disp
							ui.Row().Key("by-addr-ep-"+strconv.Itoa(i)).Style(
								style.Padding(4, 10), style.Radius(chipRadius), style.Align(style.Center), style.Gap(6),
								style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(style.Palette.Border),
							).Children(func() {
								ui.Text(addrCopy).Style(style.FontSize(sizeSmall), style.FontFeatures("tnum"), style.SingleLine(true))
								iconButton("by-addr-copy-"+strconv.Itoa(i), rowCopy, L.ActionCopy()+" "+addrCopy, func() {
									a.copyText(addrCopy)
									a.update(func() { a.setToast(L.Copied(), false) })
								})
							})
						}
					})
				}
			})
			ui.Text(L.ByAddressDetectedHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		r.block("by-address-announced", func() {
			ui.Text(L.ByAddressAnnounced()).Style(style.FontWeight(500))
			ui.TextInput(announcedSig).Placeholder(L.ByAddressAnnouncedPlaceholder()).Key("by-address-announced-in").Label(L.ByAddressAnnounced()).
				Style(style.Width(style.Fill)).Disabled(busy).OnChange(func() {
				v := announcedSig.Peek()
				a.mu.Lock()
				a.access.announced = &v
				a.mu.Unlock()
				a.bumpUI()
			})
			ui.Text(L.ByAddressAnnouncedHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		r.block("by-address-ranges", func() {
			ui.Text(L.ByAddressRanges()).Style(style.FontWeight(500))
			ui.TextArea(rangesSig).Key("by-address-ranges-in").Style(style.Width(style.Fill), style.MinHeight(inputAreaH)).Disabled(busy).OnChange(func() {
				v := rangesSig.Peek()
				a.mu.Lock()
				a.access.ranges = &v
				a.mu.Unlock()
				a.bumpUI()
			})
			ui.Text(L.ByAddressRangesHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			ui.Show(edited, func() {
				ui.Row().Style(style.Gap(gap), style.Width(style.Fill)).Children(func() {
					ui.Box().Style(style.Grow(1))
					ui.Button(L.ActionCancel()).Key("by-address-cancel").Disabled(busy).OnClick(func() {
						a.mu.Lock()
						a.access.ranges = nil
						a.access.announced = nil
						a.mu.Unlock()
						a.bumpUI()
					})
					ui.PrimaryButton(L.ActionSave()).Key("by-address-save").Disabled(busy).OnClick(func() {
						rVal := rangesSig.Peek()
						aVal := strings.TrimSpace(announcedSig.Peek())
						a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings,
							ByAddress: &localapi.ByAddress{
								On:        true,
								Ranges:    append([]string{}, lines(rVal)...),
								Announced: aVal,
							}}, func() {
							a.access.ranges = nil
							a.access.announced = nil
							a.setToast(L.ByAddressSaved(), false)
						})
					})
				})
			})
		})
	})
}

// allPermissions are the permissions in the order the Permissions page lists them.
var allPermissions = []string{
	localapi.PermViewScreen, localapi.PermControlInput, localapi.PermClipboard,
	localapi.PermFiles, localapi.PermHearSound,
	localapi.PermSeeStatus, localapi.PermUseSSH, localapi.PermUseRDP, localapi.PermUseVNC,
}

// loadTrusted reads trusted devices for the engine that owns the current access form.
func (a *App) loadTrusted() {
	a.mu.Lock()
	a.busy["access"] = true
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestTrustedList})
		a.updateEngine(gen, func() {
			delete(a.busy, "access")
			a.access.loaded = true
			if err == nil {
				a.access.trusted = resp.Trusted
			}
		})
	}()
}

// setPermanent sets (or with nil removes) the permanent password.
func (a *App) setPermanent(p *string) {
	a.accessCommand(localapi.Request{Type: localapi.RequestPermanentSet, Permanent: &localapi.PermanentPassword{Password: p}},
		func() {
			a.access.permanent = ""
			a.setToast(L.PermanentSaved(), false)
		})
}

func (a *App) untrust(key string) {
	a.accessCommand(localapi.Request{Type: localapi.RequestTrustedRemove, Key: key}, func() {
		a.access.loaded = false // fetch the list again
	})
}

// accessCommand sends a request of the access card and reports the result.
// Inputs: then runs after success; nil when the pushed status is enough.
func (a *App) accessCommand(req localapi.Request, then func()) {
	a.mu.Lock()
	client, gen := a.engineClientLocked()
	a.busy["access"] = true
	a.mu.Unlock()
	a.later(a.bumpUI)
	go func() {
		_, err := client.Do(a.ctx, req)
		a.updateEngine(gen, func() {
			delete(a.busy, "access")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			case then != nil:
				then()
			}
		})
	}()
}

// newRequests reports the ids in next that prev did not have.
func newRequests(prev, next *localapi.Status) []localapi.HostRequest {
	var out []localapi.HostRequest
	for _, r := range next.Requests {
		if prev == nil || !slices.ContainsFunc(prev.Requests, func(p localapi.HostRequest) bool { return p.ID == r.ID }) {
			out = append(out, r)
		}
	}
	return out
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

// desktopController reports whether a session is this device's desktop
// connection to another: a controller's, not a tunnel to one of its
// services, which belongs to its service tab (regression: a refused tunnel
// opened a connection tab of its own asking for the Kyokai password).
func desktopController(s localapi.SessionInfo) bool {
	return s.Role == "controller" && s.Service == ""
}

// servicePortNames are the services whose ports the Permissions page sets,
// in its order.
var servicePortNames = [3]string{serviceSSH, serviceRDP, serviceVNC}

// standardPorts are SSH's, Remote Desktop's and VNC's standard ports.
var standardPorts = [3]int{22, 3389, 5900}

// portFields are the engine's service ports as the page's fields: empty
// for a standard port (an older engine reports none).
func portFields(p localapi.ServicePorts) [3]string {
	var out [3]string
	for i, port := range [3]int{p.SSH, p.RDP, p.VNC} {
		if port != 0 && port != standardPorts[i] {
			out[i] = strconv.Itoa(port)
		}
	}
	return out
}

// parsePorts reads the page's fields: empty is the standard port.
// Returns: the ports to set, and false when a field is not a port
// (1–65535).
func parsePorts(fields [3]string) (localapi.ServicePorts, bool) {
	var ports [3]int
	for i, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil || n < 1 || n > 65535 {
			return localapi.ServicePorts{}, false
		}
		ports[i] = n
	}
	return localapi.ServicePorts{SSH: ports[0], RDP: ports[1], VNC: ports[2]}, true
}
