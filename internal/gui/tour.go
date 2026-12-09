package gui

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	L "github.com/YuanZhe-99/Kyokai/locales"
)

// tourStep is a step of the first-run tour (doc/en-us/gui.md, "First
// run"). Its layout and drawn illustrations follow EasyTier MyGo's tour;
// its steps are Kyokai's own.
type tourStep int

const (
	tourWelcome tourStep = iota
	tourNetwork          // join a network: through the server or direct
	tourConnect          // connect to a device: what Open as opens
	tourLetIn            // this Device ID and password; with a password or asking
	tourAI               // AI on this computer
	tourPrivacy          // macOS only: the privacy permissions
	tourAway             // when nobody is at this computer: the run modes
	tourAwake            // sleep takes it offline; Windows needs a display
	tourReady            // what was chosen; finishing switches the run mode if needed
)

// tourSteps are the tour's steps on a system: the privacy permissions only
// on macOS.
func tourSteps(goos string) []tourStep {
	steps := []tourStep{tourWelcome, tourNetwork, tourConnect, tourLetIn, tourAI}
	if goos == "darwin" {
		steps = append(steps, tourPrivacy)
	}
	return append(steps, tourAway, tourAwake, tourReady)
}

// The tour's states in gui.json (Prefs.Tour).
const (
	tourPending = "pending" // a fresh profile, until the tour is finished or skipped
	tourDone    = "done"
)

// Layout of the tour.
const (
	tourArtW    float32 = 340  // the illustration's column
	tourArtPad  float32 = 16   // around the illustration in it
	tourBodyW   float32 = 540  // the step's column, at most
	tourPadX    float32 = 44   // the steps' side margins
	tourTopH    float32 = 60   // the row of dots, language and Skip
	tourFootH   float32 = 72   // the row of Back and Continue
	tourDot     float32 = 6    // a step's dot
	tourDotOn   float32 = 20   // the current step's dot
	tourIcon    float32 = 56   // the app's mark on the welcome
	tourTitle   float32 = 26   // a step's title
	tourLead    float32 = 15   // the welcome's sentence
	tourSlide   float32 = 28   // how far a step slides in
	tourSkipW   float32 = 320  // the card Skip opens
	tourMark    float32 = 20   // a fact's round mark
	tourLangW   float32 = 170  // the language picker
	tourSheetW  float32 = 1040 // the tour over the window (from Settings), at most
	tourSheetH  float32 = 680
	tourSheetMW float32 = 720 // and at least
	tourSheetMH float32 = 520
)

// tourPopIn is how the ready step's check appears.
var tourPopIn = ui.CubicBezier(0.3, 1.6, 0.5, 1)

// tour is the tour's state while it shows (App.tour, under App.mu).
type tour struct {
	at      int  // the step shown, in tourSteps(artPlatform)
	dir     int  // the last move: 1 forward, -1 back
	mode    int  // the run mode looked at (modeUser…)
	direct  bool // the network step shows direct connections
	kind    int  // the connect step's Open as choice (openAs)
	ask     bool // letting others in shows a device without a password
	openAI  bool // finishing opens AI providers
	replay  bool // opened from Settings: closing it changes nothing
	askSkip bool // Skip asks before it skips
	failure string
}

// step is the step tr shows.
func (tr tour) step() tourStep { return tourSteps(artPlatform)[tr.at] }

// freshProfile reports whether stateDir holds nothing of an earlier run: no
// gui.json, no store of the engine, no marker of one moved to the helper.
// Only such a profile gets the tour, so that an update never shows it.
func freshProfile(stateDir string) bool {
	for _, name := range append([]string{"gui.json", "moved.json"}, userSetFiles...) {
		if _, err := os.Stat(filepath.Join(stateDir, name)); err == nil {
			return false
		}
	}
	return true
}

// tourEdit changes the tour's state, if it still shows.
func (a *App) tourEdit(fn func(tr *tour)) {
	a.mu.Lock()
	if a.tour != nil {
		fn(a.tour)
	}
	a.mu.Unlock()
	a.bumpUI()
}

// openTour shows the tour again over the window, from Settings › General,
// the run mode in use looked at first.
func (a *App) openTour() {
	cur := a.currentMode()
	a.mu.Lock()
	a.settingsOpen, a.settingsFocus = false, settingsFocus{}
	a.tour = &tour{replay: true, mode: cur}
	a.mu.Unlock()
	a.bumpUI()
}

// closeTour closes the tour shown again and goes back to Settings.
func (a *App) closeTour() {
	a.mu.Lock()
	a.tour = nil
	a.mu.Unlock()
	a.openSettings(pageGeneral)
}

// leaveTour closes the tour shown again for a page of Settings.
func (a *App) leaveTour(p page) {
	a.mu.Lock()
	a.tour = nil
	a.mu.Unlock()
	a.openSettings(p)
}

// endTour ends the first run: the tour is done and Home shows, AI
// providers over it when the person asked.
// Side effects: writes gui.json.
func (a *App) endTour(openAI bool) {
	a.mu.Lock()
	a.tour = nil
	p := a.prefs
	a.mu.Unlock()
	p.Tour = tourDone
	a.setPrefs(p)
	if openAI {
		a.openSettings(pageAI)
	}
}

// finishTour applies the run mode chosen, when it is not the one in use
// (one administrator prompt to install the helper), then ends the tour. A
// failure stays beside Finish until the next try.
func (a *App) finishTour() {
	cur := a.currentMode()
	a.mu.Lock()
	tr := *a.tour
	a.mu.Unlock()
	if tr.mode == cur {
		a.endTour(tr.openAI)
		return
	}
	a.update(func() {
		a.busy["mode"] = true
		if a.tour != nil {
			a.tour.failure = ""
		}
	})
	go func() {
		err := a.doSwitch(cur, tr.mode)
		a.update(func() {
			delete(a.busy, "mode")
			if err != nil {
				if a.tour != nil {
					a.tour.failure = err.Error()
				}
				return
			}
			a.setToast(L.RunModeChanged(), false)
		})
		if err == nil {
			a.later(func() { a.endTour(tr.openAI) })
		}
	}()
}

