// Scale: a 25,000-record signed log verifies in pages with no size limit, the frontier is
// remembered so a return visit fetches only what is new, and history rewritten behind the
// browser's back is still caught.
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { resetVerifiedLog, verifyWholeLog } from "../lib/verified-log";
import { fakeStorage, loadWasm, stubFetch } from "../test/setup";
import { entriesOf, headOf, rewrite, signer, type Signer } from "../test/synth";

const N = 21_000; // past the 20,000 records the browser used to refuse
let w: ReturnType<typeof loadWasm>["verifier"];
let s: Signer;
let log: Signer;
let all: LogEntry[];

beforeAll(() => {
  w = loadWasm().verifier;
  s = signer();
  log = signer();
  all = entriesOf(w, s, N);
}, 240_000);
beforeEach(() => {
  fakeStorage();
  resetVerifiedLog();
});

function serve(entries: LogEntry[], head: unknown) {
  return stubFetch({
    "/checkpoint": head,
    "/v1/entries": (u: URL) => {
      const from = Number(u.searchParams.get("from"));
      return { entries: entries.slice(from, from + Number(u.searchParams.get("limit"))) };
    },
  });
}
const froms = (calls: string[]) => calls.filter((c) => c.startsWith("/v1/entries")).map((c) => Number(new URL("http://x" + c).searchParams.get("from")));

describe("a log far past the old 20,000 record limit", () => {
  it("verifies in pages of at most 500 and keeps every record", async () => {
    const calls = serve(all, headOf(w, log, all));
    const v = await verifyWholeLog();
    expect(v.status).toBe("verified");
    if (v.status === "unavailable") return;
    expect(v).toMatchObject({ complete: true, entriesFrom: 0, rootOk: true, problems: [] });
    expect(v.entries).toHaveLength(N);
    expect(froms(calls)).toHaveLength(N / 500);
  }, 60_000);

  it("keeps only the newest records when told memory is short, and still verifies the rest", async () => {
    serve(all, headOf(w, log, all));
    const v = await verifyWholeLog({ retainAll: 1000, tail: 1000 });
    expect(v.status).toBe("verified");
    if (v.status === "unavailable") return;
    expect(v).toMatchObject({ complete: false, entriesFrom: N - 1000 });
    expect(v.entries).toHaveLength(1000);
    expect(v.entries[0].index).toBe(N - 1000);
  }, 60_000);

  it("catches one altered record in the middle", async () => {
    const bad = structuredClone(all);
    (bad[12_000].record.body as Record<string, unknown>).amount = 123456;
    serve(bad, headOf(w, log, all));
    const v = await verifyWholeLog();
    expect(v.status).toBe("failed");
    if (v.status === "unavailable") return;
    expect(v.rootOk).toBe(false);
    expect(v.problems.map((p) => p.index)).toContain(12_000);
  }, 60_000);
});

describe("returning to a log that has grown", () => {
  const first = 15_000;

  it("fetches only the new records and proves the log only grew", async () => {
    serve(all.slice(0, first), headOf(w, log, all, first));
    expect((await verifyWholeLog()).status).toBe("verified");

    resetVerifiedLog();
    const calls = serve(all, headOf(w, log, all));
    const v = await verifyWholeLog();
    expect(v.status).toBe("verified");
    if (v.status === "unavailable") return;
    expect(v).toMatchObject({ resumed: true, consistency: true, pinnedSize: first, entriesFrom: first, complete: false });
    expect(v.entries).toHaveLength(N - first);
    expect(Math.min(...froms(calls))).toBe(first); // nothing before the remembered size was fetched again
  }, 60_000);

  it("starts from scratch when a page needs every record", async () => {
    serve(all.slice(0, first), headOf(w, log, all, first));
    await verifyWholeLog();
    resetVerifiedLog();
    const calls = serve(all, headOf(w, log, all));
    const v = await verifyWholeLog({ needAll: true });
    expect(v.status === "verified" && v.complete).toBe(true);
    expect(Math.min(...froms(calls))).toBe(0);
  }, 60_000);

  it("notices history rewritten behind its back, even though the new log is internally valid", async () => {
    serve(all.slice(0, first), headOf(w, log, all, first));
    await verifyWholeLog();

    const rewritten = rewrite(w, s, all, 7);
    resetVerifiedLog();
    serve(rewritten, headOf(w, log, rewritten));
    const v = await verifyWholeLog();
    expect(v.status).toBe("verified"); // a valid log...
    if (v.status === "unavailable") return;
    expect(v).toMatchObject({ consistency: false, resumed: false, pinnedSize: first }); // ...but not the one this browser saw
  }, 60_000);

  it("is a quick no-op when nothing changed", async () => {
    const head = headOf(w, log, all, first);
    serve(all.slice(0, first), head);
    await verifyWholeLog();
    resetVerifiedLog();
    const calls = serve(all.slice(0, first), head);
    const v = await verifyWholeLog();
    expect(v).toMatchObject({ status: "verified", resumed: true, consistency: true });
    expect(froms(calls)).toEqual([]);
  }, 60_000);
});
