package gui

import (
	handset "github.com/YuanZhe-99/MyGo-UI/mobile"

	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"

	"github.com/YuanZhe-99/Kyokai/internal/androidhost"
	"github.com/YuanZhe-99/Kyokai/internal/remotedesk"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// mobileViewerLayoutKey captures only coarse structural properties of a mobile
// desktop/RDP/VNC viewer so opening sheets or receiving unrelated ms.rev bumps
// does not tear down the video stage, floating toolbar, or custom keyboard.
type mobileViewerLayoutKey struct {
	dark         bool
	kbOpen       bool
	laptopActive bool
	useSafe      bool
	split        bool
	effOS        string
	osPicked     bool
	videoOverlay bool
	pictureTop   bool
	winW, winH   int
	topS, rightS int
	botS, leftS  int
	hingeT       int
	hingeB       int
}

func (ms *mobileState) autoSizeCap() string {
	if len(ms.decoders) == 0 {
		return ""
	}
	maxSide := 0
	for _, d := range ms.decoders {
		maxSide = max(maxSide, d.MaxWidth, d.MaxHeight)
	}
	switch {
	case maxSide <= 0 || maxSide >= 3840:
		return ""
	case maxSide >= 2560:
		return "1440"
	default:
		return "1080"
	}
}

// inputBlocked checks which surface currently owns remote input.
func (ms *mobileState) inputBlocked(key string) bool {
	return ms.inputPaused || ms.activeSession != key || ms.clipSheetOpen || ms.typeTextOpen || ms.menuSheetOpen || ms.arrangeSheetOpen || ms.profEditOpen
}

// releaseInput ends all gestures still owned by this stage.
func (u *mobileViewerUI) releaseInput() {
	if u != nil && u.release != nil {
		u.release()
	}
}

// bindStage couples remote input to the currently displayed picture, including layout changes.
// Returns a guard shared by keyboard, pointer and native touch callbacks.
func (ms *mobileState) bindStage(stage ui.Element, key string, u *mobileViewerUI, sink TouchpadSink, send func(uint32, bool, bool)) func() bool {
	// DynamicOn can mount the replacement before disposing the old picture.
	u.stageID++
	id := u.stageID
	blocked := func() bool { return u.stageID != id || ms.views[key] != u || ms.inputBlocked(key) }
	release := func() {
		u.pad.Reset()
		u.kb.ReleaseAll(send)
		for id, btn := range u.buttons {
			delete(u.buttons, id)
			sink.Button(btn, false)
		}
	}
	stage.OnKey(func(ev ui.KeyEvent) bool { return !blocked() && u.kb.HandleHardwareKey(ev, true, send) })
	stage.OnKeyUp(func(ev ui.KeyEvent) bool { return !blocked() && u.kb.HandleHardwareKey(ev, false, send) })
	ui.Watch(func() bool { ms.rev.Get(); return blocked() }, func(now, _ bool) {
		if u.stageID != id {
			return
		}
		// Watch applies immediately. Release through the previous client here,
		// where ReleaseAll can update the keyboard signals outside the view body.
		u.releaseInput()
		u.release = nil
		if !now {
			u.release = release
			stage.Focus()
		}
	})
	ui.OnCleanup(func() {
		if u.stageID == id {
			u.releaseInput()
			u.release = nil
			u.stageID++
		}
	})
	return blocked
}

// trackButton pairs each press with one release, including releases sent by bindStage.
func (u *mobileViewerUI) trackButton(id, btn int, down bool) (int, bool) {
	if down {
		if u.buttons == nil {
			u.buttons = make(map[int]int)
		}
		u.buttons[id] = btn
		return btn, true
	}
	pressed, ok := u.buttons[id]
	delete(u.buttons, id)
	return pressed, ok
}

// localButton handles MyGo's fallback pointer events, which identify a press by button.
func (u *mobileViewerUI) localButton(ev ui.PointerEvent, sink TouchpadSink) {
	btn := max(ev.Button, 0)
	down := ev.Kind == ui.PointerPress
	if held, ok := u.trackButton(btn, btn, down); ok {
		sink.Button(held, down)
	}
}

// pointerButton remembers the pressed mouse button even when Android reports an empty mask on release.
func (u *mobileViewerUI) pointerButton(rt androidhost.RawTouch) (int, bool) {
	btn := 0
	if rt.Buttons&2 != 0 {
		btn = 1
	} else if rt.Buttons&4 != 0 {
		btn = 2
	}
	switch rt.Phase {
	case "down", "up", "cancel":
		return u.trackButton(rt.ID, btn, rt.Phase == "down")
	}
	return btn, true
}

// forgetMobileViewer drops cached input targets after their tab closes on the UI thread.
func (a *App) forgetMobileViewer(key string) {
	ms := a.mobile
	if ms == nil {
		return
	}
	u := ms.views[key]
	delete(ms.views, key)
	u.releaseInput()
	if ms.activeSession == key {
		a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
	}
	a.mobileSyncSessions()
}

// mobileEnsureViewerUI preserves the cursor and zoom while binding both pads to the new picture.
func (a *App) mobileEnsureViewerUI(key string, sink TouchpadSink) *mobileViewerUI {
	ms := a.mobile
	a.mu.Lock()
	spd := a.prefs.PointerSpeed
	handle := a.prefs.ToolbarHandle
	a.mu.Unlock()
	if spd <= 0 {
		spd = 1.6
	}
	u := ms.views[key]
	if u != nil {
		u.pad.SetSink(sink)
		u.pad.SetSpeed(spd)
		u.kb.SetSink(sink, spd)
		return u
	}
	u = &mobileViewerUI{
		pad:     NewTouchpad(sink, true, spd),
		kb:      NewMobileKeyboard(sink, spd),
		zoom:    mobile.Zoom{Scale: 1},
		curX:    0.5,
		curY:    0.5,
		curInit: true,
	}
	u.ensureSigs()
	u.pad.post = a.later
	u.kb.pad.post = a.later
	if handle != nil {
		u.dragHandle = ui.Point{X: handle[0], Y: handle[1]}
	} else {
		u.dragHandle = ui.Point{X: 0.5, Y: 0}
	}
	ms.views[key] = u
	return u
}

type kyokaiTouchpadSink struct {
	v           *viewer
	ui          *mobileViewerUI
	picW        float32
	picH        float32
	viewW       float32
	viewH       float32
	multiTiles  []DisplayRect
	multiBounds ui.Rect
}

// resolveCursor maps the normalized cursor (curX, curY) onto either the
// single picture or the active multi-display tile.
func (s *kyokaiTouchpadSink) resolveCursor() (fx, fy float32, disp *int) {
	if len(s.multiTiles) >= 2 && s.multiBounds.W > 0 && s.multiBounds.H > 0 {
		cx := s.multiBounds.X + s.ui.curX*s.multiBounds.W
		cy := s.multiBounds.Y + s.ui.curY*s.multiBounds.H
		if idx, x, y, ok := hitTestDisplayLayout(s.multiTiles, cx, cy); ok {
			return x, y, &idx
		}
		if idx, x, y, ok := nearestDisplayInLayout(s.multiTiles, cx, cy); ok {
			return x, y, &idx
		}
	}
	return s.ui.curX, s.ui.curY, nil
}

func (s *kyokaiTouchpadSink) Move(dx, dy float32) {
	w, h := max(s.picW, 1), max(s.picH, 1)
	if len(s.multiTiles) >= 2 && s.multiBounds.W > 0 && s.multiBounds.H > 0 {
		w, h = s.multiBounds.W, s.multiBounds.H
	}
	s.ui.curX = min(max(s.ui.curX+dx/w, 0), 1)
	s.ui.curY = min(max(s.ui.curY+dy/h, 0), 1)
	s.v.mu.Lock()
	may := s.v.control
	s.v.mu.Unlock()
	if may {
		fx, fy, disp := s.resolveCursor()
		s.v.queue(inputEvent{Kind: "pointer", Action: "move", X: fx, Y: fy, Display: disp})
	}
	if s.v.app != nil {
		nx, ny := s.ui.curX, s.ui.curY
		s.v.app.later(func() { s.ui.setCur(nx, ny) })
	}
}

func (s *kyokaiTouchpadSink) Button(button int, down bool) {
	act := "up"
	if down {
		act = "down"
	}
	s.v.mu.Lock()
	may := s.v.control
	s.v.mu.Unlock()
	if may {
		fx, fy, disp := s.resolveCursor()
		s.v.queue(inputEvent{Kind: "pointer", Action: act, Button: button, X: fx, Y: fy, Display: disp})
	}
}

func (s *kyokaiTouchpadSink) Scroll(dx, dy float32) {
	s.v.mu.Lock()
	may := s.v.control
	s.v.mu.Unlock()
	if may {
		fx, fy, _ := s.resolveCursor()
		s.v.queue(inputEvent{Kind: "scroll", X: fx, Y: fy, DX: dx, DY: dy})
	}
}

func (s *kyokaiTouchpadSink) Pinch(scale, focalX, focalY, panX, panY float32) {
	z := s.ui.zoom
	if z.Scale <= 0 {
		z.Scale = 1
	}
	next := min(max(z.Scale*scale, 1.0), 5.0)
	k := next / z.Scale
	cx := focalX - s.viewW/2
	cy := focalY - s.viewH/2
	z.X = cx - (cx-z.X)*k + panX
	z.Y = cy - (cy-z.Y)*k + panY
	z.Scale = next
	mx := s.viewW * (z.Scale - 1) / 2
	my := s.viewH * (z.Scale - 1) / 2
	z.X = min(max(z.X, -mx), mx)
	z.Y = min(max(z.Y, -my), my)
	s.ui.zoom = z
	if s.v.app != nil {
		s.v.app.later(func() { s.ui.setZoom(z) })
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// mobileLaptopGeometry computes the upper screen height, hinge crease height, and
// lower keyboard+touchpad deck height for foldable Laptop Mode.
func mobileLaptopGeometry(winH, topSafe, botSafe float32, posture androidhost.Posture, scale float32, useSafe bool) (stageH, creaseH, deckH float32) {
	insetTop := float32(0)
	if useSafe {
		insetTop = topSafe
	}
	avail := max(winH-insetTop, 0)
	if handset.KeyboardVisible(botSafe) {
		avail = max(avail-botSafe, 0)
	}
	if scale <= 0 {
		scale = 1
	}
	if posture.Orientation != "vertical" && posture.HingeTop > 0 {
		hingeTopDP := float32(posture.HingeTop) / scale
		hingeBotDP := float32(posture.HingeBottom) / scale
		if hingeBotDP < hingeTopDP {
			hingeBotDP = hingeTopDP
		}
		stageH = hingeTopDP - insetTop
		creaseH = max(hingeBotDP-hingeTopDP, 0)
		deckH = winH - hingeBotDP
		if handset.KeyboardVisible(botSafe) {
			deckH = max(deckH-botSafe, 0)
		}
		if stageH >= 120 && deckH >= 180 {
			return stageH, creaseH, deckH
		}
	}
	stageH = avail * 0.48
	deckH = max(avail-stageH, 0)
	return stageH, 0, deckH
}

func mobileGeomBucket(w, h float32, picW, picH int) string {
	orient := "P"
	if w > h {
		orient = "L"
	}
	aspect := 0
	if picW > 0 && picH > 0 {
		aspect = (picW*10 + picH/2) / picH
	}
	return fmt.Sprintf("%s:%dx%d:%d", orient, int(w/32), int(h/32), aspect)
}

// shouldAutoOpenKeyboard reports whether the letterbox blank area below a
// fitted remote screen is generous enough to open the on-screen keyboard
// automatically.
func shouldAutoOpenKeyboard(availW, availH float32, picW, picH int, _ bool) bool {
	if availW <= 0 || availH <= 0 || picW <= 0 || picH <= 0 {
		return false
	}
	_, _, _, ph := pictureBox(ui.Rect{W: availW, H: availH}, picW, picH)
	blankH := availH - ph
	return blankH >= 240 && blankH/availH >= 0.34
}

// evalMobileAutoKeyboard automatically opens or closes the virtual keyboard
// when viewport orientation/geometry enters a new bucket and vertical blank
// space crosses the auto-open threshold. Manual user toggles inside a bucket
// are preserved.
func (a *App) evalMobileAutoKeyboard(u *mobileViewerUI, availW, availH float32, picW, picH int, splitPref, autoPref, laptopActive bool) {
	if laptopActive || picW <= 0 || picH <= 0 || availW <= 0 || availH <= 0 {
		return
	}
	if !autoPref {
		u.autoKBGeom = ""
		if u.kbOpen && u.kbAutoOpened {
			u.kbOpen = false
			u.kbAutoOpened = false
		}
		return
	}
	bucket := mobileGeomBucket(availW, availH, picW, picH)
	if bucket == u.autoKBGeom {
		return
	}
	u.autoKBGeom = bucket
	want := shouldAutoOpenKeyboard(availW, availH, picW, picH, splitPref)
	if want && !u.kbOpen {
		u.kbOpen = true
		u.kbAutoOpened = true
	} else if !want && u.kbOpen && u.kbAutoOpened {
		u.kbOpen = false
		u.kbAutoOpened = false
	}
}

func mobileViewerRootMargin(topSafe, rightSafe, nonIMESafeBot, leftSafe float32, laptopActive, useSafe bool) style.Attr {
	if !laptopActive {
		return style.Margin(0)
	}
	if !useSafe {
		return style.Margin(-topSafe, -rightSafe, -nonIMESafeBot, -leftSafe)
	}
	return style.Margin(0, 0, -nonIMESafeBot, 0)
}

func (a *App) mobileStageZoomResetPill(mc mobileColors, key string, u *mobileViewerUI, zoomRectSig *ui.Signal[ui.Rect]) {
	u.ensureSigs()
	if zoomRectSig != nil {
		ui.Watch(func() bool {
			return u.zoomSig.Get().Scale <= 1.05
		}, func(reset, _ bool) {
			if reset {
				zoomRectSig.Set(ui.Rect{})
			}
		})
	}
	ui.Dynamic(func() {
		z := u.zoomSig.Get()
		if z.Scale <= 1.05 {
			return
		}
		zb := ui.ButtonBase().Key(key).Style(style.Position(style.Absolute), style.Right(12), style.Bottom(12), style.MinWidth(52), style.Height(42), style.Padding(0, 14, 0, 14), style.Radius(21), style.Background(mc.SurfaceHighest.Alpha(0.90)), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.5)), style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 12, Spread: 0, Color: style.RGBA(0, 0, 0, 0.30)}), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip)).Label(L.MobileA11yResetZoom())
		mobile.Ink(zb)
		zbSize := zb.Size()
		if zoomRectSig != nil {
			ui.Watch(zbSize.Get, func(_, _ ui.Size) {
				zoomRectSig.Set(zb.LayoutBounds())
			})
		}
		zb.Children(func() {
			ui.Text(func() string { return fmt.Sprintf("%.1f×", u.zoomSig.Get().Scale) }).Style(style.FontSize(12), style.FontWeight(700), style.TextColor(mc.OnSurface))
		})
		zb.OnClick(func() {
			mygo.Haptics.Light()
			u.resetZoom()
		})
	})
}

