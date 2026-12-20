//! The secrets store: one JSON map of secrets, encrypted with
//! XChaCha20-Poly1305 under a random master key that the operating system
//! protects (Windows DPAPI for the user; the macOS login Keychain; the
//! Secret Service's default collection on Linux).
//!
//! Without a working OS store nothing is persisted: secrets live in memory
//! for this run only. An existing store that cannot be decrypted is never
//! overwritten.

use chacha20poly1305::aead::{Aead, KeyInit, Payload};
use chacha20poly1305::{XChaCha20Poly1305, XNonce};
use serde::Serialize;
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::sync::atomic::{AtomicU64, Ordering};
use zeroize::Zeroizing;

const FILE: &str = "secrets.bin";
const AAD: &[u8] = b"kyokai/secrets/v1";
const NONCE_LEN: usize = 24;

/// How secrets are kept in this run.
#[derive(Clone, Copy, Serialize)]
#[serde(rename_all = "kebab-case")]
pub enum Persistence {
    /// Encrypted on disk under an OS-protected key.
    OsStore,
    /// No OS credential store: memory only, gone at exit.
    MemoryOnly,
    /// A store exists but cannot be decrypted (its key is gone); it is left
    /// untouched and this run keeps secrets in memory.
    Unreadable,
    /// The OS store refused its key (macOS: access to the Keychain item was
    /// denied; Linux: the unlock prompt was dismissed or not answered within
    /// a minute); the stored secrets
    /// are left untouched, this run keeps secrets in memory, and opening
    /// again asks again.
    #[cfg_attr(any(windows, target_os = "android"), allow(dead_code))]
    Denied,
}

impl Persistence {
    /// Returns the wire and log name of this persistence state.
    pub fn as_str(self) -> &'static str {
        match self {
            Self::OsStore => "os-store",
            Self::MemoryOnly => "memory-only",
            Self::Unreadable => "unreadable",
            Self::Denied => "denied",
        }
    }
}

/// Whether opening a locked OS credential store may ask the user to unlock it.
#[derive(Clone, Copy, PartialEq, Eq)]
#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
enum UnlockMode {
    /// Ask the OS to unlock when the store is locked (interactive retry).
    Prompt,
    /// Ask unless the Linux desktop session is currently locked (startup).
    PromptIfUnlocked,
    /// Never show an unlock prompt; return `Denied` when locked (background watch).
    Never,
}

/// Every secret by name.
pub type Map = BTreeMap<String, Zeroizing<String>>;

/// The secrets of this installation.
pub struct Secrets {
    map: Mutex<Map>,
    /// Where and with what key to persist; None keeps everything in memory.
    disk: Option<(PathBuf, Zeroizing<[u8; 32]>)>,
    /// Numbers each change, under `map`'s lock, in the order they were made.
    changes: AtomicU64,
    /// The number of the change the file holds: guards the file's writes,
    /// so that an older snapshot never replaces a newer one.
    written: Mutex<u64>,
}

/// Opens the store in state_dir, keyed in the OS store by profile, allowing
/// the OS to prompt when the store is locked.
pub fn open(state_dir: &Path, profile: &str) -> (Secrets, Persistence) {
    open_with(state_dir, profile, UnlockMode::Prompt)
}

/// Opens the store at startup: on Linux, skips the blocking unlock prompt
/// (returning `Denied`) while the desktop session is locked so unattended
/// starts never hang behind a lock screen; identical to `open` elsewhere.
pub fn open_startup(state_dir: &Path, profile: &str) -> (Secrets, Persistence) {
    open_with(state_dir, profile, UnlockMode::PromptIfUnlocked)
}

/// Opens the store on Linux without showing an interactive unlock prompt,
/// returning `Denied` if the Secret Service collection is still locked.
#[cfg(target_os = "linux")]
pub fn open_unlocked(state_dir: &Path, profile: &str) -> (Secrets, Persistence) {
    open_with(state_dir, profile, UnlockMode::Never)
}

#[cfg(target_os = "linux")]
pub use os::{UnlockWatch, watch_unlock};

fn open_with(state_dir: &Path, profile: &str, mode: UnlockMode) -> (Secrets, Persistence) {
    open_keyed(state_dir, os::master_key(state_dir, profile, mode))
}

/// Opens a Linux helper store using the engine's in-process systemd credential.
#[cfg(any(target_os = "linux", test))]
pub fn open_helper(state_dir: &Path, encoded: &str) -> (Secrets, Persistence) {
    use base64::Engine;
    let mut key = Zeroizing::new([0u8; 32]);
    let decoded = base64::engine::general_purpose::STANDARD.decode_slice(encoded, key.as_mut());
    if !matches!(decoded, Ok(32)) {
        return (Secrets::memory(), Persistence::Unreadable);
    }
    open_keyed(state_dir, Ok(key))
}

/// Opens the encrypted map without writing through an unavailable or invalid key.
fn open_keyed(
    state_dir: &Path,
    key: Result<Zeroizing<[u8; 32]>, Persistence>,
) -> (Secrets, Persistence) {
    let path = state_dir.join(FILE);
    let memory = |p| (Secrets::memory(), p);
    let key = match key {
        Ok(key) => key,
        Err(p) => return memory(p),
    };
    let map = match std::fs::read(&path) {
        Ok(data) => match decrypt(&key, &data) {
            Some(map) => map,
            None => return memory(Persistence::Unreadable),
        },
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Map::new(),
        Err(_) => return memory(Persistence::Unreadable),
    };
    (
        Secrets {
            map: Mutex::new(map),
            disk: Some((path, key)),
            changes: AtomicU64::new(0),
            written: Mutex::new(0),
        },
        Persistence::OsStore,
    )
}

