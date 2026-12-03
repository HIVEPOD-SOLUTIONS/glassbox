//! Tests for the settings that used to be fixed at instantiate: the pauser list, the reserve
//! address, the delays themselves and the ME ID policy (src/admin.rs), run against the real
//! delegations contract.

use super::admin_tests::{admin_event, attr, cfg_of, key, pk, run, setup_admin, DAY, SWEEP_DELAY};
use super::*;
use crate::admin::{delays_wait, AdminState, DEFAULT_MIN_KYC, MAX_DELAY_SECS, MAX_PAUSERS};

fn ok(t: &mut T, who: &str, m: ExecuteMsg) -> Vec<(String, String)> {
    admin_event(&run(t, who, m).unwrap_or_else(|e| panic!("{who} failed: {e:#}")))
}

fn refused(t: &mut T, who: &str, m: ExecuteMsg, needle: &str) {
    assert_err(run(t, who, m), needle);
}

fn eff(ev: &[(String, String)]) -> u64 {
    attr(ev, "effective_at").parse().unwrap()
}

fn now(t: &T) -> u64 {
    t.app.block_info().time.seconds()
}

// ---- without an admin none of the new messages does anything ----

#[test]
fn without_an_admin_the_new_settings_are_immutable() {
    let mut t = setup();
    let msgs = vec![
        ExecuteMsg::UpdatePausers {
            add: vec!["eve".into()],
            remove: vec![],
        },
        ExecuteMsg::ProposeReserve {
            address: "eve".into(),
        },
        ExecuteMsg::CancelReserve {},
        ExecuteMsg::ProposeDelays {
            delay_secs: 0,
            sweep_delay_secs: 0,
        },
        ExecuteMsg::CancelDelays {},
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 1,
            allowed_regions: vec![],
        },
        ExecuteMsg::CancelMeIdPolicy {},
    ];
    for who in ["admin", "pauser", "eve"] {
        for m in &msgs {
            assert_err(run(&mut t, who, m.clone()), "unauthorized");
        }
    }
    for m in [
        ExecuteMsg::ApplyReserve {},
        ExecuteMsg::ApplyDelays {},
        ExecuteMsg::ApplyMeIdPolicy {},
    ] {
        assert_err(run(&mut t, "eve", m), "pending");
    }
}

#[test]
fn every_new_message_is_admin_only_where_it_proposes_or_cancels() {
    let mut t = setup_admin(|_| {});
    let msgs = vec![
        ExecuteMsg::UpdatePausers {
            add: vec!["eve".into()],
            remove: vec![],
        },
        ExecuteMsg::ProposeReserve {
            address: "eve".into(),
        },
        ExecuteMsg::CancelReserve {},
        ExecuteMsg::ProposeDelays {
            delay_secs: 1,
            sweep_delay_secs: 1,
        },
        ExecuteMsg::CancelDelays {},
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 1,
            allowed_regions: vec![],
        },
        ExecuteMsg::CancelMeIdPolicy {},
    ];
    // a pauser may pause and cancel (see hardening_tests) but nothing else: it cannot change who
    // the pausers are, or propose anything
    for who in ["pauser", "eve", "agent"] {
        for m in &msgs {
            if who == "pauser" && format!("{m:?}").starts_with("Cancel") {
                continue;
            }
            refused(&mut t, who, m.clone(), "only the admin");
        }
    }
}

// ---- pausers ----

