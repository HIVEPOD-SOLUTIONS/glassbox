"use client";

import { useCallback, useEffect, useState } from "react";
import { BlockIcon, CheckIcon } from "./icons";
import { ConfirmButton } from "./inline-actions";
import { useAuthConfig, type StaffMember } from "@/lib/staff";
import { staffCall } from "@/lib/staff";
import { sentence } from "@/lib/staff-passkeys";
import { formatTs } from "@/lib/format";

type Passkey = { id: string; name: string; created_at: string; last_used_at: string | null; clone_flagged: boolean };
type StaffRow = { id: string; display_name: string; role: string; passkeys: number };
type Link = { for: string; url: string; expires_at: string };

/** Your passkeys (add through an enrollment link, revoke) and, for admins, enrollment links for anyone. */
export function PasskeysPanel({ staff }: { staff: StaffMember }) {
  const config = useAuthConfig();
  const admin = staff.role === "admin";
  const [mine, setMine] = useState<Passkey[]>([]);
  const [people, setPeople] = useState<StaffRow[]>([]);
  const [link, setLink] = useState<Link | null>(null);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState(false);
  const [newName, setNewName] = useState("");
  const [newRole, setNewRole] = useState("reviewer");

  const enabled = !!config?.passkey;
  const reload = useCallback(async () => {
    const [m, p] = await Promise.all([
      staffCall<Passkey[]>(`/v1/staff/${staff.id}/passkeys`).catch(() => []),
      admin ? staffCall<StaffRow[]>("/v1/staff").catch(() => []) : [],
    ]);
    setMine(m);
    setPeople(p);
  }, [staff.id, admin]);
  useEffect(() => {
    if (enabled) void reload();
  }, [enabled, reload]);

  if (!enabled) return null;

  async function run(fn: () => Promise<void>) {
    setError("");
    try {
      await fn();
      await reload();
    } catch (e) {
      setError(sentence((e as Error).message) ?? "That did not work.");
    }
  }

  const revoke = (p: Passkey) =>
    run(async () => {
      await staffCall(`/v1/staff/${staff.id}/passkeys/${p.id}/revoke`, "POST");
      setLink(null);
    });

  const makeLink = (who: { id: string; display_name: string }) =>
    run(async () => {
      const r = await staffCall<{ token: string; expires_at: string }>(`/v1/staff/${who.id}/passkey-enrollments`, "POST");
      setCopied(false);
      setLink({ for: who.display_name, url: `${window.location.origin}/charity/enroll?token=${encodeURIComponent(r.token)}`, expires_at: r.expires_at });
    });

  const addPerson = () =>
    run(async () => {
      const who = await staffCall<StaffRow>("/v1/staff", "POST", { display_name: newName.trim(), role: newRole });
      setNewName("");
      await makeLinkFor(who);
    });
  async function makeLinkFor(who: { id: string; display_name: string }) {
    const r = await staffCall<{ token: string; expires_at: string }>(`/v1/staff/${who.id}/passkey-enrollments`, "POST");
    setCopied(false);
    setLink({ for: who.display_name, url: `${window.location.origin}/charity/enroll?token=${encodeURIComponent(r.token)}`, expires_at: r.expires_at });
  }

  return (
    <section className="panel stack-16" aria-labelledby="passkeys">
      <div className="panel-head">
        <h2 id="passkeys" className="section-heading">Passkeys</h2>
        <span className="caption num">{mine.length}</span>
      </div>
      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}

      <div className="stack-8">
        <h3 className="label">Your passkeys</h3>
        {mine.length === 0 ? (
          <p className="small">You have no passkey yet.{admin ? " Create a link below and open it on the device you want to use." : " Ask an admin for an enrollment link."}</p>
        ) : (
          <ul className="rows" aria-label="Your passkeys">
            {mine.map((p) => (
              <li key={p.id} className="row" style={{ flexWrap: "wrap" }}>
                <div className="row-main">
                  <p className="row-title">{p.name}</p>
                  <p className="caption">
                    Added {formatTs(p.created_at)}. {p.last_used_at ? `Last used ${formatTs(p.last_used_at)}.` : "Not used yet."}
                  </p>
                  {p.clone_flagged && (
                    <p className="status status-error">
                      <BlockIcon size={14} />
                      Possible copy detected. It cannot be used. Remove it and add a new one.
                    </p>
                  )}
                </div>
                <ConfirmButton
                  label="Remove"
                  question={`Remove the passkey "${p.name}"? Anything signed in with it is signed out straight away.`}
                  confirmLabel="Yes, remove"
                  onConfirm={() => revoke(p)}
                />
              </li>
            ))}
          </ul>
        )}
        {admin && (
          <div>
            <button className="btn btn-secondary btn-compact" onClick={() => makeLink(staff)}>Add a passkey for me</button>
          </div>
        )}
      </div>

      {admin && (
        <div className="stack-8">
          <h3 className="label">Staff</h3>
          <p className="caption">A link adds one passkey for one person, works once, and expires. Send it to them privately.</p>
          <div className="stack-8">
            <h4 className="label">Add a person</h4>
            <label className="field">
              <span className="label">Name</span>
              <input className="input" value={newName} maxLength={80} onChange={(e) => setNewName(e.target.value)} autoComplete="off" />
            </label>
            <label className="field">
              <span className="label">Role</span>
              <select className="input" value={newRole} onChange={(e) => setNewRole(e.target.value)}>
                <option value="reviewer">Reviewer: reviews cases and appeals</option>
                <option value="program_lead">Programme lead: also manages rules</option>
                <option value="admin">Admin: also manages people, agents and money</option>
              </select>
            </label>
            <div>
              <button className="btn btn-secondary btn-compact" disabled={newName.trim() === ""} onClick={addPerson}>Add and create link</button>
            </div>
          </div>
          <div className="table-wrap">
            <table className="table">
              <thead>
                <tr><th scope="col">Name</th><th scope="col">Role</th><th scope="col">Passkeys</th><th scope="col"><span className="sr-only">Action</span></th></tr>
              </thead>
              <tbody>
                {people.map((p) => (
                  <tr key={p.id}>
                    <td>{p.display_name}</td>
                    <td>{p.role.replace("_", " ")}</td>
                    <td>{p.passkeys}</td>
                    <td>
                      <button className="btn btn-secondary btn-compact" onClick={() => makeLink(p)} aria-label={`Create enrollment link for ${p.display_name}`}>
                        Create link
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {link && (
        <div className="stack-8" role="status" aria-live="polite">
          <p className="status status-ok">
            <CheckIcon />
            Link for {link.for}. It works once and expires {formatTs(link.expires_at)}. It is shown only now.
          </p>
          <label className="field">
            <span className="label">Enrollment link</span>
            <input className="input mono" readOnly value={link.url} onFocus={(e) => e.currentTarget.select()} />
          </label>
          <div>
            <button
              className="btn btn-secondary btn-compact"
              onClick={() => navigator.clipboard?.writeText(link.url).then(() => setCopied(true), () => setCopied(false))}
            >
              {copied ? "Copied" : "Copy link"}
            </button>
          </div>
        </div>
      )}
    </section>
  );
}
