import { NextResponse } from "next/server";
import { cookies } from "next/headers";
import { callApi, cookieOptions } from "@/lib/staff-server";

// Same-origin proxy for donor accounts. The browser talks only to this app; the API's session id goes straight into an httpOnly cookie, so
// page scripts never see it, and it is sent back to the API as X-Donor-Session. The allow-list is closed: nothing else under /v1/donor is
// reachable from here.
const COOKIE_DONOR = "gb_donor_session";

type Route = { method: "GET" | "POST"; api: string; opens?: true; ends?: true };
const ROUTES: Record<string, Route> = {
  config: { method: "GET", api: "/v1/donor/config" },
  me: { method: "GET", api: "/v1/donor/me" },
  gifts: { method: "GET", api: "/v1/donor/gifts" },
  claim: { method: "POST", api: "/v1/donor/claim" },
  notifications: { method: "POST", api: "/v1/donor/notifications" },
  "ramp/config": { method: "GET", api: "/v1/ramp/config" },
  "ramp/quote": { method: "POST", api: "/v1/donor/ramp/quote" },
  "ramp/topup": { method: "POST", api: "/v1/donor/ramp/topup" },
  "ramp/orders": { method: "GET", api: "/v1/donor/ramp/orders" },
  "ramp/cashout/begin": { method: "POST", api: "/v1/donor/ramp/cashout/begin" },
  "ramp/cashout/finish": { method: "POST", api: "/v1/donor/ramp/cashout/finish" },
  logout: { method: "POST", api: "/v1/donor/logout", ends: true },
  "register/begin": { method: "POST", api: "/v1/donor/register/begin" },
  "register/finish": { method: "POST", api: "/v1/donor/register/finish", opens: true },
  "login/begin": { method: "POST", api: "/v1/donor/login/begin" },
  "login/finish": { method: "POST", api: "/v1/donor/login/finish", opens: true },
  "recover/code/begin": { method: "POST", api: "/v1/donor/recover/code/begin" },
  "recover/payment/begin": { method: "POST", api: "/v1/donor/recover/payment/begin" },
  "recover/finish": { method: "POST", api: "/v1/donor/recover/finish", opens: true },
  "email/signin/start": { method: "POST", api: "/v1/donor/email/signin/start" },
  "email/signin/finish": { method: "POST", api: "/v1/donor/email/signin/finish", opens: true },
  "email/signup/start": { method: "POST", api: "/v1/donor/email/signup/start" },
  "email/signup/finish": { method: "POST", api: "/v1/donor/email/signup/finish", opens: true },
  "email/start": { method: "POST", api: "/v1/donor/email/start" },
  "email/verify": { method: "POST", api: "/v1/donor/email/verify" },
  "email/remove": { method: "POST", api: "/v1/donor/email/remove" },
  passkeys: { method: "GET", api: "/v1/donor/passkeys" },
  "passkeys/begin": { method: "POST", api: "/v1/donor/passkeys/begin" },
  "passkeys/finish": { method: "POST", api: "/v1/donor/passkeys/finish" },
  "recovery-code": { method: "POST", api: "/v1/donor/recovery-code" },
  "pay/begin": { method: "POST", api: "/v1/donor/pay/begin" },
  "pay/finish": { method: "POST", api: "/v1/donor/pay/finish" },
  // A gift's link lost by someone with no account: no session involved.
  "recover-link": { method: "POST", api: "/v1/donations/recover-link" },
};

// Notification settings share one path for reading and changing, so they are keyed by method as well.
const NOTIFY: Record<string, Route> = {
  "GET notify": { method: "GET", api: "/v1/donor/notify" },
  "POST notify": { method: "POST", api: "/v1/donor/notify" },
  "POST notify/push": { method: "POST", api: "/v1/donor/notify/push" },
  "POST notify/push/remove": { method: "POST", api: "/v1/donor/notify/push/remove" },
};

const REVOKE = /^passkeys\/(dpk_[A-Za-z0-9_-]{1,64})\/revoke$/;
const RAMP_ORDER = /^ramp\/orders\/(rmp_[A-Za-z0-9_-]{1,64})(\/simulate)?$/;

function lookup(path: string, method: string): Route | null {
  const notify = NOTIFY[`${method} ${path}`];
  if (notify) return notify;
  const direct = ROUTES[path];
  if (direct) return direct;
  const m = REVOKE.exec(path);
  if (m) return { method: "POST", api: `/v1/donor/passkeys/${m[1]}/revoke` };
  const o = RAMP_ORDER.exec(path);
  if (o) return o[2] ? { method: "POST", api: `/v1/donor/ramp/orders/${o[1]}/simulate` } : { method: "GET", api: `/v1/donor/ramp/orders/${o[1]}` };
  return null;
}

async function handle(req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const { path } = await ctx.params;
  const route = lookup(path.join("/"), req.method);
  if (!route || route.method !== req.method) return NextResponse.json({ error: "not found" }, { status: 404 });

  const headers: Record<string, string> = { "Content-Type": "application/json" };
  // The API rate-limits per client address; behind this server it sees only our address, so say whose request it is when a trusted proxy told us.
  const fwd = req.headers.get("x-forwarded-for")?.split(",")[0]?.trim() || req.headers.get("x-real-ip");
  if (fwd) headers["X-Glassbox-Client-Ip"] = fwd;
  const jar = await cookies();
  const session = jar.get(COOKIE_DONOR)?.value;
  if (session) headers["X-Donor-Session"] = session;

  const res = await callApi(route.api, { method: req.method, headers, body: req.method === "GET" ? undefined : await req.text() }).catch(() => null);
  if (!res) return NextResponse.json({ error: "Could not reach the Glassbox service." }, { status: 502 });
  const text = await res.text();
  const plain = { "Content-Type": "application/json", "Cache-Control": "no-store" };

  if (route.ends) {
    const out = NextResponse.json({ ok: true }, { headers: plain });
    out.cookies.delete(COOKIE_DONOR);
    return out;
  }
  if (!route.opens || !res.ok) {
    const out = new NextResponse(text, { status: res.status, headers: plain });
    // A session the API no longer honours is dropped, so the page shows the sign-in instead of failing quietly.
    if (res.status === 401 && session && path[0] === "me") out.cookies.delete(COOKIE_DONOR);
    return out;
  }

  const { session: token, expires_at, ...rest } = JSON.parse(text) as { session: string; expires_at: string } & Record<string, unknown>;
  const out = NextResponse.json(rest, { status: res.status, headers: plain });
  const maxAge = Math.max(1, Math.floor((new Date(expires_at).getTime() - Date.now()) / 1000));
  out.cookies.set(COOKIE_DONOR, token, cookieOptions(maxAge));
  return out;
}

export { handle as GET, handle as POST };
