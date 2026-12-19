# Stablecoins on the ME testnet

The treasury can hold an MRC20 (CW20) token instead of the native coin, so a payout, a deposit and a donor's wallet are all in dollars
(one token is one US dollar) rather than in test MEC. This page says what was found about stablecoins on the ME testnet, what was built, how
to run it, and what is not done.

## What the ME testnet has (read 2026-12-18)

There is **no stablecoin on the ME Hub testnet**. What was read, so it can be checked again:

* The official developer docs (`github.com/openmetaearth/me-docs`, last updated 2026-09-14) name one token standard: **MRC20**, "a specification
  for fungible tokens based on WASM", loosely ERC20. Its messages are the CW20 ones: `Transfer`, `Send` with a `Receive` hook, `Burn`, `Mint`,
  allowances, and the queries `Balance` and `TokenInfo`. Amounts are `Uint128` and decimals are left to the UI. The docs mention no USDT, USDC or
  other stablecoin, on the testnet or the mainnet. Their MRC20 deployment guide says the chain's wasm is the old v0.43.0 (no bulk memory), which is
  why the contracts here are built with Rust 1.81.0.
* The live node (`beta-hub-1317.explorer-testnet.me`, `mechain_400-1`, `me-hub` v2.0.20) has exactly two bank denoms: `umec` and
  `ibc/E811D85E…`, whose trace is `transfer/channel-1/urax`: not a dollar token. There is no token-factory module. Bank denom metadata lists only MEC.
  Anyone may upload and instantiate wasm (`Everybody`), so a token can be deployed.
* The Hub also runs an EVM module, and one third-party project has put mock `mUSDT`/`mUSDC` ERC20 contracts on that EVM side. Those are neither official
  nor reachable from CosmWasm contracts, so they are not used.

So "support stablecoins" means two things here: the stack can hold **any** MRC20 token, and for a testnet that has none, it can deploy a **test
stablecoin** of its own. That token is a unit of account with no value off the testnet.

## What was built

| Piece | What it does |
|---|---|
| `contracts/stablecoin` (`glassbox-stablecoin` 0.1.0) | The audited cw-plus `cw20-base` 1.1.2, unchanged, behind our entry points. Six decimals, a required minter and a required mint cap, so a test token cannot be created without limits. Speaks the MRC20 messages above. |
| `contracts/treasury` 0.2.0 | New optional `cw20` in the instantiate message. With it the treasury holds that token: deposits arrive through the token's `Send` (the treasury's `Receive` hook, callable only by that token), payouts and sweeps are token `Transfer`s, `Balance` reads the token. `denom` is then the token's symbol, checked against the token's own `TokenInfo`. Every control (caps, approvals, pause, sweep delay, rate bounds, ME ID) is unchanged. Migrating an existing treasury keeps it native. |
| `lib/chain` | `Cw20TransferMsg`, `Cw20MintMsg`, `Cw20SendMsg`, `TreasuryTokenDepositMsg`, `Client.Cw20Balance`, `Client.Cw20TokenInfo`. |
| `chainctl` | `deploy` takes a `stablecoin` section (deploys the token first and instantiates the treasury over it) or `treasury.cw20` (an existing token). New `chainctl stablecoin info\|balance\|mint\|transfer`. `chainctl treasury deposit` asks the treasury what it holds and uses the token's `Send` when it holds one. |
| API | One asset layer (`services/api/asset.go`): balances, deposits and transfers work for a native coin or a token. Donor wallets, the Donate page's chain verification, the ramp (top-ups and cash-outs) and the admin reserve screen all follow the treasury's asset. |
| Web | The wallet shows the token balance and, separately, the native balance that pays fees. A shortfall names which of the two is short. The ramp and Donate copy say the token's symbol instead of MEC. |

### Fees are always the native coin

A token cannot pay the network fee, so every wallet that sends the token also needs a little native MEC (`ME_FEE_AMOUNT`, 10,000 umec per transaction
by default), unless the charity covers it (below). The API reads the fee coin from **`ME_FEE_DENOM`**, which must be set once the treasury holds a token (it is only read then; with a native
treasury the fee coin is the treasury's own coin, as before). A donor wallet holding only the token is refused with a message naming the missing fee coin
and how much.

## How to run it on the testnet

The step-by-step version, with the commands, is `docs/stablecoin-testnet-runbook.md`. In outline:

A treasury's asset is fixed when it is instantiated, so using a stablecoin means a **new treasury** (and a new delegations contract and anchor, since
`chainctl deploy` makes the three together). The existing native treasury keeps working and can be migrated as before.

1. Build and check the contracts: `contracts/build.sh` (now builds five). The treasury is about 435 KB and the stablecoin 334 KB. The testnet charges 100 gas
   per transaction byte, so give `store_code` about 60,000,000 gas and a fee of at least 1,200,000 umec in `deploy.json`; `chainctl` refuses lower.
