"use client";

// Proves the rule shown on /rules is the one the log committed to: its canonical hash equals the
// source hash, and the verified log holds a rule.publish record at that index with the same hash.
import { useEffect, useState } from "react";
import type { PublishedRule } from "@/lib/api";
import { canonical } from "@/lib/canon";
import { getEntry } from "@/lib/api";
import { checkShown, entryAt, verifyWholeLog } from "@/lib/verified-log";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Result = { hash: boolean; logged: boolean | null };

async function sha256(text: string) {
  const d = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(text));
  return "sha256:" + Array.from(new Uint8Array(d), (b) => b.toString(16).padStart(2, "0")).join("");
}

export function RuleAudit({ rule }: { rule: PublishedRule }) {
  const [res, setRes] = useState<Result | null>(null);
  useEffect(() => {
    let live = true;
    setRes(null);
    (async () => {
      const hash = (await sha256(await canonical(rule.rule))) === rule.source_hash;
      let logged: boolean | null = null;
      if (rule.log_index !== null) {
        const v = await verifyWholeLog();
        if (v.status === "verified") {
          // The publication record is confirmed against the verified log, whether or not this run kept it.
          const e = entryAt(v, rule.log_index) ?? (await getEntry(rule.log_index));
          const b = (e?.record.body ?? {}) as Record<string, unknown>;
          logged = !!e && (await checkShown([e], v)).length === 0 && e.record.type === "rule.publish" && b.source_hash === rule.source_hash && b.version === rule.version;
        }
      }
      if (live) setRes({ hash, logged });
    })();
    return () => {
      live = false;
    };
  }, [rule]);

  if (!res)
    return (
      <p className="status status-quiet">
        <span className="spinner" aria-hidden />
        Checking this rule against the log
      </p>
    );
  const ok = res.hash && res.logged !== false;
  return (
    <div className="stack-8" role="status">
      <p className={`status ${res.hash ? "status-ok" : "status-error"}`}>
        {res.hash ? <CheckIcon /> : <BlockIcon />}
        {res.hash ? "The rule shown hashes to the source hash" : "The rule shown does not match its source hash"}
      </p>
      <p className={`status ${res.logged === true ? "status-ok" : res.logged === false ? "status-error" : "status-quiet"}`}>
        {res.logged === true ? <CheckIcon /> : res.logged === false ? <BlockIcon /> : <ClockIcon />}
        {res.logged === true
          ? `The verified log holds this rule's publication at record #${rule.log_index}`
          : res.logged === false
            ? `Record #${rule.log_index} on the verified log does not publish this rule`
            : "Not checked against the log: it is unreachable, unverified, or this rule is not published yet"}
      </p>
      {!ok && <p className="notice">Do not rely on this rule text until the mismatch is explained.</p>}
    </div>
  );
}
