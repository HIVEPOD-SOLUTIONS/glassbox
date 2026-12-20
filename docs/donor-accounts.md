# Donor accounts

A donor can keep a private account. A passkey signs them in, the service makes a wallet for them, and one passkey approval pays a programme from it. Nothing in an account reaches the public log: a gift records the programme, amount and time, and is tied to an account only in the private database.

![The Donate page: give from a wallet, or sign in or create an account](screenshots/donate.png)

Off unless `DONOR_ACCOUNTS=1`. Anyone can still give without an account (a pasted transaction hash, a one-time deposit address, a card payment where one is set up).

## What a donor sees

`/account` (sidebar: Aid, My account).

* **Sign in or create an account.** A passkey is the key: no password, no email, no personal details. A name is optional and only they see it.
* **Wallet.** The address and balance, with the amount in US dollars. They fund it from any wallet or exchange. They never need the address to give: the Donate page and the account page both have *Pay from my wallet*, which is one passkey approval.
* **Gifts.** Every gift made from or added to the account, each with its tracking link (kept sealed for them), a copy button and a receipt download. A gift made earlier without an account can be added with its tracking link.
* **How you sign in.** Passkeys (add one per device, remove one), the recovery code (replace it), and an optional email.

## Paying from the wallet

1. *Begin*: the donor names a programme and an amount. The API checks the programme is open, the amount is whole cents and the wallet holds the gift plus the network fee (otherwise it answers with the shortfall and the wallet address). It issues a passkey challenge with user verification required, tied to that programme and amount.
2. *Finish*: the browser answers the challenge. The API checks the assertion against the account's passkeys (signature counter included; a counter that does not advance takes the passkey out of use). Only then does it open the wallet's key, sign a `deposit` into the treasury contract with a fresh `donation_ref`, wait for it on the chain, and record the gift from that chain transaction, exactly as it records a pasted hash.

What the approval covers is fixed in step 1; step 2 cannot change the programme or the amount. A challenge works once. The payment is written to `donor_payments` before anything is sent, one at a time per donor, so a stopped process leaves a trace; the next read of the account (`GET /v1/donor/gifts`) finishes a deposit that reached the chain but was not recorded, and marks one that never left as failed.

The wallet's key can do one thing: deposit into this charity's treasury. A stolen session or a stolen key cannot send money anywhere else.

## User verification

A passkey approval must prove the person was checked (a PIN, fingerprint or face), not just that the device was present: `DONOR_USER_VERIFICATION=required`, the default. A device that signs without checking, such as a Windows PC with no Windows Hello set up, or some password-manager passkeys, is refused with "That passkey was not accepted", and the API log says `User verification required but flag not set by authenticator`. Set `DONOR_USER_VERIFICATION=preferred` to accept it. That is weaker: whoever holds an unlocked device can approve a gift. The wallet can still only pay into the charity's treasury, so it is reasonable on a test network, not for real money.

## Who holds the key

The service. The key is made at sign-up, sealed with the vault (AES-256-GCM, the row as associated data, under a data key wrapped by KMS) and opened only to sign an approved deposit. This is custody: the service holds donors' money between funding and giving. `DONOR_ACCOUNTS=1` therefore refuses to start outside development without `GLASSBOX_KEY_PROVIDER=aws-kms`, and the account page says to keep to test amounts while this runs on a test network. Do not turn it on for real money without a decision about custody, limits and what happens to a wallet nobody can open again (there is no tool for moving a wallet's funds out; an operator would do it by hand from the sealed key).

## Signing in

| Method | When |
|---|---|
| Passkey | Always. A resident (discoverable) ES256 passkey with user verification, so sign-in needs no typing. |
| Email code | Only for an account that added a verified address, and only if `DONOR_EMAIL` is set. |
| Email-only account | Only while at least one programme has email codes switched on. Such an account can pay only those programmes until it adds a passkey. |

**Email codes are the programme's call.** On the charity dashboard an admin turns *Donor email codes* on per programme (`POST /v1/programs/{id}/donor-settings`). Where it is off, a payment to that programme needs a passkey. An account that has a passkey is always asked for the passkey, never a code, even where codes are allowed: a code in an inbox is the weaker proof, so it is only an alternative for an account with nothing stronger.

Codes are six digits, last ten minutes, work once, are given up after five wrong tries, and a single address is sent at most five an hour. Sign-in and sign-up answer the same whether or not an address is registered, and adding an address that another account holds tells that address's owner instead of the person asking. The address is sealed like an applicant's and found again through a keyed hash. Changing it needs a code at the new address and tells the old one.

Mail goes through `DONOR_EMAIL=ses` (Amazon SES, `DONOR_EMAIL_FROM` verified there, `DONOR_EMAIL_REGION` if it differs from the default region). `DONOR_EMAIL=simulator` sends nothing and is refused outside development.