#[test]
fn update_pausers_adds_and_removes_and_takes_effect_at_once() {
    let mut t = setup_admin(|_| {});
    refused(
        &mut t,
        "eve",
        ExecuteMsg::UpdatePausers {
            add: vec!["eve".into()],
            remove: vec![],
        },
        "only the admin",
    );
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec!["pauser2".into(), "pauser3".into(), "pauser2".into()],
            remove: vec![],
        },
    );
    assert_eq!(attr(&ev, "action"), "update_pausers");
    assert_eq!(attr(&ev, "by"), "admin");
    assert_eq!(attr(&ev, "added"), "pauser2,pauser3,pauser2");
    // the duplicate in the request is stored once
    assert_eq!(
        cfg_of(&t).pausers,
        vec![
            Addr::unchecked("pauser"),
            Addr::unchecked("pauser2"),
            Addr::unchecked("pauser3")
        ]
    );
    // the new pauser can pause at once; it cannot unpause
    ok(&mut t, "pauser2", ExecuteMsg::Pause {});
    refused(&mut t, "pauser2", ExecuteMsg::Unpause {}, "only the admin");
    ok(&mut t, "admin", ExecuteMsg::Unpause {});

    // remove one, add another in a single message (removals first)
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec!["pauser4".into()],
            remove: vec!["pauser".into(), "pauser3".into()],
        },
    );
    assert_eq!(attr(&ev, "removed"), "pauser,pauser3");
    assert_eq!(
        cfg_of(&t).pausers,
        vec![Addr::unchecked("pauser2"), Addr::unchecked("pauser4")]
    );
    // a removed pauser can no longer pause
    refused(&mut t, "pauser", ExecuteMsg::Pause {}, "admin or a pauser");
    ok(&mut t, "pauser4", ExecuteMsg::Pause {});
}

#[test]
fn update_pausers_refuses_bad_input_and_changes_nothing() {
    let mut t = setup_admin(|_| {});
    let before = cfg_of(&t).pausers;
    // nothing to do
    refused(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec![],
            remove: vec![],
        },
        "nothing to add",
    );
    // removing someone who is not a pauser fails the whole message (the add is not applied)
    refused(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec!["pauser9".into()],
            remove: vec!["nobody".into()],
        },
        "nobody is not a pauser",
    );
    // an invalid address
    refused(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec!["x".into()],
            remove: vec![],
        },
        "human address too short",
    );
    assert_eq!(cfg_of(&t).pausers, before);
    // the list is bounded
    let many: Vec<String> = (0..MAX_PAUSERS).map(|i| format!("pauser-{i:03}")).collect();
    refused(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: many,
            remove: vec![],
        },
        "at most 32 pausers",
    );
    let fits: Vec<String> = (0..MAX_PAUSERS - 1)
        .map(|i| format!("pauser-{i:03}"))
        .collect();
    ok(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: fits,
            remove: vec![],
        },
    );
    assert_eq!(cfg_of(&t).pausers.len(), MAX_PAUSERS);
}

#[test]
fn removing_every_pauser_is_allowed_and_the_admin_can_still_pause() {
    let mut t = setup_admin(|_| {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::UpdatePausers {
            add: vec![],
            remove: vec!["pauser".into()],
        },
    );
    assert!(cfg_of(&t).pausers.is_empty());
    ok(&mut t, "admin", ExecuteMsg::Pause {});
}

// ---- reserve ----

#[test]
fn reserve_changes_only_after_the_sweep_delay_and_anyone_may_apply() {
    let mut t = setup_admin(|_| {});
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ProposeReserve {
            address: "eve".into(),
        },
        "only the admin",
    );
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "x".into(),
        },
        "human address too short",
    );
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyReserve {},
        "no reserve change is pending",
    );

    let t_prop = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
    );
    assert_eq!(attr(&ev, "action"), "propose_reserve");
    assert_eq!(attr(&ev, "reserve"), "reserve2");
    // the SWEEP delay, not the (shorter) general delay
    assert_eq!(eff(&ev), t_prop + SWEEP_DELAY);
    let c = cfg_of(&t);
    assert_eq!(c.reserve, Some(Addr::unchecked("reserve")));
    assert_eq!(c.pending_reserve.unwrap().address, "reserve2");
    // one proposal at a time
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve3".into(),
        },
        "already pending",
    );

    // not before the delay, by anyone
    advance(&mut t, SWEEP_DELAY - 1);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyReserve {},
        "not effective until",
    );
    advance(&mut t, 1);
    let ev = ok(&mut t, "eve", ExecuteMsg::ApplyReserve {});
    assert_eq!(attr(&ev, "action"), "apply_reserve");
    assert_eq!(attr(&ev, "by"), "eve");
    assert_eq!(attr(&ev, "reserve"), "reserve2");
    let c = cfg_of(&t);
    assert_eq!(c.reserve, Some(Addr::unchecked("reserve2")));
    assert!(c.pending_reserve.is_none());
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyReserve {},
        "no reserve change is pending",
    );
}

