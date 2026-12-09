package gui

import (
	"image"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/bgra"
)

// TestConvertBGRASubRect verifies that 64-bit word-swapped BGRA->RGBA conversion
// updates only the requested dirty rectangle and forces opaque alpha.
func TestConvertBGRASubRect(t *testing.T) {
	src := bgra.New(5, 3)
	dst := image.NewRGBA(image.Rect(0, 0, 5, 3))
	// Fill src with distinct (B, G, R, A=0) pixels.
	for y := 0; y < 3; y++ {
		for x := 0; x < 5; x++ {
			off := y*src.Stride + x*4
			src.Pix[off+0] = byte(10 + x)      // B
			src.Pix[off+1] = byte(50 + y)      // G
			src.Pix[off+2] = byte(100 + x + y) // R
			src.Pix[off+3] = 0x00              // A (should become 0xff)
		}
	}
	dirty := image.Rect(1, 1, 5, 3) // width=4 (even) and tests odd x start
	convertBGRA(dst, src, dirty)

	// Pixel outside dirty rect remains untouched (0).
	if dst.Pix[0] != 0 || dst.Pix[3] != 0 {
		t.Fatalf("outside pixel modified: %v", dst.Pix[:4])
	}
	// Every pixel inside dirty rect has R, G, B, 0xff.
	for y := dirty.Min.Y; y < dirty.Max.Y; y++ {
		for x := dirty.Min.X; x < dirty.Max.X; x++ {
			off := y*dst.Stride + x*4
			wantR, wantG, wantB := byte(100+x+y), byte(50+y), byte(10+x)
			if dst.Pix[off] != wantR || dst.Pix[off+1] != wantG || dst.Pix[off+2] != wantB || dst.Pix[off+3] != 0xff {
				t.Fatalf("at (%d,%d) got %v want [%d %d %d 255]", x, y, dst.Pix[off:off+4], wantR, wantG, wantB)
			}
		}
	}
}