// tourShell is the main window during the first run: no sidebar; the
// step's illustration on the window's material (the traffic lights over
// it on macOS), and beside it a pane with the step, the cards that need
// the person above it.
func (a *App) tourShell(vw *viewerWindow) {
	c := ui.Current()
	tb := c.TitleBar()
	ui.Row().Key("tour-shell").Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Stretch)).Children(func() {
		ui.Column().Key("tour-art-col").Style(
			style.Width(tourArtW), style.NoShrink(true), style.Height(style.Fill),
			style.Padding(func() style.Edges { return style.Edges{Top: railTopSpacerH(tb.Get())} }),
		).DragWindow().Children(func() {
			a.tourArt()
		})
		ui.Column().Key("tour-main").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.Padding(paneMargin, paneMargin, paneMargin, 0)).Children(func() {
			// The illustration is on the left, as the sidebar is beside the panes.
			a.bannersView()
			ui.Column().Key("tour-pane").Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Radius(paneCorner(runtime.GOOS)), style.Overflow(style.Clip), style.Background(style.Palette.
				Background), style.BorderWidth(1), style.BorderColor(style.Palette.
				Border), style.Shadow(style.BoxShadow{X: 0, Y: 6, Blur: 18, Spread: 0, Color: paneShadow})).Children(func() {
				a.tourBody(vw.win)
				a.toastView()
			})
		})
	})
}

// tourSheet is the tour shown again from Settings: a sheet over the window
// dimmed, as Settings is. Escape, a click outside or Close goes back to
// Settings; nothing changes unless its last step switches the run mode.
func (a *App) tourSheet(win *mygo.Window) {
	a.ensureSigs()
	c := ui.Current()
	size := c.Size()
	open := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.tour != nil && a.tour.replay
	}, a.uiRev)
	ui.Watch(open.Get, func(on, prev bool) {
		if prev && !on {
			a.mu.Lock()
			was := a.tour != nil && a.tour.replay
			a.mu.Unlock()
			if was {
				a.closeTour()
			}
		}
	})
	ui.DialogBase(open, func(back, panel ui.Element) {
		back.Style(style.Background(sheetScrim), style.Padding(sheetTop, sheetX, sheetBottom, sheetX))
		panel.Style(
			style.Radius(paneRadius), style.Background(style.Palette.Background),
			style.Shadow(style.BoxShadow{X: 0, Y: 10, Blur: 30, Spread: 0, Color: sheetShadow}),
			style.Overflow(style.Clip),
		)
		ui.Row().Key("tour-sheet").Style(
			style.Align(style.Stretch),
			style.Dynamic(func() style.Attr {
				sz := size.Get()
				return style.Of(
					style.Width(min(max(sz.Width-2*sheetX, tourSheetMW), tourSheetW)),
					style.Height(min(max(sz.Height-sheetTop-sheetBottom, tourSheetMH), tourSheetH)),
				)
			}),
		).Children(func() {
			ui.Column().Key("tour-art-col").Style(style.Width(tourArtW), style.NoShrink(true), style.Height(style.Fill), style.Background(style.Palette.Surface)).Children(func() { a.tourArt() })
			ui.Column().Key("tour-main").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.Height(style.Fill)).Children(func() { a.tourBody(nil) })
		})
	})
	if ownWindowButtons {
		ui.Show(open.Get, func() {
			ui.Overlay(func() {
				ui.Row().Key("tour-win").Style(style.Position(style.Absolute), style.Top(paneMargin+(paneHeaderH-winButtonH)/2), style.Right(2*paneMargin), style.Gap(4)).Children(func() {
					windowButtons("tour-win", win, true)
				})
			})
		})
	}
}

