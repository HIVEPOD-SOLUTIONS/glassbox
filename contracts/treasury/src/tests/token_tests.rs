//! A treasury that holds an MRC20 (CW20) token instead of a native coin: deposits arrive through the
//! token's `Send`, payouts and sweeps are token `Transfer`s, and every control that guards a native
//! treasury guards this one the same way. Run against the real stablecoin and delegations contracts.

use super::admin_tests::{key, pk, DAY, GLOBAL_CAP, SWEEP_DELAY};
use super::*;
use cw20::{Cw20Coin, Cw20ExecuteMsg, MinterResponse};
use glassbox_stablecoin as token;

const SYMBOL: &str = "tUSD";

fn token_code() -> Box<dyn Contract<Empty>> {
    Box::new(ContractWrapper::new(
        token::execute,
        token::instantiate,
        token::query,
    ))
}

fn token_msg(symbol: &str) -> token::InstantiateMsg {
    token::InstantiateMsg {
        name: "Glassbox Test Dollar".into(),
        symbol: symbol.into(),
        decimals: 6,
        initial_balances: vec![Cw20Coin {
            address: "donor".into(),
            amount: Uint128::new(1_000_000_000_000),
        }],
        mint: Some(MinterResponse {
            minter: "issuer".into(),
            cap: Some(Uint128::new(u64::MAX as u128)),
        }),
        marketing: None,
    }
}

struct K {
    t: T,
    token: Addr,
}

fn token_bal(k: &K, who: &Addr) -> Uint128 {
    let b: cw20::BalanceResponse =
        k.t.app
            .wrap()
            .query_wasm_smart(
                &k.token,
                &cw20::Cw20QueryMsg::Balance {
                    address: who.to_string(),
                },
            )
            .unwrap();
    b.balance
}

fn deposit_msg(ref_: &str) -> Binary {
    to_json_binary(&ReceiveMsg::Deposit {
        donation_ref: ref_.into(),
        program: "relief".into(),
    })
    .unwrap()
}

/// A treasury over a fresh token, funded with 5_000_000 whole units ($5,000.00 is 500_000 cents of
/// 10_000 units) through the token's Send from "donor".
fn setup_token() -> K {
    let admin = Addr::unchecked("admin");
    let agent = Addr::unchecked("agent");
    let mut app = AppBuilder::new().build(|_, _, _| {});
    app.update_block(|b| b.time = Timestamp::from_seconds(t0()));
    let dcode = app.store_code(delegations());
    let tcode = app.store_code(treasury());
    let kcode = app.store_code(token_code());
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
    let tok = app
        .instantiate_contract(kcode, admin.clone(), &token_msg(SYMBOL), &[], "tusd", None)
        .unwrap();
    let rules = SigningKey::from_bytes(&[7; 32]);
    let tr = app
        .instantiate_contract(
            tcode,
            admin.clone(),
            &InstantiateMsg {
                denom: SYMBOL.into(),
                cw20: Some(tok.to_string()),
                rules_pubkey: pk(&rules),
                delegations: deleg.to_string(),
                units_per_cent: Uint128::new(UNITS_PER_CENT),
                admin: Some("admin".into()),
                reserve: Some("reserve".into()),
                delay_secs: DAY,
                sweep_delay_secs: SWEEP_DELAY,
                global_cap_cents: Some(GLOBAL_CAP),
                global_window_secs: DAY,
                max_rate_change_bps: 500,
                ..Default::default()
            },
            &[],
            "t",
            None,
        )
        .unwrap();
    app.execute_contract(
        Addr::unchecked("donor"),
        tok.clone(),
        &Cw20ExecuteMsg::Send {
            contract: tr.to_string(),
            amount: Uint128::new(500_000_000_000),
            msg: deposit_msg("don_1"),
        },
        &[],
    )
    .unwrap();
    let mut t = T {
        app,
        treasury: tr,
        deleg,
        admin,
        agent,
        recipient: Addr::unchecked("beneficiary"),
        rules,
    };
    register(&mut t, "d1", t0() + 30 * 86_400);
    K { t, token: tok }
}

fn attr(res: &AppResponse, event: &str, key: &str) -> Option<String> {
    res.events
        .iter()
        .filter(|e| e.ty == format!("wasm-{event}"))
        .flat_map(|e| e.attributes.iter())
        .find(|a| a.key == key)
        .map(|a| a.value.clone())
}

#[test]
fn a_token_deposit_is_recorded_with_the_token_and_who_sent_it() {
    let mut k = setup_token();
    let res =
        k.t.app
            .execute_contract(
                Addr::unchecked("donor"),
                k.token.clone(),
                &Cw20ExecuteMsg::Send {
                    contract: k.t.treasury.to_string(),
                    amount: Uint128::new(7_000_000),
                    msg: deposit_msg("don_2"),
                },
                &[],
            )
            .unwrap();
    assert_eq!(
        attr(&res, "glassbox_deposit", "donation_ref").as_deref(),
        Some("don_2")
    );
    assert_eq!(
        attr(&res, "glassbox_deposit", "amount").as_deref(),
        Some("7000000")
    );
    assert_eq!(
        attr(&res, "glassbox_deposit", "denom").as_deref(),
        Some(SYMBOL)
    );
    assert_eq!(
        attr(&res, "glassbox_deposit", "cw20").as_deref(),
        Some(k.token.as_str())
    );
    assert_eq!(
        attr(&res, "glassbox_deposit", "depositor").as_deref(),
        Some("donor")
    );
    let bal: cosmwasm_std::Coin =
        k.t.app
            .wrap()
            .query_wasm_smart(k.t.treasury.clone(), &QueryMsg::Balance {})
            .unwrap();
    assert_eq!(
        (bal.denom.as_str(), bal.amount),
        (SYMBOL, Uint128::new(500_007_000_000))
    );
}

