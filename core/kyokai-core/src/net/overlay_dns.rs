//! Dedicated DNS for routed overlay names. The Go engine uses the same Hub-first
//! selection in resolveOverlayHost. Never consult the system's resolver list.

use super::{
    AssistantSnapshot, AssistantState, is_forbidden_direct_ip, is_overlay_name,
    is_valid_host_domain,
};
use hickory_proto::op::{Message, MessageType, OpCode, Query, ResponseCode};
use hickory_proto::rr::{DNSClass, Name, RData, RecordType};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::time::Duration;
use tokio::net::UdpSocket;
use tokio::time::{Instant, timeout_at};

// Public virtual service endpoints shared with MyGo-Network/netaddr.
const QUAD100: SocketAddr = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(100, 100, 100, 100)), 53);
const EASYTIER: SocketAddr = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(100, 100, 100, 101)), 53);
const FUSION: SocketAddr = SocketAddr::new(IpAddr::V4(Ipv4Addr::new(100, 100, 100, 53)), 53);
const QUERY_BUDGET: Duration = Duration::from_millis(800);

/// Select one numeric resolver. Invalid Hub configuration never changes the DNS scope.
pub(super) fn server(snapshot: &AssistantSnapshot, host: &str) -> Option<SocketAddr> {
    if snapshot.suspended || !is_overlay_name(host) || !is_valid_host_domain(host) {
        return None;
    }
    if snapshot.active()
        && let Some(raw) = snapshot.dns_addr.as_deref()
    {
        let addr = raw
            .parse::<SocketAddr>()
            .ok()
            .or_else(|| raw.parse::<IpAddr>().ok().map(|ip| SocketAddr::new(ip, 53)))?;
        return (addr.port() != 0
            && (addr.ip().to_canonical().is_loopback()
                || [FUSION, QUAD100, EASYTIER].contains(&addr)))
        .then_some(addr);
    }
    let host = host.trim_end_matches('.').to_ascii_lowercase();
    if host.ends_with(".ts.net") {
        Some(QUAD100)
    } else if host.ends_with(".et.net") {
        Some(EASYTIER)
    } else {
        None
    }
}

/// Recheck current proxy requirements and suspension before sending or consuming a reply.
fn selected(snapshot: &AssistantSnapshot, host: &str) -> Option<SocketAddr> {
    if snapshot.socks5_for_address(host) != Ok(None) {
        return None;
    }
    server(snapshot, host)
}

/// Resolve both families within one deadline, retaining a timely answer from either family.
pub(super) async fn lookup(
    state: &AssistantState,
    host: &str,
    port: u16,
    wait: Duration,
) -> Option<Vec<SocketAddr>> {
    let deadline = Instant::now() + wait.min(QUERY_BUDGET);
    let resolver = selected(&*state.lock().ok()?, host)?;
    let mut name = Name::from_ascii(host).ok()?;
    name.set_fqdn(true);
    let query = |kind| {
        timeout_at(
            deadline,
            exchange(state, host, resolver, Query::query(name.clone(), kind)),
        )
    };
    let (v4, v6) = tokio::join!(query(RecordType::A), query(RecordType::AAAA));
    if selected(&*state.lock().ok()?, host)? != resolver {
        return None;
    }
    let mut out = Vec::new();
    for ip in [v4, v6]
        .into_iter()
        .filter_map(|result| result.ok().flatten())
        .flatten()
    {
        let address = SocketAddr::new(ip, port);
        if !out.contains(&address) {
            out.push(address);
        }
    }
    (!out.is_empty()).then_some(out)
}

/// A connected, ephemeral socket confines replies to the selected resolver.
async fn exchange(
    state: &AssistantState,
    host: &str,
    resolver: SocketAddr,
    question: Query,
) -> Option<Vec<IpAddr>> {
    let mut random = [0; 2];
    getrandom::fill(&mut random).ok()?;
    let id = u16::from_ne_bytes(random);
    let mut request = Message::new();
    request
        .set_id(id)
        .set_recursion_desired(true)
        .add_query(question.clone());
    let wire = request.to_vec().ok()?;
    let any = if resolver.is_ipv4() {
        IpAddr::V4(Ipv4Addr::UNSPECIFIED)
    } else {
        IpAddr::V6(Ipv6Addr::UNSPECIFIED)
    };
    let socket = UdpSocket::bind(SocketAddr::new(any, 0)).await.ok()?;
    socket.connect(resolver).await.ok()?;
    loop {
        socket.writable().await.ok()?;
        let snapshot = state.lock().ok()?;
        if selected(&snapshot, host)? != resolver {
            return None;
        }
        match socket.try_send(&wire) {
            Ok(n) if n == wire.len() => break,
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => continue,
            _ => return None,
        }
    }
    let mut buf = [0; 4097];
    let n = socket.recv(&mut buf).await.ok()?;
    if n == buf.len() {
        return None;
    }
    Some(answers(&buf[..n], id, &question))
}

