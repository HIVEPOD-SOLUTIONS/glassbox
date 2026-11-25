# contracts

Three contracts on ME Network. **Blocked on one decision:** does your RollApp run CosmWasm
(Rust) or EVM (Solidity)? Record the answer in [docs/verify-checklist.md](../docs/verify-checklist.md),
then scaffold the matching toolchain here (cw-multi-test for CosmWasm, Foundry for EVM).

The treasury enforces the same caps as the gateway, so even a fully compromised server cannot
pay more than the signed limits or pay a case twice.

## glassbox-anchor

```
ExecuteMsg::Anchor { log_id: String, size: u64, root: HexBinary, signed_note: String }
  - only addresses in config.operators
  - require size > last.size (append-only); store; emit event "glassbox_anchor"
QueryMsg::Latest { log_id } -> { size, root, height, time }
QueryMsg::At { log_id, size } -> Option<Checkpoint>
```

## glassbox-delegations

```
ExecuteMsg::Register { id: String, agent: Addr, token_hash: HexBinary,
    caps: Caps { per_tx: Uint128, per_period: Uint128, period_secs: u64 },
    expires: Timestamp }
  - sender must be a charity admin address (linked to an ME ID)
ExecuteMsg::Revoke { id: String }        // charity admin only; immediate
QueryMsg::Get { id } -> Delegation { agent, caps, expires, revoked }
```

## glassbox-treasury

```
ExecuteMsg::Deposit { donation_ref: String, program: String }   // funds attached
ExecuteMsg::Pay { case_id: String, amount: Uint128, recipient: Addr,
    delegation_id: String, approval: Approval }                // payload + ed25519 sig
  checks:
    1. delegation exists, not revoked, not expired, sender == delegation.agent
    2. amount <= caps.per_tx and period_spent + amount <= caps.per_period
    3. ed25519_verify(approval.payload, approval.sig, config.rules_pubkey)
    4. approval.case_id == case_id, approval.amount == amount, approval.recipient == recipient
    5. approval not expired; case_id never paid before
  effects: send funds; record; emit "glassbox_payout" { case_id, amount, tx }
QueryMsg::Balance {}, QueryMsg::Payout { case_id }, QueryMsg::PeriodSpent { delegation_id }
```

## Tests required

Every treasury check, including double-pay, expiry, cap evasion by splitting, and wrong recipient.
