//! Tests for the admin controls (src/admin.rs), run against the real delegations contract.

use super::*;
use crate::admin::within_bounds_for_test;

pub(super) const DAY: u64 = 86_400;
pub(super) const SWEEP_DELAY: u64 = 7 * DAY;
pub(super) const GLOBAL_CAP: u64 = 120_000; // $1200 across all delegations in a day

pub(super) fn key(seed: u8) -> SigningKey {
    SigningKey::from_bytes(&[seed; 32])
}

pub(super) fn pk(k: &SigningKey) -> Binary {
    Binary::from(k.verifying_key().to_bytes().to_vec())
}

/// Same fixture as `setup`, but with the admin configuration filled in.
pub(super) fn setup_admin(f: impl FnOnce(&mut InstantiateMsg)) -> T {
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
    let mut init = InstantiateMsg {
        denom: DENOM.into(),
        cw20: None,
        rules_pubkey: pk(&rules),
        delegations: deleg.to_string(),
        units_per_cent: Uint128::new(UNITS_PER_CENT),
        admin: Some("admin".into()),
        pausers: vec!["pauser".into()],
        reserve: Some("reserve".into()),
        delay_secs: DAY,
        sweep_delay_secs: SWEEP_DELAY,
        global_cap_cents: Some(GLOBAL_CAP),
        global_window_secs: DAY,
        max_rate_change_bps: 500,
        require_me_id: false,
        min_kyc: None,
    };
    f(&mut init);
    let tr = app
        .instantiate_contract(tcode, admin.clone(), &init, &[], "t", None)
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
    register(&mut t, "d1", t0() + 30 * DAY);
    register(&mut t, "d2", t0() + 30 * DAY);
    t
}

pub(super) fn run(t: &mut T, who: &str, m: ExecuteMsg) -> anyhow::Result<AppResponse> {
    t.app
        .execute_contract(Addr::unchecked(who), t.treasury.clone(), &m, &[])
}

pub(super) fn cfg_of(t: &T) -> ConfigResponse {
    t.app
        .wrap()
        .query_wasm_smart(t.treasury.clone(), &QueryMsg::Config {})
        .unwrap()
}

fn is_paused(t: &T) -> bool {
    let r: PausedResponse = t
        .app
        .wrap()
        .query_wasm_smart(t.treasury.clone(), &QueryMsg::Paused {})
        .unwrap();
    r.paused
}

fn global_spent(t: &T) -> GlobalSpentResponse {
    t.app
        .wrap()
        .query_wasm_smart(t.treasury.clone(), &QueryMsg::GlobalSpent {})
        .unwrap()
}

/// The single `wasm-glassbox_admin` event of a response, as (key, value) pairs.
pub(super) fn admin_event(res: &AppResponse) -> Vec<(String, String)> {
    let evs: Vec<_> = res
        .events
        .iter()
        .filter(|e| e.ty == "wasm-glassbox_admin")
        .collect();
    assert_eq!(evs.len(), 1, "expected exactly one glassbox_admin event");
    evs[0]
        .attributes
        .iter()
        .filter(|a| a.key != "_contract_address")
        .map(|a| (a.key.clone(), a.value.clone()))
        .collect()
}

pub(super) fn attr(ev: &[(String, String)], k: &str) -> String {
    ev.iter()
        .find(|(a, _)| a == k)
        .unwrap_or_else(|| panic!("no attribute {k} in {ev:?}"))
        .1
        .clone()
}

pub(super) fn pay_on(
    t: &mut T,
    case: &str,
    amount: &str,
    delegation: &str,
) -> anyhow::Result<AppResponse> {
    let mut r = req(t, case, amount);
    r.delegation = delegation.into();
    r.expires = "2026-12-20T00:00:00Z".into();
    pay(t, &r)
}

// ---- immutability without an admin ----

