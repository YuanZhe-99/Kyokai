package gui

import (
	"image"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// homeKey is Home's tabKey.
const homeKey = "home"

// homeTab is Home as a pane of the main window (doc/en-us/gui.md,
// "Windows"): This device, connecting to another, and the recent devices
// (homeView). It is no connection: it never goes live, and closing its pane
// only takes it out of view until the sidebar's Home shows it again.
type homeTab struct{ app *App }

// tabKey is homeKey.
func (h *homeTab) tabKey() string { return homeKey }

// tabTitle is "Home".
func (h *homeTab) tabTitle() string { return L.NavHome() }

// head is Home's icon and name.
func (h *homeTab) head() paneHead { return paneHead{icon: navHome, title: L.NavHome()} }

// tabWindow is the main window, which Home never leaves.
func (h *homeTab) tabWindow() *viewerWindow { return h.app.main }

// setTabWindow does nothing: Home stays in the main window.
func (h *homeTab) setTabWindow(*viewerWindow) {}

// view is the Home page.
func (h *homeTab) view() { h.app.pageView(pageHome) }

// live is false: Home is no connection.
func (h *homeTab) live() bool { return false }

// disconnect does nothing.
func (h *homeTab) disconnect() {}

// syncGrab does nothing: Home takes no keys for another computer.
func (h *homeTab) syncGrab(bool) {}

// endGrab does nothing.
func (h *homeTab) endGrab() {}

// setFront does nothing: Home exchanges no clipboard.
func (h *homeTab) setFront(bool) {}

// shellView is the main window (doc/en-us/gui.md, "Windows"): the sidebar
// on the window's material, and beside it the cards that need the user
// (connection requests, a connection here) above the group shown; the
// Settings sheet over everything while open. In protected mode one pane:
// the host's safety controls and the card that unlocks protected mode.
func (a *App) shellView(vw *viewerWindow) {
	c := ui.Current()
	a.ensureSigs()
	mode := func() string {
		a.uiRev.Get()
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour != nil && !a.tour.replay {
			return "tour"
		}
		if a.protected() {
			return "protected"
		}
		return "normal"
	}
	ui.DynamicOn(mode, func(m string) {
		switch m {
		case "tour":
			a.tourShell(vw)
		case "protected":
			ui.Row().Key("protected-shell").Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
				// On macOS the traffic lights keep a strip of the window's material,
				// as wide as the rail: MyGo places them only as the window opens, so
				// they stay where the main window has them.
				ui.Show(func() bool { return c.TitleBar().Get().Left > 0 }, func() {
					ui.Box().Key("protected-lights").Style(s.Width(func() float32 {
						return railMacWidth(c.TitleBar().Get())
					}), s.NoShrink(true), s.Height(s.Fill)).DragWindow()
				})
				ui.Column().Key("protected").Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill), s.Padding(func() s.Edges {
					left := paneMargin
					if c.TitleBar().Get().Left > 0 {
						left = paneMargin / 2
					}
					return s.Edges{Top: paneMargin, Right: paneMargin, Bottom: paneMargin, Left: left}
				})).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Radius(paneCorner(runtime.GOOS)), s.Overflow(s.Clip), s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border)).Children(func() {
						ui.Row().Key("protected-head").Style(s.Height(paneHeaderH), s.NoShrink(true), s.Width(s.Fill), s.Padding(0, 8, 0, 14), s.Gap(4), s.Align(s.Center)).Children(func() {
							ui.Icon(navSecurity).Style(s.FontSize(navIconSize), s.TextColor(s.Palette.TextMuted))
							ui.Text(L.ProtectedTitle()).Style(s.FontSize(sizeBody), s.FontWeight(s.Bold))
							ui.Box().Style(s.Grow(1), s.Height(s.Fill)).DragWindow()
							windowButtons("protected-win", vw.win, false)
						})
						ui.Column().Key("protected-cards").Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(8, 20, 0, 20), s.Gap(gap)).Children(func() {
							a.requestsView()
							a.hostBanner()
							a.protectedCard()
						})
						a.toastView()
					})
				})
			})
		default:
			navMode := func() string {
				a.prefsRev.Get()
				return a.effectiveNavLayout()
			}
			ui.DynamicOn(navMode, func(layout string) {
				if layout == "top" {
					ui.Column().Key("shell-top").Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
						a.topTabsView(vw)
						ui.Column().Key("main").Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Padding(0, paneMargin/2, paneMargin/2, paneMargin/2)).Children(func() {
							a.bannersView()
							vw.panesView()
							a.toastView()
						})
					})
					return
				}
				ui.Row().Key("shell").Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
					a.sidebarView(vw)
					ui.Column().Key("main").Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Padding(func() s.Edges {
						a.prefsRev.Get()
						a.mu.Lock()
						hidden := a.prefs.SidebarHidden
						a.mu.Unlock()
						left := float32(0)
						if hidden {
							left = paneMargin / 2
						}
						return s.Edges{Top: paneMargin / 2, Right: paneMargin / 2, Bottom: paneMargin / 2, Left: left}
					})).Children(func() {
						a.bannersView()
						vw.panesView()
						a.toastView()
					})
				})
			})
			a.settingsSheet(vw.win)
			a.tourSheet(vw.win)
			// Ctrl+K (⌘K) opens search and closes it, unless the keys go to
			// another computer.
			ui.Shortcut(ui.Cmd, ui.KeyK, func() {
				if vw.keysAway() {
					return
				}
				a.mu.Lock()
				a.palette = paletteState{open: !a.palette.open}
				a.mu.Unlock()
				a.bumpUI()
			})
			a.paletteView()
		}
	})
}

// bannersView is what needs the user whatever shows: the connection
// requests waiting for them, a device connected here, and any leftover
// legacy AI data notice — each a card of its own (noticeCard).
func (a *App) bannersView() {
	ui.Column().Key("banners").Style(s.Width(s.Fill), s.NoShrink(true)).Children(func() {
		a.requestsView()
		a.hostBanner()
		a.legacyAIBanner()
	})
}

// legacyAIBanner informs the user when leftover local files, saved API keys,
// or preference fields from the discontinued AI Computer Use feature remain
// on disk, with an explicit Clean up button. Shows nothing when none remain.
func (a *App) legacyAIBanner() {
	a.ensureSigs()
	ui.Show(func() bool {
		a.statusRev.Get()
		a.prefsRev.Get()
		a.uiRev.Get()
		return a.hasLegacyAI()
	}, func() {
		a.noticeCard("legacy-ai-card", s.Palette.Warning, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
					ui.Text(L.LegacyAiTitle()).Style(s.FontWeight(s.Bold))
					ui.Text(L.LegacyAiBody()).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
				})
				ui.Button(L.LegacyAiClean()).Key("legacy-ai-clean").Disabled(func() bool {
					return a.isBusy("legacy-ai")
				}).OnClick(func() {
					a.cleanLegacyAI()
				})
			})
		})
	})
}

// noticeCard is one of the cards above the panes (bannersView), or above
// protected mode's session: a pane of its own, with the panes' margin
// round it so that its edges and the gaps line up with theirs; tinted with
// tone and edged in it when one is given — the accent for a decision the
// user makes, the warning colour for someone at work on this computer.
func (a *App) noticeCard(key string, tone s.Color, body func()) {
	ui.Column().Key(key).Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(paneMargin/2)).Children(func() {
		borderCol := s.Palette.Border
		if tone.A != 0 {
			borderCol = tone
		}
		card := ui.Column().Key(key+"-card").Style(
			s.Width(s.Fill), s.Radius(paneCorner(runtime.GOOS)), s.Overflow(s.Clip),
			s.Background(s.Palette.Background),
			s.BorderWidth(1), s.BorderColor(borderCol),
			s.Shadow(s.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: 0, Color: paneShadow}),
		)
		if tone.A == 0 {
			card.Style(s.Padding(noticePadY, noticePadX), s.Gap(10)).Children(body)
			return
		}
		card.Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Padding(noticePadY, noticePadX), s.Gap(10), s.Background(tone.Alpha(0.08))).Children(body)
		})
	})
}

