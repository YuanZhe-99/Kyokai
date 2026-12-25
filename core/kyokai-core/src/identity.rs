//! The device identity: a long-term Ed25519 key (from which the 9-digit
//! legacy Device ID is derived) paired with a long-term ML-DSA-65 (FIPS 204)
//! post-quantum signing key for hybrid identity authentication, plus the
//! machine's runtime unified 64-bit (16 lowercase hex, `4x4` grouped) MyGo
//! `NodeID` supplied by the host engine.

use crate::pq::DsaKey;
use crate::store::Secrets;
use base64::Engine;
use base64::engine::general_purpose::STANDARD;
use ed25519_dalek::SigningKey;
use sha2::{Digest, Sha256};
use std::sync::RwLock;
use zeroize::Zeroizing;

const KEY_NAME: &str = "device_key";
const PQ_KEY_NAME: &str = "device_pq_key";
/// Compact lowercase hexadecimal length of a unified 64-bit MyGo `NodeID`.
pub const NODE_ID_HEX_LEN: usize = 16;
/// Raw byte length of a unified 64-bit MyGo `NodeID`.
pub const NODE_ID_BYTES: usize = 8;

/// The device's classical and post-quantum signing keys, derived legacy ID,
/// and optional runtime unified `NodeID`.
pub struct Identity {
    key: SigningKey,
    pq: DsaKey,
    /// Canonical 16-lowercase-hex MyGo `NodeID` supplied by the host engine
    /// (deterministic per OS installation; never stored in `secrets.bin`).
    node_id: RwLock<Option<String>>,
}

impl Identity {
    /// Reads the device keys from the secrets store, or creates and stores new
    /// ones.
    /// Side effects: writes the store when a key is created.
    /// Notes: a store that cannot persist (no OS credential store) yields a
    /// new identity on every start; the status says so. Existing stores
    /// without a post-quantum key keep their Ed25519 key and legacy Device ID
    /// and generate a companion ML-DSA-65 key once.
    pub fn load_or_create(secrets: &Secrets) -> Result<Self, String> {
        let key = if let Some(text) = secrets.get(KEY_NAME) {
            let seed = Zeroizing::new(
                STANDARD
                    .decode(text.as_bytes())
                    .map_err(|_| "stored device key is not base64")?,
            );
            let seed: &[u8; 32] = seed
                .as_slice()
                .try_into()
                .map_err(|_| "stored device key has the wrong length")?;
            SigningKey::from_bytes(seed)
        } else {
            let mut seed = Zeroizing::new([0u8; 32]);
            getrandom::fill(seed.as_mut()).map_err(|e| format!("OS random source: {e}"))?;
            let key = SigningKey::from_bytes(&seed);
            secrets.set(KEY_NAME, &STANDARD.encode(seed.as_ref()))?;
            key
        };
        let pq = if let Some(text) = secrets.get(PQ_KEY_NAME) {
            let seed = Zeroizing::new(
                STANDARD
                    .decode(text.as_bytes())
                    .map_err(|_| "stored post-quantum device key is not base64")?,
            );
            let seed: &[u8; 32] = seed
                .as_slice()
                .try_into()
                .map_err(|_| "stored post-quantum device key has the wrong length")?;
            DsaKey::from_seed(seed)
        } else {
            let mut seed = Zeroizing::new([0u8; 32]);
            getrandom::fill(seed.as_mut()).map_err(|e| format!("OS random source: {e}"))?;
            let pq = DsaKey::from_seed(&seed);
            secrets.set(PQ_KEY_NAME, &STANDARD.encode(seed.as_ref()))?;
            pq
        };
        Ok(Identity {
            key,
            pq,
            node_id: RwLock::new(None),
        })
    }

    /// Returns the public Ed25519 device key.
    pub fn public_key(&self) -> [u8; 32] {
        self.key.verifying_key().to_bytes()
    }

    /// Signs a message with the Ed25519 device key.
    pub fn sign(&self, message: &[u8]) -> [u8; 64] {
        use ed25519_dalek::Signer;
        self.key.sign(message).to_bytes()
    }

    /// Returns the encoded ML-DSA-65 public device key (1952 bytes).
    pub fn pq_public_key(&self) -> Vec<u8> {
        self.pq.public_key()
    }

    /// Signs a message with the ML-DSA-65 device key (3309 bytes).
    pub fn pq_sign(&self, message: &[u8]) -> Vec<u8> {
        self.pq.sign(message)
    }

    /// Returns the 9-digit legacy Device ID (never starting with 0).
    pub fn device_id(&self) -> String {
        device_id(&self.key.verifying_key().to_bytes())
    }