#[test]
fn without_an_admin_every_admin_message_is_refused() {
    let mut t = setup(); // no admin configured
    let msgs = vec![
        ExecuteMsg::Pause {},
        ExecuteMsg::Unpause {},
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
        ExecuteMsg::CancelRulesKey {},
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1),
        },
        ExecuteMsg::CancelSweep {},
        ExecuteMsg::SetGlobalCap {
            cap_cents: 1,
            window_secs: 1,
        },
        ExecuteMsg::ProposeGlobalCap {
            cap_cents: 1,
            window_secs: 1,
        },
        ExecuteMsg::CancelGlobalCap {},
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(1),
        },
        ExecuteMsg::CancelRate {},
        ExecuteMsg::ProposeAdmin {
            new_admin: "eve".into(),
        },
    ];
    for who in ["admin", "pauser", "eve"] {
        for m in &msgs {
            let e = run(&mut t, who, m.clone()).unwrap_err();
            let s = e.root_cause().to_string();
            assert!(s.contains("unauthorized"), "{who} {m:?}: {s}");
        }
    }
    // nothing to apply or execute, and nobody can accept an admin role
    assert_err(
        run(&mut t, "eve", ExecuteMsg::AcceptAdmin {}),
        "unauthorized",
    );
    for m in [
        ExecuteMsg::ApplyRulesKey {},
        ExecuteMsg::ExecuteSweep {},
        ExecuteMsg::ApplyGlobalCap {},
        ExecuteMsg::ApplyRate {},
    ] {
        assert_err(run(&mut t, "eve", m), "pending");
    }
    let c = cfg_of(&t);
    assert_eq!(c.admin, None);
    assert!(!c.paused && c.global_cap_cents.is_none());
    // and payments behave as before
    let r = req(&t, "case_1", "10");
    pay(&mut t, &r).unwrap();
}

#[test]
fn old_instance_json_without_the_new_fields_still_instantiates() {
    let j = r#"{"denom":"ucc","rules_pubkey":"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8=","delegations":"x","units_per_cent":"5"}"#;
    let m: InstantiateMsg = serde_json::from_str(j).unwrap();
    assert_eq!(m.admin, None);
    assert!(m.pausers.is_empty() && m.reserve.is_none() && m.global_cap_cents.is_none());
    assert_eq!(
        (m.delay_secs, m.sweep_delay_secs, m.max_rate_change_bps),
        (0, 0, 0)
    );
}

#[test]
fn instantiate_validates_the_admin_configuration() {
    let try_cfg = |f: fn(&mut InstantiateMsg)| {
        std::panic::catch_unwind(|| {
            setup_admin(f);
        })
        .is_err()
    };
    assert!(try_cfg(|m| {
        m.admin = None;
        m.pausers = vec!["pauser".into()]
    }));
    assert!(try_cfg(|m| m.global_cap_cents = Some(0)));
    assert!(try_cfg(|m| {
        m.global_cap_cents = Some(5);
        m.global_window_secs = 0
    }));
    // a cap without an admin is allowed: it is simply fixed
    setup_admin(|m| {
        m.admin = None;
        m.pausers = vec![]
    });
}

// ---- pause ----

#[test]
fn pause_blocks_pay_only_and_unpause_is_admin_only() {
    let mut t = setup_admin(|_| {});
    let res = run(&mut t, "pauser", ExecuteMsg::Pause {}).unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "pause");
    assert_eq!(attr(&ev, "by"), "pauser");
    assert!(is_paused(&t) && cfg_of(&t).paused);

    let r = req(&t, "case_1", "10");
    assert_err(pay(&mut t, &r), "paused");
    // deposits and queries work
    let donor = Addr::unchecked("donor");
    t.app
        .execute_contract(
            donor,
            t.treasury.clone(),
            &ExecuteMsg::Deposit {
                donation_ref: "d".into(),
                program: "p".into(),
            },
            &[coin(5, DENOM)],
        )
        .unwrap();
    assert!(paid(&t, "case_1").is_none());

    // a pauser cannot unpause; neither can a stranger; a stranger cannot pause
    assert_err(
        run(&mut t, "pauser", ExecuteMsg::Unpause {}),
        "only the admin",
    );
    assert_err(run(&mut t, "eve", ExecuteMsg::Unpause {}), "only the admin");
    assert_err(
        run(&mut t, "eve", ExecuteMsg::Pause {}),
        "admin or a pauser",
    );
    assert!(is_paused(&t));

    let res = run(&mut t, "admin", ExecuteMsg::Unpause {}).unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "unpause");
    assert!(!is_paused(&t));
    pay(&mut t, &r).unwrap();

    // the admin may pause too
    run(&mut t, "admin", ExecuteMsg::Pause {}).unwrap();
    assert!(is_paused(&t));
}

