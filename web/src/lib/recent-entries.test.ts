import { afterEach, describe, expect, it, vi } from "vitest";
import { recentEntries } from "./api";
import type { LogEntry } from "./demo-data";

// A log of `size` records where the types are given by `typeAt`, served the way services/log does: a type filter scans forward from `from`
// and returns the first `limit` MATCHES.
function serve(size: number, typeAt: (i: number) => string) {
  const entry = (i: number): LogEntry => ({ index: i, leaf_hash: "h" + i, record: { v: 1, type: typeAt(i), ts: "2026-12-20T00:00:00Z", charity: "c", subject: "s", body: {}, signer: "k", sig: "s" } });
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    calls.push(url);
    const u = new URL(url);
    if (u.pathname === "/checkpoint") return new Response(JSON.stringify({ log_id: "t", size, root: "r", ts: "t", signer: "s", sig: "s" }));
    const from = Number(u.searchParams.get("from") ?? 0), limit = Number(u.searchParams.get("limit") ?? 100), type = u.searchParams.get("type") ?? "";
    const entries: LogEntry[] = [];
    for (let i = from; i < size && entries.length < limit; i++) if (!type || typeAt(i) === type) entries.push(entry(i));
    return new Response(JSON.stringify({ size, entries }));
  }));
  return calls;
}

afterEach(() => vi.unstubAllGlobals());

describe("recentEntries with a type", () => {
  it("returns the NEWEST records of that type, newest first, even when there are more than one page of them", async () => {
    serve(20000, (i) => (i % 10 === 0 ? "checkpoint.anchor" : "agent.action")); // 2000 anchors
    const r = await recentEntries(3, "checkpoint.anchor");
    expect(r?.entries.map((e) => e.index)).toEqual([19990, 19980, 19970]);
  });

  it("widens its look back until it finds enough, and stops at the start of the log", async () => {
    const calls = serve(50000, (i) => (i === 10 || i === 20 ? "payout.sent" : "agent.action")); // both far from the end
    const r = await recentEntries(5, "payout.sent");
    expect(r?.entries.map((e) => e.index)).toEqual([20, 10]);
    expect(calls.filter((c) => c.includes("type=payout.sent")).length).toBeGreaterThan(1); // it did widen
  });

  it("answers with an empty list when there are none, and null when the log is down", async () => {
    serve(300, () => "agent.action");
    expect((await recentEntries(5, "gateway.block"))?.entries).toEqual([]);
    vi.stubGlobal("fetch", vi.fn(async () => { throw new Error("down"); }));
    expect(await recentEntries(5, "gateway.block")).toBeNull();
  });

  it("still returns the last n records when no type is asked for", async () => {
    serve(1000, () => "agent.action");
    const r = await recentEntries(4);
    expect(r?.entries.map((e) => e.index)).toEqual([999, 998, 997, 996]);
  });
});
