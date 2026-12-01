/**
 * Reads the amount a staff member types to overturn an appeal. It is checked here, before anything is
 * sent, by the same rule the API applies (a whole number of cents from one cent to a billion dollars):
 * "12.345", "-5", "1e3", "abc" and "0" are refused with a reason a person can act on, never rounded.
 */
export type AwardAmount = { ok: true; usd: number } | { ok: false; message: string };

export const MAX_AWARD_USD = 1_000_000_000;

export function parseAward(input: string): AwardAmount {
  const s = input.trim().replace(/^\$\s*/, "").replace(/,/g, "");
  if (s === "") return { ok: false, message: "Enter the amount to award." };
  if (!/^\d+(\.\d+)?$/.test(s)) return { ok: false, message: "Use digits and a decimal point only, like 40 or 40.50." };
  if (/\.\d{3,}/.test(s)) return { ok: false, message: "An amount can have at most two decimals (whole cents)." };
  const usd = Number(s);
  if (!Number.isFinite(usd) || usd < 0.01) return { ok: false, message: "The amount must be at least $0.01." };
  if (usd > MAX_AWARD_USD) return { ok: false, message: "The amount is too large." };
  return { ok: true, usd };
}
