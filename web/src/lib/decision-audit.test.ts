import { beforeAll, describe, expect, it } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { compareDecision, factsHash, type DecisionClaim } from "../lib/decision-audit";
import { loadWasm } from "../test/setup";

beforeAll(() => void loadWasm());

describe("factsHash", () => {
  // Reference values computed by the Go rules service (lib.JCS then lib.SHA256Hex).
  it("matches the hash the Go rules service computes", async () => {
    expect(await factsHash({ monthly_income_usd: 250, arrears_months: 2, arrears_usd: 400, household_size: 3 })).toBe(
      "sha256:5bcb49f101c4e10558d6daa08a807c8052becdd69d4ab48098f9f54476e4e6df",
    );
    expect(await factsHash({ household_size: 1, arrears_usd: 120, arrears_months: 1, monthly_income_usd: 199.5 })).toBe(
      "sha256:c03f82f357be05754d5f6c63919075b43d67572f020724292f02664725c46dea",
    );
  });

  it("does not depend on key order and changes with any value", async () => {
    const a = await factsHash({ a: 1, b: 2 });
    expect(await factsHash({ b: 2, a: 1 })).toBe(a);
    expect(await factsHash({ a: 1, b: 3 })).not.toBe(a);
  });
});

describe("compareDecision", () => {
  const entry = (over: Record<string, unknown> = {}, type = "case.decision", subject = "case_x"): LogEntry =>
    ({ index: 7, leaf_hash: "sha256:" + "ab".repeat(32), record: { v: 1, type, ts: "t", charity: "c", subject, signer: "s", sig: "x", body: { case_id: "case_x", outcome: "approved", amount: 120, reason_code: "eligible", rule: "emergency-rent@1", facts_hash: "sha256:" + "11".repeat(32), ...over } } }) as never;
  const claim: DecisionClaim = { caseId: "case_x", outcome: "approved", amount: 120, reasonCode: "eligible", ruleRef: "emergency-rent@1", factsHash: "sha256:" + "11".repeat(32) };

  it("accepts a decision exactly as the log holds it", () => {
    expect(compareDecision(entry(), claim)).toEqual({ decision: [], facts: true, rule: true });
  });

  it("flags a changed outcome, amount or reason", () => {
    expect(compareDecision(entry({ outcome: "denied" }), claim).decision[0]).toMatch(/outcome is approved here but denied/);
    expect(compareDecision(entry({ amount: 250 }), claim).decision[0]).toMatch(/amount is 120 here but 250/);
    expect(compareDecision(entry({ reason_code: "other" }), claim).decision[0]).toMatch(/reason/);
  });

  it("flags facts that are not the ones decided on", () => {
    expect(compareDecision(entry({ facts_hash: "sha256:" + "22".repeat(32) }), claim).facts).toBe(false);
  });

  it("flags another rule version, another case, another record type and a missing record", () => {
    expect(compareDecision(entry({ rule: "emergency-rent@2" }), claim).rule).toBe(false);
    expect(compareDecision(entry({}, "case.decision", "case_y"), claim).decision[0]).toMatch(/different case/);
    expect(compareDecision(entry({}, "payout.sent"), claim).decision[0]).toMatch(/not a decision/);
    expect(compareDecision(undefined, claim).decision[0]).toMatch(/no record/);
    expect(compareDecision(entry(), { ...claim, ruleRef: undefined }).rule).toBeNull();
  });
});
