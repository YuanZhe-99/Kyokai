//go:build windows && arm64

// Package winpartial defaults MyGo's D3D11 partial-redraw mode off on Windows
// ARM64 before github.com/egoist/mygo/internal/gpu/d3d11 reads MYGO_PARTIAL
// during package initialization.
//
// Notes: github.com/YuanZhe-99/Kyokai/internal/gui/winpartial has no dependency
// on github.com/egoist/mygo and sorts lexicographically before it, so the Go
// package initialization order runs this init strictly before d3d11.noPartial.
// On Windows ARM64 (Qualcomm Adreno) DirectComposition swap chains, MyGo's
// ClearView + Present1(0, 0, DirtyRects) partial-redraw path can leave elements
// unrendered until hover or window resize. Callers can still force partial
// redraws for diagnostics by setting MYGO_PARTIAL=1 in the environment.
package winpartial

import "os"

func init() {
	applyDefault(os.LookupEnv, os.Setenv)
}

// applyDefault sets MYGO_PARTIAL=0 unless MYGO_PARTIAL is already set in the
// process environment.
func applyDefault(lookup func(string) (string, bool), set func(string, string) error) {
	if _, ok := lookup("MYGO_PARTIAL"); !ok {
		_ = set("MYGO_PARTIAL", "0")
	}
}
