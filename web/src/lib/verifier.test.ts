// The WASM verifier must agree with the Go implementation on every vector, and the TypeScript
// fallbacks must agree with the WASM, so the browser never disagrees with the log's own tooling.
import { beforeAll, describe, expect, it } from "vitest";
import { jcs as tsJcs } from "../lib/jcs";
import { leafHash as tsLeafHash } from "../lib/jcs";
import { loadWasm, vectorLog, vectors } from "../test/setup";

let w: ReturnType<typeof loadWasm>["verifier"];
beforeAll(() => void (w = loadWasm().verifier));

describe("WASM verifier against the Go vectors", () => {
  it("canonicalizes JSON like Go", () => {
    for (const c of vectors.jcs) expect(w.jcs(c.input), c.name).toBe(c.output);
  });

  it("hashes records and judges signatures like Go", () => {
    for (const r of vectors.records) {
      const json = JSON.stringify(r.record);
      if (r.leaf_hash) expect(w.leafHash(json), r.name).toBe(r.leaf_hash);
      expect(JSON.parse(w.verifyRecordSig(json)).ok, r.name).toBe(r.sig_valid);
    }
  });

  it("agrees with the TypeScript fallback on canonical form and leaf hash", async () => {
    for (const r of vectors.records.slice(0, 13)) {
      expect(w.jcs(JSON.stringify(r.record))).toBe(tsJcs(r.record));
      expect(w.leafHash(JSON.stringify(r.record))).toBe(await tsLeafHash(r.record));
    }
  });

  it("computes Merkle roots, inclusion and consistency like Go", () => {
    const t = vectors.tree;
    for (let n = 1; n <= t.leaves.length; n++) expect(w.merkleRoot(JSON.stringify(t.leaves.slice(0, n)))).toBe(t.roots[String(n)]);
    for (const p of t.inclusion) {
      expect(w.verifyInclusion(p.leaf_hash, p.index, p.size, JSON.stringify(p.proof), p.root), `${p.index}/${p.size}`).toBe(true);
      const forged = p.leaf_hash.replace(/.$/, p.leaf_hash.endsWith("0") ? "1" : "0");
      expect(w.verifyInclusion(forged, p.index, p.size, JSON.stringify(p.proof), p.root), `forged ${p.index}/${p.size}`).toBe(false);
      expect(w.verifyInclusion(p.leaf_hash, p.size, p.size, JSON.stringify(p.proof), p.root), `index past size ${p.size}`).toBe(false);
    }
    for (const c of t.consistency) {
      expect(w.verifyConsistency(c.first, c.second, c.root1, c.root2, JSON.stringify(c.proof)), `${c.first}->${c.second}`).toBe(true);
      expect(w.verifyConsistency(c.first, c.second, c.root2, c.root1, JSON.stringify(c.proof)) && c.root1 !== c.root2).toBe(false);
    }
  });

  it("judges checkpoints and approvals like Go", () => {
    for (const c of vectors.checkpoints) expect(JSON.parse(w.verifyCheckpoint(JSON.stringify(c.checkpoint))).ok, c.name).toBe(c.valid);
    for (const a of vectors.approvals)
      for (const c of a.cases) expect(JSON.parse(w.verifyApproval(JSON.stringify(a.approval), c.rules_did, c.case_id, c.now)).ok, `${a.name}/${c.name}`).toBe(c.ok);
  });

  it("verifies a whole log and notices a changed record, a missing record and a bad head", () => {
    const { entries, head } = vectorLog();
    const run = (e: unknown[], h: unknown) => JSON.parse(w.verifyLog(JSON.stringify(e), JSON.stringify(h)));
    expect(run(entries, head)).toMatchObject({ ok: true, size: 13, root_ok: true, bad: [] });

    const tampered = structuredClone(entries);
    tampered[6].record.subject = "someone-else";
    const t = run(tampered, head);
    expect(t.ok).toBe(false);
    expect(t.root_ok).toBe(false);
    expect(t.bad.map((b: { index: number }) => b.index)).toContain(6);

    expect(run(entries.slice(0, 12), head).ok).toBe(false);
    expect(run(entries, { ...head, root: head.root.replace(/.$/, "0") }).ok).toBe(false);
  });
});
