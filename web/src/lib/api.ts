/**
 * Client for the Glassbox API and log services. Server components call them from the Next server
 * (API_URL / LOG_URL, which may be internal hostnames); browsers use the NEXT_PUBLIC_ ones.
 * Reads return null when a service is unreachable so a page can say so instead of crashing.
 */
import type { LogEntry } from "./demo-data";

const isServer = typeof window === "undefined";
export const API_BASE =
  (isServer ? process.env.API_URL : undefined) ?? process.env.NEXT_PUBLIC_API_URL ?? "http://localhost:8080";
export const LOG_BASE =
  (isServer ? process.env.LOG_URL : undefined) ?? process.env.NEXT_PUBLIC_LOG_URL ?? "http://localhost:8081";

/** The anchor service answers for what a chain holds (GET /chain/{tx}); browsers ask it directly. */
export const ANCHOR_BASE = process.env.NEXT_PUBLIC_ANCHOR_URL ?? "http://localhost:8083";

export class ApiError extends Error {
  constructor(
    message: string,
    public status: number,
  ) {
    super(message);
  }
}

export async function get<T>(base: string, path: string): Promise<T | null> {
  try {
    const res = await fetch(base + path, { cache: "no-store" });
    if (!res.ok) return null;
    return (await res.json()) as T;
  } catch {
    return null;
  }
}

