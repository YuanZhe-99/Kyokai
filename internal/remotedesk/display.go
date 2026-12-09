package remotedesk

import (
	"math"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
)

const (
	minDesktopSide      = 200
	maxDesktopSide      = 8192
	maxDesktopPixels    = 32 << 20
	appleMinLongSide    = 800
	appleMinShortSide   = 525
	maxScaledCursorSide = 1024
)

// standardScaleSteps lists standard Windows RDP / desktop HiDPI scale steps.
var standardScaleSteps = []int{100, 125, 150, 175, 200, 225, 250, 300, 350, 400, 450, 500}

// SnapScale clamps percent to [100, 500] and snaps to the nearest standard
// desktop DPI scale step.
func SnapScale(percent int) int {
	if percent <= 100 {
		return 100
	}
	if percent >= 500 {
		return 500
	}
	best := standardScaleSteps[0]
	bestDiff := absInt(percent - best)
	for _, step := range standardScaleSteps[1:] {
		if d := absInt(percent - step); d < bestDiff {
			best = step
			bestDiff = d
		}
	}
	return best
}

// SnapScaleFromFactor converts a controller display scale factor (e.g. 2.0 on
// Retina macOS, 1.5 on 150% Windows) to the nearest standard DPI percentage.
func SnapScaleFromFactor(dip float64) int {
	if !(dip > 1.0) || math.IsNaN(dip) || math.IsInf(dip, 0) {
		return 100
	}
	return SnapScale(int(math.Round(dip * 100)))
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// clampDesktopPixels clamps (w, h) to [200, 8192] per side, scales down
// proportionally to stay within 32 megapixels, and aligns both axes to even
// multiples of 2.
func clampDesktopPixels(w, h int) (int, int) {
	w = max(minDesktopSide, min(w, maxDesktopSide))
	h = max(minDesktopSide, min(h, maxDesktopSide))
	if int64(w)*int64(h) > maxDesktopPixels {
		ratio := math.Sqrt(float64(maxDesktopPixels) / float64(int64(w)*int64(h)))
		w = max(minDesktopSide, int(float64(w)*ratio))
		h = max(minDesktopSide, int(float64(h)*ratio))
	}
	return max(minDesktopSide, w&^1), max(minDesktopSide, h&^1)
}

// planRDPDisplay returns the normalized physical pixel width, height, and
// DesktopScaleFactor percentage for RDP MS-RDPEDISP / TS_UD_CS_CORE.
func planRDPDisplay(cfg DisplayConfig) (w, h, scale int) {
	w, h = clampDesktopPixels(cfg.Width, cfg.Height)
	scale = SnapScale(cfg.Scale)
	return w, h, scale
}

// planAppleVirtualDisplay translates a pixel-based DisplayConfig into Apple
// Screen Sharing virtual display parameters (logical points, density 1 or 2,
// and maximum pixel bounds within Kyokai's 8192x8192 / 32 MP framebuffer cap).
func planAppleVirtualDisplay(cfg DisplayConfig) (logicalW, logicalH int, density float64, maxW, maxH int) {
	w, h := clampDesktopPixels(cfg.Width, cfg.Height)
	scale := SnapScale(cfg.Scale)
	density = 1.0
	if scale >= 125 {
		density = 2.0
	}
	logicalW = max(1, int(math.Round(float64(w)*100.0/float64(scale))))
	logicalH = max(1, int(math.Round(float64(h)*100.0/float64(scale))))

	// Match Apple's / Open Screen Sharing's minimum virtual display point bounds.
	longSide := float64(max(logicalW, logicalH))
	shortSide := float64(min(logicalW, logicalH))
	grow := max(1.0, max(appleMinLongSide/longSide, appleMinShortSide/shortSide))
	if grow > 1.0 {
		logicalW = int(math.Floor(float64(logicalW)*grow + 0.001))
		logicalH = int(math.Floor(float64(logicalH)*grow + 0.001))
	}

	// Ensure backing pixels never exceed Kyokai's 8192-per-side / 32 MP RFB limit.
	maxLogicalSide := int(float64(maxDesktopSide) / density)
	if logicalW > maxLogicalSide || logicalH > maxLogicalSide {
		ratio := float64(maxLogicalSide) / float64(max(logicalW, logicalH))
		logicalW = max(1, int(math.Floor(float64(logicalW)*ratio)))
		logicalH = max(1, int(math.Floor(float64(logicalH)*ratio)))
	}
	pixelArea := float64(logicalW) * density * float64(logicalH) * density
	if pixelArea > maxDesktopPixels {
		ratio := math.Sqrt(float64(maxDesktopPixels) / pixelArea)
		logicalW = max(1, int(math.Floor(float64(logicalW)*ratio)))
		logicalH = max(1, int(math.Floor(float64(logicalH)*ratio)))
	}

	return logicalW, logicalH, density, maxDesktopSide, maxDesktopSide
}

// planStandardVNCDisplay returns the target framebuffer pixels for RFB
// ExtendedDesktopSize (SetDesktopSize). Under AutoScale or Scale <= 100 it
// preserves full 1:1 Retina physical pixels; under an explicit Scale > 100 it
// scales dimensions by 100/Scale so users can enlarge unscaled X11/VNC desktops.
func planStandardVNCDisplay(cfg DisplayConfig) (w, h int) {
	if cfg.AutoScale || cfg.Scale <= 100 {
		return clampDesktopPixels(cfg.Width, cfg.Height)
	}
	scale := SnapScale(cfg.Scale)
	scaledW := int(math.Round(float64(cfg.Width) * 100.0 / float64(scale)))
	scaledH := int(math.Round(float64(cfg.Height) * 100.0 / float64(scale)))
	return clampDesktopPixels(scaledW, scaledH)
}

// scaleCursor nearest-neighbor scales a remote BGRA cursor (and its optional
// XOR invert mask) by integer factor when Apple Screen Sharing sends 1x cursor
// bitmaps for a 2x Retina framebuffer.
func scaleCursor(cur *bgra.Cursor, factor int) *bgra.Cursor {
	if cur == nil || factor <= 1 || cur.Width <= 0 || cur.Height <= 0 {
		return cur
	}
	sw, sh := cur.Width*factor, cur.Height*factor
	if sw > maxScaledCursorSide || sh > maxScaledCursorSide {
		return cur
	}
	out := &bgra.Cursor{
		Width:    sw,
		Height:   sh,
		HotspotX: cur.HotspotX * factor,
		HotspotY: cur.HotspotY * factor,
	}
	if len(cur.Pixels) >= cur.Width*cur.Height*4 {
		out.Pixels = make([]byte, sw*sh*4)
		for y := range cur.Height {
			for x := range cur.Width {
				si := (y*cur.Width + x) * 4
				b, g, r, a := cur.Pixels[si], cur.Pixels[si+1], cur.Pixels[si+2], cur.Pixels[si+3]
				for dy := range factor {
					row := (y*factor + dy) * sw
					for dx := range factor {
						di := (row + x*factor + dx) * 4
						out.Pixels[di] = b
						out.Pixels[di+1] = g
						out.Pixels[di+2] = r
						out.Pixels[di+3] = a
					}
				}
			}
		}
	}
	if len(cur.Invert) >= cur.Width*cur.Height {
		out.Invert = make([]byte, sw*sh)
		for y := range cur.Height {
			for x := range cur.Width {
				v := cur.Invert[y*cur.Width+x]
				if v == 0 {
					continue
				}
				for dy := range factor {
					row := (y*factor + dy) * sw
					for dx := range factor {
						out.Invert[row+x*factor+dx] = v
					}
				}
			}
		}
	}
	return out
}