// noticeIcon is the icon a card above the panes starts with when no device
// does: in the card's tone (the muted text's without one), on a round tile
// as large as a device's avatar.
func noticeIcon(icon *ui.SVG, tone s.Color) {
	fg, face := tone, tone.Alpha(0.14)
	if tone.A == 0 {
		fg, face = s.Palette.TextMuted, tileBgColor
	}
	ui.Box().Style(s.Width(avatarSize), s.Height(avatarSize), s.NoShrink(true), s.Radius(avatarSize/2), s.Align(s.Center), s.Justify(s.Center), s.Background(face)).Children(func() {
		ui.Icon(icon).Style(s.FontSize(navIconSize+2), s.TextColor(fg))
	})
}

// sbEntry is a sidebar entry: a group's panes in reading order, whether it
// shows, and the pane in focus in it.
type sbEntry struct {
	g     *group
	tabs  []tab
	shown bool
	focus tab
}

// entries are the main window's groups for its sidebar.
func (vw *viewerWindow) entries() []sbEntry {
	vw.mu.Lock()
	defer vw.mu.Unlock()
	out := make([]sbEntry, 0, len(vw.groups))
	for _, g := range vw.groups {
		out = append(out, sbEntry{g: g, tabs: g.split.shownTabs(), shown: g == vw.cur, focus: g.split.focus})
	}
	return out
}

// homeAlone reports whether an entry is Home by itself, which the sidebar's
// Home row stands for.
func (e sbEntry) homeAlone() bool {
	if len(e.tabs) != 1 {
		return false
	}
	_, ok := e.tabs[0].(*homeTab)
	return ok
}

// groupName names a group of several panes by its devices, as "Studio Mac +
// NUC".
func groupName(tabs []tab) string {
	var names []string
	for _, t := range tabs {
		if n := t.head().title; !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return strings.Join(names, " + ")
}

// effectiveNavLayout returns the active desktop navigation layout:
// "top" for the horizontal top tab bar, or "sidebar" (default).
func (a *App) effectiveNavLayout() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.prefs.NavLayout == "top" {
		return "top"
	}
	return "sidebar"
}

// setNavLayout switches between "sidebar" and "top" tab-bar navigation and
// persists the choice in gui.json.
func (a *App) setNavLayout(layout string) {
	if layout != "top" {
		layout = "sidebar"
	}
	a.mu.Lock()
	p := a.prefs
	p.NavLayout = layout
	a.mu.Unlock()
	a.setPrefs(p)
}

// tabFit is what decides whether the pane shown keeps its controls in its top
// tab (doc/en-us/gui.md, "Top tabs"): widths as laid out in the last frame,
// each the same whichever row holds the controls, so that moving them never
// changes the answer by itself.
type tabFit struct {
	// room is the tabs' list and the empty part after it, with the controls
	// added back while they widen a tab outside that list (Home's), less
	// what the networks' state may still grow by.
	room float32
	// active is the shown tab's own width, without the controls, when it is
	// in the list; 0 for Home's.
	active float32
	// others are the other tabs in the list by their icons alone
	// (iconsWidth), with their gaps.
	others float32
	// controls is the controls' width in the tab; 0 while it is not known.
	controls float32
}

// controlsInTab decides whether the pane shown keeps its controls in its tab:
// they stay while the bar holds the tab with them, the other tabs by their
// icons and barDragRoom to move the window by, so that the other tabs lose
// their names and their × before the controls go, and go into the More menu
// only after; they go there only with tabCtlSlack more, so that they never
// go back and forth.
// Inputs: prev, whether they are there now; f, the widths.
// Notes: what a pane needs before it may (one pane shown, the toolbar's
// width known) and when nothing changes (a menu open) is the caller's.
func controlsInTab(prev bool, f tabFit) bool {
	if f.controls <= 0 {
		return false
	}
	need := f.active + f.controls + f.others + barDragRoom
	if prev {
		return f.room >= need
	}
	return f.room >= need+tabCtlSlack
}

// topBarMetrics is titleBarMetrics for the top tab bar, with the room below
// its tabs evened with the room above: the panes under it keep half a pane
// margin of their own, which used to come on top of the bar's bottom padding,
// so a tab sat 3 points under the window's edge and 7 above its pane.
// Inputs: tb, baseH and controlH as for titleBarMetrics.
// Returns: the bar's height and its top and bottom padding in DIPs.
// Notes: by macOS's traffic lights the top stays where they put it and the
// bar ends that far below the tabs; elsewhere the bar keeps its height and
// the tabs move up.
func topBarMetrics(tb ui.TitleBar, baseH, controlH float32) (height, topPad, bottomPad float32) {
	height, topPad, bottomPad = titleBarMetrics(tb, baseH, controlH)
	if tb.Bottom > 0 {
		bottomPad = max(topPad-paneMargin/2, 0)
		return topPad + controlH + bottomPad, topPad, bottomPad
	}
	room := topPad + bottomPad + paneMargin/2
	topPad = room / 2
	return height, topPad, max(room/2-paneMargin/2, 0)
}

