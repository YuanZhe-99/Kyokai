use super::*;

/// A writer like EasyTier's TCP stream, whose flush waits until the
/// peer acknowledged everything: it never does here.
struct AckFlush(Vec<u8>);

impl AsyncWrite for AckFlush {
    fn poll_write(
        mut self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
        b: &[u8],
    ) -> std::task::Poll<std::io::Result<usize>> {
        self.0.extend_from_slice(b);
        std::task::Poll::Ready(Ok(b.len()))
    }
    fn poll_flush(
        self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::task::Poll::Pending
    }
    fn poll_shutdown(
        self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        std::task::Poll::Pending
    }
}

/// A host's end of a connection that can drop without the host noticing:
/// once cut, the other end sees it close while the host's reads wait
/// forever and its writes vanish (a network gone, not yet timed out).
#[derive(Clone)]
struct Stall(Arc<Mutex<Option<tokio::io::DuplexStream>>>);

impl Stall {
    fn cut(&self) {
        *self.0.lock().unwrap() = None;
    }
}

impl AsyncRead for Stall {
    fn poll_read(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        buf: &mut tokio::io::ReadBuf<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        match self.0.lock().unwrap().as_mut() {
            Some(s) => std::pin::Pin::new(s).poll_read(cx, buf),
            None => std::task::Poll::Pending,
        }
    }
}

impl AsyncWrite for Stall {
    fn poll_write(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
        b: &[u8],
    ) -> std::task::Poll<std::io::Result<usize>> {
        match self.0.lock().unwrap().as_mut() {
            Some(s) => std::pin::Pin::new(s).poll_write(cx, b),
            None => std::task::Poll::Ready(Ok(b.len())),
        }
    }
    fn poll_flush(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        match self.0.lock().unwrap().as_mut() {
            Some(s) => std::pin::Pin::new(s).poll_flush(cx),
            None => std::task::Poll::Ready(Ok(())),
        }
    }
    fn poll_shutdown(
        self: std::pin::Pin<&mut Self>,
        cx: &mut std::task::Context<'_>,
    ) -> std::task::Poll<std::io::Result<()>> {
        match self.0.lock().unwrap().as_mut() {
            Some(s) => std::pin::Pin::new(s).poll_shutdown(cx),
            None => std::task::Poll::Ready(Ok(())),
        }
    }
}

/// Writing a frame never waits for the peer's acknowledgement: with
/// EasyTier's flush that allowed one message per round trip, which
/// starved video and sound and stalled the session.
#[tokio::test]
async fn frames_do_not_wait_for_acknowledgement() {
    let mut w = AckFlush(Vec::new());
    for _ in 0..100 {
        tokio::time::timeout(Duration::from_millis(100), write_frame(&mut w, b"sound"))
            .await
            .expect("a frame write waited for the peer")
            .unwrap();
    }
    assert_eq!(w.0.len(), 100 * (2 + 5));
}

/// A short RTT only accelerates recovery after a complete blackout on
/// a modern transport, never a slow relay or a legacy host.
#[test]
fn desktop_control_ping_grace_tracks_the_path() {
    for (grace, rtt, receiving, ms) in [
        (SILENT, 32, false, 1000),
        (SILENT, 150, false, 1500),
        (SILENT, 270, false, 2000),
        (SILENT, 0, false, 2000),
        (SILENT, 32, true, 2000),
        (SILENT_OLD, 32, false, 6000),
    ] {
        assert_eq!(
            ping_timeout(grace, rtt, receiving),
            Duration::from_millis(ms)
        );
    }
}

/// A person's recent input lifts the frame rate to the viewer's cap only
/// while the path is uncongested (low delay, low queue, QoS not congested,
/// low writer backlog); lowering the cap always clamps the output.
#[test]
fn input_lifts_the_frame_rate() {
    let now = Some(Instant::now());
    let old = Instant::now().checked_sub(INPUT_BOOST + Duration::from_secs(1));
    for (qos, cap, at, delay, queue, congested, backlog, want) in [
        (15, 30, now, 20, 0, false, 0, 30),
        (15, 60, now, 20, 0, false, 0, 60),
        (15, 240, now, 20, 10, false, 0, 240),
        (15, 30, now, BOOST_DELAY_MS, 0, false, 0, 15),
        (15, 240, now, 40, 40, false, 0, 15), // excess queue suppresses boost
        (15, 240, now, 40, 0, true, 0, 15),   // QoS congestion suppresses boost
        (15, 240, now, 20, 0, false, 300 << 10, 15), // writer backlog suppresses boost
        (15, 30, old, 20, 0, false, 0, 15),
        (15, 30, None, 20, 0, false, 0, 15),
        (30, 10, now, 20, 0, false, 0, 10), // lower cap clamps immediately
    ] {
        assert_eq!(
            boosted(qos, cap, at, delay, queue, congested, backlog),
            want,
            "{qos} {cap} {delay} {queue} {congested} {backlog}"
        );
    }
}

/// The viewer's sound request crosses as `{"type": "audio", on}`.
#[test]
fn the_sound_request_crosses_by_name() {
    let m: Message = serde_json::from_str(r#"{"type":"audio","on":false}"#).unwrap();
    assert!(matches!(m, Message::Audio { on: false }));
    assert_eq!(
        serde_json::to_value(Message::Audio { on: true }).unwrap(),
        json!({"type": "audio", "on": true})
    );
}

#[test]
fn only_a_version_from_an_incompatible_host_is_kept() {
    for (v, ok) in [
        ("0.1.2", true),
        ("1.0.0-beta.1", true),
        ("", false),
        ("v0.1.2", false),
        ("0.1.2 please update", false),
        ("0.1.2\nnext", false),
        ("1234567890123456789012345", false),
    ] {
        assert_eq!(is_version(v), ok, "{v:?}");
    }
}
use crate::store::Secrets;

/// A test device with an empty clipboard.
pub(crate) fn device(version: &str) -> Arc<Ctx> {
    device_full(Arc::default(), version)
}

/// A device whose clipboard is `board`. A password grants nothing
/// without asking, so every login here is confirmed unless a test
/// sets the password grants.
fn device_full(board: crate::clipboard::fake::Board, version: &str) -> Arc<Ctx> {
    let secrets = Arc::new(Secrets::memory());
    let access = Access::load(secrets.clone()).unwrap();
    access.set_password_grants(Vec::new()).unwrap();
    let dir = TestDir::new();
    Arc::new(Ctx {
        clipboard: crate::clipboard::fake::opener(board),
        identity: Arc::new(Identity::load_or_create(&secrets).unwrap()),
        access: Arc::new(access),
        sessions: Arc::new(Sessions::default()),
        watching: Arc::default(),
        version: version.into(),
        about: Mutex::new(crate::about::Local::load(&dir.0, None)),
        test_dir: Some(dir),
    })
}

/// Owns one session test folder and everything the test puts in it.
pub(crate) struct TestDir(std::path::PathBuf);

impl TestDir {
    /// Claims a fresh directory without touching any existing entry.
    fn new() -> Self {
        loop {
            let nonce = getrandom::u64().unwrap();
            let dir = std::env::temp_dir().join(format!("kyokai-session-{nonce:016x}"));
            match std::fs::create_dir(&dir) {
                Ok(()) => return Self(dir),
                Err(e) if e.kind() == std::io::ErrorKind::AlreadyExists => continue,
                Err(e) => panic!("create session test folder: {e}"),
            }
        }
    }

    /// Creates a source folder for one side of a file transfer.
    fn folder(&self, name: &str) -> std::path::PathBuf {
        let dir = self.0.join(name);
        std::fs::create_dir(&dir).unwrap();
        dir
    }
}

impl Drop for TestDir {
    /// Removes the owned tree even when a test unwinds.
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

/// A surviving context can still save state, and the last one removes it.
#[test]
fn device_state_lasts_until_the_last_context_is_dropped() {
    let ctx = device("1.0.0");
    let dir = ctx.test_dir.as_ref().unwrap().0.clone();
    let last = ctx.clone();
    drop(ctx);
    last.about.lock().unwrap().set(None, Some(true)).unwrap();
    assert!(dir.join("device.json").is_file());
    drop(last);
    assert!(!dir.try_exists().unwrap());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn connect_without_asking_and_the_accepted_passwords_decide_admission() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    {
        let mut slots = host.access.slots.lock().unwrap();
        let key = host.identity.public_key();
        slots.set_temporary("k7mq2xpa", &key).unwrap();
        slots
            .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
            .unwrap();
    }
    // What a password grants without asking (the test devices grant
    // nothing by default).
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    let dialed = host.identity.device_id();
    let view = vec![Permission::ViewScreen];
    let try_pw = |pw: &'static str, decide: Option<Vec<Permission>>| {
        let (host, controller, dialed, view) = (
            host.clone(),
            controller.clone(),
            dialed.clone(),
            view.clone(),
        );
        async move {
            let id = attempt_with(&host, &controller, &dialed, pw, decide, view).await;
            let s = session(&controller, id);
            if s["state"] == "connected" {
                controller.sessions.close(id).unwrap();
            }
            s
        }
    };
    // Nobody at the computer (Background service): the permanent
    // password admits, Connect without asking being on by default,
    // with what a password grants; the temporary one finds nobody.
    host.access.set_serve(Serve::Unattended);
    let s = try_pw("long-lived-pw", None).await;
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    assert_eq!(
        try_pw("k7mq2xpa", None).await["failure"],
        json!({"refused": "absent"})
    );
    // Turned off, even the permanent password finds nobody to ask.
    host.access.set_without_asking(false).unwrap();
    assert_eq!(
        try_pw("long-lived-pw", None).await["failure"],
        json!({"refused": "absent"})
    );
    // With someone there, a correct password asks (and is denied here).
    host.access.set_serve(Serve::All);
    assert_eq!(
        try_pw("k7mq2xpa", None).await["failure"],
        json!({"refused": "denied"})
    );
    // Only the permanent password accepted: the temporary one is wrong.
    host.access.set_without_asking(true).unwrap();
    host.access
        .set_password_mode(crate::access::PasswordMode::Permanent)
        .unwrap();
    assert_eq!(
        try_pw("k7mq2xpa", None).await["failure"],
        json!({"refused": "password"})
    );
    assert_eq!(try_pw("long-lived-pw", None).await["state"], "connected");
    // A host that serves no one refuses even the permanent password.
    host.access.set_serve(Serve::None);
    assert_eq!(
        try_pw("long-lived-pw", None).await["failure"],
        json!({"refused": "absent"})
    );
}

/// A host that stops (its user quits Kyokai) says goodbye: the
/// controller's session ends at once, closed, instead of waiting for the
/// connection to time out and then trying to resume it.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_stopping_host_ends_the_controllers_session() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    {
        let mut slots = host.access.slots.lock().unwrap();
        let key = host.identity.public_key();
        slots
            .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
            .unwrap();
    }
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host.access.set_serve(Serve::Unattended);
    let dialed = host.identity.device_id();
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "long-lived-pw",
        None,
        vec![Permission::ViewScreen],
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    // The host marks its side connected on its own task.
    let until = Instant::now() + Duration::from_secs(2);
    while !host.sessions.any_connected() && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert!(host.sessions.any_connected());
    host.sessions.close_all();
    let until = Instant::now() + Duration::from_secs(2);
    while session(&controller, id)["state"] == "connected" && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    let s = session(&controller, id);
    assert_eq!(s["state"], "closed", "{s}");
    // The host unmarks its side on its own task too.
    let until = Instant::now() + Duration::from_secs(2);
    while host.sessions.any_connected() && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert!(!host.sessions.any_connected());
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_password_admits_within_its_grants_and_a_request_without_one_asks() {
    use Permission::*;
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    host.access
        .set_password_grants(vec![ViewScreen, ControlInput])
        .unwrap();
    let dialed = host.identity.device_id();
    // Within the grants: in at once (an open confirmation would be
    // denied here).
    let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen", "control-input"]));
    controller.sessions.close(id).unwrap();
    // More than the grants: the host's user is asked and chooses.
    let want = vec![ViewScreen, UseSsh];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(vec![ViewScreen]),
        want,
    )
    .await;
    let s = session(&controller, id);
    assert_eq!(s["granted"], json!(["view-screen"]), "{s}");
    controller.sessions.close(id).unwrap();
    // Without a password: asked, and allowed with what the user chose;
    // the host learns who asks.
    let id = attempt(&host, &controller, &dialed, "", Some(vec![ViewScreen])).await;
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    let hosted = host
        .sessions
        .list()
        .as_array()
        .unwrap()
        .last()
        .unwrap()
        .clone();
    assert_eq!(hosted["peer"], json!(controller.about()));
    controller.sessions.close(id).unwrap();
    // A denied request counts as a failed login: the fifth blocks the
    // address.
    for _ in 0..crate::access::FAILS_PER_ADDRESS {
        let id = attempt(&host, &controller, &dialed, "", None).await;
        assert_eq!(
            session(&controller, id)["failure"],
            json!({"refused": "denied"})
        );
    }
    let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "rate-limited"})
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn names_cross_only_after_the_login() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.about
        .lock()
        .unwrap()
        .set(Some("Living room"), None)
        .unwrap();
    controller
        .about
        .lock()
        .unwrap()
        .set(Some("Laptop"), None)
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    // A wrong password learns nothing, and tells nothing.
    let stranger = device("1.0.2");
    stranger
        .about
        .lock()
        .unwrap()
        .set(Some("Stranger"), None)
        .unwrap();
    let id = attempt(&host, &stranger, &dialed, "wrong-one", None).await;
    assert_eq!(session(&stranger, id)["peer"]["name"], "");
    let hosts = host.sessions.list();
    assert!(
        hosts
            .as_array()
            .unwrap()
            .iter()
            .all(|e| e["peer"]["name"] == ""),
        "the host kept a name from a failed login"
    );
    let view = vec![Permission::ViewScreen];
    let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(view)).await;
    assert_eq!(session(&controller, id)["state"], "connected");
    assert_eq!(session(&controller, id)["peer"]["name"], "Living room");
    assert_eq!(controller.access.recent()[0].1.about.name, "Living room");
    let trusted = host.access.trusted();
    assert_eq!(trusted.values().next().unwrap().about.name, "Laptop");
    let hosts = host.sessions.list();
    assert!(
        hosts
            .as_array()
            .unwrap()
            .iter()
            .any(|e| e["state"] == "connected" && e["peer"]["name"] == "Laptop")
    );
}

