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

// preferNetwork is a host's chosen route naming the Kyokai network.
const preferNetwork = "network"

// routeView is one route to a device as the interface shows it: the
// network (address "") or an address, its latency now, and whether it
// answers as the device.
type routeView struct {
	address string
	// source is "" / "kyokai" (Kyokai embedded EasyTier) or "assistant" /
	// "assistant-easytier" / "assistant-tailscale" (EasyTier MyGo).
	source      string
	networkKind string
	// rttMS is its latency now; -1 unknown.
	rttMS int
	// answers: the network announces the device, or the address answered
	// as the device (an address not looked at yet counts as answering).
	answers bool
	// state is the latest look's state for an address ("" not looked at).
	state  string
	direct bool
	stats  localapi.RouteStats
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
// EasyTier MyGo provenance (when discovered via App Network Assistant).
func networkPathNote(d localapi.NetworkDevice) string {
	way := L.PathRelay()
	if d.Path == "direct" {
		way = L.PathDirect()
	}
	parts := make([]string, 0, 3)
	if d.Source == "assistant" {
		parts = append(parts, routeSourceLabel(d.Source, d.NetworkKind))
	}
	parts = append(parts, way)
	if d.LatencyMS >= 0 {
		parts = append(parts, L.LatencyMS(d.LatencyMS))
	}
	return strings.Join(parts, " · ")
}

// routeViews are a device's routes: the network (when this device is on
// one, or the device is online there), then its addresses in the order
// they were added.
func routeViews(r deviceRow, path localapi.NetworkDevice, online, onNetwork bool) []routeView {
	var out []routeView
	if online || onNetwork {
		v := routeView{
			source:      path.Source,
			networkKind: path.NetworkKind,
			rttMS:       -1,
			answers:     online,
			direct:      path.Path == "direct",
			stats:       r.netRoute,
		}
		if online {
			v.rttMS = path.LatencyMS
		}
		out = append(out, v)
	}
	for _, rt := range r.routes {
		v := routeView{address: rt.Address, source: rt.Source, rttMS: -1, answers: true, direct: true, stats: rt.RouteStats}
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

// routeText words a route for the card's path line and the route menu:
// "Direct · 12 ms", "Relayed · 231 ms", "EasyTier MyGo (Tailscale) · Direct · 8 ms",
// "192.168.1.20 · 2 ms", or the address and why it does not answer.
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
	case v.address == "" && !v.answers:
		return name + " · " + L.RouteNotAnswering()
	case v.rttMS >= 0:
		return name + " · " + strconv.Itoa(v.rttMS) + " ms"
	}
	return name
}

// routeMenu is the route choice of a device: Auto, the Kyokai network (or
// EasyTier MyGo), each address with its latency now, and Addresses….
func (a *App) routeMenu(m *ui.Menu, r deviceRow, views []routeView) {
	m.Item(L.RouteAuto()).Checked(r.prefer == "").OnClick(func() {
		go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr("")})
	})
	for _, v := range views {
		label, want := routeText(v), v.address
		if v.address == "" {
			want = preferNetwork
			if v.source == "assistant" {
				label = routeText(v)
			} else {
				label = L.RouteNetwork()
				if v.answers {
					label += " · " + routeText(v)
				}
			}
		}
		m.Item(label).Checked(r.prefer == want).OnClick(func() {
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
		var path localapi.NetworkDevice
		online := false
		for _, d := range a.status.Network.Devices {
			if d.DeviceID == device {
				path, online = d, true
			}
		}
		views = routeViews(row, path, online, len(a.status.Network.Networks) > 0 || assistantOnline(a.status.Assistant))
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
				chosen := L.RouteAuto()
				if row.prefer == preferNetwork {
					chosen = L.RouteNetwork()
				} else if row.prefer != "" {
					chosen = row.prefer
				}
				ui.Button(L.RouteChosen(chosen)).Key("routes-choice").Menu(func(m *ui.Menu) { a.routeMenu(m, row, views) })
			})
			for _, v := range views {
				ui.Divider()
				ui.Row().Key("route-"+v.address).Style(style.Width(style.Fill), style.MinHeight(routeRowH), style.Gap(gap), style.Align(style.Center)).Children(func() {
					dot := style.Palette.Success
					if !v.answers {
						dot = style.Palette.TextMuted.Alpha(0.5)
					}
					ui.Box().Style(style.Width(onlineDot), style.Height(onlineDot), style.Radius(onlineDot/2), style.Background(dot))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						label := routeText(v)
						if v.address == "" && v.answers && v.source != "assistant" {
							label = L.RouteNetwork() + " · " + label
						}
						ui.Text(label).Style(style.SingleLine(true), style.FontFeatures("tnum"))
						ui.Text(routeHistory(v.stats)).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
					if v.address != "" {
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
