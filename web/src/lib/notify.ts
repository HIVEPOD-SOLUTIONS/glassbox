// Notification settings for every kind of person: the same state and the same four calls, under a different base path for staff,
// donors and applicants. Nothing is on until the person switches it on.
import { getWithToken, send } from "./api";
import { call as donorCall } from "./donor";
import { staffCall } from "./staff";
import type { PushSub } from "./push";

export type ContactChannel = {
  /** False when the server has not set this channel up. */
  available: boolean;
  /** The person's own switch, and a contact exists. */
  on: boolean;
  has_contact: boolean;
  /** Masked, enough to recognise it; may be empty. */
  contact: string;
  /** Whether this screen may set the contact. */
  editable: boolean;
};
export type PushChannel = { available: boolean; on: boolean; has_contact: boolean; devices: number };
export type NotifyEvent = { key: string; label: string; on: boolean; email_note?: string };
export type NotifyState = {
  kind: "staff" | "donor" | "applicant";
  push_key: string;
  channels: { email: ContactChannel; sms: ContactChannel; push: PushChannel };
  events: NotifyEvent[];
};
/** Every part is optional; "" for email or phone removes it. */
export type NotifyChange = {
  channels?: { email?: boolean; sms?: boolean; push?: boolean };
  events?: Record<string, boolean>;
  email?: string;
  phone?: string;
};

export interface NotifyTransport {
  get(): Promise<NotifyState>;
  set(body: NotifyChange): Promise<NotifyState>;
  push(sub: PushSub): Promise<NotifyState>;
  unpush(endpoint: string): Promise<NotifyState>;
}

// The same rules as the API.
export const PHONE = /^\+[1-9][0-9]{7,14}$/;
export const EMAIL = /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/;
export const validPhone = (v: string) => PHONE.test(v.trim());
export const validEmail = (v: string) => v.trim().length <= 254 && EMAIL.test(v.trim());

export function staffTransport(): NotifyTransport {
  const base = "/v1/me/notify";
  return {
    get: () => staffCall<NotifyState>(base),
    set: (b) => staffCall<NotifyState>(base, "POST", b),
    push: (s) => staffCall<NotifyState>(`${base}/push`, "POST", s),
    unpush: (endpoint) => staffCall<NotifyState>(`${base}/push/remove`, "POST", { endpoint }),
  };
}

/** Donor calls go through this app's own /api/donor proxy, which holds the session cookie. */
export function donorTransport(): NotifyTransport {
  return {
    get: () => donorCall<NotifyState>("GET", "notify"),
    set: (b) => donorCall<NotifyState>("POST", "notify", b),
    push: (s) => donorCall<NotifyState>("POST", "notify/push", s),
    unpush: (endpoint) => donorCall<NotifyState>("POST", "notify/push/remove", { endpoint }),
  };
}

export function applicantTransport(caseId: string, token: string): NotifyTransport {
  const base = `/v1/applications/${encodeURIComponent(caseId)}/notify`;
  const headers = { "X-Access-Token": token };
  return {
    get: () => getWithToken<NotifyState>(base, token),
    set: (b) => send<NotifyState>(base, b, headers),
    push: (s) => send<NotifyState>(`${base}/push`, s, headers),
    unpush: (endpoint) => send<NotifyState>(`${base}/push/remove`, { endpoint }, headers),
  };
}
