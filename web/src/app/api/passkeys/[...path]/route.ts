import { NextResponse } from "next/server";
import { callApi, COOKIE_ID, COOKIE_SESSION, COOKIE_TOKEN, cookieOptions, sessionId } from "@/lib/staff-server";

// Same-origin proxy for the passkey ceremonies. The browser talks only to this app; the API's
// session id comes back here and goes straight into an httpOnly cookie, so page scripts never
// see it. The allow-list is closed: nothing else under /v1/passkeys is reachable from here.
const ROUTES: Record<string, { method: "GET" | "POST"; api: string }> = {
  config: { method: "GET", api: "/v1/auth/config" },
  "login/begin": { method: "POST", api: "/v1/passkeys/login/begin" },
  "login/finish": { method: "POST", api: "/v1/passkeys/login/finish" },
  "enroll/begin": { method: "POST", api: "/v1/passkeys/register/begin" },
  "enroll/finish": { method: "POST", api: "/v1/passkeys/register/finish" },
};

async function handle(req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const { path } = await ctx.params;
  const route = ROUTES[path.join("/")];
  if (!route || route.method !== req.method) return NextResponse.json({ error: "not found" }, { status: 404 });

  const headers: Record<string, string> = { "Content-Type": "application/json" };
  // The API rate-limits per client address; behind this server it sees only our address, so say
  // whose request it is when a trusted proxy told us (the API ignores this unless configured to use it).
  const fwd = req.headers.get("x-forwarded-for")?.split(",")[0]?.trim() || req.headers.get("x-real-ip");
  if (fwd) headers["X-Glassbox-Client-Ip"] = fwd;
  const old = path[0] === "login" && path[1] === "finish" ? await sessionId() : undefined;
  if (old) headers["X-Staff-Session"] = old; // lets the API end it: a new sign-in rotates the session

  const res = await callApi(route.api, { method: req.method, headers, body: req.method === "GET" ? undefined : await req.text() }).catch(() => null);
  if (!res) return NextResponse.json({ error: "Could not reach the Glassbox service." }, { status: 502 });
  const text = await res.text();
  if (!(path[0] === "login" && path[1] === "finish" && res.ok)) {
    return new NextResponse(text, { status: res.status, headers: { "Content-Type": "application/json", "Cache-Control": "no-store" } });
  }

  const { session, expires_at, staff } = JSON.parse(text) as { session: string; expires_at: string; staff: unknown };
  const out = NextResponse.json(staff, { headers: { "Cache-Control": "no-store" } });
  const maxAge = Math.max(1, Math.floor((new Date(expires_at).getTime() - Date.now()) / 1000));
  out.cookies.set(COOKIE_SESSION, session, cookieOptions(maxAge));
  out.cookies.delete(COOKIE_ID); // a passkey sign-in replaces any shared-token sign-in
  out.cookies.delete(COOKIE_TOKEN);
  return out;
}

export { handle as GET, handle as POST };
