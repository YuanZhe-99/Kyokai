use super::tests::device;
use super::*;

/// A host whose temporary and permanent passwords admit within
/// `grants`.
fn host_with(grants: Vec<Permission>) -> Arc<Ctx> {
    let host = device("1.0.0");
    {
        let mut slots = host.access.slots.lock().unwrap();
        let key = host.identity.public_key();
        slots.set_temporary("k7mq2xpa", &key).unwrap();
        slots
            .set_permanent(host.access.secrets(), Some("long-lived-pw"), &key)
            .unwrap();
    }
    host.access.set_password_grants(grants).unwrap();
    host
}

/// Starts watching the host from the controller over an in-memory
/// pipe. Returns: the controller's session id, once it is connected or
/// has ended, and the task running it.
async fn watch(
    host: &Arc<Ctx>,
    controller: &Arc<Ctx>,
    password: &str,
) -> (u64, tokio::task::JoinHandle<Outcome>) {
    let (a, b) = tokio::io::duplex(1 << 16);
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    tokio::spawn(serve(host.clone(), b, from));
    let dialed = host.identity.device_id();
    controller.watching.expect(&dialed);
    let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Watch);
    let password = zeroize::Zeroizing::new(password.to_owned());
    let want = vec![Permission::SeeStatus];
    let c = controller.clone();
    let task =
        tokio::spawn(async move { connect(c, id, stop, a, dialed, password, want, None).await });
    for _ in 0..200 {
        if !matches!(
            state(controller, id),
            Some(State::Connecting | State::Confirming)
        ) {
            break;
        }
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    (id, task)
}

/// A session's state and failure from the books (watches are never
/// listed).
fn state(ctx: &Ctx, id: u64) -> Option<State> {
    let s = ctx.sessions.inner.lock().unwrap();
    s.1.iter().find(|e| e.id == id).map(|e| e.state)
}

fn failure(ctx: &Ctx, id: u64) -> Option<Failure> {
    let s = ctx.sessions.inner.lock().unwrap();
    s.1.iter().find(|e| e.id == id).and_then(|e| e.failure)
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_watcher_gets_samples_quietly() {
    let host = host_with(vec![Permission::ViewScreen, Permission::SeeStatus]);
    let controller = device("1.0.1");
    let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
    assert_eq!(state(&controller, id), Some(State::Connected));
    // Samples arrive, the first within a sampling period or so.
    let dialed = host.identity.device_id();
    let until = Instant::now() + crate::system::SAMPLE_EVERY * 3;
    let mut listed = Value::Null;
    while Instant::now() < until {
        listed = controller.watching.list();
        if listed[0]["state"] == "watching" {
            break;
        }
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(listed[0]["device_id"], json!(dialed), "{listed}");
    assert!(listed[0]["sample"]["memory"]["total"].as_u64().unwrap() > 0);
    // The sample says what the password grants without asking, so the
    // controller offers only that.
    let offers = listed[0]["sample"]["offers"].as_array().unwrap();
    assert!(offers.contains(&json!("view-screen")), "{listed}");
    assert!(!offers.contains(&json!("run-ai-task")), "{listed}");
    assert!(listed[0]["sample"]["ai"].is_null(), "{listed}");
    // Quiet on both sides: not among the sessions, no trace among the
    // host's trusted devices, nobody asked; the host lists its watcher.
    assert_eq!(controller.sessions.list(), json!([]));
    assert_eq!(host.sessions.list(), json!([]));
    assert!(host.access.trusted().is_empty());
    let watchers = host.sessions.watchers();
    assert_eq!(
        watchers[0]["device_id"],
        json!(controller.identity.device_id())
    );
    assert!(watchers[0]["since"].as_u64().unwrap() > 0);
    // `see-status` turned off ends it at the next sample.
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    let until = Instant::now() + crate::system::SAMPLE_EVERY * 3;
    while state(&controller, id) == Some(State::Connected) && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(50)).await;
    }
    assert_eq!(state(&controller, id), Some(State::Closed));
    let until = Instant::now() + Duration::from_secs(2);
    while host.sessions.watchers() != json!([]) && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(host.sessions.watchers(), json!([]));
}

/// A watcher whose Home hides asks its host for the slow pace, and for
/// the usual one as Home shows again, on the session it has (regression:
/// Home dropped its watches as it hid and dialed every host again as it
/// showed).
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_watcher_changes_its_pace_on_the_same_session() {
    let host = host_with(vec![Permission::SeeStatus]);
    let controller = device("1.0.1");
    let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
    assert_eq!(state(&controller, id), Some(State::Connected));
    let dialed = host.identity.device_id();
    for (slow, watchers) in [(true, 1), (false, 0)] {
        controller.watching.expect_slow(&dialed, slow);
        let until = Instant::now() + Duration::from_secs(2);
        while crate::system::slow_watchers() != watchers && Instant::now() < until {
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(crate::system::slow_watchers(), watchers, "slow: {slow}");
        assert_eq!(state(&controller, id), Some(State::Connected));
    }
}

/// A watcher is admitted only by a password or key within the grants,
/// never by asking the host's user; with nobody at the computer only
/// the permanent password (or a key) admits.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_watcher_never_asks() {
    let host = host_with(vec![Permission::ViewScreen]);
    let controller = device("1.0.1");
    let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
    assert_eq!(
        failure(&controller, id),
        Some(Failure::Refused(Refusal::Denied))
    );
    let (id, _task) = watch(&host, &controller, "").await;
    assert_eq!(
        failure(&controller, id),
        Some(Failure::Refused(Refusal::Denied))
    );
    assert_eq!(host.access.pending(), json!([]), "nobody was asked");
    host.access
        .set_password_grants(vec![Permission::SeeStatus])
        .unwrap();
    host.access.set_serve(Serve::Unattended);
    let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
    assert_eq!(
        failure(&controller, id),
        Some(Failure::Refused(Refusal::Absent))
    );
    let (id, task) = watch(&host, &controller, "long-lived-pw").await;
    assert_eq!(state(&controller, id), Some(State::Connected));
    task.abort();
}

/// Watchers have a limit of their own, apart from the desktop sessions.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn watchers_have_a_limit_of_their_own() {
    let host = host_with(vec![Permission::SeeStatus]);
    for _ in 0..crate::watch::MAX_WATCHERS {
        let (id, _) = host.sessions.open(Role::Host, "100000009");
        host.sessions.update(id, |e| {
            e.kind = Kind::Watch;
            e.state = State::Connected;
        });
    }
    assert_eq!(host.sessions.connected_hosts(), 0, "not desktop sessions");
    let controller = device("1.0.1");
    let (id, _task) = watch(&host, &controller, "k7mq2xpa").await;
    assert_eq!(
        failure(&controller, id),
        Some(Failure::Refused(Refusal::Busy))
    );
}
