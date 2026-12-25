//! The host's own status for quiet status watchers (doc/en-us/remote-desktop.md,
//! "Host status"): the processor, memory, graphics, the system disk and its
//! reads and writes, the network's rates, the battery, the uptime, and which
//! of its SSH, Remote Desktop and VNC answer on loopback. Sampled on a thread
//! of its own every SAMPLE_EVERY while anyone watches (SLOW_EVERY while every
//! watcher asks for the slow pace), with the system's own counters (no crate
//! of its own).

use crate::access::Permission;
use crate::tunnel::Service;
use serde::{Deserialize, Serialize};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};
use tokio::sync::watch;

/// How often a watched host samples itself.
pub const SAMPLE_EVERY: Duration = Duration::from_secs(2);
/// How often it samples itself while every watcher asks for the slow pace
/// (its Home hidden): under the 6 s a sample shows as current, so Home's
/// figures do not dim as it shows again.
pub const SLOW_EVERY: Duration = Duration::from_secs(5);
/// How often a watcher's session looks which services listen.
pub const PROBE_EVERY: Duration = Duration::from_secs(30);
/// How long one look at a service's port may take.
const PROBE_WAIT: Duration = Duration::from_millis(300);

/// The host's status at one moment (the `system` message).
#[derive(Clone, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Sample {
    /// Unix milliseconds, the host's clock.
    pub at: u64,
    pub uptime_s: u64,
    pub cpu: Cpu,
    pub memory: Usage,
    /// None where the system reports no graphics load.
    pub gpu: Option<Load>,
    pub disk: Usage,
    /// The disks' reads and writes; None where the system reports none.
    #[serde(default)]
    pub disk_io: Option<DiskIo>,
    pub net: Rates,
    /// None without a battery.
    pub battery: Option<Battery>,
    /// The services answering on the host's loopback, on the ports its user
    /// set, filled in per watcher.
    #[serde(default)]
    pub services: Vec<Service>,
    /// Whether the host offers its NanoKVM USB, filled in per watcher (a
    /// flag of its own: older controllers refuse a service they do not
    /// know in `services`).
    #[serde(default)]
    pub nanokvm: bool,
    /// What the watcher's password or key grants without asking, filled
    /// in per watcher (empty while the host asks for everything), so the
    /// controller offers only what will work.
    #[serde(default, deserialize_with = "crate::access::known_permissions")]
    pub offers: Vec<Permission>,
    /// The host's currently advertised clean direct endpoints (populated per
    /// watcher after authentication; `Some(vec![])` when direct address access
    /// is disabled so controllers clear stale auto-shared routes; `None` from
    /// older hosts).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub direct_endpoints: Option<Vec<String>>,
}

/// The processor's load, 0–100, over its logical cores: in all, and the
/// parts spent in programs (user) and in the system.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Cpu {
    pub usage: f64,
    pub cores: u32,
    #[serde(default)]
    pub user: f64,
    #[serde(default)]
    pub system: f64,
}

/// A load, 0–100.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Load {
    pub usage: f64,
}

/// Bytes used of a total.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Usage {
    pub used: u64,
    pub total: u64,
}

/// Bytes per second received and sent, over the physical interfaces, and
/// the bytes their counters hold (since they came up).
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Rates {
    pub rx_bps: u64,
    pub tx_bps: u64,
    #[serde(default)]
    pub rx_total: u64,
    #[serde(default)]
    pub tx_total: u64,
}

/// Bytes per second read from and written to the disks.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct DiskIo {
    pub read_bps: u64,
    pub write_bps: u64,
}

/// The battery's charge and whether it charges.
#[derive(Clone, Copy, Debug, Default, PartialEq, Serialize, Deserialize)]
pub struct Battery {
    pub percent: u8,
    pub charging: bool,
}

/// A watcher's subscription to the samples: the newest, as they come. The
/// sampler runs while any subscription is held.
pub struct Watch {
    pub samples: watch::Receiver<Option<Arc<Sample>>>,
    /// Whether this watcher asked for the slow pace (`set_slow`).
    slow: bool,
}

/// The running sampler: where it sends, how many watch and how many of
/// them asked for the slow pace, the pause between its samples in
/// milliseconds (`pace`), and what stops it.
struct Running {
    tx: watch::Sender<Option<Arc<Sample>>>,
    watchers: usize,
    slow: usize,
    every: Arc<AtomicU64>,
    stop: Arc<AtomicBool>,
}

impl Running {
    /// Sets the pause between samples from the watchers' paces.
    fn pace(&self) {
        let every = pace(self.watchers, self.slow);
        self.every
            .store(every.as_millis() as u64, Ordering::Relaxed);
    }
}

/// The pause between samples for `watchers` watchers, `slow` of which
/// asked for the slow pace: SLOW_EVERY only while all of them did.
fn pace(watchers: usize, slow: usize) -> Duration {
    if watchers > 0 && slow >= watchers {
        SLOW_EVERY
    } else {
        SAMPLE_EVERY
    }
}

static SAMPLER: Mutex<Option<Running>> = Mutex::new(None);

/// How many watchers ask for the slow pace now, for the tests.
#[cfg(test)]
pub fn slow_watchers() -> usize {
    SAMPLER
        .lock()
        .unwrap_or_else(|e| e.into_inner())
        .as_ref()
        .map_or(0, |r| r.slow)
}

/// Subscribes to the host's samples, at the usual pace.
/// Side effects: the first subscription starts the sampler's thread; a
/// later one brings the usual pace back.
pub fn watch() -> Watch {
    let mut s = SAMPLER.lock().unwrap_or_else(|e| e.into_inner());
    if let Some(r) = s.as_mut() {
        r.watchers += 1;
        r.pace();
        return Watch {
            samples: r.tx.subscribe(),
            slow: false,
        };
    }
    let (tx, samples) = watch::channel(None);
    let stop = Arc::new(AtomicBool::new(false));
    let every = Arc::new(AtomicU64::new(SAMPLE_EVERY.as_millis() as u64));
    let (sender, paced, stopped) = (tx.clone(), every.clone(), stop.clone());
    std::thread::spawn(move || run(sender, paced, stopped));
    *s = Some(Running {
        tx,
        watchers: 1,
        slow: 0,
        every,
        stop,
    });
    Watch {
        samples,
        slow: false,
    }
}

