use super::tests::device;
use super::*;
use crate::net::{Ask, Choice, Network};

/// Serves `host` on a fresh port of 127.0.0.1, as it serves connections
/// by address. Returns: the address.
async fn listen(host: Arc<Ctx>) -> String {
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = l.local_addr().unwrap().port();
    tokio::spawn(async move {
        while let Ok((stream, from)) = l.accept().await {
            let from = Source {
                network: 0,
                ip: from.ip(),
            };
            tokio::spawn(serve(host.clone(), stream, from));
        }
    });
    format!("127.0.0.1:{port}")
}

/// A host whose temporary password admits a viewer without asking.
fn host() -> Arc<Ctx> {
    let host = device("1.0.0");
    host.access
        .slots
        .lock()
        .unwrap()
        .set_temporary("k7mq2xpa", &host.identity.public_key())
        .unwrap();
    host.access
        .set_password_grants(vec![Permission::ViewScreen])
        .unwrap();
    host
}

/// Connects to `device_id` over `route` and waits until the session
/// connected or ended. Returns: its entry in the status.
fn connect(net: &Network, controller: &Ctx, device_id: &str, route: Choice) -> Value {
    let id = net
        .connect(Ask {
            device_id: device_id.to_owned(),
            route,
            password: zeroize::Zeroizing::new("k7mq2xpa".into()),
            want: vec![Permission::ViewScreen],
            remember: Remember::default(),
            kind: Kind::Desktop,
        })
        .unwrap();
    let until = Instant::now() + Duration::from_secs(20);
    loop {
        let list = controller.sessions.list();
        let entry = list
            .as_array()
            .unwrap()
            .iter()
            .find(|e| e["id"] == id)
            .cloned()
            .unwrap_or(Value::Null);
        if matches!(
            entry["state"].as_str(),
            Some("connected" | "failed" | "closed")
        ) || Instant::now() > until
        {
            let _ = controller.sessions.close(id);
            return entry;
        }
        std::thread::sleep(Duration::from_millis(50));
    }
}

/// A known host keeps every address it was reached at; Auto skips an
/// address that does not answer and one where another device answers,
/// connects over the one that is the device and remembers how it went;
/// a route fixed by hand is used alone.
#[test]
fn auto_takes_the_route_that_is_the_device() {
    let (host, squatter, controller) = (host(), self::host(), device("1.0.0"));
    controller
        .access
        .set_by_address(crate::access::ByAddress {
            on: false,
            ..crate::access::ByAddress::default()
        })
        .unwrap();
    let net = Network::start(
        controller.access.secrets(),
        controller.clone(),
        false,
        &std::env::temp_dir().join("kyokai-net-test"),
    )
    .unwrap();
    let rt = net.handle();
    let (good, other) = rt.block_on(async { (listen(host.clone()).await, listen(squatter).await) });
    let id = host.identity.device_id();
    // The first connection, typed by address, makes it a known host.
    let first = connect(&net, &controller, &id, Choice::Address(good.clone()));
    assert_eq!(first["state"], "connected", "{first}");
    assert_eq!(first["route"], json!(good));
    let dead = "127.0.0.1:9";
    for a in [dead, other.as_str()] {
        controller
            .access
            .set_routes(&id, Some(a), None, None)
            .unwrap();
    }
    // What answers where.
    let probes = rt.block_on(net.dialer().probe(&id));
    let states: Vec<_> = probes
        .iter()
        .map(|p| (p.address.as_str(), p.state))
        .collect();
    assert_eq!(
        states,
        [
            (good.as_str(), "ok"),
            (dead, "unreachable"),
            (other.as_str(), "other-device")
        ]
    );
    assert!(probes[0].rtt_ms.is_some());
    // Auto connects over the device's own address.
    let auto = connect(&net, &controller, &id, Choice::Auto);
    assert_eq!(auto["state"], "connected", "{auto}");
    assert_eq!(auto["route"], json!(good));
    let known = controller.access.known(&id).unwrap();
    let addresses: Vec<_> = known.routes.iter().map(|r| r.address.as_str()).collect();
    assert_eq!(addresses, [good.as_str(), dead, other.as_str()]);
    assert!(known.routes[0].stats.last_ok > 0);
    // Fixed by hand on the squatter's address: that route alone, refused.
    controller
        .access
        .set_routes(&id, None, None, Some(&other))
        .unwrap();
    let route = Choice::ask(&controller, &id, None, None);
    assert_eq!(route, Choice::Address(other.clone()));
    let fixed = connect(&net, &controller, &id, route);
    assert_eq!(fixed["state"], "failed", "{fixed}");
    assert_eq!(fixed["failure"], "wrong-device");
}