func mobileZone2Touch(u *mobileViewerUI, padRect ui.Rect, rt androidhost.RawTouch, now time.Time) {
	if u.kb.pad == nil {
		return
	}
	lx := float32(rt.X) - padRect.X
	ly := float32(rt.Y) - padRect.Y
	switch rt.Phase {
	case "down":
		u.kb.pad.Down(rt.ID, lx, ly, now)
	case "move":
		u.kb.pad.Move(rt.ID, lx, ly, now)
	case "up":
		u.kb.pad.Up(rt.ID, now)
	case "cancel":
		u.kb.pad.Cancel(rt.ID)
	}
}

func (a *App) mobileActiveSessionView(active string) {
	ms := a.mobile
	if ts := ms.terms[active]; ts != nil {
		a.mobileSSHView(active, ts)
		return
	}
	a.mu.Lock()
	v := a.viewers[active]
	svc := a.services[active]
	a.mu.Unlock()

	switch {
	case v != nil:
		a.mobileKyokaiViewer(v)
	case svc != nil:
		a.mobileDesktopServiceViewer(svc)
	default:
		a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
		a.mobileShellLayout("/")
	}
}

func (a *App) mobileKyokaiViewer(v *viewer) {
	c := ui.Current()
	ms := a.mobile
	v.ensureSigs()

	vCtx := ui.Current()
	type mobConnKey struct {
		connected bool
		dark      bool
	}
	ui.DynamicOn(func() mobConnKey {
		v.rev.Get()
		a.uiRev.Get()
		v.mu.Lock()
		connected := v.phase.State == "connected"
		v.mu.Unlock()
		return mobConnKey{connected: connected, dark: vCtx.Theme().Dark}
	}, func(k mobConnKey) {
		connected := k.connected
		mc := a.mobilePaletteForDark(k.dark)
		if !connected {
			a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
			ui.Column().Key("mob-vconn-"+v.tabKey()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(mc.Surface)).Children(func() {
				m3TopBar(mc, mobile.TopBarOptions{
					Title: v.title,
					Leading: func() {
						m3IconButton("mob-vc-back", mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.selectMobileSession("")
						})
					},
					Trailing: func() {
						m3IconButton("mob-vc-disc", paneClose, L.MobileDisconnect(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
							v.disconnect()
							a.selectMobileSession("")
						})
					},
				})
				v.connectPanel()
			})
			return
		}

		sink := &kyokaiTouchpadSink{v: v}
		u := a.mobileEnsureViewerUI(v.tabKey(), sink)
		u.ensureSigs()
		sink.ui = u

		sendScan := func(code uint32, down, caps bool) {
			ev := inputEvent{Kind: "scan", Code: code, Down: down, Caps: caps}
			v.mu.Lock()
			may := v.control
			v.mu.Unlock()
			if may {
				// queue owns Ctrl/Command mapping for every input source.
				v.queue(ev)
			}
		}

		// Mutable layout geometry shared between stage, hit layer, and Android TouchBridge.
		var ox, oy, pw, ph float32
		var multiTiles []DisplayRect
		var multiBounds ui.Rect
		var stageBounds ui.Rect
		var touchMode, multiActive bool
		var barRectSig = ui.NewSignal(ui.Rect{})
		var zoomRectSig = ui.NewSignal(ui.Rect{})

		mapDirectPoint := func(lx, ly float32) (nx, ny float32, disp *int, ok bool) {
			if multiActive && len(multiTiles) > 0 && multiBounds.W > 0 && multiBounds.H > 0 {
				nx = min(max((lx-multiBounds.X)/multiBounds.W, 0), 1)
				ny = min(max((ly-multiBounds.Y)/multiBounds.H, 0), 1)
				u.curX, u.curY = nx, ny
				a.later(func() { u.setCur(nx, ny) })
				if idx, fx, fy, hit := hitTestDisplayLayout(multiTiles, lx, ly); hit {
					return fx, fy, &idx, true
				}
				if idx, fx, fy, hit := nearestDisplayInLayout(multiTiles, lx, ly); hit {
					return fx, fy, &idx, true
				}
				return 0, 0, nil, false
			}
			if pw <= 0 || ph <= 0 {
				return 0, 0, nil, false
			}
			fx := min(max((lx-ox)/pw, 0), 1)
			fy := min(max((ly-oy)/ph, 0), 1)
			u.curX, u.curY = fx, fy
			a.later(func() { u.setCur(fx, fy) })
			return fx, fy, nil, true
		}

		// Watch coarse video resolution / multi-display union size changes so the
		// root layout re-evaluates evalMobileAutoKeyboard once the first video
		// frame arrives (v.start starts at 0x0) or when the host switches display
		// aspect ratio, without rebuilding per video frame.
		ui.Watch(func() [2]int {
			v.rev.Get()
			v.mu.Lock()
			w, h := v.start.Width, v.start.Height
			v.mu.Unlock()
			if v.isMultiDisplay() {
				_, _, _, mv := v.watchedLayout()
				vw, vh := unionDisplayRects(mv)
				w, h = int(vw), int(vh)
			}
			return [2]int{w, h}
		}, func(cur, prev [2]int) {
			if cur != prev && cur[0] > 0 && cur[1] > 0 {
				u.bump()
			}
		})

		// Root viewer layout rebuilds only on coarse structural changes (laptop mode,
		// keyboard open/close, window size/insets, preferences), NEVER per video frame
		// or when opening/closing overlay sheets.
		layoutKeyFn := func() mobileViewerLayoutKey {
			u.rev.Get()
			a.prefsRev.Get()
			ms.rev.Get()
			sz := c.Size().Get()
			insets := c.SafeArea().Get()
			winW, winH := sz.Width, sz.Height
			topSafe, rightSafe, botSafe, leftSafe := insets.Top, insets.Right, insets.Bottom, insets.Left
			nonIMESafeBot := botSafe
			if handset.KeyboardVisible(nonIMESafeBot) {
				nonIMESafeBot = 0
			}
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			spd := p.PointerSpeed
			if spd <= 0 {
				spd = 1.6
			}
			u.pad.SetSpeed(spd)
			u.kb.pad.SetSpeed(spd)
			touchMode = p.PointerMode == "touch"

			laptopActive := p.LaptopMode && ms.posture.HalfOpened && ms.posture.Orientation != "vertical"
			useSafe := p.LaptopSafeArea == nil || *p.LaptopSafeArea

			v.mu.Lock()
			start := v.start
			phase := v.phase
			v.mu.Unlock()
			multiActive = v.isMultiDisplay()
			var multiVirt []DisplayRect
			if multiActive {
				_, _, _, multiVirt = v.watchedLayout()
			}
			availW := max(winW-leftSafe-rightSafe, 0)
			availH := max(winH-topSafe-nonIMESafeBot, 0)
			autoW, autoH := start.Width, start.Height
			if multiActive {
				vw, vh := unionDisplayRects(multiVirt)
				autoW, autoH = int(vw), int(vh)
			}
			if !ms.typeTextOpen {
				a.evalMobileAutoKeyboard(u, availW, availH, autoW, autoH, p.SplitKeyboard, p.autoKeyboardOn(), laptopActive)
			}

			kbKey := v.device + ":kyokai"
			if v.kvm {
				kbKey = v.device + ":nanokvm"
			}
			osOverride := p.KeyboardOS[kbKey]
			effOS := NormalizeHostOS(osOverride, phase.Peer.OS, v.kvm)
			return mobileViewerLayoutKey{
				dark:         c.Theme().Dark,
				kbOpen:       u.kbOpen,
				laptopActive: laptopActive,
				useSafe:      useSafe,
				split:        p.SplitKeyboard && !laptopActive,
				effOS:        effOS,
				osPicked:     osOverride != "",
				videoOverlay: p.VideoOverlay,
				pictureTop:   p.PictureTop,
				winW:         int(math.Round(float64(winW))),
				winH:         int(math.Round(float64(winH))),
				topS:         int(math.Round(float64(topSafe))),
				rightS:       int(math.Round(float64(rightSafe))),
				botS:         int(math.Round(float64(nonIMESafeBot))),
				leftS:        int(math.Round(float64(leftSafe))),
				hingeT:       ms.posture.HingeTop,
				hingeB:       ms.posture.HingeBottom,
			}
		}
		ui.DynamicOn(layoutKeyFn, func(lk mobileViewerLayoutKey) {
			winW, winH := float32(lk.winW), float32(lk.winH)
			topSafe, rightSafe, nonIMESafeBot, leftSafe := float32(lk.topS), float32(lk.rightS), float32(lk.botS), float32(lk.leftS)
			mc := a.mobilePaletteForDark(lk.dark)
			laptopActive := lk.laptopActive
			useSafe := lk.useSafe
			effOS := lk.effOS
			osOverride := ""
			if lk.osPicked {
				osOverride = effOS
			}
			kbKey := v.device + ":kyokai"
			if v.kvm {
				kbKey = v.device + ":nanokvm"
			}
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()

			var stageH, creaseH, deckH float32
			if laptopActive {
				stageH, creaseH, deckH = mobileLaptopGeometry(winH, topSafe, nonIMESafeBot, ms.posture, u.dipScale, useSafe)
			}

			rootCol := ui.Column().Key("mob-viewer-"+v.tabKey()).Style(
				style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(0, 0, 0)),
				mobileViewerRootMargin(topSafe, rightSafe, nonIMESafeBot, leftSafe, laptopActive, useSafe),
			)
			rootCol.Children(func() {
				stageAttrs := []style.Attr{
					style.Width(style.Fill), style.Overflow(style.Clip), style.Background(style.RGB(0, 0, 0)),
				}
				if laptopActive {
					stageAttrs = append(stageAttrs, style.Height(stageH), style.NoShrink(true))
				} else {
					stageAttrs = append(stageAttrs, style.Grow(1), style.Basis(0), style.MinHeight(0))
				}
				// Mobile stage stays Focusable (for hardware keyboard events and to clear
				// any prior TextInput focus so Android's system IME hides) without attaching
				// TextInputClient (MyGo mobile ignores NoInputMethod and forces showSoftInput).
				stage := ui.Box().Key("mob-vstage-" + v.tabKey()).Style(stageAttrs...).
					Role(ui.RoleImage).Label(L.MobileA11yRemoteScreen(v.title)).Focusable()
				stage.Draw(func(pt *ui.Painter, _ ui.Rect) {
					u.dipScale = pt.Scale()
					v.observeScale(pt.Scale())
				})
				blocked := ms.bindStage(stage, v.tabKey(), u, sink, sendScan)
				stageSize := stage.Size()

				stage.Children(func() {
					// Picture + cursor canvas (rebuilds only when stage size, stream layout, or state changes).
					ui.Dynamic(func() {
						_ = stageSize.Get()
						v.rev.Get()
						v.arrangeRev.Get()
						v.present()

						v.mu.Lock()
						bm := v.bm
						stStart := v.start
						state := v.state
						ptr := v.pointer
						host := v.host
						asleep := v.asleep
						hasMultiBM := v.hasAnyStreamBitmapLocked()
						var streamSnap map[int]*displayStream
						multiActive = len(v.watched) >= 2
						if multiActive {
							streamSnap = make(map[int]*displayStream, len(v.streams))
							for k, s := range v.streams {
								streamSnap[k] = s
							}
						}
						v.mu.Unlock()

						var mVirt []DisplayRect
						var mWatched []int
						var mInfos []DisplayInfo
						if multiActive {
							mInfos, mWatched, _, mVirt = v.watchedLayout()
						}
						bounds := stage.LayoutBounds()
						stageBounds = bounds
						sink.viewW, sink.viewH = bounds.W, bounds.H
						// The stage is the area Dynamic resize fills
						// (regression: the box stayed empty here, so a
						// phone never asked the host for a display).
						v.mu.Lock()
						boxChanged := !multiActive && bounds.W > 0 && bounds.H > 0 && (v.box.W != bounds.W || v.box.H != bounds.H)
						if boxChanged {
							v.box = bounds
						}
						v.mu.Unlock()
						if boxChanged {
							v.scheduleDisplayConfig(false)
						}
						if multiActive {
							multiTiles, multiBounds = fitDisplayLayout(mVirt, ui.Rect{W: bounds.W, H: bounds.H}, 0, p.PictureTop)
							ox, oy, pw, ph = multiBounds.X, multiBounds.Y, multiBounds.W, multiBounds.H
							sink.multiTiles = multiTiles
							sink.multiBounds = multiBounds
						} else {
							ox, oy, pw, ph = pictureBox(bounds, stStart.Width, stStart.Height)
							if p.PictureTop {
								oy = 0
							}
							sink.multiTiles = nil
							sink.multiBounds = ui.Rect{}
						}
						sink.picW, sink.picH = pw, ph

						// Sync remote cursor position back into normalized canvas coords when idle.
						if ptr.Visible && !u.pad.Active() && (u.kb.pad == nil || !u.kb.pad.Active()) {
							if multiActive && len(multiTiles) > 0 && multiBounds.W > 0 && multiBounds.H > 0 {
								disp := mWatched[0]
								if ptr.Display != nil {
									disp = *ptr.Display
								}
								if px, py, ok := pointerInDisplayLayout(multiTiles, disp, ptr.X, ptr.Y); ok {
									u.curX = min(max((px-multiBounds.X)/multiBounds.W, 0), 1)
									u.curY = min(max((py-multiBounds.Y)/multiBounds.H, 0), 1)
								}
							} else if !multiActive {
								u.curX, u.curY = ptr.X, ptr.Y
							}
						}

						hasPicture := (bm != nil && stStart.Placeholder == "") || (multiActive && (hasMultiBM || len(multiTiles) > 0))
						if state == "" && hasPicture {
							canvas := ui.Box().Key("mob-vzoom").Style(
								style.Width(style.Fill), style.Height(style.Fill),
								style.X(func() float32 { return u.zoomSig.Get().X }),
								style.Y(func() float32 { return u.zoomSig.Get().Y }),
								style.Scale(func() float32 { return max(u.zoomSig.Get().Scale, 1) }),
							)
							canvas.Children(func() {
								if multiActive {
									for _, tile := range multiTiles {
										ds := streamSnap[tile.Index]
										var tbm *ui.Bitmap
										var tst videoStart
										if ds != nil {
											ds.mu.Lock()
											tbm, tst = ds.bm, ds.start
											ds.mu.Unlock()
										}
										tkey := "mob-mtile-" + strconv.Itoa(tile.Index)
										if tbm != nil && tst.Placeholder == "" {
											ui.Image(tbm).Key(tkey).Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H))
										} else {
											lbl := L.MobileDisplayN(tile.Index + 1)
											if tile.Index < len(mInfos) {
												lbl = fmt.Sprintf("%s · %d×%d", lbl, mInfos[tile.Index].Width, mInfos[tile.Index].Height)
											}
											ui.Column().Key(tkey+"-wait").Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H), style.Background(style.RGB(20, 20, 22)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
												ui.Text(lbl).Style(style.FontSize(12), style.TextColor(style.RGBA(255, 255, 255, 0.8)))
											})
										}
										ui.Box().Key(tkey+"-seam").Style(style.Position(style.Absolute), style.Left(tile.X), style.Top(tile.Y), style.Width(tile.W), style.Height(tile.H), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.16))).PassThrough(true)
									}
								} else if bm != nil {
									ui.Image(bm).Key("mob-vbmp").Style(style.Position(style.Absolute), style.Left(ox), style.Top(oy), style.Width(pw), style.Height(ph))
								}
								if !p.HidePointer && pw > 0 && ph > 0 {
									csz := p.CursorSize
									if csz <= 0 {
										csz = 16
									}
									picOX, picOY, picW, picH := ox, oy, pw, ph
									ui.Box().Key("mob-vcur").Style(
										style.Position(style.Absolute),
										style.Left(func() style.Length {
											cur := u.curSig.Get()
											return style.Px(picOX + cur[0]*picW - csz/2)
										}),
										style.Top(func() style.Length {
											cur := u.curSig.Get()
											return style.Px(picOY + cur[1]*picH - csz/2)
										}),
										style.Width(csz), style.Height(csz), style.Radius(csz/2),
										style.Background(style.RGBA(255, 255, 255, 0.85)),
										style.BorderWidth(2), style.BorderColor(mc.Primary),
									).PassThrough(true)
								}
							})
							return
						}
						switch {
						case state != "":
							ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(24), style.Gap(12)).Children(func() {
								ui.Text(state).Style(style.TextColor(style.RGB(255, 255, 255)), style.TextAlign(style.Center))
								m3FilledButton(mc, "mob-vreconn", L.MobileTryAgain(), false).OnClick(func() {
									v.redial("", false)
								})
							})
						case !hasPicture:
							waitTxt, _ := viewerWaitText(host.Video, stStart.Placeholder)
							ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(24), style.Gap(12)).Children(func() {
								if stStart.Placeholder == "asleep" || asleep {
									ui.Text(L.MobileHostAsleep()).Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(style.RGB(255, 255, 255)))
									m3FilledButton(mc, "mob-vwake-now", L.MobileActionWake(), false).OnClick(func() {
										v.sendControl(map[string]any{"type": "action", "action": "wake"})
										a.setToast(L.MobileWakeSent(), false)
									})
								} else {
									busyMarkIn(waitTxt, busySizeLarge, style.RGB(255, 255, 255))
									ui.Text(waitTxt).Style(style.TextColor(style.RGB(255, 255, 255)), style.TextAlign(style.Center))
								}
							})
						}
					})

					// Dedicated touch/pointer hit layer beneath overlay controls so toolbar
					// and status buttons receive clicks without stage swallowing pointer down.
					hitLayer := ui.Box().Key("mob-vhit-"+v.tabKey()).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0))
					hitLayer.OnTouch(func(te ui.Touch) {
						if touchMode || blocked() {
							return
						}
						now := time.Now()
						switch te.Phase {
						case ui.TouchBegan:
							u.pad.Down(int(te.ID), te.X, te.Y, now)
						case ui.TouchMoved:
							u.pad.Move(int(te.ID), te.X, te.Y, now)
						case ui.TouchEnded:
							u.pad.Up(int(te.ID), now)
						case ui.TouchCanceled:
							u.pad.Cancel(int(te.ID))
						}
					})
					hitLayer.OnScroll(func(ev ui.ScrollEvent) bool {
						if blocked() {
							return false
						}
						dx, dy := wheelNotches(remoteEv{kind: evScroll, dx: ev.DX, dy: ev.DY, precise: ev.Precise})
						sink.Scroll(dx, dy)
						return true
					})
					hitLayer.OnPinch(func(ev ui.Pinch) {
						if blocked() {
							return
						}
						sink.Pinch(ev.Scale, ev.X, ev.Y, 0, 0)
					})
					localPointer := func() bool {
						if ms.host != nil || blocked() {
							return false
						}
						v.mu.Lock()
						defer v.mu.Unlock()
						return v.control
					}
					hitLayer.OnPointer(func(ev ui.PointerEvent) {
						if !localPointer() {
							return
						}
						if touchMode || ev.Pointer != ui.PointerTouch {
							if ev.Kind == ui.PointerRelease || ev.Kind == ui.PointerCancel {
								u.localButton(ev, sink)
								return
							}
							if fx, fy, disp, ok := mapDirectPoint(ev.X, ev.Y); ok {
								if ev.Kind == ui.PointerPress {
									u.localButton(ev, sink)
								} else {
									v.queue(inputEvent{Kind: "pointer", Action: "move", Button: max(ev.Button, 0), X: fx, Y: fy, Display: disp})
								}
							}
							return
						}
						now := time.Now()
						switch ev.Kind {
						case ui.PointerPress:
							u.pad.Down(0, ev.X, ev.Y, now)
						case ui.PointerMove:
							u.pad.Move(0, ev.X, ev.Y, now)
						case ui.PointerRelease:
							u.pad.Up(0, now)
						case ui.PointerCancel:
							u.pad.Cancel(0)
						}
					})
					hitLayer.OnPointerMove(func(x, y float32) {
						if !localPointer() {
							return
						}
						if fx, fy, disp, ok := mapDirectPoint(x, y); ok {
							v.queue(inputEvent{Kind: "pointer", Action: "move", X: fx, Y: fy, Display: disp})
						}
					})

					// Video diagnostics overlay when enabled (subscribes only to v.statsRev).
					if p.VideoOverlay {
						ui.Dynamic(func() {
							v.statsRev.Get()
							v.mu.Lock()
							stStart, dec, host := v.start, v.decoder, v.host
							fps, kbps, ttff := v.fps, v.kbps, v.firstFrameMS
							v.mu.Unlock()
							if stStart.Codec == "" {
								return
							}
							hwTag := "SW"
							if dec.hardware {
								hwTag = "HW"
							}
							info := fmt.Sprintf("%s · %s (%s) · %d×%d · %.0f fps · %.1f Mbps · RTT %d ms · Enc %d ms · TTFF %d ms",
								codecLabel(stStart.Codec), dec.name, hwTag, stStart.Width, stStart.Height, fps, kbps/1000.0, host.DelayMS, host.EncodeMS, ttff)
							ui.Text(info).Style(style.Position(style.Absolute), style.Left(8), style.Bottom(8), style.Padding(4, 8), style.Radius(8), style.Background(style.RGBA(0, 0, 0, 0.72)), style.TextColor(style.RGB(235, 240, 245)), style.FontSize(11), style.FontFeatures("tnum"))
						})
					}

					// Reset zoom pill (> 1.05x).
					a.mobileStageZoomResetPill(mc, "mob-vzoom-reset", u, zoomRectSig)

					// Floating collapsible toolbar.
					a.mobileFloatingToolbar(mc, v.tabKey(), u, stage, barRectSig, func() {
						u.kbAutoOpened = false
						u.kbOpen = !u.kbOpen
						if u.kbOpen {
							ms.typeTextOpen = false
							stage.Focus()
						}
						u.bump()
						ms.bump()
					}, func() {
						ms.menuSheetOpen = true
						ms.bump()
					})
				})

				if laptopActive && creaseH > 0 {
					ui.Box().Key("mob-vcrease-"+v.tabKey()).Style(style.Width(style.Fill), style.Height(creaseH), style.NoShrink(true), style.Background(style.RGB(0, 0, 0)))
				}

				// On-screen keyboard (dedicated laptop deck below hinge in laptop mode, else dock on demand).
				if u.kbOpen || laptopActive {
					target := "Kyokai · " + L.ViewerKeyboardMap()
					if v.kvm {
						target = L.ServiceNanokvm()
					}
					u.kb.View("mob-kb-"+v.tabKey(), winW, MobileKeyboardOptions{
						TargetLabel: target,
						HostOS:      effOS,
						OSPicked:    osOverride != "",
						AutoLabel:   L.MobileAuto(),
						Split:       p.SplitKeyboard && !laptopActive,
						Laptop:      laptopActive,
						DeckHeight:  deckH,
						UseSafeArea: useSafe,
						NativeTouch: ms.host != nil,
						Colors:      &mc,
						Dispatch:    a.later,
						OnOSPick: func(choice string) {
							a.setMobileKeyboardOS(kbKey, choice)
						},
						OnSplit: func(sp bool) {
							a.mu.Lock()
							pr := a.prefs
							a.mu.Unlock()
							pr.SplitKeyboard = sp
							a.setPrefs(pr)
						},
						OnHide: func() {
							u.kbOpen = false
							u.kbAutoOpened = false
							u.bump()
							ms.bump()
						},
						OnSpecial: func(action string) bool {
							if action == "ctrl_alt_del" {
								v.sendControl(map[string]any{"type": "action", "action": "ctrl-alt-del"})
								return true
							}
							return false
						},
						OnTypeText: func() {
							u.kbOpen = false
							u.kbAutoOpened = false
							u.bump()
							ms.typeTextValue = ""
							ms.typeTextOpen = true
							ms.bump()
						},
						Send: sendScan,
					})
				} else {
					u.kb.padRect = ui.Rect{}
				}

				// Sync Android native TouchBridge capture & exclusion rects reactively.
				ui.Effect(func() {
					_ = stageSize.Get()
					barRect := barRectSig.Get()
					zoomRect := zoomRectSig.Get()
					ms.rev.Get()
					v.rev.Get()
					if ms.activeSession != v.tabKey() {
						return
					}
					sb := stage.LayoutBounds()
					stageBounds = sb
					v.mu.Lock()
					stState := v.state
					hasPic := (v.bm != nil && v.start.Placeholder == "") || (len(v.watched) >= 2 && (v.hasAnyStreamBitmapLocked() || len(multiTiles) > 0))
					v.mu.Unlock()
					canCapture := !blocked() && stState == "" && hasPic && sb.W > 0 && sb.H > 0
					var padRect ui.Rect
					if u.kbOpen || laptopActive {
						padRect = u.kb.padRect
					}
					a.mobileUpdateTouchCapture(canCapture, sb, padRect, barRect, zoomRect, func(rt androidhost.RawTouch) {
						if blocked() {
							return
						}
						now := time.Now()
						if rt.Zone == 2 {
							mobileZone2Touch(u, u.kb.padRect, rt, now)
							return
						}
						lx := float32(rt.X) - stageBounds.X
						ly := float32(rt.Y) - stageBounds.Y
						if rt.Kind == "mouse" || touchMode {
							fx, fy, disp, ok := mapDirectPoint(lx, ly)
							if !ok {
								return
							}
							v.mu.Lock()
							may := v.control
							v.mu.Unlock()
							if may {
								btn, ok := u.pointerButton(rt)
								if !ok {
									return
								}
								switch rt.Phase {
								case "down":
									v.queue(inputEvent{Kind: "pointer", Action: "down", Button: btn, X: fx, Y: fy, Display: disp})
								case "move":
									v.queue(inputEvent{Kind: "pointer", Action: "move", Button: btn, X: fx, Y: fy, Display: disp})
								case "up", "cancel":
									v.queue(inputEvent{Kind: "pointer", Action: "up", Button: btn, X: fx, Y: fy, Display: disp})
								}
							}
							return
						}
						switch rt.Phase {
						case "down":
							u.pad.Down(rt.ID, lx, ly, now)
						case "move":
							u.pad.Move(rt.ID, lx, ly, now)
						case "up":
							u.pad.Up(rt.ID, now)
						case "cancel":
							u.pad.Cancel(rt.ID)
						}
					})
				})
			})
		})
	})
}

