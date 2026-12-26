package gui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// How often Home looks at the addresses of the devices it shows, and the
// most it looks at once (doc/en-us/networking.md, "Routes").
const (
	probeEvery  = 60 * time.Second
	probeHosts  = 16
	routeFailed = 2 // failed dials in a row after which a route ranks last
	slowKBPS    = 8000
)

// Route preference values stored in KnownHost.prefer and sent via routes.set.
const (
	preferNetwork   = "network"   // legacy alias naming Kyokai Network
	preferKyokai    = "kyokai"    // built-in Kyokai Network
	preferAssistant = "assistant" // EasyTier MyGo App Network Assistant
)

// routeContext carries a device's independent virtual-network availability and
// reachability across EasyTier MyGo App Network Assistant and Kyokai's built-in
// EasyTier networks.
type routeContext struct {
	assistantAvailable bool
	assistantOnline    bool
	assistantPath      localapi.ChannelPath

	kyokaiAvailable bool
	kyokaiOnline    bool
	kyokaiDelegated bool
	kyokaiPath      localapi.ChannelPath
}

// isPreferKyokai reports whether prefer selects Kyokai's built-in network
// (explicit "kyokai" or legacy "network").
func isPreferKyokai(prefer string) bool {
	return prefer == preferKyokai || prefer == preferNetwork
}

// routePreferMatches reports whether a host's saved prefer setting selects v.
func routePreferMatches(prefer string, v routeView) bool {
	if prefer == "" {
		return false
	}
	if v.prefer == prefer {
		return true
	}
	return prefer == preferNetwork && v.prefer == preferKyokai
}

// routeChosenLabel returns the plain-language label for the currently selected
// route preference in the Addresses card header button.
func routeChosenLabel(prefer string) string {
	switch prefer {
	case "":
		return L.RouteAuto()
	case preferAssistant:
		return L.RouteAssistant()
	case preferKyokai, preferNetwork:
		return L.RouteNetwork()
	default:
		return prefer
	}
}

// deviceMatchesRow reports whether a discovered NetworkDevice matches row r by
// either canonical 16-hex NodeID or retained 9-digit legacy ID.
func deviceMatchesRow(d localapi.NetworkDevice, r deviceRow) bool {
	if d.DeviceID == r.id {
		return true
	}
	if r.legacyID != "" && (d.DeviceID == r.legacyID || d.LegacyID == r.legacyID) {
		return true
	}
	return d.LegacyID != "" && d.LegacyID == r.id
}

// assistantPeerMatchesRow reports whether an AssistantPeer matches row r by
// either canonical 16-hex NodeID or retained 9-digit legacy ID.
func assistantPeerMatchesRow(p localapi.AssistantPeer, r deviceRow) bool {
	if p.NodeID != "" && p.NodeID == r.id {
		return true
	}
	if r.legacyID != "" && (p.LegacyID == r.legacyID || p.NodeID == r.legacyID) {
		return true
	}
	return p.LegacyID != "" && p.LegacyID == r.id
}

// mergeChannelPath updates cur with cand when cand is unset, direct over relay,
// or has lower positive latency.
func mergeChannelPath(cur *localapi.ChannelPath, have *bool, cand localapi.ChannelPath) {
	if !*have {
		*cur = cand
		*have = true
		return
	}
	curDirect := cur.Path == "direct"
	candDirect := cand.Path == "direct"
	if (candDirect && !curDirect) ||
		(candDirect == curDirect && cand.LatencyMS > 0 && (cur.LatencyMS <= 0 || cand.LatencyMS < cur.LatencyMS)) {
		if cand.NetworkKind == "" {
			cand.NetworkKind = cur.NetworkKind
		}
		*cur = cand
	} else if cur.NetworkKind == "" && cand.NetworkKind != "" {
		cur.NetworkKind = cand.NetworkKind
	}
}

