package gui

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
	"github.com/YuanZhe-99/MyGo-UI/forms"
)

// How old a host's status sample may be (doc/en-us/gui.md, "Home"): shown
// as current up to statusFresh, dimmed with its age up to statusStale, not
// shown at all after that.
const (
	statusFresh = 6 * time.Second
	statusStale = 60 * time.Second
)

// The watch lease (watch.set): renewed every leaseEvery while the main
// window is open or a status pane is, for at most leaseHosts hosts.
const (
	leaseEvery = 10 * time.Second
	leaseHosts = 8
)

// ringLen is how many samples a sparkline keeps: two minutes at the
// host's one sample every two seconds.
const ringLen = 60

// freshness is how a status sample may show.
type freshness int

const (
	statusNone  freshness = iota // too old, or none: no values
	statusDim                    // dimmed, with its age
	statusShown                  // current
)

// statusFreshness tells how a sample received at receivedMS (Unix
// milliseconds, 0 for none) may show at now: never stale data as current.
func statusFreshness(receivedMS int64, now time.Time) freshness {
	if receivedMS == 0 {
		return statusNone
	}
	switch age := now.Sub(time.UnixMilli(receivedMS)); {
	case age <= statusFresh:
		return statusShown
	case age <= statusStale:
		return statusDim
	}
	return statusNone
}

// homeColumnsFor is how many device cards fit side by side in width w:
// each at least homeCardMinW, one to homeColumns.
func homeColumnsFor(w float32) int {
	return min(max(int((w+gap)/(homeCardMinW+gap)), 1), homeColumns)
}

// ring is a sparkline's last ringLen values, oldest first once full.
type ring struct {
	vals [ringLen]float32
	n    int // values kept, ≤ ringLen
	head int // where the next goes
}

// push adds a value, dropping the oldest when full.
func (r *ring) push(v float32) {
	r.vals[r.head] = v
	r.head = (r.head + 1) % ringLen
	r.n = min(r.n+1, ringLen)
}

// values are the ring's values, oldest first.
func (r *ring) values() []float32 {
	out := make([]float32, 0, r.n)
	for i := range r.n {
		out = append(out, r.vals[(r.head-r.n+i+ringLen)%ringLen])
	}
	return out
}

// hostRings are a watched host's histories and the sample they took last.
type hostRings struct {
	cpuUser, cpuSys, memory, gpu ring
	diskRead, diskWrite, rx, tx  ring
	battery                      ring
	last                         int64 // ReceivedAt of the newest sample pushed
}

// push adds a sample to every history.
func (r *hostRings) push(s *localapi.SystemSample) {
	r.cpuUser.push(float32(s.CPU.User))
	r.cpuSys.push(float32(s.CPU.System))
	r.memory.push(float32(share(s.Memory)))
	if s.GPU != nil {
		r.gpu.push(float32(s.GPU.Usage))
	}
	if s.DiskIO != nil {
		r.diskRead.push(float32(s.DiskIO.ReadBps))
		r.diskWrite.push(float32(s.DiskIO.WriteBps))
	}
	r.rx.push(float32(s.Net.RxBps))
	r.tx.push(float32(s.Net.TxBps))
	if s.Battery != nil {
		r.battery.push(float32(s.Battery.Percent))
	}
}

// watchState is Home's status watch: the lease last sent and the hosts'
// histories. Fields are guarded by a.mu. Only watchLoop sends leases.
type watchState struct {
	rings map[string]*hostRings
	sent  lease
	at    time.Time
}

// recordSamples pushes the new samples of a status onto the hosts'
// histories and clears those of hosts whose status went too old.
// Notes: the caller holds a.mu.
func (a *App) recordSamples(st *localapi.Status, now time.Time) {
	if a.watch.rings == nil {
		a.watch.rings = map[string]*hostRings{}
	}
	for _, w := range st.Watching {
		r := a.watch.rings[w.DeviceID]
		if r == nil {
			r = &hostRings{}
			a.watch.rings[w.DeviceID] = r
		}
		if statusFreshness(w.ReceivedAt, now) == statusNone {
			*r = hostRings{}
			continue
		}
		if w.Sample == nil || w.ReceivedAt == r.last {
			continue
		}
		r.last = w.ReceivedAt
		r.push(w.Sample)
	}
}

// lease is a watch lease (watch.set): the hosts watched, and those of them
// at the slow pace. Neither is nil, so that both go as lists.
type lease struct{ hosts, slow []string }

// watchLease decides the lease to send: the hosts whose status panes are
// open, then while the main window is open (`open`) the recent hosts
// (leaseHosts in all) — at the slow pace while Home does not show, so that
// their watches stay connected (regression: they ended as Home hid, and
// every host was dialed again as it showed); sent when it changed or every
// leaseEvery; with no host, an empty lease, sent once.
// Returns: whether to send, and the lease.
func watchLease(open, visible bool, recent []localapi.RecentDevice, panes []string, sent lease, at, now time.Time) (bool, lease) {
	l := lease{hosts: slices.Clone(panes)[:min(len(panes), leaseHosts)], slow: []string{}}
	if l.hosts == nil {
		l.hosts = []string{}
	}
	if open {
		for _, r := range recent {
			if len(l.hosts) == leaseHosts {
				break
			}
			if !slices.Contains(l.hosts, r.DeviceID) {
				l.hosts = append(l.hosts, r.DeviceID)
				if !visible {
					l.slow = append(l.slow, r.DeviceID)
				}
			}
		}
	}
	if len(l.hosts) == 0 {
		return len(sent.hosts) > 0, l
	}
	changed := !slices.Equal(l.hosts, sent.hosts) || !slices.Equal(l.slow, sent.slow)
	return changed || now.Sub(at) >= leaseEvery, l
}

