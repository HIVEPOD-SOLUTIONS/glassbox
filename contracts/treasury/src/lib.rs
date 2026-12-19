//! glassbox-treasury: holds the charity's funds and pays only against a rules-service approval,
//! within a delegation's caps, once per case. It reproduces on-chain the checks the Go gateway
//! makes, so even a fully compromised server cannot pay more than the signed limits, pay a case
//! twice, or redirect funds to an address the approval does not commit to.

// CosmWasm forbids floating point (the VM rejects any float opcode); fail the lint early.
#![deny(clippy::float_arithmetic)]

pub mod admin;
pub mod canon;
pub mod me_id;

use cosmwasm_schema::{cw_serde, QueryResponses};
#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{
    coins, from_json, to_json_binary, Addr, BankMsg, Binary, Coin, CosmosMsg, Deps, DepsMut, Env,
    Event, MessageInfo, QuerierWrapper, Response, StdError, StdResult, Timestamp, Uint128, WasmMsg,
};
use cw20::{BalanceResponse, Cw20ExecuteMsg, Cw20QueryMsg, Cw20ReceiveMsg, TokenInfoResponse};
use cw_storage_plus::{Item, Map};

use canon::ApprovalFields;

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Std(#[from] StdError),
    #[error(transparent)]
    Migrate(#[from] glassbox_common::MigrateError),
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
    #[error("this treasury holds the token {0}: deposit with that token's Send, not with funds")]
    WrongAsset(String),
    #[error("this treasury holds a native coin: it takes no token deposits")]
    NotATokenTreasury,
    #[error("only the treasury's token contract may call Receive")]
    NotTheToken,
    #[error("a token deposit must be a non-zero amount with no funds attached")]
    BadTokenDeposit,
    #[error("invalid token: {0}")]
    InvalidToken(String),
    #[error("this message takes no funds")]
    FundsNotAccepted,
    #[error("payments are paused")]
    Paused,
    #[error("unauthorized: only the admin may do this")]
    NotAdmin,
    #[error("unauthorized: only the admin or a pauser may do this")]
    NotAdminOrPauser,
    #[error("unauthorized: only the proposed admin may accept")]
    NotPendingAdmin,
    #[error("a {0} change is already pending: cancel it first")]
    PendingExists(String),
    #[error("no {0} change is pending")]
    NothingPending(String),
    #[error("not effective until {effective_at} (block time is {now})")]
    NotYetEffective { effective_at: u64, now: u64 },
    #[error("no reserve address was configured at instantiate")]
    NoReserve,
    #[error("sweep of {amount} exceeds the balance {balance}")]
    SweepExceedsBalance { balance: Uint128, amount: Uint128 },
    #[error("the reserve changed since this sweep was proposed ({proposed} then, {current} now): cancel it and propose again")]
    SweepReserveChanged { proposed: String, current: String },
    #[error("amount would exceed the treasury-wide cap")]
    GlobalCap,
    #[error("this would raise the cap or shorten its window: propose it with a delay instead")]
    WouldLoosenCap,
    #[error("{0} is not a pauser")]
    NotAPauser(String),
    #[error("ME ID check failed: the DID query was refused or failed: {0}")]
    MeIdQueryFailed(String),
    #[error("ME ID check failed: unreadable DID answer: {0}")]
    MeIdMalformed(String),
    #[error("ME ID check failed: the recipient has no ME ID")]
    MeIdNotFound,
    #[error("ME ID check failed: the answer is for {got:?}, not the recipient {expected:?}")]
    MeIdAddressMismatch { expected: String, got: String },
    #[error("ME ID check failed: the recipient's ME ID is not active")]
    MeIdNotActive,
    #[error("ME ID check failed: KYC level {level} is below the required {required}")]
    MeIdKycTooLow { level: u64, required: u8 },
    #[error(
        "ME ID check failed: the recipient's ME ID region {region:?} is not one this treasury pays"
    )]
    MeIdRegionNotAllowed { region: String },
    #[error("rate change from {current} to {proposed} exceeds the allowed {max_bps} basis points")]
    RateChangeTooLarge {
        max_bps: u32,
        current: Uint128,
        proposed: Uint128,
    },
}

