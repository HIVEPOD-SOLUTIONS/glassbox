//! Browser exports for delegation tokens: JSON strings in, JSON strings out.
//!
//! A token is a bearer credential, so these run entirely on the person's machine: nothing here
//! talks to a server. Use them to read what a token grants and to try a request against it with
//! the same authorizer the gateway runs.

use base64::{
    engine::general_purpose::{STANDARD, URL_SAFE_NO_PAD},
    Engine,
};
use biscuit_auth::UnverifiedBiscuit;
use glassbox_delegation as dlg;
use serde_json::{json, Value};

/// A root public key from a `did:key:z…` (multibase base58btc of 0xed01 || pubkey).
fn root_from_did(did: &str) -> Result<dlg::PublicKey, String> {
    let rest = did
        .strip_prefix("did:key:z")
        .ok_or("the root key must be a did:key")?;
    let raw = bs58::decode(rest)
        .into_vec()
        .map_err(|_| "the root key is not valid base58")?;
    if raw.len() != 34 || raw[0] != 0xed || raw[1] != 0x01 {
        return Err("the root key is not an ed25519 did:key".into());
    }
    dlg::public_key_from_bytes(&raw[2..]).map_err(|e| e.to_string())
}

/// Tokens travel as base64; accept standard and URL-safe, with or without padding or whitespace.
fn decode_token(b64: &str) -> Result<Vec<u8>, String> {
    let clean: String = b64.chars().filter(|c| !c.is_whitespace()).collect();
    let clean = clean.trim_end_matches('=');
    STANDARD
        .decode(format!("{clean}{}", "=".repeat((4 - clean.len() % 4) % 4)))
        .or_else(|_| URL_SAFE_NO_PAD.decode(clean))
        .map_err(|_| "that is not a base64 token".to_string())
}

/// Pull what the authority block grants out of its printed Datalog.
fn summarize(block: &str) -> Value {
    let (mut agent, mut tools, mut expiry) = (None, Vec::new(), None);
    let (mut per_tx, mut per_period) = (None, None);
    for line in block.lines().map(str::trim) {
        if let Some(r) = line.strip_prefix("agent(\"") {
            agent = r.split('"').next().map(str::to_string);
        } else if let Some(r) = line.strip_prefix("right(\"") {
            let mut p = r.split('"');
            if let (Some(server), _, Some(op)) = (p.next(), p.next(), p.next()) {
                tools.push(format!("{server}.{op}"));
            }
        } else if let Some(r) = line.strip_prefix("check if time($t), $t <= ") {
            expiry = Some(r.trim_end_matches([';', ',']).to_string());
        } else if let Some(r) = line.strip_prefix("check if amount_cents($a), $a <= ") {
            per_tx = r.trim_end_matches([';', ',']).parse::<i64>().ok();
        } else if let Some(r) = line.strip_prefix("check if period_total_cents($p), $p <= ") {
            per_period = r.trim_end_matches([';', ',']).parse::<i64>().ok();
        }
    }
    json!({ "agent": agent, "tools": tools, "expires": expiry,
            "per_tx_cents": per_tx, "per_period_cents": per_period, "moves_money": per_tx.is_some() })
}

/// Read a token and check its signature chain against the charity root key.
pub fn inspect(token_b64: &str, root_did: &str) -> Value {
    let fail = |e: String| json!({ "ok": false, "error": e });
    let bytes = match decode_token(token_b64) {
        Ok(b) => b,
        Err(e) => return fail(e),
    };
    let tok = match UnverifiedBiscuit::from(&bytes) {
        Ok(t) => t,
        Err(e) => return fail(format!("this is not a delegation token: {e}")),
    };
    let blocks: Vec<String> = (0..tok.block_count())
        .filter_map(|i| tok.print_block_source(i).ok())
        .collect();
    let signature = match root_from_did(root_did) {
        Ok(root) => match dlg::verify_signature(&root, &bytes) {
            Ok(()) => json!({ "valid": true }),
            Err((_, why)) => json!({ "valid": false, "error": why }),
        },
        Err(e) => json!({ "valid": null, "error": e }),
    };
    json!({
        "ok": true,
        "token_hash": dlg::token_hash(&bytes),
        "signature": signature,
        "summary": summarize(blocks.first().map(String::as_str).unwrap_or("")),
        "attenuations": blocks.len().saturating_sub(1),
        "blocks": blocks,
    })
}

