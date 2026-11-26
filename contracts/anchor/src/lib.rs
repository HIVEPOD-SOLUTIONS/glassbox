//! glassbox-anchor: the on-chain record of the transparency log's head. Operators relay signed log
//! checkpoints; the contract checks the log's own ed25519 signature, so even a compromised operator
//! cannot anchor a root the log's key never signed.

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

#[cw_serde]
pub struct InstantiateMsg {
    pub operators: Vec<String>,
    pub log_pubkey: Binary,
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
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(Checkpoint)]
    Latest { log_id: String },
    #[returns(Option<Checkpoint>)]
    At { log_id: String, size: u64 },
}

const CONFIG: Item<Config> = Item::new("config");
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

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    deps: DepsMut,
    _env: Env,
    _info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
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
    let ExecuteMsg::Anchor {
        log_id,
        size,
        root,
        signed_note,
        sig,
    } = msg;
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

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, _env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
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
    use cosmwasm_std::testing::MockApi;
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
        let api = MockApi::default();
        let op = api.addr_make("operator");
        let other = api.addr_make("other");
        let log = key(1);
        let id = app.store_code(contract());
        let addr = app
            .instantiate_contract(
                id,
                op.clone(),
                &InstantiateMsg {
                    operators: vec![op.to_string()],
                    log_pubkey: Binary::from(log.verifying_key().to_bytes().to_vec()),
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
        let op = MockApi::default().addr_make("operator");
        let id = app.store_code(contract());
        let addr = app
            .instantiate_contract(
                id,
                op.clone(),
                &InstantiateMsg {
                    operators: vec![op.to_string()],
                    log_pubkey: Binary::from(pubkey),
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
}