#[test]
fn a_sweep_after_the_change_pays_the_new_reserve_only() {
    let mut t = setup_admin(|_| {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
    );
    advance(&mut t, SWEEP_DELAY);
    ok(&mut t, "anyone", ExecuteMsg::ApplyReserve {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1_000),
        },
    );
    advance(&mut t, SWEEP_DELAY);
    ok(&mut t, "anyone", ExecuteMsg::ExecuteSweep {});
    assert_eq!(
        balance(&t, &Addr::unchecked("reserve2")),
        Uint128::new(1_000)
    );
    assert_eq!(balance(&t, &Addr::unchecked("reserve")), Uint128::zero());
}

#[test]
fn a_pending_reserve_change_does_not_redirect_a_sweep_before_it_is_applied() {
    let mut t = setup_admin(|_| {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(7),
        },
    );
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
    );
    // the sweep falls due at the same moment the reserve change does: executing it BEFORE applying
    // the change still pays the old reserve, and the change cannot be applied early
    advance(&mut t, SWEEP_DELAY);
    ok(&mut t, "anyone", ExecuteMsg::ExecuteSweep {});
    assert_eq!(balance(&t, &Addr::unchecked("reserve")), Uint128::new(7));
    assert_eq!(balance(&t, &Addr::unchecked("reserve2")), Uint128::zero());
}

#[test]
fn cancelling_a_reserve_change_keeps_the_old_one() {
    let mut t = setup_admin(|_| {});
    refused(
        &mut t,
        "admin",
        ExecuteMsg::CancelReserve {},
        "no reserve change is pending",
    );
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve2".into(),
        },
    );
    refused(
        &mut t,
        "eve",
        ExecuteMsg::CancelReserve {},
        "only the admin",
    );
    refused(
        &mut t,
        "eve",
        ExecuteMsg::CancelReserve {},
        "only the admin",
    );
    let ev = ok(&mut t, "admin", ExecuteMsg::CancelReserve {});
    assert_eq!(attr(&ev, "action"), "cancel_reserve");
    advance(&mut t, SWEEP_DELAY);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyReserve {},
        "no reserve change is pending",
    );
    assert_eq!(cfg_of(&t).reserve, Some(Addr::unchecked("reserve")));
    // a new proposal is possible again
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve3".into(),
        },
    );
}

#[test]
fn a_reserve_can_be_set_for_the_first_time_after_the_delay() {
    let mut t = setup_admin(|m| m.reserve = None);
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1),
        },
        "no reserve address",
    );
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeReserve {
            address: "reserve".into(),
        },
    );
    advance(&mut t, SWEEP_DELAY);
    ok(&mut t, "anyone", ExecuteMsg::ApplyReserve {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeSweep {
            amount: Uint128::new(1),
        },
    );
}

// ---- delays ----

