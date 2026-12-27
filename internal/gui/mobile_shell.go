package gui

import (
	handset "github.com/YuanZhe-99/MyGo-UI/mobile"

	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/YuanZhe-99/Kyokai/internal/engine"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/Kyokai/internal/version"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

var mobBackIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 12H5"/><path d="m12 19-7-7 7-7"/></svg>`))

// MobileView is the root view of the Android controller app: full-screen
// active session when one is open, else the Material 3 adaptive Devices /
// Sessions / Settings shell with predictive back handling and bottom sheets.
func (a *App) MobileView() {
	a.ensureSigs()
	c := ui.Current()
	if a.mobile == nil {
		a.initMobile()
	}
	ms := a.mobile
	ms.ensureSigs()
	// Predictive Back can commit outside a view callback. Keep this window's
	// size reader so a resize or posture change is visible during the gesture.
	size := c.Size()
	lastPal := ms.palette
	applyMobileThemes(lastPal)
	ui.Watch(func() uint64 {
		return ms.rev.Get()
	}, func(_, _ uint64) {
		if ms.palette != lastPal {
			lastPal = ms.palette
			applyMobileThemes(lastPal)
		}
	})

	// Route guards take priority over a committed pop. Previews never change
	// the active input destination or stop a session.
	prevent := func() bool {
		ms.rev.Get()
		a.uiRev.Get()
		if ms.profEditOpen || ms.arrangeSheetOpen || ms.clipSheetOpen || ms.typeTextOpen || ms.menuSheetOpen {
			return true
		}
		if u := ms.views[ms.activeSession]; u != nil {
			u.ensureSigs()
			u.rev.Get()
			if u.kbOpen {
				return true
			}
		}
		return false
	}
	// A selection in a split pane has no route of its own. Register Back only
	// while this selection is visible, leaving an empty root to Android.
	ui.Show(func() bool {
		ms.rev.Get()
		return ms.activeSession == "" && ms.navTab == 0 && ms.selectedDev != "" && a.mobileWide(size.Get()) && !prevent()
	}, func() { handset.BackRouter{func() bool { a.mobileBack(); return true }}.Bind() })
	back := handset.BackRouter{func() bool {
		if !prevent() && len(a.mobilePaths(size.Get())) == 1 {
			return false
		}
		a.mobileBack()
		return true
	}}
	release := func() { a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil) }
	ui.Watch(func() string { ms.rev.Get(); a.uiRev.Get(); return ms.activeSession }, func(active, old string) {
		if active == "" || active != old {
			release()
		}
	})
	ui.OnCleanup(func() { ms.router = nil; release() })

	c.Root().Style(style.Background(func() style.Color {
		ms.rev.Get()
		a.uiRev.Get()
		a.prefsRev.Get()
		a.mu.Lock()
		active := ms.activeSession
		a.mu.Unlock()
		if active != "" && a.mobileSessionCanvasDark(active) {
			return style.RGB(0, 0, 0)
		}
		return a.mobilePaletteForDark(c.Theme().Dark).Surface
	}))

	ui.Column().Key("mob-root").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ms.router = back.FollowStack(func() []string { return a.mobilePaths(size.Get()) }, prevent, func(route *ui.Route) {
			path := route.Path()
			route.Page().Style(style.Background(func() style.Color {
				if path == "/session" && ms.activeSession != "" && a.mobileSessionCanvasDark(ms.activeSession) {
					return style.RGB(0, 0, 0)
				}
				return a.mobilePaletteForDark(c.Theme().Dark).Surface
			}))
			if path == "/session" {
				ui.DynamicOn(func() string { ms.rev.Get(); a.uiRev.Get(); return ms.activeSession }, func(active string) {
					if active != "" {
						a.mobileActiveSessionView(active)
					}
				})
				return
			}
			a.mobileShellLayout(path)
		})
		a.toastView()
		a.mobileSheets()
	})
}

// mobileShellMode captures the outer shell geometry and theme polarity so
// mobileShellLayout only remounts when switching between rail and floating
// island, side placement, wide/compact layout, or light/dark theme — never on
// status refreshes, toasts, or tab changes.
type mobileShellMode struct {
	useSide   bool
	railRight bool
	wide      bool
	dark      bool
}

// mobilePaths identifies the previous screen without putting device IDs in routes.
func (a *App) mobilePaths(size ui.Size) []string {
	ms := a.mobile
	ms.rev.Get()
	a.uiRev.Get()
	paths := []string{"/"}
	if !a.mobileWide(size) {
		switch {
		case ms.navTab == 0 && ms.selectedDev != "":
			paths = append(paths, "/device")
		case ms.navTab == 2 && ms.settingsOpen:
			paths = append(paths, "/settings")
		}
	}
	if ms.activeSession != "" {
		paths = append(paths, "/session")
	}
	return paths
}

// mobileWide uses one geometry rule for content, Back, navigation and toasts.
func (a *App) mobileWide(sz ui.Size) bool {
	ms := a.mobile
	ms.rev.Get()
	return handset.CanSplit(sz.Width, sz.Height, handset.Posture{HalfOpened: ms.posture.HalfOpened, Vertical: ms.posture.Orientation == "vertical"})
}

// mobileLayout resolves the user's rail choice for the given window size.
func (a *App) mobileLayout(size ui.Size) mobileShellMode {
	a.prefsRev.Get()
	wide := a.mobileWide(size)
	a.mu.Lock()
	placement, right := a.prefs.NavPlacement, a.prefs.RailOnRight
	a.mu.Unlock()
	side, right := handset.Placement(cmp.Or(placement, string(handset.SideOnWide))).Rail(wide, right)
	return mobileShellMode{useSide: side, railRight: right, wide: wide}
}

// mobileScrollPadding captures window readers while the view is active.
// A Back gesture can re-evaluate the padding outside the view callback.
func (a *App) mobileScrollPadding(top, side float32) func() style.Edges {
	c := ui.Current()
	size, area := c.Size(), c.SafeArea()
	return func() style.Edges {
		bottom := handset.NavInset(a.mobileLayout(size.Get()).useSide, area.Get().Bottom)
		return style.Edges{Top: top, Right: side, Bottom: bottom, Left: side}
	}
}

// mobileShellLayout keeps the outer shell stable during status updates.
func (a *App) mobileShellLayout(path string) {
	c := ui.Current()
	modeFn := func() mobileShellMode {
		mode := a.mobileLayout(c.Size().Get())
		mode.dark = c.Theme().Dark
		return mode
	}
	ui.DynamicOn(modeFn, func(mode mobileShellMode) {
		mc := a.mobilePaletteForDark(mode.dark)
		if mode.useSide {
			ui.Row().Key("mob-rail-layout").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				if !mode.railRight {
					a.mobileRailView(mc, false)
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
				}
				ui.Column().Key("mob-body").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
					a.mobileTabBody(mc, mode.wide, path)
				})
				if mode.railRight {
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
					a.mobileRailView(mc, true)
				}
			})
			return
		}
		ui.Box().Key("mob-compact-layout").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("mob-body").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				a.mobileTabBody(mc, mode.wide, path)
			})
			a.mobileIsland(mc)
		})
	})
}

func (a *App) mobileSessionCanvasDark(active string) bool {
	if a.mobile != nil && a.mobile.terms[active] != nil {
		return false
	}
	a.mu.Lock()
	v := a.viewers[active]
	svc := a.services[active]
	a.mu.Unlock()
	if v != nil {
		v.mu.Lock()
		ok := v.phase.State == "connected"
		v.mu.Unlock()
		return ok
	}
	if svc != nil {
		svc.mu.Lock()
		ok := svc.phase == svcRunning
		svc.mu.Unlock()
		return ok
	}
	return false
}

func (a *App) mobileBack() {
	ms := a.mobile
	if ms == nil {
		return
	}
	if ms.profEditOpen {
		a.closeMobileProfileEditor()
		return
	}
	if ms.arrangeSheetOpen {
		ms.arrangeSheetOpen = false
		ms.bump()
		return
	}
	if ms.menuSheetOpen {
		ms.menuSheetOpen = false
		ms.bump()
		return
	}
	if ms.typeTextOpen {
		ms.typeTextOpen = false
		ms.bump()
		return
	}
	if ms.clipSheetOpen {
		ms.clipSheetOpen = false
		ms.bump()
		return
	}
	if ms.activeSession != "" {
		if v := ms.views[ms.activeSession]; v != nil && v.kbOpen {
			v.kbOpen = false
			v.kbAutoOpened = false
			v.bump()
			ms.bump()
			return
		}
		a.selectMobileSession("")
		return
	}
	if ms.navTab == 0 && ms.selectedDev != "" {
		a.selectMobileDevice("")
		return
	}
	if ms.navTab == 2 && ms.settingsOpen {
		ms.settingsOpen = false
		ms.bump()
	}
}

// mobileNavItems supplies the same localized destinations for the rail and island.
func mobileNavItems() []handset.Destination {
	return []handset.Destination{
		{Label: L.MobileNavDevices(), Icon: navHome},
		{Label: L.MobileNavSessions(), Icon: barDisplay},
		{Label: L.MobileNavSettings(), Icon: shellGear},
	}
}

// selectMobileSession publishes the active viewer before refreshing its
// keyboard, clipboard, foreground service and host watch. An empty key leaves it.
func (a *App) selectMobileSession(key string) {
	a.mu.Lock()
	ms := a.mobile
	ms.activeSession = key
	a.mu.Unlock()
	ms.bump()
	a.mobileSyncSessions()
	a.homeVisibilityChanged()
}

// selectMobileDevice opens or clears the detail pane and refreshes its watch.
func (a *App) selectMobileDevice(id string) {
	a.mu.Lock()
	ms := a.mobile
	ms.selectedDev = id
	a.mu.Unlock()
	ms.bump()
	a.homeVisibilityChanged()
}

// selectMobileNavTab updates the visible destination for the watch worker.
func (a *App) selectMobileNavTab(idx int) {
	ms := a.mobile
	if idx == 2 && ms.navTab == 2 {
		ms.settingsOpen = false
	}
	a.mu.Lock()
	ms.navTab = idx
	a.mu.Unlock()
	ms.bump()
	a.homeVisibilityChanged()
}

// mobileIsland renders Material 3 Expressive's floating stadium navigation bar:
// centered above the system gesture area on phones and unfolded screens alike.
// The active destination smoothly expands into a tinted pill with icon and
// label; inactive destinations show their icon (with accessible label/tooltip).
func (a *App) mobileIsland(mc mobileColors) {
	c := ui.Current()
	ms := a.mobile
	ui.Show(func() bool { return !handset.KeyboardVisible(c.SafeArea().Get().Bottom) }, func() {
		items := mobileNavItems()
		items[1].Badge = func() { a.mobileSessionBadge(mc, false) }
		colors := handset.IslandColors{SurfaceContainer: mc.SurfaceHigh, SecondaryContainer: mc.SecondaryContainer, OnSecondaryContainer: mc.OnSecondaryContainer, OnSurfaceVariant: mc.OnSurfaceVariant, Outline: mc.OutlineVariant.Alpha(.38)}
		handset.FloatingIsland("mob", colors, 16, items, func() int { ms.rev.Get(); return ms.navTab }, a.selectMobileNavTab, func() float32 { return 0 })
	})
}

// mobileSessionBadge keeps both navigation layouts in sync with open sessions.
func (a *App) mobileSessionBadge(mc mobileColors, rail bool) {
	count := func() int { a.mobile.rev.Get(); a.statusRev.Get(); return a.mobileOpenSessionCount() }
	ui.Show(func() bool { return count() > 0 }, func() {
		label := ui.Text(func() string { return strconv.Itoa(count()) }).Style(style.FontSize(10), style.FontWeight(700), style.Padding(1, 5), style.Radius(8), style.Background(mc.Primary), style.TextColor(mc.OnPrimary))
		if rail {
			label.Style(style.Position(style.Absolute), style.Top(-2), style.Right(4))
		}
	})
}

