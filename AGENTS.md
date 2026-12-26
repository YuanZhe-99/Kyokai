# AGENTS.md

Operating guide for agents working on **Kyokai (鏡界)**. This file holds **only** rules about how to
work in this repository. Everything describing what the product *is* or *does* belongs in
`doc/en-us/` — see [Where to read what](#where-to-read-what).

Kyokai is a cross-platform remote desktop and encrypted service-tunnel application: view and
control another computer over an embedded EasyTier P2P network or direct address, or open built-in
SSH, Remote Desktop, VNC and NanoKVM sessions. It is a Go + MyGo GUI, a headless engine
(`kyokai-svc`), a CLI (`kyokai`), and a Rust core library loaded by both, targeting Windows, macOS,
Linux, and Android (controller only). Treat the user's message as the change request: plan,
implement, verify, report.

## Required workflow

1. **Treat the user's message as the modification request.**
2. **Before any edit, run both pre-flight checks — every time, not only for releases:**
   - Fetch every remote (`origin` and `github`) and check whether the local branch is behind or
     diverged. Resolve any divergence before starting.
   - Run `go run ./tools/deps check` to see whether MyGo, EasyTier, RustDesk, vcpkg, smoltcp, or
     the Rust toolchain has moved. If any moved, follow [Upstream versions](#upstream-versions)
     first, before making the requested change.
   - Repeat both checks right before a release commit.
3. **Read in order** per [Reading order](#reading-order). Plan when the work is non-trivial;
   multi-step plans go into `PLAN.md`.
4. **Keep changes scoped.** Do not revert or disturb unrelated work in the tree.
5. **Update documentation in the same change set** per
   [Documentation standards and maintenance](#documentation-standards-and-maintenance).
6. **Verify** per [Verification](#verification).
7. **Report briefly, in English and Chinese:** what changed, what was verified (with concrete
   evidence), the current version, the configured remotes (masked per
   [Remotes, secrets, and licensing](#remotes-secrets-and-licensing)), and anything that could not
   be run.
8. **Ask before pushing.** The user decides when to commit, tag, and release.

## Reading order

When you need to understand code, read in this order and stop as soon as you have what you need:

1. **`doc/en-us/`** — start here, always. `architecture.md` for shape and rules;
   `functions/INDEX.md` to find the right package or crate; the concept docs for behavior.
2. **Comments in the source** — the Function Explanation Layer on each declaration.
3. **The implementation** — only when the docs and comments are insufficient, or when you must
   confirm actual behavior before changing it.

Do not jump straight to reading source bodies. Where docs and code disagree on something you are
about to change, verify against the code, then fix the docs in the same commit.

## Where to read what

| Question | Read |
|---|---|
| Active multi-step plan, milestones, and open decisions (only while a plan is active) | `PLAN.md` |
| Documentation map and pinned upstream versions | `doc/en-us/README.md` |
| How people install and use Kyokai, step by step | `doc/en-us/user-guide.md` |
| Processes, run modes, packages, crates, FFI, local API, state | `doc/en-us/architecture.md` |
| Per-package and per-crate roles and entry declarations | `doc/en-us/functions/INDEX.md` |
| Secrets, device identity, post-quantum crypto, temporary password, logging, threat model | `doc/en-us/security.md` |
| Embedded EasyTier nodes, direct addresses, routes, path switching, official cores | `doc/en-us/networking.md` |
| Session wire protocol: framing, Noise/PQ handshake, OPAQUE/key login, media, tunnels | `doc/en-us/protocol.md` |
| Passwords, keys, permissions, admission, host confirmation, pinned keys, rate limits | `doc/en-us/identity-and-access.md` |
| Run modes, privileged helper, session agent, signed updates, self-disable | `doc/en-us/run-modes.md` |
| Seeing and operating a host: video, quality, input, clipboard, files, sound, host status | `doc/en-us/remote-desktop.md` |
| Built-in SSH (+ SFTP/SCP), Remote Desktop, VNC / Apple Screen Sharing, and NanoKVM USB | `doc/en-us/remote-services.md` |
| The `kyokai` command line: commands, `--json`, exit codes, secrets, screenshots | `doc/en-us/cli.md` |
| Desktop & Android interface structure, live playback, wording, tray, languages | `doc/en-us/gui.md` |
| Per-platform OS integration, verification coverage, and known limitations | `doc/en-us/platform-notes.md` |
| Product acceptance criteria and verification scenarios | `doc/en-us/acceptance.md` |
| Verified upstream contracts (MyGo, EasyTier, RustDesk, VA-API, FFmpeg, OSes) and quirks | `doc/en-us/upstream.md` |
| Reused third-party code, licenses, and obligations | `doc/en-us/third-party.md` |
| Environment, build/test commands, dev loop, benchmarks, spikes | `doc/en-us/development.md` |
| Workflows, desktop core reuse, secrets, upstream update procedure | `doc/en-us/ci-cd.md` |
| Build script, release artifacts, signing, licenses, vendor logos | `doc/en-us/packaging.md` |
| Mirror structure rules and English→Chinese terminology | `doc/en-us/translation-guide.md` |
| Past releases and pinned upstream versions | `doc/en-us/version-history.md` |
| Shared UI and helper Go modules (`MyGo-UI`, `MyGo-Helper`) | [Working with shared Go modules](#working-with-shared-go-modules), `doc/en-us/gui.md`, `doc/en-us/run-modes.md` |

New concept docs are added with the code they describe; add their rows here and in `doc/*/README.md`
in the same commit.

## Documentation standards and maintenance

**Docs are the primary artifact. Update them first, and never let them drift.** Put product and
architecture explanations in `doc/`, never in `AGENTS.md`.

### Audience, tone, and platform neutrality

- **Write for general users and external developers — never as progress reports to the maintainer.**
  Avoid status-report banners, diary entries, dated QA run transcripts, or references to personal
  test machines/phones in `README.md` or `doc/`.
- **All supported platforms are first-class.** Windows, macOS, Linux (X11 and Wayland), and Android
  (controller only) are supported targets. Never call one OS the "primary development platform" or
  label other supported systems as "experimental backends" or "in progress". Document each
  platform's concrete OS integration, capabilities, and current limitations objectively in
  `platform-notes.md`.

### Document roles and hygiene

- **Root `README.md`**: Public landing page for users and contributors — clear product summary,
  supported platforms table, grouped capabilities, installation & quick start, concise `kyokai` CLI
  overview, source build instructions, network/privacy transparency, documentation links,
  acknowledgements, and license. Do not paste release notes, version-status blockquotes, or long
  single-feature tutorials into `README.md`.
- **`doc/*/user-guide.md`**: Task-oriented end-user guide (installation, first-run tour, networks,
  remote desktop, remote services & NanoKVM, Android controller, safety/run modes, CLI quick
  reference, troubleshooting). Update it whenever user-facing workflows or CLI subcommands change.
- **Concept, architecture, and developer docs**: Authoritative, timeless specifications of
  **current** design and behavior.
  - **Integrate edits into their proper sections.** Never prepend or append raw commit or patch
    summaries to the top or bottom of a file.
  - **No inline changelog accumulation.** Do not narrate version history inside concept docs (avoid
    `"In 0.4.0..."`, `"From 0.8.4..."`, `"up to 0.6.2..."`, `"checked 2026-10-18..."`); historical
    progression belongs solely in `version-history.md`. Describe wire/API compatibility using
    protocol versions, ABI versions, and feature tokens instead of release chronologies.
  - **`platform-notes.md`** summarizes per-platform OS integration, automated/live verification
    scope, and current known limitations — not dated lab-notebook logs.
  - **`acceptance.md`** records product acceptance criteria and verification scenarios — not dated
    per-patch regression transcripts.
- **`doc/*/functions/INDEX.md`**: Strictly **one row per Go package and Rust crate** (`cmd/*`,
  `internal/*`, `locales`, `core/*`, `tools/*`), naming each unit's responsibility and primary entry
  declarations. Never add intro patch paragraphs, multi-package rows, sub-file rows, or PR-scoped
  rows; merge new symbols into their owning package or crate row.
- **`PLAN.md`**: Active multi-step plans live **only** in `PLAN.md` — never in `doc/` or
  `README.md`, and `doc/` must never cite `PLAN.md` section, milestone, or internal spec IDs (such
  as `PLAN.md`, `M1`, `§26`). Delete items from `PLAN.md` as soon as they are done, move long-lived
  contracts into `doc/`, and delete `PLAN.md` when the plan is complete.
- **`doc/*/version-history.md`**: Add an entry for each release. Documentation-only commits do not
  bump versions or create tags.

### Synchronization, anchors, and bilingual parity

- Any change to behavior, a data format, the FFI, the local API, the wire protocol, a run mode, or a
  user-visible feature updates the affected concept docs and the `functions/INDEX.md` row in the
  **same commit**.
- Preserve section heading anchors referenced by source doc comments, `version-history.md`, or
  sibling docs (or update all incoming links in the same commit).
- Every language directory under `doc/` (currently `en-us` and `zh-cn`) mirrors the others
  file-for-file: identical file names, heading counts, table row counts, and byte-identical fenced
  code blocks. `doc/en-us/` is authoritative; translate updates into natural, idiomatic prose in
  **all** language directories in the same commit per `doc/en-us/translation-guide.md`, adding new
  domain terms to its glossary. `go run ./tools/checkdocs` must pass.

## Code and UI authoring rules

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

**UI and localization conventions:**

- MyGo UI code follows `.agents/skills/mygo-maintenance`: views are functions of state, elements
  are never stored, background results reach the view through `Window.Update`, and controls get
  stable keys where state applies.
- Interface copy is written for the person using the app. Never surface reason codes, keys, hashes,
  fingerprints (outside the identity page), socket paths, or internal IDs in the main interface; the
  Device ID is the only identifier people see.
- Interface strings go through the ARB catalogs (`en`, `zh-Hans`, `zh-Hant`, `ja`);
  `go tool mygo i18n check` must pass.
- Layout numbers and colors are named tokens, not literals scattered through views.

## Working with shared Go modules

Use the versions in `go.mod`. Import public packages from `github.com/YuanZhe-99/MyGo-UI` and
`github.com/YuanZhe-99/MyGo-Helper`. Read `doc/en-us/architecture.md` and `doc/en-us/functions/INDEX.md`
under each resolved module directory before extending a component. Keep the module cache read-only.

- **MyGo-UI**. Follow `internal/gui/shell.go` for `chrome.DesktopShell`, `settings.go` for `forms`,
  `tour.go` for `tour`, and `tray.go` for `tray`. Use `mobile`, `reactive`, and `theme` from the
  window that owns the viewer. Keep strings, marks, destinations, permissions, and session actions
  here. Release held input on the old target before rebinding both touchpads. Never replay it.
- **MyGo-Helper**. Follow `internal/localapi` for `localipc` and `storemove`, `internal/helper` for
  `service` and `fsutil`, `internal/engine/start_linux.go` for `sealedkey`, and `cmd/kyokai-svc/agent.go`
  for `sessionagent`. Keep request scopes, service identity, the native agent protocol, and the
  conditions for parking a store in Kyokai. Keep `internal/bundlesig` and `tools/sign` as adapters
  that supply Kyokai's file list and trust anchors. Never share another product's keys.

For a clean checkout run the following from the module root. To upgrade, first run
`go get github.com/YuanZhe-99/MyGo-UI@vX.Y.Z` or the equivalent for `MyGo-Helper` with the chosen
published tag and `GOWORK=off`, then `go mod tidy`. Review both manifest diffs:

```bash
export GOWORK=off GOFLAGS=
go mod download
go mod verify
go list -m -f '{{.Path}} {{.Version}} {{.Dir}} {{.Replace}}' github.com/YuanZhe-99/MyGo-UI github.com/YuanZhe-99/MyGo-Helper
go test -mod=readonly -count=1 ./internal/gui ./internal/localapi ./internal/helper ./internal/engine ./internal/bundlesig ./tools/sign
```

Fix reusable behavior in the library with a regression test. Keep adapters thin. Use an external
`go.work` only for local integration. With release authorization, publish the library on both remotes
and verify branch and tag CI before recording the dependency bump here. Require both replacements
to be `<nil>`, run [Verification](#verification), and exercise the real core on the affected platform.
Check Android bindings after mobile changes. Keep both MIT notices in `THIRD_PARTY_NOTICES.md`.

## Behavior contract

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
  hbbs/hbbr infrastructure.
- **Versioned boundaries.** The FFI (`kyokai_abi_version`), the local API, and the wire protocol are
  versioned; enums cross as names; changing a field's meaning bumps the version.
- **Never show stale data as current.**

## Upstream versions

Every change set keeps the upstreams current: the latest MyGo tag; EasyTier at the latest release of
the line Kyokai embeds (v2.7.x stable, pinned by commit; the moving `nightly` tag is never used); RustDesk's vendored code reviewed against its latest
release; the pinned `vcpkg` baseline and vendored `smoltcp` release; and the Rust toolchain in
`rust-toolchain.toml`. When `go run ./tools/deps check` reports an update, move it following
`doc/en-us/ci-cd.md`, re-run the EasyTier integration test when EasyTier moves, update the pinned
version tables in `doc/*/README.md`, and add a `version-history.md` line naming the versions at
release time. Record `"checked, unchanged"` too.

## Verification

For daily edits, reuse caches and start with a changed package, e.g. `go test -p 1 ./internal/ctl`.
Use `-count=1` for a deliberate fresh run. Keep Rust builds on CI for this workflow. The dev/test
profiles retain workspace line tables and omit dependency symbols. Avoid routine cache purges.
Own temporary paths through the last user and clean them on errors too. Check idle loops for
unchanged writes. The full CI and release checks below still apply.

```bash
gofmt -l cmd internal tools
go vet ./...
go test ./...
CGO_ENABLED=0 go test ./...
go tool mygo vet .
go tool mygo i18n check
go run ./tools/checkdocs
cargo fmt --manifest-path core/Cargo.toml --all --check
cargo clippy --manifest-path core/Cargo.toml --workspace --all-targets -- -D warnings
cargo test --manifest-path core/Cargo.toml --workspace
cargo deny --manifest-path core/Cargo.toml check
```

- Gated live tests (EasyTier against an official core) run only when their environment variables
  are set; secrets are set by the user in their own terminal, never committed.
- Run a real session when a change touches the engine, the local API, or a run mode. Inspect the
  native app (screenshots) when a change touches layout.
- Input and capture tests need two machines: one desktop feeds injected input back to itself.
- **Never claim "verified" without an actual run;** state clearly what ran and where, and keep
  platform capabilities and verification scope current in `doc/en-us/platform-notes.md`.
- Installing the privileged helper needs administrator rights: ask the user first, and uninstall it
  after testing unless told otherwise.

## Release, versioning, and git policy

### Version bumps and release sequence

The single product version lives in `internal/version/version.go` (`Version`); `mygo.json` must
match (a test enforces it). The Rust core receives the version from the binary that starts it.

For each completed MyApps milestone, increment the patch version by `0.0.1`; the user decides when
to release. Documentation-only changes do not bump the version or create tags.

For ordinary work, do not bump versions or tag until the user confirms the release version and
confirms pushing. When the user confirms:

1. Set the version in `internal/version/version.go` and `mygo.json`.
2. Re-check `git fetch` (`origin` and `github`) and `go run ./tools/deps check`, bring upstreams to
   their latest versions if needed, and re-run [Verification](#verification).
3. Commit, including the `doc/en-us/version-history.md` entry (and its `doc/zh-cn/` mirror).
4. Create an annotated tag `vX.Y.Z`.
5. Push **the commit first**, then the tag, to `origin` and `github`.

GitHub Actions release builds trigger on `v*` tag pushes to `github`. Signing keys and certificates
live only in GitHub secrets and the maintainer's offline copy.

### Agent co-author attribution

An agent that made a real, material contribution to a commit may add its own accurate
`Co-authored-by:` trailer. Attribution is strictly per commit: do not add an agent merely because
it reviewed, observed, or continued another agent's work, and never copy a trailer automatically
from an earlier commit. When multiple agents materially contributed to the same commit, include one
accurate trailer each. Use the agent's actual documented identity; never invent a provider, model,
name, or email. Approved examples are `Co-authored-by: Codex <noreply@openai.com>` and, for Claude
Code, `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` with the model name replaced by the
actual model that did the work.

### Remotes, secrets, and licensing

- `origin` → `<local_gitea_address>` (private Gitea)
- `github` → `git@github.com:YuanZhe-99/Kyokai.git` (public)

Determine the repository path from the runtime workspace; do not hardcode a machine-specific
absolute path anywhere in committed files.

- **Masking rule:** keep the `origin` URL written literally as `<local_gitea_address>` in every
  committed file and report. Never write the underlying host or port anywhere in the repo. The
  GitHub repository is public: committed files never name private repositories, machines, or where
  keys are kept.
- **Never commit:** secrets, signing keys or certificates, API keys, network secrets, `.dev/`,
  `build/`, `core/target/`, built files under `resources/<goos>-<goarch>/`, or machine-specific
  state.
- **Licensing:** Kyokai is licensed under **AGPL-3.0-only** (`LICENSE`). Code taken from
  Easytier-MyGo (GPL-3.0, same author) is relicensed under AGPL-3.0 here. Vendored RustDesk code
  keeps its notices; never copy code that carries no license grant (RustDesk's `hbb_common` and
  `hwcodec`). EasyTier is **LGPL-3.0** and ships with its license texts and source location. Keep
  all third-party notices (including MIT notices for `MyGo-UI` and `MyGo-Helper`) current in
  `THIRD_PARTY_NOTICES.md`.
