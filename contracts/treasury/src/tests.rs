use cosmwasm_std::{coin, Addr, Binary, Empty, Timestamp, Uint128};
use cw_multi_test::{App, AppBuilder, AppResponse, Contract, ContractWrapper, Executor};
use ed25519_dalek::{Signer, SigningKey};
use glassbox_delegations as deleg;

use crate::canon::{parse_rfc3339, recipient_commitment, signing_bytes, ApprovalFields};
use crate::*;

const DENOM: &str = "ucc";
const UNITS_PER_CENT: u128 = 10_000;
const PER_TX: u64 = 50_000; // $500
const PER_PERIOD: u64 = 100_000; // $1000
const PERIOD: u64 = 86_400;

fn treasury() -> Box<dyn Contract<Empty>> {
    Box::new(ContractWrapper::new(execute, instantiate, query))
}

fn delegations() -> Box<dyn Contract<Empty>> {
    Box::new(ContractWrapper::new(
        deleg::execute,
        deleg::instantiate,
        deleg::query,
    ))
}

fn t0() -> u64 {
    parse_rfc3339("2026-12-01T10:00:00Z").unwrap().0 as u64
}

struct T {
    app: App,
    treasury: Addr,
    deleg: Addr,
    admin: Addr,
    agent: Addr,
    recipient: Addr,
    rules: SigningKey,
}

