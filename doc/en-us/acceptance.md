# Acceptance

Product acceptance criteria and verification scenarios for Kyokai. Every criterion below is protected either by automated regression tests run in CI (`go test ./...`, `cargo test --workspace`, `scripts/smoke.sh`) or by explicit live / two-computer checks ([development.md](development.md), [platform-notes.md](platform-notes.md)).

## Device identity

| Scenario | Contract | Verification |
|---|---|---|
| Persistent Device ID across restarts and run modes | Primary `4x4` Device ID (`16` hex characters) derives deterministically from the OS installation fingerprint (or Android `MyGoIdentityProvider` consensus) identically across restarts and user/helper run modes, while Ed25519 + ML-DSA-65 cryptographic keys persist in `secrets.bin` protected by the OS credential store. | `scripts/smoke.sh user`, `TestCoreUpgrade`, `store::tests`, `MyGo-Network/nodeid` tests |
| Persistent Device ID across network changes | Changing EasyTier networks, App Network Assistant connections, virtual IPs, or direct listener addresses never alters the `4x4` Device ID or legacy 9-digit compatibility ID. | `net::tests`, `session::tests` |
| Legacy 9-digit compatibility & automatic in-place promotion | Dual-signed `mygo_node_id` in `host_hello` / `client_hello` preserves full interoperability with legacy 9-digit callers and atomically promotes saved 9-digit `known_hosts`, credentials, and `gui.json` preferences to `16`-hex `NodeID` without splitting TOFU pins. | `session::tests`, `access::tests`, `internal/gui` prefs promotion tests |
| Encrypted identity backup and restore | `identity.export` / `identity.import` restores Ed25519 + ML-DSA-65 keys, OPAQUE permanent record, trusted devices, and known hosts strictly with the correct passphrase (≥ 10 chars). | `backup::tests::a_backup_restores_the_same_identity_and_only_with_its_passphrase` |
| Cryptographic identity mismatch refusal | A host presenting a changed Ed25519 or ML-DSA-65 key (or stripping ML-DSA-65 after pinning) is refused before login. | `session::tests::a_changed_host_key_is_refused`, `session::hardening_tests` |

## Authentication and access control

| Scenario | Contract | Verification |
|---|---|---|
| Independent password slots | Temporary (memory-only, rotated on start and demand) and permanent (stored as OPAQUE record) passwords can be enabled in any combination (`temporary`, `permanent`, `both`, `none`) without revealing unset slots. | `auth::tests`, `session::tests::connect_without_asking_and_the_accepted_passwords_decide_admission`, `scripts/smoke.sh user` |
| ML-DSA-65 sign-in keys | Authorized `kyokai-mldsa65` keys authenticate without passwords, bind proofs to the channel handshake hash, and invalidate resume tokens immediately on disable/removal; new Ed25519 keys are refused. | `keys::tests`, `session::hardening_tests::mldsa65_login_keys_authenticate_kyokai_sessions` |
| Independent permissions & host confirmation | Network membership grants zero permissions; confirmations grant strictly the subset approved by the host user and flag unpinned/changed keys. | `session::tests::confirmations_grant_only_what_was_asked_and_flag_new_keys` |
| Rate limiting and revocation | Repeated failed logins block per source address and device key (5 in 10 min → 10 min block) with global backoff sparing pinned keys; revoking a trusted device terminates live sessions and voids resume tokens immediately. | `session::tests::an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff`, `session::tests::revoking_a_device_ends_its_sessions_and_its_resumes` |
| Post-quantum policy & Protected mode | Enabling `require_pq` rejects classical-only peers in both directions; Protected mode locks outgoing connections and settings behind the permanent password while keeping host confirmations and Disconnect usable. | `session::hardening_tests`, `internal/engine` protected-mode tests |

## Networking and multi-route recovery

