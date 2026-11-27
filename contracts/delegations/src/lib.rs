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
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(Delegation)]
    Get { id: String },
    #[returns(Config)]
    Config {},
}

const CONFIG: Item<Config> = Item::new("config");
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
        QueryMsg::Config {} => to_json_binary(&CONFIG.load(deps.storage)?),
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