/// A host offers its session actions only to a controller that may
/// control input; the user mode cannot send Ctrl+Alt+Del. (Locking and
/// blocking would act on this machine's desktop and are not run here.)
#[cfg(windows)]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn session_actions_are_offered_with_control_input_only() {
    for (granted, offered) in [
        (vec![Permission::ViewScreen, Permission::ControlInput], true),
        (vec![Permission::ViewScreen], false),
    ] {
        let host = device("1.0.0");
        let controller = device("1.0.1");
        host.access
            .slots
            .lock()
            .unwrap()
            .set_temporary("k7mq2xpa", &host.identity.public_key())
            .unwrap();
        let dialed = host.identity.device_id();
        let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(granted)).await;
        let (queue, _) = controller.sessions.media(id).unwrap();
        let until = Instant::now() + Duration::from_secs(3);
        let mut actions = None;
        while actions.is_none() && Instant::now() < until {
            if let Ok(p) = queue.pop(Duration::from_millis(200))
                && p[0] == media::packet::ACTIONS
            {
                actions = Some(serde_json::from_slice::<Value>(&p[1..]).unwrap());
            }
        }
        match (offered, actions) {
            (true, Some(a)) => assert_eq!(
                a,
                json!({"ctrl_alt_del": false, "blocked": false, "privacy": false})
            ),
            (false, None) => {}
            (_, a) => panic!("offered {offered}, got {a:?}"),
        }
        controller.sessions.close(id).unwrap();
    }
}

/// A Map-mode key travels from the controller's GUI through the session
/// to the host's injector by scan code, press and release. (The
/// injector's test sink records instead of injecting.)
#[cfg(windows)]
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn map_mode_keys_reach_the_host_by_scan_code() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let granted = vec![Permission::ViewScreen, Permission::ControlInput];
    let id = attempt(&host, &controller, &dialed, "k7mq2xpa", Some(granted)).await;
    assert_eq!(session(&controller, id)["state"], "connected");
    let (_, control) = controller.sessions.media(id).unwrap();
    // Right Ctrl (extended) and D, which no other test presses.
    let ours = |s: &(u16, u16, u32, usize)| s.2 & 0x8 != 0 && matches!(s.1, 0x1D | 0x20);
    for (code, down) in [(0xE01D, true), (0x20, true), (0x20, false), (0xE01D, false)] {
        let event = json!({"kind": "scan", "code": code, "down": down});
        control
            .send(json!({"type": "input", "event": event}))
            .await
            .unwrap();
    }
    let until = Instant::now() + Duration::from_secs(3);
    let mut sent = Vec::new();
    while sent.len() < 4 && Instant::now() < until {
        sent.extend(crate::input::take_sent(ours));
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    // The injector drops presses while a Kyokai window is in front (its
    // releases always pass, so nothing stays held): nothing to compare.
    if sent.iter().all(|s| s.2 & 0x2 != 0) {
        controller.sessions.close(id).unwrap();
        return;
    }
    let tag = crate::input::INJECTED_TAG;
    assert_eq!(
        sent,
        [
            (0, 0x1D, 0x8 | 0x1, tag),
            (0, 0x20, 0x8, tag),
            (0, 0x20, 0x8 | 0x2, tag),
            (0, 0x1D, 0x8 | 0x1 | 0x2, tag),
        ]
    );
    controller.sessions.close(id).unwrap();
}

#[test]
fn session_actions_have_wire_names() {
    for (action, name) in [
        (SessionAction::Lock, "lock"),
        (SessionAction::CtrlAltDel, "ctrl-alt-del"),
        (SessionAction::Block, "block"),
        (SessionAction::Unblock, "unblock"),
        (SessionAction::PrivacyOn, "privacy-on"),
        (SessionAction::PrivacyOff, "privacy-off"),
        (SessionAction::Wake, "wake"),
    ] {
        let m = serde_json::to_value(Message::Action { action }).unwrap();
        assert_eq!(m, json!({"type": "action", "action": name}));
    }
}

fn state(ctx: &Ctx) -> Value {
    ctx.sessions.list()[0].clone()
}

/// Runs one session over an in-memory pipe and lets `decide` answer the
/// host's confirmation.
pub(super) async fn attempt(
    host: &Arc<Ctx>,
    controller: &Arc<Ctx>,
    dialed: &str,
    password: &str,
    decide: Option<Vec<Permission>>,
) -> u64 {
    let want = vec![Permission::ViewScreen, Permission::ControlInput];
    attempt_with(host, controller, dialed, password, decide, want).await
}

/// `attempt`, asking for `want`.
pub(super) async fn attempt_with(
    host: &Arc<Ctx>,
    controller: &Arc<Ctx>,
    dialed: &str,
    password: &str,
    decide: Option<Vec<Permission>>,
    want: Vec<Permission>,
) -> u64 {
    attempt_remembering(
        host,
        controller,
        dialed,
        password,
        decide,
        want,
        Remember::default(),
    )
    .await
}

/// `attempt_with`, doing `remember` with the password.
async fn attempt_remembering(
    host: &Arc<Ctx>,
    controller: &Arc<Ctx>,
    dialed: &str,
    password: &str,
    decide: Option<Vec<Permission>>,
    want: Vec<Permission>,
    remember: Remember,
) -> u64 {
    let (a, b) = tokio::io::duplex(1 << 16);
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    tokio::spawn(serve(host.clone(), b, from));
    let (id, stop) = begin(controller, dialed, remember);
    let c = controller.clone();
    let (dialed_owned, password) = (
        dialed.to_owned(),
        zeroize::Zeroizing::new(password.to_owned()),
    );
    tokio::spawn(async move {
        // As the dialer does: a wrong or changed device key ends the
        // attempt here.
        match connect(c.clone(), id, stop, a, dialed_owned, password, want, None).await {
            Outcome::WrongDevice => give_up(&c, id, Failure::WrongDevice),
            Outcome::KeyChanged => give_up(&c, id, Failure::KeyChanged),
            _ => {}
        }
    });
    for _ in 0..200 {
        tokio::time::sleep(Duration::from_millis(20)).await;
        let open = host.access.pending();
        if let Some(q) = open.as_array().and_then(|a| a.first()) {
            let qid = q["id"].as_u64().unwrap();
            host.access.decide(qid, decide.clone()).unwrap();
            break;
        }
        let s = session(controller, id);
        if s["state"] != "connecting" && s["state"] != "confirming" {
            break;
        }
    }
    for _ in 0..200 {
        let s = controller.sessions.list();
        let s = s
            .as_array()
            .unwrap()
            .iter()
            .find(|e| e["id"] == id)
            .unwrap()
            .clone();
        if s["state"] != "connecting" && s["state"] != "confirming" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    id
}

pub(super) fn session(ctx: &Ctx, id: u64) -> Value {
    ctx.sessions
        .list()
        .as_array()
        .unwrap()
        .iter()
        .find(|e| e["id"] == id)
        .unwrap()
        .clone()
}

/// Regression: an older 1.1.x controller requesting only discontinued AI
/// permissions (`"want": ["run-ai-task"]`) filters down to an empty `want`
/// and must be refused with `Refusal::Denied` rather than vacuously admitted.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn legacy_ai_only_want_is_refused_cleanly() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    let (mut a, b) = tokio::io::duplex(1 << 16);
    let from = Source {
        network: 1,
        ip: std::net::IpAddr::V4(std::net::Ipv4Addr::LOCALHOST),
    };
    let server = tokio::spawn(serve(host.clone(), b, from));
    let (mut chs, cstatic) = noise(true).unwrap();
    let mut cbuf = vec![0u8; MAX_FRAME];
    let n = chs.write_message(&[], &mut cbuf).unwrap();
    write_frame(&mut a, &cbuf[..n]).await.unwrap();
    let f2 = read_frame(&mut a).await.unwrap();
    let n = chs.read_message(&f2, &mut cbuf).unwrap();
    let _: HostHello = serde_json::from_slice(&cbuf[..n]).unwrap();
    let raw_client = json!({
        "protocol": PROTOCOL,
        "version": "1.1.6",
        "device_key": STANDARD.encode(controller.identity.public_key()),
        "signature": sign_static(&controller.identity, &cstatic),
        "want": ["run-ai-task"],
        "requests": null,
    });
    let n = chs
        .write_message(&serde_json::to_vec(&raw_client).unwrap(), &mut cbuf)
        .unwrap();
    write_frame(&mut a, &cbuf[..n]).await.unwrap();
    let mut transport = Transport::Classical(chs.into_transport_mode().unwrap());
    let f4 = read_frame(&mut a).await.unwrap();
    let n = transport.read_message(&f4, &mut cbuf).unwrap();
    let verdict: Verdict = serde_json::from_slice(&cbuf[..n]).unwrap();
    assert!(!verdict.accepted);
    assert_eq!(verdict.reason, Some(Refusal::Denied));
    drop(a);
    let _ = server.await;
}

