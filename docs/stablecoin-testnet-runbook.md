# Running the stablecoin treasury on the ME testnet

A runbook for the **owner**, with the owner's own funded testnet account. It deploys a test stablecoin and a new treasury over it, points the servers at them, and
walks one donor through a gift paid in the stablecoin. Read `docs/stablecoin.md` first for what this is and what it is not. **Nothing here has been run on the live
testnet**: the first run is the real test, so start with `--dry-run` and `--simulate`, and expect to adjust gas.

The chain facts this was written against were read from the live node on 2026-12-18: chain id `mechain_400-1`, `me-hub` v2.0.20, fee denom `umec`, minimum gas price
0.02 umec, **100 gas per transaction byte**, code upload open to everybody. Confirm them (`chainctl` checks the chain id itself and refuses on a mismatch).

This makes a **new** anchor, delegations and treasury (and the token): `chainctl deploy` makes the set together, and a treasury's asset cannot be changed. The existing
deployment is left alone and keeps working until you point the servers away from it.

## 0. Before you start

* The contracts built and checked: `contracts/build.sh`. It writes `contracts/artifacts/*.wasm` and `checksums.txt`. Do not deploy a build you did not make from this commit.
* A deployer account holding about **0.1 MEC** (four uploads of 1,200,000 umec and four instantiations of 16,000 umec,
  about 4.9 million umec, which is 0.049 MEC). The faucet gives 2 MEC a day: https://www.mec.me/en-US/faucet.
* Four more accounts, each a different address, each holding a little `umec` for fees: the anchor operator, the delegation admin, the minter, and the agent (these are the keys
  the deployment already uses; reuse them). The deploy needs only their **addresses**.
* The two public signing keys the deployment already uses: the log service's `LOG_SIGNER_DID` and the rules service's DID (`did:key:z…`). They are public. A new deployment is
  not a reason to change them.
* Keys for `chainctl` come from the environment (`ME_DEPLOYER_KMS_KEY`, or for a throwaway testnet key `ME_DEPLOYER_KEY_HEX`). Never put a key in a file in this repository.

```bash
export ME_REST_URL=https://beta-hub-1317.explorer-testnet.me ME_CHAIN_ID=mechain_400-1 ME_BECH32_PREFIX=me ME_FEE_DENOM=umec
export ME_EXPECT_CHAIN_ID=mechain_400-1
export ME_DEPLOYER_KEY_HEX=<throwaway testnet key, 64 hex>      # or ME_DEPLOYER_KMS_KEY
cd lib && go run ./chain/cmd/chainctl address                    # the deployer's address: fund it from the faucet
```

## 1. The config

```bash
cp deploy/stablecoin-testnet.deploy.example.json deploy/stablecoin-testnet.deploy.json   # it stays in deploy/: its wasm paths are relative to the file
```

