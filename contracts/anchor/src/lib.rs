//! glassbox-anchor: the on-chain record of the transparency log's head. Operators relay signed log
//! checkpoints; the contract checks the log's own ed25519 signature, so even a compromised operator
//! cannot anchor a root the log's key never signed.

// CosmWasm forbids floating point (the VM rejects any float opcode); fail the lint early.
#![deny(clippy::float_arithmetic)]

use cosmwasm_schema::{cw_serde, QueryResponses};
#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{
    to_json_binary, Addr, Binary, Deps, DepsMut, Env, Event, MessageInfo, Response, StdError,
    StdResult, Timestamp,
};
use cw_storage_plus::{Item, Map};

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Std(#[from] StdError),
    #[error(transparent)]
    Migrate(#[from] glassbox_common::MigrateError),
    #[error("unauthorized: sender is not an operator")]
    Unauthorized,
    #[error("size {size} must be greater than the last anchored size {last}")]
    SizeNotIncreasing { size: u64, last: u64 },
    #[error("invalid root: expected sha256:<64 lowercase hex>")]
    InvalidRoot,
    #[error("invalid log_id")]
    InvalidLogId,
    #[error("signed_note does not match log_id, size and root")]
    NoteMismatch,
    #[error("log signature is not valid for the configured log key")]
    BadLogSignature,
    #[error("invalid config: {0}")]
    InvalidConfig(String),
    #[error("unauthorized: only the admin may do this")]
    NotAdmin,
    #[error("a log key change is already pending: cancel it first")]
    PendingExists,
    #[error("no log key change is pending")]
    NothingPending,
    #[error("not effective until {effective_at} (block time is {now})")]
    NotYetEffective { effective_at: u64, now: u64 },
    #[error("{0} is not an operator")]
    NotAnOperator(String),
    #[error("unauthorized: only the proposed new admin may accept")]
    NotPendingAdmin,
}

#[cw_serde]
pub struct Config {
    pub operators: Vec<Addr>,
    /// Raw 32-byte ed25519 public key of the transparency log.
    pub log_pubkey: Binary,
}

#[cw_serde]
pub struct Checkpoint {
    pub size: u64,
    pub root: String,
    pub height: u64,
    pub time: Timestamp,
}

/// Optional authority over the operator list and the log key. With no `admin` the contract is
/// immutable, as it was before these controls existed.
#[cw_serde]
#[derive(Default)]
pub struct AdminState {
    pub admin: Option<Addr>,
    /// Set by ProposeAdmin; that address must then send AcceptAdmin. Absent on an instance made before admin handover existed.
    #[serde(default)]
    pub pending_admin: Option<Addr>,
    /// Seconds between ProposeLogKey and ApplyLogKey.
    pub delay_secs: u64,
    pub pending_log_key: Option<PendingLogKey>,
}

#[cw_serde]
pub struct PendingLogKey {
    pub pubkey: Binary,
    pub effective_at: u64,
}

#[cw_serde]
pub struct ConfigResponse {
    pub operators: Vec<Addr>,
    pub log_pubkey: Binary,
    pub admin: Option<Addr>,
    pub delay_secs: u64,
    pub pending_log_key: Option<PendingLogKey>,
    #[serde(default)]
    pub pending_admin: Option<Addr>,
}

#[cw_serde]
#[derive(Default)]
pub struct InstantiateMsg {
    pub operators: Vec<String>,
    pub log_pubkey: Binary,
    /// May update operators and rotate the log key. A multisig contract address works.
    #[serde(default)]
    pub admin: Option<String>,
    #[serde(default)]
    pub delay_secs: u64,
}

#[cw_serde]
pub enum ExecuteMsg {
    Anchor {
        log_id: String,
        size: u64,
        /// `sha256:<64 lowercase hex>`
        root: String,
        signed_note: String,
        /// Raw 64-byte ed25519 signature over the bytes of `signed_note`.
        sig: Binary,
    },
    /// Admin only, immediate: operators can only relay checkpoints the log key signed.
    UpdateOperators {
        add: Vec<String>,
        remove: Vec<String>,
    },
    ProposeLogKey {
        pubkey: Binary,
    },
    /// Anyone, once the delay has passed.
    ApplyLogKey {},
    CancelLogKey {},
    /// Admin only: name the address that will take over the admin role. Nothing changes until it sends AcceptAdmin, so a wrong address
    /// can never accept and the current admin keeps every power; proposing again replaces an unaccepted proposal.
    ProposeAdmin {
        new_admin: String,
    },
    /// Sent by the proposed address (normally a new multisig contract, through one of its proposals).
    AcceptAdmin {},
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(ConfigResponse)]
    Config {},
    #[returns(Checkpoint)]
    Latest { log_id: String },
    #[returns(Option<Checkpoint>)]
    At { log_id: String, size: u64 },
}

const CONFIG: Item<Config> = Item::new("config");
/// Absent on an instance created before admin controls existed; that reads as "no admin".
const ADMIN: Item<AdminState> = Item::new("admin_state");
const LATEST: Map<&str, Checkpoint> = Map::new("latest");
const HISTORY: Map<(&str, u64), Checkpoint> = Map::new("history");

pub fn valid_root(s: &str) -> bool {
    match s.strip_prefix("sha256:") {
        Some(h) => {
            h.len() == 64
                && h.bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        }
        None => false,
    }
}

