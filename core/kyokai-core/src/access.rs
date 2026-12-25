//! Who may connect to this host and how the host decides
//! (doc/en-us/identity-and-access.md): password slots, rate limits, the
//! host user's confirmations, trusted devices (pinned controller keys) and
//! known hosts (pinned host keys on the controller side).

use crate::about::About;
use crate::auth::{Slot, Slots};
use crate::store::Secrets;
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::net::IpAddr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};
use tokio::sync::oneshot;

/// What a controller may do; none implies another.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Permission {
    ViewScreen,
    ControlInput,
    Clipboard,
    /// Copying files through the clipboard; `Clipboard` does not include it.
    Files,
    /// Hearing what the host plays; `ViewScreen` does not include it.
    HearSound,
    /// Seeing the host's system status (CPU, memory, disk, network) as a
    /// quiet watcher; needs a peer announcing `status`.
    SeeStatus,
    /// A tunnel to the host's own SSH server; needs `tunnel`.
    UseSsh,
    /// A tunnel to the host's own Remote Desktop; needs `tunnel`.
    UseRdp,
    /// A tunnel to the host's own VNC or Screen Sharing; needs `tunnel`.
    UseVnc,
    /// The computer wired to the host's NanoKVM USB, seen and operated as
    /// a desktop of its own; needs `nanokvm`.
    UseNanokvm,
}

impl Permission {
    /// The feature a peer must announce before this permission crosses the
    /// wire to it (older builds end a session on a name they do not know).
    pub fn feature(self) -> Option<&'static str> {
        use crate::session::feature;
        match self {
            Permission::SeeStatus => Some(feature::STATUS),
            Permission::UseSsh | Permission::UseRdp | Permission::UseVnc => Some(feature::TUNNEL),
            Permission::UseNanokvm => Some(feature::NANOKVM),
            _ => None,
        }
    }
}

/// What of `want` may be sent to a peer: the permissions it knows.
pub fn wire_want(want: &[Permission], peer: &crate::session::Peer) -> Vec<Permission> {
    want.iter()
        .copied()
        .filter(|p| p.feature().is_none_or(|f| peer.has(f)))
        .collect()
}

/// Reads a list of permissions, leaving out names this build does not know
/// (a newer peer's), so they never end a session.
pub fn known_permissions<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Vec<Permission>, D::Error> {
    let names = Vec::<Value>::deserialize(d)?;
    Ok(names
        .into_iter()
        .filter_map(|n| serde_json::from_value(n).ok())
        .collect())
}

/// Why a host refused a controller (names cross the wire and the FFI).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Refusal {
    Password,
    Denied,
    Timeout,
    Busy,
    RateLimited,
    /// Nobody is at the host to confirm, and the controller has no
    /// unattended grant (or the host serves no one now).
    Absent,
    /// A tunnel's service does not answer on the host (sent only to a
    /// controller that asked for a tunnel).
    ServiceDown,
}

/// Whom the host serves now (the engine decides from its run mode and
/// whether a GUI is attached; doc/en-us/run-modes.md).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Serve {
    /// Everyone who logs in, with confirmation or an unattended grant.
    #[default]
    All,
    /// Only unattended grants: nobody is there to confirm.
    Unattended,
    /// No one (Follow GUI without a GUI).
    None,
}

const TRUSTED_NAME: &str = "trusted_devices";
const KNOWN_HOSTS_NAME: &str = "known_hosts";
/// A saved host password's secret is this prefix and the Device ID.
const SAVED_PASSWORD_PREFIX: &str = "saved_password.";
/// What else is saved for a host (`Saved`) is this prefix and the Device ID.
const SAVED_PREFIX: &str = "saved.";
const PASSWORD_GRANTS_NAME: &str = "password_grants";
/// The permissions this host knew when its password grants were stored.
const PASSWORD_GRANTS_KNOWN_NAME: &str = "password_grants_known";
const PASSWORD_MODE_NAME: &str = "password_mode";
const WITHOUT_ASKING_NAME: &str = "connect_without_asking";
const REQUIRE_PQ_NAME: &str = "require_pq";
const BY_ADDRESS_NAME: &str = "connect_by_address";
const SERVICE_PORTS_NAME: &str = "service_ports";
/// The NanoKVM USB the host's user offers (`crate::kvm::Settings`).
#[cfg(any(windows, target_os = "macos", target_os = "linux"))]
const NANOKVM_NAME: &str = "nanokvm";
/// Set while this device keeps no connection history (Settings, No logs).
pub(crate) const NO_HISTORY_NAME: &str = "no_history";
/// Set while the host is in protected mode: its interface hides settings and
/// outgoing connections until the permanent password turns it off.
const PROTECTED_NAME: &str = "protected";
/// The connection history: whom this host let in, whom this device
/// connected to.
const HISTORY: [&str; 2] = [TRUSTED_NAME, KNOWN_HOSTS_NAME];
/// The source addresses a host accepts connections by address from until
/// its user changes them: the private and link-local IPv4 networks,
/// Tailscale's addresses (100.64.0.0/10) and IPv6 unique-local (Tailscale's
/// IPv6 addresses among them) and link-local addresses.
pub const DEFAULT_BY_ADDRESS_RANGES: [&str; 7] = [
    "10.0.0.0/8",
    "172.16.0.0/12",
    "192.168.0.0/16",
    "169.254.0.0/16",
    "100.64.0.0/10",
    "fc00::/7",
    "fe80::/10",
];
/// Most address ranges a host lists.
const MAX_RANGES: usize = 32;

/// The ports this host's SSH, Remote Desktop and VNC listen on, as its user
/// set them (Settings, Permissions); one left out is on its standard port.
/// A controller only names the service: it reaches the port set here.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ServicePorts {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ssh: Option<u16>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rdp: Option<u16>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vnc: Option<u16>,
}

impl ServicePorts {
    /// The port a tunnel to `s` dials on the loopback.
    pub fn port(&self, s: crate::tunnel::Service) -> u16 {
        use crate::tunnel::Service;
        match s {
            Service::Ssh => self.ssh,
            Service::Rdp => self.rdp,
            Service::Vnc => self.vnc,
        }
        .unwrap_or(s.port())
    }

    /// The ports in effect, for the status.
    pub fn status(&self) -> Value {
        use crate::tunnel::Service;
        json!({
            "ssh": self.port(Service::Ssh),
            "rdp": self.port(Service::Rdp),
            "vnc": self.port(Service::Vnc),
        })
    }
}

/// Whether this host accepts sessions by address, on this computer's own
/// addresses, and from which source addresses (Settings, Access).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ByAddress {
    pub on: bool,
    /// Address ranges (`192.168.0.0/16`, `fe80::/10`) or single addresses.
    pub ranges: Vec<String>,
    /// Optional user-configured external DDNS hostname, IP, or URL (normalized
    /// to `host` or `host:port`) shared with authenticated controllers while
    /// `on` is true.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub announced: String,
}

impl Default for ByAddress {
    fn default() -> Self {
        ByAddress {
            on: cfg!(not(target_os = "android")),
            ranges: DEFAULT_BY_ADDRESS_RANGES.map(String::from).to_vec(),
            announced: String::new(),
        }
    }
}

impl ByAddress {
    /// Whether a connection from `ip` is accepted (an IPv4 address mapped
    /// into IPv6 counts as IPv4).
    pub fn admits(&self, ip: IpAddr) -> bool {
        let ip = ip.to_canonical();
        self.on
            && self
                .ranges
                .iter()
                .filter_map(|r| parse_range(r))
                .any(|(net, len)| in_range(net, len, ip))
    }

    /// Checks the ranges at the local API boundary.
    fn check(&self) -> Result<(), String> {
        if self.ranges.len() > MAX_RANGES {
            return Err(format!("at most {MAX_RANGES} address ranges"));
        }
        match self.ranges.iter().find(|r| parse_range(r).is_none()) {
            Some(bad) => Err(format!("{bad:?} is not an address range")),
            None => Ok(()),
        }
    }
}

/// Reads `a.b.c.d/n`, `v6/n` or a single address (a full-length prefix).
pub(crate) fn parse_range(range: &str) -> Option<(IpAddr, u8)> {
    let (ip, len) = match range.split_once('/') {
        Some((ip, len)) => (ip.parse::<IpAddr>().ok()?, len.parse::<u8>().ok()?),
        None => {
            let ip = range.parse::<IpAddr>().ok()?;
            (ip, if ip.is_ipv4() { 32 } else { 128 })
        }
    };
    let max = if ip.is_ipv4() { 32 } else { 128 };
    (len <= max).then_some((ip, len))
}

/// Whether `ip` lies in the network `net`/`len` (both of one family).
pub(crate) fn in_range(net: IpAddr, len: u8, ip: IpAddr) -> bool {
    match (net, ip) {
        (IpAddr::V4(n), IpAddr::V4(i)) => {
            let mask = u32::MAX.checked_shl(32 - u32::from(len)).unwrap_or(0);
            u32::from(n) & mask == u32::from(i) & mask
        }
        (IpAddr::V6(n), IpAddr::V6(i)) => {
            let mask = u128::MAX.checked_shl(128 - u32::from(len)).unwrap_or(0);
            u128::from(n) & mask == u128::from(i) & mask
        }
        _ => false,
    }
}

/// Reports whether `ip` (after canonicalizing IPv4-mapped IPv6) falls inside
/// any parsed `(net, prefix_len)` CIDR range.
pub(crate) fn ip_in_parsed_ranges(ip: IpAddr, ranges: &[(IpAddr, u8)]) -> bool {
    let ip = ip.to_canonical();
    ranges.iter().any(|&(net, len)| in_range(net, len, ip))
}

/// Which of the host's passwords open it (Permissions, "Passwords and
/// keys": each password chosen on its own).
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum PasswordMode {
    Temporary,
    Permanent,
    #[default]
    Both,
    /// Neither: only a key that can connect, or asking the host's user.
    None,
}

impl PasswordMode {
    /// Whether a login that opened `slot` counts.
    pub fn accepts(self, slot: Slot) -> bool {
        matches!(
            (self, slot),
            (PasswordMode::Both, _)
                | (PasswordMode::Temporary, Slot::Temporary)
                | (PasswordMode::Permanent, Slot::Permanent)
        )
    }
}
/// What a correct password grants without asking until the host's user
/// changes it: the manual session and the status; the services ask.
const DEFAULT_PASSWORD_GRANTS: [Permission; 6] = [
    Permission::ViewScreen,
    Permission::ControlInput,
    Permission::Clipboard,
    Permission::Files,
    Permission::HearSound,
    Permission::SeeStatus,
];
/// Every permission this build knows: the password grants a host's user
/// chose were chosen over these (`password_grants_known`).
const ALL_PERMISSIONS: [Permission; 10] = [
    Permission::ViewScreen,
    Permission::ControlInput,
    Permission::Clipboard,
    Permission::Files,
    Permission::HearSound,
    Permission::SeeStatus,
    Permission::UseSsh,
    Permission::UseRdp,
    Permission::UseVnc,
    Permission::UseNanokvm,
];
/// Failed logins one source address may make in `FAIL_WINDOW`.
pub(crate) const FAILS_PER_ADDRESS: usize = 5;
const FAIL_WINDOW: Duration = Duration::from_secs(10 * 60);
/// How long a source address that hit the limit is refused.
const ADDRESS_BLOCK: Duration = Duration::from_secs(10 * 60);
/// Failed logins of all sources per minute before unpinned controllers wait.
const GLOBAL_FAILS: usize = 20;
const GLOBAL_WAIT: Duration = Duration::from_secs(30);
/// Source addresses the login limits remember at most, in each table.
const MAX_SOURCES: usize = 1024;
/// How long the host's user has to answer a confirmation.
pub const CONFIRM_TIMEOUT: Duration = Duration::from_secs(60);
/// Open confirmations in total.
const MAX_PENDING: usize = 4;
/// How long a resume token stays valid after its session dropped.
const RESUME_WINDOW: Duration = Duration::from_secs(60);
/// Resume tokens kept at most; the oldest go first.
const MAX_RESUMES: usize = 64;
/// Recent devices listed at most.
const MAX_RECENT: usize = 8;

/// A controller key the host has accepted before.
#[derive(Clone, Serialize, Deserialize)]
pub struct Trusted {
    pub device_id: String,
    /// Legacy 9-digit Device ID derived from the controller's Ed25519 key when
    /// `device_id` displays a unified 16-hex `NodeID`.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub legacy_id: Option<String>,
    /// Unix seconds.
    pub first: u64,
    pub last: u64,
    #[serde(default, deserialize_with = "crate::access::known_permissions")]
    pub granted: Vec<Permission>,
    /// What the controller last said about itself.
    #[serde(default)]
    pub about: About,
    /// Pinned ML-DSA-65 public device key (base64), once seen over a
    /// post-quantum authenticated handshake (`pq-identity`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pq_key: Option<String>,
}

/// The host user's answer to a confirmation: the granted permissions, or
/// None for a denial.
pub type Decision = oneshot::Receiver<Option<Vec<Permission>>>;

/// A host this device connected to (controller side): its pinned key and
/// when the last session with it was accepted.
#[derive(Clone, Serialize, Deserialize)]
pub struct KnownHost {
    pub key: String,
    /// Unix seconds.
    pub last: u64,
    /// What the host last said about itself.
    #[serde(default)]
    pub about: About,
    /// Before 0.5.0: the one address the last session dialed. Read once
    /// into `routes` (`KnownHost::migrate`), never written again.
    #[serde(default, skip_serializing)]
    address: String,
    /// The addresses it is reached at besides the Kyokai network
    /// (doc/en-us/networking.md, "Routes"), at most MAX_ROUTES.
    #[serde(default)]
    pub routes: Vec<RouteRecord>,
    /// How the Kyokai network route went in earlier sessions.
    #[serde(default)]
    pub network: RouteStats,
    /// How EasyTier MyGo Assistant routes went in earlier sessions.
    #[serde(default)]
    pub assistant: RouteStats,
    /// The route chosen by hand: empty for Auto, `assistant`, `kyokai`,
    /// legacy `network`, or one of `routes`' addresses.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub prefer: String,
    /// What the host announced in the last session accepted (`feature`),
    /// so Home knows what it offers before dialing.
    #[serde(default)]
    pub features: Vec<String>,
    /// Pinned ML-DSA-65 public device key (base64), once seen over a
    /// post-quantum authenticated handshake (`pq-identity`).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub pq_key: Option<String>,
    /// Legacy 9-digit Device ID derived from `key` (`identity::device_id`),
    /// kept when this host is keyed by its unified 16-hex `NodeID` so dialing
    /// by either ID resolves to the single unified record.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub legacy_id: Option<String>,
}

/// Most manual addresses a known host keeps.
pub const MAX_ROUTES: usize = 8;

/// Most peer-advertised automatic direct addresses a host shares or a
/// controller keeps per known host.
pub const MAX_AUTO_ROUTES: usize = 12;

/// `RouteRecord::source` naming a user-added route (default/empty on disk;
/// never removed automatically).
pub const ROUTE_SOURCE_MANUAL: &str = "manual";

/// `RouteRecord::source` naming a direct endpoint synced automatically from
/// the authenticated peer.
pub const ROUTE_SOURCE_AUTO: &str = "auto";

/// `KnownHost::prefer` naming the legacy combined network route (kept for
/// backward compatibility with saved configs and older callers).
pub const PREFER_NETWORK: &str = "network";

/// `KnownHost::prefer` naming EasyTier MyGo App Network Assistant endpoints.
pub const PREFER_ASSISTANT: &str = "assistant";

/// `KnownHost::prefer` naming Kyokai's own built-in EasyTier networks.
pub const PREFER_KYOKAI: &str = "kyokai";

/// An address a known host is reached at, and how it went.
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct RouteRecord {
    pub address: String,
    /// Provenance: `"manual"` (default/empty for user-added routes — never
    /// auto-deleted) or `"auto"` (synced automatically from the authenticated peer).
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub source: String,
    /// Unix seconds when it was added.
    #[serde(default)]
    pub added: u64,
    #[serde(flatten)]
    pub stats: RouteStats,
}

