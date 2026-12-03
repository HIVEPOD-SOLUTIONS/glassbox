# Mobile-money payout rails

Glassbox pays approved grants through one of four mobile-money providers, or through the ME chain, or
through a simulator. This page is what was built, what it was built against, what could not be confirmed,
and how to run it. **M-Pesa has been run once against the Daraja sandbox** (3 December 2026, see "Verified live"
below). MTN, Flutterwave and Paystack have not been run against a real provider: there were no credentials, and
their tests use a fake that implements the shapes recorded below.

Rails: `mpesa` (Safaricom Daraja B2C), `mtn-momo` (MTN MoMo Disbursements), `flutterwave` (Transfers v3),
`paystack` (Transfers), and `simulated-async` (the simulated rail made asynchronous, for demos and the
red-team suite). `simulated` and `me` are unchanged and synchronous.

## How a payout runs

Mobile money does not settle inside the request. The provider accepts an order and the money moves later.

1. `treasury.pay` is authorised as before (Biscuit token, signed approval, args match, caps).
2. **Destination.** The gateway asks the case API for the recipient (`GET /internal/payouts/mobile-recipient`,
   internal token). It returns the phone number, salt, recipient id and the commitment's middle input, only
   for a case with an issued approval and no payout sent. The gateway recomputes
   `sha256(salt || recipient || case_id)` and refuses if it differs from the approval's commitment. Nothing
   about the destination comes from the agent.
3. **Route, currency, limits.** The number must be E.164. `PAYOUT_ROUTES` maps its prefix (longest match) to
   provider, currency and network; no route means refusal. The approval's USD amount is converted with
   `PAYOUT_FX_RATES` (exact `math/big`, rounded down, refused when stale) and checked against
   `PAYOUT_LIMITS`. All of this happens before a payout row exists, so a refusal leaves the approval spendable.
4. **One row, one request.** `reserve` creates the one payout row per decision (the API also enforces
   `PAYOUT_DAILY_CAP_USD` here, under an advisory lock). `provider/begin` opens one provider request
   (`payout_provider_events`, migration `0007`) under the row's lock; if one is already open or confirmed it
   returns it and nothing is sent. The reference sent to the provider is deterministic from the payout id and
   the attempt number. A payout the provider failed definitively can be armed again; that is a new attempt
   with a new reference.
5. **Submit** (kill switch and daily total are checked again just before). The answer is `pending`, `failed`
   (the provider refused, or nothing was sent) or `unknown` (timeout, 5xx, a duplicate-reference answer).
   The tool returns `{"status":"pending"}`. The payout row stays `pending`, the case is not marked paid and
   no `payout.sent` record exists.
6. **Settlement.** Only a status query to the provider that says the money moved, with the same amount and
   currency we sent, settles: the gateway writes `payout.sent` (once: its log index is kept on the request
   row, so a restart does not append it twice) and calls `/internal/payouts/{id}/complete`. A provider failure
   completes the payout `failed` with a reason, which frees the approval. Webhooks and the polling worker both
   end in the same code path.

State machine (persisted by the API): `initiated -> pending | failed | unknown -> confirmed | failed`.
`confirmed` and `failed` are terminal; a provider that later contradicts one sets `conflict` on the row (a
person must look) and nothing else changes. `unknown` is never retried blindly: only a status query resolves
it. `initiated` that is older than the grace period (`PAYOUT_NOTFOUND_GRACE_SECONDS`, 600) and that the
provider has no record of is failed, for the providers that can be asked by our own reference (MTN,
Flutterwave, Paystack). M-Pesa cannot (see below), so an M-Pesa request that may not have been sent stays
unknown and alerts for a person to resolve (see "Resolving a payout the provider never answered").

Unknown and pending payouts count against the period caps (the existing payout-context query sums `sent`
and `pending`) and against the daily cap.

### Webhooks are prompts, never verdicts

Each webhook is authenticated by its provider's scheme, bounded to 64 KiB, answered 200 at once, and
processed in the background. What the body says (success, amount, recipient) is ignored: the gateway looks up
which request the reference belongs to and asks the provider. Unknown references are ignored. A forged
request is answered 401 and does nothing, not even a status query.

