use super::tests::{attempt_with, device, session};
use super::*;

/// Gives the controller an ML-DSA-65 sign-in key from `seed` and lets it
/// connect to the host under `name`. Returns: the controller's key id.
pub(super) fn pair(host: &Ctx, controller: &Ctx, seed: [u8; 32], name: &str) -> String {
    let kept = crate::keys::add_login(
        controller.access.secrets(),
        "",
        &STANDARD.encode(seed),
        Some(crate::keys::KeyType::MlDsa65),
    )
    .unwrap();
    let line = kept["public"].as_str().unwrap();
    crate::keys::add_authorized(host.access.secrets(), name, line).unwrap();
    kept["id"].as_str().unwrap().to_owned()
}

/// Ends a controller's session that connected.
fn close(controller: &Ctx, id: u64) {
    let _ = controller.sessions.close(id);
}

/// What a key login signs is the handshake after frame 2: the host
/// reads it right after writing frame 2, the controller right after
/// reading it, and both must see the same.
#[test]
fn both_sides_hash_frame_2_alike() {
    let (mut i, _) = noise(true).unwrap();
    let (mut r, _) = noise(false).unwrap();
    let (mut msg, mut out) = (vec![0u8; MAX_FRAME], vec![0u8; MAX_FRAME]);
    let n = i.write_message(&[], &mut msg).unwrap();
    r.read_message(&msg[..n], &mut out).unwrap();
    let n = r.write_message(b"{\"host_hello\":1}", &mut msg).unwrap();
    let host_h2 = r.get_handshake_hash().to_vec();
    i.read_message(&msg[..n], &mut out).unwrap();
    let controller_h2 = i.get_handshake_hash().to_vec();
    assert_eq!(host_h2, controller_h2);
    let n = i.write_message(b"{\"client_hello\":1}", &mut msg).unwrap();
    r.read_message(&msg[..n], &mut out).unwrap();
    assert_eq!(i.get_handshake_hash(), r.get_handshake_hash());
    assert_ne!(
        i.get_handshake_hash(),
        host_h2.as_slice(),
        "frame 3 moves it on"
    );
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_key_admits_within_the_grants_and_is_remembered() {
    use Permission::*;
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access.set_password_grants(vec![ViewScreen]).unwrap();
    let key = pair(&host, &controller, [11; 32], "laptop");
    let dialed = host.identity.device_id();
    // No password: the key admits within the grants, without asking.
    let id = attempt_with(&host, &controller, &dialed, "", None, vec![ViewScreen]).await;
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    assert_eq!(
        controller.access.saved(&dialed).key.as_deref(),
        Some(key.as_str())
    );
    assert!(crate::keys::authorized(host.access.secrets())[0].last > 0);
    close(&controller, id);
    // More than the grants: the host's user is asked (and allows).
    let want = vec![ViewScreen, UseSsh];
    let id = attempt_with(&host, &controller, &dialed, "", Some(want.clone()), want).await;
    let s = session(&controller, id);
    assert_eq!(s["granted"], json!(["view-screen", "use-ssh"]), "{s}");
    close(&controller, id);
    // The key no longer authorized: the password gets in, and the key
    // remembered for this host is forgotten.
    let a = crate::keys::authorized(host.access.secrets());
    crate::keys::remove_authorized(host.access.secrets(), &a[0].id).unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    let id = attempt_with(
        &host,
        &controller,
        &dialed,
        "k7mq2xpa",
        None,
        vec![ViewScreen],
    )
    .await;
    assert_eq!(session(&controller, id)["state"], "connected");
    assert_eq!(controller.access.saved(&dialed).key, None);
    close(&controller, id);
}

/// With nobody at the computer a key admits like the permanent
/// password, while Connect without asking is on.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn nobody_there_a_key_admits_like_the_permanent_password() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    pair(&host, &controller, [12; 32], "laptop");
    host.access.set_serve(Serve::Unattended);
    let dialed = host.identity.device_id();
    let want = vec![Permission::ViewScreen, Permission::ControlInput];
    let id = attempt_with(&host, &controller, &dialed, "", None, want.clone()).await;
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["granted"], json!(["view-screen"]));
    close(&controller, id);
    host.access.set_without_asking(false).unwrap();
    let id = attempt_with(&host, &controller, &dialed, "", None, want).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "absent"})
    );
}

