# Key management with AWS KMS

In production no signing key exists as an environment variable or a file. Private keys live in AWS KMS and
are used only through `kms:Sign`. Two secrets have to exist in process memory at runtime (the vault data
key and the Biscuit root seed); they are stored only as KMS-wrapped ciphertext and unwrapped once at start
with `kms:Decrypt`. Local keys (seeds in `GLASSBOX_<ROLE>_KEY`, `GLASSBOX_DEV_KEYS=1`, `DATA_KEY`,
`ME_*_KEY_HEX`) stay exactly as they were for development and tests.

The same pattern covers the shared secrets (`INTERNAL_TOKEN`, `STAFF_TOKEN`, `DATABASE_URL`) with AWS Secrets
Manager, the Python signers and agents, and an optional ME ID check before chain payouts; each has its own section
below, and `infra/terraform/aws` creates the AWS side.

**Status.** Everything here is tested against an in-memory fake of KMS (`lib/kms/kmstest`) and, for the
request format, against a local HTTP stand-in for the KMS endpoint. Nothing has been run against real AWS
(there were no credentials). Treat the first deployment as the real test; see "What is not verified".

## Switching it on

```
GLASSBOX_KEY_PROVIDER=aws-kms     # unset or "local" = today's behaviour; anything else is a startup error
AWS_REGION=<region>               # credentials: the default AWS chain (IRSA, ECS/EC2 role, env, shared config)
```

With the provider set to `aws-kms`:

- Each Ed25519 role needs `GLASSBOX_<ROLE>_KMS_KEY` (key id, key ARN or alias). A missing one is a startup
  error that names the variable.
- `GLASSBOX_DEV_KEYS=1` is **refused**, and so is any `GLASSBOX_<ROLE>_KEY`, `DATA_KEY` and `ME_*_KEY_HEX`
  that is set. There is no fallback of any kind to dev keys or environment seeds.
- Startup fails if the key's public key cannot be fetched (`kms:GetPublicKey`), has the wrong key spec
  (`ECC_NIST_EDWARDS25519` for record signers, `ECC_SECG_P256K1` for chain keys) or the wrong usage.
- The reverse mistake is refused too: `GLASSBOX_<ROLE>_KMS_KEY` set while the provider is not `aws-kms`
  stops the service rather than silently using a local key.

## Shared secrets with AWS Secrets Manager

```
GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager   # unset or "local" = plain environment variables, exactly as before
INTERNAL_TOKEN_SECRET_ID=<secret id or ARN>    # every service
STAFF_TOKEN_SECRET_ID=<secret id or ARN>       # api
DATABASE_URL_SECRET_ID=<secret id or ARN>      # api and cmd/seed
# Mobile-money credentials (gateway) follow the same rule, one <NAME>_SECRET_ID each: see docs/payout-rails.md for the list.
GLASSBOX_SECRETS_TTL_SECONDS=300               # background re-read interval (default 300)
GLASSBOX_SECRETS_FAIL_REFRESH_SECONDS=10       # minimum gap between refreshes caused by an authentication failure
```

A secret read as `NAME` comes from the secret whose id is in `NAME_SECRET_ID` (`lib/secrets`, the Go
`secretsmanager` client, aws-sdk-go-v2 `service/secretsmanager` v1.41.2: the newest release whose `go.mod` declares
`go 1.23`). The rules mirror the KMS provider:

- With the provider set, a plaintext `INTERNAL_TOKEN`, `STAFF_TOKEN` or `DATABASE_URL` is **refused** (not ignored), a missing
  `*_SECRET_ID` is a startup error naming the variable, and an empty or unreadable secret is a startup error.
- Without the provider a `*_SECRET_ID` is refused the other way round; an unknown provider value is an error.
- Values are never logged and never put in an error message. Errors name the variable and the secret id (ids are not secret).
- Secrets Manager credentials come from the default AWS chain (IRSA), like KMS; the region from `AWS_REGION`.
- The secret must be a plain string. Whitespace around it is trimmed. A binary secret is refused.

`DATABASE_URL` may be either a connection URL string or an RDS-style JSON secret with `host`, `username`, `password`,
`dbname` and optionally `port` (default 5432) and `sslmode`; the URL is assembled with the password escaped. Missing keys
are named in the error, never their values.

**Rotation without a restart.** Each secret is a cached `Source`. A background loop re-reads every secret each TTL, and
a service that compares tokens per request does so through the `Source`: if a token does not match, it refreshes once
(rate limited to one refresh per `GLASSBOX_SECRETS_FAIL_REFRESH_SECONDS`, one call at a time) and compares again. The
callers that send the token (log client, gateway to API, ME connector, the Python log client and gateway client) retry once
after a `401` with a refreshed value. Consequences, stated plainly:

- After a rotation there is a window of up to the TTL during which a service that has not refreshed yet sends the old token;
  its first `401` triggers the refresh, so in practice it is the first failed request, not the TTL, that bounds it.
- The rate limit means a flood of wrong tokens costs at most one Secrets Manager read per interval, and also that, right
  after a failed attempt, a *just rotated* token is not accepted until the next permitted refresh (up to 10 s) or the
  background loop. Rotate by putting the new value (`AWSCURRENT`); the previous version is not accepted by anyone
  that has refreshed. There is no grace period for the old value.
- While Secrets Manager is unreachable the last good value keeps being used (errors are logged without the value).
- `DATABASE_URL`: new connections made after a rotation use the current URL (`BeforeConnect`); connections already open keep
  working until the server closes them, and the cached value can lag the secret by up to the TTL (a refresh is not
  triggered by a failed database login).
- `STAFF_TOKEN`, `INTERNAL_TOKEN`: follow the rule above. A single secret shared by several services is read by each of them
  independently.

SMS provider credentials: nothing in this repository reads any (the only provider is the in-memory simulator). The
resolver supports any name (`Resolver.Secret` / `Optional`), so a future `SMS_API_KEY` would follow the same
`SMS_API_KEY_SECRET_ID` rule.

Terraform creates the secret *shells* (no values); you set each value with `aws secretsmanager put-secret-value`.

## Key inventory

