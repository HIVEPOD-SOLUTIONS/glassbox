//! Rust must agree with the Go implementation on everything in lib/testdata/vectors.json:
//! JCS output, leaf hashes, signature verdicts, tree proofs, checkpoints and approvals.

use glassbox_verifier::*;
use serde_json::Value;

fn load() -> Value {
    let raw = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../../lib/testdata/vectors.json"))
        .expect("lib/testdata/vectors.json (run GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestVectors in lib/)");
    serde_json::from_str(&raw).unwrap()
}

fn s(v: &Value) -> &str {
    v.as_str().unwrap()
}

fn strs(v: &Value) -> Vec<String> {
    v.as_array()
        .unwrap()
        .iter()
        .map(|x| s(x).to_string())
        .collect()
}

#[test]
fn jcs_matches_go() {
    let v = load();
    let cases = v["jcs"].as_array().unwrap();
    assert!(cases.len() >= 25);
    for c in cases {
        let got = jcs::canonicalize_str(s(&c["input"]))
            .unwrap_or_else(|e| panic!("{}: {e}", s(&c["name"])));
        assert_eq!(got, s(&c["output"]), "{}", s(&c["name"]));
    }
}

#[test]
fn records_leaf_hashes_and_signatures_match_go() {
    let v = load();
    let recs = v["records"].as_array().unwrap();
    assert!(recs.len() >= 17);
    let mut invalid = 0;
    for r in recs {
        let json = serde_json::to_string(&r["record"]).unwrap();
        let name = s(&r["name"]);
        assert_eq!(
            leaf_hash(&json).unwrap(),
            s(&r["leaf_hash"]),
            "{name}: leaf hash"
        );
        let ok = verify_record_sig(&json).is_ok();
        assert_eq!(
            ok,
            r["sig_valid"].as_bool().unwrap(),
            "{name}: signature verdict ({:?})",
            verify_record_sig(&json)
        );
        invalid += usize::from(!ok);
    }
    assert!(invalid >= 4, "expected the tampered records to be present");
}

#[test]
fn tampering_with_a_valid_record_is_detected() {
    let v = load();
    let mut rec = v["records"][0]["record"].clone();
    assert!(verify_record_sig(&rec.to_string()).is_ok());
    rec["body"]["amount"] = Value::from(1);
    assert!(verify_record_sig(&rec.to_string()).is_err());
    // Removing sig, or the signer, must fail rather than panic.
    let mut no_sig = v["records"][0]["record"].clone();
    no_sig.as_object_mut().unwrap().remove("sig");
    assert!(verify_record_sig(&no_sig.to_string()).is_err());
    assert!(verify_record_sig("[]").is_err());
    assert!(verify_record_sig("not json").is_err());
}