// homeVisible reports whether Home shows: the main window is visible with
// Home's pane in the group shown, not under the Settings sheet (nor in
// protected mode).
func (a *App) homeVisible() bool {
	if runtime.GOOS == "android" {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.visible && a.mobile != nil && a.mobile.navTab == 0 && a.mobile.activeSession == ""
	}
	a.mu.Lock()
	if a.locked || a.suspended {
		a.mu.Unlock()
		return false
	}
	if a.trayPanelOpen && !a.protected() {
		a.mu.Unlock()
		return true
	}
	shown := a.visible && !a.settingsOpen && !a.protected()
	main := a.main
	a.mu.Unlock()
	if !shown || main == nil {
		return false
	}
	main.mu.Lock()
	defer main.mu.Unlock()
	return main.homeShownLocked()
}

// mainOpen reports whether the main window or the tray quick panel is open
// (not hidden without any panel), outside protected mode: Home's hosts stay
// watched, shown or not.
func (a *App) mainOpen() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.locked && !a.suspended && (a.visible || a.trayPanelOpen) && !a.protected()
}

// homeVisibilityChanged sends the watch lease at once as Home shows or
// hides.
func (a *App) homeVisibilityChanged() {
	a.mu.Lock()
	if shown := a.surfaceVisibleLocked(); a.statusUpdates != nil && shown != a.statusShown {
		a.statusShown = shown
		// A temporary panel can open and close again before the reader runs.
		// Retain the sleep withdrawal only if the reader hasn't taken it yet.
		pendingSleep := false
		for range cap(a.statusUpdates) {
			select {
			case old := <-a.statusUpdates:
				pendingSleep = pendingSleep || (!old && a.statusSuspended)
			default:
			}
		}
		if shown && pendingSleep {
			a.statusUpdates <- false
		}
		a.statusUpdates <- shown
		a.statusSuspended = pendingSleep
	}
	// The one-slot retry wakeup has no attached reader to notify of sleep.
	if a.suspended && cap(a.statusUpdates) > 1 {
		a.statusSuspended = true
	}
	if (!a.visible && !a.trayPanelOpen) || a.locked || a.suspended {
		if a.probeCancel != nil {
			a.probeCancel()
			a.probeCancel = nil
			a.probedAt = time.Time{}
		}
	}
	a.mu.Unlock()
	select {
	case a.watchWake <- struct{}{}:
	default:
	}
}

// syncWatch sends the watch lease when watchLease says so.
func (a *App) syncWatch() {
	open, visible := a.mainOpen(), a.homeVisible()
	a.mu.Lock()
	recent, panes := a.statusRecent(), a.statusHosts()
	sent, at := a.watch.sent, a.watch.at
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	send, l := watchLease(open, visible, recent, panes, sent, at, time.Now())
	if !send {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	defer cancel()
	_, err := client.Do(ctx, localapi.Request{Type: localapi.RequestWatchSet, Watch: &l.hosts, WatchSlow: &l.slow})
	if err != nil {
		return // an older engine watches nothing; asked again with the next lease
	}
	a.mu.Lock()
	if gen == a.engineGen {
		a.watch.sent, a.watch.at = l, time.Now()
	}
	a.mu.Unlock()
}

// watchLoop parks after releasing the final lease and wakes on visibility changes.
func (a *App) watchLoop() {
	var tick <-chan time.Time
	for {
		a.syncWatch()
		a.probeRoutes(time.Now())
		a.mu.Lock()
		watching := a.status != nil && len(a.status.Watching) > 0
		statusOpen := len(a.statusHosts()) > 0
		a.mu.Unlock()
		if watching && (a.homeVisible() || statusOpen) {
			a.bumpWatch()
		}
		tick = nil
		if statusOpen || a.mainOpen() {
			tick = time.After(time.Second)
		}
		select {
		case <-a.ctx.Done():
			return
		case <-a.watchWake:
		case <-tick:
		}
	}
}

// homeView is Home (doc/en-us/gui.md, "Home"): Connect to a device first,
// This device beside it (or below in a narrow pane), the privacy
// permissions macOS still lacks, then the devices.
func (a *App) homeView() {
	a.withEngineReady(func() {
		box := forms.CenteredColumn("home", homeMaxW).Style(style.Gap(gap))
		boxSize := box.Size()
		box.Children(func() {
			// Not measured yet (the first frame), as wide as a window most often
			// is: side by side, not a jump from one above the other.
			top := ui.Box().Key("home-top").Style(
				style.Width(style.Fill), style.Gap(homeTopGap),
				style.Columns(func() style.TrackList {
					w := boxSize.Get().Width
					if w == 0 || w >= homeTwoColumnsW {
						return style.Tracks(style.Fr(7), style.Fr(5))
					}
					return style.Repeat(1, style.Fr(1))
				}),
			)
			top.Children(func() {
				a.connectCard()
				a.thisDeviceCard()
			})
			a.permissionsCard()
			a.devicesSection()
		})
	})
}

// homeCard is a card of Home's grids: as wide as its cell, the theme's
// surface, rounded and outlined.
func homeCard(key string) ui.Element {
	return ui.Column().Key(key).Style(style.MinWidth(0), style.Padding(16, 18), style.Gap(10), style.Radius(cardRadius), style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(style.Palette.Border))
}

// statePill is a state in a pill of its colour: Online, Connected,
// Offline.
func statePill(text string, col style.Color) {
	ui.Text(text).Style(
		style.FontSize(sizeSmall),
		toneTextColor(col),
		style.SingleLine(true), style.NoShrink(true),
		style.MaxWidth(homeCardMinW/2), style.Padding(2, 8), style.Radius(chipRadius),
		style.Background(col.Alpha(0.12)),
	).Tooltip(text)
}

// thisDeviceCard is Home's This device: the networks' state, the Device ID
// with Copy, and the temporary password, masked, with Show, Copy and New
// password (or what stands in for it when only the permanent password, or
// neither, lets devices in); a warning when secrets are not kept, and Start
// over when the saved identity cannot be unlocked.
func (a *App) thisDeviceCard() {
	a.ensureSigs()
	homeCard("this-device").Children(func() {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.uiRev.Get()
			a.mu.Lock()
			if a.status == nil {
				a.mu.Unlock()
				return
			}
			st := *a.status
			startingOver := a.busy["start-over"]
			unlocking := a.busy["unlock"]
			a.mu.Unlock()
			word, col := a.networkState()
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(L.HomeThisDevice()).Style(style.FontWeight(style.Bold), style.Grow(1))
				statePill(word, col)
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Text(formatDeviceID(st.DeviceID)).Style(style.FontSize(deviceIDFontSize(st.DeviceID)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.NoWrap(true), style.MinWidth(0)).Selectable()
				iconButton("copy-id", rowCopy, L.ActionCopy(), func() {
					a.copyText(st.DeviceID)
					a.update(func() { a.setToast(L.Copied(), false) })
				}).Disabled(st.DeviceID == "")
			})
			ui.Divider()
			// With only the permanent password accepted, or neither, the
			// temporary one opens nothing and is not shown.
			switch {
			case st.PasswordMode == "none":
				ui.Text(L.HomePasswordsOff()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			case st.PasswordMode == "permanent" && st.PermanentPassword:
				ui.Text(L.HomePermanentOnly()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			case st.PasswordMode == "permanent":
				ui.Text(L.HomePermanentMissing()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning))
			default:
				a.passwordRow("")
			}
			// The NanoKVM USB plugged in here, once its devices are chosen.
			if k := st.Nanokvm; k != nil && k.Video != "" && k.Serial != "" {
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Icon(kindNanokvm).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
					ui.Text(L.ServiceNanokvm()).Style(style.Grow(1))
					ui.Button(L.ActionOpen()).Key("own-kvm").OnClick(func() {
						a.openOwnNanokvm()
					})
				})
			}
			if st.Persistence == "denied" {
				ui.Row().Style(style.Width(style.Fill), style.Gap(gap), style.Align(style.Center)).Children(func() {
					ui.Text(L.SecretsDenied()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning), style.Grow(1))
					ui.Button(L.ActionUnlock()).Key("unlock-secrets").Disabled(unlocking).OnClick(func() {
						a.unlockSecrets()
					})
				})
			} else if note := secretsNote(st.Persistence); note != "" && st.Persistence != "os-store" {
				ui.Text(note).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning))
			}
			if st.Persistence == "unreadable" {
				ui.Row().Style(style.Width(style.Fill), style.Gap(gap), style.Align(style.Center)).Children(func() {
					ui.Text(L.StartOverHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1))
					ui.Button(L.ActionStartOver()).Key("start-over").Disabled(startingOver).OnClick(func() {
						a.startOver()
					})
				})
			}
		})
	})
}