| Variable | Used by | KMS key spec | Algorithm / operation | What it signs or protects |
|---|---|---|---|---|
| `GLASSBOX_LOG_KMS_KEY` | log | `ECC_NIST_EDWARDS25519` | `ED25519_SHA_512`, message type `RAW` | checkpoints (the log's identity, `LOG_SIGNER_DID`; pinned by the anchor contract's `log_pubkey`) |
| `GLASSBOX_API_KMS_KEY` | api | `ECC_NIST_EDWARDS25519` | same | `donation.received`, appeals and the other records the API signs |
| `GLASSBOX_RULES_KMS_KEY` | api | `ECC_NIST_EDWARDS25519` | same | `case.decision` and payout approvals (the treasury contract's `rules_pubkey`) |
| `GLASSBOX_GATEWAY_KMS_KEY` | gateway | `ECC_NIST_EDWARDS25519` | same | `agent.action`, `gateway.block` |
| `GLASSBOX_PAYOUT_KMS_KEY` | gateway | `ECC_NIST_EDWARDS25519` | same | `payout.sent` |
| `GLASSBOX_ANCHOR_KMS_KEY` | anchor | `ECC_NIST_EDWARDS25519` | same | `checkpoint.anchor` |
| `GLASSBOX_CHARITY_KMS_KEY` + `GLASSBOX_CHARITY_SEED_CIPHERTEXT` | api | `SYMMETRIC_DEFAULT` | `kms:Decrypt`, encryption context `{"app":"glassbox","purpose":"charity-root-seed"}` | the charity root: Biscuit root key and `delegation.grant/revoke` records. See "The Biscuit root key" |
| `GLASSBOX_VAULT_KMS_KEY` + `GLASSBOX_VAULT_KEY_CIPHERTEXT` | api | `SYMMETRIC_DEFAULT` | `kms:Decrypt`, encryption context `{"app":"glassbox","purpose":"vault"}` | the AES-256-GCM key that seals recipient phone, name and salt |
| `ME_OPERATOR_KMS_KEY` | anchor | `ECC_SECG_P256K1` | `ECDSA_SHA_256`, message type `DIGEST` | the anchor's Cosmos account (contract `operators`) |
| `ME_AGENT_KMS_KEY` | gateway | `ECC_SECG_P256K1` | same | the payout agent's Cosmos account (a delegation's on-chain `agent`) |
| `ME_ADMIN_KMS_KEY` | `chainctl` (admin's machine), `chainsync` | `ECC_SECG_P256K1` | same | the delegations contract `admins` account. Never in the API. See "chainsync" |
| `ME_FUNDER_KMS_KEY` | `chainsync`, `chainctl fund` | `ECC_SECG_P256K1` | same | the funder account that pays fee money to the gateway and operator accounts (bank `MsgSend` only) |
| `GLASSBOX_CHAINSYNC_KMS_KEY` | `chainsync` | `ECC_NIST_EDWARDS25519` | `ED25519_SHA_512`, message type `RAW` | `treasury.admin` records |

Not covered: `proglead` (a human's rule-signing key, held in the browser by the web rule builder, not a
service key), `inference` and `publisher` (those services are outside this repository; if they use
`lib.SignerFromEnv` they follow the same `GLASSBOX_<ROLE>_KMS_KEY` rule), and the demo agents' own
identity keys.

The Ed25519 signature KMS produces with `ED25519_SHA_512` is plain Ed25519 (RFC 8032); `lib.VerifySig`,
the Rust and WASM verifiers and the contracts verify it unchanged. For the chain keys, the client hashes
`SignDoc` with SHA-256 itself and sends the 32-byte digest (`DIGEST`); KMS returns an ASN.1 DER ECDSA
signature, which is converted to the 64-byte `r||s` Cosmos wants, with `s` forced into the low half of
the curve order (KMS does not do this). Each signature is checked against the cached public key before
use, so a wrong key or a damaged answer is an error and never a bad record or transaction.

DIDs and addresses are derived from the key's public key (`kms:GetPublicKey`, SPKI, once at start), never
configured by hand.

## Creating the keys

The code never creates, rotates or deletes a KMS key, and `keyctl` does not either. Create them with the
AWS CLI, once per environment, with an administrator identity that is not a service role. Use `--tags` and
a `--description` that names the environment.

```sh
# Record-signing keys (Ed25519): log, api, rules, gateway, payout, anchor
for role in log api rules gateway payout anchor; do
  id=$(aws kms create-key \
        --key-spec ECC_NIST_EDWARDS25519 --key-usage SIGN_VERIFY \
        --description "glassbox prod $role record signer" \
        --tags TagKey=app,TagValue=glassbox TagKey=role,TagValue=$role \
        --query KeyMetadata.KeyId --output text)
  aws kms create-alias --alias-name alias/glassbox-$role --target-key-id "$id"
done

# Chain keys (secp256k1): anchor operator, gateway agent, delegations admin
for role in me-operator me-agent me-admin; do
  id=$(aws kms create-key \
        --key-spec ECC_SECG_P256K1 --key-usage SIGN_VERIFY \
        --description "glassbox prod $role chain signer" \
        --tags TagKey=app,TagValue=glassbox TagKey=role,TagValue=$role \
        --query KeyMetadata.KeyId --output text)
  aws kms create-alias --alias-name alias/glassbox-$role --target-key-id "$id"
done

# Symmetric wrapping keys: vault data key and charity root seed
for role in vault charity-wrap; do
  id=$(aws kms create-key \
        --description "glassbox prod $role wrapping key" \
        --tags TagKey=app,TagValue=glassbox TagKey=role,TagValue=$role \
        --query KeyMetadata.KeyId --output text)
  aws kms create-alias --alias-name alias/glassbox-$role --target-key-id "$id"
  aws kms enable-key-rotation --key-id "$id"        # symmetric keys only: see "Rotation"
done
```

Then derive the identities and wrap the two in-memory secrets (each needs a principal allowed to call the
operation, see the wrap policy below):

```sh
export AWS_REGION=<region>
go run glassbox/lib/kms/cmd/keyctl did --key alias/glassbox-log        # did:key:z6Mk...  one per Ed25519 key
go run glassbox/lib/kms/cmd/keyctl did --key alias/glassbox-log --raw-b64   # raw public key, for contract instantiate
go run glassbox/lib/kms/cmd/keyctl address --key alias/glassbox-me-operator --prefix <bech32 prefix>

# once each; prints only the ciphertext (the plaintext is discarded and never shown)
go run glassbox/lib/kms/cmd/keyctl wrap-vault-key --key alias/glassbox-vault
go run glassbox/lib/kms/cmd/keyctl wrap-charity-seed --key alias/glassbox-charity-wrap   # DID on stderr
```

Run `wrap-vault-key` and `wrap-charity-seed` exactly once per environment and store the ciphertext in
configuration. Running them again produces a *different* key: a new vault key cannot open existing rows,
and a new charity seed is a new charity identity.

Put the outputs where they belong:

- `LOG_ALLOWED_SIGNERS` (log service): one `did=type|type` binding per key, from the `keyctl did` output for the
  api, rules, gateway, payout, anchor, chainsync and charity keys, comma-separated. See "Which signers the log accepts".
- `LOG_SIGNER_DID` (anchor): the `did` of the log key. `CHARITY_DID` (anchor): the DID `wrap-charity-seed` printed.
- Contract instantiation: the anchor's `log_pubkey` is the log key's `--raw-b64`; the treasury's
  `rules_pubkey` is the rules key's `--raw-b64`; `operators` / `admins` / delegation `agent` are the
  `keyctl address` outputs.

Key IDs, aliases and the two ciphertexts are not secret; they can live in a ConfigMap.

## Which signers the log accepts

`services/log` decides who may append from three sources, merged:

1. `LOG_ALLOWED_SIGNERS`: comma-separated `did:key=type|type` bindings. In a KMS deployment the DIDs are the
   `keyctl did` outputs. Every entry is checked to be a well-formed Ed25519 `did:key` naming known record types;
   a typo, or a bare DID (the old format), stops the service instead of silently admitting nobody or everybody.
2. `GLASSBOX_DEV_KEYS=1` adds the public dev DIDs, each bound to its own role's types. It is refused when
   `GLASSBOX_KEY_PROVIDER=aws-kms`.
3. `<LOG_DATA_DIR>/signers.txt` plus runtime registration (`POST /v1/signers` with the internal token,
   which the API uses for staff signing keys). The request is `{"did": ..., "types": [...]}`; `types` is
   required. File lines are `did=type|type`; an old-format line (a bare DID) is a signer bound to no types.

**Each signer is bound to the record types it may append.** An append whose `type` is not in its signer's
set is refused with 403 (`signer is not bound to record type ...`), nothing is appended, and the refusal is
logged. The binding per role:

| signer | record types |
|---|---|
| api | `donation.received`, `appeal.opened`, `appeal.resolved`, `payout.resolution` |
| rules | `case.decision` |
| gateway | `agent.action`, `gateway.block` |
| payout | `payout.sent` |
| anchor | `checkpoint.anchor` |
| chainsync | `treasury.admin` |
| charity root | `delegation.grant`, `delegation.revoke` |
| staff (programme lead) | `rule.publish` |
| inference / publisher | `inference.receipt` / `model.manifest` |

The same table is `lib.RoleRecordTypes` (used for the dev signers) and the Terraform output
`log_allowed_signer_types`. Runtime registration can only grant `rule.publish` (a stolen `INTERNAL_TOKEN` cannot
create a `payout.sent` signer) and can not widen a signer bound by `LOG_ALLOWED_SIGNERS` or the dev keys (409).
`*` (any type) exists only as a dev opt-out: it is refused in `LOG_ALLOWED_SIGNERS`, `signers.txt` and
registration unless `GLASSBOX_DEV_KEYS=1`.

The log does not need to know its own DID to append, and its own key is not an allowed appender unless you
list it. The log's key signs checkpoints only. The log signs one checkpoint per tree size and reuses it for
repeat requests, so `GET /checkpoint` costs one KMS call per new size, not one per request. If KMS cannot
sign, `GET /checkpoint` answers `503` and appends keep working.

## Least-privilege IAM

Each service runs under its own role (on EKS: its own ServiceAccount with IRSA, declared in
`infra/k8s/serviceaccounts.yaml`). A service's role may call `kms:Sign` and `kms:GetPublicKey` on exactly its
keys and nothing else: no `kms:*`, no `Encrypt`, no `Create*`, `Schedule*`, `Disable*`, `PutKeyPolicy` or
`Tag*`. `Resource` is the key ARN (an alias in the API call is fine; the permission is checked against the
key). `kms:GetPublicKey` is needed once at start.

Log service role:

```json
{ "Version": "2012-10-17", "Statement": [{
    "Sid": "LogSigningKey", "Effect": "Allow",
    "Action": ["kms:Sign", "kms:GetPublicKey"],
    "Resource": "arn:aws:kms:<region>:<account>:key/<log-key-id>" }] }
```

Gateway: the same statement with `Resource` = the gateway, payout and `me-agent` key ARNs. Anchor: the
anchor and `me-operator` key ARNs. `chainctl`'s identity (the administrator, not a service): the `me-admin`
key ARN only.

API service role. Signing keys as above (api and rules), plus decrypt of the two wrapped secrets, each
pinned to its encryption context so a blob wrapped for one purpose cannot be unwrapped for another:

```json
{ "Version": "2012-10-17", "Statement": [
  { "Sid": "ApiAndRulesSigning", "Effect": "Allow",
    "Action": ["kms:Sign", "kms:GetPublicKey"],
    "Resource": ["arn:aws:kms:<region>:<account>:key/<api-key-id>",
                 "arn:aws:kms:<region>:<account>:key/<rules-key-id>"] },
  { "Sid": "VaultKeyUnwrap", "Effect": "Allow",
    "Action": "kms:Decrypt",
    "Resource": "arn:aws:kms:<region>:<account>:key/<vault-key-id>",
    "Condition": { "StringEquals": { "kms:EncryptionContext:app": "glassbox",
                                     "kms:EncryptionContext:purpose": "vault" } } },
  { "Sid": "CharitySeedUnwrap", "Effect": "Allow",
    "Action": "kms:Decrypt",
    "Resource": "arn:aws:kms:<region>:<account>:key/<charity-wrap-key-id>",
    "Condition": { "StringEquals": { "kms:EncryptionContext:app": "glassbox",
                                     "kms:EncryptionContext:purpose": "charity-root-seed" } } } ] }
```

With Secrets Manager, each service role also gets one statement `secretsmanager:GetSecretValue` on exactly that service's secrets
(log, gateway, anchor: `INTERNAL_TOKEN`; api: `INTERNAL_TOKEN`, `STAFF_TOKEN`, `DATABASE_URL`; each Python agent role has its own role: its own bearer token only, plus the internal
token for the intake agent alone, whose receipt sink calls `/internal/*`; the payout agent never reads it) and nothing else: no `PutSecretValue`, no `ListSecrets`, no wildcard. The secrets use the
AWS-managed key, so no `kms:Decrypt` is needed for them. `infra/terraform/aws` writes all of these policies.

The services never need `kms:GenerateDataKey`. That belongs to the human who runs the one-time wrap, with
the same condition:

```json
{ "Version": "2012-10-17", "Statement": [
  { "Sid": "WrapVaultKeyOnce", "Effect": "Allow", "Action": "kms:GenerateDataKey",
    "Resource": "arn:aws:kms:<region>:<account>:key/<vault-key-id>",
    "Condition": { "StringEquals": { "kms:EncryptionContext:purpose": "vault" } } },
  { "Sid": "WrapCharitySeedOnce", "Effect": "Allow", "Action": "kms:GenerateDataKey",
    "Resource": "arn:aws:kms:<region>:<account>:key/<charity-wrap-key-id>",
    "Condition": { "StringEquals": { "kms:EncryptionContext:purpose": "charity-root-seed" } } },
  { "Sid": "DeriveIdentities", "Effect": "Allow", "Action": "kms:GetPublicKey",
    "Resource": "arn:aws:kms:<region>:<account>:key/*" } ] }
```

Scope `DeriveIdentities` to the actual key ARNs. Remove the wrap statements after the ciphertexts exist.

### Key policy

IAM policies only work if the key policy delegates to IAM (the default key policy does that with the account
root). Recommended on every key:

- Separate **key administrators** (may `kms:Describe*`, `Enable*`, `Disable*`, `Put*`, `Schedule*`, tags) from
  **key users** (the service roles: `Sign` / `GetPublicKey` / `Decrypt`). Do not give administrators
  `kms:Sign`; a human who can administer a key should not also be able to sign with it.
- Deny `kms:ScheduleKeyDeletion`, `kms:DisableKey` and `kms:PutKeyPolicy` for everyone except a break-glass
  role, and alarm on any attempt. Deleting or disabling a signing key halts the service; deleting a wrap
  key makes the vault, or the charity root, unrecoverable (no one can read recipient data again). Use the
  longest deletion waiting period (30 days) if a key must ever go.
- Do not use grants for the services; the role policy is the whole permission.
- Optional, not verified here: a multi-region key gives disaster recovery with the same key material
  (hence the same DID) in a second region. A plain single-region key does not survive a region outage.

## Audit: CloudTrail

CloudTrail is the audit log for key use. Every `Sign`, `GetPublicKey`, `Decrypt` and `GenerateDataKey` is a
KMS event naming the key, the calling role, source IP and time; `Decrypt` events also carry the encryption
context. Enable a trail (multi-region, log file validation, a separate account or a bucket the services'
account cannot modify) and alarm on: `Sign` / `Decrypt` by any principal other than the expected service
role, `Sign` volume far above record volume, `ScheduleKeyDeletion`, `DisableKey`, `PutKeyPolicy`,
`CreateGrant`, and any access-denied burst. CloudTrail does not record the message that was signed: to
reconcile, compare `Sign` times and counts with log appends (the transparency log is the record of what
was signed; CloudTrail is the record of who asked KMS to sign).

## The Biscuit root key (the charity key)

The charity key is also the Biscuit root key. `biscuit-go` v2.2.0 can only sign with a concrete
`ed25519.PrivateKey`: `NewBuilder` takes one, and the library calls `ed25519.Sign` on it directly. There is
no signer interface to put KMS behind, so the root key cannot be used "through `kms:Sign`" without
re-implementing Biscuit's block-signature format, which was not attempted. KMS keys cannot be exported
either, so the charity root is handled differently from every other key:

- The 32-byte seed is generated by KMS (`GenerateDataKey` on a symmetric key) and stored only as a
  KMS-encrypted blob in `GLASSBOX_CHARITY_SEED_CIPHERTEXT`. `keyctl wrap-charity-seed` prints the blob and
  the charity DID and discards the plaintext.
- At start the API decrypts it once with `kms:Decrypt`, under the encryption context
  `{"app":"glassbox","purpose":"charity-root-seed"}`, and holds the key in memory only.
- **KMS protects this one key at rest. At runtime it is in the API process's memory.** Anyone who can read
  that process's memory (or who can call `kms:Decrypt` on the wrap key with that context, which the IAM
  policy restricts to the API role) can obtain it, and KMS's guarantee that the key cannot be used outside
  KMS does not apply to it. Compared with every other key, it is the weakest link. Keep the API's role
  tight, and prefer short delegation expiries.
