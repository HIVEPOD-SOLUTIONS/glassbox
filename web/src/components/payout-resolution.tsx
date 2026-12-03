"use client";

import { useCallback, useEffect, useState } from "react";
import { ConfirmButton } from "@/components/inline-actions";
import { BlockIcon } from "@/components/icons";
import { staffCall, type StaffMember } from "@/lib/staff";
import { formatTs, formatUsd } from "@/lib/format";
import { formatLocal, stateView } from "@/lib/case-activity";
import {
  OUTCOME_OPTIONS,
  STATUS_LABEL,
  approvalState,
  canPropose,
  checkedWithLabel,
  checkedWithOptions,
  evidenceProblem,
  outcomeSentence,
  readiness,
  timeLeft,
  type Resolution,
  type StuckPayout,
} from "@/lib/payout-resolutions";

/**
 * Payouts whose payment provider never gave a final answer, and the two-person way to settle them: one person
 * proposes what happened with the evidence, a different administrator approves. No browser dialogs: every
 * question is asked in place. The API enforces every rule (services/api/payout_resolution.go).
 */
export function StuckPayoutsPanel({ staff }: { staff: StaffMember }) {
  const [rows, setRows] = useState<StuckPayout[] | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");

  const reload = useCallback(async () => {
    try {
      setRows(await staffCall<StuckPayout[]>("/v1/payouts/stuck"));
    } catch (e) {
      setError((e as Error).message);
      setRows([]);
    }
  }, []);
  useEffect(() => {
    reload();
  }, [reload]);

  /** Runs one call, shows what became of it, refreshes, and says whether the call itself worked. */
  async function act(label: string, fn: () => Promise<Resolution>, done: (r: Resolution) => string): Promise<boolean> {
    setBusy(label);
    setError("");
    setNotice("");
    let ok = true;
    try {
      setNotice(done(await fn()));
    } catch (e) {
      setError((e as Error).message);
      ok = false;
    }
    await reload();
    setBusy("");
    return ok;
  }

  const count = rows?.length ?? 0;
  return (
    <section className="panel stack-12" aria-labelledby="stuck" data-testid="stuck-payouts">
      <div className="panel-head">
        <h2 id="stuck" className="section-heading">Payouts that need a person</h2>
        <span className="caption num">{count}</span>
      </div>
      <p className="small">
        A mobile-money payout can end up with no answer from the provider. It is never retried on its own, because the money may have moved. Find out
        what happened on the provider&apos;s own portal, then record it here: one person proposes, a different administrator approves.
      </p>
      {error && <p className="status status-error" role="alert"><BlockIcon size={14} />{error}</p>}
      {notice && <p className="status status-ok" role="status">{notice}</p>}
      {rows === null ? (
        <p className="caption">Loading</p>
      ) : rows.length === 0 ? (
        <p className="small">None right now. Every mobile-money payout is either settled or still being checked automatically.</p>
      ) : (
        <ul className="rows" aria-label="Payouts that need a person">
          {rows.map((p) => (
            <StuckRow key={p.payout_id} p={p} staff={staff} busy={busy} act={act} />
          ))}
        </ul>
      )}
    </section>
  );
}

type Act = (label: string, fn: () => Promise<Resolution>, done: (r: Resolution) => string) => Promise<boolean>;

function StuckRow({ p, staff, busy, act }: { p: StuckPayout; staff: StaffMember; busy: string; act: Act }) {
  const ready = readiness(p);
  const v = stateView(p.state, p.conflict);
  return (
    <li className="row" style={{ display: "block" }} data-testid={`stuck-${p.payout_id}`}>
      <span className="small" style={{ display: "block" }}>
        <strong>{formatUsd(p.amount_usd)}</strong> ({formatLocal(p.amount_local_minor, p.currency)}) via {p.provider}, case <span className="mono">{p.case_id}</span>
      </span>
      <span className="small" style={{ display: "block" }}>{v.label}</span>
      <span className="caption" style={{ display: "block" }}>
        Sent {formatTs(p.sent_at)}, attempt {p.attempt}, {p.polls} automatic check{p.polls === 1 ? "" : "s"}
        {p.raw_status ? <>, provider said <span className="mono">{p.raw_status}</span></> : null}
      </span>
      <span className={`small ${ready.tone === "ok" ? "status-ok" : ready.tone === "bad" ? "status-error" : "status-warn"}`} style={{ display: "block", margin: "4px 0" }}>{ready.text}</span>
      {p.pending ? (
        <Proposal r={p.pending} staff={staff} busy={busy} act={act} />
      ) : p.eligible && canPropose(staff.role) ? (
        <ProposeForm p={p} busy={busy} act={act} />
      ) : p.eligible ? (
        <span className="caption">Only an administrator or a programme lead can propose a resolution.</span>
      ) : null}
    </li>
  );
}

