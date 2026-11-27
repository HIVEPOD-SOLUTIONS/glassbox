//! The Rust verifier must give the same verdict as the Go verifier (lib/attest) on every case in
//! lib/testdata/attest-vectors.json. Everything in that file is synthetic (a test root, not AWS).

use glassbox_attest::error::CODES;
use glassbox_attest::verify::{pinned_root_der, verify_json, AWS_ROOT_SHA256};
use serde_json::Value;
use sha2::{Digest, Sha256};

fn load(name: &str) -> Option<Value> {
    let path = format!("{}/../../lib/testdata/{name}", env!("CARGO_MANIFEST_DIR"));
    let raw = std::fs::read_to_string(path).ok()?;
    Some(serde_json::from_str(&raw).unwrap())
}

fn hexs(b: &[u8]) -> String {
    b.iter().map(|x| format!("{x:02x}")).collect()
}

#[test]
fn pinned_root_matches_the_published_fingerprint() {
    // Copied from https://docs.aws.amazon.com/enclaves/latest/user/verify-root.html, colons removed.
    const PUBLISHED: &str = "641a0321a3e244efe456463195d606317ed7cdcc3c1756e09893f3c68f79bb5b";
    assert_eq!(AWS_ROOT_SHA256, PUBLISHED);
    let der = pinned_root_der().expect("embedded root matches");
    assert_eq!(hexs(&Sha256::digest(&der)), PUBLISHED);
}

#[test]
fn agrees_with_go_on_every_vector() {
    let v = load("attest-vectors.json").expect("lib/testdata/attest-vectors.json");
    assert_eq!(v["aws_root_sha256"], AWS_ROOT_SHA256);
    let cases = v["cases"].as_array().unwrap();
    assert!(cases.len() >= 40, "only {} cases", cases.len());
    let mut oks = 0;
    for c in cases {
        let name = c["name"].as_str().unwrap();
        let out: Value = serde_json::from_str(&verify_json(&c["request"].to_string())).unwrap();
        let want = &c["expect"];
        if want["ok"] == true {
            oks += 1;
            assert_eq!(out["ok"], true, "{name}: want ok, got {out}");
            let s = &out["summary"];
            assert_eq!(s["chain_checked"], true, "{name}");
            assert_eq!(
                s["policy_checked"],
                !c["request"]["policy"].is_null(),
                "{name}"
            );
            assert_eq!(
                s["receipt_checked"],
                !c["request"]["receipt"].is_null(),
                "{name}"
            );
        } else {
            let code = want["error"].as_str().unwrap();
            assert!(CODES.contains(&code), "{name}: unknown code {code}");
            assert_eq!(out["ok"], false, "{name}: want {code}, verified");
            assert_eq!(out["error"], code, "{name}: {out}");
        }
    }
    assert!(oks >= 8, "too few positive vectors");
}

#[test]
fn real_documents_verify_against_the_aws_root() {
    // Optional: lib/testdata/attest-real.json holds documents from real Nitro enclaves, each with
    // where it came from. Absent in this repository unless one was added.
    let Some(f) = load("attest-real.json") else {
        eprintln!("no real Nitro document vector present");
        return;
    };
    for c in f["cases"].as_array().unwrap() {
        let req = serde_json::json!({ "document_b64": c["document_b64"], "now": c["now"] });
        let out: Value = serde_json::from_str(&verify_json(&req.to_string())).unwrap();
        assert_eq!(out["ok"], true, "{} ({}): {out}", c["name"], c["source"]);
    }
}

#[test]
fn bad_json_is_a_specific_error() {
    let out: Value = serde_json::from_str(&verify_json("{")).unwrap();
    assert_eq!(out["error"], "bad_request");
}