#[cw_serde]
pub struct Config {
    /// The asset's name. For a native treasury it is the bank denom. For a token treasury it is the
    /// token's symbol (checked against the token at instantiate), kept for display and events.
    pub denom: String,
    /// Set when the treasury holds an MRC20 (CW20) token instead of a native coin. Absent on every
    /// treasury made before this field existed, which read back as native.
    #[serde(default)]
    pub cw20: Option<Addr>,
    /// Raw 32-byte ed25519 public key of the rules service.
    pub rules_pubkey: Binary,
    /// The glassbox-delegations contract.
    pub delegations: Addr,
    /// Token base units per US cent.
    pub units_per_cent: Uint128,
}

/// The first four fields are the original configuration. Everything after them is optional and
/// defaults to "off": with no `admin` the contract is immutable, as it was before admin controls.
#[cw_serde]
#[derive(Default)]
pub struct InstantiateMsg {
    pub denom: String,
    /// The MRC20 token contract this treasury holds. When set, `denom` must be that token's symbol,
    /// deposits arrive through the token's `Send`, and payouts and sweeps are token `Transfer`s.
    #[serde(default)]
    pub cw20: Option<String>,
    pub rules_pubkey: Binary,
    pub delegations: String,
    pub units_per_cent: Uint128,
    /// May pause/unpause, rotate the rules key, sweep to `reserve`, change caps and rate, and hand
    /// the role on. A multisig contract address works: it is just an address.
    #[serde(default)]
    pub admin: Option<String>,
    /// Addresses that may Pause (not Unpause). Requires `admin`.
    #[serde(default)]
    pub pausers: Vec<String>,
    /// The only address a sweep may pay.
    #[serde(default)]
    pub reserve: Option<String>,
    /// Seconds between proposing and applying a rules-key, rate or cap-raising change.
    #[serde(default)]
    pub delay_secs: u64,
    /// Seconds between proposing and executing a sweep.
    #[serde(default)]
    pub sweep_delay_secs: u64,
    /// Total cents payable across all delegations in `global_window_secs`.
    #[serde(default)]
    pub global_cap_cents: Option<u64>,
    #[serde(default)]
    pub global_window_secs: u64,
    /// Largest relative rate change, in basis points of the current rate. 0 = the rate is fixed.
    #[serde(default)]
    pub max_rate_change_bps: u32,
    /// When true, `Pay` refuses a recipient without an ACTIVE ME ID of at least `min_kyc`, checked
    /// on chain through the Hub's DID query. Default false.
    #[serde(default)]
    pub require_me_id: bool,
    /// 0 to 5 (the proto's KYC_LEVEL_NONE to KYC_LEVEL_FIVE). Default 1. Only used when required.
    #[serde(default)]
    pub min_kyc: Option<u8>,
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
    /// The MRC20 `Send` hook: a deposit of the treasury's token. Only the token contract may call it.
    Receive(Cw20ReceiveMsg),
    Pay {
        case_id: String,
        amount_usd: String,
        recipient: String,
        salt: Binary,
        delegation_id: String,
        approval: Approval,
    },
    /// Admin or a pauser: stop `Pay`. Deposits and queries keep working.
    Pause {},
    /// Admin only.
    Unpause {},
    ProposeRulesKey {
        pubkey: Binary,
    },
    CancelRulesKey {},
    /// Anyone, once the delay has passed.
    ApplyRulesKey {},
    ProposeSweep {
        amount: Uint128,
    },
    CancelSweep {},
    /// Anyone, once the delay has passed. Pays the reserve fixed at instantiate.
    ExecuteSweep {},
    /// Immediate, and only if it does not loosen the cap.
    SetGlobalCap {
        cap_cents: u64,
        window_secs: u64,
    },
    ProposeGlobalCap {
        cap_cents: u64,
        window_secs: u64,
    },
    ApplyGlobalCap {},
    CancelGlobalCap {},
    ProposeRate {
        units_per_cent: Uint128,
    },
    ApplyRate {},
    CancelRate {},
    /// Admin, immediate: pausers can only stop payments, so changing the list loosens nothing.
    UpdatePausers {
        add: Vec<String>,
        remove: Vec<String>,
    },
    /// The sweep destination changes only after `sweep_delay_secs`.
    ProposeReserve {
        address: String,
    },
    /// Anyone, once the delay has passed.
    ApplyReserve {},
    CancelReserve {},
    /// A change that shortens a delay waits the current (longer) delay; one that only lengthens
    /// waits the current `delay_secs`.
    ProposeDelays {
        delay_secs: u64,
        sweep_delay_secs: u64,
    },
    /// Anyone, once the delay has passed.
    ApplyDelays {},
    CancelDelays {},
    /// Whether `Pay` requires the recipient's ME ID, and the minimum KYC level; after `delay_secs`.
    /// `allowed_regions`, when not empty, limits payments to ME IDs of those Hub regions
    /// (lower-case ids, at most 16). Omitted means any region.
    ProposeMeIdPolicy {
        require: bool,
        min_kyc: u8,
        #[serde(default)]
        allowed_regions: Vec<String>,
    },
    /// Anyone, once the delay has passed.
    ApplyMeIdPolicy {},
    CancelMeIdPolicy {},
    ProposeAdmin {
        new_admin: String,
    },
    /// Sent by the proposed address.
    AcceptAdmin {},
}