#[test]
fn admin_messages_take_no_funds() {
    let mut t = setup_admin(|_| {});
    let e = t
        .app
        .execute_contract(
            Addr::unchecked("donor"),
            t.treasury.clone(),
            &ExecuteMsg::Pause {},
            &[coin(1, DENOM)],
        )
        .unwrap_err();
    assert!(e.root_cause().to_string().contains("no funds"));
}

// ---- rules key rotation ----

#[test]
fn rules_key_rotation_with_delay_and_old_key_refused_after_apply() {
    let mut t = setup_admin(|_| {});
    let new = key(8);

    assert_err(
        run(
            &mut t,
            "eve",
            ExecuteMsg::ProposeRulesKey { pubkey: pk(&new) },
        ),
        "only the admin",
    );
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeRulesKey {
                pubkey: Binary::from(vec![1u8; 31]),
            },
        ),
        "32 bytes",
    );
    let res = run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRulesKey { pubkey: pk(&new) },
    )
    .unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "propose_rules_key");
    assert_eq!(attr(&ev, "effective_at"), (t0() + DAY).to_string());
    assert_eq!(
        cfg_of(&t).pending_rules_key.unwrap().effective_at,
        t0() + DAY
    );

    // only one pending change at a time
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeRulesKey { pubkey: pk(&new) },
        ),
        "already pending",
    );
    // before the delay: refused, and the old key still works
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyRulesKey {}),
        "not effective until",
    );
    let r = req(&t, "case_old", "10");
    pay(&mut t, &r).unwrap();

    // cancel, then propose again
    let res = run(&mut t, "admin", ExecuteMsg::CancelRulesKey {}).unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "cancel_rules_key");
    assert!(cfg_of(&t).pending_rules_key.is_none());
    assert_err(
        run(&mut t, "admin", ExecuteMsg::CancelRulesKey {}),
        "no rules key change",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyRulesKey {}),
        "no rules key change",
    );
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRulesKey { pubkey: pk(&new) },
    )
    .unwrap();
    advance(&mut t, DAY - 1);
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyRulesKey {}),
        "not effective until",
    );
    advance(&mut t, 1);

    // anyone may apply once effective
    let res = run(&mut t, "eve", ExecuteMsg::ApplyRulesKey {}).unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "apply_rules_key");
    assert_eq!(attr(&ev, "by"), "eve");
    assert_eq!(cfg_of(&t).rules_pubkey, pk(&new));
    assert!(cfg_of(&t).pending_rules_key.is_none());

    // a payment approved by the old key now fails; the new key works
    let mut old = req(&t, "case_a", "10");
    old.expires = "2026-12-03T00:00:00Z".into();
    assert_err(pay(&mut t, &old), "signature");
    let mut fresh = req(&t, "case_a", "10");
    fresh.expires = "2026-12-03T00:00:00Z".into();
    fresh.signer = new;
    pay(&mut t, &fresh).unwrap();
}

// ---- sweep ----

