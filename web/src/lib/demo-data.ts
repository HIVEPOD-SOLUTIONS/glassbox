/**
 * Sample data until the API and log services are running. Every value here is labelled as sample in the UI.
 * Replace these accessors with calls to API_URL / LOG_URL; keep the shapes.
 */
import records from "./demo-records.json";

export type LogRecord = {
  v: number;
  type: string;
  ts: string;
  charity: string;
  subject: string;
  body: Record<string, unknown>;
  prev?: string;
  signer: string;
  sig: string;
};

export type LogEntry = { index: number; leaf_hash: string; record: LogRecord };

export const LOG: LogEntry[] = records as LogEntry[];

export const CHECKPOINT = {
  size: 8,
  root: "sha256:aa11bb22cc33dd44ee55ff66aa11bb22cc33dd44ee55ff66aa11bb22cc33dd44",
  anchored: { chain: "ME testnet", tx: "DEMO-TX-anchor-0001", atIndex: 7 },
};

/** Tracking token -> the log indexes that make up that donor's chain. */
const TRACKING: Record<string, { donation: number; amount: number; program: string; indexes: number[] }> = {
  demo: { donation: 2, amount: 500, program: "Emergency rent support", indexes: [2, 3, 5, 7] },
};

export function getTracking(token: string) {
  const t = TRACKING[token];
  if (!t) return null;
  const entries = t.indexes.map((i) => LOG[i]);
  const paidOut = entries
    .filter((e) => e.record.type === "payout.sent")
    .reduce((sum, e) => sum + Number(e.record.body.amount), 0);
  return { ...t, entries, paidOut };
}

export const TREASURY = { balance: 320, donated: 500, paidOut: 180 };

export const DELEGATIONS = [
  {
    id: "dlg_01JFPAYOUT",
    agent: "Payout agent",
    did: "did:key:z6MkDemoPayoutAgent",
    tools: ["treasury.pay"],
    perTx: 250,
    perPeriod: 5000,
    periodLabel: "7 days",
    spent: 180,
    expires: "2026-12-02T09:05:00Z",
  },
  {
    id: "dlg_01JFINTAKE",
    agent: "Intake agent",
    did: "did:key:z6MkDemoIntakeAgent",
    tools: ["sms.send", "application.read", "facts.save_draft"],
    perTx: 0,
    perPeriod: 0,
    periodLabel: "",
    spent: 0,
    expires: "2026-12-02T09:05:00Z",
  },
];

export const REVIEW_QUEUE = [
  { caseId: "case_01JFAREVIEW", amount: 240, reason: "Over the $200 review threshold", opened: "2026-12-05T12:40:00Z" },
];