// Multithreaded: the test waits for media with a blocking pop, which
// must not stop the session tasks.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_right_password_and_a_confirmation_connect() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let id = attempt(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(vec![Permission::ViewScreen]),
    )
    .await;
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    assert_eq!(s["peer_version"], "1.0.0");
    assert_eq!(s["peer_source"], SOURCE_URL);
    assert_eq!(state(&host)["state"], "connected");
    // Video flows: the stream description, then whole frames: the screen
    // through H.264 where this machine can capture, else the test pattern.
    let (queue, _) = controller.sessions.media(id).unwrap();
    // The host's codec offer, whether input is paused, its stats and
    // pointer may come first: they go ahead of the video.
    let start = loop {
        let p = queue.pop(Duration::from_secs(5)).unwrap();
        if p[0] == media::packet::VIDEO_START {
            break p;
        }
        assert_ne!(
            p[0],
            media::packet::FRAME,
            "a frame before the stream's description"
        );
    };
    let v: media::VideoStart = serde_json::from_slice(&start[1..]).unwrap();
    // The host's QoS stats and pointer arrive between frames; the test
    // wants frames.
    let mut stats = 0;
    let frame = loop {
        let p = queue.pop(Duration::from_secs(5)).unwrap();
        if p[0] == media::packet::STATS {
            stats += 1;
            continue;
        }
        if matches!(
            p[0],
            media::packet::CURSOR | media::packet::DISPLAYS | media::packet::INPUT
        ) {
            continue;
        }
        break p;
    };
    assert_eq!(frame[0], media::packet::FRAME);
    // Within two seconds a stats report (delay, frame rate, bitrate) arrives.
    let until = Instant::now() + Duration::from_secs(3);
    while stats == 0 && Instant::now() < until {
        if let Ok(p) = queue.pop(Duration::from_millis(200)) {
            stats += (p[0] == media::packet::STATS) as usize;
        }
    }
    assert!(stats > 0, "no QoS stats from the host");
    match v.codec.as_str() {
        "raw-rgba" => assert_eq!(frame.len(), 1 + 1 + 8 + 320 * 180 * 4),
        "h264" | "hevc" | "vp9" | "vp9-sw" | "av1" | "vp8" => assert_eq!(
            frame[1] & media::KEY_FRAME,
            media::KEY_FRAME,
            "a stream starts with a key frame"
        ),
        other => panic!("unexpected codec {other}"),
    }
    // The host now trusts the controller; the controller pinned the host.
    assert_eq!(host.access.trusted().len(), 1);
    assert!(controller.access.known_host(&dialed).is_some());
    // Closing from the controller ends both sides.
    controller.sessions.close(id).unwrap();
    let until = Instant::now() + Duration::from_secs(5);
    while (session(&controller, id)["state"] != "closed" || state(&host)["state"] != "closed")
        && Instant::now() < until
    {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&controller, id)["state"], "closed");
    assert_eq!(state(&host)["state"], "closed");
}

#[tokio::test]
async fn refusals_are_named() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let id = attempt(&host, &controller, &dialed, "wrong", None).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "password"})
    );
    let id = attempt(&host, &controller, &dialed, "k7mq2xpa", None).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "denied"})
    );
    let id = attempt(&host, &controller, "100000002", "k7mq2xpa", None).await;
    assert_eq!(session(&controller, id)["failure"], "wrong-device");
}

/// A password is kept only after a login the host accepts, and a kept
/// one the host refuses (it changed) is forgotten.
#[tokio::test]
async fn saved_passwords_are_kept_on_success_and_forgotten_when_refused() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::ViewScreen];
    let save = Remember {
        save: true,
        saved: false,
    };
    // A refused password is not kept.
    let id = attempt_remembering(
        &host,
        &controller,
        &dialed,
        "wrong-one",
        None,
        want.clone(),
        save,
    )
    .await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "password"})
    );
    assert!(controller.access.saved_password(&dialed).is_none());
    // An accepted one is.
    let id = attempt_remembering(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want.clone(),
        save,
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    assert_eq!(
        controller.access.saved_password(&dialed).unwrap().as_str(),
        "k7mq2xpa"
    );
    // The host's password changes: the kept one is refused and forgotten.
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("n3wpassw", &host.identity.public_key())
        .unwrap();
    let used = Remember {
        save: false,
        saved: true,
    };
    let id = attempt_remembering(&host, &controller, &dialed, "k7mq2xpa", None, want, used).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "password"})
    );
    assert!(controller.access.saved_password(&dialed).is_none());
}

#[tokio::test]
async fn a_dropped_session_resumes_without_a_new_login() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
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
    let (a, b) = tokio::io::duplex(1 << 16);
    let host_side = tokio::spawn(serve(host.clone(), b, from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let first = tokio::spawn(connect(
        controller.clone(),
        id,
        stop.clone(),
        a,
        dialed.clone(),
        zeroize::Zeroizing::new("k7mq2xpa".into()),
        vec![Permission::ViewScreen],
        None,
    ));
    let until = |want: &'static str| {
        let controller = controller.clone();
        async move {
            for _ in 0..200 {
                if session(&controller, id)["state"] == want {
                    return;
                }
                tokio::time::sleep(Duration::from_millis(20)).await;
            }
            panic!("never {want}: {}", session(&controller, id));
        }
    };
    for _ in 0..200 {
        if let Some(q) = host
            .access
            .pending()
            .as_array()
            .and_then(|a| a.first().cloned())
        {
            host.access
                .decide(
                    q["id"].as_u64().unwrap(),
                    Some(vec![Permission::ViewScreen]),
                )
                .unwrap();
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    until("connected").await;
    // The connection drops (the host side goes away).
    host_side.abort();
    let Outcome::Lost { token, .. } = first.await.unwrap() else {
        panic!("a dropped session should be resumable");
    };
    assert_eq!(session(&controller, id)["state"], "reconnecting");
    // A new connection resumes: no password check, no confirmation.
    let (a, b) = tokio::io::duplex(1 << 16);
    tokio::spawn(serve(host.clone(), b, from));
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        zeroize::Zeroizing::new("not the password".into()),
        vec![Permission::ViewScreen],
        Some(token),
    ));
    until("connected").await;
    assert_eq!(session(&controller, id)["granted"], json!(["view-screen"]));
    assert_eq!(host.access.pending(), json!([]));
}

/// A host that has not noticed its connection drop ends that session as
/// the controller resumes it, instead of keeping it (with its capture and
/// hardware encoder) until its idle limit: one host session is left
/// connected (regression: the resumed stream fell to the software
/// encoder).
#[tokio::test]
async fn a_resumed_session_ends_the_one_it_replaces() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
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
    // The host's connected sessions, by id.
    let connected_hosts = |ctx: &Ctx| -> Vec<u64> {
        ctx.sessions
            .list()
            .as_array()
            .unwrap()
            .iter()
            .filter(|e| e["role"] == "host" && e["state"] == "connected")
            .filter_map(|e| e["id"].as_u64())
            .collect()
    };
    let (a, b) = tokio::io::duplex(1 << 16);
    let line = Stall(Arc::new(Mutex::new(Some(b))));
    tokio::spawn(serve(host.clone(), line.clone(), from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    // Nothing asked for beyond the login: no capture in the test.
    let first = tokio::spawn(connect(
        controller.clone(),
        id,
        stop.clone(),
        a,
        dialed.clone(),
        zeroize::Zeroizing::new("k7mq2xpa".into()),
        Vec::new(),
        None,
    ));
    for _ in 0..200 {
        if session(&controller, id)["state"] == "connected" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    let old = connected_hosts(&host);
    assert_eq!(old.len(), 1);
    // The network drops: the controller sees it, the host does not.
    line.cut();
    let Outcome::Lost { token, .. } = first.await.unwrap() else {
        panic!("a dropped session should be resumable");
    };
    assert_eq!(connected_hosts(&host), old, "the host has not noticed");
    let (a, b) = tokio::io::duplex(1 << 16);
    tokio::spawn(serve(host.clone(), b, from));
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        zeroize::Zeroizing::new("not the password".into()),
        Vec::new(),
        Some(token),
    ));
    for _ in 0..200 {
        let now = connected_hosts(&host);
        if session(&controller, id)["state"] == "connected" && now.len() == 1 && now != old {
            return;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    panic!(
        "host sessions connected after the resume: {:?} (before: {old:?})",
        connected_hosts(&host)
    );
}

/// Waits for the next media packet of `kind`, skipping the others.
fn next_packet(queue: &media::Queue, kind: u8, what: &str) -> Value {
    let until = Instant::now() + Duration::from_secs(8);
    while Instant::now() < until {
        if let Ok(p) = queue.pop(Duration::from_millis(200))
            && p[0] == kind
        {
            return serde_json::from_slice(&p[1..]).unwrap_or(Value::Null);
        }
    }
    panic!("no {what} from the host");
}

// Multithreaded: the test waits for media with a blocking pop.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_viewer_s_choices_reach_the_host_and_survive_a_resume() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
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
    let (a, b) = tokio::io::duplex(1 << 20);
    let host_side = tokio::spawn(serve(host.clone(), b, from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let first = tokio::spawn(connect(
        controller.clone(),
        id,
        stop.clone(),
        a,
        dialed.clone(),
        zeroize::Zeroizing::new("k7mq2xpa".into()),
        vec![Permission::ViewScreen],
        None,
    ));
    for _ in 0..200 {
        if let Some(q) = host
            .access
            .pending()
            .as_array()
            .and_then(|a| a.first().cloned())
        {
            let id = q["id"].as_u64().unwrap();
            host.access
                .decide(id, Some(vec![Permission::ViewScreen]))
                .unwrap();
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    let (queue, control) = controller.sessions.media(id).unwrap();
    // The host offers what it can send: the software codecs at least.
    let offer = next_packet(&queue, media::packet::CODECS, "codec offer");
    let codecs: Vec<String> = serde_json::from_value(offer["codecs"].clone()).unwrap();
    assert!(codecs.iter().any(|c| c == "vp9-sw"), "{codecs:?}");
    // A frame-rate cap of 5 shows in the host's stats (it starts at 15).
    control
        .try_send(json!({"type": "quality", "preset": "balanced", "fps": 5, "i444": false}))
        .unwrap();
    let capped = |queue: &media::Queue| {
        let until = Instant::now() + Duration::from_secs(8);
        while Instant::now() < until {
            let stats = next_packet(queue, media::packet::STATS, "stats");
            if stats["fps"] == 5 {
                return true;
            }
        }
        false
    };
    assert!(capped(&queue), "the cap never reached the host");
    // Choosing a codec restarts the video in it (the test pattern where
    // this machine cannot capture). A description of the old stream sent
    // just before may still come first: it keeps its place among the
    // video's chunks (session::Out).
    control
        .try_send(json!({"type": "codec", "codec": "vp8"}))
        .unwrap();
    let until = Instant::now() + Duration::from_secs(8);
    loop {
        let start = next_packet(&queue, media::packet::VIDEO_START, "restarted video");
        if matches!(start["codec"].as_str(), Some("vp8" | "raw-rgba")) {
            break;
        }
        assert!(
            Instant::now() < until,
            "the video never restarted in vp8: {start}"
        );
    }
    // The hardware codec off: the controller names software codecs
    // only, and the host offers no other.
    control
        .try_send(json!({"type": "hardware", "on": false}))
        .unwrap();
    let soft = ["vp9-sw", "av1", "vp8", crate::kvm::RAW];
    let until = Instant::now() + Duration::from_secs(8);
    loop {
        let offer = next_packet(&queue, media::packet::CODECS, "software offer");
        let codecs: Vec<String> = serde_json::from_value(offer["codecs"].clone()).unwrap();
        if codecs.iter().all(|c| soft.contains(&c.as_str())) {
            assert!(codecs.iter().any(|c| c == "vp8"), "{codecs:?}");
            break;
        }
        assert!(Instant::now() < until, "still offered: {codecs:?}");
    }
    // The connection drops and resumes: the host gets the choices again
    // before the video starts.
    host_side.abort();
    let Outcome::Lost { token, .. } = first.await.unwrap() else {
        panic!("a dropped session should be resumable");
    };
    while queue.pop(Duration::from_millis(50)).is_ok() {}
    let (a, b) = tokio::io::duplex(1 << 20);
    tokio::spawn(serve(host.clone(), b, from));
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        zeroize::Zeroizing::new("not the password".into()),
        vec![Permission::ViewScreen],
        Some(token),
    ));
    let start = next_packet(&queue, media::packet::VIDEO_START, "resumed video");
    assert!(
        matches!(start["codec"].as_str(), Some("vp8" | "raw-rgba")),
        "{start}"
    );
    assert!(capped(&queue), "a resumed session lost the viewer's cap");
}

/// Regression: the host's wait for the controller's codecs stayed ready
/// once it had fired, and ran again whenever a recovery step dropped the
/// video before opening it again: the host opened the primary display
/// as for a controller that names no codecs (H.264 on Windows; on a Mac
/// none, the "no codec" placeholder for good). A recovery opens the
/// video again in the controller's codec.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_recovery_keeps_the_controller_s_codec() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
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
    let (a, b) = tokio::io::duplex(1 << 20);
    tokio::spawn(serve(host.clone(), b, from));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop.clone(),
        a,
        dialed,
        zeroize::Zeroizing::new("k7mq2xpa".into()),
        vec![Permission::ViewScreen],
        None,
    ));
    for _ in 0..200 {
        if let Some(q) = host
            .access
            .pending()
            .as_array()
            .and_then(|a| a.first().cloned())
        {
            let id = q["id"].as_u64().unwrap();
            host.access
                .decide(id, Some(vec![Permission::ViewScreen]))
                .unwrap();
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    let (queue, control) = controller.sessions.media(id).unwrap();
    // The controller decodes VP8 alone, which every host encodes (said
    // once the video runs: what a GUI sends before its session runs is
    // dropped).
    next_packet(&queue, media::packet::VIDEO_START, "video");
    control
        .try_send(json!({"type": "codecs", "decode": ["vp8"], "i444": []}))
        .unwrap();
    let until = Instant::now() + Duration::from_secs(8);
    loop {
        let start = next_packet(&queue, media::packet::VIDEO_START, "video in vp8");
        if start["codec"] == "vp8" {
            break;
        }
        // A machine that cannot capture shows the placeholder, which
        // takes no recovery step.
        if start["placeholder"].is_string() && start["placeholder"] != "no-codec" {
            stop.notify_one();
            return;
        }
        assert!(
            Instant::now() < until,
            "the video never started in vp8: {start}"
        );
    }
    // The viewer says it shows nothing: two recovery steps, opening the
    // video again at once and then after a pause.
    let until = Instant::now() + STEP_GRACE * 2 + REOPEN_PAUSE;
    let mut said: Option<Instant> = None;
    let mut reopened = 0;
    while reopened < 2 && Instant::now() < until {
        if said.is_none_or(|t| t.elapsed() >= Duration::from_millis(500)) {
            control
                .try_send(json!({"type": "no-picture", "for_ms": 60_000, "why": "waiting"}))
                .unwrap();
            said = Some(Instant::now());
        }
        let Ok(p) = queue.pop(Duration::from_millis(100)) else {
            continue;
        };
        if p[0] == media::packet::VIDEO_START {
            let start: Value = serde_json::from_slice(&p[1..]).unwrap();
            assert_eq!(
                start["codec"], "vp8",
                "a recovery left the controller's codec: {start}"
            );
            reopened += 1;
        }
    }
    assert_eq!(reopened, 2, "recovery steps");
    stop.notify_one();
}

/// A small xorshift generator: the fuzz rounds are random but repeatable.
fn rng(seed: u64) -> impl FnMut() -> u64 {
    let mut s = seed;
    move || {
        s ^= s << 13;
        s ^= s >> 7;
        s ^= s << 17;
        s
    }
}

/// Writes 1–3 random frames, with a well-formed length prefix or none.
async fn garbage(
    w: &mut (impl AsyncWrite + Unpin),
    next: &mut impl FnMut() -> u64,
    prefixed: bool,
) {
    for _ in 0..next() % 3 + 1 {
        let len = (next() % 700) as usize;
        let bytes: Vec<u8> = (0..len).map(|_| next() as u8).collect();
        if prefixed {
            let _ = w.write_u16(len as u16).await;
        }
        let _ = w.write_all(&bytes).await;
    }
}

#[tokio::test]
async fn garbage_never_panics_and_always_ends_the_host_side() {
    let host = device("1.0.0");
    let from = Source {
        network: 1,
        ip: "10.126.126.9".parse().unwrap(),
    };
    let mut next = rng(0x9e37_79b9_7f4a_7c15);
    for round in 0..400 {
        let (mut a, b) = tokio::io::duplex(1 << 16);
        let served = tokio::spawn(serve(host.clone(), b, from));
        if round % 3 == 2 {
            // A real first message, then garbage where frame 3 belongs.
            let (mut hs, _) = noise(true).unwrap();
            let mut buf = vec![0u8; MAX_FRAME];
            let n = hs.write_message(&[], &mut buf).unwrap();
            write_frame(&mut a, &buf[..n]).await.unwrap();
            let _ = read_frame(&mut a).await;
        }
        garbage(&mut a, &mut next, round % 2 == 0).await;
        drop(a);
        tokio::time::timeout(Duration::from_secs(5), served)
            .await
            .expect("the host gives up on garbage")
            .expect("no panic");
    }
    assert!(host.access.pending().as_array().unwrap().is_empty());
    let sessions = host.sessions.list();
    assert!(
        sessions
            .as_array()
            .unwrap()
            .iter()
            .all(|s| s["state"] == "failed" || s["state"] == "closed"),
        "{sessions}"
    );
}

#[tokio::test]
async fn garbage_never_panics_the_controller() {
    let controller = device("1.0.0");
    let mut next = rng(0x2545_f491_4f6c_dd1d);
    for round in 0..200 {
        let (a, mut b) = tokio::io::duplex(1 << 16);
        let (id, stop) = begin(&controller, "100000002", Remember::default());
        let dialing = tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            "100000002".into(),
            zeroize::Zeroizing::new("k7mq2xpa".into()),
            vec![Permission::ViewScreen],
            None,
        ));
        let _ = read_frame(&mut b).await;
        garbage(&mut b, &mut next, round % 2 == 0).await;
        drop(b);
        let outcome = tokio::time::timeout(Duration::from_secs(5), dialing)
            .await
            .expect("the controller gives up on garbage")
            .expect("no panic");
        assert!(
            !matches!(outcome, Outcome::Lost { .. }),
            "nothing to resume"
        );
    }
}

