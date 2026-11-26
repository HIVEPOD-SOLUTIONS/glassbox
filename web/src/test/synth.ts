// Synthetic signed logs for scale tests: real ed25519 signatures and real Merkle roots, made with
// the same WASM the browser uses, so nothing about them is mocked except the network.
import crypto from "node:crypto";
import type { LogEntry } from "../lib/demo-data";

type W = { jcs(j: string): string; leafHash(j: string): string; merkleRoot(j: string): string };
const B58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";

export function signer() {
  const { publicKey, privateKey } = crypto.generateKeyPairSync("ed25519");
  const raw = Buffer.from(publicKey.export({ format: "jwk" }).x as string, "base64url");
  let n = [0xed, 0x01, ...raw].reduce((a, b) => a * 256n + BigInt(b), 0n);
  let s = "";
  while (n > 0n) (s = B58[Number(n % 58n)] + s), (n /= 58n);
  return { did: "did:key:z" + s, sign: (msg: string) => "ed25519:" + crypto.sign(null, Buffer.from(msg), privateKey).toString("base64") };
}
export type Signer = ReturnType<typeof signer>;

export function record(w: W, s: Signer, i: number, body: Record<string, unknown> = {}) {
  const rec = { v: 1, type: "donation.received", ts: "2026-01-01T00:00:00Z", charity: s.did, subject: `don_${i}`, body: { amount: (i % 50) + 1, currency: "USD", program: "p", ...body }, signer: s.did };
  return { ...rec, sig: s.sign(w.jcs(JSON.stringify(rec))) };
}

export function entriesOf(w: W, s: Signer, n: number): LogEntry[] {
  return Array.from({ length: n }, (_, i) => {
    const rec = record(w, s, i);
    return { index: i, leaf_hash: w.leafHash(JSON.stringify(rec)), record: rec } as unknown as LogEntry;
  });
}

/** A head the log key signs over the first `size` entries. */
export function headOf(w: W, log: Signer, entries: LogEntry[], size = entries.length) {
  const root = w.merkleRoot(JSON.stringify(entries.slice(0, size).map((e) => e.leaf_hash)));
  const note = `glassbox-log/glassbox\n${size}\n${root}\n2026-01-01T00:00:00Z\n`;
  return { log_id: "glassbox", size, root, ts: "2026-01-01T00:00:00Z", signer: log.did, sig: log.sign(note), signed_note: note };
}

/** Re-sign and re-hash one entry, as a log that rewrote history would. */
export function rewrite(w: W, s: Signer, entries: LogEntry[], at: number): LogEntry[] {
  const out = entries.slice();
  const rec = record(w, s, at, { amount: 9999 });
  out[at] = { index: at, leaf_hash: w.leafHash(JSON.stringify(rec)), record: rec } as unknown as LogEntry;
  return out;
}
