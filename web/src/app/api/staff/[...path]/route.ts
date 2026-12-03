import { NextResponse } from "next/server";
import { staffPathSegmentsSafe } from "@/lib/staff-path";
import { callApi, staffHeaders } from "@/lib/staff-server";

// Forwards signed-in staff calls to the API with their credentials attached. Only /v1/ paths.
async function forward(req: Request, ctx: { params: Promise<{ path: string[] }> }) {
  const { path } = await ctx.params;
  const target = "/" + path.join("/");
  if (path[0] !== "v1" || path.some((p) => p === ".." || p === ".")) return NextResponse.json({ error: "not found" }, { status: 404 });
  if (!staffPathSegmentsSafe(path)) return NextResponse.json({ error: "bad path" }, { status: 400 });
  const auth = await staffHeaders();
  if (!auth) return NextResponse.json({ error: "Sign in as staff first." }, { status: 401 });
  const search = new URL(req.url).search;
  const body = req.method === "GET" ? undefined : await req.text();
  const res = await callApi(target + search, { method: req.method, headers: { "Content-Type": "application/json", ...auth }, body }).catch(() => null);
  if (!res) return NextResponse.json({ error: "Could not reach the Glassbox service." }, { status: 502 });
  return new NextResponse(await res.text(), { status: res.status, headers: { "Content-Type": "application/json" } });
}

export { forward as GET, forward as POST };
