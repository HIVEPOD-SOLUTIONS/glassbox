"use client";

// Rule browser: each published version next to the code that decides, and what changed.
import { useEffect, useState } from "react";
import { getRules, type PublishedRule } from "@/lib/api";
import { formatTs, formatUsd } from "@/lib/format";
import Link from "next/link";
import { RuleAudit } from "@/components/rule-audit";

type R = PublishedRule["rule"];

const SETTINGS: { label: string; get: (r: R) => string }[] = [
  { label: "Who is eligible", get: (r) => r.eligible },
  { label: "How the amount is set", get: (r) => r.amount },
  { label: "Staff review above", get: (r) => formatUsd(r.human_review_above_usd) },
  { label: "Takes effect", get: (r) => formatTs(r.effective_from) },
];

export default function RulesPage() {
  const [rules, setRules] = useState<PublishedRule[] | null>(null);
  const [sel, setSel] = useState(0);
  useEffect(() => {
    getRules().then((r) => setRules(r ?? []));
  }, []);

  if (rules === null) return <main className="col-wide" style={{ paddingTop: 16 }}><p className="small">Loading rules</p></main>;
  if (rules.length === 0)
    return (
      <main className="col-wide stack-16" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Rules</h1>
        <p className="support">No rule has been published yet, or the service is not reachable.</p>
      </main>
    );

  const v = rules[Math.min(sel, rules.length - 1)];
  const prev = rules.find((r) => r.rule_id === v.rule_id && r.version === v.version - 1);

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">{v.rule.description || v.rule_id}</h1>
        <p className="support">Every version is signed by a named person and logged before it applies to anyone.</p>
      </div>

      <div className="segments" role="group" aria-label="Rule version">
        {rules.map((r, i) => (
          <button key={r.id} className="segment" aria-pressed={sel === i} onClick={() => setSel(i)}>
            {r.rule_id} v{r.version}
            {r.in_effect ? " (current)" : r.scheduled ? " (scheduled)" : ""}
          </button>
        ))}
      </div>

      <div className="grid-2">
        <section className="panel stack-12" aria-labelledby="plain">
          <h2 id="plain" className="section-heading">
            In plain language
          </h2>
          <p className="support">
            {v.rule.description}. Awards above {formatUsd(v.rule.human_review_above_usd)} are checked by a named staff
            member before payment.
          </p>
          <p className="caption">
            Approved by <span className="mono">{v.approved_by || v.rule.approved_by}</span>
          </p>
          {v.log_index !== null && (
            <Link href={`/explorer/${v.log_index}`} className="text-action">
              See the signed publication record
            </Link>
          )}
          <p className="caption">Source hash</p>
          <p className="mono">{v.source_hash}</p>
          <RuleAudit rule={v} />
        </section>

        <section className="panel stack-12" aria-labelledby="code">
          <h2 id="code" className="section-heading">
            The code that decides
          </h2>
          <pre className="code">{`eligible: ${v.rule.eligible}\namount:   ${v.rule.amount}${
            Object.keys(v.rule.reasons).length
              ? "\n\nreasons:\n" + Object.entries(v.rule.reasons).map(([k, e]) => `  ${k}: ${e}`).join("\n")
              : ""
          }`}</pre>
          <p className="caption">The server evaluates exactly this source. The AI never makes the decision.</p>
        </section>
      </div>

      <section className="panel" aria-labelledby="changes">
        <h2 id="changes" className="section-heading" style={{ marginBottom: 12 }}>
          {prev ? `What changed from v${prev.version}` : "First version"}
        </h2>
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>Setting</th>
                {prev && <th>v{prev.version}</th>}
                <th>v{v.version}</th>
              </tr>
            </thead>
            <tbody>
              {SETTINGS.map((f) => {
                const a = f.get(v.rule);
                const b = prev ? f.get(prev.rule) : undefined;
                const changed = b !== undefined && a !== b;
                return (
                  <tr key={f.label}>
                    <td>{f.label}</td>
                    {prev && <td className="mono">{b}</td>}
                    <td className={changed ? "diff-up mono" : "mono"}>
                      {a}
                      {changed ? " (changed)" : ""}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      </section>
    </main>
  );
}
