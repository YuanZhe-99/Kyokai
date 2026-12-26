use super::tests::{device, session};
use super::*;

fn host_with(grants: Vec<Permission>) -> Arc<Ctx> {
    let host = device("1.0.0");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    host.access.set_password_grants(grants).unwrap();
    host
}

/// Asks the host for its NanoKVM over an in-memory pipe.
/// Returns: the controller's session once it settled, and whether the
/// host's user was asked.
async fn open(host: &Arc<Ctx>, controller: &Arc<Ctx>) -> (Value, bool) {
    open_with(host, controller, "k7mq2xpa").await
}

/// `open` with a password, or with "" none: then the controller's
/// sign-in keys prove who it is, or it asks.
async fn open_with(host: &Arc<Ctx>, controller: &Arc<Ctx>, password: &str) -> (Value, bool) {
    let (a, b) = tokio::io::duplex(1 << 16);
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    tokio::spawn(serve(host.clone(), b, from));
    let dialed = host.identity.device_id();
    let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Nanokvm);
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        zeroize::Zeroizing::new(password.to_owned()),
        vec![Permission::UseNanokvm],
        None,
    ));
    let mut asked = false;
    for _ in 0..250 {
        tokio::time::sleep(Duration::from_millis(20)).await;
        asked |= host
            .access
            .pending()
            .as_array()
            .is_some_and(|a| !a.is_empty());
        let st = session(controller, id)["state"].clone();
        if st != "connecting" && st != "confirming" {
            break;
        }
    }
    (session(controller, id), asked)
}

/// A NanoKVM the host's user does not offer is down, and nobody is
/// asked; offered with a serial port that does not open, it is down
/// too.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_nanokvm_not_offered_or_not_there_is_down() {
    let host = host_with(vec![Permission::UseNanokvm]);
    let controller = device("1.0.1");
    let (s, asked) = open(&host, &controller).await;
    assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
    assert!(!asked);
    // Turned on without its devices: refused by the setting itself.
    assert!(
        host.access
            .set_nanokvm(crate::kvm::Settings {
                on: true,
                ..Default::default()
            })
            .is_err()
    );
    let gone = if cfg!(windows) {
        "COM250"
    } else {
        "/dev/kyokai-no-such-port"
    };
    host.access
        .set_nanokvm(crate::kvm::Settings {
            on: true,
            video: "card".into(),
            serial: gone.into(),
            layout: Default::default(),
        })
        .unwrap();
    let (s, _) = open(&host, &controller).await;
    assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
}

