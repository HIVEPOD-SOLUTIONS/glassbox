"use client";

import { useState } from "react";
import { leafHash as compute } from "@/lib/jcs";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

export function RecordVerify({ record, leafHash }: { record: unknown; leafHash: string }) {
  const [busy, setBusy] = useState(false);
  const [ok, setOk] = useState<boolean | null>(null);

  async function run() {
    setBusy(true);
    setOk((await compute(record)) === leafHash);
    setBusy(false);
  }

  return (
    <section className="stack-12">
      <button className="btn btn-primary btn-block" onClick={run} disabled={busy} aria-busy={busy}>
        {busy && <span className="spinner" aria-hidden />}
        {ok === null ? "Verify in this browser" : "Verify again"}
      </button>
      {ok !== null && (
        <div className="panel stack-8 fade-in" role="status">
          <p className={`status ${ok ? "status-ok" : "status-error"}`}>
            {ok ? <CheckIcon /> : <BlockIcon />}
            {ok ? "Record hash matches the log" : "Hash mismatch: this record was changed"}
          </p>
          <p className="status status-quiet">
            <ClockIcon />
            Signature and inclusion-proof checks run once the WASM verifier is built
          </p>
        </div>
      )}
    </section>
  );
}
