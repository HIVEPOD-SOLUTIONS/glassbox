//! The Go side (`lib/chain`) builds every ExecuteMsg these contracts take. This test loads
//! `lib/testdata/chain-vectors.json` (written by `GLASSBOX_WRITE_VECTORS=1 go test ./ -run
//! TestChainVectors` in `lib/`), instantiates the contracts with the vector's keys and executes the
//! Go-built message bytes verbatim, then checks that corrupting any signed field makes them fail.

use base64::Engine;
use cosmwasm_std::{coin, Addr, Binary, Coin, CosmosMsg, Empty, Timestamp, Uint128, WasmMsg};
use cw_multi_test::{App, AppBuilder, AppResponse, Contract, ContractWrapper, Executor};
use glassbox_anchor as anchor;
use glassbox_delegations as deleg;
use glassbox_treasury as treasury;
use serde_json::Value;

type Mut = Box<dyn Fn(&mut Value)>;

const VECTORS: &str = include_str!("../../../lib/testdata/chain-vectors.json");

fn b64() -> base64::engine::GeneralPurpose {
    base64::engine::general_purpose::STANDARD
}

struct Env {
    app: App,
    v: Value,
    anchor: Addr,
    deleg: Addr,
    treasury: Addr,
    operator: Addr,
    agent: Addr,
    recipient: Addr,
    attacker: Addr,
}

fn s<'a>(v: &'a Value, path: &[&str]) -> &'a str {
    let mut cur = v;
    for p in path {
        cur = &cur[*p];
    }
    cur.as_str().unwrap_or_else(|| panic!("missing {path:?}"))
}

fn addr(v: &Value, name: &str) -> Addr {
    Addr::unchecked(s(v, &["addresses", name]))
}

fn setup() -> Env {
    build(false)
}

/// `with_admin` instantiates the three contracts with the admin configuration in the vectors.
fn build(with_admin: bool) -> Env {
    let v: Value = serde_json::from_str(VECTORS).unwrap();
    let operator = addr(&v, "operator");
    let denom = s(&v, &["config", "denom"]).to_string();
    let mut app = AppBuilder::new().build(|r, _, st| {
        r.bank
            .init_balance(st, &operator, vec![coin(1_000_000_000_000, &denom)])
            .unwrap();
    });
    let t = v["config"]["block_time_unix"].as_u64().unwrap();
    app.update_block(|b| b.time = Timestamp::from_seconds(t));

    let a_code = app.store_code(Box::new(ContractWrapper::new(
        anchor::execute,
        anchor::instantiate,
        anchor::query,
    )) as Box<dyn Contract<Empty>>);
    let d_code = app.store_code(Box::new(ContractWrapper::new(
        deleg::execute,
        deleg::instantiate,
        deleg::query,
    )) as Box<dyn Contract<Empty>>);
    let t_code = app.store_code(Box::new(ContractWrapper::new(
        treasury::execute,
        treasury::instantiate,
        treasury::query,
    )) as Box<dyn Contract<Empty>>);

    let ad = &v["admin"];
    let cfg_u64 = |k: &str| {
        if with_admin {
            ad["config"][k].as_u64().unwrap()
        } else {
            0
        }
    };
    let anchor_admin = with_admin.then(|| s(ad, &["addresses", "admin"]).to_string());
    let anchor_delay = cfg_u64("delay_secs");
    let log_pk = hex_bytes(s(&v, &["keys", "log_pubkey_hex"]));
    let rules_pk = hex_bytes(s(&v, &["keys", "rules_pubkey_hex"]));
    let anchor_addr = app
        .instantiate_contract(
            a_code,
            operator.clone(),
            &anchor::InstantiateMsg {
                operators: vec![operator.to_string()],
                log_pubkey: Binary::from(log_pk),
                admin: anchor_admin,
                delay_secs: anchor_delay,
            },
            &[],
            "anchor",
            None,
        )
        .unwrap();
    let deleg_addr = app
        .instantiate_contract(
            d_code,
            operator.clone(),
            &deleg::InstantiateMsg {
                admins: vec![operator.to_string()],
            },
            &[],
            "deleg",
            None,
        )
        .unwrap();
    let treasury_addr = app
        .instantiate_contract(
            t_code,
            operator.clone(),
            &treasury::InstantiateMsg {
                denom: denom.clone(),
                cw20: None,
                rules_pubkey: Binary::from(rules_pk),
                delegations: deleg_addr.to_string(),
                units_per_cent: Uint128::new(
                    v["config"]["units_per_cent"].as_u64().unwrap() as u128
                ),
                admin: with_admin.then(|| s(ad, &["addresses", "admin"]).to_string()),
                pausers: if with_admin {
                    vec![s(ad, &["addresses", "pauser"]).to_string()]
                } else {
                    vec![]
                },
                reserve: with_admin.then(|| s(ad, &["addresses", "reserve"]).to_string()),
                delay_secs: cfg_u64("delay_secs"),
                sweep_delay_secs: cfg_u64("sweep_delay_secs"),
                global_cap_cents: with_admin.then(|| cfg_u64("global_cap_cents")),
                global_window_secs: cfg_u64("global_window_secs"),
                max_rate_change_bps: cfg_u64("max_rate_change_bps") as u32,
                require_me_id: false,
                min_kyc: None,
            },
            &[],
            "treasury",
            None,
        )
        .unwrap();
    // The Go vectors sign their approvals for this chain id and this treasury address
    // (lib/chain_vectors_test.go: cvChainID, cvTreasury). The contract signs its own into the bytes it
    // checks, so if either differs here every pay would fail with a signature error: say so up front.
    assert_eq!(app.block_info().chain_id, "cosmos-testnet-14002");
    assert_eq!(treasury_addr.as_str(), "contract2");
    app.execute_contract(
        operator.clone(),
        treasury_addr.clone(),
        &treasury::ExecuteMsg::Deposit {
            donation_ref: "don_1".into(),
            program: "relief".into(),
        },
        &[coin(500_000_000_000, &denom)],
    )
    .unwrap();
    Env {
        app,
        anchor: anchor_addr,
        deleg: deleg_addr,
        treasury: treasury_addr,
        agent: addr(&v, "agent"),
        recipient: addr(&v, "recipient"),
        attacker: addr(&v, "attacker"),
        operator,
        v,
    }
}