/// Against a NanoKVM USB attached to this computer
/// (`KYOKAI_TEST_NANOKVM=1`): a session shows the wired computer encoded,
/// then Raw once the viewer chooses it, offers Ctrl+Alt+Del, and takes a
/// pointer move to the middle of the picture (the only input it sends).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn live_nanokvm_session() {
    if std::env::var_os("KYOKAI_TEST_NANOKVM").is_none() {
        return;
    }
    let host = host_with(vec![Permission::UseNanokvm]);
    let pair = tokio::task::spawn_blocking(crate::kvm::devices)
        .await
        .unwrap()
        .suggested
        .expect("a NanoKVM pair");
    host.access
        .set_nanokvm(crate::kvm::Settings {
            on: true,
            video: pair.video,
            serial: pair.serial,
            layout: Default::default(),
        })
        .unwrap();
    let controller = device("1.0.1");
    let (a, b) = tokio::io::duplex(1 << 22);
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    tokio::spawn(serve(host.clone(), b, from));
    let dialed = host.identity.device_id();
    let (id, stop) = begin_as(&controller, &dialed, Remember::default(), Kind::Nanokvm);
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        zeroize::Zeroizing::new("k7mq2xpa".to_owned()),
        vec![Permission::UseNanokvm],
        None,
    ));
    let until = Instant::now() + Duration::from_secs(10);
    while session(&controller, id)["state"] != "connected" && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&controller, id)["granted"], json!(["use-nanokvm"]));
    assert_eq!(host.sessions.list()[0]["service"], "nanokvm");
    let (queue, control) = controller.sessions.media(id).unwrap();
    // Counts the frames of a stream for a few seconds, from its start.
    let measure = |queue: Arc<media::Queue>, codec: &'static str| {
        tokio::task::spawn_blocking(move || {
            let until = Instant::now() + Duration::from_secs(15);
            let mut start = Value::Null;
            let (mut frames, mut bytes, mut since) = (0u32, 0usize, None::<Instant>);
            let mut first = Vec::new();
            while Instant::now() < until {
                let Ok(p) = queue.pop(Duration::from_millis(200)) else {
                    continue;
                };
                match p[0] {
                    media::packet::VIDEO_START => {
                        let s: Value = serde_json::from_slice(&p[1..]).unwrap();
                        if s["codec"] == codec {
                            (start, frames, bytes, since) = (s, 0, 0, Some(Instant::now()));
                        }
                    }
                    media::packet::FRAME if since.is_some() => {
                        frames += 1;
                        bytes += p.len();
                        if first.is_empty() {
                            first = p[10..].to_vec();
                        }
                        if since.unwrap().elapsed() >= Duration::from_secs(4) {
                            break;
                        }
                    }
                    _ => {}
                }
            }
            let secs = since.map_or(1.0, |s| s.elapsed().as_secs_f64());
            (
                start,
                frames as f64 / secs,
                bytes as f64 * 8.0 / secs / 1e6,
                first,
            )
        })
    };
    // A frame rate the card gives, not the default 30.
    control
        .try_send(json!({"type": "quality", "preset": "balanced", "fps": 60, "i444": false}))
        .unwrap();
    // Auto: the first codec both sides have (the GPU's where there is
    // one), as the host chooses.
    let (decode, _) = video::decodable(true);
    let encodes = video::encodable();
    let auto = video::choose(&decode, &[], false, video::hevc_hardware())
        .into_iter()
        .find(|c| encodes.contains(&c.codec))
        .map_or("vp9-sw", |c| c.codec);
    let (start, fps, mbps, _) = measure(queue.clone(), auto).await.unwrap();
    println!("encoded: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
    assert_eq!(start["codec"], auto, "{start}");
    assert!(fps > 1.0);
    control
        .try_send(json!({"type": "input", "event": {"kind": "pointer", "action": "move", "x": 0.5, "y": 0.5}}))
        .unwrap();
    control
        .try_send(json!({"type": "codec", "codec": crate::kvm::RAW}))
        .unwrap();
    let (start, fps, mbps, first) = measure(queue.clone(), crate::kvm::RAW).await.unwrap();
    println!("raw: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
    assert_eq!(start["codec"], crate::kvm::RAW, "{start}");
    let mut rgba = Vec::new();
    let size = crate::kvm::JpegDecoder.decode(&first, &mut rgba).unwrap();
    assert_eq!(
        size,
        Some((
            start["width"].as_u64().unwrap() as u32,
            start["height"].as_u64().unwrap() as u32
        ))
    );
    assert_eq!(session(&controller, id)["state"], "connected");
    // This computer's own GUI: refused while the controller uses it,
    // then taking it over; Auto is Raw there.
    assert_eq!(local_kvm(&host, false).err().as_deref(), Some(KVM_IN_USE));
    let (local, work) = local_kvm(&host, true).map_err(|e| e.to_string()).unwrap();
    tokio::spawn(work);
    let until = Instant::now() + Duration::from_secs(10);
    while session(&host, local)["state"] != "connected" && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&host, local)["state"], "connected");
    let (own, own_control) = host.sessions.media(local).unwrap();
    own_control
        .try_send(json!({"type": "quality", "preset": "balanced", "fps": 60, "i444": false}))
        .unwrap();
    own_control
        .try_send(json!({"type": "codec", "codec": "auto"}))
        .unwrap();
    let (start, fps, mbps, _) = measure(own, crate::kvm::RAW).await.unwrap();
    println!("local: {start} at {fps:.1} fps, {mbps:.1} Mbit/s");
    assert_eq!(start["codec"], crate::kvm::RAW, "{start}");
    assert_ne!(session(&controller, id)["state"], "connected", "taken over");
    host.sessions.close(local).unwrap();
}

