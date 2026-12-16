"use client";

// Give in MEC without a wallet of your own to sign with: the service makes a one-time deposit address for this gift. Pay it from any
// wallet or exchange; the service then deposits the money into the treasury contract and records the gift from that chain transaction,
// and this page follows along. The key for the address is kept sealed on the server and used for that one deposit (docs/me-testnet.md,
// "Gift wallets"). Nothing here holds a key.
import { useCallback, useEffect, useState } from "react";
import Link from "next/link";
import { API_BASE, get, send } from "@/lib/api";
import { formatUsd } from "@/lib/format";
import { BlockIcon, CheckIcon } from "@/components/icons";

type Wallet = {
  id: string;
  address: string;
  denom: string;
  send_units: string;
  balance_units?: string;
  amount_usd: string;
  program: string;
  status: "awaiting_funds" | "depositing" | "recorded" | "expired" | "needs_review";
  expires_at: string;
  tx_hash?: string;
  tracking_token?: string;
  events?: { kind: string; detail: string; at: string }[];
};

const KEY = "gb_gift_wallet";
const POLL_MS = 5000;

const remember = (id: string | null) => {
  try {
    if (id) sessionStorage.setItem(KEY, id);
    else sessionStorage.removeItem(KEY);
  } catch {
    /* private mode: the page still works, it just cannot resume after a reload */
  }
};

export function GiftWalletPay({ program, amountUsd }: { program: string; amountUsd: number }) {
  const [wallet, setWallet] = useState<Wallet | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [copied, setCopied] = useState("");

  // Pick up a gift already in progress after a reload.
  useEffect(() => {
    let id: string | null = null;
    try {
      id = sessionStorage.getItem(KEY);
    } catch {
      /* ignore */
    }
    if (!id) return;
    get<Wallet>(API_BASE, `/v1/donations/wallet/${encodeURIComponent(id)}`).then((w) => (w ? setWallet(w) : remember(null)));
  }, []);

  const id = wallet?.id;
  const open = wallet && (wallet.status === "awaiting_funds" || wallet.status === "depositing");
  const refresh = useCallback(async () => {
    if (!id) return;
    const w = await get<Wallet>(API_BASE, `/v1/donations/wallet/${encodeURIComponent(id)}`);
    if (w) setWallet(w);
  }, [id]);
  useEffect(() => {
    if (!open) return;
    const t = setInterval(refresh, POLL_MS);
    return () => clearInterval(t);
  }, [open, refresh]);

  async function create() {
    setError("");
    setBusy(true);
    try {
      const w = await send<Wallet>("/v1/donations/wallet", { program, amount: amountUsd });
      remember(w.id);
      setWallet(w);
    } catch (e) {
      setError((e as Error).message);
    }
    setBusy(false);
  }

  const copy = (what: string, text: string) => navigator.clipboard?.writeText(text).then(() => setCopied(what), () => setCopied(""));
  const startOver = () => {
    remember(null);
    setWallet(null);
    setError("");
  };

  if (!wallet) {
    return (
      <section className="stack-8" aria-labelledby="gift-wallet">
        <h3 id="gift-wallet" className="label">Pay from any wallet or exchange</h3>
        <p className="caption">
          We make a one-time address for this gift. Send MEC to it from anywhere, and we deposit it into the charity&rsquo;s treasury and record the gift.
          Nothing to install or connect.
        </p>
        {error && (
          <p className="status status-error" role="alert">
            <BlockIcon size={14} />
            {error}
          </p>
        )}
        <button className="btn btn-primary btn-block" type="button" onClick={create} disabled={busy || !program || !(amountUsd >= 0.01)} aria-busy={busy}>
          {busy ? "Making an address" : `Get a deposit address for ${formatUsd(amountUsd)}`}
        </button>
      </section>
    );
  }

  const partial = wallet.balance_units && wallet.balance_units !== "0" && wallet.status === "awaiting_funds";
  return (
    <section className="stack-8" aria-labelledby="gift-wallet" aria-live="polite">
      <h3 id="gift-wallet" className="label">Your one-time deposit address</h3>

      {wallet.status === "recorded" ? (
        <>
          <p className="status status-ok">
            <CheckIcon />
            Recorded: {formatUsd(Number(wallet.amount_usd))} for {wallet.program}
          </p>
          {wallet.tx_hash && <p className="caption">Chain transaction <span className="mono">{wallet.tx_hash}</span></p>}
          {wallet.tracking_token && (
            <>
              <p className="small">Save your private tracking link. It shows each decision and payout your gift funds. Anyone with the link can see it.</p>
              <Link href={`/track/${wallet.tracking_token}`} className="btn btn-primary btn-block">Open my tracking page</Link>
            </>
          )}
        </>
      ) : (
        <>
          <p className="small">
            Send exactly <strong className="mono">{wallet.send_units} {wallet.denom}</strong> to this address on the same chain. That is the gift plus the small fee for the deposit;
            anything extra also goes to the charity.
          </p>
          <input className="input mono" readOnly value={wallet.address} onFocus={(e) => e.currentTarget.select()} aria-label="One-time deposit address" />
          <div>
            <button className="btn btn-secondary btn-compact" type="button" onClick={() => copy("addr", wallet.address)}>{copied === "addr" ? "Copied" : "Copy address"}</button>{" "}
            <button className="btn btn-secondary btn-compact" type="button" onClick={() => copy("amt", wallet.send_units)}>{copied === "amt" ? "Copied" : "Copy amount"}</button>
          </div>
          <p className="status" role="status">
            {wallet.status === "awaiting_funds" && (partial ? `Received ${wallet.balance_units} ${wallet.denom} so far. Waiting for the rest.` : "Waiting for your payment. You can leave this page open or come back to it.")}
            {wallet.status === "depositing" && "Payment received. Sending it into the treasury and recording your gift."}
            {wallet.status === "expired" && "No payment arrived in time. If you did pay this address, contact the charity with it."}
            {wallet.status === "needs_review" && "Your payment is safe, but a person needs to look at this gift. Contact the charity and give them this address."}
          </p>
          {(wallet.status === "expired" || wallet.status === "needs_review") && (
            <button className="btn btn-secondary btn-compact" type="button" onClick={startOver}>Start a new gift</button>
          )}
          <p className="caption">Valid until {new Date(wallet.expires_at).toLocaleDateString()}.</p>
        </>
      )}
      {wallet.status === "recorded" && (
        <button className="btn btn-secondary btn-compact" type="button" onClick={startOver}>Make another gift</button>
      )}
    </section>
  );
}
