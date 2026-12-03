import { describe, expect, it } from "vitest";
import type { LogEntry } from "../lib/demo-data";
import { paidAmount } from "../lib/records";
import { duration, fairness, modelFigures, treasuryDifferences, treasuryFromLog } from "../lib/stats";

let i = 0;
const e = (type: string, subject: string, ts: string, body: Record<string, unknown> = {}): LogEntry =>
  ({ index: i++, leaf_hash: "sha256:" + String(i).padStart(64, "0"), record: { v: 1, type, ts, charity: "c", subject, body, signer: "s", sig: "x" } }) as never;

describe("fairness", () => {
  const log = [
    e("case.decision", "case_a", "2026-01-01T00:00:00Z", { outcome: "approved" }),
    e("payout.sent", "case_a", "2026-01-01T00:30:00Z"),
    e("case.decision", "case_b", "2026-01-01T01:00:00Z", { outcome: "denied", reason_code: "income" }),
    e("case.decision", "case_c", "2026-01-01T02:00:00Z", { outcome: "approved", human_review: true }),
    e("appeal.opened", "case_b", "2026-01-02T00:00:00Z", { appeal_id: "ap1" }),
    e("appeal.resolved", "case_b", "2026-01-02T02:00:00Z", { appeal_id: "ap1", outcome: "overturned" }),
  ];

  it("counts decisions, reasons, payout times and appeals from the records alone", () => {
    expect(fairness(log)).toMatchObject({
      cases: 3, approved: 2, denied: 1, reviewed: 1, paid: 1, medianPayoutMinutes: 30,
      denialReasons: [["income", 1]],
      appeals: { opened: 1, overturned: 1, upheld: 0, pending: 0, medianResolveMinutes: 120 },
    });
  });

  it("is deterministic, which is what lets the browser compare it with the server's figures", () => {
    expect(JSON.stringify(fairness(log))).toBe(JSON.stringify(fairness([...log])));
  });

  it("changes when a record changes", () => {
    const edited = structuredClone(log);
    (edited[0].record.body as Record<string, unknown>).outcome = "denied";
    expect(JSON.stringify(fairness(edited))).not.toBe(JSON.stringify(fairness(log)));
  });
});

describe("modelFigures and duration", () => {
  it("lists manifests and counts receipts per digest", () => {
    const log = [e("model.manifest", "m", "t", { model_digest: "d1" }), e("inference.receipt", "r", "t", { model_digest: "d1" }), e("inference.receipt", "r", "t", { model_digest: "d2" })];
    expect(modelFigures(log)).toEqual({ manifests: [{ index: log[0].index, digest: "d1" }], receipts: { d1: 1, d2: 1 } });
  });

  it("formats durations", () => {
    expect(duration(null)).toBe("n/a");
    expect(duration(30)).toBe("30 min");
    expect(duration(180)).toBe("3.0 h");
    expect(duration(60 * 72)).toBe("3.0 days");
  });
});

describe("treasuryFromLog", () => {
  it("counts only dollar gifts: another currency is on the ledger but is not money a dollar payout can draw on", () => {
    const log = [
      e("donation.received", "d1", "2026-01-01T00:00:00Z", { program: "rent", amount: 100, currency: "USD" }),
      e("donation.received", "d2", "2026-01-01T00:01:00Z", { program: "rent", amount: 900000000, currency: "KES" }),
      e("donation.received", "d3", "2026-01-01T00:02:00Z", { program: "rent", amount: 20 }), // no currency: a dollar gift, as the API treats it
    ];
    expect(treasuryFromLog(log)).toMatchObject({ donated: 120, programs: [{ id: "rent", donated: 120 }] });
  });
});

describe("treasuryFromLog with cent amounts", () => {
  it("sums many awkward amounts to the cent, and the server's exact figure is not flagged as different", () => {
    const log: LogEntry[] = [];
    for (let k = 0; k < 20000; k++) log.push(e("donation.received", "d" + k, "2026-01-01T00:00:00Z", { program: "rent", amount: 0.01, currency: "USD" }));
    for (const a of [0.1, 0.2, 19.99, 19.99, 4.35, 0.29, 1234.56]) log.push(e("donation.received", "x", "2026-01-01T00:00:00Z", { program: "rent", amount: a, currency: "USD" }));
    log.push(e("payout.sent", "case_1", "2026-01-02T00:00:00Z", { amount: 250.25 }));
    const mine = treasuryFromLog(log);
    const exact = 20000 * 0.01 + 0.1 + 0.2 + 19.99 + 19.99 + 4.35 + 0.29 + 1234.56; // 1479.48 in exact cents
    expect(mine.donated).toBeCloseTo(1479.48, 2);
    expect(Math.abs(mine.donated - exact)).toBeLessThan(0.005);
    expect(treasuryDifferences({ donated: 1479.48, paid_out: 250.25, programs: [{ id: "rent", donated: 1479.48 }] }, mine)).toEqual([]);
    // a real difference of one cent is still caught
    expect(treasuryDifferences({ donated: 1479.49, paid_out: 250.25, programs: [{ id: "rent", donated: 1479.49 }] }, mine).length).toBeGreaterThan(0);
  });
});

describe("a payout settled by two people", () => {
  it("counts as paid in the treasury figures when it was resolved as sent, and not when it was resolved as not paid", () => {
    const log = [
      e("donation.received", "don_1", "2026-01-01T00:00:00Z", { amount: 500, program: "rent", currency: "USD" }),
      e("case.decision", "case_a", "2026-01-01T00:10:00Z", { outcome: "approved", program: "rent" }),
      e("payout.resolution", "case_a", "2026-01-01T02:00:00Z", { outcome: "sent", amount_usd: 180, evidence_ref: "UL3030GN88", checked_with: "bank_statement" }),
      e("case.decision", "case_b", "2026-01-01T00:20:00Z", { outcome: "approved", program: "rent" }),
      e("payout.resolution", "case_b", "2026-01-01T03:00:00Z", { outcome: "failed", amount_usd: 90, evidence_ref: "ticket-9001", checked_with: "provider_support" }),
    ];
    expect(treasuryFromLog(log)).toMatchObject({ donated: 500, paid_out: 180 });
    expect(fairness(log)).toMatchObject({ paid: 1 });
  });
  it("describes the record in words", () => {
    expect(paidAmount("payout.resolution", { outcome: "sent", amount_usd: 12.5 })).toBe(12.5);
    expect(paidAmount("payout.resolution", { outcome: "failed", amount_usd: 12.5 })).toBeNull();
    expect(paidAmount("payout.sent", { amount: 7 })).toBe(7);
    expect(paidAmount("donation.received", { amount: 7 })).toBeNull();
  });
});