impl RouteRecord {
    /// Reports whether this route was synced automatically from the peer.
    pub fn is_auto(&self) -> bool {
        self.source == ROUTE_SOURCE_AUTO
    }

    /// Returns the effective provenance label (`"manual"` or `"auto"`).
    pub fn source_name(&self) -> &str {
        if self.source.is_empty() {
            ROUTE_SOURCE_MANUAL
        } else {
            self.source.as_str()
        }
    }
}

/// How a route went in earlier sessions: what Auto remembers besides the
/// latency it measures now.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct RouteStats {
    /// Unix seconds of the last session that connected over it (0: none).
    #[serde(default)]
    pub last_ok: u64,
    /// Its round trip in milliseconds, a moving average (0: unknown).
    #[serde(default)]
    pub rtt_ms: u32,
    /// The bitrate the host's quality control settled on over it, in
    /// kbit/s, a moving average (0: unknown).
    #[serde(default)]
    pub kbps: u32,
    /// Dials that failed in a row.
    #[serde(default)]
    pub fails: u8,
}

impl RouteStats {
    /// Notes a session that connected over the route, with the round trip
    /// and bitrate it saw (0: none seen).
    pub fn connected(&mut self, rtt_ms: u32, kbps: u32) {
        self.last_ok = unix_now();
        self.fails = 0;
        self.rtt_ms = average(self.rtt_ms, rtt_ms);
        self.kbps = average(self.kbps, kbps);
    }

    /// Notes a dial over the route that failed.
    pub fn failed(&mut self) {
        self.fails = self.fails.saturating_add(1);
    }
}

/// A moving average that weighs the new sample a quarter; 0 is no sample.
fn average(old: u32, new: u32) -> u32 {
    match (old, new) {
        (_, 0) => old,
        (0, _) => new,
        _ => ((u64::from(old) * 3 + u64::from(new)) / 4) as u32,
    }
}

impl KnownHost {
    /// Moves an address kept before 0.5.0 into the routes.
    fn migrate(&mut self) {
        let old = std::mem::take(&mut self.address);
        if !old.is_empty() && !self.routes.iter().any(|r| r.address == old) {
            self.routes.push(RouteRecord {
                address: old,
                source: String::new(),
                added: self.last,
                stats: RouteStats {
                    last_ok: self.last,
                    ..RouteStats::default()
                },
            });
        }
    }

    /// The record of a route: the network's for an empty address.
    pub fn stats_mut(&mut self, address: &str) -> Option<&mut RouteStats> {
        if address.is_empty() {
            return Some(&mut self.network);
        }
        let norm = crate::net::normalize_address(address).ok();
        self.routes
            .iter_mut()
            .find(|r| {
                r.address == address
                    || norm
                        .as_deref()
                        .is_some_and(|n| route_matches(&r.address, n))
            })
            .map(|r| &mut r.stats)
    }

    /// Adds an address unless it is kept already (preserving an existing
    /// `"auto"` route's provenance so dialing it via Auto never converts it
    /// into a permanent manual route); with MAX_ROUTES manual routes kept, the
    /// manual one used longest ago gives way.
    /// Returns: whether the routes changed.
    pub fn add_route(&mut self, address: &str) -> bool {
        if address.is_empty() {
            return false;
        }
        let canonical =
            crate::net::normalize_address(address).unwrap_or_else(|_| address.to_owned());
        if self
            .routes
            .iter()
            .any(|r| r.address == address || route_matches(&r.address, &canonical))
        {
            return false;
        }
        self.evict_oldest_manual_if_full();
        self.routes.push(RouteRecord {
            address: canonical,
            source: ROUTE_SOURCE_MANUAL.to_owned(),
            added: unix_now(),
            stats: RouteStats::default(),
        });
        true
    }

    /// Adds a user-supplied manual route; if the address already exists as an
    /// `"auto"` route, promotes it to `"manual"` while preserving its stats.
    /// Returns: whether the routes changed.
    pub fn add_manual_route(&mut self, address: &str) -> bool {
        if address.is_empty() {
            return false;
        }
        let canonical =
            crate::net::normalize_address(address).unwrap_or_else(|_| address.to_owned());
        if let Some(existing) = self
            .routes
            .iter_mut()
            .find(|r| r.address == address || route_matches(&r.address, &canonical))
        {
            if existing.is_auto() {
                existing.source = ROUTE_SOURCE_MANUAL.to_owned();
                existing.address = canonical;
                return true;
            }
            return false;
        }
        self.evict_oldest_manual_if_full();
        self.routes.push(RouteRecord {
            address: canonical,
            source: ROUTE_SOURCE_MANUAL.to_owned(),
            added: unix_now(),
            stats: RouteStats::default(),
        });
        true
    }

    /// Evicts the least-recently-used non-preferred manual route when manual
    /// routes have reached `MAX_ROUTES`.
    fn evict_oldest_manual_if_full(&mut self) {
        let manual_count = self.routes.iter().filter(|r| !r.is_auto()).count();
        if manual_count >= MAX_ROUTES
            && let Some(i) = (0..self.routes.len())
                .filter(|&i| !self.routes[i].is_auto() && self.prefer != self.routes[i].address)
                .min_by_key(|&i| self.routes[i].stats.last_ok.max(self.routes[i].added))
        {
            self.routes.remove(i);
        }
    }

    /// Replaces this known host's `"auto"` routes with the fresh
    /// peer-advertised direct endpoints, keeping all `"manual"` routes
    /// untouched, preserving `RouteStats` for unchanged `"auto"` addresses, and
    /// discarding loopback, Fake-IPs, sentinels, bare zones, and this device's
    /// own non-loopback local interface IPs.
    /// Returns: whether `self.routes` or `self.prefer` changed.
    pub fn sync_auto_routes(&mut self, endpoints: &[String], local_ips: &HashSet<IpAddr>) -> bool {
        self.sync_auto_routes_with(endpoints, local_ips, false)
    }

    /// Shared implementation of [`KnownHost::sync_auto_routes`] with an
    /// explicit `allow_loopback` knob for same-host tests.
    pub(crate) fn sync_auto_routes_with(
        &mut self,
        endpoints: &[String],
        local_ips: &HashSet<IpAddr>,
        allow_loopback: bool,
    ) -> bool {
        let mut manual = Vec::new();
        let mut prev_auto: HashMap<String, RouteRecord> = HashMap::new();
        let mut manual_keys: HashSet<String> = HashSet::new();

        for r in &self.routes {
            let key =
                crate::net::normalize_address(&r.address).unwrap_or_else(|_| r.address.clone());
            if r.is_auto() {
                prev_auto.insert(key, r.clone());
            } else {
                manual_keys.insert(key);
                manual.push(r.clone());
            }
        }

        let mut fresh_auto = Vec::new();
        let mut seen_auto: HashSet<String> = HashSet::new();
        let now = unix_now();
        for raw in endpoints {
            if fresh_auto.len() >= MAX_AUTO_ROUTES {
                break;
            }
            let Ok(norm) = crate::net::normalize_address(raw) else {
                continue;
            };
            let Ok((host, _)) = crate::net::split_address(&norm) else {
                continue;
            };
            if let Ok(ip) = host.parse::<IpAddr>() {
                let ip = ip.to_canonical();
                if crate::net::is_forbidden_direct_ip(ip, allow_loopback) {
                    continue;
                }
                if !ip.is_loopback() && local_ips.contains(&ip) {
                    continue;
                }
            } else if !crate::net::is_valid_host_domain(&host) {
                continue;
            }
            if manual_keys.contains(&norm) || !seen_auto.insert(norm.clone()) {
                continue;
            }
            if let Some(mut old) = prev_auto.remove(&norm) {
                old.address = norm;
                old.source = ROUTE_SOURCE_AUTO.to_owned();
                fresh_auto.push(old);
            } else {
                fresh_auto.push(RouteRecord {
                    address: norm,
                    source: ROUTE_SOURCE_AUTO.to_owned(),
                    added: now,
                    stats: RouteStats::default(),
                });
            }
        }

        let mut next = manual;
        next.extend(fresh_auto);
        let mut next_prefer = self.prefer.clone();
        if !next_prefer.is_empty()
            && next_prefer != PREFER_NETWORK
            && next_prefer != PREFER_ASSISTANT
            && next_prefer != PREFER_KYOKAI
            && !next.iter().any(|r| r.address == next_prefer)
        {
            next_prefer.clear();
        }
        if next == self.routes && next_prefer == self.prefer {
            return false;
        }
        self.routes = next;
        self.prefer = next_prefer;
        true
    }
}

/// Reports whether stored route `existing` names the same canonical endpoint as
/// `canonical` (already normalized by `net::normalize_address`).
fn route_matches(existing: &str, canonical: &str) -> bool {
    existing == canonical
        || crate::net::normalize_address(existing).ok().as_deref() == Some(canonical)
}

/// What this device keeps for signing in to one host besides its password
/// (`saved.<Device ID>` in the secrets store, controller side).
#[derive(Clone, Default, Serialize, Deserialize)]
pub struct Saved {
    /// The id of the login key the host last admitted.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub key: Option<String>,
    /// The sign-ins of the host's own services, for the built-in clients.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ssh: Option<Credentials>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub rdp: Option<Credentials>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub vnc: Option<Credentials>,
}

impl Saved {
    /// Whether nothing is kept.
    fn is_empty(&self) -> bool {
        self.key.is_none() && self.ssh.is_none() && self.rdp.is_none() && self.vnc.is_none()
    }

    /// A service's sign-in.
    pub fn service(&mut self, s: crate::tunnel::Service) -> &mut Option<Credentials> {
        match s {
            crate::tunnel::Service::Ssh => &mut self.ssh,
            crate::tunnel::Service::Rdp => &mut self.rdp,
            crate::tunnel::Service::Vnc => &mut self.vnc,
        }
    }
}

/// A saved sign-in to one of a host's services (`credentials.set`): a
/// user, an RDP domain, a password, an SSH key and the SSH server's key
/// pinned on first use.
#[derive(Clone, Default, Serialize, Deserialize)]
pub struct Credentials {
    /// How the GUI signs in, remembered with Remember (`key`, `password`,
    /// `account`, `none`); empty: it asks first. Kept as given, like the user.
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub method: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub user: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub domain: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub password: Option<zeroize::Zeroizing<String>>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub key_id: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub host_key: String,
}

/// The session kind a resume token belongs to: prevents a tunnel token from
/// resuming a desktop session or crossing between different services.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ResumeKind {
    Desktop,
    Tunnel(crate::tunnel::Service),
}

/// How a session's permissions were originally granted, used to re-verify
/// whether an automatic credential grant is still valid when a session resumes.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum GrantOrigin {
    /// Explicitly approved by the host user in a confirmation prompt.
    Confirmation,
    /// Admitted automatically with the temporary password at generation `u64`.
    TempPassword(u64),
    /// Admitted automatically with the permanent password at generation `u64`.
    PermPassword(u64),
    /// Admitted automatically with authorized sign-in key `id`.
    AuthorizedKey(String),
}

/// A resume token's grant: who may resume, with what session kind, permissions,
/// post-quantum identity and grant origin, and the session it resumes (which
/// the new connection replaces).
/// Notes: `until` is None while that session lives (a resume then
/// supersedes it), and RESUME_WINDOW after the host saw it drop.
struct Resume {
    key: String,
    pq_key: Option<String>,
    kind: ResumeKind,
    granted: Vec<Permission>,
    origin: GrantOrigin,
    issued: Instant,
    until: Option<Instant>,
    session: u64,
}

impl Resume {
    /// Whether the token may still be redeemed at `now`.
    fn valid(&self, now: Instant) -> bool {
        self.until.is_none_or(|u| u > now)
    }
}

/// A confirmation waiting for the host's user.
struct Pending {
    id: u64,
    key: String,
    device_id: String,
    known: bool,
    new_key: bool,
    /// Whether the controller proved a password or a key (false: it only
    /// asks).
    password: bool,
    want: Vec<Permission>,
    about: About,
    /// The name of the key the controller proved, if it proved one.
    key_name: Option<String>,
    /// A tunnel request's service.
    service: Option<crate::tunnel::Service>,
    reply: oneshot::Sender<Option<Vec<Permission>>>,
}

/// Where a connection comes from, as the login limits count it: an address
/// in one of the joined networks (each its own number: EasyTier's address
/// ranges repeat from one network to the next, so one network's guesses
/// never lock out another's device), or network 0, this computer's own
/// networks, for connections by address.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Source {
    pub network: u64,
    pub ip: IpAddr,
}

#[derive(Default)]
struct Limits {
    fails: HashMap<Source, VecDeque<Instant>>,
    blocked: HashMap<Source, Instant>,
    /// Per authenticated device-key failures/blocks so a pinned controller
    /// sharing a loopback/official-core source is still rate-limited on its
    /// own guesses while spared from another device's loopback failures.
    key_fails: HashMap<String, VecDeque<Instant>>,
    key_blocked: HashMap<String, Instant>,
    global: VecDeque<Instant>,
    global_until: Option<Instant>,
}

/// Forgets failures past FAIL_WINDOW and blocks that ran out, and keeps
/// the failures below MAX_SOURCES (the stalest go first), so that guesses
/// from ever new addresses cannot fill memory.
/// Notes: a block that has not run out is never evicted, or an attacker
/// cycling more sources than the table holds would clear its own; `failed`
/// adds none to a full table.
fn prune(l: &mut Limits, now: Instant) {
    l.fails.retain(|_, list| {
        while list.front().is_some_and(|t| now - *t > FAIL_WINDOW) {
            list.pop_front();
        }
        !list.is_empty()
    });
    l.blocked.retain(|_, until| *until > now);
    while l.fails.len() >= MAX_SOURCES {
        let Some(stalest) = l
            .fails
            .iter()
            .min_by_key(|(_, list)| list.back().copied())
            .map(|(k, _)| *k)
        else {
            break;
        };
        l.fails.remove(&stalest);
    }
    l.key_fails.retain(|_, list| {
        while list.front().is_some_and(|t| now - *t > FAIL_WINDOW) {
            list.pop_front();
        }
        !list.is_empty()
    });
    l.key_blocked.retain(|_, until| *until > now);
    while l.key_fails.len() >= MAX_SOURCES {
        let Some(stalest) = l
            .key_fails
            .iter()
            .min_by_key(|(_, list)| list.back().copied())
            .map(|(k, _)| k.clone())
        else {
            break;
        };
        l.key_fails.remove(&stalest);
    }
}

/// The host's access state, shared by the core and every session task.
pub struct Access {
    secrets: Arc<Secrets>,
    pub slots: Mutex<Slots>,
    limits: Mutex<Limits>,
    pending: Mutex<(u64, Vec<Pending>)>,
    /// Resume tokens issued to accepted controllers, in memory only.
    resumes: Mutex<HashMap<String, Resume>>,
    /// Monotonic generations bumped whenever the temporary or permanent
    /// password changes, invalidating credential-granted resume tokens.
    temp_gen: AtomicU64,
    perm_gen: AtomicU64,
    serve: Mutex<Serve>,
    /// The connection history while it is kept in memory only (No logs),
    /// by store name; None keeps it in the secrets store.
    memory: Mutex<Option<HashMap<&'static str, zeroize::Zeroizing<String>>>>,
    /// Held across each read, change and write of the history, so that two
    /// changes at once (a session noting its route while the person adds
    /// one) do not drop one of them.
    editing: Mutex<()>,
    /// Legacy 9-digit -> canonical 16-hex `NodeID` promotions observed in this
    /// run (unioned with persistent `KnownHost.legacy_id` mappings in
    /// [`Access::promoted_ids`] so GUIs migrate `gui.json` idempotently).
    promoted: Mutex<BTreeMap<String, String>>,
    /// Proxy-clean locally detected direct endpoints pushed by the Go engine
    /// (`assistant.sync` `direct_endpoints`), in memory only.
    local_direct_endpoints: Mutex<Vec<String>>,
}

