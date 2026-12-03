# Valkey (optional cache)

Valkey is an open-source Redis fork. Glassbox can use it as a cache. It is **off by default** and nothing
needs it: with it off, every service behaves as it did before it existed.

## Turning it on and off

| Variable | Default | Meaning |
|---|---|---|
| `VALKEY_ENABLED` | `0` | `1` turns it on, `0` turns it off. Anything else stops the service at start, so a typo cannot leave it in the wrong state. |
| `VALKEY_URL` | none | `redis://[user:password@]host:6379[/db]`, or `rediss://` for TLS. Required when enabled; ignored when disabled. |
| `VALKEY_URL_SECRET_ID` | none | With Secrets Manager (`GLASSBOX_SECRETS_PROVIDER=aws-secretsmanager`), the secret holding the URL. A plaintext `VALKEY_URL` is then refused, because the URL carries the password. |
| `VALKEY_OFF_FILE` | none | While this file exists the cache is bypassed, **without a restart**. `touch` it to switch off, delete it to switch back on (checked every second). |
| `VALKEY_TIMEOUT_MS` | `200` | The longest any one cache call may take (10 to 5000). |
| `VALKEY_KEY_PREFIX` | `glassbox:` | Namespace for every key. |
| `VALKEY_CA_FILE` | none | PEM of the CA that signed the server, for a provider that uses its own CA (Aiven). Empty uses the system roots, which is right for ElastiCache. Only for `rediss://`. |
| `VALKEY_DELEGATION_TTL_SECONDS` | `5` | Gateway only. How long an "active" delegation answer is reused (below). `0` turns that off; the most is 30. |

Both the API and the gateway read these. The state is logged at start (`valkey: on`, `disabled`).

Locally, `docker compose up valkey` starts a server, then set `VALKEY_ENABLED=1` and
`VALKEY_URL=redis://localhost:6379`. In production use a managed Valkey (Aiven, or ElastiCache for Valkey)
with a `rediss://` URL.

## What it does

1. **Revocation, shared.** When staff revoke a delegation, the API publishes the token's hash after the
   database commit. Every gateway replica then refuses that token at once, without asking the API. A
   gateway that learns of a revocation from the API publishes it too.
2. **Delegation status, briefly.** For tools other than `treasury.pay`, the gateway reuses the API's
   "this delegation is active" answer for a few seconds, so a busy agent does not ask the API on every
   call. Revoking clears the entry and publishes the revocation, which the gateway checks first; if the API
   could not reach Valkey at that moment, the stale entry ends on its own after the TTL. The token's own
   signed expiry is still checked on every call. Only "active" is kept, never "unknown", and only the
   delegation id is stored. **`treasury.pay` never uses it**: every payout asks the API.
3. **One passkey rate limit for all replicas.** The sign-in ceremony limit
   (`STAFF_RATE_LIMIT_PER_MINUTE`) is also counted in Valkey, so it holds however many API replicas run.
   The in-memory per-replica limit still applies, so Valkey can only make the limiter stricter.

## Running it in production

**ElastiCache** (Terraform, `infra/terraform/aws`): set `valkey_enabled = true` with `valkey_vpc_id`,
`valkey_subnet_ids`, `valkey_client_security_group_ids` and `valkey_auth_token_secret_id` (a secret you create
first holding the AUTH token). It creates the replication group (TLS, encryption at rest, AUTH, reachable only
from the client security groups), a `valkey-url` secret shell, and lets the API and gateway read it. After the
first apply, store `rediss://:<AUTH_TOKEN>@<valkey_primary_endpoint>:6379` in that secret, then set
`VALKEY_ENABLED=1` in `infra/k8s/config.yaml`. The network policies already allow 6379 to the VPC from the API
and gateway. Details in the module README.

**Aiven**: create a Valkey service, copy its Service URI (`rediss://default:<password>@<host>:<port>`), and
download the project CA certificate from the service page for `VALKEY_CA_FILE`. Aiven's port is not 6379 and
its address is public, so add that port to the HTTPS egress rule of the API and gateway network policies.
Restrict the service's allowed IP addresses to your cluster's egress addresses.

## What it never does

It is a speed-up and never a source of truth. Postgres and the chain decide every payout.

- It can only **add a refusal**, with one bounded exception: the delegation status cache can repeat a
  recent "active" answer for non-payout tools for at most `VALKEY_DELEGATION_TTL_SECONDS`. No key in Valkey
  can approve a payout: the gateway asks the API about every `treasury.pay`.
- **Off, down, slow, wrong password or wrong data all behave like no cache.** Errors are ignored by
  design. After three failures in a row a circuit breaker skips the cache for five seconds, so a dead server
  does not slow requests.
- Keys hold hashes only: token hashes, and a hash of the client address. Never a token, a name or an
  amount. Revocation keys last 30 days (far past any token's life); rate-limit keys last one window.
- A rate-limit counter is created with its expiry in the same write, so a crash cannot leave a counter
  that never expires and locks a caller out.

## Checking it

```bash
VALKEY_ENABLED=1 VALKEY_URL=redis://localhost:6379 go run ./services/api   # logs "api: valkey on"
docker run --rm -p 6379:6379 valkey/valkey:8
VALKEY_TEST_URL=redis://localhost:6379 go test ./lib/cache -run RealServer -v
```

The unit tests use an in-process fake server (`lib/cache/cachetest`). Setting `VALKEY_TEST_URL` also runs
the client against a real server.
