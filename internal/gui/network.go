package gui

import (
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// netState is the Network page's networks: the ones kept (never a secret)
// once loaded, whether every one tries direct connections, EasyTier MyGo App
// Network Assistant settings, and the form open for adding or editing a network.
type netState struct {
	loaded              bool
	loadErr             bool
	refreshAsked        bool
	assistantLoaded     bool
	useAppAssistant     bool
	keepLegacyBroadcast bool
	direct              bool
	latencyFirst        bool
	transport           string // "auto", "quic", "kcp", "tcp"
	udpFEC              string // "auto", "on", "off"
	profiles            []localapi.NetworkProfile
	form                *netForm
	// easytier is the official EasyTier core the networks run on (its
	// tag), empty for Kyokai Network; cores are the ones downloaded and
	// downloadable, once asked (coresAsked).
	easytier   string
	cores      *localapi.Cores
	coresAsked bool
}

// take keeps what the engine answered of the networks.
func (s *netState) take(n *localapi.NetworkProfiles) {
	s.direct, s.latencyFirst, s.profiles, s.easytier = n.Direct, n.LatencyFirst, n.Profiles, n.EasyTier
	s.useAppAssistant = n.UseAppAssistant
	s.keepLegacyBroadcast = n.KeepLegacyHostBroadcast
	s.assistantLoaded = true
	if n.Transport != "" {
		s.transport = n.Transport
	} else {
		s.transport = "auto"
	}
	if n.UDPFEC != "" {
		s.udpFEC = n.UDPFEC
	} else {
		s.udpFEC = "auto"
	}
}

// assistantConnectedCount returns how many shared networks in as are currently connected.
func assistantConnectedCount(as *localapi.AssistantStatus) int {
	if as == nil || !as.Enabled || !as.Connected {
		return 0
	}
	n := 0
	for _, sn := range as.SharedNetworks {
		if sn.Connected {
			n++
		}
	}
	return n
}

// assistantOnline reports whether EasyTier MyGo's App Network Assistant is
// enabled and currently connected.
func assistantOnline(as *localapi.AssistantStatus) bool {
	return as != nil && as.Enabled && as.Connected
}

// assistantKindLabel translates a shared network kind ("easytier", "tailscale")
// into its user-facing display label.
func assistantKindLabel(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "tailscale":
		return L.AssistantKindTailscale()
	case "easytier":
		return L.AssistantKindEasyTier()
	default:
		return strings.TrimSpace(kind)
	}
}

// assistantNoVPN reports whether the assistant is bridging Android traffic in
// userspace without occupying Android's system VPN slot.
func assistantNoVPN(as *localapi.AssistantStatus) bool {
	return as != nil && (as.AndroidNoVPNCoexistence || as.Dataplane == "android_userspace")
}

// canDialByIDLocked reports whether this device can reach peers by Device ID
// through Kyokai's own networks, EasyTier MyGo App Network Assistant, or
// Channel 3 LAN mDNS discovery.
// Notes: caller holds a.mu.
func (a *App) canDialByIDLocked() bool {
	if a.status == nil {
		return false
	}
	return a.status.Network.State == "online" ||
		assistantOnline(a.status.Assistant) ||
		(a.status.Assistant != nil && len(a.status.Assistant.LANDevices) > 0)
}

// assistantEnabledLocked returns the effective UseAppAssistant preference
// (defaulting to true until the engine reports otherwise).
// Notes: caller holds a.mu.
func (a *App) assistantEnabledLocked() bool {
	if a.status != nil && a.status.Assistant != nil {
		return a.status.Assistant.Enabled
	}
	if a.net.assistantLoaded {
		return a.net.useAppAssistant
	}
	return true
}

// keepLegacyBroadcastLocked returns the effective KeepLegacyHostBroadcast
// preference (defaulting to true on Desktop and false on Android).
// Notes: caller holds a.mu.
func (a *App) keepLegacyBroadcastLocked() bool {
	if a.status != nil && a.status.Assistant != nil {
		return a.status.Assistant.KeepLegacyHostBroadcast
	}
	if a.net.assistantLoaded {
		return a.net.keepLegacyBroadcast
	}
	return runtime.GOOS != "android"
}

// netForm is one network's editable settings. The secret field is
// write-only: it starts empty and is never filled from the engine.
type netForm struct {
	id                    string
	label, servers, name  string // servers: one URL per line
	secret                string
	hasSecret, weakSecret bool
	// toml is the official core's own options (EasyTier chosen).
	toml string
}

// networkLabel is the name a kept network is shown by, as the status lists
// it; the Network page's name when it is not listed (never its id).
func (a *App) networkLabel(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status != nil {
		for _, n := range a.status.Network.Networks {
			if n.ID == id && n.Label != "" {
				return n.Label
			}
		}
	}
	return L.NavNetwork()
}

// maxNetworks is how many networks the engine keeps.
const maxNetworks = 8

// networkView is the Network page: aggregate status, EasyTier MyGo App Network
// Assistant integration alongside Kyokai's own EasyTier networks, direct
// address access, and advanced transport options.
func (a *App) networkView() {
	settingsPage(L.NavNetwork(), L.SettingsAboutNetwork(), func() {
		a.withEngineReady(func() {
			a.ensureSigs()
			a.mu.Lock()
			needLoad := !a.net.loaded && !a.net.loadErr && !a.busy["network"]
			needRefresh := !a.net.refreshAsked && !a.busy["assistant-refresh"] && !a.syncLater
			if needRefresh {
				a.net.refreshAsked = true
			}
			a.mu.Unlock()
			if needLoad {
				a.loadNetworks()
			}
			if needRefresh {
				a.refreshAssistantDiscovery()
			}
			a.networkSummary()
			a.assistantSection()
			a.engineSection()
			a.networksSection()
			a.section("ways-in", L.SectionOtherWays(), nil, func(r *rows) {
				a.byAddressRows(r)
				a.lanDevicesRows(r)
			})
			a.advancedSection()
		})
	})
}

