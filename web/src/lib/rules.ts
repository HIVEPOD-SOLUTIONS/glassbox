/**
 * Browser preview of specs/rules/emergency-rent-v3.json.
 * The real decision is made server-side by the rules service evaluating the signed CEL source;
 * this mirror exists only so applicants can see what the published rule will say.
 */
export type RentFacts = {
  monthly_income_usd: number;
  arrears_months: number;
  arrears_usd: number;
  household_size: number;
};

export const RULE = {
  rule_id: "emergency-rent",
  version: 3,
  eligible: "facts.monthly_income_usd < 300.0 && facts.arrears_months >= 1",
  amount: "facts.arrears_usd < 250.0 ? facts.arrears_usd : 250.0",
  human_review_above_usd: 200,
};

export type Outcome =
  | { outcome: "approved"; amount: number; needsHuman: boolean; reason: string }
  | { outcome: "denied"; reasonCode: "income_too_high" | "no_arrears"; reason: string };

const REASONS = {
  income_too_high: "Monthly income is $300 or more, above this programme's limit.",
  no_arrears: "No rent arrears were reported, and this programme covers arrears only.",
} as const;

export function evaluateRent(f: RentFacts): Outcome {
  if (!(f.monthly_income_usd < 300)) {
    return { outcome: "denied", reasonCode: "income_too_high", reason: REASONS.income_too_high };
  }
  if (!(f.arrears_months >= 1)) {
    return { outcome: "denied", reasonCode: "no_arrears", reason: REASONS.no_arrears };
  }
  const amount = f.arrears_usd < 250 ? f.arrears_usd : 250;
  const needsHuman = amount > RULE.human_review_above_usd;
  return {
    outcome: "approved",
    amount,
    needsHuman,
    reason: needsHuman
      ? "Eligible. Amounts over $200 are checked by a named staff member before payment."
      : "Eligible. Income is under $300 a month with at least one month of arrears.",
  };
}