// topTabsView renders the horizontal top tab bar navigation alternative to
// sidebarView: Home pill, + connect picker, scrollable open session tabs with
// drag-to-reorder and tear-off, full-bar window dragging, search, theme,
// settings, network status chip, and window buttons.
func (a *App) topTabsView(vw *viewerWindow) {
	c := ui.Current()
	a.ensureSigs()
	vw.ensureSigs()
	// Taller while a tab holds its pane's controls, which keep room round
	// them in it.
	barH := func() float32 {
		if vw.inTabSig.Get() != "" {
			return tabCtlBarH
		}
		return 40
	}
	// The tallest thing in it: a tab holding controls, or a button.
	inner := func() float32 {
		if vw.inTabSig.Get() != "" {
			return tabCtlH + 2*tabCtlInset
		}
		return paneButton
	}
	bar := ui.Row().Key("top-tabs-bar").Style(
		s.Height(func() float32 {
			h, _, _ := topBarMetrics(c.TitleBar().Get(), barH(), inner())
			return h
		}), s.NoShrink(true), s.Width(s.Fill),
		s.Align(s.Center), s.Gap(4),
		s.Padding(func() s.Edges {
			tb := c.TitleBar().Get()
			_, topP, botP := topBarMetrics(tb, barH(), inner())
			left := float32(10)
			if tb.Left > 0 {
				left = tb.Left + 8
			}
			return s.Edges{Top: topP, Right: 8, Bottom: botP, Left: left}
		}),
	).DragWindow().OnDrop(func(d tabDrag, _ ui.Point) {
		vw.clearDragged(d.key)
		a.dropTabOnBar(d, vw, nil, true)
	})
	// The shown tab holds the pane's controls while the bar has room
	// (controlsInTab); Home's tab and the shown one remount only when what
	// they are changes, so that the controls in them stay as they are.
	var stripSize, chipSize, ghostSize ui.Reader[ui.Size]
	bar.Children(func() {
		homeShown := func() bool {
			vw.rev.Get()
			vw.focusRev.Get()
			return slices.ContainsFunc(vw.entries(), func(e sbEntry) bool { return e.shown && e.homeAlone() })
		}
		ui.DynamicOn(homeShown, func(shown bool) {
			var ctl tab
			if shown {
				ctl = a.home
			}
			vw.topTabPill(ctl, "top-home", tabMark{kind: appMark}, L.NavHome(), nil, shown, tabsFull, nil, func() {
				vw.showHome()
			}, nil)
		})
		plus := iconButtonBase("top-new", shellPlus, L.SidebarNew())
		plus.OnClick(func() {
			a.openPicker("top-tabs", false, "", zoneMiddle)
		})
		a.pickerView("top-tabs", plus)
		// No scrolling: the shown tab keeps its name and the others take
		// the forms the room leaves them (fitTabs). Wrapping the tab list and
		// drag spacer in one Basis(0)/Grow(1) strip keeps the measured room
		// invariant when list and drag trade width.
		strip := ui.Row().Key("top-strip").Style(
			s.Grow(1), s.Basis(0), s.MinWidth(0), s.Height(s.Fill), s.Align(s.Center), s.Gap(4),
		).DragWindow()
		stripSize = strip.Size()
		strip.Children(func() {
			list := ui.Row().Key("top-tabs-list").Style(
				s.Height(s.Fill), s.Align(s.Center), s.Gap(tabGap), s.Shrink(1), s.MinWidth(0), s.Overflow(s.Clip),
			)
			list.Children(func() {
				// The entries before the shown one, the shown one, the rest
				// and the panes in windows of their own, then More.
				ui.Dynamic(func() {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					fit := vw.stripSig.Get()
					others, at := vw.otherTabs()
					kept := keptTabs(len(others), at, fit)
					for j, o := range others[:at] {
						if kept[j] {
							vw.otherPill(o, fit.form, false)
						}
					}
				})
				shownKey := func() string {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					for i, e := range vw.entries() {
						if e.shown && !e.homeAlone() {
							ctl := ""
							if v := vw.ctlCandidate(); v != nil {
								ctl = v.tabKey()
							}
							return strconv.Itoa(i) + "\x00" + entryTitle(e) + "\x00" + ctl
						}
					}
					return ""
				}
				ui.DynamicOn(shownKey, func(k string) {
					if k == "" {
						return
					}
					for i, e := range vw.entries() {
						if e.shown {
							vw.entryPill(i, e, vw.ctlCandidate(), tabsFull, false)
							return
						}
					}
				})
				ui.Dynamic(func() {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					fit := vw.stripSig.Get()
					others, at := vw.otherTabs()
					kept := keptTabs(len(others), at, fit)
					var hidden []otherTab
					for j, o := range others {
						switch {
						case !kept[j]:
							hidden = append(hidden, o)
						case j >= at:
							vw.otherPill(o, fit.form, false)
						}
					}
					if len(hidden) > 0 {
						vw.moreTabs(hidden)
					}
				})
			})
			ui.Box().Key("top-drag").Style(s.Grow(1), s.MinWidth(func() float32 {
				return barDragMin(vw.inTabSig.Get() != "")
			}), s.Height(s.Fill)).DragWindow()
		})
		iconButton("top-search", shellSearch, L.SidebarSearch(shortcutName("K")), func() {
			a.openPalette()
		})
		a.themeButton()
		iconButton("top-settings", shellGear, L.NavSettings(), func() {
			a.openSettings(pageGeneral)
		})
		chipSize = a.networkChip().Size()
		ui.Row().Key("top-win").Style(s.Gap(4), s.Align(s.Center), s.Opacity(func() float32 {
			a.uiRev.Get()
			a.mu.Lock()
			open := vw.main && a.settingsOpen
			a.mu.Unlock()
			if open {
				return 0
			}
			return 1
		})).Children(func() {
			windowButtons("top-win", vw.win, false)
		})
		// The other tabs with their names, never seen, for the room they
		// would take (fitTabs); last, so that what finds a tab by its name
		// finds the one shown.
		ghost := ui.Row().Key("top-tabs-ghost").Style(
			s.Position(s.Absolute), s.Left(0), s.Top(0), s.Gap(tabGap), s.Align(s.Center), s.Opacity(0),
		).IgnoreInput(true).AccessHidden(true)
		ghostSize = ghost.Size()
		ghost.Children(func() {
			ui.Dynamic(func() {
				vw.rev.Get()
				vw.focusRev.Get()
				a.uiRev.Get()
				others, _ := vw.otherTabs()
				for _, o := range others {
					vw.otherPill(o, tabsFull, true)
				}
			})
		})
	})
	vw.watchTabControls(stripSize, chipSize)
	vw.watchTabs(stripSize, chipSize, ghostSize)
}

// barDragMin is the least empty part of the top tab bar, to move the window
// by: barDragRoom while a tab holds its pane's controls, else 24 points.
func barDragMin(inTab bool) float32 {
	if inTab {
		return barDragRoom
	}
	return 24
}

// tabForm is how the top tabs other than the shown one are drawn: the less
// room, the less of them (doc/en-us/gui.md, "Top tabs").
type tabForm int

const (
	tabsFull     tabForm = iota // icon, name and ×
	tabsNoName                  // icon and ×
	tabsIconOnly                // icon alone
	tabsMenu                    // the icons of those nearest the shown tab, the rest in the More menu
)

// tabStrip is what the top tabs' form is decided on.
type tabStrip struct {
	// room is the tabs' list and the bar's empty part beyond its least,
	// less what the networks' state may still grow by.
	room float32
	// active is the shown tab's width when it is in the list, its controls
	// included; 0 for Home's.
	active float32
	// full is the other tabs' width with their names, their gaps included.
	full float32
	// closable and fixed count the other tabs with a × (a pane's own entry)
	// and without one (a group, a pane in a window of its own).
	closable, fixed int
}

// stripFit is the form the other top tabs take and, in tabsMenu, how many
// of them keep their icon.
type stripFit struct {
	form tabForm
	keep int
}

// iconsWidth is n top tabs drawn by their icon alone, their gaps included.
func iconsWidth(n int) float32 {
	if n == 0 {
		return 0
	}
	return float32(n)*(tabIconW+tabGap) - tabGap
}

// fitTabs decides how the top tabs other than the shown one are drawn: with
// their names while all fit, else without them, then without their ×, then
// as many icons as fit beside the More button, which holds the rest.
// Notes: the room does not depend on the form, nor the widths compared, so
// the form changes only as the window, the tabs or the controls in the
// shown tab do, and never back and forth.
func fitTabs(f tabStrip) stripFit {
	n := f.closable + f.fixed
	if n == 0 {
		return stripFit{}
	}
	room := f.room
	if f.active > 0 {
		room -= f.active + tabGap
	}
	noName := float32(f.closable)*(tabIconXW+tabGap) + float32(f.fixed)*(tabIconW+tabGap) - tabGap
	switch {
	case f.full <= room:
		return stripFit{form: tabsFull}
	case noName <= room:
		return stripFit{form: tabsNoName}
	case iconsWidth(n) <= room:
		return stripFit{form: tabsIconOnly}
	}
	keep := int((room - tabMoreW) / (tabIconW + tabGap))
	return stripFit{form: tabsMenu, keep: min(max(keep, 0), n-1)}
}

// keptTabs reports which of n other top tabs keep their place in the bar:
// all but in tabsMenu, where the fit.keep nearest the shown one do, at being
// its place among them (how many come before it), the one before it first.
func keptTabs(n, at int, fit stripFit) []bool {
	kept := make([]bool, n)
	if fit.form != tabsMenu {
		for i := range kept {
			kept[i] = true
		}
		return kept
	}
	lo, hi := at-1, at
	for k := 0; k < fit.keep && (lo >= 0 || hi < n); {
		if lo >= 0 {
			kept[lo] = true
			lo--
			k++
		}
		if hi < n && k < fit.keep {
			kept[hi] = true
			hi++
			k++
		}
	}
	return kept
}

// otherTab is a top tab other than the shown one: an entry (i, its place)
// or a pane in a window of its own.
type otherTab struct {
	i   int
	e   sbEntry
	own *ownWindow
}

// otherTabs are the top tabs besides Home's and the shown one, in the bar's
// order: the entries, then the panes in windows of their own; at is how
// many come before the shown one.
func (vw *viewerWindow) otherTabs() (out []otherTab, at int) {
	before := true
	for i, e := range vw.entries() {
		if e.shown {
			before = false
			continue
		}
		if e.homeAlone() {
			continue
		}
		out = append(out, otherTab{i: i, e: e})
		if before {
			at++
		}
	}
	if before {
		at = 0
	}
	for _, w := range vw.app.ownWindows() {
		out = append(out, otherTab{own: &w})
	}
	return out, at
}

