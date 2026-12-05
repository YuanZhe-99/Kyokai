// Command sign manages the release key with which an installed privileged
// helper accepts its own updates on Windows (doc/en-us/packaging.md).
//
//	go run ./tools/sign keygen -out FILE [-pq-out PQFILE]
//	    writes the Ed25519 private key (and optionally an ML-DSA-65 seed) and
//	    prints the base64 public key(s)
//	go run ./tools/sign bundle -dir DIR -version V
//	    signs DIR's kyokai-svc.exe and core library (bundle.json, bundle.sig,
//	    and bundle.pqsig when KYOKAI_SIGNING_PQ_KEY is set) with the private
//	    keys in KYOKAI_SIGNING_KEY / KYOKAI_SIGNING_PQ_KEY
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/cloudflare/circl/sign/mldsa/mldsa65"

	"github.com/YuanZhe-99/Kyokai/internal/bundlesig"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ExitOnError)
		out := fs.String("out", "", "where to write the Ed25519 private key")
		pqOut := fs.String("pq-out", "", "optional path to write an ML-DSA-65 seed")
		fs.Parse(os.Args[2:])
		err = keygen(*out, *pqOut)
	case "bundle":
		fs := flag.NewFlagSet("bundle", flag.ExitOnError)
		dir := fs.String("dir", "", "the folder holding kyokai-svc.exe and the core library")
		ver := fs.String("version", "", "the release version")
		fs.Parse(os.Args[2:])
		err = bundle(*dir, *ver)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sign:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: go run ./tools/sign keygen -out FILE [-pq-out PQFILE] | bundle -dir DIR -version V")
	os.Exit(2)
}

// bundle signs dir's executables with KYOKAI_SIGNING_KEY and optionally
// KYOKAI_SIGNING_PQ_KEY (base64 32-byte ML-DSA-65 seed or packed private key).
// Side effects: writes bundle.json, bundle.sig and (when PQ key is set)
// bundle.pqsig into dir.
func bundle(dir, version string) error {
	if dir == "" || version == "" {
		return errors.New("-dir and -version are required")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("KYOKAI_SIGNING_KEY")))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return errors.New("KYOKAI_SIGNING_KEY does not hold a signing key")
	}
	var pqKey *mldsa65.PrivateKey
	if env := strings.TrimSpace(os.Getenv("KYOKAI_SIGNING_PQ_KEY")); env != "" {
		pqRaw, err := base64.StdEncoding.DecodeString(env)
		if err != nil {
			return errors.New("KYOKAI_SIGNING_PQ_KEY is not base64")
		}
		switch len(pqRaw) {
		case mldsa65.SeedSize:
			var seed [mldsa65.SeedSize]byte
			copy(seed[:], pqRaw)
			_, pqKey = mldsa65.NewKeyFromSeed(&seed)
		case mldsa65.PrivateKeySize:
			var sk mldsa65.PrivateKey
			if err := sk.UnmarshalBinary(pqRaw); err != nil {
				return errors.New("KYOKAI_SIGNING_PQ_KEY is malformed")
			}
			pqKey = &sk
		default:
			return errors.New("KYOKAI_SIGNING_PQ_KEY has the wrong length")
		}
	}
	return bundlesig.SignHybrid(dir, version, ed25519.PrivateKey(raw), pqKey)
}

// keygen writes a new Ed25519 private key to out (and optionally an ML-DSA-65
// seed to pqOut) and prints the public key(s).
// Side effects: creates out/pqOut with mode 0600; refuses to replace files.
func keygen(out, pqOut string) error {
	if out == "" {
		return fmt.Errorf("-out is required")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := writeExclusive(out, base64.StdEncoding.EncodeToString(priv)+"\n"); err != nil {
		return err
	}
	fmt.Println(base64.StdEncoding.EncodeToString(pub))
	if pqOut != "" {
		var seed [mldsa65.SeedSize]byte
		if _, err := rand.Read(seed[:]); err != nil {
			return err
		}
		pqPub, _ := mldsa65.NewKeyFromSeed(&seed)
		pqBytes, err := pqPub.MarshalBinary()
		if err != nil {
			return err
		}
		if err := writeExclusive(pqOut, base64.StdEncoding.EncodeToString(seed[:])+"\n"); err != nil {
			return err
		}
		fmt.Println("pq:", base64.StdEncoding.EncodeToString(pqBytes))
	}
	return nil
}

// writeExclusive creates path with mode 0600 and writes text, refusing to
// overwrite an existing file.
func writeExclusive(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(text); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
