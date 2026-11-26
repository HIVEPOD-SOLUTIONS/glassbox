// Whole-log verification, shown-record checks and anchor checks, against the Go vectors served
// through a fake log.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { checkAnchor, newestAnchors } from "../lib/anchor-check";
import { checkShown, isPrefixRoot, resetVerifiedLog, verifyWholeLog, type Verified } from "../lib/verified-log";
import { fakeStorage, loadWasm, stubFetch, vectorLog, vectors } from "../test/setup";
import { entriesOf, headOf, rewrite, signer } from "../test/synth";

const roots = vectors.tree.roots as Record<string, string>;

beforeAll(() => void loadWasm());
beforeEach(() => {
  fakeStorage();
  resetVerifiedLog();
});

function serveLog(entries: LogEntry[], head: unknown, extra: Record<string, unknown> = {}) {
  return stubFetch({
    "/checkpoint": head,
    "/v1/entries": (u: URL) => {
      const from = Number(u.searchParams.get("from"));
      return { entries: entries.slice(from, from + Number(u.searchParams.get("limit"))) };
    },
    // The vectors carry real proofs for the size-13 head and for several earlier sizes.
    "/v1/proof/inclusion": (u: URL) => vectors.tree.inclusion.find((p: { index: number; size: number }) => p.index === Number(u.searchParams.get("index")) && p.size === Number(u.searchParams.get("size"))) ?? { __status: 404 },
    "/v1/proof/consistency": (u: URL) => {
      const c = vectors.tree.consistency.find((p: { first: number; second: number }) => p.first === Number(u.searchParams.get("from")) && p.second === Number(u.searchParams.get("to")));
      return c ? { from: c.first, to: c.second, from_root: c.root1, to_root: c.root2, proof: c.proof } : { __status: 404 };
    },
    ...extra,
  });
}

async function verified(opts = {}): Promise<Verified> {
  const { entries, head } = vectorLog();
  serveLog(entries, head);
  const v = await verifyWholeLog(opts);
  if (v.status === "unavailable") throw new Error("setup: " + v.reason);
  return v;
}

describe("verifyWholeLog", () => {
  it("verifies a complete log and remembers its head", async () => {
    const v = await verified();
    expect(v.status).toBe("verified");
    expect(v).toMatchObject({ complete: true, entriesFrom: 0, rootOk: true, problems: [], consistency: null, resumed: false });
    expect(v.entries).toHaveLength(13);
  });

  it("fails when the server changes one record, and does not remember that head", async () => {
    const { entries, head } = vectorLog();
    const bad = structuredClone(entries);
    bad[9].record.body = { ...bad[9].record.body, amount: 999999 };
    serveLog(bad, head);
    const v = await verifyWholeLog();
    expect(v.status).toBe("failed");
    if (v.status === "unavailable") return;
    expect(v.rootOk).toBe(false);
    expect(v.problems.map((p) => p.index)).toContain(9);
    expect(localStorage.getItem("glassbox.frontier")).toBeNull();
    expect(localStorage.getItem("glassbox.checkpoint")).toBeNull();
  });

  it("fails when records are withheld and when the head is not validly signed", async () => {
    const { entries, head } = vectorLog();
    serveLog(entries.slice(0, 10), head);
    expect((await verifyWholeLog({ force: true })).status).toBe("failed");
    serveLog(entries, { ...head, root: head.root.replace(/.$/, "0") });
    const v = await verifyWholeLog({ force: true });
    expect(v.status === "failed" && v.problems[0].error).toMatch(/checkpoint/);
  });

  it("says so when the log cannot be reached", async () => {
    stubFetch({});
    expect(await verifyWholeLog()).toMatchObject({ status: "unavailable" });
  });
});

describe("checkShown", () => {
  it("accepts records exactly as the log holds them", async () => {
    const v = await verified();
    expect(await checkShown(vectorLog().entries, v)).toEqual([]);
  });

  it("catches changed content under a genuine leaf hash, and a swapped leaf hash", async () => {
    const v = await verified();
    const { entries } = vectorLog();
    const changed = structuredClone(entries[3]);
    changed.record.body = { ...changed.record.body, amount: 1 };
    const swapped = { ...entries[4], leaf_hash: entries[5].leaf_hash };
    const problems = await checkShown([changed, swapped], v);
    expect(problems.map((p) => p.index)).toEqual([3, 4]);
    expect(problems[0].reason).toMatch(/leaf hash/);
  });

  it("confirms records this run did not keep with an inclusion proof, and refuses a forged one", async () => {
    const v = await verified({ retainAll: 5, tail: 4 }); // keeps only #9..#12
    expect(v).toMatchObject({ complete: false, entriesFrom: 9 });
    const { entries } = vectorLog();
    expect(await checkShown([entries[0], entries[11]], v)).toEqual([]);
    const forged = structuredClone(entries[2]);
    forged.leaf_hash = entries[1].leaf_hash; // a real leaf, but not this record's
    expect((await checkShown([forged], v))[0].reason).toMatch(/leaf hash/);
  });
});

