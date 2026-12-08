//! Post-quantum cryptography primitives (doc/en-us/security.md,
//! doc/en-us/protocol.md):
//!
//! - Hybrid ML-KEM-1024 (FIPS 203, NIST Level 5 / CNSA 2.0) key encapsulation,
//!   Frame-3 `ClientHello` sealing, OPAQUE context binding, and the inner
//!   ChaCha20-Poly1305 transport layer composed with Noise XX.
//! - ML-DSA-65 (FIPS 204) post-quantum digital signatures for hybrid device
//!   identity and sign-in keys.
//! - Pure-Rust `X25519MLKEM768` (`0x11EC`) `rustls::crypto::SupportedKxGroup`
//!   layered over `ring::default_provider()` so HTTPS calls to AI providers
//!   negotiate post-quantum hybrid TLS 1.3 without C/CMake toolchain changes.

use chacha20poly1305::aead::{Aead, AeadInOut, KeyInit, Payload};
use chacha20poly1305::{ChaCha20Poly1305, Nonce, Tag};
use hkdf::Hkdf;
use ml_dsa::{
    EncodedVerifyingKey, MlDsa65, Seed as DsaSeed, Signature as DsaSignature, Signer as DsaSigner,
    SigningKey as DsaSigningKey, Verifier as DsaVerifier, VerifyingKey as DsaVerifyingKey,
};
use ml_kem::kem::{Decapsulate, Encapsulate, Kem, KeyExport};
use ml_kem::{
    Ciphertext, DecapsulationKey768, DecapsulationKey1024, EncapsulationKey768,
    EncapsulationKey1024, MlKem768, MlKem1024,
};
use rustls::crypto::{
    ActiveKeyExchange, CompletedKeyExchange, CryptoProvider, SharedSecret, SupportedKxGroup,
};
use rustls::ffdhe_groups::FfdheGroup;
use rustls::{Error as TlsError, NamedGroup, PeerMisbehaved, ProtocolVersion};
use sha2::Sha256;
use zeroize::Zeroizing;

/// Wire name of Kyokai's post-quantum session KEM (FIPS 203, CNSA 2.0).
pub const KEM_ALG: &str = "ml-kem-1024";
/// Encoded ML-KEM-1024 encapsulation key length in bytes.
pub const KEM1024_EK_LEN: usize = 1568;
/// Encoded ML-KEM-1024 ciphertext length in bytes.
pub const KEM1024_CT_LEN: usize = 1568;
/// Encoded ML-DSA-65 verifying key length in bytes.
pub const DSA65_PK_LEN: usize = 1952;
/// Encoded ML-DSA-65 signature length in bytes.
pub const DSA65_SIG_LEN: usize = 3309;
/// Poly1305 tag overhead added by the inner PQ transport layer.
pub const TAG_LEN: usize = 16;

const CLIENT_HELLO_INFO: &[u8] = b"kyokai/pq-client-hello/v1";
const OPAQUE_CONTEXT_INFO: &[u8] = b"kyokai/pq-opaque-context/v1";
const TRANSPORT_C2H_INFO: &[u8] = b"kyokai/pq-transport/c2h/v1";
const TRANSPORT_H2C_INFO: &[u8] = b"kyokai/pq-transport/h2c/v1";

/// Derives a 32-byte key with HKDF-SHA256.
fn hkdf_key(salt: &[u8], ikm: &[u8], info: &[u8]) -> Zeroizing<[u8; 32]> {
    let hk = Hkdf::<Sha256>::new(Some(salt), ikm);
    let mut out = Zeroizing::new([0u8; 32]);
    hk.expand(info, out.as_mut())
        .expect("32 bytes is always a valid HKDF-SHA256 output length");
    out
}

/// An ephemeral ML-KEM-1024 keypair held by the host across Frames 2–3.
/// Notes: `decapsulate` consumes `self` so the decapsulation key is single-use
/// and zeroized on drop.
pub struct EphemeralKem {
    dk: DecapsulationKey1024,
    ek: Vec<u8>,
}

impl EphemeralKem {
    /// Generates a fresh ML-KEM-1024 keypair from the OS random source.
    pub fn generate() -> Self {
        let (dk, ek) = MlKem1024::generate_keypair();
        let ek = ek.to_bytes().to_vec();
        EphemeralKem { dk, ek }
    }

