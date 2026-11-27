"use client";

// After a decision, checks in this browser that what the applicant sees is what the rules service
// signed onto the public log, including that the facts they confirmed are the ones it decided on.
import { useEffect, useState } from "react";
import { getEntry } from "@/lib/api";
import { compareDecision, factsHash } from "@/lib/decision-audit";
import { checkShown, entryAt, verifyWholeLog } from "@/lib/verified-log";
import { logLines } from "@/components/log-audit";
import { BlockIcon, CheckIcon, ClockIcon } from "@/components/icons";

type Props = {
  caseId: string;
  facts: Record<string, number>;
  decision: { outcome: string; amount: number; reason_code: string; log_index: number | null };
  /** `rule_id@version` of the rule shown as the decider. */
  ruleRef?: string;
};
type Line = { ok: boolean | null; text: string };

export function DecisionAudit({ caseId, facts, decision, ruleRef }: Props) {
  const [lines, setLines] = useState<Line[] | null>(null);
  const key = JSON.stringify([caseId, facts, decision, ruleRef]);

  useEffect(() => {
    let live = true;
    (async () => {
      const out: Line[] = [];
      const v = await verifyWholeLog();
      if (v.status === "unavailable") out.push({ ok: null, text: v.reason });
      else if (v.status === "failed") out.push(...logLines(v));
      else if (decision.log_index === null) out.push({ ok: null, text: "This decision has no record on the log yet" });
      else {
        const entry = entryAt(v, decision.log_index) ?? (await getEntry(decision.log_index)) ?? undefined;
        const problems = entry ? await checkShown([entry], v) : [];
        if (!entry || problems.length > 0) {
          out.push({ ok: false, text: `The decision record #${decision.log_index} is not in the verified log${problems[0] ? ` (${problems[0].reason})` : ""}` });
        } else {
          out.push({ ok: true, text: `Your decision is signed record #${decision.log_index} in the verified log` });
          const c = compareDecision(entry, {
            caseId,
            outcome: decision.outcome,
            amount: decision.amount,
            reasonCode: decision.reason_code,
            ruleRef,
            factsHash: await factsHash(facts),
          });
          out.push(
            c.decision.length === 0
              ? { ok: true, text: "The outcome, amount and reason shown here match the signed record" }
              : { ok: false, text: `What is shown here differs from the signed record: ${c.decision.join("; ")}` },
          );
          out.push(
            c.facts
              ? { ok: true, text: "The details you confirmed are exactly the ones the rules service decided on" }
              : { ok: false, text: "The details you confirmed do not match what the signed decision was made on" },
          );
          if (c.rule !== null)
            out.push(c.rule ? { ok: true, text: `The rule version shown (${ruleRef}) is the one that decided` } : { ok: false, text: "A different rule version decided than the one shown" });
        }
      }
      if (live) setLines(out);
    })();
    return () => {
      live = false;
    };
  }, [key]);

  return (
    <section className="stack-8" aria-live="polite" aria-label="Checking your decision in this browser">
      {lines === null ? (
        <p className="status status-quiet">
          <span className="spinner" aria-hidden />
          Checking your decision against the public log
        </p>
      ) : (
        lines.map((l, i) => (
          <p key={i} className={`status ${l.ok === true ? "status-ok" : l.ok === false ? "status-error" : "status-quiet"}`}>
            {l.ok === true ? <CheckIcon /> : l.ok === false ? <BlockIcon /> : <ClockIcon />}
            {l.text}
          </p>
        ))
      )}
    </section>
  );
}
