package bundlesig

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	shared "github.com/YuanZhe-99/MyGo-Helper/bundlesig"
	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

// testVerifier changes only the trust anchors for temporary test bundles.
func testVerifier(pub ed25519.PublicKey, pq *mldsa65.PublicKey) shared.Verifier {
	return shared.Verifier{AllowedFiles: Files, MaxFile: MaxFile, Key: pub, PQ: pq}
}

// TestSignedManifestAllowlist uses a valid signature over a historically formatted manifest.
func TestSignedManifestAllowlist(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	dir := t.TempDir()
	for _, name := range []string{"kyokai-svc.exe", "unexpected.exe", ""} {
		files := `{}`
		if name != "" {
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
				t.Fatal(err)
			}
			files = `{"` + name + `":"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}`
		}
		manifest := []byte(`{"version":"0.8.4","files":` + files + `}`)
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, manifest)) + "\n"
		for file, data := range map[string][]byte{"bundle.json": manifest, "bundle.sig": []byte(sig)} {
			if err := os.WriteFile(filepath.Join(dir, file), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := testVerifier(pub, nil).Read(dir); (err == nil) != (name == "kyokai-svc.exe") {
			t.Errorf("manifest entry %q, err=%v", name, err)
		}
	}
}

// TestBundles: a signed bundle reads back as the exact bytes that were
// signed; a changed file, a foreign key, a bad name or a missing signature
// is refused.
func TestBundles(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(nil)
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := testVerifier(pub, nil).Read(dir); err == nil {
		t.Fatal("an unsigned folder was accepted")
	}
	write("kyokai-svc.exe", "engine")
	write("kyokai_core.dll", "core")
	if err := shared.Sign(dir, "0.2.0", Files, priv, nil); err != nil {
		t.Fatal(err)
	}
	b, err := testVerifier(pub, nil).Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b.Version != "0.2.0" || string(b.Data["kyokai_core.dll"]) != "core" || len(b.Names()) != 2 {
		t.Fatalf("bundle %+v", b.Manifest)
	}
	other, _, _ := ed25519.GenerateKey(nil)
	if _, err := testVerifier(other, nil).Read(dir); err == nil {
		t.Error("a foreign key verified the bundle")
	}
	write("kyokai_core.dll", "swapped")
	if _, err := testVerifier(pub, nil).Read(dir); err == nil {
		t.Error("a changed file was accepted")
	}
}

// TestReleaseKey: the embedded release key parses (and optional PQ release key
// parses when embedded).
func TestReleaseKey(t *testing.T) {
	if _, err := Verifier(); err != nil {
		t.Fatal(err)
	}
}

// TestHybridBundles: when an ML-DSA-65 release key is required, both Ed25519
// and ML-DSA-65 signatures must verify; dropping or tampering with either is
// refused.
func TestHybridBundles(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	pqPub, pqPriv, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"kyokai-svc.exe": "engine", "kyokai_core.dll": "core"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := shared.Sign(dir, "0.8.4", Files, priv, pqPriv); err != nil {
		t.Fatal(err)
	}
	b, err := testVerifier(pub, pqPub).Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b.Version != "0.8.4" || string(b.Data["kyokai_core.dll"]) != "core" {
		t.Fatalf("unexpected bundle %+v", b.Manifest)
	}
	otherPQ, _, err := mldsa65.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := testVerifier(pub, otherPQ).Read(dir); err == nil {
		t.Error("a foreign ML-DSA-65 key verified the bundle")
	}
	otherEd, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := testVerifier(otherEd, pqPub).Read(dir); err == nil {
		t.Error("a foreign Ed25519 key verified the hybrid bundle")
	}
	if err := os.Remove(filepath.Join(dir, "bundle.pqsig")); err != nil {
		t.Fatal(err)
	}
	if _, err := testVerifier(pub, pqPub).Read(dir); err == nil {
		t.Error("missing bundle.pqsig was accepted when PQ key was required")
	}
	// Classical-only verifier still reads the Ed25519 signature.
	if _, err := testVerifier(pub, nil).Read(dir); err != nil {
		t.Fatalf("classical Read failed: %v", err)
	}
}

// TestReadRegular: only regular files within the limit are read
// (regression: a manifest linked to /dev/zero exhausted the helper's
// memory).
func TestReadRegular(t *testing.T) {
	readRegular := fsutil.ReadRegularFileLimited
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("12345"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := readRegular(p, 5); err != nil || string(b) != "12345" {
		t.Fatalf("a regular file: %q, %v", b, err)
	}
	if _, err := readRegular(p, 4); err == nil {
		t.Error("a file over the limit was read")
	}
	if _, err := readRegular(dir, 1<<20); err == nil {
		t.Error("a folder was read")
	}
	link := filepath.Join(dir, "l")
	if err := os.Symlink(p, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if _, err := readRegular(link, 1<<20); err == nil {
		t.Error("a symbolic link was followed")
	}
}