fn hex_bytes(h: &str) -> Vec<u8> {
    (0..h.len() / 2)
        .map(|i| u8::from_str_radix(&h[2 * i..2 * i + 2], 16).unwrap())
        .collect()
}

/// Executes the message bytes exactly as given (no re-serialisation).
fn raw(
    app: &mut App,
    sender: &Addr,
    contract: &Addr,
    msg: &str,
    funds: Vec<Coin>,
) -> anyhow::Result<AppResponse> {
    app.execute(
        sender.clone(),
        CosmosMsg::Wasm(WasmMsg::Execute {
            contract_addr: contract.to_string(),
            msg: Binary::from(msg.as_bytes().to_vec()),
            funds,
        }),
    )
}

fn mutate(msg: &str, f: impl FnOnce(&mut Value)) -> String {
    let mut v: Value = serde_json::from_str(msg).unwrap();
    f(&mut v);
    serde_json::to_string(&v).unwrap()
}

/// Flips one bit of a base64 field.
fn flip_b64(v: &mut Value, byte: usize) {
    let mut b = b64().decode(v.as_str().unwrap()).unwrap();
    b[byte] ^= 1;
    *v = Value::String(b64().encode(b));
}

fn flip_char(v: &mut Value) {
    let mut s = v.as_str().unwrap().to_string();
    let last = s.pop().unwrap();
    s.push(if last == 'Z' { 'Y' } else { 'Z' });
    *v = Value::String(s);
}

fn register(e: &mut Env) {
    let m = s(&e.v, &["delegation", "register_msg"]).to_string();
    let (op, d) = (e.operator.clone(), e.deleg.clone());
    raw(&mut e.app, &op, &d, &m, vec![]).unwrap();
}

fn pay_msg(e: &Env, i: usize) -> String {
    e.v["pays"][i]["msg"].as_str().unwrap().to_string()
}

fn pay(e: &mut Env, sender: &Addr, msg: &str) -> anyhow::Result<AppResponse> {
    let t = e.treasury.clone();
    raw(&mut e.app, sender, &t, msg, vec![])
}

fn anchor_msg(e: &Env, i: usize) -> String {
    e.v["anchors"][i]["msg"].as_str().unwrap().to_string()
}

fn anchor_run(e: &mut Env, sender: &Addr, msg: &str) -> anyhow::Result<AppResponse> {
    let a = e.anchor.clone();
    raw(&mut e.app, sender, &a, msg, vec![])
}

fn err_text(r: anyhow::Result<AppResponse>) -> String {
    format!(
        "{:#}",
        r.expect_err("expected the contract to reject this message")
    )
}

#[test]
fn go_built_anchor_messages_are_accepted() {
    let mut e = setup();
    let op = e.operator.clone();
    let (m0, m1) = (anchor_msg(&e, 0), anchor_msg(&e, 1));
    let res = anchor_run(&mut e, &op, &m0).unwrap();
    assert!(res.events.iter().any(|ev| ev.ty == "wasm-glassbox_anchor"));
    anchor_run(&mut e, &op, &m1).unwrap();

    let cp = &e.v["anchors"][1]["checkpoint"];
    let latest: anchor::Checkpoint = e
        .app
        .wrap()
        .query_wasm_smart(
            e.anchor.clone(),
            &anchor::QueryMsg::Latest {
                log_id: cp["log_id"].as_str().unwrap().into(),
            },
        )
        .unwrap();
    assert_eq!(latest.size, cp["size"].as_u64().unwrap());
    assert_eq!(latest.root, cp["root"].as_str().unwrap());
    let first: Option<anchor::Checkpoint> = e
        .app
        .wrap()
        .query_wasm_smart(
            e.anchor.clone(),
            &anchor::QueryMsg::At {
                log_id: "glassbox".into(),
                size: e.v["anchors"][0]["checkpoint"]["size"].as_u64().unwrap(),
            },
        )
        .unwrap();
    assert_eq!(
        first.unwrap().root,
        e.v["anchors"][0]["checkpoint"]["root"].as_str().unwrap()
    );

    // Replaying the first (smaller) checkpoint is refused: sizes only grow.
    assert!(anchor_run(&mut e, &op, &m0).is_err());
}

