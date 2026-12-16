"use client";

// What a donor sees after a gift is recorded: the private tracking link, and ways to keep it. The link is shown once (the server keeps only
// its hash), so it can be copied, downloaded as a receipt, or remembered on this device; a donor who is signed in can add the gift to their
// account, which keeps the link for them. A donor who loses it can still ask for a new one from the Track page with the payment's reference.
import { useEffect, useState } from "react";
import Link from "next/link";
import { donor, explain, trackingUrl } from "@/lib/donor";
import { forgetLink, readSavedLinks, receiptText, saveLink } from "@/lib/saved-links";
import { formatUsd } from "@/lib/format";

export function SaveTrackingLink({ token, program, amountUsd, txHash, inAccount }: { token: string; program?: string; amountUsd?: string | number; txHash?: string; inAccount?: boolean }) {
  const [url, setUrl] = useState("");
  const [copied, setCopied] = useState(false);
  const [saved, setSaved] = useState(false);
  const [saveFailed, setSaveFailed] = useState(false);
  const [signedIn, setSignedIn] = useState(false);
  const [added, setAdded] = useState(!!inAccount);
  const [error, setError] = useState("");
  const amount = amountUsd === undefined ? undefined : formatUsd(Number(amountUsd));

  useEffect(() => {
    setUrl(trackingUrl(token));
    setSaved(readSavedLinks().some((l) => l.token === token));
    if (!inAccount) donor.me().then(() => setSignedIn(true), () => setSignedIn(false));
  }, [token, inAccount]);

  const copy = () => navigator.clipboard?.writeText(url).then(() => setCopied(true), () => setCopied(false));

  function download() {
    const blob = new Blob([receiptText({ url, program, amount, txHash })], { type: "text/plain" });
    const a = document.createElement("a");
    a.href = URL.createObjectURL(blob);
    a.download = `glassbox-receipt-${token.slice(4, 12)}.txt`;
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
  }

  function toggleSaved() {
    if (saved) {
      forgetLink(token);
      setSaved(false);
      return;
    }
    const ok = saveLink({ token, program, amount, at: new Date().toISOString() });
    setSaved(ok);
    setSaveFailed(!ok);
  }

  async function addToAccount() {
    setError("");
    try {
      await donor.claim(token);
      setAdded(true);
    } catch (e) {
      setError(explain(e));
    }
  }

  return (
    <section className="stack-8" aria-labelledby="save-link">
      <h3 id="save-link" className="label">Keep your tracking link</h3>
      <p className="small">
        <strong>Save it now:</strong> we keep only a fingerprint of this link, so we cannot look it up for you later (you can ask for a new one from the Track page with the payment reference). It shows each decision and payout your gift funds. Anyone with it can see that page, so keep it to yourself.
      </p>
      <input className="input mono" readOnly value={url} onFocus={(e) => e.currentTarget.select()} aria-label="Private tracking link" />
      <div className="stack-8">
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
          <button className="btn btn-secondary btn-compact" type="button" onClick={copy}>{copied ? "Copied" : "Copy link"}</button>
          <button className="btn btn-secondary btn-compact" type="button" onClick={download}>Download receipt</button>
          <button className="btn btn-secondary btn-compact" type="button" onClick={toggleSaved} aria-pressed={saved}>{saved ? "Saved on this device" : "Save on this device"}</button>
          {signedIn && !added && <button className="btn btn-secondary btn-compact" type="button" onClick={addToAccount}>Add to my account</button>}
        </div>
        {saved && <p className="caption">Remembered in this browser only. It is listed on the Track page. Clearing site data forgets it.</p>}
        {saveFailed && <p className="caption">This browser would not store it. Copy the link or download the receipt instead.</p>}
        {added && <p className="caption">This gift is in your account, which keeps its link for you.</p>}
        {error && <p className="status status-error" role="alert">{error}</p>}
      </div>
      <Link href={`/track/${token}`} className="btn btn-primary btn-block">Open my tracking page</Link>
    </section>
  );
}
