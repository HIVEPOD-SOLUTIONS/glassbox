import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { forgetLink, readSavedLinks, receiptText, saveLink } from "./saved-links";

function stubStorage(fail = false) {
  const data = new Map<string, string>();
  (globalThis as unknown as { localStorage: Storage }).localStorage = {
    getItem: (k: string) => (fail ? (() => { throw new Error("blocked"); })() : (data.get(k) ?? null)),
    setItem: (k: string, v: string) => { if (fail) throw new Error("blocked"); data.set(k, v); },
    removeItem: (k: string) => void data.delete(k),
    clear: () => data.clear(), key: () => null, length: 0,
  } as Storage;
}

describe("saved tracking links", () => {
  beforeEach(() => stubStorage());
  afterEach(() => { delete (globalThis as { localStorage?: Storage }).localStorage; });

  it("remembers a link once, newest first, and forgets it", () => {
    expect(saveLink({ token: "trk_a", at: "2026-12-16T10:00:00Z" })).toBe(true);
    expect(saveLink({ token: "trk_b", program: "emergency-rent", amount: "$10.00", at: "2026-12-16T11:00:00Z" })).toBe(true);
    expect(saveLink({ token: "trk_a", at: "2026-12-16T12:00:00Z" })).toBe(true);
    expect(readSavedLinks().map((l) => l.token)).toEqual(["trk_a", "trk_b"]);
    forgetLink("trk_a");
    expect(readSavedLinks().map((l) => l.token)).toEqual(["trk_b"]);
  });

  it("keeps at most fifty", () => {
    for (let i = 0; i < 60; i++) saveLink({ token: `trk_${i}`, at: "2026-12-16T10:00:00Z" });
    expect(readSavedLinks()).toHaveLength(50);
    expect(readSavedLinks()[0].token).toBe("trk_59");
  });

  it("ignores what is not a saved link", () => {
    localStorage.setItem("gb_saved_links", JSON.stringify([{ token: "trk_ok", at: "x" }, { nope: 1 }, null, "text"]));
    expect(readSavedLinks().map((l) => l.token)).toEqual(["trk_ok"]);
    localStorage.setItem("gb_saved_links", "not json");
    expect(readSavedLinks()).toEqual([]);
  });

  it("says so when the browser will not store it, and does not throw", () => {
    stubStorage(true);
    expect(saveLink({ token: "trk_a", at: "x" })).toBe(false);
    expect(readSavedLinks()).toEqual([]);
    expect(() => forgetLink("trk_a")).not.toThrow();
  });
});

describe("the receipt", () => {
  it("carries the private link and what the gift was", () => {
    const t = receiptText({ url: "https://example.org/track/trk_a", program: "emergency-rent", amount: "$10.00", txHash: "AB".repeat(32), at: "2026-12-16T10:00:00Z" });
    expect(t).toContain("Programme: emergency-rent");
    expect(t).toContain("Amount: $10.00");
    expect(t).toContain("Chain transaction: " + "AB".repeat(32));
    expect(t).toContain("https://example.org/track/trk_a");
    expect(t).toContain("Anyone who has this link");
  });
  it("leaves out what it was not given", () => {
    const t = receiptText({ url: "https://example.org/track/trk_a", at: "2026-12-16T10:00:00Z" });
    expect(t).not.toContain("Programme:");
    expect(t).not.toContain("Chain transaction");
  });
});
