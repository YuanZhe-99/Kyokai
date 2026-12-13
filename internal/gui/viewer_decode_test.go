package gui

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/core"
)

// TestWantsNV12Selection verifies that only YUV-outputting codecs at full even
// 4:2:0 size request NV12, while raw-rgba, mjpeg, 4:4:4, shrunk and skipped
// frames never request NV12 (regression for 1.2.2 full-size decode failure).
func TestWantsNV12Selection(t *testing.T) {
	cases := []struct {
		name   string
		start  videoStart
		fit    int
		behind bool
		want   bool
	}{
		{"h264 full even", videoStart{Codec: "h264", Width: 1920, Height: 1080}, 1, false, true},
		{"hevc full even", videoStart{Codec: "hevc", Width: 3840, Height: 2160}, 1, false, true},
		{"vp9-sw full even", videoStart{Codec: "vp9-sw", Width: 1280, Height: 720}, 1, false, true},
		{"av1 full even", videoStart{Codec: "av1", Width: 1280, Height: 720}, 1, false, true},
		{"vp8 full even", videoStart{Codec: "vp8", Width: 640, Height: 360}, 1, false, true},
		{"raw-rgba full even", videoStart{Codec: "raw-rgba", Width: 320, Height: 180}, 1, false, false},
		{"mjpeg full even", videoStart{Codec: "mjpeg", Width: 1920, Height: 1080}, 1, false, false},
		{"unknown codec", videoStart{Codec: "future-codec", Width: 1920, Height: 1080}, 1, false, false},
		{"i444 full colour", videoStart{Codec: "vp9-sw", Width: 1920, Height: 1080, I444: true}, 1, false, false},
		{"odd width", videoStart{Codec: "h264", Width: 1921, Height: 1080}, 1, false, false},
		{"half fit", videoStart{Codec: "hevc", Width: 1920, Height: 1080}, 2, false, false},
		{"behind skip", videoStart{Codec: "hevc", Width: 1920, Height: 1080}, 1, true, false},
	}
	for _, c := range cases {
		if got := wantsNV12(c.start, c.fit, c.behind); got != c.want {
			t.Errorf("%s: wantsNV12 = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestLazySlotAllocation verifies that begin() does not eagerly allocate three
// full-size RGBA buffers before frames arrive (saving ~95 MiB at 4K NV12).
func TestLazySlotAllocation(t *testing.T) {
	v := &viewer{shown: -1, ready: -1}
	v.begin(videoStart{Codec: "hevc", Width: 3840, Height: 2160})
	for i, img := range v.imgs {
		if img != nil {
			t.Fatalf("viewer.imgs[%d] eagerly allocated at begin", i)
		}
	}
	ds := &displayStream{shown: -1, ready: -1}
	ds.begin(videoStart{Codec: "hevc", Width: 3840, Height: 2160})
	for i, img := range ds.imgs {
		if img != nil {
			t.Fatalf("displayStream.imgs[%d] eagerly allocated at begin", i)
		}
	}
}

// TestHiddenTabThrottlesAndRestores verifies that an off-screen desktop tab
// requests backgroundFPS after backgroundAfter without mutating fpsCap, and
// restores its full cap and asks for a key frame as soon as it becomes visible.
func TestHiddenTabThrottlesAndRestores(t *testing.T) {
	w := &viewerWindow{}
	v := &viewer{
		fpsCap: "120 fps",
		out:    make(chan []byte, 8),
		shown:  -1,
		ready:  -1,
	}
	v.home.Store(w)
	t0 := time.Now()
	v.builtAt.Store(t0.Add(-5 * time.Second).UnixNano())
	keyReq := append([]byte{packetControl}, `{"type":"key-frame"}`...)

	// First unseen tick records hiddenSince, does not throttle yet.
	v.syncHidden(t0, keyReq, false, nil)
	if v.hidden || len(v.out) != 0 {
		t.Fatalf("throttled too early: hidden=%v out=%d", v.hidden, len(v.out))
	}

	// After backgroundAfter, viewer requests backgroundFPS while keeping fpsCap.
	v.syncHidden(t0.Add(backgroundAfter), keyReq, false, nil)
	if !v.hidden {
		t.Fatal("viewer did not enter hidden throttle")
	}
	if v.fpsCap != "120 fps" {
		t.Fatalf("fpsCap mutated to %q", v.fpsCap)
	}
	if len(v.out) != 1 {
		t.Fatalf("expected 1 quality packet, got %d", len(v.out))
	}
	var q struct {
		Type string `json:"type"`
		FPS  int    `json:"fps"`
	}
	p := <-v.out
	if err := json.Unmarshal(p[1:], &q); err != nil || q.Type != "quality" || q.FPS != backgroundFPS {
		t.Fatalf("unexpected throttled packet: %s (%v)", p[1:], err)
	}

	// Becoming visible again immediately restores 120 fps and requests a key frame.
	v.restoreIfHidden()
	if v.hidden {
		t.Fatal("viewer stayed hidden after restoreIfHidden")
	}
	if len(v.out) != 2 {
		t.Fatalf("expected quality + key-frame packets, got %d", len(v.out))
	}
	p1, p2 := <-v.out, <-v.out
	if err := json.Unmarshal(p1[1:], &q); err != nil || q.Type != "quality" || q.FPS != 120 {
		t.Fatalf("unexpected restored quality packet: %s (%v)", p1[1:], err)
	}
	var kf struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(p2[1:], &kf); err != nil || kf.Type != "key-frame" {
		t.Fatalf("unexpected key-frame packet: %s (%v)", p2[1:], err)
	}
}

// findCoreLibForTest locates a built kyokai_core library for decoder
// integration tests (KYOKAI_CORE_LIB or core/target/{release,debug}).
func findCoreLibForTest() string {
	if p := os.Getenv("KYOKAI_CORE_LIB"); p != "" {
		return p
	}
	name := core.LibraryName()
	for _, rel := range []string{
		filepath.Join("..", "..", "core", "target", "release", name),
		filepath.Join("..", "..", "core", "target", "debug", name),
	} {
		if abs, err := filepath.Abs(rel); err == nil {
			if _, statErr := os.Stat(abs); statErr == nil {
				return abs
			}
		}
	}
	return ""
}

// TestViewerShowFullSizeRawAndMJPEG is the permanent regression test for 1.2.2's
// full-size raw-rgba and mjpeg NV12 decode failure across fit=1, fit=2, fit=4,
// behind=true, and both single-display and multi-display viewers.
func TestViewerShowFullSizeRawAndMJPEG(t *testing.T) {
	libPath := findCoreLibForTest()
	if libPath == "" {
		t.Skip("no built kyokai_core library found; build core or set KYOKAI_CORE_LIB")
	}
	lib, err := core.Load(libPath)
	if err != nil {
		t.Fatalf("core.Load(%q): %v", libPath, err)
	}

	// 1. 320x180 raw-rgba placeholder frame.
	rawStart := videoStart{Codec: "raw-rgba", Width: 320, Height: 180}
	rawFrame := make([]byte, 320*180*4)
	for i := 0; i < len(rawFrame); i += 4 {
		rawFrame[i], rawFrame[i+1], rawFrame[i+2], rawFrame[i+3] = 20, 140, 220, 255
	}

	// 2. 640x360 synthetic JPEG frame (NanoKVM Raw MJPEG).
	mjpegStart := videoStart{Codec: "mjpeg", Width: 640, Height: 360}
	srcImg := image.NewRGBA(image.Rect(0, 0, 640, 360))
	for y := range 360 {
		for x := range 640 {
			srcImg.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, srcImg, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	jpgFrame := jpgBuf.Bytes()

	for _, tc := range []struct {
		name  string
		start videoStart
		frame []byte
	}{
		{"raw-rgba", rawStart, rawFrame},
		{"mjpeg", mjpegStart, jpgFrame},
	} {
		t.Run(tc.name, func(t *testing.T) {
			startJSON, _ := json.Marshal(tc.start)
			dec, err := lib.OpenDecoder(startJSON)
			if err != nil {
				t.Fatalf("OpenDecoder: %v", err)
			}
			defer dec.Close()

			// Single-display viewer: fit=1 -> fit=2 -> fit=4 -> fit=1 -> behind=true.
			v := &viewer{fpsCap: "60 fps", shown: -1, ready: -1}
			v.begin(tc.start)
			for _, step := range []struct {
				fit    int32
				behind bool
				wantW  int
				wantH  int
			}{
				{1, false, tc.start.Width, tc.start.Height},
				{2, false, shrunk(tc.start.Width, 2), shrunk(tc.start.Height, 2)},
				{4, false, shrunk(tc.start.Width, 4), shrunk(tc.start.Height, 4)},
				{1, false, tc.start.Width, tc.start.Height},
				{1, true, 0, 0},
			} {
				v.fit.Store(step.fit)
				if err := v.show(dec, tc.frame, step.behind); err != nil {
					t.Fatalf("viewer.show(fit=%d, behind=%v): %v", step.fit, step.behind, err)
				}
				if !step.behind {
					if v.ready < 0 || v.slotNV12[v.ready] || v.imgs[v.ready] == nil {
						t.Fatalf("fit=%d: expected RGBA ready slot, got ready=%d nv12=%v img=%v",
							step.fit, v.ready, v.slotNV12[v.ready], v.imgs[v.ready] != nil)
					}
					if got := v.imgs[v.ready].Rect.Size(); got.X != step.wantW || got.Y != step.wantH {
						t.Fatalf("fit=%d: got %dx%d, want %dx%d", step.fit, got.X, got.Y, step.wantW, step.wantH)
					}
					v.shown, v.ready = v.ready, -1
				}
			}

			// Multi-display stream: fit=1 -> fit=2 -> behind=true.
			ds := &displayStream{index: 0, shown: -1, ready: -1}
			ds.begin(tc.start)
			for _, fit := range []int32{1, 2, 1} {
				ds.fit.Store(fit)
				if err := v.showStream(ds, dec, tc.frame, false); err != nil {
					t.Fatalf("showStream(fit=%d): %v", fit, err)
				}
				if ds.ready < 0 || ds.slotNV12[ds.ready] || ds.imgs[ds.ready] == nil {
					t.Fatalf("showStream(fit=%d): expected RGBA slot", fit)
				}
				ds.shown, ds.ready = ds.ready, -1
			}
			if err := v.showStream(ds, dec, tc.frame, true); err != nil {
				t.Fatalf("showStream(behind=true): %v", err)
			}
		})
	}
}