    /// Returns the encoded ML-KEM-1024 encapsulation key (1568 bytes).
    pub fn ek_bytes(&self) -> &[u8] {
        &self.ek
    }

    /// Decapsulates the controller's ciphertext, consuming and zeroizing the
    /// decapsulation key.
    /// Returns: the 32-byte shared secret, or an error if `ct` has the wrong length.
    pub fn decapsulate(self, ct: &[u8]) -> Result<Zeroizing<[u8; 32]>, String> {
        if ct.len() != KEM1024_CT_LEN {
            return Err("malformed ML-KEM-1024 ciphertext".to_string());
        }
        let ct: Ciphertext<MlKem1024> = ct
            .try_into()
            .map_err(|_| "malformed ML-KEM-1024 ciphertext".to_string())?;
        let ss = self.dk.decapsulate(&ct);
        let mut out = Zeroizing::new([0u8; 32]);
        out.copy_from_slice(ss.as_slice());
        Ok(out)
    }
}

/// Encapsulates a fresh 32-byte shared secret to a host's ML-KEM-1024
/// encapsulation key.
/// Returns: `(ciphertext, shared_secret)`.
pub fn encapsulate_1024(ek_bytes: &[u8]) -> Result<(Vec<u8>, Zeroizing<[u8; 32]>), String> {
    let key_arr = ek_bytes
        .try_into()
        .map_err(|_| "malformed ML-KEM-1024 encapsulation key".to_string())?;
    let ek = EncapsulationKey1024::new(&key_arr)
        .map_err(|_| "invalid ML-KEM-1024 encapsulation key".to_string())?;
    let (ct, ss) = ek.encapsulate();
    let mut out = Zeroizing::new([0u8; 32]);
    out.copy_from_slice(ss.as_slice());
    Ok((ct.to_vec(), out))
}

/// Seals a `ClientHello` JSON payload under the ephemeral ML-KEM-1024 shared
/// secret bound to the Noise Frame-2 handshake hash `h2` and ciphertext `ct`.
/// Notes: uses a fixed zero nonce because `(h2, ss)` is fresh per connection
/// and used for exactly one encryption.
pub fn seal_client_hello(
    h2: &[u8],
    ss: &[u8; 32],
    ct: &[u8],
    plain_json: &[u8],
) -> Result<Vec<u8>, String> {
    let key = hkdf_key(h2, ss, CLIENT_HELLO_INFO);
    let cipher = ChaCha20Poly1305::new_from_slice(key.as_ref()).map_err(|_| "bad PQ key")?;
    let mut aad = Vec::with_capacity(CLIENT_HELLO_INFO.len() + h2.len() + ct.len());
    aad.extend_from_slice(CLIENT_HELLO_INFO);
    aad.extend_from_slice(h2);
    aad.extend_from_slice(ct);
    cipher
        .encrypt(
            &Nonce::from([0u8; 12]),
            Payload {
                msg: plain_json,
                aad: &aad,
            },
        )
        .map_err(|_| "PQ ClientHello encryption failed".into())
}

/// Decrypts a sealed `ClientHello` payload using `h2`, `ss` and `ct`.
pub fn open_client_hello(
    h2: &[u8],
    ss: &[u8; 32],
    ct: &[u8],
    sealed: &[u8],
) -> Result<Vec<u8>, String> {
    let key = hkdf_key(h2, ss, CLIENT_HELLO_INFO);
    let cipher = ChaCha20Poly1305::new_from_slice(key.as_ref()).map_err(|_| "bad PQ key")?;
    let mut aad = Vec::with_capacity(CLIENT_HELLO_INFO.len() + h2.len() + ct.len());
    aad.extend_from_slice(CLIENT_HELLO_INFO);
    aad.extend_from_slice(h2);
    aad.extend_from_slice(ct);
    cipher
        .decrypt(
            &Nonce::from([0u8; 12]),
            Payload {
                msg: sealed,
                aad: &aad,
            },
        )
        .map_err(|_| "PQ ClientHello decryption failed".into())
}

/// Derives the OPAQUE channel context combining the Noise handshake hash `h3`
/// with the ML-KEM-1024 shared secret `ss`.
pub fn opaque_context(h3: &[u8], ss: &[u8; 32]) -> Vec<u8> {
    hkdf_key(h3, ss, OPAQUE_CONTEXT_INFO).to_vec()
}