#[tokio::test]
async fn a_changed_host_key_is_refused() {
    let host = device("1.0.0");
    let controller = device("1.0.0");
    let dialed = host.identity.device_id();
    controller
        .access
        .pin_host(
            &dialed,
            "c29tZW9uZSBlbHNl",
            &About::default(),
            "",
            &[],
            None,
            None,
        )
        .unwrap();
    let id = attempt(&host, &controller, &dialed, "x", None).await;
    assert_eq!(session(&controller, id)["failure"], "key-changed");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn revoking_a_device_ends_its_sessions_and_its_resumes() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Clipboard];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want,
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    let key = STANDARD.encode(controller.identity.public_key());
    assert!(host.access.trusted().contains_key(&key));
    untrust(&host, &key).unwrap();
    assert!(!host.access.trusted().contains_key(&key));
    // The host's side ends at once; the controller cannot resume it.
    for _ in 0..100 {
        if state(&host)["state"] == "closed" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(state(&host)["state"], "closed");
    tokio::time::sleep(Duration::from_millis(300)).await;
    let s = session(&controller, id);
    assert_ne!(s["state"], "connected", "{s}");
    assert!(untrust(&host, &key).is_err(), "already revoked");
}

/// Waits until a fake clipboard holds `want`.
async fn board_holds(board: &crate::clipboard::fake::Board, want: &str) -> bool {
    board_has(board, &crate::clipboard::Item::Text(want.into())).await
}

