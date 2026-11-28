import type { TreasuryActionDef, TreasuryOnChain, TreasuryParam } from "./treasury-types";

/** "86400" -> "1 day", "0" -> "none". Exact for whole units, otherwise falls back to seconds. */
export function formatDuration(secs: number | null | undefined): string {
  if (secs === null || secs === undefined) return "not set";
  if (secs === 0) return "none";
  const units: [number, string][] = [[86400, "day"], [3600, "hour"], [60, "minute"]];
  for (const [n, name] of units) {
    if (secs % n === 0) {
      const v = secs / n;
      return `${v} ${name}${v === 1 ? "" : "s"}`;
    }
  }
  return `${secs} seconds`;
}

/** Whole-number string with thousands separators, without going through floating point. */
export function groupDigits(digits: string): string {
  return digits.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
}

/** Base units of an 8-decimal coin as "0.5 MEC" (exact, no rounding). */
export function formatMec(baseUnits: string): string {
  if (!/^\d+$/.test(baseUnits)) return baseUnits;
  const padded = baseUnits.padStart(9, "0");
  const whole = padded.slice(0, -8).replace(/^0+(?=\d)/, "");
  const frac = padded.slice(-8).replace(/0+$/, "");
  return `${groupDigits(whole)}${frac ? "." + frac : ""} MEC`;
}

export type FormValues = Record<string, string | boolean>;

/**
 * Turns what the person typed into the parameters the API validates. Numbers go as digit strings (a JSON number above 2^53 would
 * already be wrong), lists are split on commas, spaces and newlines, and an empty optional list is left out. The server validates
 * everything again: this only gets the shapes right and refuses what cannot be sent at all.
 */
export function buildParams(def: TreasuryActionDef, values: FormValues): { params: Record<string, unknown>; error?: string } {
  const params: Record<string, unknown> = {};
  for (const p of def.params) {
    const raw = values[p.name];
    switch (p.kind) {
      case "bool":
        params[p.name] = raw === true;
        break;
      case "uint": {
        const s = String(raw ?? "").trim();
        if (!/^\d+$/.test(s)) return { params, error: `${p.label} must be a whole number` };
        params[p.name] = s;
        break;
      }
      case "addresses": {
        const list = String(raw ?? "").split(/[\s,]+/).filter(Boolean);
        if (list.length) params[p.name] = list;
        break;
      }
      default: {
        const s = String(raw ?? "").trim();
        if (!s) return { params, error: `${p.label} is required` };
        params[p.name] = s;
      }
    }
  }
  return { params };
}

export function emptyValues(params: TreasuryParam[]): FormValues {
  return Object.fromEntries(params.map((p) => [p.name, p.kind === "bool" ? false : ""]));
}

/** The pending changes on the treasury, as one line each. A pending field is null when nothing is waiting. */
export function pendingChanges(c: TreasuryOnChain): { label: string; detail: string }[] {
  const out: { label: string; detail: string }[] = [];
  const add = (label: string, v: unknown) => {
    if (v !== null && v !== undefined) out.push({ label, detail: JSON.stringify(v) });
  };
  add("Rules key", c.pending_rules_key);
  add("Global cap", c.pending_global_cap);
  add("Payout rate", c.pending_rate);
  add("Delays", c.pending_delays);
  add("Reserve address", c.pending_reserve);
  add("Sweep", c.pending_sweep);
  add("ME ID policy", c.pending_me_id_policy);
  add("Admin hand-over", c.pending_admin);
  return out;
}

export const STATUS_LABEL: Record<string, string> = {
  pending: "Waiting for approval",
  executing: "Sending",
  executed: "Done on chain",
  failed: "Failed, nothing changed",
  unconfirmed: "Sent, not confirmed yet",
  rejected: "Declined",
};
