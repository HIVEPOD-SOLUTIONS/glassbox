//! The recipient's ME ID, enforced inside `Pay` (src/me_id.rs), tested with cw-multi-test's
//! `Stargate` hook standing in for the ME Hub's DID module.
//!
//! The response bytes are the ones `lib/chain_vectors_settings_test.go` makes with the real Go
//! protobuf runtime from the published proto and writes to `lib/testdata/chain-vectors.json`;
//! nothing here encodes a response with our own code. What this proves is that our hand-written
//! encoder and parser agree with the published proto. It does not prove the live ME Hub answers
//! this way, or lets a contract ask: see the module docs.

use std::collections::HashMap;
use std::sync::{Arc, Mutex};

use cosmwasm_std::testing::MockApi;
use cosmwasm_std::{Api, MemoryStorage, Querier, Storage};
use cw_multi_test::{
    BankKeeper, DistributionKeeper, FailingModule, GovFailingModule, IbcFailingModule, StakeKeeper,
    Stargate, WasmKeeper,
};
use serde_json::Value;

use super::admin_tests::{cfg_of, key, pk, run, setup_admin, DAY};
use super::*;
use crate::me_id::{self, DID_QUERY_PATH};

const VECTORS: &str = include_str!("../../../../lib/testdata/chain-vectors.json");

fn unhex(h: &str) -> Vec<u8> {
    (0..h.len() / 2)
        .map(|i| u8::from_str_radix(&h[2 * i..2 * i + 2], 16).unwrap())
        .collect()
}

struct Case {
    name: String,
    address: String,
    min_kyc: u8,
    query: Vec<u8>,
    response: Vec<u8>,
    expect: String,
}

fn cases() -> Vec<Case> {
    let v: Value = serde_json::from_str(VECTORS).unwrap();
    let me = &v["me_id"];
    assert_eq!(me["path"], DID_QUERY_PATH);
    me["cases"]
        .as_array()
        .expect("chain-vectors.json has no me_id section: regenerate it (GLASSBOX_WRITE_VECTORS=1)")
        .iter()
        .map(|c| Case {
            name: c["name"].as_str().unwrap().into(),
            address: c["address"].as_str().unwrap().into(),
            min_kyc: c["min_kyc"].as_u64().unwrap() as u8,
            query: unhex(c["query_hex"].as_str().unwrap()),
            response: unhex(c["response_hex"].as_str().unwrap()),
            expect: c["expect"].as_str().unwrap().into(),
        })
        .collect()
}

/// What the stand-in Hub answers for an address.
#[derive(Clone)]
enum Reply {
    Bytes(Vec<u8>),
    Fail(String),
}

/// (path, data) of one stargate query.
type Call = (String, Vec<u8>);

/// The stand-in for the Hub's DID module: canned answers by address, and a log of every call.
#[derive(Clone, Default)]
struct Hub {
    replies: Arc<Mutex<HashMap<String, Reply>>>,
    calls: Arc<Mutex<Vec<Call>>>,
}

impl Hub {
    fn set(&self, addr: &str, r: Reply) {
        self.replies.lock().unwrap().insert(addr.into(), r);
    }
    fn calls(&self) -> Vec<Call> {
        self.calls.lock().unwrap().clone()
    }
}

impl Stargate for Hub {
    fn query(
        &self,
        _api: &dyn Api,
        _storage: &dyn Storage,
        _querier: &dyn Querier,
        _block: &cosmwasm_std::BlockInfo,
        path: String,
        data: cosmwasm_std::Binary,
    ) -> cw_multi_test::error::AnyResult<cosmwasm_std::Binary> {
        self.calls
            .lock()
            .unwrap()
            .push((path.clone(), data.to_vec()));
        if path != DID_QUERY_PATH {
            anyhow::bail!("unsupported stargate query: {path}");
        }
        // QueryDid { address = 1 }: tag 0x0a, one length byte (addresses here are short)
        let d = data.as_slice();
        assert!(
            d.len() >= 2 && d[0] == 0x0a && d[1] as usize == d.len() - 2,
            "bad request bytes {d:?}"
        );
        let addr = String::from_utf8(d[2..].to_vec()).unwrap();
        match self.replies.lock().unwrap().get(&addr) {
            Some(Reply::Bytes(b)) => Ok(b.clone().into()),
            Some(Reply::Fail(m)) => anyhow::bail!("{m}"),
            None => anyhow::bail!("rpc error: no DID for {addr}"),
        }
    }
}

