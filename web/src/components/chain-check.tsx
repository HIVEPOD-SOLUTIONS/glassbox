"use client";

import { useState } from "react";
import { staffCall } from "@/lib/staff";
import { chainCheckSummary, type ChainCheck } from "@/lib/chain-check";

/** Asks the chain what it recorded for this case's payout and compares it with the payout row. Read-only. */
export function ChainCheckButton({ caseId }: { caseId: string }) {
  const [state, setState] = useState<{ busy: boolean; result?: ChainCheck; error?: string }>({ busy: false });
  async function run() {
    setState({ busy: true });
    try {
      setState({ busy: false, result: await staffCall<ChainCheck>(`/v1/cases/${caseId}/chain-check`) });
    } catch (e) {
      setState({ busy: false, error: (e as Error).message });
    }
  }
  const sum = state.result ? chainCheckSummary(state.result) : null;
  return (
    <span style={{ display: "inline-flex", flexDirection: "column", gap: 4, alignItems: "flex-start" }}>
      <button type="button" className="text-action" onClick={run} disabled={state.busy}>{state.busy ? "Asking the chain" : "Check on chain"}</button>
      {state.error && <span className="caption" role="alert" style={{ color: "var(--danger, #c0392b)" }}>{state.error}</span>}
      {sum && <span className="caption" role="status" data-testid="chain-check" style={{ color: sum.tone === "bad" ? "var(--danger, #c0392b)" : undefined }}>{sum.text}</span>}
    </span>
  );
}