// deviceRouteContext builds the independent Assistant and Kyokai Network route
// availability and reachability state for device r from st.
func deviceRouteContext(st *localapi.Status, r deviceRow) routeContext {
	if st == nil {
		return routeContext{}
	}
	var rc routeContext

	joined, delegated := 0, 0
	for _, n := range st.Network.Networks {
		rc.kyokaiAvailable = true
		if n.Joined {
			joined++
			if n.DelegatedToAssistant || n.PausedByAssistant || n.State == "paused" {
				delegated++
			}
		}
		if n.Joined && n.State == "online" {
			for _, d := range n.Devices {
				if !deviceMatchesRow(d, r) {
					continue
				}
				mergeChannelPath(&rc.kyokaiPath, &rc.kyokaiOnline, localapi.ChannelPath{
					Path:      d.Path,
					LatencyMS: d.LatencyMS,
					LAN:       d.LAN,
				})
			}
		}
	}

	for _, d := range st.Network.Devices {
		if !deviceMatchesRow(d, r) {
			continue
		}
		if d.KyokaiPath != nil {
			mergeChannelPath(&rc.kyokaiPath, &rc.kyokaiOnline, *d.KyokaiPath)
			rc.kyokaiAvailable = true
		} else if d.Source != "assistant" {
			mergeChannelPath(&rc.kyokaiPath, &rc.kyokaiOnline, localapi.ChannelPath{
				Path:      d.Path,
				LatencyMS: d.LatencyMS,
				LAN:       d.LAN,
			})
			rc.kyokaiAvailable = true
		}
		if d.AssistantPath != nil {
			mergeChannelPath(&rc.assistantPath, &rc.assistantOnline, *d.AssistantPath)
			rc.assistantAvailable = true
		} else if d.Source == "assistant" {
			mergeChannelPath(&rc.assistantPath, &rc.assistantOnline, localapi.ChannelPath{
				Path:        d.Path,
				LatencyMS:   d.LatencyMS,
				NetworkKind: d.NetworkKind,
			})
			rc.assistantAvailable = true
		}
	}

	if assistantOnline(st.Assistant) {
		rc.assistantAvailable = true
		for _, p := range st.Assistant.Peers {
			if !p.HasKyokai || !assistantPeerMatchesRow(p, r) {
				continue
			}
			kind := ""
			if len(p.NetworkKinds) > 0 {
				kind = p.NetworkKinds[0]
			}
			mergeChannelPath(&rc.assistantPath, &rc.assistantOnline, localapi.ChannelPath{
				Path:        "direct",
				LatencyMS:   p.RTTMS,
				NetworkKind: kind,
			})
		}
	}

	if !rc.kyokaiAvailable && (st.Network.State == "online" || st.Network.State == "connecting") && !assistantOnline(st.Assistant) {
		rc.kyokaiAvailable = true
	}
	if !rc.kyokaiOnline && joined > 0 && delegated == joined {
		rc.kyokaiDelegated = true
	}
	return rc
}

// routeView is one selectable route to a device as the interface shows it:
// EasyTier MyGo ("assistant"), Kyokai Network ("kyokai"), or a manual address,
// with its live latency, delegation status, and whether it currently answers.
type routeView struct {
	// prefer is the exact KnownHost.prefer value selecting this route:
	// preferAssistant, preferKyokai, or a saved manual address.
	prefer  string
	address string
	// source is "kyokai" (Kyokai embedded EasyTier), "assistant" (EasyTier MyGo),
	// or a manual route's optional provenance.
	source      string
	networkKind string
	// delegated is true on the Kyokai Network option when all joined built-in
	// profiles are paused locally because EasyTier MyGo manages them.
	delegated bool
	// rttMS is its latency now; -1 unknown.
	rttMS int
	// answers: the virtual channel currently reaches the device, or the address
	// answered as the device (an address not looked at yet counts as answering).
	answers bool
	// state is the latest look's state for an address ("" not looked at).
	state  string
	direct bool
	stats  localapi.RouteStats
}

// isAuto reports whether v is a peer-shared direct address synced
// automatically after authentication (as opposed to a user-added manual route).
func (v routeView) isAuto() bool {
	return v.address != "" && v.source == "auto"
}

// routeSourceLabel returns the plain-language transport label for a route's
// source ("assistant", "assistant-easytier", "assistant-tailscale", or Kyokai).
func routeSourceLabel(source, networkKind string) string {
	switch source {
	case "assistant-tailscale":
		return L.RouteAssistantTailscale()
	case "assistant-easytier":
		return L.RouteAssistantEasyTier()
	case "assistant":
		switch strings.ToLower(networkKind) {
		case "tailscale":
			return L.RouteAssistantTailscale()
		case "easytier":
			return L.RouteAssistantEasyTier()
		default:
			return L.RouteAssistant()
		}
	default:
		return L.RouteNetwork()
	}
}

