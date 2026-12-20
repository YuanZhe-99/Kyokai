package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestBuildKey checks content, platform and profile changes while allowing a Go-only edit.
func TestBuildKey(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("CARGO_HOME", "cargo-home")
	t.Setenv("PROTOC_INCLUDE", "headers")
	t.Setenv("CARGO_PROFILE_RELEASE_OPT_LEVEL", "3")
	write := func(name, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	inputs := []string{
		"core/kyokai-core/src/lib.rs", "core/Cargo.lock", "core/third_party/smoltcp/src/lib.rs", "core/vcpkg.json",
		".cargo/config.toml", "cargo-home/config.toml", "rust-toolchain.toml", "third_party/upstream.json", "scripts/codecs.sh", "scripts/protoc.sh",
		"scripts/core-cargo.sh", "scripts/core-library.sh", "tools/corecache/main.go", "protoc", "headers/google/protobuf/descriptor.proto",
		"static/lib/libvpx.a", "static/lib/libaom.a", "static/lib/libopus.a",
	}
	for _, name := range inputs {
		write(name, "one")
	}
	target, compiler := "aarch64-apple-darwin", "rustc 1"
	key := func() string {
		t.Helper()
		s, err := buildKey(target, "static", "protoc", []string{compiler})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	initial := key()
	for _, name := range []string{"internal/engine/engine.go", "core/target/debug/lib.rs", "core/vcpkg_installed/log"} {
		write(name, "new")
	}
	if key() != initial {
		t.Fatal("unrelated build or Go output changed key")
	}
	for _, name := range append(inputs, "core/kyokai-core/src/untracked.rs") {
		write(name, "two")
		if key() == initial {
			t.Errorf("missed edit in %s", name)
		}
		if name == "core/kyokai-core/src/untracked.rs" {
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
		} else {
			write(name, "one")
		}
	}
	if key() != initial {
		t.Fatal("restored inputs should match")
	}
	target = "x86_64-apple-darwin"
	if key() == initial {
		t.Fatal("wrong architecture reused")
	}
	target = "aarch64-apple-darwin"
	compiler = "rustc 2"
	if key() == initial {
		t.Fatal("compiler change missed")
	}
	compiler = "rustc 1"
	t.Run("smoltcp", func(t *testing.T) {
		t.Setenv("SMOLTCP_IFACE_MAX_ADDR_COUNT", "11")
		if key() == initial {
			t.Fatal("smoltcp build override missed")
		}
	})
	t.Setenv("CARGO_PROFILE_RELEASE_OPT_LEVEL", "1")
	if key() == initial {
		t.Fatal("optimization change missed")
	}
}

// TestCoreCache verifies a corrupt or incomplete entry cannot replace a staged library.
func TestCoreCache(t *testing.T) {
	t.Chdir(t.TempDir())
	const entry = "cached/core.dll"
	const dest = "staged.dll"
	if restore(entry, "a", dest) {
		t.Fatal("hit on empty cache")
	}
	if err := os.WriteFile("fresh", []byte("native library"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{entry, entry + ".sha256"} {
		if err := store(entry, "a", "fresh"); err != nil {
			t.Fatal(err)
		}
		if !restore(entry, "a", dest) {
			t.Fatal("expected cache hit")
		}
		if restore(entry, "b", dest) {
			t.Fatal("wrong key accepted")
		}
		if err := os.WriteFile(bad, []byte("corrupt"), 0600); err != nil {
			t.Fatal(err)
		}
		if restore(entry, "a", dest) {
			t.Fatal("damaged cache accepted")
		}
		if b, err := os.ReadFile(dest); err != nil || string(b) != "native library" {
			t.Fatal("staged bytes changed")
		}
		if err := os.Remove(bad); err != nil {
			t.Fatal(err)
		}
		if restore(entry, "a", dest) {
			t.Fatal("partial cache accepted")
		}
	}
	if err := store(entry, "a", "fresh"); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(entry, maxLibrary+1); err != nil {
		t.Fatal(err)
	}
	if restore(entry, "a", dest) || store(entry, "a", entry) == nil {
		t.Fatal("oversize library accepted")
	}
}