impl Secrets {
    /// Reports whether a whole-store commit will write an encrypted file.
    pub fn persistent(&self) -> bool {
        self.disk.is_some()
    }

    /// Returns a copy of the secret stored under name.
    pub fn get(&self, name: &str) -> Option<Zeroizing<String>> {
        self.map.lock().ok()?.get(name).cloned()
    }

    /// The names of the stored secrets.
    pub fn names(&self) -> Vec<String> {
        self.map
            .lock()
            .map(|m| m.keys().cloned().collect())
            .unwrap_or_default()
    }

    /// A store that lives in memory only (tests, and runs without an OS
    /// credential store).
    pub fn memory() -> Self {
        Secrets {
            map: Mutex::new(Map::new()),
            disk: None,
            changes: AtomicU64::new(0),
            written: Mutex::new(0),
        }
    }

    /// Stores a secret and, when the store persists, rewrites the file
    /// atomically.
    pub fn set(&self, name: &str, value: &str) -> Result<(), String> {
        self.write(|map| {
            map.insert(name.to_owned(), Zeroizing::new(value.to_owned()));
        })
    }

    /// Publishes a whole-store replacement only after its disk write succeeds.
    /// Notes: a move must never let a later ordinary write persist a failed clear.
    pub fn replace_all(&self, entries: Map) -> Result<(), String> {
        if let Some((path, key)) = &self.disk {
            let data = encrypt(key, &entries)?;
            let mut map = self.map.lock().map_err(|_| "secrets store poisoned")?;
            let mut written = self.written.lock().map_err(|_| "secrets store poisoned")?;
            write_atomic(path, &data)?;
            *written = self.changes.fetch_add(1, Ordering::Relaxed) + 1;
            *map = entries;
            Ok(())
        } else {
            self.write(|map| *map = entries)
        }
    }

    /// Removes a secret, rewriting the file like `set`.
    pub fn remove(&self, name: &str) -> Result<(), String> {
        self.write(|map| {
            map.remove(name);
        })
    }

    /// Applies `change` to the map and, when the store persists, writes the
    /// map as it stands after it.
    /// Notes: only the change and a copy of the map hold the map's lock (a
    /// reader never waits for the encryption or the disk). The writes are
    /// ordered: a snapshot older than the one in the file is not written,
    /// so the last change always lands last.
    fn write(&self, change: impl FnOnce(&mut Map)) -> Result<(), String> {
        let (number, snapshot) = {
            let mut map = self.map.lock().map_err(|_| "secrets store poisoned")?;
            change(&mut map);
            if self.disk.is_none() {
                return Ok(());
            }
            let number = self.changes.fetch_add(1, Ordering::Relaxed) + 1;
            (number, map.clone())
        };
        let Some((path, key)) = &self.disk else {
            return Ok(());
        };
        let data = encrypt(key, &snapshot)?;
        drop(snapshot);
        let mut written = self.written.lock().map_err(|_| "secrets store poisoned")?;
        if *written > number {
            return Ok(()); // a newer snapshot, with this change, is on disk
        }
        write_atomic(path, &data)?;
        *written = number;
        Ok(())
    }
}

/// Deletes profile's master key from the OS store, for tests that open a
/// real store: the Keychain item outlives the state directory.
/// Returns: whether no key for profile is left outside a state directory.
#[cfg(test)]
pub fn forget_master_key(profile: &str) -> bool {
    #[cfg(any(target_os = "macos", target_os = "linux"))]
    return os::forget(profile);
    #[cfg(not(any(target_os = "macos", target_os = "linux")))]
    {
        // DPAPI keeps the key next to the store; elsewhere there is none.
        let _ = profile;
        true
    }
}

/// Moves an unreadable store aside, so that the next open starts an empty
/// one; nothing is deleted.
/// Returns: the name the old store now has.
pub fn set_aside(state_dir: &Path) -> Result<PathBuf, String> {
    let secs = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or_default();
    let to = state_dir.join(format!("{FILE}.unreadable-{secs}"));
    std::fs::rename(state_dir.join(FILE), &to).map_err(|e| e.to_string())?;
    Ok(to)
}

/// Replaces a file through a private, exclusively created sibling.
/// Notes: never truncate a previous writer's file or follow a link left at the temporary name.
pub fn write_atomic(path: &Path, data: &[u8]) -> Result<(), String> {
    use std::io::Write;
    let mut tmp = path.with_extension("tmp");
    if std::fs::symlink_metadata(&tmp).is_ok_and(|m| m.is_file()) {
        // An interrupted or concurrent write may own the conventional temporary name.
        let suffix = getrandom::u64().map_err(|e| format!("temporary name: {e}"))?;
        tmp = path.with_extension(format!("tmp-{suffix:016x}"));
    }
    let mut opts = std::fs::OpenOptions::new();
    opts.write(true).create_new(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut opts, 0o600);
    let mut file = opts
        .open(&tmp)
        .map_err(|e| format!("create {}: {e}", tmp.display()))?;
    let result = file.write_all(data).and_then(|()| file.sync_all());
    drop(file);
    if let Err(e) = result.and_then(|()| std::fs::rename(&tmp, path)) {
        let _ = std::fs::remove_file(&tmp);
        return Err(format!("replace {}: {e}", path.display()));
    }
    Ok(())
}