// networkPathNote formats a discovered network device's path, latency, and
// EasyTier MyGo / LAN provenance.
func networkPathNote(d localapi.NetworkDevice) string {
	way := L.PathRelay()
	if d.Path == "direct" {
		way = L.PathDirect()
	}
	parts := make([]string, 0, 3)
	switch d.Source {
	case "assistant":
		parts = append(parts, routeSourceLabel(d.Source, d.NetworkKind))
	case "lan":
		parts = append(parts, L.RouteLAN())
	}
	parts = append(parts, way)
	if d.LatencyMS > 0 || (d.LatencyMS == 0 && d.Source != "assistant" && d.Source != "lan") {
		parts = append(parts, L.LatencyMS(d.LatencyMS))
	}
	return strings.Join(parts, " · ")
}

// routeViews builds a device's parallel route choices: EasyTier MyGo (when
// Assistant is connected, discovered this device, or pinned), Kyokai Network
// (when any built-in Kyokai profile exists, discovered this device, or pinned),
// followed by manual saved addresses in the order they were added.
func routeViews(r deviceRow, rc routeContext) []routeView {
	var out []routeView
	if rc.assistantAvailable || rc.assistantOnline || r.prefer == preferAssistant {
		v := routeView{
			prefer:      preferAssistant,
			source:      "assistant",
			networkKind: rc.assistantPath.NetworkKind,
			rttMS:       -1,
			answers:     rc.assistantOnline,
			direct:      rc.assistantPath.Path == "direct",
			stats:       r.assistantRoute,
		}
		if rc.assistantOnline {
			v.rttMS = rc.assistantPath.LatencyMS
		}
		out = append(out, v)
	}
	if rc.kyokaiAvailable || rc.kyokaiOnline || isPreferKyokai(r.prefer) {
		v := routeView{
			prefer:    preferKyokai,
			source:    "kyokai",
			delegated: rc.kyokaiDelegated,
			rttMS:     -1,
			answers:   rc.kyokaiOnline,
			direct:    rc.kyokaiPath.Path == "direct",
			stats:     r.netRoute,
		}
		if rc.kyokaiOnline {
			v.rttMS = rc.kyokaiPath.LatencyMS
		}
		out = append(out, v)
	}
	for _, rt := range r.routes {
		v := routeView{
			prefer:  rt.Address,
			address: rt.Address,
			source:  rt.Source,
			rttMS:   -1,
			answers: true,
			direct:  true,
			stats:   rt.RouteStats,
		}
		if p := rt.Probe; p != nil {
			v.state, v.answers = p.State, p.State == "ok"
			if p.RTTMS != nil && v.answers {
				v.rttMS = *p.RTTMS
			}
		}
		out = append(out, v)
	}
	return out
}

// bestRoute is the route Auto would take now, as the engine ranks them
// (`rank_routes`): those that answer, not failing, not remembered slow, by
// latency (unknown last), direct before relayed.
// Returns: false when there is no route at all.
func bestRoute(views []routeView) (routeView, bool) {
	if len(views) == 0 {
		return routeView{}, false
	}
	best := 0
	for _, v := range views {
		best = max(best, v.stats.KBPS)
	}
	key := func(v routeView) [5]int {
		b := func(x bool) int {
			if x {
				return 1
			}
			return 0
		}
		rtt := v.rttMS
		if rtt < 0 {
			rtt = 1 << 30
		}
		slow := v.stats.KBPS != 0 && v.stats.KBPS < slowKBPS && v.stats.KBPS < best/2
		return [5]int{b(!v.answers), b(v.stats.Fails >= routeFailed), b(slow), rtt, b(!v.direct)}
	}
	sorted := slices.Clone(views)
	slices.SortStableFunc(sorted, func(x, y routeView) int { kx, ky := key(x), key(y); return slices.Compare(kx[:], ky[:]) })
	return sorted[0], true
}

// routeText words a route for the card's path line and summaries:
// "Direct · 12 ms", "Relayed · 231 ms", "EasyTier MyGo (Tailscale) · Direct · 8 ms",
// "Kyokai network · managed by EasyTier MyGo", "192.168.1.20 · 2 ms", or why it
// does not answer.
func routeText(v routeView) string {
	name := v.address
	if v.address == "" {
		name = routeSourceLabel(v.source, v.networkKind)
		if v.answers {
			way := L.PathRelay()
			if v.direct {
				way = L.PathDirect()
			}
			if v.source == "assistant" {
				name += " · " + way
			} else {
				name = way
			}
		}
	} else if strings.HasPrefix(v.source, "assistant") {
		name = routeSourceLabel(v.source, v.networkKind) + " · " + v.address
	}
	switch {
	case v.address != "" && v.state == "unreachable":
		return name + " · " + L.RouteNotAnswering()
	case v.state == "other-device":
		return name + " · " + L.RouteOtherDevice()
	case v.state == "incompatible" || v.state == "broken":
		return name + " · " + L.RouteNotKyokai()
	case v.address == "" && !v.answers && v.delegated:
		return name + " · " + L.RouteDelegated()
	case v.address == "" && !v.answers:
		return name + " · " + L.RouteNotAnswering()
	case v.rttMS >= 0:
		return name + " · " + strconv.Itoa(v.rttMS) + " ms"
	}
	return name
}

