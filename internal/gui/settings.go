package gui

import (
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// openSettings opens the Settings sheet at a page.
func (a *App) openSettings(p page) {
	a.mu.Lock()
	a.settingsOpen, a.page, a.settingsFocus = true, p, settingsFocus{}
	a.mu.Unlock()
	a.bumpUI()
}

// covered reports whether something over the panes takes the keyboard, so
// that no pane grabs it: the Settings sheet, the tour, the search palette, the +
// picker, or a pane's menu or split list (menuOpened).
// Notes: nil-safe for view tests without an app.
func (a *App) covered() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settingsOpen || a.tour != nil || a.palette.open || a.picker.at != "" || a.paneMenu
}

// menuOpened notes that a pane's menu or split list opens: it takes the
// keyboard, so every grab ends at once (a native menu shows after this
// frame, and no frame need come while it is open) and none is taken until
// menuClosed. MyGo says when an item is chosen, not when a menu is
// dismissed: the pointer moving over a picture also counts as closed.
// Notes: call on the main thread; nil-safe for view tests without an app.
func (a *App) menuOpened() {
	if a == nil {
		return
	}
	a.mu.Lock()
	changed := !a.paneMenu
	a.paneMenu = true
	a.mu.Unlock()
	for _, t := range a.allTabs() {
		t.endGrab()
	}
	if changed {
		a.bumpUI()
	}
}

// menuClosed lets the panes grab the keyboard again (menuOpened).
// Notes: nil-safe.
func (a *App) menuClosed() {
	if a == nil {
		return
	}
	a.mu.Lock()
	changed := a.paneMenu
	a.paneMenu = false
	a.mu.Unlock()
	if changed {
		a.bumpUI()
	}
}

// settingsItem is a page of the Settings sheet's sections.
type settingsItem struct {
	page  page
	icon  *ui.SVG
	label string
}

// settingsSection is a group of the Settings sheet's sections.
type settingsSection struct {
	title string
	items []settingsItem
}

// settingsSections are the Settings sheet's sections, grouped: the app's
// own preferences, this computer, AI, and Kyokai itself.
func settingsSections() []settingsSection {
	return []settingsSection{
		{L.SettingsGroupPreferences(), []settingsItem{{pageGeneral, navGeneral, L.SettingsGeneral()}}},
		{L.SettingsGroupThisComputer(), []settingsItem{
			{pageAccess, navPermissions, L.NavAccess()},
			{pageNetwork, navNetwork, L.NavNetwork()},
			{pageSecurity, navSecurity, L.NavSecurityPrivacy()},
			{pageRunMode, rowServer, L.SettingsRunMode()},
		}},
		{L.SettingsGroupAI(), []settingsItem{{pageAI, navAI, L.AISources()}}},
		{"Kyokai", []settingsItem{{pageAbout, navAbout, L.NavAboutUpdates()}}},
	}
}

// pageName is a Settings page's name in its sections.
func pageName(p page) string {
	for _, s := range settingsSections() {
		for _, it := range s.items {
			if it.page == p {
				return it.label
			}
		}
	}
	return ""
}

