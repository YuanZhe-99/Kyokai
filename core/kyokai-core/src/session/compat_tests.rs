use super::*;

#[test]
fn legacy_peers_parse_the_hellos_a_new_build_sends() {
    let host = HostHello {
        protocol: PROTOCOL,
        version: "0.4.1".into(),
        source: SOURCE_URL.into(),
        device_key: "k".into(),
        signature: "s".into(),
        features: vec![feature::STATUS.into(), feature::TUNNEL.into()],
        name: None,
        pq_kem: Some(PqKemHello {
            alg: crate::pq::KEM_ALG.into(),
            ek: "ek".into(),
        }),
        pq_device_key: Some("pqk".into()),
        pq_signature: Some("pqs".into()),
        mygo_node_id: Some("e4a91c087b3d2f10".into()),
        mygo_node_id_sig: Some("nsig".into()),
        mygo_node_id_pq_sig: Some("npqsig".into()),
    };
    let old: legacy::HostHello =
        serde_json::from_value(serde_json::to_value(&host).unwrap()).unwrap();
    assert_eq!(old.protocol, 10);
    // What a new controller sends a legacy host: no permission it lacks.
    let want = crate::access::wire_want(
        &[
            Permission::ViewScreen,
            Permission::SeeStatus,
            Permission::UseSsh,
        ],
        &Peer::default(),
    );
    let client = ClientHello {
        protocol: PROTOCOL,
        version: "0.4.1".into(),
        device_key: "k".into(),
        signature: "s".into(),
        want: want.into(),
        requests: None,
        about: None,
        resume: None,
        features: our_features(),
        keys: vec![crate::keys::Proof {
            key: "k".into(),
            signature: "s".into(),
            kind: None,
        }],
        tunnel: Some(crate::tunnel::Service::Ssh),
        watch: true,
        nanokvm: false,
        moves: false,
        pq_device_key: None,
        pq_signature: None,
        mygo_node_id: Some("e4a91c087b3d2f10".into()),
        mygo_node_id_sig: Some("nsig".into()),
        mygo_node_id_pq_sig: None,
    };
    let old: legacy::ClientHello =
        serde_json::from_value(serde_json::to_value(&client).unwrap()).unwrap();
    assert_eq!(old.want, vec![legacy::Permission::ViewScreen]);
    let verdict = Verdict {
        accepted: true,
        granted: vec![Permission::ViewScreen],
        reason: None,
        resume: None,
        about: None,
        via: Some(Via::Key),
        key: Some("k".into()),
        media_key: None,
        direct_endpoints: Some(vec!["192.168.1.20".into(), "workstation.local".into()]),
    };
    let old: legacy::Verdict =
        serde_json::from_value(serde_json::to_value(&verdict).unwrap()).unwrap();
    assert!(old.accepted);
}

#[test]
fn want_is_filtered_by_what_the_host_announced() {
    let want = [
        Permission::ViewScreen,
        Permission::SeeStatus,
        Permission::UseRdp,
    ];
    let cases: [(&[&str], &[Permission]); 4] = [
        (&[], &[Permission::ViewScreen]),
        (
            &[feature::STATUS],
            &[Permission::ViewScreen, Permission::SeeStatus],
        ),
        (
            &[feature::TUNNEL],
            &[Permission::ViewScreen, Permission::UseRdp],
        ),
        (&[feature::STATUS, feature::TUNNEL], &want),
    ];
    for (features, expect) in cases {
        let peer = Peer {
            features: features.iter().map(|f| f.to_string()).collect(),
        };
        assert_eq!(
            crate::access::wire_want(&want, &peer),
            expect,
            "{features:?}"
        );
    }
}

#[test]
fn new_builds_ignore_unknown_types_and_names() {
    // A hello from 0.4.0: no features.
    let old = r#"{"protocol":10,"version":"0.4.0","source":"s","device_key":"k","signature":"s"}"#;
    let host: HostHello = serde_json::from_str(old).unwrap();
    assert!(host.features.is_empty());
    let m: Message = serde_json::from_str(r#"{"type":"from-the-future","x":1}"#).unwrap();
    assert!(matches!(m, Message::Unknown));
    let m: Message = serde_json::from_str(r#"{"type":"action","action":"teleport"}"#).unwrap();
    assert!(matches!(
        m,
        Message::Action {
            action: SessionAction::Unknown
        }
    ));
    let m: Message =
        serde_json::from_str(r#"{"type":"ai-command","id":1,"command":"dance"}"#).unwrap();
    assert!(matches!(m, Message::Unknown));
    let m: Message =
        serde_json::from_str(r#"{"type":"ai-start","key":"k","instruction":"hi"}"#).unwrap();
    assert!(matches!(m, Message::Unknown));
    let v: Verdict = serde_json::from_str(
        r#"{"accepted":true,"granted":["view-screen","run-ai-task","levitate"]}"#,
    )
    .unwrap();
    assert_eq!(v.granted, vec![Permission::ViewScreen]);
    // A protocol outside the range is still refused.
    assert!(speaks(10) && !speaks(9) && !speaks(PROTOCOL + 1));
}