| Scenario | Contract | Verification |
|---|---|---|
| Assistant and listener lifecycle | On multi-interface hosts, TCP port conflicts reserve a common replacement port across required interfaces before replacing working sockets, UDP bind failures narrow advertised Assistant protocols to TCP-only, empty protocol sets withdraw service registration, and recovery restores full registration; delayed syncs across suspension and core replacement honor core generations and revisions, departed profiles never restart after debounce, and disconnected Assistant paths carry zero traffic during the 3-second arbitration debounce. | `internal/engine`, `net::tests`, multi-interface host |
| Standard EasyTier networks without TUN | Devices join up to 8 standard EasyTier networks simultaneously with no TUN adapter and no admin rights; connecting by `4x4` Device ID or legacy 9-digit ID resolves routes without manual IP entry. | `net::tests`, `threenode` (`--ignored`) |
| Direct address & multi-route ranking | Controllers connect by IP/domain (filtering proxy TUNs, Fake-IPs, cellular CGNAT, and `100.100.100.2` Fusion sentinels and resolving MagicDNS names), rank Assistant, standalone EasyTier, and saved addresses under **Auto**, and reject wrong devices without overwriting pinned keys. | `net::route_tests`, `MyGo-Network/netaddr` tests |
| Discovery and route scope | Dialing a Device ID with empty discovery lists and LAN-only reachability resolves over direct transport without synthesizing a selectable built-in mesh path; network scope distinguishes identical overlay addresses across shared and delegated networks and skips candidates when a required SOCKS5 proxy is unavailable; legacy 9-digit candidate probing continues collecting matches after an early failure, and out-of-order probe completions never allow older batches to overwrite newer route samples. | `internal/gui`, `internal/engine`, `net::tests`, two devices |
| Visibility and Android lifecycle | Visible surface tracking aggregates the main window, detached viewers, and open tray flyout—suppressing watch/probe demand only when all surfaces hide, lock, or suspend while keeping host admission policy intact; on Android, Binder opens cancelled before reply close late file descriptors cleanly, denied or unconfirmed foreground-service promotions retry with bounded backoff using a new generation while preserving session titles, and closing the final session releases all descriptors, foreground notifications, and wake locks. | `internal/localapi`, `internal/gui`, `internal/androidhost`, desktop and Android devices |
| Failover and path migration | Dropped or silent connections (including video-only stream drops on QUIC/KCP and delayed TCP control replies) resume automatically within 60 s across relays or sibling networks without replaying input; healthy `move` sessions migrate when a clearly better route appears. | `session::tests::a_dropped_session_resumes_without_a_new_login`, `threenode`, `desktop_recovery_after_direct_cut` (`--ignored`) |

## Remote desktop and live viewer playback