| Path | Authentication | What happens next |
|---|---|---|
| `/webhooks/mpesa/result/{token}` and `/webhooks/mpesa/timeout/{token}` | a path token derived (HMAC) from `MPESA_CALLBACK_SECRET`, which itself appears in no URL (constant time), optional source allowlist `MPESA_CALLBACK_IPS` | a Transaction Status query is sent |
| `/webhooks/mpesa/status/{secret}/{reference}` | same; the reference is ours | the answer to that query is applied, only when its amount equals what we sent |
| `/webhooks/mtn-momo/{key}` (PUT or POST) | path key `MTN_CALLBACK_KEY` (MTN cannot add headers) | a status GET is made |
| `/webhooks/flutterwave` | `verif-hash` header equals `FLW_WEBHOOK_HASH` (constant time) | a fetch transfer is made |
| `/webhooks/paystack` | `x-paystack-signature` = hex HMAC-SHA512 of the raw body with `PAYSTACK_SECRET_KEY` (constant time) | Verify Transfer is called |
| `/webhooks/simulated-async` | `X-Sim-Signature` = HMAC-SHA256 of the body with the internal token | the simulator's status is read |

### Settlement worker

`MobileRail.Run` lists open requests from the API (`GET /internal/payouts/provider-open`) every 5 seconds and
resolves those that are due: exponential backoff from `PAYOUT_POLL_BASE_SECONDS` (15) to
`PAYOUT_POLL_CAP_SECONDS` (300) with +/-20% jitter, then, past `PAYOUT_POLL_MAX_AGE_HOURS` (24), an `ALERT`
log line and one poll per `PAYOUT_POLL_SLOW_SECONDS` (3600), indefinitely. Its state is in the API, so a
restart loses nothing and never resubmits: the worker only ever queries. It also finishes a request that was
confirmed but not settled (a crash between the two steps).

## Currency and amounts

`PAYOUT_FX_RATES` is a JSON object of decimal STRINGS, local units per 1 USD, each with an `as_of`:
`{"KES":{"rate":"129.50","as_of":"2026-11-27T08:00:00Z"}}` or `{"KES":"129.50"}` with `PAYOUT_FX_AS_OF`.
A JSON number is refused. `PAYOUT_FX_MAX_AGE_HOURS` has no default; an older rate refuses the payout.

