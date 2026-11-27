//! COSE_Sign1 and Nitro attestation document structure, with the field checks that need no
//! cryptography. Field rules come from the AWS Nitro Enclaves documentation ("Verifying the root of
//! trust"): digest SHA384, 1 to 32 PCRs indexed 0..31, certificates at most 1024 bytes,
//! public_key, user_data and nonce at most 1024 bytes.

use crate::cbor::{self, Value};
use crate::error::{err, Result};
use std::collections::BTreeMap;

pub const MAX_BLOB: usize = 1024;
pub const MAX_CABUNDLE: usize = 8;
pub const MAX_MODULE_ID: usize = 256;
/// Largest COSE document accepted. Real documents are about 4 to 6 KB.
pub const MAX_DOCUMENT: usize = 64 * 1024;
pub const PCR_LEN: usize = 48;

#[derive(Debug, Clone)]
pub struct Document {
    pub module_id: String,
    pub timestamp_ms: u64,
    pub pcrs: BTreeMap<u8, Vec<u8>>,
    pub certificate: Vec<u8>,
    pub cabundle: Vec<Vec<u8>>,
    pub public_key: Option<Vec<u8>>,
    pub user_data: Option<Vec<u8>>,
    pub nonce: Option<Vec<u8>>,
    /// The three parts of COSE_Sign1 that the signature covers or is.
    pub protected: Vec<u8>,
    pub payload: Vec<u8>,
    pub signature: Vec<u8>,
}

fn text_key<'a>(m: &'a [(Value, Value)], k: &str) -> Option<&'a Value> {
    m.iter()
        .find(|(kk, _)| matches!(kk, Value::Text(t) if t == k))
        .map(|(_, v)| v)
}

fn bytes_field(m: &[(Value, Value)], k: &str, required: bool) -> Result<Option<Vec<u8>>> {
    match text_key(m, k) {
        None | Some(Value::Null) if !required => Ok(None),
        Some(Value::Bytes(b)) => {
            if b.len() > MAX_BLOB {
                return err(
                    "doc_field_size",
                    format!("{k} is {} bytes (at most {MAX_BLOB})", b.len()),
                );
            }
            Ok(Some(b.clone()))
        }
        _ => err(
            "doc_malformed",
            format!("{k} is missing or not a byte string"),
        ),
    }
}