/// Formats a monotonic 64-bit counter as a 96-bit Noise-style AEAD nonce.
fn counter_nonce(n: u64) -> Nonce {
    let mut nonce = [0u8; 12];
    nonce[4..].copy_from_slice(&n.to_le_bytes());
    Nonce::from(nonce)
}

/// Inner post-quantum AEAD transport layer composed inside `snow::TransportState`.
/// Notes: keeps a reusable scratch buffer so video and input encryption do not
/// allocate per frame; nonces are strictly monotonic and fail closed at `u64::MAX`.
pub struct Layer {
    send: ChaCha20Poly1305,
    recv: ChaCha20Poly1305,
    send_n: u64,
    recv_n: u64,
    scratch: Vec<u8>,
}

impl Layer {
    /// Builds directional ChaCha20-Poly1305 ciphers bound to Noise's final
    /// handshake hash `h3` and ML-KEM-1024 shared secret `ss`.
    pub fn new(initiator: bool, h3: &[u8], ss: &[u8; 32]) -> Self {
        let c2h = hkdf_key(h3, ss, TRANSPORT_C2H_INFO);
        let h2c = hkdf_key(h3, ss, TRANSPORT_H2C_INFO);
        let (send_k, recv_k) = if initiator {
            (&c2h, &h2c)
        } else {
            (&h2c, &c2h)
        };
        Layer {
            send: ChaCha20Poly1305::new_from_slice(send_k.as_ref()).expect("32-byte key"),
            recv: ChaCha20Poly1305::new_from_slice(recv_k.as_ref()).expect("32-byte key"),
            send_n: 0,
            recv_n: 0,
            scratch: Vec::new(),
        }
    }

    /// Encrypts `plain` into the internal reusable scratch buffer and returns
    /// the slice containing `ciphertext || 16-byte tag`.
    /// Returns: Err when the nonce counter is exhausted.
    pub fn encrypt(&mut self, plain: &[u8]) -> Result<&[u8], ()> {
        if self.send_n == u64::MAX {
            return Err(());
        }
        let nonce = counter_nonce(self.send_n);
        self.scratch.clear();
        self.scratch.reserve(plain.len() + TAG_LEN);
        self.scratch.extend_from_slice(plain);
        let tag = self
            .send
            .encrypt_inout_detached(&nonce, &[], self.scratch.as_mut_slice().into())
            .map_err(|_| ())?;
        self.scratch.extend_from_slice(tag.as_slice());
        self.send_n += 1;
        Ok(&self.scratch)
    }

    /// Decrypts `buf[..len]` in place (trailing 16-byte Poly1305 tag).
    /// Returns: the plaintext length (`len - 16`), or Err on authentication failure.
    pub fn decrypt_in_place(&mut self, buf: &mut [u8], len: usize) -> Result<usize, ()> {
        if self.recv_n == u64::MAX || len < TAG_LEN || len > buf.len() {
            return Err(());
        }
        let nonce = counter_nonce(self.recv_n);
        let plain_len = len - TAG_LEN;
        let (data, tag_bytes) = buf[..len].split_at_mut(plain_len);
        let tag = Tag::try_from(&*tag_bytes).map_err(|_| ())?;
        self.recv
            .decrypt_inout_detached(&nonce, &[], data.into(), &tag)
            .map_err(|_| ())?;
        self.recv_n += 1;
        Ok(plain_len)
    }
}

/// An ML-DSA-65 (FIPS 204) signing key derived from a 32-byte seed.
pub struct DsaKey {
    inner: DsaSigningKey<MlDsa65>,
}

impl DsaKey {
    /// Derives a deterministic ML-DSA-65 signing key from a 32-byte seed.
    pub fn from_seed(seed: &[u8; 32]) -> Self {
        let arr = DsaSeed::from(*seed);
        DsaKey {
            inner: DsaSigningKey::<MlDsa65>::from_seed(&arr),
        }
    }

    /// Returns the encoded ML-DSA-65 verifying key (1952 bytes).
    pub fn public_key(&self) -> Vec<u8> {
        let vk: &DsaVerifyingKey<MlDsa65> = self.inner.as_ref();
        vk.encode().to_vec()
    }