// refreshAssistantDiscovery triggers a non-blocking on-demand Channel 1 overlay
// probe + Channel 3 LAN mDNS refresh in the engine (zero background polling).
func (a *App) refreshAssistantDiscovery() {
	a.mu.Lock()
	if a.busy["assistant-refresh"] || a.socket == "" {
		a.mu.Unlock()
		return
	}
	client, gen := a.engineClientLocked()
	a.busy["assistant-refresh"] = true
	a.mu.Unlock()
	a.later(a.bumpUI)
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestAssistantRefresh})
		updated := false
		a.updateEngine(gen, func() {
			delete(a.busy, "assistant-refresh")
			if err == nil && resp != nil && resp.Assistant != nil && a.status != nil {
				a.status.Assistant = resp.Assistant
				updated = true
			}
		})
		if updated {
			a.later(a.bumpStatus)
		}
	}()
}

// assistantDevicePathNote formats a discovered shared-network or LAN device's
// direct/RTT line matching Kyokai's own networks rows.
func assistantDevicePathNote(d localapi.NetworkDevice) string {
	way := L.PathDirect()
	if d.Path == "relay" {
		way = L.PathRelay()
	}
	if d.Source == "lan" {
		if d.LatencyMS > 0 {
			return L.RouteLAN() + " · " + way + " · " + L.LatencyMS(d.LatencyMS)
		}
		return L.RouteLAN() + " · " + way
	}
	if d.LatencyMS > 0 {
		return way + " · " + L.LatencyMS(d.LatencyMS)
	}
	return way
}

// knownAboutMapLocked maps known Device IDs to their resolved display About
// (preferring user aliases; caller holds a.mu).
func (a *App) knownAboutMapLocked() map[string]localapi.About {
	known := map[string]localapi.About{}
	if a.status == nil {
		return known
	}
	for _, rec := range a.status.Recent {
		known[rec.DeviceID] = a.prefs.named(rec.DeviceID, rec.About)
	}
	return known
}

// resolvedPeerAbout returns the display About for a discovered network device,
// preferring known/aliased host info and falling back to the discovered name.
func resolvedPeerAbout(known map[string]localapi.About, d localapi.NetworkDevice) localapi.About {
	if ab, ok := known[d.DeviceID]; ok {
		if ab.Name == "" && d.Name != "" {
			ab.Name = d.Name
		}
		return ab
	}
	if d.LegacyID != "" {
		if ab, ok := known[d.LegacyID]; ok {
			if ab.Name == "" && d.Name != "" {
				ab.Name = d.Name
			}
			return ab
		}
	}
	return localapi.About{Name: d.Name}
}

// networkSummary is how the networks are doing at a glance: online,
// connecting, failing or offline, summarizing both EasyTier MyGo App Network
// Assistant shared networks and Kyokai's own networks.
func (a *App) networkSummary() {
	a.ensureSigs()
	ui.Box().Style(style.Height(18), style.NoShrink(true))
	a.list("net-summary", func(r *rows) {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.uiRev.Get()
			word, col := a.networkState()
			a.mu.Lock()
			joined, online := 0, 0
			var as *localapi.AssistantStatus
			if a.status != nil {
				as = a.status.Assistant
				for _, n := range a.status.Network.Networks {
					if n.Joined {
						joined++
						if n.State == "online" || n.DelegatedToAssistant || n.State == "paused" {
							online++
						}
					}
				}
			}
			a.mu.Unlock()
			shared := assistantConnectedCount(as)
			var about string
			switch {
			case assistantOnline(as) && joined > 0:
				about = L.NetworkSummaryAssistantAndOwn(shared, online, joined)
			case assistantOnline(as):
				about = L.NetworkSummaryAssistantOnly(shared)
			case joined > 0:
				about = L.NetworkSummary(joined, online)
			default:
				about = L.NetworkSummaryNone()
			}
			state := func() {
				ui.Box().Style(style.Width(40), style.Height(40), style.NoShrink(true), style.Radius(10), style.Align(style.Center), style.Justify(style.Center), style.Background(col.Alpha(0.14))).Children(func() {
					ui.Icon(navNetwork).Style(style.FontSize(20), style.TextColor(col))
				})
			}
			r.row("net-state", state, setting{title: word, about: about}, nil)
		})
	})
}

// statusBadge renders a settings-row status pill wide enough for full
// assistant status summaries ("Connected to Assistant · 2 shared networks")
// without truncating at Home's narrow device-card width.
func statusBadge(text string, col style.Color) {
	ui.Text(text).Style(
		style.FontSize(sizeSmall),
		toneTextColor(col),
		style.SingleLine(true), style.NoShrink(true),
		style.MaxWidth(280), style.Padding(2, 8), style.Radius(chipRadius),
		style.Background(col.Alpha(0.12)),
	).Tooltip(text)
}