impl Watch {
    /// Asks for the slow pace (its watcher's Home is hidden) or the usual
    /// one.
    /// Side effects: the sampler takes SLOW_EVERY while every watcher asks
    /// for it; back at the usual pace, a sample older than SAMPLE_EVERY is
    /// taken again at once.
    pub fn set_slow(&mut self, slow: bool) {
        if slow == self.slow {
            return;
        }
        self.slow = slow;
        let mut s = SAMPLER.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(r) = s.as_mut() {
            if slow {
                r.slow += 1;
            } else {
                r.slow -= 1;
            }
            r.pace();
        }
    }
}

impl Drop for Watch {
    fn drop(&mut self) {
        let mut s = SAMPLER.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(r) = s.as_mut() {
            r.watchers -= 1;
            if self.slow {
                r.slow -= 1;
            }
            if r.watchers == 0 {
                r.stop.store(true, Ordering::Relaxed);
                *s = None;
            } else {
                r.pace();
            }
        }
    }
}

/// The sampler's thread: a sample, then the pause `every` holds (looked at
/// again every 100 ms, so a faster pace takes effect at once), until
/// stopped.
fn run(tx: watch::Sender<Option<Arc<Sample>>>, every: Arc<AtomicU64>, stop: Arc<AtomicBool>) {
    let mut probe = Probe::new();
    while !stop.load(Ordering::Relaxed) {
        tx.send_replace(Some(Arc::new(probe.sample())));
        let taken = Instant::now();
        while !stop.load(Ordering::Relaxed)
            && taken.elapsed() < Duration::from_millis(every.load(Ordering::Relaxed))
        {
            std::thread::sleep(Duration::from_millis(100));
        }
    }
}

/// The services that accept a connection on this computer's loopback, on
/// the ports its user set (each looked at once, all at the same time).
pub async fn listening(ports: crate::access::ServicePorts) -> Vec<Service> {
    let looks = [Service::Ssh, Service::Rdp, Service::Vnc].map(|s| async move {
        let port = ports.port(s);
        for ip in [
            std::net::IpAddr::from([127, 0, 0, 1]),
            std::net::IpAddr::from(std::net::Ipv6Addr::LOCALHOST),
        ] {
            let look = tokio::net::TcpStream::connect((ip, port));
            if matches!(tokio::time::timeout(PROBE_WAIT, look).await, Ok(Ok(_))) {
                return Some(s);
            }
        }
        None
    });
    let [a, b, c] = looks;
    let (a, b, c) = tokio::join!(a, b, c);
    [a, b, c].into_iter().flatten().collect()
}

/// What the counters were at the last sample, to turn them into rates.
struct Probe {
    /// User, system and total processor time.
    cpu: Option<(u64, u64, u64)>,
    /// Bytes received and sent, and when.
    net: Option<(u64, u64, Instant)>,
    gpu: imp::Gpu,
    disk: imp::DiskCounters,
}

impl Probe {
    fn new() -> Probe {
        Probe {
            cpu: imp::cpu_times(),
            net: imp::net_bytes().map(|(rx, tx)| (rx, tx, Instant::now())),
            gpu: imp::Gpu::open(),
            disk: imp::DiskCounters::open(),
        }
    }

    /// Reads the counters now; rates and loads are over the time since
    /// the last sample (zero for the first).
    fn sample(&mut self) -> Sample {
        let cpu = imp::cpu_times();
        let (user, system) = match (self.cpu, cpu) {
            (Some((u0, s0, t0)), Some((u1, s1, t1))) if t1 > t0 => {
                let share = |a: u64, b: u64| {
                    (b.saturating_sub(a) as f64 * 100.0 / (t1 - t0) as f64).clamp(0.0, 100.0)
                };
                (share(u0, u1), share(s0, s1))
            }
            _ => (0.0, 0.0),
        };
        self.cpu = cpu.or(self.cpu);
        let now = Instant::now();
        let net = imp::net_bytes();
        let rates = match (self.net, net) {
            (Some((r0, t0, at)), Some((r1, t1))) => {
                let secs = now.duration_since(at).as_secs_f64().max(0.001);
                Rates {
                    rx_bps: (r1.saturating_sub(r0) as f64 / secs) as u64,
                    tx_bps: (t1.saturating_sub(t0) as f64 / secs) as u64,
                    rx_total: r1,
                    tx_total: t1,
                }
            }
            _ => Rates::default(),
        };
        self.net = net.map(|(rx, tx)| (rx, tx, now)).or(self.net);
        Sample {
            at: SystemTime::now()
                .duration_since(UNIX_EPOCH)
                .map_or(0, |d| d.as_millis() as u64),
            uptime_s: imp::uptime(),
            cpu: Cpu {
                usage: (user + system).min(100.0),
                cores: std::thread::available_parallelism().map_or(1, |n| n.get() as u32),
                user,
                system,
            },
            memory: imp::memory(),
            gpu: self.gpu.load().map(|usage| Load { usage }),
            disk: imp::disk(),
            disk_io: self.disk.rates(),
            net: rates,
            battery: imp::battery(),
            services: Vec::new(),
            nanokvm: false,
            offers: Vec::new(),
            direct_endpoints: None,
        }
    }
}

