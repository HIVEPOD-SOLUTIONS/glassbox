/**
 * Browser-side checks for a log entry: the leaf hash, the Ed25519 signature, and the Merkle
 * inclusion proof against a signed checkpoint. Everything is computed in the browser by the Rust
 * verifier compiled to WASM (WebCrypto is the fallback), so the server only supplies data it
 * cannot make verify unless it is honest.
 */
import type { LogEntry } from "./demo-data";
import { jcs, leafHash } from "./jcs";
import { LOG_BASE, type Checkpoint, type ConsistencyProof, type SignedApproval } from "./api";
import { loadVerifier, parseVerdict } from "./wasm-verifier";

const B58 = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz";

function didPub(did: string): Uint8Array {
  if (!did.startsWith("did:key:z")) throw new Error("unsupported DID");
  let n = 0n;
  for (const c of did.slice(9)) {
    const i = B58.indexOf(c);
    if (i < 0) throw new Error("bad DID");
    n = n * 58n + BigInt(i);
  }
  const bytes: number[] = [];
  while (n > 0n) {
    bytes.unshift(Number(n & 0xffn));
    n >>= 8n;
  }
  if (bytes.length !== 34 || bytes[0] !== 0xed || bytes[1] !== 0x01) throw new Error("not an ed25519 did:key");
  return new Uint8Array(bytes.slice(2));
}

const unb64 = (s: string) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));
const unhex = (h: string) => Uint8Array.from(h.replace("sha256:", "").match(/../g) ?? [], (b) => parseInt(b, 16));
const hex = (b: ArrayBuffer | Uint8Array) =>
  "sha256:" + Array.from(new Uint8Array(b), (x) => x.toString(16).padStart(2, "0")).join("");

async function verifyEd25519(did: string, sig: string, message: Uint8Array): Promise<boolean | "unsupported"> {
  if (!sig.startsWith("ed25519:")) return false;
  try {
    const key = await crypto.subtle.importKey("raw", didPub(did) as BufferSource, { name: "Ed25519" }, false, ["verify"]);
    return await crypto.subtle.verify("Ed25519", key, unb64(sig.slice(8)) as BufferSource, message as BufferSource);
  } catch (e) {
    return e instanceof DOMException && e.name === "NotSupportedError" ? "unsupported" : false;
  }
}

export async function verifySignature(rec: LogEntry["record"]): Promise<boolean | "unsupported"> {
  const wasm = await loadVerifier();
  if (wasm) return parseVerdict(wasm.verifyRecordSig(JSON.stringify(rec))).ok;
  const { sig, ...rest } = rec;
  return verifyEd25519(rec.signer, sig, new TextEncoder().encode(jcs(rest)));
}

async function node(l: Uint8Array, r: Uint8Array) {
  const buf = new Uint8Array(1 + l.length + r.length);
  buf[0] = 1;
  buf.set(l, 1);
  buf.set(r, 1 + l.length);
  return new Uint8Array(await crypto.subtle.digest("SHA-256", buf));
}

/** RFC 9162 inclusion-proof verification. */
export async function verifyInclusion(leaf: string, index: number, size: number, proof: string[], root: string) {
  const wasm = await loadVerifier();
  if (wasm) return wasm.verifyInclusion(leaf, index, size, JSON.stringify(proof), root);
  if (index >= size) return false;
  let fn = index;
  let sn = size - 1;
  let r = unhex(leaf);
  for (const p of proof.map(unhex)) {
    if (sn === 0) return false;
    if (fn & 1 || fn === sn) {
      r = await node(p, r);
      if (!(fn & 1)) while (!(fn & 1) && fn !== 0) (fn >>= 1), (sn >>= 1);
    } else r = await node(r, p);
    fn >>= 1;
    sn >>= 1;
  }
  return sn === 0 && hex(r) === root;
}

export type EntryCheck = {
  hash: boolean;
  signature: boolean | "unsupported";
  checkpoint: boolean | "unsupported" | null; // checkpoint signed by the log
  inclusion: boolean | null;
  /** The log only grew since the last head this browser saw; null on a first visit. */
  consistency: boolean | null;
  size?: number;
  pinnedSize?: number;
};

const PIN_KEY = "glassbox.checkpoint";

