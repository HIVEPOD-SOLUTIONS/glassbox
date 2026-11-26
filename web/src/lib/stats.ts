import type { LogEntry } from "./demo-data";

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
    if (e.record.type !== "payout.sent") continue;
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
