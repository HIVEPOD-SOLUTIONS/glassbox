//! wasm-bindgen exports: JSON strings in, JSON or bool out.
//!
//! `verify*` functions that check a signature return `{"ok":true}` or `{"ok":false,"error":"..."}`
//! so the web app can show why a check failed. Inclusion and consistency return a bool.

use crate::{approval, checkpoint, jcs, log, merkle, record, Frontier};
use wasm_bindgen::prelude::*;

fn verdict<T>(r: Result<T, crate::Error>) -> String {
    match r {
        Ok(_) => r#"{"ok":true}"#.to_string(),
        Err(e) => serde_json::json!({ "ok": false, "error": e.0 }).to_string(),
    }
}

fn js_err(e: crate::Error) -> JsError {
    JsError::new(&e.0)
}

fn to_u64(n: f64) -> Option<u64> {
    (n.is_finite() && n >= 0.0 && n.fract() == 0.0 && n <= 9_007_199_254_740_991.0)
        .then_some(n as u64)
}

/// RFC 8785 canonical form of a JSON document.
#[wasm_bindgen(js_name = jcs)]
pub fn jcs_js(json: &str) -> Result<String, JsError> {
    jcs::canonicalize_str(json).map_err(js_err)
}

/// `sha256:<hex>` leaf hash of a record (envelope including sig).
#[wasm_bindgen(js_name = leafHash)]
pub fn leaf_hash_js(record_json: &str) -> Result<String, JsError> {
    record::leaf_hash(record_json).map_err(js_err)
}

/// Verify a record's signature. Returns `{"ok":bool,"error"?:string}`.
#[wasm_bindgen(js_name = verifyRecordSig)]
pub fn verify_record_sig_js(record_json: &str) -> String {
    verdict(record::verify_record_sig(record_json))
}

/// `proof_json` is a JSON array of `sha256:<hex>`.
#[wasm_bindgen(js_name = verifyInclusion)]
pub fn verify_inclusion_js(
    leaf: &str,
    index: f64,
    size: f64,
    proof_json: &str,
    root: &str,
) -> bool {
    let (Some(index), Some(size), Ok(proof)) = (
        to_u64(index),
        to_u64(size),
        serde_json::from_str::<Vec<String>>(proof_json),
    ) else {
        return false;
    };
    merkle::verify_inclusion(leaf, index, size, &proof, root)
}

/// `proof_json` is a JSON array of `sha256:<hex>`.
#[wasm_bindgen(js_name = verifyConsistency)]
pub fn verify_consistency_js(
    first: f64,
    second: f64,
    root1: &str,
    root2: &str,
    proof_json: &str,
) -> bool {
    let (Some(first), Some(second), Ok(proof)) = (
        to_u64(first),
        to_u64(second),
        serde_json::from_str::<Vec<String>>(proof_json),
    ) else {
        return false;
    };
    merkle::verify_consistency(first, second, root1, root2, &proof)
}

/// Verify a checkpoint's note and signature. Returns `{"ok":bool,"error"?:string}`.
#[wasm_bindgen(js_name = verifyCheckpoint)]
pub fn verify_checkpoint_js(checkpoint_json: &str) -> String {
    verdict(checkpoint::verify_checkpoint(checkpoint_json))
}

/// Verify a payout approval; `now` is an RFC 3339 instant (e.g. `new Date().toISOString()`).
#[wasm_bindgen(js_name = verifyApproval)]
pub fn verify_approval_js(
    approval_json: &str,
    rules_did: &str,
    case_id: &str,
    now: &str,
) -> String {
    verdict(approval::verify_approval(
        approval_json,
        rules_did,
        case_id,
        now,
    ))
}

/// Merkle root (`sha256:<hex>`) of `leaves_json`, a JSON array of `sha256:<hex>` leaf hashes.
#[wasm_bindgen(js_name = merkleRoot)]
pub fn merkle_root_js(leaves_json: &str) -> Result<String, JsError> {
    let leaves: Vec<String> =
        serde_json::from_str(leaves_json).map_err(|e| JsError::new(&e.to_string()))?;
    let raw = leaves
        .iter()
        .map(|l| merkle::parse_hash(l))
        .collect::<Result<Vec<_>, _>>()
        .map_err(js_err)?;
    Ok(merkle::hash_to_string(&merkle::root_from_leaves(&raw)))
}

/// Check every record's hash and signature and the Merkle root of the whole log against a signed
/// checkpoint. Returns `{"ok","size","root_ok","bad":[{"index","error"}]}` as JSON.
#[wasm_bindgen(js_name = verifyLog)]
pub fn verify_log_js(entries_json: &str, checkpoint_json: &str) -> String {
    log::verify_log(entries_json, checkpoint_json).to_string()
}

/// Check one page of entries starting at `start`. Returns `{"ok","leaves":[..],"bad":[..]}`.
#[wasm_bindgen(js_name = verifyChunk)]
pub fn verify_chunk_js(entries_json: &str, start: f64) -> String {
    match to_u64(start) {
        Some(start) => log::verify_chunk(entries_json, start).to_string(),
        None => r#"{"ok":false,"error":"bad start","leaves":[],"bad":[]}"#.to_string(),
    }
}

/// Append leaf hashes (`sha256:<hex>` array) to a frontier (`{"size","hashes"}` JSON; pass
/// `{"size":0,"hashes":[]}` to start). Returns the new frontier as JSON.
#[wasm_bindgen(js_name = frontierExtend)]
pub fn frontier_extend_js(frontier_json: &str, leaves_json: &str) -> Result<String, JsError> {
    let f: Frontier =
        serde_json::from_str(frontier_json).map_err(|e| JsError::new(&e.to_string()))?;
    let leaves: Vec<String> =
        serde_json::from_str(leaves_json).map_err(|e| JsError::new(&e.to_string()))?;
    let raw = leaves
        .iter()
        .map(|l| merkle::parse_hash(l))
        .collect::<Result<Vec<_>, _>>()
        .map_err(js_err)?;
    let out = f.extend(&raw).map_err(js_err)?;
    serde_json::to_string(&out).map_err(|e| JsError::new(&e.to_string()))
}

/// The Merkle root (`sha256:<hex>`) of a frontier.
#[wasm_bindgen(js_name = frontierRoot)]
pub fn frontier_root_js(frontier_json: &str) -> Result<String, JsError> {
    let f: Frontier =
        serde_json::from_str(frontier_json).map_err(|e| JsError::new(&e.to_string()))?;
    f.root().map(|r| merkle::hash_to_string(&r)).map_err(js_err)
}
