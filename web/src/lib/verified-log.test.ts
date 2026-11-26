// Whole-log verification and anchor checks, against the Go vectors served through a fake log.
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { checkAnchor, latestAnchors } from "../lib/anchor-check";
import { mismatches, resetVerifiedLog, verifyWholeLog } from "../lib/verified-log";
import { fakeStorage, loadWasm, stubFetch, vectorLog, vectors } from "../test/setup";

beforeAll(() => void loadWasm());
beforeEach(() => {
  fakeStorage();
  resetVerifiedLog();
});

function serveLog(entries: LogEntry[], head: unknown) {
  return stubFetch({
    "/checkpoint": head,
    "/v1/entries": (u: URL) => {
      const from = Number(u.searchParams.get("from"));
      return { entries: entries.slice(from, from + Number(u.searchParams.get("limit"))) };
    },
  });
}

describe("verifyWholeLog", () => {
  it("verifies a complete log and remembers its head", async () => {
    const { entries, head } = vectorLog();
    serveLog(entries, head);
    const v = await verifyWholeLog();
    expect(v.status).toBe("verified");
    if (v.status === "unavailable") return;
    expect(v.entries).toHaveLength(13);
    expect(v.problems).toEqual([]);
    expect(v.consistency).toBeNull(); // first visit
    expect(mismatches([{ index: 3, leaf_hash: entries[3].leaf_hash }], v)).toEqual([]);
    expect(mismatches([{ index: 3, leaf_hash: "sha256:" + "00".repeat(32) }], v)).toEqual([3]);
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
    expect(localStorage.getItem("glassbox.checkpoint")).toBeNull();
  });

  it("fails when records are withheld", async () => {
    const { entries, head } = vectorLog();
    serveLog(entries.slice(0, 10), head);
    expect((await verifyWholeLog()).status).toBe("failed");
  });

  it("says so when the log cannot be reached", async () => {
    stubFetch({});
    const v = await verifyWholeLog();
    expect(v).toMatchObject({ status: "unavailable" });
  });
});

describe("checkAnchor", () => {
  const roots = vectors.tree.roots as Record<string, string>;
  const anchor = (size: number, root: string, tx = "MOCK-1234567890abcdef"): LogEntry =>
    ({ index: 13, leaf_hash: "sha256:" + "11".repeat(32), record: { v: 1, type: "checkpoint.anchor", ts: "t", charity: "c", subject: "log_glassbox", signer: "s", sig: "x", body: { chain: "mock", log_size: size, root_hash: root, tx_hash: tx } } }) as never;

  async function verified() {
    const { entries, head } = vectorLog();
    serveLog(entries, head);
    const v = await verifyWholeLog();
    if (v.status !== "verified") throw new Error("setup");
    return v;
  }
  const chain = (body: unknown) => stubFetch({ "/chain/": body, "/checkpoint": vectorLog().head, "/v1/entries": () => ({ entries: vectorLog().entries }) });

  it("matches an anchor to the log's prefix and to the chain's own record", async () => {
    const v = await verified();
    chain({ chain: "mock", tx: "MOCK-1234567890abcdef", size: 8, root: roots["8"] });
    expect(await checkAnchor(anchor(8, roots["8"]), v)).toMatchObject({ prefix: true, onChain: true, logSize: 8 });
  });

  it("flags an anchor whose root is not a prefix of this log", async () => {
    const v = await verified();
    chain({ chain: "mock", tx: "MOCK-1234567890abcdef", size: 8, root: "sha256:" + "ee".repeat(32) });
    expect(await checkAnchor(anchor(8, "sha256:" + "ee".repeat(32)), v)).toMatchObject({ prefix: false, onChain: true });
  });

  it("flags a chain that holds a different root than the log claims", async () => {
    const v = await verified();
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

  it("picks the newest anchors first", async () => {
    const v = await verified();
    const withAnchors = { ...v, entries: [...v.entries, anchor(5, roots["5"], "MOCK-a"), anchor(8, roots["8"], "MOCK-b")] };
    expect(latestAnchors(withAnchors, 1).map((e) => e.record.body.tx_hash)).toEqual(["MOCK-b"]);
  });
});