#[test]
fn how_long_a_delay_change_waits() {
    // (current delay, current sweep delay, new delay, new sweep delay) -> wait
    type Case = ((u64, u64, u64, u64), u64);
    let cases: &[Case] = &[
        ((100, 700, 50, 700), 100), // shorten the general delay: waits the old general delay
        ((100, 700, 100, 70), 700), // shorten the sweep delay: waits the old (longer) sweep delay
        ((100, 700, 10, 70), 700),  // shorten both: waits the longest of the two it shortens
        ((100, 700, 200, 700), 100), // lengthen only: waits the current delay
        ((100, 700, 100, 900), 100), // lengthen the sweep delay only
        ((100, 700, 200, 70), 700), // lengthen one, shorten the other: the shortening decides
        ((100, 700, 100, 700), 100), // no change
        ((0, 0, 5, 5), 0),          // from nothing, lengthening is immediate (nothing to protect)
        ((100, 700, 0, 700), 100),  // shortening to zero still waits the old delay
        ((700, 100, 10, 100), 700), // delay longer than sweep delay
        ((u64::MAX, 5, 1, 5), u64::MAX),
    ];
    for ((cd, cs, nd, ns), want) in cases {
        assert_eq!(
            delays_wait(*cd, *cs, *nd, *ns),
            *want,
            "{cd} {cs} -> {nd} {ns}"
        );
    }
}

#[test]
fn shortening_the_delay_waits_the_current_delay() {
    let mut t = setup_admin(|_| {}); // delay DAY, sweep delay 7 DAY
    let t0 = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 3_600,
            sweep_delay_secs: SWEEP_DELAY,
        },
    );
    assert_eq!(attr(&ev, "action"), "propose_delays");
    assert_eq!(attr(&ev, "delay_secs"), "3600");
    assert_eq!(eff(&ev), t0 + DAY);
    let p = cfg_of(&t).pending_delays.unwrap();
    assert_eq!(
        (p.delay_secs, p.sweep_delay_secs, p.effective_at),
        (3_600, SWEEP_DELAY, t0 + DAY)
    );
    // nothing changes, and the shorter delay is NOT in force, until the old one has elapsed
    advance(&mut t, 3_600);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "not effective until",
    );
    assert_eq!(cfg_of(&t).delay_secs, DAY);
    // a rules-key change proposed now still uses the old delay
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
    );
    assert_eq!(eff(&ev), now(&t) + DAY);
    ok(&mut t, "admin", ExecuteMsg::CancelRulesKey {});
    advance(&mut t, DAY - 3_600 - 1);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "not effective until",
    );
    advance(&mut t, 1);
    let ev = ok(&mut t, "eve", ExecuteMsg::ApplyDelays {});
    assert_eq!(attr(&ev, "action"), "apply_delays");
    let c = cfg_of(&t);
    assert_eq!((c.delay_secs, c.sweep_delay_secs), (3_600, SWEEP_DELAY));
    assert!(c.pending_delays.is_none());
    // from now on the new delay governs
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
    );
    assert_eq!(eff(&ev), now(&t) + 3_600);
}

#[test]
fn shortening_the_sweep_delay_waits_the_longer_sweep_delay() {
    let mut t = setup_admin(|_| {});
    let t0 = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: DAY,
            sweep_delay_secs: DAY,
        },
    );
    assert_eq!(eff(&ev), t0 + SWEEP_DELAY);
    advance(&mut t, SWEEP_DELAY - 1);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "not effective until",
    );
    advance(&mut t, 1);
    ok(&mut t, "eve", ExecuteMsg::ApplyDelays {});
    assert_eq!(cfg_of(&t).sweep_delay_secs, DAY);
}

#[test]
fn lengthening_takes_effect_after_the_current_delay_secs() {
    let mut t = setup_admin(|_| {});
    let t0 = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 3 * DAY,
            sweep_delay_secs: 14 * DAY,
        },
    );
    assert_eq!(eff(&ev), t0 + DAY); // the current delay_secs, not the sweep delay
    advance(&mut t, DAY - 1);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "not effective until",
    );
    advance(&mut t, 1);
    ok(&mut t, "eve", ExecuteMsg::ApplyDelays {});
    let c = cfg_of(&t);
    assert_eq!((c.delay_secs, c.sweep_delay_secs), (3 * DAY, 14 * DAY));
}