func (a *App) mobileRailView(mc mobileColors, onRight bool) {
	c := ui.Current()
	ms := a.mobile
	items := mobileNavItems()
	safe := c.SafeArea()
	railEdges := func() (top, right, railBot, left float32) {
		insets := safe.Get()
		top, right, railBot, left = insets.Top, insets.Right, insets.Bottom, insets.Left
		if handset.KeyboardVisible(railBot) {
			railBot = 0
		}
		return
	}
	attrs := []style.Attr{
		style.Height(style.Fill), style.Gap(12), style.NoShrink(true),
		style.Align(style.Center), style.Background(mc.SurfaceContainer),
		style.Width(func() style.Length {
			_, right, _, left := railEdges()
			if onRight {
				return style.Px(mobileRailW + right)
			}
			return style.Px(mobileRailW + left)
		}),
		style.Margin(func() style.Edges {
			top, right, railBot, left := railEdges()
			if onRight {
				return style.Edges{Top: -top, Right: -right, Bottom: -railBot}
			}
			return style.Edges{Top: -top, Bottom: -railBot, Left: -left}
		}),
		style.Padding(func() style.Edges {
			top, right, railBot, left := railEdges()
			if onRight {
				return style.Edges{Top: 14 + top, Right: 8 + right, Bottom: 14 + railBot, Left: 8}
			}
			return style.Edges{Top: 14 + top, Right: 8, Bottom: 14 + railBot, Left: 8 + left}
		}),
	}
	rail := ui.Column().Key("mob-rail").Style(attrs...).Role(ui.RoleTabList)
	rail.Children(func() {
		markBox := ui.Box().Style(style.Width(44), style.Height(44), style.Radius(14), style.Background(mc.PrimaryContainer), style.Align(style.Center), style.Justify(style.Center), style.Margin(2, 0, 10, 0))
		markBox.Children(func() {
			ui.Icon(appMark).Style(style.FontSize(24), style.TextColor(mc.OnPrimaryContainer))
		})
		for i, it := range items {
			idx := i
			dest := it
			onFn := func() bool {
				ms.rev.Get()
				return ms.navTab == idx
			}
			fgFn := func() style.Color {
				if onFn() {
					return mc.OnSecondaryContainer
				}
				return mc.OnSurfaceVariant
			}
			tab := ui.Column().Key("mob-rail-"+strconv.Itoa(idx)).Style(style.Width(style.Fill), style.Height(60), style.Align(style.Center), style.Justify(style.Center), style.Gap(4), style.Overflow(style.Clip), m3Morph(mobileNavPillRadius)).
				Role(ui.RoleTab).Label(dest.Label).Checked(onFn)
			mobile.Ink(tab)
			tab.Children(func() {
				pill := ui.Box().Key("mob-rail-pill-"+strconv.Itoa(idx)).Style(
					style.Width(56), style.Height(32), style.Radius(mobileNavPillRadius),
					style.Align(style.Center), style.Justify(style.Center),
					style.Background(func() style.Color {
						if onFn() {
							return mc.SecondaryContainer
						}
						return style.Transparent
					}),
					ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, Colors: true}),
				)
				pill.Children(func() {
					ui.Icon(dest.Icon).Style(style.FontSize(20), style.TextColor(fgFn))
					if idx == 1 {
						a.mobileSessionBadge(mc, true)
					}
				})
				ui.Text(dest.Label).Style(style.FontSize(11), style.FontWeight(func() style.Weight {
					if onFn() {
						return 600
					}
					return 500
				}), style.TextColor(fgFn), style.NoWrap(true))
			})
			tab.OnClick(func() {
				a.selectMobileNavTab(idx)
			})
		}
	})
}

func (a *App) mobileTabBody(mc mobileColors, wide bool, path string) {
	ms := a.mobile
	ui.Column().Key("mob-safe-top").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		a.withEngineReady(func() {
			ui.DynamicOn(func() int {
				ms.rev.Get()
				return ms.navTab
			}, func(tab int) {
				switch tab {
				case 0:
					a.mobileDevicesTab(mc, wide, path == "/device")
				case 1:
					a.mobileSessionsTab(mc)
				case 2:
					a.mobileSettingsTab(mc, wide, path == "/settings")
				}
			})
		})
	})
}

// ---- Tab 0: Devices & Device Detail -----------------------------------------

// mobileSplitWidths places the divider over a vertical fold in window coordinates.
// The measured origin includes safe insets and a left rail when present.
func mobileSplitWidths(bounds ui.Rect, scale float32, start, end int, normal, fraction float32) (float32, float32) {
	if scale > 0 && start > 0 && end >= start {
		left := float32(start)/scale - bounds.X
		gap := max(1, float32(end-start)/scale)
		if left > 0 && left+gap < bounds.W {
			return left, gap
		}
	}
	if bounds.W <= 0 {
		return normal, 1
	}
	return min(normal, bounds.W*fraction), 1
}

// mobileSplit keeps both panes mounted as Android changes posture or rail placement.
func (a *App) mobileSplit(mc mobileColors, key string, normal, fraction float32, master, detail func()) {
	row := ui.Row().Key(key+"-split").Style(style.Width(style.Fill), style.Height(style.Fill))
	origin := ui.NewSignal(ui.Rect{})
	ui.AfterFrame(func() { origin.Set(row.LayoutBounds()) })
	scale := ui.Current().Scale()
	widths := func() (float32, float32) {
		a.mobile.rev.Get()
		posture := a.mobile.posture
		if posture.Orientation != "vertical" {
			posture.HingeTop, posture.HingeBottom = 0, 0
		}
		return mobileSplitWidths(origin.Get(), scale.Get(), posture.HingeTop, posture.HingeBottom, normal, fraction)
	}
	row.Children(func() {
		ui.Column().Key(key+"-left").Style(style.Width(func() float32 {
			w, _ := widths()
			return w
		}), style.NoShrink(true), style.Height(style.Fill)).Children(master)
		ui.Box().Style(style.Width(func() float32 {
			_, gap := widths()
			return gap
		}), style.NoShrink(true), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(.35)))
		ui.Column().Key(key+"-right").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill), style.Align(style.Center)).Children(detail)
	})
}

func (a *App) mobileDevicesTab(mc mobileColors, wide, detail bool) {
	ms := a.mobile
	if wide {
		a.mobileSplit(mc, "mob-dev", 372, .44, func() {
			a.mobileDevicesList(mc, true)
		}, func() {
			ui.DynamicOn(func() string {
				ms.rev.Get()
				return ms.selectedDev
			}, func(sel string) {
				if sel == "" {
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(a.mobileScrollPadding(0, 0))).Children(func() {
						emptyState("mob-pick-dev", func() {
							ui.Icon(navHome).Style(style.FontSize(36), style.TextColor(mc.OnSurfaceVariant))
						}, L.MobileNoDeviceSelected(), "", nil)
					})
					return
				}
				a.mobileDeviceDetail(mc, sel, false)
			})
		})
		return
	}
	if !detail {
		a.mobileDevicesList(mc, false)
		return
	}
	ui.DynamicOn(func() string {
		ms.rev.Get()
		return ms.selectedDev
	}, func(sel string) {
		if sel != "" {
			a.mobileDeviceDetail(mc, sel, true)
			return
		}
		a.mobileDevicesList(mc, false)
	})
}

