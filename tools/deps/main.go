// Command deps compares the project's upstream pins with the latest upstream
// releases: the MyGo module (go.mod), the EasyTier release the engine embeds,
// the RustDesk release the vendored code comes from and the vcpkg release
// that builds libvpx and libaom (third_party/upstream.json; its commit is
// the baseline in core/vcpkg-configuration.json), the smoltcp release
// vendored in core/third_party/smoltcp (its Cargo.toml), the Rust
// toolchain (rust-toolchain.toml), and Bun and Pi, which build and run the
// agent sidecar (sidecar/package.json).
//
//	go run ./tools/deps check [-strict]   compare pins with the latest releases
//	go run ./tools/deps update            move MyGo to its latest version
//
// EasyTier, RustDesk, vcpkg, smoltcp, Rust, Bun and Pi move by hand, each with its
// review and checks (doc/en-us/ci-cd.md). Run from the repository root.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/version"
)

const (
	pinsPath        = "third_party/upstream.json"
	toolchainPath   = "rust-toolchain.toml"
	vcpkgConfigPath = "core/vcpkg-configuration.json"
	smoltcpPath     = "core/third_party/smoltcp/Cargo.toml"
	sidecarPath     = "sidecar/package.json"
	piPackage       = "@earendil-works/pi-coding-agent"
	mygoModule      = "github.com/egoist/mygo"
)

// Pins are the upstream releases recorded in third_party/upstream.json.
type Pins struct {
	EasyTier Pin `json:"easytier"`
	RustDesk Pin `json:"rustdesk"`
	Vcpkg    Pin `json:"vcpkg"`
}

// Pin is one upstream: its repository, the release used and that release's
// commit, which is what builds depend on (tags can move).
type Pin struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Commit     string `json:"commit"`
	License    string `json:"license"`
	Prerelease bool   `json:"prerelease,omitempty"`
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "check":
		err = check(os.Args[2:])
	case "update":
		err = update()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "deps:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: go run ./tools/deps check [-strict] | update")
	os.Exit(2)
}

// check prints the pinned and latest versions of every upstream.
// Side effects: network requests to the Go proxy and the GitHub API.
// Notes: with -strict a newer upstream release is an error (CI uses it).
// EasyTier counts every published release, prereleases included, except the
// moving "nightly" tag.
func check(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	strict := fs.Bool("strict", false, "fail when an upstream pin is outdated")
	fs.Parse(args)

	var pins Pins
	data, err := os.ReadFile(pinsPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &pins); err != nil {
		return fmt.Errorf("%s: %w", pinsPath, err)
	}

	outdated := false
	report := func(name, pinned, latest, note string) {
		state := "current"
		if version.Older(pinned, latest) {
			state = "UPDATE AVAILABLE"
			outdated = true
		}
		if note != "" {
			state += " (" + note + ")"
		}
		fmt.Printf("%-9s pinned %-10s latest %-10s %s\n", name, pinned, latest, state)
	}

	curMyGo, latestMyGo, err := mygoVersions()
	if err != nil {
		return err
	}
	report("MyGo", curMyGo, latestMyGo, "")

	newest, stable, err := easyTierReleases(pins.EasyTier.Repository)
	if err != nil {
		return err
	}
	note := "latest stable " + stable
	if pins.EasyTier.Prerelease {
		note = "pinned prerelease; " + note
	}
	report("EasyTier", pins.EasyTier.Tag, newest, note)

	rd, err := latestRelease(pins.RustDesk.Repository)
	if err != nil {
		return err
	}
	report("RustDesk", pins.RustDesk.Tag, rd, "vendored code: review the diff")

	vc, err := latestRelease(pins.Vcpkg.Repository)
	if err != nil {
		return err
	}
	report("vcpkg", pins.Vcpkg.Tag, vc, "libvpx, libaom")
	if err := sameBaseline(pins.Vcpkg.Commit); err != nil {
		return err
	}

	st, err := smoltcpVersion()
	if err != nil {
		return err
	}
	latestSt, err := latestCrate("smoltcp")
	if err != nil {
		return err
	}
	report("smoltcp", st, latestSt, "vendored: core/third_party/smoltcp/KYOKAI.md")

	rust, err := rustChannel()
	if err != nil {
		return err
	}
	latestRust, err := latestRelease("rust-lang/rust")
	if err != nil {
		return err
	}
	report("Rust", rust, latestRust, "")

	bun, pi, err := sidecarPins()
	if err != nil {
		return err
	}
	latestBun, err := latestRelease("oven-sh/bun")
	if err != nil {
		return err
	}
	report("Bun", bun, strings.TrimPrefix(latestBun, "bun-v"), "sidecar/package.json packageManager")
	latestPi, err := latestNpm(piPackage)
	if err != nil {
		return err
	}
	report("Pi", pi, latestPi, "the three @earendil-works packages in sidecar/package.json")

	if outdated && *strict {
		return errors.New("upstream pins are outdated")
	}
	return nil
}

// update moves MyGo to its latest version.
// Side effects: runs `go get` and `go mod tidy`.
// Notes: review `go tool mygo migrate-ui .` afterwards (doc/en-us/ci-cd.md).
func update() error {
	_, latest, err := mygoVersions()
	if err != nil {
		return err
	}
	target := mygoModule + "@latest"
	if latest != "" {
		target = mygoModule + "@" + latest
	}
	for _, cmd := range [][]string{{"go", "get", target}, {"go", "mod", "tidy"}} {
		c := exec.Command(cmd[0], cmd[1:]...)
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(cmd, " "), err)
		}
	}
	fmt.Println("MyGo moved; now run `go tool mygo migrate-ui .` and review it by hand.")
	return nil
}

