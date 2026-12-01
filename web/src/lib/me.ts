/**
 * ME ID, as the API reports it for a wallet address (GET /v1/me-id/{address}). The API asks the ME
 * Hub's DID module and returns only the status, level and region, never the ID number or key.
 */
import { API_BASE } from "./api";
import type { WalletState } from "./staff-types";

export type MeIdStatus = {
  configured: boolean; // false: this deployment cannot look ME IDs up
  required: boolean; // payouts need an ME ID
  min_kyc?: string;
  has_id: boolean;
  active: boolean;
  kyc_level?: string;
  region_id?: string;
  via_sub_account?: boolean; // the address is an ETH-derived sub-account bound to the ME ID
  qualifies: boolean; // would a payout to this address pass the deployment's ME ID rule
};

/** null when the lookup could not be made: say so, never read it as "no ME ID". */
export async function getMeId(address: string): Promise<MeIdStatus | null> {
  try {
    const res = await fetch(`${API_BASE}/v1/me-id/${encodeURIComponent(address)}`, { cache: "no-store" });
    return res.ok ? ((await res.json()) as MeIdStatus) : null;
  } catch {
    return null;
  }
}

/** "KYC_LEVEL_TWO" -> "level 2"; anything else is shown as the Hub sent it. */
export function kycLabel(level: string | undefined): string {
  const n = ["NONE", "ONE", "TWO", "THREE", "FOUR", "FIVE"].indexOf((level ?? "").replace("KYC_LEVEL_", ""));
  return n >= 0 && (level ?? "").startsWith("KYC_LEVEL_") ? `level ${n}` : level || "unknown level";
}

export type MeIdLine = { tone: "ok" | "warn" | "info"; text: string };

/** The one line an applicant sees under the wallet field. null: nothing to say (not configured). */
export function describeMeId(s: MeIdStatus | null): MeIdLine | null {
  if (s === null) return { tone: "info", text: "We could not check this address's ME ID just now. You can still continue; we check again before paying." };
  if (!s.configured) return null;
  if (!s.has_id) {
    return {
      tone: s.required ? "warn" : "info",
      text: s.required
        ? "This address has no ME ID, and payouts here need one. Create and verify your ME ID in ME Pass, then enter the address again."
        : "No ME ID found for this address. You can still be paid, but an ME ID is how you prove who you are on the ME Network.",
    };
  }
  if (s.via_sub_account) {
    const lvl = `${kycLabel(s.kyc_level)}${s.region_id ? `, region ${s.region_id}` : ""}`;
    return s.required
      ? { tone: "warn", text: `This address is a sub-account linked to an ME ID (${lvl}). Payouts cannot be checked against a sub-account: please use your main ME address, the one your ME ID was created with.` }
      : { tone: "info", text: `ME ID found through a linked sub-account (${lvl}). If payouts ever need an ME ID, use your main ME address instead.` };
  }
  const where = s.region_id ? `, region ${s.region_id}` : "";
  if (!s.active) return { tone: s.required ? "warn" : "info", text: `This address has an ME ID that is not active${where}. Check its status in ME Pass.` };
  if (!s.qualifies) {
    return { tone: "warn", text: `ME ID found (${kycLabel(s.kyc_level)}${where}), but payouts need ${kycLabel(s.min_kyc)} or higher. Finish your identity verification in ME Pass.` };
  }
  return { tone: "ok", text: `ME ID found: active, ${kycLabel(s.kyc_level)}${where}.` };
}

/** What the staff cases table shows for a case's payout wallet. */
export function walletLabel(c: { has_wallet?: boolean; wallet?: WalletState }): { tone: "ok" | "warn" | "quiet"; text: string } {
  if (!c.has_wallet) return { tone: "quiet", text: "No wallet" };
  const w = c.wallet;
  if (!w) return { tone: "quiet", text: "Wallet (ME ID not checked)" };
  const where = w.region_id ? `, ${w.region_id}` : "";
  switch (w.state) {
    case "active":
      if (w.via_sub_account) return { tone: w.qualifies === false ? "warn" : "quiet", text: `ME ID via a sub-account${where}: payouts need the main address` };
      return w.qualifies === false
        ? { tone: "warn", text: `ME ID ${kycLabel(w.kyc_level)} is below the payout minimum` }
        : { tone: "ok", text: `ME ID active, ${kycLabel(w.kyc_level)}${where}` };
    case "inactive":
      return { tone: "warn", text: "ME ID not active" };
    case "none":
      return { tone: w.qualifies === false ? "warn" : "quiet", text: "No ME ID" };
    case "other_chain":
      return { tone: "quiet", text: "Wallet on another chain" };
    default:
      return { tone: "quiet", text: "ME ID could not be checked" };
  }
}
