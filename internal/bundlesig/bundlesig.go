// Package bundlesig signs and verifies the app's engine and core library,
// so the privileged helper can update itself from the user-writable app
// folder without an administrator prompt: it trusts only files listed in a
// manifest signed with the release key whose public half is embedded here
// (release.pub; doc/en-us/run-modes.md, "Updates").
//
//	bundle.json   {"version": "0.1.0", "files": {"kyokai-svc.exe": "<sha256>", …}}
//	bundle.sig    base64 Ed25519 signature of bundle.json
//	bundle.pqsig  base64 ML-DSA-65 (FIPS 204) signature of bundle.json (when PQ release key is embedded)
//
// Adapted from EasyTier MyGo's internal/bundlesig (same author, GPL-3.0,
// relicensed under AGPL-3.0 here).
package bundlesig

import (
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"
)

//go:embed release.pub
var releasePub string

//go:embed release.pqpub
var releasePQPub string

// Files a bundle manifest covers (those present in the folder: Windows'
// and Linux's): the engine, the core and the agent sidecar.
var Files = []string{"kyokai-svc.exe", "kyokai_core.dll", "kyokai-agent.exe", "kyokai-svc", "libkyokai_core.so", "kyokai-agent"}

// ErrNoKey reports a build without a release public key (development).
var ErrNoKey = errors.New("this build has no release key; bundles cannot be verified")

// Manifest lists the bundle's files and their SHA-256.
type Manifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// PublicKey returns the embedded release key.
func PublicKey() (ed25519.PublicKey, error) {
	s := strings.TrimSpace(releasePub)
	if s == "" {
		return nil, ErrNoKey
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("release.pub is malformed")
	}
	return ed25519.PublicKey(b), nil
}

// PublicKeyPQ returns the embedded ML-DSA-65 release public key, or (nil, nil)
// when this build embeds only the Ed25519 key (development or pre-migration
// builds).
func PublicKeyPQ() (*mldsa65.PublicKey, error) {
	s := strings.TrimSpace(releasePQPub)
	if s == "" {
		return nil, nil
	}
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(b) != mldsa65.PublicKeySize {
		return nil, errors.New("release.pqpub is malformed")
	}
	var pk mldsa65.PublicKey
	if err := pk.UnmarshalBinary(b); err != nil {
		return nil, errors.New("release.pqpub is malformed")
	}
	return &pk, nil
}

// Sign writes bundle.json and bundle.sig for the files in dir.
// Side effects: writes both files into dir.
func Sign(dir, version string, key ed25519.PrivateKey) error {
	return SignHybrid(dir, version, key, nil)
}

// SignHybrid writes bundle.json, bundle.sig (Ed25519), and when pqKey is
// non-nil also bundle.pqsig (deterministic ML-DSA-65, FIPS 204).
// Side effects: writes the manifest and signature files into dir.
func SignHybrid(dir, version string, key ed25519.PrivateKey, pqKey *mldsa65.PrivateKey) error {
	m := Manifest{Version: version, Files: map[string]string{}}
	for _, f := range Files {
		data, err := os.ReadFile(filepath.Join(dir, f))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		m.Files[f] = hex.EncodeToString(sum[:])
	}
	if len(m.Files) == 0 {
		return fmt.Errorf("nothing to sign in %s", dir)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "bundle.json"), data, 0o644); err != nil {
		return err
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, data))
	if err := os.WriteFile(filepath.Join(dir, "bundle.sig"), []byte(sig+"\n"), 0o644); err != nil {
		return err
	}
	if pqKey != nil {
		var pqSig [mldsa65.SignatureSize]byte
		if err := mldsa65.SignTo(pqKey, data, nil, false, pqSig[:]); err != nil {
			return err
		}
		enc := base64.StdEncoding.EncodeToString(pqSig[:])
		if err := os.WriteFile(filepath.Join(dir, "bundle.pqsig"), []byte(enc+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Bundle is a verified bundle: its manifest and the contents of every file
// it lists, exactly the bytes that were hashed during verification.
type Bundle struct {
	Manifest
	// Data maps each manifest file name to its verified contents.
	Data map[string][]byte
}

// Names returns the bundle's file names, sorted.
func (b Bundle) Names() []string {
	names := make([]string, 0, len(b.Data))
	for n := range b.Data {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Read loads dir's bundle, checks the manifest's signature with key and
// every listed file's hash, and returns the verified contents.
// Inputs: dir, a possibly user-writable app folder; key, the release key.
// Returns: the bundle when everything matches.
// Notes: reads only regular files (never a link, a device or a pipe), each
// at most MaxFile (the manifest and signature maxManifest). Each file is
// read once and hashed in memory. Callers install
// Bundle.Data and never read the files from dir again: whoever can write
// dir could swap a file between the check and a second read.
func Read(dir string, key ed25519.PublicKey) (Bundle, error) {
	return ReadHybrid(dir, key, nil)
}

// ReadHybrid loads dir's bundle, checks the manifest's Ed25519 signature with
// key and (when pqKey is non-nil) its ML-DSA-65 signature in bundle.pqsig with
// pqKey, checks every listed file's hash, and returns the verified contents.
func ReadHybrid(dir string, key ed25519.PublicKey, pqKey *mldsa65.PublicKey) (Bundle, error) {
	var b Bundle
	data, err := readRegular(filepath.Join(dir, "bundle.json"), maxManifest)
	if err != nil {
		return b, fmt.Errorf("unsigned bundle: %w", err)
	}
	sigText, err := readRegular(filepath.Join(dir, "bundle.sig"), maxManifest)
	if err != nil {
		return b, fmt.Errorf("unsigned bundle: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigText)))
	if err != nil || !ed25519.Verify(key, data, sig) {
		return b, errors.New("bundle signature does not verify")
	}
	if pqKey != nil {
		pqSigText, err := readRegular(filepath.Join(dir, "bundle.pqsig"), maxManifest)
		if err != nil {
			return b, fmt.Errorf("missing post-quantum bundle signature: %w", err)
		}
		pqSig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(pqSigText)))
		if err != nil || len(pqSig) != mldsa65.SignatureSize || !mldsa65.Verify(pqKey, data, nil, pqSig) {
			return b, errors.New("post-quantum bundle signature does not verify")
		}
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return b, err
	}
	b.Manifest = m
	files := make(map[string][]byte, len(m.Files))
	for n, want := range m.Files {
		if n == "" || n == "." || n == ".." || strings.ContainsAny(n, `/\:`) {
			return b, fmt.Errorf("bad file name %q in manifest", n)
		}
		content, err := readRegular(filepath.Join(dir, n), MaxFile)
		if err != nil {
			return b, err
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != want {
			return b, fmt.Errorf("%s does not match the signed manifest", n)
		}
		files[n] = content
	}
	b.Data = files
	return b, nil
}

// Size limits of what Read reads: a bundle's file, and its manifest or
// signature.
const (
	MaxFile     = 512 << 20
	maxManifest = 1 << 20
)

// readRegular reads the regular file at p, refusing anything else (a
// symbolic link, a junction, a device such as /dev/zero, a pipe) and
// anything longer than limit.
// Notes: the file opened is checked to be the one inspected, so a link
// swapped in between is refused too.
func readRegular(p string, limit int64) ([]byte, error) {
	before, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(p))
	}
	if before.Size() > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", filepath.Base(p), limit)
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(before, opened) {
		return nil, fmt.Errorf("%s changed while it was read", filepath.Base(p))
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", filepath.Base(p), limit)
	}
	return data, nil
}
