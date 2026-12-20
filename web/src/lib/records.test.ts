import { describe, expect, it } from "vitest";
import type { LogRecord } from "./demo-data";
import { describeRecord } from "./records";

const rec = (type: string, body: Record<string, unknown>): LogRecord => ({
  v: 1, type, ts: "2026-11-27T00:00:00Z", charity: "did:key:zc", subject: "chaintx_AB_3", body, signer: "did:key:zs", sig: "ed25519:x",
});

describe("describeRecord treasury.admin", () => {
  const body = (action: string, extra: Record<string, unknown> = {}) => ({
    contract: "treasury", contract_address: "me1treasury", action, tx_hash: "ABC123", height: 42, event_index: 3,
    attributes: [{ key: "contract", value: "treasury" }, { key: "action", value: action }, { key: "by", value: "me1admin" }], ...extra,
  });

  it("says in plain words what the administrator did", () => {
    expect(describeRecord(rec("treasury.admin", body("pause")))).toMatchObject({ title: "Treasury: paused" });
    expect(describeRecord(rec("treasury.admin", body("unpause"))).title).toBe("Treasury: resumed");
    expect(describeRecord(rec("treasury.admin", { ...body("update_operators"), contract: "anchor" })).title).toBe("Anchor: operators updated");
  });

  it("names who acted and where it is on chain", () => {
    const s = describeRecord(rec("treasury.admin", body("pause")));
    expect(s.detail).toContain("me1admin");
    expect(s.detail).toContain("block 42");
    expect(s.detail).toContain("ABC123");
  });

  it("does not fail on an action it has no wording for, or a damaged body", () => {
    expect(describeRecord(rec("treasury.admin", body("some_new_action"))).title).toBe("Treasury: some new action");
    expect(() => describeRecord(rec("treasury.admin", {}))).not.toThrow();
    expect(() => describeRecord(rec("treasury.admin", { attributes: "x", contract: 5 }))).not.toThrow();
  });
});

describe("describeRecord for appeals and models", () => {
  it("says what an appeal and its result were, without naming anyone", () => {
    expect(describeRecord(rec("appeal.opened", { case_id: "case_1", appeal_id: "apl_1", reason_code: "income_too_high" }))).toMatchObject({
      title: "Decision appealed",
      detail: "Case case_1 was appealed: the decision was income too high",
    });
    expect(describeRecord(rec("appeal.resolved", { case_id: "case_1", outcome: "upheld", reviewer_role: "program_lead", reviewer: "stf_x" }))).toEqual({
      title: "Appeal reviewed: decision stands",
      detail: "A program lead reviewed case_1",
      amount: undefined,
    });
    const over = describeRecord(rec("appeal.resolved", { case_id: "case_2", outcome: "overturned", amount: 120, reviewer_role: "admin" }));
    expect(over.title).toBe("Appeal upheld: decision overturned");
    expect(over.amount).toBe("$120.00");
    expect(over.detail).not.toContain("stf_");
  });

  it("describes a model manifest and an inference receipt, and labels every contract", () => {
    expect(describeRecord(rec("model.manifest", { model: "llama-3", model_digest: "sha256:0123456789abcdef0123456789", license: "apache-2.0" }))).toMatchObject({
      title: "Model registered: llama-3",
    });
    expect(describeRecord(rec("inference.receipt", { model: "llama-3" })).title).toBe("Model inference receipt");
    expect(describeRecord(rec("treasury.admin", { contract: "stablecoin", action: "pause", tx_hash: "T", height: 1 })).title).toBe("Stablecoin: paused");
  });
});
