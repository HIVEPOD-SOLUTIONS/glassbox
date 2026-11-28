"use client";

// Treasury controls: the on-chain treasury's settings, and requests to change them. A request that loosens anything waits here for a
// different administrator to approve it; the API then signs and sends it, and the contract's own waiting periods apply on chain.
// Everything is attributed to the signed-in staff member. See docs/treasury-controls.md.
import { useCallback, useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { StaffGate } from "@/components/staff-gate";
import { staffCall, type StaffMember } from "@/lib/staff";
import { formatTs } from "@/lib/format";
import { buildParams, emptyValues, formatDuration, formatMec, groupDigits, pendingChanges, STATUS_LABEL, type FormValues } from "@/lib/treasury";
import type { TreasuryActionDef, TreasuryActionRow, TreasuryChainStatus } from "@/lib/treasury-types";

export default function TreasuryControlsPage() {
  return <StaffGate>{(staff, signOut) => <Controls staff={staff} signOut={signOut} />}</StaffGate>;
}

const badgeFor = (s: string) => (s === "executed" ? "badge-ok" : s === "pending" || s === "executing" || s === "unconfirmed" ? "badge-warn" : s === "failed" ? "badge-bad" : "");

function Controls({ staff, signOut }: { staff: StaffMember; signOut: () => void }) {
  const isAdmin = staff.role === "admin";
  const [status, setStatus] = useState<TreasuryChainStatus | null>(null);
  const [catalog, setCatalog] = useState<TreasuryActionDef[]>([]);
  const [rows, setRows] = useState<TreasuryActionRow[]>([]);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");

  const reload = useCallback(async () => {
    const [s, c, r] = await Promise.all([
      staffCall<TreasuryChainStatus>("/v1/treasury/chain").catch((e: Error) => {
        setError(e.message);
        return null;
      }),
      staffCall<TreasuryActionDef[]>("/v1/treasury/catalog").catch(() => []),
      staffCall<TreasuryActionRow[]>("/v1/treasury/actions").catch(() => []),
    ]);
    setStatus(s);
    setCatalog(c);
    setRows(r);
  }, []);
  useEffect(() => {
    reload();
  }, [reload]);

  /** Runs one call, shows what became of it, refreshes, and says whether the call itself succeeded. */
  async function act(label: string, fn: () => Promise<TreasuryActionRow>): Promise<boolean> {
    setBusy(label);
    setError("");
    setNotice("");
    let ok = true;
    try {
      const row = await fn();
      setNotice(`${row.label}: ${STATUS_LABEL[row.status] ?? row.status}${row.error ? `. ${row.error}` : ""}`);
    } catch (e) {
      setError((e as Error).message);
      ok = false;
    }
    setBusy("");
    await reload();
    return ok;
  }

  return (
    <main className="col-wide stack-24">
      <div className="stack-8">
        <p className="small"><Link href="/charity" className="text-action">Back to the dashboard</Link></p>
        <h1 className="page-heading">Treasury controls</h1>
        <p className="support">
          These settings live on the treasury contract. A change that loosens anything needs a second administrator to approve it, and then
          waits out the treasury&apos;s own delay on chain, where it can still be cancelled.
        </p>
      </div>
      <p className="small" style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap" }}>
        Signed in as <strong>{staff.display_name}</strong> ({staff.role.replace("_", " ")}).
        <button className="text-action" onClick={signOut}>Sign out</button>
      </p>
      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}
      {notice && (
        <p className="status status-ok" role="status">
          <CheckIcon size={14} />
          {notice}
        </p>
      )}

      <StatusPanel status={status} />

      {status?.configured && isAdmin && status.can_sign && status.controls_enabled && (
        <RequestForm catalog={catalog} busy={busy} onSubmit={(action, params, note) => act("request", () => staffCall<TreasuryActionRow>("/v1/treasury/actions", "POST", { action, params, note }))} />
      )}
      {!isAdmin && (
        <p className="notice">
          <InfoIcon />
          <span>Only administrators can request or approve changes. You can see the treasury and every request.</span>
        </p>
      )}

      <section className="panel" aria-labelledby="requests">
        <div className="panel-head">
          <h2 id="requests" className="section-heading">Requests</h2>
          <span className="caption num">{rows.length}</span>
        </div>
        {rows.length === 0 ? (
          <p className="small">No one has asked to change the treasury yet.</p>
        ) : (
          <ul className="rows">
            {rows.map((r) => {
              const mine = r.requested_by.id === staff.id;
              const needSecond = status?.configured ? status.require_second_approver : true;
              const canApprove = isAdmin && r.status === "pending" && (!mine || !needSecond);
              return (
                <li key={r.id} className="row" data-testid={`request-${r.action}`}>
                  <div className="row-main">
                    <p className="row-title">{r.label || r.action} <span className={`badge ${badgeFor(r.status)}`}>{STATUS_LABEL[r.status] ?? r.status}</span></p>
                    <p className="small">
                      Requested by {r.requested_by.name}, {formatTs(r.requested_at)}
                      {r.decided_by ? `. ${r.status === "rejected" ? "Declined" : "Approved"} by ${r.decided_by.name}${r.decided_at ? `, ${formatTs(r.decided_at)}` : ""}` : ""}
                    </p>
                    {r.note && <p className="small">Note: {r.note}</p>}
                    <pre className="code" style={{ marginTop: 8 }}>{typeof r.msg === "string" ? r.msg : JSON.stringify(r.msg)}</pre>
                    {r.tx_hash && <p className="caption mono" style={{ wordBreak: "break-all" }}>Transaction {r.tx_hash}</p>}
                    {r.error && <p className="status status-error"><BlockIcon size={14} />{r.error}</p>}
                  </div>
                  {r.status === "pending" && isAdmin && (
                    <div style={{ display: "flex", flexDirection: "column", gap: 8, alignItems: "flex-end" }}>
                      <span style={{ display: "flex", gap: 8 }}>
                        <button className="btn btn-primary btn-compact" disabled={!canApprove || !!busy} onClick={() => act(r.id, () => staffCall<TreasuryActionRow>(`/v1/treasury/actions/${r.id}/approve`, "POST"))}>
                          {busy === r.id ? "Sending" : "Approve and send"}
                        </button>
                        <button className="btn btn-secondary btn-compact" disabled={!!busy} onClick={() => act(r.id, () => staffCall<TreasuryActionRow>(`/v1/treasury/actions/${r.id}/reject`, "POST"))}>
                          {mine ? "Withdraw" : "Decline"}
                        </button>
                      </span>
                      {mine && needSecond && <span className="caption">Another administrator must approve this.</span>}
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </section>
    </main>
  );
}

function StatusPanel({ status }: { status: TreasuryChainStatus | null }) {
  if (!status) return <section className="panel"><p className="small">Reading the treasury</p></section>;
  if (!status.configured) {
    return (
      <section className="panel">
        <h2 className="section-heading">Not connected to a chain</h2>
        <p className="small">This server has no treasury contract (ME_TREASURY_CONTRACT), so there is nothing to control. Payouts are on a simulated rail.</p>
      </section>
    );
  }
  const c = status.config;
  const pending = pendingChanges(c);
  return (
    <>
      <section className="panel" aria-labelledby="onchain">
        <div className="panel-head">
          <h2 id="onchain" className="section-heading">On chain now</h2>
          <span className={`badge ${c.paused ? "badge-bad" : "badge-ok"}`}>{c.paused ? "Payouts paused" : "Paying"}</span>
        </div>
        <p className="caption mono" style={{ wordBreak: "break-all" }}>{status.contract}</p>
        {!status.controls_enabled && (
          <p className="notice">
            <InfoIcon />
            <span>This treasury was deployed without admin controls, so none of the settings below can be changed. Redeploy it with an administrator set (docs/me-testnet.md).</span>
          </p>
        )}
        {status.controls_enabled && !status.can_sign && (
          <p className="notice">
            <InfoIcon />
            <span>This server has no treasury admin key, so it can show the treasury but not change it.</span>
          </p>
        )}
        {status.controls_enabled && status.can_sign && status.signer_is_admin === false && (
          <p className="status status-error"><BlockIcon size={14} />This server&apos;s chain key is not the treasury&apos;s administrator, so changes will be refused.</p>
        )}
        <dl style={{ marginTop: 12, marginBottom: 0 }}>
          <Row k="Balance" v={status.balance ? `${groupDigits(status.balance.amount)} ${status.balance.denom} (${formatMec(status.balance.amount)})` : "unknown"} />
          <Row k="Payout rate" v={`${groupDigits(c.units_per_cent)} ${c.denom} per US cent`} />
          <Row k="Global cap" v={c.global_cap_cents ? `${groupDigits(String(c.global_cap_cents))} cents per ${formatDuration(c.global_window_secs)}` : "none"} />
          <Row k="Delay for settings" v={formatDuration(c.delay_secs)} />
          <Row k="Delay for sweeps and reserve" v={formatDuration(c.sweep_delay_secs)} />
          <Row k="Reserve address" v={c.reserve ?? "none"} mono />
          <Row k="ME ID" v={c.require_me_id ? `required, KYC level ${c.min_kyc} or more` : "not required"} />
          <Row k="Administrator" v={c.admin ?? "none"} mono />
          <Row k="Can pause" v={c.pausers.length ? c.pausers.join(", ") : "only the administrator"} mono />
        </dl>
      </section>
      {pending.length > 0 && (
        <section className="panel" aria-labelledby="pending">
          <h2 id="pending" className="section-heading">Waiting on chain</h2>
          <p className="small">Proposed on chain and not yet in force. Apply each after its delay, or cancel it.</p>
          <ul className="rows">
            {pending.map((p) => (
              <li key={p.label} className="row"><div className="row-main"><p className="row-title">{p.label}</p><p className="caption mono" style={{ wordBreak: "break-all" }}>{p.detail}</p></div></li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
}

function Row({ k, v, mono }: { k: string; v: string; mono?: boolean }) {
  return (
    <div className="row" style={{ justifyContent: "space-between", gap: 16 }}>
      <dt className="small">{k}</dt>
      <dd className={mono ? "mono" : undefined} style={{ margin: 0, textAlign: "right", wordBreak: "break-all", fontSize: mono ? 12 : undefined }}>{v}</dd>
    </div>
  );
}

function RequestForm({ catalog, busy, onSubmit }: { catalog: TreasuryActionDef[]; busy: string; onSubmit: (action: string, params: Record<string, unknown>, note: string) => Promise<boolean> }) {
  const [name, setName] = useState("");
  const [values, setValues] = useState<FormValues>({});
  const [note, setNote] = useState("");
  const [err, setErr] = useState("");
  const def = useMemo(() => catalog.find((a) => a.name === name), [catalog, name]);

  useEffect(() => {
    setValues(def ? emptyValues(def.params) : {});
    setErr("");
  }, [def]);

  async function submit() {
    if (!def) return;
    const { params, error } = buildParams(def, values);
    if (error) return setErr(error);
    setErr("");
    if (await onSubmit(def.name, params, note.trim())) {
      setValues(emptyValues(def.params));
      setNote("");
    }
  }

  return (
    <section className="panel stack-16" aria-labelledby="request">
      <h2 id="request" className="section-heading">Make a request</h2>
      <label className="field">
        <span className="label">What to change</span>
        <select className="input" value={name} onChange={(e) => setName(e.target.value)} aria-label="What to change">
          <option value="">Choose an action</option>
          <optgroup label="Safety: goes out at once">
            {catalog.filter((a) => a.immediate).map((a) => <option key={a.name} value={a.name}>{a.label}</option>)}
          </optgroup>
          <optgroup label="Needs a second administrator">
            {catalog.filter((a) => !a.immediate).map((a) => <option key={a.name} value={a.name}>{a.label}</option>)}
          </optgroup>
        </select>
      </label>
      {def && (
        <>
          <p className="small">{def.description}</p>
          <p className="caption">{def.immediate ? "Sent as soon as you submit." : "Waits here for a different administrator to approve it."} {def.timing}</p>
          {def.params.map((p) => (
            <label key={p.name} className="field">
              <span className="label">{p.label}</span>
              {p.kind === "bool" ? (
                <input type="checkbox" checked={values[p.name] === true} onChange={(e) => setValues({ ...values, [p.name]: e.target.checked })} aria-label={p.label} />
              ) : p.kind === "addresses" ? (
                <textarea className="input mono" rows={2} value={String(values[p.name] ?? "")} onChange={(e) => setValues({ ...values, [p.name]: e.target.value })} aria-label={p.label} autoCapitalize="off" spellCheck={false} />
              ) : (
                <input className={`input ${p.kind === "address" || p.kind === "pubkey" ? "mono" : ""}`} inputMode={p.kind === "uint" ? "numeric" : undefined} value={String(values[p.name] ?? "")} onChange={(e) => setValues({ ...values, [p.name]: e.target.value })} aria-label={p.label} autoCapitalize="off" autoComplete="off" spellCheck={false} />
              )}
              {p.help && <span className="caption">{p.help}</span>}
            </label>
          ))}
          <label className="field">
            <span className="label">Note for the other administrator (optional)</span>
            <input className="input" value={note} maxLength={500} onChange={(e) => setNote(e.target.value)} aria-label="Note" />
          </label>
          {err && <p className="status status-error" role="alert"><BlockIcon size={14} />{err}</p>}
          <button className="btn btn-primary" disabled={!!busy} onClick={submit}>{busy === "request" ? "Working" : def.immediate ? "Send now" : "Request approval"}</button>
        </>
      )}
    </section>
  );
}
