//! Identity backup, restore and reset (doc/en-us/security.md): the device
//! key and everything bound to it travel in a file encrypted under a
//! passphrase, never in the clear.

use crate::store::Secrets;
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use chacha20poly1305::aead::{Aead, KeyInit, Payload};
use chacha20poly1305::{XChaCha20Poly1305, XNonce};
use opaque_ke::argon2::{Algorithm, Argon2, Params, Version};
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::path::Path;
use zeroize::Zeroizing;

/// The secrets that make up a device's identity: its key and what is bound
/// to it (the password records use the key; the trusted devices and known
/// hosts were decided by this identity).
pub const IDENTITY_SECRETS: &[&str] = &[
    "device_key",
    "device_pq_key",
    "opaque_setup",
    "opaque_permanent",
    "trusted_devices",
    "known_hosts",
];
const FORMAT: &str = "kyokai-identity";
const VERSION: u32 = 1;
const AAD: &[u8] = b"kyokai/identity-backup/v1";
/// Shortest passphrase accepted for a backup.
pub const MIN_PASSPHRASE: usize = 10;
/// Argon2id cost for backups: 64 MiB, 3 passes (a backup is opened rarely).
#[cfg(not(test))]
const KDF_M: u32 = 64 * 1024;
#[cfg(not(test))]
const KDF_T: u32 = 3;
// Tests check the format and the checks, not the cost: keep them quick.
#[cfg(test)]
const KDF_M: u32 = 64;
#[cfg(test)]
const KDF_T: u32 = 1;

#[derive(Serialize, Deserialize)]
struct Kdf {
    alg: String,
    m: u32,
    t: u32,
    p: u32,
    salt: String,
}

#[derive(Serialize, Deserialize)]
struct File {
    format: String,
    version: u32,
    kdf: Kdf,
    nonce: String,
    data: String,
}

/// Writes the identity into a passphrase-protected backup document.
/// Returns: the document (JSON text) for the host to save.
pub fn export(secrets: &Secrets, passphrase: &str) -> Result<String, String> {
    if passphrase.chars().count() < MIN_PASSPHRASE {
        return Err(format!(
            "the passphrase needs at least {MIN_PASSPHRASE} characters"
        ));
    }
    let entries: BTreeMap<String, Zeroizing<String>> = IDENTITY_SECRETS
        .iter()
        .filter_map(|name| secrets.get(name).map(|v| (name.to_string(), v)))
        .collect();
    if !entries.contains_key("device_key") {
        return Err("there is no identity to back up".into());
    }
    seal(&entries, passphrase, FORMAT, AAD)
}

/// Replaces this device's identity with the one in a backup document.
/// Side effects: rewrites the identity's secrets (absent ones are removed);
/// the caller restarts the core so the new identity takes effect.
/// Notes: the document is checked completely before anything is written.
pub fn import(secrets: &Secrets, document: &str, passphrase: &str) -> Result<(), String> {
    let entries = open(document, passphrase, FORMAT, AAD)?;
    check_identity(&entries, |k| IDENTITY_SECRETS.contains(&k))?;
    for name in IDENTITY_SECRETS {
        match entries.get(*name) {
            Some(v) => secrets.set(name, v)?,
            None => secrets.remove(name)?,
        }
    }
    Ok(())
}

/// What a 0.3/0.4.0 move document (version 1) carried besides the identity;
/// version 2 carries the whole store.
const MOVE_SECRETS_V1: &[&str] = &["network"];

/// Whether a secret's name is an AI source's key.
fn is_ai_key(name: &str) -> bool {
    name.starts_with("ai.") && name.ends_with(".key")
}

/// The state files a move carries (version 1 carried the first two).
const MOVE_FILES: &[&str] = &["device.json", "ai.json", "ai-tasks.json"];
const MOVE_FILES_V1: &[&str] = &["device.json", "ai.json"];
const MOVE_FORMAT: &str = "kyokai-move";
const MOVE_AAD: &[u8] = b"kyokai/store-move/v1";
/// Version 2: the whole store and every state file; the importer replaces
/// everything it holds.
const MOVE_VERSION: u32 = 2;
/// The marker a moved-out engine leaves in its state folder.
pub const MOVED_MARKER: &str = "moved.json";