// assistantSection renders the "Connect via EasyTier MyGo App Network
// Assistant" section alongside Kyokai's own networks: master enable switch,
// live status pill, Android non-VPN coexistence indicator when active, shared
// EasyTier & Tailscale networks list, and Desktop Kyokai 1.5 legacy broadcast
// compatibility switch.
func (a *App) assistantSection() {
	a.ensureSigs()
	useSig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.assistantEnabledLocked()
	}, a.statusRev, a.uiRev)
	legacySig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.keepLegacyBroadcastLocked()
	}, a.statusRev, a.uiRev)
	busyFn := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.busy["assistant"] || a.busy["network"]
	}

	refreshAside := func() {
		ui.Button(L.FilesRefresh()).Key("net-assistant-refresh").Disabled(func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.busy["assistant-refresh"]
		}).OnClick(func() {
			a.refreshAssistantDiscovery()
		})
	}

	a.section("assistant", L.AssistantSectionTitle(), refreshAside, func(r *rows) {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.uiRev.Get()
			a.mu.Lock()
			enabled := a.assistantEnabledLocked()
			var as *localapi.AssistantStatus
			if a.status != nil {
				as = a.status.Assistant
			}
			known := a.knownAboutMapLocked()
			a.mu.Unlock()

			connected := enabled && as != nil && as.Connected
			sharedCount := assistantConnectedCount(as)

			pillText, pillCol := L.AssistantStatusOff(), style.Palette.TextMuted
			about := L.AssistantAbout()
			switch {
			case !enabled:
				pillText, pillCol = L.AssistantStatusOff(), style.Palette.TextMuted
			case connected:
				pillText, pillCol = L.AssistantStatusConnected(sharedCount), style.Palette.Success
			default:
				pillText, pillCol = L.AssistantStatusNotDetected(), style.Palette.TextMuted
				about = L.AssistantNotDetectedHint()
			}

			r.row("net-assistant", tile(rowPlug), setting{
				title: L.AssistantTitle(),
				about: about,
				more:  L.AssistantHint(),
			}, func() {
				statusBadge(pillText, pillCol)
				ui.Switch(useSig, "").Key("net-assistant-sw").Label(L.AssistantTitle()).Disabled(busyFn).OnChange(func() {
					a.setUseAppAssistant(useSig.Peek())
				})
			})

			if connected && assistantNoVPN(as) {
				r.row("net-assistant-novpn", tile(navSecurity), setting{
					title: L.AssistantAndroidNoVPN(),
					about: L.AssistantAndroidNoVPNHint(),
				}, func() {
					statusBadge(L.AssistantAndroidNoVPN(), style.Palette.Accent)
				})
			}

			if connected {
				if len(as.SharedNetworks) == 0 {
					r.block("net-assistant-empty", func() {
						ui.Text(L.AssistantNoSharedNetworks()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
					})
				}
				for _, sn := range as.SharedNetworks {
					sn := sn
					title := strings.TrimSpace(sn.Name)
					kindLabel := assistantKindLabel(sn.Kind)
					if title == "" {
						title = kindLabel
					}
					var parts []string
					if kindLabel != "" {
						parts = append(parts, kindLabel)
					}
					if sn.Connected {
						parts = append(parts, L.NetworkDeviceCount(len(sn.Devices)))
					}
					if sn.PeerCount > 0 {
						parts = append(parts, L.AssistantPeerCount(sn.PeerCount))
					}
					if sn.SelfIPv4 != "" {
						parts = append(parts, sn.SelfIPv4)
					} else if sn.SelfIPv6 != "" {
						parts = append(parts, sn.SelfIPv6)
					}
					stWord, stCol := L.AssistantNetworkOffline(), style.Palette.TextMuted
					if sn.Connected {
						stWord, stCol = L.NetworkOnline(), style.Palette.Success
					}
					r.row("net-as-"+sn.ID, tile(rowGlobe), setting{
						title: title,
						about: strings.Join(parts, " · "),
					}, func() {
						statePill(stWord, stCol)
					})
					if !sn.Connected {
						continue
					}
					for i, d := range sn.Devices {
						d := d
						devAbout := resolvedPeerAbout(known, d)
						ds := setting{
							title: deviceTitle(devAbout, d.DeviceID),
							about: assistantDevicePathNote(d),
						}
						if i == 0 {
							ds.more = L.NetworkDevicesHint()
						}
						r.row("as-dev-"+sn.ID+"-"+d.DeviceID, avatarLead(devAbout), ds, func() {
							ui.Button(L.ActionCopy()).Key("as-dev-copy-" + sn.ID + "-" + d.DeviceID).OnClick(func() {
								a.copyText(d.DeviceID)
								a.update(func() { a.setToast(L.Copied(), false) })
							})
							ui.Button(L.ActionConnect()).Key("as-dev-connect-" + sn.ID + "-" + d.DeviceID).OnClick(func() {
								a.connectDevice(d.DeviceID, "", devAbout)
							})
						})
					}
				}
			}
		})

		if runtime.GOOS != "android" {
			r.row("net-legacy-broadcast", tile(rowServer), setting{
				title: L.NetworkLegacyBroadcast(),
				about: L.NetworkLegacyBroadcastAbout(),
				more:  L.NetworkLegacyBroadcastHint(),
			}, func() {
				ui.Switch(legacySig, "").Key("net-legacy-broadcast-sw").Label(L.NetworkLegacyBroadcast()).Disabled(busyFn).OnChange(func() {
					a.setKeepLegacyBroadcast(legacySig.Peek())
				})
			})
		}
	})
}

