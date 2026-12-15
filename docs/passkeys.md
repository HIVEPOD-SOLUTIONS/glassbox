# Staff sign-in with passkeys

Charity staff sign in to the dashboard with a passkey (WebAuthn) instead of a shared access token. This document covers the design, the configuration, how people are enrolled, what to do when someone is locked out, and what each part of the system can and cannot do if it is compromised.

A passkey does two jobs. It **authenticates** the person to the dashboard, and it can **sign** the records they approve (see "Signing records with a passkey"). A staff member can also have an Ed25519 record-signing key, recorded as their `signing_did`, which is the older way to sign `rule.publish`; both are accepted. Every staff action is attributed to the person by name, because a passkey session resolves to the same `Staff` row (id, role, display name, signing DID) as the token path did.

## Signing records with a passkey

`rule.publish` can be signed with the approver's own passkey instead of a pasted Ed25519 seed. The device asks for a fingerprint, face or PIN, and the private key never leaves the authenticator.

* **Signer.** The record's `signer` is the `did:key` of the passkey's P-256 public key (`did:key:zDn…`, multicodec `p256-pub`). The API derives it from the credential it stored at enrollment; `GET /v1/me/signing-keys` lists the passkeys of the signed-in person that can sign. Only ES256 passkeys can sign (new passkeys ask for ES256 first, RS256 stays as a fallback for old authenticators, which can still sign in but not sign records).
* **Signature.** `sig` is `webauthn-es256:` plus base64 of `{"a": authenticatorData, "c": clientDataJSON, "s": DER signature}`. The assertion's challenge is `base64url(SHA-256(JCS(envelope without sig)))`, so it commits to exactly one record. A verifier checks the challenge, that `type` is `webauthn.get`, that the user-present and user-verified flags are set, and the ES256 signature over `authenticatorData || SHA-256(clientDataJSON)`. The relying party ID and origin are not checked: they belong to the site that asked, and would break verification if the domain changed. The signature stays checkable after the passkey, the account or the domain is gone. Implemented in `lib/webauthnsig.go`, `crates/verifier/src/did.rs` and `web/src/lib/verify.ts`, and held to the same answers by `lib/testdata/webauthn_vectors.json`.
* **Who may sign.** The signer must be one of the signed-in person's own usable passkeys (not revoked, not clone-flagged) or their recorded Ed25519 key, and the usual two-person rule still applies: the author of a draft cannot publish it. The log is told about the passkey's `did:key` (bound to `rule.publish` only) when the person first publishes.
* **A new passkey is a new signer.** Re-enrolling after a lost device or a domain change makes a new key and so a new `did:key`. Records signed earlier keep verifying; they name the old key.
* **Only `rule.publish` so far.** Treasury, payout and agent records are signed by service keys and are unchanged.

## Modes

`STAFF_AUTH` on the API selects what is accepted on staff routes:

| Mode | Shared `STAFF_TOKEN` + `X-Staff-Id` | Passkey session | Passkey endpoints |
| --- | --- | --- | --- |
| `token` (default) | accepted | refused | off (404) |
| `both` | accepted | accepted | on |
| `passkey` | refused (401) | accepted | on |

A request that carries a session id is judged on the session alone: a bad session is never rescued by a good token sent with it.

Suggested migration: start in `token`, move to `both`, enrol everyone (admins first), check the audit events, then switch to `passkey` and remove `STAFF_TOKEN` from the environment (it is only required while the mode is `token` or `both`). Keep in mind that `cmd/seed` calls the API with the shared token, so seed in `token` or `both` mode.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `STAFF_AUTH` | `token` | `token`, `passkey` or `both`. |
| `WEBAUTHN_RP_ID` | none, required unless `token` | Relying party id: the registrable domain the passkeys are bound to, for example `charity.example.org`. Changing it later orphans every passkey. |
| `WEBAUTHN_ORIGINS` | none, required unless `token` | Comma list of full origins the browser shows in its address bar, for example `https://charity.example.org`. Must be `https` (plain `http` only for `localhost` and `127.0.0.1`), no trailing slash. This is the web app, not the API. |
| `WEBAUTHN_RP_NAME` | `Glassbox` | Name shown by the authenticator. |
| `STAFF_SESSION_IDLE_MINUTES` | 30 | A session ends after this long without a request. |
| `STAFF_SESSION_MAX_HOURS` | 12 | A session ends this long after sign-in, however active. |
| `STAFF_ENROLLMENT_TTL_HOURS` | 24 | How long an enrollment link works. |
| `STAFF_RATE_LIMIT_PER_MINUTE` | 30 | Passkey ceremony requests allowed per client address per minute (in memory, per API replica; with [Valkey](valkey.md) on, one count shared by every replica as well). |
| `STAFF_CLIENT_IP_HEADER` | empty | Name of a header carrying the browser's address, for the rate limit. See below. |

