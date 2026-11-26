// Shapes of the staff API responses the dashboard and its audit share.
export type QueueItem = { decision_id: string; case_id: string; amount: number; opened: string };
export type CaseRow = {
  case_id: string;
  program: string;
  channel: string;
  status: string;
  created_at: string;
  identity_status: string;
  outcome: string;
  amount: number;
  reason_code: string;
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
