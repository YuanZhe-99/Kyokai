package gui

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// pickerState is the + picker while it is open (doc/en-us/gui.md,
// "Windows"): where it opened from ("" closed: the sidebar's +, the rail's,
// or a pane header's split button), the kind of pane, the words typed, the
// row chosen, and whether it opens beside a pane (its tabKey, "" the pane
// in focus; on which side).
type pickerState struct {
	at     string
	kind   string // as openAs: "" the desktop, a service, actionAI
	query  string
	chosen string // a pickRow's key
	beside bool
	target string
	zone   dropZone
}

// selfID is the picker's row of this computer (an AI task here).
const selfID = "self"

// pickRow is a device the picker lists: its key (a Device ID, an address
// typed, or selfID), what opens it, its name, the line under it — its way
// or why the kind is not offered — and the dot's colour; whether it opens
// the kind, and whether it is only in my networks (a dashed icon).
type pickRow struct {
	key, device, address string
	name, note           string
	dot                  style.Color
	ok, peer             bool
}

// kindOffered reports whether a device opens a kind of pane: the desktop
// always; a service when its last status says it answers and the saved
// sign-in grants it; AI when its AI is ready and granted. Without a status,
// nothing is known, so everything is offered.
func kindOffered(kind string, s *localapi.SystemSample, tunnels bool) bool {
	if kind == "" || s == nil {
		return true
	}
	if kind == actionAI {
		return s.AI && slices.Contains(s.Offers, localapi.PermRunAITask)
	}
	if kind == serviceNanokvm {
		return s.Nanokvm && slices.Contains(s.Offers, localapi.PermUseNanokvm)
	}
	perm := map[string]string{serviceSSH: localapi.PermUseSSH, serviceRDP: localapi.PermUseRDP, serviceVNC: localapi.PermUseVNC}[kind]
	return tunnels && slices.Contains(s.Services, kind) && slices.Contains(s.Offers, perm)
}

// kindName is a kind of pane in words: Desktop, SSH, Remote Desktop, VNC,
// AI task.
func kindName(kind string) string {
	switch kind {
	case serviceSSH, serviceRDP, serviceVNC, serviceNanokvm:
		return serviceName(kind)
	case actionAI:
		return L.HomeOpenAI()
	}
	return L.PaneDesktop()
}

// kindIcon is a kind of pane's icon.
func kindIcon(kind string) *ui.SVG {
	switch kind {
	case serviceSSH, serviceRDP, serviceVNC, serviceNanokvm:
		return serviceIcon(kind)
	case actionAI:
		return navAI
	}
	return kindDesktop
}

