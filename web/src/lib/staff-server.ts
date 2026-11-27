import { cookies } from "next/headers";
import { API_BASE } from "./api";

export const COOKIE_ID = "gb_staff_id";
export const COOKIE_TOKEN = "gb_staff_token";
/** The passkey session: an opaque id the API issued, kept only in this httpOnly cookie. */
export const COOKIE_SESSION = "gb_staff_session";

export function cookieOptions(maxAgeSeconds: number) {
  return { httpOnly: true, sameSite: "strict" as const, secure: process.env.NODE_ENV === "production", path: "/", maxAge: maxAgeSeconds };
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