// settingsSheet is Settings (doc/en-us/gui.md, "Settings"): the top layer,
// a sheet over the whole window, sidebar included, opened by the sidebar's
// gear and never part of a split; its sections on the left under a search
// field, the page chosen beside them. While it is up, its header ends with
// the window's buttons on Windows, as the panes' it covers did. Escape, a
// click outside or × closes it.
func (a *App) settingsSheet(win *mygo.Window) {
	a.ensureSigs()
	c := ui.Current()
	size := c.Size()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.settingsOpen
	}, a.uiRev)
	ui.Watch(open.Get, func(on, prev bool) {
		if prev && !on {
			a.mu.Lock()
			was := a.settingsOpen
			a.settingsOpen, a.settingsFocus, a.more = false, settingsFocus{}, ""
			a.mu.Unlock()
			if was {
				a.bumpUI()
			}
		}
	})
	ui.DialogBase(open, func(back, panel ui.Element) {
		back.Style(style.Background(sheetScrim), style.Padding(sheetTop, sheetX, sheetBottom, sheetX))
		panel.Style(
			style.Radius(paneRadius),
			style.Background(style.Palette.Background),
			style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 30, Spread: 0, Color: sheetShadow}),
			style.Overflow(style.Clip),
		)
		ui.Column().Key("sheet").Style(style.Dynamic(func() style.Attr {
			sz := size.Get()
			return style.Of(
				style.Width(max(sz.Width-2*sheetX, 560)),
				style.Height(max(sz.Height-sheetTop-sheetBottom, 400)),
			)
		})).Children(func() {
			ui.Row().Key("sheet-head").Style(style.Height(sheetHeaderH), style.NoShrink(true), style.Padding(0, 12, 0, 20), style.Align(style.Center)).Children(func() {
				ui.Text(L.NavSettings()).Style(style.FontSize(sizeHeading), style.FontWeight(style.Bold), style.Grow(1))
				iconButton("sheet-close", paneClose, L.ActionClose(), func() {
					open.Set(false)
				})
			})
			ui.Divider()
			ui.Row().Key("sheet-body").Style(style.Grow(1), style.MinHeight(0), style.Align(style.Stretch)).Children(func() {
				ui.ScrollView().Key("sheet-nav").Style(style.Width(settingsNavW), style.NoShrink(true), style.Padding(14, 12), style.Gap(2)).Children(func() {
					a.settingsNav()
				})
				ui.Box().Style(style.Width(1), style.NoShrink(true), style.Background(style.Palette.Border))
				ui.Column().Key("sheet-page").Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.DynamicOn(func() page {
						a.uiRev.Get()
						a.prefsRev.Get()
						a.mu.Lock()
						defer a.mu.Unlock()
						if a.protected() {
							return pageAI
						}
						return a.page
					}, func(pg page) {
						a.pageView(pg)
					})
				})
			})
		})
	})
	// The window's buttons stay where the top-right pane's header holds
	// them, above the dimmed window: never beside the sheet's ×, where
	// closing Settings could close the window instead.
	if ownWindowButtons {
		ui.Show(open, func() {
			ui.Overlay(func() {
				ui.Row().Key("sheet-win").Style(style.Position(style.Absolute), style.Top(paneMargin+(paneHeaderH-winButtonH)/2), style.Right(2*paneMargin), style.Gap(4)).Children(func() {
					windowButtons("sheet-win", win, true)
				})
			})
		})
	}
}

// settingsNav is the sheet's navigation: the search field, then the
// sections, or while it holds words the settings they find, each with
// its page.
func (a *App) settingsNav() {
	a.ensureSigs()
	qSig := syncedSignal(func() string {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.settingsQuery
	}, a.uiRev)
	ui.Row().Key("sheet-search").Style(style.Height(34), style.NoShrink(true), style.Gap(8), style.Padding(0, 10), style.Radius(9), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Margin(0, 0, 6, 0)).Children(func() {
		ui.Icon(shellSearch).Style(style.FontSize(sizeSmall+2), style.TextColor(style.Palette.TextMuted))
		ui.TextInputBase(qSig).Placeholder(L.SettingsSearch()).Key("sheet-search-in").Style(style.Grow(1)).Label(L.SettingsSearch()).OnChange(func() {
			a.mu.Lock()
			a.settingsQuery = qSig.Peek()
			a.mu.Unlock()
		})
	})
	ui.Dynamic(func() {
		q := qSig.Get()
		a.uiRev.Get()
		a.prefsRev.Get()
		a.mu.Lock()
		pg, protected := a.page, a.protected()
		a.mu.Unlock()
		if strings.TrimSpace(q) != "" {
			hits := searchSettings(settingsHits(), q)
			if protected {
				hits = slices.DeleteFunc(hits, func(h settingsHit) bool { return h.page != pageAI })
			}
			if len(hits) == 0 {
				ui.Text(L.SettingsSearchNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Padding(10))
			}
			for i, h := range hits {
				h := h
				row := ui.ButtonBase().Key("sheet-hit-"+strconv.Itoa(i)).Style(
					style.Width(style.Fill), style.Radius(8), style.Padding(6, 10),
					style.Hover(style.Background(style.Palette.SurfaceHover)),
				).Label(h.title)
				row.Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
						ui.Text(h.title).Style(style.SingleLine(true))
						ui.Text(pageName(h.page)).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
				})
				row.OnClick(func() {
					a.showSetting(h)
				})
			}
			return
		}
		for _, sec := range settingsSections() {
			// Protected mode leaves only the AI settings.
			if protected && !slices.ContainsFunc(sec.items, func(it settingsItem) bool { return it.page == pageAI }) {
				continue
			}
			ui.Text(sec.title).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted), style.Padding(12, 10, 4, 10))
			for _, it := range sec.items {
				it := it
				active := it.page == pg
				fg := style.Palette.TextMuted
				bgAttr := style.Hover(style.Background(style.Palette.SurfaceHover.Alpha(0.6)))
				if active {
					fg = style.Palette.Text
					bgAttr = style.Background(style.Palette.SurfaceHover)
				}
				row := ui.ButtonBase().Key("sheet-nav-"+strconv.Itoa(int(it.page))).Style(
					style.Height(sbRowH), style.Width(style.Fill), style.Radius(8), style.Padding(0, 10), bgAttr,
				).Label(it.label)
				row.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center)).Children(func() {
						ui.Icon(it.icon).Style(style.FontSize(navIconSize), style.TextColor(fg))
						ui.Text(it.label).Style(style.TextColor(fg), style.SingleLine(true))
					})
				})
				row.OnClick(func() {
					a.mu.Lock()
					a.page, a.settingsFocus = it.page, settingsFocus{}
					a.mu.Unlock()
					a.bumpUI()
				})
			}
		}
	})
}

