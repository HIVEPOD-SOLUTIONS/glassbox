import { describe, expect, it } from "vitest";
import { parseAward } from "./award-amount";

describe("parseAward", () => {
  it.each([
    ["40", 40], ["40.5", 40.5], ["40.50", 40.5], ["$40", 40], [" $ 225.75 ", 225.75], ["1,250.10", 1250.1],
    ["0.01", 0.01], ["1000000000", 1_000_000_000],
  ])("accepts %s", (input, usd) => {
    expect(parseAward(input)).toEqual({ ok: true, usd });
  });

  it.each([
    "", "   ", "abc", "-5", "+5", "1e3", "0", "0.00", "0.001", "12.345", "40.", ".5", "4 0", "1000000000.01", "NaN", "Infinity",
  ])("refuses %j with a reason", (input) => {
    const r = parseAward(input);
    expect(r.ok).toBe(false);
    if (!r.ok) expect(r.message.length).toBeGreaterThan(5);
  });
});