- The same in-memory key signs `delegation.grant` and `delegation.revoke` records (small, locally).

If biscuit-go gains a signer interface (or the project moves to a Biscuit implementation that has one), the
charity role can switch to a plain KMS Ed25519 key with no change to anything else, since it is already
just an Ed25519 DID.

## The vault data key

`NewVault()` with `GLASSBOX_VAULT_KMS_KEY` and `GLASSBOX_VAULT_KEY_CIPHERTEXT` unwraps a 32-byte AES key
once at start, under the encryption context `{"app":"glassbox","purpose":"vault"}`. The same refusal
rules apply: with the provider set (or the vault KMS key set), `DATA_KEY` and `GLASSBOX_DEV_KEYS=1` are
refused. The plaintext key is in process memory only. Rows are sealed with AES-GCM and bound to their row
id as associated data, as before.

## Message-size limit (important)

KMS accepts a `RAW` message of at most **4096 bytes**. Ed25519 in KMS signs the raw message (there is no
local hashing step that would keep the signature compatible), so a record that is larger than 4096 bytes in
its signing form (the JCS canonical JSON of the envelope without `sig`) **cannot be signed by a KMS-backed
signer**. There is deliberately no fallback: no truncation, no pre-hashing (that would produce a signature
nobody's verifier accepts), and no signing with a local key. Go returns `kms.ErrMessageTooLarge` before any
network call and Python raises `MessageTooLarge`, with the size and the limit in the message.

### What is now enforced

Every variable-length value that can reach a signed body is bounded where it enters, and the largest legal body of
every record type is checked by a test (the tests build the bodies with the real body builders, the real envelope
and `lib.Record.SigningSize`, require the result to be under half the limit, and sign it through a KMS-backed
signer on the fake, so a new field that grows a record fails CI). Measured maxima (bytes, including the envelope):

| Record | Largest legal | What bounds it |
|---|---|---|
| `case.decision` (with human review and a previous leaf) | 1010 | `rule_id` and every reason code at most 64 characters (checked in `ParseRule`) |
| `appeal.opened` / `appeal.resolved` | 418 / 655 | reason code (above); the appeal text is **not** in the record |
| `donation.received` | 512 | currency 3 to 5 upper-case letters, amount capped |
| `payout.resolution` | 655 | every id at its generated length, the evidence reference at most 120 characters (checked when the proposal is made) |
| `delegation.grant` | 1781 | at most 32 tools of at most 32 characters (checked in `POST /v1/delegations`, 400 otherwise) |
| `delegation.revoke` | 467 | fixed shape |
| `agent.action` / `gateway.block` | 724 / 677 even for a 1 MiB tool name or `case_id` | the tool name and the subject, which come from the agent's request, are replaced by their SHA-256 when longer than 128 bytes (`boundedField`) |
| `payout.sent` | 506 (954 with a 512-character `tx_ref`) | ids from the signed approval; `tx_ref` is a chain hash from our own connectors |
| `checkpoint.anchor` | 666 | `LOG_ID` at most 64 characters (checked at log start); chain name and 64-hex tx hash |
| checkpoint (the log's own signature) | 191 | same `LOG_ID` bound |
| payout approvals | not asserted by a test | fixed shape: case id, amount, DIDs and two hashes (a few hundred bytes) |

Python (`provenance`), enforced **when the signer is a KMS key** (local keys are unbounded, as before):

| Document | Bound | Largest legal signs |
|---|---|---|
| model manifest | `model` at most 128 characters, `source` 256, `license` 64, at most **16** `changes` each with `type` and `tool` at most 32 characters and no other fields | 3507 bytes (the log record for it carries only a count) |
| inference receipt | `attestation` at most 2048 bytes of canonical JSON, `prompt_template_version` at most 64 characters | 2798 bytes as a log record |
| any record via `sign_record` | total size | refused with the record type and the size |

The errors name the limit and what to shorten, for example "manifest has 17 changes; with KMS signing it may have at most
16 ... merge steps or keep the full change list in a separate file and record its hash", or "receipt attestation is 6000
bytes; ... store the quote elsewhere and put only its hash and location in attestation". A real TDX or SEV-SNP quote is
several kilobytes, so attested receipts must carry a hash and a location, not the quote, when signed through KMS.

### Remaining exposure

- **Not enforced by the type system**: the bounds hold because each producer applies them. A *new* record type, or a new
  free-text field in an existing one, can still cross 4096 bytes and fail at signing (an error, never a bad record); the
  size tests only cover the types and builders that exist. Add a builder and a test with any new record type.
- **Staff ids** (`reviewer`, `granted_by`, `revoked_by`) come from the `staff` table, which no API endpoint writes (seed or
  operator SQL). The tests use 64 characters; a staff id of thousands of characters would break signing of the records that name it.
- **`payout.sent.tx_ref`** is not truncated: it is a transaction hash from our connectors (64 hex characters), and the test
  allows several times that. A connector that returned kilobytes would fail to sign the record after the money moved (the
  gateway logs that loudly, see below).
- **`rule.publish`** carries the whole rule and is signed by a staff member's own key (in the browser), not by a KMS key, so
  the limit does not apply; the log accepts bodies up to 1 MiB.
- The log's `/v1/entries` accepts a record up to 1 MiB, but it never signs records (its key signs checkpoints only), so an
  oversized record from an allowed signer is a problem for that signer, not for the log.
- Services outside this repository (`inference`, `publisher`) that call the Go library directly are not bounded by anything
  in the Go code; the Python helpers above are the bounded path for them.
- Changing the limits is a one-line edit, but raising them does nothing about KMS's real maximum. The alternative
  (`ED25519_PH_SHA_512` over a digest) would need verifier changes everywhere (Go, Rust, WASM, contracts) and is not done.

Services that sign through KMS should treat `ErrMessageTooLarge` / `MessageTooLarge` as a bug in the record producer,
not retry it.

## Python: provenance and agents

`provenance/glassbox_provenance/kms.py` is the Python signer with the same rules as Go. Install the optional extra only if
you use it (nothing changes otherwise; boto3 is imported only when the provider is selected):

```
pip install -e "./provenance[aws]"
GLASSBOX_KEY_PROVIDER=aws-kms   GLASSBOX_PUBLISHER_KMS_KEY=<key id/ARN/alias>   # also GLASSBOX_INFERENCE_KMS_KEY, any role
```

- `Signer.from_env(role)` (used by the CLI `sign` / `publish` and by the receipt sink) returns a `KmsSigner` when the provider
  is `aws-kms`. The key must be `ECC_NIST_EDWARDS25519`, usage `SIGN_VERIFY`, offering `ED25519_SHA_512`; signing is `RAW`.
  The DID is derived from `GetPublicKey` (SPKI) once. Every signature is checked against that public key, and verifies
  with the existing verifier (`verify_sig`, Go, WASM).
- With the provider set, `GLASSBOX_DEV_KEYS=1` and `GLASSBOX_<ROLE>_KEY` are **refused**, a missing
  `GLASSBOX_<ROLE>_KMS_KEY` is an error naming the variable, and a `*_KMS_KEY` without the provider is refused too.
- A message over 4096 bytes is refused with a clear error before KMS is called (see the size section for the explicit
  manifest and receipt bounds).
- Agents and `LogClient` read `INTERNAL_TOKEN` through `glassbox_provenance.secretstore`: with
  `GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager` it is the secret named by `INTERNAL_TOKEN_SECRET_ID`, cached (5 minutes
  by default) and refreshed once after a `401`. Each agent's Biscuit bearer token (`intake`, `payout`, `support`,
  `payout_reader`) is the secret named by `GLASSBOX_<ROLE>_TOKEN_SECRET_ID` (for example
  `GLASSBOX_INTAKE_TOKEN_SECRET_ID`); with the provider set the plaintext `GLASSBOX_<ROLE>_TOKEN`, `INTERNAL_TOKEN` and
  `SEED_FILE` (`secrets/seed.json`) are refused, and the seed file is never read. A bearer token is a credential and is
  never logged. Without the provider tokens come from `GLASSBOX_<ROLE>_TOKEN` or the seed file as before.
- Tested with fakes only (`provenance/tests/fakes.py`, a boto3-shaped stub client). boto3 itself was not installed or run.

## ME ID check before paying (API side)

The ME Hub exposes ME ID through a REST query. Verified live (read-only) on 2026-11-27:
`GET {REST}/metaearth/did/did?address=<me1...>` answers `{"info":{"did":"...","address":"me1...","pubkey":"...",
"status":"DID_STATUS_ACTIVE","regionId":"me_earth","kycLevel":"KYC_LEVEL_TWO","sub_account":""}}`. The API can require that
a recipient's payout address has an active ME ID of a minimum KYC level. It is **off** unless `ME_ID_REQUIRED=1`:

| Variable | Meaning |
|---|---|
| `ME_ID_REQUIRED` | `1` turns the check on; `0` or unset is off; any other value is a startup error (a typo must not leave it off) |
| `ME_REST_URL` | the ME REST endpoint. Required when on, no default |
| `ME_ID_REGIONS` | optional comma list of Hub region ids (case-insensitive); an ME ID of another region is refused. The API checks it when an address is entered; the treasury contract does not. Set without the check on is an error |
| `ME_ID_MIN_KYC` | optional minimum, one of `KYC_LEVEL_NONE`, `KYC_LEVEL_ONE`, `KYC_LEVEL_TWO`, `KYC_LEVEL_THREE`, `KYC_LEVEL_FOUR`, `KYC_LEVEL_FIVE`. Unset means an active ME ID is enough. A minimum while the check is off is an error |

The level names and numbers are the Hub's published enum (`proto/metaearth/did/did.proto` in `github.com/openmetaearth/me-hub`): NONE=0, ONE=1, TWO=2, THREE=3, FOUR=4, FIVE=5; the status enum is `DID_STATUS_INACTIVE`=0 and `DID_STATUS_ACTIVE`=1. Only `KYC_LEVEL_TWO` and `DID_STATUS_ACTIVE` were seen on the live node; an unknown name fails closed.
**Any other level name (for example a higher one we have not seen) is unknown and fails closed**: with a minimum configured
the address is refused until the name is added to the table in `services/api/meid.go` on purpose.

Where it applies:

1. **When an address is accepted**: `POST /v1/applications` with a `payout_address` and `PUT /v1/applications/{id}/payout-address`.
   `400` with a plain-language message if the address has no ME ID, is not active, or has too low a KYC level; `503`
   ("We could not check this address's ME ID right now ... try again later") if the lookup cannot be made. Never silently accepted.
2. **Again, with a fresh lookup, in `GET /internal/payouts/chain-recipient`**, the endpoint the gateway calls just before
   paying, because identity can lapse between approval and payout. A refusal is `403` with `"code":"me_id_refused"` and a lookup
   failure is `503` with `"code":"me_id_unavailable"`; neither reveals the address or salt. The gateway turns them into
   `ErrIdentityRefused` / `ErrIdentityUnavailable`, marks the payout `failed` with the reason (a new nullable
   `payouts.failure_reason` column, migration 0004) and returns `422` / `503` to the agent; no transaction is sent. A failed
   payout can be retried once the identity is fine again.

Fail-closed cases (all tested with `httptest` fakes using the exact live JSON): `404`, empty `info`, status other than
`DID_STATUS_ACTIVE`, unknown or empty or wrongly-cased KYC level (when a minimum is set), an answer about a different
address, any other HTTP status, unparsable or oversized JSON, an unreachable endpoint and a cancelled request.

**This is an API-side check, not an on-chain one.** A compromised or modified API could skip it, and the treasury contract does
not enforce it. It also trusts whatever the configured `ME_REST_URL` answers (use an endpoint you control or trust). The lookup is
not cached. The live query was not made by this code (tests use fakes); the REST path, field names and the `404` behaviour for an
address without an ME ID are as observed or assumed, and should be confirmed against a real node.

## chainsync: registering delegations, funding fees and mirroring admin actions

`services/chainsync` is a reconciler that makes three chain chores automatic, **without a powerful key
in the API server**. The public log is its source of truth: it never asks the API what to do and has no
inbound interface that can change what it does (its port serves `/healthz`, `/status`, `/metrics` only).

1. **Delegations.** Every `delegation.grant` that moves money (its tools include `treasury.pay` and
   `per_tx_usd` is above zero), is not expired and is not revoked, is registered on the delegations
   contract with `agent` = the gateway's chain account; every `delegation.revoke` is sent as `Revoke`.
   Only records **signed by `CHARITY_DID`** count; any other signer is ignored and counted
   (`ignored_foreign_signer` in `/status`). USD caps are converted to the contract's integer cents
   exactly: a figure that is not whole cents (12.345, 0.1+0.2) or is above `CHAINSYNC_MAX_PER_TX_USD` /
   `CHAINSYNC_MAX_PER_PERIOD_USD` is refused and reported, never rounded. If the chain already holds a
   record that differs from the log's, it is **not** overwritten: an alert appears in `/status` and
   `/metrics` (`chainsync_alerts_by_kind{kind="diverged"}`).
2. **Funding.** The gateway account and `FUND_ADDRESSES` (for example the anchor operator) are topped
   up from the funder key when their balance falls below `FUND_MIN_UMEC`. Targets are only that
   allowlist, never an address from the log or the API. A rolling 24-hour budget
   (`FUND_DAILY_BUDGET_UMEC`, kept in `CHAINSYNC_DATA_DIR/funding-ledger.json` so a restart cannot reset
   it) bounds everything sent, and the funder never goes below `FUND_FUNDER_RESERVE_UMEC` (the fee of the
   send counts). `chainctl fund --to ADDR --amount N --yes` uses the same rules and the same ledger (without `--yes` it only prints the plan; it
   also needs `ME_EXPECT_CHAIN_ID`, which must match the node's network).
3. **Admin actions into the log.** Every `wasm-glassbox_admin` event on the treasury, anchor and
   delegations contracts becomes one signed `treasury.admin` record (contract name and address, action,
   the event's attributes, tx hash, block height, event index), once: the subject is
   `chaintx_<txhash>_<event index>`, and the log is checked before appending, so a restart or a second
   instance never duplicates. Attributes are bounded (cut with an explicit `...[truncated N bytes]`
   marker, surplus ones counted in `attributes_omitted`) so the record always fits the 4096-byte KMS limit.
   The web app shows them as, for example, "Treasury: paused".

### The keys it needs

| Key | Variable | What it can do on chain |
|---|---|---|
| delegations admin | `ME_ADMIN_KMS_KEY` | register and revoke delegations, change the delegations admin list. Nothing else: it is not the treasury admin or the anchor admin. |
| funder | `ME_FUNDER_KMS_KEY` | send the fee denom, only as far as the budget and reserve allow, and only to the allowlist. Not an admin of any contract. |
| record signer | `GLASSBOX_CHAINSYNC_KMS_KEY` | sign `treasury.admin` records. Its DID must be bound to `treasury.admin` in `LOG_ALLOWED_SIGNERS` (`<did>=treasury.admin`, DID from `keyctl did --key alias/glassbox-chainsync`). |

The gateway's address comes from `ME_GATEWAY_ADDRESS` (preferred: no key variable of the gateway is then
needed here) or is derived from the public key of `ME_AGENT_KMS_KEY` (`kms:GetPublicKey` only, no `Sign`).
If both are set and disagree, chainsync refuses to start. The admin and funder keys must be different
accounts (checked at start).

Create the two chain keys and the record key like the others (`ECC_SECG_P256K1` for `me-admin` and
`me-funder`, `ECC_NIST_EDWARDS25519` for `chainsync`, see "Creating the keys"), then `keyctl address` for the
funder and admin accounts. The admin account must hold some fee money (add its address to
`FUND_ADDRESSES` so chainsync keeps it funded), and the funder needs the float it will hand out.

### Minimum IAM

chainsync's role may `kms:Sign` and `kms:GetPublicKey` on exactly three keys (me-admin, me-funder,
chainsync) and `kms:GetPublicKey` on the gateway agent key if `ME_GATEWAY_ADDRESS` is not set. Its
`secretsmanager:GetSecretValue` is on `INTERNAL_TOKEN` only (the log append token). Nothing else: no
`Decrypt`, no other keys. Its network access is the log, the chain's REST endpoint and AWS.

```json
{ "Version": "2012-10-17", "Statement": [{
    "Sid": "ChainsyncKeys", "Effect": "Allow",
    "Action": ["kms:Sign", "kms:GetPublicKey"],
    "Resource": ["arn:aws:kms:<region>:<account>:key/<me-admin-key-id>",
                 "arn:aws:kms:<region>:<account>:key/<me-funder-key-id>",
                 "arn:aws:kms:<region>:<account>:key/<chainsync-key-id>"] },
  { "Sid": "GatewayAddressDerivation", "Effect": "Allow",
    "Action": "kms:GetPublicKey",
    "Resource": "arn:aws:kms:<region>:<account>:key/<me-agent-key-id>" }] }
```

### Why the admin key lives here and not in the API

The API is the most exposed service: it takes requests from the internet and from staff browsers, and it
holds the charity key (which signs the grant and revoke records) and the rules key. If it also held the
delegations admin key, anyone who took over the API could register a delegation with any cap and
spend from the treasury within the contract's other limits. Putting the admin key in a separate service
with no inbound API and an allow-list of exactly one action (mirror what the charity key already signed
into the public log) means a compromised API has to *forge a charity-signed record* to get anything on
chain, and that is visible in the log to everyone.

### What a compromised API can and cannot do to chainsync

- **Cannot** make chainsync register or revoke anything: it ignores records not signed by the charity
  key, and the API has no channel to chainsync except the log.
- **Cannot** change where money goes: the gateway address is configuration, and funding targets are an
  allowlist in configuration.
- **Cannot** exceed the ceilings: `CHAINSYNC_MAX_PER_TX_USD` / `_PER_PERIOD_USD` are configuration; a
  grant above them is refused even if validly signed.
- **Can** (it holds the charity key) write a validly signed grant: chainsync will register it if it is
  within the ceilings, exactly as the old manual step would have after an admin looked at it. The
  ceilings and the contract's own global cap are the bound. Keep the ceilings tight, watch the log, and
  use the kill switch below.
- **Can** make chainsync busy (many records) but not make it send more than the funding budget or
  anything outside the allowlist; every Register/Revoke costs the admin account a fee, which is bounded
  by the funder's budget for that account.
- **Can** append a record with the subject chainsync will use for an event, but chainsync only accepts
  an existing record as its own if it verifies, is signed by chainsync's own key and names the same
  transaction and event, so the real record is still written.

### Runbook: dry run first, then live

1. Deploy with `CHAINSYNC_DRY_RUN` unset. **Dry run is the default**: it reads the log and the chain,
   computes exactly what it would do (see the logs, and `pending` and the `would_*` counters in
   `GET :8084/status`), and sends nothing and appends nothing. Only `CHAINSYNC_DRY_RUN=0` acts; any other
   value, including `false`, stays a dry run.
2. Check `/status`: `alerts` is empty, `pending` lists what you expect (grants to register, accounts to
   fund, admin events to mirror), `ignored_foreign_signer` is 0 (or explained), the `funder` block shows
   the budget and targets you intended, and the admin, funder and gateway addresses are the right ones.
3. Fund the admin and funder accounts. Set `CHAINSYNC_DRY_RUN=0` and restart. It acts on the next pass.
4. Watch `/metrics`: `chainsync_alerts` must stay 0 (a `diverged` alert means the chain and the log
   disagree about a delegation: investigate, nothing was changed), `chainsync_consecutive_failures` 0.
   After repeated failures it backs off exponentially (up to 10 minutes) and never loops tight.
5. **Kill switch:** create the file named by `CHAINSYNC_PAUSED_FILE` (default
   `<CHAINSYNC_DATA_DIR>/PAUSED`). While it exists no transaction is sent (the passes keep running and
   `/status` shows `paused` and what is pending). Admin events are still copied into the log: that is an
   audit duty, not a transaction. Remove the file to resume. To stop everything, scale the deployment to
   zero.
6. Rotating a key: stop chainsync, change the variable, start it in dry-run first. The budget ledger and
   the events cursor are in `CHAINSYNC_DATA_DIR`: keep that directory on a persistent volume; losing it
   resets the 24-hour budget (so empty or mount it deliberately) but cannot duplicate a mirrored record.

## Terraform

`infra/terraform/aws` creates what "Creating the keys" above does by hand, plus the secret shells, one least-privilege IAM
policy per service and IRSA roles: the nine Ed25519 keys (log, api, rules, gateway, payout, anchor, inference, publisher,
charity), the four secp256k1 keys (me-operator, me-agent, me-admin, me-deployer), the two symmetric wrap keys, aliases and key
policies, and outputs with the `keyctl did` / `keyctl address` / `keyctl wrap-*` commands to run. Every key and secret has
`prevent_destroy`, keys use the maximum 30-day deletion window, and no secret value is ever set by Terraform. It has been
formatted and passes `terraform validate` (hashicorp/aws 6.74.0, which accepts the Ed25519 key spec), but it has **not been
planned or applied** against any AWS account. See its README for what only a reviewed `plan` can show.

## Latency, cost and availability

- Every record is one KMS round trip (`Sign`, plus a local verification). Expect tens of milliseconds
  within a region and more across regions; measure it. Appends are not batched. The API signs while a
  database transaction is open in some paths, so KMS latency becomes transaction time; watch for lock
  contention under load.
- The log signs once per tree size (cached). `GetPublicKey` and `Decrypt` are start-up calls only, and DIDs
  are never re-derived at runtime.
- KMS bills a monthly charge per key and per request, asymmetric requests more than symmetric, and
  enforces per-account, per-region request quotas that are shared across all keys of a key type. Check the
  current price list and Service Quotas for `Sign` on Ed25519 and secp256k1 keys before sizing; do not
  rely on numbers copied here. SDK retries (default 3 attempts) absorb throttling; a persistent shortage
  surfaces as signing errors.
- KMS is on the critical path. If it is unreachable, services cannot sign: appends fail with an error
  (nothing is written unsigned), `GET /checkpoint` returns 503, and chain transactions are not sent.
  There is no cache of signatures or offline mode, by design.
- Each KMS call has a 10 second ceiling unless the caller's context is shorter.

## Rotation and its limits

**Asymmetric KMS keys do not rotate automatically.** AWS supports automatic rotation only for symmetric
keys. "Rotating" a signer means creating a new key, which has a **new public key, hence a new DID or a new
chain address**, and updating everything that pinned the old identity. Old records stay valid forever
(they name the old DID and verify against it); the old key is only needed to *produce* signatures, so after
cut-over it can be disabled (not deleted) and kept for audit.

Runbook for rotating a record signer (log, api, rules, gateway, payout, anchor):

1. Create the new key and alias (`alias/glassbox-<role>-2`), grant the service role access, run
   `keyctl did` on it.
2. Add the new DID, bound to the same record types, to the log's allowed signers (`LOG_ALLOWED_SIGNERS`) **before**
   switching the service, and keep the old DID listed until the service has switched everywhere.
3. Point the service at the new key (`GLASSBOX_<ROLE>_KMS_KEY`) and restart it. Its records now carry the new
   `signer` DID.
4. Update everything that pins the identity:
   - **log key**: `LOG_SIGNER_DID` on the anchor, every verifier or mirror that pins the log's DID, and the
     anchor contract's `log_pubkey`. The contracts have no way to change that field, so the anchor
     contract has to be instantiated again (or migrated, which needs an admin set at instantiation, and
     none is set). Checkpoints anchored under the old contract keep verifying against the old key.
   - **rules key**: the treasury contract's `rules_pubkey` is fixed at instantiate with no rotation path
     (the README lists governance as undecided). A new rules key means a new treasury contract and moving
     funds, which the contract also has no function for. Decide this before real money.
   - **charity key**: the charity DID is stamped on every new record and signs every Biscuit token, so all
     delegations must be reissued and re-registered, the gateway restarted (it caches the root key), and
     `CHARITY_DID` updated on the anchor. This also needs a new `GLASSBOX_CHARITY_SEED_CIPHERTEXT`.
   - **api / gateway / payout / anchor**: only the log's allowed-signers list pins them; nothing else in
     this repository does.
5. After a quiet period, remove the old DID from the allowed list and disable the old key.

Runbook for a chain key (`ME_OPERATOR_KMS_KEY`, `ME_AGENT_KMS_KEY`, `ME_ADMIN_KMS_KEY`):

1. Create the new `ECC_SECG_P256K1` key, run `keyctl address --prefix <prefix>`, fund the new account so it
   exists on chain.
2. Contracts' lists are fixed at instantiate (anchor `operators`, delegations `admins`; no execute message
   edits them), so a new operator or admin address needs a new contract instance. Plan that
   as a redeployment and update `ME_ANCHOR_CONTRACT` / `ME_DELEGATIONS_CONTRACT` (and the treasury's
   `delegations` link).