// settingsFocus is the setting a search hit leads to: its title, until
// when its row stays tinted, and whether its page has scrolled it into
// view yet.
type settingsFocus struct {
	title string
	until time.Time
	shown bool
}

// focusTime is how long a setting found by search stays tinted.
const focusTime = 2 * time.Second

// showSetting opens a setting search found: its page, scrolled to it, the
// setting tinted for a moment (until the first frame after focusTime).
func (a *App) showSetting(h settingsHit) {
	a.mu.Lock()
	a.page, a.settingsFocus = h.page, settingsFocus{title: h.title, until: time.Now().Add(focusTime)}
	a.mu.Unlock()
	a.bumpUI()
	time.AfterFunc(focusTime+50*time.Millisecond, func() {
		a.later(func() { a.bumpUI() })
	})
}

// focused reports whether a setting is the one a search hit leads to and
// still tinted, and whether it is to scroll into view in this frame (only
// once).
func (a *App) focused(title string) (hit, scroll bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.settingsFocus.title == "" || a.settingsFocus.title != title {
		return false, false
	}
	scroll = !a.settingsFocus.shown
	a.settingsFocus.shown = true
	return time.Now().Before(a.settingsFocus.until), scroll
}

// settingsPage is a page of Settings: its title, one sentence on what it
// is for, then its sections, as wide as settingsPageW at most.
func settingsPage(title, about string, body func()) {
	ui.Column().Key("settings-page").Style(style.Width(style.Fill), style.MaxWidth(settingsPageW)).Children(func() {
		ui.Text(title).Style(style.FontSize(sizePageTitle), style.FontWeight(style.Bold))
		if about != "" {
			ui.Text(about).Style(style.TextColor(style.Palette.TextMuted), style.Margin(4, 0, 0, 0))
		}
		body()
	})
}

// sectionHead is a section's title on a Settings page, muted, with aside
// on its right (a note or a button; nil for none). A search hit on the
// title scrolls it into view.
func (a *App) sectionHead(key, title string, aside func()) {
	a.ensureSigs()
	head := ui.Row().Key(key+"-head").Style(style.Width(style.Fill), style.MinHeight(28), style.Align(style.Center), style.Padding(18, 4, 8, 4), style.Gap(gap))
	ui.WatchFunc(func() uint64 { return a.uiRev.Get() }, func(_, _ uint64) {
		if _, scroll := a.focused(title); scroll {
			head.ScrollIntoView(ui.ScrollIntoViewOptions{})
		}
	}, nil)
	head.Children(func() {
		ui.Text(title).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted), style.Grow(1))
		if aside != nil {
			aside()
		}
	})
}

// section is a titled group of rows on a Settings page: its head
// (sectionHead), then its rows in one rounded list (list).
func (a *App) section(key, title string, aside func(), body func(r *rows)) {
	a.sectionHead(key, title, aside)
	a.list(key, body)
}

// list is rows in one rounded list, a line between each: lighter than the
// sheet in the dark theme, as white as it in the light one, with a border.
func (a *App) list(key string, body func(r *rows)) {
	c := ui.Current()
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.Gap(1), style.Radius(listRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Overflow(style.Clip),
		style.Dynamic(func() style.Attr {
			if c.Theme().Dark {
				return style.Background(style.Palette.Surface)
			}
			return style.Background(style.Palette.Background)
		}),
	).Dividers(style.Rule{Width: 1, Color: style.Palette.Border}).Children(func() {
		body(&rows{a: a})
	})
}

// rows adds a list's rows (App.list), separated by the list's Dividers.
type rows struct {
	a *App
}