// routeOptionLabel formats a single-line route option label for route menus and
// the Desktop Addresses card, always naming Kyokai Network or EasyTier MyGo.
func routeOptionLabel(v routeView) string {
	if v.address == "" && v.source != "assistant" && v.answers {
		return L.RouteNetwork() + " · " + routeText(v)
	}
	return routeText(v)
}

// routeMobileSubLabel formats the secondary detail line under a route radio
// option in Android's Device Detail Paths card without repeating the title.
func routeMobileSubLabel(v routeView) string {
	if v.address != "" {
		return routeText(v)
	}
	if v.answers {
		way := L.MobilePathRelay()
		if v.direct {
			way = L.MobilePathDirect()
		}
		if v.rttMS >= 0 {
			return way + " · " + strconv.Itoa(v.rttMS) + " ms"
		}
		return way
	}
	if v.delegated {
		return L.RouteDelegated()
	}
	return L.RouteNotAnswering()
}

// routeMenu is the route choice of a device: Auto, EasyTier MyGo, Kyokai
// Network, each saved manual address with its latency now, and Addresses….
func (a *App) routeMenu(m *ui.Menu, r deviceRow, views []routeView) {
	m.Item(L.RouteAuto()).Checked(r.prefer == "").OnClick(func() {
		go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr("")})
	})
	for _, v := range views {
		want := v.prefer
		m.Item(routeOptionLabel(v)).Checked(routePreferMatches(r.prefer, v)).OnClick(func() {
			go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr(want)})
		})
	}
	m.Separator()
	m.Item(L.RouteAddresses()).OnClick(func() {
		a.mu.Lock()
		a.routesEdit = routesForm{device: r.id}
		a.mu.Unlock()
		a.bumpUI()
	})
}

func ptr[T any](v T) *T { return &v }

// setRoutes changes a known host's routes in the engine, and says why not.
// Notes: runs off the main thread; the status brings the change back.
func (a *App) setRoutes(change localapi.RoutesChange) bool {
	_, err := a.requestWith(localapi.Request{Type: localapi.RequestRoutesSet, Routes: &change})
	if err != nil {
		a.update(func() { a.setToast(L.RoutesFailed(), true) })
		return false
	}
	return true
}

// routesForm is the Addresses editor of one device on Home: the address
// being typed.
type routesForm struct {
	device string
	add    string
}

