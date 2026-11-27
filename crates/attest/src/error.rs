//! Every failure is a stable, machine-readable code plus a human-readable detail. The Go verifier
//! (lib/attest) uses the same codes, and the cross-language vectors compare them.

use std::fmt;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AttestError {
    pub code: &'static str,
    pub detail: String,
}

impl AttestError {
    pub fn new(code: &'static str, detail: impl Into<String>) -> Self {
        Self {
            code,
            detail: detail.into(),
        }
    }
}

impl fmt::Display for AttestError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}: {}", self.code, self.detail)
    }
}

impl std::error::Error for AttestError {}

pub type Result<T> = std::result::Result<T, AttestError>;

pub fn err<T>(code: &'static str, detail: impl Into<String>) -> Result<T> {
    Err(AttestError::new(code, detail))
}

/// All codes, for documentation and for the vector test (every code a vector expects must be listed).
pub const CODES: &[&str] = &[
    "bad_request",
    "cbor_malformed",
    "cose_malformed",
    "cose_alg",
    "doc_malformed",
    "doc_digest",
    "doc_timestamp",
    "doc_pcrs",
    "doc_field_size",
    "cert_parse",
    "chain_root_mismatch",
    "chain_alg",
    "chain_expired",
    "chain_not_yet_valid",
    "chain_critical_extension",
    "chain_not_ca",
    "chain_key_usage",
    "chain_path_len",
    "chain_signature",
    "cose_signature_invalid",
    "timestamp_future",
    "policy_type",
    "policy_invalid",
    "pcr_missing",
    "pcr_mismatch",
    "stale",
    "receipt_type",
    "receipt_invalid",
    "receipt_digest_mismatch",
    "receipt_pcr_mismatch",
    "user_data_mismatch",
    "public_key_mismatch",
    "nonce_mismatch",
    "enclave_sig_invalid",
    "root_pin_failed",
];
