//! glassbox-delegations: the on-chain registry of agent delegations. A charity admin registers an
//! agent with spending caps (integer US cents) and an expiry; the treasury reads this registry
//! before every payout. Revocation is immediate.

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
    #[error("unauthorized: only a charity admin may do this")]
    Unauthorized,
    #[error("delegation {0} already exists")]
    AlreadyExists(String),
    #[error("delegation {0} not found")]
    NotFound(String),
    #[error("invalid delegation: {0}")]
    Invalid(String),
    #[error("{0} is not an admin")]
    NotAnAdmin(String),
    #[error("the admin list cannot become empty")]
    NoAdminsLeft,
    #[error("{field} {value} exceeds the ceiling {ceiling}")]
    CeilingExceeded {
        field: String,
        value: u64,
        ceiling: u64,
    },
    #[error("expiry is more than the ceiling of {max_lifetime_secs} seconds from now")]
    LifetimeCeilingExceeded { max_lifetime_secs: u64 },
    #[error("invalid ceilings: {0}")]
    InvalidCeilings(String),
}

#[cw_serde]
pub struct Caps {
    pub per_tx_cents: u64,
    pub per_period_cents: u64,
    pub period_secs: u64,
}

#[cw_serde]
pub struct Delegation {
    pub agent: Addr,
    /// `sha256:<64 lowercase hex>`, the hash of the Biscuit token issued off-chain.
    pub token_hash: String,
    pub caps: Caps,
    pub expires: Timestamp,
    pub revoked: bool,
}

#[cw_serde]
pub struct Config {
    pub admins: Vec<Addr>,
}

/// Ceilings on what `Register` accepts. `None` = no ceiling (the state of every contract that was
/// deployed before ceilings existed). Only the code admin (through `migrate`) can set or raise
/// them; a delegations admin can only tighten them (`TightenCeilings`).
#[cw_serde]
#[derive(Default)]
pub struct Ceilings {
    #[serde(default)]
    pub max_per_tx_cents: Option<u64>,
    #[serde(default)]
    pub max_per_period_cents: Option<u64>,
    /// Longest allowed time from the registering block to `expires`, in seconds.
    #[serde(default)]
    pub max_lifetime_secs: Option<u64>,
}

#[cw_serde]
pub struct InstantiateMsg {
    pub admins: Vec<String>,
}

#[cw_serde]
pub enum ExecuteMsg {
    Register {
        id: String,
        agent: String,
        token_hash: String,
        caps: Caps,
        expires: Timestamp,
    },
    Revoke {
        id: String,
    },
    /// Any current admin may add or remove admins. The list can never become empty. Removing an
    /// address that is not an admin is an error (it is almost always a typo). Immediate.
    UpdateAdmins {
        add: Vec<String>,
        remove: Vec<String>,
    },
    /// Any current admin may only LOWER the registration ceilings: each `Some` value must be
    /// strictly below the current ceiling (or there must be no ceiling yet). `None` fields are
    /// left alone and at least one field must be `Some`. Raising is the code admin's `migrate`.
    TightenCeilings {
        max_per_tx_cents: Option<u64>,
        max_per_period_cents: Option<u64>,
        max_lifetime_secs: Option<u64>,
    },
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(Delegation)]
    Get { id: String },
    #[returns(Config)]
    Config {},
    #[returns(Ceilings)]
    Ceilings {},
}

const CONFIG: Item<Config> = Item::new("config");
/// New in this release. Absent in the state of older deployments, which means "no ceilings".
const CEILINGS: Item<Ceilings> = Item::new("ceilings");
const DELEGATIONS: Map<&str, Delegation> = Map::new("delegations");

/// `sha256:` followed by exactly 64 lowercase hex characters.
pub fn valid_hash_string(s: &str) -> bool {
    match s.strip_prefix("sha256:") {
        Some(h) => {
            h.len() == 64
                && h.bytes()
                    .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
        }
        None => false,
    }
}

/// Recorded with cw2 at instantiate and checked by `migrate`.
pub const CONTRACT_NAME: &str = env!("CARGO_PKG_NAME");
pub const CONTRACT_VERSION: &str = env!("CARGO_PKG_VERSION");

/// Optionally sets or raises the registration ceilings (only the code admin can run a migrate).
/// Every field is optional, so `{}` is still accepted and changes nothing. A `Some` field
/// overwrites the stored ceiling; it must be non-zero.
#[cw_serde]
#[derive(Default)]
pub struct MigrateMsg {
    #[serde(default)]
    pub max_per_tx_cents: Option<u64>,
    #[serde(default)]
    pub max_per_period_cents: Option<u64>,
    #[serde(default)]
    pub max_lifetime_secs: Option<u64>,
}

fn load_ceilings(storage: &dyn cosmwasm_std::Storage) -> StdResult<Ceilings> {
    Ok(CEILINGS.may_load(storage)?.unwrap_or_default())
}