// tourBody is the step beside its illustration: the dots of the steps,
// the language and Skip (Close when shown again; the window's buttons on
// Windows in the first run), the step, then Back and Continue.
// Inputs: win is the main window during the first run, nil in the sheet.
func (a *App) tourBody(win *mygo.Window) {
	a.ensureSigs()
	steps := tourSteps(artPlatform)
	readTour := func() (tr tour, cur int, busy, ok bool) {
		a.uiRev.Get()
		a.statusRev.Get()
		cur = a.currentMode()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour == nil {
			return tour{}, cur, false, false
		}
		return *a.tour, cur, a.busy["mode"], true
	}
	move := func(by int) {
		a.tourEdit(func(tr *tour) {
			tr.at = max(0, min(tr.at+by, len(steps)-1))
			tr.dir, tr.askSkip = by, false
		})
	}
	ui.Row().Key("tour-top").Style(style.Height(tourTopH), style.NoShrink(true), style.Width(style.Fill), style.Padding(0, 12, 0, tourPadX), style.Gap(12), style.Align(style.Center)).Children(func() {
		tourDots(len(steps), func() int {
			tr, _, _, _ := readTour()
			return tr.at
		})
		ui.Box().Style(style.Grow(1), style.Height(style.Fill)).DragWindow()
		a.languageSelect("tour-lang", tourLangW)
		ui.Dynamic(func() {
			tr, _, busy, ok := readTour()
			if !ok {
				return
			}
			last := tr.at == len(steps)-1
			switch {
			case tr.replay:
				ui.Button(L.ActionClose()).Key("tour-close").OnClick(func() {
					a.closeTour()
				})
			case !last:
				ui.Button(L.TourSkip()).Key("tour-skip").Disabled(busy).OnClick(func() {
					a.tourEdit(func(tr *tour) { tr.askSkip = !tr.askSkip })
				})
			}
		})
		if win != nil && ownWindowButtons {
			windowButtons("tour-win", win, false)
		}
	})
	ui.ScrollView().Key("tour-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Padding(8, tourPadX), style.Justify(style.Center), style.Overflow(style.ClipX)).Children(func() {
		stepIdx := func() int {
			tr, _, _, ok := readTour()
			if !ok {
				return -1
			}
			return tr.at
		}
		ui.DynamicOn(stepIdx, func(at int) {
			if at < 0 || at >= len(steps) {
				return
			}
			a.mu.Lock()
			var dir int
			if a.tour != nil {
				dir = a.tour.dir
			}
			a.mu.Unlock()
			step := steps[at]
			enterPos := style.X(tourSlide * float32(dir))
			if dir == 0 {
				enterPos = style.Y(10)
			}
			ui.Column().Key("tour-step-"+strconv.Itoa(int(step))).Style(
				style.Width(style.Fill), style.MaxWidth(tourBodyW),
				ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 320 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true, Pose: true}),
				style.Enter(style.Opacity(0), enterPos),
				style.Exit(style.Opacity(0), style.Scale(0.98)),
			).Children(func() { a.tourStepView(step) })
		})
	})
	ui.Row().Key("tour-foot").Style(style.Height(tourFootH), style.NoShrink(true), style.Width(style.Fill), style.Padding(0, tourPadX), style.Gap(10), style.Align(style.Center)).Children(func() {
		type footKey struct {
			ok, busy, last, replay, switchMode bool
			at                                 int
			failure                            string
		}
		ui.DynamicOn(func() footKey {
			tr, cur, busy, ok := readTour()
			if !ok {
				return footKey{}
			}
			last := tr.at == len(steps)-1
			return footKey{
				ok: true, busy: busy, last: last, replay: tr.replay,
				switchMode: last && !tr.replay && tr.mode != cur,
				at:         tr.at, failure: tr.failure,
			}
		}, func(fk footKey) {
			if !fk.ok {
				return
			}
			step := steps[fk.at]
			if fk.at > 0 {
				ui.Button(L.TourBack()).Key("tour-back").Disabled(fk.busy).OnClick(func() {
					move(-1)
				})
			}
			if fk.failure != "" && !fk.busy && fk.last {
				ui.Text(fk.failure).Style(style.FontSize(sizeSmall), toneTextColor(style.Palette.Danger), style.Grow(1), style.MinWidth(0))
			} else {
				ui.Box().Style(style.Grow(1))
			}
			if fk.busy {
				busyMark(L.RunModeSwitching(), busySize)
				ui.Text(L.RunModeSwitching()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			}
			label := L.TourNext()
			switch {
			case step == tourWelcome:
				label = L.TourStart()
			case fk.last && fk.replay:
				label = L.TourDone()
			case fk.switchMode:
				label = L.TourInstallFinish()
			case fk.last:
				label = L.TourFinish()
			}
			ui.PrimaryButton(label).Key("tour-next").Disabled(fk.busy).OnClick(func() {
				switch {
				case !fk.last:
					move(1)
				case fk.replay:
					a.closeTour()
				default:
					a.finishTour()
				}
			})
		})
	})
	ui.Show(func() bool {
		tr, _, _, ok := readTour()
		return ok && tr.askSkip && !tr.replay
	}, func() {
		a.tourSkipCard()
	})
}

// tourDots are the steps as dots, the current one long.
func tourDots(n int, at func() int) {
	ui.Row().Key("tour-dots").Style(style.Gap(5), style.Align(style.Center)).Label(func() string {
		return L.TourStepOf(strconv.Itoa(at()+1), strconv.Itoa(n))
	}).Children(func() {
		for i := range n {
			ui.Box().Key("tour-dot-"+strconv.Itoa(i)).Style(
				style.Width(func() float32 {
					if i == at() {
						return tourDotOn
					}
					return tourDot
				}),
				style.Height(tourDot),
				style.Radius(tourDot/2),
				style.Background(func() style.Color {
					cur := at()
					switch {
					case i == cur:
						return style.Palette.Text
					case i < cur:
						return style.Palette.TextMuted
					}
					return style.Palette.Border
				}),
				ui.Animate(&ui.Transition{Animation: ui.Snappy, Width: true, Colors: true}),
			)
		}
	})
}

// tourSkipCard asks before Skip: the first run then starts in No
// privileges, which needs no administrator.
func (a *App) tourSkipCard() {
	ui.Column().Key("tour-skip-card").Style(
		style.Position(style.Absolute), style.Top(tourTopH-4), style.Right(tourPadX-12), style.Width(tourSkipW),
		style.Padding(16), style.Gap(10), style.Radius(cardRadius), style.Background(style.Palette.Background),
		style.BorderWidth(1), style.BorderColor(style.Palette.Border),
		style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: sheetShadow.Alpha(0.4)}),
		ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true, Pose: true}),
		style.Enter(style.Opacity(0), style.Y(-6)),
		style.Exit(style.Opacity(0)),
	).Children(func() {
		ui.Text(L.TourSkipTitle()).Style(style.FontWeight(style.Bold))
		ui.Text(L.TourSkipBody()).Style(style.FontSize(sizeSmall+1), style.TextColor(style.Palette.TextMuted))
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Justify(style.End)).Children(func() {
			ui.Button(L.TourSkipKeep()).Key("tour-skip-keep").OnClick(func() {
				a.tourEdit(func(tr *tour) { tr.askSkip = false })
			})
			ui.PrimaryButton(L.TourSkip()).Key("tour-skip-go").OnClick(func() {
				a.endTour(false)
			})
		})
	})
}