#[cfg(windows)]
mod imp {
    use super::{Battery, Usage};
    use windows::Win32::Foundation::FILETIME;
    use windows::Win32::NetworkManagement::IpHelper::{FreeMibTable, GetIfTable2, MIB_IF_TABLE2};
    use windows::Win32::NetworkManagement::Ndis::IfOperStatusUp;
    use windows::Win32::Storage::FileSystem::GetDiskFreeSpaceExW;
    use windows::Win32::System::Performance::{
        PDH_FMT_COUNTERVALUE, PDH_FMT_COUNTERVALUE_ITEM_W, PDH_FMT_DOUBLE, PDH_HCOUNTER,
        PDH_HQUERY, PDH_MORE_DATA, PdhAddEnglishCounterW, PdhCloseQuery, PdhCollectQueryData,
        PdhGetFormattedCounterArrayW, PdhGetFormattedCounterValue, PdhOpenQueryW,
    };
    use windows::Win32::System::Power::{GetSystemPowerStatus, SYSTEM_POWER_STATUS};
    use windows::Win32::System::SystemInformation::{
        GetTickCount64, GetWindowsDirectoryW, GlobalMemoryStatusEx, MEMORYSTATUSEX,
    };
    use windows::Win32::System::Threading::GetSystemTimes;
    use windows::core::{PCWSTR, w};

    fn ticks(f: FILETIME) -> u64 {
        (u64::from(f.dwHighDateTime) << 32) | u64::from(f.dwLowDateTime)
    }

    /// User, system and total processor time of every core, in 100 ns
    /// ticks.
    pub fn cpu_times() -> Option<(u64, u64, u64)> {
        let (mut idle, mut kernel, mut user) = Default::default();
        // SAFETY: three valid out pointers for the call.
        unsafe {
            GetSystemTimes(
                Some(&mut idle as *mut _),
                Some(&mut kernel as *mut _),
                Some(&mut user as *mut _),
            )
        }
        .ok()?;
        // Kernel time includes the idle time.
        let total = ticks(kernel) + ticks(user);
        Some((
            ticks(user),
            ticks(kernel).saturating_sub(ticks(idle)),
            total,
        ))
    }

    pub fn memory() -> Usage {
        let mut m = MEMORYSTATUSEX {
            dwLength: size_of::<MEMORYSTATUSEX>() as u32,
            ..Default::default()
        };
        // SAFETY: a valid structure with its length set.
        match unsafe { GlobalMemoryStatusEx(&mut m) } {
            Ok(()) => Usage {
                used: m.ullTotalPhys.saturating_sub(m.ullAvailPhys),
                total: m.ullTotalPhys,
            },
            Err(_) => Usage::default(),
        }
    }

    pub fn uptime() -> u64 {
        // SAFETY: no arguments; reads the system tick count.
        let ms = unsafe { GetTickCount64() };
        ms / 1000
    }

    /// The disk Windows is on.
    pub fn disk() -> Usage {
        let mut dir = [0u16; 260];
        // SAFETY: the buffer and its length.
        let n = unsafe { GetWindowsDirectoryW(Some(&mut dir)) } as usize;
        if !(3..dir.len()).contains(&n) {
            return Usage::default();
        }
        // "C:\" and its terminating zero.
        let root = [dir[0], dir[1], dir[2], 0];
        let (mut total, mut free) = (0u64, 0u64);
        // SAFETY: a zero-terminated path and two out pointers.
        let ok = unsafe {
            GetDiskFreeSpaceExW(
                PCWSTR(root.as_ptr()),
                None,
                Some(&mut total as *mut u64),
                Some(&mut free as *mut u64),
            )
        };
        match ok {
            Ok(()) => Usage {
                used: total.saturating_sub(free),
                total,
            },
            Err(_) => Usage::default(),
        }
    }

    /// Bytes received and sent by the hardware interfaces that are up
    /// (filter drivers, which repeat an interface's counters, left out).
    pub fn net_bytes() -> Option<(u64, u64)> {
        let mut table: *mut MIB_IF_TABLE2 = std::ptr::null_mut();
        // SAFETY: an out pointer; the table is freed below.
        if unsafe { GetIfTable2(&mut table) }.is_err() || table.is_null() {
            return None;
        }
        // SAFETY: the system filled NumEntries rows after the count.
        let rows = unsafe {
            std::slice::from_raw_parts((*table).Table.as_ptr(), (*table).NumEntries as usize)
        };
        let (mut rx, mut tx) = (0u64, 0u64);
        for r in rows {
            let flags = r.InterfaceAndOperStatusFlags._bitfield;
            let hardware = flags & 1 != 0 && flags & 2 == 0;
            if hardware && r.OperStatus == IfOperStatusUp {
                rx = rx.wrapping_add(r.InOctets);
                tx = tx.wrapping_add(r.OutOctets);
            }
        }
        // SAFETY: the table GetIfTable2 allocated, freed once.
        unsafe { FreeMibTable(table as *const _) };
        Some((rx, tx))
    }

    pub fn battery() -> Option<Battery> {
        let mut s = SYSTEM_POWER_STATUS::default();
        // SAFETY: a valid out structure.
        unsafe { GetSystemPowerStatus(&mut s) }.ok()?;
        // 128: no system battery; 255: unknown.
        if s.BatteryFlag & 128 != 0 || s.BatteryLifePercent > 100 {
            return None;
        }
        Some(Battery {
            percent: s.BatteryLifePercent,
            charging: s.BatteryFlag & 8 != 0,
        })
    }

    /// The graphics processors' 3D engines' load, through the performance
    /// counters Task Manager reads.
    pub struct Gpu(Option<(PDH_HQUERY, PDH_HCOUNTER)>);

    // SAFETY: the query is used and closed only on the sampler's thread.
    unsafe impl Send for Gpu {}

    impl Gpu {
        pub fn open() -> Gpu {
            let mut query = PDH_HQUERY::default();
            let mut counter = PDH_HCOUNTER::default();
            // SAFETY: out pointers for the query and the counter; the query
            // is closed on drop.
            let opened = unsafe {
                PdhOpenQueryW(PCWSTR::null(), 0, &mut query) == 0
                    && PdhAddEnglishCounterW(
                        query,
                        w!(r"\GPU Engine(*engtype_3D)\Utilization Percentage"),
                        0,
                        &mut counter,
                    ) == 0
                    && PdhCollectQueryData(query) == 0
            };
            if !opened {
                if !query.is_invalid() {
                    // SAFETY: the query opened above, closed once.
                    unsafe { PdhCloseQuery(query) };
                }
                return Gpu(None);
            }
            Gpu(Some((query, counter)))
        }

