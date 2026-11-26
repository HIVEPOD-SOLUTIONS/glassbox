import type { LogRecord } from "./demo-data";
import { formatUsd } from "./format";

export type RecordSummary = { title: string; detail: string; amount?: string; blocked?: boolean };

/** Plain-language summary of a log record. The signed envelope stays one tap away. */
export function describeRecord(r: LogRecord): RecordSummary {
  const b = r.body as Record<string, any>;
  switch (r.type) {
    case "rule.publish":
      return { title: `Rule published: ${b.rule_id} v${b.version}`, detail: "Signed by the programme lead" };
    case "donation.received":
      return { title: "Donation received", detail: `For ${b.program}`, amount: formatUsd(Number(b.amount)) };
    case "case.decision":
      return {
        title: b.outcome === "approved" ? "Case approved by rule" : "Case declined by rule",
        detail: `${b.rule} decided ${b.case_id}`,
        amount: b.amount ? formatUsd(Number(b.amount)) : undefined,
      };
    case "delegation.grant":
      return { title: "Agent permission granted", detail: `Pay up to ${formatUsd(b.caps?.per_tx_usd ?? 0)} per payout` };
    case "delegation.revoke":
      return { title: "Agent permission revoked", detail: String(b.delegation_id) };
    case "agent.action":
      return { title: `Agent action allowed: ${b.tool}`, detail: "Checked against a signed approval" };
    case "gateway.block":
      return { title: `Gateway refused ${b.tool}`, detail: `Failed check: ${b.failed_check}`, blocked: true };
    case "payout.sent":
      return { title: "Payout sent", detail: `Via ${b.rail}, ref ${b.tx_ref}`, amount: formatUsd(Number(b.amount)) };
    case "checkpoint.anchor":
      const chain = b.chain === "me-testnet" || b.chain === "me" ? "ME Network" : `${b.chain} chain (simulated)`;
      return { title: `Log anchored on ${chain}`, detail: `${b.log_size} records, tx ${b.tx_hash}` };
    default:
      return { title: r.type, detail: r.subject };
  }
}