// setting is a row's words: its title; its one sentence, in col when set,
// else muted; and the longer explanation How it works opens ("" for none).
type setting struct {
	title, about, more string
	col                style.Color
}

// lead is what a row starts with: an icon in a tile, a letter, or a
// device's avatar.
type lead func()

// tileBgColor is a tile's face in light and dark themes.
var tileBgColor = style.LightDark(style.RGBA(9, 9, 11, 0.045), style.RGBA(255, 255, 255, 0.06))

// tile is an icon in a rounded tile, as a row starts.
func tile(icon *ui.SVG) lead {
	return func() {
		ui.Box().Style(style.Width(tileSize), style.Height(tileSize), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(tileBgColor)).Children(func() {
			ui.Icon(icon).Style(style.FontSize(navIconSize), style.TextColor(style.Palette.TextMuted))
		})
	}
}

// letterTile is a name's first letter in a tile, as a provider's row
// starts.
func letterTile(name string) lead {
	return func() {
		letter := "?"
		if r := []rune(strings.TrimSpace(name)); len(r) > 0 {
			letter = strings.ToUpper(string(r[0]))
		}
		ui.Box().Style(style.Width(tileSize), style.Height(tileSize), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(tileBgColor)).Children(func() {
			ui.Text(letter).Style(style.FontWeight(style.Bold), style.TextColor(style.Palette.TextMuted))
		})
	}
}

// avatarLead is a device's avatar, as a device's row starts.
func avatarLead(about localapi.About) lead {
	return func() { deviceAvatar(about) }
}

// tileBackground is a tile's face: a shade off whatever it sits on — on
// white the light theme's surface, on a card's surface a little darker.
func tileBackground(t *ui.Theme) style.Color {
	if t.Dark {
		return style.RGBA(255, 255, 255, 0.06)
	}
	return style.RGBA(9, 9, 11, 0.045)
}

// row is one setting: what it starts with (nil for nothing), its words,
// and its control on the right (nil for none). A search hit on it scrolls
// it into view and tints it for a moment.
func (r *rows) row(key string, ld lead, s setting, control func()) {
	r.a.ensureSigs()
	hitSig := ui.NewSignal(false)
	e := ui.Row().Key(key).Style(
		style.Width(style.Fill), style.MinHeight(rowMinH), style.Padding(9, 16), style.Gap(14), style.Align(style.Center),
		style.Dynamic(func() style.Attr {
			if hitSig.Get() {
				return style.Background(style.Palette.Accent.Alpha(0.1))
			}
			return style.Attr{}
		}),
	)
	ui.WatchFunc(func() uint64 { return r.a.uiRev.Get() }, func(_, _ uint64) {
		hit, scroll := r.a.focused(s.title)
		hitSig.Set(hit)
		if hit && scroll {
			e.ScrollIntoView(ui.ScrollIntoViewOptions{})
		}
	}, nil)
	e.Children(func() {
		if ld != nil {
			ld()
		}
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2), style.Align(style.Start)).Children(func() {
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.MinWidth(0)).Children(func() {
				ui.Text(s.title).Style(style.FontWeight(500), style.MinWidth(0))
				if s.more != "" {
					r.a.howItWorks(key+"-more", s.more)
				}
			})
			if s.about != "" {
				col := s.col
				if !col.IsSet() {
					col = style.Palette.TextMuted
				}
				ui.Text(s.about).Style(style.FontSize(sizeSmall), toneTextColor(col))
			}
		})
		if control != nil {
			control()
		}
	})
}

// block is a row of free content across the list: a form, a list of
// devices, a key shown once.
func (r *rows) block(key string, body func()) {
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Padding(12, 16), style.Gap(gap)).Children(body)
}

// howItWorks is a row's "How it works": a small ⓘ beside its title that
// opens its longer explanation in a popover.
func (a *App) howItWorks(key, text string) {
	a.ensureSigs()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.more == key
	}, a.uiRev)
	ui.Watch(open.Get, func(on, prev bool) {
		if prev == on {
			return
		}
		a.mu.Lock()
		switch {
		case on:
			a.more = key
		case a.more == key:
			a.more = ""
		}
		a.mu.Unlock()
	})
	b := ui.ButtonBase().Key(key).Style(
		style.Width(20), style.Height(20), style.Radius(10), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Dynamic(func() style.Attr {
			if open.Get() {
				return style.Background(style.Palette.SurfaceHover)
			}
			return style.Attr{}
		}),
	).Label(L.HowItWorks()).Tooltip(L.HowItWorks()).OnClick(func() {
		open.Set(!open.Peek())
	})
	b.Children(func() { ui.Icon(navAbout).Style(style.FontSize(sizeSmall+2), style.TextColor(style.Palette.TextMuted)) })
	ui.Popover(b, open, func(panel ui.Element) {
		ui.Text(text).Style(style.FontSize(sizeSmall), style.MaxWidth(moreW))
	})
}