#[test]
fn corrupted_anchor_messages_are_rejected() {
    let cases: Vec<(&str, Mut, &str)> = vec![
        (
            "signature bit",
            Box::new(|v| flip_b64(&mut v["anchor"]["sig"], 5)),
            "signature",
        ),
        (
            "signed_note timestamp",
            Box::new(|v| {
                let n = v["anchor"]["signed_note"]
                    .as_str()
                    .unwrap()
                    .replace("09:59:00Z", "09:59:01Z");
                v["anchor"]["signed_note"] = Value::String(n);
            }),
            "log signature",
        ),
        (
            "size",
            Box::new(|v| v["anchor"]["size"] = Value::from(14)),
            "signed_note",
        ),
        (
            "root (note unchanged)",
            Box::new(|v| {
                let r = v["anchor"]["root"]
                    .as_str()
                    .unwrap()
                    .replacen("44", "45", 1);
                v["anchor"]["root"] = Value::String(r);
            }),
            "signed_note",
        ),
        (
            "log_id",
            Box::new(|v| v["anchor"]["log_id"] = Value::from("other")),
            "signed_note",
        ),
    ];
    for (name, f, want) in cases {
        let mut e = setup();
        let op = e.operator.clone();
        let m = mutate(&anchor_msg(&e, 0), f);
        let msg = err_text(anchor_run(&mut e, &op, &m));
        assert!(msg.contains(want), "{name}: unexpected error {msg}");
    }
    // Not an operator.
    let mut e = setup();
    let attacker = e.attacker.clone();
    let m = anchor_msg(&e, 0);
    assert!(err_text(anchor_run(&mut e, &attacker, &m)).contains("unauthorized"));
}

fn registered() -> Env {
    let mut e = setup();
    register(&mut e);
    e
}

#[test]
fn go_built_register_and_pay_messages_are_accepted() {
    let mut e = registered();
    let d: deleg::Delegation = e
        .app
        .wrap()
        .query_wasm_smart(
            e.deleg.clone(),
            &deleg::QueryMsg::Get { id: "del_1".into() },
        )
        .unwrap();
    assert_eq!(d.agent, e.agent);
    assert_eq!(d.token_hash, s(&e.v, &["delegation", "token_hash"]));
    assert_eq!(d.caps.per_tx_cents, 50000);
    assert!(!d.revoked);
    let t = e.v["config"]["block_time_unix"].as_u64().unwrap();
    assert_eq!(d.expires, Timestamp::from_seconds(t + 30 * 86400));

    let denom = s(&e.v, &["config", "denom"]).to_string();
    let mut paid = 0u128;
    let n = e.v["pays"].as_array().unwrap().len();
    assert!(
        n >= 9,
        "the vector file should carry the small and awkward amounts too"
    );
    assert_eq!(e.v["pays"][0]["expect_cents"].as_u64().unwrap(), 18050);
    assert_eq!(e.v["pays"][1]["expect_cents"].as_u64().unwrap(), 24999);
    for i in 0..n {
        let agent = e.agent.clone();
        let m = pay_msg(&e, i);
        let res = pay(&mut e, &agent, &m).unwrap();
        assert!(res.events.iter().any(|ev| ev.ty == "wasm-glassbox_payout"));
        let case = e.v["pays"][i]["case_id"].as_str().unwrap().to_string();
        let p: Option<treasury::Payout> = e
            .app
            .wrap()
            .query_wasm_smart(
                e.treasury.clone(),
                &treasury::QueryMsg::Payout { case_id: case },
            )
            .unwrap();
        let p = p.expect("payout recorded");
        assert_eq!(
            p.amount_cents,
            e.v["pays"][i]["expect_cents"].as_u64().unwrap()
        );
        assert_eq!(
            p.amount.to_string(),
            e.v["pays"][i]["expect_units"].as_str().unwrap()
        );
        assert_eq!(p.recipient, e.recipient);
        paid += p.amount.u128();
    }
    let want: u128 = (0..n)
        .map(|i| {
            e.v["pays"][i]["expect_units"]
                .as_str()
                .unwrap()
                .parse::<u128>()
                .unwrap()
        })
        .sum();
    assert_eq!(paid, want);
    let bal = e
        .app
        .wrap()
        .query_balance(e.recipient.clone(), denom)
        .unwrap();
    assert_eq!(bal.amount.u128(), paid);

    // The same Go-built Pay cannot be replayed: the case is paid.
    let agent = e.agent.clone();
    // (the smallest one: a replay of a large one would hit the period cap, which is checked first)
    let m = pay_msg(&e, 2);
    assert!(err_text(pay(&mut e, &agent, &m)).contains("already been paid"));
}

