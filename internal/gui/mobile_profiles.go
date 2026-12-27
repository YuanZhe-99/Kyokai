package gui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// Mobile multi-display profile editor and touch arrange layout tokens (DIPs).
const (
	mobileArrangePreviewH float32 = 200
	mobileProfileCanvasH  float32 = 165
	mobileProfileRefTileH float32 = 76
)

// mobileProfileEditor holds the isolated reactive state for Android's in-app
// single-pane DisplayProfile editor overlay so editing never creates a second
// OS window or resets outer shell scroll positions.
type mobileProfileEditor struct {
	app   *App
	isNew bool

	mu          sync.Mutex
	draft       DisplayProfile
	selDisp     int
	refResetGen uint64
	advOpen     bool
	dragIdx     int
	dragStart   ui.Point
	tileStart   [2]float32
	dragOrig    map[int][2]float32
	dragScale   float32

	sigOnce sync.Once
	rev     *ui.Signal[uint64]
	dragRev *ui.Signal[uint64]
}

// ensureSigs lazily initializes the mobile editor's isolated signals.
func (ed *mobileProfileEditor) ensureSigs() {
	ed.sigOnce.Do(func() {
		ed.rev = ui.NewSignal[uint64](0)
		ed.dragRev = ui.NewSignal[uint64](0)
	})
}

// bump refreshes editor controls and summaries.
func (ed *mobileProfileEditor) bump() {
	ed.ensureSigs()
	bumpSignal(ed.rev)
}

// bumpDrag refreshes the preview canvas during touch drags without rebuilding
// the outer ScrollView or canvas element.
func (ed *mobileProfileEditor) bumpDrag() {
	ed.ensureSigs()
	bumpSignal(ed.dragRev)
}

// newMobileProfileEditor creates a normalized single-pane draft editor for
// Android. All 0..N-1 displays belong to the single main pane.
func newMobileProfileEditor(a *App, draft DisplayProfile, isNew bool) *mobileProfileEditor {
	cp := cloneProfile(draft)
	if len(cp.Displays) < minProfileDisplays {
		cp.Displays = defaultDisplayRefs(minProfileDisplays)
	}
	if cp.Mismatch == "" {
		cp.Mismatch = mismatchScale
	}
	if cp.WindowPlaces == "" {
		cp.WindowPlaces = windowPlacesBeside
	}
	n := len(cp.Displays)
	all := make([]int, n)
	for i := range n {
		all[i] = i
	}
	pane := ProfilePane{Displays: all, Arrange: profileArrangeRow, Size: sizeOriginal}
	if cp.Main != nil && cp.Main.Pane != nil {
		pane = cloneProfilePane(*cp.Main.Pane)
		pane.Displays = all
	} else if len(cp.Windows) == 1 && cp.Main == nil {
		pane = cloneProfilePane(cp.Windows[0].Pane)
		pane.Displays = all
	}
	if pane.Arrange == "" {
		pane.Arrange = profileArrangeRow
	}
	if pane.Size == "" {
		pane.Size = sizeOriginal
	}
	cp.Main = &ProfileNode{Pane: &pane}
	cp.Windows = nil
	ed := &mobileProfileEditor{
		app:     a,
		isNew:   isNew,
		draft:   cp,
		selDisp: 0,
		dragIdx: -1,
	}
	ed.ensureSigs()
	return ed
}

// openMobileProfileEditor opens the in-app Android profile editor overlay for
// draft without leaving the current Settings page or active viewer session.
func (a *App) openMobileProfileEditor(draft DisplayProfile, isNew bool) {
	if a.mobile == nil {
		a.initMobile()
	}
	ms := a.mobile
	ms.profEdit = newMobileProfileEditor(a, draft, isNew)
	ms.profEditOpen = true
	ms.menuSheetOpen = false
	ms.arrangeSheetOpen = false
	ms.bump()
}

// closeMobileProfileEditor dismisses the Android profile editor overlay.
func (a *App) closeMobileProfileEditor() {
	if a.mobile == nil {
		return
	}
	a.mobile.profEditOpen = false
	a.mobile.profEdit = nil
	a.mobile.bump()
}

// save validates and persists the edited single-pane profile to gui.json and
// closes the mobile editor overlay.
func (ed *mobileProfileEditor) save() bool {
	ed.mu.Lock()
	draft := cloneProfile(ed.draft)
	ed.mu.Unlock()
	if ed.app == nil {
		return false
	}
	if err := ed.app.saveDisplayProfile(draft); err != nil {
		return false
	}
	ed.app.update(func() {
		ed.app.setToast(L.ProfilesSaved(), false)
	})
	ed.app.closeMobileProfileEditor()
	return true
}

// openMobileProfilesSettings navigates the Android shell directly to
// Settings › Multi-display profiles, dismissing active sheets or viewer.
func (a *App) openMobileProfilesSettings() {
	if a.mobile == nil {
		a.initMobile()
	}
	ms := a.mobile
	ms.menuSheetOpen = false
	ms.arrangeSheetOpen = false
	a.mu.Lock()
	ms.activeSession = ""
	ms.navTab = 2
	a.mu.Unlock()
	ms.settingsPage = mobSetProfiles
	ms.settingsOpen = true
	ms.bump()
	a.mobileSyncSessions()
	a.homeVisibilityChanged()
}

// ---- Android Settings › Multi-display profiles ------------------------------

