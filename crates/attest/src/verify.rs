//! Verifying an attestation document, optionally against a manifest policy and an aws-nitro receipt.
//!
//! The JSON request and verdict are the contract shared with the Go verifier (lib/attest) and the
//! browser. See docs/attestation.md for what each check proves.

use crate::chain;
use crate::document::{self, Document};
use crate::error::{err, AttestError, Result};
use base64::engine::general_purpose::STANDARD as B64;
use base64::Engine;
use ed25519_dalek::{Signature as EdSig, Verifier, VerifyingKey as EdKey};
use p384::ecdsa::signature::hazmat::PrehashVerifier;
use p384::ecdsa::Signature;
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256, Sha384};
use std::collections::BTreeMap;

/// SHA-256 of the DER of the AWS Nitro Enclaves root certificate (G1), as published by AWS at
/// https://docs.aws.amazon.com/enclaves/latest/user/verify-root.html
pub const AWS_ROOT_SHA256: &str =
    "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b";
const AWS_ROOT_PEM: &str = include_str!("../../../lib/attest/aws_nitro_root_g1.crt");
/// How far ahead of `now` a document's timestamp may be (clock skew), seconds.
pub const MAX_FUTURE_SKEW_SECS: i64 = 300;
/// Domain separation for the enclave signature over an inference.
pub const RECEIPT_DOMAIN: &str = "glassbox-nitro-receipt-v1";

pub fn hex(b: &[u8]) -> String {
    const D: &[u8; 16] = b"0123456789abcdef";
    let mut s = String::with_capacity(b.len() * 2);
    for x in b {
        s.push(D[(x >> 4) as usize] as char);
        s.push(D[(x & 15) as usize] as char);
    }
    s
}

fn unhex(s: &str) -> Option<Vec<u8>> {
    if !s.len().is_multiple_of(2) || !s.is_ascii() {
        return None;
    }
    (0..s.len() / 2)
        .map(|i| u8::from_str_radix(&s[2 * i..2 * i + 2], 16).ok())
        .collect()
}

/// DER bytes of the first certificate in a PEM string.
pub fn pem_to_der(pem: &str) -> Option<Vec<u8>> {
    let body: String = pem
        .lines()
        .skip_while(|l| !l.starts_with("-----BEGIN CERTIFICATE-----"))
        .skip(1)
        .take_while(|l| !l.starts_with("-----END CERTIFICATE-----"))
        .map(|l| l.trim())
        .collect();
    B64.decode(body).ok()
}

/// The embedded AWS root, after checking it against the published fingerprint.
pub fn pinned_root_der() -> Result<Vec<u8>> {
    let der = pem_to_der(AWS_ROOT_PEM)
        .ok_or_else(|| AttestError::new("root_pin_failed", "embedded root is not valid PEM"))?;
    if hex(&Sha256::digest(&der)) != AWS_ROOT_SHA256 {
        return err(
            "root_pin_failed",
            "embedded root does not match the published fingerprint",
        );
    }
    Ok(der)
}

#[derive(Deserialize, Default)]
pub struct Policy {
    #[serde(default)]
    pub r#type: String,
    #[serde(default)]
    pub pcr0: String,
    #[serde(default)]
    pub pcr1: String,
    #[serde(default)]
    pub pcr2: String,
    #[serde(default)]
    pub pcr8: Option<String>,
    #[serde(default)]
    pub max_age_seconds: u64,
}

#[derive(Deserialize, Default)]
pub struct Attestation {
    #[serde(default)]
    pub r#type: String,
    #[serde(default)]
    pub digest: String,
    #[serde(default)]
    pub enclave_key: String,
    #[serde(default)]
    pub enclave_sig: String,
    #[serde(default)]
    pub pcr0: String,
    #[serde(default)]
    pub pcr1: String,
    #[serde(default)]
    pub pcr2: String,
    #[serde(default)]
    pub pcr8: Option<String>,
}

#[derive(Deserialize, Default)]
pub struct Receipt {
    #[serde(default)]
    pub model_digest: String,
    #[serde(default)]
    pub input_hash: String,
    #[serde(default)]
    pub output_hash: String,
    #[serde(default)]
    pub attestation: Attestation,
}

#[derive(Deserialize, Default)]
pub struct Expect {
    #[serde(default)]
    pub user_data_hex: Option<String>,
    #[serde(default)]
    pub public_key_hex: Option<String>,
    #[serde(default)]
    pub nonce_hex: Option<String>,
}

#[derive(Deserialize)]
pub struct Request {
    pub document_b64: String,
    /// PEM of the trusted root. Omit it to use the pinned AWS Nitro root; set it only in tests.
    #[serde(default)]
    pub root_pem: Option<String>,
    /// Unix seconds: the moment the document is judged at (certificate validity, freshness).
    pub now: i64,
    #[serde(default)]
    pub policy: Option<Policy>,
    #[serde(default)]
    pub receipt: Option<Receipt>,
    #[serde(default)]
    pub expect: Option<Expect>,
}