#[test]
fn tree_roots_inclusion_and_consistency_match_go() {
    let v = load();
    let t = &v["tree"];
    let leaves = strs(&t["leaves"]);
    assert_eq!(leaves.len(), 13);
    // Leaf hashes in the tree are the leaf hashes of the first 13 records.
    for (i, l) in leaves.iter().enumerate() {
        assert_eq!(l, s(&v["records"][i]["leaf_hash"]));
    }

    // Recompute every root with our own hashing and compare with Go's.
    let raw: Vec<[u8; 32]> = leaves.iter().map(|l| parse_hash(l).unwrap()).collect();
    fn mth(d: &[[u8; 32]]) -> [u8; 32] {
        if d.len() == 1 {
            return d[0];
        }
        let k = 1usize << (usize::BITS - 1 - (d.len() - 1).leading_zeros());
        hash_children(&mth(&d[..k]), &mth(&d[k..]))
    }
    for n in 1..=13usize {
        assert_eq!(
            hash_to_string(&mth(&raw[..n])),
            s(&t["roots"][n.to_string()]),
            "root at size {n}"
        );
    }

    let inc = t["inclusion"].as_array().unwrap();
    assert_eq!(inc.len(), 13 + 8);
    for p in inc {
        let (size, index) = (p["size"].as_u64().unwrap(), p["index"].as_u64().unwrap());
        let (leaf, root, proof) = (s(&p["leaf_hash"]), s(&p["root"]), strs(&p["proof"]));
        let ctx = format!("inclusion {index}/{size}");
        assert_eq!(leaf, leaves[index as usize]);
        assert!(verify_inclusion(leaf, index, size, &proof, root), "{ctx}");

        // Corrupted variants must fail.
        assert!(
            !verify_inclusion(leaf, index, size, &proof, &leaves[0]),
            "{ctx}: wrong root"
        );
        assert!(
            !verify_inclusion(
                &leaves[(index as usize + 1) % 13],
                index,
                size,
                &proof,
                root
            ) || size == 1,
            "{ctx}: wrong leaf"
        );
        assert!(
            !verify_inclusion(leaf, index + 1, size, &proof, root) || proof.is_empty() && size == 1,
            "{ctx}: wrong index"
        );
        // size+1 may legitimately verify (same path shape, root is what binds); a different depth must not.
        assert!(
            !verify_inclusion(leaf, index, size + 100, &proof, root),
            "{ctx}: wrong size"
        );
        assert!(
            !verify_inclusion(leaf, size, size, &proof, root),
            "{ctx}: index out of range"
        );
        for i in 0..proof.len() {
            let mut bad = proof.clone();
            bad[i] = flip(&bad[i]);
            assert!(
                !verify_inclusion(leaf, index, size, &bad, root),
                "{ctx}: proof[{i}] corrupted"
            );
        }
        if !proof.is_empty() {
            assert!(
                !verify_inclusion(leaf, index, size, &proof[1..], root),
                "{ctx}: proof truncated"
            );
        }
        let mut longer = proof.clone();
        longer.push(leaves[0].clone());
        assert!(
            !verify_inclusion(leaf, index, size, &longer, root),
            "{ctx}: proof extended"
        );
    }

    let cons = t["consistency"].as_array().unwrap();
    assert!(cons.len() >= 10);
    for c in cons {
        let (first, second) = (c["first"].as_u64().unwrap(), c["second"].as_u64().unwrap());
        let (r1, r2, proof) = (s(&c["root1"]), s(&c["root2"]), strs(&c["proof"]));
        let ctx = format!("consistency {first}->{second}");
        assert!(verify_consistency(first, second, r1, r2, &proof), "{ctx}");
        assert!(
            !verify_consistency(first, second, r2, r1, &proof) || r1 == r2,
            "{ctx}: roots swapped"
        );
        assert!(
            !verify_consistency(first, second, r1, &leaves[0], &proof),
            "{ctx}: wrong second root"
        );
        assert!(
            !verify_consistency(first, second + 100, r1, r2, &proof),
            "{ctx}: wrong second size"
        );
        assert!(
            !verify_consistency(0, second, r1, r2, &proof),
            "{ctx}: first = 0"
        );
        assert!(
            !verify_consistency(second + 1, second, r1, r2, &proof),
            "{ctx}: first > second"
        );
        for i in 0..proof.len() {
            let mut bad = proof.clone();
            bad[i] = flip(&bad[i]);
            assert!(
                !verify_consistency(first, second, r1, r2, &bad),
                "{ctx}: proof[{i}] corrupted"
            );
        }
        if !proof.is_empty() {
            assert!(
                !verify_consistency(first, second, r1, r2, &proof[1..]),
                "{ctx}: proof truncated"
            );
        }
    }
}

#[test]
fn malformed_hashes_fail_closed() {
    let v = load();
    let leaf = s(&v["tree"]["leaves"][0]);
    let root = s(&v["tree"]["roots"]["1"]);
    assert!(verify_inclusion(leaf, 0, 1, &Vec::<String>::new(), root));
    assert!(!verify_inclusion("nope", 0, 1, &Vec::<String>::new(), root));
    assert!(!verify_inclusion(
        leaf,
        0,
        1,
        &Vec::<String>::new(),
        "sha256:XYZ"
    ));
    assert!(!verify_inclusion(
        leaf,
        0,
        1,
        &["sha256:00".to_string()],
        root
    ));
    assert!(!verify_consistency(1, 1, "x", root, &Vec::<String>::new()));
}

fn flip(h: &str) -> String {
    let (head, tail) = h.split_at(h.len() - 1);
    format!("{head}{}", if tail == "0" { "1" } else { "0" })
}

#[test]
fn checkpoints_match_go() {
    let v = load();
    let cps = v["checkpoints"].as_array().unwrap();
    assert!(cps.len() >= 6);
    for c in cps {
        let json = serde_json::to_string(&c["checkpoint"]).unwrap();
        let got = verify_checkpoint(&json);
        assert_eq!(
            got.is_ok(),
            c["valid"].as_bool().unwrap(),
            "{}: {got:?}",
            s(&c["name"])
        );
    }
    // The valid checkpoint's root is the tree root at its size.
    let valid =
        verify_checkpoint(&serde_json::to_string(&v["checkpoints"][0]["checkpoint"]).unwrap())
            .unwrap();
    assert_eq!(valid.size, 13);
    assert_eq!(valid.root, s(&v["tree"]["roots"]["13"]));
    assert_eq!(
        checkpoint_note("glassbox", 13, &valid.root, &valid.ts),
        valid.signed_note
    );
}

