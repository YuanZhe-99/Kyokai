package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/bundlesig"
)

// TestBundleCommand signs only Kyokai files and never accepts another product's key variable.
func TestBundleCommand(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"kyokai-svc", "libkyokai_core.so", "other"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(priv)
	encoded := base64.StdEncoding.EncodeToString(priv)
	t.Setenv("KYOKAI_SIGNING_KEY", "")
	t.Setenv("KYOKAI_SIGNING_PQ_KEY", "")
	t.Setenv("MYGO_UPDATER_PRIVATE_KEY", encoded)
	args := []string{"bundle", "-dir", dir, "-version", "1.2.3"}
	if err := run(args); err == nil {
		t.Fatal("used a foreign key variable")
	}
	t.Setenv("KYOKAI_SIGNING_KEY", encoded)
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	v, err := bundlesig.Verifier()
	if err != nil {
		t.Fatal(err)
	}
	v.Key = pub
	b, err := v.Read(dir)
	if err != nil || b.Version != "1.2.3" || len(b.Data) != 2 {
		t.Fatalf("read signed bundle: %v", err)
	}
}