#[test]
fn sweep_goes_to_the_reserve_after_the_delay() {
    let mut t = setup_admin(|_| {});
    let reserve = Addr::unchecked("reserve");
    let amt = Uint128::new(1_000_000);

    assert_err(
        run(&mut t, "eve", ExecuteMsg::ProposeSweep { amount: amt }),
        "only the admin",
    );
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeSweep {
                amount: Uint128::zero(),
            },
        ),
        "zero",
    );
    let res = run(&mut t, "admin", ExecuteMsg::ProposeSweep { amount: amt }).unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "reserve"), "reserve");
    assert_eq!(attr(&ev, "effective_at"), (t0() + SWEEP_DELAY).to_string());
    // a second pending sweep is refused
    assert_err(
        run(&mut t, "admin", ExecuteMsg::ProposeSweep { amount: amt }),
        "already pending",
    );
    assert_eq!(cfg_of(&t).pending_sweep.unwrap().amount, amt);

    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "not effective until",
    );
    advance(&mut t, SWEEP_DELAY - 1);
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "not effective until",
    );
    advance(&mut t, 1);

    let before = balance(&t, &t.treasury);
    // a stranger triggers it, but the money goes to the reserve, nowhere else
    let res = run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}).unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "execute_sweep");
    assert_eq!(attr(&ev, "amount"), "1000000");
    assert_eq!(balance(&t, &reserve), amt);
    assert_eq!(balance(&t, &Addr::unchecked("eve")), Uint128::zero());
    assert_eq!(balance(&t, &t.treasury), before - amt);
    assert!(cfg_of(&t).pending_sweep.is_none());
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "no sweep change",
    );
}

#[test]
fn sweep_can_be_cancelled_and_fails_without_reserve_or_balance() {
    let mut t = setup_admin(|_| {});
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1),
        },
    )
    .unwrap();
    let res = run(&mut t, "admin", ExecuteMsg::CancelSweep {}).unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "cancel_sweep");
    assert_err(
        run(&mut t, "admin", ExecuteMsg::CancelSweep {}),
        "no sweep change",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "no sweep change",
    );

    // more than the balance: the proposal is accepted, execution is refused
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(500_000_000_001),
        },
    )
    .unwrap();
    advance(&mut t, SWEEP_DELAY);
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "exceeds the balance",
    );
    assert_eq!(balance(&t, &Addr::unchecked("reserve")), Uint128::zero());

    // no reserve at instantiate: no sweep at all
    let mut t = setup_admin(|m| m.reserve = None);
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeSweep {
                amount: Uint128::new(1),
            },
        ),
        "no reserve",
    );
}

// ---- treasury-wide cap ----

#[test]
fn global_cap_spans_delegations_and_the_window_rolls() {
    let mut t = setup_admin(|_| {});
    pay_on(&mut t, "c1", "500", "d1").unwrap(); // 50_000
    pay_on(&mut t, "c2", "500", "d2").unwrap(); // 100_000 in total
    assert_eq!(global_spent(&t).spent_cents, 100_000);
    // d2 has room under its own cap (50_000 of 100_000 used) but the treasury would pass 120_000
    assert_err(pay_on(&mut t, "c3", "300", "d2"), "treasury-wide cap");
    assert!(paid(&t, "c3").is_none());
    // exactly reaching the cap is fine
    pay_on(&mut t, "c3", "200", "d2").unwrap();
    assert_eq!(global_spent(&t).spent_cents, GLOBAL_CAP);
    assert_err(pay_on(&mut t, "c4", "1", "d1"), "");

    advance(&mut t, DAY + 1);
    assert_eq!(global_spent(&t).spent_cents, 0);
    pay_on(&mut t, "c4", "300", "d2").unwrap();
    assert_eq!(global_spent(&t).spent_cents, 30_000);
}

#[test]
fn global_cap_is_checked_in_addition_to_the_delegation_caps() {
    let mut t = setup_admin(|m| m.global_cap_cents = Some(1_000_000));
    pay_on(&mut t, "c1", "500", "d1").unwrap();
    pay_on(&mut t, "c2", "500", "d1").unwrap();
    assert_err(pay_on(&mut t, "c3", "1", "d1"), "per-period cap");
}

