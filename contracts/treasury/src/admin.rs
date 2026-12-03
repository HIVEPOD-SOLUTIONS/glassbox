//! Treasury admin controls: pause (and who may pause), delayed rules-key rotation, delayed sweep to
//! a reserve whose address can itself only change after a delay, a treasury-wide rolling cap, a
//! bounded and delayed rate change, delayed changes to the delays themselves, a delayed ME ID
//! policy, and two-step admin handover.
//!
//! Everything here is optional. With no `admin` at instantiate the contract has no authority that
//! can change it, exactly as before this module existed. Every action emits one `glassbox_admin`
//! event (type `wasm-glassbox_admin` on chain): that on-chain event stream is the audit trail.
//!
//! Delays and thresholds are plain integers fixed at instantiate; no value here is a constant of
//! the contract except `MAX_BPS`.

use cosmwasm_schema::cw_serde;
use cosmwasm_std::{
    coins, Addr, BankMsg, Binary, Deps, DepsMut, Env, Event, MessageInfo, Response, StdResult,
    Uint128, Uint256,
};
use cw_storage_plus::Item;

use crate::{ContractError, ExecuteMsg as AdminMsg, CONFIG};

pub const ADMIN_EVENT: &str = "glassbox_admin";
/// Relative rate changes are measured in basis points of the current rate.
pub const MAX_BPS: u128 = 10_000;
/// No delay may be set above this (one year). A mistyped or malicious huge delay would otherwise
/// lock every delayed action for good.
pub const MAX_DELAY_SECS: u64 = 365 * 86_400;
/// At most this many addresses may hold the pause role.
pub const MAX_PAUSERS: usize = 32;
/// `min_kyc` when instantiate does not say: KYC level one.
pub const DEFAULT_MIN_KYC: u8 = 1;

fn default_min_kyc() -> u8 {
    DEFAULT_MIN_KYC
}

#[cw_serde]
pub struct PendingRulesKey {
    pub pubkey: Binary,
    pub effective_at: u64,
}

#[cw_serde]
pub struct PendingSweep {
    pub amount: Uint128,
    pub effective_at: u64,
    /// The reserve this sweep was proposed under. `None` on a sweep proposed before this field
    /// existed: that one pays whatever reserve is current, as it always did.
    #[serde(default)]
    pub reserve: Option<Addr>,
}

#[cw_serde]
pub struct PendingGlobalCap {
    pub cap_cents: u64,
    pub window_secs: u64,
    pub effective_at: u64,
}

#[cw_serde]
pub struct PendingRate {
    pub units_per_cent: Uint128,
    pub effective_at: u64,
}

#[cw_serde]
pub struct PendingReserve {
    pub address: Addr,
    pub effective_at: u64,
}

#[cw_serde]
pub struct PendingDelays {
    pub delay_secs: u64,
    pub sweep_delay_secs: u64,
    pub effective_at: u64,
}

#[cw_serde]
pub struct PendingMeIdPolicy {
    pub require: bool,
    pub min_kyc: u8,
    #[serde(default)]
    pub allowed_regions: Vec<String>,
    pub effective_at: u64,
}

#[cw_serde]
pub struct AdminState {
    pub admin: Option<Addr>,
    pub pausers: Vec<Addr>,
    pub reserve: Option<Addr>,
    pub delay_secs: u64,
    pub sweep_delay_secs: u64,
    pub global_cap_cents: Option<u64>,
    pub global_window_secs: u64,
    pub max_rate_change_bps: u32,
    pub paused: bool,
    pub pending_rules_key: Option<PendingRulesKey>,
    pub pending_sweep: Option<PendingSweep>,
    pub pending_global_cap: Option<PendingGlobalCap>,
    pub pending_rate: Option<PendingRate>,
    pub pending_admin: Option<Addr>,
    /// Added after the first release: state saved before these fields existed reads as "off".
    #[serde(default)]
    pub require_me_id: bool,
    #[serde(default = "default_min_kyc")]
    pub min_kyc: u8,
    #[serde(default)]
    pub allowed_regions: Vec<String>,
    #[serde(default)]
    pub pending_reserve: Option<PendingReserve>,
    #[serde(default)]
    pub pending_delays: Option<PendingDelays>,
    #[serde(default)]
    pub pending_me_id_policy: Option<PendingMeIdPolicy>,
}

