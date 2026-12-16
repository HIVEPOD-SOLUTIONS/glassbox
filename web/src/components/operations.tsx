"use client";

// Day-to-day operations for staff: help one applicant (contact details, lost access code), see the money
// (payouts and donations) and see what the operator has switched on. The API enforces every rule; the page only
// hides what a role cannot do. Nothing here shows a full phone number or email address.
import { useCallback, useEffect, useState } from "react";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { ConfirmButton } from "@/components/inline-actions";
import { staffCall, type StaffMember } from "@/lib/staff";
import { getPrograms, type Program } from "@/lib/api";
import { formatTs, formatUsd } from "@/lib/format";

type Contact = { sms: boolean; email: boolean; has_phone: boolean; has_email: boolean; phone_hint?: string; email_hint?: string };
type Payout = { id: string; case_id: string; amount: number; rail: string; status: string; failure_reason: string; tx_ref: string; created_at: string };
type Donation = { id: string; program: string; amount: number; currency: string; chain_tx: string };
type Settings = { sms_enabled: boolean; email_enabled: boolean; max_messages_per_case_per_day: number; donation_mode: string; staff_auth: string };

const CASE = /^case_[A-Za-z0-9]{6,}$/;
const PHONE = /^\+[1-9][0-9]{7,14}$/;
const EMAIL = /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/;

function Err({ text }: { text: string }) {
  return text ? (
    <p className="status status-error" role="alert">
      <BlockIcon size={14} />
      {text}
    </p>
  ) : null;
}

