import { describe, expect, it } from "vitest";
import {
  approvalState,
  canPropose,
  checkedWithOptions,
  evidenceProblem,
  outcomeSentence,
  readiness,
  timeLeft,
  type Resolution,
  type StuckPayout,
} from "./payout-resolutions";

const res = (over: Partial<Resolution> = {}): Resolution => ({
  id: "prs_1", payout_id: "pay_1", case_id: "case_1", attempt: 1, outcome: "failed", checked_with: "provider_portal", evidence_ref: "ref-123456", note: "",
  status: "pending", requested_by: { id: "stf_lead", name: "Lead" }, requested_at: "2026-12-03T10:00:00Z", expires_at: "2026-12-04T10:00:00Z",
  decided_by: null, decided_at: null, log_index: null, ...over,
});

const stuck = (over: Partial<StuckPayout> = {}): StuckPayout => ({
  payout_id: "pay_1", case_id: "case_1", rail: "mpesa", amount_usd: 100, attempt: 1, provider: "mpesa", state: "unknown", raw_status: "timeout", amount_local_minor: 1295000,
  currency: "KES", polls: 3, conflict: false, sent_at: "2026-12-03T08:00:00Z", eligible: true, eligible_at: "2026-12-03T09:00:00Z", blocker: "", pending: null, ...over,
});

describe("the evidence reference", () => {
  it("needs 6 to 120 characters on one line", () => {
    expect(evidenceProblem("")).not.toBe("");
    expect(evidenceProblem("   abc   ")).not.toBe("");
    expect(evidenceProblem("x".repeat(121))).not.toBe("");
    expect(evidenceProblem("ref-123\nmore")).not.toBe("");
    expect(evidenceProblem("  UL3030GN88  ")).toBe("");
    expect(evidenceProblem("x".repeat(120))).toBe("");
  });
});

describe("how the evidence was found", () => {
  it("never lets the recipient's word show that the money did not move", () => {
    expect(checkedWithOptions("failed").map((o) => o.value)).toEqual(["provider_portal", "provider_support", "bank_statement"]);
    expect(checkedWithOptions("sent").map((o) => o.value)).toContain("recipient_confirmed");
  });
});

describe("who may act", () => {
  it("lets an administrator or a programme lead propose, nobody else", () => {
    expect(canPropose("admin")).toBe(true);
    expect(canPropose("program_lead")).toBe(true);
    expect(canPropose("reviewer")).toBe(false);
    expect(canPropose("")).toBe(false);
  });
  it("lets only a different administrator approve", () => {
    expect(approvalState("admin", "stf_admin", res()).canApprove).toBe(true);
    expect(approvalState("admin", "stf_lead", res())).toMatchObject({ canApprove: false, why: expect.stringContaining("different person") });
    expect(approvalState("program_lead", "stf_other", res())).toMatchObject({ canApprove: false, why: expect.stringContaining("administrator") });
    expect(approvalState("admin", "stf_admin", res({ status: "applied" })).canApprove).toBe(false);
    expect(approvalState("admin", "stf_admin", res({ status: "expired" })).canApprove).toBe(false);
  });
});

describe("wording", () => {
  it("says what each outcome means", () => {
    expect(outcomeSentence("sent")).toBe("the money did move");
    expect(outcomeSentence("failed")).toBe("the money did not move");
  });
  it("counts the time left", () => {
    const now = new Date("2026-12-03T10:00:00Z");
    expect(timeLeft("2026-12-04T10:00:00Z", now)).toBe("24 hours left");
    expect(timeLeft("2026-12-03T11:30:00Z", now)).toBe("1 hour left");
    expect(timeLeft("2026-12-03T10:20:00Z", now)).toBe("20 minutes left");
    expect(timeLeft("2026-12-03T10:00:10Z", now)).toBe("1 minute left");
    expect(timeLeft("2026-12-03T09:00:00Z", now)).toBe("expired");
    expect(timeLeft("garbage", now)).toBe("expired");
  });
  it("tells a person whether they may act yet", () => {
    expect(readiness(stuck()).tone).toBe("ok");
    expect(readiness(stuck({ eligible: false, blocker: "still asking the provider" }))).toEqual({ text: "still asking the provider", tone: "warn" });
    expect(readiness(stuck({ conflict: true })).tone).toBe("bad");
    expect(readiness(stuck({ pending: res() })).tone).toBe("warn");
    expect(readiness(stuck({ conflict: true, pending: res() })).tone).toBe("bad"); // a contradiction outranks a waiting proposal
  });
});