/// Accept only matching IN answers. Do not chase aliases or consume additional records.
fn answers(wire: &[u8], id: u16, question: &Query) -> Vec<IpAddr> {
    let Ok(reply) = Message::from_vec(wire) else {
        return Vec::new();
    };
    if reply.id() != id
        || reply.message_type() != MessageType::Response
        || reply.op_code() != OpCode::Query
        || reply.truncated()
        || reply.response_code() != ResponseCode::NoError
        || reply.queries() != std::slice::from_ref(question)
    {
        return Vec::new();
    }
    reply
        .answers()
        .iter()
        .filter_map(|record| {
            if record.name() != question.name() || record.dns_class() != DNSClass::IN {
                return None;
            }
            let ip = match (question.query_type(), record.data()) {
                (RecordType::A, RData::A(a)) => IpAddr::V4(a.0),
                (RecordType::AAAA, RData::AAAA(a)) => IpAddr::V6(a.0).to_canonical(),
                _ => return None,
            };
            (!is_forbidden_direct_ip(ip, false)
                && !matches!(ip, IpAddr::V4(v4) if v4.is_broadcast()))
            .then_some(ip)
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use hickory_proto::rr::{
        Record,
        rdata::{A, AAAA},
    };

    /// A saved route keeps its service port and a valid family even if the other returns no data.
    #[tokio::test]
    async fn routed_lookup_uses_only_the_selected_hub() {
        let hub = UdpSocket::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let state = AssistantState::default();
        *state.lock().unwrap() = AssistantSnapshot {
            enabled: true,
            connected: true,
            dataplane: "tun".into(),
            dns_addr: Some(hub.local_addr().unwrap().to_string()),
            socks5_by_network: Some(Default::default()),
            ..Default::default()
        };
        let good = Ipv4Addr::new(192, 0, 2, 8);
        let port = super::super::KYOKAI_PORT + 1;
        let saved = format!("fixture.ET.NET.:{port}");
        let serve = async {
            let mut buf = [0; 512];
            let mut families = std::collections::HashSet::new();
            for _ in 0..2 {
                let (n, source) = hub.recv_from(&mut buf).await.unwrap();
                let mut message = Message::from_vec(&buf[..n]).unwrap();
                let question = message.queries()[0].clone();
                assert_eq!(
                    question.name(),
                    &Name::from_ascii("fixture.et.net.").unwrap()
                );
                assert!(families.insert(question.query_type()));
                message.set_message_type(MessageType::Response);
                if question.query_type() == RecordType::A {
                    message.add_answer(Record::from_rdata(
                        question.name().clone(),
                        1,
                        RData::A(A(good)),
                    ));
                }
                hub.send_to(&message.to_vec().unwrap(), source)
                    .await
                    .unwrap();
            }
        };
        let resolve = super::super::direct_addresses(&saved, QUERY_BUDGET, &state);
        let (_, result) = tokio::time::timeout(Duration::from_secs(2), async {
            tokio::join!(serve, resolve)
        })
        .await
        .unwrap();
        assert_eq!(result.ok(), Some(vec![SocketAddr::from((good, port))]));
        state.lock().unwrap().suspended = true;
        assert!(
            super::super::direct_addresses(&saved, QUERY_BUDGET, &state)
                .await
                .is_err()
        );
        assert_eq!(
            hub.try_recv_from(&mut [0; 512]).unwrap_err().kind(),
            std::io::ErrorKind::WouldBlock
        );
    }

    /// Third-party networks have separate resolvers. An explicit Hub never falls back.
    #[test]
    fn selection_respects_zone_and_active_hub() {
        let mut snapshot = AssistantSnapshot::default();
        let ts = "fixture.test.ts.net";
        let et = "fixture.et.net";
        assert_eq!(server(&snapshot, ts), Some(QUAD100));
        assert_eq!(server(&snapshot, et), Some(EASYTIER));
        assert_eq!(server(&snapshot, "test.ts.net"), None);
        assert_eq!(server(&snapshot, "fixture.mygo.internal"), None);
        snapshot.enabled = true;
        snapshot.connected = true;
        snapshot.dns_addr = Some("fixture.invalid".into());
        assert_eq!(server(&snapshot, ts), None);
        let hub = SocketAddr::from((Ipv6Addr::LOCALHOST, super::super::KYOKAI_PORT));
        snapshot.dns_addr = Some(hub.to_string());
        assert_eq!(server(&snapshot, et), Some(hub));
        assert_eq!(server(&snapshot, "fixture.mygo.internal"), Some(hub));
        snapshot.suspended = true;
        assert_eq!(server(&snapshot, et), None);
    }

    /// Only exact answers to the original question and transaction may become dial targets.
    #[test]
    fn responses_filter_every_record_and_reject_mismatches() {
        let name = Name::from_ascii("fixture.et.net.").unwrap();
        let other = Name::from_ascii("other.et.net.").unwrap();
        let question = Query::query(name.clone(), RecordType::A);
        let good = Ipv4Addr::new(192, 0, 2, 7);
        let mut reply = Message::new();
        reply
            .set_id(7)
            .set_message_type(MessageType::Response)
            .add_query(question.clone());
        for (owner, ip) in [
            (other, good),
            (name.clone(), Ipv4Addr::LOCALHOST),
            (name.clone(), good),
            (name.clone(), Ipv4Addr::UNSPECIFIED),
        ] {
            reply.add_answer(Record::from_rdata(owner, 1, RData::A(A(ip))));
        }
        let wire = reply.to_vec().unwrap();
        assert_eq!(answers(&wire, 7, &question), vec![IpAddr::V4(good)]);
        assert!(answers(&wire, 8, &question).is_empty());
        let v6 = Query::query(name.clone(), RecordType::AAAA);
        assert!(answers(&wire, 7, &v6).is_empty());
        reply.set_truncated(true);
        assert!(answers(&reply.to_vec().unwrap(), 7, &question).is_empty());
        let mut reply = Message::new();
        reply
            .set_id(7)
            .set_message_type(MessageType::Response)
            .add_query(v6.clone());
        for ip in [Ipv4Addr::LOCALHOST, good] {
            reply.add_answer(Record::from_rdata(
                name.clone(),
                1,
                RData::AAAA(AAAA(ip.to_ipv6_mapped())),
            ));
        }
        assert_eq!(
            answers(&reply.to_vec().unwrap(), 7, &v6),
            vec![IpAddr::V4(good)]
        );
    }
}
