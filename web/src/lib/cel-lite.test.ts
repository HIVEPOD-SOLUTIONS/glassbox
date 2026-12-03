import { describe, expect, it } from "vitest";
import { CelUnsupported, evalCel, factsUsed, parseCel, previewRule } from "./cel-lite";

// specs/rules/emergency-rent-v3.json, as the rule builder writes it
const RENT = {
  eligible: "facts.monthly_income_usd < 300.0 && facts.arrears_months >= 1",
  amount: "facts.arrears_usd < 250.0 ? facts.arrears_usd : 250.0",
  reasons: {
    income_too_high: "!(facts.monthly_income_usd < 300.0)",
    no_arrears: "!(facts.arrears_months >= 1)",
  },
  reason_texts: { eligible: "Eligible.", income_too_high: "Income too high.", no_arrears: "No arrears." },
  human_review_above_usd: 200,
};

const facts = (income: number, months: number, owed: number) => ({ monthly_income_usd: income, arrears_months: months, arrears_usd: owed, household_size: 3 });

describe("previewRule on the rent rule", () => {
  it("approves with the arrears amount", () => {
    expect(previewRule(RENT, facts(120, 2, 180))).toEqual({ status: "eligible", amount: 180, needsHuman: false, reason: "Eligible." });
  });

  it("caps the award and flags staff review above the threshold", () => {
    expect(previewRule(RENT, facts(120, 2, 900))).toMatchObject({ status: "eligible", amount: 250, needsHuman: true });
  });

  it("uses the first matching reason, in sorted order like the service", () => {
    expect(previewRule(RENT, facts(400, 0, 0))).toMatchObject({ status: "not_eligible", reasonCode: "income_too_high", reason: "Income too high." });
    expect(previewRule(RENT, facts(100, 0, 0))).toMatchObject({ status: "not_eligible", reasonCode: "no_arrears" });
  });

  it("treats the limit as strict: $300 is not under $300", () => {
    expect(previewRule(RENT, facts(300, 1, 50)).status).toBe("not_eligible");
    expect(previewRule(RENT, facts(299.99, 1, 50)).status).toBe("eligible");
  });

  it("asks only for the facts the eligibility test needs before saying no", () => {
    expect(previewRule(RENT, { monthly_income_usd: 500, arrears_months: 1 })).toMatchObject({ status: "not_eligible" });
    expect(previewRule(RENT, { monthly_income_usd: 100 })).toEqual({ status: "unknown", missing: ["arrears_months"], why: "Some answers are missing." });
    expect(previewRule(RENT, { monthly_income_usd: 100, arrears_months: 2 })).toMatchObject({ status: "unknown", missing: ["arrears_usd"] });
  });

  it("rounds the award to cents", () => {
    expect(previewRule({ ...RENT, amount: "facts.arrears_usd / 3.0" }, facts(10, 1, 100))).toMatchObject({ amount: 33.33 });
  });

  it("gives no award when the amount is zero", () => {
    expect(previewRule(RENT, facts(10, 1, 0))).toMatchObject({ status: "not_eligible", reasonCode: "no_amount" });
  });
});

describe("the evaluator stays inside its subset", () => {
  it("follows CEL precedence", () => {
    expect(evalCel(parseCel("1 + 2 * 3 == 7 && !(2 > 3) || false"), {})).toBe(true);
    expect(evalCel(parseCel("true ? 1 : false ? 2 : 3"), {})).toBe(1);
    expect(evalCel(parseCel("-facts.x + 10"), { x: 4 })).toBe(6);
  });

  it("lists the facts a rule reads", () => {
    expect(factsUsed(parseCel(RENT.amount))).toEqual(["arrears_usd"]);
  });

  it.each([
    "size(facts.name) > 3",
    'facts.country == "NG"',
    "facts.tags.exists(t, t == 1)",
    "facts.a in [1, 2]",
    "other.value > 1",
    "facts.constructor",
    "facts.__proto__.x",
    "1 +",
    "(1",
  ])("refuses %s", (src) => {
    expect(() => evalCel(parseCel(src), {})).toThrow();
  });

  it("never reads inherited properties", () => {
    expect(() => evalCel(parseCel("facts.toString"), {})).toThrow(/missing fact/);
  });

  it("refuses runaway input", () => {
    expect(() => parseCel("(".repeat(100) + "1" + ")".repeat(100))).toThrow(CelUnsupported);
    expect(() => parseCel("1+".repeat(1500) + "1")).toThrow(CelUnsupported);
  });

  it("reports an unsupported rule as one it can't check, not as a refusal", () => {
    expect(previewRule({ ...RENT, eligible: "size(facts.x) > 1" }, facts(1, 1, 1))).toMatchObject({ status: "unknown", missing: [] });
  });
});

describe("the rule's ceiling", () => {
  const rule = { eligible: "true", amount: "facts.owed", human_review_above_usd: 100, max_award_usd: 150 };
  it("caps the preview the way the server caps the award", () => {
    expect(previewRule(rule, { owed: 900 })).toMatchObject({ status: "eligible", amount: 150, needsHuman: true });
    expect(previewRule(rule, { owed: 80 })).toMatchObject({ status: "eligible", amount: 80, needsHuman: false });
  });
  it("leaves a rule with no ceiling alone", () => {
    expect(previewRule({ ...rule, max_award_usd: undefined }, { owed: 900 })).toMatchObject({ amount: 900 });
  });
});