#[test]
fn go_built_revoke_blocks_payment() {
    let mut e = registered();
    let (op, d) = (e.operator.clone(), e.deleg.clone());
    raw(
        &mut e.app,
        &op,
        &d,
        s(&e.v, &["delegation", "revoke_msg"]).to_string().as_str(),
        vec![],
    )
    .unwrap();
    let agent = e.agent.clone();
    let m = pay_msg(&e, 0);
    assert!(err_text(pay(&mut e, &agent, &m)).contains("revoked"));
}

#[test]
fn corrupted_pay_messages_are_rejected() {
    let cases: Vec<(&str, Mut, &str)> = vec![
        (
            "approval signature bit",
            Box::new(|v| flip_b64(&mut v["pay"]["approval"]["sig"], 0)),
            "signature",
        ),
        (
            "approval signature last byte",
            Box::new(|v| flip_b64(&mut v["pay"]["approval"]["sig"], 63)),
            "signature",
        ),
        (
            "amount changed everywhere (signature no longer covers it)",
            Box::new(|v| {
                v["pay"]["amount_usd"] = Value::from("180.6");
                v["pay"]["approval"]["amount_usd"] = Value::from("180.6");
            }),
            "signature",
        ),
        (
            "amount changed only in the request",
            Box::new(|v| v["pay"]["amount_usd"] = Value::from("180.6")),
            "amount",
        ),
        (
            "amount lexeme with trailing zero",
            Box::new(|v| {
                v["pay"]["amount_usd"] = Value::from("180.50");
                v["pay"]["approval"]["amount_usd"] = Value::from("180.50");
            }),
            "amount",
        ),
        (
            "salt bit",
            Box::new(|v| flip_b64(&mut v["pay"]["salt"], 0)),
            "recipient",
        ),
        (
            "salt byte",
            Box::new(|v| flip_b64(&mut v["pay"]["salt"], 15)),
            "recipient",
        ),
        (
            "recipient swapped for another valid address",
            Box::new(|v| {
                let other = "cosmwasm1cu6n7ug7wcu5fkjcd9n94pwd3qceqe35zs4tzk";
                v["pay"]["recipient"] = Value::from(other);
            }),
            "recipient",
        ),
        (
            "case_id in request",
            Box::new(|v| v["pay"]["case_id"] = Value::from("case_99")),
            "different case",
        ),
        (
            "approval case_id",
            Box::new(|v| v["pay"]["approval"]["case_id"] = Value::from("case_99")),
            "signature",
        ),
        (
            "commitment",
            Box::new(|v| flip_char(&mut v["pay"]["approval"]["recipient_commitment"])),
            "signature",
        ),
        (
            "decision_leaf",
            Box::new(|v| flip_char(&mut v["pay"]["approval"]["decision_leaf"])),
            "signature",
        ),
        (
            "expires",
            Box::new(|v| flip_char(&mut v["pay"]["approval"]["expires"])),
            "signature",
        ),
        (
            "delegation id",
            Box::new(|v| v["pay"]["delegation_id"] = Value::from("del_2")),
            "not found",
        ),
    ];
    for (name, f, want) in cases {
        let mut e = registered();
        let agent = e.agent.clone();
        let m = mutate(&pay_msg(&e, 0), f);
        let msg = err_text(pay(&mut e, &agent, &m));
        assert!(
            msg.to_lowercase().contains(want),
            "{name}: expected error containing {want:?}, got {msg}"
        );
        // Nothing was paid.
        let p: Option<treasury::Payout> = e
            .app
            .wrap()
            .query_wasm_smart(
                e.treasury.clone(),
                &treasury::QueryMsg::Payout {
                    case_id: "case_42".into(),
                },
            )
            .unwrap();
        assert!(p.is_none(), "{name}: a payout was recorded");
    }
}

#[test]
fn pay_from_anyone_but_the_delegated_agent_is_rejected() {
    let mut e = registered();
    for who in [e.attacker.clone(), e.operator.clone(), e.recipient.clone()] {
        let m = pay_msg(&e, 0);
        assert!(err_text(pay(&mut e, &who, &m)).contains("not the delegated agent"));
    }
}

#[test]
fn pay_with_attached_funds_is_rejected() {
    let mut e = registered();
    let agent = e.agent.clone();
    let t = e.treasury.clone();
    let m = pay_msg(&e, 0);
    let r = raw(&mut e.app, &agent, &t, &m, vec![coin(1, "ucc")]);
    assert!(r.is_err());
}

// ---- admin controls: Go-built messages against the contracts instantiated with the vectors' config ----

fn admin_env() -> Env {
    let mut e = build(true);
    register(&mut e);
    e
}