        /// The 3D engines' load since the last look: each process's share
        /// summed, as Task Manager shows it; None without a 3D engine.
        pub fn load(&mut self) -> Option<f64> {
            let (query, counter) = self.0?;
            // SAFETY: the open query.
            if unsafe { PdhCollectQueryData(query) } != 0 {
                return None;
            }
            let (mut size, mut count) = (0u32, 0u32);
            // SAFETY: asks for the buffer's size first.
            let r = unsafe {
                PdhGetFormattedCounterArrayW(counter, PDH_FMT_DOUBLE, &mut size, &mut count, None)
            };
            if r != PDH_MORE_DATA || count == 0 {
                return None;
            }
            let room = (size as usize).div_ceil(size_of::<PDH_FMT_COUNTERVALUE_ITEM_W>());
            let mut items = vec![PDH_FMT_COUNTERVALUE_ITEM_W::default(); room.max(count as usize)];
            // SAFETY: a buffer of at least `size` bytes, aligned for the items.
            let r = unsafe {
                PdhGetFormattedCounterArrayW(
                    counter,
                    PDH_FMT_DOUBLE,
                    &mut size,
                    &mut count,
                    Some(items.as_mut_ptr()),
                )
            };
            if r != 0 {
                return None;
            }
            let sum: f64 = items[..count as usize]
                .iter()
                .filter(|i| i.FmtValue.CStatus <= 1)
                // SAFETY: PDH_FMT_DOUBLE fills the double.
                .map(|i| unsafe { i.FmtValue.Anonymous.doubleValue })
                .sum();
            Some(sum.clamp(0.0, 100.0))
        }
    }

    impl Drop for Gpu {
        fn drop(&mut self) {
            if let Some((query, _)) = self.0 {
                // SAFETY: the query opened in `open`, closed once.
                unsafe { PdhCloseQuery(query) };
            }
        }
    }

    /// The physical disks' reads and writes, through the performance
    /// counters Task Manager reads.
    pub struct DiskCounters(Option<(PDH_HQUERY, PDH_HCOUNTER, PDH_HCOUNTER)>);

    // SAFETY: the query is used and closed only on the sampler's thread.
    unsafe impl Send for DiskCounters {}

    impl DiskCounters {
        pub fn open() -> DiskCounters {
            let mut query = PDH_HQUERY::default();
            let (mut read, mut write) = (PDH_HCOUNTER::default(), PDH_HCOUNTER::default());
            // SAFETY: out pointers for the query and the counters; the query
            // is closed on drop.
            let opened = unsafe {
                PdhOpenQueryW(PCWSTR::null(), 0, &mut query) == 0
                    && PdhAddEnglishCounterW(
                        query,
                        w!(r"\PhysicalDisk(_Total)\Disk Read Bytes/sec"),
                        0,
                        &mut read,
                    ) == 0
                    && PdhAddEnglishCounterW(
                        query,
                        w!(r"\PhysicalDisk(_Total)\Disk Write Bytes/sec"),
                        0,
                        &mut write,
                    ) == 0
                    && PdhCollectQueryData(query) == 0
            };
            if !opened {
                if !query.is_invalid() {
                    // SAFETY: the query opened above, closed once.
                    unsafe { PdhCloseQuery(query) };
                }
                return DiskCounters(None);
            }
            DiskCounters(Some((query, read, write)))
        }

        /// Bytes per second read and written since the last look.
        pub fn rates(&mut self) -> Option<super::DiskIo> {
            let (query, read, write) = self.0?;
            // SAFETY: the open query.
            if unsafe { PdhCollectQueryData(query) } != 0 {
                return None;
            }
            let value = |counter| {
                let mut v = PDH_FMT_COUNTERVALUE::default();
                // SAFETY: a counter of the open query and an out value.
                let r =
                    unsafe { PdhGetFormattedCounterValue(counter, PDH_FMT_DOUBLE, None, &mut v) };
                // SAFETY: PDH_FMT_DOUBLE fills the double.
                (r == 0 && v.CStatus <= 1)
                    .then(|| unsafe { v.Anonymous.doubleValue }.max(0.0) as u64)
            };
            Some(super::DiskIo {
                read_bps: value(read)?,
                write_bps: value(write)?,
            })
        }
    }

    impl Drop for DiskCounters {
        fn drop(&mut self) {
            if let Some((query, ..)) = self.0 {
                // SAFETY: the query opened in `open`, closed once.
                unsafe { PdhCloseQuery(query) };
            }
        }
    }
}

#[cfg(target_os = "macos")]
#[allow(deprecated)] // mach_host_self: the mach2 crate is not a dependency
mod imp {
    use super::{Battery, Usage};
    use objc2_core_foundation::CFString;
    use std::ffi::{CStr, c_char, c_void};

    /// A sysctl value of a fixed size.
    fn sysctl<T: Copy>(name: &CStr) -> Option<T> {
        let mut value = std::mem::MaybeUninit::<T>::uninit();
        let mut len = size_of::<T>();
        // SAFETY: a zero-terminated name and room for one T.
        let r = unsafe {
            libc::sysctlbyname(
                name.as_ptr(),
                value.as_mut_ptr().cast(),
                &mut len,
                std::ptr::null_mut(),
                0,
            )
        };
        // SAFETY: the call filled exactly a T.
        (r == 0 && len == size_of::<T>()).then(|| unsafe { value.assume_init() })
    }

