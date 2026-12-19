"use client";

// Proof of need: an applicant can attach a lease, a landlord's letter or a charity referral to their case. The case's own
// access code authorises it. Only reviewing staff can open the documents; they are never part of the public record.
import { useCallback, useEffect, useId, useState } from "react";
import { addEvidence, listEvidence, removeEvidence, type EvidenceList } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";

export function EvidenceUpload({ caseId, token }: { caseId: string; token: string }) {
  const inputId = useId();
  const [list, setList] = useState<EvidenceList | null>(null);
  const [loadError, setLoadError] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");

  useEffect(() => {
    let live = true;
    listEvidence(caseId, token)
      .then((r) => live && setList(r))
      .catch((e: Error) => live && setLoadError(e.message));
    return () => {
      live = false;
    };
  }, [caseId, token]);

  const run = useCallback(
    async (job: () => Promise<unknown>, message: string) => {
      setBusy(true);
      setError("");
      setDone("");
      try {
        await job();
        setList(await listEvidence(caseId, token));
        setDone(message);
      } catch (e) {
        setError((e as Error).message);
      } finally {
        setBusy(false);
      }
    },
    [caseId, token],
  );

  function pick(e: React.ChangeEvent<HTMLInputElement>) {
    const file = e.target.files?.[0];
    e.target.value = ""; // so choosing the same file again still fires
    if (file) run(() => addEvidence(caseId, token, file), `Added ${file.name}.`);
  }

  if (loadError) {
    return (
      <p className="status status-error" role="alert">
        <BlockIcon size={14} />
        {loadError}
      </p>
    );
  }
  if (!list) return <div className="skeleton" aria-label="Loading your documents" style={{ width: "60%" }} />;

  const full = list.items.length >= list.max_files;
  return (
    <div className="stack-16">
      <div className="stack-8">
        <h3 className="label">Show why you need help (optional)</h3>
        <p className="small">
          It helps to add a lease or rent notice, a letter from your landlord or a referral from a charity, or something that shows
          the arrears or your income. Your documents are private: only the staff who review your case can open them, they are not on
          the public record, and you can remove them until a payment is made.
        </p>
      </div>
      <div className="stack-8">
        <label className="field" htmlFor={inputId}>
          <span className="label">Add a document (PDF, PNG or JPEG, up to {formatBytes(list.max_bytes)})</span>
        </label>
        <input id={inputId} className="input" type="file" accept=".pdf,.png,.jpg,.jpeg" onChange={pick} disabled={busy || full} />
        <p className="caption num">
          {list.items.length} of {list.max_files} documents
        </p>
      </div>
      {list.items.length > 0 && (
        <ul className="rows">
          {list.items.map((it) => (
            <li key={it.id} className="row">
              <div className="row-main">
                <p className="row-title">{it.name}</p>
                <p className="caption">{formatBytes(it.size)}</p>
              </div>
              <button
                type="button"
                className="btn btn-ghost btn-compact"
                onClick={() => run(() => removeEvidence(caseId, token, it.id), `Removed ${it.name}.`)}
                disabled={busy}
                aria-label={`Remove ${it.name}`}
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
      {busy && <p className="small" role="status">Working on it…</p>}
      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}
      {done && !busy && !error && (
        <p className="status status-ok" role="status">
          <CheckIcon size={14} />
          {done}
        </p>
      )}
    </div>
  );
}