/// The note must be `glassbox-log/{log_id}\n{size}\n{root}\n{ts}\n` for some non-empty ts.
pub fn note_matches(note: &str, log_id: &str, size: u64, root: &str) -> bool {
    let prefix = format!("glassbox-log/{log_id}\n{size}\n{root}\n");
    match note.strip_prefix(&prefix) {
        Some(rest) => match rest.strip_suffix('\n') {
            Some(ts) => !ts.is_empty() && !ts.contains('\n'),
            None => false,
        },
        None => false,
    }
}

/// Recorded with cw2 at instantiate and checked by `migrate`.
pub const CONTRACT_NAME: &str = env!("CARGO_PKG_NAME");
pub const CONTRACT_VERSION: &str = env!("CARGO_PKG_VERSION");

/// Carries nothing yet: there is no state change between versions so far. A future version adds
/// fields here (or branches on the stored version) when it needs to change stored data.
#[cw_serde]
pub struct MigrateMsg {}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    deps: DepsMut,
    _env: Env,
    _info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
    glassbox_common::set_version(deps.storage, CONTRACT_NAME, CONTRACT_VERSION)?;
    if msg.operators.is_empty() {
        return Err(ContractError::InvalidConfig("no operators".into()));
    }
    if msg.log_pubkey.len() != 32 {
        return Err(ContractError::InvalidConfig(
            "log_pubkey must be 32 bytes".into(),
        ));
    }
    let operators = msg
        .operators
        .iter()
        .map(|a| deps.api.addr_validate(a))
        .collect::<StdResult<Vec<_>>>()?;
    let admin = msg.admin.map(|a| deps.api.addr_validate(&a)).transpose()?;
    ADMIN.save(
        deps.storage,
        &AdminState {
            admin,
            pending_admin: None,
            delay_secs: msg.delay_secs,
            pending_log_key: None,
        },
    )?;
    CONFIG.save(
        deps.storage,
        &Config {
            operators,
            log_pubkey: msg.log_pubkey,
        },
    )?;
    Ok(Response::new().add_attribute("action", "instantiate"))
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn execute(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: ExecuteMsg,
) -> Result<Response, ContractError> {
    let (log_id, size, root, signed_note, sig) = match msg {
        ExecuteMsg::Anchor {
            log_id,
            size,
            root,
            signed_note,
            sig,
        } => (log_id, size, root, signed_note, sig),
        admin_msg => return admin_execute(deps, env, info, admin_msg),
    };
    let cfg = CONFIG.load(deps.storage)?;
    if !cfg.operators.contains(&info.sender) {
        return Err(ContractError::Unauthorized);
    }
    if log_id.is_empty() || log_id.contains('\n') {
        return Err(ContractError::InvalidLogId);
    }
    if !valid_root(&root) {
        return Err(ContractError::InvalidRoot);
    }
    if let Some(last) = LATEST.may_load(deps.storage, &log_id)? {
        if size <= last.size {
            return Err(ContractError::SizeNotIncreasing {
                size,
                last: last.size,
            });
        }
    } else if size == 0 {
        return Err(ContractError::SizeNotIncreasing { size, last: 0 });
    }
    if !note_matches(&signed_note, &log_id, size, &root) {
        return Err(ContractError::NoteMismatch);
    }
    let ok = deps
        .api
        .ed25519_verify(signed_note.as_bytes(), &sig, &cfg.log_pubkey)
        .map_err(|e| StdError::generic_err(format!("signature check failed: {e}")))?;
    if !ok {
        return Err(ContractError::BadLogSignature);
    }
    let cp = Checkpoint {
        size,
        root: root.clone(),
        height: env.block.height,
        time: env.block.time,
    };
    LATEST.save(deps.storage, &log_id, &cp)?;
    HISTORY.save(deps.storage, (&log_id, size), &cp)?;
    Ok(Response::new().add_event(
        Event::new("glassbox_anchor")
            .add_attribute("log_id", log_id)
            .add_attribute("size", size.to_string())
            .add_attribute("root", root),
    ))
}

fn admin_event(action: &str, by: &Addr) -> Event {
    Event::new("glassbox_admin")
        .add_attribute("contract", "anchor")
        .add_attribute("action", action)
        .add_attribute("by", by.as_str())
}