    /// User (with nice), system and total processor ticks of every core.
    pub fn cpu_times() -> Option<(u64, u64, u64)> {
        // SAFETY: a plain structure of integers.
        let mut info: libc::host_cpu_load_info = unsafe { std::mem::zeroed() };
        let mut count = libc::HOST_CPU_LOAD_INFO_COUNT;
        // SAFETY: the host port, the flavor's structure and its size.
        let r = unsafe {
            libc::host_statistics(
                libc::mach_host_self(),
                libc::HOST_CPU_LOAD_INFO,
                (&mut info as *mut libc::host_cpu_load_info).cast(),
                &mut count,
            )
        };
        if r != libc::KERN_SUCCESS {
            return None;
        }
        let ticks = info.cpu_ticks.map(u64::from);
        let total: u64 = ticks.iter().sum();
        Some((
            ticks[libc::CPU_STATE_USER as usize] + ticks[libc::CPU_STATE_NICE as usize],
            ticks[libc::CPU_STATE_SYSTEM as usize],
            total,
        ))
    }

    /// Memory in use as Activity Monitor counts it: app memory, wired and
    /// compressed.
    pub fn memory() -> Usage {
        let total = sysctl::<u64>(c"hw.memsize").unwrap_or(0);
        let page = sysctl::<u64>(c"hw.pagesize").unwrap_or(4096);
        // SAFETY: a plain structure of integers.
        let mut vm: libc::vm_statistics64 = unsafe { std::mem::zeroed() };
        let mut count = libc::HOST_VM_INFO64_COUNT;
        // SAFETY: the host port, the flavor's structure and its size.
        let r = unsafe {
            libc::host_statistics64(
                libc::mach_host_self(),
                libc::HOST_VM_INFO64,
                (&mut vm as *mut libc::vm_statistics64).cast(),
                &mut count,
            )
        };
        if r != libc::KERN_SUCCESS {
            return Usage { used: 0, total };
        }
        let (internal, purgeable, wired, compressed) = (
            vm.internal_page_count,
            vm.purgeable_count,
            vm.wire_count,
            vm.compressor_page_count,
        );
        let pages = u64::from(internal.saturating_sub(purgeable))
            + u64::from(wired)
            + u64::from(compressed);
        Usage {
            used: (pages * page).min(total),
            total,
        }
    }

    pub fn uptime() -> u64 {
        let boot = sysctl::<libc::timeval>(c"kern.boottime").map_or(0, |t| t.tv_sec as u64);
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map_or(0, |d| d.as_secs());
        now.saturating_sub(boot)
    }

    /// The data volume (where the user's files are), else the root.
    pub fn disk() -> Usage {
        for path in [c"/System/Volumes/Data", c"/"] {
            // SAFETY: a plain structure filled by the call.
            let mut fs: libc::statfs = unsafe { std::mem::zeroed() };
            // SAFETY: a zero-terminated path and an out structure.
            if unsafe { libc::statfs(path.as_ptr(), &mut fs) } == 0 {
                let total = fs.f_blocks * u64::from(fs.f_bsize);
                let free = fs.f_bavail * u64::from(fs.f_bsize);
                return Usage {
                    used: total.saturating_sub(free),
                    total,
                };
            }
        }
        Usage::default()
    }

    /// The start of `struct if_data` (<net/if_var.h>), up to the byte
    /// counters; the rest is never read.
    #[repr(C)]
    struct IfData {
        kinds: [u8; 8],
        mtu: u32,
        metric: u32,
        baudrate: u32,
        ipackets: u32,
        ierrors: u32,
        opackets: u32,
        oerrors: u32,
        collisions: u32,
        ibytes: u32,
        obytes: u32,
    }

    /// Bytes received and sent by the interfaces that are up, loopback
    /// left out (32-bit counters: a wrap shows as one sample of zero).
    pub fn net_bytes() -> Option<(u64, u64)> {
        let mut first: *mut libc::ifaddrs = std::ptr::null_mut();
        // SAFETY: an out pointer; the list is freed below.
        if unsafe { libc::getifaddrs(&mut first) } != 0 {
            return None;
        }
        let (mut rx, mut tx) = (0u64, 0u64);
        let mut at = first;
        while !at.is_null() {
            // SAFETY: a node of the list getifaddrs made.
            let ifa = unsafe { &*at };
            let up = ifa.ifa_flags & libc::IFF_UP as u32 != 0
                && ifa.ifa_flags & libc::IFF_LOOPBACK as u32 == 0;
            // SAFETY: a non-null address of the node.
            let link = !ifa.ifa_addr.is_null()
                && i32::from(unsafe { (*ifa.ifa_addr).sa_family }) == libc::AF_LINK;
            if up && link && !ifa.ifa_data.is_null() {
                // SAFETY: AF_LINK entries carry the interface's if_data.
                let d = unsafe { &*(ifa.ifa_data as *const IfData) };
                rx += u64::from(d.ibytes);
                tx += u64::from(d.obytes);
            }
            at = ifa.ifa_next;
        }
        // SAFETY: the list getifaddrs made, freed once.
        unsafe { libc::freeifaddrs(first) };
        Some((rx, tx))
    }

    #[link(name = "IOKit", kind = "framework")]
    unsafe extern "C" {
        fn IOPSCopyPowerSourcesInfo() -> *const c_void;
        fn IOPSCopyPowerSourcesList(blob: *const c_void) -> *const c_void;
        fn IOPSGetPowerSourceDescription(
            blob: *const c_void,
            source: *const c_void,
        ) -> *const c_void;
        fn IOServiceMatching(name: *const c_char) -> *mut c_void;
        fn IOServiceGetMatchingServices(port: u32, matching: *mut c_void, found: *mut u32) -> i32;
        fn IOIteratorNext(iterator: u32) -> u32;
        fn IORegistryEntryCreateCFProperty(
            entry: u32,
            key: *const c_void,
            allocator: *const c_void,
            options: u32,
        ) -> *const c_void;
        fn IOObjectRelease(object: u32) -> i32;
    }