// pickRows are the rows the picker lists for a kind and the words typed:
// for an AI task, and for a NanoKVM USB when ownKvm (its devices are
// chosen here), this computer first; a Device ID typed that no row has,
// or an address typed (with a dot or a colon, or anything without spaces
// that nothing else matches); the devices this one knows (greyed with the
// reason when they do not offer the kind); then for the desktop, the
// devices of my networks never connected to. The words match a name, a
// Device ID (spaces aside) or an address.
func pickRows(kind, query string, ownKvm bool, rows []deviceRow, watched map[string]*localapi.SystemSample, online map[string]localapi.NetworkDevice, others []networkOther, success, warning, muted style.Color) []pickRow {
	words := strings.Fields(strings.ToLower(query))
	match := func(texts ...string) bool {
		hay := strings.ToLower(strings.Join(texts, " "))
		for _, w := range words {
			if !strings.Contains(hay, w) && !strings.Contains(strings.ReplaceAll(hay, " ", ""), w) {
				return false
			}
		}
		return true
	}
	var out, found []pickRow
	if kind == actionAI && match(L.PickThisComputer()) {
		out = append(out, pickRow{key: selfID, device: selfID, name: L.PickThisComputer(), note: L.PickThisComputerNote(), dot: success, ok: true})
	}
	if kind == serviceNanokvm && ownKvm && match(L.PickThisComputer()) {
		out = append(out, pickRow{key: selfID, device: selfID, name: L.PickThisComputer(), note: L.PickThisComputerKvm(), dot: success, ok: true})
	}
	for _, r := range rows {
		var addrs []string
		for _, rt := range r.routes {
			addrs = append(addrs, rt.Address)
		}
		if !match(append([]string{r.name(), r.id, r.about.Name}, addrs...)...) {
			continue
		}
		row := pickRow{key: r.id, device: r.id, name: deviceTitle(r.about, r.id), dot: muted, ok: kindOffered(kind, watched[r.id], slices.Contains(r.features, "tunnel"))}
		path, on := online[r.id]
		switch {
		case r.session != nil && r.session.State == "connected":
			row.note, row.dot = L.CardConnected(), success
		case on && path.Path == "direct":
			row.note, row.dot = L.PathDirect()+" · "+L.LatencyMS(path.LatencyMS), success
		case on:
			row.note, row.dot = L.PathRelay()+" · "+L.LatencyMS(path.LatencyMS), warning
		case r.last != 0:
			row.note = L.DeviceLast(time.Unix(r.last, 0).Local().Format("2006-01-02 15:04"))
		default:
			row.note = L.CardOffline()
		}
		if !row.ok {
			row.note, row.dot = L.PickNotOffered(kindName(kind)), muted
		}
		found = append(found, row)
	}
	if kind == "" {
		for _, o := range others {
			if !match(o.id, o.network, o.path.Name) {
				continue
			}
			dot, way := success, L.PathDirect()
			if o.path.Path != "direct" {
				dot, way = warning, L.PathRelay()
			}
			found = append(found, pickRow{key: o.id, device: o.id, name: deviceTitle(localapi.About{Name: o.path.Name}, o.id), note: o.network + " · " + way + " · " + L.LatencyMS(o.path.LatencyMS), dot: dot, ok: true, peer: true})
		}
	}
	device, address := parseTarget(query)
	listed := slices.ContainsFunc(found, func(r pickRow) bool { return r.device == device })
	switch {
	case device != "" && !listed:
		out = append(out, pickRow{key: device, device: device, name: groupDigits(device), note: L.PickByID(), dot: muted, ok: true})
	case address != "" && !strings.ContainsAny(address, " \t") && (strings.ContainsAny(address, ".:") || len(out)+len(found) == 0):
		out = append(out, pickRow{key: address, address: address, name: address, note: L.PickByAddress(), dot: muted, ok: true})
	}
	return append(out, found...)
}

// openPicker opens the + picker from an anchor ("sidebar", "rail" or a split
// button's id), beside a pane (its tabKey) on a side when it is a split
// button's. The kind chosen last stays.
func (a *App) openPicker(at string, beside bool, target string, z dropZone) {
	a.mu.Lock()
	a.picker = pickerState{at: at, beside: beside, target: target, zone: z, kind: a.picker.kind}
	a.mu.Unlock()
	a.bumpUI()
}

// nextRow is the row ↓ (step 1) or ↑ (step -1) chooses from row i (-1:
// none chosen): the next that opens the kind, around the ends; -1 when none
// does.
func nextRow(rows []pickRow, i, step int) int {
	n := len(rows)
	if i < 0 && step < 0 {
		i = n
	}
	for k := 1; k <= n; k++ {
		if j := ((i+step*k)%n + n) % n; rows[j].ok {
			return j
		}
	}
	return -1
}

