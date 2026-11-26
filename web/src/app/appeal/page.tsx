"use client";

// Recipient appeal: challenge a decision and have a named person review it.
// The appeal and its outcome are logged publicly but anonymously.
import { useEffect, useState } from "react";
import Link from "next/link";
import type { LogEntry } from "@/lib/demo-data";
import { recentEntries, send } from "@/lib/api";
import { formatTs } from "@/lib/format";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { LogAudit } from "@/components/log-audit";

export default function AppealPage() {
  const [caseId, setCaseId] = useState("");
  const [access, setAccess] = useState("");
  const [reason, setReason] = useState("");
  const [errors, setErrors] = useState<{ caseId?: string; reason?: string; access?: string }>({});
  const [sent, setSent] = useState<{ id: string; index: number } | null>(null);
  const [busy, setBusy] = useState(false);
  const [apiError, setApiError] = useState("");
  const [recent, setRecent] = useState<LogEntry[]>([]);
  useEffect(() => {
    Promise.all([recentEntries(50, "appeal.opened"), recentEntries(50, "appeal.resolved")]).then(([o, r]) =>
      setRecent([...(o?.entries ?? []), ...(r?.entries ?? [])].sort((a, b) => b.index - a.index).slice(0, 8)),
    );
  }, []);

  async function submit() {
    const next: typeof errors = {};
    if (!/^case_[A-Za-z0-9]{6,}$/.test(caseId.trim())) next.caseId = "Use the case code from your decision, like case_01J…";
    if (!/^acc_[A-Za-z0-9_-]{16,}$/.test(access.trim())) next.access = "Use the access code you were shown with your decision, like acc_…";
    if (reason.trim().length < 10) next.reason = "Tell us in a sentence or two what is wrong";
    setErrors(next);
    if (Object.keys(next).length) return;
    setBusy(true);
    setApiError("");
    try {
      const r = await send<{ id: string; log_index: number }>(`/v1/applications/${caseId.trim()}/appeal`, { reason: reason.trim() }, { "X-Access-Token": access.trim() });
      setSent({ id: r.id, index: r.log_index });
    } catch (e) {
      setApiError((e as Error).message);
    }
    setBusy(false);
  }

  if (sent) {
    return (
      <main className="col stack-16 fade-in" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Appeal received</h1>
        <div className="panel stack-8">
          <p className="status status-ok">
            <CheckIcon />
            Reference {sent.id}
          </p>
          <p className="small">
            A named staff member who did not make the original decision will review it. Only the reference and the outcome appear on the public log, never your
            name or what you wrote.
          </p>
        </div>
        <p className="notice">
          <InfoIcon />
          <span>
            Your appeal is record #{sent.index} on the public log.{" "}
            <Link href={`/explorer/${sent.index}`} className="text-action">View it</Link>
          </span>
        </p>
        <Link href="/" className="btn btn-secondary btn-block">
          Done
        </Link>
      </main>
    );
  }

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Appeal a decision</h1>
        <p className="support">If a fact was read wrongly or you think the rule was misapplied, ask a person to look again.</p>
      </div>

      <div className="panel stack-16">
        <label className="field">
          <span className="label">Case code</span>
          <input
            className="input"
            value={caseId}
            onChange={(e) => setCaseId(e.target.value)}
            aria-invalid={!!errors.caseId}
            placeholder="case_01J…"
            autoCapitalize="off"
          />
          {errors.caseId && (
            <span className="status status-error field-error">
              <BlockIcon size={14} />
              {errors.caseId}
            </span>
          )}
        </label>
        <label className="field">
          <span className="label">Access code</span>
          <input className="input mono" type="password" value={access} onChange={(e) => setAccess(e.target.value)} aria-invalid={!!errors.access} placeholder="acc_…" autoCapitalize="off" />
          {errors.access && (
            <span className="status status-error field-error">
              <BlockIcon size={14} />
              {errors.access}
            </span>
          )}
        </label>
        <label className="field">
          <span className="label">What is wrong?</span>
          <textarea className="textarea" value={reason} onChange={(e) => setReason(e.target.value)} aria-invalid={!!errors.reason} />
          {errors.reason && (
            <span className="status status-error field-error">
              <BlockIcon size={14} />
              {errors.reason}
            </span>
          )}
        </label>
      </div>
      {apiError && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {apiError}
        </p>
      )}
      <button className="btn btn-primary btn-block" onClick={submit} disabled={busy} aria-busy={busy}>
        {busy ? "Sending" : "Send appeal"}
      </button>

      <section className="panel" aria-labelledby="outcomes">
        <div className="panel-head">
          <h2 id="outcomes" className="section-heading">
            Recent appeals
          </h2>
          <span className="caption num">from the public log</span>
        </div>
        {recent.length === 0 ? (
          <p className="small">No appeals have been logged yet.</p>
        ) : (
          <ul className="rows">
            {recent.map((e) => (
              <li key={e.index} className="row">
                <div className="row-main">
                  <p className="row-title mono">{String(e.record.body.appeal_id ?? e.record.subject)}</p>
                  <p className="caption">
                    {formatTs(e.record.ts)} / record #{e.index}
                  </p>
                </div>
                <span className="tag">{e.record.type === "appeal.opened" ? "Opened" : String(e.record.body.outcome ?? "Resolved")}</span>
              </li>
            ))}
          </ul>
        )}
        {recent.length > 0 && <LogAudit shown={recent.map((e) => ({ index: e.index, leaf_hash: e.leaf_hash }))} />}
      </section>
    </main>
  );
}
