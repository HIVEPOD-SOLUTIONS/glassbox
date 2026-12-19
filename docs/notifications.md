# Messaging applicants: text, email, both or neither

The gateway's `sms.send` tool messages an applicant about their own case. The tool keeps its name (delegations and Biscuit
tokens name it), but it now sends on every channel the applicant switched on: a text, an email, or both.

## How it works

1. An agent (intake, support) calls `sms.send` with `case_id`, the case's `access_token` and `text`. It never supplies a phone
   number or an address; a call that includes one is refused with 400.
2. The gateway asks the API (`POST /internal/notify-recipient`) where that case's applicant can be reached. The API checks the
   access token (a wrong token gets the same 404 as an unknown case), looks at the applicant's choices and returns only the
   channels that are on, with the contact details for those channels. It counts the message once against the per-case daily cap
   (`SMS_MAX_PER_CASE_PER_DAY`, default 5), whatever the number of channels.
3. The gateway sends the same words on each channel (`SMS_PROVIDER`, `EMAIL_PROVIDER`). One channel failing does not stop the
   other; the answer says which channel was queued and which failed. If every channel fails, the call fails.
4. Neither the address, the number, the words nor the token is logged. The log records the call's argument and result hashes as
   for every tool call.

An applicant with both channels off, or with no contact details, gets a 404 ("no way to contact the applicant") and nothing is
counted or sent.

## What the applicant chooses

* **At application time** (`/apply`): an optional phone number (international form) and an optional email address. Each one given
  is switched on. The API accepts `phone`, `email`, `notify_sms` and `notify_email` on `POST /v1/applications`.
* **Afterwards** (`/settings`, or the "Contact settings" panel on the result page): switch texts and email on or off, add, change
  or remove the email address. The case code and the private access code open it; there are no accounts. The API behind it is
  `GET` and `POST /v1/applications/{id}/notifications`, authorised by the `X-Access-Token` header. It returns masked hints
  (`••••00`, `a•••@example.org`), never the full values.
* **Not editable there:** the phone number. Mobile-money payouts are made to it, so changing it is a staff action, not a setting.
* Turning everything off is allowed: the applicant is then not messaged at all.

## Turning a channel on or off for everyone

Set `SMS_ENABLED=0` or `EMAIL_ENABLED=0` (also `false`, `off`, `no`) in `.env.vm` and recreate the **api**
(`docker compose ... up -d --force-recreate api`). The API then leaves that channel out of every lookup, so nothing is sent on it,
whatever applicants chose, and a refused lookup is not counted against the daily cap. Unset, or any other value, means on. Applicants'
own choices are kept, so switching it back on restores them. An administrator can see the current state in the portal under
**System settings** (read-only: it reads the same variables).

## Helping one applicant (staff)

In the portal (`/charity`, **Help an applicant**), staff open a case by its code and can:

* turn texts or email on or off, and set or remove the email address (any reviewer, programme lead or admin);
* change the phone number (**admin only**, because mobile-money payouts go to it);
* give a new access code to an applicant who lost theirs (the old code stops working; the new one is shown once).

Only masked hints are shown, never the full number or address. Each change is written to the staff audit log with who, which case and
which fields, never the values. The API is `GET/POST /v1/cases/{id}/contact` and `POST /v1/cases/{id}/access-code`.

## Where it is stored

Migration `0014_notification_preferences.sql` adds `recipients.email_enc` (sealed in the vault like the phone number, bound to the
row), `notify_sms` and `notify_email`. Existing recipients keep today's behaviour (a text if there is a phone number, no email).

## Email provider: Amazon SES

`EMAIL_PROVIDER=aws-ses` sends with SES v2 `SendEmail`, using the same AWS credential chain as the rest of the gateway (an IAM
role with `ses:SendEmail`) and `AWS_REGION`. Settings are in `.env.example`.

In the AWS console (same region as the server):

1. **SES → Configuration → Identities → Create identity.** Verify a domain (preferred; add the DKIM records it shows to your DNS)
   or a single sender address (click the link in the email SES sends). `EMAIL_FROM` must be on that identity.
