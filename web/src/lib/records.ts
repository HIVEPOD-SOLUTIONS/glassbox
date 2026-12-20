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
    case "payout.resolution":
      return b.outcome === "sent"
        ? { title: "Payout confirmed paid by two people", detail: `Checked with ${String(b.checked_with).replace(/_/g, " ")}, ref ${b.evidence_ref}`, amount: formatUsd(Number(b.amount_usd)) }
        : { title: "Payout confirmed not paid by two people", detail: `Checked with ${String(b.checked_with).replace(/_/g, " ")}, ref ${b.evidence_ref}` };
    case "checkpoint.anchor":
      const chain = b.chain === "me-testnet" || b.chain === "me" ? "ME Network" : `${b.chain} chain (simulated)`;
      return { title: `Log anchored on ${chain}`, detail: `${b.log_size} records, tx ${b.tx_hash}` };
    case "treasury.admin":
      return describeTreasuryAdmin(b);
    case "appeal.opened":
      return { title: "Decision appealed", detail: `Case ${b.case_id} was appealed${b.reason_code ? `: the decision was ${String(b.reason_code).replace(/_/g, " ")}` : ""}` };
    case "appeal.resolved":
      return {
        title: b.outcome === "overturned" ? "Appeal upheld: decision overturned" : "Appeal reviewed: decision stands",
        detail: `A ${String(b.reviewer_role ?? "staff").replace(/_/g, " ")} reviewed ${b.case_id}`,
        amount: b.outcome === "overturned" && b.amount ? formatUsd(Number(b.amount)) : undefined,
      };
    case "model.manifest":
      return { title: `Model registered: ${b.model}`, detail: `Digest ${String(b.model_digest ?? "").slice(0, 19)}, licence ${b.license}` };
    case "inference.receipt":
      return { title: "Model inference receipt", detail: `${b.model ?? "A model"} ran for ${r.subject}` };
    default:
      return { title: r.type, detail: r.subject };
  }
}

const CONTRACT_LABEL: Record<string, string> = { treasury: "Treasury", anchor: "Anchor", delegations: "Delegations", stablecoin: "Stablecoin", multisig: "Admin multisig" };

function attr(b: Record<string, any>, key: string): string | undefined {
  const list = Array.isArray(b.attributes) ? b.attributes : [];
  const hit = list.find((a: any) => a && a.key === key);
  return hit && typeof hit.value === "string" ? hit.value : undefined;
}

/** An administrative action on one of the three contracts, copied from the chain by chainsync. */
function describeTreasuryAdmin(b: Record<string, any>): RecordSummary {
  const who = CONTRACT_LABEL[String(b.contract)] ?? String(b.contract ?? "Contract");
  const action = String(b.action ?? "");
  const verbs: Record<string, string> = {
    pause: "paused",
    unpause: "resumed",
    propose_rules_key: "rules key change proposed",
    cancel_rules_key: "rules key change cancelled",
    apply_rules_key: "rules key changed",
    propose_sweep: "sweep proposed",
    cancel_sweep: "sweep cancelled",
    execute_sweep: "sweep executed",
    set_global_cap: "global cap tightened",
    propose_global_cap: "global cap change proposed",
    apply_global_cap: "global cap changed",
    cancel_global_cap: "global cap change cancelled",
    propose_rate: "rate change proposed",
    apply_rate: "rate changed",
    cancel_rate: "rate change cancelled",
    propose_admin: "admin handover proposed",
    accept_admin: "admin handover accepted",
    update_operators: "operators updated",
    propose_log_key: "log key change proposed",
    apply_log_key: "log key changed",
    cancel_log_key: "log key change cancelled",
    update_admins: "admins updated",
  };
  const verb = verbs[action] ?? (action ? action.replace(/_/g, " ") : "admin action");
  const by = attr(b, "by");
  const tx = typeof b.tx_hash === "string" ? b.tx_hash : "";
  return {
    title: `${who}: ${verb}`,
    detail: `${by ? `By ${by}. ` : ""}On chain at block ${b.height}, tx ${tx}`,
  };
}

/**
 * Whether a log record is money that was paid, and how much in dollars. A payout the provider never answered is settled by
 * two people and recorded as payout.resolution with outcome "sent" (services/api/payout_resolution.go): it counts as paid
 * exactly like a payout.sent record, or the public audit of the pool would overstate what is left.
 */
export function paidAmount(type: string, body: Record<string, unknown>): number | null {
  if (type === "payout.sent") return Number(body.amount);
  if (type === "payout.resolution" && body.outcome === "sent") return Number(body.amount_usd);
  return null;
}