#[test]
fn set_global_cap_only_tightens_immediately() {
    let mut t = setup_admin(|_| {});
    assert_err(
        run(
            &mut t,
            "eve",
            ExecuteMsg::SetGlobalCap {
                cap_cents: 1,
                window_secs: DAY,
            },
        ),
        "only the admin",
    );
    let res = run(
        &mut t,
        "admin",
        ExecuteMsg::SetGlobalCap {
            cap_cents: 60_000,
            window_secs: DAY,
        },
    )
    .unwrap();
    assert_eq!(attr(&admin_event(&res), "cap_cents"), "60000");
    assert_eq!(cfg_of(&t).global_cap_cents, Some(60_000));
    // raising, or shortening the window, is refused on this path
    for (cap, win) in [
        (60_001, DAY),
        (50_000, DAY - 1),
        (50_000, DAY + 1),
        (70_000, DAY * 2),
    ] {
        assert_err(
            run(
                &mut t,
                "admin",
                ExecuteMsg::SetGlobalCap {
                    cap_cents: cap,
                    window_secs: win,
                },
            ),
            "propose it with a delay",
        );
    }
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::SetGlobalCap {
                cap_cents: 0,
                window_secs: DAY,
            },
        ),
        "above zero",
    );
    // the lowered cap is enforced
    pay_on(&mut t, "c1", "500", "d1").unwrap();
    assert_err(pay_on(&mut t, "c2", "101", "d2"), "treasury-wide cap");
}

#[test]
fn raising_the_global_cap_goes_through_the_delay() {
    let mut t = setup_admin(|_| {});
    assert_err(
        run(
            &mut t,
            "eve",
            ExecuteMsg::ProposeGlobalCap {
                cap_cents: 1,
                window_secs: 1,
            },
        ),
        "only the admin",
    );
    let res = run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeGlobalCap {
            cap_cents: 500_000,
            window_secs: 2 * DAY,
        },
    )
    .unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "propose_global_cap");
    assert_eq!(cfg_of(&t).pending_global_cap.unwrap().cap_cents, 500_000);
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeGlobalCap {
                cap_cents: 5,
                window_secs: 5,
            },
        ),
        "already pending",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyGlobalCap {}),
        "not effective until",
    );
    // still enforced at the old value
    pay_on(&mut t, "c1", "500", "d1").unwrap();
    pay_on(&mut t, "c2", "500", "d2").unwrap();
    assert_err(pay_on(&mut t, "c3", "300", "d2"), "treasury-wide cap");

    advance(&mut t, DAY);
    run(&mut t, "eve", ExecuteMsg::ApplyGlobalCap {}).unwrap();
    let c = cfg_of(&t);
    assert_eq!(
        (c.global_cap_cents, c.global_window_secs),
        (Some(500_000), 2 * DAY)
    );
    assert!(c.pending_global_cap.is_none());
    // c1 and c2 are 24h old, and the window is now 48h, so they still count; 100_000 + 300_00 is fine
    assert_eq!(global_spent(&t).spent_cents, 100_000);
    pay_on(&mut t, "c3", "300", "d2").unwrap();

    // cancel
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeGlobalCap {
            cap_cents: 7,
            window_secs: 7,
        },
    )
    .unwrap();
    let res = run(&mut t, "admin", ExecuteMsg::CancelGlobalCap {}).unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "cancel_global_cap");
    assert_err(
        run(&mut t, "admin", ExecuteMsg::CancelGlobalCap {}),
        "no global cap change",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyGlobalCap {}),
        "no global cap change",
    );
}

#[test]
fn a_cap_can_be_introduced_where_none_existed() {
    let mut t = setup_admin(|m| {
        m.global_cap_cents = None;
        m.global_window_secs = 0;
    });
    pay_on(&mut t, "c1", "500", "d1").unwrap();
    assert_eq!(global_spent(&t).cap_cents, None);
    run(
        &mut t,
        "admin",
        ExecuteMsg::SetGlobalCap {
            cap_cents: 10_000,
            window_secs: DAY,
        },
    )
    .unwrap();
    assert_err(pay_on(&mut t, "c2", "101", "d1"), "treasury-wide cap");
    pay_on(&mut t, "c2", "100", "d1").unwrap();
}

