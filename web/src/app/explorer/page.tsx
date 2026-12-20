"use client";

// Ledger explorer: every log record, filterable by type, plus the latest anchored checkpoint.
import { useEffect, useState } from "react";
import { RecordRow } from "@/components/record-row";
import type { LogEntry } from "@/lib/demo-data";
import { getCheckpoint, recentEntries, type Checkpoint } from "@/lib/api";
import { LogAudit } from "@/components/log-audit";

const FILTERS: { label: string; types: string[] | null }[] = [
  { label: "All", types: null },
  { label: "Decisions", types: ["case.decision", "rule.publish", "appeal.opened", "appeal.resolved"] },
  { label: "Money", types: ["donation.received", "payout.sent", "payout.resolution"] },
  { label: "Agents", types: ["agent.action", "delegation.grant", "delegation.revoke"] },
  { label: "Treasury", types: ["treasury.admin"] },
  { label: "Models", types: ["model.manifest", "inference.receipt"] },
  { label: "Blocked", types: ["gateway.block"] },
  { label: "Anchors", types: ["checkpoint.anchor"] },
];

export default function ExplorerPage() {
  const [filter, setFilter] = useState(0);
  const [log, setLog] = useState<LogEntry[] | null>(null);
  const [cp, setCp] = useState<Checkpoint | null>(null);
  const [anchor, setAnchor] = useState<LogEntry | null>(null);
  const [offline, setOffline] = useState(false);
  useEffect(() => {
    recentEntries(500).then((r) => (r ? setLog(r.entries) : setOffline(true)));
    getCheckpoint().then(setCp);
    recentEntries(1, "checkpoint.anchor").then((r) => setAnchor(r?.entries[0] ?? null));
  }, []);
  const [query, setQuery] = useState("");
  const types = FILTERS[filter].types;
  const q = query.trim().toLowerCase();
  const rows = (log ?? [])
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
        <p className="support">Every record is signed and appended to a public log.</p>
      </div>

      <section className="panel" aria-labelledby="checkpoint">
        <div className="panel-head">
          <h2 id="checkpoint" className="section-heading">
            Latest checkpoint
          </h2>
          <span className="caption num">{cp ? `${cp.size} records` : "unavailable"}</span>
        </div>
        <div className="grid-2" style={{ gap: 12 }}>
          <div>
            <p className="caption">Root hash</p>
            <p className="mono">{cp?.root ?? "unavailable"}</p>
          </div>
          <div>
            <p className="caption">Anchored on {String(anchor?.record.body.chain ?? "no chain yet")}</p>
            <p className="mono">{String(anchor?.record.body.tx_hash ?? "Not yet anchored")}</p>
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
          <p className="small">{offline ? "The log is not reachable right now." : log === null ? "Loading" : "No records of this type yet."}</p>
        ) : (
          <ul className="rows">
            {rows.map((e) => (
              <RecordRow key={e.index} entry={e} />
            ))}
          </ul>
        )}
      </section>

      <div className="panel">
        <LogAudit shown={log ?? []} anchors={log ?? []} />
      </div>
    </main>
  );
}
