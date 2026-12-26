use super::tests::{device, session};
use super::*;
use tokio::io::duplex;

/// Which way a fake host (a network member whose key derives the
/// dialed Device ID, but who knows no password) answers a login.
#[derive(Clone, Copy)]
enum Fake {
    /// An accepting verdict at once, as frame 4.
    AtOnce,
    /// A challenge that opens with no password, then an acceptance.
    Garbage,
    /// A real challenge from the host's slots, then an acceptance that
    /// grants more than was asked for.
    Real,
}

/// Answers one controller as `host` would, but accepts whatever comes
/// (`Fake`), granting more than any controller asks for.
async fn fake_host(host: Arc<Ctx>, mut stream: DuplexStream, mode: Fake) {
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let frame = read_frame(&mut stream).await.unwrap();
    hs.read_message(&frame, &mut buf).unwrap();
    let hello = HostHello {
        protocol: PROTOCOL,
        version: "1.0.0".into(),
        source: SOURCE_URL.into(),
        device_key: STANDARD.encode(host.identity.public_key()),
        signature: sign_static(&host.identity, &my_static),
        features: our_features(),
        name: None,
        pq_kem: None,
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: None,
        mygo_node_id_sig: None,
        mygo_node_id_pq_sig: None,
    };
    let n = hs
        .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
        .unwrap();
    write_frame(&mut stream, &buf[..n]).await.unwrap();
    let frame = read_frame(&mut stream).await.unwrap();
    let n = hs.read_message(&frame, &mut buf).unwrap();
    let client: ClientHello = serde_json::from_slice(&buf[..n]).unwrap();
    let context = hs.get_handshake_hash().to_vec();
    let mut ch = Channel {
        stream,
        noise: Transport::Classical(hs.into_transport_mode().unwrap()),
        buf,
    };
    let challenge = match mode {
        Fake::AtOnce => None,
        Fake::Garbage => Some(Challenge {
            responses: [STANDARD.encode([7u8; 64]), STANDARD.encode([7u8; 64])],
        }),
        Fake::Real => {
            let (responses, _) = host
                .access
                .slots
                .lock()
                .unwrap()
                .respond(
                    client.requests.as_ref().unwrap(),
                    &host.identity.public_key(),
                    &context,
                )
                .unwrap();
            Some(Challenge { responses })
        }
    };
    if let Some(c) = challenge {
        ch.send(&c).await.unwrap();
        let _: Login = ch.recv().await.unwrap();
    }
    ch.send(&Verdict {
        accepted: true,
        granted: vec![Permission::ViewScreen, Permission::ControlInput],
        reason: None,
        resume: None,
        about: None,
        via: Some(Via::Password),
        key: None,
        media_key: None,
        direct_endpoints: None,
    })
    .await
    .unwrap();
    // Stays until the controller leaves.
    while ch.recv::<Value>().await.is_ok() {}
}

#[test]
fn a_controller_with_a_password_takes_only_a_verdict_the_password_proved() {
    // (asks without a password, host proved, host pinned) -> takes it.
    // Offered keys are no reason: they go to an unpinned host only
    // without a password, and prove nothing about the host.
    let cases = [
        ((false, false, false), false),
        ((false, true, false), true),
        ((false, false, true), true),
        ((true, false, false), true),
    ];
    for ((asks, proved, pinned), want) in cases {
        assert_eq!(
            takes_verdict(asks, proved, pinned),
            want,
            "{asks} {proved} {pinned}"
        );
    }
}

/// Regression (X11): whether queued input may reach Kyokai's windows
/// was decided when it was queued; the gate the injector's thread asks
/// reads the state each time.
#[test]
fn the_kyokai_gate_reads_the_state_when_asked() {
    let host = device("1.0.0");
    let gate = kyokai_gate(host.access.clone());
    assert_eq!(
        gate(),
        kyokai_reachable(crate::input::kyokai_input(), &host.access)
    );
    assert!(kyokai_reachable(true, &host.access));
    let _asked = host
        .access
        .ask(
            "key-B",
            "100000002",
            None,
            vec![Permission::ViewScreen],
            &About::default(),
            false,
            None,
            None,
        )
        .unwrap();
    assert!(!kyokai_reachable(true, &host.access));
    assert!(!gate(), "a connection request appeared after it was made");
}

/// Regression: a host that accepted at once, or after a response the
/// password did not open, was taken, pinned and operated: anyone whose
/// key derives the Device ID could pose as a host not yet pinned. Also
/// when the controller holds a sign-in key: it was offered, and the
/// impostor's verdict taken "via key".
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_host_that_did_not_prove_the_password_is_not_taken() {
    let modes = [Fake::AtOnce, Fake::Garbage];
    for (mode, keyed) in modes.iter().flat_map(|&m| [(m, false), (m, true)]) {
        let impostor = device("1.0.0");
        let controller = device("1.0.1");
        if keyed {
            super::login_tests::pair(&impostor, &controller, [21; 32], "laptop");
        }
        let dialed = impostor.identity.device_id();
        let (a, b) = duplex(1 << 16);
        tokio::spawn(fake_host(impostor.clone(), b, mode));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let outcome = tokio::time::timeout(
            Duration::from_secs(20),
            connect(
                controller.clone(),
                id,
                stop,
                a,
                dialed.clone(),
                zeroize::Zeroizing::new("k7mq2xpa".into()),
                vec![Permission::ViewScreen],
                None,
            ),
        )
        .await
        .unwrap();
        assert!(matches!(outcome, Outcome::WrongDevice), "keyed {keyed}");
        assert_eq!(controller.access.known_host(&dialed), None, "not pinned");
    }
}