impl Access {
    /// Loads the password slots and starts with no failures counted.
    pub fn load(secrets: Arc<Secrets>) -> Result<Self, String> {
        let slots = Slots::load(&secrets)?;
        let memory = secrets.get(NO_HISTORY_NAME).map(|_| HashMap::new());
        let access = Access {
            secrets,
            slots: Mutex::new(slots),
            limits: Mutex::default(),
            pending: Mutex::new((0, Vec::new())),
            resumes: Mutex::default(),
            temp_gen: AtomicU64::new(0),
            perm_gen: AtomicU64::new(0),
            serve: Mutex::default(),
            memory: Mutex::new(memory),
            editing: Mutex::default(),
            promoted: Mutex::default(),
            local_direct_endpoints: Mutex::default(),
        };
        access.roll_grants_forward()?;
        Ok(access)
    }

    /// Whether the host is in protected mode.
    pub fn protected(&self) -> bool {
        self.secrets.get(PROTECTED_NAME).is_some()
    }

    /// Turns protected mode on (a permanent password must be set) or off
    /// (with the permanent password).
    /// Side effects: rewrites the secrets store.
    pub fn set_protected(&self, on: bool, password: &str, host_key: &[u8]) -> Result<(), String> {
        let slots = self.slots.lock().map_err(|_| "access state poisoned")?;
        if on {
            if !slots.has_permanent() {
                return Err("protected mode needs a permanent password".into());
            }
            return self.secrets.set(PROTECTED_NAME, "true");
        }
        if !slots.check_permanent(password, host_key) {
            return Err("that is not the permanent password".into());
        }
        self.secrets.remove(PROTECTED_NAME)
    }

    /// Whether the connection history is written to the store (off with
    /// No logs).
    pub fn keeps_history(&self) -> bool {
        self.memory.lock().map(|m| m.is_none()).unwrap_or(true)
    }

