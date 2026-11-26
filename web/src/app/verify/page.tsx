"use client";

// Independent verifier: paste any record and its leaf hash, and check it entirely in this browser.
import { useState } from "react";
import { leafHashOf } from "@/lib/canon";
import { checkEntry, forgetPinnedHead, verifySignature, type EntryCheck } from "@/lib/verify";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";
import { recentEntries } from "@/lib/api";

export default function VerifyPage() {
  const [json, setJson] = useState("");
  const [hash, setHash] = useState("");
  const [index, setIndex] = useState("");
  const [state, setState] = useState<
    { ok: boolean; computed: string; signature: boolean | "unsupported"; log: EntryCheck | null } | { error: string } | null
  >(null);

  async function load() {
    const e = (await recentEntries(1))?.entries[0];
    if (!e) return setState({ error: "The log is not reachable right now." });
    setJson(JSON.stringify(e.record, null, 2));
    setHash(e.leaf_hash);
    setIndex(String(e.index));
    setState(null);
  }

  async function check() {
    try {
      const rec = JSON.parse(json);
      const computed = await leafHashOf(rec);
      const signature = await verifySignature(rec);
      // With a log index, run the full set of checks: checkpoint, inclusion proof and consistency.
      const idx = index.trim() === "" ? NaN : Number(index);
      const log = Number.isInteger(idx) && idx >= 0 ? await checkEntry({ index: idx, leaf_hash: computed, record: rec }) : null;
      setState({ ok: computed === hash.trim(), computed, signature, log });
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
        <label className="field">
          <span className="label">Log index (optional)</span>
          <input className="input mono" inputMode="numeric" value={index} onChange={(e) => setIndex(e.target.value)} placeholder="Add it to also check the log's proofs" />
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
              <p className={`status ${state.signature === true ? "status-ok" : state.signature === false ? "status-error" : "status-quiet"}`}>
                {state.signature === true ? <CheckIcon /> : state.signature === false ? <BlockIcon /> : <ClockIcon />}
                {state.signature === true
                  ? "Signature verifies against the signer's key"
                  : state.signature === false
                    ? "Signature does not verify"
                    : "This browser cannot check Ed25519 signatures yet"}
              </p>
              {state.log && (
                <>
                  <p className={`status ${state.log.checkpoint === true ? "status-ok" : state.log.checkpoint === false ? "status-error" : "status-quiet"}`}>
                    {state.log.checkpoint === true ? <CheckIcon /> : state.log.checkpoint === false ? <BlockIcon /> : <ClockIcon />}
                    {state.log.checkpoint === true ? "Log head is signed by the log" : state.log.checkpoint === false ? "Log head signature does not verify" : "Log head could not be checked"}
                  </p>
                  <p className={`status ${state.log.inclusion === true ? "status-ok" : state.log.inclusion === false ? "status-error" : "status-quiet"}`}>
                    {state.log.inclusion === true ? <CheckIcon /> : state.log.inclusion === false ? <BlockIcon /> : <ClockIcon />}
                    {state.log.inclusion === true
                      ? `Record is in the log at size ${state.log.size}`
                      : state.log.inclusion === false
                        ? "Record is not in the log at that index"
                        : "Inclusion proof unavailable"}
                  </p>
                  <p className={`status ${state.log.consistency === true ? "status-ok" : state.log.consistency === false ? "status-error" : "status-quiet"}`}>
                    {state.log.consistency === true ? <CheckIcon /> : state.log.consistency === false ? <BlockIcon /> : <ClockIcon />}
                    {state.log.consistency === true
                      ? "The log only grew since you last checked"
                      : state.log.consistency === false
                        ? "The log does not extend the head this browser saw earlier"
                        : "First visit: this log head is now remembered"}
                  </p>
                  {state.log.consistency === false && (
                    <button className="btn btn-secondary" onClick={() => (forgetPinnedHead(), setState(null))}>
                      Forget the remembered log head
                    </button>
                  )}
                </>
              )}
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
