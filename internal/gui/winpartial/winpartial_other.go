//go:build !(windows && arm64)

// Package winpartial is a no-op outside Windows ARM64.
package winpartial

// applyDefault sets MYGO_PARTIAL=0 unless MYGO_PARTIAL is already set in the
// process environment.
func applyDefault(lookup func(string) (string, bool), set func(string, string) error) {
	if _, ok := lookup("MYGO_PARTIAL"); !ok {
		_ = set("MYGO_PARTIAL", "0")
	}
}
