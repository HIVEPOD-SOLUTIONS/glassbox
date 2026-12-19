//! glassbox-stablecoin: a test stablecoin for the ME testnet, where no stablecoin exists.
//!
//! This is the audited cw-plus `cw20-base` 1.1.2 used unchanged through its library interface, so it
//! speaks the MRC20 spec the Meta Earth docs publish (`Transfer`, `Send` with a `Receive` hook, `Mint`,
//! `Burn`, allowances, `TokenInfo`, `Balance`). The wrapper adds only:
//!
//! * the entry points (the library has none when built with its `library` feature),
//! * instantiate checks the library does not make: a minter is required (a token nobody can mint is
//!   useless to a faucet-less testnet), a mint cap is required (an uncapped test token invites a
//!   runaway supply), and the decimals are 6, which the treasury's rate maths assumes,
//! * glassbox's own cw2 name and version, so `glassbox-common` can check a future migration.
//!
//! Nothing here makes the token worth a dollar. It is a unit of account for testing a dollar-pegged
//! payout: the minter creates it for free, so it has no value off the testnet.

#![deny(clippy::float_arithmetic)]

#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{Binary, Deps, DepsMut, Empty, Env, MessageInfo, Response, StdResult};
use cw20_base::contract as inner;
pub use cw20_base::msg::{ExecuteMsg, InstantiateMsg, QueryMsg};
pub use cw20_base::ContractError as TokenError;

/// The number of decimals every Glassbox stablecoin has: one US dollar is 1_000_000 base units, so
/// one US cent is 10_000 (the treasury's `units_per_cent`).
pub const DECIMALS: u8 = 6;

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Token(#[from] TokenError),
    #[error("{0}")]
    Std(#[from] cosmwasm_std::StdError),
    #[error(transparent)]
    Migrate(#[from] glassbox_common::MigrateError),
    #[error("decimals must be {DECIMALS}, got {0}")]
    WrongDecimals(u8),
    #[error("a minter is required")]
    NoMinter,
    #[error("a mint cap is required")]
    NoCap,
}

const NAME: &str = env!("CARGO_PKG_NAME");
const VERSION: &str = env!("CARGO_PKG_VERSION");

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    mut deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
    if msg.decimals != DECIMALS {
        return Err(ContractError::WrongDecimals(msg.decimals));
    }
    match &msg.mint {
        None => return Err(ContractError::NoMinter),
        Some(m) if m.cap.is_none() => return Err(ContractError::NoCap),
        Some(_) => {}
    }
    let res = inner::instantiate(deps.branch(), env, info, msg)?;
    glassbox_common::set_version(deps.storage, NAME, VERSION)?;
    Ok(res)
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn execute(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: ExecuteMsg,
) -> Result<Response<Empty>, ContractError> {
    Ok(inner::execute(deps, env, info, msg)?)
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, env: Env, msg: QueryMsg) -> StdResult<Binary> {
    inner::query(deps, env, msg)
}

/// Upgrades the contract to a new code id. Refuses another contract's state and any downgrade.
#[cfg_attr(not(feature = "library"), entry_point)]
pub fn migrate(
    deps: DepsMut,
    _env: Env,
    _msg: cosmwasm_std::Empty,
) -> Result<Response, ContractError> {
    glassbox_common::check_migration(deps.storage, NAME, VERSION)?;
    Ok(Response::new().add_attribute("action", "migrate"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use cosmwasm_std::{Addr, Uint128};
    use cw20::{BalanceResponse, Cw20Coin, MinterResponse, TokenInfoResponse};
    use cw_multi_test::{App, Contract, ContractWrapper, Executor};

    fn code() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(execute, instantiate, query))
    }

    fn msg(decimals: u8, mint: Option<MinterResponse>) -> InstantiateMsg {
        InstantiateMsg {
            name: "Glassbox Test Dollar".into(),
            symbol: "tUSD".into(),
            decimals,
            initial_balances: vec![Cw20Coin {
                address: "alice".into(),
                amount: Uint128::new(5_000_000),
            }],
            mint,
            marketing: None,
        }
    }

    fn minter(cap: Option<u128>) -> Option<MinterResponse> {
        Some(MinterResponse {
            minter: "issuer".into(),
            cap: cap.map(Uint128::new),
        })
    }

    fn try_deploy(app: &mut App, m: &InstantiateMsg) -> Result<Addr, anyhow::Error> {
        let id = app.store_code(code());
        app.instantiate_contract(id, Addr::unchecked("issuer"), m, &[], "tusd", None)
    }

    fn deploy(m: InstantiateMsg) -> (App, Addr) {
        let mut app = App::default();
        let a = try_deploy(&mut app, &m).unwrap();
        (app, a)
    }

    fn refused(m: InstantiateMsg) -> String {
        let mut app = App::default();
        try_deploy(&mut app, &m)
            .unwrap_err()
            .root_cause()
            .to_string()
    }

    #[test]
    fn a_capped_six_decimal_token_with_a_minter_is_made() {
        let (app, a) = deploy(msg(6, minter(Some(1_000_000_000))));
        let info: TokenInfoResponse = app
            .wrap()
            .query_wasm_smart(&a, &QueryMsg::TokenInfo {})
            .unwrap();
        assert_eq!((info.symbol.as_str(), info.decimals), ("tUSD", 6));
        let bal: BalanceResponse = app
            .wrap()
            .query_wasm_smart(
                &a,
                &QueryMsg::Balance {
                    address: "alice".into(),
                },
            )
            .unwrap();
        assert_eq!(bal.balance, Uint128::new(5_000_000));
    }

    #[test]
    fn wrong_decimals_no_minter_and_no_cap_are_refused() {
        assert!(refused(msg(8, minter(Some(10)))).contains("decimals must be 6"));
        assert!(refused(msg(6, None)).contains("minter is required"));
        assert!(refused(msg(6, minter(None))).contains("cap is required"));
    }

    #[test]
    fn only_the_minter_mints_and_never_past_the_cap() {
        let (mut app, a) = deploy(msg(6, minter(Some(6_000_000))));
        let mint = |to: &str, n: u128| ExecuteMsg::Mint {
            recipient: to.into(),
            amount: Uint128::new(n),
        };
        let e = app
            .execute_contract(Addr::unchecked("alice"), a.clone(), &mint("alice", 1), &[])
            .unwrap_err();
        assert!(e.root_cause().to_string().contains("Unauthorized"), "{e:?}");
        app.execute_contract(
            Addr::unchecked("issuer"),
            a.clone(),
            &mint("bob", 1_000_000),
            &[],
        )
        .unwrap();
        let e = app
            .execute_contract(Addr::unchecked("issuer"), a, &mint("bob", 1), &[])
            .unwrap_err();
        assert!(e.root_cause().to_string().contains("cap"), "{e:?}");
    }
}
