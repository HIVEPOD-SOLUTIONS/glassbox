//! Log record envelopes: leaf hash and signature (`lib/record.go`).

use crate::{did, jcs, merkle, Error, LEAF_PREFIX};
use serde_json::Value;
use sha2::{Digest, Sha256};

fn parse_object(json: &str) -> Result<serde_json::Map<String, Value>, Error> {
    match serde_json::from_str::<Value>(json)? {
        Value::Object(m) => Ok(m),
        _ => Err(Error::new("record must be a JSON object")),
    }
}

/// `sha256:<hex>` of SHA-256(0x00 || JCS(envelope including sig)).
pub fn leaf_hash(record_json: &str) -> Result<String, Error> {
    let canon = jcs::canonicalize(&Value::Object(parse_object(record_json)?))?;
    let mut h = Sha256::new();
    h.update([LEAF_PREFIX]);
    h.update(canon.as_bytes());
    Ok(merkle::hash_to_string(&h.finalize()))
}

/// Verify `sig` against `signer`: the signature covers JCS(envelope without sig).
pub fn verify_record_sig(record_json: &str) -> Result<(), Error> {
    let mut m = parse_object(record_json)?;
    let sig = match m.remove("sig") {
        Some(Value::String(s)) => s,
        _ => return Err(Error::new("record has no sig")),
    };
    let signer = match m.get("signer") {
        Some(Value::String(s)) => s.clone(),
        _ => return Err(Error::new("record has no signer")),
    };
    let msg = jcs::canonicalize(&Value::Object(m))?;
    did::verify_sig(&signer, &sig, msg.as_bytes())
}
