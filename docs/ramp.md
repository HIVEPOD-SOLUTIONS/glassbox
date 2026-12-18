# Converting mobile money and MEC

A donor's wallet (docs/donor-accounts.md) can be topped up with mobile money and cashed out to it, at a fixed rate the charity sets. It is off unless `RAMP_MODE` is set, and needs `DONOR_ACCOUNTS=1`.

**Read this first.** Test MEC has no market, so no exchange can price it. In `float` mode the charity itself takes the other side of every order, at a rate it chooses. The mobile-money side runs through a *partner*, and the only partner built is a **simulator for a test network**. A real mobile-money collection and payout adapter (M-Pesa STK push, MTN collections, a bank partner) needs a provider account and is not in this build; nothing here pretends otherwise, and the server refuses to start in `float` mode with any partner but `simulated`. For real money use `RAMP_MODE=provider` (below).

## Two directions

* **Top-up (mobile money to MEC).** The donor gives an amount in US dollars, a currency and a mobile-money number. The page shows the price first. The partner asks the phone to approve the payment. Once it is collected, the charity's **reserve wallet** sends the MEC to the donor's wallet.
* **Cash-out (MEC to mobile money).** The donor approves with the account's **passkey** (an account with no passkey is refused). Their wallet sends the MEC to the reserve; the partner pays the mobile money to their number. If the partner cannot pay, the MEC is **refunded** to the wallet and the float is restored.

The reserve wallet only ever sends to a donor's wallet (a top-up or a refund). The donor's wallet, for this feature, sends only to the reserve, whose address comes from the database and never from a request. A donor's wallet can still pay only into the treasury and, now, the reserve.

## Rates

`1 MEC` of the treasury's coin is worth what the treasury says (`units_per_cent`, 10,000 umec a cent on the testnet). The local price is `usd * RAMP_FX_RATES[currency]`, then the spread:

* a **top-up** rounds the local amount **up** and adds `RAMP_BUY_SPREAD_BPS`;
* a **cash-out** rounds it **down** and takes off `RAMP_SELL_SPREAD_BPS`.

So rounding and spread always favour the charity's books. Rates are decimal strings (a JSON number is refused), each with an `as_of`, and an order is refused when its rate is older than `RAMP_FX_MAX_AGE_HOURS` (no default). Whole US cents only; a minimum of $1; per-order, per-donor-per-day and charity-wide-per-day limits (`RAMP_MAX_ORDER_USD` 100, `RAMP_DONOR_DAILY_USD` 300, `RAMP_GLOBAL_DAILY_USD` 3000). The page shows the exact price before anything is asked of the donor.

## The charity's books

* **Reserve wallet** (`POST /v1/ramp/reserve`, admin, once): its key is sealed by the vault like a donor's. An admin funds its address with MEC. A top-up that the reserve cannot cover is refused before the donor pays; one that runs dry afterwards waits and says so.
* **Float** (`ramp_float`, per currency, never below zero): what the charity holds to pay cash-outs with. It grows when a donor's mobile money is collected and shrinks when a cash-out is committed. An admin records real deposits and withdrawals with `POST /v1/ramp/float` (a reason is required; each change is logged with who made it) so it matches the provider account. A cash-out that the float cannot cover is refused up front.
* **Pause** (`POST /v1/ramp/pause`): stops new orders; orders already moving are finished or refunded.
* `GET /v1/ramp` shows the reserve's address and balance, the floats, and the open orders.

Every float change happens in the same transaction as the status that explains it (`ramp_float_log`), and the partner is never trusted: a collection or payout counts only when the partner is *asked* and says so.

## Orders survive a stop

Each order is a row, moved one step at a time under a per-order lock (any number of API replicas), by the person's request and by a worker every ten seconds. Nothing is sent twice: the attempt is counted before a send, a second attempt first searches the chain for the first (a transfer of exactly that amount, from the reserve to that wallet, not claimed by another order), and a chain that cannot be searched sends the order to a person (`needs_review`) rather than guessing. The mobile-money number is sealed with the vault and appears in no event, log line or chain transaction (the page shows only the last four digits).

| Top-up | |
|---|---|
| `awaiting_payment` | the phone has 15 minutes to approve; `expired` or `failed` take nothing |
| `collected` | the money is in; the reserve's send is made, and waits if the reserve is low |
| `completed` | the MEC is in the wallet |

| Cash-out | |
|---|---|
| `sending` | the wallet's transfer to the reserve; it counts only once the chain shows it |
| `received` then `paying` | the float is committed, then the partner is asked to pay (the same reference twice is the same payment) |
| `completed` | the mobile money was sent |
| `refunding` then `refunded` | the partner failed, or the float could not cover it: the MEC goes back |

## The sandbox partner (test networks only)

`RAMP_PARTNER=simulated`, and `RAMP_SANDBOX=1` unless `GLASSBOX_DEV_KEYS=1`. Every answer and the page say "test network". A top-up waits until the donor presses **Approve on my phone (test)**. A number ending `0000` is declined, and a payout to one ending `9999` fails, so the failure paths can be tried.

## Provider mode (a real ramp provider)

`RAMP_MODE=provider` holds nothing and quotes nothing. It takes a hosted checkout link, for example a provider's widget:

```
RAMP_PROVIDER_CHECKOUT_URL=https://ramp.example/buy?address={address}&usd={usd}&currency={currency}
RAMP_PROVIDER_SELL_URL=https://ramp.example/sell        # optional, a link only
```

The donor is sent to the provider with their wallet address; the provider takes their mobile money and delivers MEC to the address; the balance on the account page shows it when it arrives. **Nothing the provider says is trusted: the chain is the only proof.** Cash-out in this mode is the provider's own page (a wallet cannot be told to send to an address the provider chose: that is the one thing this feature never does). A real ramp provider also decides who may use it (KYC, countries, limits); that is theirs, not ours.

## Switching it on

```
DONOR_ACCOUNTS=1  ...(docs/donor-accounts.md)
RAMP_MODE=float
RAMP_PARTNER=simulated
RAMP_SANDBOX=1
RAMP_FX_RATES={"KES":"129.50"}
RAMP_FX_AS_OF=2026-12-18T08:00:00Z
RAMP_FX_MAX_AGE_HOURS=48
```

Then, as an admin: `POST /v1/ramp/reserve`, fund the address it returns with MEC, and `POST /v1/ramp/float` with an opening float. Refresh the rate before it goes stale. Recreate the API; the log line `api: converting mobile money and MEC is on` confirms it.

## Limits

* No real mobile-money partner is built. Adding one is a `rampPartner` implementation (`Collect`, `CollectStatus`, `Disburse`, `DisburseStatus`, keyed by the order id) with the provider's credentials, then letting `RAMP_PARTNER` name it.
* The rate is fixed by hand. Nothing here reads a market price, and none exists for test MEC.
* The reserve and the float are the charity's own money at risk: a rate that is wrong in either direction loses it. Set the spread, the limits and the float deliberately.
* A refund after a failed cash-out costs the network fee twice (once each way); the donor bears the first and the charity the second.
* Not run against the live testnet. The Go tests use a fake chain that reads the transfers the API signs.
