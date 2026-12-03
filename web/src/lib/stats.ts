import type { LogEntry } from "./demo-data";
import { paidAmount } from "./records";

const median = (xs: number[]) => {
  if (!xs.length) return null;
  const s = [...xs].sort((a, b) => a - b);
  const m = Math.floor(s.length / 2);
  return s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2;
};
const ms = (e: LogEntry) => Date.parse(e.record.ts);

export type Fairness = {
  cases: number;
  approved: number;
  denied: number;
  reviewed: number;
  denialReasons: [string, number][];
  paid: number;
  medianPayoutMinutes: number | null;
  appeals: { opened: number; upheld: number; overturned: number; pending: number; medianResolveMinutes: number | null };
};

/** Everything here is recomputed from public log records, which is the point of the page. */
export function fairness(log: LogEntry[]): Fairness {
  const decisions = new Map<string, LogEntry[]>();
  for (const e of log) if (e.record.type === "case.decision") decisions.set(e.record.subject, [...(decisions.get(e.record.subject) ?? []), e]);
  let approved = 0, denied = 0, reviewed = 0;
  const reasons = new Map<string, number>();
  for (const list of decisions.values()) {
    const last = list[list.length - 1].record.body as Record<string, unknown>;
    if (list.some((d) => (d.record.body as Record<string, unknown>).human_review)) reviewed++;
    if (last.outcome === "approved") approved++;
    else {
      denied++;
      reasons.set(String(last.reason_code), (reasons.get(String(last.reason_code)) ?? 0) + 1);
    }
  }
  const payoutTimes: number[] = [];
  for (const e of log) {
    if (paidAmount(e.record.type, e.record.body as Record<string, unknown>) === null) continue;
    const first = decisions.get(e.record.subject)?.[0];
    if (first) payoutTimes.push((ms(e) - ms(first)) / 60000);
  }
  const opened = new Map<string, LogEntry>();
  const resolved = new Map<string, LogEntry>();
  for (const e of log) {
    const id = String((e.record.body as Record<string, unknown>).appeal_id ?? "");
    if (e.record.type === "appeal.opened") opened.set(id, e);
    if (e.record.type === "appeal.resolved") resolved.set(id, e);
  }
  const outcomes = [...resolved.values()].map((e) => String((e.record.body as Record<string, unknown>).outcome));
  const resolveTimes = [...resolved].filter(([id]) => opened.has(id)).map(([id, e]) => (ms(e) - ms(opened.get(id)!)) / 60000);
  return {
    cases: decisions.size,
    approved,
    denied,
    reviewed,
    denialReasons: [...reasons].sort((a, b) => b[1] - a[1]),
    paid: payoutTimes.length,
    medianPayoutMinutes: median(payoutTimes),
    appeals: {
      opened: opened.size,
      upheld: outcomes.filter((o) => o === "upheld").length,
      overturned: outcomes.filter((o) => o === "overturned").length,
      pending: [...opened.keys()].filter((id) => !resolved.has(id)).length,
      medianResolveMinutes: median(resolveTimes),
    },
  };
}

export function duration(minutes: number | null): string {
  if (minutes === null) return "n/a";
  if (minutes < 90) return `${Math.max(1, Math.round(minutes))} min`;
  if (minutes < 60 * 48) return `${(minutes / 60).toFixed(1)} h`;
  return `${(minutes / 1440).toFixed(1)} days`;
}

/** What the Models page shows, as plain data so the browser can recompute it from the verified log. */
export type ModelFigures = { manifests: { index: number; digest: string }[]; receipts: Record<string, number> };

export function modelFigures(log: LogEntry[]): ModelFigures {
  const receipts: Record<string, number> = {};
  for (const e of log) {
    if (e.record.type !== "inference.receipt") continue;
    const d = String((e.record.body as Record<string, unknown>).model_digest);
    receipts[d] = (receipts[d] ?? 0) + 1;
  }
  const manifests = log
    .filter((e) => e.record.type === "model.manifest")
    .map((e) => ({ index: e.index, digest: String((e.record.body as Record<string, unknown>).model_digest) }));
  return { manifests, receipts };
}

/** The treasury as the log tells it: donations in, payouts out, per programme where the log says which. */
export type TreasuryFigures = {
  donated: number;
  paid_out: number;
  /** `paid_out` is null for a programme when some payout cannot be tied to one (older records name no programme). */
  programs: { id: string; donated: number; paid_out: number | null }[];
};

export function treasuryFromLog(log: LogEntry[]): TreasuryFigures {
  const donatedBy = new Map<string, number>();
  const paidBy = new Map<string, number>();
  const programOfCase = new Map<string, string>();
  let donated = 0;
  let paid = 0;
  let untied = 0;
  for (const e of log) {
    const b = e.record.body as Record<string, unknown>;
    if (e.record.type === "case.decision" && typeof b.program === "string" && b.program) programOfCase.set(e.record.subject, b.program);
  }
  for (const e of log) {
    const b = e.record.body as Record<string, unknown>;
    if (e.record.type === "donation.received") {
      // The pool is in dollars (the API counts the same way): a gift in another currency is on the
      // ledger for its donor but adds nothing a dollar payout can draw on.
      if ((typeof b.currency === "string" ? b.currency : "USD") !== "USD") continue;
      donated += Number(b.amount);
      donatedBy.set(String(b.program), (donatedBy.get(String(b.program)) ?? 0) + Number(b.amount));
    } else if (paidAmount(e.record.type, b) !== null) {
      const amount = paidAmount(e.record.type, b) as number;
      paid += amount;
      const program = programOfCase.get(e.record.subject);
      if (program) paidBy.set(program, (paidBy.get(program) ?? 0) + amount);
      else untied += amount;
    }
  }
  const ids = [...new Set([...donatedBy.keys(), ...paidBy.keys()])].sort((a, b) => a.localeCompare(b));
  return {
    donated,
    paid_out: paid,
    // With any untied payout we cannot say what each programme paid, so none is claimed.
    programs: ids.map((id) => ({ id, donated: donatedBy.get(id) ?? 0, paid_out: untied > 0 ? null : (paidBy.get(id) ?? 0) })),
  };
}

type ServerTreasury = { donated: number; paid_out: number; programs: { id: string; donated: number; paid_out?: number }[] };
const near = (a: number, b: number) => Math.abs(a - b) < 0.005;

/** Compare the API's totals with the log's. Returns what differs, empty when they agree. */
export function treasuryDifferences(server: ServerTreasury, mine: TreasuryFigures): string[] {
  const out: string[] = [];
  if (!near(server.donated, mine.donated)) out.push(`donated ${server.donated} vs ${mine.donated} on the log`);
  if (!near(server.paid_out, mine.paid_out)) out.push(`paid out ${server.paid_out} vs ${mine.paid_out} on the log`);
  const logged = new Map(mine.programs.map((p) => [p.id, p]));
  for (const p of server.programs) {
    const m = logged.get(p.id);
    if (!near(p.donated, m?.donated ?? 0)) out.push(`${p.id} donations ${p.donated} vs ${m?.donated ?? 0} on the log`);
    if (m?.paid_out != null && p.paid_out !== undefined && !near(p.paid_out, m.paid_out)) out.push(`${p.id} paid out ${p.paid_out} vs ${m.paid_out} on the log`);
  }
  for (const [id, m] of logged) {
    if (!server.programs.some((p) => p.id === id) && (m.donated !== 0 || (m.paid_out ?? 0) !== 0)) out.push(`${id} has logged money the API does not list`);
  }
  return out;
}