/// Waits until a fake clipboard holds `want`.
async fn board_has(board: &crate::clipboard::fake::Board, want: &crate::clipboard::Item) -> bool {
    for _ in 0..150 {
        if board.lock().unwrap().as_ref() == Some(want) {
            return true;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    false
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_clipboard_is_shared_both_ways_only_with_its_permission() {
    let (host_board, controller_board) = (
        Arc::new(std::sync::Mutex::new(Some(crate::clipboard::Item::Text(
            "on the host before".to_string(),
        )))),
        Arc::new(std::sync::Mutex::new(None)),
    );
    let host = device_full(host_board.clone(), "1.0.0");
    let controller = device_full(controller_board.clone(), "1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Clipboard];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want,
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    // What was on a clipboard before the session is not offered.
    tokio::time::sleep(Duration::from_millis(700)).await;
    assert_eq!(*controller_board.lock().unwrap(), None);
    *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(
        "copied on the controller".into(),
    ));
    assert!(board_holds(&host_board, "copied on the controller").await);
    *host_board.lock().unwrap() = Some(crate::clipboard::Item::Text("copied on the host".into()));
    assert!(board_holds(&controller_board, "copied on the host").await);
    // An image crosses as PNG.
    let image = crate::clipboard::Item::Image(crate::clipboard::Image {
        width: 32,
        height: 16,
        rgba: (0..32 * 16 * 4).map(|i| i as u8).collect(),
    });
    *controller_board.lock().unwrap() = Some(image.clone());
    assert!(board_has(&host_board, &image).await);
    controller.sessions.close(id).unwrap();

    // Without the permission nothing crosses (a second controller).
    let other_board: crate::clipboard::fake::Board = Arc::default();
    let other = device_full(other_board.clone(), "1.0.2");
    let want = vec![Permission::ViewScreen];
    let id = attempt_with(&host, &other, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
    assert_eq!(session(&other, id)["state"], "connected");
    *other_board.lock().unwrap() = Some(crate::clipboard::Item::Text("private".into()));
    assert!(!board_holds(&host_board, "private").await);
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_clipboard_follows_the_tab_in_front_and_the_viewer_s_switch() {
    use crate::clipboard::Item;
    let text = |t: &str| Some(Item::Text(t.into()));
    let (host_board, controller_board): (
        crate::clipboard::fake::Board,
        crate::clipboard::fake::Board,
    ) = (Arc::default(), Arc::default());
    let host = device_full(host_board.clone(), "1.0.0");
    let controller = device_full(controller_board.clone(), "1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Clipboard];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want,
    )
    .await;
    let (queue, control) = controller.sessions.media(id).unwrap();
    let send = |share: bool, front: bool| {
        control
            .try_send(json!({"type": "clipboard-use", "share": share, "front": front}))
            .unwrap();
    };
    // Behind: nothing crosses either way; the copy waits.
    send(true, false);
    tokio::time::sleep(Duration::from_millis(700)).await;
    *controller_board.lock().unwrap() = text("copied while behind");
    *host_board.lock().unwrap() = text("the host's while behind");
    assert!(!board_holds(&controller_board, "the host's while behind").await);
    assert!(!board_holds(&host_board, "copied while behind").await);
    // In front: the waiting copy goes, and the host's copies come again.
    send(true, true);
    assert!(board_holds(&host_board, "copied while behind").await);
    *host_board.lock().unwrap() = text("the host's in front");
    assert!(board_holds(&controller_board, "the host's in front").await);
    // Not shared: nothing crosses, and what was copied meanwhile is not
    // sent once it is shared again; later copies are.
    send(false, true);
    tokio::time::sleep(Duration::from_millis(700)).await;
    *controller_board.lock().unwrap() = text("copied while off");
    *host_board.lock().unwrap() = text("the host's while off");
    assert!(!board_holds(&controller_board, "the host's while off").await);
    send(true, true);
    assert!(!board_holds(&host_board, "copied while off").await);
    *controller_board.lock().unwrap() = text("copied again");
    assert!(board_holds(&host_board, "copied again").await);
    // The local message never reached the host: the session is up.
    assert_eq!(session(&controller, id)["state"], "connected");
    // The history holds what crossed, by side, in order.
    let mut history = Vec::new();
    while let Ok(p) = queue.pop(Duration::from_millis(100)) {
        if p.first() == Some(&media::packet::CLIPBOARD) {
            let v: Value = serde_json::from_slice(&p[1..]).unwrap();
            assert!(v["at"].as_u64().unwrap() > 0, "{v}");
            history.push((
                v["from"].as_str().unwrap().to_owned(),
                v["text"].as_str().unwrap().to_owned(),
            ));
        }
    }
    let want: Vec<(String, String)> = [
        ("controller", "copied while behind"),
        ("host", "the host's in front"),
        ("controller", "copied again"),
    ]
    .iter()
    .map(|(a, b)| (a.to_string(), b.to_string()))
    .collect();
    assert_eq!(history, want);
}

#[test]
fn a_reader_that_is_not_reading_keeps_a_few_clipboard_packets() {
    let q = media::Queue::default();
    for i in 0..20u8 {
        q.push(vec![media::packet::CLIPBOARD, i]);
    }
    let mut kept = Vec::new();
    while let Ok(p) = q.pop(Duration::from_millis(10)) {
        kept.push(p[1]);
    }
    assert_eq!(kept, (12..20).collect::<Vec<u8>>(), "the newest stay");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_host_serves_a_few_sessions_at_once_and_refuses_more_as_busy() {
    let host = device("1.0.0");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Clipboard];
    let mut controllers = Vec::new();
    for _ in 0..MAX_HOST_SESSIONS {
        let c = device("1.0.1");
        let id = attempt_with(
            &host,
            &c,
            &dialed,
            "k7mq2xpa",
            Some(want.clone()),
            want.clone(),
        )
        .await;
        assert_eq!(session(&c, id)["state"], "connected");
        controllers.push(c);
    }
    let extra = device("1.0.1");
    let id = attempt_with(&host, &extra, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
    assert_eq!(session(&extra, id)["failure"], json!({"refused": "busy"}));
}

#[test]
fn long_messages_go_in_parts_and_come_back_whole() {
    for len in [MAX_PLAINTEXT + 1, 3 * MAX_PLAINTEXT + 17, 1 << 20] {
        let msg: Vec<u8> = (0..len).map(|i| (i % 251) as u8).collect();
        let parts = split(&msg).unwrap();
        assert!(parts.iter().all(|p| p.len() <= MAX_PLAINTEXT));
        let mut back = Parts::default();
        let mut whole = None;
        for p in &parts {
            whole = back.push(p).unwrap();
        }
        assert_eq!(whole.unwrap(), msg);
    }
    assert!(split(&vec![0; MAX_MESSAGE + 1]).is_none());
    let parts = split(&vec![7; 3 * MAX_PLAINTEXT]).unwrap();
    assert!(Parts::default().push(&parts[1]).is_err(), "out of order");
    assert!(Parts::default().push(&[PART_TAG, 0]).is_err(), "malformed");
    assert!(
        Parts::default().push(&[PART_TAG, 0, 2, 0, 1]).is_err(),
        "index past the count"
    );
}

/// Regression: a message longer than one frame (a long copied text) used
/// to fail its encryption and end the session.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_long_clipboard_text_crosses_in_parts() {
    let (host_board, controller_board): (
        crate::clipboard::fake::Board,
        crate::clipboard::fake::Board,
    ) = (Arc::default(), Arc::default());
    let host = device_full(host_board.clone(), "1.0.0");
    let controller = device_full(controller_board.clone(), "1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Clipboard];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want,
    )
    .await;
    let long: String = "kyokai ".repeat(30_000);
    // Sharing starts after the session does, and what was copied before
    // stays put: a short text arriving first shows it is live (a fixed
    // wait raced a busy machine).
    let mut live = false;
    for n in 0..20 {
        let marker = format!("ready {n}");
        *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(marker.clone()));
        if board_holds(&host_board, &marker).await {
            live = true;
            break;
        }
    }
    assert!(live, "clipboard sharing never started");
    // Escaping control characters can take a legal UTF-8 copy past MAX_MESSAGE.
    // The next ordinary copy must still get through on this session.
    *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(
        "\u{1}".repeat(crate::clipboard::MAX_TEXT),
    ));
    tokio::time::sleep(Duration::from_millis(700)).await;
    assert_eq!(
        session(&controller, id)["state"],
        "connected",
        "JSON expansion ended the session"
    );
    *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text(long.clone()));
    assert!(
        board_holds(&host_board, &long).await,
        "the long text arrived"
    );
    assert_eq!(
        session(&controller, id)["state"],
        "connected",
        "the session goes on"
    );
}

/// Waits for the named control message from a synthetic desktop, ignoring unrelated updates.
async fn clipboard_peer_message(peer: &mut Channel<tokio::io::DuplexStream>, kind: &str) -> Value {
    tokio::time::timeout(Duration::from_secs(5), async {
        loop {
            let m: Value = peer.recv().await.unwrap();
            if m["type"] == kind {
                break m;
            }
        }
    })
    .await
    .unwrap_or_else(|_| panic!("clipboard transfer blocked {kind}"))
}

/// A delayed image must neither stall control traffic nor replace a later text.
#[test]
fn clipboard_decode_does_not_block_session_or_overwrite_new_text() {
    use crate::clipboard::{Image, fake};
    tokio::runtime::Builder::new_current_thread()
        .max_blocking_threads(1)
        .enable_all()
        .build().unwrap().block_on(async {
            let (end, mut peer) = raw_channels();
            let (_tx, rx) = mpsc::channel(4);
            let queue: Arc<media::Queue> = Arc::default();
            let side = Side::controller(queue.clone(), Arc::new(tokio::sync::Mutex::new(rx)),
                Arc::default(), Arc::default(), Peer::default(), Arc::default());
            let board: fake::Board = Arc::default();
            let clip = Shared { board: Box::new(fake::Fake(board.clone())), text: true, files: false };
            let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
            clipboard_peer_message(&mut peer, "codecs").await;
            let (release, gate) = std::sync::mpsc::channel::<()>();
            let (started, busy) = tokio::sync::oneshot::channel();
            let held = tokio::task::spawn_blocking(move || {
                let _ = started.send(());
                let _ = gate.recv();
            });
            busy.await.unwrap();
            let png = crate::clipboard::to_png(&Image { width: 2, height: 2, rgba: vec![75; 16] }).unwrap();
            for _ in 0..3 {
                peer.send(&Message::ClipboardImage { png: png.clone() }).await.unwrap();
            }
            peer.send(&Message::Clipboard { text: "after image".into() }).await.unwrap();
            peer.send(&Message::Ping).await.unwrap();
            clipboard_peer_message(&mut peer, "pong").await;
            assert!(board_holds(&board, "after image").await);
            drop(release);
            held.await.unwrap();
            tokio::task::spawn_blocking(|| ()).await.unwrap();
            peer.send(&Message::Ping).await.unwrap();
            clipboard_peer_message(&mut peer, "pong").await;
            assert!(board_holds(&board, "after image").await);
            while let Ok(p) = queue.pop(Duration::ZERO) {
                if p.first() == Some(&media::packet::CLIPBOARD) {
                    let item: Value = serde_json::from_slice(&p[1..]).unwrap();
                    assert!(item["png"].is_null(), "retired image reached history");
                }
            }
            peer.send(&Message::ClipboardImage { png }).await.unwrap();
            tokio::time::timeout(Duration::from_secs(5), async {
                loop {
                    if matches!(board.lock().unwrap().as_ref(), Some(crate::clipboard::Item::Image(img)) if img.width == 2 && img.height == 2) {break;}
                    tokio::time::sleep(Duration::from_millis(10)).await;
                }
            }).await.expect("next image should be delivered");
            task.abort();
        });
}

/// A focus change between the first and last parts retires just that copy.
#[tokio::test]
async fn clipboard_document_crossing_focus_is_not_replayed() {
    let (end, mut peer) = raw_channels();
    let (tx, rx) = mpsc::channel(4);
    let choices: Arc<Mutex<Choices>> = Arc::default();
    let queue: Arc<media::Queue> = Arc::default();
    let side = Side::controller(
        queue.clone(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        choices.clone(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let board: crate::clipboard::fake::Board = Arc::default();
    let clip = Shared {
        board: Box::new(crate::clipboard::fake::Fake(board.clone())),
        text: true,
        files: false,
    };
    let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
    clipboard_peer_message(&mut peer, "codecs").await;
    let parts = plaintexts(&Message::Clipboard {
        text: "z".repeat(MAX_PLAINTEXT),
    })
    .unwrap();
    assert_eq!(parts.len(), 2);
    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &parts[0])
        .await
        .unwrap();
    peer.send(&Message::Ping).await.unwrap();
    clipboard_peer_message(&mut peer, "pong").await;
    for front in [false, true] {
        tx.send(json!({"type":"clipboard-use", "share":true, "front":front}))
            .await
            .unwrap();
        tokio::time::timeout(Duration::from_secs(3), async {
            while choices.lock().unwrap().clipboard.front != front {
                tokio::task::yield_now().await;
            }
        })
        .await
        .unwrap();
    }
    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &parts[1])
        .await
        .unwrap();
    peer.send(&Message::Clipboard {
        text: "fresh".into(),
    })
    .await
    .unwrap();
    assert!(board_holds(&board, "fresh").await);
    let mut count = 0;
    while let Ok(p) = queue.pop(Duration::ZERO) {
        if p.first() == Some(&media::packet::CLIPBOARD) {
            let item: Value = serde_json::from_slice(&p[1..]).unwrap();
            assert!(
                item["text"] == "fresh",
                "copy from previous foreground interval"
            );
            count += 1;
        }
    }
    assert_eq!(count, 1);
    task.abort();
}

/// Moving away from the viewer cancels the outstanding incoming file offer.
#[tokio::test]
async fn clipboard_focus_loss_stops_incoming_file() {
    let (end, mut peer) = raw_channels();
    let (tx, rx) = mpsc::channel(4);
    let choices: Arc<Mutex<Choices>> = Arc::default();
    let side = Side::controller(
        Arc::default(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        choices.clone(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let board: crate::clipboard::fake::Board = Arc::default();
    let clip = Shared {
        board: Box::new(crate::clipboard::fake::Fake(board.clone())),
        text: false,
        files: true,
    };
    let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
    clipboard_peer_message(&mut peer, "codecs").await;
    peer.send(&Message::ClipboardFiles {
        id: 7,
        files: vec![crate::files::Entry {
            path: "test.txt".into(),
            size: 4,
            dir: false,
        }],
    })
    .await
    .unwrap();
    assert_eq!(
        clipboard_peer_message(&mut peer, "files-get").await["id"],
        7
    );
    tx.send(json!({"type":"clipboard-use", "share":true, "front":false}))
        .await
        .unwrap();
    assert_eq!(
        clipboard_peer_message(&mut peer, "files-stop").await["id"],
        7
    );
    let mut piece = vec![crate::files::TAG];
    piece.extend_from_slice(&7u64.to_be_bytes());
    piece.extend_from_slice(b"late");
    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
        .await
        .unwrap();
    peer.send(&Message::Ping).await.unwrap();
    clipboard_peer_message(&mut peer, "pong").await;
    assert!(board.lock().unwrap().is_none());
    task.abort();
}

/// A queued PNG must not cross after the controller disables sharing during encoding.
#[test]
fn disabling_sharing_retires_pending_png() {
    use crate::clipboard::{Image, Item, fake};
    tokio::runtime::Builder::new_current_thread()
        .max_blocking_threads(1)
        .enable_all()
        .build().unwrap().block_on(async {
            let (end, mut peer) = raw_channels();
            let (tx, rx) = mpsc::channel(4);
            let choices: Arc<Mutex<Choices>> = Arc::default();
            let side = Side::controller(Arc::default(), Arc::new(tokio::sync::Mutex::new(rx)),
                choices.clone(), Arc::default(), Peer::default(), Arc::default());
            let board: fake::Board = Arc::default();
            let clip = Shared { board: Box::new(fake::Fake(board.clone())), text: true, files: false };
            let task = tokio::spawn(async move { run(end, &Notify::new(), side, Some(clip)).await });
            let wait_for = |kind: &'static str, mut peer: Channel<tokio::io::DuplexStream>| async move {
                loop {
                    let m: Value = peer.recv().await.unwrap();
                    if m["type"] == kind { return peer; }
                }
            };
            peer = tokio::time::timeout(Duration::from_secs(10), wait_for("codecs", peer)).await.unwrap();
            // Hold the only blocking worker until the image is overtaken by the next copy.
            let (release, gate) = std::sync::mpsc::channel::<()>();
            let held = tokio::task::spawn_blocking(move || gate.recv());
            tokio::time::sleep(Duration::from_millis(400)).await;
            *board.lock().unwrap() = Some(Item::Image(Image { width: 2, height: 2, rgba: vec![31; 16] }));
            tokio::time::sleep(Duration::from_millis(500)).await;
            *board.lock().unwrap() = Some(Item::Text("newer".into()));
            peer = tokio::time::timeout(Duration::from_secs(5), wait_for("clipboard", peer)).await.unwrap();
            tx.send(json!({"type":"clipboard-use", "share":false, "front":true})).await.unwrap();
            tokio::time::timeout(Duration::from_secs(2), async {
                while choices.lock().unwrap().clipboard.share { tokio::task::yield_now().await; }
            }).await.unwrap();
            release.send(()).unwrap();
            held.await.unwrap().unwrap();
            tokio::task::spawn_blocking(|| ()).await.unwrap();
            assert!(tokio::time::timeout(Duration::from_millis(500), wait_for("clipboard-image", peer)).await.is_err(),
                "a delayed PNG was shared after disabling the clipboard");
            task.abort();
        });
}

/// Waits until a fake clipboard holds files.
async fn board_files(board: &crate::clipboard::fake::Board) -> Option<Vec<std::path::PathBuf>> {
    for _ in 0..250 {
        if let Some(crate::clipboard::Item::Files(f)) = board.lock().unwrap().clone() {
            return Some(f);
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    None
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn files_cross_both_ways_only_with_their_own_permission() {
    let (host_board, controller_board): (
        crate::clipboard::fake::Board,
        crate::clipboard::fake::Board,
    ) = (Arc::default(), Arc::default());
    let host = device_full(host_board.clone(), "1.0.0");
    let controller = device_full(controller_board.clone(), "1.0.1");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let dialed = host.identity.device_id();
    let want = vec![Permission::Files];
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        Some(want.clone()),
        want,
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    tokio::time::sleep(Duration::from_millis(600)).await;
    // A folder and a file copied on the controller paste on the host.
    let sources = TestDir::new();
    let src = sources.folder("controller-copy");
    std::fs::create_dir_all(src.join("photos/empty")).unwrap();
    let big: Vec<u8> = (0..300_000u32).map(|i| (i % 253) as u8).collect();
    std::fs::write(src.join("photos/big.bin"), &big).unwrap();
    std::fs::write(src.join("notes.txt"), b"hello").unwrap();
    *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![
        src.join("photos"),
        src.join("notes.txt"),
    ]));
    let got = board_files(&host_board).await.expect("the files arrived");
    assert_eq!(got.len(), 2);
    assert!(
        got.iter().all(|p| !p.starts_with(&src)),
        "copies, not the originals"
    );
    assert_eq!(std::fs::read(got[0].join("big.bin")).unwrap(), big);
    assert!(got[0].join("empty").is_dir());
    assert_eq!(std::fs::read(&got[1]).unwrap(), b"hello");
    let inbox = got[0].parent().unwrap().parent().unwrap().to_path_buf();
    // And the other way round.
    *controller_board.lock().unwrap() = None;
    let back = sources.folder("host-copy").join("report.txt");
    std::fs::write(&back, b"from the host").unwrap();
    *host_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![back]));
    let got = board_files(&controller_board)
        .await
        .expect("files to the controller");
    assert_eq!(std::fs::read(&got[0]).unwrap(), b"from the host");
    // `files` alone shares no text.
    *controller_board.lock().unwrap() = Some(crate::clipboard::Item::Text("words".into()));
    assert!(!board_holds(&host_board, "words").await);
    // The received files go when the session ends.
    controller.sessions.close(id).unwrap();
    let mut gone = false;
    for _ in 0..150 {
        if !inbox.exists() {
            gone = true;
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert!(gone, "{} was left behind", inbox.display());

    // `clipboard` alone carries no files (a second controller).
    let other_board: crate::clipboard::fake::Board = Arc::default();
    let other = device_full(other_board.clone(), "1.0.2");
    let want = vec![Permission::Clipboard];
    let id = attempt_with(&host, &other, &dialed, "k7mq2xpa", Some(want.clone()), want).await;
    assert_eq!(session(&other, id)["state"], "connected");
    *host_board.lock().unwrap() = None;
    tokio::time::sleep(Duration::from_millis(600)).await;
    let secret = sources.folder("other-copy").join("secret.txt");
    std::fs::write(&secret, b"private").unwrap();
    *other_board.lock().unwrap() = Some(crate::clipboard::Item::Files(vec![secret]));
    assert!(board_files(&host_board).await.is_none());
    other.sessions.close(id).unwrap();
    let root = sources.0.clone();
    drop(sources);
    assert!(!root.try_exists().unwrap());
}

/// Two ends of an established channel in memory, without a login.
pub(super) fn raw_channels() -> (
    Channel<tokio::io::DuplexStream>,
    Channel<tokio::io::DuplexStream>,
) {
    let (a, b) = tokio::io::duplex(1 << 20);
    let (mut i, _) = noise(true).unwrap();
    let (mut r, _) = noise(false).unwrap();
    let (mut msg, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
    for initiator in [true, false, true] {
        let (w, rd) = if initiator {
            (&mut i, &mut r)
        } else {
            (&mut r, &mut i)
        };
        let n = w.write_message(&[], &mut msg).unwrap();
        rd.read_message(&msg[..n], &mut out).unwrap();
    }
    let channel = |stream, hs: snow::HandshakeState| Channel {
        stream,
        noise: Transport::Classical(hs.into_transport_mode().unwrap()),
        buf: vec![0u8; MAX_FRAME],
    };
    (channel(a, i), channel(b, r))
}

/// A large copy must yield to input, acknowledgements and queued video, in that order.
#[tokio::test]
async fn clipboard_copy_yields_to_input_ack_and_video() {
    let (a, mut peer) = raw_channels();
    let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
    let text = "a".repeat(256 * 1024);
    out.clipboard(&None, &Message::Clipboard { text: text.clone() })
        .unwrap();
    let video = vec![1, 3, 5, 7];
    out.chunk(video.clone()).unwrap();
    let input = Message::Input {
        event: json!({"kind":"key", "key":"shift", "down":false}),
    };
    let ack = Message::Received {
        frame: 42,
        stream: None,
    };
    out.json(&input).unwrap();
    out.latest(&out.received, &ack).unwrap();
    let mut plain = vec![0u8; MAX_FRAME];
    for expected in [
        serde_json::to_vec(&input).unwrap(),
        serde_json::to_vec(&ack).unwrap(),
        video,
    ] {
        let frame = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&frame, &mut plain).unwrap();
        assert!(
            &plain[..n] == expected.as_slice(),
            "copy preceded interactive traffic, first tag {}, bytes {n}",
            plain[0]
        );
    }
    let mut parts = Parts::default();
    loop {
        let frame = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&frame, &mut plain).unwrap();
        if let Some(bytes) = parts.push(&plain[..n]).unwrap() {
            assert!(
                matches!(serde_json::from_slice(&bytes), Ok(Message::Clipboard { text: s }) if s == text)
            );
            break;
        }
    }
}

/// A second copy made while a multipart image is still in flight must not break reassembly.
#[tokio::test]
async fn clipboard_copy_during_image_preserves_document_order() {
    let (a, mut peer) = raw_channels();
    let (out, _writer) = Out::start(a.stream, Arc::new(Mutex::new(a.noise)), a.buf);
    let image = Message::ClipboardImage {
        png: "a".repeat(1536 * 1024),
    };
    let text = Message::Clipboard {
        text: "b".repeat(256 * 1024),
    };
    out.clipboard(&None, &image).unwrap();
    let mut parts = Parts::default();
    let mut plain = vec![0u8; MAX_FRAME];
    let mut received = 0;
    let mut first = true;
    while received < 2 {
        let frame = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&frame, &mut plain).unwrap();
        let message = parts
            .push(&plain[..n])
            .expect("overlapping clipboard documents");
        if first {
            first = false;
            assert!(message.is_none());
            out.clipboard(&None, &text).unwrap();
        }
        if let Some(bytes) = message {
            let expected = if received == 0 { &image } else { &text };
            assert!(bytes == serde_json::to_vec(expected).unwrap());
            received += 1;
        }
    }
}

/// Regression: the session wrote each frame whole before it did anything
/// else, so on a slow path input, acknowledgements and the host's word
/// waited behind seconds of video. The writer sends what is urgent ahead
/// of the video waiting, and queuing never waits on the network.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn urgent_messages_pass_the_video_waiting_for_a_stalled_path() {
    let (a, mut peer) = raw_channels();
    let (_, wr) = tokio::io::split(a.stream);
    let (out, _writer) = Out::start(wr, Arc::new(Mutex::new(a.noise)), a.buf);
    // More video than the path takes before the peer reads.
    const CHUNKS: usize = 30;
    for i in 0..CHUNKS {
        out.chunk(vec![i as u8; 60_000]).unwrap();
    }
    tokio::time::sleep(Duration::from_millis(200)).await;
    out.json(&Message::Ping).unwrap();
    let mut plain = vec![0u8; MAX_FRAME];
    let mut at = None;
    for i in 0..=CHUNKS {
        let frame = read_frame(&mut peer.stream).await.unwrap();
        let n = peer.noise.read_message(&frame, &mut plain).unwrap();
        if matches!(serde_json::from_slice(&plain[..n]), Ok(Message::Ping)) {
            at = Some(i);
        }
    }
    let at = at.expect("the ping arrived");
    assert!(at < CHUNKS - 5, "the ping waited behind the video: {at}");
}

/// How long the tests read a new stream's first frames.
const FIRST_FRAMES: Duration = Duration::from_secs(3);

/// Reads a raw channel for `wait` and counts the frames whose last chunk
/// arrived. Returns: the count and the newest frame's number.
async fn raw_frames(
    ch: &mut Channel<tokio::io::DuplexStream>,
    wait: Duration,
) -> (usize, Option<u32>) {
    let until = Instant::now() + wait;
    let (mut count, mut newest) = (0, None);
    let mut plain = vec![0u8; MAX_FRAME];
    while let Some(left) = until.checked_duration_since(Instant::now()) {
        let Ok(Ok(frame)) = tokio::time::timeout(left, read_frame(&mut ch.stream)).await else {
            break;
        };
        let n = ch.noise.read_message(&frame, &mut plain).unwrap();
        if let Some(no) = media::last_chunk(&plain[..n]) {
            count += 1;
            newest = Some(no);
        }
    }
    (count, newest)
}

/// Regression: on a slow relay the host kept writing frames into the
/// transport, seconds of video queued ahead of the picture and of the
/// delay probe. It sends at most IN_FLIGHT frames ahead of the
/// controller's acknowledgements.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn the_host_sends_only_a_few_frames_ahead_of_the_acknowledgements() {
    let (host_end, mut peer) = raw_channels();
    let stop = Arc::new(Notify::new());
    let host = device("1.0.0");
    let side = Side::Host {
        video: true,
        sound: false,
        input: false,
        access: host.access.clone(),
        says_no_picture: true,
        compact_ctrl: false,
        path: None,
        kvm: None,
    };
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(host_end, &stopped, side, None).await });
    // No codec this host encodes: the 30 fps test pattern.
    peer.send(&Message::Codecs {
        decode: vec!["none".into()],
        i444: vec![],
    })
    .await
    .unwrap();
    // The window includes opening the video, which first waits for the
    // capture threads other tests left stopping (STOP_WAIT); without
    // acknowledgements no more than IN_FLIGHT come however long it is
    // (regression: an 800 ms window saw 2 on a macOS runner).
    let (count, newest) = raw_frames(&mut peer, FIRST_FRAMES).await;
    assert_eq!(count, IN_FLIGHT as usize, "frames without acknowledgements");
    // An acknowledgement of a frame never sent moves nothing.
    peer.send(&Message::Received {
        frame: 1000,
        stream: None,
    })
    .await
    .unwrap();
    assert_eq!(raw_frames(&mut peer, Duration::from_millis(300)).await.0, 0);
    peer.send(&Message::Received {
        frame: newest.unwrap(),
        stream: None,
    })
    .await
    .unwrap();
    let (count, _) = raw_frames(&mut peer, Duration::from_secs(2)).await;
    assert_eq!(
        count, IN_FLIGHT as usize,
        "frames after one acknowledgement"
    );
    stop.notify_one();
    let _ = task.await;
}

