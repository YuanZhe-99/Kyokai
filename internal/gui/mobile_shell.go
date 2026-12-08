package gui

import (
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
	lastPal := ms.palette
	applyMobileThemes(c, lastPal)
	ui.Watch(func() uint64 {
		return ms.rev.Get()
	}, func(_, _ uint64) {
		if ms.palette != lastPal {
			lastPal = ms.palette
			applyMobileThemes(c, lastPal)
		}
	})

	// Handle Android system Back / Escape in priority order:
	// open sheets/keyboard -> full-screen session -> detail/sub-page -> root.
	ui.Show(func() bool {
		ms.rev.Get()
		a.uiRev.Get()
		wide := c.Size().Get().Width >= mobileWideMinW
		canPop := ms.clipSheetOpen || ms.aiSheetOpen || ms.aiHistOpen || ms.typeTextOpen || ms.menuSheetOpen ||
			ms.activeSession != "" || (ms.navTab == 0 && ms.selectedDev != "") ||
			(ms.navTab == 2 && !wide && ms.settingsOpen)
		if vUI := ms.views[ms.activeSession]; vUI != nil {
			vUI.ensureSigs()
			vUI.rev.Get()
			if vUI.kbOpen {
				canPop = true
			}
		}
		return canPop
	}, func() {
		ui.Shortcut(0, ui.KeyBack, a.mobileBack)
		ui.Shortcut(0, ui.KeyEscape, a.mobileBack)
	})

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
		return a.mobilePaletteForCtx(c).Surface
	}))

	ui.Column().Key("mob-root").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.DynamicOn(func() string {
			ms.rev.Get()
			a.uiRev.Get()
			a.mu.Lock()
			active := ms.activeSession
			a.mu.Unlock()
			return active
		}, func(active string) {
			if active != "" {
				a.mobileActiveSessionView(active)
				return
			}
			a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
			a.mobileShellLayout()
		})
		a.toastView()
		a.mobileSheets()
	})
}

func (a *App) mobileShellLayout() {
	c := ui.Current()
	ms := a.mobile
	ui.Dynamic(func() {
		ms.rev.Get()
		a.uiRev.Get()
		a.prefsRev.Get()
		winW := c.Size().Get().Width
		insets := c.SafeArea().Get()
		wide := winW >= mobileWideMinW
		imeOpen := insets.Bottom > mobileKeyboardThreshold
		mc := a.mobilePaletteFor()

		a.mu.Lock()
		navPlacement := a.prefs.NavPlacement
		railRight := a.prefs.RailOnRight
		a.mu.Unlock()
		if navPlacement == "" {
			navPlacement = "side_on_wide"
		}
		useSide := navPlacement == "side" || (navPlacement == "side_on_wide" && wide)

		openCount := a.mobileOpenSessionCount()
		badge := ""
		if openCount > 0 {
			badge = strconv.Itoa(openCount)
		}

		if useSide {
			ui.Row().Key("mob-rail-layout").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				if !railRight {
					a.mobileRailView(mc, badge, insets, false)
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
				}
				ui.Column().Key("mob-body").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
					a.mobileTabBody(mc, wide)
				})
				if railRight {
					ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
					a.mobileRailView(mc, badge, insets, true)
				}
			})
		} else {
			ui.Column().Key("mob-compact-layout").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Column().Key("mob-body").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
					a.mobileTabBody(mc, wide)
				})
				if !imeOpen {
					if wide && navPlacement == "bottom" {
						a.mobileFloatingBottomBar(mc, badge, insets.Bottom)
					} else {
						a.mobileBottomBar(mc, badge, insets.Bottom)
					}
				}
			})
		}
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
	if ms.aiHistOpen {
		ms.aiHistOpen = false
		ms.bump()
		return
	}
	if ms.aiSheetOpen {
		ms.aiSheetOpen = false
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
		ms.activeSession = ""
		ms.bump()
		a.mobileSyncSessions()
		a.homeVisibilityChanged()
		return
	}
	if ms.navTab == 0 && ms.selectedDev != "" {
		ms.selectedDev = ""
		ms.bump()
		a.homeVisibilityChanged()
		return
	}
	if ms.navTab == 2 && ms.settingsOpen {
		ms.settingsOpen = false
		ms.bump()
	}
}

type mobileNavItem struct {
	label string
	icon  *ui.SVG
	badge string
}

func mobileNavItems(sessionsBadge string) []mobileNavItem {
	return []mobileNavItem{
		{L.MobileNavDevices(), navHome, ""},
		{L.MobileNavSessions(), barDisplay, sessionsBadge},
		{L.MobileNavSettings(), shellGear, ""},
	}
}

func (a *App) selectMobileNavTab(idx int) {
	ms := a.mobile
	if idx == 2 && ms.navTab == 2 {
		ms.settingsOpen = false
	}
	ms.navTab = idx
	ms.bump()
	a.homeVisibilityChanged()
}