fn encrypt(key: &[u8; 32], map: &Map) -> Result<Vec<u8>, String> {
    let plain = Zeroizing::new(
        serde_json::to_vec(
            &map.iter()
                .map(|(k, v)| (k, v.as_str()))
                .collect::<BTreeMap<_, _>>(),
        )
        .map_err(|e| e.to_string())?,
    );
    let mut nonce = [0u8; NONCE_LEN];
    getrandom::fill(&mut nonce).map_err(|e| format!("OS random source: {e}"))?;
    let cipher = XChaCha20Poly1305::new_from_slice(key).map_err(|_| "bad key")?;
    let sealed = cipher
        .encrypt(
            &XNonce::from(nonce),
            Payload {
                msg: &plain,
                aad: AAD,
            },
        )
        .map_err(|_| "encryption failed")?;
    Ok([nonce.as_slice(), &sealed].concat())
}

fn decrypt(key: &[u8; 32], data: &[u8]) -> Option<Map> {
    let (nonce, sealed) = data.split_at_checked(NONCE_LEN)?;
    let cipher = XChaCha20Poly1305::new_from_slice(key).ok()?;
    let nonce: [u8; NONCE_LEN] = nonce.try_into().ok()?;
    let plain = Zeroizing::new(
        cipher
            .decrypt(
                &XNonce::from(nonce),
                Payload {
                    msg: sealed,
                    aad: AAD,
                },
            )
            .ok()?,
    );
    let raw: BTreeMap<String, String> = serde_json::from_slice(&plain).ok()?;
    Some(
        raw.into_iter()
            .map(|(k, v)| (k, Zeroizing::new(v)))
            .collect(),
    )
}

#[cfg(not(target_os = "android"))]
fn new_key() -> Option<Zeroizing<[u8; 32]>> {
    let mut key = Zeroizing::new([0u8; 32]);
    getrandom::fill(key.as_mut()).ok()?;
    Some(key)
}

#[cfg(windows)]
mod os {
    //! The master key as a DPAPI blob (user scope) next to the store.
    use super::{Persistence, UnlockMode, new_key};
    use std::path::Path;
    use windows_sys::Win32::Foundation::LocalFree;
    use windows_sys::Win32::Security::Cryptography::{
        CRYPT_INTEGER_BLOB, CRYPTPROTECT_UI_FORBIDDEN, CryptProtectData, CryptUnprotectData,
    };
    use zeroize::Zeroizing;

    const FILE: &str = "master.key";

    /// Reads the master key, or creates and protects a new one.
    /// Returns: the key, or `MemoryOnly` when DPAPI cannot keep one.
    pub fn master_key(
        state_dir: &Path,
        _profile: &str,
        _mode: UnlockMode,
    ) -> Result<Zeroizing<[u8; 32]>, Persistence> {
        stored(state_dir).ok_or(Persistence::MemoryOnly)
    }

    fn stored(state_dir: &Path) -> Option<Zeroizing<[u8; 32]>> {
        let path = state_dir.join(FILE);
        if let Ok(blob) = std::fs::read(&path) {
            let plain = Zeroizing::new(dpapi(&blob, false)?);
            return Some(Zeroizing::new(plain.as_slice().try_into().ok()?));
        }
        let key = new_key()?;
        std::fs::write(&path, dpapi(key.as_ref(), true)?).ok()?;
        Some(key)
    }

    /// Protects (or unprotects) data for the current user.
    fn dpapi(data: &[u8], protect: bool) -> Option<Vec<u8>> {
        let input = CRYPT_INTEGER_BLOB {
            cbData: data.len() as u32,
            pbData: data.as_ptr() as *mut u8,
        };
        let mut output = CRYPT_INTEGER_BLOB {
            cbData: 0,
            pbData: std::ptr::null_mut(),
        };
        // SAFETY: input points to data.len() readable bytes for the call;
        // output is a valid out-parameter that DPAPI fills with a
        // LocalAlloc'd buffer, freed below.
        let ok = unsafe {
            if protect {
                CryptProtectData(
                    &input,
                    std::ptr::null(),
                    std::ptr::null(),
                    std::ptr::null(),
                    std::ptr::null(),
                    CRYPTPROTECT_UI_FORBIDDEN,
                    &mut output,
                )
            } else {
                CryptUnprotectData(
                    &input,
                    std::ptr::null_mut(),
                    std::ptr::null(),
                    std::ptr::null(),
                    std::ptr::null(),
                    CRYPTPROTECT_UI_FORBIDDEN,
                    &mut output,
                )
            }
        };
        if ok == 0 || output.pbData.is_null() {
            return None;
        }
        // SAFETY: DPAPI returned cbData bytes at pbData.
        let out =
            unsafe { std::slice::from_raw_parts(output.pbData, output.cbData as usize) }.to_vec();
        // SAFETY: pbData was allocated by DPAPI with LocalAlloc.
        unsafe { LocalFree(output.pbData as _) };
        Some(out)
    }
}

#[cfg(target_os = "macos")]
mod os {
    //! The master key as a generic password in the login Keychain.
    use super::{Persistence, UnlockMode, new_key};
    use base64::Engine;
    use base64::engine::general_purpose::STANDARD;
    #[cfg(test)]
    use security_framework::passwords::delete_generic_password;
    use security_framework::passwords::{get_generic_password, set_generic_password};
    use std::path::Path;
    use zeroize::Zeroizing;