// passwordRow is the temporary password, masked, with Show (Hide), Copy
// and New password, its controls keyed with prefix (Home's This device and
// the tour's).
func (a *App) passwordRow(prefix string) {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		pw, show := a.password, a.showPassword && a.status != nil && a.passwordFor == a.status.PasswordSerial
		a.mu.Unlock()
		ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
			// Short of room it wraps, a word a line, rather than losing words.
			ui.Text(L.HomeTemporaryPassword()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Shrink(1))
			shown := strings.Repeat("•", 8)
			if show {
				shown = pw
			}
			// Native selection would bypass the Copy button's clipboard.mine acknowledgement.
			ui.Text(shown).Style(style.FontSize(sizeHeading), style.FontFeatures("tnum"), style.Margin(0, 0, 0, 8)).Unselectable()
			ui.Box().Style(style.Grow(1))
			icon, label := rowEye, L.ActionShow()
			if show {
				icon, label = rowEyeOff, L.ActionHide()
			}
			iconButton(prefix+"show-pw", icon, label, func() {
				if show {
					a.mu.Lock()
					a.showPassword = false
					a.mu.Unlock()
					a.bumpUI()
				} else {
					a.revealPassword(func(string) { a.update(func() { a.showPassword = true }) })
				}
			})
			iconButton(prefix+"copy-pw", rowCopy, L.ActionCopy(), func() {
				a.revealPassword(a.beginSecretCopy())
			})
			iconButton(prefix+"new-pw", rowRefresh, L.ActionNewPassword(), func() {
				go func() { _, _ = a.request(localapi.RequestPasswordRegenerate) }()
			})
		})
	})
}

// openAs are Open as's choices on Home, in its order: the desktop, SSH,
// Remote Desktop, VNC, NanoKVM USB.
var openAs = []string{"", serviceSSH, serviceRDP, serviceVNC, serviceNanokvm}

// connectCard is Home's Connect to a device: a Device ID or an address,
// Connect (Enter too), and what to open there (Open as). The password is
// asked for in the pane that opens when the device wants one.
func (a *App) connectCard() {
	a.ensureSigs()
	target := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.connect.target
	}, a.uiRev)
	asIdx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		return max(slices.Index(openAs, a.connect.as), 0)
	}, a.uiRev)
	kinds := []string{L.PaneDesktop(), L.ServiceSSH(), L.ServiceRDP(), L.ServiceVNC(), L.ServiceNanokvm()}
	asLabel := syncedSignal(func() string {
		return kinds[asIdx.Get()]
	})
	identifying := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.connect.identifying
	}
	isReady := func() bool {
		device, address := parseTarget(target.Get())
		a.statusRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.canSubmitLocked(device, address)
	}
	submit := func() {
		a.mu.Lock()
		f := a.connect
		device, address := parseTarget(target.Peek())
		ready := a.canSubmitLocked(device, address)
		a.mu.Unlock()
		if ready {
			a.connectAs(device, address, f.as, nil)
		}
	}

	homeCard("connect").Style(style.Gap(12)).Children(func() {
		ui.Text(L.SidebarNew()).Level(1).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.TextInput(target).Placeholder(L.ConnectPlaceholder()).OnSubmit(submit).Key("conn-id").Label(L.ConnectPlaceholder()).
				Style(style.Grow(1), style.MinWidth(0), style.FontFeatures("tnum")).Disabled(identifying).OnChange(func() {
				v := target.Peek()
				a.mu.Lock()
				a.connect.target = v
				a.mu.Unlock()
			})
			ui.PrimaryButton(L.ActionConnect()).Key("conn-go").Disabled(func() bool { return !isReady() }).OnClick(submit)
		})
		// Too narrow for its five segments (a pane beside another, a small
		// window), Open as is a menu.
		as := ui.Row().Key("conn-as-row").Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Wrap(true))
		asSize := as.Size()
		narrow := ui.NewMemo(func() bool {
			w := asSize.Get().Width
			return w > 0 && w < openAsSegmentsW
		})
		as.Children(func() {
			ui.Text(L.HomeOpenAs()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			ui.DynamicOn(narrow.Get, func(isNarrow bool) {
				if isNarrow {
					ui.Select(asLabel, kinds).Key("conn-as-sel").Style(style.Width(openAsMenuW)).Label(L.HomeOpenAs()).OnChange(func() {
						i := max(slices.Index(kinds, asLabel.Peek()), 0)
						asIdx.Set(i)
						a.mu.Lock()
						a.connect.as = openAs[i]
						a.mu.Unlock()
					})
				} else {
					ui.Segmented(asIdx, kinds...).Key("conn-as").OnChange(func() {
						i := asIdx.Peek()
						asLabel.Set(kinds[i])
						a.mu.Lock()
						a.connect.as = openAs[i]
						a.mu.Unlock()
					})
				}
			})
		})
		ui.Show(identifying, func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				busyMark(L.ConnectIdentifying(), busySize)
				ui.Text(L.ConnectIdentifying()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
		})
	})
}