| Scenario | Contract | Verification |
|---|---|---|
| Hardware & software capture/encode/decode | Hosts capture displays (DXGI/GDI, ScreenCaptureKit, X11 MIT-SHM, Wayland PipeWire), select mutual hardware or software codecs (H.264, HEVC, VP9, AV1, VP8, 4:4:4), and recover automatically from dark displays or runtime hardware encoder failures. | `video::tests`, `soft::tests`, `mf::tests`, `vt::tests`, `va::tests`, `ff::tests`, live two-machine desktop run |
| Continuous-backlog viewer updates ([live-viewer-playback](gui.md#live-viewer-playback)) | Under continuous 1-frame backlog on both single-display and multi-display viewers, reference frames decode in order while visible bitmap updates still commit regularly without freezing, coalescing main-thread frame posts and preserving visible NV12 planes across stream switches. | `TestViewerContinuousBacklog` (extended with `KYOKAI_TEST_LONG_SESSION=1`), `TestViewerFramePosts`, `TestViewerStreamChangeKeepsVisiblePlanes`, `TestViewerPacketReuseAfterBurst` |
| Control back-pressure, reconnects, and Android decoder tolerance | Restoring a hidden tab or enlarging a picture retries quality/refresh under full queues without dropping queued input; reconnecting drains old deferred input and resets error-recovery timing; transient empty Android MediaCodec outputs do not trigger premature software fallback. | `TestViewerRestoreAfterBackpressure`, `TestViewerRefreshKeepsReferences`, `TestViewerReconnectDrainsInput`, `TestViewerMediaReconnect`, `TestAndroidDecoderStartup` |
| Multi-display, DPI mapping, and Virtual Retina | Multi-monitor selection, combined multi-display canvases, Display Profiles, cross-pane dragging, coordinate scaling, and macOS `CGVirtualDisplay` Virtual Retina modes work accurately and release resources on disconnect. | `input::tests`, `display_mode::tests`, `TestMultiDisplayLayoutEngine`, `TestDesktopMultiDisplayViewAndInput`, `TestViewerRetinaScale`, `TestDisplayProfileAddButtonClickAndEditorDrag` |
| Input liveness and no replay | Stalled reverse control paths pause input even while inbound video continues; held keys/buttons reconcile on recovery without replaying stale presses/text. | `session::tests`, `input::tests`, live two-machine input run |

## Clipboard and files

| Scenario | Contract | Verification |
|---|---|---|
| Ordered clipboard & focus lifetime | Clipboard text, images, and file offers share an ordered bulk stream behind urgent input/video; focus changes, reconnects, and disabling sharing cancel pending reads/writes/file transfers cleanly; sensitive temporary passwords and private keys require engine `clipboard.mine` confirmation. | `session::tests`, `clipboard::tests`, `TestClipboardTypingLateRead`, `TestClipboardTypingOrder`, `TestClipboardHistorySameConnection`, `TestClipboardSlowScreenPoll`, `TestClipboardMobileReadGate`, `TestAndroidClipboardRequestLimit`, `ClipImageReaderTest` |
| Safe clipboard file transfer | Receiver validates all relative paths and 1,000-item / 1 GiB ceilings before writing inside an isolated per-session folder deleted on disconnect; helper file I/O never runs as `root` or un-impersonated `SYSTEM`. | `files::tests` |

## Remote services and NanoKVM USB

| Scenario | Contract | Verification |
|---|---|---|
| Loopback service tunnels | SSH (+ SFTP/SCP files), RDP (NLA enforcement, `kyokai_core` / `AMediaCodec` H.264), and VNC / Apple Screen Sharing (`RFB 003.889`, verified macOS UDP media) operate strictly over opt-in encrypted tunnels and drain/cancel cleanly on close. | `tunnel::tests`, `internal/rdp`, `internal/rfb`, `internal/remotedesk`, `internal/gui` SSH/SFTP tests |
| NanoKVM USB | Discovers capture card + CH340 serial pairs, supports local Take over and remote `use-nanokvm` sessions, encoded or Raw MJPEG streaming, and HID keyboard/mouse forwarding. | `kvm::tests`, `live_nanokvm_session` (`KYOKAI_TEST_NANOKVM=1`) |

## Application lifecycle, run modes, and mobile controller

| Scenario | Contract | Verification |
|---|---|---|
| Default posture & clean exit | No autostart, no privileged service, no TUN, and no unattended access by default; quitting the GUI stops the user engine and releases all sessions and resources. | `scripts/smoke.sh user`, `TestDecideClose` |
| Privileged helper & store migration | Run-mode switching verifies opposite modes, matching builds, durable `os-store`, Device ID, and public key fingerprint before parking/clearing the source; signed updates verify signatures once before staging; self-disable requires consecutive verified missing-app checks. | `internal/localapi` `MoveStore` tests, `internal/helper` update/self-disable tests, `internal/engine` handoff tests (`TestNativeStoreRoundTrip`, `TestNativeClearFailure`), live elevated helper install/uninstall |
| Desktop settings | Caption buttons keep their positions across the overlay. Outside clicks preserve drafts. A narrow directory retains search for session settings and former names. | `TestSettingsCaptionPositions`, `TestCompactSettingsDirectory`, `TestSessionSettingsSearch` |
| Mobile controller input & adaptive UI | Picture retargeting, rotation, modal overlays, and RDP/VNC reconnects release held keys/buttons on the old target without replaying on the new one; floating dock, navigation rail, predictive Back, Foldable Laptop Mode, and background power-saving work across screen sizes and locales. | `TestMobileSplitHinge`, `TestSessionNoticeMetadata`, `TestMobileCompactSettingsDrilldownAndSessionOrder`, `TestMobileServiceReconnect`, `TestMobileInputLifetime`, `TestTouchpadRetarget`, `TestMobileDeferredInput`, `TestMobileKeyboardMutualExclusionAndOverlayTouchBlock`, `TestMobileModalAndWideBack`, `TestMobilePredictiveBack`, `TestMobileBackgroundPowerSavingDefault`, `TestMobileTaskRemovedStopsEngineAndSessions` |

## Build and release

| Scenario | Contract | Verification |
|---|---|---|
| Cross-platform packages & native cores | Desktop packages (Windows x64/ARM64, macOS arm64/x64, Linux x64/arm64) and 16 KB-aligned Android arm64 APK build cleanly, pass ABI verification, match `SHA256SUMS.txt`, and ship `LICENSE`, `THIRD_PARTY_NOTICES.md`, and `RUST_LICENSES.txt`. | `ci.yml`, `release.yml`, `TestRealLibrary`, `TestManifestMatches`, `zipalign -c -P 16 4` |

## End-to-end two-computer acceptance

Because input injection and screen capture on a single desktop feed injected events back to the same machine, end-to-end remote desktop acceptance requires two computers (A as controller, B as host):

1. Both A and B share a network via **EasyTier MyGo App Network Assistant** or join a standard EasyTier network (or B enables **Accept connections by address**).
2. B displays its persistent Device ID and temporary (or permanent) password.
3. A connects to B using B's Device ID and password (no manual IP configuration required) and verifies hybrid post-quantum encryption.
4. A views B's screen, operates mouse and keyboard (including shortcuts and clipboard sync), and optionally opens an SSH/RDP/VNC tunnel.
5. Closing the session or quitting Kyokai cleanly terminates sessions, stops networking (in user mode), and releases capture, encoder, and input hooks on both devices.
