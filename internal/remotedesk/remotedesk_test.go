package remotedesk

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"testing"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
)

// TestDialTimeoutReleasesStream checks silent and disconnected handshakes on both protocols.
func TestDialTimeoutReleasesStream(t *testing.T) {
	for _, protocol := range []Protocol{ProtocolRDP, ProtocolVNC} {
		for _, earlyEOF := range []bool{false, true} {
			conn, peer := net.Pipe()
			if earlyEOF {
				_ = peer.Close()
			}
			cfg := Config{Protocol: protocol, Conn: conn, AuthMethod: AuthNone, DialTimeout: 100 * time.Millisecond}
			_, err := Dial(t.Context(), cfg, nil)
			if err == nil || !earlyEOF && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s, early EOF %v, got %v", protocol, earlyEOF, err)
			}
			if !earlyEOF {
				_ = peer.SetReadDeadline(time.Now().Add(time.Second))
				if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
					t.Fatalf("%s, peer after timeout: %v", protocol, err)
				}
			}
			_ = peer.Close()
		}
	}
}

// TestAudioResampler44100MonoTo48kStereo verifies PCM resampling from 44.1 kHz
// mono s16le to 48 kHz stereo float32 preserves duration and amplitude.
func TestAudioResampler44100MonoTo48kStereo(t *testing.T) {
	var r AudioResampler
	r.Configure(44100, 1, 16)
	const inFrames = 441
	raw := make([]byte, inFrames*2)
	for i := range inFrames {
		// 16384 -> +0.5 float32
		binary.LittleEndian.PutUint16(raw[i*2:], uint16(int16(16384)))
	}
	out := r.Convert(raw)
	if want := 480 * 2; len(out) != want {
		t.Fatalf("got %d float32 samples, want %d", len(out), want)
	}
	for i, v := range out {
		if math.Abs(float64(v)-0.5) > 0.01 {
			t.Fatalf("sample %d = %v, want ~0.5", i, v)
		}
	}
}

// TestAudioResampler48kStereoPassthrough verifies 48 kHz stereo s16le passes
// through with exact left/right channel separation.
func TestAudioResampler48kStereoPassthrough(t *testing.T) {
	var r AudioResampler
	r.Configure(48000, 2, 16)
	raw := make([]byte, 4)
	neg := int16(-16384)
	binary.LittleEndian.PutUint16(raw[0:2], uint16(int16(16384)))
	binary.LittleEndian.PutUint16(raw[2:4], uint16(neg))
	out := r.Convert(raw)
	if len(out) != 2 || math.Abs(float64(out[0])-0.5) > 0.001 || math.Abs(float64(out[1])+0.5) > 0.001 {
		t.Fatalf("got %v, want [0.5, -0.5]", out)
	}
}

// TestSnapScale verifies DPI factor and percentage snapping to standard steps.
func TestSnapScale(t *testing.T) {
	cases := []struct {
		factor float64
		want   int
	}{
		{0, 100},
		{1.0, 100},
		{1.25, 125},
		{1.5, 150},
		{1.75, 175},
		{2.0, 200},
		{2.5, 250},
		{3.0, 300},
		{6.0, 500},
	}
	for _, tc := range cases {
		if got := SnapScaleFromFactor(tc.factor); got != tc.want {
			t.Errorf("SnapScaleFromFactor(%v) = %d, want %d", tc.factor, got, tc.want)
		}
	}
}

// TestPlanRDPDisplay verifies RDP Retina physical pixels and DesktopScaleFactor.
func TestPlanRDPDisplay(t *testing.T) {
	cases := []struct {
		name                string
		cfg                 DisplayConfig
		wantW, wantH, wantS int
	}{
		{"retina_auto", DisplayConfig{Width: 2400, Height: 1600, Scale: 200, AutoScale: true}, 2400, 1600, 200},
		{"retina_150", DisplayConfig{Width: 2400, Height: 1600, Scale: 150, AutoScale: false}, 2400, 1600, 150},
		{"retina_100", DisplayConfig{Width: 2400, Height: 1600, Scale: 100, AutoScale: false}, 2400, 1600, 100},
		{"odd_align", DisplayConfig{Width: 1921, Height: 1081, Scale: 125, AutoScale: true}, 1920, 1080, 125},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, h, s := planRDPDisplay(tc.cfg)
			if w != tc.wantW || h != tc.wantH || s != tc.wantS {
				t.Fatalf("planRDPDisplay(%+v) = (%d, %d, %d), want (%d, %d, %d)",
					tc.cfg, w, h, s, tc.wantW, tc.wantH, tc.wantS)
			}
		})
	}
}