// mobileProfilesSettingsPage renders Android Settings › Multi-display profiles
// inside a permanently mounted ScrollView so status refreshes and typing never
// snap scroll back to the top or steal input focus.
func (a *App) mobileProfilesSettingsPage(mc mobileColors) {
	ms := a.mobile
	a.ensureSigs()
	ms.ensureSigs()

	ms.scroll.Track(ui.ScrollView().Key("mob-pg-profiles"), "mob-pg-profiles").Style(
		style.Grow(1), style.Width(style.Fill),
		style.Padding(a.mobileScrollPadding(12, 16)), style.Gap(12),
	).Children(func() {
		ui.Text(L.ProfilesAbout()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))

		ui.Show(func() bool {
			ms.rev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return !ms.profAdd.open && ms.profRename.id == ""
		}, func() {
			m3FilledButton(mc, "mob-profiles-add-btn", L.ProfilesAdd(), false).Style(style.Width(style.Fill)).OnClick(func() {
				sources := a.referenceSizeSources(2)
				defSrc := "1080p"
				if len(sources) > 0 {
					defSrc = sources[0].key
				}
				a.mu.Lock()
				ms.profAdd = profileAddForm{open: true, count: 2, refSource: defSrc}
				ms.profRename = profileRenameForm{}
				a.mu.Unlock()
				ms.bump()
			})

		})
		// Inline Add profile card keyed only on (open, count) so typing never loses focus.
		ui.DynamicOn(func() [2]int {
			ms.rev.Get()
			a.mu.Lock()
			add := ms.profAdd
			a.mu.Unlock()
			if !add.open {
				return [2]int{0, 0}
			}
			return [2]int{1, add.count}
		}, func(st [2]int) {
			if st[0] == 0 {
				return
			}
			a.mu.Lock()
			add := ms.profAdd
			a.mu.Unlock()
			a.mobileProfileAddCard(mc, add)
		})

		// Inline Rename card keyed only on target profile ID.
		ui.DynamicOn(func() string {
			ms.rev.Get()
			a.mu.Lock()
			id := ms.profRename.id
			a.mu.Unlock()
			return id
		}, func(id string) {
			if id == "" {
				return
			}
			a.mu.Lock()
			ren := ms.profRename
			a.mu.Unlock()
			a.mobileProfileRenameCard(mc, ren)
		})

		// Saved profiles list.
		ui.Dynamic(func() {
			a.prefsRev.Get()
			ms.rev.Get()
			profiles := a.displayProfiles()
			if len(profiles) == 0 {
				m3Card(mc, "mob-profiles-empty").Style(style.Align(style.Center), style.Padding(24, 16)).Children(func() {
					ui.Icon(barDisplay).Style(style.Width(28), style.Height(28), style.TextColor(mc.OnSurfaceVariant))
					ui.Text(L.ProfilesEmpty()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant), style.TextAlign(style.Center))
				})
				return
			}

			for _, prof := range profiles {
				prof := prof
				singlePane := profileIsSinglePane(prof)
				defCount := a.profileDefaultDeviceCount(prof.ID)
				m3Card(mc, "mob-prof-card-"+prof.ID).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).Children(func() {
						profileThumbnail(prof)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(prof.Name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.SingleLine(true))
							summary := L.ProfilesSummary(strconv.Itoa(len(prof.Displays)), profileLayoutSummary(prof))
							ui.Text(summary).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.SingleLine(true))
						})
					})
					if defCount > 0 || !singlePane {
						ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Wrap(true)).Children(func() {
							if defCount > 0 {
								m3StatusChip(mc, "mob-prof-def-"+prof.ID, L.ProfilesDefaultFor(defCount), mc.Primary, false)
							}
							if !singlePane {
								m3StatusChip(mc, "mob-prof-deskonly-"+prof.ID, L.ProfilesDesktopOnly(), mc.OnSurfaceVariant, false)
							}
						})
					}
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
						if singlePane {
							m3TonalButton(mc, "mob-prof-edit-"+prof.ID, L.ProfilesActionEdit(), false).Style(style.Height(40)).OnClick(func() {
								a.openMobileProfileEditor(prof, false)
							})
						}
						m3OutlinedButton(mc, "mob-prof-ren-"+prof.ID, L.ActionRename(), mc.OnSurface, false).Style(style.Height(40)).OnClick(func() {
							a.mu.Lock()
							ms.profAdd = profileAddForm{}
							ms.profRename = profileRenameForm{id: prof.ID, name: prof.Name}
							a.mu.Unlock()
							ms.bump()
						})
						m3OutlinedButton(mc, "mob-prof-dup-"+prof.ID, L.ProfilesActionDuplicate(), mc.OnSurface, false).Style(style.Height(40)).OnClick(func() {
							a.duplicateDisplayProfile(prof.ID)
						})
						m3OutlinedButton(mc, "mob-prof-del-"+prof.ID, L.ActionRemove(), mc.Error, false).Style(style.Height(40)).OnClick(func() {
							a.deleteDisplayProfile(prof.ID)
						})
					})
				})
			}
		})
	})
}

// mobileProfileAddCard renders the Material 3 inline Add profile form on
// Android Settings › Multi-display profiles.
func (a *App) mobileProfileAddCard(mc mobileColors, add profileAddForm) {
	ms := a.mobile
	count := min(max(add.count, minProfileDisplays), maxProfileDisplays)
	sources := a.referenceSizeSources(count)
	selectedSrc := add.refSource
	srcRefs := make(map[string][]DisplayRef, len(sources))
	foundSrc := false
	for _, src := range sources {
		srcRefs[src.key] = src.displays
		if src.key == selectedSrc {
			foundSrc = true
		}
	}
	if !foundSrc && len(sources) > 0 {
		selectedSrc = sources[0].key
	}

	nameSig := ui.NewSignal(add.name)
	srcSig := ui.NewSignal(selectedSrc)

	setCount := func(next int) {
		next = min(max(next, minProfileDisplays), maxProfileDisplays)
		nextSources := a.referenceSizeSources(next)
		defSrc := "1080p"
		if len(nextSources) > 0 {
			defSrc = nextSources[0].key
		}
		a.mu.Lock()
		ms.profAdd.count = next
		ms.profAdd.refSource = defSrc
		a.mu.Unlock()
		ms.bump()
	}

	m3TonalCard(mc, "mob-prof-add-card").Children(func() {
		ui.Text(L.ProfilesAddTitle()).Style(style.FontSize(16), style.FontWeight(700), style.TextColor(mc.OnSurface))
		ui.Text(L.ProfilesName()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
		ui.TextInput(nameSig).Placeholder(L.ProfilesNamePlaceholder()).Key("mob-prof-add-name").Style(style.Width(style.Fill)).OnChange(func() {
			a.mu.Lock()
			ms.profAdd.name = nameSig.Peek()
			a.mu.Unlock()
		})

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Text(L.ProfilesDisplayCount()).Style(style.Grow(1), style.FontSize(13), style.FontWeight(500), style.TextColor(mc.OnSurface))
			m3OutlinedButton(mc, "mob-prof-add-dec", "−", mc.OnSurface, count <= minProfileDisplays).Style(style.Width(44), style.Height(40), style.Padding(0)).OnClick(func() {
				setCount(count - 1)
			})
			ui.Text(strconv.Itoa(count)).Key("mob-prof-add-count").Style(style.Width(28), style.TextAlign(style.Center), style.FontSize(16), style.FontWeight(700), style.TextColor(mc.OnSurface))
			m3OutlinedButton(mc, "mob-prof-add-inc", "+", mc.OnSurface, count >= maxProfileDisplays).Style(style.Width(44), style.Height(40), style.Padding(0)).OnClick(func() {
				setCount(count + 1)
			})
		})

		ui.Text(L.ProfilesRefSizes()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
		ui.Dynamic(func() {
			cur := srcSig.Get()
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
				for i, src := range sources {
					src := src
					var btn ui.Element
					if cur == src.key {
						btn = m3TonalButton(mc, "mob-prof-src-"+strconv.Itoa(i), src.label+" ✓", false)
					} else {
						btn = m3OutlinedButton(mc, "mob-prof-src-"+strconv.Itoa(i), src.label, mc.OnSurfaceVariant, false)
					}
					btn.Style(style.Height(40)).OnClick(func() {
						srcSig.Set(src.key)
						a.mu.Lock()
						ms.profAdd.refSource = src.key
						a.mu.Unlock()
					})
				}
			})
		})

		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Justify(style.End)).Children(func() {
			m3OutlinedButton(mc, "mob-prof-add-cancel", L.ActionCancel(), mc.OnSurface, false).Style(style.Height(42)).OnClick(func() {
				a.mu.Lock()
				ms.profAdd = profileAddForm{}
				a.mu.Unlock()
				ms.bump()
			})
			ui.Dynamic(func() {
				disabled := strings.TrimSpace(nameSig.Get()) == ""
				m3FilledButton(mc, "mob-prof-add-create", L.ProfilesCreateEdit(), disabled).Style(style.Height(42)).OnClick(func() {
					name := strings.TrimSpace(nameSig.Peek())
					if name == "" {
						return
					}
					refs := srcRefs[srcSig.Peek()]
					if len(refs) != count {
						refs = defaultDisplayRefs(count)
					}
					allIdx := make([]int, count)
					for i := range count {
						allIdx[i] = i
					}
					draft := DisplayProfile{
						ID:           newProfileID(),
						Name:         name,
						Displays:     slices.Clone(refs),
						Mismatch:     mismatchScale,
						WindowPlaces: windowPlacesBeside,
						Main: &ProfileNode{
							Pane: &ProfilePane{
								Displays: allIdx,
								Arrange:  profileArrangeRow,
								Size:     sizeOriginal,
							},
						},
					}
					a.mu.Lock()
					ms.profAdd = profileAddForm{}
					a.mu.Unlock()
					a.openMobileProfileEditor(draft, true)
				})
			})
		})
	})
}