// pickerView is the + picker (doc/en-us/gui.md, "Windows") below its
// anchor while it opened from at: the kind of pane (Desktop, SSH, Remote
// Desktop, VNC, AI task); a search by name, Device ID or address, where ↑
// and ↓ choose a device and Enter opens it (or the first that can); the
// devices (pickRows); then On its own or Beside current, and Open.
func (a *App) pickerView(at string, anchor ui.Element) {
	a.ensureSigs()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.picker.at == at
	}, a.uiRev)
	ui.Watch(open.Get, func(on, prev bool) {
		if prev && !on {
			a.mu.Lock()
			changed := a.picker.at == at
			if changed {
				a.picker = pickerState{kind: a.picker.kind}
			}
			a.mu.Unlock()
			if changed {
				a.bumpUI()
			}
		}
	})
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		panel.Style(
			style.Width(pickerW),
			style.Margin(6, 0, 0, 0),
			style.Radius(paneRadius),
			style.Background(style.Palette.Background),
			style.BorderWidth(1),
			style.BorderColor(style.Palette.Border),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 50, Spread: 0, Color: sheetShadow}),
			style.Overflow(style.Clip),
		)
		a.mu.Lock()
		initP := a.picker
		a.mu.Unlock()
		kindSig := syncedSignal(func() string {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.picker.kind
		}, a.uiRev)
		qSig := ui.NewSignal(initP.query)
		chosenSig := ui.NewSignal(initP.chosen)
		movedSig := ui.NewSignal(uint64(0))
		whereInit := 0
		if initP.beside {
			whereInit = 1
		}
		whereSig := ui.NewSignal(whereInit)

		computeList := func() []pickRow {
			a.mu.Lock()
			st := a.status
			if st == nil || !a.connected {
				st = &localapi.Status{}
			}
			rows := deviceRows(st, a.prefs)
			watched := map[string]*localapi.SystemSample{}
			now := time.Now()
			for _, w := range st.Watching {
				if statusFreshness(w.ReceivedAt, now) != statusNone {
					watched[w.DeviceID] = w.Sample
				}
			}
			online := map[string]localapi.NetworkDevice{}
			for _, d := range st.Network.Devices {
				online[d.DeviceID] = d
			}
			others := networkOthers(st.Network.Networks, rows, st.DeviceID)
			a.mu.Unlock()
			return pickRows(kindSig.Peek(), qSig.Peek(), a.ownKvmReady(), rows, watched, online, others, style.Palette.Success, style.Palette.Warning, style.Palette.TextMuted)
		}
		currentPicker := func() pickerState {
			a.mu.Lock()
			p := a.picker
			a.mu.Unlock()
			p.kind = kindSig.Peek()
			p.query = qSig.Peek()
			p.chosen = chosenSig.Peek()
			p.beside = whereSig.Peek() == 1
			return p
		}
		move := func(step int) {
			list := computeList()
			cur := slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenSig.Peek() && r.ok })
			if i := nextRow(list, cur, step); i >= 0 {
				chosenSig.Set(list[i].key)
				a.mu.Lock()
				a.picker.chosen = list[i].key
				a.mu.Unlock()
				bumpSignal(movedSig)
			}
		}
		submit := func() {
			list := computeList()
			i := slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenSig.Peek() && r.ok })
			if i < 0 {
				i = slices.IndexFunc(list, func(r pickRow) bool { return r.ok })
			}
			if i >= 0 {
				p := currentPicker()
				open.Set(false)
				a.pickOpen(p, list[i])
			}
		}

		ui.Column().Key("picker").Style(style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 8, 14), style.Gap(8)).Children(func() {
				ui.Text(L.ActionOpen()).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted))
				ui.Box().Key("picker-kinds").Style(style.Columns(style.Repeat(len(openAs), style.Fr(1))), style.Gap(6), style.Width(style.Fill)).Children(func() {
					for _, k := range openAs {
						k := k
						pickerKind(k, kindSig, func() {
							kindSig.Set(k)
							chosenSig.Set("")
							a.mu.Lock()
							a.picker.kind, a.picker.chosen = k, ""
							a.mu.Unlock()
							a.pickSearch.Focus()
						})
					}
				})
			})
			ui.Row().Key("picker-search").Style(style.Height(34), style.Margin(4, 14, 2, 14), style.Gap(8), style.Padding(0, 10), style.Radius(9), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center)).Children(func() {
				ui.Icon(shellSearch).Style(style.FontSize(sizeSmall+2), style.TextColor(style.Palette.TextMuted))
				ui.TextInputBase(qSig).Placeholder(L.PickSearch()).OnSubmit(submit).Key("picker-search-in").Style(style.Grow(1)).Label(L.PickSearch()).AutoFocus().Ref(&a.pickSearch).OnChange(func() {
					a.mu.Lock()
					a.picker.query = qSig.Peek()
					a.mu.Unlock()
				}).OnShortcut(0, ui.KeyDown, func() { move(1) }).OnShortcut(0, ui.KeyUp, func() { move(-1) })
			})
			ui.ScrollView().Key("picker-rows").Style(style.Width(style.Fill), style.MaxHeight(pickerRowsMaxH), style.Padding(4, 8), style.Gap(2)).Children(func() {
				ui.Dynamic(func() {
					kindSig.Get()
					qSig.Get()
					chosenKey := chosenSig.Get()
					a.statusRev.Get()
					a.prefsRev.Get()
					list := computeList()
					chosenIdx := slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenKey && r.ok })
					peers := false
					// Peers come last: a list that starts with one has no devices.
					if len(list) == 0 || !list[0].peer {
						ui.Text(L.HomeDevices()).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted), style.Padding(6, 8, 4, 8))
					}
					if len(list) == 0 {
						ui.Text(L.PickNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 8))
					}
					for i, r := range list {
						r := r
						if r.peer && !peers {
							peers = true
							ui.Text(L.HomeOthersTitle()).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted), style.Padding(8, 8, 4, 8))
						}
						pickerRow(r, i == chosenIdx, movedSig, func() {
							chosenSig.Set(r.key)
							a.mu.Lock()
							a.picker.chosen = r.key
							a.mu.Unlock()
						})
					}
				})
			})
			ui.Divider()
			ui.Row().Key("picker-foot").Style(style.Width(style.Fill), style.Padding(10, 14), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Segmented(whereSig, L.PickAlone(), L.PickBeside()).Key("picker-where").OnChange(func() {
					a.mu.Lock()
					a.picker.beside = whereSig.Peek() == 1
					a.mu.Unlock()
				})
				ui.Box().Style(style.Grow(1))
				ui.PrimaryButton(func() string {
					kind := kindSig.Get()
					qSig.Get()
					chosenKey := chosenSig.Get()
					a.statusRev.Get()
					list := computeList()
					if slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenKey && r.ok }) < 0 {
						return L.PickChoose()
					}
					if kind == actionAI {
						return L.PickStartAI()
					}
					return L.PickOpenKind(kindName(kind))
				}).Key("picker-go").Disabled(func() bool {
					kindSig.Get()
					qSig.Get()
					chosenKey := chosenSig.Get()
					a.statusRev.Get()
					list := computeList()
					return slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenKey && r.ok }) < 0
				}).OnClick(func() {
					list := computeList()
					i := slices.IndexFunc(list, func(r pickRow) bool { return r.key == chosenSig.Peek() && r.ok })
					if i >= 0 {
						p := currentPicker()
						open.Set(false)
						a.pickOpen(p, list[i])
					}
				})
			})
		})
	})
}