func (a *App) mobileDevicesList(mc mobileColors, masterPane bool) {
	ms := a.mobile

	a.mu.Lock()
	initTarget := a.connect.target
	a.mu.Unlock()
	targetSig := ui.NewSignal(initTarget)

	m3TopBar(mc, mobile.TopBarOptions{
		Title: L.MobileNavDevices(),
		Trailing: func() {
			ui.Dynamic(func() {
				a.statusRev.Get()
				word, col := a.networkState()
				pill := m3StatusChip(mc, "mob-net-chip", word, col, true)
				pill.OnClick(func() {
					a.mu.Lock()
					ms.navTab = 2
					a.mu.Unlock()
					ms.settingsPage = mobSetNetworks
					ms.settingsOpen = true
					ms.bump()
					a.homeVisibilityChanged()
				})
			})
		},
	})

	ms.scroll.Track(ui.ScrollView().Key("mob-dev-scroll"), "mob-dev-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(a.mobileScrollPadding(8, 16)), style.Gap(12)).Children(func() {
		// Legacy AI discontinued notice (only shown when leftover AI files/prefs remain).
		ui.Show(func() bool {
			a.statusRev.Get()
			a.prefsRev.Get()
			a.uiRev.Get()
			return a.hasLegacyAI()
		}, func() {
			ui.Column().Key("mob-legacy-ai-card").Style(style.Width(style.Fill), style.Padding(14, 16), style.Radius(mobileCardRadius), style.Background(mc.Warning.Alpha(0.14)), style.BorderWidth(1), style.BorderColor(mc.Warning.Alpha(0.55)), style.Gap(8)).Children(func() {
				ui.Text(L.LegacyAiTitle()).Style(style.FontSize(14), style.FontWeight(700), toneTextColor(mc.Warning))
				ui.Text(L.LegacyAiBody()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
					m3TonalButton(mc, "mob-legacy-ai-clean", L.LegacyAiClean(), a.isBusy("legacy-ai")).Style(style.Height(40)).OnClick(func() {
						a.cleanLegacyAI()
					})
				})
			})
		})

		// This device M3 tonal card and persistence banners (react to statusRev).
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.mu.Lock()
			if a.status == nil {
				a.mu.Unlock()
				return
			}
			st := *a.status
			a.mu.Unlock()

			m3TonalCard(mc, "mob-self-card").Style(style.Padding(14, 16)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
					badge := ui.Box().Style(style.Width(44), style.Height(44), style.Radius(22), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
					badge.Children(func() {
						ui.Icon(appMark).Style(style.FontSize(22), style.TextColor(mc.OnPrimaryContainer))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(L.MobileThisDevice(formatDeviceID(st.DeviceID))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"))
						if st.Name != "" {
							ui.Text(st.Name).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
						}
					})
					m3IconButton("mob-copy-self", rowCopy, L.MobileCopy(), mc.OnSecondaryContainer, mc.SecondaryContainer).Disabled(st.DeviceID == "").OnClick(func() {
						a.copyText(st.DeviceID)
						a.update(func() { a.setToast(L.MobileCopied(), false) })
					})
				})
			})

			if st.Persistence == "memory-only" {
				ui.Column().Key("mob-mem-warn").Style(style.Width(style.Fill), style.Padding(14), style.Radius(mobileCardRadius), style.Background(mc.Warning.Alpha(0.14)), style.Gap(4)).Children(func() {
					ui.Text(L.MobileMemoryOnly()).Style(style.FontWeight(style.Bold), toneTextColor(mc.Warning))
					ui.Text(L.MobileMemoryOnlyHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				})
			} else if st.Persistence == "unreadable" {
				ui.Row().Key("mob-unread-warn").Style(style.Width(style.Fill), style.Padding(14), style.Radius(mobileCardRadius), style.Background(mc.ErrorContainer), style.Align(style.Center), style.Gap(10)).Children(func() {
					ui.Text(L.SecretsUnreadable()).Style(style.FontSize(12), style.TextColor(mc.OnErrorContainer), style.Grow(1))
					m3TonalButton(mc, "mob-start-over", L.MobileForgetIdentity(), false).Style(style.Height(40)).OnClick(func() {
						a.startOver()
					})
				})
			}
		})

		// Connect by ID or address M3 search-bar container (stays mounted while typing).
		connectNow := func() {
			raw := targetSig.Peek()
			devID, addr := parseTarget(raw)
			a.mu.Lock()
			ready := a.canSubmitLocked(devID, addr)
			a.mu.Unlock()
			if !ready {
				return
			}
			a.addMobileRecentTarget(raw)
			a.mobileConnectTarget(devID, addr)
		}
		ui.Column().Key("mob-connect-box").Style(style.Width(style.Fill), style.Padding(12, 14), style.Radius(mobileCardRadius), style.Background(mc.SurfaceHigh), style.Gap(10)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.TextInput(targetSig).Placeholder(L.MobileConnectHint()).
					OnSubmit(connectNow).OnChange(func() {
					a.mu.Lock()
					a.connect.target = targetSig.Peek()
					a.mu.Unlock()
				}).
					Key("mob-conn-in").Label(L.MobileConnectHint()).Style(style.MinHeight(mobileTap)).
					Style(style.Grow(1), style.MinWidth(0), style.Radius(mobileBtnRadius), style.Background(mc.SurfaceLowest), style.BorderWidth(0), style.BorderColor(style.Transparent), style.FontFeatures("tnum"))
				ui.Dynamic(func() {
					raw := targetSig.Get()
					a.statusRev.Get()
					a.uiRev.Get()
					devID, addr := parseTarget(raw)
					a.mu.Lock()
					ready := a.canSubmitLocked(devID, addr)
					a.mu.Unlock()
					m3FilledButton(mc, "mob-conn-btn", L.MobileConnect(), !ready).Style(style.MinHeight(mobileTap)).OnClick(connectNow)
				})
			})
			ui.Text(L.MobileTargetFormats()).Style(style.FontSize(sizeSmall), style.TextColor(mc.OnSurfaceVariant))
			ui.Dynamic(func() {
				a.prefsRev.Get()
				a.mu.Lock()
				recentTargets := slices.Clone(a.prefs.MobileRecentTargets)
				a.mu.Unlock()
				if len(recentTargets) == 0 {
					return
				}
				ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.Gap(6)).Key("mob-recent-targets").Children(func() {
					for i, rt := range recentTargets {
						rt := rt
						ch := ui.ButtonBase().Key("mob-rt-"+strconv.Itoa(i)).Style(style.Height(32), style.Padding(0, 12), style.Radius(mobileChipRadius), style.Background(mc.SurfaceLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.5)), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip)).Label(rt)
						mobile.Ink(ch)
						ch.Children(func() {
							ui.Text(rt).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(mc.OnSurfaceVariant), style.NoWrap(true))
						})
						ch.OnClick(func() {
							a.mu.Lock()
							a.connect.target = rt
							a.mu.Unlock()
							targetSig.Set(rt)
						})
					}
				})
			})
		})

		// Filter control & live device list (reacts to statusRev and filterMode).
		ui.Dynamic(func() {
			a.statusRev.Get()
			ms.rev.Get()
			a.mu.Lock()
			if a.status == nil {
				a.mu.Unlock()
				return
			}
			st := *a.status
			p := a.prefs
			rows := deviceRows(a.status, a.prefs)
			onlineMap := map[string]localapi.NetworkDevice{}
			for _, r := range rows {
				if path, ok := deviceRouteContext(&st, r).onlinePath(r, time.Now()); ok {
					onlineMap[r.id] = path
				}
			}
			a.mu.Unlock()

			if len(rows) > 0 {
				m3Segmented(mc, "mob-dev-filter", ms.filterMode, func(idx int) {
					ms.filterMode = idx
					ms.bump()
				}, L.MobileFilterAll(), L.MobileFilterOnline(), L.MobileFilterOffline())
			}

			// Sort online devices first.
			sorted := slices.Clone(rows)
			slices.SortStableFunc(sorted, func(x, y deviceRow) int {
				_, xOn := onlineMap[x.id]
				_, yOn := onlineMap[y.id]
				if xOn != yOn {
					if xOn {
						return -1
					}
					return 1
				}
				return 0
			})

			filtered := slices.DeleteFunc(sorted, func(r deviceRow) bool {
				_, on := onlineMap[r.id]
				switch ms.filterMode {
				case 1:
					return !on
				case 2:
					return on
				default:
					return false
				}
			})

			if len(filtered) == 0 && len(rows) != 0 {
				ui.Text(L.NoMatchingDevices()).Style(style.TextColor(mc.OnSurfaceVariant))
			} else if len(rows) == 0 {
				hint := L.MobileNoDevicesHint()
				if len(st.Network.Networks) == 0 && !assistantOnline(st.Assistant) {
					hint = L.MobileNoDevicesNoNetwork()
				}
				emptyState("mob-no-devs", func() {
					ui.Icon(navHome).Style(style.FontSize(34), style.TextColor(mc.OnSurfaceVariant))
				}, L.MobileNoDevices(), hint, nil)
			}

			for _, r := range filtered {
				r := r
				path, on := onlineMap[r.id]
				selected := masterPane && ms.selectedDev == r.id
				cardBg := mc.SurfaceLow
				borderCol := mc.OutlineVariant.Alpha(0.45)
				var borderW float32 = 1
				if selected {
					cardBg = mc.SecondaryContainer.Alpha(0.55)
					borderCol = mc.Primary
					borderW = 1.5
				}
				card := ui.Column().Key("mob-dev-row-"+r.id).Style(style.Width(style.Fill), style.Padding(14, 16), style.Gap(10), style.Radius(mobileCardRadius), style.Background(cardBg), style.BorderWidth(borderW), style.BorderColor(borderCol), style.Overflow(style.Clip))
				mobile.Ink(card)
				card.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
						deviceAvatar(r.about)
						ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(3)).Children(func() {
							title := r.about.Name
							if title == "" {
								title = formatDeviceID(r.id)
							}
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
								ui.Text(title).Style(style.FontSize(16), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
								if r.session != nil && r.session.State == "connected" {
									m3StatusChip(mc, "st-"+r.id, L.CardConnected(), mc.Success, false)
								} else if on {
									m3StatusChip(mc, "st-"+r.id, L.CardOnline(), mc.Success, false)
								} else {
									m3StatusChip(mc, "st-"+r.id, L.MobileFilterOffline(), mc.OnSurfaceVariant, false)
								}
							})
							sub := formatDeviceID(r.id)
							if actual := sessionRouteLabel(r.session); actual != "" {
								sub += " · " + actual
							} else if on && path.Source != "" {
								sub += " · " + networkPathNote(path)
							} else if osLabel := osName(r.about.OS); osLabel != "" {
								sub += " · " + osLabel
							}
							ui.Text(sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
						})
						if slices.Contains(r.features, "wake") {
							m3IconButton("mob-wake-"+r.id, shellSun, L.MobileActionWake(), mc.OnSurfaceVariant, mc.SurfaceHigh).OnClick(func() {
								a.wakeHost(r.id)
							})
						}
						m3IconButton("mob-qdesk-"+r.id, kindDesktop, L.MobileOpenDesktop(), mc.OnPrimaryContainer, mc.PrimaryContainer).OnClick(func() {
							a.mobileOpenDesktop(r.id, "")
						})
					})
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
						if rg := a.watch.rings[r.id]; rg != nil {
							cr = *rg
						}
						a.mu.Unlock()
						if cw != nil {
							a.mobileCompactStatusStrip(mc, r.id, cw, &cr, a.nowTime())
						}
					})
				})
				card.OnClick(func() {
					a.selectMobileDevice(r.id)
				})
			}

			// Others in my networks.
			if p.OthersInNetworks {
				others := networkOthersWithAssistant(st.Network.Networks, st.Assistant, rows, st.DeviceID)
				if len(others) > 0 {
					ui.Text(L.MobileOthersTitle()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant), style.Margin(8, 0, 0, 2))
					for _, o := range others {
						o := o
						row := ui.Row().Key("mob-other-"+o.id).Style(style.Width(style.Fill), style.MinHeight(64), style.Padding(12, 14), style.Radius(mobileCardRadius), style.Background(mc.SurfaceLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant), style.BorderStyle(style.Dashed), style.Align(style.Center), style.Gap(12))
						row.Children(func() {
							ui.Box().Style(style.Width(38), style.Height(38), style.Radius(19), style.Background(mc.SurfaceHigh), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Icon(kindDesktop).Style(style.FontSize(18), style.TextColor(mc.OnSurfaceVariant))
							})
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								name := o.path.Name
								if name == "" {
									name = formatDeviceID(o.id)
								}
								ui.Text(name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
								subLine := formatDeviceID(o.id)
								if o.network != "" {
									subLine += " · " + o.network
								}
								ui.Text(subLine).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
							})
							m3TonalButton(mc, "mob-other-conn-"+o.id, L.MobileConnect(), false).Style(style.Height(40)).OnClick(func() {
								a.mobileOpenDesktop(o.id, "")
							})
						})
					}
				}
			}
		})
	})
}

// mobileCompactStatusStrip renders the 4-metric compact host telemetry strip
// inside a mobile device card, respecting freshness and staleness rules.
func (a *App) mobileCompactStatusStrip(mc mobileColors, devID string, w *localapi.Watched, rings *hostRings, now time.Time) {
	fresh := statusFreshness(w.ReceivedAt, now)
	if fresh == statusNone || w.Sample == nil {
		a.statusWords(w)
		return
	}
	figs := compactFigures(w.Sample, rings)
	attrs := []style.Attr{
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(mobileTileRadius),
		style.Background(mc.SurfaceContainer), style.Gap(6),
	}
	if fresh == statusDim {
		attrs = append(attrs, style.Opacity(0.55))
	}
	col := ui.Column().Key("mob-cstats-" + devID).Style(attrs...)
	col.Children(func() {
		ui.Box().Key("mob-cgrid-"+devID).Style(style.Columns(style.Repeat(4, style.Fr(1))), style.Gap(10), style.Width(style.Fill)).Children(func() {
			for _, f := range figs {
				ui.Column().Style(style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(f.name).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
					ui.Row().Style(style.Gap(2), style.Align(style.End), style.MinWidth(0)).Children(func() {
						ui.Text(f.value).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"), style.SingleLine(true))
						ui.Text(f.unit).Style(style.FontSize(10), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true), style.Padding(0, 0, 1, 0))
					})
					ui.Box().Style(style.Width(style.Fill), style.Height(4), style.Radius(2), style.Background(mc.SurfaceHighest)).Children(func() {
						ui.Box().Style(style.Height(4), style.Width(style.Percent(f.fill*100)), style.Radius(2), style.Background(f.col))
					})
				})
			}
		})
		if fresh == statusDim {
			age := int(now.Sub(time.UnixMilli(w.ReceivedAt)).Seconds())
			ui.Text(L.StatusUpdatedAgo(strconv.Itoa(age))).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant))
		}
	})
}

func (a *App) mobileConnectTarget(device, address string) {
	if address != "" {
		a.identify(address, func(id, addr string) {
			a.mobileOpenDesktop(id, addr)
		})
		return
	}
	if device != "" {
		a.mobileOpenDesktop(device, "")
	}
}

func (a *App) mobileOpenDesktop(device, address string) {
	a.connectDevice(device, address, a.recentAbout(device))
}

func (a *App) mobileOpenNanokvm(device, address string) {
	key := a.connectNanokvm(device, address)
	if a.mobile != nil {
		a.selectMobileSession(key)
	}
}

func (a *App) mobileOpenService(device, address, service string) {
	if service == serviceSSH {
		a.mobileStartSSH(device, address)
		return
	}
	key := a.openService(device, address, service)
	if a.mobile != nil {
		a.selectMobileSession(key)
	}
}

// mobileDeviceSnap holds a point-in-time snapshot of a device's row, network
// reachability, watched telemetry, and ring history for mobileDeviceDetail.
type mobileDeviceSnap struct {
	row      *deviceRow
	netDev   localapi.NetworkDevice
	routeCtx routeContext
	online   bool
	watched  *localapi.Watched
	rings    hostRings
}

// mobileDeviceSnapshot reads the current status/watch snapshot for device.
func (a *App) mobileDeviceSnapshot(device string) mobileDeviceSnap {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status == nil {
		return mobileDeviceSnap{}
	}
	st := *a.status
	rows := deviceRows(a.status, a.prefs)
	var snap mobileDeviceSnap
	for i := range rows {
		if rows[i].id == device {
			r := rows[i]
			snap.row = &r
			snap.routeCtx = deviceRouteContext(a.status, r)
			snap.netDev, snap.online = snap.routeCtx.onlinePath(r, time.Now())
			break
		}
	}
	for i := range st.Watching {
		if st.Watching[i].DeviceID == device {
			w := st.Watching[i]
			snap.watched = &w
			break
		}
	}
	if rg := a.watch.rings[device]; rg != nil {
		snap.rings = *rg
	}
	return snap
}