#[test]
fn a_shortening_cannot_be_rushed_by_lengthening_first() {
    // lengthen to 10 days (applies after 1 day), then ask to shorten to 1 hour: that proposal
    // now waits the new, longer 10 days
    let mut t = setup_admin(|_| {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 10 * DAY,
            sweep_delay_secs: 10 * DAY,
        },
    );
    advance(&mut t, DAY);
    ok(&mut t, "eve", ExecuteMsg::ApplyDelays {});
    let t1 = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 3_600,
            sweep_delay_secs: 3_600,
        },
    );
    assert_eq!(eff(&ev), t1 + 10 * DAY);
}

#[test]
fn delay_proposals_can_be_cancelled_and_are_bounded() {
    let mut t = setup_admin(|_| {});
    refused(
        &mut t,
        "admin",
        ExecuteMsg::CancelDelays {},
        "no delays change is pending",
    );
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "no delays change is pending",
    );
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: MAX_DELAY_SECS + 1,
            sweep_delay_secs: DAY,
        },
        "may not exceed",
    );
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: DAY,
            sweep_delay_secs: u64::MAX,
        },
        "may not exceed",
    );
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: MAX_DELAY_SECS,
            sweep_delay_secs: MAX_DELAY_SECS,
        },
    );
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 1,
            sweep_delay_secs: 1,
        },
        "already pending",
    );
    refused(&mut t, "eve", ExecuteMsg::CancelDelays {}, "only the admin");
    let ev = ok(&mut t, "admin", ExecuteMsg::CancelDelays {});
    assert_eq!(attr(&ev, "action"), "cancel_delays");
    advance(&mut t, 2 * MAX_DELAY_SECS.min(40 * DAY));
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyDelays {},
        "no delays change is pending",
    );
    let c = cfg_of(&t);
    assert_eq!((c.delay_secs, c.sweep_delay_secs), (DAY, SWEEP_DELAY));
}

#[test]
fn delays_may_be_shortened_to_zero_after_the_wait() {
    let mut t = setup_admin(|_| {});
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeDelays {
            delay_secs: 0,
            sweep_delay_secs: 0,
        },
    );
    advance(&mut t, SWEEP_DELAY);
    ok(&mut t, "eve", ExecuteMsg::ApplyDelays {});
    // with no delay a rules-key change is due the moment it is proposed
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeRulesKey {
            pubkey: pk(&key(9)),
        },
    );
    assert_eq!(eff(&ev), now(&t));
    ok(&mut t, "eve", ExecuteMsg::ApplyRulesKey {});
}

// ---- the ME ID policy (the Pay-time check itself is in me_id_tests) ----

#[test]
fn me_id_policy_defaults_and_instantiate_validation() {
    let t = setup_admin(|_| {});
    let c = cfg_of(&t);
    assert!(!c.require_me_id);
    assert_eq!(c.min_kyc, DEFAULT_MIN_KYC);
    assert_eq!(DEFAULT_MIN_KYC, 1);
    // explicit values are kept, including 0 and 5
    for k in [0u8, 1, 5] {
        let t = setup_admin(|m| {
            m.require_me_id = true;
            m.min_kyc = Some(k)
        });
        let c = cfg_of(&t);
        assert!(c.require_me_id);
        assert_eq!(c.min_kyc, k);
    }
    // above KYC_LEVEL_FIVE is refused
    let r = std::panic::catch_unwind(|| {
        setup_admin(|m| m.min_kyc = Some(6));
    });
    assert!(r.is_err());
}