    /// Keeps the connection history (trusted devices, known hosts) in the
    /// store, or in memory only, where it is gone when the engine stops.
    /// Side effects: moves the history out of the store (dropping it from
    /// there) or back into it.
    pub fn keep_history(&self, keep: bool) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut memory = self.memory.lock().map_err(|_| "access state poisoned")?;
        match (keep, memory.take()) {
            (false, None) => {
                let mut held = HashMap::new();
                for name in HISTORY {
                    if let Some(text) = self.secrets.get(name) {
                        held.insert(name, text);
                    }
                    self.secrets.remove(name)?;
                }
                self.secrets.set(NO_HISTORY_NAME, "true")?;
                *memory = Some(held);
            }
            (true, Some(held)) => {
                for (name, text) in held {
                    self.secrets.set(name, &text)?;
                }
                self.secrets.remove(NO_HISTORY_NAME)?;
            }
            (_, unchanged) => *memory = unchanged,
        }
        Ok(())
    }

    /// The history held in memory while No logs is on (none otherwise):
    /// what a run-mode move carries besides the store.
    pub fn held_history(&self) -> Vec<(String, zeroize::Zeroizing<String>)> {
        match self.memory.lock().ok().as_deref() {
            Some(Some(held)) => held
                .iter()
                .map(|(k, v)| (k.to_string(), v.clone()))
                .collect(),
            _ => Vec::new(),
        }
    }

    /// Holds the history for one read, change and write (`editing`).
    fn edit(&self) -> Result<MutexGuard<'_, ()>, String> {
        self.editing
            .lock()
            .map_err(|_| "access state poisoned".into())
    }

    /// A history entry, from memory while No logs is on.
    fn history(&self, name: &'static str) -> Option<zeroize::Zeroizing<String>> {
        match self.memory.lock().ok()?.as_ref() {
            Some(held) => held.get(name).cloned(),
            None => self.secrets.get(name),
        }
    }

    /// Stores a history entry, in memory only while No logs is on.
    fn store_history<T: Serialize>(&self, name: &'static str, value: &T) -> Result<(), String> {
        let text =
            zeroize::Zeroizing::new(serde_json::to_string(value).map_err(|e| e.to_string())?);
        let mut memory = self.memory.lock().map_err(|_| "access state poisoned")?;
        match memory.as_mut() {
            Some(held) => {
                held.insert(name, text);
                Ok(())
            }
            None => self.secrets.set(name, &text),
        }
    }

    /// The secrets store the slots persist into.
    pub fn secrets(&self) -> &Secrets {
        &self.secrets
    }

    /// Whom the host serves now.
    pub fn serve(&self) -> Serve {
        self.serve.lock().map(|s| *s).unwrap_or(Serve::None)
    }

    /// Sets whom the host serves; open confirmations are withdrawn when
    /// nobody can answer them any more.
    pub fn set_serve(&self, s: Serve) {
        if let Ok(mut cur) = self.serve.lock() {
            *cur = s;
        }
        if s != Serve::All
            && let Ok(mut p) = self.pending.lock()
        {
            p.1.clear(); // dropping the replies denies them
        }
        self.prune_invalid_resumes();
    }

    /// Current generation of the temporary password.
    pub fn temp_password_gen(&self) -> u64 {
        self.temp_gen.load(Ordering::Acquire)
    }

    /// Current generation of the permanent password.
    pub fn perm_password_gen(&self) -> u64 {
        self.perm_gen.load(Ordering::Acquire)
    }

    /// Notes that the temporary password changed and invalidates any resume
    /// tokens automatically granted under the previous temporary password.
    pub fn note_temp_password_changed(&self) {
        self.temp_gen.fetch_add(1, Ordering::AcqRel);
        self.prune_invalid_resumes();
    }

    /// Notes that the permanent password changed or was removed and invalidates
    /// any resume tokens automatically granted under the previous permanent
    /// password.
    pub fn note_perm_password_changed(&self) {
        self.perm_gen.fetch_add(1, Ordering::AcqRel);
        self.prune_invalid_resumes();
    }

    /// Which passwords open this host.
    pub fn password_mode(&self) -> PasswordMode {
        self.secrets
            .get(PASSWORD_MODE_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Sets which passwords open this host.
    /// Side effects: rewrites the secrets store and drops resume tokens whose
    /// automatic password grant is no longer accepted.
    pub fn set_password_mode(&self, mode: PasswordMode) -> Result<(), String> {
        self.store(PASSWORD_MODE_NAME, &mode)?;
        self.prune_invalid_resumes();
        Ok(())
    }

    /// Whether an accepted password admits without the host user's
    /// confirmation (on unless the host user turned it off).
    pub fn without_asking(&self) -> bool {
        self.secrets
            .get(WITHOUT_ASKING_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or(true)
    }

    /// Sets whether an accepted password admits without confirmation.
    /// Side effects: rewrites the secrets store and drops credential-granted
    /// resume tokens when turning off Connect without asking.
    pub fn set_without_asking(&self, on: bool) -> Result<(), String> {
        self.store(WITHOUT_ASKING_NAME, &on)?;
        if !on {
            self.prune_invalid_resumes();
        }
        Ok(())
    }

    /// Whether sessions must negotiate hybrid post-quantum key exchange
    /// (`pq-kem`, ML-KEM-1024); off by default so older Kyokai peers still
    /// connect with a warning.
    pub fn require_pq(&self) -> bool {
        self.secrets
            .get(REQUIRE_PQ_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or(false)
    }

    /// Sets whether sessions must negotiate post-quantum key exchange.
    /// Side effects: rewrites the secrets store.
    pub fn set_require_pq(&self, on: bool) -> Result<(), String> {
        self.store(REQUIRE_PQ_NAME, &on)
    }

    /// The ports of this host's services (standard unless its user set
    /// others).
    pub fn service_ports(&self) -> ServicePorts {
        self.secrets
            .get(SERVICE_PORTS_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Sets the ports of this host's services.
    /// Side effects: rewrites the secrets store.
    /// Notes: port 0 is refused; a later tunnel dials the new port, one
    /// open stays where it is.
    pub fn set_service_ports(&self, ports: ServicePorts) -> Result<(), String> {
        if [ports.ssh, ports.rdp, ports.vnc].contains(&Some(0)) {
            return Err("a port is between 1 and 65535".into());
        }
        self.store(SERVICE_PORTS_NAME, &ports)
    }

    /// The NanoKVM USB this host offers: off, with no devices chosen,
    /// until its user chooses.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    pub fn nanokvm(&self) -> crate::kvm::Settings {
        self.secrets
            .get(NANOKVM_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Sets the NanoKVM USB this host offers. Offering it is letting a
    /// correct password or key use it: turning it on adds `use-nanokvm` to
    /// the password grants, turning it off takes it out (the grant's tile
    /// may still change it on its own).
    /// Side effects: rewrites the secrets store.
    /// Notes: a session open with it keeps its devices; the next one opens
    /// the new ones.
    #[cfg(any(windows, target_os = "macos", target_os = "linux"))]
    pub fn set_nanokvm(&self, s: crate::kvm::Settings) -> Result<(), String> {
        if s.on && (s.video.is_empty() || s.serial.is_empty()) {
            return Err("choose the capture card and the serial port first".into());
        }
        let was = self.nanokvm().on;
        self.store(NANOKVM_NAME, &s)?;
        if s.on != was {
            let mut grants = self.password_grants();
            grants.retain(|p| *p != Permission::UseNanokvm);
            if s.on {
                grants.push(Permission::UseNanokvm);
            }
            self.set_password_grants(grants)?;
        }
        Ok(())
    }

    /// Whether and from where this host accepts sessions by address (on by
    /// default on desktop within `DEFAULT_BY_ADDRESS_RANGES`, off on Android;
    /// any saved user choice is preserved verbatim).
    pub fn by_address(&self) -> ByAddress {
        self.secrets
            .get(BY_ADDRESS_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Sets whether and from where this host accepts sessions by address.
    /// Side effects: rewrites the secrets store.
    pub fn set_by_address(&self, mut by: ByAddress) -> Result<(), String> {
        by.ranges = by
            .ranges
            .iter()
            .map(|r| r.trim().to_owned())
            .filter(|r| !r.is_empty())
            .collect();
        by.check()?;
        let announced = by.announced.trim();
        if announced.is_empty() {
            by.announced.clear();
        } else {
            let norm = crate::net::normalize_address(announced)?;
            let (host, _) = crate::net::split_address(&norm)?;
            if let Ok(ip) = host.parse::<IpAddr>() {
                if crate::net::is_forbidden_direct_ip(ip, false) {
                    return Err(format!(
                        "{announced:?} cannot be announced as a direct address"
                    ));
                }
            } else if !crate::net::is_valid_host_domain(&host) {
                return Err(format!("{announced:?} is not a valid announced host name"));
            }
            by.announced = norm;
        }
        self.store(BY_ADDRESS_NAME, &by)
    }

    /// Replaces the host's in-memory list of locally detected proxy-clean
    /// direct endpoints pushed by the Go engine (`assistant.sync`).
    pub fn set_local_direct_endpoints(&self, endpoints: Vec<String>) {
        let mut clean = Vec::new();
        let mut seen = HashSet::new();
        for raw in endpoints {
            let Ok(norm) = crate::net::normalize_address(&raw) else {
                continue;
            };
            if seen.insert(norm.clone()) {
                clean.push(norm);
            }
        }
        if let Ok(mut slot) = self.local_direct_endpoints.lock() {
            *slot = clean;
        }
    }

    /// Returns the clean direct endpoints this host advertises to authenticated
    /// peers after login and in authenticated status watches.
    /// Returns: empty list whenever `by_address.on == false` or `serve == None`
    /// so controllers clear stale auto-shared LAN addresses; otherwise up to
    /// `MAX_AUTO_ROUTES` (12) filtered endpoints admitted by `by_address.ranges`
    /// plus valid `.local`/`*.ts.net`/`*.et.net`/`*.mygo.internal` domains and
    /// any user-configured `by_address.announced` address.
    pub fn advertised_direct_endpoints(&self) -> Vec<String> {
        if self.serve() == Serve::None {
            return Vec::new();
        }
        let by = self.by_address();
        if !by.on {
            return Vec::new();
        }
        let detected = self
            .local_direct_endpoints
            .lock()
            .map(|v| v.clone())
            .unwrap_or_default();

        let announced = (!by.announced.is_empty())
            .then(|| crate::net::normalize_address(&by.announced).ok())
            .flatten()
            .filter(|norm| {
                crate::net::split_address(norm).is_ok_and(|(host, _)| {
                    if let Ok(ip) = host.parse::<IpAddr>() {
                        !crate::net::is_forbidden_direct_ip(ip, false)
                    } else {
                        crate::net::is_valid_host_domain(&host)
                    }
                })
            });

        let mut out = Vec::new();
        let mut seen = HashSet::new();
        // Reserve one slot if the user configured an explicit announced address
        // so it is never truncated by the 12-entry cap.
        let detected_limit = if announced.is_some() {
            MAX_AUTO_ROUTES - 1
        } else {
            MAX_AUTO_ROUTES
        };
        for raw in detected {
            if out.len() >= detected_limit {
                break;
            }
            let Ok(norm) = crate::net::normalize_address(&raw) else {
                continue;
            };
            let Ok((host, _)) = crate::net::split_address(&norm) else {
                continue;
            };
            if let Ok(ip) = host.parse::<IpAddr>() {
                let ip = ip.to_canonical();
                if crate::net::is_forbidden_direct_ip(ip, false) || !by.admits(ip) {
                    continue;
                }
            } else if !crate::net::is_valid_detected_domain(&host) {
                continue;
            }
            if seen.insert(norm.clone()) {
                out.push(norm);
            }
        }
        if let Some(ext) = announced
            && seen.insert(ext.clone())
        {
            out.push(ext);
        }
        out
    }

    /// Collects this device's own non-loopback interface IPs (combining OS
    /// interfaces and Go-detected local endpoints) so a controller never adds
    /// its own address as a peer's `"auto"` route.
    fn own_non_loopback_ips(&self) -> HashSet<IpAddr> {
        let mut ips = crate::net::local_non_loopback_ips();
        if let Ok(local) = self.local_direct_endpoints.lock() {
            for raw in local.iter() {
                if let Ok((host, _)) = crate::net::split_address(raw)
                    && let Ok(ip) = host.parse::<IpAddr>()
                {
                    let ip = ip.to_canonical();
                    if !ip.is_loopback() && !ip.is_unspecified() {
                        ips.insert(ip);
                    }
                }
            }
        }
        ips
    }

    /// Replaces a known host's `"auto"` routes with the fresh peer-advertised
    /// direct endpoints received after cryptographic authentication.
    /// Side effects: rewrites known hosts only when routes or `prefer` changed.
    pub fn sync_auto_routes(&self, device_id: &str, endpoints: &[String]) -> Result<bool, String> {
        let local_ips = self.own_non_loopback_ips();
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        let Some(host) = all.get_mut(&target_id) else {
            return Ok(false);
        };
        if !host.sync_auto_routes(endpoints, &local_ips) {
            return Ok(false);
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)?;
        Ok(true)
    }

    /// What the permanent password admits with nobody at the computer
    /// (unattended): what a password grants, within `want`; None when
    /// Connect without asking is off, for a new key claiming a trusted
    /// Device ID, or when nothing wanted is a password grant.
    pub fn unattended(
        &self,
        key: &str,
        device_id: &str,
        legacy_id: Option<&str>,
        want: &[Permission],
    ) -> Option<Vec<Permission>> {
        if !self.without_asking() || self.claims_other_key(key, device_id, legacy_id) {
            return None;
        }
        let grants = self.password_grants();
        let granted: Vec<Permission> = want
            .iter()
            .copied()
            .filter(|p| grants.contains(p))
            .collect();
        (!granted.is_empty()).then_some(granted)
    }

    /// The permissions a correct password grants without asking.
    pub fn password_grants(&self) -> Vec<Permission> {
        self.secrets
            .get(PASSWORD_GRANTS_NAME)
            .and_then(|t| {
                serde_json::from_str::<Vec<Value>>(&t).ok().map(|v| {
                    v.into_iter()
                        .filter_map(|p| serde_json::from_value(p).ok())
                        .collect()
                })
            })
            .unwrap_or_else(|| DEFAULT_PASSWORD_GRANTS.to_vec())
    }

    /// Sets what a correct password grants without asking.
    /// Side effects: rewrites the secrets store and drops credential-granted
    /// resume tokens carrying permissions no longer granted.
    pub fn set_password_grants(&self, mut grants: Vec<Permission>) -> Result<(), String> {
        grants.sort();
        grants.dedup();
        self.store(PASSWORD_GRANTS_NAME, &grants)?;
        self.store(PASSWORD_GRANTS_KNOWN_NAME, &ALL_PERMISSIONS)?;
        self.prune_invalid_resumes();
        Ok(())
    }

    /// Brings password grants an older version stored up to this one: a
    /// permission it did not know gets its default (`see-status` on, the
    /// services off), and what the host's user chose stays.
    /// Side effects: rewrites the secrets store when something was new.
    fn roll_grants_forward(&self) -> Result<(), String> {
        let Some(stored) = self.secrets.get(PASSWORD_GRANTS_NAME) else {
            return Ok(());
        };
        let known: Vec<Permission> = match self.secrets.get(PASSWORD_GRANTS_KNOWN_NAME) {
            Some(t) => serde_json::from_str::<Vec<Value>>(&t)
                .map(|v| {
                    v.into_iter()
                        .filter_map(|p| serde_json::from_value(p).ok())
                        .collect()
                })
                .unwrap_or_default(),
            // 0.4.0 and older knew the first five non-AI permissions.
            None => ALL_PERMISSIONS[..5].to_vec(),
        };
        if ALL_PERMISSIONS.iter().all(|p| known.contains(p)) {
            return Ok(());
        }
        let mut grants: Vec<Permission> = serde_json::from_str::<Vec<Value>>(&stored)
            .map(|v| {
                v.into_iter()
                    .filter_map(|p| serde_json::from_value(p).ok())
                    .collect()
            })
            .unwrap_or_default();
        grants.extend(
            DEFAULT_PASSWORD_GRANTS
                .iter()
                .filter(|p| !known.contains(p)),
        );
        self.set_password_grants(grants)
    }

    /// Whether a controller that proved a password is admitted without
    /// asking: Connect without asking is on, everything it wants is a
    /// password grant, and its key is not a new one claiming a Device ID
    /// the host trusts under another key.
    pub fn admits_by_password(
        &self,
        key: &str,
        device_id: &str,
        legacy_id: Option<&str>,
        want: &[Permission],
    ) -> bool {
        let grants = self.password_grants();
        self.without_asking()
            && want.iter().all(|p| grants.contains(p))
            && !self.claims_other_key(key, device_id, legacy_id)
    }

    /// Whether `key` is new and either its canonical ID (`device_id`) or its
    /// legacy 9-digit ID (`legacy_id`) is trusted under another key
    /// (the interface says "a new key claiming this ID").
    fn claims_other_key(&self, key: &str, device_id: &str, legacy_id: Option<&str>) -> bool {
        let trusted = self.trusted();
        if trusted.contains_key(key) {
            return false;
        }
        trusted.values().any(|t| {
            t.device_id == device_id
                || t.legacy_id.as_deref() == Some(device_id)
                || legacy_id
                    .is_some_and(|leg| t.device_id == leg || t.legacy_id.as_deref() == Some(leg))
        })
    }

    /// Refuses a source or controller key that is blocked, and unpinned
    /// controllers while the global backoff runs.
    /// Notes: on a shared loopback source (an official EasyTier core where
    /// every peer arrives from 127.0.0.1), a pinned device whose own key is
    /// not blocked is spared from another device's loopback failures while
    /// still strictly rate-limited on its own key.
    pub fn admit(&self, from: Source, key: &str, pinned: bool) -> Result<(), Refusal> {
        let l = self.limits.lock().map_err(|_| Refusal::Busy)?;
        let now = Instant::now();
        if !key.is_empty() && l.key_blocked.get(key).is_some_and(|until| *until > now) {
            return Err(Refusal::RateLimited);
        }
        if l.blocked.get(&from).is_some_and(|until| *until > now)
            && !(pinned && from.ip.is_loopback())
        {
            return Err(Refusal::RateLimited);
        }
        if !pinned && l.global_until.is_some_and(|until| until > now) {
            return Err(Refusal::RateLimited);
        }
        Ok(())
    }

    /// Counts one failed login from a source and optional controller key.
    /// Side effects: may block the source, block the controller key, or start
    /// the global backoff.
    /// Notes: with MAX_SOURCES blocks running, the source is not blocked
    /// (no block is evicted for it): it keeps its failures, to be blocked
    /// once a block runs out, and the global backoff starts.
    pub fn failed(&self, from: Source, key: &str) {
        let Ok(mut guard) = self.limits.lock() else {
            return;
        };
        let l = &mut *guard;
        let now = Instant::now();
        prune(l, now);
        let list = l.fails.entry(from).or_default();
        list.push_back(now);
        while list.front().is_some_and(|t| now - *t > FAIL_WINDOW) {
            list.pop_front();
        }
        if list.len() >= FAILS_PER_ADDRESS {
            if l.blocked.len() < MAX_SOURCES {
                list.clear();
                l.blocked.insert(from, now + ADDRESS_BLOCK);
            } else {
                while list.len() > FAILS_PER_ADDRESS {
                    list.pop_front();
                }
                l.global_until = Some(now + GLOBAL_WAIT);
            }
        }
        if !key.is_empty() {
            let klist = l.key_fails.entry(key.to_owned()).or_default();
            klist.push_back(now);
            while klist.front().is_some_and(|t| now - *t > FAIL_WINDOW) {
                klist.pop_front();
            }
            if klist.len() >= FAILS_PER_ADDRESS {
                if l.key_blocked.len() < MAX_SOURCES {
                    klist.clear();
                    l.key_blocked.insert(key.to_owned(), now + ADDRESS_BLOCK);
                } else {
                    while klist.len() > FAILS_PER_ADDRESS {
                        klist.pop_front();
                    }
                    l.global_until = Some(now + GLOBAL_WAIT);
                }
            }
        }
        l.global.push_back(now);
        while l
            .global
            .front()
            .is_some_and(|t| now - *t > Duration::from_secs(60))
        {
            l.global.pop_front();
        }
        if l.global.len() > GLOBAL_FAILS {
            l.global_until = Some(now + GLOBAL_WAIT);
        }
    }

    /// Opens a confirmation for the host's user.
    /// Inputs: `password` says whether the controller proved a password or a
    /// key; `key_name` names the key it proved; `service` is a tunnel
    /// request's.
    /// Returns: the receiver of the decision (granted permissions, or None
    /// for a denial), or `Busy` when too many are open.
    #[allow(clippy::too_many_arguments)]
    pub fn ask(
        &self,
        key: &str,
        device_id: &str,
        legacy_id: Option<&str>,
        want: Vec<Permission>,
        about: &About,
        password: bool,
        key_name: Option<&str>,
        service: Option<crate::tunnel::Service>,
    ) -> Result<(u64, Decision), Refusal> {
        let known = self.trusted().contains_key(key);
        let new_key = self.claims_other_key(key, device_id, legacy_id);
        let mut p = self.pending.lock().map_err(|_| Refusal::Busy)?;
        p.1.retain(|q| !q.reply.is_closed());
        if p.1.len() >= MAX_PENDING || p.1.iter().any(|q| q.key == key) {
            return Err(Refusal::Busy);
        }
        p.0 += 1;
        let id = p.0;
        let (reply, rx) = oneshot::channel();
        p.1.push(Pending {
            id,
            key: key.to_owned(),
            device_id: device_id.to_owned(),
            known,
            new_key,
            password,
            want,
            about: about.clone(),
            key_name: key_name.map(String::from),
            service,
            reply,
        });
        Ok((id, rx))
    }

    /// Closes a confirmation the session gave up on (timeout, disconnect).
    pub fn withdraw(&self, id: u64) {
        if let Ok(mut p) = self.pending.lock() {
            p.1.retain(|q| q.id != id);
        }
    }

    /// Whether a controller waits for the host user's answer: while one
    /// does, no session's input reaches Kyokai's own windows, so nobody
    /// answers it in the host user's place.
    #[cfg_attr(
        not(any(windows, target_os = "macos", target_os = "linux")),
        allow(dead_code)
    )]
    pub fn asking(&self) -> bool {
        self.pending
            .lock()
            .is_ok_and(|p| p.1.iter().any(|q| !q.reply.is_closed()))
    }

    /// The open confirmations, for the host's interface.
    pub fn pending(&self) -> Value {
        let Ok(mut p) = self.pending.lock() else {
            return json!([]);
        };
        p.1.retain(|q| !q.reply.is_closed());
        p.1.iter()
            .map(|q| {
                json!({
                    "id": q.id,
                    "device_id": q.device_id,
                    "known": q.known,
                    "new_key": q.new_key,
                    "password": q.password,
                    "want": q.want,
                    "about": q.about,
                    "key": q.key_name,
                    "service": q.service,
                })
            })
            .collect()
    }

    /// Answers a confirmation: `granted` None denies; the granted set is cut
    /// down to what was asked for.
    pub fn decide(&self, id: u64, granted: Option<Vec<Permission>>) -> Result<(), String> {
        let mut p = self.pending.lock().map_err(|_| "access state poisoned")?;
        let i =
            p.1.iter()
                .position(|q| q.id == id)
                .ok_or("that request is no longer open")?;
        let q = p.1.remove(i);
        let granted = granted.map(|g| {
            let mut g: Vec<_> = g.into_iter().filter(|x| q.want.contains(x)).collect();
            g.sort();
            g.dedup();
            g
        });
        q.reply
            .send(granted)
            .map_err(|_| "that request is no longer open".to_string())
    }

    /// The trusted devices, keyed by base64 device key.
    pub fn trusted(&self) -> BTreeMap<String, Trusted> {
        self.history(TRUSTED_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Records an accepted controller, pinning its post-quantum device key
    /// (`pq_key`) on first post-quantum authenticated session and promoting its
    /// display ID from legacy 9-digit to unified 16-hex `NodeID` when present.
    /// Side effects: rewrites the secrets store.
    pub fn trust(
        &self,
        key: &str,
        device_id: &str,
        legacy_id: Option<&str>,
        granted: &[Permission],
        about: &About,
        pq_key: Option<&str>,
    ) -> Result<(), String> {
        let now = unix_now();
        let _editing = self.edit()?;
        let mut all = self.trusted();
        let entry = all.entry(key.to_owned()).or_insert(Trusted {
            device_id: device_id.to_owned(),
            legacy_id: None,
            first: now,
            last: now,
            granted: Vec::new(),
            about: About::default(),
            pq_key: None,
        });
        if let Some(leg) = legacy_id
            && leg != device_id
            && crate::identity::is_legacy_id(leg)
            && crate::identity::is_node_id(device_id)
        {
            if entry.device_id == leg
                && let Ok(mut p) = self.promoted.lock()
            {
                p.insert(leg.to_owned(), device_id.to_owned());
            }
            entry.legacy_id = Some(leg.to_owned());
        }
        entry.about = about.clone();
        entry.last = now;
        entry.device_id = device_id.to_owned();
        entry.granted = granted.to_vec();
        if let Some(pq) = pq_key {
            entry.pq_key = Some(pq.to_owned());
        }
        self.store_history(TRUSTED_NAME, &all)
    }

    /// Forgets a trusted device.
    pub fn untrust(&self, key: &str) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.trusted();
        all.remove(key).ok_or("not a trusted device")?;
        // A revoked device cannot slip back in through a resume.
        if let Ok(mut r) = self.resumes.lock() {
            r.retain(|_, v| v.key != key);
        }
        self.store_history(TRUSTED_NAME, &all)
    }

    /// Reports whether `origin` and `granted` are still authorized under the
    /// host's current access settings (used on resume redemption and when
    /// settings or credentials change).
    fn resume_origin_valid(&self, origin: &GrantOrigin, granted: &[Permission]) -> bool {
        let serve = self.serve();
        if serve == Serve::None {
            return false;
        }
        match origin {
            GrantOrigin::Confirmation => serve == Serve::All,
            GrantOrigin::TempPassword(generation) => {
                serve == Serve::All
                    && self.temp_password_gen() == *generation
                    && self.password_mode().accepts(Slot::Temporary)
                    && self.without_asking()
                    && {
                        let grants = self.password_grants();
                        granted.iter().all(|p| grants.contains(p))
                    }
            }
            GrantOrigin::PermPassword(generation) => {
                self.perm_password_gen() == *generation
                    && self.password_mode().accepts(Slot::Permanent)
                    && self.without_asking()
                    && {
                        let grants = self.password_grants();
                        granted.iter().all(|p| grants.contains(p))
                    }
            }
            GrantOrigin::AuthorizedKey(id) => {
                self.without_asking()
                    && crate::keys::authorized(&self.secrets)
                        .iter()
                        .any(|k| !k.off && k.id == *id)
                    && {
                        let grants = self.password_grants();
                        granted.iter().all(|p| grants.contains(p))
                    }
            }
        }
    }

    /// Drops any stored resume tokens whose grant origin or permissions are no
    /// longer valid under the current access settings or authorized keys.
    pub fn prune_invalid_resumes(&self) {
        let now = Instant::now();
        if let Ok(mut r) = self.resumes.lock() {
            r.retain(|_, v| v.valid(now) && self.resume_origin_valid(&v.origin, &v.granted));
        }
    }

    /// Issues a single-use token that lets this controller key resume a
    /// dropped session with the same kind, post-quantum key, permissions and
    /// grant origin (host side); `session` is the session it was issued in.
    /// Returns: None if the OS random source fails (never issues a weak token).
    pub fn issue_resume(
        &self,
        key: &str,
        pq_key: Option<&str>,
        kind: ResumeKind,
        granted: &[Permission],
        origin: GrantOrigin,
        session: u64,
    ) -> Option<String> {
        let mut bytes = [0u8; 32];
        if let Err(e) = getrandom::fill(&mut bytes) {
            log::error!("access: OS random source failed; refusing to issue resume token: {e}");
            return None;
        }
        let token = base64::Engine::encode(&base64::engine::general_purpose::STANDARD, bytes);
        let Ok(mut r) = self.resumes.lock() else {
            return None;
        };
        let now = Instant::now();
        r.retain(|_, v| v.valid(now));
        if r.len() >= MAX_RESUMES
            && let Some(oldest) = r
                .iter()
                .min_by_key(|(_, v)| v.issued)
                .map(|(k, _)| k.clone())
        {
            r.remove(&oldest);
        }
        r.insert(
            token.clone(),
            Resume {
                key: key.to_owned(),
                pq_key: pq_key.map(str::to_owned),
                kind,
                granted: granted.to_vec(),
                origin,
                issued: now,
                until: None,
                session,
            },
        );
        Some(token)
    }

    /// Redeems a resume token for the controller key, post-quantum key and
    /// session kind that hold it, re-checking that its grant origin and
    /// permissions are still authorized.
    /// Returns: `(granted, session, origin)`, or None for an unknown, used,
    /// expired, mismatched or revoked token.
    pub fn take_resume(
        &self,
        token: &str,
        key: &str,
        pq_key: Option<&str>,
        kind: ResumeKind,
    ) -> Option<(Vec<Permission>, u64, GrantOrigin)> {
        let r = self.resumes.lock().ok()?.remove(token)?;
        let ok = r.key == key
            && r.pq_key.as_deref() == pq_key
            && r.kind == kind
            && r.valid(Instant::now())
            && self.resume_origin_valid(&r.origin, &r.granted);
        ok.then_some((r.granted, r.session, r.origin))
    }

    /// Starts the resume window of a host session whose connection dropped:
    /// its tokens stay valid for RESUME_WINDOW from now.
    pub fn resume_dropped(&self, session: u64) {
        if let Ok(mut r) = self.resumes.lock() {
            let until = Instant::now() + RESUME_WINDOW;
            for v in r.values_mut().filter(|v| v.session == session) {
                v.until.get_or_insert(until);
            }
        }
    }

    /// Drops the resume tokens of a host session that ended otherwise than
    /// by a dropped connection (a goodbye, the host's user closing it, a
    /// revoked device): nothing resumes it.
    pub fn drop_resumes(&self, session: u64) {
        if let Ok(mut r) = self.resumes.lock() {
            r.retain(|_, v| v.session != session);
        }
    }

    /// Resolves a host ID (`16-hex` NodeID or `9-digit` legacy ID) to the
    /// canonical key currently stored in `known_hosts` (falling back to
    /// `device_id` if not yet known).
    pub fn resolve_known_id(&self, device_id: &str) -> String {
        let all = self.known_hosts();
        resolve_in(&all, device_id)
    }

    /// Returns the legacy 9-digit ID associated with `device_id` (if known or
    /// derivable from the pinned host's Ed25519 key).
    pub fn legacy_id_for(&self, device_id: &str) -> Option<String> {
        if crate::identity::is_legacy_id(device_id) {
            return Some(device_id.to_owned());
        }
        let host = self.known(device_id)?;
        if let Some(leg) = host.legacy_id {
            return Some(leg);
        }
        let pk: [u8; 32] = base64::Engine::decode(
            &base64::engine::general_purpose::STANDARD,
            host.key.as_bytes(),
        )
        .ok()?
        .try_into()
        .ok()?;
        Some(crate::identity::device_id(&pk))
    }

    /// Returns all legacy 9-digit -> canonical 16-hex `NodeID` promotions
    /// observed or recorded on pinned hosts and trusted controllers so GUIs
    /// can migrate `gui.json` records idempotently.
    pub fn promoted_ids(&self) -> BTreeMap<String, String> {
        let mut out = self.promoted.lock().map(|p| p.clone()).unwrap_or_default();
        for (id, h) in self.known_hosts() {
            if let Some(leg) = h.legacy_id
                && leg != id
                && crate::identity::is_legacy_id(&leg)
                && crate::identity::is_node_id(&id)
            {
                out.insert(leg, id);
            }
        }
        for t in self.trusted().into_values() {
            if let Some(leg) = t.legacy_id
                && leg != t.device_id
                && crate::identity::is_legacy_id(&leg)
                && crate::identity::is_node_id(&t.device_id)
            {
                out.insert(leg, t.device_id);
            }
        }
        out
    }

    /// Atomically promotes an existing pinned 9-digit host record (`old_id`)
    /// to its cryptographically verified unified 16-hex `NodeID` (`new_id`),
    /// re-keying `known_hosts`, `saved.<id>`, and `saved_password.<id>` (and
    /// updating `trusted_devices` display ID if that peer key is also trusted)
    /// without splitting TOFU pins or losing saved credentials.
    /// Inputs: `host_key` (base64 Ed25519) and optional `host_pq_key` (base64
    /// ML-DSA-65) must have been verified over the handshake together with the
    /// signed `new_id`.
    /// Returns: `Ok(true)` if a legacy `known_hosts` record was re-keyed.
    pub fn promote_host(
        &self,
        host_key: &str,
        host_pq_key: Option<&str>,
        old_id: &str,
        new_id: &str,
    ) -> Result<bool, String> {
        if !crate::identity::is_legacy_id(old_id) || !crate::identity::is_node_id(new_id) {
            return Ok(false);
        }
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let promoted = self.promote_in_map(&mut all, host_key, host_pq_key, old_id, new_id)?;
        if promoted {
            self.store_history(KNOWN_HOSTS_NAME, &all)?;
        }
        let mut trusted = self.trusted();
        if let Some(entry) = trusted.get_mut(host_key)
            && (entry.device_id == old_id || entry.legacy_id.is_none())
        {
            if entry.device_id == old_id {
                entry.device_id = new_id.to_owned();
                if let Ok(mut p) = self.promoted.lock() {
                    p.insert(old_id.to_owned(), new_id.to_owned());
                }
            }
            entry.legacy_id = Some(old_id.to_owned());
            self.store_history(TRUSTED_NAME, &trusted)?;
        }
        Ok(promoted)
    }

    /// Re-keys `old_id -> new_id` inside `all` when `old_id` matches `host_key`
    /// and any pinned `pq_key`, migrating `saved_password.*` and `saved.*`.
    /// Caller holds `self.edit()`.
    fn promote_in_map(
        &self,
        all: &mut BTreeMap<String, KnownHost>,
        host_key: &str,
        host_pq_key: Option<&str>,
        old_id: &str,
        new_id: &str,
    ) -> Result<bool, String> {
        let Some(old) = all.get(old_id) else {
            if let Some(existing) = all.get_mut(new_id)
                && existing.key == host_key
                && existing.legacy_id.is_none()
            {
                existing.legacy_id = Some(old_id.to_owned());
                return Ok(true);
            }
            return Ok(false);
        };
        if old.key != host_key {
            return Ok(false);
        }
        if let Some(pinned_pq) = old.pq_key.as_deref()
            && host_pq_key != Some(pinned_pq)
        {
            return Ok(false);
        }
        if let Some(existing) = all.get(new_id)
            && existing.key != host_key
        {
            return Ok(false);
        }
        let mut old = all.remove(old_id).expect("checked");
        if old.pq_key.is_none()
            && let Some(pq) = host_pq_key
        {
            old.pq_key = Some(pq.to_owned());
        }
        old.legacy_id = Some(old_id.to_owned());
        match all.get_mut(new_id) {
            Some(existing) => {
                merge_known_host(existing, old);
            }
            None => {
                all.insert(new_id.to_owned(), old);
            }
        }
        // Migrate saved password and saved service/key sign-ins atomically.
        let old_pw_key = format!("{SAVED_PASSWORD_PREFIX}{old_id}");
        let new_pw_key = format!("{SAVED_PASSWORD_PREFIX}{new_id}");
        if let Some(pw) = self.secrets.get(&old_pw_key) {
            if self.secrets.get(&new_pw_key).is_none() {
                self.secrets.set(&new_pw_key, &pw)?;
            }
            self.secrets.remove(&old_pw_key)?;
        }
        let old_saved_key = format!("{SAVED_PREFIX}{old_id}");
        let new_saved_key = format!("{SAVED_PREFIX}{new_id}");
        if let Some(old_text) = self.secrets.get(&old_saved_key) {
            if let Ok(old_saved) = serde_json::from_str::<Saved>(&old_text) {
                let mut merged = self
                    .secrets
                    .get(&new_saved_key)
                    .and_then(|t| serde_json::from_str::<Saved>(&t).ok())
                    .unwrap_or_default();
                if merged.key.is_none() {
                    merged.key = old_saved.key;
                }
                if merged.ssh.is_none() {
                    merged.ssh = old_saved.ssh;
                }
                if merged.rdp.is_none() {
                    merged.rdp = old_saved.rdp;
                }
                if merged.vnc.is_none() {
                    merged.vnc = old_saved.vnc;
                }
                if !merged.is_empty() {
                    self.store(&new_saved_key, &merged)?;
                }
            }
            self.secrets.remove(&old_saved_key)?;
        }
        if let Ok(mut p) = self.promoted.lock() {
            p.insert(old_id.to_owned(), new_id.to_owned());
        }
        Ok(true)
    }

    /// The host key pinned for a Device ID, if any (controller side).
    #[cfg(test)]
    pub fn known_host(&self, device_id: &str) -> Option<String> {
        self.known(device_id).map(|h| h.key)
    }

    /// Keeps a host's password for later connections (controller side), in
    /// the encrypted secrets store like every other secret.
    pub fn save_password(&self, device_id: &str, password: &str) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        self.secrets
            .set(&format!("{SAVED_PASSWORD_PREFIX}{id}"), password)
    }

    /// The password kept for a host, if any.
    pub fn saved_password(&self, device_id: &str) -> Option<zeroize::Zeroizing<String>> {
        let id = self.resolve_known_id(device_id);
        self.secrets
            .get(&format!("{SAVED_PASSWORD_PREFIX}{id}"))
            .or_else(|| {
                (id != device_id)
                    .then(|| {
                        self.secrets
                            .get(&format!("{SAVED_PASSWORD_PREFIX}{device_id}"))
                    })
                    .flatten()
            })
    }

    /// Forgets the password kept for a host.
    pub fn forget_password(&self, device_id: &str) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        let legacy = self.known(&id).and_then(|h| h.legacy_id);
        self.secrets
            .remove(&format!("{SAVED_PASSWORD_PREFIX}{id}"))?;
        if id != device_id {
            self.secrets
                .remove(&format!("{SAVED_PASSWORD_PREFIX}{device_id}"))?;
        }
        if let Some(leg) = legacy
            && leg != id
            && leg != device_id
        {
            self.secrets
                .remove(&format!("{SAVED_PASSWORD_PREFIX}{leg}"))?;
        }
        Ok(())
    }

    /// What this device keeps for signing in to a host besides its password
    /// (controller side).
    pub fn saved(&self, device_id: &str) -> Saved {
        let id = self.resolve_known_id(device_id);
        self.secrets
            .get(&format!("{SAVED_PREFIX}{id}"))
            .or_else(|| {
                (id != device_id)
                    .then(|| self.secrets.get(&format!("{SAVED_PREFIX}{device_id}")))
                    .flatten()
            })
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default()
    }

    /// Keeps what this device saves for a host; an empty entry is removed.
    /// Side effects: rewrites the secrets store.
    pub fn set_saved(&self, device_id: &str, saved: &Saved) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        let name = format!("{SAVED_PREFIX}{id}");
        if saved.is_empty() {
            return self.secrets.remove(&name);
        }
        self.store(&name, saved)
    }

    /// Remembers the login key a host admitted, or forgets the one
    /// remembered (None) when the host admitted another way.
    pub fn remember_key(&self, device_id: &str, key: Option<&str>) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        let mut saved = self.saved(&id);
        if saved.key.as_deref() == key {
            return Ok(());
        }
        saved.key = key.map(String::from);
        self.set_saved(&id, &saved)
    }

    /// Saves the sign-in of one of a host's services (`credentials.set`):
    /// it replaces the one saved, except that a password or a server key
    /// left out keeps the saved one and an empty password removes it.
    /// Side effects: rewrites the secrets store.
    pub fn save_credentials(
        &self,
        device_id: &str,
        service: crate::tunnel::Service,
        mut new: Credentials,
    ) -> Result<(), String> {
        if !["", "key", "password", "account", "none"].contains(&new.method.as_str()) {
            return Err("bad sign-in method".into());
        }
        let id = self.resolve_known_id(device_id);
        let mut saved = self.saved(&id);
        let slot = saved.service(service);
        let old = slot.take().unwrap_or_default();
        new.password = match new.password {
            Some(p) if p.is_empty() => None,
            Some(p) => Some(p),
            None => old.password,
        };
        if new.host_key.is_empty() {
            new.host_key = old.host_key;
        }
        *slot = Some(new);
        self.set_saved(&id, &saved)
    }

    /// Forgets the sign-in of one of a host's services, the key it
    /// admitted (`key`) or its Kyokai password (`password`).
    pub fn forget_credentials(&self, device_id: &str, what: &str) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        let mut saved = self.saved(&id);
        match what {
            // The Kyokai password alone (regression: it was refused as an
            // unknown service, so only Forget all removed it).
            "password" => return self.forget_password(&id),
            "key" => saved.key = None,
            _ => {
                let s: crate::tunnel::Service = serde_json::from_value(json!(what))
                    .map_err(|_| format!("{what:?} is not a service"))?;
                *saved.service(s) = None;
            }
        }
        self.set_saved(&id, &saved)
    }

    /// Forgets everything kept for signing in to a host: its password and
    /// its saved entry.
    pub fn forget_saved(&self, device_id: &str) -> Result<(), String> {
        let id = self.resolve_known_id(device_id);
        let legacy = self.known(&id).and_then(|h| h.legacy_id);
        self.forget_password(&id)?;
        self.secrets.remove(&format!("{SAVED_PREFIX}{id}"))?;
        if id != device_id {
            self.secrets.remove(&format!("{SAVED_PREFIX}{device_id}"))?;
        }
        if let Some(leg) = legacy
            && leg != id
            && leg != device_id
        {
            self.secrets.remove(&format!("{SAVED_PREFIX}{leg}"))?;
        }
        Ok(())
    }

    /// Pins a host key for its canonical ID, or refreshes its last connection
    /// (controller side), keeping its routes, adding the address dialed and
    /// noting that its route connected. When `legacy_id` is supplied and a
    /// matching legacy record exists under the same `key`, it is promoted
    /// atomically in place.
    /// Inputs: `address`, the address dialed, or empty over the network;
    /// `features`, what the host announced in this session; `legacy_id`, the
    /// host's 9-digit Ed25519-derived ID when `device_id` is a 16-hex `NodeID`.
    /// Notes: a new key (the person trusted it) keeps the routes: they are
    /// where the device is, whatever its key.
    #[allow(clippy::too_many_arguments)]
    pub fn pin_host(
        &self,
        device_id: &str,
        key: &str,
        about: &About,
        address: &str,
        features: &[String],
        pq_key: Option<&str>,
        legacy_id: Option<&str>,
    ) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        if let Some(old_id) = legacy_id
            && old_id != device_id
            && crate::identity::is_legacy_id(old_id)
            && crate::identity::is_node_id(device_id)
        {
            let _ = self.promote_in_map(&mut all, key, pq_key, old_id, device_id)?;
        }
        let target_id = resolve_in(&all, device_id);
        let host = all.entry(target_id).or_insert_with(|| KnownHost {
            key: String::new(),
            last: 0,
            about: About::default(),
            address: String::new(),
            routes: Vec::new(),
            network: RouteStats::default(),
            assistant: RouteStats::default(),
            prefer: String::new(),
            features: Vec::new(),
            pq_key: None,
            legacy_id: None,
        });
        if host.key != key {
            host.pq_key = pq_key.map(str::to_owned);
        } else if let Some(pq) = pq_key {
            host.pq_key = Some(pq.to_owned());
        }
        if let Some(old_id) = legacy_id
            && old_id != device_id
            && crate::identity::is_legacy_id(old_id)
        {
            host.legacy_id = Some(old_id.to_owned());
        }
        host.key = key.to_owned();
        host.last = unix_now();
        host.about = about.clone();
        host.features = features.to_vec();
        host.add_route(address);
        if let Some(s) = host.stats_mut(address) {
            s.connected(0, 0);
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)
    }

    /// Notes how a route to a known host went: a session that connected over
    /// it with the round trip and bitrate it saw, or a dial that failed.
    /// Inputs: `address`, empty for the network; `outcome`, None for a
    /// failed dial, else the round trip and kbit/s (0: none seen).
    /// Side effects: rewrites the known hosts.
    pub fn note_route(
        &self,
        device_id: &str,
        address: &str,
        outcome: Option<(u32, u32)>,
    ) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        let Some(stats) = all.get_mut(&target_id).and_then(|h| h.stats_mut(address)) else {
            return Ok(());
        };
        match outcome {
            Some((rtt, kbps)) => stats.connected(rtt, kbps),
            None => stats.failed(),
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)
    }

    /// Notes how an EasyTier MyGo Assistant route to a known host went: a
    /// session that connected over it with the round trip and bitrate it saw,
    /// or a dial that failed.
    /// Side effects: rewrites the known hosts.
    pub fn note_assistant_route(
        &self,
        device_id: &str,
        outcome: Option<(u32, u32)>,
    ) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        let Some(host) = all.get_mut(&target_id) else {
            return Ok(());
        };
        match outcome {
            Some((rtt, kbps)) => host.assistant.connected(rtt, kbps),
            None => host.assistant.failed(),
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)
    }

    /// Changes a known host's routes: adds an address, removes one, or
    /// chooses the route (empty: Auto; `assistant`; `kyokai`; legacy `network`;
    /// or an address it keeps).
    /// Inputs: addresses already checked by the caller (`net::split_address`).
    /// Side effects: rewrites the known hosts.
    pub fn set_routes(
        &self,
        device_id: &str,
        add: Option<&str>,
        remove: Option<&str>,
        prefer: Option<&str>,
    ) -> Result<KnownHost, String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        let host = all.get_mut(&target_id).ok_or("not a known host")?;
        if let Some(a) = add {
            host.add_manual_route(a);
        }
        if let Some(a) = remove {
            let norm = crate::net::normalize_address(a).ok();
            host.routes.retain(|r| {
                r.address != a
                    && !norm
                        .as_deref()
                        .is_some_and(|n| route_matches(&r.address, n))
            });
            if host.prefer == a
                || norm
                    .as_deref()
                    .is_some_and(|n| route_matches(&host.prefer, n))
            {
                host.prefer.clear();
            }
        }
        if let Some(p) = prefer {
            if p.is_empty() || p == PREFER_NETWORK || p == PREFER_ASSISTANT || p == PREFER_KYOKAI {
                host.prefer = p.to_owned();
            } else {
                let norm = crate::net::normalize_address(p).ok();
                let matched = host
                    .routes
                    .iter()
                    .find(|r| {
                        r.address == p
                            || norm
                                .as_deref()
                                .is_some_and(|n| route_matches(&r.address, n))
                    })
                    .map(|r| r.address.clone())
                    .ok_or("not one of its routes")?;
                host.prefer = matched;
            }
        }
        let host = host.clone();
        self.store_history(KNOWN_HOSTS_NAME, &all)?;
        Ok(host)
    }

    /// A host this device connected to (controller side), resolving either its
    /// canonical 16-hex `NodeID` or its legacy 9-digit alias.
    pub fn known(&self, device_id: &str) -> Option<KnownHost> {
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        all.remove(&target_id)
    }

    /// Notes what a known host announced (a status watch), leaving when it
    /// was last connected to as it was.
    pub fn note_features(&self, device_id: &str, features: &[String]) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        match all.get_mut(&target_id) {
            Some(h) if h.features != features => h.features = features.to_vec(),
            _ => return Ok(()),
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)
    }

    /// The hosts connected to most recently, newest first (controller side).
    pub fn recent(&self) -> Vec<(String, KnownHost)> {
        let mut all: Vec<_> = self.known_hosts().into_iter().collect();
        all.sort_by_key(|(_, h)| std::cmp::Reverse(h.last));
        all.truncate(MAX_RECENT);
        all
    }

    /// Forgets a pinned host key, so the next session pins anew.
    pub fn forget_host(&self, device_id: &str) -> Result<(), String> {
        let _editing = self.edit()?;
        let mut all = self.known_hosts();
        let target_id = resolve_in(&all, device_id);
        let removed = all.remove(&target_id).ok_or("not a known host")?;
        if let Ok(mut p) = self.promoted.lock() {
            if let Some(leg) = &removed.legacy_id {
                p.remove(leg);
            }
            p.retain(|_, v| v != &target_id);
        }
        self.store_history(KNOWN_HOSTS_NAME, &all)
    }

    fn known_hosts(&self) -> BTreeMap<String, KnownHost> {
        let mut all: BTreeMap<String, KnownHost> = self
            .history(KNOWN_HOSTS_NAME)
            .and_then(|t| serde_json::from_str(&t).ok())
            .unwrap_or_default();
        for h in all.values_mut() {
            h.migrate();
        }
        all
    }

    fn store<T: Serialize>(&self, name: &str, value: &T) -> Result<(), String> {
        let text =
            zeroize::Zeroizing::new(serde_json::to_string(value).map_err(|e| e.to_string())?);
        self.secrets.set(name, &text)
    }
}

