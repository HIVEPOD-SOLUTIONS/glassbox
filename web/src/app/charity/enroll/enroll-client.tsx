"use client";

import Link from "next/link";
import { useEffect, useState } from "react";
import { useSearchParams } from "next/navigation";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { explainCeremonyError, passkeysSupported, registerPasskey } from "@/lib/staff-passkeys";

/**
 * Redeems an enrollment link. The link itself is the authority, so there is no sign-in first: it
 * names one staff member, works once and expires. The token is moved out of the address bar as soon
 * as the page has read it.
 */
export function EnrollClient() {
  const params = useSearchParams();
  const [token, setToken] = useState<string | null>(null);
  const [name, setName] = useState("This device");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState<string | null>(null);
  const [supported, setSupported] = useState(true);

  useEffect(() => {
    const t = params.get("token");
    if (t) {
      setToken(t);
      window.history.replaceState(null, "", window.location.pathname);
    }
    setSupported(passkeysSupported());
  }, [params]);

  async function create() {
    if (!token) return;
    setBusy(true);
    setError("");
    try {
      const r = await registerPasskey(token, name.trim() || "Passkey");
      setDone(r.display_name);
      setToken(null);
    } catch (e) {
      setError(explainCeremonyError(e, "register"));
    }
    setBusy(false);
  }

  if (done) {
    return (
      <main className="col stack-16" style={{ paddingTop: 16, maxWidth: 480 }}>
        <h1 className="page-heading">Passkey added</h1>
        <p className="status status-ok" role="status">
          <CheckIcon />
          {done} can now sign in with this passkey.
        </p>
        <Link href="/charity" className="btn btn-primary btn-block">Go to sign in</Link>
      </main>
    );
  }

  return (
    <main className="col stack-16" style={{ paddingTop: 16, maxWidth: 480 }}>
      <div className="stack-8">
        <h1 className="page-heading">Add a passkey</h1>
        <p className="support">A passkey lets you sign in to the charity dashboard with your fingerprint, face, PIN or security key, with nothing to type.</p>
      </div>
      {!token && !error ? (
        <p className="notice" role="alert">
          <InfoIcon />
          <span>This page needs the link an admin sent you. If you opened it from your messages, use that link again. If it has been used or has expired, ask an admin for a new one.</span>
        </p>
      ) : (
        <div className="panel stack-16">
          <label className="field">
            <span className="label">Name for this passkey</span>
            <input className="input" value={name} maxLength={60} onChange={(e) => setName(e.target.value)} />
            <span className="caption">So you can tell your passkeys apart later, for example “Work laptop”.</span>
          </label>
          {!supported && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              This browser cannot make passkeys. Try a recent version of Chrome, Edge, Safari or Firefox.
            </p>
          )}
          {error && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              {error}
            </p>
          )}
        </div>
      )}
      {token && (
        <button className="btn btn-primary btn-block" onClick={create} disabled={busy || !supported} aria-busy={busy}>
          {busy ? "Waiting for your device" : "Create passkey"}
        </button>
      )}
    </main>
  );
}
