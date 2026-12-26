//! The embedded EasyTier nodes: one for each network the user joined, each
//! through standard EasyTier servers, without TUN, every one announcing this
//! device's Device ID (doc/en-us/networking.md).
//!
//! EasyTier is an untrusted pipe: its routes, instance ids and hostnames are
//! hints for finding a device, never proof of who it is.

use crate::access::{Permission, Source};
use crate::external::{self, External};
use crate::identity;
use crate::session::{self, Ctx};
use crate::store::Secrets;
use easytier::instance::factory::{NativeCoreInstance, create_native_instance};
use easytier::proto::common::NatType;
use easytier_core::config::toml::TomlConfig;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::collections::{HashMap, HashSet};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};
use tokio::task::JoinHandle;
use uuid::Uuid;

mod overlay_dns;

/// Name of the settings entry in the secrets store: every network the user
/// keeps, their secrets included, so the whole entry is kept there.
const SECRET_NAME: &str = "networks";
/// The entry of the one network 0.3.1 and earlier kept, moved into
/// SECRET_NAME once.
const OLD_SECRET_NAME: &str = "network";
/// Most networks one device keeps.
const MAX_PROFILES: usize = 8;
/// Longest name a network is shown by.
const MAX_LABEL: usize = 64;
/// The only port Kyokai uses inside the virtual network; the data plane's
/// whitelists drop everything else. A host that accepts connections by
/// address listens on it (TCP) on this computer's own addresses too.
pub const KYOKAI_PORT: u16 = 47_310;

/// The number the login limits count sessions through an official core
/// under: every one comes from loopback, whichever network it crossed.
const EXTERNAL_NETWORK: u64 = u64::MAX;
/// The number the login limits count sessions arriving via EasyTier MyGo
/// App Network Assistant (loopback forward or overlay TUN) under.
const ASSISTANT_NETWORK: u64 = u64::MAX - 1;
/// How long a discovered standalone mesh `node_id <-> legacy_id` entry stays fresh.
const NODE_ID_CACHE_TTL: Duration = Duration::from_secs(300);
/// Most standalone `"Kyokai-*"` mesh peers probed in parallel during on-demand
/// 16-hex `NodeID` discovery.
const MAX_DISCOVERY_PROBES: usize = 32;

/// Computes the non-reversible 32-char lowercase hex `PublicNetID` for an
/// EasyTier network, matching `MyGo-Network/netkey.EasyTierKey(name, secret).PublicID()`
/// byte-for-byte so `network_secret` never leaves `kyokai-core`.
pub fn public_net_id(name: &str, secret: &str) -> String {
    let mut h = Sha256::new();
    h.update(b"mygo-same-net");
    for part in ["easytier", name, secret] {
        h.update((part.len() as u32).to_be_bytes());
        h.update(part.as_bytes());
    }
    let key = h.finalize();
    let mut p = Sha256::new();
    p.update(b"mygo-netkey-pub\0");
    p.update(key);
    let digest = p.finalize();
    digest[..16].iter().map(|b| format!("{b:02x}")).collect()
}

fn default_true() -> bool {
    true
}

/// Deserializes a field that may be omitted OR explicitly `null` in JSON as
/// `T::default()`, matching Go's `omitempty` / `nil` slice encoding.
fn null_default<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + Deserialize<'de>,
{
    Ok(Option::<T>::deserialize(deserializer)?.unwrap_or_default())
}

/// One peer route entry pushed from Go's EasyTier MyGo App Network Assistant.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct AssistantPeerInput {
    #[serde(default, deserialize_with = "null_default")]
    pub node_id: String,
    #[serde(default, deserialize_with = "null_default")]
    pub legacy_id: String,
    /// Optional display name accepted from Go's `assistantPeerSync` schema.
    #[allow(dead_code)]
    #[serde(default, deserialize_with = "null_default")]
    pub display_name: String,
    #[serde(default, deserialize_with = "null_default")]
    pub endpoints: Vec<String>,
    #[serde(default, deserialize_with = "null_default")]
    pub network_kind: String,
    #[serde(default, deserialize_with = "null_default")]
    pub network_id: String,
    #[serde(default, deserialize_with = "null_default")]
    pub public_net_id: String,
    #[serde(default)]
    pub verified: bool,
    #[serde(default)]
    pub rtt_ms: Option<i64>,
    #[serde(default = "default_true")]
    pub direct: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub via_socks5: bool,
}

/// Full App Network Assistant runtime snapshot pushed by Go via `assistant.sync`.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct AssistantSync {
    #[serde(default, deserialize_with = "null_default")]
    pub enabled: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub connected: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub dataplane: String,
    #[serde(default, deserialize_with = "null_default")]
    pub caller_routed: bool,
    #[serde(default)]
    pub socks5_addr: Option<String>,
    /// Empty values identify active networks without a usable adapter.
    #[serde(default)]
    pub socks5_by_network: Option<HashMap<String, String>>,
    #[serde(default)]
    pub dns_addr: Option<String>,
    #[serde(default, deserialize_with = "null_default")]
    pub inbound_loopback: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub inbound_overlay: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub overlay_cidrs: Vec<String>,
    /// Specific local overlay interface IPs (`SelfIPv4` / `SelfIPv6`) to bind
    /// on the host port when **Accept connections by address** is off, so
    /// physical LAN/WAN interfaces are never exposed.
    #[serde(default, deserialize_with = "null_default")]
    pub overlay_local_ips: Vec<String>,
    #[serde(default, deserialize_with = "null_default")]
    pub paused_profiles: Vec<String>,
    /// When true (Android `BackgroundSuspend`), pauses all running standalone
    /// EasyTier nodes in memory without modifying saved `secrets.bin` profiles;
    /// resumes them automatically when false (`OnWake`).
    #[serde(default, deserialize_with = "null_default")]
    pub suspended: bool,
    /// Optional built-in EasyTier hostname (`Kyokai-<legacy9>` when legacy
    /// broadcast is enabled, or canonical `kyokai-<16hex>-<4hexport>`).
    #[serde(default)]
    pub mesh_hostname: Option<String>,
    /// Full Assistant & Channel 3 LAN peer route table for this snapshot
    /// (omitted/null clears).
    #[serde(default)]
    pub peers: Option<Vec<AssistantPeerInput>>,
    /// Proxy-clean locally detected direct endpoints for this host (`LAN IP`,
    /// `.local`, `*.ts.net`, `*.et.net`, `*.mygo.internal`), pushed by Go.
    #[serde(default)]
    pub direct_endpoints: Option<Vec<String>>,
}

/// Incremental or full Assistant peer-route update pushed via `assistant.routes`.
#[derive(Clone, Debug, Default, Deserialize)]
pub struct AssistantRoutesUpdate {
    #[serde(default = "default_true")]
    pub replace: bool,
    #[serde(default, deserialize_with = "null_default")]
    pub peers: Vec<AssistantPeerInput>,
}

/// Validated peer route entry held inside [`AssistantSnapshot`].
#[derive(Clone, Debug)]
struct AssistantPeer {
    network_id: String,
    public_net_id: String,
    verified: bool,
    node_id: Option<String>,
    legacy_id: Option<String>,
    endpoints: Vec<String>,
    network_kind: String,
    rtt_ms: Option<u32>,
    direct: bool,
    via_socks5: bool,
}

/// One resolved Assistant endpoint candidate for dialing a target peer.
#[derive(Clone, Debug, PartialEq, Eq)]
struct AssistantEndpoint {
    scope: String,
    delegated: bool,
    verified: bool,
    address: String,
    socks5: Option<SocketAddr>,
    rtt_ms: Option<u32>,
    direct: bool,
    route_kind: String,
}

/// Runtime EasyTier MyGo App Network Assistant state shared between [`Network`]
/// (inbound listeners + profile pausing) and [`Dialer`] (outbound routing).
#[derive(Clone, Debug, Default)]
pub(crate) struct AssistantSnapshot {
    enabled: bool,
    connected: bool,
    dataplane: String,
    caller_routed: bool,
    socks5_addr: Option<SocketAddr>,
    socks5_by_network: Option<HashMap<String, Option<SocketAddr>>>,
    dns_addr: Option<String>,
    inbound_loopback: bool,
    inbound_overlay: bool,
    overlay_cidrs: Vec<(IpAddr, u8)>,
    overlay_local_ips: Vec<IpAddr>,
    paused_profiles: HashSet<String>,
    paused_networks: HashSet<String>,
    suspended: bool,
    peers: Vec<AssistantPeer>,
}

/// Reports whether `peer` was discovered via Channel 3 (`_mygo._tcp.local.` LAN
/// mDNS), which works directly on LAN even when EasyTier MyGo is disconnected.
fn is_lan_peer(peer: &AssistantPeer) -> bool {
    peer.network_kind == "lan"
}

impl AssistantSnapshot {
    /// Only joined, paused profiles may authorize a delegated network.
    fn refresh_delegation(&mut self, profiles: &[Profile]) {
        self.paused_profiles
            .retain(|id| profiles.iter().any(|p| p.joined && &p.id == id));
        self.paused_networks = profiles
            .iter()
            .filter(|p| self.paused_profiles.contains(&p.id))
            .map(|p| public_net_id(&p.name, &p.secret))
            .collect();
    }

    /// Whether the Assistant is enabled and connected.
    fn active(&self) -> bool {
        self.enabled && self.connected
    }

    /// Whether the Assistant can currently carry delegated traffic.
    fn has_paused_profiles(&self) -> bool {
        self.active() && !self.paused_profiles.is_empty()
    }

    /// Whether outbound Assistant routes default to dialing via SOCKS5.
    fn default_via_socks5(&self) -> bool {
        matches!(
            self.dataplane.as_str(),
            "userspace_socks5" | "android_userspace"
        ) || (self.dataplane == "android_vpn" && !self.caller_routed)
    }

    /// Ok(None) selects direct transport, still subject to the system resolver policy.
    fn socks5_for_peer(
        &self,
        network: &str,
        peer_via_socks5: bool,
    ) -> Result<Option<SocketAddr>, &'static str> {
        if peer_via_socks5
            || self.default_via_socks5()
            || self
                .socks5_by_network
                .as_ref()
                .is_some_and(|routes| routes.contains_key(network))
        {
            let proxy = match &self.socks5_by_network {
                Some(routes) => routes.get(network).copied().flatten(),
                None if network.is_empty() => self.socks5_addr,
                None => None,
            };
            proxy
                .filter(|_| self.active() && !self.suspended)
                .map(Some)
                .ok_or("unreachable")
        } else {
            Ok(None)
        }
    }

    /// Address-only overlay requests need a single possible network.
    fn sole_proxy(&self) -> Result<Option<SocketAddr>, &'static str> {
        let network = match &self.socks5_by_network {
            Some(routes) if routes.len() == 1 => {
                routes.keys().next().ok_or("unreachable")?.as_str()
            }
            Some(_) => return Err("unreachable"),
            None => "",
        };
        self.socks5_for_peer(network, true)
    }

    /// Prefer a scoped proxy. Only routed or standalone names with a dedicated
    /// resolver may proceed without one. A missing required proxy remains fatal.
    fn socks5_for_address(&self, address: &str) -> Result<Option<SocketAddr>, &'static str> {
        let (host, _) = split_address(address).map_err(|_| "unreachable")?;
        let overlay_name = is_overlay_name(&host);
        if overlay_name && (self.suspended || !is_valid_host_domain(&host)) {
            return Err("unreachable");
        }
        if !self.enabled && !overlay_name {
            return Ok(None);
        }
        let configured = self.default_via_socks5()
            || self.socks5_addr.is_some()
            || self
                .socks5_by_network
                .as_ref()
                .is_some_and(|routes| !routes.is_empty());
        let mut matched = None;
        let mut scope: Option<&str> = None;
        for p in self.peers.iter().filter(|p| !is_lan_peer(p)) {
            if p.endpoints.iter().any(|ep| {
                split_address(ep).is_ok_and(|(h, _)| {
                    h.trim_end_matches('.')
                        .eq_ignore_ascii_case(host.trim_end_matches('.'))
                })
            }) {
                if overlay_name && scope.is_some_and(|id| id != p.network_id.as_str()) {
                    return Err("unreachable");
                }
                scope = Some(p.network_id.as_str());
                let route = self
                    .socks5_for_peer(&p.network_id, (overlay_name && configured) || p.via_socks5)?;
                if matched.is_some_and(|previous| previous != route) {
                    return Err("unreachable");
                }
                matched = Some(route);
            }
        }
        if overlay_name {
            if let Some(Some(proxy)) = matched {
                return Ok(Some(proxy));
            }
            if configured {
                return self.sole_proxy();
            }
            return overlay_dns::server(self, &host)
                .map(|_| None)
                .ok_or("unreachable");
        }
        if let Some(route) = matched {
            return Ok(route);
        }
        if !self.default_via_socks5() {
            return Ok(None);
        }
        if let Ok(ip) = host.parse::<IpAddr>() {
            let ip = ip.to_canonical();
            if !self.overlay_cidrs.is_empty()
                && crate::access::ip_in_parsed_ranges(ip, &self.overlay_cidrs)
            {
                return self.sole_proxy();
            }
            let cgnat_or_ula = [
                (IpAddr::V4(Ipv4Addr::new(100, 64, 0, 0)), 10u8),
                (IpAddr::V6(Ipv6Addr::new(0xfc00, 0, 0, 0, 0, 0, 0, 0)), 7u8),
            ];
            if crate::access::ip_in_parsed_ranges(ip, &cgnat_or_ula) {
                return self.sole_proxy();
            }
        }
        Ok(None)
    }

    /// Reports whether an inbound connection from `ip` is admitted by Assistant
    /// overlay TUN routing. Fails closed (`false`) whenever `overlay_cidrs` is
    /// empty so unconfigured or starting TUN sessions never expose LAN/WAN.
    fn admits_overlay(&self, ip: IpAddr) -> bool {
        if !self.active() || !self.inbound_overlay || self.overlay_cidrs.is_empty() {
            return false;
        }
        crate::access::ip_in_parsed_ranges(ip, &self.overlay_cidrs)
    }

    /// Reports whether a wildcard-accepted connection's local destination IP
    /// belongs to one of the Assistant's overlay interfaces.
    fn admits_overlay_local(&self, local_ip: IpAddr) -> bool {
        let local = local_ip.to_canonical();
        !local.is_loopback() && self.overlay_local_ips.contains(&local)
    }

    /// Reports whether loopback (`127.0.0.1` / `::1`) inbound connections on
    /// port `47310` should be admitted as Assistant traffic.
    fn admits_loopback(&self) -> bool {
        self.active() && self.inbound_loopback
    }

    /// Returns all Assistant-resolved and Channel 3 LAN endpoints matching
    /// `target_id` or optional `legacy_hint`, ordered verified-first, direct-first and
    /// lowest-RTT-first. Channel 3 (`"lan"`) peers remain available even when
    /// EasyTier MyGo Assistant is disconnected or disabled.
    fn endpoints_for(&self, target_id: &str, legacy_hint: Option<&str>) -> Vec<AssistantEndpoint> {
        let mut out = Vec::new();
        let mut seen = HashSet::new();
        for p in &self.peers {
            let lan = is_lan_peer(p);
            if !lan && !self.active() {
                continue;
            }
            let matches = p.node_id.as_deref() == Some(target_id)
                || p.legacy_id.as_deref() == Some(target_id)
                || legacy_hint.is_some_and(|leg| p.legacy_id.as_deref() == Some(leg));
            if !matches {
                continue;
            }
            let (socks5, route_kind, direct) = if lan {
                (None, "direct".to_owned(), true)
            } else {
                let Ok(proxy) = self.socks5_for_peer(&p.network_id, p.via_socks5) else {
                    continue;
                };
                (
                    proxy,
                    assistant_route_kind(&p.network_kind).to_owned(),
                    p.direct,
                )
            };
            let scope = format!("{}:{}:{}", p.network_kind, p.network_id, p.public_net_id);
            let delegated = p.network_kind == "easytier"
                && self.has_paused_profiles()
                && ((p.network_id.is_empty() && p.public_net_id.is_empty())
                    || self.paused_networks.contains(&p.public_net_id));
            for ep in &p.endpoints {
                if seen.insert((scope.clone(), ep.clone(), socks5)) {
                    out.push(AssistantEndpoint {
                        scope: scope.clone(),
                        delegated,
                        verified: p.verified,
                        address: ep.clone(),
                        socks5,
                        rtt_ms: p.rtt_ms,
                        direct,
                        route_kind: route_kind.clone(),
                    });
                }
            }
        }
        out.sort_by_key(|e| (!e.verified, !e.direct, e.rtt_ms.unwrap_or(u32::MAX)));
        out
    }
}

/// Maps an Assistant network kind (`"easytier"`, `"tailscale"`, or other) to
/// its `SessionInfo.route_kind` label.
fn assistant_route_kind(kind: &str) -> &'static str {
    match kind.trim().to_ascii_lowercase().as_str() {
        "easytier" => "assistant-easytier",
        "tailscale" => "assistant-tailscale",
        _ => "assistant",
    }
}

/// Validates and normalizes raw [`AssistantPeerInput`] entries, skipping
/// entries that carry neither a valid ID nor valid endpoints.
fn sanitize_assistant_peers(inputs: Vec<AssistantPeerInput>) -> Vec<AssistantPeer> {
    let mut out = Vec::new();
    for p in inputs {
        let node_id = identity::parse_node_id(&p.node_id);
        let legacy_id = identity::parse_legacy_id(&p.legacy_id);
        if node_id.is_none() && legacy_id.is_none() {
            continue;
        }
        let endpoints: Vec<String> = p
            .endpoints
            .into_iter()
            .map(|e| e.trim().to_owned())
            .filter(|e| !e.is_empty() && split_address(e).is_ok())
            .collect();
        if endpoints.is_empty() {
            continue;
        }
        out.push(AssistantPeer {
            network_id: p.network_id.trim().to_owned(),
            public_net_id: p.public_net_id.trim().to_ascii_lowercase(),
            verified: p.verified,
            node_id,
            legacy_id,
            endpoints,
            network_kind: p.network_kind.trim().to_ascii_lowercase(),
            rtt_ms: p
                .rtt_ms
                .and_then(|r| u32::try_from(r).ok())
                .filter(|&r| r > 0),
            direct: p.direct,
            via_socks5: p.via_socks5,
        });
    }
    out.sort_by_key(|peer| (!peer.verified, !peer.direct));
    out
}

/// Shared Assistant runtime state lock.
pub(crate) type AssistantState = Arc<Mutex<AssistantSnapshot>>;

/// Classify the actual listener destination. Wildcard UDP has no destination
/// metadata, so it can use only an independently allowed direct route.
fn inbound_network(
    ip: IpAddr,
    local_ip: Option<IpAddr>,
    direct: bool,
    external: bool,
    assistant: Option<&AssistantSnapshot>,
) -> Option<u64> {
    let ip = ip.to_canonical();
    if ip.is_loopback() && local_ip.is_some_and(|local| local.to_canonical().is_loopback()) {
        if external {
            return Some(EXTERNAL_NETWORK);
        }
        if assistant.is_some_and(AssistantSnapshot::admits_loopback) {
            return Some(ASSISTANT_NETWORK);
        }
    }
    if direct {
        return Some(0);
    }
    let local = local_ip?;
    let assistant = assistant?;
    (!ip.is_loopback() && assistant.admits_overlay_local(local) && assistant.admits_overlay(ip))
        .then_some(ASSISTANT_NETWORK)
}

/// In-memory cache of verified `node_id <-> legacy_9d_id` mappings discovered
/// over standalone EasyTier meshes via 1-RTT `session::identify`.
#[derive(Default)]
pub struct NodeIdCache(Mutex<NodeIdBook>);

#[derive(Default)]
struct NodeIdBook {
    node_to_legacy: HashMap<String, (String, Instant)>,
    legacy_to_node: HashMap<String, (String, Instant)>,
}

impl NodeIdCache {
    /// Records a cryptographically verified `node_id <-> legacy_id` pair,
    /// evicting any stale reverse mapping if either ID rotated.
    pub fn record(&self, node_id: &str, legacy_id: &str) {
        if !identity::is_node_id(node_id) || !identity::is_legacy_id(legacy_id) {
            return;
        }
        if let Ok(mut b) = self.0.lock() {
            let now = Instant::now();
            if let Some((prev_nid, _)) = b
                .legacy_to_node
                .insert(legacy_id.to_owned(), (node_id.to_owned(), now))
                && prev_nid != node_id
            {
                b.node_to_legacy.remove(&prev_nid);
            }
            if let Some((prev_leg, _)) = b
                .node_to_legacy
                .insert(node_id.to_owned(), (legacy_id.to_owned(), now))
                && prev_leg != legacy_id
            {
                b.legacy_to_node.remove(&prev_leg);
            }
        }
    }

    /// Removes any cached mapping for `legacy_id` and its reverse `node_id`.
    pub fn remove_legacy(&self, legacy_id: &str) {
        if let Ok(mut b) = self.0.lock()
            && let Some((nid, _)) = b.legacy_to_node.remove(legacy_id)
        {
            b.node_to_legacy.remove(&nid);
        }
    }

    /// Removes any cached mapping for `node_id` and its reverse `legacy_id`.
    pub fn remove_node(&self, node_id: &str) {
        if let Ok(mut b) = self.0.lock()
            && let Some((leg, _)) = b.node_to_legacy.remove(node_id)
        {
            b.legacy_to_node.remove(&leg);
        }
    }

    /// Returns a fresh cached 9-digit legacy ID for a 16-hex `NodeID`.
    pub fn legacy_for(&self, node_id: &str) -> Option<String> {
        let now = Instant::now();
        let b = self.0.lock().ok()?;
        let (leg, at) = b.node_to_legacy.get(node_id)?;
        (now.saturating_duration_since(*at) < NODE_ID_CACHE_TTL).then(|| leg.clone())
    }

    /// Returns a fresh cached 16-hex `NodeID` for a 9-digit legacy ID.
    pub fn node_for(&self, legacy_id: &str) -> Option<String> {
        let now = Instant::now();
        let b = self.0.lock().ok()?;
        let (nid, at) = b.legacy_to_node.get(legacy_id)?;
        (now.saturating_duration_since(*at) < NODE_ID_CACHE_TTL).then(|| nid.clone())
    }
}
/// The worker threads of the runtime the nodes and sessions share: half the
/// logical processors, at least 2 and at most 4.
fn net_workers() -> usize {
    let n = std::thread::available_parallelism().map_or(2, |n| n.get());
    (n / 2).clamp(2, 4)
}

/// Installs tokio's SIGCHLD handler now, before any child process, and sets
/// SA_ONSTACK on it (signal-hook-registry leaves it out): in a Go process
/// (the GUI, kyokai-svc) a child's exit may be signalled on a Go thread,
/// and Go aborts on a handler without it ("non-Go code set up signal
/// handler without SA_ONSTACK flag").
/// Side effects: installs a SIGCHLD handler for the whole process and
/// changes its flags.
/// Notes: call inside the runtime, whose signal driver the handler wakes.
/// tokio installs the handler once, with its first child or SIGCHLD
/// stream, and never again; EasyTier starts `networksetup` on macOS
/// whenever it lists interfaces, so the flag has to be there before any
/// node starts. A thread without an alternate stack runs the handler on its
/// own stack as before.
#[cfg(any(target_os = "linux", target_os = "macos"))]
fn sigchld_on_stack() {
    // Dropping the stream leaves the handler installed.
    let _ = tokio::signal::unix::signal(tokio::signal::unix::SignalKind::child());
    // SAFETY: reads the current action into a zeroed struct this function
    // owns, then sets it back with one more flag; the handler is unchanged.
    unsafe {
        let mut action: libc::sigaction = std::mem::zeroed();
        if libc::sigaction(libc::SIGCHLD, std::ptr::null(), &mut action) == 0
            && action.sa_sigaction != libc::SIG_DFL
            && action.sa_sigaction != libc::SIG_IGN
            && action.sa_flags & libc::SA_ONSTACK == 0
        {
            action.sa_flags |= libc::SA_ONSTACK;
            libc::sigaction(libc::SIGCHLD, &action, std::ptr::null_mut());
        }
    }
}

/// The ports the nodes may listen on for direct connections (TCP and UDP,
/// the first free one each): with direct connections on, devices on the
/// same network reach each other by their local addresses, which hole
/// punching through a shared router often cannot.
const LISTEN_PORTS: std::ops::RangeInclusive<u16> = 47_311..=47_320;
/// Namespace of instance ids: `instance_id = UUIDv5(KYOKAI_NS, device id)`.
const KYOKAI_NS: Uuid = Uuid::from_u128(0x6b796f6b_6169_4e00_8000_000000005331);
/// Server URL schemes the minimal EasyTier build connects with.
const SCHEMES: &[&str] = &["tcp", "udp", "ws", "wss", "quic", "wg"];
/// Most servers one network may list.
const MAX_SERVERS: usize = 8;
/// Network secrets shorter than this are reported as weak.
const STRONG_SECRET_LEN: usize = 16;
/// How long binding the listener or opening a connection may take.
const DIAL_TIMEOUT: Duration = Duration::from_secs(10);
/// How often to retry binding the listener until the address is assigned.
const BIND_RETRY: Duration = Duration::from_secs(2);
/// How long a dropped session keeps trying to resume.
const RESUME_FOR: Duration = Duration::from_secs(60);
/// The pause between resume attempts.
const RESUME_RETRY: Duration = Duration::from_secs(3);
/// Attempts in a row that a network announcing the host did not carry
/// before its route is taken for one-way (`Stale`).
const STALE_AFTER: usize = 2;
/// Least time between two restarts of one network's node that a dialer
/// makes by itself.
const RESTART_AGAIN: Duration = Duration::from_secs(600);
/// How long a dial waits for a restarted node to list the host again.
const RESTART_WAIT: Duration = Duration::from_secs(30);
/// Most route entries tried for one Device ID in each network (anyone can
/// announce one, so one network's squatters cannot crowd out another's).
const MAX_CANDIDATES: usize = 3;
/// Maximum synchronous wait for a batch of node shutdowns.
const STOP_TIMEOUT: Duration = Duration::from_secs(3);
/// How often each node's view of its network is read again for the status.
const SEEN_EVERY: Duration = Duration::from_secs(2);
/// Longest one reading of a node's view may take (an official core's
/// `easytier-cli` has its own, shorter limit).
const SEEN_TIMEOUT: Duration = Duration::from_secs(5);
/// A view older than this is not shown as current: the network shows as
/// one whose node did not answer.
const SEEN_STALE: Duration = Duration::from_secs(10);

/// A network the user keeps: its servers, EasyTier network name and secret,
/// the name Kyokai shows for it, and whether this device joins it.
#[derive(Clone, Default, Serialize, Deserialize)]
pub struct Profile {
    /// Random and stable (16 hex digits): how requests and the status name it.
    pub id: String,
    /// The name shown; empty shows the network name.
    #[serde(default)]
    pub label: String,
    /// Standard EasyTier server URLs, tried in order.
    pub servers: Vec<String>,
    /// The EasyTier network name.
    pub name: String,
    /// The EasyTier network secret.
    pub secret: String,
    /// Whether this device joins it now.
    #[serde(default)]
    pub joined: bool,
    /// The official core's own options for this network, as TOML (none of
    /// `external::OWNED`); used only while EasyTier is chosen.
    #[serde(default)]
    pub toml: String,
}

impl Profile {
    /// The name the network is shown by.
    fn shown(&self) -> &str {
        if self.label.is_empty() {
            &self.name
        } else {
            &self.label
        }
    }

    /// Whether a node of `self` would be a node of `other`: the same servers,
    /// network name and secret (the label changes nothing).
    fn same_node(&self, other: &Profile) -> bool {
        (&self.servers, &self.name, &self.secret, &self.toml)
            == (&other.servers, &other.name, &other.secret, &other.toml)
    }

    /// The number the login limits count this network's addresses under
    /// (`network_number`).
    fn network(&self) -> u64 {
        network_number(&self.id)
    }
}

/// The number a network's sessions are counted under, from its id (0 is
/// connections by address): the login limits' and the sessions' own.
fn network_number(id: &str) -> u64 {
    u64::from_str_radix(id, 16).unwrap_or(1).max(1)
}

/// Default value for `Stored::direct`: try direct connections on by default.
fn default_direct() -> bool {
    true
}

/// The networks as the store keeps them, and whether to try direct paths:
/// one choice for every network, since it opens this computer to them.
#[derive(Clone, Serialize, Deserialize)]
struct Stored {
    #[serde(default = "default_direct")]
    direct: bool,
    /// Prefer the lowest-latency route over the fewest hops (EasyTier's
    /// `latency_first`), in every network; absent in older settings: off.
    #[serde(default)]
    latency_first: bool,
    /// Preferred session transport (`auto`, `quic`, `kcp`, `tcp`); absent in
    /// older settings: `auto` (QUIC BBR + multi-stream + datagrams, TCP fallback).
    #[serde(default)]
    transport: crate::transport::TransportMode,
    /// EasyTier underlay UDP FEC mode (`auto`, `on`, `off`).
    #[serde(default)]
    udp_fec: crate::transport::UdpFecMode,
    #[serde(default)]
    profiles: Vec<Profile>,
    /// The official EasyTier core every network runs on, by its tag (a
    /// folder of `external::CORES_DIR`); None (as before 0.6.6) runs the
    /// embedded node: Kyokai Network.
    #[serde(default)]
    easytier: Option<String>,
}

impl Default for Stored {
    fn default() -> Self {
        Stored {
            direct: true,
            latency_first: false,
            transport: crate::transport::TransportMode::Auto,
            udp_fec: crate::transport::UdpFecMode::Auto,
            profiles: Vec::new(),
            easytier: None,
        }
    }
}

/// The one network 0.3.1 and earlier kept, as stored.
#[derive(Deserialize)]
struct OldSettings {
    #[serde(default)]
    servers: Vec<String>,
    #[serde(default)]
    name: String,
    #[serde(default)]
    secret: String,
    #[serde(default)]
    direct: bool,
}

/// A `network.set` request (an older GUI, `ctl network-set`): the first
/// network's settings. A missing secret keeps the stored one; no servers and
/// no name remove the network.
#[derive(Deserialize)]
pub struct Update {
    // Missing or null lists and names mean none (leaving the network).
    #[serde(default)]
    servers: Option<Vec<String>>,
    #[serde(default)]
    name: Option<String>,
    secret: Option<String>,
    /// Missing keeps the current choice.
    #[serde(default)]
    direct: Option<bool>,
}

/// A `network.profile.set` request: without an id it adds a network (its
/// servers and name needed; joined unless it says otherwise); with one, what
/// it leaves out keeps its value, the secret included.
#[derive(Default, Deserialize)]
pub struct ProfileUpdate {
    #[serde(default)]
    id: Option<String>,
    #[serde(default)]
    label: Option<String>,
    #[serde(default)]
    servers: Option<Vec<String>>,
    #[serde(default)]
    name: Option<String>,
    #[serde(default)]
    secret: Option<String>,
    #[serde(default)]
    joined: Option<bool>,
    /// The official core's options as TOML, replacing them.
    #[serde(default)]
    toml: Option<String>,
}

/// A validated, single-field change to the settings shared by every network.
pub enum Preference {
    Direct(bool),
    LatencyFirst(bool),
    Transport(crate::transport::TransportMode),
    UdpFec(crate::transport::UdpFecMode),
}

/// A joined network's node, or why it could not start.
struct Node {
    /// The profile it is for.
    id: String,
    /// None when the node could not be made from the settings.
    node: Option<Core>,
    /// Starts the node, then accepts sessions; aborted when it stops.
    serving: Option<JoinHandle<()>>,
    /// Why it stopped, safe to show; None while it runs.
    failed: Arc<Mutex<Option<String>>>,
    /// The port it listens on for other devices, if it does.
    listen: Option<u16>,
    /// The latest reading of its view of the network and when it was taken
    /// (None in it: the node did not answer), kept by `refresh_seen`.
    seen: Arc<Mutex<Option<Reading>>>,
    /// Which relayed peers are on this device's LAN, kept by `refresh_seen`.
    lan: Lan,
    /// When `restart_node` started it, which dials wait for (`await_routes`).
    restarted: Option<Instant>,
}

/// Whether each relayed peer of a node is on this device's LAN, by peer id:
/// when it was last looked at (a look starts then) and what the last look
/// found. Only the embedded node's peers are looked at (`mark_lan`).
type Lan = Arc<Mutex<std::collections::HashMap<u32, (Instant, bool)>>>;

/// How long what a look found of a peer's LAN stands before it is looked at
/// again.
const LAN_AGAIN: Duration = Duration::from_secs(60);
/// Longest a peer may take to answer with its interface addresses.
const LAN_TIMEOUT: Duration = Duration::from_secs(3);

/// A reading of a node's view of its network: when it was taken, and the
/// view (None: the node did not answer).
type Reading = (Instant, Option<Seen>);

/// What the status reads of a node: its network, why it stopped, the port
/// it listens on, and its view of the network unless that is stale.
struct NodeView {
    id: String,
    failed: Option<String>,
    listen: Option<u16>,
    seen: Option<Seen>,
}

/// The joined networks' nodes, shared with the connections, which dial
/// through the ones running when they dial (a resumed session too).
type Nodes = Arc<Mutex<Vec<Node>>>;

/// A network's node: the embedded one, or an official core run as a
/// process of its own (`external`), set once it has started.
#[derive(Clone)]
enum Core {
    Native(Arc<NativeCoreInstance>),
    External(Arc<std::sync::OnceLock<External>>),
}

/// What a node knows of its network now: its own address and NAT, whether
/// it reaches anyone, and every other node by hostname with its address,
/// path and latency.
#[derive(Clone)]
struct Seen {
    address: Option<Ipv4Addr>,
    nat: &'static str,
    reached: bool,
    peers: Vec<SeenPeer>,
}

/// Another node of the network as `Seen` lists it.
#[derive(Clone)]
struct SeenPeer {
    /// Its EasyTier peer id (0 through an official core, which never looks
    /// at a peer's LAN).
    id: u32,
    hostname: String,
    ip: Option<Ipv4Addr>,
    direct: bool,
    latency: i32,
    /// Relayed, yet on this device's LAN (`mark_lan`).
    lan: bool,
    /// Underlay tunnel protocol of the active next-hop connection (`udp`,
    /// `tcp`, `quic`, `wg`, `ws`, `wss`, or empty if unknown).
    tunnel: String,
    /// EasyTier ping loss rate on the active next-hop connection (0..=100 %).
    loss_rate: f32,
    /// Whether EasyTier UDP FEC is active on the next-hop connection.
    fec_active: bool,
    /// Cumulative packets recovered by EasyTier UDP FEC on the next-hop link.
    fec_recovered: u64,
    /// Cumulative FEC repair bytes transmitted on the next-hop link.
    fec_repair_bytes: u64,
    /// Cumulative TX / RX bytes on the next-hop connection.
    tx_bytes: u64,
    rx_bytes: u64,
    /// Effective next-hop peer ID (for detecting path switches).
    next_hop: u32,
    /// Whether the active link is a shared relay link.
    shared_conn: bool,
}

/// Extracts underlay link telemetry for one route from EasyTier's peer snapshots.
fn peer_underlay_info(
    peers: &[easytier_core::peers::peer_manager::PeerSnapshot],
    peer_id: u32,
    next_hop: u32,
    direct: bool,
) -> (String, f32, bool, u64, u64, u64, u64) {
    let target = if direct { peer_id } else { next_hop };
    let Some(snap) = peers.iter().find(|p| p.peer_id == target) else {
        return (String::new(), 0.0, false, 0, 0, 0, 0);
    };
    let conn = snap
        .conns
        .iter()
        .find(|c| !c.is_closed)
        .or_else(|| snap.conns.first());
    let Some(c) = conn else {
        return (String::new(), 0.0, false, 0, 0, 0, 0);
    };
    let tunnel = c
        .tunnel
        .as_ref()
        .map(|t| t.tunnel_type.clone())
        .unwrap_or_default();
    let loss_rate = (c.loss_rate * 100.0).clamp(0.0, 100.0);
    let (fec_active, fec_recovered, fec_repair_bytes) = c
        .fec
        .as_ref()
        .map(|f| (f.active, f.recovered, f.tx_repair_bytes))
        .unwrap_or((false, 0, 0));
    let (tx_bytes, rx_bytes) = c
        .stats
        .as_ref()
        .map(|s| (s.tx_bytes, s.rx_bytes))
        .unwrap_or((0, 0));
    (
        tunnel,
        loss_rate,
        fec_active,
        fec_recovered,
        fec_repair_bytes,
        tx_bytes,
        rx_bytes,
    )
}

impl Core {
    /// What the node knows of its network; None while an official core
    /// starts or does not answer.
    async fn seen(&self) -> Option<Seen> {
        match self {
            Core::Native(n) => {
                let (me, peers, routes, my_peer) = (
                    n.node_snapshot().await,
                    n.peer_snapshots().await,
                    n.route_snapshots().await,
                    n.peer_id(),
                );
                let reached = peers.iter().any(|p| p.conns.iter().any(|c| !c.is_closed));
                let others = routes
                    .into_iter()
                    .filter(|r| r.peer_id != my_peer)
                    .map(|r| {
                        let direct = peers.iter().any(|p| {
                            p.peer_id == r.peer_id && !p.directly_connected_conns.is_empty()
                        });
                        let next_hop = r
                            .next_hop_peer_id_latency_first
                            .filter(|&id| id != 0)
                            .unwrap_or(r.next_hop_peer_id);
                        let (
                            tunnel,
                            loss_rate,
                            fec_active,
                            fec_recovered,
                            fec_repair_bytes,
                            tx_bytes,
                            rx_bytes,
                        ) = peer_underlay_info(&peers, r.peer_id, next_hop, direct);
                        SeenPeer {
                            id: r.peer_id,
                            lan: false,
                            direct,
                            ip: r.ipv4_addr.and_then(|a| a.address).map(Ipv4Addr::from),
                            hostname: r.hostname,
                            latency: r.path_latency,
                            tunnel,
                            loss_rate,
                            fec_active,
                            fec_recovered,
                            fec_repair_bytes,
                            tx_bytes,
                            rx_bytes,
                            next_hop,
                            shared_conn: !direct,
                        }
                    })
                    .collect();
                Some(Seen {
                    address: me.ipv4_addr.map(|a| a.address()),
                    nat: nat_name(me.stun_info.udp_nat_type),
                    reached,
                    peers: others,
                })
            }
            Core::External(slot) => {
                let rows = slot.get()?.peers().await?;
                let me = rows.iter().find(|r| r.local());
                Some(Seen {
                    address: me.and_then(|r| r.ip()),
                    nat: nat_name(
                        me.and_then(|r| NatType::from_str_name(&r.nat_type))
                            .unwrap_or(NatType::Unknown) as i32,
                    ),
                    reached: rows.iter().any(|r| !r.local()),
                    peers: rows
                        .iter()
                        .filter(|r| !r.local())
                        .map(|r| SeenPeer {
                            id: 0,
                            lan: false,
                            hostname: r.hostname.clone(),
                            ip: r.ip(),
                            direct: r.direct(),
                            latency: r.latency(),
                            tunnel: String::new(),
                            loss_rate: 0.0,
                            fec_active: false,
                            fec_recovered: 0,
                            fec_repair_bytes: 0,
                            tx_bytes: 0,
                            rx_bytes: 0,
                            next_hop: 0,
                            shared_conn: !r.direct(),
                        })
                        .collect(),
                })
            }
        }
    }

    /// Opens a TCP connection to `port` (default `KYOKAI_PORT`) at `ip` in the
    /// network (used for lightweight `look_name` probes and TCP fallback).
    async fn connect_port(&self, ip: Ipv4Addr, port: u16) -> Option<Box<dyn Io>> {
        let port = if port == 0 { KYOKAI_PORT } else { port };
        match self {
            Core::Native(n) => {
                let addr = SocketAddr::new(ip.into(), port);
                let stream = n.data_plane_tcp_connect(addr, DIAL_TIMEOUT).await.ok()?;
                Some(Box::new(stream))
            }
            Core::External(slot) => {
                let stream = slot.get()?.connect(ip, port, DIAL_TIMEOUT).await?;
                Some(Box::new(stream))
            }
        }
    }

    /// Opens a session link to `(ip, port)` using `mode` (`auto` tries QUIC
    /// BBR over EasyTier's UDP data plane with TCP alongside it on resume,
    /// 350 ms later on first dial; `quic` / `kcp` try UDP first with 1 s TCP
    /// fallback; `tcp` dials TCP).
    async fn connect_link_port(
        &self,
        ip: Ipv4Addr,
        port: u16,
        mode: crate::transport::TransportMode,
        resuming: bool,
    ) -> Option<crate::transport::SessionLink> {
        use crate::transport::{SessionLink, TransportMode, UdpHub};
        let port = if port == 0 { KYOKAI_PORT } else { port };
        match self {
            Core::External(_) => self.connect_port(ip, port).await.map(SessionLink::tcp),
            Core::Native(n) => {
                if mode == TransportMode::Tcp {
                    return self.connect_port(ip, port).await.map(SessionLink::tcp);
                }
                let addr = SocketAddr::new(ip.into(), port);
                let stagger = match mode {
                    TransportMode::Auto if resuming => Duration::ZERO,
                    TransportMode::Auto => Duration::from_millis(350),
                    TransportMode::Quic | TransportMode::Kcp => Duration::from_millis(1000),
                    TransportMode::Tcp => Duration::ZERO,
                };
                let udp_node = n.clone();
                let udp_fut = async move {
                    let sock = udp_node.data_plane_udp_bind(0, DIAL_TIMEOUT).await.ok()?;
                    let hub = UdpHub::from_dataplane(sock, false).ok()?;
                    match mode {
                        TransportMode::Kcp => hub.connect_kcp(addr, DIAL_TIMEOUT).await.ok(),
                        TransportMode::Auto | TransportMode::Quic | TransportMode::Tcp => {
                            hub.connect_quic(addr, DIAL_TIMEOUT).await.ok()
                        }
                    }
                };
                let tcp_node = n.clone();
                let tcp_fut = async move {
                    if !stagger.is_zero() {
                        tokio::time::sleep(stagger).await;
                    }
                    let s = tcp_node
                        .data_plane_tcp_connect(addr, DIAL_TIMEOUT)
                        .await
                        .ok()?;
                    Some(SessionLink::tcp(s))
                };
                tokio::pin!(udp_fut);
                tokio::pin!(tcp_fut);
                let mut udp_done = false;
                let mut tcp_done = false;
                loop {
                    tokio::select! {
                        res = &mut udp_fut, if !udp_done => {
                            udp_done = true;
                            if res.is_some() {
                                return res;
                            }
                            if tcp_done {
                                return None;
                            }
                        }
                        res = &mut tcp_fut, if !tcp_done => {
                            tcp_done = true;
                            if res.is_some() {
                                return res;
                            }
                            if udp_done {
                                return None;
                            }
                        }
                    }
                }
            }
        }
    }

    /// Stops the node.
    async fn stop(&self) {
        match self {
            Core::Native(n) => n.stop().await,
            Core::External(slot) => {
                if let Some(e) = slot.get() {
                    e.stop().await;
                }
            }
        }
    }
}

/// Per-profile completion receivers allow waiting outside the core mutex.
pub(crate) type Stops = Vec<(String, std::sync::mpsc::Receiver<bool>)>;

/// Collect concurrent shutdown receipts within one batch deadline.
pub(crate) fn wait_for_stops(stops: Stops) -> HashMap<String, bool> {
    let deadline = std::time::Instant::now() + STOP_TIMEOUT;
    stops
        .into_iter()
        .map(|(id, rx)| {
            let remaining = deadline.saturating_duration_since(std::time::Instant::now());
            (id, rx.recv_timeout(remaining).unwrap_or(false))
        })
        .collect()
}

/// Retain a completion receipt beyond the bounded wait. Only the waiter can
/// release the initial fence, so an old report cannot finish a newer stop.
struct PendingStop {
    done: std::sync::mpsc::Receiver<()>,
    timed_out: bool,
}

/// The running nodes and their runtime.
pub struct Network {
    stopping: HashMap<String, PendingStop>,
    tcp_only: HashSet<IpAddr>,
    rt: tokio::runtime::Runtime,
    ctx: Arc<Ctx>,
    device_id: String,
    stored: Stored,
    nodes: Nodes,
    /// The helper always tries direct paths (its installer allowed them).
    always_direct: bool,
    /// Accepts sessions by address while the host's user allows it.
    by_address: Option<JoinHandle<()>>,
    /// Actual bound TCP/UDP port of `by_address` (`47310` when free, else OS fallback).
    by_address_port: Option<u16>,
    /// Why accepting by address could not listen, safe to show.
    by_address_error: Option<String>,
    /// The latest looks at known hosts' addresses (memory only).
    probes: Arc<Probes>,
    /// Dials that a network announcing the host did not carry (memory only).
    stale: Arc<Stale>,
    /// The names the devices of the networks show before a login (memory
    /// only).
    names: Arc<Names>,
    /// Where the official cores and their runtime files are.
    state_dir: PathBuf,
    /// Accepts the official cores' or Assistant's connections on loopback while
    /// one runs and accepting by address (which takes them then) is off.
    local: Option<JoinHandle<()>>,
    /// External forwarding authority captured by the current loopback listener.
    local_external: bool,
    /// Actual bound loopback port (`47310` when free, else OS fallback).
    local_port: Option<u16>,
    /// Why the cores' connections cannot be accepted (the port taken, by
    /// another program or another Kyokai): other devices cannot reach this
    /// one, while it still reaches them. Safe to show.
    local_error: Option<String>,
    /// Keeps the nodes' views of their networks current (`refresh_seen`).
    refresher: Option<JoinHandle<()>>,
    /// Live transport preference shared with `Dialer` so changing transport
    /// takes effect on the next dial immediately.
    transport: Arc<Mutex<crate::transport::TransportMode>>,
    /// Live EasyTier MyGo App Network Assistant runtime state & peer routes.
    assistant: AssistantState,
    /// Per-overlay-IP TCP + UDP listeners bound strictly on each local
    /// Assistant TUN/VPN IP (`overlay_local_ips`) while **Accept connections
    /// by address** (`by_address`) is off.
    assistant_overlay: Vec<(IpAddr, u16, JoinHandle<()>)>,
    /// Actual bound port for `assistant_overlay` listeners.
    assistant_overlay_port: Option<u16>,
    /// Why an Assistant-only inbound listener could not bind.
    assistant_inbound_error: Option<String>,
    /// Effective built-in EasyTier hostname (`Kyokai-<legacy9>` when legacy
    /// host broadcast is active, or canonical `kyokai-<16hex>-<4hexport>`).
    node_hostname: String,
    /// Effective host TCP/UDP port advertised & whitelisted by built-in
    /// EasyTier nodes (`47310` or dynamic fallback port).
    node_host_port: u16,
    /// In-memory cache of `node_id <-> legacy_9d_id` discovered on standalone
    /// EasyTier meshes via 1-RTT `session::identify`.
    node_ids: Arc<NodeIdCache>,
}

impl Network {
    /// Starts a node for every joined network of the stored settings (an
    /// older version's one network is moved into them first).
    /// Side effects: starts a tokio runtime; connects to the servers.
    /// Inputs: `always_direct`, set in the helper, whose installer allowed
    /// its own executable through the firewall.
    #[cfg(test)]
    pub fn start(
        secrets: &Secrets,
        ctx: Arc<Ctx>,
        always_direct: bool,
        state_dir: &Path,
    ) -> Result<Self, String> {
        Self::start_with_state(
            secrets,
            ctx,
            always_direct,
            state_dir,
            AssistantSnapshot::default(),
        )
    }

    /// Carry routing restrictions across a rebuild before starting any node.
    pub(crate) fn restart_state(&self) -> AssistantSnapshot {
        self.assistant
            .lock()
            .map(|a| a.clone())
            .unwrap_or_else(|_| AssistantSnapshot {
                suspended: true,
                ..Default::default()
            })
    }

    /// Start the runtime with the engine's current suspension and delegation policy.
    pub(crate) fn start_with_state(
        secrets: &Secrets,
        ctx: Arc<Ctx>,
        always_direct: bool,
        state_dir: &Path,
        mut initial: AssistantSnapshot,
    ) -> Result<Self, String> {
        // A core that ended with Kyokai may have left its runtime file.
        external::clean(state_dir);
        let rt = tokio::runtime::Builder::new_multi_thread()
            .worker_threads(net_workers())
            .thread_name("kyokai-net")
            .enable_all()
            .build()
            .map_err(|e| format!("network runtime: {e}"))?;
        #[cfg(any(target_os = "linux", target_os = "macos"))]
        {
            let _in = rt.enter();
            sigchld_on_stack();
        }
        let stored = load(secrets);
        initial.refresh_delegation(&stored.profiles);
        let transport = Arc::new(Mutex::new(stored.transport));
        let device_id = ctx.identity.device_id();
        let node_hostname = format!("Kyokai-{device_id}");
        let mut net = Network {
            stopping: HashMap::new(),
            tcp_only: HashSet::new(),
            rt,
            ctx,
            device_id,
            stored,
            nodes: Arc::default(),
            always_direct,
            by_address: None,
            by_address_port: None,
            by_address_error: None,
            probes: Arc::default(),
            stale: Arc::default(),
            names: Arc::default(),
            state_dir: state_dir.to_owned(),
            local: None,
            local_external: false,
            local_port: None,
            local_error: None,
            refresher: None,
            transport,
            assistant: Arc::new(Mutex::new(initial)),
            assistant_overlay: Vec::new(),
            assistant_overlay_port: None,
            assistant_inbound_error: None,
            node_hostname,
            node_host_port: KYOKAI_PORT,
            node_ids: Arc::default(),
        };
        if let Some(nid) = net.ctx.identity.node_id() {
            net.node_ids.record(&nid, &net.device_id);
        }
        net.accept_by_address();
        net.node_host_port = net.active_host_port().unwrap_or(KYOKAI_PORT);
        let joined: Vec<Profile> = net
            .stored
            .profiles
            .iter()
            .filter(|p| p.joined)
            .cloned()
            .collect();
        for p in &joined {
            net.start_node(p);
        }
        net.refresher = Some(net.rt.spawn(refresh_seen(net.nodes.clone())));
        Ok(net)
    }

    /// Returns the actual bound TCP/UDP host port (`by_address`, loopback, or
    /// Assistant overlay), preferring `47310` and seamlessly falling back to an
    /// OS-allocated free port when `47310` is occupied.
    fn active_host_port(&self) -> Option<u16> {
        self.by_address_port
            .or(self.local_port)
            .or(self.assistant_overlay_port)
    }

    /// Reports whether standalone EasyTier nodes are currently suspended
    /// (Android `BackgroundSuspend`).
    fn is_suspended(&self) -> bool {
        self.assistant.lock().is_ok_and(|a| a.suspended)
    }

    /// Reports whether profile `id` is currently paused because EasyTier MyGo
    /// App Network Assistant covers the same network.
    fn is_paused_by_assistant(&self, id: &str) -> bool {
        self.assistant
            .lock()
            .is_ok_and(|a| a.paused_profiles.contains(id))
    }

    /// Applies an EasyTier MyGo App Network Assistant runtime snapshot pushed
    /// by Go (`assistant.sync`), pausing/resuming delegated standalone EasyTier
    /// profiles cleanly without modifying saved `secrets.bin` profiles, and
    /// reconciling TCP + UDP inbound listeners on port `47310`.
    #[cfg(test)]
    pub fn sync_assistant(&mut self, sync: AssistantSync) -> Result<Value, String> {
        let (mut result, stops) = self.apply_assistant(sync)?;
        let reports = wait_for_stops(stops);
        self.finish_stops(&reports);
        self.report_stops(&mut result, &reports);
        Ok(result)
    }

    /// Reconcile the snapshot and return pending shutdowns to the FFI caller.
    pub(crate) fn apply_assistant(
        &mut self,
        sync: AssistantSync,
    ) -> Result<(Value, Stops), String> {
        let parse_proxy = |raw: &str| -> Result<Option<SocketAddr>, String> {
            if raw.is_empty() {
                return Ok(None);
            }
            let sa: SocketAddr = raw.parse().map_err(|_| "invalid assistant socks5_addr")?;
            if !sa.ip().is_loopback() || sa.port() == 0 {
                return Err("assistant socks5_addr must be a loopback address with port".into());
            }
            Ok(Some(sa))
        };
        let socks5_addr = parse_proxy(sync.socks5_addr.as_deref().unwrap_or_default().trim())?;
        let mut socks5_by_network = None;
        if let Some(routes) = sync.socks5_by_network {
            let mut parsed = HashMap::new();
            let mut used = HashSet::new();
            for (id, raw) in routes {
                let addr = parse_proxy(&raw)?;
                if id.is_empty() || id.trim() != id || addr.is_some_and(|a| !used.insert(a)) {
                    return Err("invalid assistant network proxy binding".into());
                }
                parsed.insert(id, addr);
            }
            socks5_by_network = Some(parsed);
        }
        let mut overlay_cidrs = Vec::with_capacity(sync.overlay_cidrs.len());
        for raw in &sync.overlay_cidrs {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                continue;
            }
            let parsed = crate::access::parse_range(trimmed)
                .ok_or_else(|| format!("invalid assistant overlay CIDR {trimmed:?}"))?;
            overlay_cidrs.push(parsed);
        }
        let mut overlay_local_ips = Vec::with_capacity(sync.overlay_local_ips.len());
        for raw in &sync.overlay_local_ips {
            let trimmed = raw.trim();
            if trimmed.is_empty() {
                continue;
            }
            let ip = trimmed
                .parse::<IpAddr>()
                .map(|ip| ip.to_canonical())
                .map_err(|_| format!("invalid assistant overlay_local_ip {trimmed:?}"))?;
            if ip.is_unspecified() || ip.is_multicast() {
                return Err(format!(
                    "assistant overlay_local_ip must be a specific unicast address: {trimmed:?}"
                ));
            }
            if !overlay_local_ips.contains(&ip) {
                overlay_local_ips.push(ip);
            }
        }
        overlay_local_ips.sort();
        let active = sync.enabled && sync.connected;
        // Arbitration owns the disconnect grace period independently of routing.
        let paused_profiles: HashSet<String> = if sync.enabled {
            sync.paused_profiles
                .into_iter()
                .filter(|id| self.stored.profiles.iter().any(|p| p.joined && &p.id == id))
                .collect()
        } else {
            HashSet::new()
        };
        if !active {
            self.probes.clear_assistant();
        }
        let suspended = sync.suspended;
        let mesh_hostname = sync
            .mesh_hostname
            .as_deref()
            .map(str::trim)
            .filter(|s| !s.is_empty() && s.len() <= 32 && !s.chars().any(char::is_control))
            .map(str::to_owned);
        let new_peers = sync.peers.map(sanitize_assistant_peers);

        {
            let mut a = self
                .assistant
                .lock()
                .map_err(|_| "assistant state poisoned")?;
            a.enabled = sync.enabled;
            a.connected = sync.connected;
            a.dataplane = sync.dataplane.trim().to_ascii_lowercase();
            a.caller_routed = sync.caller_routed;
            a.socks5_addr = socks5_addr;
            a.socks5_by_network = socks5_by_network;
            a.dns_addr = sync
                .dns_addr
                .map(|s| s.trim().to_owned())
                .filter(|s| !s.is_empty());
            a.inbound_loopback = sync.inbound_loopback;
            a.inbound_overlay = sync.inbound_overlay;
            a.overlay_cidrs = overlay_cidrs;
            a.overlay_local_ips = overlay_local_ips;
            a.paused_profiles = paused_profiles.clone();
            a.refresh_delegation(&self.stored.profiles);
            a.suspended = suspended;
            self.probes.invalidate();
            let sanitized = new_peers.unwrap_or_default();
            a.peers = if active {
                sanitized
            } else {
                // Keep Channel 3 LAN mDNS peers even when EasyTier MyGo
                // Assistant is disconnected or disabled so direct LAN NodeID
                // dialing works 100% standalone.
                sanitized.into_iter().filter(is_lan_peer).collect()
            };
        }

        // Reconcile loopback and per-overlay-IP inbound listeners first so the
        // actual bound host port (`47310` or OS fallback) is known before any
        // standalone EasyTier node starts or restarts.
        self.reconcile_listeners();

        // An omitted field leaves the last good detection alone. An explicit empty
        // array revokes it. Never carry a previous listener's port into new adverts.
        if let Some(mut endpoints) = sync.direct_endpoints {
            endpoints.retain(|ep| {
                split_address(ep).is_ok_and(|(_, port)| Some(port) == self.by_address_port)
            });
            self.ctx.access.set_local_direct_endpoints(endpoints);
        }

        let desired_host_port = self.active_host_port().unwrap_or(KYOKAI_PORT);
        let desired_hostname = mesh_hostname.unwrap_or_else(|| self.node_hostname.clone());
        let node_config_changed =
            desired_hostname != self.node_hostname || desired_host_port != self.node_host_port;
        self.node_hostname = desired_hostname;
        self.node_host_port = desired_host_port;

        // Stop standalone nodes when suspended, newly paused, or when their
        // advertised hostname / host port changed; resume any joined profiles
        // that are neither suspended nor paused.
        let running_ids: Vec<String> = self
            .nodes
            .lock()
            .map(|n| n.iter().map(|n| n.id.clone()).collect())
            .unwrap_or_default();
        let to_stop: Vec<String> = running_ids
            .into_iter()
            .filter(|id| suspended || paused_profiles.contains(id) || node_config_changed)
            .collect();
        let stops = self.detach_nodes(&to_stop);
        self.reap_stops();
        if !suspended {
            let to_start: Vec<Profile> = self
                .stored
                .profiles
                .iter()
                .filter(|p| p.joined && !paused_profiles.contains(&p.id) && !self.has_node(&p.id))
                .cloned()
                .collect();
            for p in &to_start {
                self.start_node(p);
            }
        }

        let mut paused_list: Vec<String> = paused_profiles.into_iter().collect();
        paused_list.sort();
        let inbound_port = self.active_host_port();
        let inbound_error = self
            .assistant_inbound_error
            .clone()
            .or_else(|| self.local_error.clone())
            .or_else(|| self.by_address_error.clone())
            .or_else(|| (!self.tcp_only.is_empty()).then(|| "UDP unavailable".to_owned()));
        let protocols = match inbound_port {
            None => vec![],
            Some(_) if self.tcp_only.is_empty() => vec!["tcp", "udp"],
            Some(_) => vec!["tcp"],
        };
        Ok((
            json!({
                "inbound_port": inbound_port,
                "inbound_protocols": protocols,
                "inbound_error": inbound_error,
                "paused_profiles": paused_list,
            }),
            stops,
        ))
    }

    /// Updates Assistant peer routes without altering listener or pause state
    /// (`assistant.routes`): either replaces the full table (`replace = true`)
    /// or upserts individual resolved peers (`replace = false`).
    pub fn update_assistant_routes(
        &mut self,
        update: AssistantRoutesUpdate,
    ) -> Result<Value, String> {
        let incoming = sanitize_assistant_peers(update.peers);
        let mut a = self
            .assistant
            .lock()
            .map_err(|_| "assistant state poisoned")?;
        self.probes.invalidate();
        if update.replace {
            a.peers = incoming;
        } else {
            // Replace the old network group once. Verified and unverified records
            // in this same update can describe different addresses of one peer.
            a.peers.retain(|e| {
                !incoming.iter().any(|peer| {
                    e.network_kind == peer.network_kind
                        && e.network_id == peer.network_id
                        && e.public_net_id == peer.public_net_id
                        && match (&e.node_id, &peer.node_id) {
                            (Some(old), Some(new)) => old == new,
                            _ => peer.legacy_id.is_some() && e.legacy_id == peer.legacy_id,
                        }
                })
            });
            a.peers.extend(incoming);
        }
        Ok(json!({"peers": a.peers.len()}))
    }

    /// Returns a clone of the shared Assistant state handle for async callers
    /// (such as `session.identify`) running outside the core lock.
    pub(crate) fn assistant_state(&self) -> AssistantState {
        self.assistant.clone()
    }

    /// Updates live built-in EasyTier peer metadata caches when this device's
    /// unified 16-hex `NodeID` changes at runtime without restarting nodes.
    /// Notes: EasyTier hostnames remain `"Kyokai-{legacy_9d_id}"` for `<= 1.5.4`
    /// compatibility; protocol v10 handshakes and `session::identify` read the
    /// updated `NodeID` directly from `ctx.identity`.
    pub fn on_node_id_changed(&self, old_node_id: Option<&str>, new_node_id: Option<&str>) {
        self.node_ids.remove_legacy(&self.device_id);
        if let Some(old) = old_node_id {
            self.node_ids.remove_node(old);
        }
        if let Some(nid) = new_node_id {
            self.node_ids.record(nid, &self.device_id);
        }
    }

    /// Whether the nodes try direct paths: the user's choice, or always in
    /// the helper.
    fn direct(&self) -> bool {
        self.stored.direct || self.always_direct
    }

    /// The first network's settings without the secret, for an older GUI
    /// and `ctl network` (`network.get`).
    pub fn settings(&self) -> Value {
        let first = self.stored.profiles.first();
        json!({
            "servers": first.map(|p| p.servers.clone()).unwrap_or_default(),
            "name": first.map(|p| p.name.as_str()).unwrap_or_default(),
            "has_secret": first.is_some_and(|p| !p.secret.is_empty()),
            "weak_secret": first.is_some_and(|p| is_weak(&p.secret)),
            "direct": self.direct(),
        })
    }

    /// Every network, without the secrets, and the direct choice
    /// (`network.profiles`).
    pub fn profiles(&self) -> Value {
        let profiles: Vec<Value> = self
            .stored
            .profiles
            .iter()
            .map(|p| {
                json!({
                    "id": p.id,
                    "label": p.label,
                    "servers": p.servers,
                    "name": p.name,
                    "has_secret": !p.secret.is_empty(),
                    "weak_secret": is_weak(&p.secret),
                    "joined": p.joined,
                    "public_net_id": public_net_id(&p.name, &p.secret),
                    "paused_by_assistant": self.is_paused_by_assistant(&p.id),
                    "toml": p.toml,
                    // What switching back to Kyokai Network would remove.
                    "options": external::parse(&p.toml).map(|d| external::keys(&d)).unwrap_or_default(),
                })
            })
            .collect();
        json!({
            "direct": self.direct(),
            "latency_first": self.stored.latency_first,
            "transport": self.stored.transport.as_str(),
            "udp_fec": self.stored.udp_fec.as_str(),
            "easytier": self.stored.easytier,
            "profiles": profiles,
        })
    }

    /// Runs every network on an official EasyTier core (its tag, a folder
    /// of `external::CORES_DIR`) or on the embedded node (None):
    /// `network.backend`. Back on the embedded node, the networks' own
    /// options are removed (the GUI warned about any first).
    /// Side effects: rewrites the secrets store; restarts every node.
    pub fn set_backend(
        &mut self,
        secrets: &Secrets,
        easytier: Option<String>,
    ) -> Result<(), String> {
        if let Some(tag) = &easytier
            && external::programs(&self.state_dir, tag).is_none()
        {
            return Err(format!("EasyTier {tag} is not downloaded"));
        }
        let mut stored = self.stored.clone();
        if easytier.is_none() {
            for p in &mut stored.profiles {
                p.toml.clear();
            }
        }
        stored.easytier = easytier;
        self.apply(secrets, stored)?;
        // The by-address listener hands loopback to the cores or not.
        self.accept_by_address();
        Ok(())
    }

    /// Sets the first network as an older GUI or `ctl network-set` does
    /// (`network.set`): no servers and no name remove it; otherwise it is
    /// joined, with the stored secret unless one is given.
    /// Side effects: rewrites the secrets store; reconnects.
    pub fn update(&mut self, secrets: &Secrets, update: Update) -> Result<(), String> {
        let mut stored = self.stored.clone();
        if let Some(direct) = update.direct {
            stored.direct = direct;
        }
        let servers = trimmed(update.servers.unwrap_or_default());
        let name = update.name.unwrap_or_default().trim().to_owned();
        if servers.is_empty() && name.is_empty() {
            if !stored.profiles.is_empty() {
                stored.profiles.remove(0);
            }
        } else {
            let first = stored.profiles.first().cloned();
            let p = Profile {
                id: first
                    .as_ref()
                    .map_or_else(|| new_id(&stored.profiles), |p| p.id.clone()),
                label: first.as_ref().map(|p| p.label.clone()).unwrap_or_default(),
                servers,
                name,
                toml: first.as_ref().map(|p| p.toml.clone()).unwrap_or_default(),
                secret: update
                    .secret
                    .unwrap_or_else(|| first.map(|p| p.secret).unwrap_or_default()),
                joined: true,
            };
            match stored.profiles.first_mut() {
                Some(f) => *f = p,
                None => stored.profiles.push(p),
            }
            check(&stored, 0)?;
        }
        self.apply(secrets, stored)
    }

    /// Adds a network or changes one (`network.profile.set`).
    /// Side effects: rewrites the secrets store; starts, restarts or stops
    /// that network's node.
    pub fn set_profile(&mut self, secrets: &Secrets, u: ProfileUpdate) -> Result<(), String> {
        let stored = patched(&self.stored, u)?;
        self.apply(secrets, stored)
    }

    /// Forgets a network, its secret too (`network.profile.remove`).
    /// Side effects: rewrites the secrets store; stops its node.
    pub fn remove_profile(&mut self, secrets: &Secrets, id: &str) -> Result<(), String> {
        let mut stored = self.stored.clone();
        let before = stored.profiles.len();
        stored.profiles.retain(|p| p.id != id);
        if stored.profiles.len() == before {
            return Err("no such network".into());
        }
        self.apply(secrets, stored)
    }

    /// Persists one preference. Only routing and effective FEC changes restart nodes.
    pub fn set_preference(&mut self, secrets: &Secrets, choice: Preference) -> Result<(), String> {
        let mut stored = self.stored.clone();
        match choice {
            Preference::Direct(on) => stored.direct = on,
            Preference::LatencyFirst(on) => stored.latency_first = on,
            Preference::Transport(mode) => stored.transport = mode,
            Preference::UdpFec(mode) => stored.udp_fec = mode,
        }
        self.apply(secrets, stored)
    }

    /// Stores `stored` and brings the nodes in line with it: a network left,
    /// removed or changed stops, one joined or changed starts, and every one
    /// restarts when whether to try direct paths changed.
    fn apply(&mut self, secrets: &Secrets, stored: Stored) -> Result<(), String> {
        save(secrets, &stored)?;
        let old = std::mem::replace(&mut self.stored, stored);
        if let Ok(mut a) = self.assistant.lock() {
            a.refresh_delegation(&self.stored.profiles);
        }
        if let Ok(mut t) = self.transport.lock() {
            *t = self.stored.transport;
        }
        let old_fec = old.udp_fec.enable_easytier_fec(old.transport);
        let new_fec = self
            .stored
            .udp_fec
            .enable_easytier_fec(self.stored.transport);
        let restart_all = old.direct != self.stored.direct
            || old.latency_first != self.stored.latency_first
            || old.easytier != self.stored.easytier
            || old_fec != new_fec;
        let running: Vec<String> = self
            .nodes
            .lock()
            .map(|n| n.iter().map(|n| n.id.clone()).collect())
            .unwrap_or_default();
        let stop: Vec<String> = running
            .into_iter()
            .filter(|id| {
                let now = self
                    .stored
                    .profiles
                    .iter()
                    .find(|p| &p.id == id && p.joined);
                let before = old.profiles.iter().find(|p| &p.id == id);
                restart_all || !matches!((now, before), (Some(n), Some(b)) if n.same_node(b))
            })
            .collect();
        self.stop_nodes(&stop);
        self.reap_stops();
        if !self.is_suspended() {
            let start: Vec<Profile> = self
                .stored
                .profiles
                .iter()
                .filter(|p| {
                    p.joined && !self.is_paused_by_assistant(&p.id) && !self.has_node(&p.id)
                })
                .cloned()
                .collect();
            for p in &start {
                self.start_node(p);
            }
        }
        self.accept_local();
        Ok(())
    }

    /// Restarts a joined network's node (doc/en-us/networking.md, "One-way
    /// routes"): it announces this device afresh, so every node of the
    /// network learns its routes to this device again.
    /// Side effects: every session over that network drops (a controller's
    /// resumes); dials wait for the new node to list their host
    /// (`await_routes`).
    pub fn restart_node(&mut self, id: &str) -> Result<(), String> {
        if self
            .stopping
            .get(id)
            .is_some_and(|s| s.timed_out && s.done.try_recv().is_ok())
        {
            self.stopping.remove(id);
        }
        if self.is_suspended() || self.stopping.contains_key(id) {
            return Err("network suspended".into());
        }
        if self.is_paused_by_assistant(id) {
            return Err("this network is currently delegated to EasyTier MyGo Assistant".into());
        }
        let p = self
            .stored
            .profiles
            .iter()
            .find(|p| p.id == id && p.joined)
            .cloned()
            .ok_or("no such network joined")?;
        self.stop_nodes(std::slice::from_ref(&p.id));
        if self.stopping.contains_key(id) {
            return Err("network stop pending".into());
        }
        self.start_node(&p);
        if let Ok(mut n) = self.nodes.lock()
            && let Some(n) = n.iter_mut().find(|n| n.id == p.id)
        {
            n.restarted = Some(Instant::now());
        }
        self.accept_local();
        log::info!(
            "network: {}'s node was restarted: it announces this device afresh",
            p.shown()
        );
        Ok(())
    }

    /// Whether a network has a node (running, or failed to start).
    fn has_node(&self, id: &str) -> bool {
        self.nodes
            .lock()
            .is_ok_and(|n| n.iter().any(|n| n.id == id))
    }

    /// Returns public snapshots and, for legacy ABI callers, the combined view.
    /// Notes: a node's view of its network is the latest that
    /// `refresh_seen` read (every SEEN_EVERY), never one older than
    /// SEEN_STALE: such a network shows as connecting, as one whose node
    /// does not answer. Waits for no node.
    pub fn status(&self, separate: bool) -> Value {
        let now = Instant::now();
        let nodes: Vec<NodeView> = self
            .nodes
            .lock()
            .map(|n| {
                n.iter()
                    .map(|n| NodeView {
                        id: n.id.clone(),
                        failed: n.failed.lock().ok().and_then(|f| f.clone()),
                        listen: n.listen,
                        seen: n.seen.lock().ok().and_then(|s| current(s.as_ref(), now)),
                    })
                    .collect()
            })
            .unwrap_or_default();
        let networks: Vec<Value> = self
            .stored
            .profiles
            .iter()
            .map(|p| {
                let paused = self.is_paused_by_assistant(&p.id);
                let mut entry = match nodes.iter().position(|n| n.id == p.id) {
                    _ if !p.joined => json!({"state": "off"}),
                    _ if paused => json!({"state": "paused"}),
                    None => json!({"state": "off"}),
                    Some(i) => match (&nodes[i].failed, &nodes[i].seen) {
                        (Some(error), _) => json!({"state": "error", "error": error}),
                        (None, Some(seen)) => {
                            let devices: Vec<Value> = seen
                                .peers
                                .iter()
                                .filter_map(|r| {
                                    let parsed = parse_mesh_hostname(&r.hostname)?;
                                    let (display_id, legacy_id, name_key) = match parsed {
                                        MeshPeerName::Node { node_id, .. } => {
                                            let legacy = self.node_ids.legacy_for(&node_id);
                                            let nk = node_id.clone();
                                            (node_id, legacy, nk)
                                        }
                                        MeshPeerName::Legacy { legacy_id, .. } => {
                                            let known_node =
                                                self.node_ids.node_for(&legacy_id).or_else(|| {
                                                    let resolved = self
                                                        .ctx
                                                        .access
                                                        .resolve_known_id(&legacy_id);
                                                    identity::is_node_id(&resolved)
                                                        .then_some(resolved)
                                                });
                                            match known_node {
                                                Some(nid) => {
                                                    (nid, Some(legacy_id.clone()), legacy_id)
                                                }
                                                None => (legacy_id.clone(), None, legacy_id),
                                            }
                                        }
                                    };
                                    let mut d = json!({
                                        "device_id": display_id,
                                        "path": if r.direct { "direct" } else { "relay" },
                                        "latency_ms": r.latency.max(0),
                                    });
                                    if let Some(leg) = &legacy_id {
                                        d["legacy_id"] = json!(leg);
                                    }
                                    if !r.tunnel.is_empty() {
                                        d["tunnel"] = json!(r.tunnel);
                                    }
                                    if r.loss_rate > 0.0 {
                                        d["loss_rate"] = json!(r.loss_rate);
                                    }
                                    if r.fec_active {
                                        d["fec_active"] = json!(true);
                                    }
                                    if r.fec_recovered > 0 {
                                        d["fec_recovered"] = json!(r.fec_recovered);
                                    }
                                    if let Some(name) = self
                                        .names
                                        .of(&display_id)
                                        .or_else(|| self.names.of(&name_key))
                                        .or_else(|| {
                                            legacy_id.as_deref().and_then(|l| self.names.of(l))
                                        })
                                    {
                                        d["name"] = json!(name);
                                    }
                                    if r.lan && !r.direct {
                                        d["lan"] = json!(true);
                                    }
                                    Some(d)
                                })
                                .collect();
                            json!({
                                "state": if seen.reached { "online" } else { "connecting" },
                                "address": seen.address.map(|a| a.to_string()),
                                "nat": seen.nat,
                                "listen_port": nodes[i].listen,
                                "devices": devices,
                            })
                        }
                        (None, None) => json!({"state": "connecting"}),
                    },
                };
                // Reaching others still works without the loopback port.
                if entry["state"] != "error"
                    && entry["state"] != "off"
                    && entry["state"] != "paused"
                    && let Some(e) = &self.local_error
                {
                    entry["unreachable"] = json!(e);
                }
                entry["id"] = json!(p.id);
                entry["label"] = json!(p.shown());
                entry["joined"] = json!(p.joined);
                entry["public_net_id"] = json!(public_net_id(&p.name, &p.secret));
                entry["paused_by_assistant"] = json!(paused);
                entry
            })
            .collect();
        // The names the devices show, looked at again now and then.
        let ids: Vec<String> = nodes
            .iter()
            .filter_map(|n| n.seen.as_ref())
            .flat_map(|s| &s.peers)
            .filter_map(|r| match parse_mesh_hostname(&r.hostname)? {
                MeshPeerName::Node { node_id, .. } if !self.ctx.identity.is_self(&node_id) => {
                    Some(node_id)
                }
                MeshPeerName::Legacy { legacy_id, .. } if legacy_id != self.device_id => {
                    Some(legacy_id)
                }
                _ => None,
            })
            .collect();
        for id in self.names.due(&ids, Instant::now()) {
            let (names, ctx, node_ids, (_, nodes)) = (
                self.names.clone(),
                self.ctx.clone(),
                self.node_ids.clone(),
                running(&self.nodes),
            );
            self.rt.spawn(async move {
                let seen = look_name(nodes, &id, &ctx, &node_ids).await;
                names.found(&id, seen);
            });
        }
        if separate {
            let mut result = json!({});
            result["networks"] = Value::Array(networks);
            result
        } else {
            aggregate(networks)
        }
    }

    /// Starts the node of a joined network, listening on a port no other
    /// node of this engine has when direct paths are tried.
    /// Side effects: connects to the network's servers.
    fn start_node(&mut self, p: &Profile) {
        if self.is_suspended()
            || self.is_paused_by_assistant(&p.id)
            || self.stopping.contains_key(&p.id)
        {
            return;
        }
        // EasyTier builds its peer manager on the current Tokio runtime.
        let _rt = self.rt.enter();
        let direct = self.direct();
        let taken: Vec<u16> = self
            .nodes
            .lock()
            .map(|n| n.iter().filter_map(|n| n.listen).collect())
            .unwrap_or_default();
        let listen = if direct { free_port(&taken) } else { None };
        let failed = Arc::new(Mutex::new(None));
        let mut node = Node {
            id: p.id.clone(),
            node: None,
            serving: None,
            failed: failed.clone(),
            listen,
            seen: Arc::default(),
            lan: Arc::default(),
            restarted: None,
        };
        if let Some(tag) = self.stored.easytier.clone() {
            let slot = Arc::new(std::sync::OnceLock::new());
            let base = zeroize::Zeroizing::new(config_text(
                p,
                &self.device_id,
                &self.node_hostname,
                self.node_host_port,
                direct,
                self.stored.latency_first,
                listen,
            ));
            node.serving = Some(self.rt.spawn(serve_external(
                slot.clone(),
                self.state_dir.clone(),
                tag,
                p.clone(),
                base,
                failed,
            )));
            node.node = Some(Core::External(slot));
            if let Ok(mut n) = self.nodes.lock() {
                n.push(node);
            }
            return;
        }
        let udp_fec = self
            .stored
            .udp_fec
            .enable_easytier_fec(self.stored.transport);
        match config(
            p,
            &self.device_id,
            &self.node_hostname,
            self.node_host_port,
            direct,
            self.stored.latency_first,
            udp_fec,
            listen,
        )
        .and_then(create_native_instance)
        {
            Ok(instance) => {
                node.serving = Some(self.rt.spawn(serve_node(
                    instance.clone(),
                    self.ctx.clone(),
                    p.network(),
                    self.node_host_port,
                    failed,
                )));
                node.node = Some(Core::Native(instance));
            }
            Err(e) => {
                if let Ok(mut f) = failed.lock() {
                    *f = Some(format!("network settings: {e}"));
                }
                node.listen = None;
            }
        }
        if let Ok(mut n) = self.nodes.lock() {
            n.push(node);
        }
    }

    /// Stops networks' nodes and forgets them, together.
    fn stop_nodes(&mut self, ids: &[String]) {
        for (id, stopped) in wait_for_stops(self.detach_nodes(ids)) {
            if stopped {
                self.stopping.remove(&id);
            } else if let Some(stop) = self.stopping.get_mut(&id) {
                stop.timed_out = true;
            }
        }
    }

    /// Report outstanding shutdowns even when this sync detached no new nodes.
    pub(crate) fn report_stops(&self, result: &mut Value, reports: &HashMap<String, bool>) {
        let mut all = reports.clone();
        all.extend(self.stopping.keys().map(|id| (id.clone(), false)));
        if !all.is_empty() {
            result["stopped_profiles"] = json!(all);
        }
    }

    /// Consume late receipts without blocking a status read or a later sync.
    pub(crate) fn reap_stops(&mut self) {
        let completed: HashMap<_, _> = self
            .stopping
            .iter()
            .filter(|(_, stop)| stop.timed_out && stop.done.try_recv().is_ok())
            .map(|(id, _)| (id.clone(), true))
            .collect();
        self.finish_stops(&completed);
    }

    /// Recheck current configuration after the unlocked shutdown wait.
    pub(crate) fn finish_stops(&mut self, reports: &HashMap<String, bool>) {
        for (id, &stopped) in reports {
            if !stopped {
                if let Some(stop) = self.stopping.get_mut(id) {
                    stop.timed_out = true;
                }
                continue;
            }
            if self.stopping.remove(id).is_none() {
                continue;
            }
            if let Some(profile) = self
                .stored
                .profiles
                .iter()
                .find(|p| p.joined && &p.id == id)
                .cloned()
                && !self.has_node(id)
            {
                self.start_node(&profile);
            }
        }
    }

    /// Remove nodes synchronously and let shutdown outlive the caller's deadline.
    fn detach_nodes(&mut self, ids: &[String]) -> Stops {
        let stopping: Vec<Node> = match self.nodes.lock() {
            Ok(mut n) => {
                let (gone, kept) = std::mem::take(&mut *n)
                    .into_iter()
                    .partition(|n| ids.contains(&n.id));
                *n = kept;
                gone
            }
            Err(_) => return Vec::new(),
        };
        let mut instances = Vec::new();
        for n in stopping {
            if let Some(serving) = &n.serving {
                serving.abort();
            }
            // An official core stopped as it started may have left its
            // runtime file.
            let _ = std::fs::remove_file(external::run_file(&self.state_dir, &n.id));
            if let Some(node) = n.node {
                let (tx, rx) = std::sync::mpsc::channel();
                let (completed, done) = std::sync::mpsc::channel();
                self.stopping.insert(
                    n.id.clone(),
                    PendingStop {
                        done,
                        timed_out: false,
                    },
                );
                self.rt.spawn(async move {
                    if let Some(serving) = n.serving {
                        let _ = serving.await;
                    }
                    node.stop().await;
                    drop(node);
                    let _ = completed.send(());
                    let _ = tx.send(true);
                });
                instances.push((n.id, rx));
            }
        }
        instances
    }

    /// Starts a session with the device that announces `device_id` in any
    /// joined network, or with the one at `address` (an IP address or domain
    /// name, with or without a port), which must prove to be that device.
    /// Returns: the session's id at once; its progress shows in the status.
    /// Notes: see `Dialer::start`.
    pub fn connect(&self, ask: Ask) -> Result<u64, String> {
        let (id, work) = self.dialer().start(ask)?;
        self.rt.spawn(work);
        Ok(id)
    }

    /// Runs work of the core's own on the network's runtime (this
    /// computer's own NanoKVM session, `session::local_kvm`).
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    pub fn spawn(&self, work: impl Future<Output = ()> + Send + 'static) {
        self.rt.spawn(work);
    }

    /// What dials devices for the core's own connections (status watches).
    pub fn dialer(&self) -> Dialer {
        Dialer {
            nodes: self.nodes.clone(),
            ctx: self.ctx.clone(),
            probes: self.probes.clone(),
            stale: self.stale.clone(),
            transport: self.transport.clone(),
            assistant: self.assistant.clone(),
            node_ids: self.node_ids.clone(),
        }
    }

    /// The latest looks at a known host's addresses.
    pub fn probes(&self, device_id: &str) -> Vec<Probe> {
        self.probes.of(device_id)
    }

    /// Looks at the addresses of these known hosts in the background (Home
    /// asks while it shows them).
    pub fn probe(&self, devices: Vec<String>) {
        let mut requested = HashSet::new();
        for device in devices {
            let device = self.ctx.access.resolve_known_id(&device);
            if !requested.insert(device.clone()) {
                continue;
            }
            let dialer = self.dialer();
            self.rt.spawn(async move {
                dialer.probe(&device).await;
            });
        }
    }

    /// Preserve explicitly requested passive forwarding during suspension.
    pub fn reconcile_listeners(&mut self) {
        let wildcard = self.ctx.access.serve() != crate::access::Serve::None
            && !self.is_suspended()
            && self.ctx.access.by_address().on;
        if wildcard != self.by_address.is_some() {
            self.accept_by_address();
        } else {
            self.accept_local();
            self.accept_assistant_overlay();
        }
    }

    /// Starts or stops accepting sessions on wildcard port `47310` (TCP + UDP
    /// `UdpHub` QUIC-BBR + KCP-Turbo), active ONLY when **Accept connections
    /// by address** (`by_address.on`) is enabled. When `by_address.on` is off,
    /// Assistant TUN/VPN inbound traffic is bound strictly on each overlay
    /// interface IP (`accept_assistant_overlay`) and Assistant/official-core
    /// loopback traffic on `127.0.0.1:47310` (`accept_local`), so physical
    /// LAN/WAN interfaces are never exposed.
    /// Side effects: binds or closes the listeners; Windows Firewall may
    /// ask about them.
    pub fn accept_by_address(&mut self) {
        let old_port = self.by_address_port;
        if let Some(task) = self.by_address.take() {
            task.abort();
            // Its listeners close only once the task is dropped: wait, so
            // the port binds again (regression: changing the ranges left
            // the port taken by the old listener).
            let _ = self.rt.block_on(task);
        }
        self.by_address_port = None;
        self.by_address_error = None;
        self.tcp_only.retain(|ip| !ip.is_unspecified());
        let by_on = self.ctx.access.serve() != crate::access::Serve::None
            && !self.is_suspended()
            && self.ctx.access.by_address().on;
        if !by_on {
            self.ctx.access.set_local_direct_endpoints(Vec::new());
            self.accept_local();
            self.accept_assistant_overlay();
            return;
        }
        // Release any loopback-only and per-overlay-IP listeners first so
        // binding wildcard never collides with them.
        if let Some(task) = self.local.take() {
            task.abort();
            let _ = self.rt.block_on(task);
            self.local_port = None;
            self.local_error = None;
        }
        for (_, _, task) in self.assistant_overlay.drain(..) {
            task.abort();
            let _ = self.rt.block_on(task);
        }
        self.assistant_overlay_port = None;
        self.assistant_inbound_error = None;
        self.tcp_only.clear();
        let _rt = self.rt.enter();
        let (v4, actual_port) =
            match listen_dynamic_tcp(IpAddr::V4(Ipv4Addr::UNSPECIFIED), KYOKAI_PORT) {
                Ok(bound) => bound,
                Err(e) => {
                    self.ctx.access.set_local_direct_endpoints(Vec::new());
                    self.by_address_error = Some(format!("port {KYOKAI_PORT}: {e}"));
                    return;
                }
            };
        if old_port != Some(actual_port) {
            self.ctx.access.set_local_direct_endpoints(Vec::new());
        }
        // Without IPv6 on this computer, IPv4 alone.
        let v6 = listen_tcp(IpAddr::V6(Ipv6Addr::UNSPECIFIED), actual_port).ok();
        // Also bind UDP on actual_port for direct & Assistant TUN QUIC +
        // KCP-Turbo sessions (best effort: if UDP cannot bind, TCP still serves).
        let udp_v4 = listen_udp(IpAddr::V4(Ipv4Addr::UNSPECIFIED), actual_port)
            .ok()
            .and_then(|s| crate::transport::UdpHub::from_os(s, true).ok());
        let udp_v6 = listen_udp(IpAddr::V6(Ipv6Addr::UNSPECIFIED), actual_port)
            .ok()
            .and_then(|s| crate::transport::UdpHub::from_os(s, true).ok());
        if udp_v4.is_none() || (v6.is_some() && udp_v6.is_none()) {
            self.tcp_only.insert(IpAddr::V4(Ipv4Addr::UNSPECIFIED));
        }
        self.by_address_port = Some(actual_port);
        let ctx = self.ctx.clone();
        let assistant = self.assistant.clone();
        let external = self.stored.easytier.is_some();
        let classify = move |ip: IpAddr, local_ip: Option<IpAddr>| -> Option<u64> {
            let direct = ctx.access.by_address().admits(ip);
            inbound_network(
                ip,
                local_ip,
                direct,
                external,
                assistant.lock().ok().as_deref(),
            )
        };
        let ctx_serve = self.ctx.clone();
        self.by_address = Some(self.rt.spawn(async move {
            loop {
                tokio::select! {
                    a = v4.accept() => {
                        let Ok((stream, from)) = a else {
                            tokio::time::sleep(BIND_RETRY).await;
                            continue;
                        };
                        let ip = from.ip().to_canonical();
                        let local_ip = stream.local_addr().ok().map(|la| la.ip().to_canonical());
                        let Some(network) = classify(ip, local_ip) else {
                            continue;
                        };
                        let _ = stream.set_nodelay(true);
                        tokio::spawn(session::serve(ctx_serve.clone(), stream, Source { network, ip }));
                    }
                    a = async {
                        match &v6 {
                            Some(v6) => v6.accept().await,
                            None => std::future::pending().await,
                        }
                    } => {
                        let Ok((stream, from)) = a else {
                            tokio::time::sleep(BIND_RETRY).await;
                            continue;
                        };
                        let ip = from.ip().to_canonical();
                        let local_ip = stream.local_addr().ok().map(|la| la.ip().to_canonical());
                        let Some(network) = classify(ip, local_ip) else {
                            continue;
                        };
                        let _ = stream.set_nodelay(true);
                        tokio::spawn(session::serve(ctx_serve.clone(), stream, Source { network, ip }));
                    }
                    Some((link, from)) = async {
                        match &udp_v4 {
                            Some(hub) => hub.accept().await,
                            None => std::future::pending().await,
                        }
                    } => {
                        let ip = from.ip().to_canonical();
                        let Some(network) = classify(ip, None) else {
                            continue;
                        };
                        tokio::spawn(session::serve_link(ctx_serve.clone(), link, Source { network, ip }));
                    }
                    Some((link, from)) = async {
                        match &udp_v6 {
                            Some(hub) => hub.accept().await,
                            None => std::future::pending().await,
                        }
                    } => {
                        let ip = from.ip().to_canonical();
                        let Some(network) = classify(ip, None) else {
                            continue;
                        };
                        tokio::spawn(session::serve_link(ctx_serve.clone(), link, Source { network, ip }));
                    }
                }
            }
        }));
        self.accept_local();
    }

    /// Reconciles per-interface TCP + UDP (`UdpHub`) listeners on port `47310`
    /// bound strictly on each local Assistant TUN/VPN IP (`overlay_local_ips`)
    /// while **Accept connections by address** (`by_address`) is off. Fails
    /// closed when `overlay_cidrs` or `overlay_local_ips` is empty so physical
    /// LAN/WAN interfaces are never exposed.
    /// Side effects: binds or closes per-IP sockets on port `KYOKAI_PORT`.
    fn accept_assistant_overlay(&mut self) {
        let desired: Vec<IpAddr> =
            if self.by_address.is_some() || self.ctx.access.serve() == crate::access::Serve::None {
                Vec::new()
            } else {
                self.assistant
                    .lock()
                    .ok()
                    .filter(|a| a.active() && a.inbound_overlay && !a.overlay_cidrs.is_empty())
                    .map(|a| {
                        a.overlay_local_ips
                            .iter()
                            .copied()
                            .filter(|ip| !ip.is_unspecified() && !ip.is_loopback())
                            .collect()
                    })
                    .unwrap_or_default()
            };

        let preferred_port = self
            .local_port
            .or(self.assistant_overlay_port)
            .unwrap_or(KYOKAI_PORT);
        // Stop listeners whose local overlay IP is no longer active or whose
        // bound port differs from the loopback listener's active port.
        let mut kept = Vec::with_capacity(self.assistant_overlay.len());
        let mut removed = Vec::new();
        for (ip, port, task) in self.assistant_overlay.drain(..) {
            let port_matches = self.local_port.is_none_or(|lp| lp == port);
            if desired.contains(&ip) && port_matches {
                kept.push((ip, port, task));
            } else {
                self.tcp_only.remove(&ip);
                removed.push(task);
            }
        }
        self.assistant_overlay = kept;
        for task in removed {
            task.abort();
            let _ = self.rt.block_on(task);
        }

        if desired.is_empty() {
            self.assistant_overlay_port = None;
            self.assistant_inbound_error = None;
            return;
        }

        let handle = self.rt.handle().clone();
        let _rt = handle.enter();
        let loopback_active = self.local.is_some();
        let mut target_port = preferred_port;
        let mut staged = HashMap::new();
        let mut conflict = false;
        for &ip in &desired {
            if self
                .assistant_overlay
                .iter()
                .any(|(bound, _, _)| *bound == ip)
            {
                continue;
            }
            match listen_tcp(ip, preferred_port) {
                Ok(listener) => {
                    staged.insert(ip, listener);
                }
                Err(e) if e.kind() == std::io::ErrorKind::AddrInUse => conflict = true,
                Err(_) => {}
            }
        }
        // The legacy registration has one port. Reserve its replacement on every
        // assigned interface before retiring any working TCP listener.
        if conflict && let Some((port, replacement)) = common_tcp_port(&desired, loopback_active) {
            target_port = port;
            staged = replacement;
            for (ip, _, task) in self.assistant_overlay.drain(..) {
                self.tcp_only.remove(&ip);
                task.abort();
                let _ = self.rt.block_on(task);
            }
            if let Some(listener) = staged.remove(&IpAddr::V4(Ipv4Addr::LOCALHOST)) {
                self.serve_local(listener, port);
            }
        }
        let mut last_err: Option<String> = None;
        for ip in desired {
            if self
                .assistant_overlay
                .iter()
                .any(|(bound, _, _)| *bound == ip)
            {
                continue;
            }
            let bound_port = target_port;
            let tcp = match staged
                .remove(&ip)
                .map_or_else(|| listen_tcp(ip, target_port), Ok)
            {
                Ok(bound) => bound,
                Err(e) => {
                    // In Easytier-MyGo Desktop Privileged Fusion Mode, virtual
                    // `SelfIPv4` lives inside the userspace stack and forwards
                    // incoming traffic to loopback, so `AddrNotAvailable` on
                    // `SelfIPv4` is expected when the loopback listener is
                    // already serving.
                    if !(loopback_active && e.kind() == std::io::ErrorKind::AddrNotAvailable) {
                        last_err = Some(format!("overlay TCP: {}", e.kind()));
                    }
                    continue;
                }
            };
            let udp = listen_udp(ip, bound_port)
                .ok()
                .and_then(|s| crate::transport::UdpHub::from_os(s, true).ok());
            if udp.is_none() {
                self.tcp_only.insert(ip);
            }
            let ctx = self.ctx.clone();
            let assistant = self.assistant.clone();
            let task = self.rt.spawn(async move {
                let admitted = |peer| {
                    inbound_network(
                        peer,
                        Some(ip),
                        false,
                        false,
                        assistant.lock().ok().as_deref(),
                    ) == Some(ASSISTANT_NETWORK)
                };
                loop {
                    tokio::select! {
                        accepted = tcp.accept() => {
                            let Ok((stream, from)) = accepted else {
                                tokio::time::sleep(BIND_RETRY).await;
                                continue;
                            };
                            let peer_ip = from.ip().to_canonical();
                            if !admitted(peer_ip) {
                                continue;
                            }
                            let _ = stream.set_nodelay(true);
                            tokio::spawn(session::serve(
                                ctx.clone(),
                                stream,
                                Source {
                                    network: ASSISTANT_NETWORK,
                                    ip: peer_ip,
                                },
                            ));
                        }
                        Some((link, from)) = async {
                            match &udp {
                                Some(hub) => hub.accept().await,
                                None => std::future::pending().await,
                            }
                        } => {
                            let peer_ip = from.ip().to_canonical();
                            if !admitted(peer_ip) {
                                continue;
                            }
                            tokio::spawn(session::serve_link(
                                ctx.clone(),
                                link,
                                Source {
                                    network: ASSISTANT_NETWORK,
                                    ip: peer_ip,
                                },
                            ));
                        }
                    }
                }
            });
            self.assistant_overlay.push((ip, bound_port, task));
        }
        self.assistant_overlay_port = self.assistant_overlay.first().map(|(_, p, _)| *p);
        self.assistant_inbound_error = last_err;
    }

    /// Starts or stops accepting loopback connections on `127.0.0.1` (preferring
    /// `47310`, falling back to an OS-allocated free port when occupied, both
    /// TCP and UDP `UdpHub` QUIC-BBR + KCP-Turbo): active while an official
    /// EasyTier core or EasyTier MyGo Assistant loopback forwarding
    /// (`inbound_loopback`) is enabled and the wildcard listener is off.
    /// Side effects: binds or closes `127.0.0.1:<actual_port>`.
    fn accept_local(&mut self) {
        let assistant_lo = self
            .assistant
            .lock()
            .is_ok_and(|a| a.active() && a.inbound_loopback);
        let external = self.stored.easytier.is_some() && !self.is_suspended();
        let want = self.ctx.access.serve() != crate::access::Serve::None
            && (external || assistant_lo)
            && self.by_address.is_none();
        if !want {
            self.local_error = None;
            self.tcp_only.remove(&IpAddr::V4(Ipv4Addr::LOCALHOST));
        }
        if want == self.local.is_some() && (!want || self.local_external == external) {
            return;
        }
        if let Some(task) = self.local.take() {
            task.abort();
            let _ = self.rt.block_on(task);
            self.local_port = None;
            return;
        }
        let handle = self.rt.handle().clone();
        let _rt = handle.enter();
        let (listener, actual_port) = match listen_dynamic_tcp(
            IpAddr::V4(Ipv4Addr::LOCALHOST),
            self.assistant_overlay_port.unwrap_or(KYOKAI_PORT),
        ) {
            Ok(bound) => bound,
            Err(e) => {
                self.local_error = Some(format!("port {KYOKAI_PORT}: {e}"));
                return;
            }
        };
        self.serve_local(listener, actual_port);
    }

    /// Install a reserved loopback listener and record its actual UDP capability.
    fn serve_local(&mut self, listener: tokio::net::TcpListener, actual_port: u16) {
        if let Some(old) = self.local.take() {
            old.abort();
        }
        // Also bind loopback UDP on actual_port so Assistant userspace/loopback
        // forwarding carries full QUIC-BBR and KCP-Turbo sessions.
        let udp_lo = listen_udp(IpAddr::V4(Ipv4Addr::LOCALHOST), actual_port)
            .ok()
            .and_then(|s| crate::transport::UdpHub::from_os(s, true).ok());
        let ip = IpAddr::V4(Ipv4Addr::LOCALHOST);
        self.tcp_only.remove(&ip);
        if udp_lo.is_none() {
            self.tcp_only.insert(ip);
        }
        self.local_port = Some(actual_port);
        self.local_error = None;
        let ctx = self.ctx.clone();
        let assistant = self.assistant.clone();
        let has_external = self.stored.easytier.is_some() && !self.is_suspended();
        self.local_external = has_external;
        self.local = Some(self.rt.spawn(async move {
            let classify = |peer| {
                inbound_network(
                    peer,
                    Some(ip),
                    false,
                    has_external,
                    assistant.lock().ok().as_deref(),
                )
            };
            loop {
                tokio::select! {
                    accepted = listener.accept() => {
                        let Ok((stream, from)) = accepted else {
                            tokio::time::sleep(BIND_RETRY).await;
                            continue;
                        };
                        let _ = stream.set_nodelay(true);
                        let Some(network) = classify(from.ip()) else { continue };
                        let source = Source {
                            network,
                            ip: from.ip().to_canonical(),
                        };
                        tokio::spawn(session::serve(ctx.clone(), stream, source));
                    }
                    Some((link, from)) = async {
                        match &udp_lo {
                            Some(hub) => hub.accept().await,
                            None => std::future::pending().await,
                        }
                    } => {
                        let Some(network) = classify(from.ip()) else { continue };
                        let source = Source {
                            network,
                            ip: from.ip().to_canonical(),
                        };
                        tokio::spawn(session::serve_link(ctx.clone(), link, source));
                    }
                }
            }
        }));
    }

    /// Accepting by address as the status shows it: the setting, any
    /// user-configured external announced address, the clean endpoints
    /// advertised to authenticated peers, and whether it listens.
    pub fn by_address_status(&self) -> Value {
        let by = self.ctx.access.by_address();
        let endpoints = self.ctx.access.advertised_direct_endpoints();
        json!({
            "on": by.on,
            "ranges": by.ranges,
            "announced": by.announced,
            "endpoints": endpoints,
            "port": if by.on && self.by_address.is_some() {
                self.by_address_port
            } else {
                None
            },
            "error": self.by_address_error,
        })
    }

    /// The runtime's handle, for work that must not hold the core's lock
    /// (identifying the device at an address).
    pub fn handle(&self) -> tokio::runtime::Handle {
        self.rt.handle().clone()
    }
}

impl Drop for Network {
    fn drop(&mut self) {
        for task in [
            self.by_address.take(),
            self.local.take(),
            self.refresher.take(),
        ]
        .into_iter()
        .flatten()
        {
            task.abort();
        }
        for (_, _, task) in self.assistant_overlay.drain(..) {
            task.abort();
        }
        let all: Vec<String> = self
            .nodes
            .lock()
            .map(|n| n.iter().map(|n| n.id.clone()).collect())
            .unwrap_or_default();
        self.stop_nodes(&all);
    }
}

/// A node's latest view of its network as the status may show it at `now`:
/// None when there is none, the node did not answer, or it is older than
/// SEEN_STALE.
fn current(seen: Option<&Reading>, now: Instant) -> Option<Seen> {
    match seen {
        Some((at, Some(s))) if now.saturating_duration_since(*at) <= SEEN_STALE => Some(s.clone()),
        _ => None,
    }
}

/// Cached EasyTier underlay telemetry per `(network_number, peer_ipv4)` for
/// non-blocking diagnostic sampling from running sessions (`underlay_sample`).
#[derive(Clone)]
struct CachedUnderlay {
    at: Instant,
    next_hop: u32,
    direct: bool,
    switches: u32,
    sample: crate::diag::UnderlaySample,
}

static UNDERLAY_CACHE: std::sync::LazyLock<
    Mutex<std::collections::HashMap<(u64, Ipv4Addr), CachedUnderlay>>,
> = std::sync::LazyLock::new(Mutex::default);

/// Updates `UNDERLAY_CACHE` from a freshly refreshed EasyTier `Seen` snapshot.
fn update_underlay_cache(network: u64, seen: &Seen) {
    let Ok(mut cache) = UNDERLAY_CACHE.lock() else {
        return;
    };
    let now = Instant::now();
    for p in &seen.peers {
        let Some(ip) = p.ip else {
            continue;
        };
        let key = (network, ip);
        let switches = match cache.get(&key) {
            Some(prev)
                if prev.direct != p.direct
                    || (prev.next_hop != 0 && prev.next_hop != p.next_hop) =>
            {
                prev.switches.saturating_add(1)
            }
            Some(prev) => prev.switches,
            None => 0,
        };
        cache.insert(
            key,
            CachedUnderlay {
                at: now,
                next_hop: p.next_hop,
                direct: p.direct,
                switches,
                sample: crate::diag::UnderlaySample {
                    direct: p.direct,
                    tunnel: p.tunnel.clone(),
                    latency_ms: p.latency.max(0) as u32,
                    loss_pct: p.loss_rate,
                    fec_active: p.fec_active,
                    fec_recovered: p.fec_recovered,
                    fec_repair_bytes: p.fec_repair_bytes,
                    tx_bytes: p.tx_bytes,
                    rx_bytes: p.rx_bytes,
                    path_switches: switches,
                    sample_age_ms: 0,
                    shared_conn: p.shared_conn,
                },
            },
        );
    }
}

/// Returns the latest EasyTier (or direct-IP) underlay telemetry for `path`
/// without blocking on async node snapshots.
pub fn underlay_sample(path: Option<Source>) -> crate::diag::UnderlaySample {
    let Some(src) = path else {
        return crate::diag::UnderlaySample::default();
    };
    if src.network == 0 {
        return crate::diag::UnderlaySample {
            direct: true,
            tunnel: "direct-ip".into(),
            ..Default::default()
        };
    }
    if src.network == ASSISTANT_NETWORK {
        return crate::diag::UnderlaySample {
            direct: true,
            tunnel: "assistant".into(),
            ..Default::default()
        };
    }
    let IpAddr::V4(ip) = src.ip else {
        return crate::diag::UnderlaySample::default();
    };
    if let Ok(cache) = UNDERLAY_CACHE.lock()
        && let Some(entry) = cache.get(&(src.network, ip))
    {
        let mut s = entry.sample.clone();
        s.sample_age_ms = entry.at.elapsed().as_millis().min(u128::from(u32::MAX)) as u32;
        return s;
    }
    crate::diag::UnderlaySample::default()
}

/// Reads every running node's view of its network again, all at once, every
/// SEEN_EVERY, so that the status never waits for a node (an official
/// core's view starts an `easytier-cli` process). Beside each reading of
/// an embedded node, which of its relayed peers are on this device's LAN
/// (`mark_lan`).
/// Side effects: writes each node's `seen` and `lan`; starts LAN looks;
/// runs until aborted.
async fn refresh_seen(nodes: Nodes) {
    loop {
        let reading: Vec<_> = nodes
            .lock()
            .map(|n| {
                n.iter()
                    .filter_map(|n| {
                        Some((
                            network_number(&n.id),
                            n.node.clone()?,
                            n.seen.clone(),
                            n.lan.clone(),
                        ))
                    })
                    .collect()
            })
            .unwrap_or_default();
        let mut all = tokio::task::JoinSet::new();
        for (net_no, node, slot, lan) in reading {
            all.spawn(async move {
                let mut seen = tokio::time::timeout(SEEN_TIMEOUT, node.seen())
                    .await
                    .ok()
                    .flatten();
                if let (Core::Native(n), Some(s)) = (&node, seen.as_mut()) {
                    mark_lan(n, s, &lan);
                }
                if let Some(s) = &seen {
                    update_underlay_cache(net_no, s);
                }
                if let Ok(mut s) = slot.lock() {
                    *s = Some((Instant::now(), seen));
                }
            });
        }
        all.join_all().await;
        tokio::time::sleep(SEEN_EVERY).await;
    }
}

/// Marks the relayed peers of `seen` that the latest look found on this
/// device's LAN, and starts a look (`look_lan`) at each relayed peer not
/// looked at in LAN_AGAIN; a peer keeps what its last look found while the
/// next one runs. Direct peers are never looked at.
/// Side effects: forgets the peers no longer relayed; spawns the looks.
fn mark_lan(node: &Arc<NativeCoreInstance>, seen: &mut Seen, lan: &Lan) {
    let Ok(mut known) = lan.lock() else {
        return;
    };
    known.retain(|id, _| seen.peers.iter().any(|p| p.id == *id && !p.direct));
    let now = Instant::now();
    for p in seen.peers.iter_mut().filter(|p| !p.direct) {
        let (at, on) = known.entry(p.id).or_insert((now, false));
        if *at == now || now.saturating_duration_since(*at) >= LAN_AGAIN {
            *at = now;
            tokio::spawn(look_lan(node.clone(), p.id, lan.clone()));
        }
        p.lan = *on;
    }
}

/// Looks whether a peer is on this device's LAN: asks it for its interface
/// addresses, as EasyTier's direct connector does before it dials (its
/// `GetIpList`, which every node answers, direct connections on or not),
/// and compares them with this device's own subnets (`on_lan`). A peer
/// that does not answer within LAN_TIMEOUT is not on it.
/// Side effects: stores what it found in `lan`, unless the peer was
/// forgotten meanwhile.
async fn look_lan(node: Arc<NativeCoreInstance>, peer: u32, lan: Lan) {
    use easytier::proto::peer_rpc::{
        DirectConnectorRpc, DirectConnectorRpcClientFactory, GetIpListRequest,
    };
    use easytier::proto::rpc_types::controller::BaseController;
    let pm = node.peer_manager();
    let rpc = pm
        .get_peer_rpc_mgr()
        .rpc_client()
        .scoped_client::<DirectConnectorRpcClientFactory<BaseController>>(
            pm.my_peer_id(),
            peer,
            pm.network_name().to_owned(),
        );
    let theirs: Vec<Ipv4Addr> = match tokio::time::timeout(
        LAN_TIMEOUT,
        rpc.get_ip_list(BaseController::default(), GetIpListRequest {}),
    )
    .await
    {
        Ok(Ok(list)) => list
            .interface_ipv4s
            .into_iter()
            .map(Ipv4Addr::from)
            .collect(),
        _ => Vec::new(),
    };
    let virtual_net = node
        .node_snapshot()
        .await
        .ipv4_addr
        .map(|a| (a.address(), a.network_length()));
    let ours = tokio::task::spawn_blocking(local_subnets)
        .await
        .unwrap_or_default();
    let on = on_lan(&theirs, &ours, virtual_net);
    if let Ok(mut known) = lan.lock()
        && let Some(entry) = known.get_mut(&peer)
    {
        entry.1 = on;
    }
}

/// This device's own non-loopback interface IP addresses (IPv4 and IPv6),
/// used on the controller side so a device never adds its own IP as an
/// `"auto"` route for a peer.
pub(crate) fn local_non_loopback_ips() -> HashSet<IpAddr> {
    use network_interface::{Addr, NetworkInterface, NetworkInterfaceConfig};
    NetworkInterface::show()
        .unwrap_or_default()
        .into_iter()
        .filter(|i| !i.internal)
        .flat_map(|i| i.addr)
        .filter_map(|a| {
            let ip = match a {
                Addr::V4(v4) => IpAddr::V4(v4.ip),
                Addr::V6(v6) => IpAddr::V6(v6.ip),
            }
            .to_canonical();
            (!ip.is_loopback() && !ip.is_unspecified()).then_some(ip)
        })
        .collect()
}

/// This device's own IPv4 addresses with their netmasks, loopback and
/// other internal interfaces left out (none when they cannot be read).
fn local_subnets() -> Vec<(Ipv4Addr, Ipv4Addr)> {
    use network_interface::{Addr, NetworkInterface, NetworkInterfaceConfig};
    NetworkInterface::show()
        .unwrap_or_default()
        .into_iter()
        .filter(|i| !i.internal)
        .flat_map(|i| i.addr)
        .filter_map(|a| match a {
            Addr::V4(v4) => Some((v4.ip, v4.netmask?)),
            Addr::V6(_) => None,
        })
        .collect()
}

/// Whether a peer is on this device's LAN: one of its interface addresses
/// (`theirs`) lies in one of this device's private IPv4 subnets (`ours`,
/// address and netmask) and is not this device's own address.
/// Inputs: `virtual_net`, EasyTier's virtual subnet (an address and its
/// prefix length), whose addresses never count, on either side.
/// Notes: loopback, link-local and shared (CGNAT, Tailscale's 100.64/10)
/// addresses never count, nor a subnet wider than /8. Two places that use
/// the same private subnet look alike from here.
fn on_lan(
    theirs: &[Ipv4Addr],
    ours: &[(Ipv4Addr, Ipv4Addr)],
    virtual_net: Option<(Ipv4Addr, u8)>,
) -> bool {
    let within =
        |ip: Ipv4Addr, net: Ipv4Addr, mask: u32| u32::from(ip) & mask == u32::from(net) & mask;
    let counts = |ip: &Ipv4Addr| {
        let virtual_one = virtual_net.is_some_and(|(net, len)| {
            let mask = u32::MAX
                .checked_shl(32 - u32::from(len.min(32)))
                .unwrap_or(0);
            within(*ip, net, mask)
        });
        !ip.is_loopback()
            && !ip.is_link_local()
            && !ip.is_unspecified()
            && u32::from(*ip) & 0xffc0_0000 != 0x6440_0000
            && !virtual_one
    };
    ours.iter()
        .filter(|(ip, mask)| ip.is_private() && counts(ip) && u32::from(*mask).leading_ones() >= 8)
        .any(|(ip, mask)| {
            theirs
                .iter()
                .filter(|t| counts(t) && *t != ip)
                .any(|t| within(*t, *ip, u32::from(*mask)))
        })
}

/// The embedded nodes serving sessions, by the number their sessions are
/// counted under (`Source::network`): where a session that fell silent
/// finds the node whose direct link to drop (`drop_direct`).
static SERVING: Mutex<Vec<(u64, std::sync::Weak<NativeCoreInstance>)>> = Mutex::new(Vec::new());

/// When this device last dropped its direct links to a peer, by node and
/// address: at most once in DROP_AGAIN, so a path that keeps failing is not
/// fought over with EasyTier's own connector.
static DROPPED: Mutex<Vec<(usize, Ipv4Addr, std::time::Instant)>> = Mutex::new(Vec::new());

/// How long after dropping a peer's direct links they are not dropped again.
const DROP_AGAIN: Duration = Duration::from_secs(30);

/// Closes this device's direct links to the peer a silent session runs to
/// (doc/en-us/networking.md, "Switching paths"): EasyTier then carries it
/// through the server's relay at once, instead of after the 5 lost pings
/// (about 10 seconds) it waits for, and its connector brings the direct
/// link back by itself once it works. Only on Kyokai Network (an official
/// core is left to itself), at most once in DROP_AGAIN per peer.
/// Inputs: `network`, the node's number; `ip`, the peer's virtual address.
/// Side effects: spawns the closing on the runtime.
pub fn drop_direct(network: u64, ip: IpAddr) {
    let IpAddr::V4(ip) = ip else {
        return;
    };
    let node = SERVING.lock().ok().and_then(|s| {
        s.iter()
            .find(|(n, _)| *n == network)
            .and_then(|(_, w)| w.upgrade())
    });
    if let Some(node) = node {
        drop_links(node, ip);
    }
}

/// Closes `node`'s direct links to the peer at `ip` (`drop_direct`), unless
/// it did so less than DROP_AGAIN ago.
/// Side effects: spawns the closing on the runtime.
fn drop_links(node: Arc<NativeCoreInstance>, ip: Ipv4Addr) {
    let key = Arc::as_ptr(&node) as usize;
    if let Ok(mut d) = DROPPED.lock() {
        let now = std::time::Instant::now();
        d.retain(|(_, _, at)| now.duration_since(*at) < DROP_AGAIN);
        if d.iter().any(|(n, a, _)| *n == key && *a == ip) {
            return;
        }
        d.push((key, ip, now));
    }
    tokio::spawn(async move {
        if close_direct(&node, ip).await > 0 {
            log::info!("network: no control round trip, dropped the direct link for the relay");
        } else if let Ok(mut d) = DROPPED.lock() {
            // No direct link existed. Do not use up the cooldown on a relay
            // and leave a new direct link unprotected for 30 seconds.
            d.retain(|(n, a, _)| *n != key || *a != ip);
        }
    });
}

/// Closes `node`'s direct links to the peer at `ip` now.
/// Returns: how many it closed (0 when it has none, or no such peer).
pub(crate) async fn close_direct(node: &NativeCoreInstance, ip: Ipv4Addr) -> usize {
    let Some(peer) = node
        .route_snapshots()
        .await
        .into_iter()
        .find(|r| r.ipv4_addr.and_then(|a| a.address).map(Ipv4Addr::from) == Some(ip))
        .map(|r| r.peer_id)
    else {
        return 0;
    };
    let conns: Vec<_> = node
        .peer_snapshots()
        .await
        .into_iter()
        .filter(|p| p.peer_id == peer)
        .flat_map(|p| p.directly_connected_conns)
        .collect();
    for c in &conns {
        let _ = node.peer_manager().close_peer_conn(peer, c).await;
    }
    conns.len()
}

/// Starts a network's node, then accepts sessions on its data plane,
/// counted for the login limits under `network`.
/// Side effects: records why the node could not start in `failed`.
async fn serve_node(
    node: Arc<NativeCoreInstance>,
    ctx: Arc<Ctx>,
    network: u64,
    host_port: u16,
    failed: Arc<Mutex<Option<String>>>,
) {
    if let Ok(mut s) = SERVING.lock() {
        s.retain(|(n, w)| *n != network && w.strong_count() > 0);
        s.push((network, Arc::downgrade(&node)));
    }
    if let Err(e) = node.start().await {
        if let Ok(mut f) = failed.lock() {
            *f = Some(format!("{e:#}"));
        }
        return;
    }
    let alt_port = (host_port != 0 && host_port != KYOKAI_PORT).then_some(host_port);
    // The data plane binds only once the node has its virtual address, and
    // a listener stays on the address it bound: when DHCP gives the node
    // another one, bind again.
    loop {
        if ctx.access.serve() == crate::access::Serve::None {
            tokio::time::sleep(BIND_RETRY).await;
            continue;
        }
        let Some(address) = node.node_snapshot().await.ipv4_addr else {
            tokio::time::sleep(BIND_RETRY).await;
            continue;
        };
        let mut listener = match node.data_plane_tcp_bind(KYOKAI_PORT, DIAL_TIMEOUT).await {
            Ok(l) => l,
            Err(_) => {
                tokio::time::sleep(BIND_RETRY).await;
                continue;
            }
        };
        let mut alt_listener = match alt_port {
            Some(p) => node.data_plane_tcp_bind(p, DIAL_TIMEOUT).await.ok(),
            None => None,
        };
        // Also bind the data-plane UDP port 47310 (and dynamic host_port if
        // different) for native QUIC (BBR + multi-stream + datagrams) and
        // KCP-Turbo sessions over EasyTier.
        let udp_hub = match node.data_plane_udp_bind(KYOKAI_PORT, DIAL_TIMEOUT).await {
            Ok(sock) => crate::transport::UdpHub::from_dataplane(sock, true).ok(),
            Err(_) => None,
        };
        let alt_udp_hub = match alt_port {
            Some(p) => node
                .data_plane_udp_bind(p, DIAL_TIMEOUT)
                .await
                .ok()
                .and_then(|sock| crate::transport::UdpHub::from_dataplane(sock, true).ok()),
            None => None,
        };
        let mut check = tokio::time::interval(BIND_RETRY);
        loop {
            if ctx.access.serve() == crate::access::Serve::None {
                break;
            }
            tokio::select! {
                accepted = listener.accept() => match accepted {
                    Ok((stream, from)) => {
                        if ctx.access.serve() == crate::access::Serve::None { break; }
                        tokio::spawn(session::serve(ctx.clone(), stream, Source { network, ip: from.ip() }));
                    }
                    Err(_) => break,
                },
                accepted = async {
                    match alt_listener.as_mut() {
                        Some(l) => l.accept().await,
                        None => std::future::pending().await,
                    }
                } => match accepted {
                    Ok((stream, from)) => {
                        if ctx.access.serve() == crate::access::Serve::None { break; }
                        tokio::spawn(session::serve(ctx.clone(), stream, Source { network, ip: from.ip() }));
                    }
                    Err(_) => break,
                },
                Some((link, from)) = async {
                    match &udp_hub {
                        Some(hub) => hub.accept().await,
                        None => std::future::pending().await,
                    }
                } => {
                    if ctx.access.serve() == crate::access::Serve::None { break; }
                    tokio::spawn(session::serve_link(ctx.clone(), link, Source { network, ip: from.ip() }));
                }
                Some((link, from)) = async {
                    match &alt_udp_hub {
                        Some(hub) => hub.accept().await,
                        None => std::future::pending().await,
                    }
                } => {
                    if ctx.access.serve() == crate::access::Serve::None { break; }
                    tokio::spawn(session::serve_link(ctx.clone(), link, Source { network, ip: from.ip() }));
                }
                _ = check.tick() => {
                    if node.node_snapshot().await.ipv4_addr != Some(address) {
                        break;
                    }
                }
            }
        }
    }
}

/// Starts a network's official core, then watches it: a core that
/// stops leaves the network failed, with why.
/// Side effects: records why the core could not start in `failed`.
async fn serve_external(
    slot: Arc<std::sync::OnceLock<External>>,
    state_dir: PathBuf,
    tag: String,
    p: Profile,
    base: zeroize::Zeroizing<String>,
    failed: Arc<Mutex<Option<String>>>,
) {
    let fail = |why: String| {
        if let Ok(mut f) = failed.lock() {
            *f = Some(why);
        }
    };
    let started = match external::parse(&p.toml) {
        Ok(person) => External::start(&state_dir, &tag, &p.id, &base, &person, &p.secret).await,
        Err(e) => Err(e),
    };
    let core = match started {
        Ok(core) => slot.get_or_init(|| core),
        Err(e) => return fail(e),
    };
    loop {
        tokio::time::sleep(BIND_RETRY).await;
        if !core.alive().await {
            return fail(format!("EasyTier {tag} stopped"));
        }
    }
}

/// The nodes running now (not those that failed to start), and the ids of
/// their networks in the same order.
fn running(nodes: &Nodes) -> (Vec<String>, Vec<Core>) {
    nodes
        .lock()
        .map(|n| {
            n.iter()
                .filter_map(|n| Some((n.id.clone(), n.node.clone()?)))
                .unzip()
        })
        .unwrap_or_default()
}

/// Waits, up to RESTART_WAIT after a node's restart, until some network
/// lists `device_id` again, or a local stop.
async fn await_routes(
    dialer: &Dialer,
    device_id: &str,
    route: &Choice,
    stop: &tokio::sync::Notify,
) {
    let nodes = &dialer.nodes;
    let restarted = nodes
        .lock()
        .ok()
        .and_then(|n| n.iter().filter_map(|n| n.restarted).max());
    let Some(at) = restarted.filter(|at| at.elapsed() < RESTART_WAIT) else {
        return;
    };
    let until = tokio::time::Instant::from_std(at + RESTART_WAIT);
    let builtin = async {
        loop {
            if !candidates(&running(nodes).1, device_id, &dialer.ctx, &dialer.node_ids)
                .await
                .is_empty()
            {
                return;
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    };
    let alternatives = async {
        while dialer.wait_for_builtin(device_id, route) {
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    };
    tokio::select! {
        biased;
        _ = stop.notified() => stop.notify_one(),
        _ = tokio::time::sleep_until(until) => {},
        _ = alternatives => {},
        _ = builtin => {},
    }
}

/// Dials that a network announcing the host did not carry, which is what a
/// one-way route looks like (doc/en-us/networking.md, "One-way routes"):
/// attempts in a row by host and network, and when this dialer last
/// restarted each network's node. Memory only.
#[derive(Default)]
pub struct Stale(Mutex<StaleBook>);

/// What `Stale` keeps.
#[derive(Default)]
struct StaleBook {
    sequence: u64,
    fails: HashMap<(String, String), NetworkFailures>,
    restarted: std::collections::HashMap<String, Instant>,
}

/// Keep only the newest failures needed for the threshold, in attempt order.
#[derive(Default)]
struct NetworkFailures {
    cleared_through: u64,
    attempts: Vec<u64>,
}

impl Stale {
    /// Order attempts before dialing, independently of how long each session lives.
    fn begin(&self) -> u64 {
        let mut b = self.0.lock().unwrap_or_else(|e| e.into_inner());
        b.sequence += 1;
        b.sequence
    }

    /// Counts an attempt to `device_id` that failed although `networks`
    /// announced it, none of them carrying it.
    /// Returns: the first network of them that failed STALE_AFTER times in
    /// a row, its count started over.
    fn record_failures(
        &self,
        device_id: &str,
        attempt: u64,
        networks: &[String],
        allow_restart: bool,
    ) -> Option<String> {
        let mut b = self.0.lock().ok()?;
        let mut found = None;
        for n in networks {
            let fails = b
                .fails
                .entry((device_id.to_owned(), n.clone()))
                .or_default();
            if attempt <= fails.cleared_through || fails.attempts.contains(&attempt) {
                continue;
            }
            fails.attempts.push(attempt);
            fails.attempts.sort_unstable_by(|a, b| b.cmp(a));
            fails.attempts.truncate(STALE_AFTER);
            if allow_restart && fails.attempts.len() == STALE_AFTER && found.is_none() {
                fails.cleared_through = fails.attempts[0];
                fails.attempts.clear();
                found = Some(n.clone());
            }
        }
        found
    }

    /// Count a fully unanswered round.
    #[cfg(test)]
    fn failed(&self, device_id: &str, networks: &[String]) -> Option<String> {
        self.record_failures(device_id, self.begin(), networks, true)
    }

    /// A recovery in a sequential test takes effect immediately.
    #[cfg(test)]
    fn reached(&self, device_id: &str, network: &str) {
        self.recovered(device_id, network, self.begin());
    }

    /// Ignore older completions and keep evidence from attempts after this recovery.
    fn recovered(&self, device_id: &str, network: &str, attempt: u64) {
        if let Ok(mut b) = self.0.lock() {
            let fails = b
                .fails
                .entry((device_id.to_owned(), network.to_owned()))
                .or_default();
            fails.cleared_through = fails.cleared_through.max(attempt);
            fails.attempts.retain(|seq| *seq > attempt);
        }
    }

    /// Whether the dialer may restart `network`'s node by itself now (none
    /// in the last RESTART_AGAIN); if so, counts the restart as made.
    fn may_restart(&self, network: &str, now: Instant) -> bool {
        let Ok(mut b) = self.0.lock() else {
            return false;
        };
        if b.restarted
            .get(network)
            .is_some_and(|at| now.duration_since(*at) < RESTART_AGAIN)
        {
            return false;
        }
        b.restarted.insert(network.to_owned(), now);
        true
    }
}

/// The stored networks: the entry, or the one network an older version kept,
/// moved into it (written, then the old entry removed).
fn load(secrets: &Secrets) -> Stored {
    if let Some(s) = secrets
        .get(SECRET_NAME)
        .and_then(|s| serde_json::from_str::<Stored>(&s).ok())
    {
        return s;
    }
    let Some(old) = secrets
        .get(OLD_SECRET_NAME)
        .and_then(|s| serde_json::from_str::<OldSettings>(&s).ok())
    else {
        return Stored::default();
    };
    let stored = migrate(old);
    if save(secrets, &stored).is_ok() {
        let _ = secrets.remove(OLD_SECRET_NAME);
    }
    stored
}

/// An older version's one network as the first, joined; one with no server
/// or no name (0.2.0 took other devices' addresses then) never joined
/// anything and is left out.
fn migrate(old: OldSettings) -> Stored {
    let profiles = if old.servers.is_empty() || old.name.is_empty() {
        Vec::new()
    } else {
        vec![Profile {
            id: new_id(&[]),
            label: String::new(),
            servers: old.servers,
            name: old.name,
            secret: old.secret,
            joined: true,
            toml: String::new(),
        }]
    };
    Stored {
        direct: old.direct,
        latency_first: false,
        transport: crate::transport::TransportMode::Auto,
        udp_fec: crate::transport::UdpFecMode::Auto,
        profiles,
        easytier: None,
    }
}

/// Writes the networks into the secrets store.
fn save(secrets: &Secrets, stored: &Stored) -> Result<(), String> {
    let text = zeroize::Zeroizing::new(serde_json::to_string(stored).map_err(|e| e.to_string())?);
    secrets.set(SECRET_NAME, &text)
}

/// A new network id: 16 hex digits of a random number, never zero and none
/// of `taken`'s.
fn new_id(taken: &[Profile]) -> String {
    loop {
        let mut b = [0u8; 8];
        let _ = getrandom::fill(&mut b);
        let n = u64::from_le_bytes(b);
        let id = format!("{n:016x}");
        if n != 0 && !taken.iter().any(|p| p.id == id) {
            return id;
        }
    }
}

/// The networks with one added or changed as `u` says: a new one is joined
/// unless it says otherwise; a change keeps what it leaves out, the secret
/// included.
/// Returns: why not, when there would be too many networks, `u` names none,
/// or the result fails `check`.
fn patched(stored: &Stored, u: ProfileUpdate) -> Result<Stored, String> {
    let mut stored = stored.clone();
    let i = match u.id.as_deref() {
        None => {
            if stored.profiles.len() >= MAX_PROFILES {
                return Err(format!("at most {MAX_PROFILES} networks"));
            }
            stored.profiles.push(Profile {
                id: new_id(&stored.profiles),
                label: u.label.unwrap_or_default().trim().to_owned(),
                servers: trimmed(u.servers.unwrap_or_default()),
                name: u.name.unwrap_or_default().trim().to_owned(),
                secret: u.secret.unwrap_or_default(),
                joined: u.joined.unwrap_or(true),
                toml: u.toml.unwrap_or_default(),
            });
            stored.profiles.len() - 1
        }
        Some(id) => {
            let i = stored
                .profiles
                .iter()
                .position(|p| p.id == id)
                .ok_or("no such network")?;
            let p = &mut stored.profiles[i];
            if let Some(label) = u.label {
                p.label = label.trim().to_owned();
            }
            if let Some(servers) = u.servers {
                p.servers = trimmed(servers);
            }
            if let Some(name) = u.name {
                p.name = name.trim().to_owned();
            }
            if let Some(secret) = u.secret {
                p.secret = secret;
            }
            if let Some(joined) = u.joined {
                p.joined = joined;
            }
            if let Some(toml) = u.toml {
                p.toml = toml;
            }
            i
        }
    };
    check(&stored, i)?;
    Ok(stored)
}

/// Server URLs as typed, trimmed.
fn trimmed(servers: Vec<String>) -> Vec<String> {
    servers.iter().map(|s| s.trim().to_owned()).collect()
}

/// Checks the network at `i` of `stored`: its settings, and that it is not
/// joined twice (another joined network with its name and secret is the
/// same network).
fn check(stored: &Stored, i: usize) -> Result<(), String> {
    let p = &stored.profiles[i];
    validate(p)?;
    let doc = external::parse(&p.toml)?;
    if stored.easytier.is_none() && !external::keys(&doc).is_empty() {
        return Err("EasyTier's own options need the official EasyTier core".into());
    }
    let owned = external::owned_in(&doc);
    if !owned.is_empty() {
        return Err(format!("Kyokai sets these itself: {}", owned.join(", ")));
    }
    if p.joined
        && let Some(other) = stored
            .profiles
            .iter()
            .find(|o| o.id != p.id && o.joined && (&o.name, &o.secret) == (&p.name, &p.secret))
    {
        return Err(format!(
            "this network is joined already, as {}",
            other.shown()
        ));
    }
    Ok(())
}

/// All networks' status together, as an older GUI, Home and the viewer
/// read it, with each network's under `networks`: online when any is,
/// connecting when any is, an error when every joined one failed, off when
/// none is joined; the address, NAT and port of the first online one; each
/// device once, by its best path (direct first, then the lowest latency).
fn aggregate(networks: Vec<Value>) -> Value {
    let state = |s: &str| networks.iter().find(|n| n["state"] == s);
    let mut all = match (state("online"), state("connecting"), state("error")) {
        (Some(n), _, _) => json!({
            "state": "online",
            "address": n["address"],
            "nat": n["nat"],
            "listen_port": n["listen_port"],
        }),
        (None, Some(_), _) => json!({"state": "connecting"}),
        (None, None, Some(n)) => json!({"state": "error", "error": n["error"]}),
        (None, None, None) => json!({"state": "off"}),
    };
    let mut devices: Vec<Value> = Vec::new();
    for d in networks
        .iter()
        .filter_map(|n| n["devices"].as_array())
        .flatten()
    {
        let rank = |d: &Value| {
            (
                d["path"] != "direct",
                d["latency_ms"].as_i64().unwrap_or(i64::MAX),
            )
        };
        match devices
            .iter_mut()
            .find(|o| o["device_id"] == d["device_id"])
        {
            Some(o) if rank(d) < rank(o) => *o = d.clone(),
            Some(_) => {}
            None => devices.push(d.clone()),
        }
    }
    all["devices"] = json!(devices);
    all["networks"] = json!(networks);
    all
}

/// Which routes a session to a host may take (doc/en-us/networking.md,
/// "Routes").
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Choice {
    /// The best now: manual addresses, EasyTier MyGo Assistant endpoints, and
    /// Kyokai's own built-in EasyTier networks, ranked again at every connect
    /// and resume (`rank_routes`).
    Auto,
    /// EasyTier MyGo App Network Assistant endpoints only.
    Assistant,
    /// Kyokai's own built-in EasyTier networks (gracefully falling back to
    /// EasyTier MyGo's EasyTier endpoints if all built-in candidates are absent
    /// because at least one joined built-in profile is paused/delegated to
    /// Assistant).
    KyokaiNetwork,
    /// Legacy combined `"network"` choice kept for backward compatibility:
    /// maps to [`Choice::KyokaiNetwork`] when built-in nodes exist, or falls
    /// back to [`Choice::Assistant`] when zero built-in nodes are active.
    Network,
    /// One address alone: chosen by hand, or typed in the connect form.
    Address(String),
}

impl Choice {
    /// The route a known host's `prefer` names (empty: Auto).
    pub fn from_prefer(prefer: &str) -> Choice {
        match prefer {
            "" => Choice::Auto,
            crate::access::PREFER_ASSISTANT => Choice::Assistant,
            crate::access::PREFER_KYOKAI => Choice::KyokaiNetwork,
            crate::access::PREFER_NETWORK => Choice::Network,
            a => Choice::Address(a.to_owned()),
        }
    }

    /// The route a request asks for: an address typed for this connection,
    /// else the route named (`auto`, `assistant`, `kyokai`, `network`, or an
    /// address), else the one chosen for the host (Auto when none).
    pub fn ask(ctx: &Ctx, device_id: &str, address: Option<&str>, route: Option<&str>) -> Choice {
        match (address.map(str::trim), route.map(str::trim)) {
            (Some(a), _) if !a.is_empty() => {
                Choice::Address(normalize_address(a).unwrap_or_else(|_| a.to_owned()))
            }
            (_, Some("auto")) => Choice::Auto,
            (_, Some(r)) if !r.is_empty() => match r {
                crate::access::PREFER_ASSISTANT
                | crate::access::PREFER_KYOKAI
                | crate::access::PREFER_NETWORK => Choice::from_prefer(r),
                _ => Choice::Address(normalize_address(r).unwrap_or_else(|_| r.to_owned())),
            },
            _ => ctx
                .access
                .known(device_id)
                .map_or(Choice::Auto, |h| Choice::from_prefer(&h.prefer)),
        }
    }
}

/// How long a look at one route may take.
const PROBE_WAIT: Duration = Duration::from_secs(3);
/// Most route/endpoint probes kept in flight at once inside [`Dialer::probe`].
const MAX_PROBE_CONCURRENCY: usize = 8;
/// Limit background probes across overlapping refresh, migration and discovery jobs.
static PROBE_SLOTS: tokio::sync::Semaphore = tokio::sync::Semaphore::const_new(16);

/// Acquire a per-device slot before the process-wide slot so a slow host cannot
/// consume the entire shared budget. Weak references expire with the last job.
async fn probe_slots(
    device: &str,
) -> (
    tokio::sync::OwnedSemaphorePermit,
    tokio::sync::SemaphorePermit<'static>,
) {
    type Limits = HashMap<String, std::sync::Weak<tokio::sync::Semaphore>>;
    static DEVICES: std::sync::LazyLock<Mutex<Limits>> = std::sync::LazyLock::new(Mutex::default);
    let slots = {
        let mut devices = DEVICES.lock().unwrap_or_else(|e| e.into_inner());
        devices.retain(|_, v| v.strong_count() > 0);
        let entry = devices.entry(device.to_owned()).or_default();
        entry.upgrade().unwrap_or_else(|| {
            let slots = Arc::new(tokio::sync::Semaphore::new(MAX_PROBE_CONCURRENCY));
            *entry = Arc::downgrade(&slots);
            slots
        })
    };
    let local = slots.acquire_owned().await.expect("device slots stay open");
    let global = PROBE_SLOTS.acquire().await.expect("probe slots stay open");
    (local, global)
}
/// How long the next route waits for the one before it to answer before it
/// is dialed too (happy eyeballs).
const STAGGER: Duration = Duration::from_millis(300);
/// The bitrate below which a route that also reached less than half of the
/// best route's is ranked as slow, in kbit/s.
const SLOW_KBPS: u32 = 8_000;
/// Failed dials in a row after which a route is tried last.
const FAILING: u8 = 2;

/// A moving average weighing the new sample a quarter; 0 means no sample.
fn moving_average(old: u32, new: u32) -> u32 {
    match (old, new) {
        (_, 0) => old,
        (0, _) => new,
        _ => ((u64::from(old) * 3 + u64::from(new)) / 4) as u32,
    }
}

/// Address, resolver/proxy and discovery network identify one route independently.
pub(crate) type AssistantEndpointKey = (String, Option<SocketAddr>, String);

/// Cached `47310` handshake probe result and consecutive dial health for one
/// Assistant endpoint of a peer.
#[derive(Clone, Debug, Default)]
pub(crate) struct AssistantEndpointHealth {
    /// Latest `47310` probe (`ok`, `unreachable`, `other-device`,
    /// `incompatible`, or `broken`).
    pub probe: Option<Probe>,
    /// Consecutive dial failures against this Assistant endpoint (reset to 0
    /// on any connected session over it).
    pub fails: u8,
    /// Moving average bitrate (kbit/s) seen by sessions over this endpoint.
    pub kbps: u32,
}

#[derive(Default)]
struct ProbesBook {
    sequence: u64,
    latest: HashMap<String, ProbeBatch>,
    manual: HashMap<String, Vec<Probe>>,
    assistant: HashMap<String, HashMap<AssistantEndpointKey, AssistantEndpointHealth>>,
}

/// Only a full batch that is still current can count toward migration.
#[derive(PartialEq)]
enum ProbeBatch {
    Pending(u64),
    Published(u64),
}

/// Samples read together from a single completed migration check.
struct MigrationSamples {
    manual: Vec<Probe>,
    discovered: Vec<(u32, bool)>,
}

/// A route's standing when Auto ranks them.
#[derive(Clone, Debug, PartialEq)]
pub struct Standing {
    /// The address, or empty for the Kyokai network.
    pub address: String,
    /// Its round trip now (None: unknown, or it did not answer).
    pub rtt_ms: Option<u32>,
    /// Whether it answers now: the network announces the device, an
    /// address answered as the device (or was not looked at yet).
    pub reachable: bool,
    /// The network's path is direct (an address counts as direct).
    pub direct: bool,
    /// What earlier sessions remember of it.
    pub kbps: u32,
    pub fails: u8,
}

/// Ranks the routes Auto tries, best first: those that answer, then those
/// that did not failing FAILING times in a row, then those not remembered
/// slow (below SLOW_KBPS and below half of the best route's bitrate), by
/// round trip (unknown last), direct before relayed.
pub fn rank_routes(mut routes: Vec<Standing>) -> Vec<Standing> {
    let best = routes.iter().map(|r| r.kbps).max().unwrap_or(0);
    let slow = |r: &Standing| r.kbps != 0 && r.kbps < SLOW_KBPS && r.kbps < best / 2;
    routes.sort_by_key(|r| {
        (
            !r.reachable,
            r.fails >= FAILING,
            slow(r),
            r.rtt_ms.unwrap_or(u32::MAX),
            !r.direct,
        )
    });
    routes
}

/// What a look at one of a host's addresses found (memory only).
#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Probe {
    pub address: String,
    /// The TCP handshake's round trip, when it answered.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub rtt_ms: Option<u32>,
    /// `ok`, `unreachable`, `other-device` (another device answers there),
    /// `incompatible` or `broken` (not a Kyokai device).
    pub state: &'static str,
    /// Unix milliseconds.
    pub at: u64,
}

/// The latest looks at known hosts' manual addresses and Assistant endpoints,
/// by Device ID: what Home shows and Auto ranks by.
#[derive(Default)]
pub struct Probes(Mutex<ProbesBook>);

impl Probes {
    /// The latest looks at a host's saved manual addresses.
    pub fn of(&self, device_id: &str) -> Vec<Probe> {
        self.0
            .lock()
            .ok()
            .and_then(|b| b.manual.get(device_id).cloned())
            .unwrap_or_default()
    }

    /// Fence older samples when routing changes, including a disconnect with no peers.
    fn invalidate(&self) {
        if let Ok(mut b) = self.0.lock() {
            b.latest.clear();
        }
    }

    /// Allocate an ordered batch ID before starting any asynchronous lookups.
    fn begin(&self, device_id: &str) -> u64 {
        let mut b = self.0.lock().unwrap_or_else(|e| e.into_inner());
        b.sequence = b.sequence.wrapping_add(1);
        let generation = b.sequence;
        b.latest
            .insert(device_id.to_owned(), ProbeBatch::Pending(generation));
        generation
    }

    /// Returns cached probe + failure + throughput health for one Assistant
    /// endpoint of `device_id`.
    pub(crate) fn assistant_health(
        &self,
        device_id: &str,
        address: &str,
        socks5: Option<SocketAddr>,
        scope: &str,
    ) -> AssistantEndpointHealth {
        self.0
            .lock()
            .ok()
            .and_then(|b| {
                b.assistant.get(device_id).and_then(|m| {
                    m.get(&(address.to_owned(), socks5, scope.to_owned()))
                        .cloned()
                })
            })
            .unwrap_or_default()
    }

    /// Records fresh `47310` probe results for Assistant endpoints of
    /// `device_id`, preserving consecutive dial failure counts and throughput
    /// history. When `prune` is true, drops endpoints no longer present.
    fn publish(
        &self,
        device_id: &str,
        generation: u64,
        manual: Option<Vec<Probe>>,
        results: Vec<(AssistantEndpointKey, Probe)>,
        prune: bool,
    ) {
        let Ok(mut b) = self.0.lock() else {
            return;
        };
        if b.latest.get(device_id) != Some(&ProbeBatch::Pending(generation)) {
            return;
        }
        if manual.is_some() && prune {
            b.latest
                .insert(device_id.to_owned(), ProbeBatch::Published(generation));
        } else {
            b.latest.remove(device_id);
        }
        if let Some(probes) = manual {
            b.manual.insert(device_id.to_owned(), probes);
        }
        if prune && results.is_empty() {
            b.assistant.remove(device_id);
            return;
        }
        let per_dev = b.assistant.entry(device_id.to_owned()).or_default();
        let active: HashSet<AssistantEndpointKey> =
            results.iter().map(|(k, _)| k.clone()).collect();
        for (key, probe) in results {
            per_dev.entry(key).or_default().probe = Some(probe);
        }
        if prune {
            per_dev.retain(|k, _| active.contains(k));
        }
    }

    /// Notes a failed dial against one Assistant endpoint, incrementing its
    /// consecutive fail counter and marking its cached probe non-ok.
    fn note_assistant_fail(
        &self,
        device_id: &str,
        address: &str,
        socks5: Option<SocketAddr>,
        scope: &str,
        state: &'static str,
    ) {
        if let Ok(mut b) = self.0.lock() {
            b.latest.remove(device_id);
            let entry = b
                .assistant
                .entry(device_id.to_owned())
                .or_default()
                .entry((address.to_owned(), socks5, scope.to_owned()))
                .or_default();
            entry.fails = entry.fails.saturating_add(1);
            entry.probe = Some(Probe {
                address: address.to_owned(),
                rtt_ms: None,
                state,
                at: unix_ms(),
            });
        }
    }

    /// Notes a connected session over one Assistant endpoint, resetting its
    /// consecutive fail counter and updating its moving-average throughput/RTT.
    fn note_assistant_ok(
        &self,
        device_id: &str,
        address: &str,
        socks5: Option<SocketAddr>,
        scope: &str,
        rtt_ms: u32,
        kbps: u32,
    ) {
        if let Ok(mut b) = self.0.lock() {
            b.latest.remove(device_id);
            let entry = b
                .assistant
                .entry(device_id.to_owned())
                .or_default()
                .entry((address.to_owned(), socks5, scope.to_owned()))
                .or_default();
            entry.fails = 0;
            if kbps > 0 {
                entry.kbps = moving_average(entry.kbps, kbps);
            }
            if rtt_ms > 0 {
                entry.probe = Some(Probe {
                    address: address.to_owned(),
                    rtt_ms: Some(rtt_ms),
                    state: "ok",
                    at: unix_ms(),
                });
            } else if let Some(p) = &mut entry.probe {
                p.state = "ok";
                p.at = unix_ms();
            }
        }
    }

    /// Clears cached Assistant endpoint probes and failure counters (called
    /// when the App Network Assistant disconnects or is disabled).
    fn clear_assistant(&self) {
        if let Ok(mut b) = self.0.lock() {
            b.assistant.clear();
        }
    }

    /// Reject superseded or invalidated checks even when older ranking data remains.
    fn migration_samples(
        &self,
        device_id: &str,
        generation: u64,
        eps: &[AssistantEndpoint],
        current: Option<&AssistantEndpointKey>,
    ) -> Option<MigrationSamples> {
        let b = self.0.lock().ok()?;
        if b.latest.get(device_id) != Some(&ProbeBatch::Published(generation)) {
            return None;
        }
        Some(MigrationSamples {
            manual: b.manual.get(device_id)?.clone(),
            discovered: b.assistant_ok_samples(device_id, eps, current),
        })
    }
}

impl ProbesBook {
    /// Verified reachable (`state == "ok"`, `fails < FAILING`) Assistant
    /// `(rtt_ms, direct)` samples for `better_routes` comparisons.
    fn assistant_ok_samples(
        &self,
        device_id: &str,
        eps: &[AssistantEndpoint],
        current: Option<&AssistantEndpointKey>,
    ) -> Vec<(u32, bool)> {
        let Some(per_dev) = self.assistant.get(device_id) else {
            return Vec::new();
        };
        eps.iter()
            .filter_map(|ep| {
                let key = (ep.address.clone(), ep.socks5, ep.scope.clone());
                if current == Some(&key) {
                    return None;
                }
                let h = per_dev.get(&key)?;
                if h.fails >= FAILING {
                    return None;
                }
                let p = h.probe.as_ref()?;
                if p.state != "ok" {
                    return None;
                }
                let rtt = p.rtt_ms?;
                Some((rtt, ep.direct))
            })
            .collect()
    }
}

/// How long the name a device of the networks shows is taken as it is
/// before another look (`Names`).
const NAME_AGAIN: Duration = Duration::from_secs(300);

/// The names the devices of the joined networks show before any login
/// (`about::Local::published`), as the last look at each found them, by
/// Device ID (memory only). Each is the device's claim, shown beside its
/// Device ID (doc/en-us/identity-and-access.md, "Friendly names").
#[derive(Default)]
pub struct Names(Mutex<std::collections::HashMap<String, Named>>);

/// The looks at a device's name: the name it showed (None: none), when the
/// last look began, and whether it is still under way.
#[derive(Default)]
struct Named {
    name: Option<String>,
    at: Option<Instant>,
    busy: bool,
}

impl Names {
    /// The name a device showed at the last look that reached it.
    fn of(&self, device_id: &str) -> Option<String> {
        self.0
            .lock()
            .ok()
            .and_then(|m| m.get(device_id).and_then(|n| n.name.clone()))
    }

    /// Takes the devices whose name is due for a look — never looked at, or
    /// last NAME_AGAIN ago and not under way — and marks them under way.
    fn due(&self, device_ids: &[String], now: Instant) -> Vec<String> {
        let Ok(mut m) = self.0.lock() else {
            return Vec::new();
        };
        let mut out = Vec::new();
        for id in device_ids {
            let named = m.entry(id.clone()).or_default();
            if named.busy
                || named
                    .at
                    .is_some_and(|at| now.duration_since(at) < NAME_AGAIN)
            {
                continue;
            }
            named.at = Some(now);
            named.busy = true;
            out.push(id.clone());
        }
        out
    }

    /// Records what a look found: the name shown (Some(None): none), or
    /// None when it reached nobody, which keeps the last name.
    fn found(&self, device_id: &str, seen: Option<Option<String>>) {
        if let Ok(mut m) = self.0.lock()
            && let Some(named) = m.get_mut(device_id)
        {
            named.busy = false;
            if let Some(name) = seen {
                named.name = name;
            }
        }
    }
}

/// Reads the name a device of the networks shows: its hello over the
/// first of its routes that answers, which must be the device itself. Also
/// caches any verified unified `NodeID` and promotes matching pinned hosts.
/// Returns: the name shown (Some(None): none), or None when no route
/// answered as the device.
async fn look_name(
    nodes: Vec<Core>,
    device_id: &str,
    ctx: &Ctx,
    node_ids: &NodeIdCache,
) -> Option<Option<String>> {
    for c in candidates(&nodes, device_id, ctx, node_ids).await {
        let _slots = probe_slots(device_id).await;
        let look = async {
            let stream = nodes.get(c.node)?.connect_port(c.ip, c.port).await?;
            session::identify(stream).await.ok()
        };
        if let Ok(Some(info)) = tokio::time::timeout(PROBE_WAIT, look).await
            && info.matches_id(device_id)
        {
            if let Some(nid) = &info.node_id {
                node_ids.record(nid, &info.legacy_id);
                let _ = ctx.access.promote_host(
                    &info.host_key,
                    info.pq_key.as_deref(),
                    &info.legacy_id,
                    nid,
                );
            }
            return Some(info.name);
        }
    }
    None
}

/// Probes one endpoint (direct TCP or via `socks5`) on port `47310` and runs a
/// 1-RTT `session::identify` handshake to verify which Kyokai device answers.
async fn probe_endpoint_with_socks5(
    address: &str,
    socks5: Option<SocketAddr>,
    device_id: &str,
    ctx: &Ctx,
    assistant: &AssistantState,
    node_ids: Option<&NodeIdCache>,
) -> Probe {
    let state = |state, rtt_ms| Probe {
        address: address.to_owned(),
        rtt_ms,
        state,
        at: unix_ms(),
    };
    let look = async {
        let Ok((stream, rtt)) =
            connect_tcp_maybe_socks5(address, socks5, PROBE_WAIT, assistant).await
        else {
            return state("unreachable", None);
        };
        let rtt = Some(rtt.as_millis().min(u128::from(u32::MAX)) as u32);
        match session::identify(stream).await {
            Ok(info) => {
                if let Some(nid) = &info.node_id {
                    if let Some(cache) = node_ids {
                        cache.record(nid, &info.legacy_id);
                    }
                    let _ = ctx.access.promote_host(
                        &info.host_key,
                        info.pq_key.as_deref(),
                        &info.legacy_id,
                        nid,
                    );
                }
                if info.matches_id(device_id) {
                    state("ok", rtt)
                } else {
                    state("other-device", rtt)
                }
            }
            Err(session::Failure::Incompatible) => state("incompatible", rtt),
            Err(_) => state("broken", rtt),
        }
    };
    tokio::time::timeout(PROBE_WAIT, look)
        .await
        .unwrap_or_else(|_| state("unreachable", None))
}

/// Looks at an address: resolves it (or dials via Assistant SOCKS5 when
/// addressing an overlay host in userspace mode), times the TCP handshake and
/// reads the host's hello, which says which device answers.
pub async fn probe_address(
    address: &str,
    device_id: &str,
    ctx: &Ctx,
    assistant: &AssistantState,
) -> Probe {
    let _slots = probe_slots(&ctx.access.resolve_known_id(device_id)).await;
    let Ok(socks5) = assistant
        .lock()
        .map_err(|_| "unreachable")
        .and_then(|a| a.socks5_for_address(address))
    else {
        return Probe {
            address: address.to_owned(),
            rtt_ms: None,
            state: "unreachable",
            at: unix_ms(),
        };
    };
    probe_endpoint_with_socks5(address, socks5, device_id, ctx, assistant, None).await
}

fn unix_ms() -> u64 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map_or(0, |d| d.as_millis() as u64)
}

/// One way to open a connection to a host, in the order routes are tried.
#[derive(Clone, Debug, PartialEq)]
enum Target {
    /// A route in one of the joined standalone EasyTier networks.
    Net(Candidate),
    /// A saved/manual address (direct TCP/QUIC/KCP, or routed via Assistant
    /// SOCKS5 when matching an unrouted overlay CIDR/ScopedDomain).
    Addr {
        address: String,
        socks5: Option<SocketAddr>,
    },
    /// An Assistant-resolved overlay endpoint (via direct OS TCP/UDP in TUN/VPN
    /// mode or local SOCKS5 TCP CONNECT + UDP ASSOCIATE in userspace mode).
    Assistant {
        scope: String,
        address: String,
        socks5: Option<SocketAddr>,
        route_kind: String,
    },
}

impl Target {
    /// The route it belongs to for `KnownHost` route persistence: empty for
    /// standalone EasyTier and Assistant overlay endpoints, or the saved/manual
    /// address.
    fn address(&self) -> &str {
        match self {
            Target::Net(_) | Target::Assistant { .. } => "",
            Target::Addr { address, .. } => address,
        }
    }

    /// The `SessionInfo.route_kind` label reported for this target.
    fn route_kind(&self) -> &str {
        match self {
            Target::Net(_) => "kyokai",
            Target::Addr {
                socks5: Some(_), ..
            } => "assistant",
            Target::Addr { socks5: None, .. } => "direct",
            Target::Assistant { route_kind, .. } => route_kind,
        }
    }
}

/// A connection, whichever route opened it.
trait Io: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send {}
impl<T: tokio::io::AsyncRead + tokio::io::AsyncWrite + Unpin + Send> Io for T {}

/// Opens a session link (QUIC, KCP-Turbo, or TCP) over one target.
async fn open_link(
    target: Target,
    nodes: Vec<Core>,
    mode: crate::transport::TransportMode,
    resuming: bool,
    assistant: &AssistantState,
) -> Option<crate::transport::SessionLink> {
    match target {
        Target::Net(c) => {
            nodes
                .get(c.node)?
                .connect_link_port(c.ip, c.port, mode, resuming)
                .await
        }
        Target::Addr {
            address,
            socks5: Some(proxy),
        }
        | Target::Assistant {
            address,
            socks5: Some(proxy),
            ..
        } => connect_socks5_link(proxy, &address, mode, DIAL_TIMEOUT)
            .await
            .ok(),
        Target::Addr {
            address,
            socks5: None,
        }
        | Target::Assistant {
            address,
            socks5: None,
            ..
        } => tokio::time::timeout(
            DIAL_TIMEOUT,
            connect_address_link(&address, mode, DIAL_TIMEOUT, assistant),
        )
        .await
        .ok()?
        .ok(),
    }
}

/// Opens a session link through a local loopback SOCKS5 proxy supporting both
/// `UDP ASSOCIATE` (for QUIC-BBR and KCP-Turbo via [`crate::transport::UdpHub::from_socks5`])
/// and TCP `CONNECT` Happy-Eyeballs fallback (cancelling the stagger immediately
/// if `UDP ASSOCIATE` is unsupported).
async fn connect_socks5_link(
    proxy: SocketAddr,
    address: &str,
    mode: crate::transport::TransportMode,
    wait: Duration,
) -> Result<crate::transport::SessionLink, session::Failure> {
    use crate::socks5::{Socks5Peer, Socks5UdpSocket, connect_tcp};
    use crate::transport::{SessionLink, TransportMode, UdpHub};

    let (host, port) = split_address(address).map_err(|_| session::Failure::Unreachable)?;
    if mode == TransportMode::Tcp {
        let stream = connect_tcp(proxy, &host, port, wait)
            .await
            .map_err(|_| session::Failure::Unreachable)?;
        return Ok(SessionLink::tcp(stream));
    }
    let peer =
        Socks5Peer::from_host_port(&host, port).map_err(|_| session::Failure::Unreachable)?;
    let stagger = match mode {
        TransportMode::Auto => Duration::from_millis(350),
        TransportMode::Quic | TransportMode::Kcp => Duration::from_millis(1000),
        TransportMode::Tcp => Duration::ZERO,
    };
    let udp_failed = Arc::new(tokio::sync::Notify::new());
    let udp_notify = udp_failed.clone();
    let udp_fut = async move {
        let res = async {
            let assoc = Socks5UdpSocket::associate(proxy, wait).await.ok()?;
            let (hub, dial_addr) = UdpHub::from_socks5(assoc, peer).ok()?;
            match mode {
                TransportMode::Kcp => hub.connect_kcp(dial_addr, wait).await.ok(),
                TransportMode::Auto | TransportMode::Quic | TransportMode::Tcp => {
                    hub.connect_quic(dial_addr, wait).await.ok()
                }
            }
        }
        .await;
        if res.is_none() {
            udp_notify.notify_one();
        }
        res
    };
    let tcp_host = host.clone();
    let tcp_fut = async move {
        if !stagger.is_zero() {
            tokio::select! {
                _ = tokio::time::sleep(stagger) => {}
                _ = udp_failed.notified() => {}
            }
        }
        connect_tcp(proxy, &tcp_host, port, wait)
            .await
            .ok()
            .map(SessionLink::tcp)
    };
    tokio::pin!(udp_fut);
    tokio::pin!(tcp_fut);
    let mut udp_done = false;
    let mut tcp_done = false;
    loop {
        tokio::select! {
            res = &mut udp_fut, if !udp_done => {
                udp_done = true;
                if let Some(link) = res {
                    return Ok(link);
                }
                if tcp_done {
                    return Err(session::Failure::Unreachable);
                }
            }
            res = &mut tcp_fut, if !tcp_done => {
                tcp_done = true;
                if let Some(link) = res {
                    return Ok(link);
                }
                if udp_done {
                    return Err(session::Failure::Unreachable);
                }
            }
        }
    }
}

/// On resume, independent EasyTier networks can repair the connection in
/// parallel. Duplicate announcements on one node retain their stagger, as
/// do higher-ranked addresses. A first dial always follows the full ranking.
fn start_delay(targets: &[Target], i: usize, resuming: bool) -> Duration {
    let before = &targets[..i];
    let slots = match &targets[i] {
        Target::Net(c) if resuming => before
            .iter()
            .filter(|other| !matches!(other, Target::Net(p) if p.node != c.node))
            .count(),
        _ => i,
    };
    STAGGER * slots as u32
}

/// Opens the first session link that answers among `targets`. Only that
/// link will carry authentication or a single-use resume token.
/// Returns: the index of the target that won, and its link; the targets whose
/// connection failed before it are `failed`.
async fn race_links(
    dialer: &Dialer,
    device_id: &str,
    (targets, delegated_only): (&[Target], bool),
    nodes: &[Core],
    mode: crate::transport::TransportMode,
    resuming: bool,
    failed: &mut Vec<usize>,
) -> Option<(usize, crate::transport::SessionLink)> {
    let mut set = tokio::task::JoinSet::new();
    for (i, t) in targets.iter().enumerate() {
        let delay = start_delay(targets, i, resuming);
        let (t, nodes) = (t.clone(), nodes.to_vec());
        let dialer = dialer.clone();
        let device = device_id.to_owned();
        set.spawn(async move {
            if !delay.is_zero() {
                tokio::time::sleep(delay).await;
            }
            if !dialer.target_allowed(&device, &t, delegated_only) {
                return None;
            }
            Some((
                i,
                open_link(t, nodes, mode, resuming, &dialer.assistant).await,
            ))
        });
    }
    while let Some(done) = set.join_next().await {
        match done {
            Ok(Some((i, Some(link)))) => {
                // Recheck after transport setup, before selecting a link for sign-in.
                if !dialer.target_allowed(device_id, &targets[i], delegated_only) {
                    continue;
                }
                set.abort_all();
                return Some((i, link));
            }
            Ok(Some((i, None))) => failed.push(i),
            Ok(None) | Err(_) => {}
        }
    }
    None
}

/// A UDP listener on `port` (KYOKAI_PORT) of every address of one family
/// (IPv6 only for IPv6, so both families can listen side by side).
fn listen_udp(any: IpAddr, port: u16) -> std::io::Result<tokio::net::UdpSocket> {
    use socket2::{Domain, Protocol, Socket, Type};
    let domain = if any.is_ipv4() {
        Domain::IPV4
    } else {
        Domain::IPV6
    };
    let socket = Socket::new(domain, Type::DGRAM, Some(Protocol::UDP))?;
    if any.is_ipv6() {
        socket.set_only_v6(true)?;
    }
    #[cfg(unix)]
    socket.set_reuse_address(true)?;
    socket.bind(&SocketAddr::new(any, port).into())?;
    socket.set_nonblocking(true)?;
    tokio::net::UdpSocket::from_std(socket.into())
}

/// Opens a direct-by-address session link (QUIC/KCP over UDP with TCP
/// Happy-Eyeballs fallback, or TCP directly).
async fn connect_address_link(
    address: &str,
    mode: crate::transport::TransportMode,
    wait: Duration,
    assistant: &AssistantState,
) -> Result<crate::transport::SessionLink, session::Failure> {
    use crate::transport::{SessionLink, TransportMode, UdpHub};
    if mode == TransportMode::Tcp {
        let (stream, _) = connect_address(address, wait, assistant).await?;
        return Ok(SessionLink::tcp(stream));
    }
    let addrs = direct_addresses(address, wait, assistant).await?;
    if addrs.is_empty() {
        return Err(session::Failure::Unreachable);
    }
    let stagger = match mode {
        TransportMode::Auto => Duration::from_millis(350),
        TransportMode::Quic | TransportMode::Kcp => Duration::from_millis(1000),
        TransportMode::Tcp => Duration::ZERO,
    };
    let udp_addrs = addrs.clone();
    let udp_fut = async move {
        for addr in udp_addrs {
            let bind_any: SocketAddr = if addr.is_ipv4() {
                (Ipv4Addr::UNSPECIFIED, 0).into()
            } else {
                (Ipv6Addr::UNSPECIFIED, 0).into()
            };
            let Ok(sock) = tokio::net::UdpSocket::bind(bind_any).await else {
                continue;
            };
            let Ok(hub) = UdpHub::from_os(sock, false) else {
                continue;
            };
            let res = match mode {
                TransportMode::Kcp => hub.connect_kcp(addr, wait).await,
                TransportMode::Auto | TransportMode::Quic | TransportMode::Tcp => {
                    hub.connect_quic(addr, wait).await
                }
            };
            if let Ok(link) = res {
                return Some(link);
            }
        }
        None
    };
    let tcp_fut = async move {
        tokio::time::sleep(stagger).await;
        for addr in addrs {
            if let Ok(Ok(stream)) =
                tokio::time::timeout(wait, tokio::net::TcpStream::connect(addr)).await
            {
                let _ = stream.set_nodelay(true);
                return Some(SessionLink::tcp(stream));
            }
        }
        None
    };
    tokio::pin!(udp_fut);
    tokio::pin!(tcp_fut);
    let mut udp_done = false;
    let mut tcp_done = false;
    loop {
        tokio::select! {
            res = &mut udp_fut, if !udp_done => {
                udp_done = true;
                if let Some(link) = res {
                    return Ok(link);
                }
                if tcp_done {
                    return Err(session::Failure::Unreachable);
                }
            }
            res = &mut tcp_fut, if !tcp_done => {
                tcp_done = true;
                if let Some(link) = res {
                    return Ok(link);
                }
                if udp_done {
                    return Err(session::Failure::Unreachable);
                }
            }
        }
    }
}

/// Reserve one dynamic port across assigned interfaces, including optional loopback.
fn common_tcp_port(
    ips: &[IpAddr],
    loopback: bool,
) -> Option<(u16, HashMap<IpAddr, tokio::net::TcpListener>)> {
    'attempt: for _ in 0..8 {
        let mut listeners = HashMap::new();
        let mut port = 0;
        let local = loopback.then_some(IpAddr::V4(Ipv4Addr::LOCALHOST));
        for ip in local.into_iter().chain(ips.iter().copied()) {
            match listen_tcp(ip, port) {
                Ok(listener) => {
                    port = listener.local_addr().ok()?.port();
                    listeners.insert(ip, listener);
                }
                Err(e) if e.kind() == std::io::ErrorKind::AddrNotAvailable && !ip.is_loopback() => {
                    continue;
                }
                Err(_) => continue 'attempt,
            }
        }
        if port != 0 {
            return Some((port, listeners));
        }
    }
    None
}

/// Binds a TCP listener on `preferred_port` (`KYOKAI_PORT = 47310`) when free,
/// falling back seamlessly to an OS-allocated dynamic free port (`:0`) when
/// `preferred_port` is occupied by another process.
fn listen_dynamic_tcp(
    any: IpAddr,
    preferred_port: u16,
) -> std::io::Result<(tokio::net::TcpListener, u16)> {
    if preferred_port != 0 {
        match listen_tcp(any, preferred_port) {
            Ok(listener) => {
                let port = listener.local_addr()?.port();
                return Ok((listener, port));
            }
            Err(e) if e.kind() == std::io::ErrorKind::AddrNotAvailable => {
                return Err(e);
            }
            Err(_) => {}
        }
    }
    let listener = listen_tcp(any, 0)?;
    let port = listener.local_addr()?.port();
    Ok((listener, port))
}

/// A TCP listener on `port` (or `:0`) of every address of one family
/// (IPv6 only for IPv6, so both families can listen side by side).
fn listen_tcp(any: IpAddr, port: u16) -> std::io::Result<tokio::net::TcpListener> {
    use socket2::{Domain, Protocol, Socket, Type};
    let domain = if any.is_ipv4() {
        Domain::IPV4
    } else {
        Domain::IPV6
    };
    let socket = Socket::new(domain, Type::STREAM, Some(Protocol::TCP))?;
    if any.is_ipv6() {
        socket.set_only_v6(true)?;
    }
    // A connection the last listener closed may linger in TIME-WAIT, which
    // keeps Linux and macOS from binding the port for a minute without it
    // (std and tokio set it too); on Windows it would let another socket
    // take the port, so not there.
    #[cfg(unix)]
    socket.set_reuse_address(true)?;
    socket.bind(&SocketAddr::new(any, port).into())?;
    socket.listen(64)?;
    socket.set_nonblocking(true)?;
    tokio::net::TcpListener::from_std(socket.into())
}

/// Supported URL schemes accepted when parsing direct addresses.
const DIRECT_URL_SCHEMES: [&str; 4] = ["https://", "http://", "tcp://", "kyokai://"];

/// Strips an optional supported URL scheme (`http://`, `https://`, `tcp://`,
/// `kyokai://`) and any trailing `/path`, `?query`, or `#fragment` from a
/// direct address input.
fn strip_direct_url_scheme(input: &str) -> Result<&str, ()> {
    let lower = input.to_ascii_lowercase();
    for scheme in DIRECT_URL_SCHEMES {
        if lower.starts_with(scheme) {
            let rest = &input[scheme.len()..];
            let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
            if authority.is_empty() || authority.contains('@') {
                return Err(());
            }
            return Ok(authority);
        }
    }
    if input.contains("://") {
        return Err(());
    }
    Ok(input)
}

/// Splits an address as typed into a host and a port: an IP address, domain
/// name, or URL (`http://`, `https://`, `tcp://`, `kyokai://`, stripping scheme
/// and trailing `/path`), with `KYOKAI_PORT` (`47310`) unless it names a port
/// (`host:port`, `[v6]:port`).
pub fn split_address(address: &str) -> Result<(String, u16), String> {
    let bad = || format!("{address:?} is not an address");
    let raw = address.trim();
    if raw.is_empty() || raw.len() > 270 || raw.chars().any(|c| c.is_whitespace() || c.is_control())
    {
        return Err(bad());
    }
    let a = strip_direct_url_scheme(raw).map_err(|()| bad())?;
    if a.is_empty() || a.chars().any(|c| matches!(c, '/' | '?' | '#' | '@')) {
        return Err(bad());
    }
    if let Ok(ip) = a.parse::<IpAddr>() {
        return Ok((ip.to_string(), KYOKAI_PORT));
    }
    let (host, port) = if let Some(rest) = a.strip_prefix('[') {
        let (ip, rest) = rest.split_once(']').ok_or_else(bad)?;
        ip.parse::<Ipv6Addr>().map_err(|_| bad())?;
        match rest {
            "" => (ip, None),
            _ => (ip, Some(rest.strip_prefix(':').ok_or_else(bad)?)),
        }
    } else {
        match a.split_once(':') {
            Some((host, port)) => (host, Some(port)),
            None => (a, None),
        }
    };
    let port = match port {
        Some(p) => p.parse::<u16>().ok().filter(|&p| p != 0).ok_or_else(bad)?,
        None => KYOKAI_PORT,
    };
    let host = host.trim_end_matches('.');
    if host.is_empty() || host.contains(':') && host.parse::<Ipv6Addr>().is_err() {
        return Err(bad());
    }
    Ok((host.to_owned(), port))
}

/// Normalizes a direct address or URL (`http://`, `https://`, `tcp://`,
/// `kyokai://`, stripping scheme and `/path`) to canonical `host` (when port
/// is default `47310`) or `host:port` / `[ipv6]:port`.
pub fn normalize_address(address: &str) -> Result<String, String> {
    let (host, port) = split_address(address)?;
    let canon = match host.parse::<IpAddr>() {
        Ok(ip) => ip.to_canonical().to_string(),
        Err(_) => host.to_ascii_lowercase(),
    };
    if port == KYOKAI_PORT {
        Ok(canon)
    } else if canon.contains(':') {
        Ok(format!("[{canon}]:{port}"))
    } else {
        Ok(format!("{canon}:{port}"))
    }
}

/// Reports whether `ip` is forbidden from being advertised or auto-synced as a
/// direct endpoint (unspecified, multicast, loopback unless `allow_loopback`,
/// proxy Fake-IP `198.18.0.0/15`, link-local `169.254.0.0/16` / `fe80::/10`,
/// and EasyTier MyGo Fusion/DNS sentinels `100.100.100.{1,2,53,100,101}`,
/// `127.0.0.153`, `169.254.53.53`, `fd4d:7947:6f00::/48`).
pub(crate) fn is_forbidden_direct_ip(ip: IpAddr, allow_loopback: bool) -> bool {
    let ip = ip.to_canonical();
    if ip.is_unspecified() || ip.is_multicast() {
        return true;
    }
    match ip {
        IpAddr::V4(v4) => {
            let o = v4.octets();
            if o == [127, 0, 0, 153] {
                return true;
            }
            if v4.is_loopback() && !allow_loopback {
                return true;
            }
            // Proxy Fake-IP 198.18.0.0/15
            if o[0] == 198 && (o[1] == 18 || o[1] == 19) {
                return true;
            }
            // Link-local APIPA 169.254.0.0/16 (includes 169.254.53.53)
            if v4.is_link_local() {
                return true;
            }
            // EasyTier MyGo Fusion / MagicDNS sentinels
            if o[0] == 100 && o[1] == 100 && o[2] == 100 && matches!(o[3], 1 | 2 | 53 | 100 | 101) {
                return true;
            }
            false
        }
        IpAddr::V6(v6) => {
            if v6.is_loopback() && !allow_loopback {
                return true;
            }
            let s = v6.segments();
            // Unzoned link-local fe80::/10
            if (s[0] & 0xffc0) == 0xfe80 {
                return true;
            }
            // EasyTier MyGo Fusion IPv6 sentinel prefix fd4d:7947:6f00::/48
            if s[0] == 0xfd4d && s[1] == 0x7947 && s[2] == 0x6f00 {
                return true;
            }
            false
        }
    }
}

/// Reports whether `host` is a bare overlay/local DNS zone suffix rather than a
/// connectable host FQDN (`et.net`, `<tailnet>.ts.net`, `mygo.internal`,
/// `local`, `localhost`).
pub(crate) fn is_bare_overlay_zone(host: &str) -> bool {
    let h = host.trim().trim_end_matches('.').to_ascii_lowercase();
    if h.is_empty() || h == "localhost" || h.ends_with(".localhost") || h == "local" {
        return true;
    }
    let labels: Vec<&str> = h.split('.').collect();
    if labels.iter().any(|l| l.is_empty()) {
        return true;
    }
    if h == "et.net" || (h.ends_with(".et.net") && labels.len() < 3) {
        return true;
    }
    if h == "ts.net" || (h.ends_with(".ts.net") && labels.len() < 4) {
        return true;
    }
    if h == "mygo.internal" || (h.ends_with(".mygo.internal") && labels.len() < 3) {
        return true;
    }
    if h.ends_with(".local") && labels.len() < 2 {
        return true;
    }
    false
}

/// Reports whether `host` is a valid auto-detected mDNS or overlay host FQDN
/// (`.local`, `*.ts.net`, `*.et.net`, `*.mygo.internal`, never a bare zone).
pub(crate) fn is_valid_detected_domain(host: &str) -> bool {
    let h = host.trim().trim_end_matches('.').to_ascii_lowercase();
    if !is_valid_host_domain(&h) {
        return false;
    }
    h.ends_with(".local")
        || h.ends_with(".ts.net")
        || h.ends_with(".et.net")
        || h.ends_with(".mygo.internal")
}

/// Reports whether `host` is a syntactically valid, non-bare host domain name
/// suitable for user-announced external DDNS or peer-shared direct endpoints.
pub(crate) fn is_valid_host_domain(host: &str) -> bool {
    let h = host.trim().trim_end_matches('.').to_ascii_lowercase();
    if h.is_empty() || h.len() > 253 || is_bare_overlay_zone(&h) {
        return false;
    }
    h.split('.').all(|label| {
        !label.is_empty()
            && label.len() <= 63
            && !label.starts_with('-')
            && !label.ends_with('-')
            && label
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b == b'-')
    })
}

/// Filter the final socket address while retaining explicit local service connections.
fn usable_direct_address(address: &SocketAddr) -> bool {
    !is_forbidden_direct_ip(address.ip(), true)
}

/// Match reserved overlay zones and their descendants at DNS label boundaries.
fn is_overlay_name(host: &str) -> bool {
    let host = host.trim_end_matches('.').to_ascii_lowercase();
    ["mygo.internal", "et.net", "ts.net"].iter().any(|zone| {
        host.strip_suffix(*zone)
            .is_some_and(|prefix| prefix.is_empty() || prefix.ends_with('.'))
    })
}

/// Guard the final system lookup even for discovered routes and explicit direct overrides.
fn system_lookup_target(host: &str) -> Result<String, session::Failure> {
    // Normalize IDNs before checking the suffix so an OS-specific conversion
    // cannot turn a different spelling into an overlay name after the check.
    let host = if host.is_ascii() {
        host.to_owned()
    } else {
        hickory_proto::rr::Name::from_utf8(host.replace(['\u{3002}', '\u{ff0e}', '\u{ff61}'], "."))
            .map_err(|_| session::Failure::Unreachable)?
            .to_ascii()
    };
    if host.contains('\\') || is_overlay_name(&host) {
        return Err(session::Failure::Unreachable);
    }
    Ok(host)
}

/// Share the same resolver and final address filter across TCP, QUIC and KCP.
async fn direct_addresses(
    address: &str,
    wait: Duration,
    assistant: &AssistantState,
) -> Result<Vec<SocketAddr>, session::Failure> {
    let (host, port) = split_address(address).map_err(|_| session::Failure::Unreachable)?;
    if is_overlay_name(&host) {
        return overlay_dns::lookup(assistant, &host, port, wait)
            .await
            .ok_or(session::Failure::Unreachable);
    }
    let target = (system_lookup_target(&host)?, port);
    let addrs = tokio::time::timeout(wait, tokio::net::lookup_host(target))
        .await
        .map_err(|_| session::Failure::Unreachable)?
        .map_err(|_| session::Failure::Unreachable)?;
    Ok(addrs.filter(usable_direct_address).collect())
}

/// Opens a TCP connection to an address as typed: every address its name
/// resolves to, in order, until one answers within `wait`.
/// Returns: the connection and how long its TCP handshake took (one round
/// trip; the name's lookup left out).
async fn connect_address(
    address: &str,
    wait: Duration,
    assistant: &AssistantState,
) -> Result<(tokio::net::TcpStream, Duration), session::Failure> {
    for addr in direct_addresses(address, wait, assistant).await? {
        let began = std::time::Instant::now();
        if let Ok(Ok(stream)) =
            tokio::time::timeout(wait, tokio::net::TcpStream::connect(addr)).await
        {
            let rtt = began.elapsed();
            let _ = stream.set_nodelay(true);
            return Ok((stream, rtt));
        }
    }
    Err(session::Failure::Unreachable)
}

/// Opens a TCP connection directly or through a loopback SOCKS5 proxy when
/// `socks5` is `Some`.
async fn connect_tcp_maybe_socks5(
    address: &str,
    socks5: Option<SocketAddr>,
    wait: Duration,
    assistant: &AssistantState,
) -> Result<(tokio::net::TcpStream, Duration), session::Failure> {
    if let Some(proxy) = socks5 {
        let (host, port) = split_address(address).map_err(|_| session::Failure::Unreachable)?;
        let began = Instant::now();
        let stream = crate::socks5::connect_tcp(proxy, &host, port, wait)
            .await
            .map_err(|_| session::Failure::Unreachable)?;
        return Ok((stream, began.elapsed()));
    }
    connect_address(address, wait, assistant).await
}

/// Configurable variant of `identify_with_assistant` supporting custom probe
/// timeout and explicit `via_socks5` override (used by `session.identify` and
/// on-demand overlay peer discovery in `MyGo-Network/peerdisc`).
pub(crate) async fn identify_with_assistant_opts(
    address: &str,
    ctx: &Ctx,
    assistant: &AssistantState,
    timeout: Option<Duration>,
    via_socks5: Option<bool>,
    network_id: &str,
) -> Result<session::IdentifyInfo, &'static str> {
    let wait = timeout
        .unwrap_or(DIAL_TIMEOUT)
        .clamp(Duration::from_millis(200), DIAL_TIMEOUT);
    let socks5 = {
        let snapshot = assistant.lock().map_err(|_| "unreachable")?;
        if via_socks5 == Some(true) || !network_id.is_empty() {
            snapshot.socks5_for_peer(network_id, via_socks5 == Some(true))?
        } else {
            snapshot.socks5_for_address(address)?
        }
    };
    let look = async {
        let (stream, _) = connect_tcp_maybe_socks5(address, socks5, wait, assistant)
            .await
            .map_err(|_| "unreachable")?;
        session::identify(stream).await.map_err(|f| match f {
            session::Failure::Incompatible => "incompatible",
            _ => "broken",
        })
    };
    let info = tokio::time::timeout(wait, look)
        .await
        .map_err(|_| "unreachable")??;
    if let Some(nid) = &info.node_id {
        let _ =
            ctx.access
                .promote_host(&info.host_key, info.pq_key.as_deref(), &info.legacy_id, nid);
    }
    Ok(info)
}

/// Direct-address `identify` helper without Assistant SOCKS5 routing (used by tests).
#[cfg(test)]
pub async fn identify(address: &str) -> Result<session::IdentifyInfo, &'static str> {
    let (stream, _) = connect_address(address, DIAL_TIMEOUT, &AssistantState::default())
        .await
        .map_err(|_| "unreachable")?;
    session::identify(stream).await.map_err(|f| match f {
        session::Failure::Incompatible => "incompatible",
        _ => "broken",
    })
}

/// Decides whether a dropped session keeps resuming after an attempt.
/// Inputs: when the current outage began (None before the first drop),
/// whether this attempt's session was connected before it dropped (a
/// resume that went through), and the time now.
/// Returns: when the outage began, counted afresh after a session that
/// was connected again, and whether the RESUME_FOR window still lasts.
fn keep_resuming(
    lost_at: Option<std::time::Instant>,
    connected: bool,
    now: std::time::Instant,
) -> (std::time::Instant, bool) {
    let since = match lost_at {
        Some(t) if !connected => t,
        _ => now,
    };
    (since, now.duration_since(since) <= RESUME_FOR)
}

/// How often a running session's other routes are looked at.
const BETTER_EVERY: Duration = Duration::from_secs(30);

/// Whether another route is clearly better than the one a session takes:
/// under half its round trip and at least 20 ms less, or direct where the
/// current one is relayed and no slower.
/// Inputs: the current round trip and whether its path is direct; the
/// other route's round trip and whether it is direct.
fn clearly_better(now_ms: u32, now_direct: bool, other_ms: u32, other_direct: bool) -> bool {
    (other_ms * 2 < now_ms && now_ms - other_ms >= 20)
        || (!now_direct && other_direct && other_ms <= now_ms)
}

/// Watches a running session's other routes (doc/en-us/networking.md,
/// "Switching paths"): every BETTER_EVERY the addresses are looked at and
/// the network's path read, and when one route was clearly better twice
/// in a row (`clearly_better`) the session moves there (`session::reroute`);
/// the dialer ends the watch with the connection.
async fn better_routes(dialer: Dialer, id: u64, device_id: String) {
    let mut ahead = 0u8;
    loop {
        tokio::time::sleep(BETTER_EVERY).await;
        let Some((current, current_kind, endpoint, now_ms)) = session::route_now(&dialer.ctx, id)
        else {
            return;
        };
        if now_ms == 0 {
            ahead = 0;
            continue;
        }
        let (_, nodes) = running(&dialer.nodes);
        let assistant_eps = dialer.assistant_endpoints(&device_id);
        let (generation, cands) = tokio::join!(
            dialer.probe_with_assistant(&device_id, &assistant_eps, true),
            candidates(&nodes, &device_id, &dialer.ctx, &dialer.node_ids)
        );
        let probe_key = dialer.ctx.access.resolve_known_id(&device_id);
        let net = cands.first().map(|c| (c.latency.max(0) as u32, c.direct));
        let Some(samples) = dialer.probes.migration_samples(
            &probe_key,
            generation,
            &assistant_eps,
            endpoint.as_ref(),
        ) else {
            ahead = 0;
            continue;
        };
        let on_kyokai = current_kind == "kyokai";
        let now_direct = if on_kyokai {
            net.is_some_and(|(_, d)| d)
        } else if let Some((addr, proxy, scope)) = &endpoint {
            assistant_eps
                .iter()
                .find(|ep| &ep.address == addr && &ep.socks5 == proxy && &ep.scope == scope)
                .is_none_or(|ep| ep.direct)
        } else {
            true
        };
        let mut others: Vec<(u32, bool)> = samples
            .manual
            .iter()
            .filter(|p| {
                p.state == "ok"
                    && p.address != current
                    && endpoint.as_ref().is_none_or(|k| k.0 != p.address)
            })
            .filter_map(|p| p.rtt_ms.map(|r| (r, true)))
            .collect();
        if !on_kyokai {
            others.extend(net);
        }
        others.extend(samples.discovered);
        let better = others
            .iter()
            .any(|&(ms, direct)| clearly_better(now_ms, now_direct, ms, direct));
        ahead = if better { ahead + 1 } else { 0 };
        if ahead >= 2 {
            log::info!("network: a clearly better route answers: the session moves there");
            session::reroute(&dialer.ctx, id);
            ahead = 0;
        }
    }
}

/// A session to start: with whom, by which routes, the password (empty
/// asks without one, or relies on a sign-in key), what to ask for, what to
/// do with the password, and what the session carries.
pub struct Ask {
    pub device_id: String,
    pub route: Choice,
    pub password: zeroize::Zeroizing<String>,
    pub want: Vec<Permission>,
    pub remember: session::Remember,
    pub kind: session::Kind,
}

/// Dials devices over their routes: the networks joined when it dials (a
/// resumed session may go through another one) and the addresses kept for
/// them.
#[derive(Clone)]
pub struct Dialer {
    nodes: Nodes,
    ctx: Arc<Ctx>,
    probes: Arc<Probes>,
    stale: Arc<Stale>,
    transport: Arc<Mutex<crate::transport::TransportMode>>,
    assistant: AssistantState,
    node_ids: Arc<NodeIdCache>,
}

impl Dialer {
    /// A newly available independent path ends the restart wait on the next check.
    fn wait_for_builtin(&self, device_id: &str, route: &Choice) -> bool {
        match route {
            Choice::Assistant | Choice::Address(_) => false,
            Choice::Auto => {
                self.assistant_endpoints(device_id).is_empty()
                    && self
                        .ctx
                        .access
                        .known(device_id)
                        .is_none_or(|h| h.routes.is_empty())
            }
            Choice::Network if running(&self.nodes).1.is_empty() => false,
            Choice::KyokaiNetwork | Choice::Network => !self
                .assistant_endpoints(device_id)
                .iter()
                .any(|ep| ep.delegated),
        }
    }

    /// Enforce the original route choice even if delegation changes while queued.
    fn target_allowed(&self, device: &str, target: &Target, delegated_only: bool) -> bool {
        match target {
            Target::Net(_) => true,
            Target::Addr { address, socks5 } => self
                .assistant
                .lock()
                .is_ok_and(|a| a.socks5_for_address(address) == Ok(*socks5)),
            Target::Assistant {
                address,
                socks5,
                scope,
                ..
            } => self.has_endpoint(device, address, *socks5, scope, delegated_only),
        }
    }

    /// Recheck queued work against current resolver policy immediately before dialing.
    fn has_endpoint(
        &self,
        device: &str,
        address: &str,
        proxy: Option<SocketAddr>,
        scope: &str,
        delegated_only: bool,
    ) -> bool {
        self.assistant_endpoints(device).iter().any(|ep| {
            ep.address == address
                && ep.socks5 == proxy
                && ep.scope == scope
                && (!delegated_only || ep.delegated)
        })
    }

    /// Probe a discovered endpoint only while its network and proxy still match.
    async fn probe_discovered(&self, id: &str, key: &AssistantEndpointKey) -> Probe {
        let _slots = probe_slots(&self.ctx.access.resolve_known_id(id)).await;
        let (address, proxy, scope) = key;
        if !self.has_endpoint(id, address, *proxy, scope, false) {
            return Probe {
                address: address.clone(),
                rtt_ms: None,
                state: "unreachable",
                at: unix_ms(),
            };
        }
        probe_endpoint_with_socks5(
            address,
            *proxy,
            id,
            &self.ctx,
            &self.assistant,
            Some(&self.node_ids),
        )
        .await
    }

    /// Current session transport preference.
    fn transport_mode(&self) -> crate::transport::TransportMode {
        self.transport
            .lock()
            .map(|t| *t)
            .unwrap_or(crate::transport::TransportMode::Auto)
    }
    /// The state its sessions share.
    pub fn ctx(&self) -> &Arc<Ctx> {
        &self.ctx
    }

    /// Resolves Assistant endpoints for `device_id` (checking both `device_id`
    /// and any known legacy 9-digit alias).
    fn assistant_endpoints(&self, device_id: &str) -> Vec<AssistantEndpoint> {
        let legacy_hint = self
            .ctx
            .access
            .legacy_id_for(device_id)
            .or_else(|| self.node_ids.legacy_for(device_id));
        self.assistant
            .lock()
            .ok()
            .map(|a| a.endpoints_for(device_id, legacy_hint.as_deref()))
            .unwrap_or_default()
    }

    /// Registers a session and returns the work that dials and runs it,
    /// resuming a dropped one while its window lasts.
    /// Returns: the session's id, and the work, which ends with the session
    /// (its entry records how).
    /// Notes: every attempt (the first and each resume) works out the
    /// targets again (`targets`); the handshake decides which one is the
    /// device. A session by address needs no network.
    pub fn start(
        &self,
        ask: Ask,
    ) -> Result<(u64, impl Future<Output = ()> + Send + 'static), String> {
        let Ask {
            device_id,
            route,
            password,
            want,
            remember,
            kind,
        } = ask;
        let (assistant_active, has_paused_profiles) = self
            .assistant
            .lock()
            .map(|a| (a.active(), a.has_paused_profiles()))
            .unwrap_or((false, false));
        let has_builtin_nodes = !running(&self.nodes).1.is_empty();
        let has_resolved_endpoints = !self.assistant_endpoints(&device_id).is_empty();
        match &route {
            Choice::Address(address) => {
                split_address(address)?;
            }
            Choice::Assistant if !assistant_active => {
                return Err("EasyTier MyGo Assistant is not connected".into());
            }
            Choice::KyokaiNetwork if !has_builtin_nodes && !has_paused_profiles => {
                return Err("not connected to a Kyokai network".into());
            }
            Choice::Network
                if !has_builtin_nodes && !assistant_active && !has_resolved_endpoints =>
            {
                return Err("not connected to a network".into());
            }
            Choice::Auto
                if !has_builtin_nodes
                    && !assistant_active
                    && !has_resolved_endpoints
                    && self
                        .ctx
                        .access
                        .known(&device_id)
                        .is_none_or(|h| h.routes.is_empty()) =>
            {
                return Err("not connected to a network".into());
            }
            _ => {}
        }
        let (id, stop) = session::begin_as(&self.ctx, &device_id, remember, kind);
        let dialer = self.clone();
        let work = async move {
            let ctx = dialer.ctx.clone();
            let mut resume: Option<zeroize::Zeroizing<String>> = None;
            let mut lost_at = None;
            // A connection that ran and dropped is dialed again at once;
            // attempts that found nothing wait RESUME_RETRY between them.
            let mut again_now = false;
            // A session restarts a network's node by itself once at most;
            // status watches never do, nor count as failing (`Stale`).
            let mut may_restart = true;
            loop {
                if resume.is_some() {
                    session::reconnecting(&ctx, id);
                    if !std::mem::take(&mut again_now) {
                        // Between attempts a local stop ends the session at once.
                        tokio::select! {
                            _ = stop.notified() => return session::give_up(&ctx, id, session::Failure::Broken),
                            _ = tokio::time::sleep(RESUME_RETRY) => {}
                        }
                    }
                }
                await_routes(&dialer, &device_id, &route, &stop).await;
                let (ids, nodes) = running(&dialer.nodes);
                let targets = dialer
                    .targets(&nodes, &device_id, &route, resume.is_some())
                    .await;
                // Under Auto, to a host that moves sessions, a better route
                // that starts answering takes the session (a watch starts
                // with each connection and needs two looks BETTER_EVERY
                // apart: at most a move a minute).
                let watcher = (route == Choice::Auto
                    && ctx
                        .access
                        .known(&device_id)
                        .is_some_and(|h| h.features.iter().any(|f| f == session::feature::MOVE)))
                .then(|| tokio::spawn(better_routes(dialer.clone(), id, device_id.clone())));
                let (dialed, attempt) = dial(
                    &ctx,
                    &dialer,
                    id,
                    &stop,
                    (ids.as_slice(), nodes.as_slice(), &route),
                    &targets,
                    dialer.transport_mode(),
                    &device_id,
                    &password,
                    &want,
                    kind == session::Kind::Watch,
                    resume.take(),
                )
                .await;
                if let Some(w) = watcher {
                    w.abort();
                }
                // A one-way route (doc/en-us/networking.md, "One-way
                // routes"): networks that announce the host yet carried no
                // connection to it, attempt after attempt.
                if kind != session::Kind::Watch
                    && !attempt.accepted
                    && let Some(network) = dialer.stale.record_failures(
                        &device_id,
                        attempt.sequence,
                        &attempt.failed,
                        matches!(dialed, Dialed::Nothing(session::Failure::Unreachable, _))
                            || session::unanswered(&ctx, id),
                    )
                {
                    let ended = matches!(dialed, Dialed::Outcome(session::Outcome::Done));
                    if may_restart
                        && !session::network_busy(&ctx, id, network_number(&network))
                        && dialer.stale.may_restart(&network, Instant::now())
                    {
                        // Nothing else runs over it: restart it, and dial
                        // once its node lists the host again.
                        may_restart = false;
                        log::info!(
                            "network: a network announces {device_id} yet carries no connection to it: its node restarts"
                        );
                        let owner = ctx.clone();
                        let _ = tokio::task::spawn_blocking(move || {
                            crate::restart_network(&network, &owner)
                        })
                        .await;
                        if ended {
                            return;
                        }
                        if let Dialed::Nothing(_, token) = dialed {
                            resume = token;
                        } else if let Dialed::Outcome(session::Outcome::Lost { token, .. }) = dialed
                        {
                            resume = Some(token);
                        }
                        again_now = true;
                        continue;
                    }
                    // Other sessions run over it, or it was restarted
                    // lately: its user decides.
                    session::offer_restart(&ctx, id, &network);
                    if !ended {
                        return session::give_up(&ctx, id, session::Failure::Broken);
                    }
                }
                let (failure, connected) = match dialed {
                    Dialed::Outcome(session::Outcome::Done) => return,
                    Dialed::Outcome(session::Outcome::Lost { token, connected }) => {
                        resume = Some(token);
                        (session::Failure::Broken, connected)
                    }
                    Dialed::Outcome(session::Outcome::WrongDevice) => {
                        (session::Failure::WrongDevice, false)
                    }
                    Dialed::Outcome(session::Outcome::KeyChanged) => {
                        (session::Failure::KeyChanged, false)
                    }
                    Dialed::Nothing(f, token) => {
                        resume = token;
                        (f, false)
                    }
                };
                again_now = connected;
                // Keep resuming only while a token is held and the window lasts.
                let (since, keep) = keep_resuming(lost_at, connected, std::time::Instant::now());
                lost_at = Some(since);
                // A changed key ends it at once, a resume too (as it did
                // before routes were tried past it).
                if resume.is_none() || !keep || matches!(failure, session::Failure::KeyChanged) {
                    return session::give_up(&ctx, id, failure);
                }
            }
        };
        Ok((id, work))
    }

    /// Builds `Standing` entries for Assistant endpoints using real cached
    /// `47310` probe reachability, measured RTT, throughput history, and
    /// per-endpoint consecutive dial failures.
    fn assistant_standings(
        &self,
        probe_key: &str,
        assistant_eps: &[AssistantEndpoint],
        host: Option<&crate::access::KnownHost>,
        again: bool,
    ) -> Vec<Standing> {
        let host_assistant_kbps = host.map_or(0, |h| h.assistant.kbps);
        assistant_eps
            .iter()
            .enumerate()
            .map(|(i, ep)| {
                let health =
                    self.probes
                        .assistant_health(probe_key, &ep.address, ep.socks5, &ep.scope);
                let (reachable, rtt_ms) = match &health.probe {
                    Some(p) if p.state == "ok" => (true, p.rtt_ms.or(ep.rtt_ms)),
                    Some(p) => (false, p.rtt_ms),
                    None => ((again || ep.verified) && health.fails == 0, ep.rtt_ms),
                };
                let kbps = if health.kbps > 0 {
                    health.kbps
                } else if ep.route_kind == "direct" {
                    0
                } else {
                    host_assistant_kbps
                };
                Standing {
                    address: format!("assistant://{i}"),
                    rtt_ms,
                    reachable,
                    direct: ep.direct,
                    kbps,
                    fails: health.fails,
                }
            })
            .collect()
    }

    /// Ranks a set of Assistant endpoints best-first (probing them in parallel
    /// when multiple endpoints exist on an initial attempt).
    async fn rank_assistant_targets(
        &self,
        device_id: &str,
        assistant_eps: &[AssistantEndpoint],
        host: Option<&crate::access::KnownHost>,
        again: bool,
        prune_assistant: bool,
    ) -> Vec<Target> {
        if assistant_eps.is_empty() {
            return Vec::new();
        }
        if assistant_eps.len() == 1 {
            let ep = &assistant_eps[0];
            return vec![Target::Assistant {
                scope: ep.scope.clone(),
                address: ep.address.clone(),
                socks5: ep.socks5,
                route_kind: ep.route_kind.clone(),
            }];
        }
        if again {
            let (me, id, eps) = (self.clone(), device_id.to_owned(), assistant_eps.to_vec());
            tokio::spawn(async move {
                me.probe_assistant_only(&id, &eps, prune_assistant).await;
            });
        } else {
            self.probe_assistant_only(device_id, assistant_eps, prune_assistant)
                .await;
        }
        let probe_key = self.ctx.access.resolve_known_id(device_id);
        let standing = self.assistant_standings(&probe_key, assistant_eps, host, again);
        rank_routes(standing)
            .into_iter()
            .filter_map(|s| {
                let idx = s
                    .address
                    .strip_prefix("assistant://")
                    .and_then(|n| n.parse::<usize>().ok())?;
                let ep = assistant_eps.get(idx)?;
                Some(Target::Assistant {
                    scope: ep.scope.clone(),
                    address: ep.address.clone(),
                    socks5: ep.socks5,
                    route_kind: ep.route_kind.clone(),
                })
            })
            .collect()
    }

    /// Ranks all `Choice::Auto` candidates (built-in Kyokai Network, EasyTier
    /// MyGo Assistant endpoints, and saved manual addresses) uniformly using
    /// verified `47310` probe reachability, consecutive fail counts, throughput
    /// history, measured RTT, and direct-vs-relay status.
    #[allow(clippy::too_many_arguments)]
    fn rank_auto_targets(
        &self,
        probe_key: &str,
        has_builtin_nodes: bool,
        cands: &[Candidate],
        assistant_eps: &[AssistantEndpoint],
        probes: &[Probe],
        host: Option<&crate::access::KnownHost>,
        again: bool,
    ) -> Vec<Target> {
        let mut standing = Vec::new();
        if has_builtin_nodes {
            let best = cands.first();
            standing.push(Standing {
                address: String::new(),
                rtt_ms: best.map(|c| c.latency.max(0) as u32),
                reachable: best.is_some(),
                direct: best.is_some_and(|c| c.direct),
                kbps: host.map_or(0, |h| h.network.kbps),
                fails: host.map_or(0, |h| h.network.fails),
            });
        }
        standing.extend(self.assistant_standings(probe_key, assistant_eps, host, again));
        for r in host.iter().flat_map(|h| &h.routes) {
            let p = probes.iter().find(|p| p.address == r.address);
            standing.push(Standing {
                address: r.address.clone(),
                rtt_ms: p.and_then(|p| p.rtt_ms),
                reachable: p.is_none_or(|p| p.state == "ok"),
                direct: true,
                kbps: r.stats.kbps,
                fails: r.stats.fails,
            });
        }
        rank_routes(standing)
            .into_iter()
            .flat_map(|s| {
                if s.address.is_empty() {
                    cands.iter().copied().map(Target::Net).collect::<Vec<_>>()
                } else if let Some(idx) = s
                    .address
                    .strip_prefix("assistant://")
                    .and_then(|n| n.parse::<usize>().ok())
                    && let Some(ep) = assistant_eps.get(idx)
                {
                    vec![Target::Assistant {
                        scope: ep.scope.clone(),
                        address: ep.address.clone(),
                        socks5: ep.socks5,
                        route_kind: ep.route_kind.clone(),
                    }]
                } else {
                    let Ok(socks5) = self
                        .assistant
                        .lock()
                        .map_err(|_| "unreachable")
                        .and_then(|st| st.socks5_for_address(&s.address))
                    else {
                        return Vec::new();
                    };
                    vec![Target::Addr {
                        address: s.address,
                        socks5,
                    }]
                }
            })
            .collect()
    }

    /// The targets one attempt tries, in order: standalone EasyTier network
    /// routes, EasyTier MyGo App Network Assistant endpoints (IPv4/IPv6/
    /// ScopedDomain over TUN or SOCKS5), and saved direct addresses; under Auto
    /// every kept address and Assistant endpoint is probed in parallel on port
    /// `47310` and all routes are ranked uniformly (`rank_routes`).
    async fn targets(
        &self,
        nodes: &[Core],
        device_id: &str,
        route: &Choice,
        again: bool,
    ) -> Vec<Target> {
        let assistant_eps = self.assistant_endpoints(device_id);
        let host = self.ctx.access.known(device_id);
        let probe_key = self.ctx.access.resolve_known_id(device_id);
        match route {
            Choice::Assistant => {
                let only_assistant: Vec<AssistantEndpoint> = assistant_eps
                    .into_iter()
                    .filter(|e| e.route_kind.starts_with("assistant"))
                    .collect();
                self.rank_assistant_targets(device_id, &only_assistant, host.as_ref(), again, false)
                    .await
            }
            Choice::Network if nodes.is_empty() => {
                self.rank_assistant_targets(device_id, &assistant_eps, host.as_ref(), again, true)
                    .await
            }
            Choice::KyokaiNetwork | Choice::Network => {
                let cands = candidates(nodes, device_id, &self.ctx, &self.node_ids).await;
                let mut targets: Vec<_> = cands.into_iter().map(Target::Net).collect();
                let delegated: Vec<_> = assistant_eps.into_iter().filter(|e| e.delegated).collect();
                targets.extend(
                    self.rank_assistant_targets(device_id, &delegated, host.as_ref(), again, false)
                        .await,
                );
                targets
            }
            Choice::Address(a) => {
                let Ok(socks5) = self
                    .assistant
                    .lock()
                    .map_err(|_| "unreachable")
                    .and_then(|st| st.socks5_for_address(a))
                else {
                    return Vec::new();
                };
                vec![Target::Addr {
                    address: a.clone(),
                    socks5,
                }]
            }
            Choice::Auto => {
                // A redial does not wait for new looks: the last ones rank
                // the routes (the dial itself proves the device), and new
                // looks are taken beside it.
                let kept = self.probes.of(&probe_key);
                let (probes, cands) = if again || assistant_eps.iter().any(|ep| ep.verified) {
                    let (me, id) = (self.clone(), device_id.to_owned());
                    tokio::spawn(async move {
                        me.probe(&id).await;
                    });
                    (
                        kept,
                        candidates(nodes, device_id, &self.ctx, &self.node_ids).await,
                    )
                } else {
                    let (_, cands) = tokio::join!(
                        self.probe_with_assistant(device_id, &assistant_eps, true),
                        candidates(nodes, device_id, &self.ctx, &self.node_ids)
                    );
                    (self.probes.of(&probe_key), cands)
                };
                self.rank_auto_targets(
                    &probe_key,
                    !nodes.is_empty(),
                    &cands,
                    &assistant_eps,
                    &probes,
                    host.as_ref(),
                    again,
                )
            }
        }
    }

    /// Probes every saved manual address and every Assistant endpoint for
    /// `device_id` in parallel (bounded concurrency), caching manual probes
    /// and per-endpoint Assistant probes in [`Probes`].
    pub async fn probe(&self, device_id: &str) -> Vec<Probe> {
        let assistant_eps = self.assistant_endpoints(device_id);
        self.probe_with_assistant(device_id, &assistant_eps, true)
            .await;
        self.probes.of(&self.ctx.access.resolve_known_id(device_id))
    }

    /// Probe manual and discovered routes in parallel and return the batch ID.
    /// Migration must check that this batch was published and remains current.
    async fn probe_with_assistant(
        &self,
        device_id: &str,
        assistant_eps: &[AssistantEndpoint],
        prune_assistant: bool,
    ) -> u64 {
        enum Job {
            Manual(usize, String),
            Assistant(AssistantEndpointKey),
        }
        enum Outcome {
            Manual(usize, Probe),
            Assistant(AssistantEndpointKey, Probe),
        }

        let probe_key = self.ctx.access.resolve_known_id(device_id);
        let generation = self.probes.begin(&probe_key);
        let routes = self
            .ctx
            .access
            .known(device_id)
            .map(|h| h.routes)
            .unwrap_or_default();
        let mut jobs = Vec::with_capacity(routes.len() + assistant_eps.len());
        for (i, r) in routes.into_iter().enumerate() {
            jobs.push(Job::Manual(i, r.address));
        }
        for ep in assistant_eps {
            jobs.push(Job::Assistant((
                ep.address.clone(),
                ep.socks5,
                ep.scope.clone(),
            )));
        }
        let mut set = tokio::task::JoinSet::new();
        let mut manual_found: Vec<(usize, Probe)> = Vec::new();
        let mut assistant_found: Vec<(AssistantEndpointKey, Probe)> = Vec::new();
        let mut iter = jobs.into_iter();
        let spawn_job = |set: &mut tokio::task::JoinSet<Outcome>, job: Job| {
            let id = device_id.to_owned();
            let dialer = self.clone();
            set.spawn(async move {
                match job {
                    Job::Manual(i, addr) => Outcome::Manual(
                        i,
                        probe_address(&addr, &id, &dialer.ctx, &dialer.assistant).await,
                    ),
                    Job::Assistant(key) => {
                        let p = dialer.probe_discovered(&id, &key).await;
                        Outcome::Assistant(key, p)
                    }
                }
            });
        };
        for _ in 0..MAX_PROBE_CONCURRENCY {
            let Some(job) = iter.next() else {
                break;
            };
            spawn_job(&mut set, job);
        }
        while let Some(res) = set.join_next().await {
            if let Ok(done) = res {
                match done {
                    Outcome::Manual(i, p) => manual_found.push((i, p)),
                    Outcome::Assistant(k, p) => assistant_found.push((k, p)),
                }
            }
            if let Some(job) = iter.next() {
                spawn_job(&mut set, job);
            }
        }
        manual_found.sort_by_key(|(i, _)| *i);
        let found: Vec<Probe> = manual_found.into_iter().map(|(_, p)| p).collect();
        self.probes.publish(
            &probe_key,
            generation,
            Some(found),
            assistant_found,
            prune_assistant,
        );
        generation
    }

    /// Probes only `assistant_eps` with bounded concurrency (`MAX_PROBE_CONCURRENCY`).
    async fn probe_assistant_only(
        &self,
        device_id: &str,
        assistant_eps: &[AssistantEndpoint],
        prune_assistant: bool,
    ) {
        let probe_key = self.ctx.access.resolve_known_id(device_id);
        let generation = self.probes.begin(&probe_key);
        let mut set = tokio::task::JoinSet::new();
        let mut assistant_found: Vec<(AssistantEndpointKey, Probe)> = Vec::new();
        let mut iter = assistant_eps.iter().cloned();
        let spawn_ep = |set: &mut tokio::task::JoinSet<(AssistantEndpointKey, Probe)>,
                        ep: AssistantEndpoint| {
            let id = device_id.to_owned();
            let dialer = self.clone();
            set.spawn(async move {
                let key = (ep.address, ep.socks5, ep.scope);
                let p = dialer.probe_discovered(&id, &key).await;
                (key, p)
            });
        };
        for _ in 0..MAX_PROBE_CONCURRENCY {
            let Some(ep) = iter.next() else {
                break;
            };
            spawn_ep(&mut set, ep);
        }
        while let Some(res) = set.join_next().await {
            if let Ok(pair) = res {
                assistant_found.push(pair);
            }
            if let Some(ep) = iter.next() {
                spawn_ep(&mut set, ep);
            }
        }
        self.probes.publish(
            &probe_key,
            generation,
            None,
            assistant_found,
            prune_assistant,
        );
    }
}

/// What one round of dialing a Device ID came to.
enum Dialed {
    /// A handshake ran on some route.
    Outcome(session::Outcome),
    /// No route answered, or every one was a squatter; the resume token, if
    /// any, is handed back unused.
    Nothing(session::Failure, Option<zeroize::Zeroizing<String>>),
}

/// Completed network failures and the route that received an accepting verdict.
#[derive(Default)]
struct Attempt {
    sequence: u64,
    failed: Vec<String>,
    accepted: bool,
}

impl Attempt {
    /// Publish evidence when accepted, before a possibly long-lived session runs.
    fn accept(&mut self, stale: &Stale, device: &str, network: Option<&str>, watch: bool) {
        self.accepted = true;
        if let Some(network) = network {
            stale.recovered(device, network, self.sequence);
            self.failed.retain(|n| n != network);
        }
        if !watch && !self.failed.is_empty() {
            let _ = stale.record_failures(device, self.sequence, &self.failed, false);
        }
        self.failed.clear();
    }
}

/// Runs the session on the first target that answers (`race`) and proves to
/// be the device. Another device answering leaves all untried targets
/// eligible. Notes how each address, Assistant endpoint, and the route that
/// carried the session went (`Access::note_route`, `Access::note_assistant_route`,
/// `Probes`), and the network each connection ran over (`session::dials`).
/// Inputs: `nodes`, the running nodes and their networks' ids.
/// Returns the outcome and evidence for the networks actually tried.
#[allow(clippy::too_many_arguments)]
async fn dial(
    ctx: &Arc<Ctx>,
    dialer: &Dialer,
    id: u64,
    stop: &Arc<tokio::sync::Notify>,
    (ids, nodes, route): (&[String], &[Core], &Choice),
    targets: &[Target],
    mode: crate::transport::TransportMode,
    device_id: &str,
    password: &zeroize::Zeroizing<String>,
    want: &[Permission],
    watch: bool,
    resume: Option<zeroize::Zeroizing<String>>,
) -> (Dialed, Attempt) {
    let probes = &dialer.probes;
    let probe_key = ctx.access.resolve_known_id(device_id);
    let mut rest = targets.to_vec();
    let delegated_only = matches!(route, Choice::KyokaiNetwork)
        || (matches!(route, Choice::Network) && !nodes.is_empty());
    let mut failure = session::Failure::Unreachable;
    let mut attempt = Attempt {
        sequence: dialer.stale.begin(),
        ..Default::default()
    };
    while !rest.is_empty() {
        let mut failed = Vec::new();
        let won = race_links(
            dialer,
            device_id,
            (&rest, delegated_only),
            nodes,
            mode,
            resume.is_some(),
            &mut failed,
        )
        .await;
        for &i in &failed {
            match &rest[i] {
                Target::Addr { address, .. } => {
                    let _ = ctx.access.note_route(device_id, address, None);
                }
                Target::Assistant {
                    address,
                    socks5,
                    scope,
                    ..
                } => {
                    probes.note_assistant_fail(&probe_key, address, *socks5, scope, "unreachable");
                }
                Target::Net(c) => attempt.failed.extend(ids.get(c.node).cloned()),
            }
        }
        let Some((i, link)) = won else {
            break;
        };
        let target = rest[i].clone();
        let network = match &target {
            Target::Net(c) => ids.get(c.node).map_or(0, |n| network_number(n)),
            Target::Assistant { route_kind, .. } if route_kind == "direct" => 0,
            Target::Assistant { .. }
            | Target::Addr {
                socks5: Some(_), ..
            } => ASSISTANT_NETWORK,
            Target::Addr { socks5: None, .. } => 0,
        };
        let endpoint = match &target {
            Target::Assistant {
                address,
                socks5,
                scope,
                ..
            } => Some((address.clone(), *socks5, scope.clone())),
            _ => None,
        };
        session::dials(
            ctx,
            id,
            target.address(),
            network,
            target.route_kind(),
            endpoint,
        );
        let builtin = match &target {
            Target::Net(c) => ids.get(c.node).map(String::as_str),
            _ => None,
        };
        // Observe the verdict on the same future. Never restart sign-in or
        // send credentials to another route after an ambiguous outcome.
        let mut connection = std::pin::pin!(session::connect_link(
            ctx.clone(),
            id,
            stop.clone(),
            link,
            device_id.to_owned(),
            password.clone(),
            want.to_vec(),
            resume.clone(),
        ));
        let outcome = std::future::poll_fn(|cx| {
            let progress = connection.as_mut().poll(cx);
            if !attempt.accepted && session::route_accepted(ctx, id) {
                attempt.accept(&dialer.stale, device_id, builtin, watch);
            }
            progress
        })
        .await;
        // A connection let go for silence over the network: its direct link
        // goes too, so the redial and the host's answers take the relay.
        if session::went_silent(ctx, id)
            && let Target::Net(c) = &target
            && let Some(Core::Native(n)) = nodes.get(c.node)
        {
            drop_links(n.clone(), c.ip);
        }
        // A squatter with another key fails the handshake, and so does a
        // device whose key is not the one pinned: try the rest. The pinned
        // host not reached anywhere is told as a changed key.
        if let Some(f) = passed_by(&outcome, &failure) {
            failure = f;
            match &target {
                Target::Addr { address, .. } => {
                    let _ = ctx.access.note_route(device_id, address, None);
                }
                Target::Assistant {
                    address,
                    socks5,
                    scope,
                    ..
                } => {
                    let state = match outcome {
                        session::Outcome::WrongDevice => "other-device",
                        _ => "broken",
                    };
                    probes.note_assistant_fail(&probe_key, address, *socks5, scope, state);
                }
                Target::Net(_) => {}
            }
            // The winner may have overtaken an earlier, valid network.
            // Retry cancelled attempts, skipping only completed failures.
            failed.push(i);
            failed.sort_unstable();
            for index in failed.into_iter().rev() {
                rest.remove(index);
            }
            continue;
        }
        // What the session saw of its route, for the next ranking.
        let connected = attempt.accepted;
        if !connected
            && let Some(network) = builtin
            && session::unanswered(ctx, id)
        {
            attempt.failed.push(network.to_owned());
        }
        let seen = session::route_seen(ctx, id);
        match &target {
            Target::Assistant {
                address,
                socks5,
                scope,
                route_kind,
            } => {
                if connected {
                    let (rtt, kbps) = seen.unwrap_or_default();
                    probes.note_assistant_ok(&probe_key, address, *socks5, scope, rtt, kbps);
                    if route_kind == "direct" {
                        let _ = ctx.access.note_route(device_id, address, Some((rtt, kbps)));
                    } else {
                        let _ = ctx
                            .access
                            .note_assistant_route(device_id, Some((rtt, kbps)));
                    }
                } else {
                    probes.note_assistant_fail(&probe_key, address, *socks5, scope, "broken");
                }
            }
            Target::Net(_) | Target::Addr { .. } => {
                if let Some(seen) = seen {
                    let _ = ctx
                        .access
                        .note_route(device_id, target.address(), Some(seen));
                }
            }
        }
        return (Dialed::Outcome(outcome), attempt);
    }
    (Dialed::Nothing(failure, resume), attempt)
}

/// Whether a session's outcome on one route passes on to the next route,
/// and the failure to report if no route reaches the device: a changed key
/// outranks a wrong device (one route reached a device that proved the
/// Device ID with a key other than the pinned one).
/// Returns: None when the outcome ends the dialing.
fn passed_by(outcome: &session::Outcome, so_far: &session::Failure) -> Option<session::Failure> {
    match outcome {
        session::Outcome::KeyChanged => Some(session::Failure::KeyChanged),
        session::Outcome::WrongDevice if matches!(so_far, session::Failure::KeyChanged) => {
            Some(session::Failure::KeyChanged)
        }
        session::Outcome::WrongDevice => Some(session::Failure::WrongDevice),
        session::Outcome::Done | session::Outcome::Lost { .. } => None,
    }
}

/// Parsed Kyokai EasyTier mesh hostname (`MyGo-Network/peerdisc` compatible):
/// canonical `kyokai-<16hex>-<4hexport>`, canonical `kyokai-<16hex>`, or
/// legacy `Kyokai-<9digits>`.
#[derive(Clone, Debug, PartialEq, Eq)]
enum MeshPeerName {
    Node { node_id: String, port: u16 },
    Legacy { legacy_id: String, port: u16 },
}

/// Parses a Kyokai EasyTier mesh peer hostname in either canonical
/// `kyokai-<16hex>[-<4hexport>]` or legacy `Kyokai-<9digits>` format.
fn parse_mesh_hostname(raw: &str) -> Option<MeshPeerName> {
    let trimmed = raw.trim();
    let lower = trimmed.to_ascii_lowercase();
    let rest = lower.strip_prefix("kyokai-")?;
    if rest.is_empty() {
        return None;
    }
    if let Some((id_part, port_part)) = rest.split_once('-') {
        if id_part.len() == 16
            && id_part.bytes().all(|b| b.is_ascii_hexdigit())
            && port_part.len() == 4
            && port_part.bytes().all(|b| b.is_ascii_hexdigit())
        {
            let port = u16::from_str_radix(port_part, 16).ok()?;
            if port != 0 {
                return Some(MeshPeerName::Node {
                    node_id: id_part.to_owned(),
                    port,
                });
            }
        }
        return None;
    }
    if rest.len() == 16 && rest.bytes().all(|b| b.is_ascii_hexdigit()) {
        return Some(MeshPeerName::Node {
            node_id: rest.to_owned(),
            port: KYOKAI_PORT,
        });
    }
    if identity::is_legacy_id(rest) {
        return Some(MeshPeerName::Legacy {
            legacy_id: rest.to_owned(),
            port: KYOKAI_PORT,
        });
    }
    None
}

/// A route to a device in one of the joined networks: the node it goes
/// through (an index into the nodes dialed), its virtual address and port,
/// whether the path is direct, and its latency.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Candidate {
    node: usize,
    ip: Ipv4Addr,
    port: u16,
    direct: bool,
    latency: i32,
}

/// Puts the candidates in the order they are tried: direct paths first, then
/// the lowest latency; the networks' own order otherwise.
fn order(candidates: &mut [Candidate]) {
    candidates.sort_by_key(|c| (!c.direct, c.latency.max(0)));
}

/// The routes that announce `device_id` in every joined standalone EasyTier
/// network (at most MAX_CANDIDATES in each), in `order`.
/// Notes: matches both canonical `kyokai-<16hex>-<4hexport>` hostnames and
/// legacy `Kyokai-<9digits>` hostnames directly, falling back to parallel
/// 1-RTT `session::identify` probes across online legacy peers when a 16-hex
/// `NodeID` is not yet mapped.
async fn candidates(
    nodes: &[Core],
    device_id: &str,
    ctx: &Ctx,
    node_ids: &NodeIdCache,
) -> Vec<Candidate> {
    if nodes.is_empty() {
        return Vec::new();
    }
    let mut snapshots: Vec<(usize, Seen)> = Vec::with_capacity(nodes.len());
    for (n, node) in nodes.iter().enumerate() {
        if let Some(seen) = node.seen().await {
            snapshots.push((n, seen));
        }
    }
    if identity::is_legacy_id(device_id) {
        let known_node = node_ids.node_for(device_id);
        return match_hostname_candidates(&snapshots, known_node.as_deref(), Some(device_id));
    }
    if !identity::is_node_id(device_id) {
        return Vec::new();
    }
    // Fast path: direct canonical `kyokai-<16hex>[-<4hexport>]` match or known
    // legacy 9-digit alias match.
    let legacy_hint = ctx
        .access
        .legacy_id_for(device_id)
        .or_else(|| node_ids.legacy_for(device_id));
    let fast = match_hostname_candidates(&snapshots, Some(device_id), legacy_hint.as_deref());
    if !fast.is_empty() {
        return fast;
    }
    // Slow path: probe online legacy "Kyokai-<9digits>" peers in parallel via
    // 1-RTT session::identify.
    let self_legacy = ctx.identity.device_id();
    let mut to_probe: Vec<Candidate> = Vec::new();
    let mut seen_ips: HashSet<(usize, Ipv4Addr)> = HashSet::new();
    for (n, seen) in &snapshots {
        for r in &seen.peers {
            let Some(MeshPeerName::Legacy { legacy_id, port }) = parse_mesh_hostname(&r.hostname)
            else {
                continue;
            };
            if legacy_id == self_legacy {
                continue;
            }
            let Some(ip) = r.ip else {
                continue;
            };
            if seen_ips.insert((*n, ip)) {
                to_probe.push(Candidate {
                    node: *n,
                    ip,
                    port,
                    direct: r.direct,
                    latency: r.latency,
                });
                if to_probe.len() >= MAX_DISCOVERY_PROBES {
                    break;
                }
            }
        }
        if to_probe.len() >= MAX_DISCOVERY_PROBES {
            break;
        }
    }
    let mut set = tokio::task::JoinSet::new();
    for c in to_probe {
        let Some(core) = nodes.get(c.node).cloned() else {
            continue;
        };
        let device = device_id.to_owned();
        set.spawn(async move {
            let _slots = probe_slots(&device).await;
            let look = async {
                let stream = core.connect_port(c.ip, c.port).await?;
                session::identify(stream).await.ok()
            };
            let info = tokio::time::timeout(PROBE_WAIT, look).await.ok().flatten();
            (c, info)
        });
    }
    collect_legacy_matches(set, device_id, ctx, node_ids).await
}

/// Drain all concurrent legacy lookups even when an earlier peer failed or timed out.
async fn collect_legacy_matches(
    mut set: tokio::task::JoinSet<(Candidate, Option<session::IdentifyInfo>)>,
    device_id: &str,
    ctx: &Ctx,
    node_ids: &NodeIdCache,
) -> Vec<Candidate> {
    let mut matched = Vec::new();
    while let Some(result) = set.join_next().await {
        let Ok((c, Some(info))) = result else {
            continue;
        };
        if let Some(nid) = &info.node_id {
            node_ids.record(nid, &info.legacy_id);
            let _ = ctx.access.promote_host(
                &info.host_key,
                info.pq_key.as_deref(),
                &info.legacy_id,
                nid,
            );
            if nid == device_id {
                matched.push(c);
            }
        }
    }
    order(&mut matched);
    matched
}

/// Extracts candidates matching canonical `kyokai-<node_id>[-<porthex>]` or
/// legacy `Kyokai-<legacy_id>` from already-fetched node snapshots, at most
/// `MAX_CANDIDATES` per node.
fn match_hostname_candidates(
    snapshots: &[(usize, Seen)],
    target_node_id: Option<&str>,
    target_legacy_id: Option<&str>,
) -> Vec<Candidate> {
    let mut out = Vec::new();
    for (n, seen) in snapshots {
        out.extend(
            seen.peers
                .iter()
                .filter_map(|r| {
                    let parsed = parse_mesh_hostname(&r.hostname)?;
                    let port = match parsed {
                        MeshPeerName::Node { node_id, port }
                            if target_node_id.is_some_and(|want| want == node_id) =>
                        {
                            port
                        }
                        MeshPeerName::Legacy { legacy_id, port }
                            if target_legacy_id.is_some_and(|want| want == legacy_id) =>
                        {
                            port
                        }
                        _ => return None,
                    };
                    Some(Candidate {
                        node: *n,
                        ip: r.ip?,
                        port,
                        direct: r.direct,
                        latency: r.latency,
                    })
                })
                .take(MAX_CANDIDATES),
        );
    }
    order(&mut out);
    out
}

/// The instance id other devices compute for a Device ID.
pub fn instance_id(device_id: &str) -> Uuid {
    Uuid::new_v5(&KYOKAI_NS, device_id.as_bytes())
}

/// A port of LISTEN_PORTS free for both TCP and UDP on every IPv4 address
/// and none of `taken` (this engine's other nodes, which may not have bound
/// theirs yet), or None: EasyTier refuses to start when a listener it was
/// given cannot bind, so a node runs without one when every port is taken.
fn free_port(taken: &[u16]) -> Option<u16> {
    LISTEN_PORTS.into_iter().find(|port| {
        !taken.contains(port)
            && std::net::TcpListener::bind((Ipv4Addr::UNSPECIFIED, *port)).is_ok()
            && std::net::UdpSocket::bind((Ipv4Addr::UNSPECIFIED, *port)).is_ok()
    })
}

/// Builds a network's node configuration: this device's instance id and
/// hostname (the same in every network), no TUN, DHCP, data plane
/// whitelists that admit only Kyokai's port. With `direct`, hole punching, UPnP and direct
/// connections, preferring UDP, and listeners on `listen` (TCP and UDP) so
/// that devices on the same network connect directly; without it nothing
/// listens or waits for unsolicited packets, but the node still dials a
/// device that listens (TCP first, an outgoing connection no firewall asks
/// about), so a device with direct connections on reaches it directly too.
/// Every node refuses EasyTier's QUIC and KCP proxy input (a network member
/// could otherwise open a connection to this computer's loopback, guarded
/// only by the port whitelist) and peers of other networks at its listener
/// (`private_mode`: no relaying of foreign networks); Kyokai's sessions
/// never use those proxies.
/// The node also asks for forward error correction on its UDP connections
/// (`enable_udp_fec`): either end of a connection may ask, so a connection
/// to any EasyTier node that supports it repairs most lone losses without a
/// retransmission, for at least a fifth more bytes on that connection.
/// Notes: an official core runs this configuration's text (`config_text`)
/// with the network's own options over it (`external::merged`), without the
/// forward error correction, which an older core may not know.
#[allow(clippy::too_many_arguments)]
fn config(
    s: &Profile,
    device_id: &str,
    hostname: &str,
    host_port: u16,
    direct: bool,
    latency_first: bool,
    udp_fec: bool,
    listen: Option<u16>,
) -> anyhow::Result<TomlConfig> {
    use easytier_core::config::toml::{ConfigLoader, FlagsPatch};
    let cfg = TomlConfig::new_from_str(&config_text(
        s,
        device_id,
        hostname,
        host_port,
        direct,
        latency_first,
        listen,
    ))?;
    cfg.patch_flags(FlagsPatch {
        enable_udp_fec: Some(udp_fec),
        ..Default::default()
    });
    Ok(cfg)
}

/// The text of a network's node configuration (`config`).
fn config_text(
    s: &Profile,
    device_id: &str,
    hostname: &str,
    host_port: u16,
    direct: bool,
    latency_first: bool,
    listen: Option<u16>,
) -> String {
    // JSON string literals are valid TOML basic strings, which keeps user
    // input from changing the document's structure.
    let q = |v: &str| serde_json::to_string(v).unwrap_or_default();
    let peers: String = s
        .servers
        .iter()
        .map(|p| format!("[[peer]]\nuri = {}\n", q(p)))
        .collect();
    let effective_hostname = if hostname.trim().is_empty() {
        format!("Kyokai-{device_id}")
    } else {
        hostname.trim().to_owned()
    };
    let whitelist = if host_port != 0 && host_port != KYOKAI_PORT {
        format!(r#""{KYOKAI_PORT}", "{host_port}""#)
    } else {
        format!(r#""{KYOKAI_PORT}""#)
    };
    let toml = format!(
        r#"
instance_name = "kyokai-{profile}"
instance_id = "{id}"
hostname = {hostname}
dhcp = true
listeners = [{listeners}]
tcp_whitelist = [{whitelist}]
udp_whitelist = [{whitelist}]
{stun}
[network_identity]
network_name = {name}
network_secret = {secret}

{peers}
[flags]
no_tun = true
default_protocol = "{protocol}"
disable_udp_hole_punching = {off}
disable_tcp_hole_punching = {off}
disable_sym_hole_punching = {off}
disable_upnp = {off}
latency_first = {latency_first}
disable_quic_input = true
disable_kcp_input = true
private_mode = true
"#,
        hostname = q(&effective_hostname),
        off = !direct,
        protocol = if direct { "udp" } else { "tcp" },
        listeners = match listen.filter(|_| direct) {
            Some(port) => format!(r#""tcp://0.0.0.0:{port}", "udp://0.0.0.0:{port}""#),
            None => String::new(),
        },
        // STUN only serves hole punching; its UDP sockets on every address
        // would make Windows Firewall ask too.
        stun = if direct {
            ""
        } else {
            "stun_servers = []
stun_servers_v6 = []
"
        },
        id = instance_id(device_id),
        profile = s.id,
        name = q(&s.name),
        secret = q(&s.secret),
    );
    toml
}

/// Checks a network's settings at the local API boundary.
fn validate(s: &Profile) -> Result<(), String> {
    if s.servers.is_empty() || s.name.is_empty() {
        return Err("a network needs a server and a network name".into());
    }
    if s.label.chars().count() > MAX_LABEL || s.label.chars().any(char::is_control) {
        return Err("the network's name here is too long or has control characters".into());
    }
    if s.servers.len() > MAX_SERVERS {
        return Err(format!("at most {MAX_SERVERS} servers"));
    }
    if s.name.chars().count() > 64 || s.name.chars().any(char::is_control) {
        return Err("the network name is too long or has control characters".into());
    }
    if s.secret.chars().any(char::is_control) {
        return Err("the network secret has control characters".into());
    }
    for server in &s.servers {
        let (scheme, rest) = server
            .split_once("://")
            .ok_or_else(|| format!("{server:?} is not a server URL"))?;
        if !SCHEMES.contains(&scheme) {
            return Err(format!(
                "{scheme:?} servers are not supported (use {})",
                SCHEMES.join(", ")
            ));
        }
        if rest.is_empty() || server.chars().any(|c| c.is_whitespace() || c.is_control()) {
            return Err(format!("{server:?} is not a server URL"));
        }
    }
    Ok(())
}

fn is_weak(secret: &str) -> bool {
    !secret.is_empty() && secret.chars().count() < STRONG_SECRET_LEN
}

/// The NAT type as a stable name (enums cross boundaries as names).
fn nat_name(n: i32) -> &'static str {
    match NatType::try_from(n).unwrap_or(NatType::Unknown) {
        NatType::Unknown => "unknown",
        NatType::OpenInternet => "open",
        NatType::NoPat => "no-pat",
        NatType::FullCone => "full-cone",
        NatType::Restricted => "restricted",
        NatType::PortRestricted => "port-restricted",
        NatType::Symmetric => "symmetric",
        NatType::SymUdpFirewall => "symmetric-firewall",
        NatType::SymmetricEasyInc | NatType::SymmetricEasyDec => "symmetric-easy",
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Saved names use dedicated DNS or a scoped proxy, never system resolution.
    #[test]
    fn saved_overlay_names_never_reach_system_resolution() {
        let mut snap = AssistantSnapshot::default();
        for name in [
            "fixture.ET.NET.",
            "fixture.test.ts.net",
            "fixture.mygo.internal",
        ] {
            let saved = normalize_address(name).unwrap();
            if saved.ends_with(".mygo.internal") {
                assert!(snap.socks5_for_address(&saved).is_err());
            } else {
                assert_eq!(snap.socks5_for_address(&saved), Ok(None));
            }
            assert!(system_lookup_target(name).is_err());
            assert!(system_lookup_target(&saved).is_err());
        }
        assert!(system_lookup_target("fixture.example").is_ok());
        assert!(system_lookup_target("fixture.local").is_ok());
        assert!(system_lookup_target("et.net").is_err());
        assert!(system_lookup_target("fixture\u{3002}et.net").is_err());
        let proxy = SocketAddr::from((Ipv4Addr::LOCALHOST, KYOKAI_PORT));
        let name = "fixture.et.net";
        snap.enabled = true;
        snap.connected = true;
        snap.dataplane = "tun".into();
        assert_eq!(snap.socks5_for_address(name), Ok(None));
        snap.socks5_by_network = Some(HashMap::new());
        assert_eq!(snap.socks5_for_address(name), Ok(None));
        snap.suspended = true;
        assert!(snap.socks5_for_address(name).is_err());
        snap.suspended = false;
        snap.dataplane = "userspace_socks5".into();
        assert!(snap.socks5_for_address(name).is_err());
        snap.dataplane = "tun".into();
        snap.socks5_by_network = Some(HashMap::from([("a".into(), None)]));
        assert!(snap.socks5_for_address(name).is_err());
        snap.socks5_by_network = Some(HashMap::from([("a".into(), Some(proxy))]));
        assert_eq!(snap.socks5_for_address(name), Ok(Some(proxy)));
        snap.socks5_by_network
            .as_mut()
            .unwrap()
            .insert("b".into(), None);
        assert!(snap.socks5_for_address(name).is_err());
        snap.peers = vec![AssistantPeer {
            network_id: "a".into(),
            public_net_id: String::new(),
            verified: true,
            node_id: None,
            legacy_id: None,
            endpoints: vec![name.into()],
            network_kind: "easytier".into(),
            rtt_ms: None,
            direct: true,
            via_socks5: false,
        }];
        assert_eq!(snap.socks5_for_address(name), Ok(Some(proxy)));
        snap.suspended = true;
        assert!(snap.socks5_for_address(name).is_err());
    }

    /// A wildcard UDP source alone proves neither the destination nor loopback authority.
    #[test]
    fn inbound_network_requires_destination_or_independent_admission() {
        let peer = IpAddr::V6(Ipv6Addr::from(2u128));
        let local = IpAddr::V6(Ipv6Addr::from(3u128));
        let lo = IpAddr::V4(Ipv4Addr::LOCALHOST);
        let mut snap = AssistantSnapshot {
            enabled: true,
            connected: true,
            inbound_overlay: true,
            inbound_loopback: true,
            overlay_cidrs: vec![(peer, 128)],
            overlay_local_ips: vec![local],
            ..Default::default()
        };
        let classify =
            |ip, dst, direct, external| inbound_network(ip, dst, direct, external, Some(&snap));
        assert_eq!(classify(peer, None, false, false), None);
        assert_eq!(classify(peer, None, true, false), Some(0));
        assert_eq!(classify(peer, Some(peer), false, false), None);
        assert_eq!(
            classify(peer, Some(local), false, false),
            Some(ASSISTANT_NETWORK)
        );
        assert_eq!(classify(lo, None, false, false), None);
        assert_eq!(classify(lo, None, true, false), Some(0));
        assert_eq!(classify(lo, Some(lo), false, true), Some(EXTERNAL_NETWORK));
        assert_eq!(
            classify(lo, Some(lo), false, false),
            Some(ASSISTANT_NETWORK)
        );
        snap.overlay_local_ips.clear();
        assert_eq!(
            inbound_network(peer, Some(local), false, false, Some(&snap)),
            None
        );
        snap.inbound_loopback = false;
        assert_eq!(
            inbound_network(lo, Some(lo), false, false, Some(&snap)),
            None
        );
    }

    /// Both TCP and datagram dials must filter addresses returned by the final resolver.
    #[test]
    fn resolved_direct_addresses_exclude_interceptors() {
        let bad = Ipv4Addr::new(198, 18, 0, 3);
        let good = Ipv4Addr::new(10, 3, 1, 2);
        let inputs = [
            SocketAddr::from((good, 443)),
            SocketAddr::from((bad, 443)),
            SocketAddr::from((bad.to_ipv6_mapped(), 443)),
        ];
        assert_eq!(
            inputs
                .into_iter()
                .filter(usable_direct_address)
                .collect::<Vec<_>>(),
            [inputs[0]]
        );
    }

    /// A failed legacy lookup must not hide later matches on different networks.
    #[tokio::test]
    async fn legacy_lookup_drains_after_failure() {
        let ctx = session::tests::device("1.6.3");
        let id = "0123456789abcdef";
        let mut set = tokio::task::JoinSet::new();
        let candidate = Candidate {
            node: 0,
            ip: Ipv4Addr::LOCALHOST,
            port: KYOKAI_PORT,
            direct: true,
            latency: 1,
        };
        set.spawn(async move { (candidate, None) });
        tokio::task::yield_now().await;
        for node in [1, 2] {
            set.spawn(async move {
                (
                    Candidate { node, ..candidate },
                    Some(session::IdentifyInfo {
                        legacy_id: "123456789".into(),
                        node_id: Some(id.into()),
                        host_key: String::new(),
                        pq_key: None,
                        name: None,
                    }),
                )
            });
        }
        let found = collect_legacy_matches(set, id, &ctx, &NodeIdCache::default()).await;
        assert_eq!(found.len(), 2);
        assert_ne!(found[0].node, found[1].node);
    }

    /// Explicit proxy requirements must not even connect to a reachable local listener.
    #[tokio::test]
    async fn identify_without_required_proxy_never_opens_tcp() {
        let listener = tokio::net::TcpListener::bind((Ipv4Addr::LOCALHOST, 0))
            .await
            .unwrap();
        let address = listener.local_addr().unwrap().to_string();
        let ctx = session::tests::device("1.6.3");
        let result = identify_with_assistant_opts(
            &address,
            &ctx,
            &AssistantState::default(),
            Some(Duration::from_millis(200)),
            Some(true),
            "",
        )
        .await;
        assert!(result.is_err());
        assert!(
            tokio::time::timeout(Duration::from_millis(30), listener.accept())
                .await
                .is_err()
        );
    }

    /// Refresh completion order and disconnects cannot overwrite a more recent sample.
    #[test]
    fn probe_publication_requires_current_generation() {
        let probes = Probes::default();
        let id = "123456789";
        let old = probes.begin(id);
        let new = probes.begin(id);
        let sample = Probe {
            address: "host.example".into(),
            rtt_ms: Some(8),
            state: "ok",
            at: 1,
        };
        probes.publish(id, new, Some(vec![sample.clone()]), vec![], true);
        assert!(probes.migration_samples(id, new, &[], None).is_some());
        probes.publish(id, old, Some(vec![]), vec![], true);
        assert!(probes.migration_samples(id, old, &[], None).is_none());
        let late = probes.begin(id);
        assert!(probes.migration_samples(id, new, &[], None).is_none());
        probes.invalidate();
        probes.publish(id, late, Some(vec![]), vec![], true);
        assert!(probes.migration_samples(id, late, &[], None).is_none());
        assert_eq!(probes.of(id), vec![sample]);
    }

    /// The same socket on LAN and two overlays carries independent health and delegation.
    #[test]
    fn overlapping_routes_keep_distinct_network_ownership() {
        let id = "0123456789abcdef";
        let mut snapshot = AssistantSnapshot {
            enabled: true,
            connected: true,
            paused_profiles: HashSet::from(["one".into()]),
            paused_networks: HashSet::from(["alpha".into()]),
            ..Default::default()
        };
        snapshot.peers = sanitize_assistant_peers(
            [
                ("lan", "", ""),
                ("easytier", "a", "alpha"),
                ("easytier", "b", "beta"),
            ]
            .into_iter()
            .map(|(kind, network, public)| AssistantPeerInput {
                node_id: id.into(),
                network_kind: kind.into(),
                network_id: network.into(),
                public_net_id: public.into(),
                endpoints: vec!["host.example:47310".into()],
                direct: true,
                verified: true,
                ..Default::default()
            })
            .collect(),
        );
        let eps = snapshot.endpoints_for(id, None);
        assert_eq!(eps.len(), 3);
        assert_eq!(eps.iter().filter(|ep| ep.delegated).count(), 1);
        let lan = &eps[0];
        let probes = Probes::default();
        let current = (lan.address.clone(), None, lan.scope.clone());
        let batch = probes.begin(id);
        let sample = Probe {
            address: lan.address.clone(),
            rtt_ms: Some(4),
            state: "ok",
            at: 1,
        };
        probes.publish(
            id,
            batch,
            Some(vec![]),
            vec![(current.clone(), sample)],
            true,
        );
        assert!(
            probes
                .migration_samples(id, batch, &eps, Some(&current))
                .unwrap()
                .discovered
                .is_empty()
        );
        assert_eq!(
            probes
                .migration_samples(id, batch, &eps, None)
                .unwrap()
                .discovered,
            vec![(4, true)]
        );
        probes.invalidate();
        assert!(probes.migration_samples(id, batch, &eps, None).is_none());
        snapshot.dataplane = "userspace_socks5".into();
        assert_eq!(snapshot.endpoints_for(id, None), vec![lan.clone()]);
        let first: SocketAddr = "127.0.0.1:32001".parse().unwrap();
        let second: SocketAddr = "127.0.0.1:32002".parse().unwrap();
        snapshot.socks5_by_network = Some(HashMap::from([
            ("a".into(), Some(first)),
            ("b".into(), Some(second)),
        ]));
        let routed = snapshot.endpoints_for(id, None);
        assert_eq!(routed.len(), 3);
        assert_eq!(routed[0], *lan);
        assert_eq!(routed[1].socks5, Some(first));
        assert_eq!(routed[2].socks5, Some(second));
        assert!(snapshot.socks5_for_address(&lan.address).is_err());
        assert!(snapshot.socks5_for_peer("", true).is_err());
        snapshot
            .socks5_by_network
            .as_mut()
            .unwrap()
            .insert("a".into(), None);
        assert_eq!(
            snapshot.endpoints_for(id, None),
            vec![lan.clone(), routed[2].clone()]
        );
        assert!(snapshot.socks5_for_address("host.et.net:47310").is_err());
    }

    /// A timed-out node stays fenced across syncs until its own completion arrives.
    #[test]
    fn late_stop_honors_current_suspension_and_join_intent() {
        let dir = std::env::temp_dir().join(format!("kyokai-late-stop-{}", std::process::id()));
        let ctx = session::tests::device("1.6.3");
        let mut net = Network::start(ctx.access.secrets(), ctx.clone(), false, &dir).unwrap();
        let p = profile(&["tcp://127.0.0.1:1"], "example", "");
        let id = p.id.clone();
        net.stored.profiles.push(p);
        let (tx, done) = std::sync::mpsc::channel();
        net.stopping.insert(
            id.clone(),
            PendingStop {
                done,
                timed_out: false,
            },
        );
        net.finish_stops(&HashMap::from([(id.clone(), false)]));
        assert!(!net.has_node(&id));
        assert!(net.restart_node(&id).is_err());
        let result = net.sync_assistant(AssistantSync::default()).unwrap();
        assert_eq!(result["stopped_profiles"][id.as_str()], json!(false));
        assert!(!net.has_node(&id));
        tx.send(()).unwrap();
        let result = net
            .sync_assistant(AssistantSync {
                suspended: true,
                ..Default::default()
            })
            .unwrap();
        assert!(result["stopped_profiles"].is_null());
        assert!(!net.has_node(&id));
        net.stored.profiles.last_mut().unwrap().joined = false;
        net.sync_assistant(AssistantSync::default()).unwrap();
        assert!(!net.has_node(&id));
        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// Reject unsafe or shared loopback bindings before replacing the current snapshot.
    #[test]
    fn scoped_proxy_table_is_validated_and_replaced_atomically() {
        let dir = std::env::temp_dir().join(format!("kyokai-proxy-table-{}", std::process::id()));
        let ctx = session::tests::device("1.6.3");
        let mut net = Network::start(ctx.access.secrets(), ctx.clone(), false, &dir).unwrap();
        let sync = |routes: Value| {
            serde_json::from_value::<AssistantSync>(json!({
                "enabled": true, "connected": true, "dataplane": "userspace_socks5",
                "socks5_by_network": routes,
                "peers": [{"network_id": "a", "node_id": "0123456789abcdef", "endpoints": ["desk.example:47310"]}]
            })).unwrap()
        };
        net.sync_assistant(sync(json!({"a":"127.0.0.1:32001"})))
            .unwrap();
        for invalid in [
            json!({"a":"192.0.2.1:32001"}),
            json!({"a":"127.0.0.1:0"}),
            json!({"a":"127.0.0.1:32001","b":"127.0.0.1:32001"}),
        ] {
            assert!(net.sync_assistant(sync(invalid)).is_err());
        }
        let routes = || {
            net.assistant
                .lock()
                .unwrap()
                .endpoints_for("0123456789abcdef", None)
        };
        assert_eq!(routes()[0].socks5, Some("127.0.0.1:32001".parse().unwrap()));
        net.sync_assistant(sync(json!({"b":"127.0.0.1:32002"})))
            .unwrap();
        assert!(
            net.assistant
                .lock()
                .unwrap()
                .endpoints_for("0123456789abcdef", None)
                .is_empty()
        );
        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// A single attempt counts each network once and recovery is network-specific.
    #[test]
    fn failures_on_other_networks_survive_recovery() {
        let stale = Stale::default();
        let id = "123456789";
        assert_eq!(
            stale.failed(id, &["a".into(), "b".into(), "a".into()]),
            None
        );
        stale.reached(id, "b");
        assert_eq!(
            stale.failed(id, &["b".into(), "a".into()]),
            Some("a".into())
        );
    }

    /// Ending an older session cannot erase a later failure or revive a recovered one.
    #[test]
    fn concurrent_attempts_preserve_observation_order() {
        let stale = Stale::default();
        let id = "123456789";
        let a = [String::from("a")];
        let old = stale.begin();
        assert_eq!(stale.failed(id, &a), None);
        stale.recovered(id, "a", old);
        assert_eq!(stale.failed(id, &a), Some(a[0].clone()));

        let late = stale.begin();
        stale.reached(id, "a");
        assert_eq!(stale.record_failures(id, late, &a, false), None);
        assert_eq!(stale.failed(id, &a), None);
        assert_eq!(stale.failed(id, &a), Some(a[0].clone()));

        let slow = stale.begin();
        let fast = stale.begin();
        assert_eq!(stale.record_failures(id, fast, &a, true), None);
        assert_eq!(
            stale.record_failures(id, slow, &a, true),
            Some(a[0].clone())
        );
        assert_eq!(stale.record_failures(id, fast, &a, true), None);
        assert_eq!(stale.failed(id, &a), None);
    }

    /// An accepted route takes effect while its session is still running.
    #[test]
    fn acceptance_publishes_other_failures_once_before_session_end() {
        let stale = Stale::default();
        let id = "123456789";
        let a = [String::from("a")];
        let b = [String::from("b")];
        assert_eq!(stale.failed(id, &a), None);
        let mut attempt = Attempt {
            sequence: stale.begin(),
            failed: vec![a[0].clone(), b[0].clone(), a[0].clone()],
            ..Default::default()
        };
        attempt.accept(&stale, id, Some("a"), false);
        assert_eq!(stale.failed(id, &a), None);
        assert_eq!(stale.failed(id, &b), Some(b[0].clone()));
        assert_eq!(
            stale.record_failures(id, attempt.sequence, &attempt.failed, false),
            None
        );
        assert_eq!(stale.failed(id, &b), None);
    }

    /// Direct endpoint updates distinguish omission, an empty snapshot and a stale port.
    #[test]
    fn direct_adverts_follow_the_bound_port_and_host_role() {
        let dir = std::env::temp_dir().join(format!("kyokai-net-adverts-{}", std::process::id()));
        let ctx = session::tests::device("1.6.3");
        ctx.access.set_serve(crate::access::Serve::All);
        ctx.access
            .set_by_address(crate::access::ByAddress {
                on: true,
                ..Default::default()
            })
            .unwrap();
        let mut net = Network::start(ctx.access.secrets(), ctx.clone(), false, &dir).unwrap();
        let port = net.active_host_port().unwrap();
        let endpoint = format!("host.local:{port}");
        let stale = format!("old.local:{}", if port == 1 { 2 } else { 1 });
        let initial = net
            .sync_assistant(AssistantSync {
                direct_endpoints: Some(vec![endpoint, stale]),
                ..Default::default()
            })
            .unwrap();
        assert_eq!(initial["inbound_protocols"][0], "tcp");
        assert_eq!(ctx.access.advertised_direct_endpoints().len(), 1);
        net.sync_assistant(AssistantSync::default()).unwrap();
        assert_eq!(ctx.access.advertised_direct_endpoints().len(), 1);
        net.sync_assistant(serde_json::from_value(json!({"direct_endpoints":[]})).unwrap())
            .unwrap();
        assert!(ctx.access.advertised_direct_endpoints().is_empty());
        ctx.access.set_serve(crate::access::Serve::None);
        net.reconcile_listeners();
        assert!(net.active_host_port().is_none());
        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// A UDP bind failure must leave TCP registered without promising UDP on that port.
    #[test]
    fn tcp_only_loopback_is_reported_and_retained() {
        let dir = std::env::temp_dir().join(format!("kyokai-net-tcp-only-{}", std::process::id()));
        let ctx = session::tests::device("1.6.3");
        ctx.access.set_serve(crate::access::Serve::All);
        ctx.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..Default::default()
            })
            .unwrap();
        let mut net = Network::start(ctx.access.secrets(), ctx.clone(), false, &dir).unwrap();
        let handle = net.rt.handle().clone();
        let entered = handle.enter();
        let listener = listen_tcp(IpAddr::V4(Ipv4Addr::LOCALHOST), 0).unwrap();
        let addr = listener.local_addr().unwrap();
        let _occupied = std::net::UdpSocket::bind(addr).unwrap();
        net.serve_local(listener, addr.port());
        drop(entered);
        let sync = AssistantSync {
            enabled: true,
            connected: true,
            inbound_loopback: true,
            ..Default::default()
        };
        for _ in 0..2 {
            let result = net.sync_assistant(sync.clone()).unwrap();
            assert_eq!(result["inbound_port"], json!(addr.port()));
            assert_eq!(result["inbound_protocols"], json!(["tcp"]));
            assert!(result["inbound_error"].is_string());
        }
        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// A replacement listener set reserves a single port across all available families.
    #[tokio::test]
    async fn common_port_is_reserved_before_replacement() {
        let ip = IpAddr::V6(Ipv6Addr::LOCALHOST);
        let Ok(occupied) = listen_tcp(ip, 0) else {
            return;
        };
        let (port, listeners) = common_tcp_port(&[ip], true).unwrap();
        assert_ne!(port, occupied.local_addr().unwrap().port());
        assert_eq!(listeners.len(), 2);
        assert!(
            listeners
                .values()
                .all(|s| s.local_addr().unwrap().port() == port)
        );
    }

    /// Exercises the real dialer, authenticated session and viewer queue
    /// across a silent cut. Only timings and codec details leave the test.
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    #[ignore = "live embedded nodes on the LAN address and a view-only desktop session"]
    async fn desktop_recovery_after_direct_cut() {
        use crate::media::packet;
        use crate::threenode::{configured, direct, free_port, lan_ip, node, until};
        let ip = lan_ip();
        let tcp = |port| format!("tcp://{}", SocketAddr::new(ip, port));
        let joined = |id: &str, n| Node {
            id: id.to_owned(),
            node: Some(Core::Native(n)),
            serving: None,
            failed: Arc::default(),
            listen: None,
            seen: Arc::default(),
            lan: Arc::default(),
            restarted: None,
        };
        for backup in [false, true] {
            let host = session::tests::device("1.3.3");
            let controller = session::tests::device("1.3.3");
            let device_id = host.identity.device_id();
            let name = format!("Kyokai-{device_id}");
            let password = zeroize::Zeroizing::new(Uuid::new_v4().simple().to_string());
            host.access
                .set_password_grants(vec![Permission::ViewScreen])
                .unwrap();
            host.access
                .slots
                .lock()
                .unwrap()
                .set_temporary(&password, &host.identity.public_key())
                .unwrap();
            let network = Uuid::new_v4().simple().to_string();
            let relay_uri = tcp(free_port(ip));
            let relay = node(&network, 1, Some(relay_uri.clone()), &[], false, "").await;
            let port = free_port(ip);
            let a = configured(
                &network,
                2,
                Some(tcp(port)),
                std::slice::from_ref(&relay_uri),
                false,
                "",
                &name,
            );
            let mut servers = vec![tokio::spawn(serve_node(
                a.clone(),
                host.clone(),
                1,
                KYOKAI_PORT,
                Arc::default(),
            ))];
            let proxy = crate::testproxy::Proxy::start(SocketAddr::new(ip, port)).await;
            let b = node(
                &network,
                3,
                None,
                &[relay_uri, tcp(proxy.addr().port())],
                true,
                "",
            )
            .await;
            until("primary direct link and relay", || async {
                direct(&b, &a).await && direct(&b, &relay).await && direct(&a, &relay).await
            })
            .await;
            let dialer = Dialer {
                nodes: Arc::new(Mutex::new(vec![joined("1", b.clone())])),
                ctx: controller.clone(),
                probes: Arc::default(),
                stale: Arc::default(),
                transport: Arc::default(),
                assistant: Arc::default(),
                node_ids: Arc::default(),
            };
            until("primary announcement", || async {
                !candidates(
                    &running(&dialer.nodes).1,
                    &device_id,
                    &controller,
                    &dialer.node_ids,
                )
                .await
                .is_empty()
            })
            .await;
            let (id, work) = dialer
                .start(Ask {
                    device_id: device_id.clone(),
                    route: Choice::Network,
                    password,
                    want: vec![Permission::ViewScreen],
                    remember: session::Remember::default(),
                    kind: session::Kind::Desktop,
                })
                .unwrap();
            let (queue, tx) = controller.sessions.media(id).unwrap();
            let task = tokio::spawn(work);
            let mut nodes = vec![a.clone(), b.clone(), relay];
            let next = |tag, wait| {
                let start = Instant::now();
                loop {
                    if let Ok(p) = queue.pop(Duration::from_millis(30))
                        && p.first() == Some(&tag)
                    {
                        return p;
                    }
                    assert!(
                        start.elapsed() < wait,
                        "missing packet {tag} (backup={backup})"
                    );
                }
            };
            let wait = Duration::from_secs(12);
            let first = next(packet::VIDEO_START, wait);
            let initial: crate::media::VideoStart = serde_json::from_slice(&first[1..]).unwrap();
            next(packet::FRAME, wait);
            if initial.placeholder.is_none() {
                tx.send(json!({"type":"quality", "preset":"best", "fps":30, "i444":false, "size":"auto"})).await.unwrap();
                if initial.codec != "av1" {
                    let changed = next(packet::VIDEO_START, wait);
                    let sharp: crate::media::VideoStart =
                        serde_json::from_slice(&changed[1..]).unwrap();
                    assert_eq!((sharp.width, sharp.height), (initial.width, initial.height));
                    assert!(matches!(sharp.codec.as_str(), "av1" | "vp9-sw") && !sharp.hardware);
                    next(packet::FRAME, wait);
                }
            }
            if backup {
                let second = Uuid::new_v4().simple().to_string();
                let uri = tcp(free_port(ip));
                let peer = configured(&second, 2, Some(uri.clone()), &[], false, "", &name);
                servers.push(tokio::spawn(serve_node(
                    peer.clone(),
                    host.clone(),
                    2,
                    KYOKAI_PORT,
                    Arc::default(),
                )));
                let local = node(&second, 3, None, &[uri], true, "").await;
                dialer
                    .nodes
                    .lock()
                    .unwrap()
                    .push(joined("2", local.clone()));
                until("second network announcement", || async {
                    candidates(
                        &running(&dialer.nodes).1,
                        &device_id,
                        &controller,
                        &dialer.node_ids,
                    )
                    .await
                    .iter()
                    .any(|c| c.node == 1)
                })
                .await;
                nodes.extend([peer, local]);
            }
            let stats = next(packet::STATS, wait);
            let stats: Value = serde_json::from_slice(&stats[1..]).unwrap();
            assert_eq!(stats["transport"], "quic");
            assert!(direct(&b, &a).await);
            let cut = Instant::now();
            proxy.cut();
            let resumed = next(packet::VIDEO_START, wait);
            let stream: crate::media::VideoStart = serde_json::from_slice(&resumed[1..]).unwrap();
            next(packet::FRAME, wait);
            let first_frame = cut.elapsed();
            let current = if session::network_busy(&controller, 0, 2) {
                "backup"
            } else {
                "relay"
            };
            println!(
                "desktop recovery: {current} after {first_frame:?}, {}x{} {}",
                stream.width, stream.height, stream.codec
            );
            assert_eq!(current == "backup", backup);
            assert!(!direct(&b, &a).await);
            assert!(first_frame < Duration::from_secs(8));
            if !backup {
                let healed = Instant::now();
                proxy.heal();
                until("direct path returns", || direct(&b, &a)).await;
                tx.send(json!({"type":"key-frame"})).await.unwrap();
                next(packet::VIDEO_START, wait);
                next(packet::FRAME, wait);
                println!(
                    "desktop recovery: direct again and a frame after {:?}",
                    healed.elapsed()
                );
            }
            controller.sessions.close(id).unwrap();
            tokio::time::timeout(Duration::from_secs(3), task)
                .await
                .unwrap()
                .unwrap();
            for server in servers {
                server.abort();
            }
            for n in nodes {
                n.stop().await;
            }
        }
    }

    /// Regression: tokio installed its SIGCHLD handler without SA_ONSTACK
    /// with the first child anyone started (EasyTier's `networksetup` on
    /// macOS), and the Go process the core runs in aborted when that
    /// child's exit was signalled on a Go thread (CI's ABI smoke test on
    /// macOS). The handler has the flag before any child, and keeps it.
    #[cfg(any(target_os = "linux", target_os = "macos"))]
    #[tokio::test]
    async fn sigchld_runs_on_the_signal_stack() {
        let on_stack = || {
            // SAFETY: reads the current action into a zeroed struct.
            let action = unsafe {
                let mut action: libc::sigaction = std::mem::zeroed();
                assert_eq!(
                    libc::sigaction(libc::SIGCHLD, std::ptr::null(), &mut action),
                    0
                );
                action
            };
            ![libc::SIG_DFL, libc::SIG_IGN].contains(&action.sa_sigaction)
                && action.sa_flags & libc::SA_ONSTACK != 0
        };
        sigchld_on_stack();
        assert!(on_stack());
        let status = tokio::process::Command::new("/bin/sh")
            .arg("-c")
            .arg("exit 0")
            .status()
            .await
            .unwrap();
        assert!(status.success() && on_stack());
    }

    /// A peer is on this LAN when one of its addresses lies in one of this
    /// device's private subnets, never through loopback, link-local,
    /// Tailscale's 100.64/10, EasyTier's virtual subnet, this device's own
    /// address or a subnet wider than /8.
    #[test]
    fn a_peer_is_on_the_lan_only_in_a_private_subnet_of_this_device() {
        let ip = |s: &str| s.parse::<Ipv4Addr>().unwrap();
        let home = [(ip("192.168.1.10"), ip("255.255.255.0"))];
        let virt = Some((ip("10.126.126.1"), 24));
        for (name, theirs, ours, virtual_net, want) in [
            ("same /24", vec!["192.168.1.20"], &home[..], virt, true),
            (
                "one of several",
                vec!["172.17.0.1", "192.168.1.20"],
                &home[..],
                virt,
                true,
            ),
            ("another /24", vec!["192.168.2.20"], &home[..], virt, false),
            ("no addresses", vec![], &home[..], virt, false),
            (
                "this device's own address",
                vec!["192.168.1.10"],
                &home[..],
                virt,
                false,
            ),
            (
                "loopback",
                vec!["127.0.0.1"],
                &[(ip("127.0.0.2"), ip("255.0.0.0"))][..],
                None,
                false,
            ),
            (
                "link-local",
                vec!["169.254.3.4"],
                &[(ip("169.254.1.1"), ip("255.255.0.0"))][..],
                None,
                false,
            ),
            (
                "Tailscale",
                vec!["100.64.0.7"],
                &[(ip("100.64.0.3"), ip("255.192.0.0"))][..],
                None,
                false,
            ),
            (
                "public",
                vec!["8.8.4.4"],
                &[(ip("8.8.8.8"), ip("255.255.0.0"))][..],
                None,
                false,
            ),
            (
                "virtual subnet",
                vec!["10.126.126.2"],
                &[(ip("10.126.126.5"), ip("255.0.0.0"))][..],
                virt,
                false,
            ),
            (
                "10/8 beside the virtual subnet",
                vec!["10.1.2.3"],
                &[(ip("10.1.2.4"), ip("255.0.0.0"))][..],
                virt,
                true,
            ),
            (
                "wider than /8",
                vec!["10.1.2.3"],
                &[(ip("10.1.2.4"), ip("254.0.0.0"))][..],
                None,
                false,
            ),
            (
                "no local addresses",
                vec!["192.168.1.20"],
                &[][..],
                None,
                false,
            ),
        ] {
            let theirs: Vec<Ipv4Addr> = theirs.iter().map(|s| ip(s)).collect();
            assert_eq!(on_lan(&theirs, ours, virtual_net), want, "{name}");
        }
    }

    /// A changed host key, like a wrong device, passes on to the next route
    /// (regression: it ended the dialing, though the pinned host might
    /// answer on another route); reached nowhere, the changed key is told,
    /// whatever wrong devices answered on other routes.
    #[test]
    fn a_changed_key_tries_the_next_route_and_is_told_last() {
        use session::{Failure as F, Outcome as O};
        let lost = || O::Lost {
            token: zeroize::Zeroizing::new("t".into()),
            connected: false,
        };
        for (outcome, so_far, next) in [
            (O::KeyChanged, F::Unreachable, Some(F::KeyChanged)),
            (O::KeyChanged, F::WrongDevice, Some(F::KeyChanged)),
            (O::WrongDevice, F::KeyChanged, Some(F::KeyChanged)),
            (O::WrongDevice, F::Unreachable, Some(F::WrongDevice)),
            (O::Done, F::KeyChanged, None),
            (lost(), F::WrongDevice, None),
        ] {
            assert_eq!(passed_by(&outcome, &so_far), next);
        }
    }

    /// The status shows a node's view only while it is recent and the node
    /// answered (never stale data as current).
    #[test]
    fn a_stale_or_unanswered_view_is_not_shown() {
        let now = Instant::now() + Duration::from_secs(60);
        let view = Seen {
            address: None,
            nat: "unknown",
            reached: true,
            peers: Vec::new(),
        };
        for (age, answered, shown) in [
            (Duration::ZERO, true, true),
            (SEEN_EVERY, true, true),
            (SEEN_STALE, true, true),
            (SEEN_STALE + Duration::from_millis(1), true, false),
            (Duration::ZERO, false, false),
        ] {
            let reading = (now - age, answered.then(|| view.clone()));
            assert_eq!(current(Some(&reading), now).is_some(), shown, "{age:?}");
        }
        assert!(current(None, now).is_none());
    }

    /// A host started again listens at once although its last listener
    /// closed a connection (TIME-WAIT on the port); regression: a Linux host
    /// restarted after a session listened nowhere for a minute.
    #[cfg(unix)]
    #[tokio::test]
    async fn the_port_is_listened_on_again_after_a_closed_connection() {
        let any = IpAddr::V4(Ipv4Addr::LOCALHOST);
        // A port of its own, free now.
        let port = std::net::TcpListener::bind((Ipv4Addr::LOCALHOST, 0))
            .unwrap()
            .local_addr()
            .unwrap()
            .port();
        let first = listen_tcp(any, port).unwrap();
        let client = tokio::net::TcpStream::connect((Ipv4Addr::LOCALHOST, port))
            .await
            .unwrap();
        let (served, _) = first.accept().await.unwrap();
        // The listening side closes first, so the port keeps TIME-WAIT.
        drop(served);
        drop(client);
        drop(first);
        tokio::time::sleep(Duration::from_millis(200)).await;
        assert!(listen_tcp(any, port).is_ok());
    }

    /// Auto ranks routes that answer first, then those not failing, then
    /// those not remembered slow, by round trip (unknown last), direct
    /// before relayed.
    #[test]
    fn routes_rank_by_latency_history_and_failures() {
        let r = |a: &str, rtt: Option<u32>, reachable: bool, direct: bool, kbps: u32, fails: u8| {
            Standing {
                address: a.into(),
                rtt_ms: rtt,
                reachable,
                direct,
                kbps,
                fails,
            }
        };
        let order = |routes: Vec<Standing>| -> Vec<String> {
            rank_routes(routes).into_iter().map(|s| s.address).collect()
        };
        // By latency.
        assert_eq!(
            order(vec![
                r("wan", Some(40), true, true, 0, 0),
                r("lan", Some(2), true, true, 0, 0),
                r("", Some(230), true, false, 0, 0)
            ]),
            ["lan", "wan", ""]
        );
        // One that does not answer goes last, whatever its latency.
        assert_eq!(
            order(vec![
                r("lan", Some(1), false, true, 0, 0),
                r("", Some(230), true, false, 0, 0)
            ]),
            ["", "lan"]
        );
        // Remembered slow (below 8 Mbit/s and half the best) goes behind.
        assert_eq!(
            order(vec![
                r("slow", Some(5), true, true, 1_500, 0),
                r("", Some(60), true, true, 20_000, 0)
            ]),
            ["", "slow"]
        );
        // Slow only next to a far better one: alone it is not slow.
        assert_eq!(
            order(vec![
                r("a", Some(5), true, true, 6_000, 0),
                r("b", Some(60), true, true, 9_000, 0)
            ]),
            ["a", "b"]
        );
        // Two failures in a row go behind; unknown latency after known.
        assert_eq!(
            order(vec![
                r("failing", Some(1), true, true, 0, 2),
                r("unknown", None, true, true, 0, 0),
                r("known", Some(90), true, true, 0, 0)
            ]),
            ["known", "unknown", "failing"]
        );
        // Direct before relayed at equal latency.
        assert_eq!(
            order(vec![
                r("", Some(20), true, false, 0, 0),
                r("x", Some(20), true, true, 0, 0)
            ]),
            ["x", ""]
        );
    }

    /// A host's chosen route reads back as the route.
    #[test]
    fn a_chosen_route_reads_back() {
        assert_eq!(Choice::from_prefer(""), Choice::Auto);
        assert_eq!(Choice::from_prefer("assistant"), Choice::Assistant);
        assert_eq!(Choice::from_prefer("kyokai"), Choice::KyokaiNetwork);
        assert_eq!(Choice::from_prefer("network"), Choice::Network);
        assert_eq!(
            Choice::from_prefer("10.0.0.5"),
            Choice::Address("10.0.0.5".into())
        );
    }

    fn profile(servers: &[&str], name: &str, secret: &str) -> Profile {
        Profile {
            id: "00000000000000a1".into(),
            label: String::new(),
            servers: servers.iter().map(|s| s.to_string()).collect(),
            name: name.into(),
            secret: secret.into(),
            joined: true,
            toml: String::new(),
        }
    }

    #[test]
    fn validation() {
        let labelled = |label: &str| Profile {
            label: label.into(),
            ..profile(&["tcp://a:1"], "n", "")
        };
        let cases = [
            (profile(&["tcp://example.org:11010"], "kyokai", "s"), true),
            (profile(&["wss://example.org/et"], "kyokai", ""), true),
            // A network needs both now: leaving it is a switch, removing it
            // a request of its own.
            (profile(&[], "", ""), false),
            (profile(&["tcp://example.org:11010"], "", ""), false),
            (profile(&[], "kyokai", ""), false),
            (profile(&["faketcp://example.org:1"], "n", ""), false),
            (profile(&["example.org:11010"], "n", ""), false),
            (profile(&["tcp://"], "n", ""), false),
            (profile(&["tcp://a b"], "n", ""), false),
            (profile(&["tcp://a"], "n\n", ""), false),
            (profile(&["tcp://a"; 9], "n", ""), false),
            (labelled("Home"), true),
            (labelled(&"x".repeat(65)), false),
            (labelled("a\tb"), false),
        ];
        for (p, ok) in cases {
            assert_eq!(
                validate(&p).is_ok(),
                ok,
                "{:?} {:?} {:?}",
                p.servers,
                p.name,
                p.label
            );
        }
    }

    /// Direct connections default to on for new stores, while an explicit
    /// saved `false` is preserved.
    #[test]
    fn direct_defaults_to_on_and_preserves_explicit_off() {
        assert!(Stored::default().direct);
        let omitted: Stored = serde_json::from_str(r#"{"profiles": []}"#).unwrap();
        assert!(omitted.direct);
        let off: Stored = serde_json::from_str(r#"{"direct": false, "profiles": []}"#).unwrap();
        assert!(!off.direct);
    }

    /// An older version's one network becomes the first, joined, with its
    /// direct choice; one without a server never joined anything.
    #[test]
    fn the_old_network_is_moved_in() {
        let old: OldSettings = serde_json::from_str(
            r#"{"servers": ["tcp://a:1"], "name": "home", "secret": "s3", "direct": true}"#,
        )
        .unwrap();
        let s = migrate(old);
        assert!(s.direct);
        let [p] = &s.profiles[..] else {
            panic!("{} networks", s.profiles.len());
        };
        assert_eq!(
            (&p.servers[..], &p.name[..], &p.secret[..], p.joined),
            (&["tcp://a:1".to_owned()][..], "home", "s3", true)
        );
        assert_eq!(p.id.len(), 16);
        let none: OldSettings = serde_json::from_str(r#"{"name": "old", "secret": "s"}"#).unwrap();
        assert!(migrate(none).profiles.is_empty());
    }

    /// Adding joins unless told otherwise; a change keeps what it leaves
    /// out, the secret included; the same network is never joined twice;
    /// there are at most MAX_PROFILES.
    #[test]
    fn networks_are_added_and_changed() {
        let add = |stored: &Stored, name: &str, secret: &str| {
            patched(
                stored,
                ProfileUpdate {
                    servers: Some(vec![" tcp://a:1 ".into()]),
                    name: Some(name.into()),
                    secret: Some(secret.into()),
                    ..Default::default()
                },
            )
        };
        let one = add(&Stored::default(), "home", "s3cret").unwrap();
        let home = one.profiles[0].clone();
        assert!(home.joined);
        assert_eq!(home.servers, ["tcp://a:1"]);
        // A new label only: the secret and the rest stay.
        let renamed = patched(
            &one,
            ProfileUpdate {
                id: Some(home.id.clone()),
                label: Some(" Home ".into()),
                ..Default::default()
            },
        )
        .unwrap();
        let p = &renamed.profiles[0];
        assert_eq!(
            (&p.label[..], &p.secret[..], p.joined),
            ("Home", "s3cret", true)
        );
        assert!(p.same_node(&home), "a new label restarts nothing");
        // The same network again, joined: refused; left, it may be kept.
        let err = add(&renamed, "home", "s3cret").err().unwrap();
        assert!(err.contains("Home"), "{err}");
        let left = patched(
            &renamed,
            ProfileUpdate {
                servers: Some(vec!["tcp://b:2".into()]),
                name: Some("home".into()),
                secret: Some("s3cret".into()),
                joined: Some(false),
                ..Default::default()
            },
        )
        .unwrap();
        assert_eq!(left.profiles.len(), 2);
        assert_ne!(left.profiles[0].id, left.profiles[1].id);
        // No such network; too many.
        assert!(
            patched(
                &left,
                ProfileUpdate {
                    id: Some("nope".into()),
                    ..Default::default()
                }
            )
            .is_err()
        );
        let mut full = Stored::default();
        for i in 0..MAX_PROFILES {
            full = add(&full, &format!("n{i}"), "s").unwrap();
        }
        assert!(add(&full, "one more", "s").is_err());
    }

    /// Every network's node is this device: the same instance id and
    /// hostname, each with an instance name of its own.
    #[test]
    fn every_network_announces_this_device() {
        use easytier_core::config::toml::ConfigLoader;
        let a = profile(&["tcp://a:1"], "home", "s");
        let b = Profile {
            id: "00000000000000b2".into(),
            ..profile(&["tcp://b:1"], "office", "t")
        };
        let (ca, cb) = (
            config(&a, "100000002", "", KYOKAI_PORT, false, false, false, None).unwrap(),
            config(&b, "100000002", "", KYOKAI_PORT, false, false, false, None).unwrap(),
        );
        assert_eq!(ca.get_id(), cb.get_id());
        assert_eq!(ca.get_id(), instance_id("100000002"));
        assert_eq!(
            (ca.get_hostname(), cb.get_hostname()),
            ("Kyokai-100000002".into(), "Kyokai-100000002".into())
        );
        assert_ne!(ca.get_inst_name(), cb.get_inst_name());
    }

    /// A device's name is looked at once, then again only NAME_AGAIN later
    /// and never twice at a time; a look that reached nobody keeps the last
    /// name, one that reached the device without a name clears it.
    #[test]
    fn names_are_looked_at_now_and_then() {
        let names = Names::default();
        let ids = ["1".to_owned(), "2".to_owned()];
        let t0 = Instant::now();
        assert_eq!(names.due(&ids, t0), ids, "never looked at");
        assert!(names.due(&ids, t0 + NAME_AGAIN * 2).is_empty(), "under way");
        names.found("1", Some(Some("Den".into())));
        names.found("2", None);
        assert_eq!(names.of("1").as_deref(), Some("Den"));
        assert_eq!(names.of("2"), None);
        assert!(names.due(&ids, t0 + NAME_AGAIN / 2).is_empty(), "too soon");
        assert_eq!(names.due(&ids, t0 + NAME_AGAIN), ids);
        names.found("1", None);
        assert_eq!(names.of("1").as_deref(), Some("Den"), "nobody reached");
        names.found("2", Some(None));
        assert_eq!(names.due(&ids[..1], t0 + NAME_AGAIN * 2), ["1"]);
        names.found("1", Some(None));
        assert_eq!(names.of("1"), None, "no longer shown");
    }

    /// A network that announces a host yet carries none of its connections
    /// is taken for one-way after STALE_AFTER attempts in a row, per host
    /// and network, counting afresh after that and after any attempt that
    /// reaches the host; the dialer restarts a node by itself at most once
    /// in RESTART_AGAIN (regression: a node that forgot a peer's routes
    /// left it unreachable for up to an hour).
    #[test]
    fn a_network_that_never_carries_is_taken_for_one_way() {
        let stale = Stale::default();
        let (a, b) = ("aaaa".to_owned(), "bbbb".to_owned());
        assert_eq!(stale.failed("100000002", &[a.clone(), b.clone()]), None);
        assert_eq!(
            stale.failed("100000003", std::slice::from_ref(&a)),
            None,
            "per host"
        );
        assert_eq!(
            stale.failed("100000002", &[b.clone(), a.clone()]),
            Some(b.clone())
        );
        // The one named starts over; the other counts on and is named next.
        assert_eq!(
            stale.failed("100000002", &[a.clone(), b.clone()]),
            Some(a.clone())
        );
        assert_eq!(
            stale.failed("100000002", std::slice::from_ref(&b)),
            Some(b.clone())
        );
        stale.failed("100000002", std::slice::from_ref(&a));
        stale.reached("100000002", &a);
        assert_eq!(
            stale.failed("100000002", std::slice::from_ref(&a)),
            None,
            "reached: afresh"
        );
        assert_eq!(
            stale.failed("100000003", std::slice::from_ref(&a)),
            Some(a.clone()),
            "another host's count stays"
        );
        assert_eq!(
            stale.failed("100000002", &[]),
            None,
            "no network announced it"
        );

        let t = Instant::now();
        assert!(stale.may_restart(&a, t));
        assert!(!stale.may_restart(&a, t + RESTART_AGAIN / 2));
        assert!(stale.may_restart(&b, t), "per network");
        assert!(stale.may_restart(&a, t + RESTART_AGAIN));
    }

    /// Direct paths first, then the lowest latency; the networks' order
    /// for the rest.
    #[test]
    /// A healthy session moves only for a clearly better route.
    fn better_routes_must_be_clearly_better() {
        for (now, now_direct, other, other_direct, want) in [
            (100, true, 40, true, true),
            (100, true, 60, true, false),
            (30, true, 12, true, false),
            (60, false, 55, true, true),
            (60, false, 70, true, false),
            (60, true, 55, true, false),
        ] {
            assert_eq!(
                clearly_better(now, now_direct, other, other_direct),
                want,
                "{now} {now_direct} {other} {other_direct}"
            );
        }
    }

    /// A stalled preferred network or a duplicate announcement must not
    /// delay recovery on another joined network. Address preference survives.
    #[test]
    fn resume_races_networks_without_racing_duplicate_announcements() {
        let net = |node, last| {
            Target::Net(Candidate {
                node,
                ip: Ipv4Addr::new(10, 1, 0, last),
                port: KYOKAI_PORT,
                direct: true,
                latency: 20,
            })
        };
        let targets = [net(0, 1), net(0, 2), net(1, 1), net(2, 1), net(1, 2)];
        for (i, slots) in [0, 1, 0, 0, 1].into_iter().enumerate() {
            assert_eq!(start_delay(&targets, i, false), STAGGER * i as u32);
            assert_eq!(start_delay(&targets, i, true), STAGGER * slots);
        }
        let preferred = [
            Target::Addr {
                address: "localhost".into(),
                socks5: None,
            },
            net(0, 1),
            net(1, 1),
        ];
        assert_eq!(start_delay(&preferred, 0, true), Duration::ZERO);
        assert_eq!(start_delay(&preferred, 1, true), STAGGER);
        assert_eq!(start_delay(&preferred, 2, true), STAGGER);
    }

    #[test]
    fn candidates_go_direct_first_then_by_latency() {
        let c = |node, last, direct, latency| Candidate {
            node,
            ip: Ipv4Addr::new(10, 126, 126, last),
            port: KYOKAI_PORT,
            direct,
            latency,
        };
        let mut list = [
            c(0, 1, false, 20),
            c(0, 2, true, 90),
            c(1, 1, false, 5),
            c(1, 2, true, 30),
            c(2, 1, false, 5),
        ];
        order(&mut list);
        assert_eq!(
            list.map(|c| (c.node, c.ip.octets()[3])),
            [(1, 2), (0, 2), (1, 1), (2, 1), (0, 1)]
        );
    }

    /// All networks together: online when one is, the best path to each
    /// device once; an error only when every joined one failed.
    #[test]
    fn networks_add_up() {
        let device = |id: &str, path: &str, ms: i64| json!({"device_id": id, "path": path, "latency_ms": ms});
        let all = aggregate(vec![
            json!({"id": "a", "state": "connecting"}),
            json!({"id": "b", "state": "online", "address": "10.126.126.2", "nat": "open", "listen_port": 47312,
                   "devices": [device("482916735", "relay", 40), device("123456789", "relay", 80)]}),
            json!({"id": "c", "state": "online", "address": "10.0.0.5", "nat": "unknown",
                   "devices": [device("482916735", "direct", 70), device("123456789", "relay", 20)]}),
        ]);
        assert_eq!(
            (&all["state"], &all["address"], &all["listen_port"]),
            (&json!("online"), &json!("10.126.126.2"), &json!(47312))
        );
        assert_eq!(
            all["devices"],
            json!([
                device("482916735", "direct", 70),
                device("123456789", "relay", 20)
            ])
        );
        assert_eq!(all["networks"].as_array().map(Vec::len), Some(3));
        let failed = aggregate(vec![
            json!({"state": "error", "error": "network settings: no"}),
            json!({"state": "off"}),
        ]);
        assert_eq!(
            (&failed["state"], &failed["error"]),
            (&json!("error"), &json!("network settings: no"))
        );
        assert_eq!(
            aggregate(vec![
                json!({"state": "error"}),
                json!({"state": "connecting"})
            ])["state"],
            "connecting"
        );
        assert_eq!(aggregate(Vec::new())["state"], "off");
        assert_eq!(aggregate(Vec::new())["devices"], json!([]));
    }

    /// An address as typed: an IP, domain, or URL (`http://`, `https://`,
    /// `tcp://`, `kyokai://`) with Kyokai's port unless it names one.
    #[test]
    fn addresses_as_typed() {
        for (address, want) in [
            ("192.168.1.20", Some(("192.168.1.20", 47310))),
            (" 192.168.1.20:5000 ", Some(("192.168.1.20", 5000))),
            ("office.example.org", Some(("office.example.org", 47310))),
            (
                "office.example.org:9000",
                Some(("office.example.org", 9000)),
            ),
            ("fe80::1", Some(("fe80::1", 47310))),
            (
                "[fd7a:115c:a1e0::1]:47312",
                Some(("fd7a:115c:a1e0::1", 47312)),
            ),
            ("[fe80::1]", Some(("fe80::1", 47310))),
            ("tcp://a:1", Some(("a", 1))),
            (
                "https://office.example.org:47310/connect",
                Some(("office.example.org", 47310)),
            ),
            (
                "http://192.168.1.20:5000/status?x=1",
                Some(("192.168.1.20", 5000)),
            ),
            (
                "kyokai://[fd7a:115c:a1e0::1]:47312/path",
                Some(("fd7a:115c:a1e0::1", 47312)),
            ),
            (
                "KYOKAI://workstation.local./",
                Some(("workstation.local", 47310)),
            ),
            ("", None),
            ("a b", None),
            ("ftp://a:1", None),
            ("https://user:pass@office.example.org", None),
            ("192.168.1.0/24", None),
            ("a:0", None),
            ("a:x", None),
            (":47310", None),
            ("[nope]:1", None),
        ] {
            let got = split_address(address).ok();
            let want = want.map(|(h, p)| (h.to_owned(), p));
            assert_eq!(got, want, "{address:?}");
        }
        for (raw, want) in [
            ("https://Workstation.Local:47310/foo", "workstation.local"),
            ("http://192.168.1.20:47310/", "192.168.1.20"),
            ("tcp://192.168.1.20:54321/bar", "192.168.1.20:54321"),
            ("kyokai://[fd7a:115c:a1e0::1]:47310", "fd7a:115c:a1e0::1"),
            (
                "kyokai://[fd7a:115c:a1e0::1]:47312/x",
                "[fd7a:115c:a1e0::1]:47312",
            ),
        ] {
            assert_eq!(normalize_address(raw).unwrap(), want, "{raw:?}");
        }
    }

    #[test]
    fn config_quotes_user_input() {
        use easytier_core::config::toml::ConfigLoader;
        let name = "n\"\nnetwork_secret = \"x";
        let s = profile(&["tcp://a:1"], name, "p\"w\\");
        let cfg = config(&s, "100000002", "", KYOKAI_PORT, false, false, false, None).unwrap();
        let identity = cfg.get_network_identity();
        assert_eq!(identity.network_name, name);
        assert_eq!(identity.network_secret.as_deref(), Some("p\"w\\"));
        assert_eq!(cfg.get_hostname(), "Kyokai-100000002");
    }

    #[test]
    fn leaving_accepts_null_lists() {
        let u: Update = serde_json::from_str(r#"{"servers": null, "name": ""}"#).unwrap();
        assert!(u.servers.is_none());
        let u: Update = serde_json::from_str("{}").unwrap();
        assert!(u.name.is_none());
    }

    #[test]
    fn every_node_refuses_proxy_input_and_foreign_networks() {
        use easytier_core::config::toml::ConfigLoader;
        let s = profile(&["tcp://a:1"], "n", "p");
        for (direct, latency_first, udp_fec) in [
            (false, false, false),
            (true, false, true),
            (false, true, true),
            (true, true, false),
        ] {
            let f = config(
                &s,
                "100000002",
                "",
                KYOKAI_PORT,
                direct,
                latency_first,
                udp_fec,
                Some(47_311),
            )
            .unwrap()
            .get_flags();
            // A network member must never reach this computer's loopback
            // through EasyTier's QUIC or KCP proxy, nor use a listening node as
            // a relay for its own network.
            assert!(f.disable_quic_input && f.disable_kcp_input && f.private_mode);
            assert_eq!(f.latency_first, latency_first);
            assert_eq!(f.enable_udp_fec, udp_fec);
        }
    }

    #[test]
    fn latency_first_reads_as_off_from_older_settings() {
        let s: Stored = serde_json::from_str(r#"{"direct":true,"profiles":[]}"#).unwrap();
        assert!(s.direct && !s.latency_first);
        assert_eq!(s.transport, crate::transport::TransportMode::Auto);
        assert_eq!(s.udp_fec, crate::transport::UdpFecMode::Auto);
    }

    #[test]
    fn the_runtime_uses_half_the_processors_within_bounds() {
        assert!((2..=4).contains(&net_workers()));
    }

    #[test]
    fn direct_paths_are_off_unless_chosen() {
        use easytier_core::config::toml::ConfigLoader;
        let s = profile(&["tcp://a:1"], "n", "p");
        for direct in [false, true] {
            let cfg = config(
                &s,
                "100000002",
                "",
                KYOKAI_PORT,
                direct,
                false,
                false,
                Some(47_311),
            )
            .unwrap();
            let f = cfg.get_flags();
            // Off: nothing waits for unsolicited packets, so no firewall
            // prompt; the node still dials a device that listens (regression:
            // with disable_p2p a device left off kept a LAN peer on the relay).
            assert_eq!(f.disable_udp_hole_punching, !direct);
            assert_eq!(f.disable_tcp_hole_punching, !direct);
            assert_eq!(f.disable_sym_hole_punching, !direct);
            assert_eq!(f.disable_upnp, !direct);
            assert!(!f.disable_p2p);
            assert_eq!(f.default_protocol, if direct { "udp" } else { "tcp" });
            let stun = cfg.get_stun_servers();
            assert_eq!(
                stun.is_some_and(|v| v.is_empty()),
                !direct,
                "no STUN without direct paths"
            );
            // On: devices on the same network reach TCP and UDP listeners
            // directly (never a second UDP-based scheme such as quic:// on the
            // same port, which collides with udp:// and fails with EADDRINUSE).
            let listeners: Vec<String> = cfg
                .get_listeners()
                .unwrap_or_default()
                .iter()
                .map(|u| u.to_string())
                .collect();
            let want: &[&str] = if direct {
                &["tcp://0.0.0.0:47311", "udp://0.0.0.0:47311"]
            } else {
                &[]
            };
            assert_eq!(listeners, want);
            assert!(f.no_tun);
        }
        // No free port: direct paths without a listener.
        let cfg = config(&s, "100000002", "", KYOKAI_PORT, true, false, false, None).unwrap();
        assert!(cfg.get_listeners().unwrap_or_default().is_empty());
    }

    /// Regression for 1.3.2 (`os error 48` / `os error 10048`): starting a
    /// real embedded EasyTier node with `direct = true` and a chosen listen
    /// port must bind its listeners cleanly without port collisions.
    #[tokio::test(flavor = "multi_thread", worker_threads = 2)]
    async fn direct_node_starts_listeners_without_port_collision() {
        let Some(port) = free_port(&[]) else {
            return eprintln!("skipped: no port of the range is free");
        };
        let p = profile(&[], "kyokai-direct-bind-test", "bind-test-secret");
        let cfg = config(
            &p,
            "100000002",
            "",
            KYOKAI_PORT,
            true,
            false,
            false,
            Some(port),
        )
        .unwrap();
        let node = create_native_instance(cfg).unwrap();
        let run = tokio::time::timeout(Duration::from_secs(5), node.start()).await;
        match run {
            Ok(Ok(())) => {}
            Ok(Err(e)) => {
                panic!("direct EasyTier node failed to start listeners on port {port}: {e:#}")
            }
            Err(_) => panic!("direct EasyTier node timed out starting listeners on port {port}"),
        }
        // Also verify Kyokai's data-plane TCP + UDP (QUIC/KCP) listeners bind
        // cleanly once DHCP assigns the node's virtual address.
        let addr_deadline = Instant::now() + Duration::from_secs(5);
        while node.node_snapshot().await.ipv4_addr.is_none() && Instant::now() < addr_deadline {
            tokio::time::sleep(Duration::from_millis(25)).await;
        }
        assert!(
            node.node_snapshot().await.ipv4_addr.is_some(),
            "direct EasyTier node should obtain a DHCP virtual IPv4 address"
        );
        let tcp = node
            .data_plane_tcp_bind(KYOKAI_PORT, Duration::from_secs(3))
            .await
            .expect("data_plane_tcp_bind(47310)");
        let udp = node
            .data_plane_udp_bind(KYOKAI_PORT, Duration::from_secs(3))
            .await
            .expect("data_plane_udp_bind(47310)");
        let hub = crate::transport::UdpHub::from_dataplane(udp, true)
            .expect("UdpHub::from_dataplane(47310)");
        drop((tcp, hub));
        node.stop().await;
    }

    /// The port check finds a port of the range, and skips one taken by
    /// another program or by another of this engine's nodes.
    #[test]
    fn a_taken_listen_port_is_skipped() {
        let Some(first) = free_port(&[]) else {
            return eprintln!("skipped: no port of the range is free");
        };
        let next = free_port(&[first]);
        assert_ne!(next, Some(first), "a port another node has");
        let _held = std::net::UdpSocket::bind((Ipv4Addr::UNSPECIFIED, first)).unwrap();
        let after = free_port(&[]);
        assert_ne!(after, Some(first), "a port another program holds");
        assert!(after.is_none_or(|p| LISTEN_PORTS.contains(&p)));
    }

    /// A network's EasyTier options need the official core, never hold a
    /// key Kyokai sets itself, and are kept as typed otherwise.
    #[test]
    fn easytier_options_are_checked() {
        let mut stored = Stored {
            profiles: vec![profile(&["tcp://a:1"], "n", "0123456789abcdef")],
            ..Stored::default()
        };
        let set = |stored: &Stored, toml: &str| {
            patched(
                stored,
                ProfileUpdate {
                    id: Some("00000000000000a1".into()),
                    toml: Some(toml.into()),
                    ..ProfileUpdate::default()
                },
            )
        };
        assert!(
            set(&stored, "mtu = 1300").is_err(),
            "options without the core"
        );
        // Comments only set nothing, which Kyokai Network takes too.
        assert!(set(&stored, "# none\n").is_ok());
        stored.easytier = Some("v2.7.0".into());
        let refused = set(&stored, "hostname = \"x\"\n[flags]\nno_tun = false\n")
            .err()
            .unwrap();
        assert!(
            refused.contains("hostname") && refused.contains("flags.no_tun"),
            "{refused}"
        );
        assert!(set(&stored, "mtu = ").is_err(), "invalid TOML");
        let kept = set(&stored, "mtu = 1300\n").unwrap();
        assert_eq!(kept.profiles[0].toml, "mtu = 1300\n");
    }

    #[test]
    fn instance_id_is_stable() {
        assert_eq!(
            instance_id("100000002").to_string(),
            "d409b924-1be1-5f9e-b719-f4bdaa8608b1"
        );
    }

    /// Regression: the resume window started at the first drop and never
    /// again, so a session that resumed and dropped a second time more than
    /// RESUME_FOR after the first gave up at once.
    #[test]
    fn a_session_that_resumed_gets_a_fresh_resume_window() {
        use std::time::{Duration, Instant};
        let t0 = Instant::now();
        let s = |n: u64| t0 + Duration::from_secs(n);
        // The first drop opens the window.
        assert_eq!(keep_resuming(None, true, s(0)), (s(0), true));
        // Attempts that do not get through keep it, until it runs out.
        assert_eq!(keep_resuming(Some(s(0)), false, s(30)), (s(0), true));
        assert_eq!(keep_resuming(Some(s(0)), false, s(61)), (s(0), false));
        // A resume that went through and dropped later starts anew.
        assert_eq!(keep_resuming(Some(s(0)), true, s(300)), (s(300), true));
        assert_eq!(keep_resuming(Some(s(300)), false, s(330)), (s(300), true));
    }

    /// `public_net_id` matches `MyGo-Network/netkey.EasyTierKey(name, secret).PublicID()`
    /// byte-for-byte, uses length-prefixed framing to avoid concatenation
    /// collisions, and never exposes raw NetKey bytes.
    #[test]
    fn public_net_id_matches_mygo_netkey_specification() {
        let ref_pub = |name: &str, secret: &str| -> String {
            let mut h = Sha256::new();
            h.update(b"mygo-same-net");
            for part in ["easytier", name, secret] {
                h.update((part.len() as u32).to_be_bytes());
                h.update(part.as_bytes());
            }
            let key = h.finalize();
            let mut p = Sha256::new();
            p.update(b"mygo-netkey-pub\0");
            p.update(key);
            let sum = p.finalize();
            sum[..16].iter().map(|b| format!("{b:02x}")).collect()
        };
        let studio = public_net_id("studio", "top-secret-passphrase");
        assert_eq!(studio.len(), 32);
        assert_eq!(studio, ref_pub("studio", "top-secret-passphrase"));
        assert_eq!(
            public_net_id("home-net", "super-secret"),
            ref_pub("home-net", "super-secret")
        );
        // Length-prefixed framing prevents ("ab", "c") == ("a", "bc").
        assert_ne!(public_net_id("ab", "c"), public_net_id("a", "bc"));
    }

    /// `AssistantSnapshot` fails closed when `overlay_cidrs` is empty, admits
    /// only configured overlay CIDRs and overlay local IPs, routes `.mygo.internal`
    /// / `.et.net` / `.ts.net` and overlay IPs over SOCKS5 in userspace mode,
    /// and rejects public WAN / unrelated LAN IPs.
    #[test]
    fn assistant_snapshot_admits_only_configured_overlay_and_routes_socks5() {
        let mut snap = AssistantSnapshot {
            enabled: true,
            connected: true,
            dataplane: "tun".into(),
            caller_routed: true,
            socks5_addr: None,
            socks5_by_network: None,
            dns_addr: None,
            inbound_loopback: false,
            inbound_overlay: true,
            overlay_cidrs: Vec::new(),
            overlay_local_ips: vec!["10.126.126.2".parse().unwrap()],
            paused_profiles: HashSet::new(),
            paused_networks: HashSet::new(),
            suspended: false,
            peers: sanitize_assistant_peers(vec![AssistantPeerInput {
                node_id: "0123456789abcdef".into(),
                legacy_id: "482916735".into(),
                display_name: "desk".into(),
                endpoints: vec![
                    "10.126.126.9:47310".into(),
                    "desk.mygo.internal:47310".into(),
                    "not a valid endpoint".into(),
                ],
                network_kind: "easytier".into(),
                rtt_ms: Some(18),
                direct: true,
                via_socks5: false,
                ..Default::default()
            }]),
        };
        // Empty overlay_cidrs must fail closed for all LAN, CGNAT, ULA, and WAN IPs.
        assert!(!snap.admits_overlay("192.168.1.50".parse().unwrap()));
        assert!(!snap.admits_overlay("10.0.0.5".parse().unwrap()));
        assert!(!snap.admits_overlay("172.16.0.5".parse().unwrap()));
        assert!(!snap.admits_overlay("100.64.0.5".parse().unwrap()));
        assert!(!snap.admits_overlay("fd7a:115c:a1e0::1".parse().unwrap()));
        assert!(!snap.admits_overlay("8.8.8.8".parse().unwrap()));
        assert!(!snap.admits_loopback());

        // Populate explicit overlay CIDRs: only matching ranges pass.
        snap.overlay_cidrs = vec![
            crate::access::parse_range("100.64.0.0/10").unwrap(),
            crate::access::parse_range("10.126.126.0/24").unwrap(),
        ];
        assert!(snap.admits_overlay("100.64.1.2".parse().unwrap()));
        assert!(snap.admits_overlay("10.126.126.9".parse().unwrap()));
        assert!(!snap.admits_overlay("8.8.8.8".parse().unwrap()));
        assert!(!snap.admits_overlay("192.168.1.50".parse().unwrap()));
        assert!(snap.admits_overlay_local("10.126.126.2".parse().unwrap()));
        assert!(!snap.admits_overlay_local("192.168.1.10".parse().unwrap()));
        snap.inbound_loopback = true;
        assert!(snap.admits_loopback());
        assert!(
            snap.socks5_for_address(&snap.peers[0].endpoints[1])
                .is_err()
        );

        let eps = snap.endpoints_for("0123456789abcdef", None);
        assert_eq!(eps.len(), 2);
        assert_eq!(eps[0].route_kind, "assistant-easytier");
        assert_eq!(eps[0].socks5, None);
        // Legacy ID also resolves the same peer.
        assert_eq!(snap.endpoints_for("482916735", None).len(), 2);

        // Switching to userspace_socks5 routes overlay hosts/IPs via SOCKS5.
        let proxy: SocketAddr = "127.0.0.1:10805".parse().unwrap();
        snap.dataplane = "userspace_socks5".into();
        assert!(snap.socks5_for_address("desk.mygo.internal:47310").is_err());
        assert!(snap.endpoints_for("0123456789abcdef", None).is_empty());
        snap.socks5_addr = Some(proxy);
        assert_eq!(
            snap.socks5_for_address("desk.mygo.internal:47310"),
            Ok(Some(proxy))
        );
        assert_eq!(snap.socks5_for_address("100.64.1.2:47310"), Ok(Some(proxy)));
        assert_eq!(snap.socks5_for_address("8.8.8.8:47310"), Ok(None));
        assert_eq!(
            snap.endpoints_for("0123456789abcdef", None)[0].socks5,
            Some(proxy)
        );
    }

    /// When `by_address.on` is false, `sync_assistant` never binds wildcard
    /// `0.0.0.0:47310` / `[::]:47310`, rejects unspecified `overlay_local_ips`,
    /// fails closed on empty `overlay_cidrs`/`overlay_local_ips`, and records a
    /// non-fatal `inbound_error` when an overlay IP is not present on the host.
    #[test]
    fn assistant_overlay_never_binds_wildcard_when_by_address_is_off() {
        let dir = std::env::temp_dir().join(format!(
            "kyokai-net-overlay-isolation-{}",
            std::process::id()
        ));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = Arc::new(Secrets::memory());
        let ctx = session::tests::device("1.6.0");
        ctx.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let mut net = Network::start(&secrets, ctx, false, &dir).unwrap();

        // Unspecified wildcard address in overlay_local_ips is rejected.
        assert!(
            net.sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_overlay: true,
                overlay_cidrs: vec!["10.126.126.0/24".into()],
                overlay_local_ips: vec!["0.0.0.0".into()],
                ..Default::default()
            })
            .is_err()
        );
        assert!(
            net.sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_overlay: true,
                overlay_cidrs: vec!["10.126.126.0/24".into()],
                overlay_local_ips: vec!["::".into()],
                ..Default::default()
            })
            .is_err()
        );

        // Empty overlay_cidrs / overlay_local_ips binds neither wildcard nor overlay listener.
        let empty = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_overlay: true,
                ..Default::default()
            })
            .unwrap();
        assert!(net.by_address.is_none());
        assert!(net.assistant_overlay.is_empty());
        assert_eq!(empty["inbound_port"], Value::Null);

        // Specific overlay IP absent on host OS records non-fatal error when
        // loopback is off, and STILL never falls back to wildcard 0.0.0.0:47310.
        let missing = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_loopback: false,
                inbound_overlay: true,
                overlay_cidrs: vec!["198.51.100.0/24".into()],
                overlay_local_ips: vec!["198.51.100.42".into()],
                ..Default::default()
            })
            .unwrap();
        assert!(net.by_address.is_none());
        assert!(net.assistant_overlay.is_empty());
        assert!(missing["inbound_error"].is_string());

        // Desktop Privileged Fusion Mode: inbound_loopback=true + non-host
        // overlay_local_ips suppresses AddrNotAvailable cleanly and still never
        // binds wildcard 0.0.0.0:47310.
        let fusion = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_loopback: true,
                inbound_overlay: true,
                overlay_cidrs: vec!["198.51.100.0/24".into()],
                overlay_local_ips: vec!["198.51.100.42".into()],
                ..Default::default()
            })
            .unwrap();
        assert!(net.by_address.is_none());
        assert!(net.assistant_overlay.is_empty());
        if net.local.is_some() {
            assert_eq!(fusion["inbound_port"], json!(KYOKAI_PORT));
            assert_eq!(fusion["inbound_error"], Value::Null);
        }

        // Clearing inbound_overlay and inbound_loopback clears all listeners cleanly.
        let cleared = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "tun".into(),
                inbound_loopback: false,
                inbound_overlay: false,
                ..Default::default()
            })
            .unwrap();
        assert_eq!(cleared["inbound_error"], Value::Null);

        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// `Network::sync_assistant` validates loopback-only SOCKS5 addresses,
    /// cleanly pauses and resumes joined profiles without deleting them, and
    /// clears peers when the Assistant disconnects.
    #[test]
    fn assistant_sync_pauses_and_resumes_profiles_without_deleting_them() {
        let dir =
            std::env::temp_dir().join(format!("kyokai-net-assistant-test-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = Arc::new(Secrets::memory());
        let ctx = session::tests::device("1.6.0");
        ctx.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let mut net = Network::start(&secrets, ctx, false, &dir).unwrap();

        // Add an unjoined profile so no real EasyTier network is dialed.
        net.set_profile(
            &secrets,
            ProfileUpdate {
                servers: Some(vec!["tcp://127.0.0.1:1".into()]),
                name: Some("studio".into()),
                secret: Some("top-secret-passphrase".into()),
                joined: Some(false),
                ..Default::default()
            },
        )
        .unwrap();
        let pid = net.stored.profiles[0].id.clone();

        // Non-loopback SOCKS5 address is rejected.
        let bad = net.sync_assistant(AssistantSync {
            enabled: true,
            connected: true,
            dataplane: "userspace_socks5".into(),
            socks5_addr: Some("192.168.1.5:1080".into()),
            ..Default::default()
        });
        assert!(bad.is_err());

        // Mark profile joined in-memory without spawning a live server dial,
        // then pause it via sync_assistant.
        net.stored.profiles[0].joined = true;
        let res = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "userspace_socks5".into(),
                socks5_addr: Some("127.0.0.1:19888".into()),
                paused_profiles: vec![pid.clone()],
                peers: Some(vec![AssistantPeerInput {
                    node_id: "0123456789abcdef".into(),
                    endpoints: vec!["10.126.126.9:47310".into()],
                    network_kind: "tailscale".into(),
                    rtt_ms: Some(12),
                    direct: true,
                    via_socks5: true,
                    ..Default::default()
                }]),
                ..Default::default()
            })
            .unwrap();
        assert_eq!(res["paused_profiles"], json!([pid]));
        assert!(net.is_paused_by_assistant(&pid));
        assert!(net.stored.profiles[0].joined, "saved profile stays joined");
        assert!(
            net.restart_node(&pid).is_err(),
            "restarting a paused profile is refused"
        );
        let profs = net.profiles();
        assert_eq!(
            profs["profiles"][0]["public_net_id"],
            json!(public_net_id("studio", "top-secret-passphrase"))
        );
        assert_eq!(profs["profiles"][0]["paused_by_assistant"], json!(true));
        let st = net.status(true);
        assert_eq!(st["networks"][0]["state"], json!("paused"));
        assert_eq!(st["networks"][0]["paused_by_assistant"], json!(true));

        // Incremental route upsert preserves existing peers and adds new ones.
        let up = net
            .update_assistant_routes(AssistantRoutesUpdate {
                replace: false,
                peers: vec![AssistantPeerInput {
                    node_id: "fedcba9876543210".into(),
                    endpoints: vec!["100.64.0.9:47310".into()],
                    network_kind: "tailscale".into(),
                    ..Default::default()
                }],
            })
            .unwrap();
        assert_eq!(up["peers"], json!(2));

        // A disconnected snapshot keeps arbitration in force until explicit release.
        let pause: AssistantSync = serde_json::from_value(json!({
            "enabled":true, "connected":false, "paused_profiles":[pid], "direct_endpoints":[]
        }))
        .unwrap();
        let held = net.sync_assistant(pause).unwrap();
        assert_eq!(held["paused_profiles"], json!([pid]));
        assert!(!net.has_node(&pid));
        assert!(net.is_paused_by_assistant(&pid));
        assert!(net.restart_node(&pid).is_err());
        // Recovery during grace must keep the same joined profile stopped.
        let held = AssistantSync {
            enabled: true,
            connected: true,
            paused_profiles: vec![pid.clone()],
            ..Default::default()
        };
        net.sync_assistant(held.clone()).unwrap();
        assert!(!net.has_node(&pid));
        // Expiry and explicit disable both release a still-joined profile.
        for enabled in [true, false] {
            net.sync_assistant(AssistantSync {
                connected: false,
                ..held.clone()
            })
            .unwrap();
            assert!(!net.has_node(&pid));
            let release = AssistantSync {
                enabled,
                connected: false,
                paused_profiles: if enabled { vec![] } else { vec![pid.clone()] },
                ..Default::default()
            };
            let mut started = None;
            for _ in 0..2 {
                let result = net.sync_assistant(release.clone()).unwrap();
                assert_eq!(result["paused_profiles"], json!([]));
                assert!(net.stored.profiles[0].joined);
                let (ids, nodes) = running(&net.nodes);
                assert_eq!(ids.as_slice(), std::slice::from_ref(&pid));
                let Core::Native(instance) = &nodes[0] else {
                    panic!("expected the embedded node");
                };
                let current = Arc::downgrade(instance);
                assert!(current.ptr_eq(started.get_or_insert_with(|| current.clone())));
            }
            net.sync_assistant(held.clone()).unwrap();
            assert!(!net.has_node(&pid));
        }
        net.sync_assistant(AssistantSync {
            suspended: true,
            ..Default::default()
        })
        .unwrap();
        assert!(net.restart_node(&pid).is_err());
        assert!(!net.has_node(&pid));
        assert_eq!(net.active_host_port(), None);

        // Removing the profile during the pause must not revive it on wake.
        net.stored.profiles[0].joined = false;
        let off = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: false,
                ..Default::default()
            })
            .unwrap();
        assert_eq!(off["paused_profiles"], json!([]));
        assert!(!net.is_paused_by_assistant(&pid));
        assert!(net.assistant.lock().unwrap().peers.is_empty());

        drop(net);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// `connect_socks5_link` negotiates QUIC over SOCKS5 `UDP ASSOCIATE` when
    /// supported and falls back immediately to SOCKS5 TCP `CONNECT` when
    /// `UDP ASSOCIATE` returns `REP = 0x07` (command not supported).
    #[tokio::test]
    async fn connect_socks5_link_falls_back_to_tcp_when_udp_associate_refused() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        let host = session::tests::device("1.6.0");
        let host_node_id = "abcdef0123456789";
        host.identity.set_node_id(Some(host_node_id)).unwrap();

        let target_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let target_addr = target_ln.local_addr().unwrap();
        let host_ctx = host.clone();
        let host_task = tokio::spawn(async move {
            let (stream, from) = target_ln.accept().await.unwrap();
            let _ = session::serve(
                host_ctx,
                stream,
                Source {
                    network: ASSISTANT_NETWORK,
                    ip: from.ip(),
                },
            )
            .await;
        });

        // Mock SOCKS5 server that rejects UDP ASSOCIATE (0x03) with REP=0x07
        // and tunnels TCP CONNECT (0x01) to `target_addr`.
        let proxy_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_addr = proxy_ln.local_addr().unwrap();
        let proxy_task = tokio::spawn(async move {
            for _ in 0..2 {
                let Ok((mut c, _)) = proxy_ln.accept().await else {
                    break;
                };
                tokio::spawn(async move {
                    let mut greeting = [0u8; 3];
                    if c.read_exact(&mut greeting).await.is_err() {
                        return;
                    }
                    let _ = c.write_all(&[0x05, 0x00]).await;
                    let mut req = [0u8; 4];
                    if c.read_exact(&mut req).await.is_err() {
                        return;
                    }
                    match req[3] {
                        0x01 => {
                            let mut b = [0u8; 6];
                            let _ = c.read_exact(&mut b).await;
                        }
                        0x03 => {
                            let mut len = [0u8; 1];
                            let _ = c.read_exact(&mut len).await;
                            let mut b = vec![0u8; len[0] as usize + 2];
                            let _ = c.read_exact(&mut b).await;
                        }
                        0x04 => {
                            let mut b = [0u8; 18];
                            let _ = c.read_exact(&mut b).await;
                        }
                        _ => return,
                    }
                    if req[1] == 0x03 {
                        // Refuse UDP ASSOCIATE immediately.
                        let _ = c
                            .write_all(&[0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0])
                            .await;
                        return;
                    }
                    let mut up = tokio::net::TcpStream::connect(target_addr).await.unwrap();
                    let _ = c
                        .write_all(&[0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0])
                        .await;
                    let _ = tokio::io::copy_bidirectional(&mut c, &mut up).await;
                });
            }
        });

        let link = connect_socks5_link(
            proxy_addr,
            &target_addr.to_string(),
            crate::transport::TransportMode::Auto,
            Duration::from_secs(3),
        )
        .await
        .expect("TCP fallback over SOCKS5");
        assert_eq!(link.kind, crate::transport::TransportKind::Tcp);
        let info = session::identify(link.control).await.unwrap();
        assert_eq!(info.node_id.as_deref(), Some(host_node_id));
        assert_eq!(info.legacy_id, host.identity.device_id());

        proxy_task.abort();
        host_task.abort();
    }

    /// `NodeIdCache` caches verified `node_id <-> legacy_id` pairs in both
    /// directions and `match_hostname_candidates` resolves standalone EasyTier
    /// `"Kyokai-<9d>"` peers cleanly.
    #[test]
    fn node_id_cache_and_hostname_candidate_matching() {
        let cache = NodeIdCache::default();
        let nid = "0123456789abcdef";
        let leg = "482916735";
        cache.record(nid, leg);
        assert_eq!(cache.legacy_for(nid).as_deref(), Some(leg));
        assert_eq!(cache.node_for(leg).as_deref(), Some(nid));
        // Invalid IDs are ignored.
        cache.record("not-a-node-id", leg);
        assert_eq!(cache.legacy_for("not-a-node-id"), None);

        let snapshots = vec![(
            0usize,
            Seen {
                address: Some(Ipv4Addr::new(10, 126, 126, 1)),
                nat: "open",
                reached: true,
                peers: vec![
                    SeenPeer {
                        id: 1,
                        hostname: format!("Kyokai-{leg}"),
                        ip: Some(Ipv4Addr::new(10, 126, 126, 9)),
                        direct: true,
                        latency: 14,
                        lan: false,
                        tunnel: "udp".into(),
                        loss_rate: 0.0,
                        fec_active: false,
                        fec_recovered: 0,
                        fec_repair_bytes: 0,
                        tx_bytes: 0,
                        rx_bytes: 0,
                        next_hop: 1,
                        shared_conn: false,
                    },
                    SeenPeer {
                        id: 2,
                        hostname: "Kyokai-999999999".into(),
                        ip: Some(Ipv4Addr::new(10, 126, 126, 10)),
                        direct: false,
                        latency: 50,
                        lan: false,
                        tunnel: "tcp".into(),
                        loss_rate: 0.0,
                        fec_active: false,
                        fec_recovered: 0,
                        fec_repair_bytes: 0,
                        tx_bytes: 0,
                        rx_bytes: 0,
                        next_hop: 2,
                        shared_conn: false,
                    },
                ],
            },
        )];
        let cands = match_hostname_candidates(&snapshots, None, Some(leg));
        assert_eq!(cands.len(), 1);
        assert_eq!(cands[0].ip, Ipv4Addr::new(10, 126, 126, 9));
    }

    /// Helper: spawns a TCP listener serving `host_ctx` on an ephemeral
    /// loopback port and returns `(addr_string, task)`.
    async fn serve_tcp_host(host_ctx: Arc<Ctx>) -> (String, tokio::task::JoinHandle<()>) {
        let ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = ln.local_addr().unwrap().to_string();
        let task = tokio::spawn(async move {
            loop {
                let Ok((stream, from)) = ln.accept().await else {
                    break;
                };
                let ctx = host_ctx.clone();
                tokio::spawn(async move {
                    let _ = session::serve(
                        ctx,
                        stream,
                        Source {
                            network: ASSISTANT_NETWORK,
                            ip: from.ip(),
                        },
                    )
                    .await;
                });
            }
        });
        (addr, task)
    }

    /// Helper: finds a localhost port that is immediately closed (ECONNREFUSED).
    fn closed_loopback_addr() -> String {
        let ln = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = ln.local_addr().unwrap().to_string();
        drop(ln);
        addr
    }

    /// `Choice::Assistant` refuses dialing when Assistant is offline, dials
    /// ONLY Assistant endpoints (ignoring saved manual routes), and probes
    /// multiple Assistant endpoints on port `47310` so a live endpoint beats a
    /// lower-RTT dead endpoint.
    #[tokio::test]
    async fn choice_assistant_dials_only_assistant_and_ranks_reachable_first() {
        let host = session::tests::device("1.6.1");
        let target_nid = "0123456789abcdef";
        host.identity.set_node_id(Some(target_nid)).unwrap();
        let (live_addr, host_task) = serve_tcp_host(host.clone()).await;
        let dead_addr = closed_loopback_addr();

        let controller = session::tests::device("1.6.1");
        let manual_addr = "127.0.0.1:47319";
        controller
            .access
            .pin_host(
                target_nid,
                "k",
                &crate::about::About::default(),
                manual_addr,
                &[],
                None,
                Some(&host.identity.device_id()),
            )
            .unwrap();
        controller
            .access
            .set_routes(
                target_nid,
                None,
                None,
                Some(crate::access::PREFER_ASSISTANT),
            )
            .unwrap();
        assert_eq!(
            Choice::ask(&controller, target_nid, None, None),
            Choice::Assistant
        );

        let assistant = AssistantState::default();
        let dialer = Dialer {
            nodes: Arc::default(),
            ctx: controller.clone(),
            probes: Arc::default(),
            stale: Arc::default(),
            transport: Arc::default(),
            assistant: assistant.clone(),
            node_ids: Arc::default(),
        };

        // Offline Assistant: Choice::Assistant fails pre-flight cleanly.
        assert!(
            dialer
                .start(Ask {
                    device_id: target_nid.into(),
                    route: Choice::Assistant,
                    password: zeroize::Zeroizing::new(String::new()),
                    want: vec![Permission::ViewScreen],
                    remember: session::Remember::default(),
                    kind: session::Kind::Desktop,
                })
                .is_err()
        );

        // Online Assistant with a dead endpoint (reported RTT 2ms) and a live
        // endpoint (reported RTT 40ms): probing 47310 puts the live endpoint first.
        {
            let mut a = assistant.lock().unwrap();
            a.enabled = true;
            a.connected = true;
            a.dataplane = "tun".into();
            a.peers = sanitize_assistant_peers(vec![
                AssistantPeerInput {
                    node_id: target_nid.into(),
                    endpoints: vec![dead_addr.clone()],
                    network_kind: "tailscale".into(),
                    rtt_ms: Some(2),
                    direct: true,
                    via_socks5: false,
                    ..Default::default()
                },
                AssistantPeerInput {
                    node_id: target_nid.into(),
                    endpoints: vec![live_addr.clone()],
                    network_kind: "easytier".into(),
                    rtt_ms: Some(40),
                    direct: true,
                    via_socks5: false,
                    ..Default::default()
                },
            ]);
        }

        let targets = dialer
            .targets(&[], target_nid, &Choice::Assistant, false)
            .await;
        assert_eq!(targets.len(), 2, "{targets:?}");
        assert!(
            targets
                .iter()
                .all(|t| matches!(t, Target::Assistant { .. })),
            "Choice::Assistant must never include manual or Kyokai Network targets: {targets:?}"
        );
        assert_eq!(
            targets[0],
            Target::Assistant {
                address: live_addr,
                scope: "easytier::".into(),
                socks5: None,
                route_kind: "assistant-easytier".into(),
            }
        );
        assert_eq!(
            targets[1],
            Target::Assistant {
                address: dead_addr,
                scope: "tailscale::".into(),
                socks5: None,
                route_kind: "assistant-tailscale".into(),
            }
        );

        host_task.abort();
    }

    /// `Choice::KyokaiNetwork` stays isolated from Assistant when no built-in
    /// profile is delegated, gracefully falls back ONLY to Assistant EasyTier
    /// endpoints when at least one joined built-in profile is paused/delegated,
    /// and legacy `Choice::Network` keeps backward-compatible fallback when
    /// zero built-in nodes are active.
    #[tokio::test]
    async fn choice_kyokai_network_delegated_fallback_and_legacy_network_compat() {
        let controller = session::tests::device("1.6.1");
        let target_nid = "fedcba9876543210";
        let et_addr = "10.126.126.9:47310".to_owned();
        let ts_addr = "100.64.0.9:47310".to_owned();

        let assistant = AssistantState::default();
        {
            let mut a = assistant.lock().unwrap();
            a.enabled = true;
            a.connected = true;
            a.dataplane = "tun".into();
            a.peers = sanitize_assistant_peers(vec![
                AssistantPeerInput {
                    node_id: target_nid.into(),
                    endpoints: vec![ts_addr.clone()],
                    network_kind: "tailscale".into(),
                    rtt_ms: Some(5),
                    direct: true,
                    via_socks5: false,
                    ..Default::default()
                },
                AssistantPeerInput {
                    node_id: target_nid.into(),
                    endpoints: vec![et_addr.clone()],
                    network_kind: "easytier".into(),
                    rtt_ms: Some(20),
                    direct: true,
                    via_socks5: false,
                    ..Default::default()
                },
            ]);
        }

        let dialer = Dialer {
            nodes: Arc::default(),
            ctx: controller.clone(),
            probes: Arc::default(),
            stale: Arc::default(),
            transport: Arc::default(),
            assistant: assistant.clone(),
            node_ids: Arc::default(),
        };

        // 1. No built-in nodes and no delegated/paused profile: Choice::KyokaiNetwork
        // refuses to start and produces zero targets (no silent leak onto Assistant).
        assert!(
            dialer
                .start(Ask {
                    device_id: target_nid.into(),
                    route: Choice::KyokaiNetwork,
                    password: zeroize::Zeroizing::new(String::new()),
                    want: vec![Permission::ViewScreen],
                    remember: session::Remember::default(),
                    kind: session::Kind::Desktop,
                })
                .is_err()
        );
        assert!(
            dialer
                .targets(&[], target_nid, &Choice::KyokaiNetwork, false)
                .await
                .is_empty()
        );

        // 2. Legacy Choice::Network with zero built-in nodes falls back to
        // Assistant endpoints for backward compatibility.
        let legacy_targets = dialer
            .targets(&[], target_nid, &Choice::Network, false)
            .await;
        assert_eq!(legacy_targets.len(), 2, "{legacy_targets:?}");

        // 3. With a joined built-in profile delegated/paused to Assistant,
        // Choice::KyokaiNetwork gracefully falls back ONLY to Assistant EasyTier
        // endpoints (never Tailscale).
        assistant
            .lock()
            .unwrap()
            .paused_profiles
            .insert("profile-studio".into());
        let delegated_targets = dialer
            .targets(&[], target_nid, &Choice::KyokaiNetwork, false)
            .await;
        assert_eq!(
            delegated_targets,
            vec![Target::Assistant {
                scope: "easytier::".into(),
                address: et_addr,
                socks5: None,
                route_kind: "assistant-easytier".into(),
            }]
        );
        let queued = &delegated_targets[0];
        assert!(dialer.target_allowed(target_nid, queued, true));
        assistant.lock().unwrap().paused_profiles.clear();
        assert!(!dialer.target_allowed(target_nid, queued, true));
        assert!(dialer.target_allowed(target_nid, queued, false));
        // Another paused network does not authorize this scoped endpoint.
        {
            let mut state = assistant.lock().unwrap();
            let peer = state
                .peers
                .iter_mut()
                .find(|p| p.network_kind == "easytier")
                .unwrap();
            peer.network_id = "a".into();
            peer.public_net_id = "alpha".into();
            state.paused_profiles.insert("one".into());
            state.paused_networks.insert("alpha".into());
        }
        let scoped = dialer
            .targets(&[], target_nid, &Choice::KyokaiNetwork, false)
            .await;
        assert!(dialer.target_allowed(target_nid, &scoped[0], true));
        assistant.lock().unwrap().paused_networks = HashSet::from(["beta".into()]);
        assert!(!dialer.target_allowed(target_nid, &scoped[0], true));
        assert!(dialer.target_allowed(target_nid, &scoped[0], false));
        assistant.lock().unwrap().connected = false;
        assert!(dialer.wait_for_builtin(target_nid, &Choice::Auto));
        dialer.nodes.lock().unwrap().push(Node {
            id: "unrelated".into(),
            node: None,
            serving: None,
            failed: Arc::default(),
            listen: None,
            seen: Arc::default(),
            lan: Arc::default(),
            restarted: Some(Instant::now()),
        });
        let stop = tokio::sync::Notify::new();
        let route = Choice::Auto;
        let mut waiting = std::pin::pin!(await_routes(&dialer, target_nid, &route, &stop));
        tokio::select! {
            biased;
            _ = &mut waiting => panic!("wait ended before a route appeared"),
            _ = std::future::ready(()) => {},
        }
        assistant.lock().unwrap().connected = true;
        tokio::time::timeout(Duration::from_secs(2), waiting)
            .await
            .unwrap();
    }

    /// `Choice::Auto` probes Assistant endpoints on port `47310` (both direct
    /// and over SOCKS5), degrades unreachable endpoints behind a working Kyokai
    /// Network route (preventing a 300ms stall on an online mesh peer without
    /// Kyokai listening), degrades endpoints with consecutive dial failures,
    /// and preserves known-unreachable status on redial (`again = true`).
    #[tokio::test]
    async fn auto_probes_assistant_47310_and_falls_back_to_kyokai_network() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};

        let host = session::tests::device("1.6.1");
        let target_nid = "aabbccddeeff0011";
        host.identity.set_node_id(Some(target_nid)).unwrap();
        let host_legacy = host.identity.device_id();
        let controller = session::tests::device("1.6.1");

        let dead_assistant_addr = closed_loopback_addr();
        let assistant = AssistantState::default();
        {
            let mut a = assistant.lock().unwrap();
            a.enabled = true;
            a.connected = true;
            a.dataplane = "tun".into();
            a.peers = sanitize_assistant_peers(vec![AssistantPeerInput {
                node_id: target_nid.into(),
                legacy_id: host_legacy.clone(),
                endpoints: vec![dead_assistant_addr.clone()],
                network_kind: "tailscale".into(),
                // Faster reported overlay RTT than Kyokai Network, yet 47310 is dead!
                rtt_ms: Some(1),
                direct: true,
                via_socks5: false,
                ..Default::default()
            }]);
        }

        let dialer = Dialer {
            nodes: Arc::default(),
            ctx: controller.clone(),
            probes: Arc::default(),
            stale: Arc::default(),
            transport: Arc::default(),
            assistant: assistant.clone(),
            node_ids: Arc::default(),
        };

        let kyokai_cand = Candidate {
            node: 0,
            ip: Ipv4Addr::new(10, 126, 126, 9),
            port: KYOKAI_PORT,
            direct: false,
            latency: 60,
        };

        // 1. Probe dead Assistant endpoint on port 47310 -> marked unreachable.
        let manual_probes = dialer.probe(target_nid).await;
        let dead_health =
            dialer
                .probes
                .assistant_health(target_nid, &dead_assistant_addr, None, "tailscale::");
        assert_eq!(
            dead_health.probe.as_ref().map(|p| p.state),
            Some("unreachable")
        );

        // 2. Choice::Auto ranks working Kyokai Network (`Target::Net`) FIRST
        // ahead of the dead Assistant endpoint (even though Assistant reported
        // 1ms direct vs Kyokai Network's 60ms relay).
        let assistant_eps = dialer.assistant_endpoints(target_nid);
        let targets = dialer.rank_auto_targets(
            target_nid,
            true,
            &[kyokai_cand],
            &assistant_eps,
            &manual_probes,
            None,
            false,
        );
        assert_eq!(
            targets.first(),
            Some(&Target::Net(kyokai_cand)),
            "expected working Kyokai Network first ahead of dead Assistant endpoint, got: {targets:?}"
        );

        // 3. On redial (`again = true`), the known-unreachable Assistant endpoint
        // remains ranked behind Kyokai Network (never reset to reachable).
        let redial_targets = dialer.rank_auto_targets(
            target_nid,
            true,
            &[kyokai_cand],
            &assistant_eps,
            &manual_probes,
            None,
            true,
        );
        assert_eq!(
            redial_targets.first(),
            Some(&Target::Net(kyokai_cand)),
            "expected known-unreachable Assistant to stay degraded on redial: {redial_targets:?}"
        );

        // 4. Unprobed non-failing Assistant endpoint on `again = true` is treated
        // as reachable (optimistic until background probe completes).
        let fresh_ep = AssistantEndpoint {
            scope: "easytier::".into(),
            delegated: false,
            verified: false,
            address: "10.126.126.55:47310".into(),
            socks5: None,
            rtt_ms: Some(10),
            direct: true,
            route_kind: "assistant-easytier".into(),
        };
        let optimistic = dialer.rank_auto_targets(
            target_nid,
            true,
            &[kyokai_cand],
            std::slice::from_ref(&fresh_ep),
            &manual_probes,
            None,
            true,
        );
        assert!(
            matches!(optimistic.first(), Some(Target::Assistant { address, .. }) if address == &fresh_ep.address),
            "expected unprobed non-failing Assistant endpoint on redial to be eligible: {optimistic:?}"
        );

        // 5. End-to-end `Dialer::targets` with a live manual route + dead
        // Assistant endpoint puts the live manual route first.
        let (live_addr, live_host_task) = serve_tcp_host(host.clone()).await;
        controller
            .access
            .pin_host(
                target_nid,
                "k",
                &crate::about::About::default(),
                &live_addr,
                &[],
                None,
                Some(&host_legacy),
            )
            .unwrap();
        let e2e_auto = dialer.targets(&[], target_nid, &Choice::Auto, false).await;
        assert_eq!(
            e2e_auto.first(),
            Some(&Target::Addr {
                address: live_addr.clone(),
                socks5: None,
            }),
            "expected live manual route ahead of dead Assistant endpoint: {e2e_auto:?}"
        );

        // 6. Point Assistant at a LIVE Kyokai host over SOCKS5: Auto probes it
        // through SOCKS5 (`state == "ok"`), ranks it ahead of slower relayed
        // Kyokai Network, then consecutive dial failures (`fails >= FAILING`)
        // degrade it behind Kyokai Network until a connected session clears `fails`.
        let live_sa: SocketAddr = live_addr.parse().unwrap();
        let proxy_ln = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_addr = proxy_ln.local_addr().unwrap();
        let proxy_task = tokio::spawn(async move {
            loop {
                let Ok((mut c, _)) = proxy_ln.accept().await else {
                    break;
                };
                tokio::spawn(async move {
                    let mut greeting = [0u8; 3];
                    if c.read_exact(&mut greeting).await.is_err() {
                        return;
                    }
                    let _ = c.write_all(&[0x05, 0x00]).await;
                    let mut req = [0u8; 4];
                    if c.read_exact(&mut req).await.is_err() {
                        return;
                    }
                    match req[3] {
                        0x01 => {
                            let mut b = [0u8; 6];
                            let _ = c.read_exact(&mut b).await;
                        }
                        0x03 => {
                            let mut len = [0u8; 1];
                            let _ = c.read_exact(&mut len).await;
                            let mut b = vec![0u8; len[0] as usize + 2];
                            let _ = c.read_exact(&mut b).await;
                        }
                        0x04 => {
                            let mut b = [0u8; 18];
                            let _ = c.read_exact(&mut b).await;
                        }
                        _ => return,
                    }
                    if let Ok(mut up) = tokio::net::TcpStream::connect(live_sa).await {
                        let _ = c
                            .write_all(&[0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0])
                            .await;
                        let _ = tokio::io::copy_bidirectional(&mut c, &mut up).await;
                    }
                });
            }
        });
        {
            let mut a = assistant.lock().unwrap();
            a.dataplane = "userspace_socks5".into();
            a.socks5_addr = Some(proxy_addr);
            a.peers = sanitize_assistant_peers(vec![AssistantPeerInput {
                node_id: target_nid.into(),
                legacy_id: host_legacy.clone(),
                endpoints: vec![live_addr.clone()],
                network_kind: "easytier".into(),
                rtt_ms: Some(1),
                direct: true,
                via_socks5: true,
                ..Default::default()
            }]);
        }

        // Probe through SOCKS5 succeeds (`state == "ok"`), using real measured
        // `47310` RTT to beat a slower Kyokai Network candidate.
        let manual_probes = dialer.probe(target_nid).await;
        let live_health =
            dialer
                .probes
                .assistant_health(target_nid, &live_addr, Some(proxy_addr), "easytier::");
        assert_eq!(live_health.probe.as_ref().map(|p| p.state), Some("ok"));
        let measured_rtt = live_health
            .probe
            .as_ref()
            .and_then(|p| p.rtt_ms)
            .expect("live SOCKS5 probe must measure RTT");
        let slower_kyokai = Candidate {
            latency: measured_rtt.saturating_add(50) as i32,
            ..kyokai_cand
        };
        let assistant_eps = dialer.assistant_endpoints(target_nid);
        let healthy_auto = dialer.rank_auto_targets(
            target_nid,
            true,
            &[slower_kyokai],
            &assistant_eps,
            &manual_probes,
            None,
            false,
        );
        assert_eq!(
            healthy_auto.first(),
            Some(&Target::Assistant {
                scope: "easytier::".into(),
                address: live_addr.clone(),
                socks5: Some(proxy_addr),
                route_kind: "assistant-easytier".into(),
            }),
            "expected verified low-RTT Assistant endpoint (rtt={measured_rtt}ms) to beat slower Kyokai relay: {healthy_auto:?}"
        );

        // Simulate 2 consecutive dial failures on that Assistant endpoint:
        // even after a fresh probe returns "ok", `fails >= FAILING` degrades it
        // behind healthy Kyokai Network in `Choice::Auto`.
        dialer.probes.note_assistant_fail(
            target_nid,
            &live_addr,
            Some(proxy_addr),
            "easytier::",
            "broken",
        );
        dialer.probes.note_assistant_fail(
            target_nid,
            &live_addr,
            Some(proxy_addr),
            "easytier::",
            "broken",
        );
        let manual_probes = dialer.probe(target_nid).await;
        let degraded = dialer.rank_auto_targets(
            target_nid,
            true,
            &[slower_kyokai],
            &assistant_eps,
            &manual_probes,
            None,
            false,
        );
        assert_eq!(
            degraded.first(),
            Some(&Target::Net(slower_kyokai)),
            "expected failing Assistant endpoint (fails=2) to rank behind healthy Kyokai Network: {degraded:?}"
        );

        // Once a session connects over the Assistant endpoint, fails resets to 0
        // and throughput is recorded, restoring Assistant's standing.
        dialer.probes.note_assistant_ok(
            target_nid,
            &live_addr,
            Some(proxy_addr),
            "easytier::",
            1,
            30_000,
        );
        let recovered =
            dialer
                .probes
                .assistant_health(target_nid, &live_addr, Some(proxy_addr), "easytier::");
        assert_eq!(recovered.fails, 0);
        assert_eq!(recovered.kbps, 30_000);
        let restored = dialer.rank_auto_targets(
            target_nid,
            true,
            &[slower_kyokai],
            &assistant_eps,
            &manual_probes,
            None,
            false,
        );
        assert!(matches!(restored.first(), Some(Target::Assistant { .. })));

        proxy_task.abort();
        live_host_task.abort();
    }

    /// Live `NodeID` hot-update immediately updates protocol v10 `session::identify`
    /// announcements and `Network.node_ids` metadata without restarting the
    /// listener or embedded network.
    #[test]
    fn live_node_id_hot_update_propagates_to_handshake_and_metadata() {
        let dir =
            std::env::temp_dir().join(format!("kyokai-net-nodeid-hot-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = Arc::new(Secrets::memory());
        let host = session::tests::device("1.6.1");
        let old_nid = "1111222233334444";
        let new_nid = "5555666677778888";
        host.identity.set_node_id(Some(old_nid)).unwrap();
        host.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let legacy = host.identity.device_id();

        let net = Network::start(&secrets, host.clone(), false, &dir).unwrap();
        assert_eq!(
            net.node_ids.legacy_for(old_nid).as_deref(),
            Some(legacy.as_str())
        );

        net.handle().block_on(async {
            let (addr, host_task) = serve_tcp_host(host.clone()).await;
            let first = identify(&addr).await.unwrap();
            assert_eq!(first.node_id.as_deref(), Some(old_nid));
            assert_eq!(first.legacy_id, legacy);

            // Hot-update NodeID without restarting host listener or Network.
            host.identity.set_node_id(Some(new_nid)).unwrap();
            net.on_node_id_changed(Some(old_nid), Some(new_nid));

            let second = identify(&addr).await.unwrap();
            assert_eq!(second.node_id.as_deref(), Some(new_nid));
            assert_eq!(second.legacy_id, legacy);
            assert_eq!(net.node_ids.legacy_for(old_nid), None);
            assert_eq!(
                net.node_ids.legacy_for(new_nid).as_deref(),
                Some(legacy.as_str())
            );
            assert_eq!(net.node_ids.node_for(&legacy).as_deref(), Some(new_nid));

            host_task.abort();
        });

        drop(net);
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// `listen_dynamic_tcp` binds the preferred port when free and seamlessly
    /// falls back to an OS-allocated dynamic free port (`:0`) when occupied.
    #[tokio::test]
    async fn listen_dynamic_tcp_falls_back_when_preferred_port_occupied() {
        let blocker = std::net::TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
        let occupied_port = blocker.local_addr().unwrap().port();

        let (fallback_ln, fallback_port) =
            listen_dynamic_tcp(IpAddr::V4(Ipv4Addr::LOCALHOST), occupied_port).unwrap();
        assert_ne!(fallback_port, 0);
        assert_ne!(fallback_port, occupied_port);
        assert_eq!(fallback_ln.local_addr().unwrap().port(), fallback_port);
        drop(fallback_ln);
        drop(blocker);

        // Once the preferred port is free again, it is bound directly.
        let (rebound_ln, rebound_port) =
            listen_dynamic_tcp(IpAddr::V4(Ipv4Addr::LOCALHOST), occupied_port).unwrap();
        assert_eq!(rebound_port, occupied_port);
        drop(rebound_ln);
    }

    /// `parse_mesh_hostname` parses canonical `kyokai-<16hex>-<4hexport>`,
    /// `kyokai-<16hex>`, and legacy `Kyokai-<9digits>` hostnames.
    #[test]
    fn parse_mesh_hostname_supports_canonical_and_legacy_formats() {
        assert_eq!(
            parse_mesh_hostname("kyokai-0123456789abcdef-b8ce"),
            Some(MeshPeerName::Node {
                node_id: "0123456789abcdef".into(),
                port: 0xb8ce, // 47310
            })
        );
        assert_eq!(
            parse_mesh_hostname("Kyokai-ABCDEF0123456789-C350"),
            Some(MeshPeerName::Node {
                node_id: "abcdef0123456789".into(),
                port: 0xc350, // 50000
            })
        );
        assert_eq!(
            parse_mesh_hostname("kyokai-0123456789abcdef"),
            Some(MeshPeerName::Node {
                node_id: "0123456789abcdef".into(),
                port: KYOKAI_PORT,
            })
        );
        assert_eq!(
            parse_mesh_hostname("Kyokai-123456789"),
            Some(MeshPeerName::Legacy {
                legacy_id: "123456789".into(),
                port: KYOKAI_PORT,
            })
        );
        assert_eq!(parse_mesh_hostname("kyokai-0123456789abcdef-0000"), None);
        assert_eq!(parse_mesh_hostname("other-0123456789abcdef-b8ce"), None);
        assert_eq!(parse_mesh_hostname("Kyokai-notanid"), None);
    }

    /// Channel 3 (`"lan"`) peers stay available for standalone NodeID dialing
    /// even when EasyTier MyGo Assistant is disabled/disconnected and no
    /// built-in Kyokai networks are joined.
    #[test]
    fn channel3_lan_peers_work_standalone_without_assistant_or_builtin_nodes() {
        let dir = std::env::temp_dir().join(format!("kyokai-net-lan-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = Arc::new(Secrets::memory());
        let controller = session::tests::device("1.6.3");
        controller
            .access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let mut net = Network::start(&secrets, controller.clone(), false, &dir).unwrap();
        let target_nid = "aabbccddeeff0011";
        let res = net
            .sync_assistant(AssistantSync {
                enabled: false,
                connected: false,
                peers: Some(vec![
                    AssistantPeerInput {
                        node_id: target_nid.into(),
                        endpoints: vec!["192.168.1.42:51234".into()],
                        network_kind: "lan".into(),
                        direct: true,
                        via_socks5: true, // ignored for LAN
                        ..Default::default()
                    },
                    AssistantPeerInput {
                        node_id: "1122334455667788".into(),
                        endpoints: vec!["10.126.126.5:47310".into()],
                        network_kind: "easytier".into(),
                        direct: true,
                        ..Default::default()
                    },
                ]),
                ..Default::default()
            })
            .unwrap();
        assert!(res["paused_profiles"].as_array().unwrap().is_empty());

        let dialer = net.dialer();
        // Assistant peer dropped because Assistant is disconnected; LAN peer retained!
        assert!(dialer.assistant_endpoints("1122334455667788").is_empty());
        let eps = dialer.assistant_endpoints(target_nid);
        assert_eq!(eps.len(), 1);
        assert_eq!(eps[0].address, "192.168.1.42:51234");
        assert_eq!(eps[0].socks5, None);
        assert_eq!(eps[0].route_kind, "direct");
        assert!(eps[0].direct);

        // Choice::Auto starts without requiring EasyTier MyGo or built-in networks.
        let started = dialer.start(Ask {
            device_id: target_nid.into(),
            route: Choice::Auto,
            password: zeroize::Zeroizing::new(String::new()),
            want: vec![Permission::ViewScreen],
            remember: session::Remember::default(),
            kind: session::Kind::Desktop,
        });
        assert!(
            started.is_ok(),
            "Choice::Auto must allow Channel 3 LAN peers standalone"
        );

        drop(net);
        let _ = std::fs::remove_dir_all(&dir);
    }

    /// `AssistantSync.suspended = true` (Android BackgroundSuspend) pauses
    /// running standalone nodes cleanly without altering saved profiles and
    /// `suspended = false` resumes them.
    #[test]
    fn assistant_sync_suspended_pauses_and_resumes_and_reports_dynamic_port() {
        let dir = std::env::temp_dir().join(format!("kyokai-net-susp-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let secrets = Arc::new(Secrets::memory());
        let host = session::tests::device("1.6.3");
        host.access
            .set_by_address(crate::access::ByAddress {
                on: false,
                ..crate::access::ByAddress::default()
            })
            .unwrap();
        let mut net = Network::start(&secrets, host.clone(), false, &dir).unwrap();
        let synced = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "userspace_socks5".into(),
                inbound_loopback: true,
                suspended: true,
                mesh_hostname: Some("kyokai-0123456789abcdef-b8ce".into()),
                ..Default::default()
            })
            .unwrap();
        let port = synced["inbound_port"]
            .as_u64()
            .expect("loopback listener must bind a port");
        assert!(port > 0 && port <= 65535);
        assert!(net.is_suspended());
        assert_eq!(net.node_hostname, "kyokai-0123456789abcdef-b8ce");

        // Resume from suspend
        let _ = net
            .sync_assistant(AssistantSync {
                enabled: true,
                connected: true,
                dataplane: "userspace_socks5".into(),
                inbound_loopback: true,
                suspended: false,
                ..Default::default()
            })
            .unwrap();
        assert!(!net.is_suspended());

        drop(net);
        let _ = std::fs::remove_dir_all(&dir);
    }
}
