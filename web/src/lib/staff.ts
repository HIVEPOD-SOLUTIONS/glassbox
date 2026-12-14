"use client";

import { useRouter } from "next/navigation";
import { useCallback, useEffect, useState } from "react";
import { ApiError } from "./api";
import { explainCeremonyError, fetchAuthConfig, passkeysSupported, signInWithPasskey, type AuthConfig } from "./staff-passkeys";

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

/** Which sign-in methods the API offers, and whether this browser can use passkeys. null while loading. */
export function useAuthConfig(): (AuthConfig & { supported: boolean }) | null {
  const [cfg, setCfg] = useState<(AuthConfig & { supported: boolean }) | null>(null);
  useEffect(() => {
    // If the API cannot say, offer the shared-token form: it is what staff had before passkeys.
    fetchAuthConfig().then((c) => setCfg({ ...(c ?? { mode: "token", passkey: false, token: true }), supported: passkeysSupported() }));
  }, []);
  return cfg;
}

export function useStaff() {
  const router = useRouter();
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
  const signInPasskey = useCallback(async () => {
    try {
      setStaff(await signInWithPasskey());
    } catch (e) {
      throw new Error(explainCeremonyError(e, "sign in"));
    }
  }, []);
  const signOut = useCallback(async () => {
    await fetch("/api/staff/logout", { method: "POST" });
    setStaff(null);
    router.push("/"); // signed out, so back to the public landing page
  }, [router]);
  return { staff, signIn, signInPasskey, signOut };
}
