import { describe, expect, it } from "vitest";
import { exactDecimal, isExactAmount } from "./rule-literal";

describe("exactDecimal", () => {
  it("writes the amount that was typed, never a rounded one", () => {
    expect(exactDecimal(250.25)).toBe("250.25");
    expect(exactDecimal(99.95)).toBe("99.95");
    expect(exactDecimal(299.96)).toBe("299.96");
    expect(exactDecimal(0.1)).toBe("0.1");
    expect(exactDecimal(19.99)).toBe("19.99");
  });
  it("writes whole amounts as CEL doubles", () => {
    expect(exactDecimal(300)).toBe("300.0");
    expect(exactDecimal(0)).toBe("0.0");
    expect(exactDecimal(250)).toBe("250.0");
  });
  it("round-trips: the literal parses back to exactly the typed number", () => {
    for (const n of [0.01, 0.07, 1.1, 12.34, 250.25, 299.96, 1234.56, 99999.99, 999999999.99]) {
      expect(Number(exactDecimal(n))).toBe(n);
    }
  });
  it("refuses what it cannot write exactly, instead of altering it", () => {
    for (const n of [250.255, 0.001, 1e21, 1e9, -1, NaN, Infinity]) {
      expect(() => exactDecimal(n)).toThrow();
      expect(isExactAmount(n)).toBe(false);
    }
  });
});