/// Late acknowledgements hold the frames back however long they take,
/// and the acknowledgement opens the window again (regression: after
/// 3 s the host took the frames in flight for lost and sent three more
/// and a fresh key frame onto a slow path every 3 s, until the picture
/// froze, input paused and the session broke).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn late_acknowledgements_hold_the_window_until_they_come() {
    let (host_end, mut peer) = raw_channels();
    let stop = Arc::new(Notify::new());
    let host = device("1.0.0");
    let side = Side::Host {
        video: true,
        sound: false,
        input: false,
        access: host.access.clone(),
        says_no_picture: true,
        compact_ctrl: false,
        path: None,
        kvm: None,
    };
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(host_end, &stopped, side, None).await });
    peer.send(&Message::Codecs {
        decode: vec!["none".into()],
        i444: vec![],
    })
    .await
    .unwrap();
    // The window includes opening the video, which first waits for the
    // capture threads other tests left stopping (STOP_WAIT); without
    // acknowledgements no more than IN_FLIGHT come however long it is
    // (regression: an 800 ms window saw 2 on a macOS runner).
    let (count, newest) = raw_frames(&mut peer, FIRST_FRAMES).await;
    assert_eq!(count, IN_FLIGHT as usize);
    let held = raw_frames(&mut peer, Duration::from_secs(4)).await.0;
    assert_eq!(held, 0, "nothing more while the acknowledgements are late");
    peer.send(&Message::Received {
        frame: newest.unwrap(),
        stream: None,
    })
    .await
    .unwrap();
    let (count, _) = raw_frames(&mut peer, Duration::from_secs(2)).await;
    assert_eq!(
        count, IN_FLIGHT as usize,
        "the window opens with the acknowledgement"
    );
    stop.notify_one();
    let _ = task.await;
}