func (a *App) setMobileKeyboardOS(kbKey, choice string) {
	a.mu.Lock()
	p := a.prefs
	a.mu.Unlock()
	m := make(map[string]string, len(p.KeyboardOS)+1)
	for k, val := range p.KeyboardOS {
		m[k] = val
	}
	if choice == "" {
		delete(m, kbKey)
	} else {
		m[kbKey] = choice
	}
	p.KeyboardOS = m
	a.setPrefs(p)
}

// mobileFloatingToolbar renders either the collapsed draggable edge handle or
// the Material 3 pill toolbar inside stage, keeping u.lastBarRect and barRectSig
// synchronized for TouchBridge hit exclusion.
func (a *App) mobileFloatingToolbar(mc mobileColors, key string, u *mobileViewerUI, stage ui.Element, barRectSig *ui.Signal[ui.Rect], onKB, onMenu func()) {
	c := ui.Current()
	u.ensureSigs()
	stageSize := stage.Size()

	ui.Dynamic(func() {
		u.rev.Get()
		_ = stageSize.Get()
		winSz := c.Size().Get()
		sb := stage.LayoutBounds()
		areaW, areaH := sb.W, sb.H
		if areaW <= 0 {
			areaW = winSz.Width
		}
		if areaH <= 0 {
			areaH = winSz.Height
		}

		if u.barFolded {
			maxX := max(areaW-56, 0)
			maxY := max(areaH-56, 0)
			sizeChanged := abs32(u.barAreaW-areaW) > 1 || abs32(u.barAreaH-areaH) > 1
			if !u.barOffsetInit || (sizeChanged && !u.barDragging.Peek()) {
				u.barOffset = ui.Point{
					X: 6 + min(max(u.dragHandle.X, 0), 1)*maxX,
					Y: 6 + min(max(u.dragHandle.Y, 0), 1)*maxY,
				}
				u.barOffsetInit = true
				u.barAreaW, u.barAreaH = areaW, areaH
			}
			offSig := ui.NewSignal(u.barOffset)
			shownSig := ui.NewSignal(u.barOffset)
			snapEdge := func(pt ui.Point) ui.Point {
				nx := float32(0)
				if maxX > 0 {
					nx = min(max((pt.X-6)/maxX, 0), 1)
				}
				ny := float32(0)
				if maxY > 0 {
					ny = min(max((pt.Y-6)/maxY, 0), 1)
				}
				dLeft, dRight, dTop, dBot := nx, 1-nx, ny, 1-ny
				switch min(dLeft, dRight, dTop, dBot) {
				case dTop:
					ny = 0
				case dBot:
					ny = 1
				case dLeft:
					nx = 0
				case dRight:
					nx = 1
				}
				return ui.Point{X: 6 + nx*maxX, Y: 6 + ny*maxY}
			}
			hb := ui.ButtonBase().Key("mob-bar-handle-"+key).Style(
				style.Position(style.Absolute), style.Left(0), style.Top(0),
				style.Width(44), style.Height(44), style.Radius(22),
				style.Background(mc.SurfaceHighest.Alpha(0.92)),
				style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.55)),
				style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 14, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}),
				style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip),
			).Label(L.MobileA11yShowToolbar())
			mobile.Ink(hb)
			hb.Draggable(offSig, ui.DraggableOptions{
				Bounds:   &ui.Rect{X: 6, Y: 6, W: maxX, H: maxY},
				Rigid:    true,
				Snap:     snapEdge,
				Dragging: u.barDragging,
				Shown:    shownSig,
				OnDragEnd: func(_ ui.Point) {
					at := offSig.Peek()
					u.barOffset = at
					if maxX > 0 && maxY > 0 {
						nx := min(max((at.X-6)/maxX, 0), 1)
						ny := min(max((at.Y-6)/maxY, 0), 1)
						u.dragHandle = ui.Point{X: nx, Y: ny}
					}
				},
				OnSettle: func(at ui.Point) {
					u.barOffset = at
					if maxX > 0 && maxY > 0 {
						nx := min(max((at.X-6)/maxX, 0), 1)
						ny := min(max((at.Y-6)/maxY, 0), 1)
						u.dragHandle = ui.Point{X: nx, Y: ny}
						a.mu.Lock()
						pr := a.prefs
						a.mu.Unlock()
						if pr.ToolbarHandle == nil || abs32(nx-pr.ToolbarHandle[0]) > 0.005 || abs32(ny-pr.ToolbarHandle[1]) > 0.005 {
							pair := [2]float32{nx, ny}
							pr.ToolbarHandle = &pair
							a.setPrefs(pr)
						}
					}
					sbNow := stage.LayoutBounds()
					rect := ui.Rect{X: sbNow.X + at.X - 6, Y: sbNow.Y + at.Y - 6, W: 56, H: 56}
					u.lastBarRect = rect
					if barRectSig != nil {
						barRectSig.Set(rect)
					}
				},
			})
			hb.Children(func() {
				ui.Icon(barUnfold).Style(style.FontSize(20), style.TextColor(mc.OnSurface))
			})
			hb.OnClick(func() {
				mygo.Haptics.Light()
				u.barFolded = false
				u.bump()
			})
			hbSize := hb.Size()
			type handleTrack struct {
				pos ui.Point
				off ui.Point
				sz  ui.Size
				hb  ui.Size
			}
			ui.Watch(func() handleTrack {
				return handleTrack{pos: shownSig.Get(), off: offSig.Get(), sz: stageSize.Get(), hb: hbSize.Get()}
			}, func(tr, _ handleTrack) {
				u.barOffset = tr.off
				sbNow := stage.LayoutBounds()
				rect := ui.Rect{
					X: sbNow.X + tr.pos.X - 6,
					Y: sbNow.Y + tr.pos.Y - 6,
					W: 56,
					H: 56,
				}
				u.lastBarRect = rect
				if barRectSig != nil {
					barRectSig.Set(rect)
				}
			})
			return
		}

		slots := 4
		wantW := float32(slots)*50 + 20
		barW := wantW
		barLeft := float32(12)
		if areaW > 0 {
			barW = min(wantW, max(areaW-24, 200))
			barLeft = max((areaW-barW)/2, 12)
		}
		bar := ui.Row().Key("mob-bar-"+key).Style(style.Position(style.Absolute), style.Top(10), style.Left(barLeft), style.Width(barW), style.Height(48), style.Padding(0, 8, 0, 8), style.Radius(24), style.Background(mc.SurfaceHighest.Alpha(0.92)), style.BorderWidth(1), style.BorderColor(mc.OutlineVariant.Alpha(0.55)), style.Shadow(style.BoxShadow{X: 0, Y: 4, Blur: 14, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}), style.Align(style.Center), style.Justify(style.SpaceBetween))
		btn := func(id, label string, icon *ui.SVG, active bool, tap func()) {
			fg := mc.OnSurface
			bg := style.Transparent
			if active {
				fg = mc.OnPrimaryContainer
				bg = mc.PrimaryContainer
			}
			b := ui.ButtonBase().Key("mob-tb-"+id+"-"+key).Style(style.Width(44), style.Height(38), style.Radius(19), style.Background(bg), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip)).Label(label)
			mobile.Ink(b)
			b.Children(func() {
				ui.Icon(icon).Style(style.FontSize(19), style.TextColor(fg))
			})
			b.OnClick(func() {
				mygo.Haptics.Light()
				tap()
			})
		}
		bar.Children(func() {
			btn("back", L.TourBack(), mobBackIcon, false, func() {
				a.selectMobileSession("")
			})
			btn("kb", L.MobileKeyboard(), barKeyboard, u.kbOpen, onKB)
			btn("fold", L.MobileA11yHideToolbar(), barFold, false, func() {
				u.barFolded = true
				u.bump()
			})
			btn("more", L.MobileMore(), rowMore, false, onMenu)
		})
		rect := ui.Rect{
			X: sb.X + barLeft - 4,
			Y: sb.Y + 6,
			W: barW + 8,
			H: 56,
		}
		u.lastBarRect = rect
		barSize := bar.Size()
		if barRectSig != nil {
			ui.Watch(func() [2]ui.Size {
				return [2]ui.Size{stageSize.Get(), barSize.Get()}
			}, func(_, _ [2]ui.Size) {
				r := rect
				if bb := bar.LayoutBounds(); bb.W > 0 && bb.H > 0 {
					r = ui.Rect{X: bb.X - 4, Y: bb.Y - 4, W: bb.W + 8, H: bb.H + 8}
				}
				u.lastBarRect = r
				barRectSig.Set(r)
			})
		}
	})
}

