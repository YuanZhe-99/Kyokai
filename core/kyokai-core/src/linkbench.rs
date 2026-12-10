//! The link benchmark: how a session-like stream fares over the data plane's
//! TCP when the path between two embedded EasyTier nodes is slow, lossy or
//! narrow. Node B (the controller) reaches node A (the host) only through a
//! UDP relay on this computer that delays, drops and queues datagrams like a
//! real path; A streams 60 frames a second to B while B sends input 100 times
//! a second, all on one connection as a session does, then A sends as fast as
//! it can on a second connection.
//!
//! Run by hand, in release (it listens on this computer's LAN address, since
//! EasyTier refuses loopback peers; about half a minute a path):
//!
//! ```text
//! cargo test --release --manifest-path core/Cargo.toml -p kyokai-core linkbench -- --ignored --nocapture
//! ```
//!
//! `LINKBENCH_PATHS` picks the paths (`name:rtt_ms:loss_pct:burst:mbit`,
//! comma-separated; mbit 0 for no bottleneck), `LINKBENCH_FEC` the EasyTier
//! UDP FEC settings to compare (`0,1`), `LINKBENCH_MBIT` the stream's bitrate
//! and `LINKBENCH_SECONDS` how long it runs.

use std::collections::VecDeque;
use std::net::{IpAddr, Ipv4Addr, SocketAddr, UdpSocket};
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

use easytier::instance::factory::NativeCoreInstance;
use tokio::io::{AsyncReadExt, AsyncWriteExt};

use crate::threenode::{direct, lan_ip, node, until};

/// The data plane port A serves on.
const PORT: u16 = 47310;
/// How long a datagram may wait for a path's bottleneck before it is dropped.
const QUEUE: Duration = Duration::from_millis(60);
/// A frame later than this counts as late.
const LATE: Duration = Duration::from_millis(200);

/// A path's impairments, the same each way.
#[derive(Clone, Debug)]
struct Path {
    name: String,
    /// One-way delay: half the round trip the path adds.
    delay: Duration,
    /// The chance that a loss event starts at a datagram.
    loss: f64,
    /// Datagrams lost in a row per loss event.
    burst: u32,
    /// The bottleneck in bits a second (0: none).
    rate: u64,
}

impl Path {
    /// Parse reads `name:rtt_ms:loss_pct:burst:mbit`.
    fn parse(s: &str) -> Path {
        let f: Vec<&str> = s.split(':').collect();
        assert_eq!(f.len(), 5, "path {s:?}: name:rtt_ms:loss_pct:burst:mbit");
        let num = |i: usize| f[i].parse::<f64>().expect("a number");
        Path {
            name: f[0].to_string(),
            delay: Duration::from_secs_f64(num(1) / 2000.0),
            loss: num(2) / 100.0,
            burst: (num(3) as u32).max(1),
            rate: (num(4) * 1e6) as u64,
        }
    }
}

/// One direction of an impaired path: datagrams waiting to arrive, in order.
struct Lane {
    path: Path,
    rng: u64,
    /// Datagrams still to lose in the current loss event.
    losing: u32,
    /// When the bottleneck is free again.
    free_at: Instant,
    queue: VecDeque<(Instant, Vec<u8>, usize)>,
}

impl Lane {
    /// New starts an idle lane; `seed` keeps runs repeatable.
    fn new(path: Path, seed: u64) -> Lane {
        Lane {
            path,
            rng: seed,
            losing: 0,
            free_at: Instant::now(),
            queue: VecDeque::new(),
        }
    }

    /// Offer takes a datagram for `to` (an index the relay knows) at `now`:
    /// it is lost, dropped at a full bottleneck, or queued to arrive later.
    fn offer(&mut self, now: Instant, datagram: &[u8], to: usize) {
        if self.losing > 0 {
            self.losing -= 1;
            return;
        }
        // xorshift64: a fixed sequence for a seed.
        self.rng ^= self.rng << 13;
        self.rng ^= self.rng >> 7;
        self.rng ^= self.rng << 17;
        if ((self.rng >> 11) as f64 / (1u64 << 53) as f64) < self.path.loss {
            self.losing = self.path.burst - 1;
            return;
        }
        let mut leave = now;
        let bits = datagram.len() as u64 * 8;
        // A rate of 0: no bottleneck.
        if let Some(ns) = (bits * 1_000_000_000).checked_div(self.path.rate) {
            let start = self.free_at.max(now);
            if start - now > QUEUE {
                return;
            }
            self.free_at = start + Duration::from_nanos(ns);
            leave = self.free_at;
        }
        self.queue
            .push_back((leave + self.path.delay, datagram.to_vec(), to));
    }

    /// Due takes the next datagram whose time has come.
    fn due(&mut self, now: Instant) -> Option<(Vec<u8>, usize)> {
        if self.queue.front()?.0 > now {
            return None;
        }
        self.queue.pop_front().map(|(_, d, to)| (d, to))
    }
}

