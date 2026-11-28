import { describe, expect, it } from "vitest";
import { buildParams, emptyValues, formatDuration, formatMec, groupDigits, pendingChanges } from "./treasury";
import type { TreasuryActionDef, TreasuryOnChain } from "./treasury-types";

const def = (params: TreasuryActionDef["params"]): TreasuryActionDef => ({ name: "x", label: "X", description: "", timing: "", immediate: false, params });

describe("formatDuration", () => {
  it("uses the largest exact unit", () => {
    expect(formatDuration(86400)).toBe("1 day");
    expect(formatDuration(172800)).toBe("2 days");
    expect(formatDuration(7200)).toBe("2 hours");
    expect(formatDuration(90)).toBe("90 seconds");
    expect(formatDuration(0)).toBe("none");
    expect(formatDuration(null)).toBe("not set");
  });
});

describe("amounts", () => {
  it("groups digits and shows base units as MEC exactly", () => {
    expect(groupDigits("50000000")).toBe("50,000,000");
    expect(formatMec("50000000")).toBe("0.5 MEC");
    expect(formatMec("100000000")).toBe("1 MEC");
    expect(formatMec("1")).toBe("0.00000001 MEC");
    expect(formatMec("123456789012345678901")).toBe("1,234,567,890,123.45678901 MEC");
    expect(formatMec("not a number")).toBe("not a number");
  });
});

describe("buildParams", () => {
  it("sends whole numbers as digit strings and refuses anything else", () => {
    const d = def([{ name: "cap_cents", label: "Cap", kind: "uint" }, { name: "window_secs", label: "Window", kind: "uint" }]);
    expect(buildParams(d, { cap_cents: " 500000 ", window_secs: "86400" }).params).toEqual({ cap_cents: "500000", window_secs: "86400" });
    expect(buildParams(d, { cap_cents: "5.5", window_secs: "1" }).error).toMatch(/Cap must be a whole number/);
    expect(buildParams(d, { cap_cents: "", window_secs: "1" }).error).toBeTruthy();
    expect(buildParams(d, { cap_cents: "-1", window_secs: "1" }).error).toBeTruthy();
  });
  it("reads booleans, lists and required text", () => {
    const d = def([
      { name: "require", label: "Require", kind: "bool" },
      { name: "add", label: "Add", kind: "addresses" },
      { name: "pubkey", label: "Key", kind: "pubkey" },
    ]);
    expect(buildParams(d, { require: true, add: "me1a, me1b\nme1c", pubkey: " did:key:z6Mk " }).params).toEqual({ require: true, add: ["me1a", "me1b", "me1c"], pubkey: "did:key:z6Mk" });
    expect(buildParams(d, { require: false, add: "", pubkey: "k" }).params).toEqual({ require: false, pubkey: "k" }); // an empty list is left out
    expect(buildParams(d, { require: false, add: "", pubkey: "  " }).error).toMatch(/Key is required/);
  });
  it("starts forms empty", () => {
    expect(emptyValues([{ name: "a", label: "A", kind: "uint" }, { name: "b", label: "B", kind: "bool" }])).toEqual({ a: "", b: false });
  });
});

describe("pendingChanges", () => {
  it("lists only what is waiting", () => {
    const c = { pending_rules_key: null, pending_global_cap: { cap_cents: 5 }, pending_rate: null, pending_delays: null, pending_reserve: null, pending_sweep: null, pending_me_id_policy: null, pending_admin: null } as unknown as TreasuryOnChain;
    expect(pendingChanges(c)).toEqual([{ label: "Global cap", detail: '{"cap_cents":5}' }]);
  });
});
