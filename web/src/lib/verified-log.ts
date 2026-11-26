/**
 * Whole-log verification in the browser. Fetch every record up to the signed head, then have the
 * Rust verifier (WASM) check each record's leaf hash and signature and the Merkle root of all of
 * them against the head's signature. If that passes, the server handed over the complete log the
 * log's key committed to, so anything derived from these records can be trusted.
 */
import type { LogEntry } from "./demo-data";
import { LOG_BASE, type Checkpoint } from "./api";
import { checkConsistency } from "./verify";
import { loadVerifier } from "./wasm-verifier";

/** Above this the page falls back to per-record checks rather than hashing the whole log. */
export const MAX_FULL_VERIFY = 20000;
const PAGE = 500;
const FRESH_MS = 10_000;

export type VerifiedLog =
  | { status: "unavailable"; reason: string }
  | {
      status: "verified" | "failed";
      head: Checkpoint;
      /** The first `head.size` entries, oldest first. Trust them only when status is "verified". */
      entries: LogEntry[];
      rootOk: boolean;
      problems: { index: number; error: string }[];
      consistency: boolean | null;
      pinnedSize?: number;
    };

let cached: { at: number; run: Promise<VerifiedLog> } | null = null;

/** Verify the whole log. Calls within a few seconds share one run, so a page can ask freely. */
export function verifyWholeLog(force = false): Promise<VerifiedLog> {
  if (!force && cached && Date.now() - cached.at < FRESH_MS) return cached.run;
  const run = doVerify();
  cached = { at: Date.now(), run };
  return run;
}

export function resetVerifiedLog() {
  cached = null;
}

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url, { cache: "no-store" });
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return (await res.json()) as T;
}

async function doVerify(): Promise<VerifiedLog> {
  const wasm = await loadVerifier();
  if (!wasm) return { status: "unavailable", reason: "The verifier could not be loaded in this browser." };
  let head: Checkpoint;
  let entries: LogEntry[];
  try {
    head = await getJSON<Checkpoint>(`${LOG_BASE}/checkpoint`);
    if (head.size > MAX_FULL_VERIFY) return { status: "unavailable", reason: `The log has ${head.size} records; use the standalone verifier.` };
    entries = [];
    while (entries.length < head.size) {
      const page = await getJSON<{ entries: LogEntry[] }>(`${LOG_BASE}/v1/entries?from=${entries.length}&limit=${PAGE}`);
      if (page.entries.length === 0) break;
      entries.push(...page.entries);
    }
  } catch {
    return { status: "unavailable", reason: "The log is not reachable right now." };
  }
  entries = entries.slice(0, head.size);

  const report = JSON.parse(wasm.verifyLog(JSON.stringify(entries), JSON.stringify(head))) as {
    ok: boolean;
    root_ok?: boolean;
    bad?: { index: number; error: string }[];
    error?: string;
  };
  const problems = report.bad ?? (report.error ? [{ index: -1, error: report.error }] : []);
  // Only a head that verified may be remembered for the next visit.
  const cons = report.ok ? await checkConsistency(head) : { ok: null as boolean | null };
  return {
    status: report.ok ? "verified" : "failed",
    head,
    entries,
    rootOk: report.root_ok === true,
    problems,
    consistency: cons.ok,
    pinnedSize: "pinnedSize" in cons ? cons.pinnedSize : undefined,
  };
}

/** Which of the entries a page shows differ from the verified log? */
export function mismatches(shown: { index: number; leaf_hash: string }[], v: Extract<VerifiedLog, { head: Checkpoint }>) {
  return shown.filter((s) => v.entries[s.index]?.leaf_hash !== s.leaf_hash).map((s) => s.index);
}
