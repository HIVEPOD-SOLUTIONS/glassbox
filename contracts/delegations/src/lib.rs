//! glassbox-delegations: the on-chain registry of agent delegations. A charity admin registers an
//! agent with spending caps (integer US cents) and an expiry; the treasury reads this registry
//! before every payout. Revocation is immediate.

use cosmwasm_schema::{cw_serde, QueryResponses};
#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{
    to_json_binary, Addr, Binary, Deps, DepsMut, Env, MessageInfo, Response, StdError, StdResult,
    Timestamp,
};
use cw_storage_plus::{Item, Map};

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Std(#[from] StdError),
    #[error("unauthorized: only a charity admin may do this")]
    Unauthorized,
    #[error("delegation {0} already exists")]
    AlreadyExists(String),
    #[error("delegation {0} not found")]
    NotFound(String),
    #[error("invalid delegation: {0}")]
    Invalid(String),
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
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(Delegation)]
    Get { id: String },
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

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    deps: DepsMut,
    _env: Env,
    _info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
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

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, _env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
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
    use cosmwasm_std::testing::MockApi;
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
        let api = MockApi::default();
        let admin = api.addr_make("admin");
        let other = api.addr_make("other");
        let agent = api.addr_make("agent");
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
}