// mobileBottomBar renders the Material 3 bottom NavigationBar with animated
// capsule active indicators, Ink ripples, and edge-to-edge gesture clearance.
func (a *App) mobileBottomBar(mc mobileColors, sessionsBadge string, safeBottom float32) {
	ms := a.mobile
	items := mobileNavItems(sessionsBadge)
	ui.Column().Key("mob-bottom-wrap").Style(style.Width(style.Fill), style.NoShrink(true), style.Background(mc.SurfaceContainer), style.Margin(0, 0, -safeBottom, 0), style.Padding(0, 0, safeBottom, 0)).Children(func() {
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.30)))
		ui.Row().Key("mob-bottom-bar").Style(style.Width(style.Fill), style.Height(mobileBottomBarH), style.Padding(0, 10, 0, 10)).Role(ui.RoleTabList).Children(func() {
			for i, it := range items {
				idx := i
				on := ms.navTab == i
				fg := mc.OnSurfaceVariant
				weight := 500
				if on {
					fg = mc.OnSecondaryContainer
					weight = 600
				}
				tab := ui.Column().Key("mob-nav-"+strconv.Itoa(i)).Style(style.Grow(1), style.Basis(0), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(4), style.Radius(mobileNavPillRadius), style.Overflow(style.Clip)).
					Role(ui.RoleTab).Label(it.label).Checked(on)
				mobile.Ink(tab)
				tab.Children(func() {
					pillBg := style.Transparent
					if on {
						pillBg = mc.SecondaryContainer
					}
					pill := ui.Box().Key("mob-nav-pill-"+strconv.Itoa(i)).Style(style.Width(mobileNavPillW), style.Height(mobileNavPillH), style.Radius(mobileNavPillRadius), style.Align(style.Center), style.Justify(style.Center), style.Background(pillBg))
					ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, Colors: true})
					pill.Children(func() {
						ui.Icon(it.icon).Style(style.FontSize(22), style.TextColor(fg))
						if it.badge != "" {
							ui.Text(it.badge).Style(style.Position(style.Absolute), style.Top(-2), style.Right(8), style.FontSize(10), style.FontWeight(700), style.Padding(1, 5), style.Radius(8), style.Background(mc.Primary), style.TextColor(mc.OnPrimary))
						}
					})
					ui.Text(it.label).Style(style.FontSize(12), style.FontWeight(style.Weight(weight)), style.TextColor(fg), style.NoWrap(true))
				})
				tab.OnClick(func() {
					a.selectMobileNavTab(idx)
				})
			}
		})
	})
}

// mobileFloatingBottomBar renders a centered Material 3 floating capsule dock
// when "Bottom" navigation placement is selected on wide/unfolded screens.
func (a *App) mobileFloatingBottomBar(mc mobileColors, sessionsBadge string, safeBottom float32) {
	ms := a.mobile
	items := mobileNavItems(sessionsBadge)
	botPad := max(safeBottom, 12)
	ui.Box().Key("mob-float-wrap").Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(6, 16, botPad, 16), style.Margin(0, 0, -safeBottom, 0), style.Align(style.Center), style.Background(mc.Surface)).Children(func() {
		dock := ui.Row().Key("mob-float-dock").Style(style.Width(style.Fill), style.MaxWidth(420), style.Height(mobileFloatDockH), style.Padding(6, 8), style.Gap(6), style.Radius(mobileFloatDockH/2), style.Background(mc.SurfaceContainerHigh), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)), style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 16, Spread: 0, Color: style.RGBA(0, 0, 0, 0.20)})).
			Role(ui.RoleTabList)
		dock.Children(func() {
			for i, it := range items {
				idx := i
				on := ms.navTab == i
				fg := mc.OnSurfaceVariant
				weight := 500
				tabBg := style.Transparent
				if on {
					fg = mc.OnSecondaryContainer
					weight = 600
					tabBg = mc.SecondaryContainer
				}
				tab := ui.Row().Key("mob-fnav-"+strconv.Itoa(i)).Style(style.Grow(1), style.Basis(0), style.Height(style.Fill), style.Padding(0, 10, 0, 10), style.Gap(6), style.Radius((mobileFloatDockH-12)/2), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip), style.Background(tabBg)).Role(ui.RoleTab).Label(it.label).Checked(on)
				ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, Colors: true})
				mobile.Ink(tab)
				tab.Children(func() {
					ui.Icon(it.icon).Style(style.FontSize(20), style.TextColor(fg))
					ui.Text(it.label).Style(style.FontSize(13), style.FontWeight(style.Weight(weight)), style.TextColor(fg), style.NoWrap(true))
					if it.badge != "" {
						ui.Text(it.badge).Style(style.FontSize(10), style.FontWeight(700), style.Padding(1, 5), style.Radius(8), style.Background(mc.Primary), style.TextColor(mc.OnPrimary))
					}
				})
				tab.OnClick(func() {
					a.selectMobileNavTab(idx)
				})
			}
		})
	})
}

func (a *App) mobileRailView(mc mobileColors, sessionsBadge string, insets ui.Insets, onRight bool) {
	ms := a.mobile
	top, right, bottom, left := insets.Top, insets.Right, insets.Bottom, insets.Left
	railBot := bottom
	if railBot > mobileKeyboardThreshold {
		railBot = 0
	}
	items := mobileNavItems(sessionsBadge)
	attrs := []style.Attr{
		style.Height(style.Fill), style.Gap(10), style.NoShrink(true),
		style.Align(style.Center), style.Background(mc.SurfaceContainer),
	}
	if onRight {
		attrs = append(attrs, style.Width(mobileRailW+right), style.Margin(-top, -right, -railBot, 0), style.Padding(14+top, 8+right, 14+railBot, 8))
	} else {
		attrs = append(attrs, style.Width(mobileRailW+left), style.Margin(-top, 0, -railBot, -left), style.Padding(14+top, 8, 14+railBot, 8+left))
	}
	rail := ui.Column().Key("mob-rail").Style(attrs...).Role(ui.RoleTabList)
	rail.Children(func() {
		markBox := ui.Box().Style(style.Width(44), style.Height(44), style.Radius(14), style.Background(mc.PrimaryContainer), style.Align(style.Center), style.Justify(style.Center), style.Margin(2, 0, 10, 0))
		markBox.Children(func() {
			ui.Icon(appMark).Style(style.FontSize(24), style.TextColor(mc.OnPrimaryContainer))
		})
		for i, it := range items {
			idx := i
			on := ms.navTab == i
			fg := mc.OnSurfaceVariant
			weight := 500
			if on {
				fg = mc.OnSecondaryContainer
				weight = 600
			}
			tab := ui.Column().Key("mob-rail-"+strconv.Itoa(i)).Style(style.Width(style.Fill), style.Height(60), style.Radius(mobileNavPillRadius), style.Align(style.Center), style.Justify(style.Center), style.Gap(4), style.Overflow(style.Clip)).
				Role(ui.RoleTab).Label(it.label).Checked(on)
			mobile.Ink(tab)
			tab.Children(func() {
				pillBg := style.Transparent
				if on {
					pillBg = mc.SecondaryContainer
				}
				pill := ui.Box().Key("mob-rail-pill-"+strconv.Itoa(i)).Style(style.Width(56), style.Height(32), style.Radius(mobileNavPillRadius), style.Align(style.Center), style.Justify(style.Center), style.Background(pillBg))
				ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}, Colors: true})
				pill.Children(func() {
					ui.Icon(it.icon).Style(style.FontSize(20), style.TextColor(fg))
					if it.badge != "" {
						ui.Text(it.badge).Style(style.Position(style.Absolute), style.Top(-2), style.Right(4), style.FontSize(10), style.FontWeight(700), style.Padding(1, 5), style.Radius(8), style.Background(mc.Primary), style.TextColor(mc.OnPrimary))
					}
				})
				ui.Text(it.label).Style(style.FontSize(11), style.FontWeight(style.Weight(weight)), style.TextColor(fg), style.NoWrap(true))
			})
			tab.OnClick(func() {
				a.selectMobileNavTab(idx)
			})
		}
	})
}

