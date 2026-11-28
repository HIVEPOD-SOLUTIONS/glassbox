export type TreasuryParam = { name: string; label: string; kind: "text" | "uint" | "bool" | "address" | "addresses" | "pubkey"; help?: string };

export type TreasuryActionDef = {
  name: string;
  label: string;
  description: string;
  timing: string;
  immediate: boolean;
  params: TreasuryParam[];
};

export type TreasuryActionStatus = "pending" | "executing" | "executed" | "failed" | "unconfirmed" | "rejected";

export type TreasuryActionRow = {
  id: string;
  action: string;
  label: string;
  params: Record<string, unknown>;
  msg: unknown;
  status: TreasuryActionStatus;
  requested_by: { id: string; name: string };
  requested_at: string;
  note?: string;
  decided_by?: { id: string; name: string };
  decided_at?: string;
  tx_hash?: string;
  error?: string;
  immediate: boolean;
};

/** The treasury contract's configuration as `GET /v1/treasury/chain` relays it. Fields the contract adds later are ignored. */
export type TreasuryOnChain = {
  denom: string;
  admin: string | null;
  pausers: string[];
  paused: boolean;
  units_per_cent: string;
  delay_secs: number;
  sweep_delay_secs: number;
  global_cap_cents: number | null;
  global_window_secs: number;
  max_rate_change_bps: number;
  reserve: string | null;
  require_me_id: boolean;
  min_kyc: number;
  pending_rules_key: unknown;
  pending_sweep: unknown;
  pending_global_cap: unknown;
  pending_rate: unknown;
  pending_reserve: unknown;
  pending_delays: unknown;
  pending_me_id_policy: unknown;
  pending_admin: unknown;
};

export type TreasuryChainStatus =
  | { configured: false }
  | {
      configured: true;
      contract: string;
      can_sign: boolean;
      controls_enabled: boolean;
      require_second_approver: boolean;
      signer_address?: string;
      signer_is_admin?: boolean;
      config: TreasuryOnChain;
      balance?: { denom: string; amount: string };
      global_spent?: { spent_cents: number; cap_cents?: number | null; window_secs?: number };
    };
