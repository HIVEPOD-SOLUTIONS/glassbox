import { NextResponse } from "next/server";
import { callApi, COOKIE_ID, COOKIE_SESSION, COOKIE_TOKEN, sessionId } from "@/lib/staff-server";

// Ends the session on the API (so a copied cookie stops working too), then forgets every cookie.
export async function POST() {
  const session = await sessionId();
  if (session) await callApi("/v1/session/logout", { method: "POST", headers: { "X-Staff-Session": session } }).catch(() => null);
  const out = NextResponse.json({ ok: true });
  out.cookies.delete(COOKIE_ID);
  out.cookies.delete(COOKIE_TOKEN);
  out.cookies.delete(COOKIE_SESSION);
  return out;
}