/** Look up one case by its code, then change how the applicant is contacted or give them a new access code. */
export function CaseSupportPanel({ staff }: { staff: StaffMember }) {
  const admin = staff.role === "admin";
  const [caseId, setCaseId] = useState("");
  const [open, setOpen] = useState("");
  const [c, setC] = useState<Contact | null>(null);
  const [phone, setPhone] = useState("");
  const [email, setEmail] = useState("");
  const [error, setError] = useState("");
  const [note, setNote] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);

  async function act<T>(path: string, body: unknown, done: (r: T) => void) {
    setBusy(true);
    setError("");
    setNote("");
    try {
      done(await staffCall<T>(path, "POST", body));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  const apply = (id: string, body: Record<string, unknown>, what: string) =>
    act<Contact>(`/v1/cases/${id}/contact`, body, (r) => {
      setC(r);
      setNote(what);
      setPhone("");
      setEmail("");
    });

  return (
    <section className="panel stack-16" aria-labelledby="support">
      <div className="panel-head">
        <h2 id="support" className="section-heading">Help an applicant</h2>
      </div>
      <p className="caption">Change how an applicant is contacted, or give them a new access code if they lost theirs. Each change is recorded with your name.</p>
      <Err text={error} />
      <label className="field">
        <span className="label">Case code</span>
        <input className="input mono" value={caseId} onChange={(e) => setCaseId(e.target.value)} placeholder="case_…" autoComplete="off" />
      </label>
      <div className="actions">
        <button
          className="btn btn-secondary btn-compact"
          disabled={busy}
          onClick={() => {
            const id = caseId.trim();
            if (!CASE.test(id)) return setError("Use the case code, like case_01J…");
            setOpen("");
            setC(null);
            setCode("");
            setNote("");
            setError("");
            setBusy(true);
            staffCall<Contact>(`/v1/cases/${id}/contact`)
              .then((r) => (setC(r), setOpen(id)), (e: Error) => setError(e.message))
              .finally(() => setBusy(false));
          }}
        >
          Open case
        </button>
      </div>

      {open && (
        <div className="stack-16">
          <p className="label">Case {open}</p>
          {c && (
            <p className="caption">
              {c.has_phone ? `Phone ${c.phone_hint}, texts ${c.sms ? "on" : "off"}.` : "No phone number."}{" "}
              {c.has_email ? `Email ${c.email_hint}, email ${c.email ? "on" : "off"}.` : "No email address."}
            </p>
          )}
          <div className="segments" role="group" aria-label="Contact channels">
            <button className="segment" aria-pressed={c?.sms ?? false} disabled={busy} onClick={() => apply(open, { sms: !(c?.sms ?? false) }, "Texts changed.")}>
              Text message
            </button>
            <button className="segment" aria-pressed={c?.email ?? false} disabled={busy} onClick={() => apply(open, { email: !(c?.email ?? false) }, "Email changed.")}>
              Email
            </button>
          </div>
          <label className="field">
            <span className="label">Email address</span>
            <input className="input" type="email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="name@example.org" />
          </label>
          <div className="actions">
            <button
              className="btn btn-secondary btn-compact"
              disabled={busy || email.trim() === ""}
              onClick={() => (EMAIL.test(email.trim()) ? apply(open, { email_address: email.trim() }, "Email address saved.") : setError("That does not look like an email address."))}
            >
              Save email address
            </button>
            <ConfirmButton label="Remove email" question="Remove this applicant's email address?" confirmLabel="Yes, remove" onConfirm={() => apply(open, { email_address: "" }, "Email address removed.")} />
          </div>
          {admin ? (
            <>
              <label className="field">
                <span className="label">New phone number</span>
                <input className="input" inputMode="tel" value={phone} onChange={(e) => setPhone(e.target.value)} placeholder="+254700000000" />
                <span className="caption">Payouts to mobile money go to this number. Only administrators can change it.</span>
              </label>
              <div className="actions">
                <ConfirmButton
                  label="Change phone number"
                  question={PHONE.test(phone.trim()) ? "Change this applicant's phone number? Mobile-money payouts will go to the new number." : "Enter a phone number in international form first."}
                  confirmLabel="Yes, change"
                  onConfirm={() => (PHONE.test(phone.trim()) ? apply(open, { phone: phone.trim() }, "Phone number changed.") : setError("Use international form, like +254700000000."))}
                />
              </div>
            </>
          ) : (
            <p className="notice">
              <InfoIcon />
              <span>Only an administrator can change a phone number.</span>
            </p>
          )}
          <div className="stack-8">
            <ConfirmButton
              label="Give a new access code"
              question="Make a new access code? The old one stops working straight away."
              confirmLabel="Yes, make one"
              onConfirm={() => act<{ access_token: string }>(`/v1/cases/${open}/access-code`, {}, (r) => setCode(r.access_token))}
            />
            {code && (
              <div className="stack-8" role="status" aria-live="polite">
                <p className="status status-ok">
                  <CheckIcon />
                  New access code. It is shown only now: give it to the applicant privately.
                </p>
                <input className="input mono" readOnly value={code} onFocus={(e) => e.currentTarget.select()} aria-label="New access code" />
              </div>
            )}
          </div>
          {note && (
            <p className="status status-ok" role="status">
              <CheckIcon size={14} />
              {note}
            </p>
          )}
        </div>
      )}
    </section>
  );
}

/** Where the money stands: recent payouts (with why one failed) and recent donations. */
export function MoneyPanel() {
  const [payouts, setPayouts] = useState<Payout[] | null>(null);
  const [donations, setDonations] = useState<Donation[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    staffCall<Payout[]>("/v1/payouts").then(setPayouts, (e: Error) => (setError(e.message), setPayouts([])));
    staffCall<Donation[]>("/v1/donations").then(setDonations, (e: Error) => (setError(e.message), setDonations([])));
  }, []);
  const failed = (payouts ?? []).filter((p) => p.status === "failed").length;
  return (
    <section className="panel stack-16" aria-labelledby="money">
      <div className="panel-head">
        <h2 id="money" className="section-heading">Payouts and donations</h2>
        <span className="caption num">{failed} failed</span>
      </div>
      <Err text={error} />
      <h3 className="label">Payouts</h3>
      {payouts === null ? (
        <div className="skeleton" style={{ width: "60%" }} />
      ) : payouts.length === 0 ? (
        <p className="small">No payouts yet.</p>
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr><th scope="col">Case</th><th scope="col">Amount</th><th scope="col">Rail</th><th scope="col">Status</th><th scope="col">When</th></tr>
            </thead>
            <tbody>
              {payouts.map((p) => (
                <tr key={p.id}>
                  <td className="mono">{p.case_id}</td>
                  <td>{formatUsd(p.amount)}</td>
                  <td>{p.rail}</td>
                  <td>
                    {p.status}
                    {p.status === "failed" && p.failure_reason ? <span className="caption"> ({p.failure_reason})</span> : null}
                  </td>
                  <td>{formatTs(p.created_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="caption">A payout stuck without an answer from the payment provider is settled in &ldquo;Stuck payouts&rdquo; above, by two people.</p>
      <h3 className="label">Donations</h3>
      {donations === null ? (
        <div className="skeleton" style={{ width: "60%" }} />
      ) : donations.length === 0 ? (
        <p className="small">No donations yet.</p>
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr><th scope="col">Programme</th><th scope="col">Amount</th><th scope="col">Chain record</th></tr>
            </thead>
            <tbody>
              {donations.map((d) => (
                <tr key={d.id}>
                  <td>{d.program}</td>
                  <td>{d.currency === "USD" ? formatUsd(d.amount) : `${d.amount} ${d.currency}`}</td>
                  <td className="mono">{d.chain_tx ? `${d.chain_tx.slice(0, 12)}…` : "not on chain yet"}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** What the operator has switched on for everyone. Read-only: these are set on the server (SMS_ENABLED, EMAIL_ENABLED). */
export function SettingsPanel({ staff }: { staff: StaffMember }) {
  const [s, setS] = useState<Settings | null>(null);
  const [error, setError] = useState("");
  const load = useCallback(() => staffCall<Settings>("/v1/settings").then(setS, (e: Error) => setError(e.message)), []);
  useEffect(() => {
    if (staff.role === "admin") void load();
  }, [staff.role, load]);
  if (staff.role !== "admin") return null;
  return (
    <section className="panel stack-16" aria-labelledby="settings">
      <div className="panel-head">
        <h2 id="settings" className="section-heading">System settings</h2>
      </div>
      <Err text={error} />
      {s && (
        <ul className="rows" aria-label="System settings">
          <li className="row"><div className="row-main"><p className="row-title">Text messages</p><p className="caption">{s.sms_enabled ? "On for applicants who chose them." : "Off for everyone."}</p></div></li>
          <li className="row"><div className="row-main"><p className="row-title">Email</p><p className="caption">{s.email_enabled ? "On for applicants who chose it." : "Off for everyone."}</p></div></li>
          <li className="row"><div className="row-main"><p className="row-title">Messages per case per day</p><p className="caption">{s.max_messages_per_case_per_day}</p></div></li>
          <li className="row"><div className="row-main"><p className="row-title">Staff sign-in</p><p className="caption">{s.staff_auth}</p></div></li>
        </ul>
      )}
      <p className="caption">These are set on the server (<span className="mono">SMS_ENABLED</span>, <span className="mono">EMAIL_ENABLED</span>, <span className="mono">SMS_MAX_PER_CASE_PER_DAY</span> in <span className="mono">.env.vm</span>), then the services are restarted. An applicant&rsquo;s own choice still applies on top.</p>
    </section>
  );
}

/** Admin: which programmes let a donor use an email code, not a passkey, to sign up and approve a payment. Off unless switched on here. */
export function DonorEmailSettings({ staff }: { staff: StaffMember }) {
  const [programs, setPrograms] = useState<Program[] | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState("");
  const load = useCallback(() => getPrograms().then((p) => setPrograms(p ?? [])), []);
  useEffect(() => {
    if (staff.role === "admin") void load();
  }, [staff.role, load]);
  if (staff.role !== "admin" || !programs?.length) return null;

  async function set(id: string, on: boolean) {
    setError("");
    setBusy(id);
    try {
      await staffCall(`/v1/programs/${encodeURIComponent(id)}/donor-settings`, "POST", { email_otp: on });
      await load();
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy("");
  }

  return (
    <section className="panel stack-16" aria-labelledby="donor-email">
      <div className="panel-head">
        <h2 id="donor-email" className="section-heading">Donor email codes</h2>
      </div>
      <p className="caption">
        A donor normally approves a payment with their passkey. Switch a programme on to let an account with no passkey sign up and approve payments to it with a code sent to their email. A code in an inbox is a weaker proof than a passkey, so it is your call, programme by programme.
      </p>
      <Err text={error} />
      <ul className="rows" aria-label="Programmes and donor email codes">
        {programs.map((p) => (
          <li key={p.id} className="row" style={{ flexWrap: "wrap" }}>
            <div className="row-main">
              <p className="row-title">{p.id}</p>
              <p className="caption">{p.donor_email_otp ? "Accepts email codes." : "Passkey only."}</p>
            </div>
            <button className="btn btn-secondary btn-compact" type="button" disabled={busy === p.id} onClick={() => set(p.id, !p.donor_email_otp)}>
              {p.donor_email_otp ? "Turn off" : "Turn on"}
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}