// mobileProfileRenameCard renders the inline Rename profile card on Android.
func (a *App) mobileProfileRenameCard(mc mobileColors, ren profileRenameForm) {
	ms := a.mobile
	nameSig := ui.NewSignal(ren.name)
	m3TonalCard(mc, "mob-prof-rename-card").Children(func() {
		ui.Text(L.ActionRename()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
		ui.TextInput(nameSig).Key("mob-prof-rename-in").Style(style.Width(style.Fill))
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Justify(style.End)).Children(func() {
			m3OutlinedButton(mc, "mob-prof-rename-cancel", L.ActionCancel(), mc.OnSurface, false).Style(style.Height(40)).OnClick(func() {
				a.mu.Lock()
				ms.profRename = profileRenameForm{}
				a.mu.Unlock()
				ms.bump()
			})
			ui.Dynamic(func() {
				disabled := strings.TrimSpace(nameSig.Get()) == ""
				m3FilledButton(mc, "mob-prof-rename-save", L.RoutesDone(), disabled).Style(style.Height(40)).OnClick(func() {
					if err := a.renameDisplayProfile(ren.id, nameSig.Peek()); err == nil {
						a.mu.Lock()
						ms.profRename = profileRenameForm{}
						a.mu.Unlock()
						ms.bump()
					}
				})
			})
		})
	})
}

// ---- Android Device Detail default profile card -----------------------------

// mobileDeviceProfileCard renders the default Multi-display profile selector
// card on Android's Device Detail screen.
func (a *App) mobileDeviceProfileCard(mc mobileColors, device string) {
	m3Card(mc, "mob-det-profile").Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(L.ProfilesMenu()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
			m3OutlinedButton(mc, "mob-det-prof-manage-"+device, L.ProfilesManage(), mc.Primary, false).Style(style.Height(36), style.Padding(0, 12)).OnClick(func() {
				a.openMobileProfilesSettings()
			})
		})
		ui.Dynamic(func() {
			a.prefsRev.Get()
			vp, _ := a.viewerPrefs(device)
			knownCount := len(vp.Displays)
			profiles := a.displayProfiles()
			var usable []DisplayProfile
			for _, p := range profiles {
				if profileIsSinglePane(p) {
					usable = append(usable, p)
				}
			}

			pickRow := func(id, title, sub string, chosen bool, onPick func()) {
				attrs := []style.Attr{
					style.Width(style.Fill), style.MinHeight(48), style.Padding(8, 12),
					style.Radius(mobileTileRadius), style.Align(style.Center), style.Gap(10), style.Overflow(style.Clip),
				}
				if chosen {
					attrs = append(attrs, style.Background(mc.SecondaryContainer.Alpha(0.65)))
				}
				row := ui.Row().Key(id).Style(attrs...)
				mobile.Ink(row)
				row.Children(func() {
					radio := ui.Box().Style(
						style.Width(20), style.Height(20), style.Radius(10),
						style.BorderWidth(2), style.BorderColor(mc.Primary),
						style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center),
					)
					if chosen {
						radio.Children(func() {
							ui.Box().Style(style.Width(10), style.Height(10), style.Radius(5), style.Background(mc.Primary))
						})
					}
					ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Text(title).Style(style.FontWeight(500), style.TextColor(mc.OnSurface))
						if sub != "" {
							ui.Text(sub).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
						}
					})
				})
				row.OnClick(onPick)
			}

			pickRow("mob-devprof-none-"+device, L.ProfilesNone(), "", vp.Profile == "", func() {
				a.setDeviceProfile(device, "")
				a.update(func() { a.setToast(L.ProfilesDefaultCleared(), false) })
			})
			for _, p := range usable {
				p := p
				sub := L.ProfilesSummary(strconv.Itoa(len(p.Displays)), profileLayoutSummary(p))
				if knownCount > 0 && knownCount != len(p.Displays) {
					sub = L.ProfilesNotApplied(strconv.Itoa(knownCount))
				}
				pickRow("mob-devprof-"+p.ID+"-"+device, p.Name, sub, vp.Profile == p.ID, func() {
					a.setDeviceProfile(device, p.ID)
					a.update(func() { a.setToast(L.ProfilesDefaultSet(p.Name), false) })
				})
			}
		})
	})
}

// ---- Dedicated Android Full-Screen Arrange Displays Overlay -----------------

// mobileArrangeOverlay renders the touch-native full-screen Arrange Displays
// dialog on Android. The interactive drag preview canvas is pinned outside the
// ScrollView (above in portrait, left pane on wide/landscape screens) so
// vertical finger drags on tiles never compete with vertical scrolling, and the
// ScrollView stays permanently mounted across v.rev / v.arrangeRev updates so
// scrolling never snaps back to the top.
func (a *App) mobileArrangeOverlay() {
	ms := a.mobile
	ms.ensureSigs()
	c := ui.Current()
	safe := c.SafeArea()
	winSz := c.Size()

	ui.Show(ms.arrangeSheetSig, func() {
		ui.Overlay(func() {
			type arrMode struct {
				dark      bool
				landscape bool
			}
			ui.DynamicOn(func() arrMode {
				sz := winSz.Get()
				return arrMode{
					dark:      c.Theme().Dark,
					landscape: sz.Width >= 640 && sz.Height < 580,
				}
			}, func(mode arrMode) {
				mc := a.mobilePaletteForDark(mode.dark)
				ui.Column().Key("mob-arrange-overlay").Style(
					style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
					style.Background(mc.Surface),
					style.Padding(func() style.Edges {
						sa := safe.Get()
						return style.Edges{Top: sa.Top, Right: sa.Right, Bottom: sa.Bottom, Left: sa.Left}
					}),
				).Modal().OverlayShortcut(0, ui.KeyEscape, a.mobileBack).Role(ui.RoleDialog).Label(L.ViewerArrangeDisplays()).Children(func() {
					// Sticky top app bar (never scrolls away).
					ui.Row().Key("mob-arr-topbar").Style(
						style.Width(style.Fill), style.Height(mobileTopBarH),
						style.Padding(0, 12, 0, 6), style.Gap(8), style.Align(style.Center),
						style.NoShrink(true), style.Background(mc.Surface),
					).Children(func() {
						m3IconButton("mob-arr-back", mobBackIcon, L.ActionClose(), mc.OnSurface, style.Transparent).OnClick(func() {
							ms.arrangeSheetOpen = false
							ms.bump()
						})
						ui.Text(L.ViewerArrangeDisplays()).Style(
							style.FontSize(18), style.FontWeight(600), style.TextColor(mc.OnSurface),
							style.SingleLine(true), style.Grow(1), style.MinWidth(0),
						)
						m3FilledButton(mc, "mob-arr-done", L.RoutesDone(), false).Style(style.Height(40), style.Padding(0, 16)).OnClick(func() {
							ms.arrangeSheetOpen = false
							ms.bump()
						})
					})
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))

					// Rebuilds ONLY when switching to a different active session.
					ui.DynamicOn(func() string {
						ms.rev.Get()
						return ms.activeSession
					}, func(sessionKey string) {
						a.mu.Lock()
						v := a.viewers[sessionKey]
						a.mu.Unlock()
						if v == nil {
							return
						}
						a.mobileArrangeViewerLayout(mc, v, mode.landscape)
					})
				})
			})
		})
	})
}

