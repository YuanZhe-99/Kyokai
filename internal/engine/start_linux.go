//go:build linux && !android

package engine

import (
	"context"
	"crypto/rand"
	"errors"
	"os"

	"github.com/YuanZhe-99/Kyokai/internal/core"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/sealedkey"
)

// startCore passes a root engine's systemd credential through the in-process binding.
// Notes: without a key the core distinguishes an empty store from an unreadable existing one.
func startCore(ctx context.Context, lib *core.Lib, cfg core.Config) (core.Status, error) {
	if os.Geteuid() == 0 {
		if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
			return core.Status{}, err
		}
		cfg.HelperKey, _ = helperKey(ctx, cfg.StateDir, sealedkey.Open, sealedkey.Seal)
		defer clear(cfg.HelperKey)
	}
	return lib.Start(cfg)
}

// helperKey reads the historical root credential or publishes the first sealed key without replacement.
// Inputs: open and seal use systemd-creds in production and isolated in-memory transforms in tests.
func helperKey(ctx context.Context, dir string, open, seal func(context.Context, string, []byte) ([]byte, error)) ([]byte, error) {
	const file, name = "master.cred", "kyokai-master"
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := fsutil.ReadRegularFileInRoot(root, file, 1<<20)
	if err == nil {
		return open(ctx, name, data)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, err := root.Lstat("secrets.bin"); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("cannot replace a missing store key")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	sealed, err := seal(ctx, name, key)
	if err == nil {
		tmp := "master-" + rand.Text() + ".tmp"
		err = fsutil.WriteFileAtomicInRoot(root, tmp, sealed, 0600)
		if err == nil {
			defer root.Remove(tmp)
			err = root.Link(tmp, file)
		}
	}
	if err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}
