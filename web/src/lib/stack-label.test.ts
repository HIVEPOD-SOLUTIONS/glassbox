import { describe, expect, it } from "vitest";
import { stackLabel } from "./stack-label";

describe("stackLabel", () => {
  it("shows nothing when the API did not say", () => {
    expect(stackLabel(null)).toBeNull();
    expect(stackLabel(undefined)).toBeNull();
  });
  it("is live when nothing is simulated", () => {
    expect(stackLabel([])).toMatchObject({ text: "Live", live: true });
  });
  it("names what is still simulated", () => {
    const l = stackLabel(["payouts", "anchoring"]);
    expect(l).toMatchObject({ text: "Dev stack", live: false });
    expect(l?.title).toContain("payouts, anchoring");
  });
});

import { roleLabel } from "./stack-label";
describe("roleLabel", () => {
  it("reads like a person said it", () => {
    expect(roleLabel("program_lead")).toBe("Programme lead");
    expect(roleLabel("admin")).toBe("Admin");
    expect(roleLabel("some_new_role")).toBe("some new role");
  });
});