// toggleTile is a permission as a tile that toggles: its icon and name,
// in the accent's tint with a check while on.
func toggleTile(key string, icon *ui.SVG, label string, on *ui.Signal[bool], disabled func() bool, onChange func(bool)) {
	c := ui.Current()
	b := ui.ToggleBase(on).Key(key).Style(
		style.Height(permTileH), style.Radius(11), style.Padding(10, 12), style.BorderWidth(1),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		style.Dynamic(func() style.Attr {
			if on.Get() {
				return style.Of(style.BorderColor(style.Palette.Accent), style.Background(style.Palette.Accent.Alpha(0.12)))
			}
			face := style.Palette.Background
			if c.Theme().Dark {
				face = style.Palette.Surface
			}
			return style.Of(style.BorderColor(style.Palette.Border), style.Background(face))
		}),
	).Label(label).OnChange(func() {
		if onChange != nil {
			onChange(on.Peek())
		}
	})
	if disabled != nil {
		b.Disabled(disabled)
	}
	b.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Justify(style.SpaceBetween)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				ui.Icon(icon).Style(style.FontSize(navIconSize+2), style.Dynamic(func() style.Attr {
					if on.Get() {
						return style.TextColor(style.Palette.Accent)
					}
					return style.TextColor(style.Palette.TextMuted)
				}))
				ui.Box().Style(style.Grow(1))
				ui.Show(on, func() {
					ui.Box().Style(style.Width(16), style.Height(16), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(style.Palette.Accent)).Children(func() {
						ui.Icon(rowCheck).Style(style.FontSize(10), style.TextColor(style.Palette.AccentText))
					})
				})
			})
			ui.Text(label).Style(style.FontSize(sizeSmall), style.SingleLine(true))
		})
	})
}

// settingsHit is a setting search finds: the page it is on, its title
// (a row's or a section's), and more words that find it.
type settingsHit struct {
	page  page
	title string
	words string
}