// connectAs opens what Open as names on a device, by its Device ID or at an
// address (asked for its Device ID first): its desktop or one of its
// services. placed, when set, then gets the pane's tabKey (the + picker
// puts it beside another).
// Notes: call on the main thread; placed runs on it.
func (a *App) connectAs(device, address, as string, placed func(key string)) {
	open := func(device, address string) {
		key := device
		switch as {
		case serviceSSH, serviceRDP, serviceVNC, serviceNanokvm:
			key = a.openService(device, address, as)
		default:
			a.connectDevice(device, address, a.recentAbout(device))
		}
		if placed != nil {
			placed(key)
		}
	}
	if address != "" {
		a.identify(address, open)
		return
	}
	open(device, "")
}

// devicesSection is Home's devices: their title and how many, Others in my
// networks and All or Online beside it; the address and rename editors when
// open; a grid of cards of equal height, one per device, up to three side by
// side (homeColumnsFor); and, with Others in my networks on, the Kyokai
// devices the joined networks reach that this one never connected to.
func (a *App) devicesSection() {
	a.ensureSigs()
	filteredRows := func() ([]deviceRow, []deviceRow, map[string]localapi.NetworkDevice, map[string]routeContext, map[string]localapi.Watched, map[string]hostRings, Prefs, []localapi.NetworkState, *localapi.AssistantStatus, string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status == nil {
			return nil, nil, nil, nil, nil, nil, a.prefs, nil, nil, ""
		}
		rows := deviceRows(a.status, a.prefs)
		online := map[string]localapi.NetworkDevice{}
		now := time.Now()
		routeCtxs := make(map[string]routeContext, len(rows))
		for _, r := range rows {
			routeCtxs[r.id] = deviceRouteContext(a.status, r)
			if path, ok := routeCtxs[r.id].onlinePath(r, now); ok {
				online[r.id] = path
			}
		}
		watched := map[string]localapi.Watched{}
		for _, w := range a.status.Watching {
			watched[w.DeviceID] = w
		}
		rings := map[string]hostRings{}
		for id, r := range a.watch.rings {
			rings[id] = *r
		}
		p, onlyOnline := a.prefs, a.homeOnline
		nets, assist, self := a.status.Network.Networks, a.status.Assistant, a.status.DeviceID
		known := rows
		if onlyOnline {
			rows = slices.DeleteFunc(slices.Clone(rows), func(r deviceRow) bool {
				_, on := online[r.id]
				return !on
			})
		}
		return rows, known, online, routeCtxs, watched, rings, p, nets, assist, self
	}

	othersSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.prefs.OthersInNetworks
	}, a.prefsRev)
	filterSig := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.homeOnline {
			return 1
		}
		return 0
	}, a.uiRev)

	ui.Row().Key("devices-head").Style(style.Width(style.Fill), style.Wrap(true), style.Gap(10), style.Align(style.Center), style.Padding(14, 2, 0, 2)).Children(func() {
		ui.Text(L.HomeDevices()).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold))
		ui.Text(func() string {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.uiRev.Get()
			rows, _, _, _, _, _, _, _, _, _ := filteredRows()
			return strconv.Itoa(len(rows))
		}).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		ui.Box().Style(style.Grow(1))
		ui.Text(L.HomeOthersSwitch()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		ui.Switch(othersSig, "").Key("others-sw").Label(L.HomeOthersSwitch()).OnChange(func() {
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			p.OthersInNetworks = othersSig.Peek()
			a.setPrefs(p)
		})
		ui.Show(func() bool {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.status != nil && len(deviceRows(a.status, a.prefs)) != 0
		}, func() {
			ui.Segmented(filterSig, L.HomeFilterAll(), L.CardOnline()).Key("devices-filter").Label(L.HomeDevices()).OnChange(func() {
				a.mu.Lock()
				a.homeOnline = filterSig.Peek() == 1
				a.mu.Unlock()
				a.bumpUI()
			})
		})
	})

	ui.DynamicOn(func() string {
		a.uiRev.Get()
		a.mu.Lock()
		d := a.rename.device
		a.mu.Unlock()
		return d
	}, func(dev string) {
		if dev != "" {
			a.renameCard(dev)
		}
	})
	ui.DynamicOn(func() string {
		a.uiRev.Get()
		a.mu.Lock()
		d := a.routesEdit.device
		a.mu.Unlock()
		return d
	}, func(dev string) {
		if dev != "" {
			a.routesCard(dev)
		}
	})

	// The columns have fixed widths, from the room the box had in the last
	// frame: tracks that share the room would grow with their content.
	box := ui.Column().Key("devices-box").Style(style.Width(style.Fill))
	boxSize := box.Size()
	tracksFn := func() style.TrackList {
		w := boxSize.Get().Width
		cols := homeColumnsFor(w)
		cardW := max((w-gap*float32(cols-1))/float32(cols), homeCardMinW)
		return style.Repeat(cols, style.Fixed(cardW))
	}
	box.Children(func() {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.uiRev.Get()
			rows, known, online, routeCtxs, watched, rings, p, nets, assist, self := filteredRows()
			now := time.Now()
			if len(rows) == 0 {
				hint := L.HomeDevicesNone()
				if len(known) > 0 {
					hint = L.NoMatchingDevices()
				}
				ui.Text(hint).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
			} else {
				ui.Box().Key("devices").Style(style.Columns(tracksFn), style.Gap(gap)).Children(func() {
					for _, r := range rows {
						w, ok := watched[r.id]
						var wp *localapi.Watched
						if ok {
							wp = &w
						}
						_, on := online[r.id]
						ring := rings[r.id]
						a.deviceCard(r, routeCtxs[r.id], on, wp, &ring, now)
					}
				})
			}
			if p.OthersInNetworks {
				a.othersSection(networkOthersWithAssistant(nets, assist, known, self), tracksFn)
			}
		})
	})
}