#[derive(Serialize, Debug)]
pub struct Summary {
    pub module_id: String,
    pub timestamp_ms: u64,
    pub pcrs: BTreeMap<String, String>,
    pub public_key_hex: Option<String>,
    pub user_data_hex: Option<String>,
    pub nonce_hex: Option<String>,
    pub document_digest: String,
    pub root_sha256: String,
    /// What was actually checked, so a caller never claims more than was done.
    pub chain_checked: bool,
    pub policy_checked: bool,
    pub receipt_checked: bool,
}

pub fn pub_from_did(did: &str) -> Option<[u8; 32]> {
    let rest = did.strip_prefix("did:key:z")?;
    let raw = bs58::decode(rest).into_vec().ok()?;
    if raw.len() != 34 || raw[..2] != [0xed, 0x01] {
        return None;
    }
    raw[2..].try_into().ok()
}

fn check_policy(p: &Policy, d: &Document, now: i64) -> Result<()> {
    if p.r#type != "aws-nitro" {
        return err(
            "policy_type",
            format!("attestation policy type {:?} is not supported", p.r#type),
        );
    }
    if p.max_age_seconds == 0 {
        return err("policy_invalid", "max_age_seconds must be at least 1");
    }
    let mut want: Vec<(u8, &str)> = vec![(0, &p.pcr0), (1, &p.pcr1), (2, &p.pcr2)];
    if let Some(p8) = &p.pcr8 {
        want.push((8, p8));
    }
    for (i, v) in &want {
        if v.len() != 96 || unhex(v).is_none() || *v != v.to_ascii_lowercase() {
            return err(
                "policy_invalid",
                format!("policy pcr{i} must be 96 lowercase hex characters"),
            );
        }
    }
    // A debug-mode enclave reports all-zero PCRs: they identify no image, so a policy may not allow them.
    for (i, v) in &want {
        if v.bytes().all(|c| c == b'0') {
            return err("policy_invalid", format!("policy pcr{i} is all zeros (a debug-mode enclave reports zero PCRs and proves nothing)"));
        }
    }
    for (i, v) in &want {
        match d.pcrs.get(i) {
            None => return err("pcr_missing", format!("the document has no PCR{i}")),
            Some(got) if hex(got) != *v => {
                return err(
                    "pcr_mismatch",
                    format!("PCR{i} is not the value the manifest allows"),
                )
            }
            _ => {}
        }
    }
    let age_ms = i128::from(now) * 1000 - i128::from(d.timestamp_ms);
    if age_ms > i128::from(p.max_age_seconds) * 1000 {
        return err(
            "stale",
            "the attestation document is older than the manifest allows",
        );
    }
    Ok(())
}

fn out_user_data(output_hash: &str) -> Option<Vec<u8>> {
    unhex(output_hash.strip_prefix("sha256:")?).filter(|b| b.len() == 32)
}

/// The message the enclave key signs: it binds model, input and output.
pub fn receipt_message(r: &Receipt) -> Vec<u8> {
    format!(
        "{RECEIPT_DOMAIN}\n{}\n{}\n{}",
        r.model_digest, r.input_hash, r.output_hash
    )
    .into_bytes()
}

fn check_receipt(r: &Receipt, doc_bytes: &[u8], d: &Document) -> Result<()> {
    let a = &r.attestation;
    if a.r#type != "aws-nitro" {
        return err("receipt_type", "receipt attestation type is not aws-nitro");
    }
    let want_digest = format!("sha256:{}", hex(&Sha256::digest(doc_bytes)));
    if a.digest != want_digest {
        return err(
            "receipt_digest_mismatch",
            "the receipt names a different attestation document",
        );
    }
    let mut echo: Vec<(u8, &str)> = vec![(0, &a.pcr0), (1, &a.pcr1), (2, &a.pcr2)];
    if let Some(p8) = &a.pcr8 {
        echo.push((8, p8));
    }
    for (i, v) in echo {
        if d.pcrs.get(&i).map(|g| hex(g)).as_deref() != Some(v) {
            return err(
                "receipt_pcr_mismatch",
                format!("the receipt's pcr{i} is not the document's"),
            );
        }
    }
    let Some(ud) = out_user_data(&r.output_hash) else {
        return err("receipt_invalid", "output_hash must be sha256:<64 hex>");
    };
    if d.user_data.as_deref() != Some(ud.as_slice()) {
        return err(
            "user_data_mismatch",
            "the attested user_data is not this receipt's output hash",
        );
    }
    let Some(pk) = pub_from_did(&a.enclave_key) else {
        return err("receipt_invalid", "enclave_key must be an ed25519 did:key");
    };
    if d.public_key.as_deref() != Some(pk.as_slice()) {
        return err(
            "public_key_mismatch",
            "the attested public key is not the receipt's enclave key",
        );
    }
    let sig = a
        .enclave_sig
        .strip_prefix("ed25519:")
        .and_then(|s| B64.decode(s).ok())
        .and_then(|b| <[u8; 64]>::try_from(b).ok())
        .map(|b| EdSig::from_bytes(&b));
    let ok = match (sig, EdKey::from_bytes(&pk)) {
        (Some(s), Ok(k)) => k.verify(&receipt_message(r), &s).is_ok(),
        _ => false,
    };
    if !ok {
        return err(
            "enclave_sig_invalid",
            "the enclave's signature over the inference does not verify",
        );
    }
    Ok(())
}

