"use client";

// Recipient appeal: challenge a decision and have a named person review it.
// The appeal and its outcome are logged publicly but anonymously. Not connected to the API yet.
import { useState } from "react";
import Link from "next/link";
import { APPEALS, APPEAL_STATS } from "@/lib/demo-data";
import { formatTs } from "@/lib/format";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";

export default function AppealPage() {
  const [caseId, setCaseId] = useState("");
  const [reason, setReason] = useState("");
  const [errors, setErrors] = useState<{ caseId?: string; reason?: string }>({});
  const [sent, setSent] = useState<string | null>(null);

  function submit() {
    const next: typeof errors = {};
    if (!/^case_[A-Za-z0-9]{6,}$/.test(caseId.trim())) next.caseId = "Use the case code from your decision, like case_01J…";
    if (reason.trim().length < 10) next.reason = "Tell us in a sentence or two what is wrong";
    setErrors(next);
    if (Object.keys(next).length) return;
    setSent(`apl_${Date.now().toString(36).toUpperCase()}`);
  }

  if (sent) {
    return (
      <main className="col stack-16 fade-in" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Appeal received</h1>
        <div className="panel stack-8">
          <p className="status status-ok">
            <CheckIcon />
            Reference {sent}
          </p>
          <p className="small">
            A named staff member who did not make the original decision will review it. Typical time is{" "}
            {APPEAL_STATS.medianDays} days. Only the reference and the outcome appear on the public log, never your
            name or what you wrote.
          </p>
        </div>
        <p className="notice">
          <InfoIcon />
          <span>Sample only. Nothing was sent.</span>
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
      <button className="btn btn-primary btn-block" onClick={submit}>
        Send appeal
      </button>

      <section className="panel" aria-labelledby="outcomes">
        <div className="panel-head">
          <h2 id="outcomes" className="section-heading">
            Recent appeals
          </h2>
          <span className="caption num">{APPEAL_STATS.opened} opened</span>
        </div>
        <ul className="rows">
          {APPEALS.map((a) => (
            <li key={a.id} className="row">
              <div className="row-main">
                <p className="row-title mono">{a.id}</p>
                <p className="caption">
                  {formatTs(a.ts)} / {a.reviewer}
                </p>
              </div>
              <span className="tag">{a.status}</span>
            </li>
          ))}
        </ul>
      </section>
    </main>
  );
}
