"use client";

// How we reach an applicant about their case: text, email, both or neither. The applicant's own access code
// authorises it; the page never sees the full phone number or address, only masked hints.
import { useCallback, useEffect, useState } from "react";
import { getNotifications, saveNotifications, type NotificationChange, type NotificationSettings as Settings } from "@/lib/api";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";

// Same rule as the API: one plain address.
const EMAIL = /^[^\s@,;<>]+@[^\s@,;<>]+\.[^\s@,;<>]+$/;

export function NotificationSettings({ caseId, token }: { caseId: string; token: string }) {
  const [s, setS] = useState<Settings | null>(null);
  const [loadError, setLoadError] = useState("");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState("");
  const [address, setAddress] = useState("");
  const [editing, setEditing] = useState(false);
  const [addressError, setAddressError] = useState("");

  useEffect(() => {
    let live = true;
    getNotifications(caseId, token)
      .then((r) => live && setS(r))
      .catch((e: Error) => live && setLoadError(e.message));
    return () => {
      live = false;
    };
  }, [caseId, token]);

  const change = useCallback(
    async (c: NotificationChange) => {
      setBusy(true);
      setError("");
      setSaved(false);
      try {
        setS(await saveNotifications(caseId, token, c));
        setSaved(true);
        return true;
      } catch (e) {
        setError((e as Error).message);
        return false;
      } finally {
        setBusy(false);
      }
    },
    [caseId, token],
  );

  async function saveAddress() {
    const a = address.trim();
    if (!EMAIL.test(a) || a.length > 254) return setAddressError("That does not look like an email address.");
    setAddressError("");
    if (await change({ email_address: a })) {
      setAddress("");
      setEditing(false);
    }
  }

  if (loadError) {
    return (
      <p className="status status-error" role="alert">
        <BlockIcon size={14} />
        {loadError}
      </p>
    );
  }
  if (!s) return <div className="skeleton" aria-label="Loading your contact settings" style={{ width: "60%" }} />;

  const none = !s.sms && !s.email;
  const showEmailField = editing || !s.has_email;
  return (
    <div className="stack-16">
      <div className="stack-8">
        <p className="label">How should we contact you about this case?</p>
        <div className="segments" role="group" aria-label="Contact channels">
          <button
            type="button"
            className="segment"
            aria-pressed={s.sms}
            disabled={busy || !s.has_phone}
            onClick={() => change({ sms: !s.sms })}
          >
            Text message
          </button>
          <button
            type="button"
            className="segment"
            aria-pressed={s.email}
            disabled={busy || !s.has_email}
            onClick={() => change({ email: !s.email })}
          >
            Email
          </button>
        </div>
        <p className="caption">
          {s.has_phone ? `Texts go to the number ending ${s.phone_hint?.replace(/^•+/, "") ?? ""}.` : "There is no phone number on this case, so texts are not available."}{" "}
          {s.has_email ? `Email goes to ${s.email_hint}.` : "Add an email address to get messages by email."}
        </p>
      </div>

      {showEmailField ? (
        <label className="field">
          <span className="label">{s.has_email ? "New email address" : "Email address"}</span>
          <input
            className="input"
            type="email"
            inputMode="email"
            autoComplete="email"
            value={address}
            onChange={(e) => setAddress(e.target.value)}
            aria-invalid={!!addressError}
            placeholder="you@example.org"
          />
          {addressError && (
            <span className="status status-error field-error">
              <BlockIcon size={14} />
              {addressError}
            </span>
          )}
          <span className="actions" style={{ marginTop: 12 }}>
            <button type="button" className="btn btn-secondary btn-compact" onClick={saveAddress} disabled={busy || address.trim() === ""}>
              {s.has_email ? "Change address" : "Add email"}
            </button>
            {s.has_email && (
              <button type="button" className="btn btn-ghost btn-compact" onClick={() => { setEditing(false); setAddress(""); setAddressError(""); }}>
                Cancel
              </button>
            )}
          </span>
        </label>
      ) : (
        <p style={{ display: "flex", gap: 20, flexWrap: "wrap" }}>
          <button type="button" className="text-action" onClick={() => setEditing(true)} disabled={busy}>
            Change email address
          </button>
          <button type="button" className="text-action" onClick={() => change({ email_address: "" })} disabled={busy}>
            Remove email address
          </button>
        </p>
      )}

      {none && (
        <p className="notice">
          <InfoIcon />
          <span>Both are off, so we will not message you. You can still check your case here at any time.</span>
        </p>
      )}
      <p className="small" aria-live="polite" role="status">
        {error ? (
          <span className="status status-error">
            <BlockIcon size={14} />
            {error}
          </span>
        ) : saved ? (
          <span className="status status-ok">
            <CheckIcon size={14} />
            Saved
          </span>
        ) : null}
      </p>
      <p className="caption">Your phone number cannot be changed here because payouts use it. To change it, contact the charity.</p>
    </div>
  );
}
