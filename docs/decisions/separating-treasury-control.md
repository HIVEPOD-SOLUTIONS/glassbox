# Separating who controls the treasury

**Where things stand.** The treasury, delegations and anchor contracts are administered by a 2-of-3 multisig (`me1j8ru5a5…`, see "Admin handover to a multisig" in `docs/me-testnet.md`). Its three members are the admin, operator and deployer accounts, and **all three keys are on one machine**. So control is, in practice, one person's. Nothing below has been run: it is the plan, with what each step needs and what is missing.

The goal: no single person can pause, sweep, rotate the rules key or migrate a contract. That needs the three member keys to be held by three different people, each in KMS or an HSM they control.

## Two ways to get there

### A. Hand over the existing keys (no chain changes)

The multisig's membership is fixed at instantiation, so the three member *addresses* stay. What changes is who holds each private key.

1. Decide the three holders (for example programme lead, treasurer, an independent trustee) and which account each takes: admin, operator or deployer.
2. Each holder creates a KMS key (or HSM entry) in an account they control, then the current key material is imported or re-created for them. A raw key cannot be "moved" without being copied: do it once, in person, over a channel you trust, and then **delete every other copy**, including this machine's `~/.glassbox-testnet` files, shell history and backups.
3. The operator account also signs the anchor's checkpoints, and the admin key is a delegations admin that `chainsync` and the demo use. Moving them breaks those unless the service gets a different key first: give the anchor and chainsync their own accounts (anchor: `update-operators --add`; delegations: `update-admins --add`), then retire the old ones.
4. Prove it: a holder runs `chainctl multisig status`, a pause proposal, a vote from a second holder, and `execute`. Keep the transaction hashes.

Weakness: the keys have existed on one machine, so the new holders must trust it was never compromised. If that matters, use B.

### B. A new multisig with new keys (a real rotation)

1. Each of the three holders creates a **new** key in KMS and funds its account.
2. Instantiate a new multisig with those three members (`chainctl instantiate` with the stored multisig code id and an init message with `voters`, `threshold` 2 and `max_voting_period`). Keep the threshold above half the total weight.
3. Treasury admin: through the **old** multisig, propose `{"propose_admin":{"new_admin":"<new multisig>"}}` (`chainctl multisig propose --execute-contract $ME_TREASURY_CONTRACT --msg-file ...`), vote and execute. Then through the **new** multisig propose and execute `{"accept_admin":{}}` on the treasury. A wrong address can never accept, so the old admin keeps authority until it succeeds.
4. Delegations: through the old multisig, `update-admins --add <new multisig>`. Remove the old multisig only after payouts are proven under the new one.
5. CosmWasm admin (the right to migrate each contract): the current admin is the **old multisig contract**, so the change is a proposal of the old multisig, one per contract (treasury, delegations, anchor): `chainctl multisig propose --contract $OLD --update-admin-contract $CONTRACT --new-admin $NEW --confirm-new-admin $NEW`, a vote by a second member, then `execute`. It cannot be undone, so it refuses unless the new admin is a contract, is repeated exactly, and the old multisig is the contract's admin now. Do the treasury last.
6. Prove it with a pause and an unpause under the new multisig, then retire the old keys and destroy their copies.

## Missing, and needed before B can finish

- **`chainctl multisig propose --update-admin-contract` now exists** (step 5), with tests, and a real-chain test shows a second multisig taking the treasury's admin by a vote, the old one losing it, and the new one migrating the treasury. It has not been run against your live testnet.
- **The anchor has no admin handover message.** Its admin (operators and the log key) stays the old multisig unless the anchor is migrated to a version that adds one. Until then, B leaves the anchor under the old multisig: so rotating the log key or the operator list still needs the old members.
- **The multisig's membership is fixed and its code has no migrate**: losing two of three keys locks the treasury for good (no unpause, no sweep, no migrate). Hold each key with a backup (a second KMS key policy admin, or a sealed offline copy), and rehearse a recovery before relying on it.

## Before either path

- Ratify the values in `docs/decisions/treasury-admin.md` (delays, caps, rate bound, pausers, reserve). They are still suggestions.
- Put the reserve address under a key none of the three members holds.
- Rehearse on the testnet first, then record each transaction hash in `docs/me-testnet.md` as the earlier handover did.