func (a *App) mobileDeviceDetail(mc mobileColors, device string, showBack bool) {
	ms := a.mobile
	a.mu.Lock()
	pInit := a.prefs
	a.mu.Unlock()
	if ms.aliasDev != device {
		ms.aliasDev = device
		ms.aliasDirty = false
	}
	if !ms.aliasDirty {
		ms.aliasEdit = pInit.Aliases[device]
	}
	routeSig := ui.NewSignal(ms.routeAddAddr)
	aliasSig := ui.NewSignal(ms.aliasEdit)

	existsFn := func() bool {
		a.statusRev.Get()
		return a.mobileDeviceSnapshot(device).row != nil
	}

	ui.DynamicOn(existsFn, func(exists bool) {
		if !exists {
			m3TopBar(mc, mobile.TopBarOptions{
				Title: L.MobileNavDevices(),
				Leading: func() {
					if showBack {
						m3IconButton("mob-det-back", mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.selectMobileDevice("")
						})
					}
				},
			})
			emptyState("mob-dev-gone", func() {
				ui.Icon(navHome).Style(style.FontSize(34), style.TextColor(mc.OnSurfaceVariant))
			}, L.MobileDeviceGone(), "", nil)
			return
		}

		titleFn := func() string {
			a.statusRev.Get()
			a.prefsRev.Get()
			snap := a.mobileDeviceSnapshot(device)
			if snap.row != nil && snap.row.about.Name != "" {
				return snap.row.about.Name
			}
			return formatDeviceID(device)
		}

		// TopAppBar only rebuilds if the device's display title changes.
		ui.DynamicOn(titleFn, func(title string) {
			m3TopBar(mc, mobile.TopBarOptions{
				Title: title,
				Leading: func() {
					if showBack {
						m3IconButton("mob-det-back", mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.selectMobileDevice("")
						})
					}
				},
			})
		})

		// ScrollView stays permanently mounted across periodic status refreshes so
		// the user's scroll position is never reset to the top.
		ms.scroll.Track(ui.ScrollView().Key("mob-det-scroll-"+device), "mob-det-scroll-"+device).Style(style.Grow(1), style.Width(style.Fill), style.Padding(a.mobileScrollPadding(8, 16)), style.Gap(14)).Children(func() {
			// 1. Hero identity & summary card (live online chip, latency, uptime).
			m3TonalCard(mc, "mob-det-head").Children(func() {
				ui.Dynamic(func() {
					a.statusRev.Get()
					a.prefsRev.Get()
					snap := a.mobileDeviceSnapshot(device)
					if snap.row == nil {
						return
					}
					r := *snap.row
					title := r.about.Name
					if title == "" {
						title = formatDeviceID(r.id)
					}
					now := time.Now()
					var sample *localapi.SystemSample
					if snap.watched != nil && statusFreshness(snap.watched.ReceivedAt, now) != statusNone {
						sample = snap.watched.Sample
					}
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
						deviceAvatar(r.about)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
							ui.Text(title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(mc.OnSurface), style.SingleLine(true))
							var meta []string
							meta = append(meta, formatDeviceID(r.id))
							if osLabel := osName(r.about.OS); osLabel != "" {
								meta = append(meta, osLabel)
							}
							if r.about.Model != "" {
								meta = append(meta, r.about.Model)
							}
							ui.Text(strings.Join(meta, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
						})
						if r.session != nil && r.session.State == "connected" {
							m3StatusChip(mc, "det-st-"+r.id, L.CardConnected(), mc.Success, false)
						} else if snap.online {
							m3StatusChip(mc, "det-st-"+r.id, L.CardOnline(), mc.Success, false)
						} else {
							m3StatusChip(mc, "det-st-"+r.id, L.MobileFilterOffline(), mc.OnSurfaceVariant, false)
						}
					})
					var subChips []string
					if actual := sessionRouteLabel(r.session); actual != "" {
						subChips = append(subChips, actual)
					} else if snap.online && snap.netDev.Source != "" {
						subChips = append(subChips, networkPathNote(snap.netDev))
					} else if snap.routeCtx.lan {
						subChips = append(subChips, L.RouteLAN())
					}
					if sample != nil && sample.UptimeS > 0 {
						subChips = append(subChips, L.StatusUpFor(uptime(sample.UptimeS)))
					}
					if len(subChips) > 0 {
						ui.Text(strings.Join(subChips, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
					}
				})
			})

			// 2. Primary & service actions card with M3 Expressive icons.
			m3Card(mc, "mob-det-actions").Children(func() {
				m3FilledIconButton(mc, "mob-act-desk-"+device, kindDesktop, L.MobileOpenDesktop(), false).Style(style.Width(style.Fill)).OnClick(func() {
					a.mobileOpenDesktop(device, "")
				})
				actionsKeyFn := func() string {
					a.statusRev.Get()
					snap := a.mobileDeviceSnapshot(device)
					if snap.row == nil {
						return ""
					}
					r := *snap.row
					var sample *localapi.SystemSample
					if snap.watched != nil && statusFreshness(snap.watched.ReceivedAt, time.Now()) != statusNone {
						sample = snap.watched.Sample
					}
					var items []string
					if slices.Contains(r.features, "wake") {
						items = append(items, "wake")
					}
					items = append(items, menuServices(sample, r.features)...)
					return strings.Join(items, ",")
				}
				ui.DynamicOn(actionsKeyFn, func(spec string) {
					if spec == "" {
						return
					}
					type actSpec struct {
						key   string
						icon  *ui.SVG
						label string
						tonal bool
						tap   func()
					}
					var tiles []actSpec
					for _, name := range strings.Split(spec, ",") {
						switch name {
						case "wake":
							tiles = append(tiles, actSpec{
								key: "mob-act-wake-" + device, icon: shellSun, label: L.MobileActionWake(), tonal: true,
								tap: func() { a.wakeHost(device) },
							})
						case serviceSSH:
							tiles = append(tiles, actSpec{
								key: "mob-act-ssh-" + device, icon: kindSSH, label: L.MobileServiceSsh(),
								tap: func() { a.mobileOpenService(device, "", serviceSSH) },
							})
						case serviceRDP:
							tiles = append(tiles, actSpec{
								key: "mob-act-rdp-" + device, icon: kindRDP, label: L.MobileServiceRdp(),
								tap: func() { a.mobileOpenService(device, "", serviceRDP) },
							})
						case serviceVNC:
							tiles = append(tiles, actSpec{
								key: "mob-act-vnc-" + device, icon: kindVNC, label: L.MobileServiceVnc(),
								tap: func() { a.mobileOpenService(device, "", serviceVNC) },
							})
						case serviceNanokvm:
							tiles = append(tiles, actSpec{
								key: "mob-act-kvm-" + device, icon: kindNanokvm, label: L.MobileNanokvm(),
								tap: func() { a.mobileOpenNanokvm(device, "") },
							})
						}
					}
					for i := 0; i < len(tiles); i += 2 {
						end := min(i+2, len(tiles))
						pair := tiles[i:end]
						ui.Row().Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
							for _, t := range pair {
								tile := t
								m3ActionTile(mc, tile.key, tile.icon, tile.label, tile.tonal).OnClick(tile.tap)
							}
						})
					}
				})
			})

			// 3. Full Pulse-style Host Status Dashboard. The card and measurement
			// container stay permanently mounted outside ui.Dynamic so Size() never
			// resets to 0 on status/watch ticks (preventing 2-col <-> 1-col flicker
			// and scroll clamp jumps on narrow phones).
			m3Card(mc, "mob-det-status-"+device).Children(func() {
				statusBox := ui.Column().Key("mob-stat-box-"+device).Style(style.Width(style.Fill), style.Gap(10))
				statusBoxSize := statusBox.Size()
				statusBox.Children(func() {
					ui.Dynamic(func() {
						a.statusRev.Get()
						a.watchRev.Get()
						snap := a.mobileDeviceSnapshot(device)
						if snap.row == nil {
							return
						}
						now := a.nowTime()
						fresh := statusNone
						if snap.watched != nil {
							fresh = statusFreshness(snap.watched.ReceivedAt, now)
						}
						a.mobileDeviceStatusSection(mc, *snap.row, snap.online, snap.watched, &snap.rings, fresh, now, statusBoxSize)
					})
				})
			})

			// 4. Routes section (TextInput stays permanently mounted across refreshes).
			m3Card(mc, "mob-det-routes").Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobileSectionRoutes()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
					m3IconButton("mob-route-probe-"+device, rowRefresh, L.FilesRefresh(), mc.OnSurfaceVariant, mc.SurfaceContainer).OnClick(func() {
						devs := []string{device}
						go func() {
							_, _ = a.requestWith(localapi.Request{Type: localapi.RequestRoutesProbe, Probe: &devs})
						}()
					})
				})
				ui.Dynamic(func() {
					a.statusRev.Get()
					snap := a.mobileDeviceSnapshot(device)
					if snap.row == nil {
						return
					}
					r := *snap.row
					views := routeViews(r, snap.routeCtx)
					routeChoice := func(id, label, sub string, chosen bool, pick func(), del func()) {
						attrs := []style.Attr{
							style.Width(style.Fill), style.MinHeight(50), style.Padding(8, 12),
							style.Radius(mobileTileRadius), style.Align(style.Center), style.Gap(10), style.Overflow(style.Clip),
						}
						if chosen {
							attrs = append(attrs, style.Background(mc.SecondaryContainer.Alpha(0.65)))
						}
						row := ui.Row().Key(id).Style(attrs...)
						if pick != nil {
							mobile.Ink(row)
						}
						row.Children(func() {
							radio := ui.Box().Style(style.Width(20), style.Height(20), style.Radius(10), style.BorderWidth(2), style.BorderColor(mc.Primary), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
							if chosen {
								radio.Children(func() {
									ui.Box().Style(style.Width(10), style.Height(10), style.Radius(5), style.Background(mc.Primary))
								})
							}
							ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
								ui.Text(label).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
								if sub != "" {
									ui.Text(sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
								}
							})
							if del != nil {
								m3IconButton(id+"-del", paneClose, L.MobileRemove(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
									del()
								})
							}
						})
						if pick != nil {
							row.OnClick(pick)
						}
					}
					routeChoice("mob-rt-auto-"+r.id, L.MobileRouteAuto(), L.MobileRouteAutoHint(), r.prefer == "", func() {
						go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr("")})
					}, nil)
					for _, rv := range views {
						rv := rv
						want := rv.prefer
						lbl := rv.address
						if rv.address == "" {
							if rv.prefer == preferAssistant {
								lbl = routeSourceLabel(rv.source, rv.networkKind)
							} else {
								lbl = L.RouteNetwork()
							}
						}
						var delFn func()
						if rv.address != "" && !rv.isAuto() {
							addr := rv.address
							delFn = func() {
								go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Remove: addr})
							}
						}
						sub := routeMobileSubLabel(rv)
						if rv.isAuto() {
							if sub != "" {
								sub = L.RouteSharedByDevice() + " · " + sub
							} else {
								sub = L.RouteSharedByDevice()
							}
						}
						pick := func() {
							go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr(want)})
						}
						if !rv.selectable() {
							pick = nil
						}
						routeChoice("mob-rt-"+rv.prefer+"-"+r.id, lbl, sub, routePreferMatches(r.prefer, rv), pick, delFn)
					}
				})
				addRoute := func() {
					addr := strings.TrimSpace(routeSig.Peek())
					if addr == "" {
						return
					}
					ms.routeAddAddr = ""
					routeSig.Set("")
					go a.setRoutes(localapi.RoutesChange{DeviceID: device, Add: addr})
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(routeSig).Placeholder(L.MobileRouteAddHint()).
						OnSubmit(addRoute).OnChange(func() { ms.routeAddAddr = routeSig.Peek() }).
						Key("mob-rt-add-"+device).Label(L.MobileRouteAdd()).Style(style.Grow(1), style.MinWidth(0))
					ui.Dynamic(func() {
						empty := strings.TrimSpace(routeSig.Get()) == ""
						m3TonalButton(mc, "mob-rt-add-btn-"+device, "+", empty).Style(style.Height(44)).OnClick(addRoute)
					})
				})
			})

			// 4b. Multi-display profile default selector card.
			a.mobileDeviceProfileCard(mc, device)

			// 5. Saved sign-ins & Remove device (alias TextInput stays mounted).
			saveAlias := func() {
				ms.aliasDirty = false
				ms.aliasEdit = aliasSig.Peek()
				a.setAlias(device, strings.TrimSpace(ms.aliasEdit))
			}
			m3Card(mc, "mob-det-saved").Children(func() {
				ui.Text(L.MobileSectionSignIn()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(aliasSig).Placeholder(L.MobileDeviceName()).
						OnSubmit(saveAlias).OnChange(func() {
						ms.aliasEdit = aliasSig.Peek()
						ms.aliasDirty = true
					}).
						Key("mob-alias-"+device).Label(L.MobileDeviceName()).Style(style.Grow(1), style.MinWidth(0))
					m3TonalButton(mc, "mob-alias-save-"+device, L.MobileSave(), false).Style(style.Height(44)).OnClick(saveAlias)
				})
				ui.Dynamic(func() {
					a.statusRev.Get()
					snap := a.mobileDeviceSnapshot(device)
					if snap.row == nil {
						return
					}
					r := *snap.row
					if r.saved.Password || r.saved.Key {
						ui.Row().Style(style.Width(style.Fill), style.MinHeight(46), style.Align(style.Center)).Children(func() {
							lbl := L.MobileSavedPassword()
							if r.saved.Key && !r.saved.Password {
								lbl = L.MobileSignInKey() + " (" + L.MobileKeyAdmitted() + ")"
							}
							ui.Text(lbl).Style(style.Grow(1), style.TextColor(mc.OnSurface))
							m3OutlinedButton(mc, "mob-forget-pw-"+r.id, L.MobileForget(), mc.OnSurface, false).Style(style.Height(40)).OnClick(func() {
								a.forgetPassword(r.id)
							})
						})
					}
					for _, svc := range []struct {
						id   string
						has  bool
						name string
					}{
						{serviceSSH, r.saved.SSH, L.MobileServiceSsh()},
						{serviceRDP, r.saved.RDP, L.MobileServiceRdp()},
						{serviceVNC, r.saved.VNC, L.MobileServiceVnc()},
					} {
						if !svc.has {
							continue
						}
						svcID := svc.id
						ui.Row().Style(style.Width(style.Fill), style.MinHeight(46), style.Align(style.Center)).Children(func() {
							ui.Text(svc.name).Style(style.Grow(1), style.TextColor(mc.OnSurface))
							m3OutlinedButton(mc, "mob-forget-"+svcID+"-"+r.id, L.MobileForget(), mc.OnSurface, false).Style(style.Height(40)).OnClick(func() {
								go func() {
									_, _ = a.requestWith(localapi.Request{Type: localapi.RequestCredentialsForget, DeviceID: r.id, Service: svcID})
								}()
							})
						})
					}
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)), style.Margin(4, 0))
				rm := ui.ButtonBase().Key("mob-rm-dev-"+device).Style(style.Width(style.Fill), style.Height(46), style.Background(mc.ErrorContainer), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip), m3Morph(mobileBtnRadius)).Label(L.MobileRemoveDevice())
				mobile.Ink(rm)
				rm.Children(func() {
					ui.Text(L.MobileRemoveDevice()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnErrorContainer))
				})
				rm.OnClick(func() {
					if a.confirm(L.MobileRemoveDeviceHint(titleFn()), L.MobileRemove()) {
						a.removeDevice(device)
						a.selectMobileDevice("")
					}
				})
			})
		})
	})
}

