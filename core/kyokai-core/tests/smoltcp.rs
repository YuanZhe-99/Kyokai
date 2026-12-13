//! The data plane's TCP (doc/en-us/networking.md): EasyTier's in-process
//! smoltcp stack runs with CUBIC congestion control and Kyokai's changes for
//! lossy paths (core/third_party/smoltcp/KYOKAI.md). They come from Kyokai's
//! build, not EasyTier's code, so a smoltcp or EasyTier upgrade could drop
//! them silently; these tests fail when it does, most over a simulated link
//! (`simulate`).

use smoltcp::socket::tcp::{CongestionControl, Socket, SocketBuffer};

/// A TCP socket made the way EasyTier makes them (no controller chosen)
/// gets CUBIC: kyokai-core's `socket-tcp-cubic` feature reaches every
/// smoltcp socket in the build.
#[test]
fn every_tcp_socket_starts_with_cubic() {
    let socket = Socket::new(
        SocketBuffer::new(vec![0; 64]),
        SocketBuffer::new(vec![0; 64]),
    );
    assert_eq!(socket.congestion_control(), CongestionControl::Cubic);
}

/// The build takes smoltcp from core/third_party/smoltcp (core/Cargo.toml
/// [patch.crates-io]; a patch whose version no longer matches is dropped
/// with only a warning), and that copy keeps its retransmission timeout's
/// floor at 200 ms.
#[test]
fn the_vendored_smoltcp_retransmits_after_200_ms() {
    let lock = include_str!("../../Cargo.lock").replace("\r\n", "\n");
    let entry = lock
        .split("\n\n")
        .find(|p| p.contains("\nname = \"smoltcp\"\n"))
        .expect("smoltcp in Cargo.lock");
    assert!(
        !entry.contains("source ="),
        "smoltcp comes from a registry:\n{entry}"
    );
    let tcp = include_str!("../../third_party/smoltcp/src/socket/tcp.rs");
    assert!(tcp.contains("\nconst RTTE_MIN_RTO: u32 = 200;"));
}

/// One side's device in a simulated link: frames in, frames out.
#[derive(Default)]
struct Pipe {
    inbox: std::collections::VecDeque<Vec<u8>>,
    outbox: Vec<Vec<u8>>,
}

/// A frame `Pipe` hands to smoltcp.
struct Rx(Vec<u8>);

/// Where smoltcp writes a frame for `Pipe` to send.
struct Tx<'a>(&'a mut Vec<Vec<u8>>);

impl smoltcp::phy::RxToken for Rx {
    fn consume<R, F: FnOnce(&[u8]) -> R>(self, f: F) -> R {
        f(&self.0)
    }
}

impl smoltcp::phy::TxToken for Tx<'_> {
    fn consume<R, F: FnOnce(&mut [u8]) -> R>(self, len: usize, f: F) -> R {
        let mut b = vec![0; len];
        let r = f(&mut b);
        self.0.push(b);
        r
    }
}

impl smoltcp::phy::Device for Pipe {
    type RxToken<'a> = Rx;
    type TxToken<'a> = Tx<'a>;
    fn receive(&mut self, _: smoltcp::time::Instant) -> Option<(Rx, Tx<'_>)> {
        let f = self.inbox.pop_front()?;
        Some((Rx(f), Tx(&mut self.outbox)))
    }
    fn transmit(&mut self, _: smoltcp::time::Instant) -> Option<Tx<'_>> {
        Some(Tx(&mut self.outbox))
    }
    fn capabilities(&self) -> smoltcp::phy::DeviceCapabilities {
        let mut c = smoltcp::phy::DeviceCapabilities::default();
        c.max_transmission_unit = 1284;
        c.medium = smoltcp::phy::Medium::Ip;
        c
    }
}

/// The path of a simulated link (`simulate`).
struct Path<L> {
    /// The delay each way, in milliseconds.
    delay: u64,
    /// Says, for each A-to-B data segment sent the first time (by its first
    /// byte's offset in A's stream), whether the path loses it.
    lose: L,
    /// A rate in bytes a millisecond for A's frames, with a queue of 30 ms
    /// that drops what does not fit (none: no bottleneck).
    bottleneck: Option<u64>,
}