// deviceCard is one device's card, as high as the others: its header
// (avatar, name, Device ID and system, its state, ⋯), how the network
// reaches it, four figures from its live status (a click opens its status
// in a pane) or why there are none, and its actions — Open while
// connected, else Connect, then its services and AI as icons.
func (a *App) deviceCard(r deviceRow, rc routeContext, online bool, w *localapi.Watched, rings *hostRings, now time.Time) {
	live := r.session != nil && (r.session.State == "connecting" || r.session.State == "confirming" || r.session.State == "reconnecting")
	connected := r.session != nil && r.session.State == "connected"
	tunnels := slices.Contains(r.features, "tunnel")
	fresh := statusNone
	var sample *localapi.SystemSample
	if w != nil {
		fresh = statusFreshness(w.ReceivedAt, now)
		if fresh != statusNone {
			sample = w.Sample
		}
	}
	a.mu.Lock()
	uses := a.prefs.Uses[r.id]
	a.mu.Unlock()
	actions := cardActions(sample, tunnels, uses)
	ui.Column().Key("device-"+r.id).Style(style.MinWidth(0), style.Height(homeCardH), style.Padding(14, 14, 14, 16), style.Gap(8), style.Radius(cardRadius), style.Background(style.Palette.
		Surface), style.BorderWidth(1), style.BorderColor(style.Palette.
		Border)).Children(func() {
		a.cardHeader(r, online, live, connected, menuServices(sample, r.features))
		a.cardPath(r, rc, live)
		ui.Dynamic(func() {
			a.watchRev.Get()
			a.mu.Lock()
			var cw *localapi.Watched
			if a.status != nil {
				for _, x := range a.status.Watching {
					if x.DeviceID == r.id {
						x := x
						cw = &x
						break
					}
				}
			}
			var cr hostRings
			if hr := a.watch.rings[r.id]; hr != nil {
				cr = *hr
			}
			a.mu.Unlock()
			cNow := a.nowTime()
			cFresh := statusNone
			if cw != nil {
				cFresh = statusFreshness(cw.ReceivedAt, cNow)
			}
			a.cardFigures(r, cw, &cr, cFresh, cNow)
		})
		ui.Box().Style(style.Grow(1))
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			var main ui.Element
			switch {
			case connected || live:
				main = ui.Button(L.ActionOpen()).Key("device-go-" + r.id)
			case online:
				main = ui.PrimaryButton(L.ActionConnect()).Key("device-go-" + r.id)
			default:
				main = ui.Button(L.ActionConnect()).Key("device-go-" + r.id)
			}
			main.Style(style.Grow(1)).OnClick(func() {
				a.connectDevice(r.id, "", r.about)
			})
			for _, act := range actions {
				icon, tip := serviceIcon(act), L.CardOpenService(serviceName(act))
				b := ui.ButtonBase().Key("device-"+act+"-"+r.id).Style(
					style.Width(homeActionW), style.Height(homeActionW), style.Radius(8),
					style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
					style.BorderWidth(1), style.BorderColor(style.Palette.Border),
					style.Hover(style.Background(style.Palette.SurfaceHover)),
				).Label(tip).Tooltip(tip)
				b.Children(func() { ui.Icon(icon).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted)) })
				b.OnClick(func() {
					a.runAction(r, act)
				})
			}
		})
	})
}

// serviceIcon is a service's icon: SSH, Remote Desktop or VNC.
func serviceIcon(service string) *ui.SVG {
	switch service {
	case serviceSSH:
		return kindSSH
	case serviceRDP:
		return kindRDP
	case serviceNanokvm:
		return kindNanokvm
	}
	return kindVNC
}

// cardActions are the actions a device card offers beside Connect: the
// services the host reports answering, each only when the saved password or
// key grants it without asking (what needs the host's user stays in the ⋯
// menu); the most used first, then Remote Desktop, SSH, VNC and NanoKVM USB.
// Inputs: s is the host's current sample (nil: none, so nothing); uses
// counts how often each action was used for this device.
func cardActions(s *localapi.SystemSample, tunnels bool, uses map[string]int) []string {
	if s == nil {
		return nil
	}
	perm := map[string]string{serviceRDP: localapi.PermUseRDP, serviceSSH: localapi.PermUseSSH, serviceVNC: localapi.PermUseVNC, serviceNanokvm: localapi.PermUseNanokvm}
	var out []string
	for _, act := range []string{serviceRDP, serviceSSH, serviceVNC, serviceNanokvm} {
		ready := tunnels && slices.Contains(s.Services, act)
		if act == serviceNanokvm {
			ready = s.Nanokvm
		}
		if ready && slices.Contains(s.Offers, perm[act]) {
			out = append(out, act)
		}
	}
	slices.SortStableFunc(out, func(x, y string) int { return uses[y] - uses[x] })
	return out
}

// runAction opens a device's service, and counts the use (cardActions
// orders by it).
func (a *App) runAction(r deviceRow, act string) {
	a.noteUse(r.id, act)
	a.openService(r.id, "", act)
}

// name is the device's name, or its Device ID when it gave none.
func (r deviceRow) name() string {
	if r.about.Name != "" {
		return r.about.Name
	}
	return formatDeviceID(r.id)
}

