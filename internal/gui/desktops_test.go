package gui

import (
	"errors"
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/Kyokai/internal/remotedesk"
	L "github.com/YuanZhe-99/Kyokai/locales"
)

// TestGuardEndsOnlyThePane is the regression test for a server crashing the
// app: a panic in a client's dial or session becomes errUnreadable, which
// ends its tab with a note.
func TestGuardEndsOnlyThePane(t *testing.T) {
	err := guard(func() error {
		var pix []byte
		_ = pix[7] // what an unchecked rectangle did in the VNC decoder
		return nil
	})
	if !errors.Is(err, errUnreadable) {
		t.Fatalf("guard after a panic = %v, want errUnreadable", err)
	}
	want := errors.New("plain")
	if err := guard(func() error { return want }); err != want {
		t.Errorf("guard passed %v, want %v", err, want)
	}
	s := &serviceTab{service: serviceVNC}
	s.settle(nil, err, nil)
	if s.phase != svcEnded || s.note != L.ServiceUnreadable() {
		t.Errorf("settle(errUnreadable): phase %q, note %q", s.phase, s.note)
	}
}

// TestNoSecureSignInAsks checks that a password that met a server offering
// no secure sign-in brings the form back with a note naming the method to
// choose: "On the remote screen" for Remote Desktop, "Password only" for VNC.
func TestNoSecureSignInAsks(t *testing.T) {
	for _, c := range []struct{ service, note string }{
		{serviceRDP, L.ServiceRDPNoNLA(L.ServiceMethodScreen())},
		{serviceVNC, L.ServiceVNCWeakSignIn(L.ServiceMethodPasswordOnly())},
	} {
		s := &serviceTab{service: c.service}
		s.settle(nil, errNoSecureSignIn, nil)
		if s.phase != svcForm || s.note != c.note {
			t.Errorf("%s: phase %q, note %q", c.service, s.phase, s.note)
		}
	}
}

// TestScreenRotatesPictures checks the picture rotation that keeps the
// main thread off the lock: an update converts BGRA into the picture
// neither shown nor waiting, and never writes the one the bitmap shows.
func TestScreenRotatesPictures(t *testing.T) {
	sc := newScreen(&serviceTab{})
	fb := sc.resize(2, 1)
	copy(fb.Pix, []byte{1, 2, 3, 0, 4, 5, 6, 0})
	sc.updated(image.Rect(0, 0, 2, 1))
	if sc.ready < 0 {
		t.Fatal("no picture waiting after an update")
	}
	if got := sc.pics[sc.ready].Pix; string(got) != string([]byte{3, 2, 1, 0xff, 6, 5, 4, 0xff}) {
		t.Errorf("converted %v", got)
	}
	// As present would: the waiting picture becomes the bitmap's.
	sc.shown, sc.ready = sc.ready, -1
	shown := sc.pics[sc.shown]
	before := string(shown.Pix)
	for i := range 4 {
		fb.Pix[0] = byte(10 + i)
		sc.updated(image.Rect(0, 0, 1, 1))
		if sc.ready == sc.shown {
			t.Fatalf("update %d wrote the shown picture", i)
		}
		if got := sc.pics[sc.ready].Pix[2]; got != byte(10+i) {
			t.Errorf("update %d: blue %d", i, got)
		}
	}
	if string(shown.Pix) != before {
		t.Error("the shown picture changed")
	}
}

// TestEndGrabWithoutGrab is the regression test for the first endGrab
// loading the core library on the main thread: with nothing grabbed it
// returns before asking for the library.
func TestEndGrabWithoutGrab(t *testing.T) {
	loaded := false
	saved := coreLib
	coreLib = func() (*core.Lib, error) { loaded = true; return nil, errors.New("not loaded in tests") }
	defer func() { coreLib = saved }()
	(&serviceTab{}).endGrab()
	if loaded {
		t.Error("endGrab loaded the core library with nothing grabbed")
	}
}

