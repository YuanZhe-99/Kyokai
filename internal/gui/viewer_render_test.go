package gui

import (
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// solidRGBA returns an opaque w×h RGBA image filled with c.
func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// countMatchingPixels counts pixels in img whose RGB channels are all within
// tol of want.
func countMatchingPixels(img *image.RGBA, want color.RGBA, tol int) int {
	n := 0
	b := img.Bounds()
	abs := func(a, b uint8) int {
		d := int(a) - int(b)
		if d < 0 {
			return -d
		}
		return d
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			got := img.RGBAAt(x, y)
			if abs(got.R, want.R) <= tol && abs(got.G, want.G) <= tol && abs(got.B, want.B) <= tol {
				n++
			}
		}
	}
	return n
}

// TestViewerVideoPixelsRender verifies that every viewer mode (desktop
// single-display fit & original, desktop multi-display, desktop RDP/VNC
// screenClient, and mobile single-display & multi-display) actually paints
// decoded video pixels and updates them on subsequent Bitmap.Update /
// UpdateYUV frames without rebuilding the view tree.
// Regression: in MyGo 1.0, calling .Draw(...) on ui.Image(...) replaced
// ui.Image's internal paint callback, leaving desktop fit and multi-display
// viewers completely black.
func TestViewerVideoPixelsRender(t *testing.T) {
	green := color.RGBA{R: 20, G: 220, B: 40, A: 255}
	blue := color.RGBA{R: 30, G: 90, B: 235, A: 255}
	red := color.RGBA{R: 230, G: 35, B: 35, A: 255}
	yellow := color.RGBA{R: 235, G: 215, B: 20, A: 255}

	t.Run("desktop-single-fit-and-update", func(t *testing.T) {
		a := demoApp(t)
		v := &viewer{
			app: a, device: "213559601", title: "Workstation", preset: 1, fpsCap: "30 fps",
			phase:   localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"},
			pumping: true,
			start:   videoStart{Codec: "h264", Width: 1920, Height: 1080},
			imgs:    [3]*image.RGBA{solidRGBA(320, 180, green), solidRGBA(320, 180, blue), solidRGBA(320, 180, red)},
			shown:   -1,
			ready:   -1,
		}
		tt := ui.NewTester(v.view, 640, 360)
		tt.Frame()

		// Frame 1 mounts the bitmap (simulates updateFrame on first frame).
		v.mu.Lock()
		v.ready, v.readyAt = 0, time.Now()
		v.mu.Unlock()
		if !v.present() {
			t.Fatal("first present() did not report mounted=true")
		}
		v.bump()
		tt.Frame()
		tt.Frame()

		rendered := tt.Image()
		if got := countMatchingPixels(rendered, green, 8); got < 50000 {
			t.Fatalf("desktop fit frame 1 green pixels = %d, want >= 50000 (picture not painted!)", got)
		}
		// Fit factor should have been computed by DrawOver (1920x1080 in 640x360 at 1x -> fit=2).
		if f := v.fit.Load(); f < 2 {
			t.Fatalf("desktop fit factor = %d, want >= 2", f)
		}

		// Frame 2 updates the existing bitmap without bumping v.rev.
		v.mu.Lock()
		v.ready, v.readyAt = 1, time.Now()
		v.mu.Unlock()
		if v.present() {
			t.Fatal("second present() unexpectedly reported mounted=true")
		}
		tt.Frame()

		rendered = tt.Image()
		if got := countMatchingPixels(rendered, blue, 8); got < 50000 {
			t.Fatalf("desktop fit frame 2 blue pixels = %d, want >= 50000 (Bitmap.Update did not repaint)", got)
		}
	})

	t.Run("desktop-single-original", func(t *testing.T) {
		a := demoApp(t)
		v := &viewer{
			app: a, device: "213559601", title: "Workstation", preset: 1, fpsCap: "30 fps",
			phase:    localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"},
			pumping:  true,
			original: true,
			start:    videoStart{Codec: "h264", Width: 320, Height: 180},
			bm:       ui.NewBitmap(solidRGBA(320, 180, green)),
			shown:    -1,
			ready:    -1,
		}
		tt := ui.NewTester(v.view, 640, 360)
		tt.Frame()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), green, 8); got < 40000 {
			t.Fatalf("desktop original green pixels = %d, want >= 40000", got)
		}
	})

	t.Run("desktop-multi-display-and-update", func(t *testing.T) {
		a := demoApp(t)
		ds0 := &displayStream{
			index: 0,
			start: videoStart{Codec: "h264", Width: 1920, Height: 1080},
			imgs:  [3]*image.RGBA{solidRGBA(320, 180, red), solidRGBA(320, 180, yellow), solidRGBA(320, 180, green)},
			shown: -1, ready: 0, readyAt: time.Now(),
		}
		ds1 := &displayStream{
			index: 1,
			start: videoStart{Codec: "h264", Width: 1920, Height: 1080},
			imgs:  [3]*image.RGBA{solidRGBA(320, 180, blue), solidRGBA(320, 180, green), solidRGBA(320, 180, red)},
			shown: -1, ready: 0, readyAt: time.Now(),
		}
		v := &viewer{
			app: a, device: "213559601", title: "Dual", preset: 1, fpsCap: "30 fps",
			phase:   localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"},
			pumping: true,
			displays: hostDisplays{
				List: []hostDisplay{
					{X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
					{X: 1920, Y: 0, Width: 1920, Height: 1080},
				},
			},
			watched: []int{0, 1},
			streams: map[int]*displayStream{0: ds0, 1: ds1},
			shown:   -1, ready: -1,
		}
		tt := ui.NewTester(v.view, 900, 400)
		tt.Frame()
		tt.Frame()

		rendered := tt.Image()
		if got := countMatchingPixels(rendered, red, 8); got < 25000 {
			t.Fatalf("desktop multi display 0 red pixels = %d, want >= 25000", got)
		}
		if got := countMatchingPixels(rendered, blue, 8); got < 25000 {
			t.Fatalf("desktop multi display 1 blue pixels = %d, want >= 25000", got)
		}

		// Update display 0 without bumping v.rev.
		ds0.mu.Lock()
		ds0.ready, ds0.readyAt = 1, time.Now()
		ds0.mu.Unlock()
		if ds0.present() {
			t.Fatal("second multi present() unexpectedly reported mounted=true")
		}
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), yellow, 8); got < 25000 {
			t.Fatalf("desktop multi display 0 updated yellow pixels = %d, want >= 25000", got)
		}
		if f := ds0.fit.Load(); f < 2 {
			t.Fatalf("multi display 0 fit factor = %d, want >= 2", f)
		}
	})

	t.Run("desktop-viewer-window-and-split-pane", func(t *testing.T) {
		a := demoApp(t)
		vw := &viewerWindow{app: a, main: true}
		a.main, a.lastWin = vw, vw
		vw.homeGroupLocked()

		mk := func(id, title string, c1, c2 color.RGBA) *viewer {
			v := &viewer{
				app: a, device: id, title: title, preset: 1, fpsCap: "30 fps",
				phase:   localapi.SessionInfo{ID: 1, DeviceID: id, State: "connected"},
				pumping: true,
				start:   videoStart{Codec: "h264", Width: 640, Height: 360},
				imgs:    [3]*image.RGBA{solidRGBA(320, 180, c1), solidRGBA(320, 180, c2), solidRGBA(320, 180, red)},
				shown:   -1, ready: -1,
			}
			a.viewers[id] = v
			vw.tabs = append(vw.tabs, v)
			vw.placeLocked(v, nil, zoneMiddle)
			v.setTabWindow(vw)
			return v
		}
		left := mk("213559601", "Left", green, yellow)
		right := mk("657365333", "Right", blue, red)
		vw.placeLocked(right, left, zoneRight)

		tt := ui.NewTester(vw.view, 1280, 720)
		tt.Frame()

		// Frame 1 on both panes mounts their bitmaps inside the full window shell.
		left.mu.Lock()
		left.ready, left.readyAt = 0, time.Now()
		left.mu.Unlock()
		if !left.present() {
			t.Fatal("left first present() did not report mounted=true")
		}
		left.bump()

		right.mu.Lock()
		right.ready, right.readyAt = 0, time.Now()
		right.mu.Unlock()
		if !right.present() {
			t.Fatal("right first present() did not report mounted=true")
		}
		right.bump()
		tt.Frame()
		tt.Frame()

		rendered := tt.Image()
		if got := countMatchingPixels(rendered, green, 8); got < 40000 {
			t.Fatalf("split-pane left green pixels = %d, want >= 40000", got)
		}
		if got := countMatchingPixels(rendered, blue, 8); got < 40000 {
			t.Fatalf("split-pane right blue pixels = %d, want >= 40000", got)
		}

		// Frame 2 updates left pane without bumping v.rev.
		left.mu.Lock()
		left.ready, left.readyAt = 1, time.Now()
		left.mu.Unlock()
		if left.present() {
			t.Fatal("left second present() unexpectedly reported mounted=true")
		}
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), yellow, 8); got < 40000 {
			t.Fatalf("split-pane left updated yellow pixels = %d, want >= 40000", got)
		}
	})

	t.Run("nv12-updateyuv-renders-and-updates", func(t *testing.T) {
		mkNV12 := func(w, h int, y, u, v byte) []byte {
			buf := make([]byte, w*h*3/2)
			for i := range w * h {
				buf[i] = y
			}
			uv := buf[w*h:]
			for i := 0; i < len(uv); i += 2 {
				uv[i] = u
				uv[i+1] = v
			}
			return buf
		}
		// BT.601 limited-range approximate green (Y=145,U=54,V=34) and red (Y=81,U=90,V=240).
		nvGreen := mkNV12(160, 90, 145, 54, 34)
		nvRed := mkNV12(160, 90, 81, 90, 240)
		a := demoApp(t)
		v := &viewer{
			app: a, device: "213559601", title: "HW", preset: 1, fpsCap: "30 fps",
			phase:     localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"},
			pumping:   true,
			start:     videoStart{Codec: "h264", Width: 160, Height: 90},
			nv12Mode:  true,
			nv12s:     [3][]byte{nvGreen, nvRed, nvGreen},
			nv12Sizes: [3][2]int{{160, 90}, {160, 90}, {160, 90}},
			shown:     -1, ready: -1,
		}
		tt := ui.NewTester(v.view, 640, 360)
		tt.Frame()

		v.mu.Lock()
		v.ready, v.readyAt = 0, time.Now()
		v.mu.Unlock()
		if !v.present() {
			t.Fatal("NV12 first present() did not report mounted=true")
		}
		v.bump()
		tt.Frame()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), color.RGBA{R: 0, G: 255, B: 0, A: 255}, 40); got < 50000 {
			t.Fatalf("NV12 frame 1 green pixels = %d, want >= 50000", got)
		}

		v.mu.Lock()
		v.ready, v.readyAt = 1, time.Now()
		v.mu.Unlock()
		v.present()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), color.RGBA{R: 255, G: 0, B: 0, A: 255}, 40); got < 50000 {
			t.Fatalf("NV12 frame 2 red pixels = %d, want >= 50000", got)
		}
	})

	t.Run("desktop-screenclient-rdp-vnc", func(t *testing.T) {
		a := demoApp(t)
		s := &serviceTab{app: a, key: "svc-rdp", title: "Server", service: "rdp"}
		sc := newScreen(s)
		sc.fb = bgra.New(320, 180)
		sc.pics = [3]*image.RGBA{solidRGBA(320, 180, green), solidRGBA(320, 180, blue), solidRGBA(320, 180, red)}
		tt := ui.NewTester(func() { sc.view(s) }, 640, 360)
		tt.Frame()

		sc.mu.Lock()
		sc.ready = 0
		sc.mu.Unlock()
		sc.present()
		tt.Frame()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), green, 8); got < 50000 {
			t.Fatalf("screenClient frame 1 green pixels = %d, want >= 50000", got)
		}

		sc.mu.Lock()
		sc.ready = 1
		sc.mu.Unlock()
		sc.present()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), blue, 8); got < 50000 {
			t.Fatalf("screenClient frame 2 blue pixels = %d, want >= 50000", got)
		}
	})

	t.Run("mobile-single-and-update", func(t *testing.T) {
		a := demoApp(t)
		a.initMobile()
		v := a.newViewer("213559601", localapi.About{Name: "Studio Mac"}, desktopWant, false, 0)
		v.mu.Lock()
		v.phase = localapi.SessionInfo{ID: 1, DeviceID: "213559601", State: "connected"}
		v.pumping = true
		v.start = videoStart{Codec: "h264", Width: 320, Height: 180}
		v.imgs = [3]*image.RGBA{solidRGBA(320, 180, green), solidRGBA(320, 180, blue), solidRGBA(320, 180, red)}
		v.shown = -1
		v.ready = 0
		v.readyAt = time.Now()
		v.mu.Unlock()
		a.mobile.activeSession = v.tabKey()
		a.mobile.bump()

		tt := ui.NewTester(a.MobileView, 390, 844)
		tt.Frame()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), green, 8); got < 25000 {
			t.Fatalf("mobile viewer frame 1 green pixels = %d, want >= 25000", got)
		}

		v.mu.Lock()
		v.ready, v.readyAt = 1, time.Now()
		v.mu.Unlock()
		v.present()
		tt.Frame()
		if got := countMatchingPixels(tt.Image(), blue, 8); got < 25000 {
			t.Fatalf("mobile viewer frame 2 blue pixels = %d, want >= 25000", got)
		}
	})
}
