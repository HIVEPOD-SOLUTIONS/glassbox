//! Tests for the security-hardening release: pausers can cancel, sweeps are bound to their
//! reserve, instantiate bounds, bucketed spend history, and compatibility with stored state.

use super::admin_tests::*;
use super::*;
use crate::admin::{
    AdminState, PendingSweep, ADMIN, GLOBAL_SPEND, MAX_DELAY_SECS, SPEND_BUCKET_SECS,
};

fn propose_all_cancellable(t: &mut T) -> Vec<ExecuteMsg> {
    run(
        t,
        "admin",
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(5),
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeGlobalCap {
            cap_cents: 9,
            window_secs: 9,
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(10_100),
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 1,
            sweep_delay_secs: 1,
        },
    )
    .unwrap();
    run(
        t,
        "admin",
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 1,
            allowed_regions: vec![],
        },
    )
    .unwrap();
    vec![
        ExecuteMsg::CancelRulesKey {},
        ExecuteMsg::CancelSweep {},
        ExecuteMsg::CancelGlobalCap {},
        ExecuteMsg::CancelRate {},
        ExecuteMsg::CancelReserve {},
        ExecuteMsg::CancelDelays {},
        ExecuteMsg::CancelMeIdPolicy {},
    ]
}

// ---- 1. pausers can cancel ----

#[test]
fn a_pauser_can_cancel_every_pending_change_and_a_stranger_cannot() {
    let mut t = setup_admin(|_| {});
    let cancels = propose_all_cancellable(&mut t);
    for m in &cancels {
        assert_err(run(&mut t, "eve", m.clone()), "admin or a pauser");
    }
    for m in cancels {
        let res = run(&mut t, "pauser", m.clone()).unwrap();
        let ev = admin_event(&res);
        assert_eq!(attr(&ev, "by"), "pauser");
        assert!(attr(&ev, "action").starts_with("cancel_"), "{m:?}");
    }
    let c = cfg_of(&t);
    assert!(c.pending_sweep.is_none() && c.pending_rate.is_none() && c.pending_reserve.is_none());
    assert!(c.pending_rules_key.is_none() && c.pending_global_cap.is_none());
    assert!(c.pending_delays.is_none() && c.pending_me_id_policy.is_none());
}

#[test]
fn a_pauser_can_cancel_a_pending_sweep_and_a_pending_reserve_change() {
    let mut t = setup_admin(|_| {});
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(7),
        },
    )
    .unwrap();
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "thief".into(),
        },
    )
    .unwrap();
    run(&mut t, "pauser", ExecuteMsg::CancelSweep {}).unwrap();
    run(&mut t, "pauser", ExecuteMsg::CancelReserve {}).unwrap();
    advance(&mut t, SWEEP_DELAY);
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "no sweep change",
    );
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ApplyReserve {}),
        "no reserve change",
    );
}

#[test]
fn a_pauser_still_cannot_unpause_propose_or_apply() {
    let mut t = setup_admin(|_| {});
    run(&mut t, "pauser", ExecuteMsg::Pause {}).unwrap();
    assert_err(
        run(&mut t, "pauser", ExecuteMsg::Unpause {}),
        "only the admin",
    );
    for m in [
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1),
        },
        ExecuteMsg::ProposeGlobalCap {
            cap_cents: 1,
            window_secs: 1,
        },
        ExecuteMsg::SetGlobalCap {
            cap_cents: 1,
            window_secs: DAY,
        },
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(10_100),
        },
        ExecuteMsg::ProposeAdmin {
            new_admin: "pauser".into(),
        },
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
        ExecuteMsg::ProposeDelays {
            delay_secs: 1,
            sweep_delay_secs: 1,
        },
        ExecuteMsg::UpdatePausers {
            add: vec!["pauser2".into()],
            remove: vec![],
        },
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 1,
            allowed_regions: vec![],
        },
    ] {
        assert_err(run(&mut t, "pauser", m.clone()), "only the admin");
    }
    // a change proposed by the admin, due, cannot be "applied" by a pauser as admin: Apply is
    // permissionless by design, so this only checks the pauser gains nothing beyond cancelling
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRate {
            units_per_cent: Uint128::new(10_100),
        },
    )
    .unwrap();
    assert_err(
        run(&mut t, "pauser", ExecuteMsg::ApplyRate {}),
        "not effective until",
    );
    assert!(is_paused_q(&t));
}

fn is_paused_q(t: &T) -> bool {
    cfg_of(t).paused
}

// ---- 2. sweep bound to its reserve ----

