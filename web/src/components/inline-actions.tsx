"use client";

import { useState } from "react";
import { parseAward } from "@/lib/award-amount";

/**
 * A button that asks "are you sure?" in place instead of in a browser dialog (window.confirm is blocked
 * in some embedded and mobile browsers, and a blocked dialog silently does nothing). The first click shows
 * the question and two buttons; Escape or Cancel puts it back.
 */
export function ConfirmButton({
  label,
  question,
  confirmLabel,
  onConfirm,
  className = "btn btn-danger btn-compact",
}: {
  label: string;
  question: string;
  confirmLabel: string;
  onConfirm: () => void;
  className?: string;
}) {
  const [asking, setAsking] = useState(false);
  if (!asking) {
    return (
      <button type="button" className={className} onClick={() => setAsking(true)}>
        {label}
      </button>
    );
  }
  return (
    <span role="group" aria-label={question} style={{ display: "inline-flex", flexWrap: "wrap", alignItems: "center", gap: 8 }} onKeyDown={(e) => e.key === "Escape" && setAsking(false)}>
      <span className="small">{question}</span>
      <button type="button" className="btn btn-danger btn-compact" autoFocus onClick={() => { setAsking(false); onConfirm(); }}>
        {confirmLabel}
      </button>
      <button type="button" className="btn btn-secondary btn-compact" onClick={() => setAsking(false)}>
        Cancel
      </button>
    </span>
  );
}

/** The amount to award when overturning an appeal, asked for in place (window.prompt is blocked in some browsers). */
export function AwardControl({ onAward }: { onAward: (usd: number) => void }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [error, setError] = useState("");

  if (!open) {
    return (
      <button type="button" className="btn btn-primary btn-compact" onClick={() => setOpen(true)}>
        Overturn
      </button>
    );
  }
  const close = () => { setOpen(false); setText(""); setError(""); };
  const submit = () => {
    const r = parseAward(text);
    if (!r.ok) { setError(r.message); return; }
    close();
    onAward(r.usd);
  };
  return (
    <form
      style={{ display: "inline-flex", flexWrap: "wrap", alignItems: "center", gap: 8 }}
      onSubmit={(e) => { e.preventDefault(); submit(); }}
      onKeyDown={(e) => e.key === "Escape" && close()}
    >
      <label className="small" htmlFor="award-amount">Award (USD)</label>
      <input
        id="award-amount"
        className="input mono"
        style={{ width: 110 }}
        inputMode="decimal"
        autoComplete="off"
        autoFocus
        placeholder="40.00"
        value={text}
        aria-invalid={!!error}
        aria-describedby={error ? "award-error" : undefined}
        onChange={(e) => { setText(e.target.value); setError(""); }}
      />
      <button type="submit" className="btn btn-primary btn-compact">Award</button>
      <button type="button" className="btn btn-secondary btn-compact" onClick={close}>Cancel</button>
      {error && <span id="award-error" role="alert" className="small" style={{ flexBasis: "100%", color: "var(--danger, #c0392b)" }}>{error}</span>}
    </form>
  );
}