/// Distinguishes a missing move file from a link, a directory or a failed lookup.
fn move_file(path: &Path) -> Result<bool, String> {
    match std::fs::symlink_metadata(path) {
        Ok(meta) if meta.is_file() => Ok(true),
        Ok(_) => Err(format!("not a regular file: {}", path.display())),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(false),
        Err(e) => Err(format!("inspect {}: {e}", path.display())),
    }
}

/// Removes an optional file, propagating errors that would leave stale state after import.
fn remove_move_file(path: &Path) -> Result<(), String> {
    match std::fs::remove_file(path) {
        Ok(()) => Ok(()),
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(e) => Err(format!("remove {}: {e}", path.display())),
    }
}

/// Seals this engine's whole store for another engine of the same device
/// (a run-mode change, doc/en-us/run-modes.md): every secret (the identity,
/// networks, passwords and settings, saved sign-ins, keys, AI keys), the
/// connection history held in memory under No logs, and the state files.
/// Inputs: `held` — history entries kept in memory (`Access::held_history`).
/// Returns: the document; `passphrase` is a one-time secret of the caller.
pub fn export_store(
    secrets: &Secrets,
    held: Vec<(String, Zeroizing<String>)>,
    state_dir: &Path,
    passphrase: &str,
) -> Result<String, String> {
    let mut entries: BTreeMap<String, Zeroizing<String>> = secrets
        .names()
        .into_iter()
        .filter_map(|name| secrets.get(&name).map(|v| (name, v)))
        .collect();
    entries.extend(held);
    if !entries.contains_key("device_key") {
        return Err("there is no identity to move".into());
    }
    for f in MOVE_FILES {
        let path = state_dir.join(f);
        if move_file(&path)? {
            let text = std::fs::read_to_string(path).map_err(|e| format!("read {f}: {e}"))?;
            entries.insert(format!("file:{f}"), Zeroizing::new(text));
        }
    }
    seal_version(&entries, passphrase, MOVE_FORMAT, MOVE_AAD, MOVE_VERSION)
}

/// Whether a store holds more than a bare identity: anything a person set
/// up or this device learned, which a move must not silently replace.
pub fn has_history(secrets: &Secrets) -> bool {
    secrets.names().iter().any(|n| {
        matches!(
            n.as_str(),
            "trusted_devices"
                | "known_hosts"
                | "networks"
                | "network"
                | "opaque_permanent"
                | "login_keys"
                | "authorized_keys"
        ) || is_ai_key(n)
            || n.starts_with("saved_password.")
            || n.starts_with("saved.")
    })
}

/// Takes over a store another engine of this device sealed.
/// Inputs: `replace` — the person chose to replace an identity of this
/// engine that differs from the document's and has history.
/// Side effects: a version 2 document replaces the whole store in one
/// write and every state file (absent ones are removed); version 1 replaces
/// what it carried. The caller reopens the store before `finish_import` releases the marker.
/// Notes: the document is checked completely before anything is written;
/// another identity with history is refused unless `replace`.
pub fn import_store(
    secrets: &Secrets,
    state_dir: &Path,
    document: &str,
    passphrase: &str,
    replace: bool,
) -> Result<(), String> {
    let (version, mut entries) = open_versioned(
        document,
        passphrase,
        MOVE_FORMAT,
        MOVE_AAD,
        &[1, MOVE_VERSION],
    )?;
    let files: &[&str] = if version == 1 {
        MOVE_FILES_V1
    } else {
        MOVE_FILES
    };
    check_identity(&entries, |k| {
        if let Some(f) = k.strip_prefix("file:") {
            return files.contains(&f);
        }
        version == MOVE_VERSION
            || IDENTITY_SECRETS.contains(&k)
            || MOVE_SECRETS_V1.contains(&k)
            || is_ai_key(k)
    })?;
    if !replace
        && let Some(mine) = secrets.get("device_key")
        && entries
            .get("device_key")
            .is_some_and(|theirs| theirs.as_str() != mine.as_str())
        && has_history(secrets)
    {
        return Err("another identity with its own settings is here".into());
    }
    move_file(&state_dir.join(MOVED_MARKER))?;
    if version == 1 {
        // Keep the names the old format never carried, committing the merged map once.
        for name in secrets.names() {
            let carried = IDENTITY_SECRETS.contains(&name.as_str())
                || MOVE_SECRETS_V1.contains(&name.as_str())
                || is_ai_key(&name);
            if !carried && let Some(value) = secrets.get(&name) {
                entries.insert(name, value);
            }
        }
    }
    commit_move(secrets, state_dir, files, entries, None)
}