// mobileArrangeViewerLayout lays out the pinned touch preview canvas (outside
// the ScrollView) alongside or above the permanently mounted scrollable
// controls for v.
func (a *App) mobileArrangeViewerLayout(mc mobileColors, v *viewer, landscape bool) {
	v.ensureSigs()

	snapshot := func() (infos []DisplayInfo, activeSel []int, mode, sizeMode string, allowGap bool, offsets map[int][2]float32, dragIdx int, d hostDisplays) {
		v.mu.Lock()
		d = v.displays
		watched := slices.Clone(v.watched)
		mode = v.layoutMode
		sizeMode = normalizeSizeMode(v.layoutSize)
		allowGap = v.allowGap
		offsets = make(map[int][2]float32, len(v.layoutOffsets))
		for k, val := range v.layoutOffsets {
			offsets[k] = val
		}
		dragIdx = v.arrangeDragIdx
		v.mu.Unlock()
		infos = displayInfos(d)
		activeSel = watched
		if len(activeSel) == 0 && len(infos) > 0 {
			cur := d.Current
			if cur < 0 || cur >= len(infos) {
				cur = 0
			}
			activeSel = []int{cur}
		}
		if mode == "" {
			mode = layoutHost
		}
		return
	}

	previewPanel := func() {
		previewH := mobileArrangePreviewH
		if landscape {
			previewH = 0
		}
		cardAttrs := []style.Attr{
			style.Padding(12, 16), style.Gap(8),
			style.Background(mc.SurfaceLow),
		}
		if landscape {
			cardAttrs = append(cardAttrs, style.Grow(1), style.Basis(0), style.Height(style.Fill))
		} else {
			cardAttrs = append(cardAttrs, style.Width(style.Fill), style.NoShrink(true))
		}
		ui.Column().Key("mob-arr-preview-panel").Style(cardAttrs...).Children(func() {
			ui.Text(L.ViewerArrangeHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
			boxAttrs := []style.Attr{
				style.Width(style.Fill),
				style.Radius(mobileTileRadius),
				style.Background(mc.Surface),
				style.BorderWidth(1), style.BorderColor(mc.OutlineVariant),
				style.Overflow(style.Clip),
			}
			if previewH > 0 {
				boxAttrs = append(boxAttrs, style.Height(previewH))
			} else {
				boxAttrs = append(boxAttrs, style.Grow(1), style.MinHeight(160))
			}
			preview := ui.Box().Key("mob-arrange-preview").Style(boxAttrs...)
			previewSize := preview.Size()
			previewLayout := func(pbox ui.Size) (infos []DisplayInfo, activeSel []int, sizeMode string, allowGap bool, virt, tiles []DisplayRect, scale float32, dragIdx int) {
				var mode string
				var offsets map[int][2]float32
				infos, activeSel, mode, sizeMode, allowGap, offsets, dragIdx, _ = snapshot()
				if len(infos) == 0 {
					return
				}
				virt = computeVirtualLayoutWith(infos, activeSel, mode, sizeMode, offsets, allowGap)
				vw, vh := unionDisplayRects(virt)
				tiles, _ = fitDisplayLayout(virt, ui.Rect{W: pbox.Width, H: pbox.Height}, 14, false)
				scale = 1
				if vw > 0 && vh > 0 && pbox.Width > 28 && pbox.Height > 28 {
					scale = min((pbox.Width-28)/vw, (pbox.Height-28)/vh)
				}
				return
			}

			preview.OnPointer(func(ev ui.PointerEvent) {
				pbox := previewSize.Peek()
				infos, activeSel, sizeMode, allowGap, virt, tiles, scale, _ := previewLayout(pbox)
				if len(activeSel) < 2 || scale <= 0 {
					return
				}
				switch ev.Kind {
				case ui.PointerPress:
					if idx, _, _, hit := hitTestDisplayLayout(tiles, ev.X, ev.Y); hit {
						curOffsets := make(map[int][2]float32, len(virt))
						var tileStart [2]float32
						for _, r := range virt {
							curOffsets[r.Index] = [2]float32{r.X, r.Y}
							if r.Index == idx {
								tileStart = [2]float32{r.X, r.Y}
							}
						}
						origCopy := make(map[int][2]float32, len(curOffsets))
						for k, val := range curOffsets {
							origCopy[k] = val
						}
						v.mu.Lock()
						v.arrangeDragIdx = idx
						v.arrangeDragStart = ui.Point{X: ev.X, Y: ev.Y}
						v.arrangeTileStart = tileStart
						v.arrangeDragOrig = origCopy
						v.arrangeDragScale = scale
						v.layoutOffsets = curOffsets
						v.mu.Unlock()
						v.bumpArrange()
					}
				case ui.PointerMove:
					v.mu.Lock()
					di := v.arrangeDragIdx
					ds := v.arrangeDragStart
					ts := v.arrangeTileStart
					dScale := v.arrangeDragScale
					baseOffsets := make(map[int][2]float32, len(v.arrangeDragOrig))
					for k, val := range v.arrangeDragOrig {
						baseOffsets[k] = val
					}
					v.mu.Unlock()
					if di < 0 {
						return
					}
					if dScale <= 0 {
						dScale = scale
					}
					nx := ts[0] + (ev.X-ds.X)/dScale
					ny := ts[1] + (ev.Y-ds.Y)/dScale
					curVirt := computeVirtualLayoutWith(infos, activeSel, layoutCustom, sizeMode, baseOffsets, true)
					snap := float32(18) / dScale
					sx, sy := snapCustomTileWith(curVirt, di, nx, ny, snap, allowGap)
					baseOffsets[di] = [2]float32{sx, sy}
					norm := computeVirtualLayoutWith(infos, activeSel, layoutCustom, sizeMode, baseOffsets, allowGap)
					normMap := make(map[int][2]float32, len(norm))
					for _, r := range norm {
						normMap[r.Index] = [2]float32{r.X, r.Y}
					}
					v.mu.Lock()
					v.layoutMode = layoutCustom
					v.layoutOffsets = normMap
					v.savedMulti = v.multiPrefsLocked()
					v.mu.Unlock()
					v.bumpArrange()
				case ui.PointerRelease, ui.PointerCancel:
					v.mu.Lock()
					was := v.arrangeDragIdx >= 0
					v.arrangeDragIdx = -1
					v.arrangeDragOrig = nil
					v.mu.Unlock()
					if was {
						v.bumpArrange()
						v.bump()
						v.keepSettings()
					}
				}
			})

			preview.Children(func() {
				ui.Dynamic(func() {
					v.rev.Get()
					v.arrangeRev.Get()
					infos, _, _, _, _, tiles, _, dragIdx := previewLayout(previewSize.Get())
					for _, tile := range tiles {
						bg := mc.SurfaceHigh
						border := mc.OutlineVariant
						var bw float32 = 1.5
						if tile.Index == dragIdx {
							bg = mc.PrimaryContainer
							border = mc.Primary
							bw = 2
						}
						info := infos[tile.Index]
						ui.Column().Key("mob-arr-tile-"+strconv.Itoa(tile.Index)).Style(
							style.Position(style.Absolute),
							style.Left(tile.X), style.Top(tile.Y),
							style.Width(max(tile.W-2, 28)), style.Height(max(tile.H-2, 28)),
							style.Radius(8), style.Background(bg),
							style.BorderWidth(bw), style.BorderColor(border),
							style.Align(style.Center), style.Justify(style.Center), style.Gap(2),
						).PassThrough(true).Children(func() {
							ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
								ui.Text(strconv.Itoa(tile.Index+1)).Style(style.FontSize(16), style.FontWeight(700), style.TextColor(mc.OnSurface))
								if info.Primary {
									ui.Text("★").Style(style.FontSize(12), style.TextColor(mc.PrimaryText))
								}
							})
							if tile.W >= 68 && tile.H >= 46 {
								ui.Textf("%d×%d", info.Width, info.Height).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant))
							}
						})
					}
				})
			})
		})
	}

	controlsScroll := func() {
		scrollAttrs := []style.Attr{
			style.Grow(1), style.Basis(0), style.MinHeight(0),
			style.Padding(12, 16, 28, 16), style.Gap(12),
		}
		if landscape {
			scrollAttrs = append(scrollAttrs, style.MinWidth(0), style.Height(style.Fill))
		} else {
			scrollAttrs = append(scrollAttrs, style.Width(style.Fill))
		}
		// Permanently mounted ScrollView: NEVER unmounted by v.rev / v.arrangeRev.
		ui.ScrollView().Key("mob-arrange-scroll").Style(scrollAttrs...).Children(func() {
			ui.Dynamic(func() {
				v.rev.Get()
				v.arrangeRev.Get()
				infos, activeSel, mode, sizeMode, allowGap, offsets, _, d := snapshot()
				if len(infos) == 0 {
					return
				}

				// Displays to include.
				m3Card(mc, "mob-arr-displays-card").Children(func() {
					ui.Text(L.MobileDisplays()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface))
					ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
						for _, info := range infos {
							info := info
							selected := slices.Contains(activeSel, info.Index)
							lbl := L.ViewerDisplayN(strconv.Itoa(info.Index + 1))
							if info.Primary {
								lbl += " ★"
							}
							lbl += fmt.Sprintf(" · %d×%d", info.Width, info.Height)
							var btn ui.Element
							if selected {
								btn = m3TonalButton(mc, "mob-arr-disp-"+strconv.Itoa(info.Index), lbl+" ✓", selected && len(activeSel) <= 1)
							} else {
								btn = m3OutlinedButton(mc, "mob-arr-disp-"+strconv.Itoa(info.Index), lbl, mc.OnSurfaceVariant, false)
							}
							btn.Style(style.Height(42)).OnClick(func() {
								next := make([]int, 0, len(activeSel)+1)
								if !selected {
									for _, item := range infos {
										if slices.Contains(activeSel, item.Index) || item.Index == info.Index {
											next = append(next, item.Index)
										}
									}
								} else {
									for _, idx := range activeSel {
										if idx != info.Index {
											next = append(next, idx)
										}
									}
								}
								v.setWatchedDisplays(next, mode, offsets)
							})
						}
					})
				})

				// Arrangement, Size, and Allow gaps (when 2+ displays are active).
				if len(activeSel) >= 2 {
					m3Card(mc, "mob-arr-layout-card").Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(L.ProfileEditorArrange()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Grow(1))
							if mode == layoutCustom {
								m3StatusChip(mc, "mob-arr-custom-badge", L.ViewerLayoutCustom(), mc.Primary, false)
							}
						})
						presets := []struct {
							key, label string
						}{
							{layoutHost, L.ViewerLayoutHost()},
							{layoutHorizontal, L.ViewerLayoutHorizontal()},
							{layoutVertical, L.ViewerLayoutVertical()},
							{layoutGrid, L.ViewerLayoutGrid()},
						}
						ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
							for _, pr := range presets {
								pr := pr
								var btn ui.Element
								if mode == pr.key {
									btn = m3TonalButton(mc, "mob-arr-mode-"+pr.key, pr.label+" ✓", false)
								} else {
									btn = m3OutlinedButton(mc, "mob-arr-mode-"+pr.key, pr.label, mc.OnSurfaceVariant, false)
								}
								btn.Style(style.Height(40)).OnClick(func() {
									v.setWatchedDisplays(activeSel, pr.key, nil)
								})
							}
						})

						ui.Text(L.ViewerLayoutSize()).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(mc.OnSurface), style.Margin(4, 0, 0, 0))
						szOpts := []struct {
							key, label string
						}{
							{sizeOriginal, L.ViewerSizeOriginal()},
							{sizeSameHeight, L.ViewerSizeHeight()},
							{sizeSameWidth, L.ViewerSizeWidth()},
						}
						ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
							for _, sz := range szOpts {
								sz := sz
								var btn ui.Element
								if sizeMode == sz.key {
									btn = m3TonalButton(mc, "mob-arr-sz-"+sz.key, sz.label+" ✓", false)
								} else {
									btn = m3OutlinedButton(mc, "mob-arr-sz-"+sz.key, sz.label, mc.OnSurfaceVariant, false)
								}
								btn.Style(style.Height(40)).OnClick(func() {
									v.setLayoutSize(sz.key)
								})
							}
						})

						ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)), style.Margin(4, 0))
						ui.Row().Style(style.Width(style.Fill), style.MinHeight(46), style.Align(style.Center), style.Gap(8)).Children(func() {
							ui.Text(L.ViewerAllowGaps()).Style(style.Grow(1), style.FontSize(14), style.TextColor(mc.OnSurface))
							m3Switch("mob-arr-gaps", allowGap, L.ViewerAllowGaps(), func(on bool) {
								v.setAllowGap(on)
							})
						})
					})
				}

				// Footer actions: Reset + Save current layout as profile.
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
					m3OutlinedButton(mc, "mob-arrange-reset", L.ViewerLayoutReset(), mc.OnSurface, false).Style(style.Grow(1)).OnClick(func() {
						v.resetToHostLayout()
					})
					if len(d.List) >= minProfileDisplays {
						m3TonalButton(mc, "mob-arrange-save-prof", L.ProfilesSaveCurrent(), false).Style(style.Grow(1)).OnClick(func() {
							draft := a.buildProfileFromDevice(v.device, d)
							a.openMobileProfileEditor(draft, true)
						})
					}
				})
			})
		})
	}

	if landscape {
		ui.Row().Key("mob-arr-split").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			previewPanel()
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
			controlsScroll()
		})
		return
	}
	previewPanel()
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
	controlsScroll()
}