Fill every `<PLACEHOLDER>` (the repo's test fails if one is removed from the template). Paste each file's sha256 from `contracts/artifacts/checksums.txt` over `<from contracts/…>`;
a pinned hash that does not match refuses before anything is sent.

| Placeholder | What |
|---|---|
| `<ANCHOR_OPERATOR_ADDRESS>`, `<DELEGATION_ADMIN_ADDRESS>` | the same addresses the current deployment uses |
| `<MINTER_ADDRESS>` | who may mint test dollars. For a trial, the delegation admin or the deployer. A multisig contract address works. |
| `<DEPLOYER_ADDRESS>` | gets the opening 100 test dollars (`100000000` base units, 6 decimals) |
| `<MIGRATE_ADMIN_ADDRESS>` | may migrate the contracts later. Use the multisig (`me1j8ru5a5…`) if you want the existing governance; leave `"admin"` out for immutable contracts |
| `<LOG_SIGNER_DID>`, `<RULES_SIGNER_DID>` | the two public keys above |

The treasury is deployed **without** admin controls here (no pause, sweep or caps), which is fine for a trial token but not for anything that matters. To add them, set
`treasury.admin`, `pausers`, `reserve`, `delay_secs` and `sweep_delay_secs` as in `docs/me-testnet.md`.

## 2. Deploy

```bash
cd lib
go run ./chain/cmd/chainctl deploy --config ../deploy/stablecoin-testnet.deploy.json --out ../deployment.json --expect-chain-id mechain_400-1 --dry-run     # builds and signs, sends nothing
go run ./chain/cmd/chainctl deploy --config ../deploy/stablecoin-testnet.deploy.json --out ../deployment.json --expect-chain-id mechain_400-1 --simulate    # the node's gas estimates
```

The dry run prints the plan: the chain id, the deployer's balance, the minimum gas price, whether upload is allowed and each transaction's fee. If a store step needs more
gas than 60,000,000 the simulation says so: raise `gas.store_code.gas_limit` and set the fee to at least `gas_limit × 0.02`. Then:

```bash
go run ./chain/cmd/chainctl deploy --config ../deploy/stablecoin-testnet.deploy.json --out ../deployment.json --expect-chain-id mechain_400-1 --yes
```

`deployment.json` is written after every transaction, so a failure part-way leaves the code ids and addresses made so far. It will not overwrite an existing file. At the end it
prints the addresses and an `env` block: `ME_ANCHOR_CONTRACT`, `ME_DELEGATIONS_CONTRACT`, `ME_TREASURY_CONTRACT` and **`ME_STABLECOIN_CONTRACT`**.

## 3. Check it on the chain

Read-only, no key needed beyond the rest URL:

```bash
export ME_TREASURY_CONTRACT=…  ME_STABLECOIN_CONTRACT=…            # from deployment.json
go run ./chain/cmd/chainctl treasury status                         # config.denom is tUSD and config.cw20 is the token's address
go run ./chain/cmd/chainctl stablecoin info                         # symbol tUSD, 6 decimals, total supply 100000000
```

The chain's own record of the code hash should equal `wasm_sha256` in `deployment.json` (`/cosmwasm/wasm/v1/code/<id>`).

## 4. Delegation and test dollars

Register the agent's delegation on the **new** delegations contract (the old one's registrations do not carry over), and mint:

```bash
export ME_FEE_AMOUNT=10000 ME_GAS_LIMIT=400000 ME_DELEGATIONS_CONTRACT=…  ME_ADMIN_KEY_HEX=<the delegation admin's key>
go run ./chain/cmd/chainctl register-delegation --id dlg_1 --agent-address <agent> --token-hash sha256:<hash> --per-tx-cents 50000 --per-period-cents 100000 --period-secs 86400 --expires <RFC3339> --yes
ME_ADMIN_KEY_HEX=<the minter's key> go run ./chain/cmd/chainctl stablecoin mint --to <a donor or the reserve address> --amount 100000000 --yes
```

`--token-hash` is the hash of the delegation token the gateway holds (as before). `100000000` is 100 test dollars.

## 5. Point the servers at it

On the server (`.env.vm`, see `deploy/vm.env.example`), change the four contract addresses to the new ones and add:

```
ME_FEE_DENOM=umec
DONOR_FEE_SPONSOR=grant              # donors then need only tUSD; drop this line if you would rather they hold some MEC
```

Restart the API, gateway, anchor and chainsync. Nothing is migrated: gifts already on the log stay as they are (they were MEC deposits into the old treasury), and **new**
deposits are checked against the new treasury's token. Donor wallets made earlier hold MEC and will show a `tUSD` balance of zero until they are funded.

## 6. The ramp reserve, then one gift

1. As admin, `POST /v1/ramp/reserve` (or the `/charity/ramp` screen) to make the reserve wallet. With the stablecoin it must hold **both** coins: send it some `tUSD`
   (`chainctl stablecoin transfer --to <reserve> --amount 1000000000 --yes`, or mint to it) **and** a little `umec` for fees. The `/charity/ramp` screen shows both balances. The reserve
   also pays the fee grants, so give it a few hundred thousand umec.
2. Record an opening float for the sandbox mobile money (the same screen).
3. As a donor on `/account`: create the account, then **Add funds** with the sandbox partner: the reserve sends `tUSD`. The wallet shows the `tUSD` balance and "network fees covered
   by the charity" (it will say so after the first grant).