fn resolve_in(all: &BTreeMap<String, KnownHost>, device_id: &str) -> String {
    if all.contains_key(device_id) {
        return device_id.to_owned();
    }
    if let Some((canonical, _)) = all
        .iter()
        .find(|(_, h)| h.legacy_id.as_deref() == Some(device_id))
    {
        return canonical.clone();
    }
    device_id.to_owned()
}

/// Merges a promoted legacy `KnownHost` record into an existing unified record
/// for the exact same host key without dropping saved routes or PQ pins.
fn merge_known_host(dst: &mut KnownHost, src: KnownHost) {
    dst.last = dst.last.max(src.last);
    if dst.pq_key.is_none() {
        dst.pq_key = src.pq_key;
    }
    if dst.legacy_id.is_none() {
        dst.legacy_id = src.legacy_id;
    }
    if dst.prefer.is_empty() {
        dst.prefer = src.prefer;
    }
    if dst.features.is_empty() {
        dst.features = src.features;
    }
    if dst.network.last_ok == 0 && src.network.last_ok > 0 {
        dst.network = src.network;
    }
    if dst.assistant.last_ok == 0 && src.assistant.last_ok > 0 {
        dst.assistant = src.assistant;
    }
    for r in src.routes {
        if dst.routes.iter().any(|e| e.address == r.address) {
            continue;
        }
        let count = dst
            .routes
            .iter()
            .filter(|e| e.is_auto() == r.is_auto())
            .count();
        let limit = if r.is_auto() {
            MAX_AUTO_ROUTES
        } else {
            MAX_ROUTES
        };
        if count < limit {
            dst.routes.push(r);
        }
    }
}

