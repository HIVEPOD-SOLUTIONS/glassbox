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
- **The anchor needs upgrading first.** The anchor deployed on your testnet is version 0.1.0 (code checksum `4931a193…`), which has no admin handover message. Version 0.2.0 adds `ProposeAdmin` and `AcceptAdmin` (two steps, like the treasury). Do these, in order, through the OLD multisig:
  1. Store the new anchor code (`chainctl store-code`, from `contracts/artifacts/glassbox_anchor.wasm`, whose checksum is `5188f84f…` when built with `contracts/build.sh` on the pinned Rust 1.81.0; check it against your own build, never a number in a document).
  2. `chainctl multisig propose --migrate-contract $ME_ANCHOR_CONTRACT --code-id N --code-sha256 <that checksum> --msg-file migrate.json` (`migrate.json` is `{}`), a vote by a second member, `execute`. The migration keeps the operators, the log key, the admin and every anchored checkpoint.
  3. From the old multisig: `chainctl anchor propose-admin --new-admin $NEW` is for a single admin key; with a multisig admin, put `{"propose_admin":{"new_admin":"<new multisig>"}}` in a file and propose it with `chainctl multisig propose --execute-contract $ME_ANCHOR_CONTRACT --msg-file ...`, vote, execute.
  4. From the NEW multisig: propose `{"accept_admin":{}}` the same way (`--contract <new multisig>`), vote, execute. Check `chainctl anchor status`: `admin` is the new multisig and `pending_admin` is empty.
  Proven on the real chain with the real v0.1.0 code: `lib/chain/chainsim`, "an anchor deployed before the handover existed is upgraded by the multisig, then handed to a new multisig". It also checks that the old code refuses the handover, that a proposal does nothing until accepted, and that afterwards the old multisig cannot change the operators and the new one can. It has not been run against your live testnet.
- **The multisig's membership is fixed and its code has no migrate**: losing two of three keys locks the treasury for good (no unpause, no sweep, no migrate). Hold each key with a backup (a second KMS key policy admin, or a sealed offline copy), and rehearse a recovery before relying on it.

## Before either path

- Ratify the values in `docs/decisions/treasury-admin.md` (delays, caps, rate bound, pausers, reserve). They are still suggestions.
- Put the reserve address under a key none of the three members holds.
- Rehearse on the testnet first, then record each transaction hash in `docs/me-testnet.md` as the earlier handover did.