    const SERVICE: &str = "com.yuanzhe.kyokai";

    /// The Keychain's answer for an item that does not exist.
    const NOT_FOUND: i32 = -25300; // errSecItemNotFound

    /// Reads the master key, or creates and stores a new one when there is
    /// none.
    /// Returns: the key; `Denied` when the Keychain refused the existing item
    /// (the user denied access; asking again opens it), `MemoryOnly` when it
    /// cannot keep one. An existing item is never replaced.
    /// Side effects: macOS may ask the user to allow access.
    pub fn master_key(
        _state_dir: &Path,
        profile: &str,
        _mode: UnlockMode,
    ) -> Result<Zeroizing<[u8; 32]>, Persistence> {
        let account = account(profile);
        match get_generic_password(SERVICE, &account) {
            Ok(text) => {
                let raw = Zeroizing::new(
                    STANDARD
                        .decode(&text)
                        .map_err(|_| Persistence::Unreadable)?,
                );
                return Ok(Zeroizing::new(
                    raw.as_slice()
                        .try_into()
                        .map_err(|_| Persistence::Unreadable)?,
                ));
            }
            Err(e) if e.code() != NOT_FOUND => return Err(Persistence::Denied),
            Err(_) => {}
        }
        let key = new_key().ok_or(Persistence::MemoryOnly)?;
        let text = Zeroizing::new(STANDARD.encode(key.as_ref()));
        set_generic_password(SERVICE, &account, text.as_bytes())
            .map_err(|_| Persistence::MemoryOnly)?;
        Ok(key)
    }

    /// The Keychain account that holds profile's master key.
    fn account(profile: &str) -> String {
        if profile.is_empty() {
            "master-key".to_owned()
        } else {
            format!("master-key.{profile}")
        }
    }

    /// Deletes profile's Keychain item.
    /// Returns: whether the item is gone.
    #[cfg(test)]
    pub fn forget(profile: &str) -> bool {
        let account = account(profile);
        let _ = delete_generic_password(SERVICE, &account);
        matches!(get_generic_password(SERVICE, &account), Err(e) if e.code() == NOT_FOUND)
    }
}

#[cfg(target_os = "linux")]
mod os {
    //! The master key as an item in the Secret Service's default collection
    //! (GNOME Keyring, KWallet), found by its service and account attributes;
    //! for root (the helper), which has no Secret Service, sealed by
    //! `systemd-creds` (the host's key, and the TPM where there is one) in
    //! the state folder.
    use super::{Persistence, UnlockMode, new_key};
    use base64::Engine;
    use base64::engine::general_purpose::STANDARD;
    use futures_util::StreamExt;
    use secret_service::{Collection, EncryptionType, Error, SecretService};
    use std::collections::HashMap;
    use std::path::Path;
    use std::sync::Arc;
    use std::time::Duration;
    use zbus::{ObjectPath, OwnedVariant, Structure};
    use zeroize::Zeroizing;

    const SERVICE: &str = "com.yuanzhe.kyokai";
    const SS_BUS: &str = "org.freedesktop.secrets";
    const SS_DEFAULT_ALIAS: &str = "/org/freedesktop/secrets/aliases/default";
    const SS_COLLECTION_IFACE: &str = "org.freedesktop.Secret.Collection";
    const PROPS_IFACE: &str = "org.freedesktop.DBus.Properties";
    /// Timeout for checking whether the desktop session is locked at startup.
    const LOCK_CHECK_WAIT: Duration = Duration::from_secs(2);
    /// Fallback interval for checking whether the default collection unlocked
    /// (in addition to D-Bus `PropertiesChanged` signals).
    const WATCH_POLL: Duration = Duration::from_secs(15);

    /// Reports whether opening a locked Secret Service collection should invoke
    /// an interactive unlock prompt under `mode` and `session_locked`.
    pub(super) fn should_prompt_unlock(mode: UnlockMode, session_locked: bool) -> bool {
        match mode {
            UnlockMode::Prompt => true,
            UnlockMode::PromptIfUnlocked => !session_locked,
            UnlockMode::Never => false,
        }
    }

    /// Reports whether a `PropertiesChanged` signal reports that a Secret
    /// Service collection became unlocked.
    pub(super) fn is_unlock_event(iface: &str, locked: Option<bool>) -> bool {
        iface == SS_COLLECTION_IFACE && locked == Some(false)
    }

