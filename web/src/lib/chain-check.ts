/** The API's answer to GET /v1/cases/{id}/chain-check. */
export type ChainCheck = {
  configured: boolean;
  case_id?: string;
  status?: string;
  rail?: string;
  amount_usd?: number;
  tx_ref?: string | null;
  on_chain?: boolean;
  matches?: boolean;
  chain_amount_cents?: number;
  chain_recipient?: string;
  note?: string;
};

const usd = (cents: number) => `$${(cents / 100).toFixed(2)}`;

/** One sentence for the dashboard, and whether it is good news. A mismatch or a missing record is never softened. */
export function chainCheckSummary(c: ChainCheck): { text: string; tone: "ok" | "bad" | "info" } {
  if (!c.configured) return { text: "This server is not connected to a chain.", tone: "info" };
  if (c.rail && c.rail !== "me-treasury") return { text: c.note ?? "This payout was not made on the chain rail.", tone: "info" };
  if (!c.on_chain) return { text: "The treasury has no record of paying this case.", tone: "bad" };
  const chainAmt = typeof c.chain_amount_cents === "number" ? usd(c.chain_amount_cents) : "an unreadable amount";
  const rcpt = c.chain_recipient ? ` to ${c.chain_recipient.slice(0, 10)}…${c.chain_recipient.slice(-6)}` : "";
  if (c.matches) return { text: `On chain: ${chainAmt}${rcpt}. Matches the payout record.`, tone: "ok" };
  const row = typeof c.amount_usd === "number" ? `$${c.amount_usd.toFixed(2)}` : "the payout record";
  return { text: `On chain: ${chainAmt}${rcpt}, but ${row} was recorded. They differ.`, tone: "bad" };
}
