"use client";

// Paying a programme from the signed-in donor's own wallet. The donor presses one button and approves with their passkey (or, where the
// programme allows it and the account has no passkey, an email code); the service signs the deposit and records the gift from the chain.
// The donor never sees an address or a key unless the wallet is short of funds.
import { useEffect, useState } from "react";
import Link from "next/link";
import { donor, explain, ShortBalance, type DonorMe, type PayResult } from "@/lib/donor";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";
import { SaveTrackingLink } from "@/components/save-link";

export function PayFromWallet({ program, amountUsd, onPaid }: { program: string; amountUsd: number; onPaid?: () => void }) {
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [short, setShort] = useState<ShortBalance["detail"] | null>(null);
  const [emailChallenge, setEmailChallenge] = useState("");
  const [code, setCode] = useState("");
  const [result, setResult] = useState<PayResult | null>(null);
  const [copied, setCopied] = useState(false);

  const valid = !!program && amountUsd >= 0.01 && Math.abs(amountUsd * 100 - Math.round(amountUsd * 100)) < 1e-6;

  function done(r: PayResult) {
    setResult(r);
    setEmailChallenge("");
    setCode("");
    onPaid?.();
  }

  async function pay() {
    setError("");
    setShort(null);
    setBusy("Starting");
    try {
      const b = await donor.payBegin(program, amountUsd);
      if (b.method === "email") {
        setEmailChallenge(b.challenge_id);
      } else {
        setBusy("Approve on your device");
        done(await donor.payWithPasskey(b));
      }
    } catch (e) {
      if (e instanceof ShortBalance) setShort(e.detail);
      setError(explain(e));
    }
    setBusy("");
  }

  async function approveWithCode() {
    setError("");
    setBusy("Paying");
    try {
      done(await donor.payWithCode(emailChallenge, code));
    } catch (e) {
      setError(explain(e));
    }
    setBusy("");
  }

  if (result) {
    return (
      <section className="stack-8" aria-live="polite">
        <p className="status status-ok">
          <CheckIcon />
          {result.status === "recorded" ? "Paid and recorded: " : "Sent: "}
          {formatUsd(Number(result.amount_usd))} for {result.program}
        </p>
        <p className="caption">Chain transaction <span className="mono">{result.tx_hash}</span></p>
        {result.tracking_token ? (
          <SaveTrackingLink token={result.tracking_token} program={result.program} amountUsd={result.amount_usd} txHash={result.tx_hash} inAccount />
        ) : (
          <p className="small">{result.message} <Link href="/account">Open my account</Link> to see it.</p>
        )}
        <button className="btn btn-secondary btn-compact" type="button" onClick={() => setResult(null)}>Make another gift</button>
      </section>
    );
  }

  return (
    <div className="stack-8">
      {emailChallenge ? (
        <>
          <p className="small">We emailed a code to approve this gift. Enter it to pay {formatUsd(amountUsd)} from your wallet.</p>
          <label className="field">
            <span className="label">Code from your email</span>
            <input className="input mono" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ""))} />
          </label>
          <button className="btn btn-primary btn-block" type="button" onClick={approveWithCode} disabled={code.length !== 6 || !!busy} aria-busy={!!busy}>
            {busy || `Approve and pay ${formatUsd(amountUsd)}`}
          </button>
        </>
      ) : (
        <button className="btn btn-primary btn-block" type="button" onClick={pay} disabled={!valid || !!busy} aria-busy={!!busy}>
          {busy || `Pay ${formatUsd(valid ? amountUsd : 0)} from my wallet`}
        </button>
      )}
      {error && (
        <p className="status status-error" role="alert">
          <BlockIcon size={14} />
          {error}
        </p>
      )}
      {short && (
        <div className="stack-8">
          <p className="small">
            {short.shortfall_units !== "0" && (
              <>Send at least <strong className="mono">{short.shortfall_units} {short.denom}</strong> more to your wallet address</>
            )}
            {short.shortfall_units !== "0" && short.fee_shortfall_units && short.fee_shortfall_units !== "0" && " and "}
            {short.fee_shortfall_units && short.fee_shortfall_units !== "0" && (
              <>{short.shortfall_units === "0" ? "Send" : ""} at least <strong className="mono">{short.fee_shortfall_units} {short.fee_denom}</strong> for the network fee</>
            )}
            , then try again:
          </p>
          <input className="input mono" readOnly value={short.address} onFocus={(e) => e.currentTarget.select()} aria-label="Your wallet address" />
          <button className="btn btn-secondary btn-compact" type="button" onClick={() => navigator.clipboard?.writeText(short.address).then(() => setCopied(true), () => setCopied(false))}>
            {copied ? "Copied" : "Copy address"}
          </button>
        </div>
      )}
    </div>
  );
}

/** On the Donate page: a signed-in donor pays from their wallet; anyone else is pointed to the account page. Nothing shows when accounts are off. */
export function DonorPayInline({ program, amountUsd }: { program: string; amountUsd: number }) {
  const [enabled, setEnabled] = useState(false);
  const [me, setMe] = useState<DonorMe | null | undefined>(undefined);

  useEffect(() => {
    donor.config().then(
      (c) => {
        setEnabled(c.enabled);
        if (c.enabled) donor.me().then(setMe, () => setMe(null));
      },
      () => setEnabled(false),
    );
  }, []);

  if (!enabled || me === undefined) return null;
  return (
    <section className="stack-8" aria-labelledby="wallet-account">
      <h3 id="wallet-account" className="label">Pay from your Glassbox wallet</h3>
      {me ? (
        <>
          <p className="caption">
            {me.display_name}, your wallet holds {me.wallet.balance_usd !== undefined ? <strong>{formatUsd(Number(me.wallet.balance_usd))}</strong> : "an amount we could not read just now"}.
            One approval with your passkey pays it; no address to copy.
          </p>
          <PayFromWallet program={program} amountUsd={amountUsd} />
        </>
      ) : (
        <p className="caption">
          Make a free account with a passkey and we make you a wallet. Fund it once, then pay any programme with one approval and no addresses.{" "}
          <Link href="/account">Sign in or create an account</Link>.
        </p>
      )}
    </section>
  );
}
