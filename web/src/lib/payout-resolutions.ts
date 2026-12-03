/**
 * Resolving a payout the payment provider never answered (services/api/payout_resolution.go). Two different people
 * must agree what happened: one proposes with evidence, another approves. The API enforces every rule; this file
 * only makes the screen say the same things, so a person is not offered a button that will be refused.
 */
export type StaffRef = { id: string; name: string };

export type Resolution = {
  id: string;
  payout_id: string;
  case_id: string;
  attempt: number;
  outcome: "failed" | "sent";
  checked_with: string;
  evidence_ref: string;
  note: string;
  status: "pending" | "applied" | "rejected" | "expired";
  requested_by: StaffRef;
  requested_at: string;
  expires_at: string;
  decided_by: StaffRef | null;
  decided_at: string | null;
  log_index: number | null;
};

export type StuckPayout = {
  payout_id: string;
  case_id: string;
  rail: string;
  amount_usd: number;
  attempt: number;
  provider: string;
  state: string;
  raw_status: string;
  amount_local_minor: number;
  currency: string;
  polls: number;
  conflict: boolean;
  sent_at: string;
  eligible: boolean;
  eligible_at: string;
  blocker: string;
  pending: Resolution | null;
};

export const OUTCOME_OPTIONS = [
  { value: "failed", label: "The money did not move", help: "Marks the payout failed and frees its approval, so it can be paid again. If the money did move, the recipient is paid twice." },
  { value: "sent", label: "The money did move", help: "Marks the payout sent, with the provider's receipt as its reference. The pool is drawn down as for a normal payout." },
] as const;

const CHECKED_WITH = [
  { value: "provider_portal", label: "The provider's own portal" },
  { value: "provider_support", label: "The provider's support" },
  { value: "bank_statement", label: "A bank or account statement" },
  { value: "recipient_confirmed", label: "The recipient confirmed they got it" },
] as const;

/** How the evidence was found. The recipient's word can show money arrived, never that it did not (the provider may still deliver it). */
export function checkedWithOptions(outcome: string): { value: string; label: string }[] {
  return CHECKED_WITH.filter((o) => outcome !== "failed" || o.value !== "recipient_confirmed").map((o) => ({ ...o }));
}

/** "" when the evidence reference is acceptable, otherwise what is wrong with it (the API checks the same). */
export function evidenceProblem(text: string): string {
  const t = text.trim();
  if (t.length < 6) return "Enter the evidence reference: at least 6 characters, such as the provider's receipt number or a support ticket id.";
  if (t.length > 120) return "The evidence reference may be at most 120 characters.";
  if (/[\u0000-\u001f\u007f]/.test(t)) return "The evidence reference must be on one line, with no control characters.";
  return "";
}

export const canPropose = (role: string): boolean => role === "admin" || role === "program_lead";

/** Whether this person may approve a waiting proposal, and if not, why (shown in place of the button). */
export function approvalState(role: string, staffId: string, r: Resolution): { canApprove: boolean; why: string } {
  if (r.status !== "pending") return { canApprove: false, why: "" };
  if (role !== "admin") return { canApprove: false, why: "Only an administrator can approve this." };
  if (r.requested_by.id === staffId) return { canApprove: false, why: "A different person must approve a proposal you made." };
  return { canApprove: true, why: "" };
}

export function outcomeSentence(outcome: string): string {
  return outcome === "sent" ? "the money did move" : "the money did not move";
}

export function checkedWithLabel(value: string): string {
  return CHECKED_WITH.find((o) => o.value === value)?.label ?? value;
}

export const STATUS_LABEL: Record<string, string> = {
  pending: "Waiting for a second person",
  applied: "Approved and applied",
  rejected: "Declined",
  expired: "Expired: nobody approved it in time",
};

/** How long a proposal has left, in plain words. */
export function timeLeft(expiresAt: string, now: Date): string {
  const ms = new Date(expiresAt).getTime() - now.getTime();
  if (!Number.isFinite(ms) || ms <= 0) return "expired";
  const mins = Math.floor(ms / 60000);
  if (mins < 60) return `${Math.max(mins, 1)} minute${mins <= 1 ? "" : "s"} left`;
  const hours = Math.floor(mins / 60);
  return `${hours} hour${hours === 1 ? "" : "s"} left`;
}

/** The one sentence a row's heading gives: what the provider last said, and whether people may act yet. */
export function readiness(p: StuckPayout): { text: string; tone: "ok" | "warn" | "bad" } {
  if (p.conflict) return { text: "The provider contradicted itself. Investigate before anything is resolved.", tone: "bad" };
  if (p.pending) return { text: "A proposal is waiting for a second person.", tone: "warn" };
  if (!p.eligible) return { text: p.blocker || "Not yet: the automatic checks are still running.", tone: "warn" };
  return { text: "Ready: it has been long enough for a person to check with the provider.", tone: "ok" };
}
