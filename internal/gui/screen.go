package gui

import (
	"image"
	"sync"
	"sync/atomic"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// remoteDesk is a Remote Desktop or VNC connection as its tab drives it
// (desktops.go). Calls come from the main thread and the key
// reader; each sends at once.
type remoteDesk interface {
	pointer(x, y int, buttons uint8) error
	scroll(x, y int, dx, dy float64) error
	// key presses or releases a key: by scan code (Remote Desktop) or
	// keysym (VNC).
	key(k remoteKey, down bool) error
	text(s string) error
	clipboard(text string) error
	setDisplay(w, h, scale int) error
	close()
}

// screenClient is a running Remote Desktop or VNC tab: the other desktop's
// picture, fitted or at its original size as the viewer shows a host's, the
// pointer, the wheel and the keyboard on it, the text clipboard while the tab
// is in front, and a toolbar of Display, Keyboard, Ctrl+Alt+Del and Full
// screen. Fields after mu are guarded by it.
type screenClient struct {
	s    *serviceTab
	desk remoteDesk
	// pending: a redraw is asked for and not yet run (one at a time).
	pending atomic.Bool
	// pic is the picture, which takes the keyboard again after a choice in
	// the toolbar (main thread).
	pic ui.Element

	// work is the framebuffer's copy in RGBA, which only the protocol's
	// goroutine touches (no lock): updated converts each changed rectangle
	// into it.
	work *image.RGBA

	sigOnce sync.Once
	rev     *ui.Signal[uint64]

	mu sync.Mutex
	// fb is the protocol's framebuffer, decoded into on its goroutine.
	fb *bgra.Image
	// pics are the pictures the bitmap shows, rotated as the viewer's
	// (viewer.show): pics[shown] is the bitmap's, never written; pics[ready]
	// the newest waiting for the main thread (-1: none); the third is
	// copied into from work on the protocol's goroutine.
	pics         [3]*image.RGBA
	shown, ready int
	bm           *ui.Bitmap
	box          ui.Rect
	buttons      uint8
	original     bool
	front        bool
	// held are the keys sent down in Legacy mode, so each release goes
	// exactly when its press did.
	held map[ui.Key]remoteKey
	// aiAt and aiButtons are where the AI's pointer is and the buttons it
	// holds when the pane is served to it (aipane.go); ai the serving.
	aiAt      image.Point
	aiButtons uint8
	ai        *paneServe
	// clip is the text last exchanged with the other desktop's clipboard.
	clip string
}

// newScreen is a picture client for a service tab.
func newScreen(s *serviceTab) *screenClient {
	return &screenClient{s: s, held: map[ui.Key]remoteKey{}, shown: -1, ready: -1}
}

// ensureSigs initializes the screen client's reactive signals on first use.
func (sc *screenClient) ensureSigs() {
	sc.sigOnce.Do(func() {
		sc.rev = ui.NewSignal[uint64](0)
	})
}

// bump marks a structural change (first bitmap, resize, display mode).
func (sc *screenClient) bump() {
	sc.ensureSigs()
	bumpSignal(sc.rev)
}

// resize makes the framebuffer the protocol decodes into, and the
// pictures, for a desktop of w by h (the protocol's goroutine).
// Notes: the protocols cap w and h (8192 a side, 32 megapixels) before
// they ask.
func (sc *screenClient) resize(w, h int) *bgra.Image {
	fb := bgra.New(w, h)
	r := image.Rect(0, 0, w, h)
	pics := [3]*image.RGBA{image.NewRGBA(r), image.NewRGBA(r), image.NewRGBA(r)}
	sc.work = image.NewRGBA(r)
	sc.mu.Lock()
	sc.fb, sc.pics, sc.shown, sc.ready, sc.bm = fb, pics, -1, -1, nil
	sc.mu.Unlock()
	return fb
}

// updated converts a changed rectangle of the framebuffer into work, copies
// work into the picture neither shown nor waiting, which becomes the one
// waiting, and asks for a redraw: the main thread only hands the bitmap the
// newest picture (present), and the lock is held only to pick and publish.
// Notes: on the protocol's goroutine, which alone writes fb and work.
func (sc *screenClient) updated(r image.Rectangle) {
	sc.mu.Lock()
	fb := sc.fb
	free := 0
	for free == sc.shown || free == sc.ready {
		free++
	}
	pic := sc.pics[free]
	sc.mu.Unlock()
	work := sc.work
	if fb == nil || work == nil || pic == nil {
		return
	}
	convertBGRA(work, fb, r)
	copy(pic.Pix, work.Pix)
	sc.mu.Lock()
	if sc.pics[free] == pic { // else a resize replaced the pictures
		sc.ready = free
	}
	sc.mu.Unlock()
	if !sc.pending.Swap(true) {
		sc.s.update(sc.present)
	}
}

// convertBGRA copies rectangle r of fb into dst, the same size, as opaque
// RGBA.
func convertBGRA(dst *image.RGBA, fb *bgra.Image, r image.Rectangle) {
	r = r.Intersect(image.Rect(0, 0, fb.Width, fb.Height))
	for y := r.Min.Y; y < r.Max.Y; y++ {
		src := fb.Pix[y*fb.Stride+r.Min.X*4 : y*fb.Stride+r.Max.X*4]
		out := dst.Pix[y*dst.Stride+r.Min.X*4 : y*dst.Stride+r.Max.X*4]
		for i := 0; i < len(src); i += 4 {
			out[i], out[i+1], out[i+2], out[i+3] = src[i+2], src[i+1], src[i], 0xff
		}
	}
}

// present has the bitmap show the newest picture waiting, if any, without a
// copy (main thread).
func (sc *screenClient) present() {
	sc.pending.Store(false)
	sc.mu.Lock()
	if sc.ready < 0 {
		sc.mu.Unlock()
		return // a newer update showed it already
	}
	pic := sc.pics[sc.ready]
	created := sc.bm == nil
	if created {
		sc.bm = ui.NewBitmap(pic)
	} else {
		sc.bm.Update(pic)
	}
	sc.shown, sc.ready = sc.ready, -1
	sc.mu.Unlock()
	if created {
		sc.bump()
	}
}

// remoteClipboard takes the other desktop's clipboard text, which reaches
// this computer's while the tab is in front (the protocol's goroutine).
func (sc *screenClient) remoteClipboard(text string) {
	sc.mu.Lock()
	front, same := sc.front, sc.clip == text
	sc.clip = text
	sc.mu.Unlock()
	if front && !same && text != "" {
		clipboardWrite(text)
	}
}

// setFront: as the tab comes in front or its window regains focus, this
// computer's clipboard text goes to the other desktop when it changed.
func (sc *screenClient) setFront(on bool) {
	sc.mu.Lock()
	sc.front = on
	sc.mu.Unlock()
	if !on {
		return
	}
	read := clipboardRead
	go func() {
		text := read()
		if text == "" {
			return
		}
		sc.mu.Lock()
		same := sc.clip == text
		sc.clip = text
		sc.mu.Unlock()
		if !same && sc.desk != nil {
			_ = sc.desk.clipboard(text)
		}
	}()
}

func (sc *screenClient) grabs() bool { return true }

func (sc *screenClient) keys() ui.Element { return sc.pic }

// scan sends a key the grab took.
func (sc *screenClient) scan(ev core.KeyEvent) {
	k, ok := remoteKeysByScan[ev.Code]
	if !ok {
		k = remoteKey{scan: ev.Code}
	}
	_ = sc.desk.key(k, ev.Down != 0)
}

func (sc *screenClient) close() {
	sc.serveAI(nil)
	sc.desk.close()
}

// serveAI lets this computer's AI work in the pane as s names it, or stops
// it with nil (doc/en-us/computer-use.md, "AI on a pane").
// Notes: call on the main thread.
func (sc *screenClient) serveAI(s *serviceTab) {
	if sc.ai != nil {
		sc.ai.stop()
		sc.ai = nil
	}
	if s != nil {
		sc.ai = s.app.servePane(localapi.AIPane{ID: s.key, Name: s.title, Kind: s.service}, sc)
	}
}

// input passes an event on the picture to the other desktop: the pointer
// and the wheel in its pixels, keys by name and text in Legacy mode (the
// grab takes keys in Map and Translate).
func (sc *screenClient) input(ev remoteEv) bool {
	if ev.kind == evPointerMove || ev.kind == evPointerDown {
		sc.s.app.menuClosed() // a native menu takes the pointer while it is open
	}
	if sc.ai != nil {
		// The host user always wins: their input on the pane takes over.
		sc.ai.local(ev.kind == evPointerMove)
	}
	sc.mu.Lock()
	box, fb := sc.box, sc.fb
	grabbed := sc.s.grabMode()
	if fb == nil {
		sc.mu.Unlock()
		return false
	}
	ox, oy, w, h := pictureBox(box, fb.Width, fb.Height)
	if sc.original {
		ox, oy, w, h = 0, 0, float32(fb.Width), float32(fb.Height)
	}
	x := int(min(max((ev.x-ox)/w, 0), 1) * float32(fb.Width-1))
	y := int(min(max((ev.y-oy)/h, 0), 1) * float32(fb.Height-1))
	bits := map[int]uint8{0: 1, 1: 4, 2: 2}[ev.button]
	switch ev.kind {
	case evPointerDown:
		sc.buttons |= bits
	case evPointerUp:
		sc.buttons &^= bits
	}
	buttons := sc.buttons
	sc.mu.Unlock()
	switch ev.kind {
	case evPointerMove, evPointerDown, evPointerUp:
		_ = sc.desk.pointer(x, y, buttons)
		return true
	case evScroll:
		// Both clients scroll 20 pixels a notch.
		dx, dy := wheelNotches(ev)
		_ = sc.desk.scroll(x, y, float64(dx*20), float64(dy*20))
		return true
	case evText:
		if grabbed == "map" || ev.text == "" {
			return false
		}
		_ = sc.desk.text(ev.text)
		return true
	case evKeyDown, evKeyUp:
		if grabbed != "" {
			return false
		}
		return sc.legacyKey(ev)
	}
	return false
}

// legacyKey sends a key the toolkit reports by name, with its modifiers
// around it; keys that type go as text unless a shortcut's modifier is held.
func (sc *screenClient) legacyKey(ev remoteEv) bool {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	if ev.kind == evKeyUp {
		k, ok := sc.held[ev.key]
		if !ok {
			return false
		}
		delete(sc.held, ev.key)
		_ = sc.desk.key(k, false)
		sc.modifiers(ev.mods, false)
		return true
	}
	name, ok := keyNames[ev.key]
	k, known := remoteKeysByName[name]
	shortcut := ev.mods&(ui.Ctrl|ui.Alt|ui.Super) != 0
	if !ok || !known || typing[ev.key] && !shortcut {
		return false
	}
	sc.modifiers(ev.mods, true)
	sc.held[ev.key] = k
	_ = sc.desk.key(k, true)
	return true
}

// modifiers presses or releases the modifier keys mods holds. Notes: the
// caller holds sc.mu.
func (sc *screenClient) modifiers(mods ui.Modifiers, down bool) {
	for _, m := range []struct {
		on bool
		k  remoteKey
	}{{mods&ui.Shift != 0, keyShift}, {mods&ui.Ctrl != 0, keyCtrl}, {mods&ui.Alt != 0, keyAlt}, {mods&ui.Super != 0, keyMeta}} {
		if m.on {
			_ = sc.desk.key(m.k, down)
		}
	}
}

// ctrlAltDel presses Ctrl+Alt+Del on the other desktop.
func (sc *screenClient) ctrlAltDel() {
	for _, k := range []remoteKey{keyCtrl, keyAlt, keyDel} {
		_ = sc.desk.key(k, true)
	}
	for _, k := range []remoteKey{keyDel, keyAlt, keyCtrl} {
		_ = sc.desk.key(k, false)
	}
}

// typeClipboard types this computer's clipboard text on the other
// desktop as keys would (Actions, Type the clipboard): Remote Desktop by
// scan codes and Unicode key events, VNC by keysyms.
// Notes: reads the clipboard, so call it off the main thread.
func (sc *screenClient) typeClipboard(s *serviceTab) {
	text := clipboardRead()
	if text == "" {
		s.app.update(func() { s.app.setToast(L.ViewerClipboardNoText(), true) })
		return
	}
	if sc.desk != nil {
		_ = sc.desk.text(text)
	}
}

// grabMode is the keyboard mode the tab's grab takes keys in, "" for none.
func (s *serviceTab) grabMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grabbed
}

