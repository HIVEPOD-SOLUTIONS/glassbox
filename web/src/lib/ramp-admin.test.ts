import { describe, expect, it } from "vitest";
import { toMinor } from "./ramp-admin";

describe("float change amounts", () => {
  it("turns typed amounts into minor units", () => {
    expect(toMinor("1500", "KES")).toBe(150000);
    expect(toMinor("1500.5", "KES")).toBe(150050);
    expect(toMinor("-20.25", "KES")).toBe(-2025);
  });
  it("uses whole units for currencies with no minor unit", () => {
    expect(toMinor("5000", "UGX")).toBe(5000);
    expect(toMinor("5000.50", "UGX")).toBeNull();
  });
  it("refuses zero, words and too many decimals", () => {
    for (const t of ["", "0", "abc", "1.234", "1e5", "--1"]) expect(toMinor(t, "KES")).toBeNull();
  });
});
