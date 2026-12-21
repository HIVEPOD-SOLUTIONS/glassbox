import { describe, expect, it } from "vitest";
import { programDetail, programLabel } from "./program-label";

const rent = { id: "emergency-rent", description: "Rent arrears support for low-income households" };
const loan = {
  id: "deroyale-loan",
  description:
    "De' Royale (Ikorodu North) Cooperative Multipurpose Society Ltd (LSCS 17244): member loans, as set out in the society's Qualification for Obtained Loans. Weekly members: 12 unbroken weeks of savings.",
};

describe("programLabel", () => {
  it("uses a description that is short enough to be a name, and has no extra detail for it", () => {
    expect(programLabel(rent)).toBe("Rent arrears support for low-income households");
    expect(programDetail(rent)).toBe("");
  });

  it("replaces a long description with the id written out, and keeps the description as the detail", () => {
    expect(programLabel(loan)).toBe("Deroyale loan");
    expect(programDetail(loan)).toBe(loan.description);
  });

  it("copes with a missing description and an odd id", () => {
    expect(programLabel({ id: "deroyale_emergency" })).toBe("Deroyale emergency");
    expect(programDetail({ id: "x" })).toBe("");
    expect(programLabel({ id: "", description: "" })).toBe("Programme");
  });

  it("treats exactly the limit as short and one over as long", () => {
    expect(programLabel({ id: "a-b", description: "x".repeat(60) })).toBe("x".repeat(60));
    expect(programLabel({ id: "a-b", description: "x".repeat(61) })).toBe("A b");
  });
});
