"use client";

// The documents an applicant attached, for staff who may review the case. Opening one downloads it: it is never shown inside
// this page, and the server records each opening in its audit log.
import { useEffect, useState } from "react";
import { type EvidenceItem } from "@/lib/api";
import { formatBytes } from "@/lib/format";
import { staffCall } from "@/lib/staff";
import { BlockIcon } from "@/components/icons";

type Opened = { id: string; name: string; content_type: string; sha256: string; data: string };

function download(doc: Opened) {
  const bin = atob(doc.data);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  const url = URL.createObjectURL(new Blob([bytes], { type: doc.content_type || "application/octet-stream" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = doc.name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  URL.revokeObjectURL(url);
}

export function CaseEvidence({ caseId }: { caseId: string }) {
  const [items, setItems] = useState<EvidenceItem[] | null>(null);
  const [opened, setOpened] = useState<Record<string, Opened>>({});
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");

  useEffect(() => {
    let live = true;
    staffCall<{ items: EvidenceItem[] }>(`/v1/cases/${encodeURIComponent(caseId)}/evidence`)
      .then((r) => live && setItems(r.items))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [caseId]);

  async function open(id: string) {
    setBusy(id);
    setError("");
    try {
      const doc = await staffCall<Opened>(`/v1/cases/${encodeURIComponent(caseId)}/evidence/${encodeURIComponent(id)}`);
      download(doc);
      setOpened((o) => ({ ...o, [id]: doc }));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy("");
    }
  }

  if (!items && !error) return <div className="skeleton" aria-label="Loading documents" style={{ width: "40%" }} />;
  return (
    <div className="stack-8">
      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}
      <ul className="rows">
        {(items ?? []).map((it) => {
          const doc = opened[it.id];
          return (
            <li key={it.id} className="row">
              <div className="row-main">
                <p className="row-title">{it.name}</p>
                <p className="caption">
                  {it.content_type} · {formatBytes(it.size)}
                  {doc && <span className="mono"> · sha256 {doc.sha256.slice(0, 12)}</span>}
                </p>
              </div>
              <button type="button" className="btn btn-secondary btn-compact" onClick={() => open(it.id)} disabled={busy === it.id} aria-label={`Open ${it.name}`}>
                {busy === it.id ? "Opening…" : "Open"}
              </button>
            </li>
          );
        })}
      </ul>
      <p className="caption">Opening a document is recorded in the audit log.</p>
    </div>
  );
}
