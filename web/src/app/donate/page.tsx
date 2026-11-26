"use client";

// Donor flow: choose a programme (by rule, not by story) and an amount, then get a tracking link.
// Payment is not connected yet, so this issues a sample link and sends nothing.
import { useState } from "react";
import Link from "next/link";
import { PROGRAMS } from "@/lib/demo-data";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";

const PRESETS = [10, 25, 50, 100];

export default function DonatePage() {
  const [program, setProgram] = useState(PROGRAMS[0].id);
  const [amount, setAmount] = useState("25");
  const [error, setError] = useState("");
  const [done, setDone] = useState<{ amount: number; program: string } | null>(null);

  function submit() {
    const n = Number(amount);
    if (!Number.isFinite(n) || n < 1) return setError("Enter an amount of $1 or more");
    if (n > 10000) return setError("Gifts above $10,000 need a call with the charity");
    setError("");
    setDone({ amount: n, program: PROGRAMS.find((p) => p.id === program)!.name });
  }

  if (done) {
    return (
      <main className="col stack-16 fade-in" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Thank you</h1>
        <div className="panel stack-8">
          <p className="status status-ok">
            <CheckIcon />
            Sample gift of {formatUsd(done.amount)} to {done.program}
          </p>
          <p className="small">
            In the live app you would get a private link here. It shows the rule that released your gift, the decision
            it funded and the payout, each with a receipt you can check yourself.
          </p>
        </div>
        <Link href="/track/demo" className="btn btn-primary btn-block">
          Open the sample tracking page
        </Link>
        <button className="btn btn-secondary btn-block" onClick={() => setDone(null)}>
          Give again
        </button>
      </main>
    );
  }

  return (
    <main className="col stack-24" style={{ paddingTop: 16 }}>
      <div className="stack-8">
        <h1 className="page-heading">Give by rule</h1>
        <p className="support">Choose where your gift goes. It is released only under a published rule.</p>
      </div>

      <fieldset className="stack-12" style={{ border: 0, padding: 0, margin: "24px 0 0", minWidth: 0 }}>
        <legend className="label" style={{ marginBottom: 8, padding: 0 }}>
          Programme
        </legend>
        {PROGRAMS.map((p) => (
          <label key={p.id} className="panel" style={{ display: "block", cursor: "pointer" }}>
            <span style={{ display: "flex", gap: 12, alignItems: "flex-start" }}>
              <input
                type="radio"
                name="program"
                value={p.id}
                checked={program === p.id}
                onChange={() => setProgram(p.id)}
                style={{ marginTop: 4 }}
              />
              <span>
                <span className="row-title" style={{ display: "block" }}>
                  {p.name}
                </span>
                <span className="small" style={{ display: "block" }}>
                  {p.blurb}
                </span>
                <span className="caption" style={{ display: "block" }}>
                  Rule: {p.rule}
                </span>
              </span>
            </span>
          </label>
        ))}
      </fieldset>

      <div className="stack-12">
        <label className="field">
          <span className="label">Amount (USD)</span>
          <input
            className="input"
            inputMode="decimal"
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
            aria-invalid={!!error}
          />
        </label>
        <div className="segments" role="group" aria-label="Quick amounts">
          {PRESETS.map((p) => (
            <button key={p} className="segment" aria-pressed={Number(amount) === p} onClick={() => setAmount(String(p))}>
              {formatUsd(p).replace(".00", "")}
            </button>
          ))}
        </div>
        {error && (
          <p className="status status-error">
            <BlockIcon size={14} />
            {error}
          </p>
        )}
      </div>

      <div className="panel stack-8">
        <p className="label">Where {formatUsd(Number(amount) || 0)} goes</p>
        <p className="small">Overhead taken from your gift: {formatUsd(0)}. Payout fees are shown on your receipt.</p>
      </div>

      <button className="btn btn-primary btn-block" onClick={submit}>
        Give
      </button>

      <p className="notice">
        <InfoIcon />
        <span>Payments are not connected yet. This creates a sample tracking link and charges nothing.</span>
      </p>
    </main>
  );
}