// ---- rate ----

#[test]
fn rate_change_is_bounded_delayed_and_cancellable() {
    let mut t = setup_admin(|_| {}); // 500 bps = 5% per change, 10_000 now
    assert_err(
        run(
            &mut t,
            "eve",
            ExecuteMsg::ProposeRate {
                units_per_cent: Uint128::new(10_100),
            },
        ),
        "only the admin",
    );
    // 5% of 10_000 is 500: 10_501 and 9_499 are out, 10_500 and 9_500 are in
    for bad in [10_501u128, 9_499, 0, 1_000_000] {
        assert_err(
            run(
                &mut t,
                "admin",
                ExecuteMsg::ProposeRate {
                    units_per_cent: Uint128::new(bad),
                },
            ),
            if bad == 0 {
                "above zero"
            } else {
                "basis points"
            },
        );
    }
    let res = run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(10_500),
        },
    )
    .unwrap();
    assert_eq!(attr(&admin_event(&res), "units_per_cent"), "10500");
    assert_eq!(
        cfg_of(&t).pending_rate.unwrap().units_per_cent,
        Uint128::new(10_500)
    );
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeRate {
                units_per_cent: Uint128::new(10_000),
            },
        ),
        "already pending",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyRate {}),
        "not effective until",
    );
    // the old rate pays until applied
    let r = req(&t, "c1", "10");
    pay(&mut t, &r).unwrap();
    assert_eq!(balance(&t, &t.recipient), Uint128::new(1_000 * 10_000));

    advance(&mut t, DAY);
    run(&mut t, "eve", ExecuteMsg::ApplyRate {}).unwrap();
    assert_eq!(cfg_of(&t).units_per_cent, Uint128::new(10_500));
    let mut r = req(&t, "c2", "10");
    r.expires = "2026-12-03T00:00:00Z".into();
    pay(&mut t, &r).unwrap();
    assert_eq!(
        balance(&t, &t.recipient),
        Uint128::new(1_000 * 10_000 + 1_000 * 10_500)
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyRate {}),
        "no rate change",
    );

    // cancel
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(10_000),
        },
    )
    .unwrap();
    let res = run(&mut t, "admin", ExecuteMsg::CancelRate {}).unwrap();
    assert_eq!(attr(&admin_event(&res), "action"), "cancel_rate");
    assert_err(
        run(&mut t, "admin", ExecuteMsg::CancelRate {}),
        "no rate change",
    );
}

#[test]
fn rate_is_fixed_when_no_change_is_allowed() {
    let mut t = setup_admin(|m| m.max_rate_change_bps = 0);
    assert_err(
        run(
            &mut t,
            "admin",
            ExecuteMsg::ProposeRate {
                units_per_cent: Uint128::new(10_001),
            },
        ),
        "basis points",
    );
}

#[test]
fn the_rate_bound_is_symmetric_and_overflow_safe() {
    let u = Uint128::new;
    assert!(within_bounds_for_test(u(10_000), u(10_500), 500));
    assert!(within_bounds_for_test(u(10_000), u(9_500), 500));
    assert!(!within_bounds_for_test(u(10_000), u(10_501), 500));
    assert!(!within_bounds_for_test(u(10_000), u(9_499), 500));
    assert!(within_bounds_for_test(u(10_000), u(10_000), 0));
    assert!(!within_bounds_for_test(u(10_000), u(0), 9_999));
    // values near u128::MAX do not overflow (done in 256 bits)
    assert!(within_bounds_for_test(Uint128::MAX, Uint128::MAX - u(1), 1));
    assert!(!within_bounds_for_test(u(1), Uint128::MAX, 10_000));
}

// ---- admin handover ----

