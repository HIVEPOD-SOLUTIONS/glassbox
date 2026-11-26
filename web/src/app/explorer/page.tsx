"use client";

// Ledger explorer: every log record, filterable by type, plus the latest anchored checkpoint.
import { useState } from "react";
import { RecordRow } from "@/components/record-row";
import { CHECKPOINT, LOG } from "@/lib/demo-data";

const FILTERS: { label: string; types: string[] | null }[] = [
  { label: "All", types: null },
  { label: "Decisions", types: ["case.decision", "rule.publish"] },
  { label: "Money", types: ["donation.received", "payout.sent"] },
  { label: "Agents", types: ["agent.action", "delegation.grant", "delegation.revoke"] },
  { label: "Blocked", types: ["gateway.block"] },
  { label: "Anchors", types: ["checkpoint.anchor"] },
];

export default function ExplorerPage() {
  const [filter, setFilter] = useState(0);
  const [query, setQuery] = useState("");
  const types = FILTERS[filter].types;
  const q = query.trim().toLowerCase();
  const rows = [...LOG]
    .reverse()
    .filter((e) => !types || types.includes(e.record.type))
    .filter(
      (e) =>
        !q ||
        String(e.index) === q.replace("#", "") ||
        e.leaf_hash.toLowerCase().includes(q) ||
        e.record.subject.toLowerCase().includes(q) ||
        e.record.type.includes(q),
    );

  return (
    <main className="col-wide stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Ledger</h1>
        <p className="support">Every record is signed and appended to a public log. Sample data.</p>
      </div>

      <section className="panel" aria-labelledby="checkpoint">
        <div className="panel-head">
          <h2 id="checkpoint" className="section-heading">
            Latest checkpoint
          </h2>
          <span className="caption num">{CHECKPOINT.size} records</span>
        </div>
        <div className="grid-2" style={{ gap: 12 }}>
          <div>
            <p className="caption">Root hash</p>
            <p className="mono">{CHECKPOINT.root}</p>
          </div>
          <div>
            <p className="caption">Anchored on {CHECKPOINT.anchored.chain}</p>
            <p className="mono">{CHECKPOINT.anchored.tx}</p>
          </div>
        </div>
      </section>

      <label className="field search">
        <span className="sr-only">Search records</span>
        <input
          className="input"
          type="search"
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder="Search by record number, hash, case or donation code"
        />
      </label>

      <div className="segments" role="group" aria-label="Filter records">
        {FILTERS.map((f, i) => (
          <button key={f.label} className="segment" aria-pressed={filter === i} onClick={() => setFilter(i)}>
            {f.label}
          </button>
        ))}
      </div>

      <section className="panel" aria-live="polite">
        {rows.length === 0 ? (
          <p className="small">No records of this type yet.</p>
        ) : (
          <ul className="rows">
            {rows.map((e) => (
              <RecordRow key={e.index} entry={e} />
            ))}
          </ul>
        )}
      </section>
    </main>
  );
}
