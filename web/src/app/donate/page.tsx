"use client";

// Donor flow: choose a programme (by rule, not by story) and an amount, then get a tracking link.
// Payment is not connected yet: the gift is recorded on the log as reported, and no money is charged.
import { programDetail, programLabel } from "@/lib/program-label";
import { useEffect, useState } from "react";
import Link from "next/link";
import { getPrograms, send, type Program } from "@/lib/api";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon, InfoIcon } from "@/components/icons";
import { MecDonation } from "@/components/mec-donation";

const PRESETS = [10, 25, 50, 100];

export default function DonatePage() {
  const [programs, setPrograms] = useState<Program[] | null>(null);
  const [program, setProgram] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    getPrograms().then((p) => {
      setPrograms(p ?? []);
      if (p?.length) setProgram(p[0].id);
    });
  }, []);
  const [amount, setAmount] = useState("25");
  const [error, setError] = useState("");
  const [done, setDone] = useState<{ amount: number; program: string; token: string } | null>(null);

  async function submit() {
    const n = Number(amount);
    if (!Number.isFinite(n) || n < 1) return setError("Enter an amount of $1 or more");
    if (n > 10000) return setError("Gifts above $10,000 need a call with the charity");
    setError("");
    setBusy(true);
    try {
      const r = await send<{ tracking_token: string }>("/v1/donations", { program, amount: n, currency: "USD" });
      setDone({ amount: n, program: programs?.find((p) => p.id === program)?.description ?? program, token: r.tracking_token });
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  if (done) {
    return (
      <main className="col stack-16 fade-in" style={{ paddingTop: 16 }}>
        <h1 className="page-heading">Thank you</h1>
        <div className="panel stack-8">
          <p className="status status-ok">
            <CheckIcon />
            Gift of {formatUsd(done.amount)} recorded for {done.program}
          </p>
          <p className="small">
            Save your private tracking link. It shows each decision and payout your gift funds, with receipts you can
            check yourself. Anyone with the link can see it, so keep it to yourself.
          </p>
        </div>
        <Link href={`/track/${done.token}`} className="btn btn-primary btn-block">
          Open my tracking page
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
        {programs === null && <p className="small">Loading programmes</p>}
        {programs?.length === 0 && <p className="small">No programme is accepting gifts right now.</p>}
        {programs?.map((p) => (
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
                  {programLabel(p)}
                </span>
                {programDetail(p) !== "" && (
                  <details style={{ display: "block" }}>
                    <summary className="caption text-action">About this programme</summary>
                    <span className="small" style={{ display: "block", marginTop: 8 }}>{programDetail(p)}</span>
                  </details>
                )}
                <span className="small" style={{ display: "block" }}>
                  Payments above ${p.human_review_above_usd} are checked by a named staff member.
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

      <button className="btn btn-primary btn-block" onClick={submit} disabled={busy || !program} aria-busy={busy}>
        {busy ? "Recording" : "Give"}
      </button>

      <MecDonation program={program} amountUsd={Number(amount)} />

      <p className="notice">
        <InfoIcon />
        <span>Gifts are recorded from the chain, or by the charity once a payment provider confirms them. Nothing is charged by card on this page.</span>
      </p>
    </main>
  );
}