// ---- RDP / VNC Mobile Viewer ------------------------------------------------

type deskTouchpadSink struct {
	sc    *screenClient
	ui    *mobileViewerUI
	fbW   int
	fbH   int
	viewW float32
	viewH float32
	btns  uint8
}

func (s *deskTouchpadSink) Move(dx, dy float32) {
	w, h := float32(max(s.fbW, 1)), float32(max(s.fbH, 1))
	s.ui.curX = min(max(s.ui.curX+dx/w, 0), 1)
	s.ui.curY = min(max(s.ui.curY+dy/h, 0), 1)
	if s.sc.desk != nil && s.fbW > 0 && s.fbH > 0 {
		px := int(s.ui.curX * float32(s.fbW-1))
		py := int(s.ui.curY * float32(s.fbH-1))
		_ = s.sc.desk.pointer(px, py, s.btns)
	}
	if s.sc.s != nil && s.sc.s.app != nil {
		nx, ny := s.ui.curX, s.ui.curY
		s.sc.s.app.later(func() { s.ui.setCur(nx, ny) })
	}
}

func (s *deskTouchpadSink) Button(button int, down bool) {
	bit := map[int]uint8{0: 1, 1: 4, 2: 2}[button]
	if down {
		s.btns |= bit
	} else {
		s.btns &^= bit
	}
	if s.sc.desk != nil && s.fbW > 0 && s.fbH > 0 {
		px := int(s.ui.curX * float32(s.fbW-1))
		py := int(s.ui.curY * float32(s.fbH-1))
		_ = s.sc.desk.pointer(px, py, s.btns)
	}
}

func (s *deskTouchpadSink) Scroll(dx, dy float32) {
	if s.sc.desk != nil && s.fbW > 0 && s.fbH > 0 {
		px := int(s.ui.curX * float32(s.fbW-1))
		py := int(s.ui.curY * float32(s.fbH-1))
		_ = s.sc.desk.scroll(px, py, float64(dx*20), float64(dy*20), true)
	}
}

func (s *deskTouchpadSink) Pinch(scale, focalX, focalY, panX, panY float32) {
	z := s.ui.zoom
	if z.Scale <= 0 {
		z.Scale = 1
	}
	next := min(max(z.Scale*scale, 1.0), 5.0)
	k := next / z.Scale
	cx := focalX - s.viewW/2
	cy := focalY - s.viewH/2
	z.X = cx - (cx-z.X)*k + panX
	z.Y = cy - (cy-z.Y)*k + panY
	z.Scale = next
	mx := s.viewW * (z.Scale - 1) / 2
	my := s.viewH * (z.Scale - 1) / 2
	z.X = min(max(z.X, -mx), mx)
	z.Y = min(max(z.Y, -my), my)
	s.ui.zoom = z
	if s.sc.s != nil && s.sc.s.app != nil {
		s.sc.s.app.later(func() { s.ui.setZoom(z) })
	}
}

