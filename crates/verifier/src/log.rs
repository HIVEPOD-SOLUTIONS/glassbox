//! Whole-log verification: every record's leaf hash and signature, and the Merkle root of all of
//! them against a signed checkpoint. Together these prove the server handed over the complete,
//! untampered log the checkpoint commits to, without one inclusion proof per record.

use crate::{checkpoint, merkle, record};
use serde_json::{json, Value};

/// `entries_json` is the log's entries oldest first (`{index, leaf_hash, record}`); the first
/// `checkpoint.size` of them are checked. Returns `{"ok","size","root_ok","bad":[{"index","error"}]}`
/// or `{"ok":false,"error"}` when the checkpoint or the entry list is unusable.
pub fn verify_log(entries_json: &str, checkpoint_json: &str) -> Value {
    let fail = |msg: String| json!({ "ok": false, "error": msg });
    let cp = match checkpoint::verify_checkpoint(checkpoint_json) {
        Ok(cp) => cp,
        Err(e) => return fail(format!("checkpoint: {e}")),
    };
    let entries: Vec<Value> = match serde_json::from_str(entries_json) {
        Ok(v) => v,
        Err(e) => return fail(format!("bad entries: {e}")),
    };
    let size = cp.size as usize;
    if entries.len() < size {
        return fail(format!(
            "log has {} entries, the checkpoint commits to {size}",
            entries.len()
        ));
    }

    let mut bad = Vec::new();
    let mut leaves = Vec::with_capacity(size);
    for (i, e) in entries.iter().take(size).enumerate() {
        let mut flag = |msg: &str| bad.push(json!({ "index": i, "error": msg }));
        if e["index"].as_u64() != Some(i as u64) {
            flag("entry is out of order");
        }
        let rec = serde_json::to_string(&e["record"]).unwrap_or_default();
        match record::leaf_hash(&rec) {
            Ok(h) => {
                if e["leaf_hash"].as_str() != Some(h.as_str()) {
                    flag("leaf hash does not match the record");
                }
                // The tree is built from what we computed, never from what the server claims.
                leaves.push(merkle::parse_hash(&h).unwrap_or([0; 32]));
            }
            Err(err) => {
                flag(&format!("record unreadable: {err}"));
                leaves.push([0; 32]);
            }
        }
        if let Err(err) = record::verify_record_sig(&rec) {
            flag(&err.to_string());
        }
    }
    let root_ok = merkle::hash_to_string(&merkle::root_from_leaves(&leaves)) == cp.root;
    json!({ "ok": root_ok && bad.is_empty(), "size": size, "root_ok": root_ok, "bad": bad })
}

/// Check one page of a log in a stream. `start` is the index of the first entry; each entry's
/// leaf hash and signature are checked. Returns `{"leaves":[sha256:..],"bad":[{"index","error"}]}`
/// where `leaves` are the leaf hashes this function computed (never the ones the server claimed).
pub fn verify_chunk(entries_json: &str, start: u64) -> Value {
    let entries: Vec<Value> = match serde_json::from_str(entries_json) {
        Ok(v) => v,
        Err(e) => {
            return json!({ "ok": false, "error": format!("bad entries: {e}"), "leaves": [], "bad": [] })
        }
    };
    let mut bad = Vec::new();
    let mut leaves = Vec::with_capacity(entries.len());
    for (i, e) in entries.iter().enumerate() {
        let index = start + i as u64;
        let mut flag = |msg: &str| bad.push(json!({ "index": index, "error": msg }));
        if e["index"].as_u64() != Some(index) {
            flag("entry is out of order");
        }
        let rec = serde_json::to_string(&e["record"]).unwrap_or_default();
        match record::leaf_hash(&rec) {
            Ok(h) => {
                if e["leaf_hash"].as_str() != Some(h.as_str()) {
                    flag("leaf hash does not match the record");
                }
                leaves.push(h);
            }
            Err(err) => {
                flag(&format!("record unreadable: {err}"));
                leaves.push(merkle::hash_to_string(&[0; 32]));
            }
        }
        if let Err(err) = record::verify_record_sig(&rec) {
            flag(&err.to_string());
        }
    }
    json!({ "ok": bad.is_empty(), "leaves": leaves, "bad": bad })
}