// cardHeader is a device card's top: avatar, name, Device ID and system,
// its state as a pill, and the ⋯ menu.
func (a *App) cardHeader(r deviceRow, online, live, connected bool, services []string) {
	ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center)).Children(func() {
		deviceAvatar(r.about)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(r.name()).Style(style.FontWeight(style.Bold), style.SingleLine(true))
			var sub []string
			if r.about.Name != "" {
				sub = append(sub, formatDeviceID(r.id))
			}
			if os := osName(r.about.OS); os != "" {
				sub = append(sub, os)
			}
			if len(sub) > 0 {
				ui.Text(strings.Join(sub, " · ")).Style(style.FontSize(sizeSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			}
		})
		text, col := L.CardOffline(), style.Palette.TextMuted
		switch {
		case connected:
			text, col = L.CardConnected(), style.Palette.Success
		case live:
			text, col = sessionState(*r.session, a.outdatedHelper()), style.Palette.Accent
		case online:
			text, col = L.CardOnline(), style.Palette.Success
		}
		statePill(text, col)
		a.deviceMenu(r, services)
	})
}

// osName is a system's name as people know it, from what a device reports
// ("macos"), or "" when it said nothing.
func osName(os string) string {
	switch strings.ToLower(os) {
	case "macos", "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	}
	return os
}

// figure is one of a device card's figures: a name, a value with its unit,
// and how full its bar is (0 to 1), in the metric's colour.
type figure struct {
	name, value, unit string
	fill              float32
	col               style.Color
}

// compactFigures are a card's four figures: the processor, the memory, the
// download rate (its bar against the last two minutes' highest) and the
// battery when there is one, else the graphics, else the free disk.
func compactFigures(s *localapi.SystemSample, r *hostRings) []figure {
	used, usedUnit := sizeParts(s.Memory.Used)
	rx, rxUnit := sizeParts(s.Net.RxBps)
	var peak float32
	for _, v := range r.rx.values() {
		peak = max(peak, v)
	}
	netFill := float32(0)
	if peak > 0 {
		netFill = min(float32(s.Net.RxBps)/peak, 1)
	}
	out := []figure{
		{L.StatusCPU(), percentText(s.CPU.Usage), "%", float32(s.CPU.Usage / 100), statusCPU},
		{L.StatusMemory(), used, usedUnit, float32(share(s.Memory) / 100), statusMemory},
		{L.StatusNetwork(), rx, rxUnit + "/s", netFill, statusNetwork},
	}
	switch {
	case s.Battery != nil:
		col := statusBattery
		if s.Battery.Percent <= 20 && !s.Battery.Charging {
			col = statusBatteryLow
		}
		out = append(out, figure{L.StatusBattery(), strconv.Itoa(s.Battery.Percent), "%", float32(s.Battery.Percent) / 100, col})
	case s.GPU != nil:
		out = append(out, figure{L.StatusGPU(), percentText(s.GPU.Usage), "%", float32(s.GPU.Usage / 100), statusGPU})
	default:
		free, freeUnit := sizeParts(s.Disk.Total - min(s.Disk.Used, s.Disk.Total))
		out = append(out, figure{L.StatusDisk(), free, freeUnit, float32(share(s.Disk) / 100), statusDisk})
	}
	for i := range out {
		out[i].fill = min(max(out[i].fill, 0), 1)
	}
	return out
}

// cardFigures are a device's live status on its card: four figures with a
// bar each, which open its status in a pane, dimmed with their age while
// stale; else the watch's state in words.
func (a *App) cardFigures(r deviceRow, w *localapi.Watched, rings *hostRings, fresh freshness, now time.Time) {
	if w == nil {
		return
	}
	if fresh == statusNone || w.Sample == nil {
		a.statusWords(w)
		return
	}
	b := ui.ButtonBase().Key("figures-"+r.id).Style(style.Width(style.Fill), style.Radius(6)).Label(L.StatusOpen()).Tooltip(L.StatusOpen())
	if fresh == statusDim {
		b.Style(style.Opacity(0.5))
	}
	b.Children(func() {
		ui.Box().Key("figures-grid-"+r.id).Style(style.Columns(style.Repeat(4, style.Fr(1))), style.Gap(10), style.Width(style.Fill)).Children(func() {
			for _, f := range compactFigures(w.Sample, rings) {
				ui.Column().Style(style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(f.name).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					ui.Row().Style(style.Gap(3), style.Align(style.End), style.MinWidth(0)).Children(func() {
						ui.Text(f.value).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.SingleLine(true))
						ui.Text(f.unit).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
					ui.Box().Style(style.Height(3), style.Radius(2), style.Margin(3, 0, 0, 0), style.Background(style.Palette.SurfaceHover)).Children(func() {
						ui.Box().Style(style.Height(3), style.Width(style.Percent(f.fill*100)), style.Radius(2), style.Background(f.col))
					})
				})
			}
		})
	})
	b.OnClick(func() {
		a.openStatus(r.id)
	})
	if fresh == statusDim {
		age := int(now.Sub(time.UnixMilli(w.ReceivedAt)).Seconds())
		ui.Text(L.StatusUpdatedAgo(strconv.Itoa(age))).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	}
}

// networkOther is a Kyokai device a joined network reaches that this one
// never connected to: its Device ID, the network's name, and how it is
// reached.
type networkOther struct {
	id      string
	network string
	path    localapi.NetworkDevice
}

// networkOthersWithAssistant merges undiscovered peers from joined Kyokai
// networks with Kyokai-capable peers visible through EasyTier MyGo's App
// Network Assistant (shared networks + peers) and Channel 3 LAN mDNS.
func networkOthersWithAssistant(nets []localapi.NetworkState, assist *localapi.AssistantStatus, known []deviceRow, self string) []networkOther {
	best := map[string]networkOther{}
	for _, o := range networkOthers(nets, known, self) {
		best[o.id] = o
	}
	isKnown := func(id, legacy string) bool {
		return slices.ContainsFunc(known, func(r deviceRow) bool {
			return r.id == id || (legacy != "" && (r.id == legacy || r.legacyID == legacy))
		})
	}
	addCand := func(nd localapi.NetworkDevice, netLabel string) {
		if nd.DeviceID == "" || nd.DeviceID == self || isKnown(nd.DeviceID, nd.LegacyID) {
			return
		}
		o, seen := best[nd.DeviceID]
		better := !seen || o.path.Path != "direct" || (nd.LatencyMS > 0 && (o.path.LatencyMS <= 0 || nd.LatencyMS < o.path.LatencyMS))
		if better {
			best[nd.DeviceID] = networkOther{id: nd.DeviceID, network: netLabel, path: nd}
		}
	}
	if assist != nil {
		if assist.Enabled && assist.Connected {
			for _, sn := range assist.SharedNetworks {
				if !sn.Connected {
					continue
				}
				netLabel := strings.TrimSpace(sn.Name)
				if netLabel == "" {
					netLabel = routeSourceLabel("assistant", sn.Kind)
				}
				for _, dev := range sn.Devices {
					addCand(dev, netLabel)
				}
			}
			for _, peer := range assist.Peers {
				if !assistantCandidate(peer) || peer.NodeID == "" && peer.LegacyID == "" {
					continue
				}
				kind := ""
				if len(peer.NetworkKinds) > 0 {
					kind = peer.NetworkKinds[0]
				}
				nd := localapi.NetworkDevice{
					DeviceID:      peer.NodeID,
					LegacyID:      peer.LegacyID,
					AssistantPath: &localapi.ChannelPath{Verified: peer.Verified, NetworkKind: kind},
					Source:        "assistant",
					NetworkKind:   kind,
					Name:          peer.DisplayName,
				}
				if nd.DeviceID == "" {
					nd.DeviceID = peer.LegacyID
				}
				addCand(nd, routeSourceLabel("assistant", kind))
			}
		}
		for _, dev := range assist.LANDevices {
			addCand(dev, L.RouteLAN())
		}
	}
	out := slices.Collect(maps.Values(best))
	slices.SortFunc(out, func(x, y networkOther) int { return strings.Compare(x.id, y.id) })
	return out
}

// networkOthers are the Kyokai devices the joined networks reach that are
// not on Home (known) and not this device, each once with its best way:
// direct before relayed, then the lowest latency; by Device ID.
func networkOthers(nets []localapi.NetworkState, known []deviceRow, self string) []networkOther {
	best := map[string]networkOther{}
	for _, n := range nets {
		if !n.Joined || n.State != "online" {
			continue
		}
		for _, d := range n.Devices {
			if d.DeviceID == self || slices.ContainsFunc(known, func(r deviceRow) bool { return r.id == d.DeviceID }) {
				continue
			}
			o, seen := best[d.DeviceID]
			better := !seen || d.Path == "direct" && o.path.Path != "direct" ||
				d.Path == o.path.Path && d.LatencyMS < o.path.LatencyMS
			if better {
				best[d.DeviceID] = networkOther{id: d.DeviceID, network: n.Label, path: d}
			}
		}
	}
	out := slices.Collect(maps.Values(best))
	slices.SortFunc(out, func(x, y networkOther) int { return strings.Compare(x.id, y.id) })
	return out
}

// othersSection is Home's Kyokai devices in the joined networks that this
// one never connected to (Others in my networks): their title and how
// many, then dashed cards in the devices' columns — the name the device
// shows in its networks, if it does, beside its Device ID, the network
// and how it reaches the device, and Connect.
func (a *App) othersSection(others []networkOther, tracks func() style.TrackList) {
	ui.Row().Key("others-head").Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Padding(10, 2, 0, 2)).Children(func() {
		ui.Text(L.HomeOthersTitle()).Style(style.FontWeight(style.Bold))
		ui.Text(L.HomeOthersNote(len(others))).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	})
	if len(others) == 0 {
		ui.Text(L.HomeOthersNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(0, 2))
		return
	}
	ui.Box().Key("others").Style(style.Columns(tracks), style.Gap(gap)).Children(func() {
		for _, o := range others {
			dot, path := style.Palette.Success, L.PathDirect()
			if o.path.Path != "direct" {
				dot, path = style.Palette.Warning, L.PathRelay()
			}
			note := o.network + " · " + path + " · " + L.LatencyMS(o.path.LatencyMS)
			if o.path.Source == "assistant" || o.path.Source == "lan" {
				note, dot = o.network, style.Palette.TextMuted
				if o.path.AssistantPath != nil && o.path.AssistantPath.Verified {
					dot = style.Palette.Success
				}
			}
			ui.Row().Key("other-"+o.id).Style(style.MinWidth(0), style.Height(homeOtherH), style.Padding(0, 10, 0, 12), style.Gap(10), style.Align(style.Center), style.Radius(cardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.
				Border), style.BorderStyle(style.Dashed)).Children(func() {
				ui.Box().Style(style.Width(30), style.Height(30), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(tileBgColor)).Children(func() {
					ui.Icon(kindDesktop).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(deviceTitle(localapi.About{Name: o.path.Name}, o.id)).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.SingleLine(true), style.MinWidth(0))
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.MinWidth(0)).Children(func() {
						ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.NoShrink(true), style.Radius(onlineDot/2), style.Background(dot))
						ui.Text(note).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.MinWidth(0))
					})
				})
				ui.Button(L.ActionConnect()).Key("other-go-" + o.id).OnClick(func() {
					a.connectDevice(o.id, "", localapi.About{Name: o.path.Name})
				})
			})
		}
	})
}