fn aaddr(e: &Env, name: &str) -> Addr {
    Addr::unchecked(s(&e.v, &["admin", "addresses", name]))
}

fn tmsg(e: &Env, name: &str) -> String {
    s(&e.v, &["admin", "treasury", name]).to_string()
}

fn amsg(e: &Env, name: &str) -> String {
    s(&e.v, &["admin", "anchor", name]).to_string()
}

fn advance(e: &mut Env, secs: u64) {
    e.app.update_block(|b| b.time = b.time.plus_seconds(secs));
}

fn texec(e: &mut Env, who: &Addr, name: &str) -> anyhow::Result<AppResponse> {
    let m = tmsg(e, name);
    pay(e, who, &m)
}

fn rotated_pay(e: &Env) -> String {
    e.v["admin"]["rotated_pay"]["msg"]
        .as_str()
        .unwrap()
        .to_string()
}

fn has_admin_event(r: &AppResponse, action: &str) -> bool {
    r.events.iter().any(|ev| {
        ev.ty == "wasm-glassbox_admin"
            && ev
                .attributes
                .iter()
                .any(|a| a.key == "action" && a.value == action)
    })
}

#[test]
fn go_built_pause_and_unpause() {
    let mut e = admin_env();
    let (pauser, admin, agent) = (aaddr(&e, "pauser"), aaddr(&e, "admin"), e.agent.clone());
    let attacker = e.attacker.clone();
    // the attacker can neither pause nor unpause
    assert!(err_text(texec(&mut e, &attacker, "pause")).contains("admin or a pauser"));
    let r = texec(&mut e, &pauser, "pause").unwrap();
    assert!(has_admin_event(&r, "pause"));
    let m = pay_msg(&e, 0);
    assert!(err_text(pay(&mut e, &agent, &m)).contains("paused"));
    assert!(err_text(texec(&mut e, &pauser, "unpause")).contains("only the admin"));
    assert!(err_text(texec(&mut e, &attacker, "unpause")).contains("only the admin"));
    let r = texec(&mut e, &admin, "unpause").unwrap();
    assert!(has_admin_event(&r, "unpause"));
    pay(&mut e, &agent, &m).unwrap();
}

#[test]
fn go_built_rules_key_rotation() {
    let mut e = admin_env();
    let (admin, agent, attacker) = (aaddr(&e, "admin"), e.agent.clone(), e.attacker.clone());
    assert!(err_text(texec(&mut e, &attacker, "propose_rules_key")).contains("only the admin"));
    let r = texec(&mut e, &admin, "propose_rules_key").unwrap();
    assert!(has_admin_event(&r, "propose_rules_key"));
    // the new key's approval is refused before the rotation, the old key's is accepted
    let rp = rotated_pay(&e);
    assert!(err_text(pay(&mut e, &agent, &rp)).contains("signature"));
    assert!(err_text(texec(&mut e, &attacker, "apply_rules_key")).contains("not effective"));
    let delay = e.v["admin"]["config"]["delay_secs"].as_u64().unwrap();
    advance(&mut e, delay);
    // anyone may apply
    let r = texec(&mut e, &attacker, "apply_rules_key").unwrap();
    assert!(has_admin_event(&r, "apply_rules_key"));
    // the OLD key's approval (and every Go-built Pay from the earlier vectors) is now refused,
    // and the NEW key's is accepted
    let old = pay_msg(&e, 0);
    assert!(err_text(pay(&mut e, &agent, &old)).contains("signature"));
    pay(&mut e, &agent, &rp).unwrap();
    let p: Option<treasury::Payout> = e
        .app
        .wrap()
        .query_wasm_smart(
            e.treasury.clone(),
            &treasury::QueryMsg::Payout {
                case_id: "case_44".into(),
            },
        )
        .unwrap();
    let p = p.expect("rotated payout");
    assert_eq!(p.amount_cents, 10000);
    assert_eq!(p.recipient, e.recipient);
}

#[test]
fn corrupted_rules_key_proposals_do_not_let_the_new_key_pay() {
    // a flipped bit in the proposed key: it is a valid 32-byte value, so it is accepted, but the
    // approval signed by the intended new key then fails
    let mut e = admin_env();
    let (admin, agent, attacker) = (aaddr(&e, "admin"), e.agent.clone(), e.attacker.clone());
    let m = mutate(&tmsg(&e, "propose_rules_key"), |v| {
        flip_b64(&mut v["propose_rules_key"]["pubkey"], 3)
    });
    pay(&mut e, &admin, &m).unwrap();
    let delay = e.v["admin"]["config"]["delay_secs"].as_u64().unwrap();
    advance(&mut e, delay);
    texec(&mut e, &attacker, "apply_rules_key").unwrap();
    let rp = rotated_pay(&e);
    assert!(err_text(pay(&mut e, &agent, &rp)).contains("signature"));

    // truncated key, wrong variant name, an extra field: all refused outright
    let e0 = admin_env();
    for (name, f) in [
        (
            "truncated",
            Box::new(|v: &mut Value| {
                let mut b = b64()
                    .decode(v["propose_rules_key"]["pubkey"].as_str().unwrap())
                    .unwrap();
                b.pop();
                v["propose_rules_key"]["pubkey"] = Value::String(b64().encode(b));
            }) as Mut,
        ),
        (
            "extra field",
            Box::new(|v| v["propose_rules_key"]["extra"] = Value::from(1)),
        ),
        (
            "wrong variant",
            Box::new(|v| {
                let inner = v["propose_rules_key"].take();
                *v = serde_json::json!({ "propose_rules_keys": inner });
            }),
        ),
    ] {
        let mut e = admin_env();
        let admin = aaddr(&e0, "admin");
        let m = mutate(&tmsg(&e, "propose_rules_key"), f);
        assert!(pay(&mut e, &admin, &m).is_err(), "{name} was accepted");
    }
}

