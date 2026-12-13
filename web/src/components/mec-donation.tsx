"use client";

// Give in MEC. The donor sends coins to the treasury contract from their own wallet (or with `chainctl treasury deposit`),
// then pastes the transaction hash. The API reads that transaction from the chain and records the gift only if it really
// deposited into this charity's treasury, so the page shows what to send but never takes the donor's word for the amount.
// Nothing here holds a key or signs for the donor.
import { useEffect, useMemo, useState } from "react";
import Link from "next/link";
import { API_BASE, get, send } from "@/lib/api";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";

type Info = { enabled: boolean; contract?: string; denom?: string; units_per_cent?: string; chain_id?: string };
type Recorded = { donation_id: string; amount_usd: string; program: string; tx_hash: string; tracking_token?: string; duplicate?: boolean };

function newRef(): string {
  const b = new Uint8Array(6);
  crypto.getRandomValues(b);
  return "web_" + Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

export function MecDonation({ program, amountUsd }: { program: string; amountUsd: number }) {
  const [info, setInfo] = useState<Info | null>(null);
  const [ref, setRef] = useState("");
  const [hash, setHash] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState<Recorded | null>(null);
  const [copied, setCopied] = useState("");
  useEffect(() => {
    get<Info>(API_BASE, "/v1/donations/chain").then((i) => setInfo(i ?? { enabled: false }));
    setRef(newRef());
  }, []);

  const send_ = useMemo(() => {
    if (!info?.enabled || !info.units_per_cent || !info.denom) return null;
    const cents = Math.round(amountUsd * 100);
    if (!Number.isFinite(amountUsd) || amountUsd < 0.01 || Math.abs(amountUsd * 100 - cents) > 1e-6) return null;
    const units = BigInt(cents) * BigInt(info.units_per_cent);
    return { units: units.toString(), denom: info.denom };
  }, [info, amountUsd]);

  if (!info?.enabled) return null;

  const message = JSON.stringify({ deposit: { donation_ref: ref, program } });
  const command = send_ ? `chainctl treasury deposit --amount ${send_.units} --donation-ref ${ref} --program ${program}` : "";
  const copy = (what: string, text: string) => navigator.clipboard?.writeText(text).then(() => setCopied(what), () => setCopied(""));

  async function record() {
    const h = hash.trim();
    if (!/^[0-9A-Fa-f]{64}$/.test(h)) return setError("A transaction hash is 64 letters and digits (0-9, A-F).");
    setError("");
    setBusy(true);
    try {
      setDone(await send<Recorded>("/v1/donations/chain", { tx_hash: h }));
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  if (done) {
    return (
      <section className="panel stack-8" aria-live="polite">
        <p className="status status-ok">
          <CheckIcon />
          {done.duplicate ? "That transaction was already recorded: " : "Recorded from the chain: "}
          {formatUsd(Number(done.amount_usd))} for {done.program}
        </p>
        <p className="caption">
          Chain transaction <span className="mono">{done.tx_hash}</span>
        </p>
        {done.tracking_token ? (
          <>
            <p className="small">Save your private tracking link. It shows each decision and payout your gift funds. Anyone with the link can see it.</p>
            <Link href={`/track/${done.tracking_token}`} className="btn btn-primary btn-block">
              Open my tracking page
            </Link>
          </>
        ) : (
          <p className="small">The tracking link was shown when the gift was first recorded and cannot be shown again.</p>
        )}
      </section>
    );
  }

  return (
    <section className="panel stack-12" aria-labelledby="mec">
      <h2 id="mec" className="section-heading">Give in MEC</h2>
      <p className="small">
        Send coins straight to the charity&rsquo;s treasury contract on {info.chain_id || "the chain"}. The gift is recorded from the chain itself, so it
        cannot be claimed without the money arriving. {send_ ? "" : "Enter an amount in whole cents above to see what to send."}
      </p>
      {send_ && (
        <>
          <ol className="stack-8" style={{ paddingLeft: 20 }}>
            <li>
              Send <strong className="mono">{send_.units} {send_.denom}</strong> to the contract <span className="mono">{info.contract}</span> with this message:
              <input className="input mono" readOnly value={message} onFocus={(e) => e.currentTarget.select()} aria-label="Deposit message" />
              <button className="btn btn-secondary btn-compact" onClick={() => copy("msg", message)}>{copied === "msg" ? "Copied" : "Copy message"}</button>
            </li>
            <li>
              Or, with the Glassbox command line tool:
              <input className="input mono" readOnly value={command} onFocus={(e) => e.currentTarget.select()} aria-label="Command" />
              <button className="btn btn-secondary btn-compact" onClick={() => copy("cmd", command)}>{copied === "cmd" ? "Copied" : "Copy command"}</button>
            </li>
            <li>
              Paste the transaction hash it gives you:
              <input className="input mono" value={hash} onChange={(e) => setHash(e.target.value)} placeholder="64-character hash" autoComplete="off" aria-invalid={!!error} />
            </li>
          </ol>
          {error && (
            <p className="status status-error" role="alert">
              <BlockIcon size={14} />
              {error}
            </p>
          )}
          <button className="btn btn-primary btn-block" onClick={record} disabled={busy || hash.trim() === "" || !program} aria-busy={busy}>
            {busy ? "Checking the chain" : "Record my gift"}
          </button>
        </>
      )}
    </section>
  );
}