// mobileDesktopServiceViewer keeps the active client mounted across theme changes.
func (a *App) mobileDesktopServiceViewer(s *serviceTab) {
	c := ui.Current()
	ms := a.mobile
	s.ensureSigs()

	// The connection screen tracks the theme here. Once connected, the
	// viewer's layout key already tracks it without rebinding the touchpad.
	type screenKey struct {
		client *screenClient
		dark   bool
	}
	ui.DynamicOn(func() screenKey {
		s.rev.Get()
		a.uiRev.Get()
		s.mu.Lock()
		phase, client := s.phase, s.client
		s.mu.Unlock()
		sc, ok := client.(*screenClient)
		if phase != svcRunning || !ok || sc == nil {
			return screenKey{dark: c.Theme().Dark}
		}
		return screenKey{client: sc}
	}, func(k screenKey) {
		sc := k.client
		if sc == nil {
			mc := a.mobilePaletteForDark(k.dark)
			a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)
			ui.Column().Key("mob-sconn-"+s.tabKey()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(mc.Surface)).Children(func() {
				m3TopBar(mc, mobile.TopBarOptions{
					Title: s.title,
					Leading: func() {
						m3IconButton("mob-sc-back", mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.selectMobileSession("")
						})
					},
					Trailing: func() {
						m3IconButton("mob-sc-disc", paneClose, L.MobileDisconnect(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
							s.disconnect()
							a.selectMobileSession("")
						})
					},
				})
				s.view()
			})
			return
		}

		sc.ensureSigs()
		sink := &deskTouchpadSink{sc: sc}
		u := a.mobileEnsureViewerUI(s.tabKey(), sink)
		u.ensureSigs()
		sink.ui = u

		sendScan := func(code uint32, down, _ bool) {
			if sc.desk == nil {
				return
			}
			if s.service == serviceVNC {
				sym := KeysymFor(code, u.kb.ShiftActive())
				_ = sc.desk.key(remoteKey{scan: code, sym: sym}, down)
			} else {
				_ = sc.desk.key(remoteKey{scan: code}, down)
			}
		}

		var dOx, dOy, dPw, dPh float32
		var dBounds ui.Rect
		var fbW, fbH int
		barRectSig := ui.NewSignal(ui.Rect{})
		zoomRectSig := ui.NewSignal(ui.Rect{})

		// Watch coarse framebuffer size changes so evalMobileAutoKeyboard runs
		// when the first RDP/VNC frame arrives or the remote desktop resizes.
		ui.Watch(func() [2]int {
			sc.rev.Get()
			sc.mu.Lock()
			fb := sc.fb
			sc.mu.Unlock()
			if fb == nil {
				return [2]int{}
			}
			return [2]int{fb.Width, fb.Height}
		}, func(cur, prev [2]int) {
			if cur != prev && cur[0] > 0 && cur[1] > 0 {
				u.bump()
			}
		})

		layoutKeyFn := func() mobileViewerLayoutKey {
			u.rev.Get()
			a.prefsRev.Get()
			ms.rev.Get()
			sz := c.Size().Get()
			insets := c.SafeArea().Get()
			winW, winH := sz.Width, sz.Height
			topSafe, rightSafe, botSafe, leftSafe := insets.Top, insets.Right, insets.Bottom, insets.Left
			nonIMESafeBot := botSafe
			if handset.KeyboardVisible(nonIMESafeBot) {
				nonIMESafeBot = 0
			}
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()
			spd := p.PointerSpeed
			if spd <= 0 {
				spd = 1.6
			}
			u.pad.SetSpeed(spd)
			u.kb.pad.SetSpeed(spd)

			sc.mu.Lock()
			fb := sc.fb
			sc.mu.Unlock()
			if fb != nil {
				fbW, fbH = fb.Width, fb.Height
			}
			sink.fbW, sink.fbH = fbW, fbH

			laptopActive := p.LaptopMode && ms.posture.HalfOpened && ms.posture.Orientation != "vertical"
			useSafe := p.LaptopSafeArea == nil || *p.LaptopSafeArea

			availW := max(winW-leftSafe-rightSafe, 0)
			availH := max(winH-topSafe-nonIMESafeBot, 0)
			if !ms.typeTextOpen {
				a.evalMobileAutoKeyboard(u, availW, availH, fbW, fbH, p.SplitKeyboard, p.autoKeyboardOn(), laptopActive)
			}

			kbKey := s.device + ":" + s.service
			osOverride := p.KeyboardOS[kbKey]
			defaultOS := a.deviceOS(s.device)
			if s.service == serviceRDP && defaultOS == "" {
				defaultOS = "windows"
			}
			effOS := NormalizeHostOS(osOverride, defaultOS, false)
			return mobileViewerLayoutKey{
				dark:         c.Theme().Dark,
				kbOpen:       u.kbOpen,
				laptopActive: laptopActive,
				useSafe:      useSafe,
				split:        p.SplitKeyboard && !laptopActive,
				effOS:        effOS,
				osPicked:     osOverride != "",
				videoOverlay: p.VideoOverlay,
				pictureTop:   p.PictureTop,
				winW:         int(math.Round(float64(winW))),
				winH:         int(math.Round(float64(winH))),
				topS:         int(math.Round(float64(topSafe))),
				rightS:       int(math.Round(float64(rightSafe))),
				botS:         int(math.Round(float64(nonIMESafeBot))),
				leftS:        int(math.Round(float64(leftSafe))),
				hingeT:       ms.posture.HingeTop,
				hingeB:       ms.posture.HingeBottom,
			}
		}
		ui.DynamicOn(layoutKeyFn, func(lk mobileViewerLayoutKey) {
			winW, winH := float32(lk.winW), float32(lk.winH)
			topSafe, rightSafe, nonIMESafeBot, leftSafe := float32(lk.topS), float32(lk.rightS), float32(lk.botS), float32(lk.leftS)
			mc := a.mobilePaletteForDark(lk.dark)
			laptopActive := lk.laptopActive
			useSafe := lk.useSafe
			effOS := lk.effOS
			osOverride := ""
			if lk.osPicked {
				osOverride = effOS
			}
			kbKey := s.device + ":" + s.service
			a.mu.Lock()
			p := a.prefs
			a.mu.Unlock()

			var stageH, creaseH, deckH float32
			if laptopActive {
				stageH, creaseH, deckH = mobileLaptopGeometry(winH, topSafe, nonIMESafeBot, ms.posture, u.dipScale, useSafe)
			}

			rootCol := ui.Column().Key("mob-dsvc-"+s.tabKey()).Style(
				style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(0, 0, 0)),
				mobileViewerRootMargin(topSafe, rightSafe, nonIMESafeBot, leftSafe, laptopActive, useSafe),
			)
			rootCol.Children(func() {
				stageAttrs := []style.Attr{
					style.Width(style.Fill), style.Overflow(style.Clip),
				}
				if laptopActive {
					stageAttrs = append(stageAttrs, style.Height(stageH), style.NoShrink(true))
				} else {
					stageAttrs = append(stageAttrs, style.Grow(1), style.Basis(0), style.MinHeight(0))
				}
				stage := ui.Box().Key("mob-dstage-" + s.tabKey()).Style(stageAttrs...).
					Role(ui.RoleImage).Label(L.MobileA11yRemoteScreen(s.name)).Focusable()
				stage.Draw(func(pt *ui.Painter, _ ui.Rect) { u.dipScale = pt.Scale() })
				blocked := ms.bindStage(stage, s.tabKey(), u, sink, sendScan)
				stageSize := stage.Size()

				stage.Children(func() {
					ui.Dynamic(func() {
						_ = stageSize.Get()
						sc.rev.Get()
						sc.mu.Lock()
						bm, curFB := sc.bm, sc.fb
						sc.mu.Unlock()
						if curFB != nil {
							fbW, fbH = curFB.Width, curFB.Height
						}
						sink.fbW, sink.fbH = fbW, fbH

						bounds := stage.LayoutBounds()
						dBounds = bounds
						sink.viewW, sink.viewH = bounds.W, bounds.H
						ox, oy, pw, ph := pictureBox(bounds, fbW, fbH)
						if p.PictureTop {
							oy = 0
						}
						dOx, dOy, dPw, dPh = ox, oy, pw, ph

						// Dynamic RDP/VNC resolution matching on rotation / foldable resize / laptop half-open.
						// Clamp proportionally to 3840x2160 BEFORE comparing against (fbW, fbH) so
						// portrait QHD+ phones never enter an infinite resize loop.
						if (s.service == serviceRDP || s.service == serviceVNC) && bounds.W > 200 && bounds.H > 120 && sc.desk != nil {
							scFactor := max(u.dipScale, 1)
							wantW := int(bounds.W * scFactor)
							wantH := int(bounds.H * scFactor)
							if wantW > 3840 || wantH > 2160 {
								scaleDown := min(3840.0/float64(max(wantW, 1)), 2160.0/float64(max(wantH, 1)))
								wantW = int(float64(wantW) * scaleDown)
								wantH = int(float64(wantH) * scaleDown)
							}
							wantW = max((wantW/2)*2, 200)
							wantH = max((wantH/2)*2, 200)
							if absInt(wantW-fbW) > 64 || absInt(wantH-fbH) > 64 {
								cfg := remotedesk.DisplayConfig{
									Width:     wantW,
									Height:    wantH,
									Scale:     remotedesk.SnapScaleFromFactor(float64(scFactor)),
									AutoScale: true,
								}
								sc.mu.Lock()
								changed := cfg != sc.lastReq
								if changed {
									sc.lastReq = cfg
								}
								sc.mu.Unlock()
								if changed {
									desk := sc.desk
									go func() { _ = desk.setDisplay(cfg) }()
								}
							}
						}

						if bm == nil {
							ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								busyMarkIn(L.MobileWaitingForPicture(), busySizeLarge, style.RGB(255, 255, 255))
							})
							return
						}
						csz := p.CursorSize
						if csz <= 0 {
							csz = 16
						}
						picOX, picOY, picW, picH := ox, oy, pw, ph
						ui.Box().Style(
							style.Width(style.Fill), style.Height(style.Fill),
							style.X(func() float32 { return u.zoomSig.Get().X }),
							style.Y(func() float32 { return u.zoomSig.Get().Y }),
							style.Scale(func() float32 { return max(u.zoomSig.Get().Scale, 1) }),
						).Children(func() {
							ui.Image(bm).Key("mob-dbmp-"+s.tabKey()).Style(style.Position(style.Absolute), style.Left(picOX), style.Top(picOY), style.Width(picW), style.Height(picH))
							ui.Box().Style(
								style.Position(style.Absolute),
								style.Left(func() style.Length {
									cur := u.curSig.Get()
									return style.Px(picOX + cur[0]*picW - csz/2)
								}),
								style.Top(func() style.Length {
									cur := u.curSig.Get()
									return style.Px(picOY + cur[1]*picH - csz/2)
								}),
								style.Width(csz), style.Height(csz), style.Radius(csz/2),
								style.Background(style.RGBA(255, 255, 255, 0.85)),
								style.BorderWidth(2), style.BorderColor(mc.Primary),
							).PassThrough(true)
						})
					})
					sc.clipNote.view()

					hitLayer := ui.Box().Key("mob-dhit-"+s.tabKey()).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0))
					hitLayer.OnTouch(func(te ui.Touch) {
						if p.PointerMode == "touch" || blocked() {
							return
						}
						now := time.Now()
						switch te.Phase {
						case ui.TouchBegan:
							u.pad.Down(int(te.ID), te.X, te.Y, now)
						case ui.TouchMoved:
							u.pad.Move(int(te.ID), te.X, te.Y, now)
						case ui.TouchEnded:
							u.pad.Up(int(te.ID), now)
						case ui.TouchCanceled:
							u.pad.Cancel(int(te.ID))
						}
					})
					hitLayer.OnScroll(func(ev ui.ScrollEvent) bool {
						if blocked() {
							return false
						}
						dx, dy := wheelNotches(remoteEv{kind: evScroll, dx: ev.DX, dy: ev.DY, precise: ev.Precise})
						sink.Scroll(dx, dy)
						return true
					})
					hitLayer.OnPinch(func(ev ui.Pinch) {
						if blocked() {
							return
						}
						sink.Pinch(ev.Scale, ev.X, ev.Y, 0, 0)
					})
					hitLayer.OnPointer(func(ev ui.PointerEvent) {
						if ms.host != nil || blocked() {
							return
						}
						if p.PointerMode == "touch" && dPw > 0 && dPh > 0 && sc.desk != nil {
							nx := min(max((ev.X-dOx)/dPw, 0), 1)
							ny := min(max((ev.Y-dOy)/dPh, 0), 1)
							u.setCur(nx, ny)
							switch ev.Kind {
							case ui.PointerPress, ui.PointerRelease, ui.PointerCancel:
								u.localButton(ev, sink)
							case ui.PointerMove:
								if fbW > 0 && fbH > 0 {
									px := int(nx * float32(fbW-1))
									py := int(ny * float32(fbH-1))
									_ = sc.desk.pointer(px, py, sink.btns)
								}
							}
							return
						}
						now := time.Now()
						switch ev.Kind {
						case ui.PointerPress:
							u.pad.Down(0, ev.X, ev.Y, now)
						case ui.PointerMove:
							u.pad.Move(0, ev.X, ev.Y, now)
						case ui.PointerCancel:
							u.pad.Cancel(0)
						case ui.PointerRelease:
							u.pad.Up(0, now)
						}
					})

					a.mobileStageZoomResetPill(mc, "mob-dzoom-reset", u, zoomRectSig)

					a.mobileFloatingToolbar(mc, s.tabKey(), u, stage, barRectSig, func() {
						u.kbAutoOpened = false
						u.kbOpen = !u.kbOpen
						if u.kbOpen {
							ms.typeTextOpen = false
							stage.Focus()
						}
						u.bump()
						ms.bump()
					}, func() {
						ms.menuSheetOpen = true
						ms.bump()
					})
				})

				if laptopActive && creaseH > 0 {
					ui.Box().Key("mob-dcrease-"+s.tabKey()).Style(style.Width(style.Fill), style.Height(creaseH), style.NoShrink(true), style.Background(style.RGB(0, 0, 0)))
				}

				if u.kbOpen || laptopActive {
					lbl := L.ServiceRDP()
					if s.service == serviceVNC {
						lbl = L.ServiceVNC()
					}
					u.kb.View("mob-dkb-"+s.tabKey(), winW, MobileKeyboardOptions{
						TargetLabel: lbl,
						HostOS:      effOS,
						OSPicked:    osOverride != "",
						AutoLabel:   L.MobileAuto(),
						Split:       p.SplitKeyboard && !laptopActive,
						Laptop:      laptopActive,
						DeckHeight:  deckH,
						UseSafeArea: useSafe,
						NativeTouch: ms.host != nil,
						Colors:      &mc,
						Dispatch:    a.later,
						OnOSPick:    func(ch string) { a.setMobileKeyboardOS(kbKey, ch) },
						OnSplit: func(sp bool) {
							a.mu.Lock()
							pr := a.prefs
							a.mu.Unlock()
							pr.SplitKeyboard = sp
							a.setPrefs(pr)
						},
						OnHide: func() {
							u.kbOpen = false
							u.kbAutoOpened = false
							u.bump()
							ms.bump()
						},
						OnSpecial: func(act string) bool {
							if act == "ctrl_alt_del" {
								sc.ctrlAltDel()
								return true
							}
							return false
						},
						OnTypeText: func() {
							u.kbOpen = false
							u.kbAutoOpened = false
							u.bump()
							ms.typeTextValue = ""
							ms.typeTextOpen = true
							ms.bump()
						},
						Send: sendScan,
					})
				} else {
					u.kb.padRect = ui.Rect{}
				}

				ui.Effect(func() {
					_ = stageSize.Get()
					barRect := barRectSig.Get()
					zoomRect := zoomRectSig.Get()
					ms.rev.Get()
					sc.rev.Get()
					if ms.activeSession != s.tabKey() {
						return
					}
					sb := stage.LayoutBounds()
					dBounds = sb
					sc.mu.Lock()
					hasBM := sc.bm != nil
					sc.mu.Unlock()
					canCapture := !blocked() && hasBM && sb.W > 0 && sb.H > 0
					var padRect ui.Rect
					if u.kbOpen || laptopActive {
						padRect = u.kb.padRect
					}
					a.mobileUpdateTouchCapture(canCapture, sb, padRect, barRect, zoomRect, func(rt androidhost.RawTouch) {
						if blocked() {
							return
						}
						now := time.Now()
						if rt.Zone == 2 {
							mobileZone2Touch(u, u.kb.padRect, rt, now)
							return
						}
						lx := float32(rt.X) - dBounds.X
						ly := float32(rt.Y) - dBounds.Y
						if rt.Kind == "mouse" || p.PointerMode == "touch" {
							if dPw <= 0 || dPh <= 0 || sc.desk == nil || fbW <= 0 || fbH <= 0 {
								return
							}
							nx := min(max((lx-dOx)/dPw, 0), 1)
							ny := min(max((ly-dOy)/dPh, 0), 1)
							u.curX, u.curY = nx, ny
							btn, ok := u.pointerButton(rt)
							if !ok {
								return
							}
							switch rt.Phase {
							case "down":
								sink.Button(btn, true)
							case "move":
								px := int(nx * float32(fbW-1))
								py := int(ny * float32(fbH-1))
								_ = sc.desk.pointer(px, py, sink.btns)
							case "up", "cancel":
								sink.Button(btn, false)
							}
							a.later(func() { u.setCur(nx, ny) })
							return
						}
						switch rt.Phase {
						case "down":
							u.pad.Down(rt.ID, lx, ly, now)
						case "move":
							u.pad.Move(rt.ID, lx, ly, now)
						case "up":
							u.pad.Up(rt.ID, now)
						case "cancel":
							u.pad.Cancel(rt.ID)
						}
					})
				})
			})
		})
	})
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// ---- SSH + SFTP/SCP Mobile Session ------------------------------------------

func (a *App) mobileStartSSH(device, address string) {
	ms := a.mobile
	n := 1
	key := serviceKey(device, serviceSSH, n)
	for ms.terms[key] != nil {
		n++
		key = serviceKey(device, serviceSSH, n)
	}
	about := a.recentAbout(device)
	a.mu.Lock()
	about = a.prefs.named(device, about)
	a.mu.Unlock()
	name := deviceTitle(about, device)
	var ts *mobileTermSession
	ts = &mobileTermSession{
		app:     a,
		device:  device,
		name:    name,
		address: address,
		term: newMiniTerm(80, 24, nil, func() {
			a.later(func() { ts.bump() })
		}),
		state: "connecting",
		form:  credForm{method: methodKey, remember: true},
	}
	ts.ensureSigs()
	a.mu.Lock()
	ms.terms[key] = ts
	a.mu.Unlock()
	a.selectMobileSession(key)
	a.mobileDialSSH(ts, nil)
}

func (a *App) mobileCloseSSH(key string) {
	ms := a.mobile
	if ms == nil {
		return
	}
	a.mu.Lock()
	ts := ms.terms[key]
	delete(ms.terms, key)
	if ms.activeSession == key {
		ms.activeSession = ""
	}
	a.mu.Unlock()
	if ts != nil {
		ts.mu.Lock()
		ts.dialGeneration++
		if ts.dialCancel != nil {
			ts.dialCancel()
			ts.dialCancel = nil
		}
		conn, files := ts.conn, ts.files
		ts.conn, ts.files = nil, nil
		ts.mu.Unlock()
		if files != nil {
			files.close()
		}
		if conn != nil {
			_ = conn.Close()
		}
	}
	a.later(func() { ms.bump(); a.mobileSyncSessions() })
}