fn check_expect(e: &Expect, d: &Document) -> Result<()> {
    let cmp = |want: &Option<String>,
               got: &Option<Vec<u8>>,
               code: &'static str,
               what: &str|
     -> Result<()> {
        if let Some(w) = want {
            if got.as_ref().map(|g| hex(g)).as_deref() != Some(w.as_str()) {
                return err(
                    code,
                    format!("the document's {what} is not the expected value"),
                );
            }
        }
        Ok(())
    };
    cmp(
        &e.user_data_hex,
        &d.user_data,
        "user_data_mismatch",
        "user_data",
    )?;
    cmp(
        &e.public_key_hex,
        &d.public_key,
        "public_key_mismatch",
        "public_key",
    )?;
    cmp(&e.nonce_hex, &d.nonce, "nonce_mismatch", "nonce")
}

/// Verify a document. Order of checks (a vector with one fault has exactly one expected error):
/// structure, certificate chain, COSE signature, timestamp, policy, receipt, expectations.
pub fn verify(req: &Request) -> Result<Summary> {
    let bytes = B64
        .decode(req.document_b64.trim())
        .map_err(|_| AttestError::new("bad_request", "document_b64 is not base64"))?;
    let doc = document::parse(&bytes)?;

    let root = match &req.root_pem {
        Some(p) => pem_to_der(p)
            .ok_or_else(|| AttestError::new("bad_request", "root_pem is not a PEM certificate"))?,
        None => pinned_root_der()?,
    };
    let leaf = chain::verify_chain(
        std::slice::from_ref(&root),
        &doc.cabundle,
        &doc.certificate,
        req.now,
    )?;

    let sig = Signature::from_slice(&doc.signature)
        .map_err(|_| AttestError::new("cose_signature_invalid", "malformed signature"))?;
    let digest = Sha384::digest(document::sig_structure(&doc.protected, &doc.payload));
    leaf.key().verify_prehash(&digest, &sig).map_err(|_| {
        AttestError::new(
            "cose_signature_invalid",
            "the document is not signed by its leaf certificate",
        )
    })?;

    if i128::from(doc.timestamp_ms)
        > (i128::from(req.now) + i128::from(MAX_FUTURE_SKEW_SECS)) * 1000
    {
        return err("timestamp_future", "the document is dated in the future");
    }
    if let Some(p) = &req.policy {
        check_policy(p, &doc, req.now)?;
    }
    if let Some(r) = &req.receipt {
        check_receipt(r, &bytes, &doc)?;
    }
    if let Some(e) = &req.expect {
        check_expect(e, &doc)?;
    }

    Ok(Summary {
        module_id: doc.module_id.clone(),
        timestamp_ms: doc.timestamp_ms,
        pcrs: doc
            .pcrs
            .iter()
            .map(|(i, v)| (i.to_string(), hex(v)))
            .collect(),
        public_key_hex: doc.public_key.as_deref().map(hex),
        user_data_hex: doc.user_data.as_deref().map(hex),
        nonce_hex: doc.nonce.as_deref().map(hex),
        document_digest: format!("sha256:{}", hex(&Sha256::digest(&bytes))),
        root_sha256: hex(&Sha256::digest(&root)),
        chain_checked: true,
        policy_checked: req.policy.is_some(),
        receipt_checked: req.receipt.is_some(),
    })
}

/// JSON in, JSON out: `{"ok":true,"summary":{..}}` or `{"ok":false,"error":"code","detail":".."}`.
pub fn verify_json(request: &str) -> String {
    let out = match serde_json::from_str::<Request>(request) {
        Err(e) => Err(AttestError::new("bad_request", e.to_string())),
        Ok(req) => verify(&req),
    };
    match out {
        Ok(s) => serde_json::json!({ "ok": true, "summary": s }).to_string(),
        Err(e) => {
            serde_json::json!({ "ok": false, "error": e.code, "detail": e.detail }).to_string()
        }
    }
}
