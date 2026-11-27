import { describe, expect, it } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { auditStaff, flagged } from "../lib/case-audit";
import type { Appeal, CaseRow, QueueItem } from "../lib/staff-types";
import { treasuryDifferences, treasuryFromLog } from "../lib/stats";

let i = 0;
const e = (type: string, subject: string, body: Record<string, unknown>): LogEntry =>
  ({ index: i++, leaf_hash: "sha256:" + String(i).padStart(64, "0"), record: { v: 1, type, ts: "2026-01-01T00:00:00Z", charity: "c", subject, body, signer: "s", sig: "x" } }) as never;

const log = [
  e("case.decision", "case_a", { outcome: "approved", amount: 150, reason_code: "eligible", needs_human: false }),
  e("case.decision", "case_b", { outcome: "denied", reason_code: "income", needs_human: false }),
  e("case.decision", "case_c", { outcome: "approved", amount: 240, reason_code: "eligible", needs_human: true }),
  e("appeal.opened", "case_b", { appeal_id: "ap_1", case_id: "case_b" }),
  e("appeal.resolved", "case_b", { appeal_id: "ap_1", outcome: "upheld" }),
  e("appeal.opened", "case_c", { appeal_id: "ap_2", case_id: "case_c" }),
];
const row = (case_id: string, outcome: string, amount: number, reason_code: string): CaseRow => ({ case_id, program: "p", channel: "sms", status: "decided", created_at: "t", identity_status: "verified", outcome, amount, reason_code });
const cases = [row("case_a", "approved", 150, "eligible"), row("case_b", "denied", 0, "income"), row("case_c", "approved", 240, "eligible"), { ...row("case_d", "", 0, ""), status: "received" }];
const queue: QueueItem[] = [{ decision_id: "dec_c", case_id: "case_c", amount: 240, opened: "t" }];
const appeals: Appeal[] = [
  { id: "ap_1", case_id: "case_b", status: "resolved", opened_at: "t", reason: "r", outcome: "upheld", decision_reason_code: "income" },
  { id: "ap_2", case_id: "case_c", status: "open", opened_at: "t", reason: "r", outcome: "", decision_reason_code: "eligible" },
];

const audit = (c = cases, q = queue, a = appeals, l = log) => auditStaff(l, c, q, a);

describe("auditStaff", () => {
  it("finds nothing wrong when the API agrees with the signed log", () => {
    const r = audit();
    expect(flagged(r.cases)).toEqual([]);
    expect(flagged(r.queue)).toEqual([]);
    expect(flagged(r.appeals)).toEqual([]);
    expect(r.unlistedDecisions).toEqual([]);
  });

  it("flags a case whose outcome, amount or reason was changed in the database", () => {
    const edited = [row("case_a", "approved", 900, "eligible"), row("case_b", "approved", 100, "income"), row("case_c", "approved", 240, "other"), cases[3]];
    const r = flagged(audit(edited).cases);
    expect(r.map((x) => x.id)).toEqual(["case_a", "case_b", "case_c"]);
    expect(r[0].problems[0]).toMatch(/amount is 900/);
    expect(r[1].problems[0]).toMatch(/outcome is approved here but denied/);
    expect(r[2].problems[0]).toMatch(/reason/);
  });

  it("flags an approval with no signed decision, and a signed decision the database lost", () => {
    const r = audit([...cases.slice(0, 3), row("case_d", "approved", 50, "eligible")]);
    expect(flagged(r.cases)[0].problems[0]).toMatch(/no signed decision/);
    const lost = audit([row("case_a", "", 0, ""), ...cases.slice(1)]);
    expect(flagged(lost.cases)[0].problems[0]).toMatch(/does not show/);
  });

  it("flags review items the log does not show waiting, or with another amount", () => {
    expect(flagged(audit(cases, [{ ...queue[0], amount: 999 }]).queue)[0].problems[0]).toMatch(/amount/);
    expect(flagged(audit(cases, [{ decision_id: "dec_a", case_id: "case_a", amount: 150, opened: "t" }]).queue)[0].problems[0]).toMatch(/waiting for review/);
    expect(flagged(audit(cases, [{ decision_id: "dec_z", case_id: "case_z", amount: 1, opened: "t" }]).queue)[0].problems[0]).toMatch(/no signed decision/);
  });

  it("flags appeals whose state disagrees with the log", () => {
    const wrongOutcome = [{ ...appeals[0], outcome: "overturned" }, appeals[1]];
    expect(flagged(audit(cases, queue, wrongOutcome).appeals)[0].problems[0]).toMatch(/outcome is overturned/);
    const reopened = [{ ...appeals[0], status: "open", outcome: "" }, appeals[1]];
    expect(flagged(audit(cases, queue, reopened).appeals)[0].problems[0]).toMatch(/still open/);
    const phantom = [...appeals, { ...appeals[1], id: "ap_9" }];
    expect(flagged(audit(cases, queue, phantom).appeals)[0].problems[0]).toMatch(/no appeal.opened/);
    const claimedResolved = [appeals[0], { ...appeals[1], status: "resolved", outcome: "upheld" }];
    expect(flagged(audit(cases, queue, claimedResolved).appeals)[0].problems[0]).toMatch(/no appeal.resolved/);
  });

  it("lists decisions missing from the case list, unless the list is truncated", () => {
    expect(audit(cases.slice(1)).unlistedDecisions).toEqual(["case_a"]);
    const full = Array.from({ length: 200 }, (_, n) => row(`case_x${n}`, "", 0, ""));
    expect(audit(full).unlistedDecisions).toEqual([]);
  });
});

