// Package version holds the single product version shared by every binary.
package version

import (
	"runtime/debug"
	"strings"
	"sync"
)

// Version is the product version. mygo.json must carry the same value
// (checked by TestManifestMatches); release tags are "v" + Version. The Rust
// core has no version of its own: its hosts pass this one when they start it.
const Version = "1.1.3"

// Build identifies this build within its version: the commit it was built
// from ("" without that record, a build outside the repository). Two builds
// of one version differ by it, as the test builds of a release do.
var Build = sync.OnceValue(func() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
})

// Older reports whether version a ("0.1.0", "v0.1.2", "v1.0.0-beta.10") is
// older than b, with semantic versioning's precedence: a prerelease comes
// before its release, and prereleases compare field by field.
func Older(a, b string) bool {
	pa, ra := parts(a)
	pb, rb := parts(b)
	for i := range pa {
		if pa[i] != pb[i] {
			return pa[i] < pb[i]
		}
	}
	return prereleaseOlder(ra, rb)
}

// parts splits a version into its three numbers and its prerelease ("" for
// a release); build metadata after "+" is dropped.
func parts(v string) ([3]int, string) {
	v = strings.TrimPrefix(v, "v")
	v, _, _ = strings.Cut(v, "+")
	core, pre, _ := strings.Cut(v, "-")
	var out [3]int
	i := 0
	for _, r := range core {
		switch {
		case r == '.':
			i++
			if i > 2 {
				return out, pre
			}
		case r >= '0' && r <= '9':
			out[i] = out[i]*10 + int(r-'0')
		default:
			return out, pre
		}
	}
	return out, pre
}

// prereleaseOlder reports whether prerelease a precedes b: a release ("")
// follows every prerelease; numeric fields compare as numbers and before
// any other field; a shorter list that matches so far comes first.
func prereleaseOlder(a, b string) bool {
	switch {
	case a == b:
		return false
	case a == "":
		return false
	case b == "":
		return true
	}
	fa, fb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(fa), len(fb)) {
		x, y := fa[i], fb[i]
		if x == y {
			continue
		}
		nx, xNum := number(x)
		ny, yNum := number(y)
		switch {
		case xNum && yNum:
			return nx < ny
		case xNum != yNum:
			return xNum
		default:
			return x < y
		}
	}
	return len(fa) < len(fb)
}

// number parses a prerelease field made only of digits.
func number(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}
