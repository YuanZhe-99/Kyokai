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
	// room is the tabs' scroll area and the empty part after it, with the
	// controls added back while they widen a tab outside that area (Home's),
	// less what the networks' state may still grow by.
	room float32
	// active is the shown tab's own width, without the controls, when it is
	// in the scroll area; 0 for Home's.
	active float32
	// others are the other tabs in the scroll area, with their gaps.
	others float32
	// controls is the controls' width in the tab; 0 while it is not known.
	controls float32
}

// controlsInTab decides whether the pane shown keeps its controls in its tab:
// they stay while the bar holds the tab with them, at most tabsRoomMin of the
// other tabs (the rest scroll) and barDragRoom to move the window by; they go
// there only with tabCtlSlack more, so that they never go back and forth.
// Inputs: prev, whether they are there now; f, the widths.
// Notes: what a pane needs before it may (one pane shown, the toolbar's
// width known) and when nothing changes (a menu open) is the caller's.
func controlsInTab(prev bool, f tabFit) bool {
	if f.controls <= 0 {
		return false
	}
	need := f.active + f.controls + min(f.others, tabsRoomMin) + barDragRoom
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
	var scrollSize, listSize, dragSize, chipSize ui.Reader[ui.Size]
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
			vw.topTabPill(ctl, "top-home", appMark, L.NavHome(), nil, shown, nil, func() {
				vw.showHome()
			}, nil)
		})
		plus := iconButtonBase("top-new", shellPlus, L.SidebarNew())
		plus.OnClick(func() {
			a.openPicker("top-tabs", false, "", zoneMiddle)
		})
		a.pickerView("top-tabs", plus)
		scroll := ui.ScrollView().Key("top-tabs-scroll").Style(
			s.Overflow(s.ScrollX), s.Shrink(1), s.MinWidth(0), s.Height(s.Fill),
		)
		scrollSize = scroll.Size()
		scroll.Children(func() {
			list := ui.Row().Key("top-tabs-list").Style(s.Height(s.Fill), s.Align(s.Center), s.Gap(4))
			listSize = list.Size()
			list.Children(func() {
				// The entries before the shown one, the shown one, the rest
				// and the panes in windows of their own.
				ui.Dynamic(func() {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					entries := vw.entries()
					for i, e := range entries {
						if e.shown {
							break
						}
						vw.entryPill(i, e, nil)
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
							vw.entryPill(i, e, vw.ctlCandidate())
							return
						}
					}
				})
				ui.Dynamic(func() {
					vw.rev.Get()
					vw.focusRev.Get()
					a.uiRev.Get()
					entries := vw.entries()
					after := !slices.ContainsFunc(entries, func(e sbEntry) bool { return e.shown })
					for i, e := range entries {
						if e.shown {
							after = true
							continue
						}
						if after {
							vw.entryPill(i, e, nil)
						}
					}
					for _, w := range a.ownWindows() {
						ownWin := w
						h := ownWin.tab.head()
						tk := ownWin.tab.tabKey()
						vw.topTabPill(nil, "top-own-"+tk, h.icon, h.title, nil, false, nil, func() {
							if ownWin.win.win != nil {
								ownWin.win.win.Show()
								ownWin.win.win.Focus()
							}
						}, func(pill, _ ui.Element, _ *ui.Signal[int]) {
							attachTabDrag(pill, a, tk, ownWin.tab.tabTitle(), false)
						})
					}
				})
			})
		})
		drag := ui.Box().Key("top-drag").Style(s.Grow(1), s.MinWidth(func() float32 {
			if vw.inTabSig.Get() != "" {
				return barDragRoom
			}
			return 24
		}), s.Height(s.Fill)).DragWindow()
		dragSize = drag.Size()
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
	})
	vw.watchTabControls(scrollSize, listSize, dragSize, chipSize)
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
// move), the controls as last laid out. Switching to a pane whose tab is not
// laid out yet carries the controls along when they were in a tab, its own
// once known. Nothing changes while a tab is
// dragged, a menu, the picker, search or Settings is open, or a width is not
// laid out yet; leaving the top tab bar takes the controls back.
// Inputs: the sizes of the tabs' scroll area, its list, the empty part after
// it and the networks' state.
// Side effects: setInTab; keeps the widest networks' state (chipMax).
func (vw *viewerWindow) watchTabControls(scrollSize, listSize, dragSize, chipSize ui.Reader[ui.Size]) {
	a := vw.app
	ui.Watch(func() tabCtlIn {
		vw.rev.Get()
		vw.focusRev.Get()
		vw.ctlRev.Get()
		a.uiRev.Get()
		a.prefsRev.Get()
		dragged := vw.draggedSig.Get() != ""
		in := vw.inTabSig.Get()
		sc, li, dr, ch := scrollSize.Get(), listSize.Get(), dragSize.Get(), chipSize.Get()
		pill := vw.pillSig.Get()
		v := vw.ctlCandidate()
		if v == nil {
			return tabCtlIn{}
		}
		key := v.tabKey()
		ctl := vw.controlsWidth(v)
		vw.mu.Lock()
		chipMax := max(vw.chipMax, ch.Width)
		vw.mu.Unlock()
		f := tabFit{controls: ctl, room: sc.Width + tabCtlGap + dr.Width - (chipMax - ch.Width)}
		own := pill.w
		if in == key {
			own -= ctl
		}
		if v == tab(a.home) {
			if in == key {
				f.room += ctl
			}
			f.others = li.Width
		} else {
			f.active = own
			f.others = max(li.Width-pill.w-tabCtlGap, 0)
		}
		return tabCtlIn{
			key: key,
			fit: f,
			// Beside Home alone the list, and so the scroll view, may be
			// empty: the bar is laid out once its scroll view and empty part are.
			known:  sc.Width+dr.Width > 0 && (li.Width > 0 || v == tab(a.home)) && pill.key == key && pill.w > 0,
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
// Inputs: ctl, the pane whose controls the tab may hold (nil for none); tip,
// its tooltip (nil for none); wire, its drag and drop, given the pill and
// the part that drags it.
// Side effects: with ctl, keeps the tab's width for controlsInTab (pillSig).
func (vw *viewerWindow) topTabPill(ctl tab, key string, icon *ui.SVG, title string, tip func() string, selected bool, onClose, onClick func(), wire func(pill, grab ui.Element, dropSide *ui.Signal[int])) {
	bg := s.Transparent
	fg := s.Palette.TextMuted
	weight := s.Regular
	if selected {
		bg = s.Palette.Background
		fg = s.Palette.Text
		weight = s.Bold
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
		}), s.NoShrink(true), s.Padding(0, 6), s.Gap(tabCtlGap), s.Align(s.Center),
		s.Background(bg),
	).OnClick(onClick)
	if selected {
		pill.Style(s.BorderWidth(1), s.BorderColor(s.Palette.Border))
	}
	if tip != nil {
		pill.Tooltip(tip)
	}
	if ctl != nil {
		vw.ensureSigs()
		ctlKey := ctl.tabKey()
		sz := pill.Size()
		ui.Watch(sz.Get, func(z, _ ui.Size) {
			if z.Width > 0 {
				vw.pillSig.Set(pillWidth{key: ctlKey, w: z.Width})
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
		hit := ui.Row().Key(key+"-hit").Style(s.Height(s.Fill), s.Padding(0, 2), s.Gap(6), s.Align(s.Center)).Children(func() {
			if icon != nil {
				ui.Icon(icon).Style(s.FontSize(13), s.TextColor(fg), s.NoShrink(true))
			}
			ui.Text(title).Style(s.FontSize(sizeSmall), s.FontWeight(weight), s.TextColor(fg), s.MaxWidth(160), s.Overflow(s.Clip))
		})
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
// it may hold (the shown entry's), or nil.
func (vw *viewerWindow) entryPill(i int, e sbEntry, ctl tab) {
	a := vw.app
	if e.homeAlone() {
		return
	}
	if len(e.tabs) == 1 {
		v := e.tabs[0]
		h := v.head()
		tk := v.tabKey()
		tip := func() string {
			a.uiRev.Get()
			h := v.head()
			if h.sub == "" {
				return h.title
			}
			return h.title + " · " + h.sub
		}
		vw.topTabPill(ctl, "top-tab-"+tk, h.icon, h.title, tip, e.shown, func() {
			vw.closeTab(v)
		}, func() {
			vw.showGroup(e.g, nil)
		}, func(pill, grab ui.Element, dropSide *ui.Signal[int]) {
			attachTabDrag(grab, a, tk, v.tabTitle(), true)
			wireTabBarDrop(pill, dropSide, a, vw, e.g, tk)
		})
		return
	}
	vw.topTabPill(ctl, "top-group-"+strconv.Itoa(i), paneSplitRight, groupName(e.tabs), nil, e.shown, nil, func() {
		vw.showGroup(e.g, nil)
	}, func(pill, grab ui.Element, dropSide *ui.Signal[int]) {
		grab.Drag(tabDrag{group: e.g})
		wireTabBarDrop(pill, dropSide, a, vw, e.g, "")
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
				sbRow("sb-home", appMark, L.NavHome(), "", homeShown, false, homeShown).OnClick(func() {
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
						row := sbRow("sb-own-"+tk, h.icon, h.title, h.kind, false, false, false).Tooltip(L.SidebarOwnWindow())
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
			row := sbRow("sb-"+tk, h.icon, h.title, h.kind, e.shown, false, e.shown)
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
		sbRow("sb-group-head-"+key, paneSplitRight, groupName(e.tabs), "", false, false, e.shown).Drag(tabDrag{group: e.g}).OnClick(func() {
			vw.showGroup(e.g, nil)
		})
		for _, v := range e.tabs {
			h := v.head()
			tk := v.tabKey()
			sel := e.shown && v == e.focus
			row := sbRow("sb-"+key+"-"+tk, h.icon, h.title, h.kind, sel, true, sel)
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
// accent's tint), a row under a group's name is indented.
func sbRow(key string, icon *ui.SVG, title, kind string, selected, child, strong bool) ui.Element {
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
	row := ui.ButtonBase().Key(key).Style(attrs...).Label(title)
	row.Children(func() {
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
