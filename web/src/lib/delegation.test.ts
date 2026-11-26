// The Rust delegation crate, as the browser runs it, must reach the same verdicts as the Go gateway.
import { beforeAll, describe, expect, it } from "vitest";
import { loadWasm, vectors } from "../test/setup";

let d: ReturnType<typeof loadWasm>["delegation"];
beforeAll(() => void (d = loadWasm().delegation));

// did:key (ed25519) for a raw 32-byte key given as hex.
const B58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";
function didOf(hex: string) {
  const bytes = [0xed, 0x01, ...(hex.match(/../g) ?? []).map((h) => parseInt(h, 16))];
  let n = bytes.reduce((acc, b) => acc * 256n + BigInt(b), 0n);
  let s = "";
  while (n > 0n) (s = B58[Number(n % 58n)] + s), (n /= 58n);
  return "did:key:z" + s;
}

describe("WASM delegation against the Go vectors", () => {
  it("reads a Go-issued money token and checks it against the root key", () => {
    const tok = vectors.biscuit.tokens[0];
    const out = JSON.parse(d.inspectToken(tok.token_b64, didOf(vectors.biscuit.root_pub)));
    expect(out.ok).toBe(true);
    expect(out.signature.valid).toBe(true);
    expect(out.summary.moves_money).toBe(true);
    expect(out.summary.tools).toContain("treasury.pay");
    expect(out.token_hash).toBe(tok.token_hash);
  });

  it("rejects the wrong root key and a token that is not one", () => {
    const tok = vectors.biscuit.tokens[0].token_b64;
    expect(JSON.parse(d.inspectToken(tok, vectors.keys.api)).signature.valid).toBe(false);
    expect(JSON.parse(d.inspectToken("definitely not a token", vectors.keys.api)).ok).toBe(false);
  });

  it("reaches Go's verdict, including which check failed, in every case", () => {
    let ran = 0;
    for (const t of vectors.biscuit.tokens)
      for (const c of t.cases) {
        const req = { ...c.request, now_unix: Math.floor(Date.parse(c.request.now) / 1000) };
        const out = JSON.parse(d.authorizeToken(t.token_b64, didOf(c.root_pub), JSON.stringify(req)));
        expect(out.allowed, `${t.name}/${c.name}`).toBe(c.expect.allowed);
        expect(out.failed_check, `${t.name}/${c.name}`).toBe(c.expect.failed_check);
        ran++;
      }
    expect(ran).toBeGreaterThanOrEqual(15);
  });
});