function Proposal({ r, staff, busy, act }: { r: Resolution; staff: StaffMember; busy: string; act: Act }) {
  const { canApprove, why } = approvalState(staff.role, staff.id, r);
  const mine = r.requested_by.id === staff.id;
  const dangerous =
    r.outcome === "failed"
      ? "This marks the payout failed and frees it to be paid again. If the money did move, the recipient is paid twice."
      : "This marks the payout sent, with the evidence reference as its receipt.";
  return (
    <div className="stack-8" role="group" aria-label="Waiting proposal" style={{ borderLeft: "3px solid var(--line, #ccc)", paddingLeft: 10 }}>
      <span className="small">
        <strong>{r.requested_by.name}</strong> proposes that {outcomeSentence(r.outcome)}.
      </span>
      <span className="caption" style={{ display: "block" }}>
        Checked with: {checkedWithLabel(r.checked_with)}. Evidence: <span className="mono" style={{ wordBreak: "break-all" }}>{r.evidence_ref}</span>
        {r.note ? <>. Note: {r.note}</> : null}. {timeLeft(r.expires_at, new Date())}.
      </span>
      <span style={{ display: "inline-flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
        {canApprove && (
          <ConfirmButton
            label="Approve"
            question={dangerous}
            confirmLabel="Yes, approve"
            className="btn btn-primary btn-compact"
            onConfirm={() => act(r.id, () => staffCall<Resolution>(`/v1/payout-resolutions/${r.id}/approve`, "POST"), (x) => `Approved: ${outcomeSentence(x.outcome)}. The payout is now ${x.outcome}.`)}
          />
        )}
        {(staff.role === "admin" || mine) && (
          <button
            type="button"
            className="btn btn-secondary btn-compact"
            disabled={!!busy}
            onClick={() => act(r.id, () => staffCall<Resolution>(`/v1/payout-resolutions/${r.id}/reject`, "POST"), () => (mine ? "Withdrawn." : "Declined."))}
          >
            {mine ? "Withdraw" : "Decline"}
          </button>
        )}
        {why && <span className="caption">{why}</span>}
      </span>
    </div>
  );
}

function ProposeForm({ p, busy, act }: { p: StuckPayout; busy: string; act: Act }) {
  const [open, setOpen] = useState(false);
  const [outcome, setOutcome] = useState<"failed" | "sent">("failed");
  const [checked, setChecked] = useState("provider_portal");
  const [evidence, setEvidence] = useState("");
  const [note, setNote] = useState("");
  const [err, setErr] = useState("");

  const options = checkedWithOptions(outcome);
  if (!open) {
    return (
      <button type="button" className="btn btn-secondary btn-compact" onClick={() => setOpen(true)}>
        Resolve this payout
      </button>
    );
  }
  const close = () => { setOpen(false); setErr(""); };
  const submit = async () => {
    const problem = evidenceProblem(evidence);
    if (problem) return setErr(problem);
    setErr("");
    const ok = await act(
      p.payout_id,
      () => staffCall<Resolution>(`/v1/payouts/${p.payout_id}/resolutions`, "POST", { outcome, checked_with: checked, evidence_ref: evidence.trim(), note: note.trim() }),
      () => "Proposed. A different administrator must approve it before anything changes.",
    );
    if (ok) close();
  };
  const help = OUTCOME_OPTIONS.find((o) => o.value === outcome)?.help;
  return (
    <form className="stack-8" onSubmit={(e) => { e.preventDefault(); submit(); }} onKeyDown={(e) => e.key === "Escape" && close()} aria-label="Propose a resolution">
      <fieldset style={{ border: 0, padding: 0, margin: 0 }}>
        <legend className="label">What happened?</legend>
        {OUTCOME_OPTIONS.map((o) => (
          <label key={o.value} className="small" style={{ display: "block" }}>
            <input
              type="radio"
              name={`outcome-${p.payout_id}`}
              checked={outcome === o.value}
              onChange={() => {
                setOutcome(o.value);
                if (o.value === "failed" && checked === "recipient_confirmed") setChecked("provider_portal");
              }}
            />{" "}
            {o.label}
          </label>
        ))}
      </fieldset>
      {help && <p className="caption">{help}</p>}
      <label className="field">
        <span className="label">How did you find out?</span>
        <select className="input" value={checked} onChange={(e) => setChecked(e.target.value)} aria-label="How did you find out">
          {options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select>
      </label>
      <label className="field">
        <span className="label">Evidence reference</span>
        <input
          className="input mono"
          value={evidence}
          maxLength={120}
          autoComplete="off"
          placeholder={outcome === "sent" ? "The provider's receipt number" : "A support ticket, statement or portal reference"}
          onChange={(e) => setEvidence(e.target.value)}
          aria-label="Evidence reference"
        />
      </label>
      <label className="field">
        <span className="label">Note for the approver (optional)</span>
        <input className="input" value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} aria-label="Note" />
      </label>
      {err && <p className="status status-error" role="alert"><BlockIcon size={14} />{err}</p>}
      <span style={{ display: "inline-flex", gap: 8 }}>
        <button type="submit" className="btn btn-primary btn-compact" disabled={!!busy}>{busy === p.payout_id ? "Working" : "Propose"}</button>
        <button type="button" className="btn btn-secondary btn-compact" onClick={close}>Cancel</button>
      </span>
    </form>
  );
}
