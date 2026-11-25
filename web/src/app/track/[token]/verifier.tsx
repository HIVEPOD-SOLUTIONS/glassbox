"use client";

import { useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { describeRecord } from "@/lib/records";
import { formatTs, shortHash } from "@/lib/format";
import { leafHash } from "@/lib/jcs";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";

type Result = { hashOk: boolean; computed: string };

export function TrackVerifier({ entries }: { entries: LogEntry[] }) {
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<Record<number, Result> | null>(null);

  async function verify() {
    setBusy(true);
    const out: Record<number, Result> = {};
    for (const e of entries) {
      const computed = await leafHash(e.record);
      out[e.index] = { hashOk: computed === e.leaf_hash, computed };
    }
    setResults(out);
    setBusy(false);
  }

  const allOk = results && Object.values(results).every((r) => r.hashOk);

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
                      {r.hashOk ? (
                        <span className="status status-ok">
                          <CheckIcon />
                          Record hash matches
                        </span>
                      ) : (
                        <span className="status status-error">
                          <BlockIcon />
                          Hash mismatch: this record was changed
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
              {allOk ? "All record hashes match the log" : "At least one record does not match"}
            </p>
            <p className="status status-quiet">
              <ClockIcon />
              Signature and inclusion-proof checks run once the WASM verifier is built
            </p>
            <p className="status status-quiet">
              <ClockIcon />
              Anchor check against ME Network needs the deployed anchor contract
            </p>
          </div>
        )}

        <p className="notice">
          <InfoIcon />
          <span>
            Hashes are computed here with SHA-256 over the canonical record, so you do not have to trust our server.
            Recipients appear only as hash commitments, never by name.
          </span>
        </p>
      </section>
    </>
  );
}