fn admin_execute(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: ExecuteMsg,
) -> Result<Response, ContractError> {
    let mut st = ADMIN.may_load(deps.storage)?.unwrap_or_default();
    let now = env.block.time.seconds();
    let is_admin = st.admin.as_ref() == Some(&info.sender);
    let ev = match msg {
        ExecuteMsg::UpdateOperators { add, remove } => {
            if !is_admin {
                return Err(ContractError::NotAdmin);
            }
            let mut cfg = CONFIG.load(deps.storage)?;
            for r in &remove {
                let a = deps.api.addr_validate(r)?;
                if !cfg.operators.contains(&a) {
                    return Err(ContractError::NotAnOperator(r.clone()));
                }
                cfg.operators.retain(|o| *o != a);
            }
            for a in &add {
                let a = deps.api.addr_validate(a)?;
                if !cfg.operators.contains(&a) {
                    cfg.operators.push(a);
                }
            }
            if cfg.operators.is_empty() {
                return Err(ContractError::InvalidConfig("no operators".into()));
            }
            CONFIG.save(deps.storage, &cfg)?;
            // CosmWasm refuses empty attribute values, so an empty list is left out.
            let mut ev = admin_event("update_operators", &info.sender);
            if !add.is_empty() {
                ev = ev.add_attribute("added", add.join(","));
            }
            if !remove.is_empty() {
                ev = ev.add_attribute("removed", remove.join(","));
            }
            ev
        }
        ExecuteMsg::ProposeLogKey { pubkey } => {
            if !is_admin {
                return Err(ContractError::NotAdmin);
            }
            if pubkey.len() != 32 {
                return Err(ContractError::InvalidConfig(
                    "log_pubkey must be 32 bytes".into(),
                ));
            }
            if st.pending_log_key.is_some() {
                return Err(ContractError::PendingExists);
            }
            let at = now.saturating_add(st.delay_secs);
            let ev = admin_event("propose_log_key", &info.sender)
                .add_attribute("pubkey", pubkey.to_base64())
                .add_attribute("effective_at", at.to_string());
            st.pending_log_key = Some(PendingLogKey {
                pubkey,
                effective_at: at,
            });
            ADMIN.save(deps.storage, &st)?;
            ev
        }
        ExecuteMsg::CancelLogKey {} => {
            if !is_admin {
                return Err(ContractError::NotAdmin);
            }
            if st.pending_log_key.take().is_none() {
                return Err(ContractError::NothingPending);
            }
            ADMIN.save(deps.storage, &st)?;
            admin_event("cancel_log_key", &info.sender)
        }
        ExecuteMsg::ApplyLogKey {} => {
            let p = st
                .pending_log_key
                .take()
                .ok_or(ContractError::NothingPending)?;
            if now < p.effective_at {
                return Err(ContractError::NotYetEffective {
                    effective_at: p.effective_at,
                    now,
                });
            }
            let mut cfg = CONFIG.load(deps.storage)?;
            cfg.log_pubkey = p.pubkey.clone();
            CONFIG.save(deps.storage, &cfg)?;
            ADMIN.save(deps.storage, &st)?;
            admin_event("apply_log_key", &info.sender).add_attribute("pubkey", p.pubkey.to_base64())
        }
        ExecuteMsg::ProposeAdmin { new_admin } => {
            if !is_admin {
                return Err(ContractError::NotAdmin);
            }
            let a = deps.api.addr_validate(&new_admin)?;
            st.pending_admin = Some(a.clone());
            ADMIN.save(deps.storage, &st)?;
            admin_event("propose_admin", &info.sender).add_attribute("new_admin", a.as_str())
        }
        ExecuteMsg::AcceptAdmin {} => {
            match &st.pending_admin {
                Some(p) if *p == info.sender => {}
                _ => return Err(ContractError::NotPendingAdmin),
            }
            let old = st.admin.take();
            st.admin = Some(info.sender.clone());
            st.pending_admin = None;
            ADMIN.save(deps.storage, &st)?;
            admin_event("accept_admin", &info.sender).add_attribute(
                "previous_admin",
                old.map_or_else(|| "none".to_string(), |a| a.to_string()),
            )
        }
        ExecuteMsg::Anchor { .. } => {
            return Err(ContractError::InvalidConfig("not an admin message".into()))
        }
    };
    Ok(Response::new().add_event(ev))
}