// watchScreenGrab keeps the screen's keyboard focus and low-level grab in sync
// with hover, pane pointer state, modal overlays, and keyboard-mode preferences.
func (sc *screenClient) watchScreenGrab(s *serviceTab, img ui.Element, imgHovered *ui.Signal[bool]) {
	if s.app != nil {
		s.app.ensureSigs()
	}
	grabState := func() [5]uint64 {
		var u, p, f, h uint64
		if s.app != nil {
			u = s.app.uiRev.Get()
			p = s.app.prefsRev.Get()
		}
		if w := s.home.Load(); w != nil {
			w.ensureSigs()
			f = w.focusRev.Get()
		}
		if imgHovered.Get() {
			h = 1
		}
		return [5]uint64{u, p, f, h, sc.rev.Get()}
	}
	ui.Watch(grabState, func([5]uint64, [5]uint64) {
		w := s.home.Load()
		inPane := w != nil && w.pointerOver(s)
		covered := s.app.covered()
		pointerKeys(img, inPane, imgHovered.Peek() && w == nil, covered)
		s.syncGrab(inPane && !covered)
	})
	ui.OnCleanup(func() { s.syncGrab(false) })
}

// view is the picture on black, with the toolbar over its top edge.
func (sc *screenClient) view(s *serviceTab) {
	sc.ensureSigs()
	c := ui.Current()
	type screenKey struct {
		bm       *ui.Bitmap
		original bool
		w, h     int
	}
	mode := func() screenKey {
		sc.rev.Get()
		sc.mu.Lock()
		defer sc.mu.Unlock()
		var w, h int
		if sc.fb != nil {
			w, h = sc.fb.Width, sc.fb.Height
		}
		return screenKey{bm: sc.bm, original: sc.original, w: w, h: h}
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Hex("#000000"))).Children(func() {
		stage := ui.Column().Key("screen-stage").Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0))
		stage.Children(func() {
			ui.DynamicOn(mode, func(st screenKey) {
				switch {
				case st.bm == nil:
					s.syncGrab(false)
					ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						busyMarkIn(L.ViewerWaiting(), busySizeLarge, style.Hex("#ffffff"))
					})
				case st.original:
					w, h := float32(st.w), float32(st.h)
					scroll := ui.ScrollView().Style(style.Overflow(style.ScrollBoth), style.Grow(1), style.MinWidth(0), style.Width(style.Fill)).Key("screen-scroll")
					scrollSize := scroll.Size()
					scroll.Children(func() {
						ui.Column().Style(
							style.MinWidth(func() float32 { return scrollSize.Get().Width }),
							style.MinHeight(func() float32 { return scrollSize.Get().Height }),
							style.Align(style.Center), style.Justify(style.Center),
						).Children(func() {
							imgHovered := ui.NewSignal(false)
							img := ui.Image(st.bm).Key("screen").Style(style.Width(w), style.Height(h), style.NoShrink(true)).
								OnHover(imgHovered.Set).Ref(&sc.pic)
							bindRemoteInput(img, sc.input)
							imgSize := img.Size()
							ui.Watch(func() [3]ui.Size {
								return [3]ui.Size{imgSize.Get(), scrollSize.Get(), c.Size().Get()}
							}, func([3]ui.Size, [3]ui.Size) {
								sc.setBox(img.LayoutBounds())
							})
							sc.watchScreenGrab(s, img, imgHovered)
						})
					})
				default:
					// The controller's input method stays off in the remote
					// screen, as in a desktop viewer's picture.
					imgHovered := ui.NewSignal(false)
					img := ui.Image(st.bm).Fit(ui.Contain).Key("screen").Style(style.Grow(1), style.Width(style.Fill)).
						OnHover(imgHovered.Set).Ref(&sc.pic)
					bindRemoteInput(img, sc.input)
					imgSize := img.Size()
					ui.Watch(func() [2]ui.Size {
						return [2]ui.Size{imgSize.Get(), c.Size().Get()}
					}, func([2]ui.Size, [2]ui.Size) {
						sc.setBox(img.LayoutBounds())
					})
					sc.watchScreenGrab(s, img, imgHovered)
				}
			})
			sc.toolbar(s)
		})
	})
}