#[test]
fn me_id_policy_changes_after_the_standard_delay() {
    let mut t = setup_admin(|_| {});
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 2,
            allowed_regions: vec![],
        },
        "only the admin",
    );
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 6,
            allowed_regions: vec![],
        },
        "min_kyc must be 0 to 5",
    );
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyMeIdPolicy {},
        "no ME ID policy change is pending",
    );
    let t0 = now(&t);
    let ev = ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeMeIdPolicy {
            require: true,
            min_kyc: 2,
            allowed_regions: vec![],
        },
    );
    assert_eq!(attr(&ev, "action"), "propose_me_id_policy");
    assert_eq!(attr(&ev, "require"), "true");
    assert_eq!(attr(&ev, "min_kyc"), "2");
    assert_eq!(eff(&ev), t0 + DAY);
    refused(
        &mut t,
        "admin",
        ExecuteMsg::ProposeMeIdPolicy {
            require: false,
            min_kyc: 0,
            allowed_regions: vec![],
        },
        "already pending",
    );
    let p = cfg_of(&t).pending_me_id_policy.unwrap();
    assert_eq!((p.require, p.min_kyc), (true, 2));
    advance(&mut t, DAY - 1);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyMeIdPolicy {},
        "not effective until",
    );
    assert!(!cfg_of(&t).require_me_id);
    advance(&mut t, 1);
    let ev = ok(&mut t, "eve", ExecuteMsg::ApplyMeIdPolicy {});
    assert_eq!(attr(&ev, "action"), "apply_me_id_policy");
    let c = cfg_of(&t);
    assert!(c.require_me_id && c.min_kyc == 2 && c.pending_me_id_policy.is_none());

    // switching it off is delayed too
    ok(
        &mut t,
        "admin",
        ExecuteMsg::ProposeMeIdPolicy {
            require: false,
            min_kyc: 2,
            allowed_regions: vec![],
        },
    );
    assert!(cfg_of(&t).require_me_id);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::CancelMeIdPolicy {},
        "only the admin",
    );
    let ev = ok(&mut t, "admin", ExecuteMsg::CancelMeIdPolicy {});
    assert_eq!(attr(&ev, "action"), "cancel_me_id_policy");
    refused(
        &mut t,
        "admin",
        ExecuteMsg::CancelMeIdPolicy {},
        "no ME ID policy change is pending",
    );
    advance(&mut t, DAY);
    refused(
        &mut t,
        "eve",
        ExecuteMsg::ApplyMeIdPolicy {},
        "no ME ID policy change is pending",
    );
    assert!(cfg_of(&t).require_me_id);
}

// ---- stored state from before these fields existed ----

#[test]
fn admin_state_saved_before_the_new_fields_reads_as_off() {
    let old = r#"{"admin":"admin","pausers":["p"],"reserve":null,"delay_secs":5,"sweep_delay_secs":6,
        "global_cap_cents":null,"global_window_secs":0,"max_rate_change_bps":0,"paused":false,
        "pending_rules_key":null,"pending_sweep":null,"pending_global_cap":null,"pending_rate":null,
        "pending_admin":null}"#;
    let st: AdminState = serde_json::from_str(old).unwrap();
    assert!(!st.require_me_id);
    assert_eq!(st.min_kyc, DEFAULT_MIN_KYC);
    assert!(
        st.pending_reserve.is_none()
            && st.pending_delays.is_none()
            && st.pending_me_id_policy.is_none()
    );
    assert_eq!(AdminState::default().min_kyc, DEFAULT_MIN_KYC);
    // and the state of an instance with no admin state at all is the default
    assert_eq!(AdminState::default().admin, None);
}

/// State written by the contract before regions existed (the stored admin state and a pending ME ID
/// policy proposed under it) must still load after `migrate`, as "any region".
#[test]
fn state_saved_before_regions_loads_as_any_region() {
    let old = r#"{"admin":"admin","pausers":[],"reserve":null,"delay_secs":600,"sweep_delay_secs":1800,
        "global_cap_cents":null,"global_window_secs":0,"max_rate_change_bps":0,"paused":false,
        "pending_rules_key":null,"pending_sweep":null,"pending_global_cap":null,"pending_rate":null,
        "pending_admin":null,"require_me_id":true,"min_kyc":1,"pending_reserve":null,"pending_delays":null,
        "pending_me_id_policy":{"require":true,"min_kyc":2,"effective_at":99}}"#;
    let st: AdminState = serde_json::from_str(old).unwrap();
    assert!(st.allowed_regions.is_empty());
    let p = st.pending_me_id_policy.unwrap();
    assert!(p.allowed_regions.is_empty() && p.min_kyc == 2);
}