// TestComputeDisplayConfigRetina verifies Retina/HiDPI dynamic resolution,
// explicit scale overrides, DisableHiDPI, and fixed resolution presets.
func TestComputeDisplayConfigRetina(t *testing.T) {
	cases := []struct {
		name         string
		boxW, boxH   float32
		dip          float32
		dynamic      bool
		resolution   string
		scalePref    int
		disableHiDPI bool
		wantOK       bool
		want         remotedesk.DisplayConfig
	}{
		{
			name: "1x_dynamic_auto", boxW: 1200, boxH: 800, dip: 1.0, dynamic: true,
			wantOK: true, want: remotedesk.DisplayConfig{Width: 1200, Height: 800, Scale: 100, AutoScale: true},
		},
		{
			name: "1.5x_hidpi_dynamic_auto", boxW: 1200, boxH: 800, dip: 1.5, dynamic: true,
			wantOK: true, want: remotedesk.DisplayConfig{Width: 1800, Height: 1200, Scale: 150, AutoScale: true},
		},
		{
			name: "2x_retina_dynamic_auto", boxW: 1024, boxH: 593, dip: 2.0, dynamic: true,
			wantOK: true, want: remotedesk.DisplayConfig{Width: 2048, Height: 1186, Scale: 200, AutoScale: true},
		},
		{
			name: "2x_retina_explicit_150", boxW: 1200, boxH: 800, dip: 2.0, dynamic: true, scalePref: 150,
			wantOK: true, want: remotedesk.DisplayConfig{Width: 2400, Height: 1600, Scale: 150, AutoScale: false},
		},
		{
			name: "2x_retina_disable_hidpi", boxW: 1200, boxH: 800, dip: 2.0, dynamic: true, disableHiDPI: true,
			wantOK: true, want: remotedesk.DisplayConfig{Width: 1200, Height: 800, Scale: 100, AutoScale: true},
		},
		{
			name: "fixed_1080p_auto_stays_100", boxW: 1200, boxH: 800, dip: 2.0, resolution: "1920x1080",
			wantOK: true, want: remotedesk.DisplayConfig{Width: 1920, Height: 1080, Scale: 100, AutoScale: true},
		},
		{
			name: "fixed_1440p_auto_150_on_retina", boxW: 1200, boxH: 800, dip: 2.0, resolution: "2560x1440",
			wantOK: true, want: remotedesk.DisplayConfig{Width: 2560, Height: 1440, Scale: 150, AutoScale: true},
		},
		{
			name: "fixed_4k_auto_200_on_retina", boxW: 1200, boxH: 800, dip: 2.0, resolution: "3840x2160",
			wantOK: true, want: remotedesk.DisplayConfig{Width: 3840, Height: 2160, Scale: 200, AutoScale: true},
		},
		{
			name: "fit_without_preset", boxW: 1200, boxH: 800, dip: 2.0, dynamic: false,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := computeDisplayConfig(tc.boxW, tc.boxH, tc.dip, tc.dynamic, tc.resolution, tc.scalePref, tc.disableHiDPI)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("computeDisplayConfig = (%+v, %v), want (%+v, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

type pointerCaptureDesk struct {
	fakeRemoteDesk
	px, py int
}

func (d *pointerCaptureDesk) pointer(x, y int, _ uint8) error {
	d.px, d.py = x, y
	return nil
}

// TestScreenOriginalSizeRetinaAndPointer verifies that Original size divides
// framebuffer pixels by dipScale on Retina displays (1:1 physical pixels) and
// maps pointer events accurately across the scaled layout box.
func TestScreenOriginalSizeRetinaAndPointer(t *testing.T) {
	w, h := originalDisplayPoints(2000, 1000, 2.0, false)
	if w != 1000 || h != 500 {
		t.Fatalf("originalDisplayPoints(2000, 1000, 2.0, false) = (%v, %v), want (1000, 500)", w, h)
	}
	w1, h1 := originalDisplayPoints(2000, 1000, 2.0, true)
	if w1 != 2000 || h1 != 1000 {
		t.Fatalf("originalDisplayPoints(2000, 1000, 2.0, true) = (%v, %v), want (2000, 1000)", w1, h1)
	}

	desk := &pointerCaptureDesk{}
	sc := newScreen(&serviceTab{app: &App{}})
	sc.desk = desk
	sc.resize(2000, 1000)
	sc.mu.Lock()
	sc.original = true
	sc.dipScale = 2.0
	sc.box = ui.Rect{W: 1000, H: 500}
	sc.mu.Unlock()
	if !sc.input(remoteEv{kind: evPointerMove, x: 500, y: 250}) {
		t.Fatal("input returned false")
	}
	// Center of 1000x500 logical box maps to center of 2000x1000 framebuffer.
	if desk.px < 998 || desk.px > 1001 || desk.py < 498 || desk.py > 501 {
		t.Fatalf("pointer mapped to (%d, %d), want ~(999, 499)", desk.px, desk.py)
	}
}

// TestScreenToolbarHeaderDockingAndFold verifies that RDP/VNC screenClient
// docks into the pane header when wide, undocks when narrow, and persists
// floating fold state.
func TestScreenToolbarHeaderDockingAndFold(t *testing.T) {
	a := &App{stateDir: t.TempDir()}
	s := &serviceTab{app: a, device: "123456789", service: serviceVNC, key: "123456789:vnc"}
	sc := newScreen(s)
	s.client = sc

	// Without a live bitmap, toolbar never docks into the header.
	sc.barW = 160
	if s.barInHead(500) {
		t.Fatal("toolbar docked before bitmap was ready")
	}

	// Simulate a presented bitmap.
	sc.mu.Lock()
	sc.bm = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8)))
	sc.mu.Unlock()
	if s.barInHead(160 + 2*barDragRoom) {
		t.Fatal("toolbar docked without slack")
	}
	if !s.barInHead(160 + 2*barDragRoom + barHeadSlack) {
		t.Fatal("toolbar did not dock when header had room")
	}
	if !s.barInHead(160 + 2*barDragRoom) {
		t.Fatal("toolbar undocked while barDragRoom remained")
	}
	if s.barInHead(160 + 2*barDragRoom - 1) {
		t.Fatal("toolbar stayed docked below barDragRoom")
	}

	// Flush as on quit before reading the file or removing the profile.
	for _, folded := range []bool{true, false} {
		sc.fold(folded)
		if err := a.writePrefs(); err != nil {
			t.Fatal(err)
		}
		saved, ok := loadPrefs(a.stateDir).ServiceViewers[s.device+":"+s.service]
		if !ok || saved.Folded != folded || a.serviceViewerPrefs(s.device, s.service).Folded != folded {
			t.Fatalf("toolbar fold state did not persist: want %t, saved %+v, present %t", folded, saved, ok)
		}
	}
}

type scrollCaptureDesk struct {
	fakeRemoteDesk
	dx, dy  float64
	precise bool
}

func (d *scrollCaptureDesk) scroll(_, _ int, dx, dy float64, precise bool) error {
	d.dx, d.dy, d.precise = dx, dy, precise
	return nil
}

// TestScreenScrollPrecisionAndReverse verifies that discrete mouse wheels
// scale by wheelNotches*20 with precise=false, trackpad events preserve raw
// DIPs with precise=true, and ReverseScroll negates both axes.
func TestScreenScrollPrecisionAndReverse(t *testing.T) {
	desk := &scrollCaptureDesk{}
	sc := newScreen(&serviceTab{app: &App{}})
	sc.desk = desk
	sc.resize(1280, 720)
	sc.mu.Lock()
	sc.box = ui.Rect{W: 1280, H: 720}
	sc.mu.Unlock()

	// Discrete wheel down (1 notch = notchDIPs()).
	sc.input(remoteEv{kind: evScroll, x: 100, y: 100, dy: notchDIPs(), precise: false})
	if desk.precise || desk.dy != 20 {
		t.Fatalf("discrete wheel: dy=%v precise=%v, want dy=20 precise=false", desk.dy, desk.precise)
	}

	// Precise trackpad scroll: raw DIPs preserved with precise=true.
	sc.input(remoteEv{kind: evScroll, x: 100, y: 100, dx: 2.5, dy: 4.5, precise: true})
	if !desk.precise || desk.dx != 2.5 || desk.dy != 4.5 {
		t.Fatalf("precise trackpad: (%v, %v, %v), want (2.5, 4.5, true)", desk.dx, desk.dy, desk.precise)
	}

	// ReverseScroll inverts both axes.
	sc.mu.Lock()
	sc.reverseScroll = true
	sc.mu.Unlock()
	sc.input(remoteEv{kind: evScroll, x: 100, y: 100, dx: 2.5, dy: 4.5, precise: true})
	if !desk.precise || desk.dx != -2.5 || desk.dy != -4.5 {
		t.Fatalf("reversed trackpad: (%v, %v, %v), want (-2.5, -4.5, true)", desk.dx, desk.dy, desk.precise)
	}
}
