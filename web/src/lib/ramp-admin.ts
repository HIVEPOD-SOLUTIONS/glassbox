// Reads the float change an admin types into whole minor units, the way the API takes it.
const WHOLE = /^-?\d+(\.\d{1,2})?$/;
const ZERO_DECIMALS = new Set(["UGX", "RWF", "XOF", "XAF"]);

/** Turns what an admin typed, like "1500.50", into the whole minor units the API takes. Null if it is not an amount. */
export function toMinor(text: string, currency: string): number | null {
  const t = text.trim();
  if (!WHOLE.test(t)) return null;
  const places = ZERO_DECIMALS.has(currency) ? 0 : 2;
  const [whole, frac = ""] = t.replace("-", "").split(".");
  if (frac.length > places) return null;
  const n = Number(whole + frac.padEnd(places, "0"));
  if (!Number.isSafeInteger(n) || n === 0) return null;
  return t.startsWith("-") ? -n : n;
}