// mobileDeviceStatusSection renders the full Pulse-style host status dashboard
// on the Device Detail screen, showing live metrics, sub-readings, and 2-minute
// dot histories when fresh samples exist, or clear freshness/credential wording.
// Inputs: boxSize is the persistent container Size() signal hoisted outside
// ui.Dynamic so periodic telemetry ticks keep stable column counts without
// 1-frame 2-column flashes.
func (a *App) mobileDeviceStatusSection(mc mobileColors, r deviceRow, online bool, w *localapi.Watched, rings *hostRings, fresh freshness, now time.Time, boxSize ui.Reader[ui.Size]) {
	detCtx := ui.Current()
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Text(L.MobileSectionStatus()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
		if w != nil && w.Sample != nil && fresh == statusShown {
			ui.Text(L.StatusEvery()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
		} else if w != nil && w.Sample != nil && fresh == statusDim {
			age := int(now.Sub(time.UnixMilli(w.ReceivedAt)).Seconds())
			ui.Text(L.StatusUpdatedAgo(strconv.Itoa(age))).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
		}
	})

	if w == nil || w.Sample == nil || fresh == statusNone {
		if w != nil {
			a.statusWords(w)
		} else if !r.saved.Password && !r.saved.Key {
			ui.Text(L.MobileStatusNeedsSignIn()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))
		} else if !online {
			ui.Text(L.MobileOfflineHint()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))
		} else {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				busyMark(L.StatusGetting(), busySize)
				ui.Text(L.StatusGetting()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))
			})
		}
		return
	}

	metrics := hostMetrics(w.Sample, rings)
	gAttrs := []style.Attr{
		style.Columns(func() style.TrackList {
			boxW := boxSize.Get().Width
			effW := boxW
			if effW <= 0 && detCtx != nil {
				// First-frame estimate before boxSize measures (ScrollView 32dp + m3Card 34dp).
				if ww := detCtx.Size().Get().Width; ww > 66 {
					effW = ww - 66
				}
			}
			cols := 2
			if effW > 0 && effW < 330 {
				cols = 1
			} else if effW >= 760 {
				cols = 3
			}
			tracks := make([]style.Track, cols)
			if boxW > 0 {
				tileW := max((boxW-10*float32(cols-1))/float32(cols), 120)
				for i := range tracks {
					tracks[i] = style.Fixed(tileW)
				}
			} else {
				for i := range tracks {
					tracks[i] = style.Fr(1)
				}
			}
			return style.Tracks(tracks...)
		}),
		style.Gap(10), style.Width(style.Fill),
	}
	if fresh == statusDim {
		gAttrs = append(gAttrs, style.Opacity(0.55))
	}
	g := ui.Box().Key("mob-stat-grid-" + r.id).Style(gAttrs...)
	g.Children(func() {
		for _, m := range metrics {
			ui.Column().Key("mob-mt-"+r.id+"-"+m.key).Style(style.MinWidth(0), style.Padding(12), style.Gap(6), style.Radius(mobileTileRadius), style.Background(mc.SurfaceContainer)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Icon(m.icon).Style(style.Width(15), style.Height(15), style.TextColor(m.col))
					ui.Text(m.name).Style(style.FontSize(12), style.FontWeight(700), style.TextColor(m.col), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
				})
				ui.Text(m.caption).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
				ui.Row().Style(style.Gap(3), style.Align(style.End)).Children(func() {
					ui.Text(m.value).Style(style.FontSize(22), style.FontWeight(700), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"), style.SingleLine(true))
					ui.Text(m.unit).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true), style.Padding(0, 0, 2, 0))
				})
				if len(m.subs) > 0 {
					ui.Row().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
						for _, sub := range m.subs {
							ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(sub[0]).Style(style.FontSize(10), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
								ui.Text(sub[1]).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"), style.SingleLine(true))
							})
						}
					})
				}
				dotHistory(m.series, m.top, 4, m.col)
			})
		}
	})
}

// ---- Tab 1: Open Sessions ---------------------------------------------------

func (a *App) mobileSessionsTab(mc mobileColors) {
	ms := a.mobile

	m3TopBar(mc, mobile.TopBarOptions{
		Title: L.MobileNavSessions(),
		Trailing: func() {
			m3IconButton("mob-sess-clip", barClipboard, L.MobileClipHistory(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
				ms.clipSheetOpen = true
				ms.bump()
			})
		},
	})

	ms.scroll.Track(ui.ScrollView().Key("mob-sess-scroll"), "mob-sess-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(a.mobileScrollPadding(8, 16)), style.Gap(10)).Children(func() {
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.uiRev.Get()
			ms.rev.Get()
			type termEntry struct {
				key string
				ts  *mobileTermSession
			}
			a.mu.Lock()
			viewers := make([]*viewer, 0, len(a.viewers))
			for _, v := range a.viewers {
				viewers = append(viewers, v)
			}
			services := make([]*serviceTab, 0, len(a.services))
			for _, s := range a.services {
				services = append(services, s)
			}
			terms := make([]termEntry, 0, len(ms.terms))
			for k, ts := range ms.terms {
				terms = append(terms, termEntry{k, ts})
			}
			a.mu.Unlock()

			slices.SortFunc(viewers, func(x, y *viewer) int { return cmp.Compare(x.tabKey(), y.tabKey()) })
			slices.SortFunc(services, func(x, y *serviceTab) int { return cmp.Compare(x.tabKey(), y.tabKey()) })
			slices.SortFunc(terms, func(x, y termEntry) int { return cmp.Compare(x.key, y.key) })

			if len(viewers) == 0 && len(services) == 0 && len(terms) == 0 {
				emptyState("mob-no-sess", func() {
					ui.Icon(barDisplay).Style(style.FontSize(36), style.TextColor(mc.OnSurfaceVariant))
				}, L.MobileNoSessions(), "", nil)
				return
			}

			sessRow := func(key, title, kind, state string, icon *ui.SVG, onOpen, onClose func()) {
				row := ui.Row().Key("mob-srow-"+key).Style(style.Width(style.Fill), style.MinHeight(70), style.Padding(12, 16), style.Radius(mobileCardRadius), style.Background(mc.SurfaceLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip))
				mobile.Ink(row)
				row.Children(func() {
					badge := ui.Box().Style(style.Width(44), style.Height(44), style.Radius(22), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
					badge.Children(func() {
						ui.Icon(icon).Style(style.FontSize(20), style.TextColor(mc.OnPrimaryContainer))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
						ui.Text(title).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
						ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
							ui.Text(kind).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
							col := mc.OnSurfaceVariant
							if state == "connected" {
								col = mc.Success
							} else if state == "connecting" || state == "confirming" || state == "reconnecting" {
								col = mc.Warning
							}
							m3StatusChip(mc, "sr-"+key, state, col, false)
						})
					})
					m3IconButton("mob-sclose-"+key, paneClose, L.MobileDisconnect(), mc.OnSurfaceVariant, mc.SurfaceHigh).OnClick(func() {
						onClose()
					})
				})
				row.OnClick(func() {
					onOpen()
				})
			}

			for _, v := range viewers {
				v := v
				kind := L.MobileDesktop()
				ic := kindDesktop
				if v.kvm {
					kind = L.MobileNanokvm()
					ic = kindNanokvm
				}
				v.mu.Lock()
				st := v.phase.State
				v.mu.Unlock()
				sessRow(v.tabKey(), v.title, kind, st, ic, func() {
					a.selectMobileSession(v.tabKey())
				}, func() {
					v.disconnect()
					ms.bump()
					a.mobileSyncSessions()
				})
			}

			for _, te := range terms {
				key, ts := te.key, te.ts
				ts.mu.Lock()
				st := ts.state
				ts.mu.Unlock()
				sessRow(key, ts.name, L.MobileServiceSsh(), st, kindSSH, func() {
					a.selectMobileSession(key)
				}, func() {
					a.mobileCloseSSH(key)
					ms.bump()
					a.mobileSyncSessions()
				})
			}

			for _, s := range services {
				s := s
				s.mu.Lock()
				st := s.phase
				s.mu.Unlock()
				ic := kindRDP
				if s.service == serviceVNC {
					ic = kindVNC
				}
				sessRow(s.tabKey(), s.name, s.kind, st, ic, func() {
					a.selectMobileSession(s.tabKey())
				}, func() {
					s.disconnect()
					ms.bump()
					a.mobileSyncSessions()
				})
			}
		})
	})
}

// ---- Tab 2: Settings, Networks, Keys, Input, Appearance, Diagnostics --------

type mobileSettingsKey struct {
	open bool
	pg   mobileSettingsPage
}