3. The agent key: every delegation names the agent's chain address. Register new delegations for the new
   address with `chainctl` (a delegation id cannot be re-registered) and revoke the old ones, then point
   the gateway at the new key. The Biscuit token's agent DID is the agent's own identity and is not
   affected.

The symmetric wrap keys do support automatic rotation (`enable-key-rotation`, shown above): KMS keeps old
key material for old ciphertexts, so the wrapped vault key and charity seed keep decrypting and nothing needs
re-wrapping. Rotating the *data key itself* (a new vault key, re-encrypting every sealed row) is not
implemented: the vault holds a single key.

## What is not verified

- Nothing has run against real AWS KMS. The fake follows the documented rules (key spec vs algorithm vs
  message type, the 4096-byte limit, DER ECDSA output, encryption-context matching) but a real key may
  differ in ways the fake cannot show: the exact `GetPublicKey` encoding for Edwards25519 and secp256k1
  (parsed as standard SPKI; checked only against SPKI built by the test fake), whether the account has
  Ed25519 keys available in the chosen region, quota behaviour and latency.
- The SDK request format was checked against a local HTTP stand-in, not against AWS.
- IAM and key policies above are written from the documentation and were not applied anywhere.
- IRSA wiring in `infra/k8s` is declared (`serviceaccounts.yaml`) but was never applied. `infra/terraform/aws` is formatted and passes `terraform validate`, but was never planned or applied.
- Secrets Manager: the Go adapter was checked against a local HTTP stand-in (request and response shape of
  `GetSecretValue`), not against AWS; rotation behaviour (the AWSCURRENT stage, the refresh timings above) was tested with an
  in-memory fake. The Python KMS and Secrets Manager adapters were tested with boto3-shaped stubs; boto3 was not installed or called.
