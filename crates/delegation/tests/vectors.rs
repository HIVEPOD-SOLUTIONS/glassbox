//! Rust must agree with the Go implementation (lib/delegation) on the Biscuit tokens in
//! lib/testdata/vectors.json: same signature verdicts, same authorize outcomes, same failed check.

use base64::{engine::general_purpose::STANDARD, Engine};
use glassbox_delegation::*;
use serde::Deserialize;
use std::time::SystemTime;

#[derive(Deserialize)]
struct File {
    biscuit: Biscuit,
}
#[derive(Deserialize)]
struct Biscuit {
    root_pub: String,
    root_seed: String,
    tokens: Vec<Token>,
}
#[derive(Deserialize)]
struct Token {
    name: String,
    token_b64: String,
    token_hash: String,
    cases: Vec<Case>,
}
#[derive(Deserialize)]
struct Case {
    name: String,
    root_pub: String,
    request: Req,
    expect: Expect,
}
#[derive(Deserialize)]
struct Req {
    tool: String,
    now: String,
    amount_cents: Option<i64>,
    period_total_cents: Option<i64>,
    approval_valid: bool,
    recipient_verified: bool,
}
#[derive(Deserialize)]
struct Expect {
    allowed: bool,
    agent: String,
    failed_check: String,
}

fn load() -> Biscuit {
    let raw = std::fs::read_to_string(concat!(env!("CARGO_MANIFEST_DIR"), "/../../lib/testdata/vectors.json"))
        .expect("lib/testdata/vectors.json (run GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestVectors in lib/)");
    serde_json::from_str::<File>(&raw).unwrap().biscuit
}