// pickerKind is one of the picker's kinds: its icon over its name, in the
// accent's tint while chosen.
func pickerKind(kind string, activeKind *ui.Signal[string], onPick func()) {
	on := ui.NewSignal(activeKind.Peek() == kind)
	ui.Watch(func() bool { return activeKind.Get() == kind }, func(v, _ bool) {
		on.Set(v)
	})
	b := ui.ToggleBase(on).Key("picker-kind-"+kind).Style(
		style.MinHeight(56), style.Radius(10), style.Padding(8, 4), style.BorderWidth(1),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Dynamic(func() style.Attr {
			if on.Get() {
				return style.Of(style.Background(style.Palette.Accent.Alpha(0.12)), style.BorderColor(style.Palette.Accent))
			}
			return style.Of(style.Background(style.Palette.Background), style.BorderColor(style.Palette.Border))
		}),
	).Label(kindName(kind)).OnChange(func() {
		onPick()
	})
	b.Children(func() {
		c := ui.Current()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Gap(4), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Icon(kindIcon(kind)).Style(style.FontSize(navIconSize+2), style.Dynamic(func() style.Attr {
				if on.Get() {
					return style.TextColor(style.Palette.Accent)
				}
				return style.TextColor(style.Palette.TextMuted)
			}))
			ui.Text(kindName(kind)).Style(style.FontSize(sizeSmall), style.TextAlign(style.Center), style.Dynamic(func() style.Attr {
				fg := style.Palette.TextMuted
				if on.Get() {
					fg = style.Palette.Accent
				}
				return style.TextColor(textTone(c.Theme(), fg))
			}))
		})
	})
}