// ---- Android Full-Screen Single-Pane Profile Editor Overlay -----------------

// mobileProfileEditorOverlay renders Android's in-app single-pane Profile
// Editor as a full-screen Material 3 dialog with sticky top bar, pinned
// interactive drag preview canvas (outside ScrollView so touch drags never
// compete with scrolling), and permanently mounted scrollable controls.
func (a *App) mobileProfileEditorOverlay() {
	ms := a.mobile
	ms.ensureSigs()
	c := ui.Current()
	safe := c.SafeArea()
	winSz := c.Size()

	ui.Show(ms.profEditSig, func() {
		ed := ms.profEdit
		if ed == nil {
			return
		}
		ed.ensureSigs()
		ui.Overlay(func() {
			type peMode struct {
				dark      bool
				landscape bool
			}
			ui.DynamicOn(func() peMode {
				sz := winSz.Get()
				return peMode{
					dark:      c.Theme().Dark,
					landscape: sz.Width >= 640 && sz.Height < 580,
				}
			}, func(mode peMode) {
				mc := a.mobilePaletteForDark(mode.dark)
				ui.Column().Key("mob-pe-overlay").Style(
					style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
					style.Background(mc.Surface),
					style.Padding(func() style.Edges {
						sa := safe.Get()
						return style.Edges{Top: sa.Top, Right: sa.Right, Bottom: sa.Bottom, Left: sa.Left}
					}),
				).Modal().OverlayShortcut(0, ui.KeyEscape, a.closeMobileProfileEditor).Role(ui.RoleDialog).Label(L.SettingsDisplayProfiles()).Children(func() {
					// Sticky top bar: Cancel · Title · Done.
					ui.Row().Key("mob-pe-topbar").Style(
						style.Width(style.Fill), style.Height(mobileTopBarH),
						style.Padding(0, 12, 0, 6), style.Gap(8), style.Align(style.Center),
						style.NoShrink(true), style.Background(mc.Surface),
					).Children(func() {
						m3IconButton("mob-pe-cancel", mobBackIcon, L.ActionCancel(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.closeMobileProfileEditor()
						})
						ui.Dynamic(func() {
							ed.rev.Get()
							ed.mu.Lock()
							nm := ed.draft.Name
							ed.mu.Unlock()
							ui.Text(L.ProfileEditorTitle(nm)).Style(
								style.FontSize(18), style.FontWeight(600), style.TextColor(mc.OnSurface),
								style.SingleLine(true), style.Grow(1), style.MinWidth(0),
							)
						})
						ui.Dynamic(func() {
							ed.rev.Get()
							ed.mu.Lock()
							st := profileDraftCheck(&ed.draft)
							ed.mu.Unlock()
							m3FilledButton(mc, "mob-pe-done", L.RoutesDone(), !st.valid).Style(style.Height(40), style.Padding(0, 16)).OnClick(func() {
								ed.save()
							})
						})
					})
					ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))

					ed.mobileEditorLayout(mc, mode.landscape)
				})
			})
		})
	})
}