// menuServices are the services a device card's ⋯ menu opens, Remote
// Desktop, SSH, VNC, then NanoKVM USB: with a current status, those the
// host says answer and the NanoKVM it offers (granted without asking or
// not: the menu may ask the host's user); without one, what the host's
// version does (`tunnel`, `nanokvm`).
func menuServices(s *localapi.SystemSample, features []string) []string {
	var out []string
	for _, svc := range []string{serviceRDP, serviceSSH, serviceVNC} {
		if s != nil && slices.Contains(s.Services, svc) || s == nil && slices.Contains(features, "tunnel") {
			out = append(out, svc)
		}
	}
	if s != nil && s.Nanokvm || s == nil && slices.Contains(features, "nanokvm") {
		out = append(out, serviceNanokvm)
	}
	return out
}

// deviceMenu is a device card's ⋯ menu: Connect, the services it opens
// (menuServices), then the device's own entries.
func (a *App) deviceMenu(r deviceRow, services []string) {
	keyChanged := r.session != nil && r.session.State == "failed" && string(r.session.Failure) == `"key-changed"`
	more := iconButtonBase("device-menu-"+r.id, rowMore, L.ActionMore())
	more.Menu(func(m *ui.Menu) {
		m.Item(L.ActionConnect()).OnClick(func() {
			a.connectDevice(r.id, "", r.about)
		})
		for _, s := range services {
			m.Item(L.CardOpenService(serviceName(s))).OnClick(func() {
				a.runAction(r, s)
			})
		}
		m.Submenu(L.ProfilesMenu(), func(sm *ui.Menu) {
			a.fillDeviceProfileSubmenu(sm, r.id)
		})
		m.Separator()
		m.Item(L.ActionRename()).OnClick(func() {
			a.mu.Lock()
			a.rename = renameForm{device: r.id, name: a.prefs.Aliases[r.id]}
			a.mu.Unlock()
			a.bumpUI()
		})
		m.Item(L.RouteAddresses()).OnClick(func() {
			a.mu.Lock()
			a.routesEdit = routesForm{device: r.id}
			a.mu.Unlock()
			a.bumpUI()
		})
		m.Item(L.CardSaved()).OnClick(func() {
			a.openSettings(pageSecurity)
			a.homeVisibilityChanged()
		})
		if keyChanged {
			m.Item(L.ActionForgetIdentity()).OnClick(func() {
				device := r.id
				go func() { _, _ = a.requestWith(localapi.Request{Type: localapi.RequestHostForget, DeviceID: device}) }()
			})
		}
		m.Item(L.ActionRemove()).OnClick(func() {
			a.removeDevice(r.id)
		})
	})
}