    /// Reads the master key, or creates and stores a new one when there is
    /// none.
    /// Inputs: `mode` controls whether a locked default collection may trigger
    /// an interactive unlock prompt.
    /// Returns: the key; `Denied` when the collection is locked and prompting
    /// is skipped, the user dismissed the unlock prompt, or nothing answered
    /// within WAIT; `MemoryOnly` when no Secret Service is there or it
    /// cannot keep one; `Unreadable` when the item holds no key. An existing
    /// item is never replaced.
    /// Side effects: when prompting is allowed, the desktop may ask the user
    /// to unlock the keyring (WAIT at most; no answer in time is `Denied`).
    pub fn master_key(
        state_dir: &Path,
        profile: &str,
        mode: UnlockMode,
    ) -> Result<Zeroizing<[u8; 32]>, Persistence> {
        // SAFETY: geteuid has no preconditions.
        if unsafe { libc::geteuid() } == 0 {
            // The Go host handles systemd-creds. No supplied key means it failed.
            return Err(
                if matches!(state_dir.join("master.cred").try_exists(), Ok(false))
                    && matches!(state_dir.join(super::FILE).try_exists(), Ok(false))
                {
                    Persistence::MemoryOnly
                } else {
                    Persistence::Unreadable
                },
            );
        }
        let account = account(profile);
        run(async move {
            let ss = SecretService::connect(EncryptionType::Dh)
                .await
                .map_err(|_| Persistence::MemoryOnly)?;
            let collection = default_collection(&ss, mode).await?;
            let attrs = attributes(&account);
            let found = collection
                .search_items(attrs.clone())
                .await
                .map_err(|_| Persistence::MemoryOnly)?;
            if let Some(item) = found.first() {
                let text = Zeroizing::new(item.get_secret().await.map_err(denied)?);
                let raw = Zeroizing::new(
                    STANDARD
                        .decode(text.as_slice())
                        .map_err(|_| Persistence::Unreadable)?,
                );
                return Ok(Zeroizing::new(
                    raw.as_slice()
                        .try_into()
                        .map_err(|_| Persistence::Unreadable)?,
                ));
            }
            let key = new_key().ok_or(Persistence::MemoryOnly)?;
            let text = Zeroizing::new(STANDARD.encode(key.as_ref()));
            collection
                .create_item("Kyokai", attrs, text.as_bytes(), false, "text/plain")
                .await
                .map_err(|_| Persistence::MemoryOnly)?;
            Ok(key)
        })
        // No answer in time counts as refused: opening again asks again.
        .unwrap_or(Err(Persistence::Denied))
    }

