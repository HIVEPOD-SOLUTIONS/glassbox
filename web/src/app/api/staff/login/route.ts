import { NextResponse } from "next/server";
import { callApi, COOKIE_ID, COOKIE_SESSION, COOKIE_TOKEN } from "@/lib/staff-server";

// Checks the credentials against the API, then keeps them in httpOnly cookies.
// The shared-token path (STAFF_AUTH=token or both); passkey sign-in is under /api/passkeys. The API
// authorises every call by role either way.
export async function POST(req: Request) {
  const { staff_id, token } = (await req.json().catch(() => ({}))) as { staff_id?: string; token?: string };
  if (!staff_id || !token) return NextResponse.json({ error: "Enter your staff ID and access token." }, { status: 400 });
  const res = await callApi("/v1/me", { headers: { Authorization: `Bearer ${token}`, "X-Staff-Id": staff_id } }).catch(() => null);
  if (!res) return NextResponse.json({ error: "Could not reach the Glassbox service." }, { status: 502 });
  if (!res.ok) return NextResponse.json({ error: "Those credentials were not accepted." }, { status: 401 });
  const out = NextResponse.json(await res.json());
  const opts = { httpOnly: true, sameSite: "strict" as const, secure: process.env.NODE_ENV === "production", path: "/", maxAge: 60 * 60 * 8 };
  out.cookies.set(COOKIE_ID, staff_id, opts);
  out.cookies.set(COOKIE_TOKEN, token, opts);
  out.cookies.delete(COOKIE_SESSION); // one way of being signed in at a time
  return out;
}
