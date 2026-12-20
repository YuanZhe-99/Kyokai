// Package bundlesig owns Kyokai's release trust anchors and signed file list.
package bundlesig

import (
	_ "embed"

	"github.com/YuanZhe-99/MyGo-Helper/bundlesig"
)

//go:embed release.pub
var releasePub string

//go:embed release.pqpub
var releasePQPub string

// RequireSigned is set by scripts/build.sh for signed Windows and Linux builds.
var RequireSigned string

// Files lists the filenames covered by the historical Kyokai bundle format.
var Files = []string{"kyokai-svc.exe", "kyokai_core.dll", "kyokai-svc", "libkyokai_core.so"}

// MaxFile preserves the per-file limit for already signed releases.
const MaxFile = 512 << 20

// Verifier binds the Kyokai keys to the requested platform's subset of Files.
func Verifier() (bundlesig.Verifier, error) {
	v := bundlesig.Verifier{AllowedFiles: Files, MaxFile: MaxFile}
	pq, err := bundlesig.ParsePQ(releasePQPub)
	if err != nil {
		return v, err
	}
	v.PQ = pq
	v.Key, err = bundlesig.ParsePublicKey(releasePub)
	return v, err
}