// cardPath is how a device is reached: the route in use while connected,
// else the one chosen by hand or the one Auto would take now (EasyTier MyGo,
// direct or relayed through the Kyokai network, or an address, with its
// latency), or when it was last connected. It opens the route menu (`routeMenu`).
func (a *App) cardPath(r deviceRow, rc routeContext, live bool) {
	views := routeViews(r, rc)
	dot, text := style.Palette.TextMuted.Alpha(0.5), L.CardNotOnNetwork()
	pick, ok := bestRoute(views)
	if r.prefer != "" {
		i := slices.IndexFunc(views, func(v routeView) bool { return routePreferMatches(r.prefer, v) })
		pick, ok = routeView{}, i >= 0
		if ok {
			pick = views[i]
		}
	}
	actual := sessionRouteLabel(r.session)
	switch {
	case actual != "":
		dot, text = style.Palette.Success, actual
	case ok && pick.answers:
		dot, text = style.Palette.Success, routeText(pick)
		if pick.source == "kyokai" && !pick.direct {
			dot = style.Palette.Warning
		}
	case rc.lan && r.prefer == "":
		text = L.RouteLAN()
	case rc.assistantOnline && r.prefer == "":
		text = routeSourceLabel("assistant", rc.assistantPath.NetworkKind)
	case ok && (pick.address != "" || r.prefer != ""):
		text = routeText(pick)
	case r.last != 0:
		text = L.DeviceLast(time.Unix(r.last, 0).Local().Format("2006-01-02 15:04"))
	}
	if r.prefer != "" && actual == "" {
		text = L.RouteFixed(text)
	}
	if r.session != nil && r.session.State == "failed" {
		dot, text = style.Palette.Danger, failureText(*r.session, helperGap{})
	}
	b := ui.ButtonBase().Key("device-route-"+r.id).Style(style.Width(style.Fill), style.Radius(6)).Label(L.RouteChoose()).Tooltip(text)
	b.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
			if live {
				busyMark(text, busySize)
			} else {
				ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(dot))
			}
			ui.Text(text).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
			ui.Text("▾").Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
	})
	if len(r.features) > 0 || len(r.routes) > 0 || r.last != 0 {
		b.Menu(func(m *ui.Menu) { a.routeMenu(m, r, views) })
	}
}

// statusWords says in words why a host's status does not show: getting
// it, no saved password or key, an older Kyokai, refused, or how old the
// last one is.
func (a *App) statusWords(w *localapi.Watched) {
	if w == nil {
		return
	}
	text := ""
	switch w.State {
	case "connecting":
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			busyMark(L.StatusGetting(), busySize)
			ui.Text(L.StatusGetting()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		return
	case "no-credential":
		text = L.StatusNoCredential()
	case "unsupported":
		text = L.StatusUnsupported()
	case "refused":
		text = L.StatusRefused()
	}
	if text == "" && w.ReceivedAt != 0 {
		text = L.StatusFrom(time.UnixMilli(w.ReceivedAt).Local().Format("15:04"))
	}
	if text != "" {
		ui.Text(text).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	}
}

// bytesText writes a size in bytes, one decimal below ten: "8.1 GB", "470 GB".
func bytesText(n uint64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1000 && i < len(units)-1 {
		v, i = v/1000, i+1
	}
	if i == 0 {
		return strconv.FormatUint(n, 10) + " B"
	}
	prec := 1
	if v >= 10 {
		prec = 0
	}
	return strconv.FormatFloat(v, 'f', prec, 64) + " " + units[i]
}

// rate writes bytes per second: "1.2 MB/s".
func rate(bps uint64) string { return bytesText(bps) + "/s" }

// uptime writes how long a host is up: "3 d 4 h", "5 h 12 min", "7 min".
func uptime(s uint64) string {
	d, h, m := s/86400, s/3600%24, s/60%60
	switch {
	case d > 0:
		return fmt.Sprintf("%d d %d h", d, h)
	case h > 0:
		return fmt.Sprintf("%d h %d min", h, m)
	}
	return fmt.Sprintf("%d min", m)
}