describe("treasury recomputed from the log", () => {
  const don = (program: string, amount: number) => e("donation.received", "d", { program, amount, currency: "USD" });
  const dec = (caseId: string, program?: string) => e("case.decision", caseId, { outcome: "approved", amount: 100, ...(program ? { program } : {}) });
  const pay = (caseId: string, amount: number) => e("payout.sent", caseId, { amount });
  const logT = [don("rent", 500), don("rent", 100), don("food", 50), dec("case_a", "rent"), dec("case_b", "food"), pay("case_a", 150), pay("case_b", 20)];

  it("sums donations in and payouts out, per programme", () => {
    expect(treasuryFromLog(logT)).toEqual({
      donated: 650,
      paid_out: 170,
      programs: [{ id: "food", donated: 50, paid_out: 20 }, { id: "rent", donated: 600, paid_out: 150 }],
    });
  });

  it("claims no per-programme payout when a payout cannot be tied to a programme", () => {
    const old = [...logT, dec("case_old"), pay("case_old", 30)];
    const t = treasuryFromLog(old);
    expect(t.paid_out).toBe(200);
    expect(t.programs.every((p) => p.paid_out === null)).toBe(true);
  });

  it("agrees with a matching API and names every difference otherwise", () => {
    const mine = treasuryFromLog(logT);
    const same = { donated: 650, paid_out: 170, programs: [{ id: "food", donated: 50, paid_out: 20 }, { id: "rent", donated: 600, paid_out: 150 }] };
    expect(treasuryDifferences(same, mine)).toEqual([]);
    const d = treasuryDifferences({ donated: 9000, paid_out: 170, programs: [{ id: "rent", donated: 600, paid_out: 999 }] }, mine);
    expect(d.join(" ")).toMatch(/donated 9000 vs 650/);
    expect(d.join(" ")).toMatch(/rent paid out 999 vs 150/);
    expect(d.join(" ")).toMatch(/food has logged money the API does not list/);
    expect(treasuryDifferences({ ...same, paid_out: 0 }, mine).join(" ")).toMatch(/paid out 0 vs 170/);
  });

  it("does not compare per-programme payouts it cannot tie to a programme", () => {
    const t = treasuryFromLog([...logT, dec("case_old"), pay("case_old", 30)]);
    const server = { donated: 650, paid_out: 200, programs: [{ id: "food", donated: 50, paid_out: 7 }, { id: "rent", donated: 600, paid_out: 7 }] };
    expect(treasuryDifferences(server, t)).toEqual([]);
  });
});
