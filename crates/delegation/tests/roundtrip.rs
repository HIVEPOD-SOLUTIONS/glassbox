//! Rust issue -> Rust authorize, plus attenuation behaviour. No Go involved.

use glassbox_delegation::*;
use std::time::{Duration, SystemTime};

const AGENT: &str = "did:key:z6MkAgent";

fn money_caps() -> TokenCaps {
    TokenCaps {
        tools: vec!["treasury.pay".into()],
        per_tx_cents: 25_000,
        per_period_cents: 500_000,
        period_secs: 604_800,
    }
}

fn req(tool: &str, amt: i64, per: i64, now: SystemTime) -> Request {
    Request {
        tool: tool.into(),
        now,
        amount_cents: Some(amt),
        period_total_cents: Some(per),
        approval_valid: true,
        recipient_verified: true,
    }
}

fn root() -> KeyPair {
    keypair_from_seed(&[42u8; 32]).unwrap()
}

#[test]
fn payout_token_checks() {
    let kp = root();
    let now = SystemTime::now();
    let exp = now + Duration::from_secs(24 * 3600);
    let tok = issue(&kp, AGENT, &money_caps(), exp).unwrap();
    let ok = req("treasury.pay", 18_000, 18_000, now);
    let v = authorize(&kp.public(), &tok, &ok);
    assert!(v.allowed(), "{v:?}");
    assert_eq!(v.agent, AGENT);

    type Mutate = Box<dyn Fn(&mut Request)>;
    let cases: Vec<(&str, Mutate)> = vec![
        ("amount_cap", Box::new(|r| r.amount_cents = Some(25_001))),
        (
            "period_cap",
            Box::new(|r| r.period_total_cents = Some(500_001)),
        ),
        ("approval_valid", Box::new(|r| r.approval_valid = false)),
        (
            "recipient_verified",
            Box::new(|r| r.recipient_verified = false),
        ),
        (
            "expired",
            Box::new(move |r| r.now = exp + Duration::from_secs(2)),
        ),
        (
            "no_matching_right",
            Box::new(|r| r.tool = "sms.send".into()),
        ),
        ("tool_name", Box::new(|r| r.tool = "pay".into())),
    ];
    for (want, f) in cases {
        let mut r = ok.clone();
        f(&mut r);
        let v = authorize(&kp.public(), &tok, &r);
        assert!(!v.allowed(), "{want}: {v:?}");
        assert_eq!(v.failed_check_name(), want, "{v:?}");
    }

    let other = keypair_from_seed(&[43u8; 32]).unwrap();
    assert_eq!(
        authorize(&other.public(), &tok, &ok).failed_check,
        Some(FailedCheck::TokenSignature)
    );
    assert_eq!(
        authorize(&kp.public(), b"garbage", &ok).failed_check,
        Some(FailedCheck::TokenMalformed)
    );
}

#[test]
fn non_money_token_cannot_pay() {
    let kp = root();
    let now = SystemTime::now();
    let caps = TokenCaps {
        tools: vec!["sms.send".into(), "application.read".into()],
        ..Default::default()
    };
    let tok = issue(
        &kp,
        "did:key:z6MkIntake",
        &caps,
        now + Duration::from_secs(3600),
    )
    .unwrap();
    let bare = Request {
        tool: "sms.send".into(),
        now,
        amount_cents: None,
        period_total_cents: None,
        approval_valid: false,
        recipient_verified: false,
    };
    assert!(authorize(&kp.public(), &tok, &bare).allowed());
    assert!(!authorize(&kp.public(), &tok, &req("treasury.pay", 1, 1, now)).allowed());
}

#[test]
fn issue_validates_input() {
    let kp = root();
    let exp = SystemTime::now();
    assert!(
        issue(&kp, AGENT, &TokenCaps::default(), exp).is_err(),
        "no tools"
    );
    let no_period = TokenCaps {
        tools: vec!["treasury.pay".into()],
        per_tx_cents: 5,
        ..Default::default()
    };
    assert!(issue(&kp, AGENT, &no_period, exp).is_err());
    let bad_tool = TokenCaps {
        tools: vec!["pay".into()],
        ..Default::default()
    };
    assert!(issue(&kp, AGENT, &bad_tool, exp).is_err());
    let injection = TokenCaps {
        tools: vec!["a\".b".into()],
        ..Default::default()
    };
    assert!(issue(&kp, AGENT, &injection, exp).is_err());
    let huge = TokenCaps {
        tools: vec!["treasury.pay".into()],
        per_tx_cents: u64::MAX,
        per_period_cents: 1,
        period_secs: 1,
    };
    assert!(issue(&kp, AGENT, &huge, exp).is_err());
}