// otherPill draws o's top tab in form; a ghost is drawn only to be measured.
func (vw *viewerWindow) otherPill(o otherTab, form tabForm, ghost bool) {
	if o.own == nil {
		vw.entryPill(o.i, o.e, nil, form, ghost)
		return
	}
	a := vw.app
	w := *o.own
	h := w.tab.head()
	tk := w.tab.tabKey()
	key := "top-own-" + tk
	var onClick func()
	var wire func(pill, grab ui.Element, dropSide *ui.Signal[int])
	if ghost {
		key = "top-ghost-own-" + tk
	} else {
		onClick = func() {
			if w.win.win != nil {
				w.win.win.Show()
				w.win.win.Focus()
			}
		}
		wire = func(pill, _ ui.Element, _ *ui.Signal[int]) {
			attachTabDrag(pill, a, tk, w.tab.tabTitle(), false)
		}
	}
	vw.topTabPill(nil, key, a.headMark(h), h.title, nil, false, form, nil, onClick, wire)
}

// moreTabs is the More button at the end of the top tabs, how many it holds
// beside its chevron, and its menu of them.
func (vw *viewerWindow) moreTabs(hidden []otherTab) {
	b := ui.ButtonBase().Key("top-more").Label(L.ActionMore()).Tooltip(L.ActionMore()).Style(
		s.Width(tabMoreW), s.Height(paneButton), s.Radius(8), s.NoShrink(true),
		s.Align(s.Center), s.Justify(s.Center), s.Gap(2),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	)
	b.Children(func() {
		ui.Icon(aiChevron).Style(s.Width(aiChevronSize), s.Height(aiChevronSize), s.TextColor(s.Palette.TextMuted))
		ui.Text(strconv.Itoa(len(hidden))).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
	})
	b.Menu(func(m *ui.Menu) {
		for _, o := range hidden {
			if o.own != nil {
				w := *o.own
				m.Item(w.tab.head().title).OnClick(func() {
					if w.win.win != nil {
						w.win.win.Show()
						w.win.win.Focus()
					}
				})
				continue
			}
			g := o.e.g
			m.Item(entryTitle(o.e)).OnClick(func() { vw.showGroup(g, nil) })
		}
	})
}

// watchTabs decides, frame by frame, the form of the top tabs other than the
// shown one (fitTabs) from the room the bar leaves them, the shown tab's
// width and the others' with their names (ghost).
// Side effects: sets stripSig.
func (vw *viewerWindow) watchTabs(stripSize, chipSize, ghostSize ui.Reader[ui.Size]) {
	a := vw.app
	ui.Watch(func() stripFit {
		vw.rev.Get()
		vw.focusRev.Get()
		a.uiRev.Get()
		st, ch, gh := stripSize.Get(), chipSize.Get(), ghostSize.Get()
		pill := vw.pillSig.Get()
		in := vw.inTabSig.Get()
		if st.Width <= 0 {
			return vw.stripSig.Peek()
		}
		vw.mu.Lock()
		chipMax := max(vw.chipMax, ch.Width)
		vw.mu.Unlock()
		f := tabStrip{room: max(st.Width-4, 0) - barDragMin(in != "") - (chipMax - ch.Width), full: gh.Width}
		others, _ := vw.otherTabs()
		for _, o := range others {
			if o.own == nil && len(o.e.tabs) == 1 {
				f.closable++
			} else {
				f.fixed++
			}
		}
		if !slices.ContainsFunc(vw.entries(), func(e sbEntry) bool { return e.shown && e.homeAlone() }) {
			f.active = pill.w
		}
		return fitTabs(f)
	}, func(n, _ stripFit) {
		vw.stripSig.Set(n)
	})
}

// tabCtlIn is what controlsInTab is decided on in a frame: the pane that may
// have its controls in its tab (key, "" for none), the widths, whether they
// are all laid out (known), whether nothing may change now (frozen) and the
// networks' state's width.
type tabCtlIn struct {
	key    string
	fit    tabFit
	known  bool
	frozen bool
	chipW  float32
}

// watchTabControls decides, frame by frame, whether the pane shown keeps its
// controls in its top tab (controlsInTab, doc/en-us/gui.md, "Top tabs"). The
// widths it goes by are the same whichever row holds the controls: the
// tab's own width less the controls while they widen it, the room of the
// scroll area and the empty part together (the rest of the bar does not
// move), the controls as last laid out, the other tabs by their icons.
// Switching to a pane whose tab is not
// laid out yet carries the controls along when they were in a tab, its own
// once known. Nothing changes while a tab is
// dragged, a menu, the picker, search or Settings is open, or a width is not
// laid out yet; leaving the top tab bar takes the controls back.
// Inputs: the sizes of the tab+drag strip and the networks' state.
// Side effects: setInTab; keeps the widest networks' state (chipMax).
func (vw *viewerWindow) watchTabControls(stripSize, chipSize ui.Reader[ui.Size]) {
	a := vw.app
	ui.Watch(func() tabCtlIn {
		vw.rev.Get()
		vw.focusRev.Get()
		vw.ctlRev.Get()
		a.uiRev.Get()
		a.prefsRev.Get()
		dragged := vw.draggedSig.Get() != ""
		in := vw.inTabSig.Get()
		st, ch := stripSize.Get(), chipSize.Get()
		pillOwn := vw.pillOwnSig.Get()
		v := vw.ctlCandidate()
		if v == nil {
			return tabCtlIn{}
		}
		key := v.tabKey()
		ctl := vw.controlsWidth(v)
		vw.mu.Lock()
		chipMax := max(vw.chipMax, ch.Width)
		vw.mu.Unlock()
		// The same room and widths as fitTabs goes by, so that the others
		// take their icons alone before the controls leave, and the More
		// menu only after.
		others, _ := vw.otherTabs()
		f := tabFit{controls: ctl, room: max(st.Width-4, 0) - (chipMax - ch.Width), others: iconsWidth(len(others))}
		if v == tab(a.home) {
			if in == key {
				f.room += ctl
			}
		} else {
			f.active = pillOwn.w
			if len(others) > 0 {
				f.others += tabGap
			}
		}
		return tabCtlIn{
			key: key,
			fit: f,
			// Ready once the top strip and the shown tab's own title have
			// been laid out.
			known:  st.Width > 0 && pillOwn.key == key && pillOwn.w > 0,
			frozen: dragged || a.covered(),
			chipW:  ch.Width,
		}
	}, func(n, _ tabCtlIn) {
		vw.mu.Lock()
		vw.chipMax = max(vw.chipMax, n.chipW)
		cur := vw.inTab
		vw.mu.Unlock()
		switch {
		case n.key == "":
			vw.setInTab("")
		case !n.frozen && !n.known && cur != "" && cur != n.key && n.fit.controls > 0:
			// Another tab shown, not laid out yet: the controls that were in
			// the tab before go along, and the next frames confirm it.
			// Regression: the first frame after a switch drew the pane with
			// its header and its toolbar over the picture.
			vw.setInTab(n.key)
		case n.frozen || !n.known:
			if cur != n.key {
				vw.setInTab("")
			}
		case controlsInTab(cur == n.key, n.fit):
			vw.setInTab(n.key)
		default:
			vw.setInTab("")
		}
	})
	ui.OnCleanup(func() {
		vw.setInTab("")
	})
}

// wireTabBarDrop attaches horizontal drag-reorder drop handling and insertion
// side tracking (-1 left, +1 right, 0 none) to a top tab pill.
func wireTabBarDrop(pill ui.Element, dropSide *ui.Signal[int], a *App, vw *viewerWindow, targetGroup *group, targetKey string) {
	isSelf := func(d tabDrag) bool {
		return (d.key != "" && d.key == targetKey) || (d.group != nil && d.group == targetGroup)
	}
	pill.OnDragOver(func(_ tabDrag, over bool) {
		if !over {
			dropSide.Set(0)
		}
	}).OnDragMove(func(d tabDrag, at ui.Point) {
		if isSelf(d) {
			dropSide.Set(0)
			return
		}
		b := pill.Bounds()
		if b.W > 0 && at.X > b.X+b.W/2 {
			dropSide.Set(1)
		} else {
			dropSide.Set(-1)
		}
	}).OnDrop(func(d tabDrag, at ui.Point) {
		side := dropSide.Peek()
		dropSide.Set(0)
		vw.clearDragged(d.key)
		if isSelf(d) {
			return
		}
		b := pill.Bounds()
		after := side > 0 || (side == 0 && b.W > 0 && at.X > b.X+b.W/2)
		a.dropTabOnBar(d, vw, targetGroup, after)
	})
}