    #[link(name = "CoreFoundation", kind = "framework")]
    unsafe extern "C" {
        fn CFRelease(cf: *const c_void);
        fn CFArrayGetCount(array: *const c_void) -> isize;
        fn CFArrayGetValueAtIndex(array: *const c_void, index: isize) -> *const c_void;
        fn CFDictionaryGetValue(dict: *const c_void, key: *const c_void) -> *const c_void;
        fn CFNumberGetValue(number: *const c_void, kind: isize, out: *mut c_void) -> u8;
        fn CFBooleanGetValue(boolean: *const c_void) -> u8;
        fn CFGetTypeID(cf: *const c_void) -> usize;
        fn CFNumberGetTypeID() -> usize;
        fn CFBooleanGetTypeID() -> usize;
        fn CFDictionaryGetTypeID() -> usize;
    }

    /// kCFNumberSInt64Type.
    const SINT64: isize = 4;

    /// A dictionary's value for a key, borrowed from it.
    fn value(dict: *const c_void, key: &str) -> *const c_void {
        let key = CFString::from_str(key);
        // SAFETY: a live dictionary and a live key; the value is borrowed.
        unsafe { CFDictionaryGetValue(dict, (&*key as *const CFString).cast()) }
    }

    /// A number's value, when it is one.
    fn number(v: *const c_void) -> Option<i64> {
        // SAFETY: a live CF object (or null, checked first).
        if v.is_null() || unsafe { CFGetTypeID(v) != CFNumberGetTypeID() } {
            return None;
        }
        let mut n = 0i64;
        // SAFETY: a number and room for an SInt64.
        (unsafe { CFNumberGetValue(v, SINT64, (&mut n as *mut i64).cast()) } != 0).then_some(n)
    }

    /// The internal battery's charge, from the power sources.
    pub fn battery() -> Option<Battery> {
        // SAFETY: the info and the list are owned here and released below;
        // the descriptions are borrowed from them.
        unsafe {
            let blob = IOPSCopyPowerSourcesInfo();
            if blob.is_null() {
                return None;
            }
            let list = IOPSCopyPowerSourcesList(blob);
            let mut found = None;
            if !list.is_null() {
                for i in 0..CFArrayGetCount(list) {
                    let d = IOPSGetPowerSourceDescription(blob, CFArrayGetValueAtIndex(list, i));
                    if d.is_null() || CFGetTypeID(d) != CFDictionaryGetTypeID() {
                        continue;
                    }
                    let (Some(now), Some(max)) = (
                        number(value(d, "Current Capacity")),
                        number(value(d, "Max Capacity")),
                    ) else {
                        continue;
                    };
                    let charging = value(d, "Is Charging");
                    let charging = !charging.is_null()
                        && CFGetTypeID(charging) == CFBooleanGetTypeID()
                        && CFBooleanGetValue(charging) != 0;
                    found = Some(Battery {
                        percent: (now * 100 / max.max(1)).clamp(0, 100) as u8,
                        charging,
                    });
                    break;
                }
                CFRelease(list);
            }
            CFRelease(blob);
            found
        }
    }

    /// The graphics processors' load, as their drivers report it.
    pub struct Gpu;

    impl Gpu {
        pub fn open() -> Gpu {
            Gpu
        }

        /// The busiest accelerator's "Device Utilization %"; None when none
        /// reports one.
        pub fn load(&mut self) -> Option<f64> {
            let stats = CFString::from_static_str("PerformanceStatistics");
            // SAFETY: the matching dictionary is consumed by the call; the
            // iterator, its entries and the properties are released here.
            unsafe {
                let matching = IOServiceMatching(c"IOAccelerator".as_ptr());
                let mut found = 0u32;
                if matching.is_null() || IOServiceGetMatchingServices(0, matching, &mut found) != 0
                {
                    return None;
                }
                let mut busiest: Option<i64> = None;
                loop {
                    let entry = IOIteratorNext(found);
                    if entry == 0 {
                        break;
                    }
                    let p = IORegistryEntryCreateCFProperty(
                        entry,
                        (&*stats as *const CFString).cast(),
                        std::ptr::null(),
                        0,
                    );
                    if !p.is_null() {
                        if CFGetTypeID(p) == CFDictionaryGetTypeID()
                            && let Some(u) = number(value(p, "Device Utilization %"))
                        {
                            busiest = Some(busiest.map_or(u, |b| b.max(u)));
                        }
                        CFRelease(p);
                    }
                    IOObjectRelease(entry);
                }
                IOObjectRelease(found);
                busiest.map(|u| (u as f64).clamp(0.0, 100.0))
            }
        }
    }

    /// The disks' reads and writes: the block storage drivers' byte
    /// counters, turned into rates between looks.
    pub struct DiskCounters(Option<(u64, u64, std::time::Instant)>);

    impl DiskCounters {
        pub fn open() -> DiskCounters {
            DiskCounters(totals().map(|(r, w)| (r, w, std::time::Instant::now())))
        }

        /// Bytes per second read and written since the last look.
        pub fn rates(&mut self) -> Option<super::DiskIo> {
            let (r1, w1) = totals()?;
            let now = std::time::Instant::now();
            let last = self.0.replace((r1, w1, now));
            let (r0, w0, at) = last?;
            let secs = now.duration_since(at).as_secs_f64().max(0.001);
            Some(super::DiskIo {
                read_bps: (r1.saturating_sub(r0) as f64 / secs) as u64,
                write_bps: (w1.saturating_sub(w0) as f64 / secs) as u64,
            })
        }
    }

