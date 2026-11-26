"use client";

// Independent verifier: paste any record and its leaf hash, and check it entirely in this browser.
import { useState } from "react";
import { leafHash } from "@/lib/jcs";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";
import { recentEntries } from "@/lib/api";

export default function VerifyPage() {
  const [json, setJson] = useState("");
  const [hash, setHash] = useState("");
  const [state, setState] = useState<{ ok: boolean; computed: string } | { error: string } | null>(null);

  async function load() {
    const e = (await recentEntries(1))?.entries[0];
    if (!e) return setState({ error: "The log is not reachable right now." });
    setJson(JSON.stringify(e.record, null, 2));
    setHash(e.leaf_hash);
    setState(null);
  }

  async function check() {
    try {
      const rec = JSON.parse(json);
      const computed = await leafHash(rec);
      setState({ ok: computed === hash.trim(), computed });
    } catch {
      setState({ error: "That is not valid JSON. Paste the record exactly as shown on the ledger." });
    }
  }

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Verify a record</h1>
        <p className="support">
          Nothing leaves this page. The hash is SHA-256 over the canonical record, so you do not have to trust our server.
        </p>
      </div>

      <div className="panel stack-16">
        <label className="field">
          <span className="label">Record (JSON)</span>
          <textarea className="textarea mono" style={{ minHeight: 200 }} value={json} onChange={(e) => setJson(e.target.value)} />
        </label>
        <label className="field">
          <span className="label">Leaf hash</span>
          <input className="input mono" value={hash} onChange={(e) => setHash(e.target.value)} placeholder="sha256:…" />
        </label>
      </div>

      <div className="stack-12">
        <button className="btn btn-primary btn-block" onClick={check} disabled={!json || !hash}>
          Check
        </button>
        <button className="btn btn-secondary btn-block" onClick={load}>
          Load the latest record from the log
        </button>
      </div>

      {state && (
        <div className="panel stack-8 fade-in" role="status">
          {"error" in state ? (
            <p className="status status-error">
              <BlockIcon />
              {state.error}
            </p>
          ) : (
            <>
              <p className={`status ${state.ok ? "status-ok" : "status-error"}`}>
                {state.ok ? <CheckIcon /> : <BlockIcon />}
                {state.ok ? "Hash matches this record" : "Hash does not match: the record or the hash was changed"}
              </p>
              {!state.ok && <p className="mono">Computed: {state.computed}</p>}
              <p className="status status-quiet">
                <ClockIcon />
                Signature and inclusion-proof checks arrive with the WASM verifier
              </p>
            </>
          )}
        </div>
      )}

      <p className="notice">
        <InfoIcon />
        <span>For a full audit, download the standalone verifier from the repository and check the whole log offline.</span>
      </p>
    </main>
  );
}