Fixed values: a ceremony challenge lives 5 minutes and works once; user verification is required; attestation is not requested (`none`); discoverable credentials are preferred; the signature counter is checked.

The API refuses to start with `STAFF_AUTH=passkey|both` if the relying party id or origins are missing or malformed. There are deliberately no defaults for them: a permissive default would accept ceremonies from the wrong site, and a wrong one silently breaks sign-in.

**Rate limiting behind the web app.** The browser talks to the Next server, which talks to the API, so by default the API sees one client address (the Next server) and the limit is shared by everyone. That lets one abuser lock everybody out of passkey sign-in for a minute at a time. Set `STAFF_CLIENT_IP_HEADER=X-Glassbox-Client-Ip`: the web app copies the first `X-Forwarded-For` (or `X-Real-IP`) value into that header. Only do this when the web app sits behind an ingress that overwrites `X-Forwarded-For`; otherwise a client can choose its own address. Limiting is per API replica.

For the e2e stack, `scripts/e2e.sh` sets `STAFF_AUTH=both`, `WEBAUTHN_RP_ID=localhost`, `WEBAUTHN_ORIGINS=http://localhost:3100` and `WEBAUTHN_RP_NAME`.

## Design

```
browser  --same-origin-->  Next server (BFF)  --API_URL-->  API  --> Postgres
  httpOnly cookie            holds session id                 stores only hashes
  gb_staff_session           forwards X-Staff-Session
```

* The browser never talks to the API for staff calls. `/api/passkeys/*` (ceremonies) and `/api/staff/*` (everything else) are same-origin routes in the Next app.
* **Session cookie** `gb_staff_session`: `httpOnly`, `SameSite=Strict`, `Secure` in production, path `/`, lifetime up to the session's absolute expiry. The API returns the session id to the Next server in the login response; the server puts it in the cookie and returns only the staff member to the page. Page JavaScript never sees it, and there is no token in `localStorage` or in any response body the browser reads.
* **Sessions** are rows in `staff_sessions`. The id is 192 random bits; only its SHA-256 is stored. They have an idle and an absolute expiry, are rotated at every passkey sign-in (a session the browser still holds is revoked when it signs in again), and are revoked at sign-out and when the passkey that opened them is revoked or flagged. Sign-out is a call to the API, so a copied cookie stops working too.
* **Credentials** are rows in `staff_credentials` (the go-webauthn credential record plus indexed copies). They are never deleted, only marked revoked. A person can hold several.
* **Challenges** (`staff_challenges`) are stored server side, expire after 5 minutes and are spent in their own committed statement before the answer is checked, so a failed attempt cannot be retried against the same challenge.
* **Sign-in** is the discoverable-credential flow: no staff id is typed; the authenticator offers the passkeys it holds for the site, and the credential id found in the database decides who signs in. The user handle sent by the authenticator must match the credential's owner.
* **Clone detection.** If the signature counter does not increase (and is not 0 on both sides, as with synced passkeys), the sign-in is refused, the credential is flagged `clone_flagged`, its sessions end, and a `clone_suspected` event is written. A flagged credential cannot be used again; an admin or its owner removes it from the dashboard.
* **Origin and relying party** are checked by go-webauthn on every ceremony: a different origin or relying party id is rejected.
* **Audit** is the private table `staff_auth_events` (kinds: `enrollment_created`, `enrollment_redeemed`, `login`, `login_failed`, `logout`, `credential_revoked`, `clone_suspected`). It holds staff ids only, no names, addresses or user agents. **Nothing about staff sign-in is written to the public log.**

All new tables are charity-scoped with row-level security like the rest (`charity_id`, `charity_isolation` policy, `FORCE ROW LEVEL SECURITY`). The migration is `services/api/migrations/0005_staff_passkeys.sql`.

### Endpoints (API)

| Endpoint | Who | Notes |
| --- | --- | --- |
| `GET /v1/auth/config` | public | `{mode, passkey, token}`; the sign-in page uses it to decide which forms to show. |
| `POST /v1/passkeys/login/begin`, `/finish` | public, rate limited | Returns `session` and `expires_at` to the web server. |
| `POST /v1/passkeys/register/begin`, `/finish` | enrollment token, rate limited | See below. |
| `POST /v1/session/logout` | holder of the session id | Idempotent. |
| `POST /v1/staff/{id}/passkey-enrollments` | admin | Returns the token once. |
| `GET /v1/staff` | admin | Staff with their passkey counts. |
| `GET /v1/staff/{id}/passkeys` | self or admin | Active passkeys. |
| `POST /v1/staff/{id}/passkeys/{cred}/revoke` | self or admin | See "Revoking". |