/// What the `msg` of a token `Send` to the treasury says.
#[cw_serde]
pub enum ReceiveMsg {
    Deposit {
        donation_ref: String,
        program: String,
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
pub struct PausedResponse {
    pub paused: bool,
}

#[cw_serde]
pub struct GlobalSpentResponse {
    pub spent_cents: u64,
    pub cap_cents: Option<u64>,
    pub window_secs: u64,
}

#[cw_serde]
pub struct ConfigResponse {
    pub denom: String,
    pub cw20: Option<Addr>,
    pub delegations: Addr,
    pub units_per_cent: Uint128,
    pub rules_pubkey: Binary,
    pub admin: Option<Addr>,
    pub pausers: Vec<Addr>,
    pub reserve: Option<Addr>,
    pub delay_secs: u64,
    pub sweep_delay_secs: u64,
    pub global_cap_cents: Option<u64>,
    pub global_window_secs: u64,
    pub max_rate_change_bps: u32,
    pub require_me_id: bool,
    pub min_kyc: u8,
    pub allowed_regions: Vec<String>,
    pub paused: bool,
    pub pending_reserve: Option<admin::PendingReserve>,
    pub pending_delays: Option<admin::PendingDelays>,
    pub pending_me_id_policy: Option<admin::PendingMeIdPolicy>,
    pub pending_rules_key: Option<admin::PendingRulesKey>,
    pub pending_sweep: Option<admin::PendingSweep>,
    pub pending_global_cap: Option<admin::PendingGlobalCap>,
    pub pending_rate: Option<admin::PendingRate>,
    pub pending_admin: Option<Addr>,
}

#[cw_serde]
#[derive(QueryResponses)]
pub enum QueryMsg {
    #[returns(cosmwasm_std::Coin)]
    Balance {},
    #[returns(ConfigResponse)]
    Config {},
    #[returns(PausedResponse)]
    Paused {},
    #[returns(GlobalSpentResponse)]
    GlobalSpent {},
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

/// The treasury's holding of its asset, native or token, as a coin named `cfg.denom`.
pub(crate) fn asset_balance(q: &QuerierWrapper, cfg: &Config, holder: &Addr) -> StdResult<Coin> {
    match &cfg.cw20 {
        None => q.query_balance(holder, cfg.denom.clone()),
        Some(token) => {
            let b: BalanceResponse = q.query_wasm_smart(
                token,
                &Cw20QueryMsg::Balance {
                    address: holder.to_string(),
                },
            )?;
            Ok(Coin {
                denom: cfg.denom.clone(),
                amount: b.balance,
            })
        }
    }
}

/// The message that moves `units` of the treasury's asset out to `to`.
pub(crate) fn asset_send(cfg: &Config, to: &str, units: Uint128) -> StdResult<CosmosMsg> {
    Ok(match &cfg.cw20 {
        None => BankMsg::Send {
            to_address: to.to_string(),
            amount: coins(units.u128(), &cfg.denom),
        }
        .into(),
        Some(token) => WasmMsg::Execute {
            contract_addr: token.to_string(),
            msg: to_json_binary(&Cw20ExecuteMsg::Transfer {
                recipient: to.to_string(),
                amount: units,
            })?,
            funds: vec![],
        }
        .into(),
    })
}
const PAYOUTS: Map<&str, Payout> = Map::new("payouts");
/// (unix seconds, cents) per delegation, pruned as entries leave the rolling window.
const SPEND: Map<&str, Vec<(u64, u64)>> = Map::new("spend");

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
    let cw20 = match &msg.cw20 {
        None => None,
        Some(t) => {
            let token = deps.api.addr_validate(t)?;
            // A token contract answers TokenInfo; anything else is a typo or the wrong address.
            let info: TokenInfoResponse = deps
                .querier
                .query_wasm_smart(&token, &Cw20QueryMsg::TokenInfo {})
                .map_err(|e| {
                    ContractError::InvalidToken(format!("{t} did not answer TokenInfo: {e}"))
                })?;
            if info.symbol != msg.denom {
                return Err(ContractError::InvalidToken(format!(
                    "denom {:?} is not the token's symbol {:?}",
                    msg.denom, info.symbol
                )));
            }
            Some(token)
        }
    };
    let st = admin::init(
        &deps,
        msg.admin,
        msg.pausers,
        msg.reserve,
        msg.delay_secs,
        msg.sweep_delay_secs,
        msg.global_cap_cents,
        msg.global_window_secs,
        msg.max_rate_change_bps,
        msg.require_me_id,
        msg.min_kyc,
    )?;
    admin::ADMIN.save(deps.storage, &st)?;
    CONFIG.save(
        deps.storage,
        &Config {
            denom: msg.denom,
            cw20,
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
            if let Some(token) = &cfg.cw20 {
                return Err(ContractError::WrongAsset(token.to_string()));
            }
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
        ExecuteMsg::Receive(r) => {
            let cfg = CONFIG.load(deps.storage)?;
            let token = cfg.cw20.clone().ok_or(ContractError::NotATokenTreasury)?;
            if info.sender != token {
                return Err(ContractError::NotTheToken);
            }
            if !info.funds.is_empty() || r.amount.is_zero() {
                return Err(ContractError::BadTokenDeposit);
            }
            let ReceiveMsg::Deposit {
                donation_ref,
                program,
            } = from_json(&r.msg)?;
            Ok(Response::new().add_event(
                Event::new("glassbox_deposit")
                    .add_attribute("donation_ref", donation_ref)
                    .add_attribute("program", program)
                    .add_attribute("amount", r.amount)
                    .add_attribute("denom", cfg.denom)
                    .add_attribute("cw20", token)
                    .add_attribute("depositor", r.sender),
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
        admin_msg => admin::execute(deps, env, info, admin_msg),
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
    mut deps: DepsMut,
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
    let admin_state = admin::load(deps.as_ref())?;
    if admin_state.paused {
        return Err(ContractError::Paused);
    }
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
        chain_id: &env.block.chain_id,
        treasury: env.contract.address.as_str(),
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
        .map_or(true, |t| t > d.caps.per_period_cents)
    {
        return Err(ContractError::PerPeriodCap);
    }

    // 4b. The treasury-wide rolling cap, across every delegation.
    admin::check_and_record_global(&mut deps, &admin_state, secs, cents)?;

    // 5. A case is paid at most once.
    if PAYOUTS.has(deps.storage, &case_id) {
        return Err(ContractError::AlreadyPaid(case_id));
    }

    let to = deps.api.addr_validate(&recipient)?;
    let units = cfg
        .units_per_cent
        .checked_mul(Uint128::from(cents))
        .map_err(|e| ContractError::Std(e.into()))?;

    // 6. The recipient's ME ID, when the policy requires it. Last, because it is the one check
    // that calls into the chain; any failure refuses the payment (see me_id.rs).
    if admin_state.require_me_id {
        me_id::check(
            &deps.querier,
            to.as_str(),
            admin_state.min_kyc,
            &admin_state.allowed_regions,
        )?;
    }

    admin::record_spend(&mut entries, secs, cents);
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
        // A plain attribute lands in the `wasm` event, which the REST tx search can query
        // (`wasm.case_id=<id>`); the hyphenated glassbox_payout event below cannot be searched.
        .add_attribute("case_id", case_id.clone())
        .add_message(asset_send(&cfg, to.as_str(), units)?)
        .add_event({
            let ev = Event::new("glassbox_payout")
                .add_attribute("case_id", case_id)
                .add_attribute("amount", units)
                .add_attribute("denom", cfg.denom)
                .add_attribute("recipient", to);
            match &cfg.cw20 {
                Some(t) => ev.add_attribute("cw20", t),
                None => ev,
            }
        }))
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
pub fn query(deps: Deps, env: Env, msg: QueryMsg) -> StdResult<Binary> {
    match msg {
        QueryMsg::Balance {} => {
            let cfg = CONFIG.load(deps.storage)?;
            to_json_binary(&asset_balance(&deps.querier, &cfg, &env.contract.address)?)
        }
        QueryMsg::Config {} => {
            let cfg = CONFIG.load(deps.storage)?;
            let st = admin::load(deps)?;
            to_json_binary(&ConfigResponse {
                denom: cfg.denom,
                cw20: cfg.cw20,
                delegations: cfg.delegations,
                units_per_cent: cfg.units_per_cent,
                rules_pubkey: cfg.rules_pubkey,
                admin: st.admin,
                pausers: st.pausers,
                reserve: st.reserve,
                delay_secs: st.delay_secs,
                sweep_delay_secs: st.sweep_delay_secs,
                global_cap_cents: st.global_cap_cents,
                global_window_secs: st.global_window_secs,
                max_rate_change_bps: st.max_rate_change_bps,
                require_me_id: st.require_me_id,
                min_kyc: st.min_kyc,
                allowed_regions: st.allowed_regions,
                paused: st.paused,
                pending_reserve: st.pending_reserve,
                pending_delays: st.pending_delays,
                pending_me_id_policy: st.pending_me_id_policy,
                pending_rules_key: st.pending_rules_key,
                pending_sweep: st.pending_sweep,
                pending_global_cap: st.pending_global_cap,
                pending_rate: st.pending_rate,
                pending_admin: st.pending_admin,
            })
        }
        QueryMsg::Paused {} => to_json_binary(&PausedResponse {
            paused: admin::load(deps)?.paused,
        }),
        QueryMsg::GlobalSpent {} => {
            let st = admin::load(deps)?;
            let entries = admin::GLOBAL_SPEND
                .may_load(deps.storage)?
                .unwrap_or_default();
            to_json_binary(&GlobalSpentResponse {
                spent_cents: admin::global_sum(
                    &entries,
                    env.block.time.seconds(),
                    st.global_window_secs,
                ),
                cap_cents: st.global_cap_cents,
                window_secs: st.global_window_secs,
            })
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

#[cfg(test)]
mod migrate_tests {
    use super::*;
    use cosmwasm_std::testing::{mock_dependencies, mock_env, mock_info};
    use cosmwasm_std::Empty;
    use cw_multi_test::{App, Contract, ContractWrapper, Executor};

    fn init() -> InstantiateMsg {
        InstantiateMsg {
            denom: "ucc".into(),
            rules_pubkey: cosmwasm_std::Binary::from(vec![1u8; 32]),
            delegations: "deleg".into(),
            units_per_cent: cosmwasm_std::Uint128::new(1),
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
        assert_eq!(CONTRACT_NAME, "glassbox-treasury");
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
        let msg: InstantiateMsg = serde_json::from_str("{\"denom\":\"ucc\",\"rules_pubkey\":\"AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=\",\"delegations\":\"deleg\",\"units_per_cent\":\"1\"}").unwrap();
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