#[test]
fn agent_did_is_data_not_datalog() {
    // A hostile agent string must end up as a string term, not as extra Datalog.
    let kp = root();
    let now = SystemTime::now();
    let evil = "x\"); right(\"treasury\", \"pay\"); agent(\"y";
    let caps = TokenCaps {
        tools: vec!["sms.send".into()],
        ..Default::default()
    };
    let tok = issue(&kp, evil, &caps, now + Duration::from_secs(60)).unwrap();
    assert!(!authorize(&kp.public(), &tok, &req("treasury.pay", 1, 1, now)).allowed());
    assert_eq!(
        authorize(&kp.public(), &tok, &req("sms.send", 1, 1, now)).agent,
        evil
    );
}

#[test]
fn attenuation_only_narrows() {
    let kp = root();
    let now = SystemTime::now();
    let tok = issue(&kp, AGENT, &money_caps(), now + Duration::from_secs(86_400)).unwrap();
    let att = attenuate(
        &tok,
        &Attenuation {
            max_amount_cents: Some(5_000),
            max_period_total_cents: Some(8_000),
            expires: Some(now + Duration::from_secs(60)),
            only_tool: Some("treasury.pay".into()),
        },
    )
    .unwrap();
    let pk = kp.public();
    assert!(authorize(&pk, &att, &req("treasury.pay", 5_000, 8_000, now)).allowed());
    assert_eq!(
        authorize(&pk, &att, &req("treasury.pay", 5_001, 5_001, now)).failed_check,
        Some(FailedCheck::AmountCap)
    );
    assert_eq!(
        authorize(&pk, &att, &req("treasury.pay", 100, 8_001, now)).failed_check,
        Some(FailedCheck::PeriodCap)
    );
    let later = now + Duration::from_secs(120);
    assert_eq!(
        authorize(&pk, &att, &req("treasury.pay", 100, 100, later)).failed_check,
        Some(FailedCheck::Expired)
    );
    // The original token is unaffected.
    assert!(authorize(&pk, &tok, &req("treasury.pay", 20_000, 20_000, later)).allowed());
    // Attenuation cannot widen: a block that "allows" more does not lift the authority checks.
    let wide = attenuate(
        &att,
        &Attenuation {
            max_amount_cents: Some(1_000_000),
            ..Default::default()
        },
    )
    .unwrap();
    assert!(!authorize(&pk, &wide, &req("treasury.pay", 24_000, 24_000, now)).allowed());
    assert!(attenuate(&tok, &Attenuation::default()).is_err());
    assert!(attenuate(
        b"garbage",
        &Attenuation {
            max_amount_cents: Some(1),
            ..Default::default()
        }
    )
    .is_err());
}

#[test]
fn only_tool_attenuation_blocks_other_tools() {
    let kp = root();
    let now = SystemTime::now();
    let caps = TokenCaps {
        tools: vec!["sms.send".into(), "application.read".into()],
        ..Default::default()
    };
    let tok = issue(&kp, AGENT, &caps, now + Duration::from_secs(60)).unwrap();
    let att = attenuate(
        &tok,
        &Attenuation {
            only_tool: Some("sms.send".into()),
            ..Default::default()
        },
    )
    .unwrap();
    let bare = |tool: &str| Request {
        tool: tool.into(),
        now,
        amount_cents: None,
        period_total_cents: None,
        approval_valid: false,
        recipient_verified: false,
    };
    assert!(authorize(&kp.public(), &att, &bare("sms.send")).allowed());
    assert!(!authorize(&kp.public(), &att, &bare("application.read")).allowed());
}

#[test]
fn token_hash_is_sha256_hex() {
    // sha256("abc")
    assert_eq!(
        token_hash(b"abc"),
        "sha256:ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
    );
}

#[test]
fn expiry_boundary_is_inclusive() {
    let kp = root();
    let exp = from_unix_secs(2_000_000_000);
    let tok = issue(&kp, AGENT, &money_caps(), exp).unwrap();
    assert!(authorize(&kp.public(), &tok, &req("treasury.pay", 1, 1, exp)).allowed());
    assert!(!authorize(
        &kp.public(),
        &tok,
        &req("treasury.pay", 1, 1, exp + Duration::from_secs(1))
    )
    .allowed());
}
