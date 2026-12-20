//go:build !linux || android

package engine

import (
	"context"
	"github.com/YuanZhe-99/Kyokai/internal/core"
)

// startCore leaves platform credential handling to the native core.
func startCore(_ context.Context, lib *core.Lib, cfg core.Config) (core.Status, error) {
	return lib.Start(cfg)
}