// tourArt is the step's illustration (tourart.go), its values animated
// here as the step's choices change.
func (a *App) tourArt() {
	a.ensureSigs()
	c := ui.Current()
	// On the window's material the drawings' faces are the page's; on the
	// sheet's surface too.
	col := artColors{text: style.Palette.Text, muted: style.Palette.TextMuted, card: style.Palette.Background, edge: style.Palette.Border, surface: style.Palette.Surface,
		flow: style.Palette.Accent, accent: style.Palette.Accent, good: style.Palette.Success, warn: style.Palette.Warning}
	bool1 := func(b bool) float32 {
		if b {
			return 1
		}
		return 0
	}
	directAnim := ui.AnimateTo(func() float32 {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return bool1(a.tour != nil && a.tour.direct)
	}, ui.Smooth)
	askAnim := ui.AnimateTo(func() float32 {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return bool1(a.tour != nil && a.tour.ask)
	}, ui.Smooth)
	// Each run mode reaches one more of the screens than the one before.
	var reachAnim [3]*ui.Animated
	for i := range reachAnim {
		reachAnim[i] = ui.AnimateTo(func() float32 {
			a.uiRev.Get()
			a.mu.Lock()
			defer a.mu.Unlock()
			return bool1(a.tour != nil && a.tour.mode >= i)
		}, ui.Smooth)
	}
	stepFn := func() tourStep {
		a.uiRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour == nil {
			return tourWelcome
		}
		return a.tour.step()
	}
	box := ui.Box().Key("tour-art").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip))
	box.Children(func() {
		ui.DynamicOn(stepFn, func(step tourStep) {
			var popAnim *ui.Animated
			if step == tourReady {
				popAnim = ui.Keyframes([]ui.Keyframe{{Value: 0}, {At: 450 * time.Millisecond, Value: 1, Ease: tourPopIn}},
					ui.KeyframeOptions{Delay: 300 * time.Millisecond})
			}
			scene := ui.Box().Key("tour-art-"+strconv.Itoa(int(step))).Style(
				style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 300 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}),
				style.Enter(style.Opacity(0)),
				style.Exit(style.Opacity(0)),
			)
			ui.Effect(func() {
				a.uiRev.Get()
				a.statusRev.Get()
				directAnim.Get()
				askAnim.Get()
				for _, r := range reachAnim {
					r.Get()
				}
				if popAnim != nil {
					popAnim.Get()
				}
				scene.Repaint()
			})
			scene.Draw(func(p *ui.Painter, r ui.Rect) {
				cur := a.currentMode()
				a.mu.Lock()
				var tr tour
				if a.tour != nil {
					tr = *a.tour
				}
				var granted [4]bool
				device := ""
				if a.status != nil {
					device = groupDigits(a.status.DeviceID)
					if pm := a.status.Permissions; pm != nil {
						granted = [4]bool{pm.Screen, pm.Accessibility, pm.InputMonitoring, pm.Keychain}
					}
				}
				a.mu.Unlock()
				mode := tr.mode
				if tr.replay && step == tourReady {
					mode = cur // the ready step shows the run mode in use, as its rows do
				}
				var pop float32
				if popAnim != nil {
					pop = popAnim.Peek()
				}
				st := artState{
					step:    step,
					direct:  directAnim.Peek(),
					ask:     askAnim.Peek(),
					kind:    tr.kind,
					reach:   [3]float32{reachAnim[0].Peek(), reachAnim[1].Peek(), reachAnim[2].Peek()},
					granted: granted,
					pop:     pop,
					mode:    mode,
					device:  device,
					still:   c.Preferences().ReduceMotion,
				}
				drawArt(p, ui.Rect{X: r.X + tourArtPad, Y: r.Y + tourArtPad, W: r.W - 2*tourArtPad, H: r.H - 2*tourArtPad}, st, col)
			})
		})
	})
}

// tourHeading is a step's title and its sentence.
func tourHeading(title, body string) {
	ui.Text(title).Style(style.FontSize(tourTitle), style.FontWeight(style.Bold))
	ui.Text(body).Style(style.TextColor(style.Palette.TextMuted), style.Margin(10, 0, 0, 0))
}

// tourFact is a line with a mark: yes (1), no (-1) or a note (0).
func tourFact(kind int, text string) {
	icon, ink, face := navAbout, style.Palette.TextMuted, style.Palette.Surface
	switch kind {
	case 1:
		icon, ink, face = rowCheck, style.Palette.Success, style.Palette.Success.Alpha(0.14)
	case -1:
		icon, ink, face = paneClose, style.Palette.Danger, style.Palette.Danger.Alpha(0.14)
	}
	ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Start), style.Margin(10, 0, 0, 0)).Children(func() {
		ui.Box().Style(style.Width(tourMark), style.Height(tourMark), style.NoShrink(true), style.Radius(tourMark/2), style.Align(style.Center), style.Justify(style.Center), style.Background(face)).Children(func() {
			ui.Icon(icon).Style(style.Width(12), style.Height(12), toneTextColor(ink))
		})
		ui.Text(text).Style(style.Grow(1), style.MinWidth(0))
	})
}

// tourStepView is the content of a step.
func (a *App) tourStepView(step tourStep) {
	switch step {
	case tourWelcome:
		tourWelcomeStep()
	case tourNetwork:
		a.tourNetworkStep()
	case tourConnect:
		a.tourConnectStep()
	case tourLetIn:
		a.tourLetInStep()
	case tourAI:
		a.tourAIStep()
	case tourPrivacy:
		a.tourPrivacyStep()
	case tourAway:
		a.tourAwayStep()
	case tourAwake:
		tourAwakeStep()
	case tourReady:
		a.tourReadyStep()
	}
}

// tourWelcomeStep: what Kyokai does, and what the tour covers.
func tourWelcomeStep() {
	ui.Box().Style(style.Width(tourIcon), style.Height(tourIcon), style.Radius(14), style.Align(style.Center), style.Justify(style.Center), style.Background(style.Palette.Accent)).Children(func() {
		ui.Icon(appMark).Style(style.Width(32), style.Height(32), style.TextColor(artWhite))
	})
	ui.Text(L.TourWelcomeTitle()).Style(style.FontSize(sizeTitle+8), style.FontWeight(style.Bold), style.Margin(16, 0, 0, 0))
	ui.Text(L.TourWelcomeBody()).Style(style.FontSize(tourLead), style.TextColor(style.Palette.TextMuted), style.Margin(10, 0, 0, 0))
	topics := []string{L.TourTopicNetwork(), L.TourTopicConnect(), L.TourTopicLetIn(), L.TourTopicAI()}
	if artPlatform == "darwin" {
		topics = append(topics, L.TourTopicPrivacy())
	}
	topics = append(topics, L.TourTopicAway())
	ui.Row().Key("tour-topics").Style(style.Wrap(true), style.Gap(8), style.Margin(18, 0, 0, 0)).Children(func() {
		for _, s := range topics {
			ui.Row().Style(style.Height(26), style.Padding(0, 11), style.Radius(999), style.Align(style.Center), style.Background(style.Palette.Surface)).Children(func() {
				ui.Text(s).Style(style.FontSize(sizeSmall), style.NoWrap(true))
			})
		}
	})
	ui.Text(L.TourWelcomeNote()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Margin(16, 0, 0, 0))
}

