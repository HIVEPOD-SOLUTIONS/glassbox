//! did:key identities and record signatures, matching `lib/keys.go` and `lib/webauthnsig.go`:
//! `ed25519:<base64>` by an ed25519 key, and `webauthn-es256:<base64>` by a passkey (P-256).

use crate::Error;
use base64::{
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
    Engine,
};
use ed25519_dalek::{Signature, Verifier, VerifyingKey};
use p256::ecdsa::{signature::Verifier as _, Signature as P256Signature, VerifyingKey as P256Key};
use serde::Deserialize;
use sha2::{Digest, Sha256};

const WEBAUTHN_PREFIX: &str = "webauthn-es256:";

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
    if sig.starts_with(WEBAUTHN_PREFIX) {
        return verify_webauthn(did, sig, msg);
    }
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

/// The compressed SEC1 point in a P-256 `did:key:z…` (multibase base58btc of 0x8024 || point).
fn p256_from_did(did: &str) -> Result<P256Key, Error> {
    let bad = || Error::new(format!("DID {did:?} is not a P-256 did:key"));
    let rest = did.strip_prefix("did:key:z").ok_or_else(bad)?;
    let raw = bs58::decode(rest).into_vec().map_err(|_| bad())?;
    if raw.len() != 35 || raw[0] != 0x80 || raw[1] != 0x24 {
        return Err(bad());
    }
    P256Key::from_sec1_bytes(&raw[2..])
        .map_err(|_| Error::new(format!("DID {did:?} holds an invalid P-256 point")))
}

#[derive(Deserialize)]
struct WebAuthnSig {
    a: String, // authenticatorData
    c: String, // clientDataJSON
    s: String, // DER signature
}

#[derive(Deserialize)]
struct ClientData {
    #[serde(rename = "type")]
    kind: String,
    challenge: String,
}

/// Check a passkey assertion made over `msg` by the P-256 did:key signer. The challenge must be
/// base64url(SHA-256(msg)), the person must have been present and verified, and the ES256 signature
/// must cover authenticatorData || SHA-256(clientDataJSON). The relying party and origin are not checked.
fn verify_webauthn(did: &str, sig: &str, msg: &[u8]) -> Result<(), Error> {
    let key = p256_from_did(did)?;
    let packed = STANDARD
        .decode(&sig[WEBAUTHN_PREFIX.len()..])
        .map_err(|e| Error::new(format!("bad signature encoding: {e}")))?;
    let ws: WebAuthnSig =
        serde_json::from_slice(&packed).map_err(|_| Error::new("bad passkey signature"))?;
    let dec = |v: &str| {
        STANDARD
            .decode(v)
            .map_err(|_| Error::new("bad passkey signature encoding"))
    };
    let (auth, client, der) = (dec(&ws.a)?, dec(&ws.c)?, dec(&ws.s)?);
    let cd: ClientData =
        serde_json::from_slice(&client).map_err(|_| Error::new("bad clientDataJSON"))?;
    if cd.kind != "webauthn.get" {
        return Err(Error::new("clientDataJSON is not an assertion"));
    }
    if cd.challenge != URL_SAFE_NO_PAD.encode(Sha256::digest(msg)) {
        return Err(Error::new("the passkey did not sign this record"));
    }
    if auth.len() < 37 || auth[32] & 0x01 == 0 || auth[32] & 0x04 == 0 {
        return Err(Error::new("the passkey was not used with user verification"));
    }
    let mut signed = auth;
    signed.extend_from_slice(&Sha256::digest(&client));
    let sig = P256Signature::from_der(&der).map_err(|_| Error::new("signature does not verify"))?;
    key.verify(&signed, &sig)
        .map_err(|_| Error::new("signature does not verify"))
}
