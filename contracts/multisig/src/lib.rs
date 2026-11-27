//! glassbox-multisig: the account that holds admin authority over the other Glassbox contracts.
//!
//! This is the audited cw-plus `cw3-fixed-multisig` 1.1.2, used unchanged through its library
//! interface (same messages, same queries, same voting rules). The wrapper adds only:
//!
//! * the entry points (the library has none when built with its `library` feature),
//! * two instantiate checks the library does not make: no zero weights and no duplicate voters
//!   (a duplicate would be counted twice in the total weight while holding one vote, so a
//!   threshold could become unreachable),
//! * glassbox's own cw2 name and version, so `glassbox-common` can check a future migration.
//!
//! How it works: any voter proposes a list of `CosmosMsg`s (for example a `WasmMsg::Execute` that
//! calls the treasury's `pause`); the proposer's vote counts as a yes; other voters vote; once the
//! yes weight reaches the threshold anyone may `Execute` and the contract sends the messages as
//! itself, so the treasury sees the multisig's address as the admin. A proposal that is not
//! passed by its expiry can only be closed. Membership, weights, threshold and voting period are
//! fixed at instantiate and there is no message to change them: to change them, deploy a new
//! multisig and hand each contract's admin role to it (propose-admin / accept-admin).

#![deny(clippy::float_arithmetic)]

use std::collections::BTreeSet;

#[cfg(not(feature = "library"))]
use cosmwasm_std::entry_point;
use cosmwasm_std::{Binary, Deps, DepsMut, Empty, Env, MessageInfo, Response, StdResult};

use cw3_fixed_multisig::contract as inner;
pub use cw3_fixed_multisig::msg::{ExecuteMsg, InstantiateMsg, QueryMsg, Voter};
pub use cw3_fixed_multisig::ContractError as MultisigError;