// tourStarting stands in for what the engine has not told yet.
func tourStarting() {
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Margin(16, 0, 0, 0)).Children(func() {
		busyMark(L.EngineStarting(), busySize)
		ui.Text(L.EngineStarting()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
	})
}

// tourNetworkStep: devices meet in EasyTier networks, through the server
// or directly; in the first run the Network page's form adds one, shown
// again the networks kept and Open Network settings.
func (a *App) tourNetworkStep() {
	a.ensureSigs()
	tourHeading(L.TourNetworkTitle(), L.TourNetworkBody())
	idx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour != nil && a.tour.direct {
			return 1
		}
		return 0
	}, a.uiRev)
	ui.Row().Style(style.Margin(18, 0, 6, 0)).Children(func() {
		ui.Segmented(idx, L.TourViaServer(), L.TourDirect()).Key("tour-direct").OnChange(func() {
			a.tourEdit(func(tr *tour) { tr.direct = idx.Peek() == 1 })
		})
	})
	ui.DynamicOn(func() bool { return idx.Get() == 1 }, func(direct bool) {
		if direct {
			ask := L.TourDirectAskWin()
			switch artPlatform {
			case "darwin":
				ask = L.TourDirectAskMac()
			case "linux":
				ask = L.TourDirectAskLinux()
			}
			tourFact(1, L.TourDirectYes())
			tourFact(-1, L.TourDirectListens()+" "+ask)
			tourFact(0, L.TourDirectOff())
		} else {
			tourFact(1, L.TourViaServerYes())
			tourFact(0, L.TourViaServerNote())
		}
	})
	type netViewState struct {
		ready, replay, hasForm, loaded, busy bool
		profileCount                         int
	}
	netState := func() netViewState {
		a.uiRev.Get()
		a.statusRev.Get()
		a.mu.Lock()
		defer a.mu.Unlock()
		return netViewState{
			ready:        a.connected && a.status != nil,
			replay:       a.tour != nil && a.tour.replay,
			hasForm:      a.net.form != nil && a.net.form.id == "",
			loaded:       a.net.loaded,
			busy:         a.busy["network"],
			profileCount: len(a.net.profiles),
		}
	}
	ui.DynamicOn(netState, func(ns netViewState) {
		if !ns.ready {
			tourStarting()
			return
		}
		if !ns.loaded && !ns.busy {
			a.loadNetworks()
		}
		ui.Column().Key("tour-nets").Style(style.Width(style.Fill), style.Margin(18, 0, 0, 0), style.Gap(gap)).Children(func() {
			if ns.profileCount > 0 {
				ui.Dynamic(func() {
					a.uiRev.Get()
					a.statusRev.Get()
					a.mu.Lock()
					profiles := slices.Clone(a.net.profiles)
					states := map[string]string{}
					if a.connected && a.status != nil {
						for _, n := range a.status.Network.Networks {
							states[n.ID] = n.State
						}
					}
					a.mu.Unlock()
					if len(profiles) == 0 {
						return
					}
					a.list("tour-net-list", func(r *rows) {
						for _, p := range profiles {
							state := states[p.ID]
							if !p.Joined {
								state = "off"
							}
							word, col := L.NetworkNotJoined(), style.Palette.TextMuted
							switch state {
							case "online":
								word, col = L.NetworkOnline(), style.Palette.Success
							case "connecting":
								word, col = L.NetworkConnecting(), style.Palette.Warning
							case "error":
								word, col = L.NetworkError(), style.Palette.Danger
							}
							r.row("tour-net-"+p.ID, tile(rowGlobe), setting{title: networkLabel(p)}, func() { statePill(word, col) })
						}
					})
				})
			}
			switch {
			case ns.replay:
				if ns.profileCount == 0 {
					ui.Text(L.NetworkNone()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
				}
				ui.Row().Children(func() {
					ui.Button(L.TourOpenNetwork()).Key("tour-open-net").OnClick(func() {
						a.leaveTour(pageNetwork)
					})
				})
			case ns.hasForm:
				a.mu.Lock()
				var f netForm
				if a.net.form != nil {
					f = *a.net.form
				}
				a.mu.Unlock()
				ui.Column().Key("tour-net-form").Style(style.Width(style.Fill), style.Padding(cardPad), style.Radius(cardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Border)).Children(func() {
					a.networkForm(f)
				})
			case ns.profileCount < maxNetworks:
				ui.Row().Style(style.Gap(gap), style.Align(style.Center)).Children(func() {
					ui.Button(L.NetworkAdd()).Key("tour-net-add").Disabled(ns.busy || !ns.loaded).OnClick(func() {
						a.mu.Lock()
						a.net.form = &netForm{}
						a.mu.Unlock()
						a.bumpUI()
					})
					ui.Text(L.TourNetworkLater()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1), style.MinWidth(0))
				})
			}
		})
	})
}

// tourConnectStep: a Device ID or an address on Home, and what Open as
// opens there.
func (a *App) tourConnectStep() {
	a.ensureSigs()
	tourHeading(L.TourConnectTitle(), L.TourConnectBody())
	idx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour == nil {
			return 0
		}
		return a.tour.kind
	}, a.uiRev)
	ui.Row().Style(style.Margin(18, 0, 6, 0)).Children(func() {
		kinds := []string{L.PaneDesktop(), L.ServiceSSH(), L.ServiceRDP(), L.ServiceVNC(), L.HomeOpenAI()}
		ui.Segmented(idx, kinds...).Key("tour-kind").OnChange(func() {
			a.tourEdit(func(tr *tour) { tr.kind = idx.Peek() })
		})
	})
	lines := []string{L.TourKindDesktop(), L.TourKindSSH(), L.TourKindRDP(), L.TourKindVNC(), L.TourKindAI()}
	ui.DynamicOn(idx.Get, func(cur int) {
		tourFact(0, lines[min(max(cur, 0), len(lines)-1)])
	})
	tourFact(1, L.TourConnectChecked())
}