func (a *App) mobileSettingsTab(mc mobileColors, wide, detail bool) {
	ms := a.mobile
	if wide {
		// Keep the wide split and left category ScrollView permanently mounted
		// across page switches so tapping a lower category never snaps scroll to top.

		a.mobileSplit(mc, "mob-set", 296, .43, func() {
			m3TopBar(mc, mobile.TopBarOptions{Title: L.MobileNavSettings()})
			ms.scroll.Track(ui.ScrollView().Key("mob-set-cats"), "mob-set-cats").Style(style.Grow(1), style.Width(style.Fill), style.Padding(a.mobileScrollPadding(8, 12)), style.Gap(4)).Children(func() {
				ui.Dynamic(func() {
					ms.rev.Get()
					a.statusRev.Get()
					a.prefsRev.Get()
					a.uiRev.Get()
					curPg := ms.settingsPage
					for _, cat := range a.mobileSettingsCats() {
						cat := cat
						on := curPg == cat.p
						attrs := []style.Attr{
							style.Width(style.Fill), style.MinHeight(56), style.Padding(8, 14),
							style.Radius(28), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip),
						}
						fg := mc.OnSurface
						icCol := mc.OnSurfaceVariant
						if on {
							attrs = append(attrs, style.Background(mc.SecondaryContainer), style.Checked(style.Background(mc.SecondaryContainer), style.TextColor(mc.OnSecondaryContainer)))
							fg = mc.OnSecondaryContainer
							icCol = mc.OnSecondaryContainer
						}
						row := ui.Row().Key("mob-cat-" + strconv.Itoa(int(cat.p))).Style(attrs...).Role(ui.RoleButton).Label(cat.label).Selected(on).Focusable()
						mobile.Ink(row)
						row.Children(func() {
							ui.Icon(cat.icon).Style(style.FontSize(20), style.TextColor(icCol))
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(cat.label).Style(style.FontWeight(600), style.TextColor(fg))
								ui.Text(cat.sub).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant))
							})
						})
						row.OnClick(func() {
							ms.settingsPage = cat.p
							ms.settingsOpen = true
							ms.bump()
						})
					}
				})
			})
		}, func() {
			ui.DynamicOn(func() mobileSettingsPage {
				ms.rev.Get()
				return ms.settingsPage
			}, func(pg mobileSettingsPage) {
				ui.Column().Style(style.Width(style.Fill), style.MaxWidth(settingsPageW), style.Height(style.Fill)).Children(func() {
					for _, cat := range a.mobileSettingsCats() {
						if cat.p == pg {
							m3TopBar(mc, mobile.TopBarOptions{Title: cat.label})
							break
						}
					}
					a.mobileSettingsContent(mc, pg)
				})
			})
		})
		return
	}

	ui.DynamicOn(func() mobileSettingsKey {
		ms.rev.Get()
		return mobileSettingsKey{open: detail, pg: ms.settingsPage}
	}, func(k mobileSettingsKey) {
		a.mobileSettingsCompactBody(mc, k.open, k.pg)
	})
}

type mobileSettingsCat struct {
	p     mobileSettingsPage
	label string
	sub   string
	icon  *ui.SVG
}

func (a *App) mobileSettingsCats() []mobileSettingsCat {
	a.mu.Lock()
	var st localapi.Status
	if a.status != nil {
		st = *a.status
	}
	p := a.prefs
	keysCount := len(a.keys.mine)
	profCount := len(p.DisplayProfiles)
	a.mu.Unlock()

	netWord, _ := a.networkState()
	netSub := netWord
	if assistantOnline(st.Assistant) {
		netSub = L.AssistantStatusConnected(assistantConnectedCount(st.Assistant))
	} else if n := len(st.Network.Networks); n > 0 {
		netSub = netWord + " · " + L.MobileSettingsSummaryNetworks(n)
	}
	profSub := L.ProfilesEmpty()
	if profCount > 0 {
		profSub = L.ProfilesSavedCount(strconv.Itoa(profCount))
	}
	inSub := L.MobilePointerTrackpad()
	if p.PointerMode == "touch" {
		inSub = L.MobilePointerTouch()
	}
	if p.AutoKeyboard == nil || *p.AutoKeyboard {
		inSub += " · " + L.MobileAutoKeyboard()
	}
	appSub := map[string]string{"system": L.MobileThemeSystem(), "light": L.MobileThemeLight(), "dark": L.MobileThemeDark()}[p.Theme]
	if appSub == "" {
		appSub = L.MobileThemeSystem()
	}
	navSub := map[string]string{
		"bottom":       L.MobileSettingsNavPlacementBottom(),
		"side_on_wide": L.MobileSettingsNavPlacementSideOnWide(),
		"side":         L.MobileSettingsNavPlacementSide(),
	}[p.NavPlacement]
	if navSub == "" {
		navSub = L.MobileSettingsNavPlacementSideOnWide()
	}
	appSub += " · " + navSub

	return []mobileSettingsCat{
		{mobSetAppearance, L.MobileSectionAppearance(), appSub, prefSystem},
		{mobSetInput, L.MobileSectionInput(), inSub, rowMouse},
		{mobSetProfiles, L.SettingsDisplayProfiles(), profSub, barDisplay},
		{mobSetKeys, L.MobileSignInKeys(), L.MobileSettingsSummaryKeys(keysCount), navSecurity},
		{mobSetNetworks, L.MobileNetworks(), netSub, navNetwork},
		{mobSetDevice, L.MobileSectionThisDevice(), formatDeviceID(st.DeviceID), rowID},
		{mobSetDiagnostics, L.MobileDiagnostics(), L.MobileDiagnosticsHint(), rowLog},
		{mobSetAbout, L.MobileSectionAbout(), version.Version, navAbout},
	}
}

func (a *App) mobileSettingsCompactBody(mc mobileColors, open bool, pg mobileSettingsPage) {
	ms := a.mobile
	if !open {
		m3TopBar(mc, mobile.TopBarOptions{Title: L.MobileNavSettings()})

		ms.scroll.Track(ui.ScrollView().Key("mob-set-menu"), "mob-set-menu").Style(style.Grow(1), style.Width(style.Fill), style.Padding(a.mobileScrollPadding(10, 16)), style.Gap(8)).Children(func() {
			ui.Dynamic(func() {
				ms.rev.Get()
				a.statusRev.Get()
				a.prefsRev.Get()
				a.uiRev.Get()
				for _, cat := range a.mobileSettingsCats() {
					cat := cat
					row := ui.Row().Key("mob-smenu-"+strconv.Itoa(int(cat.p))).Role(ui.RoleButton).Label(cat.label).Focusable().Style(style.Width(style.Fill), style.MinHeight(64), style.Padding(12, 16), style.Radius(mobileCardRadius), style.Background(mc.SurfaceLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip))
					mobile.Ink(row)
					row.Children(func() {
						badge := ui.Box().Style(style.Width(40), style.Height(40), style.Radius(20), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
						badge.Children(func() {
							ui.Icon(cat.icon).Style(style.FontSize(19), style.TextColor(mc.OnPrimaryContainer))
						})
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(cat.label).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
							ui.Text(cat.sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						ui.Icon(aiChevronRight).Style(style.FontSize(16), style.TextColor(mc.OnSurfaceVariant))
					})
					row.OnClick(func() {
						ms.settingsPage = cat.p
						ms.settingsOpen = true
						ms.bump()
					})
				}
			})
		})
		return
	}

	curTitle := L.MobileNavSettings()
	for _, cat := range a.mobileSettingsCats() {
		if cat.p == pg {
			curTitle = cat.label
			break
		}
	}
	m3TopBar(mc, mobile.TopBarOptions{
		Title: curTitle,
		Leading: func() {
			m3IconButton("mob-set-back", mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
				ms.settingsOpen = false
				ms.bump()
			})
		},
	})
	ui.Column().Key("mob-set-body").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
		a.mobileSettingsContent(mc, pg)
	})
}