// topTabPill renders one compact horizontal tab pill in topTabsView, with an
// optional accent insertion indicator on its left or right edge while another
// tab is dragged over it. The shown tab holds pane ctl's controls while they
// are in it (controlsInTab), after its name; it is dragged by its name then.
// Inputs: ctl, the pane whose controls the tab may hold (nil for none);
// mark, its icon; tip, its tooltip (nil for none: without its name, the
// name); form, how much of it shows (the shown tab's always all); wire, its
// drag and drop, given the pill and the part that drags it.
// Side effects: shown or with ctl, keeps the tab's width for controlsInTab
// and fitTabs (pillSig).
func (vw *viewerWindow) topTabPill(ctl tab, key string, mark tabMark, title string, tip func() string, selected bool, form tabForm, onClose, onClick func(), wire func(pill, grab ui.Element, dropSide *ui.Signal[int])) {
	bg := s.Transparent
	fg := s.Palette.TextMuted
	weight := s.Regular
	if selected {
		bg = s.Palette.Background
		fg = s.Palette.Text
		weight = s.Bold
		form = tabsFull
	}
	named := form == tabsFull
	if form > tabsNoName {
		onClose = nil
	}
	if !named && tip == nil {
		tip = func() string { return title }
	}
	dropSide := ui.NewSignal(0)
	c := ui.Current()
	holds := func() bool { return ctl != nil && vw.inTabSig.Get() == ctl.tabKey() }
	pill := ui.Row().Key(key).Label(title).Style(
		// Holding the controls, room above and below their highlights, and
		// corners that follow theirs.
		s.Height(func() float32 {
			if holds() {
				return tabCtlH + 2*tabCtlInset
			}
			return paneButton
		}), s.Radius(func() float32 {
			if holds() {
				return c.Theme().Radius + tabCtlInset
			}
			return 8
		}), s.NoShrink(true), s.Gap(tabCtlGap), s.Align(s.Center),
		s.Background(bg),
	)
	switch form {
	case tabsFull:
		pill.Style(s.Padding(0, 6))
	case tabsNoName:
		pill.Style(s.Width(tabIconXW), s.Padding(0, 0, 0, 6))
	default:
		pill.Style(s.Width(tabIconW), s.Justify(s.Center))
	}
	if !named {
		pill.Style(s.Hover(s.Background(s.Palette.SurfaceHover)))
	}
	if onClick != nil {
		pill.OnClick(onClick)
	}
	if selected {
		pill.Style(s.BorderWidth(1), s.BorderColor(s.Palette.Border))
	}
	if tip != nil {
		pill.Tooltip(tip)
	}
	var trackKey string
	var ownChrome float32
	if selected || ctl != nil {
		vw.ensureSigs()
		trackKey = key
		if ctl != nil {
			trackKey = ctl.tabKey()
		}
		// Fixed horizontal chrome around hit when controls are absent:
		// Padding(0, 6) = 12, BorderWidth(1) = 2 when selected, plus the
		// gap and close button when closable.
		ownChrome = 12
		if selected {
			ownChrome += 2
		}
		if onClose != nil {
			ownChrome += tabCtlGap + paneButton
		}
		sz := pill.Size()
		ui.Watch(sz.Get, func(z, _ ui.Size) {
			if z.Width > 0 {
				vw.pillSig.Set(pillWidth{key: trackKey, w: z.Width})
			}
		})
	}
	pill.Children(func() {
		ui.Show(func() bool { return dropSide.Get() < 0 }, func() {
			ui.Box().Key(key+"-ins-l").Style(
				s.Position(s.Absolute), s.Left(0), s.Top(5), s.Width(2), s.Height(18), s.Radius(1),
				s.Background(s.Palette.Accent),
			)
		})
		hit := ui.Row().Key(key+"-hit").Style(s.Height(s.Fill), s.Gap(6), s.Align(s.Center)).Children(func() {
			mark.draw(fg)
			if named {
				ui.Text(title).Style(s.FontSize(sizeSmall), s.FontWeight(weight), s.TextColor(fg), s.MaxWidth(160), s.Overflow(s.Clip))
			}
		})
		if named {
			hit.Style(s.Padding(0, 2))
		} else {
			hit.Style(s.Grow(1), s.Justify(s.Center))
		}
		if trackKey != "" {
			hitSz := hit.Size()
			ui.Watch(hitSz.Get, func(z, _ ui.Size) {
				if z.Width > 0 {
					vw.pillOwnSig.Set(pillWidth{key: trackKey, w: z.Width + ownChrome})
				}
			})
		}
		if wire != nil {
			grab := pill
			if ctl != nil {
				grab = hit
			}
			wire(pill, grab, dropSide)
		}
		if ctl != nil {
			ui.Show(func() bool { return vw.inTabSig.Get() == ctl.tabKey() }, func() {
				vw.tabControls(ctl)
			})
		}
		if onClose != nil {
			iconButton(key+"-x", paneClose, L.PaneClose(), onClose)
		}
		ui.Show(func() bool { return dropSide.Get() > 0 }, func() {
			ui.Box().Key(key+"-ins-r").Style(
				s.Position(s.Absolute), s.Right(0), s.Top(5), s.Width(2), s.Height(18), s.Radius(1),
				s.Background(s.Palette.Accent),
			)
		})
	})
}

// entryPill is entry e's tab in the top tab bar (i, its place): a pane alone
// by its name, with its second line in the tooltip, or a group by its
// devices' names; Home's has a tab of its own. ctl is the pane whose controls
// it may hold (the shown entry's), or nil; form how much of it shows; a
// ghost is drawn only to be measured, and does nothing.
func (vw *viewerWindow) entryPill(i int, e sbEntry, ctl tab, form tabForm, ghost bool) {
	a := vw.app
	if e.homeAlone() {
		return
	}
	prefix := "top-"
	if ghost {
		prefix = "top-ghost-"
	}
	act := func(f func()) func() {
		if ghost {
			return nil
		}
		return f
	}
	if len(e.tabs) == 1 {
		v := e.tabs[0]
		h := v.head()
		tk := v.tabKey()
		var tip func() string
		var wire func(pill, grab ui.Element, dropSide *ui.Signal[int])
		onClose := func() {}
		if !ghost {
			tip = func() string {
				a.uiRev.Get()
				h := v.head()
				if h.sub == "" {
					return h.title
				}
				return h.title + " · " + h.sub
			}
			wire = func(pill, grab ui.Element, dropSide *ui.Signal[int]) {
				attachTabDrag(grab, a, tk, v.tabTitle(), true)
				wireTabBarDrop(pill, dropSide, a, vw, e.g, tk)
			}
			onClose = func() { vw.closeTab(v) }
		}
		vw.topTabPill(ctl, prefix+"tab-"+tk, a.headMark(h), h.title, tip, e.shown, form, onClose, act(func() {
			vw.showGroup(e.g, nil)
		}), wire)
		return
	}
	var wire func(pill, grab ui.Element, dropSide *ui.Signal[int])
	if !ghost {
		wire = func(pill, grab ui.Element, dropSide *ui.Signal[int]) {
			grab.Drag(tabDrag{group: e.g})
			wireTabBarDrop(pill, dropSide, a, vw, e.g, "")
		}
	}
	vw.topTabPill(ctl, prefix+"group-"+strconv.Itoa(i), tabMark{kind: paneSplitRight}, groupName(e.tabs), nil, e.shown, form, nil, act(func() {
		vw.showGroup(e.g, nil)
	}), wire)
}

// tabMark is a top tab's icon: the logo of its device's maker or system
// (deviceLogo) with, but for a desktop, the pane's kind in its corner; else
// the kind's icon alone.
type tabMark struct {
	logo, kind *ui.SVG
}