describe("isPrefixRoot and checkAnchor", () => {
  const anchor = (size: number, root: string, tx = "MOCK-1234567890abcdef"): LogEntry =>
    ({ index: 13, leaf_hash: "sha256:" + "11".repeat(32), record: { v: 1, type: "checkpoint.anchor", ts: "t", charity: "c", subject: "log_glassbox", signer: "s", sig: "x", body: { chain: "mock", log_size: size, root_hash: root, tx_hash: tx } } }) as never;
  const chain = (body: unknown) => stubFetch({ "/chain/": body });

  it("matches a prefix from the kept records, or from a consistency proof when it kept too few", async () => {
    const whole = await verified();
    expect(await isPrefixRoot(8, roots["8"], whole)).toBe(true);
    expect(await isPrefixRoot(8, roots["7"], whole)).toBe(false);

    resetVerifiedLog();
    const partial = await verified({ retainAll: 5, tail: 4, force: true });
    expect(partial.complete).toBe(false);
    expect(await isPrefixRoot(5, roots["5"], partial)).toBe(true);
    expect(await isPrefixRoot(5, "sha256:" + "ee".repeat(32), partial)).toBe(false);
    expect(await isPrefixRoot(13, vectorLog().head.root, partial)).toBe(true);
  });

  it("matches an anchor to the log's prefix and to the chain's own record", async () => {
    const v = await verified();
    chain({ chain: "mock", tx: "MOCK-1234567890abcdef", size: 8, root: roots["8"] });
    expect(await checkAnchor(anchor(8, roots["8"]), v)).toMatchObject({ prefix: true, onChain: true, logSize: 8 });
  });

  it("flags an anchor that is not a prefix of this log and a chain that disagrees with the log", async () => {
    const v = await verified();
    chain({ chain: "mock", tx: "MOCK-1234567890abcdef", size: 8, root: "sha256:" + "ee".repeat(32) });
    expect(await checkAnchor(anchor(8, "sha256:" + "ee".repeat(32)), v)).toMatchObject({ prefix: false, onChain: true });
    chain({ chain: "mock", tx: "MOCK-1234567890abcdef", size: 8, root: roots["7"] });
    expect(await checkAnchor(anchor(8, roots["8"]), v)).toMatchObject({ prefix: true, onChain: false });
  });

  it("reports an unknown tx and an unreachable chain without calling them mismatches", async () => {
    const v = await verified();
    chain({ __status: 404 });
    expect((await checkAnchor(anchor(8, roots["8"]), v)).onChain).toBe("unknown");
    vi.stubGlobal("fetch", vi.fn(async () => Promise.reject(new Error("connection refused"))));
    expect((await checkAnchor(anchor(8, roots["8"]), v)).onChain).toBeNull();
  });

  it("picks the newest anchors first", () => {
    const list = [anchor(5, roots["5"], "MOCK-a"), anchor(8, roots["8"], "MOCK-b")];
    list[0].index = 6;
    list[1].index = 9;
    expect(newestAnchors(list, 1).map((e) => e.record.body.tx_hash)).toEqual(["MOCK-b"]);
  });
});

describe("a page that needs every record still checks that the log only grew", () => {
  const w = () => loadWasm().verifier;
  const setup = () => {
    const s = signer();
    const log = signer();
    const all = entriesOf(w(), s, 300);
    return { s, log, all, head: (n: number, e = all) => headOf(w(), log, e, n) };
  };
  const serve = (entries: LogEntry[], head: unknown) =>
    stubFetch({ "/checkpoint": head, "/v1/entries": (u: URL) => ({ entries: entries.slice(Number(u.searchParams.get("from")), Number(u.searchParams.get("from")) + Number(u.searchParams.get("limit"))) }) });

  it("proves growth from the leaves it holds, with no proof fetched", async () => {
    const { all, head } = setup();
    serve(all.slice(0, 200), head(200));
    expect((await verifyWholeLog({ needAll: true })).status).toBe("verified");
    resetVerifiedLog();
    const calls = serve(all, head(300));
    const v = await verifyWholeLog({ needAll: true });
    expect(v).toMatchObject({ status: "verified", consistency: true, pinnedSize: 200, complete: true, resumed: false });
    expect(calls.some((c) => c.includes("/proof/"))).toBe(false);
  });

  it("flags rewritten history, and keeps the warning on the next visit instead of accepting the new log", async () => {
    const { all, s, log, head } = setup();
    serve(all.slice(0, 200), head(200));
    await verifyWholeLog({ needAll: true });

    const rewritten = rewrite(w(), s, all, 5);
    for (let visit = 0; visit < 2; visit++) {
      resetVerifiedLog();
      serve(rewritten, headOf(w(), log, rewritten, 300));
      const v = await verifyWholeLog({ needAll: true });
      expect(v).toMatchObject({ status: "verified", consistency: false, pinnedSize: 200 });
    }
  });
});
