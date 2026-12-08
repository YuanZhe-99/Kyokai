package gui

import (
	"slices"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// kvmForm is Access's NanoKVM USB while it is edited: the capture cards and
// serial ports the engine found (nil until it answers), and the devices
// chosen before it is offered (empty: the saved ones, else the pair found).
type kvmForm struct {
	devices       *localapi.NanokvmDevices
	looking       bool
	video, serial string
}

// loadNanokvmDevices asks the engine for its capture cards and serial
// ports; again asks again.
func (a *App) loadNanokvmDevices(again bool) {
	a.mu.Lock()
	if a.kvm.looking || a.kvm.devices != nil && !again {
		a.mu.Unlock()
		return
	}
	a.kvm.looking = true
	a.mu.Unlock()
	go func() {
		resp, err := a.requestWith(localapi.Request{Type: localapi.RequestNanokvmDevices})
		a.update(func() {
			a.kvm.looking = false
			if err == nil && resp != nil && resp.NanokvmDevices != nil {
				a.kvm.devices = resp.NanokvmDevices
			} else if a.kvm.devices == nil {
				a.kvm.devices = &localapi.NanokvmDevices{}
			}
		})
	}()
}

// kvmChoice is the device chosen among ports: the saved one, else the one
// picked here, else the one suggested; with the ids and labels of a
// Select, a saved device that is not there now labelled so.
func kvmChoice(ports []localapi.NanokvmPort, saved, picked, suggested string) (id string, ids, labels []string) {
	for _, p := range ports {
		ids, labels = append(ids, p.ID), append(labels, p.Name)
	}
	id = saved
	if id == "" {
		id = picked
	}
	if id == "" {
		id = suggested
	}
	if id != "" && !slices.Contains(ids, id) {
		ids, labels = append(ids, id), append(labels, L.NanokvmMissing(id))
	}
	return id, ids, labels
}

// nanokvmSection is Access's NanoKVM USB: the capture card and the serial
// port of the computer wired to this one, and whether other devices may
// use it (doc/en-us/remote-services.md, "NanoKVM USB"). An engine before
// 0.6.8 has none.
func (a *App) nanokvmSection() {
	a.ensureSigs()
	ui.Show(func() bool {
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.status != nil && a.status.Nanokvm != nil
	}, func() {
		a.loadNanokvmDevices(false)
		snapshot := func() (saved localapi.Nanokvm, found localapi.NanokvmDevices, suggested localapi.Nanokvm, f kvmForm, busy bool) {
			a.mu.Lock()
			if a.status != nil && a.status.Nanokvm != nil {
				saved = *a.status.Nanokvm
			}
			f, busy = a.kvm, a.busy["access"]
			a.mu.Unlock()
			if f.devices != nil {
				found = *f.devices
				if found.Suggested != nil {
					suggested = *found.Suggested
				}
			}
			return
		}
		// A choice is kept at once: this computer opens its own NanoKVM with
		// the devices saved, offered to others or not.
		set := func(k localapi.Nanokvm) {
			a.mu.Lock()
			a.kvm.video, a.kvm.serial = k.Video, k.Serial
			a.mu.Unlock()
			a.bumpUI()
			a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings, Nanokvm: &k}, func() {
				a.kvm.video, a.kvm.serial = "", ""
			})
		}
		busy := func() bool {
			a.uiRev.Get()
			return a.isBusy("access")
		}
		a.section("nanokvm", L.ServiceNanokvm(), nil, func(r *rows) {
			portRow := func(key string, icon *ui.SVG, setInfo setting, pick func() (string, []string, []string), apply func(string)) {
				r.row(key, tile(icon), setInfo, func() {
					ui.Show(func() bool {
						a.uiRev.Get()
						a.statusRev.Get()
						_, ids, _ := pick()
						return len(ids) == 0
					}, func() {
						ui.Text(L.NanokvmNoneFound()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					}, func() {
						shown := syncedSignal(func() string {
							cur, ids, labels := pick()
							if i := slices.Index(ids, cur); i >= 0 {
								return labels[i]
							}
							return ""
						}, a.uiRev, a.statusRev)
						ui.Select(shown, func() []string {
							a.uiRev.Get()
							a.statusRev.Get()
							_, _, labels := pick()
							return labels
						}).Key(key + "-sel").Style(style.Width(280)).Label(setInfo.title).Disabled(busy).OnChange(func() {
							_, ids, labels := pick()
							if i := slices.Index(labels, shown.Peek()); i >= 0 {
								apply(ids[i])
							}
						})
					})
				})
			}
			portRow("kvm-video", barDisplay, setting{title: L.NanokvmVideo(), about: L.NanokvmVideoAbout(), more: L.NanokvmHint()},
				func() (string, []string, []string) {
					saved, found, suggested, f, _ := snapshot()
					return kvmChoice(found.Video, saved.Video, f.video, suggested.Video)
				},
				func(id string) {
					saved, found, suggested, f, _ := snapshot()
					serial, _, _ := kvmChoice(found.Serial, saved.Serial, f.serial, suggested.Serial)
					set(localapi.Nanokvm{On: saved.On, Video: id, Serial: serial, Layout: saved.Layout})
				})
			portRow("kvm-serial", rowPlug, setting{title: L.NanokvmSerial(), about: L.NanokvmSerialAbout()},
				func() (string, []string, []string) {
					saved, found, suggested, f, _ := snapshot()
					return kvmChoice(found.Serial, saved.Serial, f.serial, suggested.Serial)
				},
				func(id string) {
					saved, found, suggested, f, _ := snapshot()
					video, _, _ := kvmChoice(found.Video, saved.Video, f.video, suggested.Video)
					set(localapi.Nanokvm{On: saved.On, Video: video, Serial: id, Layout: saved.Layout})
				})
			onSig := syncedSignal(func() bool {
				saved, _, _, _, _ := snapshot()
				return saved.On
			}, a.statusRev)
			r.row("kvm-on", tile(kindNanokvm), setting{title: L.NanokvmOffer(), about: L.NanokvmOfferAbout()}, func() {
				ui.Switch(onSig, "").Key("kvm-on-sw").Label(L.NanokvmOffer()).Disabled(func() bool {
					a.uiRev.Get()
					a.statusRev.Get()
					saved, found, suggested, f, b := snapshot()
					video, _, _ := kvmChoice(found.Video, saved.Video, f.video, suggested.Video)
					serial, _, _ := kvmChoice(found.Serial, saved.Serial, f.serial, suggested.Serial)
					return b || (video == "" || serial == "") && !saved.On
				}).OnChange(func() {
					saved, found, suggested, f, _ := snapshot()
					video, _, _ := kvmChoice(found.Video, saved.Video, f.video, suggested.Video)
					serial, _, _ := kvmChoice(found.Serial, saved.Serial, f.serial, suggested.Serial)
					set(localapi.Nanokvm{On: onSig.Peek(), Video: video, Serial: serial, Layout: saved.Layout})
				})
			})
			// The wired computer's layout: typed text (Type the clipboard, the
			// AI's typing) presses the keys it puts those characters on.
			layouts := []string{"us", "uk", "de", "fr"}
			names := []string{L.KeyboardLayoutUs(), L.KeyboardLayoutUk(), L.KeyboardLayoutDe(), L.KeyboardLayoutFr()}
			curLayout := syncedSignal(func() string {
				saved, _, _, _, _ := snapshot()
				return names[max(slices.Index(layouts, saved.Layout), 0)]
			}, a.statusRev)
			r.row("kvm-layout", tile(barKeyboard), setting{title: L.NanokvmLayout(), about: L.NanokvmLayoutAbout()}, func() {
				ui.Select(curLayout, names).Key("kvm-layout-sel").Style(style.Width(280)).Label(L.NanokvmLayout()).Disabled(busy).OnChange(func() {
					if i := slices.Index(names, curLayout.Peek()); i >= 0 {
						saved, found, suggested, f, _ := snapshot()
						video, _, _ := kvmChoice(found.Video, saved.Video, f.video, suggested.Video)
						serial, _, _ := kvmChoice(found.Serial, saved.Serial, f.serial, suggested.Serial)
						set(localapi.Nanokvm{On: saved.On, Video: video, Serial: serial, Layout: layouts[i]})
					}
				})
			})
			r.block("kvm-look", func() {
				ui.Row().Style(style.Gap(gap), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
					ui.Dynamic(func() {
						a.uiRev.Get()
						_, found, _, f, _ := snapshot()
						switch {
						case f.looking:
							busyMark(L.NanokvmLooking(), busySize)
						case found.Suggested != nil:
							ui.Text(L.NanokvmFound()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
						}
					})
					ui.Box().Style(style.Grow(1))
					ui.Button(L.NanokvmLookAgain()).Key("kvm-look-btn").Disabled(func() bool {
						a.uiRev.Get()
						a.mu.Lock()
						defer a.mu.Unlock()
						return a.kvm.looking
					}).OnClick(func() {
						a.loadNanokvmDevices(true)
					})
					ui.PrimaryButton(L.ActionOpen()).Key("kvm-open-btn").Disabled(func() bool {
						a.statusRev.Get()
						return !a.ownKvmReady()
					}).OnClick(func() {
						a.openOwnNanokvm()
					})
				})
			})
		})
	})
}