/// Releases a parked destination only after the encrypted store reopens with the imported identity.
pub fn finish_import(secrets: &Secrets, dir: &Path, expected: &str) -> Result<(), String> {
    if !secrets.persistent()
        || secrets
            .get("device_key")
            .is_none_or(|key| key.as_str() != expected)
    {
        return Err("could not reopen the imported identity".into());
    }
    remove_move_file(&dir.join(MOVED_MARKER))
}

/// Forgets everything once the other engine holds it, so one identity is
/// never served by two engines, and leaves a marker saying where it went.
/// Inputs: `to` — "helper" or "user"; `device_id` — the identity moved.
/// Side effects: empties the store, removes the state files, writes
/// `moved.json`; the caller stops the engine.
pub fn clear_store(
    secrets: &Secrets,
    state_dir: &Path,
    to: &str,
    device_id: &str,
) -> Result<(), String> {
    let marker_path = state_dir.join(MOVED_MARKER);
    if move_file(&marker_path)? {
        return Err("source already parked".into());
    }
    let marker = serde_json::json!({
        "to": to,
        "device_id": device_id,
        "at": std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .map(|d| d.as_secs())
            .unwrap_or(0),
    });
    commit_move(
        secrets,
        state_dir,
        MOVE_FILES,
        BTreeMap::new(),
        Some(&marker.to_string()),
    )
}

/// Commits the encrypted identity last and restores earlier state files on an I/O error.
/// Inputs: a marker is supplied only when clearing the source. A parked import keeps its own.
fn commit_move(
    secrets: &Secrets,
    state_dir: &Path,
    files: &[&str],
    mut entries: BTreeMap<String, Zeroizing<String>>,
    marker: Option<&str>,
) -> Result<(), String> {
    let mut saved = Vec::new();
    for name in files {
        let path = state_dir.join(name);
        let old = if move_file(&path)? {
            Some(std::fs::read(&path).map_err(|e| format!("read {name}: {e}"))?)
        } else {
            None
        };
        let new = entries.remove(&format!("file:{name}"));
        if old.is_some() || new.is_some() {
            saved.push((path, old, new));
        }
    }
    let marker_path = state_dir.join(MOVED_MARKER);
    if let Some(marker) = marker {
        crate::store::write_atomic(&marker_path, marker.as_bytes())?;
    }
    let mut changed = 0;
    let result = saved
        .iter()
        .try_for_each(|(path, _, new)| {
            match new {
                Some(text) => crate::store::write_atomic(path, text.as_bytes())?,
                None => remove_move_file(path)?,
            }
            changed += 1;
            Ok(())
        })
        .and_then(|()| secrets.replace_all(entries));
    if let Err(err) = result {
        let mut failures = Vec::new();
        for (path, old, _) in saved[..changed].iter().rev() {
            let restored = match old {
                Some(data) => crate::store::write_atomic(path, data),
                None => remove_move_file(path),
            };
            if let Err(e) = restored {
                failures.push(e);
            }
        }
        if !failures.is_empty() {
            return Err(format!("{err}. Restore failed: {}", failures.join(", ")));
        }
        if marker.is_some() {
            remove_move_file(&marker_path)?;
        }
        return Err(err);
    }
    Ok(())
}

/// Checks that a document holds a well-formed device key and only names
/// `allowed` accepts.
fn check_identity(
    entries: &BTreeMap<String, Zeroizing<String>>,
    allowed: impl Fn(&str) -> bool,
) -> Result<(), String> {
    let bad = || "this is not a Kyokai identity backup".to_string();
    let device_key = entries.get("device_key").ok_or_else(bad)?;
    let seed = Zeroizing::new(STANDARD.decode(device_key.as_bytes()).map_err(|_| bad())?);
    if seed.len() != 32 || entries.keys().any(|k| !allowed(k)) {
        return Err(bad());
    }
    if let Some(pq_key) = entries.get("device_pq_key") {
        let pq_seed = Zeroizing::new(STANDARD.decode(pq_key.as_bytes()).map_err(|_| bad())?);
        if pq_seed.len() != 32 {
            return Err(bad());
        }
    }
    Ok(())
}

/// Encrypts `entries` under a key derived from `passphrase`.
/// Returns: the document (JSON text).
fn seal(
    entries: &BTreeMap<String, Zeroizing<String>>,
    passphrase: &str,
    format: &str,
    aad: &[u8],
) -> Result<String, String> {
    seal_version(entries, passphrase, format, aad, VERSION)
}

