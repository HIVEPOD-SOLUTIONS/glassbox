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
  /** Hub region ids the treasury pays (lower case); empty or absent means any region. */
  allowed_regions?: string[];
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
      /** The code the treasury runs and who may migrate it (its CosmWasm admin); absent when the node did not answer. */
      contract_info?: { code_id: number; admin: string; label?: string };
      contract_info_error?: string;
      /** Whether the treasury's own admin is the multisig this server knows about (ME_MULTISIG_CONTRACT). Absent with no multisig. */
      admin_is_multisig?: boolean;
      multisig?: MultisigState;
      balance?: { denom: string; amount: string };
      global_spent?: { spent_cents: number; cap_cents?: number | null; window_secs?: number };
    };

export type MultisigState = {
  contract: string;
  info?: { code_id: number; admin: string; label?: string };
  threshold?: unknown;
  voters?: unknown;
  proposals?: unknown;
  errors?: string[];
};

/** What POST /v1/treasury/multisig-command returns: the exact message and the commands a member runs. Nothing is sent. */
export type MultisigCommand = {
  action: string;
  label: string;
  timing: string;
  immediate: boolean;
  message: unknown;
  multisig: string;
  treasury: string;
  commands: string[];
  note: string;
};
