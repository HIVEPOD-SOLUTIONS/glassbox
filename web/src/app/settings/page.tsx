"use client";

// Contact settings for an applicant: choose whether the charity texts you, emails you, both, or neither.
// There are no accounts: the case code and the private access code shown with your decision open it.
import { useState } from "react";
import { NotificationSettings } from "@/components/notification-settings";
import { EvidenceUpload } from "@/components/evidence-upload";
import { ApplicantNotifySettings } from "@/components/notify-settings";

export default function SettingsPage() {
  const [caseId, setCaseId] = useState("");
  const [access, setAccess] = useState("");
  const [errors, setErrors] = useState<{ caseId?: string; access?: string }>({});
  const [open, setOpen] = useState<{ id: string; token: string } | null>(null);

  function submit() {
    const next: typeof errors = {};
    if (!/^case_[A-Za-z0-9]{6,}$/.test(caseId.trim())) next.caseId = "Use the case code from your decision, like case_01J…";
    if (!/^acc_[A-Za-z0-9_-]{16,}$/.test(access.trim())) next.access = "Use the access code you were shown with your decision, like acc_…";
    setErrors(next);
    if (!Object.keys(next).length) setOpen({ id: caseId.trim(), token: access.trim() });
  }

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Contact settings</h1>
        <p className="support">Choose how we reach you about your application: by text, by email, by both, or not at all.</p>
      </div>

      {!open ? (
        <div className="panel stack-16">
          <label className="field">
            <span className="label">Case code</span>
            <input className="input" value={caseId} onChange={(e) => setCaseId(e.target.value)} autoComplete="off" aria-invalid={!!errors.caseId} placeholder="case_…" />
            {errors.caseId && <span className="status status-error field-error">{errors.caseId}</span>}
          </label>
          <label className="field">
            <span className="label">Access code (private)</span>
            <input className="input" type="password" value={access} onChange={(e) => setAccess(e.target.value)} autoComplete="off" aria-invalid={!!errors.access} placeholder="acc_…" />
            {errors.access && <span className="status status-error field-error">{errors.access}</span>}
          </label>
          <button className="btn btn-primary btn-block" onClick={submit}>
            Open my settings
          </button>
        </div>
      ) : (
        <div className="panel stack-16">
          <NotificationSettings caseId={open.id} token={open.token} />
          <ApplicantNotifySettings caseId={open.id} token={open.token} />
          <EvidenceUpload caseId={open.id} token={open.token} />
          <button className="text-action" onClick={() => { setOpen(null); setAccess(""); }}>
            Close
          </button>
        </div>
      )}
    </main>
  );
}