/// A UDP relay to `to` with a path's impairments, on a thread of its own
/// that spins (timers on some systems are 15 ms coarse); stops when dropped.
struct Relay {
    addr: SocketAddr,
    stop: Arc<AtomicBool>,
    thread: Option<JoinHandle<()>>,
}

impl Relay {
    /// Start listens on `ip` and relays every sender's datagrams to `to`, each
    /// sender from a socket of its own.
    fn start(ip: IpAddr, to: SocketAddr, path: Path) -> Relay {
        let front = UdpSocket::bind((ip, 0)).expect("relay listens");
        front.set_nonblocking(true).unwrap();
        let addr = front.local_addr().unwrap();
        let stop = Arc::new(AtomicBool::new(false));
        let thread = std::thread::spawn({
            let stop = stop.clone();
            move || {
                let mut senders: Vec<(SocketAddr, UdpSocket)> = Vec::new();
                let (mut up, mut down) = (Lane::new(path.clone(), 1), Lane::new(path, 2));
                let mut buf = vec![0; 65536];
                while !stop.load(Ordering::Relaxed) {
                    let now = Instant::now();
                    let mut busy = false;
                    while let Ok((n, from)) = front.recv_from(&mut buf) {
                        busy = true;
                        let i = match senders.iter().position(|(s, _)| *s == from) {
                            Some(i) => i,
                            None => {
                                let s = UdpSocket::bind((ip, 0)).expect("relay socket");
                                s.connect(to).unwrap();
                                s.set_nonblocking(true).unwrap();
                                senders.push((from, s));
                                senders.len() - 1
                            }
                        };
                        up.offer(now, &buf[..n], i);
                    }
                    for (i, (_, s)) in senders.iter().enumerate() {
                        while let Ok(n) = s.recv(&mut buf) {
                            busy = true;
                            down.offer(now, &buf[..n], i);
                        }
                    }
                    let now = Instant::now();
                    while let Some((d, i)) = up.due(now) {
                        let _ = senders[i].1.send(&d);
                    }
                    while let Some((d, i)) = down.due(now) {
                        let _ = front.send_to(&d, senders[i].0);
                    }
                    if !busy {
                        std::thread::yield_now();
                    }
                }
            }
        });
        Relay {
            addr,
            stop,
            thread: Some(thread),
        }
    }
}

impl Drop for Relay {
    /// Drop stops the relay's thread.
    fn drop(&mut self) {
        self.stop.store(true, Ordering::Relaxed);
        if let Some(t) = self.thread.take() {
            let _ = t.join();
        }
    }
}

/// Micros is the time since `base` in microseconds, the stamp in every
/// message (both nodes run in this process, on one clock).
fn micros(base: Instant) -> u64 {
    base.elapsed().as_micros() as u64
}

/// Spread describes a set of delays: median, 99th percentile and the most.
fn spread(mut v: Vec<Duration>) -> String {
    if v.is_empty() {
        return "none".into();
    }
    v.sort();
    let at = |q: f64| v[((v.len() - 1) as f64 * q) as usize].as_millis();
    format!("p50 {} p99 {} max {} ms", at(0.5), at(0.99), at(1.0))
}

/// Serve answers B's connections on A: `v` streams frames of `frame` bytes
/// 60 times a second for `secs` and reads B's input, `b` sends without pause
/// for `secs`.
/// Returns: the input's delays (from the stream connection).
async fn serve(
    a: Arc<NativeCoreInstance>,
    base: Instant,
    frame: usize,
    secs: u64,
) -> Vec<Duration> {
    let mut listener = a
        .data_plane_tcp_bind(PORT, Duration::from_secs(10))
        .await
        .expect("A listens");
    let mut input = Vec::new();
    for _ in 0..2 {
        let (s, _) = listener.accept().await.expect("B connects");
        let (mut r, mut w) = tokio::io::split(s);
        let mut mode = [0; 1];
        r.read_exact(&mut mode).await.unwrap();
        let end = Instant::now() + Duration::from_secs(secs);
        if mode[0] == b'v' {
            let reader = tokio::spawn(async move {
                let mut got = Vec::new();
                let mut msg = [0; 16];
                while r.read_exact(&mut msg).await.is_ok() {
                    let sent = u64::from_le_bytes(msg[..8].try_into().unwrap());
                    got.push(Duration::from_micros(micros(base) - sent));
                }
                got
            });
            let mut tick = tokio::time::interval(Duration::from_micros(16_667));
            let mut body = vec![0; frame];
            while Instant::now() < end {
                tick.tick().await;
                body[..8].copy_from_slice(&micros(base).to_le_bytes());
                w.write_all(&(frame as u32).to_le_bytes()).await.unwrap();
                w.write_all(&body).await.unwrap();
            }
            w.shutdown().await.unwrap();
            input = reader.await.unwrap();
        } else {
            let chunk = vec![0; 64 << 10];
            while Instant::now() < end {
                if w.write_all(&chunk).await.is_err() {
                    break;
                }
            }
            let _ = w.shutdown().await;
        }
    }
    input
}

