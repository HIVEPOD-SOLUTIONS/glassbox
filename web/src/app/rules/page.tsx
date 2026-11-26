"use client";

// Rule browser: plain-language reading of each published version next to its code, and what changed.
import { useState } from "react";
import { RULE_VERSIONS } from "@/lib/demo-data";
import { formatTs, formatUsd } from "@/lib/format";

type V = (typeof RULE_VERSIONS)[number];

const FIELDS: { key: keyof V; label: string; fmt: (n: number) => string }[] = [
  { key: "incomeLimit", label: "Income limit per month", fmt: (n) => formatUsd(n) },
  { key: "minArrears", label: "Minimum months behind", fmt: (n) => String(n) },
  { key: "maxAward", label: "Maximum award", fmt: (n) => formatUsd(n) },
  { key: "reviewAbove", label: "Staff review above", fmt: (n) => formatUsd(n) },
];

function plain(v: V) {
  return `A household can receive help if its monthly income is under ${formatUsd(v.incomeLimit)} and it is at least ${
    v.minArrears
  } month${v.minArrears === 1 ? "" : "s"} behind on rent. The award equals the rent owed, up to ${formatUsd(
    v.maxAward,
  )}. Awards above ${formatUsd(v.reviewAbove)} are checked by a named staff member before payment.`;
}

function code(v: V) {
  return `eligible: facts.monthly_income_usd < ${v.incomeLimit}.0 && facts.arrears_months >= ${v.minArrears}\namount:   facts.arrears_usd < ${v.maxAward}.0 ? facts.arrears_usd : ${v.maxAward}.0`;
}

export default function RulesPage() {
  const [sel, setSel] = useState(0);
  const v = RULE_VERSIONS[sel];
  const prev = RULE_VERSIONS[sel + 1];

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Emergency rent support</h1>
        <p className="support">Every version is signed and logged before it applies to anyone.</p>
      </div>

      <div className="segments" role="group" aria-label="Rule version">
        {RULE_VERSIONS.map((r, i) => (
          <button key={r.version} className="segment" aria-pressed={sel === i} onClick={() => setSel(i)}>
            v{r.version}
            {i === 0 ? " (current)" : ""}
          </button>
        ))}
      </div>

      <div className="grid-2">
        <section className="panel stack-12" aria-labelledby="plain">
          <h2 id="plain" className="section-heading">
            In plain language
          </h2>
          <p className="support">{plain(v)}</p>
          <p className="caption">
            Published {formatTs(v.published)} by <span className="mono">{v.signer}</span>
          </p>
          <p className="small">{v.note}</p>
        </section>

        <section className="panel stack-12" aria-labelledby="code">
          <h2 id="code" className="section-heading">
            The code that decides
          </h2>
          <pre className="code">{code(v)}</pre>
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
              {FIELDS.map((f) => {
                const a = v[f.key] as number;
                const b = prev ? (prev[f.key] as number) : undefined;
                const changed = b !== undefined && a !== b;
                return (
                  <tr key={f.key}>
                    <td>{f.label}</td>
                    {prev && <td>{f.fmt(b!)}</td>}
                    <td className={changed ? "diff-up" : undefined}>
                      {f.fmt(a)}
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
