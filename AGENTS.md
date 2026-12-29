# AGENTS.md

Operating guide for agents working on **Kyokai (鏡界)**. This file holds **only** rules about how to
work in this repository. Everything describing what the product *is* or *does* belongs in
`doc/en-us/` — see [Where to read what](#where-to-read-what).

---

## 1. Project Positioning & Working Scope

Kyokai is a cross-platform remote desktop and encrypted service-tunnel application: view and
control another computer over an embedded EasyTier P2P network, the local EasyTier MyGo App Network
Assistant, LAN mDNS, or direct address, or open built-in SSH, Remote Desktop (RDP), VNC / Apple
Screen Sharing, and NanoKVM USB sessions. It comprises a Go + MyGo GUI (`cmd/kyokai`,
`internal/gui`), a headless engine and optional privileged helper / session agent (`cmd/kyokai-svc`),
a CLI (`cmd/kyokai-cli`, `internal/ctl`), and a shared Rust core library (`core/kyokai-core`) loaded
by both GUI and engine, targeting Windows, macOS, Linux, and Android (controller only).

- Determine the repository path dynamically from the runtime workspace; never hardcode a
  machine-specific absolute path anywhere in committed files.
- Keep changes tightly scoped to the user's request. Do not revert, overwrite, or disturb unrelated
  work in the working tree.

---

## 2. Required Workflow

1. **Treat the user's message as the modification request:** plan, implement, verify, report.
2. **Before any edit, run both pre-flight checks — every time, not only for releases:**
   - Fetch every remote (`origin` and `github`) and check whether the local branch is behind or
     diverged (`git fetch --all`, `git status -sb`). Resolve any divergence before starting.
   - Run `go run ./tools/deps check` to see whether MyGo, EasyTier, RustDesk, `vcpkg`, `smoltcp`, or
     the Rust toolchain has moved. If any moved, follow
     [Upstream Dependencies & Version Management](#9-upstream-dependencies--version-management)
     first, before making the requested change.
   - Repeat both checks right before a release commit.
3. **Read in order** per [Reading order](#reading-order). Plan when the work is non-trivial; active
   multi-step plans go into `PLAN.md` (and are deleted once completed).
4. **Keep changes scoped.** Do not revert or disturb unrelated work in the tree.
5. **Update documentation in the same change set** per
   [Documentation Authoring Standards & Long-Term Maintenance Rules](#4-documentation-authoring-standards--long-term-maintenance-rules).
6. **Verify** per [Build, Test & Verification Gates](#11-build-test--verification-gates).
7. **Report briefly, in English and Chinese:** what changed, what was verified (with concrete
   evidence), the current version, the configured remotes (masked per
   [Security, Privacy & Sensitive Information Handling](#10-security-privacy--sensitive-information-handling)),
   and anything that could not be run.
8. **Ask before pushing.** Never commit for release, create tags, release, or push without explicit
   user confirmation.

---

## 3. Reading Order & Documentation Navigation

### Reading order

When you need to understand code, read in this order and stop as soon as you have what you need:

1. **`doc/en-us/`** — start here, always. `architecture.md` for shape and rules;
   `functions/INDEX.md` to find the right package or crate; the concept docs for behavior.
2. **Comments in the source** — the Function Explanation Layer on each declaration.
3. **The implementation** — only when the docs and comments are insufficient, or when you must
   confirm actual behavior before changing it.

Do not jump straight to reading source bodies. Where docs and code disagree on something you are
about to change, verify against the code, then fix the docs in the same commit.

### Where to read what

| Question | Read |
|---|---|
| Active multi-step plan, milestones, and open decisions (only while a plan is active) | `PLAN.md` |
| Documentation map and pinned upstream versions | `doc/en-us/README.md` |
| How people install, use, update, and uninstall Kyokai, step by step | `doc/en-us/user-guide.md` |
| Processes, run modes, packages, crates, FFI, local API, state | `doc/en-us/architecture.md` |
| Per-package and per-crate roles and entry declarations | `doc/en-us/functions/INDEX.md` |
| Secrets, device identity, post-quantum crypto, temporary password, logging, threat model | `doc/en-us/security.md` |
| App Network Assistant, embedded EasyTier nodes, direct addresses, routes, path switching, official cores | `doc/en-us/networking.md` |
| Session wire protocol: framing, Noise/PQ handshake, OPAQUE/key login, media, tunnels | `doc/en-us/protocol.md` |
| Device IDs & promotion, passwords, keys, permissions, admission, host confirmation, pinned keys, rate limits | `doc/en-us/identity-and-access.md` |
| Run modes, privileged helper, session agent, signed updates, self-disable | `doc/en-us/run-modes.md` |
| Seeing and operating a host: video, quality, input, clipboard, files, sound, host status | `doc/en-us/remote-desktop.md` |
| Built-in SSH (+ SFTP/SCP), Remote Desktop, VNC / Apple Screen Sharing, and NanoKVM USB | `doc/en-us/remote-services.md` |
| The `kyokai` command line: commands, `--json`, exit codes, secrets, screenshots | `doc/en-us/cli.md` |
| Desktop & Android interface structure, live playback, wording, tray, languages | `doc/en-us/gui.md` |
| Per-platform OS integration, verification coverage, and known limitations | `doc/en-us/platform-notes.md` |
| Product acceptance criteria and verification scenarios | `doc/en-us/acceptance.md` |
| Verified upstream contracts (MyGo, EasyTier, RustDesk, NanoKVM, VA-API, FFmpeg, OSes) and quirks | `doc/en-us/upstream.md` |
| Reused third-party code, licenses, and obligations | `doc/en-us/third-party.md` |
| Environment, build/test commands, Android bridge template check, dev loop, benchmarks, spikes | `doc/en-us/development.md` |
| Build script, release artifacts, `.github/distribution.json` names, signing, licenses, vendor logos | `doc/en-us/packaging.md` |
| GitHub Actions workflows, runner routing, macOS under Linux, desktop core reuse, secrets, upstream updates | `doc/en-us/ci-cd.md` |
| Mirror structure rules and English→Chinese terminology | `doc/en-us/translation-guide.md` |
| Past releases and pinned upstream versions | `doc/en-us/version-history.md` |
| Shared Go modules (`MyGo-UI`, `MyGo-Helper`, `MyGo-Network`) | [Shared Modules & Cross-Repository Collaboration](#8-shared-modules--cross-repository-collaboration), `doc/en-us/gui.md`, `doc/en-us/run-modes.md`, `doc/en-us/networking.md` |

New concept docs are added with the code they describe; add their rows here and in `doc/*/README.md`
in the same commit.

---

## 4. Documentation Authoring Standards & Long-Term Maintenance Rules

**Docs are the primary artifact. Update them first, and never let them drift.** Put product and
architecture explanations in `doc/`, never in `AGENTS.md`. Follow all 12 long-term rules below on
every change:

1. **Distinct document responsibilities**:
   - **Root `README.md`**: Public landing page for users and contributors — product summary,
     use cases, supported platforms table, grouped capabilities, download/install & quick start,
     concise `kyokai` CLI cheat sheet, source build entry, network/permissions/storage/privacy
     transparency (zero telemetry), bilingual documentation links, acknowledgements, and license.
     Never paste release notes, version-status banners, or long single-feature tutorials into
     `README.md`.
   - **`doc/*/user-guide.md`**: Task-oriented end-user manual covering installation, first-run tour,
     device identity, networks & direct addresses, remote desktop, remote services & NanoKVM USB,
     Android controller, access/run modes/safety, CLI quick reference, local data/updates/uninstallation,
     and troubleshooting.
   - **Concept and architecture docs**: Timeless, authoritative specifications of **current** design
     and behavior (`platform-notes.md` summarizes OS integration, verification scope, and known
     limitations; `acceptance.md` records durable product acceptance criteria and scenarios).
   - **Developer, packaging, and CI/CD docs** (`development.md`, `packaging.md`, `ci-cd.md`,
     `upstream.md`, `third-party.md`): Accurate build, test, workflow, signing, and dependency
     references matching actual scripts and workflows.
   - **`doc/*/version-history.md`**: The sole home for chronological release notes and per-release
     checked upstream version records.
2. **Audience and tone**: Write clear, concise, mature open-source prose for general users and
   external developers — never maintainer progress reports, status banners, work summaries, debug
   diaries, dated QA run transcripts, experiment logs, or AI conversation transcripts, and never
   reference personal test machines, phones, or accounts.
3. **Platform neutrality and factual accuracy**: Windows, macOS, Linux (X11 and Wayland), and
   Android (controller only) are all first-class supported targets. Never call any OS the "primary
   development platform" or dismiss supported platforms as "experimental backends" or "in progress".
   State every platform's concrete OS mechanism, verification coverage, role boundary, and real
   limitation objectively, verified directly against current code and manifests.
4. **No patch accumulation, `PLAN.md` citations, or inline changelogs**: Never prepend or append raw
   commit/patch summaries to the top or bottom of a file. Never narrate historical version
   progression inside body docs (avoid `"In 0.4.0..."`, `"Since 1.6.2..."`, `"Previously..."`,
   `"checked 2026-10-18..."`); express wire/API compatibility using protocol versions, ABI versions,
   and feature tokens instead. Active multi-step plans live **only** in `PLAN.md` (deleted items as
   completed; file deleted when done) — `README.md` and `doc/` must never cite `PLAN.md` or internal
   milestone/section IDs (`M1`, `§26`).
5. **`doc/*/functions/INDEX.md` single-unit-single-row rule**: Strictly **one table row per
   repository-owned Go package and Rust crate** (`cmd/*`, `internal/*`, `locales`, `core/*`,
   `tools/*`), reconciled 1:1 against actual packages/crates and verifying that every listed entry
   declaration exists in source. Never add intro patch blurbs, multi-package rows, sub-file rows, or
   PR-scoped rows.
6. **Complete `doc/en-us/` ↔ `doc/zh-cn/` structural mirroring and terminology**: Every language
   tree under `doc/` (`en-us` and `zh-cn`) must match file-for-file with identical relative paths,
   identical heading counts and heading level sequences, identical table row counts, and
   byte-identical fenced code blocks. `doc/en-us/` is authoritative; translate updates into natural,
   idiomatic Simplified Chinese prose (never awkward literal calques) aligned with
   `doc/en-us/translation-guide.md` and shared MyGo ecosystem terminology, adding new domain terms
   to `translation-guide.md` in both languages.
7. **Link, anchor, and source-comment compatibility**: Preserve section heading anchors referenced
   by Go/Rust doc comments, `version-history.md`, `README.md`, or sibling docs; if a heading or file
   must be renamed, update every incoming link across all language trees and source comments in the
   same commit. Ensure `doc/zh-cn/` links point within `doc/zh-cn/` with matching Chinese anchors.
8. **Mandatory same-commit documentation synchronization**: Any change to behavior, a data format,
   the FFI, the local API, the wire protocol, a run mode, CLI flags, platform support, dependency
   pins, or build/CI/release workflows must update the affected docs and `functions/INDEX.md` row in
   the **same commit**.
9. **Mandatory navigation synchronization**: Whenever adding, merging, or reorganizing topic
   documents, update both `doc/*/README.md` and `AGENTS.md` ([Where to read what](#where-to-read-what))
   in the same commit.
10. **Read the full target section before editing**: Always read the complete surrounding section of
    a document before editing and weave new facts seamlessly into existing structure rather than
    tacking standalone addenda onto the top or bottom.
11. **Mandatory documentation quality gates**: Run `go run ./tools/checkdocs` and verify all
    relative Markdown links and `#anchor` fragments before finishing. Never weaken, skip, or bypass
    `tools/checkdocs`.
12. **No version bumps or tags on documentation-only commits**: Documentation-only commits never
    modify `internal/version/version.go` or `mygo.json`, never create Git tags, and never trigger
    formal releases.

---

## 5. Code & Comment Conventions

**Function Explanation Layer.** Every function, method, and significant type carries a doc comment
(Go doc comments; Rust `///`) whose first sentence states its purpose (`"Observe records …"`).
Non-trivial declarations add short lines as needed:

- `Inputs:` important parameters only
- `Returns:` what the caller receives
- `Side effects:` state, file, network, process, or UI effects
- `Notes:` assumptions, edge cases, invariants

Keep comments accurate in the same change as the code: they are the second layer of the reading
order, and a stale comment leads to a wrong change. Every Rust `unsafe` block carries a
`// SAFETY:` comment (clippy `undocumented_unsafe_blocks` is denied), and every FFI export states
who owns each pointer it takes or returns.

**Code guidelines** (shared by the MyApps projects):

- Do not over-scope: make only the changes that are requested or clearly necessary; no speculative
  features, flags, or configurability, and no empty crates or packages waiting for later work.
- Do not over-abstract: no interface or trait with a single implementation, no builders for simple
  objects, no helpers for one-time operations; fewer cohesive files beat many thin wrappers; keep
  implementation details private.
- Do not over-defend: validate at true boundaries — FFI entry points, the local API, the network
  protocol, files read from disk — and trust internal callers.
- Use the pinned language versions idiomatically (Go 1.27, Rust 2024 edition): exhaustive matches,
  enums with data, generics where they remove duplication.
- Name concisely; reuse existing helpers and conventions; when removing code, remove it completely.
- Choose data structures for their read/write ratio; nothing allocates per frame on the video and
  input paths.

**Tests.** The product requires tests protecting product contracts and error-prone logic (overriding
the MyApps default of writing tests only on request), preferably table-driven; every fixed bug gets
a regression test. No tests for wording, internal state details, or evidence collection.

---

## 6. Architecture Constraints & Critical Behavior Contract

Do not change any of these without the user explicitly deciding to:

- **Secrets never travel.** The network secret, passwords, private keys, and session keys are never
  logged, sent, cached into snapshots, or stored in plaintext; without a working OS credential store
  they are not persisted at all.
- **Network membership grants nothing.** Every session is authenticated and authorized per
  permission; permissions never imply each other.
- **The host user always wins.** Local input and disconnect controls stay under the host user's
  control.
- **Kyokai's own windows are excluded from capture, and remote input never reaches them**, unless
  the host user turns Hide Kyokai from capture off in Security (on by default); even then nobody
  can operate them while a connection request waits.
- **No replay.** Input events are never re-sent after a reconnect.
- **Default posture.** No autostart, no service, no elevation, no TUN, no unattended access.
  Administrator prompts appear only when installing or uninstalling the privileged helper or
  updating it from an unsigned build — never when the GUI starts. The GUI never runs elevated.
- **The privileged helper** authorizes only the operator and the `kyokai` group, runs only its
  protected copies, verifies the bytes it installs, and never decodes remote media.
- **Standard EasyTier servers only.** No custom coordination server; nothing from RustDesk's
  `hbbs`/`hbbr` infrastructure.
- **Versioned boundaries.** The FFI (`kyokai_abi_version`), the local API, and the wire protocol are
  versioned; enums cross as names; changing a field's meaning bumps the version.
- **Never show stale data as current.**

---

## 7. UI, Interaction & Internationalization Rules

- MyGo UI code follows `.agents/skills/mygo-maintenance`: views are functions of state, elements
  are never stored, background results reach the view through `Window.Update`, and controls get
  stable keys where state applies.
- Interface copy is written for the person using the app. Never surface reason codes, keys, hashes,
  fingerprints (outside the identity and key pages), socket paths, or internal IDs in the main
  interface; the Device ID is the only identifier people see routinely.
- Interface strings go through the ARB catalogs (`en`, `zh-Hans`, `zh-Hant`, `ja`);
  `go tool mygo i18n check` must pass.
- Layout numbers and colors are named tokens (`internal/gui/style.go`), not literals scattered
  through views.

---

## 8. Shared Modules & Cross-Repository Collaboration

Use the versions in `go.mod`. Import public packages from `github.com/YuanZhe-99/MyGo-UI`,
`github.com/YuanZhe-99/MyGo-Helper`, and `github.com/YuanZhe-99/MyGo-Network`. Read
`doc/en-us/architecture.md` and `doc/en-us/functions/INDEX.md` under each resolved module directory
before extending a component. Keep the module cache read-only.

- **MyGo-UI**: Follow `internal/gui/shell.go` for `chrome.DesktopShell`, `settings.go` for `forms`,
  `tour.go` for `tour`, and `tray.go` for `tray`. Use `mobile`, `reactive`, and `theme` from the
  window that owns the viewer. Keep strings, marks, destinations, permissions, and session actions
  here. Release held input on the old target before rebinding both touchpads. Never replay it.
- **MyGo-Helper**: Follow `internal/localapi` for `localipc` and `storemove`, `internal/helper` for
  `service` and `fsutil`, `internal/engine/start_linux.go` for `sealedkey`, and
  `cmd/kyokai-svc/agent.go` for `sessionagent`. Keep request scopes, service identity, the native
  agent protocol, and the conditions for parking a store in Kyokai. Keep `internal/bundlesig` and
  `tools/sign` as adapters that supply Kyokai's file list and trust anchors. Never share another
  product's keys.
- **MyGo-Network**: Follow `internal/engine/assistant.go` for `bridge.Manager`, `peerdisc.Engine`,
  and `arbitrator.Arbitrator`, `internal/engine` / `internal/localapi` / `internal/ctl` for
  `nodeid`, `netkey`, `netaddr`, `dialer`, and `endpoints`, `internal/cores` for `etcores`, and
  `./tools/check-androidbridge.ps1` for verifying the four `androidbridge` Kotlin template files in
  `internal/androidhost` (keeping `Androidhost.kt` and `BridgePackages.kt` lifecycle glue outside
  the templates).

For a clean checkout run the following from the module root. To upgrade, first run
`go get github.com/YuanZhe-99/MyGo-UI@vX.Y.Z` (or the equivalent for `MyGo-Helper` or
`MyGo-Network`) with the chosen published tag and `GOWORK=off`, then `go mod tidy` (and
`./tools/check-androidbridge.ps1 -NetworkRoot <module-dir> -Write` when `MyGo-Network`'s Android
bridge templates move). Review manifest diffs:

```bash
export GOWORK=off GOFLAGS=
go mod download
go mod verify
go list -m -f '{{.Path}} {{.Version}} {{.Dir}} {{.Replace}}' github.com/YuanZhe-99/MyGo-UI github.com/YuanZhe-99/MyGo-Helper github.com/YuanZhe-99/MyGo-Network
go test -mod=readonly -count=1 ./internal/gui ./internal/localapi ./internal/helper ./internal/engine ./internal/cores ./internal/bundlesig ./tools/sign
```

Fix reusable behavior in the shared library with a regression test. Keep adapters thin. Use an
external `go.work` only for local integration. With release authorization, publish the library on
both remotes and verify branch and tag CI before recording the dependency bump here. Require all
`Replace` directives to be `<nil>`, run
[Build, Test & Verification Gates](#11-build-test--verification-gates), exercise the real core on
the affected platform, check Android bindings after mobile changes, and keep the MIT notices for
`MyGo-UI`, `MyGo-Helper`, and `MyGo-Network` current in `THIRD_PARTY_NOTICES.md`.

---

## 9. Upstream Dependencies & Version Management

Every change set keeps the upstreams current: the latest MyGo tag (and published `MyGo-UI`,
`MyGo-Helper`, `MyGo-Network` tags); EasyTier at the latest release of the line Kyokai embeds
(`v2.7.x` stable, pinned by commit; the moving `nightly` tag is never used); RustDesk's vendored
code reviewed against its latest release; the pinned `vcpkg` baseline and vendored `smoltcp`
release; and the Rust toolchain in `rust-toolchain.toml`. When `go run ./tools/deps check` reports
an update, move it following `doc/en-us/ci-cd.md`, re-run the EasyTier integration test when
EasyTier moves, update the pinned version tables in `doc/*/README.md`, and add a
`version-history.md` line naming the versions at release time. Record `"checked, unchanged"` too.

---

## 10. Security, Privacy & Sensitive Information Handling

- **Masking rule:** keep the private Gitea `origin` URL written literally as `<local_gitea_address>`
  in every committed file, commit message, and report. Never write the underlying host, domain, IP,
  or port anywhere in the repo. The GitHub repository is public: committed files never name private
  repositories, personal machines or phones, or where signing keys are kept.
- **Never commit:** secrets, signing keys or certificates, API keys, network secrets, `.dev/`,
  `build/`, `core/target/`, `core/vcpkg_installed/`, built files under `resources/<goos>-<goarch>/`
  or `resources/licenses/`, or machine-specific state.
- **Live test secrets:** secrets for gated live tests are set by the user in their own terminal and
  never committed or written into tracked files.

---

## 11. Build, Test & Verification Gates

For daily edits, reuse caches and start with a changed package, e.g. `go test -p 1 ./internal/ctl`.
Use `-count=1` for a deliberate fresh run. Keep Rust builds on CI for this workflow. The dev/test
profiles retain workspace line tables and omit dependency symbols. Avoid routine cache purges.
Own temporary paths through the last user and clean them on errors too. Check idle loops for
unchanged writes. The full CI and release checks below still apply.

```bash
GOWORK=off go mod tidy -diff
GOWORK=off go mod verify
gofmt -l cmd internal tools
GOWORK=off go vet ./...
GOWORK=off go test ./...
GOWORK=off CGO_ENABLED=0 go test ./...
GOWORK=off go tool mygo vet .
GOWORK=off go tool mygo i18n check
GOWORK=off go run ./tools/checkdocs
./tools/check-androidbridge.ps1 -NetworkRoot "$(GOWORK=off go list -m -f '{{.Dir}}' github.com/YuanZhe-99/MyGo-Network)"
python3 -B -m unittest discover -s .github/scripts -p 'test_*.py'
cargo fmt --manifest-path core/Cargo.toml --all --check
cargo clippy --manifest-path core/Cargo.toml --workspace --all-targets -- -D warnings
cargo test --manifest-path core/Cargo.toml --workspace
cargo deny --manifest-path core/Cargo.toml check
```

- Gated live tests (such as EasyTier against an official core) run only when their environment
  variables are set; secrets are set by the user in their own terminal, never committed.
- Run a real session when a change touches the engine, the local API, or a run mode. Inspect the
  native app (screenshots) when a change touches layout.
- Input and capture tests need two machines: one desktop feeds injected input back to itself.
- **Never claim "verified" without an actual run;** state clearly what ran and where, and keep
  platform capabilities and verification scope current in `doc/en-us/platform-notes.md`.
- Installing the privileged helper needs administrator rights: ask the user first, and uninstall it
  after testing unless told otherwise.

---

## 12. CI, Release, Signing & Publishing Workflow

The single product version lives in `internal/version/version.go` (`Version`); `mygo.json` must
match (`version` and `android.versionCode = major*10000 + minor*100 + patch`; tests and release
preflight enforce both). `core/kyokai-core` keeps Cargo version `0.0.0` and receives the product
version from the binary that starts it while verifying `kyokai_abi_version()`.

For each completed MyApps milestone, increment the patch version by `0.0.1`; the user decides when
to release. Documentation-only changes do not bump the version or create tags.

For ordinary work, do not bump versions or tag until the user confirms the release version and
confirms pushing. When the user confirms:

1. Set the version in `internal/version/version.go` and `mygo.json` (including `android.versionCode`).
2. Re-check `git fetch` (`origin` and `github`) and `go run ./tools/deps check`, bring upstreams to
   their latest versions if needed, and re-run
   [Build, Test & Verification Gates](#11-build-test--verification-gates).
3. Commit, including the `doc/en-us/version-history.md` entry and its `doc/zh-cn/version-history.md`
   mirror.
4. Push **the commit first** to `origin` and `github`, and wait for the full `main` push CI run on
   `github` to pass (`release.yml` preflight requires a passing full `main` push CI run on the
   exact commit before certifying a tag).
5. Create an annotated tag `vX.Y.Z` on that verified commit and push the tag to `origin` and
   `github`.

GitHub Actions release builds trigger on annotated `v*` tag pushes to `github` (and support manual
non-publishing previews via `workflow_dispatch`). Signing keys and certificates live only in GitHub
Secrets and the maintainer's offline copy.

---

## 13. Git, Remotes, Attribution & Licensing

### Remotes & push confirmation

- `origin` → `<local_gitea_address>` (private Gitea)
- `github` → `git@github.com:YuanZhe-99/Kyokai.git` (public)

Ask before pushing. Never release, tag, force-push, or push to either remote without explicit user
confirmation.

### Agent co-author attribution

An agent that made a real, material contribution to a commit may add its own accurate
`Co-authored-by:` trailer. Attribution is strictly per commit: do not add an agent merely because
it reviewed, observed, or continued another agent's work, and never copy a trailer automatically
from an earlier commit. When multiple agents materially contributed to the same commit, include one
accurate trailer each. Use the agent's actual documented identity; never invent a provider, model,
name, or email. Approved examples are `Co-authored-by: Codex <noreply@openai.com>` and, for Claude
Code, `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` with the model name replaced by the
actual model that did the work.

### Licensing

Kyokai is licensed under **AGPL-3.0-only** (`LICENSE`). Code taken from Easytier-MyGo (GPL-3.0,
same author) is relicensed under AGPL-3.0 here. Vendored RustDesk code keeps its notices; never copy
code that carries no license grant (RustDesk's `hbb_common` and `hwcodec`). Vendored Open Screen
Sharing code (`internal/rdp/...`, `internal/rfb/...`, `internal/bgra`, `internal/outbox`,
GPL-3.0-or-later) retains its provenance headers and naming restriction (never use the upstream app
name in UI or imply association). EasyTier is **LGPL-3.0** and ships with its license texts and
source location. Keep all third-party notices (including MIT notices for `MyGo-UI`, `MyGo-Helper`,
and `MyGo-Network`) current in `THIRD_PARTY_NOTICES.md` and `doc/*/third-party.md`.
