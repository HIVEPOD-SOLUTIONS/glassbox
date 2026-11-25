# glassbox-delegation

Biscuit tokens that say what each agent may do. Used by the gateway (FFI or sidecar) and the
delegation service.

## Token format (spec 5.4)

```
// authority block, signed by the charity root key
agent("did:key:z6MkPayoutAgent");
right("treasury", "pay");
check if time($t), $t <= 2026-12-31T23:59:59Z;
check if amount_usd($a), $a <= 250;           // per-payout cap
check if period_total_usd($p), $p <= 5000;    // rolling 7-day cap
check if approval_valid(true);                // rules service signature checked
check if recipient_verified(true);

// gateway authorizer adds facts from TRUSTED sources only:
time(...); amount_usd(...); period_total_usd(...); approval_valid(...);
recipient_verified(...); operation("treasury", "pay");
allow if right($r, $op), operation($r, $op);
```

Tokens are short-lived (24 h) and re-issued by a scheduler. Revocation is immediate (Valkey set
plus the on-chain delegations contract).