function readPin(): Checkpoint | null {
  try {
    const raw = localStorage.getItem(PIN_KEY);
    return raw ? (JSON.parse(raw) as Checkpoint) : null;
  } catch {
    return null;
  }
}

/** Drop the remembered head, e.g. after a development log was reset on purpose. */
export function forgetPinnedHead() {
  try {
    localStorage.removeItem(PIN_KEY);
  } catch {
    /* nothing stored */
  }
}

export function writePinnedHead(cp: Checkpoint) {
  writePin(cp);
}

function writePin(cp: Checkpoint) {
  try {
    localStorage.setItem(PIN_KEY, JSON.stringify(cp));
  } catch {
    /* storage blocked: consistency just starts over next visit */
  }
}

/**
 * Check that the log's current head extends the head this browser last verified, using an
 * RFC 9162 consistency proof. A log that rewrote history cannot produce one. Returns null when
 * there is nothing to compare against or the proof cannot be fetched. The new head is pinned only
 * when it is consistent, so a bad head never replaces a good one.
 */
export async function checkConsistency(head: Checkpoint): Promise<{ ok: boolean | null; pinnedSize?: number }> {
  const wasm = await loadVerifier();
  if (!wasm) return { ok: null };
  const pinned = readPin();
  if (!pinned || pinned.log_id !== head.log_id || pinned.size === 0) {
    writePin(head);
    return { ok: null };
  }
  const out = { pinnedSize: pinned.size };
  if (head.size < pinned.size) return { ok: false, ...out };
  if (head.size === pinned.size) return { ok: head.root === pinned.root, ...out };
  try {
    const res = await fetch(`${LOG_BASE}/v1/proof/consistency?from=${pinned.size}&to=${head.size}`, { cache: "no-store" });
    if (!res.ok) return { ok: null, ...out };
    const p = (await res.json()) as ConsistencyProof;
    const ok =
      p.from_root === pinned.root &&
      p.to_root === head.root &&
      wasm.verifyConsistency(pinned.size, head.size, pinned.root, head.root, JSON.stringify(p.proof));
    if (ok) writePin(head);
    return { ok, ...out };
  } catch {
    return { ok: null, ...out };
  }
}

export type ApprovalCheck = { ok: boolean | null; error?: string };

/**
 * Check a payout approval: the rules service's signature over it and that it is for this case.
 * An approval is spent and past its expiry by the time it is shown, so it is checked as of its own
 * expiry instant; what matters here is who signed it and what it binds, not whether it is still live.
 */
export async function checkApproval(a: SignedApproval, rulesDid: string): Promise<ApprovalCheck> {
  const wasm = await loadVerifier();
  if (!wasm) return { ok: null };
  const v = parseVerdict(wasm.verifyApproval(JSON.stringify(a.approval), rulesDid, a.case_id, a.approval.expires));
  return { ok: v.ok, error: v.error };
}

/** Run every check we can for one entry. Network failures leave a check null rather than failing it. */
export async function checkEntry(e: LogEntry, cp?: Checkpoint | null): Promise<EntryCheck> {
  const wasm = await loadVerifier();
  const out: EntryCheck = {
    hash: (wasm ? wasm.leafHash(JSON.stringify(e.record)) : await leafHash(e.record)) === e.leaf_hash,
    signature: await verifySignature(e.record),
    checkpoint: null,
    inclusion: null,
    consistency: null,
  };
  try {
    const head = cp ?? ((await (await fetch(`${LOG_BASE}/checkpoint`, { cache: "no-store" })).json()) as Checkpoint);
    out.checkpoint = wasm
      ? parseVerdict(wasm.verifyCheckpoint(JSON.stringify(head))).ok
      : await verifyEd25519(head.signer, head.sig, new TextEncoder().encode(head.signed_note));
    out.size = head.size;
    if (out.checkpoint === true) {
      const c = await checkConsistency(head);
      out.consistency = c.ok;
      out.pinnedSize = c.pinnedSize;
    }
    if (e.index < head.size) {
      const p = await (await fetch(`${LOG_BASE}/v1/proof/inclusion?index=${e.index}&size=${head.size}`, { cache: "no-store" })).json();
      out.inclusion = p.leaf_hash === e.leaf_hash && (await verifyInclusion(e.leaf_hash, e.index, head.size, p.proof, head.root));
    }
  } catch {
    /* log unreachable: leave null */
  }
  return out;
}