/// Regression: the controller took whatever the verdict granted, even
/// permissions it never asked for.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_controller_holds_no_more_than_it_asked_for() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let (a, b) = duplex(1 << 16);
    tokio::spawn(fake_host(host.clone(), b, Fake::Real));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let stopper = stop.clone();
    let running = tokio::spawn(async move {
        connect(
            c,
            id,
            stopper,
            a,
            dialed,
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    let mut s = session(&controller, id);
    for _ in 0..500 {
        if s["state"] != "connecting" && s["state"] != "confirming" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
        s = session(&controller, id);
    }
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    stop.notify_one();
    let _ = running.await;
}

/// Regression: a controller that learned from the challenge that its
/// guess was wrong, and left (or let the step run out), was never
/// counted, so guessing went around every rate limit.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn leaving_after_the_challenge_counts_as_a_failed_login() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    for _ in 0..crate::access::FAILS_PER_ADDRESS {
        let (c_end, mut relay_c) = duplex(1 << 16);
        let (mut relay_h, h_end) = duplex(1 << 16);
        let served = tokio::spawn(serve(host.clone(), h_end, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                c_end,
                d,
                zeroize::Zeroizing::new("wrong-guess".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        // Frames 1 to 3 pass; the challenge (frame 4) reaches the
        // relay, which then leaves.
        for to_host in [true, false, true] {
            let (from_side, to_side) = if to_host {
                (&mut relay_c, &mut relay_h)
            } else {
                (&mut relay_h, &mut relay_c)
            };
            let f = read_frame(from_side).await.unwrap();
            write_frame(to_side, &f).await.unwrap();
        }
        let _challenge = read_frame(&mut relay_h).await.unwrap();
        drop((relay_c, relay_h));
        tokio::time::timeout(Duration::from_secs(20), served)
            .await
            .unwrap()
            .unwrap();
    }
    assert_eq!(
        host.access.admit(from, "", false),
        Err(Refusal::RateLimited),
        "every guess counted"
    );
}

/// Regression: a challenge the host could not send counted as a failed
/// login, though the controller learned nothing: a flaky link got a
/// legitimate address blocked.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_challenge_that_was_not_sent_counts_for_nothing() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let from = Source {
        network: 1,
        ip: "10.126.126.3".parse().unwrap(),
    };
    for _ in 0..crate::access::FAILS_PER_ADDRESS {
        let (c_end, mut relay_c) = duplex(1 << 16);
        let (mut relay_h, h_end) = duplex(1 << 16);
        let served = tokio::spawn(serve(host.clone(), h_end, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        let c = controller.clone();
        let d = dialed.clone();
        tokio::spawn(async move {
            connect(
                c,
                id,
                stop,
                c_end,
                d,
                zeroize::Zeroizing::new("wrong-guess".into()),
                vec![Permission::ViewScreen],
                None,
            )
            .await
        });
        // Frames 1 to 3 pass; the link breaks before the challenge.
        for to_host in [true, false, true] {
            let (from_side, to_side) = if to_host {
                (&mut relay_c, &mut relay_h)
            } else {
                (&mut relay_h, &mut relay_c)
            };
            let f = read_frame(from_side).await.unwrap();
            write_frame(to_side, &f).await.unwrap();
        }
        drop((relay_c, relay_h));
        tokio::time::timeout(Duration::from_secs(20), served)
            .await
            .unwrap()
            .unwrap();
    }
    assert_eq!(
        host.access.admit(from, "", false),
        Ok(()),
        "nothing counted"
    );
}

/// Regression: the host's Disconnect left the controller's resume
/// token valid, and a resume skips the password and every question.
#[test]
fn a_session_the_host_closed_cannot_be_resumed() {
    use crate::access::{GrantOrigin, ResumeKind};
    let ctx = device("1.0.0");
    let (closed, _) = ctx.sessions.open(Role::Host, "100000002");
    let t = ctx
        .access
        .issue_resume(
            "key-A",
            None,
            ResumeKind::Desktop,
            &[Permission::ViewScreen],
            GrantOrigin::Confirmation,
            closed,
        )
        .unwrap();
    ctx.sessions.close(closed).unwrap();
    assert!(ctx.sessions.closing(closed), "refused before it has ended");
    // Even if the closing connection then breaks.
    end_host(&ctx, closed, Some(Failure::Broken));
    assert_eq!(
        ctx.access
            .take_resume(&t, "key-A", None, ResumeKind::Desktop),
        None
    );
    // A connection that only dropped stays resumable.
    let (dropped, _) = ctx.sessions.open(Role::Host, "100000002");
    let t = ctx
        .access
        .issue_resume(
            "key-A",
            None,
            ResumeKind::Desktop,
            &[Permission::ViewScreen],
            GrantOrigin::Confirmation,
            dropped,
        )
        .unwrap();
    end_host(&ctx, dropped, Some(Failure::Broken));
    assert!(
        ctx.access
            .take_resume(&t, "key-A", None, ResumeKind::Desktop)
            .is_some()
    );
    // A goodbye leaves nothing to resume.
    let (bye, _) = ctx.sessions.open(Role::Host, "100000002");
    let t = ctx
        .access
        .issue_resume(
            "key-A",
            None,
            ResumeKind::Desktop,
            &[Permission::ViewScreen],
            GrantOrigin::Confirmation,
            bye,
        )
        .unwrap();
    end_host(&ctx, bye, None);
    assert_eq!(
        ctx.access
            .take_resume(&t, "key-A", None, ResumeKind::Desktop),
        None
    );
}

/// Regression: each of a peer's pings was answered into a queue with no
/// bound; a peer that never read let it fill memory. Then a bound of
/// 1024 plaintexts, one per frame acknowledgement or input event, broke
/// a healthy session after a write stall of about 5 s.
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
#[tokio::test]
async fn the_urgent_queue_coalesces_and_is_bounded_by_bytes() {
    let (a, mut peer) = local_channels().unwrap();
    let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
    // The writer has not run yet (one thread, no await): nothing leaves.
    // A minute of video at 60 frames a second, pointer moves alike, and
    // a flood of pings take one place each.
    for frame in 0..3600 {
        out.once(&out.pong, &Message::Pong).unwrap();
        out.once(&out.echo, &Message::TestDelay { reply: true })
            .unwrap();
        out.latest(
            &out.received,
            &Message::Received {
                frame,
                stream: None,
            },
        )
        .unwrap();
        let x = frame as f32 / 3600.0;
        out.latest(
            &out.cursor,
            &Message::Cursor {
                x,
                y: x,
                visible: true,
                display: None,
            },
        )
        .unwrap();
    }
    assert_eq!(out.urgent_bytes.load(Ordering::Relaxed), 0);
    // STEP_TIMEOUT of input at 250 events a second and sound at 50
    // packets a second fit.
    let secs = STEP_TIMEOUT.as_secs() as usize;
    let event = json!({"kind": "pointer", "action": "move", "x": 0.5, "y": 0.5});
    for _ in 0..secs * 250 {
        out.json(&Message::Input {
            event: event.clone(),
        })
        .unwrap();
    }
    for _ in 0..secs * 50 {
        out.plain(sound_packet(&[0; 400])).unwrap();
    }
    // A peer that floods on purpose meets the bound.
    let mut sent = 0;
    while out.plain(vec![0; 4096]).is_ok() {
        sent += 1;
        assert!(sent <= URGENT_BYTES / 4096, "the queue has a bound");
    }
    assert!(sent > 0);
    assert!(out.urgent_bytes.load(Ordering::Relaxed) <= URGENT_BYTES);
    // The writer sends each coalesced kind once, the newest.
    let mut plain = vec![0u8; MAX_FRAME];
    let mut got = Vec::new();
    for _ in 0..4 {
        let frame = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&frame, &mut plain).unwrap();
        got.push(serde_json::from_slice::<Value>(&plain[..n]).unwrap());
    }
    assert_eq!(got[0]["type"], "pong", "{got:?}");
    assert_eq!(got[2]["type"], "received", "{got:?}");
    assert_eq!(got[2]["frame"], 3599, "the newest acknowledgement");
    assert_eq!(got[3]["type"], "cursor", "{got:?}");
    let next = read_frame(&mut peer.stream).await.unwrap();
    let n = peer.noise.read_message(&next, &mut plain).unwrap();
    let input: Value = serde_json::from_slice(&plain[..n]).unwrap();
    assert_eq!(
        input["type"], "input",
        "nothing more of the coalesced kinds"
    );
}

/// Regression: the peer's `why` (up to 4 MiB) went into the host's log
/// as it came.
#[test]
fn only_known_reasons_for_no_picture_reach_the_log() {
    for (why, logged) in [
        ("waiting", "waiting"),
        ("decode-error", "decode-error"),
        ("stale", "stale"),
        ("", "other"),
        ("x\ninjected log line", "other"),
    ] {
        assert_eq!(picture_why(why), logged);
    }
}

/// `wait` returns as soon as the session connects (regression: it
/// looked every 50 ms).
#[test]
fn waiting_for_a_session_wakes_when_it_changes() {
    let sessions = Arc::new(Sessions::default());
    let (id, _) = sessions.open(Role::Controller, "100000002");
    let s = sessions.clone();
    let t = std::thread::spawn(move || {
        std::thread::sleep(Duration::from_millis(100));
        s.update(id, |e| e.state = State::Connected);
    });
    let started = Instant::now();
    let got = sessions.wait(id, Duration::from_secs(30));
    assert_eq!(got["state"], "connected");
    assert!(started.elapsed() < Duration::from_secs(10));
    t.join().unwrap();
    // Ran out: as it then is.
    let (other, _) = sessions.open(Role::Controller, "100000003");
    let got = sessions.wait(other, Duration::from_millis(50));
    assert_eq!(got["state"], "connecting");
}

/// A session shares clipboard files only where this process may act on
/// them (`files::available`: never as root on macOS or Linux).
#[test]
fn files_are_shared_only_where_they_are_available() {
    let ctx = device("1.0.0");
    let s = shared(&ctx, &[Permission::Clipboard, Permission::Files]).unwrap();
    assert!(s.text);
    assert_eq!(s.files, crate::files::available());
}

/// The length and the frame leave in one write, and read back whole.
#[tokio::test]
async fn a_frame_is_written_in_one_piece() {
    let (mut a, mut b) = duplex(1 << 16);
    write_frame(&mut a, b"hello").await.unwrap();
    let mut buf = vec![0u8; 2 + 5];
    buf[2..].copy_from_slice(b"world");
    write_sealed(&mut a, &mut buf, 5).await.unwrap();
    assert_eq!(read_frame(&mut b).await.unwrap(), b"hello");
    assert_eq!(read_frame(&mut b).await.unwrap(), b"world");
}

/// Two current peers negotiate hybrid ML-KEM-1024 transport and ML-DSA-65
/// dual identity authentication, pin each other's post-quantum keys, and
/// support ML-DSA-65 sign-in keys end to end.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn hybrid_pq_session_negotiates_mlkem1024_and_pins_mldsa65() {
    use super::tests::attempt_with;
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("pqpass99", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "pqpass99",
        None,
        vec![Permission::ViewScreen],
    )
    .await;
    let cs = session(&controller, id);
    assert_eq!(cs["state"], "connected", "{cs}");
    assert_eq!(cs["pq"], true, "controller negotiated ML-KEM-1024");
    assert_eq!(
        cs["pq_identity"], true,
        "controller verified host ML-DSA-65"
    );
    let hs_list = host.sessions.list();
    let hs = hs_list
        .as_array()
        .unwrap()
        .iter()
        .find(|s| s["role"] == "host" && s["state"] == "connected")
        .expect("host session");
    assert_eq!(hs["pq"], true, "host negotiated ML-KEM-1024");
    assert_eq!(
        hs["pq_identity"], true,
        "host verified controller ML-DSA-65"
    );
    let known = controller.access.known(&dialed).expect("known host");
    assert_eq!(
        known.pq_key.as_deref(),
        Some(STANDARD.encode(host.identity.pq_public_key()).as_str())
    );
    let ctrl_ed = STANDARD.encode(controller.identity.public_key());
    let trusted = host.access.trusted();
    assert_eq!(
        trusted.get(&ctrl_ed).and_then(|t| t.pq_key.as_deref()),
        Some(
            STANDARD
                .encode(controller.identity.pq_public_key())
                .as_str()
        )
    );
    let _ = controller.sessions.close(id);
    // ML-DSA-65 sign-in key admits over a hybrid PQ session without a password.
    let added = crate::keys::add_login(
        controller.access.secrets(),
        "pq-key",
        &STANDARD.encode([0x55u8; 32]),
        Some(crate::keys::KeyType::MlDsa65),
    )
    .unwrap();
    crate::keys::add_authorized(
        host.access.secrets(),
        "pq-key",
        added["public"].as_str().unwrap(),
    )
    .unwrap();
    let id2 = attempt_with(
        &host,
        &controller,
        &dialed,
        "",
        None,
        vec![Permission::ViewScreen],
    )
    .await;
    let cs2 = session(&controller, id2);
    assert_eq!(cs2["state"], "connected", "{cs2}");
    assert_eq!(cs2["pq"], true);
    assert_eq!(
        controller.access.saved(&dialed).key.as_deref(),
        added["id"].as_str()
    );
    let _ = controller.sessions.close(id2);
}

/// `require_pq` refuses classical-only peers on both controller and host;
/// when off, a classical host still connects with `pq == false`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn require_pq_refuses_classical_peer_on_both_sides() {
    // 1. Controller with require_pq = true dialing a classical host (no pq-kem).
    let host = device("0.8.3");
    let controller = device("0.8.4");
    controller.access.set_require_pq(true).unwrap();
    let dialed = host.identity.device_id();
    let (a, mut b) = duplex(1 << 16);
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let dialed_c = dialed.clone();
    let dialing = tokio::spawn(async move {
        connect(
            c,
            id,
            stop,
            a,
            dialed_c,
            zeroize::Zeroizing::new("pw".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let f = read_frame(&mut b).await.unwrap();
    hs.read_message(&f, &mut buf).unwrap();
    let legacy_hello = HostHello {
        protocol: PROTOCOL,
        version: "0.8.3".into(),
        source: SOURCE_URL.into(),
        device_key: STANDARD.encode(host.identity.public_key()),
        signature: sign_static(&host.identity, &my_static),
        features: vec![feature::KEY_LOGIN.into()],
        name: None,
        pq_kem: None,
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: None,
        mygo_node_id_sig: None,
        mygo_node_id_pq_sig: None,
    };
    let n = hs
        .write_message(&serde_json::to_vec(&legacy_hello).unwrap(), &mut buf)
        .unwrap();
    write_frame(&mut b, &buf[..n]).await.unwrap();
    assert!(matches!(dialing.await.unwrap(), Outcome::Done));
    assert!(read_frame(&mut b).await.is_err(), "no frame 3 sent");
    assert_eq!(session(&controller, id)["failure"], "pq-required");

    // 2. Host with require_pq = true receiving a classical controller (plain frame 3).
    let pq_host = device("0.8.4");
    pq_host.access.set_require_pq(true).unwrap();
    let legacy_ctrl = device("0.8.3");
    let (mut a, b) = duplex(1 << 16);
    let h = pq_host.clone();
    let serving = tokio::spawn(async move {
        serve(
            h,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let (mut chs, cstatic) = noise(true).unwrap();
    let mut cbuf = vec![0u8; MAX_FRAME];
    let n = chs.write_message(&[], &mut cbuf).unwrap();
    write_frame(&mut a, &cbuf[..n]).await.unwrap();
    let f2 = read_frame(&mut a).await.unwrap();
    let n = chs.read_message(&f2, &mut cbuf).unwrap();
    let _: HostHello = serde_json::from_slice(&cbuf[..n]).unwrap();
    // Send a plain classical ClientHello without pq_kem/pq_sealed.
    let legacy_client = ClientHello {
        protocol: PROTOCOL,
        version: "0.8.3".into(),
        device_key: STANDARD.encode(legacy_ctrl.identity.public_key()),
        signature: sign_static(&legacy_ctrl.identity, &cstatic),
        want: vec![Permission::ViewScreen].into(),
        requests: None,
        about: None,
        resume: None,
        features: vec![],
        keys: vec![],
        tunnel: None,
        watch: false,
        nanokvm: false,
        moves: false,
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: None,
        mygo_node_id_sig: None,
        mygo_node_id_pq_sig: None,
    };
    let n = chs
        .write_message(&serde_json::to_vec(&legacy_client).unwrap(), &mut cbuf)
        .unwrap();
    write_frame(&mut a, &cbuf[..n]).await.unwrap();
    let mut transport = Transport::Classical(chs.into_transport_mode().unwrap());
    let f4 = read_frame(&mut a).await.unwrap();
    let n = transport.read_message(&f4, &mut cbuf).unwrap();
    let verdict: Verdict = serde_json::from_slice(&cbuf[..n]).unwrap();
    assert!(!verdict.accepted, "classical controller refused");
    drop(a);
    serving.await.unwrap();
    let list = pq_host.sessions.list();
    assert_eq!(list[0]["failure"], "pq-required", "{list}");
}

/// `require_pq` requires both hybrid ML-KEM-1024 (`pq-kem`) and ML-DSA-65
/// identity authentication (`pq-identity`): a peer that strips
/// `pq-identity` on an unpinned first connection is refused with
/// `Failure::PqRequired`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn require_pq_refuses_pq_kem_without_pq_identity() {
    // Controller with require_pq = true dialing a host offering pq-kem but
    // omitting pq_device_key / pq_signature.
    let host = device("0.9.1");
    let controller = device("0.9.1");
    controller.access.set_require_pq(true).unwrap();
    let dialed = host.identity.device_id();
    let (a, mut b) = duplex(1 << 16);
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let dialed_c = dialed.clone();
    let dialing = tokio::spawn(async move {
        connect(
            c,
            id,
            stop,
            a,
            dialed_c,
            zeroize::Zeroizing::new("pw".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let f = read_frame(&mut b).await.unwrap();
    hs.read_message(&f, &mut buf).unwrap();
    let kem = crate::pq::EphemeralKem::generate();
    let stripped_hello = HostHello {
        protocol: PROTOCOL,
        version: "0.9.1".into(),
        source: SOURCE_URL.into(),
        device_key: STANDARD.encode(host.identity.public_key()),
        signature: sign_static(&host.identity, &my_static),
        features: vec![feature::KEY_LOGIN.into(), feature::PQ_KEM.into()],
        name: None,
        pq_kem: Some(PqKemHello {
            alg: crate::pq::KEM_ALG.into(),
            ek: STANDARD.encode(kem.ek_bytes()),
        }),
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: None,
        mygo_node_id_sig: None,
        mygo_node_id_pq_sig: None,
    };
    let n = hs
        .write_message(&serde_json::to_vec(&stripped_hello).unwrap(), &mut buf)
        .unwrap();
    write_frame(&mut b, &buf[..n]).await.unwrap();
    assert!(matches!(dialing.await.unwrap(), Outcome::Done));
    assert!(read_frame(&mut b).await.is_err(), "no frame 3 sent");
    assert_eq!(session(&controller, id)["failure"], "pq-required");
}

/// Once a host's ML-DSA-65 identity key is pinned, stripping it (downgrade)
/// or presenting a different ML-DSA-65 key is refused as `key-changed`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn pq_identity_downgrade_or_key_change_is_refused() {
    let host = device("0.8.4");
    let controller = device("0.8.4");
    let dialed = host.identity.device_id();
    let host_ed = STANDARD.encode(host.identity.public_key());
    let host_pq = STANDARD.encode(host.identity.pq_public_key());
    controller
        .access
        .pin_host(
            &dialed,
            &host_ed,
            &About::default(),
            "",
            &[],
            Some(&host_pq),
            None,
        )
        .unwrap();
    // Downgrade attempt: same Ed25519 key, pq_device_key omitted.
    let (a, mut b) = duplex(1 << 16);
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let dialing = tokio::spawn(async move {
        connect(
            c,
            id,
            stop,
            a,
            d,
            zeroize::Zeroizing::new("pw".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let f = read_frame(&mut b).await.unwrap();
    hs.read_message(&f, &mut buf).unwrap();
    let downgraded = HostHello {
        protocol: PROTOCOL,
        version: "0.8.4".into(),
        source: SOURCE_URL.into(),
        device_key: host_ed,
        signature: sign_static(&host.identity, &my_static),
        features: vec![],
        name: None,
        pq_kem: None,
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: None,
        mygo_node_id_sig: None,
        mygo_node_id_pq_sig: None,
    };
    let n = hs
        .write_message(&serde_json::to_vec(&downgraded).unwrap(), &mut buf)
        .unwrap();
    write_frame(&mut b, &buf[..n]).await.unwrap();
    assert!(matches!(dialing.await.unwrap(), Outcome::KeyChanged));
}

/// Multi-display control messages keep protocol-10 wire compatibility
/// when `stream`/`display` are omitted and round-trip when set.
#[test]
fn multi_display_messages_are_backward_compatible_and_round_trip() {
    assert_eq!(
        serde_json::to_value(Message::KeyFrame { stream: None }).unwrap(),
        json!({"type": "key-frame"})
    );
    let kf: Message = serde_json::from_str(r#"{"type":"key-frame"}"#).unwrap();
    assert!(matches!(kf, Message::KeyFrame { stream: None }));
    let kf1: Message = serde_json::from_str(r#"{"type":"key-frame","stream":1}"#).unwrap();
    assert!(matches!(kf1, Message::KeyFrame { stream: Some(1) }));

    assert_eq!(
        serde_json::to_value(Message::Received {
            frame: 7,
            stream: None
        })
        .unwrap(),
        json!({"type": "received", "frame": 7})
    );
    assert_eq!(
        serde_json::to_value(Message::Received {
            frame: 7,
            stream: Some(2)
        })
        .unwrap(),
        json!({"type": "received", "frame": 7, "stream": 2})
    );
    let dw: Message = serde_json::from_str(r#"{"type":"displays-watch","indices":[0,2]}"#).unwrap();
    assert!(matches!(dw, Message::DisplaysWatch { indices } if indices == vec![0, 2]));

    assert_eq!(
        serde_json::to_value(Message::Cursor {
            x: 0.5,
            y: 0.25,
            visible: true,
            display: None,
        })
        .unwrap(),
        json!({"type": "cursor", "x": 0.5, "y": 0.25, "visible": true})
    );
    assert_eq!(
        serde_json::to_value(Message::Cursor {
            x: 0.5,
            y: 0.25,
            visible: true,
            display: Some(1),
        })
        .unwrap(),
        json!({"type": "cursor", "x": 0.5, "y": 0.25, "visible": true, "display": 1})
    );
}

/// Controller sessions forward `displays-watch` and display-targeted
/// pointer events to a `multi-display` host, demux `STREAM_CHUNK_TAG`
/// frames onto `media::Queue` as `packet::STREAM_FRAME`, acknowledge each
/// stream independently, and forward `cursor.display`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn controller_multiplexes_stream_frames_acks_and_display_input() {
    let (ctrl_end, mut host_peer) = local_channels().unwrap();
    let stop = Arc::new(Notify::new());
    let queue = Arc::new(media::Queue::default());
    // The reader lost a delta just before switching from one display.
    queue.push(vec![media::packet::STATS]);
    queue.pop(Duration::ZERO).unwrap();
    for n in 0..4 {
        queue.push(vec![media::packet::FRAME, 0, n]);
    }
    assert!(queue.waiting_for_key(None));
    let (control_tx, control_rx) = mpsc::channel(32);
    let choices = Arc::new(Mutex::new(Choices::default()));
    let input = Arc::new(InputGate::default());
    input.start();
    let side = Side::Controller {
        queue: queue.clone(),
        control: Arc::new(tokio::sync::Mutex::new(control_rx)),
        choices: choices.clone(),
        input,
        meter: Arc::new(RouteMeter::default()),
        host: Peer {
            features: vec![feature::MULTI_DISPLAY.into()],
        },
    };
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(ctrl_end, &stopped, side, None).await });

    // Ask to watch displays 0 and 1, and send a display-1 pointer move.
    control_tx
        .send(json!({"type": "displays-watch", "indices": [0, 1]}))
        .await
        .unwrap();
    control_tx
        .send(json!({
            "type": "input",
            "event": {"kind": "pointer", "action": "move", "button": 0, "x": 0.25, "y": 0.75, "display": 1}
        }))
        .await
        .unwrap();

    // Host sends VideoStart + multiplexed STREAM_CHUNK_TAG frames for streams 0 & 1, plus Cursor on display 1.
    host_peer
        .send(&Message::VideoStart(media::VideoStart {
            codec: "raw-rgba".into(),
            width: 64,
            height: 32,
            stream: Some(0),
            ..Default::default()
        }))
        .await
        .unwrap();
    host_peer
        .send(&Message::VideoStart(media::VideoStart {
            codec: "raw-rgba".into(),
            width: 32,
            height: 64,
            stream: Some(1),
            ..Default::default()
        }))
        .await
        .unwrap();
    for c in media::stream_chunks(0, 1, media::KEY_FRAME, 1000, b"frame-zero", MAX_PLAINTEXT) {
        seal(
            &mut host_peer.noise,
            &mut host_peer.buf,
            &mut host_peer.stream,
            &c,
        )
        .await
        .unwrap();
    }
    for c in media::stream_chunks(1, 2, media::KEY_FRAME, 2000, b"frame-one", MAX_PLAINTEXT) {
        seal(
            &mut host_peer.noise,
            &mut host_peer.buf,
            &mut host_peer.stream,
            &c,
        )
        .await
        .unwrap();
    }
    host_peer
        .send(&Message::Cursor {
            x: 0.3,
            y: 0.4,
            visible: true,
            display: Some(1),
        })
        .await
        .unwrap();

    // Drain queue and verify both starts, both STREAM_FRAMEs, and Cursor with display: 1.
    let mut got_starts = Vec::new();
    let mut got_frames = Vec::new();
    let mut got_cursor = None;
    let until = Instant::now() + Duration::from_secs(5);
    while (got_starts.len() < 2 || got_frames.len() < 2 || got_cursor.is_none())
        && Instant::now() < until
    {
        if let Ok(p) = queue.pop(Duration::from_millis(200)) {
            match p[0] {
                media::packet::VIDEO_START => {
                    let v: media::VideoStart = serde_json::from_slice(&p[1..]).unwrap();
                    got_starts.push(v);
                }
                media::packet::STREAM_FRAME => {
                    let stream_id = p[1];
                    let data = p[11..].to_vec();
                    got_frames.push((stream_id, data));
                }
                media::packet::CURSOR => {
                    let c: Value = serde_json::from_slice(&p[1..]).unwrap();
                    got_cursor = Some(c);
                }
                _ => {}
            }
        }
    }
    assert_eq!(got_starts.len(), 2);
    assert!(
        !queue.waiting_for_key(None),
        "retired single stream kept asking for all displays' keys"
    );
    assert_eq!(got_starts[0].stream, Some(0));
    assert_eq!(got_starts[1].stream, Some(1));
    assert_eq!(
        got_frames,
        vec![(0, b"frame-zero".to_vec()), (1, b"frame-one".to_vec())]
    );
    assert_eq!(got_cursor.unwrap()["display"], 1);

    // Read messages sent from controller to host peer: expect displays-watch, pointer with display:1, and independent stream acks.
    let mut plain = vec![0u8; MAX_FRAME];
    let mut saw_watch = false;
    let mut saw_input = false;
    let mut acks = std::collections::BTreeSet::new();
    let until = Instant::now() + Duration::from_secs(5);
    while (!saw_watch || !saw_input || acks.len() < 2) && Instant::now() < until {
        let Ok(Ok(f)) = tokio::time::timeout(
            Duration::from_millis(200),
            read_frame(&mut host_peer.stream),
        )
        .await
        else {
            continue;
        };
        let n = host_peer.noise.read_message(&f, &mut plain).unwrap();
        if let Ok(v) = serde_json::from_slice::<Value>(&plain[..n]) {
            match v["type"].as_str() {
                Some("displays-watch") if v["indices"] == json!([0, 1]) => saw_watch = true,
                Some("input") if v["event"]["display"] == 1 => saw_input = true,
                Some("received") => {
                    if let (Some(fr), Some(st)) = (v["frame"].as_u64(), v["stream"].as_u64()) {
                        acks.insert((st, fr));
                    }
                }
                _ => {}
            }
        }
    }
    assert!(saw_watch, "host received displays-watch");
    assert!(saw_input, "host received display-targeted pointer event");
    assert!(acks.contains(&(0, 1)), "stream 0 acked: {acks:?}");
    assert!(acks.contains(&(1, 2)), "stream 1 acked: {acks:?}");
    assert!(
        choices.lock().unwrap().displays_watch.is_some(),
        "displays-watch choice saved for resume"
    );

    stop.notify_one();
    let _ = task.await;
}

#[test]
fn multi_display_budget_caps_aggregate_and_prioritizes_active_display() {
    let mk = |index: usize| {
        let mut s = video::Source::pattern("retrying", "test");
        s.start.codec = "hevc".into();
        s.start.width = 1920;
        s.start.height = 1080;
        s.start.hardware = true;
        MultiStream {
            index,
            display: video::Display {
                x: (index as i32) * 1920,
                y: 0,
                width: 1920,
                height: 1080,
                primary: index == 0,
            },
            source: s,
            frame_no: 0,
            acked: 0,
            key_sent: None,
        }
    };
    let streams: Vec<_> = (0..4).map(mk).collect();
    let single = video::bitrate_kbps_for_fps(1920, 1080, 0.67, "hevc", true, 30);
    let rates = multi_stream_bitrates(&streams, 0.67, 30, None, Some(2));
    let sum: u32 = rates.iter().sum();
    assert!(
        sum <= ((single as f32) * 1.85).ceil() as u32,
        "4 displays capped near 1.8x single: sum={sum} single={single}"
    );
    assert!(
        rates[2] > rates[0] && rates[2] > rates[1] && rates[2] > rates[3],
        "active display 2 gets priority share: {rates:?}"
    );
    // Congestion budget cap bounds total across all streams while keeping 250 kbps floor.
    let capped = multi_stream_bitrates(&streams, 0.67, 30, Some(2_000), Some(1));
    assert!(capped.iter().sum::<u32>() <= 2_050, "{capped:?}");
    assert!(capped.iter().all(|&r| r >= 250));
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn unpinned_no_password_request_minimizes_pre_auth_device_info() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    controller
        .about
        .lock()
        .unwrap()
        .set(Some("My Laptop"), None)
        .unwrap();
    let dialed = host.identity.device_id();
    let from = Source {
        network: 1,
        ip: std::net::IpAddr::from([10, 0, 0, 2]),
    };
    let (a, b) = duplex(1 << 16);
    let served = tokio::spawn(serve(host.clone(), b, from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let stopper = stop.clone();
    let dialed_task = tokio::spawn(async move {
        connect(
            c,
            id,
            stopper,
            a,
            d,
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    let until = Instant::now() + Duration::from_secs(5);
    let req = loop {
        let pending = host.access.pending();
        if let Some(first) = pending.as_array().and_then(|arr| arr.first()).cloned() {
            break first;
        }
        assert!(Instant::now() < until, "confirmation never arrived");
        tokio::time::sleep(Duration::from_millis(20)).await;
    };
    assert_eq!(req["about"]["name"], "My Laptop");
    assert_eq!(req["about"]["maker"], "", "maker omitted before pinning");
    assert_eq!(req["about"]["model"], "", "model omitted before pinning");
    assert_eq!(req["about"]["os"], "", "os omitted before pinning");
    host.access
        .decide(req["id"].as_u64().unwrap(), None)
        .unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(5), dialed_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(5), served).await;
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn disabling_key_or_tightening_grants_revokes_auto_grant_resume() {
    let host = device("1.0.0");
    host.access
        .set_password_grants(vec![Permission::ViewScreen, Permission::Files])
        .unwrap();
    let controller = device("1.0.1");
    let key_id = login_tests::pair(&host, &controller, [0x77u8; 32], "work-laptop");
    let dialed = host.identity.device_id();

    // First connection admitted automatically by ML-DSA-65 sign-in key.
    let from = Source {
        network: 1,
        ip: std::net::IpAddr::from([10, 0, 0, 3]),
    };
    let (c_end, h_end) = duplex(1 << 16);
    let (mut relay_c, host_side) = (c_end, h_end);
    let served = tokio::spawn(serve(host.clone(), host_side, from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let s = stop.clone();
    // Run controller through a disconnectable proxy so we can force a drop and grab Outcome::Lost.
    let (c_inner, mut proxy_c) = duplex(1 << 16);
    let (cut_tx, mut cut_rx) = tokio::sync::oneshot::channel::<()>();
    let bridge = tokio::spawn(async move {
        tokio::select! {
            _ = &mut cut_rx => {}
            _ = tokio::io::copy_bidirectional(&mut proxy_c, &mut relay_c) => {}
        }
    });
    let conn_task = tokio::spawn(async move {
        connect(
            c,
            id,
            s,
            c_inner,
            d,
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen, Permission::Files],
            None,
        )
        .await
    });
    let until = Instant::now() + Duration::from_secs(5);
    while session(&controller, id)["state"] != "connected" && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&controller, id)["state"], "connected");

    // Disable the authorized key on the host, then cut the link.
    crate::keys::set_authorized(host.access.secrets(), &key_id, true).unwrap();
    host.access.prune_invalid_resumes();
    let _ = cut_tx.send(());
    let _ = bridge.await;
    let _ = tokio::time::timeout(Duration::from_secs(5), served).await;
    let Outcome::Lost { token, .. } = tokio::time::timeout(Duration::from_secs(5), conn_task)
        .await
        .unwrap()
        .unwrap()
    else {
        panic!("expected Outcome::Lost with resume token");
    };

    // Resuming with the previously issued token MUST NOT auto-admit: it
    // falls through to fresh login (where the disabled key is ignored and
    // host asks for confirmation instead of silently resuming).
    let (c2, h2) = duplex(1 << 16);
    let served2 = tokio::spawn(serve(host.clone(), h2, from));
    let (id2, stop2) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let s2 = stop2.clone();
    let resume_task = tokio::spawn(async move {
        connect(
            c,
            id2,
            s2,
            c2,
            d,
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen, Permission::Files],
            Some(token),
        )
        .await
    });
    let until = Instant::now() + Duration::from_secs(5);
    let ask_id = loop {
        if let Some(first) = host
            .access
            .pending()
            .as_array()
            .and_then(|a| a.first())
            .and_then(|v| v["id"].as_u64())
        {
            break first;
        }
        assert!(
            Instant::now() < until,
            "revoked auto-grant token must not resume without confirmation"
        );
        tokio::time::sleep(Duration::from_millis(20)).await;
    };
    host.access.decide(ask_id, None).unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(5), resume_task).await;
    let _ = tokio::time::timeout(Duration::from_secs(5), served2).await;
}

/// Reproducible end-to-end encrypted Kyokai session streaming benchmark
/// (`cargo test --release -p kyokai-core streambench -- --ignored --nocapture`).
/// Exercises real Noise transport, Out priority writer, adaptive chunking,
/// DeliveryControl byte/age pacing, VideoQoS, frame acks and concurrent
/// reverse input over rate-limited/delayed pipes.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
#[ignore = "streaming performance benchmark; run by hand in release"]
async fn streambench() {
    async fn shaper(
        mut src: tokio::io::ReadHalf<DuplexStream>,
        mut dst: tokio::io::WriteHalf<DuplexStream>,
        one_way: Duration,
        rate_bps: u64,
    ) {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let mut buf = vec![0u8; 16 * 1024];
        let mut next_free = Instant::now();
        let mut queue: std::collections::VecDeque<(Instant, Vec<u8>)> =
            std::collections::VecDeque::new();
        loop {
            let next_due = queue
                .front()
                .map(|(t, _)| tokio::time::Instant::from_std(*t));
            tokio::select! {
                biased;
                () = async {
                    match next_due {
                        Some(t) => tokio::time::sleep_until(t).await,
                        None => std::future::pending().await,
                    }
                } => {
                    if let Some((_, chunk)) = queue.pop_front()
                        && dst.write_all(&chunk).await.is_err()
                    {
                        return;
                    }
                }
                res = src.read(&mut buf), if queue.len() < 256 => {
                    match res {
                        Ok(0) | Err(_) => return,
                        Ok(n) => {
                            let now = Instant::now();
                            let serial = if rate_bps > 0 {
                                Duration::from_secs_f64((n as f64 * 8.0) / rate_bps as f64)
                            } else {
                                Duration::ZERO
                            };
                            let depart = next_free.max(now) + serial;
                            next_free = depart;
                            queue.push_back((depart + one_way, buf[..n].to_vec()));
                        }
                    }
                }
            }
        }
    }

    let scenarios: &[(&str, u64, u64, u32)] = &[
        ("lan_2ms_unlim", 1, 0, 120),
        ("limited_40ms_12m", 20, 12_000_000, 60),
        ("narrow_40ms_4m", 20, 4_000_000, 60),
        ("high_rtt_230ms_3m", 115, 3_000_000, 60),
    ];
    let run_secs = std::env::var("STREAMBENCH_SECONDS")
        .ok()
        .and_then(|s| s.parse::<u64>().ok())
        .unwrap_or(8);

    for &(name, one_way_ms, rate_bps, want_fps) in scenarios {
        let (host_end, s_host) = duplex(1 << 18);
        let (ctrl_end, s_ctrl) = duplex(1 << 18);
        let (hr, hw) = tokio::io::split(s_host);
        let (cr, cw) = tokio::io::split(s_ctrl);
        let one_way = Duration::from_millis(one_way_ms);
        let fwd = tokio::spawn(shaper(hr, cw, one_way, rate_bps));
        let rev = tokio::spawn(shaper(cr, hw, one_way, rate_bps));

        // Real Noise transport channels over the shaped link.
        let (mut ni, _) = noise(true).unwrap();
        let (mut nr, _) = noise(false).unwrap();
        let (mut b1, mut b2) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
        let n = ni.write_message(&[], &mut b1).unwrap();
        nr.read_message(&b1[..n], &mut b2).unwrap();
        let n = nr.write_message(&[], &mut b1).unwrap();
        ni.read_message(&b1[..n], &mut b2).unwrap();
        let n = ni.write_message(&[], &mut b1).unwrap();
        nr.read_message(&b1[..n], &mut b2).unwrap();
        let host_ch = Channel {
            stream: host_end,
            noise: Transport::Classical(nr.into_transport_mode().unwrap()),
            buf: b2,
        };
        let ctrl_ch = Channel {
            stream: ctrl_end,
            noise: Transport::Classical(ni.into_transport_mode().unwrap()),
            buf: b1,
        };

        let host = device("1.3.0");
        let ctrl = device("1.3.0");
        let host_stop = Arc::new(Notify::new());
        let ctrl_stop = Arc::new(Notify::new());
        let h_side = Side::Host {
            video: true,
            sound: false,
            input: false,
            access: host.access.clone(),
            says_no_picture: true,
            compact_ctrl: true,
            path: None,
            kvm: None,
        };
        let (cid, _) = begin(&ctrl, &host.identity.device_id(), Remember::default());
        let c_side = ctrl
            .sessions
            .side(cid, vec![Permission::ViewScreen])
            .unwrap();
        let (queue, ctrl_tx) = ctrl.sessions.media(cid).unwrap();

        let hs = host_stop.clone();
        let h_task = tokio::spawn(async move { run(host_ch, &hs, h_side, None).await });
        let cs = ctrl_stop.clone();
        let c_task = tokio::spawn(async move { run(ctrl_ch, &cs, c_side, None).await });

        // Ask for the synthetic placeholder stream at want_fps.
        let _ = ctrl_tx
            .send(json!({"type": "codecs", "decode": ["none"], "i444": []}))
            .await;
        let _ = ctrl_tx
            .send(json!({"type": "quality", "preset": "balanced", "fps": want_fps, "i444": false}))
            .await;

        let start = Instant::now();
        let mut gaps_ms = Vec::<u64>::new();
        let mut last_at: Option<Instant> = None;
        let mut frames = 0u64;
        let mut total_bytes = 0u64;
        let mut last_stats: Option<Value> = None;
        let mut queue_samples = Vec::<u64>::new();
        let mut delay_samples = Vec::<u64>::new();
        while start.elapsed() < Duration::from_secs(run_secs) {
            match queue.pop(Duration::from_millis(50)) {
                Ok(p) if p.first() == Some(&media::packet::FRAME) => {
                    let now = Instant::now();
                    frames += 1;
                    total_bytes += p.len() as u64;
                    if let Some(prev) = last_at {
                        gaps_ms.push(now.duration_since(prev).as_millis() as u64);
                    }
                    last_at = Some(now);
                }
                Ok(p) if p.first() == Some(&media::packet::STATS) => {
                    if let Ok(v) = serde_json::from_slice::<Value>(&p[1..]) {
                        if let Some(qms) = v["queue_ms"].as_u64() {
                            queue_samples.push(qms);
                        }
                        if let Some(dms) = v["delay_ms"].as_u64()
                            && dms > 0
                        {
                            delay_samples.push(dms);
                        }
                        last_stats = Some(v);
                    }
                }
                _ => {}
            }
        }
        ctrl_stop.notify_one();
        host_stop.notify_one();
        let _ = tokio::time::timeout(Duration::from_secs(2), c_task).await;
        let _ = tokio::time::timeout(Duration::from_secs(2), h_task).await;
        fwd.abort();
        rev.abort();

        gaps_ms.sort_unstable();
        queue_samples.sort_unstable();
        delay_samples.sort_unstable();
        let pct = |xs: &[u64], p: usize| -> u64 {
            if xs.is_empty() {
                0
            } else {
                xs[(xs.len() * p / 100).min(xs.len() - 1)]
            }
        };
        let stalls = gaps_ms.iter().filter(|&&g| g > 200).count();
        let stats_str = last_stats
            .map(|v| {
                format!(
                    "delay p50={} p95={} max={}ms queue p95={}ms fps={} sent={}kbps wire={}kbps pacing={}kbps",
                    pct(&delay_samples, 50),
                    pct(&delay_samples, 95),
                    delay_samples.last().copied().unwrap_or(0),
                    pct(&queue_samples, 95),
                    v["fps"],
                    v["sent_bitrate"].as_u64().unwrap_or(0) / 1000,
                    v["wire_bitrate"].as_u64().unwrap_or(0) / 1000,
                    v["pacing_kbps"].as_u64().unwrap_or(0),
                )
            })
            .unwrap_or_default();
        println!(
            "streambench {name:<18} | frames {frames:4} ({:.1} fps, {:.2} Mbit/s) | gap p50 {:3} p99 {:4} max {:4} ms stalls>200ms {stalls:2} | {stats_str}",
            frames as f64 / run_secs as f64,
            total_bytes as f64 * 8.0 / run_secs as f64 / 1_000_000.0,
            pct(&gaps_ms, 50),
            pct(&gaps_ms, 99),
            gaps_ms.last().copied().unwrap_or(0),
        );
    }
}

/// Opens loopback QUIC streams with the test handshake and paired media
/// keys so each direction can fail independently of the other streams.
async fn desktop_quic_ends() -> [(Channel<Box<dyn crate::transport::Io>>, ActiveMedia); 2] {
    use crate::transport::{ChannelKeys, UdpHub};
    let sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let addr = sock.local_addr().unwrap();
    let server = UdpHub::from_os(sock, true).unwrap();
    let client = UdpHub::from_os(
        tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap(),
        false,
    )
    .unwrap();
    let (link, peer) = tokio::join!(
        async {
            let mut link = client
                .connect_quic(addr, Duration::from_secs(3))
                .await
                .unwrap();
            link.control.write_all(b"open").await.unwrap();
            link
        },
        tokio::time::timeout(Duration::from_secs(5), server.accept())
    );
    let (mut peer, _) = peer.unwrap().unwrap();
    peer.control.read_exact(&mut [0; 4]).await.unwrap();
    let (opened, other) = tokio::join!(
        link.media.unwrap().activate(false),
        peer.media.unwrap().activate(true)
    );
    let aux = ActiveMedia {
        opened: opened.unwrap(),
        keys: ChannelKeys::derive(false, &[7; 32], b"control", None),
    };
    let mut other = other.unwrap();
    other._hub = Some(server);
    let keys = ChannelKeys::derive(true, &[7; 32], b"control", None);
    let (controller, host) = super::tests::raw_channels();
    let ch = Channel {
        stream: link.control,
        noise: controller.noise,
        buf: controller.buf,
    };
    let host = Channel {
        stream: peer.control,
        noise: host.noise,
        buf: host.buf,
    };
    [
        (ch, aux),
        (
            host,
            ActiveMedia {
                opened: other,
                keys,
            },
        ),
    ]
}

/// A healthy control stream cannot repair a terminated video stream.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn long_session_video_eof_with_live_control_reports_a_broken_connection() {
    use crate::transport::TransportKind;
    let [(ch, aux), (mut host, mut other)] = desktop_quic_ends().await;
    let (_tx, rx) = mpsc::channel(4);
    let queue: Arc<media::Queue> = Arc::default();
    let side = Side::controller(
        queue.clone(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        Arc::default(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let session = tokio::spawn(async move {
        run_with_media(
            ch,
            &Notify::new(),
            side,
            None,
            TransportKind::Quic,
            Some(aux),
        )
        .await
    });
    let mut sealed = Vec::new();
    for chunk in media::chunks(1, media::KEY_FRAME, 1, b"picture", MAX_PLAINTEXT) {
        other.keys.video.seal(&chunk, &mut sealed).unwrap();
        write_frame(&mut other.opened.video_tx, &sealed)
            .await
            .unwrap();
    }
    host.send(&Message::TestDelay { reply: false })
        .await
        .unwrap();
    tokio::time::timeout(Duration::from_secs(5), async {
        let (mut ack, mut echo) = (false, false);
        while !ack || !echo {
            match host.recv::<Message>().await.unwrap() {
                Message::Received {
                    frame: 1,
                    stream: None,
                } => ack = true,
                Message::TestDelay { reply: true } => echo = true,
                Message::Ping => host.send(&Message::Pong).await.unwrap(),
                _ => {}
            }
        }
    })
    .await
    .expect("video and control must both work first");
    other.opened.video_tx.shutdown().await.unwrap();
    let started = Instant::now();
    let mut echoes = 0;
    let mut probes = tokio::time::interval(Duration::from_millis(100));
    tokio::select! {
        result = session => assert!(matches!(result.unwrap(), Err(Failure::Broken))),
        () = async {
            loop {
                probes.tick().await;
                if host.send(&Message::TestDelay { reply: false }).await.is_err() { break; }
                match host.recv::<Message>().await {
                    Ok(Message::TestDelay { reply: true }) => echoes += 1,
                    Ok(Message::Ping) => { let _ = host.send(&Message::Pong).await; }
                    Ok(_) => {}
                    Err(_) => break,
                }
            }
            std::future::pending::<()>().await
        } => unreachable!(),
        _ = tokio::time::sleep(Duration::from_secs(2)) => panic!("video EOF went unnoticed for 2 s with {echoes} live control echoes"),
    }
    eprintln!("video EOF reported after {:?}", started.elapsed());
    while let Ok(p) = queue.pop(Duration::ZERO) {
        assert_ne!(
            p[0],
            media::packet::FRAME,
            "stale video remained for the resume"
        );
    }
}

/// Losing the video writer after a frame fills the budget must surface
/// the failure even when no further frame can reach the writer.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn desktop_video_writer_failure_with_no_room_for_another_send() {
    use crate::transport::TransportKind;
    let [(mut controller, _peer), (ch, mut aux)] = desktop_quic_ends().await;
    let (writer, mut stalled) = duplex(1);
    aux.opened.video_tx = Box::new(writer);
    let side = Side::Host {
        video: true,
        sound: false,
        input: false,
        access: device("1.0.0").access.clone(),
        says_no_picture: true,
        compact_ctrl: false,
        path: None,
        kvm: None,
    };
    let session = tokio::spawn(async move {
        run_with_media(
            ch,
            &Notify::new(),
            side,
            None,
            TransportKind::Quic,
            Some(aux),
        )
        .await
    });
    // No common codec selects the synthetic raw pattern. Leave the first
    // write blocked and wait until the host reports a frame in flight.
    controller
        .send(&Message::Codecs {
            decode: vec!["none".into()],
            i444: vec![],
        })
        .await
        .unwrap();
    tokio::time::timeout(Duration::from_secs(6), async {
        stalled.read_u8().await.unwrap();
        loop {
            match controller.recv::<Message>().await.unwrap() {
                Message::Stats { frames, .. } if frames > 0 => break,
                Message::TestDelay { reply: false } => controller
                    .send(&Message::TestDelay { reply: true })
                    .await
                    .unwrap(),
                Message::Ping => controller.send(&Message::Pong).await.unwrap(),
                _ => {}
            }
        }
    })
    .await
    .expect("control stalled behind a blocked video writer");
    drop(stalled);
    let result = tokio::time::timeout(Duration::from_secs(2), session)
        .await
        .expect("host waited for an impossible ACK")
        .unwrap();
    assert!(matches!(result, Err(Failure::Broken)));
}

/// A one-way failure can leave cursor datagrams and peer pings coming
/// while none of our control pings gets an answer. The dialer must be
/// told to move on before EasyTier's own peer timeout.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn desktop_one_way_traffic_cannot_mask_a_failed_control_path() {
    use crate::transport::TransportKind;
    let [(ch, aux), (mut host, other)] = desktop_quic_ends().await;
    let ActiveMedia {
        opened: other,
        mut keys,
    } = other;
    let (_tx, rx) = mpsc::channel(4);
    let meter = Arc::new(RouteMeter::default());
    let side = Side::controller(
        Arc::default(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        Arc::default(),
        Arc::default(),
        Peer {
            features: vec![feature::MOVE.into()],
        },
        meter.clone(),
    );
    let stop = Notify::new();
    let session = run_with_media(ch, &stop, side, None, TransportKind::Quic, Some(aux));
    let inbound = async {
        loop {
            let cursor = media::encode_cursor(0.4, 0.3, true, None);
            let _ = other.dgram_tx.send(keys.dgram.seal(&cursor).unwrap());
            host.send(&Message::Ping).await.unwrap();
            tokio::time::sleep(Duration::from_millis(100)).await;
        }
    };
    tokio::select! {
        result = session => assert!(matches!(result, Err(Failure::Broken))),
        () = inbound => unreachable!(),
        _ = tokio::time::sleep(Duration::from_secs(5)) => panic!("one-way traffic hid the failed return path"),
    }
    assert!(
        meter.silent.load(Ordering::Relaxed),
        "dialer must drop the failed link"
    );
}

/// A single-stream TCP session must not treat an inbound video stream as
/// proof that the reverse control path works. The controller must detect a
/// missing pong even while the host keeps sending pictures.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn tcp_inbound_video_cannot_mask_a_failed_control_path() {
    let (ch, mut peer) = super::tests::raw_channels();
    let (_tx, rx) = mpsc::channel(4);
    let meter = Arc::new(RouteMeter::default());
    let input = Arc::new(InputGate::default());
    let side = Side::controller(
        Arc::default(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        Arc::default(),
        input.clone(),
        Peer {
            features: vec![feature::MOVE.into()],
        },
        meter.clone(),
    );
    let stop = Notify::new();
    let session = run(ch, &stop, side, None);
    tokio::pin!(session);
    peer.send(&Message::Stats {
        delay_ms: 0,
        fps: 30,
        bitrate: 1_000_000,
        encode_ms: 1,
        frames: 1,
        video: "live".into(),
        sent_bitrate: 1_000_000,
        wire_bitrate: 1_000_000,
        queue_ms: 0,
        transport: "tcp".into(),
        underlay: "direct-ip".into(),
        loss_pct: 0.0,
        fec_active: false,
        pacing_kbps: 0,
    })
    .await
    .unwrap();
    let inbound = tokio::spawn(async move {
        let mut frame = 1u32;
        loop {
            for chunk in media::chunks(frame, media::KEY_FRAME, 0, b"picture", MAX_PLAINTEXT) {
                seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &chunk)
                    .await
                    .unwrap();
            }
            frame = frame.wrapping_add(1);
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
    });
    let until = Instant::now() + Duration::from_millis(2600);
    while !input.paused() && Instant::now() < until {
        tokio::select! {
            result = &mut session => panic!("session ended before input paused: {result:?}"),
            _ = tokio::time::sleep(Duration::from_millis(50)) => {}
        }
    }
    assert!(
        input.paused(),
        "video traffic hid the missing control return"
    );
    assert_eq!(
        input.write(&crate::input::Event::Text { text: "x".into() }, || true),
        -3,
        "input was accepted after the reverse path stalled"
    );
    let result = tokio::time::timeout(Duration::from_secs(5), &mut session)
        .await
        .expect("session did not detect the failed return path");
    assert!(matches!(result, Err(Failure::Broken)));
    inbound.abort();
    assert!(
        meter.silent.load(Ordering::Relaxed),
        "dialer must drop the failed TCP link"
    );
}

/// A delayed TCP control reply must not make a healthy video stream
/// reconnect to a slower route. The input gate still pauses until the
/// delayed pong confirms the return path.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn tcp_queued_video_does_not_trigger_a_false_reconnect() {
    let (ch, mut peer) = super::tests::raw_channels();
    let (_tx, rx) = mpsc::channel(4);
    let input = Arc::new(InputGate::default());
    let side = Side::controller(
        Arc::default(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        Arc::default(),
        input.clone(),
        Peer {
            features: vec![feature::MOVE.into()],
        },
        Arc::default(),
    );
    peer.send(&Message::Stats {
        delay_ms: 0,
        fps: 30,
        bitrate: 1_000_000,
        encode_ms: 1,
        frames: 1,
        video: "live".into(),
        sent_bitrate: 1_000_000,
        wire_bitrate: 1_000_000,
        queue_ms: 0,
        transport: "tcp".into(),
        underlay: "direct-ip".into(),
        loss_pct: 0.0,
        fec_active: false,
        pacing_kbps: 0,
    })
    .await
    .unwrap();
    let (mut peer_read, mut peer_write) = tokio::io::split(peer.stream);
    let mut peer_noise = peer.noise;
    let ping_seen = Arc::new(Notify::new());
    let ping_seen_peer = ping_seen.clone();
    let peer_task = tokio::spawn(async move {
        let mut read_buf = vec![0u8; MAX_FRAME];
        let mut write_buf = vec![0u8; MAX_FRAME];
        let mut pings = 0;
        loop {
            let incoming = read_frame(&mut peer_read).await.unwrap();
            let n = peer_noise.read_message(&incoming, &mut read_buf).unwrap();
            if matches!(
                serde_json::from_slice::<Message>(&read_buf[..n]).unwrap(),
                Message::Ping
            ) {
                pings += 1;
                if pings == 1 {
                    continue;
                }
                ping_seen_peer.notify_one();
                for chunk in media::chunks(1, media::KEY_FRAME, 0, b"picture", MAX_PLAINTEXT) {
                    let n = peer_noise.write_message(&chunk, &mut write_buf).unwrap();
                    write_frame(&mut peer_write, &write_buf[..n]).await.unwrap();
                }
                tokio::time::sleep(Duration::from_millis(2500)).await;
                let pong = serde_json::to_vec(&Message::Pong).unwrap();
                let n = peer_noise.write_message(&pong, &mut write_buf).unwrap();
                write_frame(&mut peer_write, &write_buf[..n]).await.unwrap();
            }
        }
    });
    let stop = Notify::new();
    let session = run(ch, &stop, side, None);
    tokio::pin!(session);
    tokio::select! {
        _ = ping_seen.notified() => {}
        result = &mut session => panic!("session ended before the delayed control reply: {result:?}"),
    }
    tokio::time::sleep(Duration::from_millis(1700)).await;
    assert!(input.paused(), "input stayed open before the delayed pong");
    tokio::select! {
        result = &mut session => panic!("queued video caused a reconnect: {result:?}"),
        _ = tokio::time::sleep(Duration::from_millis(1200)) => {}
    }
    stop.notify_one();
    let result = tokio::time::timeout(Duration::from_secs(2), &mut session)
        .await
        .expect("session did not stop after the test");
    assert!(result.is_ok(), "session ended with {result:?}");
    peer_task.abort();
}

/// Full end-to-end authenticated PQ Kyokai sessions running over both QUIC
/// (BBR + multi-stream + RFC 9221 datagrams) and pure-Rust KCP-Turbo ARQ
/// sharing one UDP port: verifies handshake, ML-KEM-1024 + ML-DSA-65 auth,
/// auxiliary Video/Bulk/Datagram channel derivation, compact ACKs, frames,
/// and transport telemetry in `Message::Stats`.
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn full_pq_sessions_run_over_quic_and_kcp_on_one_udp_hub() {
    let srv_sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
    let srv_addr = srv_sock.local_addr().unwrap();
    let srv_hub = crate::transport::UdpHub::from_os(srv_sock, true).unwrap();

    let host = device("1.3.1");
    host.access
        .set_password_grants(vec![Permission::ViewScreen, Permission::ControlInput])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("secret-pass-1234", &host.identity.public_key())
        .unwrap();
    let host_id = host.identity.device_id();

    let host_srv = host.clone();
    let accept_hub = srv_hub.clone();
    let server_loop = tokio::spawn(async move {
        for _ in 0..2 {
            if let Some((link, from)) = accept_hub.accept().await {
                let h = host_srv.clone();
                tokio::spawn(serve_link(
                    h,
                    link,
                    Source {
                        network: 0,
                        ip: from.ip(),
                    },
                ));
            }
        }
    });

    for want_kind in [
        crate::transport::TransportKind::Quic,
        crate::transport::TransportKind::Kcp,
    ] {
        let ctrl = device("1.3.1");
        let cli_sock = tokio::net::UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let cli_hub = crate::transport::UdpHub::from_os(cli_sock, false).unwrap();
        let link = match want_kind {
            crate::transport::TransportKind::Quic => cli_hub
                .connect_quic(srv_addr, Duration::from_secs(4))
                .await
                .unwrap(),
            crate::transport::TransportKind::Kcp => cli_hub
                .connect_kcp(srv_addr, Duration::from_secs(4))
                .await
                .unwrap(),
            crate::transport::TransportKind::Tcp => unreachable!(),
        };
        assert_eq!(link.kind, want_kind);

        let (cid, stop) = begin(&ctrl, &host_id, Remember::default());
        let (queue, ctrl_tx) = ctrl.sessions.media(cid).unwrap();
        let c_task = tokio::spawn(connect_link(
            ctrl.clone(),
            cid,
            stop.clone(),
            link,
            host_id.clone(),
            zeroize::Zeroizing::new("secret-pass-1234".into()),
            vec![Permission::ViewScreen, Permission::ControlInput],
            None,
        ));

        // Wait until `Sessions::side` has marked the session `Connected`
        // (after `Side::controller` drains pre-connect control messages)
        // before requesting the headless `no-codec` test pattern; sending
        // earlier lets `Side::controller` discard the request and leaves a
        // static headless Windows desktop emitting only 1 initial keyframe.
        let conn_deadline = Instant::now() + Duration::from_secs(4);
        while Instant::now() < conn_deadline {
            if ctrl
                .sessions
                .inner
                .lock()
                .unwrap()
                .1
                .iter()
                .any(|e| e.id == cid && e.state == State::Connected)
            {
                break;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        let _ = ctrl_tx
            .send(json!({"type": "codecs", "decode": ["none"], "i444": []}))
            .await;

        let deadline = Instant::now() + Duration::from_secs(10);
        let mut in_pattern = false;
        let mut got_frames = 0usize;
        let mut got_transport = String::new();
        while Instant::now() < deadline
            && (!in_pattern || got_frames < 3 || got_transport.is_empty())
        {
            match queue.pop(Duration::from_millis(100)) {
                Ok(p) if p.first() == Some(&media::packet::VIDEO_START) => {
                    if let Ok(v) = serde_json::from_slice::<Value>(&p[1..])
                        && v["codec"].as_str() == Some("raw-rgba")
                    {
                        in_pattern = true;
                    }
                }
                Ok(p) if p.first() == Some(&media::packet::FRAME) && in_pattern => {
                    got_frames += 1;
                }
                Ok(p) if p.first() == Some(&media::packet::STATS) => {
                    if let Ok(v) = serde_json::from_slice::<Value>(&p[1..])
                        && let Some(t) = v["transport"].as_str()
                        && !t.is_empty()
                    {
                        got_transport = t.to_string();
                    }
                }
                _ => {}
            }
        }
        stop.notify_one();
        let _ = tokio::time::timeout(Duration::from_secs(3), c_task).await;
        assert!(
            in_pattern && got_frames >= 3,
            "{want_kind:?}: expected >= 3 raw-rgba frames over multi-channel link, got {got_frames} (in_pattern={in_pattern})"
        );
        assert_eq!(
            got_transport,
            want_kind.as_str(),
            "{want_kind:?}: stats should report active transport"
        );
    }
    server_loop.abort();
}

/// Dual-signed unified 16-hex `NodeID` handshake:
/// - Upgraded host & controller authenticate with dual Ed25519 + ML-DSA-65
///   `mygo_node_id` bindings; controller dials by 16-hex `NodeID`, host
///   surfaces controller's verified 16-hex `NodeID` in sessions & trusted_devices.
/// - Legacy `<= v1.5.4` peers without `mygo_node_id` interoperate when dialed
///   by 9-digit ID, and fail with `WrongDevice` when dialed by 16-hex `NodeID`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn unified_node_id_handshake_and_legacy_v10_interop() {
    let host = device("1.6.0");
    let controller = device("1.6.0");
    let host_nid = "e4a91c087b3d2f10";
    let ctrl_nid = "a1b2c3d4e5f60708";
    host.identity.set_node_id(Some(host_nid)).unwrap();
    controller.identity.set_node_id(Some(ctrl_nid)).unwrap();
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("pw-dual-id", &host.identity.public_key())
        .unwrap();

    // 1. Upgraded controller dials upgraded host by 16-hex NodeID.
    let (a, b) = tokio::io::duplex(1 << 16);
    let h = host.clone();
    let srv = tokio::spawn(async move {
        serve(
            h,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let (cid, stop) = begin(&controller, host_nid, Remember::default());
    let c = controller.clone();
    let run = tokio::spawn(async move {
        connect(
            c,
            cid,
            stop.clone(),
            a,
            host_nid.into(),
            zeroize::Zeroizing::new("pw-dual-id".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    for _ in 0..200 {
        if session(&controller, cid)["state"] == "connected" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert_eq!(session(&controller, cid)["state"], "connected");
    assert_eq!(session(&controller, cid)["device_id"], host_nid);
    // Host sees controller's verified 16-hex NodeID in sessions and trusted_devices.
    let host_sessions = host.sessions.list();
    assert_eq!(host_sessions[0]["device_id"], ctrl_nid);
    let ctrl_key = STANDARD.encode(controller.identity.public_key());
    let trusted = host.access.trusted();
    assert_eq!(trusted[&ctrl_key].device_id, ctrl_nid);
    assert_eq!(
        trusted[&ctrl_key].legacy_id.as_deref(),
        Some(controller.identity.device_id().as_str())
    );
    // Controller pinned host under 16-hex NodeID with legacy_id recorded.
    let known = controller.access.known(host_nid).unwrap();
    assert_eq!(
        known.legacy_id.as_deref(),
        Some(host.identity.device_id().as_str())
    );
    controller.sessions.close(cid).unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(2), run).await;
    let _ = tokio::time::timeout(Duration::from_secs(2), srv).await;

    // 2. Dialing a legacy host (no mygo_node_id) by 16-hex NodeID fails WrongDevice,
    //    while dialing it by 9-digit legacy ID succeeds.
    let legacy_host = device("1.5.4");
    legacy_host
        .access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    legacy_host
        .access
        .slots
        .lock()
        .unwrap()
        .set_temporary("pw-legacy", &legacy_host.identity.public_key())
        .unwrap();
    let (a, b) = tokio::io::duplex(1 << 16);
    let lh = legacy_host.clone();
    tokio::spawn(async move {
        serve(
            lh,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let (cid2, stop2) = begin(&controller, "1111222233334444", Remember::default());
    let outcome = connect(
        controller.clone(),
        cid2,
        stop2,
        a,
        "1111222233334444".into(),
        zeroize::Zeroizing::new("pw-legacy".into()),
        vec![Permission::ViewScreen],
        None,
    )
    .await;
    assert!(matches!(outcome, Outcome::WrongDevice));

    let legacy_id = legacy_host.identity.device_id();
    let (a, b) = tokio::io::duplex(1 << 16);
    let lh = legacy_host.clone();
    let srv2 = tokio::spawn(async move {
        serve(
            lh,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let (cid3, stop3) = begin(&controller, &legacy_id, Remember::default());
    let c3 = controller.clone();
    let lid3 = legacy_id.clone();
    let run3 = tokio::spawn(async move {
        connect(
            c3,
            cid3,
            stop3,
            a,
            lid3,
            zeroize::Zeroizing::new("pw-legacy".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    for _ in 0..200 {
        if session(&controller, cid3)["state"] == "connected" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert_eq!(session(&controller, cid3)["state"], "connected");
    controller.sessions.close(cid3).unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(2), run3).await;
    let _ = tokio::time::timeout(Duration::from_secs(2), srv2).await;

    // 3. Un-upgraded controller (no mygo_node_id) connects to upgraded host;
    //    host falls back to 9-digit legacy ID cleanly.
    let legacy_ctrl = device("1.5.4");
    let (a, b) = tokio::io::duplex(1 << 16);
    let h2 = host.clone();
    let srv3 = tokio::spawn(async move {
        serve(
            h2,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let host_legacy = host.identity.device_id();
    let (cid4, stop4) = begin(&legacy_ctrl, &host_legacy, Remember::default());
    let lc = legacy_ctrl.clone();
    let hl = host_legacy.clone();
    let run4 = tokio::spawn(async move {
        connect(
            lc,
            cid4,
            stop4,
            a,
            hl,
            zeroize::Zeroizing::new("pw-dual-id".into()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    for _ in 0..200 {
        if session(&legacy_ctrl, cid4)["state"] == "connected" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert_eq!(session(&legacy_ctrl, cid4)["state"], "connected");
    let lc_key = STANDARD.encode(legacy_ctrl.identity.public_key());
    assert_eq!(
        host.access.trusted()[&lc_key].device_id,
        legacy_ctrl.identity.device_id()
    );
    legacy_ctrl.sessions.close(cid4).unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(2), run4).await;
    let _ = tokio::time::timeout(Duration::from_secs(2), srv3).await;
}

/// Any tampering, stripping, or partial encoding of `mygo_node_id` or its
/// Ed25519 / ML-DSA-65 static signatures is strictly rejected as `Broken`.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn node_id_signature_tampering_or_pq_stripping_is_rejected() {
    let host = device("1.6.0");
    let real_nid = "e4a91c087b3d2f10";
    host.identity.set_node_id(Some(real_nid)).unwrap();

    enum Tamper {
        WrongNodeId,
        BadEdSig,
        MissingEdSig,
        BadPqSig,
        MissingPqSigWithPqKey,
        AllZeroNodeId,
    }
    for case in [
        Tamper::WrongNodeId,
        Tamper::BadEdSig,
        Tamper::MissingEdSig,
        Tamper::BadPqSig,
        Tamper::MissingPqSigWithPqKey,
        Tamper::AllZeroNodeId,
    ] {
        let (a, mut b) = tokio::io::duplex(1 << 16);
        let h = host.clone();
        tokio::spawn(async move {
            let (mut hs, my_static) = noise(false).unwrap();
            let mut buf = vec![0u8; MAX_FRAME];
            let f = read_frame(&mut b).await.unwrap();
            hs.read_message(&f, &mut buf).unwrap();
            let kem = crate::pq::EphemeralKem::generate();
            let ek = kem.ek_bytes().to_vec();
            let (mut nid, mut ed_sig, mut pq_sig) =
                sign_node_id(&h.identity, &my_static, &ek, true);
            match case {
                Tamper::WrongNodeId => nid = Some("ffffffffffffffff".into()),
                Tamper::BadEdSig => {
                    let mut raw = STANDARD.decode(ed_sig.unwrap()).unwrap();
                    raw[0] ^= 0xff;
                    ed_sig = Some(STANDARD.encode(raw));
                }
                Tamper::MissingEdSig => ed_sig = None,
                Tamper::BadPqSig => {
                    let mut raw = STANDARD.decode(pq_sig.unwrap()).unwrap();
                    raw[0] ^= 0xff;
                    pq_sig = Some(STANDARD.encode(raw));
                }
                Tamper::MissingPqSigWithPqKey => pq_sig = None,
                Tamper::AllZeroNodeId => nid = Some("0000000000000000".into()),
            }
            let hello = HostHello {
                protocol: PROTOCOL,
                version: "1.6.0".into(),
                source: SOURCE_URL.into(),
                device_key: STANDARD.encode(h.identity.public_key()),
                signature: sign_static(&h.identity, &my_static),
                features: our_features(),
                name: None,
                pq_kem: Some(PqKemHello {
                    alg: crate::pq::KEM_ALG.into(),
                    ek: STANDARD.encode(&ek),
                }),
                pq_device_key: Some(STANDARD.encode(h.identity.pq_public_key())),
                pq_signature: Some(sign_pq_static(&h.identity, &my_static, &ek)),
                mygo_node_id: nid,
                mygo_node_id_sig: ed_sig,
                mygo_node_id_pq_sig: pq_sig,
            };
            let n = hs
                .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
                .unwrap();
            write_frame(&mut b, &buf[..n]).await.unwrap();
        });
        assert_eq!(identify(a).await, Err(Failure::Broken));
    }
}

/// Controller in-place promotion during `connect_link`: a host previously
/// pinned under its 9-digit legacy ID with saved password and SSH creds
/// upgrades to a 16-hex `NodeID`; dialing by EITHER the new 16-hex `NodeID`
/// (with empty password -> uses promoted saved password!) or the old 9-digit
/// ID promotes cleanly without splitting pins or credentials.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn controller_promotes_legacy_known_host_in_place_on_connect() {
    let host = device("1.6.0");
    let controller = device("1.6.0");
    let old_id = host.identity.device_id();
    let new_id = "e4a91c087b3d2f10";
    host.identity.set_node_id(Some(new_id)).unwrap();
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("saved-pw-999", &host.identity.public_key())
        .unwrap();

    // Seed legacy 1.5 controller state under old 9-digit ID.
    let host_ed = STANDARD.encode(host.identity.public_key());
    let host_pq = STANDARD.encode(host.identity.pq_public_key());
    controller
        .access
        .pin_host(
            &old_id,
            &host_ed,
            &About::default(),
            "192.168.1.99",
            &[feature::TUNNEL.into()],
            Some(&host_pq),
            None,
        )
        .unwrap();
    controller
        .access
        .save_password(&old_id, "saved-pw-999")
        .unwrap();
    controller
        .access
        .save_credentials(
            &old_id,
            crate::tunnel::Service::Ssh,
            crate::access::Credentials {
                method: "password".into(),
                user: "dev".into(),
                host_key: "ssh-ed25519 TEST".into(),
                ..Default::default()
            },
        )
        .unwrap();

    // Dial the upgraded host by its NEW 16-hex NodeID with empty password:
    // connect_link matches the pinned Ed25519+ML-DSA-65 key, promotes old_id -> new_id
    // in-place, and authenticates seamlessly with the promoted saved password!
    let (a, b) = tokio::io::duplex(1 << 16);
    let h = host.clone();
    let srv = tokio::spawn(async move {
        serve(
            h,
            b,
            Source {
                network: 0,
                ip: std::net::IpAddr::from([127, 0, 0, 1]),
            },
        )
        .await
    });
    let (cid, stop) = begin(&controller, new_id, Remember::default());
    let c = controller.clone();
    let run = tokio::spawn(async move {
        connect(
            c,
            cid,
            stop,
            a,
            new_id.into(),
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    for _ in 0..200 {
        if session(&controller, cid)["state"] == "connected" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    assert_eq!(session(&controller, cid)["state"], "connected");
    assert_eq!(controller.access.recent().len(), 1);
    assert_eq!(controller.access.recent()[0].0, new_id);
    assert_eq!(
        controller.access.recent()[0].1.legacy_id.as_deref(),
        Some(old_id.as_str())
    );
    assert_eq!(
        controller.access.saved(new_id).ssh.unwrap().host_key,
        "ssh-ed25519 TEST"
    );
    assert_eq!(
        controller
            .access
            .promoted_ids()
            .get(&old_id)
            .map(String::as_str),
        Some(new_id)
    );
    controller.sessions.close(cid).unwrap();
    let _ = tokio::time::timeout(Duration::from_secs(2), run).await;
    let _ = tokio::time::timeout(Duration::from_secs(2), srv).await;
}

/// Anti-grinding (`takes_verdict`): when dialing an unpinned 16-hex `NodeID`
/// with a typed password, a fake host that accepts immediately without
/// proving OPAQUE is refused as `WrongDevice` and never pinned.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn unpinned_node_id_dial_enforces_takes_verdict() {
    let fake = device("1.6.0");
    let fake_nid = "deadbeefcafebabe";
    fake.identity.set_node_id(Some(fake_nid)).unwrap();
    let controller = device("1.6.0");
    let (a, mut b) = tokio::io::duplex(1 << 16);
    let f = fake.clone();
    tokio::spawn(async move {
        let (mut hs, my_static) = noise(false).unwrap();
        let mut buf = vec![0u8; MAX_FRAME];
        let frame = read_frame(&mut b).await.unwrap();
        hs.read_message(&frame, &mut buf).unwrap();
        let (nid, ed_sig, _) = sign_node_id(&f.identity, &my_static, &[], false);
        let hello = HostHello {
            protocol: PROTOCOL,
            version: "1.6.0".into(),
            source: SOURCE_URL.into(),
            device_key: STANDARD.encode(f.identity.public_key()),
            signature: sign_static(&f.identity, &my_static),
            features: vec![feature::NODE_ID.into()],
            name: None,
            pq_kem: None,
            pq_device_key: None,
            pq_signature: None,
            mygo_node_id: nid,
            mygo_node_id_sig: ed_sig,
            mygo_node_id_pq_sig: None,
        };
        let n = hs
            .write_message(&serde_json::to_vec(&hello).unwrap(), &mut buf)
            .unwrap();
        write_frame(&mut b, &buf[..n]).await.unwrap();
        let frame = read_frame(&mut b).await.unwrap();
        hs.read_message(&frame, &mut buf).unwrap();
        let mut ch = Channel {
            stream: b,
            noise: Transport::Classical(hs.into_transport_mode().unwrap()),
            buf,
        };
        // Accept immediately without proving OPAQUE password.
        let _ = ch
            .send(&Verdict {
                accepted: true,
                granted: vec![Permission::ViewScreen],
                reason: None,
                resume: None,
                about: None,
                via: Some(Via::Password),
                key: None,
                media_key: None,
                direct_endpoints: None,
            })
            .await;
    });
    let (cid, stop) = begin(&controller, fake_nid, Remember::default());
    let outcome = connect(
        controller.clone(),
        cid,
        stop,
        a,
        fake_nid.into(),
        zeroize::Zeroizing::new("real-password".into()),
        vec![Permission::ViewScreen],
        None,
    )
    .await;
    assert!(matches!(outcome, Outcome::WrongDevice));
    assert!(controller.access.known(fake_nid).is_none());
}

/// Direct endpoints are exchanged strictly AFTER authentication (never on
/// refusal), sync as `"auto"` routes without touching `"manual"` routes
/// (including EasyTier & Tailscale IPs and `*.ts.net`/`*.et.net` domains
/// even when Host runs EasyTier MyGo Assistant and Controller does not),
/// and clear when the host disables `by_address.on` across sessions and
/// authenticated status watches.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn direct_endpoints_sync_only_after_auth_and_clear_when_disabled() {
    let host = device("1.6.2");
    let controller = device("1.6.2");
    let host_id = host.identity.device_id();
    let src = |ip: &str| Source {
        network: 1,
        ip: ip.parse().unwrap(),
    };
    host.access
        .set_password_grants(vec![Permission::ViewScreen, Permission::SeeStatus])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("correct-pass", &host.identity.public_key())
        .unwrap();
    // Host advertises LAN, .local, Tailscale IP + *.ts.net, EasyTier IP + *.et.net,
    // and *.mygo.internal alongside forbidden entries that must be stripped.
    host.access.set_local_direct_endpoints(vec![
        "10.22.33.44:47310".into(),
        "100.64.22.10:47310".into(),
        "workstation.local:47310".into(),
        "workstation.tail12345.ts.net:47310".into(),
        "workstation.et.net:47310".into(),
        "workstation.home.mygo.internal:47310".into(),
        "127.0.0.1:47310".into(),
        "198.18.0.5:47310".into(),
        "100.100.100.1:47310".into(),
        "100.100.100.2:47310".into(),
        "100.100.100.53:47310".into(),
        "et.net".into(),
        "tail12345.ts.net".into(),
        "mygo.internal".into(),
    ]);
    host.access
        .set_by_address(crate::access::ByAddress {
            on: true,
            ranges: crate::access::DEFAULT_BY_ADDRESS_RANGES
                .map(String::from)
                .to_vec(),
            announced: "https://home.example.com:54321/path".into(),
        })
        .unwrap();

    // 1. Wrong password: refused -> zero endpoints leaked or recorded.
    let (a, b) = tokio::io::duplex(1 << 16);
    let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.1")));
    let (cid, stop) = begin(&controller, &host_id, Remember::default());
    let _ = connect(
        controller.clone(),
        cid,
        stop,
        a,
        host_id.clone(),
        zeroize::Zeroizing::new("wrong-pass".into()),
        vec![Permission::ViewScreen],
        None,
    )
    .await;
    h_task.abort();
    assert!(controller.access.known(&host_id).is_none());

    // 2. Correct password: host accepts and shares clean direct endpoints
    //    (including Tailscale 100.x + *.ts.net and EasyTier 10.x + *.et.net);
    //    controller without Assistant records them as "auto" routes.
    let (a, b) = tokio::io::duplex(1 << 16);
    let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.2")));
    let (cid, stop) = begin(&controller, &host_id, Remember::default());
    let stop_later = stop.clone();
    let c_task = tokio::spawn(connect(
        controller.clone(),
        cid,
        stop,
        a,
        host_id.clone(),
        zeroize::Zeroizing::new("correct-pass".into()),
        vec![Permission::ViewScreen],
        None,
    ));
    // Wait for OPAQUE handshake & Verdict to settle (debug Argon2id may take > 1s).
    for _ in 0..300 {
        if controller
            .access
            .known(&host_id)
            .is_some_and(|h| !h.routes.is_empty())
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    let _ = controller.sessions.close(cid);
    stop_later.notify_one();
    let _ = tokio::time::timeout(Duration::from_secs(2), c_task).await;
    h_task.abort();

    let known = controller.access.known(&host_id).expect("pinned host");
    let addrs: Vec<(&str, &str)> = known
        .routes
        .iter()
        .map(|r| (r.address.as_str(), r.source_name()))
        .collect();
    assert_eq!(
        addrs,
        vec![
            ("10.22.33.44", "auto"),
            ("100.64.22.10", "auto"),
            ("workstation.local", "auto"),
            ("workstation.tail12345.ts.net", "auto"),
            ("workstation.et.net", "auto"),
            ("workstation.home.mygo.internal", "auto"),
            ("home.example.com:54321", "auto"),
        ]
    );

    // Add a manual route; connect an authenticated status watch while
    // by_address is still on, wait for a live sample, then turn off
    // by_address on host -> live watch Sample clears auto routes while
    // manual route survives!
    controller
        .access
        .set_routes(
            &host_id,
            Some("https://manual.example.org:47310/x"),
            None,
            None,
        )
        .unwrap();
    controller.watching.expect(&host_id);
    let (a, b) = tokio::io::duplex(1 << 16);
    let h_task = tokio::spawn(serve(host.clone(), b, src("10.0.0.3")));
    let (wid, wstop) = begin_as(&controller, &host_id, Remember::default(), Kind::Watch);
    let wstop_later = wstop.clone();
    let w_task = tokio::spawn(connect(
        controller.clone(),
        wid,
        wstop,
        a,
        host_id.clone(),
        zeroize::Zeroizing::new("correct-pass".into()),
        vec![Permission::SeeStatus],
        None,
    ));
    // Wait for the authenticated watch to deliver at least one sample.
    let has_sample = || {
        controller.watching.list().as_array().is_some_and(|rows| {
            rows.iter()
                .any(|v| v["device_id"] == host_id && v["sample"].is_object())
        })
    };
    for _ in 0..300 {
        if has_sample() {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert!(has_sample());
    host.access
        .set_by_address(crate::access::ByAddress {
            on: false,
            ..crate::access::ByAddress::default()
        })
        .unwrap();
    for _ in 0..300 {
        if controller
            .access
            .known(&host_id)
            .is_some_and(|h| h.routes.len() == 1)
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    let _ = controller.sessions.close(wid);
    wstop_later.notify_one();
    let _ = tokio::time::timeout(Duration::from_secs(2), w_task).await;
    h_task.abort();

    let after = controller.access.known(&host_id).expect("still pinned");
    assert_eq!(after.routes.len(), 1);
    assert_eq!(after.routes[0].address, "manual.example.org");
    assert_eq!(after.routes[0].source_name(), "manual");
}
