import { cookies } from "next/headers";
import { API_BASE } from "./api";

export const COOKIE_ID = "gb_staff_id";
export const COOKIE_TOKEN = "gb_staff_token";
/** The passkey session: an opaque id the API issued, kept only in this httpOnly cookie. */
export const COOKIE_SESSION = "gb_staff_session";

/**
 * Staff cookies are Secure in production. STAFF_COOKIE_SECURE=0 turns that off, for the e2e stack only: it serves the
 * production build over plain http://localhost, where WebKit refuses to store a Secure cookie (Chrome and Firefox allow it).
 * Any other value, or none, keeps the default. Never set it on a deployment that real people sign in to.
 */
export function cookieSecure(env: Record<string, string | undefined> = process.env): boolean {
  return env.NODE_ENV === "production" && env.STAFF_COOKIE_SECURE !== "0";
}

export function cookieOptions(maxAgeSeconds: number) {
  return { httpOnly: true, sameSite: "strict" as const, secure: cookieSecure(), path: "/", maxAge: maxAgeSeconds };
}

/** The session id, if there is one. */
export async function sessionId(): Promise<string | undefined> {
  return (await cookies()).get(COOKIE_SESSION)?.value;
}

/**
 * Staff credentials live in httpOnly cookies, so page scripts never see them. A passkey session
 * wins over the shared token when both are present.
 */
export async function staffHeaders(): Promise<Record<string, string> | null> {
  const jar = await cookies();
  const session = jar.get(COOKIE_SESSION)?.value;
  if (session) return { "X-Staff-Session": session };
  const id = jar.get(COOKIE_ID)?.value;
  const token = jar.get(COOKIE_TOKEN)?.value;
  return id && token ? { Authorization: `Bearer ${token}`, "X-Staff-Id": id } : null;
}

export async function callApi(path: string, init: RequestInit & { headers?: Record<string, string> }) {
  return fetch(API_BASE + path, { cache: "no-store", ...init });
}