#[test]
fn go_built_sweep_pays_only_the_reserve() {
    let mut e = admin_env();
    let (admin, attacker, reserve) = (aaddr(&e, "admin"), e.attacker.clone(), aaddr(&e, "reserve"));
    let denom = s(&e.v, &["config", "denom"]).to_string();
    assert!(err_text(texec(&mut e, &attacker, "propose_sweep")).contains("only the admin"));
    let r = texec(&mut e, &admin, "propose_sweep").unwrap();
    assert!(has_admin_event(&r, "propose_sweep"));
    assert!(err_text(texec(&mut e, &admin, "propose_sweep")).contains("already pending"));
    assert!(err_text(texec(&mut e, &attacker, "execute_sweep")).contains("not effective"));
    let d = e.v["admin"]["config"]["sweep_delay_secs"].as_u64().unwrap();
    advance(&mut e, d);
    texec(&mut e, &attacker, "execute_sweep").unwrap();
    let bal = |e: &Env, a: &Addr| {
        e.app
            .wrap()
            .query_balance(a.clone(), denom.clone())
            .unwrap()
            .amount
            .u128()
    };
    assert_eq!(bal(&e, &reserve), 1_000_000);
    assert_eq!(bal(&e, &attacker), 0);

    // a sweep amount corrupted to exceed the balance is refused at execution
    let mut e = admin_env();
    let m = mutate(&tmsg(&e, "propose_sweep"), |v| {
        v["propose_sweep"]["amount"] = Value::from("999999999999999999")
    });
    pay(&mut e, &admin, &m).unwrap();
    advance(&mut e, d);
    assert!(err_text(texec(&mut e, &attacker, "execute_sweep")).contains("exceeds the balance"));
    // the amount is a JSON string (cosmwasm Uint128); a bare number is refused
    let mut e = admin_env();
    let m = mutate(&tmsg(&e, "propose_sweep"), |v| {
        v["propose_sweep"]["amount"] = Value::from(5)
    });
    assert!(pay(&mut e, &admin, &m).is_err());
}

#[test]
fn go_built_global_cap_and_rate_messages() {
    let mut e = admin_env();
    let (admin, attacker, agent) = (aaddr(&e, "admin"), e.attacker.clone(), e.agent.clone());
    // tightening is immediate
    assert!(err_text(texec(&mut e, &attacker, "set_global_cap")).contains("only the admin"));
    let r = texec(&mut e, &admin, "set_global_cap").unwrap();
    assert!(has_admin_event(&r, "set_global_cap"));
    // propose a larger cap and a longer window, apply after the delay
    texec(&mut e, &admin, "propose_global_cap").unwrap();
    assert!(err_text(texec(&mut e, &attacker, "apply_global_cap")).contains("not effective"));
    texec(&mut e, &admin, "cancel_global_cap").unwrap();
    texec(&mut e, &admin, "propose_global_cap").unwrap();
    // rate: 10_000 -> 10_500 is exactly 5%
    let r = texec(&mut e, &admin, "propose_rate").unwrap();
    assert!(has_admin_event(&r, "propose_rate"));
    texec(&mut e, &admin, "cancel_rate").unwrap();
    texec(&mut e, &admin, "propose_rate").unwrap();
    let delay = e.v["admin"]["config"]["delay_secs"].as_u64().unwrap();
    advance(&mut e, delay);
    texec(&mut e, &attacker, "apply_global_cap").unwrap();
    texec(&mut e, &attacker, "apply_rate").unwrap();
    // a Go-built Pay is now converted at the new rate: but the old approvals have expired
    let m = pay_msg(&e, 0);
    assert!(err_text(pay(&mut e, &agent, &m)).contains("expired"));
    // a corrupted proposal (rate far outside the bound) is refused
    let m = mutate(&tmsg(&e, "propose_rate"), |v| {
        v["propose_rate"]["units_per_cent"] = Value::from("20000")
    });
    assert!(err_text(pay(&mut e, &admin, &m)).contains("basis points"));
}