    /// Signs `message` with ML-DSA-65 (deterministic variant).
    /// Returns: the encoded 3309-byte signature.
    pub fn sign(&self, message: &[u8]) -> Vec<u8> {
        self.inner.sign(message).encode().to_vec()
    }
}

/// Verifies an ML-DSA-65 signature over `message` against `public_key`.
pub fn verify_dsa65(public_key: &[u8], message: &[u8], signature: &[u8]) -> bool {
    if signature.len() != DSA65_SIG_LEN {
        return false;
    }
    let Ok(enc_vk) = EncodedVerifyingKey::<MlDsa65>::try_from(public_key) else {
        return false;
    };
    let Ok(sig) = DsaSignature::<MlDsa65>::try_from(signature) else {
        return false;
    };
    let vk = DsaVerifyingKey::<MlDsa65>::decode(&enc_vk);
    vk.verify(message, &sig).is_ok()
}

/// Checks that `public_key` has the exact ML-DSA-65 verifying key length.
pub fn valid_dsa65_public(public_key: &[u8]) -> bool {
    public_key.len() == DSA65_PK_LEN
}

// ---------------------------------------------------------------------------
// Pure-Rust X25519MLKEM768 (0x11EC) key exchange group for rustls
// ---------------------------------------------------------------------------

const MLKEM768_EK_LEN: usize = 1184;
const MLKEM768_CT_LEN: usize = 1088;
const X25519_PUB_LEN: usize = 32;

/// Builds a `rustls::crypto::CryptoProvider` based on `ring` with pure-Rust
/// `X25519MLKEM768` (`0x11EC`) prepended as the preferred TLS 1.3 key exchange.
/// Notes: classical `X25519`, `SECP256R1` and `SECP384R1` remain right behind
/// it, and `ActiveKeyExchange::hybrid_component` sends both shares together so
/// classical servers incur no `HelloRetryRequest`.
pub fn rustls_provider() -> CryptoProvider {
    // rustls 0.23.48 deprecated `ring::default_provider` for lacking PQ KEX;
    // this function prepends pure-Rust X25519MLKEM768 right below.
    #[allow(deprecated)]
    let mut provider = rustls::crypto::ring::default_provider();
    let mut groups: Vec<&'static dyn SupportedKxGroup> =
        Vec::with_capacity(provider.kx_groups.len() + 1);
    groups.push(&X25519_MLKEM768);
    groups.extend_from_slice(&provider.kx_groups);
    provider.kx_groups = groups;
    provider
}

/// Static `X25519MLKEM768` hybrid post-quantum TLS 1.3 key exchange group.
#[derive(Debug)]
struct X25519MlKem768;

static X25519_MLKEM768: X25519MlKem768 = X25519MlKem768;

impl SupportedKxGroup for X25519MlKem768 {
    fn start(&self) -> Result<Box<dyn ActiveKeyExchange>, TlsError> {
        let classical = rustls::crypto::ring::kx_group::X25519.start()?;
        let (dk, ek) = MlKem768::generate_keypair();
        let ek_bytes = ek.to_bytes();
        // draft-ietf-tls-ecdhe-mlkem: ML-KEM-768 ek (1184 B) || X25519 pub (32 B).
        let mut combined_pub = Vec::with_capacity(MLKEM768_EK_LEN + X25519_PUB_LEN);
        combined_pub.extend_from_slice(ek_bytes.as_slice());
        combined_pub.extend_from_slice(classical.pub_key());
        Ok(Box::new(ActiveX25519MlKem768 {
            dk,
            classical,
            combined_pub,
        }))
    }

    fn start_and_complete(&self, client_share: &[u8]) -> Result<CompletedKeyExchange, TlsError> {
        if client_share.len() != MLKEM768_EK_LEN + X25519_PUB_LEN {
            return Err(TlsError::PeerMisbehaved(PeerMisbehaved::InvalidKeyShare));
        }
        let (pq_share, cl_share) = client_share.split_at(MLKEM768_EK_LEN);
        let ek_arr = pq_share
            .try_into()
            .map_err(|_| TlsError::PeerMisbehaved(PeerMisbehaved::InvalidKeyShare))?;
        let ek = EncapsulationKey768::new(&ek_arr)
            .map_err(|_| TlsError::PeerMisbehaved(PeerMisbehaved::InvalidKeyShare))?;
        let cl = rustls::crypto::ring::kx_group::X25519.start_and_complete(cl_share)?;
        let (ct, pq_ss) = ek.encapsulate();

        let mut pub_key = Vec::with_capacity(MLKEM768_CT_LEN + X25519_PUB_LEN);
        pub_key.extend_from_slice(ct.as_slice());
        pub_key.extend_from_slice(&cl.pub_key);

        let mut secret = Zeroizing::new(Vec::with_capacity(64));
        secret.extend_from_slice(pq_ss.as_slice());
        secret.extend_from_slice(cl.secret.secret_bytes());

        Ok(CompletedKeyExchange {
            group: NamedGroup::X25519MLKEM768,
            pub_key,
            secret: SharedSecret::from(secret.as_slice()),
        })
    }