#[test]
fn a_sweep_proposed_under_one_reserve_never_pays_another() {
    let mut t = setup_admin(|m| {
        m.delay_secs = 0;
        m.sweep_delay_secs = 100;
    });
    let r1 = Addr::unchecked("reserve");
    let r2 = Addr::unchecked("reserve2");
    let amt = Uint128::new(1_000);
    run(&mut t, "admin", ExecuteMsg::ProposeSweep { amount: amt }).unwrap();
    assert_eq!(cfg_of(&t).pending_sweep.unwrap().reserve, Some(r1.clone()));
    // the reserve changes after its own delay, before the sweep is executed
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: r2.to_string(),
        },
    )
    .unwrap();
    advance(&mut t, 100);
    run(&mut t, "eve", ExecuteMsg::ApplyReserve {}).unwrap();
    assert_err(
        run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}),
        "reserve changed",
    );
    assert_eq!(balance(&t, &r1), Uint128::zero());
    assert_eq!(balance(&t, &r2), Uint128::zero());
    // cancel and propose again under the new reserve: it pays r2
    run(&mut t, "admin", ExecuteMsg::CancelSweep {}).unwrap();
    run(&mut t, "admin", ExecuteMsg::ProposeSweep { amount: amt }).unwrap();
    advance(&mut t, 100);
    run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}).unwrap();
    assert_eq!(balance(&t, &r2), amt);
    assert_eq!(balance(&t, &r1), Uint128::zero());
}

#[test]
fn a_sweep_still_pays_when_the_reserve_is_unchanged() {
    let mut t = setup_admin(|_| {});
    run(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(9),
        },
    )
    .unwrap();
    advance(&mut t, SWEEP_DELAY);
    run(&mut t, "eve", ExecuteMsg::ExecuteSweep {}).unwrap();
    assert_eq!(balance(&t, &Addr::unchecked("reserve")), Uint128::new(9));
}

#[test]
fn old_state_without_the_sweep_reserve_field_still_reads_and_pays_the_current_reserve() {
    // a PendingSweep as the deployed code stored it
    let old = r#"{"amount":"500","effective_at":1}"#;
    let p: PendingSweep = serde_json::from_str(old).unwrap();
    assert_eq!(p.reserve, None);
    // and inside a whole AdminState saved by the deployed code (no pending_reserve etc. either)
    let st_json = r#"{"admin":"admin","pausers":[],"reserve":"reserve2","delay_secs":0,
        "sweep_delay_secs":0,"global_cap_cents":null,"global_window_secs":0,
        "max_rate_change_bps":0,"paused":false,"pending_rules_key":null,
        "pending_sweep":{"amount":"500","effective_at":1},"pending_global_cap":null,
        "pending_rate":null,"pending_admin":null}"#;
    let st: AdminState = serde_json::from_str(st_json).unwrap();
    assert_eq!(st.pending_sweep.as_ref().unwrap().reserve, None);

    use cosmwasm_std::testing::{mock_dependencies, mock_env, mock_info};
    let mut deps = mock_dependencies();
    instantiate(
        deps.as_mut(),
        mock_env(),
        mock_info("deployer", &[]),
        InstantiateMsg {
            denom: DENOM.into(),
            rules_pubkey: Binary::from(vec![1u8; 32]),
            delegations: "deleg".into(),
            units_per_cent: Uint128::new(1),
            ..Default::default()
        },
    )
    .unwrap();
    ADMIN.save(deps.as_mut().storage, &st).unwrap();
    let env = mock_env();
    deps.querier
        .update_balance(env.contract.address.clone(), vec![coin(10_000, DENOM)]);
    let res = execute(
        deps.as_mut(),
        env,
        mock_info("eve", &[]),
        ExecuteMsg::ExecuteSweep {},
    )
    .unwrap();
    match &res.messages[0].msg {
        cosmwasm_std::CosmosMsg::Bank(cosmwasm_std::BankMsg::Send { to_address, .. }) => {
            assert_eq!(to_address, "reserve2")
        }
        m => panic!("{m:?}"),
    }
}

// ---- 3. instantiate bounds ----

fn instantiate_fails(f: impl FnOnce(&mut InstantiateMsg), needle: &str) {
    let r = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| setup_admin(f)));
    let e = r.err().expect("instantiate should have been refused");
    let s = e
        .downcast_ref::<String>()
        .cloned()
        .or_else(|| e.downcast_ref::<&str>().map(|s| s.to_string()))
        .unwrap_or_default();
    assert!(s.contains(needle), "{s}");
}