/// `seal` with a document version of the format's own.
fn seal_version(
    entries: &BTreeMap<String, Zeroizing<String>>,
    passphrase: &str,
    format: &str,
    aad: &[u8],
    version: u32,
) -> Result<String, String> {
    let plain = Zeroizing::new(
        serde_json::to_vec(
            &entries
                .iter()
                .map(|(k, v)| (k.as_str(), v.as_str()))
                .collect::<BTreeMap<_, _>>(),
        )
        .map_err(|e| e.to_string())?,
    );
    let mut salt = [0u8; 16];
    let mut nonce = [0u8; 24];
    getrandom::fill(&mut salt).map_err(|e| format!("OS random source: {e}"))?;
    getrandom::fill(&mut nonce).map_err(|e| format!("OS random source: {e}"))?;
    let key = derive(passphrase, &salt, KDF_M, KDF_T, 1)?;
    let cipher = XChaCha20Poly1305::new_from_slice(key.as_ref()).map_err(|_| "bad key")?;
    let sealed = cipher
        .encrypt(&XNonce::from(nonce), Payload { msg: &plain, aad })
        .map_err(|_| "encryption failed")?;
    let file = File {
        format: format.into(),
        version,
        kdf: Kdf {
            alg: "argon2id".into(),
            m: KDF_M,
            t: KDF_T,
            p: 1,
            salt: STANDARD.encode(salt),
        },
        nonce: STANDARD.encode(nonce),
        data: STANDARD.encode(sealed),
    };
    serde_json::to_string_pretty(&file).map_err(|e| e.to_string())
}

/// Decrypts a document of `format` with `passphrase`.
/// Returns: its entries.
fn open(
    document: &str,
    passphrase: &str,
    format: &str,
    aad: &[u8],
) -> Result<BTreeMap<String, Zeroizing<String>>, String> {
    open_versioned(document, passphrase, format, aad, &[VERSION]).map(|(_, e)| e)
}

/// Decrypts a document of `format` in one of `versions` with `passphrase`.
/// Returns: its version and entries.
fn open_versioned(
    document: &str,
    passphrase: &str,
    format: &str,
    aad: &[u8],
    versions: &[u32],
) -> Result<(u32, BTreeMap<String, Zeroizing<String>>), String> {
    let file: File =
        serde_json::from_str(document).map_err(|_| "this is not a Kyokai identity backup")?;
    if file.format != format || !versions.contains(&file.version) || file.kdf.alg != "argon2id" {
        return Err("this backup comes from an unsupported version".into());
    }
    // Bounded so a crafted file cannot make the KDF exhaust memory or time.
    if file.kdf.m > 1024 * 1024 || file.kdf.t > 16 || file.kdf.p != 1 {
        return Err("this backup has unsupported settings".into());
    }
    let bad = || "this is not a Kyokai identity backup".to_string();
    let salt = STANDARD.decode(&file.kdf.salt).map_err(|_| bad())?;
    let nonce: [u8; 24] = STANDARD
        .decode(&file.nonce)
        .ok()
        .and_then(|n| n.try_into().ok())
        .ok_or_else(bad)?;
    let sealed = STANDARD.decode(&file.data).map_err(|_| bad())?;
    let key = derive(passphrase, &salt, file.kdf.m, file.kdf.t, file.kdf.p)?;
    let cipher = XChaCha20Poly1305::new_from_slice(key.as_ref()).map_err(|_| "bad key")?;
    let plain = Zeroizing::new(
        cipher
            .decrypt(&XNonce::from(nonce), Payload { msg: &sealed, aad })
            .map_err(|_| "wrong passphrase, or the backup is damaged")?,
    );
    let entries = serde_json::from_slice(&plain).map_err(|_| bad())?;
    Ok((file.version, entries))
}

/// Forgets this device's identity; the next start creates a new one (a new
/// Device ID), with no permanent password, trusted devices or known hosts.
/// Side effects: rewrites the secrets store; the caller restarts the core.
pub fn reset(secrets: &Secrets) -> Result<(), String> {
    for name in IDENTITY_SECRETS {
        secrets.remove(name)?;
    }
    Ok(())
}