// pickerRow is one of the picker's devices: its icon (dashed for one only in
// my networks), name and the line under it with its dot, a check while
// chosen; greyed and inert when it does not offer the kind.
func pickerRow(r pickRow, chosen bool, movedSig *ui.Signal[uint64], onClick func()) {
	attrs := []style.Attr{style.Height(pickerRowH), style.Width(style.Fill), style.Radius(9), style.Padding(0, 10)}
	if chosen {
		attrs = append(attrs, style.Background(style.Palette.Accent.Alpha(0.12)))
	} else if r.ok {
		attrs = append(attrs, style.Hover(style.Background(style.Palette.SurfaceHover)))
	}
	if !r.ok {
		attrs = append(attrs, style.Opacity(0.55))
	}
	b := ui.ButtonBase().Key("picker-row-" + r.key).Style(attrs...).Label(r.name).Disabled(!r.ok).OnClick(onClick)
	if chosen && movedSig != nil {
		ui.WatchFunc(func() uint64 { return movedSig.Get() }, func(v, _ uint64) {
			if v > 0 {
				b.ScrollIntoView(ui.ScrollIntoViewOptions{})
			}
		}, nil)
	}
	b.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center)).Children(func() {
			iconStyle := []style.Attr{style.Width(30), style.Height(30), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center)}
			if r.peer {
				iconStyle = append(iconStyle, style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.BorderStyle(style.Dashed))
			} else {
				iconStyle = append(iconStyle, style.Background(tileBgColor))
			}
			ui.Box().Style(iconStyle...).Children(func() {
				ui.Icon(kindDesktop).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(r.name).Style(style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true))
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.MinWidth(0)).Children(func() {
					ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.NoShrink(true), style.Radius(onlineDot/2), style.Background(r.dot))
					ui.Text(r.note).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(0))
				})
			})
			if chosen {
				ui.Icon(rowCheck).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.Accent))
			}
		})
	})
}

// pickOpen opens what the picker chose: a session with this computer's
// AI, or the kind on a device by its Device ID or at an address (once the
// device there answered); beside a pane when asked (the pane in focus as
// it was chosen, or the one whose split button opened the picker), on its
// side, else as an entry of its own.
// Notes: call on the main thread.
func (a *App) pickOpen(p pickerState, r pickRow) {
	a.mu.Lock()
	a.picker = pickerState{kind: p.kind}
	a.mu.Unlock()
	a.bumpUI()
	var target tab
	if p.beside {
		target = a.tabFor(p.target)
		if p.target == "" {
			a.main.mu.Lock()
			target = a.main.shown()
			a.main.mu.Unlock()
		}
	}
	z := p.zone
	if z == zoneMiddle {
		z = zoneRight
	}
	if r.device == selfID && p.kind == serviceNanokvm {
		key := a.openOwnNanokvm()
		if target != nil && a.tabFor(key) != target {
			a.dropTab(key, a.main, target, z)
		}
		return
	}
	if r.device == selfID {
		a.openAISession("", "", "", target, z)
		return
	}
	a.connectAs(r.device, r.address, p.kind, func(key string) {
		if target != nil && a.tabFor(key) != target {
			a.dropTab(key, a.main, target, z)
		}
	})
}