#[test]
fn instantiate_refuses_delays_above_the_maximum_and_rate_bps_above_100_percent() {
    instantiate_fails(
        |m| m.delay_secs = MAX_DELAY_SECS + 1,
        "delay_secs may not exceed",
    );
    instantiate_fails(
        |m| m.sweep_delay_secs = MAX_DELAY_SECS + 1,
        "sweep_delay_secs may not exceed",
    );
    instantiate_fails(|m| m.delay_secs = u64::MAX, "delay_secs may not exceed");
    instantiate_fails(|m| m.max_rate_change_bps = 10_001, "max_rate_change_bps");
    instantiate_fails(|m| m.max_rate_change_bps = u32::MAX, "max_rate_change_bps");
}

#[test]
fn instantiate_still_accepts_valid_and_zero_values() {
    let t = setup_admin(|m| {
        m.delay_secs = MAX_DELAY_SECS;
        m.sweep_delay_secs = MAX_DELAY_SECS;
        m.max_rate_change_bps = 10_000;
    });
    assert_eq!(cfg_of(&t).max_rate_change_bps, 10_000);
    // zero delays and zero bps stay allowed (deliberate testnet option)
    let t = setup_admin(|m| {
        m.delay_secs = 0;
        m.sweep_delay_secs = 0;
        m.max_rate_change_bps = 0;
    });
    assert_eq!(cfg_of(&t).delay_secs, 0);
}

// ---- 4. bucketed spend history ----

fn raw_entries(t: &T, key: &[u8]) -> Vec<(u64, u64)> {
    let raw = t
        .app
        .wrap()
        .query_wasm_raw(t.treasury.clone(), key.to_vec())
        .unwrap()
        .expect("spend history stored");
    serde_json::from_slice(&raw).unwrap()
}

fn global_entries(t: &T) -> Vec<(u64, u64)> {
    raw_entries(t, b"global_spend")
}

fn delegation_entries(t: &T, id: &str) -> Vec<(u64, u64)> {
    // Map<&str, _> key layout: 2-byte length prefix + "spend" namespace, then the key
    let mut k = vec![0u8, 5];
    k.extend_from_slice(b"spend");
    k.extend_from_slice(id.as_bytes());
    raw_entries(t, &k)
}

fn set_time(t: &mut T, secs: u64) {
    t.app
        .update_block(|b| b.time = Timestamp::from_seconds(secs));
}

#[test]
fn many_payments_in_one_hour_keep_one_entry_each_for_global_and_delegation() {
    let mut t = setup_admin(|_| {});
    advance(&mut t, 1_800); // mid-hour: t0 is on the hour
    let bucket = t0() + SPEND_BUCKET_SECS;
    for i in 0..10 {
        pay_on(&mut t, &format!("case_{i}"), "1", "d1").unwrap();
        advance(&mut t, 60);
    }
    assert_eq!(global_entries(&t), vec![(bucket, 1_000)]);
    assert_eq!(delegation_entries(&t, "d1"), vec![(bucket, 1_000)]);
    // another delegation has its own history; the global one keeps merging
    pay_on(&mut t, "case_x", "2", "d2").unwrap();
    assert_eq!(global_entries(&t), vec![(bucket, 1_200)]);
    assert_eq!(delegation_entries(&t, "d2"), vec![(bucket, 200)]);
    // the next hour is a new entry
    advance(&mut t, 3_600);
    pay_on(&mut t, "case_y", "1", "d1").unwrap();
    assert_eq!(global_entries(&t).len(), 2);
    assert_eq!(global_sum_of(&t), 1_300);
}

fn global_sum_of(t: &T) -> u64 {
    global_entries(t).iter().map(|e| e.1).sum()
}

#[test]
fn a_bucketed_entry_is_not_released_before_its_window_ends_and_the_cap_holds_at_the_boundary() {
    let mut t = setup_admin(|m| m.global_cap_cents = Some(1_000)); // $10 per day
    advance(&mut t, 1_800);
    let paid_at = t0() + 1_800;
    pay_on(&mut t, "case_1", "10", "d1").unwrap(); // fills the cap
    assert_err(pay_on(&mut t, "case_2", "0.01", "d1"), "treasury-wide cap");
    // exact-time bookkeeping would release it at paid_at + DAY; the bucket holds it until the
    // next hour boundary after that
    set_time(&mut t, paid_at + DAY);
    assert_err(pay_on(&mut t, "case_2", "0.01", "d1"), "treasury-wide cap");
    set_time(&mut t, t0() + SPEND_BUCKET_SECS + DAY - 1);
    assert_err(pay_on(&mut t, "case_2", "0.01", "d1"), "treasury-wide cap");
    set_time(&mut t, t0() + SPEND_BUCKET_SECS + DAY);
    pay_on(&mut t, "case_2", "10", "d1").unwrap();
}