// setBox keeps where the picture is, for input.
func (sc *screenClient) setBox(box ui.Rect) {
	sc.mu.Lock()
	sc.box = box
	sc.mu.Unlock()
}

// toolbar is the tab's controls over the picture's top edge, as the
// viewer's: Display (Fit or Original size), Keyboard (the keyboard mode),
// Ctrl+Alt+Del and Full screen.
func (sc *screenClient) toolbar(s *serviceTab) {
	back := func() {
		s.app.menuClosed()
		if sc.pic.Valid() {
			sc.pic.Focus()
		}
	}
	ui.Row().Key("screen-bar-lane").Style(style.Position(style.Absolute), style.Top(barTop), style.Left(0), style.Right(0), style.Justify(style.Center)).PassThrough(true).Children(func() {
		ui.Row().Key("screen-bar").Style(style.Align(style.Center), style.Gap(2), style.Padding(2, 6), style.Radius(barRadius), style.Background(style.Palette.
			Surface), style.BorderWidth(1), style.BorderColor(style.Palette.
			Border), style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 10, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)})).Children(func() {
			barMenu(s.app, "screen-display", barDisplay, L.ViewerDisplay(), func(m *ui.Menu) {
				sc.mu.Lock()
				original := sc.original
				sc.mu.Unlock()
				for i, label := range []string{L.ViewerFit(), L.ViewerOriginal()} {
					m.Item(label).Checked(original == (i == 1)).OnClick(func() {
						sc.mu.Lock()
						sc.original = i == 1
						sc.mu.Unlock()
						sc.bump()
						back()
					})
				}
			})
			if grabsKeyboard {
				barMenu(s.app, "screen-keyboard", barKeyboard, L.ViewerKeyboard(), func(m *ui.Menu) {
					mode := s.app.keyboardMode()
					for i, label := range []string{L.ViewerKeyboardMap(), L.ViewerKeyboardTranslate(), L.ViewerKeyboardLegacy()} {
						m.Item(label).Checked(keyboardModes[i] == mode).OnClick(func() {
							s.app.setKeyboardMode(keyboardModes[i])
							back()
						})
					}
				})
			}
			barMenu(s.app, "screen-actions", barActions, L.ViewerActions(), func(m *ui.Menu) {
				m.Item(L.ViewerTypeClipboard()).OnClick(func() {
					go sc.typeClipboard(s)
					back()
				})
				m.Item(L.ViewerCtrlAltDel()).OnClick(func() {
					go sc.ctrlAltDel()
					back()
				})
				m.Separator()
				m.Item(L.AIPaneServe()).Checked(sc.ai != nil).OnClick(func() {
					if sc.ai != nil {
						sc.serveAI(nil)
					} else {
						sc.serveAI(s)
					}
					sc.bump()
					back()
				})
			})
			if w := s.tabWindow(); w != nil {
				w.ensureSigs()
				ui.DynamicOn(func() bool {
					w.rev.Get()
					return w.fullScreen()
				}, func(full bool) {
					icon, label := barFullScreen, L.ViewerFullScreen()
					if full {
						icon, label = barExitFullScreen, L.ViewerExitFullScreen()
					}
					barButton("screen-full-screen", icon, label).OnClick(func() {
						w.win.SetFullScreen(!full)
						back()
					})
				})
			}
		})
	})
}