func (a *App) mobileSettingsContent(mc mobileColors, pg mobileSettingsPage) {
	if pg == mobSetProfiles {
		a.mobileProfilesSettingsPage(mc)
		return
	}
	ms := a.mobile

	scrollPad := a.mobileScrollPadding(12, 16)
	a.mu.Lock()
	var stInit localapi.Status
	if a.status != nil {
		stInit = *a.status
	}
	pInit := a.prefs
	a.mu.Unlock()

	if pg != mobSetNetworks {
		a.mu.Lock()
		a.net.refreshAsked = false
		a.mu.Unlock()
	}

	switch pg {
	case mobSetNetworks:
		a.mu.Lock()
		loaded, busy := a.net.loaded, a.busy["network"]
		needRefresh := !a.net.refreshAsked && !a.busy["assistant-refresh"] && !a.syncLater
		if needRefresh {
			a.net.refreshAsked = true
		}
		a.mu.Unlock()
		if !loaded && !busy {
			a.loadNetworks()
		}
		if needRefresh {
			a.refreshAssistantDiscovery()
		}
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-net"), "mob-pg-net").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(12)).Children(func() {
			a.mobileAssistantCard(mc)
			a.mobileNetworksSection(mc)
			a.mobileLANDevicesCard(mc)
			a.advancedSection()
		})
	case mobSetKeys:
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-keys"), "mob-pg-keys").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(12)).Children(func() {
			a.keysSettings()
		})
	case mobSetDevice:
		if !ms.devNameDirty {
			ms.devNameEdit = stInit.Name
		}
		devNameSig := ui.NewSignal(ms.devNameEdit)
		saveName := func() {
			nm := strings.TrimSpace(devNameSig.Peek())
			ms.devNameEdit = nm
			ms.devNameDirty = false
			go func() {
				_, _ = a.requestWith(localapi.Request{Type: localapi.RequestNameSet, Name: &nm})
			}()
		}
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-dev"), "mob-pg-dev").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-id-box").Children(func() {
				ui.Text(L.MobileDeviceId()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Dynamic(func() {
					a.statusRev.Get()
					a.mu.Lock()
					devID := ""
					if a.status != nil {
						devID = a.status.DeviceID
					}
					a.mu.Unlock()
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
						formatted := formatDeviceID(devID)
						sz := float32(24)
						if len(formatted) > 12 {
							sz = 18
						}
						ui.Text(formatted).Style(style.FontSize(sz), style.FontWeight(700), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"), style.Grow(1))
						m3TonalButton(mc, "mob-set-copyid", L.MobileCopy(), false).Style(style.Height(42)).OnClick(func() {
							a.copyText(devID)
							a.update(func() { a.setToast(L.MobileCopied(), false) })
						})
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				ui.Text(L.MobileDeviceName()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(devNameSig).
						Placeholder(strings.TrimSpace(ms.info.Manufacturer+" "+ms.info.Model)).
						OnSubmit(saveName).OnChange(func() {
						ms.devNameEdit = devNameSig.Peek()
						ms.devNameDirty = true
					}).
						Key("mob-devname-in").Style(style.Grow(1), style.MinWidth(0))
					m3TonalButton(mc, "mob-devname-save", L.MobileSave(), false).Style(style.Height(42)).OnClick(saveName)
				})
				ui.Dynamic(func() {
					a.statusRev.Get()
					a.prefsRev.Get()
					a.mu.Lock()
					st := localapi.Status{}
					if a.status != nil {
						st = *a.status
					}
					p := a.prefs
					a.mu.Unlock()
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(50), style.Align(style.Center)).Children(func() {
						ui.Text(L.SettingsNamePublish()).Style(style.TextColor(mc.OnSurface), style.Grow(1))
						m3Switch("mob-pub-name", st.PublishName, L.SettingsNamePublish(), func(on bool) {
							go func() {
								_, _ = a.requestWith(localapi.Request{Type: localapi.RequestNameSet, PublishName: &on})
							}()
						})
					})
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(50), style.Align(style.Center)).Children(func() {
						ui.Text(L.NoLogsTitle()).Style(style.TextColor(mc.OnSurface), style.Grow(1))
						m3Switch("mob-nologs", p.NoLogs, L.NoLogsTitle(), func(on bool) {
							if on {
								a.bumpPrefs()
								go func() {
									if a.confirm(L.NoLogsConfirm(), L.NoLogsTurnOn()) {
										a.later(func() {
											a.mu.Lock()
											cur := a.prefs
											a.mu.Unlock()
											a.setNoLogs(cur, true)
										})
									}
								}()
								return
							}
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							a.setNoLogs(cur, on)
						})
					})
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.RequirePQTitle()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.RequirePQAbout()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-require-pq", st.RequirePQ, L.RequirePQTitle(), func(on bool) {
							a.accessCommand(localapi.Request{Type: localapi.RequestAccessSettings, RequirePQ: &on}, nil)
						})
					})
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileKeepBackground()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileKeepBackgroundHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-keep-bg", p.KeepBackgroundSessions, L.MobileKeepBackground(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.KeepBackgroundSessions = on
							a.setPrefs(cur)
							a.bumpPrefs()
							if a.mobile != nil {
								a.mobile.bump()
							}
							a.mobileSyncSessions()
						})
					})
				})
			})
			a.mobileIdentityBackupCard(mc, stInit.DeviceID)
		})

	case mobSetInput:
		spd := float64(pInit.PointerSpeed)
		if spd <= 0 {
			spd = 1.6
		}
		spdSig := ui.NewSignal(spd)
		csz64 := float64(pInit.CursorSize)
		if csz64 <= 0 {
			csz64 = 16
		}
		cszSig := ui.NewSignal(csz64)

		ms.scroll.Track(ui.ScrollView().Key("mob-pg-input"), "mob-pg-input").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-in-card").Style(style.Gap(14)).Children(func() {
				ui.Text(L.ViewerPointer()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
				ui.Dynamic(func() {
					a.prefsRev.Get()
					a.mu.Lock()
					pm := a.prefs.PointerMode
					a.mu.Unlock()
					pmIdx := 0
					if pm == "touch" {
						pmIdx = 1
					}
					m3Segmented(mc, "mob-pmode", pmIdx, func(idx int) {
						a.mu.Lock()
						cur := a.prefs
						a.mu.Unlock()
						if idx == 1 {
							cur.PointerMode = "touch"
						} else {
							cur.PointerMode = "trackpad"
						}
						a.setPrefs(cur)
					}, L.MobilePointerTrackpad(), L.MobilePointerTouch())
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobilePointerSpeed()).Style(style.TextColor(mc.OnSurface), style.Grow(1))
					ui.Text(func() string { return fmt.Sprintf("%.1f×", spdSig.Get()) }).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
				})
				ui.StepSlider(spdSig, 0.5, 3.0, 0.1).Key("mob-pspeed").Style(style.Width(style.Fill)).OnChange(func() {
					a.mu.Lock()
					cur := a.prefs
					a.mu.Unlock()
					cur.PointerSpeed = float32(spdSig.Peek())
					a.setPrefs(cur)
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobileCursorSize()).Style(style.TextColor(mc.OnSurface), style.Grow(1))
					ui.Text(func() string { return fmt.Sprintf("%d dp", int(cszSig.Get())) }).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
				})
				ui.StepSlider(cszSig, 10, 34, 1).Key("mob-csize").Style(style.Width(style.Fill)).OnChange(func() {
					a.mu.Lock()
					cur := a.prefs
					a.mu.Unlock()
					cur.CursorSize = float32(cszSig.Peek())
					a.setPrefs(cur)
				})
				ui.Row().Key("mob-csize-prev").Style(style.Width(style.Fill), style.Height(48), style.Radius(mobileTileRadius), style.Background(style.RGB(20, 24, 28)), style.Align(style.Center), style.Justify(style.SpaceAround), style.Padding(0, 16, 0, 16)).Children(func() {
					ui.Text("S").Style(style.FontSize(11), style.TextColor(style.RGB(160, 160, 160)))
					ui.Box().Style(
						style.Width(func() style.Length { return style.Px(float32(cszSig.Get())) }),
						style.Height(func() style.Length { return style.Px(float32(cszSig.Get())) }),
						style.Radius(func() float32 { return float32(cszSig.Get()) / 2 }),
						style.Background(style.RGBA(255, 255, 255, 0.9)),
						style.BorderWidth(2), style.BorderColor(mc.Primary),
					)
					ui.Text("M").Style(style.FontSize(11), style.TextColor(style.RGB(160, 160, 160)))
					ui.Text("L").Style(style.FontSize(11), style.TextColor(style.RGB(160, 160, 160)))
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))

				ui.Dynamic(func() {
					a.prefsRev.Get()
					a.mu.Lock()
					p := a.prefs
					a.mu.Unlock()
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileAutoKeyboard()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileAutoKeyboardHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-autokb", p.autoKeyboardOn(), L.MobileAutoKeyboard(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							v := on
							cur.AutoKeyboard = &v
							a.setPrefs(cur)
						})
					})

					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileSplitKeyboard()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileSplitKeyboardHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-splitkb", p.SplitKeyboard, L.MobileSplitKeyboard(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.SplitKeyboard = on
							a.setPrefs(cur)
						})
					})

					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobilePictureTop()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobilePictureTopHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-pictop", p.PictureTop, L.MobilePictureTop(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.PictureTop = on
							a.setPrefs(cur)
						})
					})

					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileLaptopMode()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileLaptopModeHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-laptop", p.LaptopMode, L.MobileLaptopMode(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.LaptopMode = on
							a.setPrefs(cur)
						})
					})

					safeArea := p.LaptopSafeArea == nil || *p.LaptopSafeArea
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(52), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileLaptopSafeArea()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileLaptopSafeAreaHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-laptopsafe", safeArea, L.MobileLaptopSafeArea(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							v := on
							cur.LaptopSafeArea = &v
							a.setPrefs(cur)
						})
					})
				})
			})
		})

	case mobSetAppearance:
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-app"), "mob-pg-app").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-app-card").Style(style.Gap(14)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					ui.Text(L.SettingsLanguage()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
					a.languageSelect("mob-lang-sel").Style(style.MinHeight(mobileTap))
				})
				ui.Dynamic(func() {
					a.prefsRev.Get()
					a.mu.Lock()
					p := a.prefs
					a.mu.Unlock()
					themes := []string{"system", "light", "dark"}
					tIdx := max(slices.Index(themes, p.Theme), 0)
					ui.Text(L.MobileTheme()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
					m3Segmented(mc, "mob-theme-seg", tIdx, func(idx int) {
						a.setAppearance(themes[idx])
					}, L.MobileThemeSystem(), L.MobileThemeLight(), L.MobileThemeDark())

					navs := []string{"bottom", "side_on_wide", "side"}
					curNav := p.NavPlacement
					if curNav == "" {
						curNav = "side_on_wide"
					}
					nIdx := slices.Index(navs, curNav)
					if nIdx < 0 {
						nIdx = 1
					}
					ui.Text(L.MobileSettingsNavPlacement()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
					ui.Text(L.MobileSettingsNavPlacementDesc()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					m3Segmented(mc, "mob-nav-place", nIdx, func(idx int) {
						a.mu.Lock()
						cur := a.prefs
						a.mu.Unlock()
						cur.NavPlacement = navs[idx]
						a.setPrefs(cur)
						a.bumpPrefs()
						if a.mobile != nil {
							a.mobile.bump()
						}
					}, L.MobileSettingsNavPlacementBottom(), L.MobileSettingsNavPlacementSideOnWide(), L.MobileSettingsNavPlacementSide())

					if curNav != "bottom" {
						rIdx := 0
						if p.RailOnRight {
							rIdx = 1
						}
						ui.Text(L.MobileSettingsRailSide()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
						m3Segmented(mc, "mob-rail-side", rIdx, func(idx int) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.RailOnRight = idx == 1
							a.setPrefs(cur)
							a.bumpPrefs()
							if a.mobile != nil {
								a.mobile.bump()
							}
						}, L.MobileSettingsRailSideLeft(), L.MobileSettingsRailSideRight())
					}

					ui.Row().Style(style.Width(style.Fill), style.MinHeight(50), style.Align(style.Center)).Children(func() {
						ui.Text(L.MobileOthersInNetworks()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface), style.Grow(1))
						m3Switch("mob-others-sw", p.OthersInNetworks, L.MobileOthersInNetworks(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.OthersInNetworks = on
							a.setPrefs(cur)
							a.bumpPrefs()
							if a.mobile != nil {
								a.mobile.bump()
							}
						})
					})
				})
			})
		})

	case mobSetDiagnostics:
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-diag"), "mob-pg-diag").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-diag-card").Style(style.Gap(10)).Children(func() {
				ui.Dynamic(func() {
					a.prefsRev.Get()
					a.mu.Lock()
					vidOvl := a.prefs.VideoOverlay
					a.mu.Unlock()
					ui.Row().Style(style.Width(style.Fill), style.MinHeight(50), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(L.MobileShowVideoDetails()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
							ui.Text(L.MobileShowVideoDetailsHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						})
						m3Switch("mob-vid-ovl", vidOvl, L.MobileShowVideoDetails(), func(on bool) {
							a.mu.Lock()
							cur := a.prefs
							a.mu.Unlock()
							cur.VideoOverlay = on
							a.setPrefs(cur)
						})
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				ui.Dynamic(func() {
					a.statusRev.Get()
					ms.rev.Get()
					a.mu.Lock()
					st := localapi.Status{}
					if a.status != nil {
						st = *a.status
					}
					a.mu.Unlock()
					buildStr := version.Version
					if b := version.Build(); len(b) >= 7 {
						buildStr += " (" + b[:7] + ")"
					}
					storage := secretsNote(st.Persistence)
					if storage == st.Persistence {
						storage = L.ViewerImplUnknown()
					}
					ui.Text(L.MobileDiagnosticsApp(buildStr, fmt.Sprint(st.ABI), storage)).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					if ms.info.Model != "" {
						ui.Textf("Android %s (API %d) · %s %s · %s", ms.info.AndroidVersion, ms.info.SDK, ms.info.Manufacturer, ms.info.Model, ms.info.ABIs).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					}
					if ms.posture.Angle >= 0 || ms.posture.Orientation != "" {
						orientation := L.ViewerImplUnknown()
						switch ms.posture.Orientation {
						case "vertical":
							orientation = L.MobileDiagnosticsVertical()
						case "horizontal":
							orientation = L.MobileDiagnosticsHorizontal()
						}
						posture := L.MobileDiagnosticsFlat()
						if ms.posture.HalfOpened {
							posture = L.MobileDiagnosticsHalf()
						}
						angle := "—"
						if ms.posture.Angle >= 0 {
							angle = fmt.Sprintf("%.0f", ms.posture.Angle)
						}
						ui.Text(L.MobileDiagnosticsFold(angle, orientation, posture, fmt.Sprint(ms.posture.HingeTop), fmt.Sprint(ms.posture.HingeBottom))).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					}
					for _, d := range ms.decoders {
						hw := L.MobileDiagnosticsSoftware()
						if d.Hardware {
							hw = L.MobileDiagnosticsHardware()
						}
						ui.Text(L.MobileDiagnosticsDecoder(strings.ToUpper(d.Codec), d.Name, hw, fmt.Sprint(d.MaxWidth), fmt.Sprint(d.MaxHeight))).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					}
					if st.Assistant != nil && len(st.Assistant.DirectEndpoints) > 0 {
						disp := make([]string, 0, len(st.Assistant.DirectEndpoints))
						for _, ep := range st.Assistant.DirectEndpoints {
							if f := formatDirectEndpointDisplay(ep); f != "" {
								disp = append(disp, f)
							}
						}
						if len(disp) > 0 {
							ui.Text(L.ByAddressDetected()+": "+strings.Join(disp, ", ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						}
					}
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				ui.Text(L.MobileLogsPrivacy()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					m3FilledButton(mc, "mob-share-logs", L.MobileShareLogs(), false).Style(style.Grow(1)).OnClick(func() {
						go a.mobileShareLogs()
					})
					m3TonalButton(mc, "mob-copy-report", L.MobileCopyReport(), false).Style(style.Grow(1)).OnClick(func() {
						a.mu.Lock()
						st := localapi.Status{}
						if a.status != nil {
							st = *a.status
						}
						a.mu.Unlock()
						logs := engine.ReadLogs(a.stateDir)
						if logs == "" {
							logs = fmt.Sprintf("Kyokai %s (Core ABI %d, device %s)", version.Version, st.ABI, st.DeviceID)
						}
						a.copyText(logs)
						a.update(func() { a.setToast(L.MobileCopied(), false) })
					})
				})
			})
		})

	case mobSetAbout:
		ms.scroll.Track(ui.ScrollView().Key("mob-pg-about"), "mob-pg-about").Style(style.Grow(1), style.Width(style.Fill), style.Padding(scrollPad), style.Gap(14)).Children(func() {
			a.aboutView()
		})
	}
}

func (a *App) mobileIdentityBackupCard(mc mobileColors, deviceID string) {
	a.mu.Lock()
	passInit := a.passphrase
	a.mu.Unlock()
	passSig := ui.NewSignal(passInit)
	m3Card(mc, "mob-id-backup-card").Children(func() {
		ui.Text(L.BackupTitle()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
		ui.Text(L.BackupAbout()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
		ui.TextInput(passSig).Password(true).Placeholder(L.BackupPassphrase()).
			OnChange(func() {
				a.mu.Lock()
				a.passphrase = passSig.Peek()
				a.mu.Unlock()
			}).Key("mob-backup-pass").
			Label(L.BackupPassphrase()).Style(style.Width(style.Fill))

		ui.Dynamic(func() {
			pass := passSig.Get()
			a.uiRev.Get()
			a.mu.Lock()
			busy := a.busy["identity"]
			a.mu.Unlock()
			ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				m3TonalButton(mc, "mob-backup-save", L.ActionBackUp(), busy || pass == "").Style(style.Grow(1)).OnClick(func() {
					go a.backUp(pass, deviceID)
				})
				m3OutlinedButton(mc, "mob-backup-restore", L.ActionRestore(), mc.Primary, busy || pass == "").Style(style.Grow(1)).OnClick(func() {
					go a.restore(pass)
				})
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(L.ResetTitle()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
				ui.Text(L.ResetAbout()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
			})
			ui.Dynamic(func() {
				a.uiRev.Get()
				a.mu.Lock()
				busy := a.busy["identity"]
				a.mu.Unlock()
				m3OutlinedButton(mc, "mob-reset-go", L.ActionReset(), mc.Error, busy).Style(style.Height(42)).OnClick(func() {
					go a.resetIdentity()
				})
			})
		})
	})
}

func (a *App) mobileShareLogs() {
	logs := engine.ReadLogs(a.stateDir)
	if logs == "" {
		logs = "Kyokai " + version.Version + " — no log entries.\n"
	}
	tmp := filepath.Join(os.TempDir(), "kyokai-logs.txt")
	if err := stageShareLogs(tmp, []byte(logs)); err != nil {
		a.update(func() { a.setToast(err.Error(), true) })
		return
	}
	_ = mygo.Share(mygo.ShareOptions{Files: []string{tmp}})
}

// stageShareLogs keeps the last complete export available to Android's FileProvider.
func stageShareLogs(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "kyokai-logs-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if closeErr := f.Close(); err != nil {
		return err
	} else if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// mobileAssistantCard renders the Material 3 Expressive "Connect via EasyTier
// MyGo App Network Assistant" card on Android Settings › Networks alongside
// Kyokai's own EasyTier networks, including live shared-network status,
// discovered Kyokai devices (with Copy and Connect), and Android non-VPN mode.
func (a *App) mobileAssistantCard(mc mobileColors) {
	a.ensureSigs()
	m3TonalCard(mc, "mob-assistant-card").Children(func() {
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
			refreshing := a.busy["assistant-refresh"]
			a.mu.Unlock()

			connected := enabled && as != nil && as.Connected
			sharedCount := assistantConnectedCount(as)

			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
				badge := ui.Box().Style(style.Width(40), style.Height(40), style.Radius(20), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
				badge.Children(func() {
					ui.Icon(rowPlug).Style(style.FontSize(20), style.TextColor(mc.OnPrimaryContainer))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(L.AssistantTitle()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
				})
				m3Switch("mob-assistant-sw", enabled, L.AssistantTitle(), func(on bool) {
					a.setUseAppAssistant(on)
				})
			})

			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				switch {
				case !enabled:
					m3StatusChip(mc, "mob-as-st", L.AssistantStatusOff(), mc.OnSurfaceVariant, false)
				case connected:
					m3StatusChip(mc, "mob-as-st", L.AssistantStatusConnected(sharedCount), mc.Success, false)
				default:
					m3StatusChip(mc, "mob-as-st", L.AssistantStatusNotDetected(), mc.OnSurfaceVariant, false)
				}
				if connected && assistantNoVPN(as) {
					m3StatusChip(mc, "mob-as-novpn", L.AssistantAndroidNoVPN(), mc.Primary, false)
				}
				ui.Box().Style(style.Grow(1))
				m3OutlinedButton(mc, "mob-as-refresh", L.FilesRefresh(), mc.Primary, refreshing).Style(style.Height(32), style.Padding(0, 10)).OnClick(func() {
					a.refreshAssistantDiscovery()
				})
			})

			desc := L.AssistantAbout()
			switch {
			case connected && assistantNoVPN(as):
				desc = L.AssistantAndroidNoVPNHint()
			case enabled && !connected:
				desc = L.AssistantNotDetectedHint()
			}
			ui.Text(desc).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))

			if !connected {
				return
			}
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
			ui.Text(L.AssistantSharedNetworks()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
			if len(as.SharedNetworks) == 0 {
				ui.Text(L.AssistantNoSharedNetworks()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				return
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
				stWord, stCol := L.AssistantNetworkOffline(), mc.OnSurfaceVariant
				if sn.Connected {
					stWord, stCol = L.NetworkOnline(), mc.Success
				}
				ui.Column().Key("mob-as-net-"+sn.ID).Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Gap(8), style.Radius(mobileTileRadius),
					style.Background(mc.SurfaceLowest), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)),
				).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Icon(rowGlobe).Style(style.FontSize(18), style.TextColor(mc.PrimaryText), style.NoShrink(true))
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
							if len(parts) > 0 {
								ui.Text(strings.Join(parts, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
							}
						})
						m3StatusChip(mc, "mob-as-net-st-"+sn.ID, stWord, stCol, false)
					})
					if sn.Connected && len(sn.Devices) > 0 {
						for _, d := range sn.Devices {
							d := d
							a.mobileDiscoveredDeviceRow(mc, "mob-as-dev-"+sn.ID+"-"+d.DeviceID, resolvedPeerAbout(known, d), d)
						}
					}
				})
			}
		})
	})
}