/// Run the gateway's authorizer on one call. `request` carries `tool`, `now_unix` and the facts
/// the gateway would establish: `amount_cents`, `period_total_cents`, `approval_valid`,
/// `recipient_verified`.
pub fn authorize(token_b64: &str, root_did: &str, request: &str) -> Value {
    let fail = |e: String| json!({ "ok": false, "error": e });
    let bytes = match decode_token(token_b64) {
        Ok(b) => b,
        Err(e) => return fail(e),
    };
    let root = match root_from_did(root_did) {
        Ok(r) => r,
        Err(e) => return fail(e),
    };
    let r: Value = match serde_json::from_str(request) {
        Ok(v) => v,
        Err(e) => return fail(format!("bad request: {e}")),
    };
    let (Some(tool), Some(now)) = (r["tool"].as_str(), r["now_unix"].as_i64()) else {
        return fail("request needs tool and now_unix".into());
    };
    let req = dlg::Request {
        tool: tool.to_string(),
        now: dlg::from_unix_secs(now),
        amount_cents: r["amount_cents"].as_i64(),
        period_total_cents: r["period_total_cents"].as_i64(),
        approval_valid: r["approval_valid"].as_bool().unwrap_or(false),
        recipient_verified: r["recipient_verified"].as_bool().unwrap_or(false),
    };
    let v = dlg::authorize(&root, &bytes, &req);
    json!({ "ok": true, "allowed": v.allowed(), "agent": v.agent,
            "failed_check": v.failed_check_name(), "error": v.error })
}

#[cfg(target_arch = "wasm32")]
mod wasm {
    use wasm_bindgen::prelude::*;

    /// Read a token and check its signature against `root_did`. Returns JSON.
    #[wasm_bindgen(js_name = inspectToken)]
    pub fn inspect_token(token_b64: &str, root_did: &str) -> String {
        super::inspect(token_b64, root_did).to_string()
    }

    /// Run the gateway's authorizer on one call. Returns JSON.
    #[wasm_bindgen(js_name = authorizeToken)]
    pub fn authorize_token(token_b64: &str, root_did: &str, request_json: &str) -> String {
        super::authorize(token_b64, root_did, request_json).to_string()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn vectors() -> Value {
        let raw = std::fs::read_to_string(concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../lib/testdata/vectors.json"
        ))
        .unwrap();
        serde_json::from_str(&raw).unwrap()
    }

    fn root_did(v: &Value) -> String {
        did_of(v["biscuit"]["root_pub"].as_str().unwrap())
    }

    #[test]
    fn reads_a_go_issued_money_token() {
        let v = vectors();
        let tok = v["biscuit"]["tokens"][0]["token_b64"].as_str().unwrap();
        let out = inspect(tok, &root_did(&v));
        assert_eq!(out["ok"], true, "{out}");
        assert_eq!(out["signature"]["valid"], true, "{out}");
        assert_eq!(out["summary"]["moves_money"], true, "{out}");
        assert!(
            out["summary"]["tools"]
                .as_array()
                .unwrap()
                .iter()
                .any(|t| t == "treasury.pay"),
            "{out}"
        );
        assert!(
            out["summary"]["per_tx_cents"].as_i64().unwrap() > 0,
            "{out}"
        );
    }

    #[test]
    fn a_different_root_key_fails_the_signature() {
        let v = vectors();
        let tok = v["biscuit"]["tokens"][0]["token_b64"].as_str().unwrap();
        let other = "did:key:z6MkpoMPyAYgkNHavwuKgsfPatUEXBhZbmgANJUB5BmwXpWs"; // the API key, not the root
        assert_eq!(inspect(tok, other)["signature"]["valid"], false);
        assert_eq!(inspect("not a token", other)["ok"], false);
    }

    fn did_of(pub_hex: &str) -> String {
        let mut raw = vec![0xed, 0x01];
        raw.extend((0..32).map(|i| u8::from_str_radix(&pub_hex[i * 2..i * 2 + 2], 16).unwrap()));
        format!("did:key:z{}", bs58::encode(raw).into_string())
    }

    #[test]
    fn authorizer_matches_every_go_verdict() {
        use time::{format_description::well_known::Rfc3339, OffsetDateTime};
        let v = vectors();
        let mut ran = 0;
        for t in v["biscuit"]["tokens"].as_array().unwrap() {
            for c in t["cases"].as_array().unwrap() {
                let mut req = c["request"].clone();
                let now = OffsetDateTime::parse(req["now"].as_str().unwrap(), &Rfc3339).unwrap();
                req["now_unix"] = now.unix_timestamp().into();
                let out = authorize(
                    t["token_b64"].as_str().unwrap(),
                    &did_of(c["root_pub"].as_str().unwrap()),
                    &req.to_string(),
                );
                let want = &c["expect"];
                let label = format!("{} / {}: {out}", t["name"], c["name"]);
                assert_eq!(out["allowed"], want["allowed"], "{label}");
                assert_eq!(out["failed_check"], want["failed_check"], "{label}");
                ran += 1;
            }
        }
        assert!(ran >= 15, "only {ran} cases ran");
    }
}
