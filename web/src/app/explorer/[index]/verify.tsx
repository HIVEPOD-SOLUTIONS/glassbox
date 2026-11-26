"use client";

import { useState } from "react";
import type { LogEntry } from "@/lib/demo-data";
import { checkEntry, forgetPinnedHead, type EntryCheck } from "@/lib/verify";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";
import { AnchorLines } from "@/components/log-audit";
import { checkAnchor, type AnchorCheck } from "@/lib/anchor-check";
import { verifyWholeLog } from "@/lib/verified-log";

const label = (v: boolean | "unsupported" | null, yes: string, no: string, unknown: string) =>
  v === true ? [true, yes] : v === false ? [false, no] : [null, unknown];

export function RecordVerify({ entry }: { entry: LogEntry }) {
  const [busy, setBusy] = useState(false);
  const [res, setRes] = useState<EntryCheck | null>(null);
  const [anchor, setAnchor] = useState<AnchorCheck | null>(null);

  async function run() {
    setBusy(true);
    setRes(await checkEntry(entry));
    // An anchor record is also checked against the whole verified log and against the chain.
    if (entry.record.type === "checkpoint.anchor") {
      const v = await verifyWholeLog();
      setAnchor(v.status === "unavailable" ? null : await checkAnchor(entry, v));
    }
    setBusy(false);
  }

  const rows = res && [
    label(res.hash, "Record hash matches the log", "Hash mismatch: this record was changed", ""),
    label(res.signature, "Signature verifies against the signer's key", "Signature does not verify", "This browser cannot check Ed25519 signatures yet"),
    label(res.checkpoint, "Checkpoint is signed by the log", "Checkpoint signature does not verify", "Checkpoint could not be checked"),
    label(res.inclusion, `Record is in the log at size ${res.size}`, "Record is not in the log", "Inclusion proof unavailable"),
    label(
      res.consistency,
      `Log only grew since you last checked (size ${res.pinnedSize} to ${res.size})`,
      `Log does not extend the head this browser saw at size ${res.pinnedSize}: history was rewritten, or the log was reset`,
      "First visit: this head is now remembered, so the next check can prove the log only grew",
    ),
  ];

  return (
    <section className="stack-12">
      <button className="btn btn-primary btn-block" onClick={run} disabled={busy} aria-busy={busy}>
        {busy && <span className="spinner" aria-hidden />}
        {res === null ? "Verify in this browser" : "Verify again"}
      </button>
      {rows && (
        <div className="panel stack-8 fade-in" role="status">
          {rows.map(([ok, text], i) => (
            <p key={i} className={`status ${ok === true ? "status-ok" : ok === false ? "status-error" : "status-quiet"}`}>
              {ok === true ? <CheckIcon /> : ok === false ? <BlockIcon /> : <ClockIcon />}
              {text as string}
            </p>
          ))}
          {anchor && <AnchorLines a={anchor} />}
          {res?.consistency === false && (
            <button className="btn btn-secondary" onClick={() => (forgetPinnedHead(), setRes(null))}>
              Forget the remembered log head
            </button>
          )}
        </div>
      )}
    </section>
  );
}