// lanDevicesRows renders Channel 3 (_mygo._tcp.local. LAN mDNS) discovered
// Kyokai hosts under Settings › Network › Other ways in with Copy & Connect.
func (a *App) lanDevicesRows(r *rows) {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.prefsRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		var lanDevices []localapi.NetworkDevice
		if a.status != nil && a.status.Assistant != nil {
			lanDevices = slices.Clone(a.status.Assistant.LANDevices)
		}
		known := a.knownAboutMapLocked()
		refreshing := a.busy["assistant-refresh"]
		a.mu.Unlock()

		r.row("lan-devices", tile(rowGlobe), setting{
			title: L.NetworkLANDevices(),
			about: L.NetworkLANDevicesAbout(),
			more:  L.NetworkDevicesHint(),
		}, func() {
			ui.Button(L.FilesRefresh()).Key("lan-devices-refresh").Disabled(refreshing).OnClick(func() {
				a.refreshAssistantDiscovery()
			})
		})
		if len(lanDevices) == 0 {
			r.block("lan-devices-empty", func() {
				ui.Text(L.NetworkLANDevicesNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
			return
		}
		for _, d := range lanDevices {
			d := d
			devAbout := resolvedPeerAbout(known, d)
			ds := setting{
				title: deviceTitle(devAbout, d.DeviceID),
				about: assistantDevicePathNote(d),
			}
			r.row("lan-dev-"+d.DeviceID, avatarLead(devAbout), ds, func() {
				ui.Button(L.ActionCopy()).Key("lan-dev-copy-" + d.DeviceID).OnClick(func() {
					a.copyText(d.DeviceID)
					a.update(func() { a.setToast(L.Copied(), false) })
				})
				ui.Button(L.ActionConnect()).Key("lan-dev-connect-" + d.DeviceID).OnClick(func() {
					a.connectDevice(d.DeviceID, "", devAbout)
				})
			})
		}
	})
}

// setUseAppAssistant toggles EasyTier MyGo App Network Assistant integration
// in the engine and updates the live snapshot immediately.
func (a *App) setUseAppAssistant(on bool) {
	a.mu.Lock()
	a.net.useAppAssistant = on
	a.net.assistantLoaded = true
	if a.status != nil && a.status.Assistant != nil {
		cp := *a.status.Assistant
		cp.Enabled = on
		a.status.Assistant = &cp
	}
	client, gen := a.engineClientLocked()
	a.busy["assistant"] = true
	a.mu.Unlock()
	a.bumpUI()
	a.bumpStatus()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{
			Type:      localapi.RequestNetworkAssistant,
			Assistant: &localapi.AssistantSettings{UseAppAssistant: &on},
		})
		a.updateEngine(gen, func() {
			delete(a.busy, "assistant")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			default:
				if resp != nil {
					if resp.Assistant != nil {
						a.net.useAppAssistant = resp.Assistant.Enabled
						a.net.keepLegacyBroadcast = resp.Assistant.KeepLegacyHostBroadcast
						a.net.assistantLoaded = true
						if a.status != nil {
							a.status.Assistant = resp.Assistant
						}
					}
					if resp.Networks != nil {
						a.net.take(resp.Networks)
					}
				}
				a.setToast(L.NetworkSaved(), false)
			}
		})
		a.later(a.bumpStatus)
	}()
}

// setKeepLegacyBroadcast toggles whether Kyokai keeps a passive standalone
// EasyTier hostname broadcast on overlapping desktop networks for Kyokai 1.5
// controller compatibility.
func (a *App) setKeepLegacyBroadcast(on bool) {
	a.mu.Lock()
	a.net.keepLegacyBroadcast = on
	a.net.assistantLoaded = true
	if a.status != nil && a.status.Assistant != nil {
		cp := *a.status.Assistant
		cp.KeepLegacyHostBroadcast = on
		a.status.Assistant = &cp
	}
	client, gen := a.engineClientLocked()
	a.busy["assistant"] = true
	a.mu.Unlock()
	a.bumpUI()
	a.bumpStatus()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{
			Type:      localapi.RequestNetworkAssistant,
			Assistant: &localapi.AssistantSettings{KeepLegacyHostBroadcast: &on},
		})
		a.updateEngine(gen, func() {
			delete(a.busy, "assistant")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
			case err != nil:
				a.setToast(L.EngineDown(), true)
			default:
				if resp != nil {
					if resp.Assistant != nil {
						a.net.useAppAssistant = resp.Assistant.Enabled
						a.net.keepLegacyBroadcast = resp.Assistant.KeepLegacyHostBroadcast
						a.net.assistantLoaded = true
						if a.status != nil {
							a.status.Assistant = resp.Assistant
						}
					}
					if resp.Networks != nil {
						a.net.take(resp.Networks)
					}
				}
				a.setToast(L.NetworkSaved(), false)
			}
		})
		a.later(a.bumpStatus)
	}()
}

// advancedSection holds the network choices few people need: Try direct
// connections in every network (applied at once; the helper always tries
// them, so it is on and fixed in its modes), which makes this device listen
// and is said to, and Latency-first routing, which only changes how routes
// are chosen.
func (a *App) advancedSection() {
	a.ensureSigs()
	isHelper := func() bool {
		a.statusRev.Get()
		return a.currentMode() != modeUser
	}
	directSig := syncedSignal(func() bool {
		a.mu.Lock()
		d := a.net.direct
		a.mu.Unlock()
		return d || a.currentMode() != modeUser
	}, a.uiRev, a.statusRev)
	latencySig := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.net.latencyFirst
	}, a.uiRev)
	transportModes := []string{"auto", "quic", "kcp", "tcp"}
	transportIdx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := slices.Index(transportModes, a.net.transport); i >= 0 {
			return i
		}
		return 0
	}, a.uiRev)
	fecModes := []string{"auto", "on", "off"}
	fecIdx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if i := slices.Index(fecModes, a.net.udpFEC); i >= 0 {
			return i
		}
		return 0
	}, a.uiRev)
	disabledDirect := func() bool {
		a.uiRev.Get()
		a.statusRev.Get()
		a.mu.Lock()
		d := a.busy["mode"] || a.busy["network"] || !a.net.loaded
		a.mu.Unlock()
		return d || a.currentMode() != modeUser
	}
	disabledLatency := func() bool {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.busy["mode"] || a.busy["network"] || !a.net.loaded
	}
	a.section("advanced", L.NetworkAdvanced(), nil, func(r *rows) {
		ui.DynamicOn(isHelper, func(helperMode bool) {
			// Unlike a choice of protocol, direct connections make this device
			// listen on the network and answer strangers' packets: said plainly.
			direct := setting{title: L.NetworkDirect(), about: L.NetworkDirectAbout(), more: L.NetworkDirectHint() + "\n\n" + L.NetworkDirectWarning()}
			if helperMode {
				direct.about, direct.more = L.NetworkDirectHelper(), ""
			}
			r.row("net-direct", tile(barActions), direct, func() {
				ui.Switch(directSig, "").Key("net-direct-sw").Label(L.NetworkDirect()).Disabled(disabledDirect).OnChange(func() {
					a.setDirect(directSig.Peek())
				})
			})
		})
		r.row("net-latency", tile(rowPulse), setting{title: L.NetworkLatencyFirst(), about: L.NetworkLatencyFirstHint()}, func() {
			ui.Switch(latencySig, "").Key("net-latency-sw").Label(L.NetworkLatencyFirst()).Disabled(disabledLatency).OnChange(func() {
				a.setLatencyFirst(latencySig.Peek())
			})
		})
		r.row("net-transport", tile(navNetwork), setting{title: L.NetworkTransport(), about: L.NetworkTransportHint()}, func() {
			ui.Segmented(transportIdx, L.NetworkTransportAuto(), L.NetworkTransportQUIC(), L.NetworkTransportKCP(), L.NetworkTransportTCP()).Key("net-transport-seg").Disabled(disabledLatency).OnChange(func() {
				idx := transportIdx.Peek()
				if idx >= 0 && idx < len(transportModes) {
					a.setTransport(transportModes[idx])
				}
			})
		})
		r.row("net-fec", tile(navSecurity), setting{title: L.NetworkFEC(), about: L.NetworkFECHint()}, func() {
			ui.Segmented(fecIdx, L.NetworkFECAuto(), L.NetworkFECOn(), L.NetworkFECOff()).Key("net-fec-seg").Disabled(disabledLatency).OnChange(func() {
				idx := fecIdx.Peek()
				if idx >= 0 && idx < len(fecModes) {
					a.setUDPFEC(fecModes[idx])
				}
			})
		})
	})
}