## Getting back in

* **A second passkey.** The page asks for one on each device. Most passkeys also sync through iCloud, Google or a password manager, so a new phone usually just works.
* **The recovery code.** Shown once at sign-up (`GBX-XXXXX-XXXXX-XXXXX-XXXXX`, 100 random bits; only its hash is kept). Entering it adds a new passkey to the same account and wallet, ends every other session and issues a new code. It can be replaced from the account page. Anyone holding it can take the account and its wallet: keep it private.
* **A gift's payment reference.** The reference of a gift made from the account (the chain transaction hash) and its amount also add a new passkey, but **only while the wallet is empty**. A chain transaction hash is public, so for an account that holds money this path is refused, with the same answer as a wrong reference; the recovery code or a verified email is needed. For an empty account the most a stranger who knows a public hash and amount could gain is the gift history.
* **Email.** An account with a verified address signs in with a code, then adds a passkey.

Recovery attempts are limited to eight an hour for each client address.

## Notices

Two emails a donor can ask for under *My account, Email notices*. Both are off until switched on, need a verified address, and only go to it.

* **A receipt** when a gift is recorded on the account: amount, programme, the time, the chain transaction and the gift's private tracking link.
* **A note when a payout draws on their gift**: how much of that payout came from their gifts, the programme, and the same link. It never names a recipient, a case, a payout provider or a payment reference: donors learn that a payout was funded, not who got it.

A donor with no account gets nothing: no address is collected from them. Their link and the Track page are what they have.

How it works. A notice is written to `donor_notifications` in the same database transaction as the event it reports (a gift recorded; a payout marked sent, in `finishPayoutTx`), and only if the donor has that notice on at that moment. A worker (every 15 seconds, any number of replicas: each notice is taken with a row lock) sends it later. So the event never waits on the mail, a stopped process loses nothing, and a repeat sends nothing (one receipt per gift, one note per donor per payout; marking a payout sent twice is not news). At send time the worker looks again: a switch turned off, or an address removed, since the notice was written makes it `skipped`. A failed send is retried after 2, 4, 8 and 16 minutes, then marked `failed`; the donor's gift and payout are unaffected either way. Removing the email turns both switches off.

Links in the email use `DONOR_SITE_URL`, or else the first `WEBAUTHN_ORIGINS` entry (the same site). The tracking link in an email is a private capability: anyone who reads the email can open that gift's page, which is why notices are opt-in. Needs `DONOR_EMAIL=ses` (or the simulator in development).

## Tracking links

A tracking link is shown once, when a gift is first recorded, and only its hash is kept. Every thank-you screen offers:

* **Copy link**, **Download receipt** (a text file with the link, programme, amount and chain transaction) and **Save on this device** (the browser's own storage; listed on the Track page).
* **Add to my account** when the donor is signed in; the account keeps the link, sealed, so it is never lost.

For a gift made without an account whose link was lost, the Track page's *Lost your link?* takes the payment reference (the transaction hash, or the payment provider's id) and the amount and issues a new link. Every earlier link stops opening the page, since a lost link may also have been found; the public log keeps the first link's hash as the record of the gift, and an account that holds the gift keeps the new link. A transaction hash is public, so anyone who knows it and the amount could replace a donor's link: the donor then asks again, or opens the gift from their account.

## Switching it on

1. `STAFF_AUTH=passkey` (or `both`) with `WEBAUTHN_RP_ID` and `WEBAUTHN_ORIGINS`: donors use the same relying party as staff. Passkeys are bound to the domain, so changing it strands every account.
2. The chain settings (`ME_REST_URL`, `ME_TREASURY_CONTRACT`, `ME_CHAIN_ID`; `ME_FEE_AMOUNT` and `ME_GAS_LIMIT` if they differ) and a KMS-wrapped vault key.
3. `DONOR_ACCOUNTS=1` in `.env.vm`; recreate the API and the web containers. The log line `api: donor accounts are on` confirms it. Unlike gift wallets there is no watcher, so more than one API replica is fine: payments are serialised per donor in the database.
4. Optional: `DONOR_EMAIL=ses`, then switch email codes on for a programme from the dashboard.
5. Try it with a small testnet amount: create an account, send a little MEC to its address, give $1, and check the gift is on the Ledger and in *Your gifts*.

## Limits

* Nothing has been run against the live testnet; the Go tests use a fake chain that reads the transaction the API signs.
* The wallet is a plain Cosmos secp256k1 key (derivation 118), the same kind `chainctl` and the other wallets here use.
* There is no way yet for a donor to withdraw from the wallet. The money can only go to the treasury.
* Accounts, their sessions and events are charity-scoped rows with row-level security like every other table. `donor_events` records account creation, sign-ins, passkey changes, recoveries, email changes and claimed gifts, with no address or key in them.