// tourLetInStep: this Device ID and its temporary password, what a correct
// password lets in and what asks, and that the person here always wins.
func (a *App) tourLetInStep() {
	a.ensureSigs()
	tourHeading(L.TourLetInTitle(), L.TourLetInBody())
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		ready := a.connected && a.status != nil
		var id, mode string
		if ready {
			id, mode = a.status.DeviceID, a.status.PasswordMode
		}
		a.mu.Unlock()
		if !ready {
			tourStarting()
			return
		}
		ui.Column().Key("tour-device").Style(style.Width(style.Fill), style.Margin(18, 0, 0, 0), style.Padding(12, 16), style.Gap(8), style.Radius(cardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Border)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
				ui.Text(L.HomeDeviceID()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Grow(1))
				ui.Text(groupDigits(id)).Style(style.FontSize(sizeHeading+2), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.NoWrap(true)).Selectable()
				iconButton("tour-copy-id", rowCopy, L.ActionCopy(), func() {
					a.copyText(id)
					a.update(func() { a.setToast(L.Copied(), false) })
				})
			})
			if temporary, _ := passwordsAccepted(mode); temporary {
				ui.Divider()
				a.passwordRow("tour-")
			}
		})
		ui.Text(L.TourPasswordNote()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Margin(6, 0, 0, 0))
	})
	idx := syncedSignal(func() int {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.tour != nil && a.tour.ask {
			return 1
		}
		return 0
	}, a.uiRev)
	ui.Row().Style(style.Margin(18, 0, 6, 0)).Children(func() {
		ui.Segmented(idx, L.TourWithPassword(), L.TourWithoutPassword()).Key("tour-ask").OnChange(func() {
			a.tourEdit(func(tr *tour) { tr.ask = idx.Peek() == 1 })
		})
	})
	ui.DynamicOn(func() bool { return idx.Get() == 1 }, func(ask bool) {
		if ask {
			tourFact(0, L.TourWithoutAsk())
		} else {
			tourFact(1, L.TourWithYes())
			tourFact(-1, L.TourWithNo())
		}
	})
	tourFact(1, L.TourYouWin())
}

// stopKeys is the shortcut that stops a running AI task, as this system
// names its keys.
func stopKeys(goos string) string {
	if goos == "darwin" {
		return "Control+Option+Shift+Esc"
	}
	return "Ctrl+Alt+Shift+Esc"
}

// tourAIStep: an AI task on this computer, with its provider's key, its
// approvals and the person's own input that pauses it; the first run may
// open AI providers when it ends (no key is typed in the tour).
func (a *App) tourAIStep() {
	a.ensureSigs()
	c := ui.Current()
	tourHeading(L.TourAITitle(), L.TourAIBody())
	ui.Box().Style(style.Height(8))
	tourFact(1, L.TourAIKey())
	tourFact(1, L.TourAIApprove())
	tourFact(1, L.TourAIPause())
	tourFact(0, L.TourAIStop(stopKeys(artPlatform)))
	a.mu.Lock()
	replay := a.tour != nil && a.tour.replay
	a.mu.Unlock()
	if replay {
		ui.Row().Style(style.Margin(18, 0, 0, 0)).Children(func() {
			ui.Button(L.TourOpenAINow()).Key("tour-open-ai").OnClick(func() {
				a.leaveTour(pageAI)
			})
		})
		return
	}
	on := syncedSignal(func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.tour != nil && a.tour.openAI
	}, a.uiRev)
	ui.Row().Key("tour-ai-row").Style(style.Width(style.Fill), style.Gap(14), style.Padding(12, 16), style.Radius(cardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Margin(20, 0, 0, 0)).Children(func() {
		ui.Box().Style(style.Width(tileSize), style.Height(tileSize), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(func() style.Color { return tileBackground(c.Theme()) })).Children(func() {
			ui.Icon(navAI).Style(style.Width(16), style.Height(16), style.TextColor(style.Palette.TextMuted))
		})
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(L.TourOpenAI())
			ui.Text(L.TourOpenAIAbout()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
		})
		ui.Switch(on, "").Key("tour-ai-sw").Label(L.TourOpenAI()).OnChange(func() {
			a.tourEdit(func(tr *tour) { tr.openAI = on.Peek() })
		})
	})
}

// tourPrivacyStep (macOS): the permissions macOS asks for, as Access lists
// them, each Allowed or with Allow; one skipped stays on Home.
func (a *App) tourPrivacyStep() {
	a.ensureSigs()
	tourHeading(L.TourPrivacyTitle(), L.TourPrivacyBody())
	ui.Dynamic(func() {
		a.statusRev.Get()
		a.uiRev.Get()
		a.mu.Lock()
		p := a.status
		helperMode := p != nil && p.RunMode == "helper"
		a.mu.Unlock()
		if p == nil || p.Permissions == nil {
			tourStarting()
			return
		}
		perms := *p.Permissions
		ui.Column().Style(style.Width(style.Fill), style.Margin(18, 0, 0, 0)).Children(func() {
			a.list("tour-perms", func(r *rows) {
				a.privacyList(r, "tour-perm", &perms, helperMode)
			})
		})
		ui.Text(L.TourPrivacyLater()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Margin(10, 0, 0, 0))
	})
}