// ownKvmReady reports whether this computer's own NanoKVM can be opened:
// its capture card and serial port are saved.
func (a *App) ownKvmReady() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return false
	}
	k := a.status.Nanokvm
	return k != nil && k.Video != "" && k.Serial != ""
}

// openOwnNanokvm opens this computer's own NanoKVM in a pane of the main
// window: a NanoKVM viewer of its own Device ID, which the engine serves
// here, without a network session.
// Returns: the pane's tabKey.
// Notes: call on the main thread.
func (a *App) openOwnNanokvm() string {
	a.mu.Lock()
	own := a.status.DeviceID
	a.mu.Unlock()
	return a.connectNanokvm(own, "")
}

// kvmUser names the controller using this computer's NanoKVM: its name,
// else its Device ID.
func (a *App) kvmUser() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return ""
	}
	for _, s := range a.status.Sessions {
		if s.Role == "host" && s.Service == serviceNanokvm && s.State == "connected" {
			return deviceTitle(a.prefs.named(s.DeviceID, s.Peer), s.DeviceID)
		}
	}
	return ""
}

// ownPanel is the pane of this computer's own NanoKVM before and after
// its picture: opening, or why it ended with Open again — or, while a
// controller uses it, who and Take over, which ends their session.
func (v *viewer) ownPanel(phase localapi.SessionInfo) {
	v.mu.Lock()
	note, inUse := v.state, v.inUse
	v.mu.Unlock()
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Palette.Background), style.Align(style.Center), style.Justify(style.Center), style.Padding(0, paneMargin*2)).Children(func() {
		homeCard("connect-panel-"+v.tabKey()).Style(style.Width(style.Fill), style.MaxWidth(connectPanelW)).Children(func() {
			ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
				ui.Icon(kindNanokvm).Style(style.FontSize(sizeHeading), style.TextColor(style.Palette.TextMuted))
				ui.Text(L.ServiceNanokvm()).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
			})
			switch phase.State {
			case "", "connecting", "reconnecting":
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					busyMark(L.NanokvmOpening(), busySize)
					ui.Text(L.NanokvmOpening()).Style(style.TextColor(style.Palette.TextMuted))
				})
				return
			}
			text := note
			if text == "" {
				text = sessionState(phase, helperGap{})
			}
			ui.Text(text).Style(toneTextColor(style.Palette.Danger))
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Grow(1))
				if inUse {
					ui.PrimaryButton(L.NanokvmTakeOver()).Key("kvm-take-over").OnClick(func() {
						v.mu.Lock()
						v.takeOver = true
						v.mu.Unlock()
						v.redial("", false)
					})
					return
				}
				ui.PrimaryButton(L.ViewerReconnect()).Key("kvm-again").OnClick(func() {
					v.redial("", false)
				})
			})
		})
	})
}