/// Simulate connects stack A (10.0.0.1) to stack B (10.0.0.2, port 47310)
/// over `path` and steps both a millisecond at a time, so the result is
/// exact, calling `app` with the time and A's and B's sockets each step
/// until it returns true.
/// Returns: how long that took and how many frames the bottleneck dropped.
/// Notes: a 1284-byte MTU, 128 KiB buffers and no Nagle, as on EasyTier's
/// data plane.
fn simulate(
    mut path: Path<impl FnMut(usize) -> bool>,
    mut app: impl FnMut(u64, &mut Socket<'static>, &mut Socket<'static>) -> bool,
) -> (u64, usize) {
    use std::collections::{HashSet, VecDeque};

    use smoltcp::iface::{Config, Interface, SocketSet};
    use smoltcp::time::{Duration, Instant};
    use smoltcp::wire::{HardwareAddress, IpAddress, IpCidr, Ipv4Packet, TcpPacket};

    let mut now = Instant::from_millis(0);
    let side = |n: u8, dev: &mut Pipe| {
        let mut config = Config::new(HardwareAddress::Ip);
        config.random_seed = n as u64;
        let mut iface = Interface::new(config, dev, now);
        iface.update_ip_addrs(|a| {
            a.push(IpCidr::new(IpAddress::v4(10, 0, 0, n), 24)).unwrap();
        });
        let mut set = SocketSet::new(vec![]);
        let mut s = Socket::new(
            SocketBuffer::new(vec![0; 128 << 10]),
            SocketBuffer::new(vec![0; 128 << 10]),
        );
        // As EasyTier makes its sockets.
        s.set_nagle_enabled(false);
        let h = set.add(s);
        (iface, set, h)
    };
    let (mut da, mut db) = (Pipe::default(), Pipe::default());
    let (mut ia, mut sa, ha) = side(1, &mut da);
    let (mut ib, mut sb, hb) = side(2, &mut db);
    sb.get_mut::<Socket>(hb).listen(47310).unwrap();
    sa.get_mut::<Socket>(ha)
        .connect(ia.context(), (IpAddress::v4(10, 0, 0, 2), 47310), 40000)
        .unwrap();

    // Frames on their way, in arrival order (the delay is fixed and the
    // bottleneck serves in order), and whether each goes to B.
    let mut wire: VecDeque<(Instant, bool, Vec<u8>)> = VecDeque::new();
    let (mut isn, mut seen) = (None, HashSet::new());
    let (mut free_at, mut dropped) = (now, 0);
    loop {
        assert!(now.total_millis() < 120_000, "the run did not finish");
        ia.poll(now, &mut da, &mut sa);
        ib.poll(now, &mut db, &mut sb);
        for (to_b, out) in [(true, &mut da.outbox), (false, &mut db.outbox)] {
            for f in out.drain(..) {
                let mut leave = now;
                if to_b {
                    let ip = Ipv4Packet::new_checked(&f[..]).unwrap();
                    let tcp = TcpPacket::new_checked(ip.payload()).unwrap();
                    if tcp.syn() {
                        isn = Some(tcp.seq_number());
                    }
                    if let Some(isn) = isn
                        && !tcp.payload().is_empty()
                    {
                        let start = tcp.seq_number() - isn - 1;
                        if seen.insert(start) && (path.lose)(start) {
                            continue;
                        }
                    }
                    if let Some(rate) = path.bottleneck {
                        let start = free_at.max(now);
                        if start - now > Duration::from_millis(30) {
                            dropped += 1;
                            continue;
                        }
                        free_at = start + Duration::from_micros(f.len() as u64 * 1000 / rate);
                        leave = free_at;
                    }
                }
                let at = leave + Duration::from_millis(path.delay);
                // The bottleneck delays only A's frames: keep arrival order.
                let i = wire.partition_point(|(t, _, _)| *t <= at);
                wire.insert(i, (at, to_b, f));
            }
        }
        while wire.front().is_some_and(|(at, _, _)| *at <= now) {
            let (_, to_b, f) = wire.pop_front().unwrap();
            if to_b {
                db.inbox.push_back(f)
            } else {
                da.inbox.push_back(f)
            }
        }
        let t = now.total_millis() as u64;
        if app(t, sa.get_mut::<Socket>(ha), sb.get_mut::<Socket>(hb)) {
            return (t, dropped);
        }
        now += Duration::from_millis(1);
    }
}

