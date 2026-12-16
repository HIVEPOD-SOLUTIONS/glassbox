"use client";

// Entry point for donors: paste the private tracking link (or just its code) from your receipt, open one saved on this device, or get a
// new link for a gift whose link was lost.
import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useState } from "react";
import { donor, explain } from "@/lib/donor";
import { forgetLink, readSavedLinks, type SavedLink } from "@/lib/saved-links";
import { formatTs } from "@/lib/format";
import { BlockIcon } from "@/components/icons";
import { SaveTrackingLink } from "@/components/save-link";

export default function TrackLookup() {
  const router = useRouter();
  const [value, setValue] = useState("");
  const token = value.trim().split("/").filter(Boolean).pop() ?? "";
  const [saved, setSaved] = useState<SavedLink[]>([]);
  useEffect(() => setSaved(readSavedLinks()), []);

  return (
    <main className="col stack-16" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Track a donation</h1>
        <p className="support">Paste the tracking link you were given when you donated.</p>
      </div>
      <label className="field">
        <span className="label">Tracking link or code</span>
        <input className="input mono" value={value} onChange={(e) => setValue(e.target.value)} placeholder="trk_…" />
      </label>
      <button className="btn btn-primary btn-block" disabled={!token} onClick={() => router.push(`/track/${encodeURIComponent(token)}`)}>
        Show where it went
      </button>

      {saved.length > 0 && (
        <section className="panel stack-8" aria-labelledby="saved-links">
          <h2 id="saved-links" className="section-heading">Saved on this device</h2>
          <ul className="rows" aria-label="Saved tracking links">
            {saved.map((l) => (
              <li key={l.token} className="row" style={{ flexWrap: "wrap" }}>
                <div className="row-main">
                  <p className="row-title">{l.amount ?? "A gift"}{l.program ? ` to ${l.program}` : ""}</p>
                  <p className="caption">Saved {formatTs(l.at)}</p>
                </div>
                <div style={{ display: "flex", gap: 8 }}>
                  <Link className="btn btn-secondary btn-compact" href={`/track/${l.token}`}>Open</Link>
                  <button className="btn btn-secondary btn-compact" type="button" onClick={() => { forgetLink(l.token); setSaved(readSavedLinks()); }}>Forget</button>
                </div>
              </li>
            ))}
          </ul>
        </section>
      )}

      <LostLink />
      <p className="caption">
        Have an account? <Link href="/account">Your gifts and their links are kept there</Link>.
      </p>
    </main>
  );
}

/** A gift made without an account whose link is gone: the payment's own reference and amount get a new link. */
function LostLink() {
  const [open, setOpen] = useState(false);
  const [ref, setRef] = useState("");
  const [amount, setAmount] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [found, setFound] = useState<{ token: string } | null>(null);

  async function go() {
    setError("");
    setBusy(true);
    try {
      const r = await donor.recoverLink(ref, Number(amount));
      setFound({ token: r.tracking_token });
    } catch (e) {
      setError(explain(e));
    }
    setBusy(false);
  }

  if (!open) return <button className="text-action" type="button" onClick={() => setOpen(true)}>Lost your link?</button>;
  return (
    <section className="panel stack-12" aria-labelledby="lost-link">
      <h2 id="lost-link" className="section-heading">Get a new link</h2>
      {found ? (
        <>
          <p className="small">This replaces every earlier link for the gift: the old one no longer opens the page.</p>
          <SaveTrackingLink token={found.token} />
        </>
      ) : (
        <>
          <p className="caption">
            Enter the payment&rsquo;s own reference, which is the chain transaction hash for a gift made in MEC or the payment provider&rsquo;s id on your receipt, and the amount in US dollars.
            Nothing else about you is needed.
          </p>
          <label className="field">
            <span className="label">Payment reference</span>
            <input className="input mono" value={ref} onChange={(e) => setRef(e.target.value)} autoComplete="off" spellCheck={false} />
          </label>
          <label className="field">
            <span className="label">Amount (US dollars)</span>
            <input className="input" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} />
          </label>
          {error && <p className="status status-error" role="alert"><BlockIcon size={14} />{error}</p>}
          <button className="btn btn-primary btn-block" type="button" onClick={go} disabled={busy || ref.trim() === "" || !(Number(amount) > 0)} aria-busy={busy}>
            {busy ? "Looking" : "Get a new link"}
          </button>
        </>
      )}
    </section>
  );
}