2. A new account is in the **SES sandbox**: it can send only to addresses you have verified, with low limits. To email real
   applicants, **Account dashboard → Request production access** (use case, how people opted in, how you handle bounces).
3. Give the server's IAM role `ses:SendEmail` (on the identity's ARN, or `*` while testing).
4. Set `EMAIL_PROVIDER=aws-ses` and `EMAIL_FROM=Glassbox <noreply@your-domain>` in `.env.vm`, then recreate the gateway.

### Sending through another AWS account (email and texts)

If the SES identity or the SNS texting setup (production access, sender ID, spend limit) you want is in a different account from
the server, the gateway can borrow it with a role instead of a stored password. Call the server's account A and the other account
B. Email and texts are set up separately, so each can use a different account, or stay on A.

1. **In B**, create an IAM role for the channel (say `glassbox-ses-sender` with `ses:SendEmail`, or `glassbox-sns-sender` with
   `sns:Publish`) and a trust policy that lets A's server role assume it:
   `{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::<A account id>:role/glassbox-server"},"Action":"sts:AssumeRole"}`.
   Optionally add `"Condition":{"StringEquals":{"sts:ExternalId":"<a long random string>"}}`.
2. **In A**, give the server role `sts:AssumeRole` on each role's ARN.
3. In `.env.vm`, for email: `EMAIL_ASSUME_ROLE_ARN=arn:aws:iam::<B account id>:role/glassbox-ses-sender`; for texts:
   `SMS_ASSUME_ROLE_ARN=arn:aws:iam::<B account id>:role/glassbox-sns-sender`. Add `EMAIL_AWS_REGION` / `SMS_AWS_REGION` if B's
   setup is in another region than `AWS_REGION`, and `EMAIL_ASSUME_ROLE_EXTERNAL_ID` / `SMS_ASSUME_ROLE_EXTERNAL_ID` if the
   trust policy requires an external id. `EMAIL_FROM` must be on an identity verified in B; the texting limits and sender ID
   are B's (SNS: sandbox exit, monthly spend limit, origination numbers; see docs/hosting.md).

Only that channel's calls use the borrowed role; KMS keys and the other channel stay in A. The temporary credentials renew
themselves. A malformed ARN, or an external id without an ARN, stops the gateway at start. At start the gateway also tries each
role once and logs a warning if AWS refuses it (it does not stop, because payouts matter more than messages): `email: cannot
assume EMAIL_ASSUME_ROLE_ARN` or `sms: cannot assume SMS_ASSUME_ROLE_ARN` in the gateway log means the trust policy or the ARN is
wrong. Tested against a fake STS and local stand-in endpoints (that the SNS and SES clients sign with the borrowed credentials,
in the chosen region), not against two real accounts. Not supported: SES SMTP credentials; the gateway calls the SES API.

Not covered: bounce and complaint handling, unsubscribe headers, and confirming that an address belongs to the applicant. An
applicant can type any address, so a person could be emailed by someone else's application; the per-case daily cap bounds it, but
an address-confirmation step (a code sent to the address before email is switched on) would be the proper fix. The infrastructure
code in `infra/terraform` grants `sns:Publish` for texts (`sms_enabled`) and has no equivalent for SES yet.

## Tests

`services/gateway/email_test.go`, `aws_role_test.go` (assume-role for email and texts, signing region and credentials), `notify_resolve_test.go` (fan-out, partial failure, no leaks, agents cannot name an address) and
`services/api/notifications_test.go` (defaults, validation, sealed storage, access-token checks, settings round trip).


## Every role: email, text and browser push (all opt-in)

Applicants, donors and staff can each choose to be told about what happens, by email, by text, by browser push, or by none. This is a second path beside
the gateway's `sms.send` tool above, which an agent uses to write to an applicant. This path is for events the system itself produces. Code: `services/api/notify*.go`,
migration `0021_notifications.sql`.

### Who chooses what