type MApp = cw_multi_test::App<
    BankKeeper,
    MockApi,
    MemoryStorage,
    FailingModule<Empty, Empty, Empty>,
    WasmKeeper<Empty, Empty>,
    StakeKeeper,
    DistributionKeeper,
    IbcFailingModule,
    GovFailingModule,
    Hub,
>;

struct M {
    app: MApp,
    treasury: Addr,
    hub: Hub,
    rules: SigningKey,
    agent: Addr,
    recipient: Addr,
}

/// A treasury with an admin (delay one day) whose ME ID policy is `require` / `min_kyc`, and the
/// recipient address the vectors were made for.
fn build(require: bool, min_kyc: Option<u8>) -> M {
    let v: Value = serde_json::from_str(VECTORS).unwrap();
    let recipient = Addr::unchecked(v["addresses"]["recipient"].as_str().unwrap());
    let admin = Addr::unchecked("admin");
    let agent = Addr::unchecked("agent");
    let donor = Addr::unchecked("donor");
    let hub = Hub::default();
    let mut app: MApp = AppBuilder::new()
        .with_stargate(hub.clone())
        .build(|r, _, s| {
            r.bank
                .init_balance(s, &donor, vec![coin(1_000_000_000_000, DENOM)])
                .unwrap();
        });
    app.update_block(|b| b.time = Timestamp::from_seconds(t0()));
    let dcode = app.store_code(delegations());
    let tcode = app.store_code(treasury());
    let deleg = app
        .instantiate_contract(
            dcode,
            admin.clone(),
            &deleg::InstantiateMsg {
                admins: vec![admin.to_string()],
            },
            &[],
            "d",
            None,
        )
        .unwrap();
    let rules = key(7);
    let tr = app
        .instantiate_contract(
            tcode,
            admin.clone(),
            &InstantiateMsg {
                denom: DENOM.into(),
                rules_pubkey: pk(&rules),
                delegations: deleg.to_string(),
                units_per_cent: Uint128::new(UNITS_PER_CENT),
                admin: Some("admin".into()),
                delay_secs: DAY,
                require_me_id: require,
                min_kyc,
                ..Default::default()
            },
            &[],
            "t",
            None,
        )
        .unwrap();
    app.execute_contract(
        donor,
        tr.clone(),
        &ExecuteMsg::Deposit {
            donation_ref: "don_1".into(),
            program: "relief".into(),
        },
        &[coin(500_000_000_000, DENOM)],
    )
    .unwrap();
    app.execute_contract(
        admin,
        deleg,
        &deleg::ExecuteMsg::Register {
            id: "d1".into(),
            agent: agent.to_string(),
            token_hash: format!("sha256:{}", "ab".repeat(32)),
            caps: deleg::Caps {
                per_tx_cents: PER_TX,
                per_period_cents: PER_PERIOD,
                period_secs: PERIOD,
            },
            expires: Timestamp::from_seconds(t0() + 30 * DAY),
        },
        &[],
    )
    .unwrap();
    M {
        app,
        treasury: tr,
        hub,
        rules,
        agent,
        recipient,
    }
}

fn pay_case(m: &mut M, case: &str) -> anyhow::Result<AppResponse> {
    let r = Req {
        case_id: case.into(),
        amount: "10".into(),
        recipient: m.recipient.to_string(),
        salt: SALT.to_vec(),
        delegation: "d1".into(),
        approval_case: case.into(),
        approval_amount: "10".into(),
        commit_recipient: m.recipient.to_string(),
        expires: "2026-12-20T00:00:00Z".into(),
        signer: m.rules.clone(),
        chain_id: m.app.block_info().chain_id,
        treasury: m.treasury.to_string(),
    };
    m.app
        .execute_contract(m.agent.clone(), m.treasury.clone(), &msg(&r), &[])
}

