import { NextResponse } from "next/server";
import { COOKIE_ID, COOKIE_TOKEN } from "@/lib/staff-server";

export async function POST() {
  const out = NextResponse.json({ ok: true });
  out.cookies.delete(COOKIE_ID);
  out.cookies.delete(COOKIE_TOKEN);
  return out;
}