/// This computer's own NanoKVM needs its devices chosen (not offered);
/// while it is opening or open, controllers asking for it are busy.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_local_nanokvm_and_controllers_exclude_each_other() {
    let host = host_with(vec![Permission::UseNanokvm]);
    assert!(local_kvm(&host, false).is_err(), "no devices chosen");
    let gone = if cfg!(windows) {
        "COM250"
    } else {
        "/dev/kyokai-no-such-port"
    };
    host.access
        .set_nanokvm(crate::kvm::Settings {
            on: true,
            video: "card".into(),
            serial: gone.into(),
            layout: Default::default(),
        })
        .unwrap();
    // Opening (its work not run): listed as connecting, and local.
    let (id, _work) = local_kvm(&host, false).map_err(|e| e.to_string()).unwrap();
    let listed = host.sessions.list();
    let own = listed
        .as_array()
        .unwrap()
        .iter()
        .find(|e| e["id"] == id)
        .unwrap();
    assert_eq!(own["service"], "nanokvm");
    assert_eq!(own["device_id"], host.identity.device_id());
    let controller = device("1.0.1");
    let (s, asked) = open(&host, &controller).await;
    assert_eq!(s["failure"], json!({"refused": "busy"}), "{s}");
    assert!(!asked);
    // Its work runs: the serial port does not open within the wait,
    // and it fails as down, after which nothing is busy.
    host.sessions.end(id, None);
    let (id, work) = local_kvm(&host, false).map_err(|e| e.to_string()).unwrap();
    work.await;
    assert_eq!(
        session(&host, id)["failure"],
        json!({"refused": "service-down"})
    );
    assert!(!host.sessions.local_kvm());
}

/// Offering the NanoKVM lets a correct password or a sign-in key in
/// without asking (as the host's user expects of "offer"); taking the
/// offer back takes the grant with it.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn offering_the_nanokvm_grants_it_with_a_password() {
    let host = host_with(vec![Permission::ViewScreen]);
    let gone = if cfg!(windows) {
        "COM250"
    } else {
        "/dev/kyokai-no-such-port"
    };
    let offer = |on| crate::kvm::Settings {
        on,
        video: "card".into(),
        serial: gone.into(),
        layout: Default::default(),
    };
    host.access.set_nanokvm(offer(true)).unwrap();
    assert!(
        host.access
            .password_grants()
            .contains(&Permission::UseNanokvm)
    );
    // Admitted by the password, nobody asked; the serial port that does
    // not open then refuses it as down.
    let controller = device("1.0.1");
    let (s, asked) = open(&host, &controller).await;
    assert!(!asked);
    assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
    // A sign-in key is admitted the same way, with no password.
    let kept = crate::keys::add_login(
        controller.access.secrets(),
        "",
        &STANDARD.encode([7u8; 32]),
        Some(crate::keys::KeyType::MlDsa65),
    )
    .unwrap();
    crate::keys::add_authorized(
        host.access.secrets(),
        "laptop",
        kept["public"].as_str().unwrap(),
    )
    .unwrap();
    let (s, asked) = open_with(&host, &controller, "").await;
    assert!(!asked, "a key asked the host's user: {s}");
    assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
    host.access.set_nanokvm(offer(false)).unwrap();
    // Taken back: it is down again, before anyone is asked, and the
    // grant is gone with it.
    let (s, asked) = open_with(&host, &controller, "").await;
    assert!(!asked);
    assert_eq!(s["failure"], json!({"refused": "service-down"}), "{s}");
    assert!(
        !host
            .access
            .password_grants()
            .contains(&Permission::UseNanokvm)
    );
    assert!(
        host.access
            .password_grants()
            .contains(&Permission::ViewScreen)
    );
}