/// Run measures one path with or without FEC and prints a line for it.
async fn run(ip: IpAddr, path: &Path, fec: bool, mbit: f64, secs: u64) {
    let network = format!("kyokai-linkbench-{}", uuid::Uuid::new_v4().simple());
    let a_port = UdpSocket::bind((ip, 0))
        .unwrap()
        .local_addr()
        .unwrap()
        .port();
    let flags = if fec { "enable_udp_fec = true" } else { "" };
    let a = node(
        &network,
        2,
        Some(format!("udp://{}", SocketAddr::new(ip, a_port))),
        &[],
        true,
        flags,
    )
    .await;
    let relay = Relay::start(ip, SocketAddr::new(ip, a_port), path.clone());
    let b = node(
        &network,
        3,
        None,
        &[format!("udp://{}", relay.addr)],
        true,
        flags,
    )
    .await;
    until("B links to A", || async { direct(&b, &a).await }).await;

    let base = Instant::now();
    let frame = (mbit * 1e6 / 8.0 / 60.0) as usize;
    let server = tokio::spawn(serve(a.clone(), base, frame, secs));
    let to = SocketAddr::new(Ipv4Addr::new(10, 126, 0, 2).into(), PORT);
    let connect = || async {
        loop {
            if let Ok(s) = b.data_plane_tcp_connect(to, Duration::from_secs(3)).await {
                return s;
            }
        }
    };

    // The stream: frames one way, input the other, on one connection.
    let s = connect().await;
    let (mut r, mut w) = tokio::io::split(s);
    w.write_all(b"v").await.unwrap();
    let typing = Arc::new(AtomicBool::new(true));
    let writer = tokio::spawn({
        let typing = typing.clone();
        async move {
            let mut tick = tokio::time::interval(Duration::from_millis(10));
            let mut msg = [0; 16];
            while typing.load(Ordering::Relaxed) {
                tick.tick().await;
                msg[..8].copy_from_slice(&micros(base).to_le_bytes());
                if w.write_all(&msg).await.is_err() {
                    break;
                }
            }
            let _ = w.shutdown().await;
        }
    });
    let (mut delays, mut gap, mut last) = (Vec::new(), Duration::ZERO, None::<Instant>);
    let mut len = [0; 4];
    let mut body = vec![0; frame];
    while r.read_exact(&mut len).await.is_ok() {
        r.read_exact(&mut body).await.unwrap();
        let sent = u64::from_le_bytes(body[..8].try_into().unwrap());
        delays.push(Duration::from_micros(micros(base) - sent));
        let now = Instant::now();
        if let Some(l) = last {
            gap = gap.max(now - l);
        }
        last = Some(now);
    }
    typing.store(false, Ordering::Relaxed);
    writer.await.unwrap();

    // Then as fast as the path allows.
    let s = connect().await;
    let (mut r, mut w) = tokio::io::split(s);
    w.write_all(b"b").await.unwrap();
    let mut total = 0u64;
    let start = Instant::now();
    let mut buf = vec![0; 64 << 10];
    while let Ok(n) = r.read(&mut buf).await {
        if n == 0 {
            break;
        }
        total += n as u64;
    }
    let bulk = total as f64 * 8.0 / start.elapsed().as_secs_f64() / 1e6;
    let input = server.await.unwrap();

    let late = delays.iter().filter(|d| **d > LATE).count();
    println!(
        "linkbench {:<8} fec {} | frames {:>4} {} | late {:>5.1}% gap {:>5} ms | input {} | bulk {:>6.1} Mbit/s",
        path.name,
        u8::from(fec),
        delays.len(),
        spread(delays.clone()),
        late as f64 * 100.0 / delays.len().max(1) as f64,
        gap.as_millis(),
        spread(input),
        bulk,
    );
    drop(relay);
    b.stop().await;
    a.stop().await;
}

#[ignore = "two live EasyTier nodes on the LAN address; run by hand, in release"]
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn linkbench() {
    let env = |k: &str, d: &str| std::env::var(k).unwrap_or_else(|_| d.to_string());
    let paths: Vec<Path> = env(
        "LINKBENCH_PATHS",
        "lan:2:0:1:0,wifi:10:1:1:100,wan:40:0.5:1:50,lossy:40:2:1:50,bursty:40:0.5:4:50",
    )
    .split(',')
    .map(Path::parse)
    .collect();
    let fecs: Vec<bool> = env("LINKBENCH_FEC", "0,1")
        .split(',')
        .map(|f| f == "1")
        .collect();
    let mbit: f64 = env("LINKBENCH_MBIT", "10").parse().unwrap();
    let secs: u64 = env("LINKBENCH_SECONDS", "15").parse().unwrap();
    let ip = lan_ip();
    println!("linkbench: stream {mbit} Mbit/s for {secs} s a run");
    for path in &paths {
        for &fec in &fecs {
            run(ip, path, fec, mbit, secs).await;
        }
    }
}
