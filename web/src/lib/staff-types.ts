// Shapes of the staff API responses the dashboard and its audit share.
export type QueueItem = { decision_id: string; case_id: string; amount: number; opened: string; /** An earlier approved case of the same person, when this one is held for that reason. */ repeat_of?: string; /** How many proof-of-need documents the applicant attached. */ evidence?: number };
export type CaseRow = {
  /** How many proof-of-need documents the applicant attached. */
  evidence?: number;
  case_id: string;
  program: string;
  channel: string;
  status: string;
  created_at: string;
  identity_status: string;
  outcome: string;
  amount: number;
  reason_code: string;
  /** Whether the recipient gave a payout wallet. The address itself is never sent to staff. */
  has_wallet?: boolean;
  /** An earlier approved case of the same person (same phone or payout address) within the repeat window. */
  repeat_of?: string;
  /** Where the wallet's ME ID stands; absent when there is no wallet or ME ID lookup is off. */
  wallet?: WalletState;
};
export type WalletState = {
  state: "none" | "inactive" | "active" | "unknown" | "other_chain";
  kyc_level?: string;
  region_id?: string;
  via_sub_account?: boolean;
  /** Only when this deployment requires an ME ID for payouts. */
  qualifies?: boolean;
};
export type Appeal = {
  id: string;
  case_id: string;
  status: string;
  opened_at: string;
  reason: string;
  outcome: string;
  decision_reason_code: string;
};
