"use client";

import { useState } from "react";
import { staffCall } from "@/lib/staff";
import { formatTs } from "@/lib/format";
import { formatLocal, messagesLine, stateView, type CaseActivity } from "@/lib/case-activity";

/** A case's money movement and messages, on demand: the payout, each provider attempt, and how often the applicant was texted. Read-only. */
export function CaseActivityButton({ caseId }: { caseId: string }) {
  const [state, setState] = useState<{ open: boolean; busy: boolean; data?: CaseActivity; error?: string }>({ open: false, busy: false });
  async function toggle() {
    if (state.open) return setState({ ...state, open: false });
    setState({ open: true, busy: true });
    try {
      setState({ open: true, busy: false, data: await staffCall<CaseActivity>(`/v1/cases/${caseId}/activity`) });
    } catch (e) {
      setState({ open: true, busy: false, error: (e as Error).message });
    }
  }
  return (
    <span style={{ display: "inline-flex", flexDirection: "column", gap: 6, alignItems: "flex-start" }}>
      <button type="button" className="text-action" onClick={toggle} aria-expanded={state.open}>{state.open ? "Hide details" : "Details"}</button>
      {state.open && (
        <span data-testid="case-activity" style={{ display: "block", minWidth: 260, maxWidth: 420, textAlign: "left" }}>
          {state.busy && <span className="caption">Loading</span>}
          {state.error && <span className="caption" role="alert" style={{ color: "var(--danger, #c0392b)" }}>{state.error}</span>}
          {state.data && <Detail a={state.data} />}
        </span>
      )}
    </span>
  );
}

function Detail({ a }: { a: CaseActivity }) {
  return (
    <>
      <span className="small" style={{ display: "block" }}>
        {a.payout ? (
          <>
            <strong>Payout</strong> ${a.payout.amount_usd.toFixed(2)} on <span className="mono">{a.payout.rail}</span>: {a.payout.status}
            {a.payout.tx_ref ? <span className="mono" style={{ wordBreak: "break-all" }}> ({a.payout.tx_ref})</span> : null}
          </>
        ) : (
          "No payout has been started for this case."
        )}
      </span>
      {a.attempts.length > 0 && (
        <ul className="rows" aria-label="Provider attempts" style={{ margin: "6px 0" }}>
          {a.attempts.map((t) => {
            const v = stateView(t.state, t.conflict);
            return (
              <li key={t.attempt} className="row" style={{ display: "block" }}>
                <span className="small" style={{ display: "block" }}>
                  <strong>Attempt {t.attempt}</strong> via {t.provider}: {formatLocal(t.amount_local_minor, t.currency)}
                  {t.fx_rate ? ` at ${t.fx_rate} per US dollar${t.fx_as_of ? ` (${t.fx_as_of})` : ""}` : ""}
                </span>
                <span className="small" style={{ display: "block", color: v.tone === "bad" ? "var(--danger, #c0392b)" : undefined }}>
                  {v.label}
                  {t.reason ? `. ${t.reason}` : ""}
                </span>
                <span className="caption">
                  {t.polls} check{t.polls === 1 ? "" : "s"}, updated {formatTs(t.updated_at)}
                  {t.provider_ref ? <span className="mono"> / {t.provider_ref}</span> : null}
                </span>
              </li>
            );
          })}
        </ul>
      )}
      {a.attempts.some((t) => t.state === "unknown") && (
        <span className="small status-warn" style={{ display: "block", margin: "4px 0" }}>
          The provider never gave a final answer. See &ldquo;Payouts that need a person&rdquo; further down this page.
        </span>
      )}
      <span className="caption" style={{ display: "block" }}>{messagesLine(a.messages, formatTs)}</span>
    </>
  );
}