// mobileDiscoveredDeviceRow renders one discovered Kyokai device row inside
// Android Settings › Networks (shared EasyTier/Tailscale networks and LAN mDNS)
// with Avatar, Name · formatted NodeID, Direct/RTT subtitle, Copy, and Connect.
func (a *App) mobileDiscoveredDeviceRow(mc mobileColors, key string, devAbout localapi.About, d localapi.NetworkDevice) {
	ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
		style.Background(mc.SurfaceLow), style.Align(style.Center), style.Gap(8), style.Wrap(true),
	).Children(func() {
		deviceAvatar(devAbout)
		ui.Column().Style(style.Grow(1), style.MinWidth(140), style.Gap(2)).Children(func() {
			ui.Text(deviceTitle(devAbout, d.DeviceID)).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"))
			ui.Text(assistantDevicePathNote(d)).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
		})
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.MarginLeft(style.AutoMargin)).Children(func() {
			m3TonalButton(mc, key+"-connect", L.ActionConnect(), d.DeviceID == "").Style(style.Height(mobileTap), style.Padding(0, 12)).OnClick(func() {
				a.connectDevice(d.DeviceID, "", devAbout)
			})
			m3OutlinedButton(mc, key+"-copy", L.ActionCopy(), mc.OnSurfaceVariant, d.DeviceID == "").Style(style.Height(mobileTap), style.Padding(0, 10)).OnClick(func() {
				a.copyText(d.DeviceID)
				a.update(func() { a.setToast(L.Copied(), false) })
			})
		})
	})
}

// mobileLANDevicesCard renders Channel 3 (_mygo._tcp.local. LAN mDNS) discovered
// Kyokai hosts on Android Settings › Networks with Refresh, Copy, and Connect.
func (a *App) mobileLANDevicesCard(mc mobileColors) {
	a.ensureSigs()
	m3Card(mc, "mob-lan-card").Children(func() {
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

			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(L.NetworkLANDevices()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
					ui.Text(L.NetworkLANDevicesAbout()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				})
				m3OutlinedButton(mc, "mob-lan-refresh", L.FilesRefresh(), mc.Primary, refreshing).Style(style.Height(34), style.Padding(0, 12)).OnClick(func() {
					a.refreshAssistantDiscovery()
				})
			})
			if len(lanDevices) == 0 {
				ui.Text(L.NetworkLANDevicesNone()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				return
			}
			for _, d := range lanDevices {
				d := d
				a.mobileDiscoveredDeviceRow(mc, "mob-lan-dev-"+d.DeviceID, resolvedPeerAbout(known, d), d)
			}
		})
	})
}

// mobileNetworksSection renders Kyokai's own EasyTier networks in native
// Material 3 Expressive cards on Android so badges ("Managed by EasyTier MyGo")
// and switches never clip on compact phone widths.
func (a *App) mobileNetworksSection(mc mobileColors) {
	a.ensureSigs()
	m3Card(mc, "mob-own-nets-card").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(L.NetworkOwnTitle()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
			ui.Show(func() bool {
				a.uiRev.Get()
				a.mu.Lock()
				n := len(a.net.profiles)
				a.mu.Unlock()
				return n < maxNetworks
			}, func() {
				busy := a.isBusy("network") || !a.net.loaded || a.net.form != nil
				m3OutlinedButton(mc, "mob-net-add", L.NetworkAdd(), mc.Primary, busy).Style(style.Height(36), style.Padding(0, 12)).OnClick(func() {
					a.mu.Lock()
					a.net.form = &netForm{}
					a.mu.Unlock()
					a.bumpUI()
				})
			})
		})
		ui.Dynamic(func() {
			a.uiRev.Get()
			a.statusRev.Get()
			a.mu.Lock()
			st, busy := a.net, a.busy["network"]
			profiles := slices.Clone(st.profiles)
			var formCopy *netForm
			if st.form != nil {
				fc := *st.form
				formCopy = &fc
			}
			states := map[string]localapi.NetworkState{}
			if a.status != nil {
				for _, n := range a.status.Network.Networks {
					states[n.ID] = n
				}
			}
			a.mu.Unlock()

			if !st.loaded {
				if !st.loadErr && !busy {
					a.loadNetworks()
				}
				busyMark(L.NetworkOwnTitle(), busySizeLarge)
				return
			}
			if formCopy != nil && formCopy.id == "" {
				a.networkForm(*formCopy)
			}
			if len(profiles) == 0 && formCopy == nil {
				ui.Text(L.NetworkNone()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				return
			}
			for _, p := range profiles {
				p := p
				s := states[p.ID]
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
				chipText, chipCol := L.NetworkNotJoined(), mc.OnSurfaceVariant
				switch {
				case delegated:
					chipText, chipCol = L.NetworkDelegatedBadge(), mc.Success
					parts = append(parts, L.NetworkDelegatedAbout())
				case legacyBroadcast:
					chipText, chipCol = L.NetworkLegacyBroadcastBadge(), mc.Warning
					if s.Address != "" {
						parts = append(parts, s.Address)
					}
				case state == "online":
					chipText, chipCol = L.NetworkOnline(), mc.Success
					parts = append(parts, L.NetworkDeviceCount(len(s.Devices)))
					if s.Address != "" {
						parts = append(parts, s.Address)
					}
				case state == "connecting":
					chipText, chipCol = L.NetworkConnecting(), mc.Warning
				case state == "error":
					chipText, chipCol = L.NetworkError(), mc.Error
					if s.Error != "" {
						parts = append(parts, s.Error)
					}
				}

				ui.Column().Key("mob-own-net-"+p.ID).Style(
					style.Width(style.Fill), style.Padding(12), style.Gap(8),
					style.Radius(mobileTileRadius), style.Background(mc.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)),
				).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
						ui.Icon(navNetwork).Style(style.FontSize(18), style.TextColor(mc.PrimaryText), style.NoShrink(true))
						ui.Text(networkLabel(p)).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
						m3Switch("mob-net-join-"+p.ID, p.Joined, L.NetworkJoin(), func(on bool) {
							a.setJoined(p.ID, on)
						})
						iconButtonBase("mob-net-more-"+p.ID, rowMore, L.ActionMore()).Disabled(busy).Menu(func(m *ui.Menu) {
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
					ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true)).Children(func() {
						m3StatusChip(mc, "mob-own-net-st-"+p.ID, chipText, chipCol, false)
					})
					if len(parts) > 0 {
						ui.Text(strings.Join(parts, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					}
					if formCopy != nil && formCopy.id == p.ID {
						a.networkForm(*formCopy)
					}
				})
			}
		})
	})
}
