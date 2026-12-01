/**
 * The exact decimal literal a rule's CEL gets for an amount the person typed. The rule builder used
 * `toFixed(1)`, which turned 250.25 into "250.3": the published award cap was not the one on the
 * screen, and every case could be over-paid by 5 cents (or eligibility moved for an income limit).
 * An amount that cannot be written exactly (more than two decimals, not finite, absurdly large or
 * in exponent form) is refused instead of altered.
 */
export function exactDecimal(n: number): string {
  if (!Number.isFinite(n) || n < 0 || n >= 1e9) throw new Error("an amount must be between 0 and 1,000,000,000");
  if (Math.abs(n * 100 - Math.round(n * 100)) > 1e-6) throw new Error("an amount can have at most two decimals");
  return Number.isInteger(n) ? n.toFixed(1) : String(n);
}

/** Whether exactDecimal accepts it (for form validation). */
export function isExactAmount(n: number): boolean {
  try {
    exactDecimal(n);
    return true;
  } catch {
    return false;
  }
}
