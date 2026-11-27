"use client";

import { useState, type ReactNode } from "react";
import { BlockIcon, InfoIcon } from "./icons";
import { useAuthConfig, useStaff, type StaffMember } from "@/lib/staff";

/** Shows the sign-in options until a staff member is signed in, then renders children with who they are. */
export function StaffGate({ children }: { children: (s: StaffMember, signOut: () => void) => ReactNode }) {
  const { staff, signIn, signInPasskey, signOut } = useStaff();
  const config = useAuthConfig();
  const [id, setId] = useState("");
  const [token, setToken] = useState("");
  const [error, setError] = useState("");
  const [passkeyError, setPasskeyError] = useState("");
  const [busy, setBusy] = useState<"" | "token" | "passkey">("");

  if (staff === undefined || !config) return <main className="col" style={{ paddingTop: 16 }}><p className="small">Checking sign-in</p></main>;
  if (staff) return <>{children(staff, signOut)}</>;

  const showPasskey = config.passkey;
  const showToken = config.token;

  async function submit() {
    setBusy("token");
    setError("");
    try {
      await signIn(id.trim(), token.trim());
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy("");
  }

  async function usePasskey() {
    setBusy("passkey");
    setPasskeyError("");
    try {
      await signInPasskey();
    } catch (e) {
      setPasskeyError((e as Error).message);
    }
    setBusy("");
  }

  return (
    <main className="col stack-16" style={{ paddingTop: 16, maxWidth: 480 }}>
      <div className="stack-8">
        <h1 className="page-heading">Charity staff sign in</h1>
        <p className="support">Every action here is attributed to you by name on the public log.</p>
      </div>

      {showPasskey && (
        <div className="stack-8">
          <button className="btn btn-primary btn-block" onClick={usePasskey} disabled={!!busy || !config.supported} aria-busy={busy === "passkey"}>
            {busy === "passkey" ? "Waiting for your passkey" : "Use a passkey"}
          </button>
          <p className="caption">
            {config.supported
              ? "Your device will ask you to confirm with your fingerprint, face, PIN or security key. You do not need to type anything."
              : "This browser cannot use passkeys. Try a recent version of Chrome, Edge, Safari or Firefox."}
          </p>
          {passkeyError && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              {passkeyError}
            </p>
          )}
          {!showToken && (
            <p className="notice">
              <InfoIcon />
              <span>New here, or lost your device? An admin can send you a link to add a passkey.</span>
            </p>
          )}
        </div>
      )}

      {showToken && (
        <>
          {showPasskey && <p className="caption" style={{ textAlign: "center" }}>or, with the shared access token</p>}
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
          <button className={showPasskey ? "btn btn-secondary btn-block" : "btn btn-primary btn-block"} onClick={submit} disabled={!!busy || !id || !token} aria-busy={busy === "token"}>
            {busy === "token" ? "Signing in" : "Sign in"}
          </button>
          <p className="notice">
            <InfoIcon />
            <span>
              {showPasskey
                ? "The shared access token is being phased out. Ask an admin for a passkey link."
                : "The charity gives each staff member a shared access token. Your charity can switch to passkeys, which need no token."}
            </span>
          </p>
        </>
      )}
    </main>
  );
}