/// `use-nanokvm` never reaches a host that did not announce `nanokvm`
/// (an older host ends a session on a name it does not know).
#[test]
fn the_permission_needs_its_feature() {
    let want = [Permission::ViewScreen, Permission::UseNanokvm];
    assert_eq!(
        crate::access::wire_want(&want, &Peer::default()),
        vec![Permission::ViewScreen]
    );
    let peer = Peer {
        features: vec![feature::NANOKVM.into()],
    };
    assert_eq!(crate::access::wire_want(&want, &peer), want.to_vec());
}

/// The viewer's presets reach RustDesk's QoS as its own client sends
/// them: the custom percentage in the bits above the low byte, kept in
/// the slider's range.
#[test]
fn quality_presets_as_rustdesk_takes_them() {
    for (preset, custom, want) in [
        ("best", 0, Some(4)),
        ("balanced", 0, Some(3)),
        ("speed", 0, Some(2)),
        ("custom", 50, Some(50 << 8)),
        ("custom", 0, Some(10 << 8)),
        ("custom", 9999, Some(2000 << 8)),
        ("sharper", 0, None),
    ] {
        assert_eq!(
            image_quality(preset, custom).map(|(_, q)| q),
            want,
            "{preset} {custom}"
        );
    }
}

/// Sharper favours software while video remains decodable with a
/// restricted codec offer. Manual codec and full colour keep precedence.
#[test]
fn desktop_presets_respect_codec_and_colour_choices() {
    let mut codecs = (
        vec!["hevc".into(), "h264".into(), "vp9-sw".into(), "av1".into()],
        vec!["vp9-sw".into()],
    );
    for (name, first) in [
        ("best", "av1"),
        ("balanced", "hevc"),
        ("speed", "hevc"),
        ("custom", "hevc"),
    ] {
        let (preset, _) = image_quality(name, 50).unwrap();
        let choices = pick(&codecs, preset, false, true, None, false);
        assert_eq!(choices[0].codec, first);
        assert_eq!(
            pick(&codecs, preset, false, true, Some("h264"), false)[0].codec,
            "h264"
        );
        let colour = pick(&codecs, preset, true, true, None, false)[0];
        assert_eq!((colour.codec, colour.i444), ("vp9-sw", true));
    }
    let sharper = video::Preset::Sharper;
    codecs.0.pop();
    assert_eq!(
        pick(&codecs, sharper, false, true, None, false)[0].codec,
        "vp9-sw"
    );
    codecs.0.pop();
    assert_eq!(
        pick(&codecs, sharper, false, true, None, false)[0].codec,
        "hevc"
    );
}

/// Raw goes first only on a NanoKVM host that can send it, when the
/// viewer chose it and decodes it; Auto never picks it.
#[test]
fn raw_only_when_chosen() {
    let raw = crate::kvm::RAW;
    let decodes = (vec!["vp8".to_string(), raw.to_string()], Vec::new());
    let first = |preferred: Option<&str>, here: bool| {
        pick(
            &decodes,
            video::Preset::Balanced,
            false,
            false,
            preferred,
            here,
        )
        .first()
        .map(|c| c.codec)
    };
    assert_eq!(first(Some(raw), true), Some(raw));
    assert_eq!(first(None, true), Some("vp8"));
    assert_eq!(first(Some(raw), false), Some("vp8"));
    let no_raw = (vec!["vp8".to_string()], Vec::new());
    assert_eq!(
        pick(
            &no_raw,
            video::Preset::Balanced,
            false,
            false,
            Some(raw),
            true
        )[0]
        .codec,
        "vp8"
    );
}