#[test]
fn only_the_treasurys_own_token_may_call_receive_and_a_native_deposit_is_refused() {
    let mut k = setup_token();
    // Anyone can call Receive directly, claiming a deposit that never happened.
    let forged = ExecuteMsg::Receive(Cw20ReceiveMsg {
        sender: "donor".into(),
        amount: Uint128::new(1),
        msg: deposit_msg("forged"),
    });
    let r = k.t.app.execute_contract(
        Addr::unchecked("mallory"),
        k.t.treasury.clone(),
        &forged,
        &[],
    );
    assert_err(r, "only the treasury's token contract");
    // Another token that says it is a deposit is refused too.
    let other = k.t.app.store_code(token_code());
    let other =
        k.t.app
            .instantiate_contract(
                other,
                Addr::unchecked("admin"),
                &token_msg(SYMBOL),
                &[],
                "fake",
                None,
            )
            .unwrap();
    let r = k.t.app.execute_contract(
        Addr::unchecked("donor"),
        other,
        &Cw20ExecuteMsg::Send {
            contract: k.t.treasury.to_string(),
            amount: Uint128::new(1),
            msg: deposit_msg("fake"),
        },
        &[],
    );
    assert_err(r, "only the treasury's token contract");
    // The native Deposit does not work on a token treasury.
    let r = k.t.app.execute_contract(
        Addr::unchecked("donor"),
        k.t.treasury.clone(),
        &ExecuteMsg::Deposit {
            donation_ref: "x".into(),
            program: "relief".into(),
        },
        &[],
    );
    assert_err(r, "deposit with that token's Send");
}

#[test]
fn a_zero_or_garbled_token_deposit_is_refused() {
    let mut k = setup_token();
    let send = |amount: u128, msg: Binary| Cw20ExecuteMsg::Send {
        contract: k.t.treasury.to_string(),
        amount: Uint128::new(amount),
        msg,
    };
    // The token itself refuses a zero Send, so call Receive as the token to reach the treasury's own check.
    let zero = ExecuteMsg::Receive(Cw20ReceiveMsg {
        sender: "donor".into(),
        amount: Uint128::zero(),
        msg: deposit_msg("z"),
    });
    let r =
        k.t.app
            .execute_contract(k.token.clone(), k.t.treasury.clone(), &zero, &[]);
    assert_err(r, "non-zero amount");
    let r = k.t.app.execute_contract(
        Addr::unchecked("donor"),
        k.token.clone(),
        &send(5, Binary::from(b"{\"nope\":{}}".to_vec())),
        &[],
    );
    assert!(r.is_err());
}

#[test]
fn a_payment_transfers_the_token_and_the_event_names_it() {
    let mut k = setup_token();
    let r = req(&k.t, "case_42", "180.5");
    let res = pay(&mut k.t, &r).unwrap();
    assert_eq!(
        token_bal(&k, &k.t.recipient),
        Uint128::new(18_050 * UNITS_PER_CENT)
    );
    assert_eq!(
        attr(&res, "glassbox_payout", "cw20").as_deref(),
        Some(k.token.as_str())
    );
    assert_eq!(
        attr(&res, "glassbox_payout", "denom").as_deref(),
        Some(SYMBOL)
    );
    assert_eq!(paid(&k.t, "case_42").unwrap().amount_cents, 18_050);
    // The same case twice, and a cap, still hold.
    let again = req(&k.t, "case_42", "180.5");
    assert_err(pay(&mut k.t, &again), "already been paid");
    let big = req(&k.t, "case_big", "600");
    assert_err(pay(&mut k.t, &big), "per-transaction cap");
}

#[test]
fn a_payment_the_treasury_cannot_cover_fails_whole_and_the_case_stays_open() {
    let mut k = setup_token();
    // Sweep nearly everything out first so the balance is short.
    let admin = k.t.admin.clone();
    let tr = k.t.treasury.clone();
    let left = 500_000_000_000u128 - 1_000_000;
    k.t.app
        .execute_contract(
            admin.clone(),
            tr.clone(),
            &ExecuteMsg::ProposeSweep {
                amount: Uint128::new(left),
            },
            &[],
        )
        .unwrap();
    k.t.app
        .update_block(|b| b.time = b.time.plus_seconds(SWEEP_DELAY + 1));
    k.t.app
        .execute_contract(
            Addr::unchecked("anyone"),
            tr,
            &ExecuteMsg::ExecuteSweep {},
            &[],
        )
        .unwrap();
    assert_eq!(
        token_bal(&k, &Addr::unchecked("reserve")),
        Uint128::new(left)
    );
    let mut r = req(&k.t, "case_short", "180");
    r.expires = "2026-12-20T11:00:00Z".into();
    let res = pay(&mut k.t, &r);
    assert!(res.is_err(), "the token has too little to transfer");
    assert!(
        paid(&k.t, "case_short").is_none(),
        "a failed transfer must not record the payout"
    );
}

