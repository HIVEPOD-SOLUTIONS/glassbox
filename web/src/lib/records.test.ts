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