// headMark is the top tab's icon for a pane with head h.
func (a *App) headMark(h paneHead) tabMark {
	if h.device == "" {
		return tabMark{kind: h.icon}
	}
	a.mu.Lock()
	about := a.aboutLocked(h.device)
	a.mu.Unlock()
	return tabMark{logo: deviceLogo(about), kind: h.icon}
}

// draw draws the mark in colour fg.
func (m tabMark) draw(fg s.Color) {
	if m.logo == nil {
		if m.kind != nil {
			ui.Icon(m.kind).Style(s.FontSize(13), s.TextColor(fg), s.NoShrink(true))
		}
		return
	}
	w, h := m.logo.Size()
	lw := tabMarkW - 2
	if h > w {
		lw = lw * w / h
	}
	ui.Box().Style(s.Width(tabMarkW), s.Height(tabMarkW), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.Icon(m.logo).Style(s.Width(lw), s.TextColor(fg))
		if m.kind != nil && m.kind != kindDesktop {
			ui.Icon(m.kind).Style(
				s.Position(s.Absolute), s.Right(-tabBadge/2), s.Bottom(-tabBadge/3),
				s.Width(tabBadge), s.Height(tabBadge), s.TextColor(fg),
			)
		}
	})
}

// entryTitle is what entry e's tab says: its pane's name, or its group's.
func entryTitle(e sbEntry) string {
	if len(e.tabs) == 1 {
		return e.tabs[0].head().title
	}
	return groupName(e.tabs)
}

// sidebarView is the main window's sidebar (doc/en-us/gui.md, "Windows"),
// drawn on the window's material: hide the sidebar and + (the picker)
// beside the traffic lights; Home; the open panes, a group of several as a
// card with its panes under its name, panes in windows of their own last;
// and at the bottom search, light or dark, the settings and the network's
// state. A pane dropped on the list gets an entry of its own. Folded, it is
// the rail.
func (a *App) sidebarView(vw *viewerWindow) {
	c := ui.Current()
	a.ensureSigs()
	vw.ensureSigs()
	mode := func() string {
		a.prefsRev.Get()
		a.mu.Lock()
		rail, hidden := a.prefs.SidebarRail, a.prefs.SidebarHidden
		a.mu.Unlock()
		switch {
		case hidden:
			return "hidden"
		case rail:
			return "rail"
		default:
			return "full"
		}
	}
	ui.DynamicOn(mode, func(m string) {
		switch m {
		case "hidden":
			return // its button is on the top-left pane's header (paneHeader)
		case "rail":
			a.railView(vw)
			return
		}
		ui.Column().Key("sidebar").Style(s.Width(shellSidebarW), s.NoShrink(true), s.Height(s.Fill), s.Padding(func() s.Edges {
			top := float32(10)
			if c.TitleBar().Get().Bottom > 0 || c.TitleBar().Get().Height > 0 {
				top = 0
			}
			return s.Edges{Top: top, Right: 10, Bottom: 10, Left: 12}
		}), s.Gap(2)).Children(func() {
			ui.Row().Key("sb-top").Style(
				s.Height(func() float32 {
					h, _, _ := titleBarMetrics(c.TitleBar().Get(), sbTopH, paneButton)
					return h
				}),
				s.NoShrink(true), s.Gap(2), s.Align(s.Center),
				s.Padding(func() s.Edges {
					tb := c.TitleBar().Get()
					_, topP, botP := titleBarMetrics(tb, sbTopH, paneButton)
					left := float32(0)
					if tb.Left > 0 {
						left = max(tb.Left+8-12, 0)
					}
					return s.Edges{Top: topP, Bottom: botP, Left: left}
				}),
			).DragWindow().Children(func() {
				a.sidebarButton("sb-hide", L.SidebarHide(), true)
				plus := iconButtonBase("sb-new", shellPlus, L.SidebarNew())
				plus.OnClick(func() {
					a.openPicker("sidebar", false, "", zoneMiddle)
				})
				a.pickerView("sidebar", plus)
				ui.Box().Key("sb-drag").Style(s.Grow(1), s.Height(s.Fill)).DragWindow()
			})
			ui.Box().Style(s.Height(func() float32 {
				if c.TitleBar().Get().Bottom > 0 {
					return 4
				}
				return 8
			}), s.NoShrink(true))
			listOver := ui.NewSignal(false)
			ui.Dynamic(func() {
				vw.rev.Get()
				vw.focusRev.Get()
				a.uiRev.Get()
				entries := vw.entries()
				homeShown := slices.ContainsFunc(entries, func(e sbEntry) bool { return e.shown && e.homeAlone() })
				sbRow("sb-home", appMark, L.NavHome(), "", homeShown, false, homeShown, nil).OnClick(func() {
					vw.showHome()
				})
				open := 0
				for _, e := range entries {
					if !e.homeAlone() {
						open += len(e.tabs)
					}
				}
				own := a.ownWindows()
				open += len(own)
				if open > 0 {
					ui.Row().Style(s.Padding(16, 10, 6, 10)).Children(func() {
						ui.Text(L.SidebarOpen()).Style(s.FontSize(sizeSmall), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted), s.Grow(1))
						ui.Text(strconv.Itoa(open)).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted))
					})
				}
			})
			list := ui.Column().Key("sb-list").Style(
				s.Grow(1), s.Width(s.Fill), s.MinHeight(0), s.Gap(2),
				s.Radius(10),
				s.Background(func() s.Color {
					if listOver.Get() {
						return s.Palette.Accent.Alpha(0.08)
					}
					return s.Transparent
				}),
			)
			list.OnDragOver(func(_ tabDrag, over bool) {
				listOver.Set(over)
			}).OnDrop(func(d tabDrag, _ ui.Point) {
				listOver.Set(false)
				vw.clearDragged(d.key)
				a.dropTabOnBar(d, vw, nil, true)
			})
			list.Children(func() {
				ui.Dynamic(func() {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					entries := vw.entries()
					own := a.ownWindows()
					for i, e := range entries {
						if e.homeAlone() {
							continue
						}
						a.sbEntryView(vw, e, strconv.Itoa(i))
					}
					for _, w := range own {
						ownWin := w
						h := ownWin.tab.head()
						tk := ownWin.tab.tabKey()
						row := sbRow("sb-own-"+tk, h.icon, h.title, h.kind, false, false, false, nil).Tooltip(L.SidebarOwnWindow())
						attachTabDrag(row, a, tk, ownWin.tab.tabTitle(), false)
						row.OnClick(func() {
							if ownWin.win.win != nil {
								ownWin.win.win.Show()
								ownWin.win.win.Focus()
							}
						})
					}
				})
			})
			ui.Row().Key("sb-bottom").Style(s.NoShrink(true), s.Gap(2), s.Align(s.Center), s.Padding(8, 0, 0, 0)).Children(func() {
				iconButton("sb-search", shellSearch, L.SidebarSearch(shortcutName("K")), func() {
					a.openPalette()
				})
				a.themeButton()
				iconButton("sb-settings", shellGear, L.NavSettings(), func() {
					a.openSettings(pageGeneral)
				})
				ui.Box().Style(s.Grow(1))
				a.networkChip()
			})
		})
	})
}