// setTransport sets the preferred session transport ("auto", "quic", "kcp",
// "tcp") for subsequent sessions and updates EasyTier FEC when needed.
func (a *App) setTransport(mode string) {
	a.mu.Lock()
	a.net.transport = mode
	a.mu.Unlock()
	a.bumpUI()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkTransport, Transport: &mode}, func() {
		a.setToast(L.NetworkSaved(), false)
	})
}

// setUDPFEC sets the EasyTier underlay UDP forward error correction policy
// ("auto", "on", "off").
func (a *App) setUDPFEC(mode string) {
	a.mu.Lock()
	a.net.udpFEC = mode
	a.mu.Unlock()
	a.bumpUI()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkUDPFEC, UDPFEC: &mode}, func() {
		a.setToast(L.NetworkSaved(), false)
	})
}

// setLatencyFirst prefers the lowest-latency route in every network, or
// the fewest hops; the engine restarts its networks.
func (a *App) setLatencyFirst(on bool) {
	a.mu.Lock()
	a.net.latencyFirst = on
	a.mu.Unlock()
	a.bumpUI()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkLatencyFirst, LatencyFirst: &on}, func() {
		a.setToast(L.NetworkSaved(), false)
	})
}

// networksSection lists the networks kept, Add a network beside its title:
// each with its state, Join and a menu of Edit and Remove, the devices it
// reaches under it while online, and its form under it while edited (a new
// network's on top).
func (a *App) networksSection() {
	a.ensureSigs()
	aside := func() {
		ui.Show(func() bool {
			a.uiRev.Get()
			a.mu.Lock()
			n := len(a.net.profiles)
			a.mu.Unlock()
			return n < maxNetworks
		}, func() {
			ui.Button(L.NetworkAdd()).Key("net-add").Disabled(func() bool {
				a.uiRev.Get()
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.busy["network"] || a.net.form != nil || !a.net.loaded
			}).OnClick(func() {
				a.mu.Lock()
				a.net.form = &netForm{}
				a.mu.Unlock()
				a.bumpUI()
			})
		})
	}
	a.section("networks", L.NetworkOwnTitle(), aside, func(r *rows) {
		ui.Dynamic(func() {
			a.uiRev.Get()
			a.mu.Lock()
			st, busy := a.net, a.busy["network"]
			profiles := slices.Clone(st.profiles)
			var formCopy *netForm
			if st.form != nil {
				fc := *st.form
				formCopy = &fc
			}
			a.mu.Unlock()
			if !st.loaded {
				if !st.loadErr && !busy {
					a.loadNetworks()
				}
				r.block("net-loading", func() { busyMark(L.NetworkTitle(), busySizeLarge) })
				return
			}
			if formCopy != nil && formCopy.id == "" {
				r.block("net-form-new", func() { a.networkForm(*formCopy) })
			}
			if len(profiles) == 0 && formCopy == nil {
				r.block("net-none", func() {
					ui.Text(L.NetworkNone())
					ui.Text(L.NetworksHint()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				})
			}
			for i, p := range profiles {
				a.networkRows(r, p, busy, i == 0)
				if formCopy != nil && formCopy.id == p.ID {
					r.block("net-form-"+p.ID, func() { a.networkForm(*formCopy) })
				}
			}
		})
	})
}

// networkRows are one network's rows: its name, network name and state (its
// devices, address, NAT type and port while online; why it failed), Join
// and a menu of Edit and Remove; while online, the devices it reaches, each
// with Copy and Connect.
func (a *App) networkRows(r *rows, p localapi.NetworkProfile, busy, first bool) {
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.prefsRev.Get()
		a.mu.Lock()
		var s localapi.NetworkState
		known := map[string]localapi.About{}
		if a.status != nil {
			for _, n := range a.status.Network.Networks {
				if n.ID == p.ID {
					s = n
					break
				}
			}
			// What a device said about itself in its last session here (verified
			// then); a device never connected to shows only its Device ID.
			for _, rec := range a.status.Recent {
				known[rec.DeviceID] = a.prefs.named(rec.DeviceID, rec.About)
			}
		}
		a.mu.Unlock()
		state := s.State
		if !p.Joined {
			state = "off"
		}
		delegated := p.Joined && (p.DelegatedToAssistant || s.DelegatedToAssistant || state == "paused")
		legacyBroadcast := p.Joined && !delegated && (p.LegacyBroadcastActive || s.LegacyBroadcastActive)
		var parts []string
		if p.Label != "" {
			parts = append(parts, p.Name)
		}
		var col style.Color
		switch {
		case delegated:
			parts = append(parts, L.NetworkDelegatedAbout())
		case state == "online":
			parts = append(parts, L.NetworkDeviceCount(len(s.Devices)))
			if s.Address != "" {
				parts = append(parts, s.Address)
			}
			parts = append(parts, natLabel(s.NAT))
			if s.ListenPort != 0 {
				parts = append(parts, L.NetworkListenPort(strconv.Itoa(s.ListenPort)))
			}
			if s.Unreachable != "" {
				parts, col = append(parts, L.NetworkUnreachable()), style.Palette.Warning
			}
		case state == "connecting":
			parts = append(parts, L.NetworkConnecting())
		case state == "error":
			parts, col = []string{L.NetworkErrorReason(s.Error)}, style.Palette.Danger
		default:
			parts = append(parts, L.NetworkNotJoined())
		}
		set := setting{title: networkLabel(p), about: strings.Join(parts, " · "), col: col}
		if first {
			set.more = L.NetworksHint()
		}
		joinedSig := ui.NewSignal(p.Joined)
		r.row("net-"+p.ID, tile(navNetwork), set, func() {
			switch {
			case delegated:
				statusBadge(L.NetworkDelegatedBadge(), style.Palette.Success)
			case legacyBroadcast:
				statusBadge(L.NetworkLegacyBroadcastBadge(), style.Palette.Warning)
			case state == "online":
				ui.Text(L.NetworkOnline()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Success))
			case state == "connecting":
				busyMark(L.NetworkConnecting(), busySize)
			}
			ui.Switch(joinedSig, "").Key("net-join-" + p.ID).Label(L.NetworkJoin()).Disabled(busy).OnChange(func() {
				a.setJoined(p.ID, joinedSig.Peek())
			})
			iconButtonBase("net-more-"+p.ID, rowMore, L.ActionMore()).Disabled(busy).Menu(func(m *ui.Menu) {
				m.Item(L.ActionEdit()).OnClick(func() {
					a.mu.Lock()
					a.net.form = &netForm{id: p.ID, label: p.Label, servers: strings.Join(p.Servers, "\n"), name: p.Name,
						hasSecret: p.HasSecret, weakSecret: p.WeakSecret, toml: p.TOML}
					a.mu.Unlock()
					a.bumpUI()
				})
				m.Item(L.ActionRemove()).OnClick(func() {
					go a.removeNetwork(p.ID, func() bool {
						return a.confirm(L.NetworkRemoveConfirm(networkLabel(p)), L.ActionRemove())
					})
				})
			})
		})
		if state != "online" || delegated {
			return
		}
		for i, d := range s.Devices {
			about := known[d.DeviceID]
			ds := setting{title: deviceTitle(about, d.DeviceID), about: networkPathNote(d)}
			if i == 0 {
				ds.more = L.NetworkDevicesHint()
			}
			r.row("dev-"+p.ID+"-"+d.DeviceID, avatarLead(about), ds, func() {
				ui.Button(L.ActionCopy()).Key("dev-copy-" + p.ID + "-" + d.DeviceID).OnClick(func() {
					a.copyText(d.DeviceID)
					a.update(func() { a.setToast(L.Copied(), false) })
				})
				ui.Button(L.ActionConnect()).Key("dev-connect-" + p.ID + "-" + d.DeviceID).OnClick(func() {
					a.connectDevice(d.DeviceID, "", about)
				})
			})
		}
	})
}