/// What a simulated transfer saw (`transfer`), in simulated milliseconds.
struct Transfer {
    /// The longest time the receiver went without new in-order data.
    stall: u64,
    /// How long the whole transfer took.
    took: u64,
    /// Segments the bottleneck dropped because its queue was full.
    dropped: usize,
}

/// Transfer sends `total` bytes from A to B over `path` (`simulate`) and
/// checks they arrive unchanged.
fn transfer(total: usize, path: Path<impl FnMut(usize) -> bool>) -> Transfer {
    let data: Vec<u8> = (0..total).map(|i| (i % 251) as u8).collect();
    let (mut sent, mut got) = (0, Vec::with_capacity(total));
    let (mut last_progress, mut stall) = (0, 0);
    let (took, dropped) = simulate(path, |now, a, b| {
        if a.can_send() && sent < total {
            sent += a.send_slice(&data[sent..]).unwrap();
        }
        let before = got.len();
        while b.can_recv() {
            b.recv(|buf| {
                got.extend_from_slice(buf);
                (buf.len(), ())
            })
            .unwrap();
        }
        if got.len() > before {
            last_progress = now;
        } else if sent > 0 {
            stall = stall.max(now - last_progress);
        }
        got.len() == total
    });
    assert!(got == data, "the data arrived changed");
    Transfer {
        stall,
        took,
        dropped,
    }
}

/// Several segments lost in one window are all sent again within a round
/// trip or two (selective-acknowledgement recovery in the vendored smoltcp):
/// before, only the first was, and the rest waited out the retransmission
/// timeout, then went again with everything after them from slow start.
#[test]
fn losses_in_one_window_are_repaired_without_a_timeout() {
    // 10 ms each way: a 20 ms round trip, a tenth of the timeout's floor.
    let clean = transfer(
        200_000,
        Path {
            delay: 10,
            lose: |_| false,
            bottleneck: None,
        },
    )
    .stall;
    for (what, lost) in [
        ("two apart", vec![60_000, 66_000]),
        ("three apart", vec![60_000, 64_000, 70_000]),
        ("a burst of four", vec![60_000, 61_200, 62_400, 63_600]),
    ] {
        let lose = |start: usize| lost.iter().any(|&o| start <= o && o < start + 1244);
        let stall = transfer(
            200_000,
            Path {
                delay: 10,
                lose,
                bottleneck: None,
            },
        )
        .stall;
        assert!(
            stall <= clean + 40,
            "{what}: data stalled for {stall} ms ({clean} ms without loss)"
        );
    }
}

/// A lost message of a thin stream, such as input sent beside a video coming
/// back, goes again within a few round trips, not after the retransmission
/// timeout: the acknowledgements carry the video, so upstream smoltcp never
/// counted them as duplicates, while RFC 6675 counts every acknowledgement
/// that reports new bytes above a hole.
#[test]
fn a_lost_message_beside_a_stream_coming_back_goes_again_soon() {
    // A sends 16 bytes every 10 ms, its 20th message lost; B sends back as
    // fast as it can. 10 ms each way: a 20 ms round trip.
    let video = vec![7; 64 << 10];
    let (mut sent, mut got, mut arrived, mut worst) = (0u64, Vec::new(), 0, 0);
    simulate(
        Path {
            delay: 10,
            lose: |start| start == 19 * 16,
            bottleneck: None,
        },
        |now, a, b| {
            if now % 10 == 0 && a.may_send() && sent < 60 {
                a.send_slice(&now.to_le_bytes()).unwrap();
                a.send_slice(&[0; 8]).unwrap();
                sent += 1;
            }
            if b.can_send() {
                b.send_slice(&video).unwrap();
            }
            while a.can_recv() {
                a.recv(|buf| (buf.len(), ())).unwrap();
            }
            while b.can_recv() {
                b.recv(|buf| {
                    got.extend_from_slice(buf);
                    (buf.len(), ())
                })
                .unwrap();
            }
            while got.len() >= 16 {
                let at = u64::from_le_bytes(got[..8].try_into().unwrap());
                worst = worst.max(now - at);
                got.drain(..16);
                arrived += 1;
            }
            arrived == 60
        },
    );
    assert!(
        worst < 120,
        "a message took {worst} ms (a 20 ms round trip)"
    );
}