// TestPlanAppleVirtualDisplay verifies Retina logical point calculation,
// minimum virtual display bounds, and 8192 / 32 MP clamping.
func TestPlanAppleVirtualDisplay(t *testing.T) {
	t.Run("retina_2x_auto", func(t *testing.T) {
		lw, lh, density, maxW, maxH := planAppleVirtualDisplay(DisplayConfig{Width: 2400, Height: 1600, Scale: 200, AutoScale: true})
		if lw != 1200 || lh != 800 || density != 2.0 || maxW != 8192 || maxH != 8192 {
			t.Fatalf("got (%d, %d, %v, %d, %d), want (1200, 800, 2, 8192, 8192)", lw, lh, density, maxW, maxH)
		}
	})
	t.Run("retina_more_space_150", func(t *testing.T) {
		lw, lh, density, _, _ := planAppleVirtualDisplay(DisplayConfig{Width: 2400, Height: 1600, Scale: 150})
		if lw != 1600 || lh != 1067 || density != 2.0 {
			t.Fatalf("got (%d, %d, %v), want (1600, 1067, 2)", lw, lh, density)
		}
	})
	t.Run("scale_100_1x", func(t *testing.T) {
		lw, lh, density, _, _ := planAppleVirtualDisplay(DisplayConfig{Width: 2400, Height: 1600, Scale: 100})
		if lw != 2400 || lh != 1600 || density != 1.0 {
			t.Fatalf("got (%d, %d, %v), want (2400, 1600, 1)", lw, lh, density)
		}
	})
	t.Run("tiny_pane_grown_to_minimum", func(t *testing.T) {
		lw, lh, density, _, _ := planAppleVirtualDisplay(DisplayConfig{Width: 800, Height: 600, Scale: 200, AutoScale: true})
		if density != 2.0 || max(lw, lh) < appleMinLongSide || min(lw, lh) < appleMinShortSide {
			t.Fatalf("tiny pane not grown to Apple minimum: (%d, %d, %v)", lw, lh, density)
		}
	})
	t.Run("huge_5k_clamped_within_32mp", func(t *testing.T) {
		lw, lh, density, _, _ := planAppleVirtualDisplay(DisplayConfig{Width: 5120, Height: 2880, Scale: 125})
		pw := int(float64(lw) * density)
		ph := int(float64(lh) * density)
		if pw > maxDesktopSide || ph > maxDesktopSide || pw*ph > maxDesktopPixels {
			t.Fatalf("backing pixels %dx%d exceed RFB cap", pw, ph)
		}
	})
}

// TestPlanStandardVNCDisplay verifies that AutoScale preserves 1:1 Retina
// physical pixels while explicit Scale > 100 scales the VNC desktop dimensions.
func TestPlanStandardVNCDisplay(t *testing.T) {
	cases := []struct {
		name         string
		cfg          DisplayConfig
		wantW, wantH int
	}{
		{"auto_retina_1to1", DisplayConfig{Width: 2400, Height: 1600, Scale: 200, AutoScale: true}, 2400, 1600},
		{"explicit_100", DisplayConfig{Width: 2400, Height: 1600, Scale: 100, AutoScale: false}, 2400, 1600},
		{"explicit_150", DisplayConfig{Width: 2400, Height: 1600, Scale: 150, AutoScale: false}, 1600, 1066},
		{"explicit_200", DisplayConfig{Width: 2400, Height: 1600, Scale: 200, AutoScale: false}, 1200, 800},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, h := planStandardVNCDisplay(tc.cfg)
			if w != tc.wantW || h != tc.wantH {
				t.Fatalf("planStandardVNCDisplay(%+v) = (%d, %d), want (%d, %d)",
					tc.cfg, w, h, tc.wantW, tc.wantH)
			}
		})
	}
}

// TestScaleCursor verifies 2x nearest-neighbor scaling of cursor pixels,
// invert mask, dimensions, and hotspot.
func TestScaleCursor(t *testing.T) {
	cur := &bgra.Cursor{
		Width:    2,
		Height:   1,
		HotspotX: 1,
		HotspotY: 0,
		Pixels:   []byte{10, 20, 30, 255, 40, 50, 60, 128},
		Invert:   []byte{0, 1},
	}
	scaled := scaleCursor(cur, 2)
	if scaled.Width != 4 || scaled.Height != 2 || scaled.HotspotX != 2 || scaled.HotspotY != 0 {
		t.Fatalf("scaled geometry = %+v", scaled)
	}
	if len(scaled.Pixels) != 4*2*4 || scaled.Pixels[0] != 10 || scaled.Pixels[8] != 40 || scaled.Pixels[4*4+8] != 40 {
		t.Fatalf("unexpected scaled pixels: %v", scaled.Pixels)
	}
	if len(scaled.Invert) != 8 || scaled.Invert[0] != 0 || scaled.Invert[2] != 1 || scaled.Invert[6] != 1 {
		t.Fatalf("unexpected scaled invert mask: %v", scaled.Invert)
	}
}

// TestVNCSessionFlushBeforeDialReturns verifies ResizeFramebuffer during
// rfb.Dial (before vncSession.c is assigned) does not panic.
func TestVNCSessionFlushBeforeDialReturns(t *testing.T) {
	s := &vncSession{cursorScale: 1}
	s.flushPendingDisplay()
	if err := s.SetDisplayConfig(DisplayConfig{Width: 2400, Height: 1600, Scale: 200, AutoScale: true}); err != nil {
		t.Fatalf("SetDisplayConfig before c assigned: %v", err)
	}
}