/// Admin-of-the-code (the CosmWasm migrate admin set at instantiate) upgrades the contract to a
/// new code id. Refuses another contract's state and any downgrade; changes no data yet.
#[cfg_attr(not(feature = "library"), entry_point)]
pub fn migrate(deps: DepsMut, _env: Env, _msg: MigrateMsg) -> Result<Response, ContractError> {
    let from = cw2::get_contract_version(deps.storage).ok();
    glassbox_common::check_migration(deps.storage, CONTRACT_NAME, CONTRACT_VERSION)?;
    Ok(Response::new()
        .add_attribute("action", "migrate")
        .add_attribute("from_version", from.map_or_else(String::new, |v| v.version))
        .add_attribute("to_version", CONTRACT_VERSION))
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, _env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
        QueryMsg::Config {} => {
            let cfg = CONFIG.load(deps.storage)?;
            let st = ADMIN.may_load(deps.storage)?.unwrap_or_default();
            to_json_binary(&ConfigResponse {
                operators: cfg.operators,
                log_pubkey: cfg.log_pubkey,
                admin: st.admin,
                delay_secs: st.delay_secs,
                pending_log_key: st.pending_log_key,
                pending_admin: st.pending_admin,
            })
        }
        QueryMsg::Latest { log_id } => {
            let cp = LATEST
                .may_load(deps.storage, &log_id)?
                .ok_or_else(|| StdError::not_found(format!("log {log_id}")))?;
            to_json_binary(&cp)
        }
        QueryMsg::At { log_id, size } => {
            to_json_binary(&HISTORY.may_load(deps.storage, (&log_id, size))?)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use base64::Engine;
    use cosmwasm_std::Empty;
    use cw_multi_test::{App, Contract, ContractWrapper, Executor};
    use ed25519_dalek::{Signer, SigningKey};

    const ROOT: &str = "sha256:7c077471463b979d44d67a7841e0647cca2852867c1e16e01bd379bbe5f33079";

    fn contract() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(execute, instantiate, query))
    }

    fn key(seed: u8) -> SigningKey {
        SigningKey::from_bytes(&[seed; 32])
    }

    struct T {
        app: App,
        addr: Addr,
        op: Addr,
        other: Addr,
        log: SigningKey,
    }

    fn setup() -> T {
        let mut app = App::default();
        let op = Addr::unchecked("operator");
        let other = Addr::unchecked("other");
        let log = key(1);
        let id = app.store_code(contract());
        let addr = app
            .instantiate_contract(
                id,
                op.clone(),
                &InstantiateMsg {
                    operators: vec![op.to_string()],
                    log_pubkey: Binary::from(log.verifying_key().to_bytes().to_vec()),
                    ..Default::default()
                },
                &[],
                "a",
                None,
            )
            .unwrap();
        T {
            app,
            addr,
            op,
            other,
            log,
        }
    }

    fn note(log_id: &str, size: u64, root: &str, ts: &str) -> String {
        format!("glassbox-log/{log_id}\n{size}\n{root}\n{ts}\n")
    }

    fn msg(t: &T, log_id: &str, size: u64, root: &str, n: &str) -> ExecuteMsg {
        ExecuteMsg::Anchor {
            log_id: log_id.into(),
            size,
            root: root.into(),
            signed_note: n.into(),
            sig: Binary::from(t.log.sign(n.as_bytes()).to_bytes().to_vec()),
        }
    }

    fn run(t: &mut T, sender: &Addr, m: &ExecuteMsg) -> anyhow::Result<cw_multi_test::AppResponse> {
        t.app
            .execute_contract(sender.clone(), t.addr.clone(), m, &[])
    }

    fn good(t: &mut T, size: u64) -> anyhow::Result<cw_multi_test::AppResponse> {
        let n = note("glassbox", size, ROOT, "2026-12-01T01:00:00Z");
        let m = msg(t, "glassbox", size, ROOT, &n);
        let op = t.op.clone();
        run(t, &op, &m)
    }

    #[test]
    fn anchors_and_queries() {
        let mut t = setup();
        let res = good(&mut t, 13).unwrap();
        let ev = res
            .events
            .iter()
            .find(|e| e.ty == "wasm-glassbox_anchor")
            .expect("custom event");
        let attr = |k: &str| {
            ev.attributes
                .iter()
                .find(|a| a.key == k)
                .unwrap()
                .value
                .clone()
        };
        assert_eq!(attr("log_id"), "glassbox");
        assert_eq!(attr("size"), "13");
        assert_eq!(attr("root"), ROOT);
        let latest: Checkpoint = t
            .app
            .wrap()
            .query_wasm_smart(
                t.addr.clone(),
                &QueryMsg::Latest {
                    log_id: "glassbox".into(),
                },
            )
            .unwrap();
        assert_eq!(latest.size, 13);
        assert_eq!(latest.root, ROOT);
        let at: Option<Checkpoint> = t
            .app
            .wrap()
            .query_wasm_smart(
                t.addr.clone(),
                &QueryMsg::At {
                    log_id: "glassbox".into(),
                    size: 13,
                },
            )
            .unwrap();
        assert_eq!(at.unwrap().root, ROOT);
        let none: Option<Checkpoint> = t
            .app
            .wrap()
            .query_wasm_smart(
                t.addr.clone(),
                &QueryMsg::At {
                    log_id: "glassbox".into(),
                    size: 5,
                },
            )
            .unwrap();
        assert!(none.is_none());
    }

    #[test]
    fn non_operator_rejected() {
        let mut t = setup();
        let n = note("glassbox", 13, ROOT, "t");
        let m = msg(&t, "glassbox", 13, ROOT, &n);
        let other = t.other.clone();
        let e = run(&mut t, &other, &m).unwrap_err();
        assert!(e.root_cause().to_string().contains("unauthorized"));
    }

    #[test]
    fn size_must_increase() {
        let mut t = setup();
        good(&mut t, 13).unwrap();
        assert!(good(&mut t, 13).is_err());
        assert!(good(&mut t, 12).is_err());
        good(&mut t, 14).unwrap();
    }

    #[test]
    fn bad_log_signature_rejected() {
        let mut t = setup();
        let n = note("glassbox", 13, ROOT, "t");
        let forger = key(9);
        let m = ExecuteMsg::Anchor {
            log_id: "glassbox".into(),
            size: 13,
            root: ROOT.into(),
            signed_note: n.clone(),
            sig: Binary::from(forger.sign(n.as_bytes()).to_bytes().to_vec()),
        };
        let op = t.op.clone();
        let e = run(&mut t, &op, &m).unwrap_err();
        assert!(e.root_cause().to_string().contains("not valid"));
    }

    #[test]
    fn note_mismatch_rejected() {
        let mut t = setup();
        let op = t.op.clone();
        let other_root = format!("sha256:{}", "00".repeat(32));
        // Note signed by the log, but for a different size / root / log.
        for n in [
            note("glassbox", 14, ROOT, "t"),
            note("glassbox", 13, &other_root, "t"),
            note("other", 13, ROOT, "t"),
            format!("glassbox-log/glassbox\n13\n{ROOT}\n"),
            format!("glassbox-log/glassbox\n13\n{ROOT}\nt"),
            format!("glassbox-log/glassbox\n13\n{ROOT}\nt\nextra\n"),
        ] {
            let m = msg(&t, "glassbox", 13, ROOT, &n);
            let e = run(&mut t, &op, &m).unwrap_err();
            assert!(e.root_cause().to_string().contains("signed_note"), "{n:?}");
        }
    }

    #[test]
    fn root_must_be_canonical() {
        let mut t = setup();
        let op = t.op.clone();
        let upper = ROOT.to_uppercase().replace("SHA256:", "sha256:");
        let n = note("glassbox", 13, &upper, "t");
        let m = msg(&t, "glassbox", 13, &upper, &n);
        assert!(run(&mut t, &op, &m).is_err());
        assert!(!valid_root("sha256:abcd"));
        assert!(valid_root(ROOT));
    }

    /// The Go log signs checkpoints; the contract must accept exactly what Go produced.
    #[test]
    fn accepts_a_go_signed_checkpoint() {
        let v: serde_json::Value =
            serde_json::from_str(include_str!("../../../lib/testdata/vectors.json")).unwrap();
        let did = v["keys"]["log"].as_str().unwrap();
        let mb = bs58::decode(did.strip_prefix("did:key:z").unwrap())
            .into_vec()
            .unwrap();
        assert_eq!(&mb[..2], &[0xed, 0x01]);
        let pubkey = mb[2..].to_vec();
        let cp = &v["checkpoints"][0]["checkpoint"];
        let note = cp["signed_note"].as_str().unwrap();
        let sig = base64::engine::general_purpose::STANDARD
            .decode(
                cp["sig"]
                    .as_str()
                    .unwrap()
                    .strip_prefix("ed25519:")
                    .unwrap(),
            )
            .unwrap();
        let log_id = cp["log_id"].as_str().unwrap();
        let size = cp["size"].as_u64().unwrap();
        let root = cp["root"].as_str().unwrap();

        let mut app = App::default();
        let op = Addr::unchecked("operator");
        let id = app.store_code(contract());
        let addr = app
            .instantiate_contract(
                id,
                op.clone(),
                &InstantiateMsg {
                    operators: vec![op.to_string()],
                    log_pubkey: Binary::from(pubkey),
                    ..Default::default()
                },
                &[],
                "a",
                None,
            )
            .unwrap();
        app.execute_contract(
            op,
            addr,
            &ExecuteMsg::Anchor {
                log_id: log_id.into(),
                size,
                root: root.into(),
                signed_note: note.into(),
                sig: Binary::from(sig),
            },
            &[],
        )
        .unwrap();
    }

    // ---- admin: operators and log key rotation ----

    const DELAY: u64 = 3600;

    fn setup_admin() -> T {
        let mut t = setup();
        // a second instance with an admin, same code
        let id = t.app.store_code(contract());
        t.addr = t
            .app
            .instantiate_contract(
                id,
                t.op.clone(),
                &InstantiateMsg {
                    operators: vec![t.op.to_string()],
                    log_pubkey: Binary::from(t.log.verifying_key().to_bytes().to_vec()),
                    admin: Some("admin".into()),
                    delay_secs: DELAY,
                },
                &[],
                "admin-anchor",
                None,
            )
            .unwrap();
        t
    }

    fn admin() -> Addr {
        Addr::unchecked("admin")
    }

    fn cfg(t: &T) -> ConfigResponse {
        t.app
            .wrap()
            .query_wasm_smart(t.addr.clone(), &QueryMsg::Config {})
            .unwrap()
    }

    fn err_of(r: anyhow::Result<cw_multi_test::AppResponse>) -> String {
        r.expect_err("expected an error").root_cause().to_string()
    }

    fn admin_attrs(res: &cw_multi_test::AppResponse) -> Vec<(String, String)> {
        let evs: Vec<_> = res
            .events
            .iter()
            .filter(|e| e.ty == "wasm-glassbox_admin")
            .collect();
        assert_eq!(evs.len(), 1);
        evs[0]
            .attributes
            .iter()
            .map(|a| (a.key.clone(), a.value.clone()))
            .collect()
    }

    fn get(a: &[(String, String)], k: &str) -> String {
        a.iter().find(|(x, _)| x == k).unwrap().1.clone()
    }

    #[test]
    fn without_an_admin_nothing_can_be_changed() {
        let mut t = setup();
        let (op, other) = (t.op.clone(), t.other.clone());
        let pk = Binary::from(key(2).verifying_key().to_bytes().to_vec());
        for who in [op, other] {
            for m in [
                ExecuteMsg::UpdateOperators {
                    add: vec!["x".into()],
                    remove: vec![],
                },
                ExecuteMsg::ProposeLogKey { pubkey: pk.clone() },
                ExecuteMsg::CancelLogKey {},
            ] {
                assert!(err_of(run(&mut t, &who, &m)).contains("only the admin"));
            }
        }
        let c = cfg(&t);
        assert_eq!(c.admin, None);
        assert_eq!(c.operators, vec![t.op.clone()]);
    }

    #[test]
    fn update_operators_is_admin_only_and_takes_effect_at_once() {
        let mut t = setup_admin();
        let (op, other) = (t.op.clone(), t.other.clone());
        let m = ExecuteMsg::UpdateOperators {
            add: vec![other.to_string()],
            remove: vec![],
        };
        // neither an operator nor a stranger may do it
        assert!(err_of(run(&mut t, &op, &m)).contains("only the admin"));
        assert!(err_of(run(&mut t, &other, &m)).contains("only the admin"));

        // the new operator cannot anchor yet
        let n = note("glassbox", 5, ROOT, "2026-12-01T01:00:00Z");
        let a5 = msg(&t, "glassbox", 5, ROOT, &n);
        assert!(err_of(run(&mut t, &other, &a5)).contains("not an operator"));

        let res = run(&mut t, &admin(), &m).unwrap();
        let ev = admin_attrs(&res);
        assert_eq!(get(&ev, "action"), "update_operators");
        assert_eq!(get(&ev, "by"), "admin");
        assert_eq!(get(&ev, "added"), other.to_string());
        run(&mut t, &other, &a5).unwrap();

        // remove the original operator: it is refused from now on
        let rm = ExecuteMsg::UpdateOperators {
            add: vec![],
            remove: vec![op.to_string()],
        };
        run(&mut t, &admin(), &rm).unwrap();
        assert_eq!(cfg(&t).operators, vec![other.clone()]);
        let n6 = note("glassbox", 6, ROOT, "2026-12-01T01:00:00Z");
        let a6 = msg(&t, "glassbox", 6, ROOT, &n6);
        assert!(err_of(run(&mut t, &op, &a6)).contains("not an operator"));
    }

    #[test]
    fn operator_list_cannot_become_empty_or_lose_a_non_member() {
        let mut t = setup_admin();
        let op = t.op.to_string();
        let empty = ExecuteMsg::UpdateOperators {
            add: vec![],
            remove: vec![op.clone()],
        };
        assert!(err_of(run(&mut t, &admin(), &empty)).contains("no operators"));
        let ghost = ExecuteMsg::UpdateOperators {
            add: vec![],
            remove: vec!["ghost".into()],
        };
        assert!(err_of(run(&mut t, &admin(), &ghost)).contains("not an operator"));
        // adding and removing in one message may swap the whole list; adding twice is harmless
        let swap = ExecuteMsg::UpdateOperators {
            add: vec!["new1".into(), "new1".into()],
            remove: vec![op],
        };
        run(&mut t, &admin(), &swap).unwrap();
        assert_eq!(cfg(&t).operators, vec![Addr::unchecked("new1")]);
    }

    #[test]
    fn log_key_rotation_uses_a_delay_and_refuses_the_old_key_after() {
        let mut t = setup_admin();
        let new = key(2);
        let pk = Binary::from(new.verifying_key().to_bytes().to_vec());
        let propose = ExecuteMsg::ProposeLogKey { pubkey: pk.clone() };
        let (op, other) = (t.op.clone(), t.other.clone());

        assert!(err_of(run(&mut t, &op, &propose)).contains("only the admin"));
        assert!(err_of(run(
            &mut t,
            &admin(),
            &ExecuteMsg::ProposeLogKey {
                pubkey: Binary::from(vec![0u8; 5])
            }
        ))
        .contains("32 bytes"));
        let now = t.app.block_info().time.seconds();
        let res = run(&mut t, &admin(), &propose).unwrap();
        let ev = admin_attrs(&res);
        assert_eq!(get(&ev, "action"), "propose_log_key");
        assert_eq!(get(&ev, "effective_at"), (now + DELAY).to_string());
        assert_eq!(cfg(&t).pending_log_key.unwrap().effective_at, now + DELAY);
        assert!(err_of(run(&mut t, &admin(), &propose)).contains("already pending"));

        // before the delay: not applicable; the old key still anchors
        assert!(err_of(run(&mut t, &other, &ExecuteMsg::ApplyLogKey {})).contains("not effective"));
        good(&mut t, 1).unwrap();

        // cancel and propose again
        let res = run(&mut t, &admin(), &ExecuteMsg::CancelLogKey {}).unwrap();
        assert_eq!(get(&admin_attrs(&res), "action"), "cancel_log_key");
        assert!(err_of(run(&mut t, &admin(), &ExecuteMsg::CancelLogKey {})).contains("no log key"));
        assert!(err_of(run(&mut t, &other, &ExecuteMsg::ApplyLogKey {})).contains("no log key"));
        run(&mut t, &admin(), &propose).unwrap();
        t.app
            .update_block(|b| b.time = b.time.plus_seconds(DELAY - 1));
        assert!(err_of(run(&mut t, &other, &ExecuteMsg::ApplyLogKey {})).contains("not effective"));
        t.app.update_block(|b| b.time = b.time.plus_seconds(1));
        let res = run(&mut t, &other, &ExecuteMsg::ApplyLogKey {}).unwrap();
        assert_eq!(get(&admin_attrs(&res), "action"), "apply_log_key");
        assert_eq!(cfg(&t).log_pubkey, pk);
        assert!(cfg(&t).pending_log_key.is_none());

        // a checkpoint signed by the old key is refused; one signed by the new key is accepted
        let n = note("glassbox", 2, ROOT, "2026-12-01T01:00:00Z");
        let old = msg(&t, "glassbox", 2, ROOT, &n);
        assert!(err_of(run(&mut t, &op, &old)).contains("log signature"));
        let signed = ExecuteMsg::Anchor {
            log_id: "glassbox".into(),
            size: 2,
            root: ROOT.into(),
            signed_note: n.clone(),
            sig: Binary::from(new.sign(n.as_bytes()).to_bytes().to_vec()),
        };
        run(&mut t, &op, &signed).unwrap();
    }

    #[test]
    fn the_admin_role_is_handed_over_in_two_steps() {
        let mut t = setup_admin();
        let (op, other) = (t.op.clone(), t.other.clone());
        let new = Addr::unchecked("new-multisig");
        let propose = ExecuteMsg::ProposeAdmin {
            new_admin: new.to_string(),
        };
        // only the admin may propose
        assert!(err_of(run(&mut t, &op, &propose)).contains("only the admin"));
        assert!(err_of(run(&mut t, &other, &propose)).contains("only the admin"));
        // nobody can accept before a proposal, and the future admin cannot accept something never proposed to it
        let accept = ExecuteMsg::AcceptAdmin {};
        assert!(err_of(run(&mut t, &new, &accept)).contains("only the proposed new admin"));

        let res = run(&mut t, &admin(), &propose).unwrap();
        let ev = admin_attrs(&res);
        assert_eq!(get(&ev, "action"), "propose_admin");
        assert_eq!(get(&ev, "new_admin"), "new-multisig");
        // the proposal alone changes nothing: the old admin keeps every power, and the new one has none yet
        let c = cfg(&t);
        assert_eq!(c.admin, Some(admin()));
        assert_eq!(c.pending_admin, Some(new.clone()));
        let add = ExecuteMsg::UpdateOperators {
            add: vec!["fresh".into()],
            remove: vec![],
        };
        assert!(err_of(run(&mut t, &new, &add)).contains("only the admin"));
        // only the proposed address may accept
        assert!(err_of(run(&mut t, &other, &accept)).contains("only the proposed new admin"));
        assert!(err_of(run(&mut t, &admin(), &accept)).contains("only the proposed new admin"));

        let res = run(&mut t, &new, &accept).unwrap();
        let ev = admin_attrs(&res);
        assert_eq!(get(&ev, "action"), "accept_admin");
        assert_eq!(get(&ev, "by"), "new-multisig");
        assert_eq!(get(&ev, "previous_admin"), "admin");
        let c = cfg(&t);
        assert_eq!(c.admin, Some(new.clone()));
        assert_eq!(c.pending_admin, None);
        // authority has moved: the new admin can change operators and the log key, the old one cannot
        run(&mut t, &new, &add).unwrap();
        assert!(err_of(run(&mut t, &admin(), &add)).contains("only the admin"));
        let pk = Binary::from(key(2).verifying_key().to_bytes().to_vec());
        run(&mut t, &new, &ExecuteMsg::ProposeLogKey { pubkey: pk }).unwrap();
        assert!(
            err_of(run(&mut t, &admin(), &ExecuteMsg::CancelLogKey {})).contains("only the admin")
        );
        // and the accepted proposal cannot be accepted again
        assert!(err_of(run(&mut t, &new, &accept)).contains("only the proposed new admin"));
    }

    #[test]
    fn a_new_proposal_replaces_an_unaccepted_one_and_a_wrong_address_can_never_accept() {
        let mut t = setup_admin();
        let typo = Addr::unchecked("typo-address");
        let right = Addr::unchecked("right-multisig");
        run(
            &mut t,
            &admin(),
            &ExecuteMsg::ProposeAdmin {
                new_admin: typo.to_string(),
            },
        )
        .unwrap();
        run(
            &mut t,
            &admin(),
            &ExecuteMsg::ProposeAdmin {
                new_admin: right.to_string(),
            },
        )
        .unwrap();
        // the replaced address is out; the admin never lost anything
        assert!(err_of(run(&mut t, &typo, &ExecuteMsg::AcceptAdmin {}))
            .contains("only the proposed new admin"));
        assert_eq!(cfg(&t).admin, Some(admin()));
        run(&mut t, &right, &ExecuteMsg::AcceptAdmin {}).unwrap();
        assert_eq!(cfg(&t).admin, Some(right));
        // an empty or invalid address is refused when proposed, so the admin cannot be pointed at nothing
        let mut t = setup_admin();
        for bad in ["", " "] {
            assert!(run(
                &mut t,
                &admin(),
                &ExecuteMsg::ProposeAdmin {
                    new_admin: bad.into()
                }
            )
            .is_err());
        }
        assert_eq!(cfg(&t).pending_admin, None);
    }

    #[test]
    fn an_immutable_anchor_cannot_be_given_an_admin() {
        let mut t = setup();
        let op = t.op.clone();
        let m = ExecuteMsg::ProposeAdmin {
            new_admin: "someone".into(),
        };
        assert!(err_of(run(&mut t, &op, &m)).contains("only the admin"));
        assert_eq!(cfg(&t).admin, None);
    }

    #[test]
    fn state_stored_before_the_handover_existed_still_loads() {
        // What an anchor deployed at 0.1.0 holds under "admin_state": no pending_admin field.
        let old = br#"{"admin":"admin","delay_secs":3600,"pending_log_key":null}"#;
        let st: AdminState = cosmwasm_std::from_json(old).unwrap();
        assert_eq!(st.admin, Some(Addr::unchecked("admin")));
        assert_eq!(st.pending_admin, None);
        let bare = br#"{"admin":null,"delay_secs":0,"pending_log_key":null}"#;
        assert_eq!(
            cosmwasm_std::from_json::<AdminState>(bare).unwrap().admin,
            None
        );
    }

    #[test]
    fn config_query_lists_operators_key_and_admin() {
        let t = setup_admin();
        let c = cfg(&t);
        assert_eq!(c.admin, Some(admin()));
        assert_eq!(c.delay_secs, DELAY);
        assert_eq!(c.operators, vec![t.op.clone()]);
        assert_eq!(c.log_pubkey.len(), 32);
    }
}