fn recipient_balance(m: &M) -> Uint128 {
    m.app
        .wrap()
        .query_balance(&m.recipient, DENOM)
        .unwrap()
        .amount
}

fn is_paid(m: &M, case: &str) -> bool {
    let p: Option<Payout> = m
        .app
        .wrap()
        .query_wasm_smart(
            m.treasury.clone(),
            &QueryMsg::Payout {
                case_id: case.into(),
            },
        )
        .unwrap();
    p.is_some()
}

fn expect_refused(m: &mut M, case: &str, needle: &str) {
    let before = recipient_balance(m);
    let e = pay_case(m, case).expect_err("the payment must be refused");
    let s = format!("{:#}", e.root_cause());
    assert!(s.contains(needle), "got {s:?}, wanted {needle:?}");
    assert!(
        s.contains("ME ID check failed"),
        "not an ME ID refusal: {s}"
    );
    // nothing was paid or recorded
    assert!(!is_paid(m, case));
    assert_eq!(recipient_balance(m), before);
}

fn needle_for(expect: &str) -> &'static str {
    match expect {
        "not_active" => "is not active",
        "kyc_too_low" => "is below the required",
        "address_mismatch" => "the answer is for",
        "not_found" => "has no ME ID",
        other => panic!("unknown expectation {other}"),
    }
}

// ---- the real protobuf bytes ----

#[test]
fn our_query_bytes_are_what_the_real_protobuf_library_wrote() {
    let cs = cases();
    assert!(cs.len() >= 10);
    for c in &cs {
        assert_eq!(me_id::encode_query(&c.address), c.query, "{}", c.name);
    }
}

#[test]
fn every_vector_case_is_decided_as_expected_by_the_parser() {
    for c in cases() {
        let r = me_id::verify(&c.response, &c.address, c.min_kyc);
        match c.expect.as_str() {
            "ok" => {
                r.unwrap_or_else(|e| panic!("{}: {e}", c.name));
            }
            other => {
                let e = r.expect_err(&c.name).to_string();
                assert!(e.contains(needle_for(other)), "{}: {e}", c.name);
            }
        }
    }
}

#[test]
fn every_vector_case_through_pay() {
    for c in cases() {
        let mut m = build(true, Some(c.min_kyc));
        assert_eq!(m.recipient.as_str(), c.address);
        m.hub.set(&c.address, Reply::Bytes(c.response.clone()));
        if c.expect == "ok" {
            pay_case(&mut m, "case_1").unwrap_or_else(|e| panic!("{}: {e:#}", c.name));
            assert!(is_paid(&m, "case_1"), "{}", c.name);
            assert_eq!(
                recipient_balance(&m),
                Uint128::new(10 * 100 * UNITS_PER_CENT),
                "{}",
                c.name
            );
        } else {
            expect_refused(&mut m, "case_1", needle_for(&c.expect));
        }
        // exactly one query, for the recipient, on the right path, with the real protobuf bytes
        assert_eq!(
            m.hub.calls(),
            vec![(DID_QUERY_PATH.to_string(), c.query.clone())],
            "{}",
            c.name
        );
    }
}