// sbEntryView is one sidebar entry: a pane's row, or a group's card with
// its panes' rows under its name. A row drags its pane like its header
// (reordering entries, splitting/swapping panes, or tearing off into its own
// window).
func (a *App) sbEntryView(vw *viewerWindow, e sbEntry, key string) {
	c := ui.Current()
	tearOffOnMiss := func(tk string) func(ui.Point) {
		return func(at ui.Point) {
			sz := c.Size().Peek()
			if sz.Width > 0 && sz.Height > 0 && (at.X < 0 || at.Y < 0 || at.X > sz.Width || at.Y > sz.Height) {
				a.tearOffTab(tk, image.Point{})
			}
		}
	}
	wireSidebarDrop := func(el ui.Element, dropSide *ui.Signal[int], targetKey string) {
		isSelf := func(d tabDrag) bool {
			return (d.key != "" && d.key == targetKey) || (d.group != nil && d.group == e.g)
		}
		el.OnDragOver(func(_ tabDrag, over bool) {
			if !over {
				dropSide.Set(0)
			}
		}).OnDragMove(func(d tabDrag, at ui.Point) {
			if isSelf(d) {
				dropSide.Set(0)
				return
			}
			b := el.Bounds()
			if b.H > 0 && at.Y > b.Y+b.H/2 {
				dropSide.Set(1)
			} else {
				dropSide.Set(-1)
			}
		}).OnDrop(func(d tabDrag, at ui.Point) {
			side := dropSide.Peek()
			dropSide.Set(0)
			vw.clearDragged(d.key)
			if isSelf(d) {
				return
			}
			b := el.Bounds()
			after := side > 0 || (side == 0 && b.H > 0 && at.Y > b.Y+b.H/2)
			a.dropTabOnBar(d, vw, e.g, after)
		})
	}
	if len(e.tabs) == 1 {
		v := e.tabs[0]
		h := v.head()
		tk := v.tabKey()
		dropSide := ui.NewSignal(0)
		wrap := ui.Column().Key("sb-wrap-" + tk).Style(s.Width(s.Fill))
		wireSidebarDrop(wrap, dropSide, tk)
		wrap.Children(func() {
			ui.Show(func() bool { return dropSide.Get() < 0 }, func() {
				ui.Box().Key("sb-ins-t-"+tk).Style(s.Width(s.Fill), s.Height(2), s.Radius(1), s.Background(s.Palette.Accent))
			})
			row := sbRow("sb-"+tk, h.icon, h.title, h.kind, e.shown, false, e.shown, func() { vw.closeTab(v) })
			attachTabDrag(row, a, tk, v.tabTitle(), false).OnDragMissed(tearOffOnMiss(tk))
			row.OnClick(func() {
				vw.showGroup(e.g, nil)
			})
			ui.Show(func() bool { return dropSide.Get() > 0 }, func() {
				ui.Box().Key("sb-ins-b-"+tk).Style(s.Width(s.Fill), s.Height(2), s.Radius(1), s.Background(s.Palette.Accent))
			})
		})
		return
	}
	dropSide := ui.NewSignal(0)
	card := ui.Column().Key("sb-group-"+key).Style(s.Width(s.Fill), s.Radius(10), s.Padding(2, 0), s.Gap(0))
	if e.shown {
		card.Style(s.Background(s.Palette.Background), s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 6, Spread: 0, Color: paneShadow}), s.Padding(4, 4))
	}
	wireSidebarDrop(card, dropSide, "")
	card.Children(func() {
		ui.Show(func() bool { return dropSide.Get() < 0 }, func() {
			ui.Box().Key("sb-ins-gt-"+key).Style(s.Width(s.Fill), s.Height(2), s.Radius(1), s.Background(s.Palette.Accent))
		})
		sbRow("sb-group-head-"+key, paneSplitRight, groupName(e.tabs), "", false, false, e.shown, nil).Drag(tabDrag{group: e.g}).OnClick(func() {
			vw.showGroup(e.g, nil)
		})
		for _, v := range e.tabs {
			h := v.head()
			tk := v.tabKey()
			sel := e.shown && v == e.focus
			row := sbRow("sb-"+key+"-"+tk, h.icon, h.title, h.kind, sel, true, sel, func() { vw.closeTab(v) })
			attachTabDrag(row, a, tk, v.tabTitle(), false).OnDragMissed(tearOffOnMiss(tk))
			row.OnClick(func() {
				vw.showGroup(e.g, v)
			})
		}
		ui.Show(func() bool { return dropSide.Get() > 0 }, func() {
			ui.Box().Key("sb-ins-gb-"+key).Style(s.Width(s.Fill), s.Height(2), s.Radius(1), s.Background(s.Palette.Accent))
		})
	})
}

// sbRow is a row of the sidebar: an icon, a name (bold when strong) and a
// kind in words; the row chosen stands out (in a group's card, in the
// accent's tint), a row under a group's name is indented. A pane's row ends
// in its × (onClose; nil for Home's, a group's and a window of its own's), as
// its top tab and its header do.
func sbRow(key string, icon *ui.SVG, title, kind string, selected, child, strong bool, onClose func()) ui.Element {
	left := float32(10)
	if child {
		left = 28
	}
	attrs := []s.Attr{s.Height(sbRowH), s.Width(s.Fill), s.Radius(8), s.Padding(0, 10, 0, left)}
	fg := s.Palette.TextMuted
	switch {
	case selected && child:
		attrs = append(attrs, s.Background(s.Palette.Accent.Alpha(0.12)))
		fg = s.Palette.Accent
	case selected:
		attrs = append(attrs, s.Background(s.Palette.Background), s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 4, Spread: 0, Color: paneShadow}))
		fg = s.Palette.Accent
	default:
		attrs = append(attrs, s.Hover(s.Background(s.Palette.SurfaceHover)))
	}
	inner := func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(9), s.Align(s.Center)).Children(func() {
			ui.Icon(icon).Style(s.FontSize(navIconSize), s.TextColor(fg))
			name := ui.Text(title).Style(s.SingleLine(true), s.MinWidth(0), s.NoShrink(true), s.MaxWidth(sbNameMaxW))
			if strong {
				name.Style(s.FontWeight(s.Bold))
			}
			if kind != "" { // it gives way to the name
				ui.Text(kind).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
			}
		})
	}
	if onClose == nil {
		row := ui.ButtonBase().Key(key).Style(attrs...).Label(title)
		row.Children(inner)
		return row
	}
	// The × beside the row's button rather than in it, where it would be
	// part of the button for assistive technology.
	var row ui.Element
	ui.Row().Key(key+"-row").Style(attrs...).Style(s.Padding(0, 2, 0, 0), s.Align(s.Center)).Children(func() {
		row = ui.ButtonBase().Key(key).Label(title).Style(
			s.Height(s.Fill), s.Grow(1), s.MinWidth(0), s.Padding(0, 4, 0, left), s.Overflow(s.Clip),
		)
		row.Children(inner)
		iconButton(key+"-x", paneClose, L.PaneClose(), onClose)
	})
	return row
}

// ownWindow is a pane in a window of its own, which the sidebar lists after
// the main window's.
type ownWindow struct {
	win *viewerWindow
	tab tab
}

// ownWindows are the panes in windows of their own, oldest first.
func (a *App) ownWindows() []ownWindow {
	a.mu.Lock()
	wins := slices.Clone(a.viewerWins)
	a.mu.Unlock()
	var out []ownWindow
	for _, w := range wins {
		w.mu.Lock()
		if len(w.tabs) > 0 {
			out = append(out, ownWindow{win: w, tab: w.tabs[0]})
		}
		w.mu.Unlock()
	}
	return out
}