/// A key frame still on its way satisfies requests for another, so a
/// slow path is not sent one key frame after another.
#[test]
fn a_key_frame_on_its_way_is_waited_for() {
    let now = Instant::now();
    for (key_sent, acked, waits) in [
        (None, 7, false),
        (Some((8, now)), 7, true),
        (Some((8, now)), 8, false),
        (Some((8, now)), 9, false),
        (Some((1, now)), u32::MAX, true),
    ] {
        assert_eq!(
            key_in_flight(key_sent, acked),
            waits,
            "{key_sent:?} {acked}"
        );
    }
}

/// A missing chunk invalidates the next delta, including across a frame
/// number wrap. The first independent picture restores decoding in place.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn long_session_incomplete_frame_does_not_leak_dependent_deltas() {
    let (ctl, mut host) = raw_channels();
    let queue = Arc::new(media::Queue::with_limits(
        media::PROD_KEEP_FRAMES,
        media::MAX_QUEUE_BYTES,
    ));
    let (_tx, rx) = mpsc::channel(4);
    let side = Side::controller(
        queue.clone(),
        Arc::new(tokio::sync::Mutex::new(rx)),
        Arc::default(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let task = tokio::spawn(async move { run(ctl, &Notify::new(), side, None).await });
    let mut packets = Vec::new();
    for (frame, flags, data) in [
        (u32::MAX, media::KEY_FRAME, 1),
        (0, 0, 2),
        (1, 0, 3),
        (2, 0, 4),
        (3, 0, 5),
        (4, media::KEY_FRAME, 6),
        (5, 0, 7),
    ] {
        let mut parts = media::chunks(frame, flags, 0, &[data; 9], 22);
        if frame == 1 {
            parts.remove(1);
        }
        packets.extend(parts);
    }
    for chunk in packets {
        seal(&mut host.noise, &mut host.buf, &mut host.stream, &chunk)
            .await
            .unwrap();
    }
    host.send(&Message::Bye).await.unwrap();
    tokio::time::timeout(Duration::from_secs(5), task)
        .await
        .unwrap()
        .unwrap()
        .unwrap();
    let pictures: Vec<_> = std::iter::from_fn(|| queue.pop(Duration::ZERO).ok())
        .filter(|p| p[0] == media::packet::FRAME)
        .map(|p| p[10])
        .collect();
    assert_eq!(pictures, [1, 2, 6, 7]);
}

/// A controller whose viewer lost frames asks for a key frame each
/// second while none comes, a still screen sending nothing (regression:
/// it asked only as a frame arrived).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_controller_asks_for_a_key_frame_each_second_without_frames() {
    let (ctl_end, mut peer) = raw_channels();
    let stop = Arc::new(Notify::new());
    let queue: Arc<media::Queue> = Arc::default();
    // A viewer reads, and fell behind: frames were left out.
    queue.push(vec![media::packet::STATS]);
    queue.pop(Duration::ZERO).unwrap();
    for _ in 0..4 {
        queue.push(vec![media::packet::FRAME, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1]);
    }
    assert!(queue.waiting_for_key(None));
    let reader = queue.clone();
    let reading = std::thread::spawn(move || {
        for _ in 0..20 {
            reader.push(vec![media::packet::STATS]);
            let _ = reader.pop(Duration::from_millis(200));
            std::thread::sleep(Duration::from_millis(200));
        }
    });
    let (_control_tx, control_rx) = mpsc::channel(4);
    let side = Side::controller(
        queue,
        Arc::new(tokio::sync::Mutex::new(control_rx)),
        Arc::default(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(ctl_end, &stopped, side, None).await });
    let until = Instant::now() + Duration::from_millis(3500);
    let mut asked = 0;
    while let Some(left) = until.checked_duration_since(Instant::now()) {
        let Ok(Ok(m)) = tokio::time::timeout(left, peer.recv::<Value>()).await else {
            break;
        };
        asked += usize::from(m["type"] == "key-frame");
    }
    assert!((2..=4).contains(&asked), "asked {asked} times in 3.5 s");
    stop.notify_one();
    let _ = task.await;
    reading.join().unwrap();
}

/// Input never waits and never jams: presses are refused while the
/// session cannot take them (never delivered late), releases never are,
/// and what a release could not deliver is reconciled once the path
/// moves — as one `sync` to a host that announced `input-sync`, as the
/// releases themselves to an older host.
#[test]
fn input_is_refused_while_behind_and_releases_are_reconciled() {
    use crate::input::Event;
    let key = |code, down| Event::Scan {
        code,
        down,
        caps: false,
        num: false,
    };
    let text = Event::Text { text: "x".into() };
    let g = InputGate::default();
    let queued = std::cell::RefCell::new(Vec::new());
    let write = |e: &Event, room: bool| {
        g.write(e, || {
            if room {
                queued.borrow_mut().push(e.clone());
            }
            room
        })
    };
    // No connection yet: a press is refused, a release is not.
    assert_eq!(write(&key(0x1E, true), true), -3);
    g.start();
    assert_eq!(write(&key(0x1E, true), true), 0);
    assert_eq!(write(&key(0x2A, true), true), 0);
    // A full queue refuses a press and the GUI hears input is paused.
    assert_eq!(write(&text, false), -3);
    assert!(g.paused());
    // The path stalls: presses and text are refused, never sent late.
    g.heard(Instant::now() - 2 * STALL);
    assert_eq!(write(&key(0x30, true), true), -3);
    assert_eq!(write(&text, true), -3);
    // A release goes on into the queue, in order behind its press.
    assert_eq!(write(&key(0x1E, false), true), 0);
    g.heard(Instant::now());
    assert_eq!(queued.borrow().len(), 3, "{queued:?}");
    // The connection drops with Shift held: its release cannot be
    // delivered, and is owed.
    g.stop();
    assert_eq!(write(&key(0x2A, false), true), 0);
    assert_eq!(
        queued.borrow().len(),
        3,
        "nothing queued for a dead connection"
    );
    assert!(
        g.reconcile(true).is_empty(),
        "not while there is no connection"
    );
    g.start();
    let sync = g.reconcile(true);
    assert_eq!(
        sync,
        vec![json!({"kind": "sync", "held": {"scans": [], "keys": [], "buttons": []}})]
    );
    assert!(g.reconcile(true).is_empty(), "reconciled once");
    // To an older host the lost releases go again, unless pressed since.
    g.stop();
    assert_eq!(write(&key(0x1D, false), true), 0);
    assert_eq!(write(&key(0x38, false), true), 0);
    g.start();
    assert_eq!(write(&key(0x38, true), true), 0);
    assert_eq!(
        g.reconcile(false),
        vec![serde_json::to_value(key(0x1D, false)).unwrap()]
    );
}

/// Input and AI commands queued while a session reconnected are dropped
/// at the resume, never delivered late; the viewer's settings among
/// them reach the host.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn input_queued_across_a_resume_is_dropped() {
    let (ctl_end, mut peer) = raw_channels();
    let stop = Arc::new(Notify::new());
    let (control_tx, control_rx) = mpsc::channel(8);
    for m in [
        json!({"type": "input", "event": {"kind": "text", "text": "late"}}),
        json!({"type": "ai-command", "id": 1, "command": "cancel"}),
        json!({"type": "quality", "preset": "speed", "fps": 15, "i444": false}),
    ] {
        control_tx.try_send(m).unwrap();
    }
    let side = Side::controller(
        Arc::default(),
        Arc::new(tokio::sync::Mutex::new(control_rx)),
        Arc::default(),
        Arc::default(),
        Peer::default(),
        Arc::default(),
    );
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(ctl_end, &stopped, side, None).await });
    let until = Instant::now() + Duration::from_millis(800);
    let mut seen = Vec::new();
    while let Some(left) = until.checked_duration_since(Instant::now()) {
        let Ok(Ok(m)) = tokio::time::timeout(left, peer.recv::<Value>()).await else {
            break;
        };
        seen.push(m["type"].as_str().unwrap_or_default().to_owned());
    }
    assert!(seen.contains(&"quality".to_owned()), "{seen:?}");
    assert!(
        !seen.iter().any(|t| t == "input" || t == "ai-command"),
        "{seen:?}"
    );
    stop.notify_one();
    let _ = task.await;
}

#[test]
fn key_frames_are_asked_for_at_most_each_second() {
    let now = Instant::now() + Duration::from_secs(10);
    let ago = |ms| Some(now - Duration::from_millis(ms));
    for (waiting, asked, want) in [
        (false, None, false),
        (true, None, true),
        (true, ago(400), false),
        (true, ago(1000), true),
        (false, ago(5000), false),
    ] {
        assert_eq!(key_due(waiting, asked, now), want, "{waiting} {asked:?}");
    }
}

/// The recovery of a host's picture: open again at once, then after a
/// pause, then in the next codec, then the placeholder while the screen
/// is tried again ever less often but never given up (regression: the
/// third end within 30 s gave the test pattern for good).
#[test]
fn the_host_never_gives_up_on_the_picture() {
    let s = Duration::from_secs;
    let cases = [
        (0, Recovery::Reopen(Duration::ZERO)),
        (1, Recovery::Reopen(REOPEN_PAUSE)),
        (2, Recovery::NextCodec),
        (3, Recovery::Placeholder(s(2))),
        (4, Recovery::Placeholder(s(4))),
        (5, Recovery::Placeholder(s(8))),
        (6, Recovery::Placeholder(PROBE_MAX)),
        (40, Recovery::Placeholder(PROBE_MAX)),
        (u32::MAX, Recovery::Placeholder(PROBE_MAX)),
    ];
    for (trouble, want) in cases {
        assert_eq!(recovery(trouble), want, "trouble {trouble}");
    }
}