/// A ceiling must be non-zero (zero would make `Register` impossible) and, when both are set,
/// the per-tx ceiling cannot exceed the per-period one (Register already requires the same of caps).
fn validate_ceilings(c: &Ceilings) -> Result<(), ContractError> {
    for (name, v) in [
        ("max_per_tx_cents", c.max_per_tx_cents),
        ("max_per_period_cents", c.max_per_period_cents),
        ("max_lifetime_secs", c.max_lifetime_secs),
    ] {
        if v == Some(0) {
            return Err(ContractError::InvalidCeilings(format!(
                "{name} must be non-zero"
            )));
        }
    }
    if let (Some(t), Some(p)) = (c.max_per_tx_cents, c.max_per_period_cents) {
        if t > p {
            return Err(ContractError::InvalidCeilings(
                "max_per_tx_cents exceeds max_per_period_cents".into(),
            ));
        }
    }
    Ok(())
}

/// `Some(new)` is a tightening when there is no current ceiling or `new` is strictly lower.
fn tighten(name: &str, cur: Option<u64>, new: Option<u64>) -> Result<Option<u64>, ContractError> {
    match (cur, new) {
        (_, None) => Ok(cur),
        (None, Some(n)) => Ok(Some(n)),
        (Some(c), Some(n)) if n < c => Ok(Some(n)),
        (Some(c), Some(n)) => Err(ContractError::InvalidCeilings(format!(
            "{name} {n} is not below the current ceiling {c}; only the code admin can raise it"
        ))),
    }
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    deps: DepsMut,
    _env: Env,
    _info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
    glassbox_common::set_version(deps.storage, CONTRACT_NAME, CONTRACT_VERSION)?;
    if msg.admins.is_empty() {
        return Err(ContractError::Invalid(
            "at least one admin is required".into(),
        ));
    }
    let admins = msg
        .admins
        .iter()
        .map(|a| deps.api.addr_validate(a))
        .collect::<StdResult<Vec<_>>>()?;
    CONFIG.save(deps.storage, &Config { admins })?;
    Ok(Response::new().add_attribute("action", "instantiate"))
}

