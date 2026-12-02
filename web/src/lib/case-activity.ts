/** What GET /v1/cases/{id}/activity returns: the payout, each payment-provider attempt, and how often the applicant was texted. */
export type PayoutInfo = { id: string; status: string; rail: string; amount_usd: number; tx_ref: string | null; pending_at: string | null };
export type Attempt = {
  attempt: number;
  provider: string;
  state: string;
  raw_status: string | null;
  reason: string | null;
  provider_ref: string | null;
  amount_local_minor: number;
  currency: string;
  fx_rate: string | null;
  fx_as_of: string | null;
  polls: number;
  conflict: boolean;
  created_at: string;
  updated_at: string;
};
export type Messages = { total: number; last_24h: number; last_at: string | null };
export type CaseActivity = { case_id: string; payout: PayoutInfo | null; attempts: Attempt[]; messages: Messages };

/** Decimal places of each currency's minor unit, as the gateway pays them (services/gateway/payout_fx.go minorExp). */
const MINOR_EXP: Record<string, number> = { KES: 2, GHS: 2, ZMW: 2, TZS: 2, NGN: 2, USD: 2, EUR: 2, UGX: 0, RWF: 0, XOF: 0, XAF: 0 };

/** An amount in minor units as "5,180.00 KES". A currency it does not know is shown as minor units, never guessed at. */
export function formatLocal(minor: number, currency: string): string {
  const exp = MINOR_EXP[currency];
  if (exp === undefined || !Number.isInteger(minor) || minor < 0) return `${minor} minor units of ${currency}`;
  const s = BigInt(minor).toString().padStart(exp + 1, "0");
  const whole = s.slice(0, s.length - exp).replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  return exp === 0 ? `${whole} ${currency}` : `${whole}.${s.slice(s.length - exp)} ${currency}`;
}

export type StateView = { label: string; tone: "ok" | "warn" | "bad" | "info" };

/** The provider attempt states, in plain words. "unknown" is never shown as failed: money may have moved. */
export function stateView(state: string, conflict: boolean): StateView {
  if (conflict) return { label: "The provider contradicted itself: a person must check", tone: "bad" };
  switch (state) {
    case "initiated": return { label: "Sent to the provider", tone: "info" };
    case "pending": return { label: "Waiting for the provider", tone: "warn" };
    case "confirmed": return { label: "Paid", tone: "ok" };
    case "failed": return { label: "Failed", tone: "bad" };
    case "unknown": return { label: "Outcome unknown: money may have moved, a person must check with the provider", tone: "warn" };
    default: return { label: state, tone: "info" };
  }
}

export function messagesLine(m: Messages, fmt: (iso: string) => string): string {
  if (m.total === 0) return "No texts have been sent to the applicant.";
  const last = m.last_at ? `, the last ${fmt(m.last_at)}` : "";
  return `${m.total} text${m.total === 1 ? "" : "s"} sent to the applicant (${m.last_24h} in the last 24 hours)${last}.`;
}