    /// Bytes read and written by every block storage driver.
    fn totals() -> Option<(u64, u64)> {
        let stats = CFString::from_static_str("Statistics");
        // SAFETY: the matching dictionary is consumed by the call; the
        // iterator, its entries and the properties are released here.
        unsafe {
            let matching = IOServiceMatching(c"IOBlockStorageDriver".as_ptr());
            let mut found = 0u32;
            if matching.is_null() || IOServiceGetMatchingServices(0, matching, &mut found) != 0 {
                return None;
            }
            let (mut read, mut written, mut any) = (0u64, 0u64, false);
            loop {
                let entry = IOIteratorNext(found);
                if entry == 0 {
                    break;
                }
                let p = IORegistryEntryCreateCFProperty(
                    entry,
                    (&*stats as *const CFString).cast(),
                    std::ptr::null(),
                    0,
                );
                if !p.is_null() {
                    if CFGetTypeID(p) == CFDictionaryGetTypeID() {
                        if let Some(n) = number(value(p, "Bytes (Read)")) {
                            read += n.max(0) as u64;
                            any = true;
                        }
                        if let Some(n) = number(value(p, "Bytes (Write)")) {
                            written += n.max(0) as u64;
                        }
                    }
                    CFRelease(p);
                }
                IOObjectRelease(entry);
            }
            IOObjectRelease(found);
            any.then_some((read, written))
        }
    }
}

#[cfg(target_os = "linux")]
mod imp {
    //! The sample from procfs and sysfs; no GPU load and no disk rates yet.
    use super::{Battery, Usage};
    use std::fs;

    /// User (with nice), system (with interrupts) and total processor ticks
    /// of every core, from /proc/stat's `cpu` line.
    pub fn cpu_times() -> Option<(u64, u64, u64)> {
        parse_stat(&fs::read_to_string("/proc/stat").ok()?)
    }

    /// `cpu_times` from the text of /proc/stat: user, nice, system, idle,
    /// iowait, irq, softirq, steal (guest time is already in user).
    pub(super) fn parse_stat(text: &str) -> Option<(u64, u64, u64)> {
        let line = text.lines().find(|l| l.starts_with("cpu "))?;
        let t: Vec<u64> = line
            .split_whitespace()
            .skip(1)
            .take(8)
            .map(|v| v.parse().ok())
            .collect::<Option<_>>()?;
        if t.len() < 4 {
            return None;
        }
        let at = |i: usize| t.get(i).copied().unwrap_or(0);
        Some((at(0) + at(1), at(2) + at(5) + at(6), t.iter().sum()))
    }

    /// Memory in use as `free` counts it: total less what is available.
    pub fn memory() -> Usage {
        fs::read_to_string("/proc/meminfo")
            .map(|t| parse_meminfo(&t))
            .unwrap_or_default()
    }

    /// `memory` from the text of /proc/meminfo (kB values).
    pub(super) fn parse_meminfo(text: &str) -> Usage {
        let kb = |key: &str| {
            text.lines()
                .find_map(|l| l.strip_prefix(key)?.strip_prefix(':'))
                .and_then(|v| v.split_whitespace().next()?.parse::<u64>().ok())
                .map(|v| v * 1024)
        };
        let total = kb("MemTotal").unwrap_or(0);
        let available = kb("MemAvailable").unwrap_or(total);
        Usage {
            used: total.saturating_sub(available),
            total,
        }
    }

    pub fn uptime() -> u64 {
        fs::read_to_string("/proc/uptime")
            .ok()
            .and_then(|t| t.split_whitespace().next()?.parse::<f64>().ok())
            .map_or(0, |s| s as u64)
    }

    /// The file system holding the user's home folder, else the root.
    pub fn disk() -> Usage {
        let home = std::env::var("HOME").unwrap_or_default();
        for path in [home.as_str(), "/"] {
            if path.is_empty() {
                continue;
            }
            let Ok(c) = std::ffi::CString::new(path) else {
                continue;
            };
            // SAFETY: a plain structure filled by the call.
            let mut fs: libc::statvfs = unsafe { std::mem::zeroed() };
            // SAFETY: a zero-terminated path and an out structure.
            if unsafe { libc::statvfs(c.as_ptr(), &mut fs) } == 0 {
                let total = fs.f_blocks * fs.f_frsize;
                let free = fs.f_bavail * fs.f_frsize;
                return Usage {
                    used: total.saturating_sub(free),
                    total,
                };
            }
        }
        Usage::default()
    }

    /// Bytes received and sent by the physical interfaces (those with a
    /// device in sysfs: no loopback, bridges, tunnels or EasyTier's own).
    pub fn net_bytes() -> Option<(u64, u64)> {
        let text = fs::read_to_string("/proc/net/dev").ok()?;
        Some(parse_net_dev(&text, |name| {
            fs::exists(format!("/sys/class/net/{name}/device")).unwrap_or(false)
        }))
    }

    /// `net_bytes` from the text of /proc/net/dev, over the interfaces
    /// `physical` accepts.
    pub(super) fn parse_net_dev(text: &str, physical: impl Fn(&str) -> bool) -> (u64, u64) {
        let (mut rx, mut tx) = (0u64, 0u64);
        for line in text.lines().skip(2) {
            let Some((name, counters)) = line.split_once(':') else {
                continue;
            };
            if !physical(name.trim()) {
                continue;
            }
            let v: Vec<u64> = counters
                .split_whitespace()
                .filter_map(|x| x.parse().ok())
                .collect();
            if v.len() >= 9 {
                rx += v[0];
                tx += v[8];
            }
        }
        (rx, tx)
    }

    /// The first system battery's charge, from sysfs.
    pub fn battery() -> Option<Battery> {
        for entry in fs::read_dir("/sys/class/power_supply").ok()?.flatten() {
            let dir = entry.path();
            let read = |f: &str| fs::read_to_string(dir.join(f)).map(|s| s.trim().to_owned());
            if !read("type").is_ok_and(|t| t == "Battery")
                || read("scope").is_ok_and(|s| s == "Device")
            {
                continue;
            }
            let percent = read("capacity").ok()?.parse::<u8>().ok()?.min(100);
            let charging = read("status").is_ok_and(|s| s == "Charging" || s == "Full");
            return Some(Battery { percent, charging });
        }
        None
    }