#[test]
fn an_on_the_hour_payment_ages_out_exactly_when_it_always_did() {
    let mut t = setup_admin(|m| m.global_cap_cents = Some(1_000));
    pay_on(&mut t, "case_1", "10", "d1").unwrap(); // at t0, exactly on the hour
    assert_eq!(global_entries(&t), vec![(t0(), 1_000)]);
    set_time(&mut t, t0() + DAY - 1);
    assert_err(pay_on(&mut t, "case_2", "1", "d1"), "treasury-wide cap");
    set_time(&mut t, t0() + DAY);
    pay_on(&mut t, "case_2", "1", "d1").unwrap();
}

#[test]
fn the_per_delegation_cap_is_enforced_with_buckets() {
    let mut t = setup_admin(|m| m.global_cap_cents = None);
    advance(&mut t, 1_800);
    // PER_PERIOD is $1000 over a day; per tx $500
    pay_on(&mut t, "case_1", "500", "d1").unwrap();
    pay_on(&mut t, "case_2", "500", "d1").unwrap();
    assert_eq!(delegation_entries(&t, "d1").len(), 1);
    assert_err(pay_on(&mut t, "case_3", "0.01", "d1"), "per-period");
    set_time(&mut t, t0() + 1_800 + DAY);
    assert_err(pay_on(&mut t, "case_3", "0.01", "d1"), "per-period");
    set_time(&mut t, t0() + SPEND_BUCKET_SECS + DAY);
    pay_on(&mut t, "case_3", "500", "d1").unwrap();
}

#[test]
fn old_exact_time_entries_still_sum_and_new_spend_appends_after_them() {
    use cosmwasm_std::testing::{mock_dependencies, mock_env};
    let mut deps = mock_dependencies();
    let now = mock_env().block.time.seconds();
    // history as the deployed code wrote it: exact, un-bucketed times (two in the same second)
    let old: Vec<(u64, u64)> = vec![(now - 5_000, 100), (now - 100, 200), (now - 100, 300)];
    GLOBAL_SPEND.save(deps.as_mut().storage, &old).unwrap();
    let st = AdminState {
        global_cap_cents: Some(1_000),
        global_window_secs: DAY,
        ..Default::default()
    };
    crate::admin::check_and_record_global(&mut deps.as_mut(), &st, now, 100).unwrap();
    let e = GLOBAL_SPEND.load(&deps.storage).unwrap();
    assert_eq!(&e[..3], &old[..]);
    assert_eq!(e[3].1, 100);
    assert!(e[3].0 >= now && e[3].0 % SPEND_BUCKET_SECS == 0);
    assert_eq!(crate::admin::global_sum(&e, now, DAY), 700);
    // the old entries count toward the cap: 700 spent, 301 more would exceed 1_000
    let r = crate::admin::check_and_record_global(&mut deps.as_mut(), &st, now, 301);
    assert_eq!(r, Err(ContractError::GlobalCap));
}

#[test]
fn record_spend_rounds_up_merges_and_never_overflows() {
    use crate::admin::record_spend;
    let mut v = vec![];
    record_spend(&mut v, 3_601, 5);
    record_spend(&mut v, 7_200, 6);
    record_spend(&mut v, 7_199, 1);
    assert_eq!(v, vec![(7_200, 12)]);
    record_spend(&mut v, 7_201, 1);
    assert_eq!(v, vec![(7_200, 12), (10_800, 1)]);
    let mut v = vec![(u64::MAX, u64::MAX - 1)];
    record_spend(&mut v, u64::MAX, 10);
    assert_eq!(v, vec![(u64::MAX, u64::MAX)]);
}

// ---- 5. migrate from the deployed version ----

#[test]
fn migrate_accepts_the_version_that_is_deployed() {
    use cosmwasm_std::testing::{mock_dependencies, mock_env};
    let mut deps = mock_dependencies();
    // the testnet instance was instantiated by 0.1.0
    cw2::set_contract_version(deps.as_mut().storage, CONTRACT_NAME, "0.1.0").unwrap();
    migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap();
    let v = cw2::get_contract_version(&deps.storage).unwrap();
    assert_eq!(v.version, CONTRACT_VERSION);
}
