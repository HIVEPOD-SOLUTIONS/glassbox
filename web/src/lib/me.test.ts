import { describe, expect, it } from "vitest";
import { describeMeId, kycLabel, walletLabel, type MeIdStatus } from "./me";

const base: MeIdStatus = { configured: true, required: false, has_id: true, active: true, kyc_level: "KYC_LEVEL_TWO", region_id: "me_earth", qualifies: true };

describe("kycLabel", () => {
  it("names the Hub's levels and shows anything else as sent", () => {
    expect(kycLabel("KYC_LEVEL_TWO")).toBe("level 2");
    expect(kycLabel("KYC_LEVEL_NONE")).toBe("level 0");
    expect(kycLabel("KYC_LEVEL_NINE")).toBe("KYC_LEVEL_NINE");
    expect(kycLabel("TWO")).toBe("TWO");
    expect(kycLabel(undefined)).toBe("unknown level");
  });
});

describe("describeMeId", () => {
  it("says nothing when the deployment cannot look ME IDs up", () => {
    expect(describeMeId({ ...base, configured: false })).toBeNull();
  });
  it("never reads a failed lookup as 'no ME ID'", () => {
    const l = describeMeId(null)!;
    expect(l.tone).toBe("info");
    expect(l.text).toContain("could not check");
  });
  it("shows an active ME ID with its level and region", () => {
    expect(describeMeId(base)).toEqual({ tone: "ok", text: "ME ID found: active, level 2, region me_earth." });
  });
  it("is a warning only when payouts require an ME ID", () => {
    const none = { ...base, has_id: false, active: false, kyc_level: undefined, region_id: undefined, qualifies: false };
    expect(describeMeId(none)!.tone).toBe("info");
    expect(describeMeId({ ...none, required: true })!.tone).toBe("warn");
  });
  it("explains an ID that is below the required level", () => {
    const l = describeMeId({ ...base, required: true, min_kyc: "KYC_LEVEL_THREE", qualifies: false })!;
    expect(l.tone).toBe("warn");
    expect(l.text).toContain("level 3 or higher");
  });
  it("flags an inactive ID", () => {
    expect(describeMeId({ ...base, active: false, qualifies: false, required: true })!.text).toContain("not active");
  });
});

describe("sub-accounts", () => {
  const sub = { ...base, via_sub_account: true };
  it("explains that a sub-account cannot be paid when payouts need an ME ID", () => {
    const l = describeMeId({ ...sub, required: true, min_kyc: "KYC_LEVEL_ONE", qualifies: false })!;
    expect(l.tone).toBe("warn");
    expect(l.text).toContain("main ME address");
  });
  it("is only information when payouts do not need an ME ID", () => {
    const l = describeMeId(sub)!;
    expect(l.tone).toBe("info");
    expect(l.text).toContain("linked sub-account");
  });
  it("labels it for staff without calling it a plain ME ID", () => {
    const w = { state: "active", kyc_level: "KYC_LEVEL_TWO", region_id: "me_earth", via_sub_account: true } as const;
    expect(walletLabel({ has_wallet: true, wallet: { ...w, qualifies: false } })).toEqual({ tone: "warn", text: "ME ID via a sub-account, me_earth: payouts need the main address" });
    expect(walletLabel({ has_wallet: true, wallet: w }).tone).toBe("quiet");
  });
});

describe("walletLabel", () => {
  it("says there is no wallet, and never shows an address", () => {
    expect(walletLabel({})).toEqual({ tone: "quiet", text: "No wallet" });
    expect(walletLabel({ has_wallet: true })).toEqual({ tone: "quiet", text: "Wallet (ME ID not checked)" });
  });
  it("shows an active ME ID with level and region", () => {
    expect(walletLabel({ has_wallet: true, wallet: { state: "active", kyc_level: "KYC_LEVEL_TWO", region_id: "me_earth" } })).toEqual({ tone: "ok", text: "ME ID active, level 2, me_earth" });
  });
  it("warns when payouts need more than the ME ID has, or when it is not active", () => {
    expect(walletLabel({ has_wallet: true, wallet: { state: "active", kyc_level: "KYC_LEVEL_ONE", qualifies: false } }).tone).toBe("warn");
    expect(walletLabel({ has_wallet: true, wallet: { state: "inactive" } }).tone).toBe("warn");
    expect(walletLabel({ has_wallet: true, wallet: { state: "none", qualifies: false } }).tone).toBe("warn");
  });
  it("treats an unreachable Hub as unknown, never as no ME ID", () => {
    expect(walletLabel({ has_wallet: true, wallet: { state: "unknown" } }).text).toBe("ME ID could not be checked");
    expect(walletLabel({ has_wallet: true, wallet: { state: "none" } }).text).toBe("No ME ID");
  });
});
