"use client";

import { useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { describeRecord } from "@/lib/records";
import { formatTs, shortHash } from "@/lib/format";
import { checkEntry, type EntryCheck } from "@/lib/verify";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";

type Result = EntryCheck & { ok: boolean };

const good = (v: boolean | "unsupported" | null) => v === true;
const bad = (v: boolean | "unsupported" | null) => v === false;

export function TrackVerifier({ entries }: { entries: LogEntry[] }) {
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<Record<number, Result> | null>(null);

  async function verify() {
    setBusy(true);
    const out: Record<number, Result> = {};
    for (const e of entries) {
      const c = await checkEntry(e);
      out[e.index] = { ...c, ok: c.hash && c.signature !== false && !bad(c.checkpoint) && !bad(c.inclusion) };
    }
    setResults(out);
    setBusy(false);
  }

  const allOk = results && Object.values(results).every((r) => r.ok);
  const verified = results ? Object.values(results).filter((r) => good(r.inclusion) && r.signature === true).length : 0;
  const noEd = results && Object.values(results).some((r) => r.signature === "unsupported");

  return (
    <>
      <section className="panel" aria-labelledby="chain">
        <div className="panel-head">
          <h2 id="chain" className="section-heading">
            Where it went
          </h2>
          <span className="caption num">{entries.length} records</span>
        </div>
        <ol className="rows">
          {entries.map((e) => {
            const d = describeRecord(e.record);
            const r = results?.[e.index];
            return (
              <li key={e.index} className="row">
                <div className="row-main">
                  <p className="row-title">{d.title}</p>
                  <p className="small">{d.detail}</p>
                  <p className="caption num">
                    {formatTs(e.record.ts)} / record #{e.index}
                  </p>
                  <p className="mono status-quiet" style={{ marginTop: 4 }}>
                    {shortHash(e.leaf_hash)}
                  </p>
                  {r && (
                    <p className="fade-in" style={{ marginTop: 6 }}>
                      {r.ok ? (
                        <span className="status status-ok">
                          <CheckIcon />
                          {good(r.inclusion) ? "Hash, signature and log inclusion verified" : "Hash matches; log proof unavailable"}
                        </span>
                      ) : (
                        <span className="status status-error">
                          <BlockIcon />
                          {!r.hash ? "Hash mismatch: this record was changed" : r.signature === false ? "Signature does not verify" : "Not part of the log"}
                        </span>
                      )}
                    </p>
                  )}
                </div>
                {d.amount && <span className="row-value">{d.amount}</span>}
              </li>
            );
          })}
        </ol>
      </section>

      <section className="stack-12">
        <button className="btn btn-primary btn-block" onClick={verify} disabled={busy} aria-busy={busy}>
          {busy && <span className="spinner" aria-hidden />}
          {busy ? "Verifying" : results ? "Verify again" : "Verify in this browser"}
        </button>

        {results && (
          <div className="panel stack-8 fade-in" role="status">
            <p className={`status ${allOk ? "status-ok" : "status-error"}`}>
              {allOk ? <CheckIcon /> : <BlockIcon />}
              {allOk ? `${verified} of ${entries.length} records fully verified` : "At least one record failed a check"}
            </p>
            {noEd && (
              <p className="status status-quiet">
                <ClockIcon />
                This browser cannot check Ed25519 signatures yet. Update it, or use the standalone verifier.
              </p>
            )}
            <p className="status status-quiet">
              <ClockIcon />
              Anchor check against ME Network needs the deployed anchor contract. Local anchors are simulated.
            </p>
          </div>
        )}

        <p className="notice">
          <InfoIcon />
          <span>
            Hashes, signatures and Merkle proofs are computed here, so you do not have to trust our server.
            Recipients appear only as hash commitments, never by name.
          </span>
        </p>
      </section>
    </>
  );
}