#[derive(thiserror::Error, Debug, PartialEq)]
pub enum ContractError {
    #[error("{0}")]
    Multisig(#[from] MultisigError),
    #[error("{0}")]
    Std(#[from] cosmwasm_std::StdError),
    #[error("voter {0} has weight zero")]
    ZeroWeight(String),
    #[error("voter {0} is listed twice")]
    DuplicateVoter(String),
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
    let mut seen = BTreeSet::new();
    for v in &msg.voters {
        let a = deps.api.addr_validate(&v.addr)?;
        if v.weight == 0 {
            return Err(ContractError::ZeroWeight(v.addr.clone()));
        }
        if !seen.insert(a) {
            return Err(ContractError::DuplicateVoter(v.addr.clone()));
        }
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

#[cfg(test)]
mod tests {
    use super::*;
    use cosmwasm_std::{coin, to_json_binary, Addr, CosmosMsg, Timestamp, Uint128, WasmMsg};
    use cw3::{ProposalResponse, Status, Vote};
    use cw_multi_test::{App, AppResponse, Contract, ContractWrapper, Executor};
    use cw_utils::{Duration, Threshold};
    use glassbox_treasury as treasury;

    const DENOM: &str = "ucc";
    const PERIOD: u64 = 3_600;
    const DELAY: u64 = 86_400;

    fn multisig() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(execute, instantiate, query))
    }

    fn treasury_code() -> Box<dyn Contract<Empty>> {
        Box::new(ContractWrapper::new(
            treasury::execute,
            treasury::instantiate,
            treasury::query,
        ))
    }

    fn voters(ws: &[(&str, u64)]) -> Vec<Voter> {
        ws.iter()
            .map(|(a, w)| Voter {
                addr: a.to_string(),
                weight: *w,
            })
            .collect()
    }

    fn init_msg(ws: &[(&str, u64)], threshold: u64) -> InstantiateMsg {
        InstantiateMsg {
            voters: voters(ws),
            threshold: Threshold::AbsoluteCount { weight: threshold },
            max_voting_period: Duration::Time(PERIOD),
        }
    }

    struct T {
        app: App,
        ms: Addr,
        treasury: Addr,
    }

    /// A 2-of-3 multisig (alice, bob, carol; weight 1 each) that is the treasury's admin, with a
    /// reserve and funds, so pause, key rotation and sweep can all be exercised through it.
    fn setup(ws: &[(&str, u64)], threshold: u64) -> T {
        let mut app = App::new(|r, _, s| {
            r.bank
                .init_balance(s, &Addr::unchecked("donor"), vec![coin(1_000_000, DENOM)])
                .unwrap();
        });
        app.update_block(|b| b.time = Timestamp::from_seconds(1_800_000_000));
        let mcode = app.store_code(multisig());
        let tcode = app.store_code(treasury_code());
        let ms = app
            .instantiate_contract(
                mcode,
                Addr::unchecked("deployer"),
                &init_msg(ws, threshold),
                &[],
                "ms",
                None,
            )
            .unwrap();
        let tr = app
            .instantiate_contract(
                tcode,
                Addr::unchecked("deployer"),
                &treasury::InstantiateMsg {
                    denom: DENOM.into(),
                    rules_pubkey: vec![7u8; 32].into(),
                    delegations: "delegations".into(),
                    units_per_cent: Uint128::new(1),
                    admin: Some(ms.to_string()),
                    reserve: Some("reserve".into()),
                    delay_secs: DELAY,
                    sweep_delay_secs: DELAY,
                    ..Default::default()
                },
                &[],
                "t",
                None,
            )
            .unwrap();
        app.execute_contract(
            Addr::unchecked("donor"),
            tr.clone(),
            &treasury::ExecuteMsg::Deposit {
                donation_ref: "d".into(),
                program: "p".into(),
            },
            &[coin(10_000, DENOM)],
        )
        .unwrap();
        T {
            app,
            ms,
            treasury: tr,
        }
    }

    fn call(t: &T, m: &treasury::ExecuteMsg) -> CosmosMsg {
        WasmMsg::Execute {
            contract_addr: t.treasury.to_string(),
            msg: to_json_binary(m).unwrap(),
            funds: vec![],
        }
        .into()
    }

    fn ms_exec(t: &mut T, who: &str, m: &ExecuteMsg) -> anyhow::Result<AppResponse> {
        t.app
            .execute_contract(Addr::unchecked(who), t.ms.clone(), m, &[])
    }

    fn propose(t: &mut T, who: &str, m: &treasury::ExecuteMsg) -> anyhow::Result<u64> {
        let msg = call(t, m);
        let res = ms_exec(
            t,
            who,
            &ExecuteMsg::Propose {
                title: "t".into(),
                description: "d".into(),
                msgs: vec![msg],
                latest: None,
            },
        )?;
        let id = res
            .events
            .iter()
            .flat_map(|e| e.attributes.iter())
            .find(|a| a.key == "proposal_id")
            .unwrap()
            .value
            .parse()
            .unwrap();
        Ok(id)
    }

    fn vote(t: &mut T, who: &str, id: u64, v: Vote) -> anyhow::Result<AppResponse> {
        ms_exec(
            t,
            who,
            &ExecuteMsg::Vote {
                proposal_id: id,
                vote: v,
            },
        )
    }

    fn exec(t: &mut T, who: &str, id: u64) -> anyhow::Result<AppResponse> {
        ms_exec(t, who, &ExecuteMsg::Execute { proposal_id: id })
    }

    fn status(t: &T, id: u64) -> Status {
        let p: ProposalResponse = t
            .app
            .wrap()
            .query_wasm_smart(t.ms.clone(), &QueryMsg::Proposal { proposal_id: id })
            .unwrap();
        p.status
    }

    fn paused(t: &T) -> bool {
        let p: treasury::PausedResponse = t
            .app
            .wrap()
            .query_wasm_smart(t.treasury.clone(), &treasury::QueryMsg::Paused {})
            .unwrap();
        p.paused
    }

    fn cfg(t: &T) -> treasury::ConfigResponse {
        t.app
            .wrap()
            .query_wasm_smart(t.treasury.clone(), &treasury::QueryMsg::Config {})
            .unwrap()
    }

    fn advance(t: &mut T, secs: u64) {
        t.app.update_block(|b| b.time = b.time.plus_seconds(secs));
    }

    fn err_of<T2>(r: anyhow::Result<T2>) -> String {
        format!("{:#}", r.err().expect("expected an error").root_cause())
    }

    const THREE: &[(&str, u64)] = &[("alice", 1), ("bob", 1), ("carol", 1)];

    #[test]
    fn instantiate_checks() {
        let mut app = App::default();
        let code = app.store_code(multisig());
        let mut try_init = |m: InstantiateMsg| {
            app.instantiate_contract(code, Addr::unchecked("d"), &m, &[], "ms", None)
                .map(|_| ())
        };
        try_init(init_msg(THREE, 2)).unwrap();
        try_init(init_msg(THREE, 3)).unwrap();
        // a threshold above the total weight (unreachable), or zero
        assert!(err_of(try_init(init_msg(THREE, 4))).contains("reach"));
        assert!(err_of(try_init(init_msg(THREE, 0))).contains("zero"));
        // no voters
        assert!(err_of(try_init(init_msg(&[], 1))).contains("No voters"));
        // what the library lets through and this wrapper does not
        assert!(err_of(try_init(init_msg(&[("alice", 0), ("bob", 1)], 1))).contains("weight zero"));
        assert!(err_of(try_init(init_msg(
            &[("alice", 1), ("alice", 1), ("bob", 1)],
            3
        )))
        .contains("listed twice"));
        // an invalid address
        assert!(try_init(init_msg(&[("x", 1)], 1)).is_err());
    }

    #[test]
    fn records_its_own_name_and_version() {
        let t = setup(THREE, 2);
        let raw = t
            .app
            .wrap()
            .query_wasm_raw(t.ms.clone(), b"contract_info".to_vec())
            .unwrap()
            .expect("cw2 contract_info");
        let v: cw2::ContractVersion = cosmwasm_std::from_json(raw).unwrap();
        assert_eq!(v.contract, "glassbox-multisig");
        assert_eq!(v.version, env!("CARGO_PKG_VERSION"));
    }

    #[test]
    fn a_pause_proposed_by_one_member_does_nothing_alone() {
        let mut t = setup(THREE, 2);
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        // the proposer's vote counts, but one of two is not enough
        assert_eq!(status(&t, id), Status::Open);
        assert!(!paused(&t));
        assert!(err_of(exec(&mut t, "alice", id)).contains("must have passed"));
        assert!(!paused(&t));
        // a second yes passes it; anyone (even an outsider) may then execute
        vote(&mut t, "bob", id, Vote::Yes).unwrap();
        assert_eq!(status(&t, id), Status::Passed);
        assert!(!paused(&t), "voting alone must not execute");
        let res = exec(&mut t, "outsider", id).unwrap();
        assert!(paused(&t));
        // the treasury saw the MULTISIG as the sender of the admin action
        let ev = res
            .events
            .iter()
            .find(|e| e.ty == "wasm-glassbox_admin")
            .expect("admin event");
        assert!(ev
            .attributes
            .iter()
            .any(|a| a.key == "by" && a.value == t.ms.as_str()));
        assert_eq!(status(&t, id), Status::Executed);
        // no second execution
        assert!(err_of(exec(&mut t, "alice", id)).contains("must have passed"));
    }

    #[test]
    fn outsiders_cannot_propose_or_vote() {
        let mut t = setup(THREE, 2);
        assert!(
            err_of(propose(&mut t, "outsider", &treasury::ExecuteMsg::Pause {}))
                .contains("Unauthorized")
        );
        // not even the treasury's own admin address (the multisig) or the deployer
        for who in ["deployer", "donor"] {
            assert!(
                err_of(propose(&mut t, who, &treasury::ExecuteMsg::Pause {}))
                    .contains("Unauthorized")
            );
        }
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        assert!(err_of(vote(&mut t, "outsider", id, Vote::Yes)).contains("Unauthorized"));
        // a member cannot vote twice, and an unknown proposal is an error
        assert!(err_of(vote(&mut t, "alice", id, Vote::Yes)).contains("Already voted"));
        assert!(vote(&mut t, "bob", 99, Vote::Yes).is_err());
        assert!(!paused(&t));
    }

    #[test]
    fn a_proposal_that_misses_the_threshold_cannot_execute_and_can_be_closed() {
        let mut t = setup(THREE, 2);
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        vote(&mut t, "bob", id, Vote::No).unwrap();
        // it cannot be closed while it could still pass
        assert!(err_of(ms_exec(
            &mut t,
            "carol",
            &ExecuteMsg::Close { proposal_id: id }
        ))
        .contains("expire"));
        advance(&mut t, PERIOD + 1);
        assert_eq!(status(&t, id), Status::Rejected);
        assert!(err_of(exec(&mut t, "alice", id)).contains("must have passed"));
        assert!(err_of(vote(&mut t, "carol", id, Vote::Yes)).contains("expired"));
        ms_exec(&mut t, "outsider", &ExecuteMsg::Close { proposal_id: id }).unwrap();
        assert!(vote(&mut t, "carol", id, Vote::Yes).is_err());
        assert!(!paused(&t));
    }

    #[test]
    fn an_expired_proposal_cannot_gather_late_votes_or_execute() {
        let mut t = setup(THREE, 2);
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        advance(&mut t, PERIOD + 1);
        assert!(err_of(vote(&mut t, "bob", id, Vote::Yes)).contains("expired"));
        assert!(err_of(exec(&mut t, "bob", id)).contains("must have passed"));
        assert!(!paused(&t));
    }

    #[test]
    fn a_proposal_that_passed_in_time_may_be_executed_after_its_expiry() {
        // standard cw3 behaviour, documented rather than hidden
        let mut t = setup(THREE, 2);
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        vote(&mut t, "bob", id, Vote::Yes).unwrap();
        advance(&mut t, 10 * PERIOD);
        exec(&mut t, "anyone", id).unwrap();
        assert!(paused(&t));
    }

    #[test]
    fn a_failing_inner_message_fails_the_execution_and_it_can_be_retried() {
        let mut t = setup(THREE, 2);
        // apply_rules_key with nothing pending fails inside the treasury
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::ApplyRulesKey {}).unwrap();
        vote(&mut t, "bob", id, Vote::Yes).unwrap();
        assert!(err_of(exec(&mut t, "alice", id)).contains("no rules key change is pending"));
        // the failed execution did not consume the proposal
        assert_eq!(status(&t, id), Status::Passed);
        let id2 = propose(
            &mut t,
            "alice",
            &treasury::ExecuteMsg::ProposeRulesKey {
                pubkey: vec![9u8; 32].into(),
            },
        )
        .unwrap();
        vote(&mut t, "carol", id2, Vote::Yes).unwrap();
        exec(&mut t, "alice", id2).unwrap();
        advance(&mut t, DELAY);
        exec(&mut t, "bob", id).unwrap(); // now the same proposal succeeds
        assert_eq!(status(&t, id), Status::Executed);
        assert_eq!(cfg(&t).rules_pubkey.as_slice(), &[9u8; 32]);
    }

    #[test]
    fn rules_key_rotation_and_sweep_are_governed_by_the_multisig() {
        let mut t = setup(THREE, 2);
        // rotation: propose through the multisig, anyone applies once due
        let id = propose(
            &mut t,
            "alice",
            &treasury::ExecuteMsg::ProposeRulesKey {
                pubkey: vec![9u8; 32].into(),
            },
        )
        .unwrap();
        vote(&mut t, "bob", id, Vote::Yes).unwrap();
        exec(&mut t, "carol", id).unwrap();
        assert!(cfg(&t).pending_rules_key.is_some());
        // the treasury's own open Apply* is not a multisig matter: anyone calls it once due
        let apply = treasury::ExecuteMsg::ApplyRulesKey {};
        let early =
            t.app
                .execute_contract(Addr::unchecked("stranger"), t.treasury.clone(), &apply, &[]);
        assert!(err_of(early).contains("not effective until"));
        advance(&mut t, DELAY);
        t.app
            .execute_contract(Addr::unchecked("stranger"), t.treasury.clone(), &apply, &[])
            .unwrap();
        assert_eq!(cfg(&t).rules_pubkey.as_slice(), &[9u8; 32]);

        // sweep
        let id = propose(
            &mut t,
            "bob",
            &treasury::ExecuteMsg::ProposeSweep {
                amount: Uint128::new(4_000),
            },
        )
        .unwrap();
        vote(&mut t, "carol", id, Vote::Yes).unwrap();
        exec(&mut t, "bob", id).unwrap();
        advance(&mut t, DELAY);
        t.app
            .execute_contract(
                Addr::unchecked("stranger"),
                t.treasury.clone(),
                &treasury::ExecuteMsg::ExecuteSweep {},
                &[],
            )
            .unwrap();
        assert_eq!(
            t.app.wrap().query_balance("reserve", DENOM).unwrap().amount,
            Uint128::new(4_000)
        );
        // an outsider could never have proposed any of it directly
        let direct = t.app.execute_contract(
            Addr::unchecked("alice"),
            t.treasury.clone(),
            &treasury::ExecuteMsg::Pause {},
            &[],
        );
        assert!(
            err_of(direct).contains("admin or a pauser"),
            "a member is not the admin: only the multisig is"
        );
    }

    #[test]
    fn weights_and_threshold_decide() {
        // alice 3, bob 1, carol 1: threshold 3 means alice alone passes, bob and carol together do not
        let ws: &[(&str, u64)] = &[("alice", 3), ("bob", 1), ("carol", 1)];
        let mut t = setup(ws, 3);
        let id = propose(&mut t, "alice", &treasury::ExecuteMsg::Pause {}).unwrap();
        assert_eq!(status(&t, id), Status::Passed);
        let id2 = propose(&mut t, "bob", &treasury::ExecuteMsg::Unpause {}).unwrap();
        vote(&mut t, "carol", id2, Vote::Yes).unwrap();
        assert_eq!(status(&t, id2), Status::Open); // 2 of 3
        vote(&mut t, "alice", id2, Vote::Abstain).unwrap();
        assert_eq!(status(&t, id2), Status::Open);
    }

    #[test]
    fn a_proposal_may_carry_several_messages_and_they_all_run_or_none() {
        let mut t = setup(THREE, 2);
        let ok1 = call(&t, &treasury::ExecuteMsg::Pause {});
        let bad = call(&t, &treasury::ExecuteMsg::ApplyRate {}); // nothing pending: fails
        let id = {
            let res = ms_exec(
                &mut t,
                "alice",
                &ExecuteMsg::Propose {
                    title: "two".into(),
                    description: "".into(),
                    msgs: vec![ok1, bad],
                    latest: None,
                },
            )
            .unwrap();
            res.events
                .iter()
                .flat_map(|e| e.attributes.iter())
                .find(|a| a.key == "proposal_id")
                .unwrap()
                .value
                .parse::<u64>()
                .unwrap()
        };
        vote(&mut t, "bob", id, Vote::Yes).unwrap();
        assert!(exec(&mut t, "alice", id).is_err());
        assert!(
            !paused(&t),
            "the first message must be rolled back with the second"
        );
    }

    #[test]
    fn the_multisig_has_no_message_to_change_its_own_membership() {
        // the only messages are Propose, Vote, Execute and Close; membership is read-only
        let t = setup(THREE, 2);
        let voter: cw3::VoterResponse = t
            .app
            .wrap()
            .query_wasm_smart(
                t.ms.clone(),
                &QueryMsg::Voter {
                    address: "alice".into(),
                },
            )
            .unwrap();
        assert_eq!(voter.weight, Some(1));
        let list: cw3::VoterListResponse = t
            .app
            .wrap()
            .query_wasm_smart(
                t.ms.clone(),
                &QueryMsg::ListVoters {
                    start_after: None,
                    limit: None,
                },
            )
            .unwrap();
        assert_eq!(list.voters.len(), 3);
    }
}