// mobileEditorLayout lays out the pinned interactive drag canvas alongside or
// above the permanently mounted scrollable settings in Android's Profile Editor.
func (ed *mobileProfileEditor) mobileEditorLayout(mc mobileColors, landscape bool) {
	canvasPanel := func() {
		cardAttrs := []style.Attr{
			style.Padding(10, 16), style.Gap(6),
			style.Background(mc.SurfaceLow),
		}
		if landscape {
			cardAttrs = append(cardAttrs, style.Grow(1), style.Basis(0), style.Height(style.Fill))
		} else {
			cardAttrs = append(cardAttrs, style.Width(style.Fill), style.NoShrink(true))
		}
		ui.Column().Key("mob-pe-canvas-panel").Style(cardAttrs...).Children(func() {
			ui.Text(L.ViewerArrangeHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
			boxAttrs := []style.Attr{
				style.Width(style.Fill),
				style.Radius(mobileTileRadius), style.Background(mc.Surface),
				style.BorderWidth(1), style.BorderColor(mc.OutlineVariant),
				style.Overflow(style.Clip),
			}
			if landscape {
				boxAttrs = append(boxAttrs, style.Grow(1), style.MinHeight(150))
			} else {
				boxAttrs = append(boxAttrs, style.Height(mobileProfileCanvasH))
			}
			canvas := ui.Box().Key("mob-pe-canvas").Style(boxAttrs...)
			canvasSz := canvas.Size()
			layoutFor := func(sz ui.Size) (draft DisplayProfile, pane ProfilePane, virt, tiles []DisplayRect, scale float32, dragIdx int) {
				ed.mu.Lock()
				draft = cloneProfile(ed.draft)
				dragIdx = ed.dragIdx
				ed.mu.Unlock()
				if draft.Main == nil || draft.Main.Pane == nil {
					return
				}
				pane = *draft.Main.Pane
				virt = computeProfilePaneLayout(draft.Displays, nil, draft.Mismatch, pane, draft.AllowGap)
				vw, vh := unionDisplayRects(virt)
				tiles, _ = fitDisplayLayout(virt, ui.Rect{W: sz.Width, H: sz.Height}, 12, false)
				scale = 1
				if vw > 0 && vh > 0 && sz.Width > 24 && sz.Height > 24 {
					scale = min((sz.Width-24)/vw, (sz.Height-24)/vh)
				}
				return
			}

			canvas.OnPointer(func(ev ui.PointerEvent) {
				sz := canvasSz.Peek()
				draft, pane, virt, tiles, scale, _ := layoutFor(sz)
				if len(pane.Displays) < 2 || scale <= 0 {
					return
				}
				switch ev.Kind {
				case ui.PointerPress:
					if idx, _, _, hit := hitTestDisplayLayout(tiles, ev.X, ev.Y); hit {
						orig := make(map[int][2]float32, len(virt))
						var tStart [2]float32
						for _, r := range virt {
							orig[r.Index] = [2]float32{r.X, r.Y}
							if r.Index == idx {
								tStart = [2]float32{r.X, r.Y}
							}
						}
						ed.mu.Lock()
						ed.selDisp = idx
						ed.dragIdx = idx
						ed.dragStart = ui.Point{X: ev.X, Y: ev.Y}
						ed.tileStart = tStart
						ed.dragOrig = orig
						ed.dragScale = scale
						ed.mu.Unlock()
						ed.bumpDrag()
					}
				case ui.PointerMove:
					ed.mu.Lock()
					di := ed.dragIdx
					ds := ed.dragStart
					ts := ed.tileStart
					dScale := ed.dragScale
					orig := make(map[int][2]float32, len(ed.dragOrig))
					for k, val := range ed.dragOrig {
						orig[k] = val
					}
					ed.mu.Unlock()
					if di < 0 {
						return
					}
					if dScale <= 0 {
						dScale = scale
					}
					nx := ts[0] + (ev.X-ds.X)/dScale
					ny := ts[1] + (ev.Y-ds.Y)/dScale
					probe := cloneProfilePane(pane)
					probe.Arrange = profileArrangeCustom
					probe.Offsets = orig
					curVirt := computeProfilePaneLayout(draft.Displays, nil, draft.Mismatch, probe, true)
					snap := float32(16) / dScale
					sx, sy := snapCustomTileWith(curVirt, di, nx, ny, snap, draft.AllowGap)
					orig[di] = [2]float32{sx, sy}
					probe.Offsets = orig
					norm := computeProfilePaneLayout(draft.Displays, nil, draft.Mismatch, probe, draft.AllowGap)
					normMap := make(map[int][2]float32, len(norm))
					for _, r := range norm {
						normMap[r.Index] = [2]float32{r.X, r.Y}
					}
					ed.mu.Lock()
					if ed.draft.Main != nil && ed.draft.Main.Pane != nil {
						ed.draft.Main.Pane.Arrange = profileArrangeCustom
						ed.draft.Main.Pane.Offsets = normMap
					}
					ed.mu.Unlock()
					ed.bumpDrag()
				case ui.PointerRelease, ui.PointerCancel:
					ed.mu.Lock()
					was := ed.dragIdx >= 0
					ed.dragIdx = -1
					ed.dragOrig = nil
					ed.mu.Unlock()
					if was {
						ed.bumpDrag()
						ed.bump()
					}
				}
			})

			canvas.Children(func() {
				ui.Dynamic(func() {
					ed.rev.Get()
					ed.dragRev.Get()
					draft, _, _, tiles, _, dragIdx := layoutFor(canvasSz.Get())
					for _, tile := range tiles {
						d := draft.Displays[tile.Index]
						bg := mc.SurfaceHigh
						border := mc.Primary
						var bw float32 = 1.5
						if tile.Index == dragIdx {
							bg = mc.PrimaryContainer
							bw = 2
						}
						ui.Column().Key("mob-pe-tile-"+strconv.Itoa(tile.Index)).Style(
							style.Position(style.Absolute),
							style.Left(tile.X), style.Top(tile.Y),
							style.Width(max(tile.W-2, 28)), style.Height(max(tile.H-2, 28)),
							style.Radius(6), style.Background(bg),
							style.BorderWidth(bw), style.BorderColor(border),
							style.Align(style.Center), style.Justify(style.Center), style.Gap(1),
						).PassThrough(true).Children(func() {
							ui.Text(strconv.Itoa(tile.Index+1)).Style(style.FontSize(16), style.FontWeight(700), style.TextColor(mc.OnSurface))
							if tile.W >= 62 && tile.H >= 42 {
								ui.Textf("%d×%d", d.W, d.H).Style(style.FontSize(10), style.TextColor(mc.OnSurfaceVariant))
							}
						})
					}
				})
			})
		})
	}

	controlsScroll := func() {
		scrollAttrs := []style.Attr{
			style.Grow(1), style.Basis(0), style.MinHeight(0),
			style.Padding(12, 16, 28, 16), style.Gap(14),
		}
		if landscape {
			scrollAttrs = append(scrollAttrs, style.MinWidth(0), style.Height(style.Fill))
		} else {
			scrollAttrs = append(scrollAttrs, style.Width(style.Fill))
		}
		ui.ScrollView().Key("mob-pe-scroll").Style(scrollAttrs...).Children(func() {
			ed.mobileBodyView(mc)
		})
	}

	if landscape {
		ui.Row().Key("mob-pe-split").Style(style.Grow(1), style.Basis(0), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			canvasPanel()
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(mc.OutlineVariant.Alpha(0.35)))
			controlsScroll()
		})
		return
	}
	canvasPanel()
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
	controlsScroll()
}

