//! did:key (ed25519) identities and `ed25519:<base64>` signatures, matching `lib/keys.go`.

use crate::Error;
use base64::{engine::general_purpose::STANDARD, Engine};
use ed25519_dalek::{Signature, Verifier, VerifyingKey};

/// Extract the 32-byte public key from `did:key:z…` (multibase base58btc of 0xed01 || pubkey).
pub fn pub_from_did(did: &str) -> Result<[u8; 32], Error> {
    let rest = did.strip_prefix("did:key:z").ok_or_else(|| {
        Error::new(format!(
            "unsupported DID {did:?}: only did:key (ed25519) is accepted"
        ))
    })?;
    let raw = bs58::decode(rest)
        .into_vec()
        .map_err(|_| Error::new(format!("DID {did:?} is not an ed25519 did:key")))?;
    if raw.len() != 34 || raw[0] != 0xed || raw[1] != 0x01 {
        return Err(Error::new(format!("DID {did:?} is not an ed25519 did:key")));
    }
    let mut out = [0u8; 32];
    out.copy_from_slice(&raw[2..]);
    Ok(out)
}

/// Check an `ed25519:<std base64>` signature by the did:key signer over `msg`.
pub fn verify_sig(did: &str, sig: &str, msg: &[u8]) -> Result<(), Error> {
    let pubkey = pub_from_did(did)?;
    let raw = sig
        .strip_prefix("ed25519:")
        .ok_or_else(|| Error::new("signature must start with ed25519:"))?;
    let bytes = STANDARD
        .decode(raw)
        .map_err(|e| Error::new(format!("bad signature encoding: {e}")))?;
    let sig = Signature::from_slice(&bytes).map_err(|_| Error::new("signature does not verify"))?;
    let key = VerifyingKey::from_bytes(&pubkey).map_err(|_| Error::new("bad public key"))?;
    key.verify(msg, &sig)
        .map_err(|_| Error::new("signature does not verify"))
}
