"use client";

// Charity dashboard: treasury, review queue, cases, appeals, rules, agent permissions, blocked actions.
// Everything here reads and writes the real API as the signed-in staff member.
import { Fragment, useCallback, useEffect, useState } from "react";
import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { RecordRow } from "@/components/record-row";
import { StaffGate } from "@/components/staff-gate";
import { NotifySettings } from "@/components/notify-settings";
import { staffTransport } from "@/lib/notify";
import { PasskeysPanel } from "@/components/passkeys-panel";
import { AwardControl, ConfirmButton } from "@/components/inline-actions";
import { ChainCheckButton } from "@/components/chain-check";
import { CaseEvidence } from "@/components/case-evidence";
import { CaseActivityButton } from "@/components/case-activity";
import { StuckPayoutsPanel } from "@/components/payout-resolution";
import { CaseSupportPanel, DonorEmailSettings, MoneyPanel, SettingsPanel } from "@/components/operations";
import { BlockIcon, CheckIcon } from "@/components/icons";
import type { LogEntry } from "@/lib/demo-data";
import { getRules, getTreasury, recentEntries, type PublishedRule, type Treasury } from "@/lib/api";
import { staffCall, type StaffMember } from "@/lib/staff";
import { formatTs, formatUsd } from "@/lib/format";
import { walletLabel } from "@/lib/me";
import { LogAudit } from "@/components/log-audit";
import { StaffAudit } from "@/components/staff-audit";

import type { Appeal, CaseRow, QueueItem } from "@/lib/staff-types";
type Delegation = {
  id: string;
  agent_did: string;
  caps: { tools: string[]; per_tx_cents?: number; per_period_cents?: number; period_secs?: number };
  expires_at: string;
  revoked_at: string | null;
  spent_in_period_usd: number;
};

// One transport for the page, so the settings do not reload on every render.
const staffNotify = staffTransport();

export default function CharityPage() {
  return <StaffGate>{(staff, signOut) => <Dashboard staff={staff} signOut={signOut} />}</StaffGate>;
}

const can = (s: StaffMember, ...roles: string[]) => roles.includes(s.role);