/// The live Hub answers a contract's Stargate DID query with JSON, not protobuf (see me_id.rs).
#[test]
fn a_json_answer_pays_a_verified_recipient_and_refuses_the_rest() {
    let json = |addr: &str, status: &str, kyc: &str| {
        format!(
            r#"{{"info":{{"did":"2611255912050","address":"{addr}","pubkey":"k","status":"{status}","regionId":"me_earth","kycLevel":"{kyc}","sub_account":""}}}}"#
        )
        .into_bytes()
    };
    let mut m = build(true, Some(2));
    let who = m.recipient.to_string();
    m.hub.set(
        &who,
        Reply::Bytes(json(&who, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")),
    );
    pay_case(&mut m, "case_1").unwrap();
    assert!(is_paid(&m, "case_1"));
    assert_eq!(
        recipient_balance(&m),
        Uint128::new(10 * 100 * UNITS_PER_CENT)
    );

    let mut m = build(true, Some(3));
    let who = m.recipient.to_string();
    m.hub.set(
        &who,
        Reply::Bytes(json(&who, "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")),
    );
    expect_refused(&mut m, "case_1", "is below the required");

    let mut m = build(true, Some(1));
    let who = m.recipient.to_string();
    m.hub.set(
        &who,
        Reply::Bytes(json("me1someoneelse", "DID_STATUS_ACTIVE", "KYC_LEVEL_TWO")),
    );
    expect_refused(&mut m, "case_1", "");
    assert!(!is_paid(&m, "case_1"));
}

#[test]
fn the_default_minimum_is_kyc_level_one() {
    let cs = cases();
    let none = cs
        .iter()
        .find(|c| c.name == "active_kyc_none_min0")
        .unwrap();
    let one = cs.iter().find(|c| c.name == "active_kyc1_min1").unwrap();
    let mut m = build(true, None);
    assert_eq!(cfg_of_m(&m).min_kyc, 1);
    m.hub
        .set(&none.address, Reply::Bytes(none.response.clone()));
    expect_refused(&mut m, "case_1", "is below the required");
    m.hub.set(&one.address, Reply::Bytes(one.response.clone()));
    pay_case(&mut m, "case_1").unwrap();
}

fn cfg_of_m(m: &M) -> ConfigResponse {
    m.app
        .wrap()
        .query_wasm_smart(m.treasury.clone(), &QueryMsg::Config {})
        .unwrap()
}

// ---- failing closed ----

#[test]
fn a_query_error_refuses_the_payment() {
    for msg in [
        "unsupported stargate query: /metaearth.did.Query/Did",
        "Unsupported query: '/metaearth.did.Query/Did' path is not allowed from the contract",
        "rpc error: code = NotFound desc = did not found",
    ] {
        let mut m = build(true, None);
        m.hub.set(m.recipient.as_str(), Reply::Fail(msg.into()));
        expect_refused(&mut m, "case_1", "the DID query was refused or failed");
        // and the cause reaches the operator
        let e = pay_case(&mut m, "case_1").unwrap_err();
        assert!(format!("{:#}", e.root_cause()).contains(msg.split(':').next().unwrap()));
    }
}

/// The live Hub reports an address with no ME ID as a failed query (DID module, code 111). The
/// refusal must say so in plain words, and no funds move.
#[test]
fn the_hubs_did_not_found_error_is_refused_as_no_me_id() {
    let mut m = build(true, None);
    m.hub.set(
        m.recipient.as_str(),
        Reply::Fail("codespace: did, code: 111".into()),
    );
    expect_refused(&mut m, "case_1", "the recipient has no ME ID");
    assert!(!is_paid(&m, "case_1"));
}

#[test]
fn a_chain_without_the_query_refuses_closed() {
    // multi-test's default Stargate rejects every query, like stock wasmd (no DID module)
    let mut t = setup_admin(|m| m.require_me_id = true);
    let r = req(&t, "case_1", "10");
    assert_err(
        pay(&mut t, &r),
        "ME ID check failed: the DID query was refused or failed",
    );
    assert!(paid(&t, "case_1").is_none());
    assert_eq!(balance(&t, &t.recipient.clone()), Uint128::zero());
    // the same payment is fine when the policy is off (the default)
    let mut t = setup_admin(|_| {});
    let r = req(&t, "case_1", "10");
    pay(&mut t, &r).unwrap();
}

#[test]
fn truncated_and_garbled_answers_are_refused() {
    let cs = cases();
    let good = cs.iter().find(|c| c.name == "active_kyc3_min1").unwrap();
    // every strict prefix of a good answer
    for n in 0..good.response.len() {
        let r = me_id::verify(&good.response[..n], &good.address, 1);
        assert!(r.is_err(), "prefix of {n} bytes was accepted");
    }
    // and a few through Pay: empty, cut in the middle, cut one byte short, junk, JSON, wrong wire types
    let len = good.response.len();
    let junk: Vec<Vec<u8>> = vec![
        vec![],
        good.response[..len / 2].to_vec(),
        good.response[..len - 1].to_vec(),
        vec![0xff; 16],
        br#"{"info":{"address":"x","status":"DID_STATUS_ACTIVE"}}"#.to_vec(),
        vec![0x0a, 0x00, 0x0b],                       // group start
        vec![0x08, 0x01],                             // info as a varint
        [good.response.clone(), vec![0x0a]].concat(), // good answer followed by a dangling tag
    ];
    for (i, bytes) in junk.into_iter().enumerate() {
        let mut m = build(true, Some(1));
        m.hub.set(m.recipient.as_str(), Reply::Bytes(bytes));
        let e = pay_case(&mut m, "case_1").expect_err(&format!("junk #{i} was accepted"));
        let s = format!("{:#}", e.root_cause());
        assert!(s.contains("ME ID check failed"), "junk #{i}: {s}");
        assert!(!is_paid(&m, "case_1"), "junk #{i}");
    }
}

#[test]
fn flipping_any_single_byte_of_a_good_answer_never_changes_who_it_is_for() {
    // A corrupted answer may still be accepted when the flip lands in a field we ignore, but it
    // can never be accepted for a different address or an inactive DID.
    let cs = cases();
    let good = cs.iter().find(|c| c.name == "active_kyc3_min1").unwrap();
    for i in 0..good.response.len() {
        for bit in 0..8 {
            let mut b = good.response.clone();
            b[i] ^= 1 << bit;
            if let Ok(info) = me_id::verify(&b, &good.address, 1) {
                assert_eq!(info.address, good.address);
                assert_eq!(info.status, 1);
                assert!(info.kyc_level >= 1);
            }
        }
    }
}

// ---- the policy is read at Pay time ----

#[test]
fn with_the_policy_off_no_query_is_made() {
    let mut m = build(false, None);
    pay_case(&mut m, "case_1").unwrap();
    assert!(
        m.hub.calls().is_empty(),
        "the Hub was queried with the policy off"
    );
    assert!(!cfg_of_m(&m).require_me_id);
}

#[test]
fn the_policy_can_be_switched_on_through_the_delayed_admin_path() {
    let mut m = build(false, None);
    let cs = cases();
    let ok = cs.iter().find(|c| c.name == "active_kyc3_min1").unwrap();
    let propose = |m: &mut M, require: bool, min_kyc: u8| {
        m.app
            .execute_contract(
                Addr::unchecked("admin"),
                m.treasury.clone(),
                &ExecuteMsg::ProposeMeIdPolicy {
                    require,
                    min_kyc,
                    allowed_regions: vec![],
                },
                &[],
            )
            .unwrap();
    };
    let apply = |m: &mut M| {
        m.app
            .execute_contract(
                Addr::unchecked("anyone"),
                m.treasury.clone(),
                &ExecuteMsg::ApplyMeIdPolicy {},
                &[],
            )
            .map(|_| ())
    };
    propose(&mut m, true, 2);
    // not yet in force: a payment with no DID still works, and the Hub is not asked
    pay_case(&mut m, "case_0").unwrap();
    assert!(m.hub.calls().is_empty());
    assert!(apply(&mut m).is_err());
    m.app.update_block(|b| b.time = b.time.plus_seconds(DAY));
    apply(&mut m).unwrap();
    let c = cfg_of_m(&m);
    assert!(c.require_me_id && c.min_kyc == 2);
    // now the recipient needs a DID: none (the Hub has no answer), then too low, then fine
    expect_refused(&mut m, "case_1", "the DID query was refused or failed");
    let low = cs.iter().find(|c| c.name == "active_kyc1_min1").unwrap();
    m.hub.set(&low.address, Reply::Bytes(low.response.clone()));
    assert!(pay_case(&mut m, "case_1").is_err());
    m.hub.set(&ok.address, Reply::Bytes(ok.response.clone()));
    pay_case(&mut m, "case_1").unwrap(); // the refused attempts left no trace: the case is still payable
}

#[test]
fn policy_proposals_are_admin_only() {
    let mut t = setup_admin(|_| {});
    for who in ["pauser", "eve"] {
        assert_err(
            run(
                &mut t,
                who,
                ExecuteMsg::ProposeMeIdPolicy {
                    require: false,
                    min_kyc: 0,
                    allowed_regions: vec![],
                },
            ),
            "only the admin",
        );
    }
    let _ = cfg_of(&t);
}

// ---- the region list ----

fn json_did(addr: &str, region: &str) -> Vec<u8> {
    format!(
        r#"{{"info":{{"did":"1","address":"{addr}","pubkey":"","status":"DID_STATUS_ACTIVE","regionId":"{region}","kycLevel":"KYC_LEVEL_ONE","sub_account":""}}}}"#
    )
    .into_bytes()
}

fn set_policy(m: &mut M, regions: &[&str]) -> Result<(), String> {
    m.app
        .execute_contract(
            Addr::unchecked("admin"),
            m.treasury.clone(),
            &ExecuteMsg::ProposeMeIdPolicy {
                require: true,
                min_kyc: 1,
                allowed_regions: regions.iter().map(|s| s.to_string()).collect(),
            },
            &[],
        )
        .map_err(|e| format!("{e:#}"))?;
    m.app.update_block(|b| b.time = b.time.plus_seconds(DAY));
    m.app
        .execute_contract(
            Addr::unchecked("anyone"),
            m.treasury.clone(),
            &ExecuteMsg::ApplyMeIdPolicy {},
            &[],
        )
        .map_err(|e| format!("{e:#}"))?;
    Ok(())
}

#[test]
fn a_region_list_refuses_other_regions_and_the_refusal_leaves_the_case_payable() {
    let mut m = build(false, None);
    let ok = cases()
        .into_iter()
        .find(|c| c.name == "active_kyc3_min1")
        .unwrap();
    set_policy(&mut m, &["kenya"]).unwrap();
    assert_eq!(cfg_of_m(&m).allowed_regions, vec!["kenya".to_string()]);

    m.hub
        .set(&ok.address, Reply::Bytes(json_did(&ok.address, "me_earth")));
    expect_refused(&mut m, "case_1", "is not one this treasury pays");
    // no money moved and the case was not spent
    m.hub
        .set(&ok.address, Reply::Bytes(json_did(&ok.address, "kenya")));
    pay_case(&mut m, "case_1").unwrap();

    // a new list replaces the old one; an empty list means any region again
    set_policy(&mut m, &["me_earth"]).unwrap();
    m.hub
        .set(&ok.address, Reply::Bytes(json_did(&ok.address, "kenya")));
    expect_refused(&mut m, "case_2", "is not one this treasury pays");
    set_policy(&mut m, &[]).unwrap();
    assert!(cfg_of_m(&m).allowed_regions.is_empty());
    pay_case(&mut m, "case_2").unwrap();
}

#[test]
fn a_malformed_region_list_is_refused_at_the_proposal() {
    let mut m = build(false, None);
    let many: Vec<String> = (0..17).map(|i| format!("r{i}")).collect();
    let many_refs: Vec<&str> = many.iter().map(|s| s.as_str()).collect();
    let long = "x".repeat(65);
    for (list, why) in [
        (vec![""], "1 to 64"),
        (vec!["Kenya"], "1 to 64"),
        (vec!["me earth"], "1 to 64"),
        (vec![long.as_str()], "1 to 64"),
        (vec!["kenya", "kenya"], "listed twice"),
        (many_refs, "at most 16"),
    ] {
        let e = set_policy(&mut m, &list).unwrap_err();
        assert!(e.contains(why), "{list:?}: {e}");
    }
    // nothing was left pending by the refusals
    assert!(cfg_of_m(&m).pending_me_id_policy.is_none());
}