pub fn parse(bytes: &[u8]) -> Result<Document> {
    if bytes.len() > MAX_DOCUMENT {
        return err(
            "doc_field_size",
            format!("document is {} bytes (at most {MAX_DOCUMENT})", bytes.len()),
        );
    }
    let top =
        cbor::decode(bytes).map_err(|e| crate::error::AttestError::new("cbor_malformed", e))?;
    let top = match top {
        Value::Tag(18, inner) => *inner,
        Value::Tag(t, _) => {
            return err(
                "cose_malformed",
                format!("CBOR tag {t}, want 18 (COSE_Sign1) or none"),
            )
        }
        v => v,
    };
    let Value::Array(parts) = top else {
        return err("cose_malformed", "COSE_Sign1 must be a CBOR array");
    };
    let [Value::Bytes(protected), Value::Map(_), Value::Bytes(payload), Value::Bytes(signature)] =
        &parts[..]
    else {
        return err(
            "cose_malformed",
            "COSE_Sign1 must be [protected bstr, unprotected map, payload bstr, signature bstr]",
        );
    };

    // Protected header: {1: -35} (alg ES384).
    let hdr = cbor::decode(protected).map_err(|e| {
        crate::error::AttestError::new("cose_malformed", format!("protected header: {e}"))
    })?;
    let alg = hdr
        .as_map()
        .and_then(|m| m.iter().find(|(k, _)| *k == Value::Uint(1)))
        .map(|(_, v)| v.clone());
    if alg != Some(Value::Nint(34)) {
        return err("cose_alg", "protected header alg is not ES384 (-35)");
    }
    if signature.len() != 96 {
        return err(
            "cose_malformed",
            format!("signature is {} bytes, ES384 needs 96", signature.len()),
        );
    }

    let doc = cbor::decode(payload)
        .map_err(|e| crate::error::AttestError::new("doc_malformed", format!("payload: {e}")))?;
    let Value::Map(m) = &doc else {
        return err("doc_malformed", "payload is not a CBOR map");
    };

    let module_id = match text_key(m, "module_id") {
        Some(Value::Text(t)) => t.clone(),
        _ => return err("doc_malformed", "module_id is missing or not text"),
    };
    let digest = match text_key(m, "digest") {
        Some(Value::Text(t)) => t.clone(),
        _ => return err("doc_malformed", "digest is missing or not text"),
    };
    let timestamp_ms = match text_key(m, "timestamp") {
        Some(Value::Uint(t)) => *t,
        _ => {
            return err(
                "doc_malformed",
                "timestamp is missing or not an unsigned integer",
            )
        }
    };
    let pcr_map = match text_key(m, "pcrs") {
        Some(Value::Map(p)) => p,
        _ => return err("doc_malformed", "pcrs is missing or not a map"),
    };
    let certificate = bytes_field(m, "certificate", true)?.unwrap();
    let cabundle = match text_key(m, "cabundle") {
        Some(Value::Array(a)) => a,
        _ => return err("doc_malformed", "cabundle is missing or not an array"),
    };
    let public_key = bytes_field(m, "public_key", false)?;
    let user_data = bytes_field(m, "user_data", false)?;
    let nonce = bytes_field(m, "nonce", false)?;

    if digest != "SHA384" {
        return err(
            "doc_digest",
            format!("digest is {digest:?}, want \"SHA384\""),
        );
    }
    if timestamp_ms == 0 {
        return err("doc_timestamp", "timestamp is zero");
    }
    if pcr_map.is_empty() || pcr_map.len() > 32 {
        return err("doc_pcrs", format!("{} PCRs, want 1 to 32", pcr_map.len()));
    }
    let mut pcrs = BTreeMap::new();
    for (k, v) in pcr_map {
        let (Value::Uint(i), Value::Bytes(b)) = (k, v) else {
            return err("doc_pcrs", "a PCR entry is not (uint index, byte string)");
        };
        if *i > 31 {
            return err("doc_pcrs", format!("PCR index {i} is above 31"));
        }
        if b.len() != PCR_LEN {
            return err(
                "doc_pcrs",
                format!("PCR{i} is {} bytes, want {PCR_LEN}", b.len()),
            );
        }
        pcrs.insert(*i as u8, b.clone());
    }
    if module_id.is_empty() || module_id.len() > MAX_MODULE_ID {
        return err("doc_field_size", "module_id is empty or too long");
    }
    if cabundle.is_empty() || cabundle.len() > MAX_CABUNDLE {
        return err(
            "doc_field_size",
            format!(
                "cabundle has {} certificates, want 1 to {MAX_CABUNDLE}",
                cabundle.len()
            ),
        );
    }
    let mut bundle = Vec::new();
    for c in cabundle {
        let Value::Bytes(c) = c else {
            return err("doc_malformed", "a cabundle entry is not a byte string");
        };
        if c.is_empty() || c.len() > MAX_BLOB {
            return err(
                "doc_field_size",
                format!(
                    "a cabundle certificate is {} bytes (1 to {MAX_BLOB})",
                    c.len()
                ),
            );
        }
        bundle.push(c.clone());
    }
    if certificate.is_empty() {
        return err("doc_field_size", "certificate is empty");
    }

    Ok(Document {
        module_id,
        timestamp_ms,
        pcrs,
        certificate,
        cabundle: bundle,
        public_key,
        user_data,
        nonce,
        protected: protected.clone(),
        payload: payload.clone(),
        signature: signature.clone(),
    })
}

/// COSE Sig_structure: ["Signature1", protected, h'', payload], CBOR-encoded.
pub fn sig_structure(protected: &[u8], payload: &[u8]) -> Vec<u8> {
    let mut out = vec![0x84, 0x6a];
    out.extend_from_slice(b"Signature1");
    cbor::push_bstr(&mut out, protected);
    cbor::push_bstr(&mut out, &[]);
    cbor::push_bstr(&mut out, payload);
    out
}