/// Regression: a host whose engine restarted (as when its helper is
/// updated) no longer knows the resume token, and the controller's
/// next attempt fell back to a login without its key, so the host asked
/// its user, whom a controller at a distance cannot be. Now the key goes
/// with a resume too, and the password stays with every attempt: either
/// signs in again without asking.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_resume_the_host_forgot_signs_in_again_without_asking() {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    pair(&host, &controller, [14; 32], "laptop");
    let dialed = host.identity.device_id();
    for password in ["", "k7mq2xpa"] {
        let (a, b) = tokio::io::duplex(1 << 16);
        let from = Source {
            network: 1,
            ip: "10.126.126.2".parse().unwrap(),
        };
        tokio::spawn(serve(host.clone(), b, from));
        let (id, stop) = begin(&controller, &dialed, Remember::default());
        tokio::spawn(connect(
            controller.clone(),
            id,
            stop,
            a,
            dialed.clone(),
            zeroize::Zeroizing::new(password.to_owned()),
            vec![Permission::ViewScreen],
            Some(zeroize::Zeroizing::new("forgotten".to_owned())),
        ));
        let mut state = Value::Null;
        for _ in 0..200 {
            assert_eq!(
                host.access.pending(),
                json!([]),
                "password {password:?}: the host's user was asked"
            );
            state = session(&controller, id);
            if state["state"] == "connected" || state["state"] == "failed" {
                break;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        assert_eq!(
            state["state"], "connected",
            "password {password:?}: {state}"
        );
        close(&controller, id);
    }
}

/// Plays a host announcing `features` up to the controller's hello,
/// which dials it with a password; `pinned`: the controller pinned the
/// host's key before.
/// Returns: the hello as it came, as JSON.
async fn hello_to(features: &[&str], pinned: bool) -> Value {
    let host = device("1.0.0");
    let controller = device("1.0.1");
    pair(&host, &controller, [13; 32], "laptop");
    let dialed = host.identity.device_id();
    if pinned {
        let key = STANDARD.encode(host.identity.public_key());
        controller
            .access
            .pin_host(&dialed, &key, &About::default(), "", &[], None, None)
            .unwrap();
    }
    let (a, mut b) = tokio::io::duplex(1 << 16);
    let (id, stop) = begin(&controller, &dialed, Remember::default());
    let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
    let want = vec![Permission::ViewScreen];
    tokio::spawn(connect(
        controller.clone(),
        id,
        stop,
        a,
        dialed,
        password,
        want,
        None,
    ));
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let f = read_frame(&mut b).await.unwrap();
    hs.read_message(&f, &mut buf).unwrap();
    let hello = HostHello {
        protocol: PROTOCOL,
        version: "1.0.0".into(),
        source: SOURCE_URL.into(),
        device_key: STANDARD.encode(host.identity.public_key()),
        signature: sign_static(&host.identity, &my_static),
        features: features.iter().map(|f| f.to_string()).collect(),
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
    write_frame(&mut b, &buf[..n]).await.unwrap();
    let f = read_frame(&mut b).await.unwrap();
    let n = hs.read_message(&f, &mut buf).unwrap();
    serde_json::from_slice(&buf[..n]).unwrap()
}

/// Keys go only to a host that announced `key-login` (and `pq-identity`
/// for ML-DSA-65 keys): a 0.4.0 or classical-only host gets no ML-DSA-65
/// key proofs.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn keys_go_only_to_hosts_that_take_them() {
    let old = hello_to(&[], true).await;
    assert!(old.get("keys").is_none(), "{old}");
    let classical = hello_to(&[feature::KEY_LOGIN], true).await;
    assert!(
        classical.get("keys").is_none(),
        "ML-DSA-65 keys require pq-identity: {classical}"
    );
    let new = hello_to(&[feature::KEY_LOGIN, feature::PQ_IDENTITY], true).await;
    assert_eq!(new["keys"].as_array().map(Vec::len), Some(1), "{new}");
    assert!(new["about"].is_object(), "a key may admit before any login");
}

/// Regression: with a password typed, keys went to a host not pinned
/// yet, and the verdict of a member who ground the Device ID was taken
/// "via key" and pinned. Now only the password authenticates such a
/// host, so no key goes to it.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn with_a_password_keys_go_only_to_a_pinned_host() {
    let unpinned = hello_to(&[feature::KEY_LOGIN, feature::PQ_IDENTITY], false).await;
    assert!(unpinned.get("keys").is_none(), "{unpinned}");
    assert!(unpinned["about"].is_null(), "{unpinned}");
}