#[test]
fn go_built_admin_handover_is_two_step() {
    let mut e = admin_env();
    let (admin, new_admin, attacker) = (
        aaddr(&e, "admin"),
        aaddr(&e, "new_admin"),
        e.attacker.clone(),
    );
    assert!(err_text(texec(&mut e, &attacker, "propose_admin")).contains("only the admin"));
    texec(&mut e, &admin, "propose_admin").unwrap();
    assert!(err_text(texec(&mut e, &attacker, "accept_admin")).contains("proposed admin"));
    assert!(err_text(texec(&mut e, &admin, "accept_admin")).contains("proposed admin"));
    let r = texec(&mut e, &new_admin, "accept_admin").unwrap();
    assert!(has_admin_event(&r, "accept_admin"));
    assert!(err_text(texec(&mut e, &admin, "pause")).contains("admin or a pauser"));
    texec(&mut e, &new_admin, "pause").unwrap();
    texec(&mut e, &new_admin, "unpause").unwrap();
}

#[test]
fn go_built_anchor_operator_and_log_key_rotation() {
    let mut e = admin_env();
    let (admin, op, attacker) = (aaddr(&e, "admin"), e.operator.clone(), e.attacker.clone());
    let new_op = aaddr(&e, "new_operator");
    let delay = e.v["admin"]["config"]["delay_secs"].as_u64().unwrap();

    // operators change: admin only
    let m = amsg(&e, "update_operators");
    assert!(err_text(anchor_run(&mut e, &op, &m)).contains("only the admin"));
    assert!(err_text(anchor_run(&mut e, &attacker, &m)).contains("only the admin"));
    let m0 = anchor_msg(&e, 0);
    assert!(err_text(anchor_run(&mut e, &new_op, &m0)).contains("not an operator"));
    let r = anchor_run(&mut e, &admin, &m).unwrap();
    assert!(has_admin_event(&r, "update_operators"));
    anchor_run(&mut e, &new_op, &m0).unwrap();

    // log key rotation: the delay, then the old key's checkpoints are refused
    let p = amsg(&e, "propose_log_key");
    assert!(err_text(anchor_run(&mut e, &op, &p)).contains("only the admin"));
    anchor_run(&mut e, &admin, &p).unwrap();
    let ap = amsg(&e, "apply_log_key");
    assert!(err_text(anchor_run(&mut e, &attacker, &ap)).contains("not effective"));
    advance(&mut e, delay);
    let r = anchor_run(&mut e, &attacker, &ap).unwrap();
    assert!(has_admin_event(&r, "apply_log_key"));
    let old = anchor_msg(&e, 1);
    assert!(err_text(anchor_run(&mut e, &op, &old)).contains("log signature"));
    let rotated = e.v["admin"]["rotated_anchor"]["msg"]
        .as_str()
        .unwrap()
        .to_string();
    // corrupting the new-key signature is refused; the intact message is accepted
    let bad = mutate(&rotated, |v| flip_b64(&mut v["anchor"]["sig"], 1));
    assert!(err_text(anchor_run(&mut e, &op, &bad)).contains("signature"));
    anchor_run(&mut e, &op, &rotated).unwrap();
    // cancel works on a pending change
    let cancel_target = amsg(&e, "propose_log_key");
    assert!(anchor_run(&mut e, &admin, &cancel_target).is_ok());
    let c = amsg(&e, "cancel_log_key");
    assert!(err_text(anchor_run(&mut e, &op, &c)).contains("only the admin"));
    anchor_run(&mut e, &admin, &c).unwrap();
}

#[test]
fn go_built_update_admins_for_delegations() {
    let mut e = admin_env();
    let (op, new_admin, attacker) = (
        e.operator.clone(),
        aaddr(&e, "new_admin"),
        e.attacker.clone(),
    );
    let m = s(&e.v, &["admin", "delegations", "update_admins"]).to_string();
    let d = e.deleg.clone();
    assert!(err_text(raw(&mut e.app, &attacker, &d, &m, vec![])).contains("only a charity admin"));
    // the new admin cannot revoke before being added
    let revoke = s(&e.v, &["delegation", "revoke_msg"]).to_string();
    assert!(
        err_text(raw(&mut e.app, &new_admin, &d, &revoke, vec![])).contains("only a charity admin")
    );
    let r = raw(&mut e.app, &op, &d, &m, vec![]).unwrap();
    assert!(has_admin_event(&r, "update_admins"));
    raw(&mut e.app, &new_admin, &d, &revoke, vec![]).unwrap();
}

// ---- the settings that used to be fixed at instantiate: Go-built messages ----

fn smsg(e: &Env, name: &str) -> String {
    s(&e.v, &["settings", "treasury", name]).to_string()
}

fn sexec(e: &mut Env, who: &Addr, name: &str) -> anyhow::Result<AppResponse> {
    let m = smsg(e, name);
    pay(e, who, &m)
}

