//! wasm-bindgen exports: JSON strings in, JSON out. Everything is a pure function.

use wasm_bindgen::prelude::*;

/// Verify an attestation document (and optionally a policy and an aws-nitro receipt).
/// Request and verdict shapes: see `verify::verify_json`.
#[wasm_bindgen(js_name = verifyAttestation)]
pub fn verify_attestation_js(request_json: &str) -> String {
    crate::verify::verify_json(request_json)
}

/// SHA-256 (hex) of the pinned AWS Nitro root certificate this build trusts, or an error string
/// starting with `error:` if the embedded certificate does not match the published fingerprint.
#[wasm_bindgen(js_name = pinnedRootSha256)]
pub fn pinned_root_sha256_js() -> String {
    match crate::verify::pinned_root_der() {
        Ok(_) => crate::verify::AWS_ROOT_SHA256.to_string(),
        Err(e) => format!("error: {e}"),
    }
}