#[test]
fn a_sweep_pays_the_reserve_in_tokens_and_checks_the_token_balance() {
    let mut k = setup_token();
    let admin = k.t.admin.clone();
    let tr = k.t.treasury.clone();
    let too_much = ExecuteMsg::ProposeSweep {
        amount: Uint128::new(500_000_000_001),
    };
    k.t.app
        .execute_contract(admin.clone(), tr.clone(), &too_much, &[])
        .unwrap();
    k.t.app
        .update_block(|b| b.time = b.time.plus_seconds(SWEEP_DELAY + 1));
    let r = k.t.app.execute_contract(
        Addr::unchecked("anyone"),
        tr.clone(),
        &ExecuteMsg::ExecuteSweep {},
        &[],
    );
    assert_err(r, "exceeds");
    k.t.app
        .execute_contract(admin.clone(), tr.clone(), &ExecuteMsg::CancelSweep {}, &[])
        .unwrap();
    k.t.app
        .execute_contract(
            admin,
            tr.clone(),
            &ExecuteMsg::ProposeSweep {
                amount: Uint128::new(2_000_000),
            },
            &[],
        )
        .unwrap();
    k.t.app
        .update_block(|b| b.time = b.time.plus_seconds(SWEEP_DELAY + 1));
    let res =
        k.t.app
            .execute_contract(
                Addr::unchecked("anyone"),
                tr,
                &ExecuteMsg::ExecuteSweep {},
                &[],
            )
            .unwrap();
    assert_eq!(
        token_bal(&k, &Addr::unchecked("reserve")),
        Uint128::new(2_000_000)
    );
    assert_eq!(
        attr(&res, "glassbox_admin", "denom").as_deref(),
        Some(SYMBOL)
    );
}

#[test]
fn a_token_that_is_not_a_token_or_has_another_symbol_is_refused_at_instantiate() {
    let mut app = AppBuilder::new().build(|_, _, _| {});
    let dcode = app.store_code(delegations());
    let tcode = app.store_code(treasury());
    let kcode = app.store_code(token_code());
    let admin = Addr::unchecked("admin");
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
    let tok = app
        .instantiate_contract(kcode, admin.clone(), &token_msg(SYMBOL), &[], "tusd", None)
        .unwrap();
    let make = |app: &mut App, denom: &str, cw20: &str| {
        app.instantiate_contract(
            tcode,
            admin.clone(),
            &InstantiateMsg {
                denom: denom.into(),
                cw20: Some(cw20.into()),
                rules_pubkey: pk(&key(7)),
                delegations: deleg.to_string(),
                units_per_cent: Uint128::new(UNITS_PER_CENT),
                ..Default::default()
            },
            &[],
            "t",
            None,
        )
    };
    let e = make(&mut app, "USDC", tok.as_str()).unwrap_err();
    assert!(
        e.root_cause()
            .to_string()
            .contains("is not the token's symbol"),
        "{e:?}"
    );
    // A delegations contract is a contract but not a token.
    let e = make(&mut app, SYMBOL, deleg.as_str()).unwrap_err();
    assert!(
        e.root_cause()
            .to_string()
            .contains("did not answer TokenInfo"),
        "{e:?}"
    );
    let e = make(&mut app, SYMBOL, "not-a-contract").unwrap_err();
    assert!(
        e.root_cause()
            .to_string()
            .contains("did not answer TokenInfo")
            || e.root_cause().to_string().contains("Invalid"),
        "{e:?}"
    );
}

#[test]
fn a_native_treasury_refuses_receive() {
    let mut t = super::setup();
    let r = t.app.execute_contract(
        Addr::unchecked("tok"),
        t.treasury.clone(),
        &ExecuteMsg::Receive(Cw20ReceiveMsg {
            sender: "donor".into(),
            amount: Uint128::new(1),
            msg: deposit_msg("x"),
        }),
        &[],
    );
    assert_err(r, "takes no token deposits");
}

#[test]
fn config_reports_the_token_and_an_old_config_reads_back_native() {
    let k = setup_token();
    let c: ConfigResponse =
        k.t.app
            .wrap()
            .query_wasm_smart(k.t.treasury.clone(), &QueryMsg::Config {})
            .unwrap();
    assert_eq!(c.cw20, Some(k.token.clone()));
    assert_eq!(c.denom, SYMBOL);
    // A config stored before the field existed has no `cw20` key.
    let old: Config = from_json(
        br#"{"denom":"umec","rules_pubkey":"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=","delegations":"d","units_per_cent":"1"}"#,
    )
    .unwrap();
    assert_eq!(old.cw20, None);
}