    /// Returns this device's runtime unified 16-lowercase-hex MyGo `NodeID`,
    /// or `None` when not supplied by the host engine.
    pub fn node_id(&self) -> Option<String> {
        self.node_id.read().ok().and_then(|g| g.clone())
    }

    /// Sets or clears this device's runtime unified MyGo `NodeID`.
    /// Inputs: `raw` accepts bare 16-hex, `4x4` spaced/hyphenated hex, or `mg:`
    /// prefixed hex; `None` or empty clears it.
    /// Returns: the canonical 16-lowercase-hex `NodeID` (or `None` when cleared).
    pub fn set_node_id(&self, raw: Option<&str>) -> Result<Option<String>, String> {
        let canonical =
            match raw.map(str::trim).filter(|s| !s.is_empty()) {
                None => None,
                Some(s) => Some(parse_node_id(s).ok_or_else(|| {
                    "a NodeID must be 16 non-zero hexadecimal characters".to_owned()
                })?),
            };
        let mut slot = self
            .node_id
            .write()
            .map_err(|_| "identity state poisoned".to_owned())?;
        *slot = canonical.clone();
        Ok(canonical)
    }

    /// Returns the canonical public ID for this device: the 16-hex unified
    /// `NodeID` when set, falling back to the 9-digit legacy Device ID.
    pub fn canonical_id(&self) -> String {
        self.node_id().unwrap_or_else(|| self.device_id())
    }

    /// Reports whether `id` (canonical 16-hex `NodeID` or 9-digit legacy ID)
    /// refers to this device itself.
    pub fn is_self(&self, id: &str) -> bool {
        id == self.device_id() || self.node_id().as_deref() == Some(id)
    }

    /// Returns the full Ed25519 fingerprint, lowercase hex of SHA-256 of the
    /// public key, for the identity page and manual verification.
    pub fn fingerprint(&self) -> String {
        Sha256::digest(self.key.verifying_key().to_bytes())
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect()
    }

    /// Returns the full ML-DSA-65 fingerprint, lowercase hex of SHA-256 of the
    /// post-quantum public key, for the identity page and manual verification.
    pub fn pq_fingerprint(&self) -> String {
        Sha256::digest(self.pq.public_key())
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect()
    }
}

/// Checks a device key's signature (strict: no malleable encodings).
pub fn verify(public_key: &[u8; 32], message: &[u8], signature: &[u8; 64]) -> bool {
    ed25519_dalek::VerifyingKey::from_bytes(public_key).is_ok_and(|k| {
        k.verify_strict(message, &ed25519_dalek::Signature::from_bytes(signature))
            .is_ok()
    })
}

/// Derives the 9-digit legacy Device ID of a public key: SHA-256 over a domain
/// tag and the key, its first 8 bytes as a number, reduced into
/// 100 000 000–999 999 999.
/// Notes: it only locates a device; authentication checks the full key.
pub fn device_id(public_key: &[u8; 32]) -> String {
    let digest = Sha256::new()
        .chain_update(b"kyokai/device-id/v1")
        .chain_update(public_key)
        .finalize();
    let n = u64::from_be_bytes(digest[..8].try_into().expect("8 bytes"));
    (100_000_000 + n % 900_000_000).to_string()
}

/// Reports whether `s` is already a canonical non-zero 16-lowercase-hex `NodeID`.
pub fn is_node_id(s: &str) -> bool {
    s.len() == NODE_ID_HEX_LEN
        && s.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f'))
        && s.bytes().any(|b| b != b'0')
}

/// Reports whether `s` is a canonical 9-digit ASCII legacy Device ID.
pub fn is_legacy_id(s: &str) -> bool {
    s.len() == 9 && s.bytes().all(|b| b.is_ascii_digit())
}

/// Parses a unified MyGo `NodeID` accepting bare 16-hex, spaces, hyphens, or
/// a case-insensitive `mg:` prefix, rejecting all-zero IDs.
/// Returns: canonical 16 lowercase hex characters, or `None` if malformed/zero.
pub fn parse_node_id(raw: &str) -> Option<String> {
    let mut s = raw.trim();
    if s.len() >= 3 && s[..3].eq_ignore_ascii_case("mg:") {
        s = s[3..].trim();
    }
    let mut out = String::with_capacity(NODE_ID_HEX_LEN);
    for b in s.bytes() {
        if b == b' ' || b == b'-' {
            continue;
        }
        if !b.is_ascii_hexdigit() || out.len() >= NODE_ID_HEX_LEN {
            return None;
        }
        out.push(char::from(b.to_ascii_lowercase()));
    }
    is_node_id(&out).then_some(out)
}

