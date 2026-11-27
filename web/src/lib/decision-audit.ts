/**
 * What an applicant is shown after a decision must match the signed decision record on the log: the
 * outcome, amount and reason, the rule version that decided, and the facts they confirmed. The log
 * never holds the facts themselves (they are personal), only their hash, so the browser hashes the
 * facts the person typed and compares.
 */
import type { LogEntry } from "./demo-data";
import { canonical } from "./canon";

/** `sha256:<hex>` of the canonical form of the facts, as the rules service computes it. */
export async function factsHash(facts: unknown): Promise<string> {
  const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(await canonical(facts)));
  return "sha256:" + Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
}

export type DecisionClaim = {
  caseId: string;
  outcome: string;
  amount: number;
  reasonCode: string;
  /** `rule_id@version`, when the page names the rule that decided. */
  ruleRef?: string;
  factsHash: string;
};

export type DecisionCheck = {
  /** What differs between the decision shown and the signed record; empty when they agree. */
  decision: string[];
  facts: boolean;
  rule: boolean | null;
};

const cents = (n: unknown) => Math.round(Number(n) * 100);

export function compareDecision(entry: LogEntry | undefined, c: DecisionClaim): DecisionCheck {
  if (!entry) return { decision: ["no record exists at that position on the log"], facts: false, rule: null };
  const b = entry.record.body as Record<string, unknown>;
  const decision: string[] = [];
  if (entry.record.type !== "case.decision") decision.push(`that record is a ${entry.record.type}, not a decision`);
  if (entry.record.subject !== c.caseId || b.case_id !== c.caseId) decision.push("that record is for a different case");
  if (b.outcome !== c.outcome) decision.push(`outcome is ${c.outcome} here but ${String(b.outcome)} on the log`);
  if (c.outcome === "approved" && cents(b.amount) !== cents(c.amount)) decision.push(`amount is ${c.amount} here but ${String(b.amount)} on the log`);
  if (String(b.reason_code ?? "") !== c.reasonCode) decision.push(`reason is "${c.reasonCode}" here but "${String(b.reason_code ?? "")}" on the log`);
  return {
    decision,
    facts: b.facts_hash === c.factsHash,
    rule: c.ruleRef === undefined ? null : b.rule === c.ruleRef,
  };
}