impl Default for AdminState {
    fn default() -> Self {
        AdminState {
            admin: None,
            pausers: vec![],
            reserve: None,
            delay_secs: 0,
            sweep_delay_secs: 0,
            global_cap_cents: None,
            global_window_secs: 0,
            max_rate_change_bps: 0,
            paused: false,
            pending_rules_key: None,
            pending_sweep: None,
            pending_global_cap: None,
            pending_rate: None,
            pending_admin: None,
            require_me_id: false,
            min_kyc: DEFAULT_MIN_KYC,
            allowed_regions: vec![],
            pending_reserve: None,
            pending_delays: None,
            pending_me_id_policy: None,
        }
    }
}

/// Absent on an instance created before this module existed; that reads as "no admin".
pub const ADMIN: Item<AdminState> = Item::new("admin_state");
/// (unix seconds, cents) across ALL delegations, pruned as entries leave the rolling window.
pub const GLOBAL_SPEND: Item<Vec<(u64, u64)>> = Item::new("global_spend");

pub fn load(deps: Deps) -> StdResult<AdminState> {
    Ok(ADMIN.may_load(deps.storage)?.unwrap_or_default())
}

fn event(action: &str, by: &Addr) -> Event {
    Event::new(ADMIN_EVENT)
        .add_attribute("action", action)
        .add_attribute("by", by.as_str())
}

fn require_admin(st: &AdminState, info: &MessageInfo) -> Result<(), ContractError> {
    match &st.admin {
        Some(a) if *a == info.sender => Ok(()),
        _ => Err(ContractError::NotAdmin),
    }
}

/// Cancelling only ever removes a pending change, so the admin or any pauser may do it: a
/// compromised admin key cannot be the only party able to stop what that key proposed.
fn require_admin_or_pauser(st: &AdminState, info: &MessageInfo) -> Result<(), ContractError> {
    if st.admin.as_ref() == Some(&info.sender) || st.pausers.contains(&info.sender) {
        Ok(())
    } else {
        Err(ContractError::NotAdminOrPauser)
    }
}

fn due(env: &Env, effective_at: u64) -> Result<(), ContractError> {
    let now = env.block.time.seconds();
    if now < effective_at {
        return Err(ContractError::NotYetEffective { effective_at, now });
    }
    Ok(())
}

#[allow(clippy::too_many_arguments)]
pub fn init(
    deps: &DepsMut,
    admin: Option<String>,
    pausers: Vec<String>,
    reserve: Option<String>,
    delay_secs: u64,
    sweep_delay_secs: u64,
    global_cap_cents: Option<u64>,
    global_window_secs: u64,
    max_rate_change_bps: u32,
    require_me_id: bool,
    min_kyc: Option<u8>,
) -> Result<AdminState, ContractError> {
    let admin = admin.map(|a| deps.api.addr_validate(&a)).transpose()?;
    let pausers = pausers
        .iter()
        .map(|a| deps.api.addr_validate(a))
        .collect::<StdResult<Vec<_>>>()?;
    let reserve = reserve.map(|a| deps.api.addr_validate(&a)).transpose()?;
    if admin.is_none() && !pausers.is_empty() {
        return Err(ContractError::InvalidConfig(
            "pausers need an admin: nobody could unpause".into(),
        ));
    }
    if global_cap_cents == Some(0) {
        return Err(ContractError::InvalidConfig(
            "global_cap_cents must be above zero (use Pause to stop payments)".into(),
        ));
    }
    if global_cap_cents.is_some() && global_window_secs == 0 {
        return Err(ContractError::InvalidConfig(
            "global_window_secs is required with global_cap_cents".into(),
        ));
    }
    let min_kyc = min_kyc.unwrap_or(DEFAULT_MIN_KYC);
    check_kyc(min_kyc)?;
    // Same ceiling as for proposals. No minimum: zero delays are a deliberate testnet option.
    check_delay("delay_secs", delay_secs)?;
    check_delay("sweep_delay_secs", sweep_delay_secs)?;
    if u128::from(max_rate_change_bps) > MAX_BPS {
        return Err(ContractError::InvalidConfig(format!(
            "max_rate_change_bps may not exceed {MAX_BPS} (100%)"
        )));
    }
    if pausers.len() > MAX_PAUSERS {
        return Err(ContractError::InvalidConfig(format!(
            "at most {MAX_PAUSERS} pausers"
        )));
    }
    Ok(AdminState {
        require_me_id,
        min_kyc,
        admin,
        pausers,
        reserve,
        delay_secs,
        sweep_delay_secs,
        global_cap_cents,
        global_window_secs,
        max_rate_change_bps,
        ..Default::default()
    })
}