// railView is the sidebar folded to its icons: show the sidebar and +,
// Home, an icon per entry (a group's with how many panes it holds, named in
// its tooltip), then search, light or dark, the settings and the network's
// dot.
func (a *App) railView(vw *viewerWindow) {
	c := ui.Current()
	ui.Column().Key("rail").Style(
		s.Width(func() float32 {
			return railMacWidth(c.TitleBar().Get())
		}),
		s.NoShrink(true), s.Height(s.Fill),
		s.Padding(func() s.Edges {
			top := float32(10)
			if c.TitleBar().Get().Bottom > 0 || c.TitleBar().Get().Height > 0 {
				top = 0
			}
			return s.Edges{Top: top, Bottom: 10}
		}),
		s.Gap(4), s.Align(s.Center),
	).DragWindow().Children(func() {
		ui.Show(func() bool { return c.TitleBar().Get().Left > 0 }, func() {
			ui.Box().Style(s.Height(func() float32 { return railTopSpacerH(c.TitleBar().Get()) }), s.NoShrink(true), s.Width(s.Fill)).DragWindow()
		})
		a.sidebarButton("rail-show", L.SidebarShow(), false)
		plus := iconButtonBase("rail-new", shellPlus, L.SidebarNew())
		plus.OnClick(func() {
			a.openPicker("rail", false, "", zoneMiddle)
		})
		a.pickerView("rail", plus)
		ui.Box().Style(s.Width(24), s.Height(1), s.NoShrink(true), s.Margin(6, 0), s.Background(s.Palette.Border))
		ui.Dynamic(func() {
			vw.rev.Get()
			vw.focusRev.Get()
			a.uiRev.Get()
			entries := vw.entries()
			homeShown := slices.ContainsFunc(entries, func(e sbEntry) bool { return e.shown && e.homeAlone() })
			railButton("rail-home", appMark, L.NavHome(), 0, homeShown, func() {
				vw.showHome()
			})
			for i, e := range entries {
				if e.homeAlone() {
					continue
				}
				icon, name := e.tabs[0].head().icon, e.tabs[0].tabTitle()
				if len(e.tabs) > 1 {
					icon, name = paneSplitRight, groupName(e.tabs)
				}
				railButton("rail-"+strconv.Itoa(i), icon, name, len(e.tabs), e.shown, func() {
					vw.showGroup(e.g, nil)
				})
			}
			for _, w := range a.ownWindows() {
				railButton("rail-own-"+w.tab.tabKey(), w.tab.head().icon, w.tab.tabTitle()+" — "+L.SidebarOwnWindow(), 0, false, func() {
					if w.win.win != nil {
						w.win.win.Show()
						w.win.win.Focus()
					}
				})
			}
		})
		ui.Box().Style(s.Grow(1))
		iconButton("rail-search", shellSearch, L.SidebarSearch(shortcutName("K")), func() {
			a.openPalette()
		})
		a.themeButton()
		iconButton("rail-settings", shellGear, L.NavSettings(), func() {
			a.openSettings(pageGeneral)
		})
		a.networkDot()
	})
}

// railButton is an entry of the rail: its icon, a count when it holds
// several panes, its name in the tooltip.
func railButton(key string, icon *ui.SVG, name string, count int, selected bool, onClick func()) {
	attrs := []s.Attr{s.Width(36), s.Height(36), s.Radius(9), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)}
	fg := s.Palette.TextMuted
	if selected {
		attrs = append(attrs, s.Background(s.Palette.Background), s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 4, Spread: 0, Color: paneShadow}))
		fg = s.Palette.Accent
	} else {
		attrs = append(attrs, s.Hover(s.Background(s.Palette.SurfaceHover)))
	}
	b := ui.ButtonBase().Key(key).Style(attrs...).Label(name).Tooltip(name).OnClick(onClick)
	b.Children(func() {
		ui.Icon(icon).Style(s.FontSize(navIconSize), s.TextColor(fg))
		if count > 1 {
			ui.Text(strconv.Itoa(count)).Style(s.FontSize(10), s.FontWeight(s.Bold), s.TextColor(s.Palette.TextMuted), s.Position(s.Absolute), s.Right(2), s.Bottom(1), s.Padding(0, 3), s.Radius(6), s.Background(s.Palette.Surface))
		}
	})
}

// sidebarButton is the first button of the sidebar (fold: it folds it to
// the rail) or of the rail (it unfolds it). A second click on either within
// sbDoubleClick hides the sidebar altogether, kept as it was before the
// first click, which is how it comes back (setSidebar).
// Notes: the first click redraws the button elsewhere, as the other one,
// so the two clicks are paired here rather than by the element.
func (a *App) sidebarButton(key, label string, fold bool) {
	iconButtonBase(key, shellSidebar, label).Tooltip(label + "\n" + L.SidebarHideAllHint()).OnClick(func() {
		now := time.Now()
		a.mu.Lock()
		double, before := now.Sub(a.sbClick) < sbDoubleClick, a.sbRail
		a.sbClick, a.sbRail = now, a.prefs.SidebarRail
		if double {
			a.sbClick = time.Time{}
		}
		a.mu.Unlock()
		if double {
			a.setSidebar(before, true)
			return
		}
		a.setSidebar(fold, false)
	})
}

// setSidebar shows the sidebar whole or folded to its icons (rail), or
// hides it altogether, and keeps the choice.
func (a *App) setSidebar(rail, hidden bool) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	p.SidebarRail, p.SidebarHidden = rail, hidden
	a.setPrefs(p)
}

// themeButton is the sidebar's appearance: follow the system, light or
// dark in turn, its icon saying which is chosen.
func (a *App) themeButton() {
	a.ensureSigs()
	themeKey := func() string {
		a.prefsRev.Get()
		a.mu.Lock()
		th := a.prefs.Theme
		a.mu.Unlock()
		return th
	}
	ui.DynamicOn(themeKey, func(th string) {
		icon, label, next := shellAuto, L.AppearanceFollow(), "light"
		switch th {
		case "light":
			icon, label, next = shellSun, L.AppearanceLight(), "dark"
		case "dark":
			icon, label, next = shellMoon, L.AppearanceDark(), "system"
		}
		iconButton("appearance", icon, label, func() {
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			p.Theme = next
			ApplyTheme(next)
			a.setPrefs(p)
		})
	})
}

// networkState is how the networks are doing for the sidebar: a word and
// its palette token; before the engine says, Starting…, or that it is not
// running.
func (a *App) networkState() (string, s.Color) {
	a.mu.Lock()
	var st *localapi.Status
	if a.connected {
		st = a.status
	}
	down := a.engineErr != ""
	a.mu.Unlock()
	switch {
	case st == nil && down:
		return L.ShellEngineDown(), s.Palette.Danger
	case st == nil:
		return L.EngineStarting(), s.Palette.Warning
	}
	switch st.Network.State {
	case "online":
		return L.ShellOnline(), s.Palette.Success
	case "connecting":
		return L.NetworkConnecting(), s.Palette.Warning
	case "error":
		return L.NetworkError(), s.Palette.Danger
	}
	return L.ShellOffline(), s.Palette.TextMuted
}

// networkChip is the networks' state at the sidebar's bottom or in the top tab
// bar: a dot and a word, which open Settings at Network.
// Returns: its element, whose width the top tab bar keeps (chipMax).
func (a *App) networkChip() ui.Element {
	a.ensureSigs()
	word := func() string {
		a.statusRev.Get()
		a.uiRev.Get()
		w, _ := a.networkState()
		return w
	}
	col := func() s.Color {
		a.statusRev.Get()
		a.uiRev.Get()
		_, c := a.networkState()
		return c
	}
	b := ui.ButtonBase().Key("sb-network").Style(
		s.Height(paneButton), s.Padding(0, 10), s.Radius(7),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	).Label(word).Tooltip(L.NavNetwork()).OnClick(func() {
		a.openSettings(pageNetwork)
	})
	b.Children(func() {
		ui.Row().Style(s.Gap(7), s.Align(s.Center)).Children(func() {
			ui.Box().Style(s.Width(onlineDot), s.Height(onlineDot), s.Radius(onlineDot/2), s.Background(col))
			ui.Text(word).Style(s.FontSize(sizeSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
		})
	})
	return b
}

// networkDot is the rail's networks' state: the dot alone, named in its
// tooltip.
func (a *App) networkDot() {
	a.ensureSigs()
	word := func() string {
		a.statusRev.Get()
		a.uiRev.Get()
		w, _ := a.networkState()
		return w
	}
	col := func() s.Color {
		a.statusRev.Get()
		a.uiRev.Get()
		_, c := a.networkState()
		return c
	}
	b := ui.ButtonBase().Key("rail-network").Style(
		s.Width(36), s.Height(36), s.Radius(9), s.Align(s.Center), s.Justify(s.Center),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
	).Label(word).Tooltip(word).OnClick(func() {
		a.openSettings(pageNetwork)
	})
	b.Children(func() {
		ui.Box().Style(s.Width(onlineDot+2), s.Height(onlineDot+2), s.Radius(onlineDot/2+1), s.Background(col))
	})
}