/** Throws ApiError with the service's own message, which is written to be shown to people. */
export async function send<T>(path: string, body: unknown, headers: Record<string, string> = {}): Promise<T> {
  let res: Response;
  try {
    res = await fetch(API_BASE + path, {
      method: "POST",
      headers: { "Content-Type": "application/json", ...headers },
      body: JSON.stringify(body ?? {}),
    });
  } catch {
    throw new ApiError("Could not reach the Glassbox service. Please try again.", 0);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(data.error ?? `Request failed (${res.status})`, res.status);
  return data as T;
}

/** How an applicant is reached about their case (GET/POST /v1/applications/{id}/notifications). */
export type NotificationSettings = {
  /** Texts are on (and there is a phone number to text). */
  sms: boolean;
  /** Email is on (and there is an address to write to). */
  email: boolean;
  has_phone: boolean;
  has_email: boolean;
  /** Masked, enough to recognise the contact: the full values never come back. */
  phone_hint?: string;
  email_hint?: string;
};

/** The change request: omit what stays the same. An empty email_address removes the address. */
export type NotificationChange = { sms?: boolean; email?: boolean; email_address?: string };

/** Authenticated read (the case's own access code); throws ApiError with the service's message. */
export async function getWithToken<T>(path: string, token: string): Promise<T> {
  let res: Response;
  try {
    res = await fetch(API_BASE + path, { cache: "no-store", headers: { "X-Access-Token": token } });
  } catch {
    throw new ApiError("Could not reach the Glassbox service. Please try again.", 0);
  }
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(data.error ?? `Request failed (${res.status})`, res.status);
  return data as T;
}

export const getNotifications = (caseId: string, token: string) =>
  getWithToken<NotificationSettings>(`/v1/applications/${encodeURIComponent(caseId)}/notifications`, token);

export const saveNotifications = (caseId: string, token: string, change: NotificationChange) =>
  send<NotificationSettings>(`/v1/applications/${encodeURIComponent(caseId)}/notifications`, change, { "X-Access-Token": token });

/** A document an applicant attached to show why they need help (GET /v1/applications/{id}/evidence). */
export type EvidenceItem = { id: string; name: string; content_type: string; size: number; added_at?: string };
export type EvidenceList = { items: EvidenceItem[]; max_files: number; max_bytes: number };

/** The same limits the API enforces; checking first saves reading a file we know will be refused. */
export const EVIDENCE_MAX_BYTES = 5 * 1024 * 1024;
const EVIDENCE_NAME = /\.(pdf|png|jpe?g)$/i;

/** A plain-language reason this file cannot be attached, or "" when it can. */
export function evidenceFileProblem(file: { name: string; size: number }): string {
  if (file.size > EVIDENCE_MAX_BYTES) return "That file is over 5 MB. Please choose a smaller one.";
  if (file.size === 0) return "That file is empty.";
  if (!EVIDENCE_NAME.test(file.name)) return "Please choose a PDF, PNG or JPEG file.";
  return "";
}

/** Standard base64 of some bytes, built in slices so a large file never becomes one huge argument list. */
export function bytesToBase64(bytes: Uint8Array): string {
  let bin = "";
  const step = 0x8000;
  for (let i = 0; i < bytes.length; i += step) {
    bin += String.fromCharCode.apply(null, Array.from(bytes.subarray(i, i + step)));
  }
  return btoa(bin);
}

export const evidencePath = (caseId: string, id?: string, action?: string) =>
  `/v1/applications/${encodeURIComponent(caseId)}/evidence${id ? `/${encodeURIComponent(id)}` : ""}${action ? `/${action}` : ""}`;

export const listEvidence = (caseId: string, token: string) => getWithToken<EvidenceList>(evidencePath(caseId), token);

export async function addEvidence(caseId: string, token: string, file: File): Promise<EvidenceItem> {
  const problem = evidenceFileProblem(file);
  if (problem) throw new ApiError(problem, 400);
  const data = bytesToBase64(new Uint8Array(await file.arrayBuffer()));
  return send<EvidenceItem>(evidencePath(caseId), { name: file.name, data }, { "X-Access-Token": token });
}

export const removeEvidence = (caseId: string, token: string, id: string) =>
  send<unknown>(evidencePath(caseId, id, "remove"), {}, { "X-Access-Token": token });

export type Treasury = {
  donated: number;
  paid_out: number;
  balance: number;
  programs: { id: string; donated: number; paid_out: number; balance: number }[];
  /** What the treasury contract holds right now, read from the chain. Absent when the chain cannot be asked. */
  on_chain?: { asset: string; contract: string; units: string; balance: number } | null;
};
/** The JSON Schema subset fact schemas use (specs/facts/*.json). */
export type FactSchema = {
  required?: string[];
  properties?: Record<string, { type?: string; minimum?: number; maximum?: number; title?: string; description?: string; enum?: string[] }>;
};
export type Program = {
  id: string;
  description: string;
  rule: string;
  human_review_above_usd: number;
  /** An admin let donors approve a payment to this programme with an email code instead of a passkey (donor accounts). */
  donor_email_otp?: boolean;
  /** The questions this programme asks. Older API versions leave it out. */
  facts_schema?: FactSchema;
};
export type PublishedRule = {
  id: string;
  rule_id: string;
  version: number;
  status: "published" | "retired";
  /** The version deciding today: the newest published one that has taken effect. */
  in_effect?: boolean;
  /** Published for a later date; changes nothing yet. */
  scheduled?: boolean;
  approved_by: string;
  sig: string;
  log_index: number | null;
  source_hash: string;
  rule: {
    rule_id: string;
    version: number;
    description: string;
    eligible: string;
    amount: string;
    reasons: Record<string, string>;
    reason_texts?: Record<string, string>;
    facts_schema?: string;
    human_review_above_usd: number;
    /** The most this rule may award to one case (rules published before it existed have none). */
    max_award_usd?: number;
    approved_by?: string;
    effective_from: string;
  };
};
export type Checkpoint = {
  log_id: string;
  size: number;
  root: string;
  ts: string;
  signer: string;
  sig: string;
  signed_note: string;
};
export type Decision = {
  id: string;
  case_id: string;
  outcome: "approved" | "denied";
  amount: number;
  reason_code: string;
  reason_text: string;
  needs_human: boolean;
  log_index: number | null;
};
export type SignedApproval = {
  case_id: string;
  approval: {
    case_id: string;
    amount_usd: number;
    recipient_commitment: string;
    decision_leaf: string;
    expires: string;
    sig: string;
  };
};
export type Tracking = {
  donation: { id: string; program: string; currency: string; amount: number; created_at: string };
  paid_out: number;
  entries: LogEntry[];
  anchor: LogEntry | null;
  approvals?: SignedApproval[];
};
export type Charity = { id: string; name: string; root_did: string; rules_did: string; api_did: string; chain_payouts?: boolean; /** The message reader is set up, so the Apply page may offer to pre-fill facts. */ intake?: boolean; /** Parts of this deployment that are still simulated; empty means none. Absent from an older API. */ simulated?: string[] };
export type ConsistencyProof = { from: number; to: number; from_root: string; to_root: string; proof: string[] };

export const getTreasury = () => get<Treasury>(API_BASE, "/v1/treasury");
export const getPrograms = () => get<Program[]>(API_BASE, "/v1/programs");
export const getRules = () => get<PublishedRule[]>(API_BASE, "/v1/rules");
export const getTracking = (token: string) => get<Tracking>(API_BASE, `/track/${encodeURIComponent(token)}`);
export const getCharity = () => get<Charity>(API_BASE, "/v1/charity");
/** What the reader found in an applicant's own words (POST /v1/intake/suggest). `facts` holds only what it found; `missing` is the rest. */
export type IntakeSuggestion = { facts: Record<string, number>; missing: string[]; reader: string };
export const suggestFacts = (text: string) => send<IntakeSuggestion>("/v1/intake/suggest", { text });
export const getCheckpoint = () => get<Checkpoint>(LOG_BASE, "/checkpoint");

/** What this deployment runs on (GET /v1/network): the chain, its contracts and a live read of its latest block. `chain` is null when none is configured. */
export type NetworkInfo = {
  payout_rail: string;
  anchor_chain: string;
  chain: null | {
    chain_id: string;
    rest_url: string;
    contracts: { role: string; address: string }[];
    reachable: boolean;
    height?: number;
    block_time?: string;
    checked_at: string;
  };
};
export const getNetwork = () => get<NetworkInfo>(API_BASE, "/v1/network");
export const getEntry = (i: number) => get<LogEntry>(LOG_BASE, `/v1/entries/${i}`);

const ENTRIES_PAGE = 500;

/**
 * Every entry of one type from index `from` to the end of the log, oldest first. The log answers `limit` MATCHES, scanning forward from `from`
 * (services/log/store.go, List), so a page is full only when it holds `limit` of them, and the next one starts after its last.
 */
async function entriesOfType(type: string, from: number): Promise<LogEntry[] | null> {
  const out: LogEntry[] = [];
  let f = from;
  for (;;) {
    const res = await get<{ entries: LogEntry[] }>(LOG_BASE, `/v1/entries?from=${f}&limit=${ENTRIES_PAGE}&type=${encodeURIComponent(type)}`);
    if (!res) return out.length ? out : null;
    out.push(...res.entries);
    if (res.entries.length < ENTRIES_PAGE) return out;
    f = res.entries[res.entries.length - 1].index + 1;
  }
}

/**
 * Newest-first window of the log. With a type it is the newest `n` records OF THAT TYPE: it looks at the tail of the log and widens the stretch it
 * looks at until it has found `n` or reached the start. (Asking the log for the first `n` matches would return the oldest ones, which is wrong once there
 * are more than `n`.)
 */
export async function recentEntries(n: number, type = ""): Promise<{ size: number; entries: LogEntry[] } | null> {
  const cp = await getCheckpoint();
  if (!cp) return null;
  if (!type) {
    const res = await get<{ size: number; entries: LogEntry[] }>(LOG_BASE, `/v1/entries?from=${Math.max(0, cp.size - n)}&limit=${Math.min(n, 500)}`);
    return res ? { size: cp.size, entries: [...res.entries].reverse() } : null;
  }
  let window = Math.max(n * 20, 2000);
  for (;;) {
    const from = Math.max(0, cp.size - window);
    const found = await entriesOfType(type, from);
    if (!found) return null;
    if (found.length >= n || from === 0) return { size: cp.size, entries: found.slice(-n).reverse() };
    window *= 4;
  }
}

/** Most records a page holds at once, on the server and in the browser, so both compute over the same set. */
export const MAX_LOG_ENTRIES = 100_000;

/** Every record in the log, oldest first (pages through the log API; capped so a page can never run away). */
export async function allEntries(max = MAX_LOG_ENTRIES): Promise<LogEntry[] | null> {
  const out: LogEntry[] = [];
  let from = 0;
  while (out.length < max) {
    const res = await get<{ entries: LogEntry[] }>(LOG_BASE, `/v1/entries?from=${from}&limit=500`);
    if (!res) return out.length ? out : null;
    if (res.entries.length === 0) break;
    out.push(...res.entries);
    from = res.entries[res.entries.length - 1].index + 1;
  }
  return out;
}