    pub struct Gpu;
    impl Gpu {
        pub fn open() -> Gpu {
            Gpu
        }
        pub fn load(&mut self) -> Option<f64> {
            None
        }
    }
    pub struct DiskCounters;
    impl DiskCounters {
        pub fn open() -> DiskCounters {
            DiskCounters
        }
        pub fn rates(&mut self) -> Option<super::DiskIo> {
            None
        }
    }
}

#[cfg(not(any(windows, target_os = "macos", target_os = "linux")))]
mod imp {
    use super::{Battery, Usage};
    pub fn cpu_times() -> Option<(u64, u64, u64)> {
        None
    }
    pub fn memory() -> Usage {
        Usage::default()
    }
    pub fn uptime() -> u64 {
        0
    }
    pub fn disk() -> Usage {
        Usage::default()
    }
    pub fn net_bytes() -> Option<(u64, u64)> {
        None
    }
    pub fn battery() -> Option<Battery> {
        None
    }
    pub struct Gpu;
    impl Gpu {
        pub fn open() -> Gpu {
            Gpu
        }
        pub fn load(&mut self) -> Option<f64> {
            None
        }
    }
    pub struct DiskCounters;
    impl DiskCounters {
        pub fn open() -> DiskCounters {
            DiskCounters
        }
        pub fn rates(&mut self) -> Option<super::DiskIo> {
            None
        }
    }
}

#[cfg(all(test, any(windows, target_os = "macos", target_os = "linux")))]
mod tests {
    use super::*;

    /// The numbers a sample holds are this computer's and make sense.
    #[test]
    fn samples_are_plausible() {
        let mut probe = Probe::new();
        // Some work between two samples.
        let busy = Instant::now();
        let mut x = 0u64;
        while busy.elapsed() < Duration::from_millis(300) {
            x = x.wrapping_add(std::hint::black_box(1));
        }
        let s = probe.sample();
        assert!(x > 0);
        assert!((0.0..=100.0).contains(&s.cpu.usage), "{s:?}");
        assert!(s.cpu.cores >= 1);
        assert!(s.memory.total > 0 && s.memory.used > 0 && s.memory.used <= s.memory.total);
        assert!(s.disk.total > 0 && s.disk.used <= s.disk.total);
        assert!(s.uptime_s > 0);
        assert!(s.at > 1_700_000_000_000);
        if let Some(g) = s.gpu {
            assert!((0.0..=100.0).contains(&g.usage));
        }
        if let Some(b) = s.battery {
            assert!(b.percent <= 100);
        }
        // As the `system` message carries it.
        let v = serde_json::to_value(&s).unwrap();
        for key in [
            "at", "uptime_s", "cpu", "memory", "gpu", "disk", "net", "battery",
        ] {
            assert!(v.get(key).is_some(), "{key}");
        }
    }

    /// The procfs parsers read the fields a sample needs and nothing else.
    #[cfg(target_os = "linux")]
    #[test]
    fn procfs_parses() {
        let stat = "cpu  10 2 30 400 5 6 7 8 9 0\ncpu0 1 1 1 1 1 1 1 1 0 0\n";
        assert_eq!(imp::parse_stat(stat), Some((12, 43, 468)));
        assert_eq!(imp::parse_stat("cpu0 1 2 3 4\n"), None);
        assert_eq!(imp::parse_stat("cpu  1 x 3 4\n"), None);
        let mem = "MemTotal:       16000 kB\nMemFree:  1000 kB\nMemAvailable:   6000 kB\n";
        assert_eq!(
            imp::parse_meminfo(mem),
            Usage {
                used: 10000 * 1024,
                total: 16000 * 1024
            }
        );
        // Without MemAvailable nothing counts as used.
        assert_eq!(imp::parse_meminfo("MemTotal: 8 kB\n").used, 0);
        let dev = "Inter-|   Receive\n face |bytes packets\n    lo: 500 5 0 0 0 0 0 0 600 6 0 0 0 0 0 0\n  eth0: 100 1 0 0 0 0 0 0 200 2 0 0 0 0 0 0\nwlan0:10 1 0 0 0 0 0 0 20 2 0 0 0 0 0 0\n";
        assert_eq!(imp::parse_net_dev(dev, |n| n != "lo"), (110, 220));
    }

    /// The host samples at the slow pace only while every watcher asks for
    /// it: one at the usual pace keeps the usual pace for all.
    #[test]
    fn the_slow_pace_needs_every_watcher() {
        for (watchers, slow, every) in [
            (1, 0, SAMPLE_EVERY),
            (1, 1, SLOW_EVERY),
            (2, 1, SAMPLE_EVERY),
            (2, 2, SLOW_EVERY),
        ] {
            assert_eq!(
                pace(watchers, slow),
                every,
                "{watchers} watching, {slow} slow"
            );
        }
    }

    /// Samples come every SAMPLE_EVERY while someone watches, to every
    /// watcher.
    #[test]
    fn samples_come_while_watched() {
        let mut first = watch();
        let mut second = watch();
        let rt = tokio::runtime::Builder::new_current_thread()
            .enable_time()
            .build()
            .unwrap();
        rt.block_on(async {
            for w in [&mut first, &mut second] {
                for _ in 0..2 {
                    tokio::time::timeout(SAMPLE_EVERY * 3, w.samples.changed())
                        .await
                        .expect("a sample in time")
                        .unwrap();
                }
            }
        });
        let a = first.samples.borrow().clone().unwrap();
        let b = second.samples.borrow().clone().unwrap();
        assert!(a.at.abs_diff(b.at) <= SAMPLE_EVERY.as_millis() as u64 * 2);
    }

    /// The services that answer are looked for on the ports the host's user
    /// set (regression: only the standard ports were looked at).
    #[tokio::test]
    async fn services_answer_on_the_ports_set() {
        let open = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let closed = {
            let l = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
            l.local_addr().unwrap().port()
        };
        let ports = crate::access::ServicePorts {
            ssh: Some(closed),
            rdp: Some(closed),
            vnc: Some(open.local_addr().unwrap().port()),
        };
        assert_eq!(listening(ports).await, vec![Service::Vnc]);
    }
}
