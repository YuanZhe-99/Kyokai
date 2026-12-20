// Command corecache verifies one unsigned desktop core per target. A hit copies
// the checked bytes to staging, never into Cargo's own output directory.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
)

// maxLibrary bounds cache reads at the same size as an installed helper file.
const maxLibrary = 512 << 20

// targets pairs each desktop Rust target with its vcpkg directory and shipped filename.
var targets = map[string]struct{ triplet, library string }{
	"aarch64-pc-windows-msvc":   {"arm64-windows-static", "kyokai_core.dll"},
	"x86_64-pc-windows-msvc":    {"x64-windows-static", "kyokai_core.dll"},
	"aarch64-apple-darwin":      {"arm64-osx", "libkyokai_core.dylib"},
	"x86_64-apple-darwin":       {"x64-osx", "libkyokai_core.dylib"},
	"aarch64-unknown-linux-gnu": {"arm64-linux", "libkyokai_core.so"},
	"x86_64-unknown-linux-gnu":  {"x64-linux", "libkyokai_core.so"},
}

// main prints the key for CI, or the hit/miss result for scripts/core-library.sh.
func main() {
	log.SetFlags(0)
	if err := run(os.Args[1:]); err != nil {
		log.Fatal("corecache: ", err)
	}
}

// run checks inputs again before publication so a concurrent edit cannot bless stale output.
func run(args []string) error {
	if len(args) < 2 || targets[args[1]].library == "" {
		return fmt.Errorf("expected key, restore or store and a desktop Rust target")
	}
	target := args[1]
	t := targets[target]
	codecs := os.Getenv("KYOKAI_CODECS_DIR")
	if codecs == "" {
		codecs = filepath.Join("core/vcpkg_installed", t.triplet, t.triplet)
	}
	tools := [][]string{{"rustc", "-vV"}, {"cargo", "-V"}}
	switch runtime.GOOS {
	case "darwin":
		tools = append(tools, []string{"xcrun", "--show-sdk-version"}, []string{"clang", "--version"})
	case "linux":
		tools = append(tools, []string{"cc", "--version"}, []string{"pkg-config", "--modversion", "libpipewire-0.3", "libva", "gbm"})
	case "windows":
		vswhere := filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft Visual Studio", "Installer", "vswhere.exe")
		tools = append(tools, []string{vswhere, "-latest", "-products", "*", "-property", "installationVersion"})
		if strings.HasPrefix(target, "aarch64-") {
			tools = append(tools, []string{"clang", "--version"})
		}
	}
	var versions []string
	for _, cmd := range tools {
		out, err := exec.Command(cmd[0], cmd[1:]...).Output()
		if err != nil || len(out) == 0 {
			return fmt.Errorf("cannot identify %s", filepath.Base(cmd[0]))
		}
		versions = append(versions, string(out))
	}
	key, err := buildKey(target, codecs, os.Getenv("PROTOC"), versions)
	if err != nil {
		return err
	}
	entry := filepath.Join("build/core-cache", target, t.library)
	switch {
	case args[0] == "key" && len(args) == 2:
		fmt.Println(key)
	case args[0] == "restore" && len(args) == 3:
		if restore(entry, key, args[2]) {
			fmt.Println("hit")
		} else {
			fmt.Println(key)
		}
	case args[0] == "store" && len(args) == 4:
		if key != args[3] {
			return fmt.Errorf("build inputs changed")
		}
		return store(entry, key, args[2])
	default:
		return fmt.Errorf("unexpected arguments")
	}
	return nil
}

// buildKey hashes working files (including new or dirty sources), tool versions,
// release options, actual static archives and the protocol compiler and imports.
func buildKey(target, codecs, protoc string, versions []string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "release %s %q\n", target, versions)
	env := os.Environ()
	sort.Strings(env)
	for _, pair := range env {
		name, _, _ := strings.Cut(pair, "=")
		for _, prefix := range []string{
			"CARGO_PROFILE_", "CARGO_TARGET_", "CARGO_BUILD_", "CARGO_ENCODED_RUSTFLAGS", "RUSTFLAGS", "RUSTC",
			"MACOSX_DEPLOYMENT_TARGET", "SDKROOT", "CC", "CXX", "CFLAGS", "CXXFLAGS", "LDFLAGS", "LIBCLANG_PATH",
			"SMOLTCP_", "TARGET_CC", "TARGET_CXX", "TARGET_CFLAGS", "TARGET_CXXFLAGS", "AR_", "ARFLAGS",
			"BINDGEN_EXTRA_CLANG_ARGS", "WindowsSDKVersion", "VCToolsVersion", "ImageOS", "ImageVersion",
		} {
			if strings.HasPrefix(name, prefix) {
				fmt.Fprintf(h, "%q\n", pair)
				break
			}
		}
	}
	include := os.Getenv("PROTOC_INCLUDE")
	if include == "" {
		include = filepath.Join(filepath.Dir(filepath.Dir(protoc)), "include")
	}
	inputs := []string{
		"core", ".cargo", "rust-toolchain.toml", "third_party/upstream.json", "scripts/codecs.sh",
		"scripts/protoc.sh", "scripts/core-cargo.sh", "scripts/core-library.sh", "tools/corecache/main.go", protoc, include,
	}
	// User Cargo configuration may supply flags, target linkers or source overrides.
	home := os.Getenv("CARGO_HOME")
	if home == "" {
		user, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(user, ".cargo")
	}
	for _, name := range []string{"config", "config.toml"} {
		file := filepath.Join(home, name)
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			inputs = append(inputs, file)
		}
	}
	for _, codec := range []string{"vpx", "aom", "opus"} {
		file := "lib" + codec + ".a"
		if strings.HasSuffix(target, "-msvc") {
			file = codec + ".lib"
		}
		inputs = append(inputs, filepath.Join(codecs, "lib", file))
	}
	for _, root := range inputs {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := filepath.ToSlash(path)
			if d.IsDir() {
				if name == "core/target" || name == "core/vcpkg_installed" {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("unsupported input %s", name)
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			digest := sha256.New()
			if _, err := io.Copy(digest, f); err != nil {
				return err
			}
			fmt.Fprintf(h, "%q %x\n", name, digest.Sum(nil))
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// restore copies only bytes whose digest and exact input key match the manifest.
// A corrupt or incomplete entry is a miss. Cache storage must come from a trusted builder.
func restore(entry, key, dest string) bool {
	manifest, err := fsutil.ReadRegularFileLimited(entry+".sha256", int64(len(key)+2*sha256.Size+2))
	if err != nil || !strings.HasPrefix(string(manifest), key+" ") {
		return false
	}
	data, err := fsutil.ReadRegularFileLimited(entry, maxLibrary)
	if err != nil || len(data) == 0 || string(manifest) != fmt.Sprintf("%s %x\n", key, sha256.Sum256(data)) {
		return false
	}
	return fsutil.WriteFileAtomic(dest, data, 0755) == nil
}

// store publishes a library followed by its digest. An interrupted pair fails validation.
func store(entry, key, src string) error {
	data, err := fsutil.ReadRegularFileLimited(src, maxLibrary)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return fmt.Errorf("empty core library")
	}
	if err := fsutil.WriteFileAtomic(entry, data, 0600); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(entry+".sha256", fmt.Appendf(nil, "%s %x\n", key, sha256.Sum256(data)), 0600)
}