/// Event attribute values may not be empty.
fn list_or_none(l: &[String]) -> String {
    if l.is_empty() {
        "none".to_string()
    } else {
        l.join(",")
    }
}

/// Region ids as the Hub writes them: lower case, no spaces. A list that is too long, has an empty,
/// over-long or duplicate entry, or has anything but `a-z 0-9 _ -`, is refused rather than trimmed
/// into something the admin did not write.
/// An event attribute cannot be empty, so "no list" is written as "any".
fn regions_attr(regions: &[String]) -> String {
    if regions.is_empty() {
        "any".to_string()
    } else {
        regions.join(",")
    }
}

pub const MAX_REGIONS: usize = 16;

fn normalize_regions(regions: Vec<String>) -> Result<Vec<String>, ContractError> {
    if regions.len() > MAX_REGIONS {
        return Err(ContractError::InvalidConfig(format!(
            "at most {MAX_REGIONS} regions"
        )));
    }
    let mut out: Vec<String> = Vec::with_capacity(regions.len());
    for r in regions {
        let ok = !r.is_empty()
            && r.len() <= 64
            && r.bytes()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_' || b == b'-');
        if !ok {
            return Err(ContractError::InvalidConfig(format!(
                "region {r:?} must be 1 to 64 characters of a-z, 0-9, _ or -"
            )));
        }
        if out.contains(&r) {
            return Err(ContractError::InvalidConfig(format!(
                "region {r:?} is listed twice"
            )));
        }
        out.push(r);
    }
    Ok(out)
}

fn check_kyc(min_kyc: u8) -> Result<(), ContractError> {
    if min_kyc > crate::me_id::MAX_KYC {
        return Err(ContractError::InvalidConfig(format!(
            "min_kyc must be 0 to {}",
            crate::me_id::MAX_KYC
        )));
    }
    Ok(())
}

fn check_delay(what: &str, v: u64) -> Result<(), ContractError> {
    if v > MAX_DELAY_SECS {
        return Err(ContractError::InvalidConfig(format!(
            "{what} may not exceed {MAX_DELAY_SECS} seconds"
        )));
    }
    Ok(())
}

/// How long a change of the delays must wait. A change that SHORTENS a delay waits for the longest
/// of the delays it shortens as they stand now (so nobody can make the safety delays shorter
/// faster than the current, longer delay allows anyone to react). A change that only lengthens
/// takes effect after the current `delay_secs`.
pub fn delays_wait(cur_delay: u64, cur_sweep: u64, new_delay: u64, new_sweep: u64) -> u64 {
    let mut wait: Option<u64> = None;
    if new_delay < cur_delay {
        wait = Some(cur_delay);
    }
    if new_sweep < cur_sweep {
        wait = Some(wait.map_or(cur_sweep, |w| w.max(cur_sweep)));
    }
    wait.unwrap_or(cur_delay)
}