#[cfg(test)]
mod migrate_tests {
    use super::*;
    use cosmwasm_std::testing::{mock_dependencies, mock_env, mock_info};
    use cosmwasm_std::Empty;
    use cw_multi_test::{App, Contract, ContractWrapper, Executor};

    fn init() -> InstantiateMsg {
        InstantiateMsg {
            operators: vec!["operator1".into()],
            log_pubkey: cosmwasm_std::Binary::from(vec![1u8; 32]),
            ..Default::default()
        }
    }

    fn fresh() -> cosmwasm_std::OwnedDeps<
        cosmwasm_std::MemoryStorage,
        cosmwasm_std::testing::MockApi,
        cosmwasm_std::testing::MockQuerier,
    > {
        let mut deps = mock_dependencies();
        instantiate(
            deps.as_mut(),
            mock_env(),
            mock_info("deployer", &[]),
            init(),
        )
        .unwrap();
        deps
    }

    fn stored(
        deps: &cosmwasm_std::OwnedDeps<
            cosmwasm_std::MemoryStorage,
            cosmwasm_std::testing::MockApi,
            cosmwasm_std::testing::MockQuerier,
        >,
    ) -> cw2::ContractVersion {
        cw2::get_contract_version(&deps.storage).unwrap()
    }

    #[test]
    fn instantiate_records_name_and_version() {
        let deps = fresh();
        let v = stored(&deps);
        assert_eq!(v.contract, CONTRACT_NAME);
        assert_eq!(v.version, CONTRACT_VERSION);
        assert_eq!(CONTRACT_NAME, "glassbox-anchor");
    }

