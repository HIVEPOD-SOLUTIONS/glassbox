# specs

Shared formats every component must agree on. Change these with care: they define what gets
signed and hashed.

- Canonicalisation: RFC 8785 (JCS) before any hash or signature.
- Hashes: `sha256:<hex>`. Signatures: `ed25519:<base64>`. Identities: `did:key` (plus ME addresses).
- Leaf hash: `SHA-256(0x00 || JCS(envelope))` (RFC 6962 leaf prefix).
- Recipient commitment: `SHA-256(salt || recipient_internal_id || case_id)`; the salt stays encrypted in the charity DB.

| File | What |
|---|---|
| `log-record.schema.json` | Envelope for every log record |
| `payout-approval.schema.json` | Approval the rules service signs before any payout |
| `inference-receipt.schema.json` | Receipt for each model call |
| `model-manifest.schema.json` | Signed model manifest |
| `facts/rent-v1.json` | Fact schema for the demo rent programme |
| `rules/emergency-rent-v3.json` | Example CEL rule |

The Biscuit delegation token format (Datalog) is in `crates/delegation/README.md`.
