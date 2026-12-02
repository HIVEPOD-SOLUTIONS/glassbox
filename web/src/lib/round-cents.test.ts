import { describe, expect, it } from "vitest";
import { roundCents } from "./round-cents";

// The same table is in lib/roundcents_test.go: the engine and this preview must round every amount
// to the same cent.
const cases: [number, number][] = [
  [1.005, 1.01], [2.675, 2.68], [1.0049999, 1.0], [0.1 + 0.2, 0.3], [285.00000000000006, 285],
  [249.995, 250], [0.004, 0], [0.005, 0.01], [1e-7, 0], [123456789.125, 123456789.13], [100, 100],
  [4.35, 4.35], [19.99, 19.99], [0.285 * 1000, 285], [1.015, 1.02], [8.345, 8.35], [0, 0],
  [-1.005, -1.01], [-0.004, 0],
];

describe("roundCents", () => {
  it.each(cases)("rounds %d to %d", (input, want) => {
    expect(roundCents(input)).toBeCloseTo(want, 9);
    expect(Object.is(roundCents(input), -0)).toBe(false);
  });
  it("leaves non-finite numbers alone and fixes every whole-cent amount", () => {
    expect(roundCents(Number.NaN)).toBeNaN();
    expect(roundCents(Infinity)).toBe(Infinity);
    const moved: number[] = [];
    for (let c = 0; c <= 200000; c++) {
      const x = c / 100;
      if (roundCents(x) !== x) moved.push(x); // one assertion at the end: 200,000 expect() calls took half a minute
    }
    expect(moved).toEqual([]);
  });
  it("handles exponent forms", () => {
    expect(roundCents(1.5e-9)).toBe(0);
    expect(roundCents(5e-3)).toBe(0.01);
    expect(roundCents(1.234e21)).toBe(1.234e21);
  });
});