fn within_bounds(cur: Uint128, new: Uint128, max_bps: u32) -> Result<(), ContractError> {
    if new.is_zero() {
        return Err(ContractError::InvalidConfig(
            "units_per_cent must be above zero".into(),
        ));
    }
    let diff = if new > cur { new - cur } else { cur - new };
    let lhs = Uint256::from(diff).checked_mul(Uint256::from(MAX_BPS));
    let rhs = Uint256::from(cur).checked_mul(Uint256::from(max_bps as u128));
    match (lhs, rhs) {
        (Ok(l), Ok(r)) if l <= r => Ok(()),
        _ => Err(ContractError::RateChangeTooLarge {
            max_bps,
            current: cur,
            proposed: new,
        }),
    }
}

/// Handles every admin message. `msg` is the already-matched admin variant.
pub fn execute(
    deps: DepsMut,
    env: Env,
    info: MessageInfo,
    msg: AdminMsg,
) -> Result<Response, ContractError> {
    if !info.funds.is_empty() {
        return Err(ContractError::FundsNotAccepted);
    }
    let mut st = ADMIN.may_load(deps.storage)?.unwrap_or_default();
    let now = env.block.time.seconds();
    let ev;
    match msg {
        AdminMsg::Pause {} => {
            let allowed =
                st.admin.as_ref() == Some(&info.sender) || st.pausers.contains(&info.sender);
            if !allowed {
                return Err(ContractError::NotAdminOrPauser);
            }
            st.paused = true;
            ev = event("pause", &info.sender);
        }
        AdminMsg::Unpause {} => {
            require_admin(&st, &info)?;
            st.paused = false;
            ev = event("unpause", &info.sender);
        }
        AdminMsg::ProposeRulesKey { pubkey } => {
            require_admin(&st, &info)?;
            if pubkey.len() != 32 {
                return Err(ContractError::InvalidConfig(
                    "rules_pubkey must be 32 bytes".into(),
                ));
            }
            if st.pending_rules_key.is_some() {
                return Err(ContractError::PendingExists("rules key".into()));
            }
            let at = now.saturating_add(st.delay_secs);
            ev = event("propose_rules_key", &info.sender)
                .add_attribute("pubkey", pubkey.to_base64())
                .add_attribute("effective_at", at.to_string());
            st.pending_rules_key = Some(PendingRulesKey {
                pubkey,
                effective_at: at,
            });
        }
        AdminMsg::CancelRulesKey {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_rules_key.take().is_none() {
                return Err(ContractError::NothingPending("rules key".into()));
            }
            ev = event("cancel_rules_key", &info.sender);
        }
        AdminMsg::ApplyRulesKey {} => {
            let p = st
                .pending_rules_key
                .clone()
                .ok_or_else(|| ContractError::NothingPending("rules key".into()))?;
            due(&env, p.effective_at)?;
            let mut cfg = CONFIG.load(deps.storage)?;
            cfg.rules_pubkey = p.pubkey.clone();
            CONFIG.save(deps.storage, &cfg)?;
            st.pending_rules_key = None;
            ev = event("apply_rules_key", &info.sender)
                .add_attribute("pubkey", p.pubkey.to_base64());
        }
        AdminMsg::ProposeSweep { amount } => {
            require_admin(&st, &info)?;
            if st.reserve.is_none() {
                return Err(ContractError::NoReserve);
            }
            if amount.is_zero() {
                return Err(ContractError::InvalidAmount("zero".into()));
            }
            if st.pending_sweep.is_some() {
                return Err(ContractError::PendingExists("sweep".into()));
            }
            let at = now.saturating_add(st.sweep_delay_secs);
            ev = event("propose_sweep", &info.sender)
                .add_attribute("amount", amount)
                .add_attribute("reserve", st.reserve.clone().unwrap())
                .add_attribute("effective_at", at.to_string());
            st.pending_sweep = Some(PendingSweep {
                amount,
                effective_at: at,
                reserve: st.reserve.clone(),
            });
        }
        AdminMsg::CancelSweep {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_sweep.take().is_none() {
                return Err(ContractError::NothingPending("sweep".into()));
            }
            ev = event("cancel_sweep", &info.sender);
        }
        AdminMsg::ExecuteSweep {} => {
            let p = st
                .pending_sweep
                .clone()
                .ok_or_else(|| ContractError::NothingPending("sweep".into()))?;
            due(&env, p.effective_at)?;
            // The destination is the reserve fixed at instantiate, never the caller's choice.
            let reserve = st.reserve.clone().ok_or(ContractError::NoReserve)?;
            // A sweep is bound to the reserve it was proposed under: if the reserve changed in
            // between, the people who watched the proposal did not agree to this destination.
            if let Some(bound) = &p.reserve {
                if *bound != reserve {
                    return Err(ContractError::SweepReserveChanged {
                        proposed: bound.to_string(),
                        current: reserve.to_string(),
                    });
                }
            }
            let cfg = CONFIG.load(deps.storage)?;
            let bal = deps
                .querier
                .query_balance(env.contract.address.clone(), cfg.denom.clone())?;
            if bal.amount < p.amount {
                return Err(ContractError::SweepExceedsBalance {
                    balance: bal.amount,
                    amount: p.amount,
                });
            }
            st.pending_sweep = None;
            ADMIN.save(deps.storage, &st)?;
            return Ok(Response::new()
                .add_message(BankMsg::Send {
                    to_address: reserve.to_string(),
                    amount: coins(p.amount.u128(), &cfg.denom),
                })
                .add_event(
                    event("execute_sweep", &info.sender)
                        .add_attribute("amount", p.amount)
                        .add_attribute("denom", cfg.denom)
                        .add_attribute("reserve", reserve),
                ));
        }
        AdminMsg::SetGlobalCap {
            cap_cents,
            window_secs,
        } => {
            require_admin(&st, &info)?;
            if cap_cents == 0 || window_secs == 0 {
                return Err(ContractError::InvalidConfig(
                    "cap_cents and window_secs must be above zero".into(),
                ));
            }
            // Immediate only when nothing is loosened: no cap today (anything is tighter), or the
            // cap does not rise and the window stays the same (a longer window would need history
            // this contract has already pruned, so it goes through the delayed path).
            let tighter = match st.global_cap_cents {
                None => true,
                Some(cur) => cap_cents <= cur && window_secs == st.global_window_secs,
            };
            if !tighter {
                return Err(ContractError::WouldLoosenCap);
            }
            st.global_cap_cents = Some(cap_cents);
            st.global_window_secs = window_secs;
            ev = event("set_global_cap", &info.sender)
                .add_attribute("cap_cents", cap_cents.to_string())
                .add_attribute("window_secs", window_secs.to_string());
        }
        AdminMsg::ProposeGlobalCap {
            cap_cents,
            window_secs,
        } => {
            require_admin(&st, &info)?;
            if cap_cents == 0 || window_secs == 0 {
                return Err(ContractError::InvalidConfig(
                    "cap_cents and window_secs must be above zero".into(),
                ));
            }
            if st.pending_global_cap.is_some() {
                return Err(ContractError::PendingExists("global cap".into()));
            }
            let at = now.saturating_add(st.delay_secs);
            ev = event("propose_global_cap", &info.sender)
                .add_attribute("cap_cents", cap_cents.to_string())
                .add_attribute("window_secs", window_secs.to_string())
                .add_attribute("effective_at", at.to_string());
            st.pending_global_cap = Some(PendingGlobalCap {
                cap_cents,
                window_secs,
                effective_at: at,
            });
        }
        AdminMsg::ApplyGlobalCap {} => {
            let p = st
                .pending_global_cap
                .clone()
                .ok_or_else(|| ContractError::NothingPending("global cap".into()))?;
            due(&env, p.effective_at)?;
            st.global_cap_cents = Some(p.cap_cents);
            st.global_window_secs = p.window_secs;
            st.pending_global_cap = None;
            ev = event("apply_global_cap", &info.sender)
                .add_attribute("cap_cents", p.cap_cents.to_string())
                .add_attribute("window_secs", p.window_secs.to_string());
        }
        AdminMsg::CancelGlobalCap {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_global_cap.take().is_none() {
                return Err(ContractError::NothingPending("global cap".into()));
            }
            ev = event("cancel_global_cap", &info.sender);
        }
        AdminMsg::ProposeRate { units_per_cent } => {
            require_admin(&st, &info)?;
            if st.pending_rate.is_some() {
                return Err(ContractError::PendingExists("rate".into()));
            }
            let cur = CONFIG.load(deps.storage)?.units_per_cent;
            within_bounds(cur, units_per_cent, st.max_rate_change_bps)?;
            let at = now.saturating_add(st.delay_secs);
            ev = event("propose_rate", &info.sender)
                .add_attribute("units_per_cent", units_per_cent)
                .add_attribute("effective_at", at.to_string());
            st.pending_rate = Some(PendingRate {
                units_per_cent,
                effective_at: at,
            });
        }
        AdminMsg::ApplyRate {} => {
            let p = st
                .pending_rate
                .clone()
                .ok_or_else(|| ContractError::NothingPending("rate".into()))?;
            due(&env, p.effective_at)?;
            let mut cfg = CONFIG.load(deps.storage)?;
            // Checked again against the rate in force now, not the one at proposal time.
            within_bounds(cfg.units_per_cent, p.units_per_cent, st.max_rate_change_bps)?;
            cfg.units_per_cent = p.units_per_cent;
            CONFIG.save(deps.storage, &cfg)?;
            st.pending_rate = None;
            ev =
                event("apply_rate", &info.sender).add_attribute("units_per_cent", p.units_per_cent);
        }
        AdminMsg::CancelRate {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_rate.take().is_none() {
                return Err(ContractError::NothingPending("rate".into()));
            }
            ev = event("cancel_rate", &info.sender);
        }
        AdminMsg::ProposeAdmin { new_admin } => {
            require_admin(&st, &info)?;
            let a = deps.api.addr_validate(&new_admin)?;
            ev = event("propose_admin", &info.sender).add_attribute("new_admin", a.as_str());
            st.pending_admin = Some(a);
        }
        AdminMsg::AcceptAdmin {} => {
            match &st.pending_admin {
                Some(p) if *p == info.sender => {}
                _ => return Err(ContractError::NotPendingAdmin),
            }
            let old = st.admin.take();
            st.admin = Some(info.sender.clone());
            st.pending_admin = None;
            ev = event("accept_admin", &info.sender).add_attribute(
                "previous_admin",
                old.map_or_else(|| "none".to_string(), |a| a.to_string()),
            );
        }
        AdminMsg::UpdatePausers { add, remove } => {
            require_admin(&st, &info)?;
            if add.is_empty() && remove.is_empty() {
                return Err(ContractError::InvalidConfig(
                    "nothing to add or remove".into(),
                ));
            }
            let mut pausers = st.pausers.clone();
            for r in &remove {
                let a = deps.api.addr_validate(r)?;
                match pausers.iter().position(|p| *p == a) {
                    Some(i) => {
                        pausers.remove(i);
                    }
                    None => return Err(ContractError::NotAPauser(r.clone())),
                }
            }
            for a in &add {
                let a = deps.api.addr_validate(a)?;
                if !pausers.contains(&a) {
                    pausers.push(a);
                }
            }
            if pausers.len() > MAX_PAUSERS {
                return Err(ContractError::InvalidConfig(format!(
                    "at most {MAX_PAUSERS} pausers"
                )));
            }
            st.pausers = pausers;
            ev = event("update_pausers", &info.sender)
                .add_attribute("added", list_or_none(&add))
                .add_attribute("removed", list_or_none(&remove));
        }
        AdminMsg::ProposeReserve { address } => {
            require_admin(&st, &info)?;
            let a = deps.api.addr_validate(&address)?;
            if st.pending_reserve.is_some() {
                return Err(ContractError::PendingExists("reserve".into()));
            }
            // The sweep delay: the destination of a sweep never changes faster than a sweep can be noticed.
            let at = now.saturating_add(st.sweep_delay_secs);
            ev = event("propose_reserve", &info.sender)
                .add_attribute("reserve", a.as_str())
                .add_attribute("effective_at", at.to_string());
            st.pending_reserve = Some(PendingReserve {
                address: a,
                effective_at: at,
            });
        }
        AdminMsg::CancelReserve {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_reserve.take().is_none() {
                return Err(ContractError::NothingPending("reserve".into()));
            }
            ev = event("cancel_reserve", &info.sender);
        }
        AdminMsg::ApplyReserve {} => {
            let p = st
                .pending_reserve
                .clone()
                .ok_or_else(|| ContractError::NothingPending("reserve".into()))?;
            due(&env, p.effective_at)?;
            st.reserve = Some(p.address.clone());
            st.pending_reserve = None;
            ev = event("apply_reserve", &info.sender).add_attribute("reserve", p.address);
        }
        AdminMsg::ProposeDelays {
            delay_secs,
            sweep_delay_secs,
        } => {
            require_admin(&st, &info)?;
            check_delay("delay_secs", delay_secs)?;
            check_delay("sweep_delay_secs", sweep_delay_secs)?;
            if st.pending_delays.is_some() {
                return Err(ContractError::PendingExists("delays".into()));
            }
            let wait = delays_wait(
                st.delay_secs,
                st.sweep_delay_secs,
                delay_secs,
                sweep_delay_secs,
            );
            let at = now.saturating_add(wait);
            ev = event("propose_delays", &info.sender)
                .add_attribute("delay_secs", delay_secs.to_string())
                .add_attribute("sweep_delay_secs", sweep_delay_secs.to_string())
                .add_attribute("effective_at", at.to_string());
            st.pending_delays = Some(PendingDelays {
                delay_secs,
                sweep_delay_secs,
                effective_at: at,
            });
        }
        AdminMsg::CancelDelays {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_delays.take().is_none() {
                return Err(ContractError::NothingPending("delays".into()));
            }
            ev = event("cancel_delays", &info.sender);
        }
        AdminMsg::ApplyDelays {} => {
            let p = st
                .pending_delays
                .clone()
                .ok_or_else(|| ContractError::NothingPending("delays".into()))?;
            due(&env, p.effective_at)?;
            st.delay_secs = p.delay_secs;
            st.sweep_delay_secs = p.sweep_delay_secs;
            st.pending_delays = None;
            ev = event("apply_delays", &info.sender)
                .add_attribute("delay_secs", p.delay_secs.to_string())
                .add_attribute("sweep_delay_secs", p.sweep_delay_secs.to_string());
        }
        AdminMsg::ProposeMeIdPolicy {
            require,
            min_kyc,
            allowed_regions,
        } => {
            require_admin(&st, &info)?;
            check_kyc(min_kyc)?;
            let allowed_regions = normalize_regions(allowed_regions)?;
            if st.pending_me_id_policy.is_some() {
                return Err(ContractError::PendingExists("ME ID policy".into()));
            }
            let at = now.saturating_add(st.delay_secs);
            ev = event("propose_me_id_policy", &info.sender)
                .add_attribute("require", require.to_string())
                .add_attribute("min_kyc", min_kyc.to_string())
                .add_attribute("allowed_regions", regions_attr(&allowed_regions))
                .add_attribute("effective_at", at.to_string());
            st.pending_me_id_policy = Some(PendingMeIdPolicy {
                require,
                min_kyc,
                allowed_regions,
                effective_at: at,
            });
        }
        AdminMsg::CancelMeIdPolicy {} => {
            require_admin_or_pauser(&st, &info)?;
            if st.pending_me_id_policy.take().is_none() {
                return Err(ContractError::NothingPending("ME ID policy".into()));
            }
            ev = event("cancel_me_id_policy", &info.sender);
        }
        AdminMsg::ApplyMeIdPolicy {} => {
            let p = st
                .pending_me_id_policy
                .clone()
                .ok_or_else(|| ContractError::NothingPending("ME ID policy".into()))?;
            due(&env, p.effective_at)?;
            st.require_me_id = p.require;
            st.min_kyc = p.min_kyc;
            st.allowed_regions = p.allowed_regions.clone();
            st.pending_me_id_policy = None;
            ev = event("apply_me_id_policy", &info.sender)
                .add_attribute("require", p.require.to_string())
                .add_attribute("min_kyc", p.min_kyc.to_string())
                .add_attribute("allowed_regions", regions_attr(&p.allowed_regions));
        }
        // Deposit and Pay are routed by lib.rs and never reach here.
        AdminMsg::Deposit { .. } | AdminMsg::Pay { .. } => {
            return Err(ContractError::InvalidConfig("not an admin message".into()))
        }
    }
    ADMIN.save(deps.storage, &st)?;
    Ok(Response::new().add_event(ev))
}