- The API's ME ID lookup now runs against the live testnet node (the Apply page shows its answer). It was first made once, by hand and read-only, to learn the response shape; the rest of this list is unchanged.
- The interop module (`lib/chain/interop`, the official Cosmos SDK types) was not run: the transaction
  encoder did not change. KMS transactions were checked with the in-process node's independent verifier
  (64 bytes, scalars in range, low-S, valid for the account's public key).

## Behaviour changes in this integration

Secrets, Python, size limits and ME ID (this round):

- `GLASSBOX_SECRETS_PROVIDER` (new). Default behaviour is unchanged. `lib.BearerAuthSource` and `LogClient.TokenSource` are new
  alongside the old `BearerAuth` and `Token`. `isInternalOrStaff` now compares in constant time.
- The API's `NewApp` is now a wrapper over `NewAppWith(ctx, pool, resolver)`; `cmd/seed` reads its tokens and `DATABASE_URL`
  through the same resolver.
- New limits that reject input which was previously accepted: `rule_id` and reason codes over 64 characters, a delegation
  with more than 32 tools or a tool name over 32 characters, `LOG_ID` over 64 characters. The gateway replaces a tool name or
  `case_id` longer than 128 bytes with its SHA-256 in `gateway.block` / `agent.action` records.
- `POST /internal/payouts/{id}/complete` accepts an optional `reason` for `failed`; migration `0004_payout_failure_reason.sql`.
- Python: `Signer.from_env` can return a KMS signer; `LogClient` resolves `INTERNAL_TOKEN` through `secretstore`; manifests,
  receipts and records signed with a KMS key are bounded.
- Go SDK: `aws-sdk-go-v2` v1.41.2 and `service/secretsmanager` v1.41.2 (go 1.23); `lib/go.mod` and the four services' `go.mod` / `go.sum`
  changed accordingly (`aws-sdk-go-v2` moved from v1.41.1 to v1.41.2, `smithy-go` v1.24.1).

KMS integration (earlier):

- `lib.Signer` gained `SignE` / `SignContext`; `Record.Sign`, `Approval.Sign` and a new `SignCheckpointE` use
  them, so signing errors propagate. `Signer.Sign` and `SignCheckpoint` are unchanged for local keys and
  panic for a KMS-backed signer (never return a made-up signature).
- `chain.Config` gained `KMSKeyID`, `KMS` and `Signer`; exactly one of `PrivateKey`, `KMSKeyID` and `Signer`
  may be set. `Client.BuildSignedTx` is unchanged; `Execute` signs with the request context.
- The log validates every entry of `LOG_ALLOWED_SIGNERS` as an Ed25519 `did:key` (before, any string was
  accepted and a non-DID could never verify anyway), and caches the checkpoint per tree size.
- The gateway now logs when a `payout.sent` record cannot be signed or appended after a payout went out.