The staff routes accept whichever method the mode allows.

## Enrollment

A staff member cannot register a passkey on their own. An admin creates an enrollment for a named person:

1. In the dashboard, an admin opens **Passkeys**, finds the person in the Staff table and presses **Create link** (an admin can also press **Add a passkey for me**).
2. The link looks like `https://charity.example.org/charity/enroll?token=pke_...`. It is shown once. The admin sends it to that person privately (not in a shared channel).
3. The person opens it on the device they want to use. The page names a passkey, they press **Create passkey**, and the device asks them to confirm. They then go to the dashboard and sign in with **Use a passkey**.

Properties: the token is 192 random bits, stored only as a SHA-256 hash; it is for one named person (the credential is always stored against the person the enrollment names); it works once, enforced in the same database transaction that stores the credential, so concurrent attempts cannot both win; it expires after `STAFF_ENROLLMENT_TTL_HOURS`; an expired, used or unknown token all give the same answer. A rejected ceremony (wrong device prompt, cancelled, wrong origin) does not burn the link; the person can press the button again. Several links for one person can be live at once. Creation and redemption are recorded in `staff_auth_events`. The page removes the token from the address bar once it has read it and sends no referrer.

To add a second passkey (a backup device), an admin makes another link for that person. A person who is not an admin asks an admin; there is no self-service enrolment by design.

## Revoking

Anyone can remove their own passkeys and an admin can remove anyone's: dashboard **Passkeys**, **Remove**. Removal also ends every session that passkey opened. The event records who did it.

**Last admin.** With `STAFF_AUTH=passkey`, the API refuses to remove the last usable passkey that any admin has (HTTP 409): after that nobody could sign in as an admin. Add another admin passkey first. With `both`, the shared token still gets an admin in, so the check does not apply. A flagged credential is not a way in and can always be removed. A non-admin can remove their own last passkey and will need a new enrollment.

## Recovery runbook

### Someone lost their authenticator

1. An admin creates a new link for that person (**Passkeys**, **Create link**).
2. The person opens the link on a new device and signs in.
3. The person removes the lost passkey from their own **Passkeys** panel. Its sessions end at once. If they cannot, an admin can do it through the API (`GET /v1/staff/{id}/passkeys` to find it, then `POST /v1/staff/{id}/passkeys/{cred}/revoke`); the dashboard lists only your own passkeys.

### The last admin is locked out (break-glass, operator only)

This is for when no admin can sign in: the last admin lost their only passkey in `passkey` mode, or `passkey` mode was switched on before anyone enrolled. It needs shell access to the API's database credentials, so it is an operator action by design, and it writes an `enrollment_created` event marked `(operator)`.

```sh
cd services/api
DATABASE_URL='postgres://...' CHARITY_ID=charity_demo \
  go run ./cmd/staff-enroll -staff stf_admin -ttl 1h -base-url https://charity.example.org
```

It prints a single-use link for that admin, valid for `-ttl` (default 1 hour, maximum 7 days), and refuses unknown staff ids. Give the link to the admin (verify who they are first, out of band). They open it, register a new passkey and sign in. Afterwards they remove the lost passkey and confirm in the audit table that the `(operator)` event is the only one you expect:

```sql
SELECT ts, kind, staff_id, actor_id, detail FROM staff_auth_events ORDER BY ts DESC LIMIT 50;
```

An alternative that needs no tool is to set `STAFF_AUTH=both` for a short time, sign in with the shared token and use the dashboard; switch back afterwards. Rotating `STAFF_TOKEN` before and after limits the exposure.

### A passkey was flagged as a possible copy

Treat it as a stolen or copied credential. The credential is already unusable and its sessions have ended. Make a new link for the person, have them remove the flagged passkey (it is marked in their list), and look at `login`, `login_failed` and `clone_suspected` events for that staff id. Devices that report a counter of 0 every time (many synced passkeys) never trigger this check; that is the specification's rule.

### Keeping an eye on it

`login_failed` events (a known passkey was rejected) and `clone_suspected` events are the ones to alert on. Unknown credentials and malformed requests are not recorded, to keep unauthenticated callers from filling the table; the rate limit applies to them.

## Threat model

