"use client";

// Entry point for donors: paste the private tracking link (or just its code) from your receipt.
import { useRouter } from "next/navigation";
import { useState } from "react";

export default function TrackLookup() {
  const router = useRouter();
  const [value, setValue] = useState("");
  const token = value.trim().split("/").filter(Boolean).pop() ?? "";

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
    </main>
  );
}