// tourAwayStep: the run modes by how far others reach while nobody is at
// this computer, one to choose (applied on finishing), and Open at login.
func (a *App) tourAwayStep() {
	a.ensureSigs()
	c := ui.Current()
	tourHeading(L.TourAwayTitle(), L.TourAwayBody())
	options := []struct{ line, tag string }{
		{L.TourAwayUser(), L.TourNoInstall()},
		{L.TourAwayFollow(), L.TourOnePrompt()},
		{L.TourAwayBackground(), L.TourOnePrompt()},
	}
	ui.Dynamic(func() {
		a.uiRev.Get()
		a.statusRev.Get()
		cur := a.currentMode()
		a.mu.Lock()
		var tr tour
		if a.tour != nil {
			tr = *a.tour
		}
		busy := a.busy["mode"]
		login := a.openAtLogin
		a.mu.Unlock()
		ui.Column().Key("tour-modes").Style(style.Width(style.Fill), style.Gap(8), style.Margin(18, 0, 0, 0)).Children(func() {
			for m, o := range options {
				onSig := ui.NewSignal(m == tr.mode)
				face, edge := style.Palette.Background, style.Palette.Border
				if m == tr.mode {
					face, edge = style.Palette.Accent.Alpha(0.1), style.Palette.Accent
				}
				b := ui.ToggleBase(onSig).Key("tour-mode-"+strconv.Itoa(m)).Style(
					style.Width(style.Fill), style.Padding(12, 14), style.Radius(11),
					style.Background(face), style.BorderWidth(1), style.BorderColor(edge),
					style.Hover(style.Background(style.Palette.SurfaceHover)),
				).Label(modeTitle(m)).Disabled(busy).OnChange(func() {
					a.tourEdit(func(tr *tour) { tr.mode = m })
				})
				b.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Start)).Children(func() {
						ring := style.Palette.Border
						if m == tr.mode {
							ring = style.Palette.Accent
						}
						ui.Box().Style(style.Width(16), style.Height(16), style.NoShrink(true), style.Radius(8), style.BorderWidth(1.6), style.BorderColor(ring), style.Align(style.Center), style.Justify(style.Center), style.Margin(2, 0, 0, 0)).Children(func() {
							if m == tr.mode {
								ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(style.Palette.Accent))
							}
						})
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(modeTitle(m)).Style(style.FontWeight(style.Bold))
							ui.Text(o.line).Style(style.FontSize(sizeSmall+0.5), style.TextColor(style.Palette.TextMuted))
						})
						tag, tone := o.tag, style.Palette.TextMuted
						switch {
						case tr.replay && m == cur:
							tag, tone = L.RunModeInUse(), style.Palette.Success
						case m != modeUser:
							tone = style.Palette.Warning
						}
						ui.Text(tag).Style(style.FontSize(sizeSmall), toneTextColor(tone), style.NoWrap(true), style.NoShrink(true), style.Padding(2, 8), style.Radius(chipRadius), style.Background(tone.Alpha(0.12)))
					})
				})
			}
		})
		if artPlatform == "darwin" && tr.mode != modeUser {
			ui.Text(L.TourAwayHelperMac()).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted), style.Margin(8, 0, 0, 0))
		}
		sub := L.TourLoginOff()
		switch {
		case tr.mode == modeBackground:
			sub = L.TourLoginService()
		case login:
			sub = L.TourLoginOn()
		}
		loginSig := ui.NewSignal(login)
		ui.Row().Key("tour-login-row").Style(style.Width(style.Fill), style.Gap(14), style.Padding(10, 16), style.Radius(cardRadius), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Margin(16, 0, 0, 0)).Children(func() {
			ui.Box().Style(style.Width(tileSize), style.Height(tileSize), style.NoShrink(true), style.Radius(8), style.Align(style.Center), style.Justify(style.Center), style.Background(func() style.Color { return tileBackground(c.Theme()) })).Children(func() {
				ui.Icon(rowPower).Style(style.Width(16), style.Height(16), style.TextColor(style.Palette.TextMuted))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(L.SettingsOpenAtLogin())
				ui.Text(sub).Style(style.FontSize(sizeSmall), style.TextColor(style.Palette.TextMuted))
			})
			ui.Switch(loginSig, "").Key("tour-login").Label(L.SettingsOpenAtLogin()).OnChange(func() {
				a.setOpenAtLogin(loginSig.Peek())
			})
		})
	})
}

// tourAwakeStep: sleep takes this computer offline in every run mode, and
// where this system keeps it awake; on Windows, that the picture needs a
// display (a monitor or a dummy plug), else Remote Desktop or a virtual
// display driver; on Linux, that the picture is the desktop someone is
// signed in to. A Mac shares its screen without one.
func tourAwakeStep() {
	tourHeading(L.TourAwakeTitle(), L.TourAwakeBody())
	tips := []string{L.TourAwakeWin1(), L.TourAwakeWin2()}
	switch artPlatform {
	case "darwin":
		tips = []string{L.TourAwakeMac1(), L.TourAwakeMac2()}
	case "linux":
		tips = []string{L.TourAwakeLinux1(), L.TourAwakeLinux2()}
	}
	for i, tip := range tips {
		ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Start), style.Margin(12, 0, 0, 0)).Children(func() {
			ui.Box().Style(style.Width(tourMark), style.Height(tourMark), style.NoShrink(true), style.Radius(tourMark/2), style.Align(style.Center), style.Justify(style.Center), style.Background(style.Palette.Surface)).Children(func() {
				ui.Text(strconv.Itoa(i+1)).Style(style.FontSize(sizeSmall), style.FontWeight(style.Bold))
			})
			ui.Text(tip).Style(style.Grow(1), style.MinWidth(0))
		})
	}
	if url := powerSettingsURL(artPlatform); url != "" {
		ui.Row().Style(style.Margin(16, 0, 0, 0)).Children(func() {
			ui.Button(L.TourOpenPower()).Key("tour-power").OnClick(func() {
				go func() { _ = mygo.Shell.OpenExternal(url) }()
			})
		})
	}
	if artPlatform == "darwin" {
		return
	}
	ui.Row().Key("tour-display").Style(style.Width(style.Fill), style.Gap(12), style.Padding(14, 16), style.Radius(cardRadius), style.Align(style.Start), style.Background(style.Palette.
		Warning.Alpha(0.12)), style.BorderWidth(1), style.BorderColor(style.Palette.
		Warning.Alpha(0.3)), style.Margin(18, 0, 0, 0)).Children(func() {
		ui.Icon(kindDesktop).Style(style.Width(16), style.Height(16), toneTextColor(style.Palette.Warning), style.Margin(1, 0, 0, 0))
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
			title, body := L.TourDisplayTitle(), L.TourDisplayBody()
			if artPlatform == "linux" {
				title, body = L.TourDisplayTitleLinux(), L.TourDisplayBodyLinux()
			}
			ui.Text(title).Style(style.FontWeight(style.Bold))
			ui.Text(body).Style(style.FontSize(sizeSmall + 1))
		})
	})
}

