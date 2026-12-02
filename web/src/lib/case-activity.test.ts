import { describe, expect, it } from "vitest";
import { formatLocal, messagesLine, stateView } from "./case-activity";

describe("formatLocal", () => {
  it("writes minor units exactly, with the currency's own decimals", () => {
    expect(formatLocal(518000, "KES")).toBe("5,180.00 KES");
    expect(formatLocal(5, "KES")).toBe("0.05 KES");
    expect(formatLocal(0, "GHS")).toBe("0.00 GHS");
    expect(formatLocal(123456789, "NGN")).toBe("1,234,567.89 NGN");
    expect(formatLocal(23700, "UGX")).toBe("23,700 UGX"); // no decimals in UGX
    expect(formatLocal(999, "XOF")).toBe("999 XOF");
  });
  it("never guesses an unknown currency or a bad number", () => {
    expect(formatLocal(1500, "ZZZ")).toBe("1500 minor units of ZZZ");
    expect(formatLocal(-5, "KES")).toBe("-5 minor units of KES");
    expect(formatLocal(1.5, "KES")).toBe("1.5 minor units of KES");
  });
});

describe("stateView", () => {
  it("never calls an unknown outcome failed", () => {
    const u = stateView("unknown", false);
    expect(u.tone).toBe("warn");
    expect(u.label).toContain("money may have moved");
    expect(stateView("failed", false)).toEqual({ label: "Failed", tone: "bad" });
    expect(stateView("confirmed", false).tone).toBe("ok");
  });
  it("puts a contradiction above whatever state it has", () => {
    for (const s of ["confirmed", "failed", "unknown", "pending"]) expect(stateView(s, true).tone).toBe("bad");
    expect(stateView("confirmed", true).label).toContain("contradicted");
  });
  it("shows a state it does not know as it is", () => {
    expect(stateView("weird", false)).toEqual({ label: "weird", tone: "info" });
  });
});

describe("messagesLine", () => {
  const fmt = (s: string) => `at ${s}`;
  it("counts without personal data", () => {
    expect(messagesLine({ total: 0, last_24h: 0, last_at: null }, fmt)).toBe("No texts have been sent to the applicant.");
    expect(messagesLine({ total: 1, last_24h: 1, last_at: "T" }, fmt)).toBe("1 text sent to the applicant (1 in the last 24 hours), the last at T.");
    expect(messagesLine({ total: 3, last_24h: 2, last_at: "T" }, fmt)).toBe("3 texts sent to the applicant (2 in the last 24 hours), the last at T.");
  });
});
