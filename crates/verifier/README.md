# glassbox-verifier

Pure-Rust verifier for Glassbox. It mirrors the Go library in `lib/` and the browser code in
`web/src/lib/verify.ts`, and checks without trusting the server:

- RFC 8785 (JCS) canonical JSON: `jcs::canonicalize_str`
- leaf hashes `SHA-256(0x00 || JCS(record))`: `leaf_hash`
- record signatures over JCS(record without `sig`), signer a `did:key` ed25519: `verify_record_sig`
- RFC 9162 inclusion and consistency proofs: `verify_inclusion`, `verify_consistency`
- checkpoint notes and signatures: `verify_checkpoint`
- rules-service payout approvals: `verify_approval`

Hashes are `sha256:<hex>`, signatures `ed25519:<std base64>`.

## Tests

```
cargo test -p glassbox-verifier
```

`tests/vectors.rs` loads `lib/testdata/vectors.json`, which the Go code generates, and asserts Rust
agrees with Go on every JCS case, leaf hash, signature verdict, root, inclusion and consistency
proof (and that corrupted proofs fail), checkpoint and approval. Regenerate the file with
`cd lib && GLASSBOX_WRITE_VECTORS=1 go test ./ -run TestVectors`.

## WASM

`make wasm` at the repo root runs `wasm-pack build --target web --out-dir ../../web/src/verifier-wasm`.
The `#[wasm_bindgen]` exports are compiled automatically for `wasm32` (or with `--features wasm` on the
host). Without wasm-pack:

```
cargo build --target wasm32-unknown-unknown --release -p glassbox-verifier
wasm-bindgen --target web --out-dir <dir> target/wasm32-unknown-unknown/release/glassbox_verifier.wasm
```

(`wasm-bindgen-cli` must match the `wasm-bindgen` version in `Cargo.lock`.) Release profile is
`opt-level = "s"` with LTO; the raw module is about 330 KB. Rust 1.96 emits multi-value returns, so very
old runtimes (Node 14) cannot load the module; browsers and current Node can.

Exports (JSON strings in, JSON or bool out):

| JS | Returns |
|---|---|
| `jcs(json)` | canonical string (throws on bad JSON) |
| `leafHash(recordJson)` | `sha256:<hex>` (throws) |
| `verifyRecordSig(recordJson)` | `{"ok":true}` or `{"ok":false,"error":"..."}` |
| `verifyInclusion(leaf, index, size, proofJson, root)` | bool |
| `verifyConsistency(first, second, root1, root2, proofJson)` | bool |
| `verifyCheckpoint(checkpointJson)` | `{"ok":...}` |
| `verifyApproval(approvalJson, rulesDid, caseId, nowRfc3339)` | `{"ok":...}` |

`proofJson` is a JSON array of `sha256:<hex>`.