    fn ffdhe_group(&self) -> Option<FfdheGroup<'static>> {
        None
    }

    fn name(&self) -> NamedGroup {
        NamedGroup::X25519MLKEM768
    }

    fn fips(&self) -> bool {
        false
    }

    fn usable_for_version(&self, version: ProtocolVersion) -> bool {
        version == ProtocolVersion::TLSv1_3
    }
}

struct ActiveX25519MlKem768 {
    dk: DecapsulationKey768,
    classical: Box<dyn ActiveKeyExchange>,
    combined_pub: Vec<u8>,
}

impl ActiveKeyExchange for ActiveX25519MlKem768 {
    fn complete(self: Box<Self>, peer_pub_key: &[u8]) -> Result<SharedSecret, TlsError> {
        if peer_pub_key.len() != MLKEM768_CT_LEN + X25519_PUB_LEN {
            return Err(TlsError::PeerMisbehaved(PeerMisbehaved::InvalidKeyShare));
        }
        let (ct_bytes, cl_pub) = peer_pub_key.split_at(MLKEM768_CT_LEN);
        let ct: Ciphertext<MlKem768> = ct_bytes
            .try_into()
            .map_err(|_| TlsError::PeerMisbehaved(PeerMisbehaved::InvalidKeyShare))?;
        let cl_secret = self.classical.complete(cl_pub)?;
        let pq_ss = self.dk.decapsulate(&ct);

        let mut secret = Zeroizing::new(Vec::with_capacity(64));
        secret.extend_from_slice(pq_ss.as_slice());
        secret.extend_from_slice(cl_secret.secret_bytes());
        Ok(SharedSecret::from(secret.as_slice()))
    }

    fn hybrid_component(&self) -> Option<(NamedGroup, &[u8])> {
        Some((self.classical.group(), self.classical.pub_key()))
    }

    fn complete_hybrid_component(
        self: Box<Self>,
        peer_pub_key: &[u8],
    ) -> Result<SharedSecret, TlsError> {
        self.classical.complete(peer_pub_key)
    }

    fn pub_key(&self) -> &[u8] {
        &self.combined_pub
    }