fn tconfig(e: &Env) -> treasury::ConfigResponse {
    e.app
        .wrap()
        .query_wasm_smart(e.treasury.clone(), &treasury::QueryMsg::Config {})
        .unwrap()
}

#[test]
fn go_built_pausers_reserve_delays_and_me_id_policy_messages() {
    let mut e = admin_env();
    let (admin, attacker) = (aaddr(&e, "admin"), e.attacker.clone());
    let new_pauser = Addr::unchecked(s(&e.v, &["settings", "addresses", "new_pauser"]));
    let new_reserve = Addr::unchecked(s(&e.v, &["settings", "addresses", "new_reserve"]));
    let delay = e.v["admin"]["config"]["delay_secs"].as_u64().unwrap();
    let sweep_delay = e.v["admin"]["config"]["sweep_delay_secs"].as_u64().unwrap();

    // pausers
    assert!(err_text(sexec(&mut e, &attacker, "update_pausers")).contains("only the admin"));
    let r = sexec(&mut e, &admin, "update_pausers").unwrap();
    assert!(has_admin_event(&r, "update_pausers"));
    assert!(tconfig(&e).pausers.contains(&new_pauser));
    assert!(has_admin_event(
        &texec(&mut e, &new_pauser, "pause").unwrap(),
        "pause"
    ));
    sexec(&mut e, &admin, "update_pausers_remove").unwrap();
    assert!(!tconfig(&e).pausers.contains(&new_pauser));
    assert!(err_text(texec(&mut e, &new_pauser, "pause")).contains("admin or a pauser"));
    texec(&mut e, &admin, "unpause").unwrap();

    // reserve: delayed by the sweep delay, applied by anyone
    let r = sexec(&mut e, &admin, "propose_reserve").unwrap();
    assert!(has_admin_event(&r, "propose_reserve"));
    advance(&mut e, sweep_delay - 1);
    assert!(err_text(sexec(&mut e, &attacker, "apply_reserve")).contains("not effective until"));
    advance(&mut e, 1);
    let r = sexec(&mut e, &attacker, "apply_reserve").unwrap();
    assert!(has_admin_event(&r, "apply_reserve"));
    assert_eq!(tconfig(&e).reserve, Some(new_reserve));
    sexec(&mut e, &admin, "propose_reserve").unwrap();
    assert!(has_admin_event(
        &sexec(&mut e, &admin, "cancel_reserve").unwrap(),
        "cancel_reserve"
    ));

    // delays: shortening waits the current delay_secs, lengthening too
    sexec(&mut e, &admin, "propose_delays_shorter").unwrap();
    advance(&mut e, delay - 1);
    assert!(err_text(sexec(&mut e, &attacker, "apply_delays")).contains("not effective until"));
    advance(&mut e, 1);
    let r = sexec(&mut e, &attacker, "apply_delays").unwrap();
    assert!(has_admin_event(&r, "apply_delays"));
    assert_eq!(tconfig(&e).delay_secs, 3600);
    sexec(&mut e, &admin, "propose_delays_longer").unwrap();
    assert!(has_admin_event(
        &sexec(&mut e, &admin, "cancel_delays").unwrap(),
        "cancel_delays"
    ));
    assert_eq!(tconfig(&e).delay_secs, 3600);

    // ME ID policy
    assert!(!tconfig(&e).require_me_id);
    sexec(&mut e, &admin, "propose_me_id_policy").unwrap();
    advance(&mut e, 3600);
    let r = sexec(&mut e, &attacker, "apply_me_id_policy").unwrap();
    assert!(has_admin_event(&r, "apply_me_id_policy"));
    let c = tconfig(&e);
    assert!(c.require_me_id && c.min_kyc == 2);
    sexec(&mut e, &admin, "propose_me_id_policy_off").unwrap();
    assert!(has_admin_event(
        &sexec(&mut e, &admin, "cancel_me_id_policy").unwrap(),
        "cancel_me_id_policy"
    ));
    assert!(tconfig(&e).require_me_id);
    // the same policy with a region list, written by Go
    assert!(tconfig(&e).allowed_regions.is_empty());
    sexec(&mut e, &admin, "propose_me_id_policy_regions").unwrap();
    advance(&mut e, 3600);
    sexec(&mut e, &attacker, "apply_me_id_policy").unwrap();
    let c = tconfig(&e);
    assert_eq!(
        c.allowed_regions,
        vec!["me_earth".to_string(), "kenya".to_string()]
    );
    assert_eq!(c.min_kyc, 1);
}

#[test]
fn go_built_migrate_msg_is_accepted_by_all_three_contracts() {
    let e = admin_env();
    let msg = s(&e.v, &["settings", "migrate_msg"]).to_string();
    assert_eq!(msg, "{}");
    let parsed: (anchor::MigrateMsg, deleg::MigrateMsg, treasury::MigrateMsg) = (
        serde_json::from_str(&msg).unwrap(),
        serde_json::from_str(&msg).unwrap(),
        serde_json::from_str(&msg).unwrap(),
    );
    let _ = parsed;
}