    /// The default collection, unlocked when `mode` permits prompting.
    /// Returns: `Denied` when locked and prompting is skipped or refused,
    /// `MemoryOnly` when there is no default collection.
    async fn default_collection<'a>(
        ss: &'a SecretService<'a>,
        mode: UnlockMode,
    ) -> Result<Collection<'a>, Persistence> {
        let collection = ss
            .get_default_collection()
            .await
            .map_err(|_| Persistence::MemoryOnly)?;
        if collection
            .is_locked()
            .await
            .map_err(|_| Persistence::MemoryOnly)?
        {
            let locked = matches!(mode, UnlockMode::PromptIfUnlocked) && session_locked().await;
            if !should_prompt_unlock(mode, locked) {
                return Err(Persistence::Denied);
            }
            collection.unlock().await.map_err(denied)?;
        }
        Ok(collection)
    }

    /// Reads one D-Bus property via `org.freedesktop.DBus.Properties.Get`.
    async fn dbus_prop(
        conn: &zbus::Connection,
        dest: &str,
        path: &str,
        iface: &str,
        prop: &str,
    ) -> Option<OwnedVariant> {
        let reply = conn
            .call_method(Some(dest), path, Some(PROPS_IFACE), "Get", &(iface, prop))
            .await
            .ok()?;
        reply.body().deserialize::<OwnedVariant>().ok()
    }

    /// Reports whether the default Secret Service collection is currently
    /// locked, returning `None` when the service cannot be queried.
    async fn default_collection_is_locked(conn: &zbus::Connection) -> Option<bool> {
        let val = dbus_prop(
            conn,
            SS_BUS,
            SS_DEFAULT_ALIAS,
            SS_COLLECTION_IFACE,
            "Locked",
        )
        .await?;
        val.downcast_ref::<bool>().ok()
    }

    /// Reports whether the active desktop session for the current user is
    /// currently locked (checked via logind's `seat0` `ActiveSession`
    /// `LockedHint` and `org.gnome.ScreenSaver.GetActive`).
    /// Notes: bounded by `LOCK_CHECK_WAIT`; returns `false` on error so
    /// systems without logind/GNOME still prompt normally.
    async fn session_locked() -> bool {
        tokio::time::timeout(LOCK_CHECK_WAIT, async {
            // SAFETY: geteuid has no preconditions.
            let uid = unsafe { libc::geteuid() };
            if logind_session_locked(uid).await == Some(true) {
                return true;
            }
            gnome_screensaver_active().await == Some(true)
        })
        .await
        .unwrap_or(false)
    }

    async fn logind_session_locked(uid: u32) -> Option<bool> {
        const LOGIN1: &str = "org.freedesktop.login1";
        let conn = zbus::Connection::system().await.ok()?;
        let active = dbus_prop(
            &conn,
            LOGIN1,
            "/org/freedesktop/login1/seat/seat0",
            "org.freedesktop.login1.Seat",
            "ActiveSession",
        )
        .await?;
        let s = Structure::try_from(active).ok()?;
        let fields = s.fields();
        let id = fields.first()?.downcast_ref::<&str>().ok()?;
        let path = fields.get(1)?.downcast_ref::<ObjectPath<'_>>().ok()?;
        if id.is_empty() || path.as_str() == "/" {
            return None;
        }
        let user = dbus_prop(
            &conn,
            LOGIN1,
            path.as_str(),
            "org.freedesktop.login1.Session",
            "User",
        )
        .await?;
        let us = Structure::try_from(user).ok()?;
        let session_uid = us.fields().first()?.downcast_ref::<u32>().ok()?;
        if session_uid != uid {
            return None;
        }
        let locked = dbus_prop(
            &conn,
            LOGIN1,
            path.as_str(),
            "org.freedesktop.login1.Session",
            "LockedHint",
        )
        .await?;
        locked.downcast_ref::<bool>().ok()
    }

    async fn gnome_screensaver_active() -> Option<bool> {
        let conn = zbus::Connection::session().await.ok()?;
        let reply = conn
            .call_method(
                Some("org.gnome.ScreenSaver"),
                "/org/gnome/ScreenSaver",
                Some("org.gnome.ScreenSaver"),
                "GetActive",
                &(),
            )
            .await
            .ok()?;
        reply.body().deserialize::<bool>().ok()
    }

    /// Guard for the background Secret Service unlock watcher; dropping it
    /// signals the watcher thread to exit without blocking (safe to drop while
    /// holding core locks).
    pub struct UnlockWatch {
        _stop: tokio::sync::oneshot::Sender<()>,
    }

    /// Starts a background watcher for the Secret Service's default collection
    /// unlocking and invokes `on_unlock` (without prompting) when `Locked`
    /// transitions to `false` or is observed `false`.
    /// Returns: a guard whose drop stops the watcher, or `None` for root (the
    /// helper uses `systemd-creds`) or if the watcher thread cannot start.
    /// Notes: `on_unlock` returns `true` once watching can stop (the store
    /// reopened or the core stopped).
    pub fn watch_unlock(
        on_unlock: impl Fn() -> bool + Send + Sync + 'static,
    ) -> Option<UnlockWatch> {
        // SAFETY: geteuid has no preconditions.
        if unsafe { libc::geteuid() } == 0 {
            return None;
        }
        let (stop, rx) = tokio::sync::oneshot::channel();
        let on_unlock = Arc::new(on_unlock);
        let spawned = std::thread::Builder::new()
            .name("kyokai-store-watch".into())
            .spawn(move || {
                let Ok(rt) = tokio::runtime::Builder::new_current_thread()
                    .enable_all()
                    .build()
                else {
                    return;
                };
                rt.block_on(watch_loop(rx, on_unlock));
            });
        spawned.ok().map(|_| UnlockWatch { _stop: stop })
    }

    async fn try_reopen(on_unlock: &Arc<dyn Fn() -> bool + Send + Sync>) -> bool {
        let f = Arc::clone(on_unlock);
        tokio::task::spawn_blocking(move || f())
            .await
            .unwrap_or(true)
    }

    async fn watch_loop(
        mut stop: tokio::sync::oneshot::Receiver<()>,
        on_unlock: Arc<dyn Fn() -> bool + Send + Sync>,
    ) {
        let Ok(rule) = zbus::MatchRule::builder()
            .msg_type(zbus::message::Type::Signal)
            .sender(SS_BUS)
            .interface(PROPS_IFACE)
            .member("PropertiesChanged")
            .build()
        else {
            return;
        };
        loop {
            let conn = tokio::select! {
                _ = &mut stop => return,
                c = zbus::Connection::session() => c,
            };
            let Ok(conn) = conn else {
                tokio::select! {
                    _ = &mut stop => return,
                    _ = tokio::time::sleep(WATCH_POLL) => continue,
                }
            };
            // Subscribe before querying `Locked` so an unlock right after the
            // check cannot be missed.
            let stream = tokio::select! {
                _ = &mut stop => return,
                s = zbus::MessageStream::for_match_rule(rule.clone(), &conn, None) => s,
            };
            let Ok(mut stream) = stream else {
                tokio::select! {
                    _ = &mut stop => return,
                    _ = tokio::time::sleep(WATCH_POLL) => continue,
                }
            };
            if default_collection_is_locked(&conn).await == Some(false)
                && try_reopen(&on_unlock).await
            {
                return;
            }
            let mut poll = tokio::time::interval(WATCH_POLL);
            poll.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
            poll.tick().await; // skip immediate tick; just checked above
            loop {
                tokio::select! {
                    _ = &mut stop => return,
                    msg = stream.next() => match msg {
                        Some(Ok(m)) => {
                            let body = m.body();
                            let unlocked = body
                                .deserialize::<(String, HashMap<String, OwnedVariant>, Vec<String>)>()
                                .ok()
                                .is_some_and(|(iface, changed, _)| {
                                    let locked = changed
                                        .get("Locked")
                                        .and_then(|v| v.downcast_ref::<bool>().ok());
                                    is_unlock_event(&iface, locked)
                                });
                            if unlocked && try_reopen(&on_unlock).await {
                                return;
                            }
                        }
                        Some(Err(_)) | None => break,
                    },
                    _ = poll.tick() => {
                        if default_collection_is_locked(&conn).await == Some(false)
                            && try_reopen(&on_unlock).await
                        {
                            return;
                        }
                    }
                }
            }
            tokio::select! {
                _ = &mut stop => return,
                _ = tokio::time::sleep(WATCH_POLL) => {}
            }
        }
    }

    /// Maps a refused unlock to `Denied`, anything else to `MemoryOnly`.
    fn denied(e: Error) -> Persistence {
        match e {
            Error::Prompt | Error::Locked => Persistence::Denied,
            _ => Persistence::MemoryOnly,
        }
    }

    /// The account that holds profile's master key.
    fn account(profile: &str) -> String {
        if profile.is_empty() {
            "master-key".to_owned()
        } else {
            format!("master-key.{profile}")
        }
    }

    /// The attributes that find profile's item.
    fn attributes(account: &str) -> HashMap<&str, &str> {
        HashMap::from([("service", SERVICE), ("account", account)])
    }

    /// How long the Secret Service, and a person at its unlock prompt, may
    /// take: a keyring that prompts where nobody can answer (a headless
    /// session) would otherwise hold the engine's start for good.
    const WAIT: std::time::Duration = std::time::Duration::from_secs(60);

    /// Runs f to completion, WAIT at most, on a runtime of its own in a
    /// thread of its own, so a caller already inside a tokio runtime does not
    /// nest one.
    /// Returns: f's result, or None when the runtime could not start or the
    /// time ran out.
    fn run<T: Send + 'static>(
        f: impl std::future::Future<Output = T> + Send + 'static,
    ) -> Option<T> {
        std::thread::spawn(move || {
            let rt = tokio::runtime::Builder::new_current_thread()
                .enable_all()
                .build()
                .ok()?;
            // The timer belongs to the runtime: made inside it.
            rt.block_on(async move { tokio::time::timeout(WAIT, f).await })
                .ok()
        })
        .join()
        .ok()
        .flatten()
    }

    /// Deletes profile's item.
    /// Returns: whether no item is left.
    #[cfg(test)]
    pub fn forget(profile: &str) -> bool {
        let account = account(profile);
        run(async move {
            let Ok(ss) = SecretService::connect(EncryptionType::Dh).await else {
                return true; // no Secret Service, nothing kept
            };
            let Ok(found) = ss.search_items(attributes(&account)).await else {
                return false;
            };
            for item in found.unlocked.iter().chain(found.locked.iter()) {
                let _ = item.delete().await;
            }
            matches!(ss.search_items(attributes(&account)).await,
                Ok(f) if f.unlocked.is_empty() && f.locked.is_empty())
        })
        .unwrap_or(false)
    }
}

