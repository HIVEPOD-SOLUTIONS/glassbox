//! glassbox-treasury: holds the charity's funds and pays only against a rules-service approval,
//! within a delegation's caps, once per case. It reproduces on-chain the checks the Go gateway
//! makes, so even a fully compromised server cannot pay more than the signed limits, pay a case
//! twice, or redirect funds to an address the approval does not commit to.

pub mod canon;

use cosmwasm_schema::{cw_serde, QueryResponses};
#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{
    coins, to_json_binary, Addr, BankMsg, Binary, Deps, DepsMut, Env, Event, MessageInfo, Response,
    StdError, StdResult, Timestamp, Uint128,
};
use cw_storage_plus::{Item, Map};

use canon::ApprovalFields;

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Std(#[from] StdError),
    #[error("invalid config: {0}")]
    InvalidConfig(String),
    #[error("delegation {0} not found")]
    DelegationNotFound(String),
    #[error("delegation is revoked")]
    DelegationRevoked,
    #[error("delegation has expired")]
    DelegationExpired,
    #[error("sender is not the delegated agent")]
    WrongAgent,
    #[error("invalid amount: {0}")]
    InvalidAmount(String),
    #[error("amount exceeds the per-transaction cap")]
    PerTxCap,
    #[error("amount would exceed the per-period cap")]
    PerPeriodCap,
    #[error("approval has a field that cannot be canonicalised")]
    BadApprovalEncoding,
    #[error("approval signature is not valid for the rules key")]
    BadSignature,
    #[error("approval is for a different case")]
    CaseMismatch,
    #[error("approval amount differs from the requested amount")]
    AmountMismatch,
    #[error("recipient is not the one the approval commits to")]
    RecipientMismatch,
    #[error("approval has expired")]
    ApprovalExpired,
    #[error("case {0} has already been paid")]
    AlreadyPaid(String),
    #[error("send exactly one coin of denom {0}, non-zero")]
    BadFunds(String),
    #[error("this message takes no funds")]
    FundsNotAccepted,
}

#[cw_serde]
pub struct Config {
    pub denom: String,
    /// Raw 32-byte ed25519 public key of the rules service.
    pub rules_pubkey: Binary,
    /// The glassbox-delegations contract.
    pub delegations: Addr,
    /// Token base units per US cent.
    pub units_per_cent: Uint128,
}

#[cw_serde]
pub struct InstantiateMsg {
    pub denom: String,
    pub rules_pubkey: Binary,
    pub delegations: String,
    pub units_per_cent: Uint128,
}

#[cw_serde]
pub struct Approval {
    pub case_id: String,
    /// Decimal lexeme of the JSON number the rules service signed, e.g. "180" or "180.5".
    pub amount_usd: String,
    /// `sha256:` + hex(sha256(salt || recipient || case_id))
    pub recipient_commitment: String,
    pub decision_leaf: String,
    /// RFC 3339; the approval is valid up to and including this instant.
    pub expires: String,
    /// Raw 64-byte ed25519 signature over the canonical approval without `sig`.
    pub sig: Binary,
}

#[cw_serde]
#[allow(clippy::large_enum_variant)]
pub enum ExecuteMsg {
    Deposit {
        donation_ref: String,
        program: String,
    },
    Pay {
        case_id: String,
        amount_usd: String,
        recipient: String,
        salt: Binary,
        delegation_id: String,
        approval: Approval,
    },
}

#[cw_serde]
pub struct Payout {
    pub amount_cents: u64,
    pub amount: Uint128,
    pub recipient: Addr,
    pub delegation_id: String,
    pub time: Timestamp,
}

#[cw_serde]
pub struct PeriodSpentResponse {
    pub spent_cents: u64,
    pub cap_cents: u64,
    pub window_secs: u64,
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(cosmwasm_std::Coin)]
    Balance {},
    #[returns(Option<Payout>)]
    Payout { case_id: String },
    #[returns(PeriodSpentResponse)]
    PeriodSpent { delegation_id: String },
}

/// The slice of glassbox-delegations this contract reads. Mirrors its `Get` query and `Delegation`
/// response; the multi-test suite runs against the real contract so any drift fails a test.
#[cw_serde]
pub struct Caps {
    pub per_tx_cents: u64,
    pub per_period_cents: u64,
    pub period_secs: u64,
}

