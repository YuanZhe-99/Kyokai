// Command sign generates Kyokai release keys and signs Windows and Linux helper bundles.
package main

import (
	"fmt"
	"os"

	"github.com/YuanZhe-99/Kyokai/internal/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/signcli"
)

// run keeps the original command syntax and Kyokai-specific signing variables.
func run(args []string) error {
	v, err := bundlesig.Verifier()
	if err != nil && len(args) > 0 && args[0] != "keygen" {
		return err
	}
	cfg := signcli.Config{KeyEnv: "KYOKAI_SIGNING_KEY", PQEnv: "KYOKAI_SIGNING_PQ_KEY", Files: bundlesig.Files, RequirePQ: v.PQ != nil}
	return cfg.Run(args)
}

// main reports a signing failure without printing key material.
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sign:", err)
		os.Exit(1)
	}
}