    fn ffdhe_group(&self) -> Option<FfdheGroup<'static>> {
        None
    }

    fn group(&self) -> NamedGroup {
        NamedGroup::X25519MLKEM768
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn mlkem1024_round_trip_and_tamper_rejected() {
        let host = EphemeralKem::generate();
        assert_eq!(host.ek_bytes().len(), KEM1024_EK_LEN);
        let (ct, ss_client) = encapsulate_1024(host.ek_bytes()).unwrap();
        assert_eq!(ct.len(), KEM1024_CT_LEN);
        let ss_host = host.decapsulate(&ct).unwrap();
        assert_eq!(ss_client.as_ref(), ss_host.as_ref());

        // Implicit rejection: a flipped ciphertext byte yields a different
        // shared secret, so Frame-3 AEAD decryption fails.
        let host2 = EphemeralKem::generate();
        let (mut bad_ct, ss2) = encapsulate_1024(host2.ek_bytes()).unwrap();
        let h2 = [0x42u8; 32];
        let sealed = seal_client_hello(&h2, &ss2, &bad_ct, b"{\"protocol\":10}").unwrap();
        bad_ct[0] ^= 1;
        let ss_bad = host2.decapsulate(&bad_ct).unwrap();
        assert_ne!(ss_bad.as_ref(), ss2.as_ref());
        assert!(open_client_hello(&h2, &ss_bad, &bad_ct, &sealed).is_err());

        // Wrong ciphertext length is refused outright.
        assert!(EphemeralKem::generate().decapsulate(&[0u8; 10]).is_err());
    }

    #[test]
    fn transport_layer_round_trip_and_order() {
        let h3 = [0x11u8; 32];
        let ss = [0x22u8; 32];
        let mut c = Layer::new(true, &h3, &ss);
        let mut h = Layer::new(false, &h3, &ss);

        for msg in [b"hello".as_slice(), b"", &[0xAB; 4096]] {
            let mut buf = c.encrypt(msg).unwrap().to_vec();
            let n = buf.len();
            let plain_len = h.decrypt_in_place(&mut buf, n).unwrap();
            assert_eq!(&buf[..plain_len], msg);
        }

        // Tampered tag fails and does not advance the receiver's nonce.
        let mut good = c.encrypt(b"after").unwrap().to_vec();
        let mut bad = good.clone();
        *bad.last_mut().unwrap() ^= 1;
        let blen = bad.len();
        assert!(h.decrypt_in_place(&mut bad, blen).is_err());
        let glen = good.len();
        let plain_len = h.decrypt_in_place(&mut good, glen).unwrap();
        assert_eq!(&good[..plain_len], b"after");
    }

    #[test]
    fn mldsa65_sign_verify_and_reject_tampering() {
        let key = DsaKey::from_seed(&[7u8; 32]);
        let pk = key.public_key();
        assert_eq!(pk.len(), DSA65_PK_LEN);
        // Cross-checked against Go github.com/cloudflare/circl/sign/mldsa/mldsa65
        // (FIPS 204 deterministic KeyGen_internal from seed [7; 32]).
        use sha2::Digest;
        let hex: String = Sha256::digest(&pk)
            .iter()
            .map(|b| format!("{b:02x}"))
            .collect();
        assert_eq!(
            hex,
            "d3a1e51ecf491b79ca7691bd269271f8d8e8d94313a6abcc6c8ae8bc34b5f9aa"
        );
        let sig = key.sign(b"kyokai/pq-static/v1");
        assert_eq!(sig.len(), DSA65_SIG_LEN);
        assert!(verify_dsa65(&pk, b"kyokai/pq-static/v1", &sig));
        assert!(!verify_dsa65(&pk, b"other", &sig));
        let mut bad = sig.clone();
        bad[10] ^= 1;
        assert!(!verify_dsa65(&pk, b"kyokai/pq-static/v1", &bad));
        let other = DsaKey::from_seed(&[8u8; 32]);
        assert!(!verify_dsa65(
            &other.public_key(),
            b"kyokai/pq-static/v1",
            &sig
        ));
    }

    #[test]
    fn rustls_x25519_mlkem768_key_exchange_agrees() {
        let provider = rustls_provider();
        assert_eq!(provider.kx_groups[0].name(), NamedGroup::X25519MLKEM768);
        let kx = provider.kx_groups[0];
        assert!(kx.usable_for_version(ProtocolVersion::TLSv1_3));
        assert!(!kx.usable_for_version(ProtocolVersion::TLSv1_2));

        let client = kx.start().unwrap();
        assert_eq!(client.pub_key().len(), MLKEM768_EK_LEN + X25519_PUB_LEN);
        let (hybrid_group, hybrid_share) = client.hybrid_component().unwrap();
        assert_eq!(hybrid_group, NamedGroup::X25519);
        assert_eq!(hybrid_share.len(), X25519_PUB_LEN);

        // Full hybrid completion matches.
        let server = kx.start_and_complete(client.pub_key()).unwrap();
        assert_eq!(server.pub_key.len(), MLKEM768_CT_LEN + X25519_PUB_LEN);
        let client_secret = client.complete(&server.pub_key).unwrap();
        assert_eq!(client_secret.secret_bytes(), server.secret.secret_bytes());
        assert_eq!(client_secret.secret_bytes().len(), 64);

        // Classical fallback via hybrid_component matches X25519 server.
        let client2 = kx.start().unwrap();
        let (_, cl_share) = client2.hybrid_component().unwrap();
        let cl_server = rustls::crypto::ring::kx_group::X25519
            .start_and_complete(cl_share)
            .unwrap();
        let cl_secret = client2
            .complete_hybrid_component(&cl_server.pub_key)
            .unwrap();
        assert_eq!(cl_secret.secret_bytes(), cl_server.secret.secret_bytes());
    }
}