func (a *App) mobileTabBody(mc mobileColors, wide bool) {
	ui.Column().Key("mob-safe-top").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		a.withEngineReady(func() {
			switch a.mobile.navTab {
			case 0:
				a.mobileDevicesTab(mc, wide)
			case 1:
				a.mobileSessionsTab(mc)
			case 2:
				a.mobileSettingsTab(mc, wide)
			}
		})
	})
}

// ---- Tab 0: Devices & Device Detail -----------------------------------------

func (a *App) mobileDevicesTab(mc mobileColors, wide bool) {
	ms := a.mobile
	if wide {
		ui.Row().Key("mob-dev-split").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("mob-dev-left").Style(style.Width(372), style.Height(style.Fill)).Children(func() {
				a.mobileDevicesList(mc, true)
			})
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
			ui.Column().Key("mob-dev-right").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
				if ms.selectedDev == "" {
					emptyState("mob-pick-dev", func() {
						ui.Icon(navHome).Style(style.FontSize(36), style.TextColor(mc.OnSurfaceVariant))
					}, L.MobileNoDeviceSelected(), "", nil)
				} else {
					a.mobileDeviceDetail(mc, ms.selectedDev, false)
				}
			})
		})
		return
	}
	if ms.selectedDev != "" {
		a.mobileDeviceDetail(mc, ms.selectedDev, true)
		return
	}
	a.mobileDevicesList(mc, false)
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
					ms.navTab = 2
					ms.settingsPage = mobSetNetworks
					ms.settingsOpen = true
					ms.bump()
					a.homeVisibilityChanged()
				})
			})
		},
	})

	ui.ScrollView().Key("mob-dev-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(8, 16, 20, 16), style.Gap(12)).Children(func() {
		// This device M3 tonal card and persistence banners (react to statusRev).
		ui.Dynamic(func() {
			a.statusRev.Get()
			a.mu.Lock()
			st := *a.status
			a.mu.Unlock()

			m3TonalCard(mc, "mob-self-card").Style(style.Padding(14, 16)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
					badge := ui.Box().Style(style.Width(44), style.Height(44), style.Radius(22), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
					badge.Children(func() {
						ui.Icon(appMark).Style(style.FontSize(22), style.TextColor(mc.OnPrimaryContainer))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(L.MobileThisDevice(groupDigits(st.DeviceID))).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"))
						if st.Name != "" {
							ui.Text(st.Name).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
						}
					})
					m3IconButton("mob-copy-self", rowCopy, L.MobileCopy(), mc.OnSecondaryContainer, mc.SecondaryContainer).OnClick(func() {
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
			netOnline := a.status != nil && a.status.Network.State == "online"
			identifying := a.connect.identifying
			a.mu.Unlock()
			ready := ((netOnline && devID != "") || addr != "") && !identifying
			if !ready {
				return
			}
			a.addMobileRecentTarget(raw)
			a.mobileConnectTarget(devID, addr)
		}
		ui.Column().Key("mob-connect-box").Style(style.Width(style.Fill), style.Padding(12, 14), style.Radius(mobileCardRadius), style.Background(mc.SurfaceContainerHigh), style.Gap(10)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.TextInput(targetSig).Placeholder(L.MobileConnectHint()).
					OnChange(func() {
						a.mu.Lock()
						a.connect.target = targetSig.Peek()
						a.mu.Unlock()
					}).
					OnSubmit(connectNow).
					Key("mob-conn-in").Label(L.MobileConnectHint()).
					Style(style.Grow(1), style.MinWidth(0), style.Radius(mobileBtnRadius), style.Background(mc.SurfaceContainerLowest), style.BorderWidth(0), style.BorderColor(style.Transparent), style.FontFeatures("tnum"))
				ui.Dynamic(func() {
					raw := targetSig.Get()
					a.statusRev.Get()
					a.uiRev.Get()
					devID, addr := parseTarget(raw)
					a.mu.Lock()
					netOnline := a.status != nil && a.status.Network.State == "online"
					identifying := a.connect.identifying
					a.mu.Unlock()
					ready := ((netOnline && devID != "") || addr != "") && !identifying
					m3FilledButton(mc, "mob-conn-btn", L.MobileConnect(), !ready).Style(style.Height(44)).OnClick(connectNow)
				})
			})
			a.mu.Lock()
			recentTargets := slices.Clone(a.prefs.MobileRecentTargets)
			a.mu.Unlock()
			if len(recentTargets) > 0 {
				ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.Gap(6)).Key("mob-recent-targets").Children(func() {
					for i, rt := range recentTargets {
						rt := rt
						ch := ui.ButtonBase().Key("mob-rt-"+strconv.Itoa(i)).Style(style.Height(32), style.Padding(0, 12), style.Radius(mobileChipRadius), style.Background(mc.SurfaceContainerLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.5)), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip)).Label(rt)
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
			}
		})

		// Filter control & live device list (reacts to statusRev and filterMode).
		ui.Dynamic(func() {
			a.statusRev.Get()
			ms.rev.Get()
			a.mu.Lock()
			st := *a.status
			p := a.prefs
			rows := deviceRows(a.status, a.prefs)
			onlineMap := map[string]localapi.NetworkDevice{}
			for _, d := range st.Network.Devices {
				onlineMap[d.DeviceID] = d
			}
			watched := map[string]localapi.Watched{}
			for _, w := range st.Watching {
				watched[w.DeviceID] = w
			}
			ringsMap := make(map[string]hostRings, len(rows))
			for _, r := range rows {
				if rg := a.watch.rings[r.id]; rg != nil {
					ringsMap[r.id] = *rg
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
					return !on && r.session == nil
				case 2:
					return on || r.session != nil
				default:
					return false
				}
			})

			if len(filtered) == 0 && len(rows) == 0 {
				hint := L.MobileNoDevicesHint()
				if len(st.Network.Networks) == 0 {
					hint = L.MobileNoDevicesNoNetwork()
				}
				emptyState("mob-no-devs", func() {
					ui.Icon(navHome).Style(style.FontSize(34), style.TextColor(mc.OnSurfaceVariant))
				}, L.MobileNoDevices(), hint, nil)
			}

			now := time.Now()
			for _, r := range filtered {
				r := r
				path, on := onlineMap[r.id]
				w, hasW := watched[r.id]
				rings := ringsMap[r.id]
				selected := masterPane && ms.selectedDev == r.id
				cardBg := mc.SurfaceContainerLow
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
								title = groupDigits(r.id)
							}
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
								ui.Text(title).Style(style.FontSize(16), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
								if on {
									m3StatusChip(mc, "st-"+r.id, L.CardOnline(), mc.Success, false)
								} else {
									m3StatusChip(mc, "st-"+r.id, L.MobileFilterOffline(), mc.OnSurfaceVariant, false)
								}
							})
							sub := groupDigits(r.id)
							if on && path.LatencyMS >= 0 {
								pName := L.MobilePathRelay()
								if path.Path == "direct" {
									pName = L.MobilePathDirect()
								}
								sub += fmt.Sprintf(" · %s %d ms", pName, path.LatencyMS)
							} else if osLabel := osName(r.about.OS); osLabel != "" {
								sub += " · " + osLabel
							}
							ui.Text(sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
						})
						if slices.Contains(r.features, "wake") {
							m3IconButton("mob-wake-"+r.id, shellSun, L.MobileActionWake(), mc.OnSurfaceVariant, mc.SurfaceContainerHigh).OnClick(func() {
								a.wakeHost(r.id)
							})
						}
						m3IconButton("mob-qdesk-"+r.id, kindDesktop, L.MobileOpenDesktop(), mc.OnPrimaryContainer, mc.PrimaryContainer).OnClick(func() {
							a.mobileOpenDesktop(r.id, "")
						})
					})
					if hasW {
						a.mobileCompactStatusStrip(mc, r.id, &w, &rings, now)
					}
				})
				card.OnClick(func() {
					ms.selectedDev = r.id
					ms.bump()
					a.homeVisibilityChanged()
				})
			}

			// Others in my networks.
			if p.OthersInNetworks {
				others := networkOthers(st.Network.Networks, rows, st.DeviceID)
				if len(others) > 0 {
					ui.Text(L.MobileOthersTitle()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant), style.Margin(8, 0, 0, 2))
					for _, o := range others {
						o := o
						row := ui.Row().Key("mob-other-"+o.id).Style(style.Width(style.Fill), style.MinHeight(64), style.Padding(12, 14), style.Radius(mobileCardRadius), style.Background(mc.SurfaceContainerLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant), style.BorderStyle(style.Dashed), style.Align(style.Center), style.Gap(12))
						row.Children(func() {
							ui.Box().Style(style.Width(38), style.Height(38), style.Radius(19), style.Background(mc.SurfaceContainerHigh), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Icon(kindDesktop).Style(style.FontSize(18), style.TextColor(mc.OnSurfaceVariant))
							})
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								name := o.path.Name
								if name == "" {
									name = groupDigits(o.id)
								}
								ui.Text(name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
								ui.Text(groupDigits(o.id)).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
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
					ui.Box().Style(style.Width(style.Fill), style.Height(4), style.Radius(2), style.Background(mc.SurfaceContainerHighest)).Children(func() {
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
	if a.mobile != nil {
		a.mobile.activeSession = device
		a.mobile.bump()
		a.mobileSyncSessions()
		a.homeVisibilityChanged()
	}
}

func (a *App) mobileOpenNanokvm(device, address string) {
	key := a.connectNanokvm(device, address)
	if a.mobile != nil {
		a.mobile.activeSession = key
		a.mobile.bump()
		a.mobileSyncSessions()
		a.homeVisibilityChanged()
	}
}

func (a *App) mobileOpenService(device, address, service string) {
	if service == serviceSSH {
		a.mobileStartSSH(device, address)
		return
	}
	key := a.openService(device, address, service)
	if a.mobile != nil {
		a.mobile.activeSession = key
		a.mobile.bump()
		a.mobileSyncSessions()
		a.homeVisibilityChanged()
	}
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

	ui.Dynamic(func() {
		a.statusRev.Get()
		a.mu.Lock()
		st := *a.status
		rows := deviceRows(a.status, a.prefs)
		var row *deviceRow
		for i := range rows {
			if rows[i].id == device {
				row = &rows[i]
				break
			}
		}
		var netDev localapi.NetworkDevice
		online := false
		for _, d := range st.Network.Devices {
			if d.DeviceID == device {
				netDev, online = d, true
				break
			}
		}
		var watched *localapi.Watched
		for i := range st.Watching {
			if st.Watching[i].DeviceID == device {
				watched = &st.Watching[i]
				break
			}
		}
		var rings hostRings
		if rg := a.watch.rings[device]; rg != nil {
			rings = *rg
		}
		a.mu.Unlock()

		if row == nil {
			m3TopBar(mc, mobile.TopBarOptions{
				Title: L.MobileNavDevices(),
				Leading: func() {
					if showBack {
						m3IconButton("mob-det-back", mobBackIcon, "Back", mc.OnSurface, style.Transparent).OnClick(func() {
							ms.selectedDev = ""
							ms.bump()
							a.homeVisibilityChanged()
						})
					}
				},
			})
			emptyState("mob-dev-gone", func() {
				ui.Icon(navHome).Style(style.FontSize(34), style.TextColor(mc.OnSurfaceVariant))
			}, L.MobileDeviceGone(), "", nil)
			return
		}

		r := *row
		title := r.about.Name
		if title == "" {
			title = groupDigits(r.id)
		}
		now := time.Now()
		fresh := statusNone
		var sample *localapi.SystemSample
		if watched != nil {
			fresh = statusFreshness(watched.ReceivedAt, now)
			if fresh != statusNone {
				sample = watched.Sample
			}
		}
		services := menuServices(sample, r.features)
		hasAI := len(r.features) == 0 || slices.Contains(r.features, "ai-sessions") || slices.Contains(r.features, "ai")

		m3TopBar(mc, mobile.TopBarOptions{
			Title: title,
			Leading: func() {
				if showBack {
					m3IconButton("mob-det-back", mobBackIcon, "Back", mc.OnSurface, style.Transparent).OnClick(func() {
						ms.selectedDev = ""
						ms.bump()
						a.homeVisibilityChanged()
					})
				}
			},
			Trailing: func() {
				if hasAI {
					m3IconButton("mob-det-aihist", navAI, L.MobileAiHistory(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
						ms.aiHistDevice = r.id
						ms.aiHistOpen = true
						ms.bump()
					})
				}
			},
		})

		ui.ScrollView().Key("mob-det-scroll-"+r.id).Style(style.Grow(1), style.Width(style.Fill), style.Padding(8, 16, 28, 16), style.Gap(14)).Children(func() {
			// Hero identity & summary card.
			m3TonalCard(mc, "mob-det-head").Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(12)).Children(func() {
					deviceAvatar(r.about)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
						ui.Text(title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(mc.OnSurface), style.SingleLine(true))
						var meta []string
						meta = append(meta, groupDigits(r.id))
						if osLabel := osName(r.about.OS); osLabel != "" {
							meta = append(meta, osLabel)
						}
						if r.about.Model != "" {
							meta = append(meta, r.about.Model)
						}
						ui.Text(strings.Join(meta, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"), style.SingleLine(true))
					})
					if online {
						m3StatusChip(mc, "det-st-"+r.id, L.CardOnline(), mc.Success, false)
					} else {
						m3StatusChip(mc, "det-st-"+r.id, L.MobileFilterOffline(), mc.OnSurfaceVariant, false)
					}
				})
				var subChips []string
				if online && netDev.LatencyMS >= 0 {
					pName := L.MobilePathRelay()
					if netDev.Path == "direct" {
						pName = L.MobilePathDirect()
					}
					subChips = append(subChips, fmt.Sprintf("%s · %d ms", pName, netDev.LatencyMS))
				}
				if sample != nil && sample.UptimeS > 0 {
					subChips = append(subChips, L.StatusUpFor(uptime(sample.UptimeS)))
				}
				if len(subChips) > 0 {
					ui.Text(strings.Join(subChips, " · ")).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
				}
			})

			// Primary & service actions card.
			m3Card(mc, "mob-det-actions").Children(func() {
				m3FilledButton(mc, "mob-act-desk-"+r.id, L.MobileOpenDesktop(), false).Style(style.Width(style.Fill)).OnClick(func() {
					a.mobileOpenDesktop(r.id, "")
				})
				hasWake := slices.Contains(r.features, "wake")
				if hasAI || hasWake {
					ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
						if hasAI {
							m3TonalButton(mc, "mob-act-ai-"+r.id, L.MobileAiTask(), false).Style(style.Grow(1), style.Basis(0)).OnClick(func() {
								_ = a.useAILink(r.id, "")
								ms.aiSheetDevice = r.id
								ms.aiSheetOpen = true
								ms.bump()
								a.mobileSyncSessions()
							})
						}
						if hasWake {
							m3TonalButton(mc, "mob-act-wake-"+r.id, L.MobileActionWake(), false).Style(style.Grow(1), style.Basis(0)).OnClick(func() {
								a.wakeHost(r.id)
							})
						}
					})
				}
				if len(services) > 0 {
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
						for _, svc := range services {
							switch svc {
							case serviceSSH:
								m3OutlinedButton(mc, "mob-act-ssh-"+r.id, L.MobileServiceSsh(), mc.OnSurface, false).Style(style.Grow(1), style.MinWidth(130)).OnClick(func() {
									a.mobileOpenService(r.id, "", serviceSSH)
								})
							case serviceRDP:
								m3OutlinedButton(mc, "mob-act-rdp-"+r.id, L.MobileServiceRdp(), mc.OnSurface, false).Style(style.Grow(1), style.MinWidth(130)).OnClick(func() {
									a.mobileOpenService(r.id, "", serviceRDP)
								})
							case serviceVNC:
								m3OutlinedButton(mc, "mob-act-vnc-"+r.id, L.MobileServiceVnc(), mc.OnSurface, false).Style(style.Grow(1), style.MinWidth(100)).OnClick(func() {
									a.mobileOpenService(r.id, "", serviceVNC)
								})
							case serviceNanokvm:
								m3OutlinedButton(mc, "mob-act-kvm-"+r.id, L.MobileNanokvm(), mc.OnSurface, false).Style(style.Grow(1), style.MinWidth(120)).OnClick(func() {
									a.mobileOpenNanokvm(r.id, "")
								})
							}
						}
					})
				}
			})

			// Full Pulse-style Host Status Dashboard.
			a.mobileDeviceStatusSection(mc, r, online, watched, &rings, fresh, now)

			// Routes section.
			onNet := len(st.Network.Networks) > 0
			views := routeViews(r, netDev, online, onNet)
			m3Card(mc, "mob-det-routes").Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobileSectionRoutes()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
					m3IconButton("mob-route-probe-"+r.id, rowRefresh, "Refresh", mc.OnSurfaceVariant, mc.SurfaceContainer).OnClick(func() {
						devs := []string{r.id}
						go func() {
							_, _ = a.requestWith(localapi.Request{Type: localapi.RequestRoutesProbe, Probe: &devs})
						}()
					})
				})
				routeChoice := func(id, label, sub string, chosen bool, pick func(), del func()) {
					attrs := []style.Attr{
						style.Width(style.Fill), style.MinHeight(50), style.Padding(8, 12),
						style.Radius(mobileTileRadius), style.Align(style.Center), style.Gap(10), style.Overflow(style.Clip),
					}
					if chosen {
						attrs = append(attrs, style.Background(mc.SecondaryContainer.Alpha(0.65)))
					}
					row := ui.Row().Key(id).Style(attrs...)
					mobile.Ink(row)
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
					row.OnClick(func() {
						pick()
					})
				}
				routeChoice("mob-rt-auto-"+r.id, L.MobileRouteAuto(), L.MobileRouteAutoHint(), r.prefer == "", func() {
					go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr("")})
				}, nil)
				for i, rv := range views {
					rv := rv
					want := rv.address
					lbl := rv.address
					if rv.address == "" {
						want = preferNetwork
						lbl = L.MobileRouteNetwork()
					}
					var delFn func()
					if rv.address != "" {
						addr := rv.address
						delFn = func() {
							go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Remove: addr})
						}
					}
					routeChoice("mob-rt-v-"+strconv.Itoa(i)+"-"+r.id, lbl, routeText(rv), r.prefer == want, func() {
						go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Prefer: ptr(want)})
					}, delFn)
				}
				addRoute := func() {
					addr := strings.TrimSpace(routeSig.Peek())
					if addr == "" {
						return
					}
					ms.routeAddAddr = ""
					routeSig.Set("")
					go a.setRoutes(localapi.RoutesChange{DeviceID: r.id, Add: addr})
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(routeSig).Placeholder(L.MobileRouteAddHint()).
						OnChange(func() { ms.routeAddAddr = routeSig.Peek() }).
						OnSubmit(addRoute).
						Key("mob-rt-add-"+r.id).Label(L.MobileRouteAdd()).Style(style.Grow(1), style.MinWidth(0))
					ui.Dynamic(func() {
						empty := strings.TrimSpace(routeSig.Get()) == ""
						m3TonalButton(mc, "mob-rt-add-btn-"+r.id, "+", empty).Style(style.Height(44)).OnClick(addRoute)
					})
				})
			})

			// Saved sign-ins & Remove device.
			saveAlias := func() {
				ms.aliasDirty = false
				ms.aliasEdit = aliasSig.Peek()
				a.setAlias(r.id, strings.TrimSpace(ms.aliasEdit))
			}
			m3Card(mc, "mob-det-saved").Children(func() {
				ui.Text(L.MobileSectionSignIn()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(aliasSig).Placeholder(L.MobileDeviceName()).
						OnChange(func() {
							ms.aliasEdit = aliasSig.Peek()
							ms.aliasDirty = true
						}).
						OnSubmit(saveAlias).
						Key("mob-alias-"+r.id).Label(L.MobileDeviceName()).Style(style.Grow(1), style.MinWidth(0))
					m3TonalButton(mc, "mob-alias-save-"+r.id, L.MobileSave(), false).Style(style.Height(44)).OnClick(saveAlias)
				})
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
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)), style.Margin(4, 0))
				rm := ui.ButtonBase().Key("mob-rm-dev-"+r.id).Style(style.Width(style.Fill), style.Height(46), style.Radius(mobileBtnRadius), style.Background(mc.ErrorContainer), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip)).Label(L.MobileRemoveDevice())
				mobile.Ink(rm)
				rm.Children(func() {
					ui.Text(L.MobileRemoveDevice()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnErrorContainer))
				})
				rm.OnClick(func() {
					if a.confirm(L.MobileRemoveDeviceHint(title), L.MobileRemove()) {
						a.removeDevice(r.id)
						ms.selectedDev = ""
						ms.bump()
						a.homeVisibilityChanged()
					}
				})
			})
		})
	})
}