| If this is compromised | It can | It cannot |
| --- | --- | --- |
| **A stolen session cookie** (malware on the machine, a leaked log) | Act as that staff member, with that person's role, until the idle (30 min) or absolute (12 h) limit, or until they sign out, or until their passkey is removed. | Survive sign-out or revocation; be read by page JavaScript (httpOnly); be sent cross-site (SameSite=Strict); sign records (that needs a fresh passkey assertion on the person's device, or their Ed25519 key); create a new passkey (that needs an admin's enrollment link); sign in again after the passkey is removed. |
| **An administrator who mints a link for another administrator** | Register their own authenticator under that administrator's staff id and be both people in every two-person rule. | **Refused** for an administrator who already has an active passkey: they can only add another for themselves, signed in (a new administrator with no passkey yet is the one link to watch: every enrollment is audited, and the person should confirm the passkey in their list). Does not stop an administrator who is also given the first link. |
| **An enrollment link** (read over a shoulder, forwarded mail) | Register one passkey for the named person, once, before it expires, if used before the real person. | Be used twice, be used for a different person, outlive its expiry. The risk is a hijacked enrollment: have the person confirm the passkey appears in their list, and keep the lifetime short for sensitive roles (`STAFF_ENROLLMENT_TTL_HOURS`). |
| **A passkey's device** | Sign in as its owner, only after the device's own user verification (PIN, fingerprint, face) passes, which is required. | Sign in without user verification; work on another site or origin (the relying party id binds it); be copied silently if the device is a hardware key. A copied software key is caught by the counter check unless it never counts. |
| **The Next web server (BFF)** | See session ids and everything staff do during the compromise; make API calls as any signed-in staff member who uses it; start ceremonies. | Sign in as someone who is not present: it cannot produce a passkey assertion, because the private key never leaves the authenticator, and it cannot create enrollments without an admin session. It can phish: serve a page that asks for the same passkey, but the browser only offers a passkey to the origin it is bound to, so a look-alike domain gets nothing. |
| **The API / database** (read access) | Read hashes of sessions and enrollment tokens, public keys and counters. | Recover a usable session id or enrollment token (hashed with SHA-256, 192-bit random inputs), or any private key. |
| **The API / database** (write access) | Insert a session row or a credential for anyone, including itself, and so become any staff member. | Hide it: it would show in `staff_auth_events` only if it used the API; direct inserts bypass the audit table, so the integrity of the database is part of the trust base. Staff authority is bounded by role, and anything that moves money still needs a signed rule and a signed delegation (see the main threat model); a person's records cannot be signed without their authenticator (or their separate Ed25519 key). |
| **The shared token** (still in `token` or `both` mode) | Sign in as any staff id. | Nothing here changes that; this is why `passkey` mode exists. |

Other properties: challenges are single use and short lived; a rejected assertion spends its challenge; the library checks the origin, relying party id hash, user presence and user verification flags, and the signature; ceremony endpoints are rate limited per client address; errors do not reveal whether a staff id, credential or link exists.

## Not covered

* **Authenticator attestation policy.** Attestation is not requested, so any authenticator that does user verification is accepted. There is no allow-list of device models and no hardware-key-only mode. If your policy requires hardware keys, that needs an attestation conveyance and an allow-list (and the FIDO metadata service), which are not built.
* **Synced passkeys** (iCloud Keychain, Google Password Manager) are accepted. They can be shared with whatever else the platform account syncs to, and their counters are usually 0, so clone detection does not apply to them.
* **Signing other records with a passkey.** Only `rule.publish` takes a passkey signature. The contracts (`anchor`, `treasury`) verify Ed25519 only and are unchanged. A passkey session alone does not sign anything: each signature needs a fresh user-verified assertion over that record.
* **A stolen session cannot sign.** Signing needs the authenticator, not the session cookie, so an attacker with a session can draft but cannot publish as that person.
* **Self-service recovery, email or SMS fallback.** Recovery is an admin link or the operator tool; there is no "forgot my passkey" flow.
* **Cross-replica rate limiting.** Limits are in memory per API replica; add a limit at the ingress for a hard guarantee.
* **Step-up authentication** for sensitive actions (approving a payout, creating a delegation). Role checks apply; a fresh passkey touch is not demanded again.
* **Real-authenticator and browser coverage.** The tests use a software authenticator (Go) and Chrome's virtual authenticator (Playwright). Safari, Firefox, hardware keys, and platform authenticators on phones are not exercised in CI.

## Trying passkeys on your own machine

`scripts/me-live-web.sh sim --passkeys` starts the local stack with `STAFF_AUTH=both`, relying party `localhost` and the site's origin, so
staff can sign in with the shared token and enrol a passkey from the dashboard ("Add a passkey for me" creates a one-time link). The browser's own
step needs an authenticator: a platform key, a security key, or a virtual authenticator in the browser's developer tools. Without one the
enrolment link is created but the ceremony cannot finish.