// mobileDialSSH cancels a superseded attempt and rejects results after tab closure.
func (a *App) mobileDialSSH(ts *mobileTermSession, typed *credForm) {
	ts.mu.Lock()
	if ts.dialCancel != nil {
		ts.dialCancel()
	}
	ctx, cancel := context.WithTimeout(a.ctx, 45*time.Second)
	ts.dialCancel = cancel
	ts.dialGeneration++
	gen := ts.dialGeneration
	ts.state = "connecting"
	ts.errNote = ""
	trust := ts.trust
	ts.mu.Unlock()
	refresh := func() { a.later(func() { ts.bump(); a.mobileSyncSessions() }) }
	refresh()

	go func() {
		defer cancel()
		saved, _ := a.link.Credential(ctx, ts.device, serviceSSH)
		plan, ok := signInPlan(serviceSSH, typed, saved)
		if !ok {
			a.update(func() {
				ts.mu.Lock()
				if gen != ts.dialGeneration {
					ts.mu.Unlock()
					return
				}
				ts.form = askedFor(serviceSSH, plan, saved)
				ts.state = "form"
				ts.mu.Unlock()
			})
			refresh()
			return
		}
		pinned := ""
		if saved != nil {
			pinned = saved.HostKey
		}
		conn, seen, err := sshDial(ctx, a.link, ts.device, ts.address, plan, typed != nil, pinned, trust)
		if err != nil {
			a.update(func() {
				ts.mu.Lock()
				defer ts.mu.Unlock()
				if gen != ts.dialGeneration {
					return
				}
				if errors.Is(err, errHostKeyChanged) {
					ts.changed = seen
					ts.state = "hostkey"
					return
				}
				if errors.Is(err, errSignInFailed) || errors.Is(err, errNeedSignIn) {
					ts.form = askedFor(serviceSSH, plan, saved)
					ts.state = "form"
					ts.errNote = L.MobileSvcSignInFailed()
					return
				}
				ts.state = "ended"
				ts.errNote = serviceFailure(err)
			})
			refresh()
			return
		}
		accepted := false
		a.update(func() {
			ts.mu.Lock()
			if gen != ts.dialGeneration {
				ts.mu.Unlock()
				return
			}
			accepted = true
			ts.conn = conn
			ts.state = "connected"
			ts.mu.Unlock()
		})
		cancel()
		if !accepted {
			_ = conn.Close()
			return
		}
		refresh()
		buf := make([]byte, 4096)
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				ts.term.Feed(buf[:n])
			}
			if rerr != nil {
				a.update(func() {
					ts.mu.Lock()
					if ts.conn == conn {
						ts.state = "ended"
						ts.errNote = L.MobileSessionEnded()
					}
					ts.mu.Unlock()
				})
				refresh()
				return
			}
		}
	}()
}

func (a *App) mobileSSHView(key string, ts *mobileTermSession) {
	c := ui.Current()
	ts.ensureSigs()
	a.mobileUpdateTouchCapture(false, ui.Rect{}, ui.Rect{}, ui.Rect{}, ui.Rect{}, nil)

	ui.DynamicOn(func() bool { return c.Theme().Dark }, func(dark bool) {
		mc := a.mobilePaletteForDark(dark)
		ui.Column().Key("mob-ssh-"+key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(mc.Surface)).Children(func() {
			ui.Dynamic(func() {
				ts.rev.Get()
				a.uiRev.Get()
				ts.mu.Lock()
				state := ts.state
				filesOn := ts.filesOn
				ts.mu.Unlock()
				m3TopBar(mc, mobile.TopBarOptions{
					Title: ts.name + " · SSH",
					Leading: func() {
						m3IconButton("mob-ssh-back-"+key, mobBackIcon, L.TourBack(), mc.OnSurface, style.Transparent).OnClick(func() {
							a.selectMobileSession("")
						})
					},
					Trailing: func() {
						if state == "connected" {
							col := mc.OnSurfaceVariant
							bg := style.Transparent
							if filesOn {
								col = mc.OnPrimaryContainer
								bg = mc.PrimaryContainer
							}
							m3IconButton("mob-ssh-files-"+key, sshFiles, L.MobileFilesTitle(), col, bg).OnClick(func() {
								ts.mu.Lock()
								ts.filesOn = !ts.filesOn
								needOpen := ts.filesOn && ts.files == nil && ts.conn != nil
								conn := ts.conn
								ts.mu.Unlock()
								ts.bump()
								if needOpen {
									win := a.deviceOS(ts.device) == "windows"
									go func() {
										rf := openRemoteFiles(conn.client, win, func() { a.later(func() { ts.bumpFiles() }) })
										a.update(func() {
											ts.mu.Lock()
											ts.files = rf
											ts.mu.Unlock()
										})
										a.later(func() {
											ts.bump()
											ts.bumpFiles()
										})
									}()
								}
							})
							m3IconButton("mob-ssh-paste-"+key, barClipboard, L.MobilePaste(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
								if clip := clipboardRead(); clip != "" {
									ts.sendText(clip)
								}
							})
						}
						m3IconButton("mob-ssh-disc-"+key, paneClose, L.MobileDisconnect(), mc.OnSurfaceVariant, style.Transparent).OnClick(func() {
							a.mobileCloseSSH(key)
							a.mobileSyncSessions()
						})
					},
				})
			})

			type sshMode struct {
				state   string
				filesOn bool
			}
			ui.DynamicOn(func() sshMode {
				ts.rev.Get()
				a.uiRev.Get()
				ts.mu.Lock()
				m := sshMode{state: ts.state, filesOn: ts.filesOn}
				ts.mu.Unlock()
				return m
			}, func(mode sshMode) {
				ts.mu.Lock()
				errNote := ts.errNote
				changed := ts.changed
				formInit := ts.form
				ts.mu.Unlock()

				switch mode.state {
				case "connecting":
					emptyState("mob-ssh-wait", func() { busyMark(L.MobileConnecting(), busySizeLarge) }, L.MobileConnecting(), "", nil)

				case "hostkey":
					ui.Column().Key("mob-ssh-hk").Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).Children(func() {
						m3Card(mc, "mob-ssh-hk-card").Style(style.MaxWidth(420)).Children(func() {
							ui.Text(L.MobileHostKeyChanged()).Style(style.FontSize(17), style.FontWeight(style.Bold), toneTextColor(mc.Warning))
							ui.Text(L.MobileHostKeyChangedHint()).Style(style.FontSize(13), style.TextColor(mc.OnSurfaceVariant))
							ui.Text(changed).Style(style.FontSize(11), style.Font("monospace"), style.TextColor(mc.OnSurface)).Selectable()
							ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								m3OutlinedButton(mc, "mob-hk-cancel", L.MobileCancel(), mc.OnSurfaceVariant, false).Style(style.Grow(1)).OnClick(func() {
									a.mobileCloseSSH(key)
								})
								m3FilledButton(mc, "mob-hk-trust", L.MobileTrustKey(), false).Style(style.Grow(1)).OnClick(func() {
									ts.mu.Lock()
									ts.trust = changed
									ts.mu.Unlock()
									a.mobileDialSSH(ts, nil)
								})
							})
						})
					})

				case "form":
					methodSig := ui.NewSignal(formInit.method)
					userSig := ui.NewSignal(formInit.user)
					pwSig := ui.NewSignal(formInit.password)
					remSig := ui.NewSignal(formInit.remember)
					syncForm := func() credForm {
						f := formInit
						f.method = methodSig.Peek()
						f.user = userSig.Peek()
						f.password = pwSig.Peek()
						f.remember = remSig.Peek()
						ts.mu.Lock()
						ts.form = f
						ts.mu.Unlock()
						return f
					}
					ui.ScrollView().Key("mob-ssh-form").Style(style.Grow(1), style.Width(style.Fill), style.Padding(20), style.Align(style.Center)).Children(func() {
						m3Card(mc, "mob-ssh-form-card").Style(style.MaxWidth(420), style.Gap(12)).Children(func() {
							if errNote != "" {
								ui.Text(errNote).Style(style.FontSize(13), style.TextColor(mc.Error))
							}
							mIdx := 0
							if methodSig.Peek() == methodPassword {
								mIdx = 1
							}
							m3Segmented(mc, "mob-ssh-m", mIdx, func(idx int) {
								if idx == 1 {
									methodSig.Set(methodPassword)
								} else {
									methodSig.Set(methodKey)
								}
								syncForm()
							}, L.MobileSignInKey(), L.MobilePassword())
							ui.TextInput(userSig).Placeholder(L.MobileUserName()).Key("mob-ssh-user").Label(L.MobileUserName()).Style(style.Width(style.Fill)).OnChange(func() { syncForm() })
							ui.Dynamic(func() {
								if methodSig.Get() == methodPassword {
									ui.TextInput(pwSig).Password(true).Placeholder(L.MobilePassword()).Key("mob-ssh-pw").Label(L.MobilePassword()).Style(style.Width(style.Fill)).OnChange(func() { syncForm() })
								} else {
									ui.Text(L.MobileSshKeyHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
								}
							})
							ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
								ui.Text(L.MobileRememberSignIn()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
								m3Switch("mob-ssh-rem", remSig.Peek(), L.MobileRememberSignIn(), func(on bool) {
									remSig.Set(on)
									syncForm()
								})
							})
							ui.Dynamic(func() {
								empty := strings.TrimSpace(userSig.Get()) == ""
								m3FilledButton(mc, "mob-ssh-go", L.MobileConnect(), empty).Style(style.Width(style.Fill)).OnClick(func() {
									plan := syncForm()
									a.mobileDialSSH(ts, &plan)
								})
							})
						})
					})

				case "ended":
					emptyState("mob-ssh-end", func() {
						ui.Icon(kindSSH).Style(style.FontSize(36), style.TextColor(mc.Error))
					}, errNote, "", func() {
						m3FilledButton(mc, "mob-ssh-retry", L.MobileTryAgain(), false).OnClick(func() {
							a.mobileDialSSH(ts, nil)
						})
					})

				case "connected":
					if mode.filesOn {
						a.mobileSSHFilesView(key, ts)
						return
					}
					termBox := ui.ScrollView().Key("mob-ssh-out-"+key).TrackScroll(ts.outScroll).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.MinHeight(0), style.Background(style.RGB(10, 12, 16)), style.Padding(8, 10))
					tbSize := termBox.Size()
					ui.Effect(func() {
						sz := tbSize.Get()
						if sz.Width > 120 && sz.Height > 80 {
							cols := max(int((sz.Width-20)/7.8), 40)
							rows := max(int((sz.Height-16)/17.0), 12)
							if ts.term.Resize(cols, rows) && ts.conn != nil {
								_ = ts.conn.Resize(cols, rows)
							}
						}
					})
					ui.Watch(ts.rev.Get, func(_, _ uint64) {
						if ts.outScroll.MaxY()-ts.outScroll.Y() <= 48 {
							ts.outScroll.ScrollTo(0, math.MaxFloat32)
						}
					})
					termBox.Children(func() {
						ui.Dynamic(func() {
							ts.rev.Get()
							lines, _, _ := ts.term.Lines()
							for i, line := range lines {
								ui.Text(line).Key("tl-"+strconv.Itoa(i)).Style(style.Font("monospace"), style.FontSize(13), style.TextColor(style.RGB(232, 236, 242)), style.NoWrap(true))
							}
						})
					})
					// Shell input bar + mobile extra-key bar (input stays mounted while output streams).
					submitCmd := func() {
						cmd := ts.inputSig.Peek()
						ts.input = ""
						ts.inputSig.Set("")
						ts.sendText(cmd + "\r")
					}
					ui.Row().Key("mob-ssh-inrow-"+key).Style(style.Width(style.Fill), style.Padding(6, 8), style.Gap(6), style.Background(style.Palette.Surface), style.Align(style.Center)).Children(func() {
						ui.TextInput(ts.inputSig).Placeholder(L.EnterCommand()).
							OnSubmit(submitCmd).OnChange(func() {
							v := ts.inputSig.Peek()
							ts.input = v
							if (ts.ctrl || ts.alt) && len(v) == 1 {
								ts.input = ""
								ts.inputSig.Set("")
								ts.sendText(v)
							}
						}).
							Key("mob-ssh-in-"+key).Label(L.EnterCommand()).Style(style.Grow(1), style.MinWidth(0), style.Font("monospace"))
						ui.PrimaryButton("⏎").Key("mob-ssh-enter-" + key).Style(style.Height(40)).OnClick(submitCmd)
					})
					ts.viewExtraBar(key)
				}
			})
		})
	})
}

