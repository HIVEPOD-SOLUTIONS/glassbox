/**
 * Staff case data holds personal details that never go on the public log, but every decision made
 * about a case does: the outcome, amount, reason and rule are in a signed record. This checks what
 * the staff API says about each case, review item and appeal against those records, so a database
 * that was edited, or an API that lies, shows up as a mismatch with the signed log.
 */
import type { LogEntry } from "./demo-data";
import type { Appeal, CaseRow, QueueItem } from "./staff-types";

type Body = Record<string, unknown>;
const body = (e: LogEntry) => e.record.body as Body;
const money = (n: unknown) => Math.round(Number(n) * 100);

export type RowAudit = { id: string; problems: string[] };
export type StaffAudit = { cases: RowAudit[]; queue: RowAudit[]; appeals: RowAudit[]; unlistedDecisions: string[] };

function index(log: LogEntry[]) {
  const decisions = new Map<string, LogEntry[]>();
  const opened = new Map<string, LogEntry>();
  const resolved = new Map<string, LogEntry>();
  for (const e of log) {
    if (e.record.type === "case.decision") decisions.set(e.record.subject, [...(decisions.get(e.record.subject) ?? []), e]);
    const id = String(body(e).appeal_id ?? "");
    if (e.record.type === "appeal.opened") opened.set(id, e);
    if (e.record.type === "appeal.resolved") resolved.set(id, e);
  }
  return { decisions, opened, resolved };
}

/** `log` must be the complete, verified log. */
export function auditStaff(log: LogEntry[], cases: CaseRow[], queue: QueueItem[], appeals: Appeal[]): StaffAudit {
  const { decisions, opened, resolved } = index(log);
  const last = (caseId: string) => decisions.get(caseId)?.at(-1);

  const caseRows = cases.map((c): RowAudit => {
    const problems: string[] = [];
    const d = last(c.case_id);
    if (c.outcome === "") {
      if (d) problems.push(`the log holds a ${String(body(d).outcome)} decision for this case that the database does not show`);
    } else if (!d) {
      problems.push(`the database says ${c.outcome}, but no signed decision for this case is on the log`);
    } else {
      const b = body(d);
      if (b.outcome !== c.outcome) problems.push(`outcome is ${c.outcome} here but ${String(b.outcome)} on the log`);
      if (c.outcome === "approved" && money(b.amount) !== money(c.amount)) problems.push(`amount is ${c.amount} here but ${String(b.amount)} on the log`);
      if (String(b.reason_code ?? "") !== c.reason_code) problems.push(`reason is "${c.reason_code}" here but "${String(b.reason_code ?? "")}" on the log`);
    }
    return { id: c.case_id, problems };
  });

  const queueRows = queue.map((q): RowAudit => {
    const problems: string[] = [];
    const d = last(q.case_id);
    const b = d ? body(d) : null;
    if (!d || !b) problems.push("no signed decision for this review item is on the log");
    else {
      if (b.outcome !== "approved" || b.needs_human !== true) problems.push("the log does not show this decision waiting for review");
      if (money(b.amount) !== money(q.amount)) problems.push(`amount is ${q.amount} here but ${String(b.amount)} on the log`);
    }
    return { id: q.decision_id, problems };
  });

  const appealRows = appeals.map((a): RowAudit => {
    const problems: string[] = [];
    const o = opened.get(a.id);
    const r = resolved.get(a.id);
    if (!o) problems.push("no appeal.opened record for this appeal is on the log");
    else if (o.record.subject !== a.case_id) problems.push("the log opened this appeal on a different case");
    if (a.status === "resolved") {
      if (!r) problems.push("marked resolved here, but no appeal.resolved record is on the log");
      else if (String(body(r).outcome) !== a.outcome) problems.push(`outcome is ${a.outcome} here but ${String(body(r).outcome)} on the log`);
    } else if (r) problems.push("still open here, but the log shows it resolved");
    return { id: a.id, problems };
  });

  // The case list is the newest 200; only when it is not truncated can missing cases be called missing.
  const shown = new Set(cases.map((c) => c.case_id));
  const unlisted = cases.length < 200 ? [...decisions.keys()].filter((id) => !shown.has(id)) : [];
  return { cases: caseRows, queue: queueRows, appeals: appealRows, unlistedDecisions: unlisted };
}

export const flagged = (rows: RowAudit[]) => rows.filter((r) => r.problems.length > 0);