// powerSettingsURL opens the system's power settings: Windows' Power &
// sleep, macOS's Energy; "" on Linux, whose desktops share no address
// for them.
func powerSettingsURL(goos string) string {
	switch goos {
	case "darwin":
		return "x-apple.systempreferences:com.apple.Energy-Settings.extension"
	case "linux":
		return ""
	}
	return "ms-settings:powersleep"
}

// tourReadyStep: what was chosen and what finishing does; shown again
// from Settings, the run mode in use and, when another was looked at,
// Switch.
func (a *App) tourReadyStep() {
	a.ensureSigs()
	ui.Dynamic(func() {
		a.uiRev.Get()
		a.statusRev.Get()
		cur := a.currentMode()
		a.mu.Lock()
		var tr tour
		if a.tour != nil {
			tr = *a.tour
		}
		busy := a.busy["mode"]
		login := a.openAtLogin
		id := ""
		if a.status != nil {
			id = groupDigits(a.status.DeviceID)
		}
		var joined []string
		for _, p := range a.net.profiles {
			if p.Joined {
				joined = append(joined, networkLabel(p))
			}
		}
		a.mu.Unlock()
		shown := tr.mode
		switch {
		case tr.replay && tr.mode != cur:
			shown = cur
			tourHeading(L.TourReplayTitle(), L.TourReplayOther(modeTitle(cur), modeTitle(tr.mode)))
		case tr.replay:
			shown = cur
			tourHeading(L.TourReplayTitle(), L.TourReplayCurrent(modeTitle(cur)))
		case tr.mode == modeUser:
			tourHeading(L.TourReadyTitle(), L.TourReadyUser())
		case artPlatform == "darwin":
			tourHeading(L.TourReadyTitle(), L.TourReadyAuthMac())
		case artPlatform == "linux":
			tourHeading(L.TourReadyTitle(), L.TourReadyAuthLinux())
		default:
			tourHeading(L.TourReadyTitle(), L.TourReadyAuthWin())
		}
		nets := L.TourNoNetwork()
		if len(joined) > 0 {
			nets = strings.Join(joined, ", ")
		}
		opens := L.TourOff()
		if login {
			opens = L.TourOn()
		}
		ui.Column().Style(style.Width(style.Fill), style.Margin(14, 0, 0, 0)).Children(func() {
			title := L.TourSummary()
			if tr.replay {
				title = L.TourSummaryNow()
			}
			a.section("tour-sum", title, nil, func(r *rows) {
				value := func(s string) func() {
					return func() { ui.Text(s).Style(style.TextColor(style.Palette.TextMuted), style.NoWrap(true)) }
				}
				if id != "" {
					r.row("tour-sum-id", tile(rowID), setting{title: L.HomeDeviceID()}, value(id))
				}
				r.row("tour-sum-net", tile(rowGlobe), setting{title: L.NetworkTitle()}, value(nets))
				r.row("tour-sum-mode", tile(navSecurity), setting{title: L.SettingsRunMode()}, value(modeTitle(shown)))
				r.row("tour-sum-login", tile(rowPower), setting{title: L.SettingsOpenAtLogin()}, value(opens))
				if !tr.replay {
					ai := L.TourAILater()
					if tr.openAI {
						ai = L.TourAIAfter()
					}
					r.row("tour-sum-ai", tile(navAI), setting{title: L.TourTopicAI()}, value(ai))
				}
			})
		})
		if tr.replay && tr.mode != cur {
			ui.Row().Style(style.Margin(16, 0, 0, 0)).Children(func() {
				ui.Button(L.TourSwitchTo(modeTitle(tr.mode))).Key("tour-switch").Disabled(busy).OnClick(func() {
					a.closeTour()
					a.switchMode(cur, tr.mode)
				})
			})
		}
	})
}

// modeTitle is a run mode's name.
func modeTitle(m int) string {
	return []string{L.RunModeUser(), L.RunModeFollow(), L.RunModeBackground()}[min(max(m, 0), modeBackground)]
}

// languageSelect chooses the interface language, the system's first.
// Side effects: switches the language at once and saves it.
func (a *App) languageSelect(key string, width float32) {
	a.ensureSigs()
	langs := mygo.App.Languages()
	options := []string{L.LanguageSystem()}
	for _, l := range langs {
		options = append(options, i18n.Autonym(l))
	}
	cur := syncedSignal(func() string {
		a.mu.Lock()
		lang := a.prefs.Language
		a.mu.Unlock()
		if i := slices.Index(langs, lang); i >= 0 {
			return options[i+1]
		}
		return options[0]
	}, a.prefsRev)
	ui.Select(cur, options).Key(key).Style(style.Width(width)).Label(L.SettingsLanguage()).OnChange(func() {
		lang := ""
		if i := slices.Index(options, cur.Peek()); i > 0 {
			lang = langs[i-1]
		}
		mygo.App.SetLocale(lang)
		a.mu.Lock()
		p := a.prefs
		a.mu.Unlock()
		p.Language = lang
		a.setPrefs(p)
	})
}

// setOpenAtLogin starts Kyokai at login or no longer does.
// Side effects: changes the system's login items; a refusal shows as a
// toast.
func (a *App) setOpenAtLogin(on bool) {
	if err := mygo.App.SetOpenAtLogin(on); err != nil {
		a.update(func() { a.setToast(err.Error(), true) })
		return
	}
	a.mu.Lock()
	a.openAtLogin = on
	a.mu.Unlock()
	a.bumpUI()
}
