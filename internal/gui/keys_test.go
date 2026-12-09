package gui

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// importKey reads Ed25519 (OpenSSH), RSA and ECDSA (PEM and OpenSSH) keys,
// asks for an encrypted key's passphrase, refuses a wrong one, and refuses
// keys Kyokai does not keep; the engine gets a seed or PKCS#8.
func TestKeyImport(t *testing.T) {
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	smallRSA, _ := rsa.GenerateKey(rand.Reader, 1024)
	p256, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p521, _ := ecdsa.GenerateKey(elliptic.P521(), rand.Reader)
	openssh := func(k any, passphrase string) []byte {
		var b *pem.Block
		var err error
		if passphrase == "" {
			b, err = ssh.MarshalPrivateKey(k, "test")
		} else {
			b, err = ssh.MarshalPrivateKeyWithPassphrase(k, "test", []byte(passphrase))
		}
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(b)
	}
	pkcs1 := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})
	for _, c := range []struct {
		name       string
		data       []byte
		passphrase string
		typ        string
		err        error
	}{
		{"ed25519", openssh(edKey, ""), "", "ed25519", nil},
		{"ed25519 encrypted, no passphrase", openssh(edKey, "secret"), "", "", errKeyLocked},
		{"ed25519 encrypted, wrong passphrase", openssh(edKey, "secret"), "nope", "", errKeyPassphrase},
		{"ed25519 encrypted", openssh(edKey, "secret"), "secret", "ed25519", nil},
		{"rsa pkcs1", pkcs1, "", "rsa", nil},
		{"rsa openssh", openssh(rsaKey, ""), "", "rsa", nil},
		{"rsa too small", openssh(smallRSA, ""), "", "", errKeyType},
		{"ecdsa p256", openssh(p256, ""), "", "ecdsa-p256", nil},
		{"ecdsa p521", openssh(p521, ""), "", "", errKeyType},
	} {
		k, err := importKey(c.data, c.passphrase)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if k.Type != c.typ {
			t.Errorf("%s: type %q, want %q", c.name, k.Type, c.typ)
		}
		if fp, _ := keyFingerprint(k.Public); !strings.HasPrefix(fp, "SHA256:") {
			t.Errorf("%s: public line %q has no fingerprint", c.name, k.Public)
		}
		switch c.typ {
		case "ed25519":
			if len(k.Private) != ed25519.SeedSize {
				t.Errorf("%s: private part is not a seed", c.name)
			}
		default:
			if _, err := x509.ParsePKCS8PrivateKey(k.Private); err != nil {
				t.Errorf("%s: private part is not PKCS#8: %v", c.name, err)
			}
		}
	}
	if _, err := importKey([]byte("not a key"), ""); err == nil || errors.Is(err, errKeyLocked) {
		t.Errorf("garbage: err = %v", err)
	}
}

// A generated pair's take-away copy opens with its passphrase, and its
// public key is the engine's.
func TestNewKeyPair(t *testing.T) {
	k, text, err := newKeyPair("laptop", "pass")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ssh.ParseRawPrivateKey([]byte(text)); err == nil {
		t.Fatal("an encrypted key opened without its passphrase")
	}
	back, err := importKey([]byte(text), "pass")
	if err != nil {
		t.Fatal(err)
	}
	if back.Public != k.Public || string(back.Private) != string(k.Private) {
		t.Fatal("the take-away copy is another key")
	}
}

// TestNewPQKeyPair verifies ML-DSA-65 key generation, optional passphrase
// protection, import, wrong-passphrase rejection, and fingerprint formatting.
func TestNewPQKeyPair(t *testing.T) {
	for _, pass := range []string{"", "post-quantum-pass"} {
		k, text, err := newPQKeyPair("pq-laptop", pass)
		if err != nil {
			t.Fatalf("pass=%q: %v", pass, err)
		}
		if k.Type != "ml-dsa-65" || !strings.HasPrefix(k.Public, pqKeyAlgoLine+" ") {
			t.Fatalf("unexpected PQ key: %+v", k)
		}
		fp, kind := keyFingerprint(k.Public)
		if !strings.HasPrefix(fp, "SHA256:") || kind != "ML-DSA-65" {
			t.Fatalf("fingerprint=%q kind=%q", fp, kind)
		}
		if pass == "" {
			if !strings.HasPrefix(text, "-----BEGIN PRIVATE KEY-----\n") {
				t.Fatalf("unencrypted ML-DSA-65 should use standard PKCS#8 PRIVATE KEY, got: %.60q", text)
			}
			if strings.Contains(text, "Comment:") {
				t.Fatalf("PKCS#8 PEM should not include legacy Comment header")
			}
		}
		if pass != "" {
			if _, err := importKey([]byte(text), ""); !errors.Is(err, errKeyLocked) {
				t.Fatalf("locked key err=%v, want errKeyLocked", err)
			}
			if _, err := importKey([]byte(text), "wrong"); !errors.Is(err, errKeyPassphrase) {
				t.Fatalf("wrong pass err=%v, want errKeyPassphrase", err)
			}
		}
		back, err := importKey([]byte(text), pass)
		if err != nil {
			t.Fatalf("re-import pass=%q: %v", pass, err)
		}
		if back.Type != k.Type || back.Public != k.Public || string(back.Private) != string(k.Private) {
			t.Fatalf("round-trip mismatch for pass=%q", pass)
		}
	}

	// RFC 9881 `seed [0]` PKCS#8 import, inconsistent `both` rejection, and
	// legacy KYOKAI ML-DSA-65 PRIVATE KEY backward compatibility.
	k, pkcs8PEM, err := newPQKeyPair("", "")
	if err != nil {
		t.Fatal(err)
	}
	seedRaw, err := asn1.Marshal(asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, Bytes: k.Private})
	if err != nil {
		t.Fatal(err)
	}
	seedDER, err := asn1.Marshal(pkcs8PrivateKeyInfo{
		Version:    0,
		Algorithm:  pkix.AlgorithmIdentifier{Algorithm: oidMLDSA65},
		PrivateKey: seedRaw,
	})
	if err != nil {
		t.Fatal(err)
	}
	seedPEM := pem.EncodeToMemory(&pem.Block{Type: pemPrivateKey, Bytes: seedDER})
	if got, err := importKey(seedPEM, ""); err != nil || got.Public != k.Public || string(got.Private) != string(k.Private) {
		t.Fatalf("RFC 9881 seed [0] import failed: %+v, %v", got, err)
	}

	// Legacy KYOKAI ML-DSA-65 PRIVATE KEY (32-byte raw seed) still imports.
	legacyPEM := pem.EncodeToMemory(&pem.Block{Type: pemMLDSA65, Headers: map[string]string{"Comment": "legacy"}, Bytes: k.Private})
	if got, err := importKey(legacyPEM, ""); err != nil || got.Public != k.Public || string(got.Private) != string(k.Private) {
		t.Fatalf("legacy ML-DSA-65 import failed: %+v, %v", got, err)
	}

	// Corrupted expandedKey in RFC 9881 `both` must be rejected.
	block, _ := pem.Decode([]byte(pkcs8PEM))
	if block == nil {
		t.Fatal("failed to decode generated PKCS#8 PEM")
	}
	block.Bytes[len(block.Bytes)-1] ^= 0xff
	corruptPEM := pem.EncodeToMemory(block)
	if _, err := importKey(corruptPEM, ""); err == nil {
		t.Fatal("inconsistent RFC 9881 both key was accepted")
	}
}