/// The vendored CUBIC keeps its speed where segments are lost at random, as
/// on Wi-Fi, and still backs off from a full bottleneck: it grows by the
/// bytes each ACK acknowledges, not one segment an ACK, and a loss with no
/// queue behind it (TCP Veno's test) cuts the window by a tenth, not 30 %.
/// Upstream, in this simulation: 9.3 Mbit/s with no loss, 1.1 with 1 %.
#[test]
fn random_loss_is_not_taken_for_congestion() {
    let mbit = |t: &Transfer| 4_000_000.0 * 8.0 / t.took as f64 / 1000.0;
    // 4 MB over a 40 ms round trip (the window allows about 26 Mbit/s).
    let clean = transfer(
        4_000_000,
        Path {
            delay: 20,
            lose: |_| false,
            bottleneck: None,
        },
    );
    assert!(mbit(&clean) > 15.0, "no loss: {:.1} Mbit/s", mbit(&clean));

    // The same with every hundredth segment lost.
    let mut n = 0;
    let every_hundredth = |_| {
        n += 1;
        n % 100 == 0
    };
    let lossy = transfer(
        4_000_000,
        Path {
            delay: 20,
            lose: every_hundredth,
            bottleneck: None,
        },
    );
    assert!(mbit(&lossy) > 4.0, "1 % loss: {:.1} Mbit/s", mbit(&lossy));

    // A 10 Mbit/s bottleneck (1250 bytes a millisecond) with a 30 ms queue
    // and no other loss: taking its drops for random ones would drop over
    // 6 % of segments; counted as congestion, under 3 %.
    let full = transfer(
        4_000_000,
        Path {
            delay: 20,
            lose: |_| false,
            bottleneck: Some(1_250),
        },
    );
    let segments = 4_000_000 / 1244;
    assert!(
        full.dropped * 100 < segments * 4,
        "the bottleneck dropped {} of {segments} segments",
        full.dropped
    );
    assert!(mbit(&full) > 6.5, "{:.1} Mbit/s through 10", mbit(&full));
}

/// Losing the last segment of an application message (no following segments
/// to trigger 3 duplicate ACKs) recovers via Tail Loss Probe (RFC 8985) in
/// ~2-3 RTTs instead of waiting out the 200 ms+ retransmission timeout.
#[test]
fn tail_loss_probe_recovers_before_rto() {
    // 10 ms each way (20 ms RTT): send a 4 KiB warmup burst to establish SRTT,
    // wait for it to arrive, then send a 2 KiB message whose last segment is
    // dropped once. Without TLP this stalls >= 210 ms; with TLP it finishes
    // well below 120 ms.
    let warmup = vec![1u8; 4096];
    let msg = vec![2u8; 2048];
    let mut stage = 0u8;
    let mut sent_msg_at = 0u64;
    let mut got = 0usize;
    let mut msg_took = 0u64;
    simulate(
        Path {
            delay: 10,
            // Drop the tail segment of the second message (bytes 4096 + 1244..).
            lose: |start| (4096 + 1000..4096 + 2048).contains(&start),
            bottleneck: None,
        },
        |now, a, b| {
            if stage == 0 && a.can_send() {
                a.send_slice(&warmup).unwrap();
                stage = 1;
            }
            while b.can_recv() {
                b.recv(|buf| {
                    got += buf.len();
                    (buf.len(), ())
                })
                .unwrap();
            }
            if stage == 1 && got == warmup.len() && a.send_queue() == 0 && a.can_send() {
                a.send_slice(&msg).unwrap();
                sent_msg_at = now;
                stage = 2;
            }
            if stage == 2 && got == warmup.len() + msg.len() {
                msg_took = now - sent_msg_at;
                return true;
            }
            false
        },
    );
    assert!(
        msg_took > 30 && msg_took < 120,
        "tail loss should recover via TLP well before 200 ms RTO, took {msg_took} ms"
    );
}