/// Reads from a raw channel until a message of `kind` arrives.
/// Returns: its id, or None after a second without one.
async fn raw_wait(ch: &mut Channel<tokio::io::DuplexStream>, kind: &str) -> Option<u64> {
    let until = Instant::now() + Duration::from_secs(1);
    loop {
        let left = until.checked_duration_since(Instant::now())?;
        let m: Value = tokio::time::timeout(left, ch.recv()).await.ok()?.ok()?;
        if m["type"] == kind {
            return m["id"].as_u64();
        }
    }
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn offers_with_unsafe_names_or_over_the_limits_are_refused() {
    let board: crate::clipboard::fake::Board = Arc::default();
    let (host_end, mut peer) = raw_channels();
    let stop = Arc::new(Notify::new());
    let host = device("1.0.0");
    let side = Side::Host {
        video: false,
        sound: false,
        input: false,
        access: host.access.clone(),
        says_no_picture: true,
        compact_ctrl: false,
        path: None,
        kvm: None,
    };
    let shared = Shared {
        board: Box::new(crate::clipboard::fake::Fake(board.clone())),
        text: false,
        files: true,
    };
    let stopped = stop.clone();
    let task = tokio::spawn(async move { run(host_end, &stopped, side, Some(shared)).await });
    let entry = |path: &str, size: u64| crate::files::Entry {
        path: path.into(),
        size,
        dir: false,
    };
    for (id, files) in [
        (1, vec![entry("../escape.txt", 4)]),
        (2, vec![entry("C:/Windows/evil.dll", 4)]),
        (3, vec![entry("folder/NUL", 4)]),
        (4, vec![entry("a.txt", 4), entry("A.TXT", 4)]),
        (5, vec![entry("huge.bin", crate::files::MAX_TOTAL + 1)]),
        (
            6,
            (0..=crate::files::MAX_ENTRIES)
                .map(|i| entry(&format!("f{i}"), 0))
                .collect(),
        ),
    ] {
        peer.send(&Message::ClipboardFiles { id, files })
            .await
            .unwrap();
        assert_eq!(
            raw_wait(&mut peer, "files-get").await,
            None,
            "offer {id} accepted"
        );
    }
    // A good offer is accepted, and only exactly its bytes are taken.
    peer.send(&Message::ClipboardFiles {
        id: 7,
        files: vec![entry("ok.txt", 4)],
    })
    .await
    .unwrap();
    assert_eq!(raw_wait(&mut peer, "files-get").await, Some(7));
    let mut piece = vec![crate::files::TAG];
    piece.extend_from_slice(&7u64.to_be_bytes());
    piece.extend_from_slice(b"data");
    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
        .await
        .unwrap();
    let got = board_files(&board).await.expect("the good offer arrived");
    assert_eq!(std::fs::read(&got[0]).unwrap(), b"data");
    // More bytes than offered: the writer refuses, the sender is told.
    peer.send(&Message::ClipboardFiles {
        id: 8,
        files: vec![entry("short.txt", 2)],
    })
    .await
    .unwrap();
    assert_eq!(raw_wait(&mut peer, "files-get").await, Some(8));
    let mut piece = vec![crate::files::TAG];
    piece.extend_from_slice(&8u64.to_be_bytes());
    piece.extend_from_slice(b"toolong");
    seal(&mut peer.noise, &mut peer.buf, &mut peer.stream, &piece)
        .await
        .unwrap();
    assert_eq!(raw_wait(&mut peer, "files-stop").await, Some(8));
    stop.notify_one();
    assert!(task.await.unwrap().is_ok());
}

/// A device at an address tells its Device ID before any login, and its
/// friendly name only while its user shows it in their networks; the
/// host is left with no session.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn identify_learns_the_device_id_at_an_address() {
    let host = device("0.3.0");
    host.about
        .lock()
        .unwrap()
        .set(Some("Living room"), None)
        .unwrap();
    let look = async |host: &Arc<Ctx>| {
        let (a, b) = tokio::io::duplex(1 << 16);
        tokio::spawn(serve(
            host.clone(),
            b,
            Source {
                network: 0,
                ip: "192.168.1.20".parse().unwrap(),
            },
        ));
        let info = identify(a).await.unwrap();
        (info.canonical_id().to_owned(), info.name)
    };
    assert_eq!(look(&host).await, (host.identity.device_id(), None));
    host.about.lock().unwrap().set(None, Some(true)).unwrap();
    assert_eq!(
        look(&host).await,
        (host.identity.device_id(), Some("Living room".into()))
    );
    host.about.lock().unwrap().set(None, Some(false)).unwrap();
    assert!(host.sessions.list().as_array().unwrap().is_empty());
}

/// A session closed while it waits for the host's answer ends at once
/// and never connects (regression: the close took effect only once the
/// host accepted; the connection showed connected for a moment and the
/// GUI opened a tab of its own for it).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_session_closed_while_it_waits_never_connects() {
    let (host, controller) = (device("0.5.4"), device("0.5.4"));
    let dialed = host.identity.device_id();
    let (a, b) = tokio::io::duplex(1 << 16);
    tokio::spawn(serve(
        host.clone(),
        b,
        Source {
            network: 0,
            ip: "192.168.1.20".parse().unwrap(),
        },
    ));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let run = tokio::spawn(async move {
        connect(
            c,
            id,
            stop,
            a,
            d,
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    for _ in 0..500 {
        if session(&controller, id)["state"] == "confirming"
            && !host.access.pending().as_array().unwrap().is_empty()
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&controller, id)["state"], "confirming");
    controller.sessions.close(id).unwrap();
    tokio::time::timeout(Duration::from_secs(2), run)
        .await
        .expect("the close ends the wait at once")
        .unwrap();
    assert_eq!(session(&controller, id)["state"], "closed");
    // The host's user saying yes afterwards changes nothing here.
    let q = host.access.pending()[0]["id"].as_u64();
    if let Some(q) = q {
        let _ = host.access.decide(q, Some(vec![Permission::ViewScreen]));
    }
    tokio::time::sleep(Duration::from_millis(300)).await;
    assert_eq!(session(&controller, id)["state"], "closed");
}

/// Removing a host from Home ends its sessions from here and leaves
/// none of them listed (regression: a removed device came back from
/// its finished session).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn removing_a_host_drops_its_sessions_from_the_list() {
    let (host, controller) = (device("0.3.0"), device("0.3.0"));
    let dialed = host.identity.device_id();
    // Refused: a finished session.
    attempt(&host, &controller, &dialed, "", None).await;
    // Waiting for the host's user: a live one.
    let (a, b) = tokio::io::duplex(1 << 16);
    tokio::spawn(serve(
        host.clone(),
        b,
        Source {
            network: 0,
            ip: "192.168.1.20".parse().unwrap(),
        },
    ));
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let c = controller.clone();
    let d = dialed.clone();
    let run = tokio::spawn(async move {
        connect(
            c,
            id,
            stop,
            a,
            d,
            zeroize::Zeroizing::new(String::new()),
            vec![Permission::ViewScreen],
            None,
        )
        .await
    });
    // Until the host's user is asked (slow under a full test run).
    for _ in 0..500 {
        if session(&controller, id)["state"] == "confirming"
            && !host.access.pending().as_array().unwrap().is_empty()
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(controller.sessions.list().as_array().unwrap().len(), 2);
    controller.sessions.remove_host(&dialed);
    assert!(controller.sessions.list().as_array().unwrap().is_empty());
    // Once it ends (here: the host's user says no) it is gone.
    let q = host.access.pending()[0]["id"].as_u64().unwrap();
    host.access.decide(q, None).unwrap();
    tokio::time::timeout(Duration::from_secs(5), run)
        .await
        .unwrap()
        .unwrap();
    assert!(controller.sessions.inner.lock().unwrap().1.is_empty());
}

/// A host that accepts connections by address answers on its own
/// addresses, keeps listening when its ranges change (regression: the
/// old listener still held the port), and closes a connection from
/// outside them.
#[test]
fn a_host_accepts_by_address_from_its_ranges() {
    use crate::access::ByAddress;
    if std::net::TcpListener::bind(("0.0.0.0", crate::net::KYOKAI_PORT)).is_err() {
        return eprintln!("skipped: port 47310 is taken on this computer");
    }
    let host = device("0.3.0");
    let mut net = crate::net::Network::start(
        host.access.secrets(),
        host.clone(),
        false,
        &std::env::temp_dir().join("kyokai-net-test"),
    )
    .unwrap();
    let on = |ranges: &[&str]| ByAddress {
        on: true,
        ranges: ranges.iter().map(|r| r.to_string()).collect(),
        announced: String::new(),
    };
    let identify = |net: &crate::net::Network| {
        net.handle()
            .block_on(crate::net::identify("127.0.0.1"))
            .map(|info| info.canonical_id().to_owned())
    };
    host.access.set_by_address(on(&["10.0.0.0/8"])).unwrap();
    net.accept_by_address();
    assert_eq!(identify(&net), Err("broken"), "outside the ranges");
    host.access.set_by_address(on(&["127.0.0.1"])).unwrap();
    net.accept_by_address();
    assert_eq!(net.by_address_status()["port"], crate::net::KYOKAI_PORT);
    assert_eq!(identify(&net), Ok(host.identity.device_id()));
    host.access
        .set_by_address(ByAddress {
            on: false,
            ..ByAddress::default()
        })
        .unwrap();
    net.accept_by_address();
    assert!(net.by_address_status()["port"].is_null());
    // A macOS runner once answered right after the listener closed:
    // the port must refuse within 2 s.
    let refused = (0..20).any(|_| {
        std::thread::sleep(Duration::from_millis(100));
        identify(&net) == Err("unreachable")
    });
    assert!(refused, "off");
}

/// A network's node is restarted by itself only while no other session
/// works over it (doc/en-us/networking.md, "One-way routes"): one
/// connected or waiting for its host's user holds it, whichever end
/// this device is; one over another network or by address, one
/// connecting or reconnecting, a status watch and the dialing session
/// itself do not.
#[test]
fn only_working_sessions_hold_a_network() {
    let ctx = device("0.3.0");
    let open = |role, network, state, kind| {
        let (id, _) = ctx.sessions.open(role, "100000002");
        ctx.sessions.update(id, |e| {
            e.network = network;
            e.state = state;
            e.kind = kind;
        });
        id
    };
    let me = open(Role::Controller, 7, State::Reconnecting, Kind::Desktop);
    open(Role::Controller, 8, State::Connected, Kind::Desktop);
    open(Role::Controller, 0, State::Connected, Kind::Desktop);
    open(Role::Host, 7, State::Connecting, Kind::Desktop);
    open(Role::Controller, 7, State::Reconnecting, Kind::Desktop);
    open(Role::Host, 7, State::Connected, Kind::Watch);
    assert!(!network_busy(&ctx, me, 7));
    let waiting = open(Role::Host, 7, State::Confirming, Kind::Desktop);
    assert!(network_busy(&ctx, me, 7), "a host's user deciding");
    ctx.sessions.end(waiting, None);
    assert!(!network_busy(&ctx, me, 7));
    open(
        Role::Host,
        7,
        State::Connected,
        Kind::Tunnel(crate::tunnel::Service::Ssh),
    );
    assert!(network_busy(&ctx, me, 7), "a tunnel");
}

/// A session whose network is left to its user to restart fails as
/// broken and names the network in the status; one that failed
/// before reaching its host counts as unanswered, one refused does not.
#[test]
fn a_restart_is_offered_on_a_broken_session() {
    let ctx = device("0.3.0");
    let (id, _) = ctx.sessions.open(Role::Controller, "100000002");
    ctx.sessions.end(id, Some(Failure::Unreachable));
    assert!(unanswered(&ctx, id));
    offer_restart(&ctx, id, "ba21dc6c28cb55b1");
    let listed = ctx.sessions.list();
    assert_eq!(listed[0]["failure"], "broken");
    assert_eq!(listed[0]["restart_network"], "ba21dc6c28cb55b1");
    let (refused, _) = ctx.sessions.open(Role::Controller, "100000002");
    ctx.sessions
        .end(refused, Some(Failure::Refused(Refusal::Password)));
    assert!(!unanswered(&ctx, refused));
    assert!(ctx.sessions.list()[1]["restart_network"].is_null());
}

/// Restarting a joined network starts its node again; a network not
/// joined, or unknown, is refused.
#[test]
fn a_joined_network_restarts() {
    let host = device("0.3.0");
    host.access
        .set_by_address(crate::access::ByAddress {
            on: false,
            ..crate::access::ByAddress::default()
        })
        .unwrap();
    let dir = std::env::temp_dir().join(format!("kyokai-restart-{}", std::process::id()));
    let mut net =
        crate::net::Network::start(host.access.secrets(), host.clone(), false, &dir).unwrap();
    let change = |v: Value| serde_json::from_value::<crate::net::ProfileUpdate>(v).unwrap();
    net.set_profile(
        host.access.secrets(),
        change(json!({"servers": ["tcp://127.0.0.1:9"], "name": "restart", "secret": "a-secret-of-16-chars"})),
    )
    .unwrap();
    let id = net.profiles()["profiles"][0]["id"]
        .as_str()
        .unwrap()
        .to_owned();
    net.restart_node(&id).unwrap();
    let networks = net.status(true)["networks"].clone();
    assert_eq!(networks.as_array().unwrap().len(), 1);
    assert_ne!(networks[0]["state"], "off", "{networks}");
    assert!(net.restart_node("0000000000000000").is_err());
    net.set_profile(
        host.access.secrets(),
        change(json!({"id": id, "joined": false})),
    )
    .unwrap();
    assert!(net.restart_node(&id).is_err(), "not joined");
}