2. Add to `deploy.json` (see `docs/me-testnet.md` for the rest):

   ```json
   "contracts": { "...": "...", "stablecoin": { "wasm": "contracts/artifacts/glassbox_stablecoin.wasm", "sha256": "<from checksums.txt>" } },
   "stablecoin": {
     "name": "Glassbox Test Dollar", "symbol": "tUSD",
     "minter": "me1<who may mint: an address, or a multisig contract>",
     "cap": "1000000000000",
     "initial_balances": [ { "address": "me1<deployer or funder>", "amount": "100000000" } ]
   },
   "treasury": { "rules_pubkey": "...", "units_per_cent": "10000" }
   ```

   `treasury.denom` is left out (it becomes the symbol) and `units_per_cent` must be `10000` (a cent is 10,000 of a six-decimal token's units). `cap` and
   `amount` are base units: `1000000` is one token, one dollar. To hold an existing token instead, leave `stablecoin` out and set `treasury.cw20` and `treasury.denom`.
3. `chainctl deploy` prints `ME_STABLECOIN_CONTRACT` and the other contract addresses. Set the new `ME_TREASURY_CONTRACT`, `ME_DELEGATIONS_CONTRACT` and
   `ME_ANCHOR_CONTRACT` on the servers, and set **`ME_FEE_DENOM=umec`** for the API.
4. Mint the test dollars the minter holds to whoever needs them: `chainctl stablecoin mint --to me1… --amount 100000000 --yes` (signed by the minter's key in
   `ME_ADMIN_KEY_HEX`). A donor's wallet, the ramp reserve and anyone paying by `chainctl treasury deposit` all need tokens, and a little `umec` for fees from the
   faucet (https://www.mec.me/en-US/faucet gives 2 MEC a day to an address).
5. For the ramp: make the reserve as before, then send it tokens (`chainctl stablecoin transfer`) **and** some `umec` for its fees.

## Differences from a native treasury

* **One-time deposit addresses are off** while the treasury holds a token: such an address would have to be sent both the token and the fee coin. A donor account
  wallet, or a deposit made with the token's `Send` (then pasting the transaction hash), works. `GET /v1/donations/chain` reports `token_contract` and
  `gift_wallets: false`.
* **The "Give in MEC" box that signs with a key pasted into the page** is hidden: it sends native funds. The panel says to use the account wallet or `chainctl`.
* A gift is recorded only if the deposit event names the treasury's own token (`cw20`) and symbol, so a deposit in any other token is refused.

## What was and was not verified

Run: the contracts' unit and multi-test suites (treasury 129 tests including 9 for the token; stablecoin 3), the wasm artifacts against the VM's static rules, the
Go tests for the new messages, `chainctl` deploy validation and deposit, the API with a fake chain that emulates a token treasury (donor wallet payments, shortfalls,
verification of deposits, one-time addresses, ramp top-up and cash-out), and `lib/chain/chainsim`: the whole path **on the Hub's own wasmd 0.43 / wasmvm 1.4.1** (deploy
with `chainctl`, mint, deposit with the token's `Send`, a payout as a token transfer, a refused native deposit and forged `Receive`, a sweep, a payout the balance cannot
cover). The same simulator upgrades a v0.1.0 treasury (a committed build, `chainsim/testdata/glassbox_treasury_v0.1.0.wasm`) to this one through the multisig and shows it
still pays natively.

**Not run against the live testnet.** Nothing was deployed or sent to a public node. Expect to adjust gas on the first real deploy.

## Covering a donor's network fee

A wallet that holds the stablecoin still needs the native coin for each transaction. The charity can cover that so a donor needs only the stablecoin. It is
off by default and uses the **ramp reserve wallet** as the payer, so the reserve must exist and hold some native MEC (the admin screen shows its fee balance).

| `DONOR_FEE_SPONSOR` | What happens when a donor is about to pay and is short of the fee coin |
|---|---|
| (empty) | Nothing: the donor is told how much of which coin is missing. |
| `grant` | The reserve grants the wallet a **fee allowance** (cosmos feegrant, the Hub has the module). No funds move. The wallet's transactions name the reserve as fee granter and the chain charges the reserve for each fee, up to the limit. A spent or nearly expired allowance is revoked and granted afresh. |
| `drip` | The reserve sends the wallet a small amount of the fee coin. |

Limits, all set in the environment and none defaulting to unbounded: `DONOR_FEE_SPONSOR_UNITS` (a grant's limit, or a drip's size, in fee-coin base units; default 50 fees for a
grant and 20 for a drip), `DONOR_FEE_GRANT_DAYS` (how long a grant lasts, default 30, at most 365), `DONOR_FEE_SPONSOR_DAILY_UNITS` (the total sponsored in a day across all
donors; default 5,000 fees). One sponsorship per donor per hour. Each is a row in `donor_fee_sponsorships`, written before anything is sent: a stop never sends twice, and a send
that may be pending (`needs_review`) blocks another for that donor until a person looks. It only applies when the asset is not the fee coin, and never to a native treasury whose
asset is the fee coin. Fees for a cash-out are covered the same way.

What a grant risks: the reserve's native balance, up to the limit per donor and the daily total. A grant moves nothing when made, and the donor cannot use it for anything but fees
on their own transactions. Prefer `grant` (the reserve keeps the coin until a fee is actually spent); use `drip` if a chain or wallet does not support grants.

## A bank-denom stablecoin (not a token)

If the Hub later gets a stablecoin as a bank denom (an IBC `ibc/…` coin, say) no contract change is needed: the denom is plain treasury configuration. Deploy a treasury with
`treasury.denom` set to it and the right `units_per_cent` for its decimals, and set `ME_FEE_DENOM=umec`. Wallets then hold both coins, deposits carry the stablecoin as funds, and
payouts are bank sends of it. `chainctl treasury deposit` reads the treasury's denom and sends that. This is tested on the Hub's VM with a made-up `uusd` denom
(`lib/chain/chainsim/native_stablecoin_e2e_test.go`) and in the API; it has not met a real stablecoin because none exists on the testnet.

## Not done

* One-time deposit addresses for any asset that is not the fee coin, and the in-browser key wallet for it.
* Fee grants are made only by the API, for donor wallets. `chainctl feegrant` still makes them by hand for anything else.
* Nothing here has run against the live testnet.