#[test]
fn approvals_match_go() {
    let v = load();
    let mut n = 0;
    for a in v["approvals"].as_array().unwrap() {
        let json = serde_json::to_string(&a["approval"]).unwrap();
        for c in a["cases"].as_array().unwrap() {
            let got = verify_approval(&json, s(&c["rules_did"]), s(&c["case_id"]), s(&c["now"]));
            assert_eq!(
                got.is_ok(),
                c["ok"].as_bool().unwrap(),
                "{} / {}: {got:?}",
                s(&a["name"]),
                s(&c["name"])
            );
            n += 1;
        }
    }
    assert!(n >= 10);
}

#[test]
fn dids_and_signature_parsing() {
    let v = load();
    for did in v["keys"].as_object().unwrap().values() {
        assert!(did.as_str().unwrap().starts_with("did:key:z6Mk"));
        assert!(pub_from_did(s(did)).is_ok());
    }
    assert!(pub_from_did("did:web:example.com").is_err());
    assert!(pub_from_did("did:key:z0OIl").is_err());
    assert!(pub_from_did("did:key:z6Mk").is_err());
    let did = s(&v["keys"]["log"]);
    assert!(verify_sig(did, "ed25519:AAAA", b"x").is_err());
    assert!(verify_sig(did, "rsa:AAAA", b"x").is_err());
}

#[test]
fn root_from_leaves_matches_go_roots() {
    let v = load();
    let t = &v["tree"];
    let raw: Vec<[u8; 32]> = strs(&t["leaves"])
        .iter()
        .map(|l| parse_hash(l).unwrap())
        .collect();
    for n in 1..=raw.len() {
        assert_eq!(
            hash_to_string(&root_from_leaves(&raw[..n])),
            s(&t["roots"][n.to_string()]),
            "size {n}"
        );
    }
}

#[test]
fn verify_log_accepts_go_log_and_catches_tampering() {
    let v = load();
    let valid = v["checkpoints"][0]["checkpoint"].clone();
    assert_eq!(valid["size"], 13);
    let entries: Vec<Value> = (0..13)
        .map(|i| {
            let r = &v["records"][i];
            serde_json::json!({ "index": i, "leaf_hash": r["leaf_hash"], "record": r["record"] })
        })
        .collect();
    // Some vector records are deliberately bad (signature cases), so only the root is asserted here.
    let report = verify_log(
        &Value::Array(entries.clone()).to_string(),
        &valid.to_string(),
    );
    assert_eq!(report["root_ok"], true, "{report}");
    assert_eq!(report["size"], 13);

    // A changed record changes its hash, so the root no longer matches and the entry is flagged.
    let mut t = entries.clone();
    t[4]["record"]["subject"] = "tampered".into();
    let report = verify_log(&Value::Array(t).to_string(), &valid.to_string());
    assert_eq!(report["ok"], false);
    assert_eq!(report["root_ok"], false);
    assert!(report["bad"]
        .as_array()
        .unwrap()
        .iter()
        .any(|b| b["index"] == 4));

    // Missing records and a checkpoint that does not verify are refused outright.
    let short = Value::Array(entries[..12].to_vec()).to_string();
    assert_eq!(verify_log(&short, &valid.to_string())["ok"], false);
    let mut bad_cp = valid.clone();
    bad_cp["root"] = format!("sha256:{}", "0".repeat(64)).into();
    assert_eq!(verify_log("[]", &bad_cp.to_string())["ok"], false);
}

fn leaf_bytes(i: u64) -> [u8; 32] {
    use sha2::{Digest, Sha256};
    Sha256::digest(i.to_be_bytes()).into()
}

#[test]
fn frontier_root_equals_the_full_tree_root_at_every_size() {
    let all: Vec<[u8; 32]> = (0..300).map(leaf_bytes).collect();
    let mut f = Frontier::default();
    assert_eq!(f.root().unwrap(), root_from_leaves(&[]));
    for (i, leaf) in all.iter().enumerate() {
        f = f.extend(std::slice::from_ref(leaf)).unwrap();
        assert_eq!(f.size, i as u64 + 1);
        assert_eq!(f.hashes.len(), f.size.count_ones() as usize);
        assert_eq!(
            f.root().unwrap(),
            root_from_leaves(&all[..=i]),
            "size {}",
            i + 1
        );
    }
}

