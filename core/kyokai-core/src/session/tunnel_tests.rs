use super::tests::{device, session};
use super::*;
use crate::tunnel::Service;
use crate::tunnel::tests::serve_on;

/// A listener standing in for a service on this computer, which `reach`
/// dials for `s`.
async fn service(s: Service) -> tokio::net::TcpListener {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    serve_on(s, l.local_addr().unwrap().port());
    l
}

/// Lets a host's temporary password admit within `grants`.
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

/// Opens a tunnel to `s` from the controller over an in-memory pipe and
/// lets `decide` answer the host's confirmation.
/// Returns: the controller's session id once it settled, and the
/// confirmation the host showed, if any.
async fn open(
    host: &Arc<Ctx>,
    controller: &Arc<Ctx>,
    s: Service,
    password: &str,
    decide: Option<Vec<Permission>>,
) -> (u64, Option<Value>) {
    let (a, b) = tokio::io::duplex(1 << 16);
    let from = Source {
        network: 1,
        ip: "10.126.126.2".parse().unwrap(),
    };
    tokio::spawn(serve(host.clone(), b, from));
    let dialed = host.identity.device_id();
    let (id, stop) = begin_as(controller, &dialed, Remember::default(), Kind::Tunnel(s));
    let password = zeroize::Zeroizing::new(password.to_owned());
    let want = vec![s.permission()];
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
    let mut asked = None;
    for _ in 0..400 {
        tokio::time::sleep(Duration::from_millis(20)).await;
        if asked.is_none()
            && let Some(q) = host
                .access
                .pending()
                .as_array()
                .and_then(|a| a.first().cloned())
        {
            host.access
                .decide(q["id"].as_u64().unwrap(), decide.clone())
                .unwrap();
            asked = Some(q);
        }
        let st = session(controller, id)["state"].clone();
        if st != "connecting" && st != "confirming" {
            break;
        }
    }
    (id, asked)
}

/// Reads the host's next bytes through the GUI's end of a tunnel.
async fn next(ends: &crate::tunnel::Ends) -> Option<Vec<u8>> {
    tokio::time::timeout(Duration::from_secs(5), async {
        ends.down.lock().await.recv().await
    })
    .await
    .expect("bytes or the end in time")
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_tunnel_carries_bytes_and_ends_with_its_service() {
    let listener = service(Service::Ssh).await;
    let served = tokio::spawn(async move {
        let (mut s, _) = listener.accept().await.unwrap();
        s.write_all(b"SSH-2.0-test\r\n").await.unwrap();
        let mut hello = [0u8; 5];
        s.read_exact(&mut hello).await.unwrap();
        s.write_all(&hello.to_ascii_uppercase()).await.unwrap();
        // The service ends the connection.
    });
    let host = host_with(vec![Permission::UseSsh]);
    let controller = device("1.0.1");
    let (id, asked) = open(&host, &controller, Service::Ssh, "k7mq2xpa", None).await;
    assert!(asked.is_none(), "within the grants: nobody is asked");
    let s = session(&controller, id);
    assert_eq!(s["state"], "connected", "{s}");
    assert_eq!(s["service"], "ssh");
    assert_eq!(s["granted"], json!(["use-ssh"]));
    // The host lists it with its service, apart from desktop sessions.
    let listed = host.sessions.list();
    assert_eq!(listed[0]["service"], "ssh", "{listed}");
    assert_eq!(host.sessions.connected_hosts(), 0, "not a desktop session");
    assert_eq!(host.sessions.connected(|k| matches!(k, Kind::Tunnel(_))), 1);
    let ends = controller.sessions.tunnel(id).unwrap();
    assert_eq!(next(&ends).await.unwrap(), b"SSH-2.0-test\r\n");
    ends.up.send(b"hello".to_vec()).await.unwrap();
    assert_eq!(next(&ends).await.unwrap(), b"HELLO");
    served.await.unwrap();
    assert!(next(&ends).await.is_none(), "it ends with the service");
    let until = Instant::now() + Duration::from_secs(5);
    while session(&controller, id)["state"] == "connected" && Instant::now() < until {
        tokio::time::sleep(Duration::from_millis(20)).await;
    }
    assert_eq!(session(&controller, id)["state"], "closed");
}

/// A service's permission works like any other: outside the password
/// grants the host's user is asked, and with nobody there it is refused.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn outside_the_grants_the_host_user_is_asked() {
    let listener = service(Service::Rdp).await;
    // A service that keeps its connections open.
    tokio::spawn(async move {
        let mut open = Vec::new();
        while let Ok((s, _)) = listener.accept().await {
            open.push(s);
        }
    });
    let host = host_with(vec![Permission::ViewScreen]);
    let controller = device("1.0.1");
    let rdp = Some(vec![Permission::UseRdp]);
    let (id, asked) = open(&host, &controller, Service::Rdp, "k7mq2xpa", rdp).await;
    let asked = asked.expect("the host's user is asked");
    assert_eq!(asked["service"], "rdp");
    assert_eq!(asked["want"], json!(["use-rdp"]));
    assert_eq!(session(&controller, id)["granted"], json!(["use-rdp"]));
    // Denied, or allowed without the service's permission: refused.
    let (id, _) = open(&host, &controller, Service::Rdp, "k7mq2xpa", Some(vec![])).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "denied"})
    );
    // Nobody at the computer: refused, the permanent password too.
    host.access.set_serve(Serve::Unattended);
    host.access
        .slots
        .lock()
        .unwrap()
        .set_permanent(
            host.access.secrets(),
            Some("long-lived-pw"),
            &host.identity.public_key(),
        )
        .unwrap();
    let (id, _) = open(&host, &controller, Service::Rdp, "long-lived-pw", None).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "absent"})
    );
    // Within the grants it goes unattended.
    host.access
        .set_password_grants(vec![Permission::UseRdp])
        .unwrap();
    let (id, _) = open(&host, &controller, Service::Rdp, "long-lived-pw", None).await;
    assert_eq!(session(&controller, id)["state"], "connected");
}

