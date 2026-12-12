# Acceptance

The specification's mandatory test scenarios (§26) and its two-computer acceptance scenario (§27),
each with where it stands and the evidence. **Verified** means a real run, recorded in
[platform-notes.md](platform-notes.md); **Tested** means automated tests only; **In code** means
implemented and not yet run; **Open** means not done.

## Device identity

| Scenario | Status | Evidence |
|---|---|---|
| Device ID survives application restart | Verified (Windows) | platform notes: Secrets, App (ARM64 package) |
| Device ID survives EasyTier reconnection | Verified (Windows) | platform notes: Remote x64 VM (the session resumed after the node restarted) |
| Device ID unchanged when the network address changes | Verified (Windows) | platform notes: Listener rebinding; the ID derives from the device key only |
| Identity restored securely from backup | Verified (Windows) | platform notes: Identity backup; `a_backup_restores_the_same_identity_and_only_with_its_passphrase` |
| Cryptographic identity mismatch rejected | Tested | `a_changed_host_key_is_refused` |

## Authentication

| Scenario | Status | Evidence |
|---|---|---|
| Temporary password works | Verified (Windows) | platform notes: Sessions |
| Refreshing the temporary password invalidates the old one | Verified (Windows) | platform notes: Engine (`smoke.sh user` regenerates); the old record is replaced in memory |
| Permanent password works | Verified (Windows) | platform notes: Sessions |
| Temporary and permanent passwords independently enabled | Tested | the two OPAQUE slots; `connect_without_asking_and_the_accepted_passwords_decide_admission` |
| Invalid passwords rejected | Verified (Windows) | platform notes: Sessions; `refusals_are_named` |
| Repeated failures rate-limited | Tested | `an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff` |
| Trusted devices can be revoked | Tested | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## EasyTier networking

| Scenario | Status | Evidence |
|---|---|---|
| Two devices join a standard EasyTier network | Verified (Windows ↔ Windows) | platform notes: EasyTier in the engine, Remote x64 VM |
| Only standard EasyTier settings are needed | Verified | server address, network name and secret ([networking.md](networking.md)) |
| Device ID resolution without IP addresses | Verified | platform notes: Sessions, Remote x64 VM |
| No-TUN connectivity | Verified (Windows) | platform notes: S1 EasyTier spike, Firewall prompts |
| Dynamic addresses do not break identity | Verified (Windows) | platform notes: Listener rebinding |
| Network interruption handled cleanly | Verified (Windows) | platform notes: Remote x64 VM; `a_dropped_session_resumes_without_a_new_login` |
| Several networks joined at once, one Device ID | Verified (macOS, two engines on one Mac) | platform notes: 0.3.2; a session resumes through another joined network |

## Remote desktop

| Scenario | Status | Evidence |
|---|---|---|
| Remote screen viewing | Verified (Windows) | platform notes: The VM's real desktop, Screen video |
| Mouse control | Verified (Windows) | platform notes: The helper (a click on the UAC secure desktop) |
| Keyboard control | Verified (Windows) | platform notes: Typing into Windows 11 Notepad |
| Multi-monitor selection | Verified (Windows VM) | platform notes: Displays |
| DPI coordinate mapping | Tested | the input mapping tests over the virtual desktop; a mixed-DPI setup has not been tried |
| Disconnection releases resources | Tested | held keys and buttons released, capture and encoder dropped with the session |
| The picture returns after a dark display | Tested | platform notes: Encoders in the dark, No picture after a dark display, Session to a dark display (user mode on Windows; the helper modes and the Mac mini host pending) |

## Authorization and safety

| Scenario | Status | Evidence |
|---|---|---|
| Confirmations grant only requested permissions | Tested | `confirmations_grant_only_what_was_asked_and_flag_new_keys` |
| Revocation stops unauthorized access | Tested | `revoking_a_device_ends_its_sessions_and_its_resumes` |

## Application lifecycle

| Scenario | Status | Evidence |
|---|---|---|
| No automatic startup by default | Verified (Windows) | platform notes: App (ARM64 package) |
| No privileged service installed by default | Verified (Windows) | the helper installs only when asked, with one administrator prompt |
| Exit stops networking | Verified (Windows) | platform notes: App (killing the GUI ends the engine) |
| No permanent networking daemon remains | Verified (Windows) | platform notes: The helper (uninstall leaves nothing) |
| Configuration paths displayed | Verified (Windows) | About → Diagnostics (data and logs folders) |
| No window at a start in the tray | Tested | platform notes: White window at sign-in (the main window exists only while shown; a real sign-in pending) |

## Build and release

| Scenario | Status | Evidence |
|---|---|---|
| Each platform builds | Verified | local Windows ARM64 and x64; CI on macOS Apple silicon and Intel |
| Rust native libraries load | Verified | ABI smoke test on Windows and macOS CI |
| GUI works with the packaged core | Verified (Windows) | platform notes: App (ARM64 and x64 packages) |
| CI artifacts are real packages | Verified (Windows x64) | platform notes: Remote x64 VM (the CI installer) |
| Release checksums match | Verified (0.1.0) | the downloaded `Kyokai.Setup.0.1.0.arm64.exe` matches `SHA256SUMS.txt`; 0.1.0 lists the installers under their names with spaces, later releases under the names GitHub serves |
| Missing signing reported | Verified | unsigned builds are labelled; the helper refuses unsigned updates without a prompt |
| README acknowledgements | Done | README, Acknowledgements |
| Third-party obligations | Done | [third-party.md](third-party.md), `THIRD_PARTY_NOTICES.md`, `RUST_LICENSES.txt` |

## Two-computer acceptance (§27)

| Step | Status | Evidence |
|---|---|---|
| 1 Network setup on a standard server | Verified (Windows ↔ Windows VM) | platform notes: Remote x64 VM |
| 2 B shows its Device ID and a password | Verified | Home |
| 3 A connects by Device ID and password, no IP address | Verified | platform notes: Remote x64 VM |
| 4 Remote desktop control | Verified | platform notes: The VM's real desktop |
| 5 Exit ends sessions and networking, releases resources | Verified (Windows) | platform notes: App |

macOS: capture, input and the helper ran on one Mac ([platform-notes.md](platform-notes.md),
"macOS"); the list waits for the rest of the Mac pass.
