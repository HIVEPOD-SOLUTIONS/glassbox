"use client";

// Charity dashboard: treasury, review queue, rules, agent permissions, blocked actions.
import { useState } from "react";
import Link from "next/link";
import { HeroAmount } from "@/components/amount";
import { RecordRow } from "@/components/record-row";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { DELEGATIONS, LOG, REPORT, REVIEW_QUEUE, TREASURY } from "@/lib/demo-data";
import { RULE } from "@/lib/rules";
import { formatTs, formatUsd } from "@/lib/format";

export default function CharityPage() {
  const [revoked, setRevoked] = useState<Record<string, boolean>>({});
  const [reviewed, setReviewed] = useState<Record<string, "approved" | "declined">>({});
  const blocks = LOG.filter((e) => e.record.type === "gateway.block");

  return (
    <main className="col-wide stack-24">
      <section className="col" style={{ padding: 0 }}>
        <HeroAmount value={TREASURY.balance} label="Treasury balance" />
        <div className="actions" style={{ marginTop: -8 }}>
          <div className="panel" style={{ padding: 16 }}>
            <p className="label">Donated</p>
            <p className="row-value" style={{ textAlign: "left", fontSize: 20 }}>
              {formatUsd(TREASURY.donated)}
            </p>
          </div>
          <div className="panel" style={{ padding: 16 }}>
            <p className="label">Paid out</p>
            <p className="row-value" style={{ textAlign: "left", fontSize: 20 }}>
              {formatUsd(TREASURY.paidOut)}
            </p>
          </div>
        </div>
      </section>

      <p className="notice">
        <InfoIcon />
        <span>Sample data. Actions on this page change only what you see and send nothing.</span>
      </p>

      <div className="grid-2">
        <section className="panel" aria-labelledby="review">
          <div className="panel-head">
            <h2 id="review" className="section-heading">
              Needs review
            </h2>
            <span className="caption num">{REVIEW_QUEUE.length}</span>
          </div>
          {REVIEW_QUEUE.length === 0 ? (
            <p className="small">No cases are waiting for a person to review.</p>
          ) : (
            <ul className="rows">
              {REVIEW_QUEUE.map((c) => (
                <li key={c.caseId} className="row">
                  <div className="row-main">
                    <p className="row-title mono" style={{ fontSize: 13 }}>
                      {c.caseId}
                    </p>
                    <p className="small">{c.reason}</p>
                    <p className="caption">{formatTs(c.opened)}</p>
                  </div>
                  <div style={{ display: "flex", flexDirection: "column", alignItems: "flex-end", gap: 8 }}>
                    <span className="row-value">{formatUsd(c.amount)}</span>
                    {reviewed[c.caseId] ? (
                      <span className={`status ${reviewed[c.caseId] === "approved" ? "status-ok" : "status-error"}`}>
                        {reviewed[c.caseId] === "approved" ? <CheckIcon size={14} /> : <BlockIcon size={14} />}
                        {reviewed[c.caseId] === "approved" ? "Approved by you" : "Declined by you"}
                      </span>
                    ) : (
                      <span style={{ display: "flex", gap: 8 }}>
                        <button
                          className="btn btn-primary btn-compact"
                          onClick={() => setReviewed({ ...reviewed, [c.caseId]: "approved" })}
                        >
                          Approve
                        </button>
                        <button
                          className="btn btn-secondary btn-compact"
                          onClick={() => setReviewed({ ...reviewed, [c.caseId]: "declined" })}
                        >
                          Decline
                        </button>
                      </span>
                    )}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="panel" aria-labelledby="rules">
          <div className="panel-head">
            <h2 id="rules" className="section-heading">
              Published rule
            </h2>
            <span className="caption">v{RULE.version}</span>
          </div>
          <p className="row-title">{RULE.rule_id}</p>
          <p className="small" style={{ marginBottom: 12 }}>
            Rent arrears support for low-income households. Staff review above {formatUsd(RULE.human_review_above_usd)}.
          </p>
          <pre className="code">{`eligible: ${RULE.eligible}\namount:   ${RULE.amount}`}</pre>
          <div style={{ display: "flex", gap: 16, marginTop: 8, flexWrap: "wrap" }}>
            <Link href="/charity/rules/new" className="text-action">
              Draft a new version
            </Link>
            <Link href="/rules" className="text-action">
              Version history
            </Link>
          </div>
        </section>
      </div>

      <section className="panel" aria-labelledby="report">
        <div className="panel-head">
          <h2 id="report" className="section-heading">
            Report from the ledger
          </h2>
          <span className="caption">{REPORT.period}</span>
        </div>
        <div className="table-wrap">
          <table className="table">
            <tbody>
              <tr><td>Donated</td><td>{formatUsd(REPORT.donated)}</td></tr>
              <tr><td>Paid to recipients</td><td>{formatUsd(REPORT.paidOut)}</td></tr>
              <tr><td>Overhead</td><td>{formatUsd(REPORT.overhead)}</td></tr>
              <tr><td>Decisions</td><td>{REPORT.decisions} ({REPORT.approved} approved)</td></tr>
            </tbody>
          </table>
        </div>
        <p className="caption" style={{ marginTop: 8 }}>
          Every figure can be recomputed from the public ledger.{" "}
          <Link href="/fairness" className="text-action" style={{ minHeight: 0 }}>
            See fairness
          </Link>
        </p>
      </section>

      <section className="panel" aria-labelledby="agents">
        <div className="panel-head">
          <h2 id="agents" className="section-heading">
            Agent permissions
          </h2>
          <span className="caption">Reissued every 24 hours</span>
        </div>
        <ul className="rows">
          {DELEGATIONS.map((d) => {
            const isRevoked = revoked[d.id];
            const pct = d.perPeriod ? Math.min(100, (d.spent / d.perPeriod) * 100) : 0;
            return (
              <li key={d.id} className="row" style={{ flexWrap: "wrap" }}>
                <div className="row-main" style={{ minWidth: 220 }}>
                  <p className="row-title">{d.agent}</p>
                  <p className="small">{d.tools.join(", ")}</p>
                  {d.perPeriod > 0 ? (
                    <>
                      <p className="caption num">
                        Up to {formatUsd(d.perTx)} per payout. {formatUsd(d.spent)} of {formatUsd(d.perPeriod)} used in{" "}
                        {d.periodLabel}.
                      </p>
                      <div
                        role="meter"
                        aria-label={`${d.agent} period spend`}
                        aria-valuemin={0}
                        aria-valuemax={d.perPeriod}
                        aria-valuenow={d.spent}
                        style={{ height: 4, borderRadius: 2, background: "var(--bg-3)", marginTop: 8, maxWidth: 320 }}
                      >
                        <div style={{ width: `${pct}%`, height: "100%", borderRadius: 2, background: "var(--sage)" }} />
                      </div>
                    </>
                  ) : (
                    <p className="caption">Cannot move money</p>
                  )}
                  <p className="mono status-quiet" style={{ marginTop: 6 }}>
                    {d.id}
                  </p>
                </div>
                <div style={{ display: "flex", alignItems: "center" }}>
                  {isRevoked ? (
                    <span className="status status-error">
                      <BlockIcon />
                      Revoked
                    </span>
                  ) : (
                    <span style={{ display: "flex", alignItems: "center", gap: 12 }}>
                      <span className="status status-ok">
                        <CheckIcon />
                        Active
                      </span>
                      <button
                        className="btn btn-danger btn-compact"
                        onClick={() => {
                          if (window.confirm(`Revoke ${d.agent}? It will stop being able to act straight away.`)) setRevoked({ ...revoked, [d.id]: true });
                        }}
                      >
                        Revoke
                      </button>
                    </span>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      </section>

      <section className="panel" aria-labelledby="blocks">
        <div className="panel-head">
          <h2 id="blocks" className="section-heading">
            Blocked by the gateway
          </h2>
          <span className="caption num">{blocks.length}</span>
        </div>
        {blocks.length === 0 ? (
          <p className="small">No agent actions have been refused.</p>
        ) : (
          <ul className="rows">
            {blocks.map((e) => (
              <RecordRow key={e.index} entry={e} />
            ))}
          </ul>
        )}
      </section>
    </main>
  );
}
