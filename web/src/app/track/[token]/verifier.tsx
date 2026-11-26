"use client";

import { useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { describeRecord } from "@/lib/records";
import { formatTs, shortHash } from "@/lib/format";
import { checkApproval, checkEntry, forgetPinnedHead, type ApprovalCheck, type EntryCheck } from "@/lib/verify";
import { getCharity, type SignedApproval } from "@/lib/api";
import { AnchorLines, logLines } from "@/components/log-audit";
import { checkAnchor, type AnchorCheck } from "@/lib/anchor-check";
import { verifyWholeLog } from "@/lib/verified-log";
import { BlockIcon, CheckIcon, ClockIcon, InfoIcon } from "@/components/icons";

type Result = EntryCheck & { ok: boolean };

const good = (v: boolean | "unsupported" | null) => v === true;
const bad = (v: boolean | "unsupported" | null) => v === false;

export function TrackVerifier({ entries, approvals = [] }: { entries: LogEntry[]; approvals?: SignedApproval[] }) {
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<Record<number, Result> | null>(null);
  const [approvalRes, setApprovalRes] = useState<Record<string, ApprovalCheck> | null>(null);
  const [anchors, setAnchors] = useState<AnchorCheck[]>([]);
  const [logFailure, setLogFailure] = useState<string | null>(null);
  const [consistency, setConsistency] = useState<{ ok: boolean | null; from?: number; to?: number } | null>(null);

  async function verify() {
    setBusy(true);
    const out: Record<number, Result> = {};
    for (const e of entries) {
      const c = await checkEntry(e);
      out[e.index] = { ...c, ok: c.hash && c.signature !== false && !bad(c.checkpoint) && !bad(c.inclusion) };
    }
    const first = Object.values(out)[0];
    setConsistency(first ? { ok: first.consistency, from: first.pinnedSize, to: first.size } : null);

    // Each payout was approved by the rules service; check that signature and the case it binds.
    const rulesDid = approvals.length ? (await getCharity())?.rules_did : undefined;
    const apr: Record<string, ApprovalCheck> = {};
    for (const a of approvals) {
      apr[a.case_id] = rulesDid ? await checkApproval(a, rulesDid) : { ok: null };
      // The approval names the decision record it was issued for; that record must be in this chain.
      if (apr[a.case_id].ok === true && !entries.some((e) => e.leaf_hash === a.approval.decision_leaf)) {
        apr[a.case_id] = { ok: false, error: "approval does not point at a decision on this chain" };
      }
    }
    setApprovalRes(apr);

    // The anchor covering this chain must commit to this log's records and match the chain's own ledger.
    const v = await verifyWholeLog();
    setLogFailure(v.status === "failed" ? logLines(v)[0].text : null);
    setAnchors(
      v.status === "unavailable"
        ? []
        : await Promise.all(entries.filter((e) => e.record.type === "checkpoint.anchor").map((e) => checkAnchor(e, v))),
    );
    setResults(out);
    setBusy(false);
  }

  const approvalBad = approvalRes && Object.values(approvalRes).some((a) => a.ok === false);
  const allOk = results && Object.values(results).every((r) => r.ok) && !approvalBad && consistency?.ok !== false && !logFailure;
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
            {logFailure && (
              <p className="status status-error">
                <BlockIcon />
                {logFailure}
              </p>
            )}
            {approvals.length > 0 && approvalRes && (
              <p className={`status ${approvalBad ? "status-error" : Object.values(approvalRes).every((a) => a.ok) ? "status-ok" : "status-quiet"}`}>
                {approvalBad ? <BlockIcon /> : Object.values(approvalRes).every((a) => a.ok) ? <CheckIcon /> : <ClockIcon />}
                {approvalBad
                  ? "A payout approval failed its check: it was not signed by the rules service for that case"
                  : Object.values(approvalRes).every((a) => a.ok)
                    ? `${approvals.length} payout approval${approvals.length > 1 ? "s" : ""} signed by the rules service for the right case`
                    : "Payout approvals could not be checked right now"}
              </p>
            )}
            {consistency && (
              <p className={`status ${consistency.ok === true ? "status-ok" : consistency.ok === false ? "status-error" : "status-quiet"}`}>
                {consistency.ok === true ? <CheckIcon /> : consistency.ok === false ? <BlockIcon /> : <ClockIcon />}
                {consistency.ok === true
                  ? `The log only grew since you last checked (size ${consistency.from} to ${consistency.to})`
                  : consistency.ok === false
                    ? `The log does not extend the head this browser saw at size ${consistency.from}: history was rewritten, or the log was reset`
                    : "First visit: this log head is now remembered, so the next check can prove the log only grew"}
              </p>
            )}
            {consistency?.ok === false && (
              <button className="btn btn-secondary" onClick={() => (forgetPinnedHead(), setResults(null), setConsistency(null))}>
                Forget the remembered log head
              </button>
            )}
            {anchors.map((a) => (
              <AnchorLines key={a.tx} a={a} />
            ))}
            {anchors.length === 0 && (
              <p className="status status-quiet">
                <ClockIcon />
                No anchor covers this chain yet, so there is no chain record to compare against.
              </p>
            )}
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