/// Checks and records `cents` against the treasury-wide window; used by Pay.
pub fn check_and_record_global(
    deps: &mut DepsMut,
    st: &AdminState,
    now: u64,
    cents: u64,
) -> Result<(), ContractError> {
    let Some(cap) = st.global_cap_cents else {
        return Ok(());
    };
    // Keep the longer of the current and a proposed window, so a pending lengthening does not
    // find its history already pruned.
    let keep = st
        .pending_global_cap
        .as_ref()
        .map_or(st.global_window_secs, |p| {
            p.window_secs.max(st.global_window_secs)
        });
    let mut entries = GLOBAL_SPEND.may_load(deps.storage)?.unwrap_or_default();
    entries.retain(|(t, _)| t.saturating_add(keep) > now);
    let spent = global_sum(&entries, now, st.global_window_secs);
    if spent.checked_add(cents).map_or(true, |t| t > cap) {
        return Err(ContractError::GlobalCap);
    }
    record_spend(&mut entries, now, cents);
    GLOBAL_SPEND.save(deps.storage, &entries)?;
    Ok(())
}

/// Spend entries are coalesced into buckets this wide so the history Pay loads cannot grow with
/// every payment.
pub const SPEND_BUCKET_SECS: u64 = 3_600;

/// Records `cents` spent at `now`. The entry's time is rounded UP to the next hour, so it ages out
/// of the window later than the exact time would, never earlier: a cap is at least as strict as
/// with exact times. Entries with the same bucket time are merged (only the last can match, as
/// bucket times never decrease). Older entries with exact times stay as they are.
pub fn record_spend(entries: &mut Vec<(u64, u64)>, now: u64, cents: u64) {
    let bucket = now
        .div_ceil(SPEND_BUCKET_SECS)
        .checked_mul(SPEND_BUCKET_SECS)
        .unwrap_or(now);
    match entries.last_mut() {
        Some((t, c)) if *t == bucket => *c = c.saturating_add(cents),
        _ => entries.push((bucket, cents)),
    }
}

pub fn global_sum(entries: &[(u64, u64)], now: u64, window: u64) -> u64 {
    entries
        .iter()
        .filter(|(t, _)| t.saturating_add(window) > now)
        .fold(0u64, |a, (_, c)| a.saturating_add(*c))
}

#[cfg(test)]
pub fn within_bounds_for_test(cur: Uint128, new: Uint128, max_bps: u32) -> bool {
    within_bounds(cur, new, max_bps).is_ok()
}