// routesCard edits a device's routes, a card of Home's over its devices:
// the device's avatar, what routes are and the route chosen; every route
// with its latency now, when it was last used and the bitrate it settled
// on, Remove for an address, a line between each; a field to add one
// (Enter adds it), and Done.
func (a *App) routesCard(device string) {
	a.ensureSigs()
	read := func() (row deviceRow, views []routeView) {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.status == nil {
			return
		}
		for _, r := range deviceRows(a.status, a.prefs) {
			if r.id == device {
				row = r
			}
		}
		views = routeViews(row, deviceRouteContext(a.status, row))
		return
	}
	initialRow, _ := read()
	if initialRow.id == "" {
		return
	}
	closeCard := func() {
		a.mu.Lock()
		a.routesEdit = routesForm{}
		a.mu.Unlock()
		a.bumpUI()
	}
	addSig := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.routesEdit.device == device {
			return a.routesEdit.add
		}
		return ""
	}, a.uiRev)
	submitAdd := func() {
		add := strings.TrimSpace(addSig.Peek())
		if add == "" {
			return
		}
		a.mu.Lock()
		a.routesEdit.add = ""
		a.mu.Unlock()
		addSig.Set("")
		go a.setRoutes(localapi.RoutesChange{DeviceID: device, Add: add})
	}
	homeCard("routes-" + device).Style(style.Width(style.Fill)).Children(func() {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.prefsRev.Get()
			row, views := read()
			if row.id == "" {
				return
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
				deviceAvatar(row.about)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(L.RoutesTitle(row.name())).Style(style.FontWeight(600))
					ui.Text(L.RoutesHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				})
				chosen := routeChosenLabel(row.prefer)
				ui.Button(L.RouteChosen(chosen)).Key("routes-choice").Menu(func(m *ui.Menu) { a.routeMenu(m, row, views) })
			})
			for _, v := range views {
				ui.Divider()
				ui.Row().Key("route-"+v.prefer).Style(style.Width(style.Fill), style.MinHeight(routeRowH), style.Gap(gap), style.Align(style.Center)).Children(func() {
					dot := style.Palette.Success
					if !v.answers {
						dot = style.Palette.TextMuted.Alpha(0.5)
					}
					ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(dot))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(routeOptionLabel(v)).Style(style.SingleLine(true), style.FontFeatures("tnum"))
						sub := routeHistory(v.stats)
						if v.delegated {
							sub = L.NetworkDelegatedAbout()
						}
						ui.Text(sub).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
					if v.isAuto() {
						ui.Text(L.RouteSharedByDevice()).Style(
							style.FontSize(sizeSmall),
							style.TextColor(style.Palette.TextMuted),
							style.SingleLine(true), style.NoShrink(true),
							style.Padding(2, 8), style.Radius(chipRadius),
							style.Background(style.Palette.TextMuted.Alpha(0.12)),
						)
					} else if v.address != "" {
						addr := v.address
						ui.Button(L.ActionRemove()).Key("route-rm-" + addr).OnClick(func() {
							go a.setRoutes(localapi.RoutesChange{DeviceID: device, Remove: addr})
						})
					}
				})
			}
			ui.Divider()
		})
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.TextInput(addSig).Placeholder(L.RoutesAddHint()).OnSubmit(submitAdd).Key("routes-in").Label(L.RoutesAddHint()).Style(style.Grow(1), style.MinWidth(0)).OnChange(func() {
				a.mu.Lock()
				a.routesEdit.add = addSig.Peek()
				a.mu.Unlock()
			})
			ui.Button(L.RoutesAdd()).Key("routes-add").Disabled(func() bool {
				return strings.TrimSpace(addSig.Get()) == ""
			}).OnClick(submitAdd)
			ui.PrimaryButton(L.RoutesDone()).Key("routes-done").OnClick(closeCard)
		})
	})
}

// routeHistory words what earlier sessions remember of a route: when it was
// last used and the bitrate the host settled on.
func routeHistory(s localapi.RouteStats) string {
	parts := []string{L.RouteNeverUsed()}
	if s.LastOK > 0 {
		parts[0] = L.RouteLastUsed(time.Unix(s.LastOK, 0).Local().Format("2006-01-02 15:04"))
	}
	if s.KBPS > 0 {
		parts = append(parts, strconv.FormatFloat(float64(s.KBPS)/1000, 'f', 1, 64)+" Mbit/s")
	}
	if s.Fails >= routeFailed {
		parts = append(parts, L.RouteFailing())
	}
	return strings.Join(parts, " · ")
}

// probeList lists the shown devices whose addresses Home looks at:
// those that keep any.
func probeList(recent []localapi.RecentDevice) []string {
	var out []string
	for _, r := range recent {
		if len(r.Routes) > 0 && len(out) < probeHosts {
			out = append(out, r.DeviceID)
		}
	}
	return out
}

// probeRoutes asks the engine to look at the addresses of the devices Home
// shows, at most every probeEvery while it is visible.
func (a *App) probeRoutes(now time.Time) {
	if !a.homeVisible() {
		return
	}
	a.mu.Lock()
	due := now.Sub(a.probedAt) >= probeEvery
	devices := probeList(a.statusRecent())
	if due {
		a.probedAt = now
	}
	a.mu.Unlock()
	if !due || len(devices) == 0 {
		return
	}
	_, _ = a.requestWith(localapi.Request{Type: localapi.RequestRoutesProbe, Probe: &devices})
}

// routeOf is the route a device's live controller session takes: an
// address, or "" over the Kyokai network.
func (a *App) routeOf(device string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return ""
	}
	for _, s := range a.status.Sessions {
		if s.Role == "controller" && s.DeviceID == device && s.Route != nil && s.State != "closed" && s.State != "failed" {
			return *s.Route
		}
	}
	return ""
}

// routeKindOf returns the transport provenance ("kyokai", "assistant-easytier",
// "assistant-tailscale", "direct", or "") of a device's live controller session.
func (a *App) routeKindOf(device string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return ""
	}
	for _, s := range a.status.Sessions {
		if s.Role == "controller" && s.DeviceID == device && s.State != "closed" && s.State != "failed" {
			return s.RouteKind
		}
	}
	return ""
}