fn derive(
    passphrase: &str,
    salt: &[u8],
    m: u32,
    t: u32,
    p: u32,
) -> Result<Zeroizing<[u8; 32]>, String> {
    let params = Params::new(m, t, p, Some(32)).map_err(|_| "unsupported backup settings")?;
    let mut key = Zeroizing::new([0u8; 32]);
    Argon2::new(Algorithm::Argon2id, Version::V0x13, params)
        .hash_password_into(passphrase.as_bytes(), salt, key.as_mut())
        .map_err(|_| "key derivation failed")?;
    Ok(key)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::identity::Identity;

    #[test]
    fn a_backup_restores_the_same_identity_and_only_with_its_passphrase() {
        let a = Secrets::memory();
        let orig = Identity::load_or_create(&a).unwrap();
        let id = orig.device_id();
        let pq_fp = orig.pq_fingerprint();
        a.set("trusted_devices", "{}").unwrap();
        let doc = export(&a, "correct horse battery").unwrap();
        assert!(
            !doc.contains(&a.get("device_key").unwrap().to_string()),
            "never in the clear"
        );
        assert!(
            !doc.contains(&a.get("device_pq_key").unwrap().to_string()),
            "pq key never in the clear"
        );
        assert!(export(&a, "short").is_err());

        let b = Secrets::memory();
        Identity::load_or_create(&b).unwrap();
        b.set("known_hosts", "{\"1\":\"k\"}").unwrap();
        assert!(import(&b, &doc, "wrong passphrase!").is_err());
        assert!(import(&b, "{}", "correct horse battery").is_err());
        import(&b, &doc, "correct horse battery").unwrap();
        let restored = Identity::load_or_create(&b).unwrap();
        assert_eq!(restored.device_id(), id);
        assert_eq!(restored.pq_fingerprint(), pq_fp, "ML-DSA-65 key restored");
        assert!(b.get("known_hosts").is_none(), "absent entries are removed");
        assert!(b.get("trusted_devices").is_some());
    }

    /// A fresh folder for a test's state files.
    fn dir(n: &str) -> std::path::PathBuf {
        let d = std::env::temp_dir().join(format!("kyokai-move-{n}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&d);
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    /// A bad source file discovered after export prevents the clear.
    #[test]
    fn move_refuses_clear_with_invalid_source_file() {
        let src = dir("clear-invalid");
        let secrets = Secrets::memory();
        secrets.set("device_key", "original").unwrap();
        std::fs::create_dir(src.join("device.json")).unwrap();
        let result = clear_store(&secrets, &src, "user", "1");
        std::fs::remove_dir_all(src).unwrap();
        assert!(result.is_err() && secrets.get("device_key").is_some());
    }

    /// Unreadable files abort export before the source can be parked.
    #[test]
    fn move_refuses_unreadable_state() {
        let state = dir("read-error");
        let from = Secrets::memory();
        Identity::load_or_create(&from).unwrap();
        std::fs::write(state.join("device.json"), [0xff]).unwrap();
        let result = export_store(&from, vec![], &state, "one-time passphrase");
        std::fs::remove_dir_all(state).unwrap();
        assert!(result.is_err(), "an unreadable state file was omitted");
    }

    /// A blocked marker removal must not acknowledge a destination that will stay parked.
    #[test]
    fn move_refuses_stuck_marker() {
        let state = dir("marker-error");
        let from = Secrets::memory();
        Identity::load_or_create(&from).unwrap();
        let doc = export_store(&from, vec![], &state, "one-time passphrase").unwrap();
        std::fs::create_dir(state.join(MOVED_MARKER)).unwrap();
        let to = Secrets::memory();
        let result = import_store(&to, &state, &doc, "one-time passphrase", false);
        std::fs::remove_dir_all(state).unwrap();
        assert!(result.is_err(), "import acknowledged a stuck marker");
        assert!(to.get("device_key").is_none());
    }

    /// An I/O failure on a later file leaves an existing destination intact, even with consent.
    #[test]
    fn move_rolls_back_destination_on_io_error() {
        let from = dir("rollback-src");
        let to = dir("rollback-dst");
        let src = Secrets::memory();
        Identity::load_or_create(&src).unwrap();
        let open = || crate::store::open_helper(&to, &STANDARD.encode([1u8; 32])).0;
        let dst = open();
        let original = Identity::load_or_create(&dst).unwrap().device_id();
        for name in MOVE_FILES {
            std::fs::write(from.join(name), "replacement").unwrap();
            std::fs::write(to.join(name), "original").unwrap();
        }
        dst.set("known_hosts", "original").unwrap();
        let doc = export_store(&src, vec![], &from, "test").unwrap();
        std::fs::create_dir(to.join("ai.tmp")).unwrap();
        let result = import_store(&dst, &to, &doc, "test", true);
        let files_ok = MOVE_FILES
            .iter()
            .all(|name| std::fs::read(to.join(name)).unwrap() == b"original");
        let disk_id = Identity::load_or_create(&open()).unwrap().device_id();
        std::fs::remove_dir_all(from).unwrap();
        std::fs::remove_dir_all(to).unwrap();
        assert!(result.is_err());
        assert!(
            files_ok && disk_id == original && dst.get("known_hosts").is_some(),
            "a failed import replaced destination data"
        );
    }

    /// A previous temporary path must never redirect a state write into another file.
    #[test]
    fn move_preserves_linked_temporary_file() {
        let state = dir("linked-temp");
        let existing = state.join("existing");
        std::fs::write(&existing, b"unchanged").unwrap();
        std::fs::hard_link(&existing, state.join("moved.tmp")).unwrap();
        let _ = crate::store::write_atomic(&state.join(MOVED_MARKER), b"new");
        let preserved = std::fs::read(existing).unwrap() == b"unchanged";
        std::fs::remove_dir_all(state).unwrap();
        assert!(preserved, "temporary file write modified another file");
    }

    #[test]
    fn a_v2_move_carries_every_secret_and_file() {
        // Regression (0.4.0): networks, saved passwords, access settings and
        // the AI history stayed behind in a run-mode switch.
        let (from_dir, to_dir) = (dir("v2-from"), dir("v2-to"));
        let from = Secrets::memory();
        let id = Identity::load_or_create(&from).unwrap().device_id();
        let names = [
            ("networks", "{\"profiles\":[]}"),
            ("saved_password.123456789", "pw"),
            ("saved.123456789", "{\"ssh\":{}}"),
            ("password_mode", "both"),
            ("connect_without_asking", "true"),
            ("password_grants", "[]"),
            ("protected", "true"),
            ("login_keys", "[]"),
            ("ai.claude.key", "sk-test"),
        ];
        for (k, v) in names {
            from.set(k, v).unwrap();
        }
        for f in MOVE_FILES {
            std::fs::write(from_dir.join(f), format!("{{\"{f}\":1}}")).unwrap();
        }
        let held = vec![(
            "known_hosts".to_string(),
            Zeroizing::new("{\"9\":1}".to_string()),
        )];
        let doc = export_store(&from, held, &from_dir, "one-time passphrase").unwrap();
        assert!(!doc.contains("sk-test"), "never in the clear");
        // An identity backup and a move are not interchangeable.
        assert!(import(&Secrets::memory(), &doc, "one-time passphrase").is_err());

        let to = Secrets::memory();
        to.set("networks", "stale").unwrap();
        to.set("ai.openai.key", "left over").unwrap();
        import_store(&to, &to_dir, &doc, "one-time passphrase", false).unwrap();
        assert_eq!(Identity::load_or_create(&to).unwrap().device_id(), id);
        for (k, v) in names {
            assert_eq!(to.get(k).as_deref().map(String::as_str), Some(v), "{k}");
        }
        assert!(
            to.get("known_hosts").is_some(),
            "history held in memory moves too"
        );
        assert!(to.get("ai.openai.key").is_none(), "nothing stale stays");
        for f in MOVE_FILES {
            assert!(to_dir.join(f).exists(), "{f}");
        }
        // The source lets go and says where its identity went.
        clear_store(&from, &from_dir, "helper", &id).unwrap();
        assert!(from.names().is_empty());
        assert!(!from_dir.join("ai-tasks.json").exists());
        let marker: serde_json::Value =
            serde_json::from_str(&std::fs::read_to_string(from_dir.join(MOVED_MARKER)).unwrap())
                .unwrap();
        assert_eq!(
            (marker["to"].as_str(), marker["device_id"].as_str()),
            (Some("helper"), Some(id.as_str()))
        );
        // The original marker survives until a durable store can be reopened.
        import_store(&from, &from_dir, &doc, "one-time passphrase", false).unwrap();
        assert!(from_dir.join(MOVED_MARKER).exists());
        let _ = (
            std::fs::remove_dir_all(&from_dir),
            std::fs::remove_dir_all(&to_dir),
        );
    }

    #[test]
    fn an_import_never_replaces_another_identity_with_history_unasked() {
        let d = dir("guard");
        let from = Secrets::memory();
        Identity::load_or_create(&from).unwrap();
        let doc = export_store(&from, vec![], &d, "one-time passphrase").unwrap();
        // (destination set-up, replace, accepted)
        type Case<'a> = (&'a [(&'a str, &'a str)], bool, bool);
        let cases: [Case; 4] = [
            (&[], false, true),                       // a bare identity: replaced
            (&[("known_hosts", "{}")], false, false), // history: refused
            (&[("networks", "[]")], true, true),      // history, the person chose
            (&[("saved_password.1", "x")], false, false),
        ];
        for (setup, replace, accepted) in cases {
            let to = Secrets::memory();
            Identity::load_or_create(&to).unwrap();
            for (k, v) in setup {
                to.set(k, v).unwrap();
            }
            let r = import_store(&to, &d, &doc, "one-time passphrase", replace);
            assert_eq!(r.is_ok(), accepted, "{setup:?} replace={replace}");
        }
        // The same identity with history is simply brought up to date.
        let same = Secrets::memory();
        same.set("device_key", &from.get("device_key").unwrap())
            .unwrap();
        same.set("known_hosts", "{}").unwrap();
        assert!(import_store(&same, &d, &doc, "one-time passphrase", false).is_ok());
        let _ = std::fs::remove_dir_all(&d);
    }

    #[test]
    fn a_v1_document_keeps_its_meaning() {
        let d = dir("v1");
        let from = Secrets::memory();
        let id = Identity::load_or_create(&from).unwrap().device_id();
        let mut entries: BTreeMap<String, Zeroizing<String>> = BTreeMap::new();
        entries.insert("device_key".into(), from.get("device_key").unwrap());
        entries.insert("network".into(), Zeroizing::new("{}".into()));
        let doc = seal_version(&entries, "one-time passphrase", MOVE_FORMAT, MOVE_AAD, 1).unwrap();
        let to = Secrets::memory();
        to.set("password_mode", "permanent").unwrap();
        import_store(&to, &d, &doc, "one-time passphrase", false).unwrap();
        assert_eq!(Identity::load_or_create(&to).unwrap().device_id(), id);
        assert!(to.get("network").is_some());
        assert!(
            to.get("password_mode").is_some(),
            "version 1 replaced only what it carried"
        );
        // A document of an unknown version is refused without writing.
        let doc = seal_version(&entries, "one-time passphrase", MOVE_FORMAT, MOVE_AAD, 3).unwrap();
        assert!(import_store(&Secrets::memory(), &d, &doc, "one-time passphrase", false).is_err());
        let _ = std::fs::remove_dir_all(&d);
    }

    #[test]
    fn damaged_backups_are_refused_without_writing() {
        let s = Secrets::memory();
        let id = Identity::load_or_create(&s).unwrap().device_id();
        let doc = export(&s, "correct horse battery").unwrap();
        let mut x = 0x1234_5678_9abc_def1u64;
        for i in 0..200 {
            x ^= x << 13;
            x ^= x >> 7;
            x ^= x << 17;
            // Flip one character of a real backup, or cut it short.
            let mut bytes = doc.clone().into_bytes();
            let at = (x as usize) % bytes.len();
            if i % 2 == 0 {
                bytes[at] ^= 1 << (x % 7);
            } else {
                bytes.truncate(at);
            }
            let damaged = String::from_utf8_lossy(&bytes);
            let _ = import(&s, &damaged, "correct horse battery");
            assert_eq!(Identity::load_or_create(&s).unwrap().device_id(), id);
        }
        let huge = doc.replace(&format!("\"m\": {KDF_M}"), "\"m\": 4000000000");
        assert_ne!(huge, doc);
        assert!(
            import(&s, &huge, "correct horse battery").is_err(),
            "the KDF cost is bounded"
        );
    }

    #[test]
    fn a_reset_gives_a_new_identity() {
        let s = Secrets::memory();
        let before = Identity::load_or_create(&s).unwrap().device_id();
        s.set("opaque_permanent", "x").unwrap();
        s.set("network", "{}").unwrap();
        reset(&s).unwrap();
        assert_ne!(Identity::load_or_create(&s).unwrap().device_id(), before);
        assert!(s.get("opaque_permanent").is_none());
        assert!(
            s.get("network").is_some(),
            "network settings are not identity"
        );
    }
}