// networkForm adds a network (f.id "") or edits one: the name shown here,
// its servers, network name and secret (write-only), then Save and Cancel.
// Save needs a server and a network name.
func (a *App) networkForm(f netForm) {
	a.mu.Lock()
	easytier := a.net.easytier != ""
	a.mu.Unlock()
	key := "net-form-" + f.id
	labelSig := ui.NewSignal(f.label)
	serversSig := ui.NewSignal(f.servers)
	nameSig := ui.NewSignal(f.name)
	secretSig := ui.NewSignal(f.secret)
	tomlSig := ui.NewSignal(f.toml)
	busy := func() bool { return a.isBusy("network") }
	snapshot := func() netForm {
		out := f
		out.label = labelSig.Peek()
		out.servers = serversSig.Peek()
		out.name = nameSig.Peek()
		out.secret = secretSig.Peek()
		out.toml = tomlSig.Peek()
		return out
	}
	syncForm := func() {
		cur := snapshot()
		a.mu.Lock()
		if a.net.form != nil {
			*a.net.form = cur
		}
		a.mu.Unlock()
	}
	field := func(name, label, hint string, input func()) {
		ui.Column().Key(key+"-"+name).Style(style.Gap(4), style.Width(style.Fill)).Children(func() {
			ui.Text(label)
			input()
			if hint != "" {
				ui.Text(hint).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			}
		})
	}
	ui.Column().Key(key).Style(style.Gap(gap), style.Width(style.Fill)).Children(func() {
		if f.id == "" {
			ui.Text(L.NetworkAdd()).Style(style.FontWeight(style.Bold))
		}
		field("label", L.NetworkLabel(), L.NetworkLabelHint(), func() {
			ui.TextInput(labelSig).Key(key + "-label-in").Style(style.Width(style.Fill)).Disabled(busy).OnChange(syncForm)
		})
		field("servers", L.NetworkServers(), L.NetworkServersHint(), func() {
			ui.TextArea(serversSig).Key(key+"-servers-in").Style(style.Width(style.Fill), style.MinHeight(inputAreaH)).Disabled(busy).OnChange(syncForm)
		})
		field("name", L.NetworkName(), "", func() {
			ui.TextInput(nameSig).Key(key + "-name-in").Style(style.Width(style.Fill)).Disabled(busy).OnChange(syncForm)
		})
		secretHint := ""
		if f.hasSecret {
			secretHint = L.NetworkSecretKeep()
		}
		field("secret", L.NetworkSecret(), secretHint, func() {
			ui.TextInput(secretSig).Password(true).Key(key + "-secret-in").Style(style.Width(style.Fill)).Disabled(busy).OnChange(syncForm)
		})
		if f.weakSecret {
			ui.Text(L.NetworkSecretWeak()).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Warning))
		}
		if easytier {
			field("toml", L.NetworkOptions(), L.NetworkOptionsHint(), func() {
				ui.TextArea(tomlSig).Key(key+"-toml-in").Style(style.Width(style.Fill), style.MinHeight(tomlAreaH)).Disabled(busy).OnChange(syncForm)
			})
		}
		ui.Row().Style(style.Gap(gap)).Children(func() {
			ui.PrimaryButton(L.ActionSave()).Key(key + "-save").Disabled(func() bool {
				ready := len(lines(serversSig.Get())) > 0 && strings.TrimSpace(nameSig.Get()) != ""
				return busy() || !ready
			}).OnClick(func() {
				a.saveNetwork(snapshot())
			})
			ui.Button(L.ActionCancel()).Key(key + "-cancel").Disabled(busy).OnClick(func() {
				a.mu.Lock()
				a.net.form = nil
				a.mu.Unlock()
				a.bumpUI()
			})
		})
	})
}