* **Nothing is on until the person switches it on.** There is a switch per channel (off by default) and, inside a channel, a switch per event. For an applicant the
  email and text switches are the ones on their case's contact settings; their push switch is new.
* **What the platform has set up only decides whether a channel can be used.** A mailer, an SMS sender or push keys that exist never turn a channel on for anyone,
  and a channel the platform does not have cannot be switched on (the settings say "Not set up on this server"). `EMAIL_ENABLED=0` and `SMS_ENABLED=0` still turn a channel
  off for everyone.
* **The switches are read again when the message is sent**, not only when the event happens. Turning something off, removing the contact, or unsubscribing a browser
  stops a message that was already queued.

### What each role can be told about

| Role | Events |
|---|---|
| Donor | a gift of mine is recorded; a payout uses my gift; a top-up reaches my wallet; a cash-out is sent |
| Applicant | a decision is made; staff verify my identity; a payment is sent to me; my appeal is decided |
| Reviewer, programme lead | a case needs a person to review it; a decision is appealed; proof is added to a case waiting on them |
| Programme lead, admin | a payout needs a person (a provider has not answered for 15 minutes) |
| Admin | a treasury action waits for approval; an agent's permission expires within 3 days |

A message says very little: an amount, a programme, a count and a link to the person's own page. It never names a recipient, a case or a payout provider. The donor's
gift receipt and "your gift was used" emails keep their own switches and worker (`donor_notify.go`, section "Notices" of donor-accounts.md): the engine sends those two events
as a text or a push only, so nobody gets the email twice.

### How it works

Something happens, and in the same database transaction a row goes to `notify_outbox` plus one `notify_deliveries` row for each channel the person wants and the platform has.
A worker (every 10 seconds) sends the deliveries, retries a failure up to five times with a growing pause, and marks the rest `sent`, `failed` or `skipped` (with the reason).
A repeated event with the same dedupe key (a decision id, a payout id) is one message. Texts are capped per person (`NOTIFY_SMS_MAX_PER_DAY`, default 10) because a phone number is
not verified. Contacts are sealed in the vault like the others; a push endpoint is sealed because it is a capability to send to that browser.

### Setting it up

* **Email** needs what donor accounts already use: `DONOR_EMAIL=ses`, `DONOR_EMAIL_FROM` (an address verified in SES) and, in a new SES account, either production access or verified recipient
  addresses (SES starts in a sandbox that only delivers to verified addresses).
* **Text**: `NOTIFY_SMS=sns`, optionally `NOTIFY_SMS_SENDER_ID` and `NOTIFY_SMS_REGION`. The API's AWS role needs `sns:Publish`. SNS texting has its own sandbox and spend limit: a new account can only text
  verified numbers until the account is moved out of it, and the monthly spend limit must be raised for real use.
* **Push**: run `go run ./cmd/vapid-keys` in `services/api` once and put its three lines (`VAPID_PUBLIC_KEY`, `VAPID_PRIVATE_KEY`, `VAPID_SUBJECT=mailto:...`) into the API's environment. The private key is a secret;
  keep it out of git and chat. Changing the pair later stops every subscribed browser until it subscribes again. Browsers need the site on https. On an iPhone push works only for a site added to the Home Screen.
* `NOTIFY_SMS=simulator` and `NOTIFY_PUSH=simulator` (development only, `GLASSBOX_DEV_KEYS=1`) send nothing and log what would have been sent.

### Calls

`GET` and `POST <base>/notify`, `POST <base>/notify/push` and `POST <base>/notify/push/remove`, with `<base>` = `/v1/me` (staff), `/v1/donor` (a donor session) or `/v1/applications/{id}` (the case's
`X-Access-Token`). The first returns the channels (available, on, a masked contact, devices), the events this person can be told about and which are on, and the public push key.

### Not done

* A phone number a donor or staff member types is not verified by a code. The per-person daily cap limits the harm of a wrong number; a verification code by text is the next step.
* "The ramp reserve is running low" is not an event yet: it needs a chain balance read in the sweep.