func (a *App) mobileSSHFilesView(key string, ts *mobileTermSession) {
	ts.ensureSigs()
	modeFn := func() string {
		ts.filesRev.Get()
		ts.mu.Lock()
		rf := ts.files
		ts.mu.Unlock()
		if rf == nil {
			return "opening"
		}
		if rf.sftp == nil {
			return "scp"
		}
		return "sftp"
	}
	ui.DynamicOn(modeFn, func(mode string) {
		ts.mu.Lock()
		rf := ts.files
		ts.mu.Unlock()
		if mode == "opening" || rf == nil {
			emptyState("mob-files-open", func() { busyMark(L.FilesOpening(), busySizeLarge) }, L.FilesOpening(), "", nil)
			return
		}
		p := &ts.panel
		p.ensureSigs()
		if p.root == "" {
			p.root = rf.home
		}
		if mode == "scp" {
			ui.Column().Key("mob-scp-"+key).Style(style.Grow(1), style.Width(style.Fill), style.Padding(16), style.Gap(10)).Children(func() {
				ui.Text(L.MobileFilesNoSftp()).Style(style.TextColor(style.Palette.TextMuted))
				ui.TextInput(p.scpPathSig).Placeholder("~/").Key("mob-scp-path").Label(L.FilesPathOn(ts.name)).Style(style.Width(style.Fill), style.MinHeight(mobileTap)).OnChange(func() {
					p.scpPath = p.scpPathSig.Peek()
				})
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					ui.Button(L.MobileFilesUpload()).Key("mob-scp-up").Style(style.Grow(1), style.Height(mobileTap)).OnClick(func() {
						dest := strings.TrimSpace(p.scpPathSig.Peek())
						if dest != "" {
							go func() {
								picked, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Multiple: true})
								if err == nil && len(picked) > 0 {
									rf.upload(picked, dest)
								}
							}()
						}
					})
					ui.PrimaryButton(L.MobileFilesDownload()).Key("mob-scp-dl").Style(style.Grow(1), style.Height(mobileTap)).OnClick(func() {
						src := strings.TrimSpace(p.scpPathSig.Peek())
						if src != "" {
							a.mobileDownloadAndShare(rf, src)
						}
					})
				})
			})
			return
		}

		// SFTP ScrollView stays permanently mounted across background SSH terminal output.
		ui.Column().Key("mob-sftp-"+key).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				ts.filesRev.Get()
				ui.Row().Key("mob-sftp-bar").Style(style.Width(style.Fill), style.Padding(8, 12), style.Gap(8), style.Background(style.Palette.Surface), style.Align(style.Center)).Children(func() {
					upBtn := ui.ButtonBase().Key("mob-sftp-up").Style(style.Size(mobileTap), style.Radius(10), style.Background(style.Palette.Background), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Justify(style.Center)).Disabled(p.root == "/").Label(L.FilesUp())
					upBtn.Children(func() { ui.Icon(filesUp).Style(style.FontSize(17), style.TextColor(style.Palette.Text)) })
					upBtn.OnClick(func() {
						p.root = path.Dir(p.root)
						rf.read(p.root)
						ts.bumpFiles()
					})
					ui.Text(p.root).Style(style.FontSize(13), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
					mkBtn := ui.ButtonBase().Key("mob-sftp-mkdir").Style(style.Size(mobileTap), style.Radius(10), style.Background(style.Palette.Background), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Justify(style.Center)).Label(L.NewFolderLabel())
					mkBtn.Children(func() { ui.Icon(filesNewDir).Style(style.FontSize(17), style.TextColor(style.Palette.Text)) })
					mkBtn.OnClick(func() {
						parent, name := p.root, L.FilesNewFolderName()
						go func() {
							if _, err := rf.mkdir(parent, name); err != nil {
								a.update(func() { a.setToast(fileError(err), true) })
							}
						}()
					})
					ui.PrimaryButton(L.MobileFilesUpload()).Key("mob-sftp-upload").Style(style.Height(mobileTap)).OnClick(func() {
						targetDir := p.root
						go func() {
							picked, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Multiple: true})
							if err == nil && len(picked) > 0 {
								rf.upload(picked, targetDir)
							}
						}()
					})
				})
			})

			ui.ScrollView().Key("mob-sftp-list").Style(style.Grow(1), style.Width(style.Fill), style.Padding(8, 12), style.Gap(6)).Children(func() {
				ui.Dynamic(func() {
					ts.filesRev.Get()
					dir := rf.snapshot(p.root)
					if dir.loading && dir.entries == nil {
						ui.Text(L.FilesReading()).Style(style.TextColor(style.Palette.TextMuted))
						return
					}
					if dir.err != nil {
						ui.Text(fileError(dir.err)).Style(toneTextColor(style.Palette.Danger))
						ui.Button(L.MobileTryAgain()).Disabled(dir.loading).OnClick(func() { rf.read(p.root) })
						return
					}
					if len(dir.entries) == 0 {
						ui.Text(L.MobileFilesEmpty()).Style(style.TextColor(style.Palette.TextMuted))
						return
					}
					for _, e := range dir.entries {
						e := e
						full := path.Join(p.root, e.name)
						row := ui.Row().Key("mob-f-"+full).Style(style.Width(style.Fill), style.MinHeight(52), style.Padding(8, 12), style.Radius(12), style.Background(style.Palette.Surface), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Gap(10))
						row.Children(func() {
							ic := filesFile
							col := style.Palette.TextMuted
							if e.dir {
								ic = rowFolder
								col = style.Palette.Accent
							}
							ui.Icon(ic).Style(style.FontSize(20), style.TextColor(col))
							ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
								ui.Text(e.name).Style(style.SingleLine(true))
								if !e.dir {
									ui.Text(sizeLabel(e.size)).Style(style.FontSize(11), style.TextColor(style.Palette.TextMuted))
								}
							})
							if !e.dir {
								dlBtn := ui.ButtonBase().Key("mob-fdl-"+full).Style(style.Size(mobileTap), style.Radius(10), style.Background(style.Palette.Background), style.BorderWidth(1), style.BorderColor(style.Palette.Border), style.Align(style.Center), style.Justify(style.Center)).Label(L.MobileFilesDownload())
								dlBtn.Children(func() { ui.Icon(filesDown).Style(style.FontSize(16), style.TextColor(style.Palette.Text)) })
								dlBtn.OnClick(func() {
									a.mobileDownloadAndShare(rf, full)
								})
							}
							delBtn := ui.ButtonBase().Key("mob-fdel-"+full).Style(style.Size(mobileTap), style.Radius(10), style.Align(style.Center), style.Justify(style.Center)).Label(L.MobileFilesDelete())
							delBtn.Children(func() { ui.Icon(paneClose).Style(style.FontSize(16), style.TextColor(style.Palette.TextMuted)) })
							delBtn.OnClick(func() {
								message := L.MobileFilesDeleteAsk(e.name)
								if e.dir {
									message += "\n" + L.MobileFilesDeleteFolderHint()
								}
								go func() {
									if a.confirm(message, L.MobileFilesDelete()) {
										var err error
										if e.dir {
											err = rf.sftp.RemoveDirectory(full)
										} else {
											err = rf.sftp.Remove(full)
										}
										if err != nil {
											a.update(func() { a.setToast(fileError(err), true) })
										}
										rf.read(path.Dir(full))
									}
								}()
							})
						})
						if e.dir {
							row.OnClick(func() {
								p.root = full
								rf.read(full)
								ts.bumpFiles()
							})
						}
					}
				})
			})
		})
	})
}

func (a *App) mobileDownloadAndShare(rf *remoteFiles, remotePath string) {
	tmpDir, err := os.MkdirTemp("", "kyokai-dl-*")
	if err != nil {
		return
	}
	x := &fileXfer{name: path.Base(remotePath), src: remotePath, dst: tmpDir, finished: make(chan struct{})}
	rf.send([]*fileXfer{x})
	a.update(func() { a.setToast(L.MobileFilesDownloading(path.Base(remotePath)), false) })
	go func() {
		deadline := time.Now().Add(2 * time.Minute)
		<-x.finished
		if x.state != xferDone || x.at == "" || !time.Now().Before(deadline) {
			_ = os.RemoveAll(tmpDir)
			return
		}
		// Android FileProvider clients can open the file after Share returns.
		if err := mygo.Share(mygo.ShareOptions{Files: collectShareFiles([]string{x.at})}); err != nil {
			_ = os.RemoveAll(tmpDir)
		}
	}()
}

// ---- Bottom Sheets: Menu, Type Text, Clipboard History ----------------------

