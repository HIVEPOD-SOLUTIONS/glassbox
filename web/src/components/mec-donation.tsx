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
import { GiftWalletPay } from "@/components/gift-wallet-pay";
import { SaveTrackingLink } from "@/components/save-link";
import { DonorPayInline } from "@/components/donor-pay";
import type { ChainInfo, OpenWallet } from "@/lib/me-wallet";

type Info = {
  enabled: boolean; contract?: string; denom?: string; units_per_cent?: string; chain_id?: string;
  rest_url?: string; bech32_prefix?: string; fee_amount?: string; gas_limit?: string; gift_wallets?: boolean;
};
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
  // Paying from a key the donor pastes (lib/me-wallet.ts). The key and the opened wallet live in this tab's memory only.
  const [secret, setSecret] = useState("");
  const [wallet, setWallet] = useState<OpenWallet | null>(null);
  const [walletBusy, setWalletBusy] = useState("");
  const [walletError, setWalletError] = useState("");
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

  async function record(fromWallet?: string) {
    const h = (fromWallet ?? hash).trim();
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

  const chainInfo: ChainInfo | null =
    info.contract && info.denom && info.chain_id && info.rest_url && info.bech32_prefix && info.fee_amount && info.gas_limit
      ? { contract: info.contract, denom: info.denom, chain_id: info.chain_id, rest_url: info.rest_url, bech32_prefix: info.bech32_prefix, fee_amount: info.fee_amount, gas_limit: info.gas_limit }
      : null;
  const fmt = (units: bigint) => `${units} ${info.denom ?? ""}`;

  async function checkWallet() {
    if (!chainInfo) return;
    setWalletError("");
    setWalletBusy("Reading the wallet");
    try {
      const { openWallet } = await import("@/lib/me-wallet");
      setWallet(await openWallet(secret, chainInfo));
    } catch (e) {
      setWallet(null);
      setWalletError((e as Error).message);
    }
    setWalletBusy("");
  }

  async function payFromWallet() {
    if (!chainInfo || !wallet || !send_) return;
    setWalletError("");
    setWalletBusy("Waiting for the chain");
    try {
      const { sendDeposit } = await import("@/lib/me-wallet");
      const tx = await sendDeposit(wallet, chainInfo, { amount: send_.units, msg: message });
      setWallet(null);
      setSecret("");
      setHash(tx);
      await record(tx);
    } catch (e) {
      setWalletError((e as Error).message);
    }
    setWalletBusy("");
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
          <SaveTrackingLink token={done.tracking_token} program={done.program} amountUsd={done.amount_usd} txHash={done.tx_hash} />
        ) : (
          <p className="small">
            The tracking link was shown when the gift was first recorded and cannot be shown again. If it was lost, ask for a new one on the{" "}
            <Link href="/track">Track page</Link> with this transaction hash and the amount.
          </p>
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
          <DonorPayInline program={program} amountUsd={amountUsd} />
          {info.gift_wallets && <GiftWalletPay program={program} amountUsd={amountUsd} />}
          {chainInfo && (
            <section className="stack-8" aria-labelledby="wallet-pay">
              <h3 id="wallet-pay" className="label">Pay here with a wallet key</h3>
              <p className="caption">
                Use a wallet made for testing. Your key stays in this tab and is sent nowhere but to sign this one transaction on the chain.
                It is forgotten when you reload or leave. Plain Cosmos keys only (derivation 118), not Ethereum-style addresses.
              </p>
              <label className="field">
                <span className="label">Recovery phrase or private key</span>
                <input
                  className="input mono" type="password" value={secret} autoComplete="off" spellCheck={false}
                  onChange={(e) => { setSecret(e.target.value); setWallet(null); }}
                />
              </label>
              {!wallet ? (
                <button className="btn btn-secondary btn-compact" type="button" onClick={checkWallet} disabled={secret.trim() === "" || !!walletBusy} aria-busy={!!walletBusy}>
                  {walletBusy || "Check wallet"}
                </button>
              ) : (
                <>
                  <p className="small">
                    Wallet <span className="mono">{wallet.address}</span> holds <strong className="mono">{fmt(wallet.balance)}</strong>.
                    Sending <strong className="mono">{send_.units} {send_.denom}</strong> plus a fee of <span className="mono">{info.fee_amount}</span>.
                  </p>
                  <button className="btn btn-primary btn-block" type="button" onClick={payFromWallet} disabled={!!walletBusy || !program} aria-busy={!!walletBusy}>
                    {walletBusy || `Send ${formatUsd(amountUsd)} from this wallet`}
                  </button>
                </>
              )}
              {walletError && (
                <p className="status status-error" role="alert">
                  <BlockIcon size={14} />
                  {walletError}
                </p>
              )}
            </section>
          )}
          <h3 className="label">Or send it from your own wallet</h3>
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
          <button className="btn btn-primary btn-block" onClick={() => record()} disabled={busy || hash.trim() === "" || !program} aria-busy={busy}>
            {busy ? "Checking the chain" : "Record my gift"}
          </button>
        </>
      )}
    </section>
  );
}