// settingsHits are the settings search finds: every row with a fixed title,
// and the sections whose rows are the user's own (networks, keys, devices,
// providers), with the words of their buttons. Each one shows on its page
// (TestSettingsHitsShow).
func settingsHits() []settingsHit {
	join := func(words ...string) string { return strings.Join(words, " ") }
	var grants []string
	for _, p := range allPermissions {
		grants = append(grants, permissionShort(p), permissionLabel(p))
	}
	hits := []settingsHit{
		{pageGeneral, L.SettingsLanguage(), L.SettingsLanguageAbout()},
		{pageGeneral, L.SettingsTheme(), join(L.SettingsThemeAbout(), L.ThemeSystem(), L.ThemeLight(), L.ThemeDark())},
		{pageGeneral, L.SettingsNavLayout(), join(L.SettingsNavLayoutAbout(), L.SettingsNavSidebar(), L.SettingsNavTop())},
		{pageGeneral, L.SettingsOpenAtLogin(), L.SettingsOpenAtLoginHint()},
		{pageGeneral, L.SettingsStartHidden(), L.SettingsStartHiddenAbout()},
		{pageGeneral, L.SettingsCloseButton(), join(L.SettingsCloseButtonAbout(), L.CloseHide(), L.CloseQuit())},
		{pageGeneral, L.TourAgain(), join(L.TourAgainAbout(), L.TourAgainShow())},
		{pageGeneral, L.TermLight(), join(L.SectionTerminal(), L.SettingsTermAbout(), L.TermThemeKyokai())},
		{pageGeneral, L.TermDark(), L.SectionTerminal()},
		{pageGeneral, L.TermFont(), L.TermFontSystem()},
		{pageGeneral, L.TermSize(), L.SectionTerminal()},
		{pageGeneral, L.TermCursor(), join(L.TermCursorBlock(), L.TermCursorBar(), L.TermCursorUnderline())},
		{pageGeneral, L.TermBlink(), join(L.TermBlinkOn(), L.TermBlinkOff())},
		{pageAccess, L.SignInTemporary(), L.SignInTemporaryAbout()},
		{pageAccess, L.PermanentTitle(), L.PermanentSetAbout()},
		{pageAccess, L.SignInKeys(), join(L.KeysAuthorize(), L.KeysPair())},
		{pageAccess, L.WithoutAskingTitle(), L.WithoutAskingAbout()},
		{pageAccess, L.PasswordGrantsTitle(), join(grants...)},
		{pageAccess, L.ServicePortsTitle(), join(L.ServiceSSH(), L.ServiceRDP(), L.ServiceVNC())},
		{pageAccess, L.WatchersTitle(), L.PermSeeStatus()},
		{pageAccess, L.TrustedTitle(), L.TrustedHint()},
		{pageAccess, L.SettingsSoundSource(), L.SoundSourceAbout()},
		{pageNetwork, L.NetworkTitle(), join(L.NetworkAdd(), L.NetworkJoin())},
		{pageNetwork, L.ByAddressTitle(), L.ByAddressAbout()},
		{pageNetwork, L.NetworkDirect(), L.NetworkDirectAbout()},
		{pageNetwork, L.NetworkLatencyFirst(), L.NetworkLatencyFirstHint()},
		{pageSecurity, L.HomeDeviceID(), L.IdentityIDAbout()},
		{pageSecurity, L.SettingsName(), L.SettingsNameAbout()},
		{pageSecurity, L.SettingsNamePublish(), L.SettingsNamePublishAbout()},
		{pageSecurity, L.IdentityFingerprint(), ""},
		{pageSecurity, L.BackupTitle(), join(L.BackupAbout(), L.ActionBackUp(), L.ActionRestore())},
		{pageSecurity, L.ResetTitle(), L.ResetAbout()},
		{pageSecurity, L.KeysMineTitle(), join(L.KeysGenerate(), L.KeysImport())},
		{pageSecurity, L.SavedTitle(), L.SavedForgetAll()},
		{pageSecurity, L.RequirePQTitle(), L.RequirePQAbout()},
		{pageSecurity, L.SettingsHideFromCapture(), L.HideFromCaptureAbout()},
		{pageSecurity, L.NoLogsTitle(), L.NoLogsAbout()},
		{pageSecurity, L.StorageSecrets(), ""},
		{pageSecurity, L.ProtectedTitle(), L.ProtectedAbout()},
		{pageRunMode, L.RunModeUser(), L.RunModeUserAbout()},
		{pageRunMode, L.RunModeFollow(), L.RunModeFollowAbout()},
		{pageRunMode, L.RunModeBackground(), L.RunModeBackgroundAbout()},
		{pageAI, L.AIModel(), L.AIModelAbout()},
		{pageAI, L.AIApproval(), L.AIApprovalAbout()},
		{pageAI, L.AISources(), L.AIAddSource()},
		{pageAI, L.AIWhoMay(), L.AIWhoMayAbout()},
		{pageAbout, L.SettingsLicenses(), L.AboutLicense()},
		{pageAbout, L.SettingsDiagnostics(), join(L.DiagLogs(), L.ActionSaveLogs(), L.StorageLocation())},
	}
	if mygo.Updater.Enabled() {
		hits = append(hits, settingsHit{pageAbout, L.SettingsCheckAppUpdates(), join(L.ActionCheckAppUpdate(), L.SectionUpdates())},
			settingsHit{pageAbout, L.SettingsAutoInstall(), join(L.AutoInstallIdle(), L.AutoInstallDaily())})
	}
	if runtime.GOOS == "darwin" {
		hits = append(hits, settingsHit{pageAccess, L.PermissionsTitle(),
			join(L.PermissionScreen(), L.PermissionAccessibility(), L.PermissionInputMonitoring(), L.PermissionKeychain())})
	}
	return hits
}

// searchSettings lists the settings whose title or words hold every word of
// q, ignoring case, titles that match first.
func searchSettings(all []settingsHit, q string) []settingsHit {
	words := strings.Fields(strings.ToLower(q))
	var byTitle, byWords []settingsHit
	for _, h := range all {
		title, more := strings.ToLower(h.title), strings.ToLower(h.words)
		inTitle, inAny := true, true
		for _, w := range words {
			inTitle = inTitle && strings.Contains(title, w)
			inAny = inAny && (strings.Contains(title, w) || strings.Contains(more, w))
		}
		switch {
		case inTitle:
			byTitle = append(byTitle, h)
		case inAny:
			byWords = append(byWords, h)
		}
	}
	return slices.Concat(byTitle, byWords)
}