Rounding: `local_minor = floor(usd_cents * rate * 10^exp / 100)`, then rounded down again to a multiple of the
provider's step (M-Pesa takes whole shillings: 100 minor units; the others 1). The recipient is never paid
more than the approved dollars. The rate and its `as_of` are stored with the request and the rate is in the
`payout.sent` record. Minor-unit sizes: KES, GHS, ZMW, TZS, NGN, USD, EUR have 2; UGX, RWF, XOF, XAF have 0
(UGX is 0 here, whatever a provider's own display says). A currency not in that table is a startup error.

`PAYOUT_LIMITS` (`{"mpesa:KES":{"min":"10","max":"150000"}}`, major units, decimal strings) has no defaults:
limits depend on the provider account, and the values must come from your own Safaricom, MTN, Flutterwave or
Paystack agreement.

The `payout.sent` record keeps the commitment, rail (`mobile-money`), reference and amount in USD, and adds
`provider`, `currency`, `local_amount_minor` and `fx_rate`. No phone number, no name. The size test
(`size_limits_test.go`) covers the largest legal body, about a third of the KMS limit.

## Privacy

Phone numbers exist in the API's vault and in one in-memory `Order` for the one Submit call. They are never
logged (logs carry a keyed HMAC prefix, as the SMS code does), never in errors or stored reasons (provider
text is passed through `scrub`, which replaces any run of seven or more digits), never in
`payout_provider_events`, never in `payout.sent`. Transport errors are reduced to their cause without the URL.
Tests capture the log output and the stored rows and look for the number and for every secret.

## Configuration (every credential through `lib/secrets`)

A credential `NAME` is read from the environment, or with `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager` from
the secret whose id is in `NAME_SECRET_ID` (see `docs/kms.md`). A missing value is a startup error naming the
variable. Each provider has an explicit `sandbox|production` switch with no default; Flutterwave and Paystack
also refuse a key that disagrees with the switch (`FLWSECK_TEST...` and `sk_test_` mean sandbox), and MTN
refuses `MTN_TARGET_ENV=sandbox` with production or the reverse. Base URLs can be overridden (`*_BASE_URL`);
an override must be https, or http to localhost.

General: `PAYOUT_RAIL` (`simulated` (default), `me`, `simulated-async`, or one or a comma list of `mpesa`,
`mtn-momo`, `flutterwave`, `paystack`; an unknown value is now a startup error), `PAYOUT_ROUTES`,
`PAYOUT_FX_RATES`, `PAYOUT_FX_AS_OF`, `PAYOUT_FX_MAX_AGE_HOURS`, `PAYOUT_LIMITS`, `PAYOUT_PAUSED_FILE` (kill
switch: while the file exists no payout starts, on any rail, and nothing is reserved), `PAYOUT_DAILY_CAP_USD`
(all rails, last 24 hours, sent plus pending, enforced in the API at reserve and again by the gateway before
every provider request), `PAYOUT_POLL_*` and `PAYOUT_NOTFOUND_GRACE_SECONDS` as above,
`SIMULATED_ASYNC_DELAY_MS` (1500) and `SIMULATED_ASYNC_CALLBACK_URL` (the gateway's own).

`PAYOUT_ROUTES` example (a route per phone prefix; `network` is the provider's own operator code):

    [{"prefix":"+254","provider":"mpesa","currency":"KES","network":"MPESA"},
     {"prefix":"+256","provider":"mtn-momo","currency":"UGX"},
     {"prefix":"+233","provider":"paystack","currency":"GHS","network":"MTN"}]

| Provider | Variables |
|---|---|
| M-Pesa | `MPESA_ENV`, `MPESA_CONSUMER_KEY`, `MPESA_CONSUMER_SECRET`, `MPESA_SHORTCODE`, `MPESA_INITIATOR_NAME`, `MPESA_INITIATOR_PASSWORD`, `MPESA_CERT_PATH` or `MPESA_CERT_PEM`, `MPESA_CALLBACK_BASE_URL` (the gateway's public https URL), `MPESA_CALLBACK_SECRET` (24+ characters, a URL path segment), optional `MPESA_CALLBACK_IPS`, `MPESA_BASE_URL`. **Sandbox only:** `MPESA_SECURITY_CREDENTIAL` (the base64 value the Daraja portal's "Generate Security Credential" tool makes) replaces `MPESA_INITIATOR_PASSWORD` and the certificate, for when the sandbox certificate cannot be found. It is refused with `MPESA_ENV=production` and with a certificate set; production always encrypts the password with the production certificate. |
| MTN MoMo | `MTN_ENV`, `MTN_TARGET_ENV`, `MTN_SUBSCRIPTION_KEY`, `MTN_API_USER`, `MTN_API_KEY`, optional `MTN_CALLBACK_BASE_URL` with `MTN_CALLBACK_KEY` (without them callbacks are off and polling alone settles), `MTN_BASE_URL` |
| Flutterwave | `FLW_ENV`, `FLW_SECRET_KEY`, `FLW_WEBHOOK_HASH`, `FLW_BASE_URL` |
| Paystack | `PAYSTACK_ENV`, `PAYSTACK_SECRET_KEY`, `PAYSTACK_BASE_URL` |

The `MPESA_CALLBACK_SECRET` and `MTN_CALLBACK_KEY` are part of URLs that the provider calls, so they appear in
the provider's own logs and in any reverse proxy's access log: treat them as rotatable, and do not log request
paths for `/webhooks/` at the proxy. `MPESA_CALLBACK_IPS` is checked against the connection's remote address
only (not `X-Forwarded-For`); behind a proxy, enforce the allowlist there instead.

## API endpoints added (internal token)

`GET /internal/payouts/mobile-recipient`, `POST /internal/payouts/{id}/provider/begin`,
`POST /internal/payouts/{id}/provider/update`, `GET /internal/payouts/provider-open`,
`GET /internal/payouts/provider-lookup`, `GET /internal/payouts/daily-total`; `reserve` takes an optional
`daily_cap_cents`. Migration `0007_payout_rails.sql` adds `payout_provider_events`.

## What each provider was built against

Honesty first: the Safaricom and Flutterwave developer portals are single-page apps and several Paystack and
MTN pages refused automated fetches, so for some points the only readable sources were mirrors, vendor
guides and search summaries. Every item below is marked **read** (an official page was fetched and read),
**mirror** (read in a mirror or third-party page that reproduces the official documentation) or
**unverified** (built from a search summary or from general knowledge of the API and not confirmed against
the official text). Treat anything not marked **read** as to be checked against your sandbox.

### M-Pesa (Daraja)

- OAuth: `GET {base}/oauth/v1/generate?grant_type=client_credentials`, HTTP Basic `key:secret`, answer
  `access_token` and `expires_in` (string). Base `https://sandbox.safaricom.co.ke` or
  `https://api.safaricom.co.ke`. **unverified** (portal not fetchable; widely documented).
- B2C: `POST /mpesa/b2c/v3/paymentrequest` with `OriginatorConversationID`, `InitiatorName`,
  `SecurityCredential`, `CommandID` (`BusinessPayment`), `Amount`, `PartyA` (shortcode), `PartyB` (MSISDN
  without `+`), `Remarks`, `QueueTimeOutURL`, `ResultURL`. Accepted answer `ResponseCode "0"`. Duplicate
  reference: HTTP error `500.002.1001`. Result codes (1 insufficient balance, 2001 invalid initiator,
  2040 recipient not registered and others). **mirror** (a GitHub mirror of the Daraja v3 documentation,
  `JacksCodeVault/mpesa-daraja-mcp`, `daraja_docs_v3/docs/BusinessToCustomer.md`). The documented optional
  field is spelled `Occassion`; we do not send it.
- Result callback: `Result.{ResultCode, OriginatorConversationID, TransactionID, ResultParameters.ResultParameter[]}`
  with `TransactionAmount` and `TransactionReceipt`. **mirror**. The timeout payload is not documented
  anywhere we could read; we only read `OriginatorConversationID` from it and treat any timeout as unknown.
- Transaction Status: `POST /mpesa/transactionstatus/v1/query` with `CommandID TransactionStatusQuery`,
  `PartyA`, `IdentifierType 4`, `Initiator`, `SecurityCredential`, `TransactionID` or
  `OriginalConversationID`, `ResultURL`, `QueueTimeOutURL`; the answer is asynchronous on the result URL with
  `ResultParameters` including `TransactionStatus`, `Amount`, `ReceiptNo`. **mirror**
  (`TransactionStatus.md`). The values `TransactionStatus` takes (we accept `Completed`, and treat
  `Failed`, `Declined`, `Cancelled`, `Rejected` as failures and anything else as pending) are **unverified**.
  Whether `OriginalConversationID` takes our `OriginatorConversationID` is **unverified** (the doc table says
  "Originator Conversation ID of the transaction"). We correlate the answer by putting our reference in the
  status ResultURL path, so we do not depend on what the answer echoes.
- SecurityCredential: initiator password encrypted with the Safaricom public certificate, RSA PKCS#1 v1.5,
  base64. **unverified** (search result confirms "encrypted with Safaricom's public certificate"; the padding
  is the commonly used one).
- Daraja callbacks carry no signature: hence the path secret, the optional source allowlist, and the rule
  that the B2C result is only a prompt to query. Because the status query is itself answered by callback, a
  Daraja request that may never have been sent cannot be proved absent, so `NotFoundIsFinal` is false.
- Not verified at all: Safaricom's callback source addresses (you must supply them), B2C minimum and maximum
  (supply them in `PAYOUT_LIMITS`), whether 5xx answers can mean "rejected before processing" (we treat them as
  unknown, which is safe but can leave a rejected M-Pesa payout unresolved until a person looks).

### MTN MoMo (Disbursements)

- Provisioning (sandbox): `POST /v1_0/apiuser` with `X-Reference-Id` and `providerCallbackHost`, then
  `POST /v1_0/apiuser/{id}/apikey`. **mirror** (a Collection-API walkthrough; the same calls apply). The
  gateway does not provision users: supply `MTN_API_USER` and `MTN_API_KEY`.
- Token: `POST /disbursement/token/`, Basic `apiuser:apikey`, `Ocp-Apim-Subscription-Key`, answer
  `access_token`, `expires_in` (3600). **mirror** (Collection token page and a go-live guide for the
  disbursement path).
- Transfer: `POST /disbursement/v1_0/transfer`, headers `Authorization: Bearer`, `X-Reference-Id` (UUID, our
  idempotency key; a repeat is 409), `X-Target-Environment`, `Ocp-Apim-Subscription-Key`, optional
  `X-Callback-Url`; body `amount`, `currency`, `externalId`, `payee {partyIdType MSISDN, partyId}`,
  `payerMessage`, `payeeNote`; 202 means accepted, not paid. **mirror/unverified**: header set and 409 from
  MTN's own pages as quoted in search results (MTN Rwanda portal) and the MTN best-practice page (**read**:
  UUID server-side, persist before sending, do not trust 202, validate callbacks, poll with backoff,
  callback route parameters allowed but not query parameters). The body fields are by analogy with
  request-to-pay and a TypeScript client; the official Disbursements transfer page was not fetchable.
- Status: `GET /disbursement/v1_0/transfer/{referenceId}` answering `status` (`PENDING`, `SUCCESSFUL`,
  `FAILED`), `amount`, `currency`, `financialTransactionId`, `reason`. **unverified** for disbursement
  (shape taken from the documented request-to-pay status). `reason` is read as a string or as
  `{code,message}`. The failure reason codes are not enumerated anywhere we could read.
- Callback: MTN sends the status body to `X-Callback-Url`, without any signature we could find. We put a key
  in the URL path (MTN's guidance) and, as always, confirm by polling. Source ranges: not available to us.
- Production base `https://proxy.momoapi.mtn.com` is from a go-live guide (**unverified**); sandbox is
  `https://sandbox.momodeveloper.mtn.com` (**mirror**). Production target environments differ per country
  (for example `mtnghana`); `MTN_TARGET_ENV` carries it.

### Flutterwave (Transfers, v3)

- Create: `POST /v3/transfers` with `account_bank` (operator code, for example `MPS`, `MTN`),
  `account_number` (the mobile number with country code), `amount`, `currency`, `reference` (unique),
  `narration`, `beneficiary_name`, `debit_currency`, optional `callback_url`; answer
  `status: success`, `data.id`, `data.status` `NEW`. **unverified** for the exact field set (search summaries
  of the v3 mobile-money pages: account_number holds the number with country code, account_bank the operator,
  operator codes vary by country: Uganda Airtel/MPS/MTN, Kenya SAFARICOM/MPS/T-Kash/Airtel, Ghana MTN/TIGO/
  VODAFONE/AIRTEL). The `network` in `PAYOUT_ROUTES` is passed through as `account_bank`; check the code for
  your country in your dashboard.
- Fetch: `GET /v3/transfers/{id}` (**unverified**: stated in a search summary), and by reference
  `GET /v3/transfers?reference=...` (**unverified**; we use it only when the create answer never arrived).
  Statuses `NEW`, `PENDING`, `SUCCESSFUL`, `FAILED` (**unverified**).
- Webhook: the `verif-hash` header equals the secret hash set in the dashboard (**mirror**: Flutterwave's
  webhook page as quoted in search results; one third-party guide describes an HMAC instead, which is the
  newer v4 style and is not implemented). The payload carries `event` (`transfer.completed`) and `data`
  with `id`, `status` and fields we do not rely on. Payload field names are **unverified**; we read `id` and
  `reference` only to find the transfer, then fetch it.
- Not built: the v4 API; automatic refund handling after `FAILED`; the duplicate-reference error text is
  matched loosely ("reference" with "exist", "duplicate" or "already"), so confirm it.

### Paystack (Transfers)

- Recipient: `POST /transferrecipient` with `type: mobile_money`, `name`, `account_number`, `bank_code`,
  `currency`; answer `data.recipient_code`. **unverified** (official pages refused automated fetches; the
  OpenAPI file confirmed the three operations exist: `transfer_initiate` at `POST /transfer`,
  `transfer_verify` at `GET /transfer/verify/{reference}`, `transferrecipient_create` at
  `POST /transferrecipient`, and that a duplicate account number returns the existing recipient; **read**).
  The OpenAPI schemas for the bodies were not read. Mobile-money `bank_code` values (GHS `MTN`, `VOD`, `ATL`;
  KES `MPESA`) and whether `account_number` is the local format are **unverified**: we send the national
  number with a leading 0 (for example `0551234987`), and pass `network` through as `bank_code`.
- Initiate: `POST /transfer` with `source: balance`, `amount` (minor units), `recipient`, `reason`,
  `reference`, `currency`; answer `data.status` of `pending`, `success` or `otp`. **unverified**. We require
  OTP confirmation to be off for API transfers; a transfer reading `otp` is held as pending, never failed
  and never retried, and alerts after the max age.
- Verify: `GET /transfer/verify/{reference}`, `data.status` (`success`, `failed`, `reversed`, `pending`, ...),
  `data.amount`. The operation is **read**; the status vocabulary is **unverified**. A `404` is read as "no
  record of this reference".
- Webhook: Paystack's pages and several guides say `x-paystack-signature` is the hex HMAC-SHA512 of the raw
  body keyed with the secret key, events `transfer.success`, `transfer.failed`, `transfer.reversed`
  (**mirror**). Paystack's newer documentation calls that header deprecated in favour of a timestamped
  `whsec_` scheme; that scheme is **not implemented**. Because the webhook only selects which transfer to
  verify, a change of signing scheme stops webhooks being accepted but cannot cause a wrong settlement;
  polling continues to settle.
- Reference format: the code uses `pay_<ulid>-<n>` lower-cased; Paystack's documented reference rules
  (length, characters) were **not confirmed**, and a reference that breaks them would be refused as a
  definite failure before any money moves.

## Sources

Read or searched: Safaricom Daraja (`developer.safaricom.co.ke/APIs/*`: 404, single-page app); the Daraja v3
documentation mirror at `github.com/JacksCodeVault/mpesa-daraja-mcp` (`daraja_docs_v3/docs/BusinessToCustomer.md`,
`TransactionStatus.md`); MTN MoMo developer portal (`momodeveloper.mtn.com`, content not rendered), MTN
Rwanda portal pages (`momoapi.mtn.co.rw/docs/services/disbursement/operations/Transfer`,
`.../content/html_widgets/rxugb.html`: best practices, read); a Collection-API sandbox walkthrough
(`gist.github.com/chaiwa-berian/5294fdf1360247cf4561c95c8fa740d4`); a go-live guide
(`cleverengineer.substack.com`); Flutterwave (`developer.flutterwave.com/v3.0/docs/mobile-money`,
`.../docs/making-payments/transfers/overview`, `.../docs/integration-guides/webhooks`: search summaries
only, direct fetches returned 404); Paystack (`paystack.com/docs/transfers/*` and `.../payments/webhooks/`:
403 to automated fetches; `github.com/PaystackOSS/openapi` `dist/paystack.yaml`: operations read, schemas not;
`paystack.com/docs/v2/developer-tools/integration/webhooks` and Hookdeck's Paystack guide via search
summaries).

## Verified live: M-Pesa (Daraja sandbox, 3 December 2026)

One KES 12 payout was run through the real gateway payout code and the real M-Pesa provider
(`TestMpesaSandboxLive`, opt-in; see the comment above it for how to run it with a tunnel). Confirmed:

- OAuth (`/oauth/v1/generate`) and the B2C request (`/mpesa/b2c/v3/paymentrequest`, `BusinessPayment`) are
  accepted as built, answered `ResponseCode 0`, and the payout is `pending`.
- Safaricom's **result callback** and the **Transaction Status callback** both reached the public callback URL
  within seconds, both `ResultCode 0`. The gateway settled the payout `sent` from the status answer, with the
  M-Pesa receipt as the transaction reference.
- A repeated `OriginatorConversationID` is answered "duplicate" and parked as `unknown`, not sent again.
- **`MPESA_SHORTCODE` must be the B2C test shortcode, "Party A" on the portal's Test Credentials page**, not the
  "Business ShortCode" (that one is for STK Push). With the Business ShortCode the same request was accepted and
  then failed with `ResultCode 2001` ("initiator information is invalid"), which looks like a credential problem
  but is the wrong shortcode. The Party A shown on that page changed between visits (600996, then 600995), so
  copy it again if 2001 returns.
- `MPESA_SECURITY_CREDENTIAL` (the portal's Generate Security Credential output, Sandbox selected) works in place
  of the certificate and the initiator password.

Not covered by that run: production (certificate, a real B2C shortcode, `MPESA_CALLBACK_IPS`), a timeout
payload, amounts that Safaricom declines, or any other provider.

## What only a real provider sandbox can confirm

- Every item marked unverified above, especially: Daraja's Transaction Status vocabulary and its use of
  `OriginalConversationID`; the Daraja timeout payload; MTN's Disbursements transfer body and status
  `reason`; Flutterwave's field set, status words, reference lookup and callback payload; Paystack's
  `bank_code` values, account number format, reference rules, status words and current signing scheme.
- That each provider really answers a repeated reference with the duplicate answers the code expects (the
  gateway treats those as `unknown` and queries, so a different wording is safe but leaves the payout
  unresolved until the status query succeeds).
- Which HTTP statuses mean "rejected before processing" and which mean "maybe processed". The code treats
  4xx as definite failure, 5xx and timeouts as unknown, which is conservative for money but may park a
  rejected payment in `unknown` (and alert) until resolved.
- Provider minimum and maximum amounts, fees (the amount we send is the amount the recipient should get; who
  pays the provider's fee is an account setting), balance behaviour and settlement times.
- Callback source address ranges and delivery retry behaviour; whether MTN production callbacks reach your
  gateway.
- That OTP confirmation is disabled for Paystack API transfers, that the Safaricom initiator has the B2C
  role, and that the certificate you load is Safaricom's current one for that environment.
- Behaviour of a transfer that succeeds and is later reversed: the code settles on the first confirmation and
  does not model reversals; a reversal after settlement needs a person.

## Operating notes

- A payout parked in `unknown` or `pending` past `PAYOUT_POLL_MAX_AGE_HOURS` logs `ALERT payout ...` and
  keeps polling slowly. The row's `conflict` flag marks a provider contradicting a terminal state.
- To stop all payouts, create the file named by `PAYOUT_PAUSED_FILE`. It blocks new payouts on every rail
  and does not stop polling or settlement of payouts already in flight.
- The web UI does not show provider states yet; `/internal/payouts/provider-open` is the operator's view.
- Tests: `services/gateway` (`mobile_*_test.go`, `payout_unit_test.go`, `lifecycle_it_test.go`) and
  `services/api/mobile_test.go`. The lifecycle tests need `TEST_DATABASE_URL`, `psql` and `go`; they build and
  start the real log and API.

## Seeing a case's payout in the dashboard

Every approved case on the dashboard has **Details**: the payout (amount, rail, status, transaction or provider reference), each provider
attempt (provider, state in plain words, the local amount in the currency's own decimals, the exchange rate and its date, how many times it was
checked, and the provider's receipt), and how often the applicant was texted. An attempt whose outcome is *unknown* is shown as "money may have
moved, a person must check", never as failed, and a provider that contradicted a final answer is flagged. The view is read-only
(`GET /v1/cases/{id}/activity`) and carries no phone number, name, wallet or message text: the SMS table keeps only when a text was sent.

To try it without a provider, run the local stack with `scripts/me-live-web.sh sim --mobile-sim`: payouts then go through the simulated
asynchronous provider, so a payout is first "waiting for the provider" and then paid. (The simulator pays in US dollars.) A payout the
provider never answers is settled by two people, below.

## Resolving a payout the provider never answered (two people)

A payout can sit in `unknown`: M-Pesa cannot be asked about a request by our own reference, a timeout leaves the outcome open, a provider's
answers never settle it. It is never retried blindly, because the money may have moved, and the settlement worker keeps asking. When it cannot
get an answer, a person finds out what happened (on the provider's own portal, with its support, on a bank statement) and records it. The danger
is one-sided: calling a payout **failed** when the money did move frees its approval, so the payout agent pays again. So it takes two different
people. The dashboard's "Payouts that need a person" panel (on `/charity`) does it, over these endpoints:

| Endpoint | Who | What |
|---|---|---|
| `GET /v1/payouts/stuck` | any staff | payouts with an unknown request, or one open over 15 minutes, with whether each may be resolved yet and why not |
| `GET /v1/payout-resolutions[?payout_id=]` | any staff | the most recent proposals and what became of them |
| `POST /v1/payouts/{id}/resolutions` | admin or programme lead | propose: `outcome` (`failed` or `sent`), `checked_with`, `evidence_ref`, optional `note` |
| `POST /v1/payout-resolutions/{id}/approve` | a **different** admin | carry it out |
| `POST /v1/payout-resolutions/{id}/reject` | an admin, or whoever proposed it | decline or withdraw |

The rules, all enforced by the API and not only the screen:

- **Two different people, and passkeys.** Outside development both must have signed in with a passkey (`STAFF_AUTH=passkey` or `both`): the shared
  staff token plus an `X-Staff-Id` header cannot tell two people apart. The person who proposes cannot approve. `PAYOUT_RESOLVE_ALLOW_SELF_APPROVAL=1` lets one person do both, and only
  with `GLASSBOX_DEV_KEYS=1`: the API refuses to start with it anywhere else. A charity with one administrator needs a programme lead to propose.
- **Evidence.** `checked_with` is the provider's portal, its support, a bank statement, or the recipient. `evidence_ref` (6 to 120 printable
  characters) is the provider's receipt, a ticket or a statement id. The recipient saying nothing arrived is **not** enough to call a payout
  failed (the provider may still deliver it); it is enough to say money did arrive.
- **Waiting.** Resolving opens `PAYOUT_RESOLVE_MIN_AGE_MINUTES` (60) after the provider request was sent, and
  `PAYOUT_RESOLVE_PENDING_AFTER_HOURS` (24) for a request the provider still calls pending, so the settlement worker gets its chance first. A
  request whose provider contradicted itself (the `conflict` flag) cannot be resolved until a person investigates.
- **Pinned.** A proposal records the request's attempt, state and status word. If any changes before approval (a late callback, a new attempt),
  approval is refused and it must be proposed again. A payout already `sent` cannot be resolved.
- **Expiry.** A proposal nobody approves within `PAYOUT_RESOLVE_TTL_HOURS` (24) expires: its evidence goes stale. One proposal waits per payout.
- **A record.** Approval appends a signed `payout.resolution` record (ids, outcome, how it was checked, the evidence reference, who proposed and who
  approved; no phone number, name or amount) in the same transaction, so there is no resolution without a record. The API's log key is bound to
  that type (`LOG_ALLOWED_SIGNERS`, docs/kms.md).
- **The accounting is the normal one.** `failed` frees the approval and the pool, so the payout can be armed again with a new provider reference.
  `sent` marks the approval used and the application paid and draws the pool down, with the evidence reference as the payout's reference. Both go
  through the same code as the gateway's completion (`finishPayoutTx`).
- **Notifications.** With NATS on (docs/nats.md), `alert.payout_resolution` is published when a proposal is made, applied or rejected, and
  `payout.sent` or `payout.failed` when applied.

If the provider later contradicts a payout called failed (money arrives after all), the request's `conflict` flag is set and **the payout cannot be
paid again**: re-arming it, and opening a new provider request, are refused (409). It then appears in the same "Payouts that need a person" list
(`payout_status: failed`), with nothing to wait for, and two people record what happened: *the money did move* (it is marked sent, with the evidence
as its receipt and the pool drawn down) or *it did not* (the flag is cleared and it may be paid again). A payout cannot be completed `failed` while
its latest provider request is still open or confirmed.
