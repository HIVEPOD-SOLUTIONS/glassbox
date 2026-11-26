// The browser's remembered log head, consistency proofs and approval checks.
import { beforeAll, beforeEach, describe, expect, it } from "vitest";
import type { Checkpoint } from "../lib/api";
import { checkApproval, checkConsistency, forgetPinnedHead } from "../lib/verify";
import { fakeStorage, loadWasm, stubFetch, vectors } from "../test/setup";

const PIN = "glassbox.checkpoint";
const cp = (size: number, root: string): Checkpoint => ({ log_id: "glassbox", size, root, ts: "2026-12-01T00:00:00Z", signer: vectors.keys.log, sig: "ed25519:x", signed_note: "" });
const roots = vectors.tree.roots as Record<string, string>;
const proof = (first: number, second: number) => vectors.tree.consistency.find((c: { first: number; second: number }) => c.first === first && c.second === second);

let store: Map<string, string>;
beforeAll(() => void loadWasm());
beforeEach(() => void (store = fakeStorage()));

const pinned = () => (store.has(PIN) ? (JSON.parse(store.get(PIN)!) as Checkpoint) : null);
const serve = (first: number, second: number, over: Partial<{ from_root: string; to_root: string }> = {}) => {
  const c = proof(first, second);
  stubFetch({ "/v1/proof/consistency": { from: first, to: second, from_root: c.root1, to_root: c.root2, proof: c.proof, ...over } });
};

describe("checkConsistency", () => {
  it("remembers the first head it sees and says nothing is comparable yet", async () => {
    expect((await checkConsistency(cp(8, roots["8"]))).ok).toBeNull();
    expect(pinned()?.size).toBe(8);
  });

  it("accepts a log that grew and moves the remembered head forward", async () => {
    store.set(PIN, JSON.stringify(cp(5, roots["5"])));
    serve(5, 13);
    expect(await checkConsistency(cp(13, roots["13"]))).toEqual({ ok: true, pinnedSize: 5 });
    expect(pinned()?.size).toBe(13);
  });

  it("rejects a head that rewrote history and keeps the good head", async () => {
    const forged = cp(5, "sha256:" + "ab".repeat(32));
    store.set(PIN, JSON.stringify(forged));
    serve(5, 13);
    expect((await checkConsistency(cp(13, roots["13"]))).ok).toBe(false);
    expect(pinned()?.root).toBe(forged.root);
  });

  it("rejects a proof the server tailored to a different root", async () => {
    store.set(PIN, JSON.stringify(cp(5, roots["5"])));
    serve(5, 13, { to_root: "sha256:" + "cd".repeat(32) });
    expect((await checkConsistency(cp(13, roots["13"]))).ok).toBe(false);
  });

  it("rejects a log that shrank and an equal-size head with a different root", async () => {
    store.set(PIN, JSON.stringify(cp(13, roots["13"])));
    expect((await checkConsistency(cp(8, roots["8"]))).ok).toBe(false);
    expect((await checkConsistency(cp(13, roots["12"]))).ok).toBe(false);
    expect((await checkConsistency(cp(13, roots["13"]))).ok).toBe(true);
  });

  it("leaves the verdict open when the proof cannot be fetched, without moving the head", async () => {
    store.set(PIN, JSON.stringify(cp(5, roots["5"])));
    stubFetch({});
    expect((await checkConsistency(cp(13, roots["13"]))).ok).toBeNull();
    expect(pinned()?.size).toBe(5);
  });

  it("can forget the remembered head", async () => {
    store.set(PIN, JSON.stringify(cp(5, roots["5"])));
    forgetPinnedHead();
    expect(pinned()).toBeNull();
  });
});

describe("checkApproval", () => {
  const good = vectors.approvals[0];
  const signed = (approval: unknown, caseId: string) => ({ case_id: caseId, approval: approval as never });

  it("accepts the rules service's signature for the right case, even after expiry", async () => {
    const rules = good.cases[0].rules_did;
    expect((await checkApproval(signed(good.approval, "case_42"), rules)).ok).toBe(true);
  });

  it("refuses another case, another signer and a changed amount", async () => {
    const rules = good.cases[0].rules_did;
    expect((await checkApproval(signed(good.approval, "case_43"), rules)).ok).toBe(false);
    expect((await checkApproval(signed(good.approval, "case_42"), vectors.keys.api)).ok).toBe(false);
    const tampered = vectors.approvals.find((a: { name: string }) => a.name === "tampered amount");
    expect((await checkApproval(signed(tampered.approval, "case_42"), rules)).ok).toBe(false);
  });
});