#[cw_serde]
pub struct Delegation {
    pub agent: Addr,
    pub token_hash: String,
    pub caps: Caps,
    pub expires: Timestamp,
    pub revoked: bool,
}

#[cw_serde]
enum DelegationQuery {
    Get { id: String },
}

const CONFIG: Item<Config> = Item::new("config");
const PAYOUTS: Map<&str, Payout> = Map::new("payouts");
/// (unix seconds, cents) per delegation, pruned as entries leave the rolling window.
const SPEND: Map<&str, Vec<(u64, u64)>> = Map::new("spend");

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn instantiate(
    deps: DepsMut,
    _env: Env,
    _info: MessageInfo,
    msg: InstantiateMsg,
) -> Result<Response, ContractError> {
    if msg.rules_pubkey.len() != 32 {
        return Err(ContractError::InvalidConfig(
            "rules_pubkey must be 32 bytes".into(),
        ));
    }
    if msg.units_per_cent.is_zero() || msg.denom.is_empty() {
        return Err(ContractError::InvalidConfig(
            "denom and units_per_cent are required".into(),
        ));
    }
    let delegations = deps.api.addr_validate(&msg.delegations)?;
    CONFIG.save(
        deps.storage,
        &Config {
            denom: msg.denom,
            rules_pubkey: msg.rules_pubkey,
            delegations,
            units_per_cent: msg.units_per_cent,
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
    match msg {
        ExecuteMsg::Deposit {
            donation_ref,
            program,
        } => {
            let cfg = CONFIG.load(deps.storage)?;
            if info.funds.len() != 1
                || info.funds[0].denom != cfg.denom
                || info.funds[0].amount.is_zero()
            {
                return Err(ContractError::BadFunds(cfg.denom));
            }
            Ok(Response::new().add_event(
                Event::new("glassbox_deposit")
                    .add_attribute("donation_ref", donation_ref)
                    .add_attribute("program", program)
                    .add_attribute("amount", info.funds[0].amount)
                    .add_attribute("denom", cfg.denom),
            ))
        }
        ExecuteMsg::Pay {
            case_id,
            amount_usd,
            recipient,
            salt,
            delegation_id,
            approval,
        } => {
            if !info.funds.is_empty() {
                return Err(ContractError::FundsNotAccepted);
            }
            pay(
                deps,
                env,
                info,
                case_id,
                amount_usd,
                recipient,
                salt,
                delegation_id,
                approval,
            )
        }
    }
}

fn window_sum(entries: &[(u64, u64)], now: u64, period: u64) -> u64 {
    entries
        .iter()
        .filter(|(t, _)| t.saturating_add(period) > now)
        .fold(0u64, |a, (_, c)| a.saturating_add(*c))
}

#[allow(clippy::too_many_arguments)]
fn pay(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    case_id: String,
    amount_usd: String,
    recipient: String,
    salt: Binary,
    delegation_id: String,
    approval: Approval,
) -> Result<Response, ContractError> {
    let cfg = CONFIG.load(deps.storage)?;
    let now = env.block.time;

    // 1. Delegation: exists, not revoked, not expired, sender is the agent.
    let d: Delegation = deps
        .querier
        .query_wasm_smart(
            cfg.delegations.clone(),
            &DelegationQuery::Get {
                id: delegation_id.clone(),
            },
        )
        .map_err(|_| ContractError::DelegationNotFound(delegation_id.clone()))?;
    if d.revoked {
        return Err(ContractError::DelegationRevoked);
    }
    if now >= d.expires {
        return Err(ContractError::DelegationExpired);
    }
    if info.sender != d.agent {
        return Err(ContractError::WrongAgent);
    }

    // 2. Approval: rules-service signature over the canonical bytes.
    let cents = canon::lexeme_to_cents(&amount_usd)
        .ok_or_else(|| ContractError::InvalidAmount(amount_usd.clone()))?;
    if cents == 0 {
        return Err(ContractError::InvalidAmount("zero".into()));
    }
    let bytes = canon::signing_bytes(&ApprovalFields {
        case_id: &approval.case_id,
        amount_usd: &approval.amount_usd,
        recipient_commitment: &approval.recipient_commitment,
        decision_leaf: &approval.decision_leaf,
        expires: &approval.expires,
    })
    .ok_or(ContractError::BadApprovalEncoding)?;
    let sig_ok = deps
        .api
        .ed25519_verify(&bytes, &approval.sig, &cfg.rules_pubkey)
        .unwrap_or(false);
    if !sig_ok {
        return Err(ContractError::BadSignature);
    }

    // 3. The approval is for this case, this amount, this recipient, and is still valid.
    if approval.case_id != case_id {
        return Err(ContractError::CaseMismatch);
    }
    if canon::lexeme_to_cents(&approval.amount_usd) != Some(cents) {
        return Err(ContractError::AmountMismatch);
    }
    if canon::recipient_commitment(&salt, &recipient, &case_id) != approval.recipient_commitment {
        return Err(ContractError::RecipientMismatch);
    }
    let (exp_s, exp_ns) =
        canon::parse_rfc3339(&approval.expires).ok_or(ContractError::ApprovalExpired)?;
    let now_s = i64::try_from(now.seconds()).map_err(|_| ContractError::ApprovalExpired)?;
    let now_ns = now.subsec_nanos() as u32;
    if (now_s, now_ns) > (exp_s, exp_ns) {
        return Err(ContractError::ApprovalExpired);
    }

    // 4. Caps: per transaction, and a rolling per-period total.
    if cents > d.caps.per_tx_cents {
        return Err(ContractError::PerTxCap);
    }
    let mut entries = SPEND
        .may_load(deps.storage, &delegation_id)?
        .unwrap_or_default();
    let secs = now.seconds();
    entries.retain(|(t, _)| t.saturating_add(d.caps.period_secs) > secs);
    let spent = window_sum(&entries, secs, d.caps.period_secs);
    if spent
        .checked_add(cents)
        .is_none_or(|t| t > d.caps.per_period_cents)
    {
        return Err(ContractError::PerPeriodCap);
    }

    // 5. A case is paid at most once.
    if PAYOUTS.has(deps.storage, &case_id) {
        return Err(ContractError::AlreadyPaid(case_id));
    }

    let to = deps.api.addr_validate(&recipient)?;
    let units = cfg
        .units_per_cent
        .checked_mul(Uint128::from(cents))
        .map_err(|e| ContractError::Std(e.into()))?;

    entries.push((secs, cents));
    SPEND.save(deps.storage, &delegation_id, &entries)?;
    PAYOUTS.save(
        deps.storage,
        &case_id,
        &Payout {
            amount_cents: cents,
            amount: units,
            recipient: to.clone(),
            delegation_id,
            time: now,
        },
    )?;
    Ok(Response::new()
        .add_message(BankMsg::Send {
            to_address: to.to_string(),
            amount: coins(units.u128(), &cfg.denom),
        })
        .add_event(
            Event::new("glassbox_payout")
                .add_attribute("case_id", case_id)
                .add_attribute("amount", units)
                .add_attribute("denom", cfg.denom)
                .add_attribute("recipient", to),
        ))
}

#[cfg_attr(not(feature = "library"), entry_point)]
pub fn query(deps: Deps, env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
        QueryMsg::Balance {} => {
            let cfg = CONFIG.load(deps.storage)?;
            to_json_binary(
                &deps
                    .querier
                    .query_balance(env.contract.address, cfg.denom)?,
            )
        }
        QueryMsg::Payout { case_id } => to_json_binary(&PAYOUTS.may_load(deps.storage, &case_id)?),
        QueryMsg::PeriodSpent { delegation_id } => {
            let cfg = CONFIG.load(deps.storage)?;
            let d: Delegation = deps.querier.query_wasm_smart(
                cfg.delegations,
                &DelegationQuery::Get {
                    id: delegation_id.clone(),
                },
            )?;
            let entries = SPEND
                .may_load(deps.storage, &delegation_id)?
                .unwrap_or_default();
            to_json_binary(&PeriodSpentResponse {
                spent_cents: window_sum(&entries, env.block.time.seconds(), d.caps.period_secs),
                cap_cents: d.caps.per_period_cents,
                window_secs: d.caps.period_secs,
            })
        }
    }
}

#[cfg(test)]
mod tests;
