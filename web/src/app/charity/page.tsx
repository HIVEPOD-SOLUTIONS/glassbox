"use client";

// Charity dashboard: treasury, review queue, rules, agent permissions, blocked actions.
import { useState } from "react";
import { HeroAmount } from "@/components/amount";
import { RecordRow } from "@/components/record-row";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { DELEGATIONS, LOG, REVIEW_QUEUE, TREASURY } from "@/lib/demo-data";
import { RULE } from "@/lib/rules";
import { formatTs, formatUsd } from "@/lib/format";

export default function CharityPage() {
  const [revoked, setRevoked] = useState<Record<string, boolean>>({});
  const blocks = LOG.filter((e) => e.record.type === "gateway.block");

  return (
    <main className="col-wide stack-24">
      <section className="col" style={{ padding: 0 }}>
        <HeroAmount value={TREASURY.balance} label="Treasury balance" />
        <div className="actions" style={{ marginTop: -8 }}>
          <div className="panel" style={{ textAlign: "center", padding: 16 }}>
            <p className="caption">Donated</p>
            <p className="row-value" style={{ textAlign: "center" }}>
              {formatUsd(TREASURY.donated)}
            </p>
          </div>
          <div className="panel" style={{ textAlign: "center", padding: 16 }}>
            <p className="caption">Paid out</p>
            <p className="row-value" style={{ textAlign: "center" }}>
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
                  <span className="row-value">{formatUsd(c.amount)}</span>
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
        </section>
      </div>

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
                        style={{ height: 4, borderRadius: 2, background: "var(--recessed)", marginTop: 8, maxWidth: 320 }}
                      >
                        <div style={{ width: `${pct}%`, height: "100%", borderRadius: 2, background: "var(--ink)" }} />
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
                        className="btn btn-secondary btn-compact"
                        style={{ minHeight: 44, padding: "0 18px" }}
                        onClick={() => setRevoked({ ...revoked, [d.id]: true })}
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