#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_service_that_is_down_is_refused_by_name() {
    // A port nothing listens on.
    drop(service(Service::Vnc).await);
    let host = host_with(vec![Permission::UseVnc]);
    let controller = device("1.0.1");
    let (id, _) = open(&host, &controller, Service::Vnc, "k7mq2xpa", None).await;
    assert_eq!(
        session(&controller, id)["failure"],
        json!({"refused": "service-down"})
    );
}

/// A tunnel reaches its service on the port the host's user set, not the
/// standard one; port 0 is refused.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn a_tunnel_reaches_the_port_its_host_set() {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let host = host_with(vec![Permission::UseSsh]);
    let ports = crate::access::ServicePorts {
        ssh: Some(l.local_addr().unwrap().port()),
        ..Default::default()
    };
    host.access.set_service_ports(ports).unwrap();
    assert_eq!(host.access.service_ports(), ports);
    let controller = device("1.0.1");
    let (id, _) = open(&host, &controller, Service::Ssh, "k7mq2xpa", None).await;
    assert_eq!(session(&controller, id)["state"], "connected");
    let reached = tokio::time::timeout(Duration::from_secs(5), l.accept()).await;
    assert!(matches!(reached, Ok(Ok(_))), "the set port was dialed");
    let zero = crate::access::ServicePorts {
        vnc: Some(0),
        ..Default::default()
    };
    assert!(host.access.set_service_ports(zero).is_err());
    assert_eq!(host.access.service_ports(), ports, "unchanged");
}

/// A host that announced no tunnels never gets asked for one: the
/// controller stops after its hello, before frame 3.
#[tokio::test(flavor = "multi_thread", worker_threads = 2)]
async fn legacy_hosts_never_get_a_tunnel_request() {
    let host = device("0.4.0");
    let controller = device("1.0.1");
    let dialed = host.identity.device_id();
    let (a, mut b) = tokio::io::duplex(1 << 16);
    let kind = Kind::Tunnel(Service::Ssh);
    let (id, stop) = begin_as(&controller, &dialed, Remember::default(), kind);
    let password = zeroize::Zeroizing::new("k7mq2xpa".to_owned());
    let want = vec![Permission::UseSsh];
    let c = controller.clone();
    let dialing =
        tokio::spawn(async move { connect(c, id, stop, a, dialed, password, want, None).await });
    let (mut hs, my_static) = noise(false).unwrap();
    let mut buf = vec![0u8; MAX_FRAME];
    let f = read_frame(&mut b).await.unwrap();
    hs.read_message(&f, &mut buf).unwrap();
    let hello = HostHello {
        protocol: PROTOCOL,
        version: "0.4.0".into(),
        source: SOURCE_URL.into(),
        device_key: STANDARD.encode(host.identity.public_key()),
        signature: sign_static(&host.identity, &my_static),
        features: Vec::new(),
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
    assert!(matches!(dialing.await.unwrap(), Outcome::Done));
    assert!(read_frame(&mut b).await.is_err(), "no frame 3");
    assert_eq!(session(&controller, id)["failure"], "unsupported");
}