func (a *App) mobileSheets() {
	ms := a.mobile
	ms.ensureSigs()

	// Each owner dismisses only its own sheet on a drag or backdrop click.
	closed := func(field *bool) func() {
		return func() {
			if *field {
				*field = false
				ms.bump()
			}
		}
	}

	// 1. Session options menu sheet (⋮).
	// ScrollView stays permanently mounted across v.rev / v.arrangeRev / prefs
	// updates so scrolling down never snaps back to the top during live sessions.
	menuCtx := ui.Current()
	handset.SheetHost(ms.menuSheetSig, closed(&ms.menuSheetOpen), mobile.SheetOptions{Detents: []float32{0.62, 0.9}, Label: L.MobileMore()}, func() {
		ui.DynamicOn(func() bool {
			return menuCtx.Theme().Dark
		}, func(dark bool) {
			mc := a.mobilePaletteForDark(dark)
			ui.ScrollView().Key("mob-menu-scroll").Style(style.Grow(1), style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(12)).Children(func() {
				ui.DynamicOn(func() string {
					ms.rev.Get()
					return ms.activeSession
				}, func(sessionKey string) {
					a.mu.Lock()
					v := a.viewers[sessionKey]
					svc := a.services[sessionKey]
					a.mu.Unlock()
					if v != nil {
						v.ensureSigs()
						ui.Text(v.title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(mc.OnSurface))

						// Displays & Multi-display profiles (updates in place without touching ScrollView).
						ui.Dynamic(func() {
							v.rev.Get()
							v.arrangeRev.Get()
							a.uiRev.Get()
							a.prefsRev.Get()
							v.mu.Lock()
							displays := v.displays
							watched := slices.Clone(v.watched)
							v.mu.Unlock()
							if len(displays.List) <= 1 {
								return
							}
							multiOn := len(watched) >= 2
							canMulti := !v.kvm && v.hostHas(featureMultiDisplay)

							ui.Column().Key("mob-menu-displays").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
								ui.Text(L.MobileDisplays()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
								ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
									for i := range displays.List {
										idx := i
										lbl := L.MobileDisplayN(i + 1)
										var btn ui.Element
										if !multiOn && i == displays.Current {
											btn = m3TonalButton(mc, "mob-disp-"+strconv.Itoa(i), lbl+" ✓", false)
										} else {
											btn = m3OutlinedButton(mc, "mob-disp-"+strconv.Itoa(i), lbl, mc.OnSurfaceVariant, false)
										}
										btn.OnClick(func() {
											v.setSingleDisplay(idx)
										})
									}
									if canMulti {
										allOn := multiOn && len(watched) == min(len(displays.List), maxWatchDisplays)
										var allBtn ui.Element
										if allOn {
											allBtn = m3TonalButton(mc, "mob-disp-all", L.ViewerAllDisplays()+" ✓", false)
										} else {
											allBtn = m3OutlinedButton(mc, "mob-disp-all", L.ViewerAllDisplays(), mc.OnSurfaceVariant, false)
										}
										allBtn.OnClick(func() {
											v.watchAllDisplays()
										})
										m3OutlinedButton(mc, "mob-disp-arrange", L.ViewerArrangeDisplays(), mc.Primary, false).OnClick(func() {
											ms.menuSheetOpen = false
											ms.arrangeSheetOpen = true
											ms.bump()
										})
									}
								})

								if canMulti {
									var matching []DisplayProfile
									for _, p := range a.displayProfiles() {
										if len(p.Displays) == len(displays.List) && profileIsSinglePane(p) {
											matching = append(matching, p)
										}
									}
									activeID := a.activeProfileID(v.device)
									ui.Text(L.ProfilesMenu()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
									ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
										var noneBtn ui.Element
										if activeID == "" {
											noneBtn = m3TonalButton(mc, "mob-prof-none", L.ProfilesNone()+" ✓", false)
										} else {
											noneBtn = m3OutlinedButton(mc, "mob-prof-none", L.ProfilesNone(), mc.OnSurfaceVariant, false)
										}
										noneBtn.OnClick(func() {
											a.applyProfileToDeviceMode(v.device, nil, displays, true)
										})
										for _, p := range matching {
											p := p
											var pBtn ui.Element
											if activeID == p.ID {
												pBtn = m3TonalButton(mc, "mob-prof-"+p.ID, p.Name+" ✓", false)
											} else {
												pBtn = m3OutlinedButton(mc, "mob-prof-"+p.ID, p.Name, mc.OnSurfaceVariant, false)
											}
											pBtn.OnClick(func() {
												a.applyProfileToDeviceMode(v.device, &p, displays, true)
											})
										}
									})
									ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
										if activeID != "" {
											if prof, ok := a.profileByID(activeID); ok {
												vp, _ := a.viewerPrefs(v.prefsKey())
												var defBtn ui.Element
												if vp.Profile == activeID {
													defBtn = m3TonalButton(mc, "mob-prof-setdef", L.ProfilesSetDefault()+" ✓", false)
												} else {
													defBtn = m3OutlinedButton(mc, "mob-prof-setdef", L.ProfilesSetDefault(), mc.OnSurfaceVariant, false)
												}
												defBtn.Style(style.Height(mobileTap)).OnClick(func() {
													if vp.Profile == activeID {
														a.setDeviceProfile(v.prefsKey(), "")
														a.update(func() { a.setToast(L.ProfilesDefaultCleared(), false) })
													} else {
														a.setDeviceProfile(v.prefsKey(), activeID)
														a.update(func() { a.setToast(L.ProfilesDefaultSet(prof.Name), false) })
													}
												})
											}
										}
										m3OutlinedButton(mc, "mob-prof-savecur", L.ProfilesSaveCurrent(), mc.Primary, false).Style(style.Height(mobileTap)).OnClick(func() {
											draft := a.buildProfileFromDevice(v.device, displays)
											a.openMobileProfileEditor(draft, true)
										})
										m3OutlinedButton(mc, "mob-prof-manage", L.ProfilesManage(), mc.OnSurfaceVariant, false).Style(style.Height(mobileTap)).OnClick(func() {
											a.openMobileProfilesSettings()
										})
									})
								}
							})
						})

						// Dynamic display, Quality, Options, and Actions.
						ui.Dynamic(func() {
							v.rev.Get()
							a.uiRev.Get()
							a.prefsRev.Get()
							v.mu.Lock()
							preset := v.preset
							fpsCap := v.fpsCap
							size := v.size
							codec := v.codec
							offer := slices.Clone(v.offer)
							mute := v.mute
							shareClip := !v.clip.off
							lockAfter := v.lockAfter
							actions := v.actions
							dyn, noHiDPI, noVirt, canCtrl, peerOS := v.dynamicResize, v.disableHiDPI, v.noVirtualDisplay, v.control, v.phase.Peer.OS
							virtOn, hiDPIOn := retinaChecks(v.original, dyn, v.hostResolution, noVirt, noHiDPI)
							v.mu.Unlock()

							ui.Column().Key("mob-menu-opts-wrap").Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
								if !v.kvm && v.hostHas("dynamic-display") && canCtrl {
									ui.Text(L.ViewerDisplay()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
									ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
										var dynBtn ui.Element
										if dyn {
											dynBtn = m3TonalButton(mc, "mob-dyn-res", L.ViewerDynamicResize()+" ✓", false)
										} else {
											dynBtn = m3OutlinedButton(mc, "mob-dyn-res", L.ViewerDynamicResize(), mc.OnSurfaceVariant, false)
										}
										dynBtn.OnClick(func() {
											v.mu.Lock()
											v.dynamicResize = !v.dynamicResize
											v.hostResolution = ""
											on := v.dynamicResize
											if !on {
												v.lastDispReq = [4]int{}
											}
											v.mu.Unlock()
											v.keepSettings()
											if on {
												v.scheduleDisplayConfig(true)
											} else {
												v.sendControl(map[string]any{"type": "display-config", "restore": true})
											}
											v.bump()
										})
										if peerOS == "macos" {
											var virtBtn ui.Element
											if virtOn {
												virtBtn = m3TonalButton(mc, "mob-virt-retina", L.ViewerVirtualRetina()+" ✓", false)
											} else {
												virtBtn = m3OutlinedButton(mc, "mob-virt-retina", L.ViewerVirtualRetina(), mc.OnSurfaceVariant, false)
											}
											virtBtn.OnClick(v.toggleVirtualRetina)
										}
										var hidpiBtn ui.Element
										if hiDPIOn {
											hidpiBtn = m3TonalButton(mc, "mob-hidpi", L.ViewerHiDPI()+" ✓", false)
										} else {
											hidpiBtn = m3OutlinedButton(mc, "mob-hidpi", L.ViewerHiDPI(), mc.OnSurfaceVariant, false)
										}
										hidpiBtn.OnClick(v.toggleHiDPI)
									})
								}

								ui.Text(L.MobileQuality()).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(mc.OnSurfaceVariant))
								pIdx := min(max(preset, 0), 2)
								m3Segmented(mc, "mob-q-preset", pIdx, func(idx int) {
									v.setQuality(idx, fpsCap, false)
								}, L.MobileQualitySpeed(), L.MobileQualityBalanced(), L.MobileQualityBest())

								m3Card(mc, "mob-menu-opts").Children(func() {
									resList := []string{"auto", "native", "2160", "1440", "1080", "720"}
									resLabels := make([]string, len(resList))
									for i, r := range resList {
										resLabels[i] = resolutionLabel(r)
									}
									resSig := ui.NewSignal(resolutionLabel(size))
									ui.Row().Style(style.Width(style.Fill), style.MinHeight(44), style.Align(style.Center)).Children(func() {
										ui.Text(L.MobileQualityResolution()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
										ui.Select(resSig, resLabels).Key("mob-q-res").Style(style.Width(150)).OnChange(func() {
											if i := slices.Index(resLabels, resSig.Peek()); i >= 0 {
												v.setSize(resList[i])
											}
										})
									})

									cNames, cLabels := codecChoices(offer)
									codecSig := ui.NewSignal(codecLabel(codec))
									ui.Row().Style(style.Width(style.Fill), style.MinHeight(44), style.Align(style.Center)).Children(func() {
										ui.Text(L.MobileQualityCodec()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
										ui.Select(codecSig, cLabels).Key("mob-q-codec").Style(style.Width(150)).OnChange(func() {
											if i := slices.Index(cLabels, codecSig.Peek()); i >= 0 {
												v.setCodec(cNames[i])
											}
										})
									})

									ui.Row().Style(style.Width(style.Fill), style.MinHeight(44), style.Align(style.Center)).Children(func() {
										ui.Text(L.MobileSound()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
										m3Switch("mob-q-snd", !mute, L.MobileSound(), func(on bool) {
											v.setSound(on)
										})
									})

									ui.Row().Style(style.Width(style.Fill), style.MinHeight(44), style.Align(style.Center)).Children(func() {
										ui.Text(L.MobileShareClipboard()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
										m3Switch("mob-q-clip", shareClip, L.MobileShareClipboard(), func(on bool) {
											v.setClipShare(on)
										})
									})

									if v.hostHas(featureLockAfter) {
										ui.Row().Style(style.Width(style.Fill), style.MinHeight(44), style.Align(style.Center)).Children(func() {
											ui.Text(L.ViewerLockAfter()).Style(style.Grow(1), style.TextColor(mc.OnSurface))
											m3Switch("mob-lock-after", lockAfter, L.ViewerLockAfter(), func(on bool) {
												v.setLockAfter(on)
											})
										})
									}
								})

								m3TonalButton(mc, "mob-open-cliphist", L.MobileClipHistory(), false).Style(style.Width(style.Fill)).OnClick(func() {
									ms.menuSheetOpen = false
									ms.clipSheetOpen = true
									ms.bump()
								})

								// Host actions.
								ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true)).Children(func() {
									m3OutlinedButton(mc, "mob-act-lock", L.MobileActionLock(), mc.OnSurface, false).OnClick(func() {
										v.sendControl(map[string]any{"type": "action", "action": "lock"})
										ms.menuSheetOpen = false
										ms.bump()
									})
									if actions != nil && actions.CtrlAltDel {
										m3OutlinedButton(mc, "mob-act-cad", "Ctrl+Alt+Del", mc.OnSurface, false).OnClick(func() {
											v.sendControl(map[string]any{"type": "action", "action": "ctrl-alt-del"})
											ms.menuSheetOpen = false
											ms.bump()
										})
									}
									if actions != nil {
										blk := "block"
										if actions.Blocked {
											blk = "unblock"
										}
										m3OutlinedButton(mc, "mob-act-blk", L.MobileActionBlockInput(), mc.OnSurface, false).OnClick(func() {
											v.sendControl(map[string]any{"type": "action", "action": blk})
										})
										prv := "privacy-on"
										if actions.Privacy {
											prv = "privacy-off"
										}
										m3OutlinedButton(mc, "mob-act-prv", L.MobileActionPrivacy(), mc.OnSurface, false).OnClick(func() {
											v.sendControl(map[string]any{"type": "action", "action": prv})
										})
									}
								})

								ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(mc.OutlineVariant.Alpha(0.35)))
								m3OutlinedButton(mc, "mob-v-disc", L.MobileDisconnect(), mc.Error, false).Style(style.Width(style.Fill)).OnClick(func() {
									v.disconnect()
									ms.menuSheetOpen = false
									a.selectMobileSession("")
								})
							})
						})
					} else if svc != nil {
						ui.Text(svc.title).Style(style.FontSize(18), style.FontWeight(700), style.TextColor(mc.OnSurface))
						if sc, ok := svc.running().(*screenClient); ok && sc != nil {
							m3TonalButton(mc, "mob-svc-typeclip", L.MobileSendClipboard(), false).Style(style.Width(style.Fill)).OnClick(func() {
								sc.typeClipboard(svc)
								ms.menuSheetOpen = false
								ms.bump()
							})
							m3OutlinedButton(mc, "mob-svc-cad", "Ctrl+Alt+Del", mc.OnSurface, false).Style(style.Width(style.Fill)).OnClick(func() {
								sc.ctrlAltDel()
								ms.menuSheetOpen = false
								ms.bump()
							})
						}
						m3OutlinedButton(mc, "mob-svc-disc", L.MobileDisconnect(), mc.Error, false).Style(style.Width(style.Fill)).OnClick(func() {
							svc.disconnect()
							ms.menuSheetOpen = false
							a.selectMobileSession("")
						})
					}
				})
			})
		})
	})

	// 2. System-IME Type Text sheet.
	handset.SheetHost(ms.typeTextSig, closed(&ms.typeTextOpen), mobile.SheetOptions{Detents: []float32{0.72, 0.92}, Label: L.MobileTypeText()}, func() {
		ttCtx := ui.Current()
		txtSig := ui.NewSignal(ms.typeTextValue)
		ui.Watch(ms.typeTextSig.Get, func(open, _ bool) {
			if open {
				txtSig.Set(ms.typeTextValue)
			}
		})
		sendNow := func(txt string) {
			if txt == "" {
				return
			}
			a.mu.Lock()
			v := a.viewers[ms.activeSession]
			svc := a.services[ms.activeSession]
			a.mu.Unlock()
			if v != nil {
				v.queue(inputEvent{Kind: "text", Text: txt})
			} else if svc != nil {
				if sc, ok := svc.running().(*screenClient); ok && sc != nil && sc.desk != nil {
					_ = sc.desk.text(txt)
				}
			}
		}
		submitText := func() {
			sendNow(txtSig.Peek())
			ms.typeTextValue = ""
			txtSig.Set("")
			ms.typeTextOpen = false
			ms.bump()
		}
		ui.DynamicOn(func() bool { return ttCtx.Theme().Dark }, func(dark bool) {
			mc := a.mobilePaletteForDark(dark)
			ui.Column().Key("mob-typetext-body").Style(style.Width(style.Fill), style.Padding(12, 16, 20, 16), style.Gap(12)).Children(func() {
				ui.Text(L.MobileTypeText()).Style(style.FontSize(17), style.FontWeight(700), style.TextColor(mc.OnSurface))
				ui.Text(L.MobileTypeTextHint()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
				ui.TextInput(txtSig).
					OnSubmit(submitText).OnChange(func() { ms.typeTextValue = txtSig.Peek() }).
					Key("mob-typetext-in").Style(style.Width(style.Fill)).AutoFocus()
				ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					m3TonalButton(mc, "mob-tt-clip", L.MobileSendClipboard(), false).Style(style.Grow(1)).OnClick(func() {
						a.mu.Lock()
						v, svc := a.viewers[ms.activeSession], a.services[ms.activeSession]
						a.mu.Unlock()
						if v != nil {
							v.typeClipboard()
						} else if svc != nil {
							if sc, ok := svc.running().(*screenClient); ok {
								sc.typeClipboard(svc)
							}
						}
						ms.typeTextOpen = false
						ms.bump()
					})
					m3FilledButton(mc, "mob-tt-send", L.MobileSend(), false).Style(style.Grow(1)).OnClick(submitText)
				})
			})
		})
	})

	// 3. Clipboard History sheet (with Save & Share for received files/folders).
	// The ScrollView stays permanently mounted across toast / ms.rev / clipRev
	// updates so tapping Copy or receiving new entries never snaps scroll to top.
	handset.SheetHost(ms.clipSheetSig, closed(&ms.clipSheetOpen), mobile.SheetOptions{Detents: []float32{0.6, 0.92}, Label: L.MobileClipHistory()}, func() {
		clipCtx := ui.Current()
		collectClipEntries := func() []clipEntry {
			var entries []clipEntry
			a.mu.Lock()
			for _, v := range a.viewers {
				v.ensureSigs()
				v.clipRev.Get()
				v.mu.Lock()
				entries = append(entries, v.clip.history...)
				v.mu.Unlock()
			}
			a.mu.Unlock()
			slices.SortStableFunc(entries, func(a, b clipEntry) int { return b.at.Compare(a.at) })
			return entries
		}
		ui.DynamicOn(func() bool { return clipCtx.Theme().Dark }, func(dark bool) {
			mc := a.mobilePaletteForDark(dark)
			ui.Column().Key("mob-clip-sheet").Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(8, 16, 20, 16), style.Gap(10)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
					ui.Text(L.MobileClipHistory()).Style(style.FontSize(17), style.FontWeight(700), style.TextColor(mc.OnSurface), style.Grow(1))
					ui.Dynamic(func() {
						if len(collectClipEntries()) == 0 {
							return
						}
						m3TonalButton(mc, "mob-clip-clear", L.MobileClipHistoryClear(), false).Style(style.Height(38)).OnClick(func() {
							for _, tab := range a.allTabs() {
								if v, ok := tab.(*viewer); ok {
									v.clearClipHistory()
								}
							}
						})
					})
				})
				ui.ScrollView().Key("mob-clip-list").Style(style.Grow(1), style.Width(style.Fill), style.Gap(8)).Children(func() {
					ui.Dynamic(func() {
						entries := collectClipEntries()
						if len(entries) == 0 {
							ui.Text(L.MobileClipHistoryEmpty()).Style(style.TextColor(mc.OnSurfaceVariant))
							return
						}
						for i, e := range entries {
							e := e
							id := "mob-ce-" + strconv.Itoa(i)
							m3Card(mc, id).Style(style.Padding(14), style.Gap(6)).Children(func() {
								who := L.MobileClipFromPhone()
								if e.host {
									who = "↓ Host"
								}
								ui.Row().Style(style.Width(style.Fill)).Children(func() {
									ui.Text(who).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(mc.PrimaryText), style.Grow(1))
									ui.Text(e.at.Local().Format("15:04:05")).Style(style.FontSize(11), style.TextColor(mc.OnSurfaceVariant))
								})
								switch {
								case e.thumb != nil:
									w, h := e.thumb.Size()
									dw, dh := float32(w), float32(h)
									if dw > 280 && dh > 0 {
										dh = dh * (280 / dw)
										dw = 280
									}
									ui.Image(e.thumb).Style(style.Width(dw), style.Height(dh), style.MaxWidth(style.Fill), style.Radius(8))
									if len(e.pngData) > 0 {
										pngBytes := e.pngData
										m3TonalButton(mc, id+"-cpimg", L.MobileCopy(), false).Style(style.Height(38)).OnClick(func() {
											a.mobileSetHostPNG(pngBytes)
											a.setToast(L.MobileCopied(), false)
										})
									}
								case len(e.names) > 0 || e.files > 0:
									ui.Text(strings.Join(e.names, ", ")).Style(style.FontWeight(600), style.TextColor(mc.OnSurface))
									ui.Textf("%s · %s", L.MobileClipFiles(max(e.files, 1)), sizeLabel(e.size)).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
									files := collectShareFiles(e.paths)
									if len(files) == 0 {
										ui.Text(L.MobileClipFilesGone()).Style(style.FontSize(12), style.TextColor(mc.OnSurfaceVariant))
									} else {
										ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
											if len(files) == 1 {
												f := files[0]
												m3OutlinedButton(mc, id+"-save", L.MobileSave(), mc.OnSurface, false).Style(style.Grow(1)).OnClick(func() {
													go func() {
														saved, err := mygo.Dialog.SaveCopy(f, filepath.Base(f))
														if err == nil && saved != "" {
															a.update(func() { a.setToast(L.MobileFilesSaved(), false) })
														}
													}()
												})
											}
											m3FilledButton(mc, id+"-share", L.MobileFilesShare(), false).Style(style.Grow(1)).OnClick(func() {
												go func() { _ = mygo.Share(mygo.ShareOptions{Files: files}) }()
											})
										})
									}
								default:
									preview := e.text
									if len(preview) > 300 {
										preview = strings.ToValidUTF8(preview[:300], "") + "…"
									}
									ui.Text(preview).Style(style.FontSize(13), style.TextColor(mc.OnSurface))
									text := e.text
									m3TonalButton(mc, id+"-cptxt", L.MobileCopy(), false).Style(style.Height(38)).OnClick(func() {
										// Re-copying from clipboard history intentionally skips markMine
										// so the text remains shareable back to the remote host.
										n := copies.Add(1)
										write := clipboardWrite
										go func() {
											copyMu.Lock()
											defer copyMu.Unlock()
											if copies.Load() == n {
												write(text)
											}
										}()
										a.setToast(L.MobileCopied(), false)
									})
								}
							})
						}
					})
				})
			})
		})
	})

	// 4. Dedicated full-screen Arrange Displays overlay.
	a.mobileArrangeOverlay()

	// 5. Dedicated full-screen in-app single-pane Profile Editor overlay.
	a.mobileProfileEditorOverlay()
}
