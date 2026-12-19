"use client";

// Email, text and browser notifications for anyone: staff, donors and applicants use this same screen with a different transport.
// Nothing is on until the person switches it on, and a channel the server has not set up cannot be switched on at all.
import { useCallback, useEffect, useMemo, useState } from "react";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { ApiError } from "@/lib/api";
import { applicantTransport, validEmail, validPhone, type ContactChannel, type NotifyChange, type NotifyState, type NotifyTransport } from "@/lib/notify";
import { currentEndpoint, pushUnsupportedReason, subscribeThisBrowser, unsubscribeThisBrowser } from "@/lib/push";
import { sentence } from "@/lib/staff-passkeys";

const UNAVAILABLE = "Not set up on this server";

function stateText(available: boolean, on: boolean) {
  return !available ? UNAVAILABLE : on ? "On" : "Off";
}

export function NotifySettings({ transport, title = "Notifications" }: { transport: NotifyTransport; title?: string }) {
  const [s, setS] = useState<NotifyState | null>(null);
  const [loadError, setLoadError] = useState("");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState("");
  const [email, setEmail] = useState("");
  const [phone, setPhone] = useState("");
  const [fieldError, setFieldError] = useState<{ email?: string; sms?: string }>({});
  const [pushWhy, setPushWhy] = useState("");
  const [here, setHere] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    transport
      .get()
      .then((r) => live && setS(r))
      .catch((e: Error) => live && setLoadError(sentence(e.message) ?? e.message));
    return () => {
      live = false;
    };
  }, [transport]);

  // Browser support is only known on the client, so it is read after the first render.
  useEffect(() => {
    setPushWhy(pushUnsupportedReason());
    currentEndpoint().then(setHere, () => setHere(null));
  }, [s?.channels.push.devices]);

  const run = useCallback(async (fn: () => Promise<NotifyState>) => {
    setBusy(true);
    setError("");
    setSaved(false);
    try {
      setS(await fn());
      setSaved(true);
      return true;
    } catch (e) {
      const m = e instanceof ApiError || e instanceof Error ? e.message : "Something went wrong. Try again.";
      setError(sentence(m) ?? m);
      return false;
    } finally {
      setBusy(false);
    }
  }, []);

  const change = (c: NotifyChange) => run(() => transport.set(c));

  async function saveContact(kind: "email" | "sms") {
    const v = (kind === "email" ? email : phone).trim();
    if (kind === "email" && !validEmail(v)) return setFieldError({ email: "That does not look like an email address." });
    if (kind === "sms" && !validPhone(v)) return setFieldError({ sms: "Use international form, like +254700000000." });
    setFieldError({});
    if (await change(kind === "email" ? { email: v } : { phone: v })) (kind === "email" ? setEmail : setPhone)("");
  }

  const allow = () =>
    run(async () => {
      if (!s) throw new Error("Not loaded yet.");
      return transport.push(await subscribeThisBrowser(s.push_key));
    });

  const stop = () =>
    run(async () => {
      const endpoint = (await unsubscribeThisBrowser()) ?? here;
      if (!endpoint) throw new Error("This browser has no notifications to stop.");
      return transport.unpush(endpoint);
    });

  if (loadError) {
    return (
      <p className="status status-error" role="alert">
        <BlockIcon size={14} />
        {loadError}
      </p>
    );
  }
  if (!s) return <div className="skeleton" aria-label="Loading your notification settings" style={{ width: "60%" }} />;

  const { email: em, sms, push } = s.channels;
  const anyOn = em.on || sms.on || push.on;

  function contactChannel(kind: "email" | "sms", ch: ContactChannel, name: string) {
    const value = kind === "email" ? email : phone;
    const set = kind === "email" ? setEmail : setPhone;
    const id = `notify-${kind}`;
    const why = !ch.available ? UNAVAILABLE : !ch.has_contact ? (ch.editable ? `Add ${kind === "email" ? "an email address" : "a phone number"} below to switch this on.` : `There is no ${kind === "email" ? "email address" : "phone number"} on file, so this cannot be switched on.`) : "";
    return (
      <div className="stack-8" key={kind}>
        <label className="field" style={{ display: "flex", flexDirection: "row", gap: 8, alignItems: "center" }}>
          <input
            type="checkbox"
            role="switch"
            checked={ch.on}
            disabled={busy || !ch.available || !ch.has_contact}
            aria-describedby={`${id}-help`}
            onChange={(e) => change({ channels: { [kind]: e.target.checked } })}
          />
          <span>
            {name}: <strong>{stateText(ch.available, ch.on)}</strong>
          </span>
        </label>
        <p className="caption" id={`${id}-help`}>
          {ch.has_contact && ch.contact ? `Goes to ${ch.contact}. ` : ""}
          {why}
        </p>
        {ch.available && ch.editable && (
          <div className="field">
            <label className="label" htmlFor={`${id}-input`}>
              {ch.has_contact ? (kind === "email" ? "New email address" : "New phone number") : kind === "email" ? "Email address" : "Phone number"}
            </label>
            <input
              id={`${id}-input`}
              className="input"
              type={kind === "email" ? "email" : "tel"}
              inputMode={kind === "email" ? "email" : "tel"}
              autoComplete={kind === "email" ? "email" : "tel"}
              value={value}
              onChange={(e) => set(e.target.value)}
              aria-invalid={!!fieldError[kind]}
              placeholder={kind === "email" ? "you@example.org" : "+254700000000"}
            />
            {fieldError[kind] && (
              <span className="status status-error field-error">
                <BlockIcon size={14} />
                {fieldError[kind]}
              </span>
            )}
            <span className="actions" style={{ marginTop: 12 }}>
              <button type="button" className="btn btn-secondary btn-compact" onClick={() => saveContact(kind)} disabled={busy || value.trim() === ""}>
                {ch.has_contact ? "Save" : "Add"}
              </button>
              {ch.has_contact && (
                <button type="button" className="btn btn-ghost btn-compact" onClick={() => change(kind === "email" ? { email: "" } : { phone: "" })} disabled={busy}>
                  Remove
                </button>
              )}
            </span>
          </div>
        )}
      </div>
    );
  }

  return (
    <div className="stack-16">
      <div className="stack-8">
        <h3 className="label">{title}</h3>
        <p className="small">Nothing is on until you turn it on. Choose how you want to be told, and about what.</p>
      </div>

      {contactChannel("email", em, "Email")}
      {contactChannel("sms", sms, "Text message")}

      <div className="stack-8">
        <label className="field" style={{ display: "flex", flexDirection: "row", gap: 8, alignItems: "center" }}>
          <input
            type="checkbox"
            role="switch"
            checked={push.on}
            disabled={busy || !push.available || !push.has_contact}
            aria-describedby="notify-push-help"
            onChange={(e) => change({ channels: { push: e.target.checked } })}
          />
          <span>
            Browser push: <strong>{stateText(push.available, push.on)}</strong>
          </span>
        </label>
        <p className="caption" id="notify-push-help">
          {!push.available
            ? ""
            : push.has_contact
              ? `${push.devices} ${push.devices === 1 ? "device" : "devices"} allowed.`
              : "No browser has been allowed yet. Allow this one to switch push on."}
        </p>
        {push.available && pushWhy && (
          <p className="notice">
            <InfoIcon />
            <span>{pushWhy}</span>
          </p>
        )}
        {push.available && !pushWhy && (
          <span className="actions">
            <button type="button" className="btn btn-secondary btn-compact" onClick={allow} disabled={busy}>
              Allow notifications on this browser
            </button>
            {here && (
              <button type="button" className="btn btn-ghost btn-compact" onClick={stop} disabled={busy}>
                Stop on this browser
              </button>
            )}
          </span>
        )}
      </div>

      {!anyOn && (
        <p className="notice">
          <InfoIcon />
          <span>Everything is off, so you will not be messaged.</span>
        </p>
      )}

      {s.events.length > 0 && (
        <fieldset className="stack-8" style={{ border: 0, padding: 0, margin: 0 }}>
          <legend className="label">Tell me when</legend>
          {s.events.map((ev) => (
            <div key={ev.key}>
              <label className="field" style={{ display: "flex", flexDirection: "row", gap: 8, alignItems: "center" }}>
                <input type="checkbox" checked={ev.on} disabled={busy} aria-describedby={ev.email_note ? `notify-ev-${ev.key}` : undefined} onChange={(e) => change({ events: { [ev.key]: e.target.checked } })} />
                <span>{ev.label}</span>
              </label>
              {ev.email_note && (
                <p className="caption" id={`notify-ev-${ev.key}`}>
                  {ev.email_note}
                </p>
              )}
            </div>
          ))}
        </fieldset>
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
    </div>
  );
}

/** The applicant's version: the case code and access code pick the transport, kept steady so the settings load once. */
export function ApplicantNotifySettings({ caseId, token }: { caseId: string; token: string }) {
  const transport = useMemo(() => applicantTransport(caseId, token), [caseId, token]);
  return <NotifySettings transport={transport} title="Notifications by email, text and browser" />;
}