#[test]
fn admin_handover_is_two_step() {
    let mut t = setup_admin(|_| {});
    assert_err(
        run(
            &mut t,
            "eve",
            ExecuteMsg::ProposeAdmin {
                new_admin: "eve".into(),
            },
        ),
        "only the admin",
    );
    // proposed to a typo: nobody can accept it, and the old admin keeps authority
    let res = run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeAdmin {
            new_admin: "nobdoy".into(),
        },
    )
    .unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "propose_admin");
    assert_eq!(attr(&ev, "new_admin"), "nobdoy");
    assert_eq!(cfg_of(&t).pending_admin, Some(Addr::unchecked("nobdoy")));
    assert_err(
        run(&mut t, "admin", ExecuteMsg::AcceptAdmin {}),
        "proposed admin",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::AcceptAdmin {}),
        "proposed admin",
    );
    run(&mut t, "admin", ExecuteMsg::Pause {}).unwrap();
    assert_eq!(cfg_of(&t).admin, Some(Addr::unchecked("admin")));

    // propose again to the right address (replaces the typo), and that address accepts
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeAdmin {
            new_admin: "newadmin".into(),
        },
    )
    .unwrap();
    assert_err(
        run(&mut t, "nobdoy", ExecuteMsg::AcceptAdmin {}),
        "proposed admin",
    );
    let res = run(&mut t, "newadmin", ExecuteMsg::AcceptAdmin {}).unwrap();
    let ev = admin_event(&res);
    assert_eq!(attr(&ev, "action"), "accept_admin");
    assert_eq!(attr(&ev, "previous_admin"), "admin");
    let c = cfg_of(&t);
    assert_eq!(c.admin, Some(Addr::unchecked("newadmin")));
    assert!(c.pending_admin.is_none());

    // the old admin has lost everything; the new one has it
    assert_err(
        run(&mut t, "admin", ExecuteMsg::Unpause {}),
        "only the admin",
    );
    assert_err(
        run(&mut t, "admin", ExecuteMsg::Pause {}),
        "admin or a pauser",
    );
    run(&mut t, "newadmin", ExecuteMsg::Unpause {}).unwrap();
    // accepting twice is not possible
    assert_err(
        run(&mut t, "newadmin", ExecuteMsg::AcceptAdmin {}),
        "proposed admin",
    );
}

// ---- lookup attribute and config query ----

#[test]
fn pay_adds_a_case_id_attribute_to_the_wasm_event() {
    let mut t = setup();
    let r = req(&t, "case_77", "10");
    let res = pay(&mut t, &r).unwrap();
    let wasm = res
        .events
        .iter()
        .find(|e| e.ty == "wasm")
        .expect("wasm event");
    assert!(wasm
        .attributes
        .iter()
        .any(|a| a.key == "case_id" && a.value == "case_77"));
    // the existing event is unchanged
    assert!(res.events.iter().any(|e| e.ty == "wasm-glassbox_payout"));
}

#[test]
fn config_query_reports_everything() {
    let t = setup_admin(|_| {});
    let c = cfg_of(&t);
    assert_eq!(c.denom, DENOM);
    assert_eq!(c.admin, Some(Addr::unchecked("admin")));
    assert_eq!(c.pausers, vec![Addr::unchecked("pauser")]);
    assert_eq!(c.reserve, Some(Addr::unchecked("reserve")));
    assert_eq!((c.delay_secs, c.sweep_delay_secs), (DAY, SWEEP_DELAY));
    assert_eq!(
        (c.global_cap_cents, c.global_window_secs),
        (Some(GLOBAL_CAP), DAY)
    );
    assert_eq!(c.max_rate_change_bps, 500);
    assert_eq!(c.units_per_cent, Uint128::new(UNITS_PER_CENT));
    assert_eq!(c.rules_pubkey, pk(&t.rules));
    assert!(!c.paused);
    assert!(c.pending_rules_key.is_none() && c.pending_sweep.is_none());
    assert!(
        c.pending_global_cap.is_none() && c.pending_rate.is_none() && c.pending_admin.is_none()
    );
}
