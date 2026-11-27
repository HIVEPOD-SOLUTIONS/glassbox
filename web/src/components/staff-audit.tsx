"use client";

// Checks the staff API's case data against the signed log. The personal details stay off the log,
// but every decision, review item and appeal is in a signed record, so a database or API that
// disagrees with the log is shown here, row by row.
import { useEffect, useState } from "react";
import { auditStaff, flagged, type StaffAudit as Result } from "@/lib/case-audit";
import { treasuryDifferences, treasuryFromLog } from "@/lib/stats";
import type { Appeal, CaseRow, QueueItem } from "@/lib/staff-types";
import { verifyWholeLog } from "@/lib/verified-log";
import { logLines } from "@/components/log-audit";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Treasury = { donated: number; paid_out: number; programs: { id: string; donated: number; paid_out?: number }[] };
type State = { lines: { ok: boolean | null; text: string }[]; result: Result | null; treasury: string[] | null };

export function StaffAudit({ cases, queue, appeals, treasury }: { cases: CaseRow[]; queue: QueueItem[]; appeals: Appeal[]; treasury: Treasury | null }) {
  const [state, setState] = useState<State | null>(null);
  const key = JSON.stringify([cases, queue, appeals, treasury]);

  useEffect(() => {
    let live = true;
    (async () => {
      const v = await verifyWholeLog({ needAll: true });
      if (!live) return;
      if (v.status === "unavailable") return setState({ lines: [{ ok: null, text: v.reason }], result: null, treasury: null });
      const lines = logLines(v);
      if (v.status !== "verified") return setState({ lines, result: null, treasury: null });
      if (!v.complete) return setState({ lines: [...lines, { ok: null, text: "Case data not compared: the log is too large to hold in this browser" }], result: null, treasury: null });
      setState({
        lines,
        result: auditStaff(v.entries, cases, queue, appeals),
        treasury: treasury ? treasuryDifferences(treasury, treasuryFromLog(v.entries)) : null,
      });
    })();
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  if (!state)
    return (
      <p className="status status-quiet">
        <span className="spinner" aria-hidden />
        Checking this data against the signed log
      </p>
    );

  const { lines, result, treasury: tdiff } = state;
  const rows = result ? [...flagged(result.cases).map((r) => ({ kind: "Case", ...r })), ...flagged(result.queue).map((r) => ({ kind: "Review item", ...r })), ...flagged(result.appeals).map((r) => ({ kind: "Appeal", ...r }))] : [];
  const checked = result ? result.cases.length + result.queue.length + result.appeals.length : 0;
  const clean = result && rows.length === 0 && result.unlistedDecisions.length === 0 && !tdiff?.length;

  return (
    <div className="stack-8" role="status">
      {lines.map((l, i) => (
        <p key={i} className={`status ${l.ok === true ? "status-ok" : l.ok === false ? "status-error" : "status-quiet"}`}>
          {l.ok === true ? <CheckIcon /> : l.ok === false ? <BlockIcon /> : <ClockIcon />}
          {l.text}
        </p>
      ))}
      {result && (
        <p className={`status ${clean ? "status-ok" : "status-error"}`}>
          {clean ? <CheckIcon /> : <BlockIcon />}
          {clean
            ? `${checked} case, review and appeal records agree with the signed decisions on the log`
            : `${rows.length + result.unlistedDecisions.length + (tdiff?.length ?? 0)} disagreement${rows.length + result.unlistedDecisions.length + (tdiff?.length ?? 0) === 1 ? "" : "s"} with the signed log`}
        </p>
      )}
      {tdiff && (
        <p className={`status ${tdiff.length === 0 ? "status-ok" : "status-error"}`}>
          {tdiff.length === 0 ? <CheckIcon /> : <BlockIcon />}
          {tdiff.length === 0 ? "Treasury totals match the logged donations and payouts" : `Treasury totals differ from the log: ${tdiff.join("; ")}`}
        </p>
      )}
      {rows.map((r) => (
        <p key={r.kind + r.id} className="status status-error">
          <BlockIcon />
          <span>
            {r.kind} <span className="mono">{r.id}</span>: {r.problems.join("; ")}
          </span>
        </p>
      ))}
      {result?.unlistedDecisions.map((id) => (
        <p key={id} className="status status-error">
          <BlockIcon />
          <span>
            The log holds a decision for <span className="mono">{id}</span> that is missing from the case list
          </span>
        </p>
      ))}
    </div>
  );
}
