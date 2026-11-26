"use client";

import { useState, type ReactNode } from "react";
import { BlockIcon, InfoIcon } from "./icons";
import { useStaff, type StaffMember } from "@/lib/staff";

/** Shows the sign-in form until a staff member is signed in, then renders children with who they are. */
export function StaffGate({ children }: { children: (s: StaffMember, signOut: () => void) => ReactNode }) {
  const { staff, signIn, signOut } = useStaff();
  const [id, setId] = useState("");
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  if (staff === undefined) return <main className="col" style={{ paddingTop: 16 }}><p className="small">Checking sign-in</p></main>;
  if (staff) return <>{children(staff, signOut)}</>;

  async function submit() {
    setBusy(true);
    setError("");
    try {
      await signIn(id.trim(), token.trim());
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  return (
    <main className="col stack-16" style={{ paddingTop: 16, maxWidth: 480 }}>
      <div className="stack-8">
        <h1 className="page-heading">Charity staff sign in</h1>
        <p className="support">Every action here is attributed to you by name on the public log.</p>
      </div>
      <div className="panel stack-16">
        <label className="field">
          <span className="label">Staff ID</span>
          <input className="input mono" value={id} onChange={(e) => setId(e.target.value)} placeholder="stf_lead" autoCapitalize="off" />
        </label>
        <label className="field">
          <span className="label">Access token</span>
          <input className="input mono" type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="current-password" />
        </label>
        {error && (
          <p className="status status-error" role="alert">
            <BlockIcon size={14} />
            {error}
          </p>
        )}
      </div>
      <button className="btn btn-primary btn-block" onClick={submit} disabled={busy || !id || !token} aria-busy={busy}>
        {busy ? "Signing in" : "Sign in"}
      </button>
      <p className="notice">
        <InfoIcon />
        <span>Passkey sign-in is not built yet. For now the charity gives each staff member a shared access token.</span>
      </p>
    </main>
  );
}
