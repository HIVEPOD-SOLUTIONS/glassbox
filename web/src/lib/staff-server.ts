import { cookies } from "next/headers";
import { API_BASE } from "./api";

export const COOKIE_ID = "gb_staff_id";
export const COOKIE_TOKEN = "gb_staff_token";

/** Staff credentials live in httpOnly cookies, so page scripts never see the token. */
export async function staffHeaders(): Promise<Record<string, string> | null> {
  const jar = await cookies();
  const id = jar.get(COOKIE_ID)?.value;
  const token = jar.get(COOKIE_TOKEN)?.value;
  return id && token ? { Authorization: `Bearer ${token}`, "X-Staff-Id": id } : null;
}

export async function callApi(path: string, init: RequestInit & { headers?: Record<string, string> }) {
  return fetch(API_BASE + path, { cache: "no-store", ...init });
}