    #[test]
    fn migrating_to_the_same_version_succeeds_and_reports_it() {
        let mut deps = fresh();
        let res = migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap();
        let get = |k: &str| {
            res.attributes
                .iter()
                .find(|a| a.key == k)
                .unwrap()
                .value
                .clone()
        };
        assert_eq!(get("action"), "migrate");
        assert_eq!(get("from_version"), CONTRACT_VERSION);
        assert_eq!(get("to_version"), CONTRACT_VERSION);
        assert_eq!(stored(&deps).version, CONTRACT_VERSION);
    }

    #[test]
    fn migrating_from_an_older_version_succeeds_and_records_the_new_one() {
        let mut deps = fresh();
        cw2::set_contract_version(&mut deps.storage, CONTRACT_NAME, "0.0.1").unwrap();
        let res = migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap();
        assert!(res
            .attributes
            .iter()
            .any(|a| a.key == "from_version" && a.value == "0.0.1"));
        assert_eq!(stored(&deps).version, CONTRACT_VERSION);
    }

    #[test]
    fn downgrades_are_refused_and_change_nothing() {
        let mut deps = fresh();
        cw2::set_contract_version(&mut deps.storage, CONTRACT_NAME, "99.0.0").unwrap();
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap_err();
        assert!(
            matches!(
                err,
                ContractError::Migrate(glassbox_common::MigrateError::Downgrade { .. })
            ),
            "{err}"
        );
        assert_eq!(stored(&deps).version, "99.0.0");
    }