/// Parses a legacy 9-digit Kyokai Device ID, stripping spaces and hyphens.
/// Returns: canonical 9 ASCII digits, or `None` if malformed.
pub fn parse_legacy_id(raw: &str) -> Option<String> {
    let s = raw.trim();
    if s.is_empty() {
        return None;
    }
    let mut out = String::with_capacity(9);
    for b in s.bytes() {
        if b == b' ' || b == b'-' {
            continue;
        }
        if !b.is_ascii_digit() || out.len() >= 9 {
            return None;
        }
        out.push(char::from(b));
    }
    is_legacy_id(&out).then_some(out)
}

/// Parses either a unified 16-hex `NodeID` (with optional `mg:` prefix, spaces,
/// or hyphens) or a legacy 9-digit Device ID (with optional spaces or hyphens).
/// Returns: canonical 16-lowercase-hex `NodeID` or 9-digit legacy ID.
pub fn parse_device_id(raw: &str) -> Option<String> {
    let s = raw.trim();
    if s.len() >= 3 && s[..3].eq_ignore_ascii_case("mg:") {
        return parse_node_id(s);
    }
    parse_node_id(s).or_else(|| parse_legacy_id(s))
}

/// Decodes a canonical non-zero 16-lowercase-hex `NodeID` into its 8 raw bytes.
pub fn node_id_bytes(canonical_hex: &str) -> Option<[u8; NODE_ID_BYTES]> {
    if !is_node_id(canonical_hex) {
        return None;
    }
    let nibble = |b: u8| match b {
        b'0'..=b'9' => Some(b - b'0'),
        b'a'..=b'f' => Some(b - b'a' + 10),
        _ => None,
    };
    let mut out = [0u8; NODE_ID_BYTES];
    let bytes = canonical_hex.as_bytes();
    for (o, [hi, lo]) in out.iter_mut().zip(bytes.as_chunks::<2>().0) {
        *o = (nibble(*hi)? << 4) | nibble(*lo)?;
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn device_id_is_stable_and_nine_digits() {
        let a = device_id(&[7u8; 32]);
        assert_eq!(a, device_id(&[7u8; 32]));
        assert_eq!(a.len(), 9);
        assert_ne!(a, device_id(&[8u8; 32]));
    }

    #[test]
    fn node_id_and_legacy_id_parsing_and_normalization() {
        assert_eq!(
            parse_node_id("E4A9 1C08 7B3D 2F10").as_deref(),
            Some("e4a91c087b3d2f10")
        );
        assert_eq!(
            parse_node_id("mg:e4a9-1c08-7b3d-2f10").as_deref(),
            Some("e4a91c087b3d2f10")
        );
        assert_eq!(
            parse_node_id("MG: 0000 0000 0000 0001").as_deref(),
            Some("0000000000000001")
        );
        assert_eq!(parse_node_id("0000000000000000"), None);
        assert_eq!(parse_node_id("0000 0000 0000 0000"), None);
        assert_eq!(parse_node_id("e4a91c087b3d2f1"), None);
        assert_eq!(parse_node_id("e4a91c087b3d2f100"), None);
        assert_eq!(parse_node_id("g4a91c087b3d2f10"), None);

        assert_eq!(parse_device_id("482 916 735").as_deref(), Some("482916735"));
        assert_eq!(parse_device_id("482-916-735").as_deref(), Some("482916735"));
        assert_eq!(parse_device_id("mg:482916735"), None);
        assert_eq!(
            parse_device_id("e4a9 1c08 7b3d 2f10").as_deref(),
            Some("e4a91c087b3d2f10")
        );
        assert_eq!(
            node_id_bytes("e4a91c087b3d2f10"),
            Some([0xe4, 0xa9, 0x1c, 0x08, 0x7b, 0x3d, 0x2f, 0x10])
        );
        assert_eq!(node_id_bytes("E4A91C087B3D2F10"), None);
        assert_eq!(node_id_bytes("0000000000000000"), None);
    }

    #[test]
    fn identity_node_id_and_self_matching() {
        let secrets = Secrets::memory();
        let id = Identity::load_or_create(&secrets).unwrap();
        let legacy = id.device_id();
        assert_eq!(id.canonical_id(), legacy);
        assert!(id.is_self(&legacy));
        assert!(id.set_node_id(Some("0000000000000000")).is_err());
        assert_eq!(
            id.set_node_id(Some("E4A9-1C08-7B3D-2F10")).unwrap(),
            Some("e4a91c087b3d2f10".to_owned())
        );
        assert_eq!(id.canonical_id(), "e4a91c087b3d2f10");
        assert!(id.is_self(&legacy));
        assert!(id.is_self("e4a91c087b3d2f10"));
        assert!(!id.is_self("1111222233334444"));
        assert_eq!(id.set_node_id(None).unwrap(), None);
        assert_eq!(id.canonical_id(), legacy);
    }
}
