"use client";

import { useCallback, useEffect, useState } from "react";
import { ApiError } from "./api";

export type StaffMember = { id: string; display_name: string; role: string; signing_did: string };

/** Calls the API as the signed-in staff member, through the server-side proxy. */
export async function staffCall<T>(path: string, method: "GET" | "POST" = "GET", body?: unknown): Promise<T> {
  const res = await fetch(`/api/staff${path}`, {
    method,
    headers: { "Content-Type": "application/json" },
    body: method === "POST" ? JSON.stringify(body ?? {}) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(data.error ?? `Request failed (${res.status})`, res.status);
  return data as T;
}

export function useStaff() {
  const [staff, setStaff] = useState<StaffMember | null | undefined>(undefined); // undefined = still checking
  useEffect(() => {
    staffCall<StaffMember>("/v1/me").then(setStaff, () => setStaff(null));
  }, []);
  const signIn = useCallback(async (staff_id: string, token: string) => {
    const res = await fetch("/api/staff/login", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ staff_id, token }) });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new ApiError(data.error ?? "Sign in failed", res.status);
    setStaff(data);
  }, []);
  const signOut = useCallback(async () => {
    await fetch("/api/staff/logout", { method: "POST" });
    setStaff(null);
  }, []);
  return { staff, signIn, signOut };
}
