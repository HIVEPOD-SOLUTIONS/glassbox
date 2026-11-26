# glassbox-delegation

Biscuit tokens that say what each agent may do. Used by the gateway (FFI or sidecar) and the
delegation service. The Go twin is `lib/delegation` (`biscuit-go/v2` v2.2.0); the two issue and
authorize interchangeably.

## Token format (spec 5.4)

All money is **integer cents** (Datalog integers are `i64`; no floats anywhere).

```
// authority block, signed by the charity root key
agent("did:key:z6MkPayoutAgent");
right("treasury", "pay");                     // one right(server, op) per tool
check if time($t), $t <= 2026-12-31T23:59:59Z;
// money tokens only (per_tx_cents > 0):
check if amount_cents($a), $a <= 25000;       // per-payout cap
check if period_total_cents($p), $p <= 500000; // rolling-period cap
check if approval_valid(true);                // rules service signature checked by the gateway
check if recipient_verified(true);

// gateway authorizer adds facts from TRUSTED sources only:
time(...); operation("treasury", "pay"); amount_cents(...); period_total_cents(...);
approval_valid(true); recipient_verified(true);
allow if right($s, $o), operation($s, $o);
deny if true;
```

Tokens are short-lived (24 h) and re-issued by a scheduler. Revocation is immediate (Valkey set
keyed by `token_hash`, plus the on-chain delegations contract). The crate computes the id
(`token_hash` = `sha256:<hex of the token bytes>`); the revocation set itself lives in the gateway.

## API

| Function | What |
|---|---|
| `issue(root, agent_did, &TokenCaps, expiry)` | mint a token; same authority block as Go's `Issue` |
| `authorize(root_pub, token, &Request)` | verify the signature chain and run the authorizer; returns a `Verdict` |
| `verify_signature(root_pub, token)` | signature chain only |
| `attenuate(token, &Attenuation)` / `attenuate_with_checks(token, checks)` | append a narrowing block, offline, no root key |
| `token_hash(token)` | revocation id |
| `Caps::allows(amount, period_spent)` | the cap arithmetic, overflow-safe |

`Verdict.failed_check_name()` uses the Go names: `token_malformed`, `token_signature`, `tool_name`,
`amount_cap`, `period_cap`, `approval_valid`, `recipient_verified`, `expired`, `no_matching_right`
(empty when allowed). As in Go, when several checks fail the first of amount, period, approval,
recipient, expiry wins; failed checks take precedence over `no_matching_right`.

Expiry is inclusive (`now == expiry` is allowed) and has one-second resolution.

## Interop status

- Rust `biscuit-auth` **6.0.0** reads and verifies tokens written by `biscuit-go/v2` v2.2.0, including
  Go-attenuated tokens. `lib/testdata/vectors.json` holds Go-issued tokens and Go's verdicts for
  about 30 requests; `tests/vectors.rs` asserts Rust reaches the same verdict, check name and agent.
- Rust-issued tokens carry the same authority block as Go's (compared as printed Datalog) and
  Rust-attenuated blocks match Go's. `lib/testdata/rust_tokens.json` holds Rust-issued tokens, and
  `go test ./ -run TestRustIssuedTokens` in `lib/` asserts Go verifies them and agrees with Rust.
  Regenerate with `GLASSBOX_WRITE_RUST_TOKENS=1 cargo test -p glassbox-delegation`.
- Tokens are not byte-reproducible (each embeds a random ephemeral key), so vectors store the
  token bytes.

## Known sharp edges

- `biscuit-go` v2.2.0 hard-codes a 2 ms limit on running the Datalog world. Under load Go's
  `Authorize` could deny with `world runtime limit: timeout` or allow with an empty agent (that is
  why the original Go delegation tests were flaky). `lib/delegation` now retries and can report
  `authorizer_timeout`, a name the Rust crate never produces; the Go vector test also retries
  on its own so it never records a timeout as a verdict. This crate runs with a 250 ms budget.
- Biscuit signature checks and Datalog `time()` use whatever clock the gateway puts in `Request.now`;
  never take it from agent input.