// mygoVersions returns the pinned and the latest MyGo versions.
func mygoVersions() (current, latest string, err error) {
	out, err := exec.Command("go", "list", "-m", "-u", "-json", mygoModule).Output()
	if err != nil {
		return "", "", fmt.Errorf("go list %s: %w", mygoModule, err)
	}
	var mod struct {
		Version string
		Update  *struct{ Version string }
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return "", "", err
	}
	latest = mod.Version
	if mod.Update != nil {
		latest = mod.Update.Version
	}
	return mod.Version, latest, nil
}

// easyTierReleases returns the newest published release (prereleases
// included, "nightly" excluded) and the newest stable one.
func easyTierReleases(repo string) (newest, stable string, err error) {
	var rels []struct {
		TagName    string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	if err := githubGet("repos/"+repo+"/releases?per_page=30", &rels); err != nil {
		return "", "", err
	}
	for _, r := range rels {
		if r.Draft || r.TagName == "nightly" {
			continue
		}
		if newest == "" || version.Older(newest, r.TagName) {
			newest = r.TagName
		}
		if !r.Prerelease && (stable == "" || version.Older(stable, r.TagName)) {
			stable = r.TagName
		}
	}
	if newest == "" {
		return "", "", fmt.Errorf("%s has no releases", repo)
	}
	return newest, stable, nil
}

// latestRelease returns the tag of a repository's latest stable release.
func latestRelease(repo string) (string, error) {
	var r struct {
		TagName string `json:"tag_name"`
	}
	if err := githubGet("repos/"+repo+"/releases/latest", &r); err != nil {
		return "", err
	}
	return r.TagName, nil
}

var crateVersionRE = regexp.MustCompile(`(?m)^version\s*=\s*"([^"]+)"`)

// smoltcpVersion returns the version of the smoltcp vendored in
// core/third_party/smoltcp: the first version line of its Cargo.toml, the
// package's own.
func smoltcpVersion() (string, error) {
	data, err := os.ReadFile(smoltcpPath)
	if err != nil {
		return "", err
	}
	m := crateVersionRE.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("%s has no version", smoltcpPath)
	}
	return string(m[1]), nil
}

// latestCrate returns the newest stable version of a crate on crates.io.
// Notes: crates.io refuses requests without a User-Agent.
func latestCrate(name string) (string, error) {
	req, err := http.NewRequest("GET", "https://crates.io/api/v1/crates/"+name, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "kyokai-deps (https://github.com/YuanZhe-99/Kyokai)")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("crates.io %s: %s", name, resp.Status)
	}
	var c struct {
		Crate struct {
			MaxStableVersion string `json:"max_stable_version"`
		} `json:"crate"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return "", err
	}
	if c.Crate.MaxStableVersion == "" {
		return "", fmt.Errorf("crates.io %s: no stable version", name)
	}
	return c.Crate.MaxStableVersion, nil
}

// sidecarPins returns the Bun and Pi versions the agent sidecar pins: its
// package manager (`bun@x.y.z`) and its pi-coding-agent dependency.
func sidecarPins() (bun, pi string, err error) {
	data, err := os.ReadFile(sidecarPath)
	if err != nil {
		return "", "", err
	}
	var p struct {
		PackageManager string            `json:"packageManager"`
		Dependencies   map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return "", "", fmt.Errorf("%s: %w", sidecarPath, err)
	}
	bun, ok := strings.CutPrefix(p.PackageManager, "bun@")
	if !ok || p.Dependencies[piPackage] == "" {
		return "", "", fmt.Errorf("%s pins no Bun or no Pi", sidecarPath)
	}
	return bun, p.Dependencies[piPackage], nil
}

// latestNpm returns the version an npm package's `latest` tag names.
func latestNpm(name string) (string, error) {
	resp, err := httpClient.Get("https://registry.npmjs.org/" + name + "/latest")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("npm %s: %s", name, resp.Status)
	}
	var v struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return "", err
	}
	return v.Version, nil
}

var channelRE = regexp.MustCompile(`(?m)^channel\s*=\s*"([^"]+)"`)

// rustChannel returns the toolchain pinned in rust-toolchain.toml.
func rustChannel() (string, error) {
	data, err := os.ReadFile(toolchainPath)
	if err != nil {
		return "", err
	}
	m := channelRE.FindSubmatch(data)
	if m == nil {
		return "", fmt.Errorf("%s pins no channel", toolchainPath)
	}
	return string(m[1]), nil
}

var httpClient = &http.Client{Timeout: time.Minute}

// githubGet decodes the JSON of a GitHub API path into v, with GITHUB_TOKEN
// when set (CI) to lift the anonymous rate limit.
func githubGet(path string, v any) error {
	req, err := http.NewRequest("GET", "https://api.github.com/"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := os.Getenv("GITHUB_TOKEN"); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// sameBaseline checks that core/vcpkg-configuration.json builds from the
// vcpkg commit third_party/upstream.json pins.
// Returns: an error naming both commits when they differ.
func sameBaseline(commit string) error {
	data, err := os.ReadFile(vcpkgConfigPath)
	if err != nil {
		return err
	}
	var cfg struct {
		DefaultRegistry struct {
			Baseline string `json:"baseline"`
		} `json:"default-registry"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("%s: %w", vcpkgConfigPath, err)
	}
	if cfg.DefaultRegistry.Baseline != commit {
		return fmt.Errorf("%s builds from vcpkg %s, but %s pins %s", vcpkgConfigPath, cfg.DefaultRegistry.Baseline, pinsPath, commit)
	}
	return nil
}