#[cfg(target_os = "android")]
mod os {
    //! The key the app keeps under the Android Keystore and passes as the
    //! core starts (`crate::android`); without one, memory only.
    use super::{Persistence, UnlockMode};
    use std::path::Path;
    use zeroize::Zeroizing;

    pub fn master_key(
        _state_dir: &Path,
        _profile: &str,
        _mode: UnlockMode,
    ) -> Result<Zeroizing<[u8; 32]>, Persistence> {
        crate::android::master_key().ok_or(Persistence::MemoryOnly)
    }
}

#[cfg(not(any(
    windows,
    target_os = "macos",
    target_os = "linux",
    target_os = "android"
)))]
mod os {
    //! No supported OS credential store.
    use super::{Persistence, UnlockMode};
    use std::path::Path;
    use zeroize::Zeroizing;

    pub fn master_key(
        _state_dir: &Path,
        _profile: &str,
        _mode: UnlockMode,
    ) -> Result<Zeroizing<[u8; 32]>, Persistence> {
        Err(Persistence::MemoryOnly)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// An interrupted rebuild must leave a parked destination unable to serve the copied identity.
    #[test]
    fn move_keeps_marker_until_reopen() {
        let dir = std::env::temp_dir().join(format!("kyokai-reopen-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let src = Secrets::memory();
        let id = crate::identity::Identity::load_or_create(&src)
            .unwrap()
            .device_id();
        let doc = crate::backup::export_store(&src, Vec::new(), &dir, "test").unwrap();
        let marker = dir.join(crate::backup::MOVED_MARKER);
        std::fs::write(&marker, r#"{"to":"user"}"#).unwrap();
        let open = || open_keyed(&dir, Ok(Zeroizing::new([1u8; 32]))).0;
        crate::import_core_store(&open(), &dir, &doc, "test", false).unwrap();
        let reopened = open();
        assert_eq!(
            crate::identity::Identity::load_or_create(&reopened)
                .unwrap()
                .device_id(),
            id
        );
        let expected = src.get("device_key").unwrap();
        assert!(crate::backup::finish_import(&reopened, &dir, "different").is_err());
        assert!(crate::backup::finish_import(&src, &dir, &expected).is_err());
        assert!(
            marker.is_file(),
            "the destination lost its marker before reopening the encrypted file"
        );
        crate::backup::finish_import(&reopened, &dir, &expected).unwrap();
        assert!(!marker.exists());
        std::fs::remove_dir_all(dir).unwrap();
    }

    /// A helper can reopen its encrypted file with the host-supplied 32-byte key only.
    #[test]
    fn helper_key_reopens_store_without_credential_access() {
        use base64::Engine;
        let dir = std::env::temp_dir().join(format!("kyokai-key-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let encoded = base64::engine::general_purpose::STANDARD.encode([1u8; 32]);
        let (first, p) = open_helper(&dir, &encoded);
        assert!(matches!(p, Persistence::OsStore));
        first.set("sample", "value").unwrap();
        let (second, _) = open_helper(&dir, &encoded);
        assert_eq!(second.get("sample").unwrap().as_str(), "value");
        assert!(matches!(open_helper(&dir, "").1, Persistence::Unreadable));
        std::fs::remove_dir_all(dir).unwrap();
    }

    /// A failed clear rolls back the marker and any removed state files.
    #[test]
    fn move_refuses_false_parking_on_write_error() {
        let dir = std::env::temp_dir().join(format!("kyokai-park-error-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let path = dir.join(FILE);
        let mut secrets = Secrets::memory();
        secrets.disk = Some((path.clone(), Zeroizing::new([1u8; 32])));
        secrets.set("device_key", "original").unwrap();
        std::fs::create_dir(path.with_extension("tmp")).unwrap();
        std::fs::write(dir.join("device.json"), "original").unwrap();
        assert!(crate::backup::clear_store(&secrets, &dir, "helper", "1").is_err());
        let parked = dir.join(crate::backup::MOVED_MARKER).exists();
        assert_eq!(
            std::fs::read_to_string(dir.join("device.json")).unwrap(),
            "original"
        );
        std::fs::remove_dir_all(dir).unwrap();
        assert!(!parked, "a failed clear parked the source");
    }

    /// A failed commit preserves the last in-memory and encrypted versions.
    #[test]
    fn move_refuses_failed_store_commit() {
        let dir = std::env::temp_dir().join(format!("kyokai-failed-move-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let path = dir.join(FILE);
        let mut secrets = Secrets::memory();
        secrets.disk = Some((path.clone(), Zeroizing::new([1u8; 32])));
        secrets.set("device_key", "original").unwrap();
        let saved = std::fs::read(&path).unwrap();
        std::fs::create_dir(path.with_extension("tmp")).unwrap();
        assert!(secrets.replace_all(Map::new()).is_err());
        assert_eq!(std::fs::read(path).unwrap(), saved);
        std::fs::remove_dir_all(dir).unwrap();
        assert!(
            secrets.get("device_key").is_some(),
            "failed clear lost source in memory"
        );
    }

    #[test]
    fn sealed_maps_round_trip_and_reject_tampering() {
        let key = [9u8; 32];
        let mut map = Map::new();
        map.insert("device_key".into(), Zeroizing::new("abc".into()));
        let mut data = encrypt(&key, &map).unwrap();
        assert_eq!(decrypt(&key, &data).unwrap()["device_key"].as_str(), "abc");
        assert!(decrypt(&[8u8; 32], &data).is_none());
        let last = data.len() - 1;
        data[last] ^= 1;
        assert!(decrypt(&key, &data).is_none());
    }

    /// With a Secret Service the store reopens with what was saved and its
    /// item is removed after; without one (CI) nothing reaches the disk.
    #[cfg(target_os = "linux")]
    #[test]
    fn the_secret_service_keeps_the_key_or_nothing_persists() {
        let dir = std::env::temp_dir().join(format!("kyokai-ss-{}", std::process::id()));
        let profile = format!("test-ss-{}", std::process::id());
        std::fs::create_dir_all(&dir).unwrap();
        let (secrets, persistence) = open(&dir, &profile);
        match persistence {
            Persistence::OsStore => {
                secrets.set("device_key", "abc").unwrap();
                let (again, p) = open(&dir, &profile);
                assert!(matches!(p, Persistence::OsStore));
                assert_eq!(again.get("device_key").unwrap().as_str(), "abc");
            }
            Persistence::MemoryOnly => {
                secrets.set("device_key", "abc").unwrap();
                assert!(
                    !dir.join(FILE).exists(),
                    "a secret was written without a key store"
                );
            }
            _ => panic!("unexpected persistence"),
        }
        assert!(
            forget_master_key(&profile),
            "the Secret Service item remains"
        );
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// Writes from many threads, encrypted outside the map's lock, still
    /// leave the last change on disk: the file holds the map as it stands.
    #[test]
    fn concurrent_writes_leave_the_last_change_on_disk() {
        let dir = std::env::temp_dir().join(format!("kyokai-writes-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let key = Zeroizing::new([7u8; 32]);
        let secrets = Secrets {
            map: Mutex::new(Map::new()),
            disk: Some((dir.join(FILE), key.clone())),
            changes: AtomicU64::new(0),
            written: Mutex::new(0),
        };
        std::thread::scope(|s| {
            for t in 0..8 {
                let secrets = &secrets;
                s.spawn(move || {
                    for i in 0..40 {
                        secrets.set(&format!("t{t}"), &i.to_string()).unwrap();
                        if i % 7 == 0 {
                            secrets.remove("gone").unwrap();
                            secrets.set("gone", "x").unwrap();
                        }
                    }
                });
            }
        });
        let on_disk = decrypt(&key, &std::fs::read(dir.join(FILE)).unwrap()).unwrap();
        let in_memory = secrets.map.lock().unwrap().clone();
        assert_eq!(on_disk, in_memory);
        assert!((0..8).all(|t| on_disk[&format!("t{t}")].as_str() == "39"));
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// Starting over keeps an unreadable store: it is renamed, byte for
    /// byte, and nothing is left under the store's own name.
    #[test]
    fn an_unreadable_store_is_set_aside_untouched() {
        let dir = std::env::temp_dir().join(format!("kyokai-aside-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join(FILE), b"sealed").unwrap();
        let aside = set_aside(&dir).unwrap();
        assert!(!dir.join(FILE).exists());
        assert_eq!(std::fs::read(&aside).unwrap(), b"sealed");
        assert!(set_aside(&dir).is_err(), "nothing left to set aside");
        std::fs::remove_dir_all(&dir).unwrap();
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn unlock_prompt_and_signal_rules() {
        for (mode, locked, want) in [
            (UnlockMode::Prompt, false, true),
            (UnlockMode::Prompt, true, true),
            (UnlockMode::PromptIfUnlocked, false, true),
            (UnlockMode::PromptIfUnlocked, true, false),
            (UnlockMode::Never, false, false),
            (UnlockMode::Never, true, false),
        ] {
            assert_eq!(os::should_prompt_unlock(mode, locked), want);
        }
        for (iface, locked, want) in [
            ("org.freedesktop.Secret.Collection", Some(false), true),
            ("org.freedesktop.Secret.Collection", Some(true), false),
            ("org.freedesktop.Secret.Collection", None, false),
            ("org.freedesktop.Secret.Item", Some(false), false),
        ] {
            assert_eq!(os::is_unlock_event(iface, locked), want);
        }
    }
}