// mobileBodyView builds the scrollable body of Android's single-pane Profile
// Editor: profile name, reference displays + W×H/Rotate/Scale/Reset, mismatch
// policy, interactive canvas preview, arrangement/size presets, and Advanced
// allow-gaps switch.
func (ed *mobileProfileEditor) mobileBodyView(mc mobileColors) {
	ed.mu.Lock()
	initName := ed.draft.Name
	ed.mu.Unlock()
	nameSig := ui.NewSignal(initName)

	// 1. Profile Name.
	m3Card(mc, "mob-pe-name-card").Children(func() {
		ui.Text(L.ProfilesName()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
		ui.TextInput(nameSig).Placeholder(L.ProfilesNamePlaceholder()).Key("mob-pe-name").Style(style.Width(style.Fill)).OnChange(func() {
			ed.mu.Lock()
			ed.draft.Name = nameSig.Peek()
			ed.mu.Unlock()
			ed.bump()
		})
	})

	// 2. Reference displays card.
	m3Card(mc, "mob-pe-ref-card").Children(func() {
		ui.Text(L.ProfileEditorRefHeading()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))
		ui.Text(L.ProfileEditorRefNote()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))

		// Selectable reference display tiles.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			disps := slices.Clone(ed.draft.Displays)
			sel := ed.selDisp
			ed.mu.Unlock()

			ui.Row().Key("mob-pe-ref-strip").Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
				for i, d := range disps {
					i, d := i, d
					isSel := i == sel
					bg := mc.Surface
					border := mc.OutlineVariant
					var bw float32 = 1.5
					if isSel {
						bg = mc.PrimaryContainer
						border = mc.Primary
						bw = 2
					}
					tile := ui.ButtonBase().Key("mob-pe-ref-"+strconv.Itoa(i)).Style(
						style.MinWidth(84), style.Height(mobileProfileRefTileH), style.Padding(8, 12),
						style.Radius(12), style.Background(bg),
						style.BorderWidth(bw), style.BorderColor(border),
						style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip),
					).Label(L.ProfileEditorSelected(strconv.Itoa(i + 1)))
					mobile.Ink(tile)
					tile.Children(func() {
						ui.Column().Style(style.Align(style.Center), style.Gap(2)).Children(func() {
							ui.Text(strconv.Itoa(i+1)).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(mc.OnSurface))
							ui.Textf("%d×%d", d.W, d.H).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant))
						})
					})
					tile.OnClick(func() {
						ed.mu.Lock()
						ed.selDisp = i
						ed.mu.Unlock()
						ed.bump()
					})
				}
			})
		})

		// Selected display inspector keyed only on (selDisp, refResetGen) so typing W/H keeps focus.
		ui.DynamicOn(func() [2]uint64 {
			ed.rev.Get()
			ed.mu.Lock()
			idx := ed.selDisp
			if idx < 0 || idx >= len(ed.draft.Displays) {
				idx = 0
			}
			gen := ed.refResetGen
			ed.mu.Unlock()
			return [2]uint64{uint64(idx), gen}
		}, func(key [2]uint64) {
			idx := int(key[0])
			ed.mu.Lock()
			if idx < 0 || idx >= len(ed.draft.Displays) {
				idx = 0
			}
			d := ed.draft.Displays[idx]
			n := len(ed.draft.Displays)
			ed.mu.Unlock()

			wSig := ui.NewSignal(strconv.Itoa(d.W))
			hSig := ui.NewSignal(strconv.Itoa(d.H))
			scSig := ui.NewSignal(float64(normalizeRefScale(d.Scale)))

			ui.Column().Key("mob-pe-inspect-"+strconv.Itoa(idx)).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
				ui.Text(L.ProfileEditorSelected(strconv.Itoa(idx+1))).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurface))
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(L.ProfileEditorWidth()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					ui.TextInput(wSig).Key("mob-pe-w").Style(style.Grow(1), style.MinWidth(72)).OnChange(func() {
						if v, err := strconv.Atoi(strings.TrimSpace(wSig.Peek())); err == nil && v >= profileRefMinW && v <= profileRefMaxW {
							ed.mu.Lock()
							if idx < len(ed.draft.Displays) {
								ed.draft.Displays[idx].W = v
							}
							ed.mu.Unlock()
							ed.bump()
						}
					})
					ui.Text("×").Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))
					ui.Text(L.ProfileEditorHeight()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
					ui.TextInput(hSig).Key("mob-pe-h").Style(style.Grow(1), style.MinWidth(72)).OnChange(func() {
						if v, err := strconv.Atoi(strings.TrimSpace(hSig.Peek())); err == nil && v >= profileRefMinH && v <= profileRefMaxH {
							ed.mu.Lock()
							if idx < len(ed.draft.Displays) {
								ed.draft.Displays[idx].H = v
							}
							ed.mu.Unlock()
							ed.bump()
						}
					})
					m3OutlinedButton(mc, "mob-pe-rotate", L.ProfileEditorRotate(), mc.OnSurface, false).Style(style.Height(40), style.Padding(0, 12)).OnClick(func() {
						ed.mu.Lock()
						if idx < len(ed.draft.Displays) {
							cur := ed.draft.Displays[idx]
							ed.draft.Displays[idx].W, ed.draft.Displays[idx].H = cur.H, cur.W
							ed.refResetGen++
						}
						ed.mu.Unlock()
						ed.bump()
					})
				})

				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(L.ViewerScale()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.Grow(1))
					ui.Text(func() string {
						return fmt.Sprintf("%d%%", int(math.Round(scSig.Get()*100)))
					}).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant), style.FontFeatures("tnum"))
					m3OutlinedButton(mc, "mob-pe-scale-reset", L.ProfileEditorScaleReset(), mc.OnSurface, false).Style(style.Height(34), style.Padding(0, 10)).OnClick(func() {
						scSig.Set(1.0)
						ed.mu.Lock()
						if idx < len(ed.draft.Displays) {
							ed.draft.Displays[idx].Scale = 1
							ed.refResetGen++
						}
						ed.mu.Unlock()
						ed.bump()
					})
				})
				ui.StepSlider(scSig, 0.5, 2.0, 0.05).Key("mob-pe-scale-slider").Style(style.Width(style.Fill)).OnChange(func() {
					ed.mu.Lock()
					if idx < len(ed.draft.Displays) {
						ed.draft.Displays[idx].Scale = normalizeRefScale(float32(scSig.Peek()))
					}
					ed.mu.Unlock()
					ed.bump()
				})

				// Reset sizes to a remembered device or 1080p.
				ui.Text(L.ProfileEditorResetSizes()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				var sources []referenceSizeSource
				if ed.app != nil {
					sources = ed.app.referenceSizeSources(n)
				} else {
					sources = []referenceSizeSource{{key: "1080p", label: L.ProfilesRef1080p(), displays: defaultDisplayRefs(n)}}
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
					for i, src := range sources {
						src := src
						m3OutlinedButton(mc, "mob-pe-reset-"+strconv.Itoa(i), src.label, mc.OnSurfaceVariant, false).Style(style.Height(38)).OnClick(func() {
							ed.mu.Lock()
							if len(src.displays) == len(ed.draft.Displays) {
								ed.draft.Displays = slices.Clone(src.displays)
								ed.refResetGen++
							}
							ed.mu.Unlock()
							ed.bump()
						})
					}
				})
			})
		})

		// Mismatch policy chips.
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)), style.Margin(4, 0))
		ui.Text(L.ProfileEditorMismatch()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurface))
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			mis := ed.draft.Mismatch
			ed.mu.Unlock()
			if mis == "" {
				mis = mismatchScale
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
				for _, opt := range []struct{ key, label string }{
					{mismatchScale, L.ProfileEditorMismatchScale()},
					{mismatchFit, L.ProfileEditorMismatchFit()},
				} {
					opt := opt
					var btn ui.Element
					if mis == opt.key {
						btn = m3TonalButton(mc, "mob-pe-mis-"+opt.key, opt.label+" ✓", false)
					} else {
						btn = m3OutlinedButton(mc, "mob-pe-mis-"+opt.key, opt.label, mc.OnSurfaceVariant, false)
					}
					btn.Style(style.Height(40)).OnClick(func() {
						ed.mu.Lock()
						ed.draft.Mismatch = opt.key
						ed.mu.Unlock()
						ed.bump()
					})
				}
			})
		})
	})

	// 3. Arrange preset, Size mode, and Advanced Allow gaps (preview is pinned above/beside).
	m3Card(mc, "mob-pe-canvas-card").Children(func() {
		ui.Text(L.ProfileEditorArrange()).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(mc.OnSurface))

		// Arrange preset & Size mode chips + Advanced Allow gaps.
		ui.Dynamic(func() {
			ed.rev.Get()
			ed.mu.Lock()
			var curArr, curSz string
			if ed.draft.Main != nil && ed.draft.Main.Pane != nil {
				curArr, _ = normalizeProfileArrange(ed.draft.Main.Pane.Arrange)
				curSz = normalizeSizeMode(ed.draft.Main.Pane.Size)
			}
			allowGap := ed.draft.AllowGap
			advOpen := ed.advOpen
			ed.mu.Unlock()

			arrOpts := []struct{ key, label string }{
				{profileArrangeRow, L.ViewerLayoutHorizontal()},
				{profileArrangeColumn, L.ViewerLayoutVertical()},
				{profileArrangeGrid, L.ViewerLayoutGrid()},
				{profileArrangeHost, L.ViewerLayoutHost()},
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for _, opt := range arrOpts {
					opt := opt
					var btn ui.Element
					if curArr == opt.key {
						btn = m3TonalButton(mc, "mob-pe-arr-"+opt.key, opt.label+" ✓", false)
					} else {
						btn = m3OutlinedButton(mc, "mob-pe-arr-"+opt.key, opt.label, mc.OnSurfaceVariant, false)
					}
					btn.Style(style.Height(40)).OnClick(func() {
						ed.mu.Lock()
						if ed.draft.Main != nil && ed.draft.Main.Pane != nil {
							ed.draft.Main.Pane.Arrange = opt.key
							ed.draft.Main.Pane.Offsets = nil
						}
						ed.mu.Unlock()
						ed.bump()
					})
				}
				if curArr == profileArrangeCustom {
					m3StatusChip(mc, "mob-pe-arr-custom", L.ViewerLayoutCustom(), mc.Primary, false)
				}
			})

			ui.Text(L.ViewerLayoutSize()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurface))
			szOpts := []struct{ key, label string }{
				{sizeOriginal, L.ViewerSizeOriginal()},
				{sizeSameHeight, L.ViewerSizeHeight()},
				{sizeSameWidth, L.ViewerSizeWidth()},
			}
			ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
				for _, opt := range szOpts {
					opt := opt
					var btn ui.Element
					if curSz == opt.key {
						btn = m3TonalButton(mc, "mob-pe-sz-"+opt.key, opt.label+" ✓", false)
					} else {
						btn = m3OutlinedButton(mc, "mob-pe-sz-"+opt.key, opt.label, mc.OnSurfaceVariant, false)
					}
					btn.Style(style.Height(40)).OnClick(func() {
						ed.mu.Lock()
						if ed.draft.Main != nil && ed.draft.Main.Pane != nil {
							ed.draft.Main.Pane.Size = opt.key
						}
						ed.mu.Unlock()
						ed.bump()
					})
				}
			})

			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)), style.Margin(4, 0))
			arrow := "▸ "
			if advOpen {
				arrow = "▾ "
			}
			m3OutlinedButton(mc, "mob-pe-adv-toggle", arrow+L.ProfileEditorAdvanced(), mc.OnSurfaceVariant, false).Style(style.Height(38)).OnClick(func() {
				ed.mu.Lock()
				ed.advOpen = !ed.advOpen
				ed.mu.Unlock()
				ed.bump()
			})
			if advOpen {
				ui.Row().Key("mob-pe-adv-body").Style(style.Width(style.Fill), style.MinHeight(46), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(L.ProfileEditorAllowGaps()).Style(style.Grow(1), style.FontSize(13), style.TextColor(mc.OnSurface))
					m3Switch("mob-pe-allow-gaps", allowGap, L.ProfileEditorAllowGaps(), func(on bool) {
						ed.mu.Lock()
						ed.draft.AllowGap = on
						ed.mu.Unlock()
						ed.bump()
					})
				})
			}
		})
	})
}