fn setup() -> T {
    let admin = Addr::unchecked("admin");
    let agent = Addr::unchecked("agent");
    let recipient = Addr::unchecked("beneficiary");
    let donor = Addr::unchecked("donor");
    let mut app = AppBuilder::new().build(|r, _, s| {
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
    let rules = SigningKey::from_bytes(&[7; 32]);
    let tr = app
        .instantiate_contract(
            tcode,
            admin.clone(),
            &InstantiateMsg {
                denom: DENOM.into(),
                rules_pubkey: Binary::from(rules.verifying_key().to_bytes().to_vec()),
                delegations: deleg.to_string(),
                units_per_cent: Uint128::new(UNITS_PER_CENT),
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
    let mut t = T {
        app,
        treasury: tr,
        deleg,
        admin,
        agent,
        recipient,
        rules,
    };
    register(&mut t, "d1", t0() + 30 * 86_400);
    t
}

fn register(t: &mut T, id: &str, expires: u64) {
    t.app
        .execute_contract(
            t.admin.clone(),
            t.deleg.clone(),
            &deleg::ExecuteMsg::Register {
                id: id.into(),
                agent: t.agent.to_string(),
                token_hash: format!("sha256:{}", "ab".repeat(32)),
                caps: deleg::Caps {
                    per_tx_cents: PER_TX,
                    per_period_cents: PER_PERIOD,
                    period_secs: PERIOD,
                },
                expires: Timestamp::from_seconds(expires),
            },
            &[],
        )
        .unwrap();
}

const SALT: &[u8] = b"salt-0123456789";

/// A well-formed Pay for `case`, paying `amount` dollars to the default recipient, signed by the
/// rules key, expiring one hour after block time.
struct Req {
    case_id: String,
    amount: String,
    recipient: String,
    salt: Vec<u8>,
    delegation: String,
    approval_case: String,
    approval_amount: String,
    commit_recipient: String,
    expires: String,
    signer: SigningKey,
    /// The domain the approval is signed for (a test can sign for another one).
    chain_id: String,
    treasury: String,
}

fn req(t: &T, case: &str, amount: &str) -> Req {
    Req {
        case_id: case.into(),
        amount: amount.into(),
        recipient: t.recipient.to_string(),
        salt: SALT.to_vec(),
        delegation: "d1".into(),
        approval_case: case.into(),
        approval_amount: amount.into(),
        commit_recipient: t.recipient.to_string(),
        expires: "2026-12-01T11:00:00Z".into(),
        signer: t.rules.clone(),
        chain_id: t.app.block_info().chain_id,
        treasury: t.treasury.to_string(),
    }
}

fn msg(r: &Req) -> ExecuteMsg {
    let commitment = recipient_commitment(&r.salt, &r.commit_recipient, &r.approval_case);
    let bytes = signing_bytes(&ApprovalFields {
        case_id: &r.approval_case,
        amount_usd: &r.approval_amount,
        recipient_commitment: &commitment,
        decision_leaf: "sha256:0101010101010101010101010101010101010101010101010101010101010101",
        expires: &r.expires,
        chain_id: &r.chain_id,
        treasury: &r.treasury,
    })
    .unwrap();
    ExecuteMsg::Pay {
        case_id: r.case_id.clone(),
        amount_usd: r.amount.clone(),
        recipient: r.recipient.clone(),
        salt: Binary::from(r.salt.clone()),
        delegation_id: r.delegation.clone(),
        approval: Approval {
            case_id: r.approval_case.clone(),
            amount_usd: r.approval_amount.clone(),
            recipient_commitment: commitment,
            decision_leaf:
                "sha256:0101010101010101010101010101010101010101010101010101010101010101".into(),
            expires: r.expires.clone(),
            sig: Binary::from(r.signer.sign(&bytes).to_bytes().to_vec()),
        },
    }
}

fn pay_as(t: &mut T, sender: &Addr, r: &Req) -> anyhow::Result<AppResponse> {
    t.app
        .execute_contract(sender.clone(), t.treasury.clone(), &msg(r), &[])
}

fn pay(t: &mut T, r: &Req) -> anyhow::Result<AppResponse> {
    let a = t.agent.clone();
    pay_as(t, &a, r)
}

fn assert_err(res: anyhow::Result<AppResponse>, needle: &str) {
    let e = res.expect_err("expected the payment to be rejected");
    let s = e.root_cause().to_string();
    assert!(s.contains(needle), "got {s:?}, wanted {needle:?}");
}

fn advance(t: &mut T, secs: u64) {
    t.app.update_block(|b| b.time = b.time.plus_seconds(secs));
}

fn balance(t: &T, who: &Addr) -> Uint128 {
    t.app.wrap().query_balance(who, DENOM).unwrap().amount
}

fn paid(t: &T, case: &str) -> Option<Payout> {
    t.app
        .wrap()
        .query_wasm_smart(
            t.treasury.clone(),
            &QueryMsg::Payout {
                case_id: case.into(),
            },
        )
        .unwrap()
}

fn spent(t: &T) -> u64 {
    let r: PeriodSpentResponse = t
        .app
        .wrap()
        .query_wasm_smart(
            t.treasury.clone(),
            &QueryMsg::PeriodSpent {
                delegation_id: "d1".into(),
            },
        )
        .unwrap();
    r.spent_cents
}

#[test]
fn valid_payment_moves_funds_and_records() {
    let mut t = setup();
    let r = req(&t, "case_42", "180.5");
    let res = pay(&mut t, &r).unwrap();
    assert_eq!(
        balance(&t, &t.recipient),
        Uint128::new(18_050 * UNITS_PER_CENT)
    );
    let p = paid(&t, "case_42").unwrap();
    assert_eq!(p.amount_cents, 18_050);
    assert_eq!(p.recipient, t.recipient);
    assert_eq!(spent(&t), 18_050);
    let bal: cosmwasm_std::Coin = t
        .app
        .wrap()
        .query_wasm_smart(t.treasury.clone(), &QueryMsg::Balance {})
        .unwrap();
    assert_eq!(
        bal.amount,
        Uint128::new(500_000_000_000 - 18_050 * UNITS_PER_CENT)
    );
    let ev = res
        .events
        .iter()
        .find(|e| e.ty == "wasm-glassbox_payout")
        .expect("payout event");
    let get = |k: &str| {
        ev.attributes
            .iter()
            .find(|a| a.key == k)
            .unwrap()
            .value
            .clone()
    };
    assert_eq!(get("case_id"), "case_42");
    assert_eq!(get("amount"), (18_050 * UNITS_PER_CENT).to_string());
    assert_eq!(get("recipient"), t.recipient.to_string());
}

#[test]
fn double_pay_of_a_case_is_rejected() {
    let mut t = setup();
    let r = req(&t, "case_1", "10");
    pay(&mut t, &r).unwrap();
    assert_err(pay(&mut t, &r), "already been paid");
    assert_eq!(
        balance(&t, &t.recipient),
        Uint128::new(1_000 * UNITS_PER_CENT)
    );
    // A fresh approval for the same case (different amount) is no way round it either.
    let r2 = req(&t, "case_1", "11");
    assert_err(pay(&mut t, &r2), "already been paid");
}

#[test]
fn expired_approval_rejected_and_valid_exactly_at_expiry() {
    let mut t = setup();
    let mut r = req(&t, "c_exp", "10");
    r.expires = "2026-12-01T10:00:00Z".into(); // == block time: still valid
    pay(&mut t, &r).unwrap();

    advance(&mut t, 1);
    let mut r = req(&t, "c_late", "10");
    r.expires = "2026-12-01T10:00:00Z".into(); // one second ago
    assert_err(pay(&mut t, &r), "approval has expired");
}

#[test]
fn expiry_with_fraction_and_offset() {
    let mut t = setup();
    advance(&mut t, 1); // block time 10:00:01
    let mut r = req(&t, "c_a", "10");
    r.expires = "2026-12-01T10:00:00.999999999Z".into();
    assert_err(pay(&mut t, &r), "approval has expired");
    let mut r = req(&t, "c_b", "10");
    r.expires = "2026-12-01T11:00:01+01:00".into(); // exactly now
    pay(&mut t, &r).unwrap();
    let mut r = req(&t, "c_c", "10");
    r.expires = "garbage".into();
    assert_err(pay(&mut t, &r), "approval has expired");
}

#[test]
fn per_tx_cap() {
    let mut t = setup();
    let r = req(&t, "big", "500.01");
    assert_err(pay(&mut t, &r), "per-transaction cap");
    let r = req(&t, "edge", "500");
    pay(&mut t, &r).unwrap();
}

#[test]
fn splitting_cannot_evade_the_period_cap() {
    let mut t = setup();
    for i in 0..3 {
        let r = req(&t, &format!("s{i}"), "300");
        pay(&mut t, &r).unwrap();
    }
    assert_eq!(spent(&t), 90_000);
    let r = req(&t, "s3", "300");
    assert_err(pay(&mut t, &r), "per-period cap");
    // Exactly up to the cap is fine; one cent past it is not.
    let r = req(&t, "s4", "100.01");
    assert_err(pay(&mut t, &r), "per-period cap");
    let r = req(&t, "s5", "100");
    pay(&mut t, &r).unwrap();
    let r = req(&t, "s6", "0.01");
    assert_err(pay(&mut t, &r), "per-period cap");
    assert_eq!(
        balance(&t, &t.recipient),
        Uint128::new(100_000 * UNITS_PER_CENT)
    );
}

#[test]
fn window_rolls_off_so_a_later_payment_succeeds() {
    let mut t = setup();
    let r = req(&t, "w0", "500");
    pay(&mut t, &r).unwrap();
    advance(&mut t, 3_600);
    let mut r = req(&t, "w1", "500");
    r.expires = "2026-12-01T12:00:00Z".into();
    pay(&mut t, &r).unwrap(); // 1000 in window: at the cap
    let mut r = req(&t, "w2", "100");
    r.expires = "2026-12-02T12:00:00Z".into();
    assert_err(pay(&mut t, &r), "per-period cap");

    // The first payment leaves the window PERIOD seconds after it was made.
    advance(&mut t, PERIOD - 3_600 - 1);
    assert_err(pay(&mut t, &r), "per-period cap");
    advance(&mut t, 1);
    assert_eq!(spent(&t), 50_000); // only w1 remains
    pay(&mut t, &r).unwrap();
    assert_eq!(spent(&t), 60_000);
}

#[test]
fn wrong_recipient_commitment_mismatch() {
    let mut t = setup();
    // The approval commits to the beneficiary; the server asks to pay someone else.
    let thief = Addr::unchecked("thief");
    let mut r = req(&t, "c1", "10");
    r.recipient = thief.to_string();
    assert_err(pay(&mut t, &r), "recipient is not the one");
    assert_eq!(balance(&t, &thief), Uint128::zero());
    // A different salt in the message than the one committed to breaks the binding too.
    let mut m = msg(&req(&t, "c1", "10"));
    if let ExecuteMsg::Pay { salt, .. } = &mut m {
        *salt = Binary::from(b"other-salt".to_vec());
    }
    let a = t.agent.clone();
    let e = t
        .app
        .execute_contract(a, t.treasury.clone(), &m, &[])
        .unwrap_err();
    assert!(e
        .root_cause()
        .to_string()
        .contains("recipient is not the one"));
}

#[test]
fn wrong_sender() {
    let mut t = setup();
    let other = Addr::unchecked("stranger");
    let r = req(&t, "c1", "10");
    assert_err(pay_as(&mut t, &other, &r), "not the delegated agent");
    let admin = t.admin.clone();
    assert_err(pay_as(&mut t, &admin, &r), "not the delegated agent");
}

#[test]
fn revoked_expired_and_unknown_delegation() {
    let mut t = setup();
    let r = req(&t, "c1", "10");

    let mut unknown = req(&t, "c1", "10");
    unknown.delegation = "nope".into();
    assert_err(pay(&mut t, &unknown), "not found");

    t.app
        .execute_contract(
            t.admin.clone(),
            t.deleg.clone(),
            &deleg::ExecuteMsg::Revoke { id: "d1".into() },
            &[],
        )
        .unwrap();
    assert_err(pay(&mut t, &r), "revoked");

    register(&mut t, "d2", t0() + 100);
    let mut r2 = req(&t, "c2", "10");
    r2.delegation = "d2".into();
    pay(&mut t, &r2).unwrap();
    advance(&mut t, 100); // delegation expiry reached
    let mut r3 = req(&t, "c3", "10");
    r3.delegation = "d2".into();
    assert_err(pay(&mut t, &r3), "delegation has expired");
}

#[test]
fn bad_signature() {
    let mut t = setup();
    let mut r = req(&t, "c1", "10");
    r.signer = SigningKey::from_bytes(&[8; 32]);
    assert_err(pay(&mut t, &r), "signature is not valid");

    // A malformed (short) signature is rejected, not a panic.
    let mut m = msg(&req(&t, "c2", "10"));
    if let ExecuteMsg::Pay { approval, .. } = &mut m {
        approval.sig = Binary::from(vec![1, 2, 3]);
    }
    let a = t.agent.clone();
    let e = t
        .app
        .execute_contract(a, t.treasury.clone(), &m, &[])
        .unwrap_err();
    assert!(e
        .root_cause()
        .to_string()
        .contains("signature is not valid"));
}

#[test]
fn signature_covers_every_field() {
    let mut t = setup();
    let a = t.agent.clone();
    let base = msg(&req(&t, "c1", "10"));
    let mutate = |f: fn(&mut Approval)| {
        let mut m = base.clone();
        if let ExecuteMsg::Pay { approval, .. } = &mut m {
            f(approval);
        }
        m
    };
    for m in [
        mutate(|a| a.decision_leaf = format!("sha256:{}", "02".repeat(32))),
        mutate(|a| a.expires = "2030-01-01T00:00:00Z".into()),
        mutate(|a| a.recipient_commitment = format!("sha256:{}", "00".repeat(32))),
    ] {
        let e = t
            .app
            .execute_contract(a.clone(), t.treasury.clone(), &m, &[])
            .unwrap_err();
        assert!(e
            .root_cause()
            .to_string()
            .contains("signature is not valid"));
    }
}

#[test]
fn approval_for_a_different_case() {
    let mut t = setup();
    // Properly signed approval for case_A used to pay case_B.
    let mut r = req(&t, "case_B", "10");
    r.approval_case = "case_A".into();
    assert_err(pay(&mut t, &r), "different case");
}

#[test]
fn amount_mismatch_between_msg_and_approval() {
    let mut t = setup();
    let mut r = req(&t, "c1", "10");
    r.approval_amount = "9".into(); // approval authorises $9, server asks for $10
    assert_err(pay(&mut t, &r), "differs from the requested");
    let mut r = req(&t, "c1", "10");
    r.approval_amount = "10.5".into();
    assert_err(pay(&mut t, &r), "differs from the requested");
}

#[test]
fn non_canonical_or_zero_amounts_rejected() {
    let mut t = setup();
    for a in ["10.0", "010", "1e1", "0", "-5", "", "10.123"] {
        let mut r = req(&t, "c1", a);
        r.approval_amount = a.into();
        let m = {
            // Build with a valid canonical placeholder so signing_bytes does not refuse.
            let mut ok = msg(&req(&t, "c1", "10"));
            if let ExecuteMsg::Pay {
                amount_usd,
                approval,
                ..
            } = &mut ok
            {
                *amount_usd = a.into();
                approval.amount_usd = a.into();
            }
            ok
        };
        let ag = t.agent.clone();
        assert!(
            t.app
                .execute_contract(ag, t.treasury.clone(), &m, &[])
                .is_err(),
            "{a:?}"
        );
        let _ = r;
    }
    assert_eq!(balance(&t, &t.recipient), Uint128::zero());
}

#[test]
fn failed_payment_leaves_no_trace() {
    let mut t = setup();
    let r = req(&t, "c1", "600");
    assert_err(pay(&mut t, &r), "per-transaction cap");
    assert!(paid(&t, "c1").is_none());
    assert_eq!(spent(&t), 0);
}

#[test]
fn pay_takes_no_funds() {
    let mut t = setup();
    let donor = Addr::unchecked("donor");
    let e = t
        .app
        .execute_contract(
            donor,
            t.treasury.clone(),
            &msg(&req(&t, "c1", "10")),
            &[coin(1, DENOM)],
        )
        .unwrap_err();
    assert!(e.root_cause().to_string().contains("no funds"));
}

#[test]
fn deposit_requires_exactly_the_configured_denom() {
    let mut t = setup();
    let donor = Addr::unchecked("donor");
    let m = ExecuteMsg::Deposit {
        donation_ref: "x".into(),
        program: "p".into(),
    };
    assert!(t
        .app
        .execute_contract(donor.clone(), t.treasury.clone(), &m, &[])
        .is_err());
    assert!(t
        .app
        .execute_contract(donor.clone(), t.treasury.clone(), &m, &[coin(1, "other")])
        .is_err());
    let res = t
        .app
        .execute_contract(donor, t.treasury.clone(), &m, &[coin(5, DENOM)])
        .unwrap();
    assert!(res.events.iter().any(|e| e.ty == "wasm-glassbox_deposit"));
}

mod admin_tests;
mod hardening_tests;
mod invariant_tests;
mod me_id_tests;
mod settings_tests;
mod token_tests;

/// Domain separation: an approval signed by the right rules key for ANOTHER treasury or ANOTHER chain
/// is refused here, even though the rules key and every other field are the same. (A second treasury
/// sharing the rules key is the case this closes.)
#[test]
fn an_approval_for_another_treasury_or_chain_is_refused() {
    let mut t = setup();
    let mut other_treasury = req(&t, "c1", "10");
    other_treasury.treasury = "contract99".into();
    assert_err(pay(&mut t, &other_treasury), "signature is not valid");

    let mut other_chain = req(&t, "c1", "10");
    other_chain.chain_id = "some-other-chain-1".into();
    assert_err(pay(&mut t, &other_chain), "signature is not valid");

    // the refusals left the case payable, and the right domain pays
    let ok = req(&t, "c1", "10");
    pay(&mut t, &ok).unwrap();
}
