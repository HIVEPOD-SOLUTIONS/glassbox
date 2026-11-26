/**
 * Check one checkpoint.anchor record two ways. First, the root it names must be the Merkle root of
 * the first `log_size` records of this very log, which proves the anchor commits to a prefix of
 * the log we verified. Second, the chain itself (not the log) must say the same about that tx.
 */
import type { LogEntry } from "./demo-data";
import { ANCHOR_BASE } from "./api";
import { isPrefixRoot, type Verified } from "./verified-log";

export type AnchorCheck = {
  tx: string;
  chain: string;
  logSize: number;
  /** The anchored root is the root of the first logSize verified records. */
  prefix: boolean | null;
  /** What the chain says about the tx: true matches, false contradicts, "unknown" has no such tx. */
  onChain: boolean | "unknown" | null;
};

export async function checkAnchor(anchor: LogEntry, v: Verified): Promise<AnchorCheck> {
  const b = anchor.record.body as Record<string, unknown>;
  const out: AnchorCheck = { tx: String(b.tx_hash), chain: String(b.chain), logSize: Number(b.log_size), prefix: null, onChain: null };
  if (v.status === "verified") out.prefix = await isPrefixRoot(out.logSize, String(b.root_hash), v);

  try {
    const res = await fetch(`${ANCHOR_BASE}/chain/${encodeURIComponent(out.tx)}`, { cache: "no-store" });
    if (res.status === 404) out.onChain = "unknown";
    else if (res.ok) {
      const c = (await res.json()) as { root: string; size: number };
      out.onChain = c.root === b.root_hash && c.size === out.logSize;
    }
  } catch {
    /* anchor service unreachable: leave null */
  }
  return out;
}

/** The newest `n` anchor records among `entries`, newest first. */
export function newestAnchors(entries: LogEntry[], n = 3): LogEntry[] {
  return entries
    .filter((e) => e.record.type === "checkpoint.anchor")
    .sort((a, b) => b.index - a.index)
    .slice(0, n);
}