// networkLabel is the name a network is shown by: the one given here, else
// its network name.
func networkLabel(p localapi.NetworkProfile) string {
	if p.Label != "" {
		return p.Label
	}
	return p.Name
}

// loadNetworks fetches the networks kept (never a secret).
func (a *App) loadNetworks() {
	a.mu.Lock()
	if a.busy["network"] || a.net.loadErr {
		a.mu.Unlock()
		return
	}
	a.busy["network"] = true
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	a.later(a.bumpUI)
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestNetworkProfiles})
		a.updateEngine(gen, func() {
			delete(a.busy, "network")
			if err != nil || resp.Networks == nil {
				a.net.loaded = false
				a.net.loadErr = true
				a.setToast(L.EngineDown(), true)
				return
			}
			a.net.loaded = true
			a.net.loadErr = false
			a.net.take(resp.Networks)
		})
	}()
}

// changeNetworks sends one request that changes the networks and takes the
// list it answers; done runs then (on the main thread, the app lock held).
// A refusal shows the engine's reason, and the page reads the networks again
// so that no switch shows what was only asked.
// Notes: takes a.mu itself, so it is never called inside a.update.
func (a *App) changeNetworks(req localapi.Request, done func()) {
	a.mu.Lock()
	client, gen := a.engineClientLocked()
	a.busy["network"] = true
	a.mu.Unlock()
	a.later(a.bumpUI)
	go func() {
		resp, err := client.Do(a.ctx, req)
		a.updateEngine(gen, func() {
			delete(a.busy, "network")
			var refused *localapi.RequestError
			switch {
			case errors.As(err, &refused):
				a.setToast(refused.Message, true)
				a.net.loaded = false
				a.net.loadErr = false
			case err != nil || resp.Networks == nil:
				a.setToast(L.EngineDown(), true)
				a.net.loaded = false
				a.net.loadErr = true
			default:
				a.net.loaded = true
				a.net.loadErr = false
				a.net.take(resp.Networks)
				if done != nil {
					done()
				}
			}
		})
	}()
}

// saveNetwork adds the form's network or changes it; the secret goes only
// when one was typed (the stored one stays otherwise).
// Side effects: the engine stores it and (re)starts its node.
func (a *App) saveNetwork(f netForm) {
	label, name := strings.TrimSpace(f.label), strings.TrimSpace(f.name)
	change := &localapi.NetworkChange{ID: f.id, Label: &label, Servers: lines(f.servers), Name: &name}
	if f.secret != "" {
		change.Secret = &f.secret
	}
	a.mu.Lock()
	if a.net.easytier != "" {
		change.TOML = &f.toml
	}
	a.mu.Unlock()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkProfileSet, Profile: change}, func() {
		a.net.form = nil
		a.setToast(L.NetworkSaved(), false)
	})
}

// setJoined joins a network or leaves it, shown at once.
// Side effects: the engine starts or stops its node.
func (a *App) setJoined(id string, joined bool) {
	a.mu.Lock()
	for i := range a.net.profiles {
		if a.net.profiles[i].ID == id {
			a.net.profiles[i].Joined = joined
		}
	}
	a.mu.Unlock()
	a.bumpUI()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkProfileSet,
		Profile: &localapi.NetworkChange{ID: id, Joined: &joined}}, nil)
}

// removeNetwork forgets a network once confirmed (a dialog, so it runs off
// the main thread), its secret too, which leaves it.
func (a *App) removeNetwork(id string, confirmed func() bool) {
	if !confirmed() {
		return
	}
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkProfileRemove,
		Profile: &localapi.NetworkChange{ID: id}}, func() {
		if a.net.form != nil && a.net.form.id == id {
			a.net.form = nil
		}
		a.setToast(L.NetworkRemoved(), false)
	})
}

// setDirect tries direct connections in every network, or not, at once: a
// switch that looks on must be on.
// Side effects: the engine stores the choice and restarts its nodes.
func (a *App) setDirect(on bool) {
	a.mu.Lock()
	a.net.direct = on
	a.mu.Unlock()
	a.bumpUI()
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkDirect, Direct: &on}, func() {
		a.setToast(L.NetworkSaved(), false)
	})
}