#[test]
fn frontier_extends_in_any_chunking_and_matches_go_roots() {
    let v = load();
    let raw: Vec<[u8; 32]> = strs(&v["tree"]["leaves"])
        .iter()
        .map(|l| parse_hash(l).unwrap())
        .collect();
    // One step, in pieces, or all at once: the same frontier.
    let one = Frontier::default().extend(&raw).unwrap();
    let mut pieces = Frontier::default();
    for chunk in raw.chunks(4) {
        pieces = pieces.extend(chunk).unwrap();
    }
    assert_eq!(one, pieces);
    for n in 1..=raw.len() {
        let f = Frontier::default().extend(&raw[..n]).unwrap();
        assert_eq!(
            hash_to_string(&f.root().unwrap()),
            s(&v["tree"]["roots"][n.to_string()]),
            "size {n}"
        );
    }
    // A frontier survives a JSON round trip, which is how the browser remembers it.
    let back: Frontier = serde_json::from_str(&serde_json::to_string(&one).unwrap()).unwrap();
    assert_eq!(back, one);
}

#[test]
fn a_corrupt_frontier_is_refused() {
    let mut f = Frontier::default()
        .extend(&[leaf_bytes(1), leaf_bytes(2), leaf_bytes(3)])
        .unwrap();
    f.hashes.pop();
    assert!(f.root().is_err());
    assert!(f.extend(&[leaf_bytes(4)]).is_err());
    f.hashes.push("sha256:nothex".into());
    f.hashes.push(f.hashes[0].clone());
    assert!(f.root().is_err());
}

#[test]
fn verify_chunk_checks_each_page_and_reports_the_leaves_it_computed() {
    let v = load();
    let entries: Vec<Value> = (0..13)
        .map(|i| serde_json::json!({ "index": i, "leaf_hash": v["records"][i]["leaf_hash"], "record": v["records"][i]["record"] }))
        .collect();
    // Two pages stitched together give the same frontier as the whole log.
    let first = verify_chunk(&Value::Array(entries[..6].to_vec()).to_string(), 0);
    let second = verify_chunk(&Value::Array(entries[6..].to_vec()).to_string(), 6);
    assert_eq!(first["ok"], true, "{first}");
    assert_eq!(second["ok"], true, "{second}");
    let mut f = Frontier::default();
    for page in [&first, &second] {
        let leaves: Vec<[u8; 32]> = page["leaves"]
            .as_array()
            .unwrap()
            .iter()
            .map(|l| parse_hash(s(l)).unwrap())
            .collect();
        f = f.extend(&leaves).unwrap();
    }
    assert_eq!(
        hash_to_string(&f.root().unwrap()),
        s(&v["tree"]["roots"]["13"])
    );

    // A page claiming the wrong start is out of order; a changed record changes its leaf and is flagged.
    assert_eq!(
        verify_chunk(&Value::Array(entries[6..].to_vec()).to_string(), 5)["ok"],
        false
    );
    let mut bad = entries[..6].to_vec();
    bad[2]["record"]["subject"] = "other".into();
    let r = verify_chunk(&Value::Array(bad).to_string(), 0);
    assert_eq!(r["ok"], false);
    assert!(r["bad"].as_array().unwrap().iter().any(|b| b["index"] == 2));
}

/// Passkey signatures: the vectors are written by lib/webauthnsig_test.go and checked by Go, TypeScript and Rust.
#[test]
fn passkey_signatures_match_go() {
    let raw = std::fs::read_to_string(concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../lib/testdata/webauthn_vectors.json"
    ))
    .expect("lib/testdata/webauthn_vectors.json (run GLASSBOX_WRITE_WEBAUTHN_VECTORS=1 go test ./ -run TestWebAuthnVectors in lib/)");
    let vs: Vec<Value> = serde_json::from_str(&raw).unwrap();
    assert!(vs.len() >= 6);
    for v in &vs {
        let json = serde_json::to_string(&v["record"]).unwrap();
        let name = s(&v["name"]);
        assert_eq!(leaf_hash(&json).unwrap(), s(&v["leaf_hash"]), "{name}: leaf hash");
        let res = verify_record_sig(&json);
        assert_eq!(res.is_ok(), v["sig_valid"].as_bool().unwrap(), "{name}: {res:?}");
    }
}
