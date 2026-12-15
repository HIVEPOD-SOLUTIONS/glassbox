import { readFileSync } from "node:fs";
import { webcrypto } from "node:crypto";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { LogEntry } from "./demo-data";
import { p256DidPub, verifySignature } from "./verify";
import { signRecordWithPasskey, type SigningKey } from "./sign";
import { bytesToB64u } from "./staff-passkeys";
import { useVerifier } from "./wasm-verifier";
import { loadWasm } from "../test/setup";

type Vector = { name: string; record: LogEntry["record"]; sig_valid: boolean };
// Written by lib/webauthnsig_test.go; the Rust and Go verifiers read the same file.
const vectors: Vector[] = JSON.parse(readFileSync(new URL("../../../lib/testdata/webauthn_vectors.json", import.meta.url), "utf8"));

const B58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";
function didOf(raw65: Uint8Array): string {
  const compressed = new Uint8Array(33);
  compressed[0] = 2 + (raw65[64] & 1);
  compressed.set(raw65.slice(1, 33), 1);
  const bytes = [0x80, 0x24, ...compressed];
  let n = 0n;
  for (const b of bytes) n = (n << 8n) | BigInt(b);
  let s = "";
  while (n > 0n) (s = B58[Number(n % 58n)] + s), (n /= 58n);
  return "did:key:z" + s;
}

// Both verifiers: the Rust one compiled to WASM (primary), and the WebCrypto fallback.
const verifiers: [string, () => void][] = [
  ["WASM", () => void loadWasm()],
  ["WebCrypto fallback", () => useVerifier(null)],
];
describe.each(verifiers)("passkey signatures verify the way Go does (%s)", (_which, use) => {
  beforeEach(use);

  it.each(vectors.map((v) => [v.name, v] as const))("%s", async (_n, v) => {
    expect(await verifySignature(v.record)).toBe(v.sig_valid);
  });

  it("decodes a did:key to the same point it was made from", async () => {
    const kp = await webcrypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign"]);
    const raw = new Uint8Array(await webcrypto.subtle.exportKey("raw", kp.publicKey));
    expect(Array.from(p256DidPub(didOf(raw)))).toEqual(Array.from(raw));
  });

  it("refuses an ed25519 did and a mangled one", () => {
    expect(() => p256DidPub("did:key:z6MkhaXgBZDvotDkL5257faiztiGiC2QtKLGpbnnEGta2doK")).toThrow();
    expect(() => p256DidPub("did:web:example.org")).toThrow();
  });
});

describe.each(verifiers)("signRecordWithPasskey (%s)", (_which, use) => {
  beforeEach(use);
  afterEach(() => vi.unstubAllGlobals());

  // A stand-in authenticator: ES256, user present and verified, signing what the browser would hand it.
  async function authenticator(flags = 0x05) {
    const kp = await webcrypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, true, ["sign"]);
    const raw = new Uint8Array(await webcrypto.subtle.exportKey("raw", kp.publicKey));
    const credId = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8]);
    const key: SigningKey = { credential_id: bytesToB64u(credId), name: "Test", did: didOf(raw) };
    const get = vi.fn(async (opts: CredentialRequestOptions) => {
      const pk = opts.publicKey!;
      const clientDataJSON = new TextEncoder().encode(JSON.stringify({ type: "webauthn.get", challenge: bytesToB64u(pk.challenge as Uint8Array), origin: "https://x.example" }));
      const authenticatorData = new Uint8Array(37);
      authenticatorData[32] = flags;
      const signed = new Uint8Array([...authenticatorData, ...new Uint8Array(await webcrypto.subtle.digest("SHA-256", clientDataJSON))]);
      const p1363 = new Uint8Array(await webcrypto.subtle.sign({ name: "ECDSA", hash: "SHA-256" }, kp.privateKey, signed));
      // WebAuthn hands back DER.
      const enc = (x: Uint8Array) => {
        let i = 0;
        while (i < 31 && x[i] === 0) i++;
        const v = x.slice(i);
        return v[0] & 0x80 ? [0x02, v.length + 1, 0, ...v] : [0x02, v.length, ...v];
      };
      const body = [...enc(p1363.slice(0, 32)), ...enc(p1363.slice(32))];
      const signature = new Uint8Array([0x30, body.length, ...body]);
      return { rawId: credId.buffer, response: { clientDataJSON: clientDataJSON.buffer, authenticatorData: authenticatorData.buffer, signature: signature.buffer } };
    });
    vi.stubGlobal("navigator", { credentials: { get } });
    return { key, get };
  }

  const unsigned = { v: 1, type: "rule.publish", ts: "2026-12-15T12:00:00Z", charity: "did:key:zc", subject: "rule_x", body: { rule_id: "x", version: 1, note: "café" } };

  it("produces a record the verifier accepts, signed as the passkey's did", async () => {
    const { key, get } = await authenticator();
    const rec = await signRecordWithPasskey<LogEntry["record"]>(unsigned as never, key);
    expect(rec.signer).toBe(key.did);
    expect(rec.sig.startsWith("webauthn-es256:")).toBe(true);
    expect(await verifySignature(rec)).toBe(true);
    const opts = get.mock.calls[0][0].publicKey!;
    expect(opts.userVerification).toBe("required");
    expect(opts.allowCredentials).toHaveLength(1);
  });

  it("is invalid once the record changes", async () => {
    const { key } = await authenticator();
    const rec = await signRecordWithPasskey<LogEntry["record"]>(unsigned as never, key);
    expect(await verifySignature({ ...rec, body: { ...rec.body, version: 2 } })).toBe(false);
    expect(await verifySignature({ ...rec, signer: (await authenticator()).key.did })).toBe(false);
  });

  it("is invalid when the device did not verify the person", async () => {
    const { key } = await authenticator(0x01);
    expect(await verifySignature(await signRecordWithPasskey<LogEntry["record"]>(unsigned as never, key))).toBe(false);
  });

  it("refuses when a different passkey than the chosen one answers", async () => {
    const { key } = await authenticator();
    await expect(signRecordWithPasskey(unsigned as never, { ...key, credential_id: bytesToB64u(new Uint8Array([9, 9])) })).rejects.toThrow(/different passkey/);
  });
});