// lines splits a field of one entry per line, dropping blank lines.
func lines(s string) []string {
	var out []string
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// natLabel words a NAT type name for people.
func natLabel(nat string) string {
	switch nat {
	case "open", "no-pat":
		return L.NatOpen()
	case "full-cone", "restricted", "port-restricted", "symmetric-easy":
		return L.NatCone()
	case "symmetric", "symmetric-firewall":
		return L.NatSymmetric()
	}
	return L.NatUnknown()
}

// engineChoice is one entry of the Runs on menu: Kyokai Network (tag "")
// or an official EasyTier core, downloaded or to download.
type engineChoice struct {
	tag            string
	pre, installed bool
}

// engineChoices are the Runs on menu's entries: Kyokai Network, then the
// official cores this system can run, newest first, each once (one only
// downloaded, no longer listed, after them); the one in use is always among
// them.
func engineChoices(cur string, cores *localapi.Cores) []engineChoice {
	out := []engineChoice{{installed: true}}
	has := func(tag string) bool {
		return slices.ContainsFunc(out, func(e engineChoice) bool { return e.tag == tag })
	}
	var installed []string
	if cores != nil {
		installed = cores.Installed
		for _, r := range cores.Releases {
			out = append(out, engineChoice{tag: r.Tag, pre: r.Prerelease, installed: slices.Contains(installed, r.Tag)})
		}
	}
	for _, tag := range append(installed, cur) {
		if tag != "" && !has(tag) {
			out = append(out, engineChoice{tag: tag, installed: true})
		}
	}
	return out
}

// label words an entry of the Runs on menu.
func (e engineChoice) label() string {
	if e.tag == "" {
		return L.NetworkEngineKyokai()
	}
	version := strings.TrimPrefix(e.tag, "v")
	s := L.NetworkEngineEasyTier(version)
	if e.pre {
		s = L.NetworkEngineEasyTierPreview(version)
	}
	if !e.installed {
		s = L.NetworkEngineToDownload(s)
	}
	return s
}

// optionsLost lists, one line a network, the EasyTier options that
// switching back to Kyokai Network removes; none when no network sets any
// (a TOML of comments only sets none), so switching back and forth without
// changing anything asks nothing.
func optionsLost(profiles []localapi.NetworkProfile) []string {
	var out []string
	for _, p := range profiles {
		if len(p.Options) > 0 {
			out = append(out, networkLabel(p)+": "+strings.Join(p.Options, ", "))
		}
	}
	return out
}

// engineSection is Runs on: Kyokai Network, built in, or an official
// EasyTier core, downloaded as it is chosen. The list of cores is asked
// once the networks are loaded.
func (a *App) engineSection() {
	a.ensureSigs()
	ui.Watch(a.uiRev.Get, func(uint64, uint64) {
		a.mu.Lock()
		ask := a.net.loaded && !a.net.coresAsked
		a.mu.Unlock()
		if ask {
			a.loadCores()
		}
	})
	choicesAndLabels := func() ([]engineChoice, []string, string) {
		a.mu.Lock()
		st := a.net
		a.mu.Unlock()
		choices := engineChoices(st.easytier, st.cores)
		labels := make([]string, len(choices))
		cur := ""
		for i, e := range choices {
			labels[i] = e.label()
			if e.tag == st.easytier {
				cur = labels[i]
			}
		}
		return choices, labels, cur
	}
	curSig := syncedSignal(func() string {
		_, _, cur := choicesAndLabels()
		return cur
	}, a.uiRev)
	ui.Box().Style(style.Height(18), style.NoShrink(true))
	a.list("engine", func(r *rows) {
		r.row("net-engine", tile(navNetwork), setting{title: L.NetworkEngine(), about: L.NetworkEngineAbout(), more: L.NetworkEngineHint()}, func() {
			ui.Show(func() bool { return a.isBusy("cores") }, func() {
				busyMark(L.NetworkEngineDownloading(), busySize)
			})
			ui.Select(curSig, func() []string {
				a.uiRev.Get()
				_, labels, _ := choicesAndLabels()
				return labels
			}).Key("net-engine-sel").Style(style.Width(engineSelectW)).Disabled(func() bool {
				a.uiRev.Get()
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.busy["network"] || a.busy["cores"] || !a.net.loaded
			}).OnChange(func() {
				choices, labels, _ := choicesAndLabels()
				if i := slices.Index(labels, curSig.Peek()); i >= 0 {
					go a.setEngine(choices[i])
				}
			})
		})
	})
}

// loadCores asks which official cores are downloaded and downloadable (a
// request to GitHub through the engine).
func (a *App) loadCores() {
	a.mu.Lock()
	a.net.coresAsked = true
	client, gen := a.engineClientLocked()
	a.mu.Unlock()
	go func() {
		resp, err := client.Do(a.ctx, localapi.Request{Type: localapi.RequestCores})
		a.updateEngine(gen, func() {
			if err == nil && resp.Cores != nil {
				a.net.cores = resp.Cores
			}
		})
	}()
}

// setEngine runs the networks on what was chosen: back to Kyokai Network
// after a warning only when some network sets EasyTier options (which are
// removed); to a core not downloaded yet after downloading it.
// Notes: runs off the main thread (the warning is a dialog).
func (a *App) setEngine(e engineChoice) {
	a.mu.Lock()
	st := a.net
	a.mu.Unlock()
	if e.tag == st.easytier {
		return
	}
	redraw := func() { a.update(func() {}) } // the menu shows what is in use again
	if lost := optionsLost(st.profiles); e.tag == "" && len(lost) > 0 &&
		!a.confirm(L.NetworkEngineBackConfirm(strings.Join(lost, "\n")), L.NetworkEngineBack()) {
		redraw()
		return
	}
	if !e.installed {
		a.update(func() { a.busy["cores"] = true })
		resp, err := a.requestWith(localapi.Request{Type: localapi.RequestCoreInstall, Tag: e.tag})
		a.update(func() {
			delete(a.busy, "cores")
			if err == nil && resp.Cores != nil && a.net.cores != nil {
				a.net.cores.Installed = resp.Cores.Installed
			}
		})
		if err != nil {
			a.update(func() { a.setToast(L.NetworkEngineDownloadFailed(), true) })
			return
		}
	}
	tag := e.tag
	a.changeNetworks(localapi.Request{Type: localapi.RequestNetworkBackend, EasyTier: &tag}, func() {
		a.setToast(L.NetworkSaved(), false)
	})
}