// mobileDeviceStatusSection renders the full Pulse-style host status dashboard
// on the Device Detail screen, showing live metrics, sub-readings, and 2-minute
// dot histories when fresh samples exist, or clear freshness/credential wording.
func (a *App) mobileDeviceStatusSection(mc mobileColors, r deviceRow, online bool, w *localapi.Watched, rings *hostRings, fresh freshness, now time.Time) {
	m3Card(mc, "mob-det-status-"+r.id).Children(func() {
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
		box := ui.Column().Key("mob-stat-box-" + r.id).Style(style.Width(style.Fill))
		boxSize := box.Size()
		box.Children(func() {
			gAttrs := []style.Attr{
				style.Columns(func() style.TrackList {
					boxW := boxSize.Get().Width
					cols := 2
					if boxW > 0 && boxW < 330 {
						cols = 1
					} else if boxW >= 760 {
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
		})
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
		links := make([]*aiLink, 0, len(a.aiLinks))
		for _, l := range a.aiLinks {
			links = append(links, l)
		}
		terms := make([]termEntry, 0, len(ms.terms))
		for k, ts := range ms.terms {
			terms = append(terms, termEntry{k, ts})
		}
		a.mu.Unlock()

		slices.SortFunc(viewers, func(x, y *viewer) int { return cmp.Compare(x.tabKey(), y.tabKey()) })
		slices.SortFunc(services, func(x, y *serviceTab) int { return cmp.Compare(x.tabKey(), y.tabKey()) })
		slices.SortFunc(links, func(x, y *aiLink) int { return cmp.Compare(x.device, y.device) })
		slices.SortFunc(terms, func(x, y termEntry) int { return cmp.Compare(x.key, y.key) })

		if len(viewers) == 0 && len(services) == 0 && len(links) == 0 && len(terms) == 0 {
			emptyState("mob-no-sess", func() {
				ui.Icon(barDisplay).Style(style.FontSize(36), style.TextColor(mc.OnSurfaceVariant))
			}, L.MobileNoSessions(), "", nil)
			return
		}

		ui.ScrollView().Key("mob-sess-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(8, 16, 24, 16), style.Gap(10)).Children(func() {
			sessRow := func(key, title, kind, state string, icon *ui.SVG, onOpen, onClose func()) {
				row := ui.Row().Key("mob-srow-"+key).Style(style.Width(style.Fill), style.MinHeight(70), style.Padding(12, 16), style.Radius(mobileCardRadius), style.Background(mc.SurfaceContainerLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip))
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
					m3IconButton("mob-sclose-"+key, paneClose, L.MobileDisconnect(), mc.OnSurfaceVariant, mc.SurfaceContainerHigh).OnClick(func() {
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
					ms.activeSession = v.tabKey()
					ms.bump()
					a.mobileSyncSessions()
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
					ms.activeSession = key
					ms.bump()
					a.mobileSyncSessions()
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
					ms.activeSession = s.tabKey()
					ms.bump()
					a.mobileSyncSessions()
				}, func() {
					s.disconnect()
					ms.bump()
					a.mobileSyncSessions()
				})
			}

			for _, l := range links {
				l := l
				snap := l.snapshot()
				sessRow("ailink-"+l.device, groupDigits(l.device), L.MobileAiTask(), snap.phase.State, navAI, func() {
					ms.aiSheetDevice = l.device
					ms.aiSheetOpen = true
					ms.bump()
				}, func() {
					a.releaseAILink(l.device)
					ms.bump()
					a.mobileSyncSessions()
				})
			}
		})
	})
}

// ---- Tab 2: Settings, Networks, Keys, Input, Appearance, Diagnostics --------

func (a *App) mobileSettingsTab(mc mobileColors, wide bool) {
	ms := a.mobile
	a.mu.Lock()
	st := *a.status
	p := a.prefs
	keysCount := len(a.keys.mine)
	a.mu.Unlock()

	netWord, _ := a.networkState()
	netSub := netWord
	if n := len(st.Network.Networks); n > 0 {
		netSub = netWord + " · " + L.MobileSettingsSummaryNetworks(n)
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

	cats := []struct {
		p     mobileSettingsPage
		label string
		sub   string
		icon  *ui.SVG
	}{
		{mobSetDevice, L.MobileSectionThisDevice(), groupDigits(st.DeviceID), rowID},
		{mobSetNetworks, L.MobileNetworks(), netSub, navNetwork},
		{mobSetKeys, L.MobileSignInKeys(), L.MobileSettingsSummaryKeys(keysCount), navSecurity},
		{mobSetInput, L.MobileSectionInput(), inSub, rowMouse},
		{mobSetAppearance, L.MobileSectionAppearance(), appSub, shellAuto},
		{mobSetDiagnostics, L.MobileDiagnostics(), L.MobileDiagnosticsHint(), rowLog},
		{mobSetAbout, L.MobileSectionAbout(), version.Version, navAbout},
	}

	if wide {
		ui.Row().Key("mob-set-split").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("mob-set-left").Style(style.Width(296), style.Height(style.Fill)).Children(func() {
				m3TopBar(mc, mobile.TopBarOptions{Title: L.MobileNavSettings()})
				ui.ScrollView().Key("mob-set-cats").Style(style.Grow(1), style.Width(style.Fill), style.Padding(8, 12), style.Gap(4)).Children(func() {
					for _, cat := range cats {
						cat := cat
						on := ms.settingsPage == cat.p
						attrs := []style.Attr{
							style.Width(style.Fill), style.MinHeight(56), style.Padding(8, 14),
							style.Radius(28), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip),
						}
						fg := mc.OnSurface
						icCol := mc.OnSurfaceVariant
						if on {
							attrs = append(attrs, style.Background(mc.SecondaryContainer))
							fg = mc.OnSecondaryContainer
							icCol = mc.OnSecondaryContainer
						}
						row := ui.Row().Key("mob-cat-" + strconv.Itoa(int(cat.p))).Style(attrs...)
						mobile.Ink(row)
						row.Children(func() {
							ui.Icon(cat.icon).Style(style.FontSize(20), style.TextColor(icCol))
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
								ui.Text(cat.label).Style(style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
								ui.Text(cat.sub).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
							})
						})
						row.OnClick(func() {
							ms.settingsPage = cat.p
							ms.bump()
						})
					}
				})
			})
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
			ui.Column().Key("mob-set-right").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
				a.mobileSettingsContent(mc, ms.settingsPage)
			})
		})
		return
	}

	if !ms.settingsOpen {
		m3TopBar(mc, mobile.TopBarOptions{Title: L.MobileNavSettings()})
		ui.ScrollView().Key("mob-set-menu").Style(style.Grow(1), style.Width(style.Fill), style.Padding(10, 16, 24, 16), style.Gap(8)).Children(func() {
			for _, cat := range cats {
				cat := cat
				row := ui.Row().Key("mob-smenu-"+strconv.Itoa(int(cat.p))).Style(style.Width(style.Fill), style.MinHeight(64), style.Padding(12, 16), style.Radius(mobileCardRadius), style.Background(mc.SurfaceContainerLow), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.45)), style.Align(style.Center), style.Gap(12), style.Overflow(style.Clip))
				mobile.Ink(row)
				row.Children(func() {
					badge := ui.Box().Style(style.Width(40), style.Height(40), style.Radius(20), style.Background(mc.PrimaryContainer), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center))
					badge.Children(func() {
						ui.Icon(cat.icon).Style(style.FontSize(19), style.TextColor(mc.OnPrimaryContainer))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(cat.label).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
						ui.Text(cat.sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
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
		return
	}

	curTitle := L.MobileNavSettings()
	for _, cat := range cats {
		if cat.p == ms.settingsPage {
			curTitle = cat.label
			break
		}
	}
	m3TopBar(mc, mobile.TopBarOptions{
		Title: curTitle,
		Leading: func() {
			m3IconButton("mob-set-back", mobBackIcon, "Back", mc.OnSurface, style.Transparent).OnClick(func() {
				ms.settingsOpen = false
				ms.bump()
			})
		},
	})
	ui.Column().Key("mob-set-body").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
		a.mobileSettingsContent(mc, ms.settingsPage)
	})
}

func (a *App) mobileSettingsContent(mc mobileColors, pg mobileSettingsPage) {
	ms := a.mobile
	a.mu.Lock()
	st := *a.status
	p := a.prefs
	a.mu.Unlock()

	switch pg {
	case mobSetNetworks:
		ui.ScrollView().Key("mob-pg-net").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(12)).Children(func() {
			a.mu.Lock()
			loaded, busy := a.net.loaded, a.busy["network"]
			a.mu.Unlock()
			if !loaded && !busy {
				a.loadNetworks()
			}
			a.networkSummary()
			a.networksSection()
			a.advancedSection()
		})
	case mobSetKeys:
		ui.ScrollView().Key("mob-pg-keys").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(12)).Children(func() {
			a.keysSettings()
		})
	case mobSetDevice:
		if !ms.devNameDirty {
			ms.devNameEdit = st.Name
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
		ui.ScrollView().Key("mob-pg-dev").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-id-box").Children(func() {
				ui.Text(L.MobileDeviceId()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(groupDigits(st.DeviceID)).Style(style.FontSize(24), style.FontWeight(700), style.TextColor(mc.OnSurface), style.FontFeatures("tnum"), style.Grow(1))
					m3TonalButton(mc, "mob-set-copyid", L.MobileCopy(), false).Style(style.Height(42)).OnClick(func() {
						a.copyText(st.DeviceID)
						a.update(func() { a.setToast(L.MobileCopied(), false) })
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				ui.Text(L.MobileDeviceName()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.TextInput(devNameSig).
						Placeholder(strings.TrimSpace(ms.info.Manufacturer+" "+ms.info.Model)).
						OnChange(func() {
							ms.devNameEdit = devNameSig.Peek()
							ms.devNameDirty = true
						}).
						OnSubmit(saveName).
						Key("mob-devname-in").Style(style.Grow(1), style.MinWidth(0))
					m3TonalButton(mc, "mob-devname-save", L.MobileSave(), false).Style(style.Height(42)).OnClick(saveName)
				})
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
						a.mobileSyncSessions()
					})
				})
			})
			a.mobileIdentityBackupCard(mc, st.DeviceID)
		})

	case mobSetInput:
		spd := float64(p.PointerSpeed)
		if spd <= 0 {
			spd = 1.6
		}
		spdSig := ui.NewSignal(spd)
		csz64 := float64(p.CursorSize)
		if csz64 <= 0 {
			csz64 = 16
		}
		cszSig := ui.NewSignal(csz64)

		ui.ScrollView().Key("mob-pg-input").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-in-card").Style(style.Gap(14)).Children(func() {
				pmIdx := 0
				if p.PointerMode == "touch" {
					pmIdx = 1
				}
				ui.Text(L.ViewerPointer()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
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

	case mobSetAppearance:
		ui.ScrollView().Key("mob-pg-app").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-app-card").Style(style.Gap(14)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinHeight(48), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobileLanguage()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface), style.Grow(1))
					a.languageSelect("mob-lang-sel", 180)
				})
				themes := []string{"system", "light", "dark"}
				tIdx := max(slices.Index(themes, p.Theme), 0)
				ui.Text(L.MobileTheme()).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
				m3Segmented(mc, "mob-theme-seg", tIdx, func(idx int) {
					a.mu.Lock()
					cur := a.prefs
					a.mu.Unlock()
					cur.Theme = themes[idx]
					ApplyTheme(cur.Theme)
					a.setPrefs(cur)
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
					})
				})
			})
		})

	case mobSetDiagnostics:
		ui.ScrollView().Key("mob-pg-diag").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(14)).Children(func() {
			m3Card(mc, "mob-diag-card").Style(style.Gap(10)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.MinHeight(50), style.Align(style.Center), style.Gap(10)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(L.MobileShowVideoDetails()).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
						ui.Text(L.MobileShowVideoDetailsHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					})
					m3Switch("mob-vid-ovl", p.VideoOverlay, L.MobileShowVideoDetails(), func(on bool) {
						a.mu.Lock()
						cur := a.prefs
						a.mu.Unlock()
						cur.VideoOverlay = on
						a.setPrefs(cur)
					})
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				buildStr := version.Version
				if b := version.Build(); len(b) >= 7 {
					buildStr += " (" + b[:7] + ")"
				}
				ui.Textf("App: %s · Core ABI %d · Secrets: %s", buildStr, st.ABI, st.Persistence).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				if ms.info.Model != "" {
					ui.Textf("Android %s (API %d) · %s %s · %s", ms.info.AndroidVersion, ms.info.SDK, ms.info.Manufacturer, ms.info.Model, ms.info.ABIs).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				}
				if ms.posture.Angle >= 0 || ms.posture.Orientation != "" {
					ui.Textf("Hinge: %.0f° · %s · half-open: %v (%d–%d px)", ms.posture.Angle, ms.posture.Orientation, ms.posture.HalfOpened, ms.posture.HingeTop, ms.posture.HingeBottom).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				}
				for _, d := range ms.decoders {
					hw := "SW"
					if d.Hardware {
						hw = "HW"
					}
					ui.Textf("Decoder %s: %s (%s, max %d×%d)", strings.ToUpper(d.Codec), d.Name, hw, d.MaxWidth, d.MaxHeight).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				}
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
				ui.Text(L.MobileLogsPrivacy()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					m3FilledButton(mc, "mob-share-logs", L.MobileShareLogs(), false).Style(style.Grow(1)).OnClick(func() {
						go a.mobileShareLogs()
					})
					m3TonalButton(mc, "mob-copy-report", L.MobileCopyReport(), false).Style(style.Grow(1)).OnClick(func() {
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
		ui.ScrollView().Key("mob-pg-about").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(14)).Children(func() {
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
		ui.TextInput(passSig).Password(true).Placeholder(L.BackupPassphrase()).Key("mob-backup-pass").
			Label(L.BackupPassphrase()).Style(style.Width(style.Fill)).
			OnChange(func() {
				a.mu.Lock()
				a.passphrase = passSig.Peek()
				a.mu.Unlock()
			})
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
	if err := os.WriteFile(tmp, []byte(logs), 0o600); err != nil {
		a.update(func() { a.setToast(err.Error(), true) })
		return
	}
	_ = mygo.Share(mygo.ShareOptions{Files: []string{tmp}})
}