    #[test]
    fn another_contracts_state_is_refused() {
        let mut deps = fresh();
        cw2::set_contract_version(&mut deps.storage, "glassbox-something-else", "0.0.1").unwrap();
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap_err();
        assert!(
            matches!(
                err,
                ContractError::Migrate(glassbox_common::MigrateError::WrongContract { .. })
            ),
            "{err}"
        );
        assert_eq!(stored(&deps).contract, "glassbox-something-else");
    }

    #[test]
    fn an_instance_with_no_version_or_a_garbled_one_is_refused() {
        let mut deps = mock_dependencies();
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg {}).unwrap_err();
        assert_eq!(
            err,
            ContractError::Migrate(glassbox_common::MigrateError::NoVersion)
        );
        cw2::set_contract_version(&mut deps.storage, CONTRACT_NAME, "1.0").unwrap();
        assert!(migrate(deps.as_mut(), mock_env(), MigrateMsg {}).is_err());
    }

    #[test]
    fn only_the_cosmwasm_admin_can_migrate_and_only_to_the_same_contract() {
        let mut app = App::default();
        let wrapper = || -> Box<dyn Contract<Empty>> {
            Box::new(ContractWrapper::new(execute, instantiate, query).with_migrate(migrate))
        };
        let code = app.store_code(wrapper());
        let code2 = app.store_code(wrapper());
        let msg: InstantiateMsg = serde_json::from_str("{\"operators\":[\"operator1\"],\"log_pubkey\":\"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=\"}").unwrap();
        let addr = app
            .instantiate_contract(
                code,
                Addr::unchecked("deployer"),
                &msg,
                &[],
                "c",
                Some("owner".into()),
            )
            .unwrap();
        // a stranger, and the deployer (who is not the CosmWasm admin), cannot migrate
        for who in ["stranger", "deployer"] {
            assert!(
                app.migrate_contract(Addr::unchecked(who), addr.clone(), &MigrateMsg {}, code2)
                    .is_err(),
                "{who}"
            );
        }
        // the CosmWasm admin can, to another code id of the same contract
        app.migrate_contract(
            Addr::unchecked("owner"),
            addr.clone(),
            &MigrateMsg {},
            code2,
        )
        .unwrap();
        // and the contract's own state still answers
        let _: serde_json::Value = app
            .wrap()
            .query_wasm_smart(addr, &QueryMsg::Config {})
            .unwrap();
    }
}
