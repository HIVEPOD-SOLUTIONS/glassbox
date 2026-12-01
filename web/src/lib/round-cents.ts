/**
 * Rounds a dollar amount to whole cents, half up, on the amount's shortest decimal form (the digits a
 * person would read, so 1.005 is 1.01), not on the float product x*100 (which turns 1.005 into
 * 100.49999999999999 and rounds it down). Negative amounts round away from zero. This is the same rule as
 * lib.RoundCents in Go, which the rules engine uses; both are tested against the same table, so the
 * browser preview shows exactly the cent the engine will sign.
 */
export function roundCents(x: number): number {
  if (!Number.isFinite(x) || x === 0) return x;
  const neg = x < 0;
  // JS prints the shortest round-trip form, sometimes with an exponent (1e-7, 1.5e+21): expand it
  const m = /^(\d+)(?:\.(\d+))?(?:e([+-]\d+))?$/.exec(Math.abs(x).toString());
  if (!m) return x;
  let digits = m[1] + (m[2] ?? "");
  let pointAt = m[1].length + Number(m[3] ?? 0); // digits before the decimal point
  if (pointAt < 0) {
    digits = "0".repeat(-pointAt) + digits;
    pointAt = 0;
  }
  if (digits.length < pointAt + 3) digits += "0".repeat(pointAt + 3 - digits.length);
  const centsDigits = digits.slice(0, pointAt + 2);
  let cents = BigInt(centsDigits === "" ? "0" : centsDigits);
  if (digits.charCodeAt(pointAt + 2) >= 53) cents += 1n; // the next digit is 5 or more
  const out = Number(cents) / 100;
  return neg && out !== 0 ? -out : out; // never -0
}
