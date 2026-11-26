/**
 * Whole-log verification in the browser, built to scale. Records are fetched a page at a time; the
 * Rust verifier (WASM) checks each page's hashes and signatures and appends the leaves to a compact
 * Merkle frontier (a few dozen hashes however long the log is). When the frontier's root equals
 * the root the log's key signed, the server handed over exactly the log that head commits to.
 *
 * The frontier is remembered between visits. Next time only the new records are fetched and
 * appended, and the result must still match the new signed head, which proves the log only grew
 * (any rewritten record changes the root). Pages that need every record, to recompute figures,
 * start from scratch instead.
 */
import type { LogEntry } from "./demo-data";
import { LOG_BASE, MAX_LOG_ENTRIES, type Checkpoint, type ConsistencyProof } from "./api";
import { writePinnedHead } from "./verify";
import { loadVerifier, parseVerdict } from "./wasm-verifier";

const PAGE = 500;
const TAIL = 5000;
const FRESH_MS = 10_000;
const FRONTIER_KEY = "glassbox.frontier";

type Frontier = { size: number; hashes: string[] };
type Pin = { log_id: string; size: number; root: string; frontier: Frontier };

export type Verified = {
  status: "verified" | "failed";
  head: Checkpoint;
  /** Entries this run fetched and kept, oldest first: entries[i] is record number entriesFrom + i. */
  entries: LogEntry[];
  entriesFrom: number;
  /** Every record from #0 to the head is in `entries`, so figures can be recomputed from them. */
  complete: boolean;
  rootOk: boolean;
  problems: { index: number; error: string }[];
  /** true: the log extends what this browser saw; false: it does not; null: nothing to compare. */
  consistency: boolean | null;
  pinnedSize?: number;
  resumed: boolean;
};
export type VerifiedLog = { status: "unavailable"; reason: string } | Verified;

export type VerifyOptions = {
  /** Recompute-from-everything pages: never resume from a remembered frontier. */
  needAll?: boolean;
  /** Keep every record in memory up to this many; beyond it only the newest `tail` are kept. */
  retainAll?: number;
  tail?: number;
};

let cached: { at: number; complete: boolean; run: Promise<VerifiedLog> } | null = null;

/** Verify the log. Calls within a few seconds share one run, so a page can ask freely. */
export function verifyWholeLog(opts: VerifyOptions & { force?: boolean } = {}): Promise<VerifiedLog> {
  if (!opts.force && cached && Date.now() - cached.at < FRESH_MS && (!opts.needAll || cached.complete)) return cached.run;
  const run = doVerify(opts);
  const entry = { at: Date.now(), complete: false, run };
  cached = entry;
  void run.then((v) => (entry.complete = v.status !== "unavailable" && v.complete));
  return run;
}

export function resetVerifiedLog() {
  cached = null;
}

export function forgetFrontier() {
  try {
    localStorage.removeItem(FRONTIER_KEY);
  } catch {
    /* nothing stored */
  }
}

function readPin(logId: string): Pin | null {
  try {
    const raw = localStorage.getItem(FRONTIER_KEY);
    const p = raw ? (JSON.parse(raw) as Pin) : null;
    return p && p.log_id === logId && p.size > 0 ? p : null;
  } catch {
    return null;
  }
}

function writePin(pin: Pin) {
  try {
    localStorage.setItem(FRONTIER_KEY, JSON.stringify(pin));
  } catch {
    /* storage blocked: the next visit just starts from scratch */
  }
}

async function getJSON<T>(url: string): Promise<T> {
  const res = await fetch(url, { cache: "no-store" });
  if (!res.ok) throw new Error(`${url}: ${res.status}`);
  return (await res.json()) as T;
}

type Wasm = NonNullable<Awaited<ReturnType<typeof loadVerifier>>>;
const EMPTY: Frontier = { size: 0, hashes: [] };

/** Stream records from `from`, extending `frontier`, and report whether its root equals the head's. */
async function stream(wasm: Wasm, head: Checkpoint, from: number, frontier: Frontier, retainAll: boolean, tail: number) {
  let kept: LogEntry[] = [];
  let keptFrom = from;
  const problems: { index: number; error: string }[] = [];
  let f = frontier;
  while (from < head.size) {
    const want = Math.min(PAGE, head.size - from);
    const page = (await getJSON<{ entries: LogEntry[] }>(`${LOG_BASE}/v1/entries?from=${from}&limit=${want}`)).entries.slice(0, want);
    if (page.length === 0) break;
    const chunk = JSON.parse(wasm.verifyChunk(JSON.stringify(page), from)) as { leaves: string[]; bad: { index: number; error: string }[]; error?: string };
    if (chunk.error) problems.push({ index: -1, error: chunk.error });
    problems.push(...chunk.bad);
    f = JSON.parse(wasm.frontierExtend(JSON.stringify(f), JSON.stringify(chunk.leaves))) as Frontier;
    kept.push(...page);
    if (!retainAll && kept.length > tail) {
      keptFrom += kept.length - tail;
      kept = kept.slice(-tail);
    }
    from += page.length;
    // Each page is a few hundred signature checks; let the page repaint and respond between them.
    await new Promise((r) => setTimeout(r, 0));
  }
  const rootOk = f.size === head.size && wasm.frontierRoot(JSON.stringify(f)) === head.root;
  return { kept, keptFrom, problems, rootOk, frontier: f };
}