function Dashboard({ staff, signOut }: { staff: StaffMember; signOut: () => void }) {
  const [treasury, setTreasury] = useState<Treasury | null>(null);
  const [rule, setRule] = useState<PublishedRule | null>(null);
  const [queue, setQueue] = useState<QueueItem[]>([]);
  const [cases, setCases] = useState<CaseRow[]>([]);
  const [proofOpen, setProofOpen] = useState<string | null>(null);
  const [appeals, setAppeals] = useState<Appeal[]>([]);
  const [delegations, setDelegations] = useState<Delegation[]>([]);
  const [blocks, setBlocks] = useState<LogEntry[]>([]);
  const [error, setError] = useState("");

  const reload = useCallback(async () => {
    const reviewer = can(staff, "reviewer", "program_lead", "admin");
    const [t, rs, c, d, b, q, a] = await Promise.all([
      getTreasury(),
      getRules(),
      staffCall<CaseRow[]>("/v1/cases").catch(() => []),
      staffCall<Delegation[]>("/v1/delegations").catch(() => []),
      recentEntries(50, "gateway.block"),
      reviewer ? staffCall<QueueItem[]>("/v1/review-queue").catch(() => []) : [],
      reviewer ? staffCall<Appeal[]>("/v1/appeals").catch(() => []) : [],
    ]);
    setTreasury(t);
    setRule(rs?.find((r) => r.in_effect) ?? rs?.find((r) => r.status === "published" && !r.scheduled) ?? null);
    setCases(c);
    setDelegations(d);
    setBlocks(b?.entries ?? []);
    setQueue(q);
    setAppeals(a);
  }, [staff]);
  useEffect(() => void reload(), [reload]);

  async function act(fn: () => Promise<unknown>) {
    setError("");
    try {
      await fn();
      await reload();
    } catch (e) {
      setError((e as Error).message);
    }
  }

  const decided = cases.filter((c) => c.outcome);
  const approved = decided.filter((c) => c.outcome === "approved").length;

  return (
    <main className="col-wide stack-24">
      <section className="col" style={{ padding: 0 }}>
        <HeroAmount value={treasury?.balance ?? 0} label="Balance in the records" />
        <div className="actions" style={{ marginTop: -8 }}>
          <div className="panel" style={{ padding: 16 }}>
            <p className="label">Donated</p>
            <p className="row-value" style={{ textAlign: "left", fontSize: 20 }}>{formatUsd(treasury?.donated ?? 0)}</p>
          </div>
          <div className="panel" style={{ padding: 16 }}>
            <p className="label">Paid out</p>
            <p className="row-value" style={{ textAlign: "left", fontSize: 20 }}>{formatUsd(treasury?.paid_out ?? 0)}</p>
          </div>
          {treasury?.on_chain && (
            <div className="panel" style={{ padding: 16 }}>
              <p className="label">Held on chain ({treasury.on_chain.asset})</p>
              <p className="row-value" style={{ textAlign: "left", fontSize: 20 }}>{formatUsd(treasury.on_chain.balance)}</p>
            </div>
          )}
        </div>
        {treasury?.on_chain && (
          <p className="caption" style={{ marginTop: 8 }}>
            The records count every gift, including ones made outside the chain. The treasury contract holds only what was given or paid on chain.
          </p>
        )}
      </section>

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

      <p className="small" style={{ display: "flex", gap: 16, flexWrap: "wrap" }}>
        <Link href="/charity/treasury" className="text-action">Treasury controls</Link>
        <Link href="/charity/ramp" className="text-action">Mobile money reserve</Link>
      </p>

      <div className="grid-2">
        <section className="panel" aria-labelledby="review">
          <div className="panel-head">
            <h2 id="review" className="section-heading">Needs review</h2>
            <span className="caption num">{queue.length}</span>
          </div>
          {queue.length === 0 ? (
            <p className="small">No cases are waiting for a person to review.</p>
          ) : (
            <ul className="rows">
              {queue.map((c) => (
                <li key={c.decision_id} className="row">
                  <div className="row-main">
                    <p className="row-title mono" style={{ fontSize: 13 }}>{c.case_id}</p>
                    <p className="small">{c.repeat_of ? `Applied again: this person was supported before (case ${c.repeat_of.slice(0, 14)}…)` : "Over the review threshold"}</p>
                    <p className="caption">{c.evidence ? `${c.evidence} ${c.evidence === 1 ? "document" : "documents"} attached` : "no documents attached"}</p>
                    <p className="caption">{formatTs(c.opened)}</p>
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", alignItems: "flex-end", gap: 8 }}>
                    <span className="row-value">{formatUsd(c.amount)}</span>
                    <span style={{ display: "flex", gap: 8 }}>
                      <button className="btn btn-primary btn-compact" onClick={() => act(() => staffCall(`/v1/decisions/${c.decision_id}/review`, "POST", { approve: true }))}>Approve</button>
                      <button className="btn btn-secondary btn-compact" onClick={() => act(() => staffCall(`/v1/decisions/${c.decision_id}/review`, "POST", { approve: false }))}>Decline</button>
                    </span>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="panel" aria-labelledby="rules">
          <div className="panel-head">
            <h2 id="rules" className="section-heading">Published rule</h2>
            <span className="caption">{rule ? `v${rule.version}` : ""}</span>
          </div>
          {rule ? (
            <>
              <p className="row-title">{rule.rule_id}</p>
              <p className="small" style={{ marginBottom: 12 }}>
                {rule.rule.description}. Staff review above {formatUsd(rule.rule.human_review_above_usd)}.
              </p>
              <pre className="code">{`eligible: ${rule.rule.eligible}\namount:   ${rule.rule.amount}`}</pre>
            </>
          ) : (
            <p className="small">No rule is published.</p>
          )}
          <div style={{ display: "flex", gap: 16, marginTop: 8, flexWrap: "wrap" }}>
            {can(staff, "program_lead", "admin") && <Link href="/charity/rules/new" className="text-action">Draft a new version</Link>}
            <Link href="/rules" className="text-action">Version history</Link>
          </div>
        </section>
      </div>

      <section className="panel" aria-labelledby="cases">
        <div className="panel-head">
          <h2 id="cases" className="section-heading">Cases</h2>
          <span className="caption num">{cases.length}</span>
        </div>
        {cases.length === 0 ? (
          <p className="small">No applications yet.</p>
        ) : (
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr><th>Case</th><th>Status</th><th>Decision</th><th>Identity</th><th>Wallet</th><th>Proof</th><th /></tr>
              </thead>
              <tbody>
                {cases.map((c) => (
                  <Fragment key={c.case_id}>
                  <tr>
                    <td className="mono">{c.case_id.slice(0, 14)}…</td>
                    <td>{c.status}</td>
                    <td>{c.outcome ? `${c.outcome}${c.amount ? ` ${formatUsd(c.amount)}` : ""}` : "none yet"}{c.repeat_of ? " · repeat applicant" : ""}</td>
                    <td>{c.identity_status}</td>
                    <td className={`small ${walletLabel(c).tone === "warn" ? "status-warn" : walletLabel(c).tone === "ok" ? "status-ok" : ""}`}>{walletLabel(c).text}</td>
                    <td className="small">
                      {c.evidence ? `${c.evidence} ${c.evidence === 1 ? "document" : "documents"}` : "none"}
                      {!!c.evidence && can(staff, "reviewer", "program_lead", "admin") && (
                        <>
                          {" "}
                          <button
                            className="btn btn-ghost btn-compact"
                            aria-expanded={proofOpen === c.case_id}
                            onClick={() => setProofOpen(proofOpen === c.case_id ? null : c.case_id)}
                          >
                            {proofOpen === c.case_id ? "Hide" : "View"}
                          </button>
                        </>
                      )}
                    </td>
                    <td>
                      {c.identity_status !== "verified" && c.outcome === "approved" && can(staff, "reviewer", "program_lead", "admin") && (
                        <button className="btn btn-secondary btn-compact" onClick={() => act(() => staffCall(`/v1/applications/${c.case_id}/verify-identity`, "POST"))}>
                          Verify identity
                        </button>
                      )}
                      {c.status === "paid" && c.has_wallet && <ChainCheckButton caseId={c.case_id} />}
                      {c.outcome === "approved" && <CaseActivityButton caseId={c.case_id} />}
                    </td>
                  </tr>
                  {proofOpen === c.case_id && (
                    <tr>
                      <td colSpan={7}>
                        <CaseEvidence caseId={c.case_id} />
                      </td>
                    </tr>
                  )}
                  </Fragment>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>

      <StuckPayoutsPanel staff={staff} />

      <MoneyPanel />

      <CaseSupportPanel staff={staff} />

      <section className="panel" aria-labelledby="appeals">
        <div className="panel-head">
          <h2 id="appeals" className="section-heading">Appeals</h2>
          <span className="caption num">{appeals.filter((a) => a.status === "open").length} open</span>
        </div>
        {appeals.length === 0 ? (
          <p className="small">No appeals.</p>
        ) : (
          <ul className="rows">
            {appeals.map((a) => (
              <li key={a.id} className="row" style={{ flexWrap: "wrap" }}>
                <div className="row-main">
                  <p className="row-title mono" style={{ fontSize: 13 }}>{a.case_id}</p>
                  <p className="small">&ldquo;{a.reason}&rdquo;</p>
                  <p className="caption">{formatTs(a.opened_at)} / declined for {a.decision_reason_code.replace(/_/g, " ")}</p>
                </div>
                {a.status === "open" ? (
                  <span style={{ display: "flex", gap: 8 }}>
                    <button className="btn btn-secondary btn-compact" onClick={() => act(() => staffCall(`/v1/appeals/${a.id}/resolve`, "POST", { outcome: "upheld", reason: "Decision stands" }))}>Uphold</button>
                    <AwardControl onAward={(usd) => act(() => staffCall(`/v1/appeals/${a.id}/resolve`, "POST", { outcome: "overturned", amount_usd: usd, reason: "Overturned on appeal" }))} />
                  </span>
                ) : (
                  <span className="tag">{a.outcome}</span>
                )}
              </li>
            ))}
          </ul>
        )}
      </section>

      <section className="panel" aria-labelledby="report">
        <div className="panel-head">
          <h2 id="report" className="section-heading">Report from the ledger</h2>
        </div>
        <div className="table-wrap">
          <table className="table">
            <tbody>
              <tr><td>Donated</td><td>{formatUsd(treasury?.donated ?? 0)}</td></tr>
              <tr><td>Paid to recipients</td><td>{formatUsd(treasury?.paid_out ?? 0)}</td></tr>
              <tr><td>Decisions</td><td>{decided.length} ({approved} approved)</td></tr>
            </tbody>
          </table>
        </div>
        <p className="caption" style={{ marginTop: 8 }}>Every figure can be recomputed from the public ledger.</p>
      </section>

      <section className="panel" aria-labelledby="agents">
        <div className="panel-head">
          <h2 id="agents" className="section-heading">Agent permissions</h2>
          <span className="caption">Short-lived; reissue before they expire</span>
        </div>
        {delegations.length === 0 ? (
          <p className="small">No permissions have been granted.</p>
        ) : (
          <ul className="rows">
            {delegations.map((d) => {
              const perPeriod = (d.caps.per_period_cents ?? 0) / 100;
              const perTx = (d.caps.per_tx_cents ?? 0) / 100;
              const pct = perPeriod ? Math.min(100, (d.spent_in_period_usd / perPeriod) * 100) : 0;
              const expired = new Date(d.expires_at) < new Date();
              const off = !!d.revoked_at || expired;
              return (
                <li key={d.id} className="row" style={{ flexWrap: "wrap" }}>
                  <div className="row-main" style={{ minWidth: 220 }}>
                    <p className="row-title">{d.caps.tools.join(", ")}</p>
                    <p className="mono status-quiet" style={{ fontSize: 12 }}>{d.agent_did.slice(0, 28)}…</p>
                    {perPeriod > 0 ? (
                      <>
                        <p className="caption num">
                          Up to {formatUsd(perTx)} per payout. {formatUsd(d.spent_in_period_usd)} of {formatUsd(perPeriod)} used.
                        </p>
                        <div role="meter" aria-label="Period spend" aria-valuemin={0} aria-valuemax={perPeriod} aria-valuenow={d.spent_in_period_usd}
                          style={{ height: 4, borderRadius: 2, background: "var(--bg-3)", marginTop: 8, maxWidth: 320 }}>
                          <div style={{ width: `${pct}%`, height: "100%", borderRadius: 2, background: "var(--sage)" }} />
                        </div>
                      </>
                    ) : (
                      <p className="caption">Cannot move money</p>
                    )}
                    <p className="mono status-quiet" style={{ marginTop: 6 }}>{d.id} / expires {formatTs(d.expires_at)}</p>
                  </div>
                  <div style={{ display: "flex", alignItems: "center" }}>
                    {off ? (
                      <span className="status status-error"><BlockIcon />{d.revoked_at ? "Revoked" : "Expired"}</span>
                    ) : (
                      <span style={{ display: "flex", alignItems: "center", gap: 12 }}>
                        <span className="status status-ok"><CheckIcon />Active</span>
                        {can(staff, "admin") && (
                          <ConfirmButton
                            label="Revoke"
                            question="Revoke this permission? It stops working straight away."
                            confirmLabel="Yes, revoke"
                            onConfirm={() => act(() => staffCall(`/v1/delegations/${d.id}/revoke`, "POST"))}
                          />
                        )}
                      </span>
                    )}
                  </div>
                </li>
              );
            })}
          </ul>
        )}
      </section>

      <PasskeysPanel staff={staff} />

      <SettingsPanel staff={staff} />
      <DonorEmailSettings staff={staff} />

      <section className="panel" aria-labelledby="blocks">
        <div className="panel-head">
          <h2 id="blocks" className="section-heading">Blocked by the gateway</h2>
          <span className="caption num">{blocks.length}</span>
        </div>
        {blocks.length === 0 ? (
          <p className="small">No agent actions have been refused.</p>
        ) : (
          <ul className="rows">{blocks.map((e) => <RecordRow key={e.index} entry={e} />)}</ul>
        )}
      </section>

      <section className="panel stack-8" aria-labelledby="notify">
        <h2 id="notify" className="section-heading">Notifications</h2>
        <NotifySettings transport={staffNotify} title="How you are told about work waiting for you" />
      </section>

      <section className="panel stack-8" aria-labelledby="audit">
        <h2 id="audit" className="section-heading">Checked against the signed log</h2>
        <StaffAudit cases={cases} queue={queue} appeals={appeals} treasury={treasury} />
        <LogAudit shown={blocks} />
      </section>
    </main>
  );
}
