//go:build linux && !android

package engine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestHelperCredentialContinuity simulates the system tool without reading or changing host keys.
func TestHelperCredentialContinuity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "master.cred")
	var remembered []byte
	seal := func(_ context.Context, name string, key []byte) ([]byte, error) {
		if name != "kyokai-master" || len(key) != 32 || remembered != nil {
			t.Fatal("unexpected credential generation")
		}
		remembered = bytes.Clone(key)
		return []byte("opaque credential"), nil
	}
	open := func(_ context.Context, name string, sealed []byte) ([]byte, error) {
		if name != "kyokai-master" || string(sealed) != "opaque credential" {
			return nil, errors.New("can't open")
		}
		return bytes.Clone(remembered), nil
	}
	for range 2 {
		got, err := helperKey(t.Context(), dir, open, seal)
		if err != nil || !bytes.Equal(got, remembered) {
			t.Fatal("credential not reopened")
		}
		clear(got)
	}
	defer clear(remembered)
	if data, err := os.ReadFile(path); err != nil || string(data) != "opaque credential" {
		t.Fatal("unexpected credential contents")
	}
	if err := os.WriteFile(path, []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := helperKey(t.Context(), dir, open, seal); err == nil {
		t.Fatal("accepted damaged credential")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "damaged" {
		t.Fatal("overwrote credential")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.bin"), []byte("encrypted"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := helperKey(t.Context(), dir, open, seal); err == nil {
		t.Fatal("replaced missing key for existing store")
	}
}

// TestCredentialConcurrentCreation exercises the no-replace publication step.
func TestCredentialConcurrentCreation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "master.cred")
	seal := func(_ context.Context, _ string, _ []byte) ([]byte, error) {
		if err := os.WriteFile(path, []byte("winner"), 0600); err != nil {
			t.Fatal(err)
		}
		return []byte("late"), nil
	}
	if key, err := helperKey(t.Context(), dir, nil, seal); err == nil || key != nil {
		t.Fatal("returned an unpublished key")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "winner" {
		t.Fatal("existing key overwritten")
	}
}

// TestCredentialLinks rejects links and retains no raw key on failure.
func TestCredentialLinks(t *testing.T) {
	for _, name := range []string{"master.cred", "secrets.bin"} {
		dir := t.TempDir()
		if err := os.Symlink("missing", filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if key, err := helperKey(t.Context(), dir, nil, nil); err == nil || key != nil {
			t.Fatalf("followed %s", name)
		}
	}
	dir := t.TempDir()
	seal := func(context.Context, string, []byte) ([]byte, error) { return nil, errors.New("sealing failed") }
	if key, err := helperKey(t.Context(), dir, nil, seal); err == nil || key != nil {
		t.Fatal("returned an unsealed key")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("failed sealing left files")
	}
}