/// Minimal RFC 3339 UTC parser for the fixed `YYYY-MM-DDTHH:MM:SSZ` form the vectors use.
fn parse_time(s: &str) -> SystemTime {
    let b = s.as_bytes();
    assert!(s.len() == 20 && s.ends_with('Z'), "unexpected time {s}");
    let n = |r: std::ops::Range<usize>| s[r].parse::<i64>().unwrap();
    let (y, m, d) = (n(0..4), n(5..7), n(8..10));
    assert_eq!((b[4], b[7], b[10]), (b'-', b'-', b'T'));
    // days from civil (Howard Hinnant)
    let y = if m <= 2 { y - 1 } else { y };
    let era = y.div_euclid(400);
    let yoe = y - era * 400;
    let doy = (153 * (if m > 2 { m - 3 } else { m + 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    let days = era * 146097 + doe - 719468;
    from_unix_secs(days * 86400 + n(11..13) * 3600 + n(14..16) * 60 + n(17..19))
}

fn pubkey(hex_str: &str) -> PublicKey {
    public_key_from_bytes(&hex::decode(hex_str).unwrap()).unwrap()
}

#[test]
fn rust_agrees_with_go_on_every_token_verdict() {
    let v = load();
    let mut n = 0;
    for t in &v.tokens {
        let token = STANDARD.decode(&t.token_b64).unwrap();
        assert_eq!(token_hash(&token), t.token_hash, "{}: token hash", t.name);
        for c in &t.cases {
            let req = Request {
                tool: c.request.tool.clone(),
                now: parse_time(&c.request.now),
                amount_cents: c.request.amount_cents,
                period_total_cents: c.request.period_total_cents,
                approval_valid: c.request.approval_valid,
                recipient_verified: c.request.recipient_verified,
            };
            let got = authorize(&pubkey(&c.root_pub), &token, &req);
            let ctx = format!("{} / {}: {got:?}", t.name, c.name);
            assert_eq!(got.allowed(), c.expect.allowed, "{ctx}");
            assert_eq!(got.failed_check_name(), c.expect.failed_check, "{ctx}");
            assert_eq!(got.agent, c.expect.agent, "{ctx}");
            n += 1;
        }
    }
    assert!(n >= 32, "only {n} cases ran");
}

#[test]
fn go_issued_tokens_verify_against_the_root_key() {
    let v = load();
    let root = pubkey(&v.root_pub);
    let other = keypair_from_seed(&[7u8; 32]).unwrap().public();
    for t in v.tokens.iter().filter(|t| {
        !matches!(
            t.name.as_str(),
            "garbage bytes" | "truncated token" | "flipped signature byte"
        )
    }) {
        let token = STANDARD.decode(&t.token_b64).unwrap();
        assert!(verify_signature(&root, &token).is_ok(), "{}", t.name);
        assert_eq!(
            verify_signature(&other, &token).unwrap_err().0,
            FailedCheck::TokenSignature,
            "{}",
            t.name
        );
    }
}

#[test]
fn root_seed_gives_the_root_public_key() {
    let v = load();
    let seed: [u8; 32] = hex::decode(&v.root_seed).unwrap().try_into().unwrap();
    let kp = keypair_from_seed(&seed).unwrap();
    assert_eq!(hex::encode(kp.public().to_bytes()), v.root_pub);
}

#[test]
fn rust_issued_authority_block_equals_the_go_one() {
    use biscuit_auth::UnverifiedBiscuit;
    let v = load();
    let seed: [u8; 32] = hex::decode(&v.root_seed).unwrap().try_into().unwrap();
    let kp = keypair_from_seed(&seed).unwrap();
    let expiry = parse_time("2999-01-01T00:00:00Z");
    let source = |tok: &[u8]| {
        UnverifiedBiscuit::from(tok)
            .unwrap()
            .print_block_source(0)
            .unwrap()
    };
    let go = |name: &str| {
        STANDARD
            .decode(&v.tokens.iter().find(|t| t.name == name).unwrap().token_b64)
            .unwrap()
    };

    let money = issue(
        &kp,
        "did:key:z6MkPayoutAgentVector",
        &TokenCaps {
            tools: vec!["treasury.pay".into()],
            per_tx_cents: 25000,
            per_period_cents: 500000,
            period_secs: 604800,
        },
        expiry,
    )
    .unwrap();
    assert_eq!(source(&money), source(&go("money token")));

    let multi = issue(
        &kp,
        "did:key:z6MkPayoutAgentVector",
        &TokenCaps {
            tools: vec!["treasury.pay".into(), "sms.send".into()],
            per_tx_cents: 1000,
            per_period_cents: 3000,
            period_secs: 86400,
        },
        expiry,
    )
    .unwrap();
    assert_eq!(source(&multi), source(&go("money token with two tools")));

    let plain = issue(
        &kp,
        "did:key:z6MkIntakeVector",
        &TokenCaps {
            tools: vec!["sms.send".into(), "application.read".into()],
            ..Default::default()
        },
        expiry,
    )
    .unwrap();
    assert_eq!(source(&plain), source(&go("non-money token")));
}

#[test]
fn rust_attenuation_matches_go_attenuation() {
    use biscuit_auth::UnverifiedBiscuit;
    let v = load();
    let go_money = STANDARD
        .decode(
            &v.tokens
                .iter()
                .find(|t| t.name == "money token")
                .unwrap()
                .token_b64,
        )
        .unwrap();
    let go_att = STANDARD
        .decode(
            &v.tokens
                .iter()
                .find(|t| t.name.starts_with("money token attenuated"))
                .unwrap()
                .token_b64,
        )
        .unwrap();
    let ours = attenuate(
        &go_money,
        &Attenuation {
            max_amount_cents: Some(10_000),
            ..Default::default()
        },
    )
    .unwrap();
    let src = |t: &[u8]| {
        UnverifiedBiscuit::from(t)
            .unwrap()
            .print_block_source(1)
            .unwrap()
    };
    assert_eq!(src(&ours), src(&go_att));

    // And it behaves the same way as the Go-attenuated token.
    let root = pubkey(&v.root_pub);
    let req = |amt| Request {
        tool: "treasury.pay".into(),
        now: parse_time("2026-12-01T12:00:00Z"),
        amount_cents: Some(amt),
        period_total_cents: Some(amt),
        approval_valid: true,
        recipient_verified: true,
    };
    assert!(authorize(&root, &ours, &req(10_000)).allowed());
    assert_eq!(
        authorize(&root, &ours, &req(10_001)).failed_check,
        Some(FailedCheck::AmountCap)
    );
    assert_eq!(
        authorize(&root, &ours, &req(26_000)).failed_check,
        Some(FailedCheck::AmountCap)
    );
}

/// Reverse direction. With GLASSBOX_WRITE_RUST_TOKENS=1 this writes lib/testdata/rust_tokens.json:
/// tokens issued (and attenuated) by Rust with Rust's verdicts. `go test ./ -run TestRustIssuedTokens`
/// in lib/ then checks Go verifies them and reaches the same verdicts. Without the variable it only
/// checks that the committed file still agrees with Rust (tokens are random, so it is not regenerated).
#[test]
fn rust_issued_tokens_for_go() {
    use serde_json::json;
    let path = concat!(
        env!("CARGO_MANIFEST_DIR"),
        "/../../lib/testdata/rust_tokens.json"
    );
    let write = std::env::var("GLASSBOX_WRITE_RUST_TOKENS").as_deref() == Ok("1");
    let v = load();
    let seed: [u8; 32] = hex::decode(&v.root_seed).unwrap().try_into().unwrap();
    let kp = keypair_from_seed(&seed).unwrap();
    let expiry = parse_time("2999-01-01T00:00:00Z");
    let money = issue(
        &kp,
        "did:key:z6MkRustIssued",
        &TokenCaps {
            tools: vec!["treasury.pay".into(), "sms.send".into()],
            per_tx_cents: 25000,
            per_period_cents: 500000,
            period_secs: 604800,
        },
        expiry,
    )
    .unwrap();
    let att = attenuate(
        &money,
        &Attenuation {
            max_amount_cents: Some(10_000),
            ..Default::default()
        },
    )
    .unwrap();
    let plain = issue(
        &kp,
        "did:key:z6MkRustPlain",
        &TokenCaps {
            tools: vec!["application.read".into()],
            ..Default::default()
        },
        expiry,
    )
    .unwrap();

    let now = "2026-12-01T12:00:00Z";
    let rq = |tool: &str, amt: Option<i64>, per: Option<i64>, appr: bool, rec: bool, now: &str| json!({"tool": tool, "now": now, "amount_cents": amt, "period_total_cents": per, "approval_valid": appr, "recipient_verified": rec});
    let reqs = vec![
        (
            "allow",
            rq("treasury.pay", Some(18000), Some(18000), true, true, now),
        ),
        (
            "amount over cap",
            rq("treasury.pay", Some(25001), Some(25001), true, true, now),
        ),
        (
            "period over cap",
            rq("treasury.pay", Some(100), Some(500001), true, true, now),
        ),
        (
            "no approval",
            rq("treasury.pay", Some(100), Some(100), false, true, now),
        ),
        (
            "recipient not verified",
            rq("treasury.pay", Some(100), Some(100), true, false, now),
        ),
        (
            "expired",
            rq(
                "treasury.pay",
                Some(100),
                Some(100),
                true,
                true,
                "3000-01-01T00:00:00Z",
            ),
        ),
        (
            "other tool",
            rq("sms.send", Some(1), Some(1), true, true, now),
        ),
        (
            "no right",
            rq("application.read", Some(1), Some(1), true, true, now),
        ),
        (
            "between attenuated and authority cap",
            rq("treasury.pay", Some(15000), Some(15000), true, true, now),
        ),
        (
            "bad tool name",
            rq("pay", Some(1), Some(1), true, true, now),
        ),
    ];
    let to_req = |j: &serde_json::Value| Request {
        tool: j["tool"].as_str().unwrap().into(),
        now: parse_time(j["now"].as_str().unwrap()),
        amount_cents: j["amount_cents"].as_i64(),
        period_total_cents: j["period_total_cents"].as_i64(),
        approval_valid: j["approval_valid"].as_bool().unwrap(),
        recipient_verified: j["recipient_verified"].as_bool().unwrap(),
    };
    let pk = kp.public();
    let mut tokens = vec![];
    for (name, tok) in [
        ("rust money token", &money),
        ("rust attenuated token", &att),
        ("rust non-money token", &plain),
    ] {
        let cases: Vec<_> = reqs
            .iter()
            .map(|(n, r)| {
                let v = authorize(&pk, tok, &to_req(r));
                json!({"name": n, "request": r, "expect": {"allowed": v.allowed(), "agent": v.agent, "failed_check": v.failed_check_name()}})
            })
            .collect();
        tokens.push(json!({"name": name, "token_b64": STANDARD.encode(tok), "token_hash": token_hash(tok), "cases": cases}));
    }
    let out = json!({"note": "Written by crates/delegation/tests/vectors.rs (GLASSBOX_WRITE_RUST_TOKENS=1). Checked by lib/vectors_test.go.", "root_pub": v.root_pub, "tokens": tokens});
    if write {
        std::fs::write(path, serde_json::to_string_pretty(&out).unwrap() + "\n").unwrap();
        return;
    }
    // Check mode: the committed tokens must still verify and give the stored verdicts under Rust.
    let stored: serde_json::Value = serde_json::from_str(
        &std::fs::read_to_string(path).expect("lib/testdata/rust_tokens.json"),
    )
    .unwrap();
    for t in stored["tokens"].as_array().unwrap() {
        let tok = STANDARD.decode(t["token_b64"].as_str().unwrap()).unwrap();
        for c in t["cases"].as_array().unwrap() {
            let v = authorize(&pk, &tok, &to_req(&c["request"]));
            assert_eq!(
                v.allowed(),
                c["expect"]["allowed"].as_bool().unwrap(),
                "{} / {}",
                t["name"],
                c["name"]
            );
            assert_eq!(
                v.failed_check_name(),
                c["expect"]["failed_check"].as_str().unwrap(),
                "{} / {}",
                t["name"],
                c["name"]
            );
        }
    }
}
