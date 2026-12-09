package gui

import (
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// paletteState is the search palette while it is open (doc/en-us/gui.md,
// "Windows"): the words typed and the result chosen.
type paletteState struct {
	open  bool
	query string
	sel   int
}

// paletteItem is one of the palette's results: its group, icon, title, the
// line under it, more words it is found by (a setting's), what Enter does
// to it in words (Open, Connect, Copy; "" for an action that only runs),
// and what it does.
type paletteItem struct {
	group, title, sub, words, hint string
	icon                           *ui.SVG
	do                             func()
}

// paletteGroupMax is how many results a group shows.
const paletteGroupMax = 6

// openPalette opens the search palette, empty.
func (a *App) openPalette() {
	a.mu.Lock()
	a.palette = paletteState{open: true}
	a.mu.Unlock()
	a.bumpUI()
}

// paletteItems are what the palette can find, by group: this device (the
// temporary password to copy and a new one, while it opens anything; the
// Device ID to copy), the panes open, the devices, actions — connect to a
// device (the + picker), a new AI task here, Settings, the sidebar hidden
// or shown, the appearance — and Settings' settings (settingsHits).
// Notes: the closures run on the main thread.
func (a *App) paletteItems() []paletteItem {
	a.mu.Lock()
	var st *localapi.Status
	if a.connected {
		st = a.status
	}
	var rows []deviceRow
	if st != nil {
		rows = deviceRows(st, a.prefs)
	}
	rail, hidden := a.prefs.SidebarRail, a.prefs.SidebarHidden
	a.mu.Unlock()
	var out []paletteItem
	if st != nil {
		this := L.HomeThisDevice()
		if st.PasswordMode != "none" && st.PasswordMode != "permanent" {
			out = append(out,
				paletteItem{group: this, title: L.HomeTemporaryPassword(), sub: strings.Repeat("•", 8), hint: L.ActionCopy(), icon: rowLock, do: func() {
					a.revealPassword(func(p string) {
						a.copyText(p)
						a.update(func() { a.setToast(L.Copied(), false) })
					})
				}},
				paletteItem{group: this, title: L.ActionNewPassword(), sub: L.HomeTemporaryPassword(), icon: rowRefresh, do: func() {
					go func() { _, _ = a.request(localapi.RequestPasswordRegenerate) }()
				}})
		}
		id := st.DeviceID
		out = append(out, paletteItem{group: this, title: L.HomeDeviceID(), sub: groupDigits(id), hint: L.ActionCopy(), icon: rowID, do: func() {
			a.copyText(id)
			a.update(func() { a.setToast(L.Copied(), false) })
		}})
	}
	tabs := a.allTabs()
	slices.SortFunc(tabs, func(x, y tab) int { return strings.Compare(x.tabTitle(), y.tabTitle()) })
	for _, v := range tabs {
		h := v.head()
		out = append(out, paletteItem{group: L.PaletteOpen(), title: h.title, sub: h.kind, hint: L.ActionOpen(), icon: h.icon, do: func() {
			if w := v.tabWindow(); w != nil {
				w.show(v)
			}
		}})
	}
	for _, r := range rows {
		sub := []string{groupDigits(r.id)}
		if r.session != nil && r.session.State == "connected" {
			sub = append(sub, L.CardConnected())
		}
		hint := L.ActionConnect()
		if a.tabFor(r.id) != nil {
			hint = L.ActionOpen()
		}
		out = append(out, paletteItem{group: L.HomeDevices(), title: deviceTitle(r.about, r.id), sub: strings.Join(sub, " · "), hint: hint, icon: kindDesktop, do: func() {
			a.connectDevice(r.id, "", r.about)
		}})
	}
	actions := L.PaletteActions()
	at, sidebar := "sidebar", L.SidebarHide()
	switch {
	case hidden:
		at, sidebar = "head-sidebar", L.SidebarShow()
	case rail:
		at, sidebar = "rail", L.SidebarShow()
	}
	out = append(out,
		paletteItem{group: actions, title: L.SidebarNew(), hint: L.ActionOpen(), icon: shellPlus, do: func() { a.openPicker(at, false, "", zoneMiddle) }},
		paletteItem{group: actions, title: L.AINewSession(), sub: L.PickThisComputer(), hint: L.ActionOpen(), icon: navAI, do: func() { a.openAISession("", "", "", nil, zoneMiddle) }},
	)
	if st != nil && st.Nanokvm != nil && st.Nanokvm.Video != "" && st.Nanokvm.Serial != "" {
		out = append(out, paletteItem{group: actions, title: L.ServiceNanokvm(), sub: L.PickThisComputer(), hint: L.ActionOpen(), icon: kindNanokvm, do: func() { a.openOwnNanokvm() }})
	}
	out = append(out,
		paletteItem{group: actions, title: L.NavSettings(), hint: L.ActionOpen(), icon: shellGear, do: func() { a.openSettings(pageGeneral) }},
		paletteItem{group: actions, title: sidebar, icon: shellSidebar, do: func() {
			if hidden {
				a.setSidebar(rail, false)
			} else {
				a.setSidebar(!rail, false)
			}
		}},
		paletteItem{group: actions, title: L.PaletteNavSidebar(), icon: shellSidebar, do: func() {
			a.setNavLayout("sidebar")
		}},
		paletteItem{group: actions, title: L.PaletteNavTop(), icon: shellSidebar, do: func() {
			a.setNavLayout("top")
		}},
	)
	for _, th := range []struct {
		theme, title string
		icon         *ui.SVG
	}{{"system", L.AppearanceFollow(), shellAuto}, {"light", L.AppearanceLight(), shellSun}, {"dark", L.AppearanceDark(), shellMoon}} {
		out = append(out, paletteItem{group: actions, title: th.title, icon: th.icon, do: func() {
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			p.Theme = th.theme
			ApplyTheme(th.theme)
			a.setPrefs(p)
		}})
	}
	for _, h := range settingsHits() {
		out = append(out, paletteItem{group: L.NavSettings(), title: h.title, sub: L.NavSettings() + " › " + pageName(h.page), words: h.words, hint: L.ActionOpen(), icon: shellGear, do: func() {
			a.openSettings(h.page)
			a.showSetting(h)
		}})
	}
	return out
}

// searchPalette is the palette's results for the words typed: the items
// with every word in their title, the line under it or their more words,
// ignoring case; within a group, titles that match first; groups in their
// order, each at most paletteGroupMax. With no words: everything but the
// settings.
func searchPalette(all []paletteItem, query string) []paletteItem {
	words := strings.Fields(strings.ToLower(query))
	var groups []string
	byGroup := map[string][2][]paletteItem{} // titles that match, then the rest
	for _, it := range all {
		if len(words) == 0 && it.group == L.NavSettings() {
			continue
		}
		title, rest := strings.ToLower(it.title), strings.ToLower(it.sub+" "+it.words)
		inTitle, inAny := true, true
		for _, w := range words {
			inTitle = inTitle && strings.Contains(title, w)
			inAny = inAny && (strings.Contains(title, w) || strings.Contains(rest, w))
		}
		if !inAny {
			continue
		}
		if !slices.Contains(groups, it.group) {
			groups = append(groups, it.group)
		}
		g := byGroup[it.group]
		if inTitle {
			g[0] = append(g[0], it)
		} else {
			g[1] = append(g[1], it)
		}
		byGroup[it.group] = g
	}
	var out []paletteItem
	for _, name := range groups {
		items := slices.Concat(byGroup[name][0], byGroup[name][1])
		out = append(out, items[:min(len(items), paletteGroupMax)]...)
	}
	return out
}

// paletteView is the search palette over the main window (doc/en-us/gui.md,
// "Windows"): a field, the results by group with the word typed marked, ↑
// and ↓ to choose, Enter or a click to open it (or copy it, for the
// password and the Device ID), Escape or a click outside to close.
func (a *App) paletteView() {
	a.ensureSigs()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.palette.open
	}, a.uiRev)
	ui.Watch(open.Get, func(on, prev bool) {
		if prev && !on {
			a.mu.Lock()
			was := a.palette.open
			a.palette = paletteState{}
			a.mu.Unlock()
			if was {
				a.bumpUI()
			}
		}
	})
	ui.DialogBase(open, func(back, panel ui.Element) {
		back.Style(s.Background(paletteScrim), s.Padding(paletteTop, 16, 16, 16), s.Justify(s.Start))
		panel.Style(
			s.Width(paletteW),
			s.Radius(paneRadius),
			s.Background(s.Palette.Background),
			s.BorderWidth(1),
			s.BorderColor(s.Palette.Border),
			s.Shadow(s.BoxShadow{X: 0, Y: 24, Blur: 64, Spread: 0, Color: sheetShadow}),
			s.Overflow(s.Clip),
		)
		a.mu.Lock()
		initP := a.palette
		a.mu.Unlock()
		qSig := ui.NewSignal(initP.query)
		selSig := ui.NewSignal(initP.sel)
		movedSig := ui.NewSignal(uint64(0))

		currentResults := func() []paletteItem {
			return searchPalette(a.paletteItems(), qSig.Peek())
		}
		run := func(it paletteItem) {
			open.Set(false)
			a.mu.Lock()
			a.palette = paletteState{}
			a.mu.Unlock()
			a.bumpUI()
			it.do()
		}
		move := func(step int) {
			res := currentResults()
			if len(res) == 0 {
				return
			}
			cur := min(max(selSig.Peek(), 0), len(res)-1)
			next := (cur + step + len(res)) % len(res)
			selSig.Set(next)
			a.mu.Lock()
			a.palette.sel = next
			a.mu.Unlock()
			bumpSignal(movedSig)
		}
		submit := func() {
			res := currentResults()
			if len(res) == 0 {
				return
			}
			cur := min(max(selSig.Peek(), 0), len(res)-1)
			run(res[cur])
		}

		ui.Column().Key("palette").Style(s.Width(s.Fill)).Children(func() {
			ui.Row().Key("palette-head").Style(s.Height(54), s.Padding(0, 16), s.Gap(10), s.Align(s.Center)).Children(func() {
				ui.Icon(shellSearch).Style(s.FontSize(navIconSize+2), s.TextColor(s.Palette.TextMuted))
				ui.TextInputBase(qSig).Placeholder(L.PaletteSearch()).OnSubmit(submit).Key("palette-in").Style(s.Grow(1), s.FontSize(sizeHeading)).Label(L.PaletteSearch()).AutoFocus().OnChange(func() {
					a.mu.Lock()
					a.palette.query, a.palette.sel = qSig.Peek(), 0
					a.mu.Unlock()
					selSig.Set(0)
				}).OnShortcut(0, ui.KeyDown, func() { move(1) }).
					OnShortcut(0, ui.KeyUp, func() { move(-1) }).
					OnShortcut(ui.Cmd, ui.KeyK, func() { open.Set(false) })
				keycap("Esc")
			})
			ui.Divider()
			ui.ScrollView().Key("palette-results").Style(s.Width(s.Fill), s.MaxHeight(paletteMaxH), s.Padding(4, 8, 8, 8), s.Gap(2)).Children(func() {
				ui.Dynamic(func() {
					q := qSig.Get()
					selRaw := selSig.Get()
					a.statusRev.Get()
					a.prefsRev.Get()
					results := searchPalette(a.paletteItems(), q)
					sel := min(max(selRaw, 0), max(len(results)-1, 0))
					if len(results) == 0 {
						ui.Text(L.PaletteNone()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 8))
					}
					group := ""
					for i, it := range results {
						it := it
						if it.group != group {
							group = it.group
							ui.Text(group).Style(s.FontSize(sizeSmall), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted), s.Padding(10, 8, 4, 8))
						}
						bgAttr := s.Hover(s.Background(s.Palette.SurfaceHover))
						if i == sel {
							bgAttr = s.Background(s.Palette.Accent.Alpha(0.12))
						}
						row := ui.ButtonBase().Key("palette-row-"+strconv.Itoa(i)).Style(s.Width(s.Fill), s.Radius(9), s.Padding(6, 8), bgAttr).Label(it.title)
						if i == sel {
							ui.WatchFunc(func() uint64 { return movedSig.Get() }, func(v, _ uint64) {
								if v > 0 {
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							}, nil)
						}
						row.Children(func() {
							ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center)).Children(func() {
								ui.Box().Style(s.Width(tileSize), s.Height(tileSize), s.NoShrink(true), s.Radius(8), s.Align(s.Center), s.Justify(s.Center), s.Background(tileBgColor)).Children(func() {
									ui.Icon(it.icon).Style(s.FontSize(navIconSize), s.TextColor(s.Palette.TextMuted))
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
									marked(it.title, q)
									if it.sub != "" {
										ui.Text(it.sub).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
									}
								})
								if i == sel {
									keycap(strings.TrimSpace("↵ " + it.hint))
								}
							})
						})
						row.OnClick(func() {
							run(it)
						})
					}
				})
			})
			ui.Divider()
			ui.Row().Key("palette-foot").Style(s.Padding(10, 16), s.Gap(14), s.Align(s.Center)).Children(func() {
				ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
					keycap("↑")
					keycap("↓")
					ui.Text(L.PaletteMove()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				})
				ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
					keycap("↵")
					ui.Text(L.ActionOpen()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				})
				ui.Box().Style(s.Grow(1))
				ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
					keycap(shortcutName("K"))
					ui.Text(L.PaletteAnywhere()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				})
			})
		})
	})
}

// marked is a result's title with the first word typed marked where it
// first shows (unmarked where lower case changes the title's length).
func marked(title, query string) {
	words := strings.Fields(strings.ToLower(query))
	lower := strings.ToLower(title)
	i := -1
	if len(words) > 0 && len(lower) == len(title) {
		i = strings.Index(lower, words[0])
	}
	if i < 0 {
		ui.Text(title).Style(s.SingleLine(true))
		return
	}
	n := len(words[0])
	ui.RichText(func() {
		ui.Text(title[:i])
		ui.Text(title[i:i+n]).Style(s.FontWeight(700), s.TextColor(s.Palette.Accent))
		ui.Text(title[i+n:])
	}).Style(s.SingleLine(true))
}

// keycap is a key's name in a small frame, as the palette shows its keys.
func keycap(key string) {
	ui.Text(key).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.NoWrap(true), s.Padding(1, 6), s.Radius(5), s.BorderWidth(1), s.BorderColor(s.Palette.Border))
}

// shortcutName is a shortcut with the platform's modifier, in its usual
// writing: ⌘K on macOS, Ctrl+K elsewhere.
func shortcutName(key string) string {
	if ui.Cmd == ui.Super {
		return "⌘" + key
	}
	return "Ctrl+" + key
}