fn assert_admin(deps: Deps, info: &MessageInfo) -> Result<(), ContractError> {
    if CONFIG.load(deps.storage)?.admins.contains(&info.sender) {
        Ok(())
    } else {
        Err(ContractError::Unauthorized)
    }
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn execute(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: ExecuteMsg,
) -> Result<Response, ContractError> {
    assert_admin(deps.as_ref(), &info)?;
    match msg {
        ExecuteMsg::Register {
            id,
            agent,
            token_hash,
            caps,
            expires,
        } => {
            if id.is_empty() {
                return Err(ContractError::Invalid("empty id".into()));
            }
            if !valid_hash_string(&token_hash) {
                return Err(ContractError::Invalid(
                    "token_hash must be sha256:<64 lowercase hex>".into(),
                ));
            }
            if caps.period_secs == 0 || caps.per_tx_cents == 0 || caps.per_period_cents == 0 {
                return Err(ContractError::Invalid("caps must be non-zero".into()));
            }
            if caps.per_tx_cents > caps.per_period_cents {
                return Err(ContractError::Invalid(
                    "per_tx_cents exceeds per_period_cents".into(),
                ));
            }
            if expires <= env.block.time {
                return Err(ContractError::Invalid("expiry is in the past".into()));
            }
            let ceilings = load_ceilings(deps.storage)?;
            if let Some(max) = ceilings.max_per_tx_cents {
                if caps.per_tx_cents > max {
                    return Err(ContractError::CeilingExceeded {
                        field: "per_tx_cents".into(),
                        value: caps.per_tx_cents,
                        ceiling: max,
                    });
                }
            }
            if let Some(max) = ceilings.max_per_period_cents {
                if caps.per_period_cents > max {
                    return Err(ContractError::CeilingExceeded {
                        field: "per_period_cents".into(),
                        value: caps.per_period_cents,
                        ceiling: max,
                    });
                }
            }
            if let Some(max) = ceilings.max_lifetime_secs {
                // An overflowing limit is beyond any representable expiry, so it never binds.
                let limit = max
                    .checked_mul(1_000_000_000)
                    .and_then(|n| env.block.time.nanos().checked_add(n));
                if matches!(limit, Some(l) if expires.nanos() > l) {
                    return Err(ContractError::LifetimeCeilingExceeded {
                        max_lifetime_secs: max,
                    });
                }
            }
            if DELEGATIONS.has(deps.storage, &id) {
                return Err(ContractError::AlreadyExists(id));
            }
            let agent = deps.api.addr_validate(&agent)?;
            DELEGATIONS.save(
                deps.storage,
                &id,
                &Delegation {
                    agent,
                    token_hash,
                    caps,
                    expires,
                    revoked: false,
                },
            )?;
            Ok(Response::new()
                .add_attribute("action", "register")
                .add_attribute("id", id))
        }
        ExecuteMsg::UpdateAdmins { add, remove } => {
            let mut cfg = CONFIG.load(deps.storage)?;
            for r in &remove {
                let a = deps.api.addr_validate(r)?;
                if !cfg.admins.contains(&a) {
                    return Err(ContractError::NotAnAdmin(r.clone()));
                }
                cfg.admins.retain(|x| *x != a);
            }
            for a in &add {
                let a = deps.api.addr_validate(a)?;
                if !cfg.admins.contains(&a) {
                    cfg.admins.push(a);
                }
            }
            if cfg.admins.is_empty() {
                return Err(ContractError::NoAdminsLeft);
            }
            CONFIG.save(deps.storage, &cfg)?;
            // CosmWasm refuses empty attribute values, so an empty list is left out.
            let mut ev = Event::new("glassbox_admin")
                .add_attribute("contract", "delegations")
                .add_attribute("action", "update_admins")
                .add_attribute("by", info.sender.as_str());
            if !add.is_empty() {
                ev = ev.add_attribute("added", add.join(","));
            }
            if !remove.is_empty() {
                ev = ev.add_attribute("removed", remove.join(","));
            }
            Ok(Response::new().add_event(ev))
        }
        ExecuteMsg::TightenCeilings {
            max_per_tx_cents,
            max_per_period_cents,
            max_lifetime_secs,
        } => {
            if max_per_tx_cents.is_none()
                && max_per_period_cents.is_none()
                && max_lifetime_secs.is_none()
            {
                return Err(ContractError::InvalidCeilings(
                    "give at least one ceiling to tighten".into(),
                ));
            }
            let cur = load_ceilings(deps.storage)?;
            let new = Ceilings {
                max_per_tx_cents: tighten(
                    "max_per_tx_cents",
                    cur.max_per_tx_cents,
                    max_per_tx_cents,
                )?,
                max_per_period_cents: tighten(
                    "max_per_period_cents",
                    cur.max_per_period_cents,
                    max_per_period_cents,
                )?,
                max_lifetime_secs: tighten(
                    "max_lifetime_secs",
                    cur.max_lifetime_secs,
                    max_lifetime_secs,
                )?,
            };
            validate_ceilings(&new)?;
            CEILINGS.save(deps.storage, &new)?;
            let mut ev = Event::new("glassbox_admin")
                .add_attribute("contract", "delegations")
                .add_attribute("action", "tighten_ceilings")
                .add_attribute("by", info.sender.as_str());
            for (k, v) in [
                ("max_per_tx_cents", max_per_tx_cents),
                ("max_per_period_cents", max_per_period_cents),
                ("max_lifetime_secs", max_lifetime_secs),
            ] {
                if let Some(v) = v {
                    ev = ev.add_attribute(k, v.to_string());
                }
            }
            Ok(Response::new().add_event(ev))
        }
        ExecuteMsg::Revoke { id } => {
            let mut d = DELEGATIONS
                .may_load(deps.storage, &id)?
                .ok_or_else(|| ContractError::NotFound(id.clone()))?;
            d.revoked = true;
            DELEGATIONS.save(deps.storage, &id, &d)?;
            Ok(Response::new()
                .add_attribute("action", "revoke")
                .add_attribute("id", id))
        }
    }
}

/// Admin-of-the-code (the CosmWasm migrate admin set at instantiate) upgrades the contract to a
/// new code id. Refuses another contract's state and any downgrade. The only data it can change is
/// the registration ceilings (set or raise), and only for the fields the message carries.
#[cfg_attr(not(feature = "library"), entry_point)]
pub fn migrate(deps: DepsMut, _env: Env, msg: MigrateMsg) -> Result<Response, ContractError> {
    let from = cw2::get_contract_version(deps.storage).ok();
    glassbox_common::check_migration(deps.storage, CONTRACT_NAME, CONTRACT_VERSION)?;
    let mut res = Response::new()
        .add_attribute("action", "migrate")
        .add_attribute("from_version", from.map_or_else(String::new, |v| v.version))
        .add_attribute("to_version", CONTRACT_VERSION);
    if msg.max_per_tx_cents.is_some()
        || msg.max_per_period_cents.is_some()
        || msg.max_lifetime_secs.is_some()
    {
        let mut c = load_ceilings(deps.storage)?;
        if let Some(v) = msg.max_per_tx_cents {
            c.max_per_tx_cents = Some(v);
            res = res.add_attribute("max_per_tx_cents", v.to_string());
        }
        if let Some(v) = msg.max_per_period_cents {
            c.max_per_period_cents = Some(v);
            res = res.add_attribute("max_per_period_cents", v.to_string());
        }
        if let Some(v) = msg.max_lifetime_secs {
            c.max_lifetime_secs = Some(v);
            res = res.add_attribute("max_lifetime_secs", v.to_string());
        }
        validate_ceilings(&c)?;
        CEILINGS.save(deps.storage, &c)?;
    }
    Ok(res)
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, _env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
        QueryMsg::Config {} => to_json_binary(&CONFIG.load(deps.storage)?),
        QueryMsg::Ceilings {} => to_json_binary(&load_ceilings(deps.storage)?),
        QueryMsg::Get { id } => {
            let d = DELEGATIONS
                .may_load(deps.storage, &id)?
                .ok_or_else(|| StdError::not_found(format!("delegation {id}")))?;
            to_json_binary(&d)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use cosmwasm_std::Empty;
    use cw_multi_test::{App, Contract, ContractWrapper, Executor};

    fn contract() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(execute, instantiate, query))
    }

    const HASH: &str = "sha256:abababababababababababababababababababababababababababababababab";

    struct Env2 {
        app: App,
        addr: Addr,
        admin: Addr,
        other: Addr,
        agent: Addr,
    }

    fn setup() -> Env2 {
        let mut app = App::default();
        let admin = Addr::unchecked("admin");
        let other = Addr::unchecked("other");
        let agent = Addr::unchecked("agent");
        let id = app.store_code(contract());
        let addr = app
            .instantiate_contract(
                id,
                admin.clone(),
                &InstantiateMsg {
                    admins: vec![admin.to_string()],
                },
                &[],
                "d",
                None,
            )
            .unwrap();
        Env2 {
            app,
            addr,
            admin,
            other,
            agent,
        }
    }

    fn register(e: &mut Env2, sender: &Addr, id: &str) -> anyhow::Result<()> {
        let exp = e.app.block_info().time.plus_seconds(1000);
        e.app
            .execute_contract(
                sender.clone(),
                e.addr.clone(),
                &ExecuteMsg::Register {
                    id: id.into(),
                    agent: e.agent.to_string(),
                    token_hash: HASH.into(),
                    caps: Caps {
                        per_tx_cents: 50_000,
                        per_period_cents: 100_000,
                        period_secs: 86_400,
                    },
                    expires: exp,
                },
                &[],
            )
            .map(|_| ())
    }

    fn get(e: &Env2, id: &str) -> StdResult<Delegation> {
        e.app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Get { id: id.into() })
    }

    #[test]
    fn admin_registers_and_reads_back() {
        let mut e = setup();
        let admin = e.admin.clone();
        register(&mut e, &admin, "d1").unwrap();
        let d = get(&e, "d1").unwrap();
        assert_eq!(d.agent, e.agent);
        assert_eq!(d.caps.per_tx_cents, 50_000);
        assert!(!d.revoked);
        assert_eq!(d.token_hash, HASH);
    }

    #[test]
    fn non_admin_cannot_register_or_revoke() {
        let mut e = setup();
        let (admin, other) = (e.admin.clone(), e.other.clone());
        assert!(register(&mut e, &other, "d1").is_err());
        assert!(get(&e, "d1").is_err());
        register(&mut e, &admin, "d1").unwrap();
        let err = e
            .app
            .execute_contract(
                other,
                e.addr.clone(),
                &ExecuteMsg::Revoke { id: "d1".into() },
                &[],
            )
            .unwrap_err();
        assert!(err.root_cause().to_string().contains("unauthorized"));
        assert!(!get(&e, "d1").unwrap().revoked);
    }

    #[test]
    fn revoke_is_visible_immediately() {
        let mut e = setup();
        let admin = e.admin.clone();
        register(&mut e, &admin, "d1").unwrap();
        e.app
            .execute_contract(
                admin,
                e.addr.clone(),
                &ExecuteMsg::Revoke { id: "d1".into() },
                &[],
            )
            .unwrap();
        assert!(get(&e, "d1").unwrap().revoked);
    }

    #[test]
    fn rejects_bad_input_and_duplicates() {
        let mut e = setup();
        let admin = e.admin.clone();
        register(&mut e, &admin, "d1").unwrap();
        assert!(register(&mut e, &admin, "d1").is_err());
        let exp = e.app.block_info().time.plus_seconds(10);
        let bad = |hash: &str, caps: Caps, expires: Timestamp| ExecuteMsg::Register {
            id: "d2".into(),
            agent: e.agent.to_string(),
            token_hash: hash.into(),
            caps,
            expires,
        };
        let caps = || Caps {
            per_tx_cents: 1,
            per_period_cents: 2,
            period_secs: 3,
        };
        for m in [
            bad("sha256:ABAB", caps(), exp),
            bad(HASH, caps(), e.app.block_info().time),
            bad(
                HASH,
                Caps {
                    per_tx_cents: 5,
                    ..caps()
                },
                exp,
            ),
            bad(
                HASH,
                Caps {
                    period_secs: 0,
                    ..caps()
                },
                exp,
            ),
        ] {
            assert!(e
                .app
                .execute_contract(admin.clone(), e.addr.clone(), &m, &[])
                .is_err());
        }
    }

    #[test]
    fn hash_string_validation() {
        assert!(valid_hash_string(HASH));
        assert!(!valid_hash_string(&HASH.to_uppercase()));
        assert!(!valid_hash_string("abab"));
    }

    // ---- admin list ----

    fn update(
        e: &mut Env2,
        sender: &Addr,
        add: &[&str],
        remove: &[&str],
    ) -> anyhow::Result<cw_multi_test::AppResponse> {
        e.app.execute_contract(
            sender.clone(),
            e.addr.clone(),
            &ExecuteMsg::UpdateAdmins {
                add: add.iter().map(|s| s.to_string()).collect(),
                remove: remove.iter().map(|s| s.to_string()).collect(),
            },
            &[],
        )
    }

    fn admins(e: &Env2) -> Vec<Addr> {
        let c: Config = e
            .app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Config {})
            .unwrap();
        c.admins
    }

    #[test]
    fn any_admin_may_update_the_admin_list_and_a_stranger_may_not() {
        let mut e = setup();
        let (admin, other) = (e.admin.clone(), e.other.clone());
        let err = update(&mut e, &other, &["other"], &[]).unwrap_err();
        assert!(err
            .root_cause()
            .to_string()
            .contains("only a charity admin"));
        assert_eq!(admins(&e), vec![admin.clone()]);

        let res = update(&mut e, &admin, &["other"], &[]).unwrap();
        let ev = res
            .events
            .iter()
            .find(|x| x.ty == "wasm-glassbox_admin")
            .expect("admin event");
        let attr = |k: &str| {
            ev.attributes
                .iter()
                .find(|a| a.key == k)
                .unwrap()
                .value
                .clone()
        };
        assert_eq!(attr("action"), "update_admins");
        assert_eq!(attr("by"), "admin");
        assert_eq!(attr("added"), "other");
        assert_eq!(admins(&e), vec![admin.clone(), other.clone()]);

        // the new admin can now register, and can remove the first admin
        register(&mut e, &other, "d_by_other").unwrap();
        update(&mut e, &other, &[], &["admin"]).unwrap();
        assert_eq!(admins(&e), vec![other.clone()]);
        // the removed admin has lost all authority
        assert!(register(&mut e, &admin, "d_late").is_err());
        assert!(update(&mut e, &admin, &["admin"], &[]).is_err());
    }

    #[test]
    fn the_admin_list_can_never_become_empty() {
        let mut e = setup();
        let admin = e.admin.clone();
        let err = update(&mut e, &admin, &[], &["admin"]).unwrap_err();
        assert!(err.root_cause().to_string().contains("cannot become empty"));
        assert_eq!(admins(&e), vec![admin.clone()]);
        // removing someone who is not an admin is refused (a typo must not pass silently)
        let err = update(&mut e, &admin, &[], &["ghost"]).unwrap_err();
        assert!(err.root_cause().to_string().contains("not an admin"));
        // swapping in one message is fine as long as someone remains
        update(&mut e, &admin, &["successor"], &["admin"]).unwrap();
        assert_eq!(admins(&e), vec![Addr::unchecked("successor")]);
        // an empty update is a harmless no-op that still leaves a non-empty list
        let s = Addr::unchecked("successor");
        update(&mut e, &s, &[], &[]).unwrap();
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
            admins: vec!["admin".into()],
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
        assert_eq!(CONTRACT_NAME, "glassbox-delegations");
    }

    #[test]
    fn migrating_to_the_same_version_succeeds_and_reports_it() {
        let mut deps = fresh();
        let res = migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).unwrap();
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
        let res = migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).unwrap();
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
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).unwrap_err();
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
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).unwrap_err();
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
        let err = migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).unwrap_err();
        assert_eq!(
            err,
            ContractError::Migrate(glassbox_common::MigrateError::NoVersion)
        );
        cw2::set_contract_version(&mut deps.storage, CONTRACT_NAME, "1.0").unwrap();
        assert!(migrate(deps.as_mut(), mock_env(), MigrateMsg::default()).is_err());
    }

    #[test]
    fn only_the_cosmwasm_admin_can_migrate_and_only_to_the_same_contract() {
        let mut app = App::default();
        let wrapper = || -> Box<dyn Contract<Empty>> {
            Box::new(ContractWrapper::new(execute, instantiate, query).with_migrate(migrate))
        };
        let code = app.store_code(wrapper());
        let code2 = app.store_code(wrapper());
        let msg: InstantiateMsg = serde_json::from_str("{\"admins\":[\"admin\"]}").unwrap();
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
                app.migrate_contract(
                    Addr::unchecked(who),
                    addr.clone(),
                    &MigrateMsg::default(),
                    code2
                )
                .is_err(),
                "{who}"
            );
        }
        // the CosmWasm admin can, to another code id of the same contract
        app.migrate_contract(
            Addr::unchecked("owner"),
            addr.clone(),
            &MigrateMsg::default(),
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

#[cfg(test)]
mod ceilings_tests {
    use super::*;
    use cosmwasm_std::testing::{mock_dependencies, mock_env, mock_info};
    use cosmwasm_std::{Empty, Storage};
    use cw_multi_test::{App, AppResponse, Contract, ContractWrapper, Executor};

    const HASH: &str = "sha256:abababababababababababababababababababababababababababababababab";
    const DAY: u64 = 86_400;

    fn wrapper() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(execute, instantiate, query).with_migrate(migrate))
    }

    struct E {
        app: App,
        addr: Addr,
        code2: u64,
    }

    /// Deployed with `{"admins":["admin"]}` and "owner" as the CosmWasm (code) admin, exactly the
    /// shape of the live contract: no ceilings have ever been written.
    fn setup() -> E {
        let mut app = App::default();
        let code = app.store_code(wrapper());
        let code2 = app.store_code(wrapper());
        let addr = app
            .instantiate_contract(
                code,
                Addr::unchecked("deployer"),
                &InstantiateMsg {
                    admins: vec!["admin".into()],
                },
                &[],
                "d",
                Some("owner".into()),
            )
            .unwrap();
        E { app, addr, code2 }
    }

    fn reg(
        e: &mut E,
        id: &str,
        per_tx: u64,
        per_period: u64,
        lifetime: u64,
    ) -> anyhow::Result<AppResponse> {
        let exp = e.app.block_info().time.plus_seconds(lifetime);
        e.app.execute_contract(
            Addr::unchecked("admin"),
            e.addr.clone(),
            &ExecuteMsg::Register {
                id: id.into(),
                agent: "agent".into(),
                token_hash: HASH.into(),
                caps: Caps {
                    per_tx_cents: per_tx,
                    per_period_cents: per_period,
                    period_secs: DAY,
                },
                expires: exp,
            },
            &[],
        )
    }

    fn migrate_with(e: &mut E, m: MigrateMsg) -> anyhow::Result<AppResponse> {
        let code2 = e.code2;
        e.app
            .migrate_contract(Addr::unchecked("owner"), e.addr.clone(), &m, code2)
    }

    fn mig(t: Option<u64>, p: Option<u64>, l: Option<u64>) -> MigrateMsg {
        MigrateMsg {
            max_per_tx_cents: t,
            max_per_period_cents: p,
            max_lifetime_secs: l,
        }
    }

    fn tighten_as(
        e: &mut E,
        who: &str,
        t: Option<u64>,
        p: Option<u64>,
        l: Option<u64>,
    ) -> anyhow::Result<AppResponse> {
        e.app.execute_contract(
            Addr::unchecked(who),
            e.addr.clone(),
            &ExecuteMsg::TightenCeilings {
                max_per_tx_cents: t,
                max_per_period_cents: p,
                max_lifetime_secs: l,
            },
            &[],
        )
    }

    fn ceilings(e: &E) -> Ceilings {
        e.app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Ceilings {})
            .unwrap()
    }

    fn err_text(r: anyhow::Result<AppResponse>) -> String {
        r.unwrap_err().root_cause().to_string()
    }

    #[test]
    fn no_ceilings_by_default_and_register_behaves_as_before() {
        let mut e = setup();
        assert_eq!(ceilings(&e), Ceilings::default());
        // huge caps and a ~century lifetime are accepted, as on the live contract today
        reg(&mut e, "big", u64::MAX / 2, u64::MAX, 100 * 365 * DAY).unwrap();
        // the old validation still applies
        assert!(reg(&mut e, "bad", 5, 2, 100).is_err());
    }

    #[test]
    fn migrate_sets_ceilings_and_register_is_bounded_by_each() {
        let mut e = setup();
        migrate_with(&mut e, mig(Some(100_000), Some(1_000_000), Some(90 * DAY))).unwrap();
        assert_eq!(
            ceilings(&e),
            Ceilings {
                max_per_tx_cents: Some(100_000),
                max_per_period_cents: Some(1_000_000),
                max_lifetime_secs: Some(90 * DAY),
            }
        );
        // exactly at every ceiling is fine
        reg(&mut e, "edge", 100_000, 1_000_000, 90 * DAY).unwrap();
        // each ceiling refuses on its own
        let m = err_text(reg(&mut e, "a", 100_001, 200_000, DAY));
        assert!(
            m.contains("per_tx_cents 100001 exceeds the ceiling 100000"),
            "{m}"
        );
        let m = err_text(reg(&mut e, "b", 100_000, 1_000_001, DAY));
        assert!(m.contains("per_period_cents"), "{m}");
        let m = err_text(reg(&mut e, "c", 1, 2, 90 * DAY + 1));
        assert!(
            m.contains("90 days") || m.contains("7776000 seconds"),
            "{m}"
        );
        // a refused register stores nothing
        let r: StdResult<Delegation> = e
            .app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Get { id: "a".into() });
        assert!(r.is_err());
    }

    #[test]
    fn migrate_emits_attributes_only_for_the_ceilings_it_set() {
        let mut e = setup();
        let r = migrate_with(&mut e, mig(Some(5), None, Some(9))).unwrap();
        let attrs: Vec<(String, String)> = r
            .events
            .iter()
            .flat_map(|ev| ev.attributes.iter())
            .map(|a| (a.key.clone(), a.value.clone()))
            .collect();
        assert!(attrs.contains(&("max_per_tx_cents".into(), "5".into())));
        assert!(attrs.contains(&("max_lifetime_secs".into(), "9".into())));
        assert!(!attrs.iter().any(|(k, _)| k == "max_per_period_cents"));
    }

    #[test]
    fn an_empty_migrate_leaves_ceilings_alone_and_old_json_still_parses() {
        let m: MigrateMsg = serde_json::from_str("{}").unwrap();
        assert_eq!(m, MigrateMsg::default());
        let mut e = setup();
        migrate_with(&mut e, m.clone()).unwrap();
        assert_eq!(ceilings(&e), Ceilings::default());
        migrate_with(&mut e, mig(Some(7), Some(9), Some(11))).unwrap();
        migrate_with(&mut e, m).unwrap();
        assert_eq!(ceilings(&e).max_per_tx_cents, Some(7));
        assert_eq!(ceilings(&e).max_lifetime_secs, Some(11));
    }

    #[test]
    fn the_documented_testnet_migrate_json_parses() {
        let j = r#"{"max_per_tx_cents":100000,"max_per_period_cents":1000000,"max_lifetime_secs":7776000}"#;
        let m: MigrateMsg = serde_json::from_str(j).unwrap();
        assert_eq!(m, mig(Some(100_000), Some(1_000_000), Some(90 * DAY)));
        assert_eq!(90 * DAY, 7_776_000);
    }

    #[test]
    fn migrate_refuses_zero_and_inconsistent_ceilings_and_changes_nothing() {
        let mut e = setup();
        migrate_with(&mut e, mig(Some(10), Some(20), Some(30))).unwrap();
        for m in [
            mig(Some(0), None, None),
            mig(None, Some(0), None),
            mig(None, None, Some(0)),
            mig(Some(21), None, None), // above the stored period ceiling
            mig(None, Some(9), None),  // below the stored per-tx ceiling
            mig(Some(50), Some(40), None),
        ] {
            let r = migrate_with(&mut e, m.clone());
            assert!(r.is_err(), "{m:?}");
        }
        assert_eq!(
            ceilings(&e),
            Ceilings {
                max_per_tx_cents: Some(10),
                max_per_period_cents: Some(20),
                max_lifetime_secs: Some(30),
            }
        );
    }

    #[test]
    fn migrate_can_raise_again_and_only_the_code_admin_can_migrate() {
        let mut e = setup();
        migrate_with(&mut e, mig(Some(10), Some(20), Some(30))).unwrap();
        // a delegations admin cannot migrate (they are not the code admin)
        let code2 = e.code2;
        assert!(e
            .app
            .migrate_contract(
                Addr::unchecked("admin"),
                e.addr.clone(),
                &mig(Some(99), Some(99), Some(99)),
                code2
            )
            .is_err());
        assert_eq!(ceilings(&e).max_per_tx_cents, Some(10));
        migrate_with(&mut e, mig(Some(1_000), Some(2_000), Some(3_000))).unwrap();
        assert_eq!(ceilings(&e).max_per_period_cents, Some(2_000));
        reg(&mut e, "ok", 1_000, 2_000, 3_000).unwrap();
    }

    #[test]
    fn tighten_lowers_but_never_raises_equals_zeroes_or_is_empty() {
        let mut e = setup();
        migrate_with(&mut e, mig(Some(100), Some(1_000), Some(1_000))).unwrap();
        tighten_as(&mut e, "admin", Some(50), None, Some(500)).unwrap();
        assert_eq!(
            ceilings(&e),
            Ceilings {
                max_per_tx_cents: Some(50),
                max_per_period_cents: Some(1_000), // untouched
                max_lifetime_secs: Some(500),
            }
        );
        for (t, p, l) in [
            (Some(51), None, None),    // raise
            (Some(50), None, None),    // equal
            (None, Some(1_001), None), // raise
            (None, None, Some(500)),   // equal
            (Some(0), None, None),     // zero
            (None, Some(0), None),
            (None, None, Some(0)),
            (None, None, None),               // empty
            (None, Some(40), None),           // would drop period below per-tx (50)
            (Some(10), Some(900), Some(501)), // one bad field refuses the whole message
        ] {
            assert!(
                tighten_as(&mut e, "admin", t, p, l).is_err(),
                "{t:?} {p:?} {l:?}"
            );
        }
        assert_eq!(ceilings(&e).max_per_tx_cents, Some(50));
        assert_eq!(ceilings(&e).max_per_period_cents, Some(1_000));
        assert_eq!(ceilings(&e).max_lifetime_secs, Some(500));
        // the tightened ceiling is enforced
        assert!(reg(&mut e, "x", 51, 60, 100).is_err());
        reg(&mut e, "y", 50, 60, 500).unwrap();
    }

    #[test]
    fn tighten_from_no_ceiling_sets_one_and_a_non_admin_cannot() {
        let mut e = setup();
        let m = err_text(tighten_as(&mut e, "other", Some(5), None, None));
        assert!(m.contains("unauthorized"), "{m}");
        assert_eq!(ceilings(&e), Ceilings::default());
        let r = tighten_as(&mut e, "admin", Some(5_000), None, None).unwrap();
        assert!(r.events.iter().any(|ev| ev
            .attributes
            .iter()
            .any(|a| a.key == "action" && a.value == "tighten_ceilings")));
        assert_eq!(ceilings(&e).max_per_tx_cents, Some(5_000));
        assert_eq!(ceilings(&e).max_per_period_cents, None);
        // a period ceiling below the per-tx ceiling is refused even from None
        assert!(tighten_as(&mut e, "admin", None, Some(4_999), None).is_err());
    }

    #[test]
    fn existing_delegations_are_untouched_by_ceilings() {
        let mut e = setup();
        reg(&mut e, "old", 50_000, 900_000, 365 * DAY).unwrap();
        let before: Delegation = e
            .app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Get { id: "old".into() })
            .unwrap();
        migrate_with(&mut e, mig(Some(10), Some(20), Some(30))).unwrap();
        tighten_as(&mut e, "admin", Some(5), None, None).unwrap();
        let after: Delegation = e
            .app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Get { id: "old".into() })
            .unwrap();
        assert_eq!(before, after);
        // and it can still be revoked
        e.app
            .execute_contract(
                Addr::unchecked("admin"),
                e.addr.clone(),
                &ExecuteMsg::Revoke { id: "old".into() },
                &[],
            )
            .unwrap();
    }

    #[test]
    fn legacy_state_without_a_ceilings_key_works() {
        // State exactly as the deployed code left it: cw2 version + config, no "ceilings" key.
        let mut deps = mock_dependencies();
        cw2::set_contract_version(&mut deps.storage, CONTRACT_NAME, "0.0.1").unwrap();
        CONFIG
            .save(
                &mut deps.storage,
                &Config {
                    admins: vec![Addr::unchecked("admin")],
                },
            )
            .unwrap();
        assert!(deps.storage.get(b"ceilings").is_none());
        let q: Ceilings = cosmwasm_std::from_json(
            query(deps.as_ref(), mock_env(), QueryMsg::Ceilings {}).unwrap(),
        )
        .unwrap();
        assert_eq!(q, Ceilings::default());
        let env = mock_env();
        let register = |id: &str, per_tx: u64| ExecuteMsg::Register {
            id: id.into(),
            agent: "agent".into(),
            token_hash: HASH.into(),
            caps: Caps {
                per_tx_cents: per_tx,
                per_period_cents: u64::MAX,
                period_secs: 1,
            },
            expires: env.block.time.plus_seconds(10 * 365 * DAY),
        };
        execute(
            deps.as_mut(),
            mock_env(),
            mock_info("admin", &[]),
            register("a", u64::MAX),
        )
        .unwrap();
        // migrate from the legacy state with the old `{}` body, then with ceilings
        migrate(
            deps.as_mut(),
            mock_env(),
            serde_json::from_str("{}").unwrap(),
        )
        .unwrap();
        assert!(deps.storage.get(b"ceilings").is_none());
        migrate(
            deps.as_mut(),
            mock_env(),
            mig_msg(Some(10), Some(20), Some(30)),
        )
        .unwrap();
        assert!(execute(
            deps.as_mut(),
            mock_env(),
            mock_info("admin", &[]),
            register("b", 11)
        )
        .is_err());
        // the pre-existing delegation is intact
        let d: Delegation = cosmwasm_std::from_json(
            query(deps.as_ref(), mock_env(), QueryMsg::Get { id: "a".into() }).unwrap(),
        )
        .unwrap();
        assert_eq!(d.caps.per_tx_cents, u64::MAX);
    }

    fn mig_msg(t: Option<u64>, p: Option<u64>, l: Option<u64>) -> MigrateMsg {
        MigrateMsg {
            max_per_tx_cents: t,
            max_per_period_cents: p,
            max_lifetime_secs: l,
        }
    }

    #[test]
    fn the_config_query_response_is_unchanged() {
        let mut e = setup();
        let raw = |e: &E| -> serde_json::Value {
            e.app
                .wrap()
                .query_wasm_smart(e.addr.clone(), &QueryMsg::Config {})
                .unwrap()
        };
        let expected = serde_json::json!({ "admins": ["admin"] });
        assert_eq!(raw(&e), expected);
        migrate_with(&mut e, mig(Some(1), Some(2), Some(3))).unwrap();
        tighten_as(&mut e, "admin", Some(1), None, None).unwrap_err();
        assert_eq!(raw(&e), expected);
        // the Get response shape (what the treasury reads) is unchanged too
        reg(&mut e, "g", 1, 2, 3).unwrap();
        let g: serde_json::Value = e
            .app
            .wrap()
            .query_wasm_smart(e.addr.clone(), &QueryMsg::Get { id: "g".into() })
            .unwrap();
        let mut keys: Vec<_> = g.as_object().unwrap().keys().cloned().collect();
        keys.sort();
        assert_eq!(keys, ["agent", "caps", "expires", "revoked", "token_hash"]);
    }

    #[test]
    fn a_ceiling_that_overflows_the_clock_never_binds() {
        let mut e = setup();
        migrate_with(&mut e, mig(None, None, Some(u64::MAX))).unwrap();
        reg(&mut e, "far", 1, 2, 100 * 365 * DAY).unwrap();
    }
}