fn unix_now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn access() -> Access {
        Access::load(Arc::new(Secrets::memory())).unwrap()
    }

    /// Changes to the history at the same moment all land; regression: a
    /// session noting how its route went dropped the route the person
    /// added meanwhile.
    #[test]
    fn concurrent_history_changes_all_land() {
        let a = access();
        a.pin_host("123456789", "k", &About::default(), "", &[], None, None)
            .unwrap();
        std::thread::scope(|s| {
            for i in 0..8 {
                let a = &a;
                s.spawn(move || {
                    a.set_routes("123456789", Some(&format!("10.0.0.{i}")), None, None)
                        .unwrap();
                    a.note_route("123456789", "", Some((1, 1))).unwrap();
                });
            }
        });
        assert_eq!(a.known("123456789").unwrap().routes.len(), 8);
    }

    /// A host kept before 0.5.0 with one address keeps it as a route; a
    /// connection over the network no longer clears the addresses
    /// (regression: connecting by Device ID wiped the address), and one by
    /// a new address adds it.
    #[test]
    fn known_hosts_keep_every_route() {
        let a = access();
        let old = r#"{"123456789":{"key":"k","last":5,"address":"10.0.0.5"}}"#;
        a.store_history(
            KNOWN_HOSTS_NAME,
            &serde_json::from_str::<Value>(old).unwrap(),
        )
        .unwrap();
        let h = a.known("123456789").unwrap();
        assert_eq!(h.routes.len(), 1);
        assert_eq!(h.routes[0].address, "10.0.0.5");
        assert_eq!(h.prefer, "");
        let about = About::default();
        a.pin_host("123456789", "k", &about, "", &[], None, None)
            .unwrap();
        a.pin_host(
            "123456789",
            "k",
            &about,
            "host.example:4000",
            &[],
            None,
            None,
        )
        .unwrap();
        a.pin_host("123456789", "k", &about, "10.0.0.5", &[], None, None)
            .unwrap();
        let h = a.known("123456789").unwrap();
        let addresses: Vec<_> = h.routes.iter().map(|r| r.address.as_str()).collect();
        assert_eq!(addresses, ["10.0.0.5", "host.example:4000"]);
        // Written back without the old field.
        assert!(
            !a.history(KNOWN_HOSTS_NAME)
                .unwrap()
                .contains("\"address\":\"10.0.0.5\",\"routes\"")
        );
        // Choosing: Auto, assistant, kyokai, legacy network, a kept address; nothing else.
        assert_eq!(
            a.set_routes("123456789", None, None, Some(PREFER_ASSISTANT))
                .unwrap()
                .prefer,
            PREFER_ASSISTANT
        );
        assert_eq!(
            a.set_routes("123456789", None, None, Some(PREFER_KYOKAI))
                .unwrap()
                .prefer,
            PREFER_KYOKAI
        );
        assert_eq!(
            a.set_routes("123456789", None, None, Some(PREFER_NETWORK))
                .unwrap()
                .prefer,
            PREFER_NETWORK
        );
        assert_eq!(
            a.set_routes("123456789", None, None, Some(""))
                .unwrap()
                .prefer,
            ""
        );
        assert!(
            a.set_routes("123456789", None, None, Some("tailscale"))
                .is_err()
        );
        assert!(
            a.set_routes("123456789", None, None, Some("10.0.0.9"))
                .is_err()
        );
        // Assistant route stats are tracked independently from Kyokai Network.
        a.note_assistant_route("123456789", None).unwrap();
        assert_eq!(a.known("123456789").unwrap().assistant.fails, 1);
        assert_eq!(a.known("123456789").unwrap().network.fails, 0);
        a.note_assistant_route("123456789", Some((12, 24_000)))
            .unwrap();
        let h_asst = a.known("123456789").unwrap();
        assert_eq!(
            (
                h_asst.assistant.fails,
                h_asst.assistant.rtt_ms,
                h_asst.assistant.kbps
            ),
            (0, 12, 24_000)
        );
        assert_eq!(h_asst.network.kbps, 0);
        let h = a
            .set_routes("123456789", None, None, Some("10.0.0.5"))
            .unwrap();
        assert_eq!(h.prefer, "10.0.0.5");
        // Removing the chosen address goes back to Auto.
        let h = a
            .set_routes("123456789", None, Some("10.0.0.5"), None)
            .unwrap();
        assert_eq!(h.prefer, "");
        assert_eq!(h.routes.len(), 1);
        // How routes went: a failure counts, a session resets it.
        a.note_route("123456789", "host.example:4000", None)
            .unwrap();
        a.note_route("123456789", "", Some((40, 9_000))).unwrap();
        let h = a.known("123456789").unwrap();
        assert_eq!(h.routes[0].stats.fails, 1);
        assert_eq!((h.network.rtt_ms, h.network.kbps), (40, 9_000));
        a.note_route("123456789", "", Some((80, 0))).unwrap();
        assert_eq!(a.known("123456789").unwrap().network.rtt_ms, 50);
    }

    /// A host keeps at most MAX_ROUTES addresses: the one used longest ago
    /// gives way, never the chosen one.
    #[test]
    fn routes_have_a_limit() {
        let mut h: KnownHost = serde_json::from_str(r#"{"key":"k","last":1}"#).unwrap();
        for i in 0..MAX_ROUTES {
            assert!(h.add_route(&format!("10.0.0.{i}")));
            h.routes[i].stats.last_ok = 100 + i as u64;
        }
        h.prefer = "10.0.0.0".into();
        assert!(!h.add_route("10.0.0.3"), "kept already");
        assert!(h.add_route("10.0.1.1"));
        assert_eq!(h.routes.len(), MAX_ROUTES);
        assert!(
            h.routes.iter().any(|r| r.address == "10.0.0.0"),
            "the chosen one stays"
        );
        assert!(
            !h.routes.iter().any(|r| r.address == "10.0.0.1"),
            "the oldest other goes"
        );
    }

    #[test]
    fn an_address_is_blocked_after_five_failures_and_pinned_keys_skip_the_backoff() {
        let a = access();
        let at = |network, ip: &str| Source {
            network,
            ip: ip.parse().unwrap(),
        };
        let ip = at(7, "10.126.126.9");
        for _ in 0..FAILS_PER_ADDRESS - 1 {
            a.failed(ip, "key-attacker");
        }
        assert!(a.admit(ip, "key-attacker", false).is_ok());
        a.failed(ip, "key-attacker");
        assert_eq!(
            a.admit(ip, "key-attacker", false),
            Err(Refusal::RateLimited)
        );
        assert_eq!(
            a.admit(ip, "key-other", true),
            Err(Refusal::RateLimited),
            "the address block holds for everyone on a distinct address"
        );
        // The same address in another network, or by address, is another
        // device: its guesses are its own.
        assert!(a.admit(at(8, "10.126.126.9"), "key-new", false).is_ok());
        assert!(a.admit(at(0, "10.126.126.9"), "key-new", false).is_ok());
        for i in 0..=GLOBAL_FAILS {
            a.failed(
                Source {
                    network: 7,
                    ip: IpAddr::from([10, 0, 1, (i % 250) as u8]),
                },
                "",
            );
        }
        let other = at(7, "10.126.126.77");
        assert_eq!(a.admit(other, "key-new", false), Err(Refusal::RateLimited));
        assert!(
            a.admit(other, "key-trusted", true).is_ok(),
            "pinned keys are exempt from the global backoff"
        );
    }

    #[test]
    fn shared_loopback_blocks_unpinned_peers_while_sparing_unrelated_pinned_keys() {
        let a = access();
        let lo = Source {
            network: u64::MAX,
            ip: IpAddr::from([127, 0, 0, 1]),
        };
        for _ in 0..FAILS_PER_ADDRESS {
            a.failed(lo, "key-attacker");
        }
        // Unpinned peers arriving via official-core loopback are blocked.
        assert_eq!(
            a.admit(lo, "key-attacker", false),
            Err(Refusal::RateLimited)
        );
        assert_eq!(a.admit(lo, "key-rotated", false), Err(Refusal::RateLimited));
        // An unrelated pinned device sharing loopback is still admitted.
        assert!(a.admit(lo, "key-pinned", true).is_ok());
        // If that pinned device itself fails five times, its own key is blocked.
        for _ in 0..FAILS_PER_ADDRESS {
            a.failed(lo, "key-pinned");
        }
        assert_eq!(a.admit(lo, "key-pinned", true), Err(Refusal::RateLimited));
    }

    #[test]
    fn confirmations_grant_only_what_was_asked_and_flag_new_keys() {
        let a = access();
        a.trust(
            "key-A",
            "100000002",
            None,
            &[Permission::ViewScreen],
            &About::default(),
            None,
        )
        .unwrap();
        let (id, mut rx) = a
            .ask(
                "key-B",
                "100000002",
                None,
                vec![Permission::ViewScreen, Permission::ControlInput],
                &About::default(),
                false,
                Some("laptop"),
                Some(crate::tunnel::Service::Ssh),
            )
            .unwrap();
        // While a controller waits for the host user, nobody's input reaches
        // Kyokai's windows.
        assert!(a.asking());
        let open = a.pending();
        assert_eq!(open[0]["new_key"], true);
        assert_eq!(open[0]["known"], false);
        assert_eq!(open[0]["password"], false);
        assert_eq!(open[0]["key"], "laptop", "the key it proved, by name");
        assert_eq!(open[0]["service"], "ssh");
        assert_eq!(
            a.ask(
                "key-B",
                "100000002",
                None,
                vec![],
                &About::default(),
                true,
                None,
                None
            )
            .err(),
            Some(Refusal::Busy)
        );
        a.decide(id, Some(vec![Permission::ControlInput, Permission::UseSsh]))
            .unwrap();
        assert_eq!(rx.try_recv().unwrap(), Some(vec![Permission::ControlInput]));
        assert!(a.decide(id, None).is_err(), "answered once");
        assert!(!a.asking(), "answered");
    }

    #[test]
    fn a_password_admits_within_its_grants_and_never_a_key_claiming_a_trusted_id() {
        use Permission::*;
        let a = access();
        type Case = (&'static str, &'static str, &'static [Permission], bool);
        let cases: &[Case] = &[
            (
                "key-A",
                "100000002",
                &[ViewScreen, ControlInput, Clipboard, Files],
                true,
            ),
            ("key-A", "100000002", &[ViewScreen, UseSsh], false),
            ("key-A", "100000002", &[], true),
        ];
        for (key, id, want, expected) in cases {
            assert_eq!(
                a.admits_by_password(key, id, None, want),
                *expected,
                "{want:?}"
            );
        }
        a.trust(
            "key-A",
            "100000002",
            None,
            &[ViewScreen],
            &About::default(),
            None,
        )
        .unwrap();
        assert!(a.admits_by_password("key-A", "100000002", None, &[ViewScreen]));
        assert!(
            !a.admits_by_password("key-B", "100000002", None, &[ViewScreen]),
            "a new key claiming a trusted Device ID always asks"
        );
        // Sound is granted by a correct password unless the host's user
        // takes it out, and is its own permission.
        assert!(a.password_grants().contains(&HearSound));
        assert!(a.admits_by_password("key-A", "100000002", None, &[ViewScreen, HearSound]));
        assert_eq!(serde_json::to_value(HearSound).unwrap(), "hear-sound");
        a.set_password_grants(vec![UseSsh, ViewScreen, ViewScreen])
            .unwrap();
        assert_eq!(a.password_grants(), vec![ViewScreen, UseSsh]);
        assert!(!a.admits_by_password("key-A", "100000002", None, &[ControlInput]));
        a.set_password_grants(Vec::new()).unwrap();
        assert!(
            a.admits_by_password("key-A", "100000002", None, &[]),
            "an empty set still admits a login that asks for nothing"
        );
        assert!(!a.admits_by_password("key-A", "100000002", None, &[ViewScreen]));
    }

    #[test]
    fn legacy_ai_permissions_in_store_are_filtered_cleanly() {
        use Permission::*;
        let a = access();
        a.secrets
            .set(
                PASSWORD_GRANTS_NAME,
                r#"["view-screen","run-ai-task","approve-ai-action","use-ssh"]"#,
            )
            .unwrap();
        assert_eq!(a.password_grants(), vec![ViewScreen, UseSsh]);
        a.secrets
            .set(
                TRUSTED_NAME,
                r#"{"key-1":{"device_id":"100000009","first":1,"last":2,"granted":["view-screen","run-ai-task","approve-ai-action","clipboard"]}}"#,
            )
            .unwrap();
        let trusted = a.trusted();
        assert_eq!(
            trusted["key-1"].granted,
            vec![ViewScreen, Clipboard],
            "legacy AI permissions are ignored while known permissions stay intact"
        );
    }

    #[test]
    fn resume_tokens_are_single_use_and_bound_to_their_key_kind_and_pq() {
        let a = access();
        let t = a
            .issue_resume(
                "key-A",
                Some("pq-A"),
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        assert_eq!(
            a.take_resume(&t, "key-B", Some("pq-A"), ResumeKind::Desktop),
            None,
            "another key"
        );
        // Cross-kind and PQ-downgrade attempts are refused (and consume the token).
        let t_kind = a
            .issue_resume(
                "key-A",
                Some("pq-A"),
                ResumeKind::Tunnel(crate::tunnel::Service::Ssh),
                &[Permission::UseSsh],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        assert_eq!(
            a.take_resume(&t_kind, "key-A", Some("pq-A"), ResumeKind::Desktop),
            None,
            "tunnel token cannot resume desktop"
        );
        let t_svc = a
            .issue_resume(
                "key-A",
                Some("pq-A"),
                ResumeKind::Tunnel(crate::tunnel::Service::Ssh),
                &[Permission::UseSsh],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        assert_eq!(
            a.take_resume(
                &t_svc,
                "key-A",
                Some("pq-A"),
                ResumeKind::Tunnel(crate::tunnel::Service::Vnc)
            ),
            None,
            "ssh tunnel token cannot resume vnc tunnel"
        );
        let t_pq = a
            .issue_resume(
                "key-A",
                Some("pq-A"),
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        assert_eq!(
            a.take_resume(&t_pq, "key-A", None, ResumeKind::Desktop),
            None,
            "PQ-authenticated token cannot downgrade to classical on resume"
        );

        let t = a
            .issue_resume(
                "key-A",
                Some("pq-A"),
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        // The token names the session it resumes, which the new one ends.
        assert_eq!(
            a.take_resume(&t, "key-A", Some("pq-A"), ResumeKind::Desktop),
            Some((vec![Permission::ViewScreen], 7, GrantOrigin::Confirmation))
        );
        assert_eq!(
            a.take_resume(&t, "key-A", Some("pq-A"), ResumeKind::Desktop),
            None,
            "used once"
        );
    }

    #[test]
    fn revoking_credentials_or_tightening_grants_invalidates_auto_grant_resumes() {
        let a = access();
        let temp_g = a.temp_password_gen();
        let perm_g = a.perm_password_gen();
        let t_temp = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen, Permission::Files],
                GrantOrigin::TempPassword(temp_g),
                1,
            )
            .unwrap();
        let t_perm = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen, Permission::Files],
                GrantOrigin::PermPassword(perm_g),
                2,
            )
            .unwrap();
        let t_conf = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen, Permission::Files],
                GrantOrigin::Confirmation,
                3,
            )
            .unwrap();
        // Regenerating temporary password invalidates temporary-password resume,
        // leaving permanent-password and manually-confirmed resumes intact.
        a.note_temp_password_changed();
        assert!(
            a.take_resume(&t_temp, "key-A", None, ResumeKind::Desktop)
                .is_none()
        );

        // Removing `files` from password_grants invalidates the permanent-password
        // resume that carried `files`, while keeping manually confirmed sessions.
        a.set_password_grants(vec![Permission::ViewScreen]).unwrap();
        assert!(
            a.take_resume(&t_perm, "key-A", None, ResumeKind::Desktop)
                .is_none()
        );
        assert!(
            a.take_resume(&t_conf, "key-A", None, ResumeKind::Desktop)
                .is_some()
        );

        // Turning off Connect without asking invalidates authorized-key resume.
        let added = crate::keys::add_login(
            a.secrets(),
            "k",
            &base64::Engine::encode(&base64::engine::general_purpose::STANDARD, [0x22u8; 32]),
            Some(crate::keys::KeyType::MlDsa65),
        )
        .unwrap();
        let auth = crate::keys::add_authorized(a.secrets(), "k", added["public"].as_str().unwrap())
            .unwrap();
        let t_key = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::AuthorizedKey(auth.id.clone()),
                4,
            )
            .unwrap();
        crate::keys::set_authorized(a.secrets(), &auth.id, true).unwrap();
        a.prune_invalid_resumes();
        assert!(
            a.take_resume(&t_key, "key-A", None, ResumeKind::Desktop)
                .is_none()
        );
    }

    /// Regression: a token expired two minutes after it was issued, so a
    /// session connected for longer could never resume, and a session the
    /// host's user ended could still be resumed.
    #[test]
    fn resume_tokens_count_from_the_drop_and_die_with_a_host_side_end() {
        let a = access();
        let t = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        // However long connected: no expiry while the session lives.
        assert_eq!(a.resumes.lock().unwrap()[&t].until, None);
        a.resume_dropped(7);
        let until = a.resumes.lock().unwrap()[&t].until.unwrap();
        assert!(until > Instant::now() + RESUME_WINDOW - Duration::from_secs(5));
        assert_eq!(
            a.take_resume(&t, "key-A", None, ResumeKind::Desktop),
            Some((vec![Permission::ViewScreen], 7, GrantOrigin::Confirmation))
        );
        // Ended by the host: its tokens go, others stay.
        let t7 = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                7,
            )
            .unwrap();
        let t8 = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                8,
            )
            .unwrap();
        a.drop_resumes(7);
        assert_eq!(a.take_resume(&t7, "key-A", None, ResumeKind::Desktop), None);
        assert!(
            a.take_resume(&t8, "key-A", None, ResumeKind::Desktop)
                .is_some()
        );
        // Dropped, and the window passed.
        let t9 = a
            .issue_resume(
                "key-A",
                None,
                ResumeKind::Desktop,
                &[Permission::ViewScreen],
                GrantOrigin::Confirmation,
                9,
            )
            .unwrap();
        a.resume_dropped(9);
        if let Ok(mut r) = a.resumes.lock() {
            r.get_mut(&t9).unwrap().until = Some(Instant::now());
        }
        assert_eq!(a.take_resume(&t9, "key-A", None, ResumeKind::Desktop), None);
    }

    /// Regression: with the block table full, the block that ran out
    /// soonest was evicted for a new one, so an attacker cycling more than
    /// MAX_SOURCES sources cleared its own first block.
    #[test]
    fn a_full_block_table_keeps_its_blocks() {
        let a = access();
        let source = |i: u64| Source {
            network: i,
            ip: IpAddr::from([10, 0, 0, 3]),
        };
        for i in 0..=MAX_SOURCES as u64 {
            for _ in 0..FAILS_PER_ADDRESS {
                a.failed(source(i), "");
            }
        }
        assert_eq!(a.limits.lock().unwrap().blocked.len(), MAX_SOURCES);
        assert_eq!(a.admit(source(0), "", true), Err(Refusal::RateLimited));
        // The source past the table is not blocked of its own, but its
        // failures stay and unpinned controllers wait.
        let last = source(MAX_SOURCES as u64);
        assert!(!a.limits.lock().unwrap().blocked.contains_key(&last));
        assert_eq!(a.admit(last, "", false), Err(Refusal::RateLimited));
    }

    /// Regression: the per-address tables kept every source that ever
    /// failed, so guesses from ever new addresses grew them without end.
    #[test]
    fn the_login_limits_stay_bounded() {
        let a = access();
        for i in 0..(MAX_SOURCES * 2) as u64 {
            a.failed(
                Source {
                    network: i,
                    ip: IpAddr::from([10, 0, 0, 1]),
                },
                &format!("key-{i}"),
            );
        }
        {
            let l = a.limits.lock().unwrap();
            assert!(l.fails.len() <= MAX_SOURCES, "{}", l.fails.len());
            assert!(l.blocked.len() <= MAX_SOURCES);
            assert!(l.key_fails.len() <= MAX_SOURCES);
            assert!(l.key_blocked.len() <= MAX_SOURCES);
        }
        // Expired entries go at the next failure.
        let old = Source {
            network: 1,
            ip: IpAddr::from([10, 0, 0, 2]),
        };
        // (A test machine up for less than FAIL_WINDOW has no such past.)
        let Some(long_ago) = Instant::now().checked_sub(FAIL_WINDOW + Duration::from_secs(1))
        else {
            return;
        };
        {
            let mut l = a.limits.lock().unwrap();
            l.fails.clear();
            l.fails.insert(old, VecDeque::from([long_ago]));
            l.blocked.insert(old, long_ago);
        }
        a.failed(
            Source {
                network: 2,
                ip: IpAddr::from([10, 0, 0, 3]),
            },
            "",
        );
        let l = a.limits.lock().unwrap();
        assert!(!l.fails.contains_key(&old) && !l.blocked.contains_key(&old));
    }

    /// Forgetting what is saved for a host forgets its password and its
    /// saved entry together; other hosts keep theirs.
    #[test]
    fn forgetting_a_host_forgets_everything_saved_for_it() {
        let a = access();
        for id in ["100000002", "100000003"] {
            a.save_password(id, "long-lived-pw").unwrap();
            a.remember_key(id, Some("0123456789abcdef")).unwrap();
        }
        a.forget_saved("100000002").unwrap();
        assert!(a.saved_password("100000002").is_none());
        assert_eq!(a.saved("100000002").key, None);
        assert!(a.saved_password("100000003").is_some());
        assert!(a.saved("100000003").key.is_some());
        // An entry left empty is not kept at all.
        a.remember_key("100000003", None).unwrap();
        assert!(a.secrets().get("saved.100000003").is_none());
    }

    /// A service's saved sign-in is replaced as a whole, except that a
    /// password or a server key left out stays and an empty password goes.
    #[test]
    fn saved_service_sign_ins_keep_what_is_left_out() {
        use crate::tunnel::Service;
        let a = access();
        let id = "100000002";
        let pw = |p: &str| Some(zeroize::Zeroizing::new(p.to_owned()));
        let creds = |user: &str, password, host_key: &str| Credentials {
            user: user.into(),
            password,
            host_key: host_key.into(),
            ..Credentials::default()
        };
        a.save_credentials(id, Service::Ssh, creds("me", pw("hunter2"), ""))
            .unwrap();
        // The server's key pinned later keeps the password.
        a.save_credentials(id, Service::Ssh, creds("me", None, "ssh-ed25519 AAAA"))
            .unwrap();
        let ssh = a.saved(id).ssh.unwrap();
        assert_eq!(ssh.password.as_deref().map(String::as_str), Some("hunter2"));
        assert_eq!(ssh.host_key, "ssh-ed25519 AAAA");
        // An empty password removes it; the server key stays.
        a.save_credentials(id, Service::Ssh, creds("root", pw(""), ""))
            .unwrap();
        let ssh = a.saved(id).ssh.unwrap();
        assert!(ssh.password.is_none());
        assert_eq!(
            (ssh.user.as_str(), ssh.host_key.as_str()),
            ("root", "ssh-ed25519 AAAA")
        );
        // A remembered method is kept as given, and replaced with the rest.
        let with = |method: &str| Credentials {
            method: method.into(),
            ..creds("root", None, "")
        };
        a.save_credentials(id, Service::Ssh, with("key")).unwrap();
        assert_eq!(a.saved(id).ssh.unwrap().method, "key");
        a.save_credentials(id, Service::Ssh, with("")).unwrap();
        assert_eq!(
            a.saved(id).ssh.unwrap().method,
            "",
            "Remember off forgets it"
        );
        assert!(
            a.save_credentials(id, Service::Ssh, with("telnet"))
                .is_err()
        );
        a.save_credentials(id, Service::Vnc, creds("", pw("vnc-pw"), ""))
            .unwrap();
        a.forget_credentials(id, "ssh").unwrap();
        assert!(a.saved(id).ssh.is_none() && a.saved(id).vnc.is_some());
        assert!(a.forget_credentials(id, "ftp").is_err());
        a.forget_credentials(id, "vnc").unwrap();
        assert!(a.secrets().get("saved.100000002").is_none(), "nothing left");
        // The Kyokai password goes alone; the saved sign-ins stay.
        a.save_password(id, "kyokai-pw").unwrap();
        a.save_credentials(id, Service::Vnc, creds("", pw("vnc-pw"), ""))
            .unwrap();
        a.forget_credentials(id, "password").unwrap();
        assert!(a.saved_password(id).is_none() && a.saved(id).vnc.is_some());
    }

    /// Each password is chosen on its own, neither included.
    #[test]
    fn each_password_is_accepted_on_its_own() {
        use PasswordMode as M;
        for (mode, temporary, permanent) in [
            (M::Temporary, true, false),
            (M::Permanent, false, true),
            (M::Both, true, true),
            (M::None, false, false),
        ] {
            assert_eq!(mode.accepts(Slot::Temporary), temporary, "{mode:?}");
            assert_eq!(mode.accepts(Slot::Permanent), permanent, "{mode:?}");
        }
        assert_eq!(serde_json::to_value(M::None).unwrap(), json!("none"));
    }

    /// Password grants an older version stored get the new permissions'
    /// defaults once — `see-status` on, the services off — and what the
    /// host's user chooses afterwards stays.
    #[test]
    fn new_permissions_roll_into_stored_grants() {
        use Permission::*;
        let secrets = Arc::new(Secrets::memory());
        // As 0.4.0 stored them, files turned off by the host's user.
        secrets
            .set(
                PASSWORD_GRANTS_NAME,
                r#"["view-screen","control-input","clipboard","hear-sound"]"#,
            )
            .unwrap();
        let a = Access::load(secrets.clone()).unwrap();
        assert_eq!(
            a.password_grants(),
            vec![ViewScreen, ControlInput, Clipboard, HearSound, SeeStatus]
        );
        a.set_password_grants(vec![ViewScreen]).unwrap();
        let again = Access::load(secrets).unwrap();
        assert_eq!(
            again.password_grants(),
            vec![ViewScreen],
            "the choice stays"
        );
        let fresh = access().password_grants();
        assert!(fresh.contains(&SeeStatus));
        assert!(!fresh.iter().any(|p| matches!(p, UseSsh | UseRdp | UseVnc)));
    }

    #[test]
    fn pinned_hosts_persist_and_can_be_forgotten() {
        let a = access();
        assert_eq!(a.known_host("100000002"), None);
        a.pin_host(
            "100000002",
            "key-H",
            &About::default(),
            "",
            &[],
            Some("pq-H"),
            None,
        )
        .unwrap();
        assert_eq!(a.known_host("100000002").as_deref(), Some("key-H"));
        assert_eq!(
            a.known("100000002").and_then(|h| h.pq_key).as_deref(),
            Some("pq-H")
        );
        a.forget_host("100000002").unwrap();
        assert_eq!(a.known_host("100000002"), None);
        assert!(!a.require_pq());
        a.set_require_pq(true).unwrap();
        assert!(a.require_pq());
        a.set_require_pq(false).unwrap();
        assert!(!a.require_pq());
    }

    /// Connections by address are accepted only while on, and only from
    /// the listed ranges; on desktop `ByAddress::default().on` is true (bounded
    /// by `DEFAULT_BY_ADDRESS_RANGES`), while on Android it defaults to false.
    #[test]
    fn by_address_admits_listed_ranges() {
        let on = ByAddress {
            on: true,
            ..ByAddress::default()
        };
        for (ip, ok) in [
            ("192.168.1.20", true),
            ("10.1.2.3", true),
            ("172.31.255.1", true),
            ("172.32.0.1", false),
            ("100.101.102.103", true),
            ("100.128.0.1", false),
            ("8.8.8.8", false),
            ("127.0.0.1", false),
            ("::ffff:192.168.1.20", true),
            ("fe80::1", true),
            ("fd7a:115c:a1e0::1", true),
            ("2001:db8::1", false),
        ] {
            let ip: IpAddr = ip.parse().unwrap();
            assert_eq!(on.admits(ip), ok, "{ip}");
        }
        let default = ByAddress::default();
        assert_eq!(default.on, cfg!(not(target_os = "android")));
        assert_eq!(
            default.admits("192.168.1.20".parse().unwrap()),
            cfg!(not(target_os = "android"))
        );
        assert!(!default.admits("8.8.8.8".parse().unwrap()));
        let off = ByAddress {
            on: false,
            ..ByAddress::default()
        };
        assert!(!off.admits("192.168.1.20".parse().unwrap()));
        let one = ByAddress {
            on: true,
            ranges: vec!["127.0.0.1".into(), "0.0.0.0/0".into()],
            announced: String::new(),
        };
        assert!(one.admits("127.0.0.1".parse().unwrap()));
        assert!(one.admits("8.8.8.8".parse().unwrap()));
        for (range, ok) in [
            ("192.168.0.0/16", true),
            ("::/0", true),
            ("192.168.0.0/33", false),
            ("192.168.0/16", false),
            ("example.org", false),
            ("", false),
        ] {
            let by = ByAddress {
                on: true,
                ranges: vec![range.into()],
                announced: String::new(),
            };
            assert_eq!(by.check().is_ok(), ok, "{range:?}");
        }
    }

    /// Advertised direct endpoints obey `by_address.on`, `serve`,
    /// `by_address.ranges`, the 12-entry cap, and filter loopback, Fake-IPs,
    /// EasyTier sentinels, and bare overlay zone suffixes; `sync_auto_routes`
    /// updates only `"auto"` routes without touching `"manual"` routes or
    /// losing unchanged route stats.
    #[test]
    fn advertised_endpoints_and_auto_route_sync_behave_safely() {
        let a = access();
        a.set_local_direct_endpoints(vec![
            "192.168.1.20:47310".into(),
            "127.0.0.1:47310".into(),
            "198.18.0.5:47310".into(),
            "100.100.100.1:47310".into(),
            "100.100.100.2:47310".into(),
            "100.100.100.53:47310".into(),
            "169.254.1.2:47310".into(),
            "[fd4d:7947:6f00::1]:47310".into(),
            "et.net".into(),
            "tail12345.ts.net".into(),
            "mygo.internal".into(),
            "workstation.local:47310".into(),
            "workstation.tail12345.ts.net:47310".into(),
            "workstation.et.net".into(),
            "workstation.home.mygo.internal".into(),
            "8.8.8.8:47310".into(),
        ]);
        a.set_by_address(ByAddress {
            on: true,
            ranges: DEFAULT_BY_ADDRESS_RANGES.map(String::from).to_vec(),
            announced: "https://ddns.example.com:54321/kyokai".into(),
        })
        .unwrap();
        assert_eq!(a.by_address().announced, "ddns.example.com:54321");

        let adv = a.advertised_direct_endpoints();
        assert_eq!(
            adv,
            vec![
                "192.168.1.20",
                "workstation.local",
                "workstation.tail12345.ts.net",
                "workstation.et.net",
                "workstation.home.mygo.internal",
                "ddns.example.com:54321",
            ]
        );

        // When host serves nobody or by_address is off, advertise [] so
        // controllers clear stale auto-shared addresses.
        a.set_serve(Serve::None);
        assert!(a.advertised_direct_endpoints().is_empty());
        a.set_serve(Serve::All);
        a.set_by_address(ByAddress {
            on: false,
            ranges: DEFAULT_BY_ADDRESS_RANGES.map(String::from).to_vec(),
            announced: "ddns.example.com:54321".into(),
        })
        .unwrap();
        assert!(a.advertised_direct_endpoints().is_empty());

        // Reject forbidden or bare announced addresses.
        for bad in [
            "127.0.0.1",
            "198.18.0.1",
            "100.100.100.2",
            "et.net",
            "tail12345.ts.net",
            "mygo.internal",
            "ftp://example.com",
        ] {
            assert!(
                a.set_by_address(ByAddress {
                    on: true,
                    ranges: DEFAULT_BY_ADDRESS_RANGES.map(String::from).to_vec(),
                    announced: bad.into(),
                })
                .is_err(),
                "expected {bad:?} to be rejected"
            );
        }

        // Controller side: manual routes survive, auto routes preserve stats,
        // self non-loopback IPs and invalid entries are filtered out, and empty
        // peer list clears only auto routes.
        let mut host: KnownHost = serde_json::from_str(r#"{"key":"k","last":1}"#).unwrap();
        assert!(host.add_manual_route("10.0.0.5"));
        let local_ips: HashSet<IpAddr> = ["192.168.1.99".parse().unwrap()].into_iter().collect();
        let peer_eps: Vec<String> = vec![
            "10.0.0.5:47310".into(),   // already manual -> never duplicated
            "192.168.1.99".into(),     // controller's own IP -> discarded
            "127.0.0.1".into(),        // loopback -> discarded
            "198.18.0.9".into(),       // Fake-IP -> discarded
            "100.100.100.2".into(),    // sentinel -> discarded
            "tail12345.ts.net".into(), // bare zone -> discarded
            "https://192.168.1.20:47310/foo".into(),
            "workstation.local:47310".into(),
        ];
        assert!(host.sync_auto_routes(&peer_eps, &local_ips));
        assert_eq!(host.routes.len(), 3);
        assert!(!host.routes[0].is_auto());
        assert_eq!(host.routes[0].address, "10.0.0.5");
        assert!(host.routes[1].is_auto());
        assert_eq!(host.routes[1].address, "192.168.1.20");
        assert!(host.routes[2].is_auto());
        assert_eq!(host.routes[2].address, "workstation.local");

        // Record stats on an auto route, then re-sync with same + changed list.
        host.stats_mut("192.168.1.20").unwrap().connected(2, 42_000);
        // Dialing an auto route through pin_host/add_route keeps it "auto".
        assert!(!host.add_route("192.168.1.20"));
        assert!(host.routes[1].is_auto());
        // Updating auto routes preserves stats for unchanged addresses.
        assert!(host.sync_auto_routes(
            &["192.168.1.20".into(), "workstation.et.net".into()],
            &local_ips,
        ));
        assert_eq!(host.routes.len(), 3);
        assert_eq!(host.routes[1].address, "192.168.1.20");
        assert_eq!(host.routes[1].stats.kbps, 42_000);
        assert_eq!(host.routes[2].address, "workstation.et.net");
        // Idempotent when unchanged.
        assert!(!host.sync_auto_routes(
            &["192.168.1.20".into(), "workstation.et.net".into()],
            &local_ips,
        ));
        // Empty peer update clears auto routes while leaving manual routes intact.
        host.prefer = "192.168.1.20".into();
        assert!(host.sync_auto_routes(&[], &local_ips));
        assert_eq!(host.routes.len(), 1);
        assert_eq!(host.routes[0].address, "10.0.0.5");
        assert!(host.prefer.is_empty());
    }

    /// With No logs the connection history lives in memory only: none of
    /// it is in the store, it stays off after a restart, and turning it
    /// back on writes this run's history.
    #[test]
    fn no_logs_keeps_the_history_in_memory() {
        let secrets = Arc::new(Secrets::memory());
        let a = Access::load(secrets.clone()).unwrap();
        a.pin_host("100000002", "key-H", &About::default(), "", &[], None, None)
            .unwrap();
        a.trust(
            "key-C",
            "100000003",
            None,
            &[Permission::ViewScreen],
            &About::default(),
            None,
        )
        .unwrap();
        a.keep_history(false).unwrap();
        assert!(!a.keeps_history());
        assert!(secrets.get(KNOWN_HOSTS_NAME).is_none());
        assert!(secrets.get(TRUSTED_NAME).is_none());
        // Still known for this run, and new connections stay in memory.
        assert_eq!(a.known_host("100000002").as_deref(), Some("key-H"));
        a.pin_host("100000004", "key-J", &About::default(), "", &[], None, None)
            .unwrap();
        assert!(secrets.get(KNOWN_HOSTS_NAME).is_none());
        assert_eq!(a.recent().len(), 2);
        // A restart remembers the choice, not the history.
        let again = Access::load(secrets.clone()).unwrap();
        assert!(!again.keeps_history());
        assert!(again.recent().is_empty() && again.trusted().is_empty());
        // Back on: this run's history is written.
        a.keep_history(true).unwrap();
        assert!(a.keeps_history());
        assert_eq!(Access::load(secrets).unwrap().recent().len(), 2);
    }

    /// Protected mode needs a permanent password to turn on, and only the
    /// permanent password (not the temporary one) turns it off.
    #[test]
    fn protected_mode_needs_the_permanent_password() {
        let secrets = Arc::new(Secrets::memory());
        let a = Access::load(secrets).unwrap();
        let key = [7u8; 32];
        assert!(
            a.set_protected(true, "", &key).is_err(),
            "no permanent password"
        );
        {
            let mut slots = a.slots.lock().unwrap();
            slots.set_temporary("temp-pass", &key).unwrap();
            slots
                .set_permanent(a.secrets(), Some("long-lived-pw"), &key)
                .unwrap();
        }
        a.set_protected(true, "", &key).unwrap();
        assert!(a.protected());
        for wrong in ["", "temp-pass", "long-lived-pX"] {
            assert!(a.set_protected(false, wrong, &key).is_err(), "{wrong:?}");
            assert!(a.protected());
        }
        a.set_protected(false, "long-lived-pw", &key).unwrap();
        assert!(!a.protected());
    }

    /// Regression (v0.8.x -> v0.9.0): RDP and VNC TOFU host_key fingerprints
    /// persist across credential edits when host_key is omitted, and v0.8.x
    /// Saved blobs deserialize cleanly.
    #[test]
    fn rdp_and_vnc_host_key_persists_across_credential_edits() {
        let secrets = Arc::new(Secrets::memory());
        let a = Access::load(secrets.clone()).unwrap();
        let id = "100000099";
        // Simulate v0.8.x saved RDP/VNC credentials with no host_key yet.
        a.save_credentials(
            id,
            crate::tunnel::Service::Rdp,
            Credentials {
                method: "account".into(),
                user: "alice".into(),
                domain: "CORP".into(),
                password: Some(zeroize::Zeroizing::new("secret".into())),
                key_id: String::new(),
                host_key: "sha256:aaaa".into(),
            },
        )
        .unwrap();
        // Updating password/user with empty host_key preserves the pinned cert.
        a.save_credentials(
            id,
            crate::tunnel::Service::Rdp,
            Credentials {
                method: "account".into(),
                user: "alice2".into(),
                domain: "CORP".into(),
                password: None,
                key_id: String::new(),
                host_key: String::new(),
            },
        )
        .unwrap();
        let rdp = a.saved(id).rdp.unwrap();
        assert_eq!(rdp.user, "alice2");
        assert_eq!(rdp.password.as_deref().map(String::as_str), Some("secret"));
        assert_eq!(rdp.host_key, "sha256:aaaa");

        // VNC host_key pinning and reload round-trip.
        a.save_credentials(
            id,
            crate::tunnel::Service::Vnc,
            Credentials {
                method: "password".into(),
                password: Some(zeroize::Zeroizing::new("vncpass".into())),
                host_key: "sha256:bbbb".into(),
                ..Default::default()
            },
        )
        .unwrap();
        let reloaded = Access::load(secrets).unwrap();
        let vnc = reloaded.saved(id).vnc.unwrap();
        assert_eq!(vnc.host_key, "sha256:bbbb");
        assert_eq!(vnc.password.as_deref().map(String::as_str), Some("vncpass"));
    }

    #[test]
    fn in_place_promotion_migrates_known_host_credentials_and_trusted_display() {
        use crate::tunnel::Service;
        let secrets = Arc::new(Secrets::memory());
        let a = Access::load(secrets.clone()).unwrap();
        let old_id = "482916735";
        let new_id = "e4a91c087b3d2f10";

        a.pin_host(
            old_id,
            "key-host",
            &About {
                name: "Workstation".into(),
                ..About::default()
            },
            "192.168.1.50",
            &["tunnel".into()],
            Some("pq-host"),
            None,
        )
        .unwrap();
        a.save_password(old_id, "host-pw-secret").unwrap();
        a.remember_key(old_id, Some("login-key-1")).unwrap();
        a.save_credentials(
            old_id,
            Service::Ssh,
            Credentials {
                method: "password".into(),
                user: "alice".into(),
                password: Some(zeroize::Zeroizing::new("ssh-pass".into())),
                host_key: "ssh-ed25519 AAAA".into(),
                ..Default::default()
            },
        )
        .unwrap();
        a.trust(
            "key-host",
            old_id,
            None,
            &[Permission::ViewScreen],
            &About::default(),
            Some("pq-host"),
        )
        .unwrap();

        // Wrong Ed25519 key or downgraded PQ key must NOT promote.
        assert!(
            !a.promote_host("key-other", Some("pq-host"), old_id, new_id)
                .unwrap()
        );
        assert!(!a.promote_host("key-host", None, old_id, new_id).unwrap());
        assert!(a.known(old_id).is_some());
        assert!(a.known(new_id).is_none());

        // Matching Ed25519 + ML-DSA-65 promotes atomically in place.
        assert!(
            a.promote_host("key-host", Some("pq-host"), old_id, new_id)
                .unwrap()
        );
        assert_eq!(a.recent().len(), 1);
        assert_eq!(a.recent()[0].0, new_id);
        assert_eq!(a.recent()[0].1.legacy_id.as_deref(), Some(old_id));
        assert_eq!(a.recent()[0].1.key, "key-host");
        assert_eq!(a.recent()[0].1.pq_key.as_deref(), Some("pq-host"));
        assert_eq!(a.recent()[0].1.routes.len(), 1);
        assert_eq!(a.recent()[0].1.routes[0].address, "192.168.1.50");

        // Both old_id and new_id resolve to the single unified record and credentials!
        assert_eq!(a.resolve_known_id(old_id), new_id);
        assert_eq!(a.resolve_known_id(new_id), new_id);
        assert_eq!(a.legacy_id_for(new_id).as_deref(), Some(old_id));
        assert_eq!(
            a.saved_password(new_id).as_deref().map(String::as_str),
            Some("host-pw-secret")
        );
        assert_eq!(
            a.saved_password(old_id).as_deref().map(String::as_str),
            Some("host-pw-secret")
        );
        assert!(secrets.get(&format!("saved_password.{old_id}")).is_none());
        assert!(secrets.get(&format!("saved.{old_id}")).is_none());
        assert_eq!(a.saved(new_id).key.as_deref(), Some("login-key-1"));
        assert_eq!(a.saved(old_id).ssh.unwrap().host_key, "ssh-ed25519 AAAA");

        // Trusted device display ID promoted too, while keeping key pin.
        let trusted = a.trusted();
        assert_eq!(trusted["key-host"].device_id, new_id);
        assert_eq!(trusted["key-host"].legacy_id.as_deref(), Some(old_id));
        // Another key claiming EITHER the old 9-digit ID or the new 16-hex NodeID is flagged.
        assert!(!a.admits_by_password("key-impostor", old_id, None, &[Permission::ViewScreen]));
        assert!(!a.admits_by_password(
            "key-impostor",
            new_id,
            Some(old_id),
            &[Permission::ViewScreen]
        ));

        // Promoted mapping survives reload from persistent secrets store.
        let reloaded = Access::load(secrets).unwrap();
        assert_eq!(
            reloaded.promoted_ids().get(old_id).map(String::as_str),
            Some(new_id)
        );
    }
}