4. Give $5 to a programme from the wallet with one passkey approval. The gift appears on the log as $5.00 and the page links to the chain transaction. The wallet's `umec` balance
   is still zero: the reserve's grant paid the fee.
5. Cash out $2 to the sandbox phone to check the way back.

What to watch: `docker compose logs api | grep "fee sponsor"` (anything printed is a sponsorship that was refused or failed, with why), and the `donor_fee_sponsorships` table
(one row per grant or drip, `status = done`).

After the gift and the payout the public pages show them: the Ledger lists the records (the Money filter has the gift and the payout), and the Network page shows the chain,
the four contracts and the newest anchor, each anchor checked against the chain in your browser.

![The Ledger](screenshots/ledger.png)

## 7. The payout agent

The gateway pays only when a payout agent asks it to, so the server runs one (`payout-agent` in `deploy/docker-compose.cd.yml`, image `glassbox-agent`, built from `agents/Dockerfile`).
It polls the gateway for signed approvals and pays each one from the treasury. It is given only its two tokens, not `.env.vm`'s database URL or internal token.

It needs two bearer tokens, both from `POST /v1/delegations` as admin (shown once, so save them in a password manager), both with the agent's `did:key`:

* `GLASSBOX_PAYOUT_TOKEN`: `{"agent_did": ..., "tools": ["treasury.pay"], "per_tx_usd": 500, "per_period_usd": 1000, "period_secs": 86400, "ttl_secs": ...}`. This one is registered on chain
  with `chainctl register-delegation` (section 4), with the same agent address and token hash.
* `GLASSBOX_PAYOUT_READER_TOKEN`: `{"agent_did": ..., "tools": ["approval.pending"], "ttl_secs": ...}`. Finding work and moving money are separate permissions. It moves no money, so it is not registered on chain.

Put both in `~/glassbox/.env.vm` on the server, then `docker compose -f docker-compose.cd.yml --env-file .env.vm up -d payout-agent`. The compose file refuses to start without them.
`docker compose ... logs -f payout-agent` prints `PAID`, `WAITING` (the recipient's identity is not verified yet) or a refusal for each case.

**What the polling records.** The agent asks the gateway for work (`approval.pending`) on a timer, `PAYOUT_POLL_SECONDS` apart (30 by default; set it to `3` for the length of a demo).
That is a read-only call, so an allowed one is **not** written to the public log: the tool's manifest (`services/gateway/tools/approval.pending.yaml`) sets `log_allowed: false`. Every check still
runs, a refused call is always recorded (`gateway.block`), and a payment (`treasury.pay`) is always recorded. Only a tool that reads and is called on a timer should ever set `log_allowed: false`.

To rotate: issue a new delegation, register the money one on chain, replace the value in `.env.vm`, and restart the agent.

## If something goes wrong

* **A payout fails with `out of gas` (code 11)**: the stablecoin payout needs a little over 400,000 gas. Set `ME_GAS_LIMIT=600000` and `ME_FEE_AMOUNT=15000` in `.env.vm`
  and recreate `api` and `gateway` (the tag and prefix are CI's: `sudo IMAGE_PREFIX=iphe TAG=<running tag> docker compose -f docker-compose.cd.yml --env-file .env.vm up -d --no-deps --force-recreate api gateway`).
  The agent retries a failed payout up to 3 times; a failed transaction changes nothing but costs its fee.
* **A store step fails with out of gas**: nothing is stored; raise the gas limit and fee and run again with a fresh `--out`.
* **Part of the deploy landed**: `deployment.json` lists what exists. The unused contracts cost nothing to leave; deploy again with a new `label_prefix`.
* **To go back**: put the old four contract addresses back in `.env.vm`, remove `ME_FEE_DENOM` and `DONOR_FEE_SPONSOR`, restart. The old treasury was never touched.
* **A donor says the fee grant did not work**: the wallet then pays its own fee if it holds `umec`; otherwise the payment is refused before anything is sent and the answer
  names the coin that is missing. A `needs_review` row in `donor_fee_sponsorships` means a send may be pending: check the transaction hash on the explorer, then set the row's
  status by hand.