async function doVerify(opts: VerifyOptions): Promise<VerifiedLog> {
  const wasm = await loadVerifier();
  if (!wasm) return { status: "unavailable", reason: "The verifier could not be loaded in this browser." };
  let head: Checkpoint;
  try {
    head = await getJSON<Checkpoint>(`${LOG_BASE}/checkpoint`);
  } catch {
    return { status: "unavailable", reason: "The log is not reachable right now." };
  }
  const failed = (error: string): Verified => ({
    status: "failed", head, entries: [], entriesFrom: 0, complete: false, rootOk: false,
    problems: [{ index: -1, error }], consistency: null, resumed: false,
  });
  const cp = parseVerdict(wasm.verifyCheckpoint(JSON.stringify(head)));
  if (!cp.ok) return failed(`checkpoint: ${cp.error}`);

  const retainAll = head.size <= (opts.retainAll ?? MAX_LOG_ENTRIES);
  const prior = readPin(head.log_id);
  const resume = !opts.needAll && prior && prior.size <= head.size ? prior : null;
  try {
    const tail = opts.tail ?? TAIL;
    let run = await stream(wasm, head, resume?.size ?? 0, resume?.frontier ?? EMPTY, retainAll, tail);
    let consistency: boolean | null = resume ? true : null;
    let resumed = !!resume;
    if (resume && !(run.rootOk && run.problems.length === 0)) {
      // The remembered frontier no longer leads to this head: the log was rewritten or reset. Check
      // the whole log afresh; it can still be a valid log, just not the one this browser saw.
      run = await stream(wasm, head, 0, EMPTY, retainAll, tail);
      consistency = false;
      resumed = false;
    }
    const ok = run.rootOk && run.problems.length === 0;
    let pinnedSize = resume?.size;
    if (!resume && prior && ok && run.keptFrom === 0 && run.kept.length === head.size) {
      // A from-scratch run still answers "did the log only grow?": the remembered head's root must
      // be the root of this log's first records, which it computes from the leaves it just verified.
      pinnedSize = prior.size;
      consistency =
        prior.size <= head.size &&
        wasm.merkleRoot(JSON.stringify(run.kept.slice(0, prior.size).map((e) => e.leaf_hash))) === prior.root;
    }
    // A head that contradicts the remembered one never replaces it, so the warning stays until forgotten.
    if (ok && consistency !== false) {
      writePin({ log_id: head.log_id, size: head.size, root: head.root, frontier: run.frontier });
      writePinnedHead(head);
    }
    return {
      status: ok ? "verified" : "failed",
      head,
      entries: run.kept,
      entriesFrom: run.keptFrom,
      complete: run.keptFrom === 0 && run.kept.length === head.size,
      rootOk: run.rootOk,
      problems: run.problems,
      consistency,
      pinnedSize,
      resumed,
    };
  } catch {
    return { status: "unavailable", reason: "The log is not reachable right now." };
  }
}

/** The retained entry with this index, if this run kept it. */
export function entryAt(v: Verified, index: number): LogEntry | undefined {
  const e = v.entries[index - v.entriesFrom];
  return e?.index === index ? e : undefined;
}

export type EntryProblem = { index: number; reason: string };

/**
 * Check entries a page displays: the record must hash to the leaf hash it claims and be validly
 * signed, and that leaf must be in the verified log (a record this run kept, otherwise an
 * inclusion proof against the signed head). A page cannot show content the log does not hold.
 */
export async function checkShown(shown: LogEntry[], v: Verified): Promise<EntryProblem[]> {
  const wasm = await loadVerifier();
  if (!wasm) return shown.map((s) => ({ index: s.index, reason: "verifier unavailable" }));
  const problems: EntryProblem[] = [];
  const outside: LogEntry[] = [];
  for (const s of shown) {
    const rec = JSON.stringify(s.record);
    let leaf = "";
    try {
      leaf = wasm.leafHash(rec);
    } catch {
      problems.push({ index: s.index, reason: "record unreadable" });
      continue;
    }
    if (leaf !== s.leaf_hash) problems.push({ index: s.index, reason: "record does not match its leaf hash" });
    else if (!parseVerdict(wasm.verifyRecordSig(rec)).ok) problems.push({ index: s.index, reason: "signature does not verify" });
    else {
      const kept = entryAt(v, s.index);
      if (kept) {
        if (kept.leaf_hash !== s.leaf_hash) problems.push({ index: s.index, reason: "differs from the verified log" });
      } else outside.push(s);
    }
  }
  // Records this run did not keep are confirmed by proof, a few at a time.
  for (let i = 0; i < outside.length; i += 8) {
    await Promise.all(
      outside.slice(i, i + 8).map(async (s) => {
        try {
          const p = await getJSON<{ leaf_hash: string; proof: string[] }>(`${LOG_BASE}/v1/proof/inclusion?index=${s.index}&size=${v.head.size}`);
          if (p.leaf_hash !== s.leaf_hash || !wasm.verifyInclusion(s.leaf_hash, s.index, v.head.size, JSON.stringify(p.proof), v.head.root))
            problems.push({ index: s.index, reason: "not in the verified log" });
        } catch {
          problems.push({ index: s.index, reason: "could not be confirmed" });
        }
      }),
    );
  }
  return problems.sort((a, b) => a.index - b.index);
}

/** Is `root` the root of the log's first `size` records? Uses the kept records when it has them all, else a proof. */
export async function isPrefixRoot(size: number, root: string, v: Verified): Promise<boolean | null> {
  const wasm = await loadVerifier();
  if (!wasm || size > v.head.size) return null;
  if (v.complete) return wasm.merkleRoot(JSON.stringify(v.entries.slice(0, size).map((e) => e.leaf_hash))) === root;
  if (size === v.head.size) return root === v.head.root;
  try {
    const p = await getJSON<ConsistencyProof>(`${LOG_BASE}/v1/proof/consistency?from=${size}&to=${v.head.size}`);
    return p.from_root === root && p.to_root === v.head.root && wasm.verifyConsistency(size, v.head.size, root, v.head.root, JSON.stringify(p.proof));
  } catch {
    return null;
  }
}
