import { describe, expect, it } from "vitest";
import { chainCheckSummary } from "./chain-check";

describe("chainCheckSummary", () => {
  it("says a matching payout matches, with the chain's own amount", () => {
    const s = chainCheckSummary({ configured: true, rail: "me-treasury", on_chain: true, matches: true, amount_usd: 2.37, chain_amount_cents: 237, chain_recipient: "me1r7ssfwrhreafc8fvctqewntmgf42djdk7ldhuq" });
    expect(s.tone).toBe("ok");
    expect(s.text).toBe("On chain: $2.37 to me1r7ssfwr…7ldhuq. Matches the payout record.");
  });
  it("never softens a difference or a missing record", () => {
    const d = chainCheckSummary({ configured: true, rail: "me-treasury", on_chain: true, matches: false, amount_usd: 2.37, chain_amount_cents: 238, chain_recipient: "me1abcdefghijklmnop" });
    expect(d.tone).toBe("bad");
    expect(d.text).toContain("$2.38");
    expect(d.text).toContain("$2.37 was recorded");
    expect(d.text).toContain("differ");
    expect(chainCheckSummary({ configured: true, rail: "me-treasury", on_chain: false, matches: false })).toEqual({ text: "The treasury has no record of paying this case.", tone: "bad" });
  });
  it("is informational when there is no chain or the payout was elsewhere", () => {
    expect(chainCheckSummary({ configured: false }).tone).toBe("info");
    expect(chainCheckSummary({ configured: true, rail: "simulated", on_chain: false, note: "this payout was not made on the chain rail" })).toEqual({ text: "this payout was not made on the chain rail", tone: "info" });
  });
});
